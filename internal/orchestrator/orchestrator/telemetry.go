package orchestrator

import (
	"context"
	"math"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/publisher/flow"
	"github.com/jkjamies/agy-sdlc/internal/publisher/publish"
)

func runFromResult(rec *store.Record, res task.Result, b task.Budget) store.Run {
	run := runOf(res, b)
	if run.Issued.IsZero() {
		run.Issued = rec.Task.Issued
	}
	run.Stage = workerStage(*rec)
	if run.Mode == "" {
		run.Mode = cut(publish.Scrub(rec.Task.PassMode()), maxShortFieldRunes)
	}
	run.Why = cut(publish.Scrub(rec.ModelWhy), maxStageWhy)
	return run
}

func resolveRunModelAndMode(rawModel task.Model, rawMode string, t task.Task) (task.Model, string) {
	model := scrubModel(rawModel)
	if model.ID == "" && t.Budget.Model != "" {
		model.ID = cut(publish.Scrub(t.Budget.Model), maxModelNameRunes)
	}
	mode := cut(publish.Scrub(rawMode), maxShortFieldRunes)
	if mode == "" {
		mode = cut(publish.Scrub(t.PassMode()), maxShortFieldRunes)
	}
	return model, mode
}

func runFromTelemetry(rec *store.Record, r queue.Done, now time.Time) (store.Run, bool) {
	tel := r.Telemetry
	if tel == nil {
		return store.Run{}, false
	}
	issued := rec.Task.Issued
	verified := !issued.IsZero() && !tel.Issued.IsZero() && tel.Issued.Equal(issued)
	if !issued.IsZero() && !tel.Issued.IsZero() && !verified {
		return store.Run{}, false
	}
	finished := tel.FinishedAt
	if finished.IsZero() {
		finished = r.Finished
	}
	if finished.IsZero() {
		finished = now
	}
	if !canCountAt(rec, r.TaskID, issued, finished, now, verified) {
		return store.Run{}, false
	}
	if !verified && !issued.IsZero() && finished.Before(issued) {
		return store.Run{}, false
	}
	b := rec.Task.Budget
	spend := 2 * b.Tokens()
	u := clampBudgetUsage(tel.Usage, spend)
	rounds := min(max(tel.Rounds, 0), b.MaxRounds())
	reviews := min(max(tel.Reviews, 0), maxCLIReviewsPerRun)
	rs := clampRunReviewStats(tel.ReviewStats, reviews)
	agentSec := seconds(tel.AgentSeconds)
	checkSec := seconds(tel.CheckSeconds)
	reviewSec := seconds(tel.ReviewSeconds)
	if rounds == 0 && u == (task.Usage{}) && !rs.HasActivity() && agentSec == 0 && checkSec == 0 && reviewSec == 0 {
		return store.Run{}, false
	}
	runIssued := tel.Issued
	if runIssued.IsZero() {
		runIssued = issued
	}
	model, mode := resolveRunModelAndMode(tel.Model, tel.Mode, rec.Task)
	return store.Run{
		TaskID:        r.TaskID,
		Issued:        runIssued,
		FinishedAt:    finished,
		InProgress:    false,
		Outcome:       cut(publish.Scrub(string(r.Outcome)), maxShortFieldRunes),
		Model:         model,
		Rounds:        rounds,
		Usage:         u,
		ReviewStats:   rs,
		ReviewFixed:   tel.ReviewFixed && reviews > 0 && rounds > 1,
		Stage:         workerStage(*rec),
		Mode:          mode,
		Why:           cut(publish.Scrub(rec.ModelWhy), maxStageWhy),
		AgentSeconds:  agentSec,
		CheckSeconds:  checkSec,
		ReviewSeconds: reviewSec,
	}, true
}

func progressMatchesAttempt(rec *store.Record, prog flow.Progress, now time.Time) bool {
	taskID := rec.Task.ID
	if taskID == "" {
		return false
	}
	if prog.TaskID != "" && !strings.EqualFold(prog.TaskID, taskID) {
		return false
	}
	issued := rec.Task.Issued
	if !issued.IsZero() && !prog.Issued.IsZero() && !prog.Issued.Equal(issued) {
		return false
	}
	if !issued.IsZero() && prog.Issued.IsZero() {
		if (!prog.StartedAt.IsZero() && prog.StartedAt.Before(issued)) || (!prog.UpdatedAt.IsZero() && prog.UpdatedAt.Before(issued)) {
			return false
		}
	}
	return prog.UpdatedAt.IsZero() || !prog.UpdatedAt.After(now.Add(clockSkew))
}

type progressMetrics struct {
	usage     task.Usage
	rounds    int
	agentSec  float64
	checkSec  float64
	reviewSec float64
}

func extractProgressMetrics(prog flow.Progress, b task.Budget, inProgress bool) (progressMetrics, bool) {
	postAgent := prog.Stage == string(task.StageChecks) || prog.Stage == string(task.StageReview)
	if inProgress {
		if prog.Stage == string(task.StageCloning) || prog.Stage == string(task.StageSetup) {
			return progressMetrics{}, false
		}
		if !postAgent && len(prog.Rounds) == 0 {
			return progressMetrics{}, false
		}
	}
	spend := 2 * b.Tokens()
	if postAgent {
		m := progressMetrics{
			usage:     clampBudgetUsage(prog.Usage, spend),
			rounds:    min(max(max(prog.Round, len(prog.Rounds)), 0), b.MaxRounds()),
			agentSec:  seconds(prog.AgentSeconds),
			checkSec:  seconds(prog.CheckSeconds),
			reviewSec: seconds(prog.ReviewSeconds),
		}
		if len(prog.Rounds) > 0 && (m.usage == (task.Usage{}) || m.agentSec == 0 || m.checkSec == 0 || m.reviewSec == 0) {
			ru, _, ra, rc, rr := sumProgressRounds(prog.Rounds, b)
			if m.usage == (task.Usage{}) {
				m.usage = ru
			}
			if m.agentSec == 0 {
				m.agentSec = ra
			}
			if m.checkSec == 0 {
				m.checkSec = rc
			}
			if m.reviewSec == 0 {
				m.reviewSec = rr
			}
		}
		return m, true
	}
	if len(prog.Rounds) > 0 {
		u, rounds, agentSec, checkSec, reviewSec := sumProgressRounds(prog.Rounds, b)
		return progressMetrics{usage: u, rounds: rounds, agentSec: agentSec, checkSec: checkSec, reviewSec: reviewSec}, true
	}
	m := progressMetrics{
		usage:     clampBudgetUsage(prog.Usage, spend),
		rounds:    min(max(prog.Round, 0), b.MaxRounds()),
		agentSec:  seconds(prog.AgentSeconds),
		checkSec:  seconds(prog.CheckSeconds),
		reviewSec: seconds(prog.ReviewSeconds),
	}
	if m.rounds == 0 && (m.usage != (task.Usage{}) || prog.ReviewsUsed > 0 || prog.ReviewStats.HasActivity()) {
		m.rounds = 1
	}
	return m, true
}

func progressOutcome(prog flow.Progress, inProgress bool, finalOutcome string) string {
	if inProgress {
		stageLabel := cut(publish.Scrub(prog.Stage), maxStageLabelRunes)
		if stageLabel == "" {
			stageLabel = string(task.StageAgent)
		}
		return "running (" + stageLabel + ")"
	}
	outcome := cut(publish.Scrub(finalOutcome), maxShortFieldRunes)
	if outcome == "" {
		return string(task.Failed)
	}
	return outcome
}

func runFromProgress(rec *store.Record, prog flow.Progress, now time.Time, inProgress bool, finalOutcome string) (store.Run, bool) {
	if !progressMatchesAttempt(rec, prog, now) {
		return store.Run{}, false
	}
	b := rec.Task.Budget
	m, ok := extractProgressMetrics(prog, b, inProgress)
	if !ok {
		return store.Run{}, false
	}
	reviews := min(max(prog.ReviewsUsed, 0), maxCLIReviewsPerRun)
	rs := clampRunReviewStats(prog.ReviewStats, reviews)
	reviewFixed := progressHasReviewFix(prog.Rounds, b, m.rounds)
	if !inProgress && m.rounds == 0 && m.usage == (task.Usage{}) && !rs.HasActivity() && m.agentSec == 0 && m.checkSec == 0 && m.reviewSec == 0 {
		return store.Run{}, false
	}
	at := prog.UpdatedAt
	if at.IsZero() || at.After(now) {
		at = now
	}
	runIssued := prog.Issued
	if runIssued.IsZero() {
		runIssued = rec.Task.Issued
	}
	model, mode := resolveRunModelAndMode(prog.Model, prog.Mode, rec.Task)
	return store.Run{
		TaskID:        rec.Task.ID,
		Issued:        runIssued,
		FinishedAt:    at,
		InProgress:    inProgress,
		Outcome:       progressOutcome(prog, inProgress, finalOutcome),
		Model:         model,
		Rounds:        m.rounds,
		Usage:         m.usage,
		ReviewStats:   rs,
		ReviewFixed:   reviewFixed,
		Stage:         workerStage(*rec),
		Mode:          mode,
		Why:           cut(publish.Scrub(rec.ModelWhy), maxStageWhy),
		AgentSeconds:  m.agentSec,
		CheckSeconds:  m.checkSec,
		ReviewSeconds: m.reviewSec,
	}, true
}

func progressHasReviewFix(rounds []flow.RoundSummary, b task.Budget, totalRounds int) bool {
	kept := rounds[:min(len(rounds), b.MaxRounds())]
	for i, rd := range kept {
		if rd.Review == nil || rd.Review.Clean || rd.Review.Incomplete != "" {
			continue
		}
		if i+1 < len(kept) || totalRounds > rd.N {
			return true
		}
	}
	return false
}

func sumProgressRounds(rounds []flow.RoundSummary, b task.Budget) (u task.Usage, count int, agentSec, checkSec, reviewSec float64) {
	spend := 2 * b.Tokens()
	kept := rounds[:min(len(rounds), b.MaxRounds())]
	for _, rd := range kept {
		ru := clampBudgetUsage(rd.Usage, spend)
		u.Input += ru.Input
		u.Output += ru.Output
		u.Thinking += ru.Thinking
		u.CacheRead += ru.CacheRead
		agentSec += seconds(rd.AgentSeconds)
		for _, c := range rd.Checks {
			checkSec += seconds(c.Seconds)
		}
		if rd.Review != nil {
			reviewSec += seconds(rd.Review.Seconds)
		}
	}
	u = clampBudgetUsage(u, spend)
	return u, len(kept), seconds(agentSec), seconds(checkSec), seconds(reviewSec)
}

func clampBudgetUsage(u task.Usage, spend int64) task.Usage {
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

func clampRunReviewStats(rs task.ReviewStats, reviews int) task.ReviewStats {
	capFindings := maxReviewFindingsPerRun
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

func scrubModel(m task.Model) task.Model {
	return task.Model{
		ID:     cut(publish.Scrub(m.ID), maxModelNameRunes),
		Label:  cut(publish.Scrub(m.Label), maxModelNameRunes),
		Effort: cut(publish.Scrub(m.Effort), maxShortFieldRunes),
	}
}

func workerStage(rec store.Record) string {
	if rec.State == store.Reproducing || rec.Task.Kind == task.KindRepro {
		return store.StageRepro
	}
	if rec.State == store.Fixing || rec.Task.Kind == task.KindResolve {
		return store.StageFix
	}
	return store.StageRun
}

const (
	maxStageLabelRunes = 20
	maxShortFieldRunes = 40
	maxModelNameRunes  = 100
	maxStageWhy        = 200
)

func (o *Orchestrator) repoBudget(repo string) task.Budget {
	if o.Repos == nil || repo == "" {
		return task.Budget{}
	}
	cfg, err := o.Repos(repo)
	if err != nil {
		return task.Budget{}
	}
	return cfg.Budget
}

func recordStageRun(rec *store.Record, stage, outcome string, sr *StageRun, budget task.Budget, now time.Time) {
	if sr == nil {
		return
	}
	spend := 2 * budget.Tokens()
	u := clampBudgetUsage(sr.Usage, spend)
	finished := sr.FinishedAt
	if finished.IsZero() || finished.After(now.Add(clockSkew)) {
		finished = now
	}
	run := store.Run{
		Stage:        cut(stage, maxStageLabelRunes),
		FinishedAt:   finished,
		Outcome:      cut(outcome, maxShortFieldRunes),
		Model:        task.Model{ID: cut(sr.Model.ID, maxModelNameRunes), Label: cut(sr.Model.Label, maxModelNameRunes), Effort: cut(sr.Model.Effort, maxShortFieldRunes)},
		Rounds:       min(max(sr.Rounds, 0), budget.MaxRounds()),
		Usage:        u,
		Why:          cut(sr.Why, maxStageWhy),
		AgentSeconds: seconds(sr.AgentSeconds),
	}
	rec.AddRun(run)
	if run.FinishedAt.After(rec.OwnerActivityAt) {
		rec.Tokens += run.Tokens()
	}
}

// runOf is what a record keeps of a result. Each kind of token is cut to
// what a run can spend, as count cuts its total, and cache reads, which
// come to many times the rest, to a hundred times that; the model's names
// are cut to a line.
// maxRunSeconds bounds each time a result claims for a run: a day.
const maxRunSeconds = 24 * 60 * 60

// seconds is a time a result claims, in seconds, within maxRunSeconds.
func seconds(s float64) float64 {
	if math.IsNaN(s) || math.IsInf(s, 0) || s < 0 {
		return 0
	}
	return min(s, maxRunSeconds)
}

const (
	maxCLIReviewsPerRun     = 2
	maxReviewFindingsPerRun = 1000
)

func runOf(res task.Result, b task.Budget) store.Run {
	spend := 2 * b.Tokens()
	var u task.Usage
	rounds := res.Rounds[:min(len(res.Rounds), b.MaxRounds())]
	for _, r := range rounds {
		ru := clampBudgetUsage(r.Usage, spend)
		u.Input += ru.Input
		u.Output += ru.Output
		u.Thinking += ru.Thinking
		u.CacheRead += ru.CacheRead
	}
	vu := res.VerifyUsage.Clamp()
	u.Input += vu.Input
	u.Output += vu.Output
	u.Thinking += vu.Thinking
	u.CacheRead += vu.CacheRead
	rpu := res.ReproUsage.Clamp()
	u.Input += rpu.Input
	u.Output += rpu.Output
	u.Thinking += rpu.Thinking
	u.CacheRead += rpu.CacheRead
	rvu := res.ReviewUsage.Clamp()
	u.Input += rvu.Input
	u.Output += rvu.Output
	u.Thinking += rvu.Thinking
	u.CacheRead += rvu.CacheRead
	u = clampBudgetUsage(u, spend)
	reviews := min(max(res.ReviewsUsed, 0), maxCLIReviewsPerRun)
	var rawRS task.ReviewStats
	if res.ReviewStats != nil {
		rawRS = *res.ReviewStats
	}
	run := store.Run{TaskID: res.TaskID, Issued: res.Issued, FinishedAt: res.FinishedAt, Outcome: cut(publish.Scrub(string(res.Outcome)), maxShortFieldRunes), Mode: cut(publish.Scrub(res.Mode), maxShortFieldRunes), Rounds: len(rounds),
		Usage: u, ReviewStats: clampRunReviewStats(rawRS, reviews)}
	// How long each part ran, by the result's word, each bounded so a
	// result can't claim more than a day of it.
	for i, r := range rounds {
		run.AgentSeconds += seconds(r.AgentSeconds)
		for _, c := range r.Checks {
			run.CheckSeconds += seconds(c.Seconds)
		}
		run.VerifySeconds += seconds(r.VerifySeconds)
		if r.Review != nil {
			run.ReviewSeconds += seconds(r.Review.Seconds)
			if i+1 < len(rounds) && !r.Review.Clean && r.Review.Incomplete == "" {
				run.ReviewFixed = true
			}
		}
	}
	if sec := seconds(res.VerifySeconds); sec > run.VerifySeconds {
		run.VerifySeconds = sec
	}
	run.ReproSeconds = seconds(res.ReproSeconds)
	run.AgentSeconds, run.CheckSeconds, run.VerifySeconds, run.ReviewSeconds = seconds(run.AgentSeconds), seconds(run.CheckSeconds), seconds(run.VerifySeconds), seconds(run.ReviewSeconds)
	if m := res.Model; m != nil {
		run.Model = scrubModel(*m)
	}
	return run
}

// cut is s cut to n characters.
func cut(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

func (o *Orchestrator) observePRBeforeClose(ctx context.Context, rec *store.Record, state flow.PRState, now time.Time) {
	if rec.PR == 0 || (state != flow.PRMerged && state != flow.PRClosed) {
		return
	}
	if obs, err := o.GitHub.ObservePR(ctx, rec.Ticket.Repo, rec.Account, rec.PR); err == nil {
		applyObservedPRTelemetry(rec, obs, now)
	}
}

func applyObservedPRTelemetry(rec *store.Record, obs flow.PRReviewObservation, now time.Time) {
	var delta task.ReviewStats
	var heads, threads []string
	sourceHeads := obs.Seen.Heads
	if len(obs.Telemetry.ReviewedHeads) > 0 {
		sourceHeads = obs.Telemetry.ReviewedHeads
	}
	sourceThreads := obs.Threads
	if len(obs.Telemetry.BotThreads) > 0 {
		sourceThreads = obs.Telemetry.BotThreads
	}
	if len(sourceHeads) > 0 || len(sourceThreads) > 0 {
		seenHeads := make(map[string]bool, len(rec.PRReviewHeadSHAs))
		for _, s := range rec.PRReviewHeadSHAs {
			seenHeads[s] = true
		}
		for _, sha := range sourceHeads {
			if sha != "" && !seenHeads[sha] {
				seenHeads[sha] = true
				delta.PRReviews++
				heads = append(heads, sha)
			}
		}
		seenThreads := make(map[string]bool, len(rec.PRReviewThreadIDs))
		for _, s := range rec.PRReviewThreadIDs {
			seenThreads[s] = true
		}
		for _, th := range sourceThreads {
			if th.NodeID != "" && !seenThreads[th.NodeID] {
				seenThreads[th.NodeID] = true
				delta.AddSeverity(th.Severity, 1)
				threads = append(threads, th.NodeID)
			}
		}
	} else if obs.Delta.HasActivity() {
		delta = obs.Delta
		heads = obs.Seen.Heads
		threads = obs.Seen.Threads
	}
	if delta.HasActivity() {
		rec.AddPRReviewStats(now, delta, "")
	}
	if len(heads) > 0 || len(threads) > 0 {
		rec.SyncPRReviewSeen(heads, threads, nil)
	}
}

func applyPublishedReviewStats(rec *store.Record, p flow.Published, taskID string, now time.Time) {
	var delta task.ReviewStats
	var keys []string
	if len(p.ReviewDispositions) > 0 {
		seen := make(map[string]bool, len(rec.PRReviewDispositions))
		for _, k := range rec.PRReviewDispositions {
			seen[k] = true
		}
		for _, d := range p.ReviewDispositions {
			if d.Key == "" || seen[d.Key] {
				continue
			}
			seen[d.Key] = true
			keys = append(keys, d.Key)
			switch d.Verdict {
			case task.VerdictFixed:
				delta.Accepted++
			case task.VerdictInvalid:
				delta.Rejected++
			default:
				delta.Escalated++
			}
		}
	} else if taskID != "" && p.ReviewStats.HasActivity() && !slices.Contains(rec.PRReviewDispositions, "pub:"+taskID) {
		delta = p.ReviewStats
		keys = []string{"pub:" + taskID}
	}
	if len(keys) == 0 && !delta.HasActivity() {
		return
	}
	if delta.HasActivity() {
		rec.AddPRReviewStats(now, delta, taskID)
	}
	rec.SyncPRReviewSeen(nil, nil, keys)
}
