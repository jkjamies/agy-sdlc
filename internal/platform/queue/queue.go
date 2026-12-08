// Package queue hands tasks from the orchestrator to the worker and results
// back. The local queue is a directory: an item is a JSON file, and claiming
// one is an atomic rename, so two workers never take the same item and a
// restart loses nothing.
//
// Neither side trusts the other's files. A result says only what the worker
// claims happened, and publishing re-verifies it. A file that can't be read,
// is too big, or isn't a regular file is moved to rejected/ rather than
// holding up the rest, and the queue's own directories must be real
// directories, not links that could send its files elsewhere.
package queue

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

// Item is one task handed to a worker. Claims counts how often a worker
// took it: one that keeps dying on a task must not run it forever.
type Item struct {
	Task     task.Task `json:"task"`
	Enqueued time.Time `json:"enqueued"`
	Claims   int       `json:"claims,omitempty"`
}

// maxClaims is how often an item may be claimed without a report. Past it,
// the queue reports it failed itself, and the orchestrator's limit applies.
const maxClaims = 3

// ErrNotClaimed is a report on an item that isn't claimed now: one already
// reported on, or put back for another worker. Asking again won't change
// that, so it is a refusal (Refused).
var ErrNotClaimed = errors.New("not claimed")

// DoneTelemetry carries bounded usage, model, review, and timing telemetry on a
// Done report when the worker did not replace out/result.json (for example, a
// rolled-back resumed run with KeepOutputs or a result write failure).
type DoneTelemetry struct {
	Issued        time.Time        `json:"issued,omitzero"`
	Mode          string           `json:"mode,omitempty"`
	Model         task.Model       `json:"model,omitzero"`
	Rounds        int              `json:"rounds,omitempty"`
	Tokens        int64            `json:"tokens,omitempty"`
	Usage         task.Usage       `json:"usage,omitzero"`
	Reviews       int              `json:"reviews,omitempty"`
	ReviewStats   task.ReviewStats `json:"review_stats,omitzero"`
	Verifies      int              `json:"verifies,omitempty"`
	AgentSeconds  float64          `json:"agent_seconds,omitempty"`
	CheckSeconds  float64          `json:"check_seconds,omitempty"`
	ReviewSeconds float64          `json:"review_seconds,omitempty"`
	VerifySeconds float64          `json:"verify_seconds,omitempty"`
	FinishedAt    time.Time        `json:"finished_at,omitzero"`
}

// Done is a worker's report on an item.
type Done struct {
	TaskID   string       `json:"task_id"`
	Outcome  task.Outcome `json:"outcome"`
	Reason   string       `json:"reason"`
	Finished time.Time    `json:"finished"`
	// KeepOutputs reports that a resumed run ended without writing a
	// replacement result, so the orchestrator keeps the earlier checkpoint
	// on disk without counting its stale result as this attempt's.
	KeepOutputs bool `json:"keep_outputs,omitempty"`
	// Telemetry carries bounded usage, model, review, and timing telemetry
	// when the worker did not replace out/result.json.
	Telemetry *DoneTelemetry `json:"telemetry,omitempty"`
}

// Dir is a queue in a directory, with pending/, claimed/ and done/ under it.
type Dir struct {
	Root string
	Now  func() time.Time
	// Lock, when set, makes the operations of every Dir sharing it run one
	// at a time. The orchestrator shares one between its passes and the
	// worker socket, so a client flipping claims back and forth can't make
	// Pending miss a task between listing pending/ and claimed/.
	Lock *sync.Mutex
}

// lock takes the Dir's lock, if it has one, and returns how to let it go.
func (d Dir) lock() func() {
	if d.Lock == nil {
		return func() {}
	}
	d.Lock.Lock()
	return d.Lock.Unlock
}

var namePattern = regexp.MustCompile(`^[0-9]{20}-([a-z0-9][a-z0-9._-]{0,63})\.json$`)

// MaxItem caps a queue item or report in bytes; anything bigger is rejected unread.
const MaxItem = 256 << 10

func (d Dir) now() time.Time {
	if d.Now != nil {
		return d.Now()
	}
	return time.Now()
}

// dir returns one of the queue's directories, made if missing. It and the
// queue root must be real directories: a link could send the queue's files
// anywhere its user can write.
func (d Dir) dir(name string) (string, error) {
	p := filepath.Join(d.Root, name)
	if err := os.MkdirAll(p, layout.DirMode); err != nil {
		return "", err
	}
	for _, q := range []string{d.Root, p} {
		info, err := os.Lstat(q)
		if err != nil {
			return "", err
		}
		if !info.IsDir() {
			return "", fmt.Errorf("%s is not a directory; the queue won't use a link", q)
		}
	}
	return p, nil
}

// read reads a queue file, refusing anything that isn't a regular file
// small enough to be an item.
func read(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > MaxItem {
		return nil, fmt.Errorf("%s is not a regular file under %d bytes", filepath.Base(path), MaxItem)
	}
	return os.ReadFile(path)
}

// reject moves a file that can't be used to rejected/, so it holds nothing
// up and stays for a person to look at.
func (d Dir) reject(path string) error {
	rejected, err := d.dir("rejected")
	if err != nil {
		return err
	}
	return os.Rename(path, filepath.Join(rejected, fmt.Sprintf("%d-%s", d.now().UnixNano(), filepath.Base(path))))
}

// Push adds a task. Items are named by time, so they're claimed in order.
func (d Dir) Push(t task.Task) error {
	defer d.lock()()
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

// Claim takes the oldest pending item. ok is false when there is none, or
// the queue is paused. The rename that claims it is atomic, so of two
// claimers only one gets it. An item that can't be read is rejected, and the
// next one is tried.
func (d Dir) Claim() (it Item, claim string, ok bool, err error) {
	defer d.lock()()
	// A pause holds every item where it is; one whose pause can't be read
	// is held too.
	if _, paused, err := d.paused(); err != nil || paused {
		return Item{}, "", false, err
	}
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
		it = Item{}
		b, err := read(to)
		if err == nil {
			err = json.Unmarshal(b, &it)
		}
		if err != nil {
			if rerr := d.reject(to); rerr != nil {
				return Item{}, "", false, errors.Join(err, rerr)
			}
			continue
		}
		it.Claims++
		if it.Claims > maxClaims {
			why := fmt.Sprintf("claimed %d times without a report: the worker keeps stopping on it", maxClaims)
			if err := d.finish(name, Done{TaskID: it.Task.ID, Outcome: task.Failed, Reason: why, Finished: d.now(), KeepOutputs: it.Task.Resume}); err != nil {
				return Item{}, "", false, err
			}
			continue
		}
		if err := writeAtomic(to, it); err != nil {
			return Item{}, "", false, err
		}
		return it, name, true, nil
	}
	return Item{}, "", false, nil
}

// Finish reports on a claimed item and retires it. Only an item that is
// claimed now can be reported on.
func (d Dir) Finish(claim string, done Done) error {
	defer d.lock()()
	return d.finish(claim, done)
}

func (d Dir) finish(claim string, done Done) error {
	if !namePattern.MatchString(claim) {
		return fmt.Errorf("%q is not a claim", claim)
	}
	claimed, err := d.dir("claimed")
	if err != nil {
		return err
	}
	if info, err := os.Lstat(filepath.Join(claimed, claim)); err != nil || !info.Mode().IsRegular() {
		return fmt.Errorf("%s is %w", claim, ErrNotClaimed)
	}
	doneDir, err := d.dir("done")
	if err != nil {
		return err
	}
	if err := writeAtomic(filepath.Join(doneDir, claim), done); err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(d.Root, "cancel", claim)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return os.Remove(filepath.Join(d.Root, "claimed", claim))
}

func (d Dir) claimedItem(claim string) (Item, bool, error) {
	defer d.lock()()
	if !namePattern.MatchString(claim) {
		return Item{}, false, fmt.Errorf("%q is not a claim", claim)
	}
	claimed, err := d.dir("claimed")
	if err != nil {
		return Item{}, false, err
	}
	b, err := read(filepath.Join(claimed, claim))
	if errors.Is(err, fs.ErrNotExist) {
		return Item{}, false, nil
	}
	if err != nil {
		return Item{}, false, err
	}
	var it Item
	if err := json.Unmarshal(b, &it); err != nil {
		return Item{}, false, err
	}
	return it, true, nil
}

// Requeue puts every claimed item back, for a worker starting up after a
// crash: an item it had claimed never finished.
func (d Dir) Requeue() (int, error) {
	defer d.lock()()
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
	requeued := 0
	for _, name := range names {
		// One the owner cancelled doesn't start over: it is reported so.
		switch cancelled, err := d.cancelled(name); {
		case err != nil:
			return requeued, err
		case cancelled:
			var it Item
			b, err := read(filepath.Join(claimed, name))
			if err == nil {
				err = json.Unmarshal(b, &it)
			}
			if err != nil {
				return requeued, errors.Join(err, d.reject(filepath.Join(claimed, name)))
			}
			if err := d.finish(name, Done{TaskID: it.Task.ID, Outcome: task.Cancelled, Reason: "the owner cancelled it while it ran", Finished: d.now(), KeepOutputs: it.Task.Resume}); err != nil {
				return requeued, err
			}
			continue
		}
		if err := os.Rename(filepath.Join(claimed, name), filepath.Join(pending, name)); err != nil {
			return requeued, err
		}
		requeued++
	}
	return requeued, nil
}

// Results returns the finished reports, oldest first, with the names to
// pass to Ack once each is handled. A report that can't be read is
// rejected, and the rest still come back.
func (d Dir) Results() ([]Done, []string, error) {
	defer d.lock()()
	doneDir, err := d.dir("done")
	if err != nil {
		return nil, nil, err
	}
	names, err := list(doneDir)
	if err != nil {
		return nil, nil, err
	}
	var out []Done
	var kept []string
	var errs []error
	for _, name := range names {
		path := filepath.Join(doneDir, name)
		b, err := read(path)
		var r Done
		if err == nil {
			err = json.Unmarshal(b, &r)
		}
		if err == nil && strings.ToLower(r.TaskID) != idOf(name) {
			err = fmt.Errorf("report %s is for task %q", name, r.TaskID)
		}
		if err == nil && !knownOutcome(r.Outcome) {
			// Applied, it would fail every pass and never be acknowledged.
			err = fmt.Errorf("report %s has an unknown outcome %.40q", name, r.Outcome)
		}
		if err == nil && r.KeepOutputs && r.Outcome.Publishable() {
			err = fmt.Errorf("report %s keeps prior outputs on publishable outcome %q", name, r.Outcome)
		}
		if err == nil {
			if terr := checkTelemetry(r.Telemetry); terr != nil {
				err = fmt.Errorf("report %s: %w", name, terr)
			}
		}
		if err != nil {
			errs = append(errs, err)
			if rerr := d.reject(path); rerr != nil {
				errs = append(errs, rerr)
			}
			continue
		}
		out = append(out, r)
		kept = append(kept, name)
	}
	return out, kept, errors.Join(errs...)
}

// knownOutcome reports whether a report's outcome is one the orchestrator
// knows what to do with.
func knownOutcome(o task.Outcome) bool {
	return o.Publishable() || o == task.NeedsHuman || o == task.Failed || o == task.Cancelled
}

const (
	maxTelemetryMode   = 40
	maxTelemetryModel  = 200
	maxTelemetryEffort = 32
	maxTelemetryRounds = 100
)

func checkTelemetry(tel *DoneTelemetry) error {
	if tel == nil {
		return nil
	}
	if len(tel.Mode) > maxTelemetryMode || len(tel.Model.ID) > maxTelemetryModel || len(tel.Model.Label) > maxTelemetryModel || len(tel.Model.Effort) > maxTelemetryEffort {
		return errors.New("telemetry text exceeds limit")
	}
	if tel.Rounds < 0 || tel.Rounds > maxTelemetryRounds || tel.Tokens < 0 || tel.Reviews < 0 || tel.Verifies < 0 {
		return errors.New("telemetry counts are out of range")
	}
	if tel.Usage.Input < 0 || tel.Usage.Output < 0 || tel.Usage.Thinking < 0 || tel.Usage.CacheRead < 0 {
		return errors.New("telemetry usage must not be negative")
	}
	if !validReviewStats(tel.ReviewStats) {
		return errors.New("telemetry review stats must not be negative")
	}
	if !validSeconds(tel.AgentSeconds) || !validSeconds(tel.CheckSeconds) || !validSeconds(tel.ReviewSeconds) || !validSeconds(tel.VerifySeconds) {
		return errors.New("telemetry durations must be finite and non-negative")
	}
	return nil
}

func validReviewStats(s task.ReviewStats) bool {
	return s.CLIReviews >= 0 && s.PRReviews >= 0 && s.Critical >= 0 && s.Major >= 0 && s.Minor >= 0 && s.Nitpick >= 0 && s.Accepted >= 0 && s.Rejected >= 0 && s.Escalated >= 0
}

func validSeconds(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0
}

// CancelOutcome is what a cancel came to.
type CancelOutcome int

const (
	// NotQueued means the task is neither waiting nor running.
	NotQueued CancelOutcome = iota
	// Dropped means the task was waiting, and is reported cancelled: it
	// never runs.
	Dropped
	// Stopping means a worker runs the task, and is marked to stop it and
	// report it cancelled.
	Stopping
)

// Cancel takes the owner's cancel of task id. A task still waiting leaves
// the queue, reported cancelled, as though it had run; one a worker holds
// is marked in cancel/, for the worker to stop and report so.
func (d Dir) Cancel(id string) (CancelOutcome, error) {
	defer d.lock()()
	want := strings.ToLower(id)
	pending, err := d.dir("pending")
	if err != nil {
		return NotQueued, err
	}
	claimed, err := d.dir("claimed")
	if err != nil {
		return NotQueued, err
	}
	names, err := list(pending)
	if err != nil {
		return NotQueued, err
	}
	for _, name := range names {
		if idOf(name) != want {
			continue
		}
		// Claimed first, as a worker claims, so none takes it meanwhile.
		to := filepath.Join(claimed, name)
		if err := os.Rename(filepath.Join(pending, name), to); errors.Is(err, fs.ErrNotExist) {
			continue // a worker took it just now: it is claimed, below
		} else if err != nil {
			return NotQueued, err
		}
		var it Item
		b, err := read(to)
		if err == nil {
			err = json.Unmarshal(b, &it)
		}
		if err != nil {
			return NotQueued, errors.Join(err, d.reject(to))
		}
		return Dropped, d.finish(name, Done{TaskID: it.Task.ID, Outcome: task.Cancelled, Reason: "the owner cancelled it before it ran", Finished: d.now(), KeepOutputs: it.Task.Resume})
	}
	names, err = list(claimed)
	if err != nil {
		return NotQueued, err
	}
	for _, name := range names {
		if idOf(name) != want {
			continue
		}
		cancel, err := d.dir("cancel")
		if err != nil {
			return NotQueued, err
		}
		return Stopping, writeAtomic(filepath.Join(cancel, name), struct {
			At time.Time `json:"at"`
		}{d.now()})
	}
	return NotQueued, nil
}

// Cancelled reports whether the owner cancelled the task claim holds.
// Asking marks the claim as alive too, for Snapshot's Seen: a worker asks
// every few seconds while it runs the task, so a claim nobody asks after is
// one a worker that stopped left behind.
func (d Dir) Cancelled(claim string) (bool, error) {
	defer d.lock()()
	cancelled, err := d.cancelled(claim)
	if err != nil {
		return false, err
	}
	// Only a mark: a claim finished, or put back, since has none, and one
	// that fails mustn't hide the owner's cancel.
	if claimed, err := d.dir("claimed"); err == nil {
		now := d.now()
		_ = os.Chtimes(filepath.Join(claimed, claim), now, now)
	}
	return cancelled, nil
}

func (d Dir) cancelled(claim string) (bool, error) {
	if !namePattern.MatchString(claim) {
		return false, fmt.Errorf("%q is not a claim", claim)
	}
	cancel, err := d.dir("cancel")
	if err != nil {
		return false, err
	}
	switch _, err := os.Lstat(filepath.Join(cancel, claim)); {
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	case err != nil:
		return false, err
	}
	return true, nil
}

// Ack removes a handled report.
func (d Dir) Ack(name string) error {
	defer d.lock()()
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
	defer d.lock()()
	return d.has(id, "pending", "claimed")
}

// Finished reports whether a report for a task is waiting to be collected.
func (d Dir) Finished(id string) (bool, error) {
	defer d.lock()()
	return d.has(id, "done")
}

func (d Dir) has(id string, subs ...string) (bool, error) {
	want := strings.ToLower(id)
	for _, sub := range subs {
		dir, err := d.dir(sub)
		if err != nil {
			return false, err
		}
		names, err := list(dir)
		if err != nil {
			return false, err
		}
		for _, n := range names {
			// The whole task ID, not a suffix of it: WEB-12 is not ACME-WEB-12.
			if idOf(n) == want {
				return true, nil
			}
		}
	}
	return false, nil
}

// idOf reads the task ID out of an item's name.
func idOf(name string) string {
	if m := namePattern.FindStringSubmatch(name); m != nil {
		return m[1]
	}
	return ""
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

// EncodeItem encodes it in the indented JSON format written by Push and Claim.
func EncodeItem(it Item) ([]byte, error) {
	return encodeJSON(it)
}

func encodeJSON(v any) ([]byte, error) {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

func writeAtomic(path string, v any) error {
	b, err := encodeJSON(v)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), layout.TempFilePattern)
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, werr := f.Write(b)
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Chmod(tmp, layout.FileMode)
	}
	if werr == nil {
		werr = os.Rename(tmp, path)
	}
	if werr != nil {
		_ = os.Remove(tmp)
	}
	return werr
}
