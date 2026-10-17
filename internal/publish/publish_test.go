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

	"github.com/jkjamies/agy-sdlc/internal/githubapp"
	"github.com/jkjamies/agy-sdlc/internal/proc"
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
}

func TestPushNeverOverwritesABranch(t *testing.T) {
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
}

func TestPushValidatesItsInput(t *testing.T) {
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
	if err := Unlabel(ctx, notFoundAPI{}, "o", "r", 7, "needs-human"); err != nil {
		t.Fatal(err)
	}
	api := &fakeAPI{}
	if err := Unlabel(ctx, api, "o", "r", 7, "needs human"); err != nil || api.calls[0] != "DELETE /repos/o/r/issues/7/labels/needs%20human" {
		t.Fatalf("calls = %v, err = %v", api.calls, err)
	}
}

func TestBranchFor(t *testing.T) {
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
}

func TestTheAskIsTheOneFixedCommand(t *testing.T) {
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
}

func TestTheReadyNoteIsDefused(t *testing.T) {
	head := strings.Repeat("ab", 20)
	note := ReadyNote(head, "CodeRabbit reviewed abababa. @someone fixes #3")
	if !strings.HasPrefix(note, ReadyMarker(head)) || strings.Contains(note, "@someone") || strings.Contains(note, "fixes #3") {
		t.Fatalf("ReadyNote() = %q", note)
	}
	// The marker names the head, and only ever as a full SHA.
	if ReadyMarker(head) != "<!-- agy-sdlc:ready "+head+" -->" || ReadyMarker("x --> @evil") != "<!-- agy-sdlc:ready unknown -->" {
		t.Fatalf("ReadyMarker() = %q, %q", ReadyMarker(head), ReadyMarker("x --> @evil"))
	}
}

func TestAGitFailureThatSaysNothingIsItsExit(t *testing.T) {
	g := gitRunner{dir: t.TempDir(), token: "ghs_" + strings.Repeat("Ab1", 12)}
	if _, err := g.run(ctx, nil, "config", "--get", "agy.none"); err == nil || err.Error() != "git config: exit status 1" {
		t.Errorf("run(config --get agy.none) = %v; want git's exit alone", err)
	}
}
