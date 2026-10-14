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
	"regexp"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/flow"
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
}

// GitHub is what the orchestrator does on GitHub, through the App.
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
	defaultAttempts = 3  // dispatches of one task
	stepFailures    = 3  // triage or planning failing in a row
	publishFailures = 10 // publishing failing in a row; GitHub's outages are usually short
	fixFailures     = 3  // failed fix rounds on one pull request head
	postAttempts    = 5  // tries to post one message
	linkAttempts    = 5  // tries to link the pull request on the ticket
)

// Orchestrator holds what a tick needs.
type Orchestrator struct {
	Table   Table
	Queue   Queue
	GitHub  GitHub
	Sources func(ctx context.Context) ([]tickets.Source, error)
	Repos   func(name string) (repoconfig.Config, error)
	Triager Triager
	Planner Planner
	// NeedsApproval says whether a planned change waits for the owner's
	// approval before the agent starts. Nil means never.
	NeedsApproval func(store.Record) bool
	// Approved reports whether the owner approved a record's plan. Nil
	// means the owner's /approve comment on the ticket.
	Approved func(ctx context.Context, rec store.Record) (bool, error)
	// MaxAttempts is how often a new task may be dispatched before a person
	// takes over.
	MaxAttempts int
	Label       string // the trigger label, for the record's history
	Now         func() time.Time
}

// Tick runs one pass: new tickets in, worker results in, then one step for
// every record that isn't finished. A failure on one record doesn't stop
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
	if err := o.collect(); err != nil {
		errs = append(errs, err)
	}
	recs, err := o.Table.List()
	if err != nil {
		errs = append(errs, err)
	}
	for i := range recs {
		// A finished record still sends a message saved with it, such as
		// the note saying why it was declined.
		idle := recs[i].State.Final() && recs[i].Note == "" && recs[i].HandOff == ""
		if idle || ctx.Err() != nil {
			continue
		}
		if err := o.advance(ctx, &recs[i], sources); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", recs[i].ID, err))
		}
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
func (o *Orchestrator) collect() error {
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
		if rec == nil {
			if err := o.Queue.Ack(names[i]); err != nil {
				errs = append(errs, err)
			}
			continue
		}
		if err := o.apply(rec, r); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", rec.ID, err))
			continue
		}
		if err := o.Table.Put(*rec); err != nil {
			// Not acknowledged: the next pass applies it again, which the
			// record's state makes safe.
			errs = append(errs, err)
			continue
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
	now := o.Now()
	fix := rec.Task.Kind == task.KindResolve
	switch r.Outcome {
	case task.ReadyForPR:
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
	default:
		return fmt.Errorf("unknown outcome %q", r.Outcome)
	}
	return nil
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
	return errors.Join(errs...)
}

func changed(a, b store.Record) bool {
	return len(a.History) != len(b.History) || a.Linked != b.Linked || a.Note != b.Note || a.HandOff != b.HandOff ||
		a.PostAttempts != b.PostAttempts || a.LinkAttempts != b.LinkAttempts || a.Failures != b.Failures ||
		a.Attempts != b.Attempts || a.PR != b.PR || a.Plan != b.Plan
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
		t, ok, err := o.reread(ctx, rec, sources)
		if err != nil {
			return err
		}
		if !ok {
			rec.Move(store.Closed, "the ticket no longer qualifies", now)
			return nil
		}
		rec.Ticket = t
		tr := Triage{Workable: true, Kind: "change", Risk: "unknown", Reason: "no triage model is configured"}
		if o.Triager != nil {
			if tr, err = o.Triager.Triage(ctx, *rec); err != nil {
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
			plan, err := o.Planner.Plan(ctx, *rec)
			if err != nil {
				return o.stepFailed(rec, "planning", stepFailures, err)
			}
			rec.Plan = plan
		}
		rec.Failures = 0
		rec.Move(store.Planned, "planned", now)

	case store.Planned:
		if o.NeedsApproval != nil && o.NeedsApproval(*rec) {
			o.queueNote(rec, "The agent has a plan for this ticket and waits for the owner's approval. Comment /approve to start it.", rec.Plan)
			rec.Move(store.Approval, fmt.Sprintf("%s work at %s risk needs the owner's approval", rec.Kind, rec.Risk), now)
			return nil
		}
		return o.start(rec)

	case store.Approval:
		approved := o.Approved
		if approved == nil {
			approved = func(ctx context.Context, rec store.Record) (bool, error) {
				return o.approvedOnTicket(ctx, rec, sources)
			}
		}
		ok, err := approved(ctx, *rec)
		if err != nil || !ok {
			return err
		}
		return o.start(rec)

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
		if err != nil {
			return o.stepFailed(rec, "publishing", publishFailures, err)
		}
		rec.Failures = 0
		if p.HandedOff {
			rec.Move(store.Waiting, "handed to the owner on the pull request", now)
			return nil
		}
		if rec.Task.Kind == task.KindNew {
			rec.PR, rec.PRURL = p.PR, p.URL
		}
		rec.Move(store.Published, fmt.Sprintf("pushed %s", p.Commit), now)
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
			return errors.Join(linkErr, err)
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
			return errors.Join(linkErr, fmt.Errorf("plan a fix round: %w", err))
		}
		switch {
		case plan.Task != nil:
			if rec.State == store.Waiting {
				// The owner's review restarted it: earlier failures don't count.
				rec.FixFailures = 0
			}
			rec.Task, rec.Attempts = *plan.Task, 0
			return errors.Join(linkErr, o.dispatch(rec, store.Fixing, fmt.Sprintf("fix round %d: %s", plan.Task.PR.Round, plan.Reason)))
		case plan.HandedOff && rec.State != store.Waiting:
			rec.Move(store.Waiting, plan.Reason, now)
		}
		return linkErr
	}
	return nil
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

// approvalSkew allows for the orchestrator's clock running ahead of the
// ticket system's, so an approval right after the request still counts.
const approvalSkew = 2 * time.Minute

// approvedOnTicket reports whether the owner commented /approve on the
// ticket since the record asked for approval. Nobody else's comment counts.
func (o *Orchestrator) approvedOnTicket(ctx context.Context, rec store.Record, sources []tickets.Source) (bool, error) {
	var asked time.Time
	for _, ev := range rec.History {
		if ev.To == store.Approval {
			asked = ev.At
		}
	}
	src, err := find(sources, rec.Source)
	if err != nil {
		return false, err
	}
	remarks, err := src.Comments(ctx, rec.Ticket.Key, asked.Add(-approvalSkew))
	if err != nil {
		return false, err
	}
	for _, r := range remarks {
		if r.ByOwner && isApproval(r.Body) {
			return true, nil
		}
	}
	return false, nil
}

// isApproval reports whether a comment's first line is /approve.
func isApproval(body string) bool {
	first, _, _ := strings.Cut(strings.TrimSpace(body), "\n")
	first = strings.ToLower(strings.TrimSpace(first))
	return first == "/approve" || strings.HasPrefix(first, "/approve ")
}

// start turns a ready record into a task for the worker.
func (o *Orchestrator) start(rec *store.Record) error {
	cfg, err := o.Repos(rec.Ticket.Repo)
	if err != nil {
		return err
	}
	rec.Task = task.Task{
		ID: rec.ID, Kind: task.KindNew, Repo: cfg.Name, BaseRef: cfg.BaseBranch,
		Ticket: task.Ticket{Source: rec.Ticket.Source, Key: rec.Ticket.Key, URL: rec.Ticket.URL,
			Title: rec.Ticket.Title, Body: rec.Ticket.Body},
		Plan:   rec.Plan,
		Budget: task.Budget{AgentTimeout: task.Duration(20 * time.Minute)},
	}
	if err := rec.Task.Validate(); err != nil {
		return fmt.Errorf("task: %w", err)
	}
	rec.Attempts = 0
	return o.dispatch(rec, store.Queued, "handed to the worker")
}

// dispatch queues the record's task, unless it is already queued.
func (o *Orchestrator) dispatch(rec *store.Record, to store.State, why string) error {
	pending, err := o.Queue.Pending(rec.Task.ID)
	if err != nil {
		return err
	}
	if !pending {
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
// from the agent's own comment, and restarting on it could loop.
func (o *Orchestrator) revisit(ctx context.Context, rec *store.Record, sources []tickets.Source) error {
	_, ok, err := o.reread(ctx, rec, sources)
	if err != nil || ok {
		return err
	}
	rec.Move(store.Closed, "the ticket no longer qualifies", o.Now())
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
	rec.Attempts, rec.Failures = 0, 0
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
	return src.Comment(ctx, rec.Ticket.Key, text)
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
