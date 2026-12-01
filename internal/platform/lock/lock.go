// Package lock keeps runs from overlapping: one run at a time per ticket or
// pull request, bounded agent slots across checkouts, and serialized updates
// to shared repository copies.
package lock

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
)

// ErrBusy means another run holds the lock.
var ErrBusy = errors.New("another run holds the lock")

var namePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,127}$`)

const pollInterval = 50 * time.Millisecond

// Acquire takes the exclusive lock name under dir without waiting. The
// operating system drops the lock when the process exits, however it exits,
// so a crashed run never leaves a stale lock behind.
func Acquire(dir, name string) (release func(), err error) {
	name = strings.ToLower(name)
	if !namePattern.MatchString(name) {
		return nil, fmt.Errorf("lock name %q must match %s", name, namePattern)
	}
	if err := os.MkdirAll(dir, layout.DirMode); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, name+".lock"), os.O_CREATE|os.O_RDWR, layout.FileMode)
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

// AcquireWait takes the exclusive lock name under dir, waiting while another
// run holds it until it is free or ctx is done.
func AcquireWait(ctx context.Context, dir, name string) (func(), error) {
	t := time.NewTicker(pollInterval)
	defer t.Stop()
	for {
		release, err := Acquire(dir, name)
		if !errors.Is(err, ErrBusy) {
			return release, err
		}
		select {
		case <-ctx.Done():
			return nil, errors.Join(ErrBusy, ctx.Err())
		case <-t.C:
		}
	}
}

// AcquireSlot takes the first free exclusive lock named <prefix>-1 through
// <prefix>-<maxSlots> under dir without waiting, returning its 1-based slot
// number or ErrBusy when every slot is held.
func AcquireSlot(dir, prefix string, maxSlots int) (slot int, release func(), err error) {
	prefix = strings.ToLower(prefix)
	if !namePattern.MatchString(prefix) {
		return 0, nil, fmt.Errorf("lock prefix %q must match %s", prefix, namePattern)
	}
	if maxSlots < 1 {
		return 0, nil, fmt.Errorf("max slots %d must be at least 1", maxSlots)
	}
	for s := 1; s <= maxSlots; s++ {
		rel, err := Acquire(dir, fmt.Sprintf("%s-%d", prefix, s))
		if err == nil {
			return s, rel, nil
		}
		if !errors.Is(err, ErrBusy) {
			return 0, nil, err
		}
	}
	return 0, nil, fmt.Errorf("%s: %w", prefix, ErrBusy)
}
