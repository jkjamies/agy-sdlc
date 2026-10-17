// Package store is the orchestrator's task table: one record per piece of
// work, from the ticket that started it to the pull request that ends it.
// Every state change is kept with its reason, so a record explains itself.
// The local table is a directory with one JSON file per record, each
// written atomically; the cloud table is Firestore.
package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jkjamies/agy-sdlc/internal/task"
	"github.com/jkjamies/agy-sdlc/internal/tickets"
)

// State is where a piece of work is.
type State string

const (
	Found     State = "found"     // a qualifying ticket, not started
	Triaged   State = "triaged"   // judged workable, with a kind of work and a risk
	Planned   State = "planned"   // a plan for the change exists
	Approval  State = "approval"  // waiting for the owner to approve the plan
	Queued    State = "queued"    // handed to the worker
	Verified  State = "verified"  // the worker's change is ready to publish
	Published State = "published" // the pull request is open
	Fixing    State = "fixing"    // a fix round is with the worker
	Waiting   State = "waiting"   // handed to a person; nothing runs until they act
	Declined  State = "declined"  // judged not workable, with a note on the ticket
	Merged    State = "merged"    // the pull request merged
	Closed    State = "closed"    // the pull request or the ticket closed without a merge
)

// Final reports whether no further work happens in s.
func (s State) Final() bool { return s == Declined || s == Merged || s == Closed }

// Kinds and Risks are what triage may call a ticket's kind of work and its
// risk, which the rules that choose its model match on.
var (
	Kinds = []string{"bugfix", "feature", "docs", "test", "deps", "refactor", "other"}
	Risks = []string{"low", "medium", "high"}
)

// Record is one piece of work.
type Record struct {
	ID     string         `json:"id"`
	State  State          `json:"state"`
	Source string         `json:"source"` // the ticket source's name
	Ticket tickets.Ticket `json:"ticket"`
	// Kind, Risk and Plan come from triage and planning.
	Kind string `json:"kind,omitempty"`
	Risk string `json:"risk,omitempty"`
	Plan string `json:"plan,omitempty"`
	// AskedAt is when the ticket system recorded the request for the
	// owner's approval, by its own clock; only an approval made after it
	// counts. ApprovedLocally is an approval given on this machine, at the
	// command line or on the page.
	// Replans counts how often the ticket changed while it waited.
	AskedAt         time.Time `json:"asked_at,omitzero"`
	ApprovedLocally bool      `json:"approved_locally,omitempty"`
	Replans         int       `json:"replans,omitempty"`
	// Task is the task last handed to the worker; Attempts counts how often
	// it was handed over.
	Task     task.Task `json:"task"`
	Attempts int       `json:"attempts"`
	PR       int       `json:"pr,omitempty"`
	PRURL    string    `json:"pr_url,omitempty"`
	Linked   bool      `json:"linked,omitempty"` // the pull request is linked on the ticket
	// Failures counts the current step's consecutive failures, such as
	// triage, planning or publishing, so a step that keeps failing goes to
	// a person instead of retrying forever.
	Failures int `json:"failures,omitempty"`
	// ReadFailingSince is when reading the pull request began to fail, with
	// no read that worked since, so one that fails for long goes to a person.
	ReadFailingSince time.Time `json:"read_failing_since,omitzero"`
	// FixHead and FixFailures count failed fix rounds on one pull request
	// head, since a failure leaves nothing on GitHub to count.
	FixHead     string `json:"fix_head,omitempty"`
	FixFailures int    `json:"fix_failures,omitempty"`
	// Note and HandOff are messages waiting to be posted: a comment for the
	// ticket, and a handoff for the pull request. A state change never waits
	// on GitHub or Jira; the message goes out on a later pass.
	Note         string `json:"note,omitempty"`
	HandOff      string `json:"hand_off,omitempty"`
	PostAttempts int    `json:"post_attempts,omitempty"`
	LinkAttempts int    `json:"link_attempts,omitempty"`
	// Tokens and Reviews are what the ticket's runs have used so far, as
	// their results report, against the repo's spend cap. The owner's
	// review that lifts the cap label, or a retry, starts them again.
	// CountedAt is when the last counted result finished, so a result left
	// behind by an earlier run isn't counted twice.
	Tokens    int64     `json:"tokens"`
	Reviews   int       `json:"reviews,omitempty"`
	CountedAt time.Time `json:"counted_at,omitzero"`
	// Runs are the counted runs, oldest first, the last MaxRuns of them:
	// the model each ran on and what it used, for the page. Total is all of
	// them, the dropped ones too.
	Runs  []Run `json:"runs,omitempty"`
	Total Total `json:"total,omitzero"`
	// Pruned says the files its tasks left were cleared, some days after it
	// finished. The record itself stays, so the ticket never starts again.
	Pruned bool `json:"pruned,omitempty"`
	// Model is the agent model the owner picked for the ticket: every run
	// from the next one on uses it, until they pick another or let the
	// rules choose again. ModelWhy says why the task queued now got the
	// model it did, for its run on the page.
	Model    string `json:"model,omitempty"`
	ModelWhy string `json:"model_why,omitempty"`
	// Applied names the last worker report applied to the record, so one
	// seen again, after a pass that saved the record but couldn't
	// acknowledge the report, isn't applied twice.
	Applied string    `json:"applied,omitempty"`
	Reason  string    `json:"reason,omitempty"` // why it is in its state
	History []Event   `json:"history"`
	Created time.Time `json:"created"`
	Updated time.Time `json:"updated"`
}

// MaxRuns is how many runs a record keeps.
const MaxRuns = 20

// Run is one counted run of a record's task, as its result reported it.
// The worker writes results, so what a run says it used is cut to what one
// can spend before it is kept, and its model's names are text to show as
// such.
type Run struct {
	TaskID     string     `json:"task_id"`
	FinishedAt time.Time  `json:"finished_at"`
	Outcome    string     `json:"outcome"`
	Model      task.Model `json:"model,omitzero"`
	Rounds     int        `json:"rounds"`
	Usage      task.Usage `json:"usage"` // all its rounds'
	Reviews    int        `json:"reviews"`
	// Why says why the run got its model, as the orchestrator chose it.
	Why string `json:"why,omitempty"`
	// AgentSeconds, CheckSeconds and ReviewSeconds are how long its agent,
	// its checks and its CodeRabbit reviews ran, over all its rounds.
	AgentSeconds  float64 `json:"agent_seconds,omitempty"`
	CheckSeconds  float64 `json:"check_seconds,omitempty"`
	ReviewSeconds float64 `json:"review_seconds,omitempty"`
}

// Total is what all of a record's runs used, added to as each is counted.
// It only grows: a record keeps only its last MaxRuns runs, and nothing
// that clears old files ever touches it.
type Total struct {
	Runs          int        `json:"runs"`
	Rounds        int        `json:"rounds"`
	Usage         task.Usage `json:"usage"`
	Reviews       int        `json:"reviews"`
	AgentSeconds  float64    `json:"agent_seconds"`
	CheckSeconds  float64    `json:"check_seconds"`
	ReviewSeconds float64    `json:"review_seconds"`
}

// Add counts run in t.
func (t *Total) Add(run Run) {
	t.Runs++
	t.Rounds += run.Rounds
	t.Usage.Input += run.Usage.Input
	t.Usage.Output += run.Usage.Output
	t.Usage.Thinking += run.Usage.Thinking
	t.Usage.CacheRead += run.Usage.CacheRead
	t.Reviews += run.Reviews
	t.AgentSeconds += run.AgentSeconds
	t.CheckSeconds += run.CheckSeconds
	t.ReviewSeconds += run.ReviewSeconds
}

// AddRun keeps run, and the MaxRuns-1 runs before it, and counts it in the
// record's total.
func (r *Record) AddRun(run Run) {
	r.Total.Add(run)
	r.Runs = append(r.Runs, run)
	if over := len(r.Runs) - MaxRuns; over > 0 {
		r.Runs = slices.Delete(r.Runs, 0, over)
	}
}

// Event is one state change.
type Event struct {
	At   time.Time `json:"at"`
	From State     `json:"from,omitempty"`
	To   State     `json:"to"`
	Why  string    `json:"why"`
}

// maxWhy bounds a reason. Reasons quote errors, which can carry whatever a
// server sent, and the record is read again on every pass.
const maxWhy = 1000

// cutWhy cuts why to maxWhy bytes, on a character's boundary.
func cutWhy(why string) string {
	if len(why) <= maxWhy {
		return why
	}
	n := maxWhy
	for n > 0 && !utf8.RuneStart(why[n]) {
		n--
	}
	return why[:n] + "…"
}

// Remark records something done to the record that leaves it where it is,
// in its history, keeping why it is in its state.
func (r *Record) Remark(why string, now time.Time) {
	r.History = append(r.History, Event{At: now, From: r.State, To: r.State, Why: cutWhy(why)})
	r.Updated = now
}

// Move changes the record's state and records why.
func (r *Record) Move(to State, why string, now time.Time) {
	why = cutWhy(why)
	r.History = append(r.History, Event{At: now, From: r.State, To: to, Why: why})
	r.State, r.Reason, r.Updated = to, why, now
}

// Dir is a task table in a directory.
type Dir struct {
	Root string
}

var idPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// ValidID reports whether id can name a record.
func ValidID(id string) bool { return idPattern.MatchString(id) }

func (d Dir) path(id string) (string, error) {
	if !idPattern.MatchString(id) {
		return "", fmt.Errorf("record ID %q must match %s", id, idPattern)
	}
	if err := os.MkdirAll(d.Root, 0o700); err != nil {
		return "", err
	}
	// Lowercased, like every name the framework puts on disk: macOS file
	// systems usually ignore case.
	return filepath.Join(d.Root, strings.ToLower(id)+".json"), nil
}

// Get reads a record. ok is false when there is none.
func (d Dir) Get(id string) (Record, bool, error) {
	p, err := d.path(id)
	if err != nil {
		return Record{}, false, err
	}
	b, err := os.ReadFile(p)
	if errors.Is(err, fs.ErrNotExist) {
		return Record{}, false, nil
	}
	if err != nil {
		return Record{}, false, err
	}
	var r Record
	if err := json.Unmarshal(b, &r); err != nil {
		return Record{}, false, fmt.Errorf("record %s: %w", id, err)
	}
	return r, true, nil
}

// Put writes a record whole, through a temporary file and a rename.
func (d Dir) Put(r Record) error {
	p, err := d.path(r.ID)
	if err != nil {
		return err
	}
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(d.Root, ".tmp-*")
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
		werr = os.Rename(tmp, p)
	}
	if werr != nil {
		_ = os.Remove(tmp)
	}
	return werr
}

// List returns every record, oldest first and then by ID. A file it can't
// read is reported in the error, and every other record is still returned.
func (d Dir) List() ([]Record, error) {
	entries, err := os.ReadDir(d.Root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Record
	var bad []error
	for _, e := range entries {
		name := e.Name()
		if !e.Type().IsRegular() || !strings.HasSuffix(name, ".json") || strings.HasPrefix(name, ".") {
			continue
		}
		r, ok, err := d.Get(strings.TrimSuffix(name, ".json"))
		if err != nil {
			// One unreadable file doesn't hide every other record.
			bad = append(bad, err)
			continue
		}
		if ok {
			out = append(out, r)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].Created.Equal(out[j].Created) {
			return out[i].Created.Before(out[j].Created)
		}
		return out[i].ID < out[j].ID
	})
	return out, errors.Join(bad...)
}
