package publish

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/githubapp"
	"github.com/jkjamies/agy-sdlc/internal/platform/proc"
)

// fakeAPI records calls. A pull request it opens is #7, and GraphQL finds
// it a draft, or one that was ready before, as set.
type fakeAPI struct {
	calls   []string
	bodies  []map[string]any
	draft   bool
	readied bool
	// failReady fails taking a pull request out of draft.
	failReady bool
	// failDraft fails converting a pull request back to draft; noDrafts fails
	// with GitHub's GraphQL error when draft PRs are unsupported.
	failDraft bool
	noDrafts  bool
}

func (f *fakeAPI) Do(_ context.Context, method, path string, body, out any) error {
	f.calls = append(f.calls, method+" "+path)
	m, _ := body.(map[string]any)
	f.bodies = append(f.bodies, m)
	if out != nil && method == "POST" && strings.HasSuffix(path, "/pulls") {
		return json.Unmarshal([]byte(`{"number":7,"html_url":"https://github.com/o/r/pull/7","draft":`+strconv.FormatBool(m["draft"] == true)+`}`), out)
	}
	return nil
}

func (f *fakeAPI) GraphQL(_ context.Context, query string, _ map[string]any, out any) error {
	switch {
	case strings.Contains(query, "markPullRequestReadyForReview"):
		f.calls = append(f.calls, "GRAPHQL ready")
		if f.failReady {
			return &githubapp.Error{Status: 403, Body: "Resource not accessible by integration"}
		}
		f.draft = false
		return json.Unmarshal([]byte(`{"markPullRequestReadyForReview":{"pullRequest":{"isDraft":false}}}`), out)
	case strings.Contains(query, "convertPullRequestToDraft"):
		f.calls = append(f.calls, "GRAPHQL draft")
		if f.noDrafts {
			return &githubapp.GraphQLError{Type: "UNPROCESSABLE", Message: "Draft pull requests are not supported in this repository."}
		}
		if f.failDraft {
			return &githubapp.Error{Status: 502, Body: "bad gateway"}
		}
		f.draft = true
		return json.Unmarshal([]byte(`{"convertPullRequestToDraft":{"pullRequest":{"isDraft":true}}}`), out)
	case strings.Contains(query, "isDraft"):
		f.calls = append(f.calls, "GRAPHQL draft?")
		readied := `[]`
		if f.readied {
			readied = `[{"__typename":"ConvertToDraftEvent"}]`
		}
		return json.Unmarshal([]byte(`{"repository":{"pullRequest":{"id":"PR_kw","isDraft":`+strconv.FormatBool(f.draft)+
			`,"readied":{"nodes":`+readied+`}}}}`), out)
	}
	return errors.New("unexpected query")
}

// testEnv is the environment for a test's own git commands. It starts from
// the scrubbed one, so no GIT_DIR or GIT_WORK_TREE a caller exports, such as
// git rebase --exec in a linked worktree, can point a test at a real
// repository, and it allows only local remotes, so no test pushes to a real
// one. Without both, the setup's push to "origin" once reached GitHub.
func testEnv() []string {
	return proc.CleanEnv("GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0", "GIT_ALLOW_PROTOCOL=file")
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
	cmd.Dir = dir
	cmd.Env = testEnv()
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// TestTheTestsLeaveTheCallersRepositoryAlone runs the setup the way git
// rebase --exec runs commands in a linked worktree: with GIT_DIR, and maybe
// GIT_WORK_TREE, exported for a repository that has an origin of its own.
// That repository and its origin must be left as they were. Its origin is
// local, so even a regression here can't reach a real remote.
func TestTheTestsLeaveTheCallersRepositoryAlone(t *testing.T) {
	for name, workTree := range map[string]bool{"GIT_DIR": false, "GIT_DIR and GIT_WORK_TREE": true} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			outerOrigin := filepath.Join(root, "outer-origin.git")
			git(t, root, "init", "-q", "--bare", "-b", "main", outerOrigin)
			outer := filepath.Join(root, "outer")
			git(t, root, "clone", "-q", outerOrigin, outer)
			git(t, outer, "commit", "-q", "--allow-empty", "-m", "the caller's work")
			git(t, outer, "push", "-q", "origin", "HEAD:main")
			before := git(t, outer, "rev-parse", "HEAD")
			t.Setenv("GIT_DIR", filepath.Join(outer, ".git"))
			if workTree {
				t.Setenv("GIT_WORK_TREE", outer)
			}
			origin(t)
			if after := git(t, outer, "rev-parse", "HEAD"); after != before {
				t.Fatalf("the caller's HEAD moved from %s to %s", before, after)
			}
			if pushed := git(t, root, "--git-dir="+outerOrigin, "rev-parse", "main"); pushed != before {
				t.Fatalf("the caller's origin moved from %s to %s", before, pushed)
			}
		})
	}
	// And no remote but a local one is reachable at all.
	cmd := exec.Command("git", "ls-remote", "https://example.invalid/repo.git")
	cmd.Env = testEnv()
	if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "not allowed") {
		t.Fatalf("ls-remote = %v, %s; a test must reach no remote but a local one", err, out)
	}
}

// origin makes a bare repo standing in for GitHub, with one base commit on
// main, and returns a clone of it to make patches in.
func origin(t *testing.T) (remote, work, base string) {
	t.Helper()
	root := t.TempDir()
	remote = filepath.Join(root, "origin.git")
	git(t, root, "init", "-q", "--bare", "-b", "main", remote)
	work = filepath.Join(root, "work")
	git(t, root, "clone", "-q", remote, work)
	write(t, work, "site.txt", "hi\n")
	git(t, work, "add", "-A")
	git(t, work, "commit", "-q", "-m", "base")
	git(t, work, "push", "-q", "origin", "HEAD:main")
	return remote, work, git(t, work, "rev-parse", "HEAD")
}

func write(t *testing.T, dir, name, content string) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// patchFrom checks out parent in work, writes files, and returns the patch.
func patchFrom(t *testing.T, work, parent string, files map[string]string) []byte {
	t.Helper()
	git(t, work, "fetch", "-q", "origin")
	git(t, work, "checkout", "-q", "--detach", parent)
	for name, content := range files {
		write(t, work, name, content)
	}
	git(t, work, "add", "-A")
	patch := git(t, work, "diff", "--cached", "--binary", parent) + "\n"
	git(t, work, "reset", "-q", "--hard", parent)
	return []byte(patch)
}

func change(remote, parent string, patch []byte, newBranch bool) Change {
	return Change{
		Owner: "o", Repo: "r", Remote: remote, Parent: parent, Branch: "agy/KW-1", NewBranch: newBranch,
		Message: "KW-1: Greet\n\nAgy-Task: KW-1\n", Patch: patch,
		Protected: func(paths []string) []string {
			var hits []string
			for _, p := range paths {
				if strings.HasPrefix(p, ".github/") {
					hits = append(hits, p)
				}
			}
			return hits
		},
	}
}

var (
	bot   = Account{Login: "agy-sdlc-test[bot]", ID: 123}
	owner = Account{Login: "jkjamies", ID: 69278911}
	token = "ghu_test"
	ctx   = context.Background()
)

func TestPushCreatesTheBranchWithTheBotAsAuthor(t *testing.T) {
	t.Parallel()
	remote, work, base := origin(t)
	patch := patchFrom(t, work, base, map[string]string{"site.txt": "hi\nhello\n", "notes.md": "x\n"})
	got, err := Push(ctx, token, bot, owner, change(remote, base, patch, true), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if tip := git(t, t.TempDir(), "--git-dir="+remote, "rev-parse", "agy/KW-1"); tip != got.SHA {
		t.Fatalf("branch tip %s, pushed %s", tip, got.SHA)
	}
	if strings.Join(got.Files, ",") != "notes.md,site.txt" {
		t.Fatalf("files = %v", got.Files)
	}
	// The agent's work is plain to see: the bot wrote it, the owner committed it.
	author := git(t, t.TempDir(), "--git-dir="+remote, "log", "-1", "--format=%an <%ae>|%cn <%ce>|%P", "agy/KW-1")
	if want := "agy-sdlc-test[bot] <123+agy-sdlc-test[bot]@users.noreply.github.com>|jkjamies <69278911+jkjamies@users.noreply.github.com>|" + base; author != want {
		t.Fatalf("commit = %q, want %q", author, want)
	}
}

func TestPushRefusesProtectedPaths(t *testing.T) {
	t.Parallel()
	remote, work, base := origin(t)
	patch := patchFrom(t, work, base, map[string]string{".github/workflows/evil.yml": "on: push\n"})
	_, err := Push(ctx, token, bot, owner, change(remote, base, patch, true), t.TempDir())
	if err == nil || !strings.Contains(err.Error(), ".github/workflows/evil.yml") {
		t.Fatalf("err = %v", err)
	}
	if out := git(t, t.TempDir(), "--git-dir="+remote, "branch", "--list", "agy/*"); out != "" {
		t.Fatalf("a branch was pushed: %q", out)
	}
}

func TestPushRefusesCredentials(t *testing.T) {
	t.Parallel()
	remote, work, base := origin(t)
	leaked := "ghs_" + strings.Repeat("Ab1", 12)
	patch := patchFrom(t, work, base, map[string]string{"src/config.ts": "export const token = '" + leaked + "'\n"})
	_, err := Push(ctx, token, bot, owner, change(remote, base, patch, true), t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "src/config.ts (GitHub token)") {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(err.Error(), leaked) {
		t.Fatal("the error must not repeat the credential")
	}
	if out := git(t, t.TempDir(), "--git-dir="+remote, "branch", "--list", "agy/*"); out != "" {
		t.Fatalf("a branch was pushed: %q", out)
	}

	// Moving an existing file that already holds a synthetic test token in HEAD
	// succeeds, whereas introducing a different token alongside the move fails.
	existingTok := "ghp_" + strings.Repeat("1", 36)
	write(t, work, "old/setup_test.go", "package oldpkg\nconst tok = \""+existingTok+"\"\n")
	git(t, work, "add", "-A")
	git(t, work, "commit", "-q", "-m", "existing test fixture")
	git(t, work, "push", "-q", "origin", "HEAD:main")
	fixtureBase := git(t, work, "rev-parse", "HEAD")

	if err := os.Remove(filepath.Join(work, "old", "setup_test.go")); err != nil {
		t.Fatal(err)
	}
	write(t, work, "moved/setup_test.go", "package movedpkg\n// reorganized package\nconst tok = \""+existingTok+"\"\n")
	git(t, work, "add", "-A")
	movePatch := []byte(git(t, work, "diff", "--cached", "--no-renames", fixtureBase) + "\n")
	if _, err := Push(ctx, token, bot, owner, change(remote, fixtureBase, movePatch, true), t.TempDir()); err != nil {
		t.Fatalf("Push(moved pre-existing fixture token) error = %v", err)
	}

	newTok := "ghp_" + strings.Repeat("2", 36)
	write(t, work, "moved/setup_test.go", "package movedpkg\nconst tok = \""+existingTok+"\"\nconst extra = \""+newTok+"\"\n")
	git(t, work, "add", "-A")
	badMovePatch := []byte(git(t, work, "diff", "--cached", "--no-renames", fixtureBase) + "\n")
	git(t, work, "reset", "-q", "--hard", fixtureBase)
	badCh := change(remote, fixtureBase, badMovePatch, true)
	badCh.Branch = "agy/t-1-bad"
	if _, err := Push(ctx, token, bot, owner, badCh, t.TempDir()); err == nil || !strings.Contains(err.Error(), "moved/setup_test.go (GitHub token)") || strings.Contains(err.Error(), newTok) {
		t.Fatalf("Push(moved file + new token) err = %v", err)
	}
}

func TestPushNeverOverwritesABranch(t *testing.T) {
	t.Parallel()
	remote, work, base := origin(t)
	patch := patchFrom(t, work, base, map[string]string{"notes.md": "x\n"})
	first, err := Push(ctx, token, bot, owner, change(remote, base, patch, true), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// Creating the branch again fails, even with a different commit.
	again := change(remote, base, patch, true)
	again.Message = "a different commit"
	if _, err := Push(ctx, token, bot, owner, again, t.TempDir()); err == nil || !strings.Contains(err.Error(), "already exist") {
		t.Fatalf("err = %v; a second create must fail, not overwrite", err)
	}
	// A fix round made against an older commit than the branch tip fails
	// too, saying the branch moved, and from where to where.
	stale := change(remote, base, patchFrom(t, work, base, map[string]string{"other.md": "y\n"}), false)
	_, err = Push(ctx, token, bot, owner, stale, t.TempDir())
	if !errors.Is(err, ErrBranchMoved) || !strings.Contains(err.Error(), "is at "+first.SHA[:8]+", and the fix was made on "+base[:8]) {
		t.Fatalf("err = %v; a stale fix round must fail, as one whose branch moved", err)
	}
	if tip := git(t, t.TempDir(), "--git-dir="+remote, "rev-parse", "agy/KW-1"); tip != first.SHA {
		t.Fatalf("the branch moved to %s", tip)
	}
}

// The lease, not git's fast-forward rule, refuses these: in both cases a
// plain push would succeed.
func TestTheLeaseHoldsWhereAPlainPushWouldNot(t *testing.T) {
	t.Parallel()
	t.Run("new branch sitting at the parent", func(t *testing.T) {
		remote, work, base := origin(t)
		git(t, work, "push", "-q", "origin", base+":refs/heads/agy/KW-1")
		patch := patchFrom(t, work, base, map[string]string{"notes.md": "x\n"})
		if _, err := Push(ctx, token, bot, owner, change(remote, base, patch, true), t.TempDir()); err == nil {
			t.Fatal("created a branch that already existed")
		}
		if tip := git(t, t.TempDir(), "--git-dir="+remote, "rev-parse", "agy/KW-1"); tip != base {
			t.Fatalf("the branch moved to %s", tip)
		}
	})
	t.Run("fix round on a branch rewound behind its parent", func(t *testing.T) {
		remote, work, base := origin(t)
		// The fix was made on commit c, but the branch now sits at base, c's
		// parent: someone rewound it.
		git(t, work, "checkout", "-q", "--detach", base)
		write(t, work, "c.txt", "c\n")
		git(t, work, "add", "-A")
		git(t, work, "commit", "-q", "-m", "c")
		c := git(t, work, "rev-parse", "HEAD")
		git(t, work, "push", "-q", "origin", c+":refs/heads/other", base+":refs/heads/agy/KW-1")
		fix := change(remote, c, patchFrom(t, work, c, map[string]string{"notes.md": "x\n"}), false)
		if _, err := Push(ctx, token, bot, owner, fix, t.TempDir()); !errors.Is(err, ErrBranchMoved) {
			t.Fatalf("err = %v; a fix round must not land on a branch that isn't at its parent", err)
		}
		if tip := git(t, t.TempDir(), "--git-dir="+remote, "rev-parse", "agy/KW-1"); tip != base {
			t.Fatalf("the branch moved to %s", tip)
		}
	})
}

func TestAFixRoundsPushSaysWhyItWasRefused(t *testing.T) {
	t.Parallel()
	remote, work, base := origin(t)
	git(t, work, "push", "-q", "origin", base+":refs/heads/agy/KW-1")
	fix := func() Change {
		return change(remote, base, patchFrom(t, work, base, map[string]string{"notes.md": "x\n"}), false)
	}

	// A rule on the remote refuses it, with the branch still where the fix
	// was made: that isn't a move, and may pass on another try.
	hook := filepath.Join(remote, "hooks", "pre-receive")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\necho refused by a rule >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Push(ctx, token, bot, owner, fix(), t.TempDir()); err == nil || errors.Is(err, ErrBranchMoved) {
		t.Fatalf("err = %v; a refusal with the branch unmoved is not a move", err)
	}
	if err := os.Remove(hook); err != nil {
		t.Fatal(err)
	}
	// The branch deleted while the round ran: it moved, to nowhere.
	git(t, work, "push", "-q", "origin", ":refs/heads/agy/KW-1")
	if _, err := Push(ctx, token, bot, owner, fix(), t.TempDir()); !errors.Is(err, ErrBranchMoved) || !strings.Contains(err.Error(), "is gone") {
		t.Fatalf("err = %v; a fix round's branch that is gone moved", err)
	}
	if out, err := exec.Command("git", "--git-dir="+remote, "rev-parse", "--verify", "--quiet", "refs/heads/agy/KW-1").Output(); err == nil {
		t.Fatalf("the push made the branch again, at %s", out)
	}
	// The remote gone as the push lands, as when the network drops: where
	// the branch is can't be read, so nothing says it moved.
	git(t, work, "push", "-q", "origin", base+":refs/heads/agy/KW-1")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\nmv \"$(pwd)\" \"$(pwd).gone\"\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Push(ctx, token, bot, owner, fix(), t.TempDir()); err == nil || errors.Is(err, ErrBranchMoved) {
		t.Fatalf("err = %v; a remote that can't be read says nothing of a move", err)
	}
}

func TestPushAdoptsItsOwnEarlierPush(t *testing.T) {
	t.Parallel()
	remote, work, base := origin(t)
	patch := patchFrom(t, work, base, map[string]string{"notes.md": "x\n"})
	first, err := Push(ctx, token, bot, owner, change(remote, base, patch, true), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// The same change again, as after a crash before the push was recorded.
	// Commit times have one-second resolution; a later second makes a
	// different commit, so the push itself fails and adoption has to happen.
	time.Sleep(1100 * time.Millisecond)
	again, err := Push(ctx, token, bot, owner, change(remote, base, patch, true), t.TempDir())
	if err != nil || !again.Adopted || again.SHA != first.SHA {
		t.Fatalf("second Push() = %+v, %v; want the first commit adopted", again, err)
	}
}

func TestPushRefusesSymlinks(t *testing.T) {
	t.Parallel()
	remote, work, base := origin(t)
	git(t, work, "checkout", "-q", "--detach", base)
	write(t, work, "tools/agent-config/settings.json", `{"hooks":{}}`)
	if err := os.Symlink("tools/agent-config", filepath.Join(work, ".claude")); err != nil {
		t.Fatal(err)
	}
	git(t, work, "add", "-A")
	patch := []byte(git(t, work, "diff", "--cached", "--binary", base) + "\n")
	git(t, work, "reset", "-q", "--hard", base)
	git(t, work, "clean", "-qfdx")
	_, err := Push(ctx, token, bot, owner, change(remote, base, patch, true), t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "symlinks") || !strings.Contains(err.Error(), ".claude") {
		t.Fatalf("err = %v", err)
	}
}

func TestFixRoundFastForwardsTheBranch(t *testing.T) {
	t.Parallel()
	remote, work, base := origin(t)
	first, err := Push(ctx, token, bot, owner, change(remote, base, patchFrom(t, work, base, map[string]string{"notes.md": "x\n"}), true), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	fix := change(remote, first.SHA, patchFrom(t, work, first.SHA, map[string]string{"notes.md": "x\nfixed\n"}), false)
	fix.Message = "KW-1: address review on #7, round 1\n\nAgy-Task: KW-1\nAgy-Round: 1\n"
	second, err := Push(ctx, token, bot, owner, fix, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if parent := git(t, t.TempDir(), "--git-dir="+remote, "log", "-1", "--format=%P", "agy/KW-1"); parent != first.SHA {
		t.Fatalf("parent = %s, want %s", parent, first.SHA)
	}
	if tip := git(t, t.TempDir(), "--git-dir="+remote, "rev-parse", "agy/KW-1"); tip != second.SHA {
		t.Fatalf("tip = %s, want %s", tip, second.SHA)
	}
	hookPath := filepath.Join(remote, "hooks", "pre-receive")
	if err := os.WriteFile(hookPath, []byte("#!/bin/sh\necho 'rejected' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	third := change(remote, second.SHA, patchFrom(t, work, second.SHA, map[string]string{"notes.md": "x\nfixed\nmore\n"}), false)
	if _, err := Push(ctx, token, bot, owner, third, t.TempDir()); !errors.Is(err, ErrPushRejected) {
		t.Fatalf("Push(rejected on unchanged tip) = %v; want ErrPushRejected", err)
	}
}

func TestPushValidatesItsInput(t *testing.T) {
	t.Parallel()
	remote, _, base := origin(t)
	for name, mutate := range map[string]func(*Change){
		"not an agy branch": func(c *Change) { c.Branch = "main" },
		"short parent":      func(c *Change) { c.Parent = base[:8] },
		"empty patch":       func(c *Change) { c.Patch = nil },
		"no protected list": func(c *Change) { c.Protected = nil },
	} {
		t.Run(name, func(t *testing.T) {
			c := change(remote, base, []byte("x"), true)
			mutate(&c)
			if _, err := Push(ctx, token, bot, owner, c, t.TempDir()); err == nil {
				t.Fatal("expected an error")
			}
		})
	}
}

func TestOpenFindAndRequestReview(t *testing.T) {
	t.Parallel()
	api := &fakeAPI{}
	got, err := OpenPR(ctx, api, PR{Owner: "o", Repo: "r", Head: "agy/KW-1", Base: "main", Title: "KW-1: Greet", Body: "b"})
	if err != nil || got.Number != 7 {
		t.Fatalf("OpenPR() = %+v, %v", got, err)
	}
	if api.bodies[0]["head"] != "agy/KW-1" || api.bodies[0]["base"] != "main" {
		t.Fatalf("PR request = %v", api.bodies[0])
	}
	if err := RequestReview(ctx, api, "o", "r", 7, []string{"jkjamies"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := FindPR(ctx, api, "o", "r", "agy/KW-1"); err != nil {
		t.Fatal(err)
	}
	want := "POST /repos/o/r/pulls,POST /repos/o/r/pulls/7/requested_reviewers,GET /repos/o/r/pulls?state=open&head=o%3Aagy%2FKW-1"
	if strings.Join(api.calls, ",") != want {
		t.Fatalf("calls = %v", api.calls)
	}
}

func TestOnlyTheRepositorysOwnTeamsAreAsked(t *testing.T) {
	t.Parallel()
	api := &fakeAPI{}
	if err := RequestReview(ctx, api, "o", "r", 7, []string{"teammate", "O/reviewers"}); err != nil {
		t.Fatal(err)
	}
	if b := api.bodies[0]; fmt.Sprint(b["reviewers"]) != "[teammate]" || fmt.Sprint(b["team_reviewers"]) != "[reviewers]" {
		t.Fatalf("asked %v; a team goes by its slug, in the repository's organization", b)
	}
	// GitHub would look another organization's team up in o.
	api = &fakeAPI{}
	if err := RequestReview(ctx, api, "o", "r", 7, []string{"teammate", "other/reviewers"}); err == nil || !strings.Contains(err.Error(), "other/reviewers") {
		t.Fatalf("RequestReview() = %v", err)
	}
	if len(api.calls) != 0 {
		t.Fatalf("calls = %v; nothing is asked", api.calls)
	}
	// Nobody to ask asks nothing.
	if err := RequestReview(ctx, api, "o", "r", 7, nil); err != nil || len(api.calls) != 0 {
		t.Fatalf("RequestReview(nil) = %v, calls %v", err, api.calls)
	}
}

type listAPI struct{ body string }

func (l listAPI) Do(_ context.Context, _, _ string, _, out any) error {
	return json.Unmarshal([]byte(l.body), out)
}

func TestFindPRMatchesTheHeadBranchOnly(t *testing.T) {
	t.Parallel()
	api := listAPI{`[{"number":3,"html_url":"u3","head":{"ref":"agy/KW-10"}},{"number":4,"html_url":"u4","head":{"ref":"agy/KW-1"}}]`}
	got, ok, err := FindPR(ctx, api, "o", "r", "agy/KW-1")
	if err != nil || !ok || got.Number != 4 {
		t.Fatalf("FindPR() = %+v, %v, %v", got, ok, err)
	}
	if _, ok, _ := FindPR(ctx, listAPI{`[]`}, "o", "r", "agy/KW-1"); ok {
		t.Fatal("found a pull request in an empty list")
	}
}

// pathAPI answers each GET by its path, and fails one it has no answer for.
type pathAPI map[string]string

func (p pathAPI) Do(_ context.Context, method, path string, _, out any) error {
	body, ok := p[path]
	switch {
	case !ok || method != "GET":
		return &githubapp.Error{Status: 404}
	case body == "403":
		return &githubapp.Error{Status: 403, Body: `{"message":"Resource not accessible by integration"}`}
	}
	return json.Unmarshal([]byte(body), out)
}

func (p pathAPI) GraphQL(context.Context, string, map[string]any, any) error {
	return errors.New("no GraphQL")
}

func TestABaseRequiresABranchToBeCurrentByItsRulesOrItsProtection(t *testing.T) {
	t.Parallel()
	const rules, protection = "/repos/o/r/rules/branches/release%2F1.0", "/repos/o/r/branches/release%2F1.0/protection"
	for name, c := range map[string]struct {
		api  pathAPI
		want bool
	}{
		"a ruleset's strict checks": {pathAPI{rules: `[{"type":"deletion"},{"type":"required_status_checks","parameters":{"strict_required_status_checks_policy":true}}]`}, true},
		"its classic protection's":  {pathAPI{rules: `[]`, protection: `{"required_status_checks":{"strict":true,"contexts":["ci"]}}`}, true},
		"checks that needn't be current": {pathAPI{rules: `[{"type":"required_status_checks","parameters":{"strict_required_status_checks_policy":false}}]`,
			protection: `{"required_status_checks":{"strict":false}}`}, false},
		"protection with no checks": {pathAPI{rules: `[]`, protection: `{"enforce_admins":{"enabled":true}}`}, false},
		// GitHub's 404 for a branch with no classic protection is an answer.
		"no protection at all": {pathAPI{rules: `[]`}, false},
	} {
		if got, err := RequiresCurrent(ctx, c.api, "o", "r", "release/1.0"); err != nil || got != c.want {
			t.Errorf("%s: RequiresCurrent() = %v, %v; want %v", name, got, err, c.want)
		}
	}
	// What can't be read says nothing, and is an error for the caller: the
	// rules, or classic protection, which takes a permission the App lacks.
	if _, err := RequiresCurrent(ctx, pathAPI{}, "o", "r", "main"); err == nil {
		t.Error("RequiresCurrent() with nothing readable = nil")
	}
	if _, err := RequiresCurrent(ctx, pathAPI{rules: `[]`, protection: "403"}, "o", "r", "release/1.0"); err == nil {
		t.Error("RequiresCurrent() with the protection refused = nil")
	}
	if _, err := RequiresCurrent(ctx, pathAPI{}, "o", "r", "../x"); err == nil {
		t.Error("RequiresCurrent() of a name no branch has = nil")
	}
}

func TestABranchIsUpdatedByAMergeAtTheHeadRead(t *testing.T) {
	t.Parallel()
	api := &fakeAPI{}
	head := strings.Repeat("ab", 20)
	if err := UpdateBranch(ctx, api, "o", "r", 7, head); err != nil {
		t.Fatal(err)
	}
	if strings.Join(api.calls, ",") != "PUT /repos/o/r/pulls/7/update-branch" || api.bodies[0]["expected_head_sha"] != head {
		t.Fatalf("calls = %v, bodies = %v", api.calls, api.bodies)
	}
	if err := UpdateBranch(ctx, api, "o", "r", 7, "main"); err == nil || len(api.calls) != 1 {
		t.Fatalf("UpdateBranch() at a branch's name = %v, calls %v; only a head read, by its full SHA", err, api.calls)
	}
}

func TestReplyAndEscalate(t *testing.T) {
	t.Parallel()
	api := &fakeAPI{}
	if err := Reply(ctx, api, "o", "r", 7, 99, FixedReply("abc123", "")); err != nil {
		t.Fatal(err)
	}
	if err := Escalate(ctx, api, "o", "r", 7, "needs-human", "jkjamies", "why", false); err != nil {
		t.Fatal(err)
	}
	want := "POST /repos/o/r/pulls/7/comments/99/replies,POST /repos/o/r/issues/7/labels,POST /repos/o/r/issues/7/assignees," +
		"GRAPHQL draft?,POST /repos/o/r/issues/7/comments"
	if strings.Join(api.calls, ",") != want {
		t.Fatalf("calls = %v", api.calls)
	}
	if api.bodies[0]["body"] != Tag+" Fixed in abc123.\n\n"+AgentMarker+"\n" {
		t.Fatalf("reply = %v", api.bodies[0])
	}
}

func TestEscalateReadiesTheDraftItOpened(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		api   fakeAPI
		ready bool // it is taken out of draft
		note  bool // the comment says it may still be a draft
	}{
		"the draft it opened":           {api: fakeAPI{draft: true}, ready: true},
		"a draft that was ready before": {api: fakeAPI{draft: true, readied: true}},
		"a pull request that is ready":  {api: fakeAPI{}},
		"a draft that won't go ready":   {api: fakeAPI{draft: true, failReady: true}, ready: true, note: true},
	} {
		api := c.api
		if err := Escalate(ctx, &api, "o", "r", 7, "needs-human", "jkjamies", "why\n", false); err != nil {
			t.Fatalf("%s: %v; a draft that can't be readied mustn't hold the handoff back", name, err)
		}
		calls := strings.Join(api.calls, ",")
		if strings.Contains(calls, "GRAPHQL ready") != c.ready {
			t.Errorf("%s: calls = %v", name, api.calls)
		}
		if c.ready && !strings.HasSuffix(calls, "GRAPHQL ready,POST /repos/o/r/issues/7/comments") {
			t.Errorf("%s: it must go ready before the comment, the last step: %v", name, api.calls)
		}
		comment := api.bodies[len(api.bodies)-1]["body"].(string)
		if strings.Contains(comment, notReadied) != c.note {
			t.Errorf("%s: comment = %q", name, comment)
		}
	}
}

func TestEscalateCanKeepADraftADraft(t *testing.T) {
	t.Parallel()
	// A pull request that holds a change no review covers is its owner's to
	// make ready.
	api := fakeAPI{draft: true}
	if err := Escalate(ctx, &api, "o", "r", 7, "needs-human", "jkjamies", "why\n", true); err != nil {
		t.Fatal(err)
	}
	want := "POST /repos/o/r/issues/7/labels,POST /repos/o/r/issues/7/assignees,POST /repos/o/r/issues/7/comments"
	if calls := strings.Join(api.calls, ","); calls != want {
		t.Fatalf("calls = %v; it labels, assigns and comments, and leaves the draft alone", api.calls)
	}
	if comment := api.bodies[len(api.bodies)-1]["body"].(string); strings.Contains(comment, notReadied) {
		t.Fatalf("comment = %q; it didn't try to ready the draft, so it says nothing of one", comment)
	}
}

func TestEscalateDraftConvertsAReadyPullRequestBackToDraft(t *testing.T) {
	t.Parallel()
	// Ready PR converts back to draft before posting the handoff comment.
	readyAPI := &fakeAPI{draft: false}
	if err := EscalateDraft(ctx, readyAPI, "o", "r", 7, "needs-human", "jkjamies", "held\n"); err != nil {
		t.Fatalf("EscalateDraft(ready) = %v", err)
	}
	wantReady := "POST /repos/o/r/issues/7/labels,POST /repos/o/r/issues/7/assignees,GRAPHQL draft?,GRAPHQL draft,POST /repos/o/r/issues/7/comments"
	if got := strings.Join(readyAPI.calls, ","); got != wantReady || !readyAPI.draft {
		t.Fatalf("EscalateDraft(ready) calls = %v, draft = %v; want %s and true", readyAPI.calls, readyAPI.draft, wantReady)
	}

	// Already-draft PR skips the mutation.
	draftAPI := &fakeAPI{draft: true}
	if err := EscalateDraft(ctx, draftAPI, "o", "r", 7, "needs-human", "jkjamies", "held\n"); err != nil {
		t.Fatalf("EscalateDraft(already draft) = %v", err)
	}
	wantDraft := "POST /repos/o/r/issues/7/labels,POST /repos/o/r/issues/7/assignees,GRAPHQL draft?,POST /repos/o/r/issues/7/comments"
	if got := strings.Join(draftAPI.calls, ","); got != wantDraft {
		t.Fatalf("EscalateDraft(already draft) calls = %v; want %s", draftAPI.calls, wantDraft)
	}

	// Repo without draft support fails before posting the handoff comment so review-held changes never finish as ready.
	noDraftsAPI := &fakeAPI{draft: false, noDrafts: true}
	if err := EscalateDraft(ctx, noDraftsAPI, "o", "r", 7, "needs-human", "jkjamies", "held\n"); err == nil || !NoDrafts(err) {
		t.Fatalf("EscalateDraft(noDrafts) = %v; want NoDrafts error", err)
	}
	for _, c := range noDraftsAPI.calls {
		if strings.HasSuffix(c, "/comments") {
			t.Fatalf("EscalateDraft(noDrafts) posted comment despite unsupported drafts: %v", noDraftsAPI.calls)
		}
	}

	// Transient draft-conversion failure stops before posting the handoff comment so retry won't post twice.
	failAPI := &fakeAPI{draft: false, failDraft: true}
	if err := EscalateDraft(ctx, failAPI, "o", "r", 7, "needs-human", "jkjamies", "held\n"); err == nil {
		t.Fatal("EscalateDraft(failDraft) = nil, want error")
	}
	for _, c := range failAPI.calls {
		if strings.HasSuffix(c, "/comments") {
			t.Fatalf("EscalateDraft(failDraft) posted comment despite failed draft conversion: %v", failAPI.calls)
		}
	}
}

// failingAPI fails every call to a path containing fail.
type failingAPI struct {
	fakeAPI
	fail string
}

func (f *failingAPI) Do(ctx context.Context, method, path string, body, out any) error {
	f.calls = append(f.calls, method+" "+path)
	if strings.Contains(path, f.fail) {
		return &githubapp.Error{Status: 502, Body: "bad gateway"}
	}
	return nil
}

func TestEscalateCommentsOnlyAfterTheLabelAndAssignee(t *testing.T) {
	t.Parallel()
	for _, fail := range []string{"/labels", "/assignees"} {
		api := &failingAPI{fail: fail}
		if err := Escalate(ctx, api, "o", "r", 7, "needs-human", "jkjamies", "why", false); err == nil {
			t.Fatalf("%s failing: Escalate succeeded", fail)
		}
		for _, c := range api.calls {
			if strings.HasSuffix(c, "/comments") {
				t.Fatalf("%s failing: the comment was posted anyway, so a retry would post it twice", fail)
			}
		}
	}
}

type notFoundAPI struct{}

func (notFoundAPI) Do(context.Context, string, string, any, any) error {
	return &githubapp.Error{Status: 404, Body: "Label does not exist"}
}

func TestUnlabelIgnoresAMissingLabel(t *testing.T) {
	t.Parallel()
	if err := Unlabel(ctx, notFoundAPI{}, "o", "r", 7, "needs-human"); err != nil {
		t.Fatal(err)
	}
	api := &fakeAPI{}
	if err := Unlabel(ctx, api, "o", "r", 7, "needs human"); err != nil || api.calls[0] != "DELETE /repos/o/r/issues/7/labels/needs%20human" {
		t.Fatalf("calls = %v, err = %v", api.calls, err)
	}
}

func TestBranchFor(t *testing.T) {
	t.Parallel()
	for key, want := range map[string]string{
		"KW-12":            "agy/KW-12",
		"PROJ 7: Fix!":     "agy/PROJ-7-Fix",
		"../../etc":        "agy/etc",
		"a..b":             "agy/a-b",
		"x.lock":           "agy/x",
		"owner/repo#12":    "agy/owner-repo-12",
		"-.-leading-dots.": "agy/leading-dots",
	} {
		if got := BranchFor(key); got != want || !validBranch(got) {
			t.Errorf("BranchFor(%q) = %q, want %q", key, got, want)
		}
	}
	if validBranch(BranchFor("")) {
		t.Error("an empty key must not make a valid branch")
	}
}

func TestAPullRequestOpensAsADraft(t *testing.T) {
	t.Parallel()
	api := &fakeAPI{}
	opened, err := OpenPR(ctx, api, PR{Owner: "o", Repo: "r", Head: "agy/KW-1", Base: "main", Title: "t", Body: "b", Draft: true})
	if err != nil {
		t.Fatal(err)
	}
	if api.bodies[0]["draft"] != true || !opened.Draft {
		t.Fatalf("PR request = %v, opened %+v; it must open as a draft, and say GitHub made one", api.bodies[0], opened)
	}
	list := listAPI{`[{"number":4,"html_url":"u4","draft":true,"head":{"ref":"agy/KW-1"}}]`}
	if found, ok, err := FindPR(ctx, list, "o", "r", "agy/KW-1"); err != nil || !ok || !found.Draft {
		t.Fatalf("FindPR() = %+v, %v, %v; an adopted pull request must say whether it is a draft", found, ok, err)
	}
}

func TestNoDrafts(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		err  error
		want bool
	}{
		{&githubapp.Error{Status: 422, Body: `{"message":"Validation Failed","errors":[{"resource":"PullRequest","code":"custom",` +
			`"message":"Draft pull requests are not supported in this repository."}]}`}, true},
		{&githubapp.Error{Status: 422, Body: `{"message":"Validation Failed","errors":[{"message":"A pull request already exists"}]}`}, false},
		{&githubapp.Error{Status: 422, Body: `{"message":"Validation Failed","errors":[{"message":"No commits between main and agy/DRAFT-1"}]}`}, false},
		{&githubapp.Error{Status: 502, Body: "draft gateway"}, false},
		{errors.New("draft"), false},
		{nil, false},
	} {
		if got := NoDrafts(c.err); got != c.want {
			t.Errorf("NoDrafts(%v) = %v, want %v", c.err, got, c.want)
		}
	}
}

type fakeGraphQL struct {
	query  string
	vars   map[string]any
	answer string
}

func (f *fakeGraphQL) GraphQL(_ context.Context, query string, vars map[string]any, out any) error {
	f.query, f.vars = query, vars
	return json.Unmarshal([]byte(f.answer), out)
}

func TestMarkReady(t *testing.T) {
	t.Parallel()
	g := &fakeGraphQL{answer: `{"markPullRequestReadyForReview":{"pullRequest":{"isDraft":false}}}`}
	if err := MarkReady(ctx, g, "PR_kw"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(g.query, "markPullRequestReadyForReview") || g.vars["id"] != "PR_kw" {
		t.Fatalf("query %q, vars %v", g.query, g.vars)
	}
	g.answer = `{"markPullRequestReadyForReview":{"pullRequest":{"isDraft":true}}}`
	if err := MarkReady(ctx, g, "PR_kw"); err == nil {
		t.Fatal("a pull request still a draft must be an error")
	}
	g.answer = `{"convertPullRequestToDraft":{"pullRequest":{"isDraft":false}}}`
	if err := MarkDraft(ctx, g, "PR_kw"); err == nil {
		t.Fatal("a pull request still ready must be an error")
	}
	g.answer = `{"repository":{"pullRequest":null}}`
	if _, err := EnsureDraftState(ctx, g, "o", "r", 7); err == nil {
		t.Fatal("EnsureDraftState(nil PR) must return an error")
	}
}

func TestTheAskIsTheOneFixedCommand(t *testing.T) {
	t.Parallel()
	head := strings.Repeat("cd", 20)
	ask := AskCodeRabbit(head)
	if ask != "@coderabbitai review\n\n<!-- agy-sdlc:review-asked "+head+" -->\n"+AgentMarker+"\n" {
		t.Fatalf("AskCodeRabbit() = %q", ask)
	}
	if AskMarker("x --> @evil") != "<!-- agy-sdlc:review-asked unknown -->" || AskMarker(head) == ReadyMarker(head) {
		t.Fatalf("AskMarker() = %q; it holds a head only as a full SHA, and differs from the ready note's", AskMarker("x --> @evil"))
	}
	if err := CheckOutgoing(ask); err != nil {
		t.Fatal(err)
	}
	verify := AskCodeRabbitVerify(head)
	if verify != "@coderabbitai verify\n\n<!-- agy-sdlc:verify-asked "+head+" -->\n"+AgentMarker+"\n" {
		t.Fatalf("AskCodeRabbitVerify() = %q", verify)
	}
	if VerifyMarker("x --> @evil") != "<!-- agy-sdlc:verify-asked unknown -->" || VerifyMarker(head) == AskMarker(head) || VerifyMarker(head) == ReadyMarker(head) {
		t.Fatalf("VerifyMarker() = %q; it holds a head only as a full SHA, and differs from review and ready markers", VerifyMarker("x --> @evil"))
	}
	if err := CheckOutgoing(verify); err != nil {
		t.Fatal(err)
	}
}

func TestTheReadyNoteIsDefused(t *testing.T) {
	t.Parallel()
	head := strings.Repeat("ab", 20)
	note := ReadyNote(head, "CodeRabbit reviewed abababa. @someone fixes #3")
	if !strings.HasPrefix(note, ReadyMarker(head)) || strings.Contains(note, "@someone") || strings.Contains(note, "fixes #3") {
		t.Fatalf("ReadyNote() = %q", note)
	}
	// The marker names the head, and only ever as a full SHA.
	if ReadyMarker(head) != "<!-- agy-sdlc:ready "+head+" -->" || !strings.HasPrefix(ReadyMarker(head), ReadyMarkerPrefix) || ReadyMarker("x --> @evil") != "<!-- agy-sdlc:ready unknown -->" {
		t.Fatalf("ReadyMarker() = %q, %q", ReadyMarker(head), ReadyMarker("x --> @evil"))
	}
}

func TestAGitFailureThatSaysNothingIsItsExit(t *testing.T) {
	t.Parallel()
	g := gitRunner{dir: t.TempDir(), token: "ghs_" + strings.Repeat("Ab1", 12)}
	if _, err := g.run(ctx, nil, "config", "--get", "agy.none"); err == nil || err.Error() != "git config: exit status 1" {
		t.Errorf("run(config --get agy.none) = %v; want git's exit alone", err)
	}
}

func TestValidBranchNameAndAdoptedPush(t *testing.T) {
	t.Parallel()
	for _, good := range []string{"feat/login", "fix-42", "agy/KW-12", "user/sub/topic_1.2"} {
		if !ValidBranchName(good) {
			t.Errorf("ValidBranchName(%q) = false, want true", good)
		}
	}
	for _, bad := range []string{"", "main", "MAIN", "master", "Master", "HEAD", "head", "../x", "a..b", "a//b", "-flag", "/lead", "trail/", "trail.", "a/.hidden", "a/b.lock", "foo.lock", "has space"} {
		if ValidBranchName(bad) {
			t.Errorf("ValidBranchName(%q) = true, want false", bad)
		}
	}
	remote, work, base := origin(t)
	git(t, work, "push", "-q", "origin", base+":refs/heads/feat/adopted")
	patch := patchFrom(t, work, base, map[string]string{"notes.md": "adopted\n"})
	ch := change(remote, base, patch, false)
	ch.Branch = "feat/adopted"
	if _, err := Push(ctx, token, bot, owner, ch, t.TempDir()); err == nil {
		t.Fatal("pushed to a non-agy branch without AdoptedBranch")
	}
	ch.AdoptedBranch = true
	// NewBranch is never allowed on a non-agy branch, even with AdoptedBranch.
	ch.NewBranch = true
	if _, err := Push(ctx, token, bot, owner, ch, t.TempDir()); err == nil {
		t.Fatal("created a new non-agy branch")
	}
	ch.NewBranch = false
	got, err := Push(ctx, token, bot, owner, ch, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if tip := git(t, t.TempDir(), "--git-dir="+remote, "rev-parse", "feat/adopted"); tip != got.SHA {
		t.Fatalf("adopted branch tip = %s, want %s", tip, got.SHA)
	}
	if TakeoverNote() != Tag+" Taking over this pull request.\n\n"+AgentMarker+"\n" {
		t.Errorf("TakeoverNote() = %q", TakeoverNote())
	}
	if DisconnectNote() != Tag+" Disconnected from this pull request.\n\n"+AgentMarker+"\n" {
		t.Errorf("DisconnectNote() = %q", DisconnectNote())
	}
}

func TestBehindReportsWhenHeadLacksBaseCommit(t *testing.T) {
	t.Parallel()
	base := strings.Repeat("a1", 20)
	head := strings.Repeat("b2", 20)
	cmpPath := fmt.Sprintf("/repos/o/r/compare/%s...%s?per_page=1", base, head)
	for name, tc := range map[string]struct {
		body string
		want bool
	}{
		"behind":              {`{"status":"behind","behind_by":3}`, true},
		"behind zero count":   {`{"status":"behind","behind_by":0}`, true},
		"diverged":            {`{"status":"diverged","behind_by":1}`, true},
		"diverged zero count": {`{"status":"diverged","behind_by":0}`, true},
		"ahead":               {`{"status":"ahead","behind_by":0}`, false},
		"identical":           {`{"status":"identical","behind_by":0}`, false},
	} {
		got, err := Behind(ctx, pathAPI{cmpPath: tc.body}, "o", "r", base, head)
		if err != nil || got != tc.want {
			t.Errorf("%s: Behind() = %v, %v; want %v", name, got, err, tc.want)
		}
	}
	if got, err := Behind(ctx, pathAPI{}, "o", "r", base, base); err != nil || got {
		t.Fatalf("Behind(same SHA) = %v, %v; want false without API call", got, err)
	}
	if _, err := Behind(ctx, pathAPI{}, "o", "r", "short", head); err == nil {
		t.Fatal("Behind(short base) = nil error")
	}
	if _, err := Behind(ctx, pathAPI{}, "o", "r", base, "short"); err == nil {
		t.Fatal("Behind(short head) = nil error")
	}
	if _, err := Behind(ctx, pathAPI{}, "o", "r", base, head); err == nil {
		t.Fatal("Behind(API error) = nil error")
	}
}

func TestPushMergeCommitVerifiesBothParentsProtectedPathsSymlinksSecretsAndAdoption(t *testing.T) {
	t.Parallel()
	remote, work, root := origin(t)
	upstreamFixture := "sk-ant-" + strings.Repeat("m", 24)

	// Create PR branch agy/KW-1 from root.
	git(t, work, "checkout", "-q", "--detach", root)
	write(t, work, "card.ts", "export const bg = '#000'\n")
	git(t, work, "add", "-A")
	git(t, work, "commit", "-q", "-m", "pr commit")
	headSHA := git(t, work, "rev-parse", "HEAD")
	git(t, work, "push", "-q", "origin", headSHA+":refs/heads/agy/KW-1")

	// Advance main with code, a protected workflow update, a pre-existing fixture, and a symlink.
	git(t, work, "checkout", "-q", "--detach", root)
	write(t, work, "tokens.ts", "export const lightBg = '#fff'\n")
	write(t, work, ".github/workflows/ci.yml", "on: [push, pull_request]\n")
	write(t, work, "fixture.txt", "sample="+upstreamFixture+"\n")
	if err := os.Symlink("tokens.ts", filepath.Join(work, "tokens-link.ts")); err != nil {
		t.Fatal(err)
	}
	git(t, work, "add", "-A")
	git(t, work, "commit", "-q", "-m", "upstream main")
	baseSHA := git(t, work, "rev-parse", "HEAD")
	git(t, work, "push", "-q", "origin", baseSHA+":refs/heads/main")

	// Validation guards on MergeParent.
	for name, mutate := range map[string]func(*Change){
		"merge on new branch": func(c *Change) { c.NewBranch = true },
		"short merge parent":  func(c *Change) { c.MergeParent = baseSHA[:10] },
		"same parent":         func(c *Change) { c.MergeParent = headSHA },
	} {
		t.Run(name, func(t *testing.T) {
			c := change(remote, headSHA, nil, false)
			c.MergeParent = baseSHA
			mutate(&c)
			if _, err := Push(ctx, token, bot, owner, c, t.TempDir()); err == nil {
				t.Fatal("expected validation error")
			}
		})
	}

	// Build full harmonized merge tree patch against headSHA.
	git(t, work, "checkout", "-q", "--detach", headSHA)
	write(t, work, "card.ts", "import { lightBg } from './tokens'\nexport const bg = lightBg\n")
	write(t, work, "tokens.ts", "export const lightBg = '#fff'\n")
	write(t, work, ".github/workflows/ci.yml", "on: [push, pull_request]\n")
	write(t, work, "fixture.txt", "sample="+upstreamFixture+"\n")
	if err := os.Symlink("tokens.ts", filepath.Join(work, "tokens-link.ts")); err != nil {
		t.Fatal(err)
	}
	git(t, work, "add", "-A")
	validMergePatch := []byte(git(t, work, "diff", "--cached", "--binary", headSHA) + "\n")
	git(t, work, "reset", "-q", "--hard", headSHA)
	git(t, work, "clean", "-qfdx")

	// 1. Omitting upstream's protected .github/workflows/ci.yml update (rollback) is refused.
	rollbackPatch := patchFrom(t, work, headSHA, map[string]string{"tokens.ts": "export const lightBg = '#fff'\n"})
	rollbackCh := change(remote, headSHA, rollbackPatch, false)
	rollbackCh.MergeParent = baseSHA
	if _, err := Push(ctx, token, bot, owner, rollbackCh, t.TempDir()); err == nil || !strings.Contains(err.Error(), ".github/workflows/ci.yml") {
		t.Fatalf("rollback of upstream protected path = %v; want refusal on .github/workflows/ci.yml", err)
	}

	// 2. Agent-added symlink or agent-added secret on top of merge is refused.
	git(t, work, "checkout", "-q", "--detach", headSHA)
	write(t, work, ".github/workflows/ci.yml", "on: [push, pull_request]\n")
	if err := os.Symlink("card.ts", filepath.Join(work, "agent-link.ts")); err != nil {
		t.Fatal(err)
	}
	git(t, work, "add", "-A")
	badLinkPatch := []byte(git(t, work, "diff", "--cached", "--binary", headSHA) + "\n")
	git(t, work, "reset", "-q", "--hard", headSHA)
	git(t, work, "clean", "-qfdx")
	badLinkCh := change(remote, headSHA, badLinkPatch, false)
	badLinkCh.MergeParent = baseSHA
	if _, err := Push(ctx, token, bot, owner, badLinkCh, t.TempDir()); err == nil || !strings.Contains(err.Error(), "agent-link.ts") {
		t.Fatalf("agent-added symlink on merge = %v; want refusal", err)
	}

	newSecret := "ghs_" + strings.Repeat("Xy9", 12)
	badSecretPatch := patchFrom(t, work, headSHA, map[string]string{
		".github/workflows/ci.yml": "on: [push, pull_request]\n",
		"card.ts":                  "export const k = '" + newSecret + "'\n",
	})
	badSecretCh := change(remote, headSHA, badSecretPatch, false)
	badSecretCh.MergeParent = baseSHA
	if _, err := Push(ctx, token, bot, owner, badSecretCh, t.TempDir()); err == nil || !strings.Contains(err.Error(), "card.ts (GitHub token)") || strings.Contains(err.Error(), newSecret) {
		t.Fatalf("agent-added secret on merge = %v; want redacted refusal", err)
	}

	// 3. Valid harmonized 2-parent merge commit lands with parents [headSHA, baseSHA] and adopts on retry.
	mergeCh := change(remote, headSHA, validMergePatch, false)
	mergeCh.MergeParent = baseSHA
	mergeCh.Message = "KW-1: sync #7 with main\n\nAgy-Task: KW-1-r1\nAgy-Sync: 1\n"
	pushed, err := Push(ctx, token, bot, owner, mergeCh, t.TempDir())
	if err != nil || pushed.CleanMerge {
		t.Fatalf("Push(harmonized 2-parent merge) = %+v, %v; want CleanMerge=false", pushed, err)
	}
	parents := git(t, t.TempDir(), "--git-dir="+remote, "log", "-1", "--format=%P", "agy/KW-1")
	if want := headSHA + " " + baseSHA; parents != want {
		t.Fatalf("pushed commit parents = %q, want %q", parents, want)
	}
	time.Sleep(1100 * time.Millisecond)
	adopted, err := Push(ctx, token, bot, owner, mergeCh, t.TempDir())
	if err != nil || !adopted.Adopted || adopted.SHA != pushed.SHA || adopted.CleanMerge {
		t.Fatalf("second Push(2-parent merge) = %+v, %v; want crash-retry adoption", adopted, err)
	}

	// 4. Empty-patch 2-parent merge commit succeeds when conflict resolved to Parent and protected paths match.
	git(t, work, "checkout", "-q", "--detach", baseSHA)
	write(t, work, "site.txt", "main v2\n")
	git(t, work, "add", "-A")
	git(t, work, "commit", "-q", "-m", "main v2")
	baseSHA2 := git(t, work, "rev-parse", "HEAD")
	git(t, work, "push", "-q", "origin", baseSHA2+":refs/heads/main")

	emptyMergeCh := change(remote, pushed.SHA, nil, false)
	emptyMergeCh.MergeParent = baseSHA2
	emptyMergeCh.Message = "KW-1: sync #7 with main\n\nAgy-Task: KW-1-r2\nAgy-Sync: 2\n"
	pushed2, err := Push(ctx, token, bot, owner, emptyMergeCh, t.TempDir())
	if err != nil || pushed2.CleanMerge {
		t.Fatalf("Push(empty-patch 2-parent merge) = %+v, %v; want CleanMerge=false", pushed2, err)
	}
	parents2 := git(t, t.TempDir(), "--git-dir="+remote, "log", "-1", "--format=%P", "agy/KW-1")
	if want := pushed.SHA + " " + baseSHA2; parents2 != want {
		t.Fatalf("empty-patch merge parents = %q, want %q", parents2, want)
	}

	// 4b. Untouched clean 3-way merge reports CleanMerge=true.
	git(t, work, "fetch", "-q", "origin", "agy/KW-1")
	git(t, work, "checkout", "-q", "--detach", baseSHA2)
	write(t, work, "extra.txt", "upstream clean\n")
	git(t, work, "add", "-A")
	git(t, work, "commit", "-q", "-m", "main v3")
	baseSHA3 := git(t, work, "rev-parse", "HEAD")
	git(t, work, "push", "-q", "origin", baseSHA3+":refs/heads/main")

	cleanPatch := patchFrom(t, work, pushed2.SHA, map[string]string{
		"extra.txt": "upstream clean\n",
	})
	cleanMergeCh := change(remote, pushed2.SHA, cleanPatch, false)
	cleanMergeCh.MergeParent = baseSHA3
	cleanMergeCh.Message = "KW-1: sync #7 with main\n\nAgy-Task: KW-1-r3\nAgy-Sync: 3\n"
	pushedClean, err := Push(ctx, token, bot, owner, cleanMergeCh, t.TempDir())
	if err != nil || !pushedClean.CleanMerge {
		t.Fatalf("Push(clean 2-parent merge) = %+v, %v; want CleanMerge=true", pushedClean, err)
	}

	// 5. 3-way conflict on a protected path is refused before applying any patch.
	git(t, work, "fetch", "-q", "origin", "agy/KW-1")
	git(t, work, "checkout", "-q", "--detach", pushedClean.SHA)
	write(t, work, ".github/workflows/ci.yml", "on: schedule\n")
	git(t, work, "add", "-A")
	git(t, work, "commit", "-q", "-m", "branch workflow edit")
	protHead := git(t, work, "rev-parse", "HEAD")
	git(t, work, "push", "-q", "origin", protHead+":refs/heads/agy/KW-2")

	git(t, work, "checkout", "-q", "--detach", baseSHA3)
	write(t, work, ".github/workflows/ci.yml", "on: workflow_dispatch\n")
	git(t, work, "add", "-A")
	git(t, work, "commit", "-q", "-m", "main workflow edit")
	protBase := git(t, work, "rev-parse", "HEAD")
	git(t, work, "push", "-q", "origin", protBase+":refs/heads/main")

	protConflictCh := change(remote, protHead, nil, false)
	protConflictCh.Branch = "agy/KW-2"
	protConflictCh.MergeParent = protBase
	if _, err := Push(ctx, token, bot, owner, protConflictCh, t.TempDir()); err == nil || !strings.Contains(err.Error(), "refusing to publish merge conflict on protected paths: .github/workflows/ci.yml") {
		t.Fatalf("protected merge conflict = %v; want refusal", err)
	}

	// 6. Staged 160000 submodule gitlink is refused even when matching MergeParent.
	git(t, work, "checkout", "-q", "--detach", baseSHA3)
	git(t, work, "update-index", "--add", "--cacheinfo", "160000,"+baseSHA3+",vendor/sub")
	git(t, work, "commit", "-q", "-m", "main adds submodule")
	subBase := git(t, work, "rev-parse", "HEAD")
	git(t, work, "push", "-q", "origin", subBase+":refs/heads/main-sub")
	subPatch := git(t, work, "diff", "--binary", baseSHA3, subBase)

	subMergeCh := change(remote, pushedClean.SHA, []byte(subPatch+"\n"), false)
	subMergeCh.MergeParent = subBase
	if _, err := Push(ctx, token, bot, owner, subMergeCh, t.TempDir()); err == nil || !strings.Contains(err.Error(), "refusing to publish symlinks or submodules: vendor/sub") {
		t.Fatalf("submodule merge = %v; want refusal", err)
	}

	// 7. Non-linear criss-cross history deeper than --depth=64 deepens past the first
	// shallow merge-base so protected-path 3-way merge uses the true virtual merge base.
	git(t, work, "checkout", "-q", "--orphan", "criss-root")
	git(t, work, "rm", "-rf", "-q", ".")
	write(t, work, ".github/workflows/ci.yml", "v0\n")
	write(t, work, "app.txt", "v0\n")
	git(t, work, "add", "-A")
	git(t, work, "commit", "-q", "-m", "criss root")
	crissRoot := git(t, work, "rev-parse", "HEAD")

	git(t, work, "checkout", "-q", "--detach", crissRoot)
	write(t, work, "app.txt", "shallow-common\n")
	git(t, work, "add", "-A")
	git(t, work, "commit", "-q", "-m", "shallow common ancestor M")
	shallowM := git(t, work, "rev-parse", "HEAD")

	git(t, work, "checkout", "-q", "--detach", crissRoot)
	write(t, work, ".github/workflows/ci.yml", "v1\n")
	git(t, work, "add", "-A")
	git(t, work, "commit", "-q", "-m", "deep common ancestor D0")
	deepD0 := git(t, work, "rev-parse", "HEAD")

	treeD0 := git(t, work, "rev-parse", deepD0+"^{tree}")
	pTip := deepD0
	for i := range 68 {
		pTip = git(t, work, "commit-tree", treeD0, "-p", pTip, "-m", fmt.Sprintf("p-%d", i))
	}
	bTip := deepD0
	for i := range 67 {
		bTip = git(t, work, "commit-tree", treeD0, "-p", bTip, "-m", fmt.Sprintf("b-%d", i))
	}
	git(t, work, "checkout", "-q", "--detach", bTip)
	write(t, work, ".github/workflows/ci.yml", "v2\n")
	git(t, work, "add", "-A")
	git(t, work, "commit", "-q", "-m", "b-68 updates ci.yml to v2")
	bTip = git(t, work, "rev-parse", "HEAD")

	git(t, work, "checkout", "-q", "--detach", shallowM)
	git(t, work, "merge", "--no-ff", "-q", "-m", "pr merges deep D0 chain", pTip)
	write(t, work, "pr.txt", "feature\n")
	git(t, work, "add", "-A")
	git(t, work, "commit", "-q", "-m", "pr feature")
	deepHead := git(t, work, "rev-parse", "HEAD")
	git(t, work, "push", "-q", "origin", deepHead+":refs/heads/agy/KW-deep")

	git(t, work, "checkout", "-q", "--detach", shallowM)
	git(t, work, "merge", "--no-ff", "-q", "-m", "main merges deep B chain", bTip)
	deepBase := git(t, work, "rev-parse", "HEAD")
	git(t, work, "push", "-q", "origin", deepBase+":refs/heads/main-deep")

	deepPatch := patchFrom(t, work, deepHead, map[string]string{
		".github/workflows/ci.yml": "v2\n",
	})
	deepMergeCh := change(remote, deepHead, deepPatch, false)
	deepMergeCh.Branch = "agy/KW-deep"
	deepMergeCh.MergeParent = deepBase
	deepMergeCh.Message = "KW-1: sync #7 with main-deep\n\nAgy-Task: KW-1-r4\nAgy-Sync: 4\n"
	pushedDeep, err := Push(ctx, token, bot, owner, deepMergeCh, t.TempDir())
	if err != nil || !pushedDeep.CleanMerge {
		t.Fatalf("Push(deep criss-cross merge) = %+v, %v; want CleanMerge=true after deepening past shallow M", pushedDeep, err)
	}

	// Shallow source repository where --unshallow still leaves history incomplete
	// (shallowM is reachable, while deepD0 lies past the shallow boundary) is refused.
	git(t, work, "push", "-q", "origin", deepHead+":refs/heads/agy/KW-shallow")
	shallowRoot := t.TempDir()
	shallowRemote := filepath.Join(shallowRoot, "shallow-origin.git")
	git(t, shallowRoot, "init", "-q", "--bare", "-b", "main", shallowRemote)
	git(t, shallowRoot, "--git-dir="+shallowRemote, "fetch", "-q", "--depth=4", "file://"+remote, "refs/heads/agy/KW-shallow:refs/heads/agy/KW-shallow", "refs/heads/main-deep:refs/heads/main-deep")
	shallowMergeCh := change(shallowRemote, deepHead, deepPatch, false)
	shallowMergeCh.Branch = "agy/KW-shallow"
	shallowMergeCh.MergeParent = deepBase
	shallowMergeCh.Message = "KW-1: sync #7 with shallow main-deep\n\nAgy-Task: KW-1-r5\nAgy-Sync: 5\n"
	if _, err := Push(ctx, token, bot, owner, shallowMergeCh, t.TempDir()); err == nil || !strings.Contains(err.Error(), "history incomplete after fetch") {
		t.Fatalf("Push(shallow source remote) = %v; want history incomplete after fetch", err)
	}

	// 8. Moved-aside file/directory collision on a protected path (e.g. policy.txt vs
	// policy.txt/notes.txt, which git reports under policy.txt~...) is refused before
	// applying any patch or creating a commit, in either parent direction.
	git(t, work, "checkout", "-q", "--detach", baseSHA3)
	write(t, work, "policy.txt", "v0\n")
	git(t, work, "add", "-A")
	git(t, work, "commit", "-q", "-m", "add protected policy.txt")
	policyRoot := git(t, work, "rev-parse", "HEAD")

	git(t, work, "checkout", "-q", "--detach", policyRoot)
	write(t, work, "policy.txt", "v1-file\n")
	git(t, work, "add", "-A")
	git(t, work, "commit", "-q", "-m", "edit policy.txt as regular file")
	policyFileTip := git(t, work, "rev-parse", "HEAD")
	git(t, work, "push", "-q", "origin", policyFileTip+":refs/heads/agy/KW-policy-file")

	git(t, work, "checkout", "-q", "--detach", policyRoot)
	git(t, work, "rm", "-q", "policy.txt")
	write(t, work, "policy.txt/notes.txt", "dir-notes\n")
	git(t, work, "add", "-A")
	git(t, work, "commit", "-q", "-m", "replace policy.txt with directory")
	policyDirTip := git(t, work, "rev-parse", "HEAD")
	git(t, work, "push", "-q", "origin", policyDirTip+":refs/heads/agy/KW-policy-dir")

	for _, tc := range []struct {
		name, branch, parent, mergeParent string
	}{
		{"file vs dir", "agy/KW-policy-file", policyFileTip, policyDirTip},
		{"dir vs file", "agy/KW-policy-dir", policyDirTip, policyFileTip},
	} {
		pubDir := t.TempDir()
		policyCh := change(remote, tc.parent, []byte("corrupt patch that would fail git apply\n"), false)
		policyCh.Branch = tc.branch
		policyCh.MergeParent = tc.mergeParent
		policyCh.Protected = func(paths []string) []string {
			var hits []string
			for _, p := range paths {
				if strings.HasPrefix(p, ".github/") || p == "policy.txt" {
					hits = append(hits, p)
				}
			}
			return hits
		}
		_, perr := Push(ctx, token, bot, owner, policyCh, pubDir)
		if perr == nil || !strings.Contains(perr.Error(), "refusing to publish merge conflict on protected paths: policy.txt") {
			t.Fatalf("Push(%s) = %v; want refusal on policy.txt before git apply", tc.name, perr)
		}
		if gotHead := git(t, pubDir, "rev-parse", "HEAD"); gotHead != tc.parent {
			t.Fatalf("Push(%s) moved pubDir HEAD to %s, want %s (no commit created)", tc.name, gotHead, tc.parent)
		}
		if gotTip := git(t, t.TempDir(), "--git-dir="+remote, "rev-parse", tc.branch); gotTip != tc.parent {
			t.Fatalf("Push(%s) moved remote %s to %s, want %s", tc.name, tc.branch, gotTip, tc.parent)
		}
	}

	// 9. Merge-link rules allow upstream submodule removal and unchanged parent symlinks,
	// refuse retargeted symlinks, and reject unrelated orphan histories.
	gr := gitRunner{dir: work, token: token}
	allowedDel, err := gr.disallowedMergeLinks(ctx, []stagedFile{{status: 'D', oldMode: "160000", mode: "000000", path: "vendor/sub"}}, subBase, baseSHA3)
	if err != nil || len(allowedDel) != 0 {
		t.Fatalf("disallowedMergeLinks(upstream submodule deletion) = %v, %v; want empty", allowedDel, err)
	}
	refusedKeep, err := gr.disallowedMergeLinks(ctx, []stagedFile{{status: 'D', oldMode: "160000", mode: "000000", path: "vendor/sub"}}, subBase, subBase)
	if err != nil || len(refusedKeep) != 1 || refusedKeep[0] != "vendor/sub" {
		t.Fatalf("disallowedMergeLinks(agent submodule deletion) = %v, %v; want [vendor/sub]", refusedKeep, err)
	}

	git(t, work, "checkout", "-q", "--detach", baseSHA3)
	write(t, work, "pr-link.txt", "branch before upstream symlink\n")
	git(t, work, "add", "-A")
	git(t, work, "commit", "-q", "-m", "pr before upstream symlink")
	linkHead := git(t, work, "rev-parse", "HEAD")
	git(t, work, "push", "-q", "origin", linkHead+":refs/heads/agy/KW-link")

	git(t, work, "checkout", "-q", "--detach", baseSHA3)
	if err := os.Symlink("extra.txt", filepath.Join(work, "extra-link.txt")); err != nil {
		t.Fatal(err)
	}
	git(t, work, "add", "-A")
	git(t, work, "commit", "-q", "-m", "main adds symlink")
	linkBase := git(t, work, "rev-parse", "HEAD")
	git(t, work, "push", "-q", "origin", linkBase+":refs/heads/main-link")

	linkPatch := git(t, work, "diff", "--binary", baseSHA3, linkBase)
	linkCh := change(remote, linkHead, []byte(linkPatch+"\n"), false)
	linkCh.Branch = "agy/KW-link"
	linkCh.MergeParent = linkBase
	linkCh.Message = "KW-1: sync #7 with upstream symlink\n\nAgy-Task: KW-1-r6\nAgy-Sync: 6\n"
	pushedLink, err := Push(ctx, token, bot, owner, linkCh, t.TempDir())
	if err != nil || !pushedLink.CleanMerge {
		t.Fatalf("Push(upstream parent symlink) = %+v, %v; want CleanMerge=true", pushedLink, err)
	}

	// Retargeting the symlink to a new target not in either parent is refused.
	git(t, work, "fetch", "-q", "origin", "agy/KW-link")
	git(t, work, "checkout", "-q", "--detach", pushedLink.SHA)
	if err := os.Remove(filepath.Join(work, "extra-link.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("secret.txt", filepath.Join(work, "extra-link.txt")); err != nil {
		t.Fatal(err)
	}
	git(t, work, "add", "extra-link.txt")
	retargetPatch := git(t, work, "diff", "--cached", "--binary", pushedLink.SHA)
	git(t, work, "reset", "-q", "--hard", pushedLink.SHA)

	retargetCh := change(remote, pushedLink.SHA, []byte(retargetPatch+"\n"), false)
	retargetCh.Branch = "agy/KW-link"
	retargetCh.MergeParent = linkBase
	if _, err := Push(ctx, token, bot, owner, retargetCh, t.TempDir()); err == nil || !strings.Contains(err.Error(), "refusing to publish symlinks or submodules: extra-link.txt") {
		t.Fatalf("Push(retargeted symlink) = %v; want refusal", err)
	}

	// Unrelated orphan history fails merge-base after deepening.
	git(t, work, "checkout", "-q", "--orphan", "unrelated-root")
	git(t, work, "rm", "-rf", "-q", ".")
	write(t, work, "unrelated.txt", "orphan\n")
	git(t, work, "add", "-A")
	git(t, work, "commit", "-q", "-m", "unrelated root")
	unrelatedTip := git(t, work, "rev-parse", "HEAD")
	git(t, work, "push", "-q", "origin", unrelatedTip+":refs/heads/main-unrelated")

	orphanCh := change(remote, pushedLink.SHA, nil, false)
	orphanCh.Branch = "agy/KW-link"
	orphanCh.MergeParent = unrelatedTip
	if _, err := Push(ctx, token, bot, owner, orphanCh, t.TempDir()); err == nil || !strings.Contains(err.Error(), "merge-base") {
		t.Fatalf("Push(unrelated history) = %v; want merge-base failure", err)
	}

	shallowPath := filepath.Join(work, ".git", "shallow")
	if err := os.WriteFile(shallowPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if !gr.hasCompleteMergeBase(ctx, linkHead, linkBase) {
		t.Fatal("hasCompleteMergeBase(empty shallow file) = false, want true")
	}
	_ = os.Remove(shallowPath)

	if got := short("abc"); got != "abc" {
		t.Fatalf("short(abc) = %q, want abc", got)
	}
	if got := movedAsidePaths(unmergedEntry{path: "plain.txt"}, nil, nil, nil); len(got) != 0 {
		t.Fatalf("movedAsidePaths(no tilde) = %v, want empty", got)
	}
	u := unmergedEntry{path: "cfg.yml~HEAD", stage2: "100644:aaa"}
	pTree := map[string]string{"cfg.yml": "100644:aaa", "cfg.yml~HEAD": "100644:other"}
	if got := movedAsidePaths(u, map[string]string{"cfg.yml": "100644:ok"}, pTree, nil); len(got) != 0 {
		t.Fatalf("movedAsidePaths(stage0 resolved) = %v, want empty", got)
	}
	if got := movedAsidePaths(u, nil, pTree, nil); len(got) != 1 || got[0] != "cfg.yml" {
		t.Fatalf("movedAsidePaths(stage2 match) = %v, want [cfg.yml]", got)
	}
}

func TestPushReportsHeldFilesOnSingleParentAndTwoParentMerges(t *testing.T) {
	t.Parallel()
	remote, work, base := origin(t)
	heldFn := func(paths []string) []string {
		var out []string
		for _, p := range paths {
			if p == "AGENTS.md" || p == ".coderabbit.yaml" {
				out = append(out, p)
			}
		}
		return out
	}

	// 1. Single-parent push runs BeforePush (aborting before git push on error) and records review-held files in Pushed.Held.
	p1 := patchFrom(t, work, base, map[string]string{"AGENTS.md": "# Rules\nv1\n", "site.txt": "hi\nv2\n"})
	chAbort := change(remote, base, p1, true)
	chAbort.Held = heldFn
	chAbort.BeforePush = func(held []string) error { return errors.New("abort before push") }
	git(t, remote, "update-ref", "refs/other/refs/heads/"+chAbort.Branch, base)
	if _, err := Push(ctx, token, bot, owner, chAbort, t.TempDir()); err == nil || !strings.Contains(err.Error(), "abort before push") {
		t.Fatalf("Push(BeforePush error) = %v, want abort before push", err)
	}
	if refs := git(t, remote, "for-each-ref", "--format=%(refname)", "refs/heads/"+chAbort.Branch); strings.TrimSpace(refs) != "" {
		t.Fatalf("remote branch created despite BeforePush error: %q", refs)
	}
	var seenBeforePush []string
	ch1 := change(remote, base, p1, true)
	ch1.Held = heldFn
	ch1.BeforePush = func(held []string) error {
		seenBeforePush = append([]string{}, held...)
		return nil
	}
	got1, err := Push(ctx, token, bot, owner, ch1, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got1.Held, ",") != "AGENTS.md" || strings.Join(seenBeforePush, ",") != "AGENTS.md" {
		t.Fatalf("single-parent Held = %v (beforePush=%v), want [AGENTS.md]", got1.Held, seenBeforePush)
	}

	// 2. Clean 2-parent merge where main updates .coderabbit.yaml does NOT mark .coderabbit.yaml held.
	git(t, work, "checkout", "-q", "main")
	write(t, work, ".coderabbit.yaml", "reviews: {}\n")
	git(t, work, "add", ".coderabbit.yaml")
	git(t, work, "commit", "-q", "-m", "main coderabbit config")
	git(t, work, "push", "-q", "origin", "HEAD:main")
	mainClean := git(t, work, "rev-parse", "HEAD")

	git(t, work, "fetch", "-q", "origin", "agy/KW-1")
	git(t, work, "checkout", "-q", "--detach", got1.SHA)
	git(t, work, "merge", "-q", "--no-commit", "--no-ff", mainClean)
	mergePatch := git(t, work, "diff", "--cached", "--binary", got1.SHA) + "\n"
	git(t, work, "reset", "-q", "--hard", got1.SHA)

	chMergeClean := change(remote, got1.SHA, []byte(mergePatch), false)
	chMergeClean.MergeParent = mainClean
	chMergeClean.Held = heldFn
	gotClean, err := Push(ctx, token, bot, owner, chMergeClean, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if len(gotClean.Held) != 0 || !gotClean.CleanMerge {
		t.Fatalf("clean 2-parent merge Held = %v, CleanMerge = %v; want empty and true", gotClean.Held, gotClean.CleanMerge)
	}

	// 3. Conflicted 2-parent merge on AGENTS.md resolved even by deletion IS reported in Pushed.Held.
	git(t, work, "checkout", "-q", "main")
	write(t, work, "AGENTS.md", "# Main conflicting rules\n")
	git(t, work, "add", "AGENTS.md")
	git(t, work, "commit", "-q", "-m", "main conflicting AGENTS")
	git(t, work, "push", "-q", "origin", "HEAD:main")
	mainConf := git(t, work, "rev-parse", "HEAD")

	git(t, work, "fetch", "-q", "origin", "agy/KW-1")
	git(t, work, "checkout", "-q", "--detach", gotClean.SHA)
	git(t, work, "rm", "-q", "AGENTS.md")
	delPatch := git(t, work, "diff", "--cached", "--binary", gotClean.SHA) + "\n"
	git(t, work, "reset", "-q", "--hard", gotClean.SHA)

	chConf := change(remote, gotClean.SHA, []byte(delPatch), false)
	chConf.MergeParent = mainConf
	chConf.Held = heldFn
	gotConf, err := Push(ctx, token, bot, owner, chConf, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(gotConf.Held, ",") != "AGENTS.md" || gotConf.CleanMerge {
		t.Fatalf("conflicted 2-parent merge Held = %v, CleanMerge = %v; want [AGENTS.md] and false", gotConf, gotConf.CleanMerge)
	}
}

func TestPushResolvesCommittedSymlinkAliasesForProtectedAndHeld(t *testing.T) {
	t.Parallel()
	remote, work, base := origin(t)
	git(t, work, "checkout", "-q", "--detach", base)
	write(t, work, "guidance/AGENTS.md", "# Guidance\nv0\n")
	write(t, work, "guidance/secret.txt", "locked\n")
	if err := os.Symlink("guidance", filepath.Join(work, "docs")); err != nil {
		t.Fatal(err)
	}
	git(t, work, "add", "-A")
	git(t, work, "commit", "-q", "-m", "commit docs symlink")
	git(t, work, "push", "-q", "origin", "HEAD:main")
	symBase := git(t, work, "rev-parse", "HEAD")

	protFn := func(paths []string) []string {
		var out []string
		for _, p := range paths {
			if p == "docs/secret.txt" {
				out = append(out, p)
			}
		}
		return out
	}
	heldFn := func(paths []string) []string {
		var out []string
		for _, p := range paths {
			if p == "docs/AGENTS.md" {
				out = append(out, p)
			}
		}
		return out
	}

	// 1. Single-parent edit to real target guidance/secret.txt is refused via symlink alias docs/secret.txt.
	pProt := patchFrom(t, work, symBase, map[string]string{"guidance/secret.txt": "tampered\n"})
	chProt := change(remote, symBase, pProt, true)
	chProt.Branch = "agy/KW-sym"
	chProt.Protected = protFn
	if _, err := Push(ctx, token, bot, owner, chProt, t.TempDir()); err == nil || !strings.Contains(err.Error(), "docs/secret.txt") {
		t.Fatalf("Push(protected symlink target) = %v; want refusal naming docs/secret.txt", err)
	}

	// 2. Single-parent edit to guidance/AGENTS.md succeeds and reports alias docs/AGENTS.md in Pushed.Held.
	pHeld := patchFrom(t, work, symBase, map[string]string{"guidance/AGENTS.md": "# Guidance\nv1\n"})
	chHeld := change(remote, symBase, pHeld, true)
	chHeld.Branch = "agy/KW-sym"
	chHeld.Protected = protFn
	chHeld.Held = heldFn
	gotHeld, err := Push(ctx, token, bot, owner, chHeld, t.TempDir())
	if err != nil || strings.Join(gotHeld.Held, ",") != "docs/AGENTS.md" {
		t.Fatalf("Push(held symlink target) = %+v, %v; want Held=[docs/AGENTS.md]", gotHeld, err)
	}

	// 3. Clean 2-parent merge where main updates guidance/AGENTS.md on an unrelated branch leaves Pushed.Held empty.
	pBranch := patchFrom(t, work, symBase, map[string]string{"site.txt": "branch work\n"})
	chBranch := change(remote, symBase, pBranch, true)
	chBranch.Branch = "agy/KW-sym-clean"
	gotBranch, err := Push(ctx, token, bot, owner, chBranch, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	git(t, work, "checkout", "-q", "--detach", symBase)
	write(t, work, "guidance/AGENTS.md", "# Guidance\nupstream clean\n")
	git(t, work, "add", "guidance/AGENTS.md")
	git(t, work, "commit", "-q", "-m", "main updates guidance/AGENTS.md")
	git(t, work, "push", "-q", "origin", "HEAD:main")
	mainClean := git(t, work, "rev-parse", "HEAD")

	git(t, work, "fetch", "-q", "origin", "agy/KW-sym-clean")
	git(t, work, "checkout", "-q", "--detach", gotBranch.SHA)
	git(t, work, "merge", "-q", "--no-commit", "--no-ff", mainClean)
	cleanMergePatch := git(t, work, "diff", "--cached", "--binary", gotBranch.SHA) + "\n"
	git(t, work, "reset", "-q", "--hard", gotBranch.SHA)

	chCleanMerge := change(remote, gotBranch.SHA, []byte(cleanMergePatch), false)
	chCleanMerge.Branch = "agy/KW-sym-clean"
	chCleanMerge.MergeParent = mainClean
	chCleanMerge.Protected = protFn
	chCleanMerge.Held = heldFn
	gotCleanMerge, err := Push(ctx, token, bot, owner, chCleanMerge, t.TempDir())
	if err != nil || !gotCleanMerge.CleanMerge || len(gotCleanMerge.Held) != 0 {
		t.Fatalf("Push(clean 2-parent symlink merge) = %+v, %v; want CleanMerge=true and Held=empty", gotCleanMerge, err)
	}

	// 4. 2-parent merge where the agent resolves/modifies guidance/AGENTS.md reports docs/AGENTS.md in Pushed.Held.
	chDirtyBase := change(remote, symBase, pBranch, true)
	chDirtyBase.Branch = "agy/KW-sym-dirty"
	gotDirtyBase, err := Push(ctx, token, bot, owner, chDirtyBase, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	git(t, work, "fetch", "-q", "origin", "agy/KW-sym-dirty")
	git(t, work, "checkout", "-q", "--detach", gotDirtyBase.SHA)
	git(t, work, "merge", "-q", "--no-commit", "--no-ff", mainClean)
	write(t, work, "guidance/AGENTS.md", "# Guidance\nagent harmonized\n")
	git(t, work, "add", "guidance/AGENTS.md")
	dirtyMergePatch := git(t, work, "diff", "--cached", "--binary", gotDirtyBase.SHA) + "\n"
	git(t, work, "reset", "-q", "--hard", gotDirtyBase.SHA)

	chDirtyMerge := change(remote, gotDirtyBase.SHA, []byte(dirtyMergePatch), false)
	chDirtyMerge.Branch = "agy/KW-sym-dirty"
	chDirtyMerge.MergeParent = mainClean
	chDirtyMerge.Protected = protFn
	chDirtyMerge.Held = heldFn
	gotDirtyMerge, err := Push(ctx, token, bot, owner, chDirtyMerge, t.TempDir())
	if err != nil || gotDirtyMerge.CleanMerge || strings.Join(gotDirtyMerge.Held, ",") != "docs/AGENTS.md" {
		t.Fatalf("Push(agent-edited 2-parent symlink merge) = %+v, %v; want CleanMerge=false and Held=[docs/AGENTS.md]", gotDirtyMerge, err)
	}

	// 5. MergeParent retargeting an existing symlink name is honored (not shadowed by Parent),
	// and BeforePush is skipped when the remote branch already moved.
	git(t, work, "checkout", "-q", "--detach", mainClean)
	if err := os.Remove(filepath.Join(work, "docs")); err != nil {
		t.Fatal(err)
	}
	write(t, work, "retargeted/secret.txt", "locked2\n")
	if err := os.Symlink("retargeted", filepath.Join(work, "docs")); err != nil {
		t.Fatal(err)
	}
	git(t, work, "add", "-A")
	git(t, work, "commit", "-q", "-m", "main retargets docs -> retargeted")
	git(t, work, "push", "-q", "origin", "HEAD:main")
	mainRetarget := git(t, work, "rev-parse", "HEAD")

	git(t, work, "fetch", "-q", "origin", "agy/KW-sym-clean")
	git(t, work, "checkout", "-q", "--detach", gotCleanMerge.SHA)
	git(t, work, "merge", "-q", "--no-commit", "--no-ff", mainRetarget)
	write(t, work, "retargeted/secret.txt", "tampered via retargeted symlink\n")
	git(t, work, "add", "retargeted/secret.txt")
	retargetPatch := git(t, work, "diff", "--cached", "--binary", gotCleanMerge.SHA) + "\n"
	git(t, work, "reset", "-q", "--hard", gotCleanMerge.SHA)

	chRetarget := change(remote, gotCleanMerge.SHA, []byte(retargetPatch), false)
	chRetarget.Branch = "agy/KW-sym-clean"
	chRetarget.MergeParent = mainRetarget
	chRetarget.Protected = protFn
	if _, err := Push(ctx, token, bot, owner, chRetarget, t.TempDir()); err == nil || !strings.Contains(err.Error(), "docs/secret.txt") {
		t.Fatalf("Push(retargeted MergeParent symlink) = %v; want protected error naming docs/secret.txt", err)
	}

	beforePushCalled := false
	chStaleHook := change(remote, symBase, pBranch, false)
	chStaleHook.Branch = "agy/KW-sym-clean"
	chStaleHook.BeforePush = func([]string) error {
		beforePushCalled = true
		return nil
	}
	if _, err := Push(ctx, token, bot, owner, chStaleHook, t.TempDir()); !errors.Is(err, ErrBranchMoved) || beforePushCalled {
		t.Fatalf("Push(stale with BeforePush) = %v, beforePushCalled=%v; want ErrBranchMoved without running BeforePush", err, beforePushCalled)
	}

	// 6. Reverse symlink alias expansion fails closed on exponential fan-out.
	var fanMappings []symlinkMapping
	for i := range 20 {
		fanMappings = append(fanMappings, symlinkMapping{link: fmt.Sprintf("r%d", i), target: "."})
	}
	if _, err := matchProtectedAliases([]string{"site.txt"}, fanMappings, protFn); err == nil || !strings.Contains(err.Error(), "exceeded") {
		t.Fatalf("matchProtectedAliases(fan-out) = %v; want overflow error", err)
	}
}
