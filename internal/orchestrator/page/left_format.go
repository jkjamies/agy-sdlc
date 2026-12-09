package page

import (
	"fmt"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

type roundRow struct {
	N          int
	Status     string
	Checks     string
	Review     string
	Input      string
	Output     string
	CacheReads string
	Took       string
	Verdict    string
	Active     bool
}

type pastPassView struct {
	Number        int
	Title         string
	DisclosureKey string
	TaskID        string
	Mode          string
	Outcome       string
	Reason        string
	Summary       string
	FinishedAt    time.Time
	Took          string
	Tokens        string
	Rounds        []roundRow
	CheckHistory  *checkHistoryView
	Steps         string
	StepsAt       string
	ReviewHistory *reviewHistoryView
	Missing       []string
}

func buildPastPassViews(nowTime time.Time, archived []PassLeft, merged []mergedWorkerPass) []pastPassView {
	if len(archived) == 0 {
		return nil
	}
	passNumByKey := map[string]int{}
	modeByKey := map[string]string{}
	runByKey := map[string]*store.Run{}
	for idx, mw := range merged {
		if mw.archive == nil {
			continue
		}
		k := archiveIdentityKey(*mw.archive)
		passNumByKey[k] = idx + 1
		if mw.run != nil {
			runByKey[k] = mw.run
			if mw.run.Mode != "" {
				modeByKey[k] = mw.run.Mode
			}
		}
	}
	views := make([]pastPassView, 0, len(archived))
	for i, pl := range archived {
		l := pl.Left
		idKey := archiveIdentityKey(pl)
		num := passNumByKey[idKey]
		if num <= 0 {
			num = i + 1
		}
		mode := l.Mode
		if mode == "" {
			mode = modeByKey[idKey]
		}
		mode = inferWorkerPassMode(num-1, l.TaskID, mode)
		pu := passUsage(l, runByKey[idKey])
		key := fmt.Sprintf("pass-%s-%d", strings.ToLower(l.TaskID), pl.Seq)
		views = append(views, pastPassView{
			Number:        num,
			Title:         fmt.Sprintf("Pass %d", num),
			DisclosureKey: key,
			TaskID:        l.TaskID,
			Mode:          mode,
			Outcome:       defaultDash(l.Outcome),
			Reason:        l.Reason,
			Summary:       l.Summary,
			FinishedAt:    l.FinishedAt,
			Took:          formatLeftDuration(l),
			Tokens:        formatUsageLine(pu),
			Rounds:        buildRoundRows(nowTime, l.Rounds, nil),
			CheckHistory:  buildCheckHistory(l.Rounds, key, logPrefixArchive),
			Steps:         l.Steps,
			StepsAt:       l.StepsAt,
			ReviewHistory: buildReviewHistory(l.Rounds, key),
			Missing:       l.Missing,
		})
	}
	return views
}

func archiveIdentityKey(pl PassLeft) string {
	return fmt.Sprintf("%s#%d", strings.ToLower(pl.Left.TaskID), pl.Seq)
}

func formatLeftDuration(l RunLeft) string {
	if !l.StartedAt.IsZero() && !l.FinishedAt.IsZero() && l.FinishedAt.After(l.StartedAt) {
		return briefDur(l.FinishedAt.Sub(l.StartedAt))
	}
	var total time.Duration
	for _, rs := range l.Rounds {
		total += roundDuration(rs)
	}
	if total <= 0 {
		return "—"
	}
	return briefDur(total)
}

func roundDuration(rs RoundSummary) time.Duration {
	total := time.Duration(rs.AgentSeconds * float64(time.Second))
	for _, c := range rs.Checks {
		total += c.Took
	}
	if rs.Review != nil {
		total += time.Duration(rs.Review.Seconds * float64(time.Second))
	}
	return total
}

func buildRoundRows(nowTime time.Time, rounds []RoundSummary, live *RunProgress) []roundRow {
	rows := make([]roundRow, 0, len(rounds)+1)
	for _, rs := range rounds {
		input, output, cacheReads := formatRoundUsageCells(rs.Usage)
		rows = append(rows, roundRow{
			N:          rs.N,
			Status:     "done",
			Checks:     formatChecksSummary(rs.Checks),
			Review:     formatReviewSummary(rs.Review),
			Input:      input,
			Output:     output,
			CacheReads: cacheReads,
			Took:       formatRoundTook(rs),
			Verdict:    defaultDash(rs.Verdict),
		})
	}
	if live != nil && live.Round > len(rounds) {
		rows = append(rows, activeRoundRow(nowTime, *live))
	}
	return rows
}

func activeRoundRow(nowTime time.Time, live RunProgress) roundRow {
	checksText := "pending"
	if live.Stage == task.StageChecks && live.CurrentCheck != "" {
		if live.CheckTotal > 0 {
			checksText = fmt.Sprintf("running %s (%d/%d)", short(40, live.CurrentCheck), live.CheckIndex, live.CheckTotal)
		} else {
			checksText = "running " + short(40, live.CurrentCheck)
		}
	} else if len(live.RoundChecks) > 0 {
		checksText = formatChecksSummary(live.RoundChecks)
	}
	reviewText := "pending"
	if live.RateLimitWait != "" {
		reviewText = "rate limit: " + short(40, live.RateLimitWait)
	} else if live.ReviewAttempt > 0 || len(live.ReviewCounts) > 0 || len(live.ReviewFindings) > 0 {
		reviewText = formatLiveReviewSummary(live)
	}
	tookText := "running"
	if !live.UpdatedAt.IsZero() {
		d := nowTime.Sub(live.UpdatedAt)
		if d < 0 {
			d = 0
		}
		if d > 0 {
			tookText = briefDur(d) + " step"
		}
	}
	verdict := live.AgentReason
	if verdict == "" {
		verdict = live.StepBreadcrumb
	}
	if verdict == "" {
		verdict = live.Stage
	}
	input, output, cacheReads := formatRoundUsageCells(activeRoundUsage(live))
	return roundRow{
		N:          live.Round,
		Status:     defaultDash(live.Stage),
		Checks:     checksText,
		Review:     reviewText,
		Input:      input,
		Output:     output,
		CacheReads: cacheReads,
		Took:       tookText,
		Verdict:    short(80, verdict),
		Active:     true,
	}
}

func formatChecksSummary(checks []LeftCheck) string {
	if len(checks) == 0 {
		return "—"
	}
	passed := 0
	var failed []string
	var took time.Duration
	for _, c := range checks {
		took += c.Took
		if c.OK {
			passed++
		} else {
			failed = append(failed, c.Name)
		}
	}
	if len(failed) == 0 {
		return fmt.Sprintf("%d/%d passed (%s)", passed, len(checks), briefDur(took))
	}
	return fmt.Sprintf("%d/%d passed; failed: %s", passed, len(checks), short(40, strings.Join(failed, ", ")))
}

func formatReviewSummary(rev *LeftReview) string {
	if rev == nil {
		return "—"
	}
	if rev.Incomplete != "" {
		return "incomplete: " + short(40, rev.Incomplete)
	}
	if rev.Clean && rev.Blocking == 0 && len(rev.BySeverity) == 0 {
		return fmt.Sprintf("clean (%s)", briefDur(time.Duration(rev.Seconds*float64(time.Second))))
	}
	parts := formatSeverityCounts(rev.BySeverity)
	if len(parts) == 0 {
		if rev.Clean {
			return "clean"
		}
		return fmt.Sprintf("%d blocking", rev.Blocking)
	}
	return strings.Join(parts, ", ")
}

func formatLiveReviewSummary(live RunProgress) string {
	parts := formatSeverityCounts(live.ReviewCounts)
	prefix := "review"
	if live.ReviewAttempt > 0 {
		prefix = fmt.Sprintf("review #%d", live.ReviewAttempt)
	}
	if len(parts) == 0 {
		if n := len(live.ReviewFindings); n > 0 {
			return fmt.Sprintf("%s: %d findings", prefix, n)
		}
		return prefix + " running"
	}
	return prefix + ": " + strings.Join(parts, ", ")
}

func formatRoundsMeta(l RunLeft) string {
	n := len(l.Rounds)
	if n == 0 {
		return ""
	}
	label := fmt.Sprintf("%d %s", n, pluralWord(n, "round", "rounds"))
	if durText := formatLeftDuration(l); durText != "" && durText != "—" {
		return label + " · " + durText
	}
	return label
}

func formatRoundTook(rs RoundSummary) string {
	total := roundDuration(rs)
	if total <= 0 {
		return "—"
	}
	return briefDur(total)
}

func hasNonZeroUsage(u task.Usage) bool {
	u = u.Clamp()
	return u.Input > 0 || u.Output > 0 || u.Thinking > 0 || u.CacheRead > 0
}

func cacheHitRate(input, cacheRead int64) (float64, bool) {
	total := input + cacheRead
	if cacheRead <= 0 || total <= 0 {
		return 0, false
	}
	return float64(cacheRead) * 100 / float64(total), true
}

func formatCacheReads(u task.Usage) string {
	u = u.Clamp()
	s := thousands(u.CacheRead)
	if pct, ok := cacheHitRate(u.Input, u.CacheRead); ok {
		s += fmt.Sprintf(" (%.1f%%)", pct)
	}
	return s
}

func formatUsageLine(u task.Usage) string {
	u = u.Clamp()
	if !hasNonZeroUsage(u) {
		return ""
	}
	out := thousands(u.Output)
	if u.Thinking > 0 {
		out += " (" + thousands(u.Thinking) + " thinking)"
	}
	return "In " + thousands(u.Input) + " · Out " + out + " · Cache " + formatCacheReads(u)
}

func formatRoundUsageCells(u task.Usage) (input, output, cacheReads string) {
	u = u.Clamp()
	if !hasNonZeroUsage(u) {
		return "—", "—", "—"
	}
	input = thousands(u.Input)
	output = thousands(u.Output)
	if u.Thinking > 0 {
		output += ", " + thousands(u.Thinking) + " of it thinking"
	}
	cacheReads = formatCacheReads(u)
	return input, output, cacheReads
}

func activeRoundUsage(live RunProgress) task.Usage {
	u := live.RoundUsage.Clamp()
	if !hasNonZeroUsage(u) && live.Round <= 1 {
		return live.Usage.Clamp()
	}
	return u
}

func formatLeftTokens(l RunLeft) string {
	return formatUsageLine(leftUsageTotal(l))
}

func defaultDash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "—"
	}
	return s
}
