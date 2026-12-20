package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/publisher/publish"
)

// collect applies the worker's results. A result moves a record only when
// the record is waiting for that very task: a stale result, a forged one,
// or one already applied is dropped. So applying a result twice is safe.
func (o *Orchestrator) collect(ctx context.Context) error {
	var errs []error
	results, names, resErr := o.Queue.Results()
	if resErr != nil {
		errs = append(errs, resErr)
	}
	if len(results) == 0 {
		return errors.Join(errs...)
	}
	recs, listErr := o.Table.List()
	if listErr != nil {
		errs = append(errs, listErr)
		if len(recs) == 0 {
			return errors.Join(errs...)
		}
	}
	for i, r := range results {
		rec := waiting(recs, r.TaskID)
		if rec == nil {
			if err := o.collectUnmatched(recs, r, names[i], listErr); err != nil {
				errs = append(errs, err)
			}
			continue
		}
		// A report the record already took, on a pass that saved it but
		// couldn't acknowledge the report, is acknowledged and nothing more:
		// a retry reuses its task's ID, so the record still waits for it.
		if rec.Applied == names[i] || (rec.CancelPending && rec.PR == 0) || staleReproDone(*rec, r) {
			if err := o.Queue.Ack(names[i]); err != nil {
				errs = append(errs, err)
			}
			continue
		}
		before := *rec
		if err := o.apply(ctx, rec, r); err != nil {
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

func (o *Orchestrator) collectUnmatched(recs []store.Record, r queue.Done, name string, listErr error) error {
	if s := settledFixing(recs, r.TaskID); s != nil {
		if s.Applied != name {
			o.count(s, r)
			s.Applied = name
			if err := o.Table.Put(*s); err != nil {
				return err
			}
		}
		return o.Queue.Ack(name)
	}
	if listErr != nil {
		// The table list was incomplete, so an unmatched report may
		// belong to a record that failed to read; leave it queued.
		return nil
	}
	return o.Queue.Ack(name)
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
		if (r.State == store.Queued && r.Task.Kind == task.KindNew) || (r.State == store.Fixing && r.Task.Kind == task.KindResolve) || (r.State == store.Reproducing && r.Task.Kind == task.KindRepro) {
			return r
		}
	}
	return nil
}

// settledFixing finds a non-pruned pull-request record that moved directly from
// Fixing to Merged or Closed so a late report for id can still count its
// valid result.json usage and be acknowledged without reopening the record.
func settledFixing(recs []store.Record, id string) *store.Record {
	if id == "" {
		return nil
	}
	for i := range recs {
		r := &recs[i]
		if r.Task.ID != id || r.Task.Kind != task.KindResolve || r.Pruned {
			continue
		}
		if (r.State == store.Merged || r.State == store.Closed) && leftFixing(*r) {
			return r
		}
	}
	return nil
}

func leftFixing(rec store.Record) bool {
	for i := len(rec.History) - 1; i >= 0; i-- {
		e := rec.History[i]
		if e.From != e.To {
			return e.From == store.Fixing && e.To == rec.State
		}
	}
	return false
}

// apply moves a record on from the worker's result. It only changes the
// record: messages it needs are saved with it and posted later.
func (o *Orchestrator) apply(ctx context.Context, rec *store.Record, r queue.Done) error {
	o.count(rec, r)
	now := o.Now()
	if rec.Task.Kind == task.KindRepro {
		return o.applyRepro(rec, r, now)
	}
	fix := rec.Task.Kind == task.KindResolve
	reason := publish.Scrub(r.Reason)
	switch r.Outcome {
	case task.ReadyForPR, task.Unreviewed:
		applyVerified(rec, reason, now)
		return nil
	case task.NeedsHuman:
		applyNeedsHuman(rec, fix, reason, now)
		return nil
	case task.Failed:
		return o.applyFailed(ctx, rec, r, fix, reason, now)
	case task.Cancelled:
		applyCancelled(rec, fix, reason, now)
		return nil
	default:
		return fmt.Errorf("unknown outcome %q", r.Outcome)
	}
}

func applyVerified(rec *store.Record, reason string, now time.Time) {
	// An unreviewed change goes up too, as a draft for the owner: its
	// checks passed, and only the review didn't happen.
	rec.Failures, rec.Resume, rec.KeepPlan, rec.UnverifiedCheckpoint = 0, false, false, false
	rec.RetryAfter = time.Time{}
	rec.Task.Resume = false
	rec.Move(store.Verified, "the worker verified the change: "+reason, now)
}

func applyNeedsHuman(rec *store.Record, fix bool, reason string, now time.Time) {
	rec.RetryAfter = time.Time{}
	if fix {
		// Publishing a fix round that needs a person hands the pull
		// request to the owner, with the agent's notes.
		rec.KeepPlan, rec.UnverifiedCheckpoint = false, false
		rec.Move(store.Verified, "the fix round needs a person: "+reason, now)
		return
	}
	rec.Resume, rec.KeepPlan, rec.UnverifiedCheckpoint = false, false, false
	rec.Task.Resume = false
	queueNote(rec, "The agent needs a person to take this ticket further.", reason)
	rec.Move(store.Waiting, "the change needs a person: "+reason, now)
}

func applyCancelled(rec *store.Record, fix bool, reason string, now time.Time) {
	rec.RetryAfter = time.Time{}
	// The owner's word, not a failure: nothing counts against it.
	if fix {
		// A fix round would be planned again on the next pass, so the
		// pull request goes to the owner, whose review starts it again.
		round := 0
		if rec.Task.PR != nil {
			round = rec.Task.PR.Round
		}
		rec.KeepPlan, rec.UnverifiedCheckpoint = false, false
		rec.HandOff = fmt.Sprintf("The owner paused fix round %d.", round)
		rec.PostAttempts = 0
		rec.Move(store.Waiting, rec.HandOff, now)
		return
	}
	rec.Resume, rec.KeepPlan, rec.UnverifiedCheckpoint = false, false, false
	rec.Task.Resume = false
	// Its reason says when: before it ran, or while it ran.
	rec.Move(store.Waiting, reason, now)
}

type failedAttemptResumeInput struct {
	wasResuming          bool
	unverifiedCheckpoint bool
	keepOutputs          bool
	hasPatchInScope      bool
	reason               string
	issued               time.Time
	res                  task.Result
	haveRes              bool
}

type failedAttemptDecision struct {
	pausePreserve        bool
	pauseLead            string
	resumeNext           bool
	unverifiedCheckpoint bool
}

func decideFailedAttemptResume(in failedAttemptResumeInput) failedAttemptDecision {
	canAutoResume := in.hasPatchInScope
	freshCheckpoint := in.haveRes && in.res.Patch != ""
	if freshCheckpoint && !in.issued.IsZero() {
		if in.res.FinishedAt.Before(in.issued) || (!in.res.StartedAt.IsZero() && in.res.StartedAt.Before(in.issued)) {
			freshCheckpoint = false
		}
	}
	if !in.wasResuming && !freshCheckpoint {
		canAutoResume = false
	}
	savedPatchFailed := strings.Contains(in.reason, "saved patch")
	applySeedFailed := in.wasResuming && ((in.keepOutputs && savedPatchFailed) || (in.haveRes && (in.res.KeptCheckpoint || (len(in.res.Rounds) == 0 && savedPatchFailed))))
	infraFail := task.IsPreCheckInfraFailure(in.reason, in.res, in.haveRes)
	unverifiedSecondFail := !in.keepOutputs && !infraFail && in.wasResuming && in.unverifiedCheckpoint && !(in.haveRes && in.res.PatchVerified)
	if applySeedFailed || unverifiedSecondFail {
		lead := "The agent paused to preserve the saved checkpoint instead of restarting from scratch."
		if applySeedFailed {
			lead = "The agent could not apply the saved checkpoint and paused to preserve it."
		}
		return failedAttemptDecision{pausePreserve: true, pauseLead: lead}
	}
	if !canAutoResume {
		return failedAttemptDecision{}
	}
	unverified := in.unverifiedCheckpoint
	if !in.keepOutputs && (!infraFail || !in.wasResuming) {
		unverified = !(in.haveRes && in.res.PatchVerified)
	}
	return failedAttemptDecision{resumeNext: true, unverifiedCheckpoint: unverified}
}

func (o *Orchestrator) applyFailed(ctx context.Context, rec *store.Record, r queue.Done, fix bool, reason string, now time.Time) error {
	if fix {
		return o.failFix(rec, "the fix round failed: "+reason)
	}
	if rec.Attempts >= o.maxAttempts() {
		rec.Resume, rec.KeepPlan, rec.UnverifiedCheckpoint = false, false, false
		rec.RetryAfter = time.Time{}
		rec.Task.Resume = false
		queueNote(rec, fmt.Sprintf("The agent failed %d times and stopped.", rec.Attempts), reason)
		rec.Move(store.Waiting, fmt.Sprintf("failed %d times: %s", rec.Attempts, reason), now)
		return nil
	}
	scope := checkpointTask(*rec)
	hasPatchInScope := o.HasPatch != nil && o.HasPatch(scope) == nil && sameTaskScope(rec.Task, scope)
	var res task.Result
	var haveRes bool
	if o.Results != nil && !r.KeepOutputs {
		if got, err := o.Results(r.TaskID); err == nil && got.TaskID == r.TaskID {
			res, haveRes = got, true
		}
	}
	dec := decideFailedAttemptResume(failedAttemptResumeInput{
		wasResuming:          rec.Task.Resume,
		unverifiedCheckpoint: rec.UnverifiedCheckpoint,
		keepOutputs:          r.KeepOutputs,
		hasPatchInScope:      hasPatchInScope,
		reason:               r.Reason,
		issued:               rec.Task.Issued,
		res:                  res,
		haveRes:              haveRes,
	})
	if dec.pausePreserve {
		rec.Resume, rec.KeepPlan, rec.UnverifiedCheckpoint = false, false, false
		rec.RetryAfter = time.Time{}
		rec.Task.Resume = false
		queueNote(rec, dec.pauseLead, reason)
		rec.Move(store.Waiting, "paused with saved checkpoint preserved: "+reason, now)
		return nil
	}
	rec.Task.Resume = dec.resumeNext
	rec.UnverifiedCheckpoint = dec.unverifiedCheckpoint
	if delay := o.retryDelay(rec.Attempts); delay > 0 {
		rec.KeepPlan = false
		rec.RetryAfter = now.Add(delay)
		rec.Move(store.Queued, fmt.Sprintf("attempt %d failed (%s); waiting %s before retry", rec.Attempts, reason, delay), now)
		return nil
	}
	return o.dispatch(ctx, rec, store.Queued, fmt.Sprintf("attempt %d failed (%s); trying again", rec.Attempts, reason))
}

// count adds what a finished run used to its record, as its result, archived
// attempt result, bounded Done telemetry, or last progress snapshot reports it.
// Every worker claim is clamped to what one run can spend, checked against
// CountedAt and clockSkew, and scrubbed before it is kept.
func (o *Orchestrator) count(rec *store.Record, r queue.Done) {
	now := o.Now()
	if !r.KeepOutputs && o.tryCountResults(rec, r.TaskID, now) {
		return
	}
	if r.KeepOutputs && o.tryCountLatestAttempt(rec, r.TaskID, now) {
		return
	}
	if r.Telemetry != nil {
		if run, ok := runFromTelemetry(rec, r, now); ok {
			applyRun(rec, run, true)
			return
		}
	}
	if o.tryCountProgress(rec, r.TaskID, string(r.Outcome), r.Finished, now) {
		return
	}
	finalizeInProgressRun(rec, r.TaskID, string(r.Outcome), r.Finished, now)
}

func (o *Orchestrator) checkpointProgress(rec *store.Record) {
	if o.Progress == nil || rec.Task.ID == "" {
		return
	}
	prog, ok, err := o.Progress(rec.Task.ID)
	if err != nil || !ok {
		return
	}
	run, ok := runFromProgress(rec, prog, o.Now(), true, "")
	if !ok {
		return
	}
	applyRun(rec, run, false)
}

func (o *Orchestrator) finalizeLostProgress(rec *store.Record) {
	now := o.Now()
	taskID := rec.Task.ID
	if o.tryCountResults(rec, taskID, now) {
		return
	}
	if o.tryCountLatestAttempt(rec, taskID, now) {
		return
	}
	if o.tryCountProgress(rec, taskID, string(task.Failed), time.Time{}, now) {
		return
	}
	finalizeInProgressRun(rec, taskID, string(task.Failed), now, now)
}

func tryCountResult(rec *store.Record, taskID string, res task.Result, now time.Time) bool {
	issued := rec.Task.Issued
	matched, verified := resultMatchesAttempt(rec, res, issued)
	if res.TaskID != taskID || !matched || !canCountAt(rec, taskID, issued, res.FinishedAt, now, verified) {
		return false
	}
	applyRun(rec, runFromResult(rec, res, rec.Task.Budget), true)
	return true
}

func (o *Orchestrator) tryCountResults(rec *store.Record, taskID string, now time.Time) bool {
	if taskID == "" || o.Results == nil {
		return false
	}
	res, err := o.Results(taskID)
	if err != nil {
		return false
	}
	return tryCountResult(rec, taskID, res, now)
}

func (o *Orchestrator) tryCountLatestAttempt(rec *store.Record, taskID string, now time.Time) bool {
	issued := rec.Task.Issued
	if taskID == "" || o.LatestAttemptResult == nil || issued.IsZero() {
		return false
	}
	res, ok, err := o.LatestAttemptResult(taskID, issued)
	if err != nil || !ok {
		return false
	}
	return tryCountResult(rec, taskID, res, now)
}

func (o *Orchestrator) tryCountProgress(rec *store.Record, taskID, outcome string, overrideFinished, now time.Time) bool {
	if taskID == "" || o.Progress == nil {
		return false
	}
	prog, ok, err := o.Progress(taskID)
	if err != nil || !ok {
		return false
	}
	run, ok := runFromProgress(rec, prog, now, false, outcome)
	if !ok {
		return false
	}
	issued := rec.Task.Issued
	if !overrideFinished.IsZero() && !overrideFinished.After(now.Add(clockSkew)) && (issued.IsZero() || !overrideFinished.Before(issued)) {
		run.FinishedAt = overrideFinished
	}
	verified := !issued.IsZero() && !prog.Issued.IsZero() && prog.Issued.Equal(issued)
	if !canCountAt(rec, taskID, issued, run.FinishedAt, now, verified) {
		return false
	}
	applyRun(rec, run, true)
	return true
}

func finalizeInProgressRun(rec *store.Record, taskID, outcome string, finished, now time.Time) {
	issued := rec.Task.Issued
	prev, ok := findRunByIssued(rec.Runs, taskID, issued)
	if !ok || !prev.InProgress {
		return
	}
	prev.InProgress = false
	if outcome != "" {
		prev.Outcome = cut(publish.Scrub(outcome), maxShortFieldRunes)
	}
	if finished.IsZero() || finished.After(now.Add(clockSkew)) || (!issued.IsZero() && finished.Before(issued)) {
		finished = now
	}
	if finished.After(prev.FinishedAt) {
		prev.FinishedAt = finished
	}
	applyRun(rec, prev, true)
}

func applyRun(rec *store.Record, run store.Run, finalize bool) {
	if run.TaskID == "" || run.Issued.IsZero() {
		return
	}
	var prevTokens int64
	var prevReviews int
	if prev, ok := findRunByIssued(rec.Runs, run.TaskID, run.Issued); ok {
		if !prev.InProgress {
			return
		}
		prevTokens = prev.Tokens()
		prevReviews = max(prev.ReviewStats.CLIReviews, 0)
	}
	rec.UpsertRun(run)
	mergedTokens := run.Tokens()
	mergedReviews := max(run.ReviewStats.CLIReviews, 0)
	if merged, ok := findRunByIssued(rec.Runs, run.TaskID, run.Issued); ok {
		mergedTokens = merged.Tokens()
		mergedReviews = merged.ReviewStats.CLIReviews
	}
	deltaTokens := max(mergedTokens-prevTokens, 0)
	deltaReviews := max(mergedReviews-prevReviews, 0)
	if run.FinishedAt.After(rec.OwnerActivityAt) {
		rec.Tokens += deltaTokens
		rec.Reviews += deltaReviews
	}
	if finalize && run.FinishedAt.After(rec.CountedAt) {
		rec.CountedAt = run.FinishedAt
	}
}

func findRunByIssued(runs []store.Run, taskID string, issued time.Time) (store.Run, bool) {
	if taskID == "" || issued.IsZero() {
		return store.Run{}, false
	}
	for i := len(runs) - 1; i >= 0; i-- {
		if strings.EqualFold(runs[i].TaskID, taskID) && !runs[i].Issued.IsZero() && runs[i].Issued.Equal(issued) {
			return runs[i], true
		}
	}
	return store.Run{}, false
}

func isFinalizedRun(runs []store.Run, taskID string, issued time.Time) bool {
	prev, ok := findRunByIssued(runs, taskID, issued)
	return ok && !prev.InProgress
}

func canCountAt(rec *store.Record, taskID string, issued, finished, now time.Time, verified bool) bool {
	if finished.IsZero() || finished.After(now.Add(clockSkew)) {
		return false
	}
	if verified {
		return !isFinalizedRun(rec.Runs, taskID, issued)
	}
	return finished.After(rec.CountedAt)
}

func resultMatchesAttempt(rec *store.Record, res task.Result, issued time.Time) (matched, verified bool) {
	if issued.IsZero() {
		return true, false
	}
	if !res.Issued.IsZero() {
		return res.Issued.Equal(issued), true
	}
	if !res.StartedAt.IsZero() && res.StartedAt.Before(issued) {
		return false, false
	}
	isRetry := rec.Attempts > 1 || rec.Task.Resume || hasRunForTask(rec.Runs, res.TaskID)
	if isRetry && (res.FinishedAt.IsZero() || res.FinishedAt.Before(issued)) {
		return false, false
	}
	return true, false
}

func hasRunForTask(runs []store.Run, taskID string) bool {
	if taskID == "" {
		return false
	}
	for _, run := range runs {
		if strings.EqualFold(run.TaskID, taskID) {
			return true
		}
	}
	return false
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

// applyOwnerActivity advances the record's owner-activity boundary to at and
// drops active spend from runs that finished at or before at, keeping usage
// from runs that finished after at.
func applyOwnerActivity(rec *store.Record, at time.Time) {
	if !at.After(rec.OwnerActivityAt) {
		return
	}
	rec.OwnerActivityAt = at
	latestCounted := rec.CountedAt
	for _, r := range rec.Runs {
		stage := r.StageName()
		if (r.InProgress || (stage != store.StageRun && stage != store.StageFix)) && r.FinishedAt.After(latestCounted) {
			latestCounted = r.FinishedAt
		}
	}
	if at.After(latestCounted) {
		rec.Tokens, rec.Reviews = 0, 0
		return
	}
	var tokens int64
	var reviews int
	for _, r := range rec.Runs {
		if !r.FinishedAt.After(at) {
			continue
		}
		tokens += r.Tokens()
		stage := r.StageName()
		if stage == store.StageRun || stage == store.StageFix {
			reviews += max(r.ReviewStats.CLIReviews, 0)
		}
	}
	rec.Tokens = min(rec.Tokens, tokens)
	rec.Reviews = min(rec.Reviews, reviews)
}

// failFix counts a failed fix or base-sync round on the pull request's
// current (HeadSHA, BaseSHA) pair, and after too many hands the pull request
// off. Planning the round again is otherwise what the next pass does.
func (o *Orchestrator) failFix(rec *store.Record, why string) error {
	head := ""
	pureSync := false
	if rec.Task.PR != nil {
		head = rec.Task.PR.HeadSHA
		pureSync = rec.Task.PR.IsPureSync()
		if pureSync {
			head += "+" + rec.Task.PR.BaseSHA
		}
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
		label := "Fix round"
		if pureSync {
			label = "Base sync"
		}
		rec.HandOff = fmt.Sprintf("%s %d failed %d times. The last failure: %s", label, round, rec.FixFailures, why)
		rec.PostAttempts = 0
		rec.RetryAfter = time.Time{}
		notePRHandoff(rec, rec.HandOff)
		rec.Move(store.Waiting, rec.HandOff, now)
		return nil
	}
	whyMsg := why + "; planning the round again"
	if delay := o.retryDelay(rec.FixFailures); delay > 0 {
		rec.RetryAfter = now.Add(delay)
		whyMsg = fmt.Sprintf("%s; waiting %s before planning the round again", why, delay)
	} else {
		rec.RetryAfter = time.Time{}
	}
	rec.Move(store.Published, whyMsg, now)
	return nil
}

func (o *Orchestrator) retryDelay(failure int) time.Duration {
	if len(o.RetryBackoff) == 0 || failure < 1 {
		return 0
	}
	idx := min(failure-1, len(o.RetryBackoff)-1)
	return max(o.RetryBackoff[idx], 0)
}
