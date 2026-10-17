package resolve

import (
	"context"
	"errors"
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
	  {"__typename":"CheckRun","name":"failed","status":"COMPLETED","conclusion":"FAILURE","title":"","summary":"1 failed"},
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
	if c := checks[3]; c.Summary != "1 failed" {
		t.Errorf("a check run with no title: %+v", c)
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
	// nothing back; nor does the review bot's own, nor one that failed.
	pr.Checks = []Check{{Name: " E2E ", State: CheckRunning}, {Name: "CodeRabbit", State: CheckRunning, By: "coderabbitai[bot]"},
		{Name: "lint", State: CheckFailed}}
	p = policyAt(10)
	p.IgnoreChecks = []string{"e2e"}
	if d := Decide(pr, p); !d.Promote || strings.Contains(d.Note, "hadn't finished") {
		t.Fatalf("Decide() = %+v", d)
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
