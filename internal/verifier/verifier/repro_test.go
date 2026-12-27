package verifier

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
	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
	"github.com/jkjamies/agy-sdlc/internal/verifier/driver"
)

func sampleHypothesis() *uiverify.ReproHypothesis {
	return &uiverify.ReproHypothesis{
		SuspectedPath: "Login screen Sign In button",
		Steps:         []string{"Open Login screen", "Leave password blank", "Tap Sign In"},
		Expected:      "Inline error message appears",
		Observed:      "Spinner freezes indefinitely",
	}
}

func TestReproduceConfirmsRedOnAttempt1AndWritesReproJSON(t *testing.T) {
	reproDir := t.TempDir()
	ctxDir := t.TempDir()
	stateRoot := t.TempDir()
	workRoot := t.TempDir()
	var sawPrompt string
	var sawSettings string
	validYAML := "appId: com.example.app\\n---\\n- launchApp\\n- tapOn: Sign In\\n- assertVisible: Inline error\\n"
	reply := `{
		"status": "reproduced",
		"summary": "Reproduced freeze on base_branch.",
		"observed": "Inline error never appeared.",
		"steps_tried": ["Launched app", "Tapped Sign In"],
		"flow_yaml": "` + validYAML + `"
	}`

	simJSON := `{"devices":{"com.apple.CoreSimulator.SimRuntime.iOS-18-2":[{"udid":"UDID-1","name":"iPhone 16","state":"Booted","isAvailable":true}]}}`
	scfg := driver.SessionConfig{
		Platform: uiverify.PlatformIOS,
		Exec: func(_ context.Context, _ string, _, argv []string) ([]byte, []byte, error) {
			if len(argv) >= 3 && argv[2] == "list" {
				return []byte(simJSON), nil, nil
			}
			if len(argv) >= 5 && argv[2] == "io" && argv[4] == "screenshot" {
				_ = os.WriteFile(argv[5], samplePNG(), 0o600)
				return nil, nil, nil
			}
			if len(argv) >= 2 && argv[0] == "maestro" && slices.Contains(argv, "test") {
				return []byte("Assertion failed: Inline error not visible"), nil, errors.New("exit status 1")
			}
			return nil, nil, nil
		},
		Start: func(_ context.Context, dir string, _, argv []string) (driver.RunningProc, error) {
			if slices.Contains(argv, "recordVideo") {
				_ = os.WriteFile(filepath.Join(dir, "recording.mp4"), sampleMP4(), 0o600)
			}
			return newStubProc(), nil
		},
		RunAgy: func(_ context.Context, runner agy.Runner, dir, prompt string) (agy.Run, error) {
			sawPrompt = prompt
			sawSettings = runner.Settings
			_ = os.WriteFile(filepath.Join(dir, "bug-freeze.png"), samplePNG(), 0o600)
			return agy.Run{
				Envelope: agy.Envelope{
					Status:           "SUCCESS",
					StructuredOutput: json.RawMessage(reply),
					Usage:            &agy.Usage{InputTokens: 150, OutputTokens: 60, TotalTokens: 210},
				},
			}, nil
		},
	}

	v := Verifier{
		SessionConfig: scfg,
		Fence:         func(label string) string { return label + "-TEST" },
		Now:           func() time.Time { return time.Date(2026, 12, 13, 17, 0, 0, 0, time.UTC) },
	}
	resp, err := v.Reproduce(t.Context(), ReproRequest{
		TaskID:        "APP-10-repro",
		TicketKey:     "APP-10",
		TicketTitle:   "Sign in freezes on blank password",
		TicketSummary: "Tapping Sign In with empty password hangs.",
		Hypothesis:    sampleHypothesis(),
		Context: &ctxbundle.Bundle{
			Version:     1,
			Items:       []ctxbundle.Item{{ID: "c1", Kind: "comment", Author: "alice", Body: "Happens on iOS 18."}},
			Attachments: []ctxbundle.Attachment{{Name: "01-bug.png", Kind: "image", Size: 12, SHA256: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}},
		},
		ContextDir:  ctxDir,
		StateRoot:   stateRoot,
		WorkRoot:    workRoot,
		BaseSHA:     "0123456789abcdef0123456789abcdef01234567",
		CheckoutDir: t.TempDir(),
		ReproDir:    reproDir,
		Platform:    uiverify.PlatformIOS,
		RecordVideo: true,
		Target: driver.TargetConfig{
			AppID: "com.example.app",
			Build: []repoconfig.Command{{"echo", "build"}},
		},
	})
	if err != nil {
		t.Fatalf("Reproduce = %v", err)
	}
	if resp.Result.Status != uiverify.ReproStatusReproduced || !resp.Result.ReplayConfirmedRed {
		t.Fatalf("result = %+v", resp.Result)
	}
	if resp.Usage.TotalTokens != 210 {
		t.Fatalf("usage = %+v", resp.Usage)
	}
	if !strings.Contains(sawPrompt, "HYPOTHESIS-TEST") || !strings.Contains(sawPrompt, "CONTEXT-TEST") {
		t.Fatalf("missing fenced sections in prompt:\n%s", sawPrompt)
	}
	if !strings.Contains(sawSettings, "read_file("+ctxDir+")") {
		t.Fatalf("expected scoped read_file for ContextDir in settings: %s", sawSettings)
	}
	if _, err := os.Stat(filepath.Join(reproDir, "repro.json")); err != nil {
		t.Fatalf("repro.json missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(reproDir, "repro.yaml")); err != nil {
		t.Fatalf("repro.yaml missing: %v", err)
	}
	if resp.Result.Artifacts.Video != "recording.mp4" {
		t.Fatalf("video = %q, want recording.mp4", resp.Result.Artifacts.Video)
	}
}

func TestReproduceRetriesOnceOnGreenFlowAndDowngradesIfStillGreen(t *testing.T) {
	validYAML := "appId: com.example.app\\n---\\n- launchApp\\n- assertVisible: Error\\n"
	reply := `{"status":"reproduced","summary":"Reproduced","observed":"Missing error","steps_tried":["Launch"],"flow_yaml":"` + validYAML + `"}`
	simJSON := `{"devices":{"com.apple.CoreSimulator.SimRuntime.iOS-18-2":[{"udid":"UDID-1","name":"iPhone 16","state":"Booted","isAvailable":true}]}}`

	replays := 0
	turns := 0
	scfg := driver.SessionConfig{
		Platform: uiverify.PlatformIOS,
		Exec: func(_ context.Context, _ string, _, argv []string) ([]byte, []byte, error) {
			if len(argv) >= 3 && argv[2] == "list" {
				return []byte(simJSON), nil, nil
			}
			if len(argv) >= 2 && argv[0] == "maestro" && slices.Contains(argv, "test") {
				replays++
				if replays == 1 {
					return []byte("PASSED"), nil, nil // Green on first attempt -> triggers retry!
				}
				return []byte("FAILED: Error not visible"), nil, errors.New("exit status 1")
			}
			return nil, nil, nil
		},
		RunAgy: func(_ context.Context, _ agy.Runner, _, _ string) (agy.Run, error) {
			turns++
			return agy.Run{
				Envelope: agy.Envelope{
					Status:           "SUCCESS",
					StructuredOutput: json.RawMessage(reply),
					Usage:            &agy.Usage{InputTokens: 50, OutputTokens: 20, TotalTokens: 70},
				},
			}, nil
		},
	}

	resp, err := (Verifier{SessionConfig: scfg}).Reproduce(t.Context(), ReproRequest{
		TicketKey:   "APP-11",
		CheckoutDir: t.TempDir(),
		ReproDir:    t.TempDir(),
		Platform:    uiverify.PlatformIOS,
		Target:      driver.TargetConfig{AppID: "com.example.app"},
	})
	if err != nil {
		t.Fatalf("Reproduce retry = %v", err)
	}
	if turns != 2 || replays != 2 || resp.Result.Status != uiverify.ReproStatusReproduced || !resp.Result.ReplayConfirmedRed {
		t.Fatalf("turns=%d replays=%d result=%+v", turns, replays, resp.Result)
	}
	if resp.Usage.TotalTokens != 140 {
		t.Fatalf("expected summed usage across 2 turns (140), got %+v", resp.Usage)
	}

	// Case 2: both attempts exit 0 (Green) -> downgraded to not_reproduced.
	replays2 := 0
	scfgAlwaysGreen := scfg
	scfgAlwaysGreen.Exec = func(_ context.Context, _ string, _, argv []string) ([]byte, []byte, error) {
		if len(argv) >= 3 && argv[2] == "list" {
			return []byte(simJSON), nil, nil
		}
		if len(argv) >= 2 && argv[0] == "maestro" && slices.Contains(argv, "test") {
			replays2++
			return []byte("PASSED"), nil, nil
		}
		return nil, nil, nil
	}
	resp2, err := (Verifier{SessionConfig: scfgAlwaysGreen}).Reproduce(t.Context(), ReproRequest{
		TicketKey:   "APP-12",
		CheckoutDir: t.TempDir(),
		ReproDir:    t.TempDir(),
		Platform:    uiverify.PlatformIOS,
		Target:      driver.TargetConfig{AppID: "com.example.app"},
	})
	if err != nil {
		t.Fatalf("Reproduce downgrade = %v", err)
	}
	if replays2 != 2 || resp2.Result.Status != uiverify.ReproStatusNotReproduced || resp2.Result.ReplayConfirmedRed {
		t.Fatalf("replays=%d result=%+v", replays2, resp2.Result)
	}

	// Case 3: unsafe runScript rejected -> retried -> downgraded to not_reproduced.
	unsafeReply := `{"status":"reproduced","summary":"Reproduced","observed":"hung","steps_tried":["tap"],"flow_yaml":"appId: com.x\n---\n- runScript: evil.js\n"}`
	scfgUnsafe := scfg
	scfgUnsafe.RunAgy = func(_ context.Context, _ agy.Runner, _, _ string) (agy.Run, error) {
		return agy.Run{Envelope: agy.Envelope{Status: "SUCCESS", StructuredOutput: json.RawMessage(unsafeReply)}}, nil
	}
	resp3, err := (Verifier{SessionConfig: scfgUnsafe}).Reproduce(t.Context(), ReproRequest{
		TicketKey:   "APP-13",
		CheckoutDir: t.TempDir(),
		ReproDir:    t.TempDir(),
		Platform:    uiverify.PlatformIOS,
		Target:      driver.TargetConfig{AppID: "com.example.app"},
	})
	if err != nil || resp3.Result.Status != uiverify.ReproStatusNotReproduced || resp3.Result.FlowYAML != "" {
		t.Fatalf("unsafe runScript result = %+v, %v", resp3.Result, err)
	}
}

func TestReproduceErrorAndNonReproducedModes(t *testing.T) {
	v := Verifier{}
	if _, err := v.Reproduce(t.Context(), ReproRequest{}); err == nil {
		t.Fatal("expected error with empty ReproDir")
	}

	// Not reproduced reported directly by verifier.
	fakeToken := "ghp_" + strings.Repeat("123456", 6)
	notReproReply := `{"status":"not_reproduced","summary":"Could not trigger freeze ` + fakeToken + `","observed":"Worked normally","steps_tried":["Opened login"]}`
	resp, err := (Verifier{SessionConfig: makeSessionConfig(t, notReproReply, nil, "")}).Reproduce(t.Context(), ReproRequest{
		TicketKey:   "APP-14",
		CheckoutDir: t.TempDir(),
		ReproDir:    t.TempDir(),
		Platform:    uiverify.PlatformIOS,
		Target:      driver.TargetConfig{AppID: "com.example.app"},
	})
	if err != nil || resp.Result.Status != uiverify.ReproStatusNotReproduced {
		t.Fatalf("notRepro status=%q err=%v, want %q", resp.Result.Status, err, uiverify.ReproStatusNotReproduced)
	}
	if strings.Contains(resp.Result.Summary, fakeToken) || !strings.Contains(resp.Result.Summary, "[REDACTED:") {
		t.Fatalf("notRepro summary failed redaction for synthetic GitHub token fixture (hasRedacted=%v)", strings.Contains(resp.Result.Summary, "[REDACTED:"))
	}

	// Unknown status -> unverifiable.
	badStatusReply := `{"status":"bogus","summary":"","observed":"","steps_tried":[]}`
	respBad, err := (Verifier{SessionConfig: makeSessionConfig(t, badStatusReply, nil, "")}).Reproduce(t.Context(), ReproRequest{
		TicketKey:   "APP-15",
		CheckoutDir: t.TempDir(),
		ReproDir:    t.TempDir(),
		Platform:    uiverify.PlatformIOS,
		Target:      driver.TargetConfig{AppID: "com.example.app"},
	})
	if err != nil || respBad.Result.Status != uiverify.ReproStatusUnverifiable {
		t.Fatalf("badStatus = %+v, %v", respBad.Result, err)
	}

	// Turn failure -> unverifiable.
	scfgErr := makeSessionConfig(t, `{}`, nil, "")
	scfgErr.RunAgy = func(_ context.Context, _ agy.Runner, _, _ string) (agy.Run, error) {
		return agy.Run{}, errors.New("mcp crashed")
	}
	respErr, err := (Verifier{SessionConfig: scfgErr}).Reproduce(t.Context(), ReproRequest{
		TicketKey:   "APP-16",
		CheckoutDir: t.TempDir(),
		ReproDir:    t.TempDir(),
		Platform:    uiverify.PlatformIOS,
		Target:      driver.TargetConfig{AppID: "com.example.app"},
	})
	if err != nil || respErr.Result.Status != uiverify.ReproStatusUnverifiable {
		t.Fatalf("turnErr = %+v, %v", respErr.Result, err)
	}

	// Device session open failure -> unverifiable.
	vFailOpen := Verifier{
		SessionConfig: driver.SessionConfig{
			Platform: uiverify.PlatformIOS,
			Exec: func(_ context.Context, _ string, _, _ []string) ([]byte, []byte, error) {
				return nil, []byte("no simctl"), os.ErrNotExist
			},
		},
	}
	respOpen, err := vFailOpen.Reproduce(t.Context(), ReproRequest{
		TicketKey: "APP-17",
		ReproDir:  t.TempDir(),
		Platform:  uiverify.PlatformIOS,
		Target:    driver.TargetConfig{AppID: "com.example.app"},
	})
	if err != nil || respOpen.Result.Status != uiverify.ReproStatusUnverifiable {
		t.Fatalf("failOpen = %+v, %v", respOpen.Result, err)
	}
}

func TestVerifyReplaysReproFlowRedToGreenAndHandlesDrift(t *testing.T) {
	validFlow := "appId: com.example.app\n---\n- launchApp\n- tapOn: Sign In\n- assertVisible: Error\n"
	simJSON := `{"devices":{"com.apple.CoreSimulator.SimRuntime.iOS-18-2":[{"udid":"UDID-1","name":"iPhone 16","state":"Booted","isAvailable":true}]}}`

	// 1. Replay passes (Green) -> ReproReplayStatus == "passed", fenced REPRO-REPLAY in prompt.
	var sawPrompt string
	passReply := `{"status":"passed","summary":"Red->Green confirmed","criteria":[{"id":"V1","status":"passed","observed":"ok"},{"id":"V2","status":"passed","observed":"error visible"}]}`
	scfg := makeSessionConfig(t, passReply, &sawPrompt, "")
	origExec := scfg.Exec
	scfg.Exec = func(ctx context.Context, dir string, env, argv []string) ([]byte, []byte, error) {
		if len(argv) >= 2 && argv[0] == "maestro" && slices.Contains(argv, "test") {
			return []byte("Flow passed cleanly"), nil, nil
		}
		if len(argv) >= 3 && argv[2] == "list" {
			return []byte(simJSON), nil, nil
		}
		return origExec(ctx, dir, env, argv)
	}
	resp, err := (Verifier{SessionConfig: scfg, Fence: func(l string) string { return l + "-TEST" }}).Verify(t.Context(), Request{
		Plan:        samplePlan(),
		ReproFlow:   validFlow,
		CheckoutDir: t.TempDir(),
		VerifyDir:   t.TempDir(),
		Platform:    uiverify.PlatformIOS,
		Target:      driver.TargetConfig{AppID: "com.example.app"},
	})
	if err != nil {
		t.Fatalf("Verify with ReproFlow pass = %v", err)
	}
	if resp.Result.ReproReplayStatus != uiverify.ReplayStatusPassed || !strings.Contains(sawPrompt, "REPRO-REPLAY-TEST") || !strings.Contains(sawPrompt, "focus your live MCP exploration") {
		t.Fatalf("replayStatus=%q prompt=%s", resp.Result.ReproReplayStatus, sawPrompt)
	}

	// 2. Replay fails (e.g. selector drift), verifier confirms bug is fixed with passed_with_deviation.
	devReply := `{"status":"passed_with_deviation","summary":"Label renamed from Sign In to Continue","criteria":[{"id":"V1","status":"passed","observed":"ok"},{"id":"V2","status":"passed_with_deviation","observed":"Inline error appears after Continue","deviation":"Button label changed from Sign In to Continue per design update"}]}`
	scfgFail := makeSessionConfig(t, devReply, nil, "")
	origExec2 := scfgFail.Exec
	scfgFail.Exec = func(ctx context.Context, dir string, env, argv []string) ([]byte, []byte, error) {
		if len(argv) >= 2 && argv[0] == "maestro" && slices.Contains(argv, "test") {
			return []byte("Element not found: Sign In"), nil, errors.New("exit status 1")
		}
		return origExec2(ctx, dir, env, argv)
	}
	respDev, err := (Verifier{SessionConfig: scfgFail}).Verify(t.Context(), Request{
		Plan:        samplePlan(),
		ReproFlow:   validFlow,
		CheckoutDir: t.TempDir(),
		VerifyDir:   t.TempDir(),
		Platform:    uiverify.PlatformIOS,
		Target:      driver.TargetConfig{AppID: "com.example.app"},
	})
	if err != nil {
		t.Fatalf("Verify with ReproFlow drift = %v", err)
	}
	if respDev.Result.ReproReplayStatus != uiverify.ReplayStatusFailed || respDev.Result.Status != uiverify.StatusPassedWithDeviation {
		t.Fatalf("result = %+v", respDev.Result)
	}

	// 3. Unsafe ReproFlow skipped cleanly with warning and skipped-specific prompt (no false replay claim or unsafe flow text).
	var skipPrompt string
	respSkip, err := (Verifier{SessionConfig: makeSessionConfig(t, passReply, &skipPrompt, "")}).Verify(t.Context(), Request{
		Plan:        samplePlan(),
		ReproFlow:   "appId: com.example.app\n---\n- runScript: evil.js\n",
		CheckoutDir: t.TempDir(),
		VerifyDir:   t.TempDir(),
		Platform:    uiverify.PlatformIOS,
		Target:      driver.TargetConfig{AppID: "com.example.app"},
	})
	if err != nil || respSkip.Result.ReproReplayStatus != uiverify.ReplayStatusSkipped {
		t.Fatalf("unsafe repro flow skip = %+v, %v", respSkip.Result, err)
	}
	if !strings.Contains(skipPrompt, "Replay (Skipped)") || strings.Contains(skipPrompt, "deterministically replayed") || strings.Contains(skipPrompt, "evil.js") {
		t.Fatalf("skipped replay prompt misleading or leaked unsafe flow:\n%s", skipPrompt)
	}

	// 4. Credential-bearing ReproFlow skipped cleanly without writing repro.yaml or leaking token.
	fakeToken := "ghp_" + strings.Repeat("123456", 6)
	var credPrompt string
	credDir := t.TempDir()
	respCred, err := (Verifier{SessionConfig: makeSessionConfig(t, passReply, &credPrompt, "")}).Verify(t.Context(), Request{
		Plan:        samplePlan(),
		ReproFlow:   "appId: com.example.app\n---\n- inputText: " + fakeToken + "\n",
		CheckoutDir: t.TempDir(),
		VerifyDir:   credDir,
		Platform:    uiverify.PlatformIOS,
		Target:      driver.TargetConfig{AppID: "com.example.app"},
	})
	if err != nil || respCred.Result.ReproReplayStatus != uiverify.ReplayStatusSkipped {
		t.Fatalf("credential repro flow status=%q err=%v, want skipped", respCred.Result.ReproReplayStatus, err)
	}
	if strings.Contains(credPrompt, fakeToken) {
		t.Fatal("skipped credential repro prompt leaked synthetic GitHub token fixture")
	}
	if _, statErr := os.Stat(filepath.Join(credDir, "repro.yaml")); !os.IsNotExist(statErr) {
		t.Fatalf("credential repro flow wrote repro.yaml: %v", statErr)
	}
}

func TestReproduceEdgeCasesAndHelpers(t *testing.T) {
	// Empty structured output -> unverifiable.
	scfgEmpty := makeSessionConfig(t, "", nil, "")
	scfgEmpty.RunAgy = func(_ context.Context, _ agy.Runner, _, _ string) (agy.Run, error) {
		return agy.Run{Envelope: agy.Envelope{Status: "ERROR"}}, nil
	}
	respEmpty, err := (Verifier{SessionConfig: scfgEmpty}).Reproduce(t.Context(), ReproRequest{
		TicketKey: "APP-20", CheckoutDir: t.TempDir(), ReproDir: t.TempDir(), Platform: uiverify.PlatformIOS,
		Target: driver.TargetConfig{AppID: "com.example.app"},
	})
	if err != nil || respEmpty.Result.Status != uiverify.ReproStatusUnverifiable {
		t.Fatalf("emptyOutput = %+v, %v", respEmpty.Result, err)
	}

	// Invalid JSON -> unverifiable.
	respBadJSON, err := (Verifier{SessionConfig: makeSessionConfig(t, `{not json`, nil, "")}).Reproduce(t.Context(), ReproRequest{
		TicketKey: "APP-21", CheckoutDir: t.TempDir(), ReproDir: t.TempDir(), Platform: uiverify.PlatformIOS,
		Target: driver.TargetConfig{AppID: "com.example.app"},
	})
	if err != nil || respBadJSON.Result.Status != uiverify.ReproStatusUnverifiable {
		t.Fatalf("badJSON = %+v, %v", respBadJSON.Result, err)
	}

	// Empty flow_yaml on reproduced -> retried and downgraded to not_reproduced.
	respNoFlow, err := (Verifier{SessionConfig: makeSessionConfig(t, `{"status":"reproduced","summary":"Bug","observed":"Broken","steps_tried":["","step1"]}`, nil, "")}).Reproduce(t.Context(), ReproRequest{
		TicketKey: "APP-22", CheckoutDir: t.TempDir(), ReproDir: t.TempDir(), Platform: uiverify.PlatformIOS,
		Target: driver.TargetConfig{AppID: "com.example.app"},
	})
	if err != nil || respNoFlow.Result.Status != uiverify.ReproStatusNotReproduced {
		t.Fatalf("noFlow = %+v, %v", respNoFlow.Result, err)
	}

	// Oversize flow_yaml -> retried and downgraded to not_reproduced.
	bigFlow, _ := json.Marshal(strings.Repeat("a", uiverify.MaxReproFlowBytes+10))
	respBig, err := (Verifier{SessionConfig: makeSessionConfig(t, `{"status":"reproduced","summary":"Bug","observed":"Broken","steps_tried":["step1"],"flow_yaml":`+string(bigFlow)+`}`, nil, "")}).Reproduce(t.Context(), ReproRequest{
		TicketKey: "APP-23", CheckoutDir: t.TempDir(), ReproDir: t.TempDir(), Platform: uiverify.PlatformIOS,
		Target: driver.TargetConfig{AppID: "com.example.app"},
	})
	if err != nil || respBig.Result.Status != uiverify.ReproStatusNotReproduced {
		t.Fatalf("bigFlow = %+v, %v", respBig.Result, err)
	}

	// PrepareTarget build failure on Reproduce -> unverifiable.
	scfgBuildFail := makeSessionConfig(t, `{}`, nil, "")
	origExec := scfgBuildFail.Exec
	scfgBuildFail.Exec = func(ctx context.Context, dir string, env, argv []string) ([]byte, []byte, error) {
		if len(argv) > 0 && argv[0] == "failbuild" {
			return nil, []byte("compile error"), os.ErrPermission
		}
		return origExec(ctx, dir, env, argv)
	}
	respBuild, err := (Verifier{SessionConfig: scfgBuildFail}).Reproduce(t.Context(), ReproRequest{
		TicketKey: "APP-24", CheckoutDir: t.TempDir(), ReproDir: t.TempDir(), Platform: uiverify.PlatformIOS,
		Target: driver.TargetConfig{AppID: "com.example.app", Build: []repoconfig.Command{{"failbuild"}}},
	})
	if err != nil || respBuild.Result.Status != uiverify.ReproStatusUnverifiable {
		t.Fatalf("buildFail = %+v, %v", respBuild.Result, err)
	}

	// Reusable session + clipBytes + cleanReproSteps bounds.
	scfgReuse := makeSessionConfig(t, `{"status":"not_reproduced","summary":"Fine","observed":"Fine","steps_tried":["a"]}`, nil, "")
	sess, err := driver.OpenSession(t.Context(), scfgReuse)
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close(t.Context())
	respReuse, err := (Verifier{}).Reproduce(t.Context(), ReproRequest{
		TicketKey: "APP-25", CheckoutDir: t.TempDir(), ReproDir: t.TempDir(), Platform: uiverify.PlatformIOS,
		Session: sess, Target: driver.TargetConfig{AppID: "com.example.app"},
	})
	if err != nil || respReuse.Result.Status != uiverify.ReproStatusNotReproduced {
		t.Fatalf("reuse = %+v, %v", respReuse.Result, err)
	}

	if got := clipBytes("abcédef", 4); got != "abc" {
		t.Fatalf("clipBytes multibyte = %q, want abc", got)
	}
	if got := clipBytes("abcdef", 0); got != "abcdef" {
		t.Fatalf("clipBytes(0) = %q, want abcdef", got)
	}
	// Denied actions on a repro turn are recorded in Warnings.
	scfgDenied := makeSessionConfig(t, `{"status":"not_reproduced","summary":"Fine","observed":"Fine","steps_tried":["a"]}`, nil, "")
	scfgDenied.RunAgy = func(_ context.Context, _ agy.Runner, _, _ string) (agy.Run, error) {
		return agy.Run{
			Denied:   []string{"command(rm -rf /)"},
			Envelope: agy.Envelope{Status: "SUCCESS", StructuredOutput: json.RawMessage(`{"status":"not_reproduced","summary":"Fine","observed":"Fine","steps_tried":["a"]}`)},
		}, nil
	}
	respDenied, err := (Verifier{SessionConfig: scfgDenied}).Reproduce(t.Context(), ReproRequest{
		TicketKey: "APP-27", CheckoutDir: t.TempDir(), ReproDir: t.TempDir(), Platform: uiverify.PlatformIOS,
		Target: driver.TargetConfig{AppID: "com.example.app"},
	})
	if err != nil || len(respDenied.Denied) == 0 {
		t.Fatalf("denied repro = %+v, %v", respDenied, err)
	}
	if err := writeJSONAtomic(filepath.Join(t.TempDir(), "missing", "out.json"), map[string]int{"a": 1}); err == nil {
		t.Fatal("expected writeJSONAtomic error on missing parent dir")
	}
	// Canceled context during ReplayFlow returns unverifiable immediately.
	ctxCancel, cancel := context.WithCancel(t.Context())
	scfgCancel := makeSessionConfig(t, `{"status":"reproduced","summary":"Bug","observed":"Broken","steps_tried":["step1"],"flow_yaml":"appId: com.x\n---\n- launchApp\n- assertVisible: Fixed\n"}`, nil, "")
	origExecCancel := scfgCancel.Exec
	scfgCancel.Exec = func(ctx context.Context, dir string, env, argv []string) ([]byte, []byte, error) {
		if len(argv) >= 2 && argv[0] == "maestro" && slices.Contains(argv, "test") {
			cancel()
			return nil, nil, context.Canceled
		}
		return origExecCancel(ctx, dir, env, argv)
	}
	respCancel, err := (Verifier{SessionConfig: scfgCancel}).Reproduce(ctxCancel, ReproRequest{
		TicketKey: "APP-26", CheckoutDir: t.TempDir(), ReproDir: t.TempDir(), Platform: uiverify.PlatformIOS,
		Target: driver.TargetConfig{AppID: "com.example.app"},
	})
	if err != nil || respCancel.Result.Status != uiverify.ReproStatusUnverifiable {
		t.Fatalf("cancel replay = %+v, %v", respCancel.Result, err)
	}
	many := make([]string, uiverify.MaxReproSteps+5)
	for i := range many {
		many[i] = "step"
	}
	if cleaned := cleanReproSteps(many); len(cleaned) != uiverify.MaxReproSteps {
		t.Fatalf("cleanReproSteps len = %d, want %d", len(cleaned), uiverify.MaxReproSteps)
	}

	// Missing maestro binary or replay-local timeout must return unverifiable, never confirmed Red.
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"missing binary", &exec.Error{Name: "maestro", Err: exec.ErrNotFound}},
		{"replay timeout", context.DeadlineExceeded},
		{"path error", &os.PathError{Op: "fork/exec", Path: "maestro", Err: os.ErrPermission}},
	} {
		t.Run("replay_infra_"+tc.name, func(t *testing.T) {
			rdir := t.TempDir()
			scfgInfra := makeSessionConfig(t, `{"status":"reproduced","summary":"Bug","observed":"Broken","steps_tried":["step1"],"flow_yaml":"appId: com.x\n---\n- launchApp\n- assertVisible: Fixed\n"}`, nil, "")
			origExecInfra := scfgInfra.Exec
			scfgInfra.Exec = func(ctx context.Context, dir string, env, argv []string) ([]byte, []byte, error) {
				if len(argv) >= 2 && argv[0] == "maestro" && slices.Contains(argv, "test") {
					return nil, nil, tc.err
				}
				return origExecInfra(ctx, dir, env, argv)
			}
			respInfra, err := (Verifier{SessionConfig: scfgInfra}).Reproduce(t.Context(), ReproRequest{
				TicketKey: "APP-28", CheckoutDir: t.TempDir(), ReproDir: rdir, Platform: uiverify.PlatformIOS,
				Target: driver.TargetConfig{AppID: "com.example.app"},
			})
			if err != nil || respInfra.Result.Status != uiverify.ReproStatusUnverifiable || respInfra.Result.ReplayConfirmedRed {
				t.Fatalf("%s: got status=%q red=%v err=%v, want unverifiable red=false", tc.name, respInfra.Result.Status, respInfra.Result.ReplayConfirmedRed, err)
			}
			if _, statErr := os.Stat(filepath.Join(rdir, "repro.yaml")); !os.IsNotExist(statErr) {
				t.Fatalf("%s: expected repro.yaml removed on infra error, got %v", tc.name, statErr)
			}
		})
	}

	// Flow YAML containing a credential must be rejected before writing repro.yaml or persisting in repro.json.
	fakeToken := "ghp_" + strings.Repeat("123456", 6)
	credDir := t.TempDir()
	credReply := `{"status":"reproduced","summary":"Bug","observed":"Broken","steps_tried":["step1"],"flow_yaml":"appId: com.x\n---\n- inputText: ` + fakeToken + `\n"}`
	respCredRepro, err := (Verifier{SessionConfig: makeSessionConfig(t, credReply, nil, "")}).Reproduce(t.Context(), ReproRequest{
		TicketKey: "APP-29", CheckoutDir: t.TempDir(), ReproDir: credDir, Platform: uiverify.PlatformIOS,
		Target: driver.TargetConfig{AppID: "com.example.app"},
	})
	if err != nil || respCredRepro.Result.Status != uiverify.ReproStatusNotReproduced || respCredRepro.Result.FlowYAML != "" {
		t.Fatalf("credential flow repro status=%q hasFlow=%v err=%v, want not_reproduced empty flow", respCredRepro.Result.Status, respCredRepro.Result.FlowYAML != "", err)
	}
	if _, statErr := os.Stat(filepath.Join(credDir, "repro.yaml")); !os.IsNotExist(statErr) {
		t.Fatalf("credential flow wrote repro.yaml: %v", statErr)
	}
	if rawJSON, readErr := os.ReadFile(filepath.Join(credDir, "repro.json")); readErr != nil || strings.Contains(string(rawJSON), fakeToken) {
		t.Fatalf("repro.json missing or leaked synthetic GitHub token fixture (readErr=%v)", readErr)
	}

	// reproInfraFailure propagates repro.json write errors while retaining unverifiable result.
	roDir := t.TempDir()
	if err := os.Chmod(roDir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(roDir, 0o700) })
	respRO, roErr := (Verifier{}).reproInfraFailure(ReproRequest{ReproDir: roDir}, uiverify.ProviderMaestro, uiverify.PlatformIOS, time.Now(), "device missing")
	if roErr == nil || respRO.Result.Status != uiverify.ReproStatusUnverifiable {
		t.Fatalf("reproInfraFailure on read-only dir: status=%q err=%v, want unverifiable + error", respRO.Result.Status, roErr)
	}

	// writeFileAtomic removes temp file when rename fails (dst is a non-empty directory).
	dstDir := filepath.Join(t.TempDir(), "existing-dir")
	if err := os.MkdirAll(filepath.Join(dstDir, "child"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeFileAtomic(dstDir, []byte("data")); err == nil {
		t.Fatal("expected writeFileAtomic error when dst is a directory")
	}
	if isReplayInfraErr(nil) {
		t.Fatal("isReplayInfraErr(nil) = true, want false")
	}
	if !isReplayInfraErr(&exec.Error{Name: "maestro", Err: errors.New("other")}) {
		t.Fatal("isReplayInfraErr(*exec.Error) = false, want true")
	}
	if !isReplayInfraErr(&os.PathError{Op: "open", Path: "x", Err: errors.New("other")}) {
		t.Fatal("isReplayInfraErr(*os.PathError) = false, want true")
	}
}

type convRecordingSession struct {
	Session
	cids    []string
	prompts []string
	call    int
}

func (s *convRecordingSession) RunMCPTurn(_ context.Context, req driver.TurnRequest) (driver.TurnResult, error) {
	s.call++
	s.cids = append(s.cids, req.ConversationID)
	s.prompts = append(s.prompts, req.Prompt)
	if s.call == 1 {
		return driver.TurnResult{
			Run: agy.Run{
				Envelope: agy.Envelope{
					ConversationID:   "conv-repro-1",
					StructuredOutput: json.RawMessage(`{"status":"reproduced","summary":"Bug","observed":"Broken","steps_tried":["open"],"flow_yaml":""}`),
				},
			},
		}, nil
	}
	return driver.TurnResult{
		Run: agy.Run{
			Envelope: agy.Envelope{
				ConversationID:   "conv-repro-1",
				StructuredOutput: json.RawMessage(`{"status":"not_reproduced","summary":"Done","observed":"Fixed","steps_tried":["open"]}`),
			},
		},
	}, nil
}

func TestReproducePreservesConversationIDForRepairPrompt(t *testing.T) {
	baseCfg := makeSessionConfig(t, `{}`, nil, "")
	baseCfg.Provider = uiverify.ProviderMaestro
	baseCfg.Platform = uiverify.PlatformIOS
	sess, err := driver.OpenSession(t.Context(), baseCfg)
	if err != nil {
		t.Fatalf("OpenSession = %v", err)
	}
	defer sess.Close(t.Context())
	rec := &convRecordingSession{Session: sess}
	_, err = (Verifier{}).Reproduce(t.Context(), ReproRequest{
		TicketKey:   "BUG-99",
		TicketTitle: "Empty flow retry",
		CheckoutDir: t.TempDir(),
		ReproDir:    t.TempDir(),
		Platform:    uiverify.PlatformIOS,
		Target:      driver.TargetConfig{AppID: "com.example.app"},
		Session:     rec,
	})
	if err != nil {
		t.Fatalf("Reproduce = %v", err)
	}
	if len(rec.cids) != 2 || rec.cids[0] != "" || rec.cids[1] != "conv-repro-1" {
		t.Fatalf("ConversationIDs = %v, want [\"\" \"conv-repro-1\"]", rec.cids)
	}
	if !strings.Contains(rec.prompts[1], "repair ONLY the flow/verdict") {
		t.Fatalf("expected concise repair prompt on attempt 2, got:\n%s", rec.prompts[1])
	}
}

type setupReplaySession struct {
	Session
	turns       []string
	replays     map[string]error
	replayCalls []string
	prompts     []string
	turnIdx     int
}

func (s *setupReplaySession) RunMCPTurn(_ context.Context, req driver.TurnRequest) (driver.TurnResult, error) {
	s.prompts = append(s.prompts, req.Prompt)
	out := s.turns[min(s.turnIdx, len(s.turns)-1)]
	s.turnIdx++
	return driver.TurnResult{
		Run: agy.Run{
			Envelope: agy.Envelope{
				ConversationID:   "conv-setup",
				StructuredOutput: json.RawMessage(out),
			},
		},
	}, nil
}

func (s *setupReplaySession) ReplayFlow(_ context.Context, _, flowRelPath string, _ bool) ([]byte, error) {
	s.replayCalls = append(s.replayCalls, flowRelPath)
	if err, ok := s.replays[flowRelPath]; ok {
		return []byte("replay output for " + flowRelPath), err
	}
	return nil, nil
}

func TestReproduceRejectsNoAssertionSetupFlowFailureAndErrReplaySetupFailed(t *testing.T) {
	baseCfg := makeSessionConfig(t, `{}`, nil, "")
	baseCfg.Provider = uiverify.ProviderMaestro
	baseCfg.Platform = uiverify.PlatformIOS
	sess, err := driver.OpenSession(t.Context(), baseCfg)
	if err != nil {
		t.Fatalf("OpenSession = %v", err)
	}
	defer sess.Close(t.Context())

	// 1. Flow without explicit assertion triggers repair retry; attempt 2 with setup_flow_yaml (exit 0) + assertion (exit 1) succeeds.
	noAssertReply := `{"status":"reproduced","summary":"Bug","observed":"Broken","steps_tried":["open"],"flow_yaml":"appId: com.example.app\n---\n- launchApp\n- tapOn: Save\n"}`
	goodReply := `{"status":"reproduced","summary":"Bug","observed":"Broken","steps_tried":["open"],"setup_flow_yaml":"appId: com.example.app\n---\n- launchApp\n- tapOn: Settings\n","flow_yaml":"appId: com.example.app\n---\n- launchApp\n- tapOn: Settings\n- assertVisible: Export\n"}`
	s1 := &setupReplaySession{
		Session: sess,
		turns:   []string{noAssertReply, goodReply},
		replays: map[string]error{
			"repro-setup.yaml": nil,
			"repro.yaml":       errors.New("exit status 1"),
		},
	}
	rDir := t.TempDir()
	resp1, err := (Verifier{}).Reproduce(t.Context(), ReproRequest{
		TicketKey:   "BUG-101",
		TicketTitle: "Missing Export",
		CheckoutDir: t.TempDir(),
		ReproDir:    rDir,
		Platform:    uiverify.PlatformIOS,
		Target:      driver.TargetConfig{AppID: "com.example.app"},
		Session:     s1,
	})
	if err != nil {
		t.Fatalf("Reproduce(1) = %v", err)
	}
	if resp1.Result.Status != uiverify.ReproStatusReproduced || !resp1.Result.ReplayConfirmedRed || resp1.Result.Attempts != 2 {
		t.Fatalf("resp1 = %+v, want reproduced+ReplayConfirmedRed after 2 attempts", resp1.Result)
	}
	if !strings.Contains(s1.prompts[1], "at least one explicit assertion") {
		t.Fatalf("attempt 2 prompt missing assertion feedback:\n%s", s1.prompts[1])
	}
	if !slices.Equal(s1.replayCalls, []string{"repro-setup.yaml", "repro.yaml"}) {
		t.Fatalf("replayCalls = %v, want [repro-setup.yaml repro.yaml]", s1.replayCalls)
	}
	if _, err := os.Stat(filepath.Join(rDir, "repro-setup.yaml")); !os.IsNotExist(err) {
		t.Fatalf("expected temporary repro-setup.yaml to be cleaned up, stat err=%v", err)
	}

	// 2. Failing setup_flow_yaml is NEVER accepted as Red; downgrades to not_reproduced after retries.
	s2 := &setupReplaySession{
		Session: sess,
		turns:   []string{goodReply, goodReply},
		replays: map[string]error{
			"repro-setup.yaml": errors.New("exit status 1"),
		},
	}
	resp2, err := (Verifier{}).Reproduce(t.Context(), ReproRequest{
		TicketKey:   "BUG-102",
		TicketTitle: "Setup fails",
		CheckoutDir: t.TempDir(),
		ReproDir:    t.TempDir(),
		Platform:    uiverify.PlatformIOS,
		Target:      driver.TargetConfig{AppID: "com.example.app"},
		Session:     s2,
	})
	if err != nil {
		t.Fatalf("Reproduce(2) = %v", err)
	}
	if resp2.Result.Status != uiverify.ReproStatusNotReproduced || resp2.Result.ReplayConfirmedRed {
		t.Fatalf("resp2 = %+v, want not_reproduced when setup_flow_yaml fails", resp2.Result)
	}
	if !strings.Contains(s2.prompts[1], "setup_flow_yaml failed") {
		t.Fatalf("attempt 2 prompt missing setup_flow_yaml feedback:\n%s", s2.prompts[1])
	}

	// 3. Playwright ErrReplaySetupFailed (exit 3) triggers retry and never counts as Red.
	s3 := &setupReplaySession{
		Session: sess,
		turns:   []string{goodReply, goodReply},
		replays: map[string]error{
			"repro-setup.yaml": nil,
			"repro.yaml":       driver.ErrReplaySetupFailed,
		},
	}
	resp3, err := (Verifier{}).Reproduce(t.Context(), ReproRequest{
		TicketKey:   "BUG-103",
		TicketTitle: "Setup steps exit 3",
		CheckoutDir: t.TempDir(),
		ReproDir:    t.TempDir(),
		Platform:    uiverify.PlatformIOS,
		Target:      driver.TargetConfig{AppID: "com.example.app"},
		Session:     s3,
	})
	if err != nil {
		t.Fatalf("Reproduce(3) = %v", err)
	}
	if resp3.Result.Status != uiverify.ReproStatusNotReproduced || resp3.Result.ReplayConfirmedRed {
		t.Fatalf("resp3 = %+v, want not_reproduced on ErrReplaySetupFailed", resp3.Result)
	}
	if !strings.Contains(s3.prompts[1], "setup_steps failed") {
		t.Fatalf("attempt 2 prompt missing setup_steps feedback:\n%s", s3.prompts[1])
	}

	// 4. Passing setup_flow_yaml followed by Red repro.yaml confirms Red and removes temp setup file.
	rdir4 := t.TempDir()
	s4 := &setupReplaySession{
		Session: sess,
		turns:   []string{goodReply},
		replays: map[string]error{
			"repro-setup.yaml": nil,
			"repro.yaml":       errors.New("assertion failed"),
		},
	}
	resp4, err := (Verifier{}).Reproduce(t.Context(), ReproRequest{
		TicketKey:   "BUG-104",
		TicketTitle: "Setup passes then bug fails Red",
		CheckoutDir: t.TempDir(),
		ReproDir:    rdir4,
		Platform:    uiverify.PlatformIOS,
		Target:      driver.TargetConfig{AppID: "com.example.app"},
		Session:     s4,
	})
	if err != nil || resp4.Result.Status != uiverify.ReproStatusReproduced || !resp4.Result.ReplayConfirmedRed {
		t.Fatalf("resp4 = %+v, %v; want reproduced red=true", resp4.Result, err)
	}
	if _, statErr := os.Stat(filepath.Join(rdir4, "repro-setup.yaml")); !os.IsNotExist(statErr) {
		t.Fatalf("expected temp repro-setup.yaml removed, statErr=%v", statErr)
	}

	// 5. Unsafe setup_flow_yaml is rejected before replay.
	unsafeSetupReply := `{"status":"reproduced","summary":"Bug","observed":"Broken","steps_tried":["step1"],"setup_flow_yaml":"appId: com.example.app\n---\n- runScript: evil.js\n","flow_yaml":"appId: com.example.app\n---\n- launchApp\n- assertVisible: Fixed\n"}`
	s5 := &setupReplaySession{Session: sess, turns: []string{unsafeSetupReply, unsafeSetupReply}}
	resp5, err := (Verifier{}).Reproduce(t.Context(), ReproRequest{
		TicketKey:   "BUG-105",
		TicketTitle: "Unsafe setup_flow_yaml",
		CheckoutDir: t.TempDir(),
		ReproDir:    t.TempDir(),
		Platform:    uiverify.PlatformIOS,
		Target:      driver.TargetConfig{AppID: "com.example.app"},
		Session:     s5,
	})
	if err != nil || resp5.Result.Status != uiverify.ReproStatusNotReproduced {
		t.Fatalf("resp5 = %+v, %v; want not_reproduced", resp5.Result, err)
	}

	// 6. Infra error, timeout, or context cancellation during setup_flow_yaml returns unverifiable immediately.
	for _, tc := range []struct {
		name   string
		err    error
		cancel bool
	}{
		{"infra", driver.ErrReplayInfra, false},
		{"timeout", context.DeadlineExceeded, false},
		{"canceled", context.Canceled, true},
	} {
		ctx6 := t.Context()
		if tc.cancel {
			var cancelFn context.CancelFunc
			ctx6, cancelFn = context.WithCancel(ctx6)
			cancelFn()
		}
		s6 := &setupReplaySession{
			Session: sess,
			turns:   []string{goodReply},
			replays: map[string]error{"repro-setup.yaml": tc.err},
		}
		resp6, err := (Verifier{}).Reproduce(ctx6, ReproRequest{
			TicketKey:   "BUG-106-" + tc.name,
			TicketTitle: "Setup " + tc.name,
			CheckoutDir: t.TempDir(),
			ReproDir:    t.TempDir(),
			Platform:    uiverify.PlatformIOS,
			Target:      driver.TargetConfig{AppID: "com.example.app"},
			Session:     s6,
		})
		if err != nil || resp6.Result.Status != uiverify.ReproStatusUnverifiable {
			t.Fatalf("resp6(%s) = %+v, %v; want unverifiable", tc.name, resp6.Result, err)
		}
	}

	// 6b. Secret-bearing or oversized setup_flow_yaml is rejected before replay.
	fakeTok := "ghp_" + strings.Repeat("d", 36)
	secretSetupReply := `{"status":"reproduced","summary":"Bug","observed":"Broken","steps_tried":["step1"],"setup_flow_yaml":"appId: com.example.app\n---\n- inputText: ` + fakeTok + `\n","flow_yaml":"appId: com.example.app\n---\n- launchApp\n- assertVisible: Fixed\n"}`
	sSecret := &setupReplaySession{Session: sess, turns: []string{secretSetupReply, secretSetupReply}}
	respSecret, err := (Verifier{}).Reproduce(t.Context(), ReproRequest{
		TicketKey:   "BUG-107",
		TicketTitle: "Secret setup",
		CheckoutDir: t.TempDir(),
		ReproDir:    t.TempDir(),
		Platform:    uiverify.PlatformIOS,
		Target:      driver.TargetConfig{AppID: "com.example.app"},
		Session:     sSecret,
	})
	if err != nil || respSecret.Result.Status != uiverify.ReproStatusNotReproduced {
		t.Fatalf("respSecret = %+v, %v; want not_reproduced", respSecret.Result, err)
	}

	oversizedSetup := "appId: com.example.app\\n---\\n- tapOn: " + strings.Repeat("a", uiverify.MaxReproFlowBytes)
	bigSetupReply := `{"status":"reproduced","summary":"Bug","observed":"Broken","steps_tried":["step1"],"setup_flow_yaml":"` + oversizedSetup + `","flow_yaml":"appId: com.example.app\n---\n- launchApp\n- assertVisible: Fixed\n"}`
	sBig := &setupReplaySession{Session: sess, turns: []string{bigSetupReply, bigSetupReply}}
	respBig, err := (Verifier{}).Reproduce(t.Context(), ReproRequest{
		TicketKey:   "BUG-108",
		TicketTitle: "Oversized setup",
		CheckoutDir: t.TempDir(),
		ReproDir:    t.TempDir(),
		Platform:    uiverify.PlatformIOS,
		Target:      driver.TargetConfig{AppID: "com.example.app"},
		Session:     sBig,
	})
	if err != nil || respBig.Result.Status != uiverify.ReproStatusNotReproduced {
		t.Fatalf("respBig = %+v, %v; want not_reproduced", respBig.Result, err)
	}

	// 7. reproSetupRelPath handles .pw.json, .yaml, and extensionless defaults.
	if got := reproSetupRelPath("repro.pw.json"); got != "repro-setup.pw.json" {
		t.Fatalf("reproSetupRelPath(repro.pw.json) = %q", got)
	}
	if got := reproSetupRelPath("repro.yaml"); got != "repro-setup.yaml" {
		t.Fatalf("reproSetupRelPath(repro.yaml) = %q", got)
	}
	if got := reproSetupRelPath("repro"); got != "repro-setup.yaml" {
		t.Fatalf("reproSetupRelPath(repro) = %q", got)
	}
	// 8. normalizeReproFlowForSession applies valid session normalization and ignores unchanged/invalid output.
	if got := normalizeReproFlowForSession(normStubSession{Session: sess, out: "appId: com.example.app\n---\n- assertVisible: Norm\n"}, "appId: com.example.app\n---\n- assertVisible: Raw\n", false); !strings.Contains(got, "Norm") {
		t.Fatalf("normalizeReproFlowForSession = %q, want normalized output", got)
	}
	if got := normalizeReproFlowForSession(normStubSession{Session: sess, out: "appId: com.example.app\n---\n- runScript: evil.js\n"}, "appId: com.example.app\n---\n- assertVisible: Raw\n", false); !strings.Contains(got, "Raw") {
		t.Fatalf("normalizeReproFlowForSession(unsafe) = %q, want original", got)
	}
}

type normStubSession struct {
	Session
	out string
}

func (n normStubSession) NormalizeReproFlow(string) string { return n.out }
