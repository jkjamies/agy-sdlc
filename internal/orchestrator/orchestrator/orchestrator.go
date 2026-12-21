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
	"errors"
	"fmt"
	"slices"
	"sort"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/notify"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
	"github.com/jkjamies/agy-sdlc/internal/planner/planner"
	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
	"github.com/jkjamies/agy-sdlc/internal/publisher/flow"
)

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
	// RepoList lists the configured repositories, for matching a pull
	// request's owner/repo when adopting it.
	RepoList func() ([]repoconfig.Config, error)
	// AccountWeb returns the configured GitHub web origin (such as
	// "https://github.com" or an enterprise host) for account, used when
	// matching pull request URLs against repositories. Nil infers the origin
	// from each repository's clone URL (defaulting to https://github.com).
	AccountWeb func(account string) (string, error)
	// RouteRepos lists the active candidate repositories for routing tickets
	// that name no repository. Nil falls back to RepoList.
	RouteRepos func() ([]repoconfig.Config, error)
	// Results reads a finished task's result, for what its run used. Nil
	// counts nothing.
	Results func(taskID string) (task.Result, error)
	// Progress reads an active task's live progress snapshot for per-round
	// checkpointing and crash fallback. Nil skips live progress checkpointing.
	Progress func(taskID string) (flow.Progress, bool, error)
	// LatestAttemptResult reads the newest archived result.json for taskID
	// matching issued, used to retain telemetry on KeepOutputs reports.
	LatestAttemptResult func(taskID string, issued time.Time) (task.Result, bool, error)
	// HasPatch checks whether a stopped task's last run left a regular,
	// non-empty saved patch in the worker's outputs for the task's
	// repository and ticket scope.
	HasPatch func(t task.Task) error
	Triager  Triager
	Planner  Planner
	// NeedsApproval says whether a planned change waits for the owner's
	// approval before the agent starts. Nil means never.
	NeedsApproval func(store.Record) bool
	// MaxAttempts is how often a new task may be dispatched before a person
	// takes over.
	MaxAttempts int
	// RetryBackoff delays automatic retries after a worker failure, lost queue
	// item, or failed PR fix round: entry i applies after failure i+1 (clamped
	// to the last entry). Nil or empty retries immediately.
	RetryBackoff []time.Duration
	Label        string // the trigger label, for the record's history
	Now          func() time.Time
	// PickedUp says so on the ticket when its work starts, with the pull
	// request to follow.
	PickedUp bool
	// Notify tells the owner, on this machine, when a record comes to need
	// them and when a pull request goes ready for review. The agent acts on
	// GitHub in the owner's name, and GitHub doesn't tell people about
	// their own actions. Nil tells no one.
	Notify func(ctx context.Context, n notify.Notice) error
	// Teams posts a new thread in a Teams channel when a ticket is picked
	// up, and replies to that thread as the record changes state. Nil posts
	// nothing.
	Teams TeamsPoster
	// AgentModel reads how the model agy runs each task on is chosen, as
	// the task is queued, so a change holds from the next one. Nil chooses
	// by the repo config's model, then task.DefaultModel.
	AgentModel func() (AgentModel, error)
	// VerifierConfig reads the global UI verifier settings as each
	// UI-verify-enabled task is queued so live edits apply without a restart
	// and two-user workers receive them on task.Task.
	VerifierConfig func() (*uiverify.GlobalConfig, error)
	// Prune clears the files a finished record's tasks left, keeping the
	// record, for records finished PruneAfter ago, once a day. Nil, or
	// PruneAfter 0, never clears any.
	Prune      func(store.Record) error
	PruneAfter time.Duration
	// ClearState clears a record's saved checkpoints, archived pass logs, and
	// plan logs when the owner explicitly resets or cancels a pre-PR record. Nil
	// clears nothing.
	ClearState func(store.Record) error
	// Schedules reads the owner's scheduled prompts on each pass, so a
	// change on the page or CLI takes effect on the next pass.
	Schedules func() ([]Schedule, error)
	// DisableSchedule turns a once schedule off once its run is queued.
	DisableSchedule func(id string) error
	// BranchExists reports whether branch exists on the remote at cloneURL.
	// Nil checks with gitx.Reach.
	BranchExists func(ctx context.Context, cloneURL, branch string) (bool, error)
	// BranchExistsFor reports whether branch exists on cfg's remote using
	// account's bound credentials when cfg uses HTTPS. When non-nil, it takes
	// precedence over BranchExists.
	BranchExistsFor func(ctx context.Context, account string, cfg repoconfig.Config, branch string) (bool, error)
	// PrepareMirror pre-fetches and deepens the commits required by t into
	// the orchestrator's HTTPS bare mirror and pins BaseSHA/MirrorKey on t
	// before pushing t to the worker queue. Nil skips mirror pre-fetch.
	PrepareMirror func(ctx context.Context, account string, cfg repoconfig.Config, t *task.Task) error
	// Pool, when set by serve, runs Route, Triage, and Plan/GrillPlan calls
	// asynchronously off the pass loop. Nil keeps passes synchronous.
	Pool *ModelPool
	// Paused reports whether the queue is currently paused so new model work
	// does not start while paused.
	Paused func() bool
	// Hydrate runs unified post-route context hydration (native Layer 1 +
	// opt-in Layer 2 read-only MCP) for a routed record and returns optional
	// stage telemetry. Used when the active Triager or Planner does not
	// implement CheckoutHydrator (or when Triager is nil). Nil skips hydration.
	Hydrate func(ctx context.Context, rec store.Record, scope planner.HydrateScope) (*ctxbundle.Bundle, *StageRun, string, error)
	// StageDiscussion writes a scrubbed, fenced lossless discussion round file
	// into the record's immutable attachment store without touching bundle.json.
	StageDiscussion func(recordID, roundID, fullText string) (stagedFile, sha256Hex string, size int64, err error)
	// StageTriage writes scrubbed, fenced lossless triage codebase notes into
	// the record's immutable attachment store without touching bundle.json.
	StageTriage func(recordID, fullText string) (stagedFile, sha256Hex string, size int64, err error)
	// LoadContext loads cached ticket context for recordID without fetching.
	LoadContext func(recordID string) (*ctxbundle.Bundle, error)
	// ReproDir returns the local directory holding pre-planning bug reproduction
	// artifacts for taskID (<record-id>-repro), or empty when unavailable.
	ReproDir func(taskID string) string

	// modelDown is set when a model call fails during a pass; the records
	// still waiting for one wait for the next pass.
	modelDown bool
	// teamsDown is set when a Teams post fails during a pass, so the
	// remaining records don't also wait on a down or slow webhook.
	teamsDown bool
	// pruned is when the passes last pruned.
	pruned    time.Time
	noteDrain time.Duration
}

// idle reports whether a pass has nothing to do for rec: it finished, and
// has no message saved with it left to send, such as the note saying why
// it was declined or the last reply to its Teams thread, and no failed task
// cancellation left to retry.
func idle(rec store.Record) bool {
	teamsPending := rec.TeamsSent < len(rec.History) && (rec.HasTeamsThread() || rec.TeamsThreadFailed || rec.TeamsAttempts > 0)
	return rec.State.Final() && len(rec.Notes) == 0 && rec.HandOff == "" && !teamsPending && !rec.CancelPending && rec.UnlabelPending == ""
}

// Tick runs one pass: new tickets in, worker results in, then one step for
// every record that isn't idle. A failure on one record doesn't stop
// the others; every failure is returned together.
func (o *Orchestrator) Tick(ctx context.Context) error {
	var errs []error
	var sources []tickets.Source
	if o.Sources != nil {
		var err error
		sources, err = o.Sources(ctx)
		if err != nil {
			// Some sources may still have been built; work with those.
			errs = append(errs, fmt.Errorf("ticket sources: %w", err))
		}
	}
	if err := o.intake(ctx, sources); err != nil {
		errs = append(errs, err)
	}
	if err := o.intakeSchedules(); err != nil {
		errs = append(errs, err)
	}
	if err := o.collect(ctx); err != nil {
		errs = append(errs, err)
	}
	o.modelDown, o.teamsDown = false, false
	skips, err := o.collectModelsPass(ctx, sources)
	if err != nil {
		errs = append(errs, err)
	}
	recs, err := o.Table.List()
	if err != nil {
		errs = append(errs, err)
	}
	// Steps that call a model go last, so a slow or hung model holds
	// nothing else up, and after one model call fails the rest wait.
	sort.SliceStable(recs, func(i, j int) bool { return !o.usesModel(recs[i]) && o.usesModel(recs[j]) })
	seen := make(map[string]bool, len(recs))
	for i := range recs {
		seen[recs[i].ID] = true
	}
	for i := range recs {
		if idle(recs[i]) || ctx.Err() != nil {
			continue
		}
		if err := o.advanceWithSkip(ctx, &recs[i], sources, skips[recs[i].ID]); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", recs[i].ID, err))
		}
	}
	if all, err := o.Table.List(); err == nil {
		for i := range all {
			if seen[all[i].ID] || idle(all[i]) || ctx.Err() != nil {
				continue
			}
			if err := o.advanceWithSkip(ctx, &all[i], sources, skips[all[i].ID]); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", all[i].ID, err))
			}
		}
		recs = all
	}
	if err := o.prune(recs); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

type postSkip struct {
	note    bool
	handOff bool
}

// advance takes one step for a record, and saves it if anything changed.
func (o *Orchestrator) advance(ctx context.Context, rec *store.Record, sources []tickets.Source) error {
	return o.advanceWithSkip(ctx, rec, sources, postSkip{})
}

func (o *Orchestrator) advanceWithSkip(ctx context.Context, rec *store.Record, sources []tickets.Source, skip postSkip) error {
	before := cloneRecord(*rec)
	var errs []error
	noteErr, handOffErr := o.post(ctx, rec, sources, skip.note, skip.handOff)
	if err := errors.Join(noteErr, handOffErr); err != nil {
		errs = append(errs, fmt.Errorf("post a message: %w", err))
	}
	if err := o.step(ctx, rec, sources); err != nil {
		errs = append(errs, err)
	}
	// A message the step just placed goes out now rather than next pass,
	// unless that channel already failed earlier in this pass.
	nextSkip := postSkip{note: skip.note || noteErr != nil, handOff: skip.handOff || handOffErr != nil}
	if _, err := o.finishRecord(ctx, before, rec, sources, nextSkip); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func (o *Orchestrator) finishRecord(ctx context.Context, before store.Record, rec *store.Record, sources []tickets.Source, skip postSkip) (postSkip, error) {
	var errs []error
	noteErr, handOffErr := o.post(ctx, rec, sources, skip.note, skip.handOff)
	if err := errors.Join(noteErr, handOffErr); err != nil {
		errs = append(errs, fmt.Errorf("post a message: %w", err))
	}
	if !o.teamsDown {
		if err := o.postTeams(ctx, rec); err != nil {
			o.teamsDown = true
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
	return postSkip{note: skip.note || noteErr != nil, handOff: skip.handOff || handOffErr != nil}, errors.Join(errs...)
}

func changed(a, b store.Record) bool {
	return len(a.History) != len(b.History) || a.Account != b.Account || a.Ticket.Repo != b.Ticket.Repo ||
		a.Ticket.Title != b.Ticket.Title || a.Ticket.Body != b.Ticket.Body || !slices.Equal(a.Ticket.Labels, b.Ticket.Labels) ||
		!slices.Equal(a.Ticket.Repos, b.Ticket.Repos) || !slices.Equal(a.Ticket.Components, b.Ticket.Components) ||
		a.Linked != b.Linked || !slices.Equal(a.Notes, b.Notes) || a.HandOff != b.HandOff ||
		a.NoteAttempts != b.NoteAttempts || a.PostAttempts != b.PostAttempts || a.LinkAttempts != b.LinkAttempts || a.TeamsSent != b.TeamsSent ||
		a.TeamsAttempts != b.TeamsAttempts || a.TeamsThreadPosted != b.TeamsThreadPosted || a.TeamsThreadFailed != b.TeamsThreadFailed || a.Failures != b.Failures ||
		a.Attempts != b.Attempts || a.PR != b.PR || a.Kind != b.Kind || a.Risk != b.Risk || a.Plan != b.Plan || a.PlanBaseSHA != b.PlanBaseSHA || !task.EqualPlanTargets(a.PlanTargets, b.PlanTargets) || !a.VerificationPlan.Equal(b.VerificationPlan) || a.VerificationSkipReason != b.VerificationSkipReason || a.PriorPlan != b.PriorPlan || a.PriorTicket != b.PriorTicket || !task.EqualPlanTargets(a.PriorTargets, b.PriorTargets) || !a.PriorVerificationPlan.Equal(b.PriorVerificationPlan) || !slices.Equal(a.Questions, b.Questions) ||
		!slices.Equal(a.Discussion, b.Discussion) || a.DiscussionRev != b.DiscussionRev || !store.EqualDiscussionRounds(a.DiscussionRounds, b.DiscussionRounds) || !store.EqualTriageContext(a.TriageContext, b.TriageContext) || !a.AskedAt.Equal(b.AskedAt) || !a.AskedLocalAt.Equal(b.AskedLocalAt) ||
		a.ApprovedLocally != b.ApprovedLocally || a.Resume != b.Resume || a.KeepPlan != b.KeepPlan || a.UnverifiedCheckpoint != b.UnverifiedCheckpoint || a.Replans != b.Replans || a.Tokens != b.Tokens || a.Reviews != b.Reviews || !a.CountedAt.Equal(b.CountedAt) ||
		!slices.Equal(a.Runs, b.Runs) || a.Total != b.Total ||
		!slices.EqualFunc(a.PRReviews, b.PRReviews, func(x, y store.PRReviewEvent) bool {
			return x.At.Equal(y.At) && x.Stats == y.Stats
		}) ||
		!slices.Equal(a.PRReviewHeadSHAs, b.PRReviewHeadSHAs) ||
		!slices.Equal(a.PRReviewThreadIDs, b.PRReviewThreadIDs) ||
		!slices.Equal(a.PRReviewDispositions, b.PRReviewDispositions) ||
		!store.EqualPRReview(a.PRReview, b.PRReview) ||
		!store.EqualReproState(a.Repro, b.Repro) ||
		!a.OwnerActivityAt.Equal(b.OwnerActivityAt) || !a.ReadFailingSince.Equal(b.ReadFailingSince) || a.CancelPending != b.CancelPending ||
		a.UnlabelPending != b.UnlabelPending || a.SuppressRepickup != b.SuppressRepickup || !a.RetryAfter.Equal(b.RetryAfter)
}

// usesModel reports whether a record's next step calls a model or runs hydration.
func (o *Orchestrator) usesModel(r store.Record) bool {
	if IsSchedule(r) {
		return false
	}
	return (r.State == store.Found && (o.Triager != nil || o.Hydrate != nil)) || (r.State == store.Triaged && !o.needsRepro(r) && o.Planner != nil)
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

func (o *Orchestrator) isPaused() bool {
	return o.Paused != nil && o.Paused()
}

func (o *Orchestrator) cancelModel(id string) {
	if o.Pool != nil {
		o.Pool.Cancel(id)
	}
}

func (o *Orchestrator) hydrateRecord(ctx context.Context, rec *store.Record, scope planner.HydrateScope, now time.Time) *ctxbundle.Bundle {
	if o.Hydrate == nil || IsSchedule(*rec) || !hasTicket(*rec) {
		return o.loadContext(rec.ID)
	}
	b, sr, outcome, err := o.Hydrate(ctx, *rec, scope)
	if sr != nil {
		recordStageRun(rec, store.StageHydrate, defaultHydrateOutcome(outcome, err), sr, o.repoBudget(rec.Ticket.Repo), now)
	}
	if b != nil {
		return b
	}
	if err != nil {
		return o.loadContext(rec.ID)
	}
	return nil
}

func defaultHydrateOutcome(outcome string, err error) string {
	if outcome != "" {
		return outcome
	}
	if err != nil {
		return "failed"
	}
	return "hydrated"
}

func handlesHydration(v any) bool {
	h, ok := v.(CheckoutHydrator)
	return ok && h.HandlesHydration()
}

func extractHydrateRun(sr *StageRun) (*StageRun, *StageRun, string) {
	if sr == nil || sr.HydrateRun == nil {
		return sr, nil, ""
	}
	hRun := sr.HydrateRun
	hOut := sr.HydrateOutcome
	cp := *sr
	cp.HydrateRun = nil
	cp.HydrateOutcome = ""
	if cp.Model == (task.Model{}) && cp.Rounds == 0 && cp.Usage == (task.Usage{}) && cp.AgentSeconds == 0 && cp.FinishedAt.IsZero() && cp.Why == "" {
		return nil, hRun, hOut
	}
	return &cp, hRun, hOut
}

func (o *Orchestrator) accountForRepo(repo string) string {
	if repo == "" || o.Repos == nil {
		return ""
	}
	cfg, err := o.Repos(repo)
	if err != nil {
		return ""
	}
	return cfg.Account
}

func (o *Orchestrator) pinAccount(rec *store.Record) {
	if rec.Account == "" && rec.Ticket.Repo != "" {
		rec.Account = o.accountForRepo(rec.Ticket.Repo)
	}
}

func (o *Orchestrator) loadContext(recordID string) *ctxbundle.Bundle {
	if o.LoadContext == nil || recordID == "" {
		return nil
	}
	b, err := o.LoadContext(recordID)
	if err != nil {
		return nil
	}
	return b
}
