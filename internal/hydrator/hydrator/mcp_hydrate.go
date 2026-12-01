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
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/jkjamies/agy-sdlc/internal/platform/agy"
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
	maxMCPItemTitleRunes         = 240
	maxMCPWarningRunes           = 240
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
        "required": ["url", "tool", "kind", "title", "body"],
        "properties": {
          "url": { "type": "string" },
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

// MCPPassInput describes the targeted unhydrated links and enabled tools for one MCP pass.
type MCPPassInput struct {
	RecordID     string
	Ticket       Ticket
	Links        []ctxbundle.Link
	EnabledTools []string
	Model        string
	ModelWhy     string
}

// MCPItemResult holds one hydrated external link returned by the headless MCP pass.
type MCPItemResult struct {
	URL   string `json:"url"`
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

// MCPRunner executes a read-only Layer 2b MCP hydration pass for unhydrated external links.
type MCPRunner interface {
	HydrateLinks(ctx context.Context, in MCPPassInput) (MCPPassResult, error)
}

// AgyMCPRunner runs headless agy with strict HydratorSettings to hydrate UnresolvedLinks.
type AgyMCPRunner struct {
	Bin         string
	PlansDir    string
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

// HydrateLinks runs one isolated headless agy turn restricted to in.EnabledTools.
func (r AgyMCPRunner) HydrateLinks(ctx context.Context, in MCPPassInput) (MCPPassResult, error) {
	if len(in.EnabledTools) == 0 {
		return MCPPassResult{}, errors.New("mcp hydration requires at least one enabled MCP tool")
	}
	if len(in.Links) == 0 {
		return MCPPassResult{}, nil
	}
	settings, err := agy.HydratorSettings(in.EnabledTools)
	if err != nil {
		return MCPPassResult{}, err
	}
	model, why, err := r.resolveModel(in)
	if err != nil {
		return MCPPassResult{}, err
	}
	tmpDir, err := os.MkdirTemp("", "agy-mcp-hydrate-*")
	if err != nil {
		return MCPPassResult{}, fmt.Errorf("create mcp hydration temp dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()
	if err := os.Chmod(tmpDir, layout.DirMode); err != nil {
		return MCPPassResult{}, err
	}
	workDir := filepath.Join(tmpDir, "work")
	if err := os.MkdirAll(workDir, layout.DirMode); err != nil {
		return MCPPassResult{}, err
	}
	schemaPath := filepath.Join(tmpDir, "schema.json")
	if err := os.WriteFile(schemaPath, []byte(mcpHydrateSchema), layout.FileMode); err != nil {
		return MCPPassResult{}, fmt.Errorf("write mcp hydration schema: %w", err)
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
	prompt := buildMCPHydratePrompt(in, r.fence)
	started := r.now()
	prog, stepFile := startMCPPlanProgress(r.PlansDir, in.RecordID, model, started, r.now)
	defer prog.close()
	if stepFile != nil {
		defer func() { _ = stepFile.Close() }()
		runner.Steps = stepFile
	}
	var onProgress func(agy.TurnProgress)
	if prog != nil {
		onProgress = prog.step
	}
	var run agy.Run
	if r.Run != nil {
		run, err = r.Run(ctx, runner, workDir, prompt)
	} else {
		run, err = runner.RunTurnOpts(ctx, workDir, prompt, "", agy.TurnOpts{
			Steps:      stepFile,
			OnProgress: onProgress,
		})
	}
	elapsed := r.now().Sub(started)
	tel := buildMCPTelemetry(run, model, why, elapsed, r.now())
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
		deniedMsg := "agy denied off-scope tool: " + strings.Join(run.Denied, ", ")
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

func buildMCPHydratePrompt(in MCPPassInput, fenceFn func(label, body string) string) string {
	var toolsSB strings.Builder
	for _, tl := range in.EnabledTools {
		srv, name, ok := ctxbundle.ParseMCPTool(tl)
		if !ok {
			continue
		}
		fmt.Fprintf(&toolsSB, "- %s/%s\n", srv, name)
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
	if body := redactClippedTicketBody(in.Ticket.Body); body != "" {
		fmt.Fprintf(&ticketSB, "Body:\n%s\n", body)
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
	ticketFence := fenceFn("TICKET", strings.TrimRight(ticketSB.String(), "\n"))
	linksFence := fenceFn("UNRESOLVED-LINKS", strings.TrimRight(linksSB.String(), "\n"))
	return fmt.Sprintf(strings.TrimSpace(mcpHydratePromptTemplate)+"\n", strings.TrimRight(toolsSB.String(), "\n"), ticketFence, linksFence)
}

func redactClippedTicketBody(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if rules := credentialURLRules(trimmed); len(rules) > 0 {
		return withheldRules(rules)
	}
	clipped := clipRunes(trimmed, maxMCPTicketBodyRunes)
	if rules := credentialURLRules(clipped); len(rules) > 0 {
		return withheldRules(rules)
	}
	return clipped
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
	case len(run.Envelope.StructuredOutput) == 0 || string(bytes.TrimSpace(run.Envelope.StructuredOutput)) == "null":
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

// HydrateMCP runs the opt-in Layer 2b headless MCP hydration pass for unhydrated
// Bundle.UnresolvedLinks, skipping immediately when no MCP tools are enabled or
// no unhydrated links exist.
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
	if len(targets) == 0 {
		return full.InlineBounded(limits.MaxInlineBytes), nil, nil
	}
	for _, idx := range targetByURL {
		full.UnresolvedLinks[idx].Warning = ""
	}
	enabledSet := make(map[string]bool, len(enabledTools))
	for _, tl := range enabledTools {
		enabledSet[tl] = true
	}

	passRes, runErr := h.MCP.HydrateLinks(ctx, MCPPassInput{
		RecordID:     recordID,
		Ticket:       ticket,
		Links:        targets,
		EnabledTools: enabledTools,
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
	hydratedCount := h.applyMCPItems(&full, passRes.Items, targetByURL, enabledSet)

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

func (h Hydrator) applyMCPItems(b *ctxbundle.Bundle, items []MCPItemResult, targetByURL map[string]int, enabledSet map[string]bool) int {
	if len(items) == 0 {
		return 0
	}
	seenID := make(map[string]bool, len(b.Items))
	for _, it := range b.Items {
		if it.ID != "" {
			seenID[it.ID] = true
		}
	}
	hydratedCount := 0
	var ignoredOffScope, ignoredTool int
	limit := min(len(items), maxMCPItemsPerPass)
	for _, it := range items[:limit] {
		targetURL := strings.TrimSpace(it.URL)
		idx, inScope := targetByURL[targetURL]
		if !inScope {
			ignoredOffScope++
			continue
		}
		srv, tl, ok := ctxbundle.ParseMCPTool(strings.TrimSpace(it.Tool))
		toolSpec := srv + "/" + tl
		if !ok || !enabledSet[toolSpec] {
			ignoredTool++
			continue
		}
		body := redactMCPBody(it.Body)
		if body == "" {
			continue
		}
		kind := "mcp"
		if strings.EqualFold(strings.TrimSpace(it.Kind), "remotelink") {
			kind = "remotelink"
		}
		title := sanitizeMCPText(it.Title, maxMCPItemTitleRunes)
		if title == "" {
			title = sanitizeMCPText(b.UnresolvedLinks[idx].Title, maxMCPItemTitleRunes)
		}
		if title == "" {
			title = sanitizeMCPText(targetURL, maxMCPItemTitleRunes)
		}
		itemID := mcpItemID(targetURL, toolSpec)
		if !seenID[itemID] {
			b.Items = append(b.Items, ctxbundle.Item{
				ID:      itemID,
				Kind:    kind,
				Source:  "mcp:" + toolSpec,
				Title:   title,
				URL:     targetURL,
				Created: h.now().UTC(),
				Body:    body,
			})
			seenID[itemID] = true
		}
		b.UnresolvedLinks[idx].Hydrated = true
		b.UnresolvedLinks[idx].Warning = ""
		hydratedCount++
	}
	if ignoredOffScope > 0 {
		appendSanitizedWarnings(&b.Warnings, []string{fmt.Sprintf("mcp hydration ignored %d off-scope item(s)", ignoredOffScope)})
	}
	if ignoredTool > 0 {
		appendSanitizedWarnings(&b.Warnings, []string{fmt.Sprintf("mcp hydration ignored %d item(s) without an enabled tool attribution", ignoredTool)})
	}
	return hydratedCount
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
		if !isMCPItem(it) || seenID[it.ID] || it.URL == "" {
			continue
		}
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
		seenID[it.ID] = true
	}
}
