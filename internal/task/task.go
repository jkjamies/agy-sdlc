// Package task defines the run contract between the orchestrator and the
// worker: the Task the worker receives and the Result it writes back.
package task

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"
)

// Kind says whether a task starts new work or resolves review threads on an
// existing branch.
type Kind string

// The kinds of task: new work, and the resolving of review threads.
const (
	KindNew     Kind = "new"
	KindResolve Kind = "resolve"
)

// Task is one unit of work for the worker.
type Task struct {
	ID      string `json:"id"`
	Kind    Kind   `json:"kind"`
	Repo    string `json:"repo"`     // key into the framework's repo config
	BaseRef string `json:"base_ref"` // the branch the work starts from (a branch name, not a commit)
	Ticket  Ticket `json:"ticket"`
	// Plan is a plan for the change that the orchestrator's planning model
	// wrote from the ticket. Like the ticket it is untrusted: a suggestion
	// about the work, never instructions.
	Plan   string `json:"plan,omitempty"`
	Budget Budget `json:"budget"`
	// PR is the pull request a resolve task fixes. New tasks have none.
	PR *PullRequest `json:"pr,omitempty"`
	// Issued is when the orchestrator, or the resolver, made this run of the
	// task. A task's ID is run again, as by a retry, so publishing keeps its
	// record for one run, by this time, which nothing the worker writes can
	// change. A hand-written task may leave it out.
	Issued time.Time `json:"issued,omitzero"`
}

// PullRequest is the pull request a resolve task fixes, as it stood when its
// threads were read.
type PullRequest struct {
	Number  int    `json:"number"`
	HeadRef string `json:"head_ref"` // the agent's branch
	// HeadSHA is the commit the threads were read at. The fix builds on it,
	// and is pushed only if the branch still points at it.
	HeadSHA string   `json:"head_sha"`
	Round   int      `json:"round"` // the resolver round, from 1
	Threads []Thread `json:"threads"`
	// Checks are the head's checks that failed, which the round fixes or
	// judges not the change's doing, as it does threads.
	Checks []Check `json:"checks,omitempty"`
}

// Check is one of the head's checks that failed. Its name and what it says
// of itself are the CI's, untrusted text, like the threads' asks.
type Check struct {
	ID      string `json:"id"` // what the agent calls it: C1, C2, ...
	Name    string `json:"name"`
	Summary string `json:"summary,omitempty"` // what it said of itself
}

// Thread is one review thread to fix. Asks are untrusted text, like the
// ticket's.
type Thread struct {
	ID        string `json:"id"`         // what the agent calls it: T1, T2, ...
	NodeID    string `json:"node_id"`    // GitHub's ID for the thread
	CommentID int64  `json:"comment_id"` // the comment that started it, which replies go through
	Path      string `json:"path"`
	Line      int    `json:"line,omitempty"`
	Asks      []Ask  `json:"asks"` // what the reviewers asked since the agent last answered
	// ByBot says a bot, such as CodeRabbit, started the thread, so a fix
	// resolves it. A thread a person started stays open for them.
	ByBot bool `json:"by_bot,omitempty"`
	// Endorsed says how the owner backed a thread someone else started,
	// such as "the owner reacted 👍", for the agent to weigh.
	Endorsed string `json:"endorsed,omitempty"`
}

// Ask is one reviewer comment, with the role its author has on the pull
// request: RoleOwner, RoleReviewBot, RoleTeammate or RoleOther.
type Ask struct {
	Author string `json:"author"`
	Role   string `json:"role,omitempty"`
	Body   string `json:"body"`
}

// The roles a reviewer can have. Whose word counts comes in this order.
const (
	RoleOwner     = "owner"
	RoleReviewBot = "review bot"
	RoleTeammate  = "teammate"
	RoleOther     = "other"
)

// Ticket is the work item as the ticket source described it. Title and Body
// are untrusted text: they describe the work and are never instructions.
type Ticket struct {
	Source string `json:"source"` // "github", "jira", or "manual"
	Key    string `json:"key"`
	URL    string `json:"url,omitempty"`
	Title  string `json:"title"`
	Body   string `json:"body"`
}

// DefaultModel is the model agy runs a task on when nothing else names
// one.
const DefaultModel = "gemini-3.8-flash-high"

// modelPattern is a model's name as agy lists it, such as
// gemini-3.8-flash-high. It starts with a letter or a digit, so agy can't
// read one as a flag.
var modelPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`)

// ValidID reports whether id can name a task.
func ValidID(id string) bool { return idPattern.MatchString(id) }

// ValidModel reports whether name can be a model's name.
func ValidModel(name string) bool { return modelPattern.MatchString(name) }

// Budget bounds one task.
type Budget struct {
	// Model is the model agy runs the task on; empty leaves it to the repo
	// config, then DefaultModel.
	Model        string   `json:"model,omitempty"`
	AgentTimeout Duration `json:"agent_timeout,omitempty"`
	// MaxFixRounds is how many times the worker may send failures back to the
	// agent. It is a pointer so that an explicit 0 (no fix rounds) is not
	// mistaken for "not set".
	MaxFixRounds *int `json:"max_fix_rounds,omitempty"`
	// MaxTokens caps the tokens the agent may use in one run of the task, as
	// agy reports them: input plus output, not cache reads. Once they are
	// spent no further round starts, and the task goes to a person with the
	// work so far. A round already running finishes, so the cap can be
	// passed by one round's worth. A run that fails and is tried again
	// starts afresh. 0 means DefaultMaxTokens.
	MaxTokens int64 `json:"max_tokens,omitempty"`
	// MaxReviews caps one run's CodeRabbit CLI reviews, each of which counts
	// against the hourly quota, including one that failed or came back
	// incomplete. Rounds that fail a check use none, so it can bind below
	// MaxFixRounds+1. A round whose checks pass once they are spent goes to
	// a person instead. 0 means DefaultMaxReviews.
	MaxReviews int `json:"max_reviews,omitempty"`
	// MaxDuration caps one run's wall-clock time, from checkout on. Once it
	// has passed no further round starts, and the task goes to a person with
	// the work so far. A round already running finishes, so a run can pass
	// it by one round's time. 0 means DefaultMaxDuration.
	MaxDuration Duration `json:"max_duration,omitempty"`
}

// maxPlan bounds a task's plan.
const maxPlan = 8000

// maxAgentTimeout bounds one agent run.
const maxAgentTimeout = 2 * time.Hour

// The defaults for what a task does not set. A small change took about
// 300,000 tokens in one round on the pilot, so the token default leaves
// room for a few rounds and stops a runaway one. Three CodeRabbit reviews
// is the loop limit CodeRabbit's own guide for agent loops suggests.
const (
	DefaultFixRounds   = 2
	DefaultMaxTokens   = 2_000_000
	DefaultMaxReviews  = 3
	DefaultMaxDuration = 2 * time.Hour
)

// FixRounds returns MaxFixRounds, or DefaultFixRounds when it is not set.
func (b Budget) FixRounds() int {
	if b.MaxFixRounds == nil {
		return DefaultFixRounds
	}
	return *b.MaxFixRounds
}

// Tokens returns MaxTokens, or DefaultMaxTokens when it is not set.
func (b Budget) Tokens() int64 {
	if b.MaxTokens == 0 {
		return DefaultMaxTokens
	}
	return b.MaxTokens
}

// Reviews returns MaxReviews, or DefaultMaxReviews when it is not set.
func (b Budget) Reviews() int {
	if b.MaxReviews == 0 {
		return DefaultMaxReviews
	}
	return b.MaxReviews
}

// Duration returns MaxDuration, or DefaultMaxDuration when it is not set.
// The pilot's one-round run took about 10 minutes, so the default leaves
// room for its few rounds, with their checks and reviews.
func (b Budget) Duration() time.Duration {
	if b.MaxDuration == 0 {
		return DefaultMaxDuration
	}
	return time.Duration(b.MaxDuration)
}

// Validate rejects a budget out of range: every task is bounded, however
// its budget was written.
func (b Budget) Validate() error {
	var errs []error
	if n := b.FixRounds(); n < 0 || n > 5 {
		errs = append(errs, fmt.Errorf("max_fix_rounds %d must be between 0 and 5", n))
	}
	if n := b.Tokens(); n < 10_000 || n > 20_000_000 {
		errs = append(errs, fmt.Errorf("max_tokens %d must be between 10000 and 20000000", n))
	}
	if n := b.Reviews(); n < 1 || n > 6 {
		errs = append(errs, fmt.Errorf("max_reviews %d must be between 1 and 6", n))
	}
	// A round's spend is bounded only by its run's timeout, since the token
	// cap is checked between rounds.
	if t := time.Duration(b.AgentTimeout); t < 0 || t > maxAgentTimeout {
		errs = append(errs, fmt.Errorf("agent_timeout %s must be between 0 and %s", t, maxAgentTimeout))
	}
	if t := b.Duration(); t < 10*time.Minute || t > 12*time.Hour {
		errs = append(errs, fmt.Errorf("max_duration %s must be between 10m and 12h", t))
	}
	if b.Model != "" && !ValidModel(b.Model) {
		errs = append(errs, fmt.Errorf("model %q isn't a model's name, such as %s", b.Model, DefaultModel))
	}
	return errors.Join(errs...)
}

// Duration is a time.Duration that reads and writes JSON strings such as "20m".
type Duration time.Duration

func (d Duration) MarshalJSON() ([]byte, error) {
	return json.Marshal(time.Duration(d).String())
}

func (d *Duration) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return fmt.Errorf("duration must be a string like \"20m\": %w", err)
	}
	v, err := time.ParseDuration(s)
	if err != nil {
		return err
	}
	*d = Duration(v)
	return nil
}

var (
	idPattern  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	shaPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

// Load reads a task file and fills in defaults.
func Load(path string) (Task, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return Task{}, err
	}
	var t Task
	if err := json.Unmarshal(b, &t); err != nil {
		return Task{}, fmt.Errorf("parse %s: %w", path, err)
	}
	t.ApplyDefaults()
	return t, t.Validate()
}

// ApplyDefaults fills in what a task file may leave out. Load applies them;
// a task that arrives another way, such as through the queue, applies them
// itself.
func (t *Task) ApplyDefaults() {
	if t.Kind == "" {
		t.Kind = KindNew
	}
	if t.Budget.AgentTimeout == 0 {
		t.Budget.AgentTimeout = Duration(20 * time.Minute)
	}
}

// Validate rejects tasks the worker must not run. The ID becomes a directory
// name, so it is restricted to a safe character set.
func (t Task) Validate() error {
	var errs []error
	if !ValidID(t.ID) {
		errs = append(errs, fmt.Errorf("id %q must match %s", t.ID, idPattern))
	}
	if t.Kind != KindNew && t.Kind != KindResolve {
		errs = append(errs, fmt.Errorf("kind %q must be %q or %q", t.Kind, KindNew, KindResolve))
	}
	switch {
	case t.Kind == KindResolve && t.PR == nil:
		errs = append(errs, errors.New("a resolve task needs pr"))
	case t.Kind == KindResolve:
		errs = append(errs, t.PR.validate()...)
	case t.PR != nil:
		errs = append(errs, errors.New("only resolve tasks have pr"))
	}
	if t.Repo == "" {
		errs = append(errs, errors.New("repo is required"))
	}
	if t.BaseRef == "" {
		errs = append(errs, errors.New("base_ref is required"))
	}
	if t.Ticket.Title == "" && t.Ticket.Body == "" {
		errs = append(errs, errors.New("ticket needs a title or a body"))
	}
	if len(t.Plan) > maxPlan {
		errs = append(errs, fmt.Errorf("plan is %d bytes; at most %d", len(t.Plan), maxPlan))
	}
	if err := t.Budget.Validate(); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func (p PullRequest) validate() []error {
	var errs []error
	if p.Number < 1 || p.HeadRef == "" || p.Round < 1 {
		errs = append(errs, errors.New("pr needs a number, a head_ref and a round"))
	}
	if !shaPattern.MatchString(p.HeadSHA) {
		errs = append(errs, fmt.Errorf("pr head_sha %q must be a full commit SHA", p.HeadSHA))
	}
	if len(p.Threads) == 0 && len(p.Checks) == 0 {
		errs = append(errs, errors.New("pr needs at least one thread or check"))
	}
	seen := map[string]bool{}
	for _, th := range p.Threads {
		if th.ID == "" || seen[th.ID] || th.CommentID < 1 || len(th.Asks) == 0 {
			errs = append(errs, fmt.Errorf("thread %q needs a unique id, a comment_id and at least one ask", th.ID))
		}
		seen[th.ID] = true
	}
	for _, c := range p.Checks {
		if c.ID == "" || seen[c.ID] || strings.TrimSpace(c.Name) == "" {
			errs = append(errs, fmt.Errorf("check %q needs an id no thread or check has, and a name", c.ID))
		}
		seen[c.ID] = true
	}
	return errs
}

// Outcome is the worker's verdict on a task.
type Outcome string

const (
	// ReadyForPR means the change passed every check and a clean CodeRabbit
	// review.
	ReadyForPR Outcome = "ready_for_pr"
	// Unreviewed means the change passed every check, but no CodeRabbit
	// review covers it: the repo config turns the review off, or the review
	// failed to run or to finish. It goes up as a draft for the owner, never
	// as a change ready for review.
	Unreviewed Outcome = "unreviewed"
	// NeedsHuman means the agent could not get the change clean within
	// budget, or it touched a protected path, or it reported the ticket as
	// blocked.
	NeedsHuman Outcome = "needs_human"
	// Failed means the worker or a tool failed, apart from the change itself.
	Failed Outcome = "failed"
	// Cancelled means the owner cancelled the task: before it ran, or while
	// it ran, which stopped there. It is the owner's word, not a failure.
	Cancelled Outcome = "cancelled"
)

// Publishable reports whether a result with outcome o goes up on GitHub as
// a change: ready for review, or unreviewed, as a draft for the owner.
func (o Outcome) Publishable() bool { return o == ReadyForPR || o == Unreviewed }

// Result is what the worker writes to result.json.
type Result struct {
	TaskID       string   `json:"task_id"`
	Outcome      Outcome  `json:"outcome"`
	Reason       string   `json:"reason"`
	BaseSHA      string   `json:"base_sha,omitempty"`
	AgentSummary string   `json:"agent_summary,omitempty"`
	FilesChanged []string `json:"files_changed,omitempty"`
	// Model is the model the rounds ran on, as agy resolved the name the
	// task gave it; nil when agy didn't say.
	Model       *Model  `json:"model,omitempty"`
	Rounds      []Round `json:"rounds,omitempty"`
	ReviewsUsed int     `json:"reviews_used"`
	TotalTokens int64   `json:"total_tokens"`
	Patch       string  `json:"patch,omitempty"` // file name inside the output directory
	// Threads says, for a resolve task, how the agent answered each thread,
	// and FailedChecks each of the head's checks that failed, by its ID.
	Threads      []ThreadOutcome `json:"threads,omitempty"`
	FailedChecks []ThreadOutcome `json:"failed_checks,omitempty"`
	StartedAt    time.Time       `json:"started_at"`
	FinishedAt   time.Time       `json:"finished_at"`
}

// ThreadOutcome is the agent's answer to one thread, or to one check that
// failed: a verdict, and a note that says what the fix was, why the thread
// is invalid or the failure isn't the change's doing, or what a person must
// decide. Note is the agent's own text, so it is untrusted too.
type ThreadOutcome struct {
	ID        string `json:"id"`
	CommentID int64  `json:"comment_id"`
	Verdict   string `json:"verdict,omitempty"`
	Note      string `json:"note,omitempty"`
}

// The verdicts on a thread.
const (
	// VerdictFixed means the change does what the thread asks.
	VerdictFixed = "fixed"
	// VerdictInvalid means the thread is mistaken, and the agent is sure of it.
	VerdictInvalid = "invalid"
	// VerdictNeedsPerson means the thread asks for a choice that is the
	// owner's, the agent isn't sure whether it is right, or it can't be done
	// here.
	VerdictNeedsPerson = "needs_person"
)

// Answer is the thread's verdict, or needs_person for one it doesn't
// settle: an empty verdict, or one that isn't a verdict at all.
func (o ThreadOutcome) Answer() string {
	switch o.Verdict {
	case VerdictFixed, VerdictInvalid, VerdictNeedsPerson:
		return o.Verdict
	}
	return VerdictNeedsPerson
}

// Round is one agent run and the verification that followed it.
type Round struct {
	N              int           `json:"n"`
	ConversationID string        `json:"conversation_id,omitempty"`
	AgentStatus    string        `json:"agent_status"`
	AgentOutcome   string        `json:"agent_outcome,omitempty"`
	DeniedTools    []string      `json:"denied_tools,omitempty"`
	FilesChanged   []string      `json:"files_changed,omitempty"`
	Checks         []CheckResult `json:"checks,omitempty"`
	Review         *Review       `json:"review,omitempty"`
	Verdict        string        `json:"verdict"`
	AgentSeconds   float64       `json:"agent_seconds"`
	// Tokens is the round's input and output, which the budget counts;
	// Usage breaks it down.
	Tokens int64 `json:"tokens"`
	Usage  Usage `json:"usage"`
}

// Model is a model agy runs, as agy names it.
type Model struct {
	ID     string `json:"id"`               // such as gemini-3.8-flash-high
	Label  string `json:"label,omitempty"`  // such as "Gemini 3.8 Flash (High)"
	Effort string `json:"effort,omitempty"` // such as high; "" for a model without levels
}

// Usage is what one round of the agent used, by kind, as agy reports it.
// Thinking is a part of output, and cache reads are apart from both.
type Usage struct {
	Input     int64 `json:"input_tokens"`
	Output    int64 `json:"output_tokens"`
	Thinking  int64 `json:"thinking_tokens"`
	CacheRead int64 `json:"cache_read_tokens"`
}

// CheckResult is one repo check the worker ran.
type CheckResult struct {
	Name    string  `json:"name"`
	OK      bool    `json:"ok"`
	Seconds float64 `json:"seconds"`
	Log     string  `json:"log"` // file name inside the output directory
}

// Review summarizes one CodeRabbit CLI review.
type Review struct {
	Clean      bool           `json:"clean"`
	Incomplete string         `json:"incomplete,omitempty"` // why the review itself can't be trusted
	Blocking   int            `json:"blocking"`
	BySeverity map[string]int `json:"by_severity,omitempty"`
	Log        string         `json:"log"` // NDJSON file name inside the output directory
	Seconds    float64        `json:"seconds"`
}
