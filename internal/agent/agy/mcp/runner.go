// Package mcp implements the Antigravity CLI Layer 2b MCP hydration turn runner
// and MCP server/tool discoverer. It is kept separate from internal/agent/agy
// so cmd/agy-worker never links MCP discovery or execution.
package mcp

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/agent/agy"
	"github.com/jkjamies/agy-sdlc/internal/platform/agentrt"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
)

const (
	defaultHydrateTimeout     = 2 * time.Minute
	defaultHydrateMaxDuration = 5 * time.Minute
)

var _ agentrt.MCPGuidanceProvider = Runner{}

// Runner executes one isolated headless agy turn restricted strictly to the
// allowlisted MCP server/tool rules via agy.HydratorSettings.
type Runner struct {
	Bin     string
	Sandbox bool
	Sleep   func(ctx context.Context, d time.Duration) error
	Run     func(ctx context.Context, runner agy.Runner, dir, prompt string) (agentrt.Run, error)
}

// MCPGuidance returns AGY-native tool and structured-output prompt guidance.
func (Runner) MCPGuidance() agentrt.MCPPromptGuidance {
	return agentrt.MCPPromptGuidance{
		ToolRules: "- Do NOT call `search_web` or any web-search, web-browsing, file (`read_file`, `write_file`), shell (`command`), or URL (`read_url`, `execute_url`, `download_url`) tools.",
		Submit:    "- Return a single JSON object matching the provided JSON schema.",
	}
}

// RunMCPTurn runs one isolated headless agy turn against req.AllowedTools.
func (r Runner) RunMCPTurn(ctx context.Context, req agentrt.MCPTurnRequest) (agentrt.Run, error) {
	if len(req.AllowedTools) == 0 {
		return agentrt.Run{Runtime: "agy"}, errors.New("mcp hydration requires at least one enabled MCP tool")
	}
	settings, err := agy.HydratorSettings(req.AllowedTools)
	if err != nil {
		return agentrt.Run{Runtime: "agy"}, err
	}
	tmpDir, err := os.MkdirTemp("", "sdlc-mcp-hydrate-*")
	if err != nil {
		return agentrt.Run{Runtime: "agy"}, fmt.Errorf("create mcp hydration temp dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()
	if err := os.Chmod(tmpDir, layout.DirMode); err != nil {
		return agentrt.Run{Runtime: "agy"}, err
	}
	workDir := filepath.Join(tmpDir, "work")
	if err := os.MkdirAll(workDir, layout.DirMode); err != nil {
		return agentrt.Run{Runtime: "agy"}, err
	}
	schemaPath := filepath.Join(tmpDir, "schema.json")
	if err := os.WriteFile(schemaPath, []byte(req.SchemaJSON), layout.FileMode); err != nil {
		return agentrt.Run{Runtime: "agy"}, fmt.Errorf("write mcp hydration schema: %w", err)
	}
	timeout := req.Timeout
	if timeout <= 0 {
		timeout = defaultHydrateTimeout
	}
	maxDur := req.MaxDuration
	if maxDur <= 0 {
		maxDur = defaultHydrateMaxDuration
	}
	if timeout > maxDur {
		timeout = maxDur
	}
	runner := agy.Runner{
		Bin:         cmp.Or(strings.TrimSpace(r.Bin), "agy"),
		Model:       strings.TrimSpace(req.Model),
		Timeout:     timeout,
		MaxDuration: maxDur,
		SchemaPath:  schemaPath,
		Settings:    settings,
		Sandbox:     r.Sandbox,
		Steps:       req.Steps,
		Sleep:       r.Sleep,
	}
	if r.Run != nil {
		run, err := r.Run(ctx, runner, workDir, req.Prompt)
		if run.Runtime == "" {
			run.Runtime = "agy"
		}
		return run, err
	}
	run, err := runner.RunTurn(ctx, workDir, req.Prompt, "", agentrt.TurnOpts{
		MaxDuration: maxDur,
		Steps:       req.Steps,
		OnProgress:  req.OnProgress,
	})
	if run.Runtime == "" {
		run.Runtime = "agy"
	}
	return run, err
}
