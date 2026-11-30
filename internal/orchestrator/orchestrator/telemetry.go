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

func (o *Orchestrator) runFromResult(rec *store.Record, res task.Result, b task.Budget) store.Run {
	run := runOf(res, b)
	if run.Issued.IsZero() {
		run.Issued = rec.Task.Issued
	}
	run.Stage = workerStage(*rec)
	if run.Mode == "" {
		run.Mode = cut(publish.Scrub(rec.Task.PassMode()), 40)
	}
	run.Why = cut(publish.Scrub(rec.ModelWhy), maxStageWhy)
	return run
}

func (o *Orchestrator) runFromTelemetry(rec *store.Record, r queue.Done, now time.Time) (store.Run, bool) {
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
	tokens := min(max(tel.Tokens, 0), spend)
	if tokens == 0 && (u.Input > 0 || u.Output > 0) {
		tokens = min(u.Input+u.Output, spend)
	}
	rounds := min(max(tel.Rounds, 0), b.MaxRounds())
	reviews := min(max(tel.Reviews, 0), b.Reviews())
	rs := clampRunReviewStats(tel.ReviewStats, reviews, b)
	agentSec := seconds(tel.AgentSeconds)
	checkSec := seconds(tel.CheckSeconds)
	reviewSec := seconds(tel.ReviewSeconds)
	if rounds == 0 && tokens == 0 && u == (task.Usage{}) && reviews == 0 && !rs.HasActivity() && agentSec == 0 && checkSec == 0 && reviewSec == 0 {
		return store.Run{}, false
	}
	runIssued := tel.Issued
	if runIssued.IsZero() {
		runIssued = issued
	}
	mode := cut(publish.Scrub(tel.Mode), 40)
	if mode == "" {
		mode = cut(publish.Scrub(rec.Task.PassMode()), 40)
	}
	model := scrubModel(tel.Model)
	if model.ID == "" && rec.Task.Budget.Model != "" {
		model.ID = cut(publish.Scrub(rec.Task.Budget.Model), 100)
	}
	return store.Run{
		TaskID:        r.TaskID,
		Issued:        runIssued,
		FinishedAt:    finished,
		InProgress:    false,
		Outcome:       cut(publish.Scrub(string(r.Outcome)), 40),
		Model:         model,
		Rounds:        rounds,
		Tokens:        tokens,
		Usage:         u,
		Reviews:       reviews,
		ReviewStats:   rs,
		Stage:         workerStage(*rec),
		Mode:          mode,
		Why:           cut(publish.Scrub(rec.ModelWhy), maxStageWhy),
		AgentSeconds:  agentSec,
		CheckSeconds:  checkSec,
		ReviewSeconds: reviewSec,
	}, true
}

func (o *Orchestrator) runFromProgress(rec *store.Record, prog flow.Progress, now time.Time, inProgress bool, finalOutcome string) (store.Run, bool) {
	taskID := rec.Task.ID
	if taskID == "" {
		return store.Run{}, false
	}
	if prog.TaskID != "" && !strings.EqualFold(prog.TaskID, taskID) {
		return store.Run{}, false
	}
	issued := rec.Task.Issued
	if !issued.IsZero() && !prog.Issued.IsZero() && !prog.Issued.Equal(issued) {
		return store.Run{}, false
	}
	if !issued.IsZero() && prog.Issued.IsZero() {
		if (!prog.StartedAt.IsZero() && prog.StartedAt.Before(issued)) || (!prog.UpdatedAt.IsZero() && prog.UpdatedAt.Before(issued)) {
			return store.Run{}, false
		}
	}
	if !prog.UpdatedAt.IsZero() && prog.UpdatedAt.After(now.Add(clockSkew)) {
		return store.Run{}, false
	}
	b := rec.Task.Budget
	spend := 2 * b.Tokens()
	var (
		u         task.Usage
		tokens    int64
		rounds    int
		agentSec  float64
		checkSec  float64
		reviewSec float64
	)
	postAgent := prog.Stage == string(task.StageChecks) || prog.Stage == string(task.StageReview)
	if inProgress {
		if prog.Stage == string(task.StageCloning) || prog.Stage == string(task.StageSetup) {
			return store.Run{}, false
		}
		if !postAgent && len(prog.Rounds) == 0 {
			return store.Run{}, false
		}
	}
	if postAgent {
		u = clampBudgetUsage(prog.Usage, spend)
		tokens = min(max(prog.TotalTokens, 0), spend)
		rounds = min(max(max(prog.Round, len(prog.Rounds)), 0), b.MaxRounds())
		agentSec = seconds(prog.AgentSeconds)
		checkSec = seconds(prog.CheckSeconds)
		reviewSec = seconds(prog.ReviewSeconds)
		if len(prog.Rounds) > 0 && (u == (task.Usage{}) || agentSec == 0 || checkSec == 0 || reviewSec == 0) {
			ru, rt, _, ra, rc, rr := sumProgressRounds(prog.Rounds, b)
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
	} else if len(prog.Rounds) > 0 {
		u, tokens, rounds, agentSec, checkSec, reviewSec = sumProgressRounds(prog.Rounds, b)
	} else {
		u = clampBudgetUsage(prog.Usage, spend)
		tokens = min(max(prog.TotalTokens, 0), spend)
		rounds = min(max(prog.Round, 0), b.MaxRounds())
		agentSec = seconds(prog.AgentSeconds)
		checkSec = seconds(prog.CheckSeconds)
		reviewSec = seconds(prog.ReviewSeconds)
		if rounds == 0 && (tokens > 0 || u != (task.Usage{}) || prog.ReviewsUsed > 0 || prog.ReviewStats.HasActivity()) {
			rounds = 1
		}
	}
	if tokens == 0 && (u.Input > 0 || u.Output > 0) {
		tokens = min(u.Input+u.Output, spend)
	}
	reviews := min(max(prog.ReviewsUsed, 0), b.Reviews())
	rs := clampRunReviewStats(prog.ReviewStats, reviews, b)
	if !inProgress && rounds == 0 && tokens == 0 && u == (task.Usage{}) && reviews == 0 && !rs.HasActivity() && agentSec == 0 && checkSec == 0 && reviewSec == 0 {
		return store.Run{}, false
	}
	at := prog.UpdatedAt
	if at.IsZero() || at.After(now) {
		at = now
	}
	runIssued := prog.Issued
	if runIssued.IsZero() {
		runIssued = issued
	}
	model := scrubModel(prog.Model)
	if model.ID == "" && rec.Task.Budget.Model != "" {
		model.ID = cut(publish.Scrub(rec.Task.Budget.Model), 100)
	}
	mode := cut(publish.Scrub(prog.Mode), 40)
	if mode == "" {
		mode = cut(publish.Scrub(rec.Task.PassMode()), 40)
	}
	outcome := cut(publish.Scrub(finalOutcome), 40)
	if inProgress {
		stageLabel := cut(publish.Scrub(prog.Stage), 20)
		if stageLabel == "" {
			stageLabel = string(task.StageAgent)
		}
		outcome = "running (" + stageLabel + ")"
	} else if outcome == "" {
		outcome = string(task.Failed)
	}
	return store.Run{
		TaskID:        taskID,
		Issued:        runIssued,
		FinishedAt:    at,
		InProgress:    inProgress,
		Outcome:       outcome,
		Model:         model,
		Rounds:        rounds,
		Tokens:        tokens,
		Usage:         u,
		Reviews:       reviews,
		ReviewStats:   rs,
		Stage:         workerStage(*rec),
		Mode:          mode,
		Why:           cut(publish.Scrub(rec.ModelWhy), maxStageWhy),
		AgentSeconds:  agentSec,
		CheckSeconds:  checkSec,
		ReviewSeconds: reviewSec,
	}, true
}

func sumProgressRounds(rounds []flow.RoundSummary, b task.Budget) (u task.Usage, tokens int64, count int, agentSec, checkSec, reviewSec float64) {
	spend := 2 * b.Tokens()
	kept := rounds[:min(len(rounds), b.MaxRounds())]
	for _, rd := range kept {
		ru := clampBudgetUsage(rd.Usage, spend)
		u.Input += ru.Input
		u.Output += ru.Output
		u.Thinking += ru.Thinking
		u.CacheRead += ru.CacheRead
		tokens += min(max(rd.Tokens, 0), spend)
		agentSec += seconds(rd.AgentSeconds)
		for _, c := range rd.Checks {
			checkSec += seconds(c.Seconds)
		}
		if rd.Review != nil {
			reviewSec += seconds(rd.Review.Seconds)
		}
	}
	u = clampBudgetUsage(u, spend)
	tokens = min(tokens, spend)
	return u, tokens, len(kept), seconds(agentSec), seconds(checkSec), seconds(reviewSec)
}

func clampBudgetUsage(u task.Usage, spend int64) task.Usage {
	return task.Usage{
		Input:     min(max(u.Input, 0), spend),
		Output:    min(max(u.Output, 0), spend),
		Thinking:  min(max(u.Thinking, 0), spend),
		CacheRead: min(max(u.CacheRead, 0), 100*spend),
	}
}

func clampRunReviewStats(rs task.ReviewStats, reviews int, b task.Budget) task.ReviewStats {
	capFindings := max(b.Reviews(), 1) * maxReviewFindingsPerRun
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
		ID:     cut(publish.Scrub(m.ID), 100),
		Label:  cut(publish.Scrub(m.Label), 100),
		Effort: cut(publish.Scrub(m.Effort), 40),
	}
}

func workerStage(rec store.Record) string {
	if rec.State == store.Fixing || rec.Task.Kind == task.KindResolve {
		return "fix"
	}
	return "run"
}

const maxStageWhy = 200

func (o *Orchestrator) recordStageRun(rec *store.Record, stage, outcome string, sr *StageRun, now time.Time) {
	if sr == nil {
		return
	}
	var b task.Budget
	spend := 2 * b.Tokens()
	var u task.Usage
	u.Input = min(max(sr.Usage.Input, 0), spend)
	u.Output = min(max(sr.Usage.Output, 0), spend)
	u.Thinking = min(max(sr.Usage.Thinking, 0), spend)
	u.CacheRead = min(max(sr.Usage.CacheRead, 0), 100*spend)
	finished := sr.FinishedAt
	if finished.IsZero() || finished.After(now.Add(clockSkew)) {
		finished = now
	}
	run := store.Run{
		Stage:        cut(stage, 20),
		FinishedAt:   finished,
		Outcome:      cut(outcome, 40),
		Model:        task.Model{ID: cut(sr.Model.ID, 100), Label: cut(sr.Model.Label, 100), Effort: cut(sr.Model.Effort, 40)},
		Rounds:       min(max(sr.Rounds, 0), b.MaxRounds()),
		Usage:        u,
		Why:          cut(sr.Why, maxStageWhy),
		AgentSeconds: seconds(sr.AgentSeconds),
	}
	rec.AddRun(run)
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

const maxReviewFindingsPerRun = 1000

func runOf(res task.Result, b task.Budget) store.Run {
	spend := 2 * b.Tokens()
	var u task.Usage
	rounds := res.Rounds[:min(len(res.Rounds), b.MaxRounds())]
	for _, r := range rounds {
		u.Input += min(max(r.Usage.Input, 0), spend)
		u.Output += min(max(r.Usage.Output, 0), spend)
		u.Thinking += min(max(r.Usage.Thinking, 0), spend)
		u.CacheRead += min(max(r.Usage.CacheRead, 0), 100*spend)
	}
	u = clampBudgetUsage(u, spend)
	reviews := min(max(res.ReviewsUsed, 0), b.Reviews())
	var rawRS task.ReviewStats
	if res.ReviewStats != nil {
		rawRS = *res.ReviewStats
	}
	run := store.Run{TaskID: res.TaskID, Issued: res.Issued, FinishedAt: res.FinishedAt, Outcome: cut(publish.Scrub(string(res.Outcome)), 40), Mode: cut(publish.Scrub(res.Mode), 40), Rounds: len(rounds),
		Tokens: min(max(res.TotalTokens, 0), spend), Usage: u, Reviews: reviews,
		ReviewStats: clampRunReviewStats(rawRS, reviews, b)}
	// How long each part ran, by the result's word, each bounded so a
	// result can't claim more than a day of it.
	for _, r := range rounds {
		run.AgentSeconds += seconds(r.AgentSeconds)
		for _, c := range r.Checks {
			run.CheckSeconds += seconds(c.Seconds)
		}
		if r.Review != nil {
			run.ReviewSeconds += seconds(r.Review.Seconds)
		}
	}
	run.AgentSeconds, run.CheckSeconds, run.ReviewSeconds = seconds(run.AgentSeconds), seconds(run.CheckSeconds), seconds(run.ReviewSeconds)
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
	if obs, err := o.GitHub.ObservePR(ctx, rec.Ticket.Repo, rec.PR); err == nil {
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
