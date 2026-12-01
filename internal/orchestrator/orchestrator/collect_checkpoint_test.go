package orchestrator

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/publisher/flow"
)

func TestWorkerPerRoundCheckpointKeepOutputsAndCrashFallback(t *testing.T) {
	t.Parallel()
	t.Run("round 1 post-agent checkpoint and round 2 upsert without double counting", func(t *testing.T) {
		e := newEnv(t)
		var curProg flow.Progress
		var hasProg bool
		e.o.Progress = func(id string) (flow.Progress, bool, error) {
			if !hasProg || !strings.EqualFold(id, curProg.TaskID) {
				return flow.Progress{}, false, nil
			}
			return curProg, true, nil
		}
		for range 3 {
			e.tick(t)
		}
		rec := e.want(t, store.Queued)
		issued := rec.Task.Issued

		// Round 1 still inside agent (no completed rounds): do not checkpoint yet.
		hasProg = true
		curProg = flow.Progress{
			TaskID:      "KW-12",
			Issued:      issued,
			Mode:        "implementing",
			Model:       task.Model{ID: "gemini-3.8-pro", Label: "Pro"},
			Stage:       task.StageAgent,
			Round:       1,
			TotalTokens: 500,
			Usage:       task.Usage{Input: 400, Output: 100},
			UpdatedAt:   e.o.Now(),
		}
		e.tick(t)
		if got := e.want(t, store.Queued); len(got.Runs) != 0 || got.Tokens != 0 {
			t.Fatalf("during Round 1 agent expected no checkpoint, got runs=%+v tokens=%d", got.Runs, got.Tokens)
		}

		// Round 1 leaves agent -> enters checks: checkpoint immediately into Runs/Total/Tokens without advancing CountedAt.
		e.jump(10 * time.Second)
		curProg = flow.Progress{
			TaskID:       "KW-12",
			Issued:       issued,
			Mode:         "implementing",
			Model:        task.Model{ID: "gemini-3.8-pro", Label: "Pro"},
			Stage:        task.StageChecks,
			Round:        1,
			TotalTokens:  1200,
			Usage:        task.Usage{Input: 1000, Output: 200, CacheRead: 4000},
			AgentSeconds: 22,
			UpdatedAt:    e.o.Now(),
		}
		e.tick(t)
		r1 := e.want(t, store.Queued)
		if len(r1.Runs) != 1 || !r1.Runs[0].InProgress || r1.Runs[0].Outcome != "running (checks)" || r1.Runs[0].Mode != "implementing" {
			t.Fatalf("after Round 1 checks checkpoint: runs=%+v", r1.Runs)
		}
		if r1.Tokens != 1200 || r1.Total.Runs != 1 || r1.Total.Usage.Input != 1000 || !r1.CountedAt.IsZero() {
			t.Fatalf("after Round 1 checks checkpoint: tokens=%d total=%+v countedAt=%v", r1.Tokens, r1.Total, r1.CountedAt)
		}

		// Round 2 currently in agent with streaming intraUsage: must keep only completed Round 1 tokens.
		e.jump(10 * time.Second)
		curProg = flow.Progress{
			TaskID:      "KW-12",
			Issued:      issued,
			Mode:        "implementing",
			Model:       task.Model{ID: "gemini-3.8-pro", Label: "Pro"},
			Stage:       task.StageAgent,
			Round:       2,
			TotalTokens: 1700,
			Usage:       task.Usage{Input: 1400, Output: 300},
			Rounds:      []flow.RoundSummary{{N: 1, AgentSeconds: 22, Tokens: 1200, Usage: task.Usage{Input: 1000, Output: 200, CacheRead: 4000}}},
			UpdatedAt:   e.o.Now(),
		}
		e.tick(t)
		r2Agent := e.want(t, store.Queued)
		if r2Agent.Tokens != 1200 || r2Agent.Total.Usage.Input != 1000 || r2Agent.Runs[0].Rounds != 1 {
			t.Fatalf("Round 2 intra-agent leaked streaming tokens: tokens=%d total=%+v run=%+v", r2Agent.Tokens, r2Agent.Total, r2Agent.Runs[0])
		}

		// Round 2 enters review: delta-upsert same row in place.
		e.jump(15 * time.Second)
		curProg = flow.Progress{
			TaskID:        "KW-12",
			Issued:        issued,
			Mode:          "implementing",
			Model:         task.Model{ID: "gemini-3.8-pro", Label: "Pro"},
			Stage:         task.StageReview,
			Round:         2,
			TotalTokens:   2200,
			Usage:         task.Usage{Input: 1800, Output: 400, CacheRead: 8000},
			ReviewsUsed:   1,
			ReviewStats:   task.ReviewStats{CLIReviews: 1, Major: 1},
			AgentSeconds:  45,
			CheckSeconds:  12,
			ReviewSeconds: 18,
			UpdatedAt:     e.o.Now(),
		}
		e.tick(t)
		r2Rev := e.want(t, store.Queued)
		if len(r2Rev.Runs) != 1 || r2Rev.Total.Runs != 1 || r2Rev.Tokens != 2200 || r2Rev.Reviews != 1 || r2Rev.Runs[0].Outcome != "running (review)" {
			t.Fatalf("after Round 2 review checkpoint: tokens=%d reviews=%d total=%+v runs=%+v", r2Rev.Tokens, r2Rev.Reviews, r2Rev.Total, r2Rev.Runs)
		}

		// Worker completes and writes result.json: settles same row with zero double-counting.
		hasProg = false
		e.jump(10 * time.Second)
		finAt := e.o.Now()
		e.used["KW-12"] = task.Result{
			TaskID:      "KW-12",
			Issued:      issued,
			Mode:        "implementing",
			Outcome:     task.ReadyForPR,
			Model:       &task.Model{ID: "gemini-3.8-pro", Label: "Pro"},
			TotalTokens: 2200,
			ReviewsUsed: 1,
			ReviewStats: &task.ReviewStats{CLIReviews: 1, Major: 1, Accepted: 1},
			Rounds: []task.Round{
				{N: 1, AgentSeconds: 22, Tokens: 1200, Usage: task.Usage{Input: 1000, Output: 200, CacheRead: 4000}},
				{N: 2, AgentSeconds: 23, Tokens: 1000, Usage: task.Usage{Input: 800, Output: 200, CacheRead: 4000}, Review: &task.Review{Seconds: 20}},
			},
			FinishedAt: finAt,
		}
		e.work(t, task.ReadyForPR, "all clean")
		e.tick(t)
		pub := e.want(t, store.Published)
		if len(pub.Runs) != 1 || pub.Runs[0].InProgress || pub.Runs[0].Outcome != string(task.ReadyForPR) || pub.Runs[0].Mode != "implementing" {
			t.Fatalf("finalized runs = %+v", pub.Runs)
		}
		if pub.Total.Runs != 1 || pub.Total.Usage.Input != 1800 || pub.Total.Usage.Output != 400 || pub.Tokens != 2200 || pub.Reviews != 1 || !pub.CountedAt.Equal(finAt) {
			t.Fatalf("finalized totals double-counted or wrong: total=%+v tokens=%d reviews=%d countedAt=%v", pub.Total, pub.Tokens, pub.Reviews, pub.CountedAt)
		}
	})

	t.Run("KeepOutputs retains telemetry from LatestAttemptResult and DoneTelemetry", func(t *testing.T) {
		e := newEnv(t)
		e.o.HasPatch = func(task.Task) error { return nil }
		for range 3 {
			e.tick(t)
		}
		// Pass 1 fails and saves checkpoint.
		e.jump(time.Minute)
		p1Fin := e.o.Now()
		e.used["KW-12"] = task.Result{
			TaskID:      "KW-12",
			Issued:      e.want(t, store.Queued).Task.Issued,
			Mode:        "implementing",
			Outcome:     task.NeedsHuman,
			Patch:       "change.patch",
			TotalTokens: 1000,
			Rounds:      []task.Round{{N: 1, Tokens: 1000, Usage: task.Usage{Input: 800, Output: 200}}},
			FinishedAt:  p1Fin,
		}
		e.work(t, task.NeedsHuman, "needs input")
		e.tick(t)
		e.want(t, store.Waiting)

		// Pass 2: Continue fails with KeepOutputs=true and archived attempt result.
		if err := e.o.Continue("KW-12"); err != nil {
			t.Fatal(err)
		}
		e.tick(t)
		q2 := e.want(t, store.Queued)
		e.jump(time.Minute)
		p2Fin := e.o.Now()
		e.o.LatestAttemptResult = func(id string, issued time.Time) (task.Result, bool, error) {
			if id != "KW-12" || !issued.Equal(q2.Task.Issued) {
				return task.Result{}, false, nil
			}
			return task.Result{
				TaskID:      "KW-12",
				Issued:      q2.Task.Issued,
				Mode:        "continue",
				Outcome:     task.NeedsHuman,
				Model:       &task.Model{ID: "gemini-3.8-pro"},
				TotalTokens: 900,
				ReviewsUsed: 1,
				Rounds:      []task.Round{{N: 1, AgentSeconds: 15, Tokens: 900, Usage: task.Usage{Input: 700, Output: 200}}},
				FinishedAt:  p2Fin,
			}, true, nil
		}
		_, claim2, ok, err := e.q.Claim()
		if err != nil || !ok {
			t.Fatalf("Claim pass 2 = %v, %v", ok, err)
		}
		if err := e.q.Finish(claim2, queue.Done{TaskID: "KW-12", Outcome: task.NeedsHuman, Reason: "still blocked", Finished: p2Fin, KeepOutputs: true}); err != nil {
			t.Fatal(err)
		}
		e.tick(t)
		w2 := e.want(t, store.Waiting)
		if len(w2.Runs) != 2 || w2.Runs[1].Mode != "continue" || w2.Runs[1].Tokens() != 900 || w2.Runs[1].ReviewStats.CLIReviews != 1 || w2.Tokens != 900 || w2.Reviews != 1 {
			t.Fatalf("KeepOutputs LatestAttemptResult not counted: runs=%+v tokens=%d reviews=%d", w2.Runs, w2.Tokens, w2.Reviews)
		}

		// Pass 3: Continue fails before archiving, carrying bounded Done.Telemetry.
		e.o.LatestAttemptResult = func(string, time.Time) (task.Result, bool, error) { return task.Result{}, false, nil }
		if err := e.o.Continue("KW-12"); err != nil {
			t.Fatal(err)
		}
		e.tick(t)
		q3 := e.want(t, store.Queued)
		e.jump(time.Minute)
		p3Fin := e.o.Now()
		_, claim3, ok, err := e.q.Claim()
		if err != nil || !ok {
			t.Fatalf("Claim pass 3 = %v, %v", ok, err)
		}
		done3 := queue.Done{
			TaskID:      "KW-12",
			Outcome:     task.NeedsHuman,
			Reason:      "archive write failed",
			Finished:    p3Fin,
			KeepOutputs: true,
			Telemetry: &queue.DoneTelemetry{
				Issued:       q3.Task.Issued,
				Mode:         "continue",
				Model:        task.Model{ID: "gemini-3.8-flash"},
				Rounds:       1,
				Tokens:       450,
				Usage:        task.Usage{Input: 350, Output: 100},
				Reviews:      1,
				AgentSeconds: 9,
				FinishedAt:   p3Fin,
			},
		}
		if err := e.q.Finish(claim3, done3); err != nil {
			t.Fatal(err)
		}
		e.tick(t)
		w3 := e.want(t, store.Waiting)
		if len(w3.Runs) != 3 || w3.Runs[2].Model.ID != "gemini-3.8-flash" || w3.Runs[2].Tokens() != 450 || w3.Tokens != 450 || w3.Reviews != 1 {
			t.Fatalf("KeepOutputs Done.Telemetry not counted: runs=%+v tokens=%d reviews=%d", w3.Runs, w3.Tokens, w3.Reviews)
		}
	})

	t.Run("crashed worker progress fallback on lost claim", func(t *testing.T) {
		e := newEnv(t)
		e.o.MaxAttempts = 1
		var curProg flow.Progress
		e.o.Progress = func(id string) (flow.Progress, bool, error) {
			if id != curProg.TaskID {
				return flow.Progress{}, false, nil
			}
			return curProg, true, nil
		}
		for range 3 {
			e.tick(t)
		}
		rec := e.want(t, store.Queued)
		e.jump(time.Minute)
		curProg = flow.Progress{
			TaskID:       "KW-12",
			Issued:       rec.Task.Issued,
			Mode:         "implementing",
			Model:        task.Model{ID: "gemini-3.8-pro"},
			Stage:        task.StageChecks,
			Round:        1,
			TotalTokens:  1800,
			Usage:        task.Usage{Input: 1500, Output: 300},
			AgentSeconds: 31,
			UpdatedAt:    e.o.Now(),
		}
		// Remove item from queue without writing Done (simulating SIGKILL / lost claim).
		_, claim, ok, err := e.q.Claim()
		if err != nil || !ok {
			t.Fatalf("Claim = %v, %v", ok, err)
		}
		if err := os.Remove(filepath.Join(e.q.Root, "claimed", claim)); err != nil {
			t.Fatal(err)
		}
		e.jump(time.Second)
		e.tick(t)
		lost := e.want(t, store.Waiting)
		if len(lost.Runs) != 1 || lost.Runs[0].InProgress || lost.Runs[0].Outcome != string(task.Failed) || lost.Runs[0].Tokens() != 1800 || lost.Total.Usage.Input != 1500 {
			t.Fatalf("crashed worker lost-claim fallback = runs:%+v total:%+v", lost.Runs, lost.Total)
		}
	})

	t.Run("security clamps and scrubs untrusted progress and telemetry", func(t *testing.T) {
		e := newEnv(t)
		for range 3 {
			e.tick(t)
		}
		rec := e.want(t, store.Queued)
		tok := "ghp_" + strings.Repeat("a1B2", 9)

		// Future UpdatedAt past clockSkew is rejected.
		e.o.Progress = func(string) (flow.Progress, bool, error) {
			return flow.Progress{
				TaskID:      "KW-12",
				Issued:      rec.Task.Issued,
				Stage:       task.StageChecks,
				Round:       1,
				TotalTokens: 1000,
				Usage:       task.Usage{Input: 800, Output: 200},
				UpdatedAt:   e.o.Now().Add(2 * time.Hour),
			}, true, nil
		}
		e.tick(t)
		if got := e.want(t, store.Queued); len(got.Runs) != 0 {
			t.Fatalf("future progress past clockSkew was accepted: %+v", got.Runs)
		}

		// Inflated usage/reviews/seconds are clamped to budget and secrets in model labels are scrubbed.
		e.o.Progress = func(string) (flow.Progress, bool, error) {
			return flow.Progress{
				TaskID:       "KW-12",
				Issued:       rec.Task.Issued,
				Stage:        task.StageReview,
				Round:        999,
				Model:        task.Model{ID: "gemini-3.8-pro", Label: "model " + tok},
				TotalTokens:  999_999_999,
				Usage:        task.Usage{Input: 999_999_999, Output: -50, CacheRead: 999_999_999_999},
				ReviewsUsed:  999,
				AgentSeconds: 999_999,
				UpdatedAt:    e.o.Now(),
			}, true, nil
		}
		e.tick(t)
		got := e.want(t, store.Queued)
		if len(got.Runs) != 1 {
			t.Fatalf("clamped progress expected 1 run, got %+v", got.Runs)
		}
		run := got.Runs[0]
		b := rec.Task.Budget
		if run.Tokens() != 2*b.Tokens() || run.Usage.Input != 2*b.Tokens() || run.Usage.Output != 0 || run.Usage.CacheRead != 100*2*b.Tokens() || run.ReviewStats.CLIReviews != b.Reviews() || run.Rounds != b.MaxRounds() || run.AgentSeconds != maxRunSeconds {
			t.Fatalf("clamped progress bounds failed: %+v", run)
		}
		if strings.Contains(run.Model.Label, tok) {
			t.Fatalf("credential leaked into stored Model.Label: %q", run.Model.Label)
		}
	})

	t.Run("progress telemetry edge branches and in-progress fallbacks", func(t *testing.T) {
		e := newEnv(t)
		now := e.o.Now()
		issued := now.Add(-5 * time.Minute)
		rec := store.Record{
			ID:    "KW-EDGE",
			State: store.Queued,
			Task:  task.Task{ID: "KW-EDGE", Kind: task.KindNew, Issued: issued, Budget: task.Budget{Model: "gemini-3.8-pro", MaxTokens: 100_000, MaxReviews: 3}},
		}

		// runFromTelemetry edge rejections and fallbacks.
		if _, ok := e.o.runFromTelemetry(&rec, queue.Done{TaskID: "KW-EDGE"}, now); ok {
			t.Fatal("nil telemetry accepted")
		}
		if _, ok := e.o.runFromTelemetry(&rec, queue.Done{TaskID: "KW-EDGE", Telemetry: &queue.DoneTelemetry{Issued: issued.Add(-time.Minute), Tokens: 10}}, now); ok {
			t.Fatal("mismatched issued telemetry accepted")
		}
		if _, ok := e.o.runFromTelemetry(&rec, queue.Done{TaskID: "KW-EDGE", Telemetry: &queue.DoneTelemetry{FinishedAt: issued.Add(-time.Second), Tokens: 10}}, now); ok {
			t.Fatal("pre-issued telemetry accepted")
		}
		if _, ok := e.o.runFromTelemetry(&rec, queue.Done{TaskID: "KW-EDGE", Telemetry: &queue.DoneTelemetry{FinishedAt: now.Add(2 * time.Hour), Tokens: 10}}, now); ok {
			t.Fatal("future telemetry accepted")
		}
		if _, ok := e.o.runFromTelemetry(&rec, queue.Done{TaskID: "KW-EDGE", Telemetry: &queue.DoneTelemetry{}}, now); ok {
			t.Fatal("empty telemetry accepted")
		}
		telRun, ok := e.o.runFromTelemetry(&rec, queue.Done{
			TaskID:    "KW-EDGE",
			Outcome:   task.Failed,
			Telemetry: &queue.DoneTelemetry{Usage: task.Usage{Input: 300, Output: 100}},
		}, now)
		if !ok || telRun.Tokens() != 400 || telRun.Model.ID != "gemini-3.8-pro" || telRun.Mode != "implementing" || !telRun.Issued.Equal(issued) || !telRun.FinishedAt.Equal(now) {
			t.Fatalf("runFromTelemetry fallbacks = %+v, %v", telRun, ok)
		}

		// runFromProgress edge rejections and round-sum / empty-stage fallbacks.
		emptyTaskRec := store.Record{ID: "KW-EMPTY"}
		if _, ok := e.o.runFromProgress(&emptyTaskRec, flow.Progress{}, now, true, ""); ok {
			t.Fatal("empty task ID accepted")
		}
		for _, badProg := range []flow.Progress{
			{TaskID: "OTHER", Stage: task.StageChecks, UpdatedAt: now},
			{TaskID: "KW-EDGE", Issued: issued.Add(-time.Minute), Stage: task.StageChecks, UpdatedAt: now},
			{TaskID: "KW-EDGE", StartedAt: issued.Add(-time.Minute), Stage: task.StageChecks, UpdatedAt: now},
			{TaskID: "KW-EDGE", Issued: issued, Stage: task.StageCloning, UpdatedAt: now},
		} {
			if _, ok := e.o.runFromProgress(&rec, badProg, now, true, ""); ok {
				t.Fatalf("bad progress accepted: %+v", badProg)
			}
		}
		// postAgent with zero top-level Usage falls back to sumProgressRounds (including Checks and Review seconds).
		sumRun, ok := e.o.runFromProgress(&rec, flow.Progress{
			TaskID: "KW-EDGE",
			Stage:  task.StageChecks,
			Round:  1,
			Rounds: []flow.RoundSummary{{
				N: 1, AgentSeconds: 12, Tokens: 0, Usage: task.Usage{Input: 500, Output: 100},
				Checks: []flow.LeftCheck{{Name: "test", Seconds: 4}}, Review: &flow.LeftReview{Seconds: 6},
			}},
		}, now, true, "")
		if !ok || sumRun.Tokens() != 600 || sumRun.AgentSeconds != 12 || sumRun.CheckSeconds != 4 || sumRun.ReviewSeconds != 6 || sumRun.Model.ID != "gemini-3.8-pro" {
			t.Fatalf("postAgent round-sum fallback = %+v, %v", sumRun, ok)
		}
		// postAgent with nonzero run-wide Usage still fills missing durations from Rounds without clobbering Usage or existing durations.
		durFallRun, ok := e.o.runFromProgress(&rec, flow.Progress{
			TaskID:       "KW-EDGE",
			Stage:        task.StageReview,
			Round:        1,
			TotalTokens:  1200,
			Usage:        task.Usage{Input: 1000, Output: 200},
			CheckSeconds: 7,
			Rounds: []flow.RoundSummary{{
				N: 1, AgentSeconds: 25, Tokens: 900, Usage: task.Usage{Input: 750, Output: 150},
				Checks: []flow.LeftCheck{{Name: "test", Seconds: 3}}, Review: &flow.LeftReview{Seconds: 11},
			}},
		}, now, true, "")
		if !ok || durFallRun.Usage.Input != 1000 || durFallRun.Usage.Output != 200 || durFallRun.AgentSeconds != 25 || durFallRun.CheckSeconds != 7 || durFallRun.ReviewSeconds != 11 {
			t.Fatalf("postAgent independent duration fallback = %+v, %v", durFallRun, ok)
		}
		// Finalized fallback on StageAgent with no Rounds but recorded Usage, plus empty-activity rejection.
		if _, ok := e.o.runFromProgress(&rec, flow.Progress{TaskID: "KW-EDGE", Stage: task.StageAgent}, now, false, ""); ok {
			t.Fatal("zero-activity finalized progress accepted")
		}
		crashRun, ok := e.o.runFromProgress(&rec, flow.Progress{TaskID: "KW-EDGE", Stage: task.StageAgent, Usage: task.Usage{Input: 200, Output: 50}}, now, false, "")
		if !ok || crashRun.Rounds != 1 || crashRun.Tokens() != 250 || crashRun.Outcome != string(task.Failed) {
			t.Fatalf("crash StageAgent fallback = %+v, %v", crashRun, ok)
		}

		// count Path D (Progress fallback on Done) and Path E (existing InProgress run without Progress/Results).
		recD := rec
		e.o.Results = nil
		e.o.Progress = func(string) (flow.Progress, bool, error) {
			return flow.Progress{TaskID: "KW-EDGE", Issued: issued, Stage: task.StageChecks, Round: 1, TotalTokens: 700, Usage: task.Usage{Input: 600, Output: 100}, UpdatedAt: now}, true, nil
		}
		e.o.count(&recD, queue.Done{TaskID: "KW-EDGE", Outcome: task.Failed, Finished: now})
		if len(recD.Runs) != 1 || recD.Runs[0].InProgress || recD.Runs[0].Tokens() != 700 {
			t.Fatalf("count Path D = %+v", recD.Runs)
		}
		// Stale InProgress applyRun after finalization and runs missing Issued must be ignored.
		e.o.applyRun(&recD, store.Run{TaskID: "KW-EDGE", Issued: issued, InProgress: true, Usage: task.Usage{Input: 9999}, FinishedAt: now}, false)
		e.o.applyRun(&recD, store.Run{TaskID: "KW-EDGE", Usage: task.Usage{Input: 500}, FinishedAt: now}, true)
		if len(recD.Runs) != 1 || recD.Runs[0].InProgress || recD.Runs[0].Tokens() != 700 {
			t.Fatalf("applyRun regressed finalized run or accepted zero Issued: %+v", recD.Runs)
		}

		recE := rec
		recE.UpsertRun(store.Run{TaskID: "KW-EDGE", Issued: issued, FinishedAt: now.Add(-time.Minute), InProgress: true, Outcome: "running (checks)", Usage: task.Usage{Input: 500}})
		e.o.Progress = nil
		e.o.count(&recE, queue.Done{TaskID: "KW-EDGE", Outcome: task.Cancelled, Finished: time.Time{}})
		if len(recE.Runs) != 1 || recE.Runs[0].InProgress || recE.Runs[0].Outcome != string(task.Cancelled) {
			t.Fatalf("count Path E = %+v", recE.Runs)
		}

		// finalizeLostProgress reads a completed matching result.json before falling back to Progress.
		recLostRes := rec
		recLostRes.UpsertRun(store.Run{TaskID: "KW-EDGE", Issued: issued, FinishedAt: now.Add(-time.Minute), InProgress: true, Outcome: "running (checks)", Usage: task.Usage{Input: 650, Output: 150}})
		recLostRes.Tokens = 800
		e.o.Progress = func(string) (flow.Progress, bool, error) { return flow.Progress{}, false, nil }
		e.o.Results = func(string) (task.Result, error) {
			return task.Result{
				TaskID:      "KW-EDGE",
				Issued:      issued,
				Outcome:     task.ReadyForPR,
				TotalTokens: 1500,
				ReviewsUsed: 1,
				Rounds:      []task.Round{{N: 1, AgentSeconds: 20, Tokens: 1500, Usage: task.Usage{Input: 1200, Output: 300}}},
				FinishedAt:  now,
			}, nil
		}
		e.o.finalizeLostProgress(&recLostRes)
		if len(recLostRes.Runs) != 1 || recLostRes.Runs[0].InProgress || recLostRes.Runs[0].Outcome != string(task.ReadyForPR) || recLostRes.Runs[0].Tokens() != 1500 || recLostRes.Tokens != 1500 || recLostRes.Reviews != 1 {
			t.Fatalf("finalizeLostProgress completed result.json = runs:%+v tokens:%d reviews:%d", recLostRes.Runs, recLostRes.Tokens, recLostRes.Reviews)
		}
		// Stale result.json from an earlier attempt is skipped and falls back to Progress.
		recLostFallback := rec
		e.o.Results = func(string) (task.Result, error) {
			return task.Result{TaskID: "KW-EDGE", Issued: issued.Add(-time.Hour), Outcome: task.Failed, TotalTokens: 9999, FinishedAt: issued.Add(-30 * time.Minute)}, nil
		}
		e.o.Progress = func(string) (flow.Progress, bool, error) {
			return flow.Progress{TaskID: "KW-EDGE", Issued: issued, Stage: task.StageChecks, Round: 1, TotalTokens: 650, Usage: task.Usage{Input: 500, Output: 150}, UpdatedAt: now}, true, nil
		}
		e.o.finalizeLostProgress(&recLostFallback)
		if len(recLostFallback.Runs) != 1 || recLostFallback.Runs[0].InProgress || recLostFallback.Runs[0].Tokens() != 650 || recLostFallback.Tokens != 650 {
			t.Fatalf("finalizeLostProgress stale result fallback = runs:%+v tokens:%d", recLostFallback.Runs, recLostFallback.Tokens)
		}

		// finalizeLostProgress existing-InProgress fallback when Results and Progress are unavailable.
		e.o.Results = nil
		e.o.Progress = nil
		recLost := rec
		recLost.UpsertRun(store.Run{TaskID: "KW-EDGE", Issued: issued, FinishedAt: now.Add(-time.Minute), InProgress: true, Outcome: "running (review)", Usage: task.Usage{Input: 800}})
		e.o.finalizeLostProgress(&recLost)
		if len(recLost.Runs) != 1 || recLost.Runs[0].InProgress || recLost.Runs[0].Outcome != string(task.Failed) {
			t.Fatalf("finalizeLostProgress existing InProgress = %+v", recLost.Runs)
		}

		// applyOwnerActivity keeps InProgress run usage newer than owner activity.
		recAct := rec
		recAct.UpsertRun(store.Run{TaskID: "KW-EDGE", Issued: issued, FinishedAt: now, InProgress: true, Usage: task.Usage{Input: 600}, ReviewStats: task.ReviewStats{CLIReviews: 1}})
		recAct.Tokens, recAct.Reviews = 600, 1
		applyOwnerActivity(&recAct, now.Add(-30*time.Second))
		if recAct.Tokens != 600 || recAct.Reviews != 1 {
			t.Fatalf("applyOwnerActivity dropped newer InProgress run: tokens=%d reviews=%d", recAct.Tokens, recAct.Reviews)
		}

		// F1: verified Issued deduplicates replays while counting distinct attempts with earlier valid FinishedAt than CountedAt.
		t1 := now.Add(-10 * time.Minute)
		t2 := now.Add(-5 * time.Minute)
		skewFin1 := now.Add(10 * time.Minute)
		fin2 := now.Add(-1 * time.Minute)
		recID := store.Record{
			ID:    "KW-ID",
			State: store.Queued,
			Task:  task.Task{ID: "KW-ID", Kind: task.KindNew, Issued: t1, Budget: task.Budget{MaxTokens: 100_000, MaxReviews: 3}},
		}
		e.o.Results = func(string) (task.Result, error) {
			return task.Result{
				TaskID: "KW-ID", Issued: t1, Outcome: task.Failed, TotalTokens: 1000, ReviewsUsed: 1, FinishedAt: skewFin1,
				Rounds: []task.Round{{N: 1, Tokens: 1000, Usage: task.Usage{Input: 800, Output: 200}}},
			}, nil
		}
		e.o.count(&recID, queue.Done{TaskID: "KW-ID", Outcome: task.Failed, Finished: skewFin1})
		if len(recID.Runs) != 1 || recID.Tokens != 1000 || !recID.CountedAt.Equal(skewFin1) {
			t.Fatalf("attempt 1 skewed completion = runs:%+v tokens:%d countedAt:%v", recID.Runs, recID.Tokens, recID.CountedAt)
		}
		// Replay of attempt 1 must be deduplicated.
		e.o.count(&recID, queue.Done{TaskID: "KW-ID", Outcome: task.Failed, Finished: skewFin1})
		if len(recID.Runs) != 1 || recID.Tokens != 1000 || recID.Total.Runs != 1 {
			t.Fatalf("replay of attempt 1 double-counted: runs:%+v tokens:%d total:%+v", recID.Runs, recID.Tokens, recID.Total)
		}
		// Distinct attempt 2 with valid FinishedAt earlier than attempt 1's skewed CountedAt must still be counted.
		recID.Task.Issued = t2
		e.o.Results = func(string) (task.Result, error) {
			return task.Result{
				TaskID: "KW-ID", Issued: t2, Outcome: task.ReadyForPR, TotalTokens: 600, ReviewsUsed: 1, FinishedAt: fin2,
				Rounds: []task.Round{{N: 1, Tokens: 600, Usage: task.Usage{Input: 500, Output: 100}}},
			}, nil
		}
		e.o.count(&recID, queue.Done{TaskID: "KW-ID", Outcome: task.ReadyForPR, Finished: fin2})
		if len(recID.Runs) != 2 || recID.Tokens != 1600 || recID.Total.Runs != 2 {
			t.Fatalf("distinct attempt 2 rejected by earlier CountedAt: runs:%+v tokens:%d total:%+v", recID.Runs, recID.Tokens, recID.Total)
		}

		// F5: legacy result without Issued and FinishedAt/StartedAt before retry Task.Issued is rejected.
		recLeg := store.Record{
			ID:       "KW-LEG",
			State:    store.Queued,
			Attempts: 2,
			Task:     task.Task{ID: "KW-LEG", Kind: task.KindNew, Issued: t2, Budget: task.Budget{MaxTokens: 100_000, MaxReviews: 3}},
		}
		e.o.Results = func(string) (task.Result, error) {
			return task.Result{TaskID: "KW-LEG", Outcome: task.Failed, TotalTokens: 500, FinishedAt: t1.Add(time.Minute)}, nil
		}
		e.o.count(&recLeg, queue.Done{TaskID: "KW-LEG", Outcome: task.Failed, Finished: now})
		if len(recLeg.Runs) != 0 || recLeg.Tokens != 0 {
			t.Fatalf("stale legacy result before retry Issued was counted: runs=%+v tokens=%d", recLeg.Runs, recLeg.Tokens)
		}
		e.o.Results = func(string) (task.Result, error) {
			return task.Result{TaskID: "KW-LEG", Outcome: task.Failed, TotalTokens: 500, StartedAt: t1, FinishedAt: now}, nil
		}
		e.o.count(&recLeg, queue.Done{TaskID: "KW-LEG", Outcome: task.Failed, Finished: now})
		if len(recLeg.Runs) != 0 {
			t.Fatalf("legacy result with StartedAt before retry Issued was counted: runs=%+v", recLeg.Runs)
		}
		// Manual Retry() resets Attempts to 1, but a prior Run for the same TaskID still rejects a stale legacy result.
		recLegRetry := store.Record{
			ID:       "KW-LEG",
			State:    store.Queued,
			Attempts: 1,
			Task:     task.Task{ID: "KW-LEG", Kind: task.KindNew, Issued: t2, Budget: task.Budget{MaxTokens: 100_000, MaxReviews: 3}},
			Runs:     []store.Run{{TaskID: "KW-LEG", Issued: t1, FinishedAt: t1.Add(time.Minute), Usage: task.Usage{Input: 200}}},
		}
		e.o.Results = func(string) (task.Result, error) {
			return task.Result{TaskID: "KW-LEG", Outcome: task.Failed, TotalTokens: 500, FinishedAt: t1.Add(2 * time.Minute)}, nil
		}
		e.o.count(&recLegRetry, queue.Done{TaskID: "KW-LEG", Outcome: task.Failed, Finished: now})
		if len(recLegRetry.Runs) != 1 || recLegRetry.Tokens != 0 {
			t.Fatalf("stale legacy result after manual retry was counted: runs=%+v tokens=%d", recLegRetry.Runs, recLegRetry.Tokens)
		}

		// F3: Progress fallback in count uses validated Done.Finished over earlier Progress.UpdatedAt.
		recProgFin := store.Record{
			ID:    "KW-PFIN",
			State: store.Queued,
			Task:  task.Task{ID: "KW-PFIN", Kind: task.KindNew, Issued: t2, Budget: task.Budget{MaxTokens: 100_000, MaxReviews: 3}},
		}
		e.o.Results = nil
		progAt := t2.Add(time.Minute)
		doneAt := t2.Add(3 * time.Minute)
		e.o.Progress = func(string) (flow.Progress, bool, error) {
			return flow.Progress{TaskID: "KW-PFIN", Issued: t2, Stage: task.StageChecks, Round: 1, TotalTokens: 900, Usage: task.Usage{Input: 700, Output: 200}, UpdatedAt: progAt}, true, nil
		}
		e.o.count(&recProgFin, queue.Done{TaskID: "KW-PFIN", Outcome: task.Failed, Finished: doneAt})
		if len(recProgFin.Runs) != 1 || !recProgFin.Runs[0].FinishedAt.Equal(doneAt) || !recProgFin.CountedAt.Equal(doneAt) {
			t.Fatalf("Progress fallback did not use Done.Finished: run=%+v countedAt=%v want=%v", recProgFin.Runs, recProgFin.CountedAt, doneAt)
		}
	})
}

func TestApplyRunTokenDeltaUsesMergedRun(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	issued := e.o.Now()
	var rec store.Record

	// Checkpoint 1: Input=1000, Output=200 -> 1200 tokens.
	e.o.applyRun(&rec, store.Run{
		TaskID:     "KW-M",
		Issued:     issued,
		FinishedAt: issued.Add(time.Minute),
		InProgress: true,
		Outcome:    "running (checks)",
		Usage:      task.Usage{Input: 1000, Output: 200},
	}, false)
	if rec.Tokens != 1200 || len(rec.Runs) != 1 || rec.Runs[0].Tokens() != 1200 {
		t.Fatalf("after checkpoint 1: tokens=%d runs=%+v", rec.Tokens, rec.Runs)
	}

	// Checkpoint 2: Input dips (900) while Output rises (500).
	// UpsertRun merges component-wise to Input=1000, Output=500 (1500 tokens);
	// rec.Tokens must advance by +300 to stay in lockstep with the merged run.
	e.o.applyRun(&rec, store.Run{
		TaskID:      "KW-M",
		Issued:      issued,
		FinishedAt:  issued.Add(2 * time.Minute),
		InProgress:  true,
		Outcome:     "running (review)",
		Usage:       task.Usage{Input: 900, Output: 500},
		ReviewStats: task.ReviewStats{CLIReviews: 1},
	}, false)
	if rec.Tokens != 1500 || rec.Reviews != 1 || rec.Runs[0].Tokens() != 1500 || rec.Total.Usage.Input+rec.Total.Usage.Output != 1500 {
		t.Fatalf("after component-wise merge checkpoint: tokens=%d reviews=%d run=%+v total=%+v", rec.Tokens, rec.Reviews, rec.Runs[0], rec.Total)
	}

	// Finalization with lower values preserves non-negative zero delta.
	e.o.applyRun(&rec, store.Run{
		TaskID:     "KW-M",
		Issued:     issued,
		FinishedAt: issued.Add(3 * time.Minute),
		InProgress: false,
		Outcome:    string(task.ReadyForPR),
		Usage:      task.Usage{Input: 800, Output: 100},
	}, true)
	if rec.Tokens != 1500 || rec.Reviews != 1 || rec.Runs[0].Tokens() != 1500 {
		t.Fatalf("after regressive finalization: tokens=%d reviews=%d run=%+v", rec.Tokens, rec.Reviews, rec.Runs[0])
	}
}
