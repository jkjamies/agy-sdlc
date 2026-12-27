// Package agy runs the Antigravity CLI headless and decides whether a run
// can be trusted. Headless agy exits 0 even when it soft-denies a tool, and a
// SUCCESS envelope can arrive without structured output, so the exit code is
// never enough on its own.
package agy

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/proc"
)

// Runner starts one headless agy turn.
type Runner struct {
	Bin         string        // usually "agy"
	Model       string        // passed to --model when non-empty
	Timeout     time.Duration // sliding inactivity timeout on stdout/stderr
	MaxDuration time.Duration // hard wall-clock ceiling per turn
	SchemaPath  string        // passed to --json-schema
	Settings    string        // inline JSON passed to --settings when non-empty
	Sandbox     bool
	Env         []string  // added to a scrubbed environment
	Steps       io.Writer // optional live breadcrumb sink
	// Sleep waits between pre-turn startup retries; nil uses a context-aware timer.
	Sleep     func(ctx context.Context, d time.Duration) error
	maxStdout int              // test override for maxRetainedStdout
	now       func() time.Time // test clock override
}

// Envelope is the final JSON summary agy emits for a turn.
type Envelope struct {
	ConversationID   string            `json:"conversation_id"`
	Status           string            `json:"status"`
	Response         string            `json:"response"`
	Error            json.RawMessage   `json:"error"`
	DurationSeconds  float64           `json:"duration_seconds"`
	NumTurns         int               `json:"num_turns"`
	DeniedActions    []json.RawMessage `json:"denied_actions,omitempty"`
	StructuredOutput json.RawMessage   `json:"structured_output"`
	// Usage is nil when agy reported none. The task's token budget needs it,
	// so a run without it isn't trusted.
	Usage *Usage `json:"usage"`
}

// HasStructuredOutput reports whether StructuredOutput carries a non-empty,
// non-null JSON payload.
func (e Envelope) HasStructuredOutput() bool {
	trimmed := bytes.TrimSpace(e.StructuredOutput)
	return len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null"))
}

// Usage is what a run used, as agy reports it. TotalTokens is input plus
// output, and thinking is counted in output: a run's reports so far add up
// so. Cache reads, which can be many times the total, are reported apart
// and not in it.
type Usage struct {
	InputTokens     int64 `json:"input_tokens"`
	OutputTokens    int64 `json:"output_tokens"`
	ThinkingTokens  int64 `json:"thinking_tokens"`
	CacheReadTokens int64 `json:"cache_read_tokens"`
	TotalTokens     int64 `json:"total_tokens"`
}

// BudgetTokens returns effective budget-counted tokens (input + output + 10% of
// cache reads when a breakdown is present, otherwise clamped TotalTokens).
func (u Usage) BudgetTokens() int64 {
	if u.InputTokens > 0 || u.OutputTokens > 0 || u.ThinkingTokens > 0 || u.CacheReadTokens > 0 {
		return max(u.InputTokens, 0) + max(u.OutputTokens, 0) + max(u.CacheReadTokens, 0)/10
	}
	return max(u.TotalTokens, 0)
}

// Report is the structured output the brief's schema asks the agent for.
// The worker records it but verifies the change itself: in testing, a
// resumed conversation returned its previous turn's report unchanged.
type Report struct {
	Outcome       string   `json:"outcome"` // "done" or "blocked"
	Summary       string   `json:"summary"`
	FilesChanged  []string `json:"files_changed"`
	ChecksRun     []string `json:"checks_run"`
	OpenQuestions []string `json:"open_questions"`
	// Findings answers each local CodeRabbit CLI finding, in review-fix rounds.
	Findings []ThreadReport `json:"findings,omitempty"`
	// Threads answers each review thread, in resolve runs only.
	Threads []ThreadReport `json:"threads,omitempty"`
	// ReachabilityNotes optionally records non-obvious routes, seeded roles,
	// feature toggles, or UI navigation steps discovered during coding so an
	// independent blind UI verifier can reach the changed UI without altering
	// the frozen Verification Plan assertions.
	ReachabilityNotes []string `json:"reachability_notes,omitempty"`
}

// ThreadReport is the agent's answer to one review thread or local CodeRabbit
// CLI finding: "fixed", "invalid" or "needs_person", and a note saying what
// the fix was, why the finding is invalid, or what a person must decide.
type ThreadReport struct {
	ID      string `json:"id"`
	Verdict string `json:"verdict"`
	Note    string `json:"note"`
}

// Run is the outcome of one agy process.
type Run struct {
	Envelope            Envelope
	Report              Report
	Stdout              []byte
	Stderr              string
	ExitCode            int
	Stalled             time.Duration // non-zero when killed after this much inactivity
	TimedOut            time.Duration // non-zero when killed at this wall-clock ceiling
	TokenBudgetExceeded bool          // true when killed mid-turn at TurnOpts.MaxTokens
	TokenLimit          int64         // TurnOpts.MaxTokens ceiling that tripped TokenBudgetExceeded
	Denied              []string      // permissions agy auto-denied, from stderr and denied_actions
	DeniedDetails       []string      // bounded, scrubbed tool/command details from aborted step_update events or denied_actions when Denied is non-empty
	ContextTokens       int64         // latest active single-step context window (input + cache_read) from step_update
	UsageIsTurnDelta    bool          // true when Envelope.Usage came from accumulated step_update fallback
	stderrProcessed     bool          // true when streamState already framed stderr incrementally
	sawFinish           bool          // true when stream-json's final finish step ended without error, cancel, or denial
	noOutputStderr      bool          // true when stderr included a "no output produced" line
}

const maxErrorDetailRunes = 160

// ErrorDetail returns a single-line, scrubbed summary of Error, or "" if
// Error contains no message.
func (e Envelope) ErrorDetail() string {
	msg := rawErrorMessage(e.Error)
	if strings.TrimSpace(msg) == "" {
		return ""
	}
	return cleanLabel(msg, maxErrorDetailRunes)
}

func rawErrorMessage(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	var s string
	if json.Unmarshal(trimmed, &s) == nil {
		return s
	}
	var obj struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(trimmed, &obj) == nil {
		return obj.Message
	}
	return ""
}

// Problem explains why a run cannot be trusted, or returns "" if it can.
func (r Run) Problem() string {
	switch {
	case r.Stalled > 0:
		return fmt.Sprintf("agy stalled for %s without output", r.Stalled)
	case r.TimedOut > 0:
		return fmt.Sprintf("agy exceeded %s max duration", r.TimedOut)
	case r.TokenBudgetExceeded:
		return fmt.Sprintf("agy exceeded %d token budget", r.TokenLimit)
	case r.ExitCode != 0:
		if detail := r.Envelope.ErrorDetail(); detail != "" {
			return fmt.Sprintf("agy exited %d: %s", r.ExitCode, detail)
		}
		return fmt.Sprintf("agy exited %d", r.ExitCode)
	case r.Envelope.Status != "SUCCESS":
		if detail := r.Envelope.ErrorDetail(); detail != "" {
			return fmt.Sprintf("agy status %q: %s", r.Envelope.Status, detail)
		}
		return fmt.Sprintf("agy status %q", r.Envelope.Status)
	case r.Envelope.ConversationID == "":
		// Without it a fix round would start a fresh conversation that never
		// saw the brief's rules.
		return "agy returned no conversation id"
	case !r.Envelope.HasStructuredOutput():
		return "agy returned no structured output"
	case r.Report.Outcome != "done" && r.Report.Outcome != "blocked":
		return fmt.Sprintf("agy report has outcome %q", r.Report.Outcome)
	case r.Envelope.Usage == nil:
		// Without it the task's token budget couldn't be kept.
		return "agy reported no token usage"
	}
	return ""
}

// TurnProgress reports one live step or token update during an agy turn.
type TurnProgress struct {
	ConversationID string
	StepIndex      *int
	StepState      string
	ToolName       string
	Target         string
	Breadcrumb     string
	Usage          *Usage
	TurnDelta      bool   // true when Usage is this turn's accumulated step_update total rather than a cumulative conversation total
	LastStepUsage  *Usage // single latest step_update usage, kept separate from turn accumulation
}

// TurnOpts configures one headless agy turn beyond Runner's defaults.
type TurnOpts struct {
	MaxDuration time.Duration
	MaxTokens   int64
	Steps       io.Writer
	OnProgress  func(TurnProgress)
}

// Run starts agy in dir. A non-empty conversationID resumes that conversation.
func (r Runner) Run(ctx context.Context, dir, prompt, conversationID string) (Run, error) {
	return r.RunWithSteps(ctx, dir, prompt, conversationID, r.Steps)
}

// RunTurn starts agy in dir like RunWithSteps, clamping the turn's wall-clock
// ceiling to maxDuration when positive and shorter than Runner.MaxDuration.
func (r Runner) RunTurn(ctx context.Context, dir, prompt, conversationID string, maxDuration time.Duration, steps io.Writer) (Run, error) {
	return r.RunTurnOpts(ctx, dir, prompt, conversationID, TurnOpts{
		MaxDuration: maxDuration,
		Steps:       steps,
	})
}

// RunWithSteps starts agy in dir like Run, streaming compact, scrubbed step
// breadcrumbs to steps when non-nil.
func (r Runner) RunWithSteps(ctx context.Context, dir, prompt, conversationID string, steps io.Writer) (Run, error) {
	return r.RunTurnOpts(ctx, dir, prompt, conversationID, TurnOpts{Steps: steps})
}

var startupRetryBackoff = []time.Duration{
	5 * time.Second,
	15 * time.Second,
	45 * time.Second,
}

var permanentStartupErrors = []string{
	"unknown flag",
	"unknown option",
	"invalid argument",
	"invalid schema",
	"json schema",
	"model not found",
	"unknown model",
	"unauthorized",
	"unauthenticated",
	"authentication",
	"permission denied",
	"forbidden",
	"401",
	"403",
}

var transientStartupErrors = []string{
	"failed to start conversation",
	"empty conversation id",
	"502",
	"503",
	"504",
	"service unavailable",
	"connection reset",
	"eof",
	"timed out",
	"temporarily unavailable",
	"internal error",
}

func defaultSleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func shouldRetryStartup(run Run, sawStep bool, ctxErr error) bool {
	cannotRetry := ctxErr != nil || run.TimedOut > 0 || run.Stalled > 0 || run.TokenBudgetExceeded || len(run.Denied) > 0 || sawStep
	if cannotRetry {
		return false
	}
	if (run.ExitCode == 0 && run.Envelope.Status != "ERROR") || run.Envelope.NumTurns != 0 {
		return false
	}
	if u := run.Envelope.Usage; u != nil && (u.InputTokens != 0 || u.OutputTokens != 0 || u.ThinkingTokens != 0 || u.CacheReadTokens != 0 || u.TotalTokens != 0) {
		return false
	}
	combined := strings.ToLower(rawErrorMessage(run.Envelope.Error) + "\n" + run.Stderr)
	for _, pat := range permanentStartupErrors {
		if strings.Contains(combined, pat) {
			return false
		}
	}
	for _, pat := range transientStartupErrors {
		if strings.Contains(combined, pat) {
			return true
		}
	}
	return false
}

// RunTurnOpts starts agy in dir with per-turn duration, token-budget, step log,
// and live progress callback options.
func (r Runner) RunTurnOpts(ctx context.Context, dir, prompt, conversationID string, opts TurnOpts) (Run, error) {
	if opts.MaxDuration > 0 && (r.MaxDuration == 0 || opts.MaxDuration < r.MaxDuration) {
		r.MaxDuration = opts.MaxDuration
	}
	steps := opts.Steps
	if steps == nil {
		steps = r.Steps
	}
	args := r.turnArgs(prompt, conversationID)
	sleepFn := r.Sleep
	if sleepFn == nil {
		sleepFn = defaultSleep
	}
	nowFn := r.now
	if nowFn == nil {
		nowFn = time.Now
	}
	started := nowFn()
	var deadline time.Time
	if r.MaxDuration > 0 {
		deadline = started.Add(r.MaxDuration)
	}
	nextMax := r.MaxDuration
	for attempt := 0; ; attempt++ {
		attemptRunner := r
		attemptRunner.MaxDuration = nextMax
		run, sawStep, err := attemptRunner.runTurnOnce(ctx, dir, args, steps, opts.MaxTokens, opts.OnProgress)
		if err != nil {
			return run, err
		}
		if attempt >= len(startupRetryBackoff) || !shouldRetryStartup(run, sawStep, ctx.Err()) {
			return run, nil
		}
		delay := startupRetryBackoff[attempt]
		if !deadline.IsZero() && delay >= deadline.Sub(nowFn()) {
			return run, nil
		}
		if steps != nil {
			detail := cleanLabel(cmp.Or(run.Envelope.ErrorDetail(), run.Stderr), 96)
			line := fmt.Sprintf("%s startup failed (%s); retrying (%d/%d) in %s", fmtElapsed(nowFn().Sub(started)), detail, attempt+1, len(startupRetryBackoff), delay)
			writeBreadcrumb(steps, line)
		}
		if err := sleepFn(ctx, delay); err != nil {
			return run, nil
		}
		if !deadline.IsZero() {
			rem := deadline.Sub(nowFn())
			if rem <= 0 {
				return run, nil
			}
			nextMax = rem
		}
	}
}

func (r Runner) turnArgs(prompt, conversationID string) []string {
	args := []string{
		"-p", prompt,
		"--output-format", "stream-json",
		"--json-schema", r.SchemaPath,
		"--print-timeout", "0s",
	}
	if r.Model != "" {
		args = append(args, "--model", r.Model)
	}
	if r.Settings != "" {
		args = append(args, "--settings", r.Settings)
	}
	if r.Sandbox {
		args = append(args, "--sandbox")
	}
	if conversationID != "" {
		args = append(args, "--conversation", conversationID)
	}
	return args
}

func (r Runner) runTurnOnce(ctx context.Context, dir string, args []string, steps io.Writer, maxTokens int64, onProgress func(TurnProgress)) (Run, bool, error) {
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	state := newStreamState(time.Now(), steps, cmp.Or(r.maxStdout, maxRetainedStdout))
	state.setWorkDir(dir)
	state.onProgress = onProgress
	state.maxTokens = maxTokens
	state.cancel = cancel
	cmd := exec.CommandContext(runCtx, r.Bin, args...)
	cmd.Dir = dir
	cmd.Env = proc.CleanEnv(r.Env...)
	// The group is killed only on timeout or stall: after a normal exit agy may
	// still be replacing its own binary in the background, which must not be cut off.
	proc.Group(cmd, 10*time.Second)
	cmd.Stdout = stdoutSink{state}
	cmd.Stderr = stderrSink{state}
	if err := cmd.Start(); err != nil {
		return Run{}, false, fmt.Errorf("start agy: %w", err)
	}

	done := make(chan struct{})
	var wg sync.WaitGroup
	if r.Timeout > 0 || r.MaxDuration > 0 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			state.watch(cancel, done, r.Timeout, r.MaxDuration)
		}()
	}

	err := cmd.Wait()
	close(done)
	wg.Wait()

	run, sawStep := state.collectWithSteps()
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		run.ExitCode = exitErr.ExitCode()
	}
	run = Parse(run)
	state.writeFinal(run)
	return run, sawStep, nil
}
