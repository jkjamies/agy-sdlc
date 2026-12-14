package page

import (
	"fmt"
	"math"
	"net/url"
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

// IdentityMap maps account IDs to GitHub owner handles and repository names to
// their bound account ID and OWNER/REPO full name.
type IdentityMap struct {
	AccountOwners map[string]string
	RepoAccounts  map[string]string
	RepoFullNames map[string]string
}

// Resolve returns the resolved GitHub account ID, @owner login (without @),
// and OWNER/REPO full name for a record.
func (m IdentityMap) Resolve(accountID, repo string) (account, owner, fullName string) {
	account = accountID
	if account == "" {
		account = m.RepoAccounts[repo]
	}
	if account != "" {
		owner = m.AccountOwners[account]
	}
	fullName = m.RepoFullNames[repo]
	return account, owner, fullName
}

// ResolveRecord returns the resolved GitHub account ID, @owner login (without
// @), and OWNER/REPO full name for rec, preferring the repository identity
// persisted on rec (Task.RepoConfig or PRURL) over the current alias map.
func (m IdentityMap) ResolveRecord(rec store.Record) (account, owner, fullName string) {
	acct := rec.Account
	if acct == "" {
		acct = rec.Task.RepoConfig.Account
	}
	account, owner, fullName = m.Resolve(acct, rec.Ticket.Repo)
	if own := recordFullName(rec); own != "" {
		fullName = own
	}
	return account, owner, fullName
}

func recordFullName(rec store.Record) string {
	if full := strings.TrimSpace(rec.Task.RepoConfig.FullName); validRepoFullName(full) {
		return full
	}
	if full := fullNameFromPRURL(rec.PRURL); full != "" {
		return full
	}
	if full := fullNameFromCloneURL(rec.Task.RepoConfig.CloneURL); full != "" {
		return full
	}
	return ""
}

func validRepoFullName(s string) bool {
	owner, repo, ok := strings.Cut(s, "/")
	return ok && isRepoSegment(owner) && isRepoSegment(repo)
}

func isRepoSegment(s string) bool {
	if s == "" || s == "." || s == ".." {
		return false
	}
	for i := range len(s) {
		c := s[i]
		alnum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if !alnum && c != '-' && c != '_' && c != '.' {
			return false
		}
	}
	return true
}

func fullNameFromPRURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return ""
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) < 4 || parts[2] != "pull" || parts[3] == "" {
		return ""
	}
	for i := range len(parts[3]) {
		if parts[3][i] < '0' || parts[3][i] > '9' {
			return ""
		}
	}
	if !isRepoSegment(parts[0]) || !isRepoSegment(parts[1]) {
		return ""
	}
	return parts[0] + "/" + parts[1]
}

func fullNameFromCloneURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "./") || strings.HasPrefix(raw, "../") {
		return ""
	}
	var pathPart string
	if strings.Contains(raw, "://") {
		u, err := url.Parse(raw)
		if err != nil || u.Host == "" {
			return ""
		}
		switch strings.ToLower(u.Scheme) {
		case "https", "http", "ssh", "git+ssh", "ssh+git":
			pathPart = u.Path
		default:
			return ""
		}
	} else {
		rest := raw
		if at := strings.IndexByte(raw, '@'); at > 0 && !strings.ContainsAny(raw[:at], "/:") {
			rest = raw[at+1:]
		}
		if strings.HasPrefix(rest, "[") {
			closeIdx := strings.Index(rest, "]:")
			if closeIdx <= 1 {
				return ""
			}
			pathPart = rest[closeIdx+2:]
		} else {
			colon := strings.IndexByte(rest, ':')
			if colon <= 0 || strings.Contains(rest[:colon], "/") || strings.HasPrefix(rest[colon:], "::") {
				return ""
			}
			pathPart = rest[colon+1:]
		}
	}
	pathPart = strings.TrimSuffix(strings.Trim(pathPart, "/"), ".git")
	if validRepoFullName(pathPart) {
		return pathPart
	}
	return ""
}

// Row is one record as the page lists it.
type Row struct {
	store.Record
	AccountID       string // resolved GitHub account ID
	AccountOwner    string // resolved GitHub handle (without @)
	RepoFullName    string // resolved OWNER/REPO when known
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
			if r.LivePlan != nil && isLiveStage(r.LivePlan.Stage, store.StageHydrate, task.StageHydrating) {
				return task.StageHydrating
			}
			return task.StageTriaging
		}
	case store.Triaged:
		if (r.ModelActive || r.LiveActive) && r.Spinning && !r.ModelWaiting {
			if r.LivePlan != nil && isLiveStage(r.LivePlan.Stage, store.StageHydrate, task.StageHydrating) {
				return task.StageHydrating
			}
			return task.StagePlanning
		}
	case store.Published:
		if r.PRReview != nil && r.PRReview.Status != "" {
			return humanReviewDisplayState(r.PRReview)
		}
	}
	return string(r.State)
}

func humanReviewDisplayState(pr *store.PRReview) string {
	switch pr.Status {
	case store.ReviewStatusDraft:
		return "draft"
	case store.ReviewStatusWaitingForReview:
		return "waiting for review"
	case store.ReviewStatusChangesRequested:
		return "changes requested"
	case store.ReviewStatusUnbackedThreads:
		if pr.UnbackedThreads == 1 {
			return "1 unbacked thread"
		}
		return fmt.Sprintf("%d unbacked threads", pr.UnbackedThreads)
	case store.ReviewStatusNewComment:
		return "new comment"
	case store.ReviewStatusReadyToMerge:
		return "ready to merge"
	default:
		return string(store.Published)
	}
}

// DisplayStateClass returns the CSS class token matching DisplayState.
func (r Row) DisplayStateClass() string {
	if r.State == store.Published && r.PRReview != nil && r.PRReview.Status != "" {
		switch r.PRReview.Status {
		case store.ReviewStatusDraft:
			return "draft"
		case store.ReviewStatusWaitingForReview:
			return "waiting-review"
		case store.ReviewStatusChangesRequested:
			return "changes-requested"
		case store.ReviewStatusUnbackedThreads:
			return "unbacked-threads"
		case store.ReviewStatusNewComment:
			return "new-comment"
		case store.ReviewStatusReadyToMerge:
			return "ready-to-merge"
		}
	}
	switch r.DisplayState() {
	case "running", task.StageHydrating, task.StageTriaging, task.StagePlanning:
		return "running"
	case string(store.Reproducing):
		return "reproducing"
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
// back from Total.Usage to kept Runs.
func (r Row) DisplayTokens() int64 {
	if u := r.Total.Usage.Clamp(); u.Input+u.Output > 0 {
		return u.Input + u.Output
	}
	var sum int64
	for _, run := range r.Runs {
		sum += run.Tokens()
	}
	return sum
}

// DisplayReviewStats returns structured CodeRabbit CLI and PR review telemetry
// for r, falling back from Total.ReviewStats to kept Runs.
func (r Row) DisplayReviewStats() task.ReviewStats {
	if r.Total.ReviewStats.HasActivity() {
		return r.Total.ReviewStats
	}
	var sum task.ReviewStats
	for _, run := range r.Runs {
		sum.Add(run.ReviewStats)
	}
	return sum
}

// Can says whether the owner can retry r, reset r to start over, continue it
// from its saved patch, approve it, pick its model, pause its active work,
// cancel a pre-PR ticket, drop a pull request, or re-adopt it from the page,
// as the orchestrator would allow it.
func (r Row) Can(kind string) bool {
	switch kind {
	case ActionRetry, ActionReset:
		return (r.State == store.Waiting || r.State == store.Declined) && r.PR == 0
	case ActionContinue:
		return r.State == store.Waiting && r.PR == 0 && r.HasWorkerRun() && !r.Pruned && r.Continuable
	case ActionApprove:
		return r.State == store.Approval && r.HasAsked() && !r.ApprovedLocally
	case ActionModel:
		return r.State != store.Merged && r.State != store.Closed && r.State != store.Dropped
	case ActionPauseRecord:
		// A task queued or running, or a record waiting on or running triage/planning.
		return r.State == store.Found || r.State == store.Triaged || (r.State == store.Queued && r.Task.Kind == task.KindNew) || (r.State == store.Fixing && r.Task.Kind == task.KindResolve)
	case ActionCancel:
		return !r.State.Final() && r.State != store.Dropped && r.PR == 0
	case ActionDrop:
		return !r.State.Final() && r.State != store.Dropped && r.PR > 0
	case ActionRetryRepro:
		return r.State == store.Waiting && r.PR == 0 && r.Repro != nil && r.Repro.Held()
	case ActionSkipRepro:
		return r.PR == 0 && ((r.State == store.Waiting && r.Repro != nil && r.Repro.Held()) || r.State == store.Reproducing)
	case ActionAdopt:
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
	return activeTaskIDWithDone(rec.ID, rec.Task.ID, rec.PR, rec.Ticket.Repo, rec.PRURL, rec.State == store.Fixing, pending, claimed, done)
}

func (p *Page) identityMap() IdentityMap {
	if p.Identity == nil {
		return IdentityMap{}
	}
	return p.Identity()
}

func (p *Page) buildRow(rec store.Record, snap queue.Snapshot, qerr error, idm IdentityMap) Row {
	acctID, acctOwner, fullName := idm.ResolveRecord(rec)
	row := Row{Record: rec, AccountID: acctID, AccountOwner: acctOwner, RepoFullName: fullName, Key: p.Key, Now: p.now()}
	if rec.State == store.Waiting && rec.PR == 0 && row.HasWorkerRun() && !rec.Pruned {
		row.Continuable = p.CanContinue == nil || p.CanContinue(rec)
	}
	resolvedID := rec.Task.ID
	if rec.State == store.Queued || rec.State == store.Fixing {
		if id := activeTaskID(rec, snap); id != "" {
			resolvedID = id
		}
	} else if rec.State == store.Reproducing && resolvedID == "" && rec.ID != "" {
		resolvedID = rec.ID + "-repro"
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
		if !row.Running && row.Waiting == 0 && (rec.State == store.Queued || rec.State == store.Fixing || rec.State == store.Reproducing) {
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
	case store.Queued, store.Fixing, store.Reproducing:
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
	maxPageStageRunes     = 20
	maxPageShortRunes     = 40
	maxPageModelNameRunes = 100
	maxPageWhyRunes       = 200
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
	hasActivity := len(prog.Rounds) > 0 || hasNonZeroUsage(prog.Usage) || hasNonZeroUsage(prog.RoundUsage) || prog.StepIndex != nil || prog.StepTool != "" || prog.StepBreadcrumb != ""
	if !postAgent && !hasActivity {
		return
	}
	b := row.Task.Budget
	spend := 2 * b.Tokens()
	u := clampPageUsage(prog.Usage, spend)
	rounds := min(max(max(prog.Round, len(prog.Rounds)), 0), b.MaxRounds())
	agentSec := clampPageSeconds(prog.AgentSeconds)
	checkSec := clampPageSeconds(prog.CheckSeconds)
	reviewSec := clampPageSeconds(prog.ReviewSeconds)
	if len(prog.Rounds) > 0 && (u == (task.Usage{}) || agentSec == 0 || checkSec == 0 || reviewSec == 0) {
		ru, ra, rc, rr := sumPageProgressRounds(prog.Rounds, b)
		if u == (task.Usage{}) {
			u = ru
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
	reviews := min(max(prog.ReviewsUsed, 0), 1)
	rs := clampPageReviewStats(prog.ReviewStats, reviews)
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
	stage := store.StageRun
	if row.State == store.Reproducing || row.Task.Kind == task.KindRepro {
		stage = store.StageRepro
	} else if row.State == store.Fixing || row.Task.Kind == task.KindResolve {
		stage = store.StageFix
	}
	mode := cutPage(plain(prog.Mode), maxPageShortRunes)
	if mode == "" {
		mode = cutPage(plain(row.Task.PassMode()), maxPageShortRunes)
	}
	model := task.Model{
		ID:     cutPage(plain(prog.Model.ID), maxPageModelNameRunes),
		Label:  cutPage(plain(prog.Model.Label), maxPageModelNameRunes),
		Effort: cutPage(plain(prog.Model.Effort), maxPageShortRunes),
	}
	if model.ID == "" && row.Task.Budget.Model != "" {
		model.ID = cutPage(plain(row.Task.Budget.Model), maxPageModelNameRunes)
	}
	stageLabel := cutPage(plain(prog.Stage), maxPageStageRunes)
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
		Usage:         u,
		ReviewStats:   rs,
		ReviewFixed:   countRoundReviewFixes(prog.Rounds, true, rounds) > 0,
		Stage:         stage,
		Mode:          mode,
		Why:           cutPage(plain(row.ModelWhy), maxPageWhyRunes),
		AgentSeconds:  agentSec,
		CheckSeconds:  checkSec,
		ReviewSeconds: reviewSec,
	}
	row.Runs = slices.Clone(row.Runs)
	row.UpsertRun(liveRun)
}

func sumPageProgressRounds(rounds []RoundSummary, b task.Budget) (u task.Usage, agentSec, checkSec, reviewSec float64) {
	spend := 2 * b.Tokens()
	kept := rounds[:min(len(rounds), b.MaxRounds())]
	for _, rd := range kept {
		ru := clampPageUsage(rd.Usage, spend)
		u.Input += ru.Input
		u.Output += ru.Output
		u.Thinking += ru.Thinking
		u.CacheRead += ru.CacheRead
		agentSec += clampPageSeconds(rd.AgentSeconds)
		for _, c := range rd.Checks {
			checkSec += clampPageSeconds(c.Took.Seconds())
		}
		if rd.Review != nil {
			reviewSec += clampPageSeconds(rd.Review.Seconds)
		}
	}
	u = clampPageUsage(u, spend)
	return u, clampPageSeconds(agentSec), clampPageSeconds(checkSec), clampPageSeconds(reviewSec)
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

func clampPageReviewStats(rs task.ReviewStats, reviews int) task.ReviewStats {
	capFindings := maxPageReviewFindings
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
