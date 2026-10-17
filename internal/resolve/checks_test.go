package resolve

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

// failingGraphQL answers every query with err.
type failingGraphQL struct{ err error }

func (f failingGraphQL) GraphQL(context.Context, string, map[string]any, any) error { return f.err }

func TestChecksAreReadAsTheirStates(t *testing.T) {
	data := `{"repository":{"object":{"statusCheckRollup":{"contexts":{"totalCount":12,"nodes":[
	  {"__typename":"CheckRun","name":"queued","status":"QUEUED","conclusion":null,"checkSuite":{"app":{"slug":"github-actions"}}},
	  {"__typename":"CheckRun","name":"in progress","status":"IN_PROGRESS","checkSuite":null},
	  {"__typename":"CheckRun","name":"passed","status":"COMPLETED","conclusion":"SUCCESS","title":"All good","summary":"12 tests",
	   "detailsUrl":"https://github.com/o/r/runs/1","checkSuite":{"app":{"slug":"github-actions"}}},
	  {"__typename":"CheckRun","name":"failed","status":"COMPLETED","conclusion":"FAILURE","title":"","summary":"1 failed","annotations":{"nodes":[
	    {"path":"a.go","message":"want hello","annotationLevel":"FAILURE","location":{"start":{"line":3}}},
	    {"path":".github","message":"Process completed with exit code 1.","annotationLevel":"FAILURE","location":{"start":{"line":0}}}]}},
	  {"__typename":"CheckRun","name":"timed out","status":"COMPLETED","conclusion":"TIMED_OUT"},
	  {"__typename":"CheckRun","name":"wants an action","status":"COMPLETED","conclusion":"ACTION_REQUIRED"},
	  {"__typename":"CheckRun","name":"didn't start","status":"COMPLETED","conclusion":"STARTUP_FAILURE"},
	  {"__typename":"CheckRun","name":"cancelled","status":"COMPLETED","conclusion":"CANCELLED"},
	  {"__typename":"CheckRun","name":"skipped","status":"COMPLETED","conclusion":"SKIPPED"},
	  {"__typename":"StatusContext","context":"ci/passed","state":"SUCCESS","description":"Build passed","targetUrl":"https://ci.example/1","creator":{"login":"ci-bot"}},
	  {"__typename":"StatusContext","context":"ci/error","state":"ERROR","creator":null},
	  {"__typename":"StatusContext","context":"ci/expected","state":"EXPECTED"}
	]}}}}}`
	checks, err := FetchChecks(context.Background(), fakeGraphQL{data}, "o", "r", 7, "abc")
	if err != nil || len(checks) != 12 {
		t.Fatalf("FetchChecks() = %+v, %v", checks, err)
	}
	want := map[string]string{"queued": CheckRunning, "in progress": CheckRunning, "passed": CheckDone, "failed": CheckFailed,
		"timed out": CheckFailed, "wants an action": CheckFailed, "didn't start": CheckFailed, "cancelled": CheckDone, "skipped": CheckDone,
		"ci/passed": CheckDone, "ci/error": CheckFailed, "ci/expected": CheckRunning}
	for _, c := range checks {
		if c.State != want[c.Name] {
			t.Errorf("%s: state %q, want %q", c.Name, c.State, want[c.Name])
		}
	}
	// What each says of itself, where its details are, and who reports it.
	if c := checks[2]; c.Summary != "All good\n12 tests" || c.URL != "https://github.com/o/r/runs/1" || c.By != "github-actions" {
		t.Errorf("a check run: %+v", c)
	}
	// The lines its errors point at, its annotations, follow its summary.
	if c := checks[3]; c.Summary != "1 failed\nfailure a.go:3: want hello\nfailure .github: Process completed with exit code 1." {
		t.Errorf("a check run with no title, and annotations: %q", c.Summary)
	}
	// Only its first annotations: the rest say less.
	var many []string
	for i := range maxAnnotations + 2 {
		many = append(many, fmt.Sprintf(`{"path":"a.go","message":"m%d","annotationLevel":"WARNING","location":{"start":{"line":%d}}}`, i, i+1))
	}
	more := `{"repository":{"object":{"statusCheckRollup":{"contexts":{"totalCount":1,"nodes":[{"__typename":"CheckRun","name":"x","status":"COMPLETED",` +
		`"conclusion":"FAILURE","annotations":{"nodes":[` + strings.Join(many, ",") + `]}}]}}}}}`
	capped, err := FetchChecks(context.Background(), fakeGraphQL{more}, "o", "r", 7, "abc")
	if err != nil || len(capped) != 1 || strings.Count(capped[0].Summary, "\n") != maxAnnotations-1 {
		t.Errorf("a check run with %d annotations: %+v, %v", len(many), capped, err)
	}
	if c := checks[9]; c.Summary != "Build passed" || c.URL != "https://ci.example/1" || c.By != "ci-bot" {
		t.Errorf("a status: %+v", c)
	}
}

func TestChecksAreReadOfTheHeadAloneAndWhole(t *testing.T) {
	rollup := func(contexts string) string {
		return `{"repository":{"object":{"statusCheckRollup":` + contexts + `}}}`
	}
	ctx := context.Background()
	// A head with no checks at all.
	if checks, err := FetchChecks(ctx, fakeGraphQL{rollup("null")}, "o", "r", 7, "abc"); err != nil || checks != nil {
		t.Errorf("no checks: %+v, %v", checks, err)
	}
	// More checks than are read: decided as if none were.
	more := rollup(`{"contexts":{"totalCount":101,"nodes":[{"__typename":"CheckRun","name":"a","status":"QUEUED"}]}}`)
	if _, err := FetchChecks(ctx, fakeGraphQL{more}, "o", "r", 7, "abc"); !errors.Is(err, ErrChecksUnread) {
		t.Errorf("more checks than are read: %v", err)
	}
	// A head that isn't there fails the pass, which reads it again.
	_, err := FetchChecks(ctx, fakeGraphQL{`{"repository":{"object":null}}`}, "o", "r", 7, reviewed)
	if err == nil || errors.Is(err, ErrChecksUnread) || !strings.Contains(err.Error(), "head 76726c5 isn't there") {
		t.Errorf("a head that isn't there: %v", err)
	}
	refused := errors.New("GraphQL: Resource not accessible by integration")
	if _, err := FetchChecks(ctx, failingGraphQL{refused}, "o", "r", 7, "abc"); !errors.Is(err, refused) {
		t.Errorf("a refusal: %v; the caller tells one from a failure", err)
	}
}

func TestADraftWaitsForItsChecksAWhile(t *testing.T) {
	pr := draftPR(reviewed)
	pr.Comments = []Comment{byCodeRabbit(recentReview(reviewed), 1)}
	pr.Checks = []Check{{Name: "test", State: CheckDone}, {Name: "e2e", State: CheckRunning}}
	policyAt := func(minute int) Policy {
		p := draftPolicy(minute)
		p.CheckGrace = time.Hour
		return p
	}
	if d := Decide(pr, policyAt(10)); d.Promote || d.Reason != "waiting for its checks on 76726c5 to finish: e2e" {
		t.Fatalf("Decide() = %+v; CodeRabbit is done, and e2e still runs", d)
	}
	// Past its wait, from when the head was first seen, it goes ready, and
	// says so.
	if d := Decide(pr, policyAt(61)); !d.Promote || !strings.HasSuffix(d.Note, " Checks still running after 60 minutes: e2e.") {
		t.Fatalf("Decide() = %+v", d)
	}
	// With no review bot, it waits for its checks all the same.
	p := policyAt(10)
	p.ReviewBot = ""
	if d := Decide(pr, p); d.Promote {
		t.Fatalf("Decide() = %+v, with no review bot", d)
	}
	// A check the repo config ignores, by its name in any case, holds
	// nothing back; nor does the review bot's own.
	pr.Checks = []Check{{Name: " E2E ", State: CheckRunning}, {Name: "CodeRabbit", State: CheckRunning, By: "coderabbitai[bot]"}}
	p = policyAt(10)
	p.IgnoreChecks = []string{"e2e"}
	if d := Decide(pr, p); !d.Promote || strings.Contains(d.Note, "hadn't finished") {
		t.Fatalf("Decide() = %+v", d)
	}
}

func TestAFailingCheckStartsARound(t *testing.T) {
	pr := basePR()
	pr.Threads = nil
	pr.Checks = []Check{{Name: "test", State: CheckDone}, {Name: "e2e", State: CheckFailed, Summary: "1 failed"}, {Name: "lint", State: CheckRunning}}
	d := Decide(pr, policy)
	if !d.Act || len(d.Threads) != 0 || len(d.Checks) != 1 || d.Checks[0].Summary != "1 failed" || d.Reason != "failing checks: e2e" || d.Round != 1 {
		t.Fatalf("Decide() = %+v", d)
	}
	// With threads, in the same round.
	withThreads := basePR()
	withThreads.Checks = pr.Checks
	if d := Decide(withThreads, policy); !d.Act || len(d.Threads) != 1 || len(d.Checks) != 1 || d.Reason != "1 unanswered threads, and failing checks: e2e" {
		t.Fatalf("Decide() = %+v", d)
	}
	// Answered on this head, by the publisher's record or by the agent's
	// tagged comment, it isn't taken up again.
	p := policy
	p.AnsweredChecks = []string{"E2E"}
	if d := Decide(pr, p); d.Act {
		t.Errorf("Decide() of a check answered on the head = %+v", d)
	}
	p = policy
	p.CheckMarker = func(name string) string { return "<!-- check " + name + " -->" }
	pr.Comments = []Comment{agentSays(20, "<!-- check e2e -->\nNot this change's doing.")}
	if d := Decide(pr, p); d.Act {
		t.Errorf("Decide() of a check the agent's comment answered = %+v", d)
	}
	// Anyone can type the marker: someone else's comment answers nothing.
	pr.Comments = []Comment{{Author: "someone-else", AuthorType: "User", Body: "<!-- check e2e -->\n" + agentMark, CreatedAt: at(21)}}
	if d := Decide(pr, p); !d.Act {
		t.Errorf("Decide() with someone else's marker = %+v", d)
	}
	// Ignored, or the review bot's own, it counts for nothing.
	p = policy
	p.IgnoreChecks, p.ReviewBot = []string{"e2e"}, CodeRabbit
	pr.Checks = append(pr.Checks, Check{Name: "CodeRabbit", State: CheckFailed, By: "coderabbitai"})
	if d := Decide(pr, p); d.Act {
		t.Errorf("Decide() of an ignored check and CodeRabbit's = %+v", d)
	}
	// A round takes up so many at most, and the rest wait.
	pr.Checks = nil
	for i := range maxChecksARound + 5 {
		pr.Checks = append(pr.Checks, Check{Name: fmt.Sprintf("job %d", i), State: CheckFailed})
	}
	if d := Decide(pr, policy); !d.Act || len(d.Checks) != maxChecksARound {
		t.Errorf("Decide() of %d failing checks took up %d", len(pr.Checks), len(d.Checks))
	}
	// At the cap, the pull request goes to a person, as for threads.
	pr.Commits = []Commit{round(1, 11), round(2, 12), round(3, 13)}
	if d := Decide(pr, policy); d.Act || !d.Cap {
		t.Errorf("Decide() at the cap = %+v", d)
	}
}

func TestChecksAreNamedInALine(t *testing.T) {
	named := func(names ...string) []Check {
		var checks []Check
		for _, n := range names {
			checks = append(checks, Check{Name: n})
		}
		return checks
	}
	for want, checks := range map[string][]Check{
		"":                   nil,
		"a":                  named("a"),
		"a and b":            named("a", "b"),
		"a, b and c":         named("a", "b", "c"),
		"a, b, c and 2 more": named("a", "b", "c", "d", "e"),
		// A name is put on one line.
		"two lines and a spaced?": named("two\nlines", "a  spaced?"),
	} {
		if got := checkNames(checks); got != want {
			t.Errorf("checkNames(%v) = %q, want %q", checks, got, want)
		}
	}
}
