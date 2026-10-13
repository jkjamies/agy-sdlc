// Package queue hands tasks from the orchestrator to the worker and results
// back. The local queue is a directory: an item is a JSON file, and claiming
// one is an atomic rename, so two workers never take the same item and a
// restart loses nothing.
//
// The orchestrator and the worker trust each other's items no further than
// their contents warrant: a result says what the worker claims happened, and
// publishing re-verifies it.
package queue

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/task"
)

// Item is one task handed to a worker.
type Item struct {
	Task     task.Task `json:"task"`
	Enqueued time.Time `json:"enqueued"`
}

// Done is a worker's report on an item.
type Done struct {
	TaskID   string       `json:"task_id"`
	Outcome  task.Outcome `json:"outcome"`
	Reason   string       `json:"reason"`
	Finished time.Time    `json:"finished"`
}

// Dir is a queue in a directory, with pending/, claimed/ and done/ under it.
type Dir struct {
	Root string
	Now  func() time.Time
}

var namePattern = regexp.MustCompile(`^[0-9]{20}-[a-z0-9][a-z0-9._-]{0,63}\.json$`)

func (d Dir) now() time.Time {
	if d.Now != nil {
		return d.Now()
	}
	return time.Now()
}

func (d Dir) dir(name string) (string, error) {
	p := filepath.Join(d.Root, name)
	return p, os.MkdirAll(p, 0o700)
}

// Push adds a task. Items are named by time, so they're claimed in order.
func (d Dir) Push(t task.Task) error {
	pending, err := d.dir("pending")
	if err != nil {
		return err
	}
	now := d.now()
	name := fmt.Sprintf("%020d-%s.json", now.UnixNano(), strings.ToLower(t.ID))
	if !namePattern.MatchString(name) {
		return fmt.Errorf("task ID %q can't name a queue item", t.ID)
	}
	return writeAtomic(filepath.Join(pending, name), Item{Task: t, Enqueued: now})
}

// Claim takes the oldest pending item. ok is false when there is none. The
// rename that claims it is atomic, so of two claimers only one gets it.
func (d Dir) Claim() (it Item, claim string, ok bool, err error) {
	pending, err := d.dir("pending")
	if err != nil {
		return Item{}, "", false, err
	}
	claimed, err := d.dir("claimed")
	if err != nil {
		return Item{}, "", false, err
	}
	names, err := list(pending)
	if err != nil {
		return Item{}, "", false, err
	}
	for _, name := range names {
		to := filepath.Join(claimed, name)
		if err := os.Rename(filepath.Join(pending, name), to); errors.Is(err, fs.ErrNotExist) {
			continue // another claimer won it
		} else if err != nil {
			return Item{}, "", false, err
		}
		b, err := os.ReadFile(to)
		if err != nil {
			return Item{}, "", false, err
		}
		if err := json.Unmarshal(b, &it); err != nil {
			return Item{}, "", false, fmt.Errorf("queue item %s: %w", name, err)
		}
		return it, name, true, nil
	}
	return Item{}, "", false, nil
}

// Finish reports on a claimed item and retires it.
func (d Dir) Finish(claim string, done Done) error {
	if !namePattern.MatchString(claim) {
		return fmt.Errorf("%q is not a claim", claim)
	}
	doneDir, err := d.dir("done")
	if err != nil {
		return err
	}
	if err := writeAtomic(filepath.Join(doneDir, claim), done); err != nil {
		return err
	}
	return os.Remove(filepath.Join(d.Root, "claimed", claim))
}

// Requeue puts every claimed item back, for a worker starting up after a
// crash: an item it had claimed never finished.
func (d Dir) Requeue() (int, error) {
	claimed, err := d.dir("claimed")
	if err != nil {
		return 0, err
	}
	pending, err := d.dir("pending")
	if err != nil {
		return 0, err
	}
	names, err := list(claimed)
	if err != nil {
		return 0, err
	}
	for _, name := range names {
		if err := os.Rename(filepath.Join(claimed, name), filepath.Join(pending, name)); err != nil {
			return 0, err
		}
	}
	return len(names), nil
}

// Results returns the finished reports, oldest first, with the names to
// pass to Ack once each is handled.
func (d Dir) Results() ([]Done, []string, error) {
	doneDir, err := d.dir("done")
	if err != nil {
		return nil, nil, err
	}
	names, err := list(doneDir)
	if err != nil {
		return nil, nil, err
	}
	var out []Done
	for _, name := range names {
		b, err := os.ReadFile(filepath.Join(doneDir, name))
		if err != nil {
			return nil, nil, err
		}
		var r Done
		if err := json.Unmarshal(b, &r); err != nil {
			return nil, nil, fmt.Errorf("result %s: %w", name, err)
		}
		out = append(out, r)
	}
	return out, names, nil
}

// Ack removes a handled report.
func (d Dir) Ack(name string) error {
	if !namePattern.MatchString(name) {
		return fmt.Errorf("%q is not a result", name)
	}
	err := os.Remove(filepath.Join(d.Root, "done", name))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// Pending reports whether a task is waiting or claimed, so it isn't pushed twice.
func (d Dir) Pending(id string) (bool, error) {
	suffix := "-" + strings.ToLower(id) + ".json"
	for _, sub := range []string{"pending", "claimed"} {
		dir, err := d.dir(sub)
		if err != nil {
			return false, err
		}
		names, err := list(dir)
		if err != nil {
			return false, err
		}
		for _, n := range names {
			if strings.HasSuffix(n, suffix) {
				return true, nil
			}
		}
	}
	return false, nil
}

func list(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if e.Type().IsRegular() && namePattern.MatchString(e.Name()) {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	return names, nil
}

func writeAtomic(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, werr := f.Write(append(b, '\n'))
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Chmod(tmp, 0o600)
	}
	if werr == nil {
		werr = os.Rename(tmp, path)
	}
	if werr != nil {
		_ = os.Remove(tmp)
	}
	return werr
}
