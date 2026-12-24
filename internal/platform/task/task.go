// Package task defines the run contract between the orchestrator and the
// worker: the Task the worker receives and the Result it writes back.
package task

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
)

// Kind says whether a task starts new work or resolves review threads on an
// existing branch.
type Kind string

// The kinds of task: new work, resolving review threads, and pre-planning bug
// reproduction on clean base_branch.
const (
	KindNew     Kind = "new"
	KindResolve Kind = "resolve"
	KindRepro   Kind = "repro"
)

// Triage risk tiers carried on a Task.
const (
	RiskLow    = "low"
	RiskMedium = "medium"
	RiskHigh   = "high"
)

// Task is one unit of work for the worker.
type Task struct {
	ID      string `json:"id"`
	Kind    Kind   `json:"kind"`
	Repo    string `json:"repo"`     // key into the framework's repo config
	BaseRef string `json:"base_ref"` // the branch the work starts from (a branch name, not a commit)
	// BaseSHA pins the base branch commit for a KindNew task when cloned
	// offline from an orchestrator-fetched HTTPS mirror.
	BaseSHA string `json:"base_sha,omitempty"`
	// SeedBaseSHA pins the saved checkpoint's original base commit when Resume
	// is true so the orchestrator can pre-fetch and bundle its merge-base.
	SeedBaseSHA string `json:"seed_base_sha,omitempty"`
	// MirrorKey names the orchestrator's local bare mirror under copies/ when
	// the worker clones and merges strictly offline without network or SSH.
	MirrorKey string `json:"mirror_key,omitempty"`
	// Risk is the ticket's triage risk tier ("", "low", "medium", or "high"),
	// used to skip the local CodeRabbit CLI review on low-risk new-change PRs
	// and run a single local CLI review pass otherwise.
	Risk string `json:"risk,omitempty"`
	// TriageKind is the ticket's triage classification (e.g. "bugfix",
	// "feature", "docs", "test", "deps", "refactor", "other"), distinct from
	// Kind (new/resolve/repro). Used for repo-agnostic PR template selection.
	TriageKind string `json:"triage_kind,omitempty"`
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
	// VerificationPlan holds the upfront behavioral UI verification scenarios
	// agreed upon during planning and frozen on approval. Like the ticket and
	// plan, it is untrusted text.
	VerificationPlan *uiverify.Plan `json:"verification_plan,omitempty"`
	// ReproHypothesis holds the triage reproduction hint for a KindRepro task.
	ReproHypothesis *uiverify.ReproHypothesis `json:"repro_hypothesis,omitempty"`
	// ReproFlow holds the validated Maestro YAML flow captured on base_branch
	// during pre-planning reproduction, replayed deterministically (Red->Green)
	// after CodeRabbit review on coding runs.
	ReproFlow string `json:"repro_flow,omitempty"`
	// ReproSummary holds the scrubbed reproduction summary passed as untrusted
	// BUG-REPRO context into coding agent briefs.
	ReproSummary string `json:"repro_summary,omitempty"`
	// ReproScreenshots names clean relative screenshot paths from the repro
	// artifact directory to stage 0400 read-only for coding agent inspection.
	ReproScreenshots []string `json:"repro_screenshots,omitempty"`
	// ReviewModel names the model agy runs read-only adversarial code review
	// on when review_provider is "agy"; empty falls back to DefaultReviewModel.
	ReviewModel string `json:"review_model,omitempty"`
	// VerifyModel names the model agy runs blind UI verification and bug
	// reproduction on when ui_verify is enabled; empty falls back to
	// DefaultVerifyModel.
	VerifyModel string `json:"verify_model,omitempty"`
	// VerifierConfig carries global UI verifier settings (MCP server, tool
	// allowlist, video recording default, and media limits) resolved from
	// orchestrator.json so both shared-user and two-user workers honor them.
	VerifierConfig *uiverify.GlobalConfig `json:"verifier_config,omitempty"`
	// Questions holds open questions and recommended defaults from planning
	// that the ticket owner approved with /approve. Like the ticket and plan,
	// it is untrusted text.
	Questions []string `json:"questions,omitempty"`
	// Context carries bounded hydrated ticket context (including owner Q&A
	// discussion rounds as Kind "discussion" items) and attachment manifests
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
	BaseSHA string   `json:"base_sha,omitempty"`
	Round   int      `json:"round"` // the resolver round, from 1
	Threads []Thread `json:"threads"`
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

// DefaultRouteModel is the model agy runs multi-repo ticket routing on when
// nothing else names one.
const DefaultRouteModel = repoconfig.DefaultRouteModel

// DefaultTriageModel is the model agy runs ticket triage on when nothing else
// names one.
const DefaultTriageModel = repoconfig.DefaultTriageModel

// DefaultPlanModel is the model agy runs planning on when nothing else names
// one.
const DefaultPlanModel = repoconfig.DefaultPlanModel

// DefaultReviewModel is the model agy runs read-only adversarial code review
// on when nothing else names one.
const DefaultReviewModel = repoconfig.DefaultReviewModel

// DefaultHydratorModel is the model agy runs context hydration on when nothing
// else names one.
const DefaultHydratorModel = repoconfig.DefaultHydratorModel

// DefaultVerifyModel is the model agy runs UI verification on when nothing
// else names one.
const DefaultVerifyModel = repoconfig.DefaultVerifyModel

// ValidID reports whether id can name a task.
func ValidID(id string) bool { return idPattern.MatchString(id) }

// PassMode describes the worker pass's execution mode ("implementing",
// "continue", "reproducing", or "fix round K").
func (t Task) PassMode() string {
	if t.Kind == KindRepro {
		return "reproducing"
	}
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
	DefaultAgentTimeout       = repoconfig.DefaultAgentTimeout
	DefaultMaxDuration        = repoconfig.DefaultMaxDuration
)

// Duration is a time.Duration that reads and writes JSON strings such as "20m".
type Duration = repoconfig.Duration

var (
	idPattern          = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	shaPattern         = regexp.MustCompile(`^[0-9a-f]{40}$`)
	schedBranchPattern = regexp.MustCompile(`^agy/[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	mirrorKeyPattern   = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,40}-[0-9a-f]{12}$`)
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
	if t.Kind != KindNew && t.Kind != KindResolve && t.Kind != KindRepro {
		errs = append(errs, fmt.Errorf("kind %q must be %q, %q, or %q", t.Kind, KindNew, KindResolve, KindRepro))
	}
	switch t.Risk {
	case "", RiskLow, RiskMedium, RiskHigh:
	default:
		errs = append(errs, fmt.Errorf("risk %q must be empty, %q, %q, or %q", t.Risk, RiskLow, RiskMedium, RiskHigh))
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
	if t.BaseSHA != "" && !shaPattern.MatchString(t.BaseSHA) {
		errs = append(errs, fmt.Errorf("base_sha %q must be a full commit SHA", t.BaseSHA))
	}
	if t.SeedBaseSHA != "" {
		if !shaPattern.MatchString(t.SeedBaseSHA) {
			errs = append(errs, fmt.Errorf("seed_base_sha %q must be a full commit SHA", t.SeedBaseSHA))
		}
		if !t.Resume {
			errs = append(errs, errors.New("seed_base_sha is only used with resume"))
		}
	}
	if t.MirrorKey != "" {
		if !mirrorKeyPattern.MatchString(t.MirrorKey) {
			errs = append(errs, fmt.Errorf("mirror_key %q is not a valid mirror key", t.MirrorKey))
		}
		if (t.Kind == KindNew || t.Kind == KindRepro) && t.BaseSHA == "" {
			errs = append(errs, fmt.Errorf("a mirrored %s task needs base_sha", t.Kind))
		}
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
	if t.VerificationPlan != nil {
		if err := t.VerificationPlan.Validate(); err != nil {
			errs = append(errs, fmt.Errorf("verification_plan: %w", err))
		}
	}
	if t.ReproHypothesis != nil {
		if err := t.ReproHypothesis.Validate(); err != nil {
			errs = append(errs, fmt.Errorf("repro_hypothesis: %w", err))
		}
	}
	if t.ReproFlow != "" {
		allowScript := t.RepoConfig.UIVerify != nil && t.RepoConfig.UIVerify.AllowRunScript
		provider := ""
		if t.RepoConfig.UIVerify != nil {
			provider = t.RepoConfig.UIVerify.Provider
		}
		if len(t.ReproFlow) > uiverify.MaxReproFlowBytes {
			errs = append(errs, fmt.Errorf("repro_flow is %d bytes; at most %d", len(t.ReproFlow), uiverify.MaxReproFlowBytes))
		} else if err := uiverify.ValidateFlowForProvider(provider, t.ReproFlow, allowScript); err != nil {
			errs = append(errs, fmt.Errorf("repro_flow: %w", err))
		} else if rules := secretscan.Found(t.ReproFlow); len(rules) > 0 {
			errs = append(errs, fmt.Errorf("repro_flow matched credential rule %s", rules[0]))
		}
	}
	if t.ReproSummary != "" {
		if len(t.ReproSummary) > uiverify.MaxReproSummaryBytes {
			errs = append(errs, fmt.Errorf("repro_summary is %d bytes; at most %d", len(t.ReproSummary), uiverify.MaxReproSummaryBytes))
		} else if rules := secretscan.Found(t.ReproSummary); len(rules) > 0 {
			errs = append(errs, fmt.Errorf("repro_summary matched credential rule %s", rules[0]))
		}
	}
	if len(t.ReproScreenshots) > uiverify.MaxReproScreenshots {
		errs = append(errs, fmt.Errorf("repro_screenshots has %d items; at most %d", len(t.ReproScreenshots), uiverify.MaxReproScreenshots))
	} else {
		for i, rel := range t.ReproScreenshots {
			if !uiverify.ValidArtifactRelPath(rel) {
				errs = append(errs, fmt.Errorf("repro_screenshots[%d] is not a clean relative path", i))
			}
		}
	}
	if t.ReviewModel != "" && !ValidModel(t.ReviewModel) {
		errs = append(errs, fmt.Errorf("review_model %q is not a valid model name", t.ReviewModel))
	}
	if t.VerifyModel != "" && !ValidModel(t.VerifyModel) {
		errs = append(errs, fmt.Errorf("verify_model %q is not a valid model name", t.VerifyModel))
	}
	if t.VerifierConfig != nil {
		if err := t.VerifierConfig.Validate(); err != nil {
			errs = append(errs, fmt.Errorf("verifier_config: %w", err))
		}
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
