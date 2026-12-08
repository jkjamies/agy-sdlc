package publish

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jkjamies/agy-sdlc/internal/platform/coderabbit"
	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

// Everything published here quotes text that people or the agent wrote: the
// ticket's title, the agent's summary and notes, CodeRabbit's findings, file
// paths. That text must not act on GitHub, now or later, when GitHub copies a
// pull request's title, or its whole description, into a merge or squash
// commit on the default branch. So, in quoted text:
//   - mentions are broken, so nobody is paged and no bot is commanded:
//     "@coderabbitai ignore", for one, would skip CodeRabbit's review;
//   - closing keywords are broken, so merging can't close an unrelated issue;
//   - skip directives such as "[skip ci]" lose their brackets, so they can't
//     switch the checks off;
//   - quoted blocks go in code blocks and spans, where GitHub doesn't render
//     links or images.
// Every text is also scanned for credentials before it is posted.

var (
	keyPattern   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._#/-]{0,99}$`)
	issuePattern = regexp.MustCompile(`^([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)?#[0-9]+$`)
	// A plain https URL: no user info, spaces, quotes, brackets or parentheses.
	urlPattern        = regexp.MustCompile(`^https://[A-Za-z0-9.-]+(:[0-9]{1,5})?(/[A-Za-z0-9._~%/?#=&+:-]*)?$`)
	pullURLPattern    = regexp.MustCompile(`^https://github\.com/[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+/pull/[0-9]+$`)
	commentURLPattern = regexp.MustCompile(`^https://github\.com/[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+/pull/[0-9]+#issuecomment-[0-9]+$`)
	pullURLSpan       = regexp.MustCompile(`https://github\.com/[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+/pull/[0-9]+`)
	closingKeyword    = regexp.MustCompile(`(?i)\b(?:close[sd]?|fix(?:e[sd])?|resolve[sd]?)(?:\s*:\s*|\s+)(?:#[0-9]+|[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+#[0-9]+|gh-[0-9]+|https?://(?:www\.)?github\.com/[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+/issues/[0-9]+)\b`)
	skipDirective     = regexp.MustCompile(`(?i)\[\s*(skip[ -]ci|ci[ -]skip|no[ -]ci|skip[ -]actions|actions[ -]skip)\s*\]`)
)

// IsPullURL reports whether u is a plain pull request URL on github.com.
func IsPullURL(u string) bool {
	if !pullURLPattern.MatchString(u) {
		return false
	}
	parts := strings.Split(strings.TrimPrefix(u, "https://github.com/"), "/")
	return len(parts) == 4 && parts[0] != "." && parts[0] != ".." && parts[1] != "." && parts[1] != ".."
}

// Key returns the ticket key if it has the shape ticket systems use, and
// "ticket" otherwise.
func Key(t task.Task) string {
	if keyPattern.MatchString(t.Ticket.Key) {
		return t.Ticket.Key
	}
	return "ticket"
}

const maxTitleBytes = 200

// Title is the pull request title. It returns the defused single-line ticket
// title (defaulting to "agent change"), truncated to 200 bytes. For Jira
// tickets with a valid key not already present in the title, it appends
// " (<KEY>)" so Jira's GitHub integration links the pull request without
// breaking Conventional Commit prefixes.
func Title(t task.Task) string {
	raw := oneLine(t.Ticket.Title)
	if raw == "" {
		raw = "agent change"
	}
	if t.Ticket.Source == task.SourceJira && keyPattern.MatchString(t.Ticket.Key) {
		truncated := truncateDefused(raw, maxTitleBytes)
		if containsKey(truncated, t.Ticket.Key) {
			return truncated
		}
		suffix := " (" + t.Ticket.Key + ")"
		return truncateDefused(raw, maxTitleBytes-len(suffix)) + suffix
	}
	return truncateDefused(raw, maxTitleBytes)
}

func containsKey(s, key string) bool {
	for offset := 0; ; {
		i := strings.Index(s[offset:], key)
		if i < 0 {
			return false
		}
		start := offset + i
		end := start + len(key)
		leftOK := start == 0 || !isASCIIAlnum(s[start-1])
		rightOK := end == len(s) || !isASCIIAlnum(s[end])
		if leftOK && rightOK {
			return true
		}
		offset = start + 1
	}
}

func isASCIIAlnum(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9'
}

func refsTrailer(t task.Task) string {
	if keyPattern.MatchString(t.Ticket.Key) {
		return "Refs: " + t.Ticket.Key + "\n"
	}
	return ""
}

// CommitMessage is the message of the commit that opens a pull request.
func CommitMessage(t task.Task) string {
	return commitSubject(Title(t)) + "\n\n" + refsTrailer(t) + "Agy-Task: " + t.ID + "\n"
}

// FixMessage is the message of a fix round's commit. The Agy-Round trailer
// is how rounds are counted.
func FixMessage(t task.Task, number, round int) string {
	return fmt.Sprintf("chore: address review on #%d, fix round %d\n\n%sAgy-Task: %s\nAgy-Round: %d\n", number, round, refsTrailer(t), t.ID, round)
}

// SyncMessage is the message of a pure upstream base-sync commit. The Agy-Sync
// trailer advances the round sequence number without counting against
// review-churn MaxRounds.
func SyncMessage(t task.Task, number, seq int, baseRef string) string {
	base := commitSubject(defuse(oneLine(baseRef)))
	if base == "" {
		base = "base"
	}
	return fmt.Sprintf("chore: sync #%d with %s\n\n%sAgy-Task: %s\nAgy-Sync: %d\n", number, base, refsTrailer(t), t.ID, seq)
}

// Body is the pull request description: the ticket, what the agent says it
// did, how the worker verified it, and what CodeRabbit found that didn't
// block it, or, for an unreviewed change, why no review covers it. draft
// says whether it opens as a draft, as it does wherever the repository can
// have drafts.
func Body(t task.Task, res task.Result, nonBlocking []coderabbit.Finding, blocking []string, maxRounds int, draft bool) string {
	var b strings.Builder
	b.WriteString(AgentMarker + "\n" + Banner + "\n\n")
	key := Key(t)
	switch {
	case t.Ticket.Source == task.SourceGitHub && issuePattern.MatchString(key):
		fmt.Fprintf(&b, "Closes %s\n\n", key)
	case urlPattern.MatchString(t.Ticket.URL):
		fmt.Fprintf(&b, "Ticket: [%s](%s)\n\n", key, t.Ticket.URL)
	default:
		fmt.Fprintf(&b, "Ticket: %s\n\n", key)
	}

	b.WriteString("### What the agent says it did\n\n")
	b.WriteString(codeBlock(res.AgentSummary))

	b.WriteString("\n### How the worker verified it\n\n")
	for i := len(res.Rounds) - 1; i >= 0; i-- {
		if len(res.Rounds[i].Checks) == 0 {
			continue
		}
		b.WriteString("| Check | Result | Time |\n| --- | --- | --- |\n")
		for _, c := range res.Rounds[i].Checks {
			result := "passed"
			if !c.OK {
				result = "failed"
			}
			fmt.Fprintf(&b, "| %s | %s | %s |\n", cell(c.Name), result, time.Duration(c.Seconds*float64(time.Second)).Round(time.Second))
		}
		b.WriteString("\n")
		break
	}
	blocks := func(severity string) bool {
		for _, s := range blocking {
			if strings.EqualFold(strings.TrimSpace(s), severity) {
				return true
			}
		}
		return false
	}
	var questions, declined, smaller []coderabbit.Finding
	for _, f := range nonBlocking {
		switch {
		case f.IsQuestion():
			questions = append(questions, f)
		case f.IsBlocking(blocks):
			declined = append(declined, f)
		default:
			smaller = append(smaller, f)
		}
	}
	unreviewed := res.Outcome == task.Unreviewed
	bypassed := !unreviewed && res.HasBypassedBlocking()
	heldPaths := !unreviewed && res.HasProtectedFiles()
	verifyHeld := !unreviewed && res.HasUnresolvedVerifyBugs()
	switch {
	case unreviewed:
		b.WriteString("**No CodeRabbit review covers this change.** The worker says why:\n\n")
		b.WriteString(codeBlock(clipQuote(scrub(res.Reason))))
	case bypassed:
		b.WriteString("**CodeRabbit CLI findings need manual review.** The agent bypassed or flagged these blocking findings for the owner:\n\n")
		b.WriteString(codeBlock(clipQuote(BypassedSummary(res.BypassedFindings))))
		if len(smaller) > 0 {
			fmt.Fprintf(&b, "\nIt also found %d smaller issues:\n\n<details><summary>Non-blocking findings</summary>\n\n", len(smaller))
			b.WriteString(codeBlock(nonBlockingList(smaller)))
			b.WriteString("\n</details>\n")
		}
	case len(declined) > 0:
		fmt.Fprintf(&b, "The CodeRabbit CLI review reported %d issues at %s severity that the agent declined:\n\n<details><summary>Declined findings</summary>\n\n",
			len(declined), strings.Join(blocking, " or "))
		b.WriteString(codeBlock(clipQuote(nonBlockingList(declined))))
		b.WriteString("\n</details>\n")
		if len(smaller) > 0 {
			fmt.Fprintf(&b, "\nIt also found %d smaller issues:\n\n<details><summary>Non-blocking findings</summary>\n\n", len(smaller))
			b.WriteString(codeBlock(nonBlockingList(smaller)))
			b.WriteString("\n</details>\n")
		}
	case len(smaller) == 0 && len(questions) == 0:
		fmt.Fprintf(&b, "The CodeRabbit CLI review found nothing at %s severity, and nothing else.\n", strings.Join(blocking, " or "))
	case len(smaller) == 0:
		fmt.Fprintf(&b, "The CodeRabbit CLI review found nothing at %s severity.\n", strings.Join(blocking, " or "))
	default:
		fmt.Fprintf(&b, "The CodeRabbit CLI review found nothing at %s severity. It also found %d smaller issues:\n\n<details><summary>Non-blocking findings</summary>\n\n",
			strings.Join(blocking, " or "), len(smaller))
		b.WriteString(codeBlock(nonBlockingList(smaller)))
		b.WriteString("\n</details>\n")
	}
	if !unreviewed && len(questions) > 0 {
		fmt.Fprintf(&b, "\nIt also raised %d verification question(s) for manual review:\n\n<details><summary>Verification questions</summary>\n\n", len(questions))
		b.WriteString(codeBlock(clipQuote(questionList(questions))))
		b.WriteString("\n</details>\n")
	}
	if res.HasProtectedFiles() {
		b.WriteString("\n**Review-held files need manual review.** This change modifies repository files that require the owner's review:\n\n")
		b.WriteString(fencedBlock(clipQuote(ProtectedSummary(res.ProtectedFiles))))
	}
	if res.VerifySummary != nil {
		writeVerifySection(&b, res.VerifySummary)
	}

	on := ""
	if res.Model != nil && res.Model.ID != "" {
		on = " on " + codeSpan(res.Model.ID)
	}
	verifyPart := ""
	if res.VerifiesUsed == 1 {
		verifyPart = ", and 1 CodeRabbit CLI verify"
	} else if res.VerifiesUsed > 1 {
		verifyPart = fmt.Sprintf(", and %d CodeRabbit CLI verifies", res.VerifiesUsed)
	}
	if verifyPart != "" {
		fmt.Fprintf(&b, "\n---\nOpened by agy-sdlc for task %s, after %d agent rounds%s, %d CodeRabbit CLI reviews%s (%d tokens).\n\n",
			codeSpan(t.ID), len(res.Rounds), on, res.ReviewsUsed, verifyPart, res.TotalTokens)
	} else {
		fmt.Fprintf(&b, "\n---\nOpened by agy-sdlc for task %s, after %d agent rounds%s and %d CodeRabbit CLI reviews (%d tokens).\n\n",
			codeSpan(t.ID), len(res.Rounds), on, res.ReviewsUsed, res.TotalTokens)
	}
	reasons := holdReasonPhrase(bypassed, verifyHeld, heldPaths)
	switch {
	case unreviewed && draft:
		b.WriteString("With no review to cover it, it is labeled `needs-human` and stays a draft until its owner makes it ready for review. ")
	case unreviewed:
		b.WriteString("This repository can't have drafts, and with no review to cover it, it is labeled `needs-human` for its owner and asks no one else for a review. ")
	case reasons != "" && draft:
		fmt.Fprintf(&b, "With %s to review, it is labeled `needs-human` and stays a draft until its owner reviews it and makes it ready for review. ", reasons)
	case reasons != "":
		fmt.Fprintf(&b, "This repository can't have drafts, and with %s to review, it is labeled `needs-human` for its owner and asks no one else for a review. ", reasons)
	case draft:
		b.WriteString("It is a draft until CodeRabbit has reviewed its newest commit, or hasn't in time, " +
			"with nothing left to fix; then it goes ready for review and asks the repository's reviewers for one. ")
	default:
		b.WriteString("This repository can't have drafts, so it asks the repository's reviewers for a review as it opens. ")
	}
	if unreviewed || reasons != "" {
		b.WriteString("Once the owner submits a new review or posts a new unedited top-level comment (editing an existing comment does not qualify) other than a sync or single-line CodeRabbit command, `needs-human` comes off, and unresolved review threads from the owner or CodeRabbit, or that qualifying top-level comment from the owner, start a fix round on this branch.\n")
		return b.String()
	}
	fmt.Fprintf(&b, "Unresolved review threads from the owner or CodeRabbit, or a new unedited top-level comment from the owner (editing an existing comment does not qualify) other than a sync or single-line CodeRabbit command, start a fix round on this branch. "+
		"After %d rounds it is labeled `needs-human`, and submitting a new review or posting a qualifying new unedited top-level comment from the owner starts the count again.\n", maxRounds)
	return b.String()
}

func findingHead(severity, fileName string, startLine int) string {
	sev := strings.ToLower(strings.TrimSpace(scrub(oneLine(severity))))
	if sev == "" {
		sev = "finding"
	}
	loc := clip(scrub(oneLine(fileName)), 300)
	if loc == "" {
		loc = "(file unknown)"
	}
	if startLine > 0 {
		loc = fmt.Sprintf("%s:%d", loc, startLine)
	}
	return fmt.Sprintf("[%s] %s", sev, loc)
}

func nonBlockingList(findings []coderabbit.Finding) string {
	var list strings.Builder
	for _, f := range findings {
		head := findingHead(f.Severity, f.FileName, f.StartLine)
		if title := scrub(oneLine(f.Title)); title != "" {
			head += " — " + title
		}
		writeWrappedLines(&list, head, maxCodeBlockWidth, "", "  ")
	}
	return strings.TrimRight(list.String(), "\n")
}

func questionList(findings []coderabbit.Finding) string {
	var list strings.Builder
	for i, f := range findings {
		if i > 0 {
			list.WriteByte('\n')
		}
		head := findingHead(f.Severity, f.FileName, f.StartLine)
		if title := clip(scrub(oneLine(f.Title)), maxReplyLine); title != "" {
			head += " — " + title
		}
		writeWrappedLines(&list, head, maxCodeBlockWidth, "", "  ")
		if comment := clipTo(scrub(strings.TrimSpace(f.Comment)), maxNote); comment != "" {
			writeIndentedBlock(&list, comment, "  ", maxCodeBlockWidth)
		}
	}
	return strings.TrimRight(list.String(), "\n")
}

// BypassedSummary formats bypassed blocking CodeRabbit CLI findings for a
// pull request description or handoff comment. Untrusted fields are scrubbed
// before clipping; callers fence the result with codeBlock or Handoff.
func BypassedSummary(findings []task.BypassedFinding) string {
	var blocking []task.BypassedFinding
	for _, f := range findings {
		if f.Blocking {
			blocking = append(blocking, f)
		}
	}
	if len(blocking) == 0 {
		blocking = findings
	}
	var b strings.Builder
	for i, f := range blocking {
		if i > 0 {
			b.WriteByte('\n')
		}
		if i == maxThreadsListed {
			fmt.Fprintf(&b, "And %d more.\n", len(blocking)-maxThreadsListed)
			break
		}
		head := findingHead(f.Severity, f.File, f.StartLine)
		if title := clip(scrub(oneLine(f.Title)), maxReplyLine); title != "" {
			head += " — " + title
		}
		why := fmt.Sprintf("bypassed after %d review iterations", max(f.Occurrences, 1))
		if f.Reason == task.BypassNeedsPerson {
			why = "marked needs_person"
		}
		head += fmt.Sprintf(" (%s)", why)
		writeWrappedLines(&b, head, maxCodeBlockWidth, "", "  ")
		if note := clipTo(scrub(strings.TrimSpace(f.Note)), maxNote); note != "" {
			writeIndentedBlock(&b, note, "  ", maxCodeBlockWidth)
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

// VerifySummaryText formats unresolved CodeRabbit CLI Verify bugs for a pull
// request description or handoff comment. Untrusted fields are scrubbed before
// clipping; callers fence the result with codeBlock or Handoff.
func VerifySummaryText(v *task.VerifySummary) string {
	if v == nil || len(v.Bugs) == 0 {
		return ""
	}
	return verifyBugList(v.Bugs)
}

func verifyBugList(bugs []task.VerifyBugSummary) string {
	var b strings.Builder
	for i, bug := range bugs {
		if i > 0 {
			b.WriteByte('\n')
		}
		if i == maxThreadsListed {
			fmt.Fprintf(&b, "And %d more.\n", len(bugs)-maxThreadsListed)
			break
		}
		sev := strings.ToLower(strings.TrimSpace(scrub(oneLine(bug.Severity))))
		if sev == "" {
			sev = "bug"
		}
		head := fmt.Sprintf("[%s]", sev)
		if sc := clip(scrub(oneLine(bug.Scenario)), maxReplyLine); sc != "" {
			head += " " + sc
		}
		if title := clip(scrub(oneLine(bug.Title)), maxReplyLine); title != "" {
			head += " — " + title
		}
		writeWrappedLines(&b, head, maxCodeBlockWidth, "", "  ")
		if detail := clipTo(scrub(strings.TrimSpace(bug.Detail)), maxNote); detail != "" {
			writeIndentedBlock(&b, detail, "  ", maxCodeBlockWidth)
		}
		if note := clipTo(scrub(strings.TrimSpace(bug.Note)), maxNote); note != "" {
			writeIndentedBlock(&b, "Agent note: "+note, "  ", maxCodeBlockWidth)
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

func verifyBlockerList(blockers []task.VerifyBlockerSummary) string {
	var b strings.Builder
	for i, bl := range blockers {
		if i > 0 {
			b.WriteByte('\n')
		}
		if i == maxThreadsListed {
			fmt.Fprintf(&b, "And %d more.\n", len(blockers)-maxThreadsListed)
			break
		}
		head := clip(scrub(oneLine(bl.Title)), maxReplyLine)
		if sc := clip(scrub(oneLine(bl.Scenario)), maxReplyLine); sc != "" {
			if head != "" {
				head = sc + " — " + head
			} else {
				head = sc
			}
		}
		if head == "" {
			head = "Sandbox blocker"
		}
		writeWrappedLines(&b, "- "+head, maxCodeBlockWidth, "", "  ")
		if msg := clipTo(scrub(strings.TrimSpace(bl.Reason)), maxNote); msg != "" {
			writeIndentedBlock(&b, msg, "  ", maxCodeBlockWidth)
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

func holdReasonPhrase(bypassed, verifyHeld, heldPaths bool) string {
	var parts []string
	if bypassed {
		parts = append(parts, "bypassed CodeRabbit CLI findings")
	}
	if verifyHeld {
		parts = append(parts, "unresolved CodeRabbit Verify bugs")
	}
	if heldPaths {
		parts = append(parts, "modified review-held files")
	}
	switch len(parts) {
	case 0:
		return ""
	case 1:
		return parts[0]
	case 2:
		return parts[0] + " and " + parts[1]
	default:
		return strings.Join(parts[:len(parts)-1], ", ") + ", and " + parts[len(parts)-1]
	}
}

func writeVerifySection(b *strings.Builder, v *task.VerifySummary) {
	b.WriteString("\n### CodeRabbit Verify\n\n")
	var lead string
	switch v.Status {
	case task.VerifyStatusPassed:
		lead = "Local CodeRabbit CLI Verify passed"
	case task.VerifyStatusSkipped:
		lead = "Local CodeRabbit CLI Verify was skipped"
	case task.VerifyStatusBugs:
		if len(v.Bugs) > 0 {
			lead = "**CodeRabbit Verify bugs need manual review.** Local CodeRabbit CLI Verify finished with unresolved bugs"
		} else {
			lead = "Local CodeRabbit CLI Verify reported failures"
		}
	case task.VerifyStatusBlocked:
		lead = "Local CodeRabbit CLI Verify was blocked by the sandbox environment"
	case task.VerifyStatusRateLimited:
		lead = "Local CodeRabbit CLI Verify was rate-limited"
	case task.VerifyStatusOutOfCredits:
		lead = "Local CodeRabbit CLI Verify could not run (quota or credits exhausted)"
	case task.VerifyStatusUnconfigured:
		lead = "Local CodeRabbit CLI Verify is not configured for this repository"
	case task.VerifyStatusTimeout:
		lead = "Local CodeRabbit CLI Verify timed out"
	default:
		lead = "Local CodeRabbit CLI Verify did not complete"
	}
	if v.ScenariosTotal > 0 {
		counts := fmt.Sprintf("%d/%d scenarios passed", v.ScenariosPassed, v.ScenariosTotal)
		if v.ScenariosFailed > 0 {
			counts += fmt.Sprintf(", %d failed", v.ScenariosFailed)
		}
		if v.ScenariosBlocked > 0 {
			counts += fmt.Sprintf(", %d blocked", v.ScenariosBlocked)
		}
		lead += " (" + counts + ")"
	}
	b.WriteString(lead + ".\n")
	validURL := coderabbit.ValidateVerifyURL(v.ReportURL)
	runID := clip(scrub(oneLine(v.RunID)), 120)
	switch {
	case validURL != "" && runID != "":
		fmt.Fprintf(b, "\nVerify run %s — [View CodeRabbit Verify report](%s)\n", codeSpan(runID), validURL)
	case validURL != "":
		fmt.Fprintf(b, "\n[View CodeRabbit Verify report](%s)\n", validURL)
	case runID != "":
		fmt.Fprintf(b, "\nVerify run %s — [CodeRabbit Verify activity](%s)\n", codeSpan(runID), coderabbit.VerifyActivityURL)
	}
	if summary := strings.TrimSpace(v.Summary); summary != "" {
		b.WriteString("\n")
		b.WriteString(codeBlock(clipQuote(scrub(summary))))
	}
	if len(v.Bugs) > 0 {
		b.WriteString("\nUnresolved runtime bugs:\n\n")
		b.WriteString(codeBlock(clipQuote(VerifySummaryText(v))))
	}
	if len(v.DeclinedBugs) > 0 {
		fmt.Fprintf(b, "\nThe agent declined %d Verify finding(s):\n\n<details><summary>Declined verify findings</summary>\n\n", len(v.DeclinedBugs))
		b.WriteString(codeBlock(clipQuote(verifyBugList(v.DeclinedBugs))))
		b.WriteString("\n</details>\n")
	}
	if len(v.Blockers) > 0 {
		b.WriteString("\nSandbox blockers:\n\n")
		b.WriteString(codeBlock(clipQuote(verifyBlockerList(v.Blockers))))
	}
	if reason := strings.TrimSpace(v.Reason); reason != "" {
		b.WriteString("\nVerify note:\n\n")
		b.WriteString(codeBlock(clipQuote(scrub(reason))))
	}
}

// ProtectedSummary formats modified review-held repository paths for a pull
// request description or handoff comment. Exact original paths are deduplicated
// before formatting, and untrusted paths are scrubbed before clipping; callers
// fence the result with codeBlock or Handoff.
func ProtectedSummary(files []string) string {
	var clean []string
	seen := map[string]bool{}
	for _, f := range files {
		if f != "" && !seen[f] {
			seen[f] = true
			clean = append(clean, f)
		}
	}
	slices.Sort(clean)
	var b strings.Builder
	for i, p := range clean {
		if i == maxThreadsListed {
			fmt.Fprintf(&b, "And %d more.\n", len(clean)-maxThreadsListed)
			break
		}
		fmt.Fprintf(&b, "%s\n", clip(scrub(escapePath(scrub(p))), 300))
	}
	return strings.TrimRight(b.String(), "\n")
}

func escapePath(s string) string {
	var b strings.Builder
	for i, r := range s {
		if r == '\\' {
			b.WriteString(`\\`)
			continue
		}
		if r == ' ' && (i == 0 || i+1 == len(s)) {
			b.WriteString(`\x20`)
			continue
		}
		nonPlainSpace := r != ' ' && unicode.IsSpace(r)
		ctrl := r < 0x20 || r == 0x7f || unicode.IsControl(r) || r == '\u2028' || r == '\u2029'
		if nonPlainSpace || ctrl {
			q := strconv.QuoteRune(r)
			b.WriteString(q[1 : len(q)-1])
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// Banner opens every pull request the agent writes, so nobody mistakes its
// work for its owner's, whose name the pull request carries.
const Banner = "🤖 **Written by the agy-sdlc agent**, which opened this pull request in its owner's name, through a GitHub App. Review it as you would anyone's."

// Tag opens every comment the agent posts on a pull request, so people
// can tell its comments from the owner's, whose name they carry. The
// requests for CodeRabbit's review and verify alone go without it, as the
// bare commands CodeRabbit reads.
const Tag = "🤖 **agy-sdlc agent:**"

// AgentMarker tags everything the agent posts on a pull request: its
// description and every comment and reply. The agent acts as its owner, so
// the account says nothing of who wrote a comment. The resolver takes a
// comment as the agent's only when the owner's account posted it and it
// carries this mark, so nobody else can pass for the agent, and the
// owner's own comments, which don't carry it, stay theirs.
const AgentMarker = "<!-- agy-sdlc:agent -->"

// headMarker tags a comment the agent posts once per head, so a later run
// finds it and doesn't post it again. The head goes in only as a full SHA.
func headMarker(kind, head string) string {
	if !shaPattern.MatchString(head) {
		head = "unknown"
	}
	return "<!-- agy-sdlc:" + kind + " " + head + " -->"
}

// ReadyMarker tags the comment that says why a draft went ready at head.
func ReadyMarker(head string) string { return headMarker("ready", head) }

// AskMarker tags the comment that asked CodeRabbit to review head.
func AskMarker(head string) string { return headMarker("review-asked", head) }

// VerifyMarkerPrefix matches any agent verify-asked comment across heads so
// automatic PR @coderabbitai verify runs at most once per pull request.
const VerifyMarkerPrefix = "<!-- agy-sdlc:verify-asked "

// VerifyMarker tags the comment that asked CodeRabbit to verify head.
func VerifyMarker(head string) string { return headMarker("verify-asked", head) }

// AskCodeRabbit asks CodeRabbit to review a draft at head: it doesn't
// review a draft on its own. It is fixed text with nothing quoted in it.
func AskCodeRabbit(head string) string {
	return "@coderabbitai review\n\n" + AskMarker(head) + "\n" + AgentMarker + "\n"
}

// AskCodeRabbitVerify asks CodeRabbit to verify a draft at head. It is fixed
// text with nothing quoted in it.
func AskCodeRabbitVerify(head string) string {
	return "@coderabbitai verify\n\n" + VerifyMarker(head) + "\n" + AgentMarker + "\n"
}

// ReadyNote says why a draft is ready for review at head now. note is the
// resolver's own text, defused all the same.
func ReadyNote(head, note string) string {
	return ReadyMarker(head) + "\n" + AgentMarker + "\n" + Tag + " " + defuse(oneLine("Ready for review. "+note)) + "\n"
}

// TakeoverNote says on a pull request that the owner handed it to agy-sdlc.
func TakeoverNote() string {
	return Tag + " Taking over this pull request.\n\n" + AgentMarker + "\n"
}

// DisconnectNote says on a pull request that the owner dropped it from
// agy-sdlc.
func DisconnectNote() string {
	return Tag + " Disconnected from this pull request.\n\n" + AgentMarker + "\n"
}

// notReadied ends a handoff whose draft couldn't be readied.
const notReadied = "If it is still a draft, it needs marking ready for review: the agent couldn't."

// The replies the agent posts on review threads, by its verdict. Each says
// what the agent did, and quotes its own words as code, cut short and
// withheld if they look like they hold a credential. CodeRabbit can learn
// from replies in its threads, which its owner governs through CodeRabbit's
// learnings, not by keeping the agent quiet.

// FixedReply answers a thread the agent fixed: the fixing commit, and what
// the agent says it changed.
func FixedReply(sha, note string) string {
	line := Tag + " Fixed in " + sha + "."
	if n := oneLine(note); n != "" {
		line = Tag + " Fixed in " + sha + ": " + codeSpan(clip(scrub(n), maxReplyLine)) + "."
	}
	return line + "\n\n" + AgentMarker + "\n"
}

// DeclinedReply answers a thread the agent judged mistaken, with its reason.
func DeclinedReply(note string) string {
	return Tag + " Not changed: the agent judged this thread mistaken. Its reason:\n\n" +
		codeBlock(clipTo(scrub(note), maxNote)) + "\n" + AgentMarker + "\n"
}

// QuestionReply answers a thread that needs a person to decide, with the
// agent's question. The pull request goes to the owner with it.
func QuestionReply(note string) string {
	return Tag + " This needs the owner's decision, so the agent left it as is. Its question:\n\n" +
		codeBlock(clipTo(scrub(note), maxNote)) + "\n" + AgentMarker + "\n"
}

// CheckMarker tags the agent's answer to a check that failed on head, by the
// check's name, so the check isn't taken up again on that head. The name
// goes in as a hash alone: it is the CI's text.
func CheckMarker(head, name string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(name))))
	return headMarker("check-"+hex.EncodeToString(sum[:8]), head)
}

// CheckAnswer is the agent's answer to a check that failed: its verdict,
// with the check's name and the agent's note, both untrusted.
type CheckAnswer struct {
	Name, Verdict, Note string
}

// ChecksReply answers, in one comment, the checks that failed on head: what
// the agent made of each, with its note, quoted as code and cut short.
// commit is what the round pushed, if anything. Each check's marker keeps
// it from being taken up again on head.
func ChecksReply(head, commit string, answers []CheckAnswer) string {
	return RoundReply(head, commit, answers, nil)
}

// CommentMarker tags the agent's answer to a top-level owner pull request
// comment, by its GitHub database ID, so the comment isn't taken up again.
func CommentMarker(id int64) string {
	if id <= 0 {
		return "<!-- agy-sdlc:comment-unknown -->"
	}
	return fmt.Sprintf("<!-- agy-sdlc:comment-%d -->", id)
}

// CommentAnswer is the agent's answer to a top-level owner comment on the
// pull request Conversation tab.
type CommentAnswer struct {
	CommentID  int64
	URL        string
	Verdict    string
	Note       string
	OmitMarker bool
}

// CommentsReply answers, in one comment, the top-level owner comments a
// round took up: what the agent did for each, with its note quoted as code
// and cut short. commit is what the round pushed, if anything.
func CommentsReply(commit string, answers []CommentAnswer) string {
	return RoundReply("", commit, nil, answers)
}

// RoundReply answers, in one comment, a fix round's failing checks of head
// and top-level owner pull request comments: all check and non-omitted
// comment markers sit on header lines before AgentMarker, followed by each
// item's verdict and credential-scrubbed note.
func RoundReply(head, commit string, checks []CheckAnswer, comments []CommentAnswer) string {
	var b strings.Builder
	writeRoundMarkers(&b, head, checks, comments)
	b.WriteString(AgentMarker + "\n")
	if len(checks) > 0 {
		writeCheckAnswers(&b, head, commit, checks, true)
	}
	if len(comments) > 0 {
		if len(checks) > 0 {
			b.WriteString("\n")
		}
		writeCommentAnswers(&b, commit, comments, len(checks) == 0)
	}
	return b.String()
}

func writeRoundMarkers(b *strings.Builder, head string, checks []CheckAnswer, comments []CommentAnswer) {
	for _, a := range checks {
		b.WriteString(CheckMarker(head, a.Name) + "\n")
	}
	for _, a := range comments {
		if !a.OmitMarker {
			b.WriteString(CommentMarker(a.CommentID) + "\n")
		}
	}
}

func writeCheckAnswers(b *strings.Builder, head, commit string, answers []CheckAnswer, withTag bool) {
	writeCheckAnswersWith(b, head, commit, answers, withTag, maxReplyLine)
}

func writeCheckAnswersWith(b *strings.Builder, head, commit string, answers []CheckAnswer, withTag bool, noteLimit int) {
	at := head
	if len(at) > 7 {
		at = at[:7]
	}
	if withTag {
		fmt.Fprintf(b, "%s The checks that failed on %s:\n\n", Tag, at)
	} else {
		fmt.Fprintf(b, "The checks that failed on %s:\n\n", at)
	}
	for _, a := range answers {
		what := "left to the owner, whose decision it needs"
		switch a.Verdict {
		case task.VerdictFixed:
			what = "fixed in " + commit
		case task.VerdictInvalid:
			what = "not this change's doing, the agent judged, so it changed nothing for it"
		}
		fmt.Fprintf(b, "- %s: %s", codeSpan(clip(scrub(oneLine(a.Name)), maxCheckName)), what)
		if noteLimit > 0 {
			if n := oneLine(a.Note); n != "" {
				n = strings.ReplaceAll(n, "<!--", "<!\u200b--")
				fmt.Fprintf(b, ". %s", codeSpan(clip(scrub(n), noteLimit)))
			}
		}
		b.WriteString(".\n")
	}
}

func writeCommentAnswers(b *strings.Builder, commit string, answers []CommentAnswer, withTag bool) {
	writeCommentAnswersWith(b, commit, answers, withTag, maxReplyLine)
}

func writeCommentAnswersWith(b *strings.Builder, commit string, answers []CommentAnswer, withTag bool, noteLimit int) {
	if withTag {
		fmt.Fprintf(b, "%s Addressed top-level pull request comments:\n\n", Tag)
	} else {
		b.WriteString("Addressed top-level pull request comments:\n\n")
	}
	for _, a := range answers {
		what := "left to the owner, whose decision it needs"
		switch a.Verdict {
		case task.VerdictFixed:
			if commit != "" {
				what = "addressed in " + commit
			} else {
				what = "addressed (no code change needed)"
			}
		case task.VerdictInvalid:
			what = "no change made"
		}
		ref := fmt.Sprintf("comment %d", a.CommentID)
		if a.CommentID <= 0 {
			ref = "comment"
		}
		if commentURLPattern.MatchString(a.URL) {
			ref = a.URL
		}
		fmt.Fprintf(b, "- %s: %s", ref, what)
		if noteLimit > 0 {
			if n := oneLine(a.Note); n != "" {
				n = strings.ReplaceAll(n, "<!--", "<!\u200b--")
				fmt.Fprintf(b, ". %s", codeSpan(clip(scrub(n), noteLimit)))
			}
		}
		b.WriteString(".\n")
	}
}

// HandoffMarker tags handoff comments, so the resolver can tell that it has
// already handed a pull request to a person.
const HandoffMarker = "<!-- agy-sdlc:handoff -->"

// Open is a thread the agent left to the owner, for a handoff comment.
type Open struct {
	URL      string // the thread's first comment on GitHub, built from numbers
	Location string // path:line, untrusted
	Note     string // the agent's reason, untrusted
}

// withheld replaces untrusted text that looks like it holds a credential.
const withheld = "(withheld: it looked like it held a credential)"

// Handoff is the comment that hands a pull request to a person: why the
// agent stopped, and its notes on the threads it left to the owner: those
// that need the owner's decision, or every thread of a round that needs a
// person as a whole. Text that looks like it holds a credential is withheld
// rather than posted.
func Handoff(reason string, open []Open) string {
	var b strings.Builder
	b.WriteString(HandoffMarker + "\n" + AgentMarker + "\n" + Tag + " The agent stopped working on this pull request and assigned it to its owner.\n\n")
	b.WriteString(codeBlock(clipQuote(scrub(reason))))
	if len(open) > 0 {
		b.WriteString("\nIt left these threads to the owner. Its notes:\n")
		writeOpenItems(&b, open)
	}
	b.WriteString("\nSubmitting a new review or posting a new unedited top-level comment from the owner (editing an existing comment does not qualify) other than a sync or single-line CodeRabbit command starts the agent again and takes the label off.\n")
	return b.String()
}

const (
	handoffFooter  = "\nSubmitting a new review or posting a new unedited top-level comment from the owner (editing an existing comment does not qualify) other than a sync or single-line CodeRabbit command starts the agent again and takes the label off.\n"
	maxHandoffBody = 60000 // safely under GitHub's 65,536-character comment limit
)

type handoffLimits struct {
	reason, reply, note, maxThreads int
}

// RoundHandoff builds a single consolidated pull request handoff comment for a
// resolve round. It places HandoffMarker, each CheckMarker, and each
// non-omitted CommentMarker on header lines before AgentMarker, lists
// fixed/declined check and comment outcomes once, keeps every needs_person
// check and top-level comment visible under "Needs a person:" even when review
// threads exceed maxThreadsListed, and bounds the combined body safely within
// GitHub's comment limit.
func RoundHandoff(reason, head, commit string, checks []CheckAnswer, comments []CommentAnswer, open []Open) string {
	var resolvedChecks []CheckAnswer
	for _, a := range checks {
		if a.Verdict == task.VerdictFixed || a.Verdict == task.VerdictInvalid {
			resolvedChecks = append(resolvedChecks, a)
		}
	}
	var resolvedComments []CommentAnswer
	for _, a := range comments {
		if a.Verdict == task.VerdictFixed || a.Verdict == task.VerdictInvalid {
			resolvedComments = append(resolvedComments, a)
		}
	}
	presets := []handoffLimits{
		{reason: maxQuote, reply: maxReplyLine, note: maxNote, maxThreads: maxThreadsListed},
		{reason: maxQuote, reply: maxReplyLine, note: 400, maxThreads: maxThreadsListed},
		{reason: 2000, reply: 120, note: 150, maxThreads: maxThreadsListed},
		{reason: 1000, reply: 60, note: 80, maxThreads: 10},
		{reason: 500, reply: 0, note: 0, maxThreads: 0},
	}
	var out string
	for _, lim := range presets {
		out = renderRoundHandoff(reason, head, commit, checks, resolvedChecks, comments, resolvedComments, open, lim)
		if len(out) <= maxHandoffBody {
			return out
		}
	}
	if headEnd := strings.Index(out, AgentMarker+"\n"); headEnd >= 0 {
		prefix := out[:headEnd+len(AgentMarker)+1]
		body := strings.TrimSuffix(out[len(prefix):], handoffFooter)
		budget := maxHandoffBody - len(prefix) - len(handoffFooter) - len("\n(cut)\n")
		if budget > 0 {
			return prefix + clip(body, budget) + "\n(cut)\n" + handoffFooter
		}
	}
	return out
}

func renderRoundHandoff(reason, head, commit string, checks, resolvedChecks []CheckAnswer, comments, resolvedComments []CommentAnswer, open []Open, lim handoffLimits) string {
	var b strings.Builder
	b.WriteString(HandoffMarker + "\n")
	writeRoundMarkers(&b, head, checks, comments)
	b.WriteString(AgentMarker + "\n" + Tag + " The agent stopped working on this pull request and assigned it to its owner.\n\n")
	b.WriteString(codeBlock(clipTo(strings.ReplaceAll(scrub(reason), "<!--", "<!\u200b--"), lim.reason)))
	if len(resolvedChecks) > 0 {
		b.WriteString("\n")
		writeCheckAnswersWith(&b, head, commit, resolvedChecks, false, lim.reply)
	}
	if len(resolvedComments) > 0 {
		b.WriteString("\n")
		writeCommentAnswersWith(&b, commit, resolvedComments, false, lim.reply)
	}
	if len(open) > 0 {
		b.WriteString("\nNeeds a person:\n")
		writeRoundOpenItems(&b, open, lim.note, lim.maxThreads)
	}
	b.WriteString(handoffFooter)
	return b.String()
}

func isAlwaysVisibleOpen(o Open) bool {
	return strings.HasSuffix(o.URL, "/checks") || strings.Contains(o.URL, "#issuecomment-")
}

func writeRoundOpenItems(b *strings.Builder, open []Open, noteLimit, maxThreads int) {
	threadsShown, omitted := 0, 0
	for _, o := range open {
		if !isAlwaysVisibleOpen(o) {
			if threadsShown >= maxThreads {
				omitted++
				continue
			}
			threadsShown++
		}
		fmt.Fprintf(b, "\n%s at %s\n", o.URL, codeSpan(clip(scrub(o.Location), 300)))
		if noteLimit > 0 {
			note := strings.ReplaceAll(scrub(o.Note), "<!--", "<!\u200b--")
			b.WriteString("\n" + codeBlock(clipTo(note, noteLimit)))
		}
	}
	if omitted > 0 {
		fmt.Fprintf(b, "\nAnd %d more.\n", omitted)
	}
}

func writeOpenItems(b *strings.Builder, open []Open) {
	for i, o := range open {
		if i == maxThreadsListed {
			fmt.Fprintf(b, "\nAnd %d more.\n", len(open)-maxThreadsListed)
			break
		}
		fmt.Fprintf(b, "\n%s at %s\n\n", o.URL, codeSpan(clip(scrub(o.Location), 300)))
		note := strings.ReplaceAll(scrub(o.Note), "<!--", "<!\u200b--")
		b.WriteString(codeBlock(clipTo(note, maxNote)))
	}
}

// TicketNote is a comment on a ticket: a lead line the framework wrote, and
// a reason quoted as a code block, defused, and withheld if it looks like it
// holds a credential. Plain pull request URLs in lead stay intact so ticket
// systems link them cleanly even when a repository slug contains "fix".
func TicketNote(lead, reason string) string {
	var b strings.Builder
	b.WriteString(defuseLead(oneLine(lead)) + "\n\n")
	if reason != "" {
		b.WriteString(codeBlock(clipQuote(scrub(reason))))
	}
	return b.String()
}

// PlanNote is a comment that quotes a plan whole, as a code block, after a
// lead line. ok is false when the plan can't be shown as it is: it is over
// MaxPlan bytes, or looks like it holds a credential. A request for approval
// must show exactly the plan the agent gets, so a caller drops a plan it
// can't show rather than ask for approval of part of one.
func PlanNote(lead, plan string) (note string, ok bool) {
	if len(plan) > MaxPlan || len(secretscan.Found(plan)) > 0 {
		return "", false
	}
	var b strings.Builder
	b.WriteString(defuse(oneLine(lead)) + "\n\n")
	if strings.TrimSpace(plan) != "" {
		b.WriteString("Open questions: none (0 open questions).\n\nPlan:\n\n")
		b.WriteString(codeBlock(plan))
	}
	return b.String(), true
}

// QuestionsPlanNote is PlanNote when the planning pass also surfaced open
// questions for the owner. Each question and the plan must fit within MaxPlan
// and hold no credentials, or ok is false.
func QuestionsPlanNote(lead string, questions []string, plan string) (note string, ok bool) {
	if len(questions) == 0 {
		return PlanNote(lead, plan)
	}
	if len(plan) > MaxPlan || len(secretscan.Found(plan)) > 0 {
		return "", false
	}
	var qList strings.Builder
	num := 0
	for _, q := range questions {
		q = strings.TrimSpace(q)
		if q == "" {
			continue
		}
		if len(secretscan.Found(q)) > 0 {
			return "", false
		}
		num++
		fmt.Fprintf(&qList, "%d. %s\n", num, q)
	}
	if qList.Len() == 0 {
		return PlanNote(lead, plan)
	}
	if qList.Len() > MaxPlan {
		return "", false
	}
	var b strings.Builder
	b.WriteString(defuse(oneLine(lead)) + "\n\n")
	b.WriteString("Open questions:\n\n")
	b.WriteString(codeBlock(qList.String()))
	if strings.TrimSpace(plan) != "" {
		b.WriteString("\nDraft plan:\n\n")
		b.WriteString(codeBlock(plan))
	}
	return b.String(), true
}

// Quoted text is clipped so that every comment stays far inside GitHub's
// and Jira's limits, about 65,000 and 32,000 characters. A comment that
// can't be posted would otherwise stall whatever waits on it.
const (
	maxQuote          = 4000
	maxNote           = 1500 // per thread in a handoff, which can list 30
	maxReplyLine      = 300  // what a fix changed, on one line
	maxCheckName      = 200  // a check's name, on one line
	maxThreadsListed  = 30
	maxCodeBlockWidth = 88 // visible columns before prose wraps in fenced blocks
	// MaxPlan is the longest plan a note quotes whole. Defusing and
	// 88-column wrapping stay well within both GitHub and Jira limits.
	MaxPlan = 8000
)

func clipQuote(s string) string { return clipTo(s, maxQuote) }

func clipTo(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return clip(s, n) + "\n(cut)"
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// CheckOutgoing refuses texts that look like they hold a credential.
func CheckOutgoing(texts ...string) error {
	var found []string
	for _, t := range texts {
		found = append(found, secretscan.Found(t)...)
	}
	if len(found) > 0 {
		return fmt.Errorf("refusing to post text that looks like it holds a credential (%s)", strings.Join(dedupe(found), ", "))
	}
	return nil
}

// none stands in for empty text, which code blocks and spans can't hold.
const none = "(none)"

// Scrub replaces text that looks like it holds a credential before a caller
// shortens or stores it, so cutting a string cannot split a token past a scan.
func Scrub(s string) string { return scrub(s) }

func scrub(s string) string {
	if len(secretscan.Found(s)) > 0 {
		return withheld
	}
	return s
}

func defuseLead(s string) string {
	matches := pullURLSpan.FindAllStringIndex(s, -1)
	if len(matches) == 0 {
		return defuse(s)
	}
	var b strings.Builder
	pos := 0
	for _, m := range matches {
		start, end := m[0], m[1]
		u := s[start:end]
		if !pullLinkBoundary(s, start, end) || !IsPullURL(u) {
			continue
		}
		b.WriteString(defuse(s[pos:start]))
		b.WriteString(u)
		pos = end
	}
	b.WriteString(defuse(s[pos:]))
	return b.String()
}

func pullLinkBoundary(s string, start, end int) bool {
	leftOK := start == 0 || s[start-1] == ' ' || (s[start-1] == '(' && (start == 1 || s[start-2] == ' '))
	if !leftOK {
		return false
	}
	i := end
	for i < len(s) && strings.ContainsRune(".,;:!?)", rune(s[i])) {
		i++
	}
	return i == len(s) || s[i] == ' '
}

// defuse makes quoted text inert on GitHub, as described at the top of this
// file. Zero-width spaces keep it readable.
func defuse(s string) string {
	s = strings.ReplaceAll(s, "@", "@​")
	s = skipDirective.ReplaceAllStringFunc(s, func(m string) string {
		return "(" + strings.TrimSpace(m[1:len(m)-1]) + ")"
	})
	return closingKeyword.ReplaceAllStringFunc(s, func(m string) string {
		_, size := utf8.DecodeRuneInString(m)
		return m[:size] + "​" + m[size:]
	})
}

// commitSubject keeps every square bracket out of commit messages.
func commitSubject(s string) string {
	return strings.NewReplacer("[", "(", "]", ")").Replace(oneLine(s))
}

// codeBlock fences text so GitHub renders it literally, wrapping long prose
// lines at maxCodeBlockWidth visible columns before defusing. The fence is
// longer than any run of backticks in the text, so the text can't close it.
func codeBlock(text string) string {
	return renderCodeBlock(text, true)
}

// fencedBlock fences exact line-oriented text (such as ProtectedSummary paths)
// without line-wrapping.
func fencedBlock(text string) string {
	return renderCodeBlock(text, false)
}

func renderCodeBlock(text string, wrap bool) string {
	text = normalizeNewlines(strings.TrimSpace(text))
	if text == "" {
		text = none
	}
	if wrap {
		text = wrapCodeBlock(text, maxCodeBlockWidth)
	}
	text = defuse(text)
	fence := strings.Repeat("`", max(3, longestRun(text, '`')+1))
	return fence + "text\n" + text + "\n" + fence + "\n"
}

func normalizeNewlines(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return strings.ReplaceAll(s, "\r", "\n")
}

func wrapCodeBlock(text string, width int) string {
	lines := strings.Split(text, "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		out = append(out, wrapLine(line, width)...)
	}
	return strings.Join(out, "\n")
}

func wrapLine(line string, width int) []string {
	if strings.TrimRight(line, " \t") == "" {
		return []string{""}
	}
	if visibleWidth(line) <= width {
		return []string{line}
	}
	indentLen := 0
	for indentLen < len(line) && (line[indentLen] == ' ' || line[indentLen] == '\t') {
		indentLen++
	}
	leading := line[:indentLen]
	rest := line[indentLen:]
	firstIndent := leading
	contIndent := leading
	body := rest
	if marker, after, ok := listMarker(rest); ok {
		firstIndent = leading + marker
		contIndent = leading + strings.Repeat(" ", visibleWidth(marker))
		body = after
	}
	return wrapWords(body, width, firstIndent, contIndent)
}

func listMarker(rest string) (string, string, bool) {
	if len(rest) >= 3 && (rest[0] == '-' || rest[0] == '*' || rest[0] == '+') && (rest[1] == ' ' || rest[1] == '\t') {
		i := 1
		for i < len(rest) && (rest[i] == ' ' || rest[i] == '\t') {
			i++
		}
		if i < len(rest) {
			return rest[:i], rest[i:], true
		}
		return "", "", false
	}
	d := 0
	for d < len(rest) && d < 4 && rest[d] >= '0' && rest[d] <= '9' {
		d++
	}
	if d > 0 && d+1 < len(rest) && (rest[d] == '.' || rest[d] == ')') && (rest[d+1] == ' ' || rest[d+1] == '\t') {
		i := d + 1
		for i < len(rest) && (rest[i] == ' ' || rest[i] == '\t') {
			i++
		}
		if i < len(rest) {
			return rest[:i], rest[i:], true
		}
	}
	return "", "", false
}

func splitWords(s string) []string {
	var words []string
	start := -1
	for i := 0; i < len(s); i++ {
		if s[i] == ' ' || s[i] == '\t' {
			if start >= 0 {
				words = append(words, s[start:i])
				start = -1
			}
		} else if start < 0 {
			start = i
		}
	}
	if start >= 0 {
		words = append(words, s[start:])
	}
	return words
}

func wrapWords(body string, width int, firstIndent, contIndent string) []string {
	if width <= 0 || visibleWidth(contIndent) >= width/2 || visibleWidth(firstIndent) >= width {
		return []string{firstIndent + body}
	}
	words := splitWords(body)
	if len(words) == 0 {
		return []string{strings.TrimRight(firstIndent, " \t")}
	}
	// Cap wrapped output so repeated continuation indentation cannot expand a
	// line beyond 2x its unwrapped byte length.
	maxBytes := 2 * (len(firstIndent) + len(body))
	var out []string
	var cur strings.Builder
	cur.WriteString(firstIndent)
	curWidth := visibleWidth(firstIndent)
	totalBytes := 0
	hasWord := false
	for _, w := range words {
		ww := visibleWidth(w)
		if !hasWord {
			cur.WriteString(w)
			curWidth += ww
			hasWord = true
			continue
		}
		if curWidth+1+ww <= width {
			cur.WriteByte(' ')
			cur.WriteString(w)
			curWidth += 1 + ww
			continue
		}
		line := cur.String()
		totalBytes += len(line) + 1 // +1 for the joining newline
		if totalBytes+len(contIndent)+len(w) > maxBytes {
			return []string{firstIndent + body}
		}
		out = append(out, line)
		cur.Reset()
		cur.WriteString(contIndent)
		cur.WriteString(w)
		curWidth = visibleWidth(contIndent) + ww
		hasWord = true
	}
	if hasWord {
		line := cur.String()
		if totalBytes+len(line) > maxBytes {
			return []string{firstIndent + body}
		}
		out = append(out, line)
	}
	return out
}

func visibleWidth(s string) int {
	w := 0
	for _, r := range s {
		switch r {
		case '\u200b':
			// Zero-width space inserted by defuse takes no visible column.
		case '\t':
			w += 4
		default:
			w++
		}
	}
	return w
}

func writeWrappedLines(b *strings.Builder, line string, width int, firstIndent, contIndent string) {
	for _, wl := range wrapWords(line, width, firstIndent, contIndent) {
		b.WriteString(wl)
		b.WriteByte('\n')
	}
}

func writeIndentedBlock(b *strings.Builder, text, indent string, width int) {
	for _, nl := range strings.Split(normalizeNewlines(text), "\n") {
		if strings.TrimRight(nl, " \t") == "" {
			b.WriteByte('\n')
			continue
		}
		for _, wl := range wrapLine(indent+nl, width) {
			b.WriteString(wl)
			b.WriteByte('\n')
		}
	}
}

// codeSpan is codeBlock for one line of text.
func codeSpan(text string) string {
	text = defuse(oneLine(text))
	if text == "" {
		text = none
	}
	fence := strings.Repeat("`", longestRun(text, '`')+1)
	return fence + " " + text + " " + fence
}

// cell is codeSpan for a table cell. A pipe ends a cell even inside a code
// span, unless it is escaped.
func cell(text string) string { return strings.ReplaceAll(codeSpan(text), "|", `\|`) }

func longestRun(s string, c rune) int {
	longest, run := 0, 0
	for _, r := range s {
		if r == c {
			run++
			longest = max(longest, run)
		} else {
			run = 0
		}
	}
	return longest
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// truncateDefused defuses s and bounds the result to n bytes, appending "…"
// when shortened. Defusing runs on the final truncated text so truncation
// cannot split a non-matching token (such as "Fixes #123abc") into a live
// GitHub closing instruction ("Fixes #123…") or exceed n bytes.
func truncateDefused(s string, n int) string {
	if d := defuse(s); len(d) <= n {
		return d
	}
	cut := min(len(s)-1, max(0, n-len("…")))
	for cut > 0 {
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		if d := defuse(s[:cut] + "…"); len(d) <= n {
			return d
		}
		cut--
	}
	return "…"
}

func dedupe(xs []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, x := range xs {
		if !seen[x] {
			seen[x] = true
			out = append(out, x)
		}
	}
	return out
}
