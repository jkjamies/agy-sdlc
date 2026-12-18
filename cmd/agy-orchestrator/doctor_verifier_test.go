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
		t.Fatalf("expected all ready, got %+v", okRes)
	}
	for _, r := range okRes {
		if strings.Contains(r.Detail, "super-secret-value") || strings.Contains(r.Fix, "super-secret-value") {
			t.Fatalf("doctor leaked agy mcp list secret: %+v", r)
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
