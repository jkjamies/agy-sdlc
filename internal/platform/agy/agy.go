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
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/proc"
	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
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
	ConversationID   string          `json:"conversation_id"`
	Status           string          `json:"status"`
	Response         string          `json:"response"`
	Error            json.RawMessage `json:"error"`
	DurationSeconds  float64         `json:"duration_seconds"`
	NumTurns         int             `json:"num_turns"`
	StructuredOutput json.RawMessage `json:"structured_output"`
	// Usage is nil when agy reported none. The task's token budget needs it,
	// so a run without it isn't trusted.
	Usage *Usage `json:"usage"`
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

// Model is a model as agy resolves the name it is given, as it resolves
// gemini-3.8-flash to gemini-3.8-flash-high.
type Model struct {
	ID     string `json:"id"`
	Label  string `json:"label"`  // as agy shows it, such as "Gemini 3.8 Flash (High)"
	Effort string `json:"effort"` // "" for a model without levels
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
}

// ThreadReport is the agent's answer to one review thread or local CodeRabbit
// CLI finding: "fixed", "invalid" or "needs_person", and a note saying what
// the fix was, why the finding is invalid, or what a person must decide.
type ThreadReport struct {
	ID      string `json:"id"`
	Verdict string `json:"verdict"`
	Note    string `json:"note"`
}

// ReportSchema is passed to --json-schema. It is the shape of Report, and the
// two must change together.
const ReportSchema = `{
  "type": "object",
  "required": ["outcome", "summary", "files_changed", "checks_run"],
  "properties": {
    "outcome": { "type": "string", "enum": ["done", "blocked"] },
    "summary": { "type": "string" },
    "files_changed": { "type": "array", "items": { "type": "string" } },
    "checks_run": { "type": "array", "items": { "type": "string" } },
    "open_questions": { "type": "array", "items": { "type": "string" } },
    "findings": {
      "type": "array",
      "items": {
        "type": "object",
        "required": ["id", "verdict", "note"],
        "properties": {
          "id": { "type": "string" },
          "verdict": { "type": "string", "enum": ["fixed", "invalid", "needs_person"] },
          "note": { "type": "string" }
        }
      }
    }
  }
}
`

// ResolveSchema is ReportSchema plus an answer to every review thread, for
// runs that fix a pull request's threads.
const ResolveSchema = `{
  "type": "object",
  "required": ["outcome", "summary", "files_changed", "checks_run", "threads"],
  "properties": {
    "outcome": { "type": "string", "enum": ["done", "blocked"] },
    "summary": { "type": "string" },
    "files_changed": { "type": "array", "items": { "type": "string" } },
    "checks_run": { "type": "array", "items": { "type": "string" } },
    "open_questions": { "type": "array", "items": { "type": "string" } },
    "findings": {
      "type": "array",
      "items": {
        "type": "object",
        "required": ["id", "verdict", "note"],
        "properties": {
          "id": { "type": "string" },
          "verdict": { "type": "string", "enum": ["fixed", "invalid", "needs_person"] },
          "note": { "type": "string" }
        }
      }
    },
    "threads": {
      "type": "array",
      "items": {
        "type": "object",
        "required": ["id", "verdict", "note"],
        "properties": {
          "id": { "type": "string" },
          "verdict": { "type": "string", "enum": ["fixed", "invalid", "needs_person"] },
          "note": { "type": "string" }
        }
      }
    }
  }
}
`

// Run is the outcome of one agy process.
type Run struct {
	Envelope         Envelope
	Report           Report
	Stdout           []byte
	Stderr           string
	ExitCode         int
	Stalled          time.Duration // non-zero when killed after this much inactivity
	TimedOut         time.Duration // non-zero when killed at this wall-clock ceiling
	Denied           []string      // permissions agy auto-denied, from stderr
	DeniedDetails    []string      // bounded, scrubbed tool/command details from aborted step_update events when Denied is non-empty
	ContextTokens    int64         // latest active single-step context window (input + cache_read) from step_update
	UsageIsTurnDelta bool          // true when Envelope.Usage came from accumulated step_update fallback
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
	case len(r.Envelope.StructuredOutput) == 0 || string(r.Envelope.StructuredOutput) == "null":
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
	cannotRetry := ctxErr != nil || run.TimedOut > 0 || run.Stalled > 0 || len(run.Denied) > 0 || sawStep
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

// RunTurnOpts starts agy in dir with per-turn duration, step log, and live
// progress callback options.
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
		run, sawStep, err := attemptRunner.runTurnOnce(ctx, dir, args, steps, opts.OnProgress)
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

func (r Runner) runTurnOnce(ctx context.Context, dir string, args []string, steps io.Writer, onProgress func(TurnProgress)) (Run, bool, error) {
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	state := newStreamState(time.Now(), steps, cmp.Or(r.maxStdout, maxRetainedStdout))
	state.setWorkDir(dir)
	state.onProgress = onProgress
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

// resolveTimeout bounds asking agy which model a run uses, which starts no
// turn.
const resolveTimeout = 30 * time.Second

// Resolve asks agy, in dir, which model a run with r's --model uses. A
// turn's JSON names no model, so this is how a result says which ran:
// agy's /model answers in print mode without a turn, so no quota is spent.
func (r Runner) Resolve(ctx context.Context, dir string) (Model, error) {
	args := []string{"-p", "/model", "--output-format", "json"}
	if r.Model != "" {
		args = append(args, "--model", r.Model)
	}
	ctx, cancel := context.WithTimeout(ctx, resolveTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, r.Bin, args...)
	cmd.Dir = dir
	cmd.Env = proc.CleanEnv(r.Env...)
	proc.Group(cmd, 5*time.Second)
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		return Model{}, fmt.Errorf("agy /model: %w", err)
	}
	var answer struct {
		Status  string `json:"status"`
		Command struct {
			Name string `json:"name"`
			Data Model  `json:"data"`
		} `json:"command"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &answer); err != nil {
		return Model{}, fmt.Errorf("agy /model: %w", err)
	}
	if answer.Status != "SUCCESS" || answer.Command.Name != "model" || answer.Command.Data.ID == "" {
		return Model{}, errors.New("agy /model named no model")
	}
	return answer.Command.Data, nil
}

// Models lists the models agy can run, as `agy models` does, in dir: each
// one's ID and label. It starts no turn and spends no quota, but agy asks
// its service, so it needs the network and agy's sign-in. A line that
// doesn't name a model, such as the one saying it is fetching them, is
// skipped.
func (r Runner) Models(ctx context.Context, dir string) ([]Model, error) {
	ctx, cancel := context.WithTimeout(ctx, resolveTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, r.Bin, "models")
	cmd.Dir = dir
	cmd.Env = proc.CleanEnv(r.Env...)
	proc.Group(cmd, 5*time.Second)
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("agy models: %w", err)
	}
	var models []Model
	for _, line := range strings.Split(stdout.String(), "\n") {
		id, label, ok := strings.Cut(strings.TrimSpace(line), "\t")
		if ok && task.ValidModel(id) {
			models = append(models, Model{ID: id, Label: strings.TrimSpace(label)})
		}
	}
	if len(models) == 0 {
		return nil, errors.New("agy models listed no models")
	}
	return models, nil
}

// Parse fills in the envelope, report and denials from raw output, accepting
// either stream-json NDJSON events or a single JSON envelope.
func Parse(run Run) Run {
	streamUsage := cloneUsage(run.Envelope.Usage)
	streamIsTurnDelta := run.UsageIsTurnDelta
	streamDeniedDetails := slices.Clone(run.DeniedDetails)
	run.Envelope = Envelope{}
	run.UsageIsTurnDelta = false
	run.DeniedDetails = nil
	var fallbackID string
	var fallbackSteps stepUsageAccumulator
	var fallbackDenied deniedStepTracker
	var fallbackContext int64
	var sawEvent bool
	for _, line := range bytes.Split(run.Stdout, []byte("\n")) {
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
		sawEvent = true
		if ev.ConversationID != "" {
			fallbackID = ev.ConversationID
		}
		if ev.Event == "result" {
			run.Envelope, _ = unmarshalResult(line, ev)
			continue
		}
		if isTextDelta(ev) {
			continue
		}
		fallbackDenied.add(ev)
		if ev.Usage != nil {
			fallbackSteps.add(ev.StepIndex, *ev.Usage)
			if isStep {
				if ctxTok := max(ev.Usage.InputTokens, 0) + max(ev.Usage.CacheReadTokens, 0); ctxTok > 0 {
					fallbackContext = ctxTok
				}
			}
		}
	}
	if !sawEvent {
		_ = json.Unmarshal(run.Stdout, &run.Envelope)
	}
	if run.Envelope.ConversationID == "" && fallbackID != "" {
		run.Envelope.ConversationID = fallbackID
	}
	if run.ContextTokens <= 0 {
		run.ContextTokens = fallbackContext
	}
	failed := run.Stalled > 0 || run.TimedOut > 0 || run.ExitCode != 0 || run.Envelope.Status != "SUCCESS"
	if failed && run.Envelope.Usage == nil {
		if streamUsage != nil {
			run.Envelope.Usage = streamUsage
			run.UsageIsTurnDelta = streamIsTurnDelta
		} else if u, ok := fallbackSteps.snapshot(); ok {
			run.Envelope.Usage = u
			run.UsageIsTurnDelta = true
		}
	}
	if len(run.Envelope.StructuredOutput) > 0 {
		_ = json.Unmarshal(run.Envelope.StructuredOutput, &run.Report)
	}
	run.Denied = Denials(run.Stderr)
	if len(run.Denied) > 0 {
		if len(streamDeniedDetails) > 0 {
			run.DeniedDetails = streamDeniedDetails
		} else {
			run.DeniedDetails = fallbackDenied.details(run.Denied)
		}
	}
	return run
}

type inlineSettings struct {
	ToolPermission string            `json:"toolPermission,omitempty"`
	Permissions    inlinePermissions `json:"permissions"`
}

type inlinePermissions struct {
	Allow []string `json:"allow,omitempty"`
	Deny  []string `json:"deny,omitempty"`
}

// ReadOnlySettings returns inline --settings JSON that denies file writes,
// shell commands, and MCP tools for a read-only agy turn.
func ReadOnlySettings() string {
	b, _ := json.Marshal(inlineSettings{
		Permissions: inlinePermissions{
			Deny: []string{"write_file(*)", "command(*)", "mcp(*)"},
		},
	})
	return string(b)
}

// ReadOnlySettingsWithDirs returns inline --settings JSON for a read-only agy
// turn that also grants surgical read_file access to clean staged readOnlyDirs
// outside stateRoot and workRoot while denying writes to those directories.
func ReadOnlySettingsWithDirs(stateRoot, workRoot string, readOnlyDirs ...string) (string, error) {
	if len(readOnlyDirs) == 0 {
		return ReadOnlySettings(), nil
	}
	var states, works []string
	if strings.TrimSpace(stateRoot) != "" {
		state := filepath.Clean(stateRoot)
		if !filepath.IsAbs(state) || state == "/" || strings.ContainsAny(state, "()\r\n") {
			return "", fmt.Errorf("invalid state root %q", stateRoot)
		}
		states = resolveAlso(state)
	}
	if strings.TrimSpace(workRoot) != "" {
		work := filepath.Clean(workRoot)
		if !filepath.IsAbs(work) || work == "/" || strings.ContainsAny(work, "()\r\n") {
			return "", fmt.Errorf("invalid work root %q", workRoot)
		}
		works = resolveAlso(work)
	}
	allow, extraDeny, err := readOnlyDirRules(readOnlyDirs, states, works)
	if err != nil {
		return "", err
	}
	deny := append([]string{"write_file(*)", "command(*)", "mcp(*)"}, extraDeny...)
	b, _ := json.Marshal(inlineSettings{
		Permissions: inlinePermissions{
			Allow: allow,
			Deny:  deny,
		},
	})
	return string(b), nil
}

// HydratorReadScope configures optional read-only checkout and staged-context
// directories alongside state, work, and own roots for HydratorSettingsWithScope.
type HydratorReadScope struct {
	Checkout     string
	ReadOnlyDirs []string
	StateRoot    string
	WorkRoot     string
	OwnRoot      string
}

var hydratorSecretDenyRules = []string{
	"read_file(.env*)",
	"read_file(**/.env*)",
	"read_file(*.pem)",
	"read_file(**/*.pem)",
	"read_file(*.key)",
	"read_file(**/*.key)",
}

var hydratorStateSubdirs = []string{
	"copies",
	layout.LocksDir,
	"schemas",
	layout.LogsDir,
	layout.TableDir,
	"queue",
	"context",
}

// HydratorSettings returns inline --settings JSON for a headless context
// hydrator turn without filesystem access, setting toolPermission to
// request-review, allowing only exact mcp(<server>/<tool>) calls, and denying
// local file, command, and URL built-ins without adding mcp(*) to deny.
func HydratorSettings(allowedMCPTools []string) (string, error) {
	return HydratorSettingsWithScope(allowedMCPTools, HydratorReadScope{})
}

// HydratorSettingsWithScope returns inline --settings JSON for a headless
// context hydrator turn. When Checkout or ReadOnlyDirs is non-empty, it grants
// scoped read_file access to the read-only checkout and validated staged
// directories while keeping write_file(*), command(*), URL tools, secret-shaped
// filenames (.env*, *.pem, *.key), workRoot, ownRoot, and non-checkout state
// siblings denied (never denying stateRoot or stateRoot/plans wholesale when
// Checkout lives inside stateRoot/plans/... because Deny > Allow).
func HydratorSettingsWithScope(allowedMCPTools []string, scope HydratorReadScope) (string, error) {
	if len(allowedMCPTools) == 0 {
		return "", errors.New("hydrator settings require at least one allowed MCP tool")
	}
	seenAllow := make(map[string]bool, len(allowedMCPTools))
	allow := make([]string, 0, len(allowedMCPTools)+4)
	for i, raw := range allowedMCPTools {
		srv, tl, ok := ctxbundle.ParseMCPTool(raw)
		if !ok {
			return "", fmt.Errorf("invalid hydrator MCP tool at index %d (want exact server/tool)", i)
		}
		rule := "mcp(" + srv + "/" + tl + ")"
		if !seenAllow[rule] {
			seenAllow[rule] = true
			allow = append(allow, rule)
		}
	}
	slices.Sort(allow)

	hasCheckout := strings.TrimSpace(scope.Checkout) != ""
	if !hasCheckout && len(scope.ReadOnlyDirs) == 0 {
		b, _ := json.Marshal(inlineSettings{
			ToolPermission: "request-review",
			Permissions: inlinePermissions{
				Allow: allow,
				Deny: []string{
					"write_file(*)",
					"command(*)",
					"read_file(*)",
					"read_url(*)",
					"execute_url(*)",
					"download_url(*)",
				},
			},
		})
		return string(b), nil
	}

	cleanRoot := func(label, raw string) ([]string, error) {
		if strings.TrimSpace(raw) == "" {
			return nil, nil
		}
		cleaned := filepath.Clean(raw)
		if !filepath.IsAbs(cleaned) || cleaned == "/" || strings.ContainsAny(cleaned, "()\r\n") {
			return nil, fmt.Errorf("invalid %s %q", label, raw)
		}
		return resolveAlso(cleaned), nil
	}
	states, err := cleanRoot("state root", scope.StateRoot)
	if err != nil {
		return "", err
	}
	works, err := cleanRoot("work root", scope.WorkRoot)
	if err != nil {
		return "", err
	}
	owns, err := cleanRoot("own root", scope.OwnRoot)
	if err != nil {
		return "", err
	}
	var checkouts []string
	if hasCheckout {
		checkouts, err = cleanRoot("checkout", scope.Checkout)
		if err != nil {
			return "", err
		}
		for _, co := range checkouts {
			if overlapsAny(co, works) {
				return "", fmt.Errorf("hydrator checkout %q overlaps work root", scope.Checkout)
			}
			if overlapsAny(co, owns) {
				return "", fmt.Errorf("hydrator checkout %q overlaps own root", scope.Checkout)
			}
			for _, st := range states {
				if co == st || co == filepath.Join(st, layout.PlansDir) {
					return "", fmt.Errorf("hydrator checkout %q must sit strictly below state plans dir", scope.Checkout)
				}
			}
		}
	}

	protectedRoots := append(append([]string(nil), works...), owns...)
	roAllow, roDeny, err := readOnlyDirRules(scope.ReadOnlyDirs, states, protectedRoots)
	if err != nil {
		return "", err
	}
	for _, co := range checkouts {
		rule := "read_file(" + co + ")"
		if !seenAllow[rule] {
			seenAllow[rule] = true
			allow = append(allow, rule)
		}
	}
	for _, r := range roAllow {
		if !seenAllow[r] {
			seenAllow[r] = true
			allow = append(allow, r)
		}
	}

	deny := []string{
		"write_file(*)",
		"command(*)",
		"read_url(*)",
		"execute_url(*)",
		"download_url(*)",
	}
	seenDeny := make(map[string]bool, len(deny)+len(hydratorSecretDenyRules)+len(roDeny)+16)
	for _, r := range deny {
		seenDeny[r] = true
	}
	addDeny := func(rule string) {
		if !seenDeny[rule] {
			seenDeny[rule] = true
			deny = append(deny, rule)
		}
	}
	allowedReadTargets := append([]string(nil), checkouts...)
	for _, rawDir := range scope.ReadOnlyDirs {
		allowedReadTargets = append(allowedReadTargets, resolveAlso(filepath.Clean(rawDir))...)
	}
	addDenyPath := func(p string) {
		p = filepath.Clean(p)
		if !filepath.IsAbs(p) || p == "/" || strings.ContainsAny(p, "()\r\n") {
			return
		}
		for _, target := range allowedReadTargets {
			if hasPathPrefix(target, p) {
				return
			}
		}
		addDeny("read_file(" + p + ")")
	}
	for _, r := range hydratorSecretDenyRules {
		addDeny(r)
	}
	for _, w := range works {
		addDenyPath(w)
	}
	for _, o := range owns {
		addDenyPath(o)
	}
	for _, st := range states {
		if !overlapsAny(st, checkouts) {
			addDenyPath(st)
			continue
		}
		for _, sub := range hydratorStateSubdirs {
			addDenyPath(filepath.Join(st, sub))
		}
		for _, co := range checkouts {
			if !hasPathPrefix(co, st) {
				continue
			}
			denyStateSiblings(st, co, addDenyPath)
		}
	}
	for _, r := range roDeny {
		addDeny(r)
	}
	b, _ := json.Marshal(inlineSettings{
		ToolPermission: "request-review",
		Permissions: inlinePermissions{
			Allow: allow,
			Deny:  deny,
		},
	})
	return string(b), nil
}

func denyStateSiblings(stateRoot, checkout string, addDenyPath func(string)) {
	rel, err := filepath.Rel(stateRoot, checkout)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return
	}
	parts := strings.Split(rel, string(filepath.Separator))
	cur := stateRoot
	for i := range len(parts) {
		entries, rerr := os.ReadDir(cur)
		if rerr == nil {
			for _, ent := range entries {
				child := filepath.Join(cur, ent.Name())
				if !hasPathPrefix(checkout, child) {
					addDenyPath(child)
				}
			}
		}
		// Explicitly deny the sibling git dir alongside work/ inside plan-* dirs
		// even if git has not been created yet or the directory listing was empty.
		if i == 1 && parts[0] == layout.PlansDir {
			planDir := filepath.Join(cur, parts[1])
			addDenyPath(filepath.Join(planDir, "git"))
		}
		cur = filepath.Join(cur, parts[i])
	}
}

const (
	// dotPathSeg allows dot-prefixed segments like .gitignore, .github,
	// .agents, and .coderabbit.yaml while rejecting ".", "..", and any
	// case-insensitive ".git" (or ".git.") segment that could target the
	// checkout's .git gitfile.
	dotPathSeg  = `\.([A-FH-Za-fh-z0-9_][A-Za-z0-9_.-]*|[gG]([A-HJ-Za-hj-z0-9_.-][A-Za-z0-9_.-]*)?|[gG][iI]([A-SU-Za-su-z0-9_.-][A-Za-z0-9_.-]*)?|[gG][iI][tT][A-Za-z0-9_-][A-Za-z0-9_.-]*)`
	relPathSeg  = `([A-Za-z0-9_][A-Za-z0-9_.-]*|` + dotPathSeg + `)`
	relPathExpr = relPathSeg + `(/` + relPathSeg + `)*/?`

	// grep pattern forms use RE2- and ECMAScript-compatible printable-ASCII
	// character classes (no control chars, NUL, or newlines).
	// Single-quoted patterns exclude only '\'' (0x27).
	// Double-quoted patterns exclude '!' (0x21), '"' (0x22), '$' (0x24),
	// '\\' (0x5c), and '`' (0x60) so the shell performs zero expansion or escaping.
	// Without "--", quoted patterns forbid leading '-' (0x2d) so shell quote
	// stripping cannot smuggle grep options such as '-f', '-R', or '--file=...'.
	grepUnquoted = `[A-Za-z0-9_./:@][A-Za-z0-9_./:@-]*`
	grepSQChar   = `[\x20-\x26\x28-\x7e]`
	grepSQFirst  = `[\x20-\x26\x28-\x2c\x2e-\x7e]`
	grepDQChar   = `[\x20\x23\x25-\x5b\x5d-\x5f\x61-\x7e]`
	grepDQFirst  = `[\x20\x23\x25-\x2c\x2e-\x5b\x5d-\x5f\x61-\x7e]`
	grepPattern  = `(` + grepUnquoted + `|'` + grepSQFirst + grepSQChar + `*'|"` + grepDQFirst + grepDQChar + `*"|-- (` + grepUnquoted + `|'` + grepSQChar + `+'|"` + grepDQChar + `+"))`
)

// TreeCommandRules returns session-scoped command(regex:...) allow rules
// permitting read-only repo navigation/search (ls, find, grep) and tree edits
// (mkdir, mv, and non-interactive rm -f, -rf, or -fr) on clean repo-relative
// paths inside the active checkout, rejecting leading slashes, "..", ".git"
// segments, flag-prefixed paths or unguarded patterns, symlink-dereferencing
// flags (-L, -H, grep -R), globs, quotes outside grep patterns, and shell
// metacharacters. On grep, -E and -- are permitted alongside single-quoted
// printable-ASCII patterns (excluding ') and safe double-quoted patterns
// (excluding ", $, `, \, and !), with leading '-' inside quoted patterns
// allowed only after --. Requiring -f on rm and at least one path operand on
// grep prevents interactive or stdin-reading hangs in headless mode. Headless
// agy runs under --sandbox with ln and git denied and exebox Seatbelt scoping
// writes to the resolved real checkout path (<workRoot>/slot-<slot>/<task-id>),
// while internal/run verifies checkouts against escaping symlinks before and
// after every turn.
func TreeCommandRules() []string {
	return []string{
		"command(regex:^ls( -[1alFR]+)*( (\\.|" + relPathExpr + "))*$)",
		"command(regex:^find (\\.|" + relPathExpr + ")( (\\.|" + relPathExpr + "))*( -(maxdepth|mindepth) [0-9]+| -type [fd]| -name " + relPathSeg + ")*$)",
		"command(regex:^grep( -[rnliEFwc]+)+ " + grepPattern + "( (\\.|" + relPathExpr + "))+$)",
		"command(regex:^mkdir (-p )?" + relPathExpr + "( " + relPathExpr + ")*$)",
		"command(regex:^mv (-f )?" + relPathExpr + "( " + relPathExpr + ")+$)",
		"command(regex:^rm -(f|rf|fr) " + relPathExpr + "( " + relPathExpr + ")*$)",
	}
}

// SlotSettings returns inline --settings JSON for a sandboxed (--sandbox)
// worker slot's agy turn, scoping writes to its task checkout directory
// <workRoot>/slot-<slot>/<lower(taskID)> (or <workRoot>/slot-<slot> when
// taskID is empty), including repo-relative TreeCommandRules (ls, find, grep,
// mkdir, mv, and rm -f|-rf|-fr),
// while denying MCP tools, sibling slots, and the state root. Path targets
// omit trailing slashes so agy's exebox Seatbelt sandbox mounts the active
// checkout read-write even when workRoot sits under a dot-directory such as
// ~/.agy-sdlc/work. Any worker-staged readOnlyDirs outside the checkout are
// granted scoped read_file(<dir>) access and denied write_file(<dir>) while
// host-wide reads stay closed.
func SlotSettings(workRoot, stateRoot, taskID string, slot, maxSlots int, readOnlyDirs ...string) (string, error) {
	return SlotSettingsForMode(true, workRoot, stateRoot, taskID, slot, maxSlots, readOnlyDirs...)
}

// SlotSettingsForMode returns inline --settings JSON for a worker slot's agy
// turn. When sandbox is false (--sandbox=false, where exebox Seatbelt is not
// active), TreeCommandRules (ls, find, grep, mkdir, mv, rm) are omitted so
// shell commands cannot follow relocated symlinks outside the checkout without
// kernel confinement.
func SlotSettingsForMode(sandbox bool, workRoot, stateRoot, taskID string, slot, maxSlots int, readOnlyDirs ...string) (string, error) {
	work := filepath.Clean(workRoot)
	state := filepath.Clean(stateRoot)
	if !filepath.IsAbs(work) || work == "/" || strings.ContainsAny(work, "()\r\n") {
		return "", fmt.Errorf("invalid work root %q", workRoot)
	}
	if !filepath.IsAbs(state) || state == "/" || strings.ContainsAny(state, "()\r\n") {
		return "", fmt.Errorf("invalid state root %q", stateRoot)
	}
	if taskID != "" && !task.ValidID(taskID) {
		return "", fmt.Errorf("invalid task id %q", taskID)
	}
	if maxSlots < 1 || slot < 1 || slot > maxSlots {
		return "", fmt.Errorf("slot %d out of range 1..%d", slot, maxSlots)
	}
	own := filepath.Join(work, fmt.Sprintf("slot-%d", slot))
	writeTarget := own
	if taskID != "" {
		writeTarget = filepath.Join(own, strings.ToLower(taskID))
	}
	var treeRules []string
	if sandbox {
		treeRules = TreeCommandRules()
	}
	allow := make([]string, 0, 1+len(treeRules)+2*len(readOnlyDirs))
	allow = append(allow, "write_file("+writeTarget+")")
	seenAllow := map[string]bool{allow[0]: true}
	for _, r := range treeRules {
		seenAllow[r] = true
		allow = append(allow, r)
	}
	deny := make([]string, 0, 1+2*(maxSlots-1)+2*len(readOnlyDirs)+2)
	deny = append(deny, "mcp(*)")
	seenDeny := map[string]bool{"mcp(*)": true}
	for j := 1; j <= maxSlots; j++ {
		if j == slot {
			continue
		}
		sibling := filepath.Join(work, fmt.Sprintf("slot-%d", j))
		deny = append(deny, "write_file("+sibling+")", "read_file("+sibling+")")
	}
	states := resolveAlso(state)
	works := resolveAlso(work)
	roAllow, roDeny, err := readOnlyDirRules(readOnlyDirs, states, works)
	if err != nil {
		return "", err
	}
	for _, r := range roAllow {
		if !seenAllow[r] {
			seenAllow[r] = true
			allow = append(allow, r)
		}
	}
	for _, r := range roDeny {
		if !seenDeny[r] {
			seenDeny[r] = true
			deny = append(deny, r)
		}
	}
	deny = append(deny, "read_file("+filepath.Join(state, layout.PlansDir)+")", "write_file("+state+")")
	b, _ := json.Marshal(inlineSettings{
		Permissions: inlinePermissions{
			Allow: allow,
			Deny:  deny,
		},
	})
	return string(b), nil
}

func readOnlyDirRules(readOnlyDirs, states, works []string) (allow, deny []string, err error) {
	seenAllow := map[string]bool{}
	seenDeny := map[string]bool{}
	for _, rawDir := range readOnlyDirs {
		cleaned := filepath.Clean(rawDir)
		if rawDir == "" || !filepath.IsAbs(cleaned) {
			return nil, nil, fmt.Errorf("invalid read-only dir %q", rawDir)
		}
		for _, dir := range resolveAlso(cleaned) {
			if dir == "/" || strings.ContainsAny(dir, "()\r\n") {
				return nil, nil, fmt.Errorf("invalid read-only dir %q", rawDir)
			}
			if overlapsAny(dir, states) {
				return nil, nil, fmt.Errorf("read-only dir %q overlaps state root", rawDir)
			}
			if overlapsAny(dir, works) {
				return nil, nil, fmt.Errorf("read-only dir %q overlaps work root", rawDir)
			}
			allowRule := "read_file(" + dir + ")"
			if !seenAllow[allowRule] {
				seenAllow[allowRule] = true
				allow = append(allow, allowRule)
			}
			denyRule := "write_file(" + dir + ")"
			if !seenDeny[denyRule] {
				seenDeny[denyRule] = true
				deny = append(deny, denyRule)
			}
		}
	}
	return allow, deny, nil
}

func resolveAlso(dir string) []string {
	out := []string{dir}
	if resolved, err := filepath.EvalSymlinks(dir); err == nil && resolved != dir {
		out = append(out, resolved)
	}
	for _, p := range out {
		if alias := tmpAlias(p); alias != "" && !slices.Contains(out, alias) {
			out = append(out, alias)
		}
	}
	return out
}

func tmpAlias(dir string) string {
	switch {
	case dir == "/tmp" || strings.HasPrefix(dir, "/tmp/"):
		return "/private" + dir
	case dir == "/private/tmp" || strings.HasPrefix(dir, "/private/tmp/"):
		return strings.TrimPrefix(dir, "/private")
	default:
		return ""
	}
}

func overlapsAny(dir string, targets []string) bool {
	for _, target := range targets {
		if hasPathPrefix(dir, target) || hasPathPrefix(target, dir) {
			return true
		}
	}
	return false
}

func hasPathPrefix(p, prefix string) bool {
	return p == prefix || strings.HasPrefix(p, prefix+string(filepath.Separator))
}

// maxRetainedStdout caps non-result stdout bytes kept in Run.Stdout so a
// chatty stream cannot grow without bound. The terminal result line is always
// kept in full.
const maxRetainedStdout = 1 << 20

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

type streamState struct {
	mu                    sync.Mutex
	started               time.Time
	workDir               string
	evalDir               string
	steps                 io.Writer
	onProgress            func(TurnProgress)
	limit                 int
	activity              chan struct{}
	pending               []byte
	progress              []TurnProgress
	retained              bytes.Buffer
	stderr                bytes.Buffer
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
		started:  started,
		steps:    steps,
		limit:    limit,
		activity: make(chan struct{}, 1),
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
	s.stderr.Write(p)
	s.mu.Unlock()
	s.ping()
}

func (s *streamState) writeStdout(p []byte) {
	s.mu.Lock()
	s.pending = append(s.pending, p...)
	sawLine := false
	for {
		idx := bytes.IndexByte(s.pending, '\n')
		if idx < 0 {
			break
		}
		line := s.pending[:idx+1]
		s.pending = s.pending[idx+1:]
		s.handleLine(line)
		sawLine = true
	}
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
		s.retained.Write(trimmed)
		s.retained.WriteByte('\n')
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
	if len(s.pending) > 0 {
		s.handleLine(s.pending)
		s.pending = nil
	}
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
	stderr := s.stderr.String()
	run := Run{
		Envelope:         Envelope{Usage: usage},
		Stdout:           s.retained.Bytes(),
		Stderr:           stderr,
		Stalled:          s.stalled,
		TimedOut:         s.timedOut,
		DeniedDetails:    s.deniedSteps.details(Denials(stderr)),
		ContextTokens:    s.lastStepContextTokens,
		UsageIsTurnDelta: usageIsTurnDelta,
	}
	s.mu.Unlock()
	s.emitProgress(pending)
	return run, sawStep
}

func (s *streamState) writeStep(ev streamEvent) {
	elapsed := fmtElapsed(time.Since(s.started))
	if ev.Event == "init" {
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
		return
	}
	kind := stepKind(ev)
	target := stepTarget(ev, s.workDir, s.evalDir)
	normState := normalizedState(firstNonEmpty(ev.State, ev.Status))
	dur := stepDuration(ev)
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
	if suffix := formatStepSuffix(normState, dur); suffix != "" {
		parts = append(parts, suffix)
	}
	desc := strings.Join(parts, " ")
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

func cloneUsage(u *Usage) *Usage {
	if u == nil {
		return nil
	}
	cloned := *u
	return &cloned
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

const withheldBreadcrumb = "[credential withheld]"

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

const (
	maxDeniedDetails     = 4
	maxDeniedDetailRunes = 240
)

type deniedToolArgs struct {
	CommandLine string `json:"CommandLine"`
	LowerCmdLn  string `json:"command_line"`
	Command     string `json:"Command"`
	LowerCmd    string `json:"command"`
	ServerName  string `json:"ServerName"`
	LowerServer string `json:"server_name"`
	ToolName    string `json:"ToolName"`
	LowerTool   string `json:"tool_name"`
	toolMeta
}

type trackedToolStep struct {
	tool      string
	detail    string
	hasTarget bool
	state     string
}

type deniedStepTracker struct {
	steps   []trackedToolStep
	byIndex map[int]int
}

func (t *deniedStepTracker) add(ev streamEvent) {
	state := normalizedState(firstNonEmpty(ev.State, ev.Status))
	tool, detail, hasTarget := stepDeniedDetail(ev)
	if ev.StepIndex != nil {
		idx := *ev.StepIndex
		if pos, ok := t.byIndex[idx]; ok {
			if state != "" {
				t.steps[pos].state = state
			}
			if tool != "" {
				t.steps[pos].tool = tool
			}
			if detail != "" && (hasTarget || !t.steps[pos].hasTarget) {
				t.steps[pos].detail = detail
				t.steps[pos].hasTarget = hasTarget
			}
			return
		}
		if tool == "" {
			return
		}
		if t.byIndex == nil {
			t.byIndex = map[int]int{}
		}
		t.byIndex[idx] = len(t.steps)
		t.steps = append(t.steps, trackedToolStep{tool: tool, detail: detail, hasTarget: hasTarget, state: state})
		return
	}
	if tool == "" {
		return
	}
	t.steps = append(t.steps, trackedToolStep{tool: tool, detail: detail, hasTarget: hasTarget, state: state})
}

func (t *deniedStepTracker) details(denied []string) []string {
	if len(denied) == 0 {
		return nil
	}
	if out := t.selectDetails(maxDeniedDetails, func(st trackedToolStep) bool { return st.state != "done" && toolMatchesDenied(st.tool, denied) }); len(out) > 0 {
		return out
	}
	if out := t.selectDetails(maxDeniedDetails, func(st trackedToolStep) bool { return st.state != "done" }); len(out) > 0 {
		return out
	}
	return t.selectDetails(1, func(st trackedToolStep) bool { return toolMatchesDenied(st.tool, denied) })
}

func (t *deniedStepTracker) selectDetails(limit int, match func(trackedToolStep) bool) []string {
	var out []string
	for i := len(t.steps) - 1; i >= 0 && len(out) < limit; i-- {
		st := t.steps[i]
		if !match(st) || st.detail == "" || slices.Contains(out, st.detail) {
			continue
		}
		out = append(out, st.detail)
	}
	slices.Reverse(out)
	return out
}

func stepDeniedDetail(ev streamEvent) (string, string, bool) {
	tool := ev.ToolName
	if tool == "" && len(ev.ToolCalls) > 0 {
		tool = ev.ToolCalls[0].Name
	}
	if tool == "" {
		return "", "", false
	}
	rawArgs := ev.ToolArgs
	if len(rawArgs) == 0 && ev.ToolInfo != nil {
		rawArgs = ev.ToolInfo.Parameters
	}
	if len(rawArgs) == 0 && len(ev.ToolCalls) > 0 {
		rawArgs = ev.ToolCalls[0].Args
	}
	var args deniedToolArgs
	if len(rawArgs) > 0 {
		_ = json.Unmarshal(rawArgs, &args)
	}
	target := firstNonEmpty(args.CommandLine, args.LowerCmdLn, args.Command, args.LowerCmd)
	if target == "" {
		if srv := firstNonEmpty(args.ServerName, args.LowerServer); srv != "" {
			target = srv
			if tn := firstNonEmpty(args.ToolName, args.LowerTool); tn != "" {
				target += "/" + tn
			}
		}
	}
	if target == "" {
		target = firstNonEmpty(
			ev.FilePath, ev.Path,
			args.FilePath, args.LowerFile, args.Path, args.LowerPath,
			args.Query, args.LowerQuery, args.Pattern, args.LowerPat,
			ev.Summary, args.ToolSummary, args.Summary,
		)
	}
	raw := tool
	if target != "" {
		raw = tool + ": " + target
	}
	return tool, cleanLabel(raw, maxDeniedDetailRunes), target != ""
}

func toolMatchesDenied(tool string, denied []string) bool {
	tl := strings.ToLower(tool)
	for _, d := range denied {
		dl := strings.ToLower(d)
		if dl == tl || (dl == "command" && tl == "run_command") || (dl == "write_file" && tl == "edit_file") || (dl == "mcp" && strings.Contains(tl, "mcp")) {
			return true
		}
	}
	return false
}

var deniedPermission = regexp.MustCompile(`required the "([^"]+)" permission`)

// Denials lists what agy auto-denied, as reported on stderr.
func Denials(stderr string) []string {
	var out []string
	for _, line := range strings.Split(stderr, "\n") {
		if !strings.Contains(line, "denied") {
			continue
		}
		if m := deniedPermission.FindStringSubmatch(line); m != nil {
			out = append(out, m[1])
		} else {
			out = append(out, strings.TrimSpace(line))
		}
	}
	return out
}
