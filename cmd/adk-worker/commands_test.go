package main

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jkjamies/agy-sdlc/internal/agent/adk"
	"github.com/jkjamies/agy-sdlc/internal/agent/models"
)

func documented(t *testing.T, startsAt string) map[string]bool {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "okf", "tooling", "operations.md"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(b)
	i := strings.Index(text, startsAt)
	if i < 0 {
		t.Fatalf("the runbook has no %q", startsAt)
	}
	names := map[string]bool{}
	rows := false
	for _, line := range strings.Split(text[i:], "\n")[1:] {
		if !strings.HasPrefix(line, "|") {
			if rows && strings.TrimSpace(line) == "" {
				break
			}
			continue
		}
		rows = true
		cell := strings.Split(line, " | ")[0]
		for _, m := range regexp.MustCompile("`([a-z][a-z-]*)").FindAllStringSubmatch(cell, -1) {
			names[m[1]] = true
		}
	}
	return names
}

func TestTheRunbookListsEveryCommandAndNoOther(t *testing.T) {
	names := documented(t, "**`adk-worker`.**")
	for name := range commands() {
		if !strings.HasPrefix(name, "-") && !names[name] {
			t.Errorf("%s is a command the runbook's Commands table doesn't list", name)
		}
	}
	for name := range names {
		if _, ok := commands()[name]; !ok {
			t.Errorf("the runbook's Commands table lists %s, which isn't a command", name)
		}
	}
	for name := range commands() {
		if !strings.HasPrefix(name, "-") && !strings.Contains(usage, name) {
			t.Errorf("the usage doesn't name %s", name)
		}
	}
	if _, hasPublish := commands()["publish"]; hasPublish {
		t.Error("adk-worker must not expose publish")
	}
	if _, hasResolve := commands()["resolve"]; hasResolve {
		t.Error("adk-worker must not expose resolve")
	}
}

func TestEnvFallbacksAndCLIFlagPrecedence(t *testing.T) {
	dir := t.TempDir()
	keyFile := filepath.Join(dir, "gemini.key")
	if err := os.WriteFile(keyFile, []byte("synthetic-key\n"), 0o400); err != nil {
		t.Fatal(err)
	}
	saFile := filepath.Join(dir, "sa.json")
	if err := os.WriteFile(saFile, []byte(`{"type":"service_account"}`), 0o400); err != nil {
		t.Fatal(err)
	}

	t.Setenv("ADK_PROVIDER", "vertex")
	t.Setenv("ADK_API_KEY_FILE", keyFile)
	t.Setenv("GOOGLE_CLOUD_PROJECT", "env-proj")
	t.Setenv("GOOGLE_CLOUD_LOCATION", "us-central1")
	t.Setenv("ADK_CREDENTIALS_FILE", saFile)
	t.Setenv("ADK_DEFAULT_MODEL", "publishers/google/models/gemini-2.5-pro")
	t.Setenv("ADK_MAX_STEPS", "90")

	fs, e := newFlags("run")
	if err := fs.Parse(nil); err != nil {
		t.Fatal(err)
	}
	cfg, err := e.adkConfig(fs)
	if err != nil {
		t.Fatalf("adkConfig(env) error = %v", err)
	}
	if cfg.Models.Provider != models.ProviderVertex || cfg.Models.Project != "env-proj" || cfg.Models.Location != "us-central1" || cfg.Models.CredentialsFile != saFile || cfg.DefaultModel != "publishers/google/models/gemini-2.5-pro" || cfg.MaxSteps != 90 {
		t.Fatalf("env cfg = %+v", cfg)
	}

	// CLI flags override env fallbacks.
	fs2, e2 := newFlags("run")
	cliArgs := []string{
		"--provider", "gemini",
		"--api-key-file", keyFile,
		"--default-model", "gemini-2.5-flash",
		"--max-steps", "42",
	}
	if err := fs2.Parse(cliArgs); err != nil {
		t.Fatal(err)
	}
	cfg2, err := e2.adkConfig(fs2)
	if err != nil {
		t.Fatalf("adkConfig(cli override) error = %v", err)
	}
	if cfg2.Models.Provider != models.ProviderGemini || cfg2.DefaultModel != "gemini-2.5-flash" || cfg2.MaxSteps != 42 {
		t.Fatalf("cli override cfg = %+v", cfg2)
	}

	// Invalid ADK_MAX_STEPS fails unless overridden by --max-steps.
	t.Setenv("ADK_MAX_STEPS", "not-a-number")
	fsBad, eBad := newFlags("run")
	if err := fsBad.Parse(nil); err != nil {
		t.Fatal(err)
	}
	if _, err := eBad.adkConfig(fsBad); err == nil {
		t.Fatal("adkConfig accepted invalid ADK_MAX_STEPS")
	}
	fsFix, eFix := newFlags("run")
	if err := fsFix.Parse([]string{"--max-steps", "10"}); err != nil {
		t.Fatal(err)
	}
	if cfgFix, err := eFix.adkConfig(fsFix); err != nil || cfgFix.MaxSteps != 10 {
		t.Fatalf("CLI --max-steps override = %+v, %v", cfgFix, err)
	}
}

func TestSecretPathsIncludesADCAndConfiguredFiles(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", filepath.Join(home, "adc.json"))

	e := &env{ownerLogin: filepath.Join(home, "owner.json")}
	secrets := e.secretPaths(models.Config{
		Provider: models.ProviderVertex,
		Project:  "p",
		Location: "global",
	})
	for _, want := range []string{
		filepath.Join(home, "owner.json"),
		filepath.Join(home, ".config", "gcloud"),
		filepath.Join(home, "adc.json"),
	} {
		if !slices.Contains(secrets, want) {
			t.Errorf("secretPaths(vertex ADC) = %v; missing %s", secrets, want)
		}
	}
	keyPath := filepath.Join(home, "gemini.key")
	gemSecrets := e.secretPaths(models.Config{Provider: models.ProviderGemini, APIKeyFile: keyPath})
	if !slices.Contains(gemSecrets, keyPath) || slices.Contains(gemSecrets, filepath.Join(home, ".config", "gcloud")) {
		t.Errorf("secretPaths(gemini) = %v", gemSecrets)
	}
}

func TestServeAndRunValidationAndVersion(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("ADK_PROVIDER", "")
	t.Setenv("ADK_API_KEY_FILE", "")
	t.Setenv("ADK_MAX_STEPS", "")
	t.Setenv("ADK_DEFAULT_MODEL", "")

	if code, err := versionCmd(nil); code != 0 || err != nil {
		t.Fatalf("versionCmd(nil) = %d, %v", code, err)
	}
	if code, err := versionCmd([]string{"extra"}); code != 1 || err == nil {
		t.Fatalf("versionCmd(extra) = %d, %v", code, err)
	}
	if code, err := runCmd([]string{"--provider", "bad"}); code == 0 || err == nil {
		t.Fatalf("runCmd(bad provider) = %d, %v", code, err)
	}
	if code, err := runCmd([]string{"--default-model", "-bad"}); code == 0 || err == nil {
		t.Fatalf("runCmd(bad model) = %d, %v", code, err)
	}
	if code, err := runCmd([]string{"--max-steps", "0"}); code == 0 || err == nil {
		t.Fatalf("runCmd(max-steps 0) = %d, %v", code, err)
	}
	if code, err := runCmd([]string{"--work", filepath.Join(home, "work"), "--state", filepath.Join(home, "state")}); code == 0 || err == nil || !strings.Contains(err.Error(), "--task") {
		t.Fatalf("runCmd(no task) = %d, %v", code, err)
	}

	for _, bad := range [][]string{
		{"--concurrency", "0"},
		{"--concurrency", "9"},
		{"--provider", "vertex"},
	} {
		if code, err := serveCmd(bad); code == 0 || err == nil {
			t.Errorf("serveCmd(%v) = %d, %v; want error", bad, code, err)
		}
	}

	args := []string{
		"--work", filepath.Join(home, "work"),
		"--state", filepath.Join(home, "state"),
		"--queue", filepath.Join(home, "queue"),
		"--once",
		"--concurrency", "2",
		"--default-model", adk.DefaultModel,
	}
	if code, err := serveCmd(args); code != 0 || err != nil {
		t.Fatalf("serveCmd(--once) = %d, %v", code, err)
	}
}
