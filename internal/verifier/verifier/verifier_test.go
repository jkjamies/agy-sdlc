package verifier

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/agy"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
	"github.com/jkjamies/agy-sdlc/internal/verifier/driver"
)

type stubProc struct {
	ch chan error
}

func newStubProc() *stubProc { return &stubProc{ch: make(chan error, 1)} }
func (p *stubProc) Signal(os.Signal) error {
	select {
	case p.ch <- nil:
	default:
	}
	return nil
}
func (p *stubProc) Wait() error { return <-p.ch }
func (p *stubProc) Kill() error {
	select {
	case p.ch <- nil:
	default:
	}
	return nil
}

func samplePNG() []byte {
	return []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 0}
}

func sampleMP4() []byte {
	return []byte{0x00, 0x00, 0x00, 0x18, 'f', 't', 'y', 'p', 'i', 's', 'o', 'm', 0, 0, 0, 0}
}

func samplePlan() *uiverify.Plan {
	return &uiverify.Plan{
		Summary: "Verify sign-in screen works end to end.",
		Scenarios: []uiverify.Scenario{
			{
				ID:       "V1",
				Title:    "Valid sign in",
				Kind:     uiverify.ScenarioHappyPath,
				Steps:    []string{"Enter email and password", "Tap Sign In"},
				Expected: []string{"Home dashboard appears"},
			},
			{
				ID:       "V2",
				Title:    "Invalid password error",
				Kind:     uiverify.ScenarioEdgeCase,
				Steps:    []string{"Enter wrong password", "Tap Sign In"},
				Expected: []string{"Inline error message shown"},
			},
		},
	}
}

func makeSessionConfig(t *testing.T, reply string, capturedPrompt *string, saveArtifact string) driver.SessionConfig {
	t.Helper()
	simJSON := `{"devices":{"com.apple.CoreSimulator.SimRuntime.iOS-18-2":[{"udid":"UDID-1","name":"iPhone 16","state":"Booted","isAvailable":true}]}}`
	return driver.SessionConfig{
		Platform: uiverify.PlatformIOS,
		Exec: func(_ context.Context, _ string, _, argv []string) ([]byte, []byte, error) {
			if len(argv) >= 3 && argv[2] == "list" {
				return []byte(simJSON), nil, nil
			}
			if len(argv) >= 5 && argv[2] == "io" && argv[4] == "screenshot" {
				_ = os.WriteFile(argv[5], samplePNG(), 0o600)
				return nil, nil, nil
			}
			return nil, nil, nil
		},
		Start: func(_ context.Context, verifyDir string, _, argv []string) (driver.RunningProc, error) {
			if slices.Contains(argv, "recordVideo") {
				_ = os.WriteFile(filepath.Join(verifyDir, "recording.mp4"), sampleMP4(), 0o600)
			}
			return newStubProc(), nil
		},
		RunAgy: func(_ context.Context, _ agy.Runner, dir, prompt string) (agy.Run, error) {
			if capturedPrompt != nil {
				*capturedPrompt = prompt
			}
			if saveArtifact != "" {
				_ = os.WriteFile(filepath.Join(dir, saveArtifact), samplePNG(), 0o600)
			}
			return agy.Run{
				Envelope: agy.Envelope{
					Status:           "SUCCESS",
					StructuredOutput: json.RawMessage(reply),
					Usage:            &agy.Usage{InputTokens: 200, OutputTokens: 80, TotalTokens: 280},
				},
			}, nil
		},
	}
}

func TestVerifyPassesAndWritesVerificationJSON(t *testing.T) {
	verifyDir := t.TempDir()
	checkoutDir := t.TempDir()
	var sawPrompt string
	reply := `{
		"status": "passed",
		"summary": "Both scenarios passed on iPhone 16.",
		"criteria": [
			{"id":"V1","status":"passed","observed":"Dashboard visible","evidence_files":["v1-home.png","hallucinated.png"]},
			{"id":"V2","status":"passed","observed":"Error banner visible","evidence_files":["after.png"]}
		]
	}`

	v := Verifier{
		SessionConfig: makeSessionConfig(t, reply, &sawPrompt, "v1-home.png"),
		Fence:         func(label string) string { return label + "-TEST" },
		Now:           func() time.Time { return time.Date(2026, 12, 12, 22, 0, 0, 0, time.UTC) },
	}
	resp, err := v.Verify(t.Context(), Request{
		TaskID:        "APP-1",
		TicketKey:     "APP-1",
		TicketTitle:   "Fix login",
		TicketSummary: "Users could not sign in.",
		Plan:          samplePlan(),
		ReviewDeltas:  []string{"Reviewer asked for red error text on invalid password."},
		CheckoutDir:   checkoutDir,
		VerifyDir:     verifyDir,
		Platform:      uiverify.PlatformIOS,
		RecordVideo:   true,
		Target: driver.TargetConfig{
			AppID: "com.example.app",
			Build: []repoconfig.Command{{"echo", "build"}},
		},
	})
	if err != nil {
		t.Fatalf("Verify = %v", err)
	}
	if resp.Result.Status != uiverify.StatusPassed {
		t.Fatalf("status = %q, want passed (%+v)", resp.Result.Status, resp.Result)
	}
	if resp.Usage.TotalTokens != 280 {
		t.Fatalf("usage = %+v", resp.Usage)
	}
	// Hallucinated evidence path must be dropped and warned.
	if !slices.Equal(resp.Result.Criteria[0].EvidenceFiles, []string{"v1-home.png"}) {
		t.Fatalf("V1 evidence = %q, want [v1-home.png]", resp.Result.Criteria[0].EvidenceFiles)
	}
	if resp.Result.Artifacts.Video != "recording.mp4" {
		t.Fatalf("video = %q, want recording.mp4", resp.Result.Artifacts.Video)
	}
	if !strings.Contains(sawPrompt, "VERIFICATION-PLAN-TEST") || !strings.Contains(sawPrompt, "REVIEW-DELTAS-TEST") {
		t.Fatalf("expected fenced verification plan and review deltas in prompt:\n%s", sawPrompt)
	}

	// Verify atomic verification.json persisted cleanly.
	raw, err := os.ReadFile(filepath.Join(verifyDir, "verification.json"))
	if err != nil {
		t.Fatalf("read verification.json: %v", err)
	}
	var disk uiverify.Result
	if err := json.Unmarshal(raw, &disk); err != nil {
		t.Fatalf("unmarshal verification.json: %v", err)
	}
	if disk.Status != uiverify.StatusPassed || len(disk.Criteria) != 2 {
		t.Fatalf("disk result = %+v", disk)
	}
}

func TestVerifyDeviationMissingExplanationAndOmittedScenarioDowngraded(t *testing.T) {
	verifyDir := t.TempDir()
	// V1 claims passed_with_deviation with empty deviation; V2 is omitted.
	reply := `{
		"status": "passed",
		"summary": "Looks good ` + "ghp_" + "123456" + strings.Repeat("7890", 7) + "12" + `",
		"criteria": [
			{"id":"V1","status":"passed_with_deviation","observed":"Worked","deviation":""}
		]
	}`
	v := Verifier{SessionConfig: makeSessionConfig(t, reply, nil, "")}
	resp, err := v.Verify(t.Context(), Request{
		Plan:        samplePlan(),
		CheckoutDir: t.TempDir(),
		VerifyDir:   verifyDir,
		Platform:    uiverify.PlatformIOS,
		Target:      driver.TargetConfig{AppID: "com.example.app"},
	})
	if err != nil {
		t.Fatalf("Verify = %v", err)
	}
	if resp.Result.Status != uiverify.StatusUnverifiable {
		t.Fatalf("status = %q, want unverifiable", resp.Result.Status)
	}
	if len(resp.Result.Criteria) != 2 || resp.Result.Criteria[0].Status != uiverify.StatusUnverifiable || resp.Result.Criteria[1].Status != uiverify.StatusUnverifiable {
		t.Fatalf("criteria = %+v", resp.Result.Criteria)
	}
	if strings.Contains(resp.Result.Summary, "ghp_123456") || !strings.Contains(resp.Result.Summary, "[REDACTED:") {
		t.Fatalf("summary not scrubbed: %q", resp.Result.Summary)
	}
}

func TestVerifyValidDeviationAndReusableSession(t *testing.T) {
	reply := `{
		"status": "passed_with_deviation",
		"summary": "Toast replaced inline banner per design system.",
		"criteria": [
			{"id":"V1","status":"passed","observed":"Home loaded"},
			{"id":"V2","status":"passed_with_deviation","observed":"Toast error shown","deviation":"App uses snackbar toast instead of inline text"}
		]
	}`
	scfg := makeSessionConfig(t, reply, nil, "")
	sess, err := driver.OpenSession(t.Context(), scfg)
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close(t.Context())

	v := Verifier{}
	resp, err := v.Verify(t.Context(), Request{
		Plan:        samplePlan(),
		CheckoutDir: t.TempDir(),
		VerifyDir:   t.TempDir(),
		Platform:    uiverify.PlatformIOS,
		Session:     sess,
		Target:      driver.TargetConfig{AppID: "com.example.app"},
	})
	if err != nil {
		t.Fatalf("Verify = %v", err)
	}
	if resp.Result.Status != uiverify.StatusPassedWithDeviation {
		t.Fatalf("status = %q, want passed_with_deviation", resp.Result.Status)
	}
	// Reusable session must still be open for a second attempt.
	resp2, err := v.Verify(t.Context(), Request{
		Plan:        samplePlan(),
		CheckoutDir: t.TempDir(),
		VerifyDir:   t.TempDir(),
		Platform:    uiverify.PlatformIOS,
		Attempt:     2,
		Session:     sess,
		Target:      driver.TargetConfig{AppID: "com.example.app"},
	})
	if err != nil || resp2.Attempt != 2 {
		t.Fatalf("second Verify = %+v, %v", resp2.Result, err)
	}
}

func TestVerifyErrorAndFailureModes(t *testing.T) {
	v := Verifier{}
	if _, err := v.Verify(t.Context(), Request{VerifyDir: t.TempDir()}); err == nil {
		t.Fatal("expected error with nil plan")
	}
	if _, err := v.Verify(t.Context(), Request{Plan: samplePlan()}); err == nil {
		t.Fatal("expected error with empty verifyDir")
	}

	// Device session open failure produces unverifiable result + verification.json.
	vFailOpen := Verifier{
		SessionConfig: driver.SessionConfig{
			Platform: uiverify.PlatformIOS,
			Exec: func(_ context.Context, _ string, _, _ []string) ([]byte, []byte, error) {
				return nil, []byte("no simctl"), os.ErrNotExist
			},
		},
	}
	dir := t.TempDir()
	resp, err := vFailOpen.Verify(t.Context(), Request{
		Plan:      samplePlan(),
		VerifyDir: dir,
		Platform:  uiverify.PlatformIOS,
		Target:    driver.TargetConfig{AppID: "com.example.app"},
	})
	if err != nil || resp.Result.Status != uiverify.StatusUnverifiable {
		t.Fatalf("failOpen = %+v, %v", resp.Result, err)
	}

	// Failed criterion produces overall failed status and drops unknown executed_flow.
	failReply := `{
		"status": "failed",
		"summary": "V2 crashed",
		"criteria": [
			{"id":"V1","status":"passed","observed":"ok","executed_flow":"missing.yaml"},
			{"id":"V2","status":"failed","observed":"App crashed on submit"}
		]
	}`
	vFail := Verifier{SessionConfig: makeSessionConfig(t, failReply, nil, "")}
	respFail, err := vFail.Verify(t.Context(), Request{
		Plan:        samplePlan(),
		CheckoutDir: t.TempDir(),
		VerifyDir:   t.TempDir(),
		Platform:    uiverify.PlatformIOS,
		Target:      driver.TargetConfig{AppID: "com.example.app"},
	})
	if err != nil || respFail.Result.Status != uiverify.StatusFailed {
		t.Fatalf("failReply = %+v, %v", respFail.Result, err)
	}
	if respFail.Result.Criteria[0].ExecutedFlow != "" {
		t.Fatalf("expected unverified executed_flow to be dropped, got %q", respFail.Result.Criteria[0].ExecutedFlow)
	}

	// Invalid JSON from verifier produces unverifiable result.
	vBadJSON := Verifier{SessionConfig: makeSessionConfig(t, `{not json`, nil, "")}
	respBad, err := vBadJSON.Verify(t.Context(), Request{
		Plan:        samplePlan(),
		CheckoutDir: t.TempDir(),
		VerifyDir:   t.TempDir(),
		Platform:    uiverify.PlatformIOS,
		Target:      driver.TargetConfig{AppID: "com.example.app"},
	})
	if err != nil || respBad.Result.Status != uiverify.StatusUnverifiable {
		t.Fatalf("badJSON = %+v, %v", respBad.Result, err)
	}

	// Turn error and empty structured output both yield unverifiable.
	scfgErr := makeSessionConfig(t, `{}`, nil, "")
	scfgErr.RunAgy = func(_ context.Context, _ agy.Runner, _, _ string) (agy.Run, error) {
		return agy.Run{}, os.ErrDeadlineExceeded
	}
	respTurnErr, err := (Verifier{SessionConfig: scfgErr}).Verify(t.Context(), Request{
		Plan:          samplePlan(),
		TicketSummary: "token " + "ghp_" + "123456" + strings.Repeat("7890", 7) + "12",
		CheckoutDir:   t.TempDir(),
		VerifyDir:     t.TempDir(),
		Platform:      uiverify.PlatformIOS,
		Target:        driver.TargetConfig{AppID: "com.example.app"},
	})
	if err != nil || respTurnErr.Result.Status != uiverify.StatusUnverifiable {
		t.Fatalf("turnErr = %+v, %v", respTurnErr.Result, err)
	}

	scfgEmpty := makeSessionConfig(t, ``, nil, "")
	scfgEmpty.RunAgy = func(_ context.Context, _ agy.Runner, _, _ string) (agy.Run, error) {
		return agy.Run{Envelope: agy.Envelope{Status: "ERROR"}}, nil
	}
	respEmpty, err := (Verifier{SessionConfig: scfgEmpty}).Verify(t.Context(), Request{
		Plan:        samplePlan(),
		CheckoutDir: t.TempDir(),
		VerifyDir:   t.TempDir(),
		Platform:    uiverify.PlatformIOS,
		Target:      driver.TargetConfig{AppID: "com.example.app"},
	})
	if err != nil || respEmpty.Result.Status != uiverify.StatusUnverifiable {
		t.Fatalf("emptyOutput = %+v, %v", respEmpty.Result, err)
	}

	// Unknown criterion status + empty summary fallback.
	weirdReply := `{"status":"passed","summary":"","criteria":[{"id":"V1","status":"mystery","observed":"?"},{"id":"V2","status":"passed","observed":"ok"}]}`
	respWeird, err := (Verifier{SessionConfig: makeSessionConfig(t, weirdReply, nil, "")}).Verify(t.Context(), Request{
		Plan:        samplePlan(),
		CheckoutDir: t.TempDir(),
		VerifyDir:   t.TempDir(),
		Platform:    uiverify.PlatformIOS,
		Target:      driver.TargetConfig{AppID: "com.example.app"},
	})
	if err != nil || respWeird.Result.Status != uiverify.StatusUnverifiable || respWeird.Result.Summary == "" {
		t.Fatalf("weirdReply = %+v, %v", respWeird.Result, err)
	}

	// PrepareTarget build failure yields unverifiable result cleanly.
	scfgBuildFail := makeSessionConfig(t, `{}`, nil, "")
	origExec := scfgBuildFail.Exec
	scfgBuildFail.Exec = func(ctx context.Context, dir string, env, argv []string) ([]byte, []byte, error) {
		if len(argv) > 0 && argv[0] == "failbuild" {
			return nil, []byte("compile error"), os.ErrPermission
		}
		return origExec(ctx, dir, env, argv)
	}
	respBuild, err := (Verifier{SessionConfig: scfgBuildFail}).Verify(t.Context(), Request{
		Plan:        samplePlan(),
		CheckoutDir: t.TempDir(),
		VerifyDir:   t.TempDir(),
		Platform:    uiverify.PlatformIOS,
		Target: driver.TargetConfig{
			AppID: "com.example.app",
			Build: []repoconfig.Command{{"failbuild"}},
		},
	})
	if err != nil || respBuild.Result.Status != uiverify.StatusUnverifiable {
		t.Fatalf("buildFail = %+v, %v", respBuild.Result, err)
	}
}

func TestIsUIActionTool(t *testing.T) {
	prov, ok := driver.LookupProvider(uiverify.ProviderMaestro)
	if !ok {
		t.Fatal("LookupProvider(maestro) = false")
	}
	for _, wantTrue := range []string{"call_mcp_tool", "maestro/run", "run", "maestro/inspect_screen", "take_screenshot"} {
		if !prov.IsActionTool(wantTrue) {
			t.Errorf("IsActionTool(%q) = false, want true", wantTrue)
		}
	}
	for _, wantFalse := range []string{"", "read_file", "agent_response", "maestro/list_devices", "cheat_sheet"} {
		if prov.IsActionTool(wantFalse) {
			t.Errorf("IsActionTool(%q) = true, want false", wantFalse)
		}
	}
}

func TestExecutedFlowPathVsProseWarnings(t *testing.T) {
	reply := `{
		"status": "passed",
		"summary": "Both scenarios passed.",
		"criteria": [
			{"id":"V1","status":"passed","observed":"ok","executed_flow":"missing-flow"},
			{"id":"V2","status":"passed","observed":"ok","executed_flow":"launchApp -> tapOn Add -> assertVisible Total: 1"}
		]
	}`
	v := Verifier{SessionConfig: makeSessionConfig(t, reply, nil, "")}
	resp, err := v.Verify(t.Context(), Request{
		Plan:        samplePlan(),
		CheckoutDir: t.TempDir(),
		VerifyDir:   t.TempDir(),
		Platform:    uiverify.PlatformIOS,
		Target:      driver.TargetConfig{AppID: "com.example.app"},
	})
	if err != nil {
		t.Fatalf("Verify = %v", err)
	}
	if resp.Result.Criteria[0].ExecutedFlow != "" || resp.Result.Criteria[1].ExecutedFlow != "" {
		t.Fatalf("expected both unverified executed_flow values to be cleared: %+v", resp.Result.Criteria)
	}
	var sawPathWarn, sawProseWarn bool
	for _, w := range resp.Result.Warnings {
		if strings.Contains(w, "missing-flow") {
			sawPathWarn = true
		}
		if strings.Contains(w, "launchApp ->") {
			sawProseWarn = true
		}
	}
	if !sawPathWarn {
		t.Fatalf("expected warning for unverified path-like executed_flow missing-flow; warnings=%q", resp.Result.Warnings)
	}
	if sawProseWarn {
		t.Fatalf("did not expect warning for prose executed_flow summary; warnings=%q", resp.Result.Warnings)
	}
	if looksLikeFlowPath("", nil) || !looksLikeFlowPath("flows/v1.yaml", []string{".yaml"}) || !looksLikeFlowPath("flows/v1.spec.ts", []string{"spec.ts"}) {
		t.Fatal("unexpected looksLikeFlowPath result")
	}

	// Cover WarmupDriver and lazyRecorder start-failure warning paths.
	scfgWarn := makeSessionConfig(t, reply, nil, "")
	origExec := scfgWarn.Exec
	scfgWarn.Exec = func(ctx context.Context, dir string, env, argv []string) ([]byte, []byte, error) {
		if slices.Contains(argv, "hierarchy") {
			return nil, []byte("driver busy"), os.ErrDeadlineExceeded
		}
		return origExec(ctx, dir, env, argv)
	}
	scfgWarn.Start = func(_ context.Context, _ string, _, _ []string) (driver.RunningProc, error) {
		return nil, os.ErrPermission
	}
	respWarn, err := (Verifier{SessionConfig: scfgWarn}).Verify(t.Context(), Request{
		Plan:        samplePlan(),
		CheckoutDir: t.TempDir(),
		VerifyDir:   t.TempDir(),
		Platform:    uiverify.PlatformIOS,
		RecordVideo: true,
		Target:      driver.TargetConfig{AppID: "com.example.app"},
	})
	if err != nil {
		t.Fatalf("Verify(warn) = %v", err)
	}
	joined := strings.Join(respWarn.Result.Warnings, "\n")
	if !strings.Contains(joined, "driver warmup:") || !strings.Contains(joined, "video recording unavailable:") {
		t.Fatalf("expected warmup and video start warnings, got %q", respWarn.Result.Warnings)
	}
}

func TestVerifyAndReproUseSlidingInactivityTimeout(t *testing.T) {
	reply := `{
		"status": "passed",
		"summary": "Passed.",
		"criteria": [
			{"id":"V1","status":"passed","observed":"OK"},
			{"id":"V2","status":"passed","observed":"OK"}
		]
	}`
	var verifyRunner agy.Runner
	scfg := makeSessionConfig(t, reply, nil, "")
	origRun := scfg.RunAgy
	scfg.RunAgy = func(ctx context.Context, r agy.Runner, dir, prompt string) (agy.Run, error) {
		verifyRunner = r
		return origRun(ctx, r, dir, prompt)
	}
	vReq := Request{
		Plan:        samplePlan(),
		CheckoutDir: t.TempDir(),
		VerifyDir:   t.TempDir(),
		Platform:    uiverify.PlatformIOS,
		Timeout:     15 * time.Minute,
		Target:      driver.TargetConfig{AppID: "com.example.app"},
	}
	if _, err := (Verifier{SessionConfig: scfg}).Verify(t.Context(), vReq); err != nil {
		t.Fatalf("Verify() = %v", err)
	}
	if verifyRunner.Timeout != 5*time.Minute || verifyRunner.MaxDuration != 15*time.Minute {
		t.Fatalf("Verify runner Timeout=%s MaxDuration=%s, want 5m and 15m", verifyRunner.Timeout, verifyRunner.MaxDuration)
	}

	reproReply := `{
		"status": "not_reproduced",
		"summary": "Could not reproduce.",
		"observed": "App worked.",
		"steps_tried": ["Opened app"]
	}`
	var reproRunner agy.Runner
	rcfg := makeSessionConfig(t, reproReply, nil, "")
	origReproRun := rcfg.RunAgy
	rcfg.RunAgy = func(ctx context.Context, r agy.Runner, dir, prompt string) (agy.Run, error) {
		reproRunner = r
		return origReproRun(ctx, r, dir, prompt)
	}
	rReq := ReproRequest{
		TicketKey:   "BUG-1",
		TicketTitle: "Crash",
		CheckoutDir: t.TempDir(),
		ReproDir:    t.TempDir(),
		Platform:    uiverify.PlatformIOS,
		Timeout:     15 * time.Minute,
		Target:      driver.TargetConfig{AppID: "com.example.app"},
	}
	if _, err := (Verifier{SessionConfig: rcfg}).Reproduce(t.Context(), rReq); err != nil {
		t.Fatalf("Reproduce() = %v", err)
	}
	if reproRunner.Timeout != 5*time.Minute || reproRunner.MaxDuration != 15*time.Minute {
		t.Fatalf("Reproduce runner Timeout=%s MaxDuration=%s, want 5m and 15m", reproRunner.Timeout, reproRunner.MaxDuration)
	}
}

func TestVerifyFastPathSingleBugReproReplay(t *testing.T) {
	validFlow := "appId: com.example.app\n---\n- launchApp\n- assertVisible: Fixed\n"
	singleBugPlan := &uiverify.Plan{
		Summary: "Bug fix repro",
		Scenarios: []uiverify.Scenario{{
			ID:       "V1",
			Title:    "Repro bug",
			Kind:     uiverify.ScenarioBugRepro,
			Steps:    []string{"Open app"},
			Expected: []string{"Fixed"},
		}},
	}
	calledLLM := false
	scfg := makeSessionConfig(t, `{}`, nil, "")
	origExec := scfg.Exec
	scfg.Exec = func(ctx context.Context, dir string, env, argv []string) ([]byte, []byte, error) {
		if len(argv) >= 2 && argv[0] == "maestro" && slices.Contains(argv, "test") {
			return []byte("Flow passed"), nil, nil
		}
		return origExec(ctx, dir, env, argv)
	}
	scfg.RunAgy = func(_ context.Context, _ agy.Runner, _, _ string) (agy.Run, error) {
		calledLLM = true
		return agy.Run{}, errors.New("should not run LLM turn")
	}

	resp, err := (Verifier{SessionConfig: scfg}).Verify(t.Context(), Request{
		Plan:        singleBugPlan,
		ReproFlow:   validFlow,
		CheckoutDir: t.TempDir(),
		VerifyDir:   t.TempDir(),
		Platform:    uiverify.PlatformIOS,
		Target:      driver.TargetConfig{AppID: "com.example.app"},
	})
	if err != nil {
		t.Fatalf("Verify fast-path = %v", err)
	}
	if calledLLM {
		t.Fatal("expected fast-path single bug_repro replay to skip RunMCPTurn")
	}
	if resp.Result.Status != uiverify.StatusPassed || resp.Result.ReproReplayStatus != uiverify.ReplayStatusPassed || resp.Usage.InputTokens != 0 {
		t.Fatalf("unexpected fast-path result: %+v usage=%+v", resp.Result, resp.Usage)
	}
	if canFastPathReplay(uiverify.ProviderMaestro, validFlow, singleBugPlan, []string{"delta"}, uiverify.ReplayStatusPassed) {
		t.Fatal("must not fast-path when review deltas are present")
	}
	noAssertFlow := "appId: com.example.app\n---\n- launchApp\n- tapOn: Save\n"
	if canFastPathReplay(uiverify.ProviderMaestro, noAssertFlow, singleBugPlan, nil, uiverify.ReplayStatusPassed) {
		t.Fatal("must not fast-path when repro flow contains no explicit assertion")
	}
}

func TestScrubBlockRedactsMultilinePEMAndPreservesContext(t *testing.T) {
	t.Parallel()
	raw := "before line\n" +
		"-----BEGIN " + "RSA PRIVATE KEY-----\n" +
		"SECRET_MIDDLE_LINE_1\n" +
		"SECRET_MIDDLE_LINE_2\n" +
		"-----END " + "RSA PRIVATE KEY-----\n" +
		"after line\n"
	got := scrubBlock(raw)
	for _, check := range []struct{ label, needle string }{
		{"pem-header", "PRIVATE KEY"},
		{"pem-body-1", "SECRET_MIDDLE_LINE_1"},
		{"pem-body-2", "SECRET_MIDDLE_LINE_2"},
	} {
		if strings.Contains(got, check.needle) {
			t.Fatalf("scrubBlock (multiline-pem fixture) leaked %s", check.label)
		}
	}
	for _, check := range []struct{ label, needle string }{
		{"before-line", "before line\n"},
		{"redacted-marker", "[REDACTED: private key]"},
		{"after-line", "\nafter line\n"},
	} {
		if !strings.Contains(got, check.needle) {
			t.Fatalf("scrubBlock (multiline-pem fixture) missing %s", check.label)
		}
	}
}

func TestVerifyFencesScrubbedBoundedReachabilityNotes(t *testing.T) {
	t.Parallel()
	var gotPrompt string
	scfg := makeSessionConfig(t, `{"status":"passed","summary":"ok","criteria":[{"id":"V1","status":"passed","notes":"visible","evidence":[]}]}`, nil, "")
	origRunAgy := scfg.RunAgy
	scfg.RunAgy = func(ctx context.Context, r agy.Runner, dir, prompt string) (agy.Run, error) {
		gotPrompt = prompt
		return origRunAgy(ctx, r, dir, prompt)
	}
	fakeTok := "ghp_" + strings.Repeat("a", 36)
	notes := make([]string, 0, 16)
	notes = append(notes, "", "   ", "Route is /v2/checkout", "Auth uses "+fakeTok)
	for i := 3; i <= 15; i++ {
		notes = append(notes, fmt.Sprintf("Hint %d: enable feature flag", i))
	}
	plan := uiverify.Plan{
		Summary: "Check checkout",
		Scenarios: []uiverify.Scenario{{
			ID: "V1", Title: "Checkout renders", Kind: uiverify.ScenarioHappyPath,
			Steps: []string{"Open checkout"}, Expected: []string{"Total shows"},
		}},
	}
	resp, err := (Verifier{SessionConfig: scfg}).Verify(t.Context(), Request{
		TicketKey:         "APP-55",
		Plan:              &plan,
		ReachabilityNotes: notes,
		CheckoutDir:       t.TempDir(),
		VerifyDir:         t.TempDir(),
		Platform:          uiverify.PlatformIOS,
		Target:            driver.TargetConfig{AppID: "com.example.app"},
	})
	if err != nil || resp.Result.Status != uiverify.StatusPassed {
		t.Fatalf("Verify = %+v, %v", resp.Result, err)
	}
	if !strings.Contains(gotPrompt, "<<<REACHABILITY-HINTS-") || !strings.Contains(gotPrompt, "Route is /v2/checkout") {
		t.Fatalf("expected fenced REACHABILITY-HINTS in prompt:\n%s", gotPrompt)
	}
	if strings.Contains(gotPrompt, fakeTok) || !strings.Contains(gotPrompt, "[REDACTED:") {
		t.Fatalf("expected secret scrubbed from REACHABILITY-HINTS:\n%s", gotPrompt)
	}
	if !strings.Contains(gotPrompt, "Hint 12:") || strings.Contains(gotPrompt, "Hint 13:") {
		t.Fatalf("expected REACHABILITY-HINTS capped at 12 non-empty notes:\n%s", gotPrompt)
	}
}
