package layout

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLayoutKeepsGitAndOutputsOutOfTheWorkTree(t *testing.T) {
	p := Layout{Work: "/w", State: "/s"}.For("KW-1")
	if p.Checkout != "/w/kw-1" || !strings.HasPrefix(p.GitDir, "/s/") || !strings.HasPrefix(p.Out, "/s/") {
		t.Fatalf("paths = %+v", p)
	}
}

func TestNewFailsClosed(t *testing.T) {
	root := t.TempDir()
	if _, err := New("", filepath.Join(root, "s")); err == nil {
		t.Fatal("empty work root must be refused")
	}
	if _, err := New(filepath.Join(root, "w0"), ""); err == nil {
		t.Fatal("empty state root must be refused")
	}
	blocker := filepath.Join(root, "file")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := New(filepath.Join(blocker, "child"), filepath.Join(root, "s")); err == nil {
		t.Fatal("uncreatable work root must fail closed")
	}
	if _, err := New(filepath.Join(root, "w"), filepath.Join(root, "w", "state")); err == nil {
		t.Fatal("a state root inside the work root must be refused")
	}
	if _, err := New(filepath.Join(root, "w2", "inner"), filepath.Join(root, "w2")); err == nil {
		t.Fatal("a work root inside the state root must be refused")
	}
	// A symlink that leads back into the work root is caught too.
	if err := os.Symlink(filepath.Join(root, "w"), filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	if _, err := New(filepath.Join(root, "w"), filepath.Join(root, "link", "state")); err == nil {
		t.Fatal("a state root reached through a symlink into the work root must be refused")
	}
	// The root holds every directory.
	if _, err := New("/", filepath.Join(root, "state")); err == nil {
		t.Fatal("a work root at / must be refused")
	}
	// Resolve symlinks before cleaning ".." so symlink/../child uses the symlink target's parent.
	nested := filepath.Join(root, "target", "nested")
	if err := os.MkdirAll(nested, 0o700); err != nil {
		t.Fatal(err)
	}
	via := filepath.Join(root, "via")
	if err := os.Symlink(nested, via); err != nil {
		t.Fatal(err)
	}
	resolvedWork, err := New(via+"/../child", filepath.Join(root, "other"))
	wantWork, wantErr := filepath.EvalSymlinks(filepath.Join(root, "target", "child"))
	if err != nil || wantErr != nil || resolvedWork.Work != wantWork {
		t.Fatalf("New(symlink/../child) = %+v (%v), want Work=%q (%v)", resolvedWork, err, wantWork, wantErr)
	}
	if _, err := New(filepath.Join(root, "target"), via+"/../state"); err == nil {
		t.Fatal("a state root reaching into the work root via symlink/.. must be refused")
	}
	l, err := New(filepath.Join(root, "a"), filepath.Join(root, "b"))
	if err != nil || !filepath.IsAbs(l.Work) || !filepath.IsAbs(l.State) {
		t.Fatalf("New() = %+v, %v", l, err)
	}
}

func TestWithinGoesByWhatPathsName(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "w")
	for _, d := range []string{filepath.Join(dir, "q"), filepath.Join(root, "ab"), filepath.Join(root, "elsewhere"), filepath.Join(root, "a")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	link := func(target, name string) string {
		t.Helper()
		p := filepath.Join(root, name)
		if err := os.Symlink(target, p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	into := link(filepath.Join(dir, "q"), "into") // outside, leading in
	out := filepath.Join(dir, "out")              // inside, leading out
	if err := os.Symlink(filepath.Join(root, "elsewhere"), out); err != nil {
		t.Fatal(err)
	}
	back := filepath.Join(root, "a", "back") // a link whose ".." the system resolves past it
	if err := os.Symlink(filepath.Join(dir, "q"), back); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]bool{
		dir:                                    true,
		filepath.Join(dir, "q"):                true,
		filepath.Join(dir, "missing", "file"):  true, // judged by the part that exists
		into:                                   true,
		filepath.Join(into, "missing"):         true,
		filepath.Join(out, "x"):                true, // agy could point the link anywhere
		back + "/../q":                         true, // the system reads w/q/../q, which Join would clean away
		back + "/../missing":                   true, // trimming a missing suffix must keep back/.. intact
		back + "/../missing/sub":               true,
		filepath.Join(root, "ab"):              false,
		filepath.Join(root, "elsewhere"):       false,
		filepath.Join(root, "missing", "file"): false,
		root:                                   false,
	} {
		if got, err := Within(path, dir); err != nil || got != want {
			t.Errorf("Within(%s, %s) = %v, %v; want %v", path, dir, got, err, want)
		}
	}
	if got, err := Within("relative-path", dir); err != nil || got {
		t.Errorf("Within(relative-path, %s) = %v, %v; want false, nil", dir, got, err)
	}
	blocker := filepath.Join(root, "regular")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Within(filepath.Join(blocker, "child"), dir); err == nil {
		t.Error("Within() through a regular file must fail")
	}
	if got, err := Within(filepath.Join(root, "ab"), "/"); err != nil || !got {
		t.Errorf("Within(_, /) = %v, %v; the root holds everything", got, err)
	}
	if got, err := Overlap(dir, filepath.Join(dir, "q")); err != nil || !got {
		t.Errorf("Overlap(w, w/q) = %v, %v; one holds the other", got, err)
	}
	if got, err := Overlap(filepath.Join(dir, "q"), dir); err != nil || !got {
		t.Errorf("Overlap(w/q, w) = %v, %v; one holds the other", got, err)
	}
	if got, err := Overlap(filepath.Join(root, "ab"), dir); err != nil || got {
		t.Errorf("Overlap(ab, w) = %v, %v; they are apart", got, err)
	}
	missing := filepath.Join(root, "no-such-dir")
	if _, err := Within(root, missing); err == nil {
		t.Error("Within() of a directory that doesn't exist must fail, not answer")
	}
	if _, err := Overlap(root, missing); err == nil {
		t.Error("Overlap() with a missing directory must fail")
	}
}
