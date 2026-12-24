package orchestrator

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/publisher/flow"
	"github.com/jkjamies/agy-sdlc/internal/publisher/resolve"
)

func TestFailuresAreRetriedThenHandedToAPerson(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.o.MaxAttempts = 2
	for i := 0; i < 3; i++ {
		e.tick(t)
	}
	e.work(t, task.Failed, "agy denied command")
	e.tick(t)
	if r := e.want(t, store.Queued); r.Attempts != 2 {
		t.Fatalf("attempts = %d", r.Attempts)
	}
	e.work(t, task.Failed, "agy denied command")
	e.tick(t)
	e.want(t, store.Waiting)
	if len(e.src.comments) != 1 || !strings.Contains(e.src.comments[0], "failed 2 times") {
		t.Fatalf("comments = %v", e.src.comments)
	}
	// Nothing restarts it on its own, however often it ticks.
	e.tick(t)
	e.want(t, store.Waiting)
	if err := e.o.Retry("KW-12"); err != nil {
		t.Fatal(err)
	}
	e.want(t, store.Planned)
}

func TestNeedsHumanStopsWithANote(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for i := 0; i < 3; i++ {
		e.tick(t)
	}
	leaked := "ghs_" + strings.Repeat("Ab1", 12)
	e.work(t, task.NeedsHuman, "the agent reported the ticket blocked: which feed? "+leaked)
	e.tick(t)
	e.want(t, store.Waiting)
	if len(e.src.comments) != 1 || strings.Contains(e.src.comments[0], leaked) {
		t.Fatalf("comments = %v; the note must withhold the credential", e.src.comments)
	}
}

func TestALostQueueItemIsQueuedAgain(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for i := 0; i < 3; i++ {
		e.tick(t)
	}
	// A pending task isn't queued twice.
	e.tick(t)
	if r := e.want(t, store.Queued); r.Attempts != 1 {
		t.Fatalf("attempts = %d; a pending task must not be queued twice", r.Attempts)
	}
	// The worker took it and vanished: the claim is gone, and no result came.
	_, claim, ok, _ := e.q.Claim()
	if !ok {
		t.Fatal("no claim")
	}
	if err := os.Remove(filepath.Join(e.q.Root, "claimed", claim)); err != nil {
		t.Fatal(err)
	}
	e.tick(t)
	if r := e.want(t, store.Queued); r.Attempts != 2 {
		t.Fatalf("attempts = %d; a lost task must go back in the queue", r.Attempts)
	}
	if ok, _ := e.q.Pending("KW-12"); !ok {
		t.Fatal("the lost task wasn't queued again")
	}
}

func TestResultsForUnknownTasksAreDropped(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.q.Push(task.Task{ID: "ghost"})
	e.work(t, task.ReadyForPR, "?")
	e.tick(t)
	if results, _, _ := e.q.Results(); len(results) != 0 {
		t.Fatal("an orphaned result was kept")
	}
}

func TestAResultMovesOnlyTheRecordWaitingForIt(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	toPublished(t, e)
	e.gh.state = flow.PRMerged
	e.tick(t)
	e.want(t, store.Merged)
	// A report for the merged record's old task, stale or forged, changes nothing.
	finishLike(t, e, "KW-12", task.ReadyForPR)
	e.tick(t)
	e.want(t, store.Merged)
	if len(e.gh.published) != 1 {
		t.Fatalf("published %d times; a stale result must not publish again", len(e.gh.published))
	}
	if results, _, _ := e.q.Results(); len(results) != 0 {
		t.Fatal("the stale report was kept")
	}
}

func TestAResultWithNoTaskMovesNothing(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.o.Triager = decline{}
	e.tick(t)
	e.want(t, store.Declined) // never dispatched: its task ID is empty
	forged := filepath.Join(e.q.Root, "done", "00000000000000000001-x.json")
	if err := os.WriteFile(forged, []byte(`{"task_id":"","outcome":"needs_human","reason":"forged"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	// The report is rejected, which the pass reports.
	if err := e.o.Tick(ctx); err == nil {
		t.Fatal("a rejected report must be reported")
	}
	if r := e.want(t, store.Declined); strings.Contains(r.Reason, "forged") {
		t.Fatalf("record = %+v", r)
	}
}

func TestAPoisonReportDoesntStormTheQueue(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for i := 0; i < 3; i++ {
		e.tick(t)
	}
	// The worker's report is garbage. It is rejected, the task counts as
	// lost, and it is retried only up to the limit.
	_, claim, ok, err := e.q.Claim()
	if err != nil || !ok {
		t.Fatalf("Claim() = %q, %v, %v; want claimed task", claim, ok, err)
	}
	if err := os.WriteFile(filepath.Join(e.q.Root, "done", claim), []byte("{garbage"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(e.q.Root, "claimed", claim)); err != nil {
		t.Fatal(err)
	}
	if err := e.o.Tick(ctx); err == nil {
		t.Fatal("first Tick() = nil; want error rejecting malformed report")
	}
	if _, err := os.Stat(filepath.Join(e.q.Root, "done", claim)); !os.IsNotExist(err) {
		t.Fatalf("malformed report still in done/: %v", err)
	}
	rejected, err := os.ReadDir(filepath.Join(e.q.Root, "rejected"))
	if err != nil || len(rejected) != 1 {
		t.Fatalf("rejected/ entries = %v, %v; want 1 rejected report", rejected, err)
	}
	if r := e.want(t, store.Queued); r.Attempts != 2 {
		t.Fatalf("after first Tick(): attempts = %d, want 2", r.Attempts)
	}
	for i := 0; i < 10; i++ {
		if _, c, ok, err := e.q.Claim(); err != nil {
			t.Fatalf("Claim() error = %v", err)
		} else if ok {
			if err := os.Remove(filepath.Join(e.q.Root, "claimed", c)); err != nil {
				t.Fatal(err)
			}
		}
		if err := e.o.Tick(ctx); err != nil {
			t.Fatalf("Tick() %d error = %v", i+2, err)
		}
	}
	r := e.want(t, store.Waiting)
	if r.Attempts != 3 {
		t.Fatalf("attempts = %d; a lost task must stop at the limit", r.Attempts)
	}
}

func TestATicketsSpendIsCountedAcrossItsRuns(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.spend = repoconfig.Spend{MaxTokens: 1_500_000}
	for i := 0; i < 3; i++ {
		e.tick(t)
	}
	e.uses("KW-12", 300_000, 1)
	e.work(t, task.Failed, "the review failed")
	e.tick(t)
	if r := e.want(t, store.Queued); r.Tokens != 300_000 || r.Reviews != 1 || r.Attempts != 2 {
		t.Fatalf("record = %+v; under the cap, a failed run is tried again", r)
	}
	// The second run claims far more than its budget can spend: it counts
	// as twice its 750,000-token budget, which crosses the cap.
	e.uses("KW-12", 1<<62, 99)
	e.work(t, task.Failed, "the review failed again")
	e.tick(t)
	r := e.want(t, store.Waiting)
	if r.Tokens != 1_800_000 || r.Reviews != 1+maxCLIReviewsPerRun || r.Attempts != 2 {
		t.Fatalf("record = %+v; over the cap, no run starts, and a claim is cut to what a run can spend", r)
	}
	if len(e.src.comments) != 1 || !strings.Contains(e.src.comments[0], "spend cap") || !strings.Contains(e.src.comments[0], "1800000 tokens") {
		t.Fatalf("comments = %q; the ticket is told why", e.src.comments)
	}
	if pending, _ := e.q.Pending("KW-12"); pending {
		t.Fatal("a run over the cap was queued")
	}
}

func TestAFixRoundOverTheSpendCapIsHandedOff(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.spend = repoconfig.Spend{MaxReviews: 1}
	e.uses("KW-12", 100_000, 1)
	toPublished(t, e)
	// A message that failed to post before: the handoff starts its tries
	// afresh, and goes out at once.
	rec := e.record(t)
	rec.PostAttempts = 2
	if err := e.table.Put(rec); err != nil {
		t.Fatal(err)
	}
	fix := task.Task{ID: "kodalitywasm-pr7-r1", Kind: task.KindResolve, PR: &task.PullRequest{Number: 7, Round: 1, HeadSHA: "abc"}}
	e.gh.plans = []flow.Plan{{Task: &fix, Reason: "1 unanswered threads"}}
	e.tick(t)
	r := e.want(t, store.Waiting)
	if len(e.gh.handOffs) != 1 || !strings.Contains(e.gh.handOffs[0], "1 CodeRabbit reviews") {
		t.Fatalf("handoffs = %q, record = %+v; the pull request goes to its owner", e.gh.handOffs, r)
	}
	if pending, _ := e.q.Pending(fix.ID); pending {
		t.Fatal("a fix round over the cap was queued")
	}
	// A round planned without the owner's review lifting the label, as
	// after someone else took it off, starts nothing: the spend holds.
	e.gh.plans = []flow.Plan{{Task: &fix, Reason: "the label was taken off"}}
	e.tick(t)
	if r := e.want(t, store.Waiting); r.Reviews != 1 {
		t.Fatalf("record = %+v; only the owner's review starts the spend again", r)
	}
	// The owner's review starts the agent again, and its spend with it.
	e.gh.plans = []flow.Plan{{Task: &fix, Reason: "the owner reviewed", Decision: resolve.Decision{Act: true, Unlabel: true}}}
	e.tick(t)
	if r := e.want(t, store.Fixing); r.Tokens != 0 || r.Reviews != 0 {
		t.Fatalf("record = %+v; the owner's review restarts the spend", r)
	}
}

func TestAReportIsAppliedOnce(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for i := 0; i < 3; i++ {
		e.tick(t)
	}
	e.uses("KW-12", 300_000, 1)
	e.work(t, task.Failed, "the review failed")
	// The pass saves the record but can't acknowledge the report.
	results, names, err := e.q.Results()
	if err != nil || len(names) != 1 {
		t.Fatalf("results = %v, %v", names, err)
	}
	report, err := json.Marshal(results[0])
	if err != nil {
		t.Fatal(err)
	}
	e.tick(t)
	if err := os.WriteFile(filepath.Join(e.q.Root, "done", names[0]), report, 0o600); err != nil {
		t.Fatal(err)
	}
	e.tick(t)
	if r := e.want(t, store.Queued); r.Tokens != 300_000 || r.Attempts != 2 {
		t.Fatalf("record = %+v; a report seen again isn't applied again", r)
	}
	if left, _, _ := e.q.Results(); len(left) != 0 {
		t.Fatalf("reports left = %d; the one seen again is acknowledged", len(left))
	}
}

func TestAResultLeftByAnEarlierRunCountsOnce(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for i := 0; i < 3; i++ {
		e.tick(t)
	}
	e.uses("KW-12", 300_000, 1)
	e.work(t, task.Failed, "the review failed")
	e.tick(t)
	// The next run fails before it clears its outputs: its result.json is
	// still the first run's.
	e.work(t, task.Failed, "the repo config didn't load")
	e.tick(t)
	if r := e.want(t, store.Queued); r.Tokens != 300_000 || r.Reviews != 1 || r.Attempts != 3 {
		t.Fatalf("record = %+v; an earlier run's result counts once", r)
	}
}

func TestAResultFromTheFutureCountsNothing(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for i := 0; i < 3; i++ {
		e.tick(t)
	}
	// A worker whose clock is a day ahead, or that lies. Counted, its result
	// would leave every later one uncounted.
	e.used["KW-12"] = task.Result{
		TaskID: "KW-12", TotalTokens: 300_000, ReviewsUsed: 1,
		Rounds:     []task.Round{{N: 1, Usage: task.Usage{Input: 300_000}}},
		FinishedAt: e.o.Now().Add(24 * time.Hour),
	}
	e.work(t, task.Failed, "the review failed")
	e.tick(t)
	e.uses("KW-12", 100_000, 1)
	e.work(t, task.Failed, "the review failed")
	e.tick(t)
	if r := e.want(t, store.Queued); r.Tokens != 100_000 || r.Reviews != 1 {
		t.Fatalf("record = %+v; the later run must still count", r)
	}
}

func TestAResultThatCantBeReadCountsNothing(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.spend = repoconfig.Spend{MaxTokens: 800_000}
	for i := 0; i < 3; i++ {
		e.tick(t)
	}
	e.work(t, task.Failed, "lost its files")
	e.tick(t)
	if r := e.want(t, store.Queued); r.Tokens != 0 || r.Attempts != 2 {
		t.Fatalf("record = %+v", r)
	}
}

func TestRetryStartsTheSpendAgain(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.spend = repoconfig.Spend{MaxTokens: 800_000}
	for i := 0; i < 3; i++ {
		e.tick(t)
	}
	e.uses("KW-12", 850_000, 1)
	e.work(t, task.Failed, "too big")
	e.tick(t)
	e.want(t, store.Waiting)
	if err := e.o.Retry("KW-12"); err != nil {
		t.Fatal(err)
	}
	if r := e.want(t, store.Planned); r.Tokens != 0 || r.Reviews != 0 {
		t.Fatalf("record = %+v; a retry starts the spend again", r)
	}
}

func TestEachRunIsIssuedAnew(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.spend = repoconfig.Spend{MaxTokens: 800_000}
	for i := 0; i < 3; i++ {
		e.tick(t)
	}
	first := e.want(t, store.Queued).Task.Issued
	if first.IsZero() {
		t.Fatal("a queued task must say when it was issued: publishing keeps its record for one run")
	}
	e.uses("KW-12", 850_000, 1)
	e.work(t, task.Failed, "too big")
	e.tick(t)
	e.want(t, store.Waiting)
	if err := e.o.Retry("KW-12"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		e.tick(t)
	}
	if again := e.want(t, store.Queued).Task.Issued; !again.After(first) {
		t.Fatalf("issued at %v, then at %v; a retry is a run of its own", first, again)
	}
}

func TestARecordKeepsEachRunsModelAndTokens(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for range 3 {
		e.tick(t)
	}
	firstIssued := e.want(t, store.Queued).Task.Issued
	flash := task.Model{ID: "gemini-3.8-flash-high", Label: "Gemini 3.8 Flash (High)", Effort: "high"}
	e.used["KW-12"] = task.Result{TaskID: "KW-12", Outcome: task.Failed, Model: &flash, ReviewsUsed: 1, TotalTokens: 3000, FinishedAt: e.o.Now(),
		Rounds: []task.Round{{N: 1, Usage: task.Usage{Input: 900, Output: 100, Thinking: 50, CacheRead: 5000}}, {N: 2, Usage: task.Usage{Input: 1800, Output: 200, Thinking: 100, CacheRead: 10000}}}}
	e.work(t, task.Failed, "the review failed")
	e.tick(t)
	r := e.want(t, store.Queued)
	want := store.Run{TaskID: "KW-12", Issued: firstIssued, FinishedAt: e.used["KW-12"].FinishedAt, Outcome: "failed", Model: flash, Rounds: 2,
		Usage: task.Usage{Input: 2700, Output: 300, Thinking: 150, CacheRead: 15000}, ReviewStats: task.ReviewStats{CLIReviews: 1}, Stage: "run", Mode: "implementing", Why: "the built-in default"}
	if len(r.Runs) != 1 || r.Runs[0] != want {
		t.Fatalf("Runs = %+v; want %+v", r.Runs, want)
	}

	// The result is the worker's claim: a forged one is cut to what a run
	// of the task can spend, in rounds and tokens, and its model's names to
	// a line.
	many := make([]task.Round, 100)
	for i := range many {
		many[i] = task.Round{N: i + 1, Usage: task.Usage{Input: 1 << 60, Output: 1 << 60, Thinking: 1 << 60, CacheRead: 1 << 60}}
	}
	long := strings.Repeat("Gemini ", 100)
	e.used["KW-12"] = task.Result{TaskID: "KW-12", Outcome: task.Failed, Model: &task.Model{ID: long, Label: long, Effort: long}, ReviewsUsed: 1 << 30,
		FinishedAt: e.o.Now(), Rounds: many}
	e.work(t, task.Failed, "the review failed again")
	e.tick(t)
	r = e.record(t)
	b := r.Task.Budget
	got := r.Runs[len(r.Runs)-1]
	wantTokens := 2*b.Tokens() + (200*b.Tokens())/task.CacheReadTokenWeightDivisor
	if got.Rounds != b.MaxRounds() || got.Usage.Input != 2*b.Tokens() || got.Tokens() != wantTokens || got.Usage.CacheRead != 200*b.Tokens() || got.ReviewStats.CLIReviews != maxCLIReviewsPerRun {
		t.Errorf("a forged run kept as %+v", got)
	}
	if len([]rune(got.Model.Label)) != 100 || len([]rune(got.Model.ID)) != 100 || len([]rune(got.Model.Effort)) != 40 {
		t.Errorf("a forged model kept as %+v", got.Model)
	}
}

func TestActivePullRequestOwnerReplyResetsSpend(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.spend = repoconfig.Spend{MaxTokens: 900_000, MaxReviews: 2}
	e.uses("KW-12", 700_000, 1)
	toPublished(t, e)

	r := e.want(t, store.Published)
	if r.Tokens != 700_000 || r.Reviews != 1 {
		t.Fatalf("initial published spend = %d tokens, %d reviews", r.Tokens, r.Reviews)
	}

	// An older owner comment predating CountedAt (as on an adopted PR) records
	// OwnerActivityAt without wiping the latest run's spend.
	older := r.CountedAt.Add(-time.Minute)
	e.gh.plans = []flow.Plan{{Reason: "waiting", Decision: resolve.Decision{OwnerActivityAt: older}}}
	e.tick(t)
	r = e.want(t, store.Published)
	if r.Tokens != 700_000 || r.Reviews != 1 || !r.OwnerActivityAt.Equal(older) {
		t.Fatalf("after older owner activity = %+v", r)
	}

	// A new owner review or thread reply on the active PR resets active spend
	// even when Unlabel is false, allowing the next fix round to start.
	replyAt := r.CountedAt.Add(time.Minute)
	fix := task.Task{ID: "kodalitywasm-pr7-r1", Kind: task.KindResolve, PR: &task.PullRequest{Number: 7, Round: 1, HeadSHA: "abc"}}
	e.gh.plans = []flow.Plan{{Task: &fix, Reason: "owner replied", Decision: resolve.Decision{Act: true, OwnerActivityAt: replyAt}}}
	e.tick(t)
	r = e.want(t, store.Fixing)
	if r.Tokens != 0 || r.Reviews != 0 || !r.OwnerActivityAt.Equal(replyAt) {
		t.Fatalf("after owner reply = %+v; want spend reset to 0", r)
	}

	// Finish round 1 after replyAt, charging 600,000 tokens and 1 review, then
	// start round 2.
	e.jump(2 * time.Minute)
	e.uses(fix.ID, 600_000, 1)
	e.work(t, task.ReadyForPR, "round 1")
	e.tick(t)
	r = e.want(t, store.Published)
	if r.Tokens != 600_000 || r.Reviews != 1 {
		t.Fatalf("after round 1 = %d tokens, %d reviews", r.Tokens, r.Reviews)
	}
	fix2 := task.Task{ID: "kodalitywasm-pr7-r2", Kind: task.KindResolve, PR: &task.PullRequest{Number: 7, Round: 2, HeadSHA: "def"}}
	e.gh.plans = []flow.Plan{{Task: &fix2, Reason: "new bot thread", Decision: resolve.Decision{Act: true, OwnerActivityAt: replyAt}}}
	e.tick(t)
	e.want(t, store.Fixing)

	// The owner replies while round 2 is fixing; round 2 finishes later with
	// 70,000 tokens and 1 review, temporarily bringing the total to 670,000 and
	// 2 reviews (at MaxReviews). The next Published pass must drop round 1's
	// pre-reply spend and retain only round 2's post-reply usage so round 3 runs.
	e.jump(time.Minute)
	inFlightReply := e.o.Now()
	e.jump(time.Minute)
	e.uses(fix2.ID, 70_000, 1)
	e.work(t, task.ReadyForPR, "round 2")
	e.tick(t)
	r = e.want(t, store.Published)
	if r.Tokens != 670_000 || r.Reviews != 2 {
		t.Fatalf("before PlanRound sees in-flight reply = %d tokens, %d reviews", r.Tokens, r.Reviews)
	}
	fix3 := task.Task{ID: "kodalitywasm-pr7-r3", Kind: task.KindResolve, PR: &task.PullRequest{Number: 7, Round: 3, HeadSHA: "ghi"}}
	e.gh.plans = []flow.Plan{{Task: &fix3, Reason: "owner replied during round 2", Decision: resolve.Decision{Act: true, OwnerActivityAt: inFlightReply}}}
	e.tick(t)
	r = e.want(t, store.Fixing)
	if r.Tokens != 70_000 || r.Reviews != 1 || !r.OwnerActivityAt.Equal(inFlightReply) {
		t.Fatalf("after in-flight owner reply = %d tokens, %d reviews, activity=%v; want 70000, 1, %v",
			r.Tokens, r.Reviews, r.OwnerActivityAt, inFlightReply)
	}

	// A clock-skewed result stamped at or before OwnerActivityAt advances
	// CountedAt without charging pre-activity spend, and applyOwnerActivity
	// retains post-activity Usage and ReviewStats spend.
	skewedAt := r.CountedAt.Add(time.Second)
	futureOwner := skewedAt.Add(time.Minute)
	skewRec := e.record(t)
	skewRec.OwnerActivityAt = futureOwner
	if err := e.table.Put(skewRec); err != nil {
		t.Fatal(err)
	}
	e.used[fix3.ID] = task.Result{
		TaskID: fix3.ID, TotalTokens: 50_000, ReviewsUsed: 1,
		Rounds:     []task.Round{{N: 1, Usage: task.Usage{Input: 50_000}}},
		FinishedAt: skewedAt,
	}
	e.work(t, task.ReadyForPR, "round 3")
	e.tick(t)
	r = e.want(t, store.Published)
	if r.Tokens != 70_000 || r.Reviews != 1 || !r.CountedAt.Equal(skewedAt) {
		t.Fatalf("after pre-activity skewed result = %+v", r)
	}
	structured := store.Record{
		Tokens:    90_000,
		Reviews:   3,
		CountedAt: skewedAt.Add(2 * time.Minute),
		Runs: []store.Run{
			{FinishedAt: skewedAt, Usage: task.Usage{Input: 40_000, Output: 10_000}, ReviewStats: task.ReviewStats{CLIReviews: 2}},
			{FinishedAt: skewedAt.Add(2 * time.Minute), Usage: task.Usage{Input: 25_000, Output: 15_000}, ReviewStats: task.ReviewStats{CLIReviews: 1}},
		},
	}
	applyOwnerActivity(&structured, skewedAt.Add(time.Minute))
	if structured.Tokens != 40_000 || structured.Reviews != 1 {
		t.Fatalf("structured Run retention = %d tokens, %d reviews; want 40000, 1", structured.Tokens, structured.Reviews)
	}
}

func TestRetryBackoffGatesTaskFailedAndPreservesCheckpoint(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.o.MaxAttempts = 3
	e.o.RetryBackoff = []time.Duration{30 * time.Second, 2 * time.Minute}
	e.o.HasPatch = func(task.Task) error { return nil }
	for range 3 {
		e.tick(t)
	}
	r := e.want(t, store.Queued)
	if r.Attempts != 1 || !r.RetryAfter.IsZero() {
		t.Fatalf("initial Queued = (attempts %d, retryAfter %v)", r.Attempts, r.RetryAfter)
	}

	// Simulate attempt 1 failing after writing an unverified partial patch checkpoint.
	it, claim, ok, err := e.q.Claim()
	if err != nil || !ok {
		t.Fatalf("Claim = %v, %v", ok, err)
	}
	ranAt := e.o.Now()
	e.used[it.Task.ID] = task.Result{
		TaskID:        it.Task.ID,
		Patch:         "change.patch",
		PatchVerified: false,
		StartedAt:     ranAt,
		FinishedAt:    ranAt,
	}
	if err := e.q.Finish(claim, queue.Done{TaskID: it.Task.ID, Outcome: task.Failed, Reason: "agy exited 1: failed to start conversation", Finished: ranAt}); err != nil {
		t.Fatal(err)
	}

	e.tick(t)
	r = e.want(t, store.Queued)
	if r.Attempts != 1 {
		t.Fatalf("Attempts during first cooldown = %d, want 1", r.Attempts)
	}
	if r.RetryAfter.IsZero() {
		t.Fatal("RetryAfter = zero after task.Failed, want cooldown deadline")
	}
	if !r.Task.Resume || !r.UnverifiedCheckpoint {
		t.Fatalf("Resume/UnverifiedCheckpoint lost during cooldown: resume=%v unverified=%v", r.Task.Resume, r.UnverifiedCheckpoint)
	}
	if mustPending(t, e.q, r.Task.ID) {
		t.Fatal("task dispatched to queue while still in cooldown")
	}
	if len(r.History) == 0 || !strings.Contains(r.History[len(r.History)-1].Why, "waiting 30s before retry") {
		t.Fatalf("history = %+v, want 30s retry cooldown entry", r.History)
	}

	// Before the cooldown expires, another tick keeps it waiting in Queued.
	e.jump(10 * time.Second)
	e.tick(t)
	r = e.want(t, store.Queued)
	if r.Attempts != 1 || r.RetryAfter.IsZero() || mustPending(t, e.q, r.Task.ID) {
		t.Fatalf("dispatched early after 10s: attempts=%d retryAfter=%v pending=%v", r.Attempts, r.RetryAfter, mustPending(t, e.q, r.Task.ID))
	}

	// Past the 30s deadline, the next tick clears RetryAfter and enqueues attempt 2.
	e.jump(25 * time.Second)
	e.tick(t)
	r = e.want(t, store.Queued)
	if r.Attempts != 2 || !r.RetryAfter.IsZero() || !mustPending(t, e.q, r.Task.ID) {
		t.Fatalf("after 30s cooldown: attempts=%d retryAfter=%v pending=%v", r.Attempts, r.RetryAfter, mustPending(t, e.q, r.Task.ID))
	}

	// Attempt 2 fails: second backoff is 2m.
	e.work(t, task.Failed, "transient failure 2")
	e.tick(t)
	r = e.want(t, store.Queued)
	if r.Attempts != 2 || r.RetryAfter.IsZero() || mustPending(t, e.q, r.Task.ID) {
		t.Fatalf("during 2m cooldown: attempts=%d retryAfter=%v pending=%v", r.Attempts, r.RetryAfter, mustPending(t, e.q, r.Task.ID))
	}
	if len(r.History) == 0 || !strings.Contains(r.History[len(r.History)-1].Why, "waiting 2m0s before retry") {
		t.Fatalf("history = %+v, want 2m retry cooldown entry", r.History)
	}

	e.jump(2 * time.Minute)
	e.tick(t)
	r = e.want(t, store.Queued)
	if r.Attempts != 3 || !r.RetryAfter.IsZero() || !mustPending(t, e.q, r.Task.ID) {
		t.Fatalf("after 2m cooldown: attempts=%d retryAfter=%v pending=%v", r.Attempts, r.RetryAfter, mustPending(t, e.q, r.Task.ID))
	}

	// Attempt 3 hits MaxAttempts and parks in Waiting with RetryAfter cleared.
	e.work(t, task.Failed, "permanent failure")
	e.tick(t)
	r = e.want(t, store.Waiting)
	if !r.RetryAfter.IsZero() {
		t.Fatalf("Waiting RetryAfter = %v, want zero", r.RetryAfter)
	}
}

func TestRetryBackoffGatesLostQueueTaskAndExhaustsToWaiting(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.o.MaxAttempts = 2
	e.o.RetryBackoff = []time.Duration{30 * time.Second}
	for range 3 {
		e.tick(t)
	}
	e.want(t, store.Queued)

	// Swap in an empty queue directory so the pending task appears lost.
	q2 := queue.Dir{Root: t.TempDir(), Now: e.o.Now}
	e.o.Queue = q2
	e.tick(t)
	r := e.want(t, store.Queued)
	if r.Attempts != 1 || r.RetryAfter.IsZero() || mustPending(t, q2, r.Task.ID) {
		t.Fatalf("lost task cooldown: attempts=%d retryAfter=%v pending=%v", r.Attempts, r.RetryAfter, mustPending(t, q2, r.Task.ID))
	}

	e.jump(31 * time.Second)
	e.tick(t)
	r = e.want(t, store.Queued)
	if r.Attempts != 2 || !r.RetryAfter.IsZero() || !mustPending(t, q2, r.Task.ID) {
		t.Fatalf("lost task after cooldown: attempts=%d retryAfter=%v pending=%v", r.Attempts, r.RetryAfter, mustPending(t, q2, r.Task.ID))
	}

	// Losing the task again at MaxAttempts moves to Waiting with RetryAfter zero.
	q3 := queue.Dir{Root: t.TempDir(), Now: e.o.Now}
	e.o.Queue = q3
	e.tick(t)
	r = e.want(t, store.Waiting)
	if !r.RetryAfter.IsZero() {
		t.Fatalf("Waiting RetryAfter after lost exhaustion = %v, want zero", r.RetryAfter)
	}
}

type partialListTable struct {
	Table
	hideID  string
	listErr error
}

func (p *partialListTable) List() ([]store.Record, error) {
	recs, err := p.Table.List()
	if p.hideID != "" {
		recs = slices.DeleteFunc(recs, func(r store.Record) bool { return r.ID == p.hideID })
	}
	return recs, errors.Join(err, p.listErr)
}

type partialResultsQueue struct {
	Queue
	resErr error
	acked  []string
}

func (p *partialResultsQueue) Results() ([]queue.Done, []string, error) {
	results, names, err := p.Queue.Results()
	return results, names, errors.Join(err, p.resErr)
}

func (p *partialResultsQueue) Ack(name string) error {
	p.acked = append(p.acked, name)
	return p.Queue.Ack(name)
}

func TestCollectPreservesPartialResultsAndSkipsAckOnIncompleteList(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	// Seed two queued records (KW-12 and KW-13) and one settled fixing record (KW-14).
	now := e.o.Now()
	rec12 := store.Record{
		ID: "KW-12", State: store.Queued, Source: "jira", Created: now,
		Ticket: e.ticket,
		Task:   task.Task{ID: "KW-12", Kind: task.KindNew, Repo: "kodalitywasm"},
	}
	rec13 := store.Record{
		ID: "KW-13", State: store.Queued, Source: "jira", Created: now.Add(time.Second),
		Ticket: e.ticket,
		Task:   task.Task{ID: "KW-13", Kind: task.KindNew, Repo: "kodalitywasm"},
	}
	rec13.Ticket.Key = "KW-13"
	rec14 := store.Record{
		ID: "KW-14", State: store.Fixing, Source: "jira", PR: 9, Created: now.Add(2 * time.Second),
		Ticket: e.ticket,
		Task:   task.Task{ID: "kodalitywasm-pr9-r1", Kind: task.KindResolve, Repo: "kodalitywasm", PR: &task.PullRequest{Number: 9, Round: 1}},
	}
	rec14.Ticket.Key = "KW-14"
	rec14.Move(store.Merged, "the pull request merged", now.Add(3*time.Second))
	for _, r := range []store.Record{rec12, rec13, rec14} {
		if err := e.table.Put(r); err != nil {
			t.Fatal(err)
		}
	}
	finishLike(t, e, "KW-12", task.ReadyForPR)
	finishLike(t, e, "KW-13", task.ReadyForPR)
	finishLike(t, e, "kodalitywasm-pr9-r1", task.Cancelled)

	pt := &partialListTable{Table: e.table, hideID: "KW-13", listErr: errors.New("corrupt kw-13.json")}
	pq := &partialResultsQueue{Queue: e.q, resErr: errors.New("corrupt done/bad.json")}
	e.o.Table = pt
	e.o.Queue = pq

	err := e.o.collect(ctx)
	if err == nil || !strings.Contains(err.Error(), "corrupt kw-13.json") || !strings.Contains(err.Error(), "corrupt done/bad.json") {
		t.Fatalf("collect() err = %v; want both listErr and resErr", err)
	}
	// Loaded KW-12 moved to Verified and loaded settled KW-14 was applied and acked.
	got12, _, _ := e.table.Get("KW-12")
	got13, _, _ := e.table.Get("KW-13")
	got14, _, _ := e.table.Get("KW-14")
	if got12.State != store.Verified || got13.State != store.Queued || got14.Applied == "" {
		t.Fatalf("states after partial collect: KW-12=%s KW-13=%s KW-14.Applied=%q", got12.State, got13.State, got14.Applied)
	}
	// KW-13's report must remain queued (NOT acked) while Table.List() was incomplete.
	remResults, _, _ := e.q.Results()
	if len(remResults) != 1 || remResults[0].TaskID != "KW-13" {
		t.Fatalf("remaining results = %+v; want KW-13 preserved in queue", remResults)
	}

	// Once Table.List() and Queue.Results() recover, KW-13's report applies and acks cleanly.
	pt.hideID, pt.listErr = "", nil
	pq.resErr = nil
	if err := e.o.collect(ctx); err != nil {
		t.Fatalf("collect() after recovery = %v", err)
	}
	got13, _, _ = e.table.Get("KW-13")
	if got13.State != store.Verified {
		t.Fatalf("KW-13 after recovery = %s, want verified", got13.State)
	}
	if rem, _, _ := e.q.Results(); len(rem) != 0 {
		t.Fatalf("remaining results after recovery = %+v, want empty", rem)
	}
}
