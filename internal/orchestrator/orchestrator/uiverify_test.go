package orchestrator

import (
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
	"github.com/jkjamies/agy-sdlc/internal/publisher/flow"
)

func TestAgentModelChooseVerify(t *testing.T) {
	m := AgentModel{Default: "gemini-4-hydrogen-high", Verify: "gemini-3.8-flash-high"}
	if err := m.Validate(); err != nil {
		t.Fatalf("Validate = %v", err)
	}
	repoOverride := repoconfig.Config{
		Name: "app",
		UIVerify: &repoconfig.UIVerifyConfig{
			Provider: uiverify.ProviderMaestro,
			Platform: uiverify.PlatformIOS,
			AppID:    "com.example.app",
			Model:    "gemini-4-neon-high",
		},
	}
	if got, _ := m.ChooseVerify(repoOverride); got != "gemini-4-neon-high" {
		t.Fatalf("ChooseVerify(repo override) = %q", got)
	}
	if got, _ := m.ChooseVerify(repoconfig.Config{Name: "app"}); got != "gemini-3.8-flash-high" {
		t.Fatalf("ChooseVerify(verify model) = %q", got)
	}
	m.Verify = ""
	if got, _ := m.ChooseVerify(repoconfig.Config{Name: "app"}); got != "gemini-4-hydrogen-high" {
		t.Fatalf("ChooseVerify(default) = %q", got)
	}
	if got, _ := (AgentModel{}).ChooseVerify(repoconfig.Config{Name: "app"}); got != task.DefaultVerifyModel {
		t.Fatalf("ChooseVerify(built-in) = %q", got)
	}
	if err := (AgentModel{Verify: "--bad"}).Validate(); err == nil {
		t.Fatal("expected invalid Verify model error")
	}
}

func TestVerificationPlanLifecycleAndFixRoundPropagation(t *testing.T) {
	vp := &uiverify.Plan{
		Summary: "Verify profile editing.",
		Scenarios: []uiverify.Scenario{{
			ID:       "V1",
			Title:    "Save display name",
			Kind:     uiverify.ScenarioHappyPath,
			Steps:    []string{"Edit name", "Tap Save"},
			Expected: []string{"Updated name persists"},
		}},
	}
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	rec := store.Record{ID: "APP-1", State: store.Triaged}
	applyPlanOutcome(&rec, PlanResult{Plan: "Update profile form.", VerificationPlan: vp}, now)
	if !rec.VerificationPlan.Equal(vp) || !rec.PriorVerificationPlan.Equal(vp) {
		t.Fatalf("applyPlanOutcome did not store VerificationPlan: %+v", rec)
	}
	// Mutating original must not alias record.
	vp.Summary = "mutated"
	if rec.VerificationPlan.Summary == "mutated" {
		t.Fatal("applyPlanOutcome aliased VerificationPlan")
	}
	// Reply clears active VerificationPlan while preserving PriorVerificationPlan for replan.
	applyApprovalReply(&rec, "Also check empty name", now)
	if rec.VerificationPlan != nil || rec.PriorVerificationPlan == nil {
		t.Fatalf("applyApprovalReply unexpected state: active=%v prior=%v", rec.VerificationPlan, rec.PriorVerificationPlan)
	}
	in := plannerInput(rec)
	if !in.PriorVerificationPlan.Equal(rec.PriorVerificationPlan) {
		t.Fatal("plannerInput did not carry PriorVerificationPlan")
	}

	// Fix round propagates baseline VerificationPlan onto resolve Task.
	rec.VerificationPlan = rec.PriorVerificationPlan.Clone()
	rec.State = store.Published
	resolveTask := &task.Task{
		ID:      "app-pr1-r1",
		Kind:    task.KindResolve,
		Repo:    "app",
		BaseRef: "main",
		PR:      &task.PullRequest{Number: 1, HeadRef: "agy/app-1", HeadSHA: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Round: 1},
	}
	eff := applyPlanRound(&rec, flow.Plan{Task: resolveTask, Reason: "review thread"}, now)
	if eff.dispatchWhy == "" || !rec.Task.VerificationPlan.Equal(rec.VerificationPlan) {
		t.Fatalf("applyPlanRound did not propagate VerificationPlan: eff=%+v task=%+v", eff, rec.Task.VerificationPlan)
	}
}
