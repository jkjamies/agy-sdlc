package gitx

import (
	"bytes"
	"compress/zlib"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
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

func TestALinkInPlaceOfACopyIsNotWrittenThrough(t *testing.T) {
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

func TestACancelledCloneThroughACopyFails(t *testing.T) {
	src, _ := newRepo(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := newCopies(t).Clone(ctx, "file://"+src.WorkTree, "main", runRepo(t)); err == nil {
		t.Fatal("a cancelled clone succeeded")
	}
}

func TestEachURLHasACopyOfItsOwn(t *testing.T) {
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
