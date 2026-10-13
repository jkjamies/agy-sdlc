// Package orchestrator decides when work starts and moves it along. It finds
// qualifying tickets, turns them into tasks for the worker, publishes what
// the worker verified, links the pull request on the ticket, and runs review
// rounds until the pull request merges, closes, or goes to a person.
//
// It is a durable state machine over the task table. Each Tick advances
// every record by at most one step, and records the step before taking the
// next, so a restart resumes where it stopped. Every step is safe to repeat:
// publishing resumes from its own record, a task already queued isn't queued
// again, and linking a pull request twice changes nothing.
package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"regexp"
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
	Results() ([]queue.Done, []string, error)
	Ack(name string) error
}

// GitHub is what the orchestrator does on GitHub, through the App.
type GitHub interface {
	Publish(ctx context.Context, t task.Task) (flow.Published, error)
	PlanRound(ctx context.Context, repo string, number int) (flow.Plan, error)
	State(ctx context.Context, repo string, number int) (flow.PRState, error)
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
	// Approved reports whether the owner approved a record's plan.
	Approved func(ctx context.Context, rec store.Record) (bool, error)
	// MaxAttempts is how often a new task may fail before a person takes over.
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
		errs = append(errs, fmt.Errorf("ticket sources: %w", err))
	}
	if err := o.intake(ctx, sources); err != nil {
		errs = append(errs, err)
	}
	if err := o.collect(ctx, sources); err != nil {
		errs = append(errs, err)
	}
	recs, err := o.Table.List()
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	for i := range recs {
		if recs[i].State.Final() || ctx.Err() != nil {
			continue
		}
		if err := o.advance(ctx, &recs[i], sources); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", recs[i].ID, err))
		}
	}
	return errors.Join(errs...)
}

var unsafeID = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// RecordID names the record for a ticket: the Jira key as it is, or a
// GitHub issue's owner, repo and number.
func RecordID(t tickets.Ticket) string {
	return unsafeID.ReplaceAllString(t.Key, "-")
}

// intake records every qualifying ticket that has no record yet.
func (o *Orchestrator) intake(ctx context.Context, sources []tickets.Source) error {
	var errs []error
	for _, src := range sources {
		found, err := src.Find(ctx)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", src.Name(), err))
			continue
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

// collect applies the worker's results to their records.
func (o *Orchestrator) collect(ctx context.Context, sources []tickets.Source) error {
	results, names, err := o.Queue.Results()
	if err != nil {
		return err
	}
	recs, err := o.Table.List()
	if err != nil {
		return err
	}
	byTask := map[string]int{}
	for i, r := range recs {
		byTask[r.Task.ID] = i
	}
	var errs []error
	for i, r := range results {
		at, ok := byTask[r.TaskID]
		if !ok {
			// A result for nothing the table knows; it can't be acted on.
			if err := o.Queue.Ack(names[i]); err != nil {
				errs = append(errs, err)
			}
			continue
		}
		rec := &recs[at]
		if err := o.apply(ctx, rec, r, sources); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", rec.ID, err))
			continue
		}
		if err := o.Table.Put(*rec); err != nil {
			errs = append(errs, err)
			continue
		}
		if err := o.Queue.Ack(names[i]); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// apply moves a record on from the worker's result.
func (o *Orchestrator) apply(ctx context.Context, rec *store.Record, r queue.Done, sources []tickets.Source) error {
	now := o.Now()
	fix := rec.Task.Kind == task.KindResolve
	switch r.Outcome {
	case task.ReadyForPR:
		rec.Move(store.Verified, "the worker verified the change: "+r.Reason, now)
	case task.NeedsHuman:
		if fix {
			// Publishing a fix round that needs a person hands the pull
			// request to the owner, with the agent's notes.
			rec.Move(store.Verified, "the fix round needs a person: "+r.Reason, now)
			return nil
		}
		if err := o.note(ctx, rec, sources, "The agent needs a person to take this ticket further.", r.Reason); err != nil {
			return err
		}
		rec.Move(store.Waiting, "the change needs a person: "+r.Reason, now)
	case task.Failed:
		if fix {
			// Planning the round again counts the failure, and hands the
			// pull request off after too many.
			rec.Move(store.Published, "the fix round failed: "+r.Reason, now)
			return nil
		}
		if rec.Attempts < o.maxAttempts() {
			return o.dispatch(rec, store.Queued, fmt.Sprintf("attempt %d failed (%s); trying again", rec.Attempts, r.Reason))
		}
		if err := o.note(ctx, rec, sources, fmt.Sprintf("The agent failed %d times and stopped.", rec.Attempts), r.Reason); err != nil {
			return err
		}
		rec.Move(store.Waiting, fmt.Sprintf("failed %d times: %s", rec.Attempts, r.Reason), now)
	default:
		return fmt.Errorf("unknown outcome %q", r.Outcome)
	}
	return nil
}

// advance takes one step for a record, and saves it if anything changed.
func (o *Orchestrator) advance(ctx context.Context, rec *store.Record, sources []tickets.Source) error {
	before, linked := len(rec.History), rec.Linked
	err := o.step(ctx, rec, sources)
	if len(rec.History) != before || rec.Linked != linked {
		if perr := o.Table.Put(*rec); perr != nil {
			return errors.Join(err, perr)
		}
	}
	return err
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
				return fmt.Errorf("triage: %w", err)
			}
		}
		if !tr.Workable {
			if err := o.note(ctx, rec, sources, "The agent won't take this ticket.", tr.Reason); err != nil {
				return err
			}
			rec.Move(store.Declined, "triage: "+tr.Reason, now)
			return nil
		}
		rec.Kind, rec.Risk = tr.Kind, tr.Risk
		rec.Move(store.Triaged, "triage: "+tr.Reason, now)

	case store.Triaged:
		if o.Planner != nil {
			plan, err := o.Planner.Plan(ctx, *rec)
			if err != nil {
				return fmt.Errorf("plan: %w", err)
			}
			rec.Plan = plan
		}
		rec.Move(store.Planned, "planned", now)

	case store.Planned:
		if o.NeedsApproval != nil && o.NeedsApproval(*rec) {
			if err := o.note(ctx, rec, sources, "The agent has a plan for this ticket and waits for the owner's approval. Comment /approve to start it.", rec.Plan); err != nil {
				return err
			}
			rec.Move(store.Approval, fmt.Sprintf("%s work at %s risk needs the owner's approval", rec.Kind, rec.Risk), now)
			return nil
		}
		return o.start(rec)

	case store.Approval:
		if o.Approved == nil {
			return nil
		}
		ok, err := o.Approved(ctx, *rec)
		if err != nil || !ok {
			return err
		}
		return o.start(rec)

	case store.Queued, store.Fixing:
		// The worker's result arrives through collect. A task that is neither
		// queued nor finished was lost, and goes back in.
		pending, err := o.Queue.Pending(rec.Task.ID)
		if err != nil || pending {
			return err
		}
		return o.dispatch(rec, rec.State, "the task left the queue without a result; queued again")

	case store.Verified:
		p, err := o.GitHub.Publish(ctx, rec.Task)
		if err != nil {
			return fmt.Errorf("publish: %w", err)
		}
		if p.HandedOff {
			rec.Move(store.Waiting, "handed to the owner on the pull request", now)
			return nil
		}
		if rec.Task.Kind == task.KindNew {
			rec.PR, rec.PRURL = p.PR, p.URL
		}
		rec.Move(store.Published, fmt.Sprintf("pushed %s", p.Commit), now)
		return o.link(ctx, rec, sources)

	case store.Published, store.Waiting:
		if rec.PR == 0 {
			return o.revisit(ctx, rec, sources)
		}
		if !rec.Linked {
			if err := o.link(ctx, rec, sources); err != nil {
				return err
			}
		}
		state, err := o.GitHub.State(ctx, rec.Ticket.Repo, rec.PR)
		if err != nil {
			return err
		}
		switch state {
		case flow.PRMerged:
			rec.Move(store.Merged, "the pull request merged", now)
			return nil
		case flow.PRClosed:
			rec.Move(store.Closed, "the pull request closed without merging", now)
			return nil
		}
		plan, err := o.GitHub.PlanRound(ctx, rec.Ticket.Repo, rec.PR)
		if err != nil {
			return fmt.Errorf("plan a fix round: %w", err)
		}
		switch {
		case plan.Task != nil:
			rec.Task, rec.Attempts = *plan.Task, 0
			return o.dispatch(rec, store.Fixing, fmt.Sprintf("fix round %d: %s", plan.Task.PR.Round, plan.Reason))
		case plan.HandedOff && rec.State != store.Waiting:
			rec.Move(store.Waiting, plan.Reason, now)
		}
	}
	return nil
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
	rec.Attempts = 0
	rec.Move(store.Found, "retried by the owner", o.Now())
	return o.Table.Put(rec)
}

// link records the pull request on the ticket, once.
func (o *Orchestrator) link(ctx context.Context, rec *store.Record, sources []tickets.Source) error {
	if rec.Linked || rec.PRURL == "" {
		return nil
	}
	src, err := find(sources, rec.Source)
	if err != nil {
		return err
	}
	title := publish.Title(task.Task{Ticket: task.Ticket{Key: rec.Ticket.Key, Title: rec.Ticket.Title}})
	if err := src.Link(ctx, rec.Ticket.Key, title, rec.PRURL); err != nil {
		return fmt.Errorf("link the pull request: %w", err)
	}
	rec.Linked = true
	return nil
}

// note comments on the ticket, defused and scanned.
func (o *Orchestrator) note(ctx context.Context, rec *store.Record, sources []tickets.Source, lead, reason string) error {
	src, err := find(sources, rec.Source)
	if err != nil {
		return err
	}
	text := publish.TicketNote(lead, reason)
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
	return nil, fmt.Errorf("no ticket source named %s", name)
}

func (o *Orchestrator) maxAttempts() int {
	if o.MaxAttempts > 0 {
		return o.MaxAttempts
	}
	return 3
}
