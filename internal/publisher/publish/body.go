package publish

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/jkjamies/agy-sdlc/internal/platform/coderabbit"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
)

// Banner opens every pull request the agent writes, so nobody mistakes its
// work for its owner's, whose name the pull request carries.
const Banner = "🤖 **Written by the agy-sdlc agent**, which opened this pull request in its owner's name, through a GitHub App. Review it as you would anyone's."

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

type classifiedFindings struct {
	questions []coderabbit.Finding
	fixed     []coderabbit.Finding
	declined  []coderabbit.Finding
	smaller   []coderabbit.Finding
}

// BodyOptions configures pull request description rendering.
type BodyOptions struct {
	NonBlocking  []coderabbit.Finding
	Blocking     []string
	MaxRounds    int
	Draft        bool
	UIUnverified bool
	Authored     *AuthoredPR
}

// Body is the pull request description: the ticket, what the agent says it
// did, how the worker verified it, and what CodeRabbit found that didn't
// block it, or, for an unreviewed change, why no review covers it. draft
// says whether it opens as a draft, as it does wherever the repository can
// have drafts.
func Body(t task.Task, res task.Result, nonBlocking []coderabbit.Finding, blocking []string, maxRounds int, draft bool) string {
	return BodyWithOptions(t, res, BodyOptions{
		NonBlocking: nonBlocking,
		Blocking:    blocking,
		MaxRounds:   maxRounds,
		Draft:       draft,
	})
}

// BodyWithOptions renders the pull request description with explicit hold and
// optional LLM-authored summary/template options.
func BodyWithOptions(t task.Task, res task.Result, opts BodyOptions) string {
	var clean AuthoredPR
	hasAuthored := false
	if opts.Authored != nil {
		clean = SanitizeAuthoredPR(*opts.Authored)
		hasAuthored = clean.TemplateBody != "" || clean.Summary != ""
	}
	var b strings.Builder
	b.WriteString(AgentMarker + "\n" + Banner + "\n\n")
	writeTicketLink(&b, t)

	if hasAuthored {
		if clean.TemplateBody != "" {
			b.WriteString(clean.TemplateBody + "\n")
		} else {
			b.WriteString("### Summary\n\n")
			b.WriteString(clean.Summary + "\n")
		}
	} else {
		b.WriteString("### What the agent says it did\n\n")
		b.WriteString(codeBlock(res.AgentSummary))
	}

	b.WriteString("\n### How the worker verified it\n\n")
	writeVerificationChecks(&b, res.Rounds)
	writeUIVerificationSection(&b, res.UIVerification)

	blocks := func(severity string) bool {
		for _, s := range opts.Blocking {
			if strings.EqualFold(strings.TrimSpace(s), severity) {
				return true
			}
		}
		return false
	}
	unreviewed := res.Outcome == task.Unreviewed
	bypassed := !unreviewed && res.HasBypassedBlocking()
	findings := classifyFindings(res, opts.NonBlocking, blocks, bypassed)
	heldPaths := !unreviewed && res.HasProtectedFiles()
	uiUnverified := !unreviewed && opts.UIUnverified

	writeReviewSection(&b, res, findings, opts.Blocking, blocks, unreviewed, bypassed)
	writeBodyFooter(&b, t, res, opts.MaxRounds, opts.Draft, unreviewed, bypassed, heldPaths, uiUnverified)
	return b.String()
}

func writeTicketLink(b *strings.Builder, t task.Task) {
	key := Key(t)
	switch {
	case t.Ticket.Source == task.SourceGitHub && issuePattern.MatchString(key):
		fmt.Fprintf(b, "Closes %s\n\n", key)
	case urlPattern.MatchString(t.Ticket.URL):
		fmt.Fprintf(b, "Ticket: [%s](%s)\n\n", key, t.Ticket.URL)
	default:
		fmt.Fprintf(b, "Ticket: %s\n\n", key)
	}
}

func writeVerificationChecks(b *strings.Builder, rounds []task.Round) {
	for i := len(rounds) - 1; i >= 0; i-- {
		if len(rounds[i].Checks) == 0 {
			continue
		}
		b.WriteString("| Check | Result | Time |\n| --- | --- | --- |\n")
		for _, c := range rounds[i].Checks {
			result := "passed"
			if !c.OK {
				result = "failed"
			}
			fmt.Fprintf(b, "| %s | %s | %s |\n", cell(c.Name), result, time.Duration(c.Seconds*float64(time.Second)).Round(time.Second))
		}
		b.WriteString("\n")
		break
	}
}

func writeUIVerificationSection(b *strings.Builder, ui *uiverify.Result) {
	if ui == nil {
		return
	}
	b.WriteString("#### Automated agent UI verification\n\n")
	fmt.Fprintf(b, "Automated agent UI check (%s on %s) — status: **%s** (not a human approval or sign-off).\n\n",
		cell(defuse(scrub(ui.Provider))), cell(defuse(scrub(ui.Platform))), cell(defuse(scrub(ui.Status))))
	if replayStatus := strings.TrimSpace(ui.ReproReplayStatus); replayStatus != "" {
		replayLine := fmt.Sprintf("**Bug reproduction replay (Red → Green):** `%s`", cell(defuse(scrub(replayStatus))))
		if rs := strings.TrimSpace(ui.ReproReplaySummary); rs != "" {
			replayLine += " — " + defuse(oneLine(scrub(rs)))
		}
		b.WriteString(replayLine + "\n\n")
	}
	if sum := strings.TrimSpace(ui.Summary); sum != "" {
		b.WriteString(codeBlock(clipQuote(scrub(sum))))
		b.WriteString("\n")
	}
	if len(ui.Criteria) > 0 {
		b.WriteString("| Scenario | Status | Observed |\n| --- | --- | --- |\n")
		for _, c := range ui.Criteria {
			obs := defuse(oneLine(scrub(c.Observed)))
			if len(obs) > 220 {
				obs = obs[:217] + "..."
			}
			fmt.Fprintf(b, "| %s | %s | %s |\n", cell(defuse(scrub(c.ID))), cell(defuse(scrub(c.Status))), cell(obs))
		}
		b.WriteString("\n")
	}
	var deviations []string
	for _, c := range ui.Criteria {
		if c.Status == uiverify.StatusPassedWithDeviation && strings.TrimSpace(c.Deviation) != "" {
			deviations = append(deviations, fmt.Sprintf("- %s: %s", defuse(oneLine(scrub(c.ID))), scrub(c.Deviation)))
		}
	}
	if len(deviations) > 0 {
		b.WriteString("**Deviations from upfront plan:**\n\n")
		b.WriteString(codeBlock(clipQuote(strings.Join(deviations, "\n"))))
		b.WriteString("\n")
	}
	b.WriteString("_Screenshots and screen recordings are kept on the local dashboard only and are never uploaded to GitHub or committed to the repository._\n\n")
}

func classifyFindings(res task.Result, nonBlocking []coderabbit.Finding, blocks func(string) bool, bypassed bool) classifiedFindings {
	fixedSet := make(map[string]bool, len(res.FixedFindings))
	for _, id := range res.FixedFindings {
		fixedSet[id] = true
	}
	declinedSet := make(map[string]bool, len(res.DeclinedFindings))
	for _, id := range res.DeclinedFindings {
		declinedSet[id] = true
	}
	bypassedSet := make(map[string]bool, len(res.BypassedFindings))
	if bypassed {
		for _, bf := range res.BypassedFindings {
			if bf.Blocking && bf.FingerprintID != "" {
				bypassedSet[bf.FingerprintID] = true
			}
		}
	}
	postReviewFixed := len(fixedSet) == 0 && len(declinedSet) == 0 && hasPostReviewFixRound(res)
	var out classifiedFindings
	for _, f := range nonBlocking {
		if f.IsQuestion() {
			out.questions = append(out.questions, f)
			continue
		}
		fpID := f.FingerprintID()
		if bypassedSet[fpID] {
			continue
		}
		switch {
		case fixedSet[fpID]:
			out.fixed = append(out.fixed, f)
		case declinedSet[fpID]:
			out.declined = append(out.declined, f)
		case f.IsBlocking(blocks):
			if postReviewFixed {
				out.fixed = append(out.fixed, f)
			} else {
				out.declined = append(out.declined, f)
			}
		default:
			out.smaller = append(out.smaller, f)
		}
	}
	return out
}

func writeReviewSection(b *strings.Builder, res task.Result, findings classifiedFindings, blocking []string, blocks func(string) bool, unreviewed, bypassed bool) {
	switch {
	case unreviewed:
		b.WriteString("**No CodeRabbit review covers this change.** The worker says why:\n\n")
		b.WriteString(codeBlock(clipQuote(scrub(res.Reason))))
	case bypassed:
		b.WriteString("**CodeRabbit CLI findings need manual review.** The agent bypassed or flagged these blocking findings for the owner:\n\n")
		b.WriteString(codeBlock(clipQuote(BypassedSummary(res.BypassedFindings))))
		if len(findings.fixed) > 0 {
			fmt.Fprintf(b, "\nIt also addressed %d finding(s) in a single local fix pass (pending CodeRabbit pull request review confirmation):\n\n<details><summary>Addressed CLI findings</summary>\n\n", len(findings.fixed))
			b.WriteString(codeBlock(clipQuote(nonBlockingList(findings.fixed))))
			b.WriteString("\n</details>\n")
		}
		if len(findings.declined) > 0 {
			writeDeclinedFindings(b, findings.declined, blocking, blocks, true)
		}
		writeSmallerFindings(b, findings.smaller)
	case res.ReviewSkippedReason == task.ReviewSkippedLowRisk:
		b.WriteString("Local CodeRabbit CLI review was skipped (low-risk change); this change awaits CodeRabbit's pull request review.\n")
	case res.ReviewSkippedReason == task.ReviewSkippedResolve:
		b.WriteString("Local CodeRabbit CLI review was skipped (pull request fix round); the pushed commit awaits CodeRabbit's pull request review.\n")
	case len(findings.fixed) > 0:
		fmt.Fprintf(b, "The CodeRabbit CLI review reported %d issue(s) that the agent addressed in a single local fix pass (pending CodeRabbit pull request review confirmation):\n\n<details><summary>Addressed CLI findings</summary>\n\n", len(findings.fixed))
		b.WriteString(codeBlock(clipQuote(nonBlockingList(findings.fixed))))
		b.WriteString("\n</details>\n")
		if len(findings.declined) > 0 {
			writeDeclinedFindings(b, findings.declined, blocking, blocks, true)
		}
		writeSmallerFindings(b, findings.smaller)
	case len(findings.declined) > 0:
		writeDeclinedFindings(b, findings.declined, blocking, blocks, false)
		writeSmallerFindings(b, findings.smaller)
	case len(findings.smaller) == 0 && len(findings.questions) == 0:
		fmt.Fprintf(b, "The CodeRabbit CLI review found nothing at %s severity, and nothing else.\n", strings.Join(blocking, " or "))
	case len(findings.smaller) == 0:
		fmt.Fprintf(b, "The CodeRabbit CLI review found nothing at %s severity.\n", strings.Join(blocking, " or "))
	default:
		fmt.Fprintf(b, "The CodeRabbit CLI review found nothing at %s severity. It also found %d smaller issues:\n\n<details><summary>Non-blocking findings</summary>\n\n",
			strings.Join(blocking, " or "), len(findings.smaller))
		b.WriteString(codeBlock(nonBlockingList(findings.smaller)))
		b.WriteString("\n</details>\n")
	}
	if !unreviewed && res.ReviewSkippedReason == "" && len(findings.questions) > 0 {
		fmt.Fprintf(b, "\nIt also raised %d verification question(s) for manual review:\n\n<details><summary>Verification questions</summary>\n\n", len(findings.questions))
		b.WriteString(codeBlock(clipQuote(questionList(findings.questions))))
		b.WriteString("\n</details>\n")
	}
	if res.HasProtectedFiles() {
		b.WriteString("\n**Review-held files need manual review.** This change modifies repository files that require the owner's review:\n\n")
		b.WriteString(fencedBlock(clipQuote(ProtectedSummary(res.ProtectedFiles))))
	}
}

func writeDeclinedFindings(b *strings.Builder, declined []coderabbit.Finding, blocking []string, blocks func(string) bool, also bool) {
	prefix := "The CodeRabbit CLI review reported"
	if also {
		prefix = "\nIt also reported"
	}
	if allBlockingFindings(declined, blocks) {
		fmt.Fprintf(b, "%s %d issues at %s severity that the agent declined:\n\n<details><summary>Declined findings</summary>\n\n",
			prefix, len(declined), strings.Join(blocking, " or "))
	} else {
		fmt.Fprintf(b, "%s %d issue(s) that the agent declined:\n\n<details><summary>Declined findings</summary>\n\n",
			prefix, len(declined))
	}
	b.WriteString(codeBlock(clipQuote(nonBlockingList(declined))))
	b.WriteString("\n</details>\n")
}

func writeSmallerFindings(b *strings.Builder, smaller []coderabbit.Finding) {
	if len(smaller) == 0 {
		return
	}
	fmt.Fprintf(b, "\nIt also found %d smaller issues:\n\n<details><summary>Non-blocking findings</summary>\n\n", len(smaller))
	b.WriteString(codeBlock(nonBlockingList(smaller)))
	b.WriteString("\n</details>\n")
}

func writeBodyFooter(b *strings.Builder, t task.Task, res task.Result, maxRounds int, draft, unreviewed, bypassed, heldPaths, uiUnverified bool) {
	on := ""
	if res.Model != nil && res.Model.ID != "" {
		on = " on " + codeSpan(res.Model.ID)
	}
	fmt.Fprintf(b, "\n---\nOpened by agy-sdlc for task %s, after %d agent rounds%s and %d CodeRabbit CLI reviews (%d tokens).\n\n",
		codeSpan(t.ID), len(res.Rounds), on, res.ReviewsUsed, res.TotalTokens)
	reasons := holdReasonPhrase(bypassed, heldPaths, uiUnverified)
	switch {
	case unreviewed && draft:
		b.WriteString("With no review to cover it, it is labeled `needs-human` and stays a draft until its owner makes it ready for review. ")
	case unreviewed:
		b.WriteString("This repository can't have drafts, and with no review to cover it, it is labeled `needs-human` for its owner and asks no one else for a review. ")
	case reasons != "" && draft:
		fmt.Fprintf(b, "With %s to review, it is labeled `needs-human` and stays a draft until its owner reviews it and makes it ready for review. ", reasons)
	case reasons != "":
		fmt.Fprintf(b, "This repository can't have drafts, and with %s to review, it is labeled `needs-human` for its owner and asks no one else for a review. ", reasons)
	case draft:
		b.WriteString("It stays a draft until its checks settle and any pre-ready base sync is clean; " +
			"then it goes ready for review, asks CodeRabbit to review it when enabled, and requests the repository's reviewers once that review settles. ")
	default:
		b.WriteString("This repository can't have drafts, so it opens ready for review, asks CodeRabbit to review it when enabled, " +
			"and requests the repository's reviewers once that review and its checks settle. ")
	}
	if unreviewed || reasons != "" {
		b.WriteString("Once the owner submits a new review or posts a new unedited top-level comment (editing an existing comment does not qualify) other than a sync or single-line CodeRabbit command, `needs-human` comes off, and unresolved review threads from the owner or CodeRabbit, or that qualifying top-level comment from the owner, start a fix round on this branch.\n")
		return
	}
	fmt.Fprintf(b, "Unresolved review threads from the owner or CodeRabbit, or a new unedited top-level comment from the owner (editing an existing comment does not qualify) other than a sync or single-line CodeRabbit command, start a fix round on this branch. "+
		"After %d rounds it is labeled `needs-human`, and submitting a new review or posting a qualifying new unedited top-level comment from the owner starts the count again.\n", maxRounds)
}

func allBlockingFindings(findings []coderabbit.Finding, blocks func(string) bool) bool {
	for _, f := range findings {
		if !f.IsBlocking(blocks) {
			return false
		}
	}
	return true
}

func hasPostReviewFixRound(res task.Result) bool {
	if res.ReviewsUsed <= 0 {
		return false
	}
	reviewIdx := -1
	for i, rd := range res.Rounds {
		if rd.Review != nil && !rd.Review.Clean && rd.Review.Incomplete == "" {
			reviewIdx = i
			break
		}
	}
	if reviewIdx < 0 || reviewIdx == len(res.Rounds)-1 {
		return false
	}
	return res.Rounds[len(res.Rounds)-1].Verdict != "clean after finding triage"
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
		head += " (marked needs_person)"
		writeWrappedLines(&b, head, maxCodeBlockWidth, "", "  ")
		if note := clipTo(scrub(strings.TrimSpace(f.Note)), maxNote); note != "" {
			writeIndentedBlock(&b, note, "  ", maxCodeBlockWidth)
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

func holdReasonPhrase(bypassed, heldPaths, uiUnverified bool) string {
	var parts []string
	if bypassed {
		parts = append(parts, "bypassed CodeRabbit CLI findings")
	}
	if heldPaths {
		parts = append(parts, "modified review-held files")
	}
	if uiUnverified {
		parts = append(parts, "unverifiable local UI verification")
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
