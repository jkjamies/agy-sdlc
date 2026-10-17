package orchestrator

import (
	"strings"
	"testing"

	"github.com/jkjamies/agy-sdlc/internal/flow"
	"github.com/jkjamies/agy-sdlc/internal/queue"
	"github.com/jkjamies/agy-sdlc/internal/store"
	"github.com/jkjamies/agy-sdlc/internal/task"
)

func TestTheOwnerCancelsATaskBeforeItRuns(t *testing.T) {
	e := newEnv(t)
	for range 3 {
		e.tick(t)
	}
	e.want(t, store.Queued)
	said, err := e.o.Cancel("KW-12")
	if err != nil || !strings.Contains(said, "won't run") {
		t.Fatalf("Cancel() = %q, %v", said, err)
	}
	if pending, _ := e.q.Pending("KW-12"); pending {
		t.Fatal("the cancelled task is still in the queue")
	}
	// The next pass takes the queue's report: it waits for the owner, and
	// nothing counts against it.
	e.tick(t)
	r := e.want(t, store.Waiting)
	if r.Reason != "the owner cancelled it before it ran" || r.Failures != 0 || r.HandOff != "" {
		t.Fatalf("record = %+v", r)
	}
	// With no task in flight, there is nothing to cancel.
	if _, err := e.o.Cancel("KW-12"); err == nil || !strings.Contains(err.Error(), "no task queued or running") {
		t.Fatalf("Cancel() of a record waiting = %v", err)
	}
	if _, err := e.o.Cancel("KW-99"); err == nil {
		t.Fatal("Cancel() of no record = nil")
	}
}

func TestTheOwnerCancelsARunningTask(t *testing.T) {
	e := newEnv(t)
	for range 3 {
		e.tick(t)
	}
	// A worker runs it.
	it, claim, ok, err := e.q.Claim()
	if err != nil || !ok {
		t.Fatalf("Claim() = %v, %v", ok, err)
	}
	said, err := e.o.Cancel("KW-12")
	if err != nil || !strings.Contains(said, "is stopping") {
		t.Fatalf("Cancel() = %q, %v", said, err)
	}
	if last := e.record(t).History; !strings.Contains(last[len(last)-1].Why, "the owner cancelled its run") {
		t.Fatalf("history = %+v", last)
	}
	if cancelled, _ := e.q.Cancelled(claim); !cancelled {
		t.Fatal("the worker's claim isn't marked")
	}
	// The worker stops it and reports it so.
	if err := e.q.Finish(claim, queue.Done{TaskID: it.Task.ID, Outcome: task.Cancelled, Reason: "the owner cancelled it while it ran"}); err != nil {
		t.Fatal(err)
	}
	e.tick(t)
	if r := e.want(t, store.Waiting); r.Failures != 0 || !strings.Contains(r.Reason, "while it ran") {
		t.Fatalf("record = %+v", r)
	}
}

func TestACancelledFixRoundGoesToTheOwnerSoItIsntPlannedBack(t *testing.T) {
	e := newEnv(t)
	toPublished(t, e)
	fix := task.Task{ID: "kodalitywasm-pr7-r2", Kind: task.KindResolve, PR: &task.PullRequest{Number: 7, Round: 2}}
	e.gh.plans = []flow.Plan{{Task: &fix}}
	e.tick(t)
	e.want(t, store.Fixing)
	if _, err := e.o.Cancel("KW-12"); err != nil {
		t.Fatal(err)
	}
	// The queue's report, then the handoff, which a pass posts.
	e.tick(t)
	e.tick(t)
	r := e.want(t, store.Waiting)
	if len(e.gh.handOffs) != 1 || e.gh.handOffs[0] != "The owner cancelled fix round 2." || r.FixFailures != 0 {
		t.Fatalf("handoffs = %q, record = %+v; the pull request goes to the owner, saying why, so the round isn't planned back", e.gh.handOffs, r)
	}
}

func TestACancelThatCantBeMadeSaysWhy(t *testing.T) {
	e := newEnv(t)
	for range 3 {
		e.tick(t)
	}
	// Its result came in before the cancel did.
	e.work(t, task.ReadyForPR, "clean")
	if _, err := e.o.Cancel("KW-12"); err == nil || !strings.Contains(err.Error(), "neither queued nor running") {
		t.Fatalf("Cancel() of a finished task = %v", err)
	}
	if _, err := e.o.Cancel("../x"); err == nil {
		t.Fatal("Cancel() of a name no record has = nil")
	}
	// A queue that fails, fails the cancel.
	e = newEnv(t)
	for range 3 {
		e.tick(t)
	}
	e.o.Queue = queue.Dir{Root: "/dev/null/queue"}
	if _, err := e.o.Cancel("KW-12"); err == nil {
		t.Fatal("Cancel() with the queue failing = nil")
	}
}
