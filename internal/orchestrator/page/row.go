package page

import (
	"math"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

// HydrationInfo summarizes a record's cached Layer 1 native and Layer 2b MCP
// context hydration state for the workflow diagram.
type HydrationInfo struct {
	HasBundle      bool
	NativeDisabled bool
	NativeItems    int
	StagedFiles    int
	TotalLinks     int
	HydratedLinks  int
	LinkWarnings   int
	MCPItems       int
	MCPWarnings    int
	MCPDisabled    bool
	MCPTools       int
}

// Row is one record as the page lists it.
type Row struct {
	store.Record
	Running         bool   // its task is with a worker now
	Done            bool   // its finished task report waits in done/ for the next pass
	DoneTaskID      string // resolved task ID when Done holds
	Spinning        bool   // its step or worker task is actively running now
	ModelActive     bool   // found or triaged, with active model work or live progress
	ModelWaiting    bool   // found or triaged, waiting for a model slot
	ApprovedPending bool   // approved locally while unpaused, waiting for the next pass
	PassLive        bool   // a pass is running while this non-final record is active
	Waiting         int    // its place among the tasks waiting for a worker, from 1
	RetryIn         string // remaining cooldown before automatic retry
	Continuable     bool   // its last run left a saved patch it can continue from
	LiveActive      bool
	LiveText        string
	LiveBudget      string
	LiveDetail      string
	LiveRun         *RunProgress
	LivePlan        *PlanProgress
	Hydration       HydrationInfo
	ProgressProblem string
	// liveLegacyTokens holds legacy token spend preserved across live overlay.
	liveLegacyTokens int64
	// Key and Now are the page's, for the row's links and times.
	Key string
	Now time.Time
}

// DisplayState returns the honest live status label for r without altering the
// persisted store.Record.State or History entries.
func (r Row) DisplayState() string {
	switch r.State {
	case store.Queued:
		if r.Running || (r.LiveActive && r.Spinning && r.Waiting == 0) {
			return "running"
		}
	case store.Fixing:
		if r.Running || (r.LiveActive && r.Spinning && r.Waiting == 0) {
			return "fixing"
		}
	case store.Found:
		if (r.ModelActive || r.LiveActive) && r.Spinning && !r.ModelWaiting {
			if r.LivePlan != nil && isLiveStage(r.LivePlan.Stage, "hydrate", "hydrating") {
				return "hydrating"
			}
			if r.LivePlan != nil && isLiveStage(r.LivePlan.Stage, "plan", "planning") {
				return "planning"
			}
			return "triaging"
		}
	case store.Triaged:
		if (r.ModelActive || r.LiveActive) && r.Spinning && !r.ModelWaiting {
			if r.LivePlan != nil && isLiveStage(r.LivePlan.Stage, "hydrate", "hydrating") {
				return "hydrating"
			}
			return "planning"
		}
	}
	return string(r.State)
}

// DisplayStateClass returns the CSS class token matching DisplayState.
func (r Row) DisplayStateClass() string {
	switch r.DisplayState() {
	case "running", "hydrating", "triaging", "planning":
		return "running"
	default:
		return string(r.State)
	}
}

// HasPlan reports whether r waits for approval with a plan or open questions
// on its page.
func (r Row) HasPlan() bool {
	return r.State == store.Approval && (r.Plan != "" || len(r.Questions) > 0)
}

func (r Row) retryPending() bool {
	return (r.State == store.Queued || r.State == store.Published) && !r.RetryAfter.IsZero()
}

func (r Row) live() bool {
	return r.Running || r.Spinning || r.Waiting > 0 || r.LiveActive || r.ModelActive || r.ModelWaiting || r.ApprovedPending || r.PassLive || r.RetryIn != "" || r.retryPending()
}

// HasWorkerRun reports whether r kept a worker task run.
func (r Row) HasWorkerRun() bool {
	_, ok := r.LastWorkerRun()
	return ok
}

// StageRuns reports how many pre-worker stage turns ran for r.
func (r Row) StageRuns() int {
	n := 0
	for _, run := range r.Runs {
		if run.TaskID == "" {
			n++
		}
	}
	return n
}

// DisplayTokens returns total input and output tokens across r's runs, falling
// back from Total to kept Runs and then r.Tokens while preserving any legacy
// contribution added during live overlay.
func (r Row) DisplayTokens() int64 {
	if t := r.Total.Usage.Input + r.Total.Usage.Output; t > 0 {
		return t + r.liveLegacyTokens
	}
	var sum int64
	for _, run := range r.Runs {
		sum += run.Usage.Input + run.Usage.Output
	}
	if sum > 0 {
		return sum + r.liveLegacyTokens
	}
	return r.Tokens + r.liveLegacyTokens
}

// DisplayReviewStats returns CodeRabbit CLI and PR review telemetry for r,
// falling back from Total to kept Runs and preserving legacy Reviews counts
// that predate ReviewStats.
func (r Row) DisplayReviewStats() task.ReviewStats {
	var sum task.ReviewStats
	if r.Total.ReviewStats.HasActivity() {
		sum = r.Total.ReviewStats
	} else {
		for _, run := range r.Runs {
			sum.Add(run.ReviewStats)
		}
	}
	legacyCLI := r.Total.Reviews
	if legacyCLI == 0 {
		for _, run := range r.Runs {
			legacyCLI += run.Reviews
		}
	}
	if legacyCLI == 0 {
		legacyCLI = r.Reviews
	}
	if sum.CLIReviews < legacyCLI {
		sum.CLIReviews = legacyCLI
	}
	return sum
}

// Can says whether the owner can retry r, reset r to start over, continue it
// from its saved patch, approve it, pick its model, cancel it, drop it or its
// pull request, or re-adopt it from the page, as the orchestrator would allow it.
func (r Row) Can(kind string) bool {
	switch kind {
	case "retry", "reset":
		return (r.State == store.Waiting || r.State == store.Declined) && r.PR == 0
	case "continue":
		return r.State == store.Waiting && r.PR == 0 && r.HasWorkerRun() && !r.Pruned && r.Continuable
	case "approve":
		return r.State == store.Approval && r.HasAsked() && !r.ApprovedLocally
	case "model":
		return r.State != store.Merged && r.State != store.Closed && r.State != store.Dropped
	case "cancel":
		// A task queued or running, or a record waiting on or running triage/planning.
		return r.State == store.Found || r.State == store.Triaged || (r.State == store.Queued && r.Task.Kind == task.KindNew) || (r.State == store.Fixing && r.Task.Kind == task.KindResolve)
	case "drop":
		return !r.State.Final() && r.State != store.Dropped
	case "adopt":
		return r.State == store.Dropped && r.PR > 0
	}
	return false
}

func isFinishedState(s store.State) bool {
	return s == store.Merged || s == store.Closed || s == store.Declined
}

func activeTaskID(rec store.Record, snap queue.Snapshot) string {
	pending := make([]string, len(snap.Pending))
	for i, e := range snap.Pending {
		pending[i] = strings.ToLower(e.TaskID)
	}
	claimed := make([]string, len(snap.Claimed))
	for i, e := range snap.Claimed {
		claimed[i] = strings.ToLower(e.TaskID)
	}
	done := make([]string, len(snap.Done))
	for i, e := range snap.Done {
		done[i] = strings.ToLower(e.TaskID)
	}
	return activeTaskIDWithDone(rec.ID, rec.Task.ID, rec.PR, rec.Ticket.Repo, rec.State == store.Fixing, pending, claimed, done)
}

func (p *Page) buildRow(rec store.Record, snap queue.Snapshot, qerr error) Row {
	row := Row{Record: rec, Key: p.Key, Now: p.now()}
	if rec.State == store.Waiting && rec.PR == 0 && row.HasWorkerRun() && !rec.Pruned {
		row.Continuable = p.CanContinue == nil || p.CanContinue(rec)
	}
	resolvedID := rec.Task.ID
	if rec.State == store.Queued || rec.State == store.Fixing {
		if id := activeTaskID(rec, snap); id != "" {
			resolvedID = id
		}
	}
	if tid := strings.ToLower(resolvedID); tid != "" {
		for i, e := range snap.Pending {
			if e.TaskID == tid {
				row.Waiting = i + 1
			}
		}
		for _, e := range snap.Claimed {
			row.Running = row.Running || e.TaskID == tid
		}
		if !row.Running && row.Waiting == 0 && (rec.State == store.Queued || rec.State == store.Fixing) {
			for _, e := range snap.Done {
				if e.TaskID == tid {
					row.Done = true
					row.DoneTaskID = resolvedID
					break
				}
			}
		}
	}
	canCooldown := !row.Running && !row.Done && row.Waiting == 0 && (rec.State == store.Queued || rec.State == store.Published)
	if canCooldown {
		row.RetryIn = RetryCooldown(row.Now, rec.RetryAfter)
	}
	switch rec.State {
	case store.Queued, store.Fixing:
		row.Spinning = row.Running || (row.Done && !snap.Paused && qerr == nil)
		if !row.Done && row.RetryIn == "" && p.Progress != nil && resolvedID != "" && (row.Running || (rec.RetryAfter.IsZero() && row.Waiting == 0)) {
			prog, found, perr := p.Progress(resolvedID)
			if perr != nil {
				row.ProgressProblem = "Live run progress can't be read: " + perr.Error()
			} else if found {
				cp := prog
				row.LiveRun = &cp
				row.LiveActive = true
				row.LiveText, row.LiveBudget, row.LiveDetail = FormatRunSummary(row.Now, prog)
				if row.Running || !snap.Paused {
					row.Spinning = true
				}
			}
		}
	case store.Approval:
		row.ApprovedPending = rec.ApprovedLocally && !snap.Paused && qerr == nil
	case store.Planned, store.Verified:
		row.Spinning = !snap.Paused && qerr == nil
	case store.Found, store.Triaged:
		if p.PlanProgress != nil {
			pp, found, perr := p.PlanProgress(rec.ID)
			if perr != nil {
				row.ProgressProblem = "Live planning progress can't be read: " + perr.Error()
			} else if found {
				cp := pp
				row.LivePlan = &cp
				row.LiveActive = true
				row.LiveText, row.LiveBudget = FormatPlanSummary(row.Now, pp)
			}
		}
		p.setModelStatus(&row, snap, qerr)
	}
	return row
}

const (
	liveClockSkew         = time.Hour
	maxPageRunSeconds     = 24 * 60 * 60
	maxPageReviewFindings = 1000
)

// overlayLiveRun projects an active live worker progress snapshot onto a cloned
// Runs slice on row so /record/<id>'s Runs table and DisplayTokens match
// /record/<id>/left's live progress between orchestrator passes.
func overlayLiveRun(row *Row, prog RunProgress) {
	taskID := prog.TaskID
	if taskID == "" {
		taskID = row.Task.ID
	}
	if taskID == "" {
		return
	}
	if prog.TaskID != "" && row.Task.ID != "" && !strings.EqualFold(prog.TaskID, row.Task.ID) {
		return
	}
	if !row.Task.Issued.IsZero() && !prog.Issued.IsZero() && !prog.Issued.Equal(row.Task.Issued) {
		return
	}
	if !row.Task.Issued.IsZero() && prog.Issued.IsZero() {
		if (!prog.StartedAt.IsZero() && prog.StartedAt.Before(row.Task.Issued)) || (!prog.UpdatedAt.IsZero() && prog.UpdatedAt.Before(row.Task.Issued)) {
			return
		}
	}
	if !prog.UpdatedAt.IsZero() && prog.UpdatedAt.After(row.Now.Add(liveClockSkew)) {
		return
	}
	if prog.Stage == string(task.StageCloning) || prog.Stage == string(task.StageSetup) {
		return
	}
	postAgent := prog.Stage == string(task.StageChecks) || prog.Stage == string(task.StageReview)
	hasActivity := len(prog.Rounds) > 0 || prog.TotalTokens > 0 || hasNonZeroUsage(prog.Usage) || prog.RoundTokens > 0 || hasNonZeroUsage(prog.RoundUsage) || prog.StepIndex != nil || prog.StepTool != "" || prog.StepBreadcrumb != ""
	if !postAgent && !hasActivity {
		return
	}
	b := row.Task.Budget
	spend := 2 * b.Tokens()
	u := clampPageUsage(prog.Usage, spend)
	tokens := min(max(prog.TotalTokens, 0), spend)
	rounds := min(max(max(prog.Round, len(prog.Rounds)), 0), b.MaxRounds())
	agentSec := clampPageSeconds(prog.AgentSeconds)
	checkSec := clampPageSeconds(prog.CheckSeconds)
	reviewSec := clampPageSeconds(prog.ReviewSeconds)
	if len(prog.Rounds) > 0 && (u == (task.Usage{}) || agentSec == 0 || checkSec == 0 || reviewSec == 0) {
		ru, rt, ra, rc, rr := sumPageProgressRounds(prog.Rounds, b)
		if u == (task.Usage{}) {
			u = ru
			if tokens == 0 {
				tokens = rt
			}
		}
		if agentSec == 0 {
			agentSec = ra
		}
		if checkSec == 0 {
			checkSec = rc
		}
		if reviewSec == 0 {
			reviewSec = rr
		}
	}
	if tokens == 0 && (u.Input > 0 || u.Output > 0) {
		tokens = min(u.Input+u.Output, spend)
	}
	reviews := min(max(prog.ReviewsUsed, 0), b.Reviews())
	rs := clampPageReviewStats(prog.ReviewStats, reviews, b)
	at := prog.UpdatedAt
	if at.IsZero() || at.After(row.Now) {
		at = row.Now
	}
	issued := prog.Issued
	if issued.IsZero() {
		issued = row.Task.Issued
	}
	if issued.IsZero() {
		issued = prog.StartedAt
	}
	stage := "run"
	if row.State == store.Fixing || row.Task.Kind == task.KindResolve {
		stage = "fix"
	}
	mode := cutPage(plain(prog.Mode), 40)
	if mode == "" {
		mode = cutPage(plain(row.Task.PassMode()), 40)
	}
	model := task.Model{
		ID:     cutPage(plain(prog.Model.ID), 100),
		Label:  cutPage(plain(prog.Model.Label), 100),
		Effort: cutPage(plain(prog.Model.Effort), 40),
	}
	if model.ID == "" && row.Task.Budget.Model != "" {
		model.ID = cutPage(plain(row.Task.Budget.Model), 100)
	}
	stageLabel := cutPage(plain(prog.Stage), 20)
	if stageLabel == "" {
		stageLabel = string(task.StageAgent)
	}
	liveRun := store.Run{
		TaskID:        taskID,
		Issued:        issued,
		FinishedAt:    at,
		InProgress:    true,
		Outcome:       "running (" + stageLabel + ")",
		Model:         model,
		Rounds:        rounds,
		Tokens:        tokens,
		Usage:         u,
		Reviews:       reviews,
		ReviewStats:   rs,
		Stage:         stage,
		Mode:          mode,
		Why:           cutPage(plain(row.ModelWhy), 200),
		AgentSeconds:  agentSec,
		CheckSeconds:  checkSec,
		ReviewSeconds: reviewSec,
	}
	priorTotal := row.Total.Usage.Input + row.Total.Usage.Output
	var priorRunsStructured int64
	var prevMatchTokens int64
	var prevMatchIn, prevMatchOut int64
	for _, existing := range row.Runs {
		if existing.TaskID != "" && !existing.Issued.IsZero() && strings.EqualFold(existing.TaskID, liveRun.TaskID) && existing.Issued.Equal(liveRun.Issued) {
			if !existing.InProgress {
				return
			}
			prevMatchTokens = max(existing.Tokens, 0)
			prevMatchIn = max(existing.Usage.Input, 0)
			prevMatchOut = max(existing.Usage.Output, 0)
			continue
		}
		priorRunsStructured += existing.Usage.Input + existing.Usage.Output
	}
	row.Runs = slices.Clone(row.Runs)
	row.UpsertRun(liveRun)
	afterTotal := row.Total.Usage.Input + row.Total.Usage.Output
	mergedStructured := max(prevMatchIn, liveRun.Usage.Input) + max(prevMatchOut, liveRun.Usage.Output)
	mergedTokens := max(prevMatchTokens, liveRun.Tokens)
	liveUnattributed := max(mergedTokens-mergedStructured, 0)
	switch {
	case priorTotal > 0:
		row.liveLegacyTokens = liveUnattributed
	case afterTotal > 0:
		if priorRunsStructured > 0 {
			row.liveLegacyTokens = priorRunsStructured + liveUnattributed
		} else {
			row.liveLegacyTokens = max(row.Tokens-prevMatchTokens, 0) + liveUnattributed
		}
	case priorRunsStructured > 0 || mergedStructured > 0:
		row.liveLegacyTokens = liveUnattributed
	default:
		row.liveLegacyTokens = max(liveRun.Tokens-prevMatchTokens, 0)
	}
}

func sumPageProgressRounds(rounds []RoundSummary, b task.Budget) (u task.Usage, tokens int64, agentSec, checkSec, reviewSec float64) {
	spend := 2 * b.Tokens()
	kept := rounds[:min(len(rounds), b.MaxRounds())]
	for _, rd := range kept {
		ru := clampPageUsage(rd.Usage, spend)
		u.Input += ru.Input
		u.Output += ru.Output
		u.Thinking += ru.Thinking
		u.CacheRead += ru.CacheRead
		tokens += min(max(rd.Tokens, 0), spend)
		agentSec += clampPageSeconds(rd.AgentSeconds)
		for _, c := range rd.Checks {
			checkSec += clampPageSeconds(c.Took.Seconds())
		}
		if rd.Review != nil {
			reviewSec += clampPageSeconds(rd.Review.Seconds)
		}
	}
	u = clampPageUsage(u, spend)
	tokens = min(tokens, spend)
	return u, tokens, clampPageSeconds(agentSec), clampPageSeconds(checkSec), clampPageSeconds(reviewSec)
}

func clampPageUsage(u task.Usage, spend int64) task.Usage {
	in := min(max(u.Input, 0), spend)
	out := min(max(u.Output, 0), spend)
	if out > spend-in {
		out = spend - in
	}
	return task.Usage{
		Input:     in,
		Output:    out,
		Thinking:  min(max(u.Thinking, 0), spend),
		CacheRead: min(max(u.CacheRead, 0), 100*spend),
	}
}

func clampPageSeconds(s float64) float64 {
	if math.IsNaN(s) || math.IsInf(s, 0) || s < 0 {
		return 0
	}
	return min(s, maxPageRunSeconds)
}

func clampPageReviewStats(rs task.ReviewStats, reviews int, b task.Budget) task.ReviewStats {
	capFindings := max(b.Reviews(), 1) * maxPageReviewFindings
	return task.ReviewStats{
		CLIReviews: reviews,
		Critical:   min(max(rs.Critical, 0), capFindings),
		Major:      min(max(rs.Major, 0), capFindings),
		Minor:      min(max(rs.Minor, 0), capFindings),
		Nitpick:    min(max(rs.Nitpick, 0), capFindings),
		Accepted:   min(max(rs.Accepted, 0), capFindings),
		Rejected:   min(max(rs.Rejected, 0), capFindings),
		Escalated:  min(max(rs.Escalated, 0), capFindings),
	}
}

func cutPage(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

func (p *Page) setModelStatus(row *Row, snap queue.Snapshot, qerr error) {
	if snap.Paused || qerr != nil {
		return
	}
	if row.LiveActive || (p.ModelInFlight != nil && p.ModelInFlight(row.ID)) {
		row.ModelActive = true
		row.Spinning = true
		return
	}
	if p.ModelWaiting != nil && p.ModelWaiting(row.ID) {
		row.ModelWaiting = true
		return
	}
	row.Spinning = true
}

func hasLiveRow(rows []Row) bool {
	for _, r := range rows {
		if r.live() {
			return true
		}
	}
	return false
}
