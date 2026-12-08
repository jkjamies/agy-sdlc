package page

import (
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

type gaugeView struct {
	Label  string
	Text   string
	Sub    string
	Level  string
	Value  int64
	Cap    int64
	HasCap bool
}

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

type liveView struct {
	RunProgress
	Elapsed     string
	SourceLabel string
	HasStep     bool
	StepNum     int
	LastStep    string
	Gauges      []gaugeView
	RoundRows   []roundRow
	QueueNote   string
}

type planView struct {
	PlanProgress
	Elapsed string
	HasStep bool
	StepNum int
}

type activeBanner struct {
	Title       string
	Mode        string
	Stage       string
	Step        string
	Elapsed     string
	RoundTokens string
}

const (
	disclosurePrefixLeft  = "left"
	disclosureKindChecks  = "checks"
	disclosureKindReview  = "review"
	disclosureKindPatch   = "patch"
	patchDisclosurePrefix = disclosureKindPatch + "-"

	diffGitPrefix  = "diff --git "
	diffHunkPrefix = "@@"
	diffAddPrefix  = "+"
	diffDelPrefix  = "-"

	diffKindFile = "file"
	diffKindHunk = "hunk"
	diffKindAdd  = "add"
	diffKindDel  = "del"

	pillClassOK   = "ok"
	pillClassFail = "fail"
	pillClassWarn = "warn"

	checkStatusPassed      = "passed"
	checkStatusFailed      = "failed"
	reviewStatusClean      = "clean"
	reviewStatusFindings   = "findings"
	reviewStatusIncomplete = "incomplete"
	latestBadgePrefix      = "latest · "

	logPrefixCurrent = "Its log is at"
	logPrefixArchive = "Archived at"

	severityCritical = "critical"
	severityHigh     = "high"
	severityMajor    = "major"
	severityMedium   = "medium"
	severityMinor    = "minor"
	severityLow      = "low"
	severityNitpick  = "nitpick"
	severityInfo     = "info"
	severityQuestion = "question"
	severityUnknown  = "unknown"

	maxCheckPillNameRunes    = 28
	maxReviewIncompleteRunes = 60
	maxFindingSeverityRunes  = 20
	maxFindingWhereRunes     = 160
)

type checkHistoryView struct {
	CountLabel string
	Earlier    []checkRoundView
	Latest     checkRoundView
}

type checkRoundView struct {
	N             int
	DisclosureKey string
	StatusClass   string
	StatusLabel   string
	Summary       string
	Checks        []LeftCheck
	Failed        string
	Tail          string
	TailAt        string
	LogPrefix     string
}

type reviewHistoryView struct {
	CountLabel string
	Earlier    []reviewRoundView
	Latest     reviewRoundView
}

type reviewRoundView struct {
	N             int
	DisclosureKey string
	StatusClass   string
	StatusLabel   string
	Summary       string
	Incomplete    string
	Findings      []findingRowView
}

type findingRowView struct {
	SeverityClass string
	SeverityLabel string
	Where         string
	Title         string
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

func buildActiveRunBanner(nowTime time.Time, row Row, prog RunProgress, passNum int) activeBanner {
	stage := prog.Stage
	if stage == "" {
		stage = "running"
	}
	title := fmt.Sprintf("Pass %d · Round %d", passNum, max(prog.Round, 1))
	if prog.Round <= 0 {
		title = fmt.Sprintf("Pass %d · %s", passNum, stage)
	}
	step := activeBannerStep(prog)
	var elapsedText string
	if !prog.StartedAt.IsZero() {
		elapsed := nowTime.Sub(prog.StartedAt)
		if elapsed < 0 {
			elapsed = 0
		}
		elapsedText = briefDur(elapsed)
		if prog.MaxDuration > 0 {
			elapsedText += " / " + briefDur(prog.MaxDuration)
		}
	}
	return activeBanner{
		Title:       title,
		Mode:        activePassMode(row, prog),
		Stage:       stage,
		Step:        step,
		Elapsed:     elapsedText,
		RoundTokens: formatUsageLine(activeRoundUsage(prog)),
	}
}

func activeBannerStep(prog RunProgress) string {
	switch prog.Stage {
	case string(task.StageChecks):
		if prog.CurrentCheck != "" {
			if prog.CheckTotal > 0 {
				return fmt.Sprintf("check %d/%d: %s", prog.CheckIndex, prog.CheckTotal, prog.CurrentCheck)
			}
			return "check: " + prog.CurrentCheck
		}
		return "running checks"
	case string(task.StageReview):
		if prog.RateLimitWait != "" {
			return "review rate limit: " + prog.RateLimitWait
		}
		if prog.ReviewAttempt > 0 {
			return fmt.Sprintf("review #%d", prog.ReviewAttempt)
		}
		return "running CodeRabbit review"
	case string(task.StageVerify):
		label := "running CodeRabbit verify"
		if prog.VerifyAttempt > 0 {
			label = fmt.Sprintf("verify #%d", prog.VerifyAttempt)
		}
		if prog.VerifyPhase != "" {
			label += " · " + prog.VerifyPhase
		}
		if prog.VerifyMessage != "" {
			label += ": " + short(60, prog.VerifyMessage)
		}
		return label
	}
	if prog.StepBreadcrumb != "" {
		return prog.StepBreadcrumb
	}
	if prog.StepIndex != nil {
		s := fmt.Sprintf("step %d", *prog.StepIndex)
		if prog.StepTool != "" {
			s += " " + prog.StepTool
		}
		if prog.StepTarget != "" {
			s += " " + prog.StepTarget
		}
		return s
	}
	if prog.StepTool != "" {
		return prog.StepTool
	}
	if prog.AgentReason != "" {
		return prog.AgentReason
	}
	return prog.Stage
}

func buildActivePlanBanner(nowTime time.Time, pp PlanProgress) activeBanner {
	stage := pp.Stage
	if stage == "" {
		stage = task.StagePlanning
	}
	var elapsedText string
	if !pp.StartedAt.IsZero() {
		elapsed := nowTime.Sub(pp.StartedAt)
		if elapsed < 0 {
			elapsed = 0
		}
		elapsedText = briefDur(elapsed)
	}
	step := pp.StepBreadcrumb
	if step == "" && pp.StepIndex != nil {
		step = fmt.Sprintf("step %d", *pp.StepIndex)
		if pp.StepTool != "" {
			step += " " + pp.StepTool
		}
	} else if step == "" && pp.StepTool != "" {
		step = pp.StepTool
	}
	return activeBanner{
		Title:   "Active " + stage + " pass",
		Mode:    stage,
		Stage:   stage,
		Step:    step,
		Elapsed: elapsedText,
	}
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

func buildLiveView(nowTime time.Time, prog RunProgress, running bool, waiting int) liveView {
	lv := liveView{
		RunProgress: prog,
		Gauges:      buildGauges(nowTime, prog),
		RoundRows:   buildRoundRows(nowTime, prog.Rounds, &prog),
	}
	if !prog.StartedAt.IsZero() {
		elapsed := nowTime.Sub(prog.StartedAt)
		if elapsed < 0 {
			elapsed = 0
		}
		lv.Elapsed = briefDur(elapsed)
	}
	if prog.SourceDir == "out.stage" || prog.Resume {
		lv.SourceLabel = "out.stage (Continue)"
	} else {
		lv.SourceLabel = "out"
	}
	if prog.StepIndex != nil {
		lv.HasStep = true
		lv.StepNum = *prog.StepIndex
	}
	if prog.LastStepUsage != nil {
		lv.LastStep = formatUsageLine(*prog.LastStepUsage)
	}
	switch {
	case running:
		lv.QueueNote = "claimed by a worker slot"
	case waiting > 0:
		lv.QueueNote = fmt.Sprintf("waiting %d in line", waiting)
	}
	return lv
}

func buildPlanView(nowTime time.Time, pp PlanProgress) planView {
	pv := planView{PlanProgress: pp}
	if !pp.StartedAt.IsZero() {
		elapsed := nowTime.Sub(pp.StartedAt)
		if elapsed < 0 {
			elapsed = 0
		}
		pv.Elapsed = briefDur(elapsed)
	}
	if pp.StepIndex != nil {
		pv.HasStep = true
		pv.StepNum = *pp.StepIndex
	}
	return pv
}

func buildGauges(nowTime time.Time, p RunProgress) []gaugeView {
	var out []gaugeView
	if !p.StartedAt.IsZero() || p.MaxDuration > 0 {
		var elapsed time.Duration
		if !p.StartedAt.IsZero() {
			elapsed = nowTime.Sub(p.StartedAt)
			if elapsed < 0 {
				elapsed = 0
			}
		}
		text := briefDur(elapsed)
		if p.MaxDuration > 0 {
			text += " / " + briefDur(p.MaxDuration)
		}
		out = append(out, gaugeView{
			Label:  "Time",
			Text:   text,
			Level:  gaugeLevel(int64(elapsed.Seconds()), int64(p.MaxDuration.Seconds())),
			Value:  int64(elapsed.Seconds()),
			Cap:    int64(p.MaxDuration.Seconds()),
			HasCap: p.MaxDuration > 0,
		})
	}
	if p.MaxReviews > 0 || p.ReviewsUsed > 0 {
		text := strconv.Itoa(p.ReviewsUsed)
		if p.MaxReviews > 0 {
			text += " / " + strconv.Itoa(p.MaxReviews)
		}
		out = append(out, gaugeView{
			Label:  "Reviews",
			Text:   text,
			Level:  gaugeLevel(int64(p.ReviewsUsed), int64(p.MaxReviews)),
			Value:  int64(p.ReviewsUsed),
			Cap:    int64(p.MaxReviews),
			HasCap: p.MaxReviews > 0,
		})
	}
	if p.MaxVerifies > 0 || p.VerifiesUsed > 0 {
		text := strconv.Itoa(p.VerifiesUsed)
		if p.MaxVerifies > 0 {
			text += " / " + strconv.Itoa(p.MaxVerifies)
		}
		out = append(out, gaugeView{
			Label:  "Verifies",
			Text:   text,
			Level:  gaugeLevel(int64(p.VerifiesUsed), int64(p.MaxVerifies)),
			Value:  int64(p.VerifiesUsed),
			Cap:    int64(p.MaxVerifies),
			HasCap: p.MaxVerifies > 0,
		})
	}
	if p.MaxCheckFixes > 0 || p.CheckFixes > 0 {
		text := strconv.Itoa(p.CheckFixes)
		if p.MaxCheckFixes > 0 {
			text += " / " + strconv.Itoa(p.MaxCheckFixes)
		}
		out = append(out, gaugeView{
			Label:  "Check fixes",
			Text:   text,
			Level:  gaugeLevel(int64(p.CheckFixes), int64(p.MaxCheckFixes)),
			Value:  int64(p.CheckFixes),
			Cap:    int64(p.MaxCheckFixes),
			HasCap: p.MaxCheckFixes > 0,
		})
	}
	u := p.Usage.Clamp()
	usedTokens := u.Input + u.Output
	if p.MaxTokens > 0 || usedTokens > 0 || hasNonZeroUsage(u) {
		text := thousands(usedTokens)
		if p.MaxTokens > 0 {
			text += " / " + thousands(p.MaxTokens)
		}
		out = append(out, gaugeView{
			Label:  "Tokens (in + out)",
			Text:   text,
			Sub:    formatUsageLine(u),
			Level:  gaugeLevel(usedTokens, p.MaxTokens),
			Value:  usedTokens,
			Cap:    p.MaxTokens,
			HasCap: p.MaxTokens > 0,
		})
	}
	return out
}

func gaugeLevel(val, capVal int64) string {
	if capVal <= 0 || val <= 0 {
		return ""
	}
	pct := (val * 100) / capVal
	if pct >= 90 {
		return "high"
	}
	if pct >= 75 {
		return "warn"
	}
	return ""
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

func formatSeverityCounts(counts map[string]int) []string {
	if len(counts) == 0 {
		return nil
	}
	keys := make([]string, 0, len(counts))
	for k, n := range counts {
		if n > 0 {
			keys = append(keys, k)
		}
	}
	order := map[string]int{severityCritical: 0, severityHigh: 1, severityMajor: 2, severityMedium: 3, severityMinor: 4, severityLow: 5, severityNitpick: 6, severityInfo: 7}
	sort.Slice(keys, func(i, j int) bool {
		oi, oki := order[strings.ToLower(keys[i])]
		oj, okj := order[strings.ToLower(keys[j])]
		if oki && okj && oi != oj {
			return oi < oj
		}
		if oki != okj {
			return oki
		}
		return keys[i] < keys[j]
	})
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%d %s", counts[k], k))
	}
	return parts
}

func pluralWord(n int, singular, plural string) string {
	if n == 1 {
		return singular
	}
	return plural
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

func roundDisplayNumber(rs RoundSummary, idx int) int {
	if rs.N > 0 {
		return rs.N
	}
	return idx + 1
}

func roundDisclosureKey(prefix, kind string, roundNum int, seen map[int]int) string {
	count := seen[roundNum]
	seen[roundNum] = count + 1
	if count == 0 {
		return fmt.Sprintf("%s-%s-r%d", prefix, kind, roundNum)
	}
	return fmt.Sprintf("%s-%s-r%d-%d", prefix, kind, roundNum, count+1)
}

func buildCheckHistory(rounds []RoundSummary, disclosurePrefix, logPrefix string) *checkHistoryView {
	type item struct {
		rs       RoundSummary
		roundNum int
	}
	var checked []item
	for i, rs := range rounds {
		if len(rs.Checks) == 0 && rs.Failed == "" && rs.Tail == "" {
			continue
		}
		checked = append(checked, item{rs: rs, roundNum: roundDisplayNumber(rs, i)})
	}
	if len(checked) == 0 {
		return nil
	}
	seen := make(map[int]int, len(checked))
	views := make([]checkRoundView, 0, len(checked))
	for i, it := range checked {
		isLatest := i == len(checked)-1
		views = append(views, buildCheckRoundView(it.rs, it.roundNum, disclosurePrefix, logPrefix, isLatest, seen))
	}
	hv := &checkHistoryView{
		CountLabel: fmt.Sprintf("%d %s", len(views), pluralWord(len(views), "checked round", "checked rounds")),
		Latest:     views[len(views)-1],
	}
	if len(views) > 1 {
		hv.Earlier = views[:len(views)-1]
	}
	return hv
}

func buildCheckRoundView(rs RoundSummary, roundNum int, disclosurePrefix, logPrefix string, isLatest bool, seen map[int]int) checkRoundView {
	passed := 0
	var took time.Duration
	for _, c := range rs.Checks {
		took += c.Took
		if c.OK {
			passed++
		}
	}
	failedName := roundFailedCheck(rs)
	statusClass := pillClassOK
	statusLabel := checkStatusPassed
	if failedName != "" {
		statusClass = pillClassFail
		statusLabel = checkStatusFailed + ": " + short(maxCheckPillNameRunes, failedName)
	}
	if isLatest {
		statusLabel = latestBadgePrefix + statusLabel
	}
	var summary string
	if len(rs.Checks) > 0 {
		summary = fmt.Sprintf("%d/%d passed", passed, len(rs.Checks))
		if failedName == "" && took > 0 {
			summary += " · " + briefDur(took)
		}
	}
	var key string
	if !isLatest {
		key = roundDisclosureKey(disclosurePrefix, disclosureKindChecks, roundNum, seen)
	}
	return checkRoundView{
		N:             roundNum,
		DisclosureKey: key,
		StatusClass:   statusClass,
		StatusLabel:   statusLabel,
		Summary:       summary,
		Checks:        rs.Checks,
		Failed:        failedName,
		Tail:          rs.Tail,
		TailAt:        rs.TailAt,
		LogPrefix:     logPrefix,
	}
}

func buildReviewHistory(rounds []RoundSummary, disclosurePrefix string) *reviewHistoryView {
	type item struct {
		rev      *LeftReview
		roundNum int
	}
	var reviewed []item
	for i, rs := range rounds {
		if rs.Review == nil {
			continue
		}
		reviewed = append(reviewed, item{rev: rs.Review, roundNum: roundDisplayNumber(rs, i)})
	}
	if len(reviewed) == 0 {
		return nil
	}
	seen := make(map[int]int, len(reviewed))
	views := make([]reviewRoundView, 0, len(reviewed))
	for i, it := range reviewed {
		isLatest := i == len(reviewed)-1
		views = append(views, buildReviewRoundView(it.rev, it.roundNum, disclosurePrefix, isLatest, seen))
	}
	hv := &reviewHistoryView{
		CountLabel: fmt.Sprintf("%d %s", len(views), pluralWord(len(views), "reviewed round", "reviewed rounds")),
		Latest:     views[len(views)-1],
	}
	if len(views) > 1 {
		hv.Earlier = views[:len(views)-1]
	}
	return hv
}

func buildReviewRoundView(rev *LeftReview, roundNum int, disclosurePrefix string, isLatest bool, seen map[int]int) reviewRoundView {
	statusClass := pillClassOK
	statusLabel := reviewStatusClean
	switch {
	case rev.Incomplete != "":
		statusClass = pillClassWarn
		statusLabel = reviewStatusIncomplete
	case rev.Blocking > 0:
		statusClass = pillClassFail
		statusLabel = fmt.Sprintf("%d blocking", rev.Blocking)
	case !rev.Clean:
		statusClass = pillClassFail
		statusLabel = reviewStatusFindings
	}
	if isLatest {
		statusLabel = latestBadgePrefix + statusLabel
	}
	var parts []string
	if rev.Incomplete != "" {
		parts = append(parts, short(maxReviewIncompleteRunes, rev.Incomplete))
	} else if sevParts := formatSeverityCounts(rev.BySeverity); len(sevParts) > 0 {
		parts = append(parts, strings.Join(sevParts, ", "))
	} else if n := len(rev.Findings); n > 0 {
		parts = append(parts, fmt.Sprintf("%d %s", n, pluralWord(n, "finding", "findings")))
	} else if rev.Clean {
		parts = append(parts, "0 findings")
	}
	if rev.Seconds > 0 {
		durText := briefDur(time.Duration(rev.Seconds * float64(time.Second)))
		parts = append(parts, durText)
	}
	var key string
	if !isLatest {
		key = roundDisclosureKey(disclosurePrefix, disclosureKindReview, roundNum, seen)
	}
	return reviewRoundView{
		N:             roundNum,
		DisclosureKey: key,
		StatusClass:   statusClass,
		StatusLabel:   statusLabel,
		Summary:       strings.Join(parts, " · "),
		Incomplete:    rev.Incomplete,
		Findings:      buildFindingRowViews(rev.Findings),
	}
}

func buildFindingRowViews(findings []LeftFinding) []findingRowView {
	if len(findings) == 0 {
		return nil
	}
	out := make([]findingRowView, 0, len(findings))
	for _, f := range findings {
		cls, label := findingSeverityBadge(f)
		where := short(maxFindingWhereRunes, f.File)
		if f.Line > 0 {
			where += ":" + strconv.Itoa(f.Line)
		}
		out = append(out, findingRowView{
			SeverityClass: cls,
			SeverityLabel: label,
			Where:         where,
			Title:         f.Title,
		})
	}
	return out
}

func findingSeverityBadge(f LeftFinding) (class, label string) {
	if f.Question {
		return pillClassWarn, severityQuestion
	}
	norm := strings.ToLower(strings.TrimSpace(f.Severity))
	if norm == "" {
		return pillClassFail, severityUnknown
	}
	label = short(maxFindingSeverityRunes, norm)
	switch norm {
	case severityCritical, severityHigh, severityMajor:
		return pillClassFail, label
	case severityMedium:
		return pillClassWarn, label
	case severityMinor, severityLow, severityNitpick, severityInfo:
		return "", label
	default:
		return pillClassFail, label
	}
}

func formatRoundTook(rs RoundSummary) string {
	total := time.Duration(rs.AgentSeconds * float64(time.Second))
	for _, c := range rs.Checks {
		total += c.Took
	}
	if rs.Review != nil {
		total += time.Duration(rs.Review.Seconds * float64(time.Second))
	}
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

// FormatRunSummary formats a live RunProgress into a concise one-line summary
// (head), compact budget indicator (budget), and trailing reason (tail), suitable
// for both the orchestrator CLI list command and the web UI.
func FormatRunSummary(nowTime time.Time, p RunProgress) (head, budget, tail string) {
	var parts []string
	if p.Round > 0 {
		parts = append(parts, fmt.Sprintf("round %d", p.Round))
	}
	switch p.Stage {
	case task.StageAgent:
		step := task.StageAgent
		if p.StepIndex != nil {
			step += " step " + strconv.Itoa(*p.StepIndex)
		}
		if p.StepTool != "" {
			step += " " + short(30, p.StepTool)
		}
		parts = append(parts, step)
		if p.AgentReason != "" {
			tail = short(60, p.AgentReason)
		}
	case task.StageChecks:
		if p.CurrentCheck != "" {
			if p.CheckTotal > 0 {
				parts = append(parts, fmt.Sprintf("check %d/%d %s", p.CheckIndex, p.CheckTotal, short(36, p.CurrentCheck)))
			} else {
				parts = append(parts, "check "+short(36, p.CurrentCheck))
			}
		} else {
			parts = append(parts, task.StageChecks)
		}
	case task.StageReview:
		rev := task.StageReview
		if p.ReviewAttempt > 0 {
			rev += fmt.Sprintf(" #%d", p.ReviewAttempt)
		}
		parts = append(parts, rev)
		if p.RateLimitWait != "" {
			tail = "rate limit: " + short(50, p.RateLimitWait)
		} else if len(p.ReviewFindings) > 0 {
			tail = fmt.Sprintf("%d finding(s)", len(p.ReviewFindings))
		}
	case task.StageVerify:
		ver := task.StageVerify
		if p.VerifyAttempt > 0 {
			ver += fmt.Sprintf(" #%d", p.VerifyAttempt)
		}
		if p.VerifyPhase != "" {
			ver += " " + short(24, p.VerifyPhase)
		}
		parts = append(parts, ver)
		if p.VerifyMessage != "" {
			tail = short(60, p.VerifyMessage)
		}
	default:
		if p.Stage != "" {
			parts = append(parts, p.Stage)
		}
	}
	head = strings.Join(parts, " · ")

	var bparts []string
	if !p.StartedAt.IsZero() {
		elapsed := nowTime.Sub(p.StartedAt)
		if elapsed < 0 {
			elapsed = 0
		}
		if !p.UpdatedAt.IsZero() && p.UpdatedAt.After(p.StartedAt) {
			stepElapsed := nowTime.Sub(p.UpdatedAt)
			if stepElapsed < 0 {
				stepElapsed = 0
			}
			bparts = append(bparts, briefDur(stepElapsed))
		}
		durText := briefDur(elapsed)
		if p.MaxDuration > 0 {
			durText += "/" + briefDur(p.MaxDuration)
		}
		bparts = append(bparts, durText)
	}
	if p.Stage == task.StageReview && p.MaxReviews > 0 {
		bparts = append(bparts, fmt.Sprintf("%d/%d reviews", p.ReviewsUsed, p.MaxReviews))
	}
	if p.Stage == task.StageVerify && p.MaxVerifies > 0 {
		bparts = append(bparts, fmt.Sprintf("%d/%d verifies", p.VerifiesUsed, p.MaxVerifies))
	}
	if p.Resume {
		bparts = append(bparts, "continue")
	}
	budget = strings.Join(bparts, " · ")
	return head, budget, tail
}

// FormatPlanSummary formats an active PlanProgress into a concise head and
// elapsed budget indicator.
func FormatPlanSummary(nowTime time.Time, p PlanProgress) (head, budget string) {
	var parts []string
	if p.Stage != "" {
		parts = append(parts, p.Stage)
	} else {
		parts = append(parts, task.StagePlanning)
	}
	if p.StepIndex != nil {
		step := "step " + strconv.Itoa(*p.StepIndex)
		if p.StepTool != "" {
			step += " " + short(30, p.StepTool)
		}
		parts = append(parts, step)
	} else if p.StepTool != "" {
		parts = append(parts, short(30, p.StepTool))
	}
	head = strings.Join(parts, " · ")
	if !p.StartedAt.IsZero() {
		elapsed := nowTime.Sub(p.StartedAt)
		if elapsed < 0 {
			elapsed = 0
		}
		budget = briefDur(elapsed)
	}
	return head, budget
}

// FormatRunLine joins FormatRunSummary into one concise CLI summary string.
func FormatRunLine(nowTime time.Time, p RunProgress) string {
	head, budget, tail := FormatRunSummary(nowTime, p)
	out := head
	if budget != "" {
		if out != "" {
			out += " "
		}
		out += "(" + budget + ")"
	}
	if tail != "" {
		if out != "" {
			out += " — "
		}
		out += tail
	}
	return out
}

// FormatPlanLine joins FormatPlanSummary into one concise CLI summary string.
func FormatPlanLine(nowTime time.Time, p PlanProgress) string {
	head, budget := FormatPlanSummary(nowTime, p)
	if budget == "" {
		return head
	}
	return head + " (" + budget + ")"
}

// ActiveTaskID resolves the active task ID for a Queued or Fixing record from
// the record and current queue snapshot.
func ActiveTaskID(recID string, taskID string, pr int, repo string, isFixing bool, snapPending, snapClaimed []string) string {
	return activeTaskIDWithDone(recID, taskID, pr, repo, isFixing, snapPending, snapClaimed, nil)
}

func activeTaskIDWithDone(recID string, taskID string, pr int, repo string, isFixing bool, snapPending, snapClaimed, snapDone []string) string {
	if !isFixing {
		if taskID != "" {
			return taskID
		}
		return recID
	}
	if taskID != "" {
		lower := strings.ToLower(taskID)
		if slices.Contains(snapClaimed, lower) || slices.Contains(snapPending, lower) || slices.Contains(snapDone, lower) || strings.Contains(lower, "-r") {
			return taskID
		}
	}
	for _, list := range [][]string{snapClaimed, snapPending, snapDone} {
		for _, entry := range list {
			if recID != "" && strings.HasPrefix(entry, strings.ToLower(recID)+"-r") {
				return recID + entry[len(strings.ToLower(recID)):]
			}
			if pr > 0 && repo != "" && strings.HasPrefix(entry, fmt.Sprintf("%s-pr%d-r", strings.ToLower(repo), pr)) {
				return entry
			}
		}
	}
	if taskID != "" {
		return taskID
	}
	if pr > 0 && repo != "" {
		return fmt.Sprintf("%s-pr%d-r1", strings.ToLower(repo), pr)
	}
	return ""
}

func briefDur(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	d = d.Round(time.Second)
	if d < time.Minute {
		return fmt.Sprintf("%ds", int(d.Seconds()))
	}
	if d < time.Hour {
		m := int(d / time.Minute)
		s := int((d % time.Minute) / time.Second)
		if s == 0 {
			return fmt.Sprintf("%dm", m)
		}
		return fmt.Sprintf("%dm %ds", m, s)
	}
	h := int(d / time.Hour)
	m := int((d % time.Hour) / time.Minute)
	if m == 0 {
		return fmt.Sprintf("%dh", h)
	}
	return fmt.Sprintf("%dh %dm", h, m)
}

type patchSummary struct {
	Files    int
	Added    int
	Deleted  int
	HasStats bool
}

func patchDisclosureKey(recordID string) string {
	id := strings.ToLower(strings.TrimSpace(recordID))
	if id == "" {
		return disclosureKindPatch
	}
	return patchDisclosurePrefix + id
}

func classifyDiffLine(line string, inHeader bool) (kind string, nextHeader bool) {
	switch {
	case strings.HasPrefix(line, diffGitPrefix):
		return diffKindFile, true
	case strings.HasPrefix(line, diffHunkPrefix):
		return diffKindHunk, false
	case inHeader:
		return diffKindFile, true
	case strings.HasPrefix(line, diffAddPrefix):
		return diffKindAdd, false
	case strings.HasPrefix(line, diffDelPrefix):
		return diffKindDel, false
	default:
		return "", false
	}
}

func summarizePatch(patch string) patchSummary {
	var s patchSummary
	header := false
	for l := range strings.SplitAfterSeq(patch, "\n") {
		if l == "" {
			continue
		}
		var kind string
		kind, header = classifyDiffLine(l, header)
		if strings.HasPrefix(l, diffGitPrefix) {
			s.Files++
		}
		switch kind {
		case diffKindAdd:
			s.Added++
		case diffKindDel:
			s.Deleted++
		}
	}
	s.HasStats = s.Files > 0 || s.Added > 0 || s.Deleted > 0
	return s
}

// diffLine is one line of a patch, and what kind of line it is: a file's
// header, a hunk's, one added or removed, or context, for "".
type diffLine struct{ Kind, Text string }

// diff splits a patch into its lines, each with its kind. A file's header
// runs from its diff --git line to its first hunk, so a removed line that
// starts "--" is still a removed line.
func diff(patch string) []diffLine {
	var lines []diffLine
	header := false
	for l := range strings.SplitAfterSeq(patch, "\n") {
		if l == "" {
			continue
		}
		var kind string
		kind, header = classifyDiffLine(l, header)
		lines = append(lines, diffLine{Kind: kind, Text: plain(l)})
	}
	return lines
}
