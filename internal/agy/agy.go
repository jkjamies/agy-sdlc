// Package agy runs the Antigravity CLI headless and decides whether a run
// can be trusted. Headless agy exits 0 even when it soft-denies a tool, and a
// SUCCESS envelope can arrive without structured output, so the exit code is
// never enough on its own.
package agy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/proc"
	"github.com/jkjamies/agy-sdlc/internal/task"
)

// Runner starts one headless agy turn.
type Runner struct {
	Bin        string // usually "agy"
	Model      string
	Timeout    time.Duration // passed to --print-timeout
	SchemaPath string        // passed to --json-schema
	Sandbox    bool
	Env        []string // added to a scrubbed environment
}

// Envelope is the JSON agy prints with --output-format json.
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
	// Threads answers each review thread, in resolve runs only.
	Threads []ThreadReport `json:"threads,omitempty"`
}

// ThreadReport is the agent's answer to one review thread: "fixed",
// "invalid" or "needs_person", and a note saying what the fix was, why the
// thread is invalid, or what a person must decide.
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
    "outcome": { "enum": ["done", "blocked"] },
    "summary": { "type": "string" },
    "files_changed": { "type": "array", "items": { "type": "string" } },
    "checks_run": { "type": "array", "items": { "type": "string" } },
    "open_questions": { "type": "array", "items": { "type": "string" } }
  }
}
`

// ResolveSchema is ReportSchema plus an answer to every review thread, for
// runs that fix a pull request's threads.
const ResolveSchema = `{
  "type": "object",
  "required": ["outcome", "summary", "files_changed", "checks_run", "threads"],
  "properties": {
    "outcome": { "enum": ["done", "blocked"] },
    "summary": { "type": "string" },
    "files_changed": { "type": "array", "items": { "type": "string" } },
    "checks_run": { "type": "array", "items": { "type": "string" } },
    "open_questions": { "type": "array", "items": { "type": "string" } },
    "threads": {
      "type": "array",
      "items": {
        "type": "object",
        "required": ["id", "verdict", "note"],
        "properties": {
          "id": { "type": "string" },
          "verdict": { "enum": ["fixed", "invalid", "needs_person"] },
          "note": { "type": "string" }
        }
      }
    }
  }
}
`

// Run is the outcome of one agy process.
type Run struct {
	Envelope Envelope
	Report   Report
	Stdout   []byte
	Stderr   string
	ExitCode int
	Denied   []string // permissions agy auto-denied, from stderr
}

// Problem explains why a run cannot be trusted, or returns "" if it can.
func (r Run) Problem() string {
	switch {
	case r.ExitCode != 0:
		return fmt.Sprintf("agy exited %d", r.ExitCode)
	case r.Envelope.Status != "SUCCESS":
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

// Run starts agy in dir. A non-empty conversationID resumes that conversation.
func (r Runner) Run(ctx context.Context, dir, prompt, conversationID string) (Run, error) {
	args := []string{
		"-p", prompt,
		"--output-format", "json",
		"--json-schema", r.SchemaPath,
		"--print-timeout", r.Timeout.String(),
	}
	if r.Model != "" {
		args = append(args, "--model", r.Model)
	}
	if r.Sandbox {
		args = append(args, "--sandbox")
	}
	if conversationID != "" {
		args = append(args, "--conversation", conversationID)
	}
	// Give the process a little longer than its own print timeout, so agy
	// reports the timeout itself instead of being killed mid-write.
	ctx, cancel := context.WithTimeout(ctx, r.Timeout+2*time.Minute)
	defer cancel()

	cmd := exec.CommandContext(ctx, r.Bin, args...)
	cmd.Dir = dir
	cmd.Env = proc.CleanEnv(r.Env...)
	// The group is killed only on timeout: after a normal exit agy may still
	// be replacing its own binary in the background, which must not be cut off.
	proc.Group(cmd, 10*time.Second)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()

	run := Run{Stdout: stdout.Bytes(), Stderr: stderr.String()}
	var exitErr *exec.ExitError
	switch {
	case errors.As(err, &exitErr):
		run.ExitCode = exitErr.ExitCode()
	case err != nil:
		return run, fmt.Errorf("start agy: %w", err)
	}
	return Parse(run), nil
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

// Parse fills in the envelope, report and denials from raw output.
func Parse(run Run) Run {
	_ = json.Unmarshal(run.Stdout, &run.Envelope)
	if len(run.Envelope.StructuredOutput) > 0 {
		_ = json.Unmarshal(run.Envelope.StructuredOutput, &run.Report)
	}
	run.Denied = Denials(run.Stderr)
	return run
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
