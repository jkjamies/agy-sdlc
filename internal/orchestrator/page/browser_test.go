package page

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
	"github.com/jkjamies/agy-sdlc/internal/platform/proc"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
)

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

var chromeSem = make(chan struct{}, 2)

func dumpDOM(t *testing.T, browser, target string) string {
	t.Helper()
	return dumpDOMBudget(t, browser, target, 4000)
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
		args = append([]string{"--use-mock-keychain"}, args...)
	case "linux":
		args = append([]string{"--no-sandbox"}, args...)
	}
	select {
	case chromeSem <- struct{}{}:
	case <-t.Context().Done():
		t.Fatalf("chrome %s: %v", target, t.Context().Err())
	}
	defer func() { <-chromeSem }()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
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

func startSPAServer(t *testing.T, f *fixture, wrap func(http.Handler) http.Handler) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f.page.Addr = ln.Addr().String()
	var handler http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Headless Chrome's --virtual-time-budget pauses while an EventSource
		// stays open; returning 204 on /api/events ends EventSource cleanly per
		// the HTML spec without triggering reconnect loops while keeping all
		// JSON API reads/writes live against f.page.
		if strings.HasSuffix(r.URL.Path, "/api/events") {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		f.page.ServeHTTP(w, r)
	})
	if wrap != nil {
		handler = wrap(handler)
	}
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: handler}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() {
		f.page.Close()
		_ = srv.Close()
	})
	return "http://" + f.page.Addr + "/" + testKey + "/"
}

func TestSPABoardActionsThemeAndNavigationInChrome(t *testing.T) {
	browser := requireChrome(t)
	f := newFixture()
	f.page.Identity = func() IdentityMap {
		return IdentityMap{
			RepoAccounts:  map[string]string{"kodalitywasm": "work"},
			AccountOwners: map[string]string{"work": "octocat"},
			RepoFullNames: map[string]string{"kodalitywasm": "octo/kodalitywasm"},
		}
	}
	f.recs = []store.Record{
		{
			ID: "KW-1", State: store.Approval, AskedAt: now.Add(-10 * time.Minute),
			Plan: "1. Build SPA\n2. Ship cleanly", Reason: "Plan awaits approval",
			Ticket:  tickets.Ticket{Source: "jira", Key: "KW-1", Title: "Migrate UI to SPA", Repo: "kodalitywasm", URL: "https://acme.atlassian.net/browse/KW-1"},
			Created: now.Add(-2 * time.Hour), Updated: now.Add(-5 * time.Minute),
		},
		{
			ID: "KW-2", State: store.Published, PR: 77, PRURL: "https://github.com/octo/kodalitywasm/pull/77",
			PRReview: &store.PRReview{Status: store.ReviewStatusReadyToMerge},
			Ticket:   tickets.Ticket{Source: "github", Key: "#77", Title: "Ready PR", Repo: "kodalitywasm"},
			Created:  now.Add(-3 * time.Hour), Updated: now.Add(-15 * time.Minute),
		},
		{
			ID: "KW-3", State: store.Merged, PR: 50, PRURL: "https://github.com/octo/kodalitywasm/pull/50",
			Ticket:  tickets.Ticket{Source: "github", Key: "#50", Title: "Old merged fix", Repo: "kodalitywasm"},
			Runs:    []store.Run{{TaskID: "kw-3", Mode: "implement", Stage: "worker", FinishedAt: now.Add(-24 * time.Hour), Outcome: "done", Rounds: 1, Usage: task.Usage{Input: 1000, Output: 500}}},
			Created: now.Add(-48 * time.Hour), Updated: now.Add(-24 * time.Hour),
		},
	}

	var mu sync.Mutex
	var gotOrigin, gotFetchSite string
	base := startSPAServer(t, f, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/api/actions/pause") {
				mu.Lock()
				gotOrigin = r.Header.Get("Origin")
				gotFetchSite = r.Header.Get("Sec-Fetch-Site")
				mu.Unlock()
			}
			// Serve a same-origin probe script on ?probe=1 to click Pause & Light theme under strict CSP.
			if r.URL.Path == "/"+testKey+"/probe.js" {
				w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
				_, _ = w.Write([]byte(`
window.addEventListener("load", () => {
  const step = () => {
    const pauseBtn = Array.from(document.querySelectorAll("button")).find(b => /Pause/i.test(b.textContent || ""));
    const lightBtn = Array.from(document.querySelectorAll("button")).find(b => b.textContent?.trim() === "Light");
    if (!pauseBtn || pauseBtn.disabled || !lightBtn) { setTimeout(step, 50); return; }
    lightBtn.click();
    pauseBtn.click();
  };
  setTimeout(step, 100);
});
`))
				return
			}
			if r.URL.Query().Get("probe") == "1" {
				rec := newBufferResponseWriter()
				next.ServeHTTP(rec, r)
				for k, vals := range rec.Header() {
					for _, v := range vals {
						w.Header().Add(k, v)
					}
				}
				body := strings.Replace(rec.body.String(), "</body>", `<script src="/`+testKey+`/probe.js"></script></body>`, 1)
				w.WriteHeader(rec.code)
				_, _ = w.Write([]byte(body))
				return
			}
			next.ServeHTTP(w, r)
		})
	})

	dom := dumpDOM(t, browser, base+"?probe=1")
	for _, want := range []string{"KW-1", "Migrate UI to SPA", "octo/kodalitywasm", "@octocat", `data-theme="light"`} {
		if !strings.Contains(dom, want) {
			t.Errorf("Work board DOM missing %q", want)
		}
	}
	mu.Lock()
	origin, fetchSite := gotOrigin, gotFetchSite
	mu.Unlock()
	if origin != "http://"+f.page.Addr || fetchSite != "same-origin" {
		t.Errorf("browser POST /api/actions/pause Origin=%q Sec-Fetch-Site=%q; want http://%s same-origin", origin, fetchSite, f.page.Addr)
	}
	if acted := f.actions(); len(acted) == 0 || acted[0].Kind != ActionPause {
		t.Errorf("browser Pause click acted = %+v; want pause", acted)
	}

	// Archive and Usage routes render real API data.
	archiveDOM := dumpDOM(t, browser, base+"archive")
	if !strings.Contains(archiveDOM, "Old merged fix") {
		t.Errorf("Archive DOM missing merged record")
	}
	usageDOM := dumpDOM(t, browser, base+"usage")
	if !strings.Contains(usageDOM, "Usage") || !strings.Contains(usageDOM, "1,500") {
		t.Errorf("Usage DOM missing token telemetry")
	}
}

func TestSPARecordWorkflowAndStackedAddressingInChrome(t *testing.T) {
	browser := requireChrome(t)
	f := newFixture()
	longPath := "internal/orchestrator/page/very/deep/nested/subpackage/component_handler_implementation.go:1284"
	f.recs = []store.Record{
		{
			ID: "KW-42", State: store.Queued, Plan: "1. Refactor workflow\n2. Verify E2E",
			Ticket:  tickets.Ticket{Source: "jira", Key: "KW-42", Title: "Live workflow record", Repo: "kodalitywasm"},
			Task:    task.Task{ID: "kw-42", Repo: "kodalitywasm"},
			Created: now.Add(-time.Hour), Updated: now.Add(-2 * time.Minute),
		},
	}
	f.snap = queue.Snapshot{Claimed: []queue.Entry{{TaskID: "kw-42", Since: now.Add(-time.Minute)}}}
	f.page.Progress = func(string) (RunProgress, bool, error) {
		return RunProgress{
			TaskID: "kw-42", Mode: "implement", Stage: "checks", Round: 2, MaxRounds: 4,
			StartedAt: now.Add(-time.Minute), UpdatedAt: now, MaxDuration: 20 * time.Minute,
			CheckFixes: 1, MaxCheckFixes: 3, ActiveLog: "checks.log", ActiveTail: "ok ./internal/orchestrator/page",
			Addressing: []task.ProgressItem{
				{Kind: "review", Severity: "major", Where: longPath, Summary: "Ensure zero horizontal overflow on long paths", Detail: "Multiline explanation"},
			},
		}, true, nil
	}
	f.page.Left = func(string) (RunLeft, error) {
		return RunLeft{TaskID: "kw-42", Outcome: "done", Patch: "diff --git a/a.go b/a.go\n@@ -1 +1 @@\n-old\n+new\n"}, nil
	}

	base := startSPAServer(t, f, nil)
	leftDOM := dumpDOM(t, browser, base+"record/KW-42/left")
	for _, want := range []string{
		`data-testid="workflow-diagram"`,
		`data-testid="hydrator-pod"`,
		`data-testid="addressing-list"`,
		longPath,
		"Ensure zero horizontal overflow on long paths",
	} {
		if !strings.Contains(leftDOM, want) {
			t.Errorf("Record /left DOM missing %q", want)
		}
	}

	// #plan deep link opens Overview & Plan tab directly.
	planDOM := dumpDOM(t, browser, base+"record/KW-42#plan")
	if !strings.Contains(planDOM, `data-testid="plan-section"`) || !strings.Contains(planDOM, "1. Refactor workflow") {
		t.Errorf("Record #plan DOM did not open Overview & Plan tab")
	}
}

func TestSPASetupMultiAccountInChrome(t *testing.T) {
	browser := requireChrome(t)
	f := newFixture()
	s := &setupFake{state: SetupState{
		Accounts: []GitHubAccountState{
			{ID: "work-app", AuthMode: "app", Owner: "octo-work", Login: "octo-work", BoundRepos: 1},
			{ID: "personal-pat", AuthMode: "token", Owner: "octo-me", Login: "octo-me", BoundRepos: 0},
		},
		Defaults: GitHubDefaultsState{ReviewBots: "coderabbitai[bot]", MaxRounds: "4", CapLabel: "needs-human"},
		Repos: []RepoState{
			{Name: "api", FullName: "octo-work/api", Account: "work-app", AccountOwner: "octo-work", Base: "main", Tickets: true, Configured: true},
			{Name: "shared-sdk", FullName: "acme-org/shared-sdk", Ambiguous: true, Configured: true},
		},
	}}
	f.withSetup(s, true)

	base := startSPAServer(t, f, nil)
	reposDOM := dumpDOM(t, browser, base+"setup/repos")
	for _, want := range []string{`data-testid="setup-repos-section"`, "octo-work/api", "acme-org/shared-sdk", "Needs account", "Bind to account"} {
		if !strings.Contains(reposDOM, want) {
			t.Errorf("Setup /setup/repos DOM missing %q", want)
		}
	}

	ghDOM := dumpDOM(t, browser, base+"setup/github")
	for _, want := range []string{`data-testid="setup-github-section"`, "work-app", "@octo-work", "personal-pat", "@octo-me", "Global PR defaults"} {
		if !strings.Contains(ghDOM, want) {
			t.Errorf("Setup /setup/github DOM missing %q", want)
		}
	}
}

func TestSPAVerificationTabAndSetupVerifierInChrome(t *testing.T) {
	browser := requireChrome(t)
	f := newFixture()
	rec := store.Record{
		ID: "KW-90", State: store.Published, PR: 90, PRURL: "https://github.com/octo/mobile/pull/90",
		Plan:    "1. Add login screen",
		Ticket:  tickets.Ticket{Source: "github", Key: "#90", Title: "Add login screen", Repo: "mobile"},
		Task:    task.Task{ID: "kw-90", Repo: "mobile"},
		Runs:    []store.Run{{TaskID: "kw-90", Mode: "implement", Stage: "worker", Outcome: "done", VerifySeconds: 12.4}},
		Created: now.Add(-time.Hour), Updated: now.Add(-5 * time.Minute),
		VerificationPlan: &uiverify.Plan{
			Summary: "Verify login happy path",
			Scenarios: []uiverify.Scenario{
				{ID: "login-1", Title: "Sign in", Kind: "happy_path", Steps: []string{"Enter email"}, Expected: []string{"Home visible"}},
			},
		},
		Repro: &store.ReproState{
			Status:      uiverify.ReproStatusReproduced,
			BaseSHA:     "abcdef1234567890",
			Summary:     "Login button froze after tapping Sign in on base branch.",
			StepsTried:  []string{"Open app", "Tap Sign in"},
			FlowPath:    "repro.yaml",
			Screenshots: []string{"screenshots/01-freeze.png"},
			Attempts:    1,
		},
	}
	f.recs = []store.Record{rec}
	f.page.Left = func(string) (RunLeft, error) {
		return RunLeft{
			TaskID:  "kw-90",
			Outcome: "ready_for_pr",
			UIVerification: &uiverify.Result{
				Provider:           "maestro",
				Platform:           "ios",
				Status:             uiverify.StatusPassed,
				Summary:            "Verified login on iOS simulator.",
				ElapsedSeconds:     12.4,
				ReproReplayStatus:  uiverify.ReplayStatusPassed,
				ReproReplaySummary: "Repro flow now passes on the patched build (Red -> Green).",
				Criteria: []uiverify.CriterionVerdict{
					{ID: "login-1", Status: uiverify.StatusPassed, Observed: "Home screen loaded", Deviation: "Used demo account"},
				},
				Artifacts: uiverify.ArtifactManifest{
					Video: "recording.mp4",
					Screenshots: []uiverify.ScreenshotMeta{
						{Path: "screenshots/01-home.png", Label: "Home after sign in", CapturedBy: "verifier"},
					},
				},
			},
		}, nil
	}
	f.withSetup(&setupFake{state: SetupState{
		Verifier: VerifierState{
			MCPServer:         "maestro",
			DefaultMCPServer:  "maestro",
			DefaultTools:      []string{"list_devices", "inspect_screen", "take_screenshot", "run"},
			UsingDefaultTools: true,
			Providers: map[string]VerifierProviderState{
				"maestro": {
					Name:              "maestro",
					Label:             "Maestro (iOS / Android)",
					DefaultMCPServer:  "maestro",
					DefaultTools:      []string{"list_devices", "inspect_screen", "take_screenshot", "run"},
					UsingDefaultTools: true,
				},
				"playwright": {
					Name:              "playwright",
					Label:             "Playwright (Web)",
					DefaultMCPServer:  "playwright",
					DefaultTools:      []string{"browser_navigate", "browser_snapshot", "browser_take_screenshot"},
					UsingDefaultTools: true,
				},
			},
			RecordVideo:         true,
			DefaultMode:         "gate",
			DefaultMaxVideoMB:   64,
			DefaultMaxShotMB:    10,
			DefaultMaxShots:     32,
			DefaultTimeoutLabel: "15m0s",
		},
	}}, true)

	base := startSPAServer(t, f, nil)

	workflowDOM := dumpDOM(t, browser, base+"record/KW-90")
	for _, want := range []string{
		`data-testid="verifier-pod"`,
		`data-testid="verifier-repro-card"`,
		`data-testid="verifier-verify-card"`,
	} {
		if !strings.Contains(workflowDOM, want) {
			t.Errorf("Record Workflow DOM missing %q", want)
		}
	}

	verifyDOM := dumpDOM(t, browser, base+"record/KW-90#verification")
	for _, want := range []string{
		`data-testid="record-verification-tab"`,
		`data-testid="repro-result-card"`,
		`data-testid="verification-repro-replay"`,
		"Bug Reproduction (base branch)",
		"Login button froze after tapping Sign in on base branch.",
		"Repro flow now passes on the patched build (Red -&gt; Green).",
		"Automated agent UI verification",
		"Verified login on iOS simulator.",
		"Used demo account",
		"Verify login happy path",
	} {
		if !strings.Contains(verifyDOM, want) {
			t.Errorf("Record Verification tab DOM missing %q", want)
		}
	}

	setupDOM := dumpDOM(t, browser, base+"setup/verifier")
	for _, want := range []string{
		`data-testid="setup-verifier-section"`,
		`data-testid="verifier-provider-maestro"`,
		`data-testid="verifier-provider-playwright"`,
		"UI Verifier",
		"Maestro (iOS / Android)",
		"Playwright (Web)",
		"browser_navigate",
	} {
		if !strings.Contains(setupDOM, want) {
			t.Errorf("Setup /setup/verifier DOM missing %q", want)
		}
	}
}

type bufferResponseWriter struct {
	header http.Header
	code   int
	body   strings.Builder
}

func newBufferResponseWriter() *bufferResponseWriter {
	return &bufferResponseWriter{header: make(http.Header), code: http.StatusOK}
}

func (b *bufferResponseWriter) Header() http.Header         { return b.header }
func (b *bufferResponseWriter) WriteHeader(statusCode int)  { b.code = statusCode }
func (b *bufferResponseWriter) Write(p []byte) (int, error) { return b.body.Write(p) }
