package agy

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
)

const (
	// maxRetainedStdout caps non-result stdout bytes kept in Run.Stdout so a
	// chatty stream cannot grow without bound.
	maxRetainedStdout = 1 << 20
	// maxRetainedStderr caps retained stderr bytes kept in Run.Stderr while
	// permission denials are still extracted incrementally from every line.
	maxRetainedStderr = 1 << 20
	// maxStreamLineBytes bounds one framed stdout/stderr line and retained
	// terminal result payloads so a newline-less or giant stream cannot exhaust
	// memory.
	maxStreamLineBytes = 16 << 20
	// maxStreamDenials bounds distinct permission denials retained from stderr.
	maxStreamDenials = 64
)

const withheldBreadcrumb = "[credential withheld]"

type flusher interface {
	Flush() error
}

type streamEvent struct {
	Event           string          `json:"event"`
	ConversationID  string          `json:"conversation_id"`
	StepUpdate      *streamStep     `json:"step_update"`
	StepIndex       *int            `json:"step_index"`
	StepType        string          `json:"step_type"`
	ToolName        string          `json:"tool_name"`
	Status          string          `json:"status"`
	State           string          `json:"state"`
	FinishedReason  string          `json:"finished_reason"`
	DurationMillis  int64           `json:"duration_ms"`
	DurationSeconds float64         `json:"duration_seconds"`
	Delta           json.RawMessage `json:"delta"`
	TextDelta       json.RawMessage `json:"text_delta"`
	Path            string          `json:"path"`
	FilePath        string          `json:"file_path"`
	Summary         string          `json:"summary"`
	ToolArgs        json.RawMessage `json:"tool_args"`
	ToolInfo        *toolInfo       `json:"tool_info"`
	ToolCalls       []streamCall    `json:"tool_calls"`
	Usage           *Usage          `json:"usage"`
	Result          json.RawMessage `json:"result"`
}

type streamStep struct {
	ConversationID  string          `json:"conversation_id"`
	StepIndex       *int            `json:"step_index"`
	StepType        string          `json:"step_type"`
	ToolName        string          `json:"tool_name"`
	Status          string          `json:"status"`
	State           string          `json:"state"`
	DurationMillis  int64           `json:"duration_ms"`
	DurationSeconds float64         `json:"duration_seconds"`
	Delta           json.RawMessage `json:"delta"`
	TextDelta       json.RawMessage `json:"text_delta"`
	Path            string          `json:"path"`
	FilePath        string          `json:"file_path"`
	Summary         string          `json:"summary"`
	ToolArgs        json.RawMessage `json:"tool_args"`
	ToolInfo        *toolInfo       `json:"tool_info"`
	ToolCalls       []streamCall    `json:"tool_calls"`
	Usage           *Usage          `json:"usage"`
}

type toolInfo struct {
	Name       string          `json:"name"`
	Parameters json.RawMessage `json:"parameters"`
}

type streamCall struct {
	Name string          `json:"name"`
	Args json.RawMessage `json:"args"`
}

// toolMeta reads only concise target labels from tool arguments — never raw
// file contents, edits, command lines or tool outputs.
type toolMeta struct {
	Path        string `json:"Path"`
	LowerPath   string `json:"path"`
	FilePath    string `json:"FilePath"`
	LowerFile   string `json:"file_path"`
	ToolSummary string `json:"toolSummary"`
	Summary     string `json:"summary"`
	Query       string `json:"Query"`
	LowerQuery  string `json:"query"`
	Pattern     string `json:"Pattern"`
	LowerPat    string `json:"pattern"`
}

type stepSig struct {
	hasIndex bool
	index    int
	state    string
	kind     string
	target   string
}

type stdoutSink struct{ s *streamState }

func (w stdoutSink) Write(p []byte) (int, error) {
	w.s.writeStdout(p)
	return len(p), nil
}

type stderrSink struct{ s *streamState }

func (w stderrSink) Write(p []byte) (int, error) {
	w.s.writeStderr(p)
	return len(p), nil
}

// Parse fills in the envelope, report and denials from raw output, accepting
// either stream-json NDJSON events or a single JSON envelope.
func Parse(run Run) Run {
	streamUsage := cloneUsage(run.Envelope.Usage)
	streamIsTurnDelta := run.UsageIsTurnDelta
	streamDenied := slices.Clone(run.Denied)
	streamDeniedDetails := slices.Clone(run.DeniedDetails)
	stderrProcessed := run.stderrProcessed
	run.Envelope = Envelope{}
	run.UsageIsTurnDelta = false
	run.Denied = nil
	run.DeniedDetails = nil

	parsed := parseStreamLines(run.Stdout)
	if parsed.sawEvent {
		run.Envelope = parsed.envelope
	} else {
		_ = json.Unmarshal(run.Stdout, &run.Envelope)
	}
	if run.Envelope.ConversationID == "" && parsed.fallbackID != "" {
		run.Envelope.ConversationID = parsed.fallbackID
	}
	if run.ContextTokens <= 0 {
		run.ContextTokens = parsed.fallbackContext
	}
	failed := run.Stalled > 0 || run.TimedOut > 0 || run.ExitCode != 0 || run.Envelope.Status != "SUCCESS"
	if failed && run.Envelope.Usage == nil {
		if streamUsage != nil {
			run.Envelope.Usage = streamUsage
			run.UsageIsTurnDelta = streamIsTurnDelta
		} else if u, ok := parsed.fallbackSteps.snapshot(); ok {
			run.Envelope.Usage = u
			run.UsageIsTurnDelta = true
		}
	}
	if len(run.Envelope.StructuredOutput) > 0 {
		_ = json.Unmarshal(run.Envelope.StructuredOutput, &run.Report)
	}
	if stderrProcessed || len(streamDenied) > 0 {
		run.Denied = streamDenied
	} else {
		run.Denied = Denials(run.Stderr)
	}
	if len(run.Denied) > 0 {
		if len(streamDeniedDetails) > 0 {
			run.DeniedDetails = streamDeniedDetails
		} else {
			run.DeniedDetails = parsed.fallbackDenied.details(run.Denied)
		}
	}
	return run
}

type parsedStream struct {
	envelope        Envelope
	fallbackID      string
	fallbackSteps   stepUsageAccumulator
	fallbackDenied  deniedStepTracker
	fallbackContext int64
	sawEvent        bool
}

func parseStreamLines(stdout []byte) parsedStream {
	var out parsedStream
	for _, line := range bytes.Split(stdout, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		var ev streamEvent
		if json.Unmarshal(line, &ev) != nil || ev.Event == "" {
			continue
		}
		isStep := ev.Event == "step_update" || ev.StepUpdate != nil
		ev = unwrapStreamEvent(ev)
		out.sawEvent = true
		if ev.ConversationID != "" {
			out.fallbackID = ev.ConversationID
		}
		if ev.Event == "result" {
			out.envelope, _ = unmarshalResult(line, ev)
			continue
		}
		if isTextDelta(ev) {
			continue
		}
		out.fallbackDenied.add(ev)
		if ev.Usage != nil {
			out.fallbackSteps.add(ev.StepIndex, *ev.Usage)
			if isStep {
				if ctxTok := max(ev.Usage.InputTokens, 0) + max(ev.Usage.CacheReadTokens, 0); ctxTok > 0 {
					out.fallbackContext = ctxTok
				}
			}
		}
	}
	return out
}

type stepUsageAccumulator struct {
	byStep   map[int]Usage
	total    Usage
	lastStep *Usage
	hasAny   bool
}

func (a *stepUsageAccumulator) add(stepIndex *int, raw Usage) {
	u := clampUsage(raw)
	if stepIndex != nil {
		if a.byStep == nil {
			a.byStep = map[int]Usage{}
		}
		idx := *stepIndex
		if prev, ok := a.byStep[idx]; ok {
			a.total = subUsage(a.total, prev)
		}
		a.byStep[idx] = u
	}
	a.total = addUsage(a.total, u)
	a.lastStep = &u
	a.hasAny = true
}

func (a *stepUsageAccumulator) snapshot() (*Usage, bool) {
	if !a.hasAny {
		return nil, false
	}
	u := a.total
	return &u, true
}

func clampUsage(u Usage) Usage {
	return Usage{
		InputTokens:     max(u.InputTokens, 0),
		OutputTokens:    max(u.OutputTokens, 0),
		ThinkingTokens:  max(u.ThinkingTokens, 0),
		CacheReadTokens: max(u.CacheReadTokens, 0),
		TotalTokens:     max(u.TotalTokens, 0),
	}
}

func addUsage(a, b Usage) Usage {
	return Usage{
		InputTokens:     a.InputTokens + b.InputTokens,
		OutputTokens:    a.OutputTokens + b.OutputTokens,
		ThinkingTokens:  a.ThinkingTokens + b.ThinkingTokens,
		CacheReadTokens: a.CacheReadTokens + b.CacheReadTokens,
		TotalTokens:     a.TotalTokens + b.TotalTokens,
	}
}

func subUsage(a, b Usage) Usage {
	return Usage{
		InputTokens:     a.InputTokens - b.InputTokens,
		OutputTokens:    a.OutputTokens - b.OutputTokens,
		ThinkingTokens:  a.ThinkingTokens - b.ThinkingTokens,
		CacheReadTokens: a.CacheReadTokens - b.CacheReadTokens,
		TotalTokens:     a.TotalTokens - b.TotalTokens,
	}
}

func cloneUsage(u *Usage) *Usage {
	if u == nil {
		return nil
	}
	cloned := *u
	return &cloned
}

type lineBuffer struct {
	buf        []byte
	discarding bool
}

func (b *lineBuffer) write(p []byte, maxBytes int, onLine func([]byte)) bool {
	sawLine := false
	for len(p) > 0 {
		if b.discarding {
			idx := bytes.IndexByte(p, '\n')
			if idx < 0 {
				return sawLine
			}
			b.discarding = false
			sawLine = true
			p = p[idx+1:]
			continue
		}
		if idx := bytes.IndexByte(p, '\n'); idx >= 0 {
			sawLine = true
			chunk := p[:idx+1]
			p = p[idx+1:]
			if len(b.buf)+len(chunk) > maxBytes {
				b.buf = nil
				continue
			}
			if len(b.buf) == 0 {
				onLine(chunk)
				continue
			}
			b.buf = append(b.buf, chunk...)
			line := b.buf
			b.buf = nil
			onLine(line)
			continue
		}
		if len(b.buf)+len(p) > maxBytes {
			b.buf = nil
			b.discarding = true
			return sawLine
		}
		b.buf = append(b.buf, p...)
		return sawLine
	}
	return sawLine
}

func (b *lineBuffer) flush(onLine func([]byte)) {
	if !b.discarding && len(b.buf) > 0 {
		line := b.buf
		b.buf = nil
		onLine(line)
	}
	b.buf = nil
	b.discarding = false
}

type streamState struct {
	mu                    sync.Mutex
	started               time.Time
	workDir               string
	evalDir               string
	steps                 io.Writer
	onProgress            func(TurnProgress)
	limit                 int
	stderrLimit           int
	maxLine               int
	resultRetained        int
	activity              chan struct{}
	stdoutBuf             lineBuffer
	stderrBuf             lineBuffer
	progress              []TurnProgress
	retained              bytes.Buffer
	stderr                bytes.Buffer
	denied                []string
	convID                string
	resultUsage           *Usage
	stepUsage             stepUsageAccumulator
	deniedSteps           deniedStepTracker
	lastStepContextTokens int64
	lastStep              stepSig
	hasLastStep           bool
	resultSeen            bool
	sawStep               bool
	loggedConv            bool
	finishedReason        string
	stalled               time.Duration
	timedOut              time.Duration
}

func newStreamState(started time.Time, steps io.Writer, limit int) *streamState {
	return &streamState{
		started:     started,
		steps:       steps,
		limit:       limit,
		stderrLimit: maxRetainedStderr,
		maxLine:     maxStreamLineBytes,
		activity:    make(chan struct{}, 1),
	}
}

func (s *streamState) setWorkDir(dir string) {
	if dir == "" {
		return
	}
	s.workDir = filepath.Clean(dir)
	if resolved, err := filepath.EvalSymlinks(s.workDir); err == nil {
		s.evalDir = filepath.Clean(resolved)
	}
}

func (s *streamState) drainProgress() []TurnProgress {
	if len(s.progress) == 0 {
		return nil
	}
	out := s.progress
	s.progress = nil
	return out
}

func (s *streamState) emitProgress(items []TurnProgress) {
	if s.onProgress == nil {
		return
	}
	for _, item := range items {
		s.onProgress(item)
	}
}

func (s *streamState) ping() {
	select {
	case s.activity <- struct{}{}:
	default:
	}
}

func (s *streamState) writeStderr(p []byte) {
	s.mu.Lock()
	if rem := s.stderrLimit - s.stderr.Len(); rem > 0 {
		s.stderr.Write(p[:min(len(p), rem)])
	}
	s.stderrBuf.write(p, s.maxLine, s.handleStderrLine)
	s.mu.Unlock()
	s.ping()
}

func (s *streamState) handleStderrLine(raw []byte) {
	if len(s.denied) >= maxStreamDenials {
		return
	}
	d, ok := parseDenialLine(string(raw))
	if !ok {
		return
	}
	d = cleanLabel(d, maxDeniedDetailRunes)
	if d == "" || slices.Contains(s.denied, d) {
		return
	}
	s.denied = append(s.denied, d)
}

func (s *streamState) writeStdout(p []byte) {
	s.mu.Lock()
	sawLine := s.stdoutBuf.write(p, s.maxLine, s.handleLine)
	pending := s.drainProgress()
	s.mu.Unlock()
	s.emitProgress(pending)
	if sawLine {
		s.ping()
	}
}

func (s *streamState) handleLine(raw []byte) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return
	}
	var ev streamEvent
	if json.Unmarshal(trimmed, &ev) != nil || ev.Event == "" {
		s.retain(raw)
		return
	}
	isStep := ev.Event == "step_update" || ev.StepUpdate != nil
	if isStep {
		s.sawStep = true
	}
	ev = unwrapStreamEvent(ev)
	if isTextDelta(ev) {
		s.sawStep = true
		return
	}
	if ev.Event == "result" {
		s.handleResultLine(trimmed, ev)
		return
	}
	if ev.ConversationID != "" {
		s.convID = ev.ConversationID
	}
	if ev.Usage != nil {
		s.stepUsage.add(ev.StepIndex, *ev.Usage)
		if isStep {
			if ctxTok := max(ev.Usage.InputTokens, 0) + max(ev.Usage.CacheReadTokens, 0); ctxTok > 0 {
				s.lastStepContextTokens = ctxTok
			}
		}
	}
	s.deniedSteps.add(ev)
	s.retain(raw)
	if s.steps != nil || s.onProgress != nil {
		s.writeStep(ev)
	}
}

func (s *streamState) handleResultLine(trimmed []byte, ev streamEvent) {
	s.resultSeen = true
	var env Envelope
	env, s.finishedReason = unmarshalResult(trimmed, ev)
	if env.ConversationID != "" {
		s.convID = env.ConversationID
	}
	if env.Usage != nil {
		u := *env.Usage
		s.resultUsage = &u
	}
	if s.onProgress != nil && (env.Usage != nil || s.convID != "") {
		s.progress = append(s.progress, TurnProgress{
			ConversationID: s.convID,
			StepState:      "result",
			Usage:          cloneUsage(s.resultUsage),
			LastStepUsage:  cloneUsage(s.stepUsage.lastStep),
		})
	}
	need := len(trimmed)
	if s.resultRetained > 0 {
		need++
	}
	if s.resultRetained+need <= s.maxLine {
		s.retained.Write(trimmed)
		s.retained.WriteByte('\n')
		s.resultRetained += need
	}
}

func (s *streamState) retain(raw []byte) {
	if s.retained.Len()+len(raw) > s.limit {
		return
	}
	s.retained.Write(raw)
	if raw[len(raw)-1] != '\n' {
		s.retained.WriteByte('\n')
	}
}

func (s *streamState) hasResult() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.resultSeen
}

func (s *streamState) markStalled(d time.Duration) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.resultSeen {
		return false
	}
	s.stalled = d
	return true
}

func (s *streamState) markTimedOut(d time.Duration) {
	s.mu.Lock()
	s.timedOut = d
	s.mu.Unlock()
}

func (s *streamState) watch(cancel context.CancelFunc, done <-chan struct{}, idle, ceiling time.Duration) {
	var idleTimer *time.Timer
	var idleCh <-chan time.Time
	if idle > 0 {
		idleTimer = time.NewTimer(idle)
		defer idleTimer.Stop()
		idleCh = idleTimer.C
	}
	var maxCh <-chan time.Time
	if ceiling > 0 {
		maxTimer := time.NewTimer(ceiling)
		defer maxTimer.Stop()
		maxCh = maxTimer.C
	}
	for {
		select {
		case <-done:
			return
		case <-s.activity:
			if idleTimer == nil {
				continue
			}
			if s.hasResult() {
				idleTimer.Stop()
				idleTimer, idleCh = nil, nil
				continue
			}
			idleTimer.Reset(idle)
		case <-idleCh:
			if !s.markStalled(idle) {
				idleTimer, idleCh = nil, nil
				continue
			}
			cancel()
			return
		case <-maxCh:
			s.markTimedOut(ceiling)
			cancel()
			return
		}
	}
}

func (s *streamState) collect() Run {
	run, _ := s.collectWithSteps()
	return run
}

func (s *streamState) collectWithSteps() (Run, bool) {
	s.mu.Lock()
	s.stdoutBuf.flush(s.handleLine)
	s.stderrBuf.flush(s.handleStderrLine)
	pending := s.drainProgress()
	sawStep := s.sawStep
	var usage *Usage
	var usageIsTurnDelta bool
	if s.resultUsage != nil {
		usage = cloneUsage(s.resultUsage)
	} else if u, ok := s.stepUsage.snapshot(); ok {
		usage = u
		usageIsTurnDelta = true
	}
	denied := slices.Clone(s.denied)
	run := Run{
		Envelope:         Envelope{Usage: usage},
		Stdout:           s.retained.Bytes(),
		Stderr:           s.stderr.String(),
		Stalled:          s.stalled,
		TimedOut:         s.timedOut,
		Denied:           denied,
		DeniedDetails:    s.deniedSteps.details(denied),
		ContextTokens:    s.lastStepContextTokens,
		UsageIsTurnDelta: usageIsTurnDelta,
		stderrProcessed:  true,
	}
	s.mu.Unlock()
	s.emitProgress(pending)
	return run, sawStep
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
