package task

import (
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
)

// Outcome is the worker's verdict on a task.
type Outcome string

const (
	// ReadyForPR means the change passed every check and local CodeRabbit
	// review policy (clean single pass, single-pass fix pending PR review
	// confirmation, or intentionally skipped for low-risk or resolve tasks).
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

// Reasons a publishable run intentionally skipped the local CodeRabbit CLI
// review without holding the pull request as unreviewed.
const (
	ReviewSkippedLowRisk = "low_risk"
	ReviewSkippedResolve = "resolve"
)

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
	// ReviewSkippedReason records why a publishable run intentionally skipped
	// the local CodeRabbit CLI review without holding the pull request as
	// unreviewed (ReviewSkippedLowRisk or ReviewSkippedResolve).
	ReviewSkippedReason string `json:"review_skipped_reason,omitempty"`
	// UIVerification holds the final validated blind UI verification verdict
	// and artifact manifest when ui_verify ran on this task.
	UIVerification *uiverify.Result `json:"ui_verification,omitempty"`
	// VerifySeconds is the total wall-clock seconds spent in UI verification.
	VerifySeconds float64 `json:"verify_seconds,omitempty"`
	// VerifyUsage is the token usage spent by blind UI verification turns.
	VerifyUsage Usage `json:"verify_usage,omitzero"`
	// Repro holds the validated pre-planning bug reproduction result when
	// KindRepro ran on this task.
	Repro *uiverify.ReproResult `json:"repro,omitempty"`
	// ReproSeconds is the total wall-clock seconds spent in bug reproduction.
	ReproSeconds float64 `json:"repro_seconds,omitempty"`
	// ReproUsage is the token usage spent by blind bug reproduction turns.
	ReproUsage Usage `json:"repro_usage,omitzero"`
	// ReviewUsage is the token usage spent by adversarial agy review turns.
	ReviewUsage   Usage  `json:"review_usage,omitzero"`
	TotalTokens   int64  `json:"total_tokens"`
	Patch         string `json:"patch,omitempty"`          // file name inside the output directory
	PatchVerified bool   `json:"patch_verified,omitempty"` // whether the saved patch already passed repository checks
	// BypassedFindings lists CodeRabbit CLI findings marked needs_person for
	// manual owner review on the draft pull request.
	BypassedFindings []BypassedFinding `json:"bypassed_findings,omitempty"`
	// FixedFindings lists sha256 fingerprint IDs of CodeRabbit CLI findings
	// addressed in the single post-review fix turn (pending PR confirmation).
	FixedFindings []string `json:"fixed_findings,omitempty"`
	// DeclinedFindings lists sha256 fingerprint IDs of CodeRabbit CLI findings
	// the agent explicitly declined as invalid during the post-review fix turn.
	DeclinedFindings []string `json:"declined_findings,omitempty"`
	// ProtectedFiles lists review-held paths (such as AGENTS.md, .agents/,
	// CODEOWNERS, or .coderabbit.yaml) modified by the run, which hold the
	// pull request as a draft with needs-human for manual owner review.
	ProtectedFiles []string `json:"protected_files,omitempty"`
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

// Usage returns the sum of clamped non-negative token usage across r.Rounds
// plus any UI verification, bug reproduction, or adversarial review turns.
func (r Result) Usage() Usage {
	var total Usage
	for _, rd := range r.Rounds {
		u := rd.Usage.Clamp()
		total.Input += u.Input
		total.Output += u.Output
		total.Thinking += u.Thinking
		total.CacheRead += u.CacheRead
	}
	for _, extra := range []Usage{r.VerifyUsage.Clamp(), r.ReproUsage.Clamp(), r.ReviewUsage.Clamp()} {
		total.Input += extra.Input
		total.Output += extra.Output
		total.Thinking += extra.Thinking
		total.CacheRead += extra.CacheRead
	}
	return total
}

// HasUIVerificationHold reports whether UI verification ended in a failed or
// unverifiable state that should hold the change for human review.
func (r Result) HasUIVerificationHold() bool {
	if r.UIVerification == nil {
		return false
	}
	return r.UIVerification.Status == uiverify.StatusFailed || r.UIVerification.Status == uiverify.StatusUnverifiable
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

// BypassNeedsPerson is the bypass reason for a local CodeRabbit CLI finding
// that the agent flagged for manual owner review.
const BypassNeedsPerson = "needs_person"

// BypassedFinding records one CodeRabbit CLI finding that the agent marked
// needs_person for manual owner review on a draft pull request.
type BypassedFinding struct {
	FingerprintID string `json:"fingerprint_id,omitempty"`
	Severity      string `json:"severity"`
	File          string `json:"file,omitempty"`
	StartLine     int    `json:"start_line,omitempty"`
	EndLine       int    `json:"end_line,omitempty"`
	Title         string `json:"title,omitempty"`
	Reason        string `json:"reason"`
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
	N              int              `json:"n"`
	ConversationID string           `json:"conversation_id,omitempty"`
	ContextReset   bool             `json:"context_reset,omitempty"`
	AgentStatus    string           `json:"agent_status"`
	AgentOutcome   string           `json:"agent_outcome,omitempty"`
	AgentLog       string           `json:"agent_log,omitempty"`
	DeniedTools    []string         `json:"denied_tools,omitempty"`
	FilesChanged   []string         `json:"files_changed,omitempty"`
	Checks         []CheckResult    `json:"checks,omitempty"`
	UIVerification *uiverify.Result `json:"ui_verification,omitempty"`
	VerifySeconds  float64          `json:"verify_seconds,omitempty"`
	Review         *Review          `json:"review,omitempty"`
	Verdict        string           `json:"verdict"`
	AgentSeconds   float64          `json:"agent_seconds"`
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

// CacheReadTokenWeightDivisor weights cache-read tokens at 10% for budget and
// spend-cap accounting.
const CacheReadTokenWeightDivisor = 10

// Clamp returns a copy of u with any negative token counts clamped to zero.
func (u Usage) Clamp() Usage {
	return Usage{
		Input:     max(u.Input, 0),
		Output:    max(u.Output, 0),
		Thinking:  max(u.Thinking, 0),
		CacheRead: max(u.CacheRead, 0),
	}
}

// BudgetTokens returns effective budget-counted tokens (input + output + 10% of
// cache reads). Thinking tokens are already included in output.
func (u Usage) BudgetTokens() int64 {
	c := u.Clamp()
	return c.Input + c.Output + c.CacheRead/CacheReadTokenWeightDivisor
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
