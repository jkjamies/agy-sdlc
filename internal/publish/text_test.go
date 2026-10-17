package publish

import (
	"strings"
	"testing"

	"github.com/jkjamies/agy-sdlc/internal/coderabbit"
	"github.com/jkjamies/agy-sdlc/internal/task"
)

var leaked = "ghs_" + strings.Repeat("a1B2", 9)

func sample() (task.Task, task.Result) {
	t := task.Task{ID: "KW-LOCAL-1", Ticket: task.Ticket{Source: "jira", Key: "KW-12", URL: "https://example.atlassian.net/browse/KW-12",
		Title: "Fixes #1, closes jkjamies/other#4 [skip ci] @coderabbitai ignore"}}
	res := task.Result{AgentSummary: "Added lastmod.\n@coderabbitai ignore\nCloses #3 [ci skip]\n```\nbreak out", ReviewsUsed: 2, TotalTokens: 301000,
		Rounds: []task.Round{{N: 1}, {N: 2, Checks: []task.CheckResult{{Name: "check", OK: true, Seconds: 12.4}, {Name: "build` | evil", OK: true, Seconds: 30}}}}}
	return t, res
}

// live reports text that GitHub would still act on.
func live(s string) []string {
	var found []string
	for _, bad := range []string{"@coderabbitai", "[skip ci]", "[ci skip]", "Fixes #1", "closes jkjamies/other#4", "Closes #3"} {
		if strings.Contains(s, bad) {
			found = append(found, bad)
		}
	}
	return found
}

func TestTitleAndCommitMessageAreDefused(t *testing.T) {
	tk, _ := sample()
	title := Title(tk)
	if !strings.HasPrefix(title, "KW-12: ") || len(live(title)) > 0 || !strings.Contains(title, "(skip ci)") {
		t.Fatalf("Title() = %q, live: %v", title, live(title))
	}
	msg := CommitMessage(tk)
	if len(live(msg)) > 0 || strings.ContainsAny(msg, "[]") || !strings.HasSuffix(msg, "Agy-Task: KW-LOCAL-1\n") {
		t.Fatalf("CommitMessage() = %q", msg)
	}
	if fix := FixMessage(tk, 7, 2); !strings.HasSuffix(fix, "Agy-Task: KW-LOCAL-1\nAgy-Round: 2\n") {
		t.Fatalf("FixMessage() = %q", fix)
	}
}

func TestBodyQuotesUntrustedTextInertly(t *testing.T) {
	tk, res := sample()
	body := Body(tk, res, []coderabbit.Finding{{Severity: "Minor", FileName: "src/a.ts", StartLine: 3, Title: "Use @const; fixes #9"}}, []string{"critical", "major"}, 3, true)
	for _, want := range []string{
		"Ticket: [KW-12](https://example.atlassian.net/browse/KW-12)",
		"````text\n", // longer than the summary's own fence
		"| ` check ` | passed | 12s |",
		"| `` build` \\| evil `` | passed | 30s |",
		"nothing at critical or major severity",
		"[minor] src/a.ts:3 Use @\u200bconst",
		"After 3 rounds it is labeled `needs-human`",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("body lacks %q:\n%s", want, body)
		}
	}
	if l := live(body); len(l) > 0 {
		t.Errorf("body still acts on GitHub through %v:\n%s", l, body)
	}
	if strings.Contains(body, " | evil") {
		t.Errorf("a check name broke out of its cell:\n%s", body)
	}
}

func TestTheBodyNamesTheModelTheRoundsRanOn(t *testing.T) {
	tk, res := sample()
	res.Model = &task.Model{ID: "gemini-3.8-flash-high", Label: "Gemini 3.8 Flash (High)"}
	if body := Body(tk, res, nil, []string{"major"}, 3, true); !strings.Contains(body, "agent rounds on ` gemini-3.8-flash-high ` and") {
		t.Errorf("the body doesn't name the model:\n%s", body)
	}
	// The result is the worker's, so the model's ID is text, defused.
	res.Model = &task.Model{ID: "x @octocat, closes #1"}
	body := Body(tk, res, nil, []string{"major"}, 3, true)
	if strings.Contains(body, "@octocat") || !strings.Contains(body, "@​octocat") {
		t.Errorf("a model's ID mentions someone in the body:\n%s", body)
	}
	res.Model = nil
	if body := Body(tk, res, nil, []string{"major"}, 3, true); strings.Contains(body, "agent rounds on") {
		t.Errorf("a run with no model names one:\n%s", body)
	}
}

func TestTheBodySaysHowItGoesReady(t *testing.T) {
	tk, res := sample()
	if body := Body(tk, res, nil, []string{"major"}, 3, true); !strings.Contains(body, "It is a draft until CodeRabbit has reviewed its newest commit") {
		t.Errorf("a draft's body = %q", body)
	}
	ready := Body(tk, res, nil, []string{"major"}, 3, false)
	if strings.Contains(ready, "draft until") || !strings.Contains(ready, "asks the repository's reviewers for a review as it opens") {
		t.Errorf("a ready pull request's body = %q", ready)
	}
}

func TestAnUnreviewedBodySaysNoReviewCoversIt(t *testing.T) {
	tk, res := sample()
	res.Outcome = task.Unreviewed
	res.Reason = "every check passed, but the CodeRabbit review failed to run: @coderabbitai ignore, Fixes #1"
	for draft, want := range map[bool]string{
		true:  "stays a draft until its owner makes it ready for review",
		false: "This repository can't have drafts, and with no review to cover it, it is labeled `needs-human` for its owner and asks no one else",
	} {
		body := Body(tk, res, []coderabbit.Finding{{Severity: "minor", FileName: "a.ts", Title: "from a review that didn't finish"}}, []string{"major"}, 3, draft)
		for _, w := range []string{"**No CodeRabbit review covers this change.** The worker says why:", "the CodeRabbit review failed to run", want,
			"Once the owner reviews it, unresolved review threads"} {
			if !strings.Contains(body, w) {
				t.Errorf("draft %v: body lacks %q:\n%s", draft, w, body)
			}
		}
		// It claims no review, lists no findings, and quotes the worker's
		// reason inertly.
		for _, bad := range []string{"found nothing at", "from a review that didn't finish", "It is a draft until CodeRabbit", "After 3 rounds"} {
			if strings.Contains(body, bad) {
				t.Errorf("draft %v: body holds %q:\n%s", draft, bad, body)
			}
		}
		if l := live(body); len(l) > 0 {
			t.Errorf("draft %v: body still acts on GitHub through %v", draft, l)
		}
	}
	res.Reason += " " + leaked
	if body := Body(tk, res, nil, []string{"major"}, 3, true); strings.Contains(body, leaked) || !strings.Contains(body, withheld) {
		t.Errorf("a reason that looks like it holds a credential went into the body:\n%s", body)
	}
}

// bodyHead opens every pull request's body: the agent's mark and the
// banner.
const bodyHead = AgentMarker + "\n" + Banner + "\n\n"

func TestBodyLinksTheTicket(t *testing.T) {
	tk, res := sample()
	tk.Ticket = task.Ticket{Source: "github", Key: "jkjamies/KodalityWasm#12"}
	if body := Body(tk, res, nil, []string{"major"}, 3, true); !strings.HasPrefix(body, bodyHead+"Closes jkjamies/KodalityWasm#12\n") {
		t.Fatalf("body = %q", body)
	}
	for _, url := range []string{"javascript:alert(1)", "https://github.com@evil.example/x", "https://a\vb", "https://a b", "https://a\x00b", "https://x/(y)"} {
		tk.Ticket = task.Ticket{Source: "jira", Key: "KW-1", URL: url}
		if body := Body(tk, res, nil, []string{"major"}, 3, true); !strings.HasPrefix(body, bodyHead+"Ticket: KW-1\n") {
			t.Errorf("URL %q became a link: %q", url, body[:40])
		}
	}
	tk.Ticket = task.Ticket{Source: "jira", Key: "](evil) @someone"}
	if body := Body(tk, res, nil, []string{"major"}, 3, true); !strings.HasPrefix(body, bodyHead+"Ticket: ticket\n") {
		t.Fatalf("a malformed key must not be used: %q", body)
	}
}

func TestHandoffKeepsUntrustedTextInert(t *testing.T) {
	path := "docs/x](https://evil.example/login) ![t](https://evil.example/p.png) [y"
	got := Handoff("the change touches .github/", []Open{{URL: "https://github.com/o/r/pull/7#discussion_r9", Location: path + ":3", Note: "I disagree @coderabbitai; fixes #2"}})
	for _, want := range []string{HandoffMarker, "```text\nthe change touches .github/\n```", "It left these threads to the owner.", "https://github.com/o/r/pull/7#discussion_r9 at `", "I disagree @\u200bcoderabbitai"} {
		if !strings.Contains(got, want) {
			t.Errorf("handoff lacks %q:\n%s", want, got)
		}
	}
	// The path stays inside its code span.
	if i := strings.Index(got, "docs/x]"); i < 0 || !strings.Contains(got[:i], "` ") {
		t.Errorf("the location isn't in a code span:\n%s", got)
	}
	if l := live(got); len(l) > 0 || strings.Contains(got, "fixes #2") {
		t.Errorf("handoff still acts on GitHub:\n%s", got)
	}
}

func TestHandoffWithholdsCredentials(t *testing.T) {
	got := Handoff("blocked: "+leaked, []Open{{URL: "https://github.com/o/r/pull/7#discussion_r9", Location: "a.ts:1", Note: "the key is " + leaked}})
	if strings.Contains(got, leaked) || strings.Count(got, withheld) != 2 {
		t.Fatalf("handoff leaked or didn't withhold:\n%s", got)
	}
}

func TestCheckOutgoing(t *testing.T) {
	if err := CheckOutgoing("title", "body"); err != nil {
		t.Fatal(err)
	}
	err := CheckOutgoing("title", "Done. "+leaked)
	if err == nil || strings.Contains(err.Error(), leaked) || !strings.Contains(err.Error(), "GitHub token") {
		t.Fatalf("CheckOutgoing() = %v", err)
	}
}

func TestTicketNote(t *testing.T) {
	got := TicketNote("The agent needs a person @someone", "blocked: fixes #3 "+leaked)
	if strings.Contains(got, "@someone") || strings.Contains(got, leaked) || !strings.Contains(got, withheld) {
		t.Fatalf("TicketNote() = %q", got)
	}
	if got := TicketNote("Opened the pull request", ""); strings.Contains(got, "```") {
		t.Fatalf("an empty reason must add no block: %q", got)
	}
}

func TestPlanNoteShowsThePlanWholeOrNotAtAll(t *testing.T) {
	plan := "1. Edit astro.config.mjs @someone.\n2. Run the build.\n" + strings.Repeat("x", 6000) + "\nThe end."
	got, ok := PlanNote("The agent has a plan.", plan)
	if !ok || !strings.Contains(got, "The end.") || strings.Contains(got, "@someone") || strings.Contains(got, "(cut)") {
		t.Fatalf("PlanNote() = %v, %.80q; a plan under the limit is quoted whole, defused", ok, got)
	}
	if _, ok := PlanNote("lead", strings.Repeat("y", MaxPlan+1)); ok {
		t.Fatal("a plan over the limit can't be shown whole, and must be refused rather than cut")
	}
	if got, ok := PlanNote("lead", "Use "+leaked+" to sign in."); ok || strings.Contains(got, leaked) {
		t.Fatal("a plan that looks like it holds a credential must be refused, not withheld in place")
	}
	if got, ok := PlanNote("Waiting for approval.", ""); !ok || strings.Contains(got, "```") {
		t.Fatalf("PlanNote() = %q; no plan adds no block", got)
	}
}

func TestMessagesStayInsideCommentLimits(t *testing.T) {
	long := strings.Repeat("blocked because ", 20000)
	if got := TicketNote("The agent needs a person.", long); len(got) > 2*maxQuote || !strings.Contains(got, "(cut)") {
		t.Fatalf("TicketNote() is %d bytes", len(got))
	}
	var open []Open
	for i := 0; i < 100; i++ {
		open = append(open, Open{URL: "https://github.com/o/r/pull/7#discussion_r9", Location: "a.ts:1", Note: long})
	}
	if got := Handoff(long, open); len(got) > 60000 || !strings.Contains(got, "And 70 more.") {
		t.Fatalf("Handoff() is %d bytes", len(got))
	}
}

func TestEverythingTheAgentPostsCarriesItsMark(t *testing.T) {
	// The agent acts as its owner, so the mark is all that tells its posts
	// from theirs, and the banner says so to people.
	tk, res := sample()
	head := strings.Repeat("ab", 20)
	for name, text := range map[string]string{
		"the description":  Body(tk, res, nil, []string{"major"}, 3, true),
		"the ask":          AskCodeRabbit(head),
		"the ready note":   ReadyNote(head, "Nothing is left to do."),
		"a fixed reply":    FixedReply(head, "renamed it"),
		"a declined reply": DeclinedReply("it is spelled right"),
		"a question reply": QuestionReply("which name?"),
		"a handoff":        Handoff("three rounds", nil),
	} {
		if !strings.Contains(text, AgentMarker) {
			t.Errorf("%s has no mark: %q", name, text)
		}
	}
	if body := Body(tk, res, nil, []string{"major"}, 3, true); !strings.HasPrefix(body, bodyHead) || !strings.Contains(Banner, "agy-sdlc agent") {
		t.Fatalf("the description doesn't open with the banner: %q", body)
	}
}

func TestTheAgentsRepliesQuoteItsWords(t *testing.T) {
	sha := strings.Repeat("ab", 20)
	if got := FixedReply(sha, ""); got != Tag+" Fixed in "+sha+".\n\n"+AgentMarker+"\n" {
		t.Fatalf("FixedReply(no note) = %q", got)
	}
	// The agent's words are quoted as code, so a mention or a link in them
	// does nothing on GitHub, and a credential in them is withheld.
	leak := "ghp_" + strings.Repeat("A1b2", 9)
	for name, reply := range map[string]string{
		"fixed":    FixedReply(sha, "renamed it, as @coderabbitai [asked](https://evil.example)"),
		"declined": DeclinedReply("@coderabbitai is wrong here; Fixes #1"),
		"question": QuestionReply("Which name? " + leak),
	} {
		if strings.Contains(reply, leak) {
			t.Errorf("%s: posted a credential: %q", name, reply)
		}
		if !strings.Contains(reply, "`") {
			t.Errorf("%s: the agent's words aren't quoted: %q", name, reply)
		}
		if !strings.HasSuffix(reply, AgentMarker+"\n") {
			t.Errorf("%s: no mark at the end: %q", name, reply)
		}
	}
	if got := FixedReply(sha, "one\ntwo"); !strings.HasPrefix(got, Tag+" Fixed in "+sha+": ` one two `.\n") {
		t.Fatalf("FixedReply = %q; what changed fits on one line", got)
	}
}

func TestTheAgentsPullRequestCommentsAreTagged(t *testing.T) {
	head := strings.Repeat("ab", 20)
	for name, text := range map[string]string{
		"the ready note":   ReadyNote(head, "Nothing is left to do."),
		"a fixed reply":    FixedReply(head, "renamed it"),
		"a declined reply": DeclinedReply("it is spelled right"),
		"a question reply": QuestionReply("which name?"),
		"a handoff":        Handoff("three rounds", nil),
	} {
		if !strings.Contains(text, Tag+" ") {
			t.Errorf("%s isn't tagged as the agent's: %q", name, text)
		}
	}
	// CodeRabbit reads its command bare.
	if ask := AskCodeRabbit(head); strings.Contains(ask, Tag) || !strings.HasPrefix(ask, "@coderabbitai review\n") {
		t.Fatalf("the ask = %q", ask)
	}
}

func TestTheChecksAnswerIsTaggedAndDefused(t *testing.T) {
	head, other := strings.Repeat("cd", 20), strings.Repeat("ef", 20)
	// A check's marker is of its head and its name, in any case, and holds
	// the name only as a hash.
	e2e := CheckMarker(head, "e2e")
	if e2e != CheckMarker(head, " E2E ") || e2e == CheckMarker(other, "e2e") || e2e == CheckMarker(head, "lint") {
		t.Fatalf("CheckMarker() = %q", e2e)
	}
	if m := CheckMarker(head, "--> @evil"); strings.Contains(m, "evil") {
		t.Fatalf("CheckMarker() = %q", m)
	}
	leak := "ghp_" + strings.Repeat("a1B2", 9)
	reply := ChecksReply(head, "abc1234", []CheckAnswer{
		{Name: "e2e\n(ubuntu)", Verdict: task.VerdictFixed, Note: "the greeting it wants"},
		{Name: "deploy @someone", Verdict: task.VerdictInvalid, Note: "the base fails it too. Fixes #9"},
		{Name: "lint", Verdict: task.VerdictNeedsPerson, Note: "uses " + leak},
	})
	for _, want := range []string{CheckMarker(head, "e2e\n(ubuntu)") + "\n", CheckMarker(head, "lint") + "\n", AgentMarker, "The checks that failed on cdcdcdc:",
		"- ` e2e (ubuntu) `: fixed in abc1234. ` the greeting it wants `.", "not this change's doing", "left to the owner", withheld} {
		if !strings.Contains(reply, want) {
			t.Errorf("ChecksReply() lacks %q:\n%s", want, reply)
		}
	}
	for _, bad := range []string{"@someone", "Fixes #9", leak} {
		if strings.Contains(reply, bad) {
			t.Errorf("ChecksReply() holds %q:\n%s", bad, reply)
		}
	}
	if err := CheckOutgoing(reply); err != nil {
		t.Fatal(err)
	}
}
