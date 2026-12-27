package hydrator

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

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

// MCPScope identifies the workflow stage invoking MCP hydration so future
// Resolve and TBI scopes can attach without rewriting the hydrator contract.
type MCPScope string

// Supported MCPScope values for workflow stages.
const (
	MCPScopeDefault MCPScope = ""
	MCPScopeTriage  MCPScope = "triage"
	MCPScopePlan    MCPScope = "plan"
)

// MCPHydrateOptions supplies optional shared-checkout, repo-file, staged-context,
// and workflow scope inputs for Hydrator.HydrateMCPWithOptions.
type MCPHydrateOptions struct {
	Scope      MCPScope
	Checkout   string
	ContextDir string
	RepoFiles  []string
}

// MCPToolInfo describes one allowlisted MCP tool and its optional cached description.
type MCPToolInfo struct {
	Spec        string
	Description string
}

// MCPPassInput describes the ticket, bounded native context, discussion items,
// repository scope, optional shared read-only checkout, links, token cap, and
// enabled tools for one MCP pass.
type MCPPassInput struct {
	Scope          MCPScope
	RecordID       string
	Ticket         Ticket
	TargetRepos    []string
	CandidateRepos []string
	NativeContext  string
	DiscussionText string
	Links          []ctxbundle.Link
	EnabledTools   []string
	Tools          []MCPToolInfo
	Checkout       string
	ContextDir     string
	RepoFiles      []string
	repoFilesPath  string
	MaxTokens      int64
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

// MCPRunner executes a read-only Layer 2b MCP hydration pass for unhydrated external links.
type MCPRunner interface {
	HydrateLinks(ctx context.Context, in MCPPassInput) (MCPPassResult, error)
}

// HydrateMCP runs the opt-in Layer 2b headless MCP hydration pass for all
// globally enabled read-only MCP tools, fast-skipping when no tools are enabled
// or when the persisted hydration fingerprint is unchanged.
func (h Hydrator) HydrateMCP(ctx context.Context, ticket Ticket, b ctxbundle.Bundle) (ctxbundle.Bundle, *MCPTelemetry, error) {
	return h.HydrateMCPWithOptions(ctx, ticket, b, MCPHydrateOptions{})
}

// HydrateMCPWithOptions runs the opt-in Layer 2b headless MCP hydration pass
// with optional shared read-only checkout, tracked file index, staged context
// directory, and modular workflow scope.
func (h Hydrator) HydrateMCPWithOptions(ctx context.Context, ticket Ticket, b ctxbundle.Bundle, opts MCPHydrateOptions) (ctxbundle.Bundle, *MCPTelemetry, error) {
	recordID := cmp.Or(b.RecordID, ticket.RecordID)
	if !ctxbundle.ValidRecordID(recordID) {
		return ctxbundle.Bundle{}, nil, fmt.Errorf("invalid record id %q", recordID)
	}
	cfg, err := h.loadConfig()
	if err != nil {
		return ctxbundle.Bundle{}, nil, err
	}
	limits := cfg.EffectiveLimits()
	if h.MCP == nil || len(cfg.MCP.EnabledTools()) == 0 {
		return b.InlineBounded(limits.MaxInlineBytes), nil, nil
	}
	full := h.loadOrCloneBundle(recordID, b)
	targets, targetByURL := unhydratedTargets(full.UnresolvedLinks)
	activeTools, activeSpecs, enabledSet := h.selectActiveMCPTools(cfg.MCP)
	if len(activeSpecs) == 0 {
		return full.InlineBounded(limits.MaxInlineBytes), nil, nil
	}
	targetRepos, candidateRepos := splitTicketRepos(ticket)
	discussionText := h.buildDiscussionContextSummary(recordID, full)
	fp := mcpHydrationFingerprint(ticket, targetRepos, candidateRepos, discussionText, full, activeSpecs, limits.MaxTokens, func(it ctxbundle.Item) string {
		return h.nativeItemFingerprintBody(recordID, it)
	})
	if full.MCPFingerprint != "" && full.MCPFingerprint == fp {
		return full.InlineBounded(limits.MaxInlineBytes), nil, nil
	}
	for _, idx := range targetByURL {
		full.UnresolvedLinks[idx].Warning = ""
	}
	nativeSummary := h.buildNativeContextSummary(recordID, full)
	contextDir, cleanupStage, stagingFailed := h.stageMCPContextDir(recordID, opts.ContextDir, &full)
	if cleanupStage != nil {
		defer cleanupStage()
	}

	passRes, runErr := h.MCP.HydrateLinks(ctx, MCPPassInput{
		Scope:          opts.Scope,
		RecordID:       recordID,
		Ticket:         ticket,
		TargetRepos:    targetRepos,
		CandidateRepos: candidateRepos,
		NativeContext:  nativeSummary,
		DiscussionText: discussionText,
		Links:          targets,
		EnabledTools:   activeSpecs,
		Tools:          activeTools,
		Checkout:       opts.Checkout,
		ContextDir:     contextDir,
		RepoFiles:      opts.RepoFiles,
		MaxTokens:      limits.MaxTokens,
	})
	if runErr != nil {
		return h.handleMCPPassError(ctx, recordID, limits, full, targetByURL, passRes, runErr)
	}
	return h.finalizeMCPPass(recordID, fp, limits, full, targetByURL, enabledSet, stagingFailed, passRes)
}

func (h Hydrator) loadOrCloneBundle(recordID string, b ctxbundle.Bundle) ctxbundle.Bundle {
	full := b.Clone()
	if existing, ok, err := h.Store.Load(recordID); err == nil && ok {
		full = existing
	}
	full.RecordID = recordID
	if full.Version == 0 {
		full.Version = 1
	}
	return full
}

func (h Hydrator) stageMCPContextDir(recordID, callerDir string, full *ctxbundle.Bundle) (string, func(), bool) {
	contextDir := strings.TrimSpace(callerDir)
	if contextDir != "" || !full.HasNonOverflowAttachments() || strings.TrimSpace(h.Store.Root) == "" {
		return contextDir, nil, false
	}
	stagedDir, err := h.Store.Stage(recordID, *full)
	if err != nil {
		appendSanitizedWarnings(&full.Warnings, []string{"mcp attachment staging: " + err.Error()})
		return "", nil, true
	}
	if stagedDir == "" {
		return "", nil, false
	}
	return stagedDir, func() { _ = os.RemoveAll(stagedDir) }, false
}

func (h Hydrator) handleMCPPassError(ctx context.Context, recordID string, limits ctxbundle.Limits, full ctxbundle.Bundle, targetByURL map[string]int, passRes MCPPassResult, runErr error) (ctxbundle.Bundle, *MCPTelemetry, error) {
	if errors.Is(ctx.Err(), context.Canceled) {
		return full.InlineBounded(limits.MaxInlineBytes), passRes.Telemetry, ctx.Err()
	}
	if passRes.Telemetry != nil && passRes.Telemetry.Outcome == "" {
		passRes.Telemetry.Outcome = "failed"
	}
	appendSanitizedWarnings(&full.Warnings, append([]string{"mcp hydration: " + runErr.Error()}, passRes.Warnings...))
	applyMCPLinkWarnings(full.UnresolvedLinks, targetByURL, passRes.LinkWarnings)
	full.Updated = h.now().UTC()
	if err := h.Store.Save(recordID, full); err != nil {
		return full.InlineBounded(limits.MaxInlineBytes), passRes.Telemetry, err
	}
	return full.InlineBounded(limits.MaxInlineBytes), passRes.Telemetry, nil
}

func (h Hydrator) finalizeMCPPass(recordID, fp string, limits ctxbundle.Limits, full ctxbundle.Bundle, targetByURL map[string]int, enabledSet map[string]bool, stagingFailed bool, passRes MCPPassResult) (ctxbundle.Bundle, *MCPTelemetry, error) {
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
	if !stagingFailed {
		full.MCPFingerprint = fp
	}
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

func (h Hydrator) nativeItemFingerprintBody(recordID string, it ctxbundle.Item) string {
	if it.StagedFile != "" && it.Truncated && h.Store.Root != "" {
		raw := h.Store.readTextAttachmentPreview(recordID, it.StagedFile, maxMCPBodyBytes+1024)
		if body, ok := stripOuterFence(raw, "CONTEXT-ITEM"); ok {
			return body
		}
		if body, ok := stripOuterFence(raw, discussionFencePrefix); ok {
			return body
		}
	}
	return it.Body
}

func mcpHydrationFingerprint(ticket Ticket, targetRepos, candidateRepos []string, discussionText string, b ctxbundle.Bundle, enabledSpecs []string, maxTokens int64, itemBody func(ctxbundle.Item) string) string {
	h := sha256.New()
	writeField := func(label, val string) {
		_, _ = fmt.Fprintf(h, "%s:%d:%s\n", label, len(val), val)
	}
	writeSorted := func(label string, vals []string) {
		sorted := make([]string, 0, len(vals))
		for _, v := range vals {
			if clean := strings.TrimSpace(v); clean != "" && !slices.Contains(sorted, clean) {
				sorted = append(sorted, clean)
			}
		}
		slices.Sort(sorted)
		for _, v := range sorted {
			writeField(label, v)
		}
	}
	writeField("title", strings.TrimSpace(ticket.Title))
	writeField("body", strings.TrimSpace(ticket.Body))
	writeSorted("repo", targetRepos)
	writeSorted("candidate_repo", candidateRepos)
	writeField("disc", discussionText)
	writeField("max_tokens", strconv.FormatInt(maxTokens, 10))
	for _, it := range b.Items {
		if isMCPItem(it) || ctxbundle.IsDiscussionItem(it) || ctxbundle.IsTriageItem(it) {
			continue
		}
		body := it.Body
		if itemBody != nil {
			body = itemBody(it)
		}
		writeField("item_id", strings.TrimSpace(it.ID))
		writeField("item_kind", strings.TrimSpace(it.Kind))
		writeField("item_source", strings.TrimSpace(it.Source))
		writeField("item_title", strings.TrimSpace(it.Title))
		writeField("item_url", strings.TrimSpace(it.URL))
		writeField("item_ref", strings.TrimSpace(it.Ref))
		writeField("item_author", strings.TrimSpace(it.Author))
		writeField("item_body", strings.TrimSpace(body))
	}
	for _, att := range b.Attachments {
		if strings.HasPrefix(att.SourceID, "overflow:") {
			continue
		}
		writeField("att_name", strings.TrimSpace(att.Name))
		writeField("att_orig", strings.TrimSpace(att.OrigName))
		writeField("att_source_id", strings.TrimSpace(att.SourceID))
		writeField("att_source", strings.TrimSpace(att.Source))
		writeField("att_mime", strings.TrimSpace(att.MIME))
		writeField("att_kind", strings.TrimSpace(att.Kind))
		writeField("att_size", strconv.FormatInt(att.Size, 10))
		writeField("att_sha256", strings.TrimSpace(att.SHA256))
		writeField("att_summary", strings.TrimSpace(att.Summary))
		writeField("att_skipped", strings.TrimSpace(att.SkippedReason))
	}
	seenURL := make(map[string]bool, len(b.UnresolvedLinks))
	linkURLs := make([]string, 0, len(b.UnresolvedLinks))
	for _, ln := range b.UnresolvedLinks {
		u := strings.TrimSpace(ln.URL)
		if u == "" || seenURL[u] {
			continue
		}
		seenURL[u] = true
		linkURLs = append(linkURLs, u)
	}
	slices.Sort(linkURLs)
	for _, u := range linkURLs {
		writeField("link", u)
	}
	sortedTools := slices.Clone(enabledSpecs)
	slices.Sort(sortedTools)
	for _, tl := range sortedTools {
		writeField("tool", tl)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (h Hydrator) selectActiveMCPTools(mcpCfg ctxbundle.MCPConfig) ([]MCPToolInfo, []string, map[string]bool) {
	descs := h.loadMCPToolDescriptions()
	enabled := mcpCfg.EnabledTools()
	activeTools := make([]MCPToolInfo, 0, len(enabled))
	activeSpecs := make([]string, 0, len(enabled))
	enabledSet := make(map[string]bool, len(enabled))
	for _, spec := range enabled {
		if _, _, ok := ctxbundle.ParseMCPTool(spec); !ok {
			continue
		}
		activeTools = append(activeTools, MCPToolInfo{
			Spec:        spec,
			Description: descs[spec],
		})
		activeSpecs = append(activeSpecs, spec)
		enabledSet[spec] = true
	}
	return activeTools, activeSpecs, enabledSet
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
