package publish

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/githubapp"
)

type fakeAPI struct {
	calls  []string
	bodies []map[string]any
}

func (f *fakeAPI) Do(_ context.Context, method, path string, body, out any) error {
	f.calls = append(f.calls, method+" "+path)
	m, _ := body.(map[string]any)
	f.bodies = append(f.bodies, m)
	if p, ok := out.(*struct {
		Number  int    `json:"number"`
		HTMLURL string `json:"html_url"`
	}); ok {
		p.Number, p.HTMLURL = 7, "https://github.com/o/r/pull/7"
	}
	return nil
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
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
	bot   = Bot{Login: "agy-sdlc-test[bot]", ID: 123}
	token = githubapp.Token{Value: "ghs_test"}
	ctx   = context.Background()
)

func TestPushCreatesTheBranchAsTheBot(t *testing.T) {
	remote, work, base := origin(t)
	patch := patchFrom(t, work, base, map[string]string{"site.txt": "hi\nhello\n", "notes.md": "x\n"})
	got, err := Push(ctx, token, bot, change(remote, base, patch, true), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if tip := git(t, t.TempDir(), "--git-dir="+remote, "rev-parse", "agy/KW-1"); tip != got.SHA {
		t.Fatalf("branch tip %s, pushed %s", tip, got.SHA)
	}
	if strings.Join(got.Files, ",") != "notes.md,site.txt" {
		t.Fatalf("files = %v", got.Files)
	}
	author := git(t, t.TempDir(), "--git-dir="+remote, "log", "-1", "--format=%an <%ae>|%cn|%P", "agy/KW-1")
	if want := "agy-sdlc-test[bot] <123+agy-sdlc-test[bot]@users.noreply.github.com>|agy-sdlc-test[bot]|" + base; author != want {
		t.Fatalf("commit = %q, want %q", author, want)
	}
}

func TestPushRefusesProtectedPaths(t *testing.T) {
	remote, work, base := origin(t)
	patch := patchFrom(t, work, base, map[string]string{".github/workflows/evil.yml": "on: push\n"})
	_, err := Push(ctx, token, bot, change(remote, base, patch, true), t.TempDir())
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
	_, err := Push(ctx, token, bot, change(remote, base, patch, true), t.TempDir())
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
	first, err := Push(ctx, token, bot, change(remote, base, patch, true), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// Creating the branch again fails, even with a different commit.
	again := change(remote, base, patch, true)
	again.Message = "a different commit"
	if _, err := Push(ctx, token, bot, again, t.TempDir()); err == nil || !strings.Contains(err.Error(), "already exist") {
		t.Fatalf("err = %v; a second create must fail, not overwrite", err)
	}
	// A fix round made against an older commit than the branch tip fails too.
	stale := change(remote, base, patchFrom(t, work, base, map[string]string{"other.md": "y\n"}), false)
	if _, err := Push(ctx, token, bot, stale, t.TempDir()); err == nil || !strings.Contains(err.Error(), "moved past") {
		t.Fatalf("err = %v; a stale fix round must fail", err)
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
		if _, err := Push(ctx, token, bot, change(remote, base, patch, true), t.TempDir()); err == nil {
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
		if _, err := Push(ctx, token, bot, fix, t.TempDir()); err == nil || !strings.Contains(err.Error(), "moved past") {
			t.Fatalf("err = %v; a fix round must not land on a branch that isn't at its parent", err)
		}
		if tip := git(t, t.TempDir(), "--git-dir="+remote, "rev-parse", "agy/KW-1"); tip != base {
			t.Fatalf("the branch moved to %s", tip)
		}
	})
}

func TestPushAdoptsItsOwnEarlierPush(t *testing.T) {
	remote, work, base := origin(t)
	patch := patchFrom(t, work, base, map[string]string{"notes.md": "x\n"})
	first, err := Push(ctx, token, bot, change(remote, base, patch, true), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// The same change again, as after a crash before the push was recorded.
	// Commit times have one-second resolution; a later second makes a
	// different commit, so the push itself fails and adoption has to happen.
	time.Sleep(1100 * time.Millisecond)
	again, err := Push(ctx, token, bot, change(remote, base, patch, true), t.TempDir())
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
	_, err := Push(ctx, token, bot, change(remote, base, patch, true), t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "symlinks") || !strings.Contains(err.Error(), ".claude") {
		t.Fatalf("err = %v", err)
	}
}

func TestFixRoundFastForwardsTheBranch(t *testing.T) {
	remote, work, base := origin(t)
	first, err := Push(ctx, token, bot, change(remote, base, patchFrom(t, work, base, map[string]string{"notes.md": "x\n"}), true), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	fix := change(remote, first.SHA, patchFrom(t, work, first.SHA, map[string]string{"notes.md": "x\nfixed\n"}), false)
	fix.Message = "KW-1: address review on #7, round 1\n\nAgy-Task: KW-1\nAgy-Round: 1\n"
	second, err := Push(ctx, token, bot, fix, t.TempDir())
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
			if _, err := Push(ctx, token, bot, c, t.TempDir()); err == nil {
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

func TestReplyAndEscalate(t *testing.T) {
	api := &fakeAPI{}
	if err := Reply(ctx, api, "o", "r", 7, 99, FixedReply("abc123")); err != nil {
		t.Fatal(err)
	}
	if err := Escalate(ctx, api, "o", "r", 7, "needs-human", "jkjamies", "why"); err != nil {
		t.Fatal(err)
	}
	want := "POST /repos/o/r/pulls/7/comments/99/replies,POST /repos/o/r/issues/7/labels,POST /repos/o/r/issues/7/assignees,POST /repos/o/r/issues/7/comments"
	if strings.Join(api.calls, ",") != want {
		t.Fatalf("calls = %v", api.calls)
	}
	if api.bodies[0]["body"] != "Fixed in abc123." {
		t.Fatalf("reply = %v", api.bodies[0])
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
		if err := Escalate(ctx, api, "o", "r", 7, "needs-human", "jkjamies", "why"); err == nil {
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
