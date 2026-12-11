package agy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
)

const withheldBreadcrumb = "[credential withheld]"

type flusher interface {
	Flush() error
}

func (s *streamState) writeStep(ev streamEvent) {
	elapsed := fmtElapsed(time.Since(s.started))
	if ev.Event == "init" {
		s.writeInitStep(elapsed, ev)
		return
	}
	kind := stepKind(ev)
	target := stepTarget(ev, s.workDir, s.evalDir)
	normState := normalizedState(firstNonEmpty(ev.State, ev.Status))
	desc := formatStepDesc(ev, kind, target, normState)
	sig := stepSig{hasIndex: ev.StepIndex != nil, state: normState, kind: kind, target: target}
	if ev.StepIndex != nil {
		sig.index = *ev.StepIndex
	}
	if s.steps != nil && !(sig.hasIndex && s.hasLastStep && sig == s.lastStep) {
		s.hasLastStep = true
		s.lastStep = sig
		line := elapsed + " " + desc
		if !s.loggedConv && ev.ConversationID != "" {
			s.loggedConv = true
			line += " conversation=" + cleanLabel(ev.ConversationID, 64)
		}
		writeBreadcrumb(s.steps, line)
	}
	if s.onProgress != nil {
		s.appendStepProgress(ev, kind, target, normState, desc)
	}
}

func (s *streamState) writeInitStep(elapsed string, ev streamEvent) {
	line := elapsed + " init"
	if ev.ConversationID != "" {
		s.loggedConv = true
		line += " conversation=" + cleanLabel(ev.ConversationID, 64)
	}
	if s.steps != nil {
		writeBreadcrumb(s.steps, line)
	}
	if s.onProgress != nil {
		usage, isDelta := s.stepUsage.snapshot()
		s.progress = append(s.progress, TurnProgress{
			ConversationID: s.convID,
			StepState:      "init",
			Breadcrumb:     scrubBreadcrumb(line),
			Usage:          usage,
			TurnDelta:      isDelta,
			LastStepUsage:  cloneUsage(s.stepUsage.lastStep),
		})
	}
}

func formatStepDesc(ev streamEvent, kind, target, normState string) string {
	parts := make([]string, 0, 5)
	if ev.StepIndex != nil {
		parts = append(parts, fmt.Sprintf("step %d", *ev.StepIndex))
	} else {
		parts = append(parts, "step")
	}
	parts = append(parts, kind)
	if target != "" {
		parts = append(parts, formatStepTarget(target))
	}
	if suffix := formatStepSuffix(normState, stepDuration(ev)); suffix != "" {
		parts = append(parts, suffix)
	}
	return strings.Join(parts, " ")
}

func (s *streamState) appendStepProgress(ev streamEvent, kind, target, normState, desc string) {
	bc := scrubBreadcrumb(desc)
	tool := kind
	if bc == withheldBreadcrumb {
		tool, target = "", withheldBreadcrumb
	}
	var stepIdx *int
	if ev.StepIndex != nil {
		idx := *ev.StepIndex
		stepIdx = &idx
	}
	usage, isDelta := s.stepUsage.snapshot()
	s.progress = append(s.progress, TurnProgress{
		ConversationID: s.convID,
		StepIndex:      stepIdx,
		StepState:      normState,
		ToolName:       tool,
		Target:         target,
		Breadcrumb:     bc,
		Usage:          usage,
		TurnDelta:      isDelta,
		LastStepUsage:  cloneUsage(s.stepUsage.lastStep),
	})
}

func (s *streamState) writeFinal(run Run) {
	if s.steps == nil {
		return
	}
	parts := []string{fmtElapsed(time.Since(s.started)), "result"}
	if run.Stalled > 0 {
		parts = append(parts, "stalled="+run.Stalled.String())
	}
	if run.TimedOut > 0 {
		parts = append(parts, "timed_out="+run.TimedOut.String())
	}
	if run.ExitCode != 0 {
		parts = append(parts, fmt.Sprintf("exit=%d", run.ExitCode))
	}
	if st := cleanLabel(run.Envelope.Status, 32); st != "" {
		parts = append(parts, "status="+st)
	}
	if reason := cleanLabel(s.finishedReason, 32); reason != "" {
		parts = append(parts, "finished_reason="+reason)
	}
	if id := cleanLabel(run.Envelope.ConversationID, 64); id != "" {
		parts = append(parts, "conversation="+id)
	}
	if u := run.Envelope.Usage; u != nil {
		parts = append(parts, fmt.Sprintf("tokens=%d(in=%d,out=%d)", u.TotalTokens, u.InputTokens, u.OutputTokens))
	}
	if len(run.Denied) > 0 {
		denied := make([]string, len(run.Denied))
		for i, d := range run.Denied {
			denied[i] = cleanLabel(d, 48)
		}
		parts = append(parts, "denied="+strings.Join(denied, ","))
	}
	writeBreadcrumb(s.steps, strings.Join(parts, " "))
}

func isTextDelta(ev streamEvent) bool {
	isDeltaOnly := len(ev.Delta) > 0 && ev.ToolName == "" && len(ev.ToolCalls) == 0
	return ev.Event != "result" && (ev.Event == "text_delta" || ev.StepType == "text_delta" || len(ev.TextDelta) > 0 || isDeltaOnly)
}

func unmarshalResult(raw []byte, ev streamEvent) (Envelope, string) {
	reason := ev.FinishedReason
	payload := raw
	if len(ev.Result) > 0 && string(bytes.TrimSpace(ev.Result)) != "null" {
		payload = ev.Result
		if reason == "" {
			var inner struct {
				FinishedReason string `json:"finished_reason"`
			}
			_ = json.Unmarshal(ev.Result, &inner)
			reason = inner.FinishedReason
		}
	}
	var env Envelope
	_ = json.Unmarshal(payload, &env)
	if env.ConversationID == "" {
		env.ConversationID = ev.ConversationID
	}
	return env, reason
}

func unwrapStreamEvent(ev streamEvent) streamEvent {
	if su := ev.StepUpdate; su != nil {
		ev.ConversationID = firstNonEmpty(ev.ConversationID, su.ConversationID)
		if ev.StepIndex == nil {
			ev.StepIndex = su.StepIndex
		}
		ev.StepType = firstNonEmpty(ev.StepType, su.StepType)
		ev.ToolName = firstNonEmpty(ev.ToolName, su.ToolName)
		ev.Status = firstNonEmpty(ev.Status, su.Status)
		ev.State = firstNonEmpty(ev.State, su.State)
		if ev.DurationMillis == 0 {
			ev.DurationMillis = su.DurationMillis
		}
		if ev.DurationSeconds == 0 {
			ev.DurationSeconds = su.DurationSeconds
		}
		if len(ev.Delta) == 0 {
			ev.Delta = su.Delta
		}
		if len(ev.TextDelta) == 0 {
			ev.TextDelta = su.TextDelta
		}
		ev.Path = firstNonEmpty(ev.Path, su.Path)
		ev.FilePath = firstNonEmpty(ev.FilePath, su.FilePath)
		ev.Summary = firstNonEmpty(ev.Summary, su.Summary)
		if len(ev.ToolArgs) == 0 {
			ev.ToolArgs = su.ToolArgs
		}
		if ev.ToolInfo == nil {
			ev.ToolInfo = su.ToolInfo
		}
		if len(ev.ToolCalls) == 0 {
			ev.ToolCalls = su.ToolCalls
		}
		if ev.Usage == nil {
			ev.Usage = su.Usage
		}
	}
	if ev.ToolName == "" && ev.ToolInfo != nil {
		ev.ToolName = ev.ToolInfo.Name
	}
	return ev
}

func stepKind(ev streamEvent) string {
	tool := ev.ToolName
	if tool == "" && len(ev.ToolCalls) > 0 {
		tool = ev.ToolCalls[0].Name
	}
	return firstNonEmpty(cleanLabel(tool, 48), cleanLabel(ev.StepType, 48), cleanLabel(ev.Event, 48))
}

func stepTarget(ev streamEvent, workDir, evalDir string) string {
	rawArgs := ev.ToolArgs
	if len(rawArgs) == 0 && ev.ToolInfo != nil {
		rawArgs = ev.ToolInfo.Parameters
	}
	if len(rawArgs) == 0 && len(ev.ToolCalls) > 0 {
		rawArgs = ev.ToolCalls[0].Args
	}
	var meta toolMeta
	if len(rawArgs) > 0 {
		_ = json.Unmarshal(rawArgs, &meta)
	}
	raw := firstNonEmpty(
		ev.FilePath, ev.Path, ev.Summary,
		meta.FilePath, meta.LowerFile, meta.Path, meta.LowerPath,
		meta.ToolSummary, meta.Summary, meta.Query, meta.LowerQuery, meta.Pattern, meta.LowerPat,
	)
	if len(secretscan.Found(raw)) > 0 {
		return withheldBreadcrumb
	}
	return cleanLabel(relativizeTarget(raw, workDir, evalDir), 96)
}

func relativizeTarget(raw, workDir, evalDir string) string {
	if workDir == "" || !filepath.IsAbs(raw) {
		return raw
	}
	for _, root := range []string{workDir, evalDir} {
		if root == "" {
			continue
		}
		if rel, err := filepath.Rel(root, raw); err == nil && rel != "." && !strings.HasPrefix(rel, "..") {
			return filepath.ToSlash(rel)
		}
	}
	return raw
}

func formatStepTarget(target string) string {
	if strings.ContainsAny(target, " \t\"") {
		return fmt.Sprintf("%q", target)
	}
	return target
}

func normalizedState(raw string) string {
	switch strings.ToUpper(strings.TrimSpace(raw)) {
	case "":
		return ""
	case "ACTIVE", "CORTEX_STEP_STATE_ACTIVE", "IN_PROGRESS", "RUNNING":
		return "active"
	case "DONE", "CORTEX_STEP_STATE_DONE", "COMPLETED", "COMPLETE", "SUCCEEDED", "SUCCESS":
		return "done"
	case "ERROR", "CORTEX_STEP_STATE_ERROR", "FAILED", "FAIL":
		return "error"
	default:
		return cleanLabel(strings.ToLower(raw), 32)
	}
}

func formatStepSuffix(normState, dur string) string {
	if dur == "" {
		if normState == "" {
			return ""
		}
		return "[" + normState + "]"
	}
	if normState == "" || normState == "done" {
		return "(" + dur + ")"
	}
	return "[" + normState + "] (" + dur + ")"
}

func stepDuration(ev streamEvent) string {
	if ev.DurationMillis > 0 {
		return fmt.Sprintf("%dms", ev.DurationMillis)
	}
	if ev.DurationSeconds > 0 {
		return fmt.Sprintf("%.2fs", ev.DurationSeconds)
	}
	return ""
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func cleanLabel(s string, limit int) string {
	if len(secretscan.Found(s)) > 0 {
		return withheldBreadcrumb
	}
	cleaned := strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, s)
	joined := strings.Join(strings.Fields(cleaned), " ")
	runes := []rune(joined)
	if len(runes) > limit {
		return string(runes[:limit]) + "..."
	}
	return joined
}

func fmtElapsed(d time.Duration) string {
	return fmt.Sprintf("[+%.1fs]", max(d, 0).Seconds())
}

func scrubBreadcrumb(line string) string {
	if strings.Contains(line, withheldBreadcrumb) || len(secretscan.Found(line)) > 0 {
		return withheldBreadcrumb
	}
	return line
}

func writeBreadcrumb(w io.Writer, line string) {
	_, _ = io.WriteString(w, scrubBreadcrumb(line)+"\n")
	if f, ok := w.(flusher); ok {
		_ = f.Flush()
	}
}
