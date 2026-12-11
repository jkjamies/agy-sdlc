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

func TestThePageShowsWhatWaitsOnTheOwnerAndWhatRuns(t *testing.T) {
	t.Parallel()
	f := newFixture()
	asked := record("KW-1", store.Approval, "Add a sitemap", "waiting for the owner's approval")
	asked.AskedAt = now.Add(-30 * time.Minute)
	askedLocal := record("KW-10", store.Approval, "Local stamp", "waiting for the owner's approval")
	askedLocal.AskedLocalAt = now.Add(-15 * time.Minute)
	notYet := record("KW-2", store.Approval, "Not asked yet", "planned")
	stuck := record("KW-3", store.Waiting, "Stuck", "the checks kept failing")
	withPR := record("KW-4", store.Waiting, "Its PR waits", "the fix rounds ran out")
	withPR.PR, withPR.PRURL = 56, "https://github.com/jkjamies/KodalityWasm/pull/56"
	running := record("KW-5", store.Queued, "Running now", "queued for the worker")
	queued := record("KW-6", store.Queued, "Next in line", "queued for the worker")
	published := record("KW-7", store.Published, "Open", "pull request opened")
	published.PR, published.PRURL = 57, "https://github.com/jkjamies/KodalityWasm/pull/57"
	declined := record("KW-8", store.Declined, "Declined", "not workable")
	merged := record("KW-9", store.Merged, "Merged", "merged")
	f.recs = []store.Record{asked, askedLocal, notYet, stuck, withPR, running, queued, published, declined, merged}
	f.snap = queue.Snapshot{Claimed: []queue.Entry{{TaskID: "kw-5", Since: now}}, Pending: []queue.Entry{{TaskID: "kw-6", Since: now}}}
	body := f.get(t, "/"+testKey+"/").Body.String()
	section := func(title string) string {
		_, after, ok := strings.Cut(body, "<h2>"+title+"</h2>")
		if !ok {
			t.Fatalf("no %s section in %s", title, body)
		}
		before, _, _ := strings.Cut(after, "<h2>")
		return before
	}
	for title, ids := range map[string][]string{
		"Needs you": {"KW-1", "KW-10", "KW-2", "KW-3", "KW-4"}, "Working": {"KW-5", "KW-6"},
		"Open pull requests": {"KW-7"}, "Done · last 7 days": {"KW-8", "KW-9"},
	} {
		s := section(title)
		for _, id := range ids {
			want := `class="record-link" href="/` + testKey + `/record/` + id + `"><span class="key">` + id + `</span>`
			if !strings.Contains(s, want) {
				t.Errorf("%s doesn't list %s:\n%s", title, id, s)
			}
		}
	}
	needs := section("Needs you")
	approve := `action="/` + testKey + `/approve"><input type="hidden" name="id" value="`
	retry := `action="/` + testKey + `/retry"><input type="hidden" name="id" value="`
	// Approve only once the request is posted, which settles the plan, and
	// with when it was, so a plan asked for since isn't approved unseen;
	// retry only before a pull request, as the orchestrator allows.
	for want, ok := range map[string]bool{approve + `KW-1"><input type="hidden" name="asked" value="` + asked.AskedAt.UTC().Format(time.RFC3339Nano) + `"`: true,
		approve + `KW-10"><input type="hidden" name="asked" value="` + askedLocal.ApprovalStamp() + `"`: true,
		approve + `KW-2"`: false, retry + `KW-3"`: true, retry + `KW-4"`: false} {
		if strings.Contains(needs, want) != ok {
			t.Errorf("Needs you has %s = %v, want %v", want, !ok, ok)
		}
	}
	if !strings.Contains(section("Done · last 7 days"), retry+`KW-8"`) || strings.Contains(section("Done · last 7 days"), retry+`KW-9"`) {
		t.Error("a declined record must offer a retry, and a merged one none")
	}
	working := section("Working")
	if !strings.Contains(working, "running") || !strings.Contains(working, "waiting, 1 in line") {
		t.Errorf("Working doesn't say which task runs and which waits:\n%s", working)
	}
	if q := section("The queue"); !strings.Contains(q, "kw-5</td><td>running") || !strings.Contains(q, "kw-6</td><td>waiting for the worker") {
		t.Errorf("the queue section = %s", q)
	}
	if !strings.Contains(body, `href="https://github.com/jkjamies/KodalityWasm/pull/57" rel="noreferrer noopener"`) {
		t.Error("an open pull request isn't linked, or not without a referrer")
	}
	if !strings.Contains(body, "Last pass 3m ago, in 14s. A pass runs every 2m.") {
		t.Errorf("the passes line is wrong:\n%s", body)
	}
	if !strings.Contains(body, `action="/`+testKey+`/pause"><button class="warn"><svg class="i" aria-hidden="true" focusable="false"><use href="#i-pause"/></svg>Pause orchestrator</button>`) || strings.Contains(body, "Paused since") {
		t.Error("a running orchestrator must offer Pause orchestrator, and say nothing of one")
	}
}

func TestARecordShowsItsHistoryNewestFirst(t *testing.T) {
	t.Parallel()
	f := newFixture()
	rec := record("KW-1", store.Approval, "Add a sitemap", "waiting for the owner's approval")
	rec.Plan = "1. Add lastmod\n2. Test it"
	rec.Questions = []string{"Include draft posts? (Recommended: no)"}
	rec.Discussion = []string{"Questions asked:\n1. Format?\n\nOwner's reply:\nUse XML."}
	rec.AskedAt = now
	f.recs = []store.Record{rec}
	w := f.get(t, "/"+testKey+"/record/kw-1")
	body := w.Body.String()
	if w.Code != http.StatusOK || !strings.Contains(body, "1. Add lastmod\n2. Test it") || !strings.Contains(body, "Include draft posts? (Recommended: no)") || !strings.Contains(body, "Use XML.") {
		t.Fatalf("GET the record = %d:\n%s", w.Code, body)
	}
	qIdx := strings.Index(body, `aria-label="Open questions"`)
	pIdx := strings.Index(body, `id="plan" aria-label="Plan"`)
	dIdx := strings.Index(body, `aria-label="Ticket discussion"`)
	if qIdx < 0 || pIdx < 0 || dIdx < 0 || !(qIdx < pIdx && pIdx < dIdx) {
		t.Errorf("record panel order wrong (questions=%d, plan=%d, discussion=%d):\n%s", qIdx, pIdx, dIdx, body)
	}
	wantDisc := `<details class="discussion-group" data-disclosure="ticket-discussion">` + "\n" + `<summary class="discussion-head"><h2>Prior Q&amp;A history (1)</h2></summary>`
	if !strings.Contains(body, wantDisc) {
		t.Errorf("record discussion panel is not a collapsed labeled disclosure:\n%s", body)
	}
	_, history, ok := strings.Cut(body, "<h2>History</h2>")
	if !ok {
		t.Fatalf("the record has no history:\n%s", body)
	}
	if a, f := strings.Index(history, ">approval</span>"), strings.Index(history, ">found</span>"); a < 0 || f < 0 || a > f {
		t.Errorf("the history isn't newest first:\n%s", history)
	}
	if !strings.Contains(body, `action="/`+testKey+`/approve"`) {
		t.Error("a record waiting for approval doesn't offer it")
	}
	// Once approved here, it isn't offered again.
	f.recs[0].ApprovedLocally = true
	if body := f.get(t, "/"+testKey+"/record/KW-1").Body.String(); strings.Contains(body, `action="/`+testKey+`/approve"`) {
		t.Error("a record approved on this machine offers approval again")
	}
	for _, path := range []string{"/" + testKey + "/record/KW-404", "/" + testKey + "/record/..%2f..%2fetc", "/" + testKey + "/record/"} {
		if w := f.get(t, path); w.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d; want 404", path, w.Code)
		}
	}
}

func TestAPausedPageSaysSoAndOffersResume(t *testing.T) {
	t.Parallel()
	f := newFixture()
	f.snap = queue.Snapshot{Paused: true, Since: now.Add(-time.Hour)}
	f.page.Passes = func() Passes {
		return Passes{Every: 2 * time.Minute, Running: true, Tasks: true, Errors: []string{"KW-1: <b>GitHub</b> said 502"}}
	}
	body := f.get(t, "/"+testKey+"/").Body.String()
	for _, want := range []string{"Paused since", `action="/` + testKey + `/resume"`, "Resume orchestrator</button>", "waits for Resume orchestrator.", "passes wait for Resume orchestrator", "A pass is running.", "this process runs the tasks too",
		"The last pass couldn't do 1 thing", "KW-1: &lt;b&gt;GitHub&lt;/b&gt; said 502"} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, `action="/`+testKey+`/pause"`) {
		t.Error("a paused page offers a pause")
	}
}

func TestTasksNothingTakesShowWhileTheyWait(t *testing.T) {
	t.Parallel()
	f := newFixture()
	const said = "Nothing is taking tasks: start it again with --shared-user."
	f.page.Passes = func() Passes { return Passes{Every: 2 * time.Minute, Untaken: said} }
	waiting := []queue.Entry{{TaskID: "kw-6", Since: now.Add(-time.Hour)}}
	for _, c := range []struct {
		name string
		snap queue.Snapshot
		want bool
	}{
		{"they wait, none running", queue.Snapshot{Pending: waiting}, true},
		// serve looks every 30 seconds; the queue is read now.
		{"one taken since serve looked", queue.Snapshot{Pending: waiting, Claimed: []queue.Entry{{TaskID: "kw-5", Since: now, Seen: now}}}, false},
		{"a claim no worker has asked after", queue.Snapshot{Pending: waiting, Claimed: []queue.Entry{{TaskID: "kw-5", Since: now, Seen: now.Add(-time.Hour)}}}, true},
		{"paused since", queue.Snapshot{Pending: waiting, Paused: true, Since: now}, false},
		{"none waits now", queue.Snapshot{}, false},
	} {
		f.snap = c.snap
		if got := strings.Contains(f.get(t, "/"+testKey+"/").Body.String(), said); got != c.want {
			t.Errorf("%s: the page says nothing takes them = %v; want %v", c.name, got, c.want)
		}
	}
}

func TestTimesReadAsAPersonSaysThem(t *testing.T) {
	t.Parallel()
	for d, want := range map[time.Duration]string{14*time.Second + 300*time.Millisecond: "14s", 2 * time.Minute: "2m", 90 * time.Second: "1m30s", time.Hour: "1h"} {
		if got := dur(d); got != want {
			t.Errorf("dur(%v) = %q, want %q", d, got, want)
		}
	}
	for d, want := range map[time.Duration]string{10 * time.Second: "just now", 5 * time.Minute: "5m ago", 3 * time.Hour: "3h ago", 72 * time.Hour: "3d ago"} {
		if got := Ago(now, now.Add(-d)); got != want {
			t.Errorf("Ago(%v) = %q, want %q", d, got, want)
		}
	}
	if Ago(now, time.Time{}) != "never" {
		t.Error("a zero time isn't never")
	}
	for n, want := range map[int64]string{0: "0", 999: "999", 1000: "1,000", 198228: "198,228", 10000000: "10,000,000", -1500: "-1,500"} {
		if got := thousands(n); got != want {
			t.Errorf("thousands(%d) = %q, want %q", n, got, want)
		}
	}
}

func TestARecordsModelCanBePicked(t *testing.T) {
	t.Parallel()
	f := newFixture()
	rec := record("KW-1", store.Waiting, "Add a sitemap", "handed to the owner")
	f.recs = []store.Record{rec}
	body := f.get(t, "/"+testKey+"/record/KW-1").Body.String()
	for _, want := range []string{"chosen for each run by the rules", `action="/` + testKey + `/model"`, `name="model"`} {
		if !strings.Contains(body, want) {
			t.Errorf("the record lacks %q", want)
		}
	}
	if strings.Contains(body, "Let the rules choose") {
		t.Error("a record with no pick offers to undo one")
	}
	f.recs[0].Model = "gemini-4-argon"
	body = f.get(t, "/"+testKey+"/record/KW-1").Body.String()
	if !strings.Contains(body, "gemini-4-argon</span>, picked for this ticket") || !strings.Contains(body, "Let the rules choose") {
		t.Errorf("a record with a pick:\n%s", body)
	}
	w := f.post(t, "/"+testKey+"/model", url.Values{"id": {"KW-1"}, "model": {" gemini-3.8-flash-low "}}, nil)
	if w.Code != http.StatusSeeOther || len(f.acted) != 1 || f.acted[0] != (Action{Kind: "model", ID: "KW-1", Model: "gemini-3.8-flash-low"}) {
		t.Fatalf("POST model = %d, %+v", w.Code, f.acted)
	}
	if w := f.post(t, "/"+testKey+"/model", url.Values{"id": {"../x"}, "model": {"x"}}, nil); w.Code != http.StatusBadRequest {
		t.Errorf("a pick for no record = %d", w.Code)
	}
	// A merged record has no runs ahead to pick for.
	f.recs[0].State = store.Merged
	if body := f.get(t, "/"+testKey+"/record/KW-1").Body.String(); strings.Contains(body, `action="/`+testKey+`/model"`) {
		t.Error("a merged record offers a pick")
	}
}

func TestARecordShowsEachRunsModelAndTokens(t *testing.T) {
	t.Parallel()
	f := newFixture()
	rec := record("KW-1", store.Queued, "Add a sitemap", "handed to the worker")
	rec.Runs = []store.Run{
		{TaskID: "KW-1", FinishedAt: now, Outcome: "failed", Rounds: 2, ReviewStats: task.ReviewStats{CLIReviews: 1}, Why: "the rule docs = gemini-3.8-flash-high",
			Model: task.Model{ID: "gemini-3.8-flash-high", Label: "Gemini 3.8 Flash (High)", Effort: "high"},
			Usage: task.Usage{Input: 81723, Output: 7346, Thinking: 5872, CacheRead: 431529}},
		{TaskID: "KW-1", FinishedAt: now, Outcome: "failed", Rounds: 1},
		// The worker's claim: a model's names are text.
		{TaskID: "KW-1", FinishedAt: now, Outcome: "<b>ok</b>", Model: task.Model{ID: "x", Label: "<script>alert(1)</script>\u202eFlash"}},
	}
	f.recs = []store.Record{rec}
	body := f.get(t, "/"+testKey+"/record/KW-1").Body.String()
	_, runs, ok := strings.Cut(body, "<h2>Runs</h2>")
	if !ok {
		t.Fatalf("the record shows no runs:\n%s", body)
	}
	runs, _, _ = strings.Cut(runs, "</section>")
	// The label, with the ID as text beside it, which every reader sees.
	for _, want := range []string{`Gemini 3.8 Flash (High)<br><span class="mono muted">gemini-3.8-flash-high</span><br><span class="muted">the rule docs = gemini-3.8-flash-high</span>`, "81,723", "7,346, 5,872 of it thinking", "431,529 (84.1%)", "not named",
		"&lt;script&gt;alert(1)&lt;/script&gt;Flash", "&lt;b&gt;ok&lt;/b&gt;"} {
		if !strings.Contains(runs, want) {
			t.Errorf("the runs lack %q:\n%s", want, runs)
		}
	}
	for _, bad := range []string{"<script>", "<b>", "\u202e"} {
		if strings.Contains(runs, bad) {
			t.Errorf("the runs have %q, from what a result said:\n%s", bad, runs)
		}
	}
	// A record with no run counted yet shows none.
	f.recs[0].Runs = nil
	if body := f.get(t, "/"+testKey+"/record/KW-1").Body.String(); strings.Contains(body, "<h2>Runs</h2>") {
		t.Error("a record with no runs shows a Runs panel")
	}
}

func TestAdoptAndDropOnThePage(t *testing.T) {
	t.Parallel()
	f := newFixture()
	openRec := record("KW-7", store.Published, "Open PR", "pull request opened")
	openRec.PR, openRec.PRURL = 57, "https://github.com/jkjamies/KodalityWasm/pull/57"
	droppedRec := record("KW-8", store.Dropped, "Dropped PR", "dropped by the owner")
	droppedRec.PR, droppedRec.PRURL = 58, "https://github.com/jkjamies/KodalityWasm/pull/58"
	f.recs = []store.Record{openRec, droppedRec}

	body := f.get(t, "/"+testKey+"/").Body.String()
	dropForm := `action="/` + testKey + `/drop"><input type="hidden" name="id" value="KW-7"><button><svg class="i" aria-hidden="true" focusable="false"><use href="#i-unlink"/></svg>Drop</button>`
	adoptForm := `action="/` + testKey + `/adopt"><input type="hidden" name="id" value="KW-8"`
	if !strings.Contains(body, dropForm) {
		t.Errorf("open PR row lacks neutral unlink Drop button:\n%s", body)
	}
	if !strings.Contains(body, adoptForm) || !strings.Contains(body, `<span class="state dropped">dropped</span>`) {
		t.Errorf("dropped PR row lacks Adopt button or dropped pill:\n%s", body)
	}

	// Submitting the Adopt a pull request form posts Action{Kind: "adopt", ID: ...}.
	w := f.post(t, "/"+testKey+"/adopt", url.Values{"id": {" https://github.com/o/r/pull/42 "}}, nil)
	if w.Code != http.StatusSeeOther || len(f.acted) != 1 || f.acted[0] != (Action{Kind: "adopt", ID: "https://github.com/o/r/pull/42"}) {
		t.Fatalf("POST adopt = %d, acted %+v", w.Code, f.acted)
	}
	if w := f.post(t, "/"+testKey+"/adopt", url.Values{"id": {"   "}}, nil); w.Code != http.StatusBadRequest {
		t.Errorf("POST empty adopt = %d, want 400", w.Code)
	}

	// Clicking Drop on an active PR record posts Action{Kind: "drop", ID: "KW-7"}.
	f.acted = nil
	w = f.post(t, "/"+testKey+"/drop", url.Values{"id": {"KW-7"}}, nil)
	if w.Code != http.StatusSeeOther || len(f.acted) != 1 || f.acted[0] != (Action{Kind: "drop", ID: "KW-7"}) {
		t.Fatalf("POST drop = %d, acted %+v", w.Code, f.acted)
	}
	if w := f.post(t, "/"+testKey+"/drop", url.Values{"id": {"../bad"}}, nil); w.Code != http.StatusBadRequest {
		t.Errorf("POST bad drop = %d, want 400", w.Code)
	}

	// The record page for a dropped record shows the Adopt button and hides the model form.
	recBody := f.get(t, "/"+testKey+"/record/KW-8").Body.String()
	if !strings.Contains(recBody, adoptForm) || strings.Contains(recBody, `action="/`+testKey+`/model"`) {
		t.Errorf("dropped record page = \n%s", recBody)
	}
}

func TestContinueOnThePageAndRecordRoute(t *testing.T) {
	t.Parallel()
	f := newFixture()
	resumable := record("KW-3", store.Waiting, "Finish parser fix", "token budget reached")
	resumable.Runs = []store.Run{{TaskID: "kw-3", FinishedAt: now, Outcome: "needs_human", Rounds: 2}}
	noRuns := record("KW-4", store.Waiting, "Failed before run", "planning failed")
	pruned := record("KW-5", store.Waiting, "Pruned outputs", "token budget reached")
	pruned.Runs = []store.Run{{TaskID: "kw-5", FinishedAt: now, Outcome: "needs_human", Rounds: 1}}
	pruned.Pruned = true
	withPR := record("KW-6", store.Waiting, "PR fix round stopped", "fix rounds ran out")
	withPR.PR = 19
	withPR.Runs = []store.Run{{TaskID: "kw-6-r1", FinishedAt: now, Outcome: "needs_human", Rounds: 1}}
	declined := record("KW-7", store.Declined, "Not workable", "declined")
	declined.Runs = []store.Run{{TaskID: "kw-7", FinishedAt: now, Outcome: "failed", Rounds: 1}}
	f.recs = []store.Record{resumable, noRuns, pruned, withPR, declined}

	for _, c := range []struct {
		rec         store.Record
		continuable bool
		wantCont    bool
		wantReset   bool
	}{
		{resumable, true, true, true},
		{resumable, false, false, true},
		{noRuns, true, false, true},
		{pruned, true, false, true},
		{withPR, true, false, false},
		{declined, true, false, true},
	} {
		row := Row{Record: c.rec, Continuable: c.continuable}
		if got := row.Can("continue"); got != c.wantCont {
			t.Errorf("%s (continuable=%v) Can(continue) = %v, want %v", c.rec.ID, c.continuable, got, c.wantCont)
		}
		if got := row.Can("reset"); got != c.wantReset {
			t.Errorf("%s Can(reset) = %v, want %v", c.rec.ID, got, c.wantReset)
		}
	}

	contForm := `action="/` + testKey + `/record/KW-3/continue"><input type="hidden" name="id" value="KW-3"><button class="primary">`
	retryForm := `action="/` + testKey + `/retry"><input type="hidden" name="id" value="KW-3"><button>`
	resetForm := `action="/` + testKey + `/reset"><input type="hidden" name="id" value="KW-3"><button class="warn"><svg class="i" aria-hidden="true" focusable="false"><use href="#i-retry"/></svg>Start over</button>`
	cancelForm := `action="/` + testKey + `/cancel"><input type="hidden" name="id" value="KW-3"><button class="danger"><svg class="i" aria-hidden="true" focusable="false"><use href="#i-x"/></svg>Cancel</button>`
	for _, path := range []string{"/" + testKey + "/", "/" + testKey + "/record/KW-3"} {
		body := f.get(t, path).Body.String()
		if !strings.Contains(body, contForm) || !strings.Contains(body, retryForm) || !strings.Contains(body, resetForm) || !strings.Contains(body, cancelForm) {
			t.Errorf("%s lacks Continue, Retry, Start over (warn), or Cancel (danger):\n%s", path, body)
		}
	}
	if withPRBody := f.get(t, "/"+testKey+"/record/KW-6").Body.String(); strings.Contains(withPRBody, `action="/`+testKey+`/reset"`) {
		t.Errorf("open PR record unexpectedly offered Start over:\n%s", withPRBody)
	}
	prunedBody := f.get(t, "/"+testKey+"/record/KW-5").Body.String()
	if strings.Contains(prunedBody, `/record/KW-5/continue`) || !strings.Contains(prunedBody, `action="/`+testKey+`/retry"`) {
		t.Errorf("pruned record should offer Retry without Continue:\n%s", prunedBody)
	}

	var checked []string
	hasPatch := false
	f.page.CanContinue = func(rec store.Record) bool {
		checked = append(checked, rec.ID)
		return hasPatch
	}
	for _, path := range []string{"/" + testKey + "/", "/" + testKey + "/record/KW-3"} {
		body := f.get(t, path).Body.String()
		if strings.Contains(body, `/record/KW-3/continue`) || !strings.Contains(body, retryForm) {
			t.Errorf("%s showed Continue without a saved patch:\n%s", path, body)
		}
	}
	if strings.Join(checked, ",") != "KW-3,KW-3" {
		t.Errorf("CanContinue checked = %v, want [KW-3 KW-3]", checked)
	}
	hasPatch = true
	for _, path := range []string{"/" + testKey + "/", "/" + testKey + "/record/KW-3"} {
		body := f.get(t, path).Body.String()
		if !strings.Contains(body, contForm) || !strings.Contains(body, retryForm) {
			t.Errorf("%s lacks Continue when CanContinue is true:\n%s", path, body)
		}
	}

	f.said = "KW-3 continues from its saved patch on the next pass, within a minute."
	w := f.post(t, "/"+testKey+"/record/KW-3/continue", url.Values{"id": {"KW-3"}}, nil)
	if w.Code != http.StatusSeeOther || len(f.acted) != 1 || f.acted[0] != (Action{Kind: "continue", ID: "KW-3"}) {
		t.Fatalf("POST /record/KW-3/continue = %d, acted %+v", w.Code, f.acted)
	}
	back := w.Header().Get("Location")
	if !strings.HasPrefix(back, "/"+testKey+"/record/KW-3?said=") {
		t.Fatalf("continue redirect = %q", back)
	}
	if recPage := f.get(t, back).Body.String(); !strings.Contains(recPage, `<p class="banner">KW-3 continues from its saved patch on the next pass, within a minute.</p>`) {
		t.Errorf("record page lacks continue banner:\n%s", recPage)
	}

	f.acted = nil
	w = f.post(t, "/"+testKey+"/continue", url.Values{"id": {"KW-3"}}, nil)
	if w.Code != http.StatusSeeOther || len(f.acted) != 1 || f.acted[0] != (Action{Kind: "continue", ID: "KW-3"}) {
		t.Fatalf("POST /continue = %d, acted %+v", w.Code, f.acted)
	}

	f.acted = nil
	f.said = "KW-3 starts over on the next pass, within a minute."
	w = f.post(t, "/"+testKey+"/reset", url.Values{"id": {"KW-3"}}, nil)
	if w.Code != http.StatusSeeOther || len(f.acted) != 1 || f.acted[0] != (Action{Kind: "reset", ID: "KW-3"}) {
		t.Fatalf("POST /reset = %d, acted %+v", w.Code, f.acted)
	}
	if w := f.post(t, "/"+testKey+"/reset", url.Values{"id": {"../x"}}, nil); w.Code != http.StatusBadRequest {
		t.Errorf("bad /reset ID = %d; want 400", w.Code)
	}

	f.acted = nil
	if w := f.get(t, "/"+testKey+"/record/KW-3/continue"); w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != http.MethodPost {
		t.Errorf("GET /record/KW-3/continue = %d, Allow %q; want 405 POST", w.Code, w.Header().Get("Allow"))
	}
	if w := f.post(t, "/"+testKey+"/record/KW-3/continue", url.Values{"id": {"KW-3"}}, map[string]string{"Origin": "https://evil.example"}); w.Code != http.StatusForbidden {
		t.Errorf("cross-origin POST /record/KW-3/continue = %d; want 403", w.Code)
	}
	if w := f.post(t, "/"+testKey+"/record/KW-3/continue", url.Values{"id": {"KW-9"}}, nil); w.Code != http.StatusBadRequest {
		t.Errorf("mismatched form ID = %d; want 400", w.Code)
	}
	if w := f.post(t, "/"+testKey+"/record/-bad/continue", nil, nil); w.Code != http.StatusBadRequest {
		t.Errorf("bad path ID = %d; want 400", w.Code)
	}
	if w := f.post(t, "/"+testKey+"/continue", url.Values{"id": {"../x"}}, nil); w.Code != http.StatusBadRequest {
		t.Errorf("bad /continue ID = %d; want 400", w.Code)
	}
	if w := f.post(t, "/"+testKey+"/record/KW-3/continue", url.Values{"id": {strings.Repeat("a", 8000)}}, nil); w.Code != http.StatusBadRequest {
		t.Errorf("oversized /record/KW-3/continue form = %d; want 400", w.Code)
	}
	if len(f.acted) != 0 {
		t.Fatalf("refused continue requests acted: %+v", f.acted)
	}

	f.err = errors.New("KW-3 has no saved patch from its last run; use retry to start over")
	w = f.post(t, "/"+testKey+"/record/KW-3/continue", url.Values{"id": {"KW-3"}}, nil)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "use retry to start over") || !strings.Contains(w.Body.String(), `href="/`+testKey+`/record/KW-3"`) {
		t.Errorf("refused continue result = %d:\n%s", w.Code, w.Body)
	}
}

func TestActiveStepsSpinWhileWaitingAndFinishedOnesStayStill(t *testing.T) {
	t.Parallel()
	f := newFixture()
	recs := []struct {
		id         string
		state      store.State
		claimed    bool
		pending    bool
		spinOpen   bool
		spinPaused bool
		icon       string
	}{
		{"KW-1", store.Found, false, false, true, false, "run"},
		{"KW-2", store.Triaged, false, false, true, false, "run"},
		{"KW-3", store.Planned, false, false, true, false, "run"},
		{"KW-4", store.Verified, false, false, true, false, "run"},
		{"KW-5", store.Queued, true, false, true, true, "run"},
		{"KW-6", store.Fixing, true, false, true, true, "run"},
		{"KW-7", store.Queued, false, true, false, false, "run"},
		{"KW-8", store.Fixing, false, true, false, false, "run"},
		{"KW-9", store.Approval, true, false, false, false, "hand"},
		{"KW-10", store.Waiting, true, false, false, false, "hand"},
		{"KW-11", store.Published, false, false, false, false, "pr"},
		{"KW-12", store.Merged, false, false, false, false, "check"},
		{"KW-13", store.Closed, false, false, false, false, "x"},
		{"KW-14", store.Declined, false, false, false, false, "x"},
		{"KW-15", store.Dropped, false, false, false, false, "x"},
	}
	for _, c := range recs {
		rec := record(c.id, c.state, "Title "+c.id, "why")
		if c.state == store.Found {
			rec.Task.ID = ""
		}
		f.recs = append(f.recs, rec)
		tid := strings.ToLower(c.id)
		if c.claimed {
			f.snap.Claimed = append(f.snap.Claimed, queue.Entry{TaskID: tid, Since: now})
		}
		if c.pending {
			f.snap.Pending = append(f.snap.Pending, queue.Entry{TaskID: tid, Since: now})
		}
	}
	rowFor := func(body, id string) string {
		marker := `href="/` + testKey + `/record/` + id + `"`
		idx := strings.Index(body, marker)
		if idx < 0 {
			t.Fatalf("missing row %s", id)
		}
		start := strings.LastIndex(body[:idx], `<li class="row">`)
		end := strings.Index(body[idx:], "</li>")
		if start < 0 || end < 0 {
			t.Fatalf("malformed row %s", id)
		}
		stop := idx + end
		return body[start:stop]
	}
	recStatus := func(body, id string) string {
		_, after, ok := strings.Cut(body, `<p class="status lede">`)
		if !ok {
			t.Fatalf("missing record status lede for %s", id)
		}
		line, _, ok := strings.Cut(after, "</p>")
		if !ok {
			t.Fatalf("malformed record status lede for %s", id)
		}
		return line
	}
	for _, paused := range []bool{false, true} {
		f.snap.Paused = paused
		statusBody := f.get(t, "/"+testKey+"/").Body.String()
		for _, c := range recs {
			wantSpin := c.spinOpen
			if paused {
				wantSpin = c.spinPaused
			}
			wantClass := string(c.state)
			wantBadge := string(c.state)
			if c.state == store.Queued && c.claimed {
				wantClass, wantBadge = "running", "running"
			}
			spinGlyph := `<span class="glyph ` + wantClass + ` spinning" aria-hidden="true">`
			stillGlyph := `<span class="glyph ` + wantClass + `" aria-hidden="true">`
			rowHTML := rowFor(statusBody, c.id)
			recLine := recStatus(f.get(t, "/"+testKey+"/record/"+c.id).Body.String(), c.id)
			if !strings.Contains(rowHTML, `#i-`+c.icon) || !strings.Contains(recLine, `#i-`+c.icon) {
				t.Errorf("paused=%v %s (%s): missing icon %s", paused, c.id, c.state, c.icon)
			}
			wantStatePill := `<span class="state ` + wantClass + `">` + wantBadge + `</span>`
			if !strings.Contains(rowHTML, wantStatePill) || !strings.Contains(recLine, wantStatePill) {
				t.Errorf("paused=%v %s (%s): expected pill %q:\nrow: %s\nrec: %s", paused, c.id, c.state, wantStatePill, rowHTML, recLine)
			}
			if wantSpin {
				if !strings.Contains(rowHTML, spinGlyph) || !strings.Contains(recLine, spinGlyph) {
					t.Errorf("paused=%v %s (%s): expected spinning glyph %q:\nrow: %s\nrec: %s", paused, c.id, c.state, spinGlyph, rowHTML, recLine)
				}
				wantNote := `<span class="muted">in progress</span>`
				wantRecNote := wantNote
				if c.claimed {
					if wantBadge == "running" {
						wantNote = ""
						if strings.Contains(rowHTML, `<span class="muted">running</span>`) {
							t.Errorf("paused=%v %s (%s): Work row repeated running beside running pill: %s", paused, c.id, c.state, rowHTML)
						}
					} else {
						wantNote = `<span class="muted">running</span>`
					}
					wantRecNote = `<span class="muted">its task is running</span>`
				}
				if (wantNote != "" && !strings.Contains(rowHTML, wantNote)) || !strings.Contains(recLine, wantRecNote) {
					t.Errorf("paused=%v %s (%s): missing active note (%q / %q)", paused, c.id, c.state, wantNote, wantRecNote)
				}
			} else {
				if !strings.Contains(rowHTML, stillGlyph) || !strings.Contains(recLine, stillGlyph) {
					t.Errorf("paused=%v %s (%s): expected static glyph:\nrow: %s\nrec: %s", paused, c.id, c.state, rowHTML, recLine)
				}
				if strings.Contains(rowHTML, "spinning") || strings.Contains(recLine, "spinning") {
					t.Errorf("paused=%v %s (%s): unexpected spinning class", paused, c.id, c.state)
				}
			}
		}
	}
	// If the queue cannot be read, orchestrator steps stay static rather than assuming unpaused progress.
	f.page.Queue = func() (queue.Snapshot, error) { return queue.Snapshot{}, errors.New("disk offline") }
	errStatus := f.get(t, "/"+testKey+"/").Body.String()
	errRecLine := recStatus(f.get(t, "/"+testKey+"/record/KW-1").Body.String(), "KW-1")
	if !strings.Contains(errStatus, `<p class="problem">The queue can&#39;t be read: disk offline</p>`) {
		t.Error("status missing queue read error problem banner")
	}
	if strings.Contains(rowFor(errStatus, "KW-1"), "spinning") || strings.Contains(errRecLine, "spinning") {
		t.Errorf("queue error left KW-1 spinning:\nrow: %s\nrec: %s", rowFor(errStatus, "KW-1"), errRecLine)
	}
}

func TestApprovalRowsLinkToPlanAndRecordAnchorsIt(t *testing.T) {
	t.Parallel()
	f := newFixture()
	withPlan := record("KW-1", store.Approval, "Fix split grid", "waiting for approval")
	withPlan.AskedAt, withPlan.Plan = now, "1. Constrain grid\n2. Add tests"
	questionsOnly := record("KW-2", store.Approval, "Clarify scope", "waiting on questions")
	questionsOnly.Questions = []string{"Target dark and light modes?"}
	both := record("KW-3", store.Approval, "Both present", "waiting for approval")
	both.Plan, both.Questions = "1. Ship it", []string{"Any rollout flag?"}
	emptyApproval := record("KW-4", store.Approval, "No plan yet", "approval")
	waitingWithPlan := record("KW-5", store.Waiting, "Handed off", "checks failed")
	waitingWithPlan.Plan = "1. Old plan"
	untitled := record("KW-6", store.Found, "", "found")
	f.recs = []store.Record{withPlan, questionsOnly, both, emptyApproval, waitingWithPlan, untitled}

	body := f.get(t, "/"+testKey+"/").Body.String()
	for id, want := range map[string]bool{"KW-1": true, "KW-2": true, "KW-3": true, "KW-4": false, "KW-5": false, "KW-6": false} {
		link := `<a class="btn" href="/` + testKey + `/record/` + id + `#plan">View plan</a>`
		if got := strings.Contains(body, link); got != want {
			t.Errorf("%s View plan link = %v, want %v", id, got, want)
		}
	}
	clickable := `<a class="record-link" href="/` + testKey + `/record/KW-1"><span class="key">KW-1</span> <span class="title-text">Fix split grid</span></a>`
	if !strings.Contains(body, clickable) {
		t.Errorf("row lacks clickable key and title:\n%s", body)
	}
	untitledLink := `<a class="record-link" href="/` + testKey + `/record/KW-6"><span class="key">KW-6</span></a>`
	if !strings.Contains(body, untitledLink) {
		t.Errorf("untitled row rendered unexpected title markup:\n%s", body)
	}

	recPlan := f.get(t, "/"+testKey+"/record/KW-1").Body.String()
	if !strings.Contains(recPlan, `<section class="panel" id="plan" aria-label="Plan">`) || strings.Contains(recPlan, "View plan") {
		t.Errorf("KW-1 record page missing #plan section or redundantly shows View plan:\n%s", recPlan)
	}
	recQuestions := f.get(t, "/"+testKey+"/record/KW-2").Body.String()
	if !strings.Contains(recQuestions, `<section class="panel" id="plan" aria-label="Open questions">`) {
		t.Errorf("KW-2 record page without Plan should anchor #plan on Open questions:\n%s", recQuestions)
	}
	recBoth := f.get(t, "/"+testKey+"/record/KW-3").Body.String()
	if strings.Count(recBoth, `id="plan"`) != 1 || !strings.Contains(recBoth, `<section class="panel" id="plan" aria-label="Plan">`) {
		t.Errorf("KW-3 record page should put id=plan once on Plan:\n%s", recBoth)
	}
}

func TestPauseCancelDropVisibilityAndActions(t *testing.T) {
	t.Parallel()
	withKind := func(id string, state store.State, pr int, kind task.Kind) store.Record {
		r := record(id, state, id, "why")
		r.PR = pr
		r.Task.Kind = kind
		return r
	}
	cases := []struct {
		name       string
		rec        store.Record
		wantPause  bool
		wantCancel bool
		wantDrop   bool
	}{
		{name: "found pre-PR", rec: withKind("KW-F", store.Found, 0, ""), wantPause: true, wantCancel: true, wantDrop: false},
		{name: "triaged pre-PR", rec: withKind("KW-T", store.Triaged, 0, ""), wantPause: true, wantCancel: true, wantDrop: false},
		{name: "planned pre-PR", rec: withKind("KW-PL", store.Planned, 0, ""), wantPause: false, wantCancel: true, wantDrop: false},
		{name: "approval pre-PR", rec: withKind("KW-A", store.Approval, 0, ""), wantPause: false, wantCancel: true, wantDrop: false},
		{name: "queued pre-PR", rec: withKind("KW-Q", store.Queued, 0, task.KindNew), wantPause: true, wantCancel: true, wantDrop: false},
		{name: "verified pre-PR", rec: withKind("KW-V", store.Verified, 0, task.KindNew), wantPause: false, wantCancel: true, wantDrop: false},
		{name: "waiting pre-PR", rec: withKind("KW-W", store.Waiting, 0, ""), wantPause: false, wantCancel: true, wantDrop: false},
		{name: "verified open PR", rec: withKind("KW-VP", store.Verified, 9, task.KindResolve), wantPause: false, wantCancel: false, wantDrop: true},
		{name: "published open PR", rec: withKind("KW-P", store.Published, 9, ""), wantPause: false, wantCancel: false, wantDrop: true},
		{name: "waiting open PR", rec: withKind("KW-WP", store.Waiting, 9, ""), wantPause: false, wantCancel: false, wantDrop: true},
		{name: "fixing open PR", rec: withKind("KW-FX", store.Fixing, 9, task.KindResolve), wantPause: true, wantCancel: false, wantDrop: true},
		{name: "dropped", rec: withKind("KW-D", store.Dropped, 9, ""), wantPause: false, wantCancel: false, wantDrop: false},
		{name: "closed", rec: withKind("KW-C", store.Closed, 0, ""), wantPause: false, wantCancel: false, wantDrop: false},
		{name: "merged", rec: withKind("KW-M", store.Merged, 9, ""), wantPause: false, wantCancel: false, wantDrop: false},
		{name: "declined", rec: withKind("KW-X", store.Declined, 0, ""), wantPause: false, wantCancel: false, wantDrop: false},
	}
	for _, tc := range cases {
		row := Row{Record: tc.rec}
		if got := row.Can(ActionPauseRecord); got != tc.wantPause {
			t.Errorf("%s: Row.Can(pause-record) = %v, want %v", tc.name, got, tc.wantPause)
		}
		if got := row.Can(ActionCancel); got != tc.wantCancel {
			t.Errorf("%s: Row.Can(cancel) = %v, want %v", tc.name, got, tc.wantCancel)
		}
		if got := row.Can(ActionDrop); got != tc.wantDrop {
			t.Errorf("%s: Row.Can(drop) = %v, want %v", tc.name, got, tc.wantDrop)
		}
	}

	f := newFixture()
	f.said = "Cancelled KW-1 and removed AGY from KW-1."
	waitRec := record("KW-1", store.Waiting, "Needs cancel", "paused by the owner")
	apprRec := record("KW-2", store.Approval, "Needs approval", "asked")
	apprRec.AskedAt = now.Add(-10 * time.Minute)
	queuedRec := withKind("KW-3", store.Queued, 0, task.KindNew)
	fixingRec := withKind("KW-4", store.Fixing, 44, task.KindResolve)
	fixingRec.PRURL = "https://github.com/o/r/pull/44"
	f.recs = []store.Record{waitRec, apprRec, queuedRec, fixingRec}

	board := f.get(t, "/"+testKey+"/")
	if board.Code != http.StatusOK {
		t.Fatalf("GET / = %d", board.Code)
	}
	body := board.Body.String()
	for _, want := range []string{
		`action="/` + testKey + `/cancel"><input type="hidden" name="id" value="KW-1"><button class="danger"><svg class="i" aria-hidden="true" focusable="false"><use href="#i-x"/></svg>Cancel</button>`,
		`action="/` + testKey + `/cancel"><input type="hidden" name="id" value="KW-2"><button class="danger"><svg class="i" aria-hidden="true" focusable="false"><use href="#i-x"/></svg>Cancel</button>`,
		`action="/` + testKey + `/pause-record"><input type="hidden" name="id" value="KW-3"><button class="warn"><svg class="i" aria-hidden="true" focusable="false"><use href="#i-pause"/></svg>Pause</button>`,
		`action="/` + testKey + `/cancel"><input type="hidden" name="id" value="KW-3"><button class="danger"><svg class="i" aria-hidden="true" focusable="false"><use href="#i-x"/></svg>Cancel</button>`,
		`action="/` + testKey + `/pause-record"><input type="hidden" name="id" value="KW-4"><button class="warn"><svg class="i" aria-hidden="true" focusable="false"><use href="#i-pause"/></svg>Pause</button>`,
		`action="/` + testKey + `/drop"><input type="hidden" name="id" value="KW-4"><button><svg class="i" aria-hidden="true" focusable="false"><use href="#i-unlink"/></svg>Drop</button>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("board missing %q:\n%s", want, body)
		}
	}
	for _, bad := range []string{
		"Cancel its task",
		`action="/` + testKey + `/drop"><input type="hidden" name="id" value="KW-1"`,
		`action="/` + testKey + `/drop"><input type="hidden" name="id" value="KW-2"`,
		`action="/` + testKey + `/drop"><input type="hidden" name="id" value="KW-3"`,
		`action="/` + testKey + `/cancel"><input type="hidden" name="id" value="KW-4"`,
	} {
		if strings.Contains(body, bad) {
			t.Errorf("board unexpectedly contains %q:\n%s", bad, body)
		}
	}

	recPage := f.get(t, "/"+testKey+"/record/KW-2")
	if recPage.Code != http.StatusOK || !strings.Contains(recPage.Body.String(), `action="/`+testKey+`/cancel"`) || strings.Contains(recPage.Body.String(), `action="/`+testKey+`/drop"`) {
		t.Fatalf("record page KW-2 pre-PR actions mismatch: code=%d", recPage.Code)
	}

	res := f.post(t, "/"+testKey+"/pause-record", url.Values{"id": {"KW-3"}}, nil)
	if res.Code != http.StatusSeeOther || len(f.acted) != 1 || f.acted[0] != (Action{Kind: ActionPauseRecord, ID: "KW-3"}) {
		t.Fatalf("POST /pause-record = code %d, acted=%+v", res.Code, f.acted)
	}
	if w := f.post(t, "/"+testKey+"/pause-record", url.Values{"id": {"../bad"}}, nil); w.Code != http.StatusBadRequest {
		t.Errorf("POST bad pause-record = %d, want 400", w.Code)
	}

	f.acted = nil
	res = f.post(t, "/"+testKey+"/cancel", url.Values{"id": {"KW-1"}}, nil)
	if res.Code != http.StatusSeeOther || len(f.acted) != 1 || f.acted[0] != (Action{Kind: ActionCancel, ID: "KW-1"}) {
		t.Fatalf("POST /cancel = code %d, acted=%+v", res.Code, f.acted)
	}
}

func TestArchiveHelpersFilterPaginateAndBuildPaths(t *testing.T) {
	t.Parallel()
	// Window defaults to 30d unless 30d is empty while older records exist.
	got30 := parseArchiveParams(url.Values{}, 2, 5)
	if got30.window != "30d" || got30.state != "all" || got30.page != 1 {
		t.Errorf("parseArchiveParams(empty, 2, 5) = %+v", got30)
	}
	gotAll := parseArchiveParams(url.Values{"state": {"DECLINED"}, "q": {"  pr42 "}, "page": {"3"}}, 0, 4)
	if gotAll.window != "all" || gotAll.state != "declined" || gotAll.rawQuery != "pr42" || gotAll.page != 3 {
		t.Errorf("parseArchiveParams(fallback all) = %+v", gotAll)
	}
	gotInvalid := parseArchiveParams(url.Values{"window": {"bad"}, "state": {"unknown"}, "page": {"-1"}}, 1, 1)
	if gotInvalid.window != "30d" || gotInvalid.state != "all" || gotInvalid.page != 1 {
		t.Errorf("parseArchiveParams(invalid) = %+v", gotInvalid)
	}

	rRecent := record("KW-10", store.Merged, "Add archive helper", "merged")
	rRecent.PR = 42
	rRecent.Updated = now.AddDate(0, 0, -2)
	rOld := record("KW-11", store.Closed, "Older issue", "cancelled")
	rOld.Updated = now.AddDate(0, 0, -45)
	rActive := record("KW-12", store.Published, "Still open", "open")
	rActive.Updated = now

	if !archiveMatchesQuery(rRecent, "") || !archiveMatchesQuery(rRecent, "#42") || !archiveMatchesQuery(rRecent, "archive helper") || archiveMatchesQuery(rRecent, "nonexistent") {
		t.Errorf("archiveMatchesQuery unexpected results for %+v", rRecent)
	}

	v := buildArchiveView(testKey, now, []store.Record{rOld, rActive, rRecent}, url.Values{"window": {"7d"}, "q": {"#42"}}, IdentityMap{})
	if v.DoneTotal != 2 || v.Count7d != 1 || v.Count30d != 1 || v.MatchingTotal != 1 || len(v.Rows) != 1 || v.Rows[0].ID != "KW-10" {
		t.Errorf("buildArchiveView(7d, #42) = %+v", v)
	}
	if v.PrevHref != "" || v.NextHref != "" || v.ClearHref != "/"+testKey+"/archive?window=7d" {
		t.Errorf("buildArchiveView hrefs = prev:%q next:%q clear:%q", v.PrevHref, v.NextHref, v.ClearHref)
	}
	if got := archivePath(testKey, "", "all", "", 1); got != "/"+testKey+"/archive" {
		t.Errorf("archivePath(bare) = %q", got)
	}
	if got := archivePath(testKey, "30d", "merged", "foo", 2); got != "/"+testKey+"/archive?page=2&q=foo&state=merged&window=30d" {
		t.Errorf("archivePath(full) = %q", got)
	}
}
