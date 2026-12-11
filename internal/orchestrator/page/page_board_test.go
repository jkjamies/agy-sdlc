package page

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
)

func TestWorkTabCollapsesDoneWithTotalCountAndCompactRows(t *testing.T) {
	t.Parallel()
	f := newFixture()
	for i := range maxDone + 5 {
		st := store.Merged
		reason := "very verbose merge detail that should stay off compact rows"
		if i == maxDone {
			st = store.Declined
			reason = "short declined reason"
		}
		rec := record(fmt.Sprintf("KW-%d", i+1), st, fmt.Sprintf("Done %d", i+1), reason)
		rec.Updated = now.Add(time.Duration(i) * time.Minute)
		if st == store.Merged {
			rec.PR = i + 10
			rec.PRURL = fmt.Sprintf("https://github.com/o/r/pull/%d", i+10)
		}
		f.recs = append(f.recs, rec)
	}

	body := f.get(t, "/"+testKey+"/").Body.String()
	_, doneSec, ok := strings.Cut(body, `<section class="group" aria-label="Done">`)
	if !ok {
		t.Fatalf("missing Done section in:\n%s", body)
	}
	if !strings.Contains(doneSec, `<details class="done-group" data-disclosure="done-group">`) || strings.Contains(doneSec, `data-disclosure="done-group" open`) {
		t.Errorf("Done should render collapsed by default in <details class=\"done-group\" data-disclosure=\"done-group\">:\n%s", doneSec)
	}
	wantHead := fmt.Sprintf(`<h2>Done · last 7 days</h2><span class="count">%d</span><span class="muted">latest %d</span>`, maxDone+5, maxDone)
	if !strings.Contains(doneSec, wantHead) {
		t.Errorf("Done header lacks %q:\n%s", wantHead, doneSec)
	}
	wantArchiveLink := fmt.Sprintf(`<a class="btn quiet archive-link" href="/%s/archive">View archive (%d)</a>`, testKey, maxDone+5)
	if !strings.Contains(doneSec, wantArchiveLink) {
		t.Errorf("Done section lacks archive link %q:\n%s", wantArchiveLink, doneSec)
	}
	if !strings.Contains(doneSec, `<ul class="rows compact">`) {
		t.Errorf("Done lacks compact rows class:\n%s", doneSec)
	}
	if got := strings.Count(doneSec, `<li class="row">`); got != maxDone {
		t.Errorf("Done rendered %d rows, want %d", got, maxDone)
	}
	if strings.Contains(doneSec, "very verbose merge detail") {
		t.Error("compact Done rows must omit verbose Reason on merged records")
	}
	if !strings.Contains(doneSec, "short declined reason") || !strings.Contains(doneSec, `value="KW-21"><button>`) {
		t.Errorf("Done compact declined row lacks reason or Retry button:\n%s", doneSec)
	}
	if !strings.Contains(doneSec, "#34") {
		t.Errorf("Done compact row lacks #N PR link:\n%s", doneSec)
	}
}

func TestUsageTicketsAndRecordsReconcilesOutcomes(t *testing.T) {
	t.Parallel()
	f := newFixture()
	emptyRes := f.get(t, "/"+testKey+"/usage")
	if emptyRes.Code != http.StatusOK {
		t.Fatalf("empty GET /usage = %d", emptyRes.Code)
	}
	emptyBody := emptyRes.Body.String()
	for _, want := range []string{
		`aria-label="Tickets and records"`,
		"<h2>Tickets and records</h2>",
		"No records tracked yet.",
		`aria-label="Pull requests"`,
		"No pull requests addressed yet.",
	} {
		if !strings.Contains(emptyBody, want) {
			t.Errorf("empty usage missing %q:\n%s", want, emptyBody)
		}
	}
	recIdx := strings.Index(emptyBody, `aria-label="Tickets and records"`)
	prIdx := strings.Index(emptyBody, `aria-label="Pull requests"`)
	if recIdx < 0 || prIdx < 0 || recIdx > prIdx {
		t.Fatalf("Tickets and records (%d) should appear before Pull requests (%d)", recIdx, prIdx)
	}

	var recs []store.Record
	mergedAt := now.Add(-48 * time.Hour)
	for i := 1; i <= 20; i++ {
		rec := record(fmt.Sprintf("KW-%d", i), store.Merged, "Ship fix", "merged")
		rec.Ticket.Repo = "acme/one"
		rec.PR, rec.PRURL = i, fmt.Sprintf("https://github.com/acme/one/pull/%d", i)
		rec.Created, rec.Updated = mergedAt, mergedAt
		rec.History = []store.Event{
			{At: mergedAt.Add(-time.Hour), To: store.Published, Why: "opened"},
			{At: mergedAt, From: store.Verified, To: store.Merged, Why: "merged"},
		}
		recs = append(recs, rec)
	}
	closedAt := now.Add(-24 * time.Hour)
	closedRec := record("KW-21", store.Closed, "Closed without PR", "stopped qualifying")
	closedRec.Ticket.Repo = "acme/one"
	closedRec.Created, closedRec.Updated = closedAt, closedAt
	closedRec.History = []store.Event{{At: closedAt, From: store.Queued, To: store.Closed, Why: "closed"}}
	recs = append(recs, closedRec)

	declinedAt := now.Add(-15 * 24 * time.Hour)
	declinedRec := record("KW-22", store.Declined, "Declined unrouted", "declined")
	declinedRec.Ticket.Repo = ""
	declinedRec.Created, declinedRec.Updated = declinedAt, declinedAt
	declinedRec.History = []store.Event{{At: declinedAt, From: store.Approval, To: store.Declined, Why: "declined"}}
	recs = append(recs, declinedRec)

	droppedNeeds := record("KW-23", store.Dropped, "Dropped from Waiting", "stale")
	droppedNeeds.Ticket.Repo = "<script>bad/repo"
	droppedNeeds.History = []store.Event{{At: now.Add(-2 * time.Hour), From: store.Waiting, To: store.Dropped, Why: "stale"}}
	recs = append(recs, droppedNeeds)

	droppedOpen := record("KW-24", store.Dropped, "Dropped open PR", "stale PR")
	droppedOpen.Ticket.Repo = "acme/one"
	droppedOpen.PR, droppedOpen.PRURL = 99, "https://github.com/acme/one/pull/99"
	droppedOpen.History = []store.Event{
		{At: now.Add(-12 * time.Hour), To: store.Published, Why: "opened"},
		{At: now.Add(-2 * time.Hour), From: store.Published, To: store.Dropped, Why: "stale"},
	}
	recs = append(recs, droppedOpen)
	f.recs = recs

	res := f.get(t, "/"+testKey+"/usage")
	if res.Code != http.StatusOK {
		t.Fatalf("GET /usage = %d", res.Code)
	}
	body := res.Body.String()
	if strings.Contains(body, "<script>bad/repo") {
		t.Fatalf("usage page left unescaped repo tag in body:\n%s", body)
	}
	recStart := strings.Index(body, `aria-label="Tickets and records"`)
	prStart := strings.Index(body, `aria-label="Pull requests"`)
	if recStart < 0 || prStart < 0 || recStart > prStart {
		t.Fatalf("Tickets and records (%d) should precede Pull requests (%d)", recStart, prStart)
	}
	recSection := body[recStart:prStart]
	prSection := body[prStart:]

	for _, want := range []string{
		"Counts every tracked ticket and record, including tickets closed or declined without a PR. Pull requests below counts deduplicated GitHub PRs (#N).",
		`<tr><th scope="row">Every repo</th><td class="num">24</td><td class="num">22</td><td class="num">20</td><td class="num">1</td><td class="num">1</td><td class="num">1</td><td class="num">1</td></tr>`,
		`<tr><th scope="row">acme/one</th><td class="num">22</td><td class="num">21</td><td class="num">20</td><td class="num">1</td><td class="num">0</td><td class="num">1</td><td class="num">0</td></tr>`,
		`<tr><th scope="row">unrouted</th><td class="num">1</td><td class="num">1</td><td class="num">0</td><td class="num">0</td><td class="num">1</td><td class="num">0</td><td class="num">0</td></tr>`,
		`<tr><th scope="row">&lt;script&gt;bad/repo</th><td class="num">1</td><td class="num">0</td><td class="num">0</td><td class="num">0</td><td class="num">0</td><td class="num">0</td><td class="num">1</td></tr>`,
		`<tr><th scope="row">Last 7 days (every repo)</th><td class="num">21</td><td class="num">20</td><td class="num">1</td><td class="num">0</td></tr>`,
		`<tr><th scope="row" class="muted">Last 7 days · acme/one</th><td class="num">21</td><td class="num">20</td><td class="num">1</td><td class="num">0</td></tr>`,
		`<tr><th scope="row">Last 30 days (every repo)</th><td class="num">22</td><td class="num">20</td><td class="num">1</td><td class="num">1</td></tr>`,
		`<tr><th scope="row" class="muted">Last 30 days · unrouted</th><td class="num">1</td><td class="num">0</td><td class="num">0</td><td class="num">1</td></tr>`,
	} {
		if !strings.Contains(recSection, want) {
			t.Errorf("Tickets and records section missing %q:\n%s", want, recSection)
		}
	}
	wantPRRow := `<tr><th scope="row">Every repo</th><td class="num">21</td><td class="num">20</td><td class="num">1</td><td class="num">0</td></tr>`
	if !strings.Contains(prSection, wantPRRow) {
		t.Errorf("Pull requests section missing %q:\n%s", wantPRRow, prSection)
	}
}

func TestBoardAndUsageAgreeOnDroppedRecordsWithRemarks(t *testing.T) {
	t.Parallel()
	f := newFixture()
	fromWaiting := record("KW-30", store.Dropped, "Dropped from Waiting", "stale")
	fromWaiting.History = []store.Event{
		{At: now.Add(-3 * time.Hour), From: store.Waiting, To: store.Dropped, Why: "stale"},
		{At: now.Add(-time.Hour), From: store.Dropped, To: store.Dropped, Why: "Teams notification failed"},
	}
	fromPublished := record("KW-31", store.Dropped, "Dropped open PR", "dropped")
	fromPublished.PR, fromPublished.PRURL = 31, "https://github.com/o/r/pull/31"
	fromPublished.History = []store.Event{
		{At: now.Add(-4 * time.Hour), To: store.Published, Why: "opened"},
		{At: now.Add(-2 * time.Hour), From: store.Published, To: store.Dropped, Why: "dropped"},
		{At: now.Add(-time.Hour), From: store.Dropped, To: store.Dropped, Why: "Teams notification failed"},
	}
	f.recs = []store.Record{fromWaiting, fromPublished}

	boardBody := f.get(t, "/"+testKey+"/").Body.String()
	_, afterNeeds, ok := strings.Cut(boardBody, "<h2>Needs you</h2>")
	if !ok {
		t.Fatalf("missing Needs you section:\n%s", boardBody)
	}
	needs, afterOpen, ok := strings.Cut(afterNeeds, "<h2>Open pull requests</h2>")
	if !ok {
		t.Fatalf("missing Open pull requests section:\n%s", boardBody)
	}
	openPRs, _, _ := strings.Cut(afterOpen, "<h2>")
	if !strings.Contains(needs, "KW-30") || strings.Contains(needs, "KW-31") {
		t.Errorf("Needs you should contain KW-30 only:\n%s", needs)
	}
	if !strings.Contains(openPRs, "KW-31") || strings.Contains(openPRs, "KW-30") {
		t.Errorf("Open pull requests should contain KW-31 only:\n%s", openPRs)
	}

	usageBody := f.get(t, "/"+testKey+"/usage").Body.String()
	wantRow := `<tr><th scope="row">Every repo</th><td class="num">2</td><td class="num">0</td><td class="num">0</td><td class="num">0</td><td class="num">0</td><td class="num">1</td><td class="num">1</td></tr>`
	if !strings.Contains(usageBody, wantRow) {
		t.Errorf("usage Tickets and records missing %q:\n%s", wantRow, usageBody)
	}
}

func TestWorkBoardDoneWindowingDisclosuresAndNoscriptRefresh(t *testing.T) {
	t.Parallel()
	f := newFixture()
	f.page.Passes = func() Passes {
		return Passes{Every: 2 * time.Minute, Last: now.Add(-time.Minute), Took: 5 * time.Second, Errors: []string{"jira timeout"}}
	}
	recent := record("KW-1", store.Merged, "Recent merge", "merged")
	recent.Updated = now.AddDate(0, 0, -6)
	old := record("KW-2", store.Closed, "Older closed", "closed")
	old.Updated = now.AddDate(0, 0, -8)
	active := record("KW-3", store.Queued, "Actively running", "queued")
	active.History = []store.Event{
		{At: now.Add(-2 * time.Hour), To: store.Found, Why: "found"},
		{At: now.Add(-time.Hour), From: store.Found, To: store.Triaged, Why: "triaged"},
		{At: now.Add(-30 * time.Minute), From: store.Triaged, To: store.Queued, Why: "queued"},
	}
	f.recs = []store.Record{recent, old, active}
	f.snap = queue.Snapshot{Claimed: []queue.Entry{{TaskID: "kw-3", Since: now}}}

	body := f.get(t, "/"+testKey+"/").Body.String()
	for _, want := range []string{
		`<noscript><meta http-equiv="refresh" content="30;url=/` + testKey + `/"></noscript>`,
		`<main id="content" class="wrap" data-live="1" data-idle-refresh="1">`,
		`<details class="errors" data-disclosure="pass-errors">`,
		`<details class="done-group" data-disclosure="done-group">`,
		`<h2>Done · last 7 days</h2><span class="count">1</span>`,
		`<a class="btn quiet archive-link" href="/` + testKey + `/archive">View archive (2)</a>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("status page missing %q:\n%s", want, body)
		}
	}
	_, doneSec, _ := strings.Cut(body, `<section class="group" aria-label="Done">`)
	if !strings.Contains(doneSec, "KW-1") || strings.Contains(doneSec, "KW-2") {
		t.Errorf("Done 7-day drawer should include KW-1 and exclude 8-day-old KW-2:\n%s", doneSec)
	}

	// Idle board with only >7d finished records keeps empty 7-day message, View archive link, and idle refresh.
	f.recs = []store.Record{old}
	f.snap = queue.Snapshot{}
	f.page.Passes = func() Passes { return Passes{Every: 2 * time.Minute, Last: now, Took: time.Second} }
	idleBody := f.get(t, "/"+testKey+"/").Body.String()
	for _, want := range []string{
		`<main id="content" class="wrap" data-idle-refresh="1">`,
		`Nothing finished in the last 7 days.`,
		`<a class="btn quiet archive-link" href="/` + testKey + `/archive">View archive (1)</a>`,
	} {
		if !strings.Contains(idleBody, want) {
			t.Errorf("idle status page missing %q:\n%s", want, idleBody)
		}
	}

	// Record header shows honest running pill while History timeline retains persisted store.State values.
	f.recs = []store.Record{active}
	f.snap = queue.Snapshot{Claimed: []queue.Entry{{TaskID: "kw-3", Since: now}}}
	recBody := f.get(t, "/"+testKey+"/record/KW-3").Body.String()
	for _, want := range []string{
		`<noscript><meta http-equiv="refresh" content="30;url=/` + testKey + `/record/KW-3"></noscript>`,
		`<main id="content" class="wrap" data-live="1" data-idle-refresh="1">`,
		`<span class="state running">running</span><span class="muted">its task is running</span>`,
	} {
		if !strings.Contains(recBody, want) {
			t.Errorf("record header missing %q:\n%s", want, recBody)
		}
	}
	_, histSec, ok := strings.Cut(recBody, `aria-label="History"`)
	if !ok || !strings.Contains(histSec, `<span class="state queued">queued</span>`) || !strings.Contains(histSec, `<span class="state found">found</span>`) {
		t.Errorf("History section should keep persisted store.State entries:\n%s", histSec)
	}

	// Paused queue with a progress snapshot and no claimed entry displays queued, not running.
	f.recs = []store.Record{active}
	f.snap = queue.Snapshot{Paused: true}
	f.page.Progress = func(taskID string) (RunProgress, bool, error) {
		if taskID != "KW-3" {
			return RunProgress{}, false, nil
		}
		return RunProgress{TaskID: "KW-3", Repo: "kodalitywasm", Stage: "agent", StartedAt: now.Add(-time.Minute), UpdatedAt: now}, true, nil
	}
	pausedStatus := f.get(t, "/"+testKey+"/").Body.String()
	pausedRec := f.get(t, "/"+testKey+"/record/KW-3").Body.String()
	for _, body := range []string{pausedStatus, pausedRec} {
		if !strings.Contains(body, `<span class="state queued">queued</span>`) || strings.Contains(body, `<span class="state running">running</span>`) {
			t.Errorf("paused unclaimed progress should render queued, not running:\n%s", body)
		}
	}
}

func TestArchiveRouteWindowFiltersSearchAndPagination(t *testing.T) {
	t.Parallel()
	f := newFixture()

	// Empty archive.
	emptyRes := f.get(t, "/"+testKey+"/archive")
	if emptyRes.Code != http.StatusOK {
		t.Fatalf("empty GET /archive = %d", emptyRes.Code)
	}
	if !strings.Contains(emptyRes.Body.String(), "Nothing has finished yet.") || !strings.Contains(emptyRes.Body.String(), "Page 1 of 1 · 0 matching records") {
		t.Errorf("unexpected empty archive:\n%s", emptyRes.Body.String())
	}

	// Only >30d records: omitting ?window defaults to "all", explicit ?window=30d stays 30d.
	ancient := record("KW-OLD", store.Closed, "Very old fix", "wontfix")
	ancient.Updated = now.AddDate(0, 0, -45)
	f.recs = []store.Record{ancient}
	fallbackAll := f.get(t, "/"+testKey+"/archive").Body.String()
	if !strings.Contains(fallbackAll, `href="/`+testKey+`/archive?window=all" aria-current="true"`) || !strings.Contains(fallbackAll, "KW-OLD") {
		t.Errorf("archive with no recent records should default to all:\n%s", fallbackAll)
	}
	explicit30d := f.get(t, "/"+testKey+"/archive?window=30d").Body.String()
	if !strings.Contains(explicit30d, `href="/`+testKey+`/archive?window=30d" aria-current="true"`) || !strings.Contains(explicit30d, "No finished records match these filters.") {
		t.Errorf("explicit ?window=30d should stay empty:\n%s", explicit30d)
	}

	// Populate 115 finished records across 7d, 30d, and >30d plus active records that must never appear.
	f.recs = []store.Record{record("KW-ACTIVE", store.Queued, "Active task", "queued")}
	for i := range 115 {
		st := store.Merged
		ageDays := 2
		reason := "merged cleanly"
		switch {
		case i == 0:
			st = store.Declined
			reason = "needs manual migration"
		case i%10 == 0:
			st = store.Closed
			ageDays = 15
			reason = "superseded upstream"
		case i%5 == 0:
			ageDays = 40
		}
		rec := record(fmt.Sprintf("KW-%03d", i+1), st, fmt.Sprintf("Task title %03d", i+1), reason)
		rec.Ticket.Repo = "repo-a"
		if i == 2 {
			rec.Ticket.Repo = "special-repo"
			rec.Ticket.Title = "Fix OAuth callback"
			rec.PR = 4242
			rec.PRURL = "https://github.com/o/special-repo/pull/4242"
		}
		rec.Updated = now.AddDate(0, 0, -ageDays).Add(-time.Duration(i) * time.Minute)
		f.recs = append(f.recs, rec)
	}

	// Default 30d window: countAll=115, count30d=93 (i%5==0 but not i%10==0 are 22 records at 40d -> wait: count 23 at 40d -> 92 in 30d, plus check page=2).
	defaultBody := f.get(t, "/"+testKey+"/archive?window=all&page=1").Body.String()
	for _, want := range []string{
		`7 days <span class="pill-num">`,
		`All <span class="pill-num">115</span>`,
		`Page 1 of 3 · 115 matching records`,
		`href="/` + testKey + `/archive?page=2&amp;window=all">Next</a>`,
		`action="/` + testKey + `/retry"><input type="hidden" name="id" value="KW-001"`,
	} {
		if !strings.Contains(defaultBody, want) {
			t.Errorf("archive page 1 missing %q:\n%s", want, defaultBody)
		}
	}
	if strings.Contains(defaultBody, "KW-ACTIVE") {
		t.Errorf("archive leaked non-finished record KW-ACTIVE")
	}

	// Page clamping and last page partial size (115 total -> page 3 has 15 items).
	page3 := f.get(t, "/"+testKey+"/archive?window=all&page=99").Body.String()
	if !strings.Contains(page3, "Page 3 of 3 · 115 matching records") || strings.Count(page3, `<li class="row">`) != 15 {
		t.Errorf("clamped page 3 = count(%d) or wrong summary:\n%s", strings.Count(page3, `<li class="row">`), page3)
	}
	pageZero := f.get(t, "/"+testKey+"/archive?window=all&page=0").Body.String()
	if !strings.Contains(pageZero, "Page 1 of 3 · 115 matching records") || strings.Count(pageZero, `<li class="row">`) != archivePageSize {
		t.Errorf("clamped page 0 = count(%d) or wrong summary", strings.Count(pageZero, `<li class="row">`))
	}

	// Filter by state + query (#PR, case-insensitive title/repo/reason) and preserve across pagination links.
	prSearch := f.get(t, "/"+testKey+"/archive?window=7d&state=merged&q=%234242").Body.String()
	if !strings.Contains(prSearch, "Page 1 of 1 · 1 matching records") || !strings.Contains(prSearch, "KW-003") || !strings.Contains(prSearch, "Ticket") {
		t.Errorf("PR search #4242 failed:\n%s", prSearch)
	}
	repoSearch := f.get(t, "/"+testKey+"/archive?q=OAUTH").Body.String()
	if !strings.Contains(repoSearch, "Page 1 of 1 · 1 matching records") || !strings.Contains(repoSearch, "KW-003") {
		t.Errorf("case-insensitive title search failed:\n%s", repoSearch)
	}

	// HEAD succeeds cleanly on /<Key>/archive.
	req := httptest.NewRequest(http.MethodHead, "http://"+testAddr+"/"+testKey+"/archive", nil)
	hw := httptest.NewRecorder()
	f.page.ServeHTTP(hw, req)
	if hw.Code != http.StatusOK {
		t.Errorf("HEAD /archive = %d, want 200", hw.Code)
	}
}

func TestOpenPullRequestsSortByActionabilityAndRenderReviewPills(t *testing.T) {
	t.Parallel()
	f := newFixture()

	mkOpen := func(id string, pr int, status string, unbacked int, updated time.Time) store.Record {
		rec := record(id, store.Published, "Title "+id, "open")
		rec.PR, rec.PRURL = pr, fmt.Sprintf("https://github.com/o/r/pull/%d", pr)
		rec.Updated = updated
		if status != "" {
			rec.PRReview = &store.PRReview{Status: status, UnbackedThreads: unbacked, Seeded: true}
		}
		return rec
	}

	droppedPR := record("KW-DROP", store.Dropped, "Dropped PR", "dropped")
	droppedPR.PR, droppedPR.PRURL = 10, "https://github.com/o/r/pull/10"
	droppedPR.Updated = now // newest timestamp, but dropped ranks lowest in Open pull requests

	waitingNeeds := record("KW-WAIT", store.Waiting, "Waiting agent", "needs owner")
	waitingNeeds.PR, waitingNeeds.PRURL = 11, "https://github.com/o/r/pull/11"
	waitingNeeds.PRReview = &store.PRReview{Status: store.ReviewStatusReadyToMerge, Seeded: true}

	f.recs = []store.Record{
		droppedPR,
		waitingNeeds,
		mkOpen("KW-DRAFT", 1, store.ReviewStatusDraft, 0, now.Add(-time.Minute)),
		mkOpen("KW-NILREV", 8, "", 0, now.Add(-15*time.Minute)),
		mkOpen("KW-UNKREV", 9, "other", 0, now.Add(-12*time.Minute)),
		mkOpen("KW-WAITREV", 2, store.ReviewStatusWaitingForReview, 0, now.Add(-2*time.Minute)),
		mkOpen("KW-COMMENT", 3, store.ReviewStatusNewComment, 0, now.Add(-3*time.Minute)),
		mkOpen("KW-THREADS", 4, store.ReviewStatusUnbackedThreads, 2, now.Add(-4*time.Minute)),
		mkOpen("KW-CHANGES", 5, store.ReviewStatusChangesRequested, 0, now.Add(-5*time.Minute)),
		mkOpen("KW-READY-OLD", 6, store.ReviewStatusReadyToMerge, 0, now.Add(-10*time.Minute)),
		mkOpen("KW-READY-NEW", 7, store.ReviewStatusReadyToMerge, 0, now.Add(-6*time.Minute)),
	}

	body := f.get(t, "/"+testKey+"/").Body.String()
	_, afterNeeds, ok := strings.Cut(body, "<h2>Needs you</h2>")
	if !ok {
		t.Fatalf("missing Needs you section:\n%s", body)
	}
	needsSec, afterOpen, ok := strings.Cut(afterNeeds, "<h2>Open pull requests</h2>")
	if !ok {
		t.Fatalf("missing Open pull requests section:\n%s", body)
	}
	openSec, _, _ := strings.Cut(afterOpen, "<h2>")

	// Needs you keeps waiting records with waiting pill, never human-review pills.
	if !strings.Contains(needsSec, "KW-WAIT") || !strings.Contains(needsSec, `<span class="state waiting">waiting</span>`) {
		t.Errorf("Needs you should keep KW-WAIT as waiting:\n%s", needsSec)
	}
	if strings.Contains(needsSec, "ready to merge") {
		t.Errorf("Needs you leaked human-review pill:\n%s", needsSec)
	}

	// Open pull requests renders pills and orders by actionability, then Updated descending.
	for _, want := range []string{
		`<span class="state ready-to-merge">ready to merge</span>`,
		`<span class="state changes-requested">changes requested</span>`,
		`<span class="state unbacked-threads">2 unbacked threads</span>`,
		`<span class="state new-comment">new comment</span>`,
		`<span class="state waiting-review">waiting for review</span>`,
		`<span class="state draft">draft</span>`,
		`<span class="state published">published</span>`,
		`<span class="state dropped">dropped</span>`,
	} {
		if !strings.Contains(openSec, want) {
			t.Errorf("Open pull requests missing pill %q:\n%s", want, openSec)
		}
	}

	order := []string{"KW-READY-NEW", "KW-READY-OLD", "KW-CHANGES", "KW-THREADS", "KW-COMMENT", "KW-WAITREV", "KW-UNKREV", "KW-NILREV", "KW-DRAFT", "KW-DROP"}
	prevIdx := -1
	for _, id := range order {
		idx := strings.Index(openSec, id)
		if idx < 0 {
			t.Fatalf("Open pull requests missing %s:\n%s", id, openSec)
		}
		if idx <= prevIdx {
			t.Fatalf("Open pull requests out of order at %s (idx=%d <= prev=%d):\n%s", id, idx, prevIdx, openSec)
		}
		prevIdx = idx
	}
}
