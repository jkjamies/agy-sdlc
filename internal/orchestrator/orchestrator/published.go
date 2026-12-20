package orchestrator

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
	"github.com/jkjamies/agy-sdlc/internal/publisher/flow"
	"github.com/jkjamies/agy-sdlc/internal/publisher/publish"
)

func (o *Orchestrator) step(ctx context.Context, rec *store.Record, sources []tickets.Source) error {
	if rec.CancelPending && !rec.State.Final() && rec.PR == 0 {
		settled, err := o.settlePendingCancel(rec)
		if err != nil || !settled {
			return err
		}
	}
	now := o.Now()
	switch rec.State {
	case store.Found:
		return o.stepFound(ctx, rec, sources, now)
	case store.Triaged:
		return o.stepTriaged(ctx, rec, sources, now)
	case store.Reproducing:
		return o.stepReproducing(ctx, rec, sources, now)
	case store.Planned:
		return o.stepPlanned(ctx, rec, sources, now)
	case store.Approval:
		return o.approval(ctx, rec, sources)
	case store.Queued, store.Fixing:
		return o.stepQueuedOrFixing(ctx, rec, sources, now)
	case store.Verified:
		return o.stepVerified(ctx, rec, sources, now)
	case store.Dropped:
		return o.stepDropped(ctx, rec, now)
	case store.Published, store.Waiting:
		return o.stepPublishedOrWaiting(ctx, rec, sources, now)
	case store.Merged, store.Closed:
		if rec.CancelPending {
			return o.cancelSettledTask(rec, true)
		}
	}
	return nil
}

func (o *Orchestrator) stepFound(ctx context.Context, rec *store.Record, sources []tickets.Source, now time.Time) error {
	if IsSchedule(*rec) {
		if err := o.start(ctx, rec, "scheduled prompt"); err != nil {
			return o.stepFailed(rec, "starting scheduled prompt", stepFailures, err)
		}
		rec.Failures = 0
		return nil
	}
	if o.Pool != nil {
		return o.stepFoundAsync(ctx, rec, sources, now)
	}
	return o.stepFoundSync(ctx, rec, sources, now)
}

func (o *Orchestrator) stepTriaged(ctx context.Context, rec *store.Record, sources []tickets.Source, now time.Time) error {
	if o.needsRepro(*rec) {
		if o.isPaused() {
			return nil
		}
		return o.startRepro(ctx, rec, now)
	}
	if o.Pool != nil {
		return o.stepTriagedAsync(ctx, rec, sources, now)
	}
	return o.stepTriagedSync(ctx, rec, sources, now)
}

func approvalRequirement(rec store.Record, needsApproval func(store.Record) bool) (string, bool) {
	if n := len(rec.Questions); n > 0 {
		if n == 1 {
			return "1 open question needs the owner's answer or approval", true
		}
		return fmt.Sprintf("%d open questions need the owner's answer or approval", n), true
	}
	if needsApproval != nil && needsApproval(rec) {
		return fmt.Sprintf("%s work at %s risk needs the owner's approval", rec.Kind, rec.Risk), true
	}
	return "", false
}

func (o *Orchestrator) stepPlanned(ctx context.Context, rec *store.Record, sources []tickets.Source, now time.Time) error {
	if rec.Resume || rec.KeepPlan {
		return o.resumePlanned(ctx, rec, sources)
	}
	if why, ok := approvalRequirement(*rec, o.NeedsApproval); ok {
		rec.AskedAt, rec.AskedLocalAt, rec.ApprovedLocally = time.Time{}, time.Time{}, false
		rec.Move(store.Approval, why, now)
		return o.ask(ctx, rec, sources)
	}
	return o.start(ctx, rec, "handed to the worker")
}

func (o *Orchestrator) stepQueuedOrFixing(ctx context.Context, rec *store.Record, sources []tickets.Source, now time.Time) error {
	closed, linkErr := o.checkFixingPRClosed(ctx, rec, sources, now)
	if closed {
		return linkErr
	}
	if handled, err := o.stepRetryCooldown(ctx, rec, now); handled {
		return err
	}
	// The worker's result arrives through collect. A task that is neither
	// queued nor finished was lost, and goes back in, within its limit.
	// A result that arrived since collect ran is the next pass's.
	pending, err := o.Queue.Pending(rec.Task.ID)
	if err != nil {
		return errors.Join(linkErr, err)
	}
	if pending {
		o.checkpointProgress(rec)
		return linkErr
	}
	if finished, err := o.Queue.Finished(rec.Task.ID); err != nil || finished {
		return errors.Join(linkErr, err)
	}
	return errors.Join(linkErr, o.handleLostTask(ctx, rec, now))
}

func (o *Orchestrator) checkFixingPRClosed(ctx context.Context, rec *store.Record, sources []tickets.Source, now time.Time) (bool, error) {
	if rec.State != store.Fixing || rec.PR == 0 {
		return false, nil
	}
	linkErr := o.link(ctx, rec, sources)
	if state, err := o.GitHub.State(ctx, rec.Ticket.Repo, rec.Account, rec.PR); err == nil {
		o.observePRBeforeClose(ctx, rec, state, now)
		if closePR(rec, state, now) {
			rec.Applied = ""
			return true, errors.Join(linkErr, o.cancelSettledTask(rec, false))
		}
	}
	return false, linkErr
}

func (o *Orchestrator) stepRetryCooldown(ctx context.Context, rec *store.Record, now time.Time) (bool, error) {
	if rec.State != store.Queued || rec.RetryAfter.IsZero() {
		return false, nil
	}
	if now.Before(rec.RetryAfter) {
		return true, nil
	}
	pending, err := o.Queue.Pending(rec.Task.ID)
	if err != nil || pending {
		return true, err
	}
	if finished, err := o.Queue.Finished(rec.Task.ID); err != nil || finished {
		return true, err
	}
	return true, o.dispatch(ctx, rec, store.Queued, "retry cooldown elapsed; queued again")
}

func (o *Orchestrator) handleLostTask(ctx context.Context, rec *store.Record, now time.Time) error {
	o.finalizeLostProgress(rec)
	if rec.State == store.Fixing {
		return o.failFix(rec, "the fix round left the queue without a result")
	}
	if rec.Attempts >= o.maxAttempts() {
		rec.RetryAfter = time.Time{}
		rec.Resume = false
		queueNote(rec, fmt.Sprintf("The agent stopped: its task was lost %d times.", rec.Attempts), "")
		rec.Move(store.Waiting, fmt.Sprintf("the task left the queue without a result %d times", rec.Attempts), now)
		return nil
	}
	if delay := o.retryDelay(rec.Attempts); delay > 0 {
		rec.RetryAfter = now.Add(delay)
		rec.Move(store.Queued, fmt.Sprintf("the task left the queue without a result; waiting %s before retry", delay), now)
		return nil
	}
	return o.dispatch(ctx, rec, store.Queued, "the task left the queue without a result; queued again")
}

func (o *Orchestrator) stepVerified(ctx context.Context, rec *store.Record, sources []tickets.Source, now time.Time) error {
	if rec.Task.Kind == task.KindResolve && rec.PR != 0 {
		state, err := o.GitHub.State(ctx, rec.Ticket.Repo, rec.Account, rec.PR)
		if err != nil {
			return o.stepFailed(rec, "reading pull request state", publishFailures, err)
		}
		o.observePRBeforeClose(ctx, rec, state, now)
		if closePR(rec, state, now) {
			return o.link(ctx, rec, sources)
		}
	}
	p, err := o.GitHub.Publish(ctx, rec.Account, rec.Task)
	if errors.Is(err, flow.ErrAlreadyPublished) {
		err = nil // a pass that published, then stopped before saving the record
	}
	if rec.Task.Kind == task.KindNew && p.PR != 0 {
		// Kept even when a later step failed: the pull request is open,
		// so a handoff goes on it, and a retry can't start the ticket
		// over beside it.
		rec.PR, rec.PRURL = p.PR, p.URL
	}
	if applyResolvePublishConflict(rec, err, now) {
		return nil
	}
	if rec.Task.Kind == task.KindResolve {
		applyPublishedReviewStats(rec, p, rec.Task.ID, now)
	}
	if err != nil {
		return o.stepFailedWith(rec, "publishing", publishFailures, err, p.HandedOff)
	}
	if !applyPublishOutcome(rec, p, now) {
		return nil
	}
	// Link at once, as a courtesy; a failure is retried later and holds
	// nothing back.
	return o.link(ctx, rec, sources)
}

func applyResolvePublishConflict(rec *store.Record, err error, now time.Time) bool {
	if err == nil || rec.Task.Kind != task.KindResolve {
		return false
	}
	if errors.Is(err, flow.ErrPRNotOpen) {
		rec.Failures = 0
		rec.Move(store.Published, "the pull request was no longer open when publishing, so nothing was published, and the pull request is read again: "+err.Error(), now)
		return true
	}
	if errors.Is(err, publish.ErrBranchMoved) {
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
		return true
	}
	return false
}

func applyPublishOutcome(rec *store.Record, p flow.Published, now time.Time) bool {
	rec.Failures = 0
	if rec.NoPR {
		rec.PRReview = nil
		short := p.Commit
		if len(short) > 7 {
			short = short[:7]
		}
		why := fmt.Sprintf("pushed %s to %s (no pull request)", short, p.Branch)
		if p.Unreviewed != "" {
			why += "; no CodeRabbit review covers it: " + p.Unreviewed
		}
		rec.Move(store.Merged, why, now)
		return false
	}
	if p.HandedOff {
		why := handoffWhy(p)
		if rec.Task.Kind == task.KindNew {
			detail := handoffDetail(p, true, why)
			if rec.Ticket.Source != task.SourceGitHub && publish.IsPullURL(rec.PRURL) {
				lead := "The agent opened " + rec.PRURL + ", waiting for a person."
				if p.Draft {
					lead = "The agent opened " + rec.PRURL + " as a draft waiting for a person."
				}
				queueNote(rec, lead, detail)
			} else {
				notePRHandoff(rec, detail)
			}
		} else {
			fallback := "One or more review items on the pull request need the owner's decision."
			if after, ok := strings.CutPrefix(rec.Reason, "the fix round needs a person: "); ok && strings.TrimSpace(after) != "" {
				fallback = after
			}
			notePRHandoff(rec, handoffDetail(p, false, fallback))
		}
		if rec.Task.Kind == task.KindNew {
			rec.PRReview = initialPublishedPRReview(p.Draft)
		}
		rec.Move(store.Waiting, why, now)
		// An unreviewed change's pull request is new, so it is linked at
		// once, as any is; a fix round's was linked when it opened.
		return true
	}
	why := fmt.Sprintf("pushed %s", p.Commit)
	if p.Commit == "" {
		// A fix round that answered its threads without a change.
		why = "answered the review threads without a change"
	}
	if rec.Task.Kind == task.KindNew {
		notePROpened(rec, p.Draft)
		rec.PRReview = initialPublishedPRReview(p.Draft)
	}
	rec.Move(store.Published, why, now)
	return true
}

func (o *Orchestrator) stepDropped(ctx context.Context, rec *store.Record, now time.Time) error {
	if rec.PR == 0 {
		return nil
	}
	state, err := o.GitHub.State(ctx, rec.Ticket.Repo, rec.Account, rec.PR)
	if err != nil {
		return nil
	}
	switch state {
	case flow.PRMerged:
		o.observePRBeforeClose(ctx, rec, state, now)
		rec.Move(store.Merged, "the pull request merged", now)
	case flow.PRClosed:
		o.observePRBeforeClose(ctx, rec, state, now)
		rec.Move(store.Closed, "the pull request closed without merging", now)
	}
	return nil
}

func (o *Orchestrator) stepPublishedOrWaiting(ctx context.Context, rec *store.Record, sources []tickets.Source, now time.Time) error {
	if rec.PR == 0 {
		if handled, err := o.stepWaitingRepro(ctx, rec, sources, now); handled || err != nil {
			return err
		}
		return o.revisit(ctx, rec, sources)
	}
	// Linking is a courtesy: GitHub links the pull request through
	// "Closes" anyway. It never holds the review loop back.
	linkErr := o.link(ctx, rec, sources)
	state, err := o.GitHub.State(ctx, rec.Ticket.Repo, rec.Account, rec.PR)
	if err != nil {
		return errors.Join(linkErr, o.readFailed(rec, err))
	}
	o.observePRBeforeClose(ctx, rec, state, now)
	if closePR(rec, state, now) {
		return linkErr
	}
	if rec.HandOff != "" {
		return linkErr // the handoff goes out first
	}
	if rec.State == store.Published && !rec.RetryAfter.IsZero() {
		if now.Before(rec.RetryAfter) {
			return linkErr
		}
		rec.RetryAfter = time.Time{}
	}
	plan, err := o.GitHub.PlanRound(ctx, rec.Ticket.Repo, rec.Account, rec.PR, taskRisk(rec.Risk))
	acted := plan.Task != nil || plan.HandedOff || plan.Promoted || plan.MarkedReady || plan.Asked || plan.Unlabeled
	if err != nil && !acted {
		return errors.Join(linkErr, o.planRoundFailed(rec, err))
	}
	var planErr error
	if err != nil {
		planErr = fmt.Errorf("plan a fix round: %w", err)
	}
	effect := applyPlanRound(rec, plan, now)
	var notifyErr error
	if effect.notifyReady {
		notifyErr = errors.Join(notifyErr, o.notify(ctx, *rec, "is ready for review", effect.readyMsg))
	}
	if effect.notifyReview {
		notifyErr = errors.Join(notifyErr, o.notifyReview(ctx, *rec, effect.reviewWhat, effect.reviewMsg))
	}
	if effect.dispatchWhy != "" {
		if rec.Task.Context == nil && (rec.Task.PR == nil || !rec.Task.PR.IsPureSync()) {
			rec.Task.Context = o.loadContext(rec.ID)
		}
		return errors.Join(linkErr, planErr, notifyErr, o.dispatch(ctx, rec, store.Fixing, effect.dispatchWhy))
	}
	return errors.Join(linkErr, planErr, notifyErr)
}

func (o *Orchestrator) planRoundFailed(rec *store.Record, err error) error {
	err = fmt.Errorf("plan a fix round: %w", err)
	if !errors.Is(err, flow.ErrActing) {
		return o.readFailed(rec, err)
	}
	// The pull request was read; acting on its review failed.
	rec.ReadFailingSince = time.Time{}
	if rec.State == store.Published {
		// Acting on the review, such as making a draft ready, that
		// keeps failing goes to a person, as publishing does. A
		// record waiting for a person is already there.
		return o.stepFailed(rec, "acting on the review", publishFailures, err)
	}
	return err
}

type planRoundEffect struct {
	dispatchWhy  string
	readyMsg     string
	notifyReady  bool
	reviewWhat   string
	reviewMsg    string
	notifyReview bool
}

func applyPlanRound(rec *store.Record, plan flow.Plan, now time.Time) planRoundEffect {
	rec.Failures, rec.ReadFailingSince = 0, time.Time{}
	applyObservedPRTelemetry(rec, plan.ReviewTelemetry, now)
	if rec.State == store.Published {
		applyOwnerActivity(rec, plan.Decision.OwnerActivityAt)
	}
	if plan.Decision.Unlabel {
		// The owner reviewed since the cap label went on, after a
		// handoff such as the spend cap's: the spend starts again.
		// Taking the label off alone doesn't.
		if rec.State == store.Waiting {
			rec.FixFailures = 0
		}
		rec.Tokens, rec.Reviews = 0, 0
		if at := plan.Decision.OwnerActivityAt; at.After(rec.OwnerActivityAt) {
			rec.OwnerActivityAt = at
		}
	}
	what, msg, notifyRev := applyHumanReview(rec, plan, now)
	eff := planRoundEffect{reviewWhat: what, reviewMsg: msg, notifyReview: notifyRev}
	switch {
	case plan.Task != nil:
		if rec.State == store.Waiting {
			// The owner's review restarted it: earlier failures don't count.
			rec.FixFailures = 0
		}
		rec.Task, rec.Attempts = *plan.Task, 0
		if rec.Task.VerificationPlan == nil && rec.VerificationPlan != nil {
			rec.Task.VerificationPlan = rec.VerificationPlan.Clone()
		}
		if rec.Task.VerificationPlan != nil && rec.Task.ReproFlow == "" && rec.Repro != nil && rec.Repro.Status == uiverify.ReproStatusReproduced && rec.Repro.FlowYAML != "" {
			rec.Task.ReproFlow = rec.Repro.FlowYAML
		}
		kind := "fix round"
		if plan.Task.PR != nil && plan.Task.PR.IsPureSync() {
			kind = "base sync"
		}
		eff.dispatchWhy = fmt.Sprintf("%s %d: %s", kind, plan.Task.PR.Round, plan.Reason)
	case plan.HandedOff && rec.State != store.Waiting:
		notePRHandoff(rec, plan.Reason)
		rec.Move(store.Waiting, plan.Reason, now)
	case plan.Promoted:
		// Step 2 completed: reviewers are requested and the ready note is posted.
		notePRReady(rec, plan.Reason)
		rec.Move(store.Published, plan.Reason, now)
		eff.readyMsg = strings.TrimPrefix(plan.Reason, "ready for review: ")
		eff.notifyReady = true
	case plan.MarkedReady:
		// Step 1 completed: draft is ready for review, awaiting CodeRabbit before reviewer handoff.
		rec.Move(store.Published, plan.Reason, now)
	case plan.Asked:
		// CodeRabbit was asked to review or verify the ready pull request.
		rec.Move(store.Published, plan.Reason, now)
	case plan.Unlabeled:
		// The owner lifted the cap label with a bare review or comment.
		rec.Move(store.Published, plan.Reason, now)
	}
	return eff
}

func (o *Orchestrator) settlePendingCancel(rec *store.Record) (bool, error) {
	taskID := cmp.Or(rec.Task.ID, rec.ID)
	if o.Queue != nil && taskID != "" {
		pending, err := o.Queue.Pending(taskID)
		if err != nil {
			return false, err
		}
		if pending {
			if _, err := o.Queue.Cancel(taskID); err != nil {
				return false, err
			}
			return false, nil
		}
		finished, err := o.Queue.Finished(taskID)
		if err != nil {
			return false, err
		}
		if finished {
			return false, nil
		}
	}
	if rec.UnlabelPending != "" && !reconcileDropLabel(rec) {
		return false, nil
	}
	rec.CancelPending = false
	if rec.Task.Kind == task.KindRepro && rec.State != store.Reproducing {
		rec.Task = task.Task{}
	}
	if err := o.Table.Put(*rec); err != nil {
		return false, err
	}
	return true, nil
}

// reconcileDropLabel keeps the pre-PR cancel barrier set for ticket-backed
// records while a remote label-removal outcome is unknown. A source read
// showing the label still present cannot rule out an in-flight write committing
// later, so CancelPending and UnlabelPending stay persisted (blocking Publish
// and Reset) until Cancel retries and confirms completion.
func reconcileDropLabel(rec *store.Record) bool {
	if !hasTicket(*rec) {
		rec.UnlabelPending = ""
		return true
	}
	return false
}

func (o *Orchestrator) clearCancelledState(rec *store.Record) error {
	if o.ClearState == nil {
		return nil
	}
	if err := o.ClearState(*rec); err != nil {
		rec.CancelPending = true
		return fmt.Errorf("clear cancelled state: %w", err)
	}
	return nil
}

func (o *Orchestrator) cancelSettledTask(rec *store.Record, checkPending bool) error {
	isPrePRClosed := rec.State == store.Closed && rec.PR == 0
	taskID := rec.Task.ID
	if taskID == "" && isPrePRClosed {
		taskID = rec.ID
	}
	if taskID == "" || o.Queue == nil {
		if isPrePRClosed {
			if err := o.clearCancelledState(rec); err != nil {
				return err
			}
		}
		rec.CancelPending = false
		return nil
	}
	if !checkPending {
		if _, err := o.Queue.Cancel(taskID); err != nil {
			rec.CancelPending = true
			return fmt.Errorf("cancel fix round: %w", err)
		}
		rec.CancelPending = false
		return nil
	}
	pending, err := o.Queue.Pending(taskID)
	if err != nil {
		rec.CancelPending = true
		return fmt.Errorf("check fix round in queue: %w", err)
	}
	if pending {
		if _, err := o.Queue.Cancel(taskID); err != nil {
			rec.CancelPending = true
			return fmt.Errorf("cancel fix round: %w", err)
		}
		rec.CancelPending = isPrePRClosed
		return nil
	}
	if isPrePRClosed {
		finished, err := o.Queue.Finished(taskID)
		if err != nil {
			rec.CancelPending = true
			return fmt.Errorf("check cancelled task in queue: %w", err)
		}
		if finished {
			rec.CancelPending = true
			return nil
		}
		if err := o.clearCancelledState(rec); err != nil {
			return err
		}
	}
	rec.CancelPending = false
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
	rec.RetryAfter = time.Time{}
	rec.HandOff, rec.PostAttempts = why, 0
	notePRHandoff(rec, why)
	rec.Move(store.Waiting, why, now)
	return err
}

// stepFailed counts a step's failure, and after limit failures in a row
// hands the record to a person.
func (o *Orchestrator) stepFailed(rec *store.Record, step string, limit int, err error) error {
	return o.stepFailedWith(rec, step, limit, err, false)
}

func (o *Orchestrator) stepFailedWith(rec *store.Record, step string, limit int, err error, prHandedOff bool) error {
	rec.Failures++
	if rec.Failures < limit {
		return fmt.Errorf("%s: %w", step, err)
	}
	why := fmt.Sprintf("%s failed %d times: %v", step, rec.Failures, err)
	rec.Failures = 0
	rec.RetryAfter = time.Time{}
	if rec.PR != 0 {
		if !prHandedOff {
			rec.HandOff, rec.PostAttempts = why, 0
		}
		notePRHandoff(rec, why)
	} else {
		rec.Resume, rec.KeepPlan, rec.UnverifiedCheckpoint = false, false, false
		rec.Task.Resume = false
		queueNote(rec, fmt.Sprintf("The agent stopped: %s failed %d times.", step, limit), err.Error())
	}
	rec.Move(store.Waiting, why, o.Now())
	return fmt.Errorf("%s: %w", step, err)
}

// taskRisk normalizes a record's triage risk onto the worker's task contract.
// Untriaged or "unknown" values become "" so the worker runs its single local
// CLI review pass.
func taskRisk(risk string) string {
	switch strings.ToLower(strings.TrimSpace(risk)) {
	case task.RiskLow:
		return task.RiskLow
	case task.RiskMedium:
		return task.RiskMedium
	case task.RiskHigh:
		return task.RiskHigh
	default:
		return ""
	}
}

// start turns a ready record into a task for the worker.
func (o *Orchestrator) start(ctx context.Context, rec *store.Record, why string) error {
	cfg, err := o.Repos(rec.Ticket.Repo)
	if err != nil {
		return err
	}
	if rec.Account == "" && cfg.Account != "" {
		rec.Account = cfg.Account
	}
	baseRef := cfg.BaseBranch
	var schedBranch string
	if rec.NoPR {
		schedBranch = ScheduleBranchFor(ScheduleID(*rec))
		exists, err := o.branchExistsFor(ctx, cmp.Or(rec.Account, cfg.Account), cfg, schedBranch)
		if err != nil {
			return fmt.Errorf("check branch %s: %w", schedBranch, err)
		}
		if exists {
			baseRef = schedBranch
		}
	}
	resumed := rec.Resume
	rec.Task = task.Task{
		ID: rec.ID, Kind: task.KindNew, Repo: cfg.Name, BaseRef: baseRef,
		Risk: taskRisk(rec.Risk),
		Ticket: task.Ticket{Source: rec.Ticket.Source, Key: rec.Ticket.Key, URL: rec.Ticket.URL,
			Title: rec.Ticket.Title, Body: rec.Ticket.Body},
		Plan:             rec.Plan,
		PlanBaseSHA:      rec.PlanBaseSHA,
		PlanTargets:      task.ClonePlanTargets(rec.PlanTargets),
		VerificationPlan: rec.VerificationPlan.Clone(),
		Questions:        cleanTaskQuestions(rec.Questions),
		Discussion:       slices.Clone(rec.Discussion),
		Context:          o.loadContext(rec.ID),
		Resume:           resumed,
		Budget:           cfg.Budget,
		NoPR:             rec.NoPR,
		ScheduleBranch:   schedBranch,
		Issued:           o.Now(),
	}
	if rec.Repro != nil && rec.Repro.Status == "reproduced" {
		rec.Task.ReproFlow = rec.Repro.FlowYAML
		rec.Task.ReproSummary = rec.Repro.Summary
		rec.Task.ReproScreenshots = slices.Clone(rec.Repro.Screenshots)
	}
	full := cfg.WithDefaults()
	full.Account = cmp.Or(rec.Account, full.Account)
	if err := full.Validate(); err != nil {
		return fmt.Errorf("repo config %s: %w", cfg.Name, err)
	}
	rec.Task.RepoConfig = full
	rec.Task.ApplyDefaults()
	if err := rec.Task.Validate(); err != nil {
		return fmt.Errorf("task: %w", err)
	}
	rec.Attempts = 0
	again := slices.ContainsFunc(rec.History, func(e store.Event) bool { return e.To == store.Queued })
	if err := o.dispatch(ctx, rec, store.Queued, why); err != nil {
		return err
	}
	if rec.State == store.Queued {
		rec.PriorPlan, rec.PriorTicket, rec.PriorTargets, rec.PriorVerificationPlan = "", "", nil, nil
	}
	// A note already waiting, such as why a run stopped before, is kept,
	// and this one isn't posted: the earlier note matters more than a
	// pickup notice. A continued run keeps quiet rather than posting a
	// duplicate pickup notice.
	if o.PickedUp && !resumed && rec.State == store.Queued && len(rec.Notes) == 0 {
		lead := "The agent picked this up. Its pull request will be linked here once its change passes the repo's checks and review."
		if again {
			lead = "The agent picked this up again, from the start."
		}
		queueNote(rec, lead, "")
	}
	return nil
}

func cleanTaskQuestions(questions []string) []string {
	var out []string
	for _, q := range questions {
		if trimmed := strings.TrimSpace(q); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func (o *Orchestrator) holdOverSpent(rec *store.Record, cfg repoconfig.Config) bool {
	over := overSpent(rec, cfg)
	if over == "" {
		return false
	}
	why := "The ticket's spend cap is reached: " + over + "."
	if rec.PR != 0 {
		if rec.State == store.Waiting && strings.HasPrefix(rec.Reason, "The ticket's spend cap is reached:") {
			return true
		}
		rec.HandOff, rec.PostAttempts = why, 0
		notePRHandoff(rec, why)
	} else {
		rec.Resume, rec.KeepPlan, rec.UnverifiedCheckpoint = false, false, false
		rec.Task.Resume = false
		queueNote(rec, "The agent stopped: this ticket's spend cap is reached.", over)
	}
	rec.RetryAfter = time.Time{}
	rec.Move(store.Waiting, why, o.Now())
	return true
}

func (o *Orchestrator) holdRepoOverSpent(rec *store.Record) bool {
	if o.Repos == nil || rec.Ticket.Repo == "" {
		return false
	}
	cfg, err := o.Repos(rec.Ticket.Repo)
	if err != nil {
		return false
	}
	return o.holdOverSpent(rec, cfg)
}

// dispatch queues the record's task, unless it is already queued.
func (o *Orchestrator) dispatch(ctx context.Context, rec *store.Record, to store.State, why string) error {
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
		if o.holdOverSpent(rec, cfg) {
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
		full := cfg.WithDefaults()
		full.Account = cmp.Or(rec.Account, full.Account)
		if err := full.Validate(); err != nil {
			return fmt.Errorf("repo config %s: %w", cfg.Name, err)
		}
		rec.Task.RepoConfig = full
		rec.Task.Budget.Model, rec.ModelWhy = m.choose(*rec, cfg)
		if full.UIVerify != nil && full.UIVerify.Enabled() {
			rec.Task.VerifyModel, _ = m.ChooseVerify(full)
			if o.VerifierConfig != nil {
				vcfg, verr := o.VerifierConfig()
				if verr != nil {
					return fmt.Errorf("read verifier config: %w", verr)
				}
				rec.Task.VerifierConfig = vcfg
			} else {
				rec.Task.VerifierConfig = nil
			}
		} else {
			rec.Task.VerifyModel = ""
			rec.Task.VerifierConfig = nil
		}
		rec.Task.Issued = o.Now()
		rec.Task.BaseSHA = ""
		rec.Task.MirrorKey = ""
		rec.Task.SeedBaseSHA = ""
		if rec.Task.Resume && o.Results != nil {
			if prev, rerr := o.Results(rec.Task.ID); rerr == nil && isHexSHA40(prev.BaseSHA) {
				rec.Task.SeedBaseSHA = prev.BaseSHA
			}
		}
		if o.PrepareMirror != nil {
			if err := o.PrepareMirror(ctx, cmp.Or(rec.Account, full.Account), full, &rec.Task); err != nil {
				return fmt.Errorf("prepare mirror: %w", err)
			}
		}
		fitTaskContext(&rec.Task)
		if rec.Task.Kind == task.KindResolve {
			if !flow.FitResolveTask(&rec.Task) {
				return fmt.Errorf("resolve task %s exceeds queue item cap (%d bytes)", rec.Task.ID, queue.MaxItem)
			}
		} else if !taskContextFits(rec.Task) {
			return fmt.Errorf("task %s exceeds queue item cap (%d bytes)", rec.Task.ID, queue.MaxItem)
		}
		if err := o.Queue.Push(rec.Task); err != nil {
			return err
		}
		rec.Attempts++
	}
	rec.RetryAfter = time.Time{}
	rec.KeepPlan = false
	if !rec.Task.Resume {
		rec.UnverifiedCheckpoint = false
	}
	rec.Move(to, why, o.Now())
	return nil
}

func isHexSHA40(s string) bool {
	if len(s) != 40 {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func fitTaskContext(t *task.Task) {
	if t.Context == nil {
		return
	}
	if taskContextFits(*t) {
		return
	}
	for _, limit := range []int{16 << 10, 4 << 10, 1 << 10} {
		bounded := t.Context.InlineBounded(limit)
		t.Context = &bounded
		if taskContextFits(*t) {
			return
		}
	}
	if len(t.Context.Attachments) > 0 {
		trimmed := ctxbundle.Bundle{
			Version:     1,
			RecordID:    t.Context.RecordID,
			Attachments: slices.Clone(t.Context.Attachments),
		}
		t.Context = &trimmed
		if taskContextFits(*t) {
			return
		}
	}
	t.Context = nil
}

func taskContextFits(t task.Task) bool {
	item := queue.Item{Task: t, Enqueued: t.Issued, Claims: 3}
	b, err := queue.EncodeItem(item)
	if err != nil || len(b) > queue.MaxItem {
		return false
	}
	if t.Context == nil {
		return true
	}
	cb, err := json.Marshal(t.Context)
	return err == nil && len(cb) <= ctxbundle.MaxInlineJSONBytes
}

func closePR(rec *store.Record, state flow.PRState, now time.Time) bool {
	if state != flow.PRMerged && state != flow.PRClosed {
		return false
	}
	rec.Failures, rec.ReadFailingSince, rec.RetryAfter, rec.HandOff, rec.PostAttempts = 0, time.Time{}, time.Time{}, "", 0
	if state == flow.PRMerged {
		notePRMerged(rec)
		rec.Move(store.Merged, "the pull request merged", now)
		return true
	}
	notePRClosed(rec)
	rec.Move(store.Closed, "the pull request closed without merging", now)
	return true
}

type holdClause struct {
	lead string
	cont string
	text string
}

func handoffWhy(p flow.Published) string {
	var parts []holdClause
	if p.Bypassed != "" {
		parts = append(parts, holdClause{lead: "bypassed CodeRabbit findings", cont: "bypassed CodeRabbit findings", text: p.Bypassed})
	}
	if p.Protected != "" {
		parts = append(parts, holdClause{lead: "modified review-held files", cont: "modified review-held files", text: p.Protected})
	}
	if p.Unreviewed != "" {
		if len(parts) == 0 {
			return "handed to the owner on the pull request, which no CodeRabbit review covers: " + p.Unreviewed
		}
		return "handed to the owner on the pull request, which no CodeRabbit review covers (" + p.Unreviewed + ") and with " + joinHoldClauses(parts)
	}
	if len(parts) == 0 {
		return "handed to the owner on the pull request"
	}
	return "handed to the owner on the pull request with " + joinHoldClauses(parts)
}

func handoffDetail(p flow.Published, isNew bool, fallback string) string {
	var parts []holdClause
	if p.Unreviewed != "" {
		lead := "No CodeRabbit review covers the latest round"
		if isNew {
			lead = "No CodeRabbit review covers this change"
		}
		parts = append(parts, holdClause{lead: lead, cont: lead, text: p.Unreviewed})
	}
	if p.Bypassed != "" {
		parts = append(parts, holdClause{
			lead: "Blocking CodeRabbit CLI findings were bypassed for manual review",
			cont: "blocking CodeRabbit CLI findings were bypassed for manual review",
			text: p.Bypassed,
		})
	}
	if p.Protected != "" {
		parts = append(parts, holdClause{
			lead: "Modified review-held files require manual review",
			cont: "modified review-held files require manual review",
			text: p.Protected,
		})
	}
	if len(parts) == 0 {
		return fallback
	}
	return joinHoldClauses(parts)
}

func joinHoldClauses(parts []holdClause) string {
	if len(parts) == 1 {
		return parts[0].lead + ": " + parts[0].text
	}
	if len(parts) == 2 {
		return parts[0].lead + " (" + parts[0].text + ") and " + parts[1].cont + ": " + parts[1].text
	}
	var b strings.Builder
	b.WriteString(parts[0].lead + " (" + parts[0].text + ")")
	for _, part := range parts[1 : len(parts)-1] {
		b.WriteString(", " + part.cont + " (" + part.text + ")")
	}
	last := parts[len(parts)-1]
	b.WriteString(", and " + last.cont + ": " + last.text)
	return b.String()
}
