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
		Rounds: []RoundSummary{{
			N:      1,
			Checks: []LeftCheck{{Name: "build", OK: true, Took: 12 * time.Second}, {Name: "test", Took: 41 * time.Second}},
			Failed: "test", Tail: "--- FAIL: TestParse <script>", TailAt: "/h/out/logs/round-1-test.log",
			Review: &LeftReview{
				Blocking:   1,
				BySeverity: map[string]int{"major": 1},
				Findings:   []LeftFinding{{Severity: "major", File: "x.go", Line: 3, Title: "off by one"}},
			},
		}},
		Patch: "diff --git a/x b/x\n--- a/x\n+++ b/x\n@@ -1 +1 @@\n--- a removed line\n-old\n+<new>\n same\n", PatchCut: true, PatchAt: "/h/out/change.patch",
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
		"<h2>Checks (1..N)</h2>", "1 checked round", "latest · failed: test",
		`<td class="mono">build</td><td><span class="state ok">passed</span></td><td class="num">12s</td>`,
		`<td class="mono">test</td><td><span class="state fail">failed</span></td><td class="num">41s</td>`,
		"The end of test's log", "Its log is at <span class=\"mono\">/h/out/logs/round-1-test.log</span>", "<pre>--- FAIL: TestParse &lt;script&gt;</pre>",
		"<h2>Review findings (1..N)</h2>", "1 reviewed round", `<span class="state fail">major</span>`, "x.go:3", "off by one",
		// The patch, collapsed by default with stats and truncated pill in summary,
		// and a line of each kind inside .pass-body, its text escaped, + too: a
		// removed line that starts "--" is still one.
		`<section class="panel" id="patch" aria-label="The patch">`,
		`<details class="pass-group" data-disclosure="patch-kw-1">`,
		`<h2>The patch</h2><span class="muted num">1 file · <span class="patch-add">+1</span> / <span class="patch-del">-2</span></span><span class="state warn">truncated</span>`,
		`<div class="pass-body">`,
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
	if strings.Contains(body, `data-disclosure="patch-kw-1" open`) {
		t.Errorf("patch disclosure should render collapsed by default:\n%s", body)
	}
	// Single-round passes show no dropdowns in Checks or Review findings.
	if strings.Contains(body, `data-disclosure="left-checks-`) || strings.Contains(body, `data-disclosure="left-review-`) {
		t.Errorf("single-round pass rendered unexpected round dropdown:\n%s", body)
	}
	for _, bad := range []string{"<b>", "<script>", "<new>", "\u202e"} {
		if strings.Contains(body, bad) {
			t.Errorf("what the run left has %q, from what the worker wrote", bad)
		}
	}
	// A patch shown whole says only where it is, and omits the truncated pill.
	left.PatchCut = false
	left.Steps = "[+0.1s] step read_file <script>\n"
	left.StepsAt = "/h/out/logs/agent-1.steps.log"
	stepBody := f.get(t, key+"record/KW-1/left").Body.String()
	if strings.Contains(stepBody, "Only its start") || strings.Contains(stepBody, `<span class="state warn">truncated</span>`) || !strings.Contains(stepBody, "/h/out/change.patch") {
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

func TestARecordsTaskInFlightCanBePaused(t *testing.T) {
	t.Parallel()
	f := newFixture()
	queued := record("KW-1", store.Queued, "Add a sitemap", "handed to the worker")
	queued.Task = task.Task{ID: "KW-1", Kind: task.KindNew}
	fixing := record("KW-2", store.Fixing, "Fix it", "fix round 1")
	fixing.PR = 7
	fixing.Task = task.Task{ID: "kodalitywasm-pr7-r1", Kind: task.KindResolve}
	published := record("KW-3", store.Published, "Done", "pushed abc")
	published.PR = 7
	f.recs = []store.Record{queued, fixing, published}
	key := "/" + testKey + "/"
	for id, want := range map[string]struct{ pause, cancel, drop bool }{
		"KW-1": {pause: true, cancel: true, drop: false},
		"KW-2": {pause: true, cancel: false, drop: true},
		"KW-3": {pause: false, cancel: false, drop: true},
	} {
		body := f.get(t, key+"record/"+id).Body.String()
		if got := strings.Contains(body, `action="`+key+`pause-record"`); got != want.pause {
			t.Errorf("%s offers a pause: %v, want %v", id, got, want.pause)
		}
		if got := strings.Contains(body, `action="`+key+`cancel"`); got != want.cancel {
			t.Errorf("%s offers a cancel: %v, want %v", id, got, want.cancel)
		}
		if got := strings.Contains(body, `action="`+key+`drop"`); got != want.drop {
			t.Errorf("%s offers a drop: %v, want %v", id, got, want.drop)
		}
	}
	if w := f.post(t, key+"pause-record", url.Values{"id": {"KW-1"}}, nil); w.Code != http.StatusSeeOther || len(f.acted) != 1 || f.acted[0] != (Action{Kind: ActionPauseRecord, ID: "KW-1"}) {
		t.Fatalf("POST pause-record = %d, acted %+v", w.Code, f.acted)
	}
	if w := f.post(t, key+"cancel", url.Values{"id": {"KW-1"}}, nil); w.Code != http.StatusSeeOther || len(f.acted) != 2 || f.acted[1] != (Action{Kind: ActionCancel, ID: "KW-1"}) {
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
	rec.AddRun(store.Run{FinishedAt: now.Add(-time.Hour), Model: task.Model{ID: "gemini-4-argon‮"}, Rounds: 2, ReviewStats: task.ReviewStats{CLIReviews: 1},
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
	allTimeIdx := strings.Index(body, "<h2>All time</h2>")
	if allTimeIdx < 0 {
		t.Fatalf("usage lacks All time section")
	}
	allTime := body[allTimeIdx:]
	for _, want := range []string{
		`<th scope="col">By model</th>`, `<th scope="row" class="mono">gemini-4-argon</th>`, `<th scope="row" class="mono">gemini-3.8-flash</th>`,
		`<th scope="col">By repo</th>`, `<th scope="row">kodalitywasm</th>`,
		`<th scope="col">By stage</th>`, `<th scope="row">run</th>`, `<th scope="row">triage</th>`,
	} {
		if !strings.Contains(allTime, want) {
			t.Errorf("All time section lacks %q:\n%s", want, allTime)
		}
	}
	if strings.Contains(body, "Model ·") {
		t.Errorf("usage unexpectedly rendered per-model CodeRabbit rows:\n%s", body)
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

	// Rounds without structured Usage render dashes; Round 2 without RoundUsage
	// does NOT leak cumulative live.Usage.
	f.page.Progress = func(string) (RunProgress, bool, error) {
		return RunProgress{
			TaskID:    "KW-20",
			StartedAt: now.Add(-time.Minute),
			Round:     2,
			MaxTokens: 100000,
			Usage:     task.Usage{Input: 4000, Output: 1000},
			Stage:     "cloning",
			Rounds: []RoundSummary{
				{N: 1, Verdict: "continued"},
			},
		}, true, nil
	}
	f.page.Left = func(string) (RunLeft, error) {
		return RunLeft{
			TaskID:  "KW-20-r1",
			Outcome: "needs_human",
			Rounds: []RoundSummary{
				{N: 1, Usage: task.Usage{Input: 1200, Output: 300}},
				{N: 2, Usage: task.Usage{Input: 2000, Output: 500}},
			},
		}, nil
	}
	roundSumBody := f.get(t, "/"+testKey+"/record/KW-20/left").Body.String()
	for _, want := range []string{
		`<td class="num">—</td><td class="num">—</td><td class="num">—</td>`,
		`<dt>Tokens</dt><dd class="num">In 3,200 · Out 800 · Cache 0</dd>`,
	} {
		if !strings.Contains(roundSumBody, want) {
			t.Errorf("KW-20/left structured round sum missing %q:\n%s", want, roundSumBody)
		}
	}

	// Helpers unit checks: zero cache omits %, negative clamped, round 1 Usage fallback, round 2 isolation.
	if got := formatCacheReads(task.Usage{Input: -5, CacheRead: 0}); got != "0" {
		t.Fatalf("formatCacheReads(zero) = %q, want 0", got)
	}
	if got := formatUsageLine(task.Usage{Input: 1000, Output: 200, CacheRead: 0}); got != "In 1,000 · Out 200 · Cache 0" {
		t.Fatalf("formatUsageLine(zero cache) = %q", got)
	}
	r1Fallback := activeRoundRow(now, RunProgress{Round: 1, Stage: "agent", Usage: task.Usage{Input: 10000, Output: 2000}})
	if r1Fallback.Input != "10,000" || r1Fallback.Output != "2,000" || r1Fallback.CacheReads != "0" {
		t.Fatalf("activeRoundRow(round 1 Usage fallback) = %+v", r1Fallback)
	}
	r2Empty := activeRoundRow(now, RunProgress{Round: 2, Stage: "agent", Usage: task.Usage{Input: 10000, Output: 2000}})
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
			Rounds:  []RoundSummary{{N: 1, Tokens: 2400, Usage: task.Usage{Input: 2000, Output: 400}, Checks: []LeftCheck{{Name: "test", OK: true, Took: 5 * time.Second}}, Review: &LeftReview{Clean: true}, Verdict: "ready"}},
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
			Rounds:     []RoundSummary{{N: 1, Checks: []LeftCheck{{Name: "test", OK: true, Took: 5 * time.Second}}, Review: &LeftReview{Clean: true}, Verdict: "ready"}},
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
			Rounds:     []RoundSummary{{N: 1, Checks: []LeftCheck{{Name: "test", OK: true, Took: 2 * time.Second}}, Review: &LeftReview{Clean: true}}},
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
			Rounds:     []RoundSummary{{N: 1, Checks: []LeftCheck{{Name: "test", OK: true, Took: 2 * time.Second}}, Review: &LeftReview{Clean: false, Blocking: 1}}},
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

func TestLeftShowsPerRoundChecksAndReviewFindingsHistoryInAscendingOrder(t *testing.T) {
	t.Parallel()
	f := newFixture()
	rec := record("KW-84", store.Published, "Per-round history", "ready")
	rec.PR = 84
	rec.Runs = []store.Run{{TaskID: "KW-84", Stage: "run", FinishedAt: now.Add(-5 * time.Minute), Outcome: string(task.ReadyForPR), Rounds: 3}}
	f.recs = []store.Record{rec}
	f.page.Left = func(string) (RunLeft, error) {
		return RunLeft{
			TaskID:     "KW-84",
			Outcome:    string(task.ReadyForPR),
			StartedAt:  now.Add(-20 * time.Minute),
			FinishedAt: now.Add(-5 * time.Minute),
			Rounds: []RoundSummary{
				{
					N: 1, AgentSeconds: 120,
					Checks: []LeftCheck{
						{Name: "fmt", OK: true, Took: 0},
						{Name: "cover", OK: false, Took: 24 * time.Second},
					},
					Failed:  "cover",
					Tail:    "--- FAIL: TestHydrate <img onerror=alert(1)>",
					TailAt:  "/out/logs/round-1-cover.log",
					Verdict: "check cover failed",
				},
				{
					N: 2, AgentSeconds: 60,
					Checks: []LeftCheck{
						{Name: "fmt", OK: true, Took: 1 * time.Second},
						{Name: "cover", OK: true, Took: 20 * time.Second},
					},
					Review: &LeftReview{
						Seconds:    90,
						Blocking:   2,
						BySeverity: map[string]int{"major": 3, "minor": 1},
						Findings: []LeftFinding{
							{Severity: "major", File: "a.go", Line: 10, Title: "Fence cached descriptions."},
							{Severity: "major", File: "b.go", Line: 20, Title: "Question: Does schema allow empty?", Question: true},
							{Severity: "minor", File: "c.go", Line: 30, Title: "Rename helper."},
							{Severity: "medium", File: "d.go", Line: 40, Title: "Check bounds."},
							{Severity: "", File: "", Title: "Unknown sev finding."},
							{Severity: "custom", File: "e.go", Title: "Custom sev finding."},
						},
					},
					Verdict: "2 blocking findings",
				},
				{
					N: 3, AgentSeconds: 30,
					Checks: []LeftCheck{
						{Name: "fmt", OK: true, Took: 1 * time.Second},
						{Name: "cover", OK: true, Took: 19 * time.Second},
					},
					Review:  &LeftReview{Seconds: 45, Clean: true},
					Verdict: "clean",
				},
			},
		}, nil
	}

	body := f.get(t, "/"+testKey+"/record/KW-84/left").Body.String()
	for _, want := range []string{
		"3 rounds · 15m",
		"<h2>Checks (1..N)</h2>",
		"3 checked rounds",
		`<details class="pass-group" data-disclosure="left-checks-r1">`,
		`<span class="state fail">failed: cover</span>`,
		`1/2 passed`,
		"--- FAIL: TestHydrate &lt;img onerror=alert(1)&gt;",
		`<details class="pass-group" data-disclosure="left-checks-r2">`,
		`<span class="state ok">passed</span>`,
		`2/2 passed · 21s`,
		`<div class="round-latest-head"><span class="pass-title">Round 3</span><span class="state ok">latest · passed</span><span class="muted num">2/2 passed · 20s</span></div>`,
		"<h2>Review findings (1..N)</h2>",
		"2 reviewed rounds",
		`<details class="pass-group" data-disclosure="left-review-r2">`,
		`<span class="state fail">2 blocking</span>`,
		`3 major, 1 minor · 1m 30s`,
		`<span class="state fail">major</span>`,
		`<span class="state warn">question</span>`,
		`<span class="state">minor</span>`,
		`<span class="state warn">medium</span>`,
		`<span class="state fail">unknown</span>`,
		`<span class="state fail">custom</span>`,
		`<div class="round-latest-head"><span class="pass-title">Round 3</span><span class="state ok">latest · clean</span><span class="muted num">0 findings · 45s</span></div>`,
		`<p class="muted round-empty">No findings in this round.</p>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("KW-84/left missing %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, `<img onerror=`) {
		t.Errorf("KW-84/left leaked unescaped HTML:\n%s", body)
	}
	// Latest round must not be wrapped in a disclosure, and order must be strictly ascending.
	if strings.Contains(body, `data-disclosure="left-checks-r3"`) || strings.Contains(body, `data-disclosure="left-review-r3"`) {
		t.Errorf("latest round must not be collapsed into a disclosure:\n%s", body)
	}
	r1Idx := strings.Index(body, `data-disclosure="left-checks-r1"`)
	r2Idx := strings.Index(body, `data-disclosure="left-checks-r2"`)
	r3Idx := strings.Index(body, `<span class="state ok">latest · passed</span>`)
	if !(r1Idx > 0 && r1Idx < r2Idx && r2Idx < r3Idx) {
		t.Errorf("checks rounds not in strict ascending order: r1=%d r2=%d r3=%d", r1Idx, r2Idx, r3Idx)
	}
	rev2Idx := strings.Index(body, `data-disclosure="left-review-r2"`)
	rev3Idx := strings.Index(body, `<span class="state ok">latest · clean</span>`)
	if !(rev2Idx > 0 && rev2Idx < rev3Idx) {
		t.Errorf("review rounds not in strict ascending order: rev2=%d rev3=%d", rev2Idx, rev3Idx)
	}

	// Incomplete review and non-clean zero-blocking review render distinct badges and empty text.
	f.page.Left = func(string) (RunLeft, error) {
		return RunLeft{
			TaskID:  "KW-84",
			Outcome: string(task.Failed),
			Rounds: []RoundSummary{
				{N: 0, Review: &LeftReview{Clean: false, Blocking: 0, Findings: []LeftFinding{{Severity: "minor", File: "x.go", Title: "minor threshold"}}}},
				{N: 0, Review: &LeftReview{Incomplete: "rate limited"}},
			},
		}, nil
	}
	incBody := f.get(t, "/"+testKey+"/record/KW-84/left").Body.String()
	for _, want := range []string{
		`<span class="state fail">findings</span>`,
		`1 finding`,
		`<span class="state warn">latest · incomplete</span>`,
		`Review did not finish: rate limited.`,
	} {
		if !strings.Contains(incBody, want) {
			t.Errorf("incomplete review /left missing %q:\n%s", want, incBody)
		}
	}
}

func TestPatchSummaryAndCollapsiblePatchPanel(t *testing.T) {
	t.Parallel()
	for input, want := range map[string]string{
		"KW-1":   "patch-kw-1",
		"  kw-2": "patch-kw-2",
		"":       "patch",
	} {
		if got := patchDisclosureKey(input); got != want {
			t.Errorf("patchDisclosureKey(%q) = %q, want %q", input, got, want)
		}
	}

	multiFilePatch := "diff --git a/a.go b/a.go\nnew file mode 100644\n--- /dev/null\n+++ b/a.go\n@@ -0,0 +1,2 @@\n+line1\n+line2\n" +
		"diff --git a/b.go b/b.go\n--- a/b.go\n+++ b/b.go\n@@ -1,2 +1,1 @@\n--- double-dash removed\n same\n"
	cases := []struct {
		name  string
		patch string
		want  patchSummary
	}{
		{
			name:  "empty",
			patch: "",
			want:  patchSummary{},
		},
		{
			name:  "withheld",
			patch: "(withheld: it looked like it held a credential)",
			want:  patchSummary{},
		},
		{
			name:  "binary",
			patch: "diff --git a/img.png b/img.png\nBinary files /dev/null and b/img.png differ\n",
			want:  patchSummary{Files: 1, HasStats: true},
		},
		{
			name:  "headerless_hunk",
			patch: "@@ -1 +1 @@\n-old\n+new\n",
			want:  patchSummary{Added: 1, Deleted: 1, HasStats: true},
		},
		{
			name:  "multi_file",
			patch: multiFilePatch,
			want:  patchSummary{Files: 2, Added: 2, Deleted: 1, HasStats: true},
		},
	}
	for _, tc := range cases {
		if got := summarizePatch(tc.patch); got != tc.want {
			t.Errorf("%s: summarizePatch() = %+v, want %+v", tc.name, got, tc.want)
		}
	}

	f := newFixture()
	rec := record("KW-86", store.Published, "Collapsible patch panel", "ready")
	rec.PR = 86
	rec.Runs = []store.Run{{TaskID: "KW-86", Stage: "run", FinishedAt: now.Add(-5 * time.Minute), Outcome: string(task.ReadyForPR), Rounds: 1}}
	f.recs = []store.Record{rec}

	var curLeft RunLeft
	f.page.Left = func(string) (RunLeft, error) { return curLeft, nil }
	key := "/" + testKey + "/"

	twoFilePatch := "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1 +1,2 @@\n+first\n+second\n" +
		"diff --git a/b.go b/b.go\n--- a/b.go\n+++ b/b.go\n@@ -1 +1 @@\n-removed\n"
	curLeft = RunLeft{
		TaskID:  "KW-86",
		Outcome: string(task.ReadyForPR),
		Patch:   twoFilePatch,
		PatchAt: "/h/out/change.patch",
	}
	multiBody := f.get(t, key+"record/KW-86/left").Body.String()
	for _, want := range []string{
		`<section class="panel" id="patch" aria-label="The patch">`,
		`<details class="pass-group" data-disclosure="patch-kw-86">`,
		`<h2>The patch</h2><span class="muted num">2 files · <span class="patch-add">+2</span> / <span class="patch-del">-1</span></span></summary>`,
		`<div class="pass-body">`,
		`The whole patch is at <span class="mono">/h/out/change.patch</span>.`,
	} {
		if !strings.Contains(multiBody, want) {
			t.Errorf("multi-file /left missing %q:\n%s", want, multiBody)
		}
	}
	if strings.Contains(multiBody, `<span class="state warn">truncated</span>`) || strings.Contains(multiBody, `data-disclosure="patch-kw-86" open`) {
		t.Errorf("non-truncated patch rendered truncated pill or open attribute:\n%s", multiBody)
	}

	curLeft = RunLeft{TaskID: "KW-86", Outcome: string(task.NeedsHuman), Patch: "(withheld: it looked like it held a credential)", PatchAt: "/h/out/change.patch"}
	withheldBody := f.get(t, key+"record/KW-86/left").Body.String()
	if !strings.Contains(withheldBody, `<summary class="pass-head"><h2>The patch</h2></summary>`) || strings.Contains(withheldBody, `class="patch-add"`) || strings.Contains(withheldBody, `class="patch-del"`) || strings.Contains(withheldBody, "0 files") {
		t.Errorf("withheld patch rendered unexpected stats:\n%s", withheldBody)
	}

	curLeft = RunLeft{TaskID: "KW-86", Outcome: string(task.ReadyForPR), Patch: "@@ -1 +1 @@\n-old\n+new\n"}
	hunkBody := f.get(t, key+"record/KW-86/left").Body.String()
	if !strings.Contains(hunkBody, `<h2>The patch</h2><span class="muted num"><span class="patch-add">+1</span> / <span class="patch-del">-1</span></span></summary>`) || strings.Contains(hunkBody, "0 files") {
		t.Errorf("headerless hunk /left summary unexpected:\n%s", hunkBody)
	}

	curLeft = RunLeft{TaskID: "KW-86", Outcome: string(task.ReadyForPR)}
	emptyBody := f.get(t, key+"record/KW-86/left").Body.String()
	if strings.Contains(emptyBody, `id="patch"`) {
		t.Errorf("empty patch unexpectedly rendered #patch section:\n%s", emptyBody)
	}
}

func TestLeftPureViewBuildersCoverLiveHistoryAndDiff(t *testing.T) {
	t.Parallel()
	if got := gaugeLevel(0, 100); got != "" {
		t.Errorf("gaugeLevel(0, 100) = %q", got)
	}
	if got := gaugeLevel(75, 100); got != "warn" {
		t.Errorf("gaugeLevel(75, 100) = %q", got)
	}
	if got := gaugeLevel(90, 100); got != "high" {
		t.Errorf("gaugeLevel(90, 100) = %q", got)
	}
	gauges := buildGauges(now, RunProgress{
		StartedAt:     now.Add(-90 * time.Second),
		MaxDuration:   100 * time.Second,
		CheckFixes:    2,
		MaxCheckFixes: 4,
		Usage:         task.Usage{Input: 800, Output: 200, CacheRead: 200},
		MaxTokens:     1200,
	})
	if len(gauges) != 3 || gauges[0].Level != "high" || gauges[1].Text != "2 / 4" || gauges[2].Level != "warn" {
		t.Errorf("buildGauges = %+v", gauges)
	}

	rounds := []RoundSummary{
		{
			N:      1,
			Checks: []LeftCheck{{Name: "test", OK: false, Took: 5 * time.Second}},
			Failed: "test",
			Review: &LeftReview{
				Blocking:   1,
				BySeverity: map[string]int{"major": 1},
				Findings:   []LeftFinding{{Severity: "major", File: "a.go", Line: 12, Title: "bug"}, {Question: true, File: "a.go", Title: "check?"}},
			},
		},
		{
			N:      2,
			Checks: []LeftCheck{{Name: "test", OK: true, Took: 3 * time.Second}},
			Review: &LeftReview{Clean: true, Seconds: 4},
		},
	}
	ch := buildCheckHistory(rounds, disclosurePrefixLeft, logPrefixCurrent)
	if ch == nil || len(ch.Earlier) != 1 || ch.Earlier[0].DisclosureKey != "left-checks-r1" || ch.Latest.StatusClass != pillClassOK {
		t.Errorf("buildCheckHistory = %+v", ch)
	}
	rh := buildReviewHistory(rounds, disclosurePrefixLeft)
	if rh == nil || len(rh.Earlier) != 1 || rh.Earlier[0].DisclosureKey != "left-review-r1" || len(rh.Earlier[0].Findings) != 2 || rh.Earlier[0].Findings[1].SeverityLabel != severityQuestion {
		t.Errorf("buildReviewHistory = %+v", rh)
	}
	if cls, lbl := findingSeverityBadge(LeftFinding{}); cls != pillClassFail || lbl != severityUnknown {
		t.Errorf("findingSeverityBadge(empty) = %q, %q", cls, lbl)
	}

	if got := patchDisclosureKey("  "); got != disclosureKindPatch {
		t.Errorf("patchDisclosureKey(blank) = %q", got)
	}
	if got := patchDisclosureKey("KW-9"); got != "patch-kw-9" {
		t.Errorf("patchDisclosureKey(KW-9) = %q", got)
	}
	patch := "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1 +1 @@\n-old\n+new\n ctx\n"
	sum := summarizePatch(patch)
	if !sum.HasStats || sum.Files != 1 || sum.Added != 1 || sum.Deleted != 1 {
		t.Errorf("summarizePatch = %+v", sum)
	}
	lines := diff(patch)
	if len(lines) != 7 || lines[0].Kind != diffKindFile || lines[3].Kind != diffKindHunk || lines[4].Kind != diffKindDel || lines[5].Kind != diffKindAdd || lines[6].Kind != "" {
		t.Errorf("diff = %+v", lines)
	}
}
