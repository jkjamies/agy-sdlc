package hydrator

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMCPLosslessRepoFilesStaging(t *testing.T) {
	t.Parallel()

	// 1. Small repos stay inline with zero disk I/O.
	small := []string{"README.md", "internal/app/main.go"}
	if p, d, err := stageMCPRepoFiles("", small); err != nil || p != "" || d != "" {
		t.Fatalf("stageMCPRepoFiles(small) = (%q, %q, %v), want empty/nil", p, d, err)
	}

	// 2. Large repo (> 1,500 files + secret-shaped path) spills losslessly in prepareTurn.
	fakeTok := "ghp_" + strings.Repeat("b", 36)
	large := make([]string, 0, 1601)
	for d := range 16 {
		for f := range 100 {
			large = append(large, fmt.Sprintf("mod-%02d/src/f_%03d.go", d, f))
		}
	}
	large = append(large, "secrets/"+fakeTok+"/key.txt")

	r := AgyMCPRunner{
		StateRoot: t.TempDir(),
		WorkRoot:  t.TempDir(),
		OwnRoot:   t.TempDir(),
	}

	// 2a. Without caller ContextDir: creates private /tmp/agy-ctx-* dir and exposes it read-only.
	setup1, cleanup1, err := r.prepareTurn(MCPPassInput{
		RecordID:     "KW-MCP-1",
		Ticket:       Ticket{Key: "KW-MCP-1", Title: "Large repo"},
		EnabledTools: []string{"docs/search"},
		RepoFiles:    large,
	}, []MCPToolInfo{{Spec: "docs/search"}}, []string{"docs/search"})
	if err != nil {
		t.Fatalf("prepareTurn(no ContextDir) = %v", err)
	}
	if !strings.Contains(setup1.prompt, mcpRepoTrackedFilesName) || !strings.Contains(setup1.prompt, "Total tracked files: 1600; 1 credential-shaped path(s) withheld") {
		t.Fatalf("prompt missing staged repo files pointer:\n%s", setup1.prompt)
	}
	if strings.Contains(setup1.prompt, fakeTok) {
		t.Fatalf("prompt leaked secret-shaped path")
	}
	if !strings.Contains(setup1.prompt, "- mod-15/src (100)") {
		t.Fatalf("prompt missing directory overview entry")
	}
	if !strings.Contains(setup1.runner.Settings, "read_file(") || !strings.Contains(setup1.runner.Settings, "write_file(*)") {
		t.Fatalf("settings missing scoped read_file / write_file deny: %s", setup1.runner.Settings)
	}
	// Extract staged path from prompt and verify 0400 + complete untruncated file list.
	idx := strings.Index(setup1.prompt, "Complete untruncated list staged read-only at: ")
	if idx < 0 {
		t.Fatalf("missing staged path line in prompt:\n%s", setup1.prompt)
	}
	line := setup1.prompt[idx+len("Complete untruncated list staged read-only at: "):]
	stagedPath1, _, _ := strings.Cut(line, "\n")
	info1, err := os.Lstat(stagedPath1)
	if err != nil || info1.Mode().Perm() != stagedAttachmentFileMode {
		t.Fatalf("Lstat(%q) = %v, %v; want mode %o", stagedPath1, info1, err, stagedAttachmentFileMode)
	}
	raw1, err := os.ReadFile(stagedPath1)
	if err != nil {
		t.Fatalf("ReadFile(%q) = %v", stagedPath1, err)
	}
	if !strings.Contains(string(raw1), "mod-00/src/f_000.go") || !strings.Contains(string(raw1), "mod-15/src/f_099.go") || strings.Contains(string(raw1), fakeTok) {
		t.Fatalf("staged MCP repo files content incomplete or leaked secret")
	}
	stagedDir1 := filepath.Dir(stagedPath1)
	cleanup1()
	if _, statErr := os.Stat(stagedDir1); !os.IsNotExist(statErr) {
		t.Fatalf("cleanup1 did not remove %s: %v", stagedDir1, statErr)
	}

	// 2b. With caller-provided ContextDir: reuses it and removes ONLY repo-tracked-files.txt on cleanup.
	callerDir, err := makeContextTempDir()
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(callerDir)
	callerFile := filepath.Join(callerDir, "aaaaaaaaaaaa-note.txt")
	if err := os.WriteFile(callerFile, []byte("keep me"), 0o400); err != nil {
		t.Fatal(err)
	}
	setup2, cleanup2, err := r.prepareTurn(MCPPassInput{
		RecordID:     "KW-MCP-2",
		Ticket:       Ticket{Key: "KW-MCP-2", Title: "Large repo with ctx"},
		EnabledTools: []string{"docs/search"},
		ContextDir:   callerDir,
		RepoFiles:    large,
	}, []MCPToolInfo{{Spec: "docs/search"}}, []string{"docs/search"})
	if err != nil {
		t.Fatalf("prepareTurn(with ContextDir) = %v", err)
	}
	wantStaged := filepath.Join(callerDir, mcpRepoTrackedFilesName)
	if !strings.Contains(setup2.prompt, wantStaged) {
		t.Fatalf("prompt missing callerDir staged path %q:\n%s", wantStaged, setup2.prompt)
	}
	if _, err := os.Stat(wantStaged); err != nil {
		t.Fatalf("expected %q staged: %v", wantStaged, err)
	}
	cleanup2()
	if _, statErr := os.Stat(wantStaged); !os.IsNotExist(statErr) {
		t.Fatalf("cleanup2 did not remove %s: %v", wantStaged, statErr)
	}
	if _, err := os.Stat(callerFile); err != nil {
		t.Fatalf("cleanup2 unexpectedly deleted caller file %s: %v", callerFile, err)
	}

	// 3. Inline fallback without stagedPath, empty/secret-only lists, trailing-slash symlink, protected-root pre-validation, URLUserinfo, and overview bounds.
	if got, used := formatMCPRepoFilesWithStage(nil, ""); got != "" || used {
		t.Fatalf("formatMCPRepoFilesWithStage(nil) = (%q, %v)", got, used)
	}
	if got, used := formatMCPRepoFilesWithStage([]string{"", "secrets/" + fakeTok + "/x", "https://u:p@example.com/f.go"}, ""); got != "" || used {
		t.Fatalf("formatMCPRepoFilesWithStage(secret-only) = (%q, %v)", got, used)
	}
	if got, used := formatMCPRepoFilesWithStage(large, ""); !strings.Contains(got, "of 1600 tracked files shown") || used {
		t.Fatalf("formatMCPRepoFilesWithStage(large, no stage) = (%q, %v)", got, used)
	}
	if got, used := formatMCPRepoFilesWithStage(small, "/tmp/ignored"); used || !strings.Contains(got, "README.md") {
		t.Fatalf("formatMCPRepoFilesWithStage(small, with stage) = (%q, %v); want used=false", got, used)
	}
	if p, d, err := stageMCPRepoFiles("", nil); err != nil || p != "" || d != "" {
		t.Fatalf("stageMCPRepoFiles(nil) = (%q, %q, %v)", p, d, err)
	}
	if p, d, err := stageMCPRepoFiles("", []string{"secrets/" + fakeTok + "/x"}); err != nil || p != "" || d != "" {
		t.Fatalf("stageMCPRepoFiles(secret-only) = (%q, %q, %v)", p, d, err)
	}
	realTarget := t.TempDir()
	linkDir := filepath.Join(t.TempDir(), "link-mcp")
	if err := os.Symlink(realTarget, linkDir); err != nil {
		t.Fatal(err)
	}
	symPath, symCreated, err := stageMCPRepoFiles(linkDir+"/", large)
	if err != nil || symCreated == "" || filepath.Dir(symPath) == realTarget {
		t.Fatalf("stageMCPRepoFiles(trailing-slash symlink) = (%q, %q, %v); must not follow symlink", symPath, symCreated, err)
	}
	_ = os.RemoveAll(symCreated)

	// Protected root ContextDir must fail before writing repo-tracked-files.txt to disk.
	badCtxDir := filepath.Join(r.StateRoot, "subctx")
	if err := os.MkdirAll(badCtxDir, 0o700); err != nil {
		t.Fatal(err)
	}
	badIn := MCPPassInput{
		RecordID:     "KW-MCP-BAD",
		Ticket:       Ticket{Key: "KW-MCP-BAD", Title: "Bad ctx"},
		EnabledTools: []string{"docs/search"},
		ContextDir:   badCtxDir,
		RepoFiles:    large,
	}
	if _, _, err := r.prepareTurn(badIn, []MCPToolInfo{{Spec: "docs/search"}}, []string{"docs/search"}); err == nil {
		t.Fatal("expected prepareTurn to reject ContextDir overlapping StateRoot")
	}
	if _, statErr := os.Stat(filepath.Join(badCtxDir, mcpRepoTrackedFilesName)); !os.IsNotExist(statErr) {
		t.Fatalf("prepareTurn must not write into rejected StateRoot subdir: %v", statErr)
	}

	// Overview respects maxBytes strictly and emits no dangling heading.
	cleanLarge, _ := filterMCPRepoFiles(large)
	if tight := formatMCPRepoFilesOverview(cleanLarge, 1, "/tmp/agy-ctx-x/repo-tracked-files.txt", 240); len(tight) > 240 || !strings.Contains(tight, "more directories") {
		t.Fatalf("formatMCPRepoFilesOverview(tight len=%d) = %q", len(tight), tight)
	}
	if tiny := formatMCPRepoFilesOverview(cleanLarge, 0, "/tmp/agy-ctx-x/repo-tracked-files.txt", 30); len(tiny) > 30 {
		t.Fatalf("formatMCPRepoFilesOverview(tiny len=%d) = %q", len(tiny), tiny)
	}

	collideDir := t.TempDir()
	if err := os.Chmod(collideDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(collideDir, mcpRepoTrackedFilesName), []byte("exists"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := stageMCPRepoFiles(collideDir, large); err == nil {
		t.Fatal("expected stageMCPRepoFiles collision error")
	}
}
