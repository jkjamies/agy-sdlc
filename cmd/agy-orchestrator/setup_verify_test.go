package main

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/page"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
)

func TestSetupVerifierAndRepoVerifyStateAndErrors(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if code, err := initCmd([]string{"--client-id", "Iv23liTEST", "--owner", "jkjamies"}); code != 0 || err != nil {
		t.Fatalf("init = %d, %v", code, err)
	}
	_, e := newFlags("serve")
	s := &setup{e: e, work: filepath.Join(home, ".agy-sdlc", "work")}

	// Defaults in State() before any config is saved.
	st := s.State()
	if st.Verifier.DefaultMCPServer != uiverify.DefaultMCPServer || !st.Verifier.UsingDefaultTools || st.Verifier.RecordVideo {
		t.Fatalf("default Verifier state = %+v", st.Verifier)
	}
	if st.Agent.BuiltinVerify == "" {
		t.Fatalf("expected non-empty BuiltinVerify default")
	}

	// Save custom global verifier settings.
	msg, err := s.Verifier(page.VerifierForm{
		MCPServer:       "maestro-dev",
		AllowedTools:    "inspect_screen, run\ntake_screenshot",
		RecordVideo:     false,
		DefaultMode:     "advisory",
		MaxVideoMB:      "48",
		MaxScreenshotMB: "8",
		MaxScreenshots:  "20",
		DefaultTimeout:  "10m",
	})
	if err != nil || !strings.Contains(msg, "maestro-dev") {
		t.Fatalf("Verifier() = %q, %v", msg, err)
	}
	st = s.State()
	v := st.Verifier
	if v.MCPServer != "maestro-dev" || v.UsingDefaultTools || v.RecordVideo || v.DefaultMode != "advisory" {
		t.Fatalf("saved Verifier core state = %+v", v)
	}
	if v.MaxVideoMB != "48" || v.MaxScreenshotMB != "8" || v.MaxScreenshots != "20" || v.DefaultTimeout != "10m0s" {
		t.Fatalf("saved Verifier limits = %+v", v)
	}

	// Reset allowed tools to built-in defaults.
	_, err = s.Verifier(page.VerifierForm{
		MCPServer:    "maestro",
		DefaultTools: true,
		RecordVideo:  true,
		DefaultMode:  "gate",
	})
	if err != nil {
		t.Fatalf("Verifier(defaultTools) = %v", err)
	}
	if st := s.State(); !st.Verifier.UsingDefaultTools || st.Verifier.AllowedTools != "" {
		t.Fatalf("reset Verifier state = %+v", st.Verifier)
	}

	// Validation errors on global verifier form.
	for _, bad := range []page.VerifierForm{
		{MaxVideoMB: "999"},
		{MaxScreenshotMB: "0"},
		{MaxScreenshots: "200"},
		{DefaultTimeout: "notaduration"},
		{DefaultMode: "bogus"},
	} {
		if _, err := s.Verifier(bad); err == nil {
			t.Errorf("Verifier(%+v) = nil; want error", bad)
		}
	}

	// RepoVerify validation errors.
	for _, bad := range []page.RepoUIVerifyForm{
		{Repo: ""},
		{Repo: "../escape"},
		{Repo: "mobile", Provider: "maestro", Platform: "ios", AppID: "com.acme.app", RecordVideo: "maybe"},
		{Repo: "mobile", Provider: "maestro", Platform: "ios", AppID: "com.acme.app", MaxVerifyFixes: "NaN"},
		{Repo: "mobile", Provider: "maestro", Platform: "ios", AppID: "com.acme.app", Timeout: "bad"},
		{Repo: "mobile", Provider: "maestro", Platform: "ios"}, // missing app_id
	} {
		if _, err := s.RepoVerify(bad); err == nil {
			t.Errorf("RepoVerify(%+v) = nil; want error", bad)
		}
	}

	// RepoVerify creates/updates repo entry, maps back via fillRepoUIVerifyState, and disables cleanly.
	msg, err = s.RepoVerify(page.RepoUIVerifyForm{
		Repo:             "mobile",
		Provider:         "maestro",
		Platform:         "ios",
		Mode:             "gate",
		AppID:            "com.acme.mobile",
		Device:           "iPhone 16",
		MCPServer:        "maestro-ios",
		Build:            "xcodebuild build\n",
		Install:          "xcrun simctl install booted app.app",
		Start:            "xcrun simctl launch booted com.acme.mobile",
		ReadyCheck:       "echo ok",
		Teardown:         "xcrun simctl terminate booted com.acme.mobile",
		RecordVideo:      "true",
		StrictDeviations: true,
		MaxVerifyFixes:   "1",
		Timeout:          "12m",
		Model:            "gemini-4",
	})
	if err != nil || !strings.Contains(msg, "Saved UI verification") {
		t.Fatalf("RepoVerify(enable) = %q, %v", msg, err)
	}
	c, err := loadConfig(e.orchPath)
	if err != nil || len(c.GitHub) != 1 || c.GitHub[0].UIVerify == nil || !c.GitHub[0].UIVerify.Enabled() || c.GitHub[0].UIVerify.AppID != "com.acme.mobile" {
		t.Fatalf("loadConfig(mobile) = %+v, %v", c.GitHub, err)
	}

	// Check fillRepoUIVerifyState for nil, RecordVideo=false, and RecordVideo=true.
	var r page.RepoState
	fillRepoUIVerifyState(&r, githubRepo{Repo: "mobile"})
	if r.UIVerify.Enabled || r.UIVerify.RecordVideo != "inherit" {
		t.Fatalf("fillRepoUIVerifyState(nil) = %+v", r.UIVerify)
	}
	recFalse := false
	fixes := 2
	fillRepoUIVerifyState(&r, githubRepo{
		Repo: "mobile",
		UIVerify: &repoconfig.UIVerifyConfig{
			Provider:       "maestro",
			Platform:       "android",
			AppID:          "com.acme.droid",
			RecordVideo:    &recFalse,
			MaxVerifyFixes: &fixes,
			Timeout:        repoconfig.Duration(8 * time.Minute),
			Build:          []repoconfig.Command{{"./gradlew", "assembleDebug"}},
		},
	})
	if !r.UIVerify.Enabled || r.UIVerify.RecordVideo != "false" || r.UIVerify.MaxVerifyFixes != "2" || r.UIVerify.Timeout != "8m0s" || r.UIVerify.Build != "./gradlew assembleDebug" {
		t.Fatalf("fillRepoUIVerifyState(false) = %+v", r.UIVerify)
	}
	fillRepoUIVerifyState(&r, c.GitHub[0])
	if !r.UIVerify.Enabled || r.UIVerify.RecordVideo != "true" {
		t.Fatalf("fillRepoUIVerifyState(true) = %+v", r.UIVerify)
	}

	// Update existing repo with RecordVideo="false", preserving allow_run_script and ui_paths
	// that are not exposed in the Setup form, then disable with Off=true.
	err = e.editGitHubRepos(func(list []githubRepo) ([]githubRepo, bool, error) {
		list[0].UIVerify.AllowRunScript = true
		list[0].UIVerify.UIPaths = []string{"ios/", "**/*.swift"}
		return list, true, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.RepoVerify(page.RepoUIVerifyForm{
		Repo:        "mobile",
		Provider:    "maestro",
		Platform:    "ios",
		AppID:       "com.acme.mobile",
		RecordVideo: "false",
	})
	if err != nil {
		t.Fatalf("RepoVerify(update false) = %v", err)
	}
	c, err = loadConfig(e.orchPath)
	if err != nil || len(c.GitHub) != 1 || c.GitHub[0].UIVerify == nil {
		t.Fatalf("loadConfig after update = %+v, %v", c.GitHub, err)
	}
	if !c.GitHub[0].UIVerify.AllowRunScript || !reflect.DeepEqual(c.GitHub[0].UIVerify.UIPaths, []string{"ios/", "**/*.swift"}) {
		t.Fatalf("RepoVerify clobbered AllowRunScript or UIPaths: %+v", c.GitHub[0].UIVerify)
	}
	msg, err = s.RepoVerify(page.RepoUIVerifyForm{Repo: "mobile", Off: true})
	if err != nil || !strings.Contains(msg, "Disabled") {
		t.Fatalf("RepoVerify(off) = %q, %v", msg, err)
	}
	c, err = loadConfig(e.orchPath)
	if err != nil || len(c.GitHub) != 1 || c.GitHub[0].UIVerify != nil {
		t.Fatalf("loadConfig after off = %+v, %v", c.GitHub, err)
	}
}

func TestVerifierAndRepoVerifyHaveCLIAndSetupPageParity(t *testing.T) {
	github := fakeRepos(t, map[string][]string{"jkjamies/MobileApp": {"package.json"}},
		map[string]string{"jkjamies/MobileApp": `{"scripts": {"test": "echo ok"}}`})

	run := func(cmd func([]string) (int, error), args ...string) {
		t.Helper()
		if code, err := cmd(args); code != 0 || err != nil {
			t.Fatalf("%q = %d, %v", args, code, err)
		}
	}

	// CLI path.
	cliHome := jiraSetupHome(t, github.URL)
	run(repoCmd, "issues", "mobileapp", "on")
	run(repoCmd, "issues", "mobileapp", "off")
	run(verifierCmd, "set",
		"--mcp-server", "maestro-ci",
		"--tool", "inspect_screen",
		"--tool", "run",
		"--record-video=false",
		"--default-mode", "advisory",
		"--max-video-mb", "48",
		"--max-screenshot-mb", "8",
		"--max-screenshots", "20",
		"--timeout", "10m")
	run(repoCmd, "verify", "mobileapp",
		"--provider", "maestro",
		"--platform", "ios",
		"--mode", "gate",
		"--app-id", "com.acme.mobile",
		"--device", "iPhone 16",
		"--build", "npm run build:ios",
		"--record-video=true",
		"--strict-deviations=true",
		"--reproduce-bugs=true",
		"--max-verify-fixes", "1",
		"--timeout", "12m",
		"--model", "gemini-4")
	run(modelCmd, "set", "--verify", "gemini-4-verify")
	cliSnap := multiHomeFiles(t, cliHome, []string{"jkjamies-app"})

	// Setup page path.
	pageHome := jiraSetupHome(t, github.URL)
	_, e := newFlags("serve")
	s := &setup{e: e, work: filepath.Join(pageHome, ".agy-sdlc", "work")}
	if _, err := s.Tickets("mobileapp", true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Tickets("mobileapp", false); err != nil {
		t.Fatal(err)
	}
	_, err := s.Verifier(page.VerifierForm{
		MCPServer:       "maestro-ci",
		AllowedTools:    "inspect_screen\nrun",
		RecordVideo:     false,
		DefaultMode:     "advisory",
		MaxVideoMB:      "48",
		MaxScreenshotMB: "8",
		MaxScreenshots:  "20",
		DefaultTimeout:  "10m",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.RepoVerify(page.RepoUIVerifyForm{
		Repo:             "mobileapp",
		Provider:         "maestro",
		Platform:         "ios",
		Mode:             "gate",
		AppID:            "com.acme.mobile",
		Device:           "iPhone 16",
		Build:            "npm run build:ios",
		RecordVideo:      "true",
		StrictDeviations: true,
		ReproduceBugs:    true,
		MaxVerifyFixes:   "1",
		Timeout:          "12m",
		Model:            "gemini-4",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AgentModel(page.AgentModelForm{Verify: "gemini-4-verify"}); err != nil {
		t.Fatal(err)
	}
	pageSnap := multiHomeFiles(t, pageHome, []string{"jkjamies-app"})

	if !reflect.DeepEqual(pageSnap, cliSnap) {
		t.Errorf("verifier Setup page wrote\n%#v\nwhere CLI wrote\n%#v", pageSnap, cliSnap)
	}
}

func TestVerifyCommandLinesRoundTripAndErrors(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if code, err := initCmd([]string{"--client-id", "Iv23liTEST", "--owner", "jkjamies"}); code != 0 || err != nil {
		t.Fatalf("init = %d, %v", code, err)
	}
	_, e := newFlags("serve")
	s := &setup{e: e, work: filepath.Join(home, ".agy-sdlc", "work")}

	cmds := []repoconfig.Command{
		{"python3", "-c", "print('ready now')"},
		{"xcodebuild", "-destination", "platform=iOS Simulator,name=iPhone 16", "build"},
		{"cmd", "", `a\b`, `say "hi"`, "line1\nline2"},
	}
	formatted := formatCommandLines(cmds)
	got, err := parseCommandLines("build", formatted)
	if err != nil {
		t.Fatalf("parseCommandLines(formatted) = %v", err)
	}
	if !reflect.DeepEqual(got, cmds) {
		t.Fatalf("round-trip mismatch:\ngot:  %#v\nwant: %#v\nformatted:\n%s", got, cmds, formatted)
	}

	// Single-quoted and backslash-escaped hand-typed inputs also parse cleanly.
	hand, err := parseCommandLines("ready_check", "python3 -c 'print(\"ready now\")'\necho hello\\ world\n")
	if err != nil {
		t.Fatalf("parseCommandLines(hand) = %v", err)
	}
	wantHand := []repoconfig.Command{
		{"python3", "-c", `print("ready now")`},
		{"echo", "hello world"},
	}
	if !reflect.DeepEqual(hand, wantHand) {
		t.Fatalf("hand parse = %#v; want %#v", hand, wantHand)
	}

	// Empty command entries are skipped cleanly when formatting.
	if s := formatCommandLines([]repoconfig.Command{{}, {"echo", "ok"}}); s != "echo ok" {
		t.Fatalf("formatCommandLines(with empty) = %q", s)
	}

	// Round-trip through RepoVerify -> fillRepoUIVerifyState -> RepoVerify preserves all 5 command lists.
	orig := &repoconfig.UIVerifyConfig{
		Provider:   "maestro",
		Platform:   "ios",
		AppID:      "com.acme.mobile",
		Build:      []repoconfig.Command{{"xcodebuild", "-destination", "platform=iOS Simulator,name=iPhone 16"}},
		Install:    []repoconfig.Command{{"xcrun", "simctl", "install", "booted", "My App.app"}},
		Start:      []repoconfig.Command{{"python3", "-c", "print('started app')"}},
		ReadyCheck: []repoconfig.Command{{"python3", "-c", "print('ready now')"}},
		Teardown:   []repoconfig.Command{{"sh", "-c", "echo 'done now'"}},
	}
	var rs page.RepoState
	fillRepoUIVerifyState(&rs, githubRepo{Repo: "mobile", UIVerify: orig})
	form := page.RepoUIVerifyForm{
		Repo:       "mobile",
		Provider:   rs.UIVerify.Provider,
		Platform:   rs.UIVerify.Platform,
		AppID:      rs.UIVerify.AppID,
		Build:      rs.UIVerify.Build,
		Install:    rs.UIVerify.Install,
		Start:      rs.UIVerify.Start,
		ReadyCheck: rs.UIVerify.ReadyCheck,
		Teardown:   rs.UIVerify.Teardown,
	}
	if _, err := s.RepoVerify(form); err != nil {
		t.Fatalf("RepoVerify(round-trip) = %v", err)
	}
	c, err := loadConfig(e.orchPath)
	if err != nil || len(c.GitHub) != 1 || c.GitHub[0].UIVerify == nil {
		t.Fatalf("loadConfig = %+v, %v", c.GitHub, err)
	}
	saved := c.GitHub[0].UIVerify
	gotCmds := [][]repoconfig.Command{saved.Build, saved.Install, saved.Start, saved.ReadyCheck, saved.Teardown}
	wantCmds := [][]repoconfig.Command{orig.Build, orig.Install, orig.Start, orig.ReadyCheck, orig.Teardown}
	if !reflect.DeepEqual(gotCmds, wantCmds) {
		t.Fatalf("saved commands drifted:\ngot:  %#v\nwant: %#v", gotCmds, wantCmds)
	}

	// Malformed quoting returns errors for every command field.
	for _, tc := range []page.RepoUIVerifyForm{
		{Repo: "mobile", Provider: "maestro", Platform: "ios", AppID: "com.acme.mobile", Build: `echo "unterminated`},
		{Repo: "mobile", Provider: "maestro", Platform: "ios", AppID: "com.acme.mobile", Install: `echo 'unterminated`},
		{Repo: "mobile", Provider: "maestro", Platform: "ios", AppID: "com.acme.mobile", Start: `echo trailing\`},
		{Repo: "mobile", Provider: "maestro", Platform: "ios", AppID: "com.acme.mobile", ReadyCheck: `echo "\q"`},
		{Repo: "mobile", Provider: "maestro", Platform: "ios", AppID: "com.acme.mobile", Teardown: `echo "unterminated`},
	} {
		if _, err := s.RepoVerify(tc); err == nil {
			t.Errorf("RepoVerify(malformed %+v) = nil; want error", tc)
		}
	}
}

func TestPlaywrightVerifierAndRepoVerifyCLIAndSetupParity(t *testing.T) {
	github := fakeRepos(t, map[string][]string{"jkjamies/NextWeb": {"package.json"}},
		map[string]string{"jkjamies/NextWeb": `{"scripts": {"test": "echo ok"}}`})

	run := func(t *testing.T, cmd func([]string) (int, error), args ...string) {
		t.Helper()
		if code, err := cmd(args); code != 0 || err != nil {
			t.Fatalf("%q = %d, %v", args, code, err)
		}
	}

	// CLI path: configure Playwright provider independently of Maestro and set web repo fields.
	cliHome := jiraSetupHome(t, github.URL)
	run(t, repoCmd, "issues", "nextweb", "on")
	run(t, repoCmd, "issues", "nextweb", "off")
	run(t, verifierCmd, "set", "--mcp-server", "maestro-ci", "--tool", "run", "--record-video=false", "--default-mode", "gate")
	run(t, verifierCmd, "set", "--provider", "playwright", "--mcp-server", "pw-ci", "--tool", "browser_navigate", "--tool", "browser_snapshot")
	run(t, verifierCmd, "status", "--provider", "playwright")
	run(t, verifierCmd, "status")
	run(t, repoCmd, "verify", "nextweb",
		"--provider", "playwright",
		"--platform", "web",
		"--url", "http://127.0.0.1:$AGY_TARGET_PORT",
		"--allowed-origin", "http://127.0.0.1:4000",
		"--viewport", "1440x900",
		"--start", "npx next start -p $AGY_TARGET_PORT",
		"--reproduce-bugs=true")
	run(t, repoCmd, "verify", "nextweb")

	// Reject unknown provider on status and set.
	if code, err := verifierCmd([]string{"status", "--provider", "bogus"}); code == 0 || err == nil {
		t.Fatal("expected unknown provider error on status")
	}
	if code, err := verifierCmd([]string{"set", "--provider", "bogus", "--mcp-server", "x"}); code == 0 || err == nil {
		t.Fatal("expected unknown provider error on set")
	}
	if code, err := verifierCmd([]string{"set", "--provider", "playwright"}); code == 0 || err == nil {
		t.Fatal("expected missing setting error on set --provider playwright alone")
	}

	cliCfg, err := loadConfig(filepath.Join(cliHome, ".agy-sdlc", "orchestrator.json"))
	if err != nil {
		t.Fatalf("loadConfig(cli) = %v", err)
	}

	// Setup page path: apply the exact same Playwright multi-provider and web repo configuration.
	pageHome := jiraSetupHome(t, github.URL)
	run(t, repoCmd, "issues", "nextweb", "on")
	run(t, repoCmd, "issues", "nextweb", "off")
	_, e := newFlags("serve")
	s := &setup{e: e, work: filepath.Join(pageHome, ".agy-sdlc", "work")}
	_, err = s.Verifier(page.VerifierForm{
		RecordVideo: false,
		DefaultMode: "gate",
		Providers: map[string]page.VerifierProviderForm{
			uiverify.ProviderMaestro: {
				MCPServer:    "maestro-ci",
				AllowedTools: "run",
			},
			uiverify.ProviderPlaywright: {
				MCPServer:    "pw-ci",
				AllowedTools: "browser_navigate\nbrowser_snapshot",
			},
		},
	})
	if err != nil {
		t.Fatalf("setup.Verifier(multi-provider) = %v", err)
	}
	_, err = s.RepoVerify(page.RepoUIVerifyForm{
		Repo:           "nextweb",
		Provider:       "playwright",
		Platform:       "web",
		URL:            "http://127.0.0.1:$AGY_TARGET_PORT",
		AllowedOrigins: "http://127.0.0.1:4000",
		Viewport:       "1440x900",
		Start:          "npx next start -p $AGY_TARGET_PORT",
		ReproduceBugs:  true,
	})
	if err != nil {
		t.Fatalf("setup.RepoVerify(web) = %v", err)
	}

	// Verify verifierPageState exposes both maestro and playwright providers accurately.
	st := s.State()
	pwState, ok := st.Verifier.Providers[uiverify.ProviderPlaywright]
	if !ok || pwState.MCPServer != "pw-ci" || pwState.UsingDefaultTools || pwState.AllowedTools != "browser_navigate\nbrowser_snapshot" {
		t.Fatalf("Playwright VerifierState = %+v", pwState)
	}

	pageCfg, err := loadConfig(filepath.Join(pageHome, ".agy-sdlc", "orchestrator.json"))
	if err != nil {
		t.Fatalf("loadConfig(page) = %v", err)
	}
	if !reflect.DeepEqual(cliCfg.Verifier, pageCfg.Verifier) {
		t.Fatalf("Verifier CLI vs Setup mismatch:\ncli:  %+v\npage: %+v", cliCfg.Verifier, pageCfg.Verifier)
	}
	if !reflect.DeepEqual(cliCfg.GitHub, pageCfg.GitHub) {
		t.Fatalf("GitHub repos CLI vs Setup mismatch:\ncli:  %+v\npage: %+v", cliCfg.GitHub, pageCfg.GitHub)
	}

	// Submitting Playwright-only Providers preserves existing Maestro MCPServer/AllowedTools.
	_, err = s.Verifier(page.VerifierForm{
		RecordVideo: false,
		DefaultMode: "gate",
		Providers: map[string]page.VerifierProviderForm{
			uiverify.ProviderPlaywright: {MCPServer: "pw-only"},
		},
	})
	if err != nil {
		t.Fatalf("setup.Verifier(playwright-only) = %v", err)
	}
	afterOnly, err := loadConfig(filepath.Join(pageHome, ".agy-sdlc", "orchestrator.json"))
	if err != nil {
		t.Fatalf("loadConfig(after playwright-only) = %v", err)
	}
	if afterOnly.Verifier.EffectiveMCPServer() != "maestro-ci" || afterOnly.Verifier.EffectiveMCPServerFor(uiverify.ProviderPlaywright) != "pw-only" {
		t.Fatalf("playwright-only update clobbered Maestro settings: %+v", afterOnly.Verifier)
	}

	// Reject unknown provider in VerifierForm.Providers without echoing the input value.
	const secretProv = "secret-provider-fixture"
	_, err = s.Verifier(page.VerifierForm{
		Providers: map[string]page.VerifierProviderForm{secretProv: {MCPServer: "x"}},
	})
	if err == nil {
		t.Fatal("unknown provider fixture: expected error, got nil")
	}
	if strings.Contains(err.Error(), secretProv) {
		t.Fatal("unknown provider fixture: error leaked rejected provider input")
	}
}
