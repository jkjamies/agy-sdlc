package page

import (
	"fmt"
	"strings"
	"testing"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

func intPtr(v int) *int { return &v }

func stageByID(t *testing.T, wf WorkflowView, id string) WorkflowStage {
	t.Helper()
	for _, st := range wf.Stages {
		if st.ID == id {
			return st
		}
	}
	t.Fatalf("missing stage %q", id)
	return WorkflowStage{}
}

func cycleByID(t *testing.T, wf WorkflowView, id string) WorkflowCycle {
	t.Helper()
	for _, c := range wf.Cycles {
		if c.ID == id {
			return c
		}
	}
	t.Fatalf("missing cycle %q", id)
	return WorkflowCycle{}
}

func moduleByID(t *testing.T, wf WorkflowView, id string) WorkflowModule {
	t.Helper()
	for _, m := range wf.Modules {
		if m.ID == id {
			return m
		}
	}
	t.Fatalf("missing module %q", id)
	return WorkflowModule{}
}

func TestWorkflowDeclarativeTopologyAndLinks(t *testing.T) {
	t.Parallel()
	rec := record("KW-1", store.Merged, "Add graph", "merged PR")
	rec.Plan = "1. Edit page"
	rec.PR, rec.PRURL = 12, "https://github.com/o/r/pull/12"
	rec.History = []store.Event{
		{To: store.Found, Why: "found"},
		{From: store.Found, To: store.Triaged},
		{From: store.Triaged, To: store.Approval},
		{From: store.Approval, To: store.Queued},
		{From: store.Queued, To: store.Published},
		{From: store.Published, To: store.Merged},
	}
	row := Row{
		Record: rec,
		Key:    testKey,
	}
	left := &RunLeft{
		TaskID:  "KW-1",
		Outcome: string(task.ReadyForPR),
		Steps:   "step log",
		Rounds: []RoundSummary{{
			N:      1,
			Checks: []LeftCheck{{Name: "test", OK: true}},
			Review: &LeftReview{
				Clean: true,
				Findings: []LeftFinding{
					{Severity: "minor", File: "a.go", Line: 4, Title: "nit"},
				},
			},
		}},
	}
	wf := BuildWorkflow(row, left)
	if len(wf.Stages) != 10 {
		t.Fatalf("got %d stages, want 10", len(wf.Stages))
	}
	if len(wf.Cycles) != 4 {
		t.Fatalf("cycles = %d, want 4", len(wf.Cycles))
	}
	if got := stageByID(t, wf, "plan").Href; got != "/"+testKey+"/record/KW-1#plan" {
		t.Errorf("plan href = %q", got)
	}
	if got := stageByID(t, wf, "agent").Href; got != "#agent-steps" {
		t.Errorf("agent href = %q", got)
	}
	if got := stageByID(t, wf, "checks").Href; got != "#checks" {
		t.Errorf("checks href = %q", got)
	}
	if got := stageByID(t, wf, "review").Href; got != "#review" {
		t.Errorf("review href = %q", got)
	}
	pr := stageByID(t, wf, "open_pr")
	if pr.Href != "https://github.com/o/r/pull/12" || !pr.External {
		t.Errorf("open_pr link = %q external=%v", pr.Href, pr.External)
	}

	// Unparseable / non-https PR URLs never become links; pruned hides worker anchors.
	row.PRURL = "javascript:alert(1)"
	row.Pruned = true
	pruned := BuildWorkflow(row, left)
	if got := stageByID(t, pruned, "open_pr").Href; got != "" {
		t.Errorf("unsafe PRURL href = %q", got)
	}
	if got := stageByID(t, pruned, "agent").Href; got != "" {
		t.Errorf("pruned agent href = %q", got)
	}

	// Rounds fallback links when only RunLeft.Rounds exist; and #how-ended when sparse.
	row.Pruned = false
	roundsOnly := &RunLeft{Outcome: string(task.ReadyForPR), Rounds: []RoundSummary{{N: 1}}}
	wfRounds := BuildWorkflow(row, roundsOnly)
	for _, id := range []string{"agent", "checks", "review"} {
		if got := stageByID(t, wfRounds, id).Href; got != "#rounds" {
			t.Errorf("%s rounds href = %q", id, got)
		}
	}
	wfEmptyLeft := BuildWorkflow(row, &RunLeft{Outcome: string(task.ReadyForPR)})
	for _, id := range []string{"agent", "checks", "review"} {
		if got := stageByID(t, wfEmptyLeft, id).Href; got != "#how-ended" {
			t.Errorf("%s empty left href = %q", id, got)
		}
	}
}

func TestWorkflowPreWorkerStagesAndReplan(t *testing.T) {
	t.Parallel()
	// 1. Found with no repo, active route pass via LivePlan.
	noRepo := record("KW-1", store.Found, "Needs route", "found")
	noRepo.Ticket.Repo = ""
	noRepo.Ticket.Source = "jira"
	wfRoute := BuildWorkflow(Row{
		Record: noRepo,
		LivePlan: &PlanProgress{
			Stage:     "route",
			StepIndex: intPtr(4),
			StepTool:  "search",
		},
	}, nil)
	if got := stageByID(t, wfRoute, "intake"); got.State != StageDone || got.Caption != "jira" {
		t.Errorf("intake = %+v", got)
	}
	if got := stageByID(t, wfRoute, "route"); got.State != StageActive || got.Icon != "run" || got.Caption != "step 4 · search" {
		t.Errorf("route = %+v", got)
	}
	if got := stageByID(t, wfRoute, "triage"); got.State != StageTodo || got.Icon != "dot" {
		t.Errorf("triage = %+v", got)
	}

	// Idle route vs spinning/model-waiting route & multi-repo route run done -> triage active.
	idleFound := BuildWorkflow(Row{Record: noRepo}, nil)
	if got := stageByID(t, idleFound, "route"); got.State != StageTodo {
		t.Errorf("idle found route = %+v", got)
	}
	waitModel := BuildWorkflow(Row{Record: noRepo, ModelWaiting: true}, nil)
	if got := stageByID(t, waitModel, "route"); got.State != StageActive || got.Caption != "model slot" {
		t.Errorf("model wait route = %+v", got)
	}
	routedDone := noRepo
	routedDone.Ticket.Repo = "kodalitywasm"
	routedDone.Runs = []store.Run{{Stage: "route", Outcome: "routed"}}
	wfTriaging := BuildWorkflow(Row{
		Record:   routedDone,
		Spinning: true,
	}, nil)
	if got := stageByID(t, wfTriaging, "route"); got.State != StageDone || got.Caption != "kodalitywasm" {
		t.Errorf("route done = %+v", got)
	}
	if got := stageByID(t, wfTriaging, "triage"); got.State != StageActive || got.Caption != "triaging" {
		t.Errorf("triage spinning = %+v", got)
	}
	wfTriagePlan := BuildWorkflow(Row{
		Record:   routedDone,
		LivePlan: &PlanProgress{Stage: "triage", StepBreadcrumb: "step 1 · read"},
	}, nil)
	if got := stageByID(t, wfTriagePlan, "route"); got.State != StageDone || got.Caption != "kodalitywasm" {
		t.Errorf("route before live triage = %+v", got)
	}
	if got := stageByID(t, wfTriagePlan, "triage"); got.State != StageActive || got.Caption != "step 1 · read" {
		t.Errorf("live triage after route = %+v", got)
	}
	routeRetry := noRepo
	routeRetry.Runs = []store.Run{{Stage: "route", Outcome: "failed"}}
	wfRouteRetry := BuildWorkflow(Row{
		Record:   routeRetry,
		LivePlan: &PlanProgress{Stage: "route", StepBreadcrumb: "step 2 · pick repo"},
	}, nil)
	if got := stageByID(t, wfRouteRetry, "route"); got.State != StageActive || got.Caption != "step 2 · pick repo" {
		t.Errorf("retrying route live = %+v", got)
	}
	if got := stageByID(t, BuildWorkflow(Row{Record: routeRetry}, nil), "route"); got.State != StageTodo || got.Caption != "pending" {
		t.Errorf("retrying route queued = %+v", got)
	}

	// 2. Single-repo Found skips Route; live triage pass active.
	singleFound := record("KW-2", store.Found, "Single repo", "found")
	singleFound.Ticket.Source = ""
	wfTriageLive := BuildWorkflow(Row{
		Record: singleFound,
		LivePlan: &PlanProgress{
			Stage:          "triage",
			StepBreadcrumb: "step 2 · read_file",
		},
	}, nil)
	if got := stageByID(t, wfTriageLive, "intake").Caption; got != "found" {
		t.Errorf("default intake caption = %q", got)
	}
	if got := stageByID(t, wfTriageLive, "route"); got.State != StageSkipped || got.Icon != "skip" {
		t.Errorf("single-repo route = %+v", got)
	}
	if got := stageByID(t, wfTriageLive, "triage"); got.State != StageActive || got.Caption != "step 2 · read_file" {
		t.Errorf("live triage = %+v", got)
	}

	// 3. Triaged with active PlanProgress and active replan loop (reset earlier attempts ignored).
	triagedReplan := record("KW-3", store.Triaged, "Replanned", "owner asked")
	triagedReplan.Kind = "feature"
	triagedReplan.Risk = "medium"
	triagedReplan.Replans = 2
	triagedReplan.Discussion = []string{"turn 1", "turn 2"}
	triagedReplan.History = []store.Event{
		{From: store.Approval, To: store.Triaged, Why: "replanned"},
		{From: store.Waiting, To: store.Found, Why: "retried by the owner"},
		{From: store.Found, To: store.Triaged},
		{From: store.Triaged, To: store.Approval},
		{From: store.Approval, To: store.Triaged, Why: "replan"},
	}
	wfPlan := BuildWorkflow(Row{
		Record: triagedReplan,
		LivePlan: &PlanProgress{
			Stage:     "plan",
			StepIndex: intPtr(6),
		},
	}, nil)
	if got := stageByID(t, wfPlan, "triage"); got.State != StageDone || got.Caption != "feature · medium" {
		t.Errorf("triage = %+v", got)
	}
	if got := stageByID(t, wfPlan, "plan"); got.State != StageActive || got.Caption != "step 6" {
		t.Errorf("plan = %+v", got)
	}
	if c := cycleByID(t, wfPlan, "replan"); c.State != CycleActive || c.Count != 2 || c.Badge != "replan ×2" {
		t.Errorf("replan active = %+v", c)
	}

	// Cover LivePlan StepTool / fallback captions and Planned spinning.
	for _, pp := range []*PlanProgress{
		{Stage: "plan", StepTool: "rg"},
		{Stage: "custom"},
		{},
	} {
		wf := BuildWorkflow(Row{Record: triagedReplan, LivePlan: pp}, nil)
		if st := stageByID(t, wf, "plan"); st.State != StageActive || st.Caption == "" {
			t.Errorf("plan with pp=%+v -> %+v", pp, st)
		}
	}
	planned := record("KW-3p", store.Planned, "Planned", "checked")
	planned.Plan = "do it"
	if got := stageByID(t, BuildWorkflow(Row{Record: planned, Spinning: true}, nil), "approval"); got.State != StageActive || got.Caption != "checking gate" {
		t.Errorf("planned spinning approval = %+v", got)
	}
	if got := stageByID(t, BuildWorkflow(Row{Record: planned}, nil), "approval"); got.State != StageTodo {
		t.Errorf("planned idle approval = %+v", got)
	}

	// 4. Approval first pass vs replanned settled vs ApprovedLocally vs Auto-approved skip.
	approval := record("KW-4", store.Approval, "Approve", "plan ready")
	approval.Questions = []string{"Q1?", "Q2?"}
	wfApp := BuildWorkflow(Row{Record: approval}, nil)
	if got := stageByID(t, wfApp, "approval"); got.State != StageNeed || got.Icon != "hand" || got.Caption != "2 Q · Approve / Replan" {
		t.Errorf("approval = %+v", got)
	}
	if c := cycleByID(t, wfApp, "replan"); c.State != CycleUnused || c.Badge != "replan 0" {
		t.Errorf("replan unused = %+v", c)
	}

	approval.Questions = []string{"Only Q?"}
	approval.Replans = 1
	approval.History = append(approval.History, store.Event{From: store.Approval, To: store.Triaged})
	wfAppUsed := BuildWorkflow(Row{Record: approval}, nil)
	if c := cycleByID(t, wfAppUsed, "replan"); c.State != CycleUsed || c.Badge != "replan ×1" {
		t.Errorf("replan used = %+v", c)
	}
	if got := stageByID(t, wfAppUsed, "plan").Caption; got != "1 question" {
		t.Errorf("plan 1 question = %q", got)
	}

	approval.ApprovedLocally = true
	if got := stageByID(t, BuildWorkflow(Row{Record: approval}, nil), "approval"); got.State != StageActive || got.Caption != "approved · starting" {
		t.Errorf("approved locally = %+v", got)
	}

	autoApproved := record("KW-5", store.Queued, "Auto approved", "queued")
	autoApproved.History = []store.Event{{To: store.Found}, {From: store.Found, To: store.Triaged}, {From: store.Triaged, To: store.Queued}}
	wfSkipApp := BuildWorkflow(Row{Record: autoApproved}, nil)
	if got := stageByID(t, wfSkipApp, "plan"); got.State != StageSkipped || got.Caption != "no planner" {
		t.Errorf("no planner plan = %+v", got)
	}
	if got := stageByID(t, wfSkipApp, "approval"); got.State != StageSkipped || got.Caption != "auto-approved" {
		t.Errorf("auto-approved = %+v", got)
	}

	// 5. Declined, Waiting/Closed/Dropped at pre-worker stages & replan exhausted.
	declined := record("KW-6", store.Declined, "Not workable", "too vague")
	wfDeclined := BuildWorkflow(Row{Record: declined}, nil)
	if got := stageByID(t, wfDeclined, "triage"); got.State != StageNeed || got.Tone != "fail" || got.Icon != "x" || got.Caption != "declined" {
		t.Errorf("declined triage = %+v", got)
	}

	waitRoute := record("KW-7", store.Waiting, "Unknown repo", "could not pick a repo")
	waitRoute.Ticket.Repo = ""
	waitRoute.Runs = []store.Run{{Stage: "route", Outcome: "needs_repo"}}
	if got := stageByID(t, BuildWorkflow(Row{Record: waitRoute}, nil), "route"); got.State != StageNeed || got.Tone != "need" || got.Caption != "needs repo" {
		t.Errorf("waitRoute = %+v", got)
	}
	waitRoute.State = store.Closed
	waitRoute.Runs[0].Outcome = "failed"
	if got := stageByID(t, BuildWorkflow(Row{Record: waitRoute}, nil), "route"); got.State != StageNeed || got.Tone != "fail" || got.Caption != "closed" {
		t.Errorf("closed route = %+v", got)
	}
	noRouteRun := record("KW-7b", store.Dropped, "Dropped", "dropped")
	noRouteRun.Ticket.Repo = ""
	if got := stageByID(t, BuildWorkflow(Row{Record: noRouteRun}, nil), "route"); got.State != StageNeed || got.Tone != "fail" || got.Caption != "dropped" {
		t.Errorf("dropped route = %+v", got)
	}

	waitTriage := record("KW-8", store.Waiting, "Triage stopped", "triage errored")
	if got := stageByID(t, BuildWorkflow(Row{Record: waitTriage}, nil), "triage"); got.State != StageNeed || got.Caption != "triage failed" {
		t.Errorf("wait triage = %+v", got)
	}

	waitPlan := record("KW-9", store.Waiting, "Plan stopped", "failed while planning")
	waitPlan.Runs = []store.Run{{Stage: "plan", Outcome: "failed"}}
	if got := stageByID(t, BuildWorkflow(Row{Record: waitPlan}, nil), "plan"); got.State != StageNeed || got.Caption != "planning failed" {
		t.Errorf("wait plan = %+v", got)
	}

	waitApproval := record("KW-10", store.Waiting, "Approval replan cap", "replanned 3 times while it waited for approval")
	wfWaitApp := BuildWorkflow(Row{Record: waitApproval}, nil)
	if got := stageByID(t, wfWaitApp, "approval"); got.State != StageNeed || got.Caption != "approval stopped" {
		t.Errorf("wait approval = %+v", got)
	}
	if c := cycleByID(t, wfWaitApp, "replan"); c.State != CycleWarn || c.Badge != "! replan ×1" {
		t.Errorf("replan warn = %+v", c)
	}
}

func TestWorkflowModulesAndStates(t *testing.T) {
	t.Parallel()
	rec := record("KW-MOD-1", store.Approval, "Await signoff", "waiting for approval")
	rec.Plan = "1. Edit"
	wf := BuildWorkflow(Row{Record: rec, Key: testKey}, nil)
	if len(wf.Modules) != 4 {
		t.Fatalf("len(Modules) = %d, want 4", len(wf.Modules))
	}
	wantModules := []struct {
		id    string
		label string
	}{
		{"triage", "planner"},
		{"worker", "worker"},
		{"validator", "validator"},
		{"publisher", "publisher"},
	}
	for i, wm := range wantModules {
		if wf.Modules[i].ID != wm.id || wf.Modules[i].Label != wm.label || wf.Modules[i].State != "" {
			t.Errorf("Modules[%d] = %+v, want {%q %q \"\"}", i, wf.Modules[i], wm.id, wm.label)
		}
	}
	for _, id := range []string{"intake", "approval", "merged"} {
		if st := stageByID(t, wf, id); st.ModuleLabel != "" {
			t.Errorf("standalone stage %s ModuleLabel = %q, want empty", id, st.ModuleLabel)
		}
	}
	for id, wantLabel := range map[string]string{
		"route":   "planner",
		"triage":  "planner",
		"plan":    "planner",
		"agent":   "worker",
		"checks":  "validator",
		"review":  "validator",
		"open_pr": "publisher",
	} {
		if st := stageByID(t, wf, id); st.ModuleLabel != wantLabel {
			t.Errorf("stage %s ModuleLabel = %q, want %q", id, st.ModuleLabel, wantLabel)
		}
	}

	// Active transitions inside triage, worker, validator, and publisher.
	planning := record("KW-MOD-2", store.Triaged, "Plan feature", "planning")
	if got := moduleByID(t, BuildWorkflow(Row{Record: planning, Spinning: true}, nil), "triage").State; got != "active" {
		t.Errorf("planning triage module state = %q, want active", got)
	}

	queued := record("KW-MOD-3", store.Queued, "Run agent", "running")
	queued.History = []store.Event{{From: store.Approval, To: store.Queued}}
	if got := moduleByID(t, BuildWorkflow(Row{Record: queued}, nil), "worker").State; got != "active" {
		t.Errorf("queued worker module state = %q, want active", got)
	}
	checksLive := BuildWorkflow(Row{
		Record:  queued,
		LiveRun: &RunProgress{TaskID: "KW-MOD-3", Stage: string(task.StageChecks), Round: 1},
	}, nil)
	if got := moduleByID(t, checksLive, "validator").State; got != "active" {
		t.Errorf("live checks validator module state = %q, want active", got)
	}
	if got := moduleByID(t, checksLive, "worker").State; got != "" {
		t.Errorf("live checks worker module state = %q, want empty", got)
	}

	published := record("KW-MOD-4", store.Published, "Open PR", "open")
	published.PR = 77
	published.Runs = []store.Run{{TaskID: "KW-MOD-4", Stage: "run", Outcome: string(task.ReadyForPR), Rounds: 1, ReviewStats: task.ReviewStats{CLIReviews: 1}}}
	if got := moduleByID(t, BuildWorkflow(Row{Record: published}, nil), "publisher").State; got != "active" {
		t.Errorf("published publisher module state = %q, want active", got)
	}

	// Failure states propagate "fail", while Tone "need" leaves module outline neutral.
	declined := record("KW-MOD-5", store.Declined, "Declined", "not actionable")
	if got := moduleByID(t, BuildWorkflow(Row{Record: declined}, nil), "triage").State; got != "fail" {
		t.Errorf("declined triage module state = %q, want fail", got)
	}
	routeClosed := record("KW-MOD-6", store.Closed, "Closed before route", "closed")
	routeClosed.Ticket.Repo = ""
	if got := moduleByID(t, BuildWorkflow(Row{Record: routeClosed}, nil), "triage").State; got != "fail" {
		t.Errorf("closed route triage module state = %q, want fail", got)
	}
	routeWait := record("KW-MOD-7", store.Waiting, "Needs repo", "ambiguous repo")
	routeWait.Ticket.Repo = ""
	if got := moduleByID(t, BuildWorkflow(Row{Record: routeWait}, nil), "triage").State; got != "" {
		t.Errorf("waiting route triage module state = %q, want empty", got)
	}
	pubReviewFail := record("KW-MOD-8", store.Published, "Review failed", "fix round failed: coderabbit findings")
	pubReviewFail.PR = 88
	pubReviewFail.Runs = []store.Run{{TaskID: "kodalitywasm-pr88-r1", Stage: "fix", Outcome: string(task.Failed), Rounds: 1}}
	wfRevFail := BuildWorkflow(Row{Record: pubReviewFail}, &RunLeft{
		TaskID:  "kodalitywasm-pr88-r1",
		Outcome: string(task.Failed),
		Rounds:  []RoundSummary{{N: 1, Review: &LeftReview{Blocking: 2}}},
	})
	if got := moduleByID(t, wfRevFail, "validator").State; got != "fail" {
		t.Errorf("review fail validator module state = %q, want fail", got)
	}
	pubAgentFail := record("KW-MOD-9", store.Published, "Agent failed", "fix round failed")
	pubAgentFail.PR = 89
	pubAgentFail.Runs = []store.Run{{TaskID: "kodalitywasm-pr89-r1", Stage: "fix", Outcome: string(task.Failed), Rounds: 1}}
	wfAgentFail := BuildWorkflow(Row{Record: pubAgentFail}, &RunLeft{TaskID: "kodalitywasm-pr89-r1", Outcome: string(task.Failed)})
	if got := moduleByID(t, wfAgentFail, "worker").State; got != "fail" {
		t.Errorf("agent fail worker module state = %q, want fail", got)
	}
}

func TestWorkflowExecutorKindsAndLegend(t *testing.T) {
	t.Parallel()
	// 1. Full LLM-routed ticket with manual approval, CLI review, and PR merge.
	fullRec := record("KW-K1", store.Merged, "Full pipeline", "merged PR")
	fullRec.Plan = "1. Plan"
	fullRec.PR = 42
	fullRec.History = []store.Event{
		{To: store.Found},
		{From: store.Found, To: store.Triaged},
		{From: store.Triaged, To: store.Approval},
		{From: store.Approval, To: store.Queued},
		{From: store.Published, To: store.Merged},
	}
	fullRec.Runs = []store.Run{
		{Stage: "route", Outcome: "routed"},
		{Stage: "plan", Outcome: "planned"},
		{TaskID: "KW-K1", Stage: "run", Outcome: string(task.ReadyForPR), Rounds: 1, ReviewStats: task.ReviewStats{CLIReviews: 1}},
	}
	fullWF := BuildWorkflow(Row{Record: fullRec, Key: testKey}, &RunLeft{
		TaskID:  "KW-K1",
		Outcome: string(task.ReadyForPR),
		Rounds:  []RoundSummary{{N: 1, Checks: []LeftCheck{{Name: "test", OK: true}}, Review: &LeftReview{Clean: true}}},
	})
	wantFullKinds := map[string]StageKind{
		"intake":   KindGo,
		"route":    KindLLM,
		"triage":   KindLLM,
		"plan":     KindLLM,
		"approval": KindHuman,
		"agent":    KindLLM,
		"checks":   KindGo,
		"review":   KindCLI,
		"open_pr":  KindGo,
		"merged":   KindHuman,
	}
	for id, wantKind := range wantFullKinds {
		if got := stageByID(t, fullWF, id); got.Kind != wantKind {
			t.Errorf("full pipeline %s Kind = %q, want %q", id, got.Kind, wantKind)
		}
	}
	wantFullLegend := []WorkflowLegendItem{
		{Kind: KindLLM, Label: "LLM", Count: 4},
		{Kind: KindGo, Label: "Go (0 tok)", Count: 7},
		{Kind: KindCLI, Label: "AI CLI", Count: 1},
		{Kind: KindHuman, Label: "Human", Count: 2},
	}
	if fmt.Sprint(fullWF.Legend) != fmt.Sprint(wantFullLegend) {
		t.Errorf("full pipeline Legend = %+v, want %+v", fullWF.Legend, wantFullLegend)
	}
	fullWithMCP := BuildWorkflow(Row{
		Record:    fullRec,
		Key:       testKey,
		Hydration: HydrationInfo{HasBundle: true, NativeItems: 2, StagedFiles: 1, MCPTools: 2, TotalLinks: 1, HydratedLinks: 1, MCPItems: 1},
	}, &RunLeft{
		TaskID:  "KW-K1",
		Outcome: string(task.ReadyForPR),
		Rounds:  []RoundSummary{{N: 1, Checks: []LeftCheck{{Name: "test", OK: true}}, Review: &LeftReview{Clean: true}}},
	})
	wantMCPLegend := []WorkflowLegendItem{
		{Kind: KindLLM, Label: "LLM", Count: 5},
		{Kind: KindGo, Label: "Go (0 tok)", Count: 6},
		{Kind: KindCLI, Label: "AI CLI", Count: 1},
		{Kind: KindHuman, Label: "Human", Count: 2},
	}
	if fmt.Sprint(fullWithMCP.Legend) != fmt.Sprint(wantMCPLegend) {
		t.Errorf("full pipeline with MCP Legend = %+v, want %+v", fullWithMCP.Legend, wantMCPLegend)
	}

	// 2. Single-repo + auto-approved (approval.skip) + unreviewed (coderabbit_off).
	shortRec := record("KW-K2", store.Merged, "Fast deterministic path", "merged draft PR")
	shortRec.Plan = "1. Edit"
	shortRec.PR = 43
	shortRec.History = []store.Event{
		{To: store.Found},
		{From: store.Found, To: store.Triaged},
		{From: store.Triaged, To: store.Queued},
		{From: store.Published, To: store.Merged},
	}
	shortRec.Runs = []store.Run{
		{Stage: "plan", Outcome: "planned"},
		{TaskID: "KW-K2", Stage: "run", Outcome: string(task.Unreviewed), Rounds: 1},
	}
	shortWF := BuildWorkflow(Row{Record: shortRec, Key: testKey}, &RunLeft{
		TaskID:  "KW-K2",
		Outcome: string(task.Unreviewed),
		Rounds:  []RoundSummary{{N: 1, Checks: []LeftCheck{{Name: "test", OK: true}}}},
	})
	for id, wantKind := range map[string]StageKind{
		"route":    KindGo,
		"approval": KindGo,
		"review":   KindGo,
	} {
		if got := stageByID(t, shortWF, id); got.Kind != wantKind || got.State != StageSkipped {
			t.Errorf("short-circuit %s = (%s, %s), want (skipped, %s)", id, got.State, got.Kind, wantKind)
		}
	}
	wantShortLegend := []WorkflowLegendItem{
		{Kind: KindLLM, Label: "LLM", Count: 3},
		{Kind: KindGo, Label: "Go (0 tok)", Count: 10},
		{Kind: KindCLI, Label: "AI CLI", Count: 0},
		{Kind: KindHuman, Label: "Human", Count: 1},
	}
	if fmt.Sprint(shortWF.Legend) != fmt.Sprint(wantShortLegend) {
		t.Errorf("short-circuit Legend = %+v, want %+v", shortWF.Legend, wantShortLegend)
	}

	// 3. Clean 3-way merge where CleanTreeSHA skipped CodeRabbit CLI review.
	cleanMergeRec := record("KW-K3", store.Published, "Sync PR #10 with main", "clean 3-way merge with main")
	cleanMergeRec.PR = 10
	cleanMergeRec.History = []store.Event{
		{To: store.Found},
		{From: store.Triaged, To: store.Queued},
		{From: store.Queued, To: store.Published},
	}
	cleanMergeRec.Runs = []store.Run{
		{TaskID: "KW-K3-r1", Stage: "fix", Outcome: string(task.ReadyForPR), Rounds: 1},
	}
	cleanMergeWF := BuildWorkflow(Row{Record: cleanMergeRec}, &RunLeft{
		TaskID:  "KW-K3-r1",
		Outcome: string(task.ReadyForPR),
		Reason:  "every check passed on the clean 3-way merge with main",
		Rounds:  []RoundSummary{{N: 1, Checks: []LeftCheck{{Name: "vet", OK: true}}, Verdict: "clean 3-way merge"}},
	})
	if got := stageByID(t, cleanMergeWF, "review"); got.State != StageSkipped || got.Caption != "clean merge" || got.Kind != KindGo {
		t.Errorf("clean 3-way merge review = %+v, want skipped / clean merge / Go", got)
	}

	// 4. Resolve round answering threads without modifying the tree.
	noDiffRec := record("KW-K4", store.Published, "Reply to threads", "ready")
	noDiffRec.PR = 11
	noDiffRec.History = []store.Event{{From: store.Triaged, To: store.Queued}, {From: store.Queued, To: store.Published}}
	noDiffRec.Runs = []store.Run{{TaskID: "KW-K4-r1", Stage: "fix", Outcome: string(task.ReadyForPR), Rounds: 1}}
	noDiffWF := BuildWorkflow(Row{Record: noDiffRec}, &RunLeft{
		TaskID:  "KW-K4-r1",
		Outcome: string(task.ReadyForPR),
		Reason:  "the agent answered every thread without changing anything",
		Rounds:  []RoundSummary{{N: 1, Verdict: "threads answered without a change"}},
	})
	if got := stageByID(t, noDiffWF, "review"); got.State != StageSkipped || got.Caption != "no diff" || got.Kind != KindGo {
		t.Errorf("no-diff resolve review = %+v, want skipped / no diff / Go", got)
	}

	// Earlier round reviewed while final settlement round had no tree change -> CLI review ran.
	multiRoundRec := record("KW-K4B", store.Published, "Fix and settle", "the agent answered every thread without changing anything")
	multiRoundRec.PR = 12
	multiRoundRec.History = []store.Event{{From: store.Triaged, To: store.Queued}, {From: store.Queued, To: store.Published}}
	multiRoundRec.Runs = []store.Run{{TaskID: "KW-K4B-r1", Stage: "fix", Outcome: string(task.ReadyForPR), Rounds: 2, ReviewStats: task.ReviewStats{CLIReviews: 1}}}
	multiRoundWF := BuildWorkflow(Row{Record: multiRoundRec}, &RunLeft{
		TaskID:  "KW-K4B-r1",
		Outcome: string(task.ReadyForPR),
		Reason:  "the agent answered every thread without changing anything",
		Rounds: []RoundSummary{
			{N: 1, Review: &LeftReview{Clean: true}},
			{N: 2, Verdict: "threads answered without a change"},
		},
	})
	if got := stageByID(t, multiRoundWF, "review"); got.State != StageDone || got.Caption != "clean" || got.Kind != KindCLI {
		t.Errorf("multi-round settled review = %+v, want done / clean / CLI", got)
	}

	// Pruned runs rely on store.Run.ReviewStats.CLIReviews to distinguish zero-review runs from CLI-reviewed ones.
	prunedZeroRec := record("KW-K4C", store.Merged, "Merged clean merge", "merged")
	prunedZeroRec.PR = 13
	prunedZeroRec.Pruned = true
	prunedZeroRec.History = []store.Event{{From: store.Triaged, To: store.Queued}, {From: store.Queued, To: store.Merged}}
	prunedZeroRec.Runs = []store.Run{{TaskID: "KW-K4C-r1", Stage: "fix", Outcome: string(task.ReadyForPR), Rounds: 1}}
	if got := stageByID(t, BuildWorkflow(Row{Record: prunedZeroRec}, nil), "review"); got.State != StageSkipped || got.Caption != "0 reviews" || got.Kind != KindGo {
		t.Errorf("pruned zero-review = %+v, want skipped / 0 reviews / Go", got)
	}

	prunedReviewedRec := record("KW-K4D", store.Merged, "Merged reviewed fix", "without changing anything")
	prunedReviewedRec.PR = 14
	prunedReviewedRec.Pruned = true
	prunedReviewedRec.History = []store.Event{{From: store.Triaged, To: store.Queued}, {From: store.Queued, To: store.Merged}}
	prunedReviewedRec.Runs = []store.Run{{TaskID: "KW-K4D-r1", Stage: "fix", Outcome: string(task.ReadyForPR), Rounds: 2, ReviewStats: task.ReviewStats{CLIReviews: 1}}}
	if got := stageByID(t, BuildWorkflow(Row{Record: prunedReviewedRec}, nil), "review"); got.State != StageDone || got.Caption != "clean" || got.Kind != KindCLI {
		t.Errorf("pruned reviewed = %+v, want done / clean / CLI", got)
	}

	// 5. Route active/stopped uses KindLLM; no-planner plan & NoPR schedule merged use KindGo; adopted PR uses KindGo for agent/triage/review.
	routeNeed := record("KW-K5", store.Waiting, "Needs repo", "ambiguous")
	routeNeed.Ticket.Repo = ""
	if got := stageByID(t, BuildWorkflow(Row{Record: routeNeed}, nil), "route"); got.State != StageNeed || got.Kind != KindLLM {
		t.Errorf("stopped route = %+v, want need / LLM", got)
	}
	noPlanRec := record("KW-K6", store.Queued, "Run without planner", "")
	noPlanRec.History = []store.Event{{From: store.Found, To: store.Triaged}, {From: store.Triaged, To: store.Queued}}
	if got := stageByID(t, BuildWorkflow(Row{Record: noPlanRec}, nil), "plan"); got.State != StageSkipped || got.Kind != KindGo {
		t.Errorf("no-planner plan = %+v, want skipped / Go", got)
	}

	schedRec := record("KW-K7", store.Merged, "Nightly push", "pushed branch")
	schedRec.Ticket.Source = "schedule"
	schedRec.NoPR = true
	schedRec.History = []store.Event{{From: store.Found, To: store.Queued}, {From: store.Queued, To: store.Merged}}
	schedRec.Runs = []store.Run{{TaskID: "KW-K7", Stage: "run", Outcome: string(task.ReadyForPR), Rounds: 1, ReviewStats: task.ReviewStats{CLIReviews: 1}}}
	schedWF := BuildWorkflow(Row{Record: schedRec}, &RunLeft{
		TaskID:  "KW-K7",
		Outcome: string(task.ReadyForPR),
		Rounds:  []RoundSummary{{N: 1, Review: &LeftReview{Clean: true}}},
	})
	if got := stageByID(t, schedWF, "triage"); got.Kind != KindGo || got.State != StageSkipped {
		t.Errorf("schedule triage = %+v, want skipped / Go", got)
	}
	if got := stageByID(t, schedWF, "merged"); got.Kind != KindGo {
		t.Errorf("schedule NoPR merged = %+v, want Go", got)
	}

	adopted := record("KW-K8", store.Merged, "Adopted PR", "merged")
	adopted.Ticket.Source = "github-pr"
	adopted.PR = 99
	adopted.History = []store.Event{{From: store.Published, To: store.Merged}}
	adoptedWF := BuildWorkflow(Row{Record: adopted}, nil)
	if got := stageByID(t, adoptedWF, "agent"); got.State != StageSkipped || got.Kind != KindGo {
		t.Errorf("adopted PR agent = %+v, want skipped / Go", got)
	}
}

func TestWorkflowAriaLabelsAndHTMLModules(t *testing.T) {
	t.Parallel()
	rec := record("KW-ARIA-1", store.Merged, "Aria check", "merged")
	rec.Kind = "feature"
	rec.Risk = "medium"
	rec.Plan = "1. Plan"
	rec.PR = 12
	rec.History = []store.Event{
		{To: store.Found},
		{From: store.Found, To: store.Triaged},
		{From: store.Triaged, To: store.Approval},
		{From: store.Approval, To: store.Queued},
		{From: store.Published, To: store.Merged},
	}
	rec.Runs = []store.Run{
		{Stage: "plan", Outcome: "planned"},
		{TaskID: "KW-ARIA-1", Stage: "run", Outcome: string(task.ReadyForPR), Rounds: 1, ReviewStats: task.ReviewStats{CLIReviews: 1}},
	}
	wf := BuildWorkflow(Row{Record: rec, Key: testKey}, &RunLeft{
		TaskID:  "KW-ARIA-1",
		Outcome: string(task.ReadyForPR),
		Rounds: []RoundSummary{{
			N: 1,
			Checks: []LeftCheck{
				{Name: "fmt", OK: true},
				{Name: "vet", OK: true},
				{Name: "test", OK: true},
			},
			Review: &LeftReview{Clean: true},
		}},
	})
	if got, want := stageByID(t, wf, "intake").AriaLabel, "Intake (Go (0 tok)): done (found)"; got != want {
		t.Errorf("Intake AriaLabel = %q, want %q", got, want)
	}
	if got, want := stageByID(t, wf, "triage").AriaLabel, "Triage (planner · LLM): done (feature · medium)"; got != want {
		t.Errorf("Triage AriaLabel = %q, want %q", got, want)
	}
	if got, want := stageByID(t, wf, "approval").AriaLabel, "Approval (Human): done (approved)"; got != want {
		t.Errorf("Approval AriaLabel = %q, want %q", got, want)
	}
	if got, want := stageByID(t, wf, "checks").AriaLabel, "Checks (validator · Go (0 tok)): done (3/3 passed)"; got != want {
		t.Errorf("Checks AriaLabel = %q, want %q", got, want)
	}
	if got, want := wf.Hydrator.Native.AriaLabel, "Native (hydrator · Go (0 tok)): done (0 items)"; got != want {
		t.Errorf("Hydrator Native AriaLabel = %q, want %q", got, want)
	}
	if got, want := wf.Hydrator.MCP.AriaLabel, "MCP (hydrator · Go (0 tok)): skipped (0 tools)"; got != want {
		t.Errorf("Hydrator MCP AriaLabel = %q, want %q", got, want)
	}
	if !strings.Contains(wf.Hydrator.AriaLabel, "Hydrator (on found · edit · replan):") {
		t.Errorf("Hydrator AriaLabel = %q, want prefix", wf.Hydrator.AriaLabel)
	}
}

func TestWorkflowFoundTriageTriagedPlanAndEditRestartStop(t *testing.T) {
	t.Parallel()
	// State == Found highlights Triage as active and leaves Plan pending.
	rec := record("KW-TRI", store.Found, "Triage pass", "found")
	wf := BuildWorkflow(Row{
		Record: rec,
		LivePlan: &PlanProgress{
			Stage:          "triaging",
			StepIndex:      intPtr(3),
			StepTool:       "read_file",
			StepBreadcrumb: "step 3 · read_file",
		},
	}, nil)
	if got := stageByID(t, wf, "triage"); got.State != StageActive || got.Caption != "step 3 · read_file" {
		t.Errorf("found triage = %+v, want active", got)
	}
	if got := stageByID(t, wf, "plan"); got.State != StageTodo || got.Caption != "pending" {
		t.Errorf("found plan = %+v, want todo (pending)", got)
	}
	modActive := false
	for _, m := range wf.Modules {
		if m.ID == "triage" && m.State == "active" {
			modActive = true
		}
	}
	if !modActive {
		t.Errorf("planner module not active: %+v", wf.Modules)
	}

	// State == Triaged with LivePlan.Stage == "planning" marks Triage done and Plan active.
	triaged := record("KW-PLN", store.Triaged, "Plan pass", "triage: workable")
	wfPlan := BuildWorkflow(Row{
		Record: triaged,
		LivePlan: &PlanProgress{
			Stage:          "planning",
			StepIndex:      intPtr(4),
			StepTool:       "read_file",
			StepBreadcrumb: "step 4 · read_file",
		},
	}, nil)
	if got := stageByID(t, wfPlan, "triage"); got.State != StageDone {
		t.Errorf("triaged triage = %+v, want done", got)
	}
	if got := stageByID(t, wfPlan, "plan"); got.State != StageActive || got.Caption != "step 4 · read_file" {
		t.Errorf("triaged plan = %+v, want active", got)
	}

	// Stopping in Found after Approval -> Found edit restart stops at triage even when an earlier plan run exists.
	restarted := record("KW-RST", store.Waiting, "Cancelled after edit", "cancelled by the owner")
	restarted.Runs = []store.Run{{Stage: "plan", Outcome: "planned"}}
	restarted.History = []store.Event{
		{To: store.Found, Why: "found"},
		{From: store.Found, To: store.Triaged, Why: "triage: workable"},
		{From: store.Triaged, To: store.Planned, Why: "planned with 0 open questions"},
		{From: store.Planned, To: store.Approval, Why: "asked"},
		{From: store.Approval, To: store.Found, Why: "the ticket changed while it waited for approval; triage and planning again"},
		{From: store.Found, To: store.Waiting, Why: "cancelled by the owner"},
	}
	wfStop := BuildWorkflow(Row{Record: restarted}, nil)
	if got := stageByID(t, wfStop, "triage"); got.State != StageNeed || got.Caption != "triage failed" {
		t.Errorf("restarted found stop triage = %+v, want need (triage failed)", got)
	}
	if got := stageByID(t, wfStop, "plan"); got.State != StageTodo {
		t.Errorf("restarted found stop plan = %+v, want todo", got)
	}
}

func TestStoppedAtWorkerReviewAndPrunedSameTreeCaption(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		reason string
	}{
		{"unaddressed_same_tree", "the agent left CodeRabbit findings unaddressed without changing the working tree"},
		{"nopr_bypassed_blocking", "every check passed, but bypassed blocking CodeRabbit findings require manual review"},
		{"failed_review_tree_moved", "the working tree changed after the checks, while the CodeRabbit review was trying to run, so nothing covers the change"},
		{"reverted_post_review", "the agent reverted its post-review changes back to the pre-review tree"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := record("KW-REV", store.Waiting, "Fix", tc.reason)
			rec.Runs = []store.Run{{TaskID: "KW-REV", Stage: "run", Outcome: string(task.NeedsHuman), Rounds: 2, ReviewStats: task.ReviewStats{CLIReviews: 1}}}
			wf := BuildWorkflow(Row{Record: rec}, nil)
			if got := stageByID(t, wf, "review"); got.State != StageNeed {
				t.Errorf("review stage = %+v; want StageNeed", got)
			}
			if got := stageByID(t, wf, "checks"); got.State != StageDone {
				t.Errorf("checks stage = %+v; want StageDone", got)
			}
		})
	}

	// Pruned same-tree triage (ReviewFixed=true, Accepted=0) keeps caption "clean" while retaining review-fix cycle 1/1.
	triageRec := record("KW-TRI", store.Published, "Clean triage", "ready for review")
	triageRec.PR = 7
	triageRec.Runs = []store.Run{{
		TaskID:      "KW-TRI",
		Stage:       "run",
		Outcome:     string(task.ReadyForPR),
		Rounds:      2,
		ReviewFixed: true,
		ReviewStats: task.ReviewStats{CLIReviews: 1, Rejected: 1},
	}}
	wfTriage := BuildWorkflow(Row{Record: triageRec}, nil)
	if got := stageByID(t, wfTriage, "review"); got.State != StageDone || got.Caption != "clean" {
		t.Errorf("pruned same-tree triage review = %+v; want done (clean)", got)
	}
	if got := cycleByID(t, wfTriage, "review-fix"); got.State != CycleUsed || got.Count != 1 {
		t.Errorf("pruned same-tree review-fix cycle = %+v; want used count=1", got)
	}

	// Pruned fixed run (ReviewFixed=true, Accepted>0) keeps caption "fixed".
	fixedRec := triageRec
	fixedRec.Runs = []store.Run{{
		TaskID:      "KW-TRI",
		Stage:       "run",
		Outcome:     string(task.ReadyForPR),
		Rounds:      2,
		ReviewFixed: true,
		ReviewStats: task.ReviewStats{CLIReviews: 1, Accepted: 1},
	}}
	wfFixed := BuildWorkflow(Row{Record: fixedRec}, nil)
	if got := stageByID(t, wfFixed, "review"); got.State != StageDone || got.Caption != "fixed" {
		t.Errorf("pruned fixed review = %+v; want done (fixed)", got)
	}
}
