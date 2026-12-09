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

func TestWorkflowLiveWorkerRunsAndCycles(t *testing.T) {
	t.Parallel()
	max3 := 3
	base := record("KW-20", store.Queued, "Live worker", "queued")
	base.Kind = "bugfix"
	base.Plan = "fix it"
	base.Task = task.Task{
		ID:     "KW-20",
		Budget: repoconfig.Budget{MaxCheckFixes: &max3},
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
	if c := cycleByID(t, wfAgentCheckFix, "review-fix"); c.State != CycleUnused || c.Badge != "review-fix 0/1" {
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

	// Checks running during review-fix (checks re-running -> review stays done, review-fix stays active, check-fix unused/used).
	wfRevChecks := BuildWorkflow(Row{
		Record: base,
		LiveRun: &RunProgress{
			Stage:          string(task.StageChecks),
			Round:          2,
			ReviewsUsed:    1,
			MaxCheckFixes:  5,
			AgentReason:    "fixing 1 blocking finding",
			ReviewFindings: []LeftFinding{{Severity: "major", File: "x.go", Line: 1, Title: "bug"}},
			Rounds:         []RoundSummary{{N: 1, Review: &LeftReview{Clean: false, Blocking: 1}}},
		},
	}, nil)
	if got := stageByID(t, wfRevChecks, "review"); got.State != StageDone || got.Caption != "findings" {
		t.Errorf("review during post-review checks = %+v, want done (findings)", got)
	}
	if c := cycleByID(t, wfRevChecks, "check-fix"); c.State != CycleUnused {
		t.Errorf("check-fix during review-fix = %+v", c)
	}
	if c := cycleByID(t, wfRevChecks, "review-fix"); c.State != CycleActive || c.Badge != "review-fix 1/1" {
		t.Errorf("review-fix during checks = %+v", c)
	}

	// Review stage live with RateLimitWait & passed checks.
	wfReview := BuildWorkflow(Row{
		Record: base,
		LiveRun: &RunProgress{
			Stage:         string(task.StageReview),
			Round:         2,
			ReviewsUsed:   1,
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
	if c := cycleByID(t, wfReview, "review-fix"); c.State != CycleActive || c.Badge != "review-fix 1/1" {
		t.Errorf("review-fix active = %+v", c)
	}

	// First review in-flight (or completed on Round 1 before return to Agent) does not mark review-fix active,
	// nor does Round 2 preceded only by a check-fix round.
	for _, p := range []*RunProgress{
		{Stage: string(task.StageReview), Round: 1, ReviewsUsed: 1, ReviewAttempt: 1},
		{Stage: string(task.StageReview), Round: 1, ReviewsUsed: 1, ReviewAttempt: 1, Rounds: []RoundSummary{{N: 1, Review: &LeftReview{Clean: false, Blocking: 1}}}},
		{Stage: string(task.StageReview), Round: 2, ReviewsUsed: 1, CheckFixes: 1, MaxCheckFixes: 5, Rounds: []RoundSummary{{N: 1, Checks: []LeftCheck{{Name: "vet", OK: false}}}}},
	} {
		wfNoRevFix := BuildWorkflow(Row{Record: base, LiveRun: p}, nil)
		if c := cycleByID(t, wfNoRevFix, "review-fix"); c.State != CycleUnused || c.Count != 0 || c.Badge != "review-fix 0/1" {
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
	waitCheck.Task = task.Task{ID: "KW-30", Budget: repoconfig.Budget{MaxCheckFixes: &max5}}
	waitCheck.Runs = []store.Run{{TaskID: "KW-30", Stage: "run", Outcome: string(task.NeedsHuman), Rounds: 6, FinishedAt: now}}
	waitCheck.Plan = "p"
	waitCheck.History = []store.Event{{To: store.Found}, {From: store.Found, To: store.Triaged}, {From: store.Triaged, To: store.Queued}, {From: store.Queued, To: store.Waiting}}

	wfCheckWarn := BuildWorkflow(Row{Record: waitCheck, Continuable: true}, &RunLeft{
		TaskID:  "KW-30",
		Outcome: string(task.NeedsHuman),
		Rounds: []RoundSummary{
			{N: 1, Checks: []LeftCheck{{Name: "cover", OK: false}}, Failed: "cover"},
			{N: 2, Checks: []LeftCheck{{Name: "cover", OK: false}}, Failed: "cover"},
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

	// 2. Single-pass review findings addressed -> finished ReadyForPR without a 2nd CLI review keeps
	// review StageDone ("fixed") and review-fix CycleUsed (1/1, never CycleWarn).
	singlePassFixed := record("KW-31", store.Published, "Single-pass fixed", "pull request opened")
	singlePassFixed.PR, singlePassFixed.PRURL = 41, "https://github.com/o/r/pull/41"
	singlePassFixed.Task = task.Task{ID: "KW-31", Kind: task.KindNew, Risk: task.RiskHigh}
	singlePassFixed.Runs = []store.Run{{
		TaskID: "KW-31", Stage: "run", Outcome: string(task.ReadyForPR), Rounds: 2,
		ReviewStats: task.ReviewStats{CLIReviews: 1, Major: 1, Accepted: 1}, ReviewFixed: true, FinishedAt: now,
	}}
	singlePassFixed.History = []store.Event{{To: store.Queued}, {From: store.Queued, To: store.Published}}
	wfSingleFixed := BuildWorkflow(Row{Record: singlePassFixed}, &RunLeft{
		TaskID:  "KW-31",
		Outcome: string(task.ReadyForPR),
		Rounds: []RoundSummary{
			{N: 1, Checks: []LeftCheck{{Name: "test", OK: true}}, Review: &LeftReview{Clean: false, Blocking: 1}},
			{N: 2, Checks: []LeftCheck{{Name: "test", OK: true}}, Verdict: "fixed after review"},
		},
	})
	if got := stageByID(t, wfSingleFixed, "review"); got.State != StageDone || got.Caption != "fixed" {
		t.Errorf("singlePassFixed review = %+v, want done (fixed)", got)
	}
	if c := cycleByID(t, wfSingleFixed, "review-fix"); c.State != CycleUsed || c.Count != 1 || c.Badge != "review-fix 1/1" {
		t.Errorf("singlePassFixed review-fix = %+v, want used 1/1", c)
	}
	// Even without RunLeft, store.Run.ReviewFixed preserves review-fix 1/1 and review done ("fixed").
	wfSingleFixedInferred := BuildWorkflow(Row{Record: singlePassFixed}, nil)
	if got := stageByID(t, wfSingleFixedInferred, "review"); got.State != StageDone || got.Caption != "fixed" {
		t.Errorf("singlePassFixed inferred review = %+v, want done (fixed)", got)
	}
	if c := cycleByID(t, wfSingleFixedInferred, "review-fix"); c.State != CycleUsed || c.Count != 1 || c.Badge != "review-fix 1/1" {
		t.Errorf("singlePassFixed inferred review-fix = %+v, want used 1/1", c)
	}

	// Clean local CLI review with PR-thread Accepted dispositions (no local review-fix) stays "clean" and review-fix 0/1.
	cleanWithPRDispositions := record("KW-31c", store.Published, "Clean CLI with PR fix", "pull request opened")
	cleanWithPRDispositions.PR = 412
	cleanWithPRDispositions.Task = task.Task{ID: "KW-31c", Kind: task.KindNew, Risk: task.RiskHigh}
	cleanWithPRDispositions.Runs = []store.Run{{
		TaskID: "KW-31c", Stage: "run", Outcome: string(task.ReadyForPR), Rounds: 2,
		ReviewStats: task.ReviewStats{CLIReviews: 1, Accepted: 2}, ReviewFixed: false, FinishedAt: now,
	}}
	cleanWithPRDispositions.History = []store.Event{{To: store.Queued}, {From: store.Queued, To: store.Published}}
	wfCleanPRDisp := BuildWorkflow(Row{Record: cleanWithPRDispositions}, nil)
	if got := stageByID(t, wfCleanPRDisp, "review"); got.State != StageDone || got.Caption != "clean" {
		t.Errorf("clean CLI with PR dispositions review = %+v, want done (clean)", got)
	}
	if c := cycleByID(t, wfCleanPRDisp, "review-fix"); c.State != CycleUnused || c.Count != 0 {
		t.Errorf("clean CLI with PR dispositions review-fix = %+v, want unused 0", c)
	}
	if c := cycleByID(t, wfCleanPRDisp, "check-fix"); c.State != CycleUsed || c.Count != 1 {
		t.Errorf("clean CLI with PR dispositions check-fix = %+v, want used 1", c)
	}

	// Failed 2-round review-fix run without RunLeft or dispositions preserves review-fix 1/1 and check-fix 0.
	failedReviewFixNoLeft := record("KW-31f", store.Waiting, "Failed review-fix", "agent failed")
	failedReviewFixNoLeft.Task = task.Task{ID: "KW-31f", Kind: task.KindNew, Risk: task.RiskHigh}
	failedReviewFixNoLeft.Runs = []store.Run{{
		TaskID: "KW-31f", Stage: "run", Outcome: string(task.Failed), Rounds: 2,
		ReviewStats: task.ReviewStats{CLIReviews: 1}, ReviewFixed: true, FinishedAt: now,
	}}
	failedReviewFixNoLeft.History = []store.Event{{To: store.Queued}, {From: store.Queued, To: store.Waiting}}
	wfFailedRevFixNoLeft := BuildWorkflow(Row{Record: failedReviewFixNoLeft}, nil)
	if c := cycleByID(t, wfFailedRevFixNoLeft, "review-fix"); c.State != CycleUsed || c.Count != 1 {
		t.Errorf("failed review-fix without RunLeft review-fix = %+v, want used 1", c)
	}
	if c := cycleByID(t, wfFailedRevFixNoLeft, "check-fix"); c.State != CycleUnused || c.Count != 0 {
		t.Errorf("failed review-fix without RunLeft check-fix = %+v, want unused 0", c)
	}

	// Historical persisted waiting record with review-budget stop reason and pruned RunLeft still stops at Review.
	histRevBudget := record("KW-31h", store.Waiting, "Legacy review stop", "coderabbit findings after 3 reviews")
	histRevBudget.Task = task.Task{ID: "KW-31h", Kind: task.KindNew}
	histRevBudget.Runs = []store.Run{{
		TaskID: "KW-31h", Stage: "run", Outcome: string(task.NeedsHuman), Rounds: 3,
		ReviewStats: task.ReviewStats{CLIReviews: 3}, FinishedAt: now,
	}}
	histRevBudget.History = []store.Event{{To: store.Queued}, {From: store.Queued, To: store.Waiting}}
	wfHistRevBudget := BuildWorkflow(Row{Record: histRevBudget}, nil)
	if got := stageByID(t, wfHistRevBudget, "agent"); got.State != StageDone {
		t.Errorf("historical review-budget stop agent = %+v, want done", got)
	}
	if got := stageByID(t, wfHistRevBudget, "review"); got.State != StageNeed {
		t.Errorf("historical review-budget stop review = %+v, want need", got)
	}

	// Skipped local CLI review on low-risk KindNew and KindResolve renders review StageSkipped with clear captions.
	lowRiskPub := record("KW-31l", store.Published, "Low risk PR", "pull request opened")
	lowRiskPub.PR, lowRiskPub.PRURL = 411, "https://github.com/o/r/pull/411"
	lowRiskPub.Risk = task.RiskLow
	lowRiskPub.Task = task.Task{ID: "KW-31l", Kind: task.KindNew, Risk: task.RiskLow}
	lowRiskPub.Runs = []store.Run{{TaskID: "KW-31l", Stage: "run", Outcome: string(task.ReadyForPR), Rounds: 1, FinishedAt: now}}
	wfLowRisk := BuildWorkflow(Row{Record: lowRiskPub}, &RunLeft{
		TaskID: "KW-31l", Outcome: string(task.ReadyForPR), ReviewSkippedReason: task.ReviewSkippedLowRisk,
		Rounds: []RoundSummary{{N: 1, Checks: []LeftCheck{{Name: "test", OK: true}}}},
	})
	if got := stageByID(t, wfLowRisk, "review"); got.State != StageSkipped || got.Caption != "low risk" || got.Kind != KindGo {
		t.Errorf("low-risk skipped review = %+v, want skipped (low risk)", got)
	}
	if got := stageByID(t, BuildWorkflow(Row{Record: lowRiskPub}, nil), "review"); got.State != StageSkipped || got.Caption != "low risk" {
		t.Errorf("low-risk skipped review without left = %+v, want skipped (low risk)", got)
	}
	resolvePub := record("KW-31r", store.Published, "PR fix round", "pushed fix")
	resolvePub.PR, resolvePub.PRURL = 412, "https://github.com/o/r/pull/412"
	resolvePub.Task = task.Task{ID: "kw-pr412-r1", Kind: task.KindResolve, PR: &task.PullRequest{Number: 412, Round: 1}}
	resolvePub.Runs = []store.Run{{TaskID: "kw-pr412-r1", Stage: "fix", Outcome: string(task.ReadyForPR), Rounds: 1, FinishedAt: now}}
	wfResolveSkip := BuildWorkflow(Row{Record: resolvePub}, &RunLeft{
		TaskID: "kw-pr412-r1", Outcome: string(task.ReadyForPR), ReviewSkippedReason: task.ReviewSkippedResolve,
		Rounds: []RoundSummary{{N: 1, Checks: []LeftCheck{{Name: "test", OK: true}}}},
	})
	if got := stageByID(t, wfResolveSkip, "review"); got.State != StageSkipped || got.Caption != "PR fix round" || got.Kind != KindGo {
		t.Errorf("resolve skipped review = %+v, want skipped (PR fix round)", got)
	}
	if got := stageByID(t, BuildWorkflow(Row{Record: resolvePub}, nil), "review"); got.State != StageSkipped || got.Caption != "PR fix round" {
		t.Errorf("resolve skipped review without left = %+v, want skipped (PR fix round)", got)
	}

	// 3. Verified spinning vs idle.
	verified := record("KW-32", store.Verified, "Verified", "all checks passed")
	verified.Runs = []store.Run{{TaskID: "KW-32", Stage: "run", Outcome: string(task.ReadyForPR), Rounds: 1, ReviewStats: task.ReviewStats{CLIReviews: 1}, FinishedAt: now}}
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
	fixing.Task = task.Task{ID: "kodalitywasm-pr43-r2"}
	fixing.Runs = []store.Run{
		{TaskID: "KW-34", Stage: "run", Outcome: string(task.ReadyForPR), Rounds: 2, ReviewStats: task.ReviewStats{CLIReviews: 2}, FinishedAt: now.Add(-time.Hour)},
		{TaskID: "kodalitywasm-pr43-r1", Stage: "fix", Outcome: string(task.ReadyForPR), Rounds: 1, ReviewStats: task.ReviewStats{CLIReviews: 1}, FinishedAt: now.Add(-30 * time.Minute)},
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
	merged.Task = task.Task{ID: "kodalitywasm-pr77-r1"}
	merged.Runs = []store.Run{
		{TaskID: "KW-35", Stage: "run", Outcome: string(task.ReadyForPR), Rounds: 4, ReviewStats: task.ReviewStats{CLIReviews: 2}, FinishedAt: now.Add(-2 * time.Hour)},
		{TaskID: "kodalitywasm-pr77-r1", Stage: "fix", Outcome: string(task.ReadyForPR), Rounds: 3, ReviewStats: task.ReviewStats{CLIReviews: 2}, FinishedAt: now.Add(-time.Hour)},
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
	if c := cycleByID(t, wfMergedLeft, "check-fix"); c.State != CycleUnused || c.Badge != "check-fix 0/5" {
		t.Errorf("merged check-fix after review-fix reset = %+v", c)
	}
	if c := cycleByID(t, wfMergedLeft, "review-fix"); c.State != CycleUsed || c.Badge != "review-fix 1/1" {
		t.Errorf("merged review-fix = %+v", c)
	}
	if c := cycleByID(t, wfMergedLeft, "pr-fix"); c.State != CycleUsed || c.Badge != "PR fix r1" {
		t.Errorf("merged pr-fix = %+v", c)
	}
	// Fallback when left == nil infers from lastRun: once a review-fix reset occurred
	// (CLIReviews >= 2), check-fix stays 0 without per-round data rather than guessing
	// across cycles; single-review-cycle runs still infer (Rounds-1).
	wfMergedInferred := BuildWorkflow(Row{Record: merged}, nil)
	if c := cycleByID(t, wfMergedInferred, "check-fix"); c.State != CycleUnused || c.Badge != "check-fix 0/5" {
		t.Errorf("inferred check-fix across review-fix = %+v", c)
	}
	if c := cycleByID(t, wfMergedInferred, "review-fix"); c.State != CycleUsed || c.Badge != "review-fix 1/1" {
		t.Errorf("inferred review-fix = %+v", c)
	}
	mergedSingleCycle := merged
	mergedSingleCycle.Runs = []store.Run{{TaskID: "kodalitywasm-pr77-r1", Stage: "fix", Outcome: string(task.ReadyForPR), Rounds: 3, ReviewStats: task.ReviewStats{CLIReviews: 1}, FinishedAt: now}}
	if c := cycleByID(t, BuildWorkflow(Row{Record: mergedSingleCycle}, nil), "check-fix"); c.State != CycleUsed || c.Badge != "check-fix 2/5" {
		t.Errorf("inferred single-cycle check-fix = %+v", c)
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
	revFromRounds.Runs = []store.Run{{TaskID: "KW-36", Stage: "run", Rounds: 2, ReviewStats: task.ReviewStats{CLIReviews: 1}, Outcome: string(task.NeedsHuman)}}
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

	// Stopping after a single review + fix round without left still infers review-fix CycleUsed (never CycleWarn).
	waitRevNoLeft := record("KW-37", store.Waiting, "Post-review stop", "checks failed")
	waitRevNoLeft.Task = task.Task{ID: "KW-37"}
	waitRevNoLeft.Runs = []store.Run{{TaskID: "KW-37", Stage: "run", Rounds: 2, ReviewStats: task.ReviewStats{CLIReviews: 1, Escalated: 1}, ReviewFixed: true, Outcome: string(task.NeedsHuman)}}
	waitRevNoLeft.History = []store.Event{{To: store.Queued}, {From: store.Queued, To: store.Waiting}}
	if c := cycleByID(t, BuildWorkflow(Row{Record: waitRevNoLeft}, nil), "review-fix"); c.State != CycleUsed || c.Count != 1 || c.Badge != "review-fix 1/1" {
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
	if n := inferRunCheckFixes(store.Run{Rounds: 2, ReviewStats: task.ReviewStats{CLIReviews: 5}}, 5); n != 0 {
		t.Errorf("inferRunCheckFixes across review-fix = %d, want 0", n)
	}
	if n := inferRunCheckFixes(store.Run{Rounds: 9, ReviewStats: task.ReviewStats{CLIReviews: 1}}, 5); n != 5 {
		t.Errorf("inferRunCheckFixes clamped = %d, want 5", n)
	}
	if n := inferRunCheckFixes(store.Run{Rounds: 3}, 0); n != 0 {
		t.Errorf("inferRunCheckFixes cap 0 = %d, want 0", n)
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
	liveRec.Task = task.Task{ID: "KW-88"}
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
		`wf-pill-review-fix`, `review-fix 1/1`,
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
		{TaskID: "KW-T1-old", Stage: "run", Outcome: string(task.Failed), Rounds: 2, ReviewStats: task.ReviewStats{CLIReviews: 1}, FinishedAt: now.Add(-time.Hour)},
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
	zeroCheckFromRounds.Task = task.Task{ID: "KW-T3a"}
	zeroCheckFromRounds.Runs = []store.Run{{
		TaskID: "KW-T3a", Stage: "run", Outcome: string(task.Failed), Rounds: 2, ReviewStats: task.ReviewStats{CLIReviews: 1}, FinishedAt: now,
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
	zeroRevFromRounds.Task = task.Task{ID: "KW-T3b"}
	zeroRevFromRounds.Runs = []store.Run{{
		TaskID: "KW-T3b", Stage: "run", Outcome: string(task.ReadyForPR), Rounds: 2, ReviewStats: task.ReviewStats{CLIReviews: 2}, FinishedAt: now,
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
		Rounds:  []RoundSummary{{N: 1, Failed: "lint", Checks: []LeftCheck{{Name: "lint", OK: false}}}},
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
		Rounds:  []RoundSummary{{N: 1, Checks: []LeftCheck{{Name: "lint", OK: true}}}},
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
	unrevLeft := &RunLeft{TaskID: "KW-D1", Outcome: string(task.Unreviewed), Rounds: []RoundSummary{{N: 1, Checks: []LeftCheck{{Name: "test", OK: true}}}}}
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
	fixing.Runs = []store.Run{{TaskID: "KW-D3-r1", Stage: "fix", Outcome: string(task.ReadyForPR), Rounds: 3, ReviewStats: task.ReviewStats{CLIReviews: 2}}}
	fixing.History = []store.Event{
		{From: store.Queued, To: store.Published},
		{From: store.Published, To: store.Fixing, Why: "fix round 2: review"},
	}
	wfFixDone := BuildWorkflow(Row{Record: fixing, Done: true, DoneTaskID: "KW-D3-r2", Spinning: true}, &RunLeft{
		TaskID:  "KW-D3-r2",
		Outcome: string(task.ReadyForPR),
		Rounds:  []RoundSummary{{N: 1, Checks: []LeftCheck{{Name: "test", OK: true}}, Review: &LeftReview{Clean: true}}},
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
		Rounds:  []RoundSummary{{N: 1, Failed: "vet"}},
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
	rec.Runs = []store.Run{{TaskID: "KW-MP1", Stage: "run", Mode: "implementing", Outcome: string(task.Failed), Rounds: 4, ReviewStats: task.ReviewStats{CLIReviews: 2}}}
	live := &RunProgress{
		TaskID:        "KW-MP1",
		Resume:        true,
		Mode:          "continue",
		Stage:         string(task.StageChecks),
		Round:         1,
		CheckFixes:    0,
		MaxCheckFixes: 3,
		ReviewsUsed:   0,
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

	// Waiting record paused with saved checkpoint preserved shows checkpoint kept caption,
	// while owner-paused records without worker runs show paused caption.
	paused := record("KW-MP2", store.Waiting, "Checkpoint preserved", "paused with saved checkpoint preserved: agent exited 2")
	paused.Task = task.Task{ID: "KW-MP2", Kind: task.KindNew}
	paused.Runs = []store.Run{{TaskID: "KW-MP2", Stage: "run", Outcome: string(task.Failed), Rounds: 1}}
	wfPaused := BuildWorkflow(Row{Record: paused, Continuable: true}, nil)
	if got := stageByID(t, wfPaused, "agent"); got.State != StageNeed || got.Caption != "checkpoint kept · Continue" {
		t.Errorf("checkpoint-kept agent stage = %+v, want need (checkpoint kept · Continue)", got)
	}
	ownerPaused := record("KW-MP3", store.Waiting, "Paused by owner", "paused by the owner")
	ownerPaused.History = []store.Event{{To: store.Queued}, {From: store.Queued, To: store.Waiting, Why: "paused by the owner"}}
	wfOwnerPaused := BuildWorkflow(Row{Record: ownerPaused}, nil)
	if got := stageByID(t, wfOwnerPaused, "agent"); got.State != StageNeed || got.Caption != "paused" {
		t.Errorf("owner-paused agent stage = %+v, want need (paused)", got)
	}
}

func TestWorkflowOuterLoopsResetInnerCycleCounters(t *testing.T) {
	t.Parallel()
	max5 := 5
	base := record("KW-RST", store.Queued, "Nested loop reset", "running")
	base.Plan = "plan"
	base.Task = task.Task{
		ID:     "KW-RST",
		Budget: repoconfig.Budget{MaxCheckFixes: &max5},
	}
	base.History = []store.Event{
		{To: store.Found},
		{From: store.Found, To: store.Triaged},
		{From: store.Triaged, To: store.Approval},
		{From: store.Approval, To: store.Queued},
	}

	// 1. Live run: 4 check-fixes before Review #1, then review-fix 1/1 resets check-fix,
	// followed by 2 check-fixes in the new cycle (Round 8 in Checks). Must show 2/5, never 6/5,
	// and keep the review stage StageDone ("findings").
	wfLiveAfterRev := BuildWorkflow(Row{
		Record: base,
		LiveRun: &RunProgress{
			Stage:         string(task.StageChecks),
			Round:         8,
			CheckFixes:    2,
			MaxCheckFixes: 5,
			ReviewsUsed:   1,
			CurrentCheck:  "race",
			CheckIndex:    5,
			CheckTotal:    7,
			AgentReason:   "fixing check race",
			Rounds: []RoundSummary{
				{N: 1, Checks: []LeftCheck{{Name: "test", OK: false}}},
				{N: 2, Checks: []LeftCheck{{Name: "test", OK: false}}},
				{N: 3, Checks: []LeftCheck{{Name: "test", OK: false}}},
				{N: 4, Checks: []LeftCheck{{Name: "test", OK: false}}},
				{N: 5, Checks: []LeftCheck{{Name: "test", OK: true}}, Review: &LeftReview{Clean: false, Blocking: 1}},
				{N: 6, Checks: []LeftCheck{{Name: "race", OK: false}}},
				{N: 7, Checks: []LeftCheck{{Name: "race", OK: false}}},
			},
		},
	}, nil)
	if got := stageByID(t, wfLiveAfterRev, "review"); got.State != StageDone || got.Caption != "findings" {
		t.Errorf("live review during post-review check-fix = %+v, want done (findings)", got)
	}
	if c := cycleByID(t, wfLiveAfterRev, "check-fix"); c.State != CycleActive || c.Count != 2 || c.Badge != "check-fix 2/5" {
		t.Errorf("live check-fix after review-fix = %+v, want active 2/5", c)
	}
	if c := cycleByID(t, wfLiveAfterRev, "review-fix"); c.State != CycleUsed || c.Count != 1 || c.Badge != "review-fix 1/1" {
		t.Errorf("live review-fix during inner check-fix = %+v, want used 1/1", c)
	}

	// 2. Live run right after review-fix 1/1 begins (before any check fails in the new cycle):
	// check-fix resets to 0/5 (unused) even though 4 check-fixes ran before Review #1,
	// and review stays StageDone ("findings").
	wfLiveFreshRev := BuildWorkflow(Row{
		Record: base,
		LiveRun: &RunProgress{
			Stage:         string(task.StageAgent),
			Round:         6,
			CheckFixes:    0,
			MaxCheckFixes: 5,
			ReviewsUsed:   1,
			AgentReason:   "fixing 1 blocking finding",
			Rounds: []RoundSummary{
				{N: 1, Checks: []LeftCheck{{Name: "test", OK: false}}},
				{N: 2, Checks: []LeftCheck{{Name: "test", OK: false}}},
				{N: 3, Checks: []LeftCheck{{Name: "test", OK: false}}},
				{N: 4, Checks: []LeftCheck{{Name: "test", OK: false}}},
				{N: 5, Checks: []LeftCheck{{Name: "test", OK: true}}, Review: &LeftReview{Clean: false, Blocking: 1}},
			},
		},
	}, nil)
	if got := stageByID(t, wfLiveFreshRev, "review"); got.State != StageDone || got.Caption != "findings" {
		t.Errorf("live review during review-fix agent turn = %+v, want done (findings)", got)
	}
	if c := cycleByID(t, wfLiveFreshRev, "check-fix"); c.State != CycleUnused || c.Count != 0 || c.Badge != "check-fix 0/5" {
		t.Errorf("live check-fix right after review-fix = %+v, want unused 0/5", c)
	}
	if c := cycleByID(t, wfLiveFreshRev, "review-fix"); c.State != CycleActive || c.Count != 1 || c.Badge != "review-fix 1/1" {
		t.Errorf("live review-fix active = %+v, want active 1/1", c)
	}

	// 3. Finished run with check-fixes before AND after Review #1 shows only the final cycle's count,
	// keeping review StageDone ("fixed") and review-fix CycleUsed (1/1).
	finished := base
	finished.State = store.Published
	finished.PR = 99
	finished.Runs = []store.Run{{
		TaskID:      "KW-RST",
		Stage:       "run",
		Outcome:     string(task.ReadyForPR),
		Rounds:      8,
		ReviewStats: task.ReviewStats{CLIReviews: 1, Major: 1, Accepted: 1},
		ReviewFixed: true,
		FinishedAt:  now,
	}}
	finished.History = append(append([]store.Event(nil), base.History...), store.Event{From: store.Queued, To: store.Published})
	wfFinished := BuildWorkflow(Row{Record: finished}, &RunLeft{
		TaskID:  "KW-RST",
		Outcome: string(task.ReadyForPR),
		Rounds: []RoundSummary{
			{N: 1, Checks: []LeftCheck{{Name: "test", OK: false}}},
			{N: 2, Checks: []LeftCheck{{Name: "test", OK: false}}},
			{N: 3, Checks: []LeftCheck{{Name: "test", OK: false}}},
			{N: 4, Checks: []LeftCheck{{Name: "test", OK: false}}},
			{N: 5, Checks: []LeftCheck{{Name: "test", OK: true}}, Review: &LeftReview{Clean: false, Blocking: 1}},
			{N: 6, Checks: []LeftCheck{{Name: "race", OK: false}}},
			{N: 7, Checks: []LeftCheck{{Name: "race", OK: false}}},
			{N: 8, Checks: []LeftCheck{{Name: "race", OK: true}}, Verdict: "fixed after review"},
		},
	})
	if got := stageByID(t, wfFinished, "review"); got.State != StageDone || got.Caption != "fixed" {
		t.Errorf("finished review after post-review fix = %+v, want done (fixed)", got)
	}
	if c := cycleByID(t, wfFinished, "check-fix"); c.State != CycleUsed || c.Count != 2 || c.Badge != "check-fix 2/5" {
		t.Errorf("finished check-fix after review-fix = %+v, want used 2/5", c)
	}
	if c := cycleByID(t, wfFinished, "review-fix"); c.State != CycleUsed || c.Count != 1 || c.Badge != "review-fix 1/1" {
		t.Errorf("finished review-fix = %+v, want used 1/1", c)
	}

	// 4. Queued PR fix (outer loop) or queued Continue pass (LiveRun == nil, !Done) resets
	// both check-fix and review-fix to 0/N instead of displaying the prior pass's stale counts.
	priorLeft := &RunLeft{
		TaskID:  "KW-RST",
		Outcome: string(task.ReadyForPR),
		Rounds: []RoundSummary{
			{N: 1, Checks: []LeftCheck{{Name: "test", OK: false}}},
			{N: 2, Checks: []LeftCheck{{Name: "test", OK: true}}, Review: &LeftReview{Clean: false, Blocking: 1}},
			{N: 3, Checks: []LeftCheck{{Name: "test", OK: false}}},
			{N: 4, Checks: []LeftCheck{{Name: "test", OK: true}}, Verdict: "fixed after review"},
		},
	}
	queuedPRFix := finished
	queuedPRFix.State = store.Fixing
	queuedPRFix.Task = task.Task{
		ID:     "repo-pr99-r1",
		Budget: repoconfig.Budget{MaxCheckFixes: &max5},
		PR:     &task.PullRequest{Number: 99, Round: 1},
	}
	queuedPRFix.History = append(append([]store.Event(nil), finished.History...), store.Event{From: store.Published, To: store.Fixing, Why: "fix round 1: review"})
	wfQueuedPRFix := BuildWorkflow(Row{Record: queuedPRFix, Waiting: 1}, priorLeft)
	if c := cycleByID(t, wfQueuedPRFix, "pr-fix"); c.State != CycleActive || c.Badge != "PR fix r1" {
		t.Errorf("queued PR fix pr-fix = %+v, want active r1", c)
	}
	if c := cycleByID(t, wfQueuedPRFix, "review-fix"); c.State != CycleUnused || c.Count != 0 || c.Badge != "review-fix 0/1" {
		t.Errorf("queued PR fix review-fix = %+v, want unused 0/1", c)
	}
	if c := cycleByID(t, wfQueuedPRFix, "check-fix"); c.State != CycleUnused || c.Count != 0 || c.Badge != "check-fix 0/5" {
		t.Errorf("queued PR fix check-fix = %+v, want unused 0/5", c)
	}

	queuedContinue := base
	queuedContinue.Task.Resume = true
	queuedContinue.Runs = finished.Runs
	wfQueuedContinue := BuildWorkflow(Row{Record: queuedContinue, Waiting: 1}, priorLeft)
	if c := cycleByID(t, wfQueuedContinue, "review-fix"); c.State != CycleUnused || c.Count != 0 {
		t.Errorf("queued Continue review-fix = %+v, want unused 0", c)
	}
	if c := cycleByID(t, wfQueuedContinue, "check-fix"); c.State != CycleUnused || c.Count != 0 {
		t.Errorf("queued Continue check-fix = %+v, want unused 0", c)
	}
}
