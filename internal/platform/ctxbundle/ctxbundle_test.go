package ctxbundle

import (
	"encoding/json"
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
	prompt := FormatPrompt(b, "/tmp/sdlc-ctx-123")
	if !strings.Contains(prompt, "/tmp/sdlc-ctx-123/bbbbbbbbbbbb-shot.png") || !strings.Contains(prompt, "skipped: unsupported archive") {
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
		{Servers: []MCPServerConfig{{Name: "srv", Mode: "all", Tools: []string{"a"}}}},
		{Servers: []MCPServerConfig{{Name: "srv", Tools: []string{"*"}}}},
		{Servers: []MCPServerConfig{{Name: "srv", Tools: []string{"a", "a"}}}},
	}
	for _, bad := range invalidMCP {
		if err := (Config{MCP: bad}).Validate(); err == nil {
			t.Errorf("Config{MCP: %+v}.Validate() = nil, want error", bad)
		}
	}

	if !ValidMCPMode(MCPModeLinks) || !ValidMCPMode(MCPModeTicket) || ValidMCPMode("") || ValidMCPMode("all") {
		t.Fatal("ValidMCPMode returned unexpected result")
	}
	if built.HasTicketMode() || built.ServerMode("knowledge-catalog") != MCPModeLinks || built.ServerMode("missing") != MCPModeLinks {
		t.Fatalf("default mode helpers unexpected: %+v", built)
	}
	withModes, err := BuildMCPConfigWithModes(
		[]string{"knowledge-catalog/search_entries", "google-developer-knowledge/search_documents"},
		map[string]string{
			"knowledge-catalog":          MCPModeTicket,
			"google-developer-knowledge": MCPModeLinks,
			"unused-server":              MCPModeTicket,
		},
	)
	if err != nil {
		t.Fatalf("BuildMCPConfigWithModes = %v", err)
	}
	if !withModes.HasTicketMode() || withModes.ServerMode("knowledge-catalog") != MCPModeTicket || withModes.ServerMode("google-developer-knowledge") != MCPModeLinks {
		t.Fatalf("withModes mode helpers unexpected: %+v", withModes)
	}
	if withModes.Servers[0].Name != "google-developer-knowledge" || withModes.Servers[0].Mode != "" || withModes.Servers[1].Name != "knowledge-catalog" || withModes.Servers[1].Mode != MCPModeTicket {
		t.Fatalf("withModes.Servers = %+v, want omitted links mode and persisted ticket mode", withModes.Servers)
	}
	if _, err := BuildMCPConfigWithModes([]string{"srv/tool"}, map[string]string{"srv": "bogus"}); err == nil {
		t.Fatal("BuildMCPConfigWithModes(bogus mode) = nil, want error")
	}
	if _, err := BuildMCPConfigWithModes([]string{"srv/tool"}, map[string]string{"*": MCPModeTicket}); err == nil {
		t.Fatal("BuildMCPConfigWithModes(invalid server) = nil, want error")
	}
	if err := (MCPConfig{Servers: []MCPServerConfig{{Name: "srv", Mode: MCPModeLinks, Tools: []string{"a"}}}}).Validate(); err != nil {
		t.Fatalf("explicit links mode Validate = %v", err)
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

func TestClassifyReadOnlyHint(t *testing.T) {
	cases := []struct {
		name, desc string
		want       bool
	}{
		{"", "anything", false},
		{"search_documents", "Search developer docs", true},
		{"get_entry", "Fetch a catalog entry", true},
		{"list_items", "List items", true},
		{"read_file", "Read a document", true},
		{"get_and_update", "Fetches entry", false},
		{"list_entries", "Creates or updates entries", false},
		{"create_entry", "Create an entry", false},
		{"answer_query", "Answer a read-only question", true},
	}
	for _, tc := range cases {
		if got := ClassifyReadOnlyHint(tc.name, tc.desc); got != tc.want {
			t.Errorf("ClassifyReadOnlyHint(%q, %q) = %v, want %v", tc.name, tc.desc, got, tc.want)
		}
	}
}
