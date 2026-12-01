package page

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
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
		Checks:  []LeftCheck{{Name: "test", OK: true}},
		Findings: []LeftFinding{
			{Severity: "minor", File: "a.go", Line: 4, Title: "nit"},
		},
	}
	wf := BuildWorkflow(row, left)
	if len(wf.Stages) != 10 {
		t.Fatalf("got %d stages, want 10", len(wf.Stages))
	}
	if len(wf.TopCycles) != 1 || len(wf.BottomCycles) != 3 || len(wf.Cycles) != 4 {
		t.Fatalf("cycles = top:%d bottom:%d total:%d", len(wf.TopCycles), len(wf.BottomCycles), len(wf.Cycles))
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

func TestWorkflowLiveWorkerRunsAndCycles(t *testing.T) {
	t.Parallel()
	max3 := 3
	base := record("KW-20", store.Queued, "Live worker", "queued")
	base.Kind = "bugfix"
	base.Plan = "fix it"
	base.Task = task.Task{
		ID:     "KW-20",
		Budget: repoconfig.Budget{MaxCheckFixes: &max3, MaxReviews: 4},
	}
	base.History = []store.Event{
		{To: store.Found},
		{From: store.Found, To: store.Triaged},
		{From: store.Triaged, To: store.Approval},
		{From: store.Approval, To: store.Queued},
	}

	// Queued without LiveRun: waiting in queue vs running.
	if got := stageByID(t, BuildWorkflow(Row{Record: base, Waiting: 2}, nil), "agent"); got.State != StageActive || got.Caption != "queued #2" {
		t.Errorf("queued waiting = %+v", got)
	}
	if got := stageByID(t, BuildWorkflow(Row{Record: base, Running: true}, nil), "agent"); got.Caption != "running" {
		t.Errorf("queued running = %+v", got)
	}
	if got := stageByID(t, BuildWorkflow(Row{Record: base}, nil), "agent"); got.Caption != "queued" {
		t.Errorf("queued plain = %+v", got)
	}

	// Cloning & Setup stages.
	wfClone := BuildWorkflow(Row{Record: base, LiveRun: &RunProgress{Stage: string(task.StageCloning)}}, nil)
	if got := stageByID(t, wfClone, "agent"); got.State != StageActive || got.Caption != "cloning repo" {
		t.Errorf("cloning = %+v", got)
	}
	wfSetup := BuildWorkflow(Row{Record: base, LiveRun: &RunProgress{Stage: string(task.StageSetup), CheckIndex: 1, CheckTotal: 2}}, nil)
	if got := stageByID(t, wfSetup, "agent").Caption; got != "setup 1/2" {
		t.Errorf("setup = %q", got)
	}
	wfSetupSimple := BuildWorkflow(Row{Record: base, LiveRun: &RunProgress{Stage: string(task.StageSetup)}}, nil)
	if got := stageByID(t, wfSetupSimple, "agent").Caption; got != "setup" {
		t.Errorf("setup simple = %q", got)
	}

	// Agent step breadcrumbs/tool + live CheckFix cycle firing.
	wfAgentCheckFix := BuildWorkflow(Row{
		Record: base,
		LiveRun: &RunProgress{
			Stage:         string(task.StageAgent),
			Round:         2,
			CheckFixes:    1,
			MaxCheckFixes: 5,
			ReviewsUsed:   0,
			MaxReviews:    3,
			StepIndex:     intPtr(5),
			StepTool:      "edit_file",
			AgentReason:   "fixing check test",
		},
	}, nil)
	if got := stageByID(t, wfAgentCheckFix, "agent"); got.State != StageActive || got.Caption != "step 5 · edit_file" {
		t.Errorf("agent check-fix = %+v", got)
	}
	if c := cycleByID(t, wfAgentCheckFix, "check-fix"); c.State != CycleActive || c.Badge != "check-fix 1/5" {
		t.Errorf("check-fix active = %+v", c)
	}
	if c := cycleByID(t, wfAgentCheckFix, "review-fix"); c.State != CycleUnused || c.Badge != "review-fix 0/3" {
		t.Errorf("review-fix unused = %+v", c)
	}

	// Checks running in round 2 with live check index & check-fix active.
	wfChecks := BuildWorkflow(Row{
		Record: base,
		LiveRun: &RunProgress{
			Stage:         string(task.StageChecks),
			Round:         2,
			CheckFixes:    2,
			MaxCheckFixes: 5,
			CurrentCheck:  "cover",
			CheckIndex:    5,
			CheckTotal:    7,
			RoundChecks:   []LeftCheck{{Name: "vet", OK: true}},
			Rounds:        []RoundSummary{{N: 1, Checks: []LeftCheck{{Name: "cover", OK: false}}}},
		},
	}, nil)
	if got := stageByID(t, wfChecks, "agent"); got.State != StageDone || got.Caption != "round 2" {
		t.Errorf("checks->agent = %+v", got)
	}
	if got := stageByID(t, wfChecks, "checks"); got.State != StageActive || got.Caption != "round 2 · 5/7 cover" || got.Href != "#live-checks" {
		t.Errorf("checks live = %+v", got)
	}
	if c := cycleByID(t, wfChecks, "check-fix"); c.State != CycleActive || c.Count != 2 || c.Badge != "check-fix 2/5" {
		t.Errorf("check-fix 2/5 = %+v", c)
	}

	// Checks running during review-fix (checks re-running -> review-fix stays active, check-fix unused/used).
	wfRevChecks := BuildWorkflow(Row{
		Record: base,
		LiveRun: &RunProgress{
			Stage:          string(task.StageChecks),
			Round:          2,
			ReviewsUsed:    1,
			MaxReviews:     3,
			MaxCheckFixes:  5,
			AgentReason:    "fixing 1 blocking finding",
			ReviewFindings: []LeftFinding{{Severity: "major", File: "x.go", Line: 1, Title: "bug"}},
			Rounds:         []RoundSummary{{N: 1, Review: &LeftReview{Clean: false, Blocking: 1}}},
		},
	}, nil)
	if c := cycleByID(t, wfRevChecks, "check-fix"); c.State != CycleUnused {
		t.Errorf("check-fix during review-fix = %+v", c)
	}
	if c := cycleByID(t, wfRevChecks, "review-fix"); c.State != CycleActive || c.Badge != "review-fix 1/3" {
		t.Errorf("review-fix during checks = %+v", c)
	}

	// Review stage live with RateLimitWait & passed checks.
	wfReview := BuildWorkflow(Row{
		Record: base,
		LiveRun: &RunProgress{
			Stage:         string(task.StageReview),
			Round:         2,
			ReviewsUsed:   1,
			MaxReviews:    3,
			ReviewAttempt: 2,
			RateLimitWait: "waiting 12s (rate limit)",
			RoundChecks:   []LeftCheck{{Name: "vet", OK: true}, {Name: "test", OK: true}},
			Rounds:        []RoundSummary{{N: 1, Review: &LeftReview{Clean: false, Blocking: 1}}},
		},
	}, nil)
	if got := stageByID(t, wfReview, "checks"); got.State != StageDone || got.Caption != "2/2 passed" || got.Href != "#live-checks" {
		t.Errorf("checks before review = %+v", got)
	}
	if got := stageByID(t, wfReview, "review"); got.State != StageActive || got.Caption != "waiting 12s (rate limit)" {
		t.Errorf("review rate limit = %+v", got)
	}
	if c := cycleByID(t, wfReview, "review-fix"); c.State != CycleActive || c.Badge != "review-fix 1/3" {
		t.Errorf("review-fix active = %+v", c)
	}

	// First review in-flight (or completed on Round 1 before return to Agent) does not mark review-fix active,
	// nor does Round 2 preceded only by a check-fix round.
	for _, p := range []*RunProgress{
		{Stage: string(task.StageReview), Round: 1, ReviewsUsed: 1, MaxReviews: 3, ReviewAttempt: 1},
		{Stage: string(task.StageReview), Round: 1, ReviewsUsed: 1, MaxReviews: 3, ReviewAttempt: 1, Rounds: []RoundSummary{{N: 1, Review: &LeftReview{Clean: false, Blocking: 1}}}},
		{Stage: string(task.StageReview), Round: 2, ReviewsUsed: 1, MaxReviews: 3, CheckFixes: 1, MaxCheckFixes: 5, Rounds: []RoundSummary{{N: 1, Checks: []LeftCheck{{Name: "vet", OK: false}}}}},
	} {
		wfNoRevFix := BuildWorkflow(Row{Record: base, LiveRun: p}, nil)
		if c := cycleByID(t, wfNoRevFix, "review-fix"); c.State != CycleUnused || c.Count != 0 || c.Badge != "review-fix 0/3" {
			t.Errorf("unexpected active review-fix for %+v: %+v", p, c)
		}
	}

	wfReviewRounds := BuildWorkflow(Row{
		Record: base,
		LiveRun: &RunProgress{
			Stage:         string(task.StageReview),
			Round:         2,
			ReviewAttempt: 1,
			Rounds:        []RoundSummary{{N: 1}},
		},
	}, nil)
	if got := stageByID(t, wfReviewRounds, "checks"); got.Href != "#live-rounds" || got.Caption != "passed" {
		t.Errorf("checks live-rounds anchor = %+v", got)
	}
	if got := stageByID(t, wfReviewRounds, "review"); got.Href != "#live-rounds" || got.Caption != "review #1" {
		t.Errorf("review live-rounds anchor = %+v", got)
	}

	// Remaining live caption branches.
	for _, p := range []*RunProgress{
		{Stage: string(task.StageAgent), StepIndex: intPtr(2)},
		{Stage: string(task.StageAgent), StepBreadcrumb: "writing test"},
		{Stage: string(task.StageAgent), AgentReason: "addressing ask"},
		{Stage: string(task.StageAgent)},
		{Stage: string(task.StageChecks), CurrentCheck: "vet"},
		{Stage: string(task.StageChecks)},
		{Stage: string(task.StageReview), ReviewAttempt: 1},
		{Stage: string(task.StageReview)},
	} {
		wf := BuildWorkflow(Row{Record: base, LiveRun: p}, nil)
		if wf.Summary == "" {
			t.Errorf("empty summary for live %+v", p)
		}
	}
}

func TestWorkflowExhaustedCapsPRFixesAndTerminalStates(t *testing.T) {
	t.Parallel()
	// 1. Check-fix cap exhausted -> Waiting with Continue.
	max5 := 5
	waitCheck := record("KW-30", store.Waiting, "Checks stuck", "the change still failed check cover after 5 check-fix rounds")
	waitCheck.Task = task.Task{ID: "KW-30", Budget: repoconfig.Budget{MaxCheckFixes: &max5, MaxReviews: 3}}
	waitCheck.Runs = []store.Run{{TaskID: "KW-30", Stage: "run", Outcome: string(task.NeedsHuman), Rounds: 6, FinishedAt: now}}
	waitCheck.Plan = "p"
	waitCheck.History = []store.Event{{To: store.Found}, {From: store.Found, To: store.Triaged}, {From: store.Triaged, To: store.Queued}, {From: store.Queued, To: store.Waiting}}

	wfCheckWarn := BuildWorkflow(Row{Record: waitCheck, Continuable: true}, &RunLeft{
		TaskID:  "KW-30",
		Outcome: string(task.NeedsHuman),
		Failed:  "cover",
		Rounds: []RoundSummary{
			{N: 1, Checks: []LeftCheck{{Name: "cover", OK: false}}},
			{N: 2, Checks: []LeftCheck{{Name: "cover", OK: false}}},
		},
	})
	if got := stageByID(t, wfCheckWarn, "checks"); got.State != StageNeed || got.Icon != "hand" || got.Caption != "cover failed · Continue" {
		t.Errorf("waitCheck checks = %+v", got)
	}
	if c := cycleByID(t, wfCheckWarn, "check-fix"); c.State != CycleWarn || c.Count != 5 || c.Badge != "! check-fix 5/5" {
		t.Errorf("check-fix warn = %+v", c)
	}

	// Non-check-cap guard variants on stopped checks & agent.
	for _, rsn := range []string{"added symlinks", "found credential", "unresolved conflict", "blocked by question", "spend cap hit", "time budget spent", "protected path", "cancelled by owner", "task failed"} {
		rec := waitCheck
		rec.Reason = rsn
		rec.Runs = nil
		wf := BuildWorkflow(Row{Record: rec, Continuable: true}, nil)
		if wf.Summary == "" {
			t.Errorf("empty summary for %q", rsn)
		}
	}
	// Waiting while still queued without worker run.
	waitQueue := record("KW-30q", store.Waiting, "Queue spend", "spend cap reached")
	waitQueue.History = []store.Event{{To: store.Queued}, {From: store.Queued, To: store.Waiting}}
	if got := stageByID(t, BuildWorkflow(Row{Record: waitQueue}, nil), "agent"); got.State != StageNeed || got.Caption != "spend cap" {
		t.Errorf("queue spend stop = %+v", got)
	}

	// 2. Review-fix cap exhausted -> Waiting with Continue.
	waitReview := record("KW-31", store.Waiting, "Review stuck", "the change still had CodeRabbit findings after 3 reviews")
	waitReview.Task = task.Task{ID: "KW-31", Budget: repoconfig.Budget{MaxReviews: 3}}
	waitReview.Runs = []store.Run{{TaskID: "KW-31", Stage: "run", Outcome: string(task.NeedsHuman), Rounds: 3, Reviews: 3, FinishedAt: now}}
	waitReview.History = []store.Event{{To: store.Queued}, {From: store.Queued, To: store.Waiting}}
	wfRevWarn := BuildWorkflow(Row{Record: waitReview, Continuable: true}, &RunLeft{
		TaskID:  "KW-31",
		Outcome: string(task.NeedsHuman),
		Rounds: []RoundSummary{
			{N: 1, Review: &LeftReview{Clean: false, Blocking: 2}},
			{N: 2, Review: &LeftReview{Clean: false, Blocking: 1}},
			{N: 3, Review: &LeftReview{Clean: false, Blocking: 1}},
		},
	})
	if got := stageByID(t, wfRevWarn, "review"); got.State != StageNeed || got.Caption != "reviews spent · Continue" {
		t.Errorf("waitReview review = %+v", got)
	}
	if c := cycleByID(t, wfRevWarn, "review-fix"); c.State != CycleWarn || c.Count != 3 || c.Badge != "! review-fix 3/3" {
		t.Errorf("review-fix warn = %+v", c)
	}

	// 3. Verified spinning vs idle.
	verified := record("KW-32", store.Verified, "Verified", "all checks passed")
	verified.Runs = []store.Run{{TaskID: "KW-32", Stage: "run", Outcome: string(task.ReadyForPR), Rounds: 1, Reviews: 1, FinishedAt: now}}
	if got := stageByID(t, BuildWorkflow(Row{Record: verified, Spinning: true}, nil), "open_pr"); got.State != StageActive || got.Caption != "publishing" {
		t.Errorf("verified spinning open_pr = %+v", got)
	}
	if got := stageByID(t, BuildWorkflow(Row{Record: verified}, nil), "open_pr"); got.State != StageTodo || got.Caption != "ready" {
		t.Errorf("verified idle open_pr = %+v", got)
	}

	// 4. Published (normal vs draft) & Fixing (-r2) & PR Fix Wait.
	pub := record("KW-33", store.Published, "Published", "pushedabc · draft (unreviewed)")
	pub.PR, pub.PRURL = 42, "https://github.com/o/r/pull/42"
	pub.Runs = []store.Run{{TaskID: "KW-33", Stage: "run", Outcome: string(task.Unreviewed), Rounds: 1, FinishedAt: now}}
	wfPub := BuildWorkflow(Row{Record: pub}, nil)
	if got := stageByID(t, wfPub, "review"); got.State != StageSkipped || got.Caption != "unreviewed" {
		t.Errorf("unreviewed review = %+v", got)
	}
	if got := stageByID(t, wfPub, "open_pr"); got.State != StageActive || got.Caption != "#42 · draft" {
		t.Errorf("draft open_pr = %+v", got)
	}

	fixing := record("KW-34", store.Fixing, "Fixing PR", "fix round 2: review thread")
	fixing.PR, fixing.PRURL = 43, "https://github.com/o/r/pull/43"
	fixing.Task = task.Task{ID: "kodalitywasm-pr43-r2", Budget: repoconfig.Budget{MaxReviews: 3}}
	fixing.Runs = []store.Run{
		{TaskID: "KW-34", Stage: "run", Outcome: string(task.ReadyForPR), Rounds: 2, Reviews: 2, FinishedAt: now.Add(-time.Hour)},
		{TaskID: "kodalitywasm-pr43-r1", Stage: "fix", Outcome: string(task.ReadyForPR), Rounds: 1, Reviews: 1, FinishedAt: now.Add(-30 * time.Minute)},
	}
	fixing.History = []store.Event{
		{To: store.Published},
		{From: store.Published, To: store.Fixing, Why: "fix round 1: nit"},
		{From: store.Fixing, To: store.Published},
		{From: store.Published, To: store.Fixing, Why: "base sync 2: behind"},
	}
	wfFixing := BuildWorkflow(Row{Record: fixing, Running: true}, nil)
	if got := stageByID(t, wfFixing, "open_pr"); got.State != StageDone || got.Caption != "#43" {
		t.Errorf("fixing open_pr = %+v", got)
	}
	if c := cycleByID(t, wfFixing, "pr-fix"); c.State != CycleActive || c.Count != 2 || c.Badge != "PR fix r2" {
		t.Errorf("pr-fix active = %+v", c)
	}

	fixingRemarks := record("KW-34r", store.Fixing, "Fix remarks", "fixing")
	fixingRemarks.PR, fixingRemarks.PRURL = 431, "https://github.com/o/r/pull/431"
	fixingRemarks.Runs = []store.Run{{TaskID: "KW-34r", Stage: "run", Outcome: string(task.ReadyForPR), Rounds: 1}}
	fixingRemarks.History = []store.Event{
		{To: store.Published},
		{From: store.Published, To: store.Fixing, Why: "fix round 1: nit"},
		{From: store.Fixing, To: store.Fixing, Why: "heartbeat remark"},
		{From: store.Fixing, To: store.Published},
		{From: store.Published, To: store.Fixing, Why: "fix round 1: retry"},
	}
	if c := cycleByID(t, BuildWorkflow(Row{Record: fixingRemarks, Running: true}, nil), "pr-fix"); c.State != CycleActive || c.Count != 1 || c.Badge != "PR fix r1" {
		t.Errorf("pr-fix remarks/retry = %+v", c)
	}

	fixingWait := fixing
	fixingWait.State = store.Waiting
	fixingWait.FixFailures = 1
	fixingWait.Reason = "fix round 2 failed"
	wfFixWarn := BuildWorkflow(Row{Record: fixingWait}, nil)
	if c := cycleByID(t, wfFixWarn, "pr-fix"); c.State != CycleWarn || c.Badge != "! PR fix r2" {
		t.Errorf("pr-fix warn = %+v", c)
	}

	// Waiting after PR already opened with publishable run.
	waitWithPR := record("KW-34w", store.Waiting, "Wait linking PR", "needs you")
	waitWithPR.PR = 44
	waitWithPR.Runs = []store.Run{{TaskID: "KW-34w", Stage: "run", Outcome: string(task.ReadyForPR), Rounds: 1}}
	if got := stageByID(t, BuildWorkflow(Row{Record: waitWithPR}, nil), "open_pr"); got.State != StageNeed || got.Caption != "#44 · needs you" {
		t.Errorf("waitWithPR open_pr = %+v", got)
	}

	// 5. Merged retains settled loop history even with left == nil (inferred from store.Run) and with left != nil.
	merged := record("KW-35", store.Merged, "Merged with cycles", "bypassed findings merged")
	merged.PR, merged.PRURL = 77, "https://github.com/o/r/pull/77"
	merged.Task = task.Task{ID: "kodalitywasm-pr77-r1", Budget: repoconfig.Budget{MaxReviews: 3}}
	merged.Runs = []store.Run{
		{TaskID: "KW-35", Stage: "run", Outcome: string(task.ReadyForPR), Rounds: 4, Reviews: 2, FinishedAt: now.Add(-2 * time.Hour)},
		{TaskID: "kodalitywasm-pr77-r1", Stage: "fix", Outcome: string(task.ReadyForPR), Rounds: 3, Reviews: 2, FinishedAt: now.Add(-time.Hour)},
	}
	merged.History = []store.Event{
		{To: store.Approval},
		{From: store.Approval, To: store.Queued},
		{From: store.Queued, To: store.Published},
		{From: store.Published, To: store.Fixing, Why: "fix round 1: review"},
		{From: store.Fixing, To: store.Merged, Why: "merged"},
	}
	// When left != nil, counts come precisely from RoundSummary.
	wfMergedLeft := BuildWorkflow(Row{Record: merged}, &RunLeft{
		TaskID:  "kodalitywasm-pr77-r1",
		Outcome: string(task.ReadyForPR),
		Checks:  []LeftCheck{{Name: "test", OK: true}},
		Rounds: []RoundSummary{
			{N: 1, Checks: []LeftCheck{{Name: "test", OK: false}}},
			{N: 2, Checks: []LeftCheck{{Name: "test", OK: true}}, Review: &LeftReview{Clean: false, Blocking: 1}},
			{N: 3, Checks: []LeftCheck{{Name: "test", OK: true}}, Review: &LeftReview{Clean: true}},
		},
	})
	if got := stageByID(t, wfMergedLeft, "review"); got.State != StageDone || got.Caption != "bypassed findings" {
		t.Errorf("merged bypassed review = %+v", got)
	}
	if got := stageByID(t, wfMergedLeft, "agent").Caption; got != "3 rounds" {
		t.Errorf("merged agent = %q", got)
	}
	if got := stageByID(t, wfMergedLeft, "checks").Caption; got != "1/1 passed" {
		t.Errorf("merged checks = %q", got)
	}
	if got := stageByID(t, wfMergedLeft, "merged"); got.State != StageDone || got.Caption != "merged" {
		t.Errorf("merged stage = %+v", got)
	}
	if c := cycleByID(t, wfMergedLeft, "check-fix"); c.State != CycleUsed || c.Badge != "check-fix 1/5" {
		t.Errorf("merged check-fix = %+v", c)
	}
	if c := cycleByID(t, wfMergedLeft, "review-fix"); c.State != CycleUsed || c.Badge != "review-fix 1/3" {
		t.Errorf("merged review-fix = %+v", c)
	}
	if c := cycleByID(t, wfMergedLeft, "pr-fix"); c.State != CycleUsed || c.Badge != "PR fix r1" {
		t.Errorf("merged pr-fix = %+v", c)
	}
	// Fallback when left == nil infers from lastRun (3 rounds, 2 reviews -> 1 review-fix, 1 check-fix).
	wfMergedInferred := BuildWorkflow(Row{Record: merged}, nil)
	if c := cycleByID(t, wfMergedInferred, "check-fix"); c.State != CycleUsed || c.Badge != "check-fix 1/5" {
		t.Errorf("inferred check-fix = %+v", c)
	}
	if c := cycleByID(t, wfMergedInferred, "review-fix"); c.State != CycleUsed || c.Badge != "review-fix 1/3" {
		t.Errorf("inferred review-fix = %+v", c)
	}

	// Closed PR & Dropped PR terminal tones.
	closedPR := merged
	closedPR.State = store.Closed
	if got := stageByID(t, BuildWorkflow(Row{Record: closedPR}, nil), "merged"); got.State != StageNeed || got.Tone != "fail" || got.Caption != "closed" {
		t.Errorf("closedPR merged = %+v", got)
	}
	droppedPR := merged
	droppedPR.State = store.Dropped
	if got := stageByID(t, BuildWorkflow(Row{Record: droppedPR}, nil), "merged"); got.State != StageNeed || got.Tone != "fail" || got.Caption != "dropped" {
		t.Errorf("droppedPR merged = %+v", got)
	}

	// Additional edge branches for coverage: incomplete review skipped, Verdict-based check fail,
	// worker review stop inferred from RunLeft.Rounds, PR=0 open_pr captions, and parser bounds.
	revFromRounds := record("KW-36", store.Waiting, "Review findings in rounds", "fix halted")
	revFromRounds.History = []store.Event{{To: store.Queued}, {From: store.Queued, To: store.Waiting}}
	revFromRounds.Runs = []store.Run{{TaskID: "KW-36", Stage: "run", Rounds: 2, Reviews: 1, Outcome: string(task.NeedsHuman)}}
	wfRevRounds := BuildWorkflow(Row{Record: revFromRounds}, &RunLeft{
		TaskID:  "KW-36",
		Outcome: string(task.NeedsHuman),
		Rounds: []RoundSummary{
			{N: 1, Verdict: "check failed"},
			{N: 2, Review: &LeftReview{Incomplete: "rate limited"}},
			{N: 3, Review: &LeftReview{Clean: false, Blocking: 1}},
		},
	})
	if got := stageByID(t, wfRevRounds, "review"); got.State != StageNeed || got.Caption != "review findings" {
		t.Errorf("rounds-based review stop = %+v", got)
	}
	if c := cycleByID(t, wfRevRounds, "check-fix"); c.Count != 1 {
		t.Errorf("verdict check-fix count = %d, want 1", c.Count)
	}
	if c := cycleByID(t, wfRevRounds, "review-fix"); c.Count != 0 {
		t.Errorf("terminal un-looped review-fix count = %d, want 0", c.Count)
	}
	wfRevLooped := BuildWorkflow(Row{Record: revFromRounds}, &RunLeft{
		TaskID:  "KW-36",
		Outcome: string(task.NeedsHuman),
		Rounds: []RoundSummary{
			{N: 1, Review: &LeftReview{Clean: false, Blocking: 2}},
			{N: 2, Review: &LeftReview{Clean: false, Blocking: 1}},
		},
	})
	if c := cycleByID(t, wfRevLooped, "review-fix"); c.State != CycleUsed || c.Count != 1 {
		t.Errorf("looped rounds review-fix = %+v", c)
	}

	// waitReview with left == nil covers reviewCapExhausted + inferRunReviewFixes(warn=true).
	waitRevNoLeft := record("KW-37", store.Waiting, "Review cap", "budget of coderabbit reviews reached")
	waitRevNoLeft.Task = task.Task{ID: "KW-37", Budget: repoconfig.Budget{MaxReviews: 3}}
	waitRevNoLeft.Runs = []store.Run{{TaskID: "KW-37", Stage: "run", Rounds: 1, Reviews: 2, Outcome: string(task.NeedsHuman)}}
	waitRevNoLeft.History = []store.Event{{To: store.Queued}, {From: store.Queued, To: store.Waiting}}
	if c := cycleByID(t, BuildWorkflow(Row{Record: waitRevNoLeft}, nil), "review-fix"); c.State != CycleWarn || c.Count != 3 {
		t.Errorf("waitReview without left = %+v", c)
	}

	// OpenPR when PR==0 across Published/Fixing/Merged and Closed/Dropped worker agent stops.
	for _, st := range []store.State{store.Published, store.Fixing, store.Merged} {
		rec := record("KW-38", st, "No PR num", "ok")
		rec.History = []store.Event{{To: store.Queued}, {From: store.Queued, To: st}}
		if got := stageByID(t, BuildWorkflow(Row{Record: rec}, nil), "open_pr"); got.Caption == "" {
			t.Errorf("empty open_pr caption for state %s", st)
		}
	}
	for _, st := range []store.State{store.Closed, store.Dropped} {
		rec := record("KW-39", st, "Stopped worker", "stopped")
		rec.Runs = []store.Run{{TaskID: "KW-39", Stage: "run", Outcome: string(task.Failed)}}
		rec.History = []store.Event{{To: store.Queued}, {From: store.Queued, To: st}}
		if got := stageByID(t, BuildWorkflow(Row{Record: rec}, nil), "agent"); got.State != StageNeed || got.Tone != "fail" {
			t.Errorf("stopped agent %s = %+v", st, got)
		}
	}

	// Triaged route stage without Repo yet, plus Found->triage LivePlan with empty Repo.
	noRepoTriaged := record("KW-40", store.Triaged, "Routed empty", "routed")
	noRepoTriaged.Ticket.Repo = ""
	noRepoTriaged.Runs = []store.Run{{Stage: "route", Outcome: "routed"}}
	if got := stageByID(t, BuildWorkflow(Row{Record: noRepoTriaged}, nil), "route"); got.State != StageDone || got.Caption != "routed" {
		t.Errorf("triaged routed empty repo = %+v", got)
	}
	foundLiveTriageNoRepo := record("KW-41", store.Found, "Live triage empty repo", "found")
	foundLiveTriageNoRepo.Ticket.Repo = ""
	if got := stageByID(t, BuildWorkflow(Row{Record: foundLiveTriageNoRepo, LivePlan: &PlanProgress{Stage: "triage"}}, nil), "route"); got.State != StageDone || got.Caption != "routed" {
		t.Errorf("found live triage empty repo route = %+v", got)
	}

	// Edge cases in parsing & infer helpers.
	if n := inferRunCheckFixes(store.Run{Rounds: 2, Reviews: 5}); n != 0 {
		t.Errorf("inferRunCheckFixes diff<0 = %d", n)
	}
	if n := parseFixRoundFromID("no-round"); n != 0 || parseFixRoundFromID("pr-rabc") != 0 {
		t.Errorf("parseFixRoundFromID invalid should be 0")
	}
	if n := parsePRFixEventRound("fix round nope"); n != 0 {
		t.Errorf("parsePRFixEventRound = %d", n)
	}
	if n := parseCountBefore("zero 0 check-fix rounds", "check-fix rounds"); n != 0 || parseCountBefore("check-fix rounds", "check-fix rounds") != 0 || parseCountBefore("nan check-fix rounds", "check-fix rounds") != 0 {
		t.Errorf("parseCountBefore invalid should be 0")
	}
}

func TestWorkflowScheduleAndAdoptedPRAndHTTPSanitization(t *testing.T) {
	t.Parallel()
	// Scheduled record (NoPR) skips route..approval and marks open_pr skipped + merged "pushed".
	sched := store.Record{
		ID:     "sched-daily",
		State:  store.Merged,
		Source: "schedule:daily",
		Ticket: tickets.Ticket{Source: "schedule", Key: "sched-daily", Title: "Daily tidy", Repo: "kodalitywasm"},
		NoPR:   true,
		Runs:   []store.Run{{TaskID: "sched-1", Stage: "run", Outcome: string(task.ReadyForPR), Rounds: 1, FinishedAt: now}},
	}
	wfSched := BuildWorkflow(Row{Record: sched}, nil)
	for _, id := range []string{"route", "triage", "plan", "approval", "open_pr"} {
		if got := stageByID(t, wfSched, id); got.State != StageSkipped {
			t.Errorf("schedule stage %s = %+v, want skipped", id, got)
		}
	}
	if got := stageByID(t, wfSched, "merged"); got.State != StageDone || got.Caption != "pushed" {
		t.Errorf("schedule merged = %+v", got)
	}

	// Scheduled record with NoPR == false still opens and merges a real PR.
	schedPR := store.Record{
		ID:     "sched-pr",
		State:  store.Published,
		Source: "schedule:daily",
		Ticket: tickets.Ticket{Source: "schedule", Key: "sched-pr", Title: "Daily PR", Repo: "kodalitywasm"},
		NoPR:   false,
		PR:     55,
		PRURL:  "https://github.com/o/r/pull/55",
		Runs:   []store.Run{{TaskID: "sched-pr", Stage: "run", Outcome: string(task.ReadyForPR), Rounds: 1, FinishedAt: now}},
	}
	wfSchedPub := BuildWorkflow(Row{Record: schedPR}, nil)
	for _, id := range []string{"route", "triage", "plan", "approval"} {
		if got := stageByID(t, wfSchedPub, id); got.State != StageSkipped {
			t.Errorf("schedule PR stage %s = %+v, want skipped", id, got)
		}
	}
	if got := stageByID(t, wfSchedPub, "open_pr"); got.State != StageActive || got.Caption != "#55 · open" || got.Href != schedPR.PRURL || !got.External {
		t.Errorf("schedule PR open_pr = %+v", got)
	}
	if got := stageByID(t, wfSchedPub, "merged"); got.State != StageTodo {
		t.Errorf("schedule PR merged before merge = %+v", got)
	}
	schedPR.State = store.Merged
	wfSchedMerged := BuildWorkflow(Row{Record: schedPR}, nil)
	if got := stageByID(t, wfSchedMerged, "open_pr"); got.State != StageDone || got.Caption != "#55" {
		t.Errorf("schedule PR done open_pr = %+v", got)
	}
	if got := stageByID(t, wfSchedMerged, "merged"); got.State != StageDone || got.Caption != "merged" {
		t.Errorf("schedule PR merged = %+v", got)
	}

	// Adopted PR skips intake pre-stages and enters directly at worker sandbox.
	adopted := store.Record{
		ID:     "pr-99",
		State:  store.Published,
		Source: "github-pr:o/r",
		Ticket: tickets.Ticket{Source: "github-pr", Key: "o/r#99", Title: "Adopted", Repo: "o/r"},
		PR:     99,
		PRURL:  "https://github.com/o/r/pull/99",
		Runs:   []store.Run{{TaskID: "pr-99", Stage: "run", Outcome: string(task.ReadyForPR), Rounds: 1, FinishedAt: now}},
		History: []store.Event{
			{To: store.Queued},
			{From: store.Queued, To: store.Published},
		},
	}
	wfAdopted := BuildWorkflow(Row{Record: adopted}, nil)
	if got := stageByID(t, wfAdopted, "intake").Caption; got != "adopted PR" {
		t.Errorf("adopted intake = %q", got)
	}
	for _, id := range []string{"route", "triage", "plan", "approval"} {
		if got := stageByID(t, wfAdopted, id); got.State != StageSkipped {
			t.Errorf("adopted stage %s = %+v", id, got)
		}
	}

	// Render full HTTP /left page with untrusted text & bidi controls to confirm
	// sanitization and complete DOM diagram markers.
	f := newFixture()
	liveRec := record("KW-88", store.Queued, "Diagram <script>render</script>", "running")
	liveRec.Plan = "1. Implement diagram"
	liveRec.Replans = 1
	liveRec.PR, liveRec.PRURL = 88, "https://github.com/o/r/pull/88"
	liveRec.Task = task.Task{ID: "KW-88", Budget: repoconfig.Budget{MaxReviews: 3}}
	liveRec.History = []store.Event{
		{To: store.Found},
		{From: store.Found, To: store.Triaged},
		{From: store.Triaged, To: store.Approval},
		{From: store.Approval, To: store.Triaged},
		{From: store.Triaged, To: store.Approval},
		{From: store.Approval, To: store.Queued},
	}
	f.recs = []store.Record{liveRec}
	f.snap = queue.Snapshot{Claimed: []queue.Entry{{TaskID: "kw-88", Since: now}}}
	f.page.Progress = func(id string) (RunProgress, bool, error) {
		return RunProgress{
			TaskID:        id,
			Stage:         string(task.StageChecks),
			Round:         3,
			MaxRounds:     6,
			CheckFixes:    1,
			MaxCheckFixes: 5,
			ReviewsUsed:   1,
			MaxReviews:    3,
			CurrentCheck:  "<script>cover</script>\u202e",
			CheckIndex:    5,
			CheckTotal:    7,
			Rounds: []RoundSummary{
				{N: 1, Checks: []LeftCheck{{Name: "vet", OK: false}}},
				{N: 2, Review: &LeftReview{Clean: false, Blocking: 1}},
			},
		}, true, nil
	}
	w := f.get(t, fmt.Sprintf("/%s/record/KW-88/left", testKey))
	if w.Code != http.StatusOK {
		t.Fatalf("GET /left = %d", w.Code)
	}
	body := w.Body.String()
	for _, want := range []string{
		`class="panel wf-panel"`,
		`class="wf-hydrator`, `hydrator`,
		`on found · edit · replan`,
		`wf-hyd-native`, `wf-hyd-mcp`,
		`wf-conn-call`, `wf-conn-return`,
		`class="wf-module wf-mod-triage"`, `planner`,
		`class="wf-module wf-mod-worker"`, `worker`,
		`class="wf-module wf-mod-validator wf-mod-active"`, `validator`,
		`class="wf-module wf-mod-publisher"`, `publisher`,
		`class="wf-legend"`, `Go (0 tok)`, `AI CLI`, `Human`,
		`wf-kind-go`, `wf-kind-llm`, `wf-kind-cli`, `wf-kind-human`,
		`title="`,
		`aria-current="step"`,
		`wf-pill-replan`, `replan ×1`,
		`wf-pill-check-fix`, `check-fix 1/5`,
		`wf-pill-review-fix`, `review-fix 1/3`,
		`wf-pill-pr-fix`, `PR fix 0`,
		`, opens on GitHub"`,
		`#live-progress`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("/left workflow HTML lacks %q", want)
		}
	}
	for _, bad := range []string{"agy-worker sandbox", "wf-sandbox", "wf-mod-hydrator"} {
		if strings.Contains(body, bad) {
			t.Errorf("/left workflow HTML still contains legacy %q", bad)
		}
	}
	if i := strings.Index(body, `target="_blank"`); i < 0 {
		t.Errorf("/left workflow HTML lacks external link")
	} else if end := strings.Index(body[i:], ">"); end < 0 || !strings.Contains(body[i:i+end], `, opens on GitHub"`) {
		t.Errorf("/left workflow HTML external link aria-label lacks external notice")
	}
	if i := strings.Index(body, `href="#live-progress"`); i >= 0 {
		if end := strings.Index(body[i:], "</a>"); end > 0 && strings.Contains(body[i:i+end], "opens on GitHub") {
			t.Errorf("/left workflow HTML unexpectedly added external notice to internal link: %s", body[i:i+end])
		}
	}
	for _, bad := range []string{"<script>cover", "\u202e"} {
		if strings.Contains(body, bad) {
			t.Errorf("/left workflow HTML leaked %q", bad)
		}
	}
}

func TestWorkflowReviewRegressionsAndRetryCaption(t *testing.T) {
	t.Parallel()
	// T1: Owner reset/retry scopes Runs and RunLeft to the current attempt.
	resetAt := now.Add(-10 * time.Minute)
	postReset := record("KW-T1", store.Found, "Reset after run", "reset by the owner")
	postReset.Replans = 0
	postReset.Runs = []store.Run{
		{Stage: "plan", Outcome: "planned", FinishedAt: now.Add(-2 * time.Hour)},
		{TaskID: "KW-T1-old", Stage: "run", Outcome: string(task.Failed), Rounds: 2, Reviews: 1, FinishedAt: now.Add(-time.Hour)},
	}
	postReset.History = []store.Event{
		{At: now.Add(-3 * time.Hour), To: store.Found, Why: "found"},
		{At: now.Add(-2 * time.Hour), From: store.Found, To: store.Triaged},
		{At: now.Add(-90 * time.Minute), From: store.Triaged, To: store.Queued},
		{At: now.Add(-time.Hour), From: store.Queued, To: store.Waiting, Why: "failed"},
		{At: resetAt, From: store.Waiting, To: store.Found, Why: "reset by the owner"},
	}
	staleLeft := &RunLeft{
		TaskID:  "KW-T1-old",
		Outcome: string(task.Failed),
		Checks:  []LeftCheck{{Name: "test", OK: false}},
		Rounds:  []RoundSummary{{N: 1, Checks: []LeftCheck{{Name: "test", OK: false}}}, {N: 2}},
	}
	wfFoundAfterReset := BuildWorkflow(Row{Record: postReset}, staleLeft)
	for _, id := range []string{"agent", "checks", "review"} {
		if got := stageByID(t, wfFoundAfterReset, id); got.State != StageTodo || got.Href != "" {
			t.Errorf("post-reset Found stage %s = %+v, want todo without stale href", id, got)
		}
	}
	if c := cycleByID(t, wfFoundAfterReset, "check-fix"); c.State != CycleUnused || c.Count != 0 {
		t.Errorf("post-reset check-fix = %+v, want unused 0", c)
	}

	// Post-reset triage failure does not inherit pre-reset "plan" stage run.
	waitAfterReset := postReset
	waitAfterReset.Reason = "triage stalled"
	waitAfterReset.State = store.Waiting
	waitAfterReset.History = append(append([]store.Event(nil), postReset.History...), store.Event{
		At: now.Add(-5 * time.Minute), From: store.Found, To: store.Waiting, Why: "triage stalled",
	})
	wfWaitTriageAfterReset := BuildWorkflow(Row{Record: waitAfterReset}, staleLeft)
	if got := stageByID(t, wfWaitTriageAfterReset, "triage"); got.State != StageNeed || got.Caption != "triage failed" {
		t.Errorf("post-reset triage wait = %+v", got)
	}
	if got := stageByID(t, wfWaitTriageAfterReset, "plan"); got.State != StageTodo {
		t.Errorf("post-reset plan should stay todo, got %+v", got)
	}

	// Zero-timestamp retry event still isolates pre-retry runs; post-reset run re-enables worker evidence.
	zeroRetry := postReset
	zeroRetry.History = append([]store.Event(nil), postReset.History...)
	zeroRetry.History[len(zeroRetry.History)-1] = store.Event{From: store.Waiting, To: store.Found, Why: "retried by the owner"}
	if got := stageByID(t, BuildWorkflow(Row{Record: zeroRetry}, staleLeft), "agent"); got.State != StageTodo {
		t.Errorf("zero-At retry agent = %+v, want todo", got)
	}
	afterNewRun := postReset
	afterNewRun.State = store.Published
	afterNewRun.PR = 201
	afterNewRun.Runs = append(append([]store.Run(nil), postReset.Runs...), store.Run{
		TaskID: "KW-T1-new", Stage: "run", Outcome: string(task.ReadyForPR), Rounds: 1, FinishedAt: now.Add(-time.Minute),
	})
	afterNewRun.History = append(append([]store.Event(nil), postReset.History...),
		store.Event{At: now.Add(-5 * time.Minute), From: store.Found, To: store.Queued},
		store.Event{At: now.Add(-time.Minute), From: store.Queued, To: store.Published},
	)
	if got := stageByID(t, BuildWorkflow(Row{Record: afterNewRun}, &RunLeft{TaskID: "KW-T1-new", Outcome: string(task.ReadyForPR)}), "agent"); got.State != StageDone || got.Caption != "1 round" {
		t.Errorf("new attempt worker run agent = %+v", got)
	}

	// T2: Adoption-only Published / Merged records without worker evidence do not claim worker verification.
	adoptedNoRun := store.Record{
		ID:     "pr-101",
		State:  store.Published,
		Source: "github-pr:o/r",
		Ticket: tickets.Ticket{Source: "github-pr", Key: "o/r#101", Title: "Adopted only", Repo: "o/r"},
		PR:     101,
		PRURL:  "https://github.com/o/r/pull/101",
		History: []store.Event{
			{To: store.Published, Why: "adopted"},
		},
	}
	wfAdoptedOnly := BuildWorkflow(Row{Record: adoptedNoRun}, nil)
	for _, id := range []string{"agent", "checks", "review"} {
		if got := stageByID(t, wfAdoptedOnly, id); got.State != StageSkipped || got.Caption != "adopted PR" {
			t.Errorf("adopted-only %s = %+v, want skipped adopted PR", id, got)
		}
	}
	if got := stageByID(t, wfAdoptedOnly, "open_pr"); got.State != StageActive || got.Caption != "#101 · open" {
		t.Errorf("adopted-only open_pr = %+v", got)
	}

	mergedNoRun := record("KW-T2", store.Merged, "Merged without worker run", "merged externally")
	mergedNoRun.PR = 102
	mergedNoRun.History = []store.Event{{To: store.Found}, {From: store.Found, To: store.Merged}}
	wfMergedNoRun := BuildWorkflow(Row{Record: mergedNoRun}, nil)
	for _, id := range []string{"agent", "checks", "review"} {
		if got := stageByID(t, wfMergedNoRun, id); got.State != StageSkipped || got.Caption != "no worker run" {
			t.Errorf("merged-no-run %s = %+v, want skipped no worker run", id, got)
		}
	}

	// T3: Preserve zero counts from available RunLeft.Rounds trajectory instead of inferRun* fallback.
	zeroCheckFromRounds := record("KW-T3a", store.Waiting, "Stopped in agent on r2", "agent failed")
	zeroCheckFromRounds.Task = task.Task{ID: "KW-T3a", Budget: repoconfig.Budget{MaxReviews: 3}}
	zeroCheckFromRounds.Runs = []store.Run{{
		TaskID: "KW-T3a", Stage: "run", Outcome: string(task.Failed), Rounds: 2, Reviews: 1, FinishedAt: now,
	}}
	zeroCheckFromRounds.History = []store.Event{{To: store.Queued}, {From: store.Queued, To: store.Waiting}}
	wfZeroCheck := BuildWorkflow(Row{Record: zeroCheckFromRounds}, &RunLeft{
		TaskID:  "KW-T3a",
		Outcome: string(task.Failed),
		Rounds: []RoundSummary{
			{N: 1, Checks: []LeftCheck{{Name: "test", OK: true}}, Review: &LeftReview{Clean: false, Blocking: 1}},
			{N: 2},
		},
	})
	if c := cycleByID(t, wfZeroCheck, "check-fix"); c.State != CycleUnused || c.Count != 0 {
		t.Errorf("available rounds zero check-fix = %+v, want 0", c)
	}
	if c := cycleByID(t, wfZeroCheck, "review-fix"); c.State != CycleUsed || c.Count != 1 {
		t.Errorf("available rounds review-fix = %+v, want 1", c)
	}

	zeroRevFromRounds := record("KW-T3b", store.Merged, "Clean review rounds", "merged")
	zeroRevFromRounds.PR = 103
	zeroRevFromRounds.Task = task.Task{ID: "KW-T3b", Budget: repoconfig.Budget{MaxReviews: 3}}
	zeroRevFromRounds.Runs = []store.Run{{
		TaskID: "KW-T3b", Stage: "run", Outcome: string(task.ReadyForPR), Rounds: 2, Reviews: 2, FinishedAt: now,
	}}
	zeroRevFromRounds.History = []store.Event{{To: store.Queued}, {From: store.Queued, To: store.Merged}}
	wfZeroRev := BuildWorkflow(Row{Record: zeroRevFromRounds}, &RunLeft{
		TaskID:  "KW-T3b",
		Outcome: string(task.ReadyForPR),
		Rounds: []RoundSummary{
			{N: 1, Checks: []LeftCheck{{Name: "test", OK: false}}},
			{N: 2, Checks: []LeftCheck{{Name: "test", OK: true}}, Review: &LeftReview{Clean: true}},
		},
	})
	if c := cycleByID(t, wfZeroRev, "review-fix"); c.State != CycleUnused || c.Count != 0 {
		t.Errorf("available rounds zero review-fix = %+v, want 0", c)
	}
	if c := cycleByID(t, wfZeroRev, "check-fix"); c.State != CycleUsed || c.Count != 1 {
		t.Errorf("available rounds check-fix = %+v, want 1", c)
	}

	// T4: Approval -> Triaged -> Waiting stops at Plan; Triaged -> Approval -> Waiting stops at Approval.
	replanPlanFail := record("KW-T4a", store.Waiting, "Replan failed in planner", "replanned 1 time before retrying")
	replanPlanFail.History = []store.Event{
		{To: store.Found},
		{From: store.Found, To: store.Triaged},
		{From: store.Triaged, To: store.Approval},
		{From: store.Approval, To: store.Triaged, Why: "owner asked for changes"},
		{From: store.Triaged, To: store.Waiting, Why: "planner failed"},
		{From: store.Waiting, To: store.Waiting, Why: "noted"},
	}
	wfReplanPlanFail := BuildWorkflow(Row{Record: replanPlanFail}, nil)
	if got := stageByID(t, wfReplanPlanFail, "plan"); got.State != StageNeed || got.Caption != "planning failed" {
		t.Errorf("replanPlanFail plan = %+v, want need/planning failed", got)
	}
	if got := stageByID(t, wfReplanPlanFail, "approval"); got.State != StageTodo {
		t.Errorf("replanPlanFail approval = %+v, want todo", got)
	}

	approvalStop := record("KW-T4b", store.Waiting, "Stopped in approval", "needs owner")
	approvalStop.History = []store.Event{
		{To: store.Found},
		{From: store.Found, To: store.Triaged},
		{From: store.Triaged, To: store.Approval},
		{From: store.Approval, To: store.Waiting, Why: "replan cap"},
	}
	if got := stageByID(t, BuildWorkflow(Row{Record: approvalStop}, nil), "approval"); got.State != StageNeed || got.Caption != "approval stopped" {
		t.Errorf("approvalStop approval = %+v, want need/approval stopped", got)
	}

	replanFoundStop := record("KW-T4c", store.Waiting, "Replan via found", "stalled")
	replanFoundStop.History = []store.Event{
		{To: store.Found},
		{From: store.Found, To: store.Triaged},
		{From: store.Triaged, To: store.Approval},
		{From: store.Approval, To: store.Found, Why: "re-triage"},
		{From: store.Found, To: store.Waiting, Why: "stalled"},
	}
	if got := stageByID(t, BuildWorkflow(Row{Record: replanFoundStop}, nil), "triage"); got.State != StageNeed || got.Caption != "triage failed" {
		t.Errorf("replanFoundStop triage = %+v, want need/triage failed", got)
	}

	planRunStop := record("KW-T4d", store.Waiting, "Plan run fail", "stopped")
	planRunStop.Runs = []store.Run{{Stage: "plan", Outcome: "failed"}}
	if got := stageByID(t, BuildWorkflow(Row{Record: planRunStop}, nil), "plan"); got.State != StageNeed || got.Caption != "planning failed" {
		t.Errorf("planRunStop plan = %+v, want need/planning failed", got)
	}

	// Change A harmonization: Queued retry cooldown caption.
	retrying := record("KW-RETRY", store.Queued, "Cooldown retry", "queued")
	retrying.History = []store.Event{{To: store.Queued}}
	if got := stageByID(t, BuildWorkflow(Row{Record: retrying, RetryIn: "2m"}, nil), "agent"); got.State != StageActive || got.Caption != "retrying in 2m" {
		t.Errorf("queued retry cooldown agent = %+v", got)
	}

	// F2: Failed check in latest RunLeft stays visible as failed Checks even when Published.
	pubFailed := record("KW-F2", store.Published, "Published check fail", "fix round 1 cooldown")
	pubFailed.PR, pubFailed.PRURL = 50, "https://github.com/o/r/pull/50"
	pubFailed.Runs = []store.Run{{TaskID: "kodalitywasm-pr50-r1", Stage: "fix", Outcome: string(task.Failed), Rounds: 1}}
	wfPubFail := BuildWorkflow(Row{Record: pubFailed}, &RunLeft{
		TaskID:  "kodalitywasm-pr50-r1",
		Outcome: string(task.Failed),
		Failed:  "lint",
		Checks:  []LeftCheck{{Name: "lint", OK: false}},
	})
	if got := stageByID(t, wfPubFail, "checks"); got.State != StageNeed || got.Tone != "fail" || got.Caption != "lint failed" {
		t.Errorf("published failed checks = %+v, want need/fail/lint failed", got)
	}
	if got := stageByID(t, wfPubFail, "agent"); got.State != StageDone {
		t.Errorf("published failed agent = %+v, want done", got)
	}
	if got := stageByID(t, wfPubFail, "review"); got.State != StageTodo {
		t.Errorf("published failed review = %+v, want todo", got)
	}
	wfPubCleared := BuildWorkflow(Row{Record: pubFailed}, &RunLeft{
		TaskID:  "kodalitywasm-pr50-r2",
		Outcome: string(task.ReadyForPR),
		Checks:  []LeftCheck{{Name: "lint", OK: true}},
	})
	if got := stageByID(t, wfPubCleared, "checks"); got.State != StageDone || got.Caption != "1/1 passed" {
		t.Errorf("published cleared checks = %+v, want done/1/1 passed", got)
	}

	// F3: countPRFixRounds deduplicates fix TaskIDs and lets explicit rounds win over run totals.
	dedupRetry := record("KW-F3a", store.Fixing, "Same fix TaskID retried", "fixing")
	dedupRetry.PR = 51
	dedupRetry.Runs = []store.Run{
		{TaskID: "KW-F3a", Stage: "run", Outcome: string(task.ReadyForPR)},
		{TaskID: "kodalitywasm-pr51-r1", Stage: "fix", Outcome: string(task.Failed)},
		{TaskID: "kodalitywasm-pr51-r1", Stage: "fix", Outcome: string(task.ReadyForPR)},
		{Stage: "fix", Outcome: string(task.Failed)},
	}
	if c := cycleByID(t, BuildWorkflow(Row{Record: dedupRetry, Running: true}, nil), "pr-fix"); c.Count != 1 || c.Badge != "PR fix r1" {
		t.Errorf("pr-fix dedup retry = %+v, want count=1 / PR fix r1", c)
	}

	unnumbered := record("KW-F3b", store.Fixing, "Unnumbered distinct fix TaskIDs", "fixing")
	unnumbered.PR = 52
	unnumbered.Runs = []store.Run{
		{TaskID: "KW-F3b", Stage: "run", Outcome: string(task.ReadyForPR)},
		{TaskID: "fix-alpha", Stage: "fix", Outcome: string(task.Failed)},
		{TaskID: "fix-alpha", Stage: "fix", Outcome: string(task.ReadyForPR)},
		{TaskID: "fix-beta", Stage: "fix", Outcome: string(task.Failed)},
	}
	if c := cycleByID(t, BuildWorkflow(Row{Record: unnumbered, Running: true}, nil), "pr-fix"); c.Count != 2 || c.Badge != "PR fix r2" {
		t.Errorf("pr-fix distinct unnumbered = %+v, want count=2 / PR fix r2", c)
	}

	// T1 (PR review): Published during retry cooldown after a failed fix run derives stopped stage instead of settledOK.
	pubAgentFail := record("KW-PR25-T1a", store.Published, "Published agent fail", "the fix round failed: agent crashed; waiting 30s before planning the round again")
	pubAgentFail.PR, pubAgentFail.PRURL = 53, "https://github.com/o/r/pull/53"
	pubAgentFail.RetryAfter = now.Add(30 * time.Second)
	pubAgentFail.Runs = []store.Run{
		{TaskID: "KW-PR25-T1a", Stage: "run", Outcome: string(task.ReadyForPR), Rounds: 1},
		{TaskID: "kodalitywasm-pr53-r1", Stage: "fix", Outcome: string(task.Failed), Rounds: 1},
	}
	for _, left := range []*RunLeft{
		nil,
		{TaskID: "kodalitywasm-pr53-r1", Outcome: string(task.Failed), Reason: "agent crashed"},
	} {
		wf := BuildWorkflow(Row{Record: pubAgentFail, RetryIn: "30s"}, left)
		if got := stageByID(t, wf, "agent"); got.State != StageNeed || got.Tone != "fail" || got.Caption != "failed" {
			t.Errorf("published agent fail (left=%v) agent = %+v, want need/fail/failed", left != nil, got)
		}
		if got := stageByID(t, wf, "checks"); got.State != StageTodo {
			t.Errorf("published agent fail (left=%v) checks = %+v, want todo", left != nil, got)
		}
		if got := stageByID(t, wf, "review"); got.State != StageTodo {
			t.Errorf("published agent fail (left=%v) review = %+v, want todo", left != nil, got)
		}
		if got := stageByID(t, wf, "open_pr"); got.State != StageActive || got.Caption != "#53 · open" {
			t.Errorf("published agent fail (left=%v) open_pr = %+v, want active #53 · open", left != nil, got)
		}
	}

	pubGenericFail := pubAgentFail
	pubGenericFail.Reason = "fix round 1 cooldown"
	if got := stageByID(t, BuildWorkflow(Row{Record: pubGenericFail}, nil), "agent"); got.State != StageNeed || got.Tone != "fail" || got.Caption != "failed" {
		t.Errorf("published generic fail agent = %+v, want need/fail/failed", got)
	}

	pubReviewFail := pubAgentFail
	pubReviewFail.Reason = "the fix round failed: coderabbit findings after 3 reviews; waiting 30s before planning the round again"
	wfPubRevFail := BuildWorkflow(Row{Record: pubReviewFail}, &RunLeft{
		TaskID:  "kodalitywasm-pr53-r1",
		Outcome: string(task.Failed),
		Rounds:  []RoundSummary{{N: 1, Review: &LeftReview{Clean: false, Blocking: 1}}},
	})
	if got := stageByID(t, wfPubRevFail, "agent"); got.State != StageDone {
		t.Errorf("published review fail agent = %+v, want done", got)
	}
	if got := stageByID(t, wfPubRevFail, "checks"); got.State != StageDone {
		t.Errorf("published review fail checks = %+v, want done", got)
	}
	if got := stageByID(t, wfPubRevFail, "review"); got.State != StageNeed || got.Tone != "fail" {
		t.Errorf("published review fail review = %+v, want need/fail", got)
	}

	pubLeftQueue := record("KW-PR25-T1b", store.Published, "Published fix lost", "the fix round left the queue without a result; waiting 30s before planning the round again")
	pubLeftQueue.PR = 54
	pubLeftQueue.Runs = []store.Run{{TaskID: "KW-PR25-T1b", Stage: "run", Outcome: string(task.ReadyForPR), Rounds: 1}}
	wfLeftQueue := BuildWorkflow(Row{Record: pubLeftQueue}, nil)
	if got := stageByID(t, wfLeftQueue, "agent"); got.State != StageNeed || got.Tone != "fail" || got.Caption != "left queue" {
		t.Errorf("published left queue agent = %+v, want need/fail/left queue", got)
	}
	if got := stageByID(t, wfLeftQueue, "checks"); got.State != StageTodo {
		t.Errorf("published left queue checks = %+v, want todo", got)
	}

	verifiedNeedsHuman := record("KW-PR25-T1c", store.Verified, "Fix needs human", "the fix round needs a person: blocked")
	verifiedNeedsHuman.PR = 55
	verifiedNeedsHuman.Runs = []store.Run{{TaskID: "kodalitywasm-pr55-r1", Stage: "fix", Outcome: string(task.NeedsHuman), Rounds: 1}}
	if got := stageByID(t, BuildWorkflow(Row{Record: verifiedNeedsHuman}, nil), "agent"); got.State != StageNeed || got.Tone != "need" || got.Caption != "blocked" {
		t.Errorf("verified needs_human agent = %+v, want need/need/blocked", got)
	}
}

func TestWorkflowResetsOnClosedToFoundRePickup(t *testing.T) {
	t.Parallel()
	reopened := record("KW-REOPEN", store.Found, "Re-added AGY after drop", "assigned to the owner and labeled AGY")
	oldAt := now.Add(-3 * time.Hour)
	reopenAt := now.Add(-10 * time.Minute)
	reopened.History = []store.Event{
		{At: oldAt, To: store.Found, Why: "assigned to the owner and labeled AGY"},
		{At: oldAt.Add(time.Minute), From: store.Found, To: store.Triaged, Why: "triaged"},
		{At: oldAt.Add(2 * time.Minute), From: store.Triaged, To: store.Approval, Why: "asked"},
		{At: oldAt.Add(3 * time.Minute), From: store.Approval, To: store.Closed, Why: "dropped by the owner"},
		{At: reopenAt, From: store.Closed, To: store.Found, Why: "assigned to the owner and labeled AGY"},
	}
	reopened.Runs = []store.Run{
		{TaskID: "KW-REOPEN", Stage: "run", Outcome: string(task.Failed), FinishedAt: oldAt.Add(4 * time.Minute)},
	}
	wf := BuildWorkflow(Row{Record: reopened}, nil)
	if got := stageByID(t, wf, "triage"); got.State != StageTodo {
		t.Errorf("reopened triage stage = %+v, want todo after Closed->Found reset", got)
	}
	if got := stageByID(t, wf, "agent"); got.State != StageTodo {
		t.Errorf("reopened agent stage = %+v, want todo after Closed->Found reset", got)
	}
	if runs, reset := currentAttemptRuns(reopened.Runs, currentAttemptHistory(reopened.History)); !reset || len(runs) != 0 {
		t.Errorf("currentAttemptRuns = %+v, reset=%v; want empty/true", runs, reset)
	}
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
	published.Runs = []store.Run{{TaskID: "KW-MOD-4", Stage: "run", Outcome: string(task.ReadyForPR), Rounds: 1, Reviews: 1}}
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
		{TaskID: "KW-K1", Stage: "run", Outcome: string(task.ReadyForPR), Rounds: 1, Reviews: 1},
	}
	fullWF := BuildWorkflow(Row{Record: fullRec, Key: testKey}, &RunLeft{
		TaskID:  "KW-K1",
		Outcome: string(task.ReadyForPR),
		Checks:  []LeftCheck{{Name: "test", OK: true}},
		Rounds:  []RoundSummary{{N: 1, Review: &LeftReview{Clean: true}}},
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
		{Kind: KindGo, Label: "Go (0 tok)", Count: 5},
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
		Checks:  []LeftCheck{{Name: "test", OK: true}},
		Rounds:  []RoundSummary{{N: 1, Review: &LeftReview{Clean: true}}},
	})
	wantMCPLegend := []WorkflowLegendItem{
		{Kind: KindLLM, Label: "LLM", Count: 5},
		{Kind: KindGo, Label: "Go (0 tok)", Count: 4},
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
		Checks:  []LeftCheck{{Name: "test", OK: true}},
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
		{Kind: KindGo, Label: "Go (0 tok)", Count: 8},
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
		Checks:  []LeftCheck{{Name: "vet", OK: true}},
		Rounds:  []RoundSummary{{N: 1, Verdict: "clean 3-way merge"}},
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
	multiRoundRec.Runs = []store.Run{{TaskID: "KW-K4B-r1", Stage: "fix", Outcome: string(task.ReadyForPR), Rounds: 2, Reviews: 1}}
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

	// Pruned runs rely on store.Run.Reviews to distinguish zero-review runs from CLI-reviewed ones.
	prunedZeroRec := record("KW-K4C", store.Merged, "Merged clean merge", "merged")
	prunedZeroRec.PR = 13
	prunedZeroRec.Pruned = true
	prunedZeroRec.History = []store.Event{{From: store.Triaged, To: store.Queued}, {From: store.Queued, To: store.Merged}}
	prunedZeroRec.Runs = []store.Run{{TaskID: "KW-K4C-r1", Stage: "fix", Outcome: string(task.ReadyForPR), Rounds: 1, Reviews: 0}}
	if got := stageByID(t, BuildWorkflow(Row{Record: prunedZeroRec}, nil), "review"); got.State != StageSkipped || got.Caption != "0 reviews" || got.Kind != KindGo {
		t.Errorf("pruned zero-review = %+v, want skipped / 0 reviews / Go", got)
	}

	prunedReviewedRec := record("KW-K4D", store.Merged, "Merged reviewed fix", "without changing anything")
	prunedReviewedRec.PR = 14
	prunedReviewedRec.Pruned = true
	prunedReviewedRec.History = []store.Event{{From: store.Triaged, To: store.Queued}, {From: store.Queued, To: store.Merged}}
	prunedReviewedRec.Runs = []store.Run{{TaskID: "KW-K4D-r1", Stage: "fix", Outcome: string(task.ReadyForPR), Rounds: 2, Reviews: 1}}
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
	schedRec.Runs = []store.Run{{TaskID: "KW-K7", Stage: "run", Outcome: string(task.ReadyForPR), Rounds: 1, Reviews: 1}}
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
		{TaskID: "KW-ARIA-1", Stage: "run", Outcome: string(task.ReadyForPR), Rounds: 1, Reviews: 1},
	}
	wf := BuildWorkflow(Row{Record: rec, Key: testKey}, &RunLeft{
		TaskID:  "KW-ARIA-1",
		Outcome: string(task.ReadyForPR),
		Checks: []LeftCheck{
			{Name: "fmt", OK: true},
			{Name: "vet", OK: true},
			{Name: "test", OK: true},
		},
		Rounds: []RoundSummary{{N: 1, Review: &LeftReview{Clean: true}}},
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

func TestWorkflowDoneQueueHandoffTransitionsToPublisher(t *testing.T) {
	t.Parallel()
	queued := record("KW-D1", store.Queued, "Publishable done handoff", "queued")
	queued.Plan = "1. Ship"
	queued.History = []store.Event{
		{To: store.Found},
		{From: store.Found, To: store.Triaged},
		{From: store.Triaged, To: store.Approval},
		{From: store.Approval, To: store.Queued},
	}
	pubLeft := &RunLeft{
		TaskID:  "KW-D1",
		Outcome: string(task.ReadyForPR),
		Checks:  []LeftCheck{{Name: "test", OK: true}},
		Rounds: []RoundSummary{
			{N: 1, Checks: []LeftCheck{{Name: "test", OK: false}}, Verdict: "check test failed"},
			{N: 2, Checks: []LeftCheck{{Name: "test", OK: true}}, Review: &LeftReview{Clean: true}},
		},
	}

	wfSpin := BuildWorkflow(Row{Record: queued, Done: true, DoneTaskID: "KW-D1", Spinning: true, Key: testKey}, pubLeft)
	if got := stageByID(t, wfSpin, "agent"); got.State != StageDone || got.Caption != "2 rounds" {
		t.Errorf("done publishable agent = %+v, want done (2 rounds)", got)
	}
	if got := stageByID(t, wfSpin, "checks"); got.State != StageDone || got.Caption != "1/1 passed" {
		t.Errorf("done publishable checks = %+v, want done (1/1 passed)", got)
	}
	if got := stageByID(t, wfSpin, "review"); got.State != StageDone || got.Caption != "clean" {
		t.Errorf("done publishable review = %+v, want done (clean)", got)
	}
	if got := stageByID(t, wfSpin, "open_pr"); got.State != StageActive || got.Caption != "publishing" {
		t.Errorf("done publishable open_pr = %+v, want active (publishing)", got)
	}
	if got := moduleByID(t, wfSpin, "worker").State; got != "" {
		t.Errorf("done publishable worker module = %q, want empty", got)
	}
	if got := moduleByID(t, wfSpin, "validator").State; got != "" {
		t.Errorf("done publishable validator module = %q, want empty", got)
	}
	if got := moduleByID(t, wfSpin, "publisher").State; got != "active" {
		t.Errorf("done publishable publisher module = %q, want active", got)
	}
	if got := cycleByID(t, wfSpin, "check-fix"); got.State != CycleUsed || got.Count != 1 {
		t.Errorf("done publishable check-fix cycle = %+v, want used (1)", got)
	}

	// Paused during done/ handoff keeps Open PR at ready without active spinner.
	wfPaused := BuildWorkflow(Row{Record: queued, Done: true, DoneTaskID: "KW-D1"}, pubLeft)
	if got := stageByID(t, wfPaused, "open_pr"); got.State != StageTodo || got.Caption != "ready" {
		t.Errorf("paused done publishable open_pr = %+v, want todo (ready)", got)
	}

	// Unreviewed skip in done/ marks Review skipped (Go 0 tok) and lights publisher.
	unrevLeft := &RunLeft{TaskID: "KW-D1", Outcome: string(task.Unreviewed), Checks: []LeftCheck{{Name: "test", OK: true}}}
	wfUnrev := BuildWorkflow(Row{Record: queued, Done: true, DoneTaskID: "KW-D1", Spinning: true}, unrevLeft)
	if got := stageByID(t, wfUnrev, "review"); got.State != StageSkipped || got.Caption != "unreviewed" || got.Kind != KindGo {
		t.Errorf("done unreviewed review = %+v, want skipped / Go", got)
	}
	if got := stageByID(t, wfUnrev, "open_pr"); got.State != StageActive || got.Caption != "publishing" {
		t.Errorf("done unreviewed open_pr = %+v, want active (publishing)", got)
	}

	// Reset record whose first new worker run sits in done/ keeps its RunLeft.
	resetQueued := queued
	resetQueued.History = []store.Event{
		{At: now.Add(-time.Hour), From: store.Waiting, To: store.Found, Why: "reset by the owner"},
		{At: now.Add(-30 * time.Minute), From: store.Found, To: store.Queued},
	}
	wfResetDone := BuildWorkflow(Row{Record: resetQueued, Done: true, DoneTaskID: "KW-D1", Spinning: true}, pubLeft)
	if got := stageByID(t, wfResetDone, "open_pr"); got.State != StageActive || got.Caption != "publishing" {
		t.Errorf("reset done publishable open_pr = %+v, want active (publishing)", got)
	}

	// Branch-only (NoPR) schedule in done/ advances Merged to pushing (or ready when paused).
	noPR := queued
	noPR.NoPR = true
	wfNoPRSpin := BuildWorkflow(Row{Record: noPR, Done: true, DoneTaskID: "KW-D1", Spinning: true}, pubLeft)
	if got := stageByID(t, wfNoPRSpin, "open_pr"); got.State != StageTodo || got.Caption != "no PR" {
		t.Errorf("done NoPR open_pr = %+v, want todo (no PR)", got)
	}
	if got := stageByID(t, wfNoPRSpin, "merged"); got.State != StageActive || got.Caption != "pushing" {
		t.Errorf("done NoPR merged = %+v, want active (pushing)", got)
	}
	wfNoPRPaused := BuildWorkflow(Row{Record: noPR, Done: true, DoneTaskID: "KW-D1"}, pubLeft)
	if got := stageByID(t, wfNoPRPaused, "merged"); got.State != StageTodo || got.Caption != "ready" {
		t.Errorf("paused done NoPR merged = %+v, want todo (ready)", got)
	}

	// Fixing round in done/: matching TaskID settles pr-fix and lights publisher; stale prior-round RunLeft is ignored.
	fixing := record("KW-D3", store.Fixing, "Fix PR", "fix round 2: review")
	fixing.PR = 42
	fixing.Task = task.Task{ID: "KW-D3-r2", Kind: task.KindResolve, PR: &task.PullRequest{Number: 42, Round: 2}}
	fixing.Runs = []store.Run{{TaskID: "KW-D3-r1", Stage: "fix", Outcome: string(task.ReadyForPR), Rounds: 3, Reviews: 2}}
	fixing.History = []store.Event{
		{From: store.Queued, To: store.Published},
		{From: store.Published, To: store.Fixing, Why: "fix round 2: review"},
	}
	wfFixDone := BuildWorkflow(Row{Record: fixing, Done: true, DoneTaskID: "KW-D3-r2", Spinning: true}, &RunLeft{
		TaskID:  "KW-D3-r2",
		Outcome: string(task.ReadyForPR),
		Checks:  []LeftCheck{{Name: "test", OK: true}},
		Rounds:  []RoundSummary{{N: 1, Review: &LeftReview{Clean: true}}},
	})
	if got := stageByID(t, wfFixDone, "open_pr"); got.State != StageActive || got.Caption != "publishing" {
		t.Errorf("done fixing open_pr = %+v, want active (publishing)", got)
	}
	if got := cycleByID(t, wfFixDone, "pr-fix"); got.State != CycleUsed || got.Badge != "PR fix r2" {
		t.Errorf("done fixing pr-fix = %+v, want used (PR fix r2)", got)
	}

	wfFixStale := BuildWorkflow(Row{Record: fixing, Done: true, DoneTaskID: "KW-D3-r2", Spinning: true}, &RunLeft{
		TaskID:  "KW-D3-r1",
		Outcome: string(task.ReadyForPR),
		Rounds: []RoundSummary{
			{N: 1, Checks: []LeftCheck{{Name: "vet", OK: false}}, Verdict: "check vet failed"},
			{N: 2, Review: &LeftReview{Clean: false, Blocking: 1}},
			{N: 3, Review: &LeftReview{Clean: true}},
		},
	})
	if got := stageByID(t, wfFixStale, "agent"); got.State != StageActive || got.Caption != "finishing" {
		t.Errorf("stale-left done fixing agent = %+v, want active (finishing)", got)
	}
	if got := stageByID(t, wfFixStale, "open_pr"); got.State != StageDone || got.Caption != "#42" {
		t.Errorf("stale-left done fixing open_pr = %+v, want done (#42)", got)
	}
	if got := cycleByID(t, wfFixStale, "pr-fix"); got.State != CycleActive {
		t.Errorf("stale-left done fixing pr-fix = %+v, want active", got)
	}
	if got := cycleByID(t, wfFixStale, "check-fix"); got.Count != 0 {
		t.Errorf("stale-left done fixing check-fix count = %d, want 0", got.Count)
	}
	if got := cycleByID(t, wfFixStale, "review-fix"); got.Count != 0 {
		t.Errorf("stale-left done fixing review-fix count = %d, want 0", got.Count)
	}

	// Non-publishable done/ outcomes keep reached stage finishing (or finished when paused) without jumping backwards.
	wfRevFail := BuildWorkflow(Row{Record: queued, Done: true, DoneTaskID: "KW-D1", Spinning: true}, &RunLeft{
		TaskID:  "KW-D1",
		Outcome: string(task.NeedsHuman),
		Rounds:  []RoundSummary{{N: 1, Review: &LeftReview{Clean: false, Blocking: 2}}},
	})
	if got := stageByID(t, wfRevFail, "review"); got.State != StageActive || got.Caption != "finishing" {
		t.Errorf("done review-stop review = %+v, want active (finishing)", got)
	}
	wfCheckFailPaused := BuildWorkflow(Row{Record: queued, Done: true, DoneTaskID: "KW-D1"}, &RunLeft{
		TaskID:  "KW-D1",
		Outcome: string(task.Failed),
		Failed:  "vet",
	})
	if got := stageByID(t, wfCheckFailPaused, "agent"); got.State != StageDone {
		t.Errorf("paused done check-stop agent = %+v, want done", got)
	}
	if got := stageByID(t, wfCheckFailPaused, "checks"); got.State != StageTodo || got.Caption != "finished" {
		t.Errorf("paused done check-stop checks = %+v, want todo (finished)", got)
	}
	wfAgentStop := BuildWorkflow(Row{Record: queued, Done: true, DoneTaskID: "KW-D1", Spinning: true}, &RunLeft{
		TaskID:  "KW-D1",
		Outcome: string(task.Cancelled),
		Rounds:  []RoundSummary{{N: 1}},
	})
	if got := stageByID(t, wfAgentStop, "agent"); got.State != StageActive || got.Caption != "finishing" {
		t.Errorf("done agent-stop agent = %+v, want active (finishing)", got)
	}

	// Incomplete review and post-check credential stop use dl.Reason / final-round evidence while row.Reason is still "queued".
	wfRevIncomplete := BuildWorkflow(Row{Record: queued, Done: true, DoneTaskID: "KW-D1", Spinning: true}, &RunLeft{
		TaskID:  "KW-D1",
		Outcome: string(task.Failed),
		Reason:  "review stream truncated",
		Checks:  []LeftCheck{{Name: "test", OK: true}},
		Rounds:  []RoundSummary{{N: 1, Checks: []LeftCheck{{Name: "test", OK: true}}, Review: &LeftReview{Incomplete: "stream ended early"}}},
	})
	if got := stageByID(t, wfRevIncomplete, "review"); got.State != StageActive || got.Caption != "finishing" {
		t.Errorf("done incomplete-review review = %+v, want active (finishing)", got)
	}
	wfCredStop := BuildWorkflow(Row{Record: queued, Done: true, DoneTaskID: "KW-D1", Spinning: true}, &RunLeft{
		TaskID:  "KW-D1",
		Outcome: string(task.NeedsHuman),
		Reason:  "added credential in config.go (GitHub token)",
	})
	if got := stageByID(t, wfCredStop, "checks"); got.State != StageActive || got.Caption != "finishing" {
		t.Errorf("done credential-stop checks = %+v, want active (finishing)", got)
	}
}

func TestWorkflowActiveRunAndCheckpointKeptCaption(t *testing.T) {
	t.Parallel()
	// Active Continue pass uses current pass cycle counters, active stage highlight, and executor kind.
	rec := record("KW-MP1", store.Queued, "Active continue pass", "running")
	rec.Plan = "1. Fix bug"
	rec.Task = task.Task{ID: "KW-MP1", Kind: task.KindNew, Resume: true}
	rec.Runs = []store.Run{{TaskID: "KW-MP1", Stage: "run", Mode: "implementing", Outcome: string(task.Failed), Rounds: 4, Reviews: 2}}
	live := &RunProgress{
		TaskID:        "KW-MP1",
		Resume:        true,
		Mode:          "continue",
		Stage:         string(task.StageChecks),
		Round:         1,
		CheckFixes:    0,
		MaxCheckFixes: 3,
		ReviewsUsed:   0,
		MaxReviews:    3,
		CurrentCheck:  "go test",
		CheckIndex:    1,
		CheckTotal:    2,
	}
	priorLeft := &RunLeft{
		TaskID:  "KW-MP1",
		Outcome: string(task.Failed),
		Rounds: []RoundSummary{
			{N: 1, Checks: []LeftCheck{{Name: "test", OK: false}}, Verdict: "check test failed"},
			{N: 2, Review: &LeftReview{Clean: false, Blocking: 1}},
			{N: 3, Review: &LeftReview{Clean: false, Blocking: 1}},
		},
	}
	wf := BuildWorkflow(Row{Record: rec, LiveRun: live, Running: true, Key: testKey}, priorLeft)
	if got := stageByID(t, wf, "checks"); got.State != StageActive || got.Kind != KindGo {
		t.Errorf("active checks stage = %+v, want active Go", got)
	}
	if got := cycleByID(t, wf, "check-fix"); got.Count != 0 {
		t.Errorf("active pass check-fix count = %d, want 0 (not stale prior pass)", got.Count)
	}
	if got := cycleByID(t, wf, "review-fix"); got.Count != 0 {
		t.Errorf("active pass review-fix count = %d, want 0 (not stale prior pass)", got.Count)
	}

	// Waiting record paused with saved checkpoint preserved shows checkpoint kept caption.
	paused := record("KW-MP2", store.Waiting, "Checkpoint preserved", "paused with saved checkpoint preserved: agent exited 2")
	paused.Task = task.Task{ID: "KW-MP2", Kind: task.KindNew}
	paused.Runs = []store.Run{{TaskID: "KW-MP2", Stage: "run", Outcome: string(task.Failed), Rounds: 1}}
	wfPaused := BuildWorkflow(Row{Record: paused, Continuable: true}, nil)
	if got := stageByID(t, wfPaused, "agent"); got.State != StageNeed || got.Caption != "checkpoint kept · Continue" {
		t.Errorf("checkpoint-kept agent stage = %+v, want need (checkpoint kept · Continue)", got)
	}
}

func TestWorkflowCombinedFoundPlanningPassAndEditRestartStop(t *testing.T) {
	t.Parallel()
	// State == Found with LivePlan.Stage == "planning" highlights both Triage and Plan as active.
	rec := record("KW-COMB", store.Found, "Combined pass", "found")
	wf := BuildWorkflow(Row{
		Record: rec,
		LivePlan: &PlanProgress{
			Stage:          "planning",
			StepIndex:      intPtr(3),
			StepTool:       "read_file",
			StepBreadcrumb: "step 3 · read_file",
		},
	}, nil)
	if got := stageByID(t, wf, "triage"); got.State != StageActive || got.Caption != "step 3 · read_file" {
		t.Errorf("combined found triage = %+v, want active", got)
	}
	if got := stageByID(t, wf, "plan"); got.State != StageActive || got.Caption != "step 3 · read_file" {
		t.Errorf("combined found plan = %+v, want active", got)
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

	// Stopping in Found after Approval -> Found edit restart stops at triage even when an earlier plan run exists.
	restarted := record("KW-COMB2", store.Waiting, "Cancelled after edit", "cancelled by the owner")
	restarted.Runs = []store.Run{{Stage: "plan", Outcome: "planned"}}
	restarted.History = []store.Event{
		{To: store.Found, Why: "found"},
		{From: store.Found, To: store.Planned, Why: "planned with 0 open questions"},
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

func TestWorkflowHydratorPodStatesConnectorsAndGuards(t *testing.T) {
	t.Parallel()

	connState := func(hyd WorkflowHydrator, id string) string {
		for _, c := range hyd.Connectors {
			if c.ID == id {
				return c.State
			}
		}
		return ""
	}

	// 1. Live Found hydration with step progress keeps Triage & Plan pending ("waiting hydrate") and illuminates pod + connectors.
	foundRec := record("KW-HYD-1", store.Found, "Hydrate links", "hydrating context")
	idx := 2
	wfLiveStep := BuildWorkflow(Row{
		Record:   foundRec,
		Spinning: true,
		Hydration: HydrationInfo{
			HasBundle:   true,
			NativeItems: 3,
			StagedFiles: 2,
			TotalLinks:  2,
			MCPTools:    3,
		},
		LivePlan: &PlanProgress{
			Stage:          "hydrating",
			StepIndex:      &idx,
			StepTool:       "read_file",
			StepBreadcrumb: "step 2 · read_file",
		},
	}, nil)
	if wfLiveStep.Hydrator.State != "active" {
		t.Errorf("live step Hydrator.State = %q, want active", wfLiveStep.Hydrator.State)
	}
	if n := wfLiveStep.Hydrator.Native; n.State != StageDone || n.Caption != "3 items · 2 files" {
		t.Errorf("live Native = %+v, want done (3 items · 2 files)", n)
	}
	if m := wfLiveStep.Hydrator.MCP; m.State != StageActive || m.Kind != KindLLM || m.Caption != "step 2 · read_file" {
		t.Errorf("live MCP = %+v, want active LLM step caption", m)
	}
	if connState(wfLiveStep.Hydrator, "call") != "active" || connState(wfLiveStep.Hydrator, "return") != "active" {
		t.Errorf("live connectors = %+v, want active/active", wfLiveStep.Hydrator.Connectors)
	}
	if got := stageByID(t, wfLiveStep, "triage"); got.State != StageTodo || got.Caption != "waiting hydrate" {
		t.Errorf("triage during live hydrate = %+v, want todo (waiting hydrate)", got)
	}
	if got := stageByID(t, wfLiveStep, "plan"); got.State != StageTodo || got.Caption != "waiting hydrate" {
		t.Errorf("plan during live hydrate = %+v, want todo (waiting hydrate)", got)
	}
	if !strings.Contains(wfLiveStep.Summary, "Hydrator MCP (active)") {
		t.Errorf("Summary during live hydrate = %q, want hydrator note", wfLiveStep.Summary)
	}

	// 2. Live Triaged hydration (rehydrate on edit/replan) with links count and default "hydrating" caption.
	triagedRec := record("KW-HYD-2", store.Triaged, "Rehydrate before plan", "hydrating")
	wfLiveLinks := BuildWorkflow(Row{
		Record:   triagedRec,
		Spinning: true,
		Hydration: HydrationInfo{
			HasBundle:     true,
			StagedFiles:   1,
			TotalLinks:    3,
			HydratedLinks: 1,
			MCPTools:      2,
		},
		LivePlan: &PlanProgress{Stage: "hydrate"},
	}, nil)
	if wfLiveLinks.Hydrator.Native.Caption != "1 file" {
		t.Errorf("Native 1 file caption = %q, want 1 file", wfLiveLinks.Hydrator.Native.Caption)
	}
	if wfLiveLinks.Hydrator.MCP.Caption != "1/3 links" {
		t.Errorf("MCP live links caption = %q, want 1/3 links", wfLiveLinks.Hydrator.MCP.Caption)
	}
	if got := stageByID(t, wfLiveLinks, "plan"); got.State != StageTodo || got.Caption != "waiting hydrate" {
		t.Errorf("plan during Triaged live hydrate = %+v, want todo (waiting hydrate)", got)
	}
	wfLiveBlank := BuildWorkflow(Row{
		Record:   foundRec,
		Spinning: true,
		LivePlan: &PlanProgress{Stage: "hydrating"},
	}, nil)
	if wfLiveBlank.Hydrator.MCP.Caption != "hydrating" {
		t.Errorf("MCP live blank caption = %q, want hydrating", wfLiveBlank.Hydrator.MCP.Caption)
	}

	// 3. Soft-failure / warning states: non-blocking amber StageNeed with StateLabel "warning" and pod State "warn".
	warnCases := []struct {
		name string
		hyd  HydrationInfo
		runs []store.Run
		want string
	}{
		{
			name: "partial links warn",
			hyd:  HydrationInfo{HasBundle: true, NativeItems: 1, TotalLinks: 3, HydratedLinks: 1, LinkWarnings: 2, MCPTools: 2},
			want: "1/3 · warn",
		},
		{
			name: "link warnings only",
			hyd:  HydrationInfo{HasBundle: true, LinkWarnings: 1, MCPTools: 2},
			want: "1 link warn",
		},
		{
			name: "mcp warnings only",
			hyd:  HydrationInfo{HasBundle: true, MCPWarnings: 2, MCPTools: 2},
			want: "2 warnings",
		},
		{
			name: "failed hydrate run soft failure",
			hyd:  HydrationInfo{HasBundle: true, MCPTools: 2},
			runs: []store.Run{{Stage: "hydrate", Outcome: "failed"}},
			want: "soft failure",
		},
	}
	for _, tc := range warnCases {
		r := record("KW-HYD-W", store.Planned, "Warn case", "planned")
		r.Runs = tc.runs
		wfW := BuildWorkflow(Row{Record: r, Hydration: tc.hyd}, nil)
		if wfW.Hydrator.State != "warn" {
			t.Errorf("%s Hydrator.State = %q, want warn", tc.name, wfW.Hydrator.State)
		}
		if m := wfW.Hydrator.MCP; m.State != StageNeed || m.Tone != "need" || m.StateLabel != "warning" || m.Kind != KindLLM || m.Caption != tc.want {
			t.Errorf("%s MCP = %+v, want need/warning LLM %q", tc.name, m, tc.want)
		}
		if connState(wfW.Hydrator, "call") != "done" || connState(wfW.Hydrator, "return") != "warn" {
			t.Errorf("%s connectors = %+v, want call=done return=warn", tc.name, wfW.Hydrator.Connectors)
		}
		if !strings.Contains(wfW.Summary, "hydrator MCP warning") {
			t.Errorf("%s Summary = %q, want hydrator soft warning", tc.name, wfW.Summary)
		}
	}

	// 4. Done variants (links, mcp items, unchanged run, default hydrated) and pruned/disabled/todo/not-run variants.
	doneCases := []struct {
		name string
		hyd  HydrationInfo
		runs []store.Run
		want string
	}{
		{"links", HydrationInfo{HasBundle: true, TotalLinks: 2, HydratedLinks: 2, MCPTools: 2}, nil, "2/2 links"},
		{"mcp items", HydrationInfo{HasBundle: true, MCPItems: 2, MCPTools: 2}, nil, "2 items"},
		{"unchanged", HydrationInfo{HasBundle: true, MCPTools: 2}, []store.Run{{Stage: "hydrate", Outcome: "unchanged"}}, "unchanged"},
		{"hydrated run", HydrationInfo{HasBundle: true, MCPTools: 2}, []store.Run{{Stage: "hydrate", Outcome: "hydrated"}}, "hydrated"},
	}
	for _, tc := range doneCases {
		r := record("KW-HYD-D", store.Planned, "Done case", "planned")
		r.Runs = tc.runs
		wfD := BuildWorkflow(Row{Record: r, Hydration: tc.hyd}, nil)
		if m := wfD.Hydrator.MCP; m.State != StageDone || m.Kind != KindLLM || m.Caption != tc.want {
			t.Errorf("%s MCP = %+v, want done LLM %q", tc.name, m, tc.want)
		}
		if connState(wfD.Hydrator, "return") != "done" {
			t.Errorf("%s return connector = %q, want done", tc.name, connState(wfD.Hydrator, "return"))
		}
	}

	// 5. Skipped, pending, disabled, and pruned cases.
	prunedRec := record("KW-HYD-P", store.Merged, "Pruned record", "merged")
	prunedRec.Pruned = true
	wfPruned := BuildWorkflow(Row{Record: prunedRec, Hydration: HydrationInfo{MCPTools: 2}}, nil)
	if n := wfPruned.Hydrator.Native; n.State != StageDone || n.Caption != "pruned" {
		t.Errorf("pruned Native = %+v, want done (pruned)", n)
	}
	if m := wfPruned.Hydrator.MCP; m.State != StageSkipped || m.Kind != KindGo || m.Caption != "no links" {
		t.Errorf("pruned MCP = %+v, want skipped Go (no links)", m)
	}

	schedRec := record("KW-HYD-S", store.Found, "Schedule run", "found")
	schedRec.Source = "schedule:daily"
	schedRec.Ticket.Source = "schedule"
	wfSched := BuildWorkflow(Row{Record: schedRec}, nil)
	if wfSched.Hydrator.Native.State != StageSkipped || wfSched.Hydrator.Native.Caption != "schedule" {
		t.Errorf("schedule Native = %+v, want skipped (schedule)", wfSched.Hydrator.Native)
	}
	if wfSched.Hydrator.MCP.State != StageSkipped || wfSched.Hydrator.MCP.Kind != KindGo || wfSched.Hydrator.MCP.Caption != "schedule" {
		t.Errorf("schedule MCP = %+v, want skipped Go (schedule)", wfSched.Hydrator.MCP)
	}
	if connState(wfSched.Hydrator, "call") != "unused" || connState(wfSched.Hydrator, "return") != "unused" {
		t.Errorf("schedule connectors = %+v, want unused/unused", wfSched.Hydrator.Connectors)
	}

	adoptedRec := record("KW-HYD-A", store.Published, "Adopted PR", "watching")
	adoptedRec.Source = "github-pr:owner/repo"
	adoptedRec.Ticket.Source = "github-pr"
	adoptedRec.History = []store.Event{{At: now.Add(-time.Hour), To: store.Published, Why: "adopted"}}
	wfAdopted := BuildWorkflow(Row{Record: adoptedRec}, nil)
	if wfAdopted.Hydrator.Native.State != StageSkipped || wfAdopted.Hydrator.Native.Caption != "adopted PR" {
		t.Errorf("adopted Native = %+v, want skipped (adopted PR)", wfAdopted.Hydrator.Native)
	}
	if wfAdopted.Hydrator.MCP.State != StageSkipped || wfAdopted.Hydrator.MCP.Caption != "adopted PR" {
		t.Errorf("adopted MCP = %+v, want skipped (adopted PR)", wfAdopted.Hydrator.MCP)
	}

	wfDisabled := BuildWorkflow(Row{
		Record:    foundRec,
		Hydration: HydrationInfo{NativeDisabled: true, MCPDisabled: true, MCPTools: 2},
	}, nil)
	if wfDisabled.Hydrator.Native.State != StageSkipped || wfDisabled.Hydrator.Native.Caption != "disabled" {
		t.Errorf("disabled Native = %+v, want skipped (disabled)", wfDisabled.Hydrator.Native)
	}
	if wfDisabled.Hydrator.MCP.State != StageSkipped || wfDisabled.Hydrator.MCP.Kind != KindGo || wfDisabled.Hydrator.MCP.Caption != "disabled" {
		t.Errorf("disabled MCP = %+v, want skipped Go (disabled)", wfDisabled.Hydrator.MCP)
	}

	wfNoLinks := BuildWorkflow(Row{
		Record:    foundRec,
		Hydration: HydrationInfo{HasBundle: true, NativeItems: 1, MCPTools: 2},
	}, nil)
	if wfNoLinks.Hydrator.MCP.State != StageSkipped || wfNoLinks.Hydrator.MCP.Kind != KindGo || wfNoLinks.Hydrator.MCP.Caption != "no links" {
		t.Errorf("no links MCP = %+v, want skipped Go (no links)", wfNoLinks.Hydrator.MCP)
	}
	if connState(wfNoLinks.Hydrator, "call") != "done" || connState(wfNoLinks.Hydrator, "return") != "done" {
		t.Errorf("native-done + mcp-skipped connectors = %+v, want done/done", wfNoLinks.Hydrator.Connectors)
	}

	wfPending := BuildWorkflow(Row{
		Record:    foundRec,
		Hydration: HydrationInfo{TotalLinks: 2, MCPTools: 2},
	}, nil)
	if wfPending.Hydrator.Native.State != StageTodo || wfPending.Hydrator.Native.Caption != "pending" {
		t.Errorf("pending Native = %+v, want todo (pending)", wfPending.Hydrator.Native)
	}
	if wfPending.Hydrator.MCP.State != StageTodo || wfPending.Hydrator.MCP.Kind != KindLLM || wfPending.Hydrator.MCP.Caption != "0/2 links" {
		t.Errorf("pending MCP with links = %+v, want todo LLM (0/2 links)", wfPending.Hydrator.MCP)
	}

	wfPendingNoCount := BuildWorkflow(Row{
		Record:    foundRec,
		Hydration: HydrationInfo{MCPTools: 2},
	}, nil)
	if wfPendingNoCount.Hydrator.MCP.State != StageTodo || wfPendingNoCount.Hydrator.MCP.Caption != "pending" {
		t.Errorf("pending MCP = %+v, want todo (pending)", wfPendingNoCount.Hydrator.MCP)
	}

	plannedRec := record("KW-HYD-NR", store.Planned, "Skipped unhydrated links", "planned")
	wfNotRun := BuildWorkflow(Row{
		Record:    plannedRec,
		Hydration: HydrationInfo{HasBundle: true, NativeItems: 1, TotalLinks: 2, MCPTools: 2},
	}, nil)
	if wfNotRun.Hydrator.MCP.State != StageSkipped || wfNotRun.Hydrator.MCP.Kind != KindGo || wfNotRun.Hydrator.MCP.Caption != "not run" {
		t.Errorf("post-found unhydrated links MCP = %+v, want skipped Go (not run)", wfNotRun.Hydrator.MCP)
	}
}
