package ctxbundle

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestConfigDefaultsAndValidation(t *testing.T) {
	var cfg Config
	if !cfg.IsDefault() {
		t.Fatal("zero Config should report IsDefault() = true")
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("default Validate() = %v", err)
	}
	lim := cfg.EffectiveLimits()
	if lim.MaxFileBytes != DefaultMaxFileBytes || lim.MaxTotalBytes != DefaultMaxTotalBytes || lim.MaxFiles != DefaultMaxFiles {
		t.Fatalf("EffectiveLimits() = %+v, want defaults", lim)
	}

	cfg.Limits = LimitsConfig{MaxFileMB: 10, MaxTotalMB: 40, MaxFiles: 5}
	if cfg.IsDefault() {
		t.Fatal("modified Config should report IsDefault() = false")
	}
	customLim := cfg.EffectiveLimits()
	if customLim.MaxFileBytes != 10<<20 || customLim.MaxTotalBytes != 40<<20 || customLim.MaxFiles != 5 {
		t.Fatalf("custom EffectiveLimits() = %+v", customLim)
	}

	decodeStrict := func(raw string) (Config, error) {
		var out Config
		dec := json.NewDecoder(strings.NewReader(raw))
		dec.DisallowUnknownFields()
		err := dec.Decode(&out)
		return out, err
	}
	gotCfg, err := decodeStrict(`{"limits":{"max_files":8}}`)
	if err != nil || gotCfg.Limits.MaxFiles != 8 {
		t.Fatalf("strict decode limits = (%+v, %v), want MaxFiles=8", gotCfg, err)
	}
	nullCfg, err := decodeStrict(`null`)
	if err != nil || !nullCfg.IsDefault() {
		t.Fatalf("strict decode null Config = (%+v, %v), want zero", nullCfg, err)
	}
	if _, err := decodeStrict(`{"bogus":1}`); err == nil {
		t.Error(`strict decode({"bogus":1}) = nil, want error`)
	}

	bad := []Config{
		{Limits: LimitsConfig{MaxFileMB: -1}},
		{Limits: LimitsConfig{MaxFileMB: 501}},
		{Limits: LimitsConfig{MaxTotalMB: -1}},
		{Limits: LimitsConfig{MaxTotalMB: 2001}},
		{Limits: LimitsConfig{MaxFiles: -1}},
		{Limits: LimitsConfig{MaxFiles: 201}},
		{Limits: LimitsConfig{MaxFileMB: 100, MaxTotalMB: 50}},
	}
	for _, b := range bad {
		if err := b.Validate(); err == nil {
			t.Errorf("Validate(%+v) = nil, want error", b)
		}
	}
}

func TestClassifyAttachment(t *testing.T) {
	cases := []struct {
		name  string
		mime  string
		kind  string
		allow bool
	}{
		{"shot.png", "image/png", "image", true},
		{"photo.jpg", "image/jpeg", "image", true},
		{"spec.pdf", "application/pdf", "pdf", true},
		{"demo.mp4", "video/mp4", "video", true},
		{"clip.mov", "video/quicktime", "video", true},
		{"fake.mp4", "application/octet-stream", "skipped", false},
		{"voice.mp3", "audio/mpeg", "audio", true},
		{"trace.har", "application/json", "text", true},
		{"app.log", "text/plain; charset=utf-8", "text", true},
		{"archive.zip", "application/zip", "skipped", false},
		{"installer.dmg", "application/octet-stream", "skipped", false},
		{"payload.exe", "application/x-msdownload", "skipped", false},
		{"blob.bin", "application/octet-stream", "skipped", false},
	}
	for _, tc := range cases {
		kind, ok := ClassifyAttachment(tc.name, tc.mime)
		if kind != tc.kind || ok != tc.allow {
			t.Errorf("ClassifyAttachment(%q, %q) = (%q, %v), want (%q, %v)", tc.name, tc.mime, kind, ok, tc.kind, tc.allow)
		}
	}
}

func TestSafeAttachmentNameAndValidation(t *testing.T) {
	sha := strings.Repeat("a", 64)
	got := SafeAttachmentName(sha, "../Charles Session (Prod) #1.HAR")
	if !ValidAttachmentName(got) {
		t.Fatalf("SafeAttachmentName = %q is invalid", got)
	}
	if !strings.HasPrefix(got, "aaaaaaaaaaaa-") || !strings.HasSuffix(got, ".har") {
		t.Fatalf("SafeAttachmentName = %q unexpected format", got)
	}

	b := Bundle{
		Version:  1,
		RecordID: "KW-12",
		Attachments: []Attachment{
			{Name: got, Kind: "text", Size: 10, SHA256: sha},
		},
	}
	if err := b.Validate(); err != nil {
		t.Fatalf("Validate valid bundle = %v", err)
	}
	if !b.HasStagedAttachments() {
		t.Fatal("HasStagedAttachments() = false, want true")
	}
	if (Bundle{Version: 1, Attachments: []Attachment{{Name: got, Kind: "skipped"}}}).HasStagedAttachments() {
		t.Fatal("HasStagedAttachments(skipped) = true, want false")
	}

	for _, bad := range []Bundle{
		{Version: 2},
		{Version: 1, RecordID: "../escape"},
		{Version: 1, Attachments: []Attachment{{Name: got, Kind: "text", Size: 10, SHA256: sha}}},
		{Version: 1, RecordID: "KW-12", Attachments: []Attachment{{Name: "../evil", Kind: "text", Size: 10, SHA256: sha}}},
		{Version: 1, RecordID: "KW-12", Attachments: []Attachment{{Name: got, Kind: "text", Size: 10, SHA256: sha}, {Name: got, Kind: "text", Size: 10, SHA256: sha}}},
		{Version: 1, RecordID: "KW-12", Attachments: []Attachment{{Name: got, Kind: "text", Size: -1, SHA256: sha}}},
		{Version: 1, RecordID: "KW-12", Attachments: []Attachment{{Name: got, Kind: "text", Size: 10, SHA256: "not-hex"}}},
		{Version: 1, RecordID: "KW-12", Items: []Item{{ID: "c1", Kind: "comment", StagedFile: "../escape"}}},
	} {
		if err := bad.Validate(); err == nil {
			t.Errorf("Validate(%+v) = nil, want error", bad)
		}
	}
}

func TestSanitizeHAR(t *testing.T) {
	raw := []byte(`{
  "log": {
    "entries": [{
      "request": {
        "url": "https://api.example.com/v1/orders?token=secret123&page=2",
        "headers": [
          {"name": "Authorization", "value": "Bearer super-secret-jwt"},
          {"name": "X-Api-Key", "value": "key-abc"},
          {"name": "Accept", "value": "application/json"}
        ],
        "cookies": [{"name": "sid", "value": "cookie-secret"}],
        "queryString": [
          {"name": "token", "value": "secret123"},
          {"name": "page", "value": "2"}
        ]
      },
      "response": {
        "headers": [{"name": "Set-Cookie", "value": "sid=abc; HttpOnly"}],
        "cookies": [{"name": "sid", "value": "abc"}]
      }
    }]
  }
}`)
	out, ok := SanitizeHAR(raw)
	if !ok {
		t.Fatal("SanitizeHAR returned ok = false")
	}
	text := string(out)
	for _, leaked := range []string{"super-secret-jwt", "key-abc", "cookie-secret", "secret123", "sid=abc"} {
		if strings.Contains(text, leaked) {
			t.Errorf("SanitizeHAR leaked %q in:\n%s", leaked, text)
		}
	}
	if !strings.Contains(text, "application/json") || !strings.Contains(text, "page=2") {
		t.Errorf("SanitizeHAR removed non-sensitive fields:\n%s", text)
	}
	if _, ok := SanitizeHAR([]byte("not json")); ok {
		t.Fatal("SanitizeHAR on invalid JSON returned ok = true")
	}
}

func TestExtractURLs(t *testing.T) {
	in := "See https://acme.atlassian.net/wiki/spaces/ENG/pages/123, and (https://app.datadoghq.com/logs?query=foo), plus http://insecure.example.com and https://acme.atlassian.net/wiki/spaces/ENG/pages/123."
	got := ExtractURLs(in)
	want := []string{
		"https://acme.atlassian.net/wiki/spaces/ENG/pages/123",
		"https://app.datadoghq.com/logs?query=foo",
	}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("ExtractURLs = %v, want %v", got, want)
	}
}

func TestInlineBoundedAndFormatPrompt(t *testing.T) {
	sha := strings.Repeat("b", 64)
	b := Bundle{
		Version:  1,
		RecordID: "KW-9",
		Updated:  time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC),
		Items: []Item{
			{ID: "c1", Kind: "comment", Author: "alice", Body: strings.Repeat("x", 6000), StagedFile: "bbbbbbbbbbbb-c1.md"},
			{ID: "c2", Kind: "linked_issue", Title: "KW-8", URL: "https://acme.atlassian.net/browse/KW-8", Body: strings.Repeat("y", 6000)},
		},
		Attachments: []Attachment{
			{Name: "bbbbbbbbbbbb-shot.png", OrigName: "shot.png", Kind: "image", MIME: "image/png", Size: 1024, SHA256: sha},
			{Name: "archive.zip", OrigName: "archive.zip", Kind: "skipped", MIME: "application/zip", Size: 500, SkippedReason: "unsupported archive"},
		},
		UnresolvedLinks: []Link{{URL: "https://example.atlassian.net/wiki/1", Host: "example.atlassian.net", Title: "Spec"}},
		Warnings:        []string{"one warning"},
	}
	bounded := b.InlineBounded(1200)
	raw, err := json.Marshal(bounded)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) > 1200 {
		t.Fatalf("InlineBounded exceeded maxBytes: got %d", len(raw))
	}
	prompt := FormatPrompt(b, "/tmp/agy-ctx-123")
	if !strings.Contains(prompt, "/tmp/agy-ctx-123/bbbbbbbbbbbb-shot.png") || !strings.Contains(prompt, "skipped: unsupported archive") {
		t.Fatalf("FormatPrompt missing expected content:\n%s", prompt)
	}
}

func TestURLUserinfoAndFormatPromptScrubbing(t *testing.T) {
	for _, secretCase := range []string{
		"https://alice:pass@example.com/logs",
		"//alice:scheme-rel-pass@example.com/logs",
		"https://alice:p(ss@example.com/logs",
		"https://alice:p'ss@example.com/logs",
		"see https://alice:p(ss@example.com/logs",
		"see [logs](http://bob:pw@example.com/x) for details",
		"See [docs](https://docs.example.com/)[logs](https://alice:adj-pw@example.com/logs)",
		"[logs](https://alice:pct-pw@example.com/logs)[100%](https://docs.example.com/)",
		"[logs](https://alice:port-pw@example.com:443)[docs](https://docs.example.com/)",
		"[logs](https://alice:mailto-pw@example.com)[owner](mailto:bob@example.org)",
		"Use https://alice:dot-port-pw@example.com:443.",
		"https://alice:ff-pw@example.com\ffollow-up",
		"https://alice:ipv6-pw@[::1]",
		"https://alice:ipv6-port-pw@[::1]:8080/logs",
		"Runbook (https://alice:ipv6-paren-pw@[::1])",
		"https://alice:ipv6-many-pw@[::1]" + strings.Repeat(")", 32768),
		"[https://alice:ipv6-brack-pw@[::1]]",
		"Runbook (https://alice:paren-pass@internal.example.com/logs)",
		"see 'https://alice:quote-pass@internal.example.com/logs'",
	} {
		if !URLUserinfo(secretCase) {
			t.Errorf("URLUserinfo(%q) = false, want true", secretCase)
		}
	}
	for _, safe := range []string{
		"https://example.com/path",
		"https://[::1]/path",
		"Runbook (https://docs.example.com/spec)",
		"See [docs](https://docs.example.com/)[logs](https://logs.example.com/1)",
		"Check https://example.com/foo?email=alice@example.com",
		strings.Repeat("https://example.com/?email=alice@example.com ", 2000),
		"alice@example.com",
		"mailto:alice@example.com",
		"Ordinary issue title",
	} {
		if URLUserinfo(safe) {
			t.Errorf("URLUserinfo(%q) = true, want false", safe)
		}
	}

	b := Bundle{
		Version:  1,
		RecordID: "KW-10",
		Items: []Item{
			{ID: "r1", Kind: "remotelink", Title: "Runbook (https://alice:itempass@example.com/logs)", URL: "https://alice:itemurlpass@example.com/logs"},
			{ID: "r2", Kind: "comment", Title: "see https://alice:p(ss@example.com/logs", Body: "body https://alice:bodypass@example.com/logs"},
			{ID: "r3", Kind: "remotelink", Title: "Ordinary spec (https://docs.example.com/spec)", URL: "https://docs.example.com/spec", Ref: "docs:spec/1"},
			{ID: "r4", Kind: "mcp", Title: "Catalog Architecture", Ref: "knowledge-catalog:entry/arch", Body: "Scoped overview."},
			{ID: "r5", Kind: "mcp", Title: "Scrubbed ref", Ref: "https://alice:refpass@example.com/entry", Body: "Safe body."},
		},
		UnresolvedLinks: []Link{
			{URL: "https://bob:linkpass@example.com/trace", Title: "https://bob:titlepass@example.com/trace"},
			{URL: "https://logs.example.com/1", Title: "Trace"},
		},
	}
	prompt := FormatPrompt(b, "")
	for _, leaked := range []string{"itempass", "itemurlpass", "p(ss", "bodypass", "linkpass", "titlepass", "refpass"} {
		if strings.Contains(prompt, leaked) {
			t.Fatalf("FormatPrompt leaked %q:\n%s", leaked, prompt)
		}
	}
	for _, kept := range []string{"Ordinary spec (https://docs.example.com/spec)", "https://docs.example.com/spec (docs:spec/1)", "Catalog Architecture — knowledge-catalog:entry/arch", "https://logs.example.com/1"} {
		if !strings.Contains(prompt, kept) {
			t.Fatalf("FormatPrompt dropped clean text %q:\n%s", kept, prompt)
		}
	}
}

func TestStripURLQuery(t *testing.T) {
	t.Parallel()
	cases := []struct {
		in   string
		want string
	}{
		{in: "https://private-user-images.githubusercontent.com/1/2.png?jwt=secret&x=1#top", want: "https://private-user-images.githubusercontent.com/1/2.png"},
		{in: "  https://example.com/path/img.png#frag  ", want: "https://example.com/path/img.png"},
		{in: "https://example.com/path/img.png", want: "https://example.com/path/img.png"},
		{in: "https://example.com/bad%zz?jwt=secret", want: "https://example.com/bad%zz"},
	}
	for _, tc := range cases {
		if got := StripURLQuery(tc.in); got != tc.want {
			t.Errorf("StripURLQuery(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestMCPConfigAndCatalogHelpers(t *testing.T) {
	t.Parallel()
	for _, good := range []string{
		"google-developer-knowledge/search_documents",
		"coderabbit_coderabbit/get_architecture_capabilities",
		"knowledge-catalog/lookup.entry",
	} {
		srv, tl, ok := ParseMCPTool(good)
		if !ok || srv == "" || tl == "" {
			t.Errorf("ParseMCPTool(%q) = (%q, %q, %v), want ok", good, srv, tl, ok)
		}
	}
	for _, bad := range []string{
		"",
		"*",
		"server/*",
		"*/tool",
		"server",
		"a/b/c",
		"../evil/tool",
		"server/..",
		"-bad/tool",
		"server/.hidden",
		"server/tool(x)",
		"server/tool name",
	} {
		if srv, tl, ok := ParseMCPTool(bad); ok {
			t.Errorf("ParseMCPTool(%q) = (%q, %q, true), want false", bad, srv, tl)
		}
	}

	emptyCfg, err := BuildMCPConfig(nil)
	if err != nil || !emptyCfg.IsEmpty() || emptyCfg.Count() != 0 || len(emptyCfg.EnabledTools()) != 0 {
		t.Fatalf("BuildMCPConfig(nil) = (%+v, %v)", emptyCfg, err)
	}
	if _, err := BuildMCPConfig([]string{"server/*"}); err == nil {
		t.Fatal("BuildMCPConfig(wildcard) = nil, want error")
	}

	built, err := BuildMCPConfig([]string{
		"knowledge-catalog/search_entries",
		"google-developer-knowledge/search_documents",
		"google-developer-knowledge/get_documents",
		"google-developer-knowledge/search_documents",
	})
	if err != nil {
		t.Fatalf("BuildMCPConfig(valid) = %v", err)
	}
	if err := built.Validate(); err != nil {
		t.Fatalf("built.Validate() = %v", err)
	}
	if built.Count() != 3 || !built.HasTool("google-developer-knowledge", "get_documents") || built.HasTool("google-developer-knowledge", "missing") {
		t.Fatalf("built state unexpected: %+v", built)
	}
	wantTools := []string{
		"google-developer-knowledge/get_documents",
		"google-developer-knowledge/search_documents",
		"knowledge-catalog/search_entries",
	}
	if got := built.EnabledTools(); !slices.Equal(got, wantTools) {
		t.Fatalf("EnabledTools() = %v, want %v", got, wantTools)
	}

	cfg := Config{MCP: built}
	if cfg.IsDefault() {
		t.Fatal("Config with MCP tools reported IsDefault() = true")
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("cfg.Validate() = %v", err)
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var roundTrip Config
	if err := json.Unmarshal(raw, &roundTrip); err != nil {
		t.Fatalf("roundTrip Unmarshal = %v", err)
	}
	if !slices.Equal(roundTrip.MCP.EnabledTools(), wantTools) {
		t.Fatalf("roundTrip EnabledTools = %v, want %v", roundTrip.MCP.EnabledTools(), wantTools)
	}
	zeroRaw, _ := json.Marshal(Config{})
	if strings.Contains(string(zeroRaw), `"mcp"`) {
		t.Fatalf("zero Config marshaled mcp key: %s", zeroRaw)
	}

	invalidMCP := []MCPConfig{
		{Servers: []MCPServerConfig{{Name: "*", Tools: []string{"t"}}}},
		{Servers: []MCPServerConfig{{Name: "srv", Tools: []string{"a"}}, {Name: "srv", Tools: []string{"b"}}}},
		{Servers: []MCPServerConfig{{Name: "srv"}}},
		{Servers: []MCPServerConfig{{Name: "srv", Tools: []string{"*"}}}},
		{Servers: []MCPServerConfig{{Name: "srv", Tools: []string{"a", "a"}}}},
	}
	for _, bad := range invalidMCP {
		if err := (Config{MCP: bad}).Validate(); err == nil {
			t.Errorf("Config{MCP: %+v}.Validate() = nil, want error", bad)
		}
	}

	cat := MCPCatalog{
		Version: 1,
		Servers: []MCPServer{
			{Name: "google-developer-knowledge", Source: "standalone", Cached: true, Tools: []MCPTool{{Name: "search_documents"}, {Name: "get_documents"}}},
			{Name: "coderabbit_coderabbit", Source: "plugin", Plugin: "coderabbit", Cached: false},
		},
	}
	if cat.StandaloneCount() != 1 || cat.PluginCount() != 1 || cat.ToolCount() != 2 {
		t.Fatalf("catalog counts = (%d, %d, %d), want (1, 1, 2)", cat.StandaloneCount(), cat.PluginCount(), cat.ToolCount())
	}
}

func TestLimitsMaxTokensFingerprintInlineAndManifestOnly(t *testing.T) {
	t.Parallel()
	if got := (Config{}).EffectiveLimits().MaxTokens; got != DefaultMaxTokens {
		t.Fatalf("default MaxTokens = %d, want %d", got, DefaultMaxTokens)
	}
	cfg := Config{Limits: LimitsConfig{MaxTokens: 250_000}}
	if cfg.IsDefault() {
		t.Fatal("Config with MaxTokens reported IsDefault() = true")
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Config{MaxTokens: 250000}.Validate() = %v", err)
	}
	if got := cfg.EffectiveLimits().MaxTokens; got != 250_000 {
		t.Fatalf("EffectiveLimits().MaxTokens = %d, want 250000", got)
	}
	for _, bad := range []int64{-1, MaxConfigTokens + 1} {
		if err := (Config{Limits: LimitsConfig{MaxTokens: bad}}).Validate(); err == nil {
			t.Errorf("Config{MaxTokens: %d}.Validate() = nil, want error", bad)
		}
	}

	validFP := strings.Repeat("a", 64)
	if err := (Bundle{Version: 1, RecordID: "KW-1", MCPFingerprint: validFP}).Validate(); err != nil {
		t.Fatalf("Validate(valid fingerprint) = %v", err)
	}
	if err := (Bundle{Version: 1, RecordID: "KW-1", MCPFingerprint: "not-a-sha"}).Validate(); err == nil {
		t.Fatal("Validate(bad fingerprint) = nil, want error")
	}

	onlyOverflow := Bundle{
		Version:  1,
		RecordID: "KW-2",
		Attachments: []Attachment{
			{Name: "01-item.md", SourceID: "overflow:item-1", Kind: "text", SHA256: validFP},
		},
	}
	if onlyOverflow.HasNonOverflowAttachments() {
		t.Fatal("HasNonOverflowAttachments = true for overflow-only bundle")
	}
	withReal := onlyOverflow.Clone()
	withReal.Attachments = append(withReal.Attachments, Attachment{Name: "02-app.log", SourceID: "att:1", Kind: "text", SHA256: validFP})
	if !withReal.HasNonOverflowAttachments() {
		t.Fatal("HasNonOverflowAttachments = false when non-overflow attachment is present")
	}

	big := Bundle{Version: 1, RecordID: "KW-3"}
	for i := range 80 {
		id := fmt.Sprintf("item-%03d", i)
		name := fmt.Sprintf("%02d-item.md", i+1)
		big.Items = append(big.Items, Item{
			ID:         id,
			Kind:       "comment",
			Title:      "Comment " + id,
			Body:       strings.Repeat("x", 1800),
			StagedFile: name,
		})
		big.Attachments = append(big.Attachments, Attachment{
			Name:     name,
			SourceID: "overflow:" + id,
			Kind:     "text",
			Summary:  strings.Repeat("summary ", 30),
			SHA256:   validFP,
		})
	}
	bounded := big.InlineBounded(MaxInlineJSONBytes)
	raw, err := json.Marshal(bounded)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) > MaxInlineJSONBytes {
		t.Fatalf("InlineBounded marshaled to %d bytes, want <= %d", len(raw), MaxInlineJSONBytes)
	}

	b := Bundle{
		Version:  1,
		RecordID: "KW-4",
		Items: []Item{
			{ID: "c1", Kind: "comment", Title: "Short comment", Body: "concise body", StagedFile: "01-c1.md"},
			{ID: "c2", Kind: "mcp", Title: "Distilled fact", Ref: "docs/api", Body: "clipped body", Truncated: true, StagedFile: "02-c2.md"},
		},
		Attachments: []Attachment{
			{Name: "01-c1.md", SourceID: "overflow:c1", Kind: "text", SHA256: validFP},
			{Name: "02-c2.md", SourceID: "overflow:c2", Kind: "text", SHA256: validFP},
			{Name: "03-trace.log", SourceID: "ghfile:1", OrigName: "trace.log", Kind: "text", MIME: "text/plain", Size: 512, Summary: "error trace", SHA256: validFP},
		},
	}
	normal := FormatPromptOpts(b, "/tmp/agy-ctx-test", PromptOptions{})
	if !strings.Contains(normal, "concise body") {
		t.Fatalf("normal prompt missing inline body:\n%s", normal)
	}
	if strings.Contains(normal, "/tmp/agy-ctx-test/01-c1.md") {
		t.Fatalf("normal prompt unexpectedly printed overflow pointer for non-truncated item:\n%s", normal)
	}
	if !strings.Contains(normal, "Full text staged read-only at /tmp/agy-ctx-test/02-c2.md (inspect with read_file).") {
		t.Fatalf("normal prompt missing staged pointer for truncated item:\n%s", normal)
	}
	if strings.Contains(normal, "Attachments:\n- 01-c1.md") || strings.Contains(normal, "02-c2.md (text") {
		t.Fatalf("normal prompt listed internal overflow attachment under Attachments:\n%s", normal)
	}
	if !strings.Contains(normal, "trace.log (text, text/plain, 512 bytes) at /tmp/agy-ctx-test/03-trace.log — error trace") {
		t.Fatalf("normal prompt missing real attachment entry:\n%s", normal)
	}

	manifest := FormatPromptOpts(b, "/tmp/agy-ctx-test", PromptOptions{ManifestOnly: true})
	if strings.Contains(manifest, "concise body") || strings.Contains(manifest, "clipped body") {
		t.Fatalf("manifest prompt inlined item bodies when stagedDir was set:\n%s", manifest)
	}
	if !strings.Contains(manifest, "staged read-only at /tmp/agy-ctx-test/01-c1.md") || !strings.Contains(manifest, "staged read-only at /tmp/agy-ctx-test/02-c2.md") {
		t.Fatalf("manifest prompt missing staged paths:\n%s", manifest)
	}

	manifestNoDir := FormatPromptOpts(b, "", PromptOptions{ManifestOnly: true})
	if !strings.Contains(manifestNoDir, "concise body") {
		t.Fatalf("manifest prompt without stagedDir lost bounded inline preview:\n%s", manifestNoDir)
	}

	// Kind "discussion" items always render inline first with their staged read_file
	// pointer when truncated, even under ManifestOnly; non-discussion items stay
	// manifest-only; Hydrated: true links are omitted.
	discBundle := Bundle{
		Version:  1,
		RecordID: "KW-DISC",
		Items: []Item{
			{ID: "c1", Kind: "comment", Source: "jira", Body: "NOISY_COMMENT_BODY", StagedFile: "01-c1.md"},
			{ID: "discussion-1", Kind: "discussion", Source: "discussion", Title: "Open questions & reply #1", Author: "owner", Body: "OWNER_ANSWER_INLINE", Truncated: true, StagedFile: "02-discussion-1.md"},
			{ID: "m1", Kind: "mcp", Source: "mcp:docs/search", Body: "MCP_BODY", StagedFile: "04-m1.md"},
		},
		UnresolvedLinks: []Link{
			{URL: "https://docs.example.com/done", Host: "docs.example.com", Hydrated: true},
			{URL: "https://docs.example.com/todo", Host: "docs.example.com", Title: "Pending"},
		},
	}
	discOut := FormatPromptOpts(discBundle, "/tmp/ctx", PromptOptions{ManifestOnly: true})
	discIdx := strings.Index(discOut, "Owner Q&A and replan decisions:")
	ctxIdx := strings.Index(discOut, "Hydrated ticket context:")
	if discIdx < 0 || ctxIdx < 0 || discIdx >= ctxIdx {
		t.Fatalf("discussion section must appear before Hydrated ticket context:\n%s", discOut)
	}
	if !strings.Contains(discOut, "OWNER_ANSWER_INLINE") || !strings.Contains(discOut, "/tmp/ctx/02-discussion-1.md") {
		t.Fatalf("discussion item missing inline body or staged pointer:\n%s", discOut)
	}
	if strings.Contains(discOut, "NOISY_COMMENT_BODY") || !strings.Contains(discOut, "01-c1.md") || strings.Contains(discOut, "MCP_BODY") || !strings.Contains(discOut, "04-m1.md") {
		t.Fatalf("non-discussion items should stay manifest-only:\n%s", discOut)
	}
	if strings.Contains(discOut, "docs.example.com/done") || !strings.Contains(discOut, "docs.example.com/todo (not fetched)") {
		t.Fatalf("External links filter failed:\n%s", discOut)
	}
	onlyHydrated := Bundle{
		Version:         1,
		RecordID:        "KW-HYD",
		UnresolvedLinks: []Link{{URL: "https://docs.example.com/done", Host: "docs.example.com", Hydrated: true}},
	}
	if got := FormatPromptOpts(onlyHydrated, "/tmp/ctx", PromptOptions{ManifestOnly: true}); got != "" {
		t.Fatalf("bundle with only hydrated links rendered %q, want empty", got)
	}

	// InlineBounded trims optional metadata before touching user attachments and
	// never drops accepted user attachment manifests.
	maxUserAtts := Bundle{Version: 1, RecordID: "KW-5"}
	for i := range MaxConfigFiles {
		maxUserAtts.Attachments = append(maxUserAtts.Attachments, Attachment{
			Name:     fmt.Sprintf("%012x-shot-%03d.png", i+1, i+1),
			OrigName: fmt.Sprintf("screenshot-with-long-name-%03d.png", i+1),
			SourceID: fmt.Sprintf("jira:%d", i+1),
			Source:   "jira",
			MIME:     "image/png",
			Kind:     "image",
			Size:     2048,
			SHA256:   validFP,
			URL:      fmt.Sprintf("https://acme.atlassian.net/rest/api/3/attachment/content/%d", i+1),
			Summary:  strings.Repeat("metadata ", 25),
		})
	}
	maxUserAtts.Attachments = append(maxUserAtts.Attachments, Attachment{
		Name:          "archive.zip",
		OrigName:      "archive.zip",
		Kind:          "skipped",
		MIME:          "application/zip",
		Size:          4096,
		SkippedReason: "unsupported archive",
	})
	boundedUsers := maxUserAtts.InlineBounded(MaxInlineJSONBytes)
	rawUsers, err := json.Marshal(boundedUsers)
	if err != nil {
		t.Fatal(err)
	}
	if len(rawUsers) > MaxInlineJSONBytes {
		t.Fatalf("InlineBounded(200 user attachments) marshaled to %d bytes, want <= %d", len(rawUsers), MaxInlineJSONBytes)
	}
	if len(boundedUsers.Attachments) != MaxConfigFiles {
		t.Fatalf("InlineBounded(200 user attachments) kept %d attachments, want %d", len(boundedUsers.Attachments), MaxConfigFiles)
	}
	if err := boundedUsers.Validate(); err != nil {
		t.Fatalf("InlineBounded(200 user attachments) Validate = %v", err)
	}

	// Dropping skipped attachment notices frees space without stripping metadata
	// from accepted user attachments when that alone fits maxBytes.
	skipTrim := Bundle{
		Version:  1,
		RecordID: "KW-6",
		Attachments: []Attachment{
			{Name: "01-keep.png", OrigName: "keep.png", Kind: "image", MIME: "image/png", Size: 128, SHA256: validFP, Summary: "important"},
			{Name: "02-drop.zip", OrigName: "drop.zip", Kind: "skipped", MIME: "application/zip", Size: 999, SkippedReason: strings.Repeat("reason ", 60)},
		},
	}
	skipBounded := skipTrim.InlineBounded(500)
	if len(skipBounded.Attachments) != 1 || skipBounded.Attachments[0].Summary != "important" {
		t.Fatalf("skipTrim.InlineBounded(500) = %+v, want accepted attachment with Summary intact", skipBounded.Attachments)
	}

	// Even when accepted user attachment manifests alone exceed maxBytes, all
	// accepted user attachment manifests are preserved and render cleanly.
	tiny := boundedUsers.InlineBounded(200)
	if len(tiny.Attachments) != MaxConfigFiles {
		t.Fatalf("InlineBounded(200) dropped user attachments: got %d, want %d", len(tiny.Attachments), MaxConfigFiles)
	}
	strippedPrompt := FormatPrompt(Bundle{
		Version:     1,
		RecordID:    "KW-5",
		Attachments: tiny.Attachments[:1],
	}, "/tmp/agy-ctx-test")
	wantLine := fmt.Sprintf("- %s (image, 2048 bytes) at /tmp/agy-ctx-test/%s", tiny.Attachments[0].Name, tiny.Attachments[0].Name)
	if !strings.Contains(strippedPrompt, wantLine) {
		t.Fatalf("stripped attachment prompt = %q, want %q", strippedPrompt, wantLine)
	}
}

func TestStripMarkdownCode(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "plain text unchanged",
			in:   "See #120 and https://example.com/a",
			want: "See #120 and https://example.com/a",
		},
		{
			name: "inline backtick span replaced with space",
			in:   "Check `CLI Verify #1` and `https://app.coderabbit.ai/...` then #120",
			want: "Check   and   then #120",
		},
		{
			name: "multi-backtick inline span containing single backtick",
			in:   "Example ``see `https://example.com/fake` and #1`` done",
			want: "Example   done",
		},
		{
			name: "adjacent tokens do not merge around inline code",
			in:   "foo`#1`bar",
			want: "foo bar",
		},
		{
			name: "unmatched backtick left literal and stops at blank line",
			in:   "Unmatched `tick\n\nNext paragraph https://example.com/real `ok`",
			want: "Unmatched `tick\n\nNext paragraph https://example.com/real  ",
		},
		{
			name: "backtick fenced code block stripped",
			in:   "Before #10\n```go\n// #1 https://example.com/in-fence\n```\nAfter #20",
			want: "Before #10\n\n\n\nAfter #20",
		},
		{
			name: "tilde fenced code block stripped",
			in:   "Before\n~~~\n#2 https://example.com/in-tilde\n~~~\nAfter",
			want: "Before\n\n\n\nAfter",
		},
		{
			name: "four-backtick fence encloses three-backtick lines",
			in:   "Start\n````md\n```\n#1\n```\n````\nEnd #42",
			want: "Start\n\n\n\n\n\nEnd #42",
		},
		{
			name: "backtick in info string treated as inline span not fence",
			in:   "```#1``` and #2",
			want: "  and #2",
		},
		{
			name: "quoted fenced code ends when quote ends",
			in:   "> ```\n> #1\nOutside #2",
			want: "\n\nOutside #2",
		},
		{
			name: "unclosed fence strips to end",
			in:   "Keep #5\n```\n#1\n#2",
			want: "Keep #5\n\n\n",
		},
		{
			name: "multiline inline code preserves newline boundary",
			in:   "Before `line1\n#1` After",
			want: "Before \n After",
		},
		{
			name: "escaped backticks do not open spans while backslashes inside spans stay literal",
			in:   "See \\` https://example.com/live \\` and `code\\` and \\\\`#1`",
			want: "See \\` https://example.com/live \\` and   and \\\\ ",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := StripMarkdownCode(tc.in); got != tc.want {
				t.Fatalf("StripMarkdownCode(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestIsPlaceholderURL(t *testing.T) {
	t.Parallel()
	tests := []struct {
		raw  string
		want bool
	}{
		{"", false},
		{"https://app.coderabbit.ai/...", true},
		{"(https://app.coderabbit.ai/...)", true},
		{"https://app.coderabbit.ai/…", true},
		{"https://example.com/.../details", true},
		{"https://example.com/…/details", true},
		{"https://example.com/...?q=1", true},
		{"https://example.com/reviews...", true},
		{"https://github.com/<owner>/<repo>/issues/1", true},
		{"https://api.example.com/{org}/{repo}", true},
		{"https://example.com/items?id=<id>", true},
		{"https://example.com/items?id={id}", true},
		{"https://example.com/page#{section}", true},
		{"https://example.com/page#<section>", true},
		{"https://example.com/page#L10", false},
		{"https://acme.atlassian.net/wiki/spaces/ENG/pages/123.", false},
		{"https://github.com/owner/repo/compare/abc123...def456", false},
		{"https://example.com/assets/...notes.md", false},
		{"https://example.com/search?q=/...", false},
		{"https://example.com/api?filter={}", false},
		{"https://app.coderabbit.ai/prs/123", false},
	}
	for _, tc := range tests {
		if got := IsPlaceholderURL(tc.raw); got != tc.want {
			t.Errorf("IsPlaceholderURL(%q) = %v, want %v", tc.raw, got, tc.want)
		}
	}
}

func TestExtractURLsSkipsCodeAndPlaceholders(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		in   string
		want []string
	}{
		{
			name: "skips inline and fenced code URLs",
			in: "Inline `https://app.coderabbit.ai/...` and `https://example.com/in-code`.\n" +
				"```text\nhttps://example.com/in-fence\n```\n" +
				"Real: https://example.com/real.",
			want: []string{"https://example.com/real"},
		},
		{
			name: "skips bare ellipsis and angle/brace template URLs",
			in: "Placeholders: https://app.coderabbit.ai/... " +
				"https://github.com/<owner>/<repo>/issues/1 " +
				"https://<host>/path " +
				"https://example.com/<placeholder> " +
				"https://example.com/item-<id> " +
				"https://example.com/page#<section> " +
				"https://example.com/page#{section} " +
				"https://example.com/items?id=<id> " +
				"https://example.com/items/<p>/details</p> " +
				"https://api.example.com/{org}/{repo} " +
				"Concrete: https://github.com/o/r/compare/a...b and https://example.com/assets/...notes.md",
			want: []string{
				"https://github.com/o/r/compare/a...b",
				"https://example.com/assets/...notes.md",
			},
		},
		{
			name: "preserves URLs adjacent to HTML markup and autolinks",
			in: "<p>See https://example.com/in-p</p> " +
				"https://example.com/guide<sup>#1</sup> " +
				"https://example.com/<br> " +
				"https://example.com/foo<https://other.example.com/bar>",
			want: []string{
				"https://example.com/in-p",
				"https://example.com/guide",
				"https://example.com/",
				"https://example.com/foo",
				"https://other.example.com/bar",
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := ExtractURLs(tc.in)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("ExtractURLs = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestInlineBoundedEvictionPriority(t *testing.T) {
	t.Parallel()
	b := Bundle{
		Version: 1,
		Items: []Item{
			{Source: "mcp:confluence", Kind: "doc", Title: "MCP Doc", Body: strings.Repeat("m", 400)},
			{Source: "jira", Kind: "comment", Title: "Old Comment", Body: strings.Repeat("c", 400)},
			{Source: "jira", Kind: "linked_issue", Title: "Linked Issue", Body: strings.Repeat("l", 400)},
			{Source: "jira", Kind: "comment", Title: "New Comment", Body: strings.Repeat("n", 400)},
		},
	}
	// After inlineBodyTightBytes clipping each item is ~200B JSON, so 600B forces
	// dropping both comments while keeping Linked Issue and MCP Doc.
	bounded := b.InlineBounded(600)
	if encodedSize(bounded) > 600 {
		t.Fatalf("encoded size %d exceeds maxBytes 600", encodedSize(bounded))
	}
	var titles []string
	for _, it := range bounded.Items {
		titles = append(titles, it.Title)
	}
	if !slices.Contains(titles, "MCP Doc") {
		t.Fatalf("MCP item evicted too early; kept=%v", titles)
	}
	if slices.Contains(titles, "Old Comment") {
		t.Fatalf("oldest native comment should have been evicted first; kept=%v", titles)
	}
	// Tighter budget (300B) drops Linked Issue before the MCP doc.
	tight := b.InlineBounded(300)
	if encodedSize(tight) > 300 {
		t.Fatalf("encoded size %d exceeds maxBytes 300", encodedSize(tight))
	}
	if len(tight.Items) == 0 || tight.Items[0].Title != "MCP Doc" {
		t.Fatalf("expected MCP Doc to survive native eviction; got=%+v", tight.Items)
	}
}

func TestInlineBoundedProtectsDiscussionItems(t *testing.T) {
	t.Parallel()
	b := Bundle{
		Version:  1,
		RecordID: "KW-DISC-EVICT",
		Items: []Item{
			{ID: "c1", Kind: "comment", Source: "jira", Body: strings.Repeat("c", 600), StagedFile: "01-c1.md"},
			{ID: "doc1", Kind: "linked_issue", Source: "jira", Body: strings.Repeat("d", 600), StagedFile: "02-doc1.md"},
			{ID: "m1", Kind: "mcp", Source: "mcp:docs/get", Body: strings.Repeat("m", 600), StagedFile: "03-m1.md"},
			{ID: "discussion-1", Kind: "discussion", Source: "discussion", Title: "Open questions & reply #1", Author: "owner", Body: "KEEP_OWNER_QA_PREVIEW " + strings.Repeat("q", 1200), StagedFile: "04-discussion-1.md"},
		},
	}
	tight := b.InlineBounded(1400)
	if len(tight.Items) == 0 || !IsDiscussionItem(tight.Items[len(tight.Items)-1]) {
		t.Fatalf("expected discussion item to survive eviction last; got=%+v", tight.Items)
	}
	disc := tight.Items[len(tight.Items)-1]
	if !strings.HasPrefix(disc.Body, "KEEP_OWNER_QA_PREVIEW") || !disc.Truncated {
		t.Fatalf("discussion item body should stay inline (tight preview) with Truncated=true, got=%+v", disc)
	}
}

func TestInlineBoundedEvictsNonDiscussionOverflowFirst(t *testing.T) {
	t.Parallel()
	fp := strings.Repeat("a", 64)
	b := Bundle{
		Version:  1,
		RecordID: "KW-DISC-OV",
		Items: []Item{
			{ID: "discussion-1", Kind: "discussion", Source: "discussion", Body: "ok", StagedFile: "bbbbbbbbbbbb-discussion-1.md"},
		},
		Attachments: []Attachment{
			{Name: "aaaaaaaaaaaa-old.md", SourceID: "overflow:c1", Kind: "text", SHA256: fp},
			// Newly appended discussion overflow attachment at the END of the slice.
			{Name: "bbbbbbbbbbbb-discussion-1.md", SourceID: "overflow:discussion-1", Kind: "text", SHA256: fp},
		},
	}
	target := encodedSize(b) - 100
	bounded := b.InlineBounded(target)
	if len(bounded.Items) != 1 || bounded.Items[0].StagedFile != "bbbbbbbbbbbb-discussion-1.md" {
		t.Fatalf("discussion StagedFile should survive non-discussion overflow eviction: %+v", bounded.Items)
	}
	for _, att := range bounded.Attachments {
		if att.Name == "aaaaaaaaaaaa-old.md" {
			t.Fatalf("older non-discussion overflow should have been evicted first: %+v", bounded.Attachments)
		}
	}
}

func TestTriageItemPromptInlineAndEvictionOrder(t *testing.T) {
	t.Parallel()
	if !IsTriageItem(Item{Kind: "triage"}) || !IsTriageItem(Item{Kind: "TRIAGE"}) || IsTriageItem(Item{Kind: "comment", Source: "triage"}) {
		t.Fatal("IsTriageItem classification mismatch")
	}

	b := Bundle{
		Version:  1,
		RecordID: "KW-TRIAGE",
		Items: []Item{
			{ID: "c1", Kind: "comment", Source: "jira", Body: "NOISY_COMMENT", StagedFile: "01-c1.md"},
			{ID: "discussion-1", Kind: "discussion", Source: "discussion", Title: "Open questions & reply #1", Author: "owner", Body: "OWNER_QA_BODY"},
			{ID: "triage-notes", Kind: "triage", Source: "triage", Title: "Triage codebase notes", Author: "triage", Body: "Relevant files:\n- internal/api/handler.go\n\nNotes:\nTRIAGE_INLINE_NOTE", Truncated: true, StagedFile: "02-triage-notes.md"},
			{ID: "m1", Kind: "mcp", Source: "mcp:docs/get", Body: "MCP_BODY", StagedFile: "03-m1.md"},
		},
	}
	out := FormatPromptOpts(b, "/tmp/ctx", PromptOptions{ManifestOnly: true})
	discIdx := strings.Index(out, "Owner Q&A and replan decisions:")
	triageIdx := strings.Index(out, "Triage codebase notes:")
	ctxIdx := strings.Index(out, "Hydrated ticket context:")
	if discIdx < 0 || triageIdx < 0 || ctxIdx < 0 || !(discIdx < triageIdx && triageIdx < ctxIdx) {
		t.Fatalf("unexpected section ordering:\n%s", out)
	}
	if !strings.Contains(out, "TRIAGE_INLINE_NOTE") || !strings.Contains(out, "/tmp/ctx/02-triage-notes.md") {
		t.Fatalf("triage item missing inline body or staged pointer:\n%s", out)
	}
	if strings.Contains(out, "NOISY_COMMENT") || strings.Contains(out, "MCP_BODY") {
		t.Fatalf("non-discussion/non-triage items should remain manifest-only:\n%s", out)
	}

	// Eviction order: native comment -> other native -> triage -> MCP -> discussion.
	evict := Bundle{
		Version:  1,
		RecordID: "KW-EVICT",
		Items: []Item{
			{ID: "c1", Kind: "comment", Source: "jira", Body: strings.Repeat("c", 600)},
			{ID: "l1", Kind: "linked_issue", Source: "jira", Body: strings.Repeat("l", 600)},
			{ID: "triage-notes", Kind: "triage", Source: "triage", Body: "TRIAGE_KEEP " + strings.Repeat("t", 1500), StagedFile: "01-triage.md"},
			{ID: "m1", Kind: "mcp", Source: "mcp:docs/get", Body: strings.Repeat("m", 600)},
			{ID: "discussion-1", Kind: "discussion", Source: "discussion", Body: "DISC_KEEP " + strings.Repeat("d", 600)},
		},
	}
	// Medium budget keeps triage tightened (<= 1024 B + ellipsis) while shedding comments/linked.
	mid := evict.InlineBounded(2200)
	var hasTriage, hasDisc bool
	for _, it := range mid.Items {
		if IsTriageItem(it) {
			hasTriage = true
			if !strings.HasPrefix(it.Body, "TRIAGE_KEEP") || !it.Truncated {
				t.Fatalf("triage item should tighten cleanly: %+v", it)
			}
		}
		if IsDiscussionItem(it) {
			hasDisc = true
		}
	}
	if !hasTriage || !hasDisc {
		t.Fatalf("expected triage and discussion to survive medium eviction: %+v", mid.Items)
	}
	// Tight budget drops triage before MCP and discussion.
	tight := evict.InlineBounded(1000)
	for _, it := range tight.Items {
		if IsTriageItem(it) {
			t.Fatalf("triage should evict before MCP and discussion under tight budget: %+v", tight.Items)
		}
	}
	if len(tight.Items) == 0 || !IsDiscussionItem(tight.Items[len(tight.Items)-1]) {
		t.Fatalf("discussion should survive tight eviction: %+v", tight.Items)
	}
}
