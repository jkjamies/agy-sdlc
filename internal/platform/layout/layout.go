// Package layout defines the separate work and state directory roots for tasks
// and enforces path-identity separation between untrusted checkouts and trusted state.
package layout

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Private permissions and umask check for framework-owned directories and files.
const (
	DirMode         fs.FileMode = 0o700
	FileMode        fs.FileMode = 0o600
	PrivatePermMask fs.FileMode = 0o077
)

// Shared directory and file names under the framework's home and state roots.
const (
	HomeDirName     = ".agy-sdlc"
	LocksDir        = "locks"
	TableDir        = "table"
	LogsDir         = "logs"
	PlansDir        = "plans"
	ResultFile      = "result.json"
	TempFilePattern = ".tmp-*"
)

// Layout says where a task's files go. Work holds only checkouts, which agy is
// allowed to write. State holds each checkout's git directory and the task's
// outputs, which agy must not be able to write.
type Layout struct {
	Work  string
	State string
	// KeepCheckout leaves a task's checkout and git directory in place after
	// its run, for debugging. By default they go once the result is written.
	KeepCheckout bool
}

// New makes both roots, resolves them to absolute real paths, and refuses any
// arrangement where one is inside the other: agy may write the work root, so
// the state root must be out of its reach. Any error fails closed.
func New(work, state string) (Layout, error) {
	var abs [2]string
	for i, p := range []string{work, state} {
		if p == "" {
			return Layout{}, errors.New("work and state roots are required")
		}
		if err := os.MkdirAll(p, DirMode); err != nil {
			return Layout{}, err
		}
		resolved, err := filepath.EvalSymlinks(p)
		if err != nil {
			return Layout{}, err
		}
		if abs[i], err = filepath.Abs(resolved); err != nil {
			return Layout{}, err
		}
	}
	switch overlap, err := Overlap(abs[1], abs[0]); {
	case err != nil:
		return Layout{}, err
	case overlap:
		return Layout{}, fmt.Errorf("state root %s and work root %s must be separate: agy can write the work root", abs[1], abs[0])
	}
	return Layout{Work: abs[0], State: abs[1]}, nil
}

// Overlap reports whether directories a and b, which must both exist, are
// one directory or one holds the other (Within).
func Overlap(a, b string) (bool, error) {
	in, err := Within(a, b)
	if err != nil || in {
		return in, err
	}
	return Within(b, a)
}

// Within reports whether path is dir or inside it. It goes by what the
// paths name, not how they are spelled: path's ancestors, both as written
// and with links resolved, are matched against dir by identity. So no link,
// mount, firmlink or difference of case on a case-insensitive disk hides
// one inside the other, and the root holds everything. path needn't exist,
// and is judged by its nearest ancestor that does; dir must exist.
func Within(path, dir string) (bool, error) {
	d, err := os.Stat(dir)
	if err != nil {
		return false, err
	}
	// Not filepath.Abs, which cleans away a ".." before the links ahead of
	// it are resolved, where the system resolves them first.
	p := path
	if !filepath.IsAbs(p) {
		wd, err := os.Getwd()
		if err != nil {
			return false, err
		}
		p = wd + string(filepath.Separator) + p
	}
	// A part of path that doesn't exist can't be a link, and holds nothing.
	// Trim trailing segments without filepath.Dir/Clean so a missing suffix
	// after "link/.." still resolves the link ahead of ".." first.
	for {
		if _, err := os.Stat(p); err == nil {
			break
		} else if !errors.Is(err, fs.ErrNotExist) {
			return false, err
		}
		parent := trimLast(p)
		if parent == p {
			return false, nil
		}
		p = parent
	}
	resolved, err := filepath.EvalSymlinks(p)
	if err != nil {
		return false, err
	}
	for _, s := range []string{filepath.Clean(p), resolved} {
		for {
			// Cleaned, a spelling can name a part that doesn't exist, as
			// "a/link/../b" names a/b.
			info, err := os.Stat(s)
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				return false, err
			}
			if err == nil && os.SameFile(info, d) {
				return true, nil
			}
			parent := filepath.Dir(s)
			if parent == s {
				break
			}
			s = parent
		}
	}
	return false, nil
}

func trimLast(p string) string {
	sep := string(filepath.Separator)
	trimmed := strings.TrimRight(p, sep)
	if trimmed == "" {
		return sep
	}
	if i := strings.LastIndex(trimmed, sep); i > 0 {
		return trimmed[:i]
	}
	return sep
}

// Paths are one task's directories.
type Paths struct {
	Checkout string
	State    string // the task's own, holding GitDir and Out
	GitDir   string
	Out      string
}

// For returns the directories for a task ID. Names are lowercased because
// macOS file systems are usually case-insensitive.
func (l Layout) For(id string) Paths {
	name := strings.ToLower(id)
	return Paths{
		Checkout: filepath.Join(l.Work, name),
		State:    filepath.Join(l.State, name),
		GitDir:   filepath.Join(l.State, name, "git"),
		Out:      filepath.Join(l.State, name, "out"),
	}
}
