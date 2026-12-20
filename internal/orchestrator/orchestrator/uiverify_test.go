package orchestrator

import (
	"errors"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
	"github.com/jkjamies/agy-sdlc/internal/publisher/flow"
)

func TestRunOfIncludesVerifySecondsAndUsage(t *testing.T) {
	res := task.Result{
		TaskID:        "UI-9",
		Outcome:       task.ReadyForPR,
		VerifySeconds: 18.5,
		VerifyUsage:   task.Usage{Input: 400, Output: 100},
		Rounds: []task.Round{{
			N:             1,
			Usage:         task.Usage{Input: 1000, Output: 200},
			VerifySeconds: 7.0,
		}},
	}
	run := runOf(res, task.Budget{MaxTokens: 100000})
	if run.VerifySeconds != 18.5 {
		t.Fatalf("run.VerifySeconds = %v, want 18.5", run.VerifySeconds)
	}
	if run.Usage.Input != 1400 || run.Usage.Output != 300 {
		t.Fatalf("run.Usage = %+v, want input=1400 output=300", run.Usage)
	}

	// Fallback to summing round.VerifySeconds when top-level VerifySeconds is 0.
	res.VerifySeconds = 0
	run2 := runOf(res, task.Budget{MaxTokens: 100000})
	if run2.VerifySeconds != 7.0 {
		t.Fatalf("fallback run2.VerifySeconds = %v, want 7.0", run2.VerifySeconds)
	}
}

func TestChooseVerifyPrecedence(t *testing.T) {
	cfg := repoconfig.Config{
		Name: "demo",
		UIVerify: &repoconfig.UIVerifyConfig{
			Provider: uiverify.ProviderMaestro,
			Platform: uiverify.PlatformIOS,
			Model:    "repo-verify-model",
		},
	}
	var zero AgentModel
	if m, why := zero.ChooseVerify(cfg); m != "repo-verify-model" || why == "" {
		t.Fatalf("repo override: got (%q, %q)", m, why)
	}
	cfg.UIVerify.Model = ""
	am := AgentModel{Verify: "global-verify-model"}
	if m, why := am.ChooseVerify(cfg); m != "global-verify-model" || why == "" {
		t.Fatalf("global verify: got (%q, %q)", m, why)
	}
	amDef := AgentModel{Default: "global-default-model"}
	if m, why := amDef.ChooseVerify(cfg); m != "global-default-model" || why == "" {
		t.Fatalf("global default verify: got (%q, %q)", m, why)
	}
	if m, why := zero.ChooseVerify(cfg); m != task.DefaultVerifyModel || why == "" {
		t.Fatalf("default verify: got (%q, %q)", m, why)
	}
}

func TestStartPopulatesVerifyModelWhenUIVerifyEnabled(t *testing.T) {
	q := queue.Dir{Root: t.TempDir()}
	cfg := repoconfig.Config{
		Name:       "demo",
		CloneURL:   "git@github.com:o/demo.git",
		BaseBranch: "main",
		Checks:     []repoconfig.Check{{Name: "test", Command: repoconfig.Command{"true"}}},
		UIVerify: &repoconfig.UIVerifyConfig{
			Provider: uiverify.ProviderMaestro,
			Platform: uiverify.PlatformIOS,
			AppID:    "com.example.app",
		},
	}
	o := &Orchestrator{
		Queue:      q,
		Repos:      func(name string) (repoconfig.Config, error) { return cfg, nil },
		AgentModel: func() (AgentModel, error) { return AgentModel{Verify: "gemini-4-neon-high"}, nil },
		VerifierConfig: func() (*uiverify.GlobalConfig, error) {
			return &uiverify.GlobalConfig{MCPServer: "maestro-custom", AllowedTools: []string{"run"}}, nil
		},
		Now: time.Now,
	}
	rec := store.Record{
		ID:    "UI-START",
		State: store.Planned,
		Ticket: tickets.Ticket{
			Source: task.SourceManual,
			Repo:   "demo",
			Key:    "UI-START",
			Title:  "Verify login",
		},
		VerificationPlan: &uiverify.Plan{
			Summary: "Check login",
			Scenarios: []uiverify.Scenario{{
				ID: "V1", Title: "Login", Kind: uiverify.ScenarioHappyPath,
				Steps: []string{"Tap Login"}, Expected: []string{"Home visible"},
			}},
		},
	}
	if err := o.start(t.Context(), &rec, "ready"); err != nil {
		t.Fatalf("start = %v", err)
	}
	if rec.Task.VerifyModel != "gemini-4-neon-high" {
		t.Fatalf("Task.VerifyModel = %q, want gemini-4-neon-high", rec.Task.VerifyModel)
	}
	if rec.Task.VerificationPlan == nil || len(rec.Task.VerificationPlan.Scenarios) != 1 {
		t.Fatalf("Task.VerificationPlan = %+v", rec.Task.VerificationPlan)
	}
	if rec.Task.VerifierConfig == nil || rec.Task.VerifierConfig.MCPServer != "maestro-custom" {
		t.Fatalf("Task.VerifierConfig = %+v, want maestro-custom", rec.Task.VerifierConfig)
	}
	o.VerifierConfig = func() (*uiverify.GlobalConfig, error) { return nil, errors.New("broken config") }
	recErr := rec
	recErr.ID = "UI-START-ERR"
	recErr.State = store.Planned
	if err := o.start(t.Context(), &recErr, "ready"); err == nil {
		t.Fatal("start with broken VerifierConfig = nil, want error")
	}
	o.Table = store.Dir{Root: t.TempDir()}
	done := store.Record{ID: "UI-DONE", State: store.Merged}
	if err := o.advance(t.Context(), &done, nil); err != nil {
		t.Fatalf("advance(merged) = %v", err)
	}
}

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
	applyApprovalReply(&rec, "Also check empty name", nil, nil, now)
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
