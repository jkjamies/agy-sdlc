package publish

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jkjamies/agy-sdlc/internal/coderabbit"
	"github.com/jkjamies/agy-sdlc/internal/secretscan"
	"github.com/jkjamies/agy-sdlc/internal/task"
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
	urlPattern     = regexp.MustCompile(`^https://[A-Za-z0-9.-]+(:[0-9]{1,5})?(/[A-Za-z0-9._~%/?#=&+:-]*)?$`)
	closingKeyword = regexp.MustCompile(`(?i)\b(close[sd]?|fix(e[sd])?|resolve[sd]?)\b`)
	skipDirective  = regexp.MustCompile(`(?i)\[\s*(skip[ -]ci|ci[ -]skip|no[ -]ci|skip[ -]actions|actions[ -]skip)\s*\]`)
)

// Key returns the ticket key if it has the shape ticket systems use, and
// "ticket" otherwise.
func Key(t task.Task) string {
	if keyPattern.MatchString(t.Ticket.Key) {
		return t.Ticket.Key
	}
	return "ticket"
}

// Title is the pull request title. It starts with the ticket key, so Jira's
// GitHub integration links the pull request to the ticket.
func Title(t task.Task) string {
	title := oneLine(t.Ticket.Title)
	if title == "" {
		title = "agent change"
	}
	return truncate(Key(t)+": "+defuse(title), 200)
}

// CommitMessage is the message of the commit that opens a pull request.
func CommitMessage(t task.Task) string {
	return commitSubject(Title(t)) + "\n\nAgy-Task: " + t.ID + "\n"
}

// FixMessage is the message of a fix round's commit. The Agy-Round trailer
// is how rounds are counted.
func FixMessage(t task.Task, number, round int) string {
	return fmt.Sprintf("%s: address review on #%d, fix round %d\n\nAgy-Task: %s\nAgy-Round: %d\n", Key(t), number, round, t.ID, round)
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
	case t.Ticket.Source == "github" && issuePattern.MatchString(key):
		fmt.Fprintf(&b, "Closes %s\n\n", key)
	case urlPattern.MatchString(t.Ticket.URL):
		fmt.Fprintf(&b, "Ticket: [%s](%s)\n\n", key, t.Ticket.URL)
	default:
		fmt.Fprintf(&b, "Ticket: %s\n\n", key)
	}

	b.WriteString("### What the agent says it did\n\n")
	b.WriteString(codeBlock(res.AgentSummary))

	b.WriteString("\n### How the worker verified it\n\n")
	if n := len(res.Rounds); n > 0 {
		last := res.Rounds[n-1]
		if len(last.Checks) > 0 {
			b.WriteString("| Check | Result | Time |\n| --- | --- | --- |\n")
			for _, c := range last.Checks {
				result := "passed"
				if !c.OK {
					result = "failed"
				}
				fmt.Fprintf(&b, "| %s | %s | %s |\n", cell(c.Name), result, time.Duration(c.Seconds*float64(time.Second)).Round(time.Second))
			}
			b.WriteString("\n")
		}
	}
	unreviewed := res.Outcome == task.Unreviewed
	switch {
	case unreviewed:
		b.WriteString("**No CodeRabbit review covers this change.** The worker says why:\n\n")
		b.WriteString(codeBlock(clipQuote(scrub(res.Reason))))
	case len(nonBlocking) == 0:
		fmt.Fprintf(&b, "The CodeRabbit CLI review found nothing at %s severity, and nothing else.\n", strings.Join(blocking, " or "))
	default:
		fmt.Fprintf(&b, "The CodeRabbit CLI review found nothing at %s severity. It also found %d smaller issues:\n\n<details><summary>Non-blocking findings</summary>\n\n",
			strings.Join(blocking, " or "), len(nonBlocking))
		var list strings.Builder
		for _, f := range nonBlocking {
			fmt.Fprintf(&list, "[%s] %s", strings.ToLower(strings.TrimSpace(f.Severity)), f.FileName)
			if f.StartLine > 0 {
				fmt.Fprintf(&list, ":%d", f.StartLine)
			}
			fmt.Fprintf(&list, " %s\n", oneLine(f.Title))
		}
		b.WriteString(codeBlock(list.String()))
		b.WriteString("\n</details>\n")
	}

	on := ""
	if res.Model != nil && res.Model.ID != "" {
		on = " on " + codeSpan(res.Model.ID)
	}
	fmt.Fprintf(&b, "\n---\nOpened by agy-sdlc for task %s, after %d agent rounds%s and %d CodeRabbit CLI reviews (%d tokens). ",
		codeSpan(t.ID), len(res.Rounds), on, res.ReviewsUsed, res.TotalTokens)
	switch {
	case unreviewed && draft:
		b.WriteString("With no review to cover it, it is labeled `needs-human` and stays a draft until its owner makes it ready for review. ")
	case unreviewed:
		b.WriteString("This repository can't have drafts, and with no review to cover it, it is labeled `needs-human` for its owner and asks no one else for a review. ")
	case draft:
		b.WriteString("It is a draft until CodeRabbit has reviewed its newest commit, or hasn't in time, " +
			"with nothing left to fix; then it goes ready for review and asks the repository's reviewers for one. ")
	default:
		b.WriteString("This repository can't have drafts, so it asks the repository's reviewers for a review as it opens. ")
	}
	if unreviewed {
		b.WriteString("Once the owner reviews it, unresolved review threads from the owner or CodeRabbit start a fix round on this branch.\n")
		return b.String()
	}
	fmt.Fprintf(&b, "Unresolved review threads from the owner or CodeRabbit start a fix round on this branch. "+
		"After %d rounds it is labeled `needs-human`, and a new review from the owner starts the count again.\n", maxRounds)
	return b.String()
}

// Banner opens every pull request the agent writes, so nobody mistakes its
// work for its owner's, whose name the pull request carries.
const Banner = "🤖 **Written by the agy-sdlc agent**, which opened this pull request in its owner's name, through a GitHub App. Review it as you would anyone's."

// Tag opens every comment the agent posts on a pull request, so people
// can tell its comments from the owner's, whose name they carry. The
// request for CodeRabbit's review alone goes without it, as the bare
// command CodeRabbit reads.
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

// AskCodeRabbit asks CodeRabbit to review a draft at head: it doesn't
// review a draft on its own. It is the one command the agent gives a bot,
// fixed text with nothing quoted in it.
func AskCodeRabbit(head string) string {
	return "@coderabbitai review\n\n" + AskMarker(head) + "\n" + AgentMarker + "\n"
}

// ReadyNote says why a draft is ready for review at head now. note is the
// resolver's own text, defused all the same.
func ReadyNote(head, note string) string {
	return ReadyMarker(head) + "\n" + AgentMarker + "\n" + Tag + " " + defuse(oneLine("Ready for review. "+note)) + "\n"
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
	var b strings.Builder
	for _, a := range answers {
		b.WriteString(CheckMarker(head, a.Name) + "\n")
	}
	at := head
	if len(at) > 7 {
		at = at[:7]
	}
	fmt.Fprintf(&b, "%s\n%s The checks that failed on %s:\n\n", AgentMarker, Tag, at)
	for _, a := range answers {
		what := "left to the owner, whose decision it needs"
		switch a.Verdict {
		case task.VerdictFixed:
			what = "fixed in " + commit
		case task.VerdictInvalid:
			what = "not this change's doing, the agent judged, so it changed nothing for it"
		}
		fmt.Fprintf(&b, "- %s: %s", codeSpan(clip(scrub(oneLine(a.Name)), maxCheckName)), what)
		if n := oneLine(a.Note); n != "" {
			fmt.Fprintf(&b, ". %s", codeSpan(clip(scrub(n), maxReplyLine)))
		}
		b.WriteString(".\n")
	}
	return b.String()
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
		for i, o := range open {
			if i == maxThreadsListed {
				fmt.Fprintf(&b, "\nAnd %d more.\n", len(open)-maxThreadsListed)
				break
			}
			fmt.Fprintf(&b, "\n%s at %s\n\n", o.URL, codeSpan(clip(scrub(o.Location), 300)))
			b.WriteString(codeBlock(clipTo(scrub(o.Note), maxNote)))
		}
	}
	b.WriteString("\nA new review from the owner starts the agent again and takes the label off.\n")
	return b.String()
}

// TicketNote is a comment on a ticket: a lead line the framework wrote, and
// a reason quoted as a code block, defused, and withheld if it looks like it
// holds a credential.
func TicketNote(lead, reason string) string {
	var b strings.Builder
	b.WriteString(defuse(oneLine(lead)) + "\n\n")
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
		b.WriteString(codeBlock(plan))
	}
	return b.String(), true
}

// Quoted text is clipped so that every comment stays far inside GitHub's
// and Jira's limits, about 65,000 and 32,000 characters. A comment that
// can't be posted would otherwise stall whatever waits on it.
const (
	maxQuote         = 4000
	maxNote          = 1500 // per thread in a handoff, which can list 30
	maxReplyLine     = 300  // what a fix changed, on one line
	maxCheckName     = 200  // a check's name, on one line
	maxThreadsListed = 30
	// MaxPlan is the longest plan a note quotes whole. Defusing at most
	// doubles a plan's characters, which still fits both limits.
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

func scrub(s string) string {
	if len(secretscan.Found(s)) > 0 {
		return withheld
	}
	return s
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

// codeBlock fences text so GitHub renders it literally. The fence is longer
// than any run of backticks in the text, so the text can't close it.
func codeBlock(text string) string {
	text = strings.TrimSpace(text)
	if text == "" {
		text = none
	}
	fence := strings.Repeat("`", max(3, longestRun(text, '`')+1))
	return fence + "text\n" + defuse(text) + "\n" + fence + "\n"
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

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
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
