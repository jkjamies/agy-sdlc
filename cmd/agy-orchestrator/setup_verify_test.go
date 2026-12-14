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
	if st.Verifier.DefaultMCPServer != uiverify.DefaultMCPServer || !st.Verifier.UsingDefaultTools || !st.Verifier.RecordVideo {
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

	// Update existing repo with RecordVideo="false", then disable with Off=true.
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
