package verifier

import (
	"context"
	"encoding/json"
	"errors"
	"os"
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
	notReproReply := `{"status":"not_reproduced","summary":"Could not trigger freeze ghp_123456789012345678901234567890123456","observed":"Worked normally","steps_tried":["Opened login"]}`
	resp, err := (Verifier{SessionConfig: makeSessionConfig(t, notReproReply, nil, "")}).Reproduce(t.Context(), ReproRequest{
		TicketKey:   "APP-14",
		CheckoutDir: t.TempDir(),
		ReproDir:    t.TempDir(),
		Platform:    uiverify.PlatformIOS,
		Target:      driver.TargetConfig{AppID: "com.example.app"},
	})
	if err != nil || resp.Result.Status != uiverify.ReproStatusNotReproduced {
		t.Fatalf("notRepro = %+v, %v", resp.Result, err)
	}
	if strings.Contains(resp.Result.Summary, "ghp_123456") || !strings.Contains(resp.Result.Summary, "[REDACTED:") {
		t.Fatalf("summary not scrubbed: %q", resp.Result.Summary)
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
	if resp.Result.ReproReplayStatus != uiverify.ReplayStatusPassed || !strings.Contains(sawPrompt, "REPRO-REPLAY-TEST") {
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

	// 3. Unsafe ReproFlow skipped cleanly with warning.
	respSkip, err := (Verifier{SessionConfig: makeSessionConfig(t, passReply, nil, "")}).Verify(t.Context(), Request{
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
	scfgCancel := makeSessionConfig(t, `{"status":"reproduced","summary":"Bug","observed":"Broken","steps_tried":["step1"],"flow_yaml":"appId: com.x\n---\n- launchApp\n"}`, nil, "")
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
}
