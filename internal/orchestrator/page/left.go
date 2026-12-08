package page

import (
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

// RunLeft is what a task's last run left for the owner to read, from the
// worker's outputs: its outcome and why, the agent's summary, its chronological
// rounds (each with checks, the end of a failing check's log, and any review's
// findings), the last round's agent step log on a non-publishable run without a
// failing check, and the patch. All of it is the worker's word, shown as text.
type RunLeft struct {
	TaskID        string
	Mode          string
	StartedAt     time.Time
	FinishedAt    time.Time
	Outcome       string
	Reason        string
	Summary       string
	Rounds        []RoundSummary
	Usage         task.Usage
	VerifiesUsed  int
	VerifySeconds float64
	VerifySummary *task.VerifySummary
	VerifyLog     string
	VerifyLogAt   string
	Steps         string // the end of the last round's agent step log, when no check failed
	StepsAt       string // where the agent's step log is
	Patch         string
	PatchCut      bool   // the patch ran past what is shown
	PatchAt       string // where the patch is, whole
	// Missing says what the outputs don't hold that the result names.
	Missing []string
}

// RoundSummary is one completed worker round's summary for display.
type RoundSummary struct {
	N            int
	AgentSeconds float64
	Tokens       int64
	Usage        task.Usage
	Checks       []LeftCheck
	Failed       string // the first check that failed in this round, if one did
	Tail         string // the end of its log
	TailAt       string // where its log is
	Review       *LeftReview
	Verdict      string
}

// LeftReview summarizes one completed CodeRabbit review pass in a round.
type LeftReview struct {
	Seconds    float64
	Clean      bool
	Blocking   int
	Filtered   int
	BySeverity map[string]int
	Incomplete string
	Findings   []LeftFinding
}

// LeftCheck is one check run during a round.
type LeftCheck struct {
	Name string
	OK   bool
	Took time.Duration
}

// LeftFinding is one CodeRabbit finding from a reviewed round.
type LeftFinding struct {
	Severity, File, Title string
	Line                  int
	Question              bool
}

// PassLeft is one archived completed worker pass read from a task's attempts archive.
type PassLeft struct {
	Seq  int
	Left RunLeft
}

// RunProgress is the scrubbed live snapshot of an active worker run.
type RunProgress struct {
	TaskID         string
	Issued         time.Time
	Repo           string
	Resume         bool
	Mode           string
	Model          task.Model
	SourceDir      string // "out.stage" or "out"
	StartedAt      time.Time
	UpdatedAt      time.Time
	MaxDuration    time.Duration
	Round          int
	MaxRounds      int
	ReviewsUsed    int
	MaxReviews     int
	VerifiesUsed   int
	MaxVerifies    int
	ReviewStats    task.ReviewStats
	CheckFixes     int
	MaxCheckFixes  int
	TotalTokens    int64
	MaxTokens      int64
	Usage          task.Usage
	RoundTokens    int64
	RoundUsage     task.Usage
	LastStepUsage  *task.Usage
	AgentSeconds   float64
	CheckSeconds   float64
	ReviewSeconds  float64
	VerifySeconds  float64
	Stage          string
	ConversationID string
	AgentReason    string
	StepIndex      *int
	StepState      string
	StepTool       string
	StepTarget     string
	StepBreadcrumb string
	CheckIndex     int
	CheckTotal     int
	CurrentCheck   string
	RoundChecks    []LeftCheck
	ReviewAttempt  int
	ReviewCounts   map[string]int
	ReviewFindings []LeftFinding
	VerifyAttempt  int
	VerifyPhase    string
	VerifyMessage  string
	Addressing     []task.ProgressItem
	RateLimitWait  string
	ActiveLog      string
	ActiveLogAt    string
	ActiveTail     string
	ActiveTailCut  bool
	Rounds         []RoundSummary
}

// PlanProgress is the scrubbed live snapshot of an active route, triage, or
// planning pass.
type PlanProgress struct {
	RecordID       string
	Stage          string
	StartedAt      time.Time
	UpdatedAt      time.Time
	StepLog        string
	StepIndex      *int
	StepTool       string
	StepBreadcrumb string
	Steps          string
	StepsAt        string
}

type multiPassView struct {
	TotalPasses   int
	StagePasses   int
	WorkerPasses  int
	TotalRounds   int
	TotalDuration string
	TotalTokens   string
	Items         []passSummaryItem
}

type passSummaryItem struct {
	Label   string
	Mode    string
	TaskID  string
	Outcome string
	Rounds  string
	Took    string
	Tokens  string
	Active  bool
}

// left shows what a record's last counted run left, and any live worker or
// planning progress in flight, read as the page is asked for it.
func (p *Page) left(w http.ResponseWriter, r *http.Request, id string) {
	row, ok := p.row(w, r, id)
	if !ok {
		return
	}
	if p.Hydration != nil {
		if info, err := p.Hydration(row.ID); err == nil {
			row.Hydration = info
		}
	}
	nowTime := p.now()
	data := map[string]any{"Key": p.Key, "Now": nowTime, "Row": row, "Setup": p.Setup != nil}
	recent := currentAttemptHistory(row.History)
	attemptRuns, hasReset := currentAttemptRuns(row.Runs, recent)
	var resetAt time.Time
	if hasReset && len(recent) > 0 {
		resetAt = recent[0].At
	}
	if row.Pruned {
		if mp := buildMultiPassView(nowTime, row, attemptRuns, mergeWorkerPasses(attemptRuns, nil), nil); mp.TotalPasses > 0 {
			data["MultiPass"] = &mp
		}
		data["Problem"] = "Its files were cleared some days after it finished, as every finished record's are. The record stays, with its history and its runs' figures."
		data["Workflow"] = BuildWorkflow(row, nil)
		p.render(w, http.StatusOK, "left", data)
		return
	}
	archived := p.loadAttemptPasses(row, attemptRuns, hasReset, resetAt)
	activeLive := reconcileLiveRun(row.LiveRun, archived)
	if row.LiveRun != nil && activeLive == nil {
		row.LiveRun = nil
	}
	mergedWorkers := mergeWorkerPassesWithLive(attemptRuns, archived, activeLive)
	pastPasses := buildPastPassViews(nowTime, archived, mergedWorkers)
	if len(pastPasses) > 0 {
		data["PastPasses"] = pastPasses
	}
	mp := buildMultiPassView(nowTime, row, attemptRuns, mergedWorkers, activeLive)
	if mp.TotalPasses > 0 {
		data["MultiPass"] = &mp
	}
	hasLive := false
	if activeLive != nil {
		lv := buildLiveView(nowTime, *activeLive, row.Running, row.Waiting)
		data["Live"] = &lv
		passNum := len(mergedWorkers) + 1
		ab := buildActiveRunBanner(nowTime, row, *activeLive, passNum)
		data["ActiveBanner"] = &ab
		hasLive = true
	} else if row.LivePlan != nil {
		pv := buildPlanView(nowTime, *row.LivePlan)
		data["LivePlan"] = &pv
		ab := buildActivePlanBanner(nowTime, *row.LivePlan)
		data["ActiveBanner"] = &ab
		hasLive = true
	}
	if row.ProgressProblem != "" {
		data["ProgressProblem"] = row.ProgressProblem
	}
	run, hasRun := row.LastWorkerRun()
	if row.Done && row.DoneTaskID != "" {
		if p.Left != nil {
			if l, err := p.Left(row.DoneTaskID); err == nil {
				if l.TaskID == "" {
					l.TaskID = row.DoneTaskID
				}
				if doneLeftMatchesAttempt(row, l) {
					fillLeftData(data, nowTime, row.ID, l)
					data["Workflow"] = BuildWorkflow(row, &l)
					data["LiveRefresh"] = hasLive || row.live()
					p.render(w, http.StatusOK, "left", data)
					return
				}
			}
		}
		if !hasRun || strings.EqualFold(run.TaskID, row.DoneTaskID) {
			data["Workflow"] = BuildWorkflow(row, nil)
			data["LiveRefresh"] = hasLive || row.live()
			p.render(w, http.StatusOK, "left", data)
			return
		}
	}
	if !hasRun {
		if !hasLive && row.ProgressProblem == "" {
			data["Problem"] = "It has no finished run to show yet."
		}
		data["Workflow"] = BuildWorkflow(row, nil)
		data["LiveRefresh"] = hasLive || row.live()
		p.render(w, http.StatusOK, "left", data)
		return
	}
	data["Run"] = run
	if p.Left == nil {
		data["Workflow"] = BuildWorkflow(row, nil)
	} else if l, err := p.Left(run.TaskID); err != nil {
		if arch, ok := matchingArchivedLeft(run, archived); ok {
			data["LeftFromArchive"] = true
			fillLeftData(data, nowTime, row.ID, arch)
			data["Workflow"] = BuildWorkflow(row, &arch)
		} else {
			data["Problem"] = "What its last run left can't be read: " + err.Error()
			data["Workflow"] = BuildWorkflow(row, nil)
		}
	} else {
		fillLeftData(data, nowTime, row.ID, l)
		data["Workflow"] = BuildWorkflow(row, &l)
	}
	data["LiveRefresh"] = hasLive || row.live()
	p.render(w, http.StatusOK, "left", data)
}

func matchingArchivedLeft(run store.Run, archived []PassLeft) (RunLeft, bool) {
	for i := len(archived) - 1; i >= 0; i-- {
		l := archived[i].Left
		if !strings.EqualFold(l.TaskID, run.TaskID) {
			continue
		}
		if run.FinishedAt.IsZero() || (!l.FinishedAt.IsZero() && l.FinishedAt.Equal(run.FinishedAt)) {
			return l, true
		}
	}
	return RunLeft{}, false
}

func (p *Page) loadAttemptPasses(row Row, attemptRuns []store.Run, hasReset bool, resetAt time.Time) []PassLeft {
	if p.TaskPasses == nil {
		return nil
	}
	var ids []string
	seen := map[string]bool{}
	add := func(id string) {
		low := strings.ToLower(strings.TrimSpace(id))
		if low == "" || seen[low] {
			return
		}
		seen[low] = true
		ids = append(ids, id)
	}
	for _, r := range attemptRuns {
		add(r.TaskID)
	}
	if !hasReset || row.State != store.Found {
		add(row.Task.ID)
		add(row.DoneTaskID)
	}
	var out []PassLeft
	for _, id := range ids {
		got, err := p.TaskPasses(id)
		if err != nil {
			continue
		}
		for _, pl := range got {
			if hasReset && !resetAt.IsZero() && !pl.Left.FinishedAt.IsZero() && !pl.Left.FinishedAt.After(resetAt) {
				continue
			}
			if pl.Left.TaskID == "" {
				pl.Left.TaskID = id
			}
			out = append(out, pl)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		ti := passOrderTime(out[i].Left)
		tj := passOrderTime(out[j].Left)
		if !ti.Equal(tj) {
			return ti.Before(tj)
		}
		if !out[i].Left.FinishedAt.Equal(out[j].Left.FinishedAt) {
			return out[i].Left.FinishedAt.Before(out[j].Left.FinishedAt)
		}
		return out[i].Seq < out[j].Seq
	})
	return out
}

func passOrderTime(l RunLeft) time.Time {
	if !l.StartedAt.IsZero() {
		return l.StartedAt
	}
	return l.FinishedAt
}

type mergedWorkerPass struct {
	run     *store.Run
	archive *PassLeft
	orderAt time.Time
	seq     int
	origIdx int
}

func reconcileLiveRun(live *RunProgress, archived []PassLeft) *RunProgress {
	if live == nil || live.StartedAt.IsZero() {
		return live
	}
	for _, pl := range archived {
		if !strings.EqualFold(pl.Left.TaskID, live.TaskID) {
			continue
		}
		if !pl.Left.StartedAt.IsZero() && pl.Left.StartedAt.Equal(live.StartedAt) {
			return nil
		}
	}
	return live
}

func mergeWorkerPasses(attemptRuns []store.Run, archived []PassLeft) []mergedWorkerPass {
	return mergeWorkerPassesWithLive(attemptRuns, archived, nil)
}

func mergeWorkerPassesWithLive(attemptRuns []store.Run, archived []PassLeft, activeLive *RunProgress) []mergedWorkerPass {
	matchedRun := make([]bool, len(attemptRuns))
	var out []mergedWorkerPass
	for i := range archived {
		pl := archived[i]
		var match *store.Run
		if !pl.Left.FinishedAt.IsZero() {
			for j := range attemptRuns {
				if matchedRun[j] || attemptRuns[j].TaskID == "" || attemptRuns[j].InProgress || attemptRuns[j].FinishedAt.IsZero() {
					continue
				}
				if strings.EqualFold(attemptRuns[j].TaskID, pl.Left.TaskID) && attemptRuns[j].FinishedAt.Equal(pl.Left.FinishedAt) {
					matchedRun[j] = true
					rCopy := attemptRuns[j]
					match = &rCopy
					break
				}
			}
		}
		if match == nil {
			for j := len(attemptRuns) - 1; j >= 0; j-- {
				if matchedRun[j] || attemptRuns[j].TaskID == "" || !attemptRuns[j].InProgress || inProgressMatchesLive(attemptRuns[j], activeLive) {
					continue
				}
				if strings.EqualFold(attemptRuns[j].TaskID, pl.Left.TaskID) && !attemptRuns[j].Issued.IsZero() && !pl.Left.FinishedAt.IsZero() && !pl.Left.FinishedAt.Before(attemptRuns[j].Issued) {
					matchedRun[j] = true
					rCopy := attemptRuns[j]
					match = &rCopy
					break
				}
			}
		}
		plCopy := pl
		out = append(out, mergedWorkerPass{
			run:     match,
			archive: &plCopy,
			orderAt: passOrderTime(pl.Left),
			seq:     pl.Seq,
			origIdx: len(out),
		})
	}
	for j := range attemptRuns {
		if matchedRun[j] || attemptRuns[j].TaskID == "" {
			continue
		}
		if inProgressMatchesLive(attemptRuns[j], activeLive) {
			continue
		}
		rCopy := attemptRuns[j]
		out = append(out, mergedWorkerPass{
			run:     &rCopy,
			orderAt: rCopy.FinishedAt,
			origIdx: len(out),
		})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].orderAt.Equal(out[j].orderAt) {
			return out[i].orderAt.Before(out[j].orderAt)
		}
		if out[i].seq != out[j].seq {
			return out[i].seq < out[j].seq
		}
		return out[i].origIdx < out[j].origIdx
	})
	return out
}

func inProgressMatchesLive(run store.Run, live *RunProgress) bool {
	if !run.InProgress || live == nil || run.TaskID == "" || !strings.EqualFold(run.TaskID, live.TaskID) {
		return false
	}
	return !run.Issued.IsZero() && !live.Issued.IsZero() && run.Issued.Equal(live.Issued)
}

func inferWorkerPassMode(idx int, taskID, explicit string) string {
	if strings.TrimSpace(explicit) != "" {
		return explicit
	}
	if n := parseFixRoundFromID(taskID); n > 0 {
		return fmt.Sprintf("fix round %d", n)
	}
	if idx > 0 {
		return "continue"
	}
	return "implementing"
}

func activePassMode(row Row, prog RunProgress) string {
	if strings.TrimSpace(prog.Mode) != "" {
		return prog.Mode
	}
	if row.State == store.Fixing || row.Task.Kind == task.KindResolve {
		if row.Task.PR != nil && row.Task.PR.Round > 0 {
			return fmt.Sprintf("fix round %d", row.Task.PR.Round)
		}
		if n := parseFixRoundFromID(prog.TaskID); n > 0 {
			return fmt.Sprintf("fix round %d", n)
		}
		return "fix round"
	}
	if prog.Resume || prog.SourceDir == "out.stage" || row.Task.Resume {
		return "continue"
	}
	return "implementing"
}

func buildMultiPassView(nowTime time.Time, row Row, attemptRuns []store.Run, merged []mergedWorkerPass, activeLive *RunProgress) multiPassView {
	var mp multiPassView
	var totalDur time.Duration
	var totalUsage task.Usage

	addUsage := func(u task.Usage) {
		clamped := u.Clamp()
		if hasNonZeroUsage(clamped) {
			totalUsage.Input += clamped.Input
			totalUsage.Output += clamped.Output
			totalUsage.Thinking += clamped.Thinking
			totalUsage.CacheRead += clamped.CacheRead
		}
	}

	for _, r := range attemptRuns {
		if r.TaskID != "" {
			continue
		}
		stage := r.StageName()
		mp.StagePasses++
		mp.TotalRounds += max(r.Rounds, 0)
		durVal := time.Duration((r.AgentSeconds + r.CheckSeconds + r.ReviewSeconds + r.VerifySeconds) * float64(time.Second))
		if durVal > 0 {
			totalDur += durVal
		}
		addUsage(r.Usage)
		roundsText := "—"
		if r.Rounds > 0 {
			roundsText = strconv.Itoa(r.Rounds)
		}
		mp.Items = append(mp.Items, passSummaryItem{
			Label:   stagePassLabel(stage),
			Mode:    stage,
			Outcome: defaultDash(r.Outcome),
			Rounds:  roundsText,
			Took:    formatOptDur(durVal),
			Tokens:  defaultDash(formatUsageLine(r.Usage)),
		})
	}

	for i, mw := range merged {
		mp.WorkerPasses++
		if mw.archive != nil {
			l := mw.archive.Left
			mp.TotalRounds += len(l.Rounds)
			var durVal time.Duration
			if !l.StartedAt.IsZero() && !l.FinishedAt.IsZero() && l.FinishedAt.After(l.StartedAt) {
				durVal = l.FinishedAt.Sub(l.StartedAt)
			} else {
				for _, rs := range l.Rounds {
					durVal += roundDuration(rs)
				}
			}
			if durVal > 0 {
				totalDur += durVal
			}
			lu := passUsage(l, mw.run)
			addUsage(lu)
			mode := l.Mode
			if mode == "" && mw.run != nil {
				mode = mw.run.Mode
			}
			mode = inferWorkerPassMode(i, l.TaskID, mode)
			roundsText := "—"
			if len(l.Rounds) > 0 {
				roundsText = strconv.Itoa(len(l.Rounds))
			}
			mp.Items = append(mp.Items, passSummaryItem{
				Label:   fmt.Sprintf("Pass %d", mp.WorkerPasses),
				Mode:    mode,
				TaskID:  l.TaskID,
				Outcome: defaultDash(l.Outcome),
				Rounds:  roundsText,
				Took:    formatOptDur(durVal),
				Tokens:  defaultDash(formatUsageLine(lu)),
			})
			continue
		}
		r := *mw.run
		mp.TotalRounds += max(r.Rounds, 0)
		durVal := time.Duration((r.AgentSeconds + r.CheckSeconds + r.ReviewSeconds + r.VerifySeconds) * float64(time.Second))
		if durVal > 0 {
			totalDur += durVal
		}
		addUsage(r.Usage)
		roundsText := "—"
		if r.Rounds > 0 {
			roundsText = strconv.Itoa(r.Rounds)
		}
		mp.Items = append(mp.Items, passSummaryItem{
			Label:   fmt.Sprintf("Pass %d", mp.WorkerPasses),
			Mode:    inferWorkerPassMode(i, r.TaskID, r.Mode),
			TaskID:  r.TaskID,
			Outcome: defaultDash(r.Outcome),
			Rounds:  roundsText,
			Took:    formatOptDur(durVal),
			Tokens:  defaultDash(formatUsageLine(r.Usage)),
		})
	}

	if activeLive != nil {
		prog := *activeLive
		mp.WorkerPasses++
		activeRounds := max(prog.Round, len(prog.Rounds))
		mp.TotalRounds += activeRounds
		var elapsed time.Duration
		if !prog.StartedAt.IsZero() {
			elapsed = nowTime.Sub(prog.StartedAt)
			if elapsed < 0 {
				elapsed = 0
			}
			totalDur += elapsed
		}
		addUsage(prog.Usage)
		roundsText := "running"
		if activeRounds > 0 {
			roundsText = fmt.Sprintf("round %d", activeRounds)
		}
		mp.Items = append(mp.Items, passSummaryItem{
			Label:   fmt.Sprintf("Pass %d", mp.WorkerPasses),
			Mode:    activePassMode(row, prog),
			TaskID:  prog.TaskID,
			Outcome: "running (" + defaultDash(prog.Stage) + ")",
			Rounds:  roundsText,
			Took:    formatOptDur(elapsed),
			Tokens:  defaultDash(formatUsageLine(prog.Usage)),
			Active:  true,
		})
	} else if row.LivePlan != nil {
		pp := *row.LivePlan
		stage := pp.Stage
		if stage == "" {
			stage = "planning"
		}
		mp.StagePasses++
		var elapsed time.Duration
		if !pp.StartedAt.IsZero() {
			elapsed = nowTime.Sub(pp.StartedAt)
			if elapsed < 0 {
				elapsed = 0
			}
			totalDur += elapsed
		}
		mp.Items = append(mp.Items, passSummaryItem{
			Label:   stagePassLabel(stage),
			Mode:    stage,
			Outcome: "running",
			Rounds:  "—",
			Took:    formatOptDur(elapsed),
			Tokens:  "—",
			Active:  true,
		})
	}

	mp.TotalPasses = len(mp.Items)
	mp.TotalDuration = formatOptDur(totalDur)
	mp.TotalTokens = defaultDash(formatUsageLine(totalUsage))
	return mp
}

func leftUsageTotal(l RunLeft) task.Usage {
	u := l.Usage.Clamp()
	if hasNonZeroUsage(u) {
		return u
	}
	var roundUsage task.Usage
	for _, r := range l.Rounds {
		ru := r.Usage.Clamp()
		roundUsage.Input += ru.Input
		roundUsage.Output += ru.Output
		roundUsage.Thinking += ru.Thinking
		roundUsage.CacheRead += ru.CacheRead
	}
	return roundUsage
}

func passUsage(l RunLeft, run *store.Run) task.Usage {
	u := leftUsageTotal(l)
	if !hasNonZeroUsage(u) && run != nil {
		u = run.Usage.Clamp()
	}
	return u
}

func stagePassLabel(stage string) string {
	switch stage {
	case store.StageHydrate, task.StageHydrating:
		return "Hydrate"
	case store.StageRoute, task.StageRouting:
		return "Route"
	case store.StageTriage, task.StageTriaging:
		return "Triage"
	case store.StagePlan, task.StagePlanning:
		return "Plan"
	default:
		return stage
	}
}

func formatOptDur(d time.Duration) string {
	if d <= 0 {
		return "—"
	}
	return briefDur(d)
}

func fillLeftData(data map[string]any, nowTime time.Time, recordID string, l RunLeft) {
	data["Left"] = &l
	if tok := formatLeftTokens(l); tok != "" {
		data["FinishedTokens"] = tok
	}
	if len(l.Rounds) > 0 {
		data["FinishedRounds"] = buildRoundRows(nowTime, l.Rounds, nil)
		data["FinishedRoundsMeta"] = formatRoundsMeta(l)
	}
	if ch := buildCheckHistory(l.Rounds, disclosurePrefixLeft, logPrefixCurrent); ch != nil {
		data["CheckHistory"] = ch
	}
	if rh := buildReviewHistory(l.Rounds, disclosurePrefixLeft); rh != nil {
		data["ReviewHistory"] = rh
	}
	if l.Patch != "" {
		data["PatchDisclosureKey"] = patchDisclosureKey(recordID)
		if stats := summarizePatch(l.Patch); stats.HasStats {
			data["PatchStats"] = stats
		}
	}
}

func roundFailedCheck(rs RoundSummary) string {
	if rs.Failed != "" {
		return rs.Failed
	}
	for _, c := range rs.Checks {
		if !c.OK {
			return c.Name
		}
	}
	return ""
}

func lastRoundChecks(l *RunLeft) []LeftCheck {
	if l == nil || len(l.Rounds) == 0 {
		return nil
	}
	return l.Rounds[len(l.Rounds)-1].Checks
}

func lastRoundFailed(l *RunLeft) string {
	if l == nil || len(l.Rounds) == 0 {
		return ""
	}
	return roundFailedCheck(l.Rounds[len(l.Rounds)-1])
}

func hasAnyChecks(l *RunLeft) bool {
	if l == nil {
		return false
	}
	for _, r := range l.Rounds {
		if len(r.Checks) > 0 || r.Failed != "" || r.Tail != "" {
			return true
		}
	}
	return false
}

func hasAnyReview(l *RunLeft) bool {
	if l == nil {
		return false
	}
	for _, r := range l.Rounds {
		if r.Review != nil {
			return true
		}
	}
	return false
}
