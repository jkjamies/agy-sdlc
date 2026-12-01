package page

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

func TestRecordLeftWorkflowModulesAndLegend(t *testing.T) {
	t.Parallel()
	f := newFixture()
	rec := record("KW-WF-1", store.Merged, "Render modular workflow", "merged")
	rec.Plan = "1. Implement"
	rec.PR, rec.PRURL = 61, "https://github.com/o/r/pull/61"
	rec.History = []store.Event{
		{To: store.Found},
		{From: store.Found, To: store.Triaged},
		{From: store.Triaged, To: store.Approval},
		{From: store.Approval, To: store.Queued},
		{From: store.Published, To: store.Merged},
	}
	rec.Runs = []store.Run{
		{Stage: "plan", Outcome: "planned"},
		{TaskID: "KW-WF-1", Stage: "run", Outcome: string(task.ReadyForPR), Rounds: 1, Reviews: 1},
	}
	f.recs = []store.Record{rec}
	f.page.Left = func(string) (RunLeft, error) {
		return RunLeft{
			TaskID:  "KW-WF-1",
			Outcome: string(task.ReadyForPR),
			Checks:  []LeftCheck{{Name: "test", OK: true}},
			Rounds:  []RoundSummary{{N: 1, Review: &LeftReview{Clean: true}}},
		}, nil
	}

	w := f.get(t, "/"+testKey+"/record/KW-WF-1/left")
	if w.Code != http.StatusOK {
		t.Fatalf("GET /left = %d", w.Code)
	}
	body := w.Body.String()
	if strings.Contains(body, `wf-mod-hydrator`) {
		t.Fatalf("unexpected legacy wf-mod-hydrator wrapper on Intake")
	}
	for _, want := range []string{
		`class="wf-hydrator`, `hydrator`,
		`wf-hyd-native`, `wf-hyd-mcp`,
		`class="wf-module wf-mod-triage"`, `planner`,
		`class="wf-module wf-mod-worker"`, `worker`,
		`class="wf-module wf-mod-validator"`, `validator`,
		`class="wf-module wf-mod-publisher"`, `publisher`,
		`<ul class="wf-legend" aria-label="Executor kinds">`,
		`<span>3 LLM</span>`,
		`<span>6 Go (0 tok)</span>`,
		`<span>1 AI CLI</span>`,
		`<span>2 Human</span>`,
		`wf-kind-go`, `wf-kind-llm`, `wf-kind-cli`, `wf-kind-human`,
		`title="Approval (Human): done (approved)"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("/left body lacks %q", want)
		}
	}
	for _, bad := range []string{"agy-worker sandbox", "wf-sandbox", "style="} {
		if strings.Contains(body, bad) {
			t.Errorf("/left body contains forbidden %q", bad)
		}
	}
}

func TestDoneQueueApprovedLocallyAndRunningPassKeepLiveRefresh(t *testing.T) {
	t.Parallel()
	f := newFixture()
	queued := record("KW-D1", store.Queued, "Finished in done/", "handed to the worker")
	queued.Task = task.Task{ID: "KW-D1", Kind: task.KindNew}
	f.recs = []store.Record{queued}
	f.snap = queue.Snapshot{Done: []queue.Entry{{TaskID: "kw-d1", Since: now}}}

	key := "/" + testKey + "/"
	for _, p := range []string{key, key + "record/KW-D1", key + "record/KW-D1/left"} {
		body := f.get(t, p).Body.String()
		if !strings.Contains(body, `data-live="1" data-idle-refresh="1"`) {
			t.Errorf("unpaused done/ GET %s dropped data-live or data-idle-refresh:\n%s", p, body)
		}
	}

	// Paused drops data-live while keeping data-idle-refresh across all three views.
	f.snap.Paused = true
	for _, p := range []string{key, key + "record/KW-D1", key + "record/KW-D1/left"} {
		body := f.get(t, p).Body.String()
		if strings.Contains(body, `data-live="1"`) || !strings.Contains(body, `data-idle-refresh="1"`) {
			t.Errorf("paused done/ GET %s had unexpected refresh attributes:\n%s", p, body)
		}
	}
	f.snap = queue.Snapshot{}

	// ApprovedLocally keeps 5s live refresh active without spinning the static hand glyph.
	appr := record("KW-A1", store.Approval, "Approved locally", "waiting for pass")
	appr.ApprovedLocally = true
	f.recs = []store.Record{appr}
	for _, p := range []string{key, key + "record/KW-A1", key + "record/KW-A1/left"} {
		body := f.get(t, p).Body.String()
		if !strings.Contains(body, `data-live="1" data-idle-refresh="1"`) {
			t.Errorf("ApprovedLocally GET %s dropped data-live:\n%s", p, body)
		}
	}
	if recBody := f.get(t, key+"record/KW-A1").Body.String(); strings.Contains(recBody, "glyph approval spinning") {
		t.Errorf("ApprovedLocally spun static hand glyph:\n%s", recBody)
	}

	// While a pass runs, active Published records get 5s live refresh on /record and /left, whereas Merged and Dropped stay idle.
	pub := record("KW-P1", store.Published, "Open PR", "open")
	pub.PR = 10
	merged := record("KW-M1", store.Merged, "Merged PR", "merged")
	merged.PR = 11
	dropped := record("KW-DR1", store.Dropped, "Dropped PR", "dropped")
	dropped.PR = 12
	f.recs = []store.Record{pub, merged, dropped}
	if body := f.get(t, key+"record/KW-P1/left").Body.String(); strings.Contains(body, `data-live="1"`) || !strings.Contains(body, `data-idle-refresh="1"`) {
		t.Errorf("idle Published /left refresh attributes unexpected:\n%s", body)
	}
	f.page.Passes = func() Passes { return Passes{Every: 2 * time.Minute, Running: true} }
	for _, p := range []string{key + "record/KW-P1", key + "record/KW-P1/left"} {
		if body := f.get(t, p).Body.String(); !strings.Contains(body, `data-live="1" data-idle-refresh="1"`) {
			t.Errorf("running-pass Published GET %s dropped data-live:\n%s", p, body)
		}
	}
	for _, id := range []string{"KW-M1", "KW-DR1"} {
		if body := f.get(t, key+"record/"+id+"/left").Body.String(); strings.Contains(body, `data-live="1"`) {
			t.Errorf("running-pass final/dropped %s /left unexpectedly set data-live:\n%s", id, body)
		}
	}
}

func TestRecordLiveRunsOverlayAndSettling(t *testing.T) {
	t.Parallel()
	f := newFixture()
	issued := now.Add(-10 * time.Minute)
	rec := record("KW-LIVE", store.Queued, "Live runs row", "handed to the worker")
	rec.Attempts = 1
	rec.Task = task.Task{ID: "KW-LIVE", Kind: task.KindNew, Issued: issued, Budget: task.Budget{Model: "gemini-3.8-pro"}}
	f.recs = []store.Record{rec}
	f.snap = queue.Snapshot{Claimed: []queue.Entry{{TaskID: "kw-live", Since: issued}}}

	// 1a. Round 1 inside agent with no tokens or step activity yet: no worker row in Runs yet.
	var prog RunProgress
	f.page.Progress = func(string) (RunProgress, bool, error) { return prog, true, nil }
	prog = RunProgress{
		TaskID:    "KW-LIVE",
		Issued:    issued,
		Mode:      "implementing",
		Model:     task.Model{ID: "gemini-3.8-pro", Label: "Pro"},
		Stage:     string(task.StageAgent),
		Round:     1,
		UpdatedAt: now.Add(-35 * time.Second),
	}
	bodyAgentIdle := f.get(t, "/"+testKey+"/record/KW-LIVE").Body.String()
	if strings.Contains(bodyAgentIdle, `<table class="runs">`) {
		t.Fatalf("Round 1 agent without activity unexpectedly rendered Runs table:\n%s", bodyAgentIdle)
	}

	// 1b. Round 1 inside agent once usage/tokens arrive: overlaid consistently onto /record matching /left.
	prog = RunProgress{
		TaskID:      "KW-LIVE",
		Issued:      issued,
		Mode:        "implementing",
		Model:       task.Model{ID: "gemini-3.8-pro", Label: "Pro"},
		Stage:       string(task.StageAgent),
		Round:       1,
		TotalTokens: 400,
		Usage:       task.Usage{Input: 300, Output: 100},
		RoundTokens: 400,
		RoundUsage:  task.Usage{Input: 300, Output: 100},
		UpdatedAt:   now.Add(-30 * time.Second),
	}
	bodyAgent := f.get(t, "/"+testKey+"/record/KW-LIVE").Body.String()
	for _, want := range []string{
		`<tr class="round-active">`,
		`<span class="state running">running (agent)</span>`,
		`gemini-3.8-pro`,
		`400 tokens`,
		`<td class="num">300</td>`,
		`<td class="num">100</td>`,
	} {
		if !strings.Contains(bodyAgent, want) {
			t.Errorf("Round 1 agent overlay /record missing %q:\n%s", want, bodyAgent)
		}
	}

	// 2. Round 1 leaves agent -> enters checks: Runs row and DisplayTokens appear immediately without mutating f.recs.
	prog = RunProgress{
		TaskID:       "KW-LIVE",
		Issued:       issued,
		Mode:         "implementing",
		Model:        task.Model{ID: "gemini-3.8-pro", Label: "Pro"},
		Stage:        string(task.StageChecks),
		Round:        1,
		TotalTokens:  1200,
		Usage:        task.Usage{Input: 1000, Output: 200, CacheRead: 4000},
		AgentSeconds: 20,
		UpdatedAt:    now.Add(-15 * time.Second),
	}
	bodyChecks := f.get(t, "/"+testKey+"/record/KW-LIVE").Body.String()
	for _, want := range []string{
		`<tr class="round-active">`,
		`<span class="state running">running (checks)</span>`,
		`gemini-3.8-pro`,
		`1,200 tokens`,
		`1,000`,
	} {
		if !strings.Contains(bodyChecks, want) {
			t.Errorf("checks overlay /record missing %q:\n%s", want, bodyChecks)
		}
	}
	if len(f.recs[0].Runs) != 0 {
		t.Fatalf("overlay mutated underlying record Runs slice: %+v", f.recs[0].Runs)
	}

	// 3. Round 2 in agent with 1 completed round + live streaming usage matches /left's cumulative run usage.
	prog = RunProgress{
		TaskID:        "KW-LIVE",
		Issued:        issued,
		Stage:         string(task.StageAgent),
		Round:         2,
		Model:         task.Model{ID: "gemini-3.8-pro"},
		TotalTokens:   1900,
		MaxTokens:     7_500_000,
		Usage:         task.Usage{Input: 1500, Output: 400},
		RoundTokens:   700,
		RoundUsage:    task.Usage{Input: 500, Output: 200},
		LastStepUsage: &task.Usage{Input: 200, Output: 80},
		Rounds:        []RoundSummary{{N: 1, AgentSeconds: 20, Tokens: 1200, Usage: task.Usage{Input: 1000, Output: 200}}},
		UpdatedAt:     now.Add(-5 * time.Second),
	}
	bodyR2Agent := f.get(t, "/"+testKey+"/record/KW-LIVE").Body.String()
	for _, want := range []string{
		`<span class="state running">running (agent)</span>`,
		`1,900 tokens`,
		`<td class="num">1,500</td>`,
		`<td class="num">400</td>`,
	} {
		if !strings.Contains(bodyR2Agent, want) {
			t.Errorf("Round 2 agent overlay /record missing %q:\n%s", want, bodyR2Agent)
		}
	}
	bodyR2Left := f.get(t, "/"+testKey+"/record/KW-LIVE/left").Body.String()
	for _, want := range []string{
		`1,900 / 7,500,000`,
		`In 1,500 · Out 400 · Cache 0`,
		`<dt>Round tokens</dt><dd class="num">In 500 · Out 200 · Cache 0</dd>`,
		`<dt>Last step</dt><dd class="num">In 200 · Out 80 · Cache 0</dd>`,
	} {
		if !strings.Contains(bodyR2Left, want) {
			t.Errorf("Round 2 agent /left missing %q:\n%s", want, bodyR2Left)
		}
	}

	// 4. Waiting record with only an InProgress run cannot Continue (HasWorkerRun skips InProgress).
	waitRec := record("KW-WAIT-IP", store.Waiting, "Waiting with in-progress only", "stopped")
	waitRec.Runs = []store.Run{{TaskID: "KW-WAIT-IP", Issued: issued, InProgress: true, Outcome: "running (checks)"}}
	waitRow := Row{Record: waitRec, Continuable: true}
	if waitRow.HasWorkerRun() || waitRow.Can("continue") {
		t.Fatalf("InProgress run satisfied HasWorkerRun/Can(continue): %+v", waitRow)
	}

	// 5. Finalized run settles cleanly without round-active.
	f.page.Progress = nil
	f.snap = queue.Snapshot{}
	f.recs[0].State = store.Published
	f.recs[0].UpsertRun(store.Run{
		TaskID:     "KW-LIVE",
		Issued:     issued,
		FinishedAt: now.Add(-2 * time.Second),
		InProgress: false,
		Outcome:    string(task.ReadyForPR),
		Stage:      "run",
		Model:      task.Model{ID: "gemini-3.8-pro", Label: "Pro"},
		Rounds:     2,
		Tokens:     2400,
		Usage:      task.Usage{Input: 1900, Output: 500},
		Reviews:    1,
	})
	bodyDone := f.get(t, "/"+testKey+"/record/KW-LIVE").Body.String()
	if strings.Contains(bodyDone, `class="round-active"`) || !strings.Contains(bodyDone, `ready_for_pr`) || !strings.Contains(bodyDone, `2,400 tokens`) {
		t.Errorf("settled /record body unexpected:\n%s", bodyDone)
	}

	// 6. Edge guards and round-sum / budget-model / Fixing fallbacks in overlayLiveRun.
	baseRow := Row{
		Record: store.Record{
			ID: "KW-FIX", State: store.Fixing,
			Task: task.Task{ID: "KW-FIX-r1", Kind: task.KindResolve, Issued: issued, Budget: task.Budget{Model: "gemini-3.8-pro"}},
		},
		Now: now,
	}
	emptyIDRow := Row{Now: now}
	overlayLiveRun(&emptyIDRow, RunProgress{Stage: string(task.StageChecks)})
	if len(emptyIDRow.Runs) != 0 {
		t.Fatalf("empty task ID overlaid: %+v", emptyIDRow.Runs)
	}
	for _, bad := range []RunProgress{
		{TaskID: "OTHER", Stage: string(task.StageChecks), UpdatedAt: now},
		{TaskID: "KW-FIX-r1", Issued: issued.Add(-time.Minute), Stage: string(task.StageChecks), UpdatedAt: now},
		{TaskID: "KW-FIX-r1", StartedAt: issued.Add(-time.Minute), Stage: string(task.StageChecks), UpdatedAt: now},
		{TaskID: "KW-FIX-r1", Issued: issued, Stage: string(task.StageChecks), UpdatedAt: now.Add(2 * time.Hour)},
		{TaskID: "KW-FIX-r1", Issued: issued, Stage: string(task.StageCloning), UpdatedAt: now},
	} {
		rCopy := baseRow
		overlayLiveRun(&rCopy, bad)
		if len(rCopy.Runs) != 0 {
			t.Fatalf("invalid live progress overlaid %+v: %+v", bad, rCopy.Runs)
		}
	}
	rFallback := baseRow
	rFallback.Task.Issued = time.Time{}
	overlayLiveRun(&rFallback, RunProgress{
		Stage: string(task.StageChecks), StartedAt: issued, Round: 1, AgentSeconds: -5,
		Mode: strings.Repeat("m", 60),
		Rounds: []RoundSummary{{
			N: 1, AgentSeconds: 10, Usage: task.Usage{Input: 700, Output: 100},
			Checks: []LeftCheck{{Name: "test", Took: 3 * time.Second}}, Review: &LeftReview{Seconds: 5},
		}},
	})
	if len(rFallback.Runs) != 1 || rFallback.Runs[0].Stage != "fix" || rFallback.Runs[0].Model.ID != "gemini-3.8-pro" || rFallback.Runs[0].Tokens != 800 || rFallback.Runs[0].AgentSeconds != 10 || rFallback.Runs[0].CheckSeconds != 3 || rFallback.Runs[0].ReviewSeconds != 5 {
		t.Fatalf("overlayLiveRun fallback mismatch: %+v", rFallback.Runs)
	}
	rEmptyStage := baseRow
	overlayLiveRun(&rEmptyStage, RunProgress{
		TaskID: "KW-FIX-r1", Issued: issued, Stage: "",
		Rounds: []RoundSummary{{N: 1, Tokens: 300, Usage: task.Usage{Input: 250, Output: 50}}},
	})
	if len(rEmptyStage.Runs) != 1 || rEmptyStage.Runs[0].Outcome != "running (agent)" {
		t.Fatalf("overlayLiveRun empty stage mismatch: %+v", rEmptyStage.Runs)
	}

	// 7. Live projection on /record must not evict retained pass history on /left when len(Runs) == store.MaxRuns.
	fullRec := record("KW-FULL", store.Queued, "Full history record", "queued")
	fullRec.Task = task.Task{ID: "KW-FULL", Kind: task.KindNew, Issued: now.Add(-30 * time.Second), Budget: task.Budget{MaxTokens: 100_000}}
	for i := range store.MaxRuns {
		fullRec.AddRun(store.Run{
			TaskID:     fmt.Sprintf("KW-FULL-p%d", i+1),
			Issued:     now.Add(-time.Duration(store.MaxRuns-i+1) * time.Minute),
			FinishedAt: now.Add(-time.Duration(store.MaxRuns-i) * time.Minute),
			Outcome:    string(task.Failed),
			Mode:       fmt.Sprintf("hist-mode-%d", i+1),
			Rounds:     1,
			Usage:      task.Usage{Input: 100, Output: 50},
		})
	}
	fFull := newFixture()
	fFull.recs = []store.Record{fullRec}
	fFull.snap = queue.Snapshot{Claimed: []queue.Entry{{TaskID: "kw-full"}}}
	fFull.page.Progress = func(string) (RunProgress, bool, error) {
		return RunProgress{
			TaskID:      "KW-FULL",
			Issued:      fullRec.Task.Issued,
			Stage:       string(task.StageChecks),
			Round:       1,
			Mode:        "continue",
			TotalTokens: 400,
			Usage:       task.Usage{Input: 300, Output: 100},
			StartedAt:   fullRec.Task.Issued,
			UpdatedAt:   now.Add(-5 * time.Second),
		}, true, nil
	}
	leftBody := fFull.get(t, "/"+testKey+"/record/KW-FULL/left").Body.String()
	if !strings.Contains(leftBody, "hist-mode-1") || !strings.Contains(leftBody, "21 passes") || !strings.Contains(leftBody, "Pass 21") {
		t.Errorf("/left evicted oldest retained pass history when live progress was projected:\n%s", leftBody)
	}
	recFullBody := fFull.get(t, "/"+testKey+"/record/KW-FULL").Body.String()
	if !strings.Contains(recFullBody, `class="round-active"`) {
		t.Errorf("/record missing live overlay row on MaxRuns record:\n%s", recFullBody)
	}

	// 8. Legacy record Tokens are preserved when the first structured live checkpoint appears,
	// without double-counting Tokens on records whose usage is already represented in Total.
	legacyRow := Row{
		Record: store.Record{
			ID:     "KW-LEGACY",
			State:  store.Queued,
			Tokens: 900,
			Task:   task.Task{ID: "KW-LEGACY", Kind: task.KindNew, Issued: issued, Budget: task.Budget{MaxTokens: 100_000}},
		},
		Now: now,
	}
	if legacyRow.DisplayTokens() != 900 {
		t.Fatalf("legacy DisplayTokens before overlay = %d, want 900", legacyRow.DisplayTokens())
	}
	overlayLiveRun(&legacyRow, RunProgress{
		TaskID:      "KW-LEGACY",
		Issued:      issued,
		Stage:       string(task.StageChecks),
		Round:       1,
		TotalTokens: 100,
		Usage:       task.Usage{Input: 80, Output: 20},
		UpdatedAt:   now.Add(-2 * time.Second),
	})
	if legacyRow.DisplayTokens() != 1000 {
		t.Fatalf("legacy DisplayTokens after first structured checkpoint = %d, want 1000", legacyRow.DisplayTokens())
	}
	modernRow := Row{
		Record: store.Record{
			ID:     "KW-MODERN",
			State:  store.Queued,
			Tokens: 900,
			Total:  store.Total{Runs: 1, Usage: task.Usage{Input: 700, Output: 200}},
			Task:   task.Task{ID: "KW-MODERN", Kind: task.KindNew, Issued: issued, Budget: task.Budget{MaxTokens: 100_000}},
		},
		Now: now,
	}
	overlayLiveRun(&modernRow, RunProgress{
		TaskID:      "KW-MODERN",
		Issued:      issued,
		Stage:       string(task.StageChecks),
		Round:       1,
		TotalTokens: 100,
		Usage:       task.Usage{Input: 80, Output: 20},
		UpdatedAt:   now.Add(-2 * time.Second),
	})
	if modernRow.DisplayTokens() != 1000 {
		t.Fatalf("modern DisplayTokens double-counted row.Tokens = %d, want 1000", modernRow.DisplayTokens())
	}

	// 9. Combined Input + Output in live overlay is bounded by 2*Budget.Tokens while preserving valid breakdowns and separate CacheRead cap.
	capRow := Row{
		Record: store.Record{
			ID:    "KW-CAP",
			State: store.Queued,
			Task:  task.Task{ID: "KW-CAP", Kind: task.KindNew, Issued: issued, Budget: task.Budget{MaxTokens: 100_000}},
		},
		Now: now,
	}
	overlayLiveRun(&capRow, RunProgress{
		TaskID:      "KW-CAP",
		Issued:      issued,
		Stage:       string(task.StageChecks),
		Round:       1,
		TotalTokens: 400_000,
		Usage:       task.Usage{Input: 200_000, Output: 200_000, CacheRead: 5_000_000},
		UpdatedAt:   now.Add(-2 * time.Second),
	})
	if len(capRow.Runs) != 1 || capRow.Runs[0].Tokens != 200_000 || capRow.Runs[0].Usage.Input+capRow.Runs[0].Usage.Output != 200_000 || capRow.DisplayTokens() != 200_000 || capRow.Runs[0].Usage.CacheRead != 5_000_000 {
		t.Fatalf("combined Input+Output cap failed: runs=%+v displayTokens=%d", capRow.Runs, capRow.DisplayTokens())
	}
	validCapRow := Row{
		Record: store.Record{
			ID:    "KW-CAP-OK",
			State: store.Queued,
			Task:  task.Task{ID: "KW-CAP-OK", Kind: task.KindNew, Issued: issued, Budget: task.Budget{MaxTokens: 100_000}},
		},
		Now: now,
	}
	overlayLiveRun(&validCapRow, RunProgress{
		TaskID:      "KW-CAP-OK",
		Issued:      issued,
		Stage:       string(task.StageChecks),
		Round:       1,
		TotalTokens: 200_000,
		Usage:       task.Usage{Input: 120_000, Output: 80_000, CacheRead: 1_000_000},
		UpdatedAt:   now.Add(-2 * time.Second),
	})
	if len(validCapRow.Runs) != 1 || validCapRow.Runs[0].Usage.Input != 120_000 || validCapRow.Runs[0].Usage.Output != 80_000 || validCapRow.DisplayTokens() != 200_000 || validCapRow.Runs[0].Usage.CacheRead != 1_000_000 {
		t.Fatalf("valid breakdown within cap altered: runs=%+v displayTokens=%d", validCapRow.Runs, validCapRow.DisplayTokens())
	}

	// 10. Additional overlayLiveRun branches: already-finalized matching run is ignored,
	// existing InProgress checkpoint delta + priorRunsStructured + token-only live checkpoint,
	// and postAgent duration fallback with nonzero Usage.
	finalizedRow := Row{
		Record: store.Record{
			ID:     "KW-FIN",
			State:  store.Queued,
			Tokens: 500,
			Runs: []store.Run{
				{TaskID: "KW-FIN", Issued: issued, InProgress: false, Outcome: string(task.ReadyForPR), Tokens: 500},
			},
			Task: task.Task{ID: "KW-FIN", Kind: task.KindNew, Issued: issued, Budget: task.Budget{MaxTokens: 100_000}},
		},
		Now: now,
	}
	overlayLiveRun(&finalizedRow, RunProgress{
		TaskID:      "KW-FIN",
		Issued:      issued,
		Stage:       string(task.StageChecks),
		Round:       1,
		TotalTokens: 900,
		Usage:       task.Usage{Input: 700, Output: 200},
		UpdatedAt:   now.Add(-2 * time.Second),
	})
	if finalizedRow.DisplayTokens() != 500 || finalizedRow.Runs[0].InProgress {
		t.Fatalf("overlayLiveRun mutated finalized run: runs=%+v displayTokens=%d", finalizedRow.Runs, finalizedRow.DisplayTokens())
	}

	structuredRunsOnlyRow := Row{
		Record: store.Record{
			ID:    "KW-RUNS-ONLY",
			State: store.Queued,
			Runs: []store.Run{
				{TaskID: "KW-RUNS-ONLY", Issued: issued.Add(-time.Hour), Outcome: string(task.Failed), Usage: task.Usage{Input: 600, Output: 100}},
				{TaskID: "KW-RUNS-ONLY", Issued: issued, InProgress: true, Outcome: "running (checks)", Tokens: 50},
			},
			Task: task.Task{ID: "KW-RUNS-ONLY", Kind: task.KindNew, Issued: issued, Budget: task.Budget{MaxTokens: 100_000}},
		},
		Now: now,
	}
	overlayLiveRun(&structuredRunsOnlyRow, RunProgress{
		TaskID:       "KW-RUNS-ONLY",
		Issued:       issued,
		Stage:        string(task.StageReview),
		Round:        1,
		TotalTokens:  200,
		Usage:        task.Usage{Input: 150, Output: 50},
		CheckSeconds: 4,
		Rounds:       []RoundSummary{{N: 1, AgentSeconds: 25, Review: &LeftReview{Seconds: 9}}},
		UpdatedAt:    now.Add(-2 * time.Second),
	})
	if structuredRunsOnlyRow.DisplayTokens() != 900 || structuredRunsOnlyRow.Runs[1].AgentSeconds != 25 || structuredRunsOnlyRow.Runs[1].CheckSeconds != 4 || structuredRunsOnlyRow.Runs[1].ReviewSeconds != 9 {
		t.Fatalf("structuredRunsOnlyRow overlay = runs:%+v displayTokens:%d", structuredRunsOnlyRow.Runs, structuredRunsOnlyRow.DisplayTokens())
	}

	tokenOnlyLiveRow := Row{
		Record: store.Record{
			ID:     "KW-TOK-ONLY",
			State:  store.Queued,
			Tokens: 900,
			Runs: []store.Run{
				{TaskID: "KW-TOK-ONLY", Issued: issued, InProgress: true, Outcome: "running (checks)", Tokens: 40},
			},
			Task: task.Task{ID: "KW-TOK-ONLY", Kind: task.KindNew, Issued: issued, Budget: task.Budget{MaxTokens: 100_000}},
		},
		Now: now,
	}
	overlayLiveRun(&tokenOnlyLiveRow, RunProgress{
		TaskID:      "KW-TOK-ONLY",
		Issued:      issued,
		Stage:       string(task.StageChecks),
		Round:       1,
		TotalTokens: 140,
		UpdatedAt:   now.Add(-2 * time.Second),
	})
	if tokenOnlyLiveRow.DisplayTokens() != 1000 {
		t.Fatalf("tokenOnlyLiveRow DisplayTokens = %d, want 1000", tokenOnlyLiveRow.DisplayTokens())
	}

	// 11. Mixed structured totals + token-only live progress (with and without an existing
	// InProgress checkpoint) count unattributed live tokens without double-counting structured totals.
	mixedStructuredTotalRow := Row{
		Record: store.Record{
			ID:     "KW-MIXED-TOTAL",
			State:  store.Queued,
			Tokens: 900,
			Total:  store.Total{Runs: 1, Usage: task.Usage{Input: 700, Output: 200}},
			Task:   task.Task{ID: "KW-MIXED-TOTAL", Kind: task.KindNew, Issued: issued, Budget: task.Budget{MaxTokens: 100_000}},
		},
		Now: now,
	}
	overlayLiveRun(&mixedStructuredTotalRow, RunProgress{
		TaskID:      "KW-MIXED-TOTAL",
		Issued:      issued,
		Stage:       string(task.StageChecks),
		Round:       1,
		TotalTokens: 100,
		UpdatedAt:   now.Add(-2 * time.Second),
	})
	if mixedStructuredTotalRow.DisplayTokens() != 1000 {
		t.Fatalf("mixedStructuredTotalRow DisplayTokens = %d, want 1000", mixedStructuredTotalRow.DisplayTokens())
	}

	mixedCheckpointedLegacyRow := Row{
		Record: store.Record{
			ID:     "KW-MIXED-CP-LEG",
			State:  store.Queued,
			Tokens: 940,
			Total:  store.Total{Runs: 2, Usage: task.Usage{Input: 700, Output: 200}},
			Runs: []store.Run{
				{TaskID: "KW-MIXED-CP-LEG", Issued: issued, InProgress: true, Outcome: "running (checks)", Tokens: 40},
			},
			Task: task.Task{ID: "KW-MIXED-CP-LEG", Kind: task.KindNew, Issued: issued, Budget: task.Budget{MaxTokens: 100_000}},
		},
		Now: now,
	}
	overlayLiveRun(&mixedCheckpointedLegacyRow, RunProgress{
		TaskID:      "KW-MIXED-CP-LEG",
		Issued:      issued,
		Stage:       string(task.StageChecks),
		Round:       1,
		TotalTokens: 100,
		UpdatedAt:   now.Add(-2 * time.Second),
	})
	if mixedCheckpointedLegacyRow.DisplayTokens() != 1000 {
		t.Fatalf("mixedCheckpointedLegacyRow DisplayTokens = %d, want 1000", mixedCheckpointedLegacyRow.DisplayTokens())
	}

	mixedCheckpointedStructRow := Row{
		Record: store.Record{
			ID:     "KW-MIXED-CP-STRUCT",
			State:  store.Queued,
			Tokens: 900,
			Total:  store.Total{Runs: 2, Usage: task.Usage{Input: 700, Output: 200}},
			Runs: []store.Run{
				{TaskID: "KW-MIXED-CP-STRUCT", Issued: issued, InProgress: true, Outcome: "running (checks)", Tokens: 40, Usage: task.Usage{Input: 30, Output: 10}},
			},
			Task: task.Task{ID: "KW-MIXED-CP-STRUCT", Kind: task.KindNew, Issued: issued, Budget: task.Budget{MaxTokens: 100_000}},
		},
		Now: now,
	}
	overlayLiveRun(&mixedCheckpointedStructRow, RunProgress{
		TaskID:      "KW-MIXED-CP-STRUCT",
		Issued:      issued,
		Stage:       string(task.StageChecks),
		Round:       1,
		TotalTokens: 100,
		UpdatedAt:   now.Add(-2 * time.Second),
	})
	if mixedCheckpointedStructRow.DisplayTokens() != 960 {
		t.Fatalf("mixedCheckpointedStructRow DisplayTokens = %d, want 960", mixedCheckpointedStructRow.DisplayTokens())
	}

	structuredRunsLegacyLiveRow := Row{
		Record: store.Record{
			ID:    "KW-RUNS-LEG-LIVE",
			State: store.Queued,
			Runs: []store.Run{
				{TaskID: "KW-RUNS-LEG-LIVE", Issued: issued.Add(-time.Hour), Outcome: string(task.Failed), Usage: task.Usage{Input: 600, Output: 100}},
				{TaskID: "KW-RUNS-LEG-LIVE", Issued: issued, InProgress: true, Outcome: "running (checks)", Tokens: 40},
			},
			Task: task.Task{ID: "KW-RUNS-LEG-LIVE", Kind: task.KindNew, Issued: issued, Budget: task.Budget{MaxTokens: 100_000}},
		},
		Now: now,
	}
	overlayLiveRun(&structuredRunsLegacyLiveRow, RunProgress{
		TaskID:      "KW-RUNS-LEG-LIVE",
		Issued:      issued,
		Stage:       string(task.StageChecks),
		Round:       1,
		TotalTokens: 140,
		UpdatedAt:   now.Add(-2 * time.Second),
	})
	if structuredRunsLegacyLiveRow.DisplayTokens() != 840 {
		t.Fatalf("structuredRunsLegacyLiveRow DisplayTokens = %d, want 840", structuredRunsLegacyLiveRow.DisplayTokens())
	}
}
