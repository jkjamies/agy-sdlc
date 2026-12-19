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

	"github.com/jkjamies/agy-sdlc/internal/platform/agy"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
	"github.com/jkjamies/agy-sdlc/internal/verifier/driver"
)

type stubBFFPlatform struct {
	name string
}

func (p stubBFFPlatform) Name() string          { return p.name }
func (p stubBFFPlatform) NeedsDeviceLock() bool { return false }
func (p stubBFFPlatform) Acquire(_ context.Context, cfg driver.SessionConfig) (driver.DeviceInfo, driver.RunningProc, error) {
	return driver.DeviceInfo{Platform: p.name, ID: cfg.URL, Name: "bff-local"}, nil, nil
}
func (p stubBFFPlatform) Shutdown(_ context.Context, _ driver.SessionConfig, _ driver.DeviceInfo, _ driver.RunningProc) error {
	return nil
}
func (p stubBFFPlatform) CaptureScreenshot(_ context.Context, _ driver.SessionConfig, _ driver.DeviceInfo, _, _ string) error {
	return driver.ErrUnsupported
}
func (p stubBFFPlatform) StartRecording(_ context.Context, _ driver.SessionConfig, _ driver.DeviceInfo, _, _ string) (driver.Recording, error) {
	return nil, driver.ErrUnsupported
}

type stubBFFProvider struct {
	name             string
	platform         string
	defaultReproFlow string
	replayErr        error
	hints            driver.PromptHints
}

func (p stubBFFProvider) Name() string                      { return p.name }
func (p stubBFFProvider) SupportsPlatform(plat string) bool { return plat == p.platform }
func (p stubBFFProvider) FlowExtensions() []string          { return []string{".http"} }
func (p stubBFFProvider) DefaultReproFlowFile() string      { return p.defaultReproFlow }
func (p stubBFFProvider) IsActionTool(toolName string) bool { return toolName == "call_mcp_tool" }
func (p stubBFFProvider) PromptHints() driver.PromptHints   { return p.hints }
func (p stubBFFProvider) ValidateFlow(string, bool) error   { return nil }
func (p stubBFFProvider) Warmup(context.Context, driver.SessionConfig, driver.DeviceInfo) error {
	return driver.ErrUnsupported
}
func (p stubBFFProvider) ReplayFlow(context.Context, driver.SessionConfig, driver.DeviceInfo, string, string, bool) ([]byte, error) {
	return nil, p.replayErr
}

func TestVerifyAndReproduceWithHeadlessBFFProvider(t *testing.T) {
	var capturedVerifyPrompt, capturedReproPrompt string
	verifyReply := `{
		"status": "passed",
		"summary": "All BFF endpoints returned expected payloads.",
		"criteria": [
			{"id": "V1", "status": "passed", "observed": "GET /items returned 200"},
			{"id": "V2", "status": "passed", "observed": "POST /items returned 201"}
		]
	}`
	reproReply := `{
		"status": "reproduced",
		"summary": "POST /items returned 500 on empty title",
		"observed": "HTTP 500 Internal Server Error",
		"steps_tried": ["POST /items with empty title"]
	}`

	vVerify := Verifier{
		SessionConfig: driver.SessionConfig{
			ProviderImpl: stubBFFProvider{
				name:             "http-bff",
				platform:         "bff",
				defaultReproFlow: "repro.http",
				replayErr:        driver.ErrUnsupported,
				hints: driver.PromptHints{
					VerifyEvidence:   "Invoke the HTTP MCP tool and verify status codes and JSON payloads.",
					VerifyTargetNote: "Target base URL is {{TARGET_URL}}.",
				},
			},
			PlatformImpl: stubBFFPlatform{name: "bff"},
			RunAgy: func(_ context.Context, _ agy.Runner, _, prompt string) (agy.Run, error) {
				capturedVerifyPrompt = prompt
				return agy.Run{
					Envelope: agy.Envelope{
						StructuredOutput: json.RawMessage(verifyReply),
					},
				}, nil
			},
		},
	}

	verifyDir := t.TempDir()
	resp, err := vVerify.Verify(t.Context(), Request{
		TicketKey:   "BFF-1",
		TicketTitle: "Fix item creation",
		Plan:        samplePlan(),
		ReproFlow:   "POST /items",
		CheckoutDir: t.TempDir(),
		VerifyDir:   verifyDir,
		Provider:    "http-bff",
		Platform:    "bff",
		RecordVideo: true,
		Target:      driver.TargetConfig{URL: "http://127.0.0.1:8080"},
	})
	if err != nil {
		t.Fatalf("Verify(bff) = %v", err)
	}
	if resp.Result.Status != uiverify.StatusPassed {
		t.Fatalf("Verify status = %q, warnings=%q", resp.Result.Status, resp.Result.Warnings)
	}
	if resp.Result.Provider != "http-bff" || resp.Result.Platform != "bff" {
		t.Fatalf("provider/platform = %q/%q", resp.Result.Provider, resp.Result.Platform)
	}
	if resp.Result.ReproReplayStatus != uiverify.ReplayStatusSkipped {
		t.Fatalf("ReproReplayStatus = %q, want skipped", resp.Result.ReproReplayStatus)
	}
	// ErrUnsupported for screenshots, video, and warmup must produce zero warnings.
	if len(resp.Result.Warnings) != 0 {
		t.Fatalf("expected 0 warnings for ErrUnsupported capabilities, got %q", resp.Result.Warnings)
	}
	if !strings.Contains(capturedVerifyPrompt, "http://127.0.0.1:8080") || !strings.Contains(capturedVerifyPrompt, "HTTP MCP tool") {
		t.Fatalf("prompt missing URL or provider hints:\n%s", capturedVerifyPrompt)
	}

	// Reproducer with provider that has no deterministic flow file (DefaultReproFlowFile == "").
	vRepro := Verifier{
		SessionConfig: driver.SessionConfig{
			ProviderImpl: stubBFFProvider{
				name:             "cloud-probe",
				platform:         "cloud",
				defaultReproFlow: "",
				hints: driver.PromptHints{
					ReproEvidence:   "record HTTP status and response body.",
					ReproFlowRules:  "Document the exact failing request sequence.",
					ReproTargetNote: "Probe {{TARGET_URL}}.",
				},
			},
			PlatformImpl: stubBFFPlatform{name: "cloud"},
			RunAgy: func(_ context.Context, _ agy.Runner, _, prompt string) (agy.Run, error) {
				capturedReproPrompt = prompt
				return agy.Run{
					Envelope: agy.Envelope{
						StructuredOutput: json.RawMessage(reproReply),
					},
				}, nil
			},
		},
	}

	reproRes, err := vRepro.Reproduce(t.Context(), ReproRequest{
		TicketKey:   "CLD-2",
		TicketTitle: "Empty title returns 500",
		BaseSHA:     "abc1234",
		CheckoutDir: t.TempDir(),
		ReproDir:    t.TempDir(),
		Provider:    "cloud-probe",
		Platform:    "cloud",
		RecordVideo: true,
		Target:      driver.TargetConfig{URL: "https://staging.example.test"},
	})
	if err != nil {
		t.Fatalf("Reproduce(cloud) = %v", err)
	}
	if reproRes.Result.Status != uiverify.ReproStatusReproduced {
		t.Fatalf("Reproduce status = %q, summary=%q", reproRes.Result.Status, reproRes.Result.Summary)
	}
	if len(reproRes.Result.Warnings) != 0 {
		t.Fatalf("expected 0 warnings on headless cloud repro, got %q", reproRes.Result.Warnings)
	}
	if !strings.Contains(capturedReproPrompt, "https://staging.example.test") || !strings.Contains(capturedReproPrompt, "Document the exact failing request sequence.") {
		t.Fatalf("repro prompt missing URL or provider hints:\n%s", capturedReproPrompt)
	}

	// Reproducer with DefaultReproFlowFile set and ReplayFlow returning ErrUnsupported keeps flow without failing.
	vReproNoReplay := Verifier{
		SessionConfig: driver.SessionConfig{
			ProviderImpl: stubBFFProvider{
				name:             "http-bff",
				platform:         "bff",
				defaultReproFlow: "repro.http",
				replayErr:        driver.ErrUnsupported,
			},
			PlatformImpl: stubBFFPlatform{name: "bff"},
			RunAgy: func(_ context.Context, _ agy.Runner, _, _ string) (agy.Run, error) {
				return agy.Run{
					Envelope: agy.Envelope{
						StructuredOutput: json.RawMessage(`{
							"status": "reproduced",
							"summary": "reproduced",
							"observed": "500 error",
							"steps_tried": ["POST /items"],
							"flow_yaml": "POST /items\n"
						}`),
					},
				}, nil
			},
		},
	}
	reproDir2 := t.TempDir()
	reproRes2, err := vReproNoReplay.Reproduce(t.Context(), ReproRequest{
		TicketKey:   "BFF-3",
		TicketTitle: "No replay",
		CheckoutDir: t.TempDir(),
		ReproDir:    reproDir2,
		Provider:    "http-bff",
		Platform:    "bff",
		Target:      driver.TargetConfig{URL: "http://127.0.0.1:8080"},
	})
	if err != nil {
		t.Fatalf("Reproduce(no-replay) = %v", err)
	}
	if reproRes2.Result.Status != uiverify.ReproStatusReproduced || reproRes2.Result.FlowPath != "repro.http" || reproRes2.Result.ReplayConfirmedRed {
		t.Fatalf("unexpected no-replay repro result: %+v", reproRes2.Result)
	}
	if !strings.Contains(strings.Join(reproRes2.Result.Warnings, "\n"), "not replay-confirmed") {
		t.Fatalf("expected not replay-confirmed warning, got %q", reproRes2.Result.Warnings)
	}
	if _, err := os.Stat(filepath.Join(reproDir2, "repro.http")); err != nil {
		t.Fatalf("expected repro.http to remain written: %v", err)
	}
	if !slices.Contains(reproRes2.Result.Artifacts.Flows, "repro.http") {
		t.Fatalf("expected repro.http in manifest flows: %q", reproRes2.Result.Artifacts.Flows)
	}

	// ErrReplayInfra must downgrade Reproduce to unverifiable instead of confirming Red.
	vReproInfra := Verifier{
		SessionConfig: driver.SessionConfig{
			ProviderImpl: stubBFFProvider{
				name:             "http-bff",
				platform:         "bff",
				defaultReproFlow: "repro.http",
				replayErr:        errors.Join(driver.ErrReplayInfra, errors.New("connection refused")),
			},
			PlatformImpl: stubBFFPlatform{name: "bff"},
			RunAgy: func(_ context.Context, _ agy.Runner, _, _ string) (agy.Run, error) {
				return agy.Run{
					Envelope: agy.Envelope{
						StructuredOutput: json.RawMessage(`{
							"status": "reproduced",
							"summary": "reproduced",
							"observed": "500 error",
							"steps_tried": ["POST /items"],
							"flow_yaml": "POST /items\n"
						}`),
					},
				}, nil
			},
		},
	}
	reproDir3 := t.TempDir()
	reproRes3, err := vReproInfra.Reproduce(t.Context(), ReproRequest{
		TicketKey:   "BFF-4",
		TicketTitle: "Infra error",
		CheckoutDir: t.TempDir(),
		ReproDir:    reproDir3,
		Provider:    "http-bff",
		Platform:    "bff",
		Target:      driver.TargetConfig{URL: "http://127.0.0.1:8080"},
	})
	if err != nil {
		t.Fatalf("Reproduce(infra) = %v", err)
	}
	if reproRes3.Result.Status != uiverify.ReproStatusUnverifiable || reproRes3.Result.ReplayConfirmedRed {
		t.Fatalf("expected unverifiable on ErrReplayInfra, got %+v", reproRes3.Result)
	}
	if _, statErr := os.Stat(filepath.Join(reproDir3, "repro.http")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("expected repro.http removed on ErrReplayInfra, statErr=%v", statErr)
	}

	// Secret-bearing Target.URL and DeviceInfo.ID must be redacted before reaching prompts.
	fakeTok := "ghp_" + strings.Repeat("a", 36)
	secretURL := "https://example.test/?token=" + fakeTok
	var secretVerifyPrompt, secretReproPrompt string
	vSecret := Verifier{
		SessionConfig: driver.SessionConfig{
			ProviderImpl: stubBFFProvider{
				name:             "http-bff",
				platform:         "bff",
				defaultReproFlow: "",
				hints: driver.PromptHints{
					VerifyTargetNote: "Call {{TARGET_URL}} on {{DEVICE_ID}}.",
					ReproTargetNote:  "Call {{TARGET_URL}} on {{DEVICE_ID}}.",
				},
			},
			PlatformImpl: stubBFFPlatform{name: "bff"},
			RunAgy: func(_ context.Context, _ agy.Runner, _, prompt string) (agy.Run, error) {
				if strings.Contains(prompt, "Upfront Verification Plan") {
					secretVerifyPrompt = prompt
					return agy.Run{Envelope: agy.Envelope{StructuredOutput: json.RawMessage(verifyReply)}}, nil
				}
				secretReproPrompt = prompt
				return agy.Run{Envelope: agy.Envelope{StructuredOutput: json.RawMessage(reproReply)}}, nil
			},
		},
	}
	verifySecretReq := Request{
		TicketKey:   "BFF-5",
		TicketTitle: "Redact URL",
		Plan:        samplePlan(),
		CheckoutDir: t.TempDir(),
		VerifyDir:   t.TempDir(),
		Provider:    "http-bff",
		Platform:    "bff",
		Target:      driver.TargetConfig{URL: secretURL},
	}
	if _, err := vSecret.Verify(t.Context(), verifySecretReq); err != nil {
		t.Fatalf("Verify(secret URL) = %v", err)
	}
	reproSecretReq := ReproRequest{
		TicketKey:   "BFF-5",
		TicketTitle: "Redact URL",
		CheckoutDir: t.TempDir(),
		ReproDir:    t.TempDir(),
		Provider:    "http-bff",
		Platform:    "bff",
		Target:      driver.TargetConfig{URL: secretURL},
	}
	if _, err := vSecret.Reproduce(t.Context(), reproSecretReq); err != nil {
		t.Fatalf("Reproduce(secret URL) = %v", err)
	}
	if strings.Contains(secretVerifyPrompt, fakeTok) || strings.Contains(secretReproPrompt, fakeTok) {
		t.Fatalf("secret token leaked into rendered prompt")
	}
	if !strings.Contains(secretVerifyPrompt, "[REDACTED:") || !strings.Contains(secretReproPrompt, "[REDACTED:") {
		t.Fatalf("expected [REDACTED:...] marker in rendered prompts")
	}
}

func TestVerifyAndReproduceWithBuiltInPlaywrightWebProvider(t *testing.T) {
	t.Parallel()

	var capturedVerifySettings, capturedReproSettings string
	var capturedVerifyPrompt, capturedReproPrompt string
	replayCalls := 0
	var replayExitErr error

	// Use built-in LookupProvider("playwright") and LookupPlatform("web") with :0 ephemeral port.
	verifyFlow := `{"url":"/dashboard","steps":[{"action":"expect_visible","locator":{"role":"heading","name":"Orders"}}]}`
	reproReply := `{
		"status": "reproduced",
		"summary": "Orders heading missing on /dashboard",
		"observed": "Blank error state rendered",
		"steps_tried": ["Navigate to /dashboard", "Check Orders heading"],
		"flow_yaml": "{\"url\":\"/dashboard\",\"steps\":[{\"action\":\"expect_visible\",\"locator\":{\"role\":\"heading\",\"name\":\"Orders\"}}]}"
	}`

	pngHeader := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 0}

	// 1. Pre-planning Reproduce: deterministic Red replay (exit 1) writes repro.pw.json and confirms Red.
	replayExitErr = stubExitCodeError(1)
	vRepro := Verifier{
		SessionConfig: driver.SessionConfig{
			Exec: func(_ context.Context, _ string, _ []string, argv []string) ([]byte, []byte, error) {
				if len(argv) >= 2 && strings.HasSuffix(argv[1], ".mjs") {
					replayCalls++
					return nil, []byte("step[0] expect_visible failed\n"), replayExitErr
				}
				return []byte("ok\n"), nil, nil
			},
			Start: func(_ context.Context, _ string, _ []string, _ []string) (driver.RunningProc, error) {
				return &stubRunningProc{done: make(chan error, 1)}, nil
			},
			RunAgy: func(_ context.Context, r agy.Runner, dir, prompt string) (agy.Run, error) {
				capturedReproSettings = r.Settings
				capturedReproPrompt = prompt
				_ = os.WriteFile(filepath.Join(dir, "repro-bug.png"), pngHeader, 0o600)
				return agy.Run{Envelope: agy.Envelope{StructuredOutput: json.RawMessage(reproReply)}}, nil
			},
		},
	}

	reproDir := t.TempDir()
	reproRes, err := vRepro.Reproduce(t.Context(), ReproRequest{
		TicketKey:   "WEB-101",
		TicketTitle: "Dashboard Orders heading missing",
		BaseSHA:     "deadbeef",
		CheckoutDir: t.TempDir(),
		ReproDir:    reproDir,
		Provider:    uiverify.ProviderPlaywright,
		Platform:    uiverify.PlatformWeb,
		Target: driver.TargetConfig{
			URL:            "http://127.0.0.1:$AGY_TARGET_PORT",
			AllowedOrigins: []string{"http://127.0.0.1:4000"},
			Viewport:       "1440x900",
			ReadyCheck:     []repoconfig.Command{{"true"}},
		},
	})
	if err != nil {
		t.Fatalf("Reproduce(playwright/web) = %v", err)
	}
	if reproRes.Result.Status != uiverify.ReproStatusReproduced || !reproRes.Result.ReplayConfirmedRed || reproRes.Result.FlowPath != "repro.pw.json" {
		t.Fatalf("unexpected web repro result: %+v", reproRes.Result)
	}
	if replayCalls != 1 {
		t.Fatalf("replayCalls = %d, want 1", replayCalls)
	}
	if strings.Contains(capturedReproPrompt, "$AGY_TARGET_PORT") || !strings.Contains(capturedReproPrompt, "http://127.0.0.1:") {
		t.Fatalf("repro prompt should contain resolved loopback URL, not placeholder:\n%s", capturedReproPrompt)
	}
	if !strings.Contains(capturedReproSettings, "playwright/browser_navigate") {
		t.Fatalf("expected default Playwright tools in repro settings, got %s", capturedReproSettings)
	}

	// 2. Post-edit Verify: deterministic Green replay (exit 0), default tools resolved
	// from SessionConfig.Provider when req.Provider is empty, and multi-dot executed_flow retained.
	replayExitErr = nil
	verifyReplyWithFlow := `{
		"status": "passed",
		"summary": "Dashboard Orders heading rendered cleanly.",
		"criteria": [
			{"id": "V1", "status": "passed", "observed": "Orders heading visible", "evidence_files": ["v1-dashboard.png"], "executed_flow": "checkout.pw.json"},
			{"id": "V2", "status": "passed", "observed": "No console or 5xx errors"}
		]
	}`
	vVerify := Verifier{
		SessionConfig: driver.SessionConfig{
			Provider: uiverify.ProviderPlaywright,
			Platform: uiverify.PlatformWeb,
			Exec: func(_ context.Context, _ string, _ []string, argv []string) ([]byte, []byte, error) {
				if len(argv) >= 2 && strings.HasSuffix(argv[1], ".mjs") {
					replayCalls++
					return []byte("playwright replay passed (1 step(s))\n"), nil, nil
				}
				return []byte("ok\n"), nil, nil
			},
			RunAgy: func(_ context.Context, r agy.Runner, dir, prompt string) (agy.Run, error) {
				capturedVerifySettings = r.Settings
				capturedVerifyPrompt = prompt
				_ = os.WriteFile(filepath.Join(dir, "v1-dashboard.png"), pngHeader, 0o600)
				_ = os.WriteFile(filepath.Join(dir, "checkout.pw.json"), []byte(verifyFlow), 0o600)
				return agy.Run{Envelope: agy.Envelope{StructuredOutput: json.RawMessage(verifyReplyWithFlow)}}, nil
			},
		},
	}

	verifyDir := t.TempDir()
	verifyRes, err := vVerify.Verify(t.Context(), Request{
		TicketKey:   "WEB-101",
		TicketTitle: "Dashboard Orders heading missing",
		Plan:        samplePlan(),
		ReproFlow:   reproRes.Result.FlowYAML,
		CheckoutDir: t.TempDir(),
		VerifyDir:   verifyDir,
		Target: driver.TargetConfig{
			URL:        "http://127.0.0.1:0",
			ReadyCheck: []repoconfig.Command{{"true"}},
		},
	})
	if err != nil {
		t.Fatalf("Verify(playwright/web) = %v", err)
	}
	if verifyRes.Result.Status != uiverify.StatusPassed || verifyRes.Result.ReproReplayStatus != uiverify.ReplayStatusPassed {
		t.Fatalf("unexpected web verify result: %+v", verifyRes.Result)
	}
	if len(verifyRes.Result.Warnings) != 0 {
		t.Fatalf("expected 0 warnings for Playwright web verify, got %q", verifyRes.Result.Warnings)
	}
	if !slices.Contains(verifyRes.Result.Artifacts.Flows, "repro.pw.json") || !slices.Contains(verifyRes.Result.Artifacts.Flows, "checkout.pw.json") {
		t.Fatalf("expected repro.pw.json and checkout.pw.json in manifest flows, got %v", verifyRes.Result.Artifacts.Flows)
	}
	if len(verifyRes.Result.Criteria) == 0 || verifyRes.Result.Criteria[0].ExecutedFlow != "checkout.pw.json" {
		t.Fatalf("expected executed_flow checkout.pw.json retained, got %+v", verifyRes.Result.Criteria)
	}
	if !strings.Contains(capturedVerifyPrompt, "Replayed repro.pw.json:") || strings.Contains(capturedVerifyPrompt, ":0") {
		t.Fatalf("unexpected verify prompt:\n%s", capturedVerifyPrompt)
	}
	if !strings.Contains(capturedVerifySettings, "playwright/browser_take_screenshot") {
		t.Fatalf("expected default Playwright tools in verify settings, got %s", capturedVerifySettings)
	}
	// RecordVideo=false on vVerify above must omit video tools and video prompt instructions.
	if strings.Contains(capturedVerifySettings, "browser_start_video") || strings.Contains(capturedVerifyPrompt, "browser_start_video") {
		t.Fatalf("RecordVideo=false unexpectedly included Playwright video tools or prompt note")
	}

	// RecordVideo=true enables browser_start_video/browser_stop_video, injects VideoRecordingNote,
	// and syncs ephemeral recording.webm into verifyDir -> Artifacts.Video.
	validWebM := append([]byte{0x1a, 0x45, 0xdf, 0xa3}, make([]byte, 32)...)
	var recPrompt, recSettings string
	vVerifyRec := Verifier{
		SessionConfig: driver.SessionConfig{
			Provider: uiverify.ProviderPlaywright,
			Platform: uiverify.PlatformWeb,
			URL:      "http://127.0.0.1:0",
			Exec: func(_ context.Context, _ string, _ []string, _ []string) ([]byte, []byte, error) {
				return []byte("ok\n"), nil, nil
			},
			Start: func(_ context.Context, _ string, _ []string, _ []string) (driver.RunningProc, error) {
				return &stubRunningProc{done: make(chan error, 1)}, nil
			},
			RunAgy: func(_ context.Context, r agy.Runner, workDir, prompt string) (agy.Run, error) {
				recPrompt = prompt
				recSettings = r.Settings
				_ = os.WriteFile(filepath.Join(workDir, "recording.webm"), validWebM, 0o600)
				return agy.Run{Envelope: agy.Envelope{StructuredOutput: json.RawMessage(`{
					"status": "passed",
					"summary": "All checks passed with video",
					"criteria": [{"id": "V1", "status": "passed", "observed": "ok"}]
				}`)}}, nil
			},
		},
	}
	recRes, err := vVerifyRec.Verify(t.Context(), Request{
		TicketKey:   "WEB-102",
		TicketTitle: "Verify video recording",
		Plan:        samplePlan(),
		CheckoutDir: t.TempDir(),
		VerifyDir:   t.TempDir(),
		RecordVideo: true,
		Target: driver.TargetConfig{
			URL:        "http://127.0.0.1:0",
			ReadyCheck: []repoconfig.Command{{"true"}},
		},
	})
	if err != nil {
		t.Fatalf("Verify(playwright/web RecordVideo=true) = %v", err)
	}
	if !strings.Contains(recSettings, "playwright/browser_start_video") || !strings.Contains(recSettings, "playwright/browser_stop_video") {
		t.Fatalf("RecordVideo=true missing video tools in settings: %s", recSettings)
	}
	if !strings.Contains(recPrompt, "browser_start_video") || !strings.Contains(recPrompt, "recording.webm") {
		t.Fatalf("RecordVideo=true missing video recording instructions in prompt:\n%s", recPrompt)
	}
	if recRes.Result.Artifacts.Video != "recording.webm" || recRes.Result.Artifacts.VideoBytes != int64(len(validWebM)) {
		t.Fatalf("expected recording.webm in manifest, got %+v", recRes.Result.Artifacts)
	}
}

type stubRunningProc struct{ done chan error }

func (p *stubRunningProc) Signal(os.Signal) error {
	select {
	case p.done <- nil:
	default:
	}
	return nil
}
func (p *stubRunningProc) Wait() error { return <-p.done }
func (p *stubRunningProc) Kill() error { return p.Signal(os.Kill) }

type stubExitCodeError int

func (e stubExitCodeError) Error() string { return "exit status" }
func (e stubExitCodeError) ExitCode() int { return int(e) }
