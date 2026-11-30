package main

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"
	"unicode"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/page"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/publisher/flow"
)

const showUsage = "usage: agy-orchestrator show ID"

// showCmd prints what a record's current or last run left, as its page shows
// it: live progress and budget gauges when in flight, round-by-round history,
// how it ended and why, the agent's summary, its last round's checks, the end
// of a failing one's log, the review's findings, and the patch. It only reads,
// so it runs with the orchestrator running too.
func showCmd(args []string) (int, error) {
	pos, rest := leading(args)
	fs, e := newFlags("show")
	if err := fs.Parse(rest); err != nil {
		return 1, err
	}
	if pos = append(pos, fs.Args()...); len(pos) != 1 {
		return 1, errors.New(showUsage)
	}
	dirs, err := e.dirs()
	if err != nil {
		return 1, err
	}
	rec, ok, err := store.Dir{Root: filepath.Join(dirs.Own, "table")}.Get(pos[0])
	if err != nil {
		return 1, err
	}
	if !ok {
		return 1, fmt.Errorf("no record %s", pos[0])
	}
	snap, _ := (queue.Dir{Root: e.queueDir}).Snapshot()
	var (
		prog        flow.Progress
		hasProg     bool
		progErr     error
		planProg    flow.PlanProgress
		hasPlanProg bool
		planErr     error
	)
	switch rec.State {
	case store.Queued, store.Fixing:
		if tid := flow.ActiveTaskID(activeRecord(rec), snap); tid != "" {
			prog, hasProg, progErr = dirs.Progress(tid)
		}
	case store.Found, store.Triaged:
		planProg, hasPlanProg, planErr = dirs.PlanProgress(rec.ID)
	}
	nowTime := time.Now()
	cooldown := cooldownShowLine(rec, snap, nowTime)
	attemptRuns, hasReset, resetAt := currentShowRuns(rec)
	archivedPasses := loadShowPasses(dirs, rec, attemptRuns, hasReset, resetAt)
	if hasProg && liveMatchesArchivedPass(prog, archivedPasses) {
		hasProg = false
	}
	var livePtr *flow.Progress
	if hasProg {
		livePtr = &prog
	}
	mergedWorkers := mergeShowWorkerPasses(attemptRuns, archivedPasses, livePtr)
	activePassNum := len(mergedWorkers) + 1
	run, ok := rec.LastWorkerRun()
	if !ok {
		switch {
		case cooldown != "":
			fmt.Print(cooldown)
			rev := describeCodeRabbitReviews(rec)
			if rev != "" {
				fmt.Print(rev)
			}
			if len(archivedPasses) > 0 {
				if mp := describeMultiPass(rec, attemptRuns, archivedPasses, nil, nowTime); mp != "" {
					if rev == "" {
						fmt.Println()
					}
					fmt.Print(mp)
				}
			}
			return 0, nil
		case hasProg:
			fmt.Print(describeProgressPassFor(rec, prog, snap, nowTime, activePassNum))
			if mp := describeMultiPass(rec, attemptRuns, archivedPasses, &prog, nowTime); mp != "" {
				fmt.Println()
				fmt.Print(mp)
			}
			return 0, nil
		case hasPlanProg:
			fmt.Print(describePlanProgress(rec.ID, planProg, nowTime))
			return 0, nil
		case progErr != nil:
			return 1, fmt.Errorf("%s's live progress can't be read: %w", rec.ID, progErr)
		case planErr != nil:
			return 1, fmt.Errorf("%s's live planning progress can't be read: %w", rec.ID, planErr)
		case len(archivedPasses) > 0:
			if rev := describeCodeRabbitReviews(rec); rev != "" {
				fmt.Print(rev)
			}
			fmt.Print(describeMultiPass(rec, attemptRuns, archivedPasses, nil, nowTime))
			return 0, nil
		case recordReviewStats(rec).HasActivity():
			fmt.Print(describeCodeRabbitReviews(rec))
			return 0, nil
		default:
			return 1, fmt.Errorf("%s has no finished run to show yet", rec.ID)
		}
	}
	l, err := dirs.Left(run.TaskID)
	if err != nil {
		if cooldown != "" {
			fmt.Print(cooldown)
			rev := describeCodeRabbitReviews(rec)
			if rev != "" {
				fmt.Print(rev)
			}
			if len(archivedPasses) > 0 {
				if mp := describeMultiPass(rec, attemptRuns, archivedPasses, nil, nowTime); mp != "" {
					if rev == "" {
						fmt.Println()
					}
					fmt.Print(mp)
				}
			}
			return 0, nil
		}
		if hasProg {
			fmt.Print(describeProgressPassFor(rec, prog, snap, nowTime, activePassNum))
			if mp := describeMultiPass(rec, attemptRuns, archivedPasses, &prog, nowTime); mp != "" {
				fmt.Println()
				fmt.Print(mp)
			}
			return 0, nil
		}
		if hasPlanProg {
			fmt.Print(describePlanProgress(rec.ID, planProg, nowTime))
			return 0, nil
		}
		if len(archivedPasses) > 0 {
			fmt.Printf("Latest run output for %s could not be read: %s\n\n", printable(rec.ID), printable(err.Error()))
			if rev := describeCodeRabbitReviews(rec); rev != "" {
				fmt.Print(rev)
			}
			fmt.Print(describeMultiPass(rec, attemptRuns, archivedPasses, nil, nowTime))
			return 0, nil
		}
		return 1, fmt.Errorf("what %s's last run left can't be read: %w", rec.ID, err)
	}
	if cooldown != "" {
		fmt.Print(cooldown)
		fmt.Println()
	} else if hasProg {
		fmt.Print(describeProgressPassFor(rec, prog, snap, nowTime, activePassNum))
		fmt.Println()
	} else if hasPlanProg {
		fmt.Print(describePlanProgress(rec.ID, planProg, nowTime))
		fmt.Println()
	}
	if rev := describeCodeRabbitReviews(rec); rev != "" {
		fmt.Print(rev)
	}
	runLeft, separateOut := matchShowLeft(run, l, archivedPasses)
	if separateOut != nil {
		fmt.Print(describeSeparateLeft(rec.ID, run, *separateOut))
		if runLeft != nil {
			fmt.Println()
		}
	}
	if runLeft != nil {
		fmt.Print(describeLeft(rec.ID, run, *runLeft))
	}
	if mp := describeMultiPass(rec, attemptRuns, archivedPasses, livePtr, nowTime); mp != "" {
		fmt.Println()
		fmt.Print(mp)
	}
	return 0, nil
}

func cooldownShowLine(rec store.Record, snap queue.Snapshot, nowTime time.Time) string {
	activeCooldown := rec.State == store.Published || (rec.State == store.Queued && flow.TaskQueueStatus(flow.ActiveTaskID(activeRecord(rec), snap), snap) == flow.QueueUnknown)
	if !activeCooldown {
		return ""
	}
	in := page.RetryCooldown(nowTime, rec.RetryAfter)
	if in == "" {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s is waiting on retry cooldown: retrying in %s (next attempt at %s).\n",
		printable(rec.ID), in, rec.RetryAfter.Local().Format("2006-01-02 15:04"))
	if rec.Reason != "" {
		fmt.Fprintf(&b, "Why: %s\n", printable(rec.Reason))
	}
	return b.String()
}

// describeProgress renders an in-flight worker run with active-pass status,
// budget gauges, round-by-round history, streamed findings, and active log tail.
func describeProgress(id string, p flow.Progress, snap queue.Snapshot, nowTime time.Time) string {
	return describeProgressPass(id, p, snap, nowTime, 1)
}

func describeProgressPass(id string, p flow.Progress, snap queue.Snapshot, nowTime time.Time, passNum int) string {
	return describeProgressPassFor(store.Record{ID: id}, p, snap, nowTime, passNum)
}

func describeProgressPassFor(rec store.Record, p flow.Progress, snap queue.Snapshot, nowTime time.Time, passNum int) string {
	var b strings.Builder
	source := p.SourceDir
	if source == "" {
		if p.Resume {
			source = "out.stage"
		} else {
			source = "out"
		}
	}
	fmt.Fprintf(&b, "Current run of %s, of %s (from %s). All of it is the worker's word.\n\n", printable(rec.ID), printable(p.TaskID), printable(source))
	mode := showActivePassMode(rec, p)
	roundLabel := fmt.Sprintf("Round %d", max(p.Round, 1))
	if p.Round <= 0 && p.Stage != "" {
		roundLabel = p.Stage
	}
	fmt.Fprintf(&b, "Active pass: Pass %d · %s (%s)\n", max(passNum, 1), printable(roundLabel), printable(mode))
	pp := pageProgress(p)
	fmt.Fprintf(&b, "Status: %s\n", printable(page.FormatRunLine(nowTime, pp)))
	if ru, rtok := activeFlowRoundUsage(p); hasUsage(ru) || rtok > 0 {
		fmt.Fprintf(&b, "Round tokens: %s\n", formatRoundTokensCLI(ru, rtok))
	}
	if p.LastStepUsage != nil && hasUsage(*p.LastStepUsage) {
		fmt.Fprintf(&b, "Last step: %s\n", formatUsageCLI(*p.LastStepUsage))
	}
	if qst := flow.TaskQueueStatus(p.TaskID, snap); qst != flow.QueueUnknown {
		fmt.Fprintf(&b, "Queue: %s\n", qst)
	}
	if p.Resume {
		b.WriteString("Mode: continue from the previous run's saved patch\n")
	}
	if p.AgentReason != "" {
		fmt.Fprintf(&b, "Why this turn: %s\n", printableText(p.AgentReason))
	}
	if p.StepBreadcrumb != "" {
		fmt.Fprintf(&b, "Latest step: %s\n", printable(p.StepBreadcrumb))
	}
	if p.CurrentCheck != "" {
		fmt.Fprintf(&b, "Current check: %s (%d/%d)\n", printable(p.CurrentCheck), p.CheckIndex, p.CheckTotal)
	}
	if p.ReviewAttempt > 0 {
		fmt.Fprintf(&b, "Review attempt: #%d", p.ReviewAttempt)
		if p.RateLimitWait != "" {
			fmt.Fprintf(&b, " (rate limit: %s)", printable(p.RateLimitWait))
		}
		b.WriteByte('\n')
	}
	b.WriteString("\nBudgets:\n")
	var elapsed time.Duration
	if !p.StartedAt.IsZero() {
		elapsed = nowTime.Sub(p.StartedAt)
		if elapsed < 0 {
			elapsed = 0
		}
	}
	if p.MaxDuration > 0 {
		fmt.Fprintf(&b, "  elapsed:     %s / %s\n", elapsed.Round(time.Second), p.MaxDuration.Round(time.Second))
	} else {
		fmt.Fprintf(&b, "  elapsed:     %s\n", elapsed.Round(time.Second))
	}
	if p.MaxReviews > 0 {
		fmt.Fprintf(&b, "  reviews:     %d / %d\n", p.ReviewsUsed, p.MaxReviews)
	}
	if p.MaxCheckFixes > 0 || p.CheckFixes > 0 {
		fmt.Fprintf(&b, "  check_fixes: %d / %d\n", p.CheckFixes, p.MaxCheckFixes)
	}
	if p.MaxTokens > 0 || p.TotalTokens > 0 {
		if p.MaxTokens > 0 {
			fmt.Fprintf(&b, "  tokens:      %d / %d", p.TotalTokens, p.MaxTokens)
		} else {
			fmt.Fprintf(&b, "  tokens:      %d", p.TotalTokens)
		}
		if hasUsage(p.Usage) {
			fmt.Fprintf(&b, " (%s)", formatUsageCLI(p.Usage))
		}
		b.WriteByte('\n')
	}
	if len(p.Rounds) > 0 || p.Round > 0 {
		writeRoundsTable(&b, p.Rounds, &p)
	}
	if len(p.ReviewFindings) > 0 {
		b.WriteString("\nStreamed CodeRabbit findings:\n")
		for _, f := range p.ReviewFindings {
			where := printable(f.File)
			if f.Line > 0 {
				where += fmt.Sprintf(":%d", f.Line)
			}
			fmt.Fprintf(&b, "  %-8s  %s  %s\n", printable(f.Severity), where, printable(f.Title))
		}
	}
	if len(p.Addressing) > 0 {
		b.WriteString("\nAddressing in this round:\n")
		for _, it := range p.Addressing {
			kind := printable(it.Kind)
			if it.Severity != "" {
				kind += "/" + printable(it.Severity)
			}
			fmt.Fprintf(&b, "  %-16s  %s  %s\n", kind, printable(it.Where), printable(it.Summary))
		}
	}
	if p.ActiveTail != "" {
		b.WriteString("\nActive log tail")
		if p.ActiveLog != "" {
			fmt.Fprintf(&b, " (%s)", printable(p.ActiveLog))
		}
		if p.ActiveLogAt != "" {
			fmt.Fprintf(&b, ", at %s", printable(p.ActiveLogAt))
		}
		fmt.Fprintf(&b, ":\n%s\n", strings.TrimRight(printableText(p.ActiveTail), "\n"))
	}
	return b.String()
}

func describePlanProgress(id string, p flow.PlanProgress, nowTime time.Time) string {
	var b strings.Builder
	elapsed := time.Duration(0)
	if !p.StartedAt.IsZero() {
		elapsed = nowTime.Sub(p.StartedAt)
		if elapsed < 0 {
			elapsed = 0
		}
	}
	fmt.Fprintf(&b, "Current planning pass of %s (%s, elapsed %s).\n", printable(id), printable(page.FormatPlanLine(nowTime, pagePlanProgress(p))), elapsed.Round(time.Second))
	if p.StepBreadcrumb != "" {
		fmt.Fprintf(&b, "Latest step: %s\n", printable(p.StepBreadcrumb))
	}
	if p.Steps != "" {
		b.WriteString("\nThe end of the planning step log")
		if p.StepsAt != "" {
			fmt.Fprintf(&b, ", at %s", printable(p.StepsAt))
		}
		fmt.Fprintf(&b, ":\n%s\n", strings.TrimRight(printableText(p.Steps), "\n"))
	}
	return b.String()
}

func writeRoundsTable(b *strings.Builder, rounds []flow.RoundSummary, live *flow.Progress) {
	b.WriteString("\nRounds (1..N):\n")
	for _, r := range rounds {
		passed, total := 0, len(r.Checks)
		for _, c := range r.Checks {
			if c.OK {
				passed++
			}
		}
		rev := "no review"
		if r.Review != nil {
			if r.Review.Incomplete != "" {
				rev = "review incomplete: " + printable(r.Review.Incomplete)
			} else if r.Review.Clean && r.Review.Blocking == 0 {
				rev = "review clean"
			} else {
				rev = fmt.Sprintf("%d blocking", r.Review.Blocking)
			}
		}
		verdict := r.Verdict
		if verdict == "" {
			verdict = "-"
		}
		fmt.Fprintf(b, "  round %-2d  agent %4.0fs  %s  checks %d/%d  %s  %s\n", r.N, r.AgentSeconds, formatRoundTokensCLI(r.Usage, r.Tokens), passed, total, rev, printable(verdict))
	}
	if live != nil && live.Round > len(rounds) {
		ru, rtok := activeFlowRoundUsage(*live)
		fmt.Fprintf(b, "  round %-2d  active stage=%s  %s  %s\n", live.Round, printable(live.Stage), formatRoundTokensCLI(ru, rtok), printable(live.AgentReason))
	}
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

func describeSeparateLeft(id string, run store.Run, l flow.Left) string {
	taskID := l.TaskID
	if taskID == "" {
		taskID = run.TaskID
	}
	var b strings.Builder
	if !run.FinishedAt.IsZero() && l.FinishedAt.After(run.FinishedAt) {
		fmt.Fprintf(&b, "%s's latest uncollected run, of %s, finished %s (waiting for the next pass to collect it). All of it is the worker's word.\n\n",
			printable(id), printable(taskID), l.FinishedAt.Local().Format("2006-01-02 15:04"))
	} else {
		fmt.Fprintf(&b, "%s's preserved run output, of %s, finished %s (last counted run finished %s). All of it is the worker's word.\n\n",
			printable(id), printable(taskID), l.FinishedAt.Local().Format("2006-01-02 15:04"), run.FinishedAt.Local().Format("2006-01-02 15:04"))
	}
	writeLeftDetails(&b, l)
	return b.String()
}

// describeLeft is what a run left, as show prints it: the summary first,
// and the patch last, as git show prints a commit.
func describeLeft(id string, run store.Run, l flow.Left) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s's last run, of %s, finished %s. All of it is the worker's word.\n\n", printable(id), printable(run.TaskID),
		run.FinishedAt.Local().Format("2006-01-02 15:04"))
	writeLeftDetails(&b, l)
	return b.String()
}

func writeLeftDetails(b *strings.Builder, l flow.Left) {
	fmt.Fprintf(b, "Outcome: %s\n", printable(l.Outcome))
	if l.Reason != "" {
		fmt.Fprintf(b, "Why: %s\n", printableText(l.Reason))
	}
	if l.Summary != "" {
		fmt.Fprintf(b, "The agent's summary: %s\n", printableText(l.Summary))
	}
	if tok := formatLeftTokensCLI(l); tok != "" {
		fmt.Fprintf(b, "Tokens: %s\n", tok)
	}
	if len(l.Missing) > 0 {
		fmt.Fprintf(b, "Not in its outputs: %s.\n", printable(strings.Join(l.Missing, "; ")))
	}
	if len(l.Rounds) > 0 {
		writeRoundsTable(b, l.Rounds, nil)
	}
	if len(l.Checks) > 0 {
		b.WriteString("\nIts last round's checks:\n")
		for _, c := range l.Checks {
			result := "passed"
			if !c.OK {
				result = "FAILED"
			}
			fmt.Fprintf(b, "  %-6s  %s, in %s\n", result, printable(c.Name), time.Duration(c.Seconds*float64(time.Second)).Round(time.Second))
		}
	}
	if l.Tail != "" {
		fmt.Fprintf(b, "\nThe end of %s's log", printable(l.Failed))
		if l.TailAt != "" {
			fmt.Fprintf(b, ", at %s", printable(l.TailAt))
		}
		fmt.Fprintf(b, ":\n%s\n", strings.TrimRight(printableText(l.Tail), "\n"))
	}
	if l.Steps != "" {
		b.WriteString("\nThe end of the agent's step log")
		if l.StepsAt != "" {
			fmt.Fprintf(b, ", at %s", printable(l.StepsAt))
		}
		fmt.Fprintf(b, ":\n%s\n", strings.TrimRight(printableText(l.Steps), "\n"))
	}
	if len(l.Findings) > 0 {
		b.WriteString("\nThe review's findings:\n")
		for _, f := range l.Findings {
			where := printable(f.File)
			if f.Line > 0 {
				where += fmt.Sprintf(":%d", f.Line)
			}
			fmt.Fprintf(b, "  %-8s  %s  %s\n", printable(f.Severity), where, printable(f.Title))
		}
	}
	if l.Patch != "" {
		b.WriteString("\nThe patch")
		if l.PatchAt != "" {
			fmt.Fprintf(b, ", whole at %s", printable(l.PatchAt))
		}
		if l.PatchCut {
			b.WriteString("; only its start is here, as it runs longer")
		}
		fmt.Fprintf(b, ":\n%s\n", strings.TrimRight(printableText(l.Patch), "\n"))
	}
}

// printableText is printable for text of many lines, such as a log or a
// patch: it keeps line ends and tabs.
func printableText(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t':
			return r
		case unicode.IsControl(r) || unicode.Is(unicode.Cf, r):
			return -1
		}
		return r
	}, s)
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
		out = append(out, page.LeftFinding{Severity: f.Severity, File: f.File, Title: f.Title, Line: f.Line})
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
				Filtered:   r.Review.Filtered,
				BySeverity: r.Review.BySeverity,
				Incomplete: r.Review.Incomplete,
			}
			rev = &cp
		}
		out = append(out, page.RoundSummary{
			N:            r.N,
			AgentSeconds: r.AgentSeconds,
			Tokens:       r.Tokens,
			Usage:        r.Usage.Clamp(),
			Checks:       pageChecks(r.Checks),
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
		MaxReviews:     p.MaxReviews,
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
		Outcome: l.Outcome, Reason: l.Reason, Summary: l.Summary,
		Rounds: pageRounds(l.Rounds), Usage: l.Usage.Clamp(), Checks: pageChecks(l.Checks),
		Failed: l.Failed, Tail: l.Tail, TailAt: l.TailAt,
		Steps: l.Steps, StepsAt: l.StepsAt,
		Findings: pageFindings(l.Findings),
		Patch:    l.Patch, PatchCut: l.PatchCut, PatchAt: l.PatchAt, Missing: l.Missing,
	}
}

func pagePassLeft(pl flow.PassLeft) page.PassLeft {
	return page.PassLeft{Seq: pl.Seq, Left: pageLeft(pl.Left)}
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

type mergedShowPass struct {
	run     *store.Run
	archive *flow.PassLeft
	orderAt time.Time
	seq     int
	origIdx int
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

func mergeShowWorkerPasses(attemptRuns []store.Run, passes []flow.PassLeft, live *flow.Progress) []mergedShowPass {
	matchedRun := make([]bool, len(attemptRuns))
	var out []mergedShowPass
	for i := range passes {
		pl := passes[i]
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
		if match == nil && (live == nil || !strings.EqualFold(live.TaskID, pl.Left.TaskID)) {
			for j := len(attemptRuns) - 1; j >= 0; j-- {
				if matchedRun[j] || attemptRuns[j].TaskID == "" || !attemptRuns[j].InProgress {
					continue
				}
				if strings.EqualFold(attemptRuns[j].TaskID, pl.Left.TaskID) && (attemptRuns[j].Issued.IsZero() || (!pl.Left.FinishedAt.IsZero() && !pl.Left.FinishedAt.Before(attemptRuns[j].Issued))) {
					matchedRun[j] = true
					rCopy := attemptRuns[j]
					match = &rCopy
					break
				}
			}
		}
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
		if matchedRun[j] || attemptRuns[j].TaskID == "" {
			continue
		}
		if attemptRuns[j].InProgress && live != nil && strings.EqualFold(attemptRuns[j].TaskID, live.TaskID) {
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

func showLeftUsage(l flow.Left) (task.Usage, int64) {
	var roundUsage task.Usage
	var legacy int64
	for _, r := range l.Rounds {
		ru := r.Usage.Clamp()
		if hasUsage(ru) {
			roundUsage.Input += ru.Input
			roundUsage.Output += ru.Output
			roundUsage.Thinking += ru.Thinking
			roundUsage.CacheRead += ru.CacheRead
		} else {
			legacy += max(r.Tokens, 0)
		}
	}
	u := l.Usage.Clamp()
	if hasUsage(u) {
		if !hasUsage(roundUsage) {
			return u, 0
		}
		return u, legacy
	}
	return roundUsage, legacy
}

func describeMultiPass(rec store.Record, attemptRuns []store.Run, passes []flow.PassLeft, live *flow.Progress, nowTime time.Time) string {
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
		return ""
	}
	var b strings.Builder
	var totalRounds int
	var totalDur time.Duration
	var totalUsage task.Usage
	var legacyTokens int64
	addUsage := func(u task.Usage, legacy int64) {
		clamped := u.Clamp()
		if hasUsage(clamped) {
			totalUsage.Input += clamped.Input
			totalUsage.Output += clamped.Output
			totalUsage.Thinking += clamped.Thinking
			totalUsage.CacheRead += clamped.CacheRead
		}
		if legacy > 0 {
			legacyTokens += legacy
		}
	}
	addRunUsage := func(u task.Usage, tok int64) {
		clamped := u.Clamp()
		if hasUsage(clamped) {
			addUsage(clamped, 0)
			return
		}
		addUsage(task.Usage{}, tok)
	}
	type item struct {
		label   string
		mode    string
		outcome string
		rounds  int
	}
	var items []item
	for _, r := range attemptRuns {
		if r.TaskID != "" {
			continue
		}
		totalRounds += max(r.Rounds, 0)
		totalDur += time.Duration((r.AgentSeconds + r.CheckSeconds + r.ReviewSeconds) * float64(time.Second))
		addRunUsage(r.Usage, r.Tokens)
		items = append(items, item{label: r.StageName(), mode: r.StageName(), outcome: r.Outcome, rounds: r.Rounds})
	}
	for i, mw := range merged {
		if mw.archive != nil {
			l := mw.archive.Left
			mode := l.Mode
			if mode == "" && mw.run != nil {
				mode = mw.run.Mode
			}
			mode = inferShowWorkerMode(i, l.TaskID, mode)
			totalRounds += len(l.Rounds)
			if !l.StartedAt.IsZero() && !l.FinishedAt.IsZero() && l.FinishedAt.After(l.StartedAt) {
				totalDur += l.FinishedAt.Sub(l.StartedAt)
			}
			lu, lt := showLeftUsage(l)
			if !hasUsage(lu) && lt == 0 && mw.run != nil {
				lu = mw.run.Usage.Clamp()
				if !hasUsage(lu) {
					lt = max(mw.run.Tokens, 0)
				}
			}
			addUsage(lu, lt)
			items = append(items, item{label: fmt.Sprintf("Pass %d", i+1), mode: mode, outcome: l.Outcome, rounds: len(l.Rounds)})
			continue
		}
		r := *mw.run
		mode := inferShowWorkerMode(i, r.TaskID, r.Mode)
		totalRounds += max(r.Rounds, 0)
		totalDur += time.Duration((r.AgentSeconds + r.CheckSeconds + r.ReviewSeconds) * float64(time.Second))
		addRunUsage(r.Usage, r.Tokens)
		items = append(items, item{label: fmt.Sprintf("Pass %d", i+1), mode: mode, outcome: r.Outcome, rounds: r.Rounds})
	}
	if live != nil {
		activeRounds := max(live.Round, len(live.Rounds))
		totalRounds += activeRounds
		if !live.StartedAt.IsZero() {
			if d := nowTime.Sub(live.StartedAt); d > 0 {
				totalDur += d
			}
		}
		addRunUsage(live.Usage, live.TotalTokens)
		items = append(items, item{label: fmt.Sprintf("Pass %d", workerCount+1), mode: showActivePassMode(rec, *live), outcome: "running", rounds: activeRounds})
	}
	fmt.Fprintf(&b, "Multi-pass summary for %s: %d passes, %d rounds, %s",
		printable(rec.ID), totalPasses, totalRounds, totalDur.Round(time.Second))
	if tok := formatUsageAndLegacyCLI(totalUsage, legacyTokens); tok != "" {
		fmt.Fprintf(&b, ", %s", tok)
	}
	b.WriteString("\n")
	for _, it := range items {
		fmt.Fprintf(&b, "  %-10s  %-14s  %-14s  rounds=%d\n", printable(it.label), printable(it.mode), printable(it.outcome), it.rounds)
	}
	if len(passes) > 0 {
		b.WriteString("\nPast passes:\n")
		for i, mw := range merged {
			if mw.archive == nil {
				continue
			}
			l := mw.archive.Left
			mode := l.Mode
			if mode == "" && mw.run != nil {
				mode = mw.run.Mode
			}
			mode = inferShowWorkerMode(i, l.TaskID, mode)
			fmt.Fprintf(&b, "\nPass %d (%s, %s, outcome=%s):\n", i+1, printable(l.TaskID), printable(mode), printable(l.Outcome))
			if l.Reason != "" {
				fmt.Fprintf(&b, "  Why: %s\n", printableText(l.Reason))
			}
			if len(l.Rounds) > 0 {
				writeRoundsTable(&b, l.Rounds, nil)
			}
			if l.Tail != "" {
				fmt.Fprintf(&b, "  End of %s's log:\n%s\n", printable(l.Failed), strings.TrimRight(printableText(l.Tail), "\n"))
			}
			if l.Steps != "" {
				fmt.Fprintf(&b, "  End of the agent's step log:\n%s\n", strings.TrimRight(printableText(l.Steps), "\n"))
			}
		}
	}
	return b.String()
}

func hasUsage(u task.Usage) bool {
	u = u.Clamp()
	return u.Input > 0 || u.Output > 0 || u.Thinking > 0 || u.CacheRead > 0
}

func formatUsageCLI(u task.Usage) string {
	u = u.Clamp()
	out := fmt.Sprintf("%d", u.Output)
	if u.Thinking > 0 {
		out += fmt.Sprintf(" (%d thinking)", u.Thinking)
	}
	cache := fmt.Sprintf("%d", u.CacheRead)
	if totalPrompt := u.Input + u.CacheRead; u.CacheRead > 0 && totalPrompt > 0 {
		cache += fmt.Sprintf(" (%.1f%%)", float64(u.CacheRead)*100/float64(totalPrompt))
	}
	return fmt.Sprintf("in %d / out %s / cache %s", u.Input, out, cache)
}

func formatRoundTokensCLI(u task.Usage, tokens int64) string {
	u = u.Clamp()
	if u.Input > 0 || u.Output > 0 || u.CacheRead > 0 {
		return formatUsageCLI(u)
	}
	return fmt.Sprintf("tokens %-7d", max(tokens, 0))
}

func activeFlowRoundUsage(live flow.Progress) (task.Usage, int64) {
	u := live.RoundUsage.Clamp()
	tok := max(live.RoundTokens, 0)
	if !hasUsage(u) && tok == 0 && live.Round <= 1 {
		return live.Usage.Clamp(), max(live.TotalTokens, 0)
	}
	return u, tok
}

func formatUsageAndLegacyCLI(u task.Usage, legacy int64) string {
	u = u.Clamp()
	if hasUsage(u) {
		s := formatUsageCLI(u)
		if legacy > 0 {
			combined := u.Input + u.Output + legacy
			s += fmt.Sprintf(" + %d legacy (%d total)", legacy, combined)
		}
		return s
	}
	if legacy > 0 {
		return fmt.Sprintf("%d total", legacy)
	}
	return ""
}

func formatLeftTokensCLI(l flow.Left) string {
	u, legacy := showLeftUsage(l)
	return formatUsageAndLegacyCLI(u, legacy)
}

func recordReviewStats(rec store.Record) task.ReviewStats {
	var sum task.ReviewStats
	if rec.Total.ReviewStats.HasActivity() {
		sum = rec.Total.ReviewStats
	} else {
		for _, run := range rec.Runs {
			sum.Add(run.ReviewStats)
		}
	}
	legacyCLI := rec.Total.Reviews
	if legacyCLI == 0 {
		for _, run := range rec.Runs {
			legacyCLI += run.Reviews
		}
	}
	if legacyCLI == 0 {
		legacyCLI = rec.Reviews
	}
	if sum.CLIReviews < legacyCLI {
		sum.CLIReviews = legacyCLI
	}
	return sum
}

func describeCodeRabbitReviews(rec store.Record) string {
	rs := recordReviewStats(rec)
	if !rs.HasActivity() {
		return ""
	}
	var b strings.Builder
	b.WriteString("CodeRabbit reviews:\n")
	w := tabwriter.NewWriter(&b, 0, 0, 2, ' ', tabwriter.AlignRight)
	fmt.Fprintln(w, "\tcli\tpr\ttotal\tcritical\tmajor\tminor\tnitpick\taccepted\trejected\tescalated\t")
	fmt.Fprintf(w, "%s\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t\n",
		printable(rec.ID), rs.CLIReviews, rs.PRReviews, rs.TotalRuns(),
		rs.Critical, rs.Major, rs.Minor, rs.Nitpick,
		rs.Accepted, rs.Rejected, rs.Escalated)
	_ = w.Flush()
	b.WriteByte('\n')
	return b.String()
}
