package page

import (
	"errors"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

func TestFoundAndTriagedCancelAndModelSlotStatus(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		state store.State
		kind  task.Kind
		want  bool
	}{
		{store.Found, "", true},
		{store.Triaged, "", true},
		{store.Queued, task.KindNew, true},
		{store.Fixing, task.KindResolve, true},
		{store.Planned, "", false},
		{store.Approval, "", false},
		{store.Waiting, "", false},
		{store.Verified, "", false},
		{store.Published, "", false},
		{store.Merged, "", false},
		{store.Closed, "", false},
		{store.Dropped, "", false},
	} {
		rec := record("KW-1", c.state, "Title", "why")
		rec.Task.Kind = c.kind
		if got := (Row{Record: rec}).Can(ActionPauseRecord); got != c.want {
			t.Errorf("Can(pause-record) for %s (%s) = %v, want %v", c.state, c.kind, got, c.want)
		}
	}

	f := newFixture()
	handoffRec := record("KW-1", store.Found, "Handoff between stages", "found")
	waitingRec := record("KW-2", store.Triaged, "Waiting for slot", "triaged")
	liveRec := record("KW-3", store.Triaged, "Active planner progress", "triaged")
	f.recs = []store.Record{handoffRec, waitingRec, liveRec}
	f.page.ModelWaiting = func(id string) bool { return id == "KW-2" || id == "KW-3" }
	f.page.PlanProgress = func(id string) (PlanProgress, bool, error) {
		if id == "KW-3" {
			return PlanProgress{RecordID: "KW-3", Stage: "planning", StartedAt: now}, true, nil
		}
		return PlanProgress{}, false, nil
	}

	rowOf := func(body, id string) string {
		t.Helper()
		idx := strings.Index(body, "/record/"+id+`"`)
		if idx < 0 {
			t.Fatalf("%s link missing:\n%s", id, body)
		}
		start := strings.LastIndex(body[:idx], `<li class="row">`)
		end := strings.Index(body[idx:], "</li>")
		if start < 0 || end < 0 {
			t.Fatalf("%s row bounds missing:\n%s", id, body)
		}
		return body[start : idx+end]
	}

	body := f.get(t, "/"+testKey+"/").Body.String()
	activeRow := rowOf(body, "KW-1")
	if !strings.Contains(activeRow, "in progress") || !strings.Contains(activeRow, `<span class="glyph found spinning"`) || !strings.Contains(activeRow, `<span class="state found">found</span>`) || strings.Contains(activeRow, ">triaging<") || !strings.Contains(activeRow, `action="/`+testKey+`/pause-record"`) || !strings.Contains(activeRow, ">Pause</button>") || !strings.Contains(activeRow, `action="/`+testKey+`/cancel"`) || !strings.Contains(activeRow, ">Cancel</button>") {
		t.Fatalf("handoff Found row = %q", activeRow)
	}
	waitingRow := rowOf(body, "KW-2")
	if !strings.Contains(waitingRow, "waiting for model") || !strings.Contains(waitingRow, `<span class="state triaged">triaged</span>`) || strings.Contains(waitingRow, "spinning") || !strings.Contains(waitingRow, `action="/`+testKey+`/pause-record"`) || !strings.Contains(waitingRow, `action="/`+testKey+`/cancel"`) {
		t.Fatalf("waiting Triaged row = %q", waitingRow)
	}
	liveRow := rowOf(body, "KW-3")
	if !strings.Contains(liveRow, `<span class="glyph running spinning"`) || !strings.Contains(liveRow, `<span class="state running">planning</span>`) || strings.Contains(liveRow, "waiting for model") {
		t.Fatalf("live-planning Triaged row = %q", liveRow)
	}

	// Capacity-waiting alone still keeps 5-second data-live="1" active on status, record, and /left.
	f.recs = []store.Record{waitingRec}
	waitStatus := f.get(t, "/"+testKey+"/").Body.String()
	if !strings.Contains(waitStatus, `<main id="content" class="wrap" data-live="1" data-idle-refresh="1">`) {
		t.Errorf("capacity-waiting status page dropped data-live:\n%s", waitStatus)
	}

	recPage := f.get(t, "/"+testKey+"/record/KW-2").Body.String()
	if !strings.Contains(recPage, `<main id="content" class="wrap" data-live="1" data-idle-refresh="1">`) {
		t.Errorf("capacity-waiting record page dropped data-live:\n%s", recPage)
	}
	_, afterLede, ok := strings.Cut(recPage, `<p class="status lede">`)
	recLede, _, ledeOK := strings.Cut(afterLede, "</p>")
	if !ok || !ledeOK || !strings.Contains(recLede, `<span class="muted">waiting for model</span>`) || strings.Contains(recLede, "spinning") {
		t.Errorf("slot-waiting record page = \n%s", recPage)
	}

	waitLeftNoRun := f.get(t, "/"+testKey+"/record/KW-2/left").Body.String()
	if !strings.Contains(waitLeftNoRun, `<main id="content" class="wrap" data-live="1" data-idle-refresh="1">`) {
		t.Errorf("capacity-waiting /left without run dropped data-live:\n%s", waitLeftNoRun)
	}
	waitingRec.Runs = []store.Run{{TaskID: "kw-2-1", FinishedAt: now.Add(-time.Minute), Outcome: "needs_human", Rounds: 1}}
	f.recs = []store.Record{waitingRec}
	f.page.Left = func(string) (RunLeft, error) { return RunLeft{}, nil }
	waitLeftWithRun := f.get(t, "/"+testKey+"/record/KW-2/left").Body.String()
	if !strings.Contains(waitLeftWithRun, `<main id="content" class="wrap" data-live="1" data-idle-refresh="1">`) {
		t.Errorf("capacity-waiting /left with prior run dropped data-live:\n%s", waitLeftWithRun)
	}

	// Nil ModelWaiting spins unpaused Found/Triaged rows during handoffs, while
	// leaving the display badge at found/triaged without live or in-flight work.
	f.page.ModelWaiting = nil
	nilWaitStatus := f.get(t, "/"+testKey+"/").Body.String()
	if !strings.Contains(nilWaitStatus, `<span class="glyph triaged spinning"`) || !strings.Contains(nilWaitStatus, `<span class="state triaged">triaged</span>`) || strings.Contains(nilWaitStatus, ">planning<") || strings.Contains(nilWaitStatus, "waiting for model") {
		t.Errorf("nil ModelWaiting handoff should spin Triaged row without claiming planning:\n%s", nilWaitStatus)
	}
	f.page.ModelWaiting = func(id string) bool { return id == "KW-2" }

	// An in-flight model pool job surfaces planning even without PlanProgress.
	f.page.ModelInFlight = func(id string) bool { return id == "KW-2" }
	inFlightStatus := f.get(t, "/"+testKey+"/").Body.String()
	if !strings.Contains(inFlightStatus, `<span class="glyph running spinning"`) || !strings.Contains(inFlightStatus, `<span class="state running">planning</span>`) || strings.Contains(inFlightStatus, "waiting for model") {
		t.Errorf("ModelInFlight Triaged row should display planning:\n%s", inFlightStatus)
	}
	f.page.ModelInFlight = nil

	// Never spin, never claim active waiting, and drop data-live when paused.
	f.snap.Paused = true
	pausedBody := f.get(t, "/"+testKey+"/").Body.String()
	_, pausedMain, mainOK := strings.Cut(pausedBody, "<main")
	if !mainOK || strings.Contains(pausedBody, `data-live="1"`) || strings.Contains(pausedMain, "spinning") || strings.Contains(pausedMain, "waiting for model") || strings.Contains(pausedMain, "in progress") {
		t.Errorf("paused page spun, showed active model status, or kept data-live:\n%s", pausedBody)
	}
}

func TestLiveWorkerAndPlanningProgressOnStatusRecordAndLeft(t *testing.T) {
	t.Parallel()
	f := newFixture()
	queued := record("KW-10", store.Queued, "Stream progress", "approved by the owner; handed to the worker")
	fixing := record("KW-11", store.Fixing, "Fix PR threads", "handed to the worker, continuing from the last run's patch")
	fixing.PR = 42
	fixing.Task = task.Task{ID: "KW-11-r2"}
	fixing.Runs = []store.Run{{TaskID: "KW-11", FinishedAt: now.Add(-30 * time.Minute), Outcome: "needs_human", Rounds: 2}}
	planning := record("KW-12", store.Found, "Triage ticket", "found")
	planning.Task.ID = ""

	f.recs = []store.Record{queued, fixing, planning}
	f.snap = queue.Snapshot{
		Claimed: []queue.Entry{
			{TaskID: "kw-10", Since: now.Add(-41 * time.Minute), Seen: now},
			{TaskID: "kw-11-r2", Since: now.Add(-10 * time.Minute), Seen: now},
		},
	}

	stepAgent := 264
	stepPlan := 5
	f.page.Progress = func(taskID string) (RunProgress, bool, error) {
		switch taskID {
		case "KW-10":
			return RunProgress{
				TaskID:         "KW-10",
				Repo:           "kodalitywasm",
				SourceDir:      "out",
				StartedAt:      now.Add(-41 * time.Minute),
				UpdatedAt:      now.Add(-73 * time.Second),
				MaxDuration:    3 * time.Hour,
				Round:          4,
				MaxRounds:      5,
				ReviewsUsed:    1,
				CheckFixes:     1,
				MaxCheckFixes:  4,
				TotalTokens:    12000,
				MaxTokens:      100000,
				Usage:          task.Usage{Input: 10000, Output: 2000},
				Stage:          "agent",
				AgentReason:    `fixing check "vet"`,
				StepIndex:      &stepAgent,
				StepTool:       "edit_file",
				StepBreadcrumb: "step 264 edit_file main.go [active]",
				ActiveLog:      "logs/agent-4.steps.log",
				ActiveLogAt:    "/out/KW-10/logs/agent-4.steps.log",
				ActiveTail:     "[+41.0s] step 264 edit_file main.go\n",
				Addressing: []task.ProgressItem{
					{Kind: "blocking", Severity: "major", Where: "main.go:42", Summary: "nil check missing"},
					{Kind: "thread", Where: "README.md:7", Summary: "owner: update flags"},
				},
				Rounds: []RoundSummary{
					{N: 1, AgentSeconds: 30, Tokens: 3000, Checks: []LeftCheck{{Name: "vet", OK: true, Took: 5 * time.Second}}, Verdict: "review clean"},
				},
			}, true, nil
		case "KW-11-r2":
			return RunProgress{
				TaskID:         "KW-11-r2",
				Repo:           "kodalitywasm",
				Resume:         true,
				SourceDir:      "out.stage",
				StartedAt:      now.Add(-10 * time.Minute),
				UpdatedAt:      now.Add(-10 * time.Minute),
				MaxDuration:    3 * time.Hour,
				Round:          5,
				MaxRounds:      6,
				ReviewsUsed:    1,
				TotalTokens:    92000,
				MaxTokens:      100000,
				Usage:          task.Usage{Input: 80000, Output: 12000},
				Stage:          "review",
				ReviewAttempt:  2,
				ReviewCounts:   map[string]int{"major": 1},
				ReviewFindings: []LeftFinding{{Severity: "major", File: "x.go", Line: 9, Title: "nil deref"}},
				ActiveLog:      "logs/review-5.ndjson",
				ActiveTail:     `{"type":"finding","severity":"major"}` + "\n",
			}, true, nil
		}
		return RunProgress{}, false, nil
	}
	f.page.PlanProgress = func(recordID string) (PlanProgress, bool, error) {
		if recordID != "KW-12" {
			return PlanProgress{}, false, nil
		}
		return PlanProgress{
			RecordID:       "KW-12",
			Stage:          "triaging",
			StartedAt:      now.Add(-2 * time.Minute),
			UpdatedAt:      now.Add(-10 * time.Second),
			StepLog:        "kw-12-triage.steps.log",
			StepIndex:      &stepPlan,
			StepTool:       "read_file",
			StepBreadcrumb: "step 5 read_file go.mod",
			Steps:          "[+1.0s] step 5 read_file go.mod\n",
			StepsAt:        "/state/plans/kw-12-triage.steps.log",
		}, true, nil
	}
	f.page.Left = func(taskID string) (RunLeft, error) {
		return RunLeft{
			TaskID:  taskID,
			Outcome: "needs_human",
			Reason:  "prior run ended",
			Rounds: []RoundSummary{
				{N: 1, AgentSeconds: 20, Tokens: 2500, Checks: []LeftCheck{{Name: "test", OK: true, Took: 4 * time.Second}}, Verdict: "continued"},
				{N: 2, AgentSeconds: 45, Tokens: 4500, Review: &LeftReview{Seconds: 15, Clean: false, Blocking: 1, BySeverity: map[string]int{"major": 1}}, Verdict: "budget reached"},
			},
		}, nil
	}

	statusBody := f.get(t, "/"+testKey+"/").Body.String()
	for _, want := range []string{
		`id="content" class="wrap" data-live="1"`,
		"round 4 · agent step 264 edit_file",
		"1m 13s · 41m/3h",
		`fixing check &#34;vet&#34;`,
		"round 5 · review #2",
		"10m/3h · continue",
		"triaging · step 5 read_file",
		`/record/KW-10/left`,
	} {
		if !strings.Contains(statusBody, want) {
			t.Errorf("status missing %q:\n%s", want, statusBody)
		}
	}
	if strings.Contains(statusBody, "approved by the owner; handed to the worker") {
		t.Errorf("status still showed static handoff note for active KW-10:\n%s", statusBody)
	}

	recBody := f.get(t, "/"+testKey+"/record/KW-10").Body.String()
	for _, want := range []string{
		"Live progress",
		`/record/KW-10/left`,
		`data-live="1"`,
		`id="live-addressing"`,
		"Addressing in this round",
		"main.go:42",
		"nil check missing",
		"README.md:7",
	} {
		if !strings.Contains(recBody, want) {
			t.Errorf("KW-10 record missing %q:\n%s", want, recBody)
		}
	}

	leftLive := f.get(t, "/"+testKey+"/record/KW-10/left").Body.String()
	if strings.Contains(leftLive, "It has no finished run to show yet.") {
		t.Errorf("KW-10/left showed empty error while active:\n%s", leftLive)
	}
	for _, want := range []string{
		`data-live="1"`,
		"Current progress",
		`<progress class="meter"`,
		"12,000 / 100,000",
		"Rounds (1..N)",
		`id="live-addressing"`,
		"Addressing in this round",
		`<span class="state fail">blocking</span>`,
		"nil check missing",
		"owner: update flags",
		"Active log (logs/agent-4.steps.log)",
		"step 264 edit_file main.go",
	} {
		if !strings.Contains(leftLive, want) {
			t.Errorf("KW-10/left missing %q:\n%s", want, leftLive)
		}
	}
	if strings.Index(leftLive, `id="live-addressing"`) > strings.Index(leftLive, `aria-label="Active log"`) {
		t.Errorf("KW-10/left did not render Addressing above Active log:\n%s", leftLive)
	}

	leftResume := f.get(t, "/"+testKey+"/record/KW-11/left").Body.String()
	if strings.Contains(leftResume, `id="live-addressing"`) {
		t.Errorf("KW-11/left unexpectedly rendered #live-addressing during StageReview:\n%s", leftResume)
	}
	for _, want := range []string{
		"out.stage (Continue)",
		"Continuing from the previous run's saved patch",
		"Streamed CodeRabbit findings",
		"nil deref",
		"gauge high",
		"prior run ended",
		"budget reached",
	} {
		if !strings.Contains(leftResume, want) {
			t.Errorf("KW-11/left missing %q:\n%s", want, leftResume)
		}
	}

	leftPlan := f.get(t, "/"+testKey+"/record/KW-12/left").Body.String()
	for _, want := range []string{"Planning progress", "triaging", "step 5 read_file go.mod"} {
		if !strings.Contains(leftPlan, want) {
			t.Errorf("KW-12/left missing %q:\n%s", want, leftPlan)
		}
	}

	// Read error on live Progress degrades cleanly while still rendering prior Left.
	f.page.Progress = func(string) (RunProgress, bool, error) { return RunProgress{}, false, errors.New("corrupt progress") }
	errLeft := f.get(t, "/"+testKey+"/record/KW-11/left").Body.String()
	if !strings.Contains(errLeft, "Live run progress can&#39;t be read: corrupt progress") || !strings.Contains(errLeft, "prior run ended") {
		t.Errorf("KW-11/left error fallback failed:\n%s", errLeft)
	}

	// Waiting record with stale/remaining progress + paused/ModelWaiting rows + PlanProgress error.
	f.snap = queue.Snapshot{
		Paused:  true,
		Pending: []queue.Entry{{TaskID: "kw-10", Since: now}},
	}
	f.page.Progress = func(taskID string) (RunProgress, bool, error) {
		if taskID == "KW-10" {
			return RunProgress{TaskID: "KW-10", Stage: "cloning", StartedAt: now}, true, nil
		}
		return RunProgress{}, false, nil
	}
	f.page.PlanProgress = func(string) (PlanProgress, bool, error) {
		return PlanProgress{}, false, errors.New("plan broken")
	}
	f.page.ModelWaiting = func(string) bool { return true }
	pausedBody := f.get(t, "/"+testKey+"/").Body.String()
	if !strings.Contains(pausedBody, "waiting 1 in line") && !strings.Contains(pausedBody, "KW-12") {
		t.Errorf("paused status body missing expected rows:\n%s", pausedBody)
	}
	f.snap.Paused = false
	planErrLeft := f.get(t, "/"+testKey+"/record/KW-12/left").Body.String()
	if !strings.Contains(planErrLeft, "Live planning progress can&#39;t be read: plan broken") {
		t.Errorf("KW-12/left plan error missing:\n%s", planErrLeft)
	}
}

func TestLeftProgressHelpersAndEdgeCases(t *testing.T) {
	t.Parallel()
	if got := briefDur(-time.Second); got != "0s" {
		t.Fatalf("briefDur(-1s) = %q", got)
	}
	if got := briefDur(2 * time.Minute); got != "2m" {
		t.Fatalf("briefDur(2m) = %q", got)
	}
	if got := briefDur(3 * time.Hour); got != "3h" {
		t.Fatalf("briefDur(3h) = %q", got)
	}
	if got := briefDur(3*time.Hour + 5*time.Minute); got != "3h 5m" {
		t.Fatalf("briefDur(3h5m) = %q", got)
	}

	if got := gaugeLevel(5, 0); got != "" {
		t.Fatalf("gaugeLevel(cap 0) = %q", got)
	}
	if got := gaugeLevel(75, 100); got != "warn" {
		t.Fatalf("gaugeLevel(75/100) = %q", got)
	}
	if got := gaugeLevel(90, 100); got != "high" {
		t.Fatalf("gaugeLevel(90/100) = %q", got)
	}

	gauges := buildGauges(now, RunProgress{
		StartedAt:  now.Add(time.Minute),
		CheckFixes: 1,
		Usage:      task.Usage{Input: 400, Output: 100},
	})
	if len(gauges) != 3 || gauges[0].HasCap || gauges[1].HasCap || gauges[2].HasCap {
		t.Fatalf("uncapped gauges = %+v", gauges)
	}

	if got := formatChecksSummary(nil); got != "—" {
		t.Fatalf("formatChecksSummary(nil) = %q", got)
	}
	if got := formatChecksSummary([]LeftCheck{{Name: "vet", OK: true, Took: time.Second}, {Name: "test", OK: false}}); !strings.Contains(got, "failed: test") {
		t.Fatalf("formatChecksSummary(failed) = %q", got)
	}

	if got := formatReviewSummary(nil); got != "—" {
		t.Fatalf("formatReviewSummary(nil) = %q", got)
	}
	if got := formatReviewSummary(&LeftReview{Incomplete: "timeout"}); got != "incomplete: timeout" {
		t.Fatalf("formatReviewSummary(incomplete) = %q", got)
	}
	if got := formatReviewSummary(&LeftReview{Clean: true, Seconds: 10}); got != "clean (10s)" {
		t.Fatalf("formatReviewSummary(clean) = %q", got)
	}
	if got := formatReviewSummary(&LeftReview{Clean: true, BySeverity: map[string]int{"minor": 0}}); got != "clean" {
		t.Fatalf("formatReviewSummary(zero map clean) = %q", got)
	}
	if got := formatReviewSummary(&LeftReview{Blocking: 2}); got != "2 blocking" {
		t.Fatalf("formatReviewSummary(blocking) = %q", got)
	}
	if got := formatReviewSummary(&LeftReview{BySeverity: map[string]int{"minor": 1, "high": 2, "zeta": 1, "alpha": 3}}); got != "2 high, 1 minor, 3 alpha, 1 zeta" {
		t.Fatalf("formatReviewSummary(sorted) = %q", got)
	}
	if got := formatSeverityCounts(nil); got != nil {
		t.Fatalf("formatSeverityCounts(nil) = %v", got)
	}

	if got := formatLiveReviewSummary(RunProgress{ReviewFindings: []LeftFinding{{Title: "x"}}}); got != "review: 1 findings" {
		t.Fatalf("formatLiveReviewSummary(findings) = %q", got)
	}
	if got := formatLiveReviewSummary(RunProgress{}); got != "review running" {
		t.Fatalf("formatLiveReviewSummary(running) = %q", got)
	}

	if got := formatRoundTook(RoundSummary{}); got != "—" {
		t.Fatalf("formatRoundTook(zero) = %q", got)
	}
	if got := defaultDash("   "); got != "—" {
		t.Fatalf("defaultDash(spaces) = %q", got)
	}

	rowChecks := activeRoundRow(now, RunProgress{Round: 1, Stage: "checks", CurrentCheck: "vet", CheckIndex: 1, CheckTotal: 2, UpdatedAt: now.Add(time.Minute), AgentReason: ""})
	if rowChecks.Checks != "running vet (1/2)" || rowChecks.Took != "running" || rowChecks.Verdict != "checks" {
		t.Fatalf("activeRoundRow(checks) = %+v", rowChecks)
	}
	rowRate := activeRoundRow(now, RunProgress{Round: 2, Stage: "checks", CurrentCheck: "lint", RateLimitWait: "30s", UpdatedAt: now.Add(-15 * time.Second), StepBreadcrumb: "step 2"})
	if rowRate.Checks != "running lint" || !strings.HasPrefix(rowRate.Review, "rate limit:") || rowRate.Verdict != "step 2" {
		t.Fatalf("activeRoundRow(rate) = %+v", rowRate)
	}
	rowDoneChecks := activeRoundRow(now, RunProgress{Round: 3, Stage: "review", RoundChecks: []LeftCheck{{Name: "test", OK: true, Took: time.Second}}})
	if !strings.Contains(rowDoneChecks.Checks, "1/1 passed") {
		t.Fatalf("activeRoundRow(roundChecks) = %+v", rowDoneChecks)
	}

	lv := buildLiveView(now, RunProgress{StartedAt: now.Add(time.Minute)}, false, 2)
	if lv.Elapsed != "0s" || lv.QueueNote != "waiting 2 in line" || lv.SourceLabel != "out" {
		t.Fatalf("buildLiveView = %+v", lv)
	}
	pv := buildPlanView(now, PlanProgress{StartedAt: now.Add(time.Minute)})
	if pv.Elapsed != "0s" {
		t.Fatalf("buildPlanView = %+v", pv)
	}

	step := 9
	h, b, tl := FormatRunSummary(now, RunProgress{Round: 1, Stage: "checks", CurrentCheck: "vet", CheckIndex: 1, CheckTotal: 2, StartedAt: now.Add(time.Minute)})
	if h != "round 1 · check 1/2 vet" || b != "0s" || tl != "" {
		t.Fatalf("FormatRunSummary(checks numbered) = (%q, %q, %q)", h, b, tl)
	}
	h, b, tl = FormatRunSummary(now, RunProgress{Round: 1, Stage: "checks", CurrentCheck: "lint"})
	if h != "round 1 · check lint" || b != "" || tl != "" {
		t.Fatalf("FormatRunSummary(checks plain) = (%q, %q, %q)", h, b, tl)
	}
	h, _, _ = FormatRunSummary(now, RunProgress{Round: 1, Stage: "checks"})
	if h != "round 1 · checks" {
		t.Fatalf("FormatRunSummary(checks bare) = %q", h)
	}
	h, _, tl = FormatRunSummary(now, RunProgress{Round: 1, Stage: "review", RateLimitWait: "12s"})
	if h != "round 1 · review" || tl != "rate limit: 12s" {
		t.Fatalf("FormatRunSummary(review rate) = (%q, %q)", h, tl)
	}
	h, b, tl = FormatRunSummary(now, RunProgress{Stage: "cloning", StartedAt: now.Add(-10 * time.Second), UpdatedAt: now.Add(time.Minute)})
	if h != "cloning" || !strings.Contains(b, "0s · 10s") || tl != "" {
		t.Fatalf("FormatRunSummary(cloning) = (%q, %q, %q)", h, b, tl)
	}
	if line := FormatRunLine(now, RunProgress{Stage: "agent", StepIndex: &step, AgentReason: "fix", Resume: true, StartedAt: now.Add(-time.Minute)}); !strings.Contains(line, "step 9") || !strings.Contains(line, "continue") {
		t.Fatalf("FormatRunLine = %q", line)
	}
	if ph, pb := FormatPlanSummary(now, PlanProgress{StepTool: "grep_search", StartedAt: now.Add(time.Minute)}); ph != "planning · grep_search" || pb != "0s" {
		t.Fatalf("FormatPlanSummary = (%q, %q)", ph, pb)
	}
	if pl := FormatPlanLine(now, PlanProgress{Stage: "triage"}); pl != "triage" {
		t.Fatalf("FormatPlanLine(no startedAt) = %q", pl)
	}

	if got := ActiveTaskID("KW-1", "", 0, "", false, nil, nil); got != "KW-1" {
		t.Fatalf("ActiveTaskID(queued empty) = %q", got)
	}
	if got := ActiveTaskID("KW-2", "KW-2-r3", 0, "", true, nil, nil); got != "KW-2-r3" {
		t.Fatalf("ActiveTaskID(fixing -r) = %q", got)
	}
	if got := ActiveTaskID("KW-2", "", 7, "Demo", true, []string{"kw-2-r2"}, nil); got != "KW-2-r2" {
		t.Fatalf("ActiveTaskID(fixing pending id-r) = %q", got)
	}
	if got := ActiveTaskID("KW-2", "", 7, "Demo", true, nil, []string{"demo-pr7-r4"}); got != "demo-pr7-r4" {
		t.Fatalf("ActiveTaskID(fixing claimed pr-r) = %q", got)
	}
	if got := ActiveTaskID("KW-2", "OLD", 7, "Demo", true, nil, nil); got != "OLD" {
		t.Fatalf("ActiveTaskID(fixing task fallback) = %q", got)
	}
	if got := ActiveTaskID("KW-2", "", 7, "Demo", true, nil, nil); got != "demo-pr7-r1" {
		t.Fatalf("ActiveTaskID(fixing pr fallback) = %q", got)
	}
	gheRound := task.RoundTaskID("demo", "https://ghe.example.com", "acme", "svc", 7, 3)
	ghRound := task.RoundTaskID("demo", "https://github.com", "acme", "svc", 7, 2)
	if got := activeTaskIDWithDone("KW-2", "", 7, "demo", "https://ghe.example.com/acme/svc/pull/7", true, []string{ghRound, gheRound}, nil, nil); got != gheRound {
		t.Fatalf("activeTaskIDWithDone(scoped GHE) = %q, want %q", got, gheRound)
	}
	if got := activeTaskIDWithDone("KW-2", "", 7, "demo", "https://ghe.example.com/acme/svc/pull/7", true, []string{ghRound}, nil, nil); got != task.RoundTaskID("demo", "https://ghe.example.com", "acme", "svc", 7, 1) {
		t.Fatalf("activeTaskIDWithDone(scoped GHE fallback) = %q", got)
	}
	if got := ActiveTaskID("KW-2", "", 0, "", true, nil, nil); got != "" {
		t.Fatalf("ActiveTaskID(fixing empty) = %q", got)
	}
}

func TestRetryCooldownFormatting(t *testing.T) {
	t.Parallel()
	if got := RetryCooldown(now, time.Time{}); got != "" {
		t.Fatalf("RetryCooldown(zero) = %q, want empty", got)
	}
	if got := RetryCooldown(now, now); got != "" {
		t.Fatalf("RetryCooldown(now) = %q, want empty", got)
	}
	if got := RetryCooldown(now, now.Add(-time.Second)); got != "" {
		t.Fatalf("RetryCooldown(past) = %q, want empty", got)
	}
	if got := RetryCooldown(now, now.Add(200*time.Millisecond)); got != "1s" {
		t.Fatalf("RetryCooldown(200ms) = %q, want 1s", got)
	}
	if got := RetryCooldown(now, now.Add(30*time.Second)); got != "30s" {
		t.Fatalf("RetryCooldown(30s) = %q, want 30s", got)
	}
	if got := RetryCooldown(now, now.Add(2*time.Minute)); got != "2m" {
		t.Fatalf("RetryCooldown(2m) = %q, want 2m", got)
	}
}

func TestPageRendersRetryCooldownOnBoardAndRecord(t *testing.T) {
	t.Parallel()
	f := newFixture()
	queued := record("KW-1", store.Queued, "First retry", "agy exited 1: failed to start conversation")
	queued.Task.Kind = task.KindNew
	queued.RetryAfter = now.Add(30 * time.Second)

	pub := record("KW-2", store.Published, "PR cooldown", "fix failed")
	pub.PR = 7
	pub.RetryAfter = now.Add(2 * time.Minute)

	expired := record("KW-3", store.Queued, "Expired cooldown", "transient")
	expired.Task.Kind = task.KindNew
	expired.RetryAfter = now.Add(-5 * time.Second)

	if !(Row{Record: queued, Now: now}).Can(ActionPauseRecord) || !(Row{Record: queued, Now: now}).Can(ActionCancel) {
		t.Fatal("Queued record in cooldown must remain pausable and cancellable")
	}

	f.recs = []store.Record{queued, pub, expired}
	f.page.Progress = func(id string) (RunProgress, bool, error) {
		if id == "KW-1" || id == "KW-3" {
			t.Errorf("Progress called for %s while retry cooldown has not re-dispatched", id)
		}
		return RunProgress{}, false, nil
	}

	boardRes := f.get(t, "/"+testKey+"/")
	if boardRes.Code != http.StatusOK {
		t.Fatalf("board status = %d", boardRes.Code)
	}
	board := boardRes.Body.String()
	for _, want := range []string{"retrying in 30s", "retrying in 2m", `data-live="1"`} {
		if !strings.Contains(board, want) {
			t.Errorf("board missing %q:\n%s", want, board)
		}
	}

	queuedRes := f.get(t, "/"+testKey+"/record/KW-1")
	if queuedRes.Code != http.StatusOK {
		t.Fatalf("record KW-1 status = %d", queuedRes.Code)
	}
	queuedBody := queuedRes.Body.String()
	for _, want := range []string{"retrying in 30s", "<dt>Next retry</dt>", "Pause", "Cancel"} {
		if !strings.Contains(queuedBody, want) {
			t.Errorf("record KW-1 missing %q:\n%s", want, queuedBody)
		}
	}

	pubRes := f.get(t, "/"+testKey+"/record/KW-2")
	if pubRes.Code != http.StatusOK {
		t.Fatalf("record KW-2 status = %d", pubRes.Code)
	}
	pubBody := pubRes.Body.String()
	for _, want := range []string{"retrying in 2m", "<dt>Next retry</dt>"} {
		if !strings.Contains(pubBody, want) {
			t.Errorf("record KW-2 missing %q:\n%s", want, pubBody)
		}
	}

	expiredRes := f.get(t, "/"+testKey+"/record/KW-3")
	if expiredRes.Code != http.StatusOK {
		t.Fatalf("record KW-3 status = %d", expiredRes.Code)
	}
	expiredBody := expiredRes.Body.String()
	if strings.Contains(expiredBody, "<dt>Next retry</dt>") {
		t.Errorf("expired cooldown record KW-3 still rendered Next retry:\n%s", expiredBody)
	}
	if !strings.Contains(expiredBody, `data-live="1"`) {
		t.Errorf("expired cooldown record KW-3 dropped data-live:\n%s", expiredBody)
	}
}

func TestRetryAfterKeepsLiveRefreshActiveUntilCleared(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		state      store.State
		pr         int
		retryAfter time.Time
		wantLive   bool
	}{
		{name: "queued expired cooldown", state: store.Queued, retryAfter: now.Add(-5 * time.Second), wantLive: true},
		{name: "queued deadline equal now", state: store.Queued, retryAfter: now, wantLive: true},
		{name: "published expired cooldown", state: store.Published, pr: 7, retryAfter: now.Add(-5 * time.Second), wantLive: true},
		{name: "published cleared retry", state: store.Published, pr: 7, wantLive: false},
		{name: "waiting with nonzero retry", state: store.Waiting, pr: 7, retryAfter: now.Add(time.Minute), wantLive: false},
		{name: "dropped with nonzero retry", state: store.Dropped, pr: 7, retryAfter: now.Add(time.Minute), wantLive: false},
		{name: "declined with nonzero retry", state: store.Declined, retryAfter: now.Add(time.Minute), wantLive: false},
	} {
		f := newFixture()
		rec := record("KW-20", tc.state, "Retry refresh", "waiting for pass")
		rec.PR = tc.pr
		rec.RetryAfter = tc.retryAfter
		if tc.state == store.Queued {
			rec.Task.Kind = task.KindNew
		}
		f.recs = []store.Record{rec}

		for _, path := range []string{"/" + testKey + "/", "/" + testKey + "/record/KW-20", "/" + testKey + "/record/KW-20/left"} {
			w := f.get(t, path)
			if w.Code != http.StatusOK {
				t.Fatalf("%s GET %s = %d", tc.name, path, w.Code)
			}
			gotLive := strings.Contains(w.Body.String(), `data-live="1"`)
			if gotLive != tc.wantLive {
				t.Errorf("%s GET %s data-live = %v, want %v", tc.name, path, gotLive, tc.wantLive)
			}
		}
	}
}

func TestDisplayStateAndClassTransitions(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		row       Row
		wantState string
		wantClass string
	}{
		{
			name:      "queued running",
			row:       Row{Record: store.Record{State: store.Queued}, Running: true},
			wantState: "running",
			wantClass: "running",
		},
		{
			name:      "queued live without waiting",
			row:       Row{Record: store.Record{State: store.Queued}, LiveActive: true, Spinning: true},
			wantState: "running",
			wantClass: "running",
		},
		{
			name:      "queued paused unclaimed live snapshot keeps queued",
			row:       Row{Record: store.Record{State: store.Queued}, LiveActive: true},
			wantState: "queued",
			wantClass: "queued",
		},
		{
			name:      "queued paused claimed live snapshot keeps running",
			row:       Row{Record: store.Record{State: store.Queued}, Running: true, LiveActive: true},
			wantState: "running",
			wantClass: "running",
		},
		{
			name:      "queued waiting keeps queued",
			row:       Row{Record: store.Record{State: store.Queued}, LiveActive: true, Waiting: 2},
			wantState: "queued",
			wantClass: "queued",
		},
		{
			name:      "queued idle keeps queued",
			row:       Row{Record: store.Record{State: store.Queued}},
			wantState: "queued",
			wantClass: "queued",
		},
		{
			name:      "fixing running keeps fixing",
			row:       Row{Record: store.Record{State: store.Fixing}, Running: true},
			wantState: "fixing",
			wantClass: "fixing",
		},
		{
			name:      "fixing waiting keeps fixing",
			row:       Row{Record: store.Record{State: store.Fixing}, Waiting: 1},
			wantState: "fixing",
			wantClass: "fixing",
		},
		{
			name:      "found spinning alone keeps found",
			row:       Row{Record: store.Record{State: store.Found}, Spinning: true},
			wantState: "found",
			wantClass: "found",
		},
		{
			name:      "found model active displays triaging",
			row:       Row{Record: store.Record{State: store.Found}, Spinning: true, ModelActive: true},
			wantState: "triaging",
			wantClass: "running",
		},
		{
			name:      "found live active displays triaging",
			row:       Row{Record: store.Record{State: store.Found}, Spinning: true, LiveActive: true},
			wantState: "triaging",
			wantClass: "running",
		},
		{
			name:      "found live planning displays planning",
			row:       Row{Record: store.Record{State: store.Found}, Spinning: true, LiveActive: true, LivePlan: &PlanProgress{Stage: "planning"}},
			wantState: "planning",
			wantClass: "running",
		},
		{
			name: "found live hydrating displays hydrating",
			row: Row{
				Record:     store.Record{State: store.Found},
				Spinning:   true,
				LiveActive: true,
				LivePlan:   &PlanProgress{Stage: "hydrating"},
			},
			wantState: "hydrating",
			wantClass: "running",
		},
		{
			name: "found model active hydrate displays hydrating",
			row: Row{
				Record:      store.Record{State: store.Found},
				Spinning:    true,
				ModelActive: true,
				LivePlan:    &PlanProgress{Stage: "hydrate"},
			},
			wantState: "hydrating",
			wantClass: "running",
		},
		{
			name: "found spinning hydrating without active worker keeps found",
			row: Row{
				Record:   store.Record{State: store.Found},
				Spinning: true,
				LivePlan: &PlanProgress{Stage: "hydrating"},
			},
			wantState: "found",
			wantClass: "found",
		},
		{
			name:      "found model active while waiting keeps found",
			row:       Row{Record: store.Record{State: store.Found}, Spinning: true, ModelActive: true, ModelWaiting: true},
			wantState: "found",
			wantClass: "found",
		},
		{
			name:      "found model waiting keeps found",
			row:       Row{Record: store.Record{State: store.Found}, Spinning: true, ModelWaiting: true},
			wantState: "found",
			wantClass: "found",
		},
		{
			name:      "found paused keeps found",
			row:       Row{Record: store.Record{State: store.Found}},
			wantState: "found",
			wantClass: "found",
		},
		{
			name:      "triaged spinning alone keeps triaged",
			row:       Row{Record: store.Record{State: store.Triaged}, Spinning: true},
			wantState: "triaged",
			wantClass: "triaged",
		},
		{
			name:      "triaged model active displays planning",
			row:       Row{Record: store.Record{State: store.Triaged}, Spinning: true, ModelActive: true},
			wantState: "planning",
			wantClass: "running",
		},
		{
			name:      "triaged live active displays planning",
			row:       Row{Record: store.Record{State: store.Triaged}, Spinning: true, LiveActive: true},
			wantState: "planning",
			wantClass: "running",
		},
		{
			name: "triaged live hydrating displays hydrating",
			row: Row{
				Record:     store.Record{State: store.Triaged},
				Spinning:   true,
				LiveActive: true,
				LivePlan:   &PlanProgress{Stage: "hydrating"},
			},
			wantState: "hydrating",
			wantClass: "running",
		},
		{
			name:      "triaged model waiting keeps triaged",
			row:       Row{Record: store.Record{State: store.Triaged}, Spinning: true, ModelWaiting: true},
			wantState: "triaged",
			wantClass: "triaged",
		},
		{
			name:      "planned stays planned",
			row:       Row{Record: store.Record{State: store.Planned}, Spinning: true},
			wantState: "planned",
			wantClass: "planned",
		},
		{
			name:      "merged stays merged",
			row:       Row{Record: store.Record{State: store.Merged}},
			wantState: "merged",
			wantClass: "merged",
		},
		{
			name:      "published without PRReview stays published",
			row:       Row{Record: store.Record{State: store.Published}},
			wantState: "published",
			wantClass: "published",
		},
		{
			name:      "published draft displays draft",
			row:       Row{Record: store.Record{State: store.Published, PRReview: &store.PRReview{Status: store.ReviewStatusDraft}}},
			wantState: "draft",
			wantClass: "draft",
		},
		{
			name:      "published waiting_for_review displays waiting for review",
			row:       Row{Record: store.Record{State: store.Published, PRReview: &store.PRReview{Status: store.ReviewStatusWaitingForReview}}},
			wantState: "waiting for review",
			wantClass: "waiting-review",
		},
		{
			name:      "published changes_requested displays changes requested",
			row:       Row{Record: store.Record{State: store.Published, PRReview: &store.PRReview{Status: store.ReviewStatusChangesRequested}}},
			wantState: "changes requested",
			wantClass: "changes-requested",
		},
		{
			name:      "published 1 unbacked thread singular",
			row:       Row{Record: store.Record{State: store.Published, PRReview: &store.PRReview{Status: store.ReviewStatusUnbackedThreads, UnbackedThreads: 1}}},
			wantState: "1 unbacked thread",
			wantClass: "unbacked-threads",
		},
		{
			name:      "published multiple unbacked threads plural",
			row:       Row{Record: store.Record{State: store.Published, PRReview: &store.PRReview{Status: store.ReviewStatusUnbackedThreads, UnbackedThreads: 3}}},
			wantState: "3 unbacked threads",
			wantClass: "unbacked-threads",
		},
		{
			name:      "published new_comment displays new comment",
			row:       Row{Record: store.Record{State: store.Published, PRReview: &store.PRReview{Status: store.ReviewStatusNewComment}}},
			wantState: "new comment",
			wantClass: "new-comment",
		},
		{
			name:      "published ready_to_merge displays ready to merge",
			row:       Row{Record: store.Record{State: store.Published, PRReview: &store.PRReview{Status: store.ReviewStatusReadyToMerge}}},
			wantState: "ready to merge",
			wantClass: "ready-to-merge",
		},
		{
			name:      "published unknown PRReview status falls back to published",
			row:       Row{Record: store.Record{State: store.Published, PRReview: &store.PRReview{Status: "unknown"}}},
			wantState: "published",
			wantClass: "published",
		},
		{
			name:      "waiting keeps waiting even when PRReview exists",
			row:       Row{Record: store.Record{State: store.Waiting, PRReview: &store.PRReview{Status: store.ReviewStatusReadyToMerge}}},
			wantState: "waiting",
			wantClass: "waiting",
		},
	} {
		if got := tc.row.DisplayState(); got != tc.wantState {
			t.Errorf("%s: DisplayState() = %q, want %q", tc.name, got, tc.wantState)
		}
		if got := tc.row.DisplayStateClass(); got != tc.wantClass {
			t.Errorf("%s: DisplayStateClass() = %q, want %q", tc.name, got, tc.wantClass)
		}
	}
}

func TestAddressingDetailsRenderOnlyWhenPresentWithDeterministicKeys(t *testing.T) {
	t.Parallel()
	f := newFixture()
	rec := record("KW-40", store.Fixing, "Expandable addressing rows", "fixing PR feedback")
	rec.PR = 40
	f.recs = []store.Record{rec}
	f.snap = queue.Snapshot{Claimed: []queue.Entry{{TaskID: "kw-40-r1", Since: now.Add(-time.Minute), Seen: now}}}
	f.page.Progress = func(taskID string) (RunProgress, bool, error) {
		if taskID != "KW-40-r1" && taskID != "kw-40-r1" {
			return RunProgress{}, false, nil
		}
		return RunProgress{
			TaskID:    "KW-40-r1",
			Stage:     "agent",
			StartedAt: now.Add(-time.Minute),
			UpdatedAt: now,
			Addressing: []task.ProgressItem{
				{Kind: "comment", Where: "jkjamies", Summary: "Short single-line note"},
				{Kind: "comment", Where: "jkjamies", Summary: "Blank detail note", Detail: "   \n\t  "},
				{Kind: "comment", Where: "jkjamies", Summary: "Please address:…", Detail: "Please address:\n1. First item\n2. Second item"},
				{Kind: "comment", Where: "jkjamies", Summary: "Please address:…", Detail: "Please address:\n1. Duplicate key check"},
				{Kind: "blocking", Severity: "major", Where: "pkg/a.go:9", Detail: "Detail without summary"},
			},
		}, true, nil
	}

	discRE := regexp.MustCompile(`data-disclosure="(addr-[^"]+)"`)
	keyFormatRE := regexp.MustCompile(`^addr-[0-9a-f]{16}(?:-[0-9]+)?$`)

	recBody := f.get(t, "/"+testKey+"/record/KW-40").Body.String()
	leftBody := f.get(t, "/"+testKey+"/record/KW-40/left").Body.String()

	var recKeys, leftKeys []string
	for label, body := range map[string]string{"record": recBody, "left": leftBody} {
		if got := strings.Count(body, `<details class="addr-detail"`); got != 3 {
			t.Fatalf("%s addr-detail count = %d, want 3:\n%s", label, got, body)
		}
		for _, want := range []string{
			`<ul class="addr-list">`,
			`<li class="addr-item"><div class="addr-head"><span class="state fail">blocking</span><span class="muted addr-sev">major</span><span class="mono addr-where">pkg/a.go:9</span></div><div class="addr-body"><details class="addr-detail"`,
			`<div class="addr-body">Short single-line note</div>`,
			`<div class="addr-body">Blank detail note</div>`,
			"<summary>Please address:…</summary><pre>Please address:\n1. First item\n2. Second item</pre></details>",
			"<summary>Details</summary><pre>Detail without summary</pre></details>",
		} {
			if !strings.Contains(body, want) {
				t.Errorf("%s missing %q:\n%s", label, want, body)
			}
		}
		matches := discRE.FindAllStringSubmatch(body, -1)
		if len(matches) != 3 {
			t.Fatalf("%s disclosure matches = %v, want 3", label, matches)
		}
		keys := make([]string, 0, len(matches))
		for _, m := range matches {
			if !keyFormatRE.MatchString(m[1]) {
				t.Errorf("%s disclosure key %q failed format check", label, m[1])
			}
			keys = append(keys, m[1])
		}
		if keys[0] == keys[1] || keys[1] != keys[0]+"-2" {
			t.Errorf("%s duplicate items disclosure keys = %v, want distinct -2 suffix", label, keys)
		}
		if label == "record" {
			recKeys = keys
		} else {
			leftKeys = keys
		}
	}
	if strings.Join(recKeys, ",") != strings.Join(leftKeys, ",") {
		t.Errorf("disclosure keys diverged between record (%v) and left (%v)", recKeys, leftKeys)
	}
}
