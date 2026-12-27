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
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/publisher/flow"
	"github.com/jkjamies/agy-sdlc/internal/publisher/publish"
	"github.com/jkjamies/agy-sdlc/internal/publisher/resolve"
)

func TestReviewRoundsRunUntilMerge(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for i := 0; i < 3; i++ {
		e.tick(t)
	}
	e.work(t, task.ReadyForPR, "clean")
	e.tick(t)
	e.want(t, store.Published)

	fix := task.Task{ID: "kodalitywasm-pr7-r1", Kind: task.KindResolve, Repo: "kodalitywasm",
		PR: &task.PullRequest{Number: 7, Round: 1}}
	e.gh.plans = []flow.Plan{{Task: &fix, Reason: "1 unanswered threads"}}
	e.tick(t)
	if r := e.want(t, store.Fixing); r.Task.ID != fix.ID {
		t.Fatalf("task = %s", r.Task.ID)
	}
	if got := e.work(t, task.ReadyForPR, "clean"); got.ID != fix.ID {
		t.Fatalf("worked on %s", got.ID)
	}
	e.tick(t)
	e.want(t, store.Published)
	if len(e.gh.published) != 2 || e.gh.published[1].ID != fix.ID {
		t.Fatalf("published = %v", e.gh.published)
	}
	e.gh.state = flow.PRMerged
	e.tick(t)
	e.want(t, store.Merged)
}

func TestAFixRoundThatNeedsAPersonIsHandedOffThroughPublish(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for i := 0; i < 3; i++ {
		e.tick(t)
	}
	e.work(t, task.ReadyForPR, "clean")
	e.tick(t)
	fix := task.Task{ID: "kodalitywasm-pr7-r1", Kind: task.KindResolve, PR: &task.PullRequest{Number: 7, Round: 1}}
	e.gh.plans = []flow.Plan{{Task: &fix}}
	e.tick(t)
	e.work(t, task.NeedsHuman, "touched .github/")
	e.gh.handOff = true
	e.tick(t)
	e.want(t, store.Waiting)
}

func TestAFailedFixRoundIsPlannedAgain(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for i := 0; i < 3; i++ {
		e.tick(t)
	}
	e.work(t, task.ReadyForPR, "clean")
	e.tick(t)
	fix := task.Task{ID: "kodalitywasm-pr7-r1", Kind: task.KindResolve, PR: &task.PullRequest{Number: 7, Round: 1}}
	e.gh.plans = []flow.Plan{{Task: &fix}, {HandedOff: true, Reason: "Fix round 1 failed 3 times"}}
	e.tick(t)
	e.work(t, task.Failed, "review rate limited")
	e.tick(t) // back to published, then planning again hands it off
	e.want(t, store.Waiting)
}

func TestAFixRoundWhoseBranchMovedIsPlannedAgain(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	toPublished(t, e)
	first := task.Task{ID: "kodalitywasm-pr7-r1", Kind: task.KindResolve, PR: &task.PullRequest{Number: 7, Round: 1}}
	again := task.Task{ID: "kodalitywasm-pr7-r2", Kind: task.KindResolve, PR: &task.PullRequest{Number: 7, Round: 2}}
	e.gh.plans = []flow.Plan{{Task: &first}, {Task: &again}}
	e.tick(t)
	e.want(t, store.Fixing)
	e.work(t, task.ReadyForPR, "clean")
	// Someone pushed to the branch while the round ran: its push is
	// refused, and would be on every retry.
	e.gh.publishErr = fmt.Errorf("%w: agy/KW-12 is at 1234567, and the fix was made on abcdef0", publish.ErrBranchMoved)
	e.tick(t)
	r := e.want(t, store.Published)
	if r.Failures != 0 || !strings.Contains(r.Reason, "nothing was pushed, and the pull request is read again") || len(e.gh.handOffs) != 0 {
		t.Fatalf("record = %+v, handoffs %q; a moved branch isn't a failure, and goes to no one", r, e.gh.handOffs)
	}
	// The next pass plans the round on the branch's new head.
	e.gh.publishErr = nil
	e.tick(t)
	if r = e.want(t, store.Fixing); r.Task.ID != again.ID {
		t.Fatalf("task = %s; want the round planned again", r.Task.ID)
	}
}

func TestAFixRoundWhoseBranchIsGoneEndsWithItsPullRequest(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	toPublished(t, e)
	fix := task.Task{ID: "kodalitywasm-pr7-r1", Kind: task.KindResolve, PR: &task.PullRequest{Number: 7, Round: 1}}
	e.gh.plans = []flow.Plan{{Task: &fix}}
	e.tick(t)
	e.work(t, task.ReadyForPR, "clean")
	// The branch deleted while the round ran: GitHub closes its pull
	// request, and reading it again closes the record.
	e.gh.publishErr = fmt.Errorf("%w: agy/KW-12 is gone, and the fix was made on abcdef0", publish.ErrBranchMoved)
	e.tick(t)
	e.want(t, store.Published)
	e.gh.publishErr, e.gh.state = nil, flow.PRClosed
	e.tick(t)
	e.want(t, store.Closed)
}

func TestAFixRoundsOtherPublishFailuresStillCount(t *testing.T) {
	t.Parallel()
	// A push refused with the branch where the fix was made, as by the
	// network or a rule, counts toward handing the pull request off.
	e := newEnv(t)
	toPublished(t, e)
	fix := task.Task{ID: "kodalitywasm-pr7-r1", Kind: task.KindResolve, PR: &task.PullRequest{Number: 7, Round: 1}}
	e.gh.plans = []flow.Plan{{Task: &fix}}
	e.tick(t)
	e.work(t, task.ReadyForPR, "clean")
	e.gh.publishErr = errors.New("push agy/KW-12: exit status 128")
	if err := e.o.Tick(ctx); err == nil {
		t.Fatal("Tick() = nil; the failed publish is the pass's error")
	}
	if r := e.want(t, store.Verified); r.Failures != 1 {
		t.Fatalf("failures = %d; want it counted, to retry", r.Failures)
	}
}

func TestPublishAndLinkFailuresResume(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for i := 0; i < 3; i++ {
		e.tick(t)
	}
	e.work(t, task.ReadyForPR, "clean")
	e.gh.publishErr = errors.New("502")
	if err := e.o.Tick(ctx); err == nil {
		t.Fatal("a failed publish must be reported")
	}
	e.want(t, store.Verified)
	e.gh.publishErr = nil
	e.src.linkErr = errors.New("jira is down")
	if err := e.o.Tick(ctx); err == nil {
		t.Fatal("a failed link must be reported")
	}
	if r := e.want(t, store.Published); r.Linked {
		t.Fatal("linked although the link failed")
	}
	e.src.linkErr = nil
	e.tick(t)
	if r := e.want(t, store.Published); !r.Linked || len(e.gh.published) != 1 {
		t.Fatalf("record = %+v, published %d times", r, len(e.gh.published))
	}
}

func TestFixRoundFailuresAreCountedHere(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	toPublished(t, e)
	fix := task.Task{ID: "kodalitywasm-pr7-r1", Kind: task.KindResolve, PR: &task.PullRequest{Number: 7, Round: 1, HeadSHA: "abc"}}
	for i := 0; i < fixFailures; i++ {
		e.gh.plans = append(e.gh.plans, flow.Plan{Task: &fix})
	}
	for i := 0; i < fixFailures; i++ {
		e.tick(t)
		e.want(t, store.Fixing)
		// The worker failed before it could write a result: only the report says so.
		e.work(t, task.Failed, "repo config unreadable")
	}
	e.tick(t)
	r := e.want(t, store.Waiting)
	if len(e.gh.handOffs) != 1 || !strings.Contains(e.gh.handOffs[0], "failed 3 times") || r.HandOff != "" {
		t.Fatalf("handoffs = %v, record = %+v", e.gh.handOffs, r)
	}
}

func TestAPullRequestThatCantBeReadGoesToAPersonADayOn(t *testing.T) {
	t.Parallel()
	for name, fail := range map[string]func(e *env){
		"its review": func(e *env) { e.gh.planFails, e.gh.planErr = 1000, errors.New("GraphQL: the query is too complex") },
		"its state":  func(e *env) { e.gh.stateErr = errors.New("GitHub API 502") },
	} {
		e := newEnv(t)
		toPublished(t, e)
		fail(e)
		e.o.Tick(ctx)
		if r := e.want(t, store.Published); r.ReadFailingSince.IsZero() {
			t.Fatalf("%s: record = %+v; a failed read is noted", name, r)
		}
		e.jump(23 * time.Hour)
		e.o.Tick(ctx)
		e.want(t, store.Published)
		e.jump(2 * time.Hour)
		e.o.Tick(ctx)
		r := e.want(t, store.Waiting)
		if len(e.gh.handOffs) != 1 || !strings.Contains(e.gh.handOffs[0], "has failed since") || !r.ReadFailingSince.IsZero() {
			t.Fatalf("%s: handoffs = %q, record = %+v; after a day the pull request goes to its owner", name, e.gh.handOffs, r)
		}
		// Waiting for its owner, failures aren't counted again, however long
		// they last.
		for i := 0; i < 3; i++ {
			e.jump(25 * time.Hour)
			e.o.Tick(ctx)
		}
		if r := e.record(t); len(e.gh.handOffs) != 1 || !r.ReadFailingSince.IsZero() {
			t.Fatalf("%s: handoffs = %q; a pull request with a person isn't handed off again", name, e.gh.handOffs)
		}
	}
}

func TestAReadThatWorksStartsTheDayAgain(t *testing.T) {
	t.Parallel()
	for name, between := range map[string]func(e *env){
		"a round planned":     func(e *env) { e.gh.planFails = 0 },
		"acting failed after": func(e *env) { e.gh.planFails, e.gh.planErr = 1, fmt.Errorf("%w: GitHub API 403", flow.ErrActing) },
	} {
		e := newEnv(t)
		toPublished(t, e)
		e.gh.planFails, e.gh.planErr = 1, errors.New("GitHub API 502")
		e.o.Tick(ctx)
		between(e)
		e.jump(time.Hour)
		e.o.Tick(ctx)
		if r := e.want(t, store.Published); !r.ReadFailingSince.IsZero() {
			t.Fatalf("%s: record = %+v; a read that worked clears the failures", name, r)
		}
		// A day of failing from here is a day from the next failure on.
		e.gh.planFails, e.gh.planErr = 1000, errors.New("GitHub API 502")
		e.jump(23 * time.Hour)
		e.o.Tick(ctx)
		e.jump(23 * time.Hour)
		e.o.Tick(ctx)
		e.want(t, store.Published)
	}
}

func TestAFailingLinkDoesntStallThePullRequest(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for i := 0; i < 3; i++ {
		e.tick(t)
	}
	e.work(t, task.ReadyForPR, "clean")
	e.src.linkErr = errors.New("the ticket was deleted")
	e.gh.state = flow.PRMerged
	e.o.Tick(ctx)
	e.o.Tick(ctx)
	if r := e.want(t, store.Merged); r.Linked {
		t.Fatal("linked although every link failed")
	}
}

func TestPublishingThatKeepsFailingGoesToAPerson(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for i := 0; i < 3; i++ {
		e.tick(t)
	}
	e.work(t, task.ReadyForPR, "clean")
	e.gh.publishErr = errors.New("lease rejected")
	for i := 0; i < publishFailures; i++ {
		e.o.Tick(ctx)
	}
	e.want(t, store.Waiting)
	if len(e.src.comments) != 1 || !strings.Contains(e.src.comments[0], "publishing failed") {
		t.Fatalf("comments = %v", e.src.comments)
	}
}

func TestATaskAlreadyPublishedIsPublished(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for i := 0; i < 3; i++ {
		e.tick(t)
	}
	e.work(t, task.ReadyForPR, "clean")
	// A pass published it, then stopped before it saved the record.
	e.gh.publishErr = fmt.Errorf("KW-12 was %w", flow.ErrAlreadyPublished)
	e.gh.partial = flow.Published{PR: 7, URL: "https://github.com/o/r/pull/7", Commit: "abc"}
	e.tick(t)
	if r := e.want(t, store.Published); r.PR != 7 || r.Failures != 0 {
		t.Fatalf("record = %+v", r)
	}
}

func TestAPullRequestAFailingPublishOpenedIsKept(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for i := 0; i < 3; i++ {
		e.tick(t)
	}
	e.work(t, task.ReadyForPR, "clean")
	// It opened ready, and asking for review failed every time.
	e.gh.publishErr = errors.New("request review: 502")
	e.gh.partial = flow.Published{PR: 7, URL: "https://github.com/o/r/pull/7", Commit: "abc"}
	for i := 0; i < publishFailures; i++ {
		e.o.Tick(ctx)
	}
	if r := e.want(t, store.Waiting); r.PR != 7 || r.PRURL != "https://github.com/o/r/pull/7" {
		t.Fatalf("record = %+v; the pull request is open, and the ticket's", r)
	}
	// So a retry, which would start the ticket over beside it, is refused,
	// and the handoff goes on the pull request.
	if err := e.o.Retry("KW-12"); err == nil {
		t.Fatal("retried a ticket whose pull request is open")
	}
	e.o.Tick(ctx)
	badHandoff := len(e.gh.handOffs) != 1 || !strings.Contains(e.gh.handOffs[0], "publishing failed")
	badComment := len(e.src.comments) != 1 || !strings.Contains(e.src.comments[0], "The agent paused on https://github.com/o/r/pull/7 and needs a person.") || !strings.Contains(e.src.comments[0], "publishing failed")
	if badHandoff || badComment {
		t.Fatalf("handoffs = %v, ticket comments = %v", e.gh.handOffs, e.src.comments)
	}
}

func TestAReviewStepThatKeepsFailingGoesToAPerson(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	toPublished(t, e)
	// Reads that fail are tried again, however often.
	e.gh.planFails, e.gh.planErr = 2*publishFailures, errors.New("read the pull request: GitHub API 502")
	for i := 0; i < 2*publishFailures; i++ {
		e.o.Tick(ctx)
	}
	if r := e.want(t, store.Published); r.Failures != 0 || len(e.gh.handOffs) != 0 {
		t.Fatalf("failures = %d, handoffs %q; a failed read isn't counted", r.Failures, e.gh.handOffs)
	}
	// Failures to act short of the limit, then one that works: the count starts again.
	e.gh.planFails, e.gh.planErr = publishFailures-1, fmt.Errorf("%w: mark the pull request ready: GitHub API 403", flow.ErrActing)
	for i := 0; i < publishFailures-1; i++ {
		if err := e.o.Tick(ctx); err == nil {
			t.Fatal("a failed review step must be reported")
		}
	}
	e.tick(t)
	if r := e.want(t, store.Published); r.Failures != 0 {
		t.Fatalf("failures = %d after a review step that worked", r.Failures)
	}
	// As many in a row as publishing gets: the pull request goes to a person.
	e.gh.planFails = publishFailures
	for i := 0; i < publishFailures; i++ {
		e.o.Tick(ctx)
	}
	e.want(t, store.Waiting)
	if len(e.gh.handOffs) != 1 || !strings.Contains(e.gh.handOffs[0], "403") {
		t.Fatalf("handoffs = %q; the owner must be told why", e.gh.handOffs)
	}
	// Waiting for a person, failures are reported but not counted again.
	e.gh.planFails = publishFailures
	for i := 0; i < publishFailures; i++ {
		e.o.Tick(ctx)
	}
	if len(e.gh.handOffs) != 1 {
		t.Fatalf("handoffs = %q; a pull request with a person isn't handed off again", e.gh.handOffs)
	}
}

func TestAskingCodeRabbitIsRecorded(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	toPublished(t, e)
	e.gh.plans = []flow.Plan{{Asked: true, Reason: "asking CodeRabbit to review abc1234"}}
	e.tick(t)
	r := e.want(t, store.Published)
	if last := r.History[len(r.History)-1]; !strings.Contains(last.Why, "asking CodeRabbit") {
		t.Fatalf("history ends with %+v; asking CodeRabbit must be recorded", last)
	}
}

func TestBaseSyncDispatchesAndCountsFailuresPerHeadAndBase(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	toPublished(t, e)
	head := strings.Repeat("1", 40)
	base1 := strings.Repeat("2", 40)
	base2 := strings.Repeat("3", 40)
	sync1 := task.Task{ID: "kodalitywasm-pr7-r1", Kind: task.KindResolve, PR: &task.PullRequest{Number: 7, HeadSHA: head, BaseSHA: base1, Round: 1}}
	e.gh.plans = []flow.Plan{{Task: &sync1, Reason: "behind main at 2222222, ready to land"}}
	e.tick(t)
	r := e.want(t, store.Fixing)
	if last := r.History[len(r.History)-1]; !strings.Contains(last.Why, "base sync 1: behind main") {
		t.Fatalf("history ends with %+v; base sync dispatch must be recorded", last)
	}
	// Two failures on (head, base1), then main advances to base2: failure count resets.
	e.work(t, task.Failed, "check failed")
	e.tick(t)
	e.want(t, store.Published)
	e.gh.plans = []flow.Plan{{Task: &sync1, Reason: "behind main at 2222222, ready to land"}}
	e.tick(t)
	e.work(t, task.Failed, "check failed again")
	e.tick(t)
	e.want(t, store.Published)

	sync2 := task.Task{ID: "kodalitywasm-pr7-r1", Kind: task.KindResolve, PR: &task.PullRequest{Number: 7, HeadSHA: head, BaseSHA: base2, Round: 1}}
	for attempt := 1; attempt <= fixFailures; attempt++ {
		e.gh.plans = []flow.Plan{{Task: &sync2, Reason: "behind main at 3333333, ready to land"}}
		e.tick(t)
		e.work(t, task.Failed, "merge check failed")
		e.tick(t)
		if attempt < fixFailures {
			e.want(t, store.Published)
		}
	}
	r = e.want(t, store.Waiting)
	if !strings.Contains(r.Reason, "Base sync 1 failed 3 times") {
		t.Fatalf("Reason = %q, want Base sync 1 failed 3 times", r.Reason)
	}
	if len(e.gh.handOffs) != 1 || !strings.Contains(e.gh.handOffs[0], "Base sync 1 failed 3 times") {
		t.Fatalf("handOffs = %q, want Base sync 1 failed 3 times", e.gh.handOffs)
	}

	// A fix round carrying review threads keeps HeadSHA as its failure key even when BaseSHA changes.
	e2 := newEnv(t)
	toPublished(t, e2)
	for i, base := range []string{base1, base2, strings.Repeat("4", 40)} {
		fix := task.Task{
			ID: "kodalitywasm-pr7-r1", Kind: task.KindResolve,
			PR: &task.PullRequest{Number: 7, HeadSHA: head, BaseSHA: base, Round: 1, Threads: []task.Thread{{ID: "T1", Path: "a.go"}}},
		}
		e2.gh.plans = []flow.Plan{{Task: &fix, Reason: "1 thread to address (syncing main)"}}
		e2.tick(t)
		e2.work(t, task.Failed, "thread fix failed")
		e2.tick(t)
		if i < fixFailures-1 {
			e2.want(t, store.Published)
		}
	}
	r2 := e2.want(t, store.Waiting)
	if !strings.Contains(r2.Reason, "Fix round 1 failed 3 times") {
		t.Fatalf("piggybacked fix Reason = %q, want Fix round 1 failed 3 times", r2.Reason)
	}
}

func TestADraftGoingReadyIsRecorded(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	told := e.told()
	toPublished(t, e)
	rec := e.record(t)
	rec.Risk = "High"
	if err := e.table.Put(rec); err != nil {
		t.Fatal(err)
	}
	beforeComments := len(e.src.comments)
	e.gh.plans = []flow.Plan{
		{MarkedReady: true, Reason: "checks settled on abc1234; marking ready for review"},
		{Promoted: true, Reason: "ready for review: CodeRabbit reviewed abc1234, and nothing is left to do"},
	}
	// Step 1: marking ready is recorded quietly without notifying or noting the ticket.
	e.tick(t)
	r := e.want(t, store.Published)
	afterStep1History := len(r.History)
	if last := r.History[afterStep1History-1]; !strings.Contains(last.Why, "marking ready for review") {
		t.Fatalf("history after Step 1 ends with %+v; marking ready must be recorded", last)
	}
	if len(*told) != 0 || len(e.src.comments) != beforeComments {
		t.Fatalf("after Step 1 told=%q comments=%q (before=%d); want neither notification nor new ticket note", *told, e.src.comments, beforeComments)
	}
	if len(e.gh.planRisks) != 1 || e.gh.planRisks[0] != "high" {
		t.Fatalf("planRisks = %q, want [high]", e.gh.planRisks)
	}
	// Step 2: reviewer handoff records history, notes the ticket, and notifies the owner.
	e.tick(t)
	r = e.want(t, store.Published)
	wantStep2Reason := "ready for review: CodeRabbit reviewed abc1234, and nothing is left to do"
	if len(r.History) != afterStep1History+1 || r.History[len(r.History)-1].Why != wantStep2Reason {
		t.Fatalf("history after Step 2 len=%d (after Step 1=%d) last=%+v; want new entry with %q", len(r.History), afterStep1History, r.History[len(r.History)-1], wantStep2Reason)
	}
	if len(*told) != 1 || len(e.src.comments) != beforeComments+1 || !strings.Contains(e.src.comments[len(e.src.comments)-1], "ready for review") {
		t.Fatalf("after Step 2 told=%q comments=%q (before=%d); want one notification and one ready ticket note", *told, e.src.comments, beforeComments)
	}
	// Untriaged records pass "" for risk.
	e2 := newEnv(t)
	toPublished(t, e2)
	e2.tick(t)
	if len(e2.gh.planRisks) != 1 || e2.gh.planRisks[0] != "" {
		t.Fatalf("untriaged planRisks = %q, want [\"\"]", e2.gh.planRisks)
	}
}

func TestAnUnreviewedChangeIsPublishedForTheOwner(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	told := e.told()
	for i := 0; i < 3; i++ {
		e.tick(t)
	}
	why := "every check passed, but the CodeRabbit review failed to run: exit status 1"
	e.gh.unreviewed = why
	e.work(t, task.Unreviewed, why)
	e.tick(t)
	// Verified, as a clean change is, then published and handed over.
	r := e.want(t, store.Waiting)
	if r.PR != 7 || len(e.gh.published) != 1 || r.Reason != "handed to the owner on the pull request, which no CodeRabbit review covers: "+why {
		t.Fatalf("record = %+v", r)
	}
	// Linked on the ticket at once, as any new pull request is.
	if !r.Linked || len(e.src.links) != 1 {
		t.Fatalf("linked %v, links %v; the ticket hears of its pull request as it opens", r.Linked, e.src.links)
	}
	if h := r.History; len(h) < 2 || h[len(h)-2].To != store.Verified || !strings.Contains(h[len(h)-2].Why, why) {
		t.Fatalf("history = %+v", h)
	}
	if len(*told) != 1 || !strings.HasPrefix((*told)[0], "KW-12 needs you: ") || !strings.Contains((*told)[0], why) || e.links[0] != "https://github.com/o/r/pull/7" {
		t.Fatalf("told %q, links %q; the owner hears of it, and a click opens the pull request", *told, e.links)
	}
	// It is the owner's now: it waits for them, and is watched to its end.
	e.gh.state = flow.PRMerged
	e.tick(t)
	e.want(t, store.Merged)
}

func TestAFixRoundThatOnlyAnsweredSaysSo(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	toPublished(t, e)
	fix := task.Task{ID: "kodalitywasm-pr7-r1", Kind: task.KindResolve, PR: &task.PullRequest{Number: 7, Round: 1}}
	e.gh.plans = []flow.Plan{{Task: &fix}}
	e.tick(t)
	e.work(t, task.ReadyForPR, "the agent answered every thread without changing anything")
	e.gh.answerOnly = true
	e.tick(t)
	if r := e.want(t, store.Published); r.Reason != "answered the review threads without a change" {
		t.Fatalf("reason = %q", r.Reason)
	}
}

func TestBypassedFindingsHandOffToWaitingWithTicketNote(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for i := 0; i < 3; i++ {
		e.tick(t)
	}
	it, claim, ok, err := e.q.Claim()
	if err != nil || !ok {
		t.Fatalf("Claim = %+v, %v, %v", it, ok, err)
	}
	if err := e.q.Finish(claim, queue.Done{TaskID: it.Task.ID, Outcome: task.ReadyForPR, Reason: "checks passed with bypassed finding"}); err != nil {
		t.Fatal(err)
	}
	// Override GitHub with a wrapper returning Bypassed on Publish.
	e.o.GitHub = &bypassedGH{GitHub: e.o.GitHub, bypassed: "[major] run.go:10 repeated issue"}
	e.tick(t)
	r := e.want(t, store.Waiting)
	if !strings.Contains(r.Reason, "bypassed CodeRabbit findings") {
		t.Fatalf("reason = %q", r.Reason)
	}
	if len(e.src.comments) == 0 || !strings.Contains(e.src.comments[len(e.src.comments)-1], "bypassed for manual review") {
		t.Fatalf("comments = %q", e.src.comments)
	}
}

type bypassedGH struct {
	GitHub
	bypassed string
}

func (b *bypassedGH) Publish(_ context.Context, _ string, _ task.Task) (flow.Published, error) {
	return flow.Published{
		PR: 7, URL: "https://github.com/o/r/pull/7", Commit: "abc",
		Draft: true, HandedOff: true, Bypassed: b.bypassed,
	}, nil
}

func TestFailFixCooldownSkipsPlanningUntilElapsedAndClosesMergedPR(t *testing.T) {
	t.Parallel()
	t.Run("cooldown_blocks_plan_until_elapsed", func(t *testing.T) {
		e := newEnv(t)
		toPublished(t, e)
		e.o.RetryBackoff = []time.Duration{30 * time.Second, 2 * time.Minute}

		fix1 := task.Task{ID: "kodalitywasm-pr7-r1", Kind: task.KindResolve, PR: &task.PullRequest{Number: 7, Round: 1}}
		e.gh.plans = []flow.Plan{{Task: &fix1}}
		e.tick(t)
		e.want(t, store.Fixing)
		e.work(t, task.Failed, "transient runner failure")
		e.tick(t)

		r := e.want(t, store.Published)
		if r.FixFailures != 1 || r.RetryAfter.IsZero() {
			t.Fatalf("after failFix = (fixFailures %d, retryAfter %v)", r.FixFailures, r.RetryAfter)
		}

		// Even if GitHub has a follow-up plan ready, Published stays in cooldown.
		fix2 := task.Task{ID: "kodalitywasm-pr7-r2", Kind: task.KindResolve, PR: &task.PullRequest{Number: 7, Round: 2}}
		e.gh.plans = []flow.Plan{{Task: &fix2}}
		e.tick(t)
		r = e.want(t, store.Published)
		if r.RetryAfter.IsZero() {
			t.Fatal("RetryAfter cleared before deadline elapsed")
		}

		e.jump(31 * time.Second)
		e.tick(t)
		r = e.want(t, store.Fixing)
		if !r.RetryAfter.IsZero() {
			t.Fatalf("Fixing RetryAfter = %v, want zero", r.RetryAfter)
		}
	})

	t.Run("merged_pr_closes_immediately_during_cooldown", func(t *testing.T) {
		e := newEnv(t)
		toPublished(t, e)
		e.o.RetryBackoff = []time.Duration{30 * time.Second}

		fix1 := task.Task{ID: "kodalitywasm-pr7-r1", Kind: task.KindResolve, PR: &task.PullRequest{Number: 7, Round: 1}}
		e.gh.plans = []flow.Plan{{Task: &fix1}}
		e.tick(t)
		e.want(t, store.Fixing)
		e.work(t, task.Failed, "transient error")
		e.tick(t)
		e.want(t, store.Published)

		e.gh.state = flow.PRMerged
		e.tick(t)
		r := e.want(t, store.Merged)
		if !r.RetryAfter.IsZero() {
			t.Fatalf("Merged RetryAfter = %v, want zero", r.RetryAfter)
		}
	})
}

func TestCooldownRedispatchDoesNotRepushWhenReportIsWaiting(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.o.MaxAttempts = 3
	e.o.RetryBackoff = []time.Duration{30 * time.Second}
	for range 3 {
		e.tick(t)
	}
	e.want(t, store.Queued)

	e.work(t, task.Failed, "blip")
	e.tick(t)
	rec := e.want(t, store.Queued)
	if rec.RetryAfter.IsZero() || mustPending(t, e.q, rec.Task.ID) {
		t.Fatalf("after first fail = (retryAfter %v, pending %v)", rec.RetryAfter, mustPending(t, e.q, rec.Task.ID))
	}

	// Simulate Push succeeding while Table.Put failed, leaving elapsed RetryAfter on disk.
	e.jump(31 * time.Second)
	if err := e.q.Push(rec.Task); err != nil {
		t.Fatal(err)
	}
	if err := e.o.step(ctx, &rec, nil); err != nil {
		t.Fatalf("step with pending retry task = %v", err)
	}
	it, claim, ok, err := e.q.Claim()
	if err != nil || !ok {
		t.Fatalf("Claim = %v, %v", ok, err)
	}
	if err := e.q.Finish(claim, queue.Done{TaskID: it.Task.ID, Outcome: task.ReadyForPR, Reason: "every check passed"}); err != nil {
		t.Fatal(err)
	}
	if mustPending(t, e.q, rec.Task.ID) {
		t.Fatal("step pushed a second pending task during cooldown recovery")
	}

	// While the finished report is waiting in done/, neither step nor Cancel drops or repushes it.
	rec = e.record(t)
	if err := e.o.step(ctx, &rec, nil); err != nil {
		t.Fatalf("step with waiting finished report = %v", err)
	}
	if mustPending(t, e.q, rec.Task.ID) {
		t.Fatal("cooldown redispatch pushed second attempt while finished report waited")
	}
	if rec.State != store.Queued {
		t.Fatalf("record state after skipped redispatch = %s, want queued", rec.State)
	}
	if _, err := e.o.Pause("KW-12"); err == nil || !strings.Contains(err.Error(), "its result is in") {
		t.Fatalf("Pause with waiting finished report = %v, want result-is-in error", err)
	}
	e.want(t, store.Queued)

	// On the next pass, collect still matches the Queued record and applies the waiting report.
	e.tick(t)
	got := e.want(t, store.Published)
	if !got.RetryAfter.IsZero() || len(e.gh.published) != 1 {
		t.Fatalf("after collecting waiting report: retryAfter=%v published=%d", got.RetryAfter, len(e.gh.published))
	}
	if mustPending(t, e.q, rec.Task.ID) {
		t.Fatal("unexpected pending task after collecting waiting report")
	}
}

func TestHeldDraftManuallyReadiedTransitionsOutOfWaiting(t *testing.T) {
	t.Parallel()
	t.Run("asked_and_promoted_move_waiting_to_published", func(t *testing.T) {
		e := newEnv(t)
		toPublished(t, e)
		// Simulate a held draft sitting in Waiting.
		now := e.o.Now()
		rec := e.record(t)
		rec.Move(store.Waiting, "held draft", now)
		if err := e.table.Put(rec); err != nil {
			t.Fatal(err)
		}

		e.gh.plans = []flow.Plan{{
			Asked:    true,
			Reason:   "asking CodeRabbit to review 0123456",
			Decision: resolve.Decision{Ask: true, Unlabel: true, OwnerActivityAt: now},
		}}
		e.tick(t)
		got := e.want(t, store.Published)
		if got.Tokens != 0 || got.Reviews != 0 {
			t.Fatalf("spend after unlabel = (%d, %d); want (0, 0)", got.Tokens, got.Reviews)
		}

		// Also verify direct Waiting -> Promoted transitions to Published.
		got.Move(store.Waiting, "held draft", now)
		if err := e.table.Put(got); err != nil {
			t.Fatal(err)
		}
		e.gh.plans = []flow.Plan{{
			Promoted: true,
			Reason:   "ready for review: CodeRabbit reviewed 0123456",
			Decision: resolve.Decision{HandOffReview: true},
		}}
		e.tick(t)
		e.want(t, store.Published)
	})

	t.Run("bare_unlabel_moves_waiting_to_published", func(t *testing.T) {
		e := newEnv(t)
		toPublished(t, e)
		now := e.o.Now()
		rec := e.record(t)
		rec.Move(store.Waiting, "handed off", now)
		rec.FixFailures = 2
		rec.Tokens = 500
		if err := e.table.Put(rec); err != nil {
			t.Fatal(err)
		}
		e.gh.plans = []flow.Plan{{
			Unlabeled: true,
			Reason:    "no unanswered threads from the reviewers that count",
			Decision:  resolve.Decision{Unlabel: true, OwnerActivityAt: now},
		}}
		e.tick(t)
		got := e.want(t, store.Published)
		if got.FixFailures != 0 || got.Tokens != 0 {
			t.Fatalf("after bare unlabel: fixFailures=%d tokens=%d; want 0, 0", got.FixFailures, got.Tokens)
		}
	})
}

func TestRecordPinsAccountAndPassesToGitHubFlows(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	boundAccount := "alice-app"
	e.o.Repos = func(name string) (repoconfig.Config, error) {
		return repoconfig.Config{
			Name:       name,
			Account:    boundAccount,
			CloneURL:   "https://github.com/o/r.git",
			BaseBranch: "main",
			Budget:     task.Budget{MaxTokens: 750_000},
			Spend:      e.spend,
		}, nil
	}
	for range 3 {
		e.tick(t)
	}
	rec := e.record(t)
	if rec.Account != "alice-app" || rec.Task.RepoConfig.Account != "alice-app" {
		t.Fatalf("queued record account = %q / task = %q; want alice-app", rec.Account, rec.Task.RepoConfig.Account)
	}
	// Changing the repo binding later must not unpin an already-started record.
	boundAccount = "bob-token"
	e.work(t, task.ReadyForPR, "clean")
	e.tick(t)
	e.want(t, store.Published)
	if len(e.gh.publishAccounts) != 1 || e.gh.publishAccounts[0] != "alice-app" {
		t.Fatalf("publishAccounts = %v; want [alice-app]", e.gh.publishAccounts)
	}
	e.tick(t)
	if len(e.gh.stateAccounts) == 0 || e.gh.stateAccounts[0] != "alice-app" {
		t.Fatalf("stateAccounts = %v; want alice-app", e.gh.stateAccounts)
	}
	if len(e.gh.planAccounts) == 0 || e.gh.planAccounts[0] != "alice-app" {
		t.Fatalf("planAccounts = %v; want alice-app", e.gh.planAccounts)
	}
}

func TestHandoffWhyAndDetailWithUIUnverified(t *testing.T) {
	t.Parallel()
	onlyUI := flow.Published{UIUnverified: "HTTP 401 from /api/me"}
	if got := handoffWhy(onlyUI); !strings.Contains(got, "unverifiable local UI verification: HTTP 401 from /api/me") {
		t.Fatalf("handoffWhy(onlyUI) = %q", got)
	}
	if got := handoffDetail(onlyUI, true, "fallback"); !strings.Contains(got, "Local UI verification was unverifiable and requires manual verification: HTTP 401 from /api/me") {
		t.Fatalf("handoffDetail(onlyUI) = %q", got)
	}
	combined := flow.Published{
		Unreviewed:   "review failed",
		Protected:    "AGENTS.md",
		UIUnverified: "HTTP 404 on /v2/settings",
	}
	if got := handoffWhy(combined); !strings.Contains(got, "review failed") || !strings.Contains(got, "AGENTS.md") || !strings.Contains(got, "HTTP 404 on /v2/settings") {
		t.Fatalf("handoffWhy(combined) = %q", got)
	}
	if got := handoffDetail(combined, false, "fallback"); !strings.Contains(got, "review failed") || !strings.Contains(got, "AGENTS.md") || !strings.Contains(got, "HTTP 404 on /v2/settings") {
		t.Fatalf("handoffDetail(combined) = %q", got)
	}
}
