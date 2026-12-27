package verifier

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/agy"
	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
	"github.com/jkjamies/agy-sdlc/internal/verifier/driver"

	_ "embed"
)

//go:embed prompts/repro_system.md
var reproSystemPromptTemplate string

const maxReproAttempts = 2

const reproJSONSchema = `{
  "type": "object",
  "required": ["status", "summary", "observed", "steps_tried"],
  "properties": {
    "status": {
      "type": "string",
      "enum": ["reproduced", "not_reproduced", "unverifiable"]
    },
    "summary": { "type": "string" },
    "observed": { "type": "string" },
    "steps_tried": {
      "type": "array",
      "items": { "type": "string" }
    },
    "setup_flow_yaml": { "type": "string" },
    "flow_yaml": { "type": "string" },
    "warnings": {
      "type": "array",
      "items": { "type": "string" }
    }
  }
}
`

// ReproRequest holds all inputs for one pre-planning bug reproduction pass
// against clean base_branch.
type ReproRequest struct {
	TaskID         string
	TicketKey      string
	TicketTitle    string
	TicketSummary  string
	Hypothesis     *uiverify.ReproHypothesis
	Context        *ctxbundle.Bundle
	ContextDir     string
	StateRoot      string
	WorkRoot       string
	BaseSHA        string
	CheckoutDir    string
	ReproDir       string
	Provider       string
	Platform       string
	Device         string
	Model          string
	Timeout        time.Duration
	AllowRunScript bool
	RecordVideo    bool
	AllowedTools   []string
	Limits         uiverify.Limits
	Target         driver.TargetConfig
	Steps          io.Writer

	// Session, when non-nil, reuses an already-open Session.
	Session Session
}

// ReproResponse is the validated outcome of a pre-planning bug reproduction run.
type ReproResponse struct {
	Result  uiverify.ReproResult
	Usage   agy.Usage
	Elapsed time.Duration
	Model   string
	Denied  []string
}

type rawReproVerdict struct {
	Status        string   `json:"status"`
	Summary       string   `json:"summary"`
	Observed      string   `json:"observed"`
	StepsTried    []string `json:"steps_tried"`
	SetupFlowYAML string   `json:"setup_flow_yaml"`
	FlowYAML      string   `json:"flow_yaml"`
	Warnings      []string `json:"warnings"`
}

// Reproduce explores clean base_branch via Maestro MCP to reproduce a reported
// bug, writes a validated repro.yaml asserting expected (fixed) behavior, and
// replays it deterministically in plain Go via Session.ReplayFlow requiring a
// non-zero exit (Red) with at most 1 retry.
func (v Verifier) Reproduce(ctx context.Context, req ReproRequest) (ReproResponse, error) {
	if strings.TrimSpace(req.ReproDir) == "" {
		return ReproResponse{}, errors.New("repro directory is required")
	}
	if err := os.MkdirAll(req.ReproDir, layout.DirMode); err != nil {
		return ReproResponse{}, fmt.Errorf("create repro dir: %w", err)
	}

	provider := cmp.Or(strings.TrimSpace(req.Provider), uiverify.ProviderMaestro)
	platform := strings.ToLower(strings.TrimSpace(req.Platform))

	started := v.now()
	sess := req.Session
	ownedSession := false
	if sess == nil {
		scfg := v.SessionConfig
		if strings.TrimSpace(scfg.Provider) == "" && scfg.ProviderImpl == nil {
			scfg.Provider = provider
		}
		if strings.TrimSpace(scfg.Platform) == "" && scfg.PlatformImpl == nil {
			scfg.Platform = platform
		}
		if scfg.Device == "" {
			scfg.Device = req.Device
		}
		if scfg.URL == "" {
			scfg.URL = req.Target.URL
		}
		if len(scfg.AllowedOrigins) == 0 && len(req.Target.AllowedOrigins) > 0 {
			scfg.AllowedOrigins = slices.Clone(req.Target.AllowedOrigins)
		}
		if strings.TrimSpace(scfg.Viewport) == "" {
			scfg.Viewport = req.Target.Viewport
		}
		scfg.Limits = req.Limits
		var err error
		sess, err = driver.OpenSession(ctx, scfg)
		if err != nil {
			return v.reproInfraFailure(req, provider, platform, started, "open device session: "+err.Error())
		}
		ownedSession = true
		defer func() { _ = sess.Close(context.Background()) }()
	}
	provider = cmp.Or(strings.TrimSpace(sess.Provider()), provider)
	allowedTools := req.AllowedTools
	if len(allowedTools) == 0 {
		allowedTools = (uiverify.GlobalConfig{}).EffectiveToolsFor(provider, "")
	}
	allowedTools = uiverify.FilterVideoTools(provider, allowedTools, req.RecordVideo)
	mcpVideoEnabled := req.RecordVideo && uiverify.HasPlaywrightVideoTools(allowedTools) && strings.TrimSpace(sess.PromptHints().VideoRecordingNote) != ""

	var warnings []string
	if err := sess.PrepareTarget(ctx, req.ReproDir, req.CheckoutDir, req.Target); err != nil {
		return v.reproInfraFailure(req, provider, sess.Platform(), started, err.Error())
	}
	if err := sess.CaptureScreenshot(ctx, req.ReproDir, "before.png"); err != nil && !errors.Is(err, driver.ErrUnsupported) {
		warnings = append(warnings, "before screenshot unavailable: "+scrubLine(err.Error()))
	}
	if err := sess.WarmupDriver(ctx); err != nil && !errors.Is(err, driver.ErrUnsupported) {
		warnings = append(warnings, "driver warmup: "+scrubLine(err.Error()))
	}
	rec := newLazyRecorder(sess, req.ReproDir, req.RecordVideo)
	defer func() {
		if rec.wasStarted() {
			_ = sess.StopRecording(context.Background())
		}
	}()

	var readOnlyDirs []string
	if strings.TrimSpace(req.ContextDir) != "" {
		readOnlyDirs = []string{req.ContextDir}
	}

	var totalUsage agy.Usage
	var allDenied []string
	var retryFeedback string
	var conversationID string
	var finalRes uiverify.ReproResult
	attempts := 0

	for attempt := 1; attempt <= maxReproAttempts; attempt++ {
		attempts = attempt
		var prompt string
		if attempt > 1 && conversationID != "" && strings.TrimSpace(retryFeedback) != "" {
			prompt = v.buildReproRepairPrompt(sess, retryFeedback)
		} else {
			prompt = v.buildReproPrompt(req, sess, attempt, retryFeedback, mcpVideoEnabled)
		}
		turnRes, turnErr := sess.RunMCPTurn(ctx, driver.TurnRequest{
			VerifyDir:        req.ReproDir,
			Prompt:           prompt,
			SchemaJSON:       reproJSONSchema,
			Model:            req.Model,
			AllowedTools:     allowedTools,
			ReadOnlyDirs:     readOnlyDirs,
			AllowReadWorkDir: true,
			AllowRunScript:   req.AllowRunScript,
			SyncVideo:        mcpVideoEnabled,
			StateRoot:        req.StateRoot,
			WorkRoot:         req.WorkRoot,
			Timeout:          0,
			MaxDuration:      req.Timeout,
			Steps:            req.Steps,
			OnProgress:       func(p agy.TurnProgress) { rec.onProgress(ctx, p) },
			ConversationID:   conversationID,
		})
		if cid := strings.TrimSpace(turnRes.Run.Envelope.ConversationID); cid != "" {
			conversationID = cid
		}
		warnings = append(warnings, turnRes.SyncWarnings...)
		if turnRes.Run.Envelope.Usage != nil {
			totalUsage.InputTokens += turnRes.Run.Envelope.Usage.InputTokens
			totalUsage.OutputTokens += turnRes.Run.Envelope.Usage.OutputTokens
			totalUsage.ThinkingTokens += turnRes.Run.Envelope.Usage.ThinkingTokens
			totalUsage.CacheReadTokens += turnRes.Run.Envelope.Usage.CacheReadTokens
			totalUsage.TotalTokens += turnRes.Run.Envelope.Usage.TotalTokens
		}
		allDenied = append(allDenied, turnRes.Run.Denied...)

		res, retryMsg := v.evaluateReproTurn(ctx, sess, req, provider, sess.Platform(), turnRes, turnErr)
		warnings = append(warnings, res.Warnings...)
		finalRes = res
		if retryMsg == "" || attempt >= maxReproAttempts {
			if retryMsg != "" {
				finalRes.Status = uiverify.ReproStatusNotReproduced
				finalRes.ReplayConfirmedRed = false
				finalRes.FlowPath = ""
				finalRes.FlowYAML = ""
				warnings = append(warnings, "reproducer did not confirm deterministic Red failure after retry: "+retryMsg)
				if finalRes.Summary == "" {
					finalRes.Summary = scrubLine("bug reproduction could not be confirmed deterministically on base_branch: " + retryMsg)
				}
			}
			break
		}
		retryFeedback = retryMsg
		warnings = append(warnings, fmt.Sprintf("attempt %d: %s; retrying once", attempt, retryMsg))
	}

	if warn := rec.startWarning(); warn != "" {
		warnings = append(warnings, warn)
	}
	if rec.wasStarted() {
		if err := sess.StopRecording(ctx); err != nil {
			warnings = append(warnings, "stop video recording: "+scrubLine(err.Error()))
		}
	}
	if err := sess.CaptureScreenshot(ctx, req.ReproDir, "after.png"); err != nil && !errors.Is(err, driver.ErrUnsupported) {
		warnings = append(warnings, "after screenshot unavailable: "+scrubLine(err.Error()))
	}
	if flusher, ok := sess.(interface{ FlushBackgroundLogs() }); ok {
		flusher.FlushBackgroundLogs()
	}

	manifest, collectWarns, collectErr := sess.CollectArtifacts(req.ReproDir, req.Limits, req.AllowRunScript)
	if collectErr != nil {
		warnings = append(warnings, "collect artifacts: "+scrubLine(collectErr.Error()))
	}
	warnings = append(warnings, collectWarns...)

	elapsed := v.now().Sub(started)
	if elapsed < 0 {
		elapsed = 0
	}
	if ownedSession {
		if err := sess.Close(ctx); err != nil {
			warnings = append(warnings, "session close: "+scrubLine(err.Error()))
		}
	}

	finalRes.Provider = provider
	finalRes.Platform = sess.Platform()
	finalRes.Phase = uiverify.PhaseRepro
	finalRes.BaseSHA = strings.TrimSpace(req.BaseSHA)
	finalRes.Artifacts = manifest
	finalRes.ModelID = strings.TrimSpace(req.Model)
	finalRes.ElapsedSeconds = elapsed.Seconds()
	finalRes.Attempts = attempts
	finalRes.Warnings = scrubLines(warnings)
	if finalRes.Summary == "" {
		finalRes.Summary = fmt.Sprintf("bug reproduction %s on base_branch", finalRes.Status)
	}
	finalRes.Summary = clipBytes(finalRes.Summary, uiverify.MaxReproSummaryBytes)

	if err := writeJSONAtomic(filepath.Join(req.ReproDir, "repro.json"), finalRes); err != nil {
		return ReproResponse{Result: finalRes, Usage: totalUsage, Elapsed: elapsed, Model: req.Model, Denied: allDenied}, fmt.Errorf("write repro.json: %w", err)
	}
	return ReproResponse{
		Result:  finalRes,
		Usage:   totalUsage,
		Elapsed: elapsed,
		Model:   req.Model,
		Denied:  allDenied,
	}, nil
}

func (v Verifier) evaluateReproTurn(ctx context.Context, sess Session, req ReproRequest, provider, platform string, turnRes driver.TurnResult, turnErr error) (uiverify.ReproResult, string) {
	base := uiverify.ReproResult{
		Provider: provider,
		Platform: platform,
		Phase:    uiverify.PhaseRepro,
		BaseSHA:  strings.TrimSpace(req.BaseSHA),
	}
	if turnErr != nil {
		base.Status = uiverify.ReproStatusUnverifiable
		base.Summary = scrubLine("reproducer turn failed: " + turnErr.Error())
		return base, ""
	}
	if !turnRes.Run.Envelope.HasStructuredOutput() {
		detail := turnRes.Run.Envelope.ErrorDetail()
		if detail == "" {
			detail = "reproducer produced no structured output"
		}
		base.Status = uiverify.ReproStatusUnverifiable
		base.Summary = scrubLine(detail)
		return base, ""
	}
	var raw rawReproVerdict
	if err := json.Unmarshal(turnRes.Run.Envelope.StructuredOutput, &raw); err != nil {
		base.Status = uiverify.ReproStatusUnverifiable
		base.Summary = scrubLine("invalid reproducer JSON output: " + err.Error())
		return base, ""
	}
	status := strings.ToLower(strings.TrimSpace(raw.Status))
	if !slices.Contains(uiverify.ValidReproStatuses, status) {
		base.Status = uiverify.ReproStatusUnverifiable
		base.Summary = scrubLine(fmt.Sprintf("reproducer reported unknown status %q", raw.Status))
		return base, ""
	}
	base.Status = status
	base.Summary = clipBytes(scrubLine(raw.Summary), uiverify.MaxReproSummaryBytes)
	base.Observed = clipBytes(scrubLine(raw.Observed), uiverify.MaxReproObservedBytes)
	base.StepsTried = cleanReproSteps(raw.StepsTried)
	base.Warnings = raw.Warnings

	if status != uiverify.ReproStatusReproduced {
		return base, ""
	}

	flowRel := strings.TrimSpace(sess.DefaultReproFlowFile())
	if flowRel == "" {
		return base, ""
	}
	flowYAML := strings.TrimSpace(raw.FlowYAML)
	if flowYAML == "" {
		return base, fmt.Sprintf("status was 'reproduced' but flow_yaml was empty; provide a minimal %s flow asserting the expected fixed behavior", flowRel)
	}
	if len(flowYAML) > uiverify.MaxReproFlowBytes {
		return base, fmt.Sprintf("flow_yaml exceeded %d bytes", uiverify.MaxReproFlowBytes)
	}
	if err := sess.ValidateFlow(flowYAML, req.AllowRunScript); err != nil {
		return base, "flow_yaml failed safety validation: " + scrubLine(err.Error())
	}
	flowYAML = normalizeReproFlowForSession(sess, flowYAML, req.AllowRunScript)
	if rules := secretscan.Found(flowYAML); len(rules) > 0 {
		return base, fmt.Sprintf("flow_yaml matched credential rule %s; remove any credentials or tokens from the flow", rules[0])
	}
	if _, known := uiverify.LookupProviderSpec(provider); known && !uiverify.FlowHasAssertion(provider, flowYAML) {
		return base, fmt.Sprintf("flow_yaml (%s) must include at least one explicit assertion verifying the expected fixed behavior so failure proves the bug rather than broken navigation", flowRel)
	}

	if setupFlow := strings.TrimSpace(raw.SetupFlowYAML); setupFlow != "" {
		if len(setupFlow) > uiverify.MaxReproFlowBytes {
			return base, fmt.Sprintf("setup_flow_yaml exceeded %d bytes", uiverify.MaxReproFlowBytes)
		}
		if err := sess.ValidateFlow(setupFlow, req.AllowRunScript); err != nil {
			return base, "setup_flow_yaml failed safety validation: " + scrubLine(err.Error())
		}
		setupFlow = normalizeReproFlowForSession(sess, setupFlow, req.AllowRunScript)
		if rules := secretscan.Found(setupFlow); len(rules) > 0 {
			return base, fmt.Sprintf("setup_flow_yaml matched credential rule %s; remove any credentials or tokens from the setup flow", rules[0])
		}
		setupRel := reproSetupRelPath(flowRel)
		setupAbs := filepath.Join(req.ReproDir, filepath.FromSlash(setupRel))
		if err := writeFileAtomic(setupAbs, []byte(setupFlow+"\n")); err != nil {
			base.Status = uiverify.ReproStatusUnverifiable
			base.Summary = clipBytes(scrubLine("write "+setupRel+": "+err.Error()), uiverify.MaxReproSummaryBytes)
			return base, ""
		}
		setupOut, setupErr := sess.ReplayFlow(ctx, req.ReproDir, setupRel, req.AllowRunScript)
		_ = os.Remove(setupAbs)
		if setupErr != nil && !errors.Is(setupErr, driver.ErrUnsupported) {
			base.ReplayOutput = clipBytes(scrubBlock(string(setupOut)), uiverify.MaxReproReplayOutBytes)
			if errors.Is(setupErr, driver.ErrReplayInfra) {
				base.Status = uiverify.ReproStatusUnverifiable
				base.Summary = scrubLine("repro setup replay infrastructure error: " + setupErr.Error())
				return base, ""
			}
			if ctx.Err() != nil {
				base.Status = uiverify.ReproStatusUnverifiable
				base.Summary = clipBytes(scrubLine("repro setup replay canceled: "+ctx.Err().Error()), uiverify.MaxReproSummaryBytes)
				return base, ""
			}
			if isReplayInfraErr(setupErr) {
				base.Status = uiverify.ReproStatusUnverifiable
				base.Summary = clipBytes(scrubLine("repro setup replay failed to execute: "+setupErr.Error()), uiverify.MaxReproSummaryBytes)
				return base, ""
			}
			return base, "setup_flow_yaml failed on unpatched base_branch before reaching the bug assertion (" + scrubLine(setupErr.Error()) + "); fix navigation/setup steps so setup_flow_yaml exits 0 on base_branch"
		}
	}

	flowAbs := filepath.Join(req.ReproDir, filepath.FromSlash(flowRel))
	if err := writeFileAtomic(flowAbs, []byte(flowYAML+"\n")); err != nil {
		base.Status = uiverify.ReproStatusUnverifiable
		base.Summary = clipBytes(scrubLine("write "+flowRel+": "+err.Error()), uiverify.MaxReproSummaryBytes)
		return base, ""
	}

	out, replayErr := sess.ReplayFlow(ctx, req.ReproDir, flowRel, req.AllowRunScript)
	base.ReplayOutput = clipBytes(scrubBlock(string(out)), uiverify.MaxReproReplayOutBytes)
	if errors.Is(replayErr, driver.ErrUnsupported) {
		base.FlowPath = flowRel
		base.FlowYAML = flowYAML
		base.Warnings = append(base.Warnings, "deterministic replay unsupported by provider "+provider+"; reproduction not replay-confirmed")
		return base, ""
	}
	if errors.Is(replayErr, driver.ErrReplaySetupFailed) {
		_ = os.Remove(flowAbs)
		return base, flowRel + " setup_steps failed on unpatched base_branch before reaching the bug assertion; fix setup_steps navigation/locators so setup_steps pass and only the bug assertion in steps fails (Red)"
	}
	if errors.Is(replayErr, driver.ErrReplayInfra) {
		_ = os.Remove(flowAbs)
		base.Status = uiverify.ReproStatusUnverifiable
		base.Summary = scrubLine("repro replay infrastructure error: " + replayErr.Error())
		return base, ""
	}
	if replayErr == nil {
		_ = os.Remove(flowAbs)
		return base, flowRel + " replay exited 0 (passed) on unpatched base_branch; a bug reproduction flow must assert the expected fixed behavior so it fails (exits non-zero / Red) on unpatched base_branch"
	}
	if ctx.Err() != nil {
		_ = os.Remove(flowAbs)
		base.Status = uiverify.ReproStatusUnverifiable
		base.Summary = clipBytes(scrubLine("repro replay canceled: "+ctx.Err().Error()), uiverify.MaxReproSummaryBytes)
		return base, ""
	}
	if isReplayInfraErr(replayErr) {
		_ = os.Remove(flowAbs)
		base.Status = uiverify.ReproStatusUnverifiable
		base.Summary = clipBytes(scrubLine("repro replay failed to execute: "+replayErr.Error()), uiverify.MaxReproSummaryBytes)
		return base, ""
	}

	base.FlowPath = flowRel
	base.FlowYAML = flowYAML
	base.ReplayConfirmedRed = true
	return base, ""
}

func normalizeReproFlowForSession(sess Session, raw string, allowRunScript bool) string {
	norm, ok := sess.(interface{ NormalizeReproFlow(string) string })
	if !ok {
		return raw
	}
	normalized := norm.NormalizeReproFlow(raw)
	if normalized != raw && len(normalized) <= uiverify.MaxReproFlowBytes && sess.ValidateFlow(normalized, allowRunScript) == nil {
		return normalized
	}
	return raw
}

func reproSetupRelPath(flowRel string) string {
	lower := strings.ToLower(flowRel)
	if strings.HasSuffix(lower, ".pw.json") {
		return "repro-setup.pw.json"
	}
	ext := filepath.Ext(flowRel)
	if ext == "" {
		return "repro-setup.yaml"
	}
	return "repro-setup" + ext
}

func isReplayInfraErr(err error) bool {
	if err == nil {
		return false
	}
	for _, target := range []error{context.Canceled, context.DeadlineExceeded, exec.ErrNotFound, os.ErrNotExist, os.ErrPermission} {
		if errors.Is(err, target) {
			return true
		}
	}
	var execErr *exec.Error
	if errors.As(err, &execErr) {
		return true
	}
	var pathErr *os.PathError
	if errors.As(err, &pathErr) {
		return true
	}
	var exitErr *exec.ExitError
	return errors.As(err, &exitErr) && exitErr.ExitCode() < 0
}

func (v Verifier) reproInfraFailure(req ReproRequest, provider, platform string, started time.Time, msg string) (ReproResponse, error) {
	elapsed := v.now().Sub(started)
	if elapsed < 0 {
		elapsed = 0
	}
	res := uiverify.ReproResult{
		Provider:       provider,
		Platform:       platform,
		Phase:          uiverify.PhaseRepro,
		Status:         uiverify.ReproStatusUnverifiable,
		BaseSHA:        strings.TrimSpace(req.BaseSHA),
		Summary:        clipBytes(scrubLine(msg), uiverify.MaxReproSummaryBytes),
		ModelID:        strings.TrimSpace(req.Model),
		ElapsedSeconds: elapsed.Seconds(),
	}
	resp := ReproResponse{Result: res, Elapsed: elapsed, Model: req.Model}
	if err := writeJSONAtomic(filepath.Join(req.ReproDir, "repro.json"), res); err != nil {
		return resp, fmt.Errorf("write repro.json: %w", err)
	}
	return resp, nil
}

func (v Verifier) buildReproPrompt(req ReproRequest, sess Session, attempt int, retryFeedback string, includeVideoNote bool) string {
	dev := sess.Device()
	hints := sess.PromptHints()
	safeAppID := scrubLine(req.Target.AppID)
	rawURL := req.Target.URL
	if dev.Platform == uiverify.PlatformWeb && strings.TrimSpace(dev.ID) != "" {
		rawURL = dev.ID
	}
	safeURL := scrubLine(rawURL)
	safeDevID := scrubLine(dev.ID)
	tokenReplacer := strings.NewReplacer(
		"{{REPRO_DIR}}", req.ReproDir,
		"{{PLATFORM}}", dev.Platform,
		"{{APP_ID}}", safeAppID,
		"{{TARGET_URL}}", safeURL,
		"{{DEVICE_ID}}", safeDevID,
		"{{BASE_SHA}}", strings.TrimSpace(req.BaseSHA),
		"{{ATTEMPT}}", strconv.Itoa(attempt),
	)
	evidence := cmp.Or(strings.TrimSpace(hints.ReproEvidence), "capture and visually inspect any relevant evidence files inside your working directory.")
	if includeVideoNote && strings.TrimSpace(hints.VideoRecordingNote) != "" {
		evidence += "\n   " + strings.TrimSpace(hints.VideoRecordingNote)
	}
	flowRules := cmp.Or(strings.TrimSpace(hints.ReproFlowRules), "Record exact minimal reproduction steps in `steps_tried` and clear observed behavior in `observed`.")
	targetNote := strings.TrimSpace(tokenReplacer.Replace(hints.ReproTargetNote))
	targetInfo := formatTargetInfo(dev.Platform, safeAppID, safeURL, safeDevID, 0)

	sys := strings.NewReplacer(
		"{{REPRO_DIR}}", req.ReproDir,
		"{{PLATFORM}}", dev.Platform,
		"{{APP_ID}}", safeAppID,
		"{{TARGET_URL}}", safeURL,
		"{{DEVICE_ID}}", safeDevID,
		"{{BASE_SHA}}", strings.TrimSpace(req.BaseSHA),
		"{{ATTEMPT}}", strconv.Itoa(attempt),
		"{{EVIDENCE_INSTRUCTIONS}}", tokenReplacer.Replace(evidence),
		"{{REPRO_FLOW_RULES}}", tokenReplacer.Replace(flowRules),
		"{{TARGET_INFO}}", targetInfo,
		"{{TARGET_NOTE}}", targetNote,
	).Replace(reproSystemPromptTemplate)

	var b strings.Builder
	b.WriteString(strings.TrimSpace(sys))
	b.WriteString("\n\n## Ticket context\n")
	ticketText := strings.TrimSpace(req.TicketKey + " " + req.TicketTitle)
	if s := strings.TrimSpace(req.TicketSummary); s != "" {
		ticketText += "\n\n" + s
	}
	b.WriteString(v.fence("TICKET", scrubBlock(ticketText)))

	if req.Hypothesis != nil {
		if ht := req.Hypothesis.FormatText(); ht != "" {
			b.WriteString("\n\n## Triage Reproduction Hypothesis\n")
			b.WriteString(v.fence("HYPOTHESIS", scrubBlock(ht)))
		}
	}
	if req.Context != nil && !req.Context.Empty() {
		if formatted := ctxbundle.FormatPrompt(*req.Context, req.ContextDir); formatted != "" {
			b.WriteString("\n\n## Hydrated Ticket Context\n")
			if strings.TrimSpace(req.ContextDir) != "" && req.Context.HasNonOverflowAttachments() {
				fmt.Fprintf(&b, "Read-only ticket screenshots and attachments are staged under %s; inspect relevant screenshots with read_file if helpful.\n", req.ContextDir)
			}
			b.WriteString(v.fence("CONTEXT", scrubBlock(formatted)))
		}
	}
	if strings.TrimSpace(retryFeedback) != "" {
		b.WriteString("\n\n## Previous Attempt Feedback\n")
		b.WriteString(v.fence("REPRO-RETRY-FEEDBACK", scrubBlock(retryFeedback)))
	}
	b.WriteString("\n")
	return b.String()
}

func (v Verifier) buildReproRepairPrompt(sess Session, retryFeedback string) string {
	hints := sess.PromptHints()
	flowRules := cmp.Or(strings.TrimSpace(hints.ReproFlowRules), "Record exact minimal reproduction steps in `steps_tried` and clear observed behavior in `observed`.")
	var b strings.Builder
	b.WriteString("Your previous reproduction attempt could not be accepted as a confirmed deterministic Red flow. ")
	b.WriteString("Using the context and observations from this conversation, repair ONLY the flow/verdict and return the full structured JSON output matching the schema.\n\n")
	b.WriteString("## Flow Rules Reminder\n")
	b.WriteString(flowRules)
	b.WriteString("\n\n## Previous Attempt Feedback\n")
	b.WriteString(v.fence("REPRO-RETRY-FEEDBACK", scrubBlock(retryFeedback)))
	b.WriteString("\n")
	return b.String()
}

func cleanReproSteps(steps []string) []string {
	var out []string
	for _, st := range steps {
		c := scrubLine(st)
		if c == "" {
			continue
		}
		out = append(out, clipBytes(c, uiverify.MaxStepBytes))
		if len(out) >= uiverify.MaxReproSteps {
			break
		}
	}
	return out
}

func clipBytes(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && (s[cut]&0xc0) == 0x80 {
		cut--
	}
	return s[:cut]
}

func writeFileAtomic(dst string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(dst), filepath.Base(dst)+".*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, werr := f.Write(data)
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Chmod(tmp, layout.FileMode)
	}
	if werr == nil {
		werr = os.Rename(tmp, dst)
	}
	if werr != nil {
		_ = os.Remove(tmp)
	}
	return werr
}

func writeJSONAtomic(dst string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	return writeFileAtomic(dst, b)
}
