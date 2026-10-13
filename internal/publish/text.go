package publish

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/coderabbit"
	"github.com/jkjamies/agy-sdlc/internal/task"
)

// Everything published here quotes text that people or the agent wrote: the
// ticket's title, the agent's summary, CodeRabbit's findings. That text must
// not act on GitHub. A mention could page someone or give CodeRabbit a
// command, such as "@coderabbitai ignore", which skips its review. A closing
// keyword could close an unrelated issue on merge, and "[skip ci]" in a
// commit message skips the workflows. So mentions are broken with a
// zero-width space, quoted text goes in code blocks, where GitHub acts on
// neither, and square brackets never reach a commit message.

var (
	keyPattern   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._#/-]{0,99}$`)
	issuePattern = regexp.MustCompile(`^([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)?#[0-9]+$`)
	urlPattern   = regexp.MustCompile(`^https://[^\s()<>\[\]"'` + "`" + `]+$`)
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
	return truncate(defuse(Key(t)+": "+title), 200)
}

// CommitMessage is the message of the commit that opens a pull request.
func CommitMessage(t task.Task) string {
	return commitSubject(Title(t)) + "\n\nAgy-Task: " + t.ID + "\n"
}

// FixMessage is the message of a fix round's commit. The Agy-Round trailer
// is how rounds are counted.
func FixMessage(t task.Task, number, round int) string {
	return fmt.Sprintf("%s: address review on #%d, round %d\n\nAgy-Task: %s\nAgy-Round: %d\n", Key(t), number, round, t.ID, round)
}

// Body is the pull request description: the ticket, what the agent says it
// did, how the worker verified it, and what CodeRabbit found that didn't
// block it.
func Body(t task.Task, res task.Result, nonBlocking []coderabbit.Finding, blocking []string, maxRounds int) string {
	var b strings.Builder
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
				fmt.Fprintf(&b, "| `%s` | %s | %s |\n", c.Name, result, time.Duration(c.Seconds*float64(time.Second)).Round(time.Second))
			}
			b.WriteString("\n")
		}
	}
	fmt.Fprintf(&b, "The CodeRabbit CLI review found nothing at %s severity", strings.Join(blocking, " or "))
	if len(nonBlocking) == 0 {
		b.WriteString(", and nothing else.\n")
	} else {
		fmt.Fprintf(&b, ". It also found %d smaller issues:\n\n<details><summary>Non-blocking findings</summary>\n\n", len(nonBlocking))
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

	fmt.Fprintf(&b, "\n---\nOpened by agy-sdlc for task `%s`, after %d agent rounds and %d CodeRabbit CLI reviews (%d tokens). ",
		t.ID, len(res.Rounds), res.ReviewsUsed, res.TotalTokens)
	fmt.Fprintf(&b, "Unresolved review threads from the owner or CodeRabbit start a fix round on this branch. "+
		"After %d rounds it is labeled `needs-human`, and a new review from the owner starts the count again.\n", maxRounds)
	return b.String()
}

// FixedReply answers a thread the agent fixed. Agents reply only with the
// fixing commit: CodeRabbit learns from replies, and people teach it, not
// agents.
func FixedReply(sha string) string { return "Fixed in " + sha + "." }

// Open is a thread the agent didn't fix, for a handoff comment.
type Open struct {
	URL      string // the thread's first comment on GitHub
	Location string // path:line
	Note     string // the agent's reason, untrusted
}

// Handoff is the comment that hands a pull request to a person: why the
// agent stopped, and its notes on the threads it didn't fix.
func Handoff(reason string, open []Open) string {
	var b strings.Builder
	b.WriteString("The agent stopped working on this pull request and assigned it to its owner.\n\n")
	b.WriteString(codeBlock(reason))
	if len(open) > 0 {
		b.WriteString("\nIt did not fix these threads. Its notes:\n")
		for _, o := range open {
			fmt.Fprintf(&b, "\n[%s](%s)\n\n", oneLine(defuse(o.Location)), o.URL)
			b.WriteString(codeBlock(o.Note))
		}
	}
	b.WriteString("\nA new review from the owner starts the agent again and takes the label off.\n")
	return b.String()
}

// defuse breaks mentions so quoted text can't notify anyone or command a bot.
func defuse(s string) string { return strings.ReplaceAll(s, "@", "@​") }

// commitSubject keeps skip directives such as "[skip ci]" out of commits.
func commitSubject(s string) string {
	return strings.NewReplacer("[", "(", "]", ")").Replace(oneLine(s))
}

// codeBlock fences text so GitHub renders it literally: no mentions, links,
// images or closing keywords. The fence is longer than any run of backticks
// in the text, so the text can't close it.
func codeBlock(text string) string {
	text = strings.TrimSpace(text)
	if text == "" {
		text = "(none)"
	}
	longest, run := 0, 0
	for _, r := range text {
		if r == '`' {
			run++
			if run > longest {
				longest = run
			}
		} else {
			run = 0
		}
	}
	fence := strings.Repeat("`", max(3, longest+1))
	return fence + "text\n" + defuse(text) + "\n" + fence + "\n"
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && !utf8RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}

func utf8RuneStart(b byte) bool { return b&0xC0 != 0x80 }
