package page

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	disclosurePrefixLeft = "left"
	disclosureKindChecks = "checks"
	disclosureKindReview = "review"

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
