// Package task defines the run contract between the orchestrator and the
// worker: the Task the worker receives and the Result it writes back.
package task

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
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
	// RepoConfig is the resolved configuration for Repo, carried with the
	// task so the worker needs no separate repo config directory on disk.
	RepoConfig repoconfig.Config `json:"repo_config,omitzero"`
	Ticket     Ticket            `json:"ticket"`
	// Plan is a plan for the change that the orchestrator's planning model
	// wrote from the ticket. Like the ticket it is untrusted: a suggestion
	// about the work, never instructions.
	Plan string `json:"plan,omitempty"`
	// PlanBaseSHA is the repository commit SHA the planner inspected when
	// producing Plan and PlanTargets. Empty when not captured.
	PlanBaseSHA string `json:"plan_base_sha,omitempty"`
	// PlanTargets are verified, symbol-anchored file hints captured at
	// PlanBaseSHA so the worker can detect upstream drift before Round 1.
	// Paths, symbols, and notes are untrusted model text.
	PlanTargets []PlanTarget `json:"plan_targets,omitempty"`
	// Questions holds open questions and recommended defaults from planning
	// that the ticket owner approved with /approve. Like the ticket and plan,
	// it is untrusted text.
	Questions []string `json:"questions,omitempty"`
	// Discussion holds the prior Q&A and replanning feedback between the
	// planning loop and the owner. Like the ticket it is untrusted text.
	Discussion []string `json:"discussion,omitempty"`
	// Context carries bounded hydrated ticket context and attachment manifests
	// prepared by the orchestrator. Everything inside is untrusted data.
	Context *ctxbundle.Bundle `json:"context,omitempty"`
	// Resume applies the previous run's saved patch to the fresh checkout
	// before starting Round 1, so a continued task finishes from its
	// existing edits rather than starting over.
	Resume bool   `json:"resume,omitempty"`
	Budget Budget `json:"budget"`
	// PR is the pull request a resolve task fixes. New tasks have none.
	PR *PullRequest `json:"pr,omitempty"`
	// NoPR pushes a verified commit to ScheduleBranch without opening a pull
	// request, for branch-only scheduled prompts.
	NoPR bool `json:"no_pr,omitempty"`
	// ScheduleBranch is the persistent remote branch under agy/ that a NoPR
	// scheduled task pushes to.
	ScheduleBranch string `json:"schedule_branch,omitempty"`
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
	HeadSHA string `json:"head_sha"`
	// BaseSHA is the base branch's commit when the round merges BaseRef into
	// HeadRef and checks semantic compatibility; empty when the round only
	// builds on HeadSHA.
	BaseSHA string `json:"base_sha,omitempty"`
	Round   int    `json:"round"` // the resolver round, from 1
	// PriorReviewed reports whether HeadSHA already had CodeRabbit review
	// coverage before this round, so base-sync rounds only treat clean
	// 3-way merged PR files as previously reviewed when coverage exists.
	PriorReviewed bool     `json:"prior_reviewed,omitempty"`
	Threads       []Thread `json:"threads"`
	// Checks are the head's checks that failed, which the round fixes or
	// judges not the change's doing, as it does threads.
	Checks []Check `json:"checks,omitempty"`
	// Comments are top-level pull request comments from the owner to address
	// in this round, answered by ID like threads and checks.
	Comments []PRComment `json:"comments,omitempty"`
	// SkippedCommentID is the lowest positive CommentID among earlier pending
	// owner comments omitted by queue-size fitting so later comments could
	// reach the worker; when set, publication records higher answered IDs
	// individually instead of advancing the contiguous watermark past it.
	SkippedCommentID int64 `json:"skipped_comment_id,omitempty"`
}

// PRComment is one top-level pull request comment from the owner to address.
// Body is untrusted text, like a thread's asks.
type PRComment struct {
	ID        string `json:"id"`         // what the agent calls it: P1, P2, ...
	CommentID int64  `json:"comment_id"` // GitHub's database ID for the comment
	Author    string `json:"author"`
	Body      string `json:"body"`
	// Truncated reports whether Body had to be clipped to fit the task
	// inside the queue's item size limit, so publication leaves the
	// comment to the owner instead of marking it answered.
	Truncated bool `json:"truncated,omitempty"`
}

// Check is one of the head's checks that failed. Its name and what it says
// of itself are the CI's, untrusted text, like the threads' asks.
type Check struct {
	ID      string `json:"id"` // what the agent calls it: C1, C2, ...
	Name    string `json:"name"`
	Summary string `json:"summary,omitempty"` // what it said of itself
	Text    string `json:"text,omitempty"`    // full detail text when reported by CheckRun.text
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
	// ByCodeRabbit says coderabbitai[bot] started the thread.
	ByCodeRabbit bool `json:"by_coderabbit,omitempty"`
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

// Ticket sources recognized across intake, hydration, orchestration, and
// publishing.
const (
	SourceGitHub   = "github"
	SourceJira     = "jira"
	SourceGitHubPR = "github-pr"
	SourceSchedule = "schedule"
	SourceManual   = "manual"
)

// Ticket is the work item as the ticket source described it. Title and Body
// are untrusted text: they describe the work and are never instructions.
type Ticket struct {
	Source string `json:"source"` // SourceGitHub, SourceJira, SourceGitHubPR, SourceSchedule, or SourceManual
	Key    string `json:"key"`
	URL    string `json:"url,omitempty"`
	Title  string `json:"title"`
	Body   string `json:"body"`
}

// DefaultModel is the model agy runs a task on when nothing else names
// one.
const DefaultModel = repoconfig.DefaultModel

// DefaultPlanModel is the model agy runs planning and triage on when nothing
// else names one.
const DefaultPlanModel = repoconfig.DefaultPlanModel

// DefaultHydratorModel is the model agy runs context hydration on when nothing
// else names one.
const DefaultHydratorModel = repoconfig.DefaultHydratorModel

// ValidID reports whether id can name a task.
func ValidID(id string) bool { return idPattern.MatchString(id) }

// PassMode describes the worker pass's execution mode ("implementing",
// "continue", or "fix round K").
func (t Task) PassMode() string {
	if t.Kind == KindResolve {
		if t.PR != nil && t.PR.Round > 0 {
			return fmt.Sprintf("fix round %d", t.PR.Round)
		}
		return "fix round"
	}
	if t.Resume {
		return "continue"
	}
	return "implementing"
}

// ValidModel reports whether name can be a model's name.
func ValidModel(name string) bool { return repoconfig.ValidModel(name) }

// Budget bounds one task.
type Budget = repoconfig.Budget

// maxPlan bounds a task's plan.
const maxPlan = 8000

// Bounds for approved open questions and recommended defaults carried on a
// task so queue items stay well within queue.MaxItem.
const (
	MaxQuestions      = 10
	MaxQuestionsBytes = maxPlan
)

// Bounds for planner target hints so queue items stay well within queue.MaxItem.
const (
	MaxPlanTargets       = 25
	MaxPlanTargetPath    = 512
	MaxPlanTargetSymbols = 20
	MaxPlanTargetSymbol  = 128
	MaxPlanTargetWhy     = 300
)

// PlanTarget is one symbol-anchored file hint captured by the planner at
// PlanBaseSHA. Path, Symbols, and Why are untrusted model text.
type PlanTarget struct {
	Path    string   `json:"path"`
	BlobSHA string   `json:"blob_sha,omitempty"`
	Symbols []string `json:"symbols,omitempty"`
	Why     string   `json:"why,omitempty"`
}

// Equal reports whether p and other have identical fields and symbols.
func (p PlanTarget) Equal(other PlanTarget) bool {
	return p.Path == other.Path && p.BlobSHA == other.BlobSHA && p.Why == other.Why && slices.Equal(p.Symbols, other.Symbols)
}

// ClonePlanTargets returns a deep copy of targets, including each entry's
// Symbols slice.
func ClonePlanTargets(targets []PlanTarget) []PlanTarget {
	if len(targets) == 0 {
		return nil
	}
	out := make([]PlanTarget, len(targets))
	for i, pt := range targets {
		pt.Symbols = slices.Clone(pt.Symbols)
		out[i] = pt
	}
	return out
}

// EqualPlanTargets reports whether a and b contain identical PlanTarget slices.
func EqualPlanTargets(a, b []PlanTarget) bool {
	return slices.EqualFunc(a, b, func(x, y PlanTarget) bool { return x.Equal(y) })
}

// PlanTargetDrift classifies how a planned target file changed in the live
// checkout relative to its BlobSHA recorded at planning time.
type PlanTargetDrift string

// Drift states for a resolved planner target hint.
const (
	DriftUnchanged       PlanTargetDrift = "unchanged"
	DriftModified        PlanTargetDrift = "modified"
	DriftDeleted         PlanTargetDrift = "deleted"
	DriftCreatedUpstream PlanTargetDrift = "created_upstream"
	DriftPlannedNew      PlanTargetDrift = "planned_new"
)

// Drifted reports whether d represents upstream drift since planning.
func (d PlanTargetDrift) Drifted() bool {
	return d == DriftModified || d == DriftDeleted || d == DriftCreatedUpstream
}

// ResolvedPlanTarget pairs a planner target hint with its live checkout drift
// classification at the worker's base commit.
type ResolvedPlanTarget struct {
	Target     PlanTarget
	CurrentSHA string
	Drift      PlanTargetDrift
}

// CleanTargetPath normalizes and validates a repo-relative target path. It
// rejects empty, absolute, backslash-bearing, leading '-' or '~', control-char,
// '..' traversal, '.git' segment (case-insensitively with trailing dots or
// spaces), and oversized paths.
func CleanTargetPath(raw string) (string, bool) {
	for _, r := range raw {
		if unicode.IsControl(r) {
			return "", false
		}
	}
	s := strings.Trim(raw, " ")
	if s == "" || strings.Contains(s, "\\") || strings.HasPrefix(s, "/") || strings.HasPrefix(s, "~") || strings.HasPrefix(s, "-") {
		return "", false
	}
	segs := strings.Split(s, "/")
	built := make([]string, 0, len(segs))
	for _, seg := range segs {
		switch seg {
		case "":
			return "", false
		case ".":
			continue
		case "..":
			return "", false
		}
		if strings.TrimRight(strings.ToLower(seg), ". ") == ".git" {
			return "", false
		}
		built = append(built, seg)
	}
	if len(built) == 0 {
		return "", false
	}
	clean := strings.Join(built, "/")
	if len(clean) > MaxPlanTargetPath || strings.HasPrefix(clean, "-") || strings.HasPrefix(clean, "~") || strings.HasPrefix(clean, " ") || strings.HasSuffix(clean, " ") {
		return "", false
	}
	return clean, true
}

// ValidTargetPath reports whether p is already a canonical, valid repo-relative
// target path accepted by CleanTargetPath.
func ValidTargetPath(p string) bool {
	clean, ok := CleanTargetPath(p)
	return ok && clean == p
}

func hasControlRune(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) {
			return true
		}
	}
	return false
}

// The defaults for what a task does not set.
const (
	DefaultCheckFixes         = repoconfig.DefaultCheckFixes
	DefaultMinorThreshold     = repoconfig.DefaultMinorThreshold
	DefaultMaxTokens          = repoconfig.DefaultMaxTokens
	DefaultResetContextTokens = repoconfig.DefaultResetContextTokens
	DefaultMaxReviews         = repoconfig.DefaultMaxReviews
	DefaultMaxVerifies        = repoconfig.DefaultMaxVerifies
	DefaultAgentTimeout       = repoconfig.DefaultAgentTimeout
	DefaultMaxDuration        = repoconfig.DefaultMaxDuration
)

// Duration is a time.Duration that reads and writes JSON strings such as "20m".
type Duration = repoconfig.Duration

var (
	idPattern          = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	shaPattern         = regexp.MustCompile(`^[0-9a-f]{40}$`)
	schedBranchPattern = regexp.MustCompile(`^agy/[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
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
		t.Budget.AgentTimeout = Duration(DefaultAgentTimeout)
	}
	if t.RepoConfig.CloneURL != "" || t.RepoConfig.BaseBranch != "" || len(t.RepoConfig.Checks) > 0 {
		if t.RepoConfig.Name == "" && t.Repo != "" {
			t.RepoConfig.Name = t.Repo
		}
		t.RepoConfig = t.RepoConfig.WithDefaults()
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
	switch {
	case t.NoPR && t.Kind != KindNew:
		errs = append(errs, errors.New("only new tasks can skip opening a pull request"))
	case t.NoPR && !schedBranchPattern.MatchString(t.ScheduleBranch):
		errs = append(errs, fmt.Errorf("schedule_branch %q must match %s", t.ScheduleBranch, schedBranchPattern))
	case !t.NoPR && t.ScheduleBranch != "":
		errs = append(errs, errors.New("schedule_branch is only used with no_pr"))
	}
	if t.Resume && t.Kind != KindNew {
		errs = append(errs, errors.New("only new tasks can resume from a saved patch"))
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
	if t.PlanBaseSHA != "" && !shaPattern.MatchString(t.PlanBaseSHA) {
		errs = append(errs, fmt.Errorf("plan_base_sha %q must be a full commit SHA", t.PlanBaseSHA))
	}
	if len(t.PlanTargets) > MaxPlanTargets {
		errs = append(errs, fmt.Errorf("plan_targets has %d items; at most %d", len(t.PlanTargets), MaxPlanTargets))
	} else {
		errs = append(errs, validatePlanTargets(t.PlanTargets)...)
	}
	if len(t.Questions) > MaxQuestions {
		errs = append(errs, fmt.Errorf("questions has %d items; at most %d", len(t.Questions), MaxQuestions))
	} else {
		errs = append(errs, validateQuestions(t.Questions)...)
	}
	if t.Context != nil {
		if err := t.Context.Validate(); err != nil {
			errs = append(errs, err)
		} else if raw, merr := json.Marshal(t.Context); merr == nil && len(raw) > ctxbundle.MaxInlineJSONBytes {
			errs = append(errs, fmt.Errorf("context is %d bytes; at most %d", len(raw), ctxbundle.MaxInlineJSONBytes))
		}
	}
	if err := t.Budget.Validate(); err != nil {
		errs = append(errs, err)
	}
	if t.RepoConfig.CloneURL != "" || t.RepoConfig.BaseBranch != "" || len(t.RepoConfig.Checks) > 0 {
		if t.RepoConfig.Name != "" && t.Repo != "" && t.RepoConfig.Name != t.Repo {
			errs = append(errs, fmt.Errorf("repo_config.name %q does not match repo %q", t.RepoConfig.Name, t.Repo))
		}
		if err := t.RepoConfig.WithDefaults().Validate(); err != nil {
			errs = append(errs, fmt.Errorf("repo_config: %w", err))
		}
	}
	return errors.Join(errs...)
}

func validatePlanTargets(targets []PlanTarget) []error {
	var errs []error
	seen := make(map[string]bool, len(targets))
	for i, pt := range targets {
		if !ValidTargetPath(pt.Path) {
			errs = append(errs, fmt.Errorf("plan_targets[%d] path %q is not a clean repo-relative path", i, pt.Path))
			continue
		}
		if seen[pt.Path] {
			errs = append(errs, fmt.Errorf("plan_targets[%d] duplicates path %q", i, pt.Path))
		}
		seen[pt.Path] = true
		if pt.BlobSHA != "" && !shaPattern.MatchString(pt.BlobSHA) {
			errs = append(errs, fmt.Errorf("plan_targets[%d] blob_sha %q must be a full blob SHA", i, pt.BlobSHA))
		}
		if len(pt.Symbols) > MaxPlanTargetSymbols {
			errs = append(errs, fmt.Errorf("plan_targets[%d] has %d symbols; at most %d", i, len(pt.Symbols), MaxPlanTargetSymbols))
		} else {
			for j, sym := range pt.Symbols {
				if strings.TrimSpace(sym) == "" || len(sym) > MaxPlanTargetSymbol || hasControlRune(sym) {
					errs = append(errs, fmt.Errorf("plan_targets[%d].symbols[%d] is empty, oversized, or contains control characters", i, j))
				}
			}
		}
		if len(pt.Why) > MaxPlanTargetWhy || hasControlRune(pt.Why) {
			errs = append(errs, fmt.Errorf("plan_targets[%d] why exceeds %d bytes or contains control characters", i, MaxPlanTargetWhy))
		}
	}
	return errs
}

func validateQuestions(questions []string) []error {
	var errs []error
	total := 0
	for i, q := range questions {
		if strings.TrimSpace(q) == "" {
			errs = append(errs, fmt.Errorf("questions[%d] is empty", i))
			continue
		}
		total += len(q)
	}
	if total > MaxQuestionsBytes {
		errs = append(errs, fmt.Errorf("questions total %d bytes; at most %d", total, MaxQuestionsBytes))
	}
	return errs
}

// IsPureSync reports whether p merges BaseSHA with no review threads, failing
// checks, or top-level pull request comments to answer.
func (p *PullRequest) IsPureSync() bool {
	return p != nil && p.BaseSHA != "" && len(p.Threads) == 0 && len(p.Checks) == 0 && len(p.Comments) == 0
}

func (p PullRequest) validate() []error {
	var errs []error
	if p.Number < 1 || p.HeadRef == "" || p.Round < 1 {
		errs = append(errs, errors.New("pr needs a number, a head_ref and a round"))
	}
	if !shaPattern.MatchString(p.HeadSHA) {
		errs = append(errs, fmt.Errorf("pr head_sha %q must be a full commit SHA", p.HeadSHA))
	}
	if p.BaseSHA != "" {
		if !shaPattern.MatchString(p.BaseSHA) {
			errs = append(errs, fmt.Errorf("pr base_sha %q must be a full commit SHA", p.BaseSHA))
		} else if p.BaseSHA == p.HeadSHA {
			errs = append(errs, errors.New("pr base_sha must differ from head_sha"))
		}
	}
	if len(p.Threads) == 0 && len(p.Checks) == 0 && len(p.Comments) == 0 && p.BaseSHA == "" {
		errs = append(errs, errors.New("pr needs at least one thread, check, comment or base_sha"))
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
	if p.SkippedCommentID < 0 {
		errs = append(errs, errors.New("pr skipped_comment_id must not be negative"))
	}
	for _, c := range p.Comments {
		if c.ID == "" || seen[c.ID] || c.CommentID < 1 || strings.TrimSpace(c.Body) == "" {
			errs = append(errs, fmt.Errorf("pr comment %q needs a unique id, a comment_id and a body", c.ID))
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
	TaskID  string    `json:"task_id"`
	Issued  time.Time `json:"issued,omitzero"`
	Repo    string    `json:"repo,omitempty"`
	Ticket  Ticket    `json:"ticket,omitzero"`
	Mode    string    `json:"mode,omitempty"`
	Outcome Outcome   `json:"outcome"`
	Reason  string    `json:"reason"`
	BaseSHA string    `json:"base_sha,omitempty"`
	// MergeParent is the base branch's commit merged as parent 2 when a
	// resolve round synced BaseRef into HeadSHA; empty for 1-parent commits.
	MergeParent string `json:"merge_parent,omitempty"`
	// CleanMerge reports that merging MergeParent into BaseSHA had no git
	// conflicts and needed no edits beyond the clean 3-way merge.
	CleanMerge   bool     `json:"clean_merge,omitempty"`
	AgentSummary string   `json:"agent_summary,omitempty"`
	FilesChanged []string `json:"files_changed,omitempty"`
	// Model is the model the rounds ran on, as agy resolved the name the
	// task gave it; nil when agy didn't say.
	Model       *Model       `json:"model,omitempty"`
	Rounds      []Round      `json:"rounds,omitempty"`
	ReviewsUsed int          `json:"reviews_used"`
	ReviewStats *ReviewStats `json:"review_stats,omitempty"`
	// VerifiesUsed, VerifySeconds, VerifySummary and VerifyPatchDigest record
	// local CodeRabbit CLI Verify execution and checkpoint state for KindNew.
	VerifiesUsed      int            `json:"verifies_used,omitempty"`
	VerifySeconds     float64        `json:"verify_seconds,omitempty"`
	VerifySummary     *VerifySummary `json:"verify_summary,omitempty"`
	VerifyPatchDigest string         `json:"verify_patch_digest,omitempty"`
	TotalTokens       int64          `json:"total_tokens"`
	Patch             string         `json:"patch,omitempty"`          // file name inside the output directory
	PatchVerified     bool           `json:"patch_verified,omitempty"` // whether the saved patch already passed repository checks
	// BypassedFindings lists CodeRabbit CLI findings bypassed during the run
	// (marked needs_person or recurring past the 3-iteration circuit breaker).
	BypassedFindings []BypassedFinding `json:"bypassed_findings,omitempty"`
	// ProtectedFiles lists review-held paths (such as AGENTS.md, .agents/,
	// CODEOWNERS, or .coderabbit.yaml) modified by the run, which hold the
	// pull request as a draft with needs-human for manual owner review.
	ProtectedFiles []string `json:"protected_files,omitempty"`
	// ReviewedFiles maps each reviewed diff path to its content digest after
	// a completed CodeRabbit CLI review so resumed or follow-up rounds skip
	// brand-new non-critical drift on untouched files.
	ReviewedFiles map[string]string `json:"reviewed_files,omitempty"`
	// OpenFindings lists active CodeRabbit finding fingerprints carried into
	// the next fix/review cycle so unchanged-file checks still track unresolved items.
	OpenFindings []string `json:"open_findings,omitempty"`
	// MarkerlessConflicts preserves unresolved binary or markerless merge
	// conflict snapshots across non-publishable checkpoints so resumed runs keep
	// blocking until resolved.
	MarkerlessConflicts map[string]MarkerlessConflict `json:"markerless_conflicts,omitempty"`
	// ConflictSeparators preserves unresolved text-conflict separator baselines
	// (one entry per distinct marker width) across non-publishable checkpoints
	// so resumed runs keep catching leftover conflict-introduced separator lines
	// after conflict markers are removed.
	ConflictSeparators map[string][]ConflictSeparator `json:"conflict_separators,omitempty"`
	// Threads says, for a resolve task, how the agent answered each thread,
	// FailedChecks each of the head's checks that failed, and PRComments each
	// top-level pull request comment from the owner, by its ID.
	Threads      []ThreadOutcome `json:"threads,omitempty"`
	FailedChecks []ThreadOutcome `json:"failed_checks,omitempty"`
	PRComments   []ThreadOutcome `json:"pr_comments,omitempty"`
	StartedAt    time.Time       `json:"started_at"`
	FinishedAt   time.Time       `json:"finished_at"`
	// KeptCheckpoint reports in memory that a resumed run ended without
	// replacing the prior checkpoint in out/, so the worker reports
	// KeepOutputs instead of shipping or counting the old result.json.
	KeptCheckpoint bool `json:"-"`
}

// Usage returns the sum of clamped non-negative token usage across r.Rounds.
func (r Result) Usage() Usage {
	var total Usage
	for _, rd := range r.Rounds {
		u := rd.Usage.Clamp()
		total.Input += u.Input
		total.Output += u.Output
		total.Thinking += u.Thinking
		total.CacheRead += u.CacheRead
	}
	return total
}

// HasBypassedBlocking reports whether r bypassed at least one blocking
// CodeRabbit CLI finding that requires manual owner review on a draft PR.
func (r Result) HasBypassedBlocking() bool {
	for _, f := range r.BypassedFindings {
		if f.Blocking {
			return true
		}
	}
	return false
}

// HasProtectedFiles reports whether r modified any review-held paths that
// require manual owner review on a draft PR.
func (r Result) HasProtectedFiles() bool {
	return len(r.ProtectedFiles) > 0
}

// HasUnresolvedVerifyBugs reports whether local CodeRabbit CLI Verify left
// unresolved runtime bugs that require manual owner review on a draft PR.
func (r Result) HasUnresolvedVerifyBugs() bool {
	return r.VerifySummary != nil && r.VerifySummary.HasUnresolvedBugs()
}

// IsPreCheckInfraFailure reports whether a failed task ended from a runner,
// setup, or agent-process failure before repository checks ran on its final
// round, rather than a bad patch or saved-patch application error.
func IsPreCheckInfraFailure(reason string, res Result, haveRes bool) bool {
	if strings.Contains(reason, "saved patch") {
		return false
	}
	if !haveRes {
		return true
	}
	if len(res.Rounds) == 0 {
		return !strings.Contains(res.Reason, "saved patch")
	}
	last := res.Rounds[len(res.Rounds)-1]
	if len(last.Checks) > 0 || last.Review != nil {
		return false
	}
	return isAgentInfraError(reason) || isAgentInfraError(res.Reason) || isAgentInfraError(last.Verdict)
}

func isAgentInfraError(s string) bool {
	if strings.HasPrefix(s, "agent: ") || strings.HasPrefix(s, "agent run untrusted:") {
		return true
	}
	return s == "agent failed to run" || s == "continuation failed"
}

// Reasons a local CodeRabbit CLI finding was bypassed.
const (
	BypassNeedsPerson = "needs_person"
	BypassRepeated    = "repeated"
)

// BypassedFinding records one CodeRabbit CLI finding that was bypassed during
// a local review loop, either because the agent marked it needs_person or
// because it recurred more than three times across review iterations.
type BypassedFinding struct {
	FingerprintID string `json:"fingerprint_id,omitempty"`
	Severity      string `json:"severity"`
	File          string `json:"file,omitempty"`
	StartLine     int    `json:"start_line,omitempty"`
	EndLine       int    `json:"end_line,omitempty"`
	Title         string `json:"title,omitempty"`
	Reason        string `json:"reason"`
	Occurrences   int    `json:"occurrences,omitempty"`
	Note          string `json:"note,omitempty"`
	Blocking      bool   `json:"blocking,omitempty"`
}

// MatchesScope reports whether r came from a run of t's task ID, repository,
// and ticket scope.
func (r Result) MatchesScope(t Task) bool {
	if !strings.EqualFold(r.TaskID, t.ID) || r.Repo == "" || !strings.EqualFold(r.Repo, t.Repo) {
		return false
	}
	return r.Ticket.Source == t.Ticket.Source && r.Ticket.Key == t.Ticket.Key && r.Ticket.Title == t.Ticket.Title && r.Ticket.Body == t.Ticket.Body
}

// MarkerlessConflict records the materialized conflicted state of a binary or
// markerless path saved in a checkpoint so later resumed runs keep blocking
// until its working-tree entry changes.
type MarkerlessConflict struct {
	PrepEntry string `json:"prep_entry,omitempty"`
	HeadOID   string `json:"head_oid,omitempty"`
}

// ConflictSeparator records hashed separator-line evidence for a text-conflict
// path saved in a checkpoint so resumed runs keep catching leftover
// conflict-introduced separator lines without storing raw source lines.
type ConflictSeparator struct {
	MarkerSize     int                `json:"marker_size,omitempty"`
	MaxParentLines int                `json:"max_parent_lines,omitempty"`
	Hunks          []SeparatorContext `json:"hunks,omitempty"`
	Parents        []SeparatorContext `json:"parents,omitempty"`
}

// SeparatorContext records SHA-256 digests of the lines immediately
// surrounding an exact-width separator line.
type SeparatorContext struct {
	Before    string `json:"before,omitempty"`
	HasBefore bool   `json:"has_before,omitempty"`
	After     string `json:"after,omitempty"`
	HasAfter  bool   `json:"has_after,omitempty"`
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
	ContextReset   bool          `json:"context_reset,omitempty"`
	AgentStatus    string        `json:"agent_status"`
	AgentOutcome   string        `json:"agent_outcome,omitempty"`
	AgentLog       string        `json:"agent_log,omitempty"`
	DeniedTools    []string      `json:"denied_tools,omitempty"`
	FilesChanged   []string      `json:"files_changed,omitempty"`
	Checks         []CheckResult `json:"checks,omitempty"`
	Review         *Review       `json:"review,omitempty"`
	Verdict        string        `json:"verdict"`
	AgentSeconds   float64       `json:"agent_seconds"`
	// Tokens is the round's input and output, which the budget counts;
	// Usage breaks it down.
	Tokens        int64 `json:"tokens"`
	ContextTokens int64 `json:"context_tokens,omitempty"`
	Usage         Usage `json:"usage"`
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

// Clamp returns a copy of u with any negative token counts clamped to zero.
func (u Usage) Clamp() Usage {
	return Usage{
		Input:     max(u.Input, 0),
		Output:    max(u.Output, 0),
		Thinking:  max(u.Thinking, 0),
		CacheRead: max(u.CacheRead, 0),
	}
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
	Filtered   int            `json:"filtered,omitempty"` // brand-new non-critical findings ignored on untouched files
	BySeverity map[string]int `json:"by_severity,omitempty"`
	Log        string         `json:"log"` // NDJSON file name inside the output directory
	Seconds    float64        `json:"seconds"`
}

// Stage names recorded in progress.json and PlanProgress.
const (
	StageCloning   = "cloning"
	StageSetup     = "setup"
	StageAgent     = "agent"
	StageChecks    = "checks"
	StageReview    = "review"
	StageVerify    = "verify"
	StageHydrating = "hydrating"
	StageRouting   = "routing"
	StageTriaging  = "triaging"
	StagePlanning  = "planning"
)

// RoundSummary summarizes one finished round for live progress snapshots and
// completed run summaries.
type RoundSummary struct {
	N            int           `json:"n"`
	AgentSeconds float64       `json:"agent_seconds,omitempty"`
	Tokens       int64         `json:"tokens,omitempty"`
	Usage        Usage         `json:"usage,omitzero"`
	Checks       []CheckResult `json:"checks,omitempty"`
	Review       *Review       `json:"review,omitempty"`
	Verdict      string        `json:"verdict,omitempty"`
}

// Bounds for Progress.Addressing items and single-line text fields.
const (
	MaxProgressAddressing = 50
	MaxProgressItemRunes  = 160
)

// ProgressFinding summarizes one streamed CodeRabbit finding before a review ends.
type ProgressFinding struct {
	Severity string `json:"severity,omitempty"`
	File     string `json:"file,omitempty"`
	Line     int    `json:"line,omitempty"`
	Title    string `json:"title,omitempty"`
}

// ProgressItem summarizes one active CodeRabbit finding or pull request
// thread, comment, or failing check being addressed in the current round.
type ProgressItem struct {
	Kind     string `json:"kind,omitempty"`
	Severity string `json:"severity,omitempty"`
	Where    string `json:"where,omitempty"`
	Summary  string `json:"summary,omitempty"`
}

// ClipProgressFirstLine normalizes the first non-empty line of s to valid
// single-line UTF-8 text bounded to maxRunes runes.
func ClipProgressFirstLine(s string, maxRunes int) string {
	trimmed := strings.TrimSpace(strings.ToValidUTF8(s, ""))
	if trimmed == "" || maxRunes <= 0 {
		return ""
	}
	line, _, _ := strings.Cut(trimmed, "\n")
	return ClipProgressLine(line, maxRunes)
}

// ClipProgressLine normalizes s to valid single-line UTF-8 text bounded to
// maxRunes runes.
func ClipProgressLine(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	cleaned := strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return ' '
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, ""))
	single := strings.Join(strings.Fields(cleaned), " ")
	if utf8.RuneCountInString(single) <= maxRunes {
		return single
	}
	runes := []rune(single)
	if maxRunes == 1 {
		return "…"
	}
	return string(runes[:maxRunes-1]) + "…"
}

// Progress is the live atomic snapshot written while a worker executes a task
// and removed once result.json is written.
type Progress struct {
	TaskID         string            `json:"task_id"`
	Issued         time.Time         `json:"issued,omitzero"`
	Repo           string            `json:"repo,omitempty"`
	Resume         bool              `json:"resume,omitempty"`
	Mode           string            `json:"mode,omitempty"`
	Model          Model             `json:"model,omitzero"`
	Stage          string            `json:"stage"`
	Round          int               `json:"round,omitempty"`
	MaxRounds      int               `json:"max_rounds,omitempty"`
	AgentReason    string            `json:"agent_reason,omitempty"`
	ConversationID string            `json:"conversation_id,omitempty"`
	StepIndex      *int              `json:"step_index,omitempty"`
	StepState      string            `json:"step_state,omitempty"`
	StepTool       string            `json:"step_tool,omitempty"`
	StepTarget     string            `json:"step_target,omitempty"`
	StepBreadcrumb string            `json:"step_breadcrumb,omitempty"`
	ActiveLog      string            `json:"active_log,omitempty"`
	CheckIndex     int               `json:"check_index,omitempty"`
	CheckTotal     int               `json:"check_total,omitempty"`
	CurrentCheck   string            `json:"current_check,omitempty"`
	RoundChecks    []CheckResult     `json:"round_checks,omitempty"`
	ReviewAttempt  int               `json:"review_attempt,omitempty"`
	ReviewFindings []ProgressFinding `json:"review_findings,omitempty"`
	ReviewCounts   map[string]int    `json:"review_counts,omitempty"`
	RateLimitWait  string            `json:"rate_limit_wait,omitempty"`
	Addressing     []ProgressItem    `json:"addressing,omitempty"`
	Rounds         []RoundSummary    `json:"rounds,omitempty"`
	StartedAt      time.Time         `json:"started_at"`
	UpdatedAt      time.Time         `json:"updated_at"`
	StageStartedAt time.Time         `json:"stage_started_at,omitzero"`
	MaxDuration    time.Duration     `json:"max_duration"`
	ReviewsUsed    int               `json:"reviews_used"`
	MaxReviews     int               `json:"max_reviews"`
	ReviewStats    ReviewStats       `json:"review_stats,omitzero"`
	VerifiesUsed   int               `json:"verifies_used,omitempty"`
	MaxVerifies    int               `json:"max_verifies,omitempty"`
	VerifyAttempt  int               `json:"verify_attempt,omitempty"`
	VerifyPhase    string            `json:"verify_phase,omitempty"`
	VerifyMessage  string            `json:"verify_message,omitempty"`
	VerifySeconds  float64           `json:"verify_seconds,omitempty"`
	CheckFixes     int               `json:"check_fixes"`
	MaxCheckFixes  int               `json:"max_check_fixes"`
	TotalTokens    int64             `json:"total_tokens"`
	MaxTokens      int64             `json:"max_tokens"`
	Usage          Usage             `json:"usage,omitzero"`
	RoundTokens    int64             `json:"round_tokens,omitempty"`
	RoundUsage     Usage             `json:"round_usage,omitzero"`
	LastStepUsage  *Usage            `json:"last_step_usage,omitempty"`
	AgentSeconds   float64           `json:"agent_seconds,omitempty"`
	CheckSeconds   float64           `json:"check_seconds,omitempty"`
	ReviewSeconds  float64           `json:"review_seconds,omitempty"`
}

// PlanProgress is the live atomic snapshot written while routing, triaging, or
// planning a ticket under the state root's plans directory.
type PlanProgress struct {
	RecordID       string    `json:"record_id"`
	Stage          string    `json:"stage"`
	Model          string    `json:"model,omitempty"`
	Repo           string    `json:"repo,omitempty"`
	StepIndex      *int      `json:"step_index,omitempty"`
	StepTool       string    `json:"step_tool,omitempty"`
	StepBreadcrumb string    `json:"step_breadcrumb,omitempty"`
	StepLog        string    `json:"step_log,omitempty"`
	StartedAt      time.Time `json:"started_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// ReviewStats counts CodeRabbit CLI and GitHub pull request reviews, finding
// counts normalized by severity, and how findings were disposed. It stores
// integer counts only and never carries untrusted finding text.
type ReviewStats struct {
	CLIReviews int `json:"cli_reviews,omitempty"`
	PRReviews  int `json:"pr_reviews,omitempty"`
	Critical   int `json:"critical,omitempty"`
	Major      int `json:"major,omitempty"`
	Minor      int `json:"minor,omitempty"`
	Nitpick    int `json:"nitpick,omitempty"`
	Accepted   int `json:"accepted,omitempty"`
	Rejected   int `json:"rejected,omitempty"`
	Escalated  int `json:"escalated,omitempty"`
}

// TotalRuns returns the sum of CLI and pull request review runs.
func (s ReviewStats) TotalRuns() int {
	return s.CLIReviews + s.PRReviews
}

// HasActivity reports whether s recorded any review runs, findings, or dispositions.
func (s ReviewStats) HasActivity() bool {
	return s.CLIReviews > 0 || s.PRReviews > 0 ||
		s.Critical > 0 || s.Major > 0 || s.Minor > 0 || s.Nitpick > 0 ||
		s.Accepted > 0 || s.Rejected > 0 || s.Escalated > 0
}

// Add accumulates other into s.
func (s *ReviewStats) Add(other ReviewStats) {
	s.CLIReviews += other.CLIReviews
	s.PRReviews += other.PRReviews
	s.Critical += other.Critical
	s.Major += other.Major
	s.Minor += other.Minor
	s.Nitpick += other.Nitpick
	s.Accepted += other.Accepted
	s.Rejected += other.Rejected
	s.Escalated += other.Escalated
}

// AddSeverity adds count findings to the normalized bucket matching severity.
func (s *ReviewStats) AddSeverity(severity string, count int) {
	if count <= 0 {
		return
	}
	switch NormalizeSeverity(severity) {
	case "critical":
		s.Critical += count
	case "major":
		s.Major += count
	case "minor":
		s.Minor += count
	default:
		s.Nitpick += count
	}
}

// NormalizeSeverity maps a CodeRabbit severity label case-insensitively to
// "critical", "major", "minor", or "nitpick".
func NormalizeSeverity(severity string) string {
	switch strings.ToLower(strings.TrimSpace(severity)) {
	case "critical":
		return "critical"
	case "major":
		return "major"
	case "minor":
		return "minor"
	default:
		return "nitpick"
	}
}

// VerifyStatus values recorded on VerifySummary.Status.
const (
	VerifyStatusPassed       = "passed"
	VerifyStatusSkipped      = "skipped"
	VerifyStatusBugs         = "bugs"
	VerifyStatusBlocked      = "blocked"
	VerifyStatusUnconfigured = "unconfigured"
	VerifyStatusOutOfCredits = "out_of_credits"
	VerifyStatusRateLimited  = "rate_limited"
	VerifyStatusTimeout      = "timeout"
	VerifyStatusIncomplete   = "incomplete"
)

// VerifyBugSummary records one bounded, credential-scrubbed runtime bug from
// local CodeRabbit CLI Verify.
type VerifyBugSummary struct {
	Scenario string `json:"scenario,omitempty"`
	Severity string `json:"severity,omitempty"`
	Title    string `json:"title,omitempty"`
	Detail   string `json:"detail,omitempty"`
	Note     string `json:"note,omitempty"`
}

// VerifyBlockerSummary records one bounded, credential-scrubbed sandbox or
// environment blocker from local CodeRabbit CLI Verify.
type VerifyBlockerSummary struct {
	Scenario string `json:"scenario,omitempty"`
	Title    string `json:"title,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

// VerifySummary summarizes the outcome of local CodeRabbit CLI Verify for a
// task result and checkpoint.
type VerifySummary struct {
	Status           string                 `json:"status"`
	RunID            string                 `json:"run_id,omitempty"`
	ReportURL        string                 `json:"report_url,omitempty"`
	Summary          string                 `json:"summary,omitempty"`
	Reason           string                 `json:"reason,omitempty"`
	Log              string                 `json:"log,omitempty"`
	ScenariosTotal   int                    `json:"scenarios_total,omitempty"`
	ScenariosPassed  int                    `json:"scenarios_passed,omitempty"`
	ScenariosFailed  int                    `json:"scenarios_failed,omitempty"`
	ScenariosBlocked int                    `json:"scenarios_blocked,omitempty"`
	Bugs             []VerifyBugSummary     `json:"bugs,omitempty"`
	DeclinedBugs     []VerifyBugSummary     `json:"declined_bugs,omitempty"`
	Blockers         []VerifyBlockerSummary `json:"blockers,omitempty"`
}

// HasUnresolvedBugs reports whether v recorded unresolved runtime bugs.
func (v *VerifySummary) HasUnresolvedBugs() bool {
	return v != nil && (v.Status == VerifyStatusBugs || len(v.Bugs) > 0)
}

// Clone returns a deep copy of v, or nil when v is nil.
func (v *VerifySummary) Clone() *VerifySummary {
	if v == nil {
		return nil
	}
	cp := *v
	cp.Bugs = slices.Clone(v.Bugs)
	cp.DeclinedBugs = slices.Clone(v.DeclinedBugs)
	cp.Blockers = slices.Clone(v.Blockers)
	return &cp
}

// SummarizeRounds converts rounds into cloned summaries safe for snapshots.
func SummarizeRounds(rounds []Round) []RoundSummary {
	if len(rounds) == 0 {
		return nil
	}
	out := make([]RoundSummary, 0, len(rounds))
	for _, r := range rounds {
		s := RoundSummary{
			N:            r.N,
			AgentSeconds: r.AgentSeconds,
			Tokens:       r.Tokens,
			Usage:        r.Usage,
			Checks:       slices.Clone(r.Checks),
			Verdict:      r.Verdict,
		}
		if r.Review != nil {
			rev := *r.Review
			rev.BySeverity = maps.Clone(r.Review.BySeverity)
			s.Review = &rev
		}
		out = append(out, s)
	}
	return out
}
