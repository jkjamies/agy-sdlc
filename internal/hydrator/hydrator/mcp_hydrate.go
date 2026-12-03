package hydrator

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/jkjamies/agy-sdlc/internal/platform/agentrt"
	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"

	_ "embed"
)

//go:embed prompts/mcp_hydrate.md
var mcpHydratePromptTemplate string

const (
	defaultMCPHydrateTimeout     = 2 * time.Minute
	defaultMCPHydrateMaxDuration = 5 * time.Minute
	maxMCPTicketBodyRunes        = 4000
	maxMCPNativeContextRunes     = 6000
	maxMCPNativeItemBodyRunes    = 800
	maxMCPNativeAttachmentRunes  = 600
	maxMCPAttachmentReadBytes    = 4096
	maxMCPNativeItems            = 20
	maxMCPNativeAttachments      = 12
	maxMCPToolDescRunes          = 160
	maxMCPItemTitleRunes         = 240
	maxMCPRefRunes               = 240
	maxMCPWarningRunes           = 240
	maxMCPRepos                  = 24
	maxMCPBodyBytes              = 1 << 20
	maxMCPItemsPerPass           = 32
	maxMCPWarningsPerPass        = 16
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

// MCPTelemetry carries token and duration telemetry from one headless MCP hydration pass.
type MCPTelemetry struct {
	Model        task.Model
	Rounds       int
	Usage        task.Usage
	AgentSeconds float64
	FinishedAt   time.Time
	Why          string
	Outcome      string
}

// MCPToolInfo describes one allowlisted MCP tool, its hydration scope, and optional cached description.
type MCPToolInfo struct {
	Spec        string
	Mode        string
	Description string
}

// MCPPassInput describes the ticket, bounded native context, repository scope, links, and enabled tools for one MCP pass.
type MCPPassInput struct {
	RecordID       string
	Ticket         Ticket
	TargetRepos    []string
	CandidateRepos []string
	NativeContext  string
	Links          []ctxbundle.Link
	EnabledTools   []string
	Tools          []MCPToolInfo
	Model          string
	ModelWhy       string
}

// MCPItemResult holds one hydrated external item returned by the headless MCP pass.
type MCPItemResult struct {
	URL   string `json:"url,omitempty"`
	Ref   string `json:"ref,omitempty"`
	Tool  string `json:"tool"`
	Kind  string `json:"kind"`
	Title string `json:"title"`
	Body  string `json:"body"`
}

// MCPLinkWarning associates a non-fatal hydration warning with a target URL.
type MCPLinkWarning struct {
	URL     string `json:"url"`
	Warning string `json:"warning"`
}

// MCPPassResult carries structured items, soft warnings, and telemetry from an MCP pass.
type MCPPassResult struct {
	Items        []MCPItemResult
	LinkWarnings []MCPLinkWarning
	Warnings     []string
	Telemetry    *MCPTelemetry
}

// MCPRunner executes one bounded read-only Layer 2b MCP hydration turn against
// the explicit allowlist in req and returns the raw agent turn outcome.
type MCPRunner interface {
	RunMCPTurn(ctx context.Context, req agentrt.MCPTurnRequest) (agentrt.Run, error)
}

const (
	defaultMCPToolRules = "- Do NOT call `search_web` or any web-search, web-browsing, file (`read_file`, `write_file`), shell (`command`), or URL (`read_url`, `execute_url`, `download_url`) tools."
	defaultMCPSubmit    = "- Return a single JSON object matching the provided JSON schema."
)

type mcpStructuredOutput struct {
	Items        []MCPItemResult  `json:"items"`
	LinkWarnings []MCPLinkWarning `json:"link_warnings"`
	Warnings     []string         `json:"warnings"`
}

func (h Hydrator) mcpFence(label, body string) string {
	mark := label + "-" + strings.ToLower(rand.Text())
	if h.Fence != nil {
		mark = h.Fence(label)
	}
	clean := strings.ReplaceAll(body, mark, "")
	return "<<<" + mark + "\n" + clean + "\n" + mark + ">>>"
}

func (h Hydrator) mcpGuidance() agentrt.MCPPromptGuidance {
	g := agentrt.MCPPromptGuidance{
		ToolRules: defaultMCPToolRules,
		Submit:    defaultMCPSubmit,
	}
	if gp, ok := h.MCP.(agentrt.MCPGuidanceProvider); ok {
		custom := gp.MCPGuidance()
		if strings.TrimSpace(custom.ToolRules) != "" {
			g.ToolRules = strings.TrimSpace(custom.ToolRules)
		}
		if strings.TrimSpace(custom.Submit) != "" {
			g.Submit = strings.TrimSpace(custom.Submit)
		}
	}
	return g
}

func (h Hydrator) runMCPPass(ctx context.Context, in MCPPassInput) (MCPPassResult, error) {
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
	model, why, err := h.resolveMCPModel(in)
	if err != nil {
		return MCPPassResult{}, err
	}
	timeout := h.MCPTimeout
	if timeout <= 0 {
		timeout = defaultMCPHydrateTimeout
	}
	maxDur := h.MCPMaxDuration
	if maxDur <= 0 {
		maxDur = defaultMCPHydrateMaxDuration
	}
	if timeout > maxDur {
		timeout = maxDur
	}
	promptInput := in
	promptInput.Tools = activeTools
	promptInput.EnabledTools = allowedSpecs
	prompt := buildMCPHydratePrompt(promptInput, h.mcpGuidance(), h.mcpFence)
	started := h.now()
	prog, stepFile := startMCPPlanProgress(h.MCPPlansDir, in.RecordID, model, started, h.now)
	defer prog.close()
	var stepsWriter *os.File
	if stepFile != nil {
		defer func() { _ = stepFile.Close() }()
		stepsWriter = stepFile
	}
	var onProgress func(agentrt.TurnProgress)
	if prog != nil {
		onProgress = prog.step
	}
	req := agentrt.MCPTurnRequest{
		AllowedTools: allowedSpecs,
		SchemaJSON:   mcpHydrateSchema,
		Prompt:       prompt,
		Model:        model,
		Timeout:      timeout,
		MaxDuration:  maxDur,
		OnProgress:   onProgress,
	}
	if stepsWriter != nil {
		req.Steps = stepsWriter
	}
	run, err := h.MCP.RunMCPTurn(ctx, req)
	elapsed := h.now().Sub(started)
	tel := buildMCPTelemetry(run, model, why, elapsed, h.now())
	if err != nil {
		if tel != nil {
			tel.Outcome = "failed"
		}
		return MCPPassResult{Telemetry: tel}, fmt.Errorf("mcp hydration runner: %w", err)
	}
	if problem := mcpRunProblem(run); problem != "" {
		if tel != nil {
			tel.Outcome = "failed"
		}
		return MCPPassResult{Telemetry: tel}, errors.New(sanitizeMCPText(problem, maxMCPWarningRunes))
	}
	out, err := parseMCPOutput(run.Envelope.StructuredOutput)
	if err != nil {
		if tel != nil {
			tel.Outcome = "failed"
		}
		return MCPPassResult{Telemetry: tel}, fmt.Errorf("parse mcp hydration output: %w", err)
	}
	warnings := out.Warnings
	if len(run.Denied) > 0 {
		label := cmp.Or(strings.TrimSpace(run.Runtime), "agy")
		deniedMsg := label + " denied off-scope tool: " + strings.Join(run.Denied, ", ")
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

func (p *mcpPlanProgress) step(tp agentrt.TurnProgress) {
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

func (h Hydrator) resolveMCPModel(in MCPPassInput) (string, string, error) {
	model, why := strings.TrimSpace(in.Model), strings.TrimSpace(in.ModelWhy)
	if model == "" && h.MCPModel != nil {
		m, mWhy, err := h.MCPModel()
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
			raw = append(raw, MCPToolInfo{Spec: spec, Mode: ctxbundle.MCPModeLinks})
		}
	}
	hasLinks := len(in.Links) > 0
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
		mode := strings.TrimSpace(item.Mode)
		if mode == "" {
			mode = ctxbundle.MCPModeLinks
		}
		if !ctxbundle.ValidMCPMode(mode) {
			return nil, nil, fmt.Errorf("invalid hydrator MCP mode %q for %s", mode, spec)
		}
		if !hasLinks && mode != ctxbundle.MCPModeTicket {
			continue
		}
		active = append(active, MCPToolInfo{
			Spec:        spec,
			Mode:        mode,
			Description: sanitizeMCPText(item.Description, maxMCPToolDescRunes),
		})
		specs = append(specs, spec)
	}
	return active, specs, nil
}

func buildMCPHydratePrompt(in MCPPassInput, guidance agentrt.MCPPromptGuidance, fenceFn func(label, body string) string) string {
	tools := in.Tools
	if len(tools) == 0 {
		tools = make([]MCPToolInfo, 0, len(in.EnabledTools))
		for _, tl := range in.EnabledTools {
			tools = append(tools, MCPToolInfo{Spec: tl, Mode: ctxbundle.MCPModeLinks})
		}
	}
	var toolsSB strings.Builder
	var toolDescsSB strings.Builder
	for _, tl := range tools {
		srv, name, ok := ctxbundle.ParseMCPTool(strings.TrimSpace(tl.Spec))
		if !ok {
			continue
		}
		mode := tl.Mode
		if !ctxbundle.ValidMCPMode(mode) {
			mode = ctxbundle.MCPModeLinks
		}
		fmt.Fprintf(&toolsSB, "- %s/%s [mode: %s]\n", srv, name, mode)
		if desc := sanitizeMCPText(tl.Description, maxMCPToolDescRunes); desc != "" {
			fmt.Fprintf(&toolDescsSB, "- %s/%s: %s\n", srv, name, desc)
		}
	}
	toolDescsText := strings.TrimRight(toolDescsSB.String(), "\n")
	if toolDescsText == "" {
		toolDescsText = "(none)"
	}
	var reposSB strings.Builder
	if targets := sanitizeRepoNames(in.TargetRepos); len(targets) > 0 {
		fmt.Fprintf(&reposSB, "Target repositories: %s\n", strings.Join(targets, ", "))
	}
	if candidates := sanitizeRepoNames(in.CandidateRepos); len(candidates) > 0 {
		fmt.Fprintf(&reposSB, "Candidate repositories (routing): %s\n", strings.Join(candidates, ", "))
	}
	reposText := strings.TrimRight(reposSB.String(), "\n")
	if reposText == "" {
		reposText = "(none)"
	}
	var ticketSB strings.Builder
	if in.Ticket.Key != "" {
		fmt.Fprintf(&ticketSB, "Key: %s\n", sanitizeMCPText(in.Ticket.Key, 128))
	}
	if in.Ticket.Source != "" {
		fmt.Fprintf(&ticketSB, "Source: %s\n", sanitizeMCPText(in.Ticket.Source, 64))
	}
	if in.Ticket.Title != "" {
		fmt.Fprintf(&ticketSB, "Title: %s\n", sanitizeMCPText(in.Ticket.Title, maxMCPItemTitleRunes))
	}
	if in.Ticket.URL != "" {
		fmt.Fprintf(&ticketSB, "URL: %s\n", redactText(strings.TrimSpace(in.Ticket.URL)))
	}
	if body := redactClippedText(in.Ticket.Body, maxMCPTicketBodyRunes); body != "" {
		fmt.Fprintf(&ticketSB, "Body:\n%s\n", body)
	}
	nativeText := redactClippedText(in.NativeContext, maxMCPNativeContextRunes)
	if nativeText == "" {
		nativeText = "(none)"
	}
	var linksSB strings.Builder
	for _, ln := range in.Links {
		cleanURL := redactText(strings.TrimSpace(ln.URL))
		cleanTitle := sanitizeMCPText(ln.Title, maxMCPItemTitleRunes)
		cleanSource := sanitizeMCPText(ln.Source, 64)
		fmt.Fprintf(&linksSB, "- %s", cleanURL)
		if cleanTitle != "" || cleanSource != "" {
			fmt.Fprintf(&linksSB, " (title: %s; source: %s)", cmp.Or(cleanTitle, "-"), cmp.Or(cleanSource, "-"))
		}
		linksSB.WriteByte('\n')
	}
	linksText := strings.TrimRight(linksSB.String(), "\n")
	if linksText == "" {
		linksText = "(none)"
	}
	toolDescsFence := fenceFn("TOOL-DESCRIPTIONS", toolDescsText)
	ticketFence := fenceFn("TICKET", strings.TrimRight(ticketSB.String(), "\n"))
	nativeFence := fenceFn("NATIVE-CONTEXT", nativeText)
	linksFence := fenceFn("UNRESOLVED-LINKS", linksText)
	toolRules := cmp.Or(strings.TrimSpace(guidance.ToolRules), defaultMCPToolRules)
	submitRule := cmp.Or(strings.TrimSpace(guidance.Submit), defaultMCPSubmit)
	return fmt.Sprintf(strings.TrimSpace(mcpHydratePromptTemplate)+"\n", strings.TrimRight(toolsSB.String(), "\n"), reposText, toolRules, submitRule, toolDescsFence, ticketFence, nativeFence, linksFence)
}

func sanitizeRepoNames(repos []string) []string {
	if len(repos) == 0 {
		return nil
	}
	out := make([]string, 0, min(len(repos), maxMCPRepos))
	for _, raw := range repos {
		if len(out) >= maxMCPRepos {
			break
		}
		clean := sanitizeMCPText(raw, 128)
		if clean == "" || slices.Contains(out, clean) {
			continue
		}
		out = append(out, clean)
	}
	return out
}

func redactClippedText(raw string, maxRunes int) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if rules := credentialURLRules(trimmed); len(rules) > 0 {
		return withheldRules(rules)
	}
	normalized := strings.ReplaceAll(trimmed, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")
	cleaned := strings.Map(func(r rune) rune {
		if r != '\n' && r != '\t' && unicode.IsControl(r) {
			return -1
		}
		return r
	}, normalized)
	cleaned = strings.TrimSpace(cleaned)
	if cleaned == "" {
		return ""
	}
	if rules := credentialURLRules(cleaned); len(rules) > 0 {
		return withheldRules(rules)
	}
	clipped := clipRunes(cleaned, maxRunes)
	if rules := credentialURLRules(clipped); len(rules) > 0 {
		return withheldRules(rules)
	}
	return clipped
}

func buildMCPTelemetry(run agentrt.Run, model, why string, elapsed time.Duration, now time.Time) *MCPTelemetry {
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

func mcpRunProblem(run agentrt.Run) string {
	label := cmp.Or(strings.TrimSpace(run.Runtime), "agy")
	switch {
	case run.Stalled > 0:
		return fmt.Sprintf("%s stalled for %s without output%s", label, run.Stalled, mcpDeniedSuffix(label, run.Denied))
	case run.TimedOut > 0:
		return fmt.Sprintf("%s exceeded %s max duration%s", label, run.TimedOut, mcpDeniedSuffix(label, run.Denied))
	case run.Incomplete:
		if reason := strings.TrimSpace(run.IncompleteReason); reason != "" {
			return fmt.Sprintf("%s turn incomplete: %s%s", label, reason, mcpDeniedSuffix(label, run.Denied))
		}
		return fmt.Sprintf("%s turn incomplete%s%s", label, mcpErrorDetailSuffix(run), mcpDeniedSuffix(label, run.Denied))
	case run.ExitCode != 0:
		return fmt.Sprintf("%s exited %d%s%s", label, run.ExitCode, mcpErrorDetailSuffix(run), mcpDeniedSuffix(label, run.Denied))
	case run.Envelope.Status != "SUCCESS":
		return fmt.Sprintf("%s status %q%s%s", label, run.Envelope.Status, mcpErrorDetailSuffix(run), mcpDeniedSuffix(label, run.Denied))
	case len(run.Envelope.StructuredOutput) == 0 || string(bytes.TrimSpace(run.Envelope.StructuredOutput)) == "null":
		return fmt.Sprintf("%s returned no structured output%s", label, mcpDeniedSuffix(label, run.Denied))
	}
	return ""
}

func mcpErrorDetailSuffix(run agentrt.Run) string {
	if detail := run.Envelope.ErrorDetail(); detail != "" {
		return ": " + detail
	}
	return ""
}

func mcpDeniedSuffix(label string, denied []string) string {
	if len(denied) == 0 {
		return ""
	}
	return fmt.Sprintf("; %s denied %s", label, strings.Join(denied, ", "))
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
	if out.Items == nil || out.LinkWarnings == nil || out.Warnings == nil {
		return mcpStructuredOutput{}, errors.New("structured output requires non-null items, link_warnings, and warnings arrays")
	}
	return out, nil
}

// HydrateMCP runs the opt-in Layer 2b headless MCP hydration pass for active
// links-mode and ticket-mode tools, fast-skipping when no tools apply.
func (h Hydrator) HydrateMCP(ctx context.Context, ticket Ticket, b ctxbundle.Bundle) (ctxbundle.Bundle, *MCPTelemetry, error) {
	recordID := cmp.Or(b.RecordID, ticket.RecordID)
	if !ctxbundle.ValidRecordID(recordID) {
		return ctxbundle.Bundle{}, nil, fmt.Errorf("invalid record id %q", recordID)
	}
	cfg, err := h.loadConfig()
	if err != nil {
		return ctxbundle.Bundle{}, nil, err
	}
	limits := cfg.EffectiveLimits()
	enabledTools := cfg.MCP.EnabledTools()
	if h.MCP == nil || len(enabledTools) == 0 {
		return b.InlineBounded(limits.MaxInlineBytes), nil, nil
	}
	full := b.Clone()
	if existing, ok, lerr := h.Store.Load(recordID); lerr == nil && ok {
		full = existing
	}
	full.RecordID = recordID
	if full.Version == 0 {
		full.Version = 1
	}
	targets, targetByURL := unhydratedTargets(full.UnresolvedLinks)
	activeTools, activeSpecs, toolModes := h.selectActiveMCPTools(cfg.MCP, len(targets) > 0)
	if len(activeSpecs) == 0 {
		return full.InlineBounded(limits.MaxInlineBytes), nil, nil
	}
	for _, idx := range targetByURL {
		full.UnresolvedLinks[idx].Warning = ""
	}
	targetRepos, candidateRepos := splitTicketRepos(ticket)
	nativeSummary := h.buildNativeContextSummary(recordID, full)

	passRes, runErr := h.runMCPPass(ctx, MCPPassInput{
		RecordID:       recordID,
		Ticket:         ticket,
		TargetRepos:    targetRepos,
		CandidateRepos: candidateRepos,
		NativeContext:  nativeSummary,
		Links:          targets,
		EnabledTools:   activeSpecs,
		Tools:          activeTools,
	})
	if runErr != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			return full.InlineBounded(limits.MaxInlineBytes), passRes.Telemetry, ctx.Err()
		}
		if passRes.Telemetry != nil && passRes.Telemetry.Outcome == "" {
			passRes.Telemetry.Outcome = "failed"
		}
		appendSanitizedWarnings(&full.Warnings, append([]string{"mcp hydration: " + runErr.Error()}, passRes.Warnings...))
		applyMCPLinkWarnings(full.UnresolvedLinks, targetByURL, passRes.LinkWarnings)
		full.Updated = h.now().UTC()
		if serr := h.Store.Save(recordID, full); serr != nil {
			return full.InlineBounded(limits.MaxInlineBytes), passRes.Telemetry, serr
		}
		return full.InlineBounded(limits.MaxInlineBytes), passRes.Telemetry, nil
	}

	appendSanitizedWarnings(&full.Warnings, passRes.Warnings)
	applyMCPLinkWarnings(full.UnresolvedLinks, targetByURL, passRes.LinkWarnings)
	hydratedCount := h.applyMCPItems(&full, passRes.Items, targetByURL, toolModes)

	attDir, err := h.Store.AttachmentsDir(recordID)
	if err != nil {
		appendSanitizedWarnings(&full.Warnings, []string{"mcp overflow staging: " + err.Error()})
	} else if serr := h.spillOverflow(recordID, attDir, limits, &full); serr != nil {
		appendSanitizedWarnings(&full.Warnings, []string{"mcp overflow staging: " + serr.Error()})
	}
	full.Attachments = dedupeAttachments(full.Attachments)
	full.Updated = h.now().UTC()
	if err := h.Store.Save(recordID, full); err != nil {
		return ctxbundle.Bundle{}, passRes.Telemetry, err
	}
	if passRes.Telemetry != nil && passRes.Telemetry.Outcome == "" {
		if hydratedCount > 0 {
			passRes.Telemetry.Outcome = "hydrated"
		} else {
			passRes.Telemetry.Outcome = "unchanged"
		}
	}
	return full.InlineBounded(limits.MaxInlineBytes), passRes.Telemetry, nil
}

func (h Hydrator) selectActiveMCPTools(mcpCfg ctxbundle.MCPConfig, hasLinks bool) ([]MCPToolInfo, []string, map[string]string) {
	descs := h.loadMCPToolDescriptions()
	enabled := mcpCfg.EnabledTools()
	activeTools := make([]MCPToolInfo, 0, len(enabled))
	activeSpecs := make([]string, 0, len(enabled))
	toolModes := make(map[string]string, len(enabled))
	for _, spec := range enabled {
		srv, _, ok := ctxbundle.ParseMCPTool(spec)
		if !ok {
			continue
		}
		mode := mcpCfg.ServerMode(srv)
		if !hasLinks && mode != ctxbundle.MCPModeTicket {
			continue
		}
		activeTools = append(activeTools, MCPToolInfo{
			Spec:        spec,
			Mode:        mode,
			Description: descs[spec],
		})
		activeSpecs = append(activeSpecs, spec)
		toolModes[spec] = mode
	}
	return activeTools, activeSpecs, toolModes
}

func (h Hydrator) loadMCPToolDescriptions() map[string]string {
	if h.MCPCatalog == nil {
		return nil
	}
	cat, ok, err := h.MCPCatalog()
	if err != nil || !ok {
		return nil
	}
	out := make(map[string]string, cat.ToolCount())
	for _, srv := range cat.Servers {
		for _, tl := range srv.Tools {
			desc := sanitizeMCPText(tl.Description, maxMCPToolDescRunes)
			if desc == "" {
				continue
			}
			out[srv.Name+"/"+tl.Name] = desc
		}
	}
	return out
}

func splitTicketRepos(tk Ticket) (targetRepos, candidateRepos []string) {
	addUnique := func(dst *[]string, raw string) {
		name := strings.TrimSpace(raw)
		if name == "" || slices.Contains(*dst, name) {
			return
		}
		*dst = append(*dst, name)
	}
	addUnique(&targetRepos, tk.Repo)
	for _, r := range tk.Repos {
		addUnique(&targetRepos, r)
	}
	for _, c := range tk.CandidateRepos {
		name := strings.TrimSpace(c)
		if name == "" || slices.Contains(targetRepos, name) {
			continue
		}
		addUnique(&candidateRepos, name)
	}
	return targetRepos, candidateRepos
}

func (h Hydrator) buildNativeContextSummary(recordID string, b ctxbundle.Bundle) string {
	var sb strings.Builder
	itemCount := 0
	for _, it := range b.Items {
		if isMCPItem(it) {
			continue
		}
		if itemCount >= maxMCPNativeItems {
			break
		}
		if itemCount == 0 {
			sb.WriteString("Native items:\n")
		}
		itemCount++
		title := sanitizeMCPText(it.Title, maxMCPItemTitleRunes)
		if title == "" {
			title = sanitizeMCPText(it.Kind, 64)
		}
		fmt.Fprintf(&sb, "- [%s] %s", sanitizeMCPText(it.Kind, 64), title)
		if it.Author != "" {
			fmt.Fprintf(&sb, " (by %s)", sanitizeMCPText(it.Author, 64))
		}
		if it.URL != "" {
			fmt.Fprintf(&sb, " — %s", redactText(strings.TrimSpace(it.URL)))
		}
		sb.WriteByte('\n')
		if body := redactClippedText(it.Body, maxMCPNativeItemBodyRunes); body != "" {
			for _, line := range strings.Split(body, "\n") {
				fmt.Fprintf(&sb, "  %s\n", line)
			}
		}
	}
	attCount := 0
	for _, att := range b.Attachments {
		if strings.HasPrefix(att.SourceID, "overflow:") {
			continue
		}
		if attCount >= maxMCPNativeAttachments {
			break
		}
		if attCount == 0 {
			if sb.Len() > 0 {
				sb.WriteByte('\n')
			}
			sb.WriteString("Attachments:\n")
		}
		attCount++
		orig := sanitizeMCPText(cmp.Or(att.OrigName, att.Name), 128)
		if att.Kind == "skipped" {
			fmt.Fprintf(&sb, "- %s (%s, %d bytes) [skipped: %s]\n", orig, sanitizeMCPText(att.MIME, 64), att.Size, sanitizeMCPText(att.SkippedReason, maxMCPWarningRunes))
			continue
		}
		fmt.Fprintf(&sb, "- %s (%s, %s, %d bytes)\n", orig, sanitizeMCPText(att.Kind, 32), sanitizeMCPText(att.MIME, 64), att.Size)
		if att.Kind == "text" && att.Name != "" {
			rawPreview := h.Store.readTextAttachmentPreview(recordID, att.Name, maxMCPAttachmentReadBytes)
			if clue := redactClippedText(stripOuterAttachmentFence(rawPreview), maxMCPNativeAttachmentRunes); clue != "" {
				for _, line := range strings.Split(clue, "\n") {
					fmt.Fprintf(&sb, "  %s\n", line)
				}
			}
		}
	}
	return redactClippedText(sb.String(), maxMCPNativeContextRunes)
}

func stripOuterAttachmentFence(raw string) string {
	s := strings.TrimSpace(strings.ReplaceAll(raw, "\r\n", "\n"))
	if !strings.HasPrefix(s, "<<<ATTACHMENT-") {
		return s
	}
	firstNL := strings.IndexByte(s, '\n')
	if firstNL < 0 {
		return ""
	}
	mark := strings.TrimPrefix(s[:firstNL], "<<<")
	body := s[firstNL+1:]
	if end := strings.LastIndex(body, "\n"+mark+">>>"); end >= 0 {
		body = body[:end]
	}
	return strings.TrimSpace(body)
}

func stripOuterFence(raw, prefix string) (string, bool) {
	s := strings.TrimSpace(strings.ReplaceAll(raw, "\r\n", "\n"))
	if !strings.HasPrefix(s, "<<<"+prefix+"-") {
		return "", false
	}
	firstNL := strings.IndexByte(s, '\n')
	if firstNL < 0 {
		return "", false
	}
	mark := strings.TrimPrefix(s[:firstNL], "<<<")
	body := s[firstNL+1:]
	end := strings.LastIndex(body, "\n"+mark+">>>")
	if end < 0 {
		return "", false
	}
	return strings.TrimSpace(body[:end]), true
}

func unhydratedTargets(links []ctxbundle.Link) ([]ctxbundle.Link, map[string]int) {
	var targets []ctxbundle.Link
	byURL := make(map[string]int)
	for i, ln := range links {
		raw := strings.TrimSpace(ln.URL)
		if ln.Hydrated || raw == "" {
			continue
		}
		if _, seen := byURL[raw]; seen {
			continue
		}
		byURL[raw] = i
		targets = append(targets, ln)
	}
	return targets, byURL
}

func (h Hydrator) applyMCPItems(b *ctxbundle.Bundle, items []MCPItemResult, targetByURL map[string]int, toolModes map[string]string) int {
	if len(items) == 0 {
		return 0
	}
	existingIdx := make(map[string]int, len(b.Items))
	for i, it := range b.Items {
		if it.ID != "" {
			existingIdx[it.ID] = i
		}
	}
	seenInPass := make(map[string]bool, len(items))
	hydratedCount := 0
	var ignoredOffScope, ignoredTool int
	limit := min(len(items), maxMCPItemsPerPass)
	for _, it := range items[:limit] {
		srv, tl, ok := ctxbundle.ParseMCPTool(strings.TrimSpace(it.Tool))
		toolSpec := srv + "/" + tl
		mode, enabled := toolModes[toolSpec]
		if !ok || !enabled {
			ignoredTool++
			continue
		}
		targetURL := strings.TrimSpace(it.URL)
		idx := -1
		if targetURL != "" {
			var inScope bool
			idx, inScope = targetByURL[targetURL]
			if !inScope {
				ignoredOffScope++
				continue
			}
		} else if mode != ctxbundle.MCPModeTicket {
			ignoredOffScope++
			continue
		}
		body := redactMCPBody(it.Body)
		if body == "" {
			continue
		}
		kind := "mcp"
		if idx >= 0 && strings.EqualFold(strings.TrimSpace(it.Kind), "remotelink") {
			kind = "remotelink"
		}
		ref := sanitizeMCPText(it.Ref, maxMCPRefRunes)
		title := sanitizeMCPText(it.Title, maxMCPItemTitleRunes)
		if title == "" && idx >= 0 {
			title = sanitizeMCPText(b.UnresolvedLinks[idx].Title, maxMCPItemTitleRunes)
		}
		if title == "" {
			title = cmp.Or(sanitizeMCPText(targetURL, maxMCPItemTitleRunes), ref, toolSpec)
		}
		var itemID string
		switch {
		case targetURL != "":
			itemID = mcpItemID(targetURL, toolSpec)
		case ref != "":
			itemID = mcpRefItemID(ref, toolSpec)
		default:
			itemID = mcpTitleItemID(title, toolSpec)
		}
		nextItem := ctxbundle.Item{
			ID:      itemID,
			Kind:    kind,
			Source:  "mcp:" + toolSpec,
			Title:   title,
			URL:     targetURL,
			Ref:     ref,
			Created: h.now().UTC(),
			Body:    body,
		}
		if !seenInPass[itemID] {
			seenInPass[itemID] = true
			if pos, exists := existingIdx[itemID]; !exists {
				existingIdx[itemID] = len(b.Items)
				b.Items = append(b.Items, nextItem)
				if idx < 0 {
					hydratedCount++
				}
			} else if isMCPItem(b.Items[pos]) && !h.mcpItemUnchanged(b, b.Items[pos], nextItem) {
				oldStaged := b.Items[pos].StagedFile
				b.Items[pos] = nextItem
				removeOverflowAttachment(b, itemID, oldStaged)
				if idx < 0 {
					hydratedCount++
				}
			}
		}
		if idx >= 0 {
			b.UnresolvedLinks[idx].Hydrated = true
			b.UnresolvedLinks[idx].Warning = ""
			hydratedCount++
		}
	}
	if ignoredOffScope > 0 {
		appendSanitizedWarnings(&b.Warnings, []string{fmt.Sprintf("mcp hydration ignored %d off-scope item(s)", ignoredOffScope)})
	}
	if ignoredTool > 0 {
		appendSanitizedWarnings(&b.Warnings, []string{fmt.Sprintf("mcp hydration ignored %d item(s) without an enabled tool attribution", ignoredTool)})
	}
	return hydratedCount
}

func (h Hydrator) mcpItemUnchanged(b *ctxbundle.Bundle, existing, next ctxbundle.Item) bool {
	if existing.Kind != next.Kind || existing.Source != next.Source || existing.Title != next.Title || existing.URL != next.URL || existing.Ref != next.Ref {
		return false
	}
	if existing.StagedFile == "" {
		return existing.Body == next.Body
	}
	if !slices.ContainsFunc(b.Attachments, func(att ctxbundle.Attachment) bool { return att.Name == existing.StagedFile }) {
		return false
	}
	raw := h.Store.readTextAttachmentPreview(b.RecordID, existing.StagedFile, maxMCPBodyBytes+1024)
	body, ok := stripOuterFence(raw, "CONTEXT-ITEM")
	return ok && body == next.Body
}

func removeOverflowAttachment(b *ctxbundle.Bundle, itemID, oldStaged string) {
	overflowID := "overflow:" + itemID
	b.Attachments = slices.DeleteFunc(b.Attachments, func(att ctxbundle.Attachment) bool {
		if att.SourceID == overflowID {
			return true
		}
		return oldStaged != "" && att.Name == oldStaged && strings.HasPrefix(att.SourceID, "overflow:")
	})
}

func appendSanitizedWarnings(dst *[]string, raw []string) {
	if len(raw) == 0 {
		return
	}
	seen := make(map[string]bool, len(*dst))
	for _, w := range *dst {
		seen[w] = true
	}
	added := 0
	for _, w := range raw {
		if added >= maxMCPWarningsPerPass {
			break
		}
		clean := sanitizeMCPText(w, maxMCPWarningRunes)
		if clean == "" || seen[clean] {
			continue
		}
		seen[clean] = true
		*dst = append(*dst, clean)
		added++
	}
}

func applyMCPLinkWarnings(links []ctxbundle.Link, targetByURL map[string]int, warnings []MCPLinkWarning) {
	limit := min(len(warnings), maxMCPWarningsPerPass)
	for _, lw := range warnings[:limit] {
		idx, ok := targetByURL[strings.TrimSpace(lw.URL)]
		if !ok || links[idx].Hydrated {
			continue
		}
		clean := sanitizeMCPText(lw.Warning, maxMCPWarningRunes)
		if clean != "" {
			links[idx].Warning = clean
		}
	}
}

func sanitizeMCPText(raw string, maxRunes int) string {
	if rules := credentialURLRules(raw); len(rules) > 0 {
		return withheldRules(rules)
	}
	cleaned := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, raw)
	cleaned = strings.Join(strings.Fields(cleaned), " ")
	if cleaned == "" {
		return ""
	}
	if rules := credentialURLRules(cleaned); len(rules) > 0 {
		return withheldRules(rules)
	}
	clipped := clipRunes(cleaned, maxRunes)
	if rules := credentialURLRules(clipped); len(rules) > 0 {
		return withheldRules(rules)
	}
	return clipped
}

func redactMCPBody(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if rules := credentialURLRules(trimmed); len(rules) > 0 {
		return withheldRules(rules)
	}
	normalized := strings.ReplaceAll(trimmed, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")
	cleaned := strings.Map(func(r rune) rune {
		if r != '\n' && r != '\t' && unicode.IsControl(r) {
			return -1
		}
		return r
	}, normalized)
	cleaned = strings.TrimSpace(cleaned)
	if cleaned == "" {
		return ""
	}
	if rules := credentialURLRules(cleaned); len(rules) > 0 {
		return withheldRules(rules)
	}
	if len(cleaned) > maxMCPBodyBytes {
		cleaned = clipUTF8(cleaned, maxMCPBodyBytes) + "\n... [truncated]"
		if rules := credentialURLRules(cleaned); len(rules) > 0 {
			return withheldRules(rules)
		}
	}
	return cleaned
}

func mcpItemID(targetURL, toolSpec string) string {
	sum := sha256.Sum256([]byte(toolSpec + "\x00" + targetURL))
	return "mcp-" + hex.EncodeToString(sum[:6])
}

func mcpRefItemID(ref, toolSpec string) string {
	sum := sha256.Sum256([]byte(toolSpec + "\x00ref\x00" + ref))
	return "mcp-" + hex.EncodeToString(sum[:6])
}

func mcpTitleItemID(title, toolSpec string) string {
	sum := sha256.Sum256([]byte(toolSpec + "\x00title\x00" + title))
	return "mcp-" + hex.EncodeToString(sum[:6])
}

func isMCPItem(it ctxbundle.Item) bool {
	return it.Kind == "mcp" || strings.HasPrefix(it.Source, "mcp:")
}

func (h Hydrator) preserveMCPItems(recordID string, existing ctxbundle.Bundle, b *ctxbundle.Bundle) {
	if len(existing.Items) == 0 {
		return
	}
	hydratedByURL := make(map[string]int, len(b.UnresolvedLinks))
	for i, ln := range b.UnresolvedLinks {
		if ln.Hydrated && ln.URL != "" {
			hydratedByURL[ln.URL] = i
		}
	}
	seenID := make(map[string]bool, len(b.Items))
	for _, it := range b.Items {
		if it.ID != "" {
			seenID[it.ID] = true
		}
	}
	attByName := make(map[string]ctxbundle.Attachment, len(existing.Attachments))
	for _, att := range existing.Attachments {
		if att.Name != "" {
			attByName[att.Name] = att
		}
	}
	for _, it := range existing.Items {
		if !isMCPItem(it) || (it.ID != "" && seenID[it.ID]) {
			continue
		}
		if it.URL != "" {
			idx, ok := hydratedByURL[it.URL]
			if !ok {
				continue
			}
			if it.StagedFile != "" {
				att, hasAtt := attByName[it.StagedFile]
				if !hasAtt || !h.Store.AttachmentExists(recordID, it.StagedFile) {
					b.UnresolvedLinks[idx].Hydrated = false
					continue
				}
				b.Attachments = append(b.Attachments, att)
			}
			b.Items = append(b.Items, it)
			if it.ID != "" {
				seenID[it.ID] = true
			}
			continue
		}
		if it.StagedFile != "" {
			att, hasAtt := attByName[it.StagedFile]
			if !hasAtt || !h.Store.AttachmentExists(recordID, it.StagedFile) {
				continue
			}
			b.Attachments = append(b.Attachments, att)
		}
		b.Items = append(b.Items, it)
		if it.ID != "" {
			seenID[it.ID] = true
		}
	}
}
