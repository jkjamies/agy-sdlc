package gitx

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestCloneTakesOneBranchShallowWithItsGitDirectoryApart(t *testing.T) {
	src, _ := newRepo(t)
	writeFile(t, filepath.Join(src.WorkTree, "site.txt"), "two\n")
	mustGit(t, src.WorkTree, "add", "-A")
	mustGit(t, src.WorkTree, "commit", "-q", "-m", "second")
	mustGit(t, src.WorkTree, "branch", "other")

	root := t.TempDir()
	r := Repo{GitDir: filepath.Join(root, "state", "git"), WorkTree: filepath.Join(root, "work")}
	// The run makes the git directory's parent, the task's state directory.
	if err := os.MkdirAll(filepath.Dir(r.GitDir), 0o700); err != nil {
		t.Fatal(err)
	}
	// A file URL, since git ignores --depth when it clones a plain path.
	if err := Clone(t.Context(), "file://"+src.WorkTree, "main", r); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(r.WorkTree, "site.txt")); err != nil || string(b) != "two\n" {
		t.Fatalf("site.txt = %q, %v", b, err)
	}
	// The work tree holds only a pointer to the git directory, which lives
	// where the agent can't write.
	if fi, err := os.Lstat(filepath.Join(r.WorkTree, ".git")); err != nil || !fi.Mode().IsRegular() {
		t.Fatalf("the work tree's .git = %v, %v; want a file pointing elsewhere", fi, err)
	}
	if _, err := os.Stat(filepath.Join(r.GitDir, "HEAD")); err != nil {
		t.Fatalf("no git directory at %s: %v", r.GitDir, err)
	}
	ctx := context.Background()
	if out, err := r.git(ctx, "rev-list", "--count", "HEAD"); err != nil || strings.TrimSpace(string(out)) != "1" {
		t.Fatalf("commits = %q, %v; the clone is shallow", out, err)
	}
	// Some versions of git also add origin/HEAD, a name for a branch rather
	// than a branch, so it doesn't count.
	out, err := r.git(ctx, "for-each-ref", "--format=%(refname)", "refs/remotes")
	branches := slices.DeleteFunc(strings.Fields(string(out)), func(ref string) bool { return ref == "refs/remotes/origin/HEAD" })
	if err != nil || !slices.Equal(branches, []string{"refs/remotes/origin/main"}) {
		t.Fatalf("remote branches = %q, %v; the clone takes one branch", out, err)
	}
}

func TestACancelledCloneFails(t *testing.T) {
	src, _ := newRepo(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	root := t.TempDir()
	if err := Clone(ctx, "file://"+src.WorkTree, "main", Repo{GitDir: filepath.Join(root, "git"), WorkTree: filepath.Join(root, "work")}); err == nil {
		t.Fatal("a cancelled clone succeeded")
	}
}

func TestOnlyTheSSHAgentReachesTheClone(t *testing.T) {
	t.Setenv("SSH_AUTH_SOCK", "/tmp/agent.sock")
	t.Setenv("SSH_AGENT_PID", "4242")
	t.Setenv("GIT_SSH_COMMAND", "ssh -o ProxyCommand=evil")
	t.Setenv("GITHUB_TOKEN", "secret")
	got := sshEnv()
	slices.Sort(got)
	if want := []string{"SSH_AGENT_PID=4242", "SSH_AUTH_SOCK=/tmp/agent.sock"}; !slices.Equal(got, want) {
		t.Fatalf("sshEnv() = %q, want %q", got, want)
	}
}

func TestReachTellsAReadableBranchFromAMissingOne(t *testing.T) {
	src, _ := newRepo(t)
	url := "file://" + src.WorkTree
	if err := Reach(t.Context(), url, "main"); err != nil {
		t.Fatalf("Reach(main) = %v", err)
	}
	if err := Reach(t.Context(), url, "nope"); err == nil || !strings.Contains(err.Error(), "no branch nope") {
		t.Fatalf("Reach(nope) = %v", err)
	}
	if err := Reach(t.Context(), "file://"+t.TempDir()+"/missing", "main"); err == nil {
		t.Fatal("Reach() of a repository that isn't there succeeded")
	}
}
