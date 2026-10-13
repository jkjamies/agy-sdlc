// Package lock keeps runs from overlapping. The brief allows one run at a
// time per ticket or pull request, and agy's write permission covers the
// whole work root, so the worker also runs one agent at a time: two agents
// running at once could write into each other's checkouts.
package lock

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
)

// ErrBusy means another run holds the lock.
var ErrBusy = errors.New("another run holds the lock")

var namePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,127}$`)

// Acquire takes the exclusive lock name under dir without waiting. The
// operating system drops the lock when the process exits, however it exits,
// so a crashed run never leaves a stale lock behind.
func Acquire(dir, name string) (release func(), err error) {
	name = strings.ToLower(name)
	if !namePattern.MatchString(name) {
		return nil, fmt.Errorf("lock name %q must match %s", name, namePattern)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, name+".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("%s: %w", name, ErrBusy)
		}
		return nil, err
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
	}, nil
}
