package page

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/queue"
	"github.com/jkjamies/agy-sdlc/internal/store"
	"github.com/jkjamies/agy-sdlc/internal/task"
)

func TestARecordShowsWhatItsLastRunLeft(t *testing.T) {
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
	if body := f.get(t, key+"record/KW-1/left").Body.String(); strings.Contains(body, "Only its start") || !strings.Contains(body, "/h/out/change.patch") {
		t.Errorf("a whole patch:\n%s", body)
	}
	// Outputs that can't be read say why.
	f.page.Left = func(string) (RunLeft, error) { return RunLeft{}, errors.New("kodalitywasm-pr7-r1 left no outputs") }
	if body := f.get(t, key+"record/KW-1/left").Body.String(); !strings.Contains(body, "can&#39;t be read: kodalitywasm-pr7-r1 left no outputs") {
		t.Errorf("outputs that can't be read:\n%s", body)
	}
}

func TestAPrunedRecordSaysItsFilesWereCleared(t *testing.T) {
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
	f := newFixture()
	f.recs = []store.Record{record("KW-1", store.Waiting, "Add a sitemap", "waits for a plan")}
	f.page.Left = func(string) (RunLeft, error) {
		t.Error("Left() asked of a record with no run")
		return RunLeft{}, nil
	}
	key := "/" + testKey + "/"
	if body := f.get(t, key+"record/KW-1").Body.String(); strings.Contains(body, "/left") {
		t.Errorf("a record with no run links to what it left:\n%s", body)
	}
	if body := f.get(t, key+"record/KW-1/left").Body.String(); !strings.Contains(body, "It has no finished run to show yet.") {
		t.Errorf("GET left of a record with no run:\n%s", body)
	}
	for _, path := range []string{"record/KW-1/other", "record/KW-1/left/x", "record/KW-9/left", "record/../left"} {
		if w := f.get(t, key+path); w.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d; want 404", path, w.Code)
		}
	}
}

func TestARecordsTaskInFlightCanBeCancelled(t *testing.T) {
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
		"431,529", "2m5s", "1m1s", "30s", "gemini-4-argon<", "&lt;b&gt;repo&lt;/b&gt;"} {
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
