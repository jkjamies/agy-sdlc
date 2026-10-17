package page

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/queue"
	"github.com/jkjamies/agy-sdlc/internal/store"
	"github.com/jkjamies/agy-sdlc/internal/task"
	"github.com/jkjamies/agy-sdlc/internal/tickets"
)

const (
	testKey  = "k3y-0123456789abcdefghijklmnopqrstuvwxyzABCD"
	testAddr = "127.0.0.1:8249"
)

var now = time.Date(2026, 10, 15, 9, 0, 0, 0, time.UTC)

func record(id string, state store.State, title, reason string) store.Record {
	return store.Record{
		ID: id, State: state, Reason: reason,
		Ticket:  tickets.Ticket{Key: id, Title: title, Repo: "kodalitywasm", URL: "https://example.atlassian.net/browse/" + id},
		Task:    task.Task{ID: id},
		Created: now.Add(-2 * time.Hour), Updated: now.Add(-time.Hour),
		History: []store.Event{{At: now.Add(-2 * time.Hour), To: store.Found, Why: "found"}, {At: now.Add(-time.Hour), From: store.Found, To: state, Why: reason}},
	}
}

type fixture struct {
	page  *Page
	recs  []store.Record
	snap  queue.Snapshot
	acted []Action
	said  string
	err   error
}

func newFixture() *fixture {
	f := &fixture{said: "done"}
	f.page = &Page{
		Key: testKey, Addr: testAddr,
		Records: func() ([]store.Record, error) { return f.recs, nil },
		Queue:   func() (queue.Snapshot, error) { return f.snap, nil },
		Passes: func() Passes {
			return Passes{Every: 2 * time.Minute, Last: now.Add(-3 * time.Minute), Took: 14 * time.Second}
		},
		Act: func(_ context.Context, a Action) (string, error) {
			f.acted = append(f.acted, a)
			return f.said, f.err
		},
		Now: func() time.Time { return now },
	}
	return f
}

func (f *fixture) get(t *testing.T, path string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, "http://"+testAddr+path, nil)
	w := httptest.NewRecorder()
	f.page.ServeHTTP(w, r)
	return w
}

func (f *fixture) post(t *testing.T, path string, form url.Values, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "http://"+testAddr+path, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Origin", originUnder(f.policy(t), "http://"+testAddr))
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	for k, v := range headers {
		if v == "" {
			r.Header.Del(k)
		} else {
			r.Header.Set(k, v)
		}
	}
	w := httptest.NewRecorder()
	f.page.ServeHTTP(w, r)
	return w
}

var (
	metaTag  = regexp.MustCompile(`(?is)<meta\b[^>]*>`)
	metaAttr = regexp.MustCompile(`(?is)\b(name|content)\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'=<>` + "`" + `]+))`)
)

// metaReferrers are the referrer policies a page's HTML sets, in order, in
// its <meta name="referrer"> tags, however a tag writes its attributes:
// in either order, quoted either way or not at all, in any case.
func metaReferrers(body string) []string {
	var out []string
	for _, tag := range metaTag.FindAllString(body, -1) {
		var name, content string
		for _, a := range metaAttr.FindAllStringSubmatch(tag, -1) {
			v := strings.TrimSpace(a[2] + a[3] + a[4])
			if strings.EqualFold(a[1], "name") {
				name = v
			} else {
				content = v
			}
		}
		if strings.EqualFold(name, "referrer") {
			out = append(out, content)
		}
	}
	return out
}

// policy is the referrer policy a browser applies to the page's own forms:
// the Referrer-Policy the page answers with, unless its HTML sets one in a
// <meta name="referrer">, which a browser takes in the header's place.
func (f *fixture) policy(t *testing.T) string {
	t.Helper()
	w := f.get(t, "/"+testKey+"/")
	policy := w.Header().Get("Referrer-Policy")
	if set := metaReferrers(w.Body.String()); len(set) > 0 {
		policy = set[len(set)-1]
	}
	return policy
}

func TestAReferrerPolicyInTheHTMLIsFoundHoweverItIsWritten(t *testing.T) {
	for body, want := range map[string]string{
		`<meta name="referrer" content="no-referrer">`:                 "no-referrer",
		`<meta content='no-referrer' name='referrer'>`:                 "no-referrer",
		`<META NAME=Referrer CONTENT=no-referrer>`:                     "no-referrer",
		"<meta\n  charset=utf-8 name = \"referrer\"\n content=origin>": "origin",
	} {
		if got := metaReferrers(body); len(got) != 1 || got[0] != want {
			t.Errorf("metaReferrers(%q) = %q, want %q", body, got, want)
		}
	}
	for _, body := range []string{`<meta name="viewport" content="no-referrer">`, `<meta charset="utf-8">`, `<p name="referrer" content="no-referrer">`} {
		if got := metaReferrers(body); len(got) != 0 {
			t.Errorf("metaReferrers(%q) = %q, want none", body, got)
		}
	}
}

// originUnder is the Origin a browser sends with a form's POST from a page
// at origin to that same origin, under the page's Referrer-Policy, as the
// Fetch standard has it: null under no-referrer, and origin itself under
// every other policy, for a page served over plain http, as this one is.
func originUnder(policy, origin string) string {
	if policy == "no-referrer" {
		return "null"
	}
	return origin
}

func TestEveryButtonsPostIsTakenAsThePagesOwn(t *testing.T) {
	// Under no-referrer a browser sends a form's POST with Origin: null,
	// even to the page itself, so the page took every button for another
	// page's and refused it. post sends what a browser would, under the
	// page's own policy.
	f := newFixture()
	f.withSetup(&setupFake{}, true)
	policy := f.policy(t)
	if got := originUnder(policy, "http://"+testAddr); got != "http://"+testAddr {
		t.Fatalf("under the page's Referrer-Policy, %q, a browser posts its forms with Origin %q, which the page refuses", policy, got)
	}
	for _, path := range []string{"pause", "resume", "setup/login", "setup/jira", "setup/tickets", "setup/notify", "setup/doctor", "setup/restart"} {
		if w := f.post(t, "/"+testKey+"/"+path, url.Values{"repo": {"kodalitywasm"}}, nil); w.Code == http.StatusForbidden {
			t.Errorf("POST %s, as a browser sends it, = 403: %s", path, w.Body)
		}
	}
}

func TestOnlyThePagesOwnLinkOpensIt(t *testing.T) {
	f := newFixture()
	for _, path := range []string{"/", "/nope/", "/" + testKey[:len(testKey)-1] + "/", "/" + testKey + "x/", "//" + testKey + "/"} {
		if w := f.get(t, path); w.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d; want 404", path, w.Code)
		}
	}
	if w := f.get(t, "/"+testKey+"/"); w.Code != http.StatusOK {
		t.Fatalf("GET the page = %d: %s", w.Code, w.Body)
	}
	if w := f.get(t, "/"); !strings.Contains(w.Body.String(), "agy-orchestrator page") {
		t.Errorf("the bare address doesn't say how to open the page: %s", w.Body)
	}
	// A name a rebinding DNS points here, with the right key, still gets
	// nothing.
	r := httptest.NewRequest(http.MethodGet, "http://evil.example:8249/"+testKey+"/", nil)
	w := httptest.NewRecorder()
	f.page.ServeHTTP(w, r)
	if w.Code != http.StatusForbidden {
		t.Errorf("GET from another Host = %d; want 403", w.Code)
	}
	// A page without a key opens nothing.
	empty := *f.page
	empty.Key = ""
	w = httptest.NewRecorder()
	empty.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "http://"+testAddr+"//", nil))
	if w.Code != http.StatusNotFound {
		t.Errorf("a page with no key answered %d", w.Code)
	}
}

func TestEveryAnswerForbidsScriptsFramesAndReferrers(t *testing.T) {
	f := newFixture()
	for _, w := range []*httptest.ResponseRecorder{f.get(t, "/"+testKey+"/"), f.get(t, "/nope/")} {
		csp := w.Header().Get("Content-Security-Policy")
		for _, want := range []string{"default-src 'none'", "frame-ancestors 'none'", "form-action 'self'", "base-uri 'none'"} {
			if !strings.Contains(csp, want) {
				t.Errorf("Content-Security-Policy = %q; want %s", csp, want)
			}
		}
		if strings.Contains(csp, "script-src") || strings.Contains(csp, "unsafe-inline") {
			t.Errorf("Content-Security-Policy = %q; it must let no script or inline style in", csp)
		}
		for h, want := range map[string]string{"Referrer-Policy": "same-origin", "X-Frame-Options": "DENY", "X-Content-Type-Options": "nosniff", "Cache-Control": "no-store"} {
			if got := w.Header().Get(h); got != want {
				t.Errorf("%s = %q, want %q", h, got, want)
			}
		}
	}
	// The one style the policy lets in is the page's own.
	w := f.get(t, "/"+testKey+"/")
	m := regexp.MustCompile(`(?s)<style>(.*?)</style>`).FindStringSubmatch(w.Body.String())
	if m == nil {
		t.Fatal("the page has no style")
	}
	sum := sha256.Sum256([]byte(m[1]))
	if hash := "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"; !strings.Contains(w.Header().Get("Content-Security-Policy"), hash) {
		t.Errorf("the policy doesn't let the page's own style in: want %s", hash)
	}
	if strings.Contains(w.Body.String(), "<script") {
		t.Error("the page has a script")
	}
}

func TestThePageShowsWhatWaitsOnTheOwnerAndWhatRuns(t *testing.T) {
	f := newFixture()
	asked := record("KW-1", store.Approval, "Add a sitemap", "waiting for the owner's approval")
	asked.AskedAt = now.Add(-30 * time.Minute)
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
	f.recs = []store.Record{asked, notYet, stuck, withPR, running, queued, published, declined, merged}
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
		"Needs you": {"KW-1", "KW-2", "KW-3", "KW-4"}, "Working": {"KW-5", "KW-6"},
		"Open pull requests": {"KW-7"}, "Done": {"KW-8", "KW-9"},
	} {
		s := section(title)
		for _, id := range ids {
			if !strings.Contains(s, ">"+id+"</a>") {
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
		approve + `KW-2"`: false, retry + `KW-3"`: true, retry + `KW-4"`: false} {
		if strings.Contains(needs, want) != ok {
			t.Errorf("Needs you has %s = %v, want %v", want, !ok, ok)
		}
	}
	if !strings.Contains(section("Done"), retry+`KW-8"`) || strings.Contains(section("Done"), retry+`KW-9"`) {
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
	if !strings.Contains(body, `action="/`+testKey+`/pause"`) || strings.Contains(body, "Paused since") {
		t.Error("a running orchestrator must offer a pause, and say nothing of one")
	}
}

func TestWhatATicketSaysStaysText(t *testing.T) {
	f := newFixture()
	evil := record("KW-1", store.Waiting, `<script>alert(1)</script> fine`+"\u202e"+`gnp.exe`, `<img src=x onerror=alert(1)>`)
	evil.Ticket.URL = "javascript:alert(1)"
	evil.PRURL = "https://user:pass@github.com/x/y/pull/1"
	evil.Plan = "<b>plan</b>"
	evil.History[1].Why = "</td><script>alert(2)</script>"
	f.recs = []store.Record{evil}
	for _, path := range []string{"/" + testKey + "/", "/" + testKey + "/record/KW-1"} {
		body := f.get(t, path).Body.String()
		for _, bad := range []string{"<script>", "<img", "<b>", "javascript:", "\u202e", "user:pass"} {
			if strings.Contains(body, bad) {
				t.Errorf("%s has %q, from what a ticket said:\n%s", path, bad, body)
			}
		}
		if !strings.Contains(body, "&lt;script&gt;alert(1)&lt;/script&gt; fine") {
			t.Errorf("%s doesn't show the title as text:\n%s", path, body)
		}
	}
}

func TestARecordShowsItsHistoryNewestFirst(t *testing.T) {
	f := newFixture()
	rec := record("KW-1", store.Approval, "Add a sitemap", "waiting for the owner's approval")
	rec.Plan = "1. Add lastmod\n2. Test it"
	rec.AskedAt = now
	f.recs = []store.Record{rec}
	w := f.get(t, "/"+testKey+"/record/kw-1")
	body := w.Body.String()
	if w.Code != http.StatusOK || !strings.Contains(body, "1. Add lastmod\n2. Test it") {
		t.Fatalf("GET the record = %d:\n%s", w.Code, body)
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
	f := newFixture()
	f.snap = queue.Snapshot{Paused: true, Since: now.Add(-time.Hour)}
	f.page.Passes = func() Passes {
		return Passes{Every: 2 * time.Minute, Running: true, Tasks: true, Errors: []string{"KW-1: <b>GitHub</b> said 502"}}
	}
	body := f.get(t, "/"+testKey+"/").Body.String()
	for _, want := range []string{"Paused since", `action="/` + testKey + `/resume"`, "A pass is running.", "this process runs the tasks too",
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

func TestAnActionIsAPostFromThePageItself(t *testing.T) {
	f := newFixture()
	form := url.Values{"id": {"KW-3"}}
	f.said = "KW-3 starts over <soon>."
	w := f.post(t, "/"+testKey+"/retry", form, nil)
	if w.Code != http.StatusSeeOther || len(f.acted) != 1 || f.acted[0] != (Action{Kind: "retry", ID: "KW-3"}) {
		t.Fatalf("POST retry = %d, acted %+v", w.Code, f.acted)
	}
	// It leads back to the page, which says what came of it, so reloading
	// shows the page rather than doing it again.
	back := w.Header().Get("Location")
	if !strings.HasPrefix(back, "/"+testKey+"/?said=") {
		t.Fatalf("a done action leads to %q", back)
	}
	if body := f.get(t, back).Body.String(); !strings.Contains(body, `<p class="banner">KW-3 starts over &lt;soon&gt;.</p>`) {
		t.Errorf("the page doesn't say what the action did:\n%s", body)
	}
	if body := f.get(t, "/"+testKey+"/").Body.String(); !strings.Contains(body, `content="30;url=/`+testKey+`/"`) {
		t.Errorf("the page's refresh keeps what an action said:\n%s", body)
	}
	// Browsers that send neither header still act: the key is the guard.
	if w := f.post(t, "/"+testKey+"/pause", nil, map[string]string{"Origin": "", "Sec-Fetch-Site": ""}); w.Code != http.StatusSeeOther {
		t.Errorf("POST pause without Origin = %d", w.Code)
	}
	f.acted = nil
	for name, headers := range map[string]map[string]string{
		"another origin":       {"Origin": "https://evil.example"},
		"another port":         {"Origin": "http://127.0.0.1:9999"},
		"a cross-site request": {"Sec-Fetch-Site": "cross-site"},
		"a same-site request":  {"Sec-Fetch-Site": "same-site"},
	} {
		if w := f.post(t, "/"+testKey+"/retry", form, headers); w.Code != http.StatusForbidden {
			t.Errorf("POST from %s = %d; want 403", name, w.Code)
		}
	}
	if w := f.get(t, "/"+testKey+"/retry?id=KW-3"); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET retry = %d; want 405", w.Code)
	}
	if w := f.post(t, "/"+testKey+"/retry", url.Values{"id": {"../x"}}, nil); w.Code != http.StatusBadRequest {
		t.Errorf("POST retry of a bad ID = %d; want 400", w.Code)
	}
	if w := f.post(t, "/"+testKey+"/retry", url.Values{"id": {strings.Repeat("a", 8000)}}, nil); w.Code != http.StatusBadRequest {
		t.Errorf("POST of a big form = %d; want 400", w.Code)
	}
	if w := f.post(t, "/wrong/retry", form, nil); w.Code != http.StatusNotFound {
		t.Errorf("POST without the key = %d; want 404", w.Code)
	}
	if len(f.acted) != 0 {
		t.Fatalf("refused actions were applied: %+v", f.acted)
	}
	// What the orchestrator refuses comes back as said, and stays there.
	f.err = errors.New("KW-7 is published; only a record waiting for a person or declined can be retried")
	w = f.post(t, "/"+testKey+"/retry", url.Values{"id": {"KW-7"}}, nil)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "KW-7 is published") || strings.Contains(w.Body.String(), "refresh") {
		t.Errorf("a refused action = %d:\n%s", w.Code, w.Body)
	}
}

func TestTimesReadAsAPersonSaysThem(t *testing.T) {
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
	f := newFixture()
	rec := record("KW-1", store.Queued, "Add a sitemap", "handed to the worker")
	rec.Runs = []store.Run{
		{TaskID: "KW-1", FinishedAt: now, Outcome: "failed", Rounds: 2, Reviews: 1, Why: "the rule docs = gemini-3.8-flash-high",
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
	for _, want := range []string{`Gemini 3.8 Flash (High)<br><span class="mono muted">gemini-3.8-flash-high</span><br><span class="muted">the rule docs = gemini-3.8-flash-high</span>`, "81,723", "7,346, 5,872 of it thinking", "431,529", "not named",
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
