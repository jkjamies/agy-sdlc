package page

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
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
// 4. Open beta-api's Settings drawer, verify tabs + keyboard nav, toggle GitHub issues, CodeRabbit deep/review/verify, live gating on gamma-api, schedule-on, and Notifications without reloading
const betaDetails = document.querySelector('[data-repo="beta-api"] details.repo-settings');
betaDetails.open = true;
document.body.dataset.probeBetaInitSources = document.querySelector('[data-repo="beta-api"] .repo-sources-tag')?.textContent ?? "";
document.body.dataset.probeBetaInitTab = document.getElementById("repo-tab-general-beta-api")?.getAttribute("aria-selected") ?? "";
document.body.dataset.probeBetaInitCrHidden = String(document.getElementById("repo-panel-coderabbit-beta-api")?.hidden ?? false);
const betaIntakeRect = document.querySelector('[data-repo="beta-api"] .repo-intake-row')?.getBoundingClientRect();
document.body.dataset.probeBetaIntakeCompact = betaIntakeRect && betaIntakeRect.height > 0 && betaIntakeRect.height < 160 ? "yes" : String(Math.round(betaIntakeRect?.height ?? 0));
const betaTicketsForm = document.querySelector('[data-repo="beta-api"] form.repo-tickets-form');
betaTicketsForm.querySelector("button.switch").click();
await until(() => !betaTicketsForm.dataset.busy && document.querySelector('[data-repo="beta-api"] form.repo-tickets-form button.switch')?.getAttribute("aria-checked") === "true", "beta-api tickets");
document.body.dataset.probeBetaSourcesOn = document.querySelector('[data-repo="beta-api"] .repo-sources-tag')?.textContent ?? "";
document.body.dataset.probeBetaIntakeOn = document.querySelector('[data-repo="beta-api"] .repo-intake-hint')?.textContent?.includes("Taking GitHub issues") ? "yes" : "no";
const betaCrTab = document.getElementById("repo-tab-coderabbit-beta-api");
betaCrTab.click();
document.body.dataset.probeBetaTabClick = betaCrTab.getAttribute("aria-selected") ?? "";
document.body.dataset.probeBetaGeneralHidden = String(document.getElementById("repo-panel-general-beta-api")?.hidden ?? false);
betaCrTab.focus();
betaCrTab.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowRight", bubbles: true }));
document.body.dataset.probeBetaTabKeyRight = document.activeElement?.id === "repo-tab-limits-beta-api" && document.getElementById("repo-tab-limits-beta-api")?.getAttribute("aria-selected") === "true" ? "yes" : "no";
document.activeElement?.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowLeft", bubbles: true }));
document.body.dataset.probeBetaTabKeyLeft = document.activeElement?.id === "repo-tab-coderabbit-beta-api" ? "yes" : "no";
document.body.dataset.probeBetaCrInitTag = document.querySelector('[data-repo="beta-api"] .repo-coderabbit-tag')?.textContent ?? "";
const betaCrDeepForm = document.querySelector('[data-repo="beta-api"] form.repo-coderabbit-deep-form');
betaCrDeepForm.querySelector("button.switch").click();
await until(() => !betaCrDeepForm.dataset.busy && document.querySelector('[data-repo="beta-api"] form.repo-coderabbit-deep-form button.switch')?.getAttribute("aria-checked") === "false", "beta-api coderabbit deep off");
document.body.dataset.probeBetaDeepOptOutTag = document.querySelector('[data-repo="beta-api"] .repo-coderabbit-tag')?.textContent ?? "";
document.body.dataset.probeBetaDeepOptOutHint = document.querySelector('[data-repo="beta-api"] .repo-deep-hint')?.textContent?.includes("standard diff-focused CLI review") ? "yes" : "no";
const betaCrForm = document.querySelector('[data-repo="beta-api"] form.repo-coderabbit-form');
betaCrForm.querySelector("button.switch").click();
await until(() => !betaCrForm.dataset.busy && document.querySelector('[data-repo="beta-api"] form.repo-coderabbit-form button.switch')?.getAttribute("aria-checked") === "false", "beta-api coderabbit");
document.body.dataset.probeBetaDeepOffTag = document.querySelector('[data-repo="beta-api"] .repo-coderabbit-tag')?.textContent ?? "";
document.body.dataset.probeBetaDeepOffDisabled = document.querySelector('[data-repo="beta-api"] form.repo-coderabbit-deep-form button.switch')?.disabled ? "yes" : "no";
document.body.dataset.probeBetaDeepOffDimmed = document.querySelector('[data-repo="beta-api"] .repo-deep-card')?.classList.contains("is-disabled") ? "yes" : "no";
document.body.dataset.probeBetaLimitsDimmed = document.querySelector('[data-repo="beta-api"] .repo-cr-limits')?.classList.contains("is-dimmed") ? "yes" : "no";
document.body.dataset.probeBetaMaxReviewsEnabled = document.getElementById("repo-max-reviews-beta-api")?.disabled ? "no" : "yes";
document.body.dataset.probeBetaDeepOffHint = document.querySelector('[data-repo="beta-api"] .repo-deep-hint')?.textContent?.includes("Enable Review") ? "yes" : "no";
const betaCrVerifyForm = document.querySelector('[data-repo="beta-api"] form.repo-coderabbit-verify-form');
betaCrVerifyForm.querySelector("button.switch").click();
await until(() => !betaCrVerifyForm.dataset.busy && document.querySelector('[data-repo="beta-api"] form.repo-coderabbit-verify-form button.switch')?.getAttribute("aria-checked") === "true", "beta-api coderabbit verify");
document.body.dataset.probeBetaVerifyOnlyTag = document.querySelector('[data-repo="beta-api"] .repo-coderabbit-tag')?.textContent ?? "";
document.querySelector('[data-repo="gamma-api"] details.repo-settings').open = true;
document.getElementById("repo-tab-coderabbit-gamma-api").click();
const gammaCrDeepForm = document.querySelector('[data-repo="gamma-api"] form.repo-coderabbit-deep-form');
gammaCrDeepForm.querySelector("button.switch").click();
await until(() => !gammaCrDeepForm.dataset.busy && document.querySelector('[data-repo="gamma-api"] form.repo-coderabbit-deep-form button.switch')?.getAttribute("aria-checked") === "false", "gamma-api coderabbit deep off");
const gammaCrForm = document.querySelector('[data-repo="gamma-api"] form.repo-coderabbit-form');
gammaCrForm.querySelector("button.switch").click();
await until(() => !gammaCrForm.dataset.busy && document.querySelector('[data-repo="gamma-api"] form.repo-coderabbit-form button.switch')?.getAttribute("aria-checked") === "false", "gamma-api coderabbit off");
gammaCrForm.querySelector("button.switch").click();
await until(() => !gammaCrForm.dataset.busy && document.querySelector('[data-repo="gamma-api"] form.repo-coderabbit-form button.switch')?.getAttribute("aria-checked") === "true", "gamma-api coderabbit on");
document.body.dataset.probeGammaDeepRestoredTag = document.querySelector('[data-repo="gamma-api"] .repo-coderabbit-tag')?.textContent ?? "";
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
// 4b. Unsaved Jira and Teams edits survive panel switch toggles, and Jira off updates repo Sources pills live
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
document.body.dataset.probeBetaSourcesJiraOff = document.querySelector('[data-repo="beta-api"] .repo-sources-tag')?.textContent ?? "";
document.body.dataset.probeGammaSourcesJiraOff = document.querySelector('[data-repo="gamma-api"] .repo-sources-tag')?.textContent ?? "";
document.body.dataset.probeBetaIntakeJiraOff = document.querySelector('[data-repo="beta-api"] .repo-intake-hint')?.textContent?.includes("Global Jira intake is currently off") ? "yes" : "no";
document.querySelector('section[aria-label="Teams"] button.switch').click();
await until(() => {
	const btn = document.querySelector('section[aria-label="Teams"] button.switch');
	const form = btn?.closest("form");
	return Boolean(btn && form && !form.dataset.busy && btn.getAttribute("aria-checked") === "false");
}, "teams switch");
// 5. Edit fields across all 3 tabs on beta-api, stay on Limits & Spend, and click Infer toolchain without reloading
document.getElementById("repo-base-beta-api").value = "release";
document.getElementById("repo-max-reviews-beta-api").value = "7";
document.getElementById("repo-tab-limits-beta-api").click();
document.getElementById("repo-max-tokens-beta-api").value = "2000000";
document.querySelector('button[form="repo-infer-beta-api"]').click();
await until(() => Boolean(document.querySelector('[data-repo="beta-api"]')?.textContent?.includes("vet: go vet ./...")), "infer beta-api");
document.body.dataset.probeBanner = document.querySelector("main > p.banner")?.textContent ?? "";
document.body.dataset.probeInferTab = document.getElementById("repo-tab-limits-beta-api")?.getAttribute("aria-selected") ?? "";
document.body.dataset.probeInferBase = document.getElementById("repo-base-beta-api")?.value ?? "";
document.body.dataset.probeInferMaxReviews = document.getElementById("repo-max-reviews-beta-api")?.value ?? "";
document.body.dataset.probeInferMaxTokens = document.getElementById("repo-max-tokens-beta-api")?.value ?? "";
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
document.body.dataset.probeBetaOpen = String(document.querySelector('[data-repo="beta-api"] details.repo-settings')?.open ?? false);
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
	if strings.Contains(out, `data-probe-timeout=`) {
		t.Errorf("live search + smooth toggles + infer probe timed out:\n%.1200s", out)
	}
	for _, want := range []string{
		`data-probe-alive="yes"`,
		`data-probe-before-debounce="3"`,
		`data-probe-star-focused="yes"`,
		`data-probe-visible="beta-api,gamma-api"`,
		`data-probe-star-count="1"`,
		`data-probe-beta-starred="1"`,
		`data-probe-gamma-starred="0"`,
		`data-probe-beta-init-sources="Sources: Jira"`,
		`data-probe-beta-init-tab="true"`,
		`data-probe-beta-init-cr-hidden="true"`,
		`data-probe-beta-intake-compact="yes"`,
		`data-probe-beta-tickets="true"`,
		`data-probe-beta-sources-on="Sources: GitHub + Jira"`,
		`data-probe-beta-intake-on="yes"`,
		`data-probe-beta-tab-click="true"`,
		`data-probe-beta-general-hidden="true"`,
		`data-probe-beta-tab-key-right="yes"`,
		`data-probe-beta-tab-key-left="yes"`,
		`data-probe-beta-cr-init-tag="CodeRabbit: Deep"`,
		`data-probe-beta-deep-opt-out-tag="CodeRabbit: Standard"`,
		`data-probe-beta-deep-opt-out-hint="yes"`,
		`data-probe-beta-cr="false"`,
		`data-probe-beta-deep-off-tag="CodeRabbit: Off (drafts)"`,
		`data-probe-beta-deep-off-disabled="yes"`,
		`data-probe-beta-deep-off-dimmed="yes"`,
		`data-probe-beta-limits-dimmed="yes"`,
		`data-probe-beta-max-reviews-enabled="yes"`,
		`data-probe-beta-deep-off-hint="yes"`,
		`data-probe-beta-cr-deep-data="1"`,
		`data-probe-beta-cr-deep-disabled="yes"`,
		`data-probe-beta-verify-only-tag="CodeRabbit: Verify only (drafts)"`,
		`data-probe-gamma-deep-restored-tag="CodeRabbit: Standard"`,
		`data-probe-gamma-deep-restored-disabled="no"`,
		`data-probe-gamma-deep-restored-checked="false"`,
		`data-probe-beta-cr-verify="true"`,
		`data-probe-beta-cr-verify-data="1"`,
		`data-probe-beta-sources-jira-off="Sources: GitHub"`,
		`data-probe-gamma-sources-jira-off="No ticket intake"`,
		`data-probe-beta-intake-jira-off="yes"`,
		`data-probe-infer-tab="true"`,
		`data-probe-infer-base="release"`,
		`data-probe-infer-max-reviews="7"`,
		`data-probe-infer-max-tokens="2000000"`,
		`data-probe-beta-open="true"`,
		`data-probe-beta-checks="yes"`,
		`data-probe-banner="Inferred beta-api's toolchain (vet, test)."`,
		`data-probe-sched="false"`,
		`data-probe-notify="true"`,
		`data-probe-jira-email="unsaved@acme.com"`,
		`data-probe-teams-webhook="https://example.powerplatform.com/unsaved"`,
		`data-probe-teams-open="true"`,
		`data-probe-gh-checked="false"`,
		`data-probe-gh-on="no"`,
		`data-probe-gh-problem="refused mode switch"`,
		`data-probe-gh-alert-role="alert"`,
		`data-probe-gh-local-problem="refused mode switch"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("live search + smooth toggles + infer probe lacks %s\n%.1200s", want, out)
		}
	}
	if !slices.Equal(stars, []string{"beta-api+", "gamma-api-"}) || !slices.Equal(tix, []string{"beta-api+"}) || !slices.Equal(revs, []string{"beta-api-", "gamma-api-", "gamma-api+"}) || !slices.Equal(deeps, []string{"beta-api-", "gamma-api-"}) || !slices.Equal(vers, []string{"beta-api+"}) {
		t.Errorf("repo switch calls = stars=%v tix=%v revs=%v deeps=%v vers=%v", stars, tix, revs, deeps, vers)
	}
	if !slices.Equal(inf, []string{"beta-api"}) || !slices.Equal(scheds, []string{"kt-to-go-"}) || !slices.Equal(notif, []bool{true}) || !slices.Equal(jiraOn, []bool{false}) || !slices.Equal(teamsOn, []bool{false}) {
		t.Errorf("setup action calls = inf=%v scheds=%v notif=%v jiraOn=%v teamsOn=%v", inf, scheds, notif, jiraOn, teamsOn)
	}
}

func TestRepoSettingsDrawerSubmitsAllTabsAndRestoresActiveTabInBrowser(t *testing.T) {
	browser := requireChrome(t)
	f := newFixture()
	s := &setupFake{state: SetupState{
		Repos: []RepoState{{
			Name:          "beta-api",
			CloneURL:      "https://github.com/acme/beta-api.git",
			Base:          "main",
			CustomBase:    true,
			CodeRabbitOff: true,
			MaxReviews:    "9",
		}},
	}}
	f.withSetup(s, false)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f.page.Addr = ln.Addr().String()
	var mu sync.Mutex
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("probe") == "save" && r.Method == http.MethodGet {
			rec := httptest.NewRecorder()
			f.page.ServeHTTP(rec, r)
			probeJS := `
const wait = (ms) => new Promise((res) => setTimeout(res, ms));
for (let i = 0; i < 200; i++) {
	if (document.documentElement.classList.contains("js") && document.getElementById("repo-panel-limits-beta-api")?.hidden) {
		break;
	}
	await wait(15);
}
const details = document.querySelector('[data-repo="beta-api"] details.repo-settings');
details.open = true;
document.getElementById("repo-base-beta-api").value = "develop";
document.getElementById("repo-model-beta-api").value = "gemini-4-argon";
document.getElementById("repo-tab-coderabbit-beta-api").click();
document.getElementById("repo-spend-reviews-beta-api").value = "45";
document.getElementById("repo-tab-limits-beta-api").click();
document.getElementById("repo-check-fixes-beta-api").value = "4";
document.getElementById("repo-max-duration-beta-api").value = "2h";
document.querySelector('button[form="repo-settings-beta-api"]').click();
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

	out := dumpDOM(t, browser, "http://"+f.page.Addr+"/"+testKey+"/setup?probe=save")
	mu.Lock()
	saved := append([]RepoForm(nil), s.repos...)
	mu.Unlock()
	want := RepoForm{
		Repo:          "beta-api",
		Base:          "develop",
		Model:         "gemini-4-argon",
		MaxCheckFixes: "4",
		MaxReviews:    "9",
		MaxDuration:   "2h",
		SpendReviews:  "45",
	}
	if len(saved) != 1 || saved[0] != want {
		t.Fatalf("Save settings across tabs submitted %+v, want [%+v]", saved, want)
	}
	for _, sub := range []string{
		"Saved repo.",
		`data-disclosure="repo-settings-beta-api" open=""`,
		`id="repo-tab-limits-beta-api" aria-selected="true"`,
		`class="repo-tabpanel is-active" role="tabpanel" id="repo-panel-limits-beta-api"`,
	} {
		if !strings.Contains(out, sub) {
			t.Errorf("reloaded setup page after Save settings lacks %q:\n%.1200s", sub, out)
		}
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
