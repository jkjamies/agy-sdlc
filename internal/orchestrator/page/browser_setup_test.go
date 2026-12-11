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
		if len(s.notifyOn) == 2 {
			return "", fmt.Errorf("refused notifications switch")
		}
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
document.body.dataset.probeBetaDeepOptOutHint = document.querySelector('[data-repo="beta-api"] .repo-deep-hint')?.textContent?.includes("standard diff-focused review") ? "yes" : "no";
const betaCrForm = document.querySelector('[data-repo="beta-api"] form.repo-coderabbit-form');
betaCrForm.querySelector("button.switch").click();
await until(() => !betaCrForm.dataset.busy && document.querySelector('[data-repo="beta-api"] form.repo-coderabbit-form button.switch')?.getAttribute("aria-checked") === "false", "beta-api coderabbit");
document.body.dataset.probeBetaDeepOffTag = document.querySelector('[data-repo="beta-api"] .repo-coderabbit-tag')?.textContent ?? "";
document.body.dataset.probeBetaDeepOffDisabled = document.querySelector('[data-repo="beta-api"] form.repo-coderabbit-deep-form button.switch')?.disabled ? "yes" : "no";
document.body.dataset.probeBetaDeepOffDimmed = document.querySelector('[data-repo="beta-api"] .repo-deep-card')?.classList.contains("is-disabled") ? "yes" : "no";
document.body.dataset.probeBetaLimitsDimmed = document.querySelector('[data-repo="beta-api"] .repo-cr-limits')?.classList.contains("is-dimmed") ? "yes" : "no";
document.body.dataset.probeBetaMinorThresholdEnabled = document.getElementById("repo-minor-threshold-beta-api")?.disabled ? "no" : "yes";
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
document.getElementById("repo-minor-threshold-beta-api").value = "7";
document.getElementById("repo-tab-limits-beta-api").click();
document.getElementById("repo-max-tokens-beta-api").value = "2000000";
document.querySelector('button[form="repo-infer-beta-api"]').click();
await until(() => Boolean(document.querySelector('[data-repo="beta-api"]')?.textContent?.includes("vet: go vet ./...")), "infer beta-api");
document.body.dataset.probeBanner = document.querySelector("main > p.banner")?.textContent ?? "";
document.body.dataset.probeInferTab = document.getElementById("repo-tab-limits-beta-api")?.getAttribute("aria-selected") ?? "";
document.body.dataset.probeInferBase = document.getElementById("repo-base-beta-api")?.value ?? "";
document.body.dataset.probeInferMinorThreshold = document.getElementById("repo-minor-threshold-beta-api")?.value ?? "";
document.body.dataset.probeInferMaxTokens = document.getElementById("repo-max-tokens-beta-api")?.value ?? "";
// 6. A refused Notifications switch (409) reverts the switch and keeps the active panel
const notifySwitch = document.querySelector('section[aria-label="Notifications"] button.switch');
const notifyForm = notifySwitch.closest("form");
notifySwitch.click();
await until(() => !notifyForm.dataset.busy, "refused notifications switch");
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
document.body.dataset.probeRefusedChecked = document.querySelector('section[aria-label="Notifications"] button.switch')?.getAttribute("aria-checked") ?? "";
document.body.dataset.probeRefusedOn = document.querySelector('section[aria-label="Notifications"] button.switch')?.classList.contains("on") ? "yes" : "no";
document.body.dataset.probeRefusedProblem = document.querySelector("main > p.banner.problem")?.textContent ?? "";
document.body.dataset.probeRefusedAlertRole = document.querySelector("main > p.banner.problem")?.getAttribute("role") ?? "";
document.body.dataset.probeRefusedLocalProblem = document.querySelector('section[aria-label="Notifications"] p.async-problem')?.textContent ?? "";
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
		`data-probe-beta-minor-threshold-enabled="yes"`,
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
		`data-probe-infer-minor-threshold="7"`,
		`data-probe-infer-max-tokens="2000000"`,
		`data-probe-beta-open="true"`,
		`data-probe-beta-checks="yes"`,
		`data-probe-banner="Inferred beta-api's toolchain (vet, test)."`,
		`data-probe-sched="false"`,
		`data-probe-notify="true"`,
		`data-probe-jira-email="unsaved@acme.com"`,
		`data-probe-teams-webhook="https://example.powerplatform.com/unsaved"`,
		`data-probe-teams-open="true"`,
		`data-probe-refused-checked="true"`,
		`data-probe-refused-on="yes"`,
		`data-probe-refused-problem="refused notifications switch"`,
		`data-probe-refused-alert-role="alert"`,
		`data-probe-refused-local-problem="refused notifications switch"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("live search + smooth toggles + infer probe lacks %s\n%.1200s", want, out)
		}
	}
	if !slices.Equal(stars, []string{"beta-api+", "gamma-api-"}) || !slices.Equal(tix, []string{"beta-api+"}) || !slices.Equal(revs, []string{"beta-api-", "gamma-api-", "gamma-api+"}) || !slices.Equal(deeps, []string{"beta-api-", "gamma-api-"}) || !slices.Equal(vers, []string{"beta-api+"}) {
		t.Errorf("repo switch calls = stars=%v tix=%v revs=%v deeps=%v vers=%v", stars, tix, revs, deeps, vers)
	}
	if !slices.Equal(inf, []string{"beta-api"}) || !slices.Equal(scheds, []string{"kt-to-go-"}) || !slices.Equal(notif, []bool{true, false}) || !slices.Equal(jiraOn, []bool{false}) || !slices.Equal(teamsOn, []bool{false}) {
		t.Errorf("setup action calls = inf=%v scheds=%v notif=%v jiraOn=%v teamsOn=%v", inf, scheds, notif, jiraOn, teamsOn)
	}
}

func TestRepoSettingsDrawerSubmitsAllTabsAndRestoresActiveTabInBrowser(t *testing.T) {
	browser := requireChrome(t)
	f := newFixture()
	s := &setupFake{state: SetupState{
		Repos: []RepoState{{
			Name:           "beta-api",
			CloneURL:       "https://github.com/acme/beta-api.git",
			Base:           "main",
			CustomBase:     true,
			CodeRabbitOff:  true,
			MinorThreshold: "4",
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
		Repo:           "beta-api",
		AccountSet:     true,
		Base:           "develop",
		Model:          "gemini-4-argon",
		MaxCheckFixes:  "4",
		MinorThreshold: "4",
		MaxDuration:    "2h",
		SpendReviews:   "45",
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

func TestMultiAccountManagementRepoDropdownAndAmbiguousBindInBrowser(t *testing.T) {
	browser := requireChrome(t)
	f := newFixture()
	s := &setupFake{state: SetupState{
		Accounts: []GitHubAccountState{
			{ID: "personal-app", AuthMode: "app", Login: "octocat", Owner: "octocat", ClientID: "Iv23liPERS", CommitAuthor: "bot", BoundRepos: 1},
			{ID: "extra-pat", AuthMode: "token", Owner: "extra_user", BoundRepos: 0},
		},
		Defaults: GitHubDefaultsState{MaxRounds: "5", CapLabel: "needs-human", ReviewBots: "coderabbitai[bot]"},
		Repos: []RepoState{
			{Name: "personal-repo", Account: "personal-app", AccountOwner: "octocat", FullName: "octocat/personal-repo", Base: "main", Tickets: true},
			{Name: "work-repo", Account: "work-pat", AccountOwner: "work_emu", FullName: "corp/work-repo", Base: "main", Tickets: true},
			{Name: "shared-lib", FullName: "org/shared-lib", Base: "main", Ambiguous: true},
		},
	}}
	f.withSetup(s, false)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f.page.Addr = ln.Addr().String()
	var mu sync.Mutex
	var starAccountFilter string
	probes := map[string]string{
		"add": `
document.querySelector('details[data-disclosure="acct-add"]').open = true;
document.getElementById("acct-add-mode").value = "token";
document.getElementById("acct-add-owner").value = "work_emu";
document.getElementById("acct-add-id").value = "work-pat";
document.querySelector('form[action$="/setup/account-add"] button.primary').click();
`,
		"edit": `
document.querySelector('details[data-disclosure="acct-edit-personal-app"]').open = true;
document.getElementById("acct-edit-personal-app-rounds").value = "9";
document.querySelector('details[data-disclosure="acct-edit-personal-app"] button.primary').click();
`,
		"filter": `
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
const sel = document.getElementById("repo-account-filter");
sel.value = "work-pat";
sel.dispatchEvent(new Event("change", { bubbles: true }));
await until(() => document.querySelectorAll("li.repo-item:not([hidden])").length === 1, "filter work-pat");
document.body.dataset.probeWorkVisible = Array.from(document.querySelectorAll("li.repo-item:not([hidden])")).map((el) => el.dataset.repo).join(",");
document.body.dataset.probeWorkAccount = new URLSearchParams(location.search).get("account") ?? "";
const starForm = document.querySelector('[data-repo="work-repo"] form.repo-star-form');
starForm.querySelector("button.star").click();
await until(() => !starForm.dataset.busy && document.querySelector('[data-repo="work-repo"]')?.dataset.starred === "1", "star work-repo");
document.body.dataset.probeAfterStarAccount = new URLSearchParams(location.search).get("account") ?? "";
sel.value = "_needs-account";
sel.dispatchEvent(new Event("change", { bubbles: true }));
await until(() => document.querySelectorAll("li.repo-item:not([hidden])").length === 1 && document.querySelector('li.repo-item:not([hidden])')?.dataset.repo === "shared-lib", "filter needs-account");
document.body.dataset.probeNeedsVisible = Array.from(document.querySelectorAll("li.repo-item:not([hidden])")).map((el) => el.dataset.repo).join(",");
`,
		"infer": `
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
const details = document.querySelector('[data-repo="shared-lib"] details.repo-settings');
details.open = true;
document.getElementById("repo-account-shared-lib").value = "work-pat";
document.querySelector('button[form="repo-infer-shared-lib"]').click();
await until(() => Boolean(document.querySelector("main > p.banner")?.textContent?.includes("Inferred shared-lib")), "infer shared-lib");
document.body.dataset.probeInferSettingsAccount = document.getElementById("repo-account-shared-lib")?.value ?? "";
document.body.dataset.probeInferBannerAccount = document.getElementById("repo-bind-shared-lib")?.value ?? "";
`,
		"bind": `
const sel = document.getElementById("repo-account-filter");
sel.value = "_needs-account";
sel.dispatchEvent(new Event("change", { bubbles: true }));
document.getElementById("repo-bind-shared-lib").value = "work-pat";
document.querySelector('[data-repo="shared-lib"] form.repo-bind-form button.primary').click();
`,
		"remove": `
document.querySelector('details[data-disclosure="acct-rm-extra-pat"]').open = true;
document.getElementById("acct-rm-force-extra-pat").checked = true;
document.getElementById("acct-rm-secrets-extra-pat").checked = true;
document.querySelector('details[data-disclosure="acct-rm-extra-pat"] button.danger').click();
`,
	}
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if probe := r.URL.Query().Get("probe"); probe != "" && r.Method == http.MethodGet {
			probeJS := probes[probe]
			rec := httptest.NewRecorder()
			mu.Lock()
			f.page.ServeHTTP(rec, r)
			mu.Unlock()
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
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/setup/star") {
			_ = r.ParseForm()
			starAccountFilter = r.PostForm.Get("account_filter")
		}
		f.page.ServeHTTP(w, r)
		mu.Unlock()
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	base := "http://" + f.page.Addr + "/" + testKey + "/setup"
	addOut := dumpDOM(t, browser, base+"?probe=add")
	if !strings.Contains(addOut, `data-account-id="work-pat"`) {
		t.Errorf("after Add account, reloaded page lacks work-pat card:\n%.1200s", addOut)
	}
	editOut := dumpDOM(t, browser, base+"?probe=edit")
	if !strings.Contains(editOut, `id="acct-edit-personal-app-rounds" name="max_rounds" type="number" min="1" max="15" value="9"`) {
		t.Errorf("after Edit account, reloaded page lacks updated max_rounds:\n%.1200s", editOut)
	}
	filterOut := dumpDOM(t, browser, base+"?probe=filter")
	if strings.Contains(filterOut, `data-probe-timeout=`) {
		t.Errorf("account dropdown filter probe timed out:\n%.1200s", filterOut)
	}
	for _, want := range []string{
		`data-probe-work-visible="work-repo"`,
		`data-probe-work-account="work-pat"`,
		`data-probe-after-star-account="work-pat"`,
		`data-probe-needs-visible="shared-lib"`,
	} {
		if !strings.Contains(filterOut, want) {
			t.Errorf("account dropdown filter probe lacks %s:\n%.1200s", want, filterOut)
		}
	}
	inferOut := dumpDOM(t, browser, base+"?account="+AccountFilterNeeds+"&probe=infer")
	if strings.Contains(inferOut, `data-probe-timeout=`) {
		t.Errorf("infer account preservation probe timed out:\n%.1200s", inferOut)
	}
	for _, want := range []string{
		`data-probe-infer-settings-account="work-pat"`,
		`data-probe-infer-banner-account=""`,
	} {
		if !strings.Contains(inferOut, want) {
			t.Errorf("infer account preservation probe lacks %s:\n%.1200s", want, inferOut)
		}
	}
	bindOut := dumpDOM(t, browser, base+"?account="+AccountFilterNeeds+"&probe=bind")
	if !strings.Contains(bindOut, "Bound shared-lib to work-pat.") || !strings.Contains(bindOut, "No repositories currently need an account.") {
		t.Errorf("after quick-bind, reloaded page lacks confirmation or preserved needs-account empty state:\n%.1200s", bindOut)
	}
	removeOut := dumpDOM(t, browser, base+"?probe=remove")
	if strings.Contains(removeOut, `data-account-id="extra-pat"`) {
		t.Errorf("after Remove account, extra-pat card still rendered:\n%.1200s", removeOut)
	}
	mu.Lock()
	defer mu.Unlock()
	if starAccountFilter != "work-pat" {
		t.Errorf("star POST account_filter = %q, want work-pat", starAccountFilter)
	}
	if len(s.accountAdds) != 1 || s.accountAdds[0].ID != "work-pat" || len(s.accountEdits) != 1 || s.accountEdits[0].MaxRounds != "9" {
		t.Errorf("account add/edit calls = adds=%+v edits=%+v", s.accountAdds, s.accountEdits)
	}
	if !slices.Equal(s.repoBindings, []string{"shared-lib=work-pat"}) {
		t.Errorf("repoBindings = %v, want [shared-lib=work-pat]", s.repoBindings)
	}
	if !slices.Equal(s.accountRemoves, []string{"extra-pat+force+secrets"}) {
		t.Errorf("accountRemoves = %v, want [extra-pat+force+secrets]", s.accountRemoves)
	}
}
