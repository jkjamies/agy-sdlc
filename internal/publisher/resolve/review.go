package resolve

import (
	"regexp"
	"strings"
	"time"
)

// What the review bot last did with a pull request's head.
type reviewState int

const (
	reviewPending reviewState = iota
	reviewDone
	reviewSkipped
	reviewLimited
)

// CodeRabbit keeps one summary comment on a pull request, which it edits
// in place, starting with summaryMark. Its recent-review section says which
// commits it last reviewed, "between" the one before and the newest; other
// markers say it skipped the pull request or was rate-limited. A
// rate-limited summary names the commits it would have reviewed too, in its
// own block, so only the recent-review section is evidence of a review.
const (
	summaryMark       = "<!-- This is an auto-generated comment: summarize by coderabbit.ai -->"
	skipMark          = "auto-generated comment: skip review by coderabbit.ai"
	limitMark         = "auto-generated comment: rate limited by coderabbit.ai"
	recentReviewStart = "<!-- recent_review_start -->"
	recentReviewEnd   = "<!-- recent_review_end -->"
)

var reviewedRange = regexp.MustCompile(`between ([0-9a-f]{40}) and ([0-9a-f]{40})`)

func reviewSummary(pr PR, bot string) *Comment {
	var summary *Comment
	for i := range pr.Comments {
		c := &pr.Comments[i]
		earliest := summary == nil || c.CreatedAt.Before(summary.CreatedAt)
		if byBot(*c, bot) && strings.HasPrefix(strings.TrimSpace(c.Body), summaryMark) && earliest {
			summary = c
		}
	}
	return summary
}

// reviewOf reads what the review bot did with the pull request's head, and
// since when, for a summary. A review counts only on positive evidence that
// it covered that very commit: a review of it, as paid plans post, or the
// head as the newest commit of the summary's recent-review section. A
// summary that says nothing about the head, as one does while a review is
// in progress or after one failed, is pending. The summary is the review
// bot's first comment that starts with its marker, so a later reply made to
// quote one can't stand in for it.
func reviewOf(pr PR, bot string) (reviewState, time.Time) {
	for _, r := range pr.Reviews {
		if r.AuthorType == "Bot" && sameLogin(r.Author, bot) && r.Commit != "" && r.Commit == pr.HeadSHA {
			return reviewDone, time.Time{}
		}
	}
	summary := reviewSummary(pr, bot)
	switch {
	case summary == nil:
		return reviewPending, time.Time{}
	case pr.HeadSHA != "" && reviewedHead(summary.Body) == pr.HeadSHA:
		return reviewDone, summary.UpdatedAt
	case strings.Contains(summary.Body, skipMark):
		return reviewSkipped, summary.UpdatedAt
	case strings.Contains(summary.Body, limitMark):
		return reviewLimited, summary.UpdatedAt
	}
	return reviewPending, time.Time{}
}

// HeadReviewed reports whether CodeRabbit reviewed pr's current HeadSHA on GitHub
// and any summary comment has settled so its review threads have landed.
func HeadReviewed(pr PR, bot string, now time.Time, settle time.Duration) bool {
	if bot == "" {
		return false
	}
	state, at := reviewOf(pr, bot)
	if state != reviewDone {
		return false
	}
	return at.IsZero() || now.Sub(at) >= settle
}

// BotThread summarizes one CodeRabbit pull request review thread without
// retaining untrusted comment text.
type BotThread struct {
	NodeID   string
	Severity string
}

// ReviewTelemetry holds deduplicated CodeRabbit GitHub review heads and bot
// review threads extracted from a pull request snapshot.
type ReviewTelemetry struct {
	ReviewedHeads []string
	BotThreads    []BotThread
}

// CollectReviewTelemetry extracts distinct commit SHAs reviewed by bot and
// distinct review threads started by bot on pr.
func CollectReviewTelemetry(pr PR, bot string) ReviewTelemetry {
	if bot == "" {
		return ReviewTelemetry{}
	}
	var out ReviewTelemetry
	seenHeads := map[string]bool{}
	addHead := func(sha string) {
		if sha != "" && !seenHeads[sha] {
			seenHeads[sha] = true
			out.ReviewedHeads = append(out.ReviewedHeads, sha)
		}
	}
	for _, r := range pr.Reviews {
		if r.AuthorType == "Bot" && sameLogin(r.Author, bot) {
			addHead(r.Commit)
		}
	}
	if summary := reviewSummary(pr, bot); summary != nil {
		addHead(reviewedHead(summary.Body))
	}
	seenThreads := map[string]bool{}
	for _, th := range pr.Threads {
		if th.ID == "" || seenThreads[th.ID] || len(th.Comments) == 0 || !byBot(th.Comments[0], bot) {
			continue
		}
		seenThreads[th.ID] = true
		out.BotThreads = append(out.BotThreads, BotThread{
			NodeID:   th.ID,
			Severity: ParseBotSeverity(th.Comments[0].Body),
		})
	}
	return out
}

// ParseBotSeverity extracts CodeRabbit's header severity badge in linear time
// and normalizes it to "critical", "major", "minor", or "nitpick".
func ParseBotSeverity(body string) string {
	switch botSeverityRank(body) {
	case 4:
		return "critical"
	case 3:
		return "major"
	case 2:
		return "minor"
	default:
		return "nitpick"
	}
}

// botSeverityRank extracts CodeRabbit's header severity badge rank:
// 4 critical, 3 major, 2 minor, 1 nitpick/trivial, or 0 when untagged.
func botSeverityRank(body string) int {
	bestRank := 0
	seenLines := 0
	for len(body) > 0 && seenLines < 2 {
		line := body
		if nl := strings.IndexByte(body, '\n'); nl >= 0 {
			line, body = body[:nl], body[nl+1:]
		} else {
			body = ""
		}
		line = strings.TrimSpace(line)
		if line == "" {
			if seenLines > 0 {
				break
			}
			continue
		}
		if strings.HasPrefix(line, "<!--") && strings.HasSuffix(line, "-->") {
			continue
		}
		seenLines++
		if rank := headerSeverityRank(line); rank > bestRank {
			bestRank = rank
		}
		if bestRank > 0 {
			break
		}
	}
	return bestRank
}

func minSeverityRank(floor string) int {
	switch strings.ToLower(strings.TrimSpace(floor)) {
	case "critical":
		return 4
	case "major":
		return 3
	case "minor":
		return 2
	default:
		return 0
	}
}

// isBotQuestion reports whether a bot review comment is a speculative
// verification probe opening with "Question:" (optionally after HTML comments
// and up to two leading badge header lines). Critical comments never qualify.
func isBotQuestion(body string, rank int) bool {
	if rank == 4 {
		return false
	}
	headerLines := 0
	for len(body) > 0 {
		line := body
		if nl := strings.IndexByte(body, '\n'); nl >= 0 {
			line, body = body[:nl], body[nl+1:]
		} else {
			body = ""
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || (strings.HasPrefix(trimmed, "<!--") && strings.HasSuffix(trimmed, "-->")) {
			continue
		}
		if hasQuestionPrefix(trimmed) {
			return true
		}
		if headerLines < 2 && (headerSeverityRank(trimmed) > 0 || (len(trimmed) >= 2 && trimmed[0] == '_' && trimmed[len(trimmed)-1] == '_')) {
			headerLines++
			continue
		}
		return false
	}
	return false
}

func hasQuestionPrefix(line string) bool {
	trimmed := strings.TrimLeft(line, "#*_` \t")
	return strings.HasPrefix(strings.ToLower(trimmed), "question:")
}

func headerSeverityRank(line string) int {
	best := 0
	for i := 0; i < len(line); {
		if line[i] == '_' || line[i] == '*' {
			if rel := strings.IndexByte(line[i+1:], line[i]); rel >= 0 {
				if rank := severityBadgeTextRank(line[i+1 : i+1+rel]); rank > best {
					best = rank
				}
				i += 2 + rel
				continue
			}
		}
		if word, advance := emojiBadgeWord(line[i:]); advance > 0 {
			if rank := severityBadgeTextRank(word); rank > best {
				best = rank
			}
			i += advance
			continue
		}
		i++
	}
	return best
}

func severityBadgeTextRank(s string) int {
	i := 0
	for i < len(s) && !isASCIIAlpha(s[i]) {
		i++
	}
	trimmed := strings.TrimSpace(s[i:])
	if idx := strings.IndexByte(trimmed, '('); idx > 0 && strings.HasSuffix(trimmed, ")") {
		trimmed = strings.TrimSpace(trimmed[:idx])
	}
	switch strings.ToLower(trimmed) {
	case "critical":
		return 4
	case "major":
		return 3
	case "minor":
		return 2
	case "nitpick", "trivial":
		return 1
	default:
		return 0
	}
}

func emojiBadgeWord(s string) (string, int) {
	for _, emoji := range []string{"🔴", "🟠", "🟡", "🔵"} {
		if strings.HasPrefix(s, emoji) {
			rest := s[len(emoji):]
			i := 0
			for i < len(rest) && (rest[i] == ' ' || rest[i] == '\t') {
				i++
			}
			j := i
			for j < len(rest) && isASCIIAlpha(rest[j]) {
				j++
			}
			return rest[i:j], len(emoji) + j
		}
	}
	return "", 0
}

func isASCIIAlpha(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

// reviewedHead is the newest commit the summary's recent-review section
// says was reviewed, or "".
func reviewedHead(body string) string {
	i := strings.Index(body, recentReviewStart)
	j := strings.Index(body, recentReviewEnd)
	if i < 0 || j < i {
		return ""
	}
	m := reviewedRange.FindStringSubmatch(body[i:j])
	if m == nil {
		return ""
	}
	return m[2]
}
