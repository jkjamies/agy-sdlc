package run

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/agy"
	"github.com/jkjamies/agy-sdlc/internal/platform/gitx"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
	"github.com/jkjamies/agy-sdlc/internal/validator/validator"
	"github.com/jkjamies/agy-sdlc/internal/verifier/driver"
	"github.com/jkjamies/agy-sdlc/internal/verifier/verifier"
)

type stubUIVerifier struct {
	calls int
	resps []validator.UIVerifyResponse
}

func (s *stubUIVerifier) VerifyUI(_ context.Context, _ validator.UIVerifyRequest) (validator.UIVerifyResponse, error) {
	i := s.calls
	s.calls++
	if i < len(s.resps) {
		return s.resps[i], nil
	}
	return validator.UIVerifyResponse{}, nil
}

func TestExecuteRunsUIVerifierFixRoundAndRecordsTelemetry(t *testing.T) {
	t.Parallel()
	verifyStageDir, err := MakeVerifyDir()
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(verifyStageDir)

	tk := newTask()
	tk.VerifyModel = "gemini-4-hydrogen-high"
	tk.VerificationPlan = &uiverify.Plan{
		Summary: "Verify login",
		Scenarios: []uiverify.Scenario{{
			ID:       "V1",
			Title:    "Sign in",
			Kind:     uiverify.ScenarioHappyPath,
			Steps:    []string{"Tap Sign In"},
			Expected: []string{"Home screen appears"},
		}},
	}

	agent := &fakeAgent{
		t: t,
		steps: []step{
			{edit: write("site.txt", "round 1\n"), outcome: "done"},
			{edit: write("site.txt", "round 2\n"), outcome: "done"},
		},
	}
	ui := &stubUIVerifier{
		resps: []validator.UIVerifyResponse{
			{
				Result: uiverify.Result{
					Provider: uiverify.ProviderMaestro,
					Platform: uiverify.PlatformIOS,
					Phase:    uiverify.PhaseVerify,
					Status:   uiverify.StatusFailed,
					Summary:  "Button unresponsive",
					Criteria: []uiverify.CriterionVerdict{{ID: "V1", Status: uiverify.StatusFailed, Observed: "Nothing happened"}},
				},
				Usage:   task.Usage{Input: 250, Output: 50},
				Elapsed: 3 * time.Second,
			},
			{
				Result: uiverify.Result{
					Provider: uiverify.ProviderMaestro,
					Platform: uiverify.PlatformIOS,
					Phase:    uiverify.PhaseVerify,
					Status:   uiverify.StatusPassed,
					Summary:  "Home screen appeared",
					Criteria: []uiverify.CriterionVerdict{{ID: "V1", Status: uiverify.StatusPassed, Observed: "Home visible"}},
				},
				Usage:   task.Usage{Input: 200, Output: 40},
				Elapsed: 2 * time.Second,
			},
		},
	}

	cfg := config()
	cfg.CodeRabbitOff = true
	cfg.UIVerify = &repoconfig.UIVerifyConfig{
		Provider: uiverify.ProviderMaestro,
		Platform: uiverify.PlatformIOS,
		AppID:    "com.example.app",
		Mode:     uiverify.ModeGate,
	}

	ly := layout.Layout{Work: t.TempDir(), State: t.TempDir()}
	d := newDeps(t, agent, &fakeReviewer{}, checkScript{})
	d.UIVerifier = ui
	d.VerifyStageDir = verifyStageDir
	res, err := Execute(t.Context(), tk, cfg, ly, d)
	if err != nil {
		t.Fatalf("Execute = %v", err)
	}
	if res.Outcome != task.Unreviewed {
		t.Fatalf("outcome = %q (%s), want unreviewed", res.Outcome, res.Reason)
	}
	if ui.calls != 2 || len(agent.prompts) != 2 {
		t.Fatalf("ui.calls=%d agent turns=%d, want 2 and 2", ui.calls, len(agent.prompts))
	}
	if res.UIVerification == nil || res.UIVerification.Status != uiverify.StatusPassed {
		t.Fatalf("UIVerification = %+v, want passed", res.UIVerification)
	}
	if res.VerifySeconds < 4.9 || res.VerifyUsage.Input != 450 || res.VerifyUsage.Output != 90 {
		t.Fatalf("verify telemetry: sec=%v usage=%+v", res.VerifySeconds, res.VerifyUsage)
	}
}

func TestRunnerUIVerifierVerifyUIAndSessionReuse(t *testing.T) {
	t.Parallel()
	outDir := t.TempDir()
	recOff := false
	openCalls := 0
	verifyCalls := 0
	var gotRecordVideo bool
	var gotModel string

	fakeSess := &driver.Session{}
	u := &runnerUIVerifier{
		t: task.Task{
			ID:          "UI-2",
			VerifyModel: "gemini-4-hydrogen-high",
			Ticket:      task.Ticket{Key: "UI-2", Title: "Login", Body: "Fix button"},
		},
		cfg: repoconfig.Config{
			UIVerify: &repoconfig.UIVerifyConfig{
				Provider:    uiverify.ProviderMaestro,
				Platform:    uiverify.PlatformIOS,
				AppID:       "com.example.app",
				MCPServer:   "maestro-alt",
				RecordVideo: &recOff,
			},
		},
		global: uiverify.GlobalConfig{
			MCPServer:    "maestro",
			AllowedTools: []string{"tap"},
		},
		outDir: outDir,
		openSessionFn: func(_ context.Context, _ driver.SessionConfig) (*driver.Session, error) {
			openCalls++
			return fakeSess, nil
		},
		verifyFn: func(_ context.Context, req verifier.Request) (verifier.Response, error) {
			verifyCalls++
			gotRecordVideo = req.RecordVideo
			gotModel = req.Model
			return verifier.Response{
				Result:  uiverify.Result{Status: uiverify.StatusPassed},
				Usage:   agy.Usage{InputTokens: 120, OutputTokens: 30, ThinkingTokens: 10, CacheReadTokens: 40},
				Elapsed: 2 * time.Second,
			}, nil
		},
	}

	if got := u.verifyDir(); got != filepath.Join(outDir, "verify") {
		t.Fatalf("verifyDir = %q", got)
	}
	if tools := u.effectiveTools(u.cfg.UIVerify); len(tools) != 1 || tools[0] != "maestro-alt/tap" {
		t.Fatalf("effectiveTools = %v", tools)
	}
	resp, err := u.VerifyUI(t.Context(), validator.UIVerifyRequest{Attempt: 1})
	if err != nil {
		t.Fatalf("VerifyUI #1 = %v", err)
	}
	if resp.Result.Status != uiverify.StatusPassed || resp.Usage.Input != 120 || gotRecordVideo || gotModel != "gemini-4-hydrogen-high" {
		t.Fatalf("unexpected VerifyUI #1: resp=%+v rec=%v model=%q", resp, gotRecordVideo, gotModel)
	}
	// Second call reuses the already-open session.
	if _, err := u.VerifyUI(t.Context(), validator.UIVerifyRequest{Attempt: 2}); err != nil {
		t.Fatalf("VerifyUI #2 = %v", err)
	}
	if openCalls != 1 || verifyCalls != 2 {
		t.Fatalf("openCalls=%d verifyCalls=%d, want 1 and 2", openCalls, verifyCalls)
	}
	// Verify error propagation.
	u.verifyFn = func(_ context.Context, _ verifier.Request) (verifier.Response, error) {
		return verifier.Response{}, errors.New("verify boom")
	}
	if _, err := u.VerifyUI(t.Context(), validator.UIVerifyRequest{Attempt: 3}); err == nil {
		t.Fatal("expected verify error")
	}
	// Close with active session clears it cleanly.
	u.Close(t.Context())
	u.Close(t.Context())

	// Session open error propagates.
	u.openSessionFn = func(_ context.Context, _ driver.SessionConfig) (*driver.Session, error) {
		return nil, errors.New("open boom")
	}
	if _, err := u.VerifyUI(t.Context(), validator.UIVerifyRequest{Attempt: 1}); err == nil {
		t.Fatal("expected openSession error")
	}

	// Disabled UIVerify returns zero without opening a session.
	u.cfg.UIVerify = nil
	if r, err := u.VerifyUI(t.Context(), validator.UIVerifyRequest{Attempt: 1}); err != nil || r.Result.Status != "" {
		t.Fatalf("disabled VerifyUI = %+v, %v", r, err)
	}
}

func TestNewRunnerWiresDefaultRunnerUIVerifierAndStageFeedback(t *testing.T) {
	t.Parallel()
	ly := layout.Layout{Work: t.TempDir(), State: t.TempDir()}
	tk := newTask()
	tk.VerificationPlan = &uiverify.Plan{
		Summary: "Verify UI",
		Scenarios: []uiverify.Scenario{{
			ID: "V1", Title: "Open", Kind: uiverify.ScenarioHappyPath,
			Steps: []string{"Launch"}, Expected: []string{"Visible"},
		}},
	}
	cfg := config()
	cfg.UIVerify = &repoconfig.UIVerifyConfig{
		Provider: uiverify.ProviderMaestro,
		Platform: uiverify.PlatformIOS,
		AppID:    "com.example.app",
	}
	d := newDeps(t, &fakeAgent{t: t}, &fakeReviewer{}, checkScript{})
	d.VerifierConfig = &uiverify.GlobalConfig{MCPServer: "maestro"}
	d.VerifyStageDir = t.TempDir()

	r := newRunner(tk, cfg, ly.For(tk.ID), d)
	if r.uiCloser == nil || r.val.UIVerifier == nil {
		t.Fatalf("expected default runnerUIVerifier and uiCloser to be wired")
	}
	r.uiCloser(t.Context())
	if staged := r.val.StageVerifyFeedback(uiverify.Result{}); len(staged) != 0 {
		t.Fatalf("expected empty staged screenshots, got %v", staged)
	}

	// Two-user worker fallback: when Deps.VerifierConfig is nil, Task.VerifierConfig is honored.
	d2 := newDeps(t, &fakeAgent{t: t}, &fakeReviewer{}, checkScript{})
	tk2 := tk
	tk2.VerifierConfig = &uiverify.GlobalConfig{MCPServer: "maestro-task", AllowedTools: []string{"run"}}
	r2 := newRunner(tk2, cfg, ly.For(tk2.ID), d2)
	rv, ok := r2.val.UIVerifier.(*runnerUIVerifier)
	if !ok || rv.global.MCPServer != "maestro-task" {
		t.Fatalf("runnerUIVerifier global = %+v, want maestro-task from Task.VerifierConfig", rv)
	}

	// Execute runs the deferred bounded-timeout uiCloser when default runnerUIVerifier is wired.
	ly3 := layout.Layout{Work: t.TempDir(), State: t.TempDir()}
	d3 := newDeps(t, &fakeAgent{t: t}, &fakeReviewer{}, checkScript{})
	d3.Clone = func(_ context.Context, _, _ string, _ gitx.Repo) error {
		return errors.New("stop after wiring uiCloser")
	}
	res3, err3 := Execute(t.Context(), tk2, cfg, ly3, d3)
	if err3 != nil || res3.Outcome != task.Failed {
		t.Fatalf("Execute(uiCloser path) = %+v, %v; want Failed", res3, err3)
	}
}

func TestRunnerUIVerifierPlaywrightToolsAndWebTarget(t *testing.T) {
	t.Parallel()
	var gotSessCfg driver.SessionConfig
	var gotReq verifier.Request

	fakeSess := &driver.Session{}
	u := &runnerUIVerifier{
		t: task.Task{
			ID:     "WEB-9",
			Ticket: task.Ticket{Key: "WEB-9", Title: "Fix checkout button"},
		},
		cfg: repoconfig.Config{
			UIVerify: &repoconfig.UIVerifyConfig{
				Provider:       uiverify.ProviderPlaywright,
				Platform:       uiverify.PlatformWeb,
				URL:            "http://127.0.0.1:$AGY_TARGET_PORT",
				AllowedOrigins: []string{"http://127.0.0.1:4000"},
				Viewport:       "1440x900",
			},
		},
		global: uiverify.GlobalConfig{
			// Legacy Maestro fields must not bleed into Playwright.
			MCPServer:    "maestro-legacy",
			AllowedTools: []string{"run"},
			Providers: map[string]uiverify.ProviderConfig{
				uiverify.ProviderPlaywright: {
					MCPServer:    "pw-custom",
					AllowedTools: []string{"browser_navigate", "browser_click"},
				},
			},
		},
		outDir: t.TempDir(),
		openSessionFn: func(_ context.Context, cfg driver.SessionConfig) (*driver.Session, error) {
			gotSessCfg = cfg
			return fakeSess, nil
		},
		verifyFn: func(_ context.Context, req verifier.Request) (verifier.Response, error) {
			gotReq = req
			return verifier.Response{Result: uiverify.Result{Status: uiverify.StatusPassed}}, nil
		},
	}

	if _, err := u.VerifyUI(t.Context(), validator.UIVerifyRequest{Attempt: 1}); err != nil {
		t.Fatalf("VerifyUI(playwright) = %v", err)
	}
	if gotSessCfg.Provider != uiverify.ProviderPlaywright || gotSessCfg.Platform != uiverify.PlatformWeb || gotSessCfg.Viewport != "1440x900" {
		t.Fatalf("SessionConfig = %+v", gotSessCfg)
	}
	if len(gotSessCfg.AllowedOrigins) != 1 || gotSessCfg.AllowedOrigins[0] != "http://127.0.0.1:4000" {
		t.Fatalf("SessionConfig.AllowedOrigins = %v", gotSessCfg.AllowedOrigins)
	}
	if len(gotReq.AllowedTools) != 2 || gotReq.AllowedTools[0] != "pw-custom/browser_navigate" || gotReq.AllowedTools[1] != "pw-custom/browser_click" {
		t.Fatalf("AllowedTools = %v, want pw-custom Playwright tools", gotReq.AllowedTools)
	}
	if gotReq.Target.Viewport != "1440x900" || len(gotReq.Target.AllowedOrigins) != 1 {
		t.Fatalf("Target = %+v", gotReq.Target)
	}

	// setOutDir retargets verifyDir and reproDir to the active resume stage directory.
	stageOut := t.TempDir()
	u.setOutDir(stageOut)
	if got := u.verifyDir(); got != filepath.Join(stageOut, "verify") {
		t.Fatalf("verifyDir() after setOutDir = %q, want %q", got, filepath.Join(stageOut, "verify"))
	}
	if got := u.reproDir(); got != filepath.Join(stageOut, "repro") {
		t.Fatalf("reproDir() after setOutDir = %q, want %q", got, filepath.Join(stageOut, "repro"))
	}
}

func TestRunnerUIVerifierWiresSandboxChecksToTargetCommands(t *testing.T) {
	t.Parallel()
	fakeSess := &driver.Session{}
	var gotVerifyTarget, gotReproTarget driver.TargetConfig
	sandboxCalled := false
	wrap := func(argv []string) ([]string, error) {
		sandboxCalled = true
		return append([]string{"sandbox-exec", "--"}, argv...), nil
	}
	u := &runnerUIVerifier{
		t: task.Task{ID: "SB-1", Ticket: task.Ticket{Key: "SB-1", Title: "Sandboxed UI"}},
		cfg: repoconfig.Config{
			SandboxChecks: true,
			UIVerify: &repoconfig.UIVerifyConfig{
				Provider: uiverify.ProviderPlaywright,
				Platform: uiverify.PlatformWeb,
				URL:      "http://127.0.0.1:3000",
				Start:    []repoconfig.Command{{"npm", "start"}},
			},
		},
		outDir:          t.TempDir(),
		sandboxChecksFn: wrap,
		openSessionFn:   func(context.Context, driver.SessionConfig) (*driver.Session, error) { return fakeSess, nil },
		verifyFn: func(_ context.Context, req verifier.Request) (verifier.Response, error) {
			gotVerifyTarget = req.Target
			return verifier.Response{Result: uiverify.Result{Status: uiverify.StatusPassed}}, nil
		},
		reproFn: func(_ context.Context, req verifier.ReproRequest) (verifier.ReproResponse, error) {
			gotReproTarget = req.Target
			return verifier.ReproResponse{Result: uiverify.ReproResult{Status: uiverify.ReproStatusReproduced}}, nil
		},
	}

	if _, err := u.VerifyUI(t.Context(), validator.UIVerifyRequest{Attempt: 1}); err != nil {
		t.Fatalf("VerifyUI = %v", err)
	}
	if _, err := u.ReproduceUI(t.Context(), "deadbeef"); err != nil {
		t.Fatalf("ReproduceUI = %v", err)
	}
	if gotVerifyTarget.Sandbox == nil || gotReproTarget.Sandbox == nil {
		t.Fatalf("Target.Sandbox not wired: verify=%v repro=%v", gotVerifyTarget.Sandbox != nil, gotReproTarget.Sandbox != nil)
	}
	wrapped, err := gotVerifyTarget.Sandbox([]string{"npm", "start"})
	if err != nil || !sandboxCalled || len(wrapped) != 4 || wrapped[0] != "sandbox-exec" {
		t.Fatalf("Target.Sandbox() = (%v, %v), called=%v", wrapped, err, sandboxCalled)
	}

	// SandboxChecks without a Sandbox function fails closed.
	u.sandboxChecksFn = nil
	if _, err := u.VerifyUI(t.Context(), validator.UIVerifyRequest{Attempt: 1}); err != nil {
		t.Fatalf("VerifyUI(nil sandbox fn) = %v", err)
	}
	if gotVerifyTarget.Sandbox == nil {
		t.Fatal("expected fail-closed Sandbox wrapper when SandboxChecks=true and sandboxChecksFn=nil")
	}
	if _, err := gotVerifyTarget.Sandbox([]string{"npm", "start"}); err == nil {
		t.Fatal("fail-closed Sandbox wrapper succeeded; want error")
	}

	// SandboxChecks disabled leaves Target.Sandbox nil.
	u.cfg.SandboxChecks = false
	if _, err := u.VerifyUI(t.Context(), validator.UIVerifyRequest{Attempt: 1}); err != nil {
		t.Fatalf("VerifyUI(SandboxChecks=false) = %v", err)
	}
	if gotVerifyTarget.Sandbox != nil {
		t.Fatal("expected nil Target.Sandbox when SandboxChecks=false")
	}
}
