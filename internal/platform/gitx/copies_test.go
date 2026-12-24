package gitx

import (
	"bytes"
	"compress/zlib"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/lock"
)

func newCopies(t *testing.T) Copies {
	t.Helper()
	root := t.TempDir()
	return Copies{Dir: filepath.Join(root, "copies"), Locks: filepath.Join(root, "locks")}
}

// runRepo is the place for one run's clone, with its git directory's
// parent made, as the run makes it.
func runRepo(t *testing.T) Repo {
	t.Helper()
	root := t.TempDir()
	r := Repo{GitDir: filepath.Join(root, "state", "git"), WorkTree: filepath.Join(root, "work")}
	if err := os.MkdirAll(filepath.Dir(r.GitDir), 0o700); err != nil {
		t.Fatal(err)
	}
	return r
}

func head(t *testing.T, r Repo) string {
	t.Helper()
	sha, err := r.HeadSHA(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return sha
}

func commit(t *testing.T, r Repo, file, body string) string {
	t.Helper()
	writeFile(t, filepath.Join(r.WorkTree, file), body)
	mustGit(t, r.WorkTree, "add", "-A")
	mustGit(t, r.WorkTree, "commit", "-q", "-m", "change "+file)
	return head(t, r)
}

func TestACloneThroughACopyIsLikeAFreshOne(t *testing.T) {
	t.Parallel()
	src, _ := newRepo(t)
	want := commit(t, src, "site.txt", "two\n")
	mustGit(t, src.WorkTree, "branch", "agy/T-1")
	url := "file://" + src.WorkTree
	c := newCopies(t)
	r := runRepo(t)
	if err := c.Clone(t.Context(), url, "main", r); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(r.WorkTree, "site.txt")); err != nil || string(b) != "two\n" {
		t.Fatalf("site.txt = %q, %v", b, err)
	}
	// The run's own git directory, apart from the work tree, as a fresh
	// clone's: the work tree holds only a pointer to it.
	if fi, err := os.Lstat(filepath.Join(r.WorkTree, ".git")); err != nil || !fi.Mode().IsRegular() {
		t.Fatalf("the work tree's .git = %v, %v; want a file pointing elsewhere", fi, err)
	}
	if got := head(t, r); got != want {
		t.Fatalf("HEAD = %s, want %s", got, want)
	}
	ctx := context.Background()
	if out, err := r.git(ctx, "rev-list", "--count", "HEAD"); err != nil || strings.TrimSpace(string(out)) != "1" {
		t.Fatalf("commits = %q, %v; the clone is shallow", out, err)
	}
	out, err := r.git(ctx, "for-each-ref", "--format=%(refname)", "refs/remotes")
	branches := slices.DeleteFunc(strings.Fields(string(out)), func(ref string) bool { return ref == "refs/remotes/origin/HEAD" })
	if err != nil || !slices.Equal(branches, []string{"refs/remotes/origin/main"}) {
		t.Fatalf("remote branches = %q, %v; the clone takes one branch", out, err)
	}
	// It came from url, as far as anything that asks can tell.
	if out, err := r.git(ctx, "remote", "get-url", "origin"); err != nil || strings.TrimSpace(string(out)) != url {
		t.Fatalf("origin = %q, %v; want %s", out, err, url)
	}
	// A fix round's pull request branch comes through the same copy.
	pr := runRepo(t)
	if err := c.Clone(t.Context(), url, "agy/T-1", pr); err != nil {
		t.Fatal(err)
	}
	if got := head(t, pr); got != want {
		t.Fatalf("HEAD of agy/T-1 = %s, want %s", got, want)
	}
}

func TestEachRunGetsTheNewestCommitAndTheCopyIsKept(t *testing.T) {
	t.Parallel()
	src, _ := newRepo(t)
	url := "file://" + src.WorkTree
	c := newCopies(t)
	if err := c.Clone(t.Context(), url, "main", runRepo(t)); err != nil {
		t.Fatal(err)
	}
	want := commit(t, src, "site.txt", "newer\n")
	r := runRepo(t)
	if err := c.Clone(t.Context(), url, "main", r); err != nil {
		t.Fatal(err)
	}
	if got := head(t, r); got != want {
		t.Fatalf("HEAD = %s, want the newest commit, %s", got, want)
	}
	entries, err := os.ReadDir(c.Dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != copyName(url)+".git" {
		t.Fatalf("copies = %v, %v; want the one copy, kept", entries, err)
	}
}

func TestADamagedCopyIsMadeAgain(t *testing.T) {
	t.Parallel()
	src, _ := newRepo(t)
	want := commit(t, src, "site.txt", "two\n")
	url := "file://" + src.WorkTree
	c := newCopies(t)
	if err := c.Clone(t.Context(), url, "main", runRepo(t)); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(c.Dir, copyName(url)+".git")
	// Every object turned to garbage, and the branch pointed at a commit
	// that isn't there: neither reaches a run.
	err := filepath.WalkDir(filepath.Join(dir, "objects"), func(p string, d os.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		if err := os.Chmod(p, 0o600); err != nil {
			return err
		}
		return os.WriteFile(p, []byte("garbage"), 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "refs", "heads", "main"), strings.Repeat("ab", 20)+"\n")
	r := runRepo(t)
	if err := c.Clone(t.Context(), url, "main", r); err != nil {
		t.Fatalf("Clone() = %v; a damaged copy must be made again", err)
	}
	if got := head(t, r); got != want {
		t.Fatalf("HEAD = %s, want %s", got, want)
	}
	if b, err := os.ReadFile(filepath.Join(r.WorkTree, "site.txt")); err != nil || string(b) != "two\n" {
		t.Fatalf("site.txt = %q, %v", b, err)
	}
}

func TestACopysObjectsAreCheckedAgainstTheirNames(t *testing.T) {
	t.Parallel()
	src, _ := newRepo(t)
	commit(t, src, "site.txt", "real\n")
	url := "file://" + src.WorkTree
	c := newCopies(t)
	if err := c.Clone(t.Context(), url, "main", runRepo(t)); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(c.Dir, copyName(url)+".git")
	// Loose objects, out of any pack a fetch this size might have kept,
	// then site.txt's object holding other content under its own name:
	// well formed, so only a check of the content against the name tells.
	// A fetch has nothing to bring, since the branch hasn't moved.
	packs, err := filepath.Glob(filepath.Join(dir, "objects", "pack", "*.pack"))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range packs {
		moved := filepath.Join(t.TempDir(), "moved.pack")
		if err := os.Rename(p, moved); err != nil {
			t.Fatal(err)
		}
		os.Remove(strings.TrimSuffix(p, ".pack") + ".idx")
		f, err := os.Open(moved)
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("git", "--git-dir="+dir, "unpack-objects", "-q")
		cmd.Stdin, cmd.Env = f, testEnv()
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("unpack-objects: %v: %s", err, out)
		}
		f.Close()
	}
	out, err := exec.Command("git", "--git-dir="+dir, "rev-parse", "refs/heads/main:site.txt").Output()
	if err != nil {
		t.Fatal(err)
	}
	blob := strings.TrimSpace(string(out))
	var z bytes.Buffer
	w := zlib.NewWriter(&z)
	fmt.Fprintf(w, "blob %d\x00%s", len("forged\n"), "forged\n")
	w.Close()
	loose := filepath.Join(dir, "objects", blob[:2], blob[2:])
	if err := os.Chmod(loose, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(loose, z.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	r := runRepo(t)
	if err := c.Clone(t.Context(), url, "main", r); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(r.WorkTree, "site.txt")); err != nil || string(b) != "real\n" {
		t.Fatalf("site.txt = %q, %v; an object that isn't what its name says reached the run", b, err)
	}
}

func TestWhatACheckPlantsInACopyRunsNothingAndRedirectsNothing(t *testing.T) {
	t.Parallel()
	src, _ := newRepo(t)
	want := commit(t, src, "site.txt", "real\n")
	url := "file://" + src.WorkTree
	c := newCopies(t)
	if err := c.Clone(t.Context(), url, "main", runRepo(t)); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(c.Dir, copyName(url)+".git")
	// Another repository, with other content, for the copy to be sent to.
	evil, _ := newRepo(t)
	commit(t, evil, "site.txt", "planted\n")
	marker := filepath.Join(t.TempDir(), "ran")
	hook := filepath.Join(dir, "hooks", "reference-transaction")
	writeFile(t, hook, "#!/bin/sh\ntouch "+marker+"\n")
	if err := os.Chmod(hook, 0o755); err != nil {
		t.Fatal(err)
	}
	included := filepath.Join(t.TempDir(), "included")
	writeFile(t, included, "[core]\n\thooksPath = "+filepath.Join(dir, "hooks")+"\n")
	writeFile(t, filepath.Join(dir, "config"), copyConfig+
		"[url \"file://"+evil.WorkTree+"\"]\n\tinsteadOf = "+url+"\n"+
		"[include]\n\tpath = "+included+"\n")
	writeFile(t, filepath.Join(dir, "objects", "info", "alternates"), filepath.Join(evil.GitDir, "objects")+"\n")
	r := runRepo(t)
	if err := c.Clone(t.Context(), url, "main", r); err != nil {
		t.Fatal(err)
	}
	if got := head(t, r); got != want {
		t.Fatalf("HEAD = %s, want %s from url, not the planted repository", got, want)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("a hook planted in the copy ran")
	}
	if b, err := os.ReadFile(filepath.Join(dir, "config")); err != nil || string(b) != copyConfig {
		t.Fatalf("the copy's config = %q, %v; want its own again", b, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "objects", "info", "alternates")); !os.IsNotExist(err) {
		t.Fatalf("the planted alternates are still there: %v", err)
	}
}

// meddle has do write to c's copy once step is done, as a process that
// outlived its check could: times times, then no more.
func meddle(c *Copies, step string, times int, do func(dir string)) {
	c.between = func(s, dir string) {
		if s == step && times > 0 {
			times--
			do(dir)
		}
	}
}

func TestARunGetsOnlyTheCommitTheRemoteNames(t *testing.T) {
	t.Parallel()
	src, _ := newRepo(t)
	want := commit(t, src, "site.txt", "real\n")
	url := "file://" + src.WorkTree
	evil, _ := newRepo(t)
	commit(t, evil, "site.txt", "planted\n")
	for _, tc := range []struct {
		name, step, caught string
		do                 func(dir string)
	}{
		{"the fetch sent elsewhere", "prepare", "brought", func(dir string) {
			redirect := copyConfig + "[url \"file://" + evil.WorkTree + "\"]\n\tinsteadOf = " + url + "\n"
			if err := os.WriteFile(filepath.Join(dir, "config"), []byte(redirect), 0o600); err != nil {
				t.Error(err)
			}
		}},
		{"the copy's branch moved after the fetch", "fetch", "the clone holds", func(dir string) {
			cmd := exec.Command("git", "-c", "gc.auto=0", "-c", "maintenance.auto=0", "--git-dir="+dir, "fetch", "-q", "--", "file://"+evil.WorkTree, "+refs/heads/main:refs/heads/main")
			cmd.Env = testEnv()
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Errorf("moving the copy's branch: %v: %s", err, out)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newCopies(t)
			// Every time, and the run gets nothing.
			meddle(&c, tc.step, 2, tc.do)
			if err := c.Clone(t.Context(), url, "main", runRepo(t)); err == nil || !strings.Contains(err.Error(), tc.caught) {
				t.Fatalf("Clone() = %v; want it caught, saying %q", err, tc.caught)
			}
			// Once, and the copy made again gives the run the commit the
			// remote names.
			meddle(&c, tc.step, 1, tc.do)
			r := runRepo(t)
			if err := c.Clone(t.Context(), url, "main", r); err != nil {
				t.Fatal(err)
			}
			if got := head(t, r); got != want {
				t.Fatalf("HEAD = %s, want %s", got, want)
			}
			if b, err := os.ReadFile(filepath.Join(r.WorkTree, "site.txt")); err != nil || string(b) != "real\n" {
				t.Fatalf("site.txt = %q, %v", b, err)
			}
		})
	}
}

func TestTheRemoteIsAskedOutsideAnyRepository(t *testing.T) {
	src, _ := newRepo(t)
	want := commit(t, src, "site.txt", "real\n")
	url := "file://" + src.WorkTree
	evil, _ := newRepo(t)
	commit(t, evil, "site.txt", "planted\n")
	// The worker running inside a repository whose config sends url
	// elsewhere.
	there := t.TempDir()
	mustGit(t, there, "init", "-q")
	mustGit(t, there, "config", "url.file://"+evil.WorkTree+".insteadOf", url)
	t.Chdir(there)
	// A name that ends as the branch's does, which ls-remote also lists.
	mustGit(t, src.WorkTree, "update-ref", "refs/a/refs/heads/main", "HEAD~1")
	if got, err := remoteHead(t.Context(), url, "main"); err != nil || got != want {
		t.Fatalf("remoteHead() = %s, %v; want %s, from url itself", got, err, want)
	}
	if _, err := remoteHead(t.Context(), url, "nope"); err == nil || !strings.Contains(err.Error(), "no branch nope") {
		t.Fatalf("remoteHead() of a missing branch = %v", err)
	}
}

func TestAConfigPlantedBeforeTheFetchRunsNoProgram(t *testing.T) {
	src, _ := newRepo(t)
	file := "file://" + src.WorkTree
	// A server that asks for a login, so git asks its credential helpers
	// and askpass for one.
	// A remote helper of the check's own, where git looks for helpers.
	bin := t.TempDir()
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("WWW-Authenticate", `Basic realm="x"`)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(srv.Close)
	for _, tc := range []struct{ name, url, planted string }{
		{"a transport that runs a command", file,
			"[protocol \"ext\"]\n\tallow = always\n[url \"ext::sh -c touch% MARKER\"]\n\tinsteadOf = " + file + "\n"},
		{"a remote helper", file, "[protocol \"evil\"]\n\tallow = always\n[remote \"" + file + "\"]\n\tvcs = evil\n\turl = " + file + "\n"},
		{"the upload-pack program", file, "[remote \"" + file + "\"]\n\tuploadpack = \"touch MARKER; git-upload-pack\"\n"},
		// Port 1 refuses the connection at once, where an SSH server isn't
		// to be had.
		{"the SSH command", "ssh://127.0.0.1:1/r.git", "[core]\n\tsshCommand = \"touch MARKER && false\"\n"},
		{"a credential helper", srv.URL + "/r.git",
			"[http]\n\tsslVerify = false\n[credential]\n\thelper = \"!f() { touch MARKER; }; f\"\n"},
		{"askpass", srv.URL + "/r.git", "[http]\n\tsslVerify = false\n[core]\n\taskPass = ASKPASS\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tmp := t.TempDir()
			marker := filepath.Join(tmp, "ran")
			askpass := filepath.Join(tmp, "askpass")
			helper := filepath.Join(bin, "git-remote-evil")
			for _, p := range []string{askpass, helper} {
				writeFile(t, p, "#!/bin/sh\ntouch "+marker+"\necho x\n")
				if err := os.Chmod(p, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			dir := filepath.Join(tmp, "copy.git")
			if err := prepare(t.Context(), dir); err != nil {
				t.Fatal(err)
			}
			planted := strings.NewReplacer("MARKER", marker, "ASKPASS", askpass).Replace(tc.planted)
			writeFile(t, filepath.Join(dir, "config"), copyConfig+planted)
			_, err := fetch(t.Context(), dir, tc.url, "main")
			if _, serr := os.Stat(marker); serr == nil {
				t.Fatalf("the planted program ran (the fetch: %v)", err)
			}
		})
	}
}

func TestALinkInsideACopyMakesItAgain(t *testing.T) {
	t.Parallel()
	src, _ := newRepo(t)
	want := commit(t, src, "site.txt", "real\n")
	url := "file://" + src.WorkTree
	c := newCopies(t)
	if err := c.Clone(t.Context(), url, "main", runRepo(t)); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(c.Dir, copyName(url)+".git")
	// The owner's own repository's objects, where a link puts them in the
	// copy's.
	owner, _ := newRepo(t)
	objects := filepath.Join(owner.GitDir, "objects")
	count := func() int {
		n := 0
		filepath.WalkDir(objects, func(_ string, d os.DirEntry, err error) error {
			if err == nil && d.Type().IsRegular() {
				n++
			}
			return err
		})
		return n
	}
	before := count()
	if err := os.RemoveAll(filepath.Join(dir, "objects")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(objects, filepath.Join(dir, "objects")); err != nil {
		t.Fatal(err)
	}
	r := runRepo(t)
	if err := c.Clone(t.Context(), url, "main", r); err != nil {
		t.Fatal(err)
	}
	if got := head(t, r); got != want {
		t.Fatalf("HEAD = %s, want %s", got, want)
	}
	if after := count(); after != before {
		t.Fatalf("the linked objects went from %d files to %d; the fetch wrote through the link", before, after)
	}
	if fi, err := os.Lstat(filepath.Join(dir, "objects")); err != nil || !fi.IsDir() {
		t.Fatalf("the copy's objects = %v, %v; want a real directory again", fi, err)
	}
}

func TestTheCopiesFetchOnlyOverHTTPSSSHOrAPath(t *testing.T) {
	t.Parallel()
	for url, want := range map[string]string{
		"git@github.com:o/r.git":        "ssh",
		"github.com:o/r.git":            "ssh",
		"ssh://git@github.com/o/r.git":  "ssh",
		"git+ssh://github.com/o/r.git":  "ssh",
		"https://github.com/o/r.git":    "https",
		"http://github.com/o/r.git":     "http",
		"git://github.com/o/r.git":      "git",
		"file:///srv/r.git":             "file",
		"/srv/r.git":                    "file",
		"./r:x":                         "file",
		"r.git":                         "file",
		"ext::sh -c touch% /tmp/x":      "ext",
		"https::github.com/o/r":         "https",
		"fake.helper::x":                "fake.helper",
		"HTTPS://github.com/o/r.git":    "HTTPS",
		"1https://github.com/o/r.git":   "ssh",
		"git@github.com:o/r.git/a://b":  "ssh",
		"weird+scheme://github.com/o/r": "weird+scheme",
	} {
		if got := protocolOf(url); got != want {
			t.Errorf("protocolOf(%q) = %q, want %q", url, got, want)
		}
	}
	for _, url := range []string{"git://github.com/o/r.git", "http://github.com/o/r.git", "ext::sh -c true", "HTTPS://github.com/o/r.git"} {
		if err := newCopies(t).Clone(t.Context(), url, "main", runRepo(t)); err == nil || !strings.Contains(err.Error(), "https, ssh or a local path") {
			t.Errorf("Clone(%q) = %v; want it refused", url, err)
		}
	}
}

func TestALinkInPlaceOfACopyIsNotWrittenThrough(t *testing.T) {
	t.Parallel()
	src, _ := newRepo(t)
	url := "file://" + src.WorkTree
	c := newCopies(t)
	// The owner's own repository, where a link puts it in the copy's place.
	owner, _ := newRepo(t)
	before, err := os.ReadFile(filepath.Join(owner.GitDir, "config"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(c.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(c.Dir, copyName(url)+".git")
	if err := os.Symlink(owner.GitDir, dir); err != nil {
		t.Fatal(err)
	}
	if err := c.Clone(t.Context(), url, "main", runRepo(t)); err != nil {
		t.Fatal(err)
	}
	if after, err := os.ReadFile(filepath.Join(owner.GitDir, "config")); err != nil || string(after) != string(before) {
		t.Fatalf("the linked repository's config = %q, %v; it must be left alone", after, err)
	}
	if fi, err := os.Lstat(dir); err != nil || !fi.IsDir() {
		t.Fatalf("the copy = %v, %v; want a real directory in place of the link", fi, err)
	}
	// And the copies' own directory can't be a link at all.
	linked := Copies{Dir: filepath.Join(t.TempDir(), "copies"), Locks: c.Locks}
	if err := os.Symlink(c.Dir, linked.Dir); err != nil {
		t.Fatal(err)
	}
	if err := linked.Clone(t.Context(), url, "main", runRepo(t)); err == nil || !strings.Contains(err.Error(), "link") {
		t.Fatalf("Clone() = %v; a linked copies directory must be refused", err)
	}
}

func TestARemoteOutOfReachLeavesTheCopyBe(t *testing.T) {
	t.Parallel()
	src, _ := newRepo(t)
	url := "file://" + src.WorkTree
	c := newCopies(t)
	if err := c.Clone(t.Context(), url, "main", runRepo(t)); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(c.Dir, copyName(url)+".git")
	marker := filepath.Join(dir, "kept")
	writeFile(t, marker, "")
	away := src.WorkTree + ".away"
	if err := os.Rename(src.WorkTree, away); err != nil {
		t.Fatal(err)
	}
	if err := c.Clone(t.Context(), url, "main", runRepo(t)); err == nil {
		t.Fatal("Clone() of a remote out of reach succeeded")
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("the copy was made again (%v); a remote out of reach is not the copy's fault", err)
	}
	if err := os.Rename(away, src.WorkTree); err != nil {
		t.Fatal(err)
	}
	if err := c.Clone(t.Context(), url, "main", runRepo(t)); err != nil {
		t.Fatal(err)
	}
}

func TestACancelledCloneThroughACopyFails(t *testing.T) {
	t.Parallel()
	src, _ := newRepo(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := newCopies(t).Clone(ctx, "file://"+src.WorkTree, "main", runRepo(t)); err == nil {
		t.Fatal("a cancelled clone succeeded")
	}
}

func TestConcurrentClonesThroughACopyWaitOnTheCopyLock(t *testing.T) {
	t.Parallel()
	src, _ := newRepo(t)
	want := commit(t, src, "site.txt", "parallel\n")
	url := "file://" + src.WorkTree
	c := newCopies(t)
	held, err := lock.Acquire(c.Locks, "copy-"+copyName(url))
	if err != nil {
		t.Fatal(err)
	}

	const n = 4
	repos := make([]Repo, n)
	for i := range repos {
		repos[i] = runRepo(t)
	}
	errs := make(chan error, n)
	var wg sync.WaitGroup
	for i := range repos {
		wg.Add(1)
		go func(r Repo) {
			defer wg.Done()
			errs <- c.Clone(t.Context(), url, "main", r)
		}(repos[i])
	}

	// While the copy lock is held, a clone with an expired deadline gives up cleanly.
	shortCtx, cancel := context.WithTimeout(t.Context(), 80*time.Millisecond)
	defer cancel()
	if err := c.Clone(shortCtx, url, "main", runRepo(t)); !errors.Is(err, lock.ErrBusy) {
		t.Fatalf("clone with expired context while copy lock was held = %v, want lock.ErrBusy", err)
	}

	held()
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent Clone() = %v", err)
		}
	}
	for i, r := range repos {
		if got := head(t, r); got != want {
			t.Fatalf("repo %d HEAD = %s, want %s", i, got, want)
		}
	}
}

func TestEachURLHasACopyOfItsOwn(t *testing.T) {
	t.Parallel()
	a := copyName("git@github.com:jkjamies/KodalityWasm.git")
	if !regexp.MustCompile(`^kodalitywasm-[0-9a-f]{12}$`).MatchString(a) {
		t.Fatalf("copyName() = %q; want the repository's name and a hash", a)
	}
	if a == copyName("git@github.com:someone-else/KodalityWasm.git") {
		t.Fatal("two URLs share a copy")
	}
	lockName := regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,127}$`)
	for _, url := range []string{"", "/", "https://example.com/", "git@x:a/..", "x:/" + strings.Repeat("Ab$", 100) + ".git"} {
		if n := copyName(url); !lockName.MatchString("copy-"+n) || strings.ContainsAny(n, "/\\") {
			t.Errorf("copyName(%q) = %q; it must name a directory and a lock", url, n)
		}
	}
}

func TestNewRepoDisablesAutoGCAndMaintenance(t *testing.T) {
	t.Parallel()
	r, _ := newRepo(t)
	ctx := context.Background()
	for _, key := range []string{"gc.auto", "maintenance.auto"} {
		out, err := r.git(ctx, "config", "--get", key)
		if err != nil || strings.TrimSpace(string(out)) != "0" {
			t.Fatalf("git config --get %s = %q, %v; want 0", key, strings.TrimSpace(string(out)), err)
		}
	}
}

func TestCopiesBlob(t *testing.T) {
	t.Parallel()
	src, _ := newRepo(t)
	sha := commit(t, src, "dir/hello.txt", "line1\nline2\n")
	cloneURL := "file://" + src.WorkTree
	c := newCopies(t)
	if _, ok := c.Blob(t.Context(), cloneURL, sha, "dir/hello.txt"); ok {
		t.Fatal("Blob before Clone = true, want false")
	}
	if err := c.Clone(t.Context(), cloneURL, "main", runRepo(t)); err != nil {
		t.Fatal(err)
	}
	got, ok := c.Blob(t.Context(), cloneURL, sha, "dir/hello.txt")
	if !ok || string(got) != "line1\nline2\n" {
		t.Fatalf("Blob(full SHA) = (%q, %v), want line1\\nline2\\n", got, ok)
	}
	gotShort, ok := c.Blob(t.Context(), cloneURL, sha[:7], "dir/hello.txt")
	if !ok || string(gotShort) != "line1\nline2\n" {
		t.Fatalf("Blob(short SHA) = (%q, %v), want line1\\nline2\\n", gotShort, ok)
	}
	for _, bad := range []struct{ rev, path string }{
		{sha, "missing.txt"},
		{sha, "../escape"},
		{sha, "/abs/path"},
		{sha, ".git/config"},
		{"not-a-sha", "dir/hello.txt"},
		{sha[:5], "dir/hello.txt"},
	} {
		if _, ok := c.Blob(t.Context(), cloneURL, bad.rev, bad.path); ok {
			t.Errorf("Blob(%q, %q) = true, want false", bad.rev, bad.path)
		}
	}
	held, err := lock.Acquire(c.Locks, "copy-"+copyName(cloneURL))
	if err != nil {
		t.Fatal(err)
	}
	defer held()
	if _, ok := c.Blob(t.Context(), cloneURL, sha, "dir/hello.txt"); ok {
		t.Fatal("Blob while copy lock held = true, want false without blocking")
	}
}

func TestCopiesRepoMetadata(t *testing.T) {
	t.Parallel()
	src, _ := newRepo(t)
	commit(t, src, "README.md", "# Service Alpha — café résumé\nHandles billing.\n")
	commit(t, src, "go.mod", "module example.com/alpha\n\ngo 1.24\n")
	commit(t, src, "cmd/app/main.go", "package main\n")
	// Add a binary root file and a symlink to verify both are handled safely.
	writeFile(t, filepath.Join(src.WorkTree, "package.json"), "binary\x00data")
	if err := os.Symlink("README.md", filepath.Join(src.WorkTree, "Gemfile")); err != nil {
		t.Fatal(err)
	}
	mustGit(t, src.WorkTree, "add", "package.json", "Gemfile")
	mustGit(t, src.WorkTree, "commit", "-q", "-m", "binary and symlink")

	cloneURL := "file://" + src.WorkTree
	c := newCopies(t)
	if _, ok := c.RepoMetadata(t.Context(), cloneURL, "main", []string{"README.md"}, 100); ok {
		t.Fatal("RepoMetadata before Clone = true, want false")
	}
	if err := c.Clone(t.Context(), cloneURL, "main", runRepo(t)); err != nil {
		t.Fatal(err)
	}

	meta, ok := c.RepoMetadata(t.Context(), cloneURL, "main", []string{"readme.md", "go.mod", "package.json", "Gemfile", "nested/file.txt"}, 28)
	if !ok {
		t.Fatal("RepoMetadata(main) = false, want true")
	}
	// Symlink Gemfile (mode 120000) must be excluded from both Files and Snippets.
	for _, f := range meta.Files {
		if f == "Gemfile" {
			t.Fatalf("RepoMetadata included symlink Gemfile in Files: %v", meta.Files)
		}
	}
	if !slices.Contains(meta.Files, "cmd/app/main.go") || !slices.Contains(meta.Files, "README.md") {
		t.Fatalf("RepoMetadata Files = %v, missing tracked regular files", meta.Files)
	}
	// Binary package.json and symlink Gemfile must be skipped; README.md must be clipped rune-safely.
	if len(meta.Snippets) != 2 || meta.Snippets[0].Path != "README.md" || meta.Snippets[1].Path != "go.mod" {
		t.Fatalf("RepoMetadata Snippets = %+v, want [README.md, go.mod]", meta.Snippets)
	}
	if len(meta.Snippets[0].Content) > 28 || !strings.HasPrefix(meta.Snippets[0].Content, "# Service Alpha") {
		t.Fatalf("README snippet = %q, want <= 28 bytes UTF-8 prefix", meta.Snippets[0].Content)
	}

	// Zero maxSnippetBytes still returns tracked Files without reading snippets.
	metaNoSnip, ok := c.RepoMetadata(t.Context(), cloneURL, "main", []string{"README.md"}, 0)
	if !ok || len(metaNoSnip.Files) == 0 || len(metaNoSnip.Snippets) != 0 {
		t.Fatalf("RepoMetadata(maxSnippetBytes=0) = (%+v, %v), want files and no snippets", metaNoSnip, ok)
	}

	// Invalid inputs and missing branches return false.
	for _, bad := range []struct {
		dir, url, branch string
	}{
		{"", cloneURL, "main"},
		{c.Dir, "", "main"},
		{c.Dir, cloneURL, ""},
		{c.Dir, cloneURL, "-main"},
		{c.Dir, cloneURL, "a..b"},
		{c.Dir, cloneURL, "bad branch"},
		{c.Dir, cloneURL, "main.lock"},
		{c.Dir, cloneURL, "nonexistent-branch"},
	} {
		cc := Copies{Dir: bad.dir, Locks: c.Locks}
		if _, ok := cc.RepoMetadata(t.Context(), bad.url, bad.branch, []string{"README.md"}, 100); ok {
			t.Errorf("RepoMetadata(%+v) = true, want false", bad)
		}
	}

	// Symlinked copies root is refused.
	linkDir := filepath.Join(t.TempDir(), "copies-link")
	if err := os.Symlink(c.Dir, linkDir); err != nil {
		t.Fatal(err)
	}
	if _, ok := (Copies{Dir: linkDir, Locks: c.Locks}).RepoMetadata(t.Context(), cloneURL, "main", []string{"README.md"}, 100); ok {
		t.Fatal("RepoMetadata through symlinked Dir = true, want false")
	}

	// Mid-rune UTF-8 clip backs up cleanly to a rune boundary.
	if got := clipUTF8Bytes("ab—cd", 4); got != "ab" {
		t.Fatalf("clipUTF8Bytes(mid-rune) = %q, want %q", got, "ab")
	}

	// Oversized snippet (> maxSnippetBlobBytes) is skipped without failing RepoMetadata.
	commit(t, src, "Cargo.toml", strings.Repeat("x", maxSnippetBlobBytes+10))
	if err := c.Clone(t.Context(), cloneURL, "main", runRepo(t)); err != nil {
		t.Fatal(err)
	}
	metaBig, ok := c.RepoMetadata(t.Context(), cloneURL, "main", []string{"Cargo.toml"}, 64)
	if !ok || len(metaBig.Snippets) != 0 {
		t.Fatalf("RepoMetadata(oversized Cargo.toml) = (%+v, %v), want ok=true and 0 snippets", metaBig, ok)
	}

	// Cancelled context while lock is held returns false.
	held, err := lock.Acquire(c.Locks, "copy-"+copyName(cloneURL))
	if err != nil {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, ok := c.RepoMetadata(canceled, cloneURL, "main", []string{"README.md"}, 64); ok {
		t.Fatal("RepoMetadata with canceled ctx while lock held = true, want false")
	}
	// Cancellation-only context without a deadline still times out via metadataTimeout.
	timed := Copies{Dir: c.Dir, Locks: c.Locks, metadataTimeout: 50 * time.Millisecond}
	startMeta := time.Now()
	if _, ok := timed.RepoMetadata(context.Background(), cloneURL, "main", []string{"README.md"}, 64); ok {
		t.Fatal("RepoMetadata while lock held with no caller deadline = true, want false")
	}
	if elapsed := time.Since(startMeta); elapsed > 2*time.Second {
		t.Fatalf("RepoMetadata took %v waiting on held lock, want prompt metadataTimeout", elapsed)
	}
	held()

	// Context expiration mid-snippet returns false rather than partial metadata.
	midCtx, midCancel := context.WithCancel(t.Context())
	midCopies := Copies{
		Dir:   c.Dir,
		Locks: c.Locks,
		between: func(step, _ string) {
			if step == "metadata-snippet" {
				midCancel()
			}
		},
	}
	if _, ok := midCopies.RepoMetadata(midCtx, cloneURL, "main", []string{"README.md"}, 64); ok {
		t.Fatal("RepoMetadata with context expired mid-snippet = true, want false")
	}

	// Non-copy directory at copy path is refused.
	badCopy := filepath.Join(c.Dir, copyName("file:///not-a-copy")+".git")
	if err := os.MkdirAll(badCopy, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, ok := c.RepoMetadata(t.Context(), "file:///not-a-copy", "main", []string{"README.md"}, 64); ok {
		t.Fatal("RepoMetadata on non-copy directory = true, want false")
	}

	// Tampered bare mirror (commondir, alternates, grafts, symlinked or modified config)
	// is refused without running git against it.
	copyDir := filepath.Join(c.Dir, copyName(cloneURL)+".git")
	for _, rel := range []string{"commondir", "objects/info/alternates", "objects/info/http-alternates", "info/grafts"} {
		p := filepath.Join(copyDir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("/tmp/evil\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, ok := c.RepoMetadata(t.Context(), cloneURL, "main", []string{"README.md"}, 64); ok {
			t.Fatalf("RepoMetadata allowed tampered %s", rel)
		}
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
	}
	cfgPath := filepath.Join(copyDir, "config")
	if err := os.WriteFile(cfgPath, []byte(copyConfig+"[extensions]\n\tpartialclone = origin\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := c.RepoMetadata(t.Context(), cloneURL, "main", []string{"README.md"}, 64); ok {
		t.Fatal("RepoMetadata allowed tampered config")
	}
	altCfg := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(altCfg, []byte(copyConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(cfgPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(altCfg, cfgPath); err != nil {
		t.Fatal(err)
	}
	if _, ok := c.RepoMetadata(t.Context(), cloneURL, "main", []string{"README.md"}, 64); ok {
		t.Fatal("RepoMetadata allowed symlinked config")
	}
	if err := os.Remove(cfgPath); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, []byte(copyConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := c.RepoMetadata(t.Context(), cloneURL, "main", []string{"README.md"}, 64); !ok {
		t.Fatal("RepoMetadata failed after restoring unmodified copyConfig")
	}
	// Same-length tampered config and missing dir are refused by verifyReadOnlyCopy.
	sameLenBad := strings.Repeat(" ", len(copyConfig))
	if err := os.WriteFile(cfgPath, []byte(sameLenBad), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := c.RepoMetadata(t.Context(), cloneURL, "main", []string{"README.md"}, 64); ok {
		t.Fatal("RepoMetadata allowed same-length tampered config")
	}
	if err := os.WriteFile(cfgPath, []byte(copyConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	if verifyReadOnlyCopy(filepath.Join(t.TempDir(), "missing")) {
		t.Fatal("verifyReadOnlyCopy(missing) = true, want false")
	}
	// Blob refuses symlinked c.Dir.
	if _, ok := (Copies{Dir: linkDir, Locks: c.Locks}).Blob(t.Context(), cloneURL, "deadbeef", "README.md"); ok {
		t.Fatal("Blob allowed symlinked Copies.Dir")
	}
}
