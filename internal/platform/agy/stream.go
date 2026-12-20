package agy

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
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
	streamSawFinish := run.sawFinish
	streamNoOutputStderr := run.noOutputStderr
	run.Envelope = Envelope{}
	run.Report = Report{}
	run.UsageIsTurnDelta = false
	run.Denied = nil
	run.DeniedDetails = nil
	run.sawFinish = false
	run.noOutputStderr = false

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
	failed := run.Stalled > 0 || run.TimedOut > 0 || run.TokenBudgetExceeded || run.ExitCode != 0 || run.Envelope.Status != "SUCCESS"
	if failed && run.Envelope.Usage == nil {
		if streamUsage != nil {
			run.Envelope.Usage = streamUsage
			run.UsageIsTurnDelta = streamIsTurnDelta
		} else if u, ok := parsed.fallbackSteps.snapshot(); ok {
			run.Envelope.Usage = u
			run.UsageIsTurnDelta = true
		}
	}
	if stderrProcessed || len(streamDenied) > 0 {
		run.Denied = streamDenied
	} else {
		run.Denied = Denials(run.Stderr)
	}
	actionDenied, actionDetails := parseDeniedActions(run.Envelope.DeniedActions)
	for _, d := range actionDenied {
		if len(run.Denied) >= maxStreamDenials {
			break
		}
		if !slices.Contains(run.Denied, d) {
			run.Denied = append(run.Denied, d)
		}
	}
	if len(run.Denied) > 0 {
		if len(streamDeniedDetails) > 0 {
			run.DeniedDetails = streamDeniedDetails
		} else {
			run.DeniedDetails = parsed.fallbackDenied.details(run.Denied)
		}
		if len(run.DeniedDetails) == 0 && len(actionDetails) > 0 {
			run.DeniedDetails = actionDetails
		}
	}
	run.sawFinish = streamSawFinish || (!stderrProcessed && parsed.finish.sawFinish)
	run.noOutputStderr = streamNoOutputStderr || (!stderrProcessed && hasNoOutputStderr(run.Stderr))
	hasDenialOrNoOutput := len(run.Denied) > 0 || hasNonNullRaw(run.Envelope.DeniedActions) || run.noOutputStderr
	if hasDenialOrNoOutput && strings.TrimSpace(run.Envelope.Response) == "" && !run.sawFinish {
		run.Envelope.StructuredOutput = nil
		run.Report = Report{}
	} else if run.Envelope.HasStructuredOutput() {
		_ = json.Unmarshal(run.Envelope.StructuredOutput, &run.Report)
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
	finish          finishTracker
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
		out.finish.observe(ev)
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
	actionDenied          []string
	convID                string
	resultUsage           *Usage
	stepUsage             stepUsageAccumulator
	deniedSteps           deniedStepTracker
	lastStepContextTokens int64
	lastStep              stepSig
	hasLastStep           bool
	resultSeen            bool
	sawStep               bool
	finish                finishTracker
	noOutputStderr        bool
	loggedConv            bool
	finishedReason        string
	stalled               time.Duration
	timedOut              time.Duration
	maxTokens             int64
	cancel                context.CancelFunc
	tokenBudgetExceeded   bool
	tokenLimit            int64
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
	line := string(raw)
	if isNoOutputLine(line) {
		s.noOutputStderr = true
	}
	if len(s.denied) >= maxStreamDenials {
		return
	}
	d, ok := parseDenialLine(line)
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
		if s.maxTokens > 0 && !s.resultSeen && !s.tokenBudgetExceeded && s.stepUsage.total.BudgetTokens() >= s.maxTokens {
			s.tokenBudgetExceeded = true
			s.tokenLimit = s.maxTokens
			if s.cancel != nil {
				s.cancel()
			}
		}
	}
	s.finish.observe(ev)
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
	if len(env.DeniedActions) > 0 {
		names, _ := parseDeniedActions(env.DeniedActions)
		for _, d := range names {
			if len(s.actionDenied) >= maxStreamDenials {
				break
			}
			if !slices.Contains(s.actionDenied, d) {
				s.actionDenied = append(s.actionDenied, d)
			}
		}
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
	if s.resultSeen || s.tokenBudgetExceeded {
		return false
	}
	s.stalled = d
	return true
}

func (s *streamState) markTimedOut(d time.Duration) {
	s.mu.Lock()
	if !s.tokenBudgetExceeded {
		s.timedOut = d
	}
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
	detailLookup := slices.Clone(denied)
	for _, d := range s.actionDenied {
		if !slices.Contains(detailLookup, d) {
			detailLookup = append(detailLookup, d)
		}
	}
	run := Run{
		Envelope:            Envelope{Usage: usage},
		Stdout:              s.retained.Bytes(),
		Stderr:              s.stderr.String(),
		Stalled:             s.stalled,
		TimedOut:            s.timedOut,
		TokenBudgetExceeded: s.tokenBudgetExceeded,
		TokenLimit:          s.tokenLimit,
		Denied:              denied,
		DeniedDetails:       s.deniedSteps.details(detailLookup),
		ContextTokens:       s.lastStepContextTokens,
		UsageIsTurnDelta:    usageIsTurnDelta,
		stderrProcessed:     true,
		sawFinish:           s.finish.sawFinish,
		noOutputStderr:      s.noOutputStderr,
	}
	s.mu.Unlock()
	s.emitProgress(pending)
	return run, sawStep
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
