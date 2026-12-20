package publish

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
)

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

// ReadyMarkerPrefix matches any agent ready-handoff note across heads so
// reviewer handoff runs at most once per pull request.
const ReadyMarkerPrefix = "<!-- agy-sdlc:ready "

// ReadyMarker tags the comment that says why a ready pull request was handed
// off to reviewers at head.
func ReadyMarker(head string) string { return headMarker("ready", head) }

// AskMarker tags the comment that asked CodeRabbit to review head.
func AskMarker(head string) string { return headMarker("review-asked", head) }

// VerifyMarkerPrefix matches any agent verify-asked comment across heads so
// automatic PR @coderabbitai verify runs at most once per pull request.
const VerifyMarkerPrefix = "<!-- agy-sdlc:verify-asked "

// VerifyMarker tags the comment that asked CodeRabbit to verify head.
func VerifyMarker(head string) string { return headMarker("verify-asked", head) }

// AskCodeRabbit asks CodeRabbit to review a ready pull request at head. It is
// fixed text with nothing quoted in it.
func AskCodeRabbit(head string) string {
	return "@coderabbitai review\n\n" + AskMarker(head) + "\n" + AgentMarker + "\n"
}

// AskCodeRabbitVerify asks CodeRabbit to verify a ready pull request at head.
// It is fixed text with nothing quoted in it.
func AskCodeRabbitVerify(head string) string {
	return "@coderabbitai verify\n\n" + VerifyMarker(head) + "\n" + AgentMarker + "\n"
}

// ReadyNote says why a ready pull request is handed off to reviewers at head
// now. note is the resolver's own text, defused all the same.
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
		fmt.Fprintf(b, "- %s: %s", codeSpan(clip(neutralizeHTMLComment(scrub(oneLine(a.Name))), maxCheckName)), what)
		if noteLimit > 0 {
			if n := oneLine(a.Note); n != "" {
				n = neutralizeHTMLComment(n)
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
				n = neutralizeHTMLComment(n)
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

// neutralizeHTMLComment breaks HTML comment openers inside untrusted text so
// untrusted text embedded in an agent comment cannot forge hidden markers.
func neutralizeHTMLComment(s string) string {
	return strings.ReplaceAll(s, "<!--", "<!\u200b--")
}

// Handoff is the comment that hands a pull request to a person: why the
// agent stopped, and its notes on the threads it left to the owner: those
// that need the owner's decision, or every thread of a round that needs a
// person as a whole. Text that looks like it holds a credential is withheld
// rather than posted.
func Handoff(reason string, open []Open) string {
	var b strings.Builder
	b.WriteString(HandoffMarker + "\n" + AgentMarker + "\n" + Tag + " The agent stopped working on this pull request and assigned it to its owner.\n\n")
	b.WriteString(codeBlock(clipQuote(neutralizeHTMLComment(scrub(reason)))))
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
	b.WriteString(codeBlock(clipTo(neutralizeHTMLComment(scrub(reason)), lim.reason)))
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
		fmt.Fprintf(b, "\n%s at %s\n", o.URL, codeSpan(clip(neutralizeHTMLComment(scrub(o.Location)), 300)))
		if noteLimit > 0 {
			note := neutralizeHTMLComment(scrub(o.Note))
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
		fmt.Fprintf(b, "\n%s at %s\n\n", o.URL, codeSpan(clip(neutralizeHTMLComment(scrub(o.Location)), 300)))
		note := neutralizeHTMLComment(scrub(o.Note))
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

// QuestionsPlanNoteWithVerification extends QuestionsPlanNote with an optional
// upfront UI verification plan rendered as a code block after the plan. When
// vp is nil it behaves identically to QuestionsPlanNote. If vp fails
// validation, exceeds MaxPlan bytes when formatted, or matches a credential
// rule, ok is false so the caller drops the unshowable plan rather than asking
// for approval of part of it.
func QuestionsPlanNoteWithVerification(lead string, questions []string, plan string, vp *uiverify.Plan) (note string, ok bool) {
	base, ok := QuestionsPlanNote(lead, questions, plan)
	if !ok || vp == nil {
		return base, ok
	}
	if err := vp.Validate(); err != nil {
		return "", false
	}
	formatted := vp.FormatText()
	if formatted == "" {
		return base, true
	}
	if len(formatted) > MaxPlan || len(secretscan.Found(formatted)) > 0 {
		return "", false
	}
	var b strings.Builder
	b.WriteString(base)
	b.WriteString("\nProposed verification plan:\n\n")
	b.WriteString(codeBlock(formatted))
	return b.String(), true
}

// QuestionsPlanNoteWithVerificationSkip behaves like
// QuestionsPlanNoteWithVerification, and when vp is nil with a non-empty
// skipReason it appends a defused note telling the owner why UI verification
// was skipped.
func QuestionsPlanNoteWithVerificationSkip(lead string, questions []string, plan string, vp *uiverify.Plan, skipReason string) (note string, ok bool) {
	base, ok := QuestionsPlanNoteWithVerification(lead, questions, plan, vp)
	if !ok || vp != nil {
		return base, ok
	}
	reason := neutralizeHTMLComment(oneLine(scrub(strings.TrimSpace(skipReason))))
	if reason == "" {
		return base, true
	}
	if len(reason) > 400 {
		reason = truncateDefused(reason, 400)
	} else {
		reason = defuse(reason)
	}
	return base + "\nUI verification skipped: " + reason + "\n", true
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
