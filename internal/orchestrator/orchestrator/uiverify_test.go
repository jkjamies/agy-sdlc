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
