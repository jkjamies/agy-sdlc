package orchestrator

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/notify"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/publisher/flow"
	"github.com/jkjamies/agy-sdlc/internal/publisher/resolve"
)

func TestReviewStatsTelemetryAccountingAndDedup(t *testing.T) {
	t.Parallel()
	t.Run("runOf bounds worker ReviewStats and zeros PRReviews", func(t *testing.T) {
		res := task.Result{
			TaskID:      "KW-12",
			Outcome:     task.ReadyForPR,
			ReviewsUsed: 5,
			ReviewStats: &task.ReviewStats{
				CLIReviews: 99,
				PRReviews:  50,
				Critical:   -2,
				Major:      50000,
				Minor:      3,
				Nitpick:    1,
				Accepted:   4,
				Rejected:   2,
				Escalated:  99999,
			},
		}
		got := runOf(res, task.Budget{MaxTokens: 1000})
		want := task.ReviewStats{
			CLIReviews: maxCLIReviewsPerRun,
			PRReviews:  0,
			Critical:   0,
			Major:      1000,
			Minor:      3,
			Nitpick:    1,
			Accepted:   4,
			Rejected:   2,
			Escalated:  1000,
		}
		if got.ReviewStats != want {
			t.Fatalf("runOf ReviewStats=%+v, want %+v", got.ReviewStats, want)
		}
		if got.ReviewFixed {
			t.Fatalf("runOf without review-fix round set ReviewFixed=true")
		}

		resRevFix := task.Result{
			TaskID:      "KW-12",
			Outcome:     task.Failed,
			ReviewsUsed: 1,
			Rounds: []task.Round{
				{N: 1, Checks: []task.CheckResult{{Name: "test", OK: true}}, Review: &task.Review{Blocking: 1}},
				{N: 2, Verdict: "agent failed"},
			},
		}
		if gotRevFix := runOf(resRevFix, task.Budget{MaxTokens: 1000}); !gotRevFix.ReviewFixed {
			t.Fatalf("runOf with non-clean round 1 review followed by round 2 did not set ReviewFixed=true")
		}
		resCheckFixOnly := task.Result{
			TaskID:      "KW-12",
			Outcome:     task.ReadyForPR,
			ReviewsUsed: 1,
			Rounds: []task.Round{
				{N: 1, Checks: []task.CheckResult{{Name: "test", OK: false}}},
				{N: 2, Checks: []task.CheckResult{{Name: "test", OK: true}}, Review: &task.Review{Clean: true}},
			},
		}
		if gotCheckOnly := runOf(resCheckFixOnly, task.Budget{MaxTokens: 1000}); gotCheckOnly.ReviewFixed {
			t.Fatalf("runOf with check-fix followed by clean review set ReviewFixed=true")
		}
	})

	t.Run("PlanRound ObservePR and Publish dispositions deduplicate into Record", func(t *testing.T) {
		e := newEnv(t)
		now := e.o.Now()
		rec := store.Record{
			ID:     "KW-12",
			Source: "jira",
			State:  store.Published,
			PR:     7,
			Ticket: e.ticket,
		}
		if err := e.table.Put(rec); err != nil {
			t.Fatal(err)
		}
		obs1 := flow.PRReviewObservation{
			Delta:   task.ReviewStats{PRReviews: 1, Major: 1, Minor: 1},
			Seen:    flow.PRReviewSeen{Heads: []string{"sha1"}, Threads: []string{"T1", "T2"}},
			Threads: []resolve.BotThread{{NodeID: "T1", Severity: "major"}, {NodeID: "T2", Severity: "minor"}},
		}
		// Second plan duplicates sha1 and T1 while adding sha2 and T3.
		obs2 := flow.PRReviewObservation{
			Delta:   task.ReviewStats{PRReviews: 2, Major: 1, Critical: 1},
			Seen:    flow.PRReviewSeen{Heads: []string{"sha1", "sha2"}, Threads: []string{"T1", "T3"}},
			Threads: []resolve.BotThread{{NodeID: "T1", Severity: "major"}, {NodeID: "T3", Severity: "critical"}},
		}
		e.gh.plans = []flow.Plan{
			{ReviewTelemetry: obs1},
			{ReviewTelemetry: obs2},
		}
		if err := e.o.Tick(ctx); err != nil {
			t.Fatal(err)
		}
		if err := e.o.Tick(ctx); err != nil {
			t.Fatal(err)
		}
		got, _, err := e.table.Get("KW-12")
		if err != nil {
			t.Fatal(err)
		}
		wantAfterPlans := task.ReviewStats{PRReviews: 2, Critical: 1, Major: 1, Minor: 1}
		if got.Total.ReviewStats != wantAfterPlans {
			t.Fatalf("after 2 PlanRound ticks Total.ReviewStats = %+v, want %+v", got.Total.ReviewStats, wantAfterPlans)
		}

		// Verified resolve task applies dispositions onto matching Run and deduplicates retries.
		got.State = store.Verified
		got.Task = task.Task{ID: "kodalitywasm-pr7-r1", Kind: task.KindResolve, Repo: "kodalitywasm", PR: &task.PullRequest{Number: 7, Round: 1}}
		got.Runs = append(got.Runs, store.Run{
			TaskID:      "kodalitywasm-pr7-r1",
			FinishedAt:  now,
			ReviewStats: task.ReviewStats{CLIReviews: 1, Accepted: 1},
		})
		got.Total.Add(store.Run{ReviewStats: task.ReviewStats{CLIReviews: 1, Accepted: 1}})
		if err := e.table.Put(got); err != nil {
			t.Fatal(err)
		}
		e.gh.pubResult = &flow.Published{
			PR:          7,
			Answered:    true,
			ReviewStats: task.ReviewStats{Accepted: 1, Rejected: 1, Escalated: 1},
			ReviewDispositions: []flow.ReviewDisposition{
				{Key: "T1:1", Verdict: task.VerdictFixed},
				{Key: "T2:1", Verdict: task.VerdictInvalid},
				{Key: "T3:1", Verdict: task.VerdictNeedsPerson},
			},
		}
		if err := e.o.Tick(ctx); err != nil {
			t.Fatal(err)
		}
		// Simulate ErrAlreadyPublished retry with same dispositions (still no double count).
		got2, _, _ := e.table.Get("KW-12")
		got2.State = store.Verified
		if err := e.table.Put(got2); err != nil {
			t.Fatal(err)
		}
		e.gh.publishErr = flow.ErrAlreadyPublished
		e.gh.partial = *e.gh.pubResult
		if err := e.o.Tick(ctx); err != nil {
			t.Fatal(err)
		}
		e.gh.publishErr = nil

		// Fallback synthetic delta without Seen slices, then observePRBeforeClose on PRMerged.
		e.gh.state = flow.PRMerged
		e.gh.observations = []flow.PRReviewObservation{{Delta: task.ReviewStats{PRReviews: 1, Nitpick: 2}}}
		if err := e.o.Tick(ctx); err != nil {
			t.Fatal(err)
		}
		finalRec, _, err := e.table.Get("KW-12")
		if err != nil {
			t.Fatal(err)
		}
		if finalRec.State != store.Merged {
			t.Fatalf("final State = %s, want Merged", finalRec.State)
		}
		wantFinal := task.ReviewStats{
			CLIReviews: 1,
			PRReviews:  3,
			Critical:   1,
			Major:      1,
			Minor:      1,
			Nitpick:    2,
			Accepted:   2,
			Rejected:   1,
			Escalated:  1,
		}
		if finalRec.Total.ReviewStats != wantFinal {
			t.Fatalf("final Total.ReviewStats = %+v, want %+v", finalRec.Total.ReviewStats, wantFinal)
		}
		if finalRec.Runs[0].ReviewStats.Accepted != 2 || finalRec.Runs[0].ReviewStats.Rejected != 1 || finalRec.Runs[0].ReviewStats.Escalated != 1 {
			t.Fatalf("resolve Run.ReviewStats = %+v, want dispositions attributed to run", finalRec.Runs[0].ReviewStats)
		}

		// Adopt captures initial PR telemetry.
		e.gh.state = ""
		e.gh.observations = []flow.PRReviewObservation{{
			Delta:   task.ReviewStats{PRReviews: 1, Critical: 1},
			Seen:    flow.PRReviewSeen{Heads: []string{"adopt-sha"}, Threads: []string{"T-adopt"}},
			Threads: []resolve.BotThread{{NodeID: "T-adopt", Severity: "critical"}},
		}}
		if _, err := e.o.Adopt(ctx, "o/r#42"); err != nil {
			t.Fatalf("Adopt() error = %v", err)
		}
		recs, err := e.table.List()
		if err != nil {
			t.Fatal(err)
		}
		var adopted *store.Record
		for i := range recs {
			if recs[i].PR == 42 {
				adopted = &recs[i]
			}
		}
		if adopted == nil {
			t.Fatalf("adopted PR #42 not found in %d records", len(recs))
		}
		if adopted.Total.ReviewStats != (task.ReviewStats{PRReviews: 1, Critical: 1}) {
			t.Fatalf("adopted Total.ReviewStats = %+v, want PRReviews=1 Critical=1", adopted.Total.ReviewStats)
		}
	})

	t.Run("Partial Publish failure preserves dispositions and PlanRound recovers unpersisted Telemetry", func(t *testing.T) {
		e := newEnv(t)
		rec := store.Record{
			ID:     "KW-13",
			Source: "jira",
			State:  store.Published,
			PR:     8,
			Ticket: e.ticket,
		}
		if err := e.table.Put(rec); err != nil {
			t.Fatal(err)
		}
		// PlanRound returns empty Delta (as after an unpersisted pass where flow
		// already wrote CountedHeads) while carrying Telemetry snapshot: orchestrator
		// still recovers missing stats without double-counting once persisted.
		e.gh.plans = []flow.Plan{
			{ReviewTelemetry: flow.PRReviewObservation{
				Telemetry: resolve.ReviewTelemetry{
					ReviewedHeads: []string{"snap-sha"},
					BotThreads:    []resolve.BotThread{{NodeID: "T-snap", Severity: "major"}},
				},
			}},
			{ReviewTelemetry: flow.PRReviewObservation{
				Telemetry: resolve.ReviewTelemetry{
					ReviewedHeads: []string{"snap-sha"},
					BotThreads:    []resolve.BotThread{{NodeID: "T-snap", Severity: "major"}},
				},
			}},
		}
		if err := e.o.Tick(ctx); err != nil {
			t.Fatal(err)
		}
		if err := e.o.Tick(ctx); err != nil {
			t.Fatal(err)
		}
		got, _, err := e.table.Get("KW-13")
		if err != nil {
			t.Fatal(err)
		}
		if got.Total.ReviewStats != (task.ReviewStats{PRReviews: 1, Major: 1}) {
			t.Fatalf("snapshot recovery Total.ReviewStats = %+v, want PRReviews=1 Major=1", got.Total.ReviewStats)
		}

		// Partial Publish failure (err != nil with already-answered ReviewDispositions)
		// still records dispositions once and deduplicates retries.
		got.State = store.Verified
		got.Task = task.Task{ID: "kodalitywasm-pr8-r1", Kind: task.KindResolve, Repo: "kodalitywasm", PR: &task.PullRequest{Number: 8, Round: 1}}
		if err := e.table.Put(got); err != nil {
			t.Fatal(err)
		}
		partialPub := flow.Published{
			PR:          8,
			ReviewStats: task.ReviewStats{Accepted: 1},
			ReviewDispositions: []flow.ReviewDisposition{
				{Key: "T-snap:1", Verdict: task.VerdictFixed},
			},
		}
		e.gh.publishErr = errors.New("record round: write failed")
		e.gh.partial = partialPub
		if err := e.o.Tick(ctx); err == nil {
			t.Fatal("expected publish error on partial failure")
		}
		got2, _, _ := e.table.Get("KW-13")
		if got2.Total.ReviewStats != (task.ReviewStats{PRReviews: 1, Major: 1, Accepted: 1}) {
			t.Fatalf("after partial Publish failure Total.ReviewStats = %+v, want Accepted=1 preserved", got2.Total.ReviewStats)
		}
		e.gh.publishErr = nil
		e.gh.pubResult = &partialPub
		e.gh.partial = flow.Published{}
		if err := e.o.Tick(ctx); err != nil {
			t.Fatal(err)
		}
		got3, _, _ := e.table.Get("KW-13")
		if got3.Total.ReviewStats != (task.ReviewStats{PRReviews: 1, Major: 1, Accepted: 1}) {
			t.Fatalf("after retry Publish Total.ReviewStats = %+v, want no double-count", got3.Total.ReviewStats)
		}
	})
}

func TestPlanRoundPromotionSurvivesTelemetryWriteFailure(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	rec := store.Record{
		ID:     "KW-12",
		Source: "jira",
		State:  store.Published,
		PR:     7,
		PRURL:  "https://github.com/o/r/pull/7",
		Linked: true,
		Ticket: e.ticket,
	}
	if err := e.table.Put(rec); err != nil {
		t.Fatal(err)
	}
	var notices []notify.Notice
	e.o.Notify = func(_ context.Context, n notify.Notice) error {
		notices = append(notices, n)
		return nil
	}
	e.gh.planFails = 1
	e.gh.planErr = errors.New("write pr telemetry: disk full")
	e.gh.planPartial = flow.Plan{
		Promoted: true,
		Reason:   "ready for review: checks passed and review settled",
		ReviewTelemetry: flow.PRReviewObservation{
			Delta:   task.ReviewStats{PRReviews: 1, Minor: 1},
			Seen:    flow.PRReviewSeen{Heads: []string{"sha-promo"}, Threads: []string{"T-promo"}},
			Threads: []resolve.BotThread{{NodeID: "T-promo", Severity: "minor"}},
		},
	}

	err := e.o.Tick(ctx)
	if err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("Tick() error = %v, want telemetry write error preserved", err)
	}
	if len(notices) != 1 || !strings.Contains(notices[0].Subtitle, "is ready for review") {
		t.Fatalf("notices = %+v, want 1 ready-for-review notice", notices)
	}
	if len(e.src.comments) != 1 || !strings.Contains(e.src.comments[0], "ready for review") {
		t.Fatalf("ticket comments = %+v, want ready-for-review note", e.src.comments)
	}
	got := e.record(t)
	if !got.ReadFailingSince.IsZero() || got.Failures != 0 {
		t.Fatalf("record failure state = ReadFailingSince:%v Failures:%d, want cleared", got.ReadFailingSince, got.Failures)
	}
	if got.Reason != "ready for review: checks passed and review settled" {
		t.Fatalf("record Reason = %q, want ready-for-review reason", got.Reason)
	}
	if got.Total.ReviewStats != (task.ReviewStats{PRReviews: 1, Minor: 1}) {
		t.Fatalf("record Total.ReviewStats = %+v, want PRReviews=1 Minor=1", got.Total.ReviewStats)
	}

	// Next pass sees an already-ready PR and must not duplicate notice or stats.
	e.gh.plans = []flow.Plan{{
		Reason: "waiting for reviewer",
		ReviewTelemetry: flow.PRReviewObservation{
			Delta:   task.ReviewStats{PRReviews: 1, Minor: 1},
			Seen:    flow.PRReviewSeen{Heads: []string{"sha-promo"}, Threads: []string{"T-promo"}},
			Threads: []resolve.BotThread{{NodeID: "T-promo", Severity: "minor"}},
		},
	}}
	e.tick(t)
	if len(notices) != 1 {
		t.Fatalf("notices after follow-up pass = %d, want 1", len(notices))
	}
	got2 := e.record(t)
	if got2.Total.ReviewStats != (task.ReviewStats{PRReviews: 1, Minor: 1}) {
		t.Fatalf("record Total.ReviewStats after follow-up pass = %+v, want no double-count", got2.Total.ReviewStats)
	}
}

func TestStartThreadsTriageRiskOntoTask(t *testing.T) {
	t.Parallel()
	cases := []struct {
		recRisk  string
		wantRisk string
	}{
		{recRisk: "low", wantRisk: task.RiskLow},
		{recRisk: "medium", wantRisk: task.RiskMedium},
		{recRisk: "high", wantRisk: task.RiskHigh},
		{recRisk: "unknown", wantRisk: ""},
		{recRisk: "", wantRisk: ""},
	}
	for _, tc := range cases {
		t.Run(tc.recRisk, func(t *testing.T) {
			e := newEnv(t)
			rec := store.Record{
				ID:     "KW-12",
				Source: "jira",
				State:  store.Planned,
				Risk:   tc.recRisk,
				Ticket: e.ticket,
			}
			if err := e.o.start(ctx, &rec, "test start"); err != nil {
				t.Fatalf("start(risk=%q): %v", tc.recRisk, err)
			}
			if rec.Task.Risk != tc.wantRisk {
				t.Fatalf("rec.Task.Risk = %q, want %q", rec.Task.Risk, tc.wantRisk)
			}
		})
	}
}

func TestPreWorkerStageTokensAndSpendCap(t *testing.T) {
	t.Parallel()
	t.Run("recordStageRun clamps to repo budget and charges post-activity tokens", func(t *testing.T) {
		now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
		rec := store.Record{ID: "KW-1", OwnerActivityAt: now.Add(-time.Minute)}
		b := task.Budget{MaxTokens: 1000}
		// Pre-activity run is logged in Runs but does not add to rec.Tokens.
		recordStageRun(&rec, store.StageHydrate, "hydrated", &StageRun{
			FinishedAt: now.Add(-2 * time.Minute),
			Usage:      task.Usage{Input: 500, Output: 100},
		}, b, now)
		if rec.Tokens != 0 || len(rec.Runs) != 1 {
			t.Fatalf("pre-activity run mutated rec.Tokens=%d runs=%d", rec.Tokens, len(rec.Runs))
		}
		// Post-activity run clamps Input to 2*1000=2000 and charges rec.Tokens.
		recordStageRun(&rec, store.StagePlan, "planned", &StageRun{
			FinishedAt: now,
			Usage:      task.Usage{Input: 5000, Output: 1000, CacheRead: 2000},
		}, b, now)
		if rec.Tokens != 2200 || rec.Runs[1].Usage.Input != 2000 || rec.Runs[1].Usage.Output != 0 {
			t.Fatalf("post-activity clamped run: tokens=%d run=%+v", rec.Tokens, rec.Runs[1])
		}
		// Owner activity between the two runs keeps only the StagePlan run.
		applyOwnerActivity(&rec, now.Add(-30*time.Second))
		if rec.Tokens != 2200 {
			t.Fatalf("applyOwnerActivity dropped post-activity StagePlan: tokens=%d", rec.Tokens)
		}
		// Owner activity after both runs clears rec.Tokens.
		applyOwnerActivity(&rec, now.Add(time.Second))
		if rec.Tokens != 0 {
			t.Fatalf("applyOwnerActivity after all runs kept tokens=%d", rec.Tokens)
		}
	})

	t.Run("holdRepoOverSpent halts sync triage, sync plan, and startRepro", func(t *testing.T) {
		e := newEnv(t)
		e.spend = repoconfig.Spend{MaxTokens: 500, MaxReviews: 2}
		now := e.o.Now()
		rec := store.Record{
			ID:     "KW-OVER",
			Source: "jira",
			State:  store.Found,
			Ticket: e.ticket,
			Tokens: 500,
		}
		if err := e.o.triageFoundSync(context.Background(), &rec, now); err != nil {
			t.Fatalf("triageFoundSync: %v", err)
		}
		if rec.State != store.Waiting || !strings.HasPrefix(rec.Reason, "The ticket's spend cap is reached:") {
			t.Fatalf("triageFoundSync did not halt: state=%s reason=%q", rec.State, rec.Reason)
		}

		recPlan := store.Record{
			ID:     "KW-OVER-PLAN",
			Source: "jira",
			State:  store.Triaged,
			Ticket: e.ticket,
			Tokens: 500,
		}
		e.o.Planner = &stubPlanner{}
		if err := e.o.stepTriagedSync(context.Background(), &recPlan, nil, now); err != nil {
			t.Fatalf("stepTriagedSync: %v", err)
		}
		if recPlan.State != store.Waiting {
			t.Fatalf("stepTriagedSync did not halt: state=%s reason=%q", recPlan.State, recPlan.Reason)
		}

		recRepro := store.Record{
			ID:     "KW-OVER-REPRO",
			Source: "jira",
			State:  store.Triaged,
			Kind:   "bugfix",
			Ticket: e.ticket,
			Repro:  &store.ReproState{Needed: true},
			Tokens: 500,
		}
		if err := e.o.startRepro(context.Background(), &recRepro, now); err != nil {
			t.Fatalf("startRepro: %v", err)
		}
		if recRepro.State != store.Waiting || recRepro.Repro.Attempts != 0 {
			t.Fatalf("startRepro did not halt before attempt increment: state=%s attempts=%d", recRepro.State, recRepro.Repro.Attempts)
		}
	})

	t.Run("recordDiscardedModelRuns persists telemetry on stale async discard", func(t *testing.T) {
		e := newEnv(t)
		now := e.o.Now()
		rec := store.Record{
			ID:     "KW-STALE",
			Source: "jira",
			State:  store.Found,
			Ticket: e.ticket,
		}
		if err := e.o.Table.Put(rec); err != nil {
			t.Fatal(err)
		}
		res := modelResult{
			id:             rec.ID,
			kind:           store.Triaged, // mismatch with rec.State (Found)
			hydrateRun:     &StageRun{FinishedAt: now, Usage: task.Usage{Input: 40, Output: 10}},
			hydrateOutcome: "hydrated",
			routeRun:       &StageRun{FinishedAt: now, Usage: task.Usage{Input: 20, Output: 5}},
			triageRun:      &StageRun{FinishedAt: now, Usage: task.Usage{Input: 100, Output: 25}},
			planRun:        &StageRun{FinishedAt: now, Usage: task.Usage{Input: 200, Output: 50}},
		}
		if err := e.o.collectOneModelResult(context.Background(), res, nil, map[string]postSkip{}); err != nil {
			t.Fatalf("collectOneModelResult: %v", err)
		}
		got, ok, err := e.o.Table.Get(rec.ID)
		if err != nil || !ok {
			t.Fatalf("Table.Get = %v, %v", ok, err)
		}
		if len(got.Runs) != 4 || got.Tokens != 450 {
			t.Fatalf("discarded stale telemetry lost: runs=%d tokens=%d (%+v)", len(got.Runs), got.Tokens, got.Runs)
		}
	})
}
