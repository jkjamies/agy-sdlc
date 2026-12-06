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
	Runtime          string // runtime label for diagnostics (e.g. "agy", "adk"); defaults to "agy" when empty
	Envelope         Envelope
	Report           Report
	Stdout           []byte
	Stderr           string
	ExitCode         int
	Stalled          time.Duration // non-zero when killed after this much inactivity
	TimedOut         time.Duration // non-zero when killed at this wall-clock ceiling
	Incomplete       bool          // true when the turn stopped early (e.g. step cap or transient API error) and can continue
	IncompleteReason string        // human-readable reason when Incomplete is true
	NonRetryable     bool          // true when the turn failed with a permanent error (e.g. HTTP 400/401/403/404) that must not trigger in-round continuations
	Denied           []string      // permissions auto-denied, from stderr
	DeniedDetails    []string      // bounded, scrubbed tool/command details from aborted step_update events when Denied is non-empty
	ContextTokens    int64         // latest active single-step context window (input + cache_read) from step_update
	UsageIsTurnDelta bool          // true when Envelope.Usage is this turn's delta rather than a cumulative conversation total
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
	ReadOnlyDirs []string
	// CheckSandbox wraps an agent-run check command inside the slot's Seatbelt
	// sandbox when Config.SandboxChecks is enabled; nil otherwise.
	CheckSandbox func(argv []string) ([]string, error)
}

// Model returns the configured model name for s, preferring the task's budget
// model, then the repo config's model, then task.DefaultModel.
func (s AgentSpec) Model() string {
	return s.ModelWithDefault(task.DefaultModel)
}

// ModelWithDefault returns the configured model name for s, preferring the
// task's budget model, then the repo config's model, then fallback (or
// task.DefaultModel when fallback is empty).
func (s AgentSpec) ModelWithDefault(fallback string) string {
	if s.Task.Budget.Model != "" {
		return s.Task.Budget.Model
	}
	if s.Config.Model != "" {
		return s.Config.Model
	}
	if fallback != "" {
		return fallback
	}
	return task.DefaultModel
}

// Agent runs coding turns against a checkout and resolves the model it runs on.
type Agent interface {
	RunTurn(ctx context.Context, dir, prompt, conversationID string, opts TurnOpts) (Run, error)
	Resolve(ctx context.Context, dir string) (Model, error)
}

// PromptScope carries runtime-specific prompt text for a coding agent's tool
// and command scope, read/tool discipline rules, and report submission
// instructions. Any empty field falls back to the turn package's default text.
type PromptScope struct {
	CommandScope     string
	ToolRules        string
	ReadDiscipline   string
	ReportFooter     string
	ResolveFooter    string
	SyncFooter       string
	Continuation     string
	UnsandboxedShell bool
}

// PromptScopeProvider is optionally implemented by an Agent to supply
// runtime-specific prompt sections without runtime conditionals in turn.
type PromptScopeProvider interface {
	PromptScope(cfg repoconfig.Config) PromptScope
}

// ModelLister lists the models an agent runtime can execute.
type ModelLister interface {
	Models(ctx context.Context, dir string) ([]Model, error)
}

// Factory constructs an Agent for a worker slot from spec.
type Factory func(spec AgentSpec) (Agent, error)

// PlanSchemaKind identifies which structured response schema a read-only
// planner turn produces.
type PlanSchemaKind string

// Supported read-only planner schema kinds.
const (
	PlanSchemaRoute      PlanSchemaKind = "route"
	PlanSchemaTriage     PlanSchemaKind = "triage"
	PlanSchemaPlan       PlanSchemaKind = "plan"
	PlanSchemaTriagePlan PlanSchemaKind = "triage_plan"
)

// PlanTurnRequest configures one read-only planner turn executed by an agent
// runtime against a repository checkout.
type PlanTurnRequest struct {
	Dir              string
	StateRoot        string
	WorkRoot         string
	ContextDir       string
	InstructionFiles []string // resolved repository instruction file paths relative to Dir to preload on Turn 0 when supported by the runtime
	SchemaKind       PlanSchemaKind
	SchemaJSON       string
	AllowedRepos     []string
	Prompt           string
	Model            string
	Timeout          time.Duration
	Steps            io.Writer
	OnProgress       func(TurnProgress)
}

// PlanPromptGuidance carries runtime-specific prompt sections for read-only
// planner turns so each runtime describes its own tools and structured output
// mechanism (such as JSON schema output or submit_* completion tools).
type PlanPromptGuidance struct {
	ToolRules      string
	ReadDiscipline string
	Submit         string
	Reminder       string
}

// PlanGuidanceProvider is optionally implemented by a planner turn runner to
// supply runtime-specific prompt guidance for each planner schema kind.
type PlanGuidanceProvider interface {
	PlanGuidance(kind PlanSchemaKind) PlanPromptGuidance
}

// MCPTurnRequest configures one isolated Layer 2b read-only MCP hydration turn
// executed by an agent runtime against an explicit server/tool allowlist.
type MCPTurnRequest struct {
	AllowedTools []string
	SchemaJSON   string
	Prompt       string
	Model        string
	Timeout      time.Duration
	MaxDuration  time.Duration
	Steps        io.Writer
	OnProgress   func(TurnProgress)
}

// MCPPromptGuidance carries runtime-specific prompt sections for Layer 2b MCP
// hydration turns so each runtime describes its own tool invocation and
// structured completion mechanism (such as raw JSON schema output or a
// submit_hydration tool).
type MCPPromptGuidance struct {
	ToolRules string
	Submit    string
}

// MCPGuidanceProvider is optionally implemented by an MCP hydration turn runner
// to supply runtime-specific prompt guidance.
type MCPGuidanceProvider interface {
	MCPGuidance() MCPPromptGuidance
}

// CheckStatus is how a readiness check came out.
type CheckStatus string

// The ways a readiness check comes out.
const (
	CheckOK   CheckStatus = "ok"   // works as it should
	CheckWarn CheckStatus = "warn" // works, but something is off
	CheckFail CheckStatus = "fail" // won't work until it is fixed
)

// CheckResult is one readiness check's outcome.
type CheckResult struct {
	Name   string      `json:"name"`
	Status CheckStatus `json:"status"`
	Detail string      `json:"detail"`
	Fix    string      `json:"fix,omitempty"`
}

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

func (r Run) runtimeLabel() string {
	if s := cleanErrorLabel(r.Runtime, 32); s != "" {
		return s
	}
	return "agy"
}

// Problem explains why a run cannot be trusted, or returns "" if it can.
func (r Run) Problem() string {
	label := r.runtimeLabel()
	switch {
	case r.Stalled > 0:
		return fmt.Sprintf("%s stalled for %s without output", label, r.Stalled)
	case r.TimedOut > 0:
		return fmt.Sprintf("%s exceeded %s max duration", label, r.TimedOut)
	case r.Incomplete:
		if reason := cleanErrorLabel(r.IncompleteReason, maxErrorDetailRunes); reason != "" {
			return fmt.Sprintf("%s turn incomplete: %s", label, reason)
		}
		if detail := r.Envelope.ErrorDetail(); detail != "" {
			return fmt.Sprintf("%s turn incomplete: %s", label, detail)
		}
		return fmt.Sprintf("%s turn incomplete", label)
	case r.ExitCode != 0:
		if detail := r.Envelope.ErrorDetail(); detail != "" {
			return fmt.Sprintf("%s exited %d: %s", label, r.ExitCode, detail)
		}
		return fmt.Sprintf("%s exited %d", label, r.ExitCode)
	case r.Envelope.Status != "SUCCESS":
		status := cleanErrorLabel(r.Envelope.Status, maxErrorDetailRunes)
		if detail := r.Envelope.ErrorDetail(); detail != "" {
			return fmt.Sprintf("%s status %q: %s", label, status, detail)
		}
		return fmt.Sprintf("%s status %q", label, status)
	case r.Envelope.ConversationID == "":
		// Without it a fix round would start a fresh conversation that never
		// saw the brief's rules.
		return label + " returned no conversation id"
	case len(r.Envelope.StructuredOutput) == 0 || string(r.Envelope.StructuredOutput) == "null":
		return label + " returned no structured output"
	case r.Report.Outcome != "done" && r.Report.Outcome != "blocked":
		return fmt.Sprintf("%s report has outcome %q", label, cleanErrorLabel(r.Report.Outcome, maxErrorDetailRunes))
	case r.Envelope.Usage == nil:
		// Without it the task's token budget couldn't be kept.
		return label + " reported no token usage"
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
