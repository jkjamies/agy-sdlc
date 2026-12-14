package main

import (
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/page"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/publisher/flow"
)

type mergedShowPass struct {
	run     *store.Run
	archive *flow.PassLeft
	orderAt time.Time
	seq     int
	origIdx int
}

type multiPassRow struct {
	label   string
	mode    string
	outcome string
	rounds  int
}

type multiPassSummary struct {
	totalPasses int
	totalRounds int
	totalDur    time.Duration
	totalUsage  task.Usage
	rows        []multiPassRow
	merged      []mergedShowPass
}

func currentShowRuns(rec store.Record) ([]store.Run, bool, time.Time) {
	resetIdx := -1
	for i := len(rec.History) - 1; i >= 0; i-- {
		e := rec.History[i]
		if e.To == store.Found && (e.From == store.Closed || e.Why == "reset by the owner" || e.Why == "retried by the owner") {
			resetIdx = i
			break
		}
	}
	if resetIdx < 0 {
		return rec.Runs, false, time.Time{}
	}
	resetAt := rec.History[resetIdx].At
	if resetAt.IsZero() {
		return nil, true, time.Time{}
	}
	var out []store.Run
	for _, r := range rec.Runs {
		if r.FinishedAt.After(resetAt) {
			out = append(out, r)
		}
	}
	return out, true, resetAt
}

func loadShowPasses(dirs flow.Dirs, rec store.Record, runs []store.Run, hasReset bool, resetAt time.Time) []flow.PassLeft {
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
	for _, r := range runs {
		add(r.TaskID)
	}
	if !hasReset || rec.State != store.Found {
		add(rec.Task.ID)
	}
	var out []flow.PassLeft
	for _, id := range ids {
		got, err := dirs.Passes(id)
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
		ti := showPassOrderTime(out[i].Left)
		tj := showPassOrderTime(out[j].Left)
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

func showPassOrderTime(l flow.Left) time.Time {
	if !l.StartedAt.IsZero() {
		return l.StartedAt
	}
	return l.FinishedAt
}

func liveMatchesArchivedPass(live flow.Progress, passes []flow.PassLeft) bool {
	if live.StartedAt.IsZero() {
		return false
	}
	for _, pl := range passes {
		if !strings.EqualFold(pl.Left.TaskID, live.TaskID) {
			continue
		}
		if !pl.Left.StartedAt.IsZero() && pl.Left.StartedAt.Equal(live.StartedAt) {
			return true
		}
	}
	return false
}

func showInProgressMatchesLive(run store.Run, live *flow.Progress) bool {
	if !run.InProgress || live == nil || run.TaskID == "" || !strings.EqualFold(run.TaskID, live.TaskID) {
		return false
	}
	return !run.Issued.IsZero() && !live.Issued.IsZero() && run.Issued.Equal(live.Issued)
}

func matchArchivedPassRun(attemptRuns []store.Run, matched []bool, pl flow.PassLeft, live *flow.Progress) *store.Run {
	if !pl.Left.FinishedAt.IsZero() {
		for j := range attemptRuns {
			r := attemptRuns[j]
			if matched[j] || r.TaskID == "" || r.InProgress || r.FinishedAt.IsZero() {
				continue
			}
			if strings.EqualFold(r.TaskID, pl.Left.TaskID) && r.FinishedAt.Equal(pl.Left.FinishedAt) {
				matched[j] = true
				return &r
			}
		}
	}
	for j := len(attemptRuns) - 1; j >= 0; j-- {
		r := attemptRuns[j]
		if matched[j] || r.TaskID == "" || !r.InProgress || showInProgressMatchesLive(r, live) {
			continue
		}
		if strings.EqualFold(r.TaskID, pl.Left.TaskID) && !r.Issued.IsZero() && !pl.Left.FinishedAt.IsZero() && !pl.Left.FinishedAt.Before(r.Issued) {
			matched[j] = true
			return &r
		}
	}
	return nil
}

func mergeShowWorkerPasses(attemptRuns []store.Run, passes []flow.PassLeft, live *flow.Progress) []mergedShowPass {
	matchedRun := make([]bool, len(attemptRuns))
	var out []mergedShowPass
	for i := range passes {
		pl := passes[i]
		match := matchArchivedPassRun(attemptRuns, matchedRun, pl, live)
		plCopy := pl
		out = append(out, mergedShowPass{
			run:     match,
			archive: &plCopy,
			orderAt: showPassOrderTime(pl.Left),
			seq:     pl.Seq,
			origIdx: len(out),
		})
	}
	for j := range attemptRuns {
		if matchedRun[j] || attemptRuns[j].TaskID == "" || showInProgressMatchesLive(attemptRuns[j], live) {
			continue
		}
		rCopy := attemptRuns[j]
		out = append(out, mergedShowPass{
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

func leftMatchesRun(run store.Run, l flow.Left) bool {
	if run.FinishedAt.IsZero() || l.FinishedAt.IsZero() {
		return true
	}
	return l.FinishedAt.Equal(run.FinishedAt)
}

func matchShowLeft(run store.Run, l flow.Left, archivedPasses []flow.PassLeft) (runLeft *flow.Left, separateOut *flow.Left) {
	if leftMatchesRun(run, l) {
		cp := l
		return &cp, nil
	}
	for i := len(archivedPasses) - 1; i >= 0; i-- {
		pl := archivedPasses[i]
		if strings.EqualFold(pl.Left.TaskID, run.TaskID) && !pl.Left.FinishedAt.IsZero() && pl.Left.FinishedAt.Equal(run.FinishedAt) {
			cp := pl.Left
			runLeft = &cp
			break
		}
	}
	if l.FinishedAt.After(run.FinishedAt) || runLeft == nil {
		cp := l
		separateOut = &cp
	}
	return runLeft, separateOut
}

func parseShowFixRoundFromID(id string) int {
	low := strings.ToLower(id)
	idx := strings.LastIndex(low, "-r")
	if idx < 0 {
		return 0
	}
	n, err := strconv.Atoi(low[idx+2:])
	if err != nil || n <= 0 {
		return 0
	}
	return n
}

func inferShowWorkerMode(idx int, taskID, explicit string) string {
	if strings.TrimSpace(explicit) != "" {
		return explicit
	}
	if n := parseShowFixRoundFromID(taskID); n > 0 {
		return fmt.Sprintf("fix round %d", n)
	}
	if idx > 0 {
		return "continue"
	}
	return "implementing"
}

func mergedShowPassMode(idx int, mw mergedShowPass) string {
	if mw.archive != nil {
		mode := mw.archive.Left.Mode
		if mode == "" && mw.run != nil {
			mode = mw.run.Mode
		}
		return inferShowWorkerMode(idx, mw.archive.Left.TaskID, mode)
	}
	return inferShowWorkerMode(idx, mw.run.TaskID, mw.run.Mode)
}

func showActivePassMode(rec store.Record, p flow.Progress) string {
	if strings.TrimSpace(p.Mode) != "" {
		return p.Mode
	}
	if rec.State == store.Fixing || rec.Task.Kind == task.KindResolve {
		if rec.Task.PR != nil && rec.Task.PR.Round > 0 {
			return fmt.Sprintf("fix round %d", rec.Task.PR.Round)
		}
		if n := parseShowFixRoundFromID(p.TaskID); n > 0 {
			return fmt.Sprintf("fix round %d", n)
		}
		return "fix round"
	}
	if n := parseShowFixRoundFromID(p.TaskID); n > 0 {
		return fmt.Sprintf("fix round %d", n)
	}
	if p.Resume || p.SourceDir == "out.stage" || rec.Task.Resume {
		return "continue"
	}
	return "implementing"
}

func hasUsage(u task.Usage) bool {
	u = u.Clamp()
	return u.Input > 0 || u.Output > 0 || u.Thinking > 0 || u.CacheRead > 0
}

func addClampedUsage(dst *task.Usage, u task.Usage) {
	clamped := u.Clamp()
	if !hasUsage(clamped) {
		return
	}
	dst.Input += clamped.Input
	dst.Output += clamped.Output
	dst.Thinking += clamped.Thinking
	dst.CacheRead += clamped.CacheRead
}

func showLeftUsage(l flow.Left) task.Usage {
	u := l.Usage.Clamp()
	if hasUsage(u) {
		return u
	}
	var roundUsage task.Usage
	for _, r := range l.Rounds {
		addClampedUsage(&roundUsage, r.Usage)
	}
	return roundUsage
}

func activeFlowRoundUsage(live flow.Progress) task.Usage {
	u := live.RoundUsage.Clamp()
	if !hasUsage(u) && live.Round <= 1 {
		return live.Usage.Clamp()
	}
	return u
}

func recordReviewStats(rec store.Record) task.ReviewStats {
	if rec.Total.ReviewStats.HasActivity() {
		return rec.Total.ReviewStats
	}
	var sum task.ReviewStats
	for _, run := range rec.Runs {
		sum.Add(run.ReviewStats)
	}
	return sum
}

func runDuration(r store.Run) time.Duration {
	return time.Duration((r.AgentSeconds + r.CheckSeconds + r.ReviewSeconds) * float64(time.Second))
}

func buildMultiPassSummary(rec store.Record, attemptRuns []store.Run, passes []flow.PassLeft, live *flow.Progress, nowTime time.Time) (multiPassSummary, bool) {
	if live != nil && liveMatchesArchivedPass(*live, passes) {
		live = nil
	}
	stageCount := 0
	for _, r := range attemptRuns {
		if r.TaskID == "" {
			stageCount++
		}
	}
	merged := mergeShowWorkerPasses(attemptRuns, passes, live)
	workerCount := len(merged)
	totalPasses := stageCount + workerCount
	if live != nil {
		totalPasses++
	}
	if len(passes) == 0 && totalPasses <= 1 {
		return multiPassSummary{}, false
	}
	sum := multiPassSummary{
		totalPasses: totalPasses,
		merged:      merged,
	}
	for _, r := range attemptRuns {
		if r.TaskID != "" {
			continue
		}
		sum.totalRounds += max(r.Rounds, 0)
		sum.totalDur += runDuration(r)
		addClampedUsage(&sum.totalUsage, r.Usage)
		sum.rows = append(sum.rows, multiPassRow{label: r.StageName(), mode: r.StageName(), outcome: r.Outcome, rounds: r.Rounds})
	}
	for i, mw := range merged {
		if mw.archive != nil {
			l := mw.archive.Left
			mode := mergedShowPassMode(i, mw)
			sum.totalRounds += len(l.Rounds)
			if !l.StartedAt.IsZero() && !l.FinishedAt.IsZero() && l.FinishedAt.After(l.StartedAt) {
				sum.totalDur += l.FinishedAt.Sub(l.StartedAt)
			}
			lu := showLeftUsage(l)
			if !hasUsage(lu) && mw.run != nil {
				lu = mw.run.Usage.Clamp()
			}
			addClampedUsage(&sum.totalUsage, lu)
			sum.rows = append(sum.rows, multiPassRow{label: fmt.Sprintf("Pass %d", i+1), mode: mode, outcome: l.Outcome, rounds: len(l.Rounds)})
			continue
		}
		r := *mw.run
		mode := mergedShowPassMode(i, mw)
		sum.totalRounds += max(r.Rounds, 0)
		sum.totalDur += runDuration(r)
		addClampedUsage(&sum.totalUsage, r.Usage)
		sum.rows = append(sum.rows, multiPassRow{label: fmt.Sprintf("Pass %d", i+1), mode: mode, outcome: r.Outcome, rounds: r.Rounds})
	}
	if live != nil {
		activeRounds := max(live.Round, len(live.Rounds))
		sum.totalRounds += activeRounds
		if !live.StartedAt.IsZero() {
			if d := nowTime.Sub(live.StartedAt); d > 0 {
				sum.totalDur += d
			}
		}
		addClampedUsage(&sum.totalUsage, live.Usage)
		sum.rows = append(sum.rows, multiPassRow{label: fmt.Sprintf("Pass %d", workerCount+1), mode: showActivePassMode(rec, *live), outcome: "running", rounds: activeRounds})
	}
	return sum, true
}

func pageChecks(checks []flow.LeftCheck) []page.LeftCheck {
	if len(checks) == 0 {
		return nil
	}
	out := make([]page.LeftCheck, 0, len(checks))
	for _, c := range checks {
		out = append(out, page.LeftCheck{Name: c.Name, OK: c.OK, Took: time.Duration(c.Seconds * float64(time.Second))})
	}
	return out
}

func pageFindings(findings []flow.LeftFinding) []page.LeftFinding {
	if len(findings) == 0 {
		return nil
	}
	out := make([]page.LeftFinding, 0, len(findings))
	for _, f := range findings {
		out = append(out, page.LeftFinding{Severity: f.Severity, File: f.File, Title: f.Title, Line: f.Line, Question: f.Question})
	}
	return out
}

func pageRounds(rounds []flow.RoundSummary) []page.RoundSummary {
	if len(rounds) == 0 {
		return nil
	}
	out := make([]page.RoundSummary, 0, len(rounds))
	for _, r := range rounds {
		var rev *page.LeftReview
		if r.Review != nil {
			cp := page.LeftReview{
				Seconds:    r.Review.Seconds,
				Clean:      r.Review.Clean,
				Blocking:   r.Review.Blocking,
				BySeverity: r.Review.BySeverity,
				Incomplete: r.Review.Incomplete,
				Findings:   pageFindings(r.Review.Findings),
			}
			rev = &cp
		}
		out = append(out, page.RoundSummary{
			N:            r.N,
			AgentSeconds: r.AgentSeconds,
			Tokens:       r.Tokens,
			Usage:        r.Usage.Clamp(),
			Checks:       pageChecks(r.Checks),
			Failed:       r.Failed,
			Tail:         r.Tail,
			TailAt:       r.TailAt,
			Review:       rev,
			Verdict:      r.Verdict,
		})
	}
	return out
}

func pageProgress(p flow.Progress) page.RunProgress {
	var lastStep *task.Usage
	if p.LastStepUsage != nil {
		u := p.LastStepUsage.Clamp()
		lastStep = &u
	}
	return page.RunProgress{
		TaskID:         p.TaskID,
		Issued:         p.Issued,
		Repo:           p.Repo,
		Resume:         p.Resume,
		Mode:           p.Mode,
		Model:          p.Model,
		SourceDir:      p.SourceDir,
		StartedAt:      p.StartedAt,
		UpdatedAt:      p.UpdatedAt,
		MaxDuration:    p.MaxDuration,
		Round:          p.Round,
		MaxRounds:      p.MaxRounds,
		ReviewsUsed:    p.ReviewsUsed,
		ReviewStats:    p.ReviewStats,
		CheckFixes:     p.CheckFixes,
		MaxCheckFixes:  p.MaxCheckFixes,
		TotalTokens:    p.TotalTokens,
		MaxTokens:      p.MaxTokens,
		Usage:          p.Usage.Clamp(),
		RoundTokens:    p.RoundTokens,
		RoundUsage:     p.RoundUsage.Clamp(),
		LastStepUsage:  lastStep,
		AgentSeconds:   p.AgentSeconds,
		CheckSeconds:   p.CheckSeconds,
		ReviewSeconds:  p.ReviewSeconds,
		Stage:          p.Stage,
		ConversationID: p.ConversationID,
		AgentReason:    p.AgentReason,
		StepIndex:      p.StepIndex,
		StepState:      p.StepState,
		StepTool:       p.StepTool,
		StepTarget:     p.StepTarget,
		StepBreadcrumb: p.StepBreadcrumb,
		CheckIndex:     p.CheckIndex,
		CheckTotal:     p.CheckTotal,
		CurrentCheck:   p.CurrentCheck,
		RoundChecks:    pageChecks(p.RoundChecks),
		ReviewAttempt:  p.ReviewAttempt,
		ReviewCounts:   p.ReviewCounts,
		ReviewFindings: pageFindings(p.ReviewFindings),
		Addressing:     slices.Clone(p.Addressing),
		RateLimitWait:  p.RateLimitWait,
		ActiveLog:      p.ActiveLog,
		ActiveLogAt:    p.ActiveLogAt,
		ActiveTail:     p.ActiveTail,
		ActiveTailCut:  p.ActiveTailCut,
		Rounds:         pageRounds(p.Rounds),
	}
}

func pagePlanProgress(p flow.PlanProgress) page.PlanProgress {
	return page.PlanProgress{
		RecordID:       p.RecordID,
		Stage:          p.Stage,
		StartedAt:      p.StartedAt,
		UpdatedAt:      p.UpdatedAt,
		StepLog:        p.StepLog,
		StepIndex:      p.StepIndex,
		StepTool:       p.StepTool,
		StepBreadcrumb: p.StepBreadcrumb,
		Steps:          p.Steps,
		StepsAt:        p.StepsAt,
	}
}

// pageLeft is what a run left, as the page shows it.
func pageLeft(l flow.Left) page.RunLeft {
	return page.RunLeft{
		TaskID: l.TaskID, Mode: l.Mode, StartedAt: l.StartedAt, FinishedAt: l.FinishedAt,
		Outcome: l.Outcome, Reason: l.Reason, ReviewSkippedReason: l.ReviewSkippedReason, Summary: l.Summary,
		Rounds: pageRounds(l.Rounds), Usage: l.Usage.Clamp(),
		UIVerification: l.UIVerification, VerifySeconds: l.VerifySeconds,
		Repro: l.Repro, ReproSeconds: l.ReproSeconds,
		Steps: l.Steps, StepsAt: l.StepsAt,
		Patch: l.Patch, PatchCut: l.PatchCut, PatchAt: l.PatchAt, Missing: l.Missing,
	}
}

func pagePassLeft(pl flow.PassLeft) page.PassLeft {
	return page.PassLeft{Seq: pl.Seq, Left: pageLeft(pl.Left)}
}
