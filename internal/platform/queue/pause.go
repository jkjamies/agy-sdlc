package queue

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
)

// pauseFile, at the queue's root, pauses it: while it is there, no task is
// claimed, by whichever worker asks, and the orchestrator's passes wait. A
// task already running finishes, and its report waits with the rest.
const pauseFile = "paused"

// Pause stops tasks being claimed until Resume, and says when it began. It
// lasts until Resume, across restarts of the orchestrator and the worker.
func (d Dir) Pause() error {
	defer d.lock()()
	if _, err := d.dir("pending"); err != nil {
		return err
	}
	if _, ok, err := d.paused(); err != nil || ok {
		return err
	}
	f, err := os.CreateTemp(d.Root, layout.TempFilePattern)
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, werr := f.WriteString(d.now().UTC().Format(time.RFC3339) + "\n")
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Chmod(tmp, layout.FileMode)
	}
	if werr == nil {
		werr = os.Rename(tmp, filepath.Join(d.Root, pauseFile))
	}
	if werr != nil {
		_ = os.Remove(tmp)
	}
	return werr
}

// Resume lets tasks be claimed again.
func (d Dir) Resume() error {
	defer d.lock()()
	err := os.Remove(filepath.Join(d.Root, pauseFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// Paused reports whether the queue is paused, and since when.
func (d Dir) Paused() (time.Time, bool, error) {
	defer d.lock()()
	return d.paused()
}

// paused is Paused, under the lock already held. Anything at the pause
// file's place pauses the queue, a link or a file it can't read included:
// a pause that can't be read is still a pause. When it began is the time
// in the file, or else when the file was last changed.
func (d Dir) paused() (time.Time, bool, error) {
	p := filepath.Join(d.Root, pauseFile)
	info, err := os.Lstat(p)
	if errors.Is(err, fs.ErrNotExist) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, true, fmt.Errorf("the pause at %s: %w", p, err)
	}
	if info.Mode().IsRegular() && info.Size() < 100 {
		if b, err := os.ReadFile(p); err == nil {
			if at, err := time.Parse(time.RFC3339, strings.TrimSpace(string(b))); err == nil {
				return at, true, nil
			}
		}
	}
	return info.ModTime(), true, nil
}

// Entry is one item in the queue as Snapshot lists it, by its name and
// times alone: no file is read, so none of what a worker wrote is taken in.
type Entry struct {
	TaskID string    // lowercased, as the item's name carries it
	Since  time.Time // when it was queued, from its name
	// Seen is when a claimed item's worker last asked after it, or claimed
	// it: a worker running the task asks every few seconds whether it was
	// cancelled, and Cancelled marks the claim then.
	Seen time.Time
}

// ClaimLapse is how long a claim may go without its worker asking after it
// before it counts as left behind by a worker that stopped, as one that
// crashed leaves it until a worker starts and puts it back.
const ClaimLapse = 2 * time.Minute

// Running reports whether a worker is running one of the claimed tasks: one
// whose worker asked after it within ClaimLapse of now.
func (s Snapshot) Running(now time.Time) bool {
	for _, e := range s.Claimed {
		if now.Sub(e.Seen) < ClaimLapse {
			return true
		}
	}
	return false
}

// Snapshot is what the queue holds at one moment.
type Snapshot struct {
	Pending []Entry // waiting for a worker, oldest first
	Claimed []Entry // a worker is running them
	Done    []Entry // reports waiting for the orchestrator's next pass
	Paused  bool
	Since   time.Time // when the pause began
}

// Snapshot lists what the queue holds, for a person to look at.
func (d Dir) Snapshot() (Snapshot, error) {
	defer d.lock()()
	var s Snapshot
	var err error
	if s.Since, s.Paused, err = d.paused(); err != nil {
		return s, err
	}
	for _, part := range []struct {
		name string
		dst  *[]Entry
	}{{"pending", &s.Pending}, {"claimed", &s.Claimed}, {"done", &s.Done}} {
		dir, err := d.dir(part.name)
		if err != nil {
			return s, err
		}
		names, err := list(dir)
		if err != nil {
			return s, err
		}
		for _, n := range names {
			m := namePattern.FindStringSubmatch(n)
			var nanos int64
			fmt.Sscanf(n[:20], "%d", &nanos)
			e := Entry{TaskID: m[1], Since: time.Unix(0, nanos)}
			if part.name == "claimed" {
				info, err := os.Stat(filepath.Join(dir, n))
				if errors.Is(err, fs.ErrNotExist) {
					continue // finished, or put back, since the listing
				} else if err != nil {
					return s, err
				}
				e.Seen = info.ModTime()
			}
			*part.dst = append(*part.dst, e)
		}
	}
	return s, nil
}
