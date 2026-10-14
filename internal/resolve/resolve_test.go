package resolve

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

const marker = "<!-- agy-sdlc:handoff -->"

var policy = Policy{Bot: "agy-sdlc-test[bot]", Reviewers: []string{"jkjamies", "coderabbitai[bot]"}, FollowUps: []string{"jkjamies"},
	Owner: "jkjamies", MaxRounds: 3, CapLabel: "needs-human", BranchPrefix: "agy/", HandoffMarker: marker}

func at(min int) time.Time { return time.Date(2026, 10, 13, 12, min, 0, 0, time.UTC) }

func comment(id int64, author, body string) Comment {
	return Comment{DatabaseID: id, Author: author, Body: body, CreatedAt: at(int(id))}
}

func thread(comments ...Comment) Thread {
	return Thread{ID: "T", Path: "a.ts", Line: 3, Comments: comments}
}

func basePR() PR {
	// GraphQL reports the App's bot without the [bot] suffix.
	return PR{Number: 7, State: "OPEN", Author: "agy-sdlc-test", HeadRef: "agy/KW-1",
		Reviews: []Review{{Author: "jkjamies", State: "CHANGES_REQUESTED", SubmittedAt: at(10)}},
		Threads: []Thread{thread(comment(1, "jkjamies", "rename this"))}}
}

func round(n, min int) Commit {
	return Commit{SHA: "s", Message: "KW-1: address review\n\nAgy-Task: KW-1\n" + RoundTrailer + " " + string(rune('0'+n)), AuthoredAt: at(min)}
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
		thread(comment(4, "jkjamies", "rename"), comment(5, "agy-sdlc-test", "Fixed in abc."), comment(6, "teammate", "+1")),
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
	pr.Threads = []Thread{thread(comment(1, "jkjamies", "rename this"), comment(2, "agy-sdlc-test[bot]", "Fixed in abc."))}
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
	pr.Threads = []Thread{thread(comment(1, "coderabbitai", "null check"), comment(2, "agy-sdlc-test", "Fixed in abc."),
		comment(3, "coderabbitai", "Thanks for the fix! The null check looks right now."))}
	if d := Decide(pr, policy); d.Act || d.Cap {
		t.Fatalf("Decide() = %+v", d)
	}
}

func TestLeavesOtherPullRequestsAlone(t *testing.T) {
	cases := map[string]func(*PR){
		"opened by a person": func(p *PR) { p.Author = "jkjamies" },
		"from a fork":        func(p *PR) { p.CrossRepo = true },
		"not an agy branch":  func(p *PR) { p.HeadRef = "feature/x" },
		"closed":             func(p *PR) { p.State = "MERGED" },
		"already capped":     func(p *PR) { p.Labels, p.CapLabeledAt = []string{"Needs-Human"}, at(20) },
		"nothing to fix":     func(p *PR) { p.Threads = nil },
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
	pr.Comments = []Comment{{Author: "agy-sdlc-test", Body: marker + "\nThe agent stopped", CreatedAt: at(14)}}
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
	  "baseRefName":"main","author":{"login":"agy-sdlc-test"},"labels":{"nodes":[{"name":"needs-human"}]},
	  "timelineItems":{"nodes":[{"createdAt":"2026-10-13T12:05:00Z","label":{"name":"needs-human"}},
	                            {"createdAt":"2026-10-13T12:09:00Z","label":{"name":"other"}},{}]},
	  "reviews":{"nodes":[{"author":{"login":"coderabbitai"},"state":"COMMENTED","submittedAt":"2026-10-13T12:04:00Z","commit":{"oid":"abc"}}]},
	  "commits":{"nodes":[{"commit":{"oid":"abc","message":"m","authoredDate":"2026-10-13T12:00:00Z","committedDate":"2026-10-13T12:01:00Z"}}]},
	  "comments":{"nodes":[{"databaseId":5,"author":{"login":"agy-sdlc-test"},"body":"hi","createdAt":"2026-10-13T12:03:00Z","updatedAt":"2026-10-13T12:06:00Z"}]},
	  "reviewThreads":{"totalCount":1,"nodes":[{"id":"T1","isResolved":false,"path":"a.ts","line":null,"originalLine":9,
	    "first":{"nodes":[{"databaseId":1,"author":{"login":"jkjamies"},"body":"a","createdAt":"2026-10-13T12:01:00Z"}]},
	    "recent":{"nodes":[{"databaseId":1,"author":{"login":"jkjamies"},"body":"a","createdAt":"2026-10-13T12:01:00Z"},
	                       {"databaseId":2,"author":{"login":"agy-sdlc-test"},"body":"b","createdAt":"2026-10-13T12:02:00Z"}]}}]}}}}`
	pr, err := Fetch(context.Background(), fakeGraphQL{data}, "o", "r", 7, "needs-human")
	if err != nil {
		t.Fatal(err)
	}
	if !pr.CapLabeledAt.Equal(at(5)) || pr.ThreadsTruncated || len(pr.Comments) != 1 || !pr.Commits[0].AuthoredAt.Equal(at(0)) {
		t.Fatalf("Fetch() = %+v", pr)
	}
	// What a draft's decision reads: its ID and state, what each review was
	// of, when the head was committed, and when a comment was last edited.
	if pr.ID != "PR_kw" || !pr.IsDraft || pr.Reviews[0].Commit != "abc" || !pr.Commits[0].CommittedAt.Equal(at(1)) || !pr.Comments[0].UpdatedAt.Equal(at(6)) {
		t.Fatalf("Fetch() = %+v", pr)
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

// draftPR is a draft with nothing to fix, its head pushed at minute 0.
func draftPR() PR {
	pr := basePR()
	pr.IsDraft, pr.ID, pr.HeadSHA = true, "PR_node", "abcdef1234567890"
	pr.Reviews, pr.Threads = nil, nil
	pr.Commits = []Commit{{SHA: pr.HeadSHA, Message: "KW-1: add lastmod", CommittedAt: at(0)}}
	return pr
}

func draftPolicy(nowMin int) Policy {
	p := policy
	p.ReviewBot, p.Grace, p.Now = "coderabbitai[bot]", 30*time.Minute, at(nowMin)
	return p
}

func summary(updated int, marks ...string) Comment {
	body := "<!-- This is an auto-generated comment: summarize by coderabbit.ai -->\n"
	for _, m := range marks {
		body += "<!-- This is an auto-generated comment: " + m + " by coderabbit.ai -->\n"
	}
	return Comment{DatabaseID: 99, Author: "coderabbitai", Body: body + "Walkthrough…", CreatedAt: at(0), UpdatedAt: at(updated)}
}

func TestADraftWaitsForCodeRabbitThenGoesReady(t *testing.T) {
	pr := draftPR()
	// Nothing from CodeRabbit yet: wait.
	if d := Decide(pr, draftPolicy(5)); d.Promote || d.Act || !strings.Contains(d.Reason, "waiting") {
		t.Fatalf("Decide() = %+v; a draft waits for CodeRabbit's review", d)
	}
	// A summary from before this head was pushed is about an older one.
	pr.Comments = []Comment{summary(-5)}
	if d := Decide(pr, draftPolicy(5)); d.Promote {
		t.Fatalf("Decide() = %+v; an old summary must not promote a new head", d)
	}
	// Its review of the head, with nothing to fix: ready.
	pr.Comments = []Comment{summary(3)}
	if d := Decide(pr, draftPolicy(5)); !d.Promote || !strings.Contains(d.Note, "is clean") {
		t.Fatalf("Decide() = %+v; a clean review promotes the draft", d)
	}
	// A paid plan's review of the head counts as well.
	pr.Comments = nil
	pr.Reviews = []Review{{Author: "coderabbitai", State: "COMMENTED", SubmittedAt: at(4), Commit: pr.HeadSHA}}
	if d := Decide(pr, draftPolicy(5)); !d.Promote {
		t.Fatalf("Decide() = %+v; a review of the head promotes the draft", d)
	}
}

func TestADraftWithCodeRabbitsThreadsGetsAFixRound(t *testing.T) {
	pr := draftPR()
	pr.Comments = []Comment{summary(3)}
	pr.Threads = []Thread{thread(comment(1, "coderabbitai", "null check"))}
	if d := Decide(pr, draftPolicy(5)); !d.Act || d.Promote {
		t.Fatalf("Decide() = %+v; threads to fix come before going ready", d)
	}
}

func TestADraftGoesReadyWhenNoReviewIsComing(t *testing.T) {
	for name, c := range map[string]struct {
		pr   func(PR) PR
		now  int
		want string
	}{
		"skipped":               {func(pr PR) PR { pr.Comments = []Comment{summary(1, "skip review")}; return pr }, 2, "skipped"},
		"rate limited":          {func(pr PR) PR { pr.Comments = []Comment{summary(1, "rate limited")}; return pr }, 2, "rate-limited"},
		"nothing in 30 minutes": {func(pr PR) PR { return pr }, 31, "hasn't reviewed"},
	} {
		d := Decide(c.pr(draftPR()), draftPolicy(c.now))
		if !d.Promote || !strings.Contains(d.Note, c.want) || !strings.Contains(d.Note+d.Reason, "") {
			t.Errorf("%s: Decide() = %+v", name, d)
		}
		if name != "nothing in 30 minutes" && !strings.Contains(d.Note, "CLI review") {
			t.Errorf("%s: the note must say the CLI review was clean: %q", name, d.Note)
		}
	}
	// Another bot's summary isn't CodeRabbit's.
	pr := draftPR()
	pr.Comments = []Comment{{Author: "someone-else", Body: summary(1, "skip review").Body, UpdatedAt: at(1)}}
	if d := Decide(pr, draftPolicy(2)); d.Promote {
		t.Fatalf("Decide() = %+v; only the review bot's summary counts", d)
	}
}

func TestADraftAtTheCapGoesReadyToItsPerson(t *testing.T) {
	pr := draftPR()
	pr.Threads = []Thread{thread(comment(1, "coderabbitai", "null check"))}
	pr.Commits = append(pr.Commits, round(1, 1), round(2, 2), round(3, 3))
	d := Decide(pr, draftPolicy(5))
	if !d.Cap || !d.Promote {
		t.Fatalf("Decide() = %+v; a draft handed off goes ready too", d)
	}
}

func TestAReadyPullRequestIsNeverPromotedAgain(t *testing.T) {
	pr := draftPR()
	pr.IsDraft = false
	pr.Comments = []Comment{summary(3)}
	if d := Decide(pr, draftPolicy(5)); d.Promote {
		t.Fatalf("Decide() = %+v", d)
	}
}
