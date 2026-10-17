package resolve

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const marker = "<!-- agy-sdlc:handoff -->"

// agentMark tags what the agent posts, as the owner.
const agentMark = "<!-- agy-sdlc:agent -->"

var policy = Policy{AgentMarker: agentMark, Reviewers: []string{"jkjamies", "coderabbitai[bot]"}, FollowUps: []string{"jkjamies"},
	Owner: "jkjamies", MaxRounds: 3, CapLabel: "needs-human", BranchPrefix: "agy/", HandoffMarker: marker}

func at(minute int) time.Time { return time.Date(2026, 10, 13, 12, minute, 0, 0, time.UTC) }

// bots are the logins tests use for GitHub Apps' bot accounts.
var bots = map[string]bool{"coderabbitai": true, "coderabbitai[bot]": true}

func comment(id int64, author, body string) Comment {
	c := Comment{DatabaseID: id, Author: author, Body: body, CreatedAt: at(int(id))}
	if bots[author] {
		c.AuthorType = "Bot"
	}
	return c
}

// agentSays is the agent's comment: the owner's account posts it, with the
// agent's mark.
func agentSays(id int64, body string) Comment {
	return Comment{DatabaseID: id, Author: "jkjamies", AuthorType: "User", Body: body + "\n" + agentMark, CreatedAt: at(int(id))}
}

func thread(comments ...Comment) Thread {
	return Thread{ID: "T", Path: "a.ts", Line: 3, Comments: comments}
}

func basePR() PR {
	// The agent opens pull requests as the owner, with its mark.
	return PR{Number: 7, State: "OPEN", Author: "jkjamies", AuthorType: "User", Body: agentMark + "\nThe change.", HeadRef: "agy/KW-1",
		Reviews: []Review{{Author: "jkjamies", State: "CHANGES_REQUESTED", SubmittedAt: at(10)}},
		Threads: []Thread{thread(comment(1, "jkjamies", "rename this"))}}
}

func round(n, minute int) Commit {
	return Commit{SHA: "s", Message: "KW-1: address review\n\nAgy-Task: KW-1\n" + RoundTrailer + " " + string(rune('0'+n)), AuthoredAt: at(minute)}
}

func TestAConflictGoesToTheOwnerAndABranchBehindIsUpdated(t *testing.T) {
	pr := basePR()
	pr.Threads, pr.BaseRef, pr.Mergeable = nil, "main", "CONFLICTING"
	if d := Decide(pr, policy); !d.Cap || d.Reason != "it conflicts with main, which the owner settles" {
		t.Fatalf("Decide() of a conflict = %+v", d)
	}
	// Threads or not: no fix round settles a conflict.
	withThreads := basePR()
	withThreads.BaseRef, withThreads.Mergeable = "main", "CONFLICTING"
	if d := Decide(withThreads, policy); !d.Cap || d.Act {
		t.Fatalf("Decide() of a conflict with threads = %+v", d)
	}
	// Behind, with nothing else to do, where the base requires a branch to
	// be current: GitHub is asked to update it, once for its head.
	pr.Mergeable, pr.MergeState = "MERGEABLE", "BEHIND"
	current := policy
	current.RequiresCurrent = true
	if d := Decide(pr, current); !d.Update || d.Reason != "behind main, which the repository requires it to be current with" {
		t.Fatalf("Decide() of a branch behind = %+v", d)
	}
	// GitHub's BEHIND alone doesn't say the base requires it: then it is
	// left as it is, with no merge commit it needn't have.
	if d := Decide(pr, policy); d.Update || d.Cap || d.Act {
		t.Fatalf("Decide() of a branch behind a base that doesn't require it = %+v", d)
	}
	p := current
	p.UpdateAsked, p.UpdateWait, p.Now = at(20), 30*time.Minute, at(30)
	if d := Decide(pr, p); d.Update || !strings.Contains(d.Reason, "waiting for GitHub to update its branch") {
		t.Fatalf("Decide() once asked = %+v", d)
	}
	// Still behind at the same head, long after GitHub took the update, it
	// goes to a person rather than wait for good.
	p.Now = at(51)
	if d := Decide(pr, p); d.Update || !d.Cap || d.Reason != "GitHub was asked to update its branch with main, and it is still behind 30 minutes later" {
		t.Fatalf("Decide() long after asking = %+v", d)
	}
	// Threads come first: the round pushes a new head anyway.
	withThreads.Mergeable, withThreads.MergeState = "MERGEABLE", "BEHIND"
	if d := Decide(withThreads, current); !d.Act || d.Update {
		t.Fatalf("Decide() behind, with threads = %+v", d)
	}
	// While GitHub works it out, nothing.
	pr.Mergeable, pr.MergeState = "UNKNOWN", "UNKNOWN"
	if d := Decide(pr, current); d.Update || d.Cap || d.Act {
		t.Fatalf("Decide() of an unknown merge state = %+v", d)
	}
}

func TestActsOnTheOwnersThread(t *testing.T) {
	d := Decide(basePR(), policy)
	if !d.Act || d.Round != 1 || d.Seq != 1 || len(d.Threads) != 1 || len(d.Threads[0].Pending) != 1 {
		t.Fatalf("Decide() = %+v", d)
	}
}

func TestWhoseThreadsCount(t *testing.T) {
	pr := basePR()
	pr.Threads = []Thread{
		thread(comment(1, "coderabbitai", "null check")),
		thread(comment(2, "someone-else", "nit")),
		{IsResolved: true, Comments: []Comment{comment(3, "jkjamies", "done already")}},
		// A teammate's reply doesn't revive a thread the agent answered.
		thread(comment(4, "jkjamies", "rename"), agentSays(5, "Fixed in abc."), comment(6, "teammate", "+1")),
		// Someone else's thread doesn't count even if the owner joins it.
		thread(comment(7, "teammate", "hm"), comment(8, "jkjamies", "agreed")),
	}
	d := Decide(pr, policy)
	if !d.Act || len(d.Threads) != 1 || d.Threads[0].Root().Author != "coderabbitai" {
		t.Fatalf("Decide() = %+v", d)
	}
}

func TestOwnersFollowUpReopensTheThread(t *testing.T) {
	pr := basePR()
	pr.Threads = []Thread{thread(comment(1, "jkjamies", "rename this"), agentSays(2, "Fixed in abc."))}
	if d := Decide(pr, policy); d.Act {
		t.Fatalf("Decide() = %+v; the agent has the last word", d)
	}
	pr.Threads[0].Comments = append(pr.Threads[0].Comments, comment(3, "jkjamies", "not quite: use camelCase"))
	d := Decide(pr, policy)
	if !d.Act || len(d.Threads[0].Pending) != 1 || d.Threads[0].Pending[0].Body != "not quite: use camelCase" {
		t.Fatalf("Decide() = %+v", d)
	}
	if d.Threads[0].Root().DatabaseID != 1 {
		t.Fatal("replies must go through the comment that started the thread")
	}
}

func TestBotRepliesDontReopenThreads(t *testing.T) {
	// CodeRabbit answers "Fixed in" by default. That must not start a round,
	// or every acknowledgement would buy another one until the cap.
	pr := basePR()
	pr.Threads = []Thread{thread(comment(1, "coderabbitai", "null check"), agentSays(2, "Fixed in abc."),
		comment(3, "coderabbitai", "Thanks for the fix! The null check looks right now."))}
	if d := Decide(pr, policy); d.Act || d.Cap {
		t.Fatalf("Decide() = %+v", d)
	}
}

func TestLeavesOtherPullRequestsAlone(t *testing.T) {
	cases := map[string]func(*PR){
		"the owner's own":   func(p *PR) { p.Body = "My own change." },
		"someone else's":    func(p *PR) { p.Author = "teammate" },
		"from a fork":       func(p *PR) { p.CrossRepo = true },
		"not an agy branch": func(p *PR) { p.HeadRef = "feature/x" },
		"closed":            func(p *PR) { p.State = "MERGED" },
		"already capped":    func(p *PR) { p.Labels, p.CapLabeledAt = []string{"Needs-Human"}, at(20) },
		"nothing to fix":    func(p *PR) { p.Threads = nil },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			pr := basePR()
			mutate(&pr)
			if d := Decide(pr, policy); d.Act || d.Cap {
				t.Fatalf("Decide() = %+v", d)
			}
		})
	}
}

func TestCapAfterThreeRounds(t *testing.T) {
	pr := basePR()
	pr.Commits = []Commit{{Message: "KW-1: publish\n\nAgy-Task: KW-1", AuthoredAt: at(5)}, round(1, 11), round(2, 12)}
	if d := Decide(pr, policy); !d.Act || d.Round != 3 || d.Seq != 3 {
		t.Fatalf("after two rounds: %+v", d)
	}
	pr.Commits = append(pr.Commits, round(3, 13))
	d := Decide(pr, policy)
	if d.Act || !d.Cap || !strings.Contains(d.Reason, "3 fix rounds") {
		t.Fatalf("after three rounds: %+v", d)
	}
}

func TestOwnersNewReviewRestartsTheCount(t *testing.T) {
	pr := basePR()
	pr.Commits = []Commit{round(1, 11), round(2, 12), round(3, 13)}
	// CodeRabbit's review after the third round doesn't restart the count...
	pr.Reviews = append(pr.Reviews, Review{Author: "coderabbitai", State: "CHANGES_REQUESTED", SubmittedAt: at(14)})
	if d := Decide(pr, policy); !d.Cap {
		t.Fatalf("Decide() = %+v; only the owner restarts it", d)
	}
	// ...but the owner's does. The round's number over the pull request's
	// life keeps counting, so its task doesn't reuse an earlier round's.
	pr.Reviews = append(pr.Reviews, Review{Author: "jkjamies", State: "CHANGES_REQUESTED", SubmittedAt: at(15)})
	if d := Decide(pr, policy); !d.Act || d.Round != 1 || d.Seq != 4 {
		t.Fatalf("Decide() = %+v", d)
	}
}

func TestOwnersReviewAfterTheCapResumes(t *testing.T) {
	pr := basePR()
	pr.Commits = []Commit{round(1, 11), round(2, 12), round(3, 13)}
	pr.Labels, pr.CapLabeledAt = []string{"needs-human"}, at(20)
	// CodeRabbit's new threads don't restart a capped pull request...
	pr.Threads = append(pr.Threads, thread(comment(21, "coderabbitai", "another nit")))
	pr.Reviews = append(pr.Reviews, Review{Author: "coderabbitai", State: "COMMENTED", SubmittedAt: at(21)})
	if d := Decide(pr, policy); d.Act || d.Cap {
		t.Fatalf("Decide() = %+v; the pull request waits for a person", d)
	}
	// ...but a review from the owner does, and takes the label off.
	pr.Threads = append(pr.Threads, thread(comment(22, "jkjamies", "try it this way")))
	pr.Reviews = append(pr.Reviews, Review{Author: "jkjamies", State: "COMMENTED", SubmittedAt: at(22)})
	d := Decide(pr, policy)
	if !d.Act || !d.Unlabel || d.Round != 1 {
		t.Fatalf("Decide() = %+v", d)
	}
}

func TestHandsOffOnlyOnce(t *testing.T) {
	pr := basePR()
	pr.Commits = []Commit{round(1, 11), round(2, 12), round(3, 13)}
	if d := Decide(pr, policy); !d.Cap {
		t.Fatalf("Decide() = %+v", d)
	}
	// Someone other than the owner took the label off after the handoff.
	pr.Comments = []Comment{{Author: "jkjamies", AuthorType: "User", Body: marker + "\n" + agentMark + "\nThe agent stopped", CreatedAt: at(14)}}
	if d := Decide(pr, policy); d.Act || d.Cap || !strings.HasPrefix(d.Reason, "already handed to a person") {
		t.Fatalf("Decide() = %+v; the handoff must not be posted again", d)
	}
	// A handoff comment from anyone else doesn't count.
	pr.Comments[0].Author = "teammate"
	if d := Decide(pr, policy); !d.Cap {
		t.Fatalf("Decide() = %+v", d)
	}
}

func TestTooManyThreadsHandsOff(t *testing.T) {
	pr := basePR()
	pr.ThreadsTruncated = true
	if d := Decide(pr, policy); !d.Cap || !strings.Contains(d.Reason, "more review threads") {
		t.Fatalf("Decide() = %+v", d)
	}
}

type fakeGraphQL struct{ data string }

func (f fakeGraphQL) GraphQL(_ context.Context, _ string, _ map[string]any, out any) error {
	return json.Unmarshal([]byte(f.data), out)
}

func TestFetch(t *testing.T) {
	data := `{"repository":{"pullRequest":{"id":"PR_kw","isDraft":true,"number":7,"state":"OPEN","headRefName":"agy/KW-1","headRefOid":"abc",
	  "mergeable":"MERGEABLE","mergeStateStatus":"BEHIND",
	  "baseRefName":"main","author":{"login":"jkjamies","__typename":"User"},"labels":{"nodes":[{"name":"needs-human"}]},
	  "timelineItems":{"nodes":[{"createdAt":"2026-10-13T12:05:00Z","label":{"name":"needs-human"}},
	                            {"createdAt":"2026-10-13T12:09:00Z","label":{"name":"other"}},{}]},
	  "readied":{"nodes":[{"__typename":"ReadyForReviewEvent"}]},
	  "reviews":{"nodes":[{"author":{"login":"coderabbitai","__typename":"Bot"},"state":"COMMENTED","submittedAt":"2026-10-13T12:04:00Z","commit":{"oid":"abc"},
	                       "body":"","comments":{"totalCount":2,"nodes":[{"body":"x"},{"body":"y"}]}}]},
	  "commits":{"nodes":[{"commit":{"oid":"abc","message":"m","authoredDate":"2026-10-13T12:00:00Z"}}]},
	  "comments":{"nodes":[{"databaseId":5,"author":{"login":"coderabbitai","__typename":"Bot"},"body":"hi","createdAt":"2026-10-13T12:03:00Z","updatedAt":"2026-10-13T12:06:00Z"}]},
	  "reviewThreads":{"totalCount":1,"nodes":[{"id":"T1","isResolved":false,"path":"a.ts","line":null,"originalLine":9,
	    "first":{"nodes":[{"databaseId":1,"author":{"login":"jkjamies"},"body":"a","createdAt":"2026-10-13T12:01:00Z"}]},
	    "recent":{"nodes":[{"databaseId":1,"author":{"login":"jkjamies"},"body":"a","createdAt":"2026-10-13T12:01:00Z"},
	                       {"databaseId":2,"author":{"login":"jkjamies","__typename":"User"},"body":"b","createdAt":"2026-10-13T12:02:00Z"}]}}]}}}}`
	pr, err := Fetch(context.Background(), fakeGraphQL{data}, "o", "r", 7, "needs-human")
	if err != nil {
		t.Fatal(err)
	}
	if !pr.CapLabeledAt.Equal(at(5)) || pr.ThreadsTruncated || len(pr.Comments) != 1 || !pr.Commits[0].AuthoredAt.Equal(at(0)) || pr.MergeState != "BEHIND" || pr.Mergeable != "MERGEABLE" {
		t.Fatalf("Fetch() = %+v", pr)
	}
	// What a draft's decision reads: its ID and state, whether it was ready
	// before, what each review was of, whether a bot wrote each review and
	// comment, and when a comment was last edited.
	if pr.ID != "PR_kw" || !pr.IsDraft || !pr.WasReady || len(pr.Reviews) == 0 || len(pr.Comments) == 0 {
		t.Fatalf("Fetch() = %+v", pr)
	}
	if pr.Reviews[0].Commit != "abc" || pr.Reviews[0].AuthorType != "Bot" || pr.Comments[0].AuthorType != "Bot" || !pr.Comments[0].UpdatedAt.Equal(at(6)) {
		t.Fatalf("Fetch() = %+v", pr)
	}
	// Who opened it, and what each review said, which tells the agent's
	// replies, made as the owner, from the owner's own reviews.
	if r := pr.Reviews[0]; pr.Author != "jkjamies" || pr.AuthorType != "User" || len(r.CommentBodies) != 2 || !r.AllComments {
		t.Fatalf("Fetch() = %+v", pr)
	}
	never := strings.Replace(data, `"readied":{"nodes":[{"__typename":"ReadyForReviewEvent"}]}`, `"readied":{"nodes":[]}`, 1)
	if pr, err := Fetch(context.Background(), fakeGraphQL{never}, "o", "r", 7, "needs-human"); err != nil || pr.WasReady {
		t.Fatalf("a draft never ready must say so: %v %v", pr.WasReady, err)
	}
	if len(pr.Threads) != 1 || len(pr.Threads[0].Comments) != 2 || pr.Threads[0].Line != 9 || pr.HeadSHA != "abc" {
		t.Fatalf("Fetch() threads = %+v", pr.Threads)
	}
	truncated := strings.Replace(data, `"totalCount":1`, `"totalCount":101`, 1)
	if pr, err := Fetch(context.Background(), fakeGraphQL{truncated}, "o", "r", 7, "needs-human"); err != nil || !pr.ThreadsTruncated {
		t.Fatalf("a pull request with more threads than were read must say so: %v %v", pr.ThreadsTruncated, err)
	}
	if _, err := Fetch(context.Background(), fakeGraphQL{`{"repository":{"pullRequest":null}}`}, "o", "r", 8, "needs-human"); err == nil {
		t.Fatal("a missing pull request must be an error")
	}
}

// The heads one of CodeRabbit's real summaries talks about, from this
// repo's own pull request for the socket step, before its history was
// rewritten: it reviewed reviewed, and was rate-limited on limited, the
// head after it.
const (
	reviewed = "76726c56a82ff6e109eabd3da5c9aeeb92355c21"
	limited  = "8aeadfb612e89b75eb0d7d95f3a23ebcc12f28a9"
)

// draftPR is a draft with nothing to fix, at head.
func draftPR(head string) PR {
	pr := basePR()
	pr.IsDraft, pr.ID, pr.HeadSHA = true, "PR_node", head
	pr.Reviews, pr.Threads = nil, nil
	pr.Commits = []Commit{{SHA: head, Message: "KW-1: add lastmod"}}
	return pr
}

// draftPolicy waits for CodeRabbit from minute 0, as of minute nowMin.
func draftPolicy(nowMin int) Policy {
	p := policy
	p.ReviewBot, p.HeadSeen, p.Grace, p.Settle, p.Now = CodeRabbit, at(0), 30*time.Minute, 2*time.Minute, at(nowMin)
	p.ReadyMarker = "<!-- agy-sdlc:ready -->"
	return p
}

// fixture is one of CodeRabbit's real summary comments, trimmed.
func fixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// byCodeRabbit is a comment from CodeRabbit's bot, made at minute 0.
func byCodeRabbit(body string, updated int) Comment {
	return Comment{DatabaseID: 99, Author: "coderabbitai", AuthorType: "Bot", Body: body, CreatedAt: at(0), UpdatedAt: at(updated)}
}

const summaryHead = "<!-- This is an auto-generated comment: summarize by coderabbit.ai -->\n"

// recentReview is a summary whose recent-review section says CodeRabbit
// reviewed up to head, with other markers before it.
func recentReview(head string, marks ...string) string {
	body := summaryHead
	for _, m := range marks {
		body += "<!-- This is an auto-generated comment: " + m + " by coderabbit.ai -->\n"
	}
	return body + "<!-- recent_review_start -->\nReviewing files that changed from the base of the PR and between " +
		"059e0a04e291ccd8917489a6fc3ef9ec6c647a0e and " + head + ".\n<!-- recent_review_end -->\n"
}

func TestADraftGoesReadyOnlyOnceCodeRabbitReviewedItsHead(t *testing.T) {
	limitedSummary := fixture(t, "summary-limited.md")
	for name, c := range map[string]struct {
		head     string
		comments []Comment
		reviews  []Review
		now      int
		promote  bool
	}{
		"nothing from CodeRabbit yet": {head: reviewed, now: 5},
		"its summary of this head":    {head: reviewed, comments: []Comment{byCodeRabbit(limitedSummary, 3)}, now: 6, promote: true},
		// The rate-limit block names the head it would have reviewed; only
		// the recent-review section is evidence of a review.
		"rate-limited on this head": {head: limited, comments: []Comment{byCodeRabbit(limitedSummary, 3)}, now: 6},
		"its summary of the head before": {head: limited,
			comments: []Comment{byCodeRabbit(recentReview(reviewed), 3)}, now: 6},
		"a review in progress": {head: limited,
			comments: []Comment{byCodeRabbit(recentReview(reviewed, "review in progress"), 3)}, now: 6},
		"a review that failed": {head: limited,
			comments: []Comment{byCodeRabbit(recentReview(reviewed, "failure"), 3)}, now: 6},
		"a summary that names the head only outside its review section": {head: limited,
			comments: []Comment{byCodeRabbit(summaryHead+"between "+reviewed+" and "+limited+"\n"+recentReview(reviewed)[len(summaryHead):], 3)}, now: 6},
		"a summary of this head, just edited": {head: reviewed, comments: []Comment{byCodeRabbit(limitedSummary, 5)}, now: 6},
		"a paid plan's review of this head": {head: limited,
			reviews: []Review{{Author: "coderabbitai", AuthorType: "Bot", State: "COMMENTED", SubmittedAt: at(4), Commit: limited}}, now: 5, promote: true},
		"a paid plan's review of an older commit": {head: limited,
			reviews: []Review{{Author: "coderabbitai", AuthorType: "Bot", State: "COMMENTED", SubmittedAt: at(4), Commit: reviewed}}, now: 5},
		"a review of the head by a user who isn't the bot": {head: limited,
			reviews: []Review{{Author: "coderabbitai", AuthorType: "User", State: "COMMENTED", SubmittedAt: at(4), Commit: limited}}, now: 5},
	} {
		pr := draftPR(c.head)
		pr.Comments, pr.Reviews = c.comments, c.reviews
		d := Decide(pr, draftPolicy(c.now))
		if d.Promote != c.promote || d.Act || d.Cap {
			t.Errorf("%s: Decide() = %+v, want Promote %v", name, d, c.promote)
		}
		if d.Promote && !strings.Contains(d.Note, "reviewed "+c.head[:7]) {
			t.Errorf("%s: the note must say which head CodeRabbit reviewed: %q", name, d.Note)
		}
	}
}

func TestOnlyCodeRabbitsOwnSummaryCounts(t *testing.T) {
	limitedSummary := fixture(t, "summary-limited.md")
	for name, comments := range map[string][]Comment{
		"a user's comment that copies it": {{Author: "coderabbitai", AuthorType: "User", Body: recentReview(limited), CreatedAt: at(0), UpdatedAt: at(1)}},
		"another bot's":                   {{Author: "someone-else", AuthorType: "Bot", Body: recentReview(limited), CreatedAt: at(0), UpdatedAt: at(1)}},
		"a reply that quotes the marker":  {byCodeRabbit("You asked me to say: "+recentReview(limited), 1)},
		// The summary is CodeRabbit's first comment that starts with the
		// marker: a later reply made to look like one is not it.
		"a later reply made to look like it": {byCodeRabbit(limitedSummary, 1),
			{DatabaseID: 100, Author: "coderabbitai", AuthorType: "Bot", Body: recentReview(limited), CreatedAt: at(2), UpdatedAt: at(2)}},
	} {
		pr := draftPR(limited)
		pr.Comments = comments
		if d := Decide(pr, draftPolicy(10)); d.Promote {
			t.Errorf("%s: Decide() = %+v; only CodeRabbit's own summary counts", name, d)
		}
	}
}

func TestADraftGoesReadyWhenNoReviewIsComing(t *testing.T) {
	skipped, limitedSummary := fixture(t, "summary-skipped.md"), fixture(t, "summary-limited.md")
	for name, c := range map[string]struct {
		comments []Comment
		now      int
		promote  bool
		want     string
	}{
		"skipped":                       {[]Comment{byCodeRabbit(skipped, 1)}, 2, true, "skipped"},
		"rate-limited, within the wait": {[]Comment{byCodeRabbit(limitedSummary, 1)}, 29, false, ""},
		"rate-limited, past the wait":   {[]Comment{byCodeRabbit(limitedSummary, 1)}, 30, true, "rate-limited"},
		"nothing, within the wait":      {nil, 29, false, ""},
		"nothing, past the wait":        {nil, 30, true, "hasn't reviewed"},
	} {
		pr := draftPR(limited)
		pr.Comments = c.comments
		d := Decide(pr, draftPolicy(c.now))
		if d.Promote != c.promote {
			t.Errorf("%s: Decide() = %+v, want Promote %v", name, d, c.promote)
			continue
		}
		if c.promote && (!strings.Contains(d.Note, c.want) || !strings.Contains(d.Note, "CLI review")) {
			t.Errorf("%s: the note %q must say why, and that the CLI review was clean", name, d.Note)
		}
		if !c.promote && !strings.Contains(d.Reason, "waiting") {
			t.Errorf("%s: Decide() = %+v; it must say it is waiting", name, d)
		}
	}
}

func TestTheWaitCountsFromWhenTheHeadWasSeen(t *testing.T) {
	pr := draftPR(limited)
	for name, c := range map[string]struct {
		seen    time.Time
		now     int
		promote bool
	}{
		"seen 29 minutes ago":  {at(0), 29, false},
		"seen 30 minutes ago":  {at(0), 30, true},
		"never seen":           {time.Time{}, 59, false},
		"seen after it is now": {at(40), 35, false},
	} {
		p := draftPolicy(c.now)
		p.HeadSeen = c.seen
		if d := Decide(pr, p); d.Promote != c.promote {
			t.Errorf("%s: Decide() = %+v, want Promote %v", name, d, c.promote)
		}
	}
}

func TestADraftWithCodeRabbitsThreadsGetsAFixRound(t *testing.T) {
	pr := draftPR(reviewed)
	pr.Comments = []Comment{byCodeRabbit(fixture(t, "summary-limited.md"), 1)}
	pr.Threads = []Thread{thread(comment(1, "coderabbitai", "null check"))}
	if d := Decide(pr, draftPolicy(10)); !d.Act || d.Promote {
		t.Fatalf("Decide() = %+v; threads to fix come before going ready", d)
	}
}

func TestAHandedOffDraftIsNotPromotedByTheResolver(t *testing.T) {
	// Escalate readies a draft it hands off, saying why in the handoff, so
	// the decision is a handoff alone.
	atCap := draftPR(reviewed)
	atCap.Threads = []Thread{thread(comment(1, "coderabbitai", "null check"))}
	atCap.Commits = append(atCap.Commits, round(1, 1), round(2, 2), round(3, 3))
	tooMany := draftPR(reviewed)
	tooMany.ThreadsTruncated = true
	for name, pr := range map[string]PR{"at the cap": atCap, "with too many threads": tooMany} {
		if d := Decide(pr, draftPolicy(40)); !d.Cap || d.Promote || d.Act {
			t.Errorf("%s: Decide() = %+v", name, d)
		}
	}
}

func TestADraftThatWasReadyStaysADraft(t *testing.T) {
	// Made a draft again since it was ready: that is the owner's choice,
	// whatever CodeRabbit says.
	for name, comments := range map[string][]Comment{
		"reviewed":     {byCodeRabbit(fixture(t, "summary-limited.md"), 1)},
		"skipped":      {byCodeRabbit(fixture(t, "summary-skipped.md"), 1)},
		"long waiting": nil,
	} {
		pr := draftPR(reviewed)
		pr.WasReady, pr.Comments = true, comments
		if d := Decide(pr, draftPolicy(90)); d.Promote {
			t.Errorf("%s: Decide() = %+v", name, d)
		}
	}
}

func TestAReadyPullRequestIsNeverPromotedAgain(t *testing.T) {
	pr := draftPR(reviewed)
	pr.IsDraft = false
	pr.Comments = []Comment{byCodeRabbit(fixture(t, "summary-limited.md"), 1)}
	if d := Decide(pr, draftPolicy(10)); d.Promote {
		t.Fatalf("Decide() = %+v", d)
	}
}

func TestTheReadyNoteGoesOutOncePerHead(t *testing.T) {
	note := func(author, head string) Comment {
		return Comment{Author: author, AuthorType: "User", Body: "<!-- agy-sdlc:ready " + head + " -->\n" + agentMark + "\nReady for review.", CreatedAt: at(2)}
	}
	for name, c := range map[string]struct {
		comments []Comment
		noted    bool
	}{
		"no note yet":                       {nil, false},
		"the agent's note on this head":     {[]Comment{note("jkjamies", reviewed)}, true},
		"the agent's note on an older head": {[]Comment{note("jkjamies", limited)}, false},
		"someone else's copy of it":         {[]Comment{note("someone", reviewed)}, false},
	} {
		pr := draftPR(reviewed)
		pr.Comments = append([]Comment{byCodeRabbit(fixture(t, "summary-skipped.md"), 1)}, c.comments...)
		p := draftPolicy(5)
		p.ReadyMarker = "<!-- agy-sdlc:ready " + reviewed + " -->"
		d := Decide(pr, p)
		if !d.Promote || d.Noted != c.noted {
			t.Errorf("%s: Decide() = %+v, want Noted %v", name, d, c.noted)
		}
	}
}

// askedFor is the agent's request that CodeRabbit review head, made at minute.
func askedFor(head string, minute int) Comment {
	return Comment{Author: "jkjamies", AuthorType: "User", CreatedAt: at(minute),
		Body: "@coderabbitai review\n\n<!-- agy-sdlc:review-asked " + head + " -->\n" + agentMark + "\n"}
}

func TestADraftAsksCodeRabbitToReviewEachHeadOnce(t *testing.T) {
	skipped := fixture(t, "summary-skipped.md")
	for name, c := range map[string]struct {
		comments     []Comment
		now          int
		ask, promote bool
		note         string
	}{
		"not asked, skipped":            {comments: []Comment{byCodeRabbit(skipped, 1)}, now: 2, ask: true},
		"not asked, nothing from it":    {now: 2, ask: true},
		"asked about an older head":     {comments: []Comment{askedFor(reviewed, 2)}, now: 3, ask: true},
		"someone else's copy of an ask": {comments: []Comment{{Author: "someone", Body: askedFor(limited, 2).Body, CreatedAt: at(2)}}, now: 3, ask: true},
		"asked, the skip from before":   {comments: []Comment{byCodeRabbit(skipped, 1), askedFor(limited, 2)}, now: 20},
		"asked, nothing in 30 minutes":  {comments: []Comment{byCodeRabbit(skipped, 1), askedFor(limited, 2)}, now: 32, promote: true, note: "within 30 minutes of being asked"},
		// Asked long after the head was first seen: the wait counts from the ask.
		"asked late": {comments: []Comment{askedFor(limited, 40)}, now: 60},
		// CodeRabbit edits its one summary in place: the skip becomes a review.
		"reviewed after being asked": {comments: []Comment{askedFor(limited, 2), byCodeRabbit(recentReview(limited), 5)},
			now: 10, promote: true, note: "reviewed 8aeadfb"},
	} {
		pr := draftPR(limited)
		pr.Comments = c.comments
		p := draftPolicy(c.now)
		p.AskReview, p.AskMarker = true, "<!-- agy-sdlc:review-asked "+limited+" -->"
		d := Decide(pr, p)
		if d.Ask != c.ask || d.Promote != c.promote || d.Act || d.Cap {
			t.Errorf("%s: Decide() = %+v, want Ask %v, Promote %v", name, d, c.ask, c.promote)
		}
		if c.promote && !strings.Contains(d.Note, c.note) {
			t.Errorf("%s: note %q lacks %q", name, d.Note, c.note)
		}
	}
}

// heldPolicy is draftPolicy for a draft that holds a change no CodeRabbit
// review covers, asking CodeRabbit about each head.
func heldPolicy(nowMin int, head string) Policy {
	p := draftPolicy(nowMin)
	p.AskReview, p.AskMarker, p.Held = true, "<!-- agy-sdlc:review-asked "+head+" -->", true
	return p
}

func TestAHeldDraftIsAskedAboutButNeverReadied(t *testing.T) {
	// Nothing left to fix, and CodeRabbit reviewed the head long ago: a
	// draft that wasn't held would go ready now.
	pr := draftPR(reviewed)
	pr.Comments = []Comment{byCodeRabbit(recentReview(reviewed), 1)}
	if d := Decide(pr, heldPolicy(40, reviewed)); !d.Ask || d.Promote {
		t.Fatalf("not asked yet: Decide() = %+v; want CodeRabbit asked, and no promotion", d)
	}
	pr.Comments = append(pr.Comments, askedFor(reviewed, 2))
	if d := Decide(pr, heldPolicy(40, reviewed)); d.Ask || d.Promote || d.Act || d.Cap || !strings.Contains(d.Reason, "until the owner makes it ready") {
		t.Fatalf("asked: Decide() = %+v; want it held for the owner", d)
	}
	off := heldPolicy(40, reviewed)
	off.AskReview = false
	pr.Comments = nil
	if d := Decide(pr, off); d.Ask || d.Promote {
		t.Fatalf("with CodeRabbit off: Decide() = %+v; nothing asks it, and nothing readies the draft", d)
	}
}

func TestAHeldDraftWaitingForTheOwnerIsStillAskedAbout(t *testing.T) {
	pr := draftPR(reviewed)
	pr.Labels, pr.CapLabeledAt = []string{"needs-human"}, at(1)
	if d := Decide(pr, heldPolicy(40, reviewed)); !d.Ask || d.Act || d.Promote {
		t.Fatalf("Decide() = %+v; a held draft gets CodeRabbit's review while it waits for the owner", d)
	}
	pr.Comments = []Comment{askedFor(reviewed, 2)}
	if d := Decide(pr, heldPolicy(40, reviewed)); d.Ask || d.Promote || d.Act || d.Reason != "the pull request is waiting for a person" {
		t.Fatalf("Decide() = %+v; once asked, it waits for the owner", d)
	}
	// One that waits for a person but isn't held, or isn't a draft, just waits.
	pr.Comments = nil
	unheld := heldPolicy(40, reviewed)
	unheld.Held = false
	ready := pr
	ready.IsDraft = false
	for name, c := range map[string]struct {
		pr PR
		p  Policy
	}{"not held": {pr, unheld}, "not a draft": {ready, heldPolicy(40, reviewed)}} {
		if d := Decide(c.pr, c.p); d.Ask || d.Reason != "the pull request is waiting for a person" {
			t.Errorf("%s: Decide() = %+v", name, d)
		}
	}
}

func TestWithoutCodeRabbitADraftGoesReadyAtOnce(t *testing.T) {
	p := draftPolicy(1)
	p.ReviewBot = ""
	if d := Decide(draftPR(reviewed), p); !d.Promote || !strings.Contains(d.Note, "Nothing is left to do") {
		t.Fatalf("Decide() = %+v", d)
	}
}

func TestOnlyTheOwnersMarkedCommentsAreTheAgents(t *testing.T) {
	// The owner's own comments, without the mark, are theirs, and nobody
	// else's copy of the mark makes them the agent.
	for name, c := range map[string]Comment{
		"the owner's own":          {DatabaseID: 2, Author: "jkjamies", AuthorType: "User", Body: "Fixed in abc.", CreatedAt: at(2)},
		"a teammate's, with mark":  {DatabaseID: 2, Author: "teammate", AuthorType: "User", Body: "Fixed in abc.\n" + agentMark, CreatedAt: at(2)},
		"a bot's, with the mark":   {DatabaseID: 2, Author: "coderabbitai", AuthorType: "Bot", Body: "Fixed in abc.\n" + agentMark, CreatedAt: at(2)},
		"a bot named as the owner": {DatabaseID: 2, Author: "jkjamies", AuthorType: "Bot", Body: "Fixed in abc.\n" + agentMark, CreatedAt: at(2)},
	} {
		pr := basePR()
		pr.Threads = []Thread{thread(comment(1, "jkjamies", "rename this"), c)}
		if d := Decide(pr, policy); !d.Act {
			t.Errorf("%s: Decide() = %+v; only the agent's reply answers a thread", name, d)
		}
	}
	unmarked := func(id int64, body string) Comment {
		return Comment{DatabaseID: id, Author: "jkjamies", AuthorType: "User", Body: body, CreatedAt: at(int(id))}
	}
	capped := basePR()
	capped.Threads = []Thread{thread(comment(1, "jkjamies", "rename this"))}
	capped.Commits = []Commit{round(1, 11), round(2, 12), round(3, 13)}
	capped.Comments = []Comment{unmarked(20, marker+" handed off")}
	if d := Decide(capped, policy); !d.Cap {
		t.Fatalf("Decide() = %+v; the owner's copy of a handoff doesn't stop one", d)
	}
	draft := draftPR(reviewed)
	draft.Comments = []Comment{byCodeRabbit(fixture(t, "summary-skipped.md"), 1), unmarked(3, "<!-- agy-sdlc:ready -->")}
	if d := Decide(draft, draftPolicy(5)); !d.Promote || d.Noted {
		t.Fatalf("Decide() = %+v; the owner's copy of the ready note isn't the agent's", d)
	}
}

func TestOnlyTheOwnersMarkedPullRequestIsTheAgents(t *testing.T) {
	for name, tweak := range map[string]func(*PR){
		"the owner's own, unmarked": func(pr *PR) { pr.Body = "My own change." },
		"a teammate's, marked":      func(pr *PR) { pr.Author = "teammate" },
		"a bot's, marked":           func(pr *PR) { pr.Author, pr.AuthorType = "agy-sdlc", "Bot" },
	} {
		pr := basePR()
		tweak(&pr)
		if d := Decide(pr, policy); d.Act || d.Reason != "the pull request was not opened by the agent" {
			t.Errorf("%s: Decide() = %+v", name, d)
		}
	}
}

func TestTheAgentsRepliesArentTheOwnersReviews(t *testing.T) {
	// GitHub files each of the agent's replies, made as the owner, as a
	// review of the owner's. Counted, they would start the round count
	// again after every round, and the cap would never come.
	reply := func(minute int) Review {
		return Review{Author: "jkjamies", AuthorType: "User", State: "COMMENTED", SubmittedAt: at(minute),
			CommentBodies: []string{"Fixed in abc.\n" + agentMark}, AllComments: true}
	}
	pr := basePR()
	pr.Commits = []Commit{round(1, 11), round(2, 12), round(3, 13)}
	pr.Reviews = append(pr.Reviews, reply(14))
	if d := Decide(pr, policy); !d.Cap {
		t.Fatalf("Decide() = %+v; three rounds since the owner's review at minute 10", d)
	}
	// A review of the owner's own counts, even beside one of the agent's
	// replies, and so does one with more comments than were read.
	for name, r := range map[string]Review{
		"the owner's comment": {Author: "jkjamies", AuthorType: "User", State: "COMMENTED", SubmittedAt: at(14),
			CommentBodies: []string{"Fixed in abc.\n" + agentMark, "and this too"}, AllComments: true},
		"more than were read": {Author: "jkjamies", AuthorType: "User", State: "COMMENTED", SubmittedAt: at(14),
			CommentBodies: []string{"Fixed in abc.\n" + agentMark}},
		"a body of the owner's": {Author: "jkjamies", AuthorType: "User", State: "COMMENTED", SubmittedAt: at(14), Body: "Better.",
			CommentBodies: []string{"Fixed in abc.\n" + agentMark}, AllComments: true},
	} {
		pr := basePR()
		pr.Commits = []Commit{round(1, 11), round(2, 12), round(3, 13)}
		pr.Reviews = append(pr.Reviews, r)
		if d := Decide(pr, policy); d.Cap || !d.Act {
			t.Errorf("%s: Decide() = %+v; the owner's review at minute 14 starts the count again", name, d)
		}
	}
}

func TestTheReviewedHeadIsReadOnlyInItsSection(t *testing.T) {
	for name, c := range map[string]struct {
		head, body string
		now        int
		promote    bool
	}{
		"named after the section ends": {limited, summaryHead + "<!-- recent_review_start -->\nno range here\n<!-- recent_review_end -->\n" +
			"between " + reviewed + " and " + limited + "\n", 10, false},
		"a section that never ends": {limited, summaryHead + "<!-- recent_review_start -->\nbetween " + reviewed + " and " + limited + "\n", 10, false},
		"no head, no section":       {"", summaryHead + "Walkthrough", 10, false},
		"settled to the minute":     {limited, recentReview(limited), 3, true},
	} {
		pr := draftPR(c.head)
		pr.Comments = []Comment{byCodeRabbit(c.body, 1)}
		if d := Decide(pr, draftPolicy(c.now)); d.Promote != c.promote {
			t.Errorf("%s: Decide() = %+v, want Promote %v", name, d, c.promote)
		}
	}
}

func TestReviewBotFrom(t *testing.T) {
	for _, c := range []struct {
		bots []string
		want string
	}{
		{[]string{"someone[bot]", "coderabbitai[bot]"}, CodeRabbit},
		{[]string{"CodeRabbitAI"}, CodeRabbit},
		{[]string{"someone[bot]"}, ""},
		{nil, ""},
	} {
		if got := ReviewBotFrom(c.bots); got != c.want {
			t.Errorf("ReviewBotFrom(%q) = %q, want %q", c.bots, got, c.want)
		}
	}
}

// teammatePolicy is policy with a teammate, and CodeRabbit as the review bot.
func teammatePolicy() Policy {
	p := policy
	p.Teammates = []string{"intern"}
	p.ReviewBot = "coderabbitai"
	return p
}

func asUser(c Comment) Comment {
	c.AuthorType = "User"
	return c
}

func withReactions(t Thread, rs ...Reaction) Thread {
	t.Comments[0].Reactions = rs
	return t
}

func TestATeammatesCommentWaitsForTheOwnerOrCodeRabbit(t *testing.T) {
	ask := asUser(comment(2, "intern", "use Transmission log"))
	cases := []struct {
		name string
		th   Thread
		how  string // "" when the thread starts nothing
	}{
		{"alone", thread(ask), ""},
		{"the owner's 👍", withReactions(thread(ask), Reaction{"THUMBS_UP", "jkjamies"}), "the owner reacted 👍 to it"},
		{"the owner's ❤️", withReactions(thread(ask), Reaction{"HEART", "JKJamies"}), "the owner reacted ❤️ to it"},
		{"the owner's 😄", withReactions(thread(ask), Reaction{"LAUGH", "jkjamies"}), ""},
		{"someone else's 👍", withReactions(thread(ask), Reaction{"THUMBS_UP", "intern"}), ""},
		{"the owner's reply", thread(ask, asUser(comment(3, "jkjamies", "yes, do that"))), "the owner replied in this thread"},
		{"the agent's reply", thread(ask, agentSays(3, "Fixed in abc.")), ""},
		{"CodeRabbit's reply", thread(ask, comment(3, "coderabbitai", "Agreed.")), "CodeRabbit replied in this thread"},
	}
	for _, c := range cases {
		pr := basePR()
		pr.Threads = []Thread{c.th}
		d := Decide(pr, teammatePolicy())
		switch {
		case c.how == "" && d.Act:
			t.Errorf("%s: Decide() = %+v; it must start nothing", c.name, d)
		case c.how != "" && (!d.Act || len(d.Threads) != 1 || d.Threads[0].Endorsed != c.how):
			t.Errorf("%s: Decide() = %+v", c.name, d)
		}
	}
	// Backed, the teammate's comment is something to do, with the owner's
	// reply beside it.
	pr := basePR()
	pr.Threads = []Thread{thread(ask, asUser(comment(3, "jkjamies", "yes, do that")))}
	if d := Decide(pr, teammatePolicy()); len(d.Threads) != 1 || len(d.Threads[0].Pending) != 2 {
		t.Fatalf("Decide() = %+v", d)
	}
}

func TestCodeRabbitBacksOnlyATeammatesThread(t *testing.T) {
	// Anyone can summon CodeRabbit, so its reply counts only in a thread a
	// teammate started.
	ask := asUser(comment(2, "drive-by", "rename it"))
	pr := basePR()
	pr.Threads = []Thread{thread(ask, comment(3, "coderabbitai", "Agreed."))}
	if d := Decide(pr, teammatePolicy()); d.Act {
		t.Fatalf("Decide() = %+v", d)
	}
	// The owner can back anyone's.
	pr.Threads = []Thread{withReactions(thread(ask), Reaction{"THUMBS_UP", "jkjamies"})}
	if d := Decide(pr, teammatePolicy()); !d.Act {
		t.Fatalf("Decide() = %+v", d)
	}
}

func TestReactionsAreReadForTheFirstComment(t *testing.T) {
	if !strings.Contains(query, "first: comments(first:1){nodes{...c reactions(first:20){nodes{content user{login}}}}}") {
		t.Fatal("the query doesn't read the first comment's reactions")
	}
	var c gqlComment
	raw := `{"databaseId":1,"author":{"login":"intern","__typename":"User"},"body":"x",` +
		`"reactions":{"nodes":[{"content":"THUMBS_UP","user":{"login":"jkjamies"}}]}}`
	if err := json.Unmarshal([]byte(raw), &c); err != nil {
		t.Fatal(err)
	}
	if got := c.comment().Reactions; len(got) != 1 || got[0] != (Reaction{"THUMBS_UP", "jkjamies"}) {
		t.Fatalf("reactions = %+v", got)
	}
}
