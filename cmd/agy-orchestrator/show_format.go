package main

import (
	"fmt"
	"io"
	"strings"
	"time"
	"unicode"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/page"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/usage"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/publisher/flow"
)

const (
	showCheckPassed      = "passed"
	showCheckFailed      = "FAILED"
	showReviewClean      = "clean"
	showReviewFindings   = "findings"
	showReviewIncomplete = "incomplete"
	showLatestLabel      = "latest"
	showSeverityQuestion = "question"
	showSeverityUnknown  = "unknown"
)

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
	writeProgressHeader(&b, rec, p, snap, nowTime, passNum)
	writeProgressBudgets(&b, p, nowTime)
	if len(p.Rounds) > 0 || p.Round > 0 {
		writeRoundsTable(&b, p.Rounds, &p)
	}
	writeStreamedFindings(&b, p.ReviewFindings)
	writeAddressingItems(&b, p.Addressing)
	writeActiveLogTail(&b, p)
	return b.String()
}

func writeProgressHeader(w io.Writer, rec store.Record, p flow.Progress, snap queue.Snapshot, nowTime time.Time, passNum int) {
	source := p.SourceDir
	if source == "" {
		if p.Resume {
			source = "out.stage"
		} else {
			source = "out"
		}
	}
	fmt.Fprintf(w, "Current run of %s, of %s (from %s). All of it is the worker's word.\n\n", printable(rec.ID), printable(p.TaskID), printable(source))
	mode := showActivePassMode(rec, p)
	roundLabel := fmt.Sprintf("Round %d", max(p.Round, 1))
	if p.Round <= 0 && p.Stage != "" {
		roundLabel = p.Stage
	}
	fmt.Fprintf(w, "Active pass: Pass %d · %s (%s)\n", max(passNum, 1), printable(roundLabel), printable(mode))
	pp := pageProgress(p)
	fmt.Fprintf(w, "Status: %s\n", printable(page.FormatRunLine(nowTime, pp)))
	if ru := activeFlowRoundUsage(p); hasUsage(ru) {
		fmt.Fprintf(w, "Round tokens: %s\n", formatUsageCLI(ru))
	}
	if p.LastStepUsage != nil && hasUsage(*p.LastStepUsage) {
		fmt.Fprintf(w, "Last step: %s\n", formatUsageCLI(*p.LastStepUsage))
	}
	if qst := flow.TaskQueueStatus(p.TaskID, snap); qst != flow.QueueUnknown {
		fmt.Fprintf(w, "Queue: %s\n", qst)
	}
	if p.Resume {
		fmt.Fprint(w, "Mode: continue from the previous run's saved patch\n")
	}
	if p.AgentReason != "" {
		fmt.Fprintf(w, "Why this turn: %s\n", printableText(p.AgentReason))
	}
	if p.StepBreadcrumb != "" {
		fmt.Fprintf(w, "Latest step: %s\n", printable(p.StepBreadcrumb))
	}
	if p.CurrentCheck != "" {
		fmt.Fprintf(w, "Current check: %s (%d/%d)\n", printable(p.CurrentCheck), p.CheckIndex, p.CheckTotal)
	}
	if p.ReviewAttempt > 0 {
		fmt.Fprintf(w, "Review attempt: #%d", p.ReviewAttempt)
		if p.RateLimitWait != "" {
			fmt.Fprintf(w, " (rate limit: %s)", printable(p.RateLimitWait))
		}
		fmt.Fprintln(w)
	}
}

func clampedElapsed(nowTime, startedAt time.Time) time.Duration {
	if startedAt.IsZero() {
		return 0
	}
	elapsed := nowTime.Sub(startedAt)
	if elapsed < 0 {
		return 0
	}
	return elapsed
}

func writeProgressBudgets(w io.Writer, p flow.Progress, nowTime time.Time) {
	fmt.Fprint(w, "\nBudgets:\n")
	elapsed := clampedElapsed(nowTime, p.StartedAt)
	if p.MaxDuration > 0 {
		fmt.Fprintf(w, "  elapsed:     %s / %s\n", elapsed.Round(time.Second), p.MaxDuration.Round(time.Second))
	} else {
		fmt.Fprintf(w, "  elapsed:     %s\n", elapsed.Round(time.Second))
	}
	if p.MaxCheckFixes > 0 || p.CheckFixes > 0 {
		fmt.Fprintf(w, "  check_fixes: %d / %d\n", p.CheckFixes, p.MaxCheckFixes)
	}
	u := p.Usage.Clamp()
	usedTokens := u.Input + u.Output
	if p.MaxTokens > 0 || usedTokens > 0 || hasUsage(u) {
		if p.MaxTokens > 0 {
			fmt.Fprintf(w, "  tokens:      %d / %d", usedTokens, p.MaxTokens)
		} else {
			fmt.Fprintf(w, "  tokens:      %d", usedTokens)
		}
		if hasUsage(u) {
			fmt.Fprintf(w, " (%s)", formatUsageCLI(u))
		}
		fmt.Fprintln(w)
	}
}

func writeStreamedFindings(w io.Writer, findings []flow.LeftFinding) {
	if len(findings) == 0 {
		return
	}
	fmt.Fprint(w, "\nStreamed CodeRabbit findings:\n")
	for _, f := range findings {
		fmt.Fprintf(w, "  %-8s  %s  %s\n", printable(f.Severity), formatFindingLocation(f.File, f.Line), printable(f.Title))
	}
}

func writeAddressingItems(w io.Writer, items []task.ProgressItem) {
	if len(items) == 0 {
		return
	}
	fmt.Fprint(w, "\nAddressing in this round:\n")
	for _, it := range items {
		kind := printable(it.Kind)
		if it.Severity != "" {
			kind += "/" + printable(it.Severity)
		}
		fmt.Fprintf(w, "  %-16s  %s  %s\n", kind, printable(it.Where), printable(it.Summary))
	}
}

func writeActiveLogTail(w io.Writer, p flow.Progress) {
	if p.ActiveTail == "" {
		return
	}
	fmt.Fprint(w, "\nActive log tail")
	if p.ActiveLog != "" {
		fmt.Fprintf(w, " (%s)", printable(p.ActiveLog))
	}
	if p.ActiveLogAt != "" {
		fmt.Fprintf(w, ", at %s", printable(p.ActiveLogAt))
	}
	fmt.Fprintf(w, ":\n%s\n", strings.TrimRight(printableText(p.ActiveTail), "\n"))
}

func describePlanProgress(id string, p flow.PlanProgress, nowTime time.Time) string {
	var b strings.Builder
	elapsed := clampedElapsed(nowTime, p.StartedAt)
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

func countPassedChecks(checks []flow.LeftCheck) int {
	passed := 0
	for _, c := range checks {
		if c.OK {
			passed++
		}
	}
	return passed
}

func formatFindingLocation(file string, line int) string {
	where := printable(file)
	if line > 0 {
		where += fmt.Sprintf(":%d", line)
	}
	return where
}

func writeRoundsTable(w io.Writer, rounds []flow.RoundSummary, live *flow.Progress) {
	fmt.Fprint(w, "\nRounds (1..N):\n")
	for _, r := range rounds {
		passed := countPassedChecks(r.Checks)
		rev := "no review"
		if r.Review != nil {
			switch {
			case r.Review.Incomplete != "":
				rev = "review incomplete: " + printable(r.Review.Incomplete)
			case r.Review.Clean && r.Review.Blocking == 0:
				rev = "review clean"
			default:
				rev = fmt.Sprintf("%d blocking", r.Review.Blocking)
			}
		}
		verdict := r.Verdict
		if verdict == "" {
			verdict = "-"
		}
		fmt.Fprintf(w, "  round %-2d  agent %4.0fs  %s  checks %d/%d  %s  %s\n", r.N, r.AgentSeconds, formatRoundTokensCLI(r.Usage), passed, len(r.Checks), rev, printable(verdict))
	}
	if live != nil && live.Round > len(rounds) {
		ru := activeFlowRoundUsage(*live)
		fmt.Fprintf(w, "  round %-2d  active stage=%s  %s  %s\n", live.Round, printable(live.Stage), formatRoundTokensCLI(ru), printable(live.AgentReason))
	}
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

func writeLeftDetails(w io.Writer, l flow.Left) {
	fmt.Fprintf(w, "Outcome: %s\n", printable(l.Outcome))
	if l.Reason != "" {
		fmt.Fprintf(w, "Why: %s\n", printableText(l.Reason))
	}
	if l.Summary != "" {
		fmt.Fprintf(w, "The agent's summary: %s\n", printableText(l.Summary))
	}
	if tok := formatLeftTokensCLI(l); tok != "" {
		fmt.Fprintf(w, "Tokens: %s\n", tok)
	}
	if len(l.Missing) > 0 {
		fmt.Fprintf(w, "Not in its outputs: %s.\n", printable(strings.Join(l.Missing, "; ")))
	}
	if len(l.Rounds) > 0 {
		writeRoundsTable(w, l.Rounds, nil)
	}
	writeChecksHistory(w, l.Rounds, "")
	writeStepsTail(w, l.Steps, l.StepsAt)
	writeReviewHistory(w, l.Rounds, "")
	writePatchSection(w, l)
}

func writeStepsTail(w io.Writer, steps, stepsAt string) {
	if steps == "" {
		return
	}
	fmt.Fprint(w, "\nThe end of the agent's step log")
	if stepsAt != "" {
		fmt.Fprintf(w, ", at %s", printable(stepsAt))
	}
	fmt.Fprintf(w, ":\n%s\n", strings.TrimRight(printableText(steps), "\n"))
}

func writePatchSection(w io.Writer, l flow.Left) {
	if l.Patch == "" {
		return
	}
	fmt.Fprint(w, "\nThe patch")
	if l.PatchAt != "" {
		fmt.Fprintf(w, ", whole at %s", printable(l.PatchAt))
	}
	if l.PatchCut {
		fmt.Fprint(w, "; only its start is here, as it runs longer")
	}
	fmt.Fprintf(w, ":\n%s\n", strings.TrimRight(printableText(l.Patch), "\n"))
}

func showRoundFailedCheck(r flow.RoundSummary) string {
	if r.Failed != "" {
		return r.Failed
	}
	for _, c := range r.Checks {
		if !c.OK {
			return c.Name
		}
	}
	return ""
}

func writeChecksHistory(w io.Writer, rounds []flow.RoundSummary, indent string) {
	type item struct {
		round    flow.RoundSummary
		roundNum int
	}
	var checked []item
	for i, r := range rounds {
		if len(r.Checks) == 0 && r.Failed == "" && r.Tail == "" {
			continue
		}
		num := r.N
		if num <= 0 {
			num = i + 1
		}
		checked = append(checked, item{round: r, roundNum: num})
	}
	if len(checked) == 0 {
		return
	}
	fmt.Fprintf(w, "\n%sChecks (1..N):\n", indent)
	for i, it := range checked {
		writeRoundChecks(w, it.roundNum, it.round, i == len(checked)-1, indent)
	}
}

func writeRoundChecks(w io.Writer, roundNum int, r flow.RoundSummary, latest bool, indent string) {
	passed := countPassedChecks(r.Checks)
	failedName := showRoundFailedCheck(r)
	status := showCheckPassed
	if failedName != "" {
		status = "failed: " + printable(failedName)
	}
	if latest {
		status = showLatestLabel + ", " + status
	}
	if len(r.Checks) > 0 {
		fmt.Fprintf(w, "%s  Round %d (%s, %d/%d passed):\n", indent, roundNum, status, passed, len(r.Checks))
	} else {
		fmt.Fprintf(w, "%s  Round %d (%s):\n", indent, roundNum, status)
	}
	for _, c := range r.Checks {
		result := showCheckPassed
		if !c.OK {
			result = showCheckFailed
		}
		fmt.Fprintf(w, "%s    %-6s  %s, in %s\n", indent, result, printable(c.Name), time.Duration(c.Seconds*float64(time.Second)).Round(time.Second))
	}
	if r.Tail != "" {
		fmt.Fprintf(w, "%s  The end of %s's log", indent, printable(failedName))
		if r.TailAt != "" {
			fmt.Fprintf(w, ", at %s", printable(r.TailAt))
		}
		fmt.Fprintf(w, ":\n%s\n", strings.TrimRight(printableText(r.Tail), "\n"))
	}
}

func writeReviewHistory(w io.Writer, rounds []flow.RoundSummary, indent string) {
	type item struct {
		rev      *flow.LeftReview
		roundNum int
	}
	var reviewed []item
	for i, r := range rounds {
		if r.Review == nil {
			continue
		}
		num := r.N
		if num <= 0 {
			num = i + 1
		}
		reviewed = append(reviewed, item{rev: r.Review, roundNum: num})
	}
	if len(reviewed) == 0 {
		return
	}
	fmt.Fprintf(w, "\n%sReview findings (1..N):\n", indent)
	for i, it := range reviewed {
		writeRoundReview(w, it.roundNum, it.rev, i == len(reviewed)-1, indent)
	}
}

func writeRoundReview(w io.Writer, roundNum int, rev *flow.LeftReview, latest bool, indent string) {
	status := showReviewClean
	switch {
	case rev.Incomplete != "":
		status = showReviewIncomplete + ": " + printable(rev.Incomplete)
	case rev.Blocking > 0:
		status = fmt.Sprintf("%d blocking", rev.Blocking)
	case !rev.Clean:
		status = showReviewFindings
	}
	if latest {
		status = showLatestLabel + ", " + status
	}
	fmt.Fprintf(w, "%s  Round %d (%s):\n", indent, roundNum, status)
	if len(rev.Findings) == 0 {
		if rev.Incomplete != "" {
			fmt.Fprintf(w, "%s    Review did not finish.\n", indent)
		} else {
			fmt.Fprintf(w, "%s    No findings in this round.\n", indent)
		}
		return
	}
	for _, f := range rev.Findings {
		sev := printable(f.Severity)
		if f.Question {
			sev = showSeverityQuestion
		} else if sev == "" {
			sev = showSeverityUnknown
		}
		fmt.Fprintf(w, "%s    %-8s  %s  %s\n", indent, sev, formatFindingLocation(f.File, f.Line), printable(f.Title))
	}
}

func describeMultiPass(rec store.Record, attemptRuns []store.Run, passes []flow.PassLeft, live *flow.Progress, nowTime time.Time) string {
	sum, ok := buildMultiPassSummary(rec, attemptRuns, passes, live, nowTime)
	if !ok {
		return ""
	}
	var b strings.Builder
	writeMultiPassSummary(&b, rec.ID, sum)
	if len(passes) > 0 {
		writePastPasses(&b, sum.merged)
	}
	return b.String()
}

func writeMultiPassSummary(w io.Writer, id string, sum multiPassSummary) {
	fmt.Fprintf(w, "Multi-pass summary for %s: %d passes, %d rounds, %s",
		printable(id), sum.totalPasses, sum.totalRounds, sum.totalDur.Round(time.Second))
	if hasUsage(sum.totalUsage) {
		fmt.Fprintf(w, ", %s", formatUsageCLI(sum.totalUsage))
	}
	fmt.Fprintln(w)
	for _, row := range sum.rows {
		fmt.Fprintf(w, "  %-10s  %-14s  %-14s  rounds=%d\n", printable(row.label), printable(row.mode), printable(row.outcome), row.rounds)
	}
}

func writePastPasses(w io.Writer, merged []mergedShowPass) {
	fmt.Fprint(w, "\nPast passes:\n")
	for i, mw := range merged {
		if mw.archive == nil {
			continue
		}
		l := mw.archive.Left
		mode := mergedShowPassMode(i, mw)
		fmt.Fprintf(w, "\nPass %d (%s, %s, outcome=%s):\n", i+1, printable(l.TaskID), printable(mode), printable(l.Outcome))
		if l.Reason != "" {
			fmt.Fprintf(w, "  Why: %s\n", printableText(l.Reason))
		}
		if len(l.Rounds) > 0 {
			writeRoundsTable(w, l.Rounds, nil)
		}
		writeChecksHistory(w, l.Rounds, "  ")
		if l.Steps != "" {
			fmt.Fprintf(w, "  End of the agent's step log:\n%s\n", strings.TrimRight(printableText(l.Steps), "\n"))
		}
		writeReviewHistory(w, l.Rounds, "  ")
	}
}

func describeCodeRabbitReviews(rec store.Record) string {
	rs := recordReviewStats(rec)
	if !rs.HasActivity() {
		return ""
	}
	var b strings.Builder
	writeReviewStatsTable(&b, "CodeRabbit reviews:", []usage.Line{{Key: rec.ID, ReviewStats: rs}})
	return b.String()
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

func formatRoundTokensCLI(u task.Usage) string {
	u = u.Clamp()
	if hasUsage(u) {
		return formatUsageCLI(u)
	}
	return "tokens -"
}

func formatLeftTokensCLI(l flow.Left) string {
	u := showLeftUsage(l)
	if !hasUsage(u) {
		return ""
	}
	return formatUsageCLI(u)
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
