package hydrator

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/agy"
	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

const (
	defaultMCPHydrateTimeout     = 2 * time.Minute
	defaultMCPHydrateMaxDuration = 5 * time.Minute
)

const mcpHydrateSchema = `{
  "type": "object",
  "required": ["items", "link_warnings", "warnings"],
  "properties": {
    "items": {
      "type": "array",
      "items": {
        "type": "object",
        "required": ["tool", "kind", "title", "body"],
        "properties": {
          "url": { "type": "string" },
          "ref": { "type": "string" },
          "tool": { "type": "string" },
          "kind": { "type": "string", "enum": ["mcp", "remotelink"] },
          "title": { "type": "string" },
          "body": { "type": "string" }
        }
      }
    },
    "link_warnings": {
      "type": "array",
      "items": {
        "type": "object",
        "required": ["url", "warning"],
        "properties": {
          "url": { "type": "string" },
          "warning": { "type": "string" }
        }
      }
    },
    "warnings": {
      "type": "array",
      "items": { "type": "string" }
    }
  }
}
`

// AgyMCPRunner runs headless agy with strict HydratorSettings to hydrate ticket context via MCP.
type AgyMCPRunner struct {
	Bin         string
	PlansDir    string
	StateRoot   string
	WorkRoot    string
	OwnRoot     string
	Model       func() (string, string, error)
	Sandbox     bool
	Timeout     time.Duration
	MaxDuration time.Duration
	Now         func() time.Time
	Fence       func(label string) string
	Sleep       func(ctx context.Context, d time.Duration) error
	Run         func(ctx context.Context, runner agy.Runner, dir, prompt string) (agy.Run, error)
}

type mcpStructuredOutput struct {
	Items        []MCPItemResult  `json:"items"`
	LinkWarnings []MCPLinkWarning `json:"link_warnings"`
	Warnings     []string         `json:"warnings"`
}

type mcpTurnSetup struct {
	runner    agy.Runner
	workDir   string
	prompt    string
	model     string
	why       string
	maxTokens int64
}

type mcpTurnResult struct {
	run          agy.Run
	elapsed      time.Duration
	tokenCapHit  bool
	cappedTokens int64
	err          error
}

func (r AgyMCPRunner) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r AgyMCPRunner) fence(label, body string) string {
	mark := label + "-" + strings.ToLower(rand.Text())
	if r.Fence != nil {
		mark = r.Fence(label)
	}
	clean := strings.ReplaceAll(body, mark, "")
	return "<<<" + mark + "\n" + clean + "\n" + mark + ">>>"
}

// HydrateLinks runs one isolated headless agy turn restricted to the active MCP allowlist.
func (r AgyMCPRunner) HydrateLinks(ctx context.Context, in MCPPassInput) (MCPPassResult, error) {
	if len(in.EnabledTools) == 0 && len(in.Tools) == 0 {
		return MCPPassResult{}, errors.New("mcp hydration requires at least one enabled MCP tool")
	}
	activeTools, allowedSpecs, err := resolveEffectiveMCPTools(in)
	if err != nil {
		return MCPPassResult{}, err
	}
	if len(allowedSpecs) == 0 {
		return MCPPassResult{}, nil
	}
	setup, cleanup, err := r.prepareTurn(in, activeTools, allowedSpecs)
	if err != nil {
		return MCPPassResult{}, err
	}
	defer cleanup()

	turn := r.executeTurn(ctx, setup, in.RecordID)
	return r.buildPassResult(ctx, turn, setup)
}

func (r AgyMCPRunner) prepareTurn(in MCPPassInput, activeTools []MCPToolInfo, allowedSpecs []string) (mcpTurnSetup, func(), error) {
	var cleanups []func()
	cleanupAll := func() {
		for _, fn := range cleanups {
			fn()
		}
	}
	var readOnlyDirs []string
	ctxDir := strings.TrimSpace(in.ContextDir)
	if ctxDir != "" {
		readOnlyDirs = append(readOnlyDirs, ctxDir)
	}
	checkout := strings.TrimSpace(in.Checkout)
	settings, err := agy.HydratorSettingsWithScope(allowedSpecs, agy.HydratorReadScope{
		Checkout:     checkout,
		ReadOnlyDirs: readOnlyDirs,
		StateRoot:    r.StateRoot,
		WorkRoot:     r.WorkRoot,
		OwnRoot:      r.OwnRoot,
	})
	if err != nil {
		return mcpTurnSetup{}, nil, err
	}
	var stagedRepoFilesPath string
	if len(in.RepoFiles) > 0 {
		stagedPath, createdDir, serr := stageMCPRepoFiles(ctxDir, in.RepoFiles)
		if serr != nil {
			return mcpTurnSetup{}, nil, serr
		}
		if stagedPath != "" {
			stagedRepoFilesPath = stagedPath
			if createdDir != "" {
				readOnlyDirs = append(readOnlyDirs, createdDir)
				cleanups = append(cleanups, func() { _ = os.RemoveAll(createdDir) })
				settings, err = agy.HydratorSettingsWithScope(allowedSpecs, agy.HydratorReadScope{
					Checkout:     checkout,
					ReadOnlyDirs: readOnlyDirs,
					StateRoot:    r.StateRoot,
					WorkRoot:     r.WorkRoot,
					OwnRoot:      r.OwnRoot,
				})
				if err != nil {
					cleanupAll()
					return mcpTurnSetup{}, nil, err
				}
			} else {
				cleanups = append(cleanups, func() { _ = os.Remove(stagedPath) })
			}
		}
	}
	model, why, err := r.resolveModel(in)
	if err != nil {
		cleanupAll()
		return mcpTurnSetup{}, nil, err
	}
	tmpDir, err := os.MkdirTemp("", "agy-mcp-hydrate-*")
	if err != nil {
		cleanupAll()
		return mcpTurnSetup{}, nil, fmt.Errorf("create mcp hydration temp dir: %w", err)
	}
	cleanups = append(cleanups, func() { _ = os.RemoveAll(tmpDir) })
	if err := os.Chmod(tmpDir, layout.DirMode); err != nil {
		cleanupAll()
		return mcpTurnSetup{}, nil, err
	}
	workDir := checkout
	if workDir == "" {
		workDir = filepath.Join(tmpDir, "work")
		if err := os.MkdirAll(workDir, layout.DirMode); err != nil {
			cleanupAll()
			return mcpTurnSetup{}, nil, err
		}
	}
	schemaPath := filepath.Join(tmpDir, "schema.json")
	if err := os.WriteFile(schemaPath, []byte(mcpHydrateSchema), layout.FileMode); err != nil {
		cleanupAll()
		return mcpTurnSetup{}, nil, fmt.Errorf("write mcp hydration schema: %w", err)
	}
	timeout := r.Timeout
	if timeout <= 0 {
		timeout = defaultMCPHydrateTimeout
	}
	maxDur := r.MaxDuration
	if maxDur <= 0 {
		maxDur = defaultMCPHydrateMaxDuration
	}
	if maxDur < timeout {
		maxDur = timeout
	}
	maxTokens := in.MaxTokens
	if maxTokens <= 0 {
		maxTokens = ctxbundle.DefaultMaxTokens
	}
	runner := agy.Runner{
		Bin:         cmp.Or(strings.TrimSpace(r.Bin), "agy"),
		Model:       model,
		Timeout:     timeout,
		MaxDuration: maxDur,
		SchemaPath:  schemaPath,
		Settings:    settings,
		Sandbox:     r.Sandbox,
		Sleep:       r.Sleep,
	}
	promptInput := in
	promptInput.Tools = activeTools
	promptInput.EnabledTools = allowedSpecs
	promptInput.repoFilesPath = stagedRepoFilesPath
	prompt := buildMCPHydratePrompt(promptInput, r.fence)
	return mcpTurnSetup{
		runner:    runner,
		workDir:   workDir,
		prompt:    prompt,
		model:     model,
		why:       why,
		maxTokens: maxTokens,
	}, cleanupAll, nil
}

func (r AgyMCPRunner) executeTurn(ctx context.Context, setup mcpTurnSetup, recordID string) mcpTurnResult {
	started := r.now()
	prog, stepFile := startMCPPlanProgress(r.PlansDir, recordID, setup.model, started, r.now)
	defer prog.close()
	runner := setup.runner
	if stepFile != nil {
		defer func() { _ = stepFile.Close() }()
		runner.Steps = stepFile
	}
	turnCtx, cancelTurn := context.WithCancel(ctx)
	defer cancelTurn()

	var tokenCapHit atomic.Bool
	var cappedTokens atomic.Int64
	onProgress := func(tp agy.TurnProgress) {
		if prog != nil {
			prog.step(tp)
		}
		if setup.maxTokens > 0 && tp.Usage != nil {
			used := tp.Usage.TotalTokens
			if used <= 0 {
				used = max(tp.Usage.InputTokens, 0) + max(tp.Usage.OutputTokens, 0)
			}
			if used >= setup.maxTokens && tokenCapHit.CompareAndSwap(false, true) {
				cappedTokens.Store(used)
				cancelTurn()
			}
		}
	}
	var run agy.Run
	var err error
	if r.Run != nil {
		run, err = r.Run(turnCtx, runner, setup.workDir, setup.prompt)
	} else {
		run, err = runner.RunTurnOpts(turnCtx, setup.workDir, setup.prompt, "", agy.TurnOpts{
			Steps:      stepFile,
			OnProgress: onProgress,
		})
	}
	return mcpTurnResult{
		run:          run,
		elapsed:      r.now().Sub(started),
		tokenCapHit:  tokenCapHit.Load(),
		cappedTokens: cappedTokens.Load(),
		err:          err,
	}
}

func (r AgyMCPRunner) buildPassResult(ctx context.Context, turn mcpTurnResult, setup mcpTurnSetup) (MCPPassResult, error) {
	tel := buildMCPTelemetry(turn.run, setup.model, setup.why, turn.elapsed, r.now())
	if turn.tokenCapHit && ctx.Err() == nil {
		if tel == nil {
			tel = &MCPTelemetry{
				Model:        task.Model{ID: setup.model},
				Rounds:       1,
				Usage:        task.Usage{Input: turn.cappedTokens},
				AgentSeconds: max(turn.elapsed.Seconds(), 0),
				FinishedAt:   r.now().UTC(),
				Why:          setup.why,
			}
		}
		tel.Outcome = "capped"
		capMsg := fmt.Sprintf("mcp hydration stopped at %d-token limit (%d tokens used)", setup.maxTokens, turn.cappedTokens)
		return MCPPassResult{
			Warnings:  []string{capMsg},
			Telemetry: tel,
		}, nil
	}
	if turn.err != nil {
		if tel != nil {
			tel.Outcome = "failed"
		}
		return MCPPassResult{Telemetry: tel}, fmt.Errorf("mcp hydration runner: %w", turn.err)
	}
	if problem := mcpRunProblem(turn.run); problem != "" {
		if tel != nil {
			tel.Outcome = "failed"
		}
		return MCPPassResult{Telemetry: tel}, errors.New(sanitizeMCPText(problem, maxMCPWarningRunes))
	}
	out, err := parseMCPOutput(turn.run.Envelope.StructuredOutput)
	if err != nil {
		if tel != nil {
			tel.Outcome = "failed"
		}
		return MCPPassResult{Telemetry: tel}, fmt.Errorf("parse mcp hydration output: %w", err)
	}
	warnings := out.Warnings
	if len(turn.run.Denied) > 0 {
		deniedMsg := "agy denied off-scope tool: " + strings.Join(turn.run.Denied, ", ")
		warnings = append([]string{deniedMsg}, warnings...)
	}
	return MCPPassResult{
		Items:        out.Items,
		LinkWarnings: out.LinkWarnings,
		Warnings:     warnings,
		Telemetry:    tel,
	}, nil
}

type mcpPlanProgress struct {
	mu       sync.Mutex
	root     *os.Root
	progName string
	now      func() time.Time
	snap     task.PlanProgress
}

func startMCPPlanProgress(plansDir, recordID, model string, started time.Time, nowFn func() time.Time) (*mcpPlanProgress, *os.File) {
	dir := strings.TrimSpace(plansDir)
	cleanID := strings.TrimSpace(recordID)
	if dir == "" || !task.ValidID(cleanID) {
		return nil, nil
	}
	if err := os.MkdirAll(dir, layout.DirMode); err != nil {
		return nil, nil
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, nil
	}
	lowerID := strings.ToLower(cleanID)
	stepName := lowerID + "-hydrate.steps.log"
	stepFile, err := createConfinedStepLog(root, stepName)
	stepLog := ""
	if err == nil {
		stepLog = stepName
	} else {
		stepFile = nil
	}
	if nowFn == nil {
		nowFn = time.Now
	}
	ts := started.UTC()
	p := &mcpPlanProgress{
		root:     root,
		progName: lowerID + ".progress.json",
		now:      nowFn,
		snap: task.PlanProgress{
			RecordID:  cleanID,
			Stage:     task.StageHydrating,
			Model:     model,
			StepLog:   stepLog,
			StartedAt: ts,
			UpdatedAt: ts,
		},
	}
	p.write()
	return p, stepFile
}

func createConfinedStepLog(root *os.Root, stepName string) (*os.File, error) {
	tmpName := ".tmp-hydrate-" + strings.ToLower(rand.Text())
	f, err := root.OpenFile(tmpName, os.O_CREATE|os.O_EXCL|os.O_WRONLY, layout.FileMode)
	if err != nil {
		return nil, err
	}
	if err := f.Chmod(layout.FileMode); err != nil {
		_ = f.Close()
		_ = root.Remove(tmpName)
		return nil, err
	}
	if err := root.Rename(tmpName, stepName); err != nil {
		_ = f.Close()
		_ = root.Remove(tmpName)
		return nil, err
	}
	return f, nil
}

func writeRootAtomicFile(root *os.Root, name string, data []byte, mode os.FileMode) error {
	tmpName := ".tmp-progress-" + strings.ToLower(rand.Text())
	f, err := root.OpenFile(tmpName, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	_, werr := f.Write(data)
	if werr == nil {
		werr = f.Chmod(mode)
	}
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = root.Rename(tmpName, name)
	}
	if werr != nil {
		_ = root.Remove(tmpName)
	}
	return werr
}

func (p *mcpPlanProgress) step(tp agy.TurnProgress) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.snap.UpdatedAt = p.now().UTC()
	p.snap.StepIndex = tp.StepIndex
	p.snap.StepTool = tp.ToolName
	p.snap.StepBreadcrumb = tp.Breadcrumb
	p.writeLocked()
}

func (p *mcpPlanProgress) write() {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.writeLocked()
}

func (p *mcpPlanProgress) writeLocked() {
	if p.root == nil || p.progName == "" {
		return
	}
	b, err := json.MarshalIndent(p.snap, "", "  ")
	if err != nil {
		return
	}
	_ = writeRootAtomicFile(p.root, p.progName, append(b, '\n'), layout.FileMode)
}

func (p *mcpPlanProgress) close() {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.root == nil {
		return
	}
	if p.progName != "" {
		_ = p.root.Remove(p.progName)
	}
	_ = p.root.Close()
	p.root = nil
	p.progName = ""
}

func (r AgyMCPRunner) resolveModel(in MCPPassInput) (string, string, error) {
	model, why := strings.TrimSpace(in.Model), strings.TrimSpace(in.ModelWhy)
	if model == "" && r.Model != nil {
		m, mWhy, err := r.Model()
		if err != nil {
			return "", "", fmt.Errorf("choose hydrator model: %w", err)
		}
		model, why = strings.TrimSpace(m), strings.TrimSpace(mWhy)
	}
	if model == "" {
		model, why = task.DefaultHydratorModel, "the built-in default"
	} else if why == "" {
		why = "the hydrator model"
	}
	if !task.ValidModel(model) {
		return "", "", fmt.Errorf("invalid hydrator model %q", model)
	}
	return model, why, nil
}

func resolveEffectiveMCPTools(in MCPPassInput) ([]MCPToolInfo, []string, error) {
	raw := in.Tools
	if len(raw) == 0 {
		raw = make([]MCPToolInfo, 0, len(in.EnabledTools))
		for _, spec := range in.EnabledTools {
			raw = append(raw, MCPToolInfo{Spec: spec})
		}
	}
	seen := make(map[string]bool, len(raw))
	var active []MCPToolInfo
	var specs []string
	for _, item := range raw {
		srv, name, ok := ctxbundle.ParseMCPTool(strings.TrimSpace(item.Spec))
		if !ok {
			return nil, nil, fmt.Errorf("invalid hydrator MCP tool %q", item.Spec)
		}
		spec := srv + "/" + name
		if seen[spec] {
			continue
		}
		seen[spec] = true
		active = append(active, MCPToolInfo{
			Spec:        spec,
			Description: sanitizeMCPText(item.Description, maxMCPToolDescRunes),
		})
		specs = append(specs, spec)
	}
	return active, specs, nil
}

func buildMCPTelemetry(run agy.Run, model, why string, elapsed time.Duration, now time.Time) *MCPTelemetry {
	if run.Envelope.Usage == nil && run.Envelope.Status != "SUCCESS" {
		return nil
	}
	var u task.Usage
	if eu := run.Envelope.Usage; eu != nil {
		u = task.Usage{
			Input:     max(eu.InputTokens, 0),
			Output:    max(eu.OutputTokens, 0),
			Thinking:  max(eu.ThinkingTokens, 0),
			CacheRead: max(eu.CacheReadTokens, 0),
		}
	}
	secs := run.Envelope.DurationSeconds
	if math.IsNaN(secs) || secs <= 0 {
		secs = max(elapsed.Seconds(), 0)
	}
	rounds := run.Envelope.NumTurns
	if rounds <= 0 {
		rounds = 1
	}
	return &MCPTelemetry{
		Model:        task.Model{ID: model},
		Rounds:       rounds,
		Usage:        u,
		AgentSeconds: secs,
		FinishedAt:   now.UTC(),
		Why:          why,
	}
}

func mcpRunProblem(run agy.Run) string {
	switch {
	case run.Stalled > 0:
		return fmt.Sprintf("agy stalled for %s without output%s", run.Stalled, mcpDeniedSuffix(run.Denied))
	case run.TimedOut > 0:
		return fmt.Sprintf("agy exceeded %s max duration%s", run.TimedOut, mcpDeniedSuffix(run.Denied))
	case run.ExitCode != 0:
		return fmt.Sprintf("agy exited %d%s%s", run.ExitCode, mcpErrorDetailSuffix(run), mcpDeniedSuffix(run.Denied))
	case run.Envelope.Status != "SUCCESS":
		return fmt.Sprintf("agy status %q%s%s", run.Envelope.Status, mcpErrorDetailSuffix(run), mcpDeniedSuffix(run.Denied))
	case !run.Envelope.HasStructuredOutput():
		return fmt.Sprintf("agy returned no structured output%s", mcpDeniedSuffix(run.Denied))
	}
	return ""
}

func mcpErrorDetailSuffix(run agy.Run) string {
	if detail := run.Envelope.ErrorDetail(); detail != "" {
		return ": " + detail
	}
	return ""
}

func mcpDeniedSuffix(denied []string) string {
	if len(denied) == 0 {
		return ""
	}
	return "; agy denied " + strings.Join(denied, ", ")
}

func parseMCPOutput(raw json.RawMessage) (mcpStructuredOutput, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return mcpStructuredOutput{}, errors.New("empty structured output")
	}
	var out mcpStructuredOutput
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&out); err != nil {
		return mcpStructuredOutput{}, err
	}
	if dec.More() {
		return mcpStructuredOutput{}, errors.New("unexpected trailing JSON data")
	}
	return out, nil
}
