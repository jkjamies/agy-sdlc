package resolve

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// failingGraphQL answers every query with err.
type failingGraphQL struct{ err error }

func (f failingGraphQL) GraphQL(context.Context, string, map[string]any, any) error { return f.err }

func TestChecksAreReadAsTheirStates(t *testing.T) {
	t.Parallel()
	data := `{"repository":{"object":{"statusCheckRollup":{"contexts":{"totalCount":12,"nodes":[
	  {"__typename":"CheckRun","name":"queued","status":"QUEUED","conclusion":null,"checkSuite":{"app":{"slug":"github-actions"}}},
	  {"__typename":"CheckRun","name":"in progress","status":"IN_PROGRESS","checkSuite":null},
	  {"__typename":"CheckRun","name":"passed","status":"COMPLETED","conclusion":"SUCCESS","title":"All good","summary":"12 tests",
	   "detailsUrl":"https://github.com/o/r/runs/1","checkSuite":{"app":{"slug":"github-actions"}}},
	  {"__typename":"CheckRun","name":"failed","status":"COMPLETED","conclusion":"FAILURE","title":"","summary":"1 failed","text":"  detailed failure\nline 2  ","annotations":{"nodes":[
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
	// The lines its errors point at, its annotations, follow its summary, and
	// standard CheckRun.text is preserved cleanly alongside it.
	if c := checks[3]; c.Summary != "1 failed\nfailure a.go:3: want hello\nfailure .github: Process completed with exit code 1." || c.Text != "detailed failure\nline 2" {
		t.Errorf("a check run with no title, annotations, and text: %+v", c)
	}
	if !strings.Contains(checksQuery, "text") {
		t.Errorf("checksQuery missing CheckRun.text: %s", checksQuery)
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
	t.Parallel()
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

func TestADraftAndReadyPRWaitForTheirChecksAWhile(t *testing.T) {
	t.Parallel()
	// Draft phase waits for checks before Step 1 MarkReady (never asking CodeRabbit).
	draft := draftPR(reviewed)
	draft.Checks = []Check{{Name: "test", State: CheckDone}, {Name: "e2e", State: CheckRunning}}
	policyAt := func(minute int) Policy {
		p := draftPolicy(minute)
		p.AskReview, p.AskMarker = true, "<!-- agy-sdlc:review-asked "+reviewed+" -->"
		p.CheckGrace = time.Hour
		return p
	}
	if d := Decide(draft, policyAt(10)); d.MarkReady || d.Ask || d.Reason != "waiting for its checks on 76726c5 to finish: e2e" {
		t.Fatalf("Decide(draft, 10m) = %+v; e2e still runs", d)
	}
	if d := Decide(draft, policyAt(61)); !d.MarkReady || d.Ask || d.Reason != "check wait expired after 60 minutes on 76726c5 (still running: e2e); marking ready for review" {
		t.Fatalf("Decide(draft, 61m) = %+v; want MarkReady with expired check wait reason", d)
	}
	// A check the repo config ignores, by its name in any case, holds nothing
	// back; nor does the review bot's own.
	draft.Checks = []Check{{Name: " E2E ", State: CheckRunning}, {Name: "CodeRabbit", State: CheckRunning, By: "coderabbitai[bot]"}}
	pIgn := policyAt(10)
	pIgn.IgnoreChecks = []string{"e2e"}
	if d := Decide(draft, pIgn); !d.MarkReady || d.Ask || d.Reason != "checks settled on 76726c5; marking ready for review" {
		t.Fatalf("Decide(draft ignored check) = %+v", d)
	}

	// Ready phase waits for checks from max(HeadSeen, ReadyAt) before Step 2 HandOffReview.
	ready := readyPR(reviewed)
	ready.Comments = []Comment{byCodeRabbit(recentReview(reviewed), 1)}
	ready.Checks = []Check{{Name: "test", State: CheckDone}, {Name: "e2e", State: CheckRunning}}
	if d := Decide(ready, policyAt(10)); d.HandOffReview || d.Reason != "waiting for its checks on 76726c5 to finish: e2e" {
		t.Fatalf("Decide(ready, 10m) = %+v; CodeRabbit is done, and e2e still runs", d)
	}
	// Past its wait, from when the head was first seen, it hands off, and says so.
	if d := Decide(ready, policyAt(61)); !d.HandOffReview || !strings.HasSuffix(d.Note, " Checks still running after 60 minutes: e2e.") {
		t.Fatalf("Decide(ready, 61m) = %+v", d)
	}
	// When ReadyAt is later than HeadSeen, CheckGrace counts from ReadyAt.
	pReadyLater := policyAt(61)
	pReadyLater.ReadyAt = at(50)
	if d := Decide(ready, pReadyLater); d.HandOffReview || d.Reason != "waiting for its checks on 76726c5 to finish: e2e" {
		t.Fatalf("Decide(ready, ReadyAt=50m, Now=61m) = %+v; want wait from ReadyAt", d)
	}
	// With no review bot, Ready waits for its checks all the same.
	p := policyAt(10)
	p.ReviewBot, p.AskReview = "", false
	if d := Decide(ready, p); d.HandOffReview {
		t.Fatalf("Decide(ready, no review bot) = %+v", d)
	}
	ready.Checks = []Check{{Name: " E2E ", State: CheckRunning}, {Name: "CodeRabbit", State: CheckRunning, By: "coderabbitai[bot]"}}
	p = policyAt(10)
	p.IgnoreChecks = []string{"e2e"}
	if d := Decide(ready, p); !d.HandOffReview || strings.Contains(d.Note, "Checks still running") {
		t.Fatalf("Decide(ready, ignored check) = %+v", d)
	}
}

func TestAFailingCheckStartsARound(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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

type fakeStatusErr struct {
	code int
	msg  string
}

func (e fakeStatusErr) Error() string   { return e.msg }
func (e fakeStatusErr) HTTPStatus() int { return e.code }

type fakeJobLogsAPI struct {
	data  string
	logs  map[int64]string
	errs  map[int64]error
	onLog func(ctx context.Context, jobID int64) (string, error)
	calls []int64
}

func (f *fakeJobLogsAPI) GraphQL(ctx context.Context, q string, vars map[string]any, out any) error {
	return fakeGraphQL{f.data}.GraphQL(ctx, q, vars, out)
}

func (f *fakeJobLogsAPI) JobLogTail(ctx context.Context, _, _ string, jobID int64, _ int) (string, error) {
	f.calls = append(f.calls, jobID)
	if f.onLog != nil {
		return f.onLog(ctx, jobID)
	}
	if err := f.errs[jobID]; err != nil {
		return "", err
	}
	return f.logs[jobID], nil
}

func TestFetchChecksHydratesFailedActionsJobLogs(t *testing.T) {
	t.Parallel()
	fakeTok := "ghp_" + strings.Repeat("a1B2", 9)
	data := `{"repository":{"object":{"statusCheckRollup":{"contexts":{"totalCount":9,"nodes":[
	  {"__typename":"CheckRun","name":"ci-empty","status":"COMPLETED","conclusion":"FAILURE","summary":"failed",
	   "detailsUrl":"https://github.com/O/R/actions/runs/100/job/1001?check_suite_focus=true"},
	  {"__typename":"CheckRun","name":"ci-generic","status":"COMPLETED","conclusion":"FAILURE","text":"failure .github: Process completed with exit code 2",
	   "detailsUrl":"https://github.com/o/r/actions/runs/100/job/1002"},
	  {"__typename":"CheckRun","name":"ci-detailed","status":"COMPLETED","conclusion":"FAILURE","text":"FAIL TestExisting: real output",
	   "detailsUrl":"https://github.com/o/r/actions/runs/100/job/1003"},
	  {"__typename":"CheckRun","name":"ci-passed","status":"COMPLETED","conclusion":"SUCCESS",
	   "detailsUrl":"https://github.com/o/r/actions/runs/100/job/1004"},
	  {"__typename":"CheckRun","name":"ci-other-repo","status":"COMPLETED","conclusion":"FAILURE",
	   "detailsUrl":"https://github.com/other/r/actions/runs/100/job/1005"},
	  {"__typename":"CheckRun","name":"ci-non-actions","status":"COMPLETED","conclusion":"FAILURE",
	   "detailsUrl":"https://ci.example/jobs/1006"},
	  {"__typename":"CheckRun","name":"ci-not-found","status":"COMPLETED","conclusion":"FAILURE","summary":"fallback summary",
	   "detailsUrl":"https://github.com/o/r/actions/runs/100/job/1007"},
	  {"__typename":"CheckRun","name":"ci-secret","status":"COMPLETED","conclusion":"FAILURE",
	   "detailsUrl":"https://github.com/o/r/actions/runs/100/job/1008"},
	  {"__typename":"CheckRun","name":"ci-legacy-run","status":"COMPLETED","conclusion":"FAILURE","summary":"legacy summary",
	   "detailsUrl":"https://github.com/o/r/actions/runs/100"}
	]}}}}}`
	api := &fakeJobLogsAPI{
		data: data,
		logs: map[int64]string{
			1001: "  FAIL: TestOne\nexit status 1  ",
			1002: "FAIL: TestTwo",
			1008: "leaked " + fakeTok,
		},
		errs: map[int64]error{
			1007: fakeStatusErr{code: 404, msg: "not found"},
		},
	}
	checks, err := FetchChecks(context.Background(), api, "o", "r", 7, "abc")
	if err != nil {
		t.Fatalf("FetchChecks() = %v", err)
	}
	if len(api.calls) != 0 {
		t.Fatalf("FetchChecks called JobLogTail %v; expected lazy hydration via HydrateCheckLogs", api.calls)
	}
	if err := HydrateCheckLogs(context.Background(), api, "o", "r", checks); err != nil {
		t.Fatalf("HydrateCheckLogs() = %v", err)
	}
	if len(api.calls) != 4 || api.calls[0] != 1001 || api.calls[1] != 1002 || api.calls[2] != 1007 || api.calls[3] != 1008 {
		t.Fatalf("JobLogTail calls = %v, want [1001 1002 1007 1008]", api.calls)
	}
	if checks[0].Text != "FAIL: TestOne\nexit status 1" {
		t.Errorf("ci-empty Text = %q", checks[0].Text)
	}
	if checks[1].Text != "FAIL: TestTwo" {
		t.Errorf("ci-generic Text = %q", checks[1].Text)
	}
	if checks[2].Text != "FAIL TestExisting: real output" {
		t.Errorf("ci-detailed Text = %q", checks[2].Text)
	}
	if checks[6].Text != "" || checks[6].Summary != "fallback summary" {
		t.Errorf("ci-not-found = %+v; want graceful fallback to Summary", checks[6])
	}
	if checks[7].Text != "[credential withheld: GitHub token]" || strings.Contains(checks[7].Text, "ghp_") {
		t.Errorf("ci-secret Text = %q; want scrubbed placeholder", checks[7].Text)
	}
	if checks[8].Text != "" || checks[8].Summary != "legacy summary" {
		t.Errorf("ci-legacy-run = %+v; want no job log request for legacy /runs/<id> URL", checks[8])
	}

	// 403 stops further job log requests and falls back cleanly.
	twoJobs := `{"repository":{"object":{"statusCheckRollup":{"contexts":{"totalCount":2,"nodes":[
	  {"__typename":"CheckRun","name":"a","status":"COMPLETED","conclusion":"FAILURE","summary":"s1","detailsUrl":"https://github.com/o/r/actions/runs/1/job/11"},
	  {"__typename":"CheckRun","name":"b","status":"COMPLETED","conclusion":"FAILURE","summary":"s2","detailsUrl":"https://github.com/o/r/actions/runs/1/job/12"}
	]}}}}}`
	forbidAPI := &fakeJobLogsAPI{data: twoJobs, errs: map[int64]error{11: fakeStatusErr{code: 403, msg: "forbidden"}}}
	gotForbid, err := FetchChecks(context.Background(), forbidAPI, "o", "r", 7, "abc")
	if err != nil {
		t.Fatalf("FetchChecks(403) = %v", err)
	}
	if err := HydrateCheckLogs(context.Background(), forbidAPI, "o", "r", gotForbid); err != nil || len(forbidAPI.calls) != 1 || gotForbid[0].Summary != "s1" || gotForbid[0].Text != "" {
		t.Fatalf("HydrateCheckLogs(403) = %+v, calls=%v, err=%v", gotForbid, forbidAPI.calls, err)
	}

	// A per-request HTTP client timeout while the parent context is still active
	// falls back to Summary and continues hydrating subsequent jobs.
	timeoutAPI := &fakeJobLogsAPI{
		data: twoJobs,
		errs: map[int64]error{11: fmt.Errorf("client timeout: %w", context.DeadlineExceeded)},
		logs: map[int64]string{12: "FAIL: TestSecond"},
	}
	gotTimeout, err := FetchChecks(context.Background(), timeoutAPI, "o", "r", 7, "abc")
	if err != nil {
		t.Fatalf("FetchChecks(client timeout) = %v", err)
	}
	if err := HydrateCheckLogs(context.Background(), timeoutAPI, "o", "r", gotTimeout); err != nil || len(timeoutAPI.calls) != 2 || gotTimeout[0].Summary != "s1" || gotTimeout[0].Text != "" || gotTimeout[1].Text != "FAIL: TestSecond" {
		t.Fatalf("HydrateCheckLogs(client timeout) = %+v, calls=%v, err=%v", gotTimeout, timeoutAPI.calls, err)
	}

	// Parent context cancellation (both pre-canceled and in-flight) propagates instead of silently falling back.
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	cancelAPI := &fakeJobLogsAPI{data: twoJobs, errs: map[int64]error{11: context.Canceled}}
	cancelChecks := []Check{{Name: "a", State: CheckFailed, Summary: "s1", URL: "https://github.com/o/r/actions/runs/1/job/11"}}
	if err := HydrateCheckLogs(canceledCtx, cancelAPI, "o", "r", cancelChecks); !errors.Is(err, context.Canceled) {
		t.Fatalf("HydrateCheckLogs(canceled) = %v, want context.Canceled", err)
	}
	inFlightCtx, inFlightCancel := context.WithCancel(context.Background())
	defer inFlightCancel()
	inFlightAPI := &fakeJobLogsAPI{
		data: twoJobs,
		onLog: func(_ context.Context, _ int64) (string, error) {
			inFlightCancel()
			return "", context.Canceled
		},
	}
	inFlightChecks := []Check{
		{Name: "a", State: CheckFailed, Summary: "s1", URL: "https://github.com/o/r/actions/runs/1/job/11"},
		{Name: "b", State: CheckFailed, Summary: "s2", URL: "https://github.com/o/r/actions/runs/1/job/12"},
	}
	if err := HydrateCheckLogs(inFlightCtx, inFlightAPI, "o", "r", inFlightChecks); !errors.Is(err, context.Canceled) {
		t.Fatalf("HydrateCheckLogs(in-flight cancel) = %v, want context.Canceled", err)
	}

	// Exhausting the shared hydration budget stops further log fetches while preserving GraphQL checks.
	budgetChecks := []Check{
		{Name: "a", State: CheckFailed, Summary: "s1", URL: "https://github.com/o/r/actions/runs/1/job/11"},
		{Name: "b", State: CheckFailed, Summary: "s2", URL: "https://github.com/o/r/actions/runs/1/job/12"},
	}
	zeroBudgetAPI := &fakeJobLogsAPI{logs: map[int64]string{11: "FAIL: a", 12: "FAIL: b"}}
	if err := hydrateJobLogsWithBudget(context.Background(), zeroBudgetAPI, "o", "r", budgetChecks, 0); err != nil || len(zeroBudgetAPI.calls) != 0 || budgetChecks[0].Summary != "s1" || budgetChecks[1].Summary != "s2" {
		t.Fatalf("hydrateJobLogsWithBudget(zero budget) = %v, calls=%v, checks=%+v", err, zeroBudgetAPI.calls, budgetChecks)
	}
	slowBudgetAPI := &fakeJobLogsAPI{
		onLog: func(ctx context.Context, jobID int64) (string, error) {
			if jobID == 11 {
				<-ctx.Done()
				return "", ctx.Err()
			}
			return "FAIL: b", nil
		},
	}
	synctest.Test(t, func(t *testing.T) {
		if err := hydrateJobLogsWithBudget(context.Background(), slowBudgetAPI, "o", "r", budgetChecks, 5*time.Millisecond); err != nil || len(slowBudgetAPI.calls) != 1 || slowBudgetAPI.calls[0] != 11 || budgetChecks[0].Summary != "s1" || budgetChecks[1].Text != "" {
			t.Fatalf("hydrateJobLogsWithBudget(in-flight budget) = %v, calls=%v, checks=%+v", err, slowBudgetAPI.calls, budgetChecks)
		}
	})

	// At most maxChecksARound failed Actions jobs are fetched per HydrateCheckLogs call.
	var manyNodes []string
	manyLogs := map[int64]string{}
	for i := range maxChecksARound + 2 {
		id := int64(2000 + i)
		manyNodes = append(manyNodes, fmt.Sprintf(`{"__typename":"CheckRun","name":"j%d","status":"COMPLETED","conclusion":"FAILURE","detailsUrl":"https://github.com/o/r/actions/runs/1/job/%d"}`, i, id))
		manyLogs[id] = fmt.Sprintf("log-%d", i)
	}
	manyData := `{"repository":{"object":{"statusCheckRollup":{"contexts":{"totalCount":12,"nodes":[` + strings.Join(manyNodes, ",") + `]}}}}}`
	manyAPI := &fakeJobLogsAPI{data: manyData, logs: manyLogs}
	gotMany, err := FetchChecks(context.Background(), manyAPI, "o", "r", 7, "abc")
	if err != nil || len(manyAPI.calls) != 0 {
		t.Fatalf("FetchChecks(capped jobs) calls=%d, err=%v", len(manyAPI.calls), err)
	}
	if err := HydrateCheckLogs(context.Background(), manyAPI, "o", "r", gotMany); err != nil || len(manyAPI.calls) != maxChecksARound || gotMany[maxChecksARound-1].Text != "log-9" || gotMany[maxChecksARound].Text != "" {
		t.Fatalf("HydrateCheckLogs(capped jobs) calls=%d, err=%v", len(manyAPI.calls), err)
	}
	if err := HydrateCheckLogs(context.Background(), fakeGraphQL{}, "o", "r", budgetChecks); err != nil {
		t.Fatalf("HydrateCheckLogs(no JobLogs) = %v, want nil", err)
	}
}

func TestChecksAnsweredMatchesUneditedAgentHeaderMarkers(t *testing.T) {
	t.Parallel()
	const agentMark = "<!-- agy-sdlc:agent -->"
	ts := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	mk := func(name string) string {
		if name == "" {
			return ""
		}
		return "<!-- agy-sdlc:check-" + name + " -->"
	}
	policy := Policy{Owner: "jkjamies", AgentMarker: agentMark, CheckMarker: mk}
	pr := PR{
		Comments: []Comment{
			{
				Author: "other", AuthorType: "User", CreatedAt: ts, UpdatedAt: ts,
				Body: mk("foreign") + "\n" + agentMark + "\nspoofed",
			},
			{
				Author: "jkjamies", AuthorType: "User", CreatedAt: ts, UpdatedAt: ts.Add(time.Minute),
				Body: mk("edited") + "\n" + agentMark + "\nedited",
			},
			{
				Author: "jkjamies", AuthorType: "User", CreatedAt: ts, UpdatedAt: ts,
				Body: agentMark + "\nquoted " + mk("after"),
			},
			{
				Author: "jkjamies", AuthorType: "User", CreatedAt: ts, UpdatedAt: ts,
				Body: mk("go") + "\n" + mk("lint") + "\n" + agentMark + "\nanswered",
			},
		},
	}

	if ChecksAnswered(pr, policy, nil) {
		t.Error("ChecksAnswered(empty) = true, want false")
	}
	if ChecksAnswered(pr, Policy{Owner: "jkjamies", AgentMarker: agentMark}, []string{"go"}) {
		t.Error("ChecksAnswered(nil CheckMarker) = true, want false")
	}
	if ChecksAnswered(pr, policy, []string{""}) {
		t.Error("ChecksAnswered(empty marker) = true, want false")
	}
	if !ChecksAnswered(pr, policy, []string{"go", "lint"}) {
		t.Error("ChecksAnswered(go, lint) = false, want true")
	}
	for _, bad := range [][]string{{"go", "missing"}, {"foreign"}, {"edited"}, {"after"}} {
		if ChecksAnswered(pr, policy, bad) {
			t.Errorf("ChecksAnswered(%v) = true, want false", bad)
		}
	}
}
