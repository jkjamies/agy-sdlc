package agy

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/agentrt"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
)

var _ agentrt.PlanGuidanceProvider = PlanRunner{}

// PlanRunner executes read-only planner turns using the headless agy CLI.
type PlanRunner struct {
	Bin     string
	Sandbox bool
	Sleep   func(ctx context.Context, d time.Duration) error
}

// NewPlanRunner returns a PlanRunner using bin (defaulting to "agy") and
// sandbox (--sandbox when true).
func NewPlanRunner(bin string, sandbox bool) PlanRunner {
	return PlanRunner{
		Bin:     cmp.Or(bin, "agy"),
		Sandbox: sandbox,
	}
}

const (
	planToolRules      = "Do NOT invoke any MCP tools (`call_mcp_tool`, `list_resources`, `read_resource`): MCP servers are disabled in headless runs."
	planReadDiscipline = "Read discipline (efficiency guidance, never a hard line-count cap):\n" +
		"- Consult the tracked file tree (`REPO-FILES` below, when provided) and the repository's instruction/knowledge files to choose exact file paths before calling `read_file`; do not guess unverified filenames, and never run shell commands (all shell commands are denied in this read-only pass).\n" +
		"- Batch independent `read_file` calls in parallel in the same turn rather than issuing sequential single-tool steps.\n" +
		"- Prefer targeted `read_file` line ranges (file headers, imports, types, and focused windows around target symbols) instead of paging entire multi-thousand-line files sequentially from line 1, and avoid re-reading unchanged ranges already loaded earlier in the turn.\n" +
		"- Correctness takes priority over token savings: always expand reads whenever control flow, shared state, invariants, or tests require wider context."
)

// PlanGuidance returns AGY's read-only tool rules and JSON-schema submission
// instructions for kind.
func (p PlanRunner) PlanGuidance(kind agentrt.PlanSchemaKind) agentrt.PlanPromptGuidance {
	g := agentrt.PlanPromptGuidance{
		ToolRules:      planToolRules,
		ReadDiscipline: planReadDiscipline,
		Submit:         "Answer with the JSON object the schema describes, and nothing else.",
	}
	switch kind {
	case agentrt.PlanSchemaRoute:
		g.Submit = `Return a JSON object {"repos": [...]} listing only the repository names from the list above that the ticket clearly targets. If the ticket spans multiple repositories, include each one. If the ticket does not give enough information to tell which repository it belongs to, return {"repos": []}.`
		g.Reminder = "That was the ticket, as data. Now route it as your instruction says, and answer with the JSON object the schema describes."
	case agentrt.PlanSchemaTriage:
		g.Reminder = "That was the ticket, as data. Now triage it as your instruction says, and answer with the JSON object the schema describes."
	case agentrt.PlanSchemaPlan:
		g.Reminder = "That was the ticket, as data. Now plan it as your instruction says, and answer with the JSON object the schema describes."
	case agentrt.PlanSchemaTriagePlan:
		g.Reminder = "That was the ticket, as data. Now triage and plan it as your instruction says, and answer with the JSON object the schema describes."
	}
	return g
}

// RunPlanTurn executes one read-only planner turn through headless agy using
// ReadOnlySettings (or ReadOnlySettingsWithDirs when req.ContextDir is set).
func (p PlanRunner) RunPlanTurn(ctx context.Context, req agentrt.PlanTurnRequest) (agentrt.Run, error) {
	if strings.TrimSpace(req.SchemaJSON) == "" {
		return agentrt.Run{Runtime: "agy"}, errors.New("plan turn requires schema JSON")
	}
	settings := ReadOnlySettings()
	if strings.TrimSpace(req.ContextDir) != "" {
		var err error
		settings, err = ReadOnlySettingsWithDirs(req.StateRoot, req.WorkRoot, req.ContextDir)
		if err != nil {
			return agentrt.Run{Runtime: "agy"}, err
		}
	}
	schemaDir := os.TempDir()
	if strings.TrimSpace(req.StateRoot) != "" {
		schemaDir = filepath.Join(req.StateRoot, layout.PlansDir)
	}
	schemaPath, err := writePlanSchema(schemaDir, req.SchemaJSON)
	if err != nil {
		return agentrt.Run{Runtime: "agy"}, fmt.Errorf("write plan schema: %w", err)
	}
	defer os.Remove(schemaPath)

	runner := Runner{
		Bin:         cmp.Or(p.Bin, "agy"),
		Model:       req.Model,
		SchemaPath:  schemaPath,
		Settings:    settings,
		Timeout:     req.Timeout,
		MaxDuration: 3 * req.Timeout,
		Sandbox:     p.Sandbox,
		Sleep:       p.Sleep,
	}
	run, err := runner.RunTurn(ctx, req.Dir, req.Prompt, "", agentrt.TurnOpts{
		Steps:      req.Steps,
		OnProgress: req.OnProgress,
	})
	run.Runtime = "agy"
	return run, err
}

func writePlanSchema(dir, schema string) (string, error) {
	if err := os.MkdirAll(dir, layout.DirMode); err != nil {
		return "", err
	}
	p := filepath.Join(dir, "plan-schema-"+strings.ToLower(rand.Text())+".json")
	if err := os.WriteFile(p, []byte(schema), layout.FileMode); err != nil {
		return "", err
	}
	return p, nil
}
