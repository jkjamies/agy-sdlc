package page

import (
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

func TestAReferrerPolicyInTheHTMLIsFoundHoweverItIsWritten(t *testing.T) {
	t.Parallel()
	for body, want := range map[string]string{
		`<meta name="referrer" content="no-referrer">`:                       "no-referrer",
		`<meta content='no-referrer' name='referrer'>`:                       "no-referrer",
		`<META NAME=Referrer CONTENT=no-referrer>`:                           "no-referrer",
		"<meta\n  charset=utf-8 name = \"referrer\"\n content=origin>":       "origin",
		`<meta name="referrer" data-name="example" content="no-referrer">`:   "no-referrer",
		`<meta name="referrer" content="no-referrer" data-content="origin">`: "no-referrer",
	} {
		if got := metaReferrers(body); len(got) != 1 || got[0] != want {
			t.Errorf("metaReferrers(%q) = %q, want %q", body, got, want)
		}
	}
	for _, body := range []string{
		`<meta name="viewport" content="no-referrer">`,
		`<meta charset="utf-8">`,
		`<p name="referrer" content="no-referrer">`,
		`<meta data-name="referrer" content="no-referrer">`,
	} {
		if got := metaReferrers(body); len(got) != 0 {
			t.Errorf("metaReferrers(%q) = %q, want none", body, got)
		}
	}
}

func TestEveryButtonsPostIsTakenAsThePagesOwn(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	empty := Page{Addr: f.page.Addr, Records: f.page.Records, Queue: f.page.Queue, Passes: f.page.Passes, Act: f.page.Act}
	w = httptest.NewRecorder()
	empty.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "http://"+testAddr+"//", nil))
	if w.Code != http.StatusNotFound {
		t.Errorf("a page with no key answered %d", w.Code)
	}
}

func TestEveryAnswerForbidsScriptsFramesAndReferrers(t *testing.T) {
	t.Parallel()
	f := newFixture()
	for _, w := range []*httptest.ResponseRecorder{f.get(t, "/"+testKey+"/"), f.get(t, "/nope/")} {
		csp := w.Header().Get("Content-Security-Policy")
		for _, want := range []string{"default-src 'none'", "connect-src 'self'", "frame-ancestors 'none'", "form-action 'self'", "base-uri 'none'"} {
			if !strings.Contains(csp, want) {
				t.Errorf("Content-Security-Policy = %q; want %s", csp, want)
			}
		}
		if strings.Contains(csp, "unsafe-inline") {
			t.Errorf("Content-Security-Policy = %q; it must let no unsafe-inline script or style in", csp)
		}
		for h, want := range map[string]string{"Referrer-Policy": "same-origin", "X-Frame-Options": "DENY", "X-Content-Type-Options": "nosniff", "Cache-Control": "no-store"} {
			if got := w.Header().Get(h); got != want {
				t.Errorf("%s = %q, want %q", h, got, want)
			}
		}
	}
	// The only style and script the policy lets in are the page's own, by
	// their hashes.
	w := f.get(t, "/"+testKey+"/")
	cspValues := w.Header().Values("Content-Security-Policy")
	if len(cspValues) != 1 {
		t.Fatalf("Content-Security-Policy headers = %q; want 1", cspValues)
	}
	directives := map[string][]string{}
	for _, part := range strings.Split(cspValues[0], ";") {
		fields := strings.Fields(part)
		if len(fields) == 0 {
			continue
		}
		name := strings.ToLower(fields[0])
		if _, seen := directives[name]; !seen {
			directives[name] = fields[1:]
		}
	}
	for _, tag := range []string{"style", "script"} {
		m := regexp.MustCompile(`(?s)<` + tag + `\b[^>]*>(.*?)</` + tag + `>`).FindStringSubmatch(w.Body.String())
		if m == nil {
			t.Fatalf("the page has no %s", tag)
		}
		sum := sha256.Sum256([]byte(m[1]))
		hash := "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
		effective := directives[tag+"-src"]
		if elem, ok := directives[tag+"-src-elem"]; ok {
			effective = elem
		}
		if len(effective) != 1 || effective[0] != hash {
			t.Errorf("Content-Security-Policy effective %s-src = %q; want only [%s]", tag, effective, hash)
		}
	}
}

func TestWhatATicketSaysStaysText(t *testing.T) {
	t.Parallel()
	f := newFixture()
	evil := record("KW-1", store.Waiting, `<script>alert(1)</script> fine`+"\u202e"+`gnp.exe`, `<img src=x onerror=alert(1)>`)
	evil.Ticket.URL = "javascript:alert(1)"
	evil.PRURL = "https://user:pass@github.com/x/y/pull/1"
	evil.Plan = "<b>plan</b>"
	evil.Questions = []string{"<b>question?</b>"}
	evil.Discussion = []string{"<b>discussion</b>"}
	evil.History[1].Why = "</td><script>alert(2)</script>"
	evilLive := record("KW-2", store.Fixing, `<script>alert(4)</script>`, "fixing")
	f.recs = []store.Record{evil, evilLive}
	f.snap = queue.Snapshot{Claimed: []queue.Entry{{TaskID: "KW-2", Since: now.Add(-time.Minute), Seen: now}}}
	f.page.Progress = func(id string) (RunProgress, bool, error) {
		if id != "KW-2" {
			return RunProgress{}, false, nil
		}
		return RunProgress{
			TaskID:    "KW-2",
			Stage:     "agent",
			UpdatedAt: now,
			Addressing: []task.ProgressItem{{
				Kind:     `blocking" onclick="alert(9)`,
				Severity: `<script>sev</script>`,
				Where:    `evil.go<img src=x onerror=alert(1)>`,
				Summary:  `<script>alert(3)</script>` + "\u202e" + `bad`,
				Detail:   `<script>alert(5)</script>` + "\n" + `<img src=x onerror=alert(6)>` + "\u202e" + `detail`,
			}},
		}, true, nil
	}
	addrDiscRE := regexp.MustCompile(`data-disclosure="(addr-[^"]+)"`)
	safeAddrKeyRE := regexp.MustCompile(`^addr-[0-9a-f]{16}(?:-[0-9]+)?$`)
	for _, path := range []string{"/" + testKey + "/", "/" + testKey + "/record/KW-1", "/" + testKey + "/record/KW-2", "/" + testKey + "/record/KW-2/left"} {
		body := f.get(t, path).Body.String()
		for _, bad := range []string{"<script>", "<img", "<b>", "javascript:", "\u202e", "user:pass", `onclick="alert(9)`} {
			if strings.Contains(body, bad) {
				t.Errorf("%s has %q, from what a ticket said:\n%s", path, bad, body)
			}
		}
		if strings.HasPrefix(path, "/"+testKey+"/record/KW-2") {
			if !strings.Contains(body, `id="live-addressing"`) || !strings.Contains(body, "&lt;script&gt;alert(3)&lt;/script&gt;bad") {
				t.Errorf("%s did not render escaped Addressing item:\n%s", path, body)
			}
			if !strings.Contains(body, "<pre>&lt;script&gt;alert(5)&lt;/script&gt;\n&lt;img src=x onerror=alert(6)&gt;detail</pre>") {
				t.Errorf("%s did not render escaped Addressing detail:\n%s", path, body)
			}
			m := addrDiscRE.FindStringSubmatch(body)
			if m == nil || !safeAddrKeyRE.MatchString(m[1]) {
				t.Errorf("%s had missing or unsafe addr disclosure attribute: %v", path, m)
			}
		}
	}
	if !strings.Contains(f.get(t, "/"+testKey+"/").Body.String(), "&lt;script&gt;alert(1)&lt;/script&gt; fine") {
		t.Error("status page doesn't show the title as text")
	}
}

func TestAnActionIsAPostFromThePageItself(t *testing.T) {
	t.Parallel()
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
	if w := f.post(t, "/"+testKey+"/retry", url.Values{"id": {"KW-3"}, "extra": {strings.Repeat("a", maxForm+1)}}, nil); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "the action's form can't be read") {
		t.Errorf("POST of a big form = %d (%q); want 400 rejecting oversized form", w.Code, w.Body.String())
	}
	if w := f.post(t, "/wrong/retry", form, nil); w.Code != http.StatusNotFound {
		t.Errorf("POST without the key = %d; want 404", w.Code)
	}
	if len(f.acted) != 0 {
		t.Fatalf("refused actions were applied: %+v", f.acted)
	}
	// A valid payload under the form-size limit with an ignored field reaches Act.
	belowLimit := url.Values{"id": {"KW-3"}, "extra": {strings.Repeat("a", maxForm/2)}}
	if w := f.post(t, "/"+testKey+"/retry", belowLimit, nil); w.Code != http.StatusSeeOther || len(f.acted) != 1 || f.acted[0] != (Action{Kind: "retry", ID: "KW-3"}) {
		t.Fatalf("POST of a below-limit form = %d, acted %+v; want 303 and retry KW-3", w.Code, f.acted)
	}
	// What the orchestrator refuses comes back as said, and stays there.
	f.err = errors.New("KW-7 is published; only a record waiting for a person or declined can be retried")
	w = f.post(t, "/"+testKey+"/retry", url.Values{"id": {"KW-7"}}, nil)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "KW-7 is published") || strings.Contains(w.Body.String(), `http-equiv="refresh"`) {
		t.Errorf("a refused action = %d:\n%s", w.Code, w.Body)
	}
}

var (
	tsTypeLine  = regexp.MustCompile("(?m)^type [^\n]+\n\n")
	tsInterface = regexp.MustCompile("(?ms)^interface [^{]+\\{.*?^\\}\n\n")
	tsGeneric   = regexp.MustCompile(`<HTML[A-Za-z]*Element>`)
	tsAs        = regexp.MustCompile(` as (?:StoredScrollState|HTML[A-Za-z]*Element|Window|Document|Node|EventTarget|unknown|string|number|boolean)`)
	tsRet       = regexp.MustCompile(`\): [A-Za-z| \[\]]+ =>`)
	tsParam     = regexp.MustCompile(`(\([a-z]+): [A-Za-z| ]+\)`)
	tsConst     = regexp.MustCompile(`(const [a-z]+): [A-Za-z\[\]]+ =`)
)

func stripTS(src string) string {
	s := tsTypeLine.ReplaceAllString(src, "")
	s = tsInterface.ReplaceAllString(s, "")
	s = tsGeneric.ReplaceAllString(s, "")
	s = tsAs.ReplaceAllString(s, "")
	s = tsRet.ReplaceAllString(s, ") =>")
	s = tsParam.ReplaceAllString(s, "$1)")
	return tsConst.ReplaceAllString(s, "$1 =")
}

func TestThemeToggleAndScriptStayInSync(t *testing.T) {
	t.Parallel()
	if icon("sun") == "" || icon("moon") == "" || icon("nope") != "" {
		t.Fatalf("icon(sun) = %q, icon(moon) = %q, icon(nope) = %q", icon("sun"), icon("moon"), icon("nope"))
	}
	raw, err := os.ReadFile("page.ts")
	if err != nil {
		t.Fatalf("read page.ts: %v", err)
	}
	if got := stripTS(string(raw)); got != pageJS {
		t.Errorf("stripTS(page.ts) != page.js:\ngot:\n%s\nwant:\n%s", got, pageJS)
	}
	if strings.Contains(pageJS, "<HTML") {
		t.Errorf("page.js retained a TypeScript generic:\n%s", pageJS)
	}
	for _, want := range []string{
		`const themeStorageKey = "agy-page-theme";`,
		`localStorage.getItem(themeStorageKey)`,
		`localStorage.setItem(themeStorageKey, next)`,
		`window.matchMedia("(prefers-color-scheme: light)")`,
		`document.documentElement.dataset.theme`,
		`btn.setAttribute("aria-pressed", pressed)`,
		`const repoSearchDebounceMs = 150;`,
		`Sources: GitHub + Jira`,
		`CodeRabbit: Off (drafts)`,
		`CodeRabbit: Standard`,
		`CodeRabbit: Deep + Verify`,
		`syncRepoSourcesUi`,
		`syncCoderabbitUi`,
		`activateRepoTab`,
		`applyCoderabbitDeepDom`,
		`applyCoderabbitVerifyDom`,
		`const idleRefreshMs = 10000;`,
		`readFocusedControl`,
		`restoreFocusedControl`,
		`findFocusedControl`,
		`formRecordID`,
		`dataset.disclosure`,
		`document.addEventListener("toggle"`,
	} {
		if !strings.Contains(pageJS, want) {
			t.Errorf("page.js lacks %q", want)
		}
	}
	if strings.Contains(pageJS, `active.closest("a, button, [tabindex]")`) {
		t.Error("page.js still freezes live refresh on focused links/buttons")
	}
}

func TestCodeRabbitReviewTablesMarkupCSPAndHeadlineTotals(t *testing.T) {
	t.Parallel()
	f := newFixture()
	stats := task.ReviewStats{
		CLIReviews: 2,
		PRReviews:  3,
		Critical:   1,
		Major:      4,
		Minor:      5,
		Nitpick:    2,
		Accepted:   6,
		Rejected:   3,
		Escalated:  1,
	}
	rec := record("KW-50", store.Merged, "Telemetry title", "merged")
	rec.PR, rec.PRURL = 50, "https://github.com/o/r/pull/50"
	rec.Reviews = 2
	rec.Runs = []store.Run{{
		TaskID:      "KW-50",
		FinishedAt:  now.Add(-2 * time.Hour),
		Outcome:     "ready_for_pr",
		Rounds:      2,
		Model:       task.Model{ID: "gemini-4-pro"},
		Usage:       task.Usage{Input: 1000, Output: 200},
		ReviewStats: task.ReviewStats{CLIReviews: 2, Critical: 1, Major: 2, Minor: 3, Accepted: 4},
	}}
	rec.PRReviews = []store.PRReviewEvent{{
		At:    now.Add(-90 * time.Minute),
		Stats: task.ReviewStats{PRReviews: 3, Major: 2, Minor: 2, Nitpick: 2, Accepted: 2, Rejected: 3, Escalated: 1},
	}}
	rec.Total = store.Total{
		Runs:        1,
		Rounds:      2,
		Usage:       task.Usage{Input: 1000, Output: 200},
		ReviewStats: stats,
	}
	rec.TotalByModel = map[string]store.Total{
		"gemini-4-pro": {Runs: 1, Rounds: 2, Usage: task.Usage{Input: 1000, Output: 200}, ReviewStats: rec.Runs[0].ReviewStats},
	}
	rec.TotalByStage = map[string]store.Total{
		store.StageRun: {Runs: 1, Rounds: 2, Usage: task.Usage{Input: 1000, Output: 200}, ReviewStats: rec.Runs[0].ReviewStats},
	}
	// Record whose kept Runs carry ReviewStats without Total.ReviewStats populated.
	runsOnly := record("KW-51", store.Waiting, "Runs review stats", "needs human")
	runsOnly.Runs = []store.Run{{TaskID: "KW-51", ReviewStats: task.ReviewStats{CLIReviews: 3, Major: 1}}}
	// PR-only record outside runs (e.g., adopted PR reviewed before any run).
	prOnly := record("PR-52", store.Merged, "PR only", "merged")
	prOnly.Ticket.Repo = "pronly-repo"
	prOnly.Total = store.Total{ReviewStats: task.ReviewStats{PRReviews: 1, Minor: 2}}
	prOnly.PRReviews = []store.PRReviewEvent{{At: now.Add(-time.Hour), Stats: task.ReviewStats{PRReviews: 1, Minor: 2}}}
	f.recs = []store.Record{rec, runsOnly, prOnly}

	tagStripper := regexp.MustCompile(`(?is)<(script|style)\b[^>]*>.*?</(script|style)>`)
	inlineAttr := regexp.MustCompile(`(?i)<[^>]*\s(?:style|on[a-z]+)\s*=`)
	for _, path := range []string{"/" + testKey + "/record/KW-50", "/" + testKey + "/record/KW-51", "/" + testKey + "/usage"} {
		w := f.get(t, path)
		if w.Code != http.StatusOK {
			t.Fatalf("GET %s = %d", path, w.Code)
		}
		body := w.Body.String()
		if csp := w.Header().Get("Content-Security-Policy"); strings.Contains(csp, "unsafe-inline") {
			t.Fatalf("%s CSP allows unsafe-inline: %s", path, csp)
		}
		markupOnly := tagStripper.ReplaceAllString(body, "")
		if inlineAttr.MatchString(markupOnly) {
			t.Fatalf("%s rendered inline style or event attribute:\n%s", path, body)
		}
	}

	recBody := f.get(t, "/"+testKey+"/record/KW-50").Body.String()
	for _, want := range []string{
		"2 CodeRabbit reviews",
		`<th scope="col">Reviews</th>`,
		`<section class="panel" aria-label="CodeRabbit reviews">`,
		`<table class="cr-reviews">`,
		`<caption>CodeRabbit reviews for KW-50</caption>`,
		`<th scope="col">CLI runs</th><th scope="col">PR runs</th><th scope="col">Total runs</th>`,
		`<th scope="col">Critical</th><th scope="col">Major</th><th scope="col">Minor</th><th scope="col">Nitpick</th>`,
		`<th scope="col">Accepted</th><th scope="col">Rejected</th><th scope="col">Escalated</th>`,
		`<tr><th scope="row">Ticket total</th><td class="num">2</td><td class="num">3</td><td class="num">5</td><td class="num">1</td><td class="num">4</td><td class="num">5</td><td class="num">2</td><td class="num">6</td><td class="num">3</td><td class="num">1</td></tr>`,
	} {
		if !strings.Contains(recBody, want) {
			t.Errorf("record KW-50 page missing %q:\n%s", want, recBody)
		}
	}

	runsOnlyBody := f.get(t, "/"+testKey+"/record/KW-51").Body.String()
	if !strings.Contains(runsOnlyBody, `<tr><th scope="row">Ticket total</th><td class="num">3</td><td class="num">0</td><td class="num">3</td><td class="num">0</td><td class="num">1</td>`) {
		t.Errorf("record KW-51 Runs ReviewStats fallback missing:\n%s", runsOnlyBody)
	}

	combined := record("KW-53", store.Published, "Combined CLI + PR", "waiting")
	combined.Total = store.Total{Runs: 1, ReviewStats: task.ReviewStats{CLIReviews: 2, PRReviews: 1, Minor: 1}}
	f.recs = append(f.recs, combined)
	combinedBody := f.get(t, "/"+testKey+"/record/KW-53").Body.String()
	if !strings.Contains(combinedBody, `<tr><th scope="row">Ticket total</th><td class="num">2</td><td class="num">1</td><td class="num">3</td>`) {
		t.Errorf("record KW-53 combined CLI + PR stats missing:\n%s", combinedBody)
	}

	usageBody := f.get(t, "/"+testKey+"/usage").Body.String()
	for _, want := range []string{
		`<caption>CodeRabbit reviews · Last 7 days</caption>`,
		`<caption>CodeRabbit reviews · Last 30 days</caption>`,
		`<caption>CodeRabbit reviews · All time</caption>`,
		`<tr><th scope="row">Overall</th><td class="num">2</td><td class="num">4</td><td class="num">6</td><td class="num">1</td><td class="num">4</td><td class="num">7</td><td class="num">2</td><td class="num">6</td><td class="num">3</td><td class="num">1</td></tr>`,
		`<tr><th scope="row">Repo · kodalitywasm</th><td class="num">2</td><td class="num">3</td><td class="num">5</td>`,
		`<tr><th scope="row">Repo · pronly-repo</th><td class="num">0</td><td class="num">1</td><td class="num">1</td>`,
		// Existing headline usage columns remain in place:
		`<tr><th scope="row">Every run</th><td class="num">1</td><td class="num">2</td>`,
	} {
		if !strings.Contains(usageBody, want) {
			t.Errorf("usage page missing %q:\n%s", want, usageBody)
		}
	}
	if strings.Contains(usageBody, "Model ·") {
		t.Errorf("usage page CodeRabbit reviews tables unexpectedly rendered per-model rows:\n%s", usageBody)
	}
	allTimeIdx := strings.Index(usageBody, "<h2>All time</h2>")
	if allTimeIdx < 0 {
		t.Fatalf("usage page missing All time section:\n%s", usageBody)
	}
	allTimeSection := usageBody[allTimeIdx:]
	for _, want := range []string{
		`<th scope="col">By model</th>`,
		`<th scope="row" class="mono">gemini-4-pro</th>`,
		`<th scope="col">By repo</th>`,
		`<th scope="col">By stage</th>`,
		`<th scope="row">run</th>`,
	} {
		if !strings.Contains(allTimeSection, want) {
			t.Errorf("usage All time section missing %q:\n%s", want, allTimeSection)
		}
	}
}

func TestUsageAllTimeModelAndStageEscaping(t *testing.T) {
	t.Parallel()
	f := newFixture()
	rec := record("KW-88", store.Merged, "Old run", "merged")
	// Finished 45 days ago so it appears only in All time, not in 7d/30d windows.
	rec.AddRun(store.Run{
		TaskID:     "KW-88-1",
		FinishedAt: now.AddDate(0, 0, -45),
		Model:      task.Model{ID: `<script>alert(1)</script>` + "\u202e" + `m`},
		Stage:      `<b>stage</b>` + "\u202e",
		Rounds:     1,
		Usage:      task.Usage{Input: 500, Output: 50},
	})
	f.recs = []store.Record{rec}

	body := f.get(t, "/"+testKey+"/usage").Body.String()
	for _, bad := range []string{"<script>alert(1)</script>", "<b>stage</b>", "\u202e", "Model ·"} {
		if strings.Contains(body, bad) {
			t.Errorf("usage page leaked unescaped or forbidden %q:\n%s", bad, body)
		}
	}
	allTimeIdx := strings.Index(body, "<h2>All time</h2>")
	if allTimeIdx < 0 {
		t.Fatalf("usage page missing All time section:\n%s", body)
	}
	allTime := body[allTimeIdx:]
	for _, want := range []string{
		`<th scope="col">By model</th>`,
		`<th scope="row" class="mono">&lt;script&gt;alert(1)&lt;/script&gt;m</th>`,
		`<th scope="col">By stage</th>`,
		`<th scope="row">&lt;b&gt;stage&lt;/b&gt;</th>`,
	} {
		if !strings.Contains(allTime, want) {
			t.Errorf("All time section missing escaped %q:\n%s", want, allTime)
		}
	}
}
