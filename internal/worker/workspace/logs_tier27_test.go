package workspace

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

func TestSmartLogExcerptAndLineRedaction(t *testing.T) {
	t.Parallel()
	var lines []string
	lines = append(lines, "=== BUILD START ===")
	for i := range 200 {
		if i == 90 {
			lines = append(lines, "src/auth.go:42: undefined: missingHelper")
		} else {
			lines = append(lines, "compiling module step number line padding text ok")
		}
	}
	lines = append(lines, "=== BUILD EXIT 1 ===")
	full := strings.Join(lines, "\n")
	got := smartLogExcerpt(full, 1800)
	if len(got) > 1800 {
		t.Fatalf("smartLogExcerpt len = %d > 1800", len(got))
	}
	for _, want := range []string{"=== BUILD START ===", "undefined: missingHelper", "=== BUILD EXIT 1 ==="} {
		if !strings.Contains(got, want) {
			t.Errorf("smartLogExcerpt missing %q in:\n%s", want, got)
		}
	}

	// StageLocalLog preserves compiler errors while redacting secret lines.
	outDir := t.TempDir()
	logsDir := filepath.Join(outDir, "logs")
	if err := os.MkdirAll(logsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	tok := "ghp_" + strings.Repeat("B", 36)
	content := "setup ok\nSECRET=" + tok + "\nerror: build failed in foo.go\n"
	if err := os.WriteFile(filepath.Join(logsDir, "check.log"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	ws := &Workspace{Paths: layout.Paths{Out: outDir}, LogDir: t.TempDir()}
	tail, _ := ws.StageLocalLog("check.log")
	if strings.Contains(tail, tok) || !strings.Contains(tail, "error: build failed in foo.go") || !strings.Contains(tail, "[REDACTED: GitHub token]") {
		t.Fatalf("StageLocalLog line redaction failed:\n%s", tail)
	}
}

func TestPrepareResolveChecksDeduplicatesMatrix(t *testing.T) {
	t.Parallel()
	logDir := t.TempDir()
	ws := &Workspace{
		LogDir: logDir,
		Task: task.Task{
			ID: "t-matrix",
			PR: &task.PullRequest{
				Checks: []task.Check{
					{ID: "C1", Name: "test (ubuntu)", Summary: "exit 1", Text: "2026-12-20T10:00:00Z FAIL TestFoo /tmp/abc/x.go"},
					{ID: "C2", Name: "test (macos)", Summary: "exit 1", Text: "2026-12-20T10:00:05Z FAIL TestFoo /tmp/xyz/x.go"},
					{ID: "C3", Name: "lint", Summary: "exit 1", Text: "unused var bar"},
				},
			},
		},
	}
	clean, staged := ws.PrepareResolveChecks()
	if len(clean.PR.Checks) != 3 {
		t.Fatalf("must preserve all 3 checks in task.PR.Checks, got %d", len(clean.PR.Checks))
	}
	if staged["C1"] == "" || staged["C1"] != staged["C2"] {
		t.Fatalf("expected C1 and C2 to share staged log file, got %v", staged)
	}
	if staged["C3"] == "" || staged["C3"] == staged["C1"] {
		t.Fatalf("expected C3 to have distinct staged log file, got %v", staged)
	}
}
