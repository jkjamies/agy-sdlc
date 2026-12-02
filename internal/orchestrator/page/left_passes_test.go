package page

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

func TestLeftRendersMultiPassOverviewActiveBannerAndCollapsiblePastPasses(t *testing.T) {
	t.Parallel()
	f := newFixture()
	resetAt := now.Add(-3 * time.Hour)
	rec := record("KW-40", store.Queued, "Multi-pass ticket", "running")
	rec.Task = task.Task{ID: "KW-40", Kind: task.KindNew, Resume: true}
	rec.History = []store.Event{
		{At: now.Add(-5 * time.Hour), To: store.Found, Why: "found"},
		{At: resetAt, From: store.Waiting, To: store.Found, Why: "reset by the owner"},
		{At: now.Add(-2 * time.Hour), From: store.Found, To: store.Triaged, Why: "triaged"},
		{At: now.Add(-90 * time.Minute), From: store.Triaged, To: store.Queued, Why: "queued"},
	}
	rec.Runs = []store.Run{
		// Pre-reset run must be excluded.
		{TaskID: "KW-40", Stage: "run", Mode: "implementing", FinishedAt: now.Add(-4 * time.Hour), Outcome: string(task.Failed), Rounds: 1},
		// Post-reset runs.
		{Stage: "triage", FinishedAt: now.Add(-2 * time.Hour), Outcome: "workable", Rounds: 1, AgentSeconds: 5, Usage: task.Usage{Input: 100, Output: 20}},
		{Stage: "plan", FinishedAt: now.Add(-110 * time.Minute), Outcome: "planned", Rounds: 1, AgentSeconds: 10, Usage: task.Usage{Input: 200, Output: 40}},
		{TaskID: "KW-40", Stage: "run", Mode: "implementing", FinishedAt: now.Add(-60 * time.Minute), Outcome: string(task.Failed), Rounds: 2, AgentSeconds: 90},
		{TaskID: "KW-40", Stage: "run", Mode: "continue", FinishedAt: now.Add(-30 * time.Minute), Outcome: string(task.Failed), Rounds: 1, AgentSeconds: 60},
	}
	f.recs = []store.Record{rec}
	f.snap = queue.Snapshot{Claimed: []queue.Entry{{TaskID: "kw-40", Since: now.Add(-5 * time.Minute)}}}
	stepIdx := 7
	f.page.Progress = func(string) (RunProgress, bool, error) {
		return RunProgress{
			TaskID:         "KW-40",
			Resume:         true,
			Mode:           "continue",
			SourceDir:      "out.stage",
			Stage:          string(task.StageAgent),
			Round:          2,
			MaxRounds:      5,
			StartedAt:      now.Add(-4 * time.Minute),
			UpdatedAt:      now.Add(-10 * time.Second),
			MaxDuration:    30 * time.Minute,
			StepIndex:      &stepIdx,
			StepTool:       "edit_file",
			StepBreadcrumb: "step 7 edit_file internal/orchestrator/page/left.go",
			RoundTokens:    1800,
			RoundUsage:     task.Usage{Input: 1500, Output: 300, CacheRead: 4500},
			TotalTokens:    3500,
			Usage:          task.Usage{Input: 3000, Output: 500, CacheRead: 9000},
			Rounds:         []RoundSummary{{N: 1, AgentSeconds: 30, Tokens: 1700, Verdict: "check test failed"}},
		}, true, nil
	}
	f.page.Left = func(string) (RunLeft, error) {
		return RunLeft{TaskID: "KW-40", Mode: "continue", Outcome: string(task.Failed), Reason: "stalled"}, nil
	}
	f.page.TaskPasses = func(string) ([]PassLeft, error) {
		return []PassLeft{
			{Seq: 1, Left: RunLeft{TaskID: "KW-40", Mode: "implementing", FinishedAt: now.Add(-4 * time.Hour), Outcome: string(task.Failed), Reason: "pre-reset failure"}},
			{Seq: 2, Left: RunLeft{
				TaskID: "KW-40", Mode: "implementing", StartedAt: now.Add(-65 * time.Minute), FinishedAt: now.Add(-60 * time.Minute),
				Outcome: string(task.Failed), Reason: "test check failed",
				Rounds: []RoundSummary{{N: 1, AgentSeconds: 45, Usage: task.Usage{Input: 1000, Output: 200}, Checks: []LeftCheck{{Name: "test", OK: false, Took: 3 * time.Second}}, Failed: "test", Tail: "--- FAIL: TestOldPass", Verdict: "check test failed"}},
			}},
			{Seq: 3, Left: RunLeft{
				TaskID: "KW-40", Mode: "continue", StartedAt: now.Add(-35 * time.Minute), FinishedAt: now.Add(-30 * time.Minute),
				Outcome: string(task.Failed), Reason: "agent run untrusted: agy stalled", Steps: "[+1200s] stalled",
				Rounds: []RoundSummary{{N: 1, AgentSeconds: 60, Usage: task.Usage{Input: 750, Output: 150}, Verdict: "agent run untrusted: agy stalled"}},
			}},
		}, nil
	}

	key := "/" + testKey + "/"
	body := f.get(t, key+"record/KW-40/left").Body.String()
	for _, want := range []string{
		`id="active-pass"`,
		"Pass 3 · Round 2",
		"continue",
		"step 7 edit_file internal/orchestrator/page/left.go",
		"4m / 30m",
		"In 1,500 · Out 300 · Cache 4,500",
		"Multi-pass overview",
		"In 5,050 · Out 910 · Cache 9,000 (64.1%)",
		"Past passes (2)",
		`data-disclosure="pass-kw-40-2"`,
		`data-disclosure="pass-kw-40-3"`,
		"--- FAIL: TestOldPass",
		"[&#43;1200s] stalled",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("multi-pass /left missing %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "pre-reset failure") {
		t.Errorf("multi-pass /left leaked pre-reset archived pass:\n%s", body)
	}
	activeIdx := strings.Index(body, `id="active-pass"`)
	pastIdx := strings.Index(body, `data-disclosure="pass-kw-40-2"`)
	if activeIdx < 0 || pastIdx < 0 || activeIdx > pastIdx {
		t.Fatalf("active banner (idx=%d) must appear above past passes (idx=%d)", activeIdx, pastIdx)
	}
}

func TestMultiPassAndActiveBannerBranches(t *testing.T) {
	// Exercise activeBannerStep, buildActiveRunBanner, buildActivePlanBanner, mode inference, duration, and multi-pass helpers.
	stepNum := 4
	runCases := []struct {
		name string
		row  Row
		prog RunProgress
		want string
	}{
		{
			name: "checks with total",
			row:  Row{Record: store.Record{State: store.Queued}},
			prog: RunProgress{Stage: string(task.StageChecks), CurrentCheck: "vet", CheckIndex: 1, CheckTotal: 3, Round: 0, StartedAt: now.Add(time.Minute), RoundTokens: 250},
			want: "check 1/3: vet",
		},
		{
			name: "checks without total",
			row:  Row{Record: store.Record{State: store.Fixing, Task: task.Task{Kind: task.KindResolve, PR: &task.PullRequest{Round: 2}}}},
			prog: RunProgress{Stage: string(task.StageChecks), CurrentCheck: "lint", Round: 1},
			want: "check: lint",
		},
		{
			name: "checks generic",
			row:  Row{Record: store.Record{State: store.Fixing}},
			prog: RunProgress{TaskID: "demo-pr1-r3", Stage: string(task.StageChecks), Round: 1},
			want: "running checks",
		},
		{
			name: "review rate limit",
			row:  Row{Record: store.Record{State: store.Fixing}},
			prog: RunProgress{Stage: string(task.StageReview), RateLimitWait: "30s", Round: 1},
			want: "review rate limit: 30s",
		},
		{
			name: "review attempt",
			row:  Row{Record: store.Record{State: store.Queued}},
			prog: RunProgress{Stage: string(task.StageReview), ReviewAttempt: 2, Round: 1},
			want: "review #2",
		},
		{
			name: "review generic",
			row:  Row{Record: store.Record{State: store.Queued}},
			prog: RunProgress{Stage: string(task.StageReview), Round: 1},
			want: "running CodeRabbit review",
		},
		{
			name: "agent step index tool target",
			row:  Row{Record: store.Record{State: store.Queued, Task: task.Task{Resume: true}}},
			prog: RunProgress{Stage: string(task.StageAgent), StepIndex: &stepNum, StepTool: "edit_file", StepTarget: "a.go", Round: 1},
			want: "step 4 edit_file a.go",
		},
		{
			name: "agent step tool only",
			row:  Row{Record: store.Record{State: store.Queued}},
			prog: RunProgress{Stage: string(task.StageAgent), StepTool: "read_file", Round: 1},
			want: "read_file",
		},
		{
			name: "agent reason fallback",
			row:  Row{Record: store.Record{State: store.Queued}},
			prog: RunProgress{Stage: string(task.StageAgent), AgentReason: "fixing vet", Round: 1},
			want: "fixing vet",
		},
		{
			name: "empty stage fallback",
			row:  Row{Record: store.Record{State: store.Queued}},
			prog: RunProgress{Stage: "", Round: 1},
			want: "",
		},
	}
	for _, tc := range runCases {
		ab := buildActiveRunBanner(now, tc.row, tc.prog, 1)
		if ab.Step != tc.want {
			t.Errorf("%s: Step = %q, want %q", tc.name, ab.Step, tc.want)
		}
	}
	if got := activePassMode(Row{Record: store.Record{State: store.Fixing}}, RunProgress{}); got != "fix round" {
		t.Errorf("activePassMode fixing fallback = %q", got)
	}
	if got := inferWorkerPassMode(0, "demo-pr1-r4", ""); got != "fix round 4" {
		t.Errorf("inferWorkerPassMode fix round = %q", got)
	}
	if got := inferWorkerPassMode(0, "KW-1", ""); got != "implementing" {
		t.Errorf("inferWorkerPassMode idx 0 = %q", got)
	}
	if got := inferWorkerPassMode(1, "KW-1", ""); got != "continue" {
		t.Errorf("inferWorkerPassMode idx 1 = %q", got)
	}

	planA := buildActivePlanBanner(now, PlanProgress{StartedAt: now.Add(time.Minute), StepIndex: &stepNum, StepTool: "read_file"})
	if planA.Stage != "planning" || planA.Step != "step 4 read_file" {
		t.Errorf("buildActivePlanBanner(index+tool) = %+v", planA)
	}
	planB := buildActivePlanBanner(now, PlanProgress{Stage: "triaging", StartedAt: now.Add(-15 * time.Second), StepTool: "grep"})
	if planB.Stage != "triaging" || planB.Step != "grep" || planB.Elapsed != "15s" {
		t.Errorf("buildActivePlanBanner(tool) = %+v", planB)
	}

	// formatLeftDuration and leftUsageTotal fallbacks.
	if got := formatLeftDuration(RunLeft{}); got != "—" {
		t.Errorf("formatLeftDuration(empty) = %q", got)
	}
	durFromRounds := formatLeftDuration(RunLeft{Rounds: []RoundSummary{{N: 1, AgentSeconds: 10, Checks: []LeftCheck{{Took: 5 * time.Second}}, Review: &LeftReview{Seconds: 3}}}})
	if durFromRounds != "18s" {
		t.Errorf("formatLeftDuration(rounds) = %q, want 18s", durFromRounds)
	}
	if got := leftUsageTotal(RunLeft{Rounds: []RoundSummary{{N: 1, Usage: task.Usage{Input: 10, Output: 5, Thinking: 2, CacheRead: 20}}}}); got.Input != 10 || got.CacheRead != 20 {
		t.Errorf("leftUsageTotal(rounds) = %+v", got)
	}
	if got := stagePassLabel("hydrate"); got != "Hydrate" {
		t.Errorf("stagePassLabel(hydrate) = %q", got)
	}
	if got := stagePassLabel("route"); got != "Route" {
		t.Errorf("stagePassLabel(route) = %q", got)
	}
	if got := stagePassLabel("custom"); got != "custom" {
		t.Errorf("stagePassLabel(custom) = %q", got)
	}

	// buildMultiPassView without archived passes (fallback to store.Run) + live plan + pruned record render.
	runs := []store.Run{
		{Stage: "route", Outcome: "routed", Rounds: 1, Usage: task.Usage{Input: 40, Output: 10}, AgentSeconds: 2},
		{TaskID: "KW-41", Stage: "run", Outcome: string(task.Failed), Rounds: 1, Usage: task.Usage{Input: 350, Output: 50}, AgentSeconds: 20},
	}
	mpRuns := buildMultiPassView(now, Row{LivePlan: &PlanProgress{StartedAt: now.Add(-10 * time.Second)}}, runs, mergeWorkerPasses(runs, nil), nil)
	if mpRuns.TotalPasses != 3 || mpRuns.TotalTokens != "In 390 · Out 60 · Cache 0" {
		t.Errorf("mpRuns = %+v", mpRuns)
	}
	liveOne := &RunProgress{TaskID: "KW-41", StartedAt: now.Add(time.Minute), Usage: task.Usage{Input: 80, Output: 20}}
	mpEmpty := buildMultiPassView(now, Row{LiveRun: liveOne}, nil, nil, liveOne)
	if mpEmpty.TotalPasses != 1 || mpEmpty.TotalTokens != "In 80 · Out 20 · Cache 0" {
		t.Errorf("mpEmpty = %+v", mpEmpty)
	}
	mpZeroTok := buildMultiPassView(now, Row{LivePlan: &PlanProgress{StartedAt: now.Add(time.Minute)}}, nil, nil, nil)
	if mpZeroTok.TotalTokens != "—" {
		t.Errorf("mpZeroTok = %+v", mpZeroTok)
	}

	// loadAttemptPasses error handling, empty TaskID backfill, and chronological tie-break sorting.
	f := newFixture()
	rec := record("KW-42", store.Waiting, "Pruned & archive tie-breaks", "done")
	rec.Pruned = true
	rec.Runs = []store.Run{{TaskID: "KW-42", Stage: "run", Mode: "implementing", FinishedAt: now.Add(-time.Hour), Outcome: string(task.ReadyForPR), Rounds: 1}}
	f.recs = []store.Record{rec}
	key := "/" + testKey + "/"
	prunedBody := f.get(t, key+"record/KW-42/left").Body.String()
	if !strings.Contains(prunedBody, "Multi-pass overview") {
		t.Errorf("pruned /left missing multi-pass overview:\n%s", prunedBody)
	}

	t0 := now.Add(-20 * time.Minute)
	f.page.TaskPasses = func(id string) ([]PassLeft, error) {
		if id == "KW-ERR" {
			return nil, errors.New("boom")
		}
		return []PassLeft{
			{Seq: 2, Left: RunLeft{FinishedAt: t0}},
			{Seq: 1, Left: RunLeft{FinishedAt: t0}},
			{Seq: 3, Left: RunLeft{FinishedAt: t0.Add(time.Minute)}},
		}, nil
	}
	loaded := f.page.loadAttemptPasses(Row{Record: store.Record{Task: task.Task{ID: "KW-OK"}}}, []store.Run{{TaskID: "KW-ERR"}, {TaskID: "KW-OK"}}, false, time.Time{})
	if len(loaded) != 3 || loaded[0].Seq != 1 || loaded[1].Seq != 2 || loaded[2].Seq != 3 || loaded[0].Left.TaskID != "KW-OK" {
		t.Fatalf("loadAttemptPasses tie-break = %+v", loaded)
	}
	runMatches := []store.Run{{TaskID: "KW-OK", Mode: "continue", FinishedAt: t0}}
	mergedLoaded := mergeWorkerPasses(runMatches, loaded)
	past := buildPastPassViews(now, loaded, mergedLoaded)
	if len(past) != 3 || past[0].Mode != "continue" || past[0].DisclosureKey != "pass-kw-ok-1" {
		t.Fatalf("buildPastPassViews mode/key = %+v", past)
	}
	// Pruning an earlier archived pass preserves the remaining pass's stable DisclosureKey.
	prunedPast := buildPastPassViews(now, loaded[1:], mergeWorkerPasses(nil, loaded[1:]))
	if len(prunedPast) != 2 || prunedPast[0].Title != "Pass 1" || prunedPast[0].DisclosureKey != "pass-kw-ok-2" {
		t.Fatalf("prunedPast stable key = %+v", prunedPast)
	}

	// Merging keeps unarchived counted runs alongside retained archives and reconciles duplicate live snapshots by execution identity.
	tStart := now.Add(-5 * time.Minute)
	unarchivedRuns := []store.Run{
		{TaskID: "KW-OK", Mode: "implementing", FinishedAt: t0.Add(-10 * time.Minute), Outcome: string(task.Failed), Rounds: 1, Usage: task.Usage{Input: 400, Output: 100}, AgentSeconds: 15},
		{TaskID: "KW-OK", Mode: "continue", FinishedAt: t0, Outcome: string(task.Failed), Rounds: 1, Usage: task.Usage{Input: 200, Output: 50}},
	}
	retainedArch := []PassLeft{
		{Seq: 2, Left: RunLeft{TaskID: "KW-OK", StartedAt: tStart, FinishedAt: t0, Outcome: string(task.Failed), Rounds: []RoundSummary{{N: 1, AgentSeconds: 12, Usage: task.Usage{Input: 200, Output: 50}}}}},
	}
	mergedBoth := mergeWorkerPasses(unarchivedRuns, retainedArch)
	if len(mergedBoth) != 2 {
		t.Fatalf("mergeWorkerPasses = %d, want 2 (1 unarchived + 1 archived)", len(mergedBoth))
	}
	if got := reconcileLiveRun(&RunProgress{TaskID: "KW-OK", StartedAt: tStart}, retainedArch); got != nil {
		t.Fatalf("reconcileLiveRun(same execution) = %+v, want nil", got)
	}
	if got := reconcileLiveRun(&RunProgress{TaskID: "KW-OK", StartedAt: tStart.Add(time.Minute)}, retainedArch); got == nil {
		t.Fatal("reconcileLiveRun(newer continuation) = nil, want live")
	}
	mpArch := buildMultiPassView(now, Row{}, unarchivedRuns, mergedBoth, nil)
	if mpArch.TotalPasses != 2 || mpArch.WorkerPasses != 2 || mpArch.Items[0].Mode != "implementing" || mpArch.Items[1].Mode != "continue" || mpArch.TotalTokens != "In 600 · Out 150 · Cache 0" {
		t.Fatalf("buildMultiPassView merged = %+v", mpArch)
	}

	// Archive without token figures recovers structured Usage from matched store.Run in both overview total and pass row.
	recoveredRun := []store.Run{{TaskID: "KW-REC", Mode: "implementing", FinishedAt: t0, Outcome: string(task.Failed), Rounds: 1, Usage: task.Usage{Input: 400, Output: 100}}}
	emptyTokArch := []PassLeft{{Seq: 1, Left: RunLeft{TaskID: "KW-REC", FinishedAt: t0, Outcome: string(task.Failed)}}}
	mergedRec := mergeWorkerPasses(recoveredRun, emptyTokArch)
	mpRec := buildMultiPassView(now, Row{}, recoveredRun, mergedRec, nil)
	if mpRec.TotalTokens != "In 400 · Out 100 · Cache 0" || len(mpRec.Items) != 1 || mpRec.Items[0].Tokens != "In 400 · Out 100 · Cache 0" {
		t.Fatalf("recovered usage row/total mismatch = %+v", mpRec)
	}
	pastRec := buildPastPassViews(now, emptyTokArch, mergedRec)
	if len(pastRec) != 1 || pastRec[0].Tokens != "In 400 · Out 100 · Cache 0" {
		t.Fatalf("buildPastPassViews recovered usage mismatch = %+v", pastRec)
	}

	// Archive without top-level Left.Usage sums structured Usage across rounds.
	multiRoundArch := []PassLeft{{Seq: 1, Left: RunLeft{
		TaskID:     "KW-MIX",
		FinishedAt: t0,
		Outcome:    string(task.Failed),
		Rounds: []RoundSummary{
			{N: 1, Usage: task.Usage{Input: 250, Output: 50}},
			{N: 2, Usage: task.Usage{Input: 150, Output: 50}},
		},
	}}}
	mpMultiRound := buildMultiPassView(now, Row{}, nil, mergeWorkerPasses(nil, multiRoundArch), nil)
	wantMultiRoundTok := "In 400 · Out 100 · Cache 0"
	if mpMultiRound.TotalTokens != wantMultiRoundTok || len(mpMultiRound.Items) != 1 || mpMultiRound.Items[0].Tokens != wantMultiRoundTok {
		t.Fatalf("multi-round pass row/total = %+v, want %q", mpMultiRound, wantMultiRoundTok)
	}
}

func TestMergeWorkerPassesDeduplicatesInProgressAgainstLiveAndArchive(t *testing.T) {
	t0 := now.Add(-10 * time.Minute)
	issued := now.Add(-3 * time.Minute)
	runs := []store.Run{
		{TaskID: "KW-IP", FinishedAt: t0, Outcome: string(task.Failed), Mode: "implementing", Rounds: 1, Usage: task.Usage{Input: 500, Output: 100}},
		{TaskID: "KW-IP", Issued: issued, FinishedAt: now.Add(-1 * time.Minute), InProgress: true, Outcome: "running (checks)", Mode: "continue", Rounds: 1, Usage: task.Usage{Input: 800, Output: 200}},
	}
	live := &RunProgress{
		TaskID:    "KW-IP",
		Issued:    issued,
		Mode:      "continue",
		Stage:     string(task.StageChecks),
		Round:     1,
		StartedAt: issued,
		UpdatedAt: now.Add(-1 * time.Minute),
		Usage:     task.Usage{Input: 800, Output: 200},
	}
	merged := mergeWorkerPassesWithLive(runs, nil, live)
	if len(merged) != 1 {
		t.Fatalf("mergeWorkerPassesWithLive with activeLive = %d, want 1 (skipping InProgress duplicate)", len(merged))
	}
	mp := buildMultiPassView(now, Row{Record: store.Record{ID: "KW-IP"}}, runs, merged, live)
	if mp.WorkerPasses != 2 || mp.TotalPasses != 2 || len(mp.Items) != 2 || !mp.Items[1].Active || mp.Items[1].Label != "Pass 2" {
		t.Fatalf("MultiPass with InProgress + activeLive = %+v; want 2 passes without duplicating Pass 2", mp)
	}

	// Once archived pass finishes covering the same TaskID/Issued, the InProgress checkpoint attaches as telemetry fallback without duplicating the row.
	arch := []PassLeft{{Seq: 2, Left: RunLeft{TaskID: "KW-IP", FinishedAt: now, Outcome: string(task.ReadyForPR), Rounds: []RoundSummary{{N: 1}}}}}
	mergedArch := mergeWorkerPassesWithLive(runs, arch, nil)
	if len(mergedArch) != 2 || mergedArch[1].run == nil || !mergedArch[1].run.InProgress {
		t.Fatalf("mergeWorkerPassesWithLive with finished archive = %+v, want 2 passes with InProgress telemetry attached", mergedArch)
	}
	mpArch := buildMultiPassView(now, Row{Record: store.Record{ID: "KW-IP"}}, runs, mergedArch, nil)
	if mpArch.WorkerPasses != 2 || len(mpArch.Items) != 2 || !strings.Contains(mpArch.Items[1].Tokens, "In 800") || mpArch.Items[1].Mode != "continue" {
		t.Fatalf("buildMultiPassView dropped InProgress telemetry fallback on empty archive: %+v", mpArch)
	}

	// Uncovered InProgress run (no live snapshot and only unrelated archived passes) is retained.
	otherArch := []PassLeft{{Seq: 1, Left: RunLeft{TaskID: "KW-OTHER", FinishedAt: now, Outcome: string(task.Failed)}}}
	mergedUncovered := mergeWorkerPassesWithLive(runs, otherArch, nil)
	if len(mergedUncovered) != 3 {
		t.Fatalf("mergeWorkerPassesWithLive with unrelated archive = %d, want 3", len(mergedUncovered))
	}

	// Progress from an earlier attempt A (mismatched Issued) must not suppress retry B's InProgress checkpoint.
	staleLive := &RunProgress{
		TaskID:    "KW-IP",
		Issued:    issued.Add(-5 * time.Minute),
		Stage:     string(task.StageChecks),
		Round:     1,
		StartedAt: issued.Add(-5 * time.Minute),
		UpdatedAt: issued.Add(-4 * time.Minute),
	}
	if got := mergeWorkerPassesWithLive(runs, nil, staleLive); len(got) != 2 {
		t.Fatalf("mergeWorkerPassesWithLive with mismatched Issued = %d, want 2 (retaining retry B checkpoint)", len(got))
	}

	// Progress or InProgress runs missing Issued do not match by timestamp heuristics.
	zeroIssuedLive := &RunProgress{
		TaskID:    "KW-IP",
		Stage:     string(task.StageChecks),
		StartedAt: issued,
		UpdatedAt: now.Add(-1 * time.Minute),
	}
	if got := mergeWorkerPassesWithLive(runs, nil, zeroIssuedLive); len(got) != 2 {
		t.Fatalf("mergeWorkerPassesWithLive with zero-Issued live = %d, want 2", len(got))
	}
	zeroIssuedRuns := []store.Run{
		{TaskID: "KW-IP", FinishedAt: issued.Add(time.Second), InProgress: true, Outcome: "running (checks)"},
	}
	if got := mergeWorkerPassesWithLive(zeroIssuedRuns, nil, live); len(got) != 1 {
		t.Fatalf("zero-Issued InProgress run matched live = %d, want 1 (kept)", len(got))
	}
}

func TestLeftConsistencyLastStepAndArchivedFallbackDuringRetry(t *testing.T) {
	t.Parallel()
	f := newFixture()
	attempt2Done := now.Add(-30 * time.Minute)
	attempt3Issued := now.Add(-10 * time.Minute)
	rec := record("KW-CONSIST", store.Queued, "Consistent live tokens during retry", "running")
	rec.Attempts = 3
	rec.Task = task.Task{
		ID:     "KW-CONSIST",
		Kind:   task.KindNew,
		Issued: attempt3Issued,
		Budget: task.Budget{MaxTokens: 7_500_000},
	}
	rec.AddRun(store.Run{
		TaskID:     "KW-CONSIST",
		Issued:     now.Add(-time.Hour),
		FinishedAt: attempt2Done,
		Stage:      "run",
		Mode:       "implementing",
		Outcome:    string(task.Failed),
		Rounds:     1,
		Usage:      task.Usage{Input: 303031, Output: 20271, CacheRead: 3941756},
	})
	f.recs = []store.Record{rec}
	f.snap = queue.Snapshot{Claimed: []queue.Entry{{TaskID: "kw-consist", Since: attempt3Issued}}}
	// Simulate non-resume retry where out/result.json was cleared while Attempt 2 sits in attempts/.
	f.page.Left = func(string) (RunLeft, error) {
		return RunLeft{}, errors.New("KW-CONSIST left no outputs")
	}
	f.page.TaskPasses = func(string) ([]PassLeft, error) {
		return []PassLeft{
			{Seq: 1, Left: RunLeft{TaskID: "OTHER-TASK", FinishedAt: attempt2Done, Outcome: string(task.Failed)}},
			{Seq: 2, Left: RunLeft{TaskID: "KW-CONSIST", FinishedAt: attempt2Done.Add(-15 * time.Minute), Outcome: string(task.Failed)}},
			{Seq: 3, Left: RunLeft{
				TaskID:     "KW-CONSIST",
				Mode:       "implementing",
				StartedAt:  attempt2Done.Add(-10 * time.Minute),
				FinishedAt: attempt2Done,
				Outcome:    string(task.Failed),
				Reason:     "attempt 2 stalled",
				Usage:      task.Usage{Input: 303031, Output: 20271, CacheRead: 3941756},
				Rounds:     []RoundSummary{{N: 1, AgentSeconds: 60, Tokens: 323302, Usage: task.Usage{Input: 303031, Output: 20271, CacheRead: 3941756}, Verdict: "stalled"}},
			}},
		}, nil
	}

	step := 14
	var prog RunProgress
	f.page.Progress = func(string) (RunProgress, bool, error) { return prog, true, nil }

	cases := []struct {
		name              string
		p                 RunProgress
		wantOutcome       string
		wantRecordToks    string
		wantRecordRowIn   string
		wantRecordRowOut  string
		wantGauge         string
		wantGaugeSub      string
		wantRoundTok      string
		wantRoundRowIn    string
		wantRoundRowOut   string
		wantPassRoundCell string
		wantLastStep      string
	}{
		{
			name: "round 1 agent",
			p: RunProgress{
				TaskID:         "KW-CONSIST",
				Issued:         attempt3Issued,
				Mode:           "implementing",
				Stage:          string(task.StageAgent),
				Round:          1,
				MaxRounds:      5,
				StartedAt:      attempt3Issued,
				UpdatedAt:      now.Add(-5 * time.Second),
				MaxTokens:      7_500_000,
				StepIndex:      &step,
				StepTool:       "edit_file",
				StepBreadcrumb: "step 14 edit_file agy.go",
				TotalTokens:    120_000,
				Usage:          task.Usage{Input: 100_000, Output: 20_000, Thinking: 5_000, CacheRead: 900_000},
				RoundTokens:    120_000,
				RoundUsage:     task.Usage{Input: 100_000, Output: 20_000, Thinking: 5_000, CacheRead: 900_000},
				LastStepUsage:  &task.Usage{Input: 12_000, Output: 1_500, Thinking: 400, CacheRead: 80_000},
			},
			wantOutcome:       "running (agent)",
			wantRecordToks:    "443,302 tokens",
			wantRecordRowIn:   `<td class="num">100,000</td>`,
			wantRecordRowOut:  `<td class="num">20,000, 5,000 of it thinking</td>`,
			wantGauge:         "120,000 / 7,500,000",
			wantGaugeSub:      "In 100,000 · Out 20,000 (5,000 thinking) · Cache 900,000 (90.0%)",
			wantRoundTok:      "In 100,000 · Out 20,000 (5,000 thinking) · Cache 900,000 (90.0%)",
			wantRoundRowIn:    `<td class="num">100,000</td>`,
			wantRoundRowOut:   `<td class="num">20,000, 5,000 of it thinking</td>`,
			wantPassRoundCell: `<td class="num">round 1</td>`,
			wantLastStep:      "In 12,000 · Out 1,500 (400 thinking) · Cache 80,000 (87.0%)",
		},
		{
			name: "round 2 agent",
			p: RunProgress{
				TaskID:        "KW-CONSIST",
				Issued:        attempt3Issued,
				Mode:          "implementing",
				Stage:         string(task.StageAgent),
				Round:         2,
				MaxRounds:     5,
				StartedAt:     attempt3Issued,
				UpdatedAt:     now.Add(-5 * time.Second),
				MaxTokens:     7_500_000,
				StepIndex:     &step,
				TotalTokens:   200_000,
				Usage:         task.Usage{Input: 170_000, Output: 30_000, Thinking: 8_000, CacheRead: 1_700_000},
				RoundTokens:   80_000,
				RoundUsage:    task.Usage{Input: 70_000, Output: 10_000, Thinking: 3_000, CacheRead: 800_000},
				LastStepUsage: &task.Usage{Input: 9_000, Output: 1_000, Thinking: 200, CacheRead: 60_000},
				Rounds:        []RoundSummary{{N: 1, AgentSeconds: 45, Tokens: 120_000, Usage: task.Usage{Input: 100_000, Output: 20_000, Thinking: 5_000, CacheRead: 900_000}, Verdict: "check test failed"}},
			},
			wantOutcome:       "running (agent)",
			wantRecordToks:    "523,302 tokens",
			wantRecordRowIn:   `<td class="num">170,000</td>`,
			wantRecordRowOut:  `<td class="num">30,000, 8,000 of it thinking</td>`,
			wantGauge:         "200,000 / 7,500,000",
			wantGaugeSub:      "In 170,000 · Out 30,000 (8,000 thinking) · Cache 1,700,000 (90.9%)",
			wantRoundTok:      "In 70,000 · Out 10,000 (3,000 thinking) · Cache 800,000 (92.0%)",
			wantRoundRowIn:    `<td class="num">70,000</td>`,
			wantRoundRowOut:   `<td class="num">10,000, 3,000 of it thinking</td>`,
			wantPassRoundCell: `<td class="num">round 2</td>`,
			wantLastStep:      "In 9,000 · Out 1,000 (200 thinking) · Cache 60,000 (87.0%)",
		},
		{
			name: "round 2 checks",
			p: RunProgress{
				TaskID:        "KW-CONSIST",
				Issued:        attempt3Issued,
				Mode:          "implementing",
				Stage:         string(task.StageChecks),
				Round:         2,
				MaxRounds:     5,
				StartedAt:     attempt3Issued,
				UpdatedAt:     now.Add(-5 * time.Second),
				MaxTokens:     7_500_000,
				TotalTokens:   200_000,
				Usage:         task.Usage{Input: 170_000, Output: 30_000, Thinking: 8_000, CacheRead: 1_700_000},
				RoundTokens:   80_000,
				RoundUsage:    task.Usage{Input: 70_000, Output: 10_000, Thinking: 3_000, CacheRead: 800_000},
				LastStepUsage: &task.Usage{Input: 9_000, Output: 1_000, Thinking: 200, CacheRead: 60_000},
				Rounds:        []RoundSummary{{N: 1, AgentSeconds: 45, Tokens: 120_000, Usage: task.Usage{Input: 100_000, Output: 20_000, Thinking: 5_000, CacheRead: 900_000}, Verdict: "check test failed"}},
			},
			wantOutcome:       "running (checks)",
			wantRecordToks:    "523,302 tokens",
			wantRecordRowIn:   `<td class="num">170,000</td>`,
			wantRecordRowOut:  `<td class="num">30,000, 8,000 of it thinking</td>`,
			wantGauge:         "200,000 / 7,500,000",
			wantGaugeSub:      "In 170,000 · Out 30,000 (8,000 thinking) · Cache 1,700,000 (90.9%)",
			wantRoundTok:      "In 70,000 · Out 10,000 (3,000 thinking) · Cache 800,000 (92.0%)",
			wantRoundRowIn:    `<td class="num">70,000</td>`,
			wantRoundRowOut:   `<td class="num">10,000, 3,000 of it thinking</td>`,
			wantPassRoundCell: `<td class="num">round 2</td>`,
			wantLastStep:      "In 9,000 · Out 1,000 (200 thinking) · Cache 60,000 (87.0%)",
		},
		{
			name: "round 2 review",
			p: RunProgress{
				TaskID:        "KW-CONSIST",
				Issued:        attempt3Issued,
				Mode:          "implementing",
				Stage:         string(task.StageReview),
				Round:         2,
				MaxRounds:     5,
				StartedAt:     attempt3Issued,
				UpdatedAt:     now.Add(-5 * time.Second),
				MaxTokens:     7_500_000,
				TotalTokens:   200_000,
				Usage:         task.Usage{Input: 170_000, Output: 30_000, Thinking: 8_000, CacheRead: 1_700_000},
				RoundTokens:   80_000,
				RoundUsage:    task.Usage{Input: 70_000, Output: 10_000, Thinking: 3_000, CacheRead: 800_000},
				LastStepUsage: &task.Usage{Input: 9_000, Output: 1_000, Thinking: 200, CacheRead: 60_000},
				Rounds:        []RoundSummary{{N: 1, AgentSeconds: 45, Tokens: 120_000, Usage: task.Usage{Input: 100_000, Output: 20_000, Thinking: 5_000, CacheRead: 900_000}, Verdict: "check test failed"}},
			},
			wantOutcome:       "running (review)",
			wantRecordToks:    "523,302 tokens",
			wantRecordRowIn:   `<td class="num">170,000</td>`,
			wantRecordRowOut:  `<td class="num">30,000, 8,000 of it thinking</td>`,
			wantGauge:         "200,000 / 7,500,000",
			wantGaugeSub:      "In 170,000 · Out 30,000 (8,000 thinking) · Cache 1,700,000 (90.9%)",
			wantRoundTok:      "In 70,000 · Out 10,000 (3,000 thinking) · Cache 800,000 (92.0%)",
			wantRoundRowIn:    `<td class="num">70,000</td>`,
			wantRoundRowOut:   `<td class="num">10,000, 3,000 of it thinking</td>`,
			wantPassRoundCell: `<td class="num">round 2</td>`,
			wantLastStep:      "In 9,000 · Out 1,000 (200 thinking) · Cache 60,000 (87.0%)",
		},
	}

	key := "/" + testKey + "/"
	for _, tc := range cases {
		prog = tc.p
		recBody := f.get(t, key+"record/KW-CONSIST").Body.String()
		for _, want := range []string{
			`<tr class="round-active">`,
			`<span class="state running">` + tc.wantOutcome + `</span>`,
			tc.wantRecordToks,
			tc.wantRecordRowIn,
			tc.wantRecordRowOut,
		} {
			if !strings.Contains(recBody, want) {
				t.Errorf("%s: /record missing %q:\n%s", tc.name, want, recBody)
			}
		}

		leftBody := f.get(t, key+"record/KW-CONSIST/left").Body.String()
		for _, want := range []string{
			tc.wantGauge,
			tc.wantGaugeSub,
			`<dt>Round tokens</dt><dd class="num">` + tc.wantRoundTok + `</dd>`,
			`<dt>Last step</dt><dd class="num">` + tc.wantLastStep + `</dd>`,
			tc.wantRoundRowIn,
			tc.wantRoundRowOut,
			`<td>Pass 4</td><td class="mono">implementing</td><td>` + tc.wantOutcome + `</td>` + tc.wantPassRoundCell,
			`<td class="num">` + tc.wantGaugeSub + `</td>`,
			`Previous finished run —`,
			`its archived outputs hold it`,
			`<h2>What its last run left</h2><span class="muted">previous finished pass</span>`,
			`<h2>Last finished run's rounds (1..N)</h2>`,
			`attempt 2 stalled`,
		} {
			if !strings.Contains(leftBody, want) {
				t.Errorf("%s: /left missing %q:\n%s", tc.name, want, leftBody)
			}
		}
		if strings.Contains(leftBody, "can&#39;t be read") {
			t.Errorf("%s: /left showed read error despite archived pass:\n%s", tc.name, leftBody)
		}
	}
}

func TestLeftRendersHydrationPodAndHandlesLookupErrors(t *testing.T) {
	t.Parallel()
	f := newFixture()
	planned := record("KW-HYD-L1", store.Planned, "Hydrated plan", "ready for approval")
	foundErr := record("KW-HYD-L2", store.Found, "Hydration read error", "pending")
	f.recs = []store.Record{planned, foundErr}
	f.page.Hydration = func(id string) (HydrationInfo, error) {
		if id == "KW-HYD-L2" {
			return HydrationInfo{}, errors.New("corrupt bundle")
		}
		return HydrationInfo{
			HasBundle:     true,
			NativeItems:   3,
			StagedFiles:   2,
			TotalLinks:    2,
			HydratedLinks: 1,
			LinkWarnings:  1,
			MCPTools:      2,
		}, nil
	}

	key := "/" + testKey + "/"
	w := f.get(t, key+"record/KW-HYD-L1/left")
	if w.Code != http.StatusOK {
		t.Fatalf("GET /left KW-HYD-L1 = %d", w.Code)
	}
	body := w.Body.String()
	for _, want := range []string{
		`class="wf-hydrator wf-hyd-warn"`,
		`3 items · 2 files`,
		`1/2 · warn`,
		`warning`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("/left hydration pod missing %q", want)
		}
	}

	wErr := f.get(t, key+"record/KW-HYD-L2/left")
	if wErr.Code != http.StatusOK {
		t.Fatalf("GET /left KW-HYD-L2 = %d", wErr.Code)
	}
	if !strings.Contains(wErr.Body.String(), `class="wf-hydrator"`) {
		t.Errorf("/left with Hydration error did not render fallback hydrator pod")
	}
}

func TestLeftPastPassesAndPassScopingIsolation(t *testing.T) {
	t.Parallel()
	f := newFixture()
	rec := record("KW-85", store.Published, "Pass-scoped checks and findings", "pushed fix")
	rec.PR = 85
	rec.Runs = []store.Run{
		{TaskID: "KW-85", Stage: "run", Mode: "implementing", FinishedAt: now.Add(-2 * time.Hour), Outcome: string(task.ReadyForPR), Rounds: 2},
		{TaskID: "demo-pr85-r1", Stage: "fix", Mode: "fix round 1", FinishedAt: now.Add(-15 * time.Minute), Outcome: string(task.ReadyForPR), Rounds: 2},
	}
	f.recs = []store.Record{rec}
	// Latest pass (PR fix round 1) has its own 2 rounds only.
	f.page.Left = func(taskID string) (RunLeft, error) {
		return RunLeft{
			TaskID:     taskID,
			Mode:       "fix round 1",
			FinishedAt: now.Add(-15 * time.Minute),
			Outcome:    string(task.ReadyForPR),
			Rounds: []RoundSummary{
				{
					N:      1,
					Checks: []LeftCheck{{Name: "lint", OK: false, Took: 4 * time.Second}},
					Failed: "lint", Tail: "PASS2_LINT_ERR", TailAt: "/out/logs/round-1-lint.log",
				},
				{
					N:      2,
					Checks: []LeftCheck{{Name: "lint", OK: true, Took: 3 * time.Second}},
					Review: &LeftReview{Clean: true, Seconds: 25},
				},
			},
		}, nil
	}
	// Archived initial run pass has its own 2 rounds with a distinct finding.
	f.page.TaskPasses = func(taskID string) ([]PassLeft, error) {
		if taskID != "KW-85" {
			return nil, nil
		}
		return []PassLeft{{
			Seq: 1,
			Left: RunLeft{
				TaskID:     "KW-85",
				Mode:       "implementing",
				FinishedAt: now.Add(-2 * time.Hour),
				Outcome:    string(task.ReadyForPR),
				Rounds: []RoundSummary{
					{
						N:      1,
						Checks: []LeftCheck{{Name: "test", OK: false, Took: 8 * time.Second}},
						Failed: "test", Tail: "PASS1_TEST_ERR", TailAt: "/attempts/0001/logs/round-1-test.log",
					},
					{
						N:      2,
						Checks: []LeftCheck{{Name: "test", OK: true, Took: 7 * time.Second}},
						Review: &LeftReview{
							Blocking:   1,
							BySeverity: map[string]int{"major": 1},
							Findings:   []LeftFinding{{Severity: "major", File: "old.go", Line: 5, Title: "PASS1_FINDING_ONLY"}},
						},
					},
				},
			},
		}}, nil
	}

	body := f.get(t, "/"+testKey+"/record/KW-85/left").Body.String()
	// Split top-level #review from Past passes to prove pass scoping is never cumulative.
	pastIdx := strings.Index(body, `aria-label="Past passes"`)
	if pastIdx < 0 {
		t.Fatalf("missing Past passes section:\n%s", body)
	}
	topPart, pastPart := body[:pastIdx], body[pastIdx:]
	if strings.Contains(topPart, "PASS1_TEST_ERR") || strings.Contains(topPart, "PASS1_FINDING_ONLY") {
		t.Errorf("top-level /left leaked findings/tails from earlier pass:\n%s", topPart)
	}
	for _, want := range []string{
		`data-disclosure="left-checks-r1"`,
		`PASS2_LINT_ERR`,
		`1 reviewed round`,
		`No findings in this round.`,
	} {
		if !strings.Contains(topPart, want) {
			t.Errorf("top-level /left missing %q:\n%s", want, topPart)
		}
	}
	for _, want := range []string{
		`data-disclosure="pass-kw-85-1"`,
		`data-disclosure="pass-kw-85-1-checks-r1"`,
		`Archived at <span class="mono">/attempts/0001/logs/round-1-test.log</span>`,
		`PASS1_TEST_ERR`,
		`PASS1_FINDING_ONLY`,
	} {
		if !strings.Contains(pastPart, want) {
			t.Errorf("Past passes missing %q:\n%s", want, pastPart)
		}
	}
	if strings.Contains(pastPart, "PASS2_LINT_ERR") {
		t.Errorf("archived pass leaked latest pass tail:\n%s", pastPart)
	}
}
