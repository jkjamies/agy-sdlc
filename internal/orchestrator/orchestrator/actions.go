package orchestrator

import (
	"cmp"
	"fmt"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

// Retry restarts a stopped record, at the owner's word. When a waiting record
// already reached worker execution in the same ticket and repo scope, Retry
// keeps its approved Kind, Risk, Plan, Questions and Discussion for a clean
// checkout without re-asking approval unless the ticket changed on its source;
// declined records or records that never ran start over from Found.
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
	o.cancelModel(rec.ID)
	rec.Attempts, rec.Failures, rec.Replans, rec.Tokens, rec.Reviews = 0, 0, 0, 0, 0
	rec.OwnerActivityAt, rec.RetryAfter = time.Time{}, time.Time{}
	rec.AskedAt, rec.AskedLocalAt, rec.ApprovedLocally = time.Time{}, time.Time{}, false
	rec.Resume, rec.UnverifiedCheckpoint = false, false
	if rec.State == store.Waiting && rec.Task.ID != "" && sameTaskScope(rec.Task, checkpointTask(rec)) {
		rec.Task.Resume = false
		rec.KeepPlan = true
		rec.Move(store.Planned, "retried by the owner with existing plan", o.Now())
		return o.Table.Put(rec)
	}
	rec.Kind, rec.Risk, rec.Plan = "", "", ""
	rec.Repro = nil
	rec.PlanBaseSHA, rec.PlanTargets, rec.VerificationPlan, rec.VerificationSkipReason = "", nil, nil, ""
	rec.Questions = nil
	rec.ClearDiscussion()
	rec.KeepPlan = false
	rec.Task = task.Task{}
	rec.Move(store.Found, "retried by the owner", o.Now())
	return o.Table.Put(rec)
}

// Reset clears a stopped record's triage, plan, discussion and task back to
// Found so the next pass re-triages and replans from the ticket, at the
// owner's word.
func (o *Orchestrator) Reset(id string) error {
	rec, ok, err := o.Table.Get(id)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("no record %s", id)
	}
	if rec.State != store.Waiting && rec.State != store.Declined {
		return fmt.Errorf("%s is %s; only a record waiting for a person or declined can be reset", id, rec.State)
	}
	if rec.PR != 0 {
		return fmt.Errorf("%s has pull request #%d; review it to start a fix round instead", id, rec.PR)
	}
	if err := o.ensureTaskSettledForReset(&rec); err != nil {
		return err
	}
	o.cancelModel(rec.ID)
	if o.ClearState != nil {
		if err := o.ClearState(rec); err != nil {
			return err
		}
	}
	resetRecordForFound(&rec)
	rec.Move(store.Found, "reset by the owner", o.Now())
	return o.Table.Put(rec)
}

func (o *Orchestrator) ensureTaskSettledForReset(rec *store.Record) error {
	if rec.UnlabelPending != "" {
		return fmt.Errorf("%s still has an unsettled ticket unlabel (%s) from a failed cancel; wait for it to settle before resetting", rec.ID, rec.UnlabelPending)
	}
	if !rec.CancelPending && (o.Queue == nil || rec.Task.ID == "") {
		return nil
	}
	if o.Queue == nil {
		return fmt.Errorf("%s has a cancellation pending and cannot be reset without a queue", rec.ID)
	}
	taskID := cmp.Or(rec.Task.ID, rec.ID)
	if taskID == "" {
		return nil
	}
	pending, err := o.Queue.Pending(taskID)
	if err != nil {
		return err
	}
	if pending {
		outcome, err := o.Queue.Cancel(taskID)
		if err != nil {
			return err
		}
		switch outcome {
		case queue.Dropped:
			return nil
		case queue.Stopping:
			if !rec.CancelPending {
				rec.CancelPending = true
				if perr := o.Table.Put(*rec); perr != nil {
					return perr
				}
			}
			return fmt.Errorf("%s still has task %s cancelling; wait for cancellation to settle before resetting", rec.ID, taskID)
		}
	}
	finished, err := o.Queue.Finished(taskID)
	if err != nil {
		return err
	}
	if finished {
		return fmt.Errorf("%s still has an uncollected result for task %s; wait for it to settle before resetting", rec.ID, taskID)
	}
	if pending {
		return fmt.Errorf("%s still has task %s cancelling; wait for cancellation to settle before resetting", rec.ID, taskID)
	}
	return nil
}

// CanContinue reports whether rec can continue from its last run's saved
// patch, under the same checks Continue makes.
func (o *Orchestrator) CanContinue(rec store.Record) bool {
	if rec.State != store.Waiting || rec.PR != 0 || rec.Pruned || o.HasPatch == nil {
		return false
	}
	scope := checkpointTask(rec)
	if !sameTaskScope(rec.Task, scope) {
		return false
	}
	return o.HasPatch(scope) == nil
}

// Continue resumes a stopped record from its last run's saved patch and
// existing plan on a fresh run budget, at the owner's word.
func (o *Orchestrator) Continue(id string) error {
	rec, ok, err := o.Table.Get(id)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("no record %s", id)
	}
	if rec.State != store.Waiting {
		return fmt.Errorf("%s is %s; only a record waiting for a person can continue from its saved patch", id, rec.State)
	}
	if rec.PR != 0 {
		return fmt.Errorf("%s has pull request #%d; review it to start a fix round instead", id, rec.PR)
	}
	if rec.Pruned {
		return fmt.Errorf("%s's outputs were pruned; use retry to start over", id)
	}
	if o.HasPatch == nil {
		return fmt.Errorf("%s has no saved patch to continue from; use retry to start over", id)
	}
	scope := checkpointTask(rec)
	if err := o.HasPatch(scope); err != nil {
		return err
	}
	if !sameTaskScope(rec.Task, scope) {
		return fmt.Errorf("%s's saved patch is from an earlier repository or ticket scope; use retry to start over", rec.ID)
	}
	rec.AskedAt, rec.AskedLocalAt, rec.ApprovedLocally = time.Time{}, time.Time{}, false
	rec.Attempts, rec.Failures, rec.Tokens, rec.Reviews = 0, 0, 0, 0
	rec.OwnerActivityAt, rec.RetryAfter = time.Time{}, time.Time{}
	rec.Resume, rec.KeepPlan = true, false
	rec.UnverifiedCheckpoint = false
	if o.Results != nil {
		if res, rerr := o.Results(scope.ID); rerr == nil && res.TaskID == rec.Task.ID && res.Patch != "" && !res.PatchVerified && len(res.Rounds) > 0 {
			rec.UnverifiedCheckpoint = true
		}
	}
	rec.Move(store.Planned, "continued by the owner", o.Now())
	return o.Table.Put(rec)
}

func checkpointTask(rec store.Record) task.Task {
	return task.Task{
		ID:   rec.ID,
		Kind: task.KindNew,
		Repo: rec.Ticket.Repo,
		Ticket: task.Ticket{
			Source: rec.Ticket.Source,
			Key:    rec.Ticket.Key,
			URL:    rec.Ticket.URL,
			Title:  rec.Ticket.Title,
			Body:   rec.Ticket.Body,
		},
	}
}

func sameTaskScope(a, b task.Task) bool {
	if !strings.EqualFold(a.ID, b.ID) || a.Repo == "" || !strings.EqualFold(a.Repo, b.Repo) {
		return false
	}
	return a.Ticket.Source == b.Ticket.Source && a.Ticket.Key == b.Ticket.Key && a.Ticket.Title == b.Ticket.Title && a.Ticket.Body == b.Ticket.Body
}
