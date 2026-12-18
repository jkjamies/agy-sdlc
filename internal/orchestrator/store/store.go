// Package store is the orchestrator's task table: one record per piece of
// work, from the ticket that started it to the pull request that ends it.
// Every state change is kept with its reason, so a record explains itself.
// The local table is a directory with one JSON file per record, each
// written atomically; the cloud table is Firestore.
package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
)

// State is where a piece of work is.
type State string

const (
	Found       State = "found"       // a qualifying ticket, not started
	Triaged     State = "triaged"     // judged workable, with a kind of work and a risk
	Reproducing State = "reproducing" // pre-planning UI bug reproduction is with the worker
	Planned     State = "planned"     // a plan for the change exists
	Approval    State = "approval"    // waiting for the owner to approve the plan
	Queued      State = "queued"      // handed to the worker
	Verified    State = "verified"    // the worker's change is ready to publish
	Published   State = "published"   // the pull request is open
	Fixing      State = "fixing"      // a fix round is with the worker
	Waiting     State = "waiting"     // handed to a person; nothing runs until they act
	Declined    State = "declined"    // judged not workable, with a note on the ticket
	Merged      State = "merged"      // the pull request merged
	Closed      State = "closed"      // the pull request or the ticket closed without a merge
	Dropped     State = "dropped"     // disconnected by the owner; nothing runs unless re-adopted
)

// Final reports whether no further work happens in s.
func (s State) Final() bool { return s == Declined || s == Merged || s == Closed }

// Kinds and Risks are what triage may call a ticket's kind of work and its
// risk, which the rules that choose its model match on.
var (
	Kinds = []string{"bugfix", "feature", "docs", "test", "deps", "refactor", "other"}
	Risks = []string{"low", "medium", "high"}
)

// Record is one piece of work.
type Record struct {
	ID     string `json:"id"`
	State  State  `json:"state"`
	Source string `json:"source"` // the ticket source's name
	// Account pins the bound GitHub account ID (accounts/<id>.json) that
	// owns this work so active records and pull requests stay pinned to the
	// identity that started them.
	Account string         `json:"account,omitempty"`
	Ticket  tickets.Ticket `json:"ticket"`
	// Kind, Risk, Plan, PlanBaseSHA, PlanTargets, VerificationPlan, Questions
	// and Discussion come from triage, planning and the ticket discussion loop.
	Kind             string            `json:"kind,omitempty"`
	Risk             string            `json:"risk,omitempty"`
	Repro            *ReproState       `json:"repro,omitempty"`
	Plan             string            `json:"plan,omitempty"`
	PlanBaseSHA      string            `json:"plan_base_sha,omitempty"`
	PlanTargets      []task.PlanTarget `json:"plan_targets,omitempty"`
	VerificationPlan *uiverify.Plan    `json:"verification_plan,omitempty"`
	Questions        []string          `json:"questions,omitempty"`
	Discussion       []string          `json:"discussion,omitempty"`
	// PriorPlan, PriorTicket, PriorTargets, and PriorVerificationPlan hold the
	// last completed plan, bounded title+body snapshot, verified target hints,
	// and upfront UI verification plan, seeding incremental delta replans on
	// Q&A replies or same-repo ticket edits until dispatch, repo change, or reset.
	PriorPlan             string            `json:"prior_plan,omitempty"`
	PriorTicket           string            `json:"prior_ticket,omitempty"`
	PriorTargets          []task.PlanTarget `json:"prior_targets,omitempty"`
	PriorVerificationPlan *uiverify.Plan    `json:"prior_verification_plan,omitempty"`
	// AskedAt is when the ticket system recorded the request for the
	// owner's approval, by its own clock; only a ticket-comment approval
	// made after a non-zero AskedAt counts. AskedLocalAt is when this
	// machine recorded posting the request, so local CLI and page approval
	// still know the request was posted when a source omits a timestamp
	// without mixing local and remote clocks. ApprovedLocally is an approval
	// given on this machine, at the command line or on the page.
	// Replans counts how often the ticket changed while it waited.
	AskedAt         time.Time `json:"asked_at,omitzero"`
	AskedLocalAt    time.Time `json:"asked_local_at,omitzero"`
	ApprovedLocally bool      `json:"approved_locally,omitempty"`
	Replans         int       `json:"replans,omitempty"`
	// Task is the task last handed to the worker; Attempts counts how often
	// it was handed over.
	Task     task.Task `json:"task"`
	Attempts int       `json:"attempts"`
	PR       int       `json:"pr,omitempty"`
	PRURL    string    `json:"pr_url,omitempty"`
	Linked   bool      `json:"linked,omitempty"` // the pull request is linked on the ticket
	// NoPR says a scheduled record pushes its verified commit to its
	// schedule branch without opening a pull request.
	NoPR bool `json:"no_pr,omitempty"`
	// Resume says the owner continued this record from its last run's saved
	// patch, so the next start skips plan approval and queues the task with
	// Resume set.
	Resume bool `json:"resume,omitempty"`
	// KeepPlan says the owner retried this record on a clean checkout while
	// keeping its approved Kind, Risk, Plan, Questions and Discussion so the
	// next start checks ticket freshness and queues the task without re-asking
	// /approve.
	KeepPlan bool `json:"keep_plan,omitempty"`
	// UnverifiedCheckpoint records that the queued or running task resumed from
	// a partial checkpoint whose patch had not yet passed repository checks, so
	// a second non-transient failure without a check-verified patch pauses in
	// Waiting with the saved patch preserved for the owner.
	UnverifiedCheckpoint bool `json:"unverified_checkpoint,omitempty"`
	// Failures counts the current step's consecutive failures, such as
	// triage, planning or publishing, so a step that keeps failing goes to
	// a person instead of retrying forever.
	Failures int `json:"failures,omitempty"`
	// ReadFailingSince is when reading the pull request began to fail, with
	// no read that worked since, so one that fails for long goes to a person.
	ReadFailingSince time.Time `json:"read_failing_since,omitzero"`
	// FixHead and FixFailures count failed fix rounds on one pull request
	// head, since a failure leaves nothing on GitHub to count.
	FixHead     string `json:"fix_head,omitempty"`
	FixFailures int    `json:"fix_failures,omitempty"`
	// Notes and HandOff are messages waiting to be posted: FIFO comments for
	// the ticket (Notes[0] next) and a handoff for the pull request.
	// NoteAttempts and PostAttempts count consecutive failures of Notes[0] and
	// HandOff independently. A state change never waits on GitHub or Jira; the
	// message goes out on a later pass.
	Notes        []string `json:"notes,omitempty"`
	NoteAttempts int      `json:"note_attempts,omitempty"`
	HandOff      string   `json:"hand_off,omitempty"`
	PostAttempts int      `json:"post_attempts,omitempty"`
	LinkAttempts int      `json:"link_attempts,omitempty"`
	// TeamsSent is how many of History's events have been posted to Teams,
	// or skipped, and TeamsAttempts counts consecutive failures of the next
	// one. TeamsThreadPosted records that the root Teams thread succeeded,
	// and TeamsThreadFailed records that initial thread posting gave up so
	// subsequent events create the root thread instead of sending replies.
	TeamsSent         int  `json:"teams_sent,omitempty"`
	TeamsAttempts     int  `json:"teams_attempts,omitempty"`
	TeamsThreadPosted bool `json:"teams_thread_posted,omitempty"`
	TeamsThreadFailed bool `json:"teams_thread_failed,omitempty"`
	// Tokens and Reviews are what the ticket's runs have used so far, as
	// their results report, against the repo's spend cap. A new review or
	// reply from the owner on an active pull request, the owner's review that
	// lifts the cap label, or a retry starts them again. OwnerActivityAt is
	// the latest owner review or comment already seen for that reset.
	// CountedAt is when the last counted result finished, so a result left
	// behind by an earlier run isn't counted twice.
	Tokens          int64     `json:"tokens"`
	Reviews         int       `json:"reviews,omitempty"`
	CountedAt       time.Time `json:"counted_at,omitzero"`
	OwnerActivityAt time.Time `json:"owner_activity_at,omitzero"`
	// Runs are the counted runs, oldest first, the last MaxRuns of them:
	// the model each ran on and what it used, for the page. Total is all of
	// them, the dropped ones too, and TotalByModel / TotalByStage keep the
	// same lifetime sums broken down by model ID and stage name.
	Runs         []Run            `json:"runs,omitempty"`
	Total        Total            `json:"total,omitzero"`
	TotalByModel map[string]Total `json:"total_by_model,omitempty"`
	TotalByStage map[string]Total `json:"total_by_stage,omitempty"`
	// PRReviews carries bounded timestamped PR CodeRabbit review telemetry
	// events for rolling window rollups. Total.ReviewStats accumulates every
	// run and event regardless of pruning or caps.
	PRReviews            []PRReviewEvent `json:"pr_reviews,omitempty"`
	PRReviewHeadSHAs     []string        `json:"pr_review_head_shas,omitempty"`
	PRReviewThreadIDs    []string        `json:"pr_review_thread_ids,omitempty"`
	PRReviewDispositions []string        `json:"pr_review_dispositions,omitempty"`
	// PRReview tracks the latest structured human-review status and alert
	// watermarks for an open pull request without storing raw comment bodies.
	PRReview *PRReview `json:"pr_review,omitempty"`
	// Pruned says the files its tasks left were cleared, some days after it
	// finished. The record itself stays, so the ticket never starts again.
	Pruned bool `json:"pruned,omitempty"`
	// Model is the agent model the owner picked for the ticket: every run
	// from the next one on uses it, until they pick another or let the
	// rules choose again. ModelWhy says why the task queued now got the
	// model it did, for its run on the page.
	Model    string `json:"model,omitempty"`
	ModelWhy string `json:"model_why,omitempty"`
	// Applied names the last worker report applied to the record, so one
	// seen again, after a pass that saved the record but couldn't
	// acknowledge the report, isn't applied twice.
	Applied string `json:"applied,omitempty"`
	// CancelPending records that cancelling an in-flight fix task after its
	// pull request merged or closed failed and must be retried while the task
	// remains pending or claimed in the queue, or that a pre-PR drop or task
	// cancellation must settle before resuming normal steps.
	CancelPending bool `json:"cancel_pending,omitempty"`
	// UnlabelPending records an unresolved remote label removal ("trigger" or
	// "repo") from a pre-PR drop whose write outcome is unknown, so step
	// reconciles the remote ticket labels before resuming or publishing.
	UnlabelPending string `json:"unlabel_pending,omitempty"`
	// SuppressRepickup records that dropping one repository record of a
	// multi-repo ticket left an active sibling holding the shared trigger
	// label with no repo:<repo> label to remove, so intake and repo spawning
	// skip re-opening this closed record until the ticket leaves a healthy
	// Find pass or explicitly carries repo:<repo> again.
	SuppressRepickup bool `json:"suppress_repickup,omitempty"`
	// RetryAfter holds the earliest time the orchestrator may automatically
	// re-dispatch a failed queued task or plan the next pull-request fix round.
	RetryAfter time.Time `json:"retry_after,omitzero"`
	Reason     string    `json:"reason,omitempty"` // why it is in its state
	History    []Event   `json:"history"`
	Created    time.Time `json:"created"`
	Updated    time.Time `json:"updated"`
}

// MaxRuns is how many runs a record keeps.
const MaxRuns = 20

// MaxPriorPlan and MaxPriorTicket bound the transient PriorPlan and
// PriorTicket snapshots kept on a record for incremental delta replans.
const (
	MaxPriorPlan   = 8000
	MaxPriorTicket = 24 * 1024
)

// ClipBytes returns s truncated to at most limit UTF-8 bytes on a rune boundary.
func ClipBytes(s string, limit int) string {
	if limit <= 0 {
		return ""
	}
	if len(s) <= limit {
		return s
	}
	n := limit
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// TicketSnapshot returns a bounded title-and-body snapshot of t for
// incremental delta replanning.
func TicketSnapshot(t tickets.Ticket) string {
	title := strings.ReplaceAll(strings.ReplaceAll(t.Title, "\r\n", "\n"), "\r", "\n")
	body := strings.ReplaceAll(strings.ReplaceAll(t.Body, "\r\n", "\n"), "\r", "\n")
	snap := "Title: " + title
	if body != "" {
		snap += "\n\n" + body
	}
	return ClipBytes(snap, MaxPriorTicket)
}

// MaxPRReviewEvents is how many timestamped PR review telemetry events a
// record keeps for windowed reporting; Total.ReviewStats retains all-time counts.
const MaxPRReviewEvents = 200

// maxPRReviewDedup bounds per-record PR review deduplication sets.
const maxPRReviewDedup = 500

// Bounds on TotalByModel and TotalByStage keys and per-record map cardinality
// so untrusted worker output cannot grow a record unboundedly.
const (
	maxModelKeyRunes = 100
	maxStageKeyRunes = 40
	maxTotalModels   = 64
	maxTotalStages   = 16
)

// PRReviewEvent records one timestamped PR CodeRabbit review telemetry delta.
type PRReviewEvent struct {
	At    time.Time        `json:"at"`
	Stats task.ReviewStats `json:"stats"`
}

// Human-review statuses persisted on PRReview.Status.
const (
	ReviewStatusDraft            = "draft"
	ReviewStatusWaitingForReview = "waiting_for_review"
	ReviewStatusChangesRequested = "changes_requested"
	ReviewStatusUnbackedThreads  = "unbacked_threads"
	ReviewStatusNewComment       = "new_comment"
	ReviewStatusReadyToMerge     = "ready_to_merge"
)

// PRReview persists structured human-review status and notification watermarks
// for an open pull request without storing untrusted comment text.
type PRReview struct {
	Status                     string    `json:"status,omitempty"`
	UnbackedThreads            int       `json:"unbacked_threads,omitempty"`
	Approved                   bool      `json:"approved,omitempty"`
	ReadyToMerge               bool      `json:"ready_to_merge,omitempty"`
	Seeded                     bool      `json:"seeded,omitempty"`
	NotifiedReady              bool      `json:"notified_ready,omitempty"`
	NotifiedApprovedAt         time.Time `json:"notified_approved_at,omitzero"`
	NotifiedChangesRequestedAt time.Time `json:"notified_changes_requested_at,omitzero"`
	NotifiedFeedbackAt         time.Time `json:"notified_feedback_at,omitzero"`
	NotifiedCommentID          int64     `json:"notified_comment_id,omitempty"`
	NotifiedThreadIDs          []string  `json:"notified_thread_ids,omitempty"`
}

// ClonePRReview returns a deep copy of p, or nil when p is nil.
func ClonePRReview(p *PRReview) *PRReview {
	if p == nil {
		return nil
	}
	cp := *p
	cp.NotifiedThreadIDs = slices.Clone(p.NotifiedThreadIDs)
	return &cp
}

// EqualPRReview reports whether a and b hold identical human-review snapshots and watermarks.
func EqualPRReview(a, b *PRReview) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Status == b.Status &&
		a.UnbackedThreads == b.UnbackedThreads &&
		a.Approved == b.Approved &&
		a.ReadyToMerge == b.ReadyToMerge &&
		a.Seeded == b.Seeded &&
		a.NotifiedReady == b.NotifiedReady &&
		a.NotifiedApprovedAt.Equal(b.NotifiedApprovedAt) &&
		a.NotifiedChangesRequestedAt.Equal(b.NotifiedChangesRequestedAt) &&
		a.NotifiedFeedbackAt.Equal(b.NotifiedFeedbackAt) &&
		a.NotifiedCommentID == b.NotifiedCommentID &&
		slices.Equal(a.NotifiedThreadIDs, b.NotifiedThreadIDs)
}

// MergePRReviewThreadIDs appends new non-empty thread IDs into existing, bounded to maxPRReviewDedup.
func MergePRReviewThreadIDs(existing, added []string) []string {
	return appendUniqueCapped(existing, added, maxPRReviewDedup)
}

// Run stages recorded on Run.Stage.
const (
	StageHydrate = "hydrate"
	StageRoute   = "route"
	StageTriage  = "triage"
	StagePlan    = "plan"
	StageRun     = "run"
	StageVerify  = "verify"
	StageFix     = "fix"
)

// Run is one counted run of a record's task, as its result reported it.
// The worker writes results, so what a run says it used is cut to what one
// can spend before it is kept, and its model's names are text to show as
// such.
type Run struct {
	TaskID      string           `json:"task_id"`
	Issued      time.Time        `json:"issued,omitzero"`
	FinishedAt  time.Time        `json:"finished_at"`
	InProgress  bool             `json:"in_progress,omitempty"`
	Outcome     string           `json:"outcome"`
	Model       task.Model       `json:"model,omitzero"`
	Rounds      int              `json:"rounds"`
	Usage       task.Usage       `json:"usage"` // all its rounds'
	ReviewStats task.ReviewStats `json:"review_stats,omitzero"`
	// ReviewFixed records that this run looped from a local CLI review into a
	// post-review fix round, independent of PR-thread dispositions.
	ReviewFixed bool `json:"review_fixed,omitempty"`
	// Stage is StageHydrate, StageRoute, StageTriage, StagePlan, StageRun (default when empty), StageVerify, or StageFix.
	Stage string `json:"stage,omitempty"`
	// Mode records the worker pass mode ("implementing", "continue", or "fix round K").
	Mode string `json:"mode,omitempty"`
	// Why says why the run got its model, as the orchestrator chose it.
	Why string `json:"why,omitempty"`
	// AgentSeconds, CheckSeconds, VerifySeconds and ReviewSeconds are how long
	// its agent, checks, UI verification and CodeRabbit reviews ran.
	AgentSeconds  float64 `json:"agent_seconds,omitempty"`
	CheckSeconds  float64 `json:"check_seconds,omitempty"`
	ReproSeconds  float64 `json:"repro_seconds,omitempty"`
	VerifySeconds float64 `json:"verify_seconds,omitempty"`
	ReviewSeconds float64 `json:"review_seconds,omitempty"`
}

// Tokens returns r's clamped input and output tokens, which a budget counts.
func (r Run) Tokens() int64 {
	u := r.Usage.Clamp()
	return u.Input + u.Output
}

// StageName returns r.Stage, or StageRun when unset on an older record.
func (r Run) StageName() string {
	if r.Stage == "" {
		return StageRun
	}
	return r.Stage
}

// Total is what all of a record's runs used, added to as each is counted.
// It only grows: a record keeps only its last MaxRuns runs, and nothing
// that clears old files ever touches it.
type Total struct {
	Runs          int              `json:"runs"`
	Rounds        int              `json:"rounds"`
	Usage         task.Usage       `json:"usage"`
	ReviewStats   task.ReviewStats `json:"review_stats,omitzero"`
	AgentSeconds  float64          `json:"agent_seconds"`
	CheckSeconds  float64          `json:"check_seconds"`
	ReproSeconds  float64          `json:"repro_seconds,omitempty"`
	VerifySeconds float64          `json:"verify_seconds,omitempty"`
	ReviewSeconds float64          `json:"review_seconds"`
}

// Add counts run in t.
func (t *Total) Add(run Run) {
	t.Runs++
	t.Rounds += run.Rounds
	t.Usage.Input += run.Usage.Input
	t.Usage.Output += run.Usage.Output
	t.Usage.Thinking += run.Usage.Thinking
	t.Usage.CacheRead += run.Usage.CacheRead
	t.ReviewStats.Add(run.ReviewStats)
	t.AgentSeconds += run.AgentSeconds
	t.CheckSeconds += run.CheckSeconds
	t.ReproSeconds += run.ReproSeconds
	t.VerifySeconds += run.VerifySeconds
	t.ReviewSeconds += run.ReviewSeconds
}

func (t *Total) addDelta(d Total) {
	t.Rounds += d.Rounds
	t.Usage.Input += d.Usage.Input
	t.Usage.Output += d.Usage.Output
	t.Usage.Thinking += d.Usage.Thinking
	t.Usage.CacheRead += d.Usage.CacheRead
	t.ReviewStats.Add(d.ReviewStats)
	t.AgentSeconds += d.AgentSeconds
	t.CheckSeconds += d.CheckSeconds
	t.ReproSeconds += d.ReproSeconds
	t.VerifySeconds += d.VerifySeconds
	t.ReviewSeconds += d.ReviewSeconds
}

func (t *Total) sub(run Run) {
	t.Runs = max(t.Runs-1, 0)
	t.Rounds = max(t.Rounds-run.Rounds, 0)
	t.Usage.Input = max(t.Usage.Input-run.Usage.Input, 0)
	t.Usage.Output = max(t.Usage.Output-run.Usage.Output, 0)
	t.Usage.Thinking = max(t.Usage.Thinking-run.Usage.Thinking, 0)
	t.Usage.CacheRead = max(t.Usage.CacheRead-run.Usage.CacheRead, 0)
	t.ReviewStats = subReviewStats(t.ReviewStats, run.ReviewStats)
	t.AgentSeconds = max(t.AgentSeconds-run.AgentSeconds, 0)
	t.CheckSeconds = max(t.CheckSeconds-run.CheckSeconds, 0)
	t.ReproSeconds = max(t.ReproSeconds-run.ReproSeconds, 0)
	t.VerifySeconds = max(t.VerifySeconds-run.VerifySeconds, 0)
	t.ReviewSeconds = max(t.ReviewSeconds-run.ReviewSeconds, 0)
}

func (t Total) isEmpty() bool {
	return t.Runs == 0 && t.Rounds == 0 && t.Usage == (task.Usage{}) && !t.ReviewStats.HasActivity()
}

// AddRun keeps run, and the MaxRuns-1 runs before it, and counts it in the
// record's totals.
func (r *Record) AddRun(run Run) {
	r.Total.Add(run)
	r.TotalByModel = addBucket(r.TotalByModel, modelKey(run.Model.ID), "", maxTotalModels, run)
	r.TotalByStage = addBucket(r.TotalByStage, stageKey(run.StageName()), StageRun, maxTotalStages, run)
	r.Runs = append(r.Runs, run)
	if over := len(r.Runs) - MaxRuns; over > 0 {
		r.Runs = slices.Delete(r.Runs, 0, over)
	}
}

// UpsertRun inserts run on first checkpoint (incrementing Total.Runs) or
// updates the matching (TaskID, Issued) run in place, adding only clamped
// non-negative deltas into Total, TotalByModel, and TotalByStage (migrating
// previously accrued totals if Model.ID or Stage changes and deleting zeroed
// buckets). Runs missing TaskID or Issued are ignored (pre-worker stage runs
// use AddRun). A finalized run never regresses to in-progress.
func (r *Record) UpsertRun(run Run) {
	if run.TaskID == "" || run.Issued.IsZero() {
		return
	}
	run = clampRun(run)
	idx := -1
	for i := len(r.Runs) - 1; i >= 0; i-- {
		if strings.EqualFold(r.Runs[i].TaskID, run.TaskID) && !r.Runs[i].Issued.IsZero() && r.Runs[i].Issued.Equal(run.Issued) {
			idx = i
			break
		}
	}
	if idx < 0 {
		r.AddRun(run)
		return
	}
	prev := clampRun(r.Runs[idx])
	if !prev.InProgress && run.InProgress {
		return
	}
	rounds := max(prev.Rounds, run.Rounds)
	uIn := max(prev.Usage.Input, run.Usage.Input)
	uOut := max(prev.Usage.Output, run.Usage.Output)
	uThink := max(prev.Usage.Thinking, run.Usage.Thinking)
	uCache := max(prev.Usage.CacheRead, run.Usage.CacheRead)
	rs, deltaRS := mergeReviewStats(prev.ReviewStats, run.ReviewStats)
	agentSec := max(prev.AgentSeconds, run.AgentSeconds)
	checkSec := max(prev.CheckSeconds, run.CheckSeconds)
	reproSec := max(prev.ReproSeconds, run.ReproSeconds)
	verifySec := max(prev.VerifySeconds, run.VerifySeconds)
	reviewSec := max(prev.ReviewSeconds, run.ReviewSeconds)

	merged := prev
	merged.Rounds = rounds
	merged.Usage = task.Usage{Input: uIn, Output: uOut, Thinking: uThink, CacheRead: uCache}
	merged.ReviewStats = rs
	merged.ReviewFixed = prev.ReviewFixed || run.ReviewFixed
	merged.AgentSeconds = agentSec
	merged.CheckSeconds = checkSec
	merged.ReproSeconds = reproSec
	merged.VerifySeconds = verifySec
	merged.ReviewSeconds = reviewSec
	merged.InProgress = run.InProgress
	if run.Outcome != "" {
		merged.Outcome = run.Outcome
	}
	if !run.FinishedAt.IsZero() && (prev.FinishedAt.IsZero() || (prev.InProgress && !run.InProgress) || run.FinishedAt.After(prev.FinishedAt)) {
		merged.FinishedAt = run.FinishedAt
	}
	if run.Model.ID != "" {
		m := run.Model
		if m.Label == "" && prev.Model.ID == m.ID {
			m.Label = prev.Model.Label
		}
		if m.Effort == "" && prev.Model.ID == m.ID {
			m.Effort = prev.Model.Effort
		}
		merged.Model = m
	} else {
		if merged.Model.Label == "" && run.Model.Label != "" {
			merged.Model.Label = run.Model.Label
		}
		if merged.Model.Effort == "" && run.Model.Effort != "" {
			merged.Model.Effort = run.Model.Effort
		}
	}
	if run.Stage != "" {
		merged.Stage = run.Stage
	}
	if run.Mode != "" {
		merged.Mode = run.Mode
	}
	if run.Why != "" {
		merged.Why = run.Why
	}

	runs := slices.Clone(r.Runs)
	runs[idx] = merged
	r.Runs = runs

	delta := Total{
		Rounds: rounds - prev.Rounds,
		Usage: task.Usage{
			Input:     uIn - prev.Usage.Input,
			Output:    uOut - prev.Usage.Output,
			Thinking:  uThink - prev.Usage.Thinking,
			CacheRead: uCache - prev.Usage.CacheRead,
		},
		ReviewStats:   deltaRS,
		AgentSeconds:  agentSec - prev.AgentSeconds,
		CheckSeconds:  checkSec - prev.CheckSeconds,
		ReproSeconds:  reproSec - prev.ReproSeconds,
		VerifySeconds: verifySec - prev.VerifySeconds,
		ReviewSeconds: reviewSec - prev.ReviewSeconds,
	}
	r.Total.addDelta(delta)
	r.TotalByModel = upsertBucket(r.TotalByModel, modelKey(prev.Model.ID), modelKey(merged.Model.ID), "", maxTotalModels, prev, merged, delta)
	r.TotalByStage = upsertBucket(r.TotalByStage, stageKey(prev.StageName()), stageKey(merged.StageName()), StageRun, maxTotalStages, prev, merged, delta)
}

func clipRunes(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	n := 0
	for i := range s {
		if n == limit {
			return s[:i]
		}
		n++
	}
	return s
}

func modelKey(id string) string {
	return clipRunes(id, maxModelKeyRunes)
}

func stageKey(stage string) string {
	if stage == "" {
		return StageRun
	}
	return clipRunes(stage, maxStageKeyRunes)
}

func resolveBucketKey(m map[string]Total, key, fallback string, limit int) string {
	if key == fallback {
		return fallback
	}
	if _, ok := m[key]; ok || len(m) < limit {
		return key
	}
	return fallback
}

func addBucket(src map[string]Total, key, fallback string, limit int, run Run) map[string]Total {
	m := maps.Clone(src)
	if m == nil {
		m = make(map[string]Total, 1)
	}
	k := resolveBucketKey(m, key, fallback, limit)
	t := m[k]
	t.Add(run)
	m[k] = t
	return m
}

func addBucketReviewStats(src map[string]Total, key, fallback string, limit int, delta task.ReviewStats) map[string]Total {
	m := maps.Clone(src)
	if m == nil {
		m = make(map[string]Total, 1)
	}
	k := resolveBucketKey(m, key, fallback, limit)
	t := m[k]
	t.ReviewStats.Add(delta)
	m[k] = t
	return m
}

func upsertBucket(src map[string]Total, oldKey, newKey, fallback string, limit int, prev, merged Run, delta Total) map[string]Total {
	m := maps.Clone(src)
	if m == nil {
		m = make(map[string]Total, 1)
	}
	if oldKey == newKey {
		k := resolveBucketKey(m, oldKey, fallback, limit)
		if cur, ok := m[k]; ok {
			cur.addDelta(delta)
			m[k] = cur
		} else {
			var t Total
			t.Add(merged)
			m[k] = t
		}
		return m
	}
	prevKey := resolveBucketKey(m, oldKey, fallback, limit)
	if cur, ok := m[prevKey]; ok {
		cur.sub(prev)
		if cur.isEmpty() {
			delete(m, prevKey)
		} else {
			m[prevKey] = cur
		}
	}
	nextKey := resolveBucketKey(m, newKey, fallback, limit)
	t := m[nextKey]
	t.Add(merged)
	m[nextKey] = t
	return m
}

func subReviewStats(a, b task.ReviewStats) task.ReviewStats {
	return task.ReviewStats{
		CLIReviews: max(a.CLIReviews-b.CLIReviews, 0),
		PRReviews:  max(a.PRReviews-b.PRReviews, 0),
		Critical:   max(a.Critical-b.Critical, 0),
		Major:      max(a.Major-b.Major, 0),
		Minor:      max(a.Minor-b.Minor, 0),
		Nitpick:    max(a.Nitpick-b.Nitpick, 0),
		Accepted:   max(a.Accepted-b.Accepted, 0),
		Rejected:   max(a.Rejected-b.Rejected, 0),
		Escalated:  max(a.Escalated-b.Escalated, 0),
	}
}

func clampRun(run Run) Run {
	run.Rounds = max(run.Rounds, 0)
	run.Usage = run.Usage.Clamp()
	run.ReviewStats = clampReviewStats(run.ReviewStats)
	run.AgentSeconds = clampSeconds(run.AgentSeconds)
	run.CheckSeconds = clampSeconds(run.CheckSeconds)
	run.ReproSeconds = clampSeconds(run.ReproSeconds)
	run.VerifySeconds = clampSeconds(run.VerifySeconds)
	run.ReviewSeconds = clampSeconds(run.ReviewSeconds)
	return run
}

func clampSeconds(s float64) float64 {
	if math.IsNaN(s) || math.IsInf(s, 0) || s < 0 {
		return 0
	}
	return s
}

func clampReviewStats(rs task.ReviewStats) task.ReviewStats {
	return task.ReviewStats{
		CLIReviews: max(rs.CLIReviews, 0),
		PRReviews:  max(rs.PRReviews, 0),
		Critical:   max(rs.Critical, 0),
		Major:      max(rs.Major, 0),
		Minor:      max(rs.Minor, 0),
		Nitpick:    max(rs.Nitpick, 0),
		Accepted:   max(rs.Accepted, 0),
		Rejected:   max(rs.Rejected, 0),
		Escalated:  max(rs.Escalated, 0),
	}
}

func mergeReviewStats(prev, next task.ReviewStats) (merged, delta task.ReviewStats) {
	merged = task.ReviewStats{
		CLIReviews: max(prev.CLIReviews, next.CLIReviews),
		PRReviews:  max(prev.PRReviews, next.PRReviews),
		Critical:   max(prev.Critical, next.Critical),
		Major:      max(prev.Major, next.Major),
		Minor:      max(prev.Minor, next.Minor),
		Nitpick:    max(prev.Nitpick, next.Nitpick),
		Accepted:   max(prev.Accepted, next.Accepted),
		Rejected:   max(prev.Rejected, next.Rejected),
		Escalated:  max(prev.Escalated, next.Escalated),
	}
	delta = task.ReviewStats{
		CLIReviews: merged.CLIReviews - prev.CLIReviews,
		PRReviews:  merged.PRReviews - prev.PRReviews,
		Critical:   merged.Critical - prev.Critical,
		Major:      merged.Major - prev.Major,
		Minor:      merged.Minor - prev.Minor,
		Nitpick:    merged.Nitpick - prev.Nitpick,
		Accepted:   merged.Accepted - prev.Accepted,
		Rejected:   merged.Rejected - prev.Rejected,
		Escalated:  merged.Escalated - prev.Escalated,
	}
	return merged, delta
}

// AddPRReviewStats accumulates a PR review telemetry delta into Total and
// either the matching resolve Run (when resolveTaskID matches a kept run,
// also updating its TotalByModel and TotalByStage buckets) or the bounded
// timestamped PRReviews list.
//
// Windowed usage follows the run-completion-time contract for matched resolve
// runs: when resolveTaskID matches a kept Run, delta is attributed directly to
// that run (so ByStage, ByModel, and 7d/30d windows account for it at
// Run.FinishedAt) and at is intentionally discarded rather than appending a
// separate PRReviewEvent that would double-count All and ByRepo sums. When no
// kept run matches (unattributed PR telemetry or evicted runs), delta is
// recorded as a PRReviewEvent timestamped at at.
func (r *Record) AddPRReviewStats(at time.Time, delta task.ReviewStats, resolveTaskID string) {
	if !delta.HasActivity() {
		return
	}
	r.Total.ReviewStats.Add(delta)
	if resolveTaskID != "" {
		for i := len(r.Runs) - 1; i >= 0; i-- {
			if r.Runs[i].TaskID == resolveTaskID {
				// Attribute matched resolve deltas to the run itself (windowed by
				// Run.FinishedAt); recording a PRReviewEvent at at would double-count.
				runs := slices.Clone(r.Runs)
				runs[i].ReviewStats.Add(delta)
				r.Runs = runs
				r.TotalByModel = addBucketReviewStats(r.TotalByModel, modelKey(runs[i].Model.ID), "", maxTotalModels, delta)
				r.TotalByStage = addBucketReviewStats(r.TotalByStage, stageKey(runs[i].StageName()), StageRun, maxTotalStages, delta)
				return
			}
		}
	}
	r.PRReviews = append(r.PRReviews, PRReviewEvent{At: at, Stats: delta})
	if over := len(r.PRReviews) - MaxPRReviewEvents; over > 0 {
		r.PRReviews = slices.Delete(r.PRReviews, 0, over)
	}
}

// SyncPRReviewSeen mirrors newly counted PR review heads, bot thread IDs, and
// thread disposition keys onto r so deduplication survives PR state pruning.
func (r *Record) SyncPRReviewSeen(heads, threads, dispositions []string) {
	r.PRReviewHeadSHAs = appendUniqueCapped(r.PRReviewHeadSHAs, heads, maxPRReviewDedup)
	r.PRReviewThreadIDs = appendUniqueCapped(r.PRReviewThreadIDs, threads, maxPRReviewDedup)
	r.PRReviewDispositions = appendUniqueCapped(r.PRReviewDispositions, dispositions, maxPRReviewDedup)
}

func appendUniqueCapped(dst, src []string, limit int) []string {
	if len(src) == 0 {
		return dst
	}
	seen := make(map[string]bool, len(dst))
	for _, s := range dst {
		seen[s] = true
	}
	for _, s := range src {
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		dst = append(dst, s)
	}
	if over := len(dst) - limit; over > 0 {
		dst = slices.Delete(dst, 0, over)
	}
	return dst
}

// LastWorkerRun returns the newest finished run produced by a worker task.
func (r Record) LastWorkerRun() (Run, bool) {
	for i := len(r.Runs) - 1; i >= 0; i-- {
		if r.Runs[i].TaskID != "" && !r.Runs[i].InProgress {
			return r.Runs[i], true
		}
	}
	return Run{}, false
}

// HasAsked reports whether an approval request has been posted for the
// record's current plan, whether or not the ticket source returned a timestamp.
func (r Record) HasAsked() bool {
	return !r.AskedAt.IsZero() || !r.AskedLocalAt.IsZero()
}

// ApprovalStamp returns a stable token identifying the posted approval request
// for stale-page checks, preferring the source-clock AskedAt and falling back
// to a locally prefixed AskedLocalAt when the source omitted a timestamp.
func (r Record) ApprovalStamp() string {
	if !r.AskedAt.IsZero() {
		return r.AskedAt.UTC().Format(time.RFC3339Nano)
	}
	if !r.AskedLocalAt.IsZero() {
		return "local:" + r.AskedLocalAt.UTC().Format(time.RFC3339Nano)
	}
	return ""
}

// HasTeamsThread reports whether a root Teams thread has already been created
// for r.
func (r Record) HasTeamsThread() bool {
	return r.TeamsThreadPosted && !r.TeamsThreadFailed
}

// Event is one state change.
type Event struct {
	At   time.Time `json:"at"`
	From State     `json:"from,omitempty"`
	To   State     `json:"to"`
	Why  string    `json:"why"`
}

// maxWhy bounds a reason. Reasons quote errors, which can carry whatever a
// server sent, and the record is read again on every pass.
const maxWhy = 1000

// cutWhy cuts why to maxWhy bytes, on a character's boundary.
func cutWhy(why string) string {
	if len(why) <= maxWhy {
		return why
	}
	n := maxWhy
	for n > 0 && !utf8.RuneStart(why[n]) {
		n--
	}
	return why[:n] + "…"
}

// Remark records something done to the record that leaves it where it is,
// in its history, keeping why it is in its state.
func (r *Record) Remark(why string, now time.Time) {
	r.History = append(r.History, Event{At: now, From: r.State, To: r.State, Why: cutWhy(why)})
	r.Updated = now
}

// Move changes the record's state and records why.
func (r *Record) Move(to State, why string, now time.Time) {
	why = cutWhy(why)
	r.History = append(r.History, Event{At: now, From: r.State, To: to, Why: why})
	r.State, r.Reason, r.Updated = to, why, now
}

// Dir is a task table in a directory.
type Dir struct {
	Root string
}

var idPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// ValidID reports whether id can name a record.
func ValidID(id string) bool { return idPattern.MatchString(id) }

func (d Dir) path(id string) (string, error) {
	if !idPattern.MatchString(id) {
		return "", fmt.Errorf("record ID %q must match %s", id, idPattern)
	}
	if err := os.MkdirAll(d.Root, layout.DirMode); err != nil {
		return "", err
	}
	// Lowercased, like every name the framework puts on disk: macOS file
	// systems usually ignore case.
	return filepath.Join(d.Root, strings.ToLower(id)+".json"), nil
}

// Get reads a record. ok is false when there is none.
func (d Dir) Get(id string) (Record, bool, error) {
	p, err := d.path(id)
	if err != nil {
		return Record{}, false, err
	}
	b, err := os.ReadFile(p)
	if errors.Is(err, fs.ErrNotExist) {
		return Record{}, false, nil
	}
	if err != nil {
		return Record{}, false, err
	}
	var r Record
	if err := json.Unmarshal(b, &r); err != nil {
		return Record{}, false, fmt.Errorf("record %s: %w", id, err)
	}
	return r, true, nil
}

// Put writes a record whole, through a temporary file and a rename.
func (d Dir) Put(r Record) error {
	p, err := d.path(r.ID)
	if err != nil {
		return err
	}
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(d.Root, layout.TempFilePattern)
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, werr := f.Write(append(b, '\n'))
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Chmod(tmp, layout.FileMode)
	}
	if werr == nil {
		werr = os.Rename(tmp, p)
	}
	if werr != nil {
		_ = os.Remove(tmp)
	}
	return werr
}

// List returns every record, oldest first and then by ID. A file it can't
// read is reported in the error, and every other record is still returned.
func (d Dir) List() ([]Record, error) {
	entries, err := os.ReadDir(d.Root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Record
	var bad []error
	for _, e := range entries {
		name := e.Name()
		if !e.Type().IsRegular() || !strings.HasSuffix(name, ".json") || strings.HasPrefix(name, ".") {
			continue
		}
		id := strings.TrimSuffix(name, ".json")
		if name != strings.ToLower(name) {
			bad = append(bad, fmt.Errorf("record %s: non-canonical filename %q", id, name))
			continue
		}
		r, ok, err := d.Get(id)
		if err != nil {
			// One unreadable file doesn't hide every other record.
			bad = append(bad, err)
			continue
		}
		if ok {
			out = append(out, r)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].Created.Equal(out[j].Created) {
			return out[i].Created.Before(out[j].Created)
		}
		return out[i].ID < out[j].ID
	})
	return out, errors.Join(bad...)
}
