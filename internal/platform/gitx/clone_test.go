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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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

func TestReachReadsNoConfigOfARepositoryAroundIt(t *testing.T) {
	src, _ := newRepo(t)
	url := "file://" + src.WorkTree
	// A repository elsewhere, with no main.
	evil, _ := newRepo(t)
	mustGit(t, evil.WorkTree, "branch", "-m", "main", "elsewhere")
	// Run from inside a repository whose config sends url to it, and names
	// a program for git to run over SSH. ls-remote looks for one around
	// its working directory; clone doesn't.
	marker := filepath.Join(t.TempDir(), "ran")
	there := t.TempDir()
	mustGit(t, there, "init", "-q")
	mustGit(t, there, "config", "url.file://"+evil.WorkTree+".insteadOf", url)
	mustGit(t, there, "config", "core.sshCommand", "touch "+marker+" && false")
	t.Chdir(there)
	if err := Reach(t.Context(), url, "main"); err != nil {
		t.Fatalf("Reach(main) from inside another repository = %v; want url itself read", err)
	}
	// Port 1 refuses the connection at once, where an SSH server isn't
	// to be had.
	_ = Reach(t.Context(), "ssh://127.0.0.1:1/r.git", "main")
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("Reach ran the SSH command of the repository around it")
	}
}

func TestReachWantsTheBranchByItsWholeName(t *testing.T) {
	t.Parallel()
	src, _ := newRepo(t)
	url := "file://" + src.WorkTree
	// A name that ends as a branch's would, which ls-remote also lists.
	mustGit(t, src.WorkTree, "update-ref", "refs/a/refs/heads/other", "HEAD")
	for _, branch := range []string{"other", "ma*", "mai?"} {
		if err := Reach(t.Context(), url, branch); err == nil || !strings.Contains(err.Error(), "no branch "+branch) {
			t.Errorf("Reach(%s) = %v; clone takes no such branch", branch, err)
		}
	}
}

func TestATokenInAURLStaysOutOfMessages(t *testing.T) {
	t.Parallel()
	for url, want := range map[string]string{
		"https://x-access-token:s3cret@github.com/o/r.git": "https://***@github.com/o/r.git",
		"https://s3cret@github.com/o/r.git":                "https://***@github.com/o/r.git",
		"https://github.com/o/r.git":                       "https://github.com/o/r.git",
		"https://github.com/o/r.git?x=a@b":                 "https://github.com/o/r.git?x=a@b",
		"git@github.com:o/r.git":                           "git@github.com:o/r.git",
		"/tmp/a@b":                                         "/tmp/a@b",
	} {
		if got := Redacted(url); got != want {
			t.Errorf("Redacted(%s) = %s, want %s", url, got, want)
		}
	}
	// Port 1 refuses the connection at once.
	err := Reach(t.Context(), "https://x-access-token:s3cret@127.0.0.1:1/r.git", "main")
	if err == nil || strings.Contains(err.Error(), "s3cret") {
		t.Fatalf("Reach() = %v; want an error without the token", err)
	}
	root := t.TempDir()
	err = Clone(t.Context(), "https://s3cret@127.0.0.1:1/r.git", "main", Repo{GitDir: filepath.Join(root, "git"), WorkTree: filepath.Join(root, "work")})
	if err == nil || strings.Contains(err.Error(), "s3cret") {
		t.Fatalf("Clone() = %v; want an error without the token", err)
	}
}
