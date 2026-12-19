package main

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/doctor"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
)

func TestVerifierDoctorChecksSilentWhenUnused(t *testing.T) {
	if got := verifierChecks(t.Context(), nil, nil); len(got) != 0 {
		t.Fatalf("expected no checks when no repo enables ui_verify, got %+v", got)
	}
}

func TestVerifierDoctorChecksReadyAndFailuresAndNeverLeaksMCPOutput(t *testing.T) {
	origLook := verifierLookFn
	origProbe := verifierProbeFn
	origGOOS := verifierGOOS
	t.Cleanup(func() {
		verifierLookFn = origLook
		verifierProbeFn = origProbe
		verifierGOOS = origGOOS
	})

	repos := []repoconfig.Config{
		{
			Name: "ios-app",
			UIVerify: &repoconfig.UIVerifyConfig{
				Provider: uiverify.ProviderMaestro,
				Platform: uiverify.PlatformIOS,
				AppID:    "com.example.ios",
			},
		},
		{
			Name: "android-app",
			UIVerify: &repoconfig.UIVerifyConfig{
				Provider: uiverify.ProviderMaestro,
				Platform: uiverify.PlatformAndroid,
				AppID:    "com.example.android",
			},
		},
	}

	// All ready on darwin.
	verifierGOOS = func() string { return "darwin" }
	verifierLookFn = func(name string) (string, error) { return "/usr/local/bin/" + name, nil }
	verifierProbeFn = func(_ context.Context, argv ...string) ([]byte, error) {
		if argv[0] == "java" {
			return []byte("openjdk version \"21.0.2\" 2024-01-16\n"), nil
		}
		if argv[0] == "agy" {
			return []byte("maestro: maestro mcp (API_KEY=super-secret-value)\n"), nil
		}
		return nil, errors.New("unexpected")
	}

	okRes := verifierChecks(t.Context(), nil, repos)
	if doctor.Failed(okRes) {
		t.Fatalf("maestro ready fixture: expected all checks OK, got failure (count=%d)", len(okRes))
	}
	for _, r := range okRes {
		if strings.Contains(r.Detail, "super-secret-value") || strings.Contains(r.Fix, "super-secret-value") {
			t.Fatalf("doctor check %q leaked agy mcp list secret fixture", r.Name)
		}
	}

	// Missing maestro, old Java 11, Linux warning for iOS, missing MCP registration.
	verifierGOOS = func() string { return "linux" }
	verifierLookFn = func(name string) (string, error) {
		if name == "maestro" || name == "adb" {
			return "", errors.New("not found")
		}
		return "/usr/bin/" + name, nil
	}
	verifierProbeFn = func(_ context.Context, argv ...string) ([]byte, error) {
		if argv[0] == "java" {
			return []byte("java version \"1.8.0_381\"\n"), nil
		}
		if argv[0] == "agy" {
			return []byte("other-server: other mcp\n"), nil
		}
		return nil, nil
	}

	badRes := verifierChecks(t.Context(), nil, repos)
	if !doctor.Failed(badRes) {
		t.Fatalf("expected failures, got %+v", badRes)
	}
	var names []string
	var sawWarn bool
	for _, r := range badRes {
		names = append(names, r.Name)
		if r.Name == "ios simulator" && r.Status == doctor.Warn {
			sawWarn = true
		}
	}
	if !sawWarn || !slices.Contains(names, "maestro") || !slices.Contains(names, "java (maestro)") || !slices.Contains(names, "verifier mcp (maestro)") {
		t.Fatalf("unexpected results: %+v", badRes)
	}

	// Cover missing java, java probe error, unparseable java, and agy mcp list error.
	verifierLookFn = func(name string) (string, error) { return "", errors.New("missing") }
	if r := checkJava17(t.Context()); r.Status != doctor.Fail {
		t.Fatalf("missing java = %+v, want fail", r)
	}
	verifierLookFn = func(name string) (string, error) { return "/usr/bin/" + name, nil }
	verifierProbeFn = func(_ context.Context, _ ...string) ([]byte, error) { return nil, errors.New("boom") }
	if r := checkJava17(t.Context()); r.Status != doctor.Fail {
		t.Fatalf("java error = %+v, want fail", r)
	}
	if r := checkAgyMCPServer(t.Context(), "maestro"); r.Status != doctor.Fail {
		t.Fatalf("mcp list error = %+v, want fail", r)
	}
	verifierProbeFn = func(_ context.Context, _ ...string) ([]byte, error) { return []byte("weird output"), nil }
	if r := checkJava17(t.Context()); r.Status != doctor.Warn {
		t.Fatalf("unparseable java = %+v, want warn", r)
	}
	if containsMCPServer("maestro: ok", "") {
		t.Fatal("empty serverName must return false")
	}
	if out, err := runVerifierProbe(t.Context(), "echo", "probe-ok"); err != nil || !strings.Contains(string(out), "probe-ok") {
		t.Fatalf("runVerifierProbe = %q, %v", out, err)
	}
}

func TestVerifierDoctorPlaywrightChecks(t *testing.T) {
	origLook := verifierLookFn
	origProbe := verifierProbeFn
	t.Cleanup(func() {
		verifierLookFn = origLook
		verifierProbeFn = origProbe
	})

	repos := []repoconfig.Config{
		{
			Name: "next-web",
			UIVerify: &repoconfig.UIVerifyConfig{
				Provider: uiverify.ProviderPlaywright,
				Platform: uiverify.PlatformWeb,
				URL:      "http://127.0.0.1:$AGY_TARGET_PORT",
			},
		},
	}
	global := &uiverify.GlobalConfig{
		Providers: map[string]uiverify.ProviderConfig{
			uiverify.ProviderPlaywright: {MCPServer: "pw-mcp"},
		},
	}

	// 1. All Playwright prerequisites OK, agy mcp list secret never leaked.
	verifierLookFn = func(name string) (string, error) { return "/usr/local/bin/" + name, nil }
	verifierProbeFn = func(_ context.Context, argv ...string) ([]byte, error) {
		switch argv[0] {
		case "node":
			if len(argv) >= 2 && argv[1] == "--version" {
				return []byte("v22.14.0\n"), nil
			}
			return nil, nil // playwright package import probe
		case "agy":
			return []byte("pw-mcp: npx @playwright/mcp (TOKEN=pw-secret-xyz)\n"), nil
		}
		return nil, errors.New("unexpected")
	}

	okRes := verifierChecks(t.Context(), global, repos)
	if doctor.Failed(okRes) {
		t.Fatalf("playwright ready fixture: expected all checks OK, got failure (count=%d)", len(okRes))
	}
	var names []string
	for _, r := range okRes {
		names = append(names, r.Name)
		if strings.Contains(r.Detail, "pw-secret-xyz") || strings.Contains(r.Fix, "pw-secret-xyz") {
			t.Fatalf("doctor check %q leaked agy mcp list secret fixture", r.Name)
		}
	}
	for _, want := range []string{"node (playwright)", "npx", "playwright (replay)", "verifier mcp (pw-mcp)"} {
		if !slices.Contains(names, want) {
			t.Errorf("missing check %q in %v", want, names)
		}
	}
	// Maestro/Java checks must not run when only Playwright is configured.
	if slices.Contains(names, "maestro") || slices.Contains(names, "java (maestro)") {
		t.Errorf("unexpected Maestro checks for Playwright-only repo: %v", names)
	}

	// 2. Old Node 16 fails, missing npx fails, missing playwright package warns, missing MCP fails with Playwright hint.
	verifierLookFn = func(name string) (string, error) {
		if name == "npx" {
			return "", errors.New("not found")
		}
		return "/usr/bin/" + name, nil
	}
	verifierProbeFn = func(_ context.Context, argv ...string) ([]byte, error) {
		switch argv[0] {
		case "node":
			if len(argv) >= 2 && argv[1] == "--version" {
				return []byte("v16.20.2\n"), nil
			}
			return nil, errors.New("module not found")
		case "agy":
			return []byte("maestro: maestro mcp\n"), nil
		}
		return nil, nil
	}

	badRes := verifierChecks(t.Context(), global, repos)
	if !doctor.Failed(badRes) {
		t.Fatalf("playwright failure fixture: expected at least one failing check (count=%d)", len(badRes))
	}
	var sawNodeFail, sawReplayWarn, sawPlaywrightMCPHint bool
	for _, r := range badRes {
		switch r.Name {
		case "node (playwright)":
			sawNodeFail = r.Status == doctor.Fail
		case "playwright (replay)":
			sawReplayWarn = r.Status == doctor.Warn
		case "verifier mcp (pw-mcp)":
			sawPlaywrightMCPHint = r.Status == doctor.Fail && strings.Contains(r.Fix, "@playwright/mcp")
		}
	}
	if !sawNodeFail || !sawReplayWarn || !sawPlaywrightMCPHint {
		t.Fatalf("playwright failure fixture: sawNodeFail=%v sawReplayWarn=%v sawPlaywrightMCPHint=%v", sawNodeFail, sawReplayWarn, sawPlaywrightMCPHint)
	}

	// 3. Cover missing node, node --version error, unparseable node version.
	verifierLookFn = func(string) (string, error) { return "", errors.New("missing") }
	if r := checkNode18(t.Context()); r.Status != doctor.Fail {
		t.Fatalf("missing node = %+v, want fail", r)
	}
	if r := checkPlaywrightReplay(t.Context()); r.Status != doctor.Warn {
		t.Fatalf("missing node replay = %+v, want warn", r)
	}
	verifierLookFn = func(name string) (string, error) { return "/usr/bin/" + name, nil }
	verifierProbeFn = func(_ context.Context, _ ...string) ([]byte, error) { return nil, errors.New("boom") }
	if r := checkNode18(t.Context()); r.Status != doctor.Fail {
		t.Fatalf("node --version err = %+v, want fail", r)
	}
	verifierProbeFn = func(_ context.Context, _ ...string) ([]byte, error) { return []byte("weird"), nil }
	if r := checkNode18(t.Context()); r.Status != doctor.Warn {
		t.Fatalf("unparseable node = %+v, want warn", r)
	}
}
