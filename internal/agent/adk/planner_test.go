package adk

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/agent/models"
	"github.com/jkjamies/agy-sdlc/internal/platform/agentrt"
	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/session"
	"google.golang.org/genai"
)

func TestPlanRunnerGuidanceUsesSubmitToolsNotRawJSON(t *testing.T) {
	t.Parallel()
	pr := NewPlanRunner(Config{Models: models.Config{Provider: models.ProviderGemini}})
	for _, tc := range []struct {
		kind agentrt.PlanSchemaKind
		tool string
	}{
		{agentrt.PlanSchemaRoute, "submit_route"},
		{agentrt.PlanSchemaTriage, "submit_triage"},
		{agentrt.PlanSchemaPlan, "submit_plan"},
		{agentrt.PlanSchemaTriagePlan, "submit_triage_plan"},
	} {
		g := pr.PlanGuidance(tc.kind)
		if !strings.Contains(g.Submit, tc.tool) || !strings.Contains(g.Reminder, tc.tool) {
			t.Errorf("PlanGuidance(%q) = %+v; want %s", tc.kind, g, tc.tool)
		}
		if strings.Contains(g.Submit, "JSON object the schema describes") {
			t.Errorf("PlanGuidance(%q).Submit asks for raw JSON instead of %s", tc.kind, tc.tool)
		}
	}
}

func TestPlanRunnerAllStagesReadOnlyToolsInstructionSafetyAndEviction(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	ctxDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\nfunc Greet() string { return \"hi\" }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ctxDir, "notes.md"), []byte("Staged context note\n"), 0o400); err != nil {
		t.Fatal(err)
	}

	const braceyPrompt = "<<<TICKET-1\nUse {app:secret} and {name} and {{weird}}.\nTICKET-1>>>"

	t.Run("route validates allowed repos and retries on bad arg", func(t *testing.T) {
		svc := session.InMemoryService()
		llm := &scriptedLLM{steps: []scriptedStep{
			callStep("list_dir", map[string]any{"path": "."}, 50, 10, 0, 0),
			callStep("submit_route", map[string]any{"repos": []any{"unknown"}}, 60, 10, 0, 0),
			callStep("submit_route", map[string]any{"repos": []any{"DEMO", "demo"}}, 70, 10, 0, 0),
		}}
		pr := &PlanRunner{LLM: llm, Sessions: svc, NewID: func() string { return "plan-route-1" }}
		var steps bytes.Buffer
		var progress int
		run, err := pr.RunPlanTurn(context.Background(), agentrt.PlanTurnRequest{
			Dir:          dir,
			SchemaKind:   agentrt.PlanSchemaRoute,
			AllowedRepos: []string{"demo", "other"},
			Prompt:       braceyPrompt,
			Timeout:      time.Minute,
			Steps:        &steps,
			OnProgress:   func(agentrt.TurnProgress) { progress++ },
		})
		if err != nil {
			t.Fatalf("RunPlanTurn(route) error = %v", err)
		}
		if run.Runtime != "adk" || run.Envelope.Status != "SUCCESS" || !run.UsageIsTurnDelta {
			t.Fatalf("run = %+v", run)
		}
		if run.Envelope.Usage == nil || run.Envelope.Usage.InputTokens != 180 || run.Envelope.Usage.OutputTokens != 30 {
			t.Fatalf("usage = %+v", run.Envelope.Usage)
		}
		if progress < 3 || !strings.Contains(steps.String(), "submit_route") {
			t.Fatalf("progress=%d steps=%q", progress, steps.String())
		}
		var out struct {
			Repos []string `json:"repos"`
		}
		if err := json.Unmarshal(run.Envelope.StructuredOutput, &out); err != nil || !slices.Equal(out.Repos, []string{"demo"}) {
			t.Fatalf("structured_output = %s, err=%v", run.Envelope.StructuredOutput, err)
		}
		// Instruction never receives untrusted prompt text; only read-only tools + submit_route are registered.
		req := llm.requests[0]
		var sys strings.Builder
		if req.Config != nil && req.Config.SystemInstruction != nil {
			for _, part := range req.Config.SystemInstruction.Parts {
				sys.WriteString(part.Text)
			}
		}
		if strings.Contains(sys.String(), "{app:secret}") || strings.Contains(sys.String(), "TICKET-1") {
			t.Fatalf("system instruction leaked prompt: %q", sys.String())
		}
		if req.Config != nil {
			for _, tl := range req.Config.Tools {
				if tl == nil {
					continue
				}
				for _, fd := range tl.FunctionDeclarations {
					if fd == nil {
						continue
					}
					for _, badTool := range []string{"edit_file", "write_file", "move_file", "delete_file", "run_check"} {
						if fd.Name == badTool {
							t.Errorf("read-only planner registered write/check tool %q", badTool)
						}
					}
				}
			}
		}
		// Session was evicted after the turn.
		if _, err := svc.Get(context.Background(), &session.GetRequest{AppName: appName, UserID: planUserID, SessionID: "plan-route-1"}); err == nil {
			t.Fatal("planner session was not evicted")
		}
	})

	t.Run("triage inspects checkout and staged ContextDir", func(t *testing.T) {
		llm := &scriptedLLM{steps: []scriptedStep{
			callStep("read_file", map[string]any{"path": filepath.Join(ctxDir, "notes.md")}, 40, 10, 0, 0),
			callStep("grep_search", map[string]any{"query": "Greet"}, 50, 10, 0, 0),
			callStep("submit_triage", map[string]any{
				"workable": true,
				"kind":     "feature",
				"risk":     "low",
				"reason":   "Clear scoped change in main.go.",
			}, 60, 15, 5, 10),
		}}
		pr := &PlanRunner{LLM: llm}
		run, err := pr.RunPlanTurn(context.Background(), agentrt.PlanTurnRequest{
			Dir:        dir,
			ContextDir: ctxDir,
			SchemaKind: agentrt.PlanSchemaTriage,
			Prompt:     "triage this",
			Timeout:    time.Minute,
		})
		if err != nil || run.Envelope.Status != "SUCCESS" {
			t.Fatalf("RunPlanTurn(triage) = %+v, %v", run, err)
		}
		if !strings.Contains(string(run.Envelope.StructuredOutput), `"workable":true`) {
			t.Fatalf("structured_output = %s", run.Envelope.StructuredOutput)
		}
	})

	t.Run("plan and combined triage_plan normalize questions and targets", func(t *testing.T) {
		planLLM := &scriptedLLM{steps: []scriptedStep{
			callStep("submit_plan", map[string]any{"plan": ""}, 10, 5, 0, 0),
			callStep("submit_plan", map[string]any{
				"plan": "Update Greet in main.go.",
				"targets": []any{
					map[string]any{"path": "main.go", "symbols": []any{"Greet"}, "why": "edit greeting"},
				},
			}, 20, 10, 0, 0),
		}}
		pr := &PlanRunner{LLM: planLLM}
		run, err := pr.RunPlanTurn(context.Background(), agentrt.PlanTurnRequest{
			Dir:        dir,
			SchemaKind: agentrt.PlanSchemaPlan,
			Prompt:     "plan this",
		})
		if err != nil || run.Envelope.Status != "SUCCESS" {
			t.Fatalf("RunPlanTurn(plan) = %+v, %v", run, err)
		}
		if !strings.Contains(string(run.Envelope.StructuredOutput), `"questions":[]`) || !strings.Contains(string(run.Envelope.StructuredOutput), `"Greet"`) {
			t.Fatalf("structured_output = %s", run.Envelope.StructuredOutput)
		}

		combLLM := &scriptedLLM{steps: []scriptedStep{
			callStep("submit_triage_plan", map[string]any{
				"workable": true,
				"kind":     "bugfix",
				"risk":     "medium",
				"reason":   "Scoped fix.",
				"plan":     "",
			}, 10, 5, 0, 0),
			callStep("submit_triage_plan", map[string]any{
				"workable":  true,
				"kind":      "bugfix",
				"risk":      "medium",
				"reason":    "Scoped fix.",
				"plan":      "Fix Greet in main.go.",
				"questions": []any{"Keep default? (Recommended: yes)"},
			}, 20, 10, 0, 0),
		}}
		pr2 := &PlanRunner{LLM: combLLM}
		run2, err := pr2.RunPlanTurn(context.Background(), agentrt.PlanTurnRequest{
			Dir:        dir,
			SchemaKind: agentrt.PlanSchemaTriagePlan,
			Prompt:     "triage and plan",
		})
		if err != nil || run2.Envelope.Status != "SUCCESS" {
			t.Fatalf("RunPlanTurn(triage_plan) = %+v, %v", run2, err)
		}
		if !strings.Contains(string(run2.Envelope.StructuredOutput), "Recommended: yes") {
			t.Fatalf("structured_output = %s", run2.Envelope.StructuredOutput)
		}
	})
}

func TestPlanRunnerFailureModesAndLimits(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	// Unsupported schema kind fails before running.
	badSchemaReq := agentrt.PlanTurnRequest{Dir: dir, SchemaKind: agentrt.PlanSchemaKind("bogus")}
	if _, err := (&PlanRunner{LLM: &scriptedLLM{}}).RunPlanTurn(context.Background(), badSchemaReq); err == nil {
		t.Fatal("unsupported schema kind succeeded, want error")
	}

	// Invalid model name via NewModel fails cleanly.
	badModelPR := &PlanRunner{NewModel: func(context.Context, string) (model.LLM, error) { return &scriptedLLM{}, nil }}
	badModelReq := agentrt.PlanTurnRequest{Dir: dir, SchemaKind: agentrt.PlanSchemaTriage, Model: "-bad"}
	if _, err := badModelPR.RunPlanTurn(context.Background(), badModelReq); err == nil {
		t.Fatal("invalid model succeeded, want error")
	}

	// Model stopping without calling submit_* returns Incomplete=true.
	stopRun, err := (&PlanRunner{LLM: &scriptedLLM{}}).RunPlanTurn(context.Background(), agentrt.PlanTurnRequest{
		Dir:        dir,
		SchemaKind: agentrt.PlanSchemaTriage,
		Prompt:     "hi",
	})
	if err != nil || !stopRun.Incomplete || !strings.Contains(stopRun.IncompleteReason, "submit_triage") {
		t.Fatalf("stop without submit = %+v, %v", stopRun, err)
	}

	// MaxSteps cap returns Incomplete=true.
	capLLM := &scriptedLLM{steps: []scriptedStep{
		callStep("list_dir", map[string]any{"path": "."}, 10, 5, 0, 0),
		callStep("list_dir", map[string]any{"path": "."}, 10, 5, 0, 0),
	}}
	capRun, err := (&PlanRunner{LLM: capLLM, MaxSteps: 1}).RunPlanTurn(context.Background(), agentrt.PlanTurnRequest{
		Dir:        dir,
		SchemaKind: agentrt.PlanSchemaPlan,
		Prompt:     "hi",
	})
	if err != nil || !capRun.Incomplete || !strings.Contains(capRun.IncompleteReason, "max_steps") {
		t.Fatalf("max_steps = %+v, %v", capRun, err)
	}

	// Transient 429 error returns Incomplete=true; permanent 400 error returns ERROR.
	transientRun, err := (&PlanRunner{LLM: &scriptedLLM{steps: []scriptedStep{{err: genai.APIError{Code: 429, Message: "rate limit"}}}}}).RunPlanTurn(context.Background(), agentrt.PlanTurnRequest{
		Dir:        dir,
		SchemaKind: agentrt.PlanSchemaTriage,
		Prompt:     "hi",
	})
	if err != nil || !transientRun.Incomplete || transientRun.Envelope.Status != "INCOMPLETE" {
		t.Fatalf("transient = %+v, %v", transientRun, err)
	}
	permRun, err := (&PlanRunner{LLM: &scriptedLLM{steps: []scriptedStep{{err: errors.New("bad request")}}}}).RunPlanTurn(context.Background(), agentrt.PlanTurnRequest{
		Dir:        dir,
		SchemaKind: agentrt.PlanSchemaTriage,
		Prompt:     "hi",
	})
	if err != nil || permRun.Incomplete || permRun.Envelope.Status != "ERROR" {
		t.Fatalf("permanent = %+v, %v", permRun, err)
	}

	// Timeout returns TimedOut > 0; parent cancel returns ctx.Err().
	slowLLM := &scriptedLLM{steps: []scriptedStep{{delay: 2 * time.Second}}}
	timeoutRun, err := (&PlanRunner{LLM: slowLLM}).RunPlanTurn(context.Background(), agentrt.PlanTurnRequest{
		Dir:        dir,
		SchemaKind: agentrt.PlanSchemaTriage,
		Prompt:     "hi",
		Timeout:    25 * time.Millisecond,
	})
	if err != nil || timeoutRun.TimedOut == 0 || timeoutRun.Envelope.Status != "TIMEOUT" {
		t.Fatalf("timeout = %+v, %v", timeoutRun, err)
	}

	cancelCtx, cancel := context.WithCancel(context.Background())
	cancel()
	cancelRun, err := (&PlanRunner{LLM: &scriptedLLM{steps: []scriptedStep{{err: context.Canceled}}}}).RunPlanTurn(cancelCtx, agentrt.PlanTurnRequest{
		Dir:        dir,
		SchemaKind: agentrt.PlanSchemaTriage,
		Prompt:     "hi",
	})
	if !errors.Is(err, context.Canceled) || cancelRun.Envelope.Status != "CANCELED" {
		t.Fatalf("cancel = %+v, %v", cancelRun, err)
	}
}
