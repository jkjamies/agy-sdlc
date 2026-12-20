package orchestrator

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

func TestAutoResumeAndPoisonedPatchEscapeHatchOnTaskFailed(t *testing.T) {
	t.Parallel()
	t.Run("unverified checkpoint auto-resumes once then pauses in Waiting with checkpoint kept", func(t *testing.T) {
		e := newEnv(t)
		patchOK := true
		e.o.HasPatch = func(task.Task) error {
			if patchOK {
				return nil
			}
			return errors.New("no saved patch")
		}
		for i := 0; i < 3; i++ {
			e.tick(t)
		}
		attempt1 := e.want(t, store.Queued)
		if attempt1.Task.Resume {
			t.Fatal("attempt 1 unexpectedly resumed")
		}

		// Attempt 1 fails with an unverified partial checkpoint -> Attempt 2 auto-resumes.
		e.jump(time.Minute)
		e.used["KW-12"] = task.Result{
			TaskID:        "KW-12",
			Mode:          "implementing",
			Patch:         "change.patch",
			PatchVerified: false,
			Rounds:        []task.Round{{N: 1, Checks: []task.CheckResult{{Name: "test", OK: false}}}},
			FinishedAt:    e.o.Now(),
		}
		e.work(t, task.Failed, "agent exited 1")
		e.tick(t)
		attempt2 := e.want(t, store.Queued)
		if !attempt2.Task.Resume || !attempt2.UnverifiedCheckpoint || attempt2.Attempts != 2 {
			t.Fatalf("attempt 2 = task.Resume:%v unverified:%v attempts:%d; want true/true/2",
				attempt2.Task.Resume, attempt2.UnverifiedCheckpoint, attempt2.Attempts)
		}
		if len(attempt2.Runs) != 1 || attempt2.Runs[0].Mode != "implementing" {
			t.Fatalf("attempt 2 runs = %+v; want mode implementing", attempt2.Runs)
		}

		// Attempt 2 fails again without a check-verified patch (non-transient) -> pauses in Waiting preserving checkpoint.
		e.jump(time.Minute)
		e.used["KW-12"] = task.Result{
			TaskID:        "KW-12",
			Mode:          "continue",
			Patch:         "change.patch",
			PatchVerified: false,
			Rounds:        []task.Round{{N: 1, Checks: []task.CheckResult{{Name: "test", OK: false}}}},
			FinishedAt:    e.o.Now(),
		}
		e.work(t, task.Failed, "agent exited 2")
		e.tick(t)
		stopped := e.want(t, store.Waiting)
		if stopped.Resume || stopped.Task.Resume || stopped.UnverifiedCheckpoint || stopped.Attempts != 2 || stopped.Task.ID != "KW-12" {
			t.Fatalf("stopped = %+v", stopped)
		}
		if !strings.Contains(stopped.Reason, "paused with saved checkpoint preserved") || !e.o.CanContinue(stopped) {
			t.Fatalf("stopped reason=%q CanContinue=%v; want preserved checkpoint", stopped.Reason, e.o.CanContinue(stopped))
		}
		if len(stopped.Runs) != 2 || stopped.Runs[1].Mode != "continue" {
			t.Fatalf("stopped runs = %+v; want mode continue", stopped.Runs)
		}
	})

	t.Run("transient pre-check infra failure preserves Resume and UnverifiedCheckpoint", func(t *testing.T) {
		e := newEnv(t)
		e.o.HasPatch = func(task.Task) error { return nil }
		for i := 0; i < 3; i++ {
			e.tick(t)
		}
		e.jump(time.Minute)
		e.used["KW-12"] = task.Result{
			TaskID:        "KW-12",
			Mode:          "implementing",
			Patch:         "change.patch",
			PatchVerified: false,
			Rounds:        []task.Round{{N: 1, Checks: []task.CheckResult{{Name: "test", OK: false}}}},
			FinishedAt:    e.o.Now(),
		}
		e.work(t, task.Failed, "agent exited 1")
		e.tick(t)
		attempt2 := e.want(t, store.Queued)
		if !attempt2.Task.Resume || !attempt2.UnverifiedCheckpoint {
			t.Fatalf("attempt 2 = resume:%v unverified:%v; want true/true", attempt2.Task.Resume, attempt2.UnverifiedCheckpoint)
		}

		// Attempt 2 stalls before checks run -> must NOT count as bad-patch strike; Attempt 3 keeps Resume=true.
		e.jump(time.Minute)
		e.used["KW-12"] = task.Result{
			TaskID:        "KW-12",
			Mode:          "continue",
			Patch:         "change.patch",
			PatchVerified: false,
			Reason:        "agent run untrusted: agy stalled for 20m0s without output",
			Rounds:        []task.Round{{N: 1, Verdict: "agent run untrusted: agy stalled for 20m0s without output"}},
			FinishedAt:    e.o.Now(),
		}
		e.work(t, task.Failed, "agent run untrusted: agy stalled for 20m0s without output")
		e.tick(t)
		attempt3 := e.want(t, store.Queued)
		if !attempt3.Task.Resume || !attempt3.UnverifiedCheckpoint || attempt3.Attempts != 3 {
			t.Fatalf("attempt 3 after stall = resume:%v unverified:%v attempts:%d; want true/true/3",
				attempt3.Task.Resume, attempt3.UnverifiedCheckpoint, attempt3.Attempts)
		}
	})

	t.Run("applySeed failure on resumed task pauses in Waiting preserving checkpoint", func(t *testing.T) {
		e := newEnv(t)
		e.o.HasPatch = func(task.Task) error { return nil }
		for i := 0; i < 3; i++ {
			e.tick(t)
		}
		e.jump(time.Minute)
		e.used["KW-12"] = task.Result{
			TaskID:        "KW-12",
			Patch:         "change.patch",
			PatchVerified: true,
			Rounds:        []task.Round{{N: 1}},
			FinishedAt:    e.o.Now(),
		}
		e.work(t, task.Failed, "review error after checks")
		e.tick(t)
		attempt2 := e.want(t, store.Queued)
		if !attempt2.Task.Resume || attempt2.UnverifiedCheckpoint {
			t.Fatalf("attempt 2 from verified checkpoint = resume:%v unverified:%v; want true/false",
				attempt2.Task.Resume, attempt2.UnverifiedCheckpoint)
		}

		// Simulate KeepOutputs / applySeed failure on Attempt 2 -> pauses in Waiting instead of clean restart.
		it, claim, ok, err := e.q.Claim()
		if err != nil || !ok {
			t.Fatalf("Claim = %v, %v", ok, err)
		}
		done := queue.Done{
			TaskID:      it.Task.ID,
			Outcome:     task.Failed,
			Reason:      "stage saved patch: error",
			KeepOutputs: true,
		}
		if err := e.q.Finish(claim, done); err != nil {
			t.Fatal(err)
		}
		e.tick(t)
		stopped := e.want(t, store.Waiting)
		if stopped.Task.Resume || stopped.UnverifiedCheckpoint || stopped.Attempts != 2 {
			t.Fatalf("stopped after applySeed = resume:%v unverified:%v attempts:%d; want false/false/2",
				stopped.Task.Resume, stopped.UnverifiedCheckpoint, stopped.Attempts)
		}
		if !strings.Contains(stopped.Reason, "paused with saved checkpoint preserved") || !e.o.CanContinue(stopped) {
			t.Fatalf("stopped after applySeed reason=%q CanContinue=%v", stopped.Reason, e.o.CanContinue(stopped))
		}
	})

	t.Run("Reset invokes ClearState while Retry preserves archived state callback", func(t *testing.T) {
		e := newEnv(t)
		cleared := 0
		e.o.ClearState = func(rec store.Record) error {
			if rec.ID != "KW-12" {
				t.Errorf("ClearState got %q, want KW-12", rec.ID)
			}
			cleared++
			return nil
		}
		for i := 0; i < 3; i++ {
			e.tick(t)
		}
		e.work(t, task.NeedsHuman, "blocked")
		e.tick(t)
		e.want(t, store.Waiting)
		if err := e.o.Retry("KW-12"); err != nil {
			t.Fatalf("Retry: %v", err)
		}
		if cleared != 0 {
			t.Fatalf("Retry called ClearState %d times, want 0", cleared)
		}
		rec := e.record(t)
		rec.Move(store.Waiting, "stopped again", e.o.Now())
		if err := e.table.Put(rec); err != nil {
			t.Fatal(err)
		}
		if err := e.o.Reset("KW-12"); err != nil {
			t.Fatalf("Reset: %v", err)
		}
		if cleared != 1 {
			t.Fatalf("Reset called ClearState %d times, want 1", cleared)
		}

		// When ClearState fails, Reset returns the error and leaves the record unchanged in Waiting.
		eFail := newEnv(t)
		eFail.o.ClearState = func(store.Record) error { return errors.New("plans unreadable") }
		for i := 0; i < 3; i++ {
			eFail.tick(t)
		}
		eFail.work(t, task.NeedsHuman, "blocked")
		eFail.tick(t)
		before := eFail.want(t, store.Waiting)
		if err := eFail.o.Reset("KW-12"); err == nil || !strings.Contains(err.Error(), "plans unreadable") {
			t.Fatalf("Reset(ClearState error) = %v, want plans unreadable", err)
		}
		after := eFail.want(t, store.Waiting)
		if after.Plan != before.Plan || after.Kind != before.Kind || after.Task.ID != before.Task.ID {
			t.Fatalf("Reset(ClearState error) mutated record: before=%+v after=%+v", before, after)
		}
	})
}

func TestRetryKeepsApprovedPlanAndInvalidatesOnEditWhileResetWipesToFound(t *testing.T) {
	t.Parallel()
	t.Run("Retry preserves plan and discussion without re-approval and invalidates on ticket edit", func(t *testing.T) {
		e := newEnv(t)
		const planText = "1. Update handler.\n2. Add test."
		e.o.NeedsApproval = func(store.Record) bool { return true }
		e.o.Planner = fixedPlanner(planText)
		e.tick(t) // Found -> Triaged
		e.tick(t) // Triaged -> Planned
		e.tick(t) // Planned -> Approval
		rec := e.want(t, store.Approval)
		rec.Discussion = []string{"owner answered endpoint"}
		_ = e.table.Put(rec)
		if _, err := e.o.Approve("KW-12"); err != nil {
			t.Fatalf("Approve: %v", err)
		}
		e.tick(t) // Approval -> Queued
		e.want(t, store.Queued)

		for i := 0; i < 3; i++ {
			e.work(t, task.Failed, "secretscan withheld patch")
			e.tick(t)
			if e.record(t).State == store.Waiting {
				break
			}
		}
		waiting := e.want(t, store.Waiting)

		// No patch is available, so Continue is false, yet Retry keeps the plan in Planned with KeepPlan.
		if e.o.CanContinue(waiting) {
			t.Fatal("CanContinue without HasPatch = true")
		}
		if err := e.o.Retry("KW-12"); err != nil {
			t.Fatalf("Retry: %v", err)
		}
		retried := e.want(t, store.Planned)
		if !retried.KeepPlan || retried.Resume || retried.Plan != planText || len(retried.Discussion) != 1 || retried.Attempts != 0 {
			t.Fatalf("after Retry = %+v", retried)
		}
		e.tick(t) // Planned(KeepPlan) -> Queued directly without re-asking approval
		queued := e.want(t, store.Queued)
		if queued.Task.Resume || queued.KeepPlan || queued.Task.Plan != planText || queued.Task.Context == nil || !slices.ContainsFunc(queued.Task.Context.Items, ctxbundle.IsDiscussionItem) {
			t.Fatalf("after KeepPlan dispatch = record:%+v task:%+v", queued, queued.Task)
		}

		// Edit on ticket invalidates Retry back to Found for re-triage and replan.
		queued.Move(store.Waiting, "stopped again", e.o.Now())
		if err := e.table.Put(queued); err != nil {
			t.Fatal(err)
		}
		if err := e.o.Retry("KW-12"); err != nil {
			t.Fatal(err)
		}
		edited := e.src.tickets["KW-12"]
		edited.Body = "Updated requirement"
		e.src.tickets["KW-12"] = edited
		e.tick(t)
		replan := e.want(t, store.Found)
		if replan.KeepPlan || replan.Plan != "" || replan.Task.ID != "" {
			t.Fatalf("after ticket edit invalidation = %+v", replan)
		}
	})

	t.Run("Reset clears triage plan discussion and task back to Found on Waiting and Declined", func(t *testing.T) {
		e := newEnv(t)
		for i := 0; i < 3; i++ {
			e.tick(t)
		}
		e.work(t, task.NeedsHuman, "stuck")
		e.tick(t)
		w := e.want(t, store.Waiting)
		w.Discussion = []string{"note"}
		w.Questions = []string{"q?"}
		w.ApprovedLocally = true
		_ = e.table.Put(w)

		if err := e.o.Reset("KW-12"); err != nil {
			t.Fatalf("Reset(Waiting): %v", err)
		}
		r := e.want(t, store.Found)
		if r.Kind != "" || r.Risk != "" || r.Plan != "" || len(r.Questions) != 0 || len(r.Discussion) != 0 || r.ApprovedLocally || r.Resume || r.KeepPlan || r.Task.ID != "" {
			t.Fatalf("Reset(Waiting) left fields: %+v", r)
		}

		// Declined record: Retry and Reset both start over at Found.
		r.Move(store.Declined, "out of scope", e.o.Now())
		_ = e.table.Put(r)
		if err := e.o.Retry("KW-12"); err != nil {
			t.Fatalf("Retry(Declined): %v", err)
		}
		if d := e.want(t, store.Found); d.Task.ID != "" {
			t.Fatalf("Retry(Declined) = %+v", d)
		}
	})
}

func TestPreExecutionFailureAfterRetryAndResetDoesNotAutoResumeStaleCheckpoint(t *testing.T) {
	t.Parallel()
	t.Run("Retry ignores pre-existing checkpoint on pre-execution failure", func(t *testing.T) {
		e := newEnv(t)
		e.o.HasPatch = func(task.Task) error { return nil }
		for i := 0; i < 3; i++ {
			e.tick(t)
		}
		e.want(t, store.Queued)

		// Previous run left result.json + change.patch on disk before stopping in Waiting.
		e.jump(time.Minute)
		oldStart := e.o.Now()
		e.jump(time.Second)
		oldFinish := e.o.Now()
		e.used["KW-12"] = task.Result{
			TaskID:        "KW-12",
			Patch:         "change.patch",
			PatchVerified: true,
			Rounds:        []task.Round{{N: 1}},
			StartedAt:     oldStart,
			FinishedAt:    oldFinish,
		}
		e.work(t, task.NeedsHuman, "owner input needed")
		e.tick(t)
		e.want(t, store.Waiting)

		// Owner runs clean Retry (without Continue), keeping plan and clearing Resume.
		if err := e.o.Retry("KW-12"); err != nil {
			t.Fatalf("Retry: %v", err)
		}
		e.want(t, store.Planned)
		e.tick(t)
		retried := e.want(t, store.Queued)
		if retried.Task.Resume || !retried.Task.Issued.After(oldFinish) {
			t.Fatalf("retried task = resume:%v issued:%v (oldFinish:%v)", retried.Task.Resume, retried.Task.Issued, oldFinish)
		}

		// Worker fails before os.RemoveAll(dir) (!KeepOutputs, stale checkpoint files still on disk).
		e.jump(time.Second)
		e.work(t, task.Failed, "task dir locked")
		e.tick(t)
		next := e.want(t, store.Queued)
		if next.Task.Resume || next.Resume || next.UnverifiedCheckpoint {
			t.Fatalf("pre-execution failure resurrected discarded checkpoint after Retry: task.Resume=%v rec.Resume=%v unverified=%v",
				next.Task.Resume, next.Resume, next.UnverifiedCheckpoint)
		}
	})

	t.Run("Reset ignores pre-existing checkpoint on pre-execution failure", func(t *testing.T) {
		e := newEnv(t)
		e.o.HasPatch = func(task.Task) error { return nil }
		for i := 0; i < 3; i++ {
			e.tick(t)
		}
		e.want(t, store.Queued)

		e.jump(time.Minute)
		oldStart := e.o.Now()
		e.jump(time.Second)
		oldFinish := e.o.Now()
		e.used["KW-12"] = task.Result{
			TaskID:        "KW-12",
			Patch:         "change.patch",
			PatchVerified: false,
			Rounds:        []task.Round{{N: 1}},
			StartedAt:     oldStart,
			FinishedAt:    oldFinish,
		}
		e.work(t, task.NeedsHuman, "stuck")
		e.tick(t)
		e.want(t, store.Waiting)

		// Owner resets back to Found, clearing Task and Resume while old disk outputs stay behind.
		if err := e.o.Reset("KW-12"); err != nil {
			t.Fatalf("Reset: %v", err)
		}
		for i := 0; i < 3; i++ {
			e.tick(t)
		}
		resetQueued := e.want(t, store.Queued)
		if resetQueued.Task.Resume || !resetQueued.Task.Issued.After(oldFinish) {
			t.Fatalf("reset task = resume:%v issued:%v (oldFinish:%v)", resetQueued.Task.Resume, resetQueued.Task.Issued, oldFinish)
		}

		// Pre-execution failure with stale result.json & change.patch must not auto-resume.
		e.jump(time.Second)
		e.work(t, task.Failed, "task dir locked")
		e.tick(t)
		next := e.want(t, store.Queued)
		if next.Task.Resume || next.Resume || next.UnverifiedCheckpoint {
			t.Fatalf("pre-execution failure resurrected discarded checkpoint after Reset: task.Resume=%v rec.Resume=%v unverified=%v",
				next.Task.Resume, next.Resume, next.UnverifiedCheckpoint)
		}

		// Also verify missing result.json (!haveRes) does not auto-resume a non-resumed attempt even if HasPatch succeeds.
		delete(e.used, "KW-12")
		e.work(t, task.Failed, "task dir locked without result.json")
		e.tick(t)
		noResNext := e.want(t, store.Queued)
		if noResNext.Task.Resume || noResNext.Resume || noResNext.UnverifiedCheckpoint {
			t.Fatalf("pre-execution failure without result.json unexpectedly resumed: task.Resume=%v rec.Resume=%v unverified=%v",
				noResNext.Task.Resume, noResNext.Resume, noResNext.UnverifiedCheckpoint)
		}
	})
}

func TestCancelAndManualActionsClearRetryAfter(t *testing.T) {
	t.Parallel()
	t.Run("cancel_during_queued_cooldown", func(t *testing.T) {
		e := newEnv(t)
		e.o.RetryBackoff = []time.Duration{30 * time.Second}
		e.o.HasPatch = func(task.Task) error { return nil }
		for range 3 {
			e.tick(t)
		}
		it, claim, ok, err := e.q.Claim()
		if err != nil || !ok {
			t.Fatalf("Claim = %v, %v", ok, err)
		}
		ranAt := e.o.Now()
		e.used[it.Task.ID] = task.Result{TaskID: it.Task.ID, Patch: "change.patch", StartedAt: ranAt, FinishedAt: ranAt}
		if err := e.q.Finish(claim, queue.Done{TaskID: it.Task.ID, Outcome: task.Failed, Reason: "blip", Finished: ranAt}); err != nil {
			t.Fatal(err)
		}
		e.tick(t)
		r := e.want(t, store.Queued)
		if r.RetryAfter.IsZero() || !r.Task.Resume {
			t.Fatalf("expected active RetryAfter + Resume before Cancel: retryAfter=%v resume=%v", r.RetryAfter, r.Task.Resume)
		}

		msg, err := e.o.Pause("KW-12")
		if err != nil {
			t.Fatalf("Pause = %v", err)
		}
		if !strings.Contains(msg, "scheduled retry was paused") {
			t.Fatalf("Pause message = %q", msg)
		}
		got := e.want(t, store.Waiting)
		if !got.RetryAfter.IsZero() || got.Task.Resume {
			t.Fatalf("stored record after Pause = %+v", got)
		}
	})

	t.Run("pause_with_pending_task_uses_queue_cancel", func(t *testing.T) {
		e := newEnv(t)
		for range 3 {
			e.tick(t)
		}
		rec := e.want(t, store.Queued)
		rec.RetryAfter = e.o.Now().Add(30 * time.Second)
		if err := e.table.Put(rec); err != nil {
			t.Fatal(err)
		}
		msg, err := e.o.Pause("KW-12")
		if err != nil {
			t.Fatalf("Pause = %v", err)
		}
		if !strings.Contains(msg, "was paused before it ran") {
			t.Fatalf("Pause message = %q, want queue pause message", msg)
		}
		if mustPending(t, e.q, rec.Task.ID) {
			t.Fatal("pending task remained in queue after Pause")
		}
		if got := e.record(t); !got.RetryAfter.IsZero() {
			t.Fatalf("RetryAfter after queue Pause = %v, want zero", got.RetryAfter)
		}
		rec.RetryAfter = e.o.Now().Add(time.Minute)
		if err := e.table.Put(rec); err != nil {
			t.Fatal(err)
		}
		e.o.Queue = queue.Dir{Root: "/dev/null/queue"}
		if _, err := e.o.Pause("KW-12"); err == nil {
			t.Fatal("Pause() during cooldown with failing queue = nil")
		}
	})

	future := time.Date(2026, 10, 14, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name  string
		state store.State
		pr    int
		fn    func(*env) error
	}{
		{"retry", store.Waiting, 0, func(e *env) error { return e.o.Retry("KW-12") }},
		{"reset", store.Waiting, 0, func(e *env) error { return e.o.Reset("KW-12") }},
		{"continue", store.Waiting, 0, func(e *env) error { return e.o.Continue("KW-12") }},
		{"approve", store.Approval, 0, func(e *env) error { _, err := e.o.Approve("KW-12"); return err }},
		{"drop", store.Published, 7, func(e *env) error { _, err := e.o.Drop(ctx, "KW-12"); return err }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.o.HasPatch = func(task.Task) error { return nil }
			for range 3 {
				e.tick(t)
			}
			ranAt := e.o.Now()
			e.used["KW-12"] = task.Result{TaskID: "KW-12", Patch: "change.patch", StartedAt: ranAt, FinishedAt: ranAt}
			rec := e.record(t)
			rec.State, rec.PR = tc.state, tc.pr
			rec.Task.Resume = true
			rec.Runs = []store.Run{{TaskID: "KW-12", FinishedAt: ranAt}}
			rec.AskedAt, rec.RetryAfter = ranAt, future
			if err := e.table.Put(rec); err != nil {
				t.Fatal(err)
			}
			if err := tc.fn(e); err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			got := e.record(t)
			if !got.RetryAfter.IsZero() {
				t.Fatalf("%s left RetryAfter = %v, want zero", tc.name, got.RetryAfter)
			}
		})
	}
}
