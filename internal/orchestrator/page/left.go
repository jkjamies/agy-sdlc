package page

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
)

// RunLeft is what a task's last run left for the owner to read, from the
// worker's outputs: its outcome and why, the agent's summary, its chronological
// rounds (each with checks, the end of a failing check's log, and any review's
// findings), the last round's agent step log on a non-publishable run without a
// failing check, and the patch. All of it is the worker's word, shown as text.
type RunLeft struct {
	TaskID              string
	Mode                string
	StartedAt           time.Time
	FinishedAt          time.Time
	Outcome             string
	Reason              string
	ReviewSkippedReason string
	Summary             string
	Rounds              []RoundSummary
	Usage               task.Usage
	UIVerification      *uiverify.Result
	VerifySeconds       float64
	Repro               *uiverify.ReproResult
	ReproSeconds        float64
	Steps               string // the end of the last round's agent step log, when no check failed
	StepsAt             string // where the agent's step log is
	Patch               string
	PatchCut            bool   // the patch ran past what is shown
	PatchAt             string // where the patch is, whole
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
		durVal := time.Duration((r.AgentSeconds + r.CheckSeconds + r.ReviewSeconds) * float64(time.Second))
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
		durVal := time.Duration((r.AgentSeconds + r.CheckSeconds + r.ReviewSeconds) * float64(time.Second))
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
