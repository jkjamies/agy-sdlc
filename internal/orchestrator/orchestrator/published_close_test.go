package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/publisher/flow"
	"github.com/jkjamies/agy-sdlc/internal/publisher/publish"
	"github.com/jkjamies/agy-sdlc/internal/publisher/resolve"
)

type cancelSpyQueue struct {
	Queue
	cancels    []string
	cancelErr  error
	pendingErr error
}

func (q *cancelSpyQueue) Pending(id string) (bool, error) {
	if q.pendingErr != nil {
		return false, q.pendingErr
	}
	return q.Queue.Pending(id)
}

func (q *cancelSpyQueue) Cancel(id string) (queue.CancelOutcome, error) {
	q.cancels = append(q.cancels, id)
	if q.cancelErr != nil {
		return queue.NotQueued, q.cancelErr
	}
	return q.Queue.Cancel(id)
}

func TestFixingCancelsAndClosesWhenPRMergesOrCloses(t *testing.T) {
	t.Parallel()
	const prURL = "https://github.com/o/r/pull/7"
	mergedNote := publish.TicketNote("The agent's pull request "+prURL+" merged.", "")
	closedNote := publish.TicketNote("The agent's pull request "+prURL+" closed without merging.", "")

	cases := []struct {
		name        string
		running     bool
		prState     flow.PRState
		wantState   store.State
		wantReason  string
		wantNote    string
		lateOutcome task.Outcome
	}{
		{
			name:       "queued PRMerged",
			prState:    flow.PRMerged,
			wantState:  store.Merged,
			wantReason: "the pull request merged",
			wantNote:   mergedNote,
		},
		{
			name:       "queued PRClosed",
			prState:    flow.PRClosed,
			wantState:  store.Closed,
			wantReason: "the pull request closed without merging",
			wantNote:   closedNote,
		},
		{
			name:        "running PRMerged late Cancelled",
			running:     true,
			prState:     flow.PRMerged,
			wantState:   store.Merged,
			wantReason:  "the pull request merged",
			wantNote:    mergedNote,
			lateOutcome: task.Cancelled,
		},
		{
			name:        "running PRClosed late ReadyForPR",
			running:     true,
			prState:     flow.PRClosed,
			wantState:   store.Closed,
			wantReason:  "the pull request closed without merging",
			wantNote:    closedNote,
			lateOutcome: task.ReadyForPR,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			spy := &cancelSpyQueue{Queue: e.q}
			e.o.Queue = spy
			toPublished(t, e)
			fix := task.Task{ID: "kodalitywasm-pr7-r1", Kind: task.KindResolve, PR: &task.PullRequest{Number: 7, Round: 1}}
			e.gh.plans = []flow.Plan{{Task: &fix}}
			e.tick(t)
			e.want(t, store.Fixing)

			var claim string
			if tc.running {
				it, gotClaim, ok, err := e.q.Claim()
				if err != nil || !ok || it.Task.ID != fix.ID {
					t.Fatalf("Claim() = %+v, %q, %v, %v", it, gotClaim, ok, err)
				}
				claim = gotClaim
			}

			// Seed a pending HandOff to verify closing clears it instead of posting later.
			fixing := e.record(t)
			fixing.HandOff = "stale handoff"
			fixing.PostAttempts = 1
			if err := e.table.Put(fixing); err != nil {
				t.Fatal(err)
			}

			e.gh.handOffErr = errors.New("should clear before posting")
			e.gh.state = tc.prState
			// Pre-step post cannot send the stale handoff when handOffErr is set;
			// step clears it immediately on closePR so finishRecord skips HandOff.
			err := e.o.Tick(ctx)
			if err == nil || !strings.Contains(err.Error(), "post a message") {
				t.Fatalf("Tick() error = %v, want pre-step handoff error once", err)
			}
			e.gh.handOffErr = nil

			rec := e.want(t, tc.wantState)
			if rec.Reason != tc.wantReason {
				t.Fatalf("Reason = %q, want %q", rec.Reason, tc.wantReason)
			}
			if rec.HandOff != "" || rec.PostAttempts != 0 || rec.Applied != "" {
				t.Fatalf("record = HandOff:%q PostAttempts:%d Applied:%q; want all cleared", rec.HandOff, rec.PostAttempts, rec.Applied)
			}
			if len(spy.cancels) != 1 || spy.cancels[0] != fix.ID {
				t.Fatalf("Queue.Cancel calls = %v, want [%s]", spy.cancels, fix.ID)
			}
			if want := "KW-12: " + tc.wantNote; len(e.src.comments) < 2 || e.src.comments[len(e.src.comments)-1] != want {
				t.Fatalf("comments = %q, want last %q", e.src.comments, want)
			}
			if !idle(rec) {
				t.Fatalf("idle = false, notes=%v handOff=%q", rec.Notes, rec.HandOff)
			}

			if tc.running {
				cancelled, err := e.q.Cancelled(claim)
				if err != nil || !cancelled {
					t.Fatalf("Cancelled(%q) = %v, %v; want true", claim, cancelled, err)
				}
				e.jump(time.Second)
				e.uses(fix.ID, 4200, 1)
				if err := e.q.Finish(claim, queue.Done{TaskID: fix.ID, Outcome: tc.lateOutcome, Reason: "stopped after merge"}); err != nil {
					t.Fatal(err)
				}
			}

			// Next pass collects and acknowledges the late Done without reopening the terminal record.
			e.tick(t)
			after := e.want(t, tc.wantState)
			finished, err := e.q.Finished(fix.ID)
			if err != nil || finished {
				t.Fatalf("Finished(%s) after collect = %v, %v; want false", fix.ID, finished, err)
			}
			if len(e.gh.published) != 1 {
				t.Fatalf("published = %d, want 1 (initial PR only)", len(e.gh.published))
			}
			if tc.running && (after.Tokens != 4200 || after.Reviews != 1 || len(after.Runs) != 1) {
				t.Fatalf("late result usage = tokens:%d reviews:%d runs:%d, want 4200/1/1", after.Tokens, after.Reviews, len(after.Runs))
			}
		})
	}
}

func TestFixingRetriesFailedCancelAfterClosing(t *testing.T) {
	t.Parallel()
	const prURL = "https://github.com/o/r/pull/7"
	mergedNote := publish.TicketNote("The agent's pull request "+prURL+" merged.", "")

	t.Run("pending task surfaces cancel error and retries without delaying closing note", func(t *testing.T) {
		e := newEnv(t)
		spy := &cancelSpyQueue{Queue: e.q}
		e.o.Queue = spy
		e.o.PruneAfter = 24 * time.Hour
		var pruned []string
		e.o.Prune = func(r store.Record) error { pruned = append(pruned, r.ID); return nil }

		toPublished(t, e)
		fix := task.Task{ID: "kodalitywasm-pr7-r1", Kind: task.KindResolve, PR: &task.PullRequest{Number: 7, Round: 1}}
		e.gh.plans = []flow.Plan{{Task: &fix}}
		e.tick(t)
		e.want(t, store.Fixing)

		spy.cancelErr = errors.New("cancel lock busy")
		e.gh.state = flow.PRMerged
		err := e.o.Tick(ctx)
		if err == nil || !strings.Contains(err.Error(), "cancel fix round") {
			t.Fatalf("Tick() error = %v, want cancel fix round error", err)
		}

		rec := e.want(t, store.Merged)
		if !rec.CancelPending || idle(rec) {
			t.Fatalf("after failed cancel = CancelPending:%v idle:%v, want true/false", rec.CancelPending, idle(rec))
		}
		if want := "KW-12: " + mergedNote; len(e.src.comments) != 2 || e.src.comments[1] != want {
			t.Fatalf("comments = %q, want closing note %q delivered immediately", e.src.comments, want)
		}

		// A Pending failure surfaces and keeps CancelPending set without calling Cancel or pruning.
		e.jump(48 * time.Hour)
		spy.pendingErr = errors.New("queue dir unreadable")
		err = e.o.Tick(ctx)
		if err == nil || !strings.Contains(err.Error(), "check fix round in queue") {
			t.Fatalf("Tick() pending error = %v, want check fix round in queue error", err)
		}
		if len(spy.cancels) != 1 || len(pruned) != 0 {
			t.Fatalf("after pending error: cancels=%v pruned=%v", spy.cancels, pruned)
		}

		// Recovery of Pending retries Cancel and continues surfacing Cancel errors until it succeeds.
		spy.pendingErr = nil
		err = e.o.Tick(ctx)
		if err == nil || !strings.Contains(err.Error(), "cancel fix round") {
			t.Fatalf("Tick() retry error = %v, want cancel fix round error", err)
		}
		rec = e.want(t, store.Merged)
		if !rec.CancelPending || len(spy.cancels) != 2 || len(e.src.comments) != 2 {
			t.Fatalf("after failed retry: cancelPending=%v cancels=%v comments=%q", rec.CancelPending, spy.cancels, e.src.comments)
		}

		// Once Cancel succeeds, the pending task is dropped and CancelPending clears.
		spy.cancelErr = nil
		e.tick(t)
		rec = e.want(t, store.Merged)
		if rec.CancelPending || !idle(rec) {
			t.Fatalf("after cancel recovery: CancelPending=%v idle=%v, want false/true", rec.CancelPending, idle(rec))
		}
		if pending, perr := e.q.Pending(fix.ID); perr != nil || pending {
			t.Fatalf("Pending(%s) = %v, %v; want false", fix.ID, pending, perr)
		}
		if len(spy.cancels) != 3 {
			t.Fatalf("cancels = %v, want 3 calls", spy.cancels)
		}

		// Later passes do not retry Cancel once cleared.
		e.tick(t)
		if len(spy.cancels) != 3 {
			t.Fatalf("cancels after settled = %v, want 3 calls", spy.cancels)
		}
	})

	t.Run("claimed task retries cancel while still claimed", func(t *testing.T) {
		e := newEnv(t)
		spy := &cancelSpyQueue{Queue: e.q}
		e.o.Queue = spy
		toPublished(t, e)
		fix := task.Task{ID: "kodalitywasm-pr7-r1", Kind: task.KindResolve, PR: &task.PullRequest{Number: 7, Round: 1}}
		e.gh.plans = []flow.Plan{{Task: &fix}}
		e.tick(t)
		e.want(t, store.Fixing)

		it, claim, ok, err := e.q.Claim()
		if err != nil || !ok || it.Task.ID != fix.ID {
			t.Fatalf("Claim() = %+v, %q, %v, %v", it, claim, ok, err)
		}

		spy.cancelErr = errors.New("cancel write failed")
		e.gh.state = flow.PRClosed
		if err := e.o.Tick(ctx); err == nil || !strings.Contains(err.Error(), "cancel fix round") {
			t.Fatalf("Tick() error = %v, want cancel fix round error", err)
		}
		rec := e.want(t, store.Closed)
		if !rec.CancelPending || idle(rec) {
			t.Fatalf("after failed cancel = CancelPending:%v idle:%v", rec.CancelPending, idle(rec))
		}

		spy.cancelErr = nil
		e.tick(t)
		rec = e.want(t, store.Closed)
		if rec.CancelPending || !idle(rec) || len(spy.cancels) != 2 {
			t.Fatalf("after claimed cancel retry = CancelPending:%v idle:%v cancels:%v", rec.CancelPending, idle(rec), spy.cancels)
		}
		if cancelled, cerr := e.q.Cancelled(claim); cerr != nil || !cancelled {
			t.Fatalf("Cancelled(%q) = %v, %v; want true", claim, cancelled, cerr)
		}
	})

	t.Run("claimed task clears retry flag without cancelling once finished", func(t *testing.T) {
		e := newEnv(t)
		spy := &cancelSpyQueue{Queue: e.q}
		e.o.Queue = spy
		toPublished(t, e)
		fix := task.Task{ID: "kodalitywasm-pr7-r1", Kind: task.KindResolve, PR: &task.PullRequest{Number: 7, Round: 1}}
		e.gh.plans = []flow.Plan{{Task: &fix}}
		e.tick(t)
		e.want(t, store.Fixing)

		it, claim, ok, err := e.q.Claim()
		if err != nil || !ok || it.Task.ID != fix.ID {
			t.Fatalf("Claim() = %+v, %q, %v, %v", it, claim, ok, err)
		}

		spy.cancelErr = errors.New("cancel write failed")
		e.gh.state = flow.PRClosed
		if err := e.o.Tick(ctx); err == nil || !strings.Contains(err.Error(), "cancel fix round") {
			t.Fatalf("Tick() error = %v, want cancel fix round error", err)
		}

		e.jump(time.Second)
		e.uses(fix.ID, 3100, 1)
		if err := e.q.Finish(claim, queue.Done{TaskID: fix.ID, Outcome: task.ReadyForPR, Reason: "finished"}); err != nil {
			t.Fatal(err)
		}

		spy.cancelErr = nil
		e.tick(t)
		after := e.want(t, store.Closed)
		if after.CancelPending || !idle(after) {
			t.Fatalf("after task finished = CancelPending:%v idle:%v", after.CancelPending, idle(after))
		}
		if len(spy.cancels) != 1 {
			t.Fatalf("cancels = %v, want 1 (no extra Cancel once task left queue)", spy.cancels)
		}
		if after.Tokens != 3100 || after.Reviews != 1 || len(after.Runs) != 1 {
			t.Fatalf("late result usage = tokens:%d reviews:%d runs:%d, want 3100/1/1", after.Tokens, after.Reviews, len(after.Runs))
		}
	})
}

func TestFixingIgnoresTransientStateErrorWhilePending(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	spy := &cancelSpyQueue{Queue: e.q}
	e.o.Queue = spy
	toPublished(t, e)
	fix := task.Task{ID: "kodalitywasm-pr7-r1", Kind: task.KindResolve, PR: &task.PullRequest{Number: 7, Round: 1}}
	e.gh.plans = []flow.Plan{{Task: &fix}}
	e.tick(t)
	e.want(t, store.Fixing)

	e.gh.stateErr = errors.New("github 502")
	e.tick(t)

	rec := e.want(t, store.Fixing)
	if rec.FixFailures != 0 {
		t.Fatalf("FixFailures = %d, want 0", rec.FixFailures)
	}
	if len(spy.cancels) != 0 {
		t.Fatalf("Queue.Cancel calls = %v, want none on transient State error", spy.cancels)
	}
	if pending, err := e.q.Pending(fix.ID); err != nil || !pending {
		t.Fatalf("Pending(%s) = %v, %v; want true", fix.ID, pending, err)
	}

	// Recovery completes the active round cleanly.
	e.gh.stateErr = nil
	e.work(t, task.ReadyForPR, "clean")
	e.tick(t)
	e.want(t, store.Published)
	if len(e.gh.published) != 2 {
		t.Fatalf("published = %d, want 2 after recovery", len(e.gh.published))
	}
}

func TestVerifiedResolveShortCircuitsWhenPRMergedOrClosed(t *testing.T) {
	t.Parallel()
	const prURL = "https://github.com/o/r/pull/7"
	mergedNote := publish.TicketNote("The agent's pull request "+prURL+" merged.", "")
	closedNote := publish.TicketNote("The agent's pull request "+prURL+" closed without merging.", "")

	cases := []struct {
		name      string
		outcome   task.Outcome
		prState   flow.PRState
		wantState store.State
		wantNote  string
	}{
		{name: "ReadyForPR on merged PR", outcome: task.ReadyForPR, prState: flow.PRMerged, wantState: store.Merged, wantNote: mergedNote},
		{name: "ReadyForPR on closed PR", outcome: task.ReadyForPR, prState: flow.PRClosed, wantState: store.Closed, wantNote: closedNote},
		{name: "NeedsHuman on closed PR", outcome: task.NeedsHuman, prState: flow.PRClosed, wantState: store.Closed, wantNote: closedNote},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			toPublished(t, e)
			fix := task.Task{ID: "kodalitywasm-pr7-r1", Kind: task.KindResolve, PR: &task.PullRequest{Number: 7, Round: 1}}
			e.gh.plans = []flow.Plan{{Task: &fix}}
			e.tick(t)
			e.want(t, store.Fixing)

			// Worker finishes right as PR merges or closes: collect moves Fixing->Verified
			// and step short-circuits Verified->Merged/Closed without calling Publish.
			e.work(t, tc.outcome, "done")
			e.gh.state = tc.prState
			e.tick(t)

			rec := e.want(t, tc.wantState)
			if len(e.gh.published) != 1 {
				t.Fatalf("Publish called %d times, want 1 (initial PR only)", len(e.gh.published))
			}
			if rec.HandOff != "" || !idle(rec) {
				t.Fatalf("rec = HandOff:%q idle:%v, want empty HandOff and idle", rec.HandOff, idle(rec))
			}
			if want := "KW-12: " + tc.wantNote; len(e.src.comments) < 2 || e.src.comments[len(e.src.comments)-1] != want {
				t.Fatalf("comments = %q, want last %q", e.src.comments, want)
			}
		})
	}

	t.Run("ErrPRNotOpen race moves to Published without failure", func(t *testing.T) {
		e := newEnv(t)
		toPublished(t, e)
		fix := task.Task{ID: "kodalitywasm-pr7-r1", Kind: task.KindResolve, PR: &task.PullRequest{Number: 7, Round: 1}}
		e.gh.plans = []flow.Plan{{Task: &fix}}
		e.tick(t)
		e.work(t, task.ReadyForPR, "done")
		e.gh.publishErr = fmt.Errorf("%w: o/r#7 is merged", flow.ErrPRNotOpen)
		e.tick(t)

		rec := e.want(t, store.Published)
		if rec.Failures != 0 || !strings.Contains(rec.Reason, "no longer open") {
			t.Fatalf("after ErrPRNotOpen: failures=%d reason=%q", rec.Failures, rec.Reason)
		}

		e.gh.publishErr = nil
		e.gh.state = flow.PRMerged
		e.tick(t)
		e.want(t, store.Merged)
	})

	t.Run("transient State error counts as step failure", func(t *testing.T) {
		e := newEnv(t)
		toPublished(t, e)
		fix := task.Task{ID: "kodalitywasm-pr7-r1", Kind: task.KindResolve, PR: &task.PullRequest{Number: 7, Round: 1}}
		e.gh.plans = []flow.Plan{{Task: &fix}}
		e.tick(t)
		e.work(t, task.ReadyForPR, "done")
		e.gh.stateErr = errors.New("github 503")
		if err := e.o.Tick(ctx); err == nil || !strings.Contains(err.Error(), "reading pull request state") {
			t.Fatalf("Tick() error = %v, want reading pull request state error", err)
		}
		rec := e.want(t, store.Verified)
		if rec.Failures != 1 || len(e.gh.published) != 1 {
			t.Fatalf("failures=%d published=%d, want 1 and 1", rec.Failures, len(e.gh.published))
		}
	})
}

func TestHeldPathsPublishToWaitingAndCommentSyncUsesFixRoundLabel(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.gh.pubResult = &flow.Published{
		PR:        7,
		URL:       "https://github.com/jkjamies/KodalityWasm/pull/7",
		Branch:    "agy/KW-12",
		Commit:    strings.Repeat("a", 40),
		Draft:     true,
		Labeled:   true,
		HandedOff: true,
		Protected: "AGENTS.md",
	}
	for range 3 {
		e.tick(t)
	}
	e.work(t, task.ReadyForPR, "every check and review passed")
	e.tick(t)
	rec := e.want(t, store.Waiting)
	if !strings.Contains(rec.Reason, "modified review-held files: AGENTS.md") {
		t.Fatalf("Waiting reason = %q", rec.Reason)
	}
	if len(e.src.comments) == 0 || !strings.Contains(e.src.comments[len(e.src.comments)-1], "Modified review-held files require manual review: AGENTS.md") {
		t.Fatalf("ticket comments = %q", e.src.comments)
	}

	// Owner top-level PR comment lifts needs-human and plans a round (even alongside BaseSHA) as a fix round, not a pure base sync.
	fix := task.Task{
		ID:   "kodalitywasm-pr7-r1",
		Kind: task.KindResolve,
		PR: &task.PullRequest{
			Number:   7,
			HeadSHA:  strings.Repeat("a", 40),
			BaseSHA:  strings.Repeat("b", 40),
			Round:    1,
			Comments: []task.PRComment{{ID: "P1", CommentID: 501, Author: "jkjamies", Body: "tweak AGENTS.md"}},
		},
	}
	e.gh.plans = []flow.Plan{{
		Task:     &fix,
		Reason:   "1 comment; round 1 of 3",
		Decision: resolve.Decision{Act: true, Unlabel: true, OwnerActivityAt: e.o.Now().Add(time.Minute)},
	}}
	e.tick(t)
	fixing := e.want(t, store.Fixing)
	if !strings.HasPrefix(fixing.Reason, "fix round 1:") {
		t.Fatalf("Fixing reason = %q, want 'fix round 1:'", fixing.Reason)
	}

	// Resolve round finishing with BOTH bypassed findings and review-held files includes both summaries in reason and note.
	e.gh.pubResult = &flow.Published{
		PR:        7,
		URL:       "https://github.com/jkjamies/KodalityWasm/pull/7",
		Branch:    "agy/KW-12",
		Commit:    strings.Repeat("c", 40),
		HandedOff: true,
		Bypassed:  "[major] a.go:1 issue (marked needs_person)",
		Protected: "AGENTS.md",
	}
	e.work(t, task.ReadyForPR, "every check passed")
	e.tick(t)
	waitResolve := e.want(t, store.Waiting)
	if !strings.Contains(waitResolve.Reason, "[major] a.go:1 issue") || !strings.Contains(waitResolve.Reason, "AGENTS.md") {
		t.Fatalf("combined resolve Waiting reason = %q; want both bypassed and protected summaries", waitResolve.Reason)
	}
	if lastNote := e.src.comments[len(e.src.comments)-1]; !strings.Contains(lastNote, "[major] a.go:1 issue") || !strings.Contains(lastNote, "AGENTS.md") {
		t.Fatalf("combined resolve ticket note = %q; want both bypassed and protected summaries", lastNote)
	}

	// New PR finishing with BOTH bypassed findings and review-held files includes both summaries in reason and ticket note.
	e2 := newEnv(t)
	e2.gh.pubResult = &flow.Published{
		PR:        8,
		URL:       "https://github.com/jkjamies/KodalityWasm/pull/8",
		Branch:    "agy/KW-12",
		Commit:    strings.Repeat("d", 40),
		Draft:     true,
		Labeled:   true,
		HandedOff: true,
		Bypassed:  "[major] b.go:2 issue (bypassed after 4 review iterations)",
		Protected: ".coderabbit.yaml",
	}
	for range 3 {
		e2.tick(t)
	}
	e2.work(t, task.ReadyForPR, "every check passed")
	e2.tick(t)
	waitNew := e2.want(t, store.Waiting)
	if !strings.Contains(waitNew.Reason, "[major] b.go:2 issue") || !strings.Contains(waitNew.Reason, ".coderabbit.yaml") {
		t.Fatalf("combined new Waiting reason = %q; want both bypassed and protected summaries", waitNew.Reason)
	}
	if lastNote := e2.src.comments[len(e2.src.comments)-1]; !strings.Contains(lastNote, "[major] b.go:2 issue") || !strings.Contains(lastNote, ".coderabbit.yaml") {
		t.Fatalf("combined new ticket note = %q; want both bypassed and protected summaries", lastNote)
	}

	// Unreviewed + review-held handoffs preserve BOTH the unreviewed reason and modified review-held files on KindNew and KindResolve.
	e3 := newEnv(t)
	e3.gh.pubResult = &flow.Published{
		PR:         9,
		URL:        "https://github.com/jkjamies/KodalityWasm/pull/9",
		Branch:     "agy/KW-12",
		Commit:     strings.Repeat("e", 40),
		Draft:      true,
		Labeled:    true,
		HandedOff:  true,
		Unreviewed: "CodeRabbit is turned off for this repository",
		Protected:  "AGENTS.md",
	}
	for range 3 {
		e3.tick(t)
	}
	e3.work(t, task.Unreviewed, "coderabbit_off")
	e3.tick(t)
	waitUnrevNew := e3.want(t, store.Waiting)
	if !strings.Contains(waitUnrevNew.Reason, "CodeRabbit is turned off") || !strings.Contains(waitUnrevNew.Reason, "AGENTS.md") {
		t.Fatalf("unreviewed+protected KindNew Waiting reason = %q", waitUnrevNew.Reason)
	}
	if lastNote := e3.src.comments[len(e3.src.comments)-1]; !strings.Contains(lastNote, "CodeRabbit is turned off") || !strings.Contains(lastNote, "AGENTS.md") {
		t.Fatalf("unreviewed+protected KindNew ticket note = %q", lastNote)
	}

	fix3 := task.Task{
		ID:   "kodalitywasm-pr9-r1",
		Kind: task.KindResolve,
		PR: &task.PullRequest{
			Number:   9,
			HeadSHA:  strings.Repeat("e", 40),
			Round:    1,
			Comments: []task.PRComment{{ID: "P1", CommentID: 801, Author: "jkjamies", Body: "update AGENTS.md"}},
		},
	}
	e3.gh.plans = []flow.Plan{{
		Task:     &fix3,
		Reason:   "1 comment; round 1 of 3",
		Decision: resolve.Decision{Act: true, Unlabel: true, OwnerActivityAt: e3.o.Now().Add(time.Minute)},
	}}
	e3.tick(t)
	e3.want(t, store.Fixing)
	e3.gh.pubResult = &flow.Published{
		PR:         9,
		URL:        "https://github.com/jkjamies/KodalityWasm/pull/9",
		Branch:     "agy/KW-12",
		Commit:     strings.Repeat("f", 40),
		HandedOff:  true,
		Unreviewed: "CodeRabbit is turned off for this repository",
		Protected:  "AGENTS.md",
	}
	prevNotes := len(e3.src.comments)
	e3.work(t, task.Unreviewed, "coderabbit_off")
	e3.tick(t)
	waitUnrevRes := e3.want(t, store.Waiting)
	if !strings.Contains(waitUnrevRes.Reason, "CodeRabbit is turned off") || !strings.Contains(waitUnrevRes.Reason, "AGENTS.md") {
		t.Fatalf("unreviewed+protected KindResolve Waiting reason = %q", waitUnrevRes.Reason)
	}
	if len(e3.src.comments) <= prevNotes {
		t.Fatalf("expected new ticket note on KindResolve handoff, count stayed %d", len(e3.src.comments))
	}
	if lastNote := e3.src.comments[len(e3.src.comments)-1]; !strings.Contains(lastNote, "CodeRabbit is turned off") || !strings.Contains(lastNote, "AGENTS.md") {
		t.Fatalf("unreviewed+protected KindResolve ticket note = %q", lastNote)
	}
}

func TestCombinedHoldReasonsIncludeAllActiveSummaries(t *testing.T) {
	t.Parallel()
	// End-to-end KindNew with BOTH Bypassed and VerifyBugs includes both in record reason and ticket note.
	e := newEnv(t)
	e.gh.pubResult = &flow.Published{
		PR:         11,
		URL:        "https://github.com/jkjamies/KodalityWasm/pull/11",
		Branch:     "agy/KW-12",
		Commit:     strings.Repeat("1", 40),
		Draft:      true,
		Labeled:    true,
		HandedOff:  true,
		Bypassed:   "[major] app.go:10 skipped finding",
		VerifyBugs: "[high] Checkout: 500 on submit",
	}
	for range 3 {
		e.tick(t)
	}
	e.work(t, task.ReadyForPR, "every check passed")
	e.tick(t)
	rec := e.want(t, store.Waiting)
	lastNote := e.src.comments[len(e.src.comments)-1]
	flatNote := strings.Join(strings.Fields(lastNote), " ")
	for _, want := range []string{"[major] app.go:10 skipped finding", "[high] Checkout: 500 on submit"} {
		if !strings.Contains(rec.Reason, want) {
			t.Fatalf("bypassed+verify Waiting reason = %q; missing %q", rec.Reason, want)
		}
		if !strings.Contains(flatNote, want) {
			t.Fatalf("bypassed+verify ticket note = %q; missing %q", lastNote, want)
		}
	}

	// End-to-end KindNew with Bypassed + VerifyBugs + Protected includes all three.
	e2 := newEnv(t)
	e2.gh.pubResult = &flow.Published{
		PR:         12,
		URL:        "https://github.com/jkjamies/KodalityWasm/pull/12",
		Branch:     "agy/KW-12",
		Commit:     strings.Repeat("2", 40),
		Draft:      true,
		Labeled:    true,
		HandedOff:  true,
		Bypassed:   "[major] b.go:5 bypassed issue",
		VerifyBugs: "[high] Login: redirect loop",
		Protected:  "AGENTS.md",
	}
	for range 3 {
		e2.tick(t)
	}
	e2.work(t, task.ReadyForPR, "every check passed")
	e2.tick(t)
	rec2 := e2.want(t, store.Waiting)
	lastNote2 := e2.src.comments[len(e2.src.comments)-1]
	flatNote2 := strings.Join(strings.Fields(lastNote2), " ")
	for _, want := range []string{"[major] b.go:5 bypassed issue", "[high] Login: redirect loop", "AGENTS.md"} {
		if !strings.Contains(rec2.Reason, want) {
			t.Fatalf("three-way Waiting reason = %q; missing %q", rec2.Reason, want)
		}
		if !strings.Contains(flatNote2, want) {
			t.Fatalf("three-way ticket note = %q; missing %q", lastNote2, want)
		}
	}

	// Unreviewed + VerifyBugs + Protected also preserves all three active reasons.
	unrevAll := flow.Published{
		Unreviewed: "review budget exhausted",
		VerifyBugs: "[high] Cart: crash",
		Protected:  "AGENTS.md",
	}
	whyAll := handoffWhy(unrevAll)
	detailAll := handoffDetail(unrevAll, true, "")
	for _, want := range []string{"review budget exhausted", "[high] Cart: crash", "AGENTS.md"} {
		if !strings.Contains(whyAll, want) {
			t.Fatalf("handoffWhy(unrevAll) = %q; missing %q", whyAll, want)
		}
		if !strings.Contains(detailAll, want) {
			t.Fatalf("handoffDetail(unrevAll) = %q; missing %q", detailAll, want)
		}
	}
	if got := handoffWhy(flow.Published{VerifyBugs: "[high] Solo bug"}); !strings.Contains(got, "unresolved CodeRabbit Verify bugs: [high] Solo bug") {
		t.Fatalf("handoffWhy(solo verify) = %q", got)
	}
	if got := handoffDetail(flow.Published{VerifyBugs: "[high] Solo bug"}, true, ""); !strings.Contains(got, "CodeRabbit Verify reported unresolved runtime bugs: [high] Solo bug") {
		t.Fatalf("handoffDetail(solo verify) = %q", got)
	}
}

func TestPublishFailureAfterPRHandoffDoesNotQueueDuplicatePRHandoff(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for range 3 {
		e.tick(t)
	}
	e.work(t, task.ReadyForPR, "clean")
	e.tick(t) // open PR #7

	fixTk := task.Task{
		ID:   "kodalitywasm-pr7-r1",
		Kind: task.KindResolve,
		PR:   &task.PullRequest{Number: 7, HeadRef: "agy/KW-12", HeadSHA: strings.Repeat("a", 40), Round: 1},
	}
	e.gh.plans = []flow.Plan{{Task: &fixTk, Reason: "1 failing check"}}
	e.tick(t)
	e.want(t, store.Fixing)
	e.work(t, task.ReadyForPR, "answered")

	// Publish already escalated on GitHub (HandedOff=true) before hitting a persistent error.
	e.gh.partial = flow.Published{PR: 7, HandedOff: true}
	e.gh.publishErr = errors.New("save local state failed")
	beforeNotes := len(e.src.comments)
	for range publishFailures {
		_ = e.o.Tick(context.Background())
	}
	r := e.want(t, store.Waiting)
	if r.HandOff != "" || len(e.gh.handOffs) != 0 {
		t.Fatalf("after publish failure with HandedOff=true: rec.HandOff=%q gh.handOffs=%v; want no duplicate PR handoff", r.HandOff, e.gh.handOffs)
	}
	if len(e.src.comments) != beforeNotes+1 || !strings.Contains(e.src.comments[len(e.src.comments)-1], "paused on") {
		t.Fatalf("expected external ticket note via notePRHandoff, comments = %v", e.src.comments)
	}
}
