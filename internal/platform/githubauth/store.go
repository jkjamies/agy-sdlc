package githubauth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/githubapp"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/lock"
)

// Store keeps a login in a file only its owner can read. It writes through
// a fresh temporary file and a rename, so a crash never leaves half a
// login, and it refuses a file that other users can read, as ssh refuses a
// key.
type Store struct{ Path string }

// Load reads the login. With no login there, it returns ErrLoginNeeded.
func (s Store) Load() (Tokens, error) {
	info, err := os.Lstat(s.Path)
	if errors.Is(err, fs.ErrNotExist) {
		return Tokens{}, ErrLoginNeeded
	}
	if err != nil {
		return Tokens{}, err
	}
	if !info.Mode().IsRegular() {
		return Tokens{}, fmt.Errorf("%s is not a regular file", s.Path)
	}
	if info.Mode().Perm()&layout.PrivatePermMask != 0 {
		return Tokens{}, fmt.Errorf("%s is readable by other users; run chmod 600 on it", s.Path)
	}
	b, err := os.ReadFile(s.Path)
	if err != nil {
		return Tokens{}, err
	}
	var t Tokens
	if err := json.Unmarshal(b, &t); err != nil {
		return Tokens{}, fmt.Errorf("%s doesn't parse; log in again", s.Path)
	}
	if t.Access == "" || t.Login == "" {
		return Tokens{}, ErrLoginNeeded
	}
	return t, nil
}

// Save writes the login, readable by its owner alone.
func (s Store) Save(t Tokens) error {
	dir := filepath.Dir(s.Path)
	if err := os.MkdirAll(dir, layout.DirMode); err != nil {
		return err
	}
	b, err := json.MarshalIndent(t, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".login-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, werr := f.Write(append(b, '\n'))
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Chmod(tmp, layout.FileMode)
	}
	if werr == nil {
		werr = os.Rename(tmp, s.Path)
	}
	if werr != nil {
		os.Remove(tmp)
	}
	return werr
}

// Remove forgets the login here. It stays authorized on GitHub until the
// person revokes it there.
func (s Store) Remove() error {
	if err := os.Remove(s.Path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// renewBefore is how long before it expires an access token is renewed, so
// a token handed out has time left for the step that uses it.
const renewBefore = 5 * time.Minute

// lockWait is how long a renewal waits for another process's.
const lockWait = 30 * time.Second

// Source hands out the person's access token, renewing it shortly before
// it expires. A renewal spends the refresh token, which GitHub then
// refuses, so it happens under a lock and against the login as stored
// then: a process that waited out another's renewal uses that one, rather
// than spend the old refresh token a second time.
type Source struct {
	App   App
	Store Store
	// LockDir holds the renewal lock. By default it is the login file's own
	// directory, so every process that uses the login shares the lock,
	// whatever its other directories.
	LockDir string
}

// Token returns an access token with time left on it.
func (s Source) Token(ctx context.Context) (string, error) {
	t, err := s.Store.Load()
	if err != nil {
		return "", err
	}
	if s.fresh(t) {
		return t.Access, nil
	}
	release, err := s.lock(ctx)
	if err != nil {
		return "", err
	}
	defer release()
	if t, err = s.Store.Load(); err != nil {
		return "", err
	}
	if s.fresh(t) {
		return t.Access, nil
	}
	if !t.RefreshExpires.IsZero() && !s.App.now().Before(t.RefreshExpires) {
		return "", ErrLoginNeeded
	}
	n, err := s.App.Refresh(ctx, t)
	if err != nil {
		return "", err
	}
	if err := s.Store.Save(n); err != nil {
		// The old refresh token is spent, so without the new one the next
		// renewal fails too.
		return "", fmt.Errorf("renewed the GitHub login but couldn't save it, so log in again: %w", err)
	}
	return n.Access, nil
}

// Replace saves t in place of the login, under the renewal lock, so a
// renewal under way can't write the old login back over it.
func (s Source) Replace(ctx context.Context, t Tokens) error {
	release, err := s.Lock(ctx)
	if err != nil {
		return err
	}
	defer release()
	return s.Store.Save(t)
}

// Lock takes the renewal lock, waiting a while for another process's
// renewal or save to finish. Callers that update the login alongside
// another file hold it across the snapshot, replacement and rollback.
func (s Source) Lock(ctx context.Context) (func(), error) {
	return s.lock(ctx)
}

// Who asks GitHub whose the login is, with a fresh token.
func (s Source) Who(ctx context.Context) (string, error) {
	tok, err := s.Token(ctx)
	if err != nil {
		return "", err
	}
	var me struct {
		Login string `json:"login"`
	}
	c := githubapp.Client{Auth: "Bearer " + tok, API: s.App.api(), HTTP: s.App.HTTP}
	if err := c.Do(ctx, http.MethodGet, "/user", nil, &me); err != nil {
		return "", fmt.Errorf("ask GitHub whose login this is: %w", err)
	}
	return me.Login, nil
}

func (s Source) fresh(t Tokens) bool {
	return t.AccessExpires.IsZero() || s.App.now().Add(renewBefore).Before(t.AccessExpires)
}

func (s Source) lockName() string {
	cleaned := filepath.Clean(s.Store.Path)
	if cleaned == "" || cleaned == "." {
		return "github-login"
	}
	base := strings.TrimSuffix(filepath.Base(cleaned), ".json")
	if base == "" || base == "github-user" {
		return "github-login"
	}
	sum := sha256.Sum256([]byte(cleaned))
	return "github-login-" + hex.EncodeToString(sum[:6])
}

// lock takes the renewal lock, waiting a while for another process's
// renewal to finish. Each distinct login file gets its own lock name so
// concurrent renewals of separate accounts do not block each other.
func (s Source) lock(ctx context.Context) (func(), error) {
	deadline := time.Now().Add(lockWait)
	name := s.lockName()
	for {
		dir := s.LockDir
		if dir == "" {
			dir = filepath.Dir(s.Store.Path)
		}
		release, err := lock.Acquire(dir, name)
		if !errors.Is(err, lock.ErrBusy) {
			return release, err
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("another process has been renewing the GitHub login for %s: %w", lockWait, err)
		}
		t := time.NewTimer(100 * time.Millisecond)
		select {
		case <-ctx.Done():
			t.Stop()
			return nil, ctx.Err()
		case <-t.C:
		}
	}
}
