package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
)

func TestVerifierAndRepoVerifyCLI(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if code, err := initCmd([]string{"--client-id", "Iv23liTEST", "--owner", "jkjamies"}); code != 0 || err != nil {
		t.Fatalf("init = %d, %v", code, err)
	}
	orchPath := filepath.Join(home, ".agy-sdlc", "orchestrator.json")
	cfgJSON := `{"github":[{"repo":"mobile-app","clone_url":"git@github.com:jkjamies/mobile-app.git","base_branch":"main","off":true}]}`
	if err := os.WriteFile(orchPath, []byte(cfgJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	// Global verifier status & set.
	if code, err := verifierCmd([]string{"status"}); code != 0 || err != nil {
		t.Fatalf("verifier status = %d, %v", code, err)
	}
	if code, err := verifierCmd([]string{"set", "--mcp-server", "maestro-local", "--tool", "inspect_screen", "--tool", "run", "--record-video=false", "--default-mode", "advisory", "--max-video-mb", "32", "--max-screenshot-mb", "4", "--max-screenshots", "16", "--timeout", "10m"}); code != 0 || err != nil {
		t.Fatalf("verifier set = %d, %v", code, err)
	}
	c, err := loadConfig(orchPath)
	if err != nil {
		t.Fatalf("loadConfig = %v", err)
	}
	if c.Verifier == nil || c.Verifier.MCPServer != "maestro-local" || c.Verifier.EffectiveRecordVideo() || c.Verifier.DefaultMode != "advisory" {
		t.Fatalf("saved Verifier = %+v", c.Verifier)
	}
	if code, err := verifierCmd([]string{"set", "--default-tools"}); code != 0 || err != nil {
		t.Fatalf("verifier set --default-tools = %d, %v", code, err)
	}

	// Per-repo verify status, set, and --off.
	if code, err := repoCmd([]string{"verify", "mobile-app"}); code != 0 || err != nil {
		t.Fatalf("repo verify print off = %d, %v", code, err)
	}
	if code, err := repoCmd([]string{"verify", "mobile-app", "--provider", "maestro", "--platform", "ios", "--app-id", "com.example.mobile", "--device", "iPhone 16 Pro", "--build", "xcodebuild -scheme App", "--max-verify-fixes", "2", "--strict-deviations=true", "--reproduce-bugs=true", "--timeout", "12m", "--model", "gemini-4-hydrogen-high"}); code != 0 || err != nil {
		t.Fatalf("repo verify set = %d, %v", code, err)
	}
	if code, err := repoCmd([]string{"verify", "mobile-app"}); code != 0 || err != nil {
		t.Fatalf("repo verify print on = %d, %v", code, err)
	}
	c, err = loadConfig(orchPath)
	if err != nil {
		t.Fatalf("loadConfig after repo verify = %v", err)
	}
	if c.GitHub[0].UIVerify == nil || !c.GitHub[0].UIVerify.Enabled() || !c.GitHub[0].UIVerify.ReproEnabled() || c.GitHub[0].UIVerify.AppID != "com.example.mobile" || c.GitHub[0].UIVerify.VerifyFixes() != 2 || !c.GitHub[0].UIVerify.StrictDeviations {
		t.Fatalf("saved repo ui_verify = %+v", c.GitHub[0].UIVerify)
	}
	if code, err := repoCmd([]string{"verify", "mobile-app", "--off"}); code != 0 || err != nil {
		t.Fatalf("repo verify --off = %d, %v", code, err)
	}
	c, err = loadConfig(orchPath)
	if err != nil {
		t.Fatalf("loadConfig after --off = %v", err)
	}
	if c.GitHub[0].UIVerify != nil {
		t.Fatalf("expected nil ui_verify after --off, got %+v", c.GitHub[0].UIVerify)
	}

	// model set --verify.
	if code, err := modelCmd([]string{"set", "--verify", "gemini-3.8-flash-high"}); code != 0 || err != nil {
		t.Fatalf("model set --verify = %d, %v", code, err)
	}
	c, err = loadConfig(orchPath)
	if err != nil || c.AgentModel == nil || c.AgentModel.Verify != "gemini-3.8-flash-high" {
		t.Fatalf("saved agent_model.verify = %+v, %v", c.AgentModel, err)
	}

	// Web platform with remaining flags (--mode, --url, --mcp-server, --install, --start, --ready-check, --teardown, --record-video, --timeout 0).
	webArgs := []string{
		"verify", "mobile-app",
		"--provider", "playwright",
		"--platform", "web",
		"--mode", "advisory",
		"--url", "https://example.com",
		"--mcp-server", "pw-local",
		"--install", "npm ci",
		"--start", "npm run dev",
		"--ready-check", "curl -sf http://127.0.0.1:3000",
		"--teardown", "pkill -f dev",
		"--record-video=false",
		"--timeout", "0s",
	}
	if code, err := repoCmd(webArgs); code != 0 || err != nil {
		t.Fatalf("repo verify web = %d, %v", code, err)
	}
	if code, err := repoCmd([]string{"verify", "mobile-app"}); code != 0 || err != nil {
		t.Fatalf("repo verify print web = %d, %v", code, err)
	}
	c, err = loadConfig(orchPath)
	if err != nil {
		t.Fatalf("loadConfig after web = %v", err)
	}
	uv := c.GitHub[0].UIVerify
	if uv == nil || uv.URL != "https://example.com" || uv.MCPServer != "pw-local" || uv.RecordVideo == nil || *uv.RecordVideo || uv.Timeout != 0 {
		t.Fatalf("saved web ui_verify = %+v", uv)
	}
}

func TestVerifierAndRepoVerifyCLIErrors(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if code, err := initCmd([]string{"--client-id", "Iv23liTEST", "--owner", "jkjamies"}); code != 0 || err != nil {
		t.Fatalf("init = %d, %v", code, err)
	}

	// verifier status works even before orchestrator.json exists.
	if code, err := verifierCmd([]string{"status"}); code != 0 || err != nil {
		t.Fatalf("verifier status without config = %d, %v", code, err)
	}

	orchPath := filepath.Join(home, ".agy-sdlc", "orchestrator.json")
	cfgJSON := `{"github":[{"repo":"mobile-app","clone_url":"git@github.com:jkjamies/mobile-app.git","base_branch":"main","off":true}]}`
	if err := os.WriteFile(orchPath, []byte(cfgJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name string
		fn   func([]string) (int, error)
		args []string
	}{
		{"verifier no args", verifierCmd, nil},
		{"verifier bad subcmd", verifierCmd, []string{"bogus"}},
		{"verifier status extra arg", verifierCmd, []string{"status", "extra"}},
		{"verifier status bad flag", verifierCmd, []string{"status", "--nope"}},
		{"verifier set bad flag", verifierCmd, []string{"set", "--nope"}},
		{"verifier set extra arg", verifierCmd, []string{"set", "extra"}},
		{"verifier set no flags", verifierCmd, []string{"set"}},
		{"verifier set conflicting tools", verifierCmd, []string{"set", "--tool", "run", "--default-tools"}},
		{"verifier set bad max-video-mb", verifierCmd, []string{"set", "--max-video-mb", "300"}},
		{"verifier set bad max-screenshot-mb", verifierCmd, []string{"set", "--max-screenshot-mb", "64"}},
		{"verifier set bad max-screenshots", verifierCmd, []string{"set", "--max-screenshots", "200"}},
		{"verifier set bad default-mode", verifierCmd, []string{"set", "--default-mode", "bogus"}},
		{"repo verify no args", repoCmd, []string{"verify"}},
		{"repo verify bad flag", repoCmd, []string{"verify", "mobile-app", "--nope"}},
		{"repo verify bad repo name", repoCmd, []string{"verify", "../evil"}},
		{"repo verify unknown repo print", repoCmd, []string{"verify", "missing-repo"}},
		{"repo verify unknown repo set", repoCmd, []string{"verify", "missing-repo", "--off"}},
		{"repo verify off with other flag", repoCmd, []string{"verify", "mobile-app", "--off", "--mode", "gate"}},
		{"repo verify invalid config", repoCmd, []string{"verify", "mobile-app", "--provider", "maestro", "--platform", "ios"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if code, err := tc.fn(tc.args); code == 0 || err == nil {
				t.Fatalf("%s = (%d, %v), want error", tc.name, code, err)
			}
		})
	}
}

func TestRetryReproAndSkipReproCLI(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if code, err := initCmd([]string{"--client-id", "Iv23liTEST", "--owner", "jkjamies"}); code != 0 || err != nil {
		t.Fatalf("init = %d, %v", code, err)
	}
	orchDir := filepath.Join(home, ".agy-sdlc", "orchestrator")
	table := store.Dir{Root: filepath.Join(orchDir, "table")}
	rec := store.Record{
		ID:    "BUG-1",
		State: store.Waiting,
		Repro: &store.ReproState{Needed: true, Status: "not_reproduced", Attempts: 2},
	}
	if err := table.Put(rec); err != nil {
		t.Fatal(err)
	}
	if code, err := retryCmd([]string{"--id", "BUG-1", "--repro", "--skip-repro"}); code == 0 || err == nil {
		t.Fatal("expected mutual exclusion error for --repro and --skip-repro")
	}
	if code, err := retryCmd([]string{"--id", "BUG-1", "--repro"}); code != 0 || err != nil {
		t.Fatalf("retry --repro = %d, %v", code, err)
	}
	got, _, _ := table.Get("BUG-1")
	if got.State != store.Triaged || got.Repro.Attempts != 0 {
		t.Fatalf("after --repro: state=%s repro=%+v", got.State, got.Repro)
	}
	got.State = store.Waiting
	got.Repro.Status = "unverifiable"
	if err := table.Put(got); err != nil {
		t.Fatal(err)
	}
	if code, err := retryCmd([]string{"--id", "BUG-1", "--skip-repro"}); code != 0 || err != nil {
		t.Fatalf("retry --skip-repro = %d, %v", code, err)
	}
	got2, _, _ := table.Get("BUG-1")
	if got2.State != store.Triaged || !got2.Repro.Skipped {
		t.Fatalf("after --skip-repro: state=%s repro=%+v", got2.State, got2.Repro)
	}
}
