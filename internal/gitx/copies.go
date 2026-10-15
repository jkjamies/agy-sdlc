package gitx

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/jkjamies/agy-sdlc/internal/lock"
	"github.com/jkjamies/agy-sdlc/internal/proc"
)

// Copies keeps a copy of each repository between runs, so a run fetches
// what changed since the last one rather than cloning it all again. Each
// copy is a bare, shallow repository in Dir, under the state root, out of
// agy's reach.
//
// A copy is a cache, never a run's checkout, and nothing in it is trusted:
// a check runs as the same user as the worker, and could have written it.
// So each run still gets a clone of its own, made from the copy through
// git's transport, which checks every object against its name. Before each
// fetch the copy's config is written afresh, so it names no program for git
// to run, and whatever could send git to other objects is removed. The
// clone must hold exactly the commit the fetch brought. A copy that fails
// any of this is made again from scratch, once.
type Copies struct {
	Dir   string // where the copies are kept, under the state root
	Locks string // where each copy's lock is taken
}

// Clone clones one branch of url into r at depth 1, as the package's Clone
// does, through the copy of url. r's parent directories must exist, and r's
// own must not yet.
func (c Copies) Clone(ctx context.Context, url, branch string, r Repo) error {
	name := copyName(url)
	if err := os.MkdirAll(c.Dir, 0o700); err != nil {
		return err
	}
	// A link here would send every copy, and what is written to it,
	// elsewhere.
	if info, err := os.Lstat(c.Dir); err != nil {
		return err
	} else if !info.IsDir() {
		return fmt.Errorf("%s is not a directory; the copies won't use a link", c.Dir)
	}
	// One run at a time uses a copy.
	release, err := lock.Acquire(c.Locks, "copy-"+name)
	if err != nil {
		return fmt.Errorf("the copy of %s: %w", url, err)
	}
	defer release()
	dir := filepath.Join(c.Dir, name+".git")
	err = cloneThrough(ctx, dir, url, branch, r)
	if err == nil || ctx.Err() != nil {
		return err
	}
	// Whatever went wrong, a copy made afresh can't be the cause again.
	for _, p := range []string{dir, r.WorkTree, r.GitDir} {
		if rerr := os.RemoveAll(p); rerr != nil {
			return errors.Join(err, rerr)
		}
	}
	if err := cloneThrough(ctx, dir, url, branch, r); err != nil {
		return fmt.Errorf("through a copy made afresh: %w", err)
	}
	return nil
}

// cloneThrough brings the copy at dir up to date with branch of url, then
// clones that branch from it into r, and checks that r holds what came.
func cloneThrough(ctx context.Context, dir, url, branch string, r Repo) error {
	sha, err := update(ctx, dir, url, branch)
	if err != nil {
		return err
	}
	// A file URL, not a path: git then copies the objects through its
	// transport, checking each against its name, and honours --depth.
	if _, err := run(ctx, copyEnv(), "clone", "--quiet", "--depth", "1", "--branch", branch,
		"--separate-git-dir="+r.GitDir, "--", "file://"+dir, r.WorkTree); err != nil {
		return err
	}
	// As a clone from url would have it, for whatever asks the checkout
	// where it came from, such as the CodeRabbit CLI.
	if _, err := r.git(ctx, "remote", "set-url", "origin", url); err != nil {
		return err
	}
	head, err := r.HeadSHA(ctx)
	if err != nil {
		return err
	}
	if head != sha {
		return fmt.Errorf("the copy's %s moved from %s to %s while it was cloned", branch, sha, head)
	}
	return nil
}

// copyConfig is all a copy's config ever holds.
const copyConfig = "[core]\n\trepositoryformatversion = 0\n\tbare = true\n"

// update fetches one commit of branch from url into the copy at dir, made
// if it is missing, and says which commit that is.
func update(ctx context.Context, dir, url, branch string) (string, error) {
	switch ok, err := isCopy(dir); {
	case err != nil:
		return "", err
	case !ok:
		// Missing, or not what a copy is, such as a link to elsewhere,
		// which would have the fetch write there. RemoveAll removes a
		// link, not what it points at.
		if err := os.RemoveAll(dir); err != nil {
			return "", err
		}
		// No template: no sample hooks, nor anything else to read.
		if _, err := run(ctx, copyEnv(), "init", "--quiet", "--bare", "--template=", dir); err != nil {
			return "", err
		}
	}
	// A check could have planted a config naming a program for git to
	// run, alternates sending it to objects elsewhere, or grafts that
	// rewrite history. Removing the file first, so a link in its place is
	// replaced rather than written through.
	cfg := filepath.Join(dir, "config")
	if err := os.Remove(cfg); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	f, err := os.OpenFile(cfg, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	_, werr := f.WriteString(copyConfig)
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		return "", werr
	}
	for _, p := range []string{"objects/info/alternates", "objects/info/http-alternates", "info/grafts"} {
		if err := os.RemoveAll(filepath.Join(dir, p)); err != nil {
			return "", err
		}
	}
	// Into the branch's own ref, forced, so whatever the ref held before,
	// it holds what url has now. The SSH agent reaches the fetch alone.
	ref := "refs/heads/" + branch
	if _, err := run(ctx, append(copyEnv(), sshEnv()...), "--git-dir="+dir, "fetch", "--quiet", "--depth", "1", "--no-tags",
		"--", url, "+"+ref+":"+ref); err != nil {
		return "", err
	}
	out, err := run(ctx, copyEnv(), "--git-dir="+dir, "rev-parse", "--verify", "--end-of-options", ref+"^{commit}")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// copyEnv is the environment of git working on a copy: no replace refs,
// which would have it read one object in place of another.
func copyEnv() []string { return proc.CleanEnv(append(safeEnv, "GIT_NO_REPLACE_OBJECTS=1")...) }

// isCopy reports whether dir is a copy: a real directory, not a link,
// holding a repository.
func isCopy(dir string) (bool, error) {
	info, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	} else if err != nil || !info.IsDir() {
		return false, err
	}
	head, err := os.Lstat(filepath.Join(dir, "HEAD"))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	return head.Mode().IsRegular(), nil
}

var unsafeName = regexp.MustCompile(`[^a-z0-9._-]+`)

// copyName names url's copy: its repository's name, readable, and a hash
// of the whole URL, so two URLs never share a copy.
func copyName(url string) string {
	base := strings.ToLower(strings.TrimSuffix(path.Base(strings.TrimRight(url, "/")), ".git"))
	base = strings.Trim(unsafeName.ReplaceAllString(base, "-"), "-._")
	if len(base) > 40 {
		base = base[:40]
	}
	sum := sha256.Sum256([]byte(url))
	if base == "" {
		return "repo-" + hex.EncodeToString(sum[:6])
	}
	return base + "-" + hex.EncodeToString(sum[:6])
}
