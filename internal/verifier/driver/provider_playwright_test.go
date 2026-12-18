package driver

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
)

type fakeExitError struct{ code int }

func (e fakeExitError) Error() string { return "exit status" }
func (e fakeExitError) ExitCode() int { return e.code }

func TestPlaywrightProviderCapabilitiesAndArtifacts(t *testing.T) {
	t.Parallel()
	prov, ok := LookupProvider(uiverify.ProviderPlaywright)
	if !ok {
		t.Fatal("LookupProvider(playwright) = false")
	}
	if prov.Name() != uiverify.ProviderPlaywright {
		t.Fatalf("Name = %q", prov.Name())
	}
	if !prov.SupportsPlatform(uiverify.PlatformWeb) || prov.SupportsPlatform(uiverify.PlatformIOS) || prov.SupportsPlatform(uiverify.PlatformAndroid) {
		t.Fatal("unexpected SupportsPlatform results")
	}
	if prov.DefaultReproFlowFile() != "repro.pw.json" {
		t.Fatalf("DefaultReproFlowFile = %q", prov.DefaultReproFlowFile())
	}
	if !slices.Equal(prov.FlowExtensions(), []string{".pw.json"}) {
		t.Fatalf("FlowExtensions = %v", prov.FlowExtensions())
	}
	for _, tool := range []string{"browser_navigate", "playwright/browser_click", "call_mcp_tool"} {
		if !prov.IsActionTool(tool) {
			t.Errorf("IsActionTool(%q) = false, want true", tool)
		}
	}
	for _, tool := range []string{"read_file", "maestro/run"} {
		if prov.IsActionTool(tool) {
			t.Errorf("IsActionTool(%q) = true, want false", tool)
		}
	}
	hints := prov.PromptHints()
	if !strings.Contains(hints.VerifyEvidence, "browser_take_screenshot") || !strings.Contains(hints.ReproFlowRules, "repro.pw.json") {
		t.Fatalf("unexpected PromptHints: %+v", hints)
	}

	// Multi-dot .pw.json flows must be collected and validated cleanly by CollectArtifactsWithProvider,
	// while regular .json files (like verification.json) must NOT be treated as flows.
	dir := t.TempDir()
	validFlow := `{"url":"/","steps":[{"action":"expect_visible","locator":{"role":"heading","name":"Welcome"}}]}`
	if err := os.WriteFile(filepath.Join(dir, "repro.pw.json"), []byte(validFlow), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "bad.pw.json"), []byte(`{"steps":[{"action":"eval"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "verification.json"), []byte(`{"status":"passed"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	pngData := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 0}
	if err := os.WriteFile(filepath.Join(dir, "v1-home.png"), pngData, 0o600); err != nil {
		t.Fatal(err)
	}

	manifest, warns, err := CollectArtifactsWithProvider(dir, uiverify.Limits{}, false, prov)
	if err != nil {
		t.Fatalf("CollectArtifactsWithProvider = %v", err)
	}
	if !slices.Equal(manifest.Flows, []string{"repro.pw.json"}) {
		t.Fatalf("manifest.Flows = %v, want [repro.pw.json]", manifest.Flows)
	}
	if len(manifest.Screenshots) != 1 || manifest.Screenshots[0].CapturedBy != uiverify.ProviderPlaywright {
		t.Fatalf("manifest.Screenshots = %+v", manifest.Screenshots)
	}
	if !strings.Contains(strings.Join(warns, "\n"), "bad.pw.json") {
		t.Fatalf("expected warning for bad.pw.json, got %v", warns)
	}
}

func TestPlaywrightProviderValidateAndReplayFlow(t *testing.T) {
	t.Parallel()
	validFlow := `{"url":"/login","viewport":"1440x900","steps":[{"action":"expect_visible","locator":{"role":"button","name":"Sign in"}}]}`
	offOriginFlow := `{"url":"https://evil.example.com/phish","steps":[{"action":"expect_visible","locator":{"text":"x"}}]}`

	// Session.ValidateFlow enforces origin confinement for playwrightProvider.
	var gotEnv, gotArgv []string
	var execErr error
	var writeDiag bool

	sess, err := OpenSession(t.Context(), SessionConfig{
		Provider:       uiverify.ProviderPlaywright,
		Platform:       uiverify.PlatformWeb,
		URL:            "http://127.0.0.1:3456",
		AllowedOrigins: []string{"http://127.0.0.1:4000"},
		NodeBin:        "custom-node",
		Exec: func(_ context.Context, _ string, env, argv []string) ([]byte, []byte, error) {
			gotEnv = append([]string(nil), env...)
			gotArgv = append([]string(nil), argv...)
			if writeDiag {
				for _, kv := range env {
					if path, ok := strings.CutPrefix(kv, "AGY_DIAGNOSTICS_FILE="); ok {
						fakeTok := "ghp_" + strings.Repeat("b", 36)
						raw := `{
							"target_url": "http://user:pass@127.0.0.1:3456/login?token=` + fakeTok + `",
							"console_errors": ["Auth failed for ` + fakeTok + `"],
							"page_errors": ["Uncaught TypeError: boom"],
							"failed_requests": [{"url": "http://127.0.0.1:4000/api?key=` + fakeTok + `", "method": "POST", "status": 500}],
							"blocked_requests": [{"url": "https://evil.example.com/steal?x=1", "method": "GET"}]
						}`
						_ = os.WriteFile(path, []byte(raw), 0o600)
					}
				}
			}
			return []byte("replay stdout\n"), []byte("replay stderr\n"), execErr
		},
	})
	if err != nil {
		t.Fatalf("OpenSession = %v", err)
	}
	defer sess.Close(t.Context())

	if err := sess.ValidateFlow(validFlow, false); err != nil {
		t.Fatalf("ValidateFlow(valid) = %v", err)
	}
	if err := sess.ValidateFlow(offOriginFlow, false); err == nil || !strings.Contains(err.Error(), "outside allowed origins") {
		t.Fatalf("ValidateFlow(off-origin) = %v, want outside allowed origins", err)
	}

	verifyDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(verifyDir, "repro.pw.json"), []byte(validFlow), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. Green replay (exit 0) + diagnostics scrubbing.
	writeDiag = true
	execErr = nil
	out, err := sess.ReplayFlow(t.Context(), verifyDir, "repro.pw.json", false)
	if err != nil {
		t.Fatalf("ReplayFlow(green) = %v", err)
	}
	if !strings.Contains(string(out), "replay stdout") {
		t.Fatalf("ReplayFlow output = %q", string(out))
	}
	if len(gotArgv) != 3 || gotArgv[0] != "custom-node" || !strings.HasSuffix(gotArgv[1], ".mjs") || !strings.HasSuffix(gotArgv[2], "repro.pw.json") {
		t.Fatalf("ReplayFlow argv = %q", gotArgv)
	}
	envJoined := strings.Join(gotEnv, "\n")
	for _, want := range []string{
		"AGY_TARGET_URL=http://127.0.0.1:3456",
		"AGY_ALLOWED_ORIGINS=http://127.0.0.1:3456,http://127.0.0.1:4000",
		"AGY_VIEWPORT=1440x900",
	} {
		if !strings.Contains(envJoined, want) {
			t.Errorf("ReplayFlow env missing %q:\n%s", want, envJoined)
		}
	}

	// Verify browser-diagnostics.json was scrubbed of userinfo, query strings, and credentials.
	diagBytes, err := os.ReadFile(filepath.Join(verifyDir, "logs", "browser-diagnostics.json"))
	if err != nil {
		t.Fatalf("read browser-diagnostics.json: %v", err)
	}
	diagText := string(diagBytes)
	if strings.Contains(diagText, "ghp_") || strings.Contains(diagText, "user:pass") || strings.Contains(diagText, "?token=") || strings.Contains(diagText, "?key=") || strings.Contains(diagText, "?x=1") {
		t.Fatalf("browser-diagnostics.json leaked secrets or query params:\n%s", diagText)
	}
	var diag browserDiagnostics
	if err := json.Unmarshal(diagBytes, &diag); err != nil {
		t.Fatalf("unmarshal scrubbed diagnostics: %v", err)
	}
	if diag.TargetURL != "http://127.0.0.1:3456/login" || len(diag.ConsoleErrors) != 1 || !strings.Contains(diag.ConsoleErrors[0], "[REDACTED:") {
		t.Fatalf("unexpected scrubbed diagnostics: %+v", diag)
	}

	// 2. Red replay (exit 1 -> deterministic failure, NOT ErrReplayInfra).
	writeDiag = false
	execErr = fakeExitError{code: 1}
	if _, err := sess.ReplayFlow(t.Context(), verifyDir, "repro.pw.json", false); err == nil || errors.Is(err, ErrReplayInfra) {
		t.Fatalf("ReplayFlow(exit 1) = %v, want non-infra failure", err)
	}

	// 3. Infra error (exit 2 -> ErrReplayInfra).
	execErr = fakeExitError{code: 2}
	if _, err := sess.ReplayFlow(t.Context(), verifyDir, "repro.pw.json", false); !errors.Is(err, ErrReplayInfra) {
		t.Fatalf("ReplayFlow(exit 2) = %v, want ErrReplayInfra", err)
	}

	// 4. Missing node binary -> ErrReplayInfra.
	execErr = exec.ErrNotFound
	if _, err := sess.ReplayFlow(t.Context(), verifyDir, "repro.pw.json", false); !errors.Is(err, ErrReplayInfra) {
		t.Fatalf("ReplayFlow(ErrNotFound) = %v, want ErrReplayInfra", err)
	}

	// 5. Off-origin flow file -> rejected before exec with ErrReplayInfra.
	if err := os.WriteFile(filepath.Join(verifyDir, "evil.pw.json"), []byte(offOriginFlow), 0o600); err != nil {
		t.Fatal(err)
	}
	execErr = nil
	if _, err := sess.ReplayFlow(t.Context(), verifyDir, "evil.pw.json", false); !errors.Is(err, ErrReplayInfra) {
		t.Fatalf("ReplayFlow(off-origin) = %v, want ErrReplayInfra", err)
	}

	// 6. Invalid relative path -> ErrReplayInfra.
	if _, err := sess.ReplayFlow(t.Context(), verifyDir, "../escape.pw.json", false); !errors.Is(err, ErrReplayInfra) {
		t.Fatalf("ReplayFlow(path escape) = %v, want ErrReplayInfra", err)
	}
}

func TestPlaywrightReplayScriptSyntaxCheck(t *testing.T) {
	t.Parallel()
	nodePath, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not available in PATH")
	}
	tmp := filepath.Join(t.TempDir(), "playwright_replay.mjs")
	if err := os.WriteFile(tmp, []byte(playwrightReplayScript), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.CommandContext(t.Context(), nodePath, "--check", tmp).CombinedOutput()
	if err != nil {
		t.Fatalf("node --check playwright_replay.mjs failed: %v\n%s", err, string(out))
	}
}

func TestPlaywrightProviderEdgeCases(t *testing.T) {
	t.Parallel()
	prov := playwrightProvider{}

	// validateFlowForSession falls back to structural ValidateFlow when target URL is empty.
	validFlow := `{"url":"/","steps":[{"action":"expect_visible","locator":{"text":"hi"}}]}`
	if err := prov.validateFlowForSession(validFlow, SessionConfig{}, DeviceInfo{}, false); err != nil {
		t.Fatalf("validateFlowForSession(empty URL) = %v", err)
	}

	// ReplayFlow infra error paths: missing verifyDir, missing flow file, missing target URL.
	if _, err := prov.ReplayFlow(t.Context(), SessionConfig{}, DeviceInfo{}, filepath.Join(t.TempDir(), "missing"), "repro.pw.json", false); !errors.Is(err, ErrReplayInfra) {
		t.Fatalf("ReplayFlow(missing dir) = %v, want ErrReplayInfra", err)
	}
	dir := t.TempDir()
	if _, err := prov.ReplayFlow(t.Context(), SessionConfig{}, DeviceInfo{}, dir, "missing.pw.json", false); !errors.Is(err, ErrReplayInfra) {
		t.Fatalf("ReplayFlow(missing file) = %v, want ErrReplayInfra", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "repro.pw.json"), []byte(validFlow), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := prov.ReplayFlow(t.Context(), SessionConfig{}, DeviceInfo{}, dir, "repro.pw.json", false); !errors.Is(err, ErrReplayInfra) {
		t.Fatalf("ReplayFlow(missing URL) = %v, want ErrReplayInfra", err)
	}

	// Real *exec.ExitError classification: exit 2 -> infra, exit 1 -> Red (not infra).
	if err := exec.CommandContext(t.Context(), "sh", "-c", "exit 2").Run(); !isPlaywrightReplayInfraErr(err) {
		t.Fatalf("exit 2 should be infra error: %v", err)
	}
	if err := exec.CommandContext(t.Context(), "sh", "-c", "exit 1").Run(); isPlaywrightReplayInfraErr(err) {
		t.Fatalf("exit 1 should not be infra error: %v", err)
	}

	// scrubBrowserDiagnostics handles missing files, directories, and corrupt JSON safely.
	scrubBrowserDiagnostics(filepath.Join(dir, "nonexistent.json"))
	scrubBrowserDiagnostics(dir)
	corrupt := filepath.Join(dir, "corrupt.json")
	if err := os.WriteFile(corrupt, []byte("{not-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	scrubBrowserDiagnostics(corrupt)
	if _, err := os.Stat(corrupt); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected corrupt diagnostics file removed, stat err = %v", err)
	}

	// scrubBrowserDiagnostics removes symlinks instead of following them.
	targetOutside := filepath.Join(t.TempDir(), "outside.json")
	if err := os.WriteFile(targetOutside, []byte(`{"target_url":"http://127.0.0.1:3000"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	linkPath := filepath.Join(dir, "link-diag.json")
	if err := os.Symlink(targetOutside, linkPath); err != nil {
		t.Fatal(err)
	}
	scrubBrowserDiagnostics(linkPath)
	if _, err := os.Lstat(linkPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected symlink diagnostics file removed, lstat err = %v", err)
	}

	// Oversized diagnostics shrink cleanly while staying valid JSON within limit.
	bigDiag := browserDiagnostics{TargetURL: "http://127.0.0.1:3000"}
	for i := 0; i < 600; i++ {
		bigDiag.ConsoleErrors = append(bigDiag.ConsoleErrors, strings.Repeat("e", 600))
	}
	bigBytes, err := json.Marshal(bigDiag)
	if err != nil {
		t.Fatal(err)
	}
	bigPath := filepath.Join(dir, "big-diag.json")
	if err := os.WriteFile(bigPath, bigBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	scrubBrowserDiagnostics(bigPath)
	bounded, err := os.ReadFile(bigPath)
	if err != nil {
		t.Fatalf("read bounded diagnostics: %v", err)
	}
	if len(bounded) > maxBrowserDiagnosticsBytes || !json.Valid(bounded) {
		t.Fatalf("bounded diagnostics len=%d valid=%t", len(bounded), json.Valid(bounded))
	}

	// scrubDiagURL strips queries on relative paths and handles empty strings.
	if scrubDiagURL("") != "" || scrubDiagURL("/api/orders?secret=123#frag") != "/api/orders" {
		t.Fatalf("unexpected scrubDiagURL results: %q", scrubDiagURL("/api/orders?secret=123#frag"))
	}
}
