package agy

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/agentrt"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
)

func TestPlanRunnerGuidanceCoversAllSchemaKinds(t *testing.T) {
	pr := NewPlanRunner("", true)
	if pr.Bin != "agy" || !pr.Sandbox {
		t.Fatalf("NewPlanRunner() = %+v", pr)
	}
	for _, tc := range []struct {
		kind   agentrt.PlanSchemaKind
		submit string
		remind string
	}{
		{agentrt.PlanSchemaRoute, `"repos"`, "route it"},
		{agentrt.PlanSchemaTriage, "schema describes", "triage it"},
		{agentrt.PlanSchemaPlan, "schema describes", "plan it"},
		{agentrt.PlanSchemaTriagePlan, "schema describes", "triage and plan it"},
		{agentrt.PlanSchemaKind("other"), "schema describes", ""},
	} {
		g := pr.PlanGuidance(tc.kind)
		if !strings.Contains(g.ToolRules, "MCP") || !strings.Contains(g.ReadDiscipline, "REPO-FILES") {
			t.Fatalf("PlanGuidance(%q) = %+v", tc.kind, g)
		}
		if !strings.Contains(g.Submit, tc.submit) {
			t.Fatalf("PlanGuidance(%q).Submit = %q, want %q", tc.kind, g.Submit, tc.submit)
		}
		if tc.remind != "" && !strings.Contains(g.Reminder, tc.remind) {
			t.Fatalf("PlanGuidance(%q).Reminder = %q, want %q", tc.kind, g.Reminder, tc.remind)
		}
	}
}

func TestPlanRunnerRunPlanTurnAndErrorPaths(t *testing.T) {
	tmp := t.TempDir()
	argsFile := filepath.Join(tmp, "args.txt")
	bin := filepath.Join(tmp, "fake-agy")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"" + argsFile + "\"\nprintf '%s\\n' '{\"conversation_id\":\"c1\",\"status\":\"SUCCESS\",\"structured_output\":{\"workable\":true,\"kind\":\"docs\",\"risk\":\"low\",\"reason\":\"ok\"},\"usage\":{\"input_tokens\":10,\"output_tokens\":5,\"total_tokens\":15}}'\n"
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}

	pr := NewPlanRunner(bin, true)
	workDir := filepath.Join(tmp, "work")
	stateDir := filepath.Join(tmp, "state")
	ctxDir := filepath.Join(tmp, "ctx")
	for _, d := range []string{workDir, stateDir, ctxDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	// Empty schema JSON is refused.
	if res, err := pr.RunPlanTurn(context.Background(), agentrt.PlanTurnRequest{Dir: workDir}); err == nil || res.Runtime != "agy" {
		t.Fatalf("RunPlanTurn(empty schema) = %+v, %v; want error", res, err)
	}

	// Invalid ContextDir overlapping StateRoot fails before spawning agy.
	overlapReq := agentrt.PlanTurnRequest{
		Dir:        workDir,
		StateRoot:  stateDir,
		WorkRoot:   workDir,
		ContextDir: stateDir,
		SchemaJSON: `{"type":"object"}`,
	}
	if res, err := pr.RunPlanTurn(context.Background(), overlapReq); err == nil || res.Runtime != "agy" {
		t.Fatalf("RunPlanTurn(overlapping ctxDir) = %+v, %v; want error", res, err)
	}

	// StateRoot pointing to a regular file fails MkdirAll for plans dir.
	notDir := filepath.Join(tmp, "not-a-dir")
	if err := os.WriteFile(notDir, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	fileStateReq := agentrt.PlanTurnRequest{
		Dir:        workDir,
		StateRoot:  notDir,
		SchemaJSON: `{"type":"object"}`,
	}
	if _, err := pr.RunPlanTurn(context.Background(), fileStateReq); err == nil {
		t.Fatal("RunPlanTurn(file as StateRoot) = nil, want error")
	}

	// Read-only plans dir fails WriteFile.
	roState := filepath.Join(tmp, "ro-state")
	roPlans := filepath.Join(roState, layout.PlansDir)
	if err := os.MkdirAll(roPlans, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(roPlans, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(roPlans, 0o700) })
	roReq := agentrt.PlanTurnRequest{
		Dir:        workDir,
		StateRoot:  roState,
		SchemaJSON: `{"type":"object"}`,
	}
	if _, err := pr.RunPlanTurn(context.Background(), roReq); err == nil {
		t.Fatal("RunPlanTurn(read-only plans dir) = nil, want error")
	}

	// Happy path with StateRoot + ContextDir + Steps.
	var steps bytes.Buffer
	res, err := pr.RunPlanTurn(context.Background(), agentrt.PlanTurnRequest{
		Dir:        workDir,
		StateRoot:  stateDir,
		WorkRoot:   workDir,
		ContextDir: ctxDir,
		SchemaKind: agentrt.PlanSchemaTriage,
		SchemaJSON: `{"type":"object"}`,
		Prompt:     "triage prompt",
		Model:      "gemini-4-neon-high",
		Timeout:    time.Minute,
		Steps:      &steps,
	})
	if err != nil {
		t.Fatalf("RunPlanTurn(with ctxDir) error = %v", err)
	}
	if res.Runtime != "agy" || res.Envelope.Status != "SUCCESS" {
		t.Fatalf("RunPlanTurn() = %+v", res)
	}
	rawArgs, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatal(err)
	}
	args := strings.Split(strings.TrimSpace(string(rawArgs)), "\n")
	if !slices.Contains(args, "--sandbox") || !slices.Contains(args, "gemini-4-neon-high") {
		t.Fatalf("args = %q", args)
	}
	idx := slices.Index(args, "--settings")
	if idx < 0 || idx+1 >= len(args) {
		t.Fatalf("missing --settings in %q", args)
	}
	var parsed inlineSettings
	if err := json.Unmarshal([]byte(args[idx+1]), &parsed); err != nil {
		t.Fatalf("parse settings %q: %v", args[idx+1], err)
	}
	if !slices.Contains(parsed.Permissions.Deny, "write_file(*)") || !slices.Contains(parsed.Permissions.Deny, "command(*)") || !slices.Contains(parsed.Permissions.Deny, "mcp(*)") {
		t.Fatalf("deny rules = %v", parsed.Permissions.Deny)
	}
	if !slices.Contains(parsed.Permissions.Allow, "read_file("+ctxDir+")") {
		t.Fatalf("allow rules = %v, want read_file(%s)", parsed.Permissions.Allow, ctxDir)
	}

	// Happy path without StateRoot or ContextDir uses temp schema dir and ReadOnlySettings.
	res2, err := pr.RunPlanTurn(context.Background(), agentrt.PlanTurnRequest{
		Dir:        workDir,
		SchemaKind: agentrt.PlanSchemaPlan,
		SchemaJSON: `{"type":"object"}`,
		Prompt:     "plan prompt",
		Timeout:    time.Minute,
	})
	if err != nil || res2.Runtime != "agy" || res2.Envelope.Status != "SUCCESS" {
		t.Fatalf("RunPlanTurn(no state/ctx) = %+v, %v", res2, err)
	}
}
