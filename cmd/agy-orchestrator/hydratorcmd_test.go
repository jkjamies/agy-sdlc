package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/hydrator/hydrator"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/orchestrator"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
	"github.com/jkjamies/agy-sdlc/internal/planner/planner"
	"github.com/jkjamies/agy-sdlc/internal/platform/agy"
	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

type fakeAgyCLI struct {
	MCPOut      string `json:"mcp_out"`
	MCPCode     int    `json:"mcp_code"`
	PluginOut   string `json:"plugin_out"`
	PluginCode  int    `json:"plugin_code"`
	TurnOut     string `json:"turn_out,omitempty"`
	TurnCode    int    `json:"turn_code,omitempty"`
	CaptureFile string `json:"capture_file,omitempty"`
}

func TestMain(m *testing.M) {
	switch filepath.Base(os.Args[0]) {
	case "agy":
		os.Exit(runFakeAgyCLI(os.Args[1:]))
	}
	os.Exit(m.Run())
}

func runFakeAgyCLI(args []string) int {
	var fixturePath string
	if filepath.IsAbs(os.Args[0]) {
		p := filepath.Join(filepath.Dir(os.Args[0]), "agy.fixture.json")
		if _, err := os.Stat(p); err == nil {
			fixturePath = p
		}
	}
	if fixturePath == "" {
		for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
			p := filepath.Join(dir, "agy.fixture.json")
			if _, err := os.Stat(p); err == nil {
				fixturePath = p
				break
			}
		}
	}
	if fixturePath == "" {
		return 1
	}
	b, err := os.ReadFile(fixturePath)
	if err != nil {
		return 1
	}
	var fix fakeAgyCLI
	if err := json.Unmarshal(b, &fix); err != nil {
		return 1
	}
	if len(args) >= 2 && args[0] == "mcp" && args[1] == "list" {
		fmt.Print(fix.MCPOut)
		return fix.MCPCode
	}
	if len(args) >= 2 && args[0] == "plugin" && args[1] == "list" {
		fmt.Print(fix.PluginOut)
		return fix.PluginCode
	}
	if slices.Contains(args, "-p") {
		if fix.CaptureFile != "" {
			raw, _ := json.Marshal(args)
			_ = os.WriteFile(fix.CaptureFile, raw, 0o600)
		}
		fmt.Print(fix.TurnOut)
		return fix.TurnCode
	}
	return 1
}

func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	orig := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	defer func() { os.Stdout = orig }()
	fn()
	_ = w.Close()
	b, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	_ = r.Close()
	return string(b)
}

func TestHydratorCommandStatusSetAndReset(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if code, err := initCmd([]string{"--client-id", "Iv23liTEST", "--owner", "jkjamies"}); code != 0 || err != nil {
		t.Fatalf("init = %d, %v", code, err)
	}
	orchPath := filepath.Join(home, ".agy-sdlc", "orchestrator.json")

	if code, err := hydratorCmd([]string{"status"}); code != 0 || err != nil {
		t.Fatalf("hydrator status = %d, %v", code, err)
	}
	if code, err := hydratorCmd([]string{"bogus"}); code == 0 || err == nil {
		t.Fatalf("hydrator bogus = %d, %v; want error", code, err)
	}
	if code, err := hydratorCmd([]string{"set"}); code == 0 || err == nil {
		t.Fatalf("hydrator set (no flags) = %d, %v; want error", code, err)
	}
	if code, err := hydratorCmd([]string{"set", "--max-file-mb", "9999"}); code == 0 || err == nil {
		t.Fatalf("hydrator set (invalid max-file-mb) = %d, %v; want error", code, err)
	}
	if code, err := hydratorCmd([]string{"set", "--max-file-mb", "20", "--max-total-mb", "10", "--max-files", "5"}); code == 0 || err == nil {
		t.Fatalf("hydrator set (max_total < max_file) = %d, %v; want error", code, err)
	}

	setArgs := []string{
		"set",
		"--max-file-mb", "20",
		"--max-total-mb", "100",
		"--max-files", "12",
		"--max-tokens", "250000",
	}
	if code, err := hydratorCmd(setArgs); code != 0 || err != nil {
		t.Fatalf("hydrator set = %d, %v", code, err)
	}
	cfg, err := loadConfig(orchPath)
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	hc := cfg.hydratorConfig()
	if hc.Limits.MaxFileMB != 20 || hc.Limits.MaxTotalMB != 100 || hc.Limits.MaxFiles != 12 || hc.Limits.MaxTokens != 250000 {
		t.Fatalf("unexpected limits: %+v", hc.Limits)
	}

	// Strict schema validation rejects unknown hydrator keys.
	if _, err := parseConfig([]byte(`{"hydrator":{"bogus":true}}`), orchPath); err == nil {
		t.Fatal("parseConfig(unknown hydrator key) = nil, want error")
	}

	// Resetting every changed option back to defaults removes the "hydrator" block.
	resetArgs := []string{
		"set",
		"--max-file-mb", "0",
		"--max-total-mb", "0",
		"--max-files", "0",
		"--max-tokens", "0",
	}
	if code, err := hydratorCmd(resetArgs); code != 0 || err != nil {
		t.Fatalf("hydrator reset = %d, %v", code, err)
	}
	raw, err := os.ReadFile(orchPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"hydrator"`) {
		t.Fatalf("orchestrator.json still contains hydrator after reset:\n%s", raw)
	}
}

func TestHydratorMCPCommandsAndPreservation(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if code, err := initCmd([]string{"--client-id", "Iv23liTEST", "--owner", "jkjamies"}); code != 0 || err != nil {
		t.Fatalf("init = %d, %v", code, err)
	}
	orchPath := filepath.Join(home, ".agy-sdlc", "orchestrator.json")
	ownDir := filepath.Join(home, ".agy-sdlc", "orchestrator")

	// Before sync, mcp status succeeds without launching agy.
	t.Setenv("PATH", t.TempDir())
	if code, err := hydratorCmd([]string{"mcp", "status"}); code != 0 || err != nil {
		t.Fatalf("hydrator mcp status (before sync) = %d, %v", code, err)
	}

	// Set up fake agy binary (no shell wrapper) + standalone/plugin configs + cached schemas + stale dir.
	binDir := t.TempDir()
	fakeToken := "ghp_" + strings.Repeat("b2C3", 9)
	fixRaw, err := json.Marshal(fakeAgyCLI{
		MCPOut:    "NAME\tTYPE\tSTATUS\tCOMMAND\ngoogle-developer-knowledge\thttp\tenabled\thttps://u:" + fakeToken + "@example.com/mcp\n",
		PluginOut: "NAME\tSTATUS\ncoderabbit\tenabled\n",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "agy.fixture.json"), fixRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(exe, filepath.Join(binDir, "agy")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)

	writeTestFile := func(rel, body string) {
		t.Helper()
		p := filepath.Join(home, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeTestFile(".gemini/config/plugins/coderabbit/mcp_config.json", `{"mcpServers":{"coderabbit":{"url":"https://example.com"}}}`)
	writeTestFile(".gemini/antigravity/mcp/google-developer-knowledge/search_documents.json", `{"name":"search_documents","description":"Search developer docs"}`)
	writeTestFile(".gemini/antigravity/mcp/google-developer-knowledge/create_note.json", `{"name":"create_note","description":"Create a note"}`)
	writeTestFile(".gemini/antigravity/mcp/StitchMCP/old.json", `{"name":"old"}`)

	if code, err := hydratorCmd([]string{"mcp", "sync"}); code != 0 || err != nil {
		t.Fatalf("hydrator mcp sync = %d, %v", code, err)
	}
	catPath := hydrator.MCPCatalogPath(ownDir)
	if info, err := os.Stat(catPath); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("catalog stat = %v, %v; want mode 0600", info, err)
	}
	catRaw, err := os.ReadFile(catPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(catRaw), fakeToken) {
		t.Fatalf("catalog leaked token: %s", catRaw)
	}

	// Setup.State reads only from the cached catalog without calling agy.
	t.Setenv("PATH", t.TempDir())
	statusOut := captureStdout(t, func() {
		if code, err := hydratorCmd([]string{"mcp", "status"}); code != 0 || err != nil {
			t.Fatalf("hydrator mcp status (after sync) = %d, %v", code, err)
		}
	})
	if !strings.Contains(statusOut, "google-developer-knowledge") || !strings.Contains(statusOut, "catalog: 2 tools") {
		t.Fatalf("hydrator mcp status output = %q, want synced catalog summary", statusOut)
	}
	if code, err := hydratorCmd([]string{"mcp", "set", "--tool", "google-developer-knowledge/search_documents", "--tool", "coderabbit_coderabbit/get_architecture_capabilities"}); code != 0 || err != nil {
		t.Fatalf("hydrator mcp set = %d, %v", code, err)
	}
	if code, err := hydratorCmd([]string{"set", "--max-file-mb", "25", "--max-tokens", "300000"}); code != 0 || err != nil {
		t.Fatalf("hydrator set (preserving mcp) = %d, %v", code, err)
	}
	cfg, err := loadConfig(orchPath)
	if err != nil {
		t.Fatal(err)
	}
	hc := cfg.hydratorConfig()
	if hc.Limits.MaxFileMB != 25 || hc.Limits.MaxTokens != 300000 || hc.MCP.Count() != 2 {
		t.Fatalf("after limits save: Limits=%+v MCP=%+v", hc.Limits, hc.MCP)
	}
	hydStatusOut := captureStdout(t, func() {
		if code, err := hydratorCmd([]string{"status"}); code != 0 || err != nil {
			t.Fatalf("hydrator status = %d, %v", code, err)
		}
	})
	if !strings.Contains(hydStatusOut, "max tokens: 300000") || !strings.Contains(hydStatusOut, "google-developer-knowledge/search_documents") {
		t.Fatalf("hydrator status output unexpected:\n%s", hydStatusOut)
	}
	mcpStatusOut := captureStdout(t, func() {
		if code, err := hydratorCmd([]string{"mcp", "status"}); code != 0 || err != nil {
			t.Fatalf("hydrator mcp status = %d, %v", code, err)
		}
	})
	if !strings.Contains(mcpStatusOut, "google-developer-knowledge/search_documents") || strings.Contains(mcpStatusOut, "scope:") {
		t.Fatalf("hydrator mcp status output unexpected:\n%s", mcpStatusOut)
	}

	// Setup helper State() & Hydrator() preserve MCP and load cached catalog cleanly.
	_, e := newFlags("serve")
	s := &setup{e: e}
	st := s.State()
	if !st.Hydrator.MCP.Synced || st.Hydrator.MCP.EnabledCount != 2 || st.Hydrator.MCP.StaleCacheDirs != 1 || len(st.Hydrator.MCP.Servers) != 2 || len(st.Hydrator.MCP.UnlistedEnabled) != 1 {
		t.Fatalf("setup State().Hydrator.MCP = %+v", st.Hydrator.MCP)
	}
	if st.Hydrator.MaxTokens != "300000" || st.Hydrator.DefaultTokens != ctxbundle.DefaultMaxTokens {
		t.Fatalf("setup State().Hydrator tokens = (%q, %d)", st.Hydrator.MaxTokens, st.Hydrator.DefaultTokens)
	}
	if st.Hydrator.MCP.UnlistedEnabled[0].Server != "coderabbit_coderabbit" {
		t.Fatalf("setup State().Hydrator.MCP.UnlistedEnabled = %+v", st.Hydrator.MCP.UnlistedEnabled)
	}

	// Replacing MCP tools preserves Limits.
	if code, err := hydratorCmd([]string{"mcp", "set", "--tool", "google-developer-knowledge/search_documents"}); code != 0 || err != nil {
		t.Fatalf("hydrator mcp set replace = %d, %v", code, err)
	}
	cfg, _ = loadConfig(orchPath)
	if cfg.hydratorConfig().Limits.MaxFileMB != 25 || cfg.hydratorConfig().MCP.Count() != 1 {
		t.Fatalf("after mcp replace: %+v", cfg.hydratorConfig())
	}

	// Clearing MCP tools + resetting limits removes hydrator block entirely.
	if code, err := hydratorCmd([]string{"mcp", "set", "--no-tools"}); code != 0 || err != nil {
		t.Fatalf("hydrator mcp set --no-tools = %d, %v", code, err)
	}
	cfg, _ = loadConfig(orchPath)
	if cfg.hydratorConfig().Limits.MaxFileMB != 25 || !cfg.hydratorConfig().MCP.IsEmpty() {
		t.Fatalf("after --no-tools: %+v", cfg.hydratorConfig())
	}
	if code, err := hydratorCmd([]string{"set", "--max-file-mb", "0", "--max-tokens", "0"}); code != 0 || err != nil {
		t.Fatalf("hydrator reset = %d, %v", code, err)
	}
	raw, err := os.ReadFile(orchPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"hydrator"`) {
		t.Fatalf("orchestrator.json still has hydrator after clearing both:\n%s", raw)
	}

	for _, bad := range [][]string{
		{"mcp"},
		{"mcp", "bogus"},
		{"mcp", "sync", "extra"},
		{"mcp", "status", "extra"},
		{"mcp", "set"},
		{"mcp", "set", "extra"},
		{"mcp", "set", "--tool", "google-developer-knowledge/search_documents", "--no-tools"},
		{"mcp", "set", "--tool", "google-developer-knowledge/*"},
	} {
		if code, err := hydratorCmd(bad); code == 0 || err == nil {
			t.Errorf("hydratorCmd(%q) = %d, %v; want error", bad, code, err)
		}
	}
}

func TestLiveHydratorAndLoadCachedContext(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	orchPath := filepath.Join(dir, "orchestrator.json")
	if err := os.WriteFile(orchPath, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	st := hydrator.Store{Root: filepath.Join(dir, "context")}
	loader := loadCachedContext(st)
	if b, err := loader("KW-12"); err != nil || b != nil {
		t.Fatalf("loadCachedContext(missing) = (%+v, %v), want (nil, nil)", b, err)
	}
	want := ctxbundle.Bundle{
		Version:  1,
		RecordID: "KW-12",
		Items:    []ctxbundle.Item{{ID: "c1", Kind: "comment", Body: "hello"}},
	}
	if err := st.Save("KW-12", want); err != nil {
		t.Fatal(err)
	}
	got, err := loader("KW-12")
	if err != nil || got == nil || len(got.Items) != 1 || got.Items[0].ID != "c1" {
		t.Fatalf("loadCachedContext(present) = (%+v, %v)", got, err)
	}

	var curSources []tickets.Source
	uh := newUnifiedHydrator(unifiedHydratorOptions{
		orchPath:   orchPath,
		baseConfig: config{},
		ctxStore:   st,
		sourcesFn:  func(context.Context) ([]tickets.Source, error) { return curSources, nil },
	})
	h := uh.fallbackFunc()

	// Missing Jira source records a soft warning and preserves cached bundle items.
	missingB, _, _, err := h(context.Background(), store.Record{
		ID:     "KW-12",
		Source: "missing",
		Ticket: tickets.Ticket{Source: task.SourceJira, Key: "KW-12"},
	}, planner.HydrateScopeTriage)
	if err != nil || missingB == nil || len(missingB.Items) != 1 || len(missingB.Warnings) == 0 {
		t.Fatalf("unavailable jira source = (%+v, %v), want preserved cached item + warning", missingB, err)
	}

	pngHeader := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR")
	jiraSrc := &fakeHydrateJiraSource{
		data: tickets.JiraHydrateData{
			DescriptionLinks: []tickets.ADFLink{{Text: "Spec", URL: "https://docs.example.com/spec"}},
			Comments:         []tickets.Remark{{ByOwner: true, Body: "Jira comment https://logs.example.com/1"}},
			CommentLinks:     []tickets.ADFLink{{Text: "Runbook", URL: "https://docs.example.com/runbook"}},
			Parent:           &tickets.JiraLinkedIssue{Key: "KW-1", Relation: "parent", Summary: "Epic", Status: "Open", URL: "https://acme.atlassian.net/browse/KW-1"},
			LinkedIssues:     []tickets.JiraLinkedIssue{{Key: "KW-2", Relation: "blocks", Summary: "Other", Status: "Done", URL: "https://acme.atlassian.net/browse/KW-2", Links: []tickets.ADFLink{{Text: "L", URL: "https://docs.example.com/l"}}}},
			RemoteLinks:      []tickets.JiraRemoteLink{{URL: "https://docs.example.com/remote", Title: "Remote", Relationship: "relates"}},
			Attachments:      []tickets.JiraAttachment{{ID: "1", Filename: "shot.png", MIME: "image/png", Size: int64(len(pngHeader)), ContentURL: "https://acme.atlassian.net/att/1"}},
		},
		files: map[string][]byte{"https://acme.atlassian.net/att/1": pngHeader},
	}
	curSources = []tickets.Source{jiraSrc}
	jb, _, _, err := h(context.Background(), store.Record{
		ID:     "KW-21",
		Source: "jira",
		Ticket: tickets.Ticket{Source: "jira", Key: "KW-21", URL: "https://acme.atlassian.net/browse/KW-21"},
	}, planner.HydrateScopeTriage)
	if err != nil || jb == nil || !jb.HasNonOverflowAttachments() || len(jb.Items) != 4 {
		t.Fatalf("unifiedHydrator(jira) = (%+v, %v)", jb, err)
	}

	ghSrc := &fakeHydrateGitHubSource{
		data: tickets.GitHubHydrateData{
			Comments:       []tickets.Remark{{ByOwner: false, Body: "GH comment"}},
			ImageURLs:      []string{"https://private-user-images.githubusercontent.com/1/shot.png?jwt=abc"},
			KnownImageURLs: []string{"https://github.com/user-attachments/assets/12345678-1234-1234-1234-1234567890ab"},
			LinkedItems:    []tickets.GitHubLinkedItem{{Repo: "o/r", Number: 9, IsPR: true, Title: "PR", State: "open", URL: "https://github.com/o/r/pull/9", Body: "linked"}},
		},
		files: map[string][]byte{"https://private-user-images.githubusercontent.com/1/shot.png?jwt=abc": pngHeader},
	}
	curSources = []tickets.Source{ghSrc}
	gb, _, _, err := h(context.Background(), store.Record{
		ID:     "o-r-21-abc123",
		Source: "github:r",
		Ticket: tickets.Ticket{Source: "github", Key: "o/r#21"},
	}, planner.HydrateScopeTriage)
	if err != nil || gb == nil || !gb.HasNonOverflowAttachments() || len(gb.Items) != 2 {
		t.Fatalf("unifiedHydrator(github) = (%+v, %v)", gb, err)
	}

	// Intake-disabled offSource wrappers still allow hydration of already-taken records.
	curSources = []tickets.Source{offSource{jiraSrc}}
	offJB, _, _, err := h(context.Background(), store.Record{
		ID:     "KW-22",
		Source: "jira",
		Ticket: tickets.Ticket{Source: "jira", Key: "KW-22", URL: "https://acme.atlassian.net/browse/KW-22"},
	}, planner.HydrateScopeTriage)
	if err != nil || offJB == nil || !offJB.HasNonOverflowAttachments() || len(offJB.Items) != 4 {
		t.Fatalf("unifiedHydrator(offSource jira) = (%+v, %v)", offJB, err)
	}
	curSources = []tickets.Source{offSource{ghSrc}}
	offGB, _, _, err := h(context.Background(), store.Record{
		ID:     "o-r-22-abc123",
		Source: "github:r",
		Ticket: tickets.Ticket{Source: "github", Key: "o/r#22"},
	}, planner.HydrateScopeTriage)
	if err != nil || offGB == nil || !offGB.HasNonOverflowAttachments() || len(offGB.Items) != 2 {
		t.Fatalf("unifiedHydrator(offSource github) = (%+v, %v)", offGB, err)
	}

	jiraSrc.err = errors.New("jira boom")
	if _, err := (jiraHydrateAdapter{src: jiraSrc}).HydrateData(context.Background(), "KW-21"); err == nil {
		t.Fatal("jiraHydrateAdapter.HydrateData(error) = nil, want error")
	}
	ghSrc.err = errors.New("gh boom")
	if _, err := (githubHydrateAdapter{src: ghSrc}).HydrateData(context.Background(), "o/r#21"); err == nil {
		t.Fatal("githubHydrateAdapter.HydrateData(error) = nil, want error")
	}
}

func TestCheckoutBlobLookupShortcutAndGuards(t *testing.T) {
	t.Parallel()
	checkoutDir := t.TempDir()
	outsideFile := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.WriteFile(outsideFile, []byte("secret-outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(checkoutDir, "pkg"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(checkoutDir, "pkg", "hello.go"), []byte("package pkg\n// from checkout\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideFile, filepath.Join(checkoutDir, "pkg", "escape.go")); err != nil {
		t.Fatal(err)
	}

	var fallbackCalls int
	fallback := func(_ context.Context, owner, repo, rev, filePath string) ([]byte, bool) {
		fallbackCalls++
		return []byte("fallback:" + owner + "/" + repo + "@" + rev + ":" + filePath), true
	}
	const baseSHA = "1234567890abcdef1234567890abcdef12345678"
	lookup := checkoutBlobLookup(checkoutDir, baseSHA, "https://github.com/Acme/Demo.git", fallback)

	// Full SHA and short SHA prefix read directly from checkout without fallback.
	gotFull, ok := lookup(context.Background(), "acme", "demo", baseSHA, "pkg/hello.go")
	if !ok || string(gotFull) != "package pkg\n// from checkout\n" || fallbackCalls != 0 {
		t.Fatalf("full SHA lookup = (%q, %v) fallbackCalls=%d", gotFull, ok, fallbackCalls)
	}
	gotShort, ok := lookup(context.Background(), "acme", "demo", baseSHA[:8], "pkg/hello.go")
	if !ok || string(gotShort) != "package pkg\n// from checkout\n" || fallbackCalls != 0 {
		t.Fatalf("short SHA lookup = (%q, %v) fallbackCalls=%d", gotShort, ok, fallbackCalls)
	}

	// Mismatched SHA, mismatched repo, symlinks, and .git/traversal paths never read from checkout.
	for _, tc := range []struct {
		owner, repo, rev, path string
	}{
		{"acme", "demo", "abcdef1234567890", "pkg/hello.go"},
		{"other", "demo", baseSHA, "pkg/hello.go"},
		{"acme", "demo", baseSHA, "pkg/escape.go"},
		{"acme", "demo", baseSHA, "../outside.txt"},
		{"acme", "demo", baseSHA, ".git/config"},
	} {
		before := fallbackCalls
		got, ok := lookup(context.Background(), tc.owner, tc.repo, tc.rev, tc.path)
		if !ok || !strings.HasPrefix(string(got), "fallback:") || fallbackCalls != before+1 {
			t.Errorf("lookup(%+v) = (%q, %v) fallbackCalls=%d, want fallback", tc, got, ok, fallbackCalls)
		}
	}
}

func TestLiveUnifiedHydratorWiring(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if code, err := initCmd([]string{"--client-id", "Iv23liTEST", "--owner", "jkjamies"}); code != 0 || err != nil {
		t.Fatalf("init = %d, %v", code, err)
	}
	orchPath := filepath.Join(home, ".agy-sdlc", "orchestrator.json")
	st := hydrator.Store{Root: filepath.Join(home, ".agy-sdlc", "orchestrator", "context")}

	catPath := hydrator.MCPCatalogPath(filepath.Join(home, ".agy-sdlc", "orchestrator"))
	cat := ctxbundle.MCPCatalog{
		Version: 1,
		Servers: []ctxbundle.MCPServer{{
			Name:   "google-developer-knowledge",
			Source: ctxbundle.MCPSourceStandalone,
			Status: ctxbundle.MCPStatusEnabled,
			Cached: true,
			Tools:  []ctxbundle.MCPTool{{Name: "search_documents", Description: "Search official Google developer docs"}},
		}},
	}
	if err := hydrator.SaveMCPCatalog(catPath, cat); err != nil {
		t.Fatal(err)
	}

	// Fast skip with no enabled MCP tools leaves PATH untouched and does not invoke agy.
	t.Setenv("PATH", t.TempDir())
	_, e := newFlags("serve")
	plansDir := filepath.Join(t.TempDir(), "plans")
	fnDefault := newUnifiedHydrator(unifiedHydratorOptions{
		orchPath:    orchPath,
		baseConfig:  config{},
		ctxStore:    st,
		catalogPath: catPath,
		plansDir:    plansDir,
		chooseModel: e.agentModel,
		sandbox:     true,
	}).fallbackFunc()
	rec := store.Record{
		ID:     "KW-60",
		Source: "jira",
		Ticket: tickets.Ticket{
			Source: "jira",
			Key:    "KW-60",
			Title:  "Docs",
			Body:   "Read https://docs.example.com/a",
			Repo:   "agy-sdlc",
		},
	}
	got, sr, outcome, err := fnDefault(context.Background(), rec, planner.HydrateScopeTriage)
	if err != nil || sr != nil || outcome != "" || got == nil || len(got.UnresolvedLinks) != 1 || got.UnresolvedLinks[0].Hydrated {
		t.Fatalf("fast skip = (%+v, %+v, %q, %v)", got, sr, outcome, err)
	}

	// Enable an MCP tool live via CLI and point PATH at fake agy binary.
	if code, err := hydratorCmd([]string{"mcp", "set", "--tool", "google-developer-knowledge/search_documents"}); code != 0 || err != nil {
		t.Fatalf("hydrator mcp set = %d, %v", code, err)
	}
	binDir := t.TempDir()
	capturePath := filepath.Join(binDir, "args.json")
	turnOut, err := json.Marshal(agy.Envelope{
		ConversationID:   "conv-cli-1",
		Status:           "SUCCESS",
		DurationSeconds:  1.1,
		NumTurns:         1,
		StructuredOutput: json.RawMessage(`{"items":[{"url":"https://docs.example.com/a","tool":"google-developer-knowledge/search_documents","kind":"mcp","title":"Doc A","body":"Body A"}],"link_warnings":[],"warnings":[]}`),
		Usage:            &agy.Usage{InputTokens: 40, OutputTokens: 15, TotalTokens: 55},
	})
	if err != nil {
		t.Fatal(err)
	}
	fixRaw, err := json.Marshal(fakeAgyCLI{
		TurnOut:     string(turnOut) + "\n",
		CaptureFile: capturePath,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "agy.fixture.json"), fixRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(exe, filepath.Join(binDir, "agy")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)

	// DefaultHydratorModel + sandbox=true propagation + cached catalog description + target repo metadata.
	got, sr, outcome, err = fnDefault(context.Background(), rec, planner.HydrateScopeTriage)
	if err != nil || outcome != "hydrated" || sr == nil || sr.Model.ID != task.DefaultHydratorModel || got == nil || !got.UnresolvedLinks[0].Hydrated {
		t.Fatalf("default unifiedHydrator = (%+v, %+v, %q, %v)", got, sr, outcome, err)
	}
	argsRaw, err := os.ReadFile(capturePath)
	if err != nil {
		t.Fatal(err)
	}
	var args []string
	if err := json.Unmarshal(argsRaw, &args); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(args, "--sandbox") || !slices.Contains(args, task.DefaultHydratorModel) {
		t.Fatalf("captured args = %v, want --sandbox and %s", args, task.DefaultHydratorModel)
	}
	joinedArgs := strings.Join(args, "\n")
	for _, want := range []string{"Search official Google developer docs", "Target repositories: agy-sdlc"} {
		if !strings.Contains(joinedArgs, want) {
			t.Fatalf("captured prompt missing %q:\n%s", want, joinedArgs)
		}
	}

	// Custom agent_model.hydrator + sandbox=false propagation.
	if code, err := modelCmd([]string{"set", "--hydrator", "gemini-4-neon-high"}); code != 0 || err != nil {
		t.Fatalf("model set --hydrator = %d, %v", code, err)
	}
	fnNoSandbox := newUnifiedHydrator(unifiedHydratorOptions{
		orchPath:    orchPath,
		baseConfig:  config{},
		ctxStore:    st,
		catalogPath: catPath,
		plansDir:    plansDir,
		chooseModel: e.agentModel,
		sandbox:     false,
	}).fallbackFunc()
	rec2 := store.Record{
		ID:     "KW-61",
		Source: "jira",
		Ticket: tickets.Ticket{Source: "jira", Key: "KW-61", Body: "Read https://docs.example.com/a"},
	}
	got2, sr2, outcome2, err := fnNoSandbox(context.Background(), rec2, planner.HydrateScopePlan)
	if err != nil || outcome2 != "hydrated" || sr2 == nil || sr2.Model.ID != "gemini-4-neon-high" || got2 == nil {
		t.Fatalf("custom unifiedHydrator = (%+v, %+v, %q, %v)", got2, sr2, outcome2, err)
	}
	if _, statErr := os.Stat(filepath.Join(plansDir, "kw-61.progress.json")); !os.IsNotExist(statErr) {
		t.Fatalf("kw-61.progress.json remained after unifiedHydrator: %v", statErr)
	}
	if _, statErr := os.Stat(filepath.Join(plansDir, "kw-61-hydrate.steps.log")); statErr != nil {
		t.Fatalf("kw-61-hydrate.steps.log missing after unifiedHydrator: %v", statErr)
	}
	argsRaw2, err := os.ReadFile(capturePath)
	if err != nil {
		t.Fatal(err)
	}
	var args2 []string
	if err := json.Unmarshal(argsRaw2, &args2); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(args2, "--sandbox") || !slices.Contains(args2, "gemini-4-neon-high") {
		t.Fatalf("captured args2 = %v, want no --sandbox and gemini-4-neon-high", args2)
	}

	// Shared-checkout callback resolves checkout-local GitHub blob permalinks AND forwards Checkout, RepoFiles, and Scope to MCP.
	checkoutDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(checkoutDir, "main.go"), []byte("package main\nfunc main() {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	const coSHA = "abcdef1234567890abcdef1234567890abcdef12"
	fnCheckout := newUnifiedHydrator(unifiedHydratorOptions{
		orchPath:    orchPath,
		baseConfig:  config{},
		ctxStore:    st,
		catalogPath: catPath,
		plansDir:    plansDir,
		stateRoot:   filepath.Dir(plansDir),
		workRoot:    t.TempDir(),
		ownRoot:     filepath.Dir(catPath),
		chooseModel: e.agentModel,
		sandbox:     true,
	}).checkoutFunc()
	got3, sr3, outcome3, err := fnCheckout(context.Background(), planner.HydrateRequest{
		Scope: planner.HydrateScopeTriage,
		Input: planner.Input{
			ID:         "KW-62",
			Source:     "jira",
			SourceName: "jira",
			Key:        "KW-62",
			URL:        "https://acme.atlassian.net/browse/KW-62",
			Repo:       "agy-sdlc",
			Title:      "Shared checkout",
			Body:       "See https://docs.example.com/a and https://github.com/jkjamies/agy-sdlc/blob/" + coSHA + "/main.go#L1-L2",
		},
		Checkout:  checkoutDir,
		BaseSHA:   coSHA,
		CloneURL:  "https://github.com/jkjamies/agy-sdlc.git",
		RepoFiles: []string{"main.go"},
	})
	if err != nil || outcome3 != "hydrated" || sr3 == nil || got3 == nil {
		t.Fatalf("checkout unifiedHydrator = (%+v, %+v, %q, %v)", got3, sr3, outcome3, err)
	}
	hasBlob := slices.ContainsFunc(got3.Items, func(it ctxbundle.Item) bool {
		return it.Kind == "permalink" && strings.Contains(it.Body, "package main")
	})
	if !hasBlob {
		t.Fatalf("checkout unifiedHydrator missed checkout-local blob permalink: %+v", got3.Items)
	}
}

type fakeHydrateJiraSource struct {
	data  tickets.JiraHydrateData
	err   error
	files map[string][]byte
}

func (f *fakeHydrateJiraSource) Name() string                                   { return "jira" }
func (f *fakeHydrateJiraSource) Find(context.Context) ([]tickets.Ticket, error) { return nil, nil }
func (f *fakeHydrateJiraSource) Get(context.Context, string) (tickets.Ticket, bool, error) {
	return tickets.Ticket{}, false, nil
}
func (f *fakeHydrateJiraSource) Comment(context.Context, string, string) (time.Time, error) {
	return time.Time{}, nil
}
func (f *fakeHydrateJiraSource) Comments(context.Context, string, time.Time) ([]tickets.Remark, error) {
	return nil, nil
}
func (f *fakeHydrateJiraSource) Link(context.Context, string, string, string) error { return nil }
func (f *fakeHydrateJiraSource) Unlabel(context.Context, string) error              { return nil }
func (f *fakeHydrateJiraSource) UnlabelRepo(context.Context, string, string) (bool, error) {
	return false, nil
}
func (f *fakeHydrateJiraSource) HydrateData(context.Context, string) (tickets.JiraHydrateData, error) {
	return f.data, f.err
}
func (f *fakeHydrateJiraSource) DownloadAttachment(_ context.Context, contentURL string, dst io.Writer, _ int64) (int64, error) {
	b, ok := f.files[contentURL]
	if !ok {
		return 0, errors.New("not found")
	}
	n, err := dst.Write(b)
	return int64(n), err
}

type fakeHydrateGitHubSource struct {
	data  tickets.GitHubHydrateData
	err   error
	files map[string][]byte
}

func (f *fakeHydrateGitHubSource) Name() string                                   { return "github:r" }
func (f *fakeHydrateGitHubSource) Find(context.Context) ([]tickets.Ticket, error) { return nil, nil }
func (f *fakeHydrateGitHubSource) Get(context.Context, string) (tickets.Ticket, bool, error) {
	return tickets.Ticket{}, false, nil
}
func (f *fakeHydrateGitHubSource) Comment(context.Context, string, string) (time.Time, error) {
	return time.Time{}, nil
}
func (f *fakeHydrateGitHubSource) Comments(context.Context, string, time.Time) ([]tickets.Remark, error) {
	return nil, nil
}
func (f *fakeHydrateGitHubSource) Link(context.Context, string, string, string) error { return nil }
func (f *fakeHydrateGitHubSource) Unlabel(context.Context, string) error              { return nil }
func (f *fakeHydrateGitHubSource) UnlabelRepo(context.Context, string, string) (bool, error) {
	return false, nil
}
func (f *fakeHydrateGitHubSource) HydrateData(context.Context, string) (tickets.GitHubHydrateData, error) {
	return f.data, f.err
}
func (f *fakeHydrateGitHubSource) DownloadImage(_ context.Context, rawURL string, dst io.Writer, _ int64) (int64, error) {
	b, ok := f.files[rawURL]
	if !ok {
		return 0, errors.New("not found")
	}
	n, err := dst.Write(b)
	return int64(n), err
}

type fakeHydrateGitHubFileSource struct {
	fakeHydrateGitHubSource
	fileDownloads map[string][]byte
}

func (f *fakeHydrateGitHubFileSource) DownloadFile(_ context.Context, rawURL string, dst io.Writer, _ int64) (int64, error) {
	b, ok := f.fileDownloads[rawURL]
	if !ok {
		return 0, errors.New("file not found")
	}
	n, err := dst.Write(b)
	return int64(n), err
}

type fakeTicketsAPI struct{}

func (fakeTicketsAPI) Do(context.Context, string, string, any, any) error { return nil }

func TestHydratorAdaptersSourceResolutionAndBlobEdgeCases(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// Adapter conversions for MediaRefs, RefItems, and DownloadFile (with and without ticketGitHubFileDownloader).
	jiraSrc := &fakeHydrateJiraSource{
		data:  tickets.JiraHydrateData{MediaRefs: []tickets.ADFMedia{{ID: "m1", Alt: "diagram"}}},
		files: map[string][]byte{"https://acme.atlassian.net/att/1": []byte("img")},
	}
	jd, err := (jiraHydrateAdapter{src: jiraSrc}).HydrateData(ctx, "KW-1")
	if err != nil || len(jd.MediaRefs) != 1 || jd.MediaRefs[0].ID != "m1" {
		t.Fatalf("jiraHydrateAdapter.HydrateData = (%+v, %v)", jd, err)
	}
	var buf bytes.Buffer
	if n, err := (jiraHydrateAdapter{src: jiraSrc}).DownloadAttachment(ctx, "https://acme.atlassian.net/att/1", &buf, 64); err != nil || n != 3 {
		t.Fatalf("jiraHydrateAdapter.DownloadAttachment = (%d, %v)", n, err)
	}

	ghImgOnly := &fakeHydrateGitHubSource{
		data:  tickets.GitHubHydrateData{RefItems: []tickets.GitHubRefItem{{ID: "ref1", Kind: "permalink", Title: "main.go", URL: "https://github.com/o/r/blob/deadbeef/main.go", Body: "package main"}}},
		files: map[string][]byte{"https://example.com/img.png": []byte("png")},
	}
	gd, err := (githubHydrateAdapter{src: ghImgOnly}).HydrateData(ctx, "o/r#1")
	if err != nil || len(gd.RefItems) != 1 || gd.RefItems[0].ID != "ref1" {
		t.Fatalf("githubHydrateAdapter.HydrateData = (%+v, %v)", gd, err)
	}
	buf.Reset()
	if n, err := (githubHydrateAdapter{src: ghImgOnly}).DownloadFile(ctx, "https://example.com/img.png", &buf, 64); err != nil || n != 3 {
		t.Fatalf("githubHydrateAdapter.DownloadFile(fallback) = (%d, %v)", n, err)
	}
	ghWithFile := &fakeHydrateGitHubFileSource{
		fileDownloads: map[string][]byte{"https://example.com/report.txt": []byte("report")},
	}
	buf.Reset()
	if n, err := (githubHydrateAdapter{src: ghWithFile}).DownloadFile(ctx, "https://example.com/report.txt", &buf, 64); err != nil || n != 6 || buf.String() != "report" {
		t.Fatalf("githubHydrateAdapter.DownloadFile(direct) = (%d, %v, %q)", n, err, buf.String())
	}

	// Unavailable source shims return their wrapped error on all methods.
	boom := errors.New("unavailable")
	if _, err := (unavailableJiraSource{err: boom}).DownloadAttachment(ctx, "u", &buf, 64); !errors.Is(err, boom) {
		t.Fatalf("unavailableJiraSource.DownloadAttachment = %v, want %v", err, boom)
	}
	if _, err := (unavailableGitHubSource{err: boom}).HydrateData(ctx, "o/r#1"); !errors.Is(err, boom) {
		t.Fatalf("unavailableGitHubSource.HydrateData = %v, want %v", err, boom)
	}
	if _, err := (unavailableGitHubSource{err: boom}).DownloadImage(ctx, "u", &buf, 64); !errors.Is(err, boom) {
		t.Fatalf("unavailableGitHubSource.DownloadImage = %v, want %v", err, boom)
	}

	// findHydrateTicketSource fallback matching by Jira source, github:<repo>, and owner/repo#N key, plus findGitHubAPI.
	ghConcrete := tickets.GitHub{API: fakeTicketsAPI{}, Owner: "Acme", Repository: "Demo", RepoConfig: "demo"}
	sources := []tickets.Source{offSource{jiraSrc}, offSource{ghConcrete}}
	if got := findHydrateTicketSource(sources, "", task.SourceJira, "", "KW-1"); got != jiraSrc {
		t.Fatalf("findHydrateTicketSource(jira fallback) = %T", got)
	}
	if got, ok := findHydrateTicketSource(sources, "", task.SourceGitHub, "demo", "Acme/Demo#9").(tickets.GitHub); !ok || got.RepoConfig != "demo" {
		t.Fatalf("findHydrateTicketSource(github:repo fallback) = (%+v, %v)", got, ok)
	}
	if got, ok := findHydrateTicketSource(sources, "", task.SourceGitHub, "other", "acme/demo#9").(tickets.GitHub); !ok || got.RepoConfig != "demo" {
		t.Fatalf("findHydrateTicketSource(owner/repo key fallback) = (%+v, %v)", got, ok)
	}
	if got := findHydrateTicketSource(sources, "unknown", task.SourceGitHub, "other", "other/repo#9"); got != nil {
		t.Fatalf("findHydrateTicketSource(unmatched) = %T, want nil", got)
	}
	if api := findGitHubAPIFor(sources, "Acme", "Demo"); api == nil {
		t.Fatal("findGitHubAPIFor(offSource tickets.GitHub) = nil, want non-nil API")
	}
	if api := findGitHubAPIFor(sources, "Other", "Repo"); api != nil {
		t.Fatalf("findGitHubAPIFor(other repo) = %T, want nil", api)
	}
	if api := findGitHubAPIFor([]tickets.Source{jiraSrc}, "Acme", "Demo"); api != nil {
		t.Fatalf("findGitHubAPIFor(jira only) = %T, want nil", api)
	}

	// unifiedHydrator.hydrate exercises concrete tickets.GitHub + checkout blobLookup + empty bundle return,
	// missing GitHub source fallback, ghAPIFor per-repo routing, and AgyMCPRunner.Model default/error paths.
	dir := t.TempDir()
	orchPath := filepath.Join(dir, "orchestrator.json")
	if err := os.WriteFile(orchPath, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	st := hydrator.Store{Root: filepath.Join(dir, "context")}
	uhConcrete := newUnifiedHydrator(unifiedHydratorOptions{
		orchPath:  orchPath,
		ctxStore:  st,
		sourcesFn: func(context.Context) ([]tickets.Source, error) { return []tickets.Source{ghConcrete}, nil },
	})
	checkoutDir := t.TempDir()
	const baseSHA = "1234567890abcdef1234567890abcdef12345678"
	emptyB, sr, outcome, err := uhConcrete.checkoutFunc()(ctx, planner.HydrateRequest{
		Scope:    planner.HydrateScopeTriage,
		Input:    planner.Input{ID: "acme-demo-1", Source: task.SourceGitHub, SourceName: "github:demo", Key: "Acme/Demo#1", Repo: "demo"},
		Checkout: checkoutDir,
		BaseSHA:  baseSHA,
		CloneURL: "https://github.com/Acme/Demo.git",
	})
	if err != nil || emptyB != nil || sr != nil || outcome != "" {
		t.Fatalf("concrete empty github hydrate = (%+v, %+v, %q, %v)", emptyB, sr, outcome, err)
	}

	var ghAPICalled bool
	ghAPIFor := func(_ context.Context, owner, repo string) (tickets.API, error) {
		if strings.EqualFold(owner, "Acme") && strings.EqualFold(repo, "Demo") {
			ghAPICalled = true
			return fakeTicketsAPI{}, nil
		}
		return nil, nil
	}
	uhMissingGH := newUnifiedHydrator(unifiedHydratorOptions{
		orchPath:  orchPath,
		ctxStore:  st,
		sourcesFn: func(context.Context) ([]tickets.Source, error) { return nil, nil },
		ghAPIFor:  ghAPIFor,
	})
	missGH, _, _, err := uhMissingGH.fallbackFunc()(ctx, store.Record{
		ID:     "acme-demo-2",
		Source: "github:demo",
		Ticket: tickets.Ticket{
			Source: task.SourceGitHub,
			Key:    "Acme/Demo#2",
			Repo:   "demo",
			Body:   "See https://github.com/Acme/Demo/pull/99 for context.",
		},
	}, planner.HydrateScopeTriage)
	if err != nil || !ghAPICalled || missGH == nil || len(missGH.Warnings) == 0 {
		t.Fatalf("missing github hydrate = (%+v, %v) ghAPICalled=%v", missGH, err, ghAPICalled)
	}

	// AgyMCPRunner.Model default and error branches.
	defaultRunner, ok := uhConcrete.h.MCP.(hydrator.AgyMCPRunner)
	if !ok {
		t.Fatalf("runner type = %T, want hydrator.AgyMCPRunner", uhConcrete.h.MCP)
	}
	if model, why, err := defaultRunner.Model(); err != nil || model != task.DefaultHydratorModel || why == "" {
		t.Fatalf("default runner.Model() = (%q, %q, %v)", model, why, err)
	}
	modelErr := errors.New("model boom")
	uhModelErr := newUnifiedHydrator(unifiedHydratorOptions{
		orchPath:    orchPath,
		ctxStore:    st,
		chooseModel: func() (orchestrator.AgentModel, error) { return orchestrator.AgentModel{}, modelErr },
	})
	errRunner, ok := uhModelErr.h.MCP.(hydrator.AgyMCPRunner)
	if !ok {
		t.Fatalf("runner type = %T, want hydrator.AgyMCPRunner", uhModelErr.h.MCP)
	}
	if _, _, err := errRunner.Model(); !errors.Is(err, modelErr) {
		t.Fatalf("error runner.Model() = %v, want %v", err, modelErr)
	}

	// checkoutBlobLookup, readCheckoutBlob, validCheckoutRelPath, and localBlobLookup edge cases.
	if fn := checkoutBlobLookup("", baseSHA, "https://github.com/Acme/Demo.git", nil); fn != nil {
		t.Fatal("checkoutBlobLookup(empty checkout, nil fallback) != nil")
	}
	if fn := checkoutBlobLookup(checkoutDir, "", "https://github.com/Acme/Demo.git", nil); fn != nil {
		t.Fatal("checkoutBlobLookup(empty sha, nil fallback) != nil")
	}
	if fn := checkoutBlobLookup(checkoutDir, baseSHA, "not-a-github-url", nil); fn != nil {
		t.Fatal("checkoutBlobLookup(bad url, nil fallback) != nil")
	}
	noFallback := checkoutBlobLookup(checkoutDir, baseSHA, "https://github.com/Acme/Demo.git", nil)
	if data, ok := noFallback(ctx, "acme", "demo", baseSHA, "missing.go"); ok || data != nil {
		t.Fatalf("noFallback miss = (%q, %v), want (nil, false)", data, ok)
	}
	if data, ok := readCheckoutBlob(filepath.Join(dir, "does-not-exist"), "a.go"); ok || data != nil {
		t.Fatalf("readCheckoutBlob(nonexistent root) = (%q, %v)", data, ok)
	}
	subDir := filepath.Join(checkoutDir, "subdir")
	if err := os.MkdirAll(subDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if data, ok := readCheckoutBlob(checkoutDir, "subdir"); ok || data != nil {
		t.Fatalf("readCheckoutBlob(dir) = (%q, %v)", data, ok)
	}
	if err := os.WriteFile(filepath.Join(subDir, "nested.go"), []byte("package sub\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if data, ok := readCheckoutBlob(checkoutDir, "subdir/nested.go"); !ok || string(data) != "package sub\n" {
		t.Fatalf("readCheckoutBlob(direct nested file) = (%q, %v)", data, ok)
	}
	if err := os.Symlink("subdir", filepath.Join(checkoutDir, "linkdir")); err != nil {
		t.Fatal(err)
	}
	if data, ok := readCheckoutBlob(checkoutDir, "linkdir/nested.go"); ok || data != nil {
		t.Fatalf("readCheckoutBlob(intermediate symlink) = (%q, %v), want (nil, false)", data, ok)
	}
	var symlinkFallbackCalled bool
	symlinkFallback := checkoutBlobLookup(checkoutDir, baseSHA, "https://github.com/Acme/Demo.git", func(_ context.Context, _, _, _, rel string) ([]byte, bool) {
		symlinkFallbackCalled = rel == "linkdir/nested.go"
		return []byte("from fallback"), true
	})
	if data, ok := symlinkFallback(ctx, "acme", "demo", baseSHA, "linkdir/nested.go"); !ok || !symlinkFallbackCalled || string(data) != "from fallback" {
		t.Fatalf("checkoutBlobLookup(intermediate symlink fallback) = (%q, %v, called=%v)", data, ok, symlinkFallbackCalled)
	}
	for _, bad := range []string{"", "/abs.go", `a\b.go`, "a\x00b.go", ".", "a//b.go", ".git/HEAD"} {
		if validCheckoutRelPath(bad) {
			t.Errorf("validCheckoutRelPath(%q) = true, want false", bad)
		}
	}
	if fn := localBlobLookup(nil, dir); fn != nil {
		t.Fatal("localBlobLookup(nil reposFn) != nil")
	}
	if fn := localBlobLookup(func() ([]repoconfig.Config, error) { return nil, nil }, ""); fn != nil {
		t.Fatal("localBlobLookup(empty stateDir) != nil")
	}
	errLookup := localBlobLookup(func() ([]repoconfig.Config, error) { return nil, errors.New("boom") }, dir)
	if data, ok := errLookup(ctx, "acme", "demo", baseSHA, "main.go"); ok || data != nil {
		t.Fatalf("localBlobLookup(repos error) = (%q, %v)", data, ok)
	}
	cfgLookup := localBlobLookup(func() ([]repoconfig.Config, error) {
		return []repoconfig.Config{{CloneURL: "https://github.com/Acme/Demo.git"}}, nil
	}, dir)
	if data, ok := cfgLookup(ctx, "other", "repo", baseSHA, "main.go"); ok || data != nil {
		t.Fatalf("localBlobLookup(unmatched repo) = (%q, %v)", data, ok)
	}
	if data, ok := cfgLookup(ctx, "acme", "demo", baseSHA, "main.go"); ok || data != nil {
		t.Fatalf("localBlobLookup(missing bare copy) = (%q, %v)", data, ok)
	}
}

func TestLoadCachedContextBoundsOversizedBundle(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	st := hydrator.Store{Root: dir}
	var items []ctxbundle.Item
	for i := range 25 {
		items = append(items, ctxbundle.Item{
			Source: "jira",
			Kind:   "comment",
			Title:  fmt.Sprintf("Comment %d", i),
			Body:   strings.Repeat("x", 4000),
		})
	}
	if err := st.Save("KW-BIG", ctxbundle.Bundle{Version: 1, Items: items}); err != nil {
		t.Fatalf("st.Save: %v", err)
	}
	got, err := loadCachedContext(st)("KW-BIG")
	if err != nil || got == nil {
		t.Fatalf("loadCachedContext = (%v, %v)", got, err)
	}
	tk := task.Task{
		ID:      "KW-BIG",
		Kind:    task.KindNew,
		Repo:    "demo",
		BaseRef: "main",
		Ticket:  task.Ticket{Source: task.SourceJira, Key: "KW-BIG", Title: "Big"},
		Context: got,
	}
	if err := tk.Validate(); err != nil {
		t.Fatalf("Task.Validate() failed on cached context: %v", err)
	}
}
