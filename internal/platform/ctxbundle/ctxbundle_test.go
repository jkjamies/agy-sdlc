package ctxbundle

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func boolPtr(v bool) *bool { return &v }

func TestConfigDefaultsAndValidation(t *testing.T) {
	var cfg Config
	if !cfg.IsDefault() {
		t.Fatal("zero Config should report IsDefault() = true")
	}
	if !cfg.NativeEnabled() || !cfg.JiraCommentsEnabled() || !cfg.JiraLinksEnabled() || !cfg.JiraAttachmentsEnabled() || !cfg.GitHubCommentsEnabled() || !cfg.GitHubLinksEnabled() || !cfg.GitHubImagesEnabled() {
		t.Fatal("default Config should enable all Layer 1 native features")
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("default Validate() = %v", err)
	}
	lim := cfg.EffectiveLimits()
	if lim.MaxFileBytes != DefaultMaxFileBytes || lim.MaxTotalBytes != DefaultMaxTotalBytes || lim.MaxFiles != DefaultMaxFiles {
		t.Fatalf("EffectiveLimits() = %+v, want defaults", lim)
	}

	cfg.Native.Off = true
	if cfg.NativeEnabled() || cfg.JiraCommentsEnabled() || cfg.GitHubImagesEnabled() {
		t.Fatal("Native.Off = true should disable all Layer 1 features")
	}
	cfg.Native.Off = false
	cfg.Native.JiraAttachments = boolPtr(false)
	if cfg.JiraAttachmentsEnabled() || !cfg.JiraCommentsEnabled() {
		t.Fatal("JiraAttachments = false should only disable Jira attachments")
	}
	if cfg.IsDefault() {
		t.Fatal("modified Config should report IsDefault() = false")
	}

	bad := []Config{
		{Limits: LimitsConfig{MaxFileMB: -1}},
		{Limits: LimitsConfig{MaxFileMB: 501}},
		{Limits: LimitsConfig{MaxTotalMB: 2001}},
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

	bad := Bundle{Version: 1, Attachments: []Attachment{{Name: got, Kind: "text", Size: 10, SHA256: sha}}}
	if err := bad.Validate(); err == nil {
		t.Fatal("Validate missing RecordID with attachments = nil, want error")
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
