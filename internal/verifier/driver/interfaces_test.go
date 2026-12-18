package driver

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jkjamies/agy-sdlc/internal/platform/agy"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
)

type stubRecording struct {
	stopped bool
	stopErr error
}

func (r *stubRecording) Stop(_ context.Context) error {
	r.stopped = true
	return r.stopErr
}

type stubPlatform struct {
	name            string
	needsLock       bool
	bootedByHarness bool
	acquireErr      error
	shutdownErr     error
	screenshotErr   error
	recordingErr    error
	rec             *stubRecording
	shutdownCalls   int
	acquiredURL     string
}

func (p *stubPlatform) Name() string          { return p.name }
func (p *stubPlatform) NeedsDeviceLock() bool { return p.needsLock }

func (p *stubPlatform) Acquire(_ context.Context, cfg SessionConfig) (DeviceInfo, RunningProc, error) {
	p.acquiredURL = cfg.URL
	if p.acquireErr != nil {
		return DeviceInfo{}, nil, p.acquireErr
	}
	return DeviceInfo{
		ID:              cfg.URL,
		Name:            p.name + "-target",
		BootedByHarness: p.bootedByHarness,
	}, nil, nil
}

func (p *stubPlatform) Shutdown(_ context.Context, _ SessionConfig, _ DeviceInfo, _ RunningProc) error {
	p.shutdownCalls++
	return p.shutdownErr
}

func (p *stubPlatform) CaptureScreenshot(_ context.Context, _ SessionConfig, _ DeviceInfo, _, dst string) error {
	if p.screenshotErr != nil {
		return p.screenshotErr
	}
	return os.WriteFile(dst, pngBytes(), 0o600)
}

func (p *stubPlatform) StartRecording(_ context.Context, _ SessionConfig, _ DeviceInfo, _, _ string) (Recording, error) {
	if p.recordingErr != nil {
		return nil, p.recordingErr
	}
	if p.rec == nil {
		p.rec = &stubRecording{}
	}
	return p.rec, nil
}

type stubProvider struct {
	name             string
	supportedPlats   []string
	warmupErr        error
	warmupCalls      int
	flowExts         []string
	defaultReproFlow string
	validateErr      error
	replayOut        []byte
	replayErr        error
	replayCalls      int
	hints            PromptHints
}

func (p *stubProvider) Name() string { return p.name }
func (p *stubProvider) SupportsPlatform(platform string) bool {
	return slices.Contains(p.supportedPlats, platform)
}

func (p *stubProvider) Warmup(_ context.Context, _ SessionConfig, _ DeviceInfo) error {
	p.warmupCalls++
	return p.warmupErr
}

func (p *stubProvider) IsActionTool(toolName string) bool {
	return toolName == "call_mcp_tool" || strings.HasPrefix(toolName, p.name+"/")
}

func (p *stubProvider) FlowExtensions() []string     { return p.flowExts }
func (p *stubProvider) DefaultReproFlowFile() string { return p.defaultReproFlow }
func (p *stubProvider) ValidateFlow(raw string, _ bool) error {
	if p.validateErr != nil {
		return p.validateErr
	}
	if strings.Contains(raw, "FORBIDDEN") {
		return errors.New("forbidden token")
	}
	return nil
}

func (p *stubProvider) ReplayFlow(_ context.Context, _ SessionConfig, _ DeviceInfo, _, _ string, _ bool) ([]byte, error) {
	p.replayCalls++
	return p.replayOut, p.replayErr
}

func (p *stubProvider) PromptHints() PromptHints { return p.hints }

func TestCustomWebPlatformAndProviderSession(t *testing.T) {
	plat := &stubPlatform{
		name:            "web",
		needsLock:       false,
		bootedByHarness: true,
	}
	prov := &stubProvider{
		name:             "playwright",
		supportedPlats:   []string{"web"},
		flowExts:         []string{"ts"},
		defaultReproFlow: "repro.ts",
		replayOut:        []byte("1 passed"),
		hints: PromptHints{
			VerifyEvidence:   "Use Playwright browser_take_screenshot.",
			VerifyTargetNote: "Open {{TARGET_URL}}.",
		},
	}

	var seenArgv []string
	var seenEnv []string
	sess, err := OpenSession(t.Context(), SessionConfig{
		URL:          "http://127.0.0.1:4173",
		ProviderImpl: prov,
		PlatformImpl: plat,
		Exec: func(_ context.Context, _ string, env, argv []string) ([]byte, []byte, error) {
			seenArgv = slices.Clone(argv)
			seenEnv = slices.Clone(env)
			return []byte("ready"), nil, nil
		},
		RunAgy: func(_ context.Context, _ agy.Runner, dir, _ string) (agy.Run, error) {
			_ = os.WriteFile(filepath.Join(dir, "shot.png"), pngBytes(), 0o600)
			_ = os.WriteFile(filepath.Join(dir, "flow.ts"), []byte("expect(true).toBe(true)\n"), 0o600)
			_ = os.WriteFile(filepath.Join(dir, "repro.ts"), []byte("reserved\n"), 0o600)
			_ = os.WriteFile(filepath.Join(dir, "bad.ts"), []byte("FORBIDDEN\n"), 0o600)
			return agy.Run{}, nil
		},
	})
	if err != nil {
		t.Fatalf("OpenSession = %v", err)
	}
	if sess.Provider() != "playwright" || sess.Platform() != "web" || plat.acquiredURL != "http://127.0.0.1:4173" {
		t.Fatalf("session metadata mismatch: prov=%q plat=%q url=%q", sess.Provider(), sess.Platform(), plat.acquiredURL)
	}
	if !sess.IsActionTool("playwright/browser_click") || sess.DefaultReproFlowFile() != "repro.ts" {
		t.Fatalf("unexpected provider delegation on Session")
	}
	if sess.PromptHints().VerifyEvidence != "Use Playwright browser_take_screenshot." {
		t.Fatalf("PromptHints = %+v", sess.PromptHints())
	}

	verifyDir := t.TempDir()
	checkoutDir := t.TempDir()
	err = sess.PrepareTarget(t.Context(), verifyDir, checkoutDir, TargetConfig{
		AppID:      "demo.app",
		URL:        "http://127.0.0.1:4173/?literal=$AGY_APP_ID",
		ReadyCheck: []repoconfig.Command{{"curl", "-sf", "$AGY_TARGET_URL", "${AGY_APP_ID}"}},
	})
	if err != nil {
		t.Fatalf("PrepareTarget = %v", err)
	}
	if !slices.Equal(seenArgv, []string{"curl", "-sf", "http://127.0.0.1:4173/?literal=$AGY_APP_ID", "demo.app"}) {
		t.Fatalf("expanded argv = %q (must expand single-pass without expanding inside URL)", seenArgv)
	}
	if !slices.Contains(seenEnv, "AGY_TARGET_URL=http://127.0.0.1:4173/?literal=$AGY_APP_ID") {
		t.Fatalf("expected AGY_TARGET_URL in env: %q", seenEnv)
	}

	if err := sess.WarmupDriver(t.Context()); err != nil {
		t.Fatalf("WarmupDriver = %v", err)
	}
	if err := sess.WarmupDriver(t.Context()); err != nil || prov.warmupCalls != 1 {
		t.Fatalf("WarmupDriver should run once: err=%v calls=%d", err, prov.warmupCalls)
	}
	if err := sess.CaptureScreenshot(t.Context(), verifyDir, "before.png"); err != nil {
		t.Fatalf("CaptureScreenshot = %v", err)
	}
	if err := sess.StartRecording(t.Context(), verifyDir); err != nil {
		t.Fatalf("StartRecording = %v", err)
	}
	turnRes, err := sess.RunMCPTurn(t.Context(), TurnRequest{
		VerifyDir:        verifyDir,
		Prompt:           "verify web",
		AllowedTools:     []string{"playwright/browser_click"},
		AllowReadWorkDir: true,
	})
	if err != nil {
		t.Fatalf("RunMCPTurn = %v", err)
	}
	if len(turnRes.SyncWarnings) != 2 {
		t.Fatalf("SyncWarnings = %q, want 2 (repro.ts reserved + bad.ts forbidden)", turnRes.SyncWarnings)
	}
	if err := sess.ValidateFlow("expect(1).toBe(1)", false); err != nil {
		t.Fatalf("ValidateFlow = %v", err)
	}
	out, err := sess.ReplayFlow(t.Context(), verifyDir, "flow.ts", false)
	if err != nil || string(out) != "1 passed" || prov.replayCalls != 1 {
		t.Fatalf("ReplayFlow = %q, %v (calls=%d)", out, err, prov.replayCalls)
	}
	manifest, _, err := sess.CollectArtifacts(verifyDir, uiverify.Limits{}, false)
	if err != nil {
		t.Fatalf("CollectArtifacts = %v", err)
	}
	if !slices.Equal(manifest.Flows, []string{"flow.ts"}) {
		t.Fatalf("manifest.Flows = %q, want [flow.ts]", manifest.Flows)
	}
	var shotBy string
	for _, s := range manifest.Screenshots {
		if s.Path == "shot.png" {
			shotBy = s.CapturedBy
		}
	}
	if shotBy != "playwright" {
		t.Fatalf("shot.png CapturedBy = %q, want playwright", shotBy)
	}
	if err := sess.Close(t.Context()); err != nil {
		t.Fatalf("Close = %v", err)
	}
	if !plat.rec.stopped || plat.shutdownCalls != 1 {
		t.Fatalf("Close did not stop recording (%v) or shut down platform (%d)", plat.rec.stopped, plat.shutdownCalls)
	}
}

func TestOpenSessionInterfaceValidationAndUnsupportedOps(t *testing.T) {
	if _, ok := LookupPlatform("unknown"); ok {
		t.Fatal("expected unknown platform lookup to fail")
	}
	if _, ok := LookupProvider("unknown"); ok {
		t.Fatal("expected unknown provider lookup to fail")
	}
	emptyProvCfg := SessionConfig{ProviderImpl: &stubProvider{name: ""}, Platform: uiverify.PlatformIOS}
	if _, err := OpenSession(t.Context(), emptyProvCfg); err == nil {
		t.Fatal("expected empty custom provider name error")
	}
	emptyPlatCfg := SessionConfig{Provider: uiverify.ProviderMaestro, PlatformImpl: &stubPlatform{name: ""}}
	if _, err := OpenSession(t.Context(), emptyPlatCfg); err == nil {
		t.Fatal("expected empty custom platform name error")
	}
	unsupPlatCfg := SessionConfig{Provider: uiverify.ProviderMaestro, PlatformImpl: &stubPlatform{name: "cloud"}}
	if _, err := OpenSession(t.Context(), unsupPlatCfg); err == nil || !strings.Contains(err.Error(), "does not support platform") {
		t.Fatalf("expected unsupported platform error, got %v", err)
	}

	// Headless BFF/cloud platform returning ErrUnsupported for screenshots, video, and warmup.
	bffPlat := &stubPlatform{
		name:          "bff",
		screenshotErr: ErrUnsupported,
		recordingErr:  ErrUnsupported,
	}
	bffProv := &stubProvider{
		name:           "http-bff",
		supportedPlats: []string{"bff"},
		warmupErr:      ErrUnsupported,
		replayErr:      ErrUnsupported,
	}
	sess, err := OpenSession(t.Context(), SessionConfig{
		ProviderImpl: bffProv,
		PlatformImpl: bffPlat,
	})
	if err != nil {
		t.Fatalf("OpenSession(bff) = %v", err)
	}
	if err := sess.WarmupDriver(t.Context()); err != nil {
		t.Fatalf("WarmupDriver(ErrUnsupported) = %v, want nil", err)
	}
	if err := sess.CaptureScreenshot(t.Context(), t.TempDir(), "before.png"); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("CaptureScreenshot = %v, want ErrUnsupported", err)
	}
	if err := sess.StartRecording(t.Context(), t.TempDir()); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("StartRecording = %v, want ErrUnsupported", err)
	}
	if _, err := sess.ReplayFlow(t.Context(), t.TempDir(), "check.http", false); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("ReplayFlow = %v, want ErrUnsupported", err)
	}

	// Zero-value Session safely falls back for provider/platform helpers.
	var empty Session
	if empty.Provider() != uiverify.ProviderMaestro {
		t.Fatalf("empty.Provider() = %q", empty.Provider())
	}
	if err := empty.CaptureScreenshot(t.Context(), t.TempDir(), "before.png"); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("empty.CaptureScreenshot = %v, want ErrUnsupported", err)
	}
	if err := empty.StartRecording(t.Context(), t.TempDir()); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("empty.StartRecording = %v, want ErrUnsupported", err)
	}
	if _, _, err := CollectArtifactsWithProvider(t.TempDir(), uiverify.Limits{}, false, nil); err != nil {
		t.Fatalf("CollectArtifactsWithProvider(nil) = %v", err)
	}

	// Maestro ReplayFlow wraps missing binary / validation errors with ErrReplayInfra.
	missingDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(missingDir, "repro.yaml"), []byte("appId: com.example\n---\n- launchApp\n"), 0o600)
	maestroMissingBin := SessionConfig{
		MaestroBin: "maestro",
		Exec: func(_ context.Context, _ string, _, _ []string) ([]byte, []byte, error) {
			return nil, nil, os.ErrNotExist
		},
	}
	if _, err := (maestroProvider{}).ReplayFlow(t.Context(), maestroMissingBin, DeviceInfo{ID: "UDID"}, missingDir, "repro.yaml", false); !errors.Is(err, ErrReplayInfra) {
		t.Fatalf("ReplayFlow(missing binary) = %v, want ErrReplayInfra", err)
	}
}
