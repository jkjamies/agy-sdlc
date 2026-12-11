package page

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
	"github.com/jkjamies/agy-sdlc/internal/platform/proc"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

// chrome is a Chrome or Chromium to drive: AGY_CHROME, or one on the path,
// or the Mac's; "" when there is none.
func chrome() string {
	if p := os.Getenv("AGY_CHROME"); p != "" {
		return p
	}
	for _, name := range []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser"} {
		if p, err := exec.LookPath(name); err == nil {
			return p
		}
	}
	if p := "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"; func() bool { _, err := os.Stat(p); return err == nil }() {
		return p
	}
	return ""
}

func requireChrome(t *testing.T) string {
	t.Helper()
	if os.Getenv("AGY_BROWSER_TESTS") == "0" {
		t.Skip("AGY_BROWSER_TESTS=0")
	}
	browser := chrome()
	if browser == "" {
		if os.Getenv("AGY_BROWSER_TESTS") == "1" {
			t.Fatal("AGY_BROWSER_TESTS is set, but there is no Chrome here: install it, or set AGY_CHROME to one")
		}
		t.Skip("no Chrome here; CI runs this with AGY_BROWSER_TESTS=1")
	}
	return browser
}

func dumpDOM(t *testing.T, browser, target string) string {
	t.Helper()
	return dumpDOMBudget(t, browser, target, 5000)
}

func dumpDOMBudget(t *testing.T, browser, target string, budgetMs int) string {
	t.Helper()
	args := []string{
		"--headless=new", "--disable-gpu", "--no-first-run", "--no-default-browser-check",
		"--disable-background-networking", "--disable-component-update", "--disable-extensions",
		"--disable-sync", "--metrics-recording-only", "--password-store=basic",
		"--window-size=1280,900", "--user-data-dir=" + t.TempDir(),
		fmt.Sprintf("--virtual-time-budget=%d", budgetMs), "--dump-dom", target,
	}
	switch runtime.GOOS {
	case "darwin":
		// Avoid macOS Keychain IPC stalls on fresh headless profiles under parallel test load.
		args = append([]string{"--use-mock-keychain"}, args...)
	case "linux":
		// CI's runners give Chrome no user namespaces for its sandbox.
		args = append([]string{"--no-sandbox"}, args...)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, browser, args...)
	cmd.Env = proc.CleanEnv()
	proc.Group(cmd, 5*time.Second)
	dom, err := cmd.Output()
	proc.KillGroup(cmd)
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			stderr := strings.TrimSpace(string(ee.Stderr))
			// Headless Chrome on macOS can hit its internal teardown watchdog under parallel
			// test load after --dump-dom has already written the full document to stdout.
			if strings.Contains(stderr, "Teardown watchdog expired") && strings.Contains(string(dom), "</html>") {
				return string(dom)
			}
			if stderr != "" {
				if len(stderr) > 4096 {
					stderr = stderr[:4096]
				}
				t.Fatalf("chrome %s: %v\n%s", target, err, stderr)
			}
		}
		t.Fatalf("chrome %s: %v", target, err)
	}
	return string(dom)
}

// TestEveryFormOfThePageWorksInABrowser drives a real browser at the page,
// since what a browser sends with a form is what the page's guards judge,
// and tests that build the request themselves can't say. Twice they
// didn't: under the page's no-referrer, from its header and then from a
// <meta> in its HTML, Chrome posted every form with Origin: null, and the
// page refused each as another page's.
func TestEveryFormOfThePageWorksInABrowser(t *testing.T) {
	browser := requireChrome(t)
	f := newFixture()
	s := &setupFake{state: SetupState{
		Accounts: []GitHubAccountState{
			{ID: "jkjamies-app", AuthMode: "app", Login: "jkjamies", Owner: "jkjamies", ClientID: "Iv23li", CommitAuthor: "bot", BoundRepos: 1},
		},
		Defaults: GitHubDefaultsState{MaxRounds: "5", CapLabel: "needs-human", ReviewBots: "coderabbitai[bot]"},
		Jira:     JiraState{Site: "https://acme.atlassian.net", Email: "me@acme.com", Projects: "KW", Discovered: []tickets.JiraProject{{Key: "KW", Name: "Kodality Wasm"}}, Manual: []tickets.JiraProject{{Key: "OPS", Name: "Operations"}}, HasToken: true},
		Repos:    []RepoState{{Name: "kodalitywasm", Account: "jkjamies-app", AccountOwner: "jkjamies", Base: "main", Checks: []string{"test: go test ./..."}}},
		Agy:      AgyState{Settings: "/h/settings.json", Missing: []string{"write_file(/h/work/)"}},
		Hydrator: HydratorState{
			DefaultFileMB: 50, DefaultTotalMB: 200, DefaultFiles: 25,
			MCP: HydratorMCPState{
				Synced: true, EnabledCount: 1, TotalTools: 1, StandaloneCount: 1,
				Servers: []HydratorMCPServer{
					{
						Name: "google-developer-knowledge", Source: "standalone", Badge: "http · enabled", Cached: true, EnabledCount: 1, TotalCount: 1,
						ReadTools: []HydratorMCPTool{{ID: "mcp-tool-0-0", Spec: "google-developer-knowledge/search_documents", Name: "search_documents", Description: "Search docs", ReadOnlyHint: true, Enabled: true}},
					},
				},
			},
		},
		Notify: true, Restart: true,
	}, file: FileView{Title: "A config", Path: "/h/a.json", Content: "{}"}}
	f.withSetup(s, true)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f.page.Addr = ln.Addr().String()
	var mu sync.Mutex
	origins := map[string]string{}
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// ?probe=<action> serves the page as it is, its HTML and its
		// headers, but the script policy, with one line that clicks the
		// first button of the page's own form for <action>: a click, which
		// a form's checks and its submit event see, as a person's would.
		if action := r.URL.Query().Get("probe"); action != "" && r.Method == http.MethodGet {
			rec := httptest.NewRecorder()
			f.page.ServeHTTP(rec, r)
			for k, v := range rec.Header() {
				if k != "Content-Security-Policy" && k != "Content-Length" {
					w.Header()[k] = v
				}
			}
			form := `form[action="/` + testKey + `/` + action + `"]`
			if !strings.Contains(rec.Body.String(), `action="/`+testKey+`/`+action+`"`) {
				t.Errorf("the page has no form for %s", action)
			}
			w.WriteHeader(rec.Code)
			_, _ = w.Write([]byte(strings.Replace(rec.Body.String(), "</body>", `<script>document.querySelector('`+form+` button:not([form])').click()</script></body>`, 1)))
			return
		}
		// The fakes are written under mu, and read under it below.
		mu.Lock()
		defer mu.Unlock()
		if r.Method == http.MethodPost {
			origins[strings.TrimPrefix(r.URL.Path, "/"+testKey+"/")] = r.Header.Get("Origin")
		}
		f.page.ServeHTTP(w, r)
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	waitingRec := record("KW-3", store.Waiting, "Resume from saved patch", "token budget reached")
	waitingRec.Runs = []store.Run{{TaskID: "kw-3", FinishedAt: now, Outcome: "needs_human", Rounds: 1}}
	f.recs = []store.Record{waitingRec}
	base := "http://" + f.page.Addr + "/" + testKey + "/"
	for _, c := range []struct {
		page, action string
		done         func() bool
	}{
		{"", "pause", func() bool { return len(f.acted) == 1 && f.acted[0].Kind == "pause" }},
		{"record/KW-3", "record/KW-3/continue", func() bool {
			return len(f.acted) == 2 && f.acted[1] == (Action{Kind: "continue", ID: "KW-3"})
		}},
		{"setup", "setup/notify", func() bool { return s.notified == 1 }},
		{"setup", "setup/jira", func() bool { return len(s.jira) == 1 && !s.saved[0] }},
		{"setup", "setup/jira-on", func() bool { return len(s.jiraOn) == 1 && !s.jiraOn[0] }},
		{"setup", "setup/tickets", func() bool { return len(s.tickets) == 1 }},
		{"setup", "setup/defaults", func() bool { return len(s.defaults) == 1 }},
		{"setup", "setup/account-refresh", func() bool { return len(s.accountRefresh) == 1 }},
		{"setup", "setup/accounts-sync", func() bool { return s.accountsSync == 1 }},
		{"setup", "setup/account-logout", func() bool { return len(s.accountLogouts) == 1 }},
		{"setup", "setup/agy", func() bool { return s.agy == 1 }},
		{"setup", "setup/login", func() bool { return len(s.started) == 1 && s.started[0] == "jkjamies-app" }},
		{"setup", "setup/doctor", func() bool { return s.doctors == 1 }},
		{"setup", "setup/restart", func() bool { return s.restarts == 1 }},
		{"setup", "setup/stop", func() bool { return s.stops == 1 }},
		{"setup/edit?kind=orchestrator", "setup/edit", func() bool { return len(s.edits) == 1 }},
		{"setup/hydrator/mcp", "setup/hydrator/mcp/sync", func() bool { return s.hydratorSync == 1 }},
		{"setup/hydrator/mcp", "setup/hydrator/mcp", func() bool {
			return len(s.hydratorMCP) == 1 && len(s.hydratorMCP[0].Tools) == 1 && s.hydratorMCP[0].Tools[0] == "google-developer-knowledge/search_documents"
		}},
	} {
		target := base + c.page
		if strings.Contains(target, "?") {
			target += "&probe=" + c.action
		} else {
			target += "?probe=" + c.action
		}
		dom := dumpDOM(t, browser, target)
		mu.Lock()
		origin, done := origins[c.action], c.done()
		mu.Unlock()
		if strings.Contains(dom, "an action must come from the page itself") || origin != "http://"+f.page.Addr || !done {
			t.Errorf("%s, as Chrome posts it from the page: Origin %q, done %v:\n%.600s", c.action, origin, done, dom)
		}
	}
}

func TestRecordSplitLayoutAndNavigationWorkInABrowser(t *testing.T) {
	browser := requireChrome(t)
	f := newFixture()
	rec := record("KW-1", store.Approval, "Fix record split-grid overflow and plan navigation", "waiting for the owner's approval")
	rec.AskedAt = now.Add(-15 * time.Minute)
	rec.Plan = "1. Constrain .split > div with minmax(0, 1fr)\n2. Verify " + strings.Repeat("wide_plan_identifier_", 8)
	rec.Questions = []string{"Keep reduced-motion static?"}
	rec.Runs = []store.Run{
		{
			TaskID: "KW-1", FinishedAt: now.Add(-20 * time.Minute), Outcome: "checks failed on wide integration matrix",
			Rounds: 3, ReviewStats: task.ReviewStats{CLIReviews: 2}, Why: "the rule feature high repo:kodalitywasm = gemini-3.8-pro-high",
			Model: task.Model{ID: "gemini-3.8-pro-high-preview-2026-11", Label: "Gemini 3.8 Pro (High Effort)"},
			Usage: task.Usage{Input: 198228, Output: 24510, Thinking: 18420, CacheRead: 1431529},
		},
	}
	for i := 1; i <= 24; i++ {
		d := time.Duration(i) * time.Minute
		rec.History = append(rec.History, store.Event{
			At: now.Add(-d), From: store.Queued, To: store.Fixing,
			Why: fmt.Sprintf("fix round %d after review comments on layout containment", i),
		})
	}
	active := record("KW-2", store.Found, "Active orchestrator step", "triaging")
	f.recs = []store.Record{rec, active}
	f.page.ModelInFlight = func(id string) bool { return id == "KW-2" }

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f.page.Addr = ln.Addr().String()
	const layoutProbe = `(() => {
		const left = document.querySelector('.split > div').getBoundingClientRect();
		const runs = document.querySelector('section[aria-label="Runs"]').getBoundingClientRect();
		const plan = document.getElementById('plan').getBoundingClientRect();
		const hist = document.querySelector('section[aria-label="History"]').getBoundingClientRect();
		const box = document.querySelector('section[aria-label="Runs"] .tablebox');
		const model = document.querySelector('.runs td.model').getBoundingClientRect();
		const numWrap = getComputedStyle(document.querySelector('.runs td.num')).whiteSpace;
		const out = document.createElement('pre');
		out.id = 'probe-result';
		out.textContent = JSON.stringify({
			leftRight: left.right, runsRight: runs.right, planRight: plan.right,
			histLeft: hist.left, leftTop: left.top, histTop: hist.top,
			histHeight: hist.height, boxClient: box.clientWidth, boxScroll: box.scrollWidth,
			runsWidth: runs.width, modelWidth: model.width, numWrap: numWrap
		});
		document.body.appendChild(out);
	})()`
	const titleProbe = `(() => {
		const link = document.querySelector('.row .record-link');
		const titleSpan = document.querySelector('.row .record-link .title-text');
		const reduced = window.matchMedia('(prefers-reduced-motion: reduce)').matches;
		const wantSpin = reduced ? 'none' : 'spin';
		const spinAnim = getComputedStyle(document.querySelector('.glyph.running.spinning svg.i')).animationName;
		const handAnim = getComputedStyle(document.querySelector('.glyph.approval svg.i')).animationName;
		if (link.tabIndex !== 0 || spinAnim !== wantSpin || handAnim !== 'none') {
			document.body.dataset.bad = JSON.stringify({tab: link.tabIndex, spinAnim, wantSpin, handAnim});
			return;
		}
		titleSpan.click();
	})()`
	const viewPlanProbe = `(() => {
		const btn = document.querySelector('a.btn[href$="/record/KW-1#plan"]');
		if (!btn || btn.tabIndex !== 0) {
			document.body.dataset.bad = 'missing-view-plan';
			return;
		}
		btn.click();
	})()`
	probes := map[string]string{"layout": layoutProbe, "title": titleProbe, "viewplan": viewPlanProbe}
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if script, ok := probes[r.URL.Query().Get("probe")]; ok && r.Method == http.MethodGet {
			recW := httptest.NewRecorder()
			f.page.ServeHTTP(recW, r)
			for k, v := range recW.Header() {
				if k != "Content-Security-Policy" && k != "Content-Length" {
					w.Header()[k] = v
				}
			}
			w.WriteHeader(recW.Code)
			_, _ = w.Write([]byte(strings.Replace(recW.Body.String(), "</body>", "<script>"+script+"</script></body>", 1)))
			return
		}
		f.page.ServeHTTP(w, r)
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	base := "http://" + f.page.Addr + "/" + testKey + "/"
	layoutDOM := dumpDOM(t, browser, base+"record/KW-1?probe=layout")
	m := regexp.MustCompile(`(?s)<pre id="probe-result">(.*?)</pre>`).FindStringSubmatch(layoutDOM)
	if m == nil {
		t.Fatalf("missing layout probe output:\n%.800s", layoutDOM)
	}
	var g struct {
		LeftRight  float64 `json:"leftRight"`
		RunsRight  float64 `json:"runsRight"`
		PlanRight  float64 `json:"planRight"`
		HistLeft   float64 `json:"histLeft"`
		LeftTop    float64 `json:"leftTop"`
		HistTop    float64 `json:"histTop"`
		HistHeight float64 `json:"histHeight"`
		BoxClient  float64 `json:"boxClient"`
		BoxScroll  float64 `json:"boxScroll"`
		RunsWidth  float64 `json:"runsWidth"`
		ModelWidth float64 `json:"modelWidth"`
		NumWrap    string  `json:"numWrap"`
	}
	if err := json.Unmarshal([]byte(m[1]), &g); err != nil {
		t.Fatalf("unmarshal layout probe %q: %v", m[1], err)
	}
	if g.LeftRight > g.HistLeft || g.RunsRight > g.HistLeft || g.PlanRight > g.HistLeft {
		t.Errorf("left column overflowed into History: %+v", g)
	}
	if g.LeftTop-g.HistTop > 2 || g.HistTop-g.LeftTop > 2 || g.HistHeight <= 600 {
		t.Errorf("expected tall side-by-side History timeline at desktop width: %+v", g)
	}
	if g.BoxClient > g.RunsWidth || g.BoxScroll < g.BoxClient || g.ModelWidth < 200 || g.NumWrap != "nowrap" {
		t.Errorf("Runs table sizing/scroll broken: %+v", g)
	}

	titleDOM := dumpDOM(t, browser, base+"?probe=title")
	if !strings.Contains(titleDOM, "<title>KW-1 · agy-sdlc</title>") || strings.Contains(titleDOM, "data-bad=") {
		t.Errorf("clicking row title or active animation failed:\n%.800s", titleDOM)
	}

	planDOM := dumpDOM(t, browser, base+"?probe=viewplan")
	if !strings.Contains(planDOM, "<title>KW-1 · agy-sdlc</title>") || !strings.Contains(planDOM, `id="plan"`) {
		t.Errorf("clicking View plan failed to open record #plan:\n%.800s", planDOM)
	}
}

func TestCodeRabbitReviewTablesRenderInBothPalettesInBrowser(t *testing.T) {
	browser := requireChrome(t)
	f := newFixture()
	rec := record("KW-60", store.Merged, "Browser table check", "merged")
	rec.PR = 60
	rec.Reviews = 1
	rec.Runs = []store.Run{{
		TaskID:      "KW-60",
		FinishedAt:  now.Add(-time.Hour),
		Outcome:     "ready_for_pr",
		Rounds:      1,
		Model:       task.Model{ID: "gemini-4-pro"},
		Usage:       task.Usage{Input: 500, Output: 100},
		ReviewStats: task.ReviewStats{CLIReviews: 1, Major: 1, Accepted: 1},
	}}
	rec.PRReviews = []store.PRReviewEvent{{
		At:    now.Add(-30 * time.Minute),
		Stats: task.ReviewStats{PRReviews: 2, Critical: 1, Nitpick: 1, Rejected: 1, Escalated: 1},
	}}
	rec.Total = store.Total{
		Runs:        1,
		Rounds:      1,
		Usage:       task.Usage{Input: 500, Output: 100},
		ReviewStats: task.ReviewStats{CLIReviews: 1, PRReviews: 2, Critical: 1, Major: 1, Nitpick: 1, Accepted: 1, Rejected: 1, Escalated: 1},
	}
	f.recs = []store.Record{rec}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f.page.Addr = ln.Addr().String()
	paletteProbe := `(() => {
		const snap = (theme) => {
			document.documentElement.dataset.theme = theme;
			const tbl = document.querySelector('table.cr-reviews');
			const cap = tbl ? tbl.querySelector('caption') : null;
			const cols = tbl ? tbl.querySelectorAll('thead th[scope="col"]').length : 0;
			const rows = tbl ? tbl.querySelectorAll('tbody th[scope="row"]').length : 0;
			const cs = cap ? getComputedStyle(cap) : getComputedStyle(document.body);
			const rect = tbl ? tbl.getBoundingClientRect() : {width: 0, height: 0};
			return {bg: cs.backgroundColor, fg: cs.color, w: rect.width, h: rect.height, cols, rows};
		};
		const out = document.createElement('pre');
		out.id = 'probe-cr';
		out.textContent = JSON.stringify({dark: snap('dark'), light: snap('light')});
		document.body.appendChild(out);
	})()`
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("probe") == "cr" && r.Method == http.MethodGet {
			recW := httptest.NewRecorder()
			f.page.ServeHTTP(recW, r)
			for k, v := range recW.Header() {
				if k != "Content-Security-Policy" && k != "Content-Length" {
					w.Header()[k] = v
				}
			}
			w.WriteHeader(recW.Code)
			_, _ = w.Write([]byte(strings.Replace(recW.Body.String(), "</body>", "<script>"+paletteProbe+"</script></body>", 1)))
			return
		}
		f.page.ServeHTTP(w, r)
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	for _, path := range []string{"record/KW-60?probe=cr", "usage?probe=cr"} {
		dom := dumpDOM(t, browser, "http://"+f.page.Addr+"/"+testKey+"/"+path)
		m := regexp.MustCompile(`(?s)<pre id="probe-cr">(.*?)</pre>`).FindStringSubmatch(dom)
		if m == nil {
			t.Fatalf("%s missing cr probe:\n%.800s", path, dom)
		}
		type crSnap struct {
			Bg   string  `json:"bg"`
			Fg   string  `json:"fg"`
			W    float64 `json:"w"`
			H    float64 `json:"h"`
			Cols int     `json:"cols"`
			Rows int     `json:"rows"`
		}
		var got struct {
			Dark  crSnap `json:"dark"`
			Light crSnap `json:"light"`
		}
		if err := json.Unmarshal([]byte(m[1]), &got); err != nil {
			t.Fatalf("%s unmarshal cr probe %q: %v", path, m[1], err)
		}
		if got.Dark.Bg == got.Light.Bg || got.Dark.Fg == got.Light.Fg || got.Dark.Cols != 11 || got.Dark.Rows < 1 || got.Dark.W <= 200 || got.Light.W <= 200 {
			t.Fatalf("%s unexpected cr table probe: %+v", path, got)
		}
	}
}

func TestAddressingDetailsPersistAcrossLiveRefreshAndKeepWhereHandlesIntactInBrowser(t *testing.T) {
	browser := requireChrome(t)
	f := newFixture()
	rec := record("KW-70", store.Fixing, "Expandable addressing browser check", "resolving PR feedback")
	rec.PR = 70
	f.recs = []store.Record{rec}
	f.snap = queue.Snapshot{Claimed: []queue.Entry{{TaskID: "kw-70-r1", Since: now.Add(-2 * time.Minute), Seen: now}}}
	var liveStep atomic.Int32
	liveStep.Store(3)
	f.page.Progress = func(taskID string) (RunProgress, bool, error) {
		step := int(liveStep.Load())
		return RunProgress{
			TaskID:         "KW-70-r1",
			Repo:           "agy-sdlc",
			SourceDir:      "out",
			StartedAt:      now.Add(-2 * time.Minute),
			UpdatedAt:      now.Add(-10 * time.Second),
			MaxDuration:    time.Hour,
			Round:          1,
			MaxRounds:      5,
			Stage:          "agent",
			AgentReason:    "resolving PR feedback",
			StepIndex:      &step,
			StepTool:       "edit_file",
			StepBreadcrumb: fmt.Sprintf("step %d edit_file main.go", step),
			Addressing: []task.ProgressItem{
				{
					Kind:    "comment",
					Where:   "jkjamies",
					Summary: "Please address these items:…",
					Detail:  "Please address these items:\n1. Fix wrapping\n2. Add dropdown",
				},
				{
					Kind:    "thread",
					Where:   "internal/orchestrator/page/templates/layout.html:65",
					Summary: "Short single-line note",
				},
			},
		}, true, nil
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f.page.Addr = ln.Addr().String()

	probe := `(async () => {
		const wait = (ms) => new Promise((r) => setTimeout(r, ms));
		const until = async (pred, limit) => {
			for (let i = 0; i < limit; i++) {
				if (pred()) return true;
				await wait(250);
			}
			return false;
		};
		await until(() => document.documentElement.classList.contains('js'), 40);
		const dets = () => Array.from(document.querySelectorAll('#live-addressing details.addr-detail'));
		const firstDet = () => dets()[0] || null;
		const detailsCount = dets().length;
		const key = firstDet()?.dataset.disclosure || '';
		const initialOpen = Boolean(firstDet() && firstDet().open);
		const handleEl = document.querySelector('#live-addressing .addr-item:first-child .addr-where');
		const handleRange = document.createRange();
		if (handleEl && handleEl.firstChild) {
			handleRange.selectNodeContents(handleEl.firstChild);
		}
		const handleLines = handleRange.getClientRects().length;
		const pathEl = document.querySelector('#live-addressing .addr-item:nth-child(2) .addr-where');
		const pathWidth = pathEl ? pathEl.getBoundingClientRect().width : 0;
		firstDet()?.querySelector('summary')?.click();
		const openedAfterClick = Boolean(firstDet() && firstDet().open);
		const pre = firstDet()?.querySelector('pre');
		const preHeight = pre ? pre.getBoundingClientRect().height : 0;
		const refreshed = await until(() => document.getElementById('content')?.textContent.includes('step 9 edit_file'), 40);
		const afterDet = document.querySelector('#live-addressing details[data-disclosure="' + key + '"]');
		const stayedOpen = Boolean(afterDet && afterDet.open);
		const preText = afterDet?.querySelector('pre')?.textContent || '';
		const out = document.createElement('pre');
		out.id = 'probe-addr';
		out.textContent = JSON.stringify({detailsCount, key, initialOpen, handleLines, pathWidth, openedAfterClick, preHeight, refreshed, stayedOpen, preText});
		document.body.appendChild(out);
	})()`

	var injected atomic.Bool
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && (r.URL.Path == "/"+testKey+"/record/KW-70" || r.URL.Path == "/"+testKey+"/record/KW-70/left") {
			if injected.CompareAndSwap(false, true) {
				recW := httptest.NewRecorder()
				f.page.ServeHTTP(recW, r)
				for k, v := range recW.Header() {
					if k != "Content-Security-Policy" && k != "Content-Length" {
						w.Header()[k] = v
					}
				}
				w.WriteHeader(recW.Code)
				_, _ = w.Write([]byte(strings.Replace(recW.Body.String(), "</body>", "<script>"+probe+"</script></body>", 1)))
				return
			}
			liveStep.Store(9)
		}
		f.page.ServeHTTP(w, r)
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	keyRE := regexp.MustCompile(`^addr-[0-9a-f]{16}$`)
	for _, sub := range []string{"record/KW-70", "record/KW-70/left"} {
		injected.Store(false)
		liveStep.Store(3)
		dom := dumpDOMBudget(t, browser, "http://"+f.page.Addr+"/"+testKey+"/"+sub, 15000)
		m := regexp.MustCompile(`(?s)<pre id="probe-addr">(.*?)</pre>`).FindStringSubmatch(dom)
		if m == nil {
			t.Fatalf("%s missing addr probe:\n%.1000s", sub, dom)
		}
		var got struct {
			DetailsCount     int     `json:"detailsCount"`
			Key              string  `json:"key"`
			InitialOpen      bool    `json:"initialOpen"`
			HandleLines      int     `json:"handleLines"`
			PathWidth        float64 `json:"pathWidth"`
			OpenedAfterClick bool    `json:"openedAfterClick"`
			PreHeight        float64 `json:"preHeight"`
			Refreshed        bool    `json:"refreshed"`
			StayedOpen       bool    `json:"stayedOpen"`
			PreText          string  `json:"preText"`
		}
		if err := json.Unmarshal([]byte(m[1]), &got); err != nil {
			t.Fatalf("%s unmarshal addr probe %q: %v", sub, m[1], err)
		}
		if got.DetailsCount != 1 || !keyRE.MatchString(got.Key) || got.InitialOpen || got.HandleLines != 1 || got.PathWidth <= 50 || !got.OpenedAfterClick || got.PreHeight <= 10 || !got.Refreshed || !got.StayedOpen || !strings.Contains(got.PreText, "1. Fix wrapping") || !strings.Contains(got.PreText, "2. Add dropdown") {
			t.Fatalf("%s unexpected addressing browser probe: %+v", sub, got)
		}
	}
}

func TestAddressingLayoutFitsSplitColumnWithoutOverflowInBrowser(t *testing.T) {
	browser := requireChrome(t)
	f := newFixture()
	rec := record("KW-71", store.Fixing, "Narrow split addressing layout", "resolving PR feedback")
	rec.PR = 71
	for i := 1; i <= 20; i++ {
		rec.History = append(rec.History, store.Event{
			At:   now.Add(-time.Duration(i) * time.Minute),
			From: store.Queued,
			To:   store.Fixing,
			Why:  fmt.Sprintf("fix round %d after review comments on narrow column layout", i),
		})
	}
	f.recs = []store.Record{rec}
	f.snap = queue.Snapshot{Claimed: []queue.Entry{{TaskID: "kw-71-r1", Since: now.Add(-2 * time.Minute), Seen: now}}}
	step := 5
	f.page.Progress = func(taskID string) (RunProgress, bool, error) {
		return RunProgress{
			TaskID:         "KW-71-r1",
			Repo:           "agy-sdlc",
			SourceDir:      "out",
			StartedAt:      now.Add(-2 * time.Minute),
			UpdatedAt:      now.Add(-10 * time.Second),
			MaxDuration:    time.Hour,
			Round:          1,
			MaxRounds:      5,
			Stage:          "agent",
			AgentReason:    "resolving PR feedback",
			StepIndex:      &step,
			StepTool:       "edit_file",
			StepBreadcrumb: "step 5 edit_file layout.html",
			Addressing: []task.ProgressItem{
				{
					Kind:    "comment",
					Where:   "jkjamies",
					Summary: "Short handle stays on one line",
				},
				{
					Kind:     "blocking",
					Severity: "major",
					Where:    "internal/orchestrator/orchestrator/published.go:714",
					Summary:  "Ensure the long file path wraps cleanly in the header while the full-width summary stays visible inside the narrow split column without horizontal scrolling.",
				},
				{
					Kind:     "check",
					Severity: "error",
					Where:    "internal/orchestrator/page/templates/very/deep/nested/subpackage/component_handler.go:1284",
					Summary:  "Expandable detail with a very long Go file path",
					Detail:   "line 1: full check output\nline 2: stays inside the disclosure",
				},
			},
		}, true, nil
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f.page.Addr = ln.Addr().String()

	probe := `(() => {
		const snap = (theme) => {
			document.documentElement.dataset.theme = theme;
			const panel = document.getElementById('live-addressing');
			const list = panel ? panel.querySelector('.addr-list') : null;
			const hist = document.querySelector('section[aria-label="History"]');
			const splitLeft = document.querySelector('.split > div');
			if (!panel || !list || !hist || !splitLeft) {
				return null;
			}
			const panelRect = panel.getBoundingClientRect();
			const histRect = hist.getBoundingClientRect();
			const leftRect = splitLeft.getBoundingClientRect();
			const handleEl = list.querySelector('.addr-item:first-child .addr-where');
			const handleRange = document.createRange();
			if (handleEl && handleEl.firstChild) {
				handleRange.selectNodeContents(handleEl.firstChild);
			}
			const items = Array.from(list.querySelectorAll('.addr-item')).map((item) => {
				const head = item.querySelector('.addr-head');
				const where = item.querySelector('.addr-where');
				const body = item.querySelector('.addr-body');
				const det = item.querySelector('details.addr-detail');
				const itemRect = item.getBoundingClientRect();
				const headRect = head ? head.getBoundingClientRect() : null;
				const whereRect = where ? where.getBoundingClientRect() : null;
				const bodyRect = body ? body.getBoundingClientRect() : null;
				const detRect = det ? det.getBoundingClientRect() : null;
				const overflow = item.scrollWidth > item.clientWidth ||
					(head ? head.scrollWidth > head.clientWidth : false) ||
					(where ? where.scrollWidth > where.clientWidth : false) ||
					(body ? body.scrollWidth > body.clientWidth : false);
				return {
					overflow,
					height: itemRect.height,
					whereVisible: Boolean(whereRect && whereRect.left >= panelRect.left && whereRect.right <= panelRect.right && whereRect.width > 40),
					bodyVisible: Boolean(bodyRect && headRect && bodyRect.left >= panelRect.left && bodyRect.right <= panelRect.right && bodyRect.width >= panelRect.width * 0.7 && bodyRect.top >= headRect.bottom),
					detVisible: detRect ? (detRect.left >= panelRect.left && detRect.right <= panelRect.right && detRect.width >= panelRect.width * 0.7) : true,
				};
			});
			const firstItem = list.querySelector('.addr-item');
			const cs = firstItem ? getComputedStyle(firstItem) : getComputedStyle(document.body);
			return {
				bg: cs.backgroundColor,
				fg: cs.color,
				docOverflow: document.documentElement.scrollWidth > document.documentElement.clientWidth,
				panelOverflow: panel.scrollWidth > panel.clientWidth,
				listOverflow: list.scrollWidth > list.clientWidth,
				leftRight: leftRect.right,
				panelRight: panelRect.right,
				histLeft: histRect.left,
				handleLines: handleRange.getClientRects().length,
				items,
			};
		};
		const out = document.createElement('pre');
		out.id = 'probe-split-addr';
		out.textContent = JSON.stringify({dark: snap('dark'), light: snap('light')});
		document.body.appendChild(out);
	})()`

	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/"+testKey+"/record/KW-71" {
			recW := httptest.NewRecorder()
			f.page.ServeHTTP(recW, r)
			for k, v := range recW.Header() {
				if k != "Content-Security-Policy" && k != "Content-Length" {
					w.Header()[k] = v
				}
			}
			w.WriteHeader(recW.Code)
			_, _ = w.Write([]byte(strings.Replace(recW.Body.String(), "</body>", "<script>"+probe+"</script></body>", 1)))
			return
		}
		f.page.ServeHTTP(w, r)
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	dom := dumpDOM(t, browser, "http://"+f.page.Addr+"/"+testKey+"/record/KW-71")
	m := regexp.MustCompile(`(?s)<pre id="probe-split-addr">(.*?)</pre>`).FindStringSubmatch(dom)
	if m == nil {
		t.Fatalf("missing split addr probe:\n%.800s", dom)
	}
	type itemSnap struct {
		Overflow     bool    `json:"overflow"`
		Height       float64 `json:"height"`
		WhereVisible bool    `json:"whereVisible"`
		BodyVisible  bool    `json:"bodyVisible"`
		DetVisible   bool    `json:"detVisible"`
	}
	type themeSnap struct {
		Bg            string     `json:"bg"`
		Fg            string     `json:"fg"`
		DocOverflow   bool       `json:"docOverflow"`
		PanelOverflow bool       `json:"panelOverflow"`
		ListOverflow  bool       `json:"listOverflow"`
		LeftRight     float64    `json:"leftRight"`
		PanelRight    float64    `json:"panelRight"`
		HistLeft      float64    `json:"histLeft"`
		HandleLines   int        `json:"handleLines"`
		Items         []itemSnap `json:"items"`
	}
	var got struct {
		Dark  *themeSnap `json:"dark"`
		Light *themeSnap `json:"light"`
	}
	if err := json.Unmarshal([]byte(m[1]), &got); err != nil {
		t.Fatalf("unmarshal split addr probe %q: %v", m[1], err)
	}
	if got.Dark == nil || got.Light == nil || got.Dark.Bg == got.Light.Bg || got.Dark.Fg == got.Light.Fg {
		t.Fatalf("expected distinct dark/light addressing palettes: %+v", got)
	}
	for name, snap := range map[string]*themeSnap{"dark": got.Dark, "light": got.Light} {
		if snap.DocOverflow || snap.PanelOverflow || snap.ListOverflow {
			t.Errorf("%s horizontal overflow detected: %+v", name, snap)
		}
		if snap.LeftRight > snap.HistLeft || snap.PanelRight > snap.HistLeft {
			t.Errorf("%s addressing panel overflowed into History: %+v", name, snap)
		}
		if snap.HandleLines != 1 || len(snap.Items) != 3 {
			t.Errorf("%s unexpected handleLines/items count: %+v", name, snap)
		}
		for i, item := range snap.Items {
			if item.Overflow || !item.WhereVisible || !item.BodyVisible || !item.DetVisible || item.Height <= 30 || item.Height >= 220 {
				t.Errorf("%s item %d layout broken: %+v", name, i, item)
			}
		}
	}
}
