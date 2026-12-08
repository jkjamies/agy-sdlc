package orchestrator

import (
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/publisher/flow"
)

func TestTelemetryPropagatesVerifyRunsAndStageVerify(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	issued := now.Add(-10 * time.Minute)
	o := &Orchestrator{}
	rec := &store.Record{
		ID:    "T-1",
		State: store.Queued,
		Task:  task.Task{ID: "T-1", Issued: issued},
	}

	run := runOf(task.Result{
		TaskID:        "T-1",
		Issued:        issued,
		FinishedAt:    now,
		Outcome:       task.ReadyForPR,
		VerifiesUsed:  2,
		VerifySeconds: 42.5,
	}, task.Budget{})
	if run.VerifyRuns != 2 || run.VerifySeconds != 42.5 {
		t.Fatalf("runOf = %+v", run)
	}

	telRun, ok := o.runFromTelemetry(rec, queue.Done{
		TaskID:   "T-1",
		Outcome:  task.ReadyForPR,
		Finished: now,
		Telemetry: &queue.DoneTelemetry{
			Issued:        issued,
			FinishedAt:    now,
			Rounds:        1,
			Verifies:      1,
			VerifySeconds: 18,
		},
	}, now)
	if !ok || telRun.VerifyRuns != 1 || telRun.VerifySeconds != 18 {
		t.Fatalf("runFromTelemetry = %+v, %v", telRun, ok)
	}

	progRun, ok := o.runFromProgress(rec, flow.Progress{
		TaskID:        "T-1",
		Issued:        issued,
		StartedAt:     issued,
		UpdatedAt:     now,
		Stage:         string(task.StageVerify),
		Round:         1,
		VerifiesUsed:  1,
		MaxVerifies:   2,
		VerifyAttempt: 1,
		VerifySeconds: 12,
	}, now, true, "")
	if !ok || progRun.VerifyRuns != 1 || progRun.VerifySeconds != 12 || progRun.Outcome != "running (verify)" {
		t.Fatalf("runFromProgress = %+v, %v", progRun, ok)
	}
}
