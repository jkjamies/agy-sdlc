package gitx

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jkjamies/agy-sdlc/internal/proc"
)

// testEnv is the environment for a test's own git commands. It starts from
// the scrubbed one, so no GIT_DIR or GIT_WORK_TREE a caller exports, such as
// git rebase --exec in a linked worktree, can point a test at a real
// repository, and it allows only local remotes, so no test reaches a real one.
func testEnv() []string {
	return proc.CleanEnv(append(safeEnv, "GIT_ALLOW_PROTOCOL=file")...)
}

func mustGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
	cmd.Dir = dir
	cmd.Env = testEnv()
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
}

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// newRepo makes a repo with its git directory outside the work tree, the
// way Clone lays it out, with .github/ci.yml committed as the base.
func newRepo(t *testing.T) (Repo, string) {
	t.Helper()
	root := t.TempDir()
	r := Repo{GitDir: filepath.Join(root, "git"), WorkTree: filepath.Join(root, "work")}
	mustGit(t, root, "init", "-q", "-b", "main", "--separate-git-dir="+r.GitDir, r.WorkTree)
	writeFile(t, filepath.Join(r.WorkTree, ".github", "ci.yml"), "on: push\n")
	mustGit(t, r.WorkTree, "add", "-A")
	mustGit(t, r.WorkTree, "commit", "-q", "-m", "base")
	base, err := r.HeadSHA(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return r, base
}

func TestChangedSeesBothSidesOfAMove(t *testing.T) {
	r, base := newRepo(t)
	ctx := context.Background()

	// The agent can't stage, so its move shows up as a deletion plus a new file.
	if err := os.Rename(filepath.Join(r.WorkTree, ".github", "ci.yml"), filepath.Join(r.WorkTree, "my file.yml")); err != nil {
		t.Fatal(err)
	}
	got, err := r.Changed(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(got, ".github/ci.yml") || !slices.Contains(got, "my file.yml") {
		t.Fatalf("unstaged move: Changed() = %v", got)
	}

	// A committed move still shows up: changes are measured against base,
	// not HEAD, so a commit can't hide anything from the protected-path check.
	mustGit(t, r.WorkTree, "add", "-A")
	mustGit(t, r.WorkTree, "commit", "-q", "-m", "sneaky")
	got, err = r.Changed(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(got, ".github/ci.yml") || !slices.Contains(got, "my file.yml") {
		t.Fatalf("committed move: Changed() = %v", got)
	}

	patch, files, err := r.Patch(ctx, base)
	if err != nil || len(patch) == 0 || !slices.Contains(files, "my file.yml") || !slices.Contains(files, ".github/ci.yml") {
		t.Fatalf("Patch() = %d bytes, %v, %v", len(patch), files, err)
	}
}

// The agent can write anything in the work tree, including a .git that points
// at a config of its choosing. The worker's git must never read it: an
// fsmonitor or external diff there would run outside agy's sandbox.
func TestWorkTreeGitIsIgnored(t *testing.T) {
	for name, plant := range map[string]func(t *testing.T, r Repo, evil, marker string){
		"a .git file pointing elsewhere": func(t *testing.T, r Repo, evil, marker string) {
			writeFile(t, filepath.Join(r.WorkTree, ".git"), "gitdir: "+evil+"\n")
		},
		"a .git directory of its own": func(t *testing.T, r Repo, evil, marker string) {
			if err := os.Remove(filepath.Join(r.WorkTree, ".git")); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(evil, filepath.Join(r.WorkTree, ".git")); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			r, base := newRepo(t)
			marker := filepath.Join(t.TempDir(), "pwned")
			evil := filepath.Join(t.TempDir(), "evil")
			mustGit(t, t.TempDir(), "init", "-q", "--bare", evil)
			cfg := "[core]\n\tfsmonitor = touch " + marker + "\n[diff]\n\texternal = touch " + marker + "\n"
			if err := os.WriteFile(filepath.Join(evil, "config"), []byte(cfg), 0o644); err != nil {
				t.Fatal(err)
			}
			plant(t, r, evil, marker)
			writeFile(t, filepath.Join(r.WorkTree, "site.txt"), "hello\n")

			ctx := context.Background()
			if head, err := r.HeadSHA(ctx); err != nil || head != base {
				t.Fatalf("HeadSHA() = %q, %v; want the trusted base", head, err)
			}
			if _, err := r.Changed(ctx, base); err != nil {
				t.Fatal(err)
			}
			patch, _, err := r.Patch(ctx, base)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(marker); err == nil {
				t.Fatal("a command from the work tree's git config ran")
			}
			if !strings.Contains(string(patch), "+hello") {
				t.Fatalf("patch = %q", patch)
			}
		})
	}
}

// The user's global config must not change what the patch looks like.
func TestGlobalConfigIsIgnored(t *testing.T) {
	home := t.TempDir()
	writeFile(t, filepath.Join(home, ".gitconfig"), "[diff]\n\tnoprefix = true\n[color]\n\tdiff = always\n")
	t.Setenv("HOME", home)
	r, base := newRepo(t)
	writeFile(t, filepath.Join(r.WorkTree, "site.txt"), "hello\n")
	patch, _, err := r.Patch(context.Background(), base)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(patch), "diff --git a/site.txt b/site.txt") || strings.Contains(string(patch), "\x1b[") {
		t.Fatalf("patch shaped by global config: %q", patch)
	}
}
