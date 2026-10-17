// Package orchestrator decides when work starts and moves it along. It finds
// qualifying tickets, turns them into tasks for the worker, publishes what
// the worker verified, links the pull request on the ticket, and runs review
// rounds until the pull request merges, closes, or goes to a person.
//
// It is a durable state machine over the task table. Each Tick advances
// every record by at most one step, and saves the step before taking the
// next, so a restart resumes where it stopped.
//
// Two rules keep it safe to run unattended:
//   - Nothing the worker writes is taken as a fact about a record. A result
//     moves only the record waiting for that very task, and only once.
//     Publishing re-checks everything else.
//   - Every step that can fail has a limit, after which a person takes over.
//     A message to GitHub or a ticket never holds a record back: it is saved
//     with the record and posted on a later pass, so a crash can post it
//     twice but never loses it.
package orchestrator

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jkjamies/agy-sdlc/internal/flow"
	"github.com/jkjamies/agy-sdlc/internal/notify"
	"github.com/jkjamies/agy-sdlc/internal/publish"
	"github.com/jkjamies/agy-sdlc/internal/queue"
	"github.com/jkjamies/agy-sdlc/internal/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/store"
	"github.com/jkjamies/agy-sdlc/internal/task"
	"github.com/jkjamies/agy-sdlc/internal/tickets"
)

// Table is the task table.
type Table interface {
	Get(id string) (store.Record, bool, error)
	Put(store.Record) error
	List() ([]store.Record, error)
}

// Queue is the hand-off to the worker.
type Queue interface {
	Push(task.Task) error
	Pending(id string) (bool, error)
	Finished(id string) (bool, error)
	Results() ([]queue.Done, []string, error)
	Ack(name string) error
	Cancel(id string) (queue.CancelOutcome, error)
}

// GitHub is what the orchestrator does on GitHub, in the owner's name.
type GitHub interface {
	Publish(ctx context.Context, t task.Task) (flow.Published, error)
	PlanRound(ctx context.Context, repo string, number int) (flow.Plan, error)
	State(ctx context.Context, repo string, number int) (flow.PRState, error)
	HandOff(ctx context.Context, repo string, number int, why string) error
}

// Triage judges whether a ticket is work the agent should take.
type Triage struct {
	Workable bool
	Kind     string // such as "bugfix", "feature", "docs" or "deps"
	Risk     string // "low", "medium" or "high"
	Reason   string
}

// Triager and Planner are the steps a model can take. Without one, every
// ticket is workable and goes to the agent as written.
type Triager interface {
	Triage(ctx context.Context, rec store.Record) (Triage, error)
}

// Planner writes a plan for the change, which the agent gets with the ticket.
type Planner interface {
	Plan(ctx context.Context, rec store.Record) (string, error)
}

// Limits on retries. Past each, a person takes over.
const (
	defaultAttempts  = 3  // dispatches of one task
	stepFailures     = 3  // triage or planning failing in a row
	publishFailures  = 10 // publishing failing in a row; GitHub's outages are usually short
	approvalFailures = 10 // reading the ticket failing in a row while it waits for approval
	maxReplans       = 5  // edits to a ticket that waits for approval, each planned again
	fixFailures      = 3  // failed fix rounds on one pull request head
	postAttempts     = 5  // tries to post one message
	linkAttempts     = 5  // tries to link the pull request on the ticket
)

// clockSkew is how far past the orchestrator's clock a result may say it
// finished and still be counted. The worker usually shares this machine,
// and so its clock.
const clockSkew = time.Hour

// readFailureLimit is how long reading a published pull request may keep
// failing before it goes to a person. A failed read is usually GitHub's
// outage, which passes, so it isn't counted pass by pass as acting is. One
// that fails for a day is likely this pull request's own trouble, such as a
// review too large to read, or a broken record of the publisher's.
const readFailureLimit = 24 * time.Hour

// Orchestrator holds what a tick needs.
type Orchestrator struct {
	Table   Table
	Queue   Queue
	GitHub  GitHub
	Sources func(ctx context.Context) ([]tickets.Source, error)
	Repos   func(name string) (repoconfig.Config, error)
	// Results reads a finished task's result, for what its run used. Nil
	// counts nothing.
	Results func(taskID string) (task.Result, error)
	Triager Triager
	Planner Planner
	// NeedsApproval says whether a planned change waits for the owner's
	// approval before the agent starts. Nil means never.
	NeedsApproval func(store.Record) bool
	// MaxAttempts is how often a new task may be dispatched before a person
	// takes over.
	MaxAttempts int
	Label       string // the trigger label, for the record's history
	Now         func() time.Time
	// PickedUp says so on the ticket when its work starts, with the pull
	// request to follow.
	PickedUp bool
	// Notify tells the owner, on this machine, when a record comes to need
	// them and when a pull request goes ready for review. The agent acts on
	// GitHub in the owner's name, and GitHub doesn't tell people about
	// their own actions. Nil tells no one.
	Notify func(ctx context.Context, n notify.Notice) error
	// AgentModel reads how the model agy runs each task on is chosen, as
	// the task is queued, so a change holds from the next one. Nil chooses
	// by the repo config's model, then task.DefaultModel.
	AgentModel func() (AgentModel, error)
	// Prune clears the files a finished record's tasks left, keeping the
	// record, for records finished PruneAfter ago, once a day. Nil, or
	// PruneAfter 0, never clears any.
	Prune      func(store.Record) error
	PruneAfter time.Duration

	// modelDown is set when a model call fails during a pass; the records
	// still waiting for one wait for the next pass.
	modelDown bool
	// pruned is when the passes last pruned.
	pruned time.Time
}

// idle reports whether a pass has nothing to do for rec: it finished, and
// has no message saved with it left to send, such as the note saying why
// it was declined.
func idle(rec store.Record) bool { return rec.State.Final() && rec.Note == "" && rec.HandOff == "" }

// Tick runs one pass: new tickets in, worker results in, then one step for
// every record that isn't idle. A failure on one record doesn't stop
// the others; every failure is returned together.
func (o *Orchestrator) Tick(ctx context.Context) error {
	var errs []error
	sources, err := o.Sources(ctx)
	if err != nil {
		// Some sources may still have been built; work with those.
		errs = append(errs, fmt.Errorf("ticket sources: %w", err))
	}
	if err := o.intake(ctx, sources); err != nil {
		errs = append(errs, err)
	}
	if err := o.collect(ctx); err != nil {
		errs = append(errs, err)
	}
	recs, err := o.Table.List()
	if err != nil {
		errs = append(errs, err)
	}
	// Steps that call a model go last, so a slow or hung model holds
	// nothing else up, and after one model call fails the rest wait.
	o.modelDown = false
	sort.SliceStable(recs, func(i, j int) bool { return !o.usesModel(recs[i]) && o.usesModel(recs[j]) })
	for i := range recs {
		if idle(recs[i]) || ctx.Err() != nil {
			continue
		}
		if err := o.advance(ctx, &recs[i], sources); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", recs[i].ID, err))
		}
	}
	if err := o.prune(recs); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

var (
	plainID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	unsafe  = regexp.MustCompile(`[^A-Za-z0-9._-]+`)
)

// RecordID names the record for a ticket. A key that is already a safe name,
// such as a Jira key, is used as it is. Any other key, such as a GitHub
// issue's owner/repo#number, becomes a readable prefix plus a hash of the
// whole key, so two keys that read alike can never share a record.
func RecordID(t tickets.Ticket) string {
	if plainID.MatchString(t.Key) {
		return t.Key
	}
	sum := sha256.Sum256([]byte(t.Key))
	prefix := unsafe.ReplaceAllString(t.Key, "-")
	if len(prefix) > 40 {
		prefix = prefix[:40]
	}
	if prefix == "" || prefix[0] == '-' || prefix[0] == '.' || prefix[0] == '_' {
		prefix = "t" + prefix
	}
	return prefix + "-" + hex.EncodeToString(sum[:6])
}

// intake records every qualifying ticket that has no record yet. A source
// that fails part way still contributes what it found.
func (o *Orchestrator) intake(ctx context.Context, sources []tickets.Source) error {
	var errs []error
	for _, src := range sources {
		found, err := src.Find(ctx)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", src.Name(), err))
		}
		for _, t := range found {
			id := RecordID(t)
			if _, ok, err := o.Table.Get(id); err != nil || ok {
				if err != nil {
					errs = append(errs, err)
				}
				continue
			}
			now := o.Now()
			rec := store.Record{ID: id, Source: src.Name(), Ticket: t, Created: now}
			rec.Move(store.Found, fmt.Sprintf("assigned to the owner and labeled %s", o.Label), now)
			if err := o.Table.Put(rec); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

// collect applies the worker's results. A result moves a record only when
// the record is waiting for that very task: a stale result, a forged one,
// or one already applied is dropped. So applying a result twice is safe.
func (o *Orchestrator) collect(ctx context.Context) error {
	results, names, err := o.Queue.Results()
	if err != nil {
		return err
	}
	recs, err := o.Table.List()
	if err != nil && len(recs) == 0 {
		return err
	}
	var errs []error
	for i, r := range results {
		rec := waiting(recs, r.TaskID)
		// A report the record already took, on a pass that saved it but
		// couldn't acknowledge the report, is acknowledged and nothing more:
		// a retry reuses its task's ID, so the record still waits for it.
		if rec == nil || rec.Applied == names[i] {
			if err := o.Queue.Ack(names[i]); err != nil {
				errs = append(errs, err)
			}
			continue
		}
		before := *rec
		if err := o.apply(rec, r); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", rec.ID, err))
			continue
		}
		rec.Applied = names[i]
		if err := o.Table.Put(*rec); err != nil {
			// Not saved, so not acknowledged: the next pass applies it to
			// the record as it was.
			errs = append(errs, err)
			continue
		}
		if err := o.tell(ctx, before, *rec); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", rec.ID, err))
		}
		if err := o.Queue.Ack(names[i]); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// waiting finds the record waiting for task id's result, if any.
func waiting(recs []store.Record, id string) *store.Record {
	if id == "" {
		return nil
	}
	for i := range recs {
		r := &recs[i]
		if r.Task.ID != id {
			continue
		}
		if (r.State == store.Queued && r.Task.Kind == task.KindNew) || (r.State == store.Fixing && r.Task.Kind == task.KindResolve) {
			return r
		}
	}
	return nil
}

// apply moves a record on from the worker's result. It only changes the
// record: messages it needs are saved with it and posted later.
func (o *Orchestrator) apply(rec *store.Record, r queue.Done) error {
	o.count(rec, r)
	now := o.Now()
	fix := rec.Task.Kind == task.KindResolve
	switch r.Outcome {
	case task.ReadyForPR, task.Unreviewed:
		// An unreviewed change goes up too, as a draft for the owner: its
		// checks passed, and only the review didn't happen.
		rec.Failures = 0
		rec.Move(store.Verified, "the worker verified the change: "+r.Reason, now)
	case task.NeedsHuman:
		if fix {
			// Publishing a fix round that needs a person hands the pull
			// request to the owner, with the agent's notes.
			rec.Move(store.Verified, "the fix round needs a person: "+r.Reason, now)
			return nil
		}
		o.queueNote(rec, "The agent needs a person to take this ticket further.", r.Reason)
		rec.Move(store.Waiting, "the change needs a person: "+r.Reason, now)
	case task.Failed:
		if fix {
			return o.failFix(rec, "the fix round failed: "+r.Reason)
		}
		if rec.Attempts < o.maxAttempts() {
			return o.dispatch(rec, store.Queued, fmt.Sprintf("attempt %d failed (%s); trying again", rec.Attempts, r.Reason))
		}
		o.queueNote(rec, fmt.Sprintf("The agent failed %d times and stopped.", rec.Attempts), r.Reason)
		rec.Move(store.Waiting, fmt.Sprintf("failed %d times: %s", rec.Attempts, r.Reason), now)
	case task.Cancelled:
		// The owner's word, not a failure: nothing counts against it.
		if fix {
			// A fix round would be planned again on the next pass, so the
			// pull request goes to the owner, whose review starts it again.
			round := 0
			if rec.Task.PR != nil {
				round = rec.Task.PR.Round
			}
			rec.HandOff = fmt.Sprintf("The owner cancelled fix round %d.", round)
			rec.PostAttempts = 0
			rec.Move(store.Waiting, rec.HandOff, now)
			return nil
		}
		// Its reason says when: before it ran, or while it ran.
		rec.Move(store.Waiting, r.Reason, now)
	default:
		return fmt.Errorf("unknown outcome %q", r.Outcome)
	}
	return nil
}

// count adds what a finished run used to its record, as the run's result
// reports it. The result is the worker's, so it is only a claim, but each
// run's own budget held regardless.
//   - A result that can't be read, or names another task, counts nothing.
//   - One no newer than the last counted was left by an earlier run, as by
//     one that failed before it cleared its outputs, and counts nothing.
//   - One that says it finished well after now, by a clock that is wrong or
//     a claim that is forged, counts nothing: counted, it would leave every
//     later result uncounted.
//   - A claim is cut to what a run can spend: its token budget and a round
//     past it, which twice the budget covers, and its reviews. So a forged
//     one can't wrap the sums or stop a ticket in one go.
//
// The record keeps the run too, for the page: its model, and its tokens by
// kind, cut alike.
func (o *Orchestrator) count(rec *store.Record, r queue.Done) {
	if o.Results == nil {
		return
	}
	res, err := o.Results(r.TaskID)
	if err != nil || res.TaskID != r.TaskID || !res.FinishedAt.After(rec.CountedAt) || res.FinishedAt.After(o.Now().Add(clockSkew)) {
		return
	}
	rec.CountedAt = res.FinishedAt
	b := rec.Task.Budget
	rec.Tokens += min(max(res.TotalTokens, 0), 2*b.Tokens())
	rec.Reviews += min(max(res.ReviewsUsed, 0), b.Reviews())
	run := runOf(res, b)
	run.Why = rec.ModelWhy
	rec.AddRun(run)
}

// runOf is what a record keeps of a result. Each kind of token is cut to
// what a run can spend, as count cuts its total, and cache reads, which
// come to many times the rest, to a hundred times that; the model's names
// are cut to a line.
// maxRunSeconds bounds each time a result claims for a run: a day.
const maxRunSeconds = 24 * 60 * 60

// seconds is a time a result claims, in seconds, within maxRunSeconds.
func seconds(s float64) float64 {
	if math.IsNaN(s) || s < 0 {
		return 0
	}
	return min(s, maxRunSeconds)
}

func runOf(res task.Result, b task.Budget) store.Run {
	spend := 2 * b.Tokens()
	var u task.Usage
	rounds := res.Rounds[:min(len(res.Rounds), b.FixRounds()+1)]
	for _, r := range rounds {
		u.Input += min(max(r.Usage.Input, 0), spend)
		u.Output += min(max(r.Usage.Output, 0), spend)
		u.Thinking += min(max(r.Usage.Thinking, 0), spend)
		u.CacheRead += min(max(r.Usage.CacheRead, 0), 100*spend)
	}
	u.Input, u.Output, u.Thinking, u.CacheRead = min(u.Input, spend), min(u.Output, spend), min(u.Thinking, spend), min(u.CacheRead, 100*spend)
	run := store.Run{TaskID: res.TaskID, FinishedAt: res.FinishedAt, Outcome: cut(string(res.Outcome), 40), Rounds: len(rounds),
		Usage: u, Reviews: min(max(res.ReviewsUsed, 0), b.Reviews())}
	// How long each part ran, by the result's word, each bounded so a
	// result can't claim more than a day of it.
	for _, r := range rounds {
		run.AgentSeconds += seconds(r.AgentSeconds)
		for _, c := range r.Checks {
			run.CheckSeconds += seconds(c.Seconds)
		}
		if r.Review != nil {
			run.ReviewSeconds += seconds(r.Review.Seconds)
		}
	}
	run.AgentSeconds, run.CheckSeconds, run.ReviewSeconds = seconds(run.AgentSeconds), seconds(run.CheckSeconds), seconds(run.ReviewSeconds)
	if m := res.Model; m != nil {
		run.Model = task.Model{ID: cut(m.ID, 100), Label: cut(m.Label, 100), Effort: cut(m.Effort, 40)}
	}
	return run
}

// cut is s cut to n characters.
func cut(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

// overSpent says why a record's ticket may not start another run in its
// repo, configured as cfg, or "".
func overSpent(rec *store.Record, cfg repoconfig.Config) string {
	if rec.Tokens < cfg.Spend.Tokens() && rec.Reviews < cfg.Spend.Reviews() {
		return ""
	}
	return fmt.Sprintf("its runs used %d tokens and %d CodeRabbit reviews, and the repo allows a ticket %d and %d",
		rec.Tokens, rec.Reviews, cfg.Spend.Tokens(), cfg.Spend.Reviews())
}

// failFix counts a failed fix round on the pull request's current head, and
// after too many hands the pull request off. Planning the round again is
// otherwise what the next pass does.
func (o *Orchestrator) failFix(rec *store.Record, why string) error {
	head := ""
	if rec.Task.PR != nil {
		head = rec.Task.PR.HeadSHA
	}
	if rec.FixHead != head {
		rec.FixHead, rec.FixFailures = head, 0
	}
	rec.FixFailures++
	now := o.Now()
	if rec.FixFailures >= fixFailures {
		round := 0
		if rec.Task.PR != nil {
			round = rec.Task.PR.Round
		}
		rec.HandOff = fmt.Sprintf("Fix round %d failed %d times. The last failure: %s", round, rec.FixFailures, why)
		rec.PostAttempts = 0
		rec.Move(store.Waiting, rec.HandOff, now)
		return nil
	}
	rec.Move(store.Published, why+"; planning the round again", now)
	return nil
}

// advance takes one step for a record, and saves it if anything changed.
func (o *Orchestrator) advance(ctx context.Context, rec *store.Record, sources []tickets.Source) error {
	before := *rec
	var errs []error
	if err := o.post(ctx, rec, sources); err != nil {
		errs = append(errs, err)
	}
	if err := o.step(ctx, rec, sources); err != nil {
		errs = append(errs, err)
	}
	// A message the step just saved goes out now rather than next pass.
	if rec.PostAttempts == 0 {
		if err := o.post(ctx, rec, sources); err != nil {
			errs = append(errs, err)
		}
	}
	if changed(before, *rec) {
		if err := o.Table.Put(*rec); err != nil {
			errs = append(errs, err)
		}
	}
	if err := o.tell(ctx, before, *rec); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// tell lets the owner know when a step leaves a record needing them:
// handed to them, or waiting for their approval.
func (o *Orchestrator) tell(ctx context.Context, before, after store.Record) error {
	if after.State == before.State {
		return nil
	}
	switch after.State {
	case store.Waiting:
		return o.notify(ctx, after, "needs you", after.Reason)
	case store.Approval:
		return o.notify(ctx, after, "waits for your approval", after.Reason)
	}
	return nil
}

// notify tells the owner what became of a record's ticket, named by its
// key. A click opens the pull request, or the ticket before there is one,
// and a later notice about the record replaces this one.
func (o *Orchestrator) notify(ctx context.Context, rec store.Record, what, message string) error {
	if o.Notify == nil {
		return nil
	}
	name := rec.Ticket.Key
	if name == "" {
		name = rec.ID
	}
	link := rec.PRURL
	if link == "" {
		link = rec.Ticket.URL
	}
	return o.Notify(ctx, notify.Notice{Subtitle: name + " " + what, Message: message, Link: link, Group: rec.ID})
}

func changed(a, b store.Record) bool {
	return len(a.History) != len(b.History) || a.Linked != b.Linked || a.Note != b.Note || a.HandOff != b.HandOff ||
		a.PostAttempts != b.PostAttempts || a.LinkAttempts != b.LinkAttempts || a.Failures != b.Failures ||
		a.Attempts != b.Attempts || a.PR != b.PR || a.Plan != b.Plan || !a.AskedAt.Equal(b.AskedAt) ||
		a.ApprovedLocally != b.ApprovedLocally || a.Replans != b.Replans || a.Tokens != b.Tokens || a.Reviews != b.Reviews ||
		!a.ReadFailingSince.Equal(b.ReadFailingSince)
}

// usesModel reports whether a record's next step calls a model.
func (o *Orchestrator) usesModel(r store.Record) bool {
	return (r.State == store.Found && o.Triager != nil) || (r.State == store.Triaged && o.Planner != nil)
}

// post sends the messages saved with a record. Each gets a few tries, and is
// then dropped with a note in the record's history: a message that can't be
// posted must not hold the work back.
func (o *Orchestrator) post(ctx context.Context, rec *store.Record, sources []tickets.Source) error {
	if rec.Note == "" && rec.HandOff == "" {
		return nil
	}
	var err error
	if rec.Note != "" {
		if err = o.comment(ctx, rec, sources, rec.Note); err == nil {
			rec.Note = ""
		}
	}
	if rec.HandOff != "" && err == nil {
		if rec.PR == 0 {
			rec.HandOff = ""
		} else if err = o.GitHub.HandOff(ctx, rec.Ticket.Repo, rec.PR, rec.HandOff); err == nil {
			rec.HandOff = ""
		}
	}
	if err == nil {
		rec.PostAttempts = 0
		return nil
	}
	rec.PostAttempts++
	if rec.PostAttempts >= postAttempts {
		rec.Note, rec.HandOff, rec.PostAttempts = "", "", 0
		rec.Move(rec.State, fmt.Sprintf("gave up posting a message after %d tries: %v", postAttempts, err), o.Now())
	}
	return fmt.Errorf("post a message: %w", err)
}

func (o *Orchestrator) step(ctx context.Context, rec *store.Record, sources []tickets.Source) error {
	now := o.Now()
	switch rec.State {
	case store.Found:
		if o.Triager != nil && o.modelDown {
			return nil
		}
		t, ok, err := o.reread(ctx, rec, sources)
		if err != nil {
			return err
		}
		if !ok {
			rec.Move(store.Closed, "the ticket no longer qualifies", now)
			return nil
		}
		rec.Ticket = t
		if t.Repo == "" {
			// A ticket in a project of several repos that names none of them,
			// or more than one, waits for the owner to name one: the agent
			// never guesses which repo a change belongs in.
			o.queueNote(rec, t.Unrouted+" Once it names one, the agent takes it up on the next pass.", "")
			rec.Move(store.Waiting, t.Unrouted, now)
			return nil
		}
		tr := Triage{Workable: true, Kind: "change", Risk: "unknown", Reason: "no triage model is configured"}
		if o.Triager != nil {
			if tr, err = o.Triager.Triage(ctx, *rec); err != nil {
				o.modelDown = true
				return o.stepFailed(rec, "triage", stepFailures, err)
			}
		}
		rec.Failures = 0
		if !tr.Workable {
			o.queueNote(rec, "The agent won't take this ticket.", tr.Reason)
			rec.Move(store.Declined, "triage: "+tr.Reason, now)
			return nil
		}
		rec.Kind, rec.Risk = tr.Kind, tr.Risk
		rec.Move(store.Triaged, "triage: "+tr.Reason, now)

	case store.Triaged:
		if o.Planner != nil {
			if o.modelDown {
				return nil
			}
			plan, err := o.Planner.Plan(ctx, *rec)
			if err != nil {
				o.modelDown = true
				return o.stepFailed(rec, "planning", stepFailures, err)
			}
			rec.Plan = plan
		}
		rec.Failures = 0
		rec.Move(store.Planned, "planned", now)

	case store.Planned:
		if o.NeedsApproval != nil && o.NeedsApproval(*rec) {
			rec.AskedAt, rec.ApprovedLocally = time.Time{}, false
			rec.Move(store.Approval, fmt.Sprintf("%s work at %s risk needs the owner's approval", rec.Kind, rec.Risk), now)
			return o.ask(ctx, rec, sources)
		}
		return o.start(rec, "handed to the worker")

	case store.Approval:
		return o.approval(ctx, rec, sources)

	case store.Queued, store.Fixing:
		// The worker's result arrives through collect. A task that is neither
		// queued nor finished was lost, and goes back in, within its limit.
		// A result that arrived since collect ran is the next pass's.
		pending, err := o.Queue.Pending(rec.Task.ID)
		if err != nil || pending {
			return err
		}
		if finished, err := o.Queue.Finished(rec.Task.ID); err != nil || finished {
			return err
		}
		if rec.State == store.Fixing {
			return o.failFix(rec, "the fix round left the queue without a result")
		}
		if rec.Attempts >= o.maxAttempts() {
			o.queueNote(rec, fmt.Sprintf("The agent's task was lost %d times, and it stopped.", rec.Attempts), "")
			rec.Move(store.Waiting, fmt.Sprintf("the task left the queue without a result %d times", rec.Attempts), now)
			return nil
		}
		return o.dispatch(rec, store.Queued, "the task left the queue without a result; queued again")

	case store.Verified:
		p, err := o.GitHub.Publish(ctx, rec.Task)
		if errors.Is(err, flow.ErrAlreadyPublished) {
			err = nil // a pass that published, then stopped before saving the record
		}
		if rec.Task.Kind == task.KindNew && p.PR != 0 {
			// Kept even when a later step failed: the pull request is open,
			// so a handoff goes on it, and a retry can't start the ticket
			// over beside it.
			rec.PR, rec.PRURL = p.PR, p.URL
		}
		if err != nil && rec.Task.Kind == task.KindResolve && errors.Is(err, publish.ErrBranchMoved) {
			// Someone pushed to the branch, updated it or deleted it while
			// the round ran, so its fix was made on a head the branch no
			// longer has. Nothing went up, and a retry would be refused the
			// same way. So the pull request is read again: a round is
			// planned on the head it has now, or, with its branch deleted,
			// GitHub has closed it and so is the record. It isn't counted as
			// a failure, since nothing failed; the ticket's spend cap still
			// bounds the runs.
			rec.Failures = 0
			rec.Move(store.Published, "the branch changed while the fix round ran, so nothing was pushed, and the pull request is read again: "+err.Error(), now)
			return nil
		}
		if err != nil {
			return o.stepFailed(rec, "publishing", publishFailures, err)
		}
		rec.Failures = 0
		if p.HandedOff {
			why := "handed to the owner on the pull request"
			if p.Unreviewed != "" {
				why = "handed to the owner on the pull request, which no CodeRabbit review covers: " + p.Unreviewed
			}
			rec.Move(store.Waiting, why, now)
			// An unreviewed change's pull request is new, so it is linked at
			// once, as any is; a fix round's was linked when it opened.
			return o.link(ctx, rec, sources)
		}
		why := fmt.Sprintf("pushed %s", p.Commit)
		if p.Commit == "" {
			// A fix round that answered its threads without a change.
			why = "answered the review threads without a change"
		}
		rec.Move(store.Published, why, now)
		// Link at once, as a courtesy; a failure is retried later and holds
		// nothing back.
		return o.link(ctx, rec, sources)

	case store.Published, store.Waiting:
		if rec.PR == 0 {
			return o.revisit(ctx, rec, sources)
		}
		// Linking is a courtesy: GitHub links the pull request through
		// "Closes" anyway. It never holds the review loop back.
		linkErr := o.link(ctx, rec, sources)
		state, err := o.GitHub.State(ctx, rec.Ticket.Repo, rec.PR)
		if err != nil {
			return errors.Join(linkErr, o.readFailed(rec, err))
		}
		switch state {
		case flow.PRMerged:
			rec.Move(store.Merged, "the pull request merged", now)
			return linkErr
		case flow.PRClosed:
			rec.Move(store.Closed, "the pull request closed without merging", now)
			return linkErr
		}
		if rec.HandOff != "" {
			return linkErr // the handoff goes out first
		}
		plan, err := o.GitHub.PlanRound(ctx, rec.Ticket.Repo, rec.PR)
		if err != nil {
			err = fmt.Errorf("plan a fix round: %w", err)
			if !errors.Is(err, flow.ErrActing) {
				return errors.Join(linkErr, o.readFailed(rec, err))
			}
			// The pull request was read; acting on its review failed.
			rec.ReadFailingSince = time.Time{}
			if rec.State == store.Published {
				// Acting on the review, such as making a draft ready, that
				// keeps failing goes to a person, as publishing does. A
				// record waiting for a person is already there.
				err = o.stepFailed(rec, "acting on the review", publishFailures, err)
			}
			return errors.Join(linkErr, err)
		}
		rec.Failures, rec.ReadFailingSince = 0, time.Time{}
		switch {
		case plan.Task != nil:
			if rec.State == store.Waiting {
				// The owner's review restarted it: earlier failures don't count.
				rec.FixFailures = 0
			}
			if plan.Decision.Unlabel {
				// The owner reviewed since the cap label went on, after a
				// handoff such as the spend cap's: the spend starts again.
				// Taking the label off alone doesn't.
				rec.Tokens, rec.Reviews = 0, 0
			}
			rec.Task, rec.Attempts = *plan.Task, 0
			return errors.Join(linkErr, o.dispatch(rec, store.Fixing, fmt.Sprintf("fix round %d: %s", plan.Task.PR.Round, plan.Reason)))
		case plan.HandedOff && rec.State != store.Waiting:
			rec.Move(store.Waiting, plan.Reason, now)
		case plan.Promoted:
			// The draft is ready for review, and its reviewers are asked.
			rec.Move(rec.State, plan.Reason, now)
			return errors.Join(linkErr, o.notify(ctx, *rec, "is ready for review", strings.TrimPrefix(plan.Reason, "ready for review: ")))
		case plan.Asked, plan.Updated:
			// CodeRabbit was asked to review the draft, or GitHub to update
			// the branch with its base.
			rec.Move(rec.State, plan.Reason, now)
		}
		return linkErr
	}
	return nil
}

// readFailed notes that reading a published pull request failed, and hands
// the pull request to a person once reads have failed for readFailureLimit
// with none that worked between. A record already waiting for a person
// isn't counted.
func (o *Orchestrator) readFailed(rec *store.Record, err error) error {
	if rec.State != store.Published {
		return err
	}
	now := o.Now()
	if rec.ReadFailingSince.IsZero() {
		rec.ReadFailingSince = now
		return err
	}
	if now.Sub(rec.ReadFailingSince) < readFailureLimit {
		return err
	}
	why := fmt.Sprintf("Reading the pull request has failed since %s, on every pass: %v",
		rec.ReadFailingSince.UTC().Format(time.RFC3339), err)
	rec.ReadFailingSince = time.Time{}
	rec.HandOff, rec.PostAttempts = why, 0
	rec.Move(store.Waiting, why, now)
	return err
}

// stepFailed counts a step's failure, and after limit failures in a row
// hands the record to a person.
func (o *Orchestrator) stepFailed(rec *store.Record, step string, limit int, err error) error {
	rec.Failures++
	if rec.Failures < limit {
		return fmt.Errorf("%s: %w", step, err)
	}
	why := fmt.Sprintf("%s failed %d times: %v", step, rec.Failures, err)
	rec.Failures = 0
	if rec.PR != 0 {
		rec.HandOff = why
	} else {
		o.queueNote(rec, fmt.Sprintf("The agent stopped: %s failed %d times.", step, limit), err.Error())
	}
	rec.Move(store.Waiting, why, o.Now())
	return fmt.Errorf("%s: %w", step, err)
}

// approval moves a record that waits for the owner's approval. Every pass
// reads the ticket again: a ticket that stops qualifying closes the record,
// and an edit sends it back through triage and planning, so the work that
// starts is always the ticket as the owner last saw it, with the plan the
// request showed. Then it looks for the approval: a new /approve comment
// from the owner, made after the request, or an approval on this machine,
// at the command line or on the page.
func (o *Orchestrator) approval(ctx context.Context, rec *store.Record, sources []tickets.Source) error {
	now := o.Now()
	t, ok, err := o.reread(ctx, rec, sources)
	if err != nil {
		return o.stepFailed(rec, "checking for approval", approvalFailures, err)
	}
	if !ok {
		rec.Move(store.Closed, "the ticket no longer qualifies", now)
		return nil
	}
	if t.Title != rec.Ticket.Title || t.Body != rec.Ticket.Body || t.Repo != rec.Ticket.Repo {
		// Whatever was approved, it wasn't this: another ticket, or the same
		// one in another repo.
		rec.Failures, rec.ApprovedLocally = 0, false
		rec.Replans++
		if rec.Replans > maxReplans {
			o.queueNote(rec, fmt.Sprintf("The ticket changed %d times while the agent waited for approval, so it stopped. The owner can start it again with retry.", maxReplans), "")
			rec.Move(store.Waiting, fmt.Sprintf("the ticket changed %d times while it waited for approval", maxReplans), now)
			return nil
		}
		rec.Move(store.Found, "the ticket changed while it waited for approval; triage and planning again", now)
		return nil
	}
	if rec.AskedAt.IsZero() {
		return o.ask(ctx, rec, sources)
	}
	approved := rec.ApprovedLocally
	if !approved {
		if approved, err = o.approvedOnTicket(ctx, rec, sources); err != nil {
			return o.stepFailed(rec, "checking for approval", approvalFailures, err)
		}
	}
	rec.Failures = 0
	if !approved {
		return nil
	}
	rec.ApprovedLocally = false
	return o.start(rec, "approved by the owner; handed to the worker")
}

// Approval requests. Each says how to approve, since only an exact,
// unedited /approve from the owner counts.
const (
	askWithPlan = "The agent has a plan for this ticket, below, and waits for the owner's approval. To start it, add a new comment that says only /approve. If the ticket changes first, the agent plans again and asks again."
	askNoPlan   = "The agent waits for the owner's approval to start on this ticket, working from the ticket as written. To start it, add a new comment that says only /approve. If the ticket changes first, the agent asks again."
	askDropped  = "The agent's plan for this ticket can't be shown here, because it is too long or looks like it holds a credential, so the agent will work from the ticket alone. It waits for the owner's approval: to start it, add a new comment that says only /approve. If the ticket changes first, the agent plans again and asks again."
)

// ask posts the approval request. The plan it quotes is exactly the plan
// the agent gets: one that can't be shown whole is dropped, and the agent
// works from the ticket alone. The request's time is the ticket system's
// own, so the owner's approval is compared on one clock.
func (o *Orchestrator) ask(ctx context.Context, rec *store.Record, sources []tickets.Source) error {
	lead, dropped := askWithPlan, false
	if strings.TrimSpace(rec.Plan) == "" {
		lead = askNoPlan
	}
	note, ok := publish.PlanNote(lead, rec.Plan)
	if !ok {
		dropped = true
		note, _ = publish.PlanNote(askDropped, "")
	}
	src, err := find(sources, rec.Source)
	if err == nil {
		err = publish.CheckOutgoing(note)
	}
	var at time.Time
	if err == nil {
		at, err = src.Comment(ctx, rec.Ticket.Key, note)
	}
	if err != nil {
		return o.stepFailed(rec, "asking for approval", postAttempts, err)
	}
	if at.IsZero() {
		// The system didn't say when; this clock is the next best.
		at = o.Now()
	}
	rec.Failures, rec.AskedAt = 0, at
	why := "asked the owner to approve the plan"
	if dropped {
		rec.Plan = ""
		why = "asked the owner to approve; the plan couldn't be shown, so it was dropped"
	}
	rec.Move(store.Approval, why, o.Now())
	return nil
}

// approvedOnTicket reports whether the owner approved on the ticket after
// the request. Only the owner's own comment counts, and only one that says
// /approve and nothing else: a quote of it, an example in code, or a
// comment someone else edited doesn't.
func (o *Orchestrator) approvedOnTicket(ctx context.Context, rec *store.Record, sources []tickets.Source) (bool, error) {
	src, err := find(sources, rec.Source)
	if err != nil {
		return false, err
	}
	remarks, err := src.Comments(ctx, rec.Ticket.Key, rec.AskedAt)
	if err != nil {
		return false, err
	}
	for _, r := range remarks {
		if r.ByOwner && r.Created.After(rec.AskedAt) && isApproval(r.Body) {
			return true, nil
		}
	}
	return false, nil
}

// isApproval reports whether a comment says /approve and nothing else.
// Leading spaces aren't trimmed: four of them make code in markdown.
func isApproval(body string) bool {
	body = strings.TrimRight(strings.TrimLeft(body, "\r\n"), " \t\r\n")
	return strings.EqualFold(body, "/approve")
}

// Approve approves a record's plan at the owner's word, on this machine, at
// the command line or on the page, as a /approve comment would. It needs the request posted, since the
// request settles which plan the agent gets. The next pass starts the work
// after the usual checks: the ticket still qualifies and hasn't changed.
func (o *Orchestrator) Approve(id string) (store.Record, error) {
	rec, ok, err := o.Table.Get(id)
	if err != nil {
		return store.Record{}, err
	}
	if !ok {
		return store.Record{}, fmt.Errorf("no record %s", id)
	}
	if rec.State != store.Approval {
		return store.Record{}, fmt.Errorf("%s is %s; only a record waiting for approval can be approved", id, rec.State)
	}
	if rec.AskedAt.IsZero() {
		return store.Record{}, fmt.Errorf("%s hasn't posted its request for approval yet; approve after it has", id)
	}
	rec.ApprovedLocally = true
	rec.Move(store.Approval, "approved by the owner on this machine", o.Now())
	return rec, o.Table.Put(rec)
}

// start turns a ready record into a task for the worker.
func (o *Orchestrator) start(rec *store.Record, why string) error {
	cfg, err := o.Repos(rec.Ticket.Repo)
	if err != nil {
		return err
	}
	rec.Task = task.Task{
		ID: rec.ID, Kind: task.KindNew, Repo: cfg.Name, BaseRef: cfg.BaseBranch,
		Ticket: task.Ticket{Source: rec.Ticket.Source, Key: rec.Ticket.Key, URL: rec.Ticket.URL,
			Title: rec.Ticket.Title, Body: rec.Ticket.Body},
		Plan:   rec.Plan,
		Budget: cfg.Budget,
		Issued: o.Now(),
	}
	rec.Task.ApplyDefaults()
	if err := rec.Task.Validate(); err != nil {
		return fmt.Errorf("task: %w", err)
	}
	rec.Attempts = 0
	again := slices.ContainsFunc(rec.History, func(e store.Event) bool { return e.To == store.Queued })
	if err := o.dispatch(rec, store.Queued, why); err != nil {
		return err
	}
	// A note already waiting, such as why a run stopped before, is kept,
	// and this one isn't posted: a record holds one note, and this one
	// isn't worth losing that for.
	if o.PickedUp && rec.State == store.Queued && rec.Note == "" {
		lead := "The agent picked this up. Its pull request will be linked here once its change passes the repo's checks and review."
		if again {
			lead = "The agent picked this up again, from the start."
		}
		o.queueNote(rec, lead, "")
	}
	return nil
}

// dispatch queues the record's task, unless it is already queued.
func (o *Orchestrator) dispatch(rec *store.Record, to store.State, why string) error {
	pending, err := o.Queue.Pending(rec.Task.ID)
	if err != nil {
		return err
	}
	if !pending {
		cfg, err := o.Repos(rec.Ticket.Repo)
		if err != nil {
			return err
		}
		// A new run is the point the ticket's spend cap bounds.
		if over := overSpent(rec, cfg); over != "" {
			why := "The ticket's spend cap is reached: " + over + "."
			rec.PostAttempts = 0
			if rec.PR != 0 {
				rec.HandOff = why
			} else {
				o.queueNote(rec, "The agent stopped: this ticket's spend cap is reached.", over)
			}
			rec.Move(store.Waiting, why, o.Now())
			return nil
		}
		// The model is chosen as the task is queued, so a pick or a rule
		// changed since holds from this run on, fix rounds too.
		var m AgentModel
		if o.AgentModel != nil {
			if m, err = o.AgentModel(); err != nil {
				return fmt.Errorf("read how models are chosen: %w", err)
			}
		}
		rec.Task.Budget.Model, rec.ModelWhy = m.choose(*rec, cfg)
		if err := o.Queue.Push(rec.Task); err != nil {
			return err
		}
		rec.Attempts++
	}
	rec.Move(to, why, o.Now())
	return nil
}

// revisit looks again at a ticket whose work stopped before a pull request,
// and closes the record once the ticket no longer qualifies. Work restarts
// only through Retry: a ticket's update time can't tell the owner's edit
// from the agent's own comment, and restarting on it could loop. The one
// exception is a ticket stopped because it named no single repo, which
// goes on once it names one: its labels and components decide that, the
// agent's own note changes neither, and so it can't loop.
func (o *Orchestrator) revisit(ctx context.Context, rec *store.Record, sources []tickets.Source) error {
	t, ok, err := o.reread(ctx, rec, sources)
	if err != nil {
		return err
	}
	if !ok {
		rec.Move(store.Closed, "the ticket no longer qualifies", o.Now())
		return nil
	}
	if rec.Ticket.Repo == "" && t.Repo != "" {
		rec.Ticket = t
		rec.Move(store.Found, "the ticket now names its repo, "+t.Repo, o.Now())
	}
	return nil
}

// Retry starts a stopped record over from the ticket, at the owner's word.
func (o *Orchestrator) Retry(id string) error {
	rec, ok, err := o.Table.Get(id)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("no record %s", id)
	}
	if rec.State != store.Waiting && rec.State != store.Declined {
		return fmt.Errorf("%s is %s; only a record waiting for a person or declined can be retried", id, rec.State)
	}
	if rec.PR != 0 {
		return fmt.Errorf("%s has pull request #%d; review it to start a fix round instead", id, rec.PR)
	}
	rec.Attempts, rec.Failures, rec.Replans, rec.Tokens, rec.Reviews = 0, 0, 0, 0, 0
	rec.Move(store.Found, "retried by the owner", o.Now())
	return o.Table.Put(rec)
}

var prURL = regexp.MustCompile(`^https://github\.com/[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+/pull/[0-9]+$`)

// link records the pull request on the ticket, with a few tries. Only a
// plain pull request URL is linked, and the title, the one piece of ticket
// text involved, is defused and scanned like everything else posted.
func (o *Orchestrator) link(ctx context.Context, rec *store.Record, sources []tickets.Source) error {
	if rec.Linked || rec.PRURL == "" || rec.LinkAttempts >= linkAttempts {
		return nil
	}
	if !prURL.MatchString(rec.PRURL) {
		rec.LinkAttempts = linkAttempts
		return fmt.Errorf("not linking %q, which isn't a pull request URL", rec.PRURL)
	}
	src, err := find(sources, rec.Source)
	if err != nil {
		return err
	}
	title := publish.Title(task.Task{Ticket: task.Ticket{Key: rec.Ticket.Key, Title: rec.Ticket.Title}})
	if err := publish.CheckOutgoing(title); err != nil {
		rec.LinkAttempts = linkAttempts
		return err
	}
	if err := src.Link(ctx, rec.Ticket.Key, title, rec.PRURL); err != nil {
		rec.LinkAttempts++
		return fmt.Errorf("link the pull request: %w", err)
	}
	rec.Linked = true
	return nil
}

// queueNote saves a comment for the ticket, to post on this or a later pass.
func (o *Orchestrator) queueNote(rec *store.Record, lead, reason string) {
	rec.Note = publish.TicketNote(lead, reason)
	rec.PostAttempts = 0
}

// comment posts text on the ticket, defused and scanned.
func (o *Orchestrator) comment(ctx context.Context, rec *store.Record, sources []tickets.Source, text string) error {
	src, err := find(sources, rec.Source)
	if err != nil {
		return err
	}
	if err := publish.CheckOutgoing(text); err != nil {
		return err
	}
	_, err = src.Comment(ctx, rec.Ticket.Key, text)
	return err
}

func (o *Orchestrator) reread(ctx context.Context, rec *store.Record, sources []tickets.Source) (tickets.Ticket, bool, error) {
	src, err := find(sources, rec.Source)
	if err != nil {
		return tickets.Ticket{}, false, err
	}
	return src.Get(ctx, rec.Ticket.Key)
}

func find(sources []tickets.Source, name string) (tickets.Source, error) {
	for _, s := range sources {
		if s.Name() == name {
			return s, nil
		}
	}
	return nil, fmt.Errorf("no ticket source named %s this pass", name)
}

func (o *Orchestrator) maxAttempts() int {
	if o.MaxAttempts > 0 {
		return o.MaxAttempts
	}
	return defaultAttempts
}
