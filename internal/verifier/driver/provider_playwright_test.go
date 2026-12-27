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
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/agy"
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

	// 2b. Setup failure (exit 3 -> ErrReplaySetupFailed, NOT ErrReplayInfra).
	execErr = fakeExitError{code: 3}
	if _, err := sess.ReplayFlow(t.Context(), verifyDir, "repro.pw.json", false); !errors.Is(err, ErrReplaySetupFailed) || errors.Is(err, ErrReplayInfra) {
		t.Fatalf("ReplayFlow(exit 3) = %v, want ErrReplaySetupFailed and not ErrReplayInfra", err)
	}

	// 3. Infra errors (exit 2, exit 4, uncoded spawn error -> ErrReplayInfra; canceled -> not ErrReplayInfra).
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"exit 2", fakeExitError{code: 2}, true},
		{"exit 4", fakeExitError{code: 4}, true},
		{"uncoded error", errors.New("launcher boom"), true},
		{"canceled", context.Canceled, false},
	} {
		execErr = tc.err
		_, gotErr := sess.ReplayFlow(t.Context(), verifyDir, "repro.pw.json", false)
		if errors.Is(gotErr, ErrReplayInfra) != tc.want {
			t.Fatalf("ReplayFlow(%s) = %v, want ErrReplayInfra=%t", tc.name, gotErr, tc.want)
		}
	}

	// 3b. Canceled context takes precedence even if subprocess exited 1.
	canceledCtx, cancelFn := context.WithCancel(t.Context())
	cancelFn()
	execErr = fakeExitError{code: 1}
	if _, err := sess.ReplayFlow(canceledCtx, verifyDir, "repro.pw.json", false); !errors.Is(err, context.Canceled) {
		t.Fatalf("ReplayFlow(canceled ctx + exit 1) = %v, want context.Canceled", err)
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
	policyIdx := strings.Index(playwrightReplayScript, `res.headers()["x-agy-policy-blocked"] === policyMarker`)
	authIdx := strings.Index(playwrightReplayScript, "diag.addAuthError(")
	if policyIdx < 0 || authIdx < 0 || policyIdx >= authIdx {
		t.Fatalf("expected x-agy-policy-blocked guard (%d) before diag.addAuthError (%d)", policyIdx, authIdx)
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

	// publishScrubbedBrowserDiagnostics clears stale published diagnostics when staging file is missing.
	dstDiag := filepath.Join(dir, "published-diag.json")
	if err := os.WriteFile(dstDiag, []byte(`{"target_url":"http://127.0.0.1:3000"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	publishScrubbedBrowserDiagnostics(filepath.Join(dir, "nonexistent.json"), dstDiag)
	if _, err := os.Stat(dstDiag); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected stale diagnostics cleared when staging file is missing, stat err = %v", err)
	}
	publishScrubbedBrowserDiagnostics(dir, dstDiag)
	corrupt := filepath.Join(dir, "corrupt.json")
	if err := os.WriteFile(corrupt, []byte("{not-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	publishScrubbedBrowserDiagnostics(corrupt, dstDiag)
	if _, err := os.Stat(dstDiag); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected corrupt diagnostics not published, stat err = %v", err)
	}

	// publishScrubbedBrowserDiagnostics refuses symlinks instead of following them.
	targetOutside := filepath.Join(t.TempDir(), "outside.json")
	if err := os.WriteFile(targetOutside, []byte(`{"target_url":"http://127.0.0.1:3000"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	linkPath := filepath.Join(dir, "link-diag.json")
	if err := os.Symlink(targetOutside, linkPath); err != nil {
		t.Fatal(err)
	}
	publishScrubbedBrowserDiagnostics(linkPath, dstDiag)
	if _, err := os.Lstat(dstDiag); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected symlink diagnostics not published, lstat err = %v", err)
	}

	// Oversized diagnostics shrink across every slice while staying valid JSON within limit.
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
	publishScrubbedBrowserDiagnostics(bigPath, dstDiag)
	bounded, err := os.ReadFile(dstDiag)
	if err != nil {
		t.Fatalf("read bounded diagnostics: %v", err)
	}
	if len(bounded) > maxBrowserDiagnosticsBytes || !json.Valid(bounded) {
		t.Fatalf("bounded diagnostics len=%d valid=%t", len(bounded), json.Valid(bounded))
	}
	tightDiag := browserDiagnostics{
		TargetURL:       "http://127.0.0.1:3000",
		PageErrors:      []string{strings.Repeat("p", 120), strings.Repeat("q", 120)},
		FailedRequests:  []browserRequestDiagnostic{{URL: "http://127.0.0.1:3000/a", Method: "GET", Status: 500}},
		BlockedRequests: []browserRequestDiagnostic{{URL: "https://evil.example/x", Method: "GET"}},
	}
	if out, ok := marshalBoundedDiagnostics(tightDiag, 220); !ok || len(out) > 220 || !json.Valid(out) {
		t.Fatalf("marshalBoundedDiagnostics(220) ok=%t len=%d", ok, len(out))
	}
	if _, ok := marshalBoundedDiagnostics(tightDiag, 10); ok {
		t.Fatal("expected marshalBoundedDiagnostics(10) to fail")
	}

	// NormalizeReproFlow relativizes absolute URLs matching the session's ephemeral target origin
	// across flow.url, goto, expect_url, and wait_for, while leaving non-target origins unchanged.
	absFlow := `{"url":"http://127.0.0.1:51234/orders?tab=open","steps":[{"action":"goto","url":"http://127.0.0.1:51234/orders/1#part%2Fone"},{"action":"wait_for","url":"http://127.0.0.1:51234/orders/1"},{"action":"expect_url","url":"http://127.0.0.1:51234/orders/1?ok=1"},{"action":"goto","url":"http://127.0.0.1:4000/keep"}]}`
	norm := prov.normalizeReproFlow(absFlow, SessionConfig{URL: "http://127.0.0.1:51234"}, DeviceInfo{Platform: uiverify.PlatformWeb, ID: "http://127.0.0.1:51234"})
	if strings.Contains(norm, "51234") || !strings.Contains(norm, `"/orders?tab=open"`) || !strings.Contains(norm, `"/orders/1#part%2Fone"`) || !strings.Contains(norm, `"/orders/1?ok=1"`) || !strings.Contains(norm, `"http://127.0.0.1:4000/keep"`) {
		t.Fatalf("normalizeReproFlow = %s", norm)
	}
	if got := prov.normalizeReproFlow(validFlow, SessionConfig{}, DeviceInfo{}); got != validFlow {
		t.Fatalf("normalizeReproFlow(empty target) changed flow: %s", got)
	}
	if got := prov.normalizeReproFlow("{bad", SessionConfig{URL: "http://127.0.0.1:51234"}, DeviceInfo{Platform: uiverify.PlatformWeb, ID: "http://127.0.0.1:51234"}); got != "{bad" {
		t.Fatalf("normalizeReproFlow(bad json) changed input: %s", got)
	}
	if got := (&Session{provider: maestroProvider{}}).NormalizeReproFlow("appId: x"); got != "appId: x" {
		t.Fatalf("Maestro NormalizeReproFlow = %q", got)
	}
	if got := newBGProcess([]string{"node"}, "", nil, nil); got == nil {
		t.Fatal("newBGProcess(nil) returned nil")
	}

	// scrubDiagURL strips queries on relative paths and handles empty strings; scrubDiagText strips embedded URL queries.
	if scrubDiagURL("") != "" || scrubDiagURL("/api/orders?secret=123#frag") != "/api/orders" {
		t.Fatalf("unexpected scrubDiagURL results: %q", scrubDiagURL("/api/orders?secret=123#frag"))
	}
	for _, tc := range []struct {
		name string
		raw  string
		want string
	}{
		{"lowercase http", "GET http://127.0.0.1:3000/cb?code=opaque123 failed", "http://127.0.0.1:3000/cb"},
		{"uppercase HTTPS", "GET HTTPS://127.0.0.1:3000/cb?code=opaque123 failed", "https://127.0.0.1:3000/cb"},
	} {
		got := scrubDiagText(tc.raw)
		if strings.Contains(got, "opaque123") {
			t.Fatalf("scrubDiagText(%s): leaked query parameter", tc.name)
		}
		if !strings.Contains(got, tc.want) {
			t.Fatalf("scrubDiagText(%s): missing scrubbed base URL %q", tc.name, tc.want)
		}
	}

	// webAllowedExecuteURLs derives exact host[:port] targets from web target + allowed origins, and nil for mobile.
	hosts, err := webAllowedExecuteURLs(
		SessionConfig{Platform: uiverify.PlatformWeb, URL: "http://127.0.0.1:49886", AllowedOrigins: []string{"http://127.0.0.1:4000", "http://127.0.0.1:49886"}},
		DeviceInfo{Platform: uiverify.PlatformWeb, ID: "http://127.0.0.1:49886"},
	)
	if err != nil || len(hosts) != 2 || hosts[0] != "127.0.0.1:49886" || hosts[1] != "127.0.0.1:4000" {
		t.Fatalf("webAllowedExecuteURLs = %v, %v", hosts, err)
	}
	if mobileHosts, err := webAllowedExecuteURLs(SessionConfig{Platform: uiverify.PlatformIOS}, DeviceInfo{Platform: uiverify.PlatformIOS}); err != nil || len(mobileHosts) != 0 {
		t.Fatalf("mobile webAllowedExecuteURLs = %v, %v", mobileHosts, err)
	}
	if emptyHosts, err := webAllowedExecuteURLs(SessionConfig{Platform: uiverify.PlatformWeb}, DeviceInfo{Platform: uiverify.PlatformWeb}); err != nil || len(emptyHosts) != 0 {
		t.Fatalf("empty target webAllowedExecuteURLs = %v, %v", emptyHosts, err)
	}
	if _, err := webAllowedExecuteURLs(SessionConfig{Platform: uiverify.PlatformWeb, URL: "http://169.254.169.254"}, DeviceInfo{Platform: uiverify.PlatformWeb, ID: "http://169.254.169.254"}); err == nil {
		t.Fatal("expected metadata host to fail webAllowedExecuteURLs")
	}
	badWebSess := &Session{
		cfg:    SessionConfig{Platform: uiverify.PlatformWeb, URL: "http://169.254.169.254"},
		device: DeviceInfo{Platform: uiverify.PlatformWeb, ID: "http://169.254.169.254"},
	}
	if _, err := badWebSess.RunMCPTurn(t.Context(), TurnRequest{VerifyDir: t.TempDir(), AllowedTools: []string{"playwright/browser_navigate"}}); err == nil {
		t.Fatal("expected metadata host to fail RunMCPTurn")
	}

	// WebM video validation, CollectArtifactsWithProvider, and syncEphemeralArtifactsWithVideo.
	validWebM := append([]byte{0x1a, 0x45, 0xdf, 0xa3}, make([]byte, 32)...)
	validMP4 := append([]byte{0x00, 0x00, 0x00, 0x18, 'f', 't', 'y', 'p'}, make([]byte, 24)...)
	if !hasVideoMagic(validWebM, ".webm") || hasVideoMagic([]byte("not-a-webm-file"), ".webm") || hasVideoMagic(validWebM, ".avi") {
		t.Fatal("unexpected hasVideoMagic results")
	}

	// Canonical recording.webm bad header warns and falls back to valid .playwright-mcp/video-1.webm;
	// too-short and oversized videos also emit warnings.
	src1 := t.TempDir()
	dst1 := t.TempDir()
	if err := os.MkdirAll(filepath.Join(src1, ".playwright-mcp"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src1, "recording.webm"), []byte("not-a-valid-webm-header"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src1, ".playwright-mcp", "00-tiny.webm"), []byte("short"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src1, ".playwright-mcp", "video-1.webm"), validWebM, 0o600); err != nil {
		t.Fatal(err)
	}
	warns := syncEphemeralArtifactsWithVideo(src1, dst1, uiverify.Limits{}, false, true, playwrightProvider{})
	joinedWarns := strings.Join(warns, "\n")
	if !strings.Contains(joinedWarns, "invalid webm header") || !strings.Contains(joinedWarns, "outside 12..") {
		t.Fatalf("expected invalid header and size warnings, got %v", warns)
	}
	manifest, cwarns, err := CollectArtifactsWithProvider(dst1, uiverify.Limits{}, false, playwrightProvider{})
	if err != nil || len(cwarns) != 0 || manifest.Video != "recording.webm" || manifest.VideoBytes != int64(len(validWebM)) {
		t.Fatalf("CollectArtifactsWithProvider(webm) = %+v warns=%v err=%v", manifest, cwarns, err)
	}

	// Oversized video triggers size-cap warning and leaves dst empty.
	srcBig := t.TempDir()
	dstBig := t.TempDir()
	if err := os.WriteFile(filepath.Join(srcBig, "recording.webm"), validWebM, 0o600); err != nil {
		t.Fatal(err)
	}
	if bigWarns := syncEphemeralArtifactsWithVideo(srcBig, dstBig, uiverify.Limits{}, false, true, playwrightProvider{}); len(bigWarns) != 0 {
		t.Fatalf("unexpected warnings for small valid video: %v", bigWarns)
	}
	if _, err := os.Stat(filepath.Join(dstBig, "recording.webm")); err != nil {
		t.Fatalf("expected canonical recording.webm synced: %v", err)
	}
	srcRoot, err := os.OpenRoot(srcBig)
	if err != nil {
		t.Fatal(err)
	}
	defer srcRoot.Close()
	dstRoot, err := os.OpenRoot(dstBig)
	if err != nil {
		t.Fatal(err)
	}
	defer dstRoot.Close()
	if err := streamCopyVideoAtomicRoot(srcRoot, dstRoot, "recording.webm", "recording.webm", ".webm", 16); err == nil {
		t.Fatal("expected streamCopyVideoAtomicRoot to reject video exceeding maxBytes")
	}
	if err := streamCopyVideoAtomicRoot(srcRoot, dstRoot, "missing.webm", "recording.webm", ".webm", 1024); err == nil {
		t.Fatal("expected streamCopyVideoAtomicRoot to fail on missing source")
	}

	// When recording.webm exists alongside another .webm, CollectArtifactsWithProvider prefers recording.webm.
	if err := os.WriteFile(filepath.Join(dst1, "aaa-other.webm"), validWebM, 0o600); err != nil {
		t.Fatal(err)
	}
	manifest2, _, err := CollectArtifactsWithProvider(dst1, uiverify.Limits{}, false, playwrightProvider{})
	if err != nil || manifest2.Video != "recording.webm" {
		t.Fatalf("expected preferred recording.webm, got %+v err=%v", manifest2, err)
	}

	// SyncVideo=false must not sync recording.webm (reserved harness artifact).
	src2 := t.TempDir()
	dst2 := t.TempDir()
	if err := os.WriteFile(filepath.Join(src2, "recording.webm"), validWebM, 0o600); err != nil {
		t.Fatal(err)
	}
	noVidWarns := syncEphemeralArtifactsWithVideo(src2, dst2, uiverify.Limits{}, false, false, playwrightProvider{})
	if len(noVidWarns) == 0 {
		t.Fatal("expected reserved harness artifact warning when syncVideo=false")
	}
	if _, err := os.Stat(filepath.Join(dst2, "recording.webm")); !os.IsNotExist(err) {
		t.Fatal("recording.webm must not sync when syncVideo=false")
	}

	// Later MCP retry replaces an earlier MCP recording.mp4 with fresh recording.webm and removes the stale peer.
	dst3 := t.TempDir()
	if err := os.WriteFile(filepath.Join(dst3, "recording.mp4"), validMP4, 0o600); err != nil {
		t.Fatal(err)
	}
	_ = syncEphemeralArtifactsWithVideo(src2, dst3, uiverify.Limits{}, false, true, playwrightProvider{})
	if _, err := os.Stat(filepath.Join(dst3, "recording.webm")); err != nil {
		t.Fatalf("expected retry MCP recording.webm to replace earlier MCP recording.mp4: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dst3, "recording.mp4")); !os.IsNotExist(err) {
		t.Fatal("expected stale earlier MCP recording.mp4 to be removed after recording.webm replaced it")
	}

	// Harness-owned recording on Session suppresses ephemeral video syncing even if SyncVideo=true.
	harnessSess := &Session{provider: playwrightProvider{}, harnessRecorded: true}
	if !harnessSess.hasHarnessRecording() {
		t.Fatal("expected hasHarnessRecording() = true when harnessRecorded is set")
	}
	if got := harnessSess.FlowExtensions(); len(got) != 1 || got[0] != ".pw.json" {
		t.Fatalf("FlowExtensions() = %v, want [.pw.json]", got)
	}
	if (&Session{}).hasHarnessRecording() {
		t.Fatal("expected hasHarnessRecording() = false on fresh session")
	}
	if got := (&Session{}).NormalizeReproFlow("flow"); got != "flow" {
		t.Fatalf("NormalizeReproFlow(default) = %q, want flow", got)
	}

	// Valid recording.mp4 replaces stale recording.webm, and non-preferred precedes preferred in sort.
	srcMP4 := t.TempDir()
	dstMP4 := t.TempDir()
	if err := os.WriteFile(filepath.Join(srcMP4, "aaa-extra.mp4"), validMP4, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcMP4, "recording.mp4"), validMP4, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dstMP4, "recording.webm"), validWebM, 0o600); err != nil {
		t.Fatal(err)
	}
	if w := syncEphemeralArtifactsWithVideo(srcMP4, dstMP4, uiverify.Limits{}, false, true, playwrightProvider{}); len(w) != 0 {
		t.Fatalf("unexpected warnings syncing recording.mp4: %v", w)
	}
	if _, err := os.Stat(filepath.Join(dstMP4, "recording.mp4")); err != nil {
		t.Fatalf("expected recording.mp4 synced: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dstMP4, "recording.webm")); !os.IsNotExist(err) {
		t.Fatal("expected stale recording.webm removed after recording.mp4 synced")
	}

	// All invalid video candidates return warnings and leave dst empty.
	srcBad := t.TempDir()
	dstBad := t.TempDir()
	if err := os.WriteFile(filepath.Join(srcBad, "bad.webm"), []byte("not-a-valid-webm-header"), 0o600); err != nil {
		t.Fatal(err)
	}
	if w := syncEphemeralArtifactsWithVideo(srcBad, dstBad, uiverify.Limits{}, false, true, playwrightProvider{}); len(w) == 0 {
		t.Fatal("expected warning when all video candidates are invalid")
	}

	// CollectArtifactsWithProvider skips invalid .webm header with a warning.
	dstInvalid := t.TempDir()
	if err := os.WriteFile(filepath.Join(dstInvalid, "recording.webm"), []byte("not-a-valid-webm-header"), 0o600); err != nil {
		t.Fatal(err)
	}
	badManifest, badWarns, err := CollectArtifactsWithProvider(dstInvalid, uiverify.Limits{}, false, playwrightProvider{})
	if err != nil || badManifest.Video != "" || len(badWarns) == 0 {
		t.Fatalf("expected CollectArtifactsWithProvider to skip invalid webm, got %+v warns=%v err=%v", badManifest, badWarns, err)
	}
}

func TestRunMCPTurnPlaywrightSyncsWebMVideo(t *testing.T) {
	t.Parallel()
	validWebM := append([]byte{0x1a, 0x45, 0xdf, 0xa3}, make([]byte, 32)...)

	var sawProgress string
	verifyDir := t.TempDir()
	sess := &Session{
		provider: playwrightProvider{},
		platform: webPlatform{},
		device:   DeviceInfo{Platform: uiverify.PlatformWeb, ID: "http://127.0.0.1:4100"},
		cfg: SessionConfig{
			Provider: uiverify.ProviderPlaywright,
			Platform: uiverify.PlatformWeb,
			URL:      "http://127.0.0.1:4100",
			Now:      func() time.Time { return time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC) },
			RunAgy: func(_ context.Context, _ agy.Runner, workDir, _ string) (agy.Run, error) {
				if err := os.WriteFile(filepath.Join(workDir, "recording.webm"), validWebM, 0o600); err != nil {
					return agy.Run{}, err
				}
				return agy.Run{}, nil
			},
		},
	}

	res, err := sess.RunMCPTurn(context.Background(), TurnRequest{
		VerifyDir:        verifyDir,
		Prompt:           "verify web app",
		AllowedTools:     []string{"playwright/browser_navigate", "playwright/browser_start_video", "playwright/browser_stop_video"},
		AllowReadWorkDir: true,
		SyncVideo:        true,
		OnProgress: func(p agy.TurnProgress) {
			sawProgress = p.ToolName
		},
	})
	if err != nil {
		t.Fatalf("RunMCPTurn(playwright): %v", err)
	}
	if sawProgress != "playwright/browser_navigate" {
		t.Fatalf("OnProgress tool = %q, want playwright/browser_navigate", sawProgress)
	}
	if len(res.SyncWarnings) != 0 {
		t.Fatalf("unexpected SyncWarnings: %v", res.SyncWarnings)
	}
	if _, err := os.Stat(filepath.Join(verifyDir, "recording.webm")); err != nil {
		t.Fatalf("expected recording.webm synced to verifyDir: %v", err)
	}

	// With harnessRecorded=true on the session, SyncVideo=true must NOT overwrite/sync recording.webm.
	verifyDir2 := t.TempDir()
	sess.harnessRecorded = true
	res2, err := sess.RunMCPTurn(context.Background(), TurnRequest{
		VerifyDir:        verifyDir2,
		Prompt:           "verify web app",
		AllowedTools:     []string{"playwright/browser_navigate"},
		AllowReadWorkDir: true,
		SyncVideo:        true,
	})
	if err != nil {
		t.Fatalf("RunMCPTurn(harnessRecorded): %v", err)
	}
	if len(res2.SyncWarnings) == 0 {
		t.Fatal("expected reserved harness artifact warning when harnessRecorded=true")
	}
	if _, err := os.Stat(filepath.Join(verifyDir2, "recording.webm")); !os.IsNotExist(err) {
		t.Fatal("expected recording.webm NOT synced when harnessRecorded=true")
	}
}

func TestPlaywrightPromptHintsNoDuplicateScreenshotRead(t *testing.T) {
	t.Parallel()
	hints := (playwrightProvider{}).PromptHints()
	if !strings.Contains(hints.VerifyEvidence, "do not call `read_file`") {
		t.Fatalf("VerifyEvidence should forbid duplicate read_file on inline screenshot:\n%s", hints.VerifyEvidence)
	}
	if !strings.Contains(hints.ReproEvidence, "do not call `read_file`") {
		t.Fatalf("ReproEvidence should forbid duplicate read_file on inline screenshot:\n%s", hints.ReproEvidence)
	}
}

func TestDefaultStartCapturesBackgroundOutput(t *testing.T) {
	t.Parallel()
	verifyDir := t.TempDir()
	logsDir := filepath.Join(verifyDir, "logs")
	if err := os.MkdirAll(logsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	proc, err := defaultStart(t.Context(), verifyDir, nil, []string{"sh", "-c", "echo boot-ok; echo err-line >&2; sleep 0.1"})
	if err != nil {
		t.Fatalf("defaultStart = %v", err)
	}
	logPath := filepath.Join(logsDir, "start-1.log")
	bg := newBGProcess([]string{"sh"}, logPath, proc, func() {})
	<-bg.done
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read start-1.log: %v", err)
	}
	text := string(data)
	if !strings.Contains(text, "boot-ok") || !strings.Contains(text, "err-line") {
		t.Fatalf("start-1.log missing captured output:\n%s", text)
	}
	if tail := bg.outputTail(); !strings.Contains(tail, "err-line") {
		t.Fatalf("outputTail = %q, want stderr tail", tail)
	}
	if sum := bg.exitSummary(errors.New("exit status 2")); !strings.Contains(sum, "exit status 2") || !strings.Contains(sum, "err-line") {
		t.Fatalf("exitSummary = %q", sum)
	}
	sess := &Session{bgProcs: []*bgProcess{bg, newBGProcess([]string{"noop"}, logPath, nil, nil)}}
	sess.FlushBackgroundLogs()
	var nilProc *osRunningProc
	if o, e := nilProc.Output(); o != nil || e != nil {
		t.Fatalf("nil osRunningProc.Output = %v, %v", o, e)
	}
	var nilBG *bgProcess
	nilBG.flushLog()
	if nilBG.outputTail() != "" {
		t.Fatal("nil bgProcess.outputTail should be empty")
	}
	if sum := newBGProcess([]string{"noop"}, "", nil, nil).exitSummary(nil); !strings.Contains(sum, "status 0") {
		t.Fatalf("noop exitSummary = %q", sum)
	}
	// Stdout-only fallback and truncation in outputTail.
	outProc, err := defaultStart(t.Context(), verifyDir, nil, []string{"sh", "-c", "printf '%500s' x"})
	if err != nil {
		t.Fatalf("defaultStart stdout-only = %v", err)
	}
	bgOut := newBGProcess([]string{"sh"}, "", outProc, func() {})
	<-bgOut.done
	if tail := bgOut.outputTail(); len(tail) > bgExitTailBytes {
		t.Fatalf("expected outputTail truncated to %d bytes, got %d", bgExitTailBytes, len(tail))
	}
}

func TestPlaywrightSetupStepsNormalizationAndAuthNotFoundDiagnostics(t *testing.T) {
	t.Parallel()
	prov := playwrightProvider{}
	raw := `{"url":"http://127.0.0.1:4123/login","setup_steps":[{"action":"goto","url":"http://127.0.0.1:4123/seed?x=1#top"},{"action":"goto","url":"http://127.0.0.1:4999/other"}],"steps":[{"action":"goto","url":"http://127.0.0.1:4123/app"},{"action":"expect_visible","locator":{"text":"Ready"}}]}`
	got := prov.normalizeReproFlow(raw, SessionConfig{URL: "http://127.0.0.1:4123"}, DeviceInfo{ID: "http://127.0.0.1:4123"})
	flow, err := uiverify.ParsePlaywrightFlow(got)
	if err != nil {
		t.Fatalf("ParsePlaywrightFlow(normalized) = %v\n%s", err, got)
	}
	if flow.URL != "/login" {
		t.Fatalf("flow.URL = %q, want /login", flow.URL)
	}
	if len(flow.SetupSteps) != 2 || flow.SetupSteps[0].URL != "/seed?x=1#top" || flow.SetupSteps[1].URL != "http://127.0.0.1:4999/other" {
		t.Fatalf("unexpected normalized SetupSteps: %+v", flow.SetupSteps)
	}
	if len(flow.Steps) != 2 || flow.Steps[0].URL != "/app" {
		t.Fatalf("unexpected normalized Steps: %+v", flow.Steps)
	}

	// AuthErrors and NotFoundNavigations must be scrubbed of userinfo, query params, and secrets, and capped.
	dir := t.TempDir()
	fakeTok := "ghp_" + strings.Repeat("c", 36)
	src := filepath.Join(dir, "raw-diag.json")
	dst := filepath.Join(dir, "pub-diag.json")
	rawDiag := `{
		"target_url": "http://127.0.0.1:4123/app",
		"auth_errors": [{"url": "http://u:p@127.0.0.1:4123/api/me?token=` + fakeTok + `", "method": "GET", "status": 401, "failure": "expired ` + fakeTok + `"}],
		"not_found_navigations": [{"url": "http://127.0.0.1:4123/v2/missing?secret=` + fakeTok + `", "method": "GET", "status": 404}]
	}`
	if err := os.WriteFile(src, []byte(rawDiag), 0o600); err != nil {
		t.Fatal(err)
	}
	publishScrubbedBrowserDiagnostics(src, dst)
	data, err := os.ReadFile(dst)
	if err != nil {
		t.Fatalf("read published diag: %v", err)
	}
	text := string(data)
	if strings.Contains(text, fakeTok) || strings.Contains(text, "u:p@") || strings.Contains(text, "?token=") || strings.Contains(text, "?secret=") {
		t.Fatalf("published diag leaked secret or query/userinfo:\n%s", text)
	}
	var diag browserDiagnostics
	if err := json.Unmarshal(data, &diag); err != nil {
		t.Fatalf("unmarshal diag: %v", err)
	}
	if len(diag.AuthErrors) != 1 || diag.AuthErrors[0].URL != "http://127.0.0.1:4123/api/me" || diag.AuthErrors[0].Status != 401 || !strings.Contains(diag.AuthErrors[0].Failure, "[REDACTED:") {
		t.Fatalf("unexpected AuthErrors: %+v", diag.AuthErrors)
	}
	if len(diag.NotFoundNavigations) != 1 || diag.NotFoundNavigations[0].URL != "http://127.0.0.1:4123/v2/missing" || diag.NotFoundNavigations[0].Status != 404 {
		t.Fatalf("unexpected NotFoundNavigations: %+v", diag.NotFoundNavigations)
	}
}
