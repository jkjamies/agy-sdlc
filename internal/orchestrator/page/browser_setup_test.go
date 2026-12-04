package page

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
)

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
// 4. Toggle GitHub issues, CodeRabbit deep review, CodeRabbit review, CodeRabbit verify on beta-api, live gating on gamma-api, schedule-on, and Notifications without reloading
const betaTicketsForm = document.querySelector('[data-repo="beta-api"] form.repo-tickets-form');
betaTicketsForm.querySelector("button.switch").click();
await until(() => !betaTicketsForm.dataset.busy && document.querySelector('[data-repo="beta-api"] form.repo-tickets-form button.switch')?.getAttribute("aria-checked") === "true", "beta-api tickets");
document.body.dataset.probeBetaDeepInitTag = document.querySelector('[data-repo="beta-api"] .coderabbit-deep-tag') ? "yes" : "no";
document.querySelector('[data-repo="beta-api"] details.more').open = true;
const betaCrDeepForm = document.querySelector('[data-repo="beta-api"] form.repo-coderabbit-deep-form');
betaCrDeepForm.querySelector("button.switch").click();
await until(() => !betaCrDeepForm.dataset.busy && document.querySelector('[data-repo="beta-api"] form.repo-coderabbit-deep-form button.switch')?.getAttribute("aria-checked") === "false", "beta-api coderabbit deep off");
document.body.dataset.probeBetaDeepOptOutTag = document.querySelector('[data-repo="beta-api"] .coderabbit-deep-tag')?.textContent ?? "";
document.body.dataset.probeBetaDeepOptOutHint = document.querySelector('[data-repo="beta-api"] .repo-deep-hint')?.textContent?.includes("standard diff-focused CLI review") ? "yes" : "no";
const betaCrForm = document.querySelector('[data-repo="beta-api"] form.repo-coderabbit-form');
betaCrForm.querySelector("button.switch").click();
await until(() => !betaCrForm.dataset.busy && document.querySelector('[data-repo="beta-api"] form.repo-coderabbit-form button.switch')?.getAttribute("aria-checked") === "false", "beta-api coderabbit");
document.body.dataset.probeBetaDeepOffTag = document.querySelector('[data-repo="beta-api"] .coderabbit-deep-tag') ? "yes" : "no";
document.body.dataset.probeBetaDeepOffDisabled = document.querySelector('[data-repo="beta-api"] form.repo-coderabbit-deep-form button.switch')?.disabled ? "yes" : "no";
document.body.dataset.probeBetaDeepOffDimmed = document.querySelector('[data-repo="beta-api"] .repo-deep-row')?.classList.contains("is-disabled") ? "yes" : "no";
document.body.dataset.probeBetaDeepOffHint = document.querySelector('[data-repo="beta-api"] .repo-deep-hint')?.textContent?.includes("Enable CodeRabbit review") ? "yes" : "no";
const betaCrVerifyForm = document.querySelector('[data-repo="beta-api"] form.repo-coderabbit-verify-form');
betaCrVerifyForm.querySelector("button.switch").click();
await until(() => !betaCrVerifyForm.dataset.busy && document.querySelector('[data-repo="beta-api"] form.repo-coderabbit-verify-form button.switch')?.getAttribute("aria-checked") === "true", "beta-api coderabbit verify");
document.querySelector('[data-repo="gamma-api"] details.more').open = true;
const gammaCrDeepForm = document.querySelector('[data-repo="gamma-api"] form.repo-coderabbit-deep-form');
gammaCrDeepForm.querySelector("button.switch").click();
await until(() => !gammaCrDeepForm.dataset.busy && document.querySelector('[data-repo="gamma-api"] form.repo-coderabbit-deep-form button.switch')?.getAttribute("aria-checked") === "false", "gamma-api coderabbit deep off");
const gammaCrForm = document.querySelector('[data-repo="gamma-api"] form.repo-coderabbit-form');
gammaCrForm.querySelector("button.switch").click();
await until(() => !gammaCrForm.dataset.busy && document.querySelector('[data-repo="gamma-api"] form.repo-coderabbit-form button.switch')?.getAttribute("aria-checked") === "false", "gamma-api coderabbit off");
gammaCrForm.querySelector("button.switch").click();
await until(() => !gammaCrForm.dataset.busy && document.querySelector('[data-repo="gamma-api"] form.repo-coderabbit-form button.switch')?.getAttribute("aria-checked") === "true", "gamma-api coderabbit on");
document.body.dataset.probeGammaDeepRestoredTag = document.querySelector('[data-repo="gamma-api"] .coderabbit-deep-tag')?.textContent ?? "";
document.body.dataset.probeGammaDeepRestoredDisabled = document.querySelector('[data-repo="gamma-api"] form.repo-coderabbit-deep-form button.switch')?.disabled ? "yes" : "no";
document.body.dataset.probeGammaDeepRestoredChecked = document.querySelector('[data-repo="gamma-api"] form.repo-coderabbit-deep-form button.switch')?.getAttribute("aria-checked") ?? "";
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
document.body.dataset.probeBetaCrDeepData = document.querySelector('[data-repo="beta-api"]')?.dataset.coderabbitDeepOff ?? "";
document.body.dataset.probeBetaCrDeepDisabled = document.querySelector('[data-repo="beta-api"] form.repo-coderabbit-deep-form button.switch')?.disabled ? "yes" : "no";
document.body.dataset.probeBetaCrVerify = document.querySelector('[data-repo="beta-api"] form.repo-coderabbit-verify-form button.switch')?.getAttribute("aria-checked") ?? "";
document.body.dataset.probeBetaCrVerifyData = document.querySelector('[data-repo="beta-api"]')?.dataset.coderabbitVerify ?? "";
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
	deeps := append([]string(nil), s.deeps...)
	vers := append([]string(nil), s.verifies...)
	inf := append([]string(nil), s.inferred...)
	scheds := append([]string(nil), s.scheduleOn...)
	notif := append([]bool(nil), s.notifyOn...)
	jiraOn := append([]bool(nil), s.jiraOn...)
	teamsOn := append([]bool(nil), s.teamsOn...)
	mu.Unlock()
	if strings.Contains(out, `data-probe-timeout=`) || !strings.Contains(out, `data-probe-alive="yes"`) || !strings.Contains(out, `data-probe-before-debounce="3"`) || !strings.Contains(out, `data-probe-star-focused="yes"`) || !strings.Contains(out, `data-probe-visible="beta-api,gamma-api"`) || !strings.Contains(out, `data-probe-star-count="1"`) || !strings.Contains(out, `data-probe-beta-starred="1"`) || !strings.Contains(out, `data-probe-gamma-starred="0"`) || !strings.Contains(out, `data-probe-beta-tickets="true"`) || !strings.Contains(out, `data-probe-beta-deep-init-tag="no"`) || !strings.Contains(out, `data-probe-beta-deep-opt-out-tag="CLI standard review (--deep off)"`) || !strings.Contains(out, `data-probe-beta-deep-opt-out-hint="yes"`) || !strings.Contains(out, `data-probe-beta-cr="false"`) || !strings.Contains(out, `data-probe-beta-deep-off-tag="no"`) || !strings.Contains(out, `data-probe-beta-deep-off-disabled="yes"`) || !strings.Contains(out, `data-probe-beta-deep-off-dimmed="yes"`) || !strings.Contains(out, `data-probe-beta-deep-off-hint="yes"`) || !strings.Contains(out, `data-probe-beta-cr-deep-data="1"`) || !strings.Contains(out, `data-probe-beta-cr-deep-disabled="yes"`) || !strings.Contains(out, `data-probe-gamma-deep-restored-tag="CLI standard review (--deep off)"`) || !strings.Contains(out, `data-probe-gamma-deep-restored-disabled="no"`) || !strings.Contains(out, `data-probe-gamma-deep-restored-checked="false"`) || !strings.Contains(out, `data-probe-beta-cr-verify="true"`) || !strings.Contains(out, `data-probe-beta-cr-verify-data="1"`) || !strings.Contains(out, `data-probe-beta-open="true"`) || !strings.Contains(out, `data-probe-beta-checks="yes"`) || !strings.Contains(out, `data-probe-banner="Inferred beta-api's toolchain (vet, test)."`) || !strings.Contains(out, `data-probe-sched="false"`) || !strings.Contains(out, `data-probe-notify="true"`) || !strings.Contains(out, `data-probe-jira-email="unsaved@acme.com"`) || !strings.Contains(out, `data-probe-teams-webhook="https://example.powerplatform.com/unsaved"`) || !strings.Contains(out, `data-probe-teams-open="true"`) || !strings.Contains(out, `data-probe-gh-checked="false"`) || !strings.Contains(out, `data-probe-gh-on="no"`) || !strings.Contains(out, `data-probe-gh-problem="refused mode switch"`) || !strings.Contains(out, `data-probe-gh-alert-role="alert"`) || !strings.Contains(out, `data-probe-gh-local-problem="refused mode switch"`) || len(stars) != 2 || stars[0] != "beta-api+" || stars[1] != "gamma-api-" || len(tix) != 1 || tix[0] != "beta-api+" || len(revs) != 3 || revs[0] != "beta-api-" || revs[1] != "gamma-api-" || revs[2] != "gamma-api+" || len(deeps) != 2 || deeps[0] != "beta-api-" || deeps[1] != "gamma-api-" || len(vers) != 1 || vers[0] != "beta-api+" || len(inf) != 1 || inf[0] != "beta-api" || len(scheds) != 1 || scheds[0] != "kt-to-go-" || len(notif) != 1 || !notif[0] || len(jiraOn) != 1 || jiraOn[0] || len(teamsOn) != 1 || teamsOn[0] {
		t.Errorf("live search + smooth toggles + infer probe failed: stars=%v tix=%v revs=%v deeps=%v vers=%v inf=%v scheds=%v notif=%v jiraOn=%v teamsOn=%v\n%.1200s", stars, tix, revs, deeps, vers, inf, scheds, notif, jiraOn, teamsOn, out)
	}
}

func TestADKSetupVertexModelPathsAndUnusedAgyPanelInABrowser(t *testing.T) {
	browser := requireChrome(t)
	f := newFixture()
	s := &setupFake{
		state: SetupState{
			GitHub: GitHubState{AuthMode: "app", Owner: "jkjamies", ClientID: "Iv23test", Login: "jkjamies"},
			Agy:    AgyState{Unused: true},
			Agent: AgentModelState{
				Default:         "publishers/google/models/gemini-3.5-flash",
				Builtin:         "gemini-3.1-pro-preview",
				BuiltinPlan:     "gemini-3.1-pro-preview",
				BuiltinHydrator: "gemini-3.5-flash",
			},
		},
		listed: []AgyModel{
			{ID: "gemini-3.5-flash", Label: "Gemini 3.5 Flash"},
			{ID: "publishers/google/models/gemini-3.1-pro-preview", Label: "Gemini 3.1 Pro Preview"},
		},
	}
	f.withSetup(s, false)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f.page.Addr = ln.Addr().String()
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/"+testKey+"/setup" && r.URL.Query().Get("probe") == "adk" {
			rec := httptest.NewRecorder()
			f.page.ServeHTTP(rec, r)
			probeJS := `
const defIn = document.getElementById("agent-default");
const planIn = document.getElementById("agent-plan");
const hydIn = document.getElementById("agent-hydrator");
planIn.value = "publishers/google/models/gemini-3.1-pro-preview";
hydIn.value = "gemini-3.5-flash";
const agyPanel = document.querySelector('section[aria-label="agy\'s rules"]');
document.body.dataset.probeDefValid = String(defIn.checkValidity());
document.body.dataset.probePlanValid = String(planIn.checkValidity());
document.body.dataset.probeHydValid = String(hydIn.checkValidity());
hydIn.value = "bad model!";
document.body.dataset.probeBadInvalid = String(!hydIn.checkValidity());
document.body.dataset.probeAgyUnused = agyPanel?.querySelector(".state")?.textContent?.trim() ?? "";
document.body.dataset.probeAgyBtn = String(Boolean(agyPanel?.querySelector("button")));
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
		f.page.ServeHTTP(w, r)
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	out := dumpDOM(t, browser, "http://"+f.page.Addr+"/"+testKey+"/setup?probe=adk")
	for _, want := range []string{
		`data-probe-def-valid="true"`,
		`data-probe-plan-valid="true"`,
		`data-probe-hyd-valid="true"`,
		`data-probe-bad-invalid="true"`,
		`data-probe-agy-unused="not used"`,
		`data-probe-agy-btn="false"`,
		`Available models`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("ADK setup browser probe missing %q:\n%.1200s", want, out)
		}
	}
	modelsDOM := dumpDOM(t, browser, "http://"+f.page.Addr+"/"+testKey+"/setup/models")
	for _, want := range []string{"Available models", "gemini-3.5-flash", "publishers/google/models/gemini-3.1-pro-preview"} {
		if !strings.Contains(modelsDOM, want) {
			t.Errorf("ADK /setup/models browser DOM missing %q:\n%.1200s", want, modelsDOM)
		}
	}
}
