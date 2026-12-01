package page

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

func TestARecordShowsWhatItsLastRunLeft(t *testing.T) {
	t.Parallel()
	f := newFixture()
	rec := record("KW-1", store.Fixing, "Add a sitemap", "fixing review threads")
	rec.Task = task.Task{ID: "kodalitywasm-pr7-r2"}
	rec.Runs = []store.Run{{TaskID: "KW-1", FinishedAt: now.Add(-2 * time.Hour)}, {TaskID: "kodalitywasm-pr7-r1", FinishedAt: now.Add(-time.Hour)}}
	f.recs = []store.Record{rec}
	f.snap = queue.Snapshot{Claimed: []queue.Entry{{TaskID: "kodalitywasm-pr7-r2", Since: now}}}
	var asked []string
	left := RunLeft{Outcome: "needs_human", Reason: "<b>the checks</b> failed\u202e", Summary: "Fixed the parser.",
		Checks: []LeftCheck{{Name: "build", OK: true, Took: 12 * time.Second}, {Name: "test", Took: 41 * time.Second}},
		Failed: "test", Tail: "--- FAIL: TestParse <script>", TailAt: "/h/out/logs/round-1-test.log",
		Findings: []LeftFinding{{Severity: "major", File: "x.go", Line: 3, Title: "off by one"}},
		Patch:    "diff --git a/x b/x\n--- a/x\n+++ b/x\n@@ -1 +1 @@\n--- a removed line\n-old\n+<new>\n same\n", PatchCut: true, PatchAt: "/h/out/change.patch",
		Missing: []string{"the review's log"}}
	f.page.Left = func(id string) (RunLeft, error) {
		asked = append(asked, id)
		return left, nil
	}
	key := "/" + testKey + "/"
	if body := f.get(t, key+"record/KW-1").Body.String(); !strings.Contains(body, `href="`+key+`record/KW-1/left"`) {
		t.Errorf("the record doesn't link to what its last run left:\n%s", body)
	}
	w := f.get(t, key+"record/KW-1/left")
	body := w.Body.String()
	// The last run's, though another of its tasks runs now.
	if w.Code != http.StatusOK || len(asked) != 1 || asked[0] != "kodalitywasm-pr7-r1" {
		t.Fatalf("GET left = %d, asked for %q:\n%s", w.Code, asked, body)
	}
	for _, want := range []string{
		"kodalitywasm-pr7-r1", "its task is running again", "&lt;b&gt;the checks&lt;/b&gt; failed", "Fixed the parser.",
		`<td class="mono">build</td><td><span class="state ok">passed</span></td><td class="num">12s</td>`,
		`<td class="mono">test</td><td><span class="state fail">failed</span></td><td class="num">41s</td>`,
		"The end of test's log", "Its log is at <span class=\"mono\">/h/out/logs/round-1-test.log</span>.", "<pre>--- FAIL: TestParse &lt;script&gt;</pre>", "x.go:3", "off by one",
		// The patch, a line of each kind, its text escaped, + too: a
		// removed line that starts "--" is still one.
		"<span class=\"file\">diff --git a/x b/x\n</span>", "<span class=\"file\">--- a/x\n</span>", "<span class=\"file\">&#43;&#43;&#43; b/x\n</span>",
		"<span class=\"hunk\">@@ -1 &#43;1 @@\n</span>", "<span class=\"del\">--- a removed line\n</span>", "<span class=\"del\">-old\n</span>",
		"<span class=\"add\">&#43;&lt;new&gt;\n</span> same\n",
		"Only its start shows here", "The whole patch is at <span class=\"mono\">/h/out/change.patch</span>",
		"Not in its outputs: the review&#39;s log.",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("what the run left lacks %q", want)
		}
	}
	for _, bad := range []string{"<b>", "<script>", "<new>", "\u202e"} {
		if strings.Contains(body, bad) {
			t.Errorf("what the run left has %q, from what the worker wrote", bad)
		}
	}
	// A patch shown whole says only where it is.
	left.PatchCut = false
	left.Steps = "[+0.1s] step read_file <script>\n"
	left.StepsAt = "/h/out/logs/agent-1.steps.log"
	stepBody := f.get(t, key+"record/KW-1/left").Body.String()
	if strings.Contains(stepBody, "Only its start") || !strings.Contains(stepBody, "/h/out/change.patch") {
		t.Errorf("a whole patch:\n%s", stepBody)
	}
	for _, want := range []string{"The end of the agent's step log", "/h/out/logs/agent-1.steps.log", "<pre>[&#43;0.1s] step read_file &lt;script&gt;\n</pre>"} {
		if !strings.Contains(stepBody, want) {
			t.Errorf("agent step log view lacks %q:\n%s", want, stepBody)
		}
	}
	if strings.Contains(stepBody, "<script>") {
		t.Errorf("agent step log view leaked raw <script>:\n%s", stepBody)
	}
	// Outputs that can't be read say why.
	f.page.Left = func(string) (RunLeft, error) { return RunLeft{}, errors.New("kodalitywasm-pr7-r1 left no outputs") }
	if body := f.get(t, key+"record/KW-1/left").Body.String(); !strings.Contains(body, "can&#39;t be read: kodalitywasm-pr7-r1 left no outputs") {
		t.Errorf("outputs that can't be read:\n%s", body)
	}
}

func TestAPrunedRecordSaysItsFilesWereCleared(t *testing.T) {
	t.Parallel()
	f := newFixture()
	rec := record("KW-1", store.Merged, "Add a sitemap", "the pull request merged")
	rec.Runs, rec.Pruned = []store.Run{{TaskID: "KW-1", FinishedAt: now.Add(-20 * 24 * time.Hour)}}, true
	f.recs = []store.Record{rec}
	f.page.Left = func(string) (RunLeft, error) {
		t.Error("Left() asked of a pruned record")
		return RunLeft{}, nil
	}
	if body := f.get(t, "/"+testKey+"/record/KW-1/left").Body.String(); !strings.Contains(body, "Its files were cleared some days after it finished") {
		t.Fatalf("a pruned record's left:\n%s", body)
	}
}

func TestARecordWithNoRunHasNothingLeftToShow(t *testing.T) {
	t.Parallel()
	f := newFixture()
	f.recs = []store.Record{record("KW-1", store.Waiting, "Add a sitemap", "waits for a plan")}
	f.page.Left = func(string) (RunLeft, error) {
		t.Error("Left() asked of a record with no run")
		return RunLeft{}, nil
	}
	key := "/" + testKey + "/"
	if body := f.get(t, key+"record/KW-1").Body.String(); !strings.Contains(body, `href="`+key+`record/KW-1/left"`) || !strings.Contains(body, "Workflow &amp; progress") {
		t.Errorf("a record with no run should still link to its workflow/progress view:\n%s", body)
	}
	leftNoRun := f.get(t, key+"record/KW-1/left").Body.String()
	if !strings.Contains(leftNoRun, "It has no finished run to show yet.") || !strings.Contains(leftNoRun, `class="panel wf-panel"`) {
		t.Errorf("GET left of a record with no run:\n%s", leftNoRun)
	}
	for _, path := range []string{"record/KW-1/other", "record/KW-1/left/x", "record/KW-9/left", "record/../left"} {
		if w := f.get(t, key+path); w.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d; want 404", path, w.Code)
		}
	}
}

func TestARecordsTaskInFlightCanBeCancelled(t *testing.T) {
	t.Parallel()
	f := newFixture()
	queued := record("KW-1", store.Queued, "Add a sitemap", "handed to the worker")
	queued.Task = task.Task{ID: "KW-1", Kind: task.KindNew}
	fixing := record("KW-2", store.Fixing, "Fix it", "fix round 1")
	fixing.Task = task.Task{ID: "kodalitywasm-pr7-r1", Kind: task.KindResolve}
	published := record("KW-3", store.Published, "Done", "pushed abc")
	f.recs = []store.Record{queued, fixing, published}
	key := "/" + testKey + "/"
	for id, want := range map[string]bool{"KW-1": true, "KW-2": true, "KW-3": false} {
		body := f.get(t, key+"record/"+id).Body.String()
		if got := strings.Contains(body, `action="`+key+`cancel"`); got != want {
			t.Errorf("%s offers a cancel: %v, want %v", id, got, want)
		}
	}
	if w := f.post(t, key+"cancel", url.Values{"id": {"KW-1"}}, nil); w.Code != http.StatusSeeOther || len(f.acted) != 1 || f.acted[0] != (Action{Kind: "cancel", ID: "KW-1"}) {
		t.Fatalf("POST cancel = %d, acted %+v", w.Code, f.acted)
	}
}

func TestUsageShowsTheDaysByModelAndRepoAndAllTime(t *testing.T) {
	t.Parallel()
	f := newFixture()
	key := "/" + testKey + "/"
	if body := f.get(t, key+"usage").Body.String(); !strings.Contains(body, "No run finished in these days.") || !strings.Contains(body, "No run counted yet.") {
		t.Fatalf("usage with no runs:\n%s", body)
	}
	rec := record("KW-1", store.Merged, "Add a sitemap", "merged")
	rec.Ticket.Repo = "<b>repo</b>"
	rec.AddRun(store.Run{FinishedAt: now.Add(-time.Hour), Model: task.Model{ID: "gemini-4-argon‮"}, Rounds: 2, Reviews: 1,
		Usage: task.Usage{Input: 81723, Output: 7346, Thinking: 5872, CacheRead: 431529}, AgentSeconds: 125, CheckSeconds: 61, ReviewSeconds: 30})
	f.recs = []store.Record{rec}
	body := f.get(t, key+"usage").Body.String()
	for _, want := range []string{`aria-current="page">Usage`, "The last 7 days", "The last 30 days", "All time", "81,723", "7,346, 5,872 of it thinking",
		"431,529 (84.1%)", "2m5s", "1m1s", "30s", "gemini-4-argon<", "&lt;b&gt;repo&lt;/b&gt;"} {
		if !strings.Contains(body, want) {
			t.Errorf("usage lacks %q", want)
		}
	}
	for _, bad := range []string{"<b>repo", "‮"} {
		if strings.Contains(body, bad) {
			t.Errorf("usage has %q, from what a record said", bad)
		}
	}
	// Records that can't be read are left out, and the page says so.
	f.page.Records = func() ([]store.Record, error) { return f.recs, errors.New("kw-9.json: unexpected end of JSON input") }
	if body := f.get(t, key+"usage").Body.String(); !strings.Contains(body, "leave them out: kw-9.json") || !strings.Contains(body, "81,723") {
		t.Errorf("usage with a record unreadable:\n%s", body)
	}
}

func TestLeftAndRecordSelectLatestWorkerRunOverStageRuns(t *testing.T) {
	t.Parallel()
	f := newFixture()
	stageOnly := record("KW-10", store.Approval, "Needs approval", "plan ready")
	stageOnly.PR = 0
	stageOnly.AddRun(store.Run{Stage: "route", FinishedAt: now.Add(-3 * time.Minute), Outcome: "routed", Rounds: 1, Usage: task.Usage{Input: 100}})
	stageOnly.AddRun(store.Run{Stage: "triage", FinishedAt: now.Add(-2 * time.Minute), Outcome: "workable", Rounds: 1, Usage: task.Usage{Input: 200}})
	stageOnly.AddRun(store.Run{Stage: "plan", FinishedAt: now.Add(-time.Minute), Outcome: "planned", Rounds: 2, Usage: task.Usage{Input: 300}})

	replanned := record("KW-11", store.Waiting, "Waiting after replan", "checks failed")
	replanned.AddRun(store.Run{Stage: "triage", FinishedAt: now.Add(-4 * time.Minute), Outcome: "workable", Rounds: 1})
	replanned.AddRun(store.Run{TaskID: "KW-11-1", Stage: "run", FinishedAt: now.Add(-2 * time.Minute), Outcome: "needs_human", Rounds: 1})
	replanned.AddRun(store.Run{Stage: "plan", FinishedAt: now.Add(-time.Minute), Outcome: "planned", Rounds: 1})

	var asked []string
	f.page.Left = func(taskID string) (RunLeft, error) {
		asked = append(asked, taskID)
		return RunLeft{TaskID: taskID, Outcome: "needs_human", Reason: "check failed"}, nil
	}
	f.recs = []store.Record{stageOnly, replanned}
	key := "/" + testKey + "/"

	// Stage-only record has no worker run: still links to /left for its workflow diagram, while /left avoids calling p.Left("").
	recBody := f.get(t, key+"record/KW-10").Body.String()
	if !strings.Contains(recBody, "/record/KW-10/left") || !strings.Contains(recBody, "Workflow &amp; progress") || !strings.Contains(recBody, "0 of its task, 3 stage turns, 600 tokens") {
		t.Fatalf("stage-only record summary/link unexpected:\n%s", recBody)
	}
	for _, stage := range []string{`<td class="stage">route</td>`, `<td class="stage">triage</td>`, `<td class="stage">plan</td>`} {
		if !strings.Contains(recBody, stage) {
			t.Errorf("record runs table lacks %s", stage)
		}
	}
	leftBody := f.get(t, key+"record/KW-10/left").Body.String()
	if !strings.Contains(leftBody, "It has no finished run to show yet.") || !strings.Contains(leftBody, `class="panel wf-panel"`) || len(asked) != 0 {
		t.Fatalf("stage-only /left called Left=%v, body:\n%s", asked, leftBody)
	}
	if row := (Row{Record: stageOnly, Continuable: true}); row.Can("continue") {
		t.Error("stage-only record must not allow Continue")
	}

	// Record with trailing replan stage run picks the earlier worker run KW-11-1.
	replannedBody := f.get(t, key+"record/KW-11").Body.String()
	if !strings.Contains(replannedBody, "What its last run left") {
		t.Error("record with prior worker run must keep What its last run left link")
	}
	_ = f.get(t, key+"record/KW-11/left")
	if len(asked) != 1 || asked[0] != "KW-11-1" {
		t.Fatalf("replanned /left asked %v, want [KW-11-1]", asked)
	}
}

func TestUsageShowsByStageAllTimeByRepoAndPullRequests(t *testing.T) {
	t.Parallel()
	f := newFixture()
	rec := record("KW-1", store.Merged, "Add sitemap", "merged")
	rec.Ticket.Repo = "kodalitywasm"
	rec.PR, rec.PRURL = 7, "https://github.com/o/r/pull/7"
	rec.Created, rec.Updated = now.Add(-48*time.Hour), now.Add(-2*time.Hour)
	rec.History = []store.Event{
		{At: now.Add(-24 * time.Hour), To: store.Published, Why: "opened"},
		{At: now.Add(-2 * time.Hour), To: store.Merged, Why: "merged"},
	}
	rec.AddRun(store.Run{Stage: "triage", FinishedAt: now.Add(-3 * time.Hour), Model: task.Model{ID: "gemini-3.8-flash"}, Rounds: 1, Usage: task.Usage{Input: 200, Output: 20}})
	rec.AddRun(store.Run{TaskID: "KW-1-1", Stage: "run", FinishedAt: now.Add(-2 * time.Hour), Model: task.Model{ID: "gemini-4-argon"}, Rounds: 2, Usage: task.Usage{Input: 1000, Output: 100}})
	f.recs = []store.Record{rec}

	body := f.get(t, "/"+testKey+"/usage").Body.String()
	for _, want := range []string{
		"By stage", `<th scope="row">triage</th>`, `<th scope="row">run</th>`,
		"<h2>All time</h2>", `<th scope="row">kodalitywasm</th>`,
		"<h2>Pull requests</h2>", "Every repo", "Last 7 days (every repo)", "Last 30 days (every repo)",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("usage lacks %q:\n%s", want, body)
		}
	}
}

func TestLeftTokenBreakdownAndLegacyFallbacks(t *testing.T) {
	t.Parallel()
	f := newFixture()
	rec := record("KW-20", store.Queued, "Breakdown on /left", "running")
	rec.Runs = []store.Run{{TaskID: "KW-20-r1", FinishedAt: now.Add(-time.Hour), Outcome: "needs_human", Rounds: 2}}
	f.recs = []store.Record{rec}
	f.snap = queue.Snapshot{Claimed: []queue.Entry{{TaskID: "kw-20", Since: now.Add(-5 * time.Minute), Seen: now}}}

	f.page.Progress = func(string) (RunProgress, bool, error) {
		return RunProgress{
			TaskID:      "KW-20",
			Repo:        "kodalitywasm",
			StartedAt:   now.Add(-5 * time.Minute),
			UpdatedAt:   now.Add(-10 * time.Second),
			Round:       2,
			MaxRounds:   4,
			TotalTokens: 2791987,
			MaxTokens:   7500000,
			Usage:       task.Usage{Input: 2488048, Output: 303939, Thinking: 156327, CacheRead: 34007292},
			RoundTokens: 1200,
			RoundUsage:  task.Usage{Input: 1000, Output: 200, CacheRead: 0},
			Stage:       "agent",
			Rounds: []RoundSummary{
				{
					N:            1,
					AgentSeconds: 20,
					Tokens:       2790787,
					Usage:        task.Usage{Input: 2487048, Output: 303739, Thinking: 156327, CacheRead: 34007292},
					Verdict:      "check vet failed",
				},
			},
		}, true, nil
	}
	f.page.Left = func(string) (RunLeft, error) {
		return RunLeft{
			TaskID:  "KW-20-r1",
			Outcome: "needs_human",
			Reason:  "checks failed",
			Usage:   task.Usage{Input: 1000, Output: 200, Thinking: 50, CacheRead: 9000},
			Rounds: []RoundSummary{
				{N: 1, Tokens: 1200, Usage: task.Usage{Input: 1000, Output: 200, Thinking: 50, CacheRead: 9000}, Verdict: "done"},
			},
		}, nil
	}

	body := f.get(t, "/"+testKey+"/record/KW-20/left").Body.String()
	for _, want := range []string{
		"Tokens (in &#43; out)",
		"2,791,987 / 7,500,000",
		"In 2,488,048 · Out 303,939 (156,327 thinking) · Cache 34,007,292 (93.2%)",
		`<th scope="col">Input</th><th scope="col">Output</th><th scope="col">Cache reads</th>`,
		`<td class="num">2,487,048</td><td class="num">303,739, 156,327 of it thinking</td><td class="num">34,007,292 (93.2%)</td>`,
		`<td class="num">1,000</td><td class="num">200</td><td class="num">0</td>`,
		`<dt>Tokens</dt><dd class="num">In 1,000 · Out 200 (50 thinking) · Cache 9,000 (90.0%)</dd>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("KW-20/left missing %q:\n%s", want, body)
		}
	}

	// Legacy round without Usage renders total in Input and dashes in Output/Cache reads;
	// Round 2 without RoundUsage does NOT leak cumulative live.Usage.
	f.page.Progress = func(string) (RunProgress, bool, error) {
		return RunProgress{
			TaskID:      "KW-20",
			StartedAt:   now.Add(-time.Minute),
			Round:       2,
			TotalTokens: 5000,
			MaxTokens:   100000,
			Stage:       "cloning",
			Rounds: []RoundSummary{
				{N: 1, Tokens: 5000, Verdict: "continued"},
			},
		}, true, nil
	}
	f.page.Left = func(string) (RunLeft, error) {
		return RunLeft{
			TaskID:  "KW-20-r1",
			Outcome: "needs_human",
			Rounds: []RoundSummary{
				{N: 1, Tokens: 1500},
				{N: 2, Tokens: 2500},
			},
		}, nil
	}
	legacyBody := f.get(t, "/"+testKey+"/record/KW-20/left").Body.String()
	for _, want := range []string{
		`<td class="num">5,000 total</td><td class="num">—</td><td class="num">—</td>`,
		`<td class="num">—</td><td class="num">—</td><td class="num">—</td>`,
		`<dt>Tokens</dt><dd class="num">4,000 total</dd>`,
	} {
		if !strings.Contains(legacyBody, want) {
			t.Errorf("KW-20/left legacy missing %q:\n%s", want, legacyBody)
		}
	}

	// Helpers unit checks: zero cache omits %, negative clamped, round 1 legacy fallback.
	if got := formatCacheReads(task.Usage{Input: -5, CacheRead: 0}); got != "0" {
		t.Fatalf("formatCacheReads(zero) = %q, want 0", got)
	}
	if got := formatUsageLine(task.Usage{Input: 1000, Output: 200, CacheRead: 0}); got != "In 1,000 · Out 200 · Cache 0" {
		t.Fatalf("formatUsageLine(zero cache) = %q", got)
	}
	r1Legacy := activeRoundRow(now, RunProgress{Round: 1, Stage: "agent", TotalTokens: 12000})
	if r1Legacy.Input != "12,000 total" || r1Legacy.Output != "—" || r1Legacy.CacheReads != "—" {
		t.Fatalf("activeRoundRow(round 1 legacy) = %+v", r1Legacy)
	}
	r2Empty := activeRoundRow(now, RunProgress{Round: 2, Stage: "agent", TotalTokens: 12000, Usage: task.Usage{Input: 10000, Output: 2000}})
	if r2Empty.Input != "—" || r2Empty.Output != "—" || r2Empty.CacheReads != "—" {
		t.Fatalf("activeRoundRow(round 2 isolated) = %+v", r2Empty)
	}
}

func TestLeftDoneQueueHandoffShowsFinishedOutputsAndStaysLive(t *testing.T) {
	t.Parallel()
	f := newFixture()
	queued := record("KW-30", store.Queued, "First run in done/", "handed to the worker")
	queued.Task = task.Task{ID: "KW-30", Kind: task.KindNew}
	f.recs = []store.Record{queued}
	f.snap = queue.Snapshot{Done: []queue.Entry{{TaskID: "kw-30", Since: now.Add(-time.Minute)}}}

	var asked []string
	f.page.Left = func(taskID string) (RunLeft, error) {
		asked = append(asked, taskID)
		return RunLeft{
			Outcome: string(task.ReadyForPR),
			Summary: "Shipped clean change.",
			Usage:   task.Usage{Input: 2000, Output: 400},
			Checks:  []LeftCheck{{Name: "test", OK: true, Took: 5 * time.Second}},
			Rounds:  []RoundSummary{{N: 1, Tokens: 2400, Usage: task.Usage{Input: 2000, Output: 400}, Review: &LeftReview{Clean: true}, Verdict: "ready"}},
		}, nil
	}

	key := "/" + testKey + "/"
	w := f.get(t, key+"record/KW-30/left")
	body := w.Body.String()
	if w.Code != http.StatusOK || len(asked) != 1 || asked[0] != "KW-30" {
		t.Fatalf("GET /left in done/ = %d, asked=%v:\n%s", w.Code, asked, body)
	}
	for _, want := range []string{
		`<main id="content" class="wrap" data-live="1" data-idle-refresh="1">`,
		`<noscript><meta http-equiv="refresh" content="30;url=` + key + `record/KW-30/left"></noscript>`,
		`finished and waits for the next pass to collect it`,
		`Shipped clean change.`,
		`class="wf-module wf-mod-publisher wf-mod-active"`,
		`title="Open PR (publisher · Go (0 tok)): active (publishing)"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("done/ /left lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "It has no finished run to show yet.") {
		t.Errorf("done/ /left showed no-run message despite readable result:\n%s", body)
	}

	// Retry reusing the same TaskID omits the earlier attempt's FinishedAt while the new report waits in done/.
	queued.Task.Issued = now.Add(-5 * time.Minute)
	queued.Runs = []store.Run{{TaskID: "KW-30", Stage: "run", FinishedAt: now.Add(-2 * time.Hour), Outcome: string(task.Failed), Rounds: 1}}
	f.recs = []store.Record{queued}
	f.page.Left = func(string) (RunLeft, error) {
		return RunLeft{
			StartedAt:  now.Add(-4 * time.Minute),
			FinishedAt: now.Add(-10 * time.Second),
			Outcome:    string(task.ReadyForPR),
			Summary:    "Shipped clean change.",
			Checks:     []LeftCheck{{Name: "test", OK: true, Took: 5 * time.Second}},
			Rounds:     []RoundSummary{{N: 1, Review: &LeftReview{Clean: true}, Verdict: "ready"}},
		}, nil
	}
	retryDoneBody := f.get(t, key+"record/KW-30/left").Body.String()
	if !strings.Contains(retryDoneBody, "just now, and waits for the next pass to collect it") || strings.Contains(retryDoneBody, "2h ago") {
		t.Errorf("retry done/ /left attached stale attempt timestamp:\n%s", retryDoneBody)
	}

	// Retained checkpoint from before Task.Issued (even if ReadyForPR after failed publish + Continue) is withheld while the current attempt waits in done/, whereas a new post-Issued result (publishable or non-publishable) renders immediately.
	queued.Task.Resume = true
	f.recs = []store.Record{queued}
	f.page.Left = func(string) (RunLeft, error) {
		return RunLeft{
			StartedAt:  now.Add(-2*time.Hour - 10*time.Minute),
			FinishedAt: now.Add(-2 * time.Hour),
			Outcome:    string(task.ReadyForPR),
			Summary:    "Retained checkpoint summary.",
			Checks:     []LeftCheck{{Name: "test", OK: true, Took: 2 * time.Second}},
			Rounds:     []RoundSummary{{N: 1, Review: &LeftReview{Clean: true}}},
		}, nil
	}
	resumedRetainedBody := f.get(t, key+"record/KW-30/left").Body.String()
	for _, want := range []string{
		"finished and waits for the next pass to collect it",
		`title="Agent (worker · LLM): active (finishing)"`,
	} {
		if !strings.Contains(resumedRetainedBody, want) {
			t.Errorf("resumed pre-Issued checkpoint done/ /left lacks %q:\n%s", want, resumedRetainedBody)
		}
	}
	for _, unwanted := range []string{"2h ago", "Retained checkpoint summary.", `active (publishing)`} {
		if strings.Contains(resumedRetainedBody, unwanted) {
			t.Errorf("resumed pre-Issued checkpoint done/ /left leaked %q:\n%s", unwanted, resumedRetainedBody)
		}
	}
	f.page.Left = func(string) (RunLeft, error) {
		return RunLeft{
			StartedAt:  now.Add(-3 * time.Minute),
			FinishedAt: now.Add(-5 * time.Second),
			Outcome:    string(task.NeedsHuman),
			Reason:     "coderabbit findings after 3 reviews",
			Summary:    "New resumed non-publishable summary.",
			Checks:     []LeftCheck{{Name: "test", OK: true, Took: 2 * time.Second}},
			Rounds:     []RoundSummary{{N: 1, Review: &LeftReview{Clean: false, Blocking: 1}}},
		}, nil
	}
	resumedNewStopBody := f.get(t, key+"record/KW-30/left").Body.String()
	for _, want := range []string{
		"New resumed non-publishable summary.",
		"just now, and waits for the next pass to collect it",
		`title="Review (validator · AI CLI): active (finishing)"`,
	} {
		if !strings.Contains(resumedNewStopBody, want) {
			t.Errorf("resumed post-Issued non-publishable done/ /left lacks %q:\n%s", want, resumedNewStopBody)
		}
	}
	queued.Task.Resume = false
	queued.Task.Issued = time.Time{}
	queued.Runs = nil
	f.recs = []store.Record{queued}

	// First-run done/ item without a readable result.json stays live without a false read error.
	f.page.Left = func(string) (RunLeft, error) { return RunLeft{}, errors.New("result.json missing") }
	missingBody := f.get(t, key+"record/KW-30/left").Body.String()
	if !strings.Contains(missingBody, `data-live="1"`) || strings.Contains(missingBody, "can&#39;t be read") || strings.Contains(missingBody, "It has no finished run to show yet.") {
		t.Errorf("done/ missing-result /left body unexpected:\n%s", missingBody)
	}

	// Fixing round resolved from snap.Done (when Task.ID is empty) reads r2 first and falls back to r1 when r2 has no result.
	fixing := record("KW-31", store.Fixing, "Fix PR", "fixing")
	fixing.Ticket.Repo = "kodalitywasm"
	fixing.PR = 9
	fixing.Runs = []store.Run{{TaskID: "kodalitywasm-pr9-r1", Stage: "fix", FinishedAt: now.Add(-time.Hour), Outcome: string(task.ReadyForPR), Rounds: 1}}
	f.recs = []store.Record{fixing}
	f.snap = queue.Snapshot{Done: []queue.Entry{{TaskID: "kodalitywasm-pr9-r2", Since: now}}}
	asked = nil
	f.page.Left = func(taskID string) (RunLeft, error) {
		asked = append(asked, taskID)
		if taskID == "kodalitywasm-pr9-r2" {
			return RunLeft{}, errors.New("keep_outputs")
		}
		return RunLeft{TaskID: taskID, Outcome: string(task.ReadyForPR), Summary: "Round 1 summary."}, nil
	}
	fallbackBody := f.get(t, key+"record/KW-31/left").Body.String()
	if len(asked) != 2 || asked[0] != "kodalitywasm-pr9-r2" || asked[1] != "kodalitywasm-pr9-r1" || !strings.Contains(fallbackBody, "Round 1 summary.") || !strings.Contains(fallbackBody, "while a newer run waits for the next pass to collect it") || !strings.Contains(fallbackBody, `data-live="1"`) {
		t.Fatalf("done/ fixing fallback asked=%v:\n%s", asked, fallbackBody)
	}
}

func TestLeftRendersMultiPassOverviewActiveBannerAndCollapsiblePastPasses(t *testing.T) {
	t.Parallel()
	f := newFixture()
	resetAt := now.Add(-3 * time.Hour)
	rec := record("KW-40", store.Queued, "Multi-pass ticket", "running")
	rec.Task = task.Task{ID: "KW-40", Kind: task.KindNew, Resume: true}
	rec.History = []store.Event{
		{At: now.Add(-5 * time.Hour), To: store.Found, Why: "found"},
		{At: resetAt, From: store.Waiting, To: store.Found, Why: "reset by the owner"},
		{At: now.Add(-2 * time.Hour), From: store.Found, To: store.Triaged, Why: "triaged"},
		{At: now.Add(-90 * time.Minute), From: store.Triaged, To: store.Queued, Why: "queued"},
	}
	rec.Runs = []store.Run{
		// Pre-reset run must be excluded.
		{TaskID: "KW-40", Stage: "run", Mode: "implementing", FinishedAt: now.Add(-4 * time.Hour), Outcome: string(task.Failed), Rounds: 1},
		// Post-reset runs.
		{Stage: "triage", FinishedAt: now.Add(-2 * time.Hour), Outcome: "workable", Rounds: 1, AgentSeconds: 5, Usage: task.Usage{Input: 100, Output: 20}},
		{Stage: "plan", FinishedAt: now.Add(-110 * time.Minute), Outcome: "planned", Rounds: 1, AgentSeconds: 10, Usage: task.Usage{Input: 200, Output: 40}},
		{TaskID: "KW-40", Stage: "run", Mode: "implementing", FinishedAt: now.Add(-60 * time.Minute), Outcome: string(task.Failed), Rounds: 2, AgentSeconds: 90},
		{TaskID: "KW-40", Stage: "run", Mode: "continue", FinishedAt: now.Add(-30 * time.Minute), Outcome: string(task.Failed), Rounds: 1, AgentSeconds: 60},
	}
	f.recs = []store.Record{rec}
	f.snap = queue.Snapshot{Claimed: []queue.Entry{{TaskID: "kw-40", Since: now.Add(-5 * time.Minute)}}}
	stepIdx := 7
	f.page.Progress = func(string) (RunProgress, bool, error) {
		return RunProgress{
			TaskID:         "KW-40",
			Resume:         true,
			Mode:           "continue",
			SourceDir:      "out.stage",
			Stage:          string(task.StageAgent),
			Round:          2,
			MaxRounds:      5,
			StartedAt:      now.Add(-4 * time.Minute),
			UpdatedAt:      now.Add(-10 * time.Second),
			MaxDuration:    30 * time.Minute,
			StepIndex:      &stepIdx,
			StepTool:       "edit_file",
			StepBreadcrumb: "step 7 edit_file internal/orchestrator/page/left.go",
			RoundTokens:    1800,
			RoundUsage:     task.Usage{Input: 1500, Output: 300, CacheRead: 4500},
			TotalTokens:    3500,
			Usage:          task.Usage{Input: 3000, Output: 500, CacheRead: 9000},
			Rounds:         []RoundSummary{{N: 1, AgentSeconds: 30, Tokens: 1700, Verdict: "check test failed"}},
		}, true, nil
	}
	f.page.Left = func(string) (RunLeft, error) {
		return RunLeft{TaskID: "KW-40", Mode: "continue", Outcome: string(task.Failed), Reason: "stalled"}, nil
	}
	f.page.TaskPasses = func(string) ([]PassLeft, error) {
		return []PassLeft{
			{Seq: 1, Left: RunLeft{TaskID: "KW-40", Mode: "implementing", FinishedAt: now.Add(-4 * time.Hour), Outcome: string(task.Failed), Reason: "pre-reset failure"}},
			{Seq: 2, Left: RunLeft{
				TaskID: "KW-40", Mode: "implementing", StartedAt: now.Add(-65 * time.Minute), FinishedAt: now.Add(-60 * time.Minute),
				Outcome: string(task.Failed), Reason: "test check failed", Failed: "test", Tail: "--- FAIL: TestOldPass",
				Rounds: []RoundSummary{{N: 1, AgentSeconds: 45, Tokens: 1200, Checks: []LeftCheck{{Name: "test", OK: false, Took: 3 * time.Second}}, Verdict: "check test failed"}},
			}},
			{Seq: 3, Left: RunLeft{
				TaskID: "KW-40", Mode: "continue", StartedAt: now.Add(-35 * time.Minute), FinishedAt: now.Add(-30 * time.Minute),
				Outcome: string(task.Failed), Reason: "agent run untrusted: agy stalled", Steps: "[+1200s] stalled",
				Rounds: []RoundSummary{{N: 1, AgentSeconds: 60, Tokens: 900, Verdict: "agent run untrusted: agy stalled"}},
			}},
		}, nil
	}

	key := "/" + testKey + "/"
	body := f.get(t, key+"record/KW-40/left").Body.String()
	for _, want := range []string{
		`id="active-pass"`,
		"Pass 3 · Round 2",
		"continue",
		"step 7 edit_file internal/orchestrator/page/left.go",
		"4m / 30m",
		"In 1,500 · Out 300 · Cache 4,500",
		"Multi-pass overview",
		"In 3,300 · Out 560 · Cache 9,000 (73.2%) &#43; 2,100 legacy (5,960 total)",
		"Past passes (2)",
		`data-disclosure="pass-kw-40-2"`,
		`data-disclosure="pass-kw-40-3"`,
		"--- FAIL: TestOldPass",
		"[&#43;1200s] stalled",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("multi-pass /left missing %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "pre-reset failure") {
		t.Errorf("multi-pass /left leaked pre-reset archived pass:\n%s", body)
	}
	activeIdx := strings.Index(body, `id="active-pass"`)
	pastIdx := strings.Index(body, `data-disclosure="pass-kw-40-2"`)
	if activeIdx < 0 || pastIdx < 0 || activeIdx > pastIdx {
		t.Fatalf("active banner (idx=%d) must appear above past passes (idx=%d)", activeIdx, pastIdx)
	}
}

func TestMultiPassAndActiveBannerBranches(t *testing.T) {
	// Exercise activeBannerStep, buildActiveRunBanner, buildActivePlanBanner, mode inference, duration, and multi-pass helpers.
	stepNum := 4
	runCases := []struct {
		name string
		row  Row
		prog RunProgress
		want string
	}{
		{
			name: "checks with total",
			row:  Row{Record: store.Record{State: store.Queued}},
			prog: RunProgress{Stage: string(task.StageChecks), CurrentCheck: "vet", CheckIndex: 1, CheckTotal: 3, Round: 0, StartedAt: now.Add(time.Minute), RoundTokens: 250},
			want: "check 1/3: vet",
		},
		{
			name: "checks without total",
			row:  Row{Record: store.Record{State: store.Fixing, Task: task.Task{Kind: task.KindResolve, PR: &task.PullRequest{Round: 2}}}},
			prog: RunProgress{Stage: string(task.StageChecks), CurrentCheck: "lint", Round: 1},
			want: "check: lint",
		},
		{
			name: "checks generic",
			row:  Row{Record: store.Record{State: store.Fixing}},
			prog: RunProgress{TaskID: "demo-pr1-r3", Stage: string(task.StageChecks), Round: 1},
			want: "running checks",
		},
		{
			name: "review rate limit",
			row:  Row{Record: store.Record{State: store.Fixing}},
			prog: RunProgress{Stage: string(task.StageReview), RateLimitWait: "30s", Round: 1},
			want: "review rate limit: 30s",
		},
		{
			name: "review attempt",
			row:  Row{Record: store.Record{State: store.Queued}},
			prog: RunProgress{Stage: string(task.StageReview), ReviewAttempt: 2, Round: 1},
			want: "review #2",
		},
		{
			name: "review generic",
			row:  Row{Record: store.Record{State: store.Queued}},
			prog: RunProgress{Stage: string(task.StageReview), Round: 1},
			want: "running CodeRabbit review",
		},
		{
			name: "agent step index tool target",
			row:  Row{Record: store.Record{State: store.Queued, Task: task.Task{Resume: true}}},
			prog: RunProgress{Stage: string(task.StageAgent), StepIndex: &stepNum, StepTool: "edit_file", StepTarget: "a.go", Round: 1},
			want: "step 4 edit_file a.go",
		},
		{
			name: "agent step tool only",
			row:  Row{Record: store.Record{State: store.Queued}},
			prog: RunProgress{Stage: string(task.StageAgent), StepTool: "read_file", Round: 1},
			want: "read_file",
		},
		{
			name: "agent reason fallback",
			row:  Row{Record: store.Record{State: store.Queued}},
			prog: RunProgress{Stage: string(task.StageAgent), AgentReason: "fixing vet", Round: 1},
			want: "fixing vet",
		},
		{
			name: "empty stage fallback",
			row:  Row{Record: store.Record{State: store.Queued}},
			prog: RunProgress{Stage: "", Round: 1},
			want: "",
		},
	}
	for _, tc := range runCases {
		ab := buildActiveRunBanner(now, tc.row, tc.prog, 1)
		if ab.Step != tc.want {
			t.Errorf("%s: Step = %q, want %q", tc.name, ab.Step, tc.want)
		}
	}
	if got := activePassMode(Row{Record: store.Record{State: store.Fixing}}, RunProgress{}); got != "fix round" {
		t.Errorf("activePassMode fixing fallback = %q", got)
	}
	if got := inferWorkerPassMode(0, "demo-pr1-r4", ""); got != "fix round 4" {
		t.Errorf("inferWorkerPassMode fix round = %q", got)
	}
	if got := inferWorkerPassMode(0, "KW-1", ""); got != "implementing" {
		t.Errorf("inferWorkerPassMode idx 0 = %q", got)
	}
	if got := inferWorkerPassMode(1, "KW-1", ""); got != "continue" {
		t.Errorf("inferWorkerPassMode idx 1 = %q", got)
	}

	planA := buildActivePlanBanner(now, PlanProgress{StartedAt: now.Add(time.Minute), StepIndex: &stepNum, StepTool: "read_file"})
	if planA.Stage != "planning" || planA.Step != "step 4 read_file" {
		t.Errorf("buildActivePlanBanner(index+tool) = %+v", planA)
	}
	planB := buildActivePlanBanner(now, PlanProgress{Stage: "triaging", StartedAt: now.Add(-15 * time.Second), StepTool: "grep"})
	if planB.Stage != "triaging" || planB.Step != "grep" || planB.Elapsed != "15s" {
		t.Errorf("buildActivePlanBanner(tool) = %+v", planB)
	}

	// formatLeftDuration and leftUsageTotal fallbacks.
	if got := formatLeftDuration(RunLeft{}); got != "—" {
		t.Errorf("formatLeftDuration(empty) = %q", got)
	}
	durFromRounds := formatLeftDuration(RunLeft{Rounds: []RoundSummary{{N: 1, AgentSeconds: 10, Checks: []LeftCheck{{Took: 5 * time.Second}}, Review: &LeftReview{Seconds: 3}}}})
	if durFromRounds != "18s" {
		t.Errorf("formatLeftDuration(rounds) = %q, want 18s", durFromRounds)
	}
	if got := leftUsageTotal(RunLeft{Rounds: []RoundSummary{{N: 1, Usage: task.Usage{Input: 10, Output: 5, Thinking: 2, CacheRead: 20}}}}); got.Input != 10 || got.CacheRead != 20 {
		t.Errorf("leftUsageTotal(rounds) = %+v", got)
	}
	if got := stagePassLabel("hydrate"); got != "Hydrate" {
		t.Errorf("stagePassLabel(hydrate) = %q", got)
	}
	if got := stagePassLabel("route"); got != "Route" {
		t.Errorf("stagePassLabel(route) = %q", got)
	}
	if got := stagePassLabel("custom"); got != "custom" {
		t.Errorf("stagePassLabel(custom) = %q", got)
	}

	// buildMultiPassView without archived passes (fallback to store.Run) + live plan + pruned record render.
	runs := []store.Run{
		{Stage: "route", Outcome: "routed", Rounds: 1, Tokens: 50, AgentSeconds: 2},
		{TaskID: "KW-41", Stage: "run", Outcome: string(task.Failed), Rounds: 1, Tokens: 400, AgentSeconds: 20},
	}
	mpLegacy := buildMultiPassView(now, Row{LivePlan: &PlanProgress{StartedAt: now.Add(-10 * time.Second)}}, runs, mergeWorkerPasses(runs, nil), nil)
	if mpLegacy.TotalPasses != 3 || mpLegacy.TotalTokens != "450 total" {
		t.Errorf("mpLegacy = %+v", mpLegacy)
	}
	liveOne := &RunProgress{TaskID: "KW-41", StartedAt: now.Add(time.Minute), TotalTokens: 100}
	mpEmpty := buildMultiPassView(now, Row{LiveRun: liveOne}, nil, nil, liveOne)
	if mpEmpty.TotalPasses != 1 || mpEmpty.TotalTokens != "100 total" {
		t.Errorf("mpEmpty = %+v", mpEmpty)
	}
	mpZeroTok := buildMultiPassView(now, Row{LivePlan: &PlanProgress{StartedAt: now.Add(time.Minute)}}, nil, nil, nil)
	if mpZeroTok.TotalTokens != "—" {
		t.Errorf("mpZeroTok = %+v", mpZeroTok)
	}

	// loadAttemptPasses error handling, empty TaskID backfill, and chronological tie-break sorting.
	f := newFixture()
	rec := record("KW-42", store.Waiting, "Pruned & archive tie-breaks", "done")
	rec.Pruned = true
	rec.Runs = []store.Run{{TaskID: "KW-42", Stage: "run", Mode: "implementing", FinishedAt: now.Add(-time.Hour), Outcome: string(task.ReadyForPR), Rounds: 1}}
	f.recs = []store.Record{rec}
	key := "/" + testKey + "/"
	prunedBody := f.get(t, key+"record/KW-42/left").Body.String()
	if !strings.Contains(prunedBody, "Multi-pass overview") {
		t.Errorf("pruned /left missing multi-pass overview:\n%s", prunedBody)
	}

	t0 := now.Add(-20 * time.Minute)
	f.page.TaskPasses = func(id string) ([]PassLeft, error) {
		if id == "KW-ERR" {
			return nil, errors.New("boom")
		}
		return []PassLeft{
			{Seq: 2, Left: RunLeft{FinishedAt: t0}},
			{Seq: 1, Left: RunLeft{FinishedAt: t0}},
			{Seq: 3, Left: RunLeft{FinishedAt: t0.Add(time.Minute)}},
		}, nil
	}
	loaded := f.page.loadAttemptPasses(Row{Record: store.Record{Task: task.Task{ID: "KW-OK"}}}, []store.Run{{TaskID: "KW-ERR"}, {TaskID: "KW-OK"}}, false, time.Time{})
	if len(loaded) != 3 || loaded[0].Seq != 1 || loaded[1].Seq != 2 || loaded[2].Seq != 3 || loaded[0].Left.TaskID != "KW-OK" {
		t.Fatalf("loadAttemptPasses tie-break = %+v", loaded)
	}
	runMatches := []store.Run{{TaskID: "KW-OK", Mode: "continue", FinishedAt: t0}}
	mergedLoaded := mergeWorkerPasses(runMatches, loaded)
	past := buildPastPassViews(now, loaded, mergedLoaded)
	if len(past) != 3 || past[0].Mode != "continue" || past[0].DisclosureKey != "pass-kw-ok-1" {
		t.Fatalf("buildPastPassViews mode/key = %+v", past)
	}
	// Pruning an earlier archived pass preserves the remaining pass's stable DisclosureKey.
	prunedPast := buildPastPassViews(now, loaded[1:], mergeWorkerPasses(nil, loaded[1:]))
	if len(prunedPast) != 2 || prunedPast[0].Title != "Pass 1" || prunedPast[0].DisclosureKey != "pass-kw-ok-2" {
		t.Fatalf("prunedPast stable key = %+v", prunedPast)
	}

	// Merging keeps unarchived counted runs alongside retained archives and reconciles duplicate live snapshots by execution identity.
	tStart := now.Add(-5 * time.Minute)
	unarchivedRuns := []store.Run{
		{TaskID: "KW-OK", Mode: "implementing", FinishedAt: t0.Add(-10 * time.Minute), Outcome: string(task.Failed), Rounds: 1, Tokens: 500, AgentSeconds: 15},
		{TaskID: "KW-OK", Mode: "continue", FinishedAt: t0, Outcome: string(task.Failed), Rounds: 1, Usage: task.Usage{Input: 200, Output: 50}},
	}
	retainedArch := []PassLeft{
		{Seq: 2, Left: RunLeft{TaskID: "KW-OK", StartedAt: tStart, FinishedAt: t0, Outcome: string(task.Failed), Rounds: []RoundSummary{{N: 1, AgentSeconds: 12, Usage: task.Usage{Input: 200, Output: 50}}}}},
	}
	mergedBoth := mergeWorkerPasses(unarchivedRuns, retainedArch)
	if len(mergedBoth) != 2 {
		t.Fatalf("mergeWorkerPasses = %d, want 2 (1 unarchived + 1 archived)", len(mergedBoth))
	}
	if got := reconcileLiveRun(&RunProgress{TaskID: "KW-OK", StartedAt: tStart}, retainedArch); got != nil {
		t.Fatalf("reconcileLiveRun(same execution) = %+v, want nil", got)
	}
	if got := reconcileLiveRun(&RunProgress{TaskID: "KW-OK", StartedAt: tStart.Add(time.Minute)}, retainedArch); got == nil {
		t.Fatal("reconcileLiveRun(newer continuation) = nil, want live")
	}
	mpArch := buildMultiPassView(now, Row{}, unarchivedRuns, mergedBoth, nil)
	if mpArch.TotalPasses != 2 || mpArch.WorkerPasses != 2 || mpArch.Items[0].Mode != "implementing" || mpArch.Items[1].Mode != "continue" || !strings.Contains(mpArch.TotalTokens, "+ 500 legacy (750 total)") {
		t.Fatalf("buildMultiPassView merged+legacy = %+v", mpArch)
	}

	// Archive without token figures recovers legacy Tokens from matched store.Run in both overview total and pass row.
	recoveredRun := []store.Run{{TaskID: "KW-REC", Mode: "implementing", FinishedAt: t0, Outcome: string(task.Failed), Rounds: 1, Tokens: 500}}
	emptyTokArch := []PassLeft{{Seq: 1, Left: RunLeft{TaskID: "KW-REC", FinishedAt: t0, Outcome: string(task.Failed)}}}
	mergedRec := mergeWorkerPasses(recoveredRun, emptyTokArch)
	mpRec := buildMultiPassView(now, Row{}, recoveredRun, mergedRec, nil)
	if mpRec.TotalTokens != "500 total" || len(mpRec.Items) != 1 || mpRec.Items[0].Tokens != "500 total" {
		t.Fatalf("recovered legacy token row/total mismatch = %+v", mpRec)
	}
	pastRec := buildPastPassViews(now, emptyTokArch, mergedRec)
	if len(pastRec) != 1 || pastRec[0].Tokens != "500 total" {
		t.Fatalf("buildPastPassViews recovered token mismatch = %+v", pastRec)
	}

	// Mixed rounds (one legacy Tokens-only round + one structured Usage round) retain all tokens without double-counting.
	mixedArch := []PassLeft{{Seq: 1, Left: RunLeft{
		TaskID:     "KW-MIX",
		FinishedAt: t0,
		Outcome:    string(task.Failed),
		Usage:      task.Usage{Input: 150, Output: 50},
		Rounds: []RoundSummary{
			{N: 1, Tokens: 300},
			{N: 2, Tokens: 200, Usage: task.Usage{Input: 150, Output: 50}},
		},
	}}}
	mpMixed := buildMultiPassView(now, Row{}, nil, mergeWorkerPasses(nil, mixedArch), nil)
	wantMixedTok := "In 150 · Out 50 · Cache 0 + 300 legacy (500 total)"
	if mpMixed.TotalTokens != wantMixedTok || len(mpMixed.Items) != 1 || mpMixed.Items[0].Tokens != wantMixedTok {
		t.Fatalf("mixed rounds pass row/total = %+v, want %q", mpMixed, wantMixedTok)
	}
}

func TestMergeWorkerPassesDeduplicatesInProgressAgainstLiveAndArchive(t *testing.T) {
	t0 := now.Add(-10 * time.Minute)
	issued := now.Add(-3 * time.Minute)
	runs := []store.Run{
		{TaskID: "KW-IP", FinishedAt: t0, Outcome: string(task.Failed), Mode: "implementing", Rounds: 1, Usage: task.Usage{Input: 500, Output: 100}},
		{TaskID: "KW-IP", Issued: issued, FinishedAt: now.Add(-1 * time.Minute), InProgress: true, Outcome: "running (checks)", Mode: "continue", Rounds: 1, Usage: task.Usage{Input: 800, Output: 200}},
	}
	live := &RunProgress{
		TaskID:    "KW-IP",
		Issued:    issued,
		Mode:      "continue",
		Stage:     string(task.StageChecks),
		Round:     1,
		StartedAt: issued,
		UpdatedAt: now.Add(-1 * time.Minute),
		Usage:     task.Usage{Input: 800, Output: 200},
	}
	merged := mergeWorkerPassesWithLive(runs, nil, live)
	if len(merged) != 1 {
		t.Fatalf("mergeWorkerPassesWithLive with activeLive = %d, want 1 (skipping InProgress duplicate)", len(merged))
	}
	mp := buildMultiPassView(now, Row{Record: store.Record{ID: "KW-IP"}}, runs, merged, live)
	if mp.WorkerPasses != 2 || mp.TotalPasses != 2 || len(mp.Items) != 2 || !mp.Items[1].Active || mp.Items[1].Label != "Pass 2" {
		t.Fatalf("MultiPass with InProgress + activeLive = %+v; want 2 passes without duplicating Pass 2", mp)
	}

	// Once archived pass finishes covering the same TaskID/Issued, the InProgress checkpoint attaches as telemetry fallback without duplicating the row.
	arch := []PassLeft{{Seq: 2, Left: RunLeft{TaskID: "KW-IP", FinishedAt: now, Outcome: string(task.ReadyForPR), Rounds: []RoundSummary{{N: 1}}}}}
	mergedArch := mergeWorkerPassesWithLive(runs, arch, nil)
	if len(mergedArch) != 2 || mergedArch[1].run == nil || !mergedArch[1].run.InProgress {
		t.Fatalf("mergeWorkerPassesWithLive with finished archive = %+v, want 2 passes with InProgress telemetry attached", mergedArch)
	}
	mpArch := buildMultiPassView(now, Row{Record: store.Record{ID: "KW-IP"}}, runs, mergedArch, nil)
	if mpArch.WorkerPasses != 2 || len(mpArch.Items) != 2 || !strings.Contains(mpArch.Items[1].Tokens, "In 800") || mpArch.Items[1].Mode != "continue" {
		t.Fatalf("buildMultiPassView dropped InProgress telemetry fallback on empty archive: %+v", mpArch)
	}

	// Uncovered InProgress run (no live snapshot and only unrelated archived passes) is retained.
	otherArch := []PassLeft{{Seq: 1, Left: RunLeft{TaskID: "KW-OTHER", FinishedAt: now, Outcome: string(task.Failed)}}}
	mergedUncovered := mergeWorkerPassesWithLive(runs, otherArch, nil)
	if len(mergedUncovered) != 3 {
		t.Fatalf("mergeWorkerPassesWithLive with unrelated archive = %d, want 3", len(mergedUncovered))
	}

	// Progress from an earlier attempt A (mismatched Issued) must not suppress retry B's InProgress checkpoint.
	staleLive := &RunProgress{
		TaskID:    "KW-IP",
		Issued:    issued.Add(-5 * time.Minute),
		Stage:     string(task.StageChecks),
		Round:     1,
		StartedAt: issued.Add(-5 * time.Minute),
		UpdatedAt: issued.Add(-4 * time.Minute),
	}
	if got := mergeWorkerPassesWithLive(runs, nil, staleLive); len(got) != 2 {
		t.Fatalf("mergeWorkerPassesWithLive with mismatched Issued = %d, want 2 (retaining retry B checkpoint)", len(got))
	}

	// Legacy progress without Issued suppresses retry B only when timestamps identify the same attempt.
	legacyEarlier := &RunProgress{
		TaskID:    "KW-IP",
		Stage:     string(task.StageChecks),
		StartedAt: issued.Add(-5 * time.Minute),
		UpdatedAt: issued.Add(-4 * time.Minute),
	}
	if got := mergeWorkerPassesWithLive(runs, nil, legacyEarlier); len(got) != 2 {
		t.Fatalf("mergeWorkerPassesWithLive with earlier legacy progress = %d, want 2", len(got))
	}
	legacyUntimed := &RunProgress{TaskID: "KW-IP", Stage: string(task.StageChecks)}
	if got := mergeWorkerPassesWithLive(runs, nil, legacyUntimed); len(got) != 2 {
		t.Fatalf("mergeWorkerPassesWithLive with untimed legacy progress = %d, want 2", len(got))
	}
	legacySameAttempt := &RunProgress{
		TaskID:    "KW-IP",
		Stage:     string(task.StageChecks),
		StartedAt: issued,
		UpdatedAt: now.Add(-1 * time.Minute),
	}
	if got := mergeWorkerPassesWithLive(runs, nil, legacySameAttempt); len(got) != 1 {
		t.Fatalf("mergeWorkerPassesWithLive with same-attempt legacy progress = %d, want 1", len(got))
	}
	// Legacy progress with zero StartedAt and UpdatedAt before run.Issued must not suppress retry B.
	legacyUpdatedBefore := &RunProgress{
		TaskID:    "KW-IP",
		Stage:     string(task.StageChecks),
		UpdatedAt: issued.Add(-time.Second),
	}
	if got := mergeWorkerPassesWithLive(runs, nil, legacyUpdatedBefore); len(got) != 2 {
		t.Fatalf("mergeWorkerPassesWithLive with UpdatedAt < Issued = %d, want 2", len(got))
	}
	// Legacy InProgress run without Issued matches live progress with Issued only when FinishedAt >= live.Issued,
	// and matches legacy live progress without Issued unless FinishedAt < live.StartedAt.
	legacyRuns := []store.Run{
		{TaskID: "KW-IP", FinishedAt: issued.Add(-time.Minute), InProgress: true, Outcome: "running (checks)"},
	}
	if got := mergeWorkerPassesWithLive(legacyRuns, nil, live); len(got) != 1 {
		t.Fatalf("legacy InProgress run before live.Issued = %d, want 1 (kept)", len(got))
	}
	legacyRunsAfter := []store.Run{
		{TaskID: "KW-IP", FinishedAt: issued.Add(time.Second), InProgress: true, Outcome: "running (checks)"},
	}
	if got := mergeWorkerPassesWithLive(legacyRunsAfter, nil, live); len(got) != 0 {
		t.Fatalf("legacy InProgress run at/after live.Issued = %d, want 0 (deduplicated)", len(got))
	}
	if got := mergeWorkerPassesWithLive(legacyRuns, nil, legacySameAttempt); len(got) != 1 {
		t.Fatalf("legacy InProgress run before legacy live.StartedAt = %d, want 1 (kept)", len(got))
	}
	if got := mergeWorkerPassesWithLive(legacyRunsAfter, nil, legacySameAttempt); len(got) != 0 {
		t.Fatalf("legacy InProgress run at/after legacy live.StartedAt = %d, want 0 (deduplicated)", len(got))
	}
}

func TestLeftConsistencyLastStepAndArchivedFallbackDuringRetry(t *testing.T) {
	t.Parallel()
	f := newFixture()
	attempt2Done := now.Add(-30 * time.Minute)
	attempt3Issued := now.Add(-10 * time.Minute)
	rec := record("KW-CONSIST", store.Queued, "Consistent live tokens during retry", "running")
	rec.Attempts = 3
	rec.Task = task.Task{
		ID:     "KW-CONSIST",
		Kind:   task.KindNew,
		Issued: attempt3Issued,
		Budget: task.Budget{MaxTokens: 7_500_000},
	}
	rec.AddRun(store.Run{
		TaskID:     "KW-CONSIST",
		Issued:     now.Add(-time.Hour),
		FinishedAt: attempt2Done,
		Stage:      "run",
		Mode:       "implementing",
		Outcome:    string(task.Failed),
		Rounds:     1,
		Tokens:     323302,
		Usage:      task.Usage{Input: 303031, Output: 20271, CacheRead: 3941756},
	})
	f.recs = []store.Record{rec}
	f.snap = queue.Snapshot{Claimed: []queue.Entry{{TaskID: "kw-consist", Since: attempt3Issued}}}
	// Simulate non-resume retry where out/result.json was cleared while Attempt 2 sits in attempts/.
	f.page.Left = func(string) (RunLeft, error) {
		return RunLeft{}, errors.New("KW-CONSIST left no outputs")
	}
	f.page.TaskPasses = func(string) ([]PassLeft, error) {
		return []PassLeft{
			{Seq: 1, Left: RunLeft{TaskID: "OTHER-TASK", FinishedAt: attempt2Done, Outcome: string(task.Failed)}},
			{Seq: 2, Left: RunLeft{TaskID: "KW-CONSIST", FinishedAt: attempt2Done.Add(-15 * time.Minute), Outcome: string(task.Failed)}},
			{Seq: 3, Left: RunLeft{
				TaskID:     "KW-CONSIST",
				Mode:       "implementing",
				StartedAt:  attempt2Done.Add(-10 * time.Minute),
				FinishedAt: attempt2Done,
				Outcome:    string(task.Failed),
				Reason:     "attempt 2 stalled",
				Usage:      task.Usage{Input: 303031, Output: 20271, CacheRead: 3941756},
				Rounds:     []RoundSummary{{N: 1, AgentSeconds: 60, Tokens: 323302, Usage: task.Usage{Input: 303031, Output: 20271, CacheRead: 3941756}, Verdict: "stalled"}},
			}},
		}, nil
	}

	step := 14
	var prog RunProgress
	f.page.Progress = func(string) (RunProgress, bool, error) { return prog, true, nil }

	cases := []struct {
		name              string
		p                 RunProgress
		wantOutcome       string
		wantRecordToks    string
		wantRecordRowIn   string
		wantRecordRowOut  string
		wantGauge         string
		wantGaugeSub      string
		wantRoundTok      string
		wantRoundRowIn    string
		wantRoundRowOut   string
		wantPassRoundCell string
		wantLastStep      string
	}{
		{
			name: "round 1 agent",
			p: RunProgress{
				TaskID:         "KW-CONSIST",
				Issued:         attempt3Issued,
				Mode:           "implementing",
				Stage:          string(task.StageAgent),
				Round:          1,
				MaxRounds:      5,
				StartedAt:      attempt3Issued,
				UpdatedAt:      now.Add(-5 * time.Second),
				MaxTokens:      7_500_000,
				StepIndex:      &step,
				StepTool:       "edit_file",
				StepBreadcrumb: "step 14 edit_file agy.go",
				TotalTokens:    120_000,
				Usage:          task.Usage{Input: 100_000, Output: 20_000, Thinking: 5_000, CacheRead: 900_000},
				RoundTokens:    120_000,
				RoundUsage:     task.Usage{Input: 100_000, Output: 20_000, Thinking: 5_000, CacheRead: 900_000},
				LastStepUsage:  &task.Usage{Input: 12_000, Output: 1_500, Thinking: 400, CacheRead: 80_000},
			},
			wantOutcome:       "running (agent)",
			wantRecordToks:    "443,302 tokens",
			wantRecordRowIn:   `<td class="num">100,000</td>`,
			wantRecordRowOut:  `<td class="num">20,000, 5,000 of it thinking</td>`,
			wantGauge:         "120,000 / 7,500,000",
			wantGaugeSub:      "In 100,000 · Out 20,000 (5,000 thinking) · Cache 900,000 (90.0%)",
			wantRoundTok:      "In 100,000 · Out 20,000 (5,000 thinking) · Cache 900,000 (90.0%)",
			wantRoundRowIn:    `<td class="num">100,000</td>`,
			wantRoundRowOut:   `<td class="num">20,000, 5,000 of it thinking</td>`,
			wantPassRoundCell: `<td class="num">round 1</td>`,
			wantLastStep:      "In 12,000 · Out 1,500 (400 thinking) · Cache 80,000 (87.0%)",
		},
		{
			name: "round 2 agent",
			p: RunProgress{
				TaskID:        "KW-CONSIST",
				Issued:        attempt3Issued,
				Mode:          "implementing",
				Stage:         string(task.StageAgent),
				Round:         2,
				MaxRounds:     5,
				StartedAt:     attempt3Issued,
				UpdatedAt:     now.Add(-5 * time.Second),
				MaxTokens:     7_500_000,
				StepIndex:     &step,
				TotalTokens:   200_000,
				Usage:         task.Usage{Input: 170_000, Output: 30_000, Thinking: 8_000, CacheRead: 1_700_000},
				RoundTokens:   80_000,
				RoundUsage:    task.Usage{Input: 70_000, Output: 10_000, Thinking: 3_000, CacheRead: 800_000},
				LastStepUsage: &task.Usage{Input: 9_000, Output: 1_000, Thinking: 200, CacheRead: 60_000},
				Rounds:        []RoundSummary{{N: 1, AgentSeconds: 45, Tokens: 120_000, Usage: task.Usage{Input: 100_000, Output: 20_000, Thinking: 5_000, CacheRead: 900_000}, Verdict: "check test failed"}},
			},
			wantOutcome:       "running (agent)",
			wantRecordToks:    "523,302 tokens",
			wantRecordRowIn:   `<td class="num">170,000</td>`,
			wantRecordRowOut:  `<td class="num">30,000, 8,000 of it thinking</td>`,
			wantGauge:         "200,000 / 7,500,000",
			wantGaugeSub:      "In 170,000 · Out 30,000 (8,000 thinking) · Cache 1,700,000 (90.9%)",
			wantRoundTok:      "In 70,000 · Out 10,000 (3,000 thinking) · Cache 800,000 (92.0%)",
			wantRoundRowIn:    `<td class="num">70,000</td>`,
			wantRoundRowOut:   `<td class="num">10,000, 3,000 of it thinking</td>`,
			wantPassRoundCell: `<td class="num">round 2</td>`,
			wantLastStep:      "In 9,000 · Out 1,000 (200 thinking) · Cache 60,000 (87.0%)",
		},
		{
			name: "round 2 checks",
			p: RunProgress{
				TaskID:        "KW-CONSIST",
				Issued:        attempt3Issued,
				Mode:          "implementing",
				Stage:         string(task.StageChecks),
				Round:         2,
				MaxRounds:     5,
				StartedAt:     attempt3Issued,
				UpdatedAt:     now.Add(-5 * time.Second),
				MaxTokens:     7_500_000,
				TotalTokens:   200_000,
				Usage:         task.Usage{Input: 170_000, Output: 30_000, Thinking: 8_000, CacheRead: 1_700_000},
				RoundTokens:   80_000,
				RoundUsage:    task.Usage{Input: 70_000, Output: 10_000, Thinking: 3_000, CacheRead: 800_000},
				LastStepUsage: &task.Usage{Input: 9_000, Output: 1_000, Thinking: 200, CacheRead: 60_000},
				Rounds:        []RoundSummary{{N: 1, AgentSeconds: 45, Tokens: 120_000, Usage: task.Usage{Input: 100_000, Output: 20_000, Thinking: 5_000, CacheRead: 900_000}, Verdict: "check test failed"}},
			},
			wantOutcome:       "running (checks)",
			wantRecordToks:    "523,302 tokens",
			wantRecordRowIn:   `<td class="num">170,000</td>`,
			wantRecordRowOut:  `<td class="num">30,000, 8,000 of it thinking</td>`,
			wantGauge:         "200,000 / 7,500,000",
			wantGaugeSub:      "In 170,000 · Out 30,000 (8,000 thinking) · Cache 1,700,000 (90.9%)",
			wantRoundTok:      "In 70,000 · Out 10,000 (3,000 thinking) · Cache 800,000 (92.0%)",
			wantRoundRowIn:    `<td class="num">70,000</td>`,
			wantRoundRowOut:   `<td class="num">10,000, 3,000 of it thinking</td>`,
			wantPassRoundCell: `<td class="num">round 2</td>`,
			wantLastStep:      "In 9,000 · Out 1,000 (200 thinking) · Cache 60,000 (87.0%)",
		},
		{
			name: "round 2 review",
			p: RunProgress{
				TaskID:        "KW-CONSIST",
				Issued:        attempt3Issued,
				Mode:          "implementing",
				Stage:         string(task.StageReview),
				Round:         2,
				MaxRounds:     5,
				StartedAt:     attempt3Issued,
				UpdatedAt:     now.Add(-5 * time.Second),
				MaxTokens:     7_500_000,
				TotalTokens:   200_000,
				Usage:         task.Usage{Input: 170_000, Output: 30_000, Thinking: 8_000, CacheRead: 1_700_000},
				RoundTokens:   80_000,
				RoundUsage:    task.Usage{Input: 70_000, Output: 10_000, Thinking: 3_000, CacheRead: 800_000},
				LastStepUsage: &task.Usage{Input: 9_000, Output: 1_000, Thinking: 200, CacheRead: 60_000},
				Rounds:        []RoundSummary{{N: 1, AgentSeconds: 45, Tokens: 120_000, Usage: task.Usage{Input: 100_000, Output: 20_000, Thinking: 5_000, CacheRead: 900_000}, Verdict: "check test failed"}},
			},
			wantOutcome:       "running (review)",
			wantRecordToks:    "523,302 tokens",
			wantRecordRowIn:   `<td class="num">170,000</td>`,
			wantRecordRowOut:  `<td class="num">30,000, 8,000 of it thinking</td>`,
			wantGauge:         "200,000 / 7,500,000",
			wantGaugeSub:      "In 170,000 · Out 30,000 (8,000 thinking) · Cache 1,700,000 (90.9%)",
			wantRoundTok:      "In 70,000 · Out 10,000 (3,000 thinking) · Cache 800,000 (92.0%)",
			wantRoundRowIn:    `<td class="num">70,000</td>`,
			wantRoundRowOut:   `<td class="num">10,000, 3,000 of it thinking</td>`,
			wantPassRoundCell: `<td class="num">round 2</td>`,
			wantLastStep:      "In 9,000 · Out 1,000 (200 thinking) · Cache 60,000 (87.0%)",
		},
	}

	key := "/" + testKey + "/"
	for _, tc := range cases {
		prog = tc.p
		recBody := f.get(t, key+"record/KW-CONSIST").Body.String()
		for _, want := range []string{
			`<tr class="round-active">`,
			`<span class="state running">` + tc.wantOutcome + `</span>`,
			tc.wantRecordToks,
			tc.wantRecordRowIn,
			tc.wantRecordRowOut,
		} {
			if !strings.Contains(recBody, want) {
				t.Errorf("%s: /record missing %q:\n%s", tc.name, want, recBody)
			}
		}

		leftBody := f.get(t, key+"record/KW-CONSIST/left").Body.String()
		for _, want := range []string{
			tc.wantGauge,
			tc.wantGaugeSub,
			`<dt>Round tokens</dt><dd class="num">` + tc.wantRoundTok + `</dd>`,
			`<dt>Last step</dt><dd class="num">` + tc.wantLastStep + `</dd>`,
			tc.wantRoundRowIn,
			tc.wantRoundRowOut,
			`<td>Pass 4</td><td class="mono">implementing</td><td>` + tc.wantOutcome + `</td>` + tc.wantPassRoundCell,
			`<td class="num">` + tc.wantGaugeSub + `</td>`,
			`Previous finished run —`,
			`its archived outputs hold it`,
			`<h2>What its last run left</h2><span class="muted">previous finished pass</span>`,
			`<h2>Last finished run's rounds (1..N)</h2>`,
			`attempt 2 stalled`,
		} {
			if !strings.Contains(leftBody, want) {
				t.Errorf("%s: /left missing %q:\n%s", tc.name, want, leftBody)
			}
		}
		if strings.Contains(leftBody, "can&#39;t be read") {
			t.Errorf("%s: /left showed read error despite archived pass:\n%s", tc.name, leftBody)
		}
	}
}

func TestLeftRendersHydrationPodAndHandlesLookupErrors(t *testing.T) {
	t.Parallel()
	f := newFixture()
	planned := record("KW-HYD-L1", store.Planned, "Hydrated plan", "ready for approval")
	foundErr := record("KW-HYD-L2", store.Found, "Hydration read error", "pending")
	f.recs = []store.Record{planned, foundErr}
	f.page.Hydration = func(id string) (HydrationInfo, error) {
		if id == "KW-HYD-L2" {
			return HydrationInfo{}, errors.New("corrupt bundle")
		}
		return HydrationInfo{
			HasBundle:     true,
			NativeItems:   3,
			StagedFiles:   2,
			TotalLinks:    2,
			HydratedLinks: 1,
			LinkWarnings:  1,
			MCPTools:      2,
		}, nil
	}

	key := "/" + testKey + "/"
	w := f.get(t, key+"record/KW-HYD-L1/left")
	if w.Code != http.StatusOK {
		t.Fatalf("GET /left KW-HYD-L1 = %d", w.Code)
	}
	body := w.Body.String()
	for _, want := range []string{
		`class="wf-hydrator wf-hyd-warn"`,
		`3 items · 2 files`,
		`1/2 · warn`,
		`warning`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("/left hydration pod missing %q", want)
		}
	}

	wErr := f.get(t, key+"record/KW-HYD-L2/left")
	if wErr.Code != http.StatusOK {
		t.Fatalf("GET /left KW-HYD-L2 = %d", wErr.Code)
	}
	if !strings.Contains(wErr.Body.String(), `class="wf-hydrator"`) {
		t.Errorf("/left with Hydration error did not render fallback hydrator pod")
	}
}
