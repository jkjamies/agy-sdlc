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
