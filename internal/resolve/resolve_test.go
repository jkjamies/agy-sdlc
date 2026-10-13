package resolve

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

var policy = Policy{Bot: "agy-sdlc-test[bot]", Reviewers: []string{"jkjamies", "coderabbitai[bot]"}, Owner: "jkjamies",
	MaxRounds: 3, CapLabel: "needs-human", BranchPrefix: "agy/"}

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
	return Commit{SHA: "s", Message: "KW-1: address review\n\nAgy-Task: KW-1\n" + RoundTrailer + " " + string(rune('0'+n)), CommittedAt: at(min)}
}

func TestActsOnTheOwnersThread(t *testing.T) {
	d := Decide(basePR(), policy)
	if !d.Act || d.Round != 1 || len(d.Threads) != 1 || len(d.Threads[0].Pending) != 1 {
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

func TestFollowUpAfterTheAgentsReplyReopensTheThread(t *testing.T) {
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
	pr.Commits = []Commit{{Message: "KW-1: publish\n\nAgy-Task: KW-1", CommittedAt: at(5)}, round(1, 11), round(2, 12)}
	if d := Decide(pr, policy); !d.Act || d.Round != 3 {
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
	// ...but the owner's does.
	pr.Reviews = append(pr.Reviews, Review{Author: "jkjamies", State: "CHANGES_REQUESTED", SubmittedAt: at(15)})
	if d := Decide(pr, policy); !d.Act || d.Round != 1 {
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

type fakeGraphQL struct{ data string }

func (f fakeGraphQL) GraphQL(_ context.Context, _ string, _ map[string]any, out any) error {
	return json.Unmarshal([]byte(f.data), out)
}

func TestFetchMergesTheFirstAndRecentComments(t *testing.T) {
	data := `{"repository":{"pullRequest":{"number":7,"state":"OPEN","headRefName":"agy/KW-1","headRefOid":"abc",
	  "baseRefName":"main","author":{"login":"agy-sdlc-test"},"labels":{"nodes":[{"name":"needs-human"}]},
	  "timelineItems":{"nodes":[{"createdAt":"2026-10-13T12:05:00Z","label":{"name":"needs-human"}},
	                            {"createdAt":"2026-10-13T12:09:00Z","label":{"name":"other"}},{}]},
	  "reviews":{"nodes":[]},"commits":{"nodes":[{"commit":{"oid":"abc","message":"m","committedDate":"2026-10-13T12:00:00Z"}}]},
	  "reviewThreads":{"nodes":[{"id":"T1","isResolved":false,"path":"a.ts","line":null,"originalLine":9,
	    "first":{"nodes":[{"databaseId":1,"author":{"login":"jkjamies"},"body":"a","createdAt":"2026-10-13T12:01:00Z"}]},
	    "recent":{"nodes":[{"databaseId":1,"author":{"login":"jkjamies"},"body":"a","createdAt":"2026-10-13T12:01:00Z"},
	                       {"databaseId":2,"author":{"login":"agy-sdlc-test"},"body":"b","createdAt":"2026-10-13T12:02:00Z"}]}}]}}}}`
	pr, err := Fetch(context.Background(), fakeGraphQL{data}, "o", "r", 7, "needs-human")
	if err != nil {
		t.Fatal(err)
	}
	if !pr.CapLabeledAt.Equal(at(5)) {
		t.Fatalf("CapLabeledAt = %v", pr.CapLabeledAt)
	}
	if len(pr.Threads) != 1 || len(pr.Threads[0].Comments) != 2 || pr.Threads[0].Line != 9 || pr.HeadSHA != "abc" {
		t.Fatalf("Fetch() = %+v", pr)
	}
	if _, err := Fetch(context.Background(), fakeGraphQL{`{"repository":{"pullRequest":null}}`}, "o", "r", 8, "needs-human"); err == nil {
		t.Fatal("a missing pull request must be an error")
	}
}
