// Package agentrt defines the backend-neutral agent-turn contract, report
// schemas, and worker factory interfaces shared by coding-agent runtimes.
// It trusts nothing an agent reports: callers verify the working tree after
// every turn.
package agentrt

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

// Envelope is the final JSON summary an agent runtime emits for a turn.
type Envelope struct {
	ConversationID   string          `json:"conversation_id"`
	Status           string          `json:"status"`
	Response         string          `json:"response"`
	Error            json.RawMessage `json:"error"`
	DurationSeconds  float64         `json:"duration_seconds"`
	NumTurns         int             `json:"num_turns"`
	StructuredOutput json.RawMessage `json:"structured_output"`
	// Usage is nil when the agent reported none. The task's token budget needs
	// it, so a run without it isn't trusted.
	Usage *Usage `json:"usage"`
}

// Usage is what a run used, as the agent reports it. TotalTokens is input plus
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

// Model is a model as the agent runtime resolves the name it is given, as
// gemini-3.8-flash resolves to gemini-3.8-flash-high.
type Model struct {
	ID     string `json:"id"`
	Label  string `json:"label"`  // as reported, such as "Gemini 3.8 Flash (High)"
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

// ReportSchema is the JSON Schema for Report, and the two must change together.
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

// Run is the outcome of one agent turn.
type Run struct {
	Envelope         Envelope
	Report           Report
	Stdout           []byte
	Stderr           string
	ExitCode         int
	Stalled          time.Duration // non-zero when killed after this much inactivity
	TimedOut         time.Duration // non-zero when killed at this wall-clock ceiling
	Denied           []string      // permissions auto-denied, from stderr
	DeniedDetails    []string      // bounded, scrubbed tool/command details from aborted step_update events when Denied is non-empty
	ContextTokens    int64         // latest active single-step context window (input + cache_read) from step_update
	UsageIsTurnDelta bool          // true when Envelope.Usage came from accumulated step_update fallback
}

// TurnProgress reports one live step or token update during an agent turn.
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

// TurnOpts configures one agent turn beyond the adapter's defaults.
type TurnOpts struct {
	MaxDuration time.Duration
	Steps       io.Writer
	OnProgress  func(TurnProgress)
}

// AgentSpec carries the worker-slot parameters needed to construct a coding
// agent for one task execution.
type AgentSpec struct {
	Task         task.Task
	Config       repoconfig.Config
	Layout       layout.Layout
	Slot         int
	Slots        int
	Sandbox      bool
	ReadOnlyDirs []string
	SchemaPath   string
}

// Model returns the configured model name for s, preferring the task's budget
// model, then the repo config's model, then task.DefaultModel.
func (s AgentSpec) Model() string {
	if s.Task.Budget.Model != "" {
		return s.Task.Budget.Model
	}
	if s.Config.Model != "" {
		return s.Config.Model
	}
	return task.DefaultModel
}

// Agent runs coding turns against a checkout and resolves the model it runs on.
type Agent interface {
	Run(ctx context.Context, dir, prompt, conversationID string) (Run, error)
	Resolve(ctx context.Context, dir string) (Model, error)
}

// TurnAgent is implemented by Agent adapters that stream live step breadcrumbs
// and accept a per-turn wall-clock ceiling.
type TurnAgent interface {
	RunTurn(ctx context.Context, dir, prompt, conversationID string, maxDuration time.Duration, steps io.Writer) (Run, error)
}

// TurnOptsAgent is implemented by Agent adapters that accept RunTurnOpts with
// live step and token progress callbacks.
type TurnOptsAgent interface {
	RunTurnOpts(ctx context.Context, dir, prompt, conversationID string, opts TurnOpts) (Run, error)
}

// ModelLister lists the models an agent runtime can execute.
type ModelLister interface {
	Models(ctx context.Context, dir string) ([]Model, error)
}

// Factory constructs an Agent for a worker slot from spec.
type Factory func(spec AgentSpec) (Agent, error)

const (
	maxErrorDetailRunes = 160
	withheldText        = "[credential withheld]"
)

// ErrorDetail returns a single-line, scrubbed summary of Error, or "" if
// Error contains no message.
func (e Envelope) ErrorDetail() string {
	msg := RawErrorMessage(e.Error)
	if strings.TrimSpace(msg) == "" {
		return ""
	}
	return cleanErrorLabel(msg, maxErrorDetailRunes)
}

// RawErrorMessage extracts the raw string or object message from an Envelope
// error field, or "" when absent or unrecognized.
func RawErrorMessage(raw json.RawMessage) string {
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

// ParseReport decodes a structured-output JSON payload into a Report.
func ParseReport(raw json.RawMessage) (Report, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return Report{}, nil
	}
	var rep Report
	if err := json.Unmarshal(trimmed, &rep); err != nil {
		return Report{}, err
	}
	return rep, nil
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
		status := cleanErrorLabel(r.Envelope.Status, maxErrorDetailRunes)
		if detail := r.Envelope.ErrorDetail(); detail != "" {
			return fmt.Sprintf("agy status %q: %s", status, detail)
		}
		return fmt.Sprintf("agy status %q", status)
	case r.Envelope.ConversationID == "":
		// Without it a fix round would start a fresh conversation that never
		// saw the brief's rules.
		return "agy returned no conversation id"
	case len(r.Envelope.StructuredOutput) == 0 || string(r.Envelope.StructuredOutput) == "null":
		return "agy returned no structured output"
	case r.Report.Outcome != "done" && r.Report.Outcome != "blocked":
		return fmt.Sprintf("agy report has outcome %q", cleanErrorLabel(r.Report.Outcome, maxErrorDetailRunes))
	case r.Envelope.Usage == nil:
		// Without it the task's token budget couldn't be kept.
		return "agy reported no token usage"
	}
	return ""
}

func cleanErrorLabel(s string, limit int) string {
	if len(secretscan.Found(s)) > 0 {
		return withheldText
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
