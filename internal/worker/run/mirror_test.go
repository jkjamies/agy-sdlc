package run

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/gitx"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

func TestExecuteRejectsPinnedBaseSHAMismatchAndWiresEnsureCommit(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	bare := filepath.Join(root, "remote.git")
	work := filepath.Join(root, "work")
	runGit := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(context.Background(), "git", args...)
		cmd.Env = testEnv()
		if dir != "" {
			cmd.Dir = dir
		}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	runGit("", "init", "--bare", "--initial-branch=main", bare)
	runGit("", "clone", bare, work)
	runGit(work, "config", "user.name", "Test")
	runGit(work, "config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(work, "a.txt"), []byte("hi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(work, "add", "a.txt")
	runGit(work, "commit", "-m", "init")
	runGit(work, "push", "origin", "main")

	ly, err := layout.New(filepath.Join(root, "slot-work"), filepath.Join(root, "state"))
	if err != nil {
		t.Fatal(err)
	}
	wantPinned := strings.Repeat("f", 40)
	tk := task.Task{
		ID:      "PIN-1",
		Kind:    task.KindNew,
		Repo:    "demo",
		BaseRef: "main",
		BaseSHA: wantPinned,
		Ticket:  task.Ticket{Title: "Check pin"},
	}
	cfg := repoconfig.Config{Name: "demo", CloneURL: bare, BaseBranch: "main"}.WithDefaults()
	var ensured bool
	deps := Deps{
		Clone: gitx.Clone,
		Now:   time.Now,
		EnsureCommit: func(_ context.Context, _, _, _, _ string, _ gitx.Repo) error {
			ensured = true
			return nil
		},
	}
	r := newRunner(tk, cfg, ly.For(tk.ID), deps)
	if r.ws.FetchSeedFn == nil {
		t.Fatal("newRunner did not wire Deps.EnsureCommit into ws.FetchSeedFn")
	}
	if err := r.ws.FetchSeedFn(context.Background(), bare, "main", wantPinned, wantPinned); err != nil || !ensured {
		t.Fatalf("FetchSeedFn = (%v, ensured=%v)", err, ensured)
	}
	res, err := Execute(context.Background(), tk, cfg, ly, deps)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if res.Outcome != task.Failed || !strings.Contains(res.Reason, "not at pinned") {
		t.Fatalf("res = (%s, %q), want Failed with pinned SHA mismatch", res.Outcome, res.Reason)
	}
}
