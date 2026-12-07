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
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/notify"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
	"github.com/jkjamies/agy-sdlc/internal/planner/planner"
	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/publisher/flow"
	"github.com/jkjamies/agy-sdlc/internal/publisher/resolve"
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
	ObservePR(ctx context.Context, repo string, number int) (flow.PRReviewObservation, error)
	State(ctx context.Context, repo string, number int) (flow.PRState, error)
	HandOff(ctx context.Context, repo string, number int, why string) error
	Adopt(ctx context.Context, repo string, number int, agentOpened bool) (resolve.PR, error)
	Disconnect(ctx context.Context, repo string, number int) error
}

// StageRun is model telemetry from one orchestrator pre-worker stage turn.
type StageRun = planner.StageRun

// Triage judges whether a ticket is work the agent should take.
type Triage = planner.Triage

// Triager and Planner are the steps a model can take. Without one, every
// ticket is workable and goes to the agent as written.
type Triager interface {
	Triage(ctx context.Context, in planner.Input) (Triage, error)
}

// StageTriager returns pre-worker triage telemetry alongside the decision.
type StageTriager interface {
	TriageStage(ctx context.Context, in planner.Input) (Triage, *StageRun, error)
}

// Router infers which of the configured repositories a ticket targets when
// its labels and components don't name them and more than one repository is
// configured. Returning no repositories leaves the ticket waiting for the
// owner to name one.
type Router interface {
	Route(ctx context.Context, in planner.Input, repos []repoconfig.Config) ([]string, error)
}

// StageRouter returns pre-worker routing telemetry alongside routed repositories.
type StageRouter interface {
	RouteStage(ctx context.Context, in planner.Input, repos []repoconfig.Config) ([]string, *StageRun, error)
}

// Planner writes a plan for the change, which the agent gets with the ticket.
type Planner interface {
	Plan(ctx context.Context, in planner.Input) (string, error)
}

// StagePlanner returns pre-worker planning telemetry alongside the written plan.
type StagePlanner interface {
	PlanStage(ctx context.Context, in planner.Input) (string, *StageRun, error)
}

// Griller inspects the codebase and ticket before planning to surface open
// questions (with recommended default assumptions) alongside the draft plan.
type Griller interface {
	GrillPlan(ctx context.Context, in planner.Input) (plan string, questions []string, err error)
}

// StageGriller returns pre-worker planning telemetry alongside the draft plan
// and open questions.
type StageGriller interface {
	GrillPlanStage(ctx context.Context, in planner.Input) (plan string, questions []string, run *StageRun, err error)
}

// PlanResult holds the prose plan, open questions, inspected checkout commit
// SHA, and verified symbol-anchored target hints produced by planning.
type PlanResult = planner.PlanResult

// StageTargetGriller returns pre-worker planning telemetry alongside the
// structured plan, open questions, inspected commit SHA, and verified
// symbol-anchored target hints.
type StageTargetGriller interface {
	TargetPlanStage(ctx context.Context, in planner.Input) (PlanResult, *StageRun, error)
}

// CombinedTriagePlan holds the decision and draft plan from a single-pass
// triage and planning turn.
type CombinedTriagePlan = planner.CombinedTriagePlan

// CombinedTriager runs triage and planning in a single repository pass when
// paired with a compatible Planner.
type CombinedTriager interface {
	CanCombine(other any) bool
	TriageAndPlan(ctx context.Context, in planner.Input) (CombinedTriagePlan, error)
}

// StageCombinedTriager returns pre-worker telemetry alongside a single-pass
// triage and planning result.
type StageCombinedTriager interface {
	CanCombine(other any) bool
	TriageAndPlanStage(ctx context.Context, in planner.Input) (CombinedTriagePlan, *StageRun, error)
}

// CheckoutMCPHydrator reports whether a Triager or Planner runs post-route
// MCP hydration itself on its shared read-only repository checkout.
type CheckoutMCPHydrator interface {
	HandlesMCPHydration() bool
}

var (
	_ Triager              = planner.Agents{}
	_ StageTriager         = planner.Agents{}
	_ Router               = planner.Agents{}
	_ StageRouter          = planner.Agents{}
	_ Planner              = planner.Agents{}
	_ StagePlanner         = planner.Agents{}
	_ Triager              = (*planner.Agy)(nil)
	_ StageTriager         = (*planner.Agy)(nil)
	_ CombinedTriager      = (*planner.Agy)(nil)
	_ StageCombinedTriager = (*planner.Agy)(nil)
	_ Router               = (*planner.Agy)(nil)
	_ StageRouter          = (*planner.Agy)(nil)
	_ Planner              = (*planner.Agy)(nil)
	_ StagePlanner         = (*planner.Agy)(nil)
	_ Griller              = (*planner.Agy)(nil)
	_ StageGriller         = (*planner.Agy)(nil)
	_ StageTargetGriller   = (*planner.Agy)(nil)
	_ CheckoutMCPHydrator  = (*planner.Agy)(nil)
)

// TeamsPoster posts a record's root thread card and its state changes to a
// Teams channel.
type TeamsPoster interface {
	PostThread(ctx context.Context, th notify.TeamsThread) error
	PostReply(ctx context.Context, r notify.TeamsReply) error
}

// teamsProvider lets serve read the Teams webhook URL from the config on
// each pass, so a change on the setup page takes effect on the next pass.
type teamsProvider interface {
	Poster() (TeamsPoster, error)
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
	// RepoList lists the configured repositories, for matching a pull
	// request's owner/repo when adopting it.
	RepoList func() ([]repoconfig.Config, error)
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
	// Pool, when set by serve, runs Route, Triage, and Plan/GrillPlan calls
	// asynchronously off the pass loop. Nil keeps passes synchronous.
	Pool *ModelPool
	// Paused reports whether the queue is currently paused so new model work
	// does not start while paused.
	Paused func() bool
	// Hydrate fetches and caches native ticket context before triage/planning
	// and after owner Q&A replies. Nil skips hydration.
	Hydrate func(ctx context.Context, rec store.Record, sources []tickets.Source, extraTexts ...string) (*ctxbundle.Bundle, error)
	// HydrateMCP runs opt-in Layer 2b read-only MCP context hydration for a
	// routed record and returns optional stage telemetry.
	HydrateMCP func(ctx context.Context, rec store.Record, b *ctxbundle.Bundle) (*ctxbundle.Bundle, *StageRun, string, error)
	// LoadContext loads cached ticket context for recordID without fetching.
	LoadContext func(recordID string) (*ctxbundle.Bundle, error)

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

// RecordIDForRepo names the record for an additional repository when a
// single ticket targets more than one repository.
func RecordIDForRepo(t tickets.Ticket, repo string) string {
	return RecordID(tickets.Ticket{Key: t.Key + "-" + repo})
}

// intake records every qualifying ticket that has no record yet and cleanly
// reopens unclaimed pre-PR closed records when the owner re-applies the
// trigger label. A source that fails part way still contributes what it found.
func (o *Orchestrator) intake(ctx context.Context, sources []tickets.Source) error {
	var errs []error
	healthyFound := make(map[string]map[string]bool)
	for _, src := range sources {
		if !tickets.IntakeEnabled(src) {
			continue
		}
		triggerLabel := o.sourceTriggerLabel(src)
		found, err := src.Find(ctx)
		srcHealthy := err == nil
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", src.Name(), err))
		}
		foundKeys := make(map[string]bool, len(found))
		for _, t := range found {
			foundKeys[t.Key] = true
			id := RecordID(t)
			existing, ok, err := o.Table.Get(id)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			now := o.Now()
			if ok {
				reopened, didReopen, rerr := o.reopenPrimary(existing, t, triggerLabel, now)
				if rerr != nil {
					errs = append(errs, rerr)
					continue
				}
				if err := o.intakeExistingRepos(reopened, t, didReopen, triggerLabel, now); err != nil {
					errs = append(errs, err)
				}
				continue
			}
			primary := t
			if len(t.Repos) > 1 {
				primary.Repo = t.Repos[0]
				primary.Repos = []string{t.Repos[0]}
			}
			rec := store.Record{ID: id, Source: src.Name(), Ticket: primary, Created: now}
			rec.Move(store.Found, fmt.Sprintf("assigned to the owner and labeled %s", o.Label), now)
			if err := o.Table.Put(rec); err != nil {
				errs = append(errs, err)
				continue
			}
			for _, repo := range t.Repos[min(1, len(t.Repos)):] {
				if err := o.spawnRepoRecordWithLabel(rec, t, repo, triggerLabel, now); err != nil {
					errs = append(errs, err)
				}
			}
		}
		if srcHealthy {
			healthyFound[src.Name()] = foundKeys
		}
	}
	if len(healthyFound) > 0 {
		if err := o.clearSuppressed(healthyFound); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (o *Orchestrator) reopenPrimary(existing store.Record, t tickets.Ticket, triggerLabel string, now time.Time) (store.Record, bool, error) {
	if existing.State != store.Closed || existing.PR != 0 || len(existing.Notes) > 0 {
		return existing, false, nil
	}
	if existing.SuppressRepickup && !tickets.HasRepoLabelFor(t.Labels, existing.Ticket.Repo) {
		return existing, false, nil
	}
	busy, err := o.hasPendingCancelledTask(existing)
	if err != nil || busy {
		return existing, false, err
	}
	primary := t
	if repos := effectiveRepos(t); len(repos) > 0 {
		chosen, ok, err := o.pickReopenPrimaryRepo(existing, t, repos)
		if err != nil {
			return existing, false, err
		}
		if !ok {
			return existing, false, nil
		}
		primary.Repo = chosen
		if len(t.Repos) > 0 || len(repos) > 1 {
			primary.Repos = []string{chosen}
		}
		primary.Unrouted = ""
	}
	if triggerLabel == "" {
		triggerLabel = o.triggerLabel()
	}
	existing.Ticket = primary
	resetRecordForFound(&existing)
	existing.Move(store.Found, fmt.Sprintf("assigned to the owner and labeled %s", triggerLabel), now)
	if err := o.Table.Put(existing); err != nil {
		return existing, false, err
	}
	return existing, true, nil
}

func (o *Orchestrator) pickReopenPrimaryRepo(existing store.Record, t tickets.Ticket, repos []string) (string, bool, error) {
	if existing.Ticket.Repo != "" {
		for _, repo := range repos {
			if !strings.EqualFold(repo, existing.Ticket.Repo) {
				continue
			}
			claimed, err := o.hasChildRecord(t, repo)
			if err != nil {
				return "", false, err
			}
			if !claimed {
				return repo, true, nil
			}
		}
	}
	for _, repo := range repos {
		claimed, err := o.hasChildRecord(t, repo)
		if err != nil {
			return "", false, err
		}
		if !claimed {
			return repo, true, nil
		}
	}
	return "", false, nil
}

func (o *Orchestrator) hasChildRecord(t tickets.Ticket, repo string) (bool, error) {
	cid := RecordIDForRepo(t, repo)
	if cid == RecordID(t) {
		return false, nil
	}
	_, ok, err := o.Table.Get(cid)
	if err != nil {
		return false, err
	}
	return ok, nil
}

func (o *Orchestrator) intakeExistingRepos(primary store.Record, t tickets.Ticket, primaryReopened bool, triggerLabel string, now time.Time) error {
	var errs []error
	repos := effectiveRepos(t)
	for _, repo := range repos {
		if repo == "" || strings.EqualFold(repo, primary.Ticket.Repo) {
			continue
		}
		if !primaryReopened {
			child, ok, err := o.Table.Get(RecordIDForRepo(t, repo))
			if err != nil {
				errs = append(errs, err)
				continue
			}
			if ok && child.State != store.Closed {
				continue
			}
			if !ok && (len(repos) <= 1 || (primary.State != store.Found && !(primary.State == store.Closed && primary.PR == 0))) {
				continue
			}
		}
		if err := o.spawnRepoRecordWithLabel(primary, t, repo, triggerLabel, now); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (o *Orchestrator) clearSuppressedMissing(source string, foundKeys map[string]bool) error {
	return o.clearSuppressed(map[string]map[string]bool{source: foundKeys})
}

func (o *Orchestrator) clearSuppressed(healthyFound map[string]map[string]bool) error {
	recs, err := o.Table.List()
	if err != nil {
		return err
	}
	var errs []error
	for _, rec := range recs {
		foundKeys, healthy := healthyFound[rec.Source]
		if !healthy || !rec.SuppressRepickup || foundKeys[rec.Ticket.Key] {
			continue
		}
		rec.SuppressRepickup = false
		if err := o.Table.Put(rec); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func resetRecordForFound(rec *store.Record) {
	rec.Attempts, rec.Failures, rec.Replans, rec.Tokens, rec.Reviews = 0, 0, 0, 0, 0
	rec.OwnerActivityAt, rec.RetryAfter = time.Time{}, time.Time{}
	rec.Kind, rec.Risk, rec.Plan = "", "", ""
	rec.PlanBaseSHA, rec.PlanTargets = "", nil
	rec.PriorPlan, rec.PriorTicket, rec.PriorTargets = "", "", nil
	rec.Questions, rec.Discussion = nil, nil
	rec.AskedAt, rec.AskedLocalAt, rec.ApprovedLocally = time.Time{}, time.Time{}, false
	rec.Resume, rec.KeepPlan, rec.UnverifiedCheckpoint, rec.Task = false, false, false, task.Task{}
	rec.Pruned, rec.CancelPending, rec.UnlabelPending, rec.SuppressRepickup = false, false, "", false
}

func (o *Orchestrator) hasPendingCancelledTask(rec store.Record) (bool, error) {
	if o.Queue == nil {
		return rec.CancelPending, nil
	}
	taskID := cmp.Or(rec.Task.ID, rec.ID)
	if taskID == "" {
		return rec.CancelPending, nil
	}
	pending, err := o.Queue.Pending(taskID)
	if err != nil {
		return false, err
	}
	if pending {
		return true, nil
	}
	finished, err := o.Queue.Finished(taskID)
	if err != nil {
		return false, err
	}
	return finished || rec.CancelPending, nil
}

func (o *Orchestrator) spawnRepoRecord(parent store.Record, t tickets.Ticket, repo string, now time.Time) error {
	return o.spawnRepoRecordWithLabel(parent, t, repo, o.triggerLabel(), now)
}

func (o *Orchestrator) spawnRepoRecordWithLabel(parent store.Record, t tickets.Ticket, repo, triggerLabel string, now time.Time) error {
	id := RecordIDForRepo(t, repo)
	existing, ok, err := o.Table.Get(id)
	if err != nil {
		return err
	}
	if ok {
		if existing.State != store.Closed || existing.PR != 0 || len(existing.Notes) > 0 || (existing.SuppressRepickup && !tickets.HasRepoLabelFor(t.Labels, repo)) {
			return nil
		}
		busy, err := o.hasPendingCancelledTask(existing)
		if err != nil || busy {
			return err
		}
	}
	tk := t
	tk.Repo = repo
	tk.Repos = []string{repo}
	tk.Unrouted = ""
	if ok {
		if triggerLabel == "" {
			triggerLabel = o.triggerLabel()
		}
		why := fmt.Sprintf("the ticket names %s again", repo)
		if existing.Reason == "cancelled by the owner" || existing.Reason == "dropped by the owner" {
			why = fmt.Sprintf("assigned to the owner and labeled %s (%s)", triggerLabel, repo)
		}
		existing.Ticket = tk
		resetRecordForFound(&existing)
		existing.Move(store.Found, why, now)
		return o.Table.Put(existing)
	}
	child := store.Record{ID: id, Source: parent.Source, Ticket: tk, Created: now}
	child.Move(store.Found, fmt.Sprintf("assigned to the owner and labeled %s (%s)", o.Label, repo), now)
	return o.Table.Put(child)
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
	before := *rec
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
	return len(a.History) != len(b.History) || a.Ticket.Repo != b.Ticket.Repo ||
		a.Ticket.Title != b.Ticket.Title || a.Ticket.Body != b.Ticket.Body || !slices.Equal(a.Ticket.Labels, b.Ticket.Labels) ||
		!slices.Equal(a.Ticket.Repos, b.Ticket.Repos) || !slices.Equal(a.Ticket.Components, b.Ticket.Components) ||
		a.Linked != b.Linked || !slices.Equal(a.Notes, b.Notes) || a.HandOff != b.HandOff ||
		a.NoteAttempts != b.NoteAttempts || a.PostAttempts != b.PostAttempts || a.LinkAttempts != b.LinkAttempts || a.TeamsSent != b.TeamsSent ||
		a.TeamsAttempts != b.TeamsAttempts || a.TeamsThreadPosted != b.TeamsThreadPosted || a.TeamsThreadFailed != b.TeamsThreadFailed || a.Failures != b.Failures ||
		a.Attempts != b.Attempts || a.PR != b.PR || a.Kind != b.Kind || a.Risk != b.Risk || a.Plan != b.Plan || a.PlanBaseSHA != b.PlanBaseSHA || !task.EqualPlanTargets(a.PlanTargets, b.PlanTargets) || a.PriorPlan != b.PriorPlan || a.PriorTicket != b.PriorTicket || !task.EqualPlanTargets(a.PriorTargets, b.PriorTargets) || !slices.Equal(a.Questions, b.Questions) ||
		!slices.Equal(a.Discussion, b.Discussion) || !a.AskedAt.Equal(b.AskedAt) || !a.AskedLocalAt.Equal(b.AskedLocalAt) ||
		a.ApprovedLocally != b.ApprovedLocally || a.Resume != b.Resume || a.KeepPlan != b.KeepPlan || a.UnverifiedCheckpoint != b.UnverifiedCheckpoint || a.Replans != b.Replans || a.Tokens != b.Tokens || a.Reviews != b.Reviews || !a.CountedAt.Equal(b.CountedAt) ||
		!slices.Equal(a.Runs, b.Runs) || a.Total != b.Total ||
		!slices.EqualFunc(a.PRReviews, b.PRReviews, func(x, y store.PRReviewEvent) bool {
			return x.At.Equal(y.At) && x.Stats == y.Stats
		}) ||
		!slices.Equal(a.PRReviewHeadSHAs, b.PRReviewHeadSHAs) ||
		!slices.Equal(a.PRReviewThreadIDs, b.PRReviewThreadIDs) ||
		!slices.Equal(a.PRReviewDispositions, b.PRReviewDispositions) ||
		!a.OwnerActivityAt.Equal(b.OwnerActivityAt) || !a.ReadFailingSince.Equal(b.ReadFailingSince) || a.CancelPending != b.CancelPending ||
		a.UnlabelPending != b.UnlabelPending || a.SuppressRepickup != b.SuppressRepickup || !a.RetryAfter.Equal(b.RetryAfter)
}

// usesModel reports whether a record's next step calls a model.
func (o *Orchestrator) usesModel(r store.Record) bool {
	if IsSchedule(r) {
		return false
	}
	return (r.State == store.Found && o.Triager != nil) || (r.State == store.Triaged && o.Planner != nil)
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

func (o *Orchestrator) hydrateRecord(ctx context.Context, rec store.Record, sources []tickets.Source, extraTexts ...string) *ctxbundle.Bundle {
	if o.Hydrate == nil || IsSchedule(rec) || !hasTicket(rec) {
		return o.loadContext(rec.ID)
	}
	b, err := o.Hydrate(ctx, rec, sources, extraTexts...)
	if err != nil {
		return o.loadContext(rec.ID)
	}
	return b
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

func handlesMCPHydration(v any) bool {
	h, ok := v.(CheckoutMCPHydrator)
	return ok && h.HandlesMCPHydration()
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

func (o *Orchestrator) hydrateRecordMCP(ctx context.Context, rec *store.Record, cb *ctxbundle.Bundle, now time.Time) *ctxbundle.Bundle {
	if o.HydrateMCP == nil || IsSchedule(*rec) || !hasTicket(*rec) {
		return cb
	}
	updated, sr, outcome, err := o.HydrateMCP(ctx, *rec, cb)
	if sr != nil {
		o.recordStageRun(rec, store.StageHydrate, defaultHydrateOutcome(outcome, err), sr, now)
	}
	if updated != nil {
		return updated
	}
	return cb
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
