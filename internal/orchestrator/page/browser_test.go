package page

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"slices"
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
	args := []string{"--headless=new", "--disable-gpu", "--no-first-run", "--no-default-browser-check",
		"--window-size=1280,900", "--user-data-dir=" + t.TempDir(), fmt.Sprintf("--virtual-time-budget=%d", budgetMs), "--dump-dom", target}
	if runtime.GOOS == "linux" {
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
		GitHub: GitHubState{Login: "jkjamies", Owner: "jkjamies", ClientID: "Iv23li", CommitAuthor: "bot"},
		Jira:   JiraState{Site: "https://acme.atlassian.net", Email: "me@acme.com", Projects: "KW", Discovered: []tickets.JiraProject{{Key: "KW", Name: "Kodality Wasm"}}, Manual: []tickets.JiraProject{{Key: "OPS", Name: "Operations"}}, HasToken: true},
		Repos:  []RepoState{{Name: "kodalitywasm", Base: "main", Checks: []string{"test: go test ./..."}}},
		Agy:    AgyState{Settings: "/h/settings.json", Missing: []string{"write_file(/h/work/)"}},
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
		{"setup", "setup/app", func() bool { return len(s.apps) == 1 }},
		{"setup", "setup/agy", func() bool { return s.agy == 1 }},
		{"setup", "setup/login", func() bool { return s.started == 1 }},
		{"setup", "setup/doctor", func() bool { return s.doctors == 1 }},
		{"setup", "setup/restart", func() bool { return s.restarts == 1 }},
		{"setup", "setup/stop", func() bool { return s.stops == 1 }},
		{"setup/edit?kind=orchestrator", "setup/edit", func() bool { return len(s.edits) == 1 }},
		{"setup/hydrator/mcp", "setup/hydrator/mcp/sync", func() bool { return s.hydratorSync == 1 }},
		{"setup/hydrator/mcp", "setup/hydrator/mcp", func() bool { return len(s.hydratorMCP) == 1 }},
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

func TestLiveRepoSearchViewPillsAndSmoothStarInABrowser(t *testing.T) {
	browser := requireChrome(t)
	f := newFixture()
	s := &setupFake{state: SetupState{
		Jira: JiraState{
			Site:       "https://acme.atlassian.net",
			Email:      "saved@acme.com",
			Projects:   "KW",
			Discovered: []tickets.JiraProject{{Key: "KW", Name: "Kodality Wasm"}},
			HasToken:   true,
		},
		Teams: TeamsState{HasWebhook: true},
		Repos: []RepoState{
			{Name: "alpha", CloneURL: "https://github.com/acme/alpha.git", Tickets: true},
			{Name: "beta-api", CloneURL: "https://github.com/acme/beta-api.git"},
			{Name: "gamma-api", CloneURL: "https://github.com/acme/gamma-api.git", Starred: true},
		},
		Schedules: []ScheduleState{
			{ID: "kt-to-go", Repo: "alpha", Title: "Migrate", Prompt: "Port", Cadence: "daily", At: "09:00", When: "daily at 09:00", PR: true},
		},
	}}
	f.withSetup(s, false)
	f.page.Setup.JiraOn = func(on bool) (string, error) {
		s.jiraOn = append(s.jiraOn, on)
		s.state.Jira.Off = !on
		return "Done.", s.err
	}
	f.page.Setup.TeamsOn = func(on bool) (string, error) {
		s.teamsOn = append(s.teamsOn, on)
		s.state.Teams.Off = !on
		return "Done.", s.err
	}
	f.page.Setup.NotifyOn = func(on bool) (string, error) {
		s.notifyOn = append(s.notifyOn, on)
		s.state.Notify = on
		return "Done.", s.err
	}
	f.page.Setup.Infer = func(_ context.Context, repo string) (string, error) {
		s.inferred = append(s.inferred, repo)
		for i := range s.state.Repos {
			if s.state.Repos[i].Name == repo {
				s.state.Repos[i].Checks = []string{"vet: go vet ./...", "test: go test ./..."}
			}
		}
		return "Inferred " + repo + "'s toolchain (vet, test).", s.err
	}
	f.page.Setup.App = func(_ context.Context, form AppForm) (string, error) {
		s.apps = append(s.apps, form)
		return "", fmt.Errorf("refused mode switch")
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f.page.Addr = ln.Addr().String()
	var mu sync.Mutex
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("probe") == "repos" && r.Method == http.MethodGet {
			rec := httptest.NewRecorder()
			f.page.ServeHTTP(rec, r)
			probeJS := `
window.__pageAlive = "yes";
const wait = (ms) => new Promise((res) => setTimeout(res, ms));
const until = async (pred, label) => {
	for (let i = 0; i < 200; i++) {
		if (pred()) {
			return;
		}
		await wait(15);
	}
	document.body.dataset.probeTimeout = label;
};
await until(() => document.documentElement.classList.contains("js"), "js init");
// 1. Switch pill to All without reloading
document.querySelector('[data-repo-view="all"]').click();
await until(() => document.querySelectorAll("li.repo-item:not([hidden])").length === 3, "all view");
// 2. Type "api" into search input: debounced at first, then filters after settling
const input = document.getElementById("repo-q");
input.value = "api";
input.dispatchEvent(new Event("input", { bubbles: true }));
document.body.dataset.probeBeforeDebounce = String(document.querySelectorAll("li.repo-item:not([hidden])").length);
await until(() => document.querySelectorAll("li.repo-item:not([hidden])").length === 2, "debounced search");
// 3. Focus and click star on beta-api (keeps focus, stars it, and moves it above unstarred repos) and unstar gamma-api
const betaStarForm = document.querySelector('[data-repo="beta-api"] form.repo-star-form');
const betaStarBtn = betaStarForm.querySelector("button.star");
betaStarBtn.focus();
betaStarBtn.click();
document.body.dataset.probeStarFocused = document.activeElement === betaStarBtn ? "yes" : "no";
await until(() => !betaStarForm.dataset.busy && document.querySelector('[data-repo="beta-api"]')?.dataset.starred === "1", "star beta-api");
const gammaStarForm = document.querySelector('[data-repo="gamma-api"] form.repo-star-form');
gammaStarForm.querySelector("button.star").click();
await until(() => !gammaStarForm.dataset.busy && document.querySelector('[data-repo="gamma-api"]')?.dataset.starred === "0", "unstar gamma-api");
// 4. Toggle GitHub issues and CodeRabbit on beta-api, schedule-on, and Notifications without reloading
const betaTicketsForm = document.querySelector('[data-repo="beta-api"] form.repo-tickets-form');
betaTicketsForm.querySelector("button.switch").click();
await until(() => !betaTicketsForm.dataset.busy && document.querySelector('[data-repo="beta-api"] form.repo-tickets-form button.switch')?.getAttribute("aria-checked") === "true", "beta-api tickets");
const betaCrForm = document.querySelector('[data-repo="beta-api"] form.repo-coderabbit-form');
betaCrForm.querySelector("button.switch").click();
await until(() => !betaCrForm.dataset.busy && document.querySelector('[data-repo="beta-api"] form.repo-coderabbit-form button.switch')?.getAttribute("aria-checked") === "false", "beta-api coderabbit");
const schedForm = document.querySelector('form.schedule-on-form');
schedForm.querySelector("button.switch").click();
await until(() => !schedForm.dataset.busy && document.querySelector('form.schedule-on-form button.switch')?.getAttribute("aria-checked") === "false", "schedule-on");
document.querySelector('section[aria-label="Notifications"] button.switch').click();
await until(() => {
	const btn = document.querySelector('section[aria-label="Notifications"] button.switch');
	const form = btn?.closest("form");
	return Boolean(btn && form && !form.dataset.busy && btn.getAttribute("aria-checked") === "true");
}, "notifications");
// 4b. Unsaved Jira and Teams edits survive panel switch toggles
const jiraEmail = document.getElementById("jira-email");
jiraEmail.value = "unsaved@acme.com";
const teamsDetails = document.querySelector('section[aria-label="Teams"] details.more');
teamsDetails.open = true;
const teamsWebhook = document.getElementById("teams-webhook");
teamsWebhook.value = "https://example.powerplatform.com/unsaved";
document.querySelector('section[aria-label="Jira"] button.switch').click();
await until(() => {
	const btn = document.querySelector('section[aria-label="Jira"] button.switch');
	const form = btn?.closest("form");
	return Boolean(btn && form && !form.dataset.busy && btn.getAttribute("aria-checked") === "false");
}, "jira switch");
document.querySelector('section[aria-label="Teams"] button.switch').click();
await until(() => {
	const btn = document.querySelector('section[aria-label="Teams"] button.switch');
	const form = btn?.closest("form");
	return Boolean(btn && form && !form.dataset.busy && btn.getAttribute("aria-checked") === "false");
}, "teams switch");
// 5. Open beta-api's Its settings and click Infer toolchain without reloading
document.querySelector('[data-repo="beta-api"] details.more').open = true;
document.querySelector('button[form="repo-infer-beta-api"]').click();
await until(() => Boolean(document.querySelector('[data-repo="beta-api"]')?.textContent?.includes("vet: go vet ./...")), "infer beta-api");
document.body.dataset.probeBanner = document.querySelector("main > p.banner")?.textContent ?? "";
// 6. A refused GitHub mode switch (409) reverts the switch and keeps the active panel
const ghSwitch = document.querySelector('section[aria-label="GitHub"] button.switch');
const ghForm = ghSwitch.closest("form");
ghSwitch.click();
await until(() => !ghForm.dataset.busy, "refused github mode switch");
const visible = Array.from(document.querySelectorAll("li.repo-item:not([hidden])")).map((el) => el.dataset.repo);
document.body.dataset.probeAlive = window.__pageAlive ?? "reloaded";
document.body.dataset.probeVisible = visible.join(",");
document.body.dataset.probeStarCount = document.querySelector('[data-repo-view="starred"] .pill-num')?.textContent ?? "";
document.body.dataset.probeBetaStarred = document.querySelector('[data-repo="beta-api"]')?.dataset.starred ?? "";
document.body.dataset.probeGammaStarred = document.querySelector('[data-repo="gamma-api"]')?.dataset.starred ?? "";
document.body.dataset.probeBetaTickets = document.querySelector('[data-repo="beta-api"] form.repo-tickets-form button.switch')?.getAttribute("aria-checked") ?? "";
document.body.dataset.probeBetaCr = document.querySelector('[data-repo="beta-api"] form.repo-coderabbit-form button.switch')?.getAttribute("aria-checked") ?? "";
document.body.dataset.probeBetaOpen = String(document.querySelector('[data-repo="beta-api"] details.more')?.open ?? false);
document.body.dataset.probeBetaChecks = document.querySelector('[data-repo="beta-api"]')?.textContent?.includes("vet: go vet ./...") ? "yes" : "no";
document.body.dataset.probeSched = document.querySelector('form.schedule-on-form button.switch')?.getAttribute("aria-checked") ?? "";
document.body.dataset.probeNotify = document.querySelector('section[aria-label="Notifications"] button.switch')?.getAttribute("aria-checked") ?? "";
document.body.dataset.probeJiraEmail = document.getElementById("jira-email")?.value ?? "";
document.body.dataset.probeTeamsWebhook = document.getElementById("teams-webhook")?.value ?? "";
document.body.dataset.probeTeamsOpen = String(document.querySelector('section[aria-label="Teams"] details.more')?.open ?? false);
document.body.dataset.probeGhChecked = document.querySelector('section[aria-label="GitHub"] button.switch')?.getAttribute("aria-checked") ?? "";
document.body.dataset.probeGhOn = document.querySelector('section[aria-label="GitHub"] button.switch')?.classList.contains("on") ? "yes" : "no";
document.body.dataset.probeGhProblem = document.querySelector("main > p.banner.problem")?.textContent ?? "";
document.body.dataset.probeGhAlertRole = document.querySelector("main > p.banner.problem")?.getAttribute("role") ?? "";
document.body.dataset.probeGhLocalProblem = document.querySelector('section[aria-label="GitHub"] p.async-problem')?.textContent ?? "";
`
			for k, v := range rec.Header() {
				if k == "Content-Length" {
					continue
				}
				if k == "Content-Security-Policy" && len(v) > 0 {
					w.Header().Set(k, strings.Replace(v[0], "script-src "+scriptHash, "script-src "+scriptHash+" "+cspHash(probeJS), 1))
					continue
				}
				w.Header()[k] = v
			}
			w.WriteHeader(rec.Code)
			_, _ = w.Write([]byte(strings.Replace(rec.Body.String(), "</body>", `<script type="module">`+probeJS+`</script></body>`, 1)))
			return
		}
		mu.Lock()
		defer mu.Unlock()
		f.page.ServeHTTP(w, r)
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	probeURL := "http://" + f.page.Addr + "/" + testKey + "/setup?probe=repos"
	out := dumpDOM(t, browser, probeURL)
	mu.Lock()
	stars := append([]string(nil), s.stars...)
	tix := append([]string(nil), s.tickets...)
	revs := append([]string(nil), s.reviews...)
	inf := append([]string(nil), s.inferred...)
	scheds := append([]string(nil), s.scheduleOn...)
	notif := append([]bool(nil), s.notifyOn...)
	jiraOn := append([]bool(nil), s.jiraOn...)
	teamsOn := append([]bool(nil), s.teamsOn...)
	mu.Unlock()
	if strings.Contains(out, `data-probe-timeout=`) || !strings.Contains(out, `data-probe-alive="yes"`) || !strings.Contains(out, `data-probe-before-debounce="3"`) || !strings.Contains(out, `data-probe-star-focused="yes"`) || !strings.Contains(out, `data-probe-visible="beta-api,gamma-api"`) || !strings.Contains(out, `data-probe-star-count="1"`) || !strings.Contains(out, `data-probe-beta-starred="1"`) || !strings.Contains(out, `data-probe-gamma-starred="0"`) || !strings.Contains(out, `data-probe-beta-tickets="true"`) || !strings.Contains(out, `data-probe-beta-cr="false"`) || !strings.Contains(out, `data-probe-beta-open="true"`) || !strings.Contains(out, `data-probe-beta-checks="yes"`) || !strings.Contains(out, `data-probe-banner="Inferred beta-api's toolchain (vet, test)."`) || !strings.Contains(out, `data-probe-sched="false"`) || !strings.Contains(out, `data-probe-notify="true"`) || !strings.Contains(out, `data-probe-jira-email="unsaved@acme.com"`) || !strings.Contains(out, `data-probe-teams-webhook="https://example.powerplatform.com/unsaved"`) || !strings.Contains(out, `data-probe-teams-open="true"`) || !strings.Contains(out, `data-probe-gh-checked="false"`) || !strings.Contains(out, `data-probe-gh-on="no"`) || !strings.Contains(out, `data-probe-gh-problem="refused mode switch"`) || !strings.Contains(out, `data-probe-gh-alert-role="alert"`) || !strings.Contains(out, `data-probe-gh-local-problem="refused mode switch"`) || len(stars) != 2 || stars[0] != "beta-api+" || stars[1] != "gamma-api-" || len(tix) != 1 || tix[0] != "beta-api+" || len(revs) != 1 || revs[0] != "beta-api-" || len(inf) != 1 || inf[0] != "beta-api" || len(scheds) != 1 || scheds[0] != "kt-to-go-" || len(notif) != 1 || !notif[0] || len(jiraOn) != 1 || jiraOn[0] || len(teamsOn) != 1 || teamsOn[0] {
		t.Errorf("live search + smooth toggles + infer probe failed: stars=%v tix=%v revs=%v inf=%v scheds=%v notif=%v jiraOn=%v teamsOn=%v\n%.1200s", stars, tix, revs, inf, scheds, notif, jiraOn, teamsOn, out)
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
			Rounds: 3, Reviews: 2, Why: "the rule feature high repo:kodalitywasm = gemini-3.8-pro-high",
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

func TestLiveProgressPalettesAndGentleRefreshInABrowser(t *testing.T) {
	browser := requireChrome(t)
	f := newFixture()
	liveRec := record("KW-10", store.Queued, "Live budget gauges", "queued")
	liveRec.Runs = []store.Run{{TaskID: "KW-10", FinishedAt: now.Add(-time.Hour), Outcome: "needs_human", Rounds: 1}}
	f.recs = []store.Record{liveRec}
	f.snap = queue.Snapshot{Claimed: []queue.Entry{{TaskID: "kw-10", Since: now.Add(-41 * time.Minute), Seen: now}}}
	step := 264
	f.page.Progress = func(taskID string) (RunProgress, bool, error) {
		return RunProgress{
			TaskID: taskID, Repo: "kodalitywasm", Resume: true, SourceDir: "out.stage",
			StartedAt: now.Add(-41 * time.Minute), UpdatedAt: now.Add(-20 * time.Second),
			MaxDuration: 3 * time.Hour, Round: 2, MaxRounds: 5, ReviewsUsed: 8, MaxReviews: 10,
			CheckFixes: 2, MaxCheckFixes: 4, TotalTokens: 92000, MaxTokens: 100000,
			Stage: "agent", AgentReason: `fixing check "vet"`, StepIndex: &step, StepTool: "edit_file",
			StepBreadcrumb: "step 264 edit_file main.go", ActiveLog: "logs/agent-2.steps.log", ActiveTail: "[+41s] step 264\n",
			Addressing: []task.ProgressItem{
				{Kind: "blocking", Severity: "major", Where: "main.go:42", Summary: "nil check missing"},
				{Kind: "thread", Where: "README.md:7", Summary: "clarify flag"},
			},
			Rounds: []RoundSummary{{N: 1, AgentSeconds: 18, Tokens: 4000, Checks: []LeftCheck{{Name: "vet", OK: true, Took: 3 * time.Second}}, Verdict: "done"}},
		}, true, nil
	}
	f.page.Left = func(taskID string) (RunLeft, error) {
		return RunLeft{
			TaskID: taskID, Outcome: "needs_human",
			Rounds: []RoundSummary{{N: 1, AgentSeconds: 18, Tokens: 4000, Verdict: "prior"}},
		}, nil
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f.page.Addr = ln.Addr().String()

	paletteProbe := `(() => {
		const checkPalette = (theme) => {
			document.documentElement.dataset.theme = theme;
			const bg = getComputedStyle(document.body).backgroundColor;
			const pill = getComputedStyle(document.querySelector('.live-pill, .state.running')).color;
			const meter = document.querySelector('progress.meter').getBoundingClientRect();
			const tbl = document.querySelector('section[aria-label="Live rounds"] table').getBoundingClientRect();
			const addrTbl = document.querySelector('#live-addressing table').getBoundingClientRect();
			return {theme, bg, pill, meterW: meter.width, meterH: meter.height, tblW: tbl.width, addrW: addrTbl.width};
		};
		const res = {dark: checkPalette('dark'), light: checkPalette('light'), live: document.getElementById('content')?.dataset.live};
		const out = document.createElement('pre');
		out.id = 'probe-live';
		out.textContent = JSON.stringify(res);
		document.body.appendChild(out);
	})()`

	refreshPauseProbe := `(() => {
		const input = document.getElementById('adopt-pr');
		input.focus();
		input.value = 'typing-in-progress';
		const pausedWhileTyping = document.activeElement === input;
		input.blur();
		const out = document.createElement('pre');
		out.id = 'probe-refresh';
		out.textContent = JSON.stringify({live: document.getElementById('content')?.dataset.live, pausedWhileTyping, val: input.value});
		document.body.appendChild(out);
	})()`

	probes := map[string]string{"palette": paletteProbe, "pause": refreshPauseProbe}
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
	dom := dumpDOM(t, browser, base+"record/KW-10/left?probe=palette")
	m := regexp.MustCompile(`(?s)<pre id="probe-live">(.*?)</pre>`).FindStringSubmatch(dom)
	if m == nil {
		t.Fatalf("missing palette probe output:\n%.800s", dom)
	}
	type paletteSnap struct {
		Bg     string  `json:"bg"`
		MeterW float64 `json:"meterW"`
		MeterH float64 `json:"meterH"`
		TblW   float64 `json:"tblW"`
		AddrW  float64 `json:"addrW"`
	}
	var got struct {
		Dark  paletteSnap `json:"dark"`
		Light paletteSnap `json:"light"`
		Live  string      `json:"live"`
	}
	if err := json.Unmarshal([]byte(m[1]), &got); err != nil {
		t.Fatalf("unmarshal palette probe %q: %v", m[1], err)
	}
	if got.Live != "1" || got.Dark.Bg == got.Light.Bg || got.Dark.MeterW <= 50 || got.Dark.MeterH <= 2 || got.Dark.TblW <= 200 || got.Dark.AddrW <= 200 || got.Light.MeterW <= 50 || got.Light.AddrW <= 200 {
		t.Errorf("unexpected live palette/layout result: %+v", got)
	}

	rDOM := dumpDOM(t, browser, base+"?probe=pause")
	rm := regexp.MustCompile(`(?s)<pre id="probe-refresh">(.*?)</pre>`).FindStringSubmatch(rDOM)
	if rm == nil || !strings.Contains(rm[1], `"pausedWhileTyping":true`) || !strings.Contains(rm[1], `"live":"1"`) {
		t.Errorf("unexpected refresh pause probe: %s", rDOM)
	}
}

func TestDoneDisclosureWorksInBrowser(t *testing.T) {
	browser := requireChrome(t)
	f := newFixture()
	for i := range maxDone + 2 {
		rec := record(fmt.Sprintf("KW-%d", i+1), store.Merged, fmt.Sprintf("Done %d", i+1), "merged PR")
		rec.Updated = now.Add(time.Duration(i) * time.Minute)
		rec.PR = i + 10
		rec.PRURL = fmt.Sprintf("https://github.com/o/r/pull/%d", i+10)
		f.recs = append(f.recs, rec)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f.page.Addr = ln.Addr().String()
	doneProbe := `(() => {
		const det = document.querySelector('details.done-group');
		const sum = det && det.querySelector('summary.group-head');
		const initiallyOpen = det ? det.open : null;
		if (sum) sum.click();
		const afterOpen = det ? det.open : null;
		const rows = det ? det.querySelectorAll('.rows.compact .row').length : 0;
		const out = document.createElement('pre');
		out.id = 'probe-done';
		out.textContent = JSON.stringify({initiallyOpen, afterOpen, rows});
		document.body.appendChild(out);
	})()`
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("probe") == "done" && r.Method == http.MethodGet {
			recW := httptest.NewRecorder()
			f.page.ServeHTTP(recW, r)
			for k, v := range recW.Header() {
				if k != "Content-Security-Policy" && k != "Content-Length" {
					w.Header()[k] = v
				}
			}
			w.WriteHeader(recW.Code)
			_, _ = w.Write([]byte(strings.Replace(recW.Body.String(), "</body>", "<script>"+doneProbe+"</script></body>", 1)))
			return
		}
		f.page.ServeHTTP(w, r)
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	dom := dumpDOM(t, browser, "http://"+f.page.Addr+"/"+testKey+"/?probe=done")
	m := regexp.MustCompile(`(?s)<pre id="probe-done">(.*?)</pre>`).FindStringSubmatch(dom)
	if m == nil {
		t.Fatalf("missing done probe output:\n%.800s", dom)
	}
	var got struct {
		InitiallyOpen bool `json:"initiallyOpen"`
		AfterOpen     bool `json:"afterOpen"`
		Rows          int  `json:"rows"`
	}
	if err := json.Unmarshal([]byte(m[1]), &got); err != nil {
		t.Fatalf("unmarshal done probe %q: %v", m[1], err)
	}
	if got.InitiallyOpen || !got.AfterOpen || got.Rows != maxDone {
		t.Fatalf("done probe = %+v, want initiallyOpen=false afterOpen=true rows=%d", got, maxDone)
	}
}

func TestDoneDisclosurePersistsAcrossLiveRefreshAndArchiveWorksInBrowser(t *testing.T) {
	browser := requireChrome(t)
	f := newFixture()
	active := record("KW-1", store.Queued, "Live run", "queued")
	f.recs = []store.Record{active}
	f.snap = queue.Snapshot{Claimed: []queue.Entry{{TaskID: "kw-1", Since: now}}}
	for i := range 25 {
		rec := record(fmt.Sprintf("KW-%d", i+10), store.Merged, fmt.Sprintf("Merged %d", i+10), "merged")
		rec.Updated = now.Add(-time.Duration(i) * time.Hour)
		rec.PR = i + 10
		rec.PRURL = fmt.Sprintf("https://github.com/o/r/pull/%d", i+10)
		f.recs = append(f.recs, rec)
	}

	var mu sync.Mutex
	renders := 0
	f.page.Passes = func() Passes {
		mu.Lock()
		renders++
		call := renders
		mu.Unlock()
		p := Passes{Every: 2 * time.Minute, Last: now.Add(-time.Minute), Took: 5 * time.Second}
		if call == 2 {
			p.Errors = []string{"transient jira failure"}
		}
		return p
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f.page.Addr = ln.Addr().String()

	persistProbe := `(async () => {
		const wait = (ms) => new Promise((r) => setTimeout(r, ms));
		const until = async (pred, limit) => {
			for (let i = 0; i < limit; i++) {
				if (pred()) return true;
				await wait(250);
			}
			return false;
		};
		await until(() => document.documentElement.classList.contains('js'), 40);
		const det = () => document.querySelector('details[data-disclosure="done-group"]');
		const sumOf = () => det()?.querySelector('summary.group-head');
		const sum = sumOf();
		if (sum) {
			sum.focus();
			sum.click();
		}
		await until(() => (sessionStorage.getItem('agy-page-scroll') ?? '').includes('done-group'), 40);
		const afterClickOpen = Boolean(det()?.open);
		const rawStored = sessionStorage.getItem('agy-page-scroll') ?? '';
		const sawError = await until(() => Boolean(document.querySelector('details[data-disclosure="pass-errors"]')), 32);
		const openWithError = Boolean(det()?.open);
		const focusedWithError = document.activeElement === sumOf();
		const clearedError = await until(() => !document.querySelector('details[data-disclosure="pass-errors"]'), 32);
		const openAfterErrorClear = Boolean(det()?.open);
		const focusedAfterErrorClear = document.activeElement === sumOf();
		const out = document.createElement('pre');
		out.id = 'probe-persist';
		out.textContent = JSON.stringify({afterClickOpen, sawError, openWithError, focusedWithError, clearedError, openAfterErrorClear, focusedAfterErrorClear, rawStored});
		document.body.appendChild(out);
	})()`

	archiveProbe := `(() => {
		const snap = (theme) => {
			document.documentElement.dataset.theme = theme;
			const bg = getComputedStyle(document.body).backgroundColor;
			const rows = document.querySelectorAll('.rows.compact .row').length;
			const h1 = document.querySelector('h1')?.textContent ?? '';
			return {bg, rows, h1};
		};
		const out = document.createElement('pre');
		out.id = 'probe-archive';
		out.textContent = JSON.stringify({dark: snap('dark'), light: snap('light')});
		document.body.appendChild(out);
	})()`

	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if kind := r.URL.Query().Get("probe"); kind != "" && r.Method == http.MethodGet {
			script := persistProbe
			if kind == "archive" {
				script = archiveProbe
			}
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
	dom := dumpDOMBudget(t, browser, base+"?probe=persist", 15000)
	m := regexp.MustCompile(`(?s)<pre id="probe-persist">(.*?)</pre>`).FindStringSubmatch(dom)
	if m == nil {
		t.Fatalf("missing persist probe output:\n%.1200s", dom)
	}
	var got struct {
		AfterClickOpen         bool   `json:"afterClickOpen"`
		SawError               bool   `json:"sawError"`
		OpenWithError          bool   `json:"openWithError"`
		FocusedWithError       bool   `json:"focusedWithError"`
		ClearedError           bool   `json:"clearedError"`
		OpenAfterErrorClear    bool   `json:"openAfterErrorClear"`
		FocusedAfterErrorClear bool   `json:"focusedAfterErrorClear"`
		RawStored              string `json:"rawStored"`
	}
	if err := json.Unmarshal([]byte(m[1]), &got); err != nil {
		t.Fatalf("unmarshal persist probe %q: %v", m[1], err)
	}
	if !got.AfterClickOpen || !got.SawError || !got.OpenWithError || !got.FocusedWithError || !got.ClearedError || !got.OpenAfterErrorClear || !got.FocusedAfterErrorClear || !strings.Contains(got.RawStored, `"done-group"`) {
		t.Fatalf("disclosure persistence across live refresh failed: %+v", got)
	}

	archDOM := dumpDOM(t, browser, base+"archive?window=all&probe=archive")
	am := regexp.MustCompile(`(?s)<pre id="probe-archive">(.*?)</pre>`).FindStringSubmatch(archDOM)
	if am == nil {
		t.Fatalf("missing archive probe output:\n%.800s", archDOM)
	}
	type archiveSnap struct {
		Bg   string `json:"bg"`
		Rows int    `json:"rows"`
		H1   string `json:"h1"`
	}
	var arch struct {
		Dark  archiveSnap `json:"dark"`
		Light archiveSnap `json:"light"`
	}
	if err := json.Unmarshal([]byte(am[1]), &arch); err != nil {
		t.Fatalf("unmarshal archive probe %q: %v", am[1], err)
	}
	if arch.Dark.Bg == arch.Light.Bg || arch.Dark.Rows != 25 || arch.Dark.H1 != "Archive" {
		t.Fatalf("unexpected archive browser render: %+v", arch)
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
		Reviews:     1,
		ReviewStats: task.ReviewStats{CLIReviews: 1, Major: 1, Accepted: 1},
	}}
	rec.PRReviews = []store.PRReviewEvent{{
		At:    now.Add(-30 * time.Minute),
		Stats: task.ReviewStats{PRReviews: 2, Critical: 1, Nitpick: 1, Rejected: 1, Escalated: 1},
	}}
	rec.Total = store.Total{
		Runs:        1,
		Rounds:      1,
		Reviews:     1,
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

func TestWorkflowDiagramRendersInBothPalettesAndSwapsLiveInBrowser(t *testing.T) {
	browser := requireChrome(t)
	f := newFixture()
	rec := record("KW-90", store.Queued, "Workflow browser check", "running")
	rec.Plan = "1. Build workflow panel"
	rec.Replans = 1
	rec.PR, rec.PRURL = 90, "https://github.com/o/r/pull/90"
	rec.History = []store.Event{
		{To: store.Found},
		{From: store.Found, To: store.Triaged},
		{From: store.Triaged, To: store.Approval},
		{From: store.Approval, To: store.Triaged},
		{From: store.Triaged, To: store.Approval},
		{From: store.Approval, To: store.Queued},
	}
	f.recs = []store.Record{rec}
	f.snap = queue.Snapshot{Claimed: []queue.Entry{{TaskID: "kw-90", Since: now}}}
	f.page.Hydration = func(id string) (HydrationInfo, error) {
		if id != "KW-90" {
			return HydrationInfo{}, nil
		}
		return HydrationInfo{
			HasBundle:     true,
			NativeItems:   3,
			StagedFiles:   2,
			TotalLinks:    2,
			HydratedLinks: 2,
			MCPItems:      2,
			MCPTools:      2,
		}, nil
	}
	var reviewPhase atomic.Bool
	f.page.Progress = func(taskID string) (RunProgress, bool, error) {
		if !strings.EqualFold(taskID, "KW-90") {
			return RunProgress{}, false, nil
		}
		stage := string(task.StageChecks)
		if reviewPhase.Load() {
			stage = string(task.StageReview)
		}
		return RunProgress{
			TaskID:        "KW-90",
			Stage:         stage,
			Round:         2,
			MaxRounds:     6,
			CheckFixes:    2,
			MaxCheckFixes: 5,
			ReviewsUsed:   1,
			MaxReviews:    3,
			CurrentCheck:  "cover",
			CheckIndex:    5,
			CheckTotal:    7,
			RoundChecks:   []LeftCheck{{Name: "vet", OK: true}},
			Rounds:        []RoundSummary{{N: 1, Checks: []LeftCheck{{Name: "cover", OK: false}}}},
		}, true, nil
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f.page.Addr = ln.Addr().String()
	wfProbe := `(() => {
		const snap = (theme) => {
			document.documentElement.dataset.theme = theme;
			const panel = document.querySelector('.wf-panel');
			const active = panel ? panel.querySelector('.wf-stage.wf-active') : null;
			const pill = panel ? panel.querySelector('.wf-pill.wf-c-active') : null;
			const arc = panel ? panel.querySelector('.wf-arc.wf-c-active') : null;
			const scroll = panel ? panel.querySelector('.wf-scroll') : null;
			if (scroll) {
				scroll.style.width = '360px';
			}
			const narrowOverflow = scroll ? scroll.scrollWidth > scroll.clientWidth : false;
			if (scroll) {
				scroll.style.width = '';
			}
			const csActive = active ? getComputedStyle(active) : null;
			const csPill = pill ? getComputedStyle(pill) : null;
			const csArc = arc ? getComputedStyle(arc) : null;
			const grid = panel ? panel.querySelector('.wf-stages-grid') : null;
			const gridRect = grid ? grid.getBoundingClientRect() : null;
			const stageEls = panel ? Array.from(panel.querySelectorAll('.wf-stages-grid .wf-stage')) : [];
			const centersAligned = Boolean(gridRect && gridRect.width > 0 && stageEls.length === 10 && stageEls.every((el, idx) => {
				const r = el.getBoundingClientRect();
				const rel = ((r.left + r.width / 2) - gridRect.left) / gridRect.width;
				return Math.abs(rel - (0.05 + idx * 0.1)) < 0.015;
			}));
			const moduleEls = panel ? Array.from(panel.querySelectorAll('.wf-module')) : [];
			const modules = moduleEls.map(el => {
				const r = el.getBoundingClientRect();
				const idClass = Array.from(el.classList).find(c => c.startsWith('wf-mod-') && c !== 'wf-mod-active' && c !== 'wf-mod-fail') || '';
				return {
					id: idClass.replace('wf-mod-', ''),
					label: el.querySelector('.wf-module-tag')?.textContent || '',
					left: r.left,
					right: r.right,
					active: el.classList.contains('wf-mod-active'),
				};
			});
			const hydEl = panel ? panel.querySelector('.wf-hydrator') : null;
			const trackEl = panel ? panel.querySelector('.wf-track-bottom') : null;
			const triageEl = panel ? panel.querySelector('.wf-mod-triage') : null;
			const hydRect = hydEl ? hydEl.getBoundingClientRect() : null;
			const trackRect = trackEl ? trackEl.getBoundingClientRect() : null;
			const triageRect = triageEl ? triageEl.getBoundingClientRect() : null;
			const bottomPills = trackEl ? Array.from(trackEl.querySelectorAll('.wf-pill')).map(el => el.getBoundingClientRect()) : [];
			const hydOverlapPill = Boolean(hydRect && bottomPills.some(pr =>
				!(pr.right <= hydRect.left || pr.left >= hydRect.right || pr.bottom <= hydRect.top || pr.top >= hydRect.bottom)
			));
			const hydAlignedToPlanner = Boolean(hydRect && triageRect &&
				Math.abs(hydRect.left - triageRect.left) <= 2 &&
				Math.abs(hydRect.right - triageRect.right) <= 2);
			const hydInsideTrack = Boolean(hydRect && trackRect &&
				hydRect.top >= trackRect.top &&
				hydRect.bottom <= trackRect.bottom + 2);
			const hydCards = hydEl ? hydEl.querySelectorAll('.wf-hyd-card').length : 0;
			const nativeRect = hydEl ? hydEl.querySelector('.wf-hyd-native')?.getBoundingClientRect() : null;
			const sepRect = hydEl ? hydEl.querySelector('.wf-hyd-sep')?.getBoundingClientRect() : null;
			const mcpRect = hydEl ? hydEl.querySelector('.wf-hyd-mcp')?.getBoundingClientRect() : null;
			const hydCardOrder = Boolean(nativeRect && sepRect && mcpRect &&
				nativeRect.right <= sepRect.left + 1 &&
				sepRect.right <= mcpRect.left + 1 &&
				Math.abs(nativeRect.width - mcpRect.width) <= 2);
			const hydConns = panel ? panel.querySelectorAll('.wf-conn-call, .wf-conn-return').length : 0;
			const hydBorder = hydEl ? getComputedStyle(hydEl).borderTopColor : '';
			const legendSum = panel ? Array.from(panel.querySelectorAll('.wf-legend-item span:last-child'))
				.reduce((acc, el) => acc + (parseInt(el.textContent, 10) || 0), 0) : 0;
			const kindColor = (k) => {
				const el = panel ? panel.querySelector('.wf-stage.wf-kind-' + k) : null;
				return el ? getComputedStyle(el).borderTopColor : '';
			};
			const links = panel ? Array.from(panel.querySelectorAll('a.wf-stage')).map(a => a.getAttribute('href')) : [];
			const reducedRule = Array.from(document.styleSheets).some(s => {
				try {
					return Array.from(s.cssRules).some(r => r.media && String(r.media.mediaText).includes('prefers-reduced-motion'));
				} catch (_) {
					return false;
				}
			});
			return {
				stages: stageEls.length,
				sandbox: Boolean(panel && panel.querySelector('.wf-sandbox')),
				modules,
				legendCount: panel ? panel.querySelectorAll('.wf-legend-item').length : 0,
				legendSum,
				hydAlignedToPlanner,
				hydInsideTrack,
				hydOverlapPill,
				hydCards,
				hydCardOrder,
				hydConns,
				hydBorder,
				centersAligned,
				current: active ? active.getAttribute('aria-current') : '',
				activeBg: csActive ? csActive.backgroundColor : '',
				activeBorder: csActive ? csActive.borderTopColor : '',
				kindBorders: {
					llm: kindColor('llm'),
					go: kindColor('go'),
					cli: kindColor('cli'),
					human: kindColor('human'),
				},
				pillColor: csPill ? csPill.color : '',
				arcAnim: csArc ? csArc.animationName : '',
				narrowOverflow,
				reducedRule,
				links,
			};
		};
		const main = document.querySelector('main[data-live="1"]');
		const dark = snap('dark');
		const light = snap('light');
		fetch(location.pathname).then(r => r.text()).then(html => {
			const doc = new DOMParser().parseFromString(html, 'text/html');
			const nextMain = doc.querySelector('main[data-live="1"]');
			if (main && nextMain) {
				main.replaceWith(nextMain);
			}
			const afterSwapStep = document.querySelector('.wf-panel [aria-current="step"] .wf-name')?.textContent || '';
			const out = document.createElement('pre');
			out.id = 'probe-wf';
			out.textContent = JSON.stringify({live: Boolean(main), dark, light, afterSwapStep});
			document.body.appendChild(out);
		});
	})()`

	var probed atomic.Bool
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("probe") == "wf" && r.Method == http.MethodGet && probed.CompareAndSwap(false, true) {
			recW := httptest.NewRecorder()
			f.page.ServeHTTP(recW, r)
			for k, v := range recW.Header() {
				if k != "Content-Security-Policy" && k != "Content-Length" {
					w.Header()[k] = v
				}
			}
			w.WriteHeader(recW.Code)
			_, _ = w.Write([]byte(strings.Replace(recW.Body.String(), "</body>", "<script>"+wfProbe+"</script></body>", 1)))
			return
		}
		if r.Method == http.MethodGet && probed.Load() && strings.HasSuffix(r.URL.Path, "/left") {
			reviewPhase.Store(true)
		}
		f.page.ServeHTTP(w, r)
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	dom := dumpDOM(t, browser, "http://"+f.page.Addr+"/"+testKey+"/record/KW-90/left?probe=wf")
	m := regexp.MustCompile(`(?s)<pre id="probe-wf">(.*?)</pre>`).FindStringSubmatch(dom)
	if m == nil {
		t.Fatalf("missing workflow probe:\n%.800s", dom)
	}
	type wfMod struct {
		ID     string  `json:"id"`
		Label  string  `json:"label"`
		Left   float64 `json:"left"`
		Right  float64 `json:"right"`
		Active bool    `json:"active"`
	}
	type wfSnap struct {
		Stages              int               `json:"stages"`
		Sandbox             bool              `json:"sandbox"`
		Modules             []wfMod           `json:"modules"`
		LegendCount         int               `json:"legendCount"`
		LegendSum           int               `json:"legendSum"`
		HydAlignedToPlanner bool              `json:"hydAlignedToPlanner"`
		HydInsideTrack      bool              `json:"hydInsideTrack"`
		HydOverlapPill      bool              `json:"hydOverlapPill"`
		HydCards            int               `json:"hydCards"`
		HydCardOrder        bool              `json:"hydCardOrder"`
		HydConns            int               `json:"hydConns"`
		HydBorder           string            `json:"hydBorder"`
		CentersAligned      bool              `json:"centersAligned"`
		Current             string            `json:"current"`
		ActiveBg            string            `json:"activeBg"`
		ActiveBorder        string            `json:"activeBorder"`
		KindBorders         map[string]string `json:"kindBorders"`
		PillColor           string            `json:"pillColor"`
		ArcAnim             string            `json:"arcAnim"`
		NarrowOverflow      bool              `json:"narrowOverflow"`
		ReducedRule         bool              `json:"reducedRule"`
		Links               []string          `json:"links"`
	}
	var got struct {
		Live          bool   `json:"live"`
		Dark          wfSnap `json:"dark"`
		Light         wfSnap `json:"light"`
		AfterSwapStep string `json:"afterSwapStep"`
	}
	if err := json.Unmarshal([]byte(m[1]), &got); err != nil {
		t.Fatalf("unmarshal wf probe %q: %v", m[1], err)
	}
	if !got.Live || got.Dark.Stages != 10 || got.Dark.Sandbox || got.Dark.Current != "step" || got.Dark.LegendCount != 4 || got.Dark.LegendSum != 12 || !got.Dark.CentersAligned {
		t.Fatalf("unexpected workflow structure probe: %+v", got)
	}
	if !got.Dark.HydAlignedToPlanner || !got.Dark.HydInsideTrack || got.Dark.HydOverlapPill || got.Dark.HydCards != 2 || !got.Dark.HydCardOrder || got.Dark.HydConns != 2 {
		t.Fatalf("unexpected hydrator pod layout probe: %+v", got.Dark)
	}
	if got.Dark.HydBorder == "" || got.Light.HydBorder == "" || got.Dark.HydBorder == got.Light.HydBorder {
		t.Fatalf("hydrator pod border did not adapt across dark/light themes: dark=%q light=%q", got.Dark.HydBorder, got.Light.HydBorder)
	}
	if len(got.Dark.Modules) != 4 {
		t.Fatalf("modules count = %d, want 4: %+v", len(got.Dark.Modules), got.Dark.Modules)
	}
	wantModLabels := []string{"planner", "worker", "validator", "publisher"}
	for i, mod := range got.Dark.Modules {
		if mod.Label != wantModLabels[i] {
			t.Errorf("module[%d].Label = %q, want %q", i, mod.Label, wantModLabels[i])
		}
		if i > 0 && got.Dark.Modules[i-1].Right >= mod.Left {
			t.Errorf("module %s overlaps %s: prev right=%v >= next left=%v", got.Dark.Modules[i-1].ID, mod.ID, got.Dark.Modules[i-1].Right, mod.Left)
		}
		wantActive := mod.ID == "validator"
		if mod.Active != wantActive {
			t.Errorf("module %s active = %v, want %v", mod.ID, mod.Active, wantActive)
		}
	}
	if got.Dark.ActiveBg == got.Light.ActiveBg || got.Dark.PillColor == got.Light.PillColor {
		t.Fatalf("workflow theme colors did not differ between dark and light: %+v", got)
	}
	seenDark := map[string]bool{}
	seenLight := map[string]bool{}
	for _, k := range []string{"llm", "go", "cli", "human"} {
		dc, lc := got.Dark.KindBorders[k], got.Light.KindBorders[k]
		if dc == "" || lc == "" || dc == lc {
			t.Fatalf("invalid/unchanged kind %s border colors dark=%q light=%q", k, dc, lc)
		}
		if seenDark[dc] {
			t.Fatalf("duplicate dark kind border color %q in %+v", dc, got.Dark.KindBorders)
		}
		if seenLight[lc] {
			t.Fatalf("duplicate light kind border color %q in %+v", lc, got.Light.KindBorders)
		}
		seenDark[dc] = true
		seenLight[lc] = true
	}
	if got.Dark.ActiveBorder != got.Dark.KindBorders["go"] {
		t.Errorf("active Checks card border %q clobbered Go kind border %q", got.Dark.ActiveBorder, got.Dark.KindBorders["go"])
	}
	if got.Dark.ArcAnim != "wf-dash" || !got.Dark.NarrowOverflow || !got.Dark.ReducedRule {
		t.Fatalf("unexpected workflow animation/responsive probe: %+v", got)
	}
	if got.AfterSwapStep != "Review" || len(got.Dark.Links) != 5 {
		t.Fatalf("unexpected workflow live swap/links probe: %+v", got)
	}
}

func TestWorkflowDiagramTransitionsFromAgentThroughDoneToPublisherInABrowser(t *testing.T) {
	browser := requireChrome(t)
	f := newFixture()
	rec := record("KW-91", store.Queued, "Live agent to publisher", "running")
	rec.Plan = "1. Implement"
	rec.Task = task.Task{ID: "KW-91", Kind: task.KindNew}
	rec.History = []store.Event{
		{To: store.Found},
		{From: store.Found, To: store.Triaged},
		{From: store.Triaged, To: store.Approval},
		{From: store.Approval, To: store.Queued},
	}
	f.recs = []store.Record{rec}
	f.snap = queue.Snapshot{Claimed: []queue.Entry{{TaskID: "kw-91", Since: now}}}

	var mu sync.Mutex
	phase := 0 // 0: agent live, 1: worker finished in done/, 2: published PR
	f.page.Records = func() ([]store.Record, error) {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(f.recs), nil
	}
	f.page.Queue = func() (queue.Snapshot, error) {
		mu.Lock()
		defer mu.Unlock()
		cp := f.snap
		cp.Pending = slices.Clone(f.snap.Pending)
		cp.Claimed = slices.Clone(f.snap.Claimed)
		cp.Done = slices.Clone(f.snap.Done)
		return cp, nil
	}
	f.page.Progress = func(taskID string) (RunProgress, bool, error) {
		mu.Lock()
		cur := phase
		mu.Unlock()
		if cur != 0 || !strings.EqualFold(taskID, "KW-91") {
			return RunProgress{}, false, nil
		}
		step := 7
		return RunProgress{
			TaskID:    "KW-91",
			Stage:     string(task.StageAgent),
			Round:     1,
			MaxRounds: 4,
			StepIndex: &step,
			StepTool:  "edit_file",
		}, true, nil
	}
	f.page.Left = func(taskID string) (RunLeft, error) {
		if !strings.EqualFold(taskID, "KW-91") {
			return RunLeft{}, fmt.Errorf("unexpected task %s", taskID)
		}
		return RunLeft{
			TaskID:  "KW-91",
			Outcome: string(task.ReadyForPR),
			Summary: "Ready to publish.",
			Checks:  []LeftCheck{{Name: "test", OK: true, Took: 3 * time.Second}},
			Rounds:  []RoundSummary{{N: 1, Checks: []LeftCheck{{Name: "test", OK: true}}, Review: &LeftReview{Clean: true}}},
		}, nil
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f.page.Addr = ln.Addr().String()

	handoffProbe := `(async () => {
		const wait = (ms) => new Promise((r) => setTimeout(r, ms));
		const until = async (pred, limit) => {
			for (let i = 0; i < limit; i++) {
				if (pred()) return true;
				await wait(250);
			}
			return false;
		};
		await until(() => document.documentElement.classList.contains('js'), 40);
		const agentLink = () => document.querySelector('a.wf-stage.wf-col-agent');
		agentLink()?.focus();
		const initialStep = document.querySelector('.wf-panel [aria-current="step"] .wf-name')?.textContent ?? '';
		const sawPublishing = await until(() => {
			const cap = document.querySelector('.wf-stage.wf-col-open_pr .wf-cap')?.textContent ?? '';
			const pubMod = document.querySelector('.wf-module.wf-mod-publisher');
			return cap === 'publishing' && Boolean(pubMod?.classList.contains('wf-mod-active'));
		}, 40);
		const focusKeptDuringDone = document.activeElement === agentLink();
		const liveDuringDone = document.getElementById('content')?.dataset.live === '1';
		const sawPublished = await until(() => {
			const cap = document.querySelector('.wf-stage.wf-col-open_pr .wf-cap')?.textContent ?? '';
			return cap === '#91 · open';
		}, 40);
		const focusKeptAtPublish = document.activeElement === agentLink();
		const idleAtPublish = document.getElementById('content')?.dataset.idleRefresh === '1' && !document.getElementById('content')?.dataset.live;
		const out = document.createElement('pre');
		out.id = 'probe-handoff';
		out.textContent = JSON.stringify({initialStep, sawPublishing, focusKeptDuringDone, liveDuringDone, sawPublished, focusKeptAtPublish, idleAtPublish});
		document.body.appendChild(out);
	})()`

	var injected atomic.Bool
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/left") {
			if injected.CompareAndSwap(false, true) {
				recW := httptest.NewRecorder()
				f.page.ServeHTTP(recW, r)
				for k, v := range recW.Header() {
					if k != "Content-Security-Policy" && k != "Content-Length" {
						w.Header()[k] = v
					}
				}
				w.WriteHeader(recW.Code)
				_, _ = w.Write([]byte(strings.Replace(recW.Body.String(), "</body>", "<script>"+handoffProbe+"</script></body>", 1)))
				return
			}
			mu.Lock()
			phase++
			switch phase {
			case 1:
				f.snap = queue.Snapshot{Done: []queue.Entry{{TaskID: "kw-91", Since: now}}}
			case 2:
				pubRec := rec
				pubRec.State = store.Published
				pubRec.PR, pubRec.PRURL = 91, "https://github.com/o/r/pull/91"
				pubRec.Reason = "pushed abc1234"
				pubRec.Runs = []store.Run{{TaskID: "KW-91", Stage: "run", FinishedAt: now, Outcome: string(task.ReadyForPR), Rounds: 1, Reviews: 1}}
				f.recs = []store.Record{pubRec}
				f.snap = queue.Snapshot{}
			}
			mu.Unlock()
		}
		f.page.ServeHTTP(w, r)
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	dom := dumpDOMBudget(t, browser, "http://"+f.page.Addr+"/"+testKey+"/record/KW-91/left", 18000)
	m := regexp.MustCompile(`(?s)<pre id="probe-handoff">(.*?)</pre>`).FindStringSubmatch(dom)
	if m == nil {
		t.Fatalf("missing handoff probe:\n%.1000s", dom)
	}
	var got struct {
		InitialStep         string `json:"initialStep"`
		SawPublishing       bool   `json:"sawPublishing"`
		FocusKeptDuringDone bool   `json:"focusKeptDuringDone"`
		LiveDuringDone      bool   `json:"liveDuringDone"`
		SawPublished        bool   `json:"sawPublished"`
		FocusKeptAtPublish  bool   `json:"focusKeptAtPublish"`
		IdleAtPublish       bool   `json:"idleAtPublish"`
	}
	if err := json.Unmarshal([]byte(m[1]), &got); err != nil {
		t.Fatalf("unmarshal handoff probe %q: %v", m[1], err)
	}
	if got.InitialStep != "Agent" || !got.SawPublishing || !got.FocusKeptDuringDone || !got.LiveDuringDone || !got.SawPublished || !got.FocusKeptAtPublish || !got.IdleAtPublish {
		t.Fatalf("workflow live handoff probe failed: %+v", got)
	}
}

func TestLiveAndIdleRefreshContinueAndRestoreFocusOnLinksAndButtonsInABrowser(t *testing.T) {
	browser := requireChrome(t)

	// 1. Live refresh continues when external links or action buttons inside
	// #content hold focus, and restores focus across DOM swaps.
	f := newFixture()
	liveRec := record("KW-95", store.Queued, "Active background task", "initial live reason")
	approvalRec := record("KW-96", store.Approval, "Approval with external ticket", "waiting for approval")
	approvalRec.AskedAt = now
	approvalRec.Plan = "1. Implement fix"
	approvalRec.Ticket.URL = "https://acme.atlassian.net/browse/KW-96"
	f.recs = []store.Record{liveRec, approvalRec}
	f.snap = queue.Snapshot{Claimed: []queue.Entry{{TaskID: "kw-95", Since: now}}}

	var mu sync.Mutex
	liveFetches := 0
	f.page.Records = func() ([]store.Record, error) {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(f.recs), nil
	}
	f.page.Queue = func() (queue.Snapshot, error) {
		mu.Lock()
		defer mu.Unlock()
		cp := f.snap
		cp.Pending = slices.Clone(f.snap.Pending)
		cp.Claimed = slices.Clone(f.snap.Claimed)
		cp.Done = slices.Clone(f.snap.Done)
		return cp, nil
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f.page.Addr = ln.Addr().String()

	liveFocusProbe := `(async () => {
		const wait = (ms) => new Promise((r) => setTimeout(r, ms));
		const until = async (pred, limit) => {
			for (let i = 0; i < limit; i++) {
				if (pred()) return true;
				await wait(250);
			}
			return false;
		};
		await until(() => document.documentElement.classList.contains('js'), 40);
		const ticketHref = 'https://acme.atlassian.net/browse/KW-96';
		const ticketLink = () => document.querySelector('a[href="' + ticketHref + '"]');
		const approveBtn = () => document.querySelector('form[action$="/approve"] button');
		ticketLink()?.focus();
		const sawSecond = await until(() => (document.getElementById('content')?.textContent ?? '').includes('second live reason'), 40);
		const linkFocused = document.activeElement === ticketLink();
		approveBtn()?.focus();
		const sawThird = await until(() => (document.getElementById('content')?.textContent ?? '').includes('third live reason'), 40);
		const btnFocused = document.activeElement === approveBtn();
		const out = document.createElement('pre');
		out.id = 'probe-live-focus';
		out.textContent = JSON.stringify({sawSecond, linkFocused, sawThird, btnFocused});
		document.body.appendChild(out);
	})()`

	var injectedLive atomic.Bool
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/"+testKey+"/" {
			if injectedLive.CompareAndSwap(false, true) {
				recW := httptest.NewRecorder()
				f.page.ServeHTTP(recW, r)
				for k, v := range recW.Header() {
					if k != "Content-Security-Policy" && k != "Content-Length" {
						w.Header()[k] = v
					}
				}
				w.WriteHeader(recW.Code)
				_, _ = w.Write([]byte(strings.Replace(recW.Body.String(), "</body>", "<script>"+liveFocusProbe+"</script></body>", 1)))
				return
			}
			mu.Lock()
			liveFetches++
			switch liveFetches {
			case 1:
				f.recs[0].Reason = "second live reason"
			default:
				f.recs[0].Reason = "third live reason"
			}
			mu.Unlock()
		}
		f.page.ServeHTTP(w, r)
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	dom := dumpDOMBudget(t, browser, "http://"+f.page.Addr+"/"+testKey+"/", 18000)
	m := regexp.MustCompile(`(?s)<pre id="probe-live-focus">(.*?)</pre>`).FindStringSubmatch(dom)
	if m == nil {
		t.Fatalf("missing live focus probe:\n%.1000s", dom)
	}
	var liveGot struct {
		SawSecond   bool `json:"sawSecond"`
		LinkFocused bool `json:"linkFocused"`
		SawThird    bool `json:"sawThird"`
		BtnFocused  bool `json:"btnFocused"`
	}
	if err := json.Unmarshal([]byte(m[1]), &liveGot); err != nil {
		t.Fatalf("unmarshal live focus probe %q: %v", m[1], err)
	}
	if !liveGot.SawSecond || !liveGot.LinkFocused || !liveGot.SawThird || !liveGot.BtnFocused {
		t.Fatalf("live refresh stalled or lost focus on link/button: %+v", liveGot)
	}

	// 2. Idle refresh on /record/<id> runs within 10s even while a Ticket link
	// holds focus, picks up an external approval transition to live mode, keeps
	// focus on the Ticket link, and renders Ticket discussion collapsed below Plan.
	f2 := newFixture()
	idleRec := record("KW-97", store.Approval, "Idle record waiting for approval", "waiting for approval")
	idleRec.AskedAt = now
	idleRec.Plan = "1. Apply fix"
	idleRec.Discussion = []string{"Questions asked:\n1. Format?\n\nOwner's reply:\nJSON."}
	idleRec.Ticket.URL = "https://acme.atlassian.net/browse/KW-97"
	f2.recs = []store.Record{idleRec}

	var mu2 sync.Mutex
	f2.page.Records = func() ([]store.Record, error) {
		mu2.Lock()
		defer mu2.Unlock()
		return slices.Clone(f2.recs), nil
	}
	f2.page.Queue = func() (queue.Snapshot, error) {
		mu2.Lock()
		defer mu2.Unlock()
		cp := f2.snap
		cp.Claimed = slices.Clone(f2.snap.Claimed)
		return cp, nil
	}

	ln2, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f2.page.Addr = ln2.Addr().String()

	idleProbe := `(async () => {
		const wait = (ms) => new Promise((r) => setTimeout(r, ms));
		const until = async (pred, limit) => {
			for (let i = 0; i < limit; i++) {
				if (pred()) return true;
				await wait(250);
			}
			return false;
		};
		await until(() => document.documentElement.classList.contains('js'), 40);
		const planEl = document.getElementById('plan');
		const discDet = document.querySelector('details[data-disclosure="ticket-discussion"]');
		const planAboveDisc = Boolean(planEl && discDet && planEl.getBoundingClientRect().bottom <= discDet.getBoundingClientRect().top + 1);
		const discCollapsed = Boolean(discDet && !discDet.open);
		const initialIdle = document.getElementById('content')?.dataset.idleRefresh === '1' && !document.getElementById('content')?.dataset.live;
		const ticketHref = 'https://acme.atlassian.net/browse/KW-97';
		const ticketLink = () => document.querySelector('a[href="' + ticketHref + '"]');
		ticketLink()?.focus();
		const transitionedLive = await until(() => document.getElementById('content')?.dataset.live === '1', 52);
		const linkFocused = document.activeElement === ticketLink();
		const out = document.createElement('pre');
		out.id = 'probe-idle-focus';
		out.textContent = JSON.stringify({planAboveDisc, discCollapsed, initialIdle, transitionedLive, linkFocused});
		document.body.appendChild(out);
	})()`

	var injectedIdle atomic.Bool
	srv2 := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/"+testKey+"/record/KW-97" {
			if injectedIdle.CompareAndSwap(false, true) {
				recW := httptest.NewRecorder()
				f2.page.ServeHTTP(recW, r)
				for k, v := range recW.Header() {
					if k != "Content-Security-Policy" && k != "Content-Length" {
						w.Header()[k] = v
					}
				}
				w.WriteHeader(recW.Code)
				_, _ = w.Write([]byte(strings.Replace(recW.Body.String(), "</body>", "<script>"+idleProbe+"</script></body>", 1)))
				return
			}
			mu2.Lock()
			nextRec := idleRec
			nextRec.State = store.Queued
			nextRec.Reason = "approved by the owner; handed to the worker"
			f2.recs = []store.Record{nextRec}
			f2.snap = queue.Snapshot{Claimed: []queue.Entry{{TaskID: "kw-97", Since: now}}}
			mu2.Unlock()
		}
		f2.page.ServeHTTP(w, r)
	})}
	go func() { _ = srv2.Serve(ln2) }()
	t.Cleanup(func() { _ = srv2.Close() })

	dom2 := dumpDOMBudget(t, browser, "http://"+f2.page.Addr+"/"+testKey+"/record/KW-97", 15000)
	m2 := regexp.MustCompile(`(?s)<pre id="probe-idle-focus">(.*?)</pre>`).FindStringSubmatch(dom2)
	if m2 == nil {
		t.Fatalf("missing idle focus probe:\n%.1000s", dom2)
	}
	var idleGot struct {
		PlanAboveDisc    bool `json:"planAboveDisc"`
		DiscCollapsed    bool `json:"discCollapsed"`
		InitialIdle      bool `json:"initialIdle"`
		TransitionedLive bool `json:"transitionedLive"`
		LinkFocused      bool `json:"linkFocused"`
	}
	if err := json.Unmarshal([]byte(m2[1]), &idleGot); err != nil {
		t.Fatalf("unmarshal idle focus probe %q: %v", m2[1], err)
	}
	if !idleGot.PlanAboveDisc || !idleGot.DiscCollapsed || !idleGot.InitialIdle || !idleGot.TransitionedLive || !idleGot.LinkFocused {
		t.Fatalf("idle refresh or record discussion layout probe failed: %+v", idleGot)
	}
}

func TestActiveBannerAndPastPassDisclosuresPersistAcrossLiveRefreshInBrowser(t *testing.T) {
	browser := requireChrome(t)
	f := newFixture()
	rec := record("KW-98", store.Queued, "Active banner and pass history", "running")
	rec.Plan = "1. Implement change"
	rec.Task = task.Task{ID: "KW-98", Kind: task.KindNew, Resume: true}
	rec.Runs = []store.Run{
		{Stage: "plan", FinishedAt: now.Add(-20 * time.Minute), Outcome: "planned", Rounds: 1, AgentSeconds: 10},
		{TaskID: "KW-98", Stage: "run", Mode: "implementing", FinishedAt: now.Add(-10 * time.Minute), Outcome: string(task.Failed), Rounds: 1, AgentSeconds: 50},
	}
	f.recs = []store.Record{rec}
	f.snap = queue.Snapshot{Claimed: []queue.Entry{{TaskID: "kw-98", Since: now.Add(-2 * time.Minute)}}}
	var liveStep atomic.Int32
	liveStep.Store(3)
	f.page.Progress = func(string) (RunProgress, bool, error) {
		s := int(liveStep.Load())
		return RunProgress{
			TaskID:         "KW-98",
			Resume:         true,
			Mode:           "continue",
			SourceDir:      "out.stage",
			Stage:          string(task.StageAgent),
			Round:          1,
			MaxRounds:      5,
			StartedAt:      now.Add(-2 * time.Minute),
			UpdatedAt:      now.Add(-5 * time.Second),
			MaxDuration:    30 * time.Minute,
			StepIndex:      &s,
			StepBreadcrumb: fmt.Sprintf("step %d edit_file main.go", s),
			RoundTokens:    900,
			RoundUsage:     task.Usage{Input: 750, Output: 150},
		}, true, nil
	}
	f.page.Left = func(string) (RunLeft, error) {
		return RunLeft{TaskID: "KW-98", Mode: "implementing", Outcome: string(task.Failed), Reason: "stalled"}, nil
	}
	f.page.TaskPasses = func(string) ([]PassLeft, error) {
		return []PassLeft{{
			Seq: 1,
			Left: RunLeft{
				TaskID: "KW-98", Mode: "implementing", FinishedAt: now.Add(-10 * time.Minute),
				Outcome: string(task.Failed), Reason: "test failed", Failed: "test", Tail: "FAIL TestOld",
				Rounds: []RoundSummary{{N: 1, AgentSeconds: 50, Tokens: 1000, Verdict: "check test failed"}},
			},
		}}, nil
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
		const wf = document.querySelector('.wf-panel');
		const banner = document.getElementById('active-pass');
		const passDet = () => document.querySelector('details[data-disclosure="pass-kw-98-1"]');
		const initialCollapsed = Boolean(passDet() && !passDet().open);
		const bannerAbovePass = Boolean(wf && banner && passDet() && wf.getBoundingClientRect().bottom <= banner.getBoundingClientRect().top + 2 && banner.getBoundingClientRect().bottom <= passDet().getBoundingClientRect().top + 2);
		const snapTheme = (theme) => {
			document.documentElement.dataset.theme = theme;
			return getComputedStyle(document.getElementById('active-pass')).backgroundColor;
		};
		const darkBg = snapTheme('dark');
		const lightBg = snapTheme('light');
		passDet().querySelector('summary').click();
		const openedAfterClick = Boolean(passDet() && passDet().open);
		const refreshed = await until(() => document.getElementById('active-pass')?.textContent.includes('step 8 edit_file main.go'), 40);
		const stayedOpen = Boolean(passDet() && passDet().open);
		const bannerText = document.getElementById('active-pass')?.textContent || '';
		const out = document.createElement('pre');
		out.id = 'probe-multipass';
		out.textContent = JSON.stringify({initialCollapsed, bannerAbovePass, darkBg, lightBg, openedAfterClick, refreshed, stayedOpen, bannerText});
		document.body.appendChild(out);
	})()`

	var injected atomic.Bool
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/"+testKey+"/record/KW-98/left" {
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
			liveStep.Store(8)
		}
		f.page.ServeHTTP(w, r)
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	dom := dumpDOMBudget(t, browser, "http://"+f.page.Addr+"/"+testKey+"/record/KW-98/left", 15000)
	m := regexp.MustCompile(`(?s)<pre id="probe-multipass">(.*?)</pre>`).FindStringSubmatch(dom)
	if m == nil {
		t.Fatalf("missing multipass browser probe:\n%.1000s", dom)
	}
	var got struct {
		InitialCollapsed bool   `json:"initialCollapsed"`
		BannerAbovePass  bool   `json:"bannerAbovePass"`
		DarkBg           string `json:"darkBg"`
		LightBg          string `json:"lightBg"`
		OpenedAfterClick bool   `json:"openedAfterClick"`
		Refreshed        bool   `json:"refreshed"`
		StayedOpen       bool   `json:"stayedOpen"`
		BannerText       string `json:"bannerText"`
	}
	if err := json.Unmarshal([]byte(m[1]), &got); err != nil {
		t.Fatalf("unmarshal multipass probe %q: %v", m[1], err)
	}
	if !got.InitialCollapsed || !got.BannerAbovePass || got.DarkBg == got.LightBg || !got.OpenedAfterClick || !got.Refreshed || !got.StayedOpen || !strings.Contains(got.BannerText, "Pass 2 · Round 1") {
		t.Fatalf("multipass browser probe failed: %+v", got)
	}
}

func TestRecordLiveRunsTableUpdatesInABrowser(t *testing.T) {
	browser := requireChrome(t)
	f := newFixture()
	issued := now.Add(-5 * time.Minute)
	rec := record("KW-99", store.Queued, "Live runs table", "handed to the worker")
	rec.Attempts = 1
	rec.Task = task.Task{ID: "KW-99", Kind: task.KindNew, Issued: issued, Budget: task.Budget{Model: "gemini-3.8-pro"}}
	f.recs = []store.Record{rec}
	f.snap = queue.Snapshot{Claimed: []queue.Entry{{TaskID: "kw-99", Since: issued}}}

	var phase atomic.Int32
	f.page.Progress = func(string) (RunProgress, bool, error) {
		switch phase.Load() {
		case 0:
			return RunProgress{
				TaskID:      "KW-99",
				Issued:      issued,
				Mode:        "implementing",
				Model:       task.Model{ID: "gemini-3.8-pro", Label: "Pro"},
				Stage:       string(task.StageAgent),
				Round:       1,
				TotalTokens: 300,
				Usage:       task.Usage{Input: 200, Output: 100},
				UpdatedAt:   now.Add(-20 * time.Second),
			}, true, nil
		case 1:
			return RunProgress{
				TaskID:       "KW-99",
				Issued:       issued,
				Mode:         "implementing",
				Model:        task.Model{ID: "gemini-3.8-pro", Label: "Pro"},
				Stage:        string(task.StageChecks),
				Round:        1,
				TotalTokens:  1200,
				Usage:        task.Usage{Input: 1000, Output: 200},
				AgentSeconds: 18,
				UpdatedAt:    now.Add(-10 * time.Second),
			}, true, nil
		default:
			return RunProgress{
				TaskID:       "KW-99",
				Issued:       issued,
				Mode:         "implementing",
				Model:        task.Model{ID: "gemini-3.8-pro", Label: "Pro"},
				Stage:        string(task.StageReview),
				Round:        2,
				TotalTokens:  2100,
				Usage:        task.Usage{Input: 1700, Output: 400},
				ReviewsUsed:  1,
				AgentSeconds: 32,
				UpdatedAt:    now.Add(-2 * time.Second),
			}, true, nil
		}
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f.page.Addr = ln.Addr().String()

	probe := `(async () => {
		const readSnap = () => {
			const row = document.querySelector('table.runs tbody tr.round-active');
			return {
				hasRow: Boolean(row),
				outcome: row?.querySelector('td.outcome')?.textContent.trim() || '',
				rowText: row?.textContent || '',
				factsText: document.querySelector('dl.facts')?.textContent || '',
			};
		};
		const initial = readSnap();
		const swap = async () => {
			const html = await (await fetch(location.pathname)).text();
			const doc = new DOMParser().parseFromString(html, 'text/html');
			const cur = document.querySelector('main#content');
			const next = doc.querySelector('main#content');
			if (cur && next) {
				cur.replaceWith(next);
			}
			return readSnap();
		};
		const checks = await swap();
		const review = await swap();
		const out = document.createElement('pre');
		out.id = 'probe-live-runs';
		out.textContent = JSON.stringify({initial, checks, review});
		document.body.appendChild(out);
	})()`

	var injected atomic.Bool
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/"+testKey+"/record/KW-99" {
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
			phase.Add(1)
		}
		f.page.ServeHTTP(w, r)
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	dom := dumpDOM(t, browser, "http://"+f.page.Addr+"/"+testKey+"/record/KW-99")
	m := regexp.MustCompile(`(?s)<pre id="probe-live-runs">(.*?)</pre>`).FindStringSubmatch(dom)
	if m == nil {
		t.Fatalf("missing live runs browser probe:\n%.1000s", dom)
	}
	type snap struct {
		HasRow    bool   `json:"hasRow"`
		Outcome   string `json:"outcome"`
		RowText   string `json:"rowText"`
		FactsText string `json:"factsText"`
	}
	var got struct {
		Initial snap `json:"initial"`
		Checks  snap `json:"checks"`
		Review  snap `json:"review"`
	}
	if err := json.Unmarshal([]byte(m[1]), &got); err != nil {
		t.Fatalf("unmarshal live runs probe %q: %v", m[1], err)
	}
	if !got.Initial.HasRow || got.Initial.Outcome != "running (agent)" || !strings.Contains(got.Initial.FactsText, "300 tokens") {
		t.Fatalf("Round 1 agent live overlay mismatch: %+v", got.Initial)
	}
	if !got.Checks.HasRow || got.Checks.Outcome != "running (checks)" || !strings.Contains(got.Checks.FactsText, "1,200 tokens") {
		t.Fatalf("checks live swap mismatch: %+v", got.Checks)
	}
	if !got.Review.HasRow || got.Review.Outcome != "running (review)" || !strings.Contains(got.Review.FactsText, "2,100 tokens") {
		t.Fatalf("review live swap mismatch: %+v", got.Review)
	}
}
