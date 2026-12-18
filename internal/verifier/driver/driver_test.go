package driver

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/agy"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
)

type fakeProc struct {
	mu       sync.Mutex
	signaled []os.Signal
	killed   bool
	waitCh   chan error
	onWait   func()
}

func newFakeProc() *fakeProc {
	return &fakeProc{waitCh: make(chan error, 1)}
}

func (p *fakeProc) Signal(sig os.Signal) error {
	p.mu.Lock()
	p.signaled = append(p.signaled, sig)
	p.mu.Unlock()
	select {
	case p.waitCh <- nil:
	default:
	}
	return nil
}

func (p *fakeProc) Wait() error {
	if p.onWait != nil {
		p.onWait()
	}
	return <-p.waitCh
}

func (p *fakeProc) Kill() error {
	p.mu.Lock()
	p.killed = true
	p.mu.Unlock()
	select {
	case p.waitCh <- errors.New("killed"):
	default:
	}
	return nil
}

func pngBytes() []byte {
	return []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 0}
}

func mp4Bytes() []byte {
	return []byte{0x00, 0x00, 0x00, 0x18, 'f', 't', 'y', 'p', 'i', 's', 'o', 'm', 0, 0, 0, 0}
}

func TestOpenSessionIOSBootAndReusePolicy(t *testing.T) {
	simJSON := `{"devices":{"com.apple.CoreSimulator.SimRuntime.iOS-18-2":[
		{"udid":"UDID-SHUT","name":"iPhone 16 Pro","state":"Shutdown","isAvailable":true},
		{"udid":"UDID-BOOT","name":"iPhone 16","state":"Booted","isAvailable":true}
	]}}`

	// Case 1: Named shutdown simulator -> boots it and shuts it down on Close.
	var cmds [][]string
	s1, err := OpenSession(t.Context(), SessionConfig{
		Platform: uiverify.PlatformIOS,
		Device:   "iPhone 16 Pro",
		LockDir:  t.TempDir(),
		Exec: func(_ context.Context, _ string, _, argv []string) ([]byte, []byte, error) {
			cmds = append(cmds, slices.Clone(argv))
			if len(argv) >= 3 && argv[2] == "list" {
				return []byte(simJSON), nil, nil
			}
			return nil, nil, nil
		},
	})
	if err != nil {
		t.Fatalf("OpenSession(boot) = %v", err)
	}
	if s1.Device().ID != "UDID-SHUT" || !s1.Device().BootedByHarness {
		t.Fatalf("device = %+v, want UDID-SHUT BootedByHarness=true", s1.Device())
	}
	if err := s1.Close(t.Context()); err != nil {
		t.Fatalf("Close = %v", err)
	}
	// Idempotent Close does not shut down twice.
	if err := s1.Close(t.Context()); err != nil {
		t.Fatalf("second Close = %v", err)
	}
	wantShutdown := []string{"xcrun", "simctl", "shutdown", "UDID-SHUT"}
	shutdownCount := 0
	for _, c := range cmds {
		if slices.Equal(c, wantShutdown) {
			shutdownCount++
		}
	}
	if shutdownCount != 1 {
		t.Fatalf("shutdown count = %d, want 1; cmds=%q", shutdownCount, cmds)
	}

	// Case 2: Omitted device -> reuses already booted simulator and NEVER shuts it down on Close.
	cmds = nil
	s2, err := OpenSession(t.Context(), SessionConfig{
		Platform: uiverify.PlatformIOS,
		LockDir:  t.TempDir(),
		Exec: func(_ context.Context, _ string, _, argv []string) ([]byte, []byte, error) {
			cmds = append(cmds, slices.Clone(argv))
			if len(argv) >= 3 && argv[2] == "list" {
				return []byte(simJSON), nil, nil
			}
			return nil, nil, nil
		},
	})
	if err != nil {
		t.Fatalf("OpenSession(reuse) = %v", err)
	}
	if s2.Device().ID != "UDID-BOOT" || s2.Device().BootedByHarness {
		t.Fatalf("device = %+v, want UDID-BOOT BootedByHarness=false", s2.Device())
	}
	if err := s2.Close(t.Context()); err != nil {
		t.Fatalf("Close(reuse) = %v", err)
	}
	for _, c := range cmds {
		if len(c) >= 3 && (c[2] == "boot" || c[2] == "shutdown") {
			t.Fatalf("unexpected boot/shutdown on reused simulator: %q", c)
		}
	}
}

func TestOpenSessionAndroidBootAndShutdown(t *testing.T) {
	polls := 0
	emuProc := newFakeProc()
	var killedCmd []string
	var bootCtxHadDeadline bool
	s, err := OpenSession(t.Context(), SessionConfig{
		Platform: uiverify.PlatformAndroid,
		Device:   "Pixel_8_API_35",
		Exec: func(ctx context.Context, _ string, _, argv []string) ([]byte, []byte, error) {
			if slices.Equal(argv, []string{"adb", "devices"}) {
				polls++
				if polls < 2 {
					return []byte("List of devices attached\n"), nil, nil
				}
				// Include an unrelated USB device and another AVD to confirm we match by AVD name.
				return []byte("List of devices attached\nR58N1234\tdevice\nemulator-5556\tdevice\nemulator-5554\tdevice\n"), nil, nil
			}
			if slices.Equal(argv, []string{"adb", "-s", "emulator-5556", "emu", "avd", "name"}) {
				return []byte("Other_AVD\nOK\n"), nil, nil
			}
			if slices.Equal(argv, []string{"adb", "-s", "emulator-5554", "emu", "avd", "name"}) {
				return []byte("Pixel_8_API_35\nOK\n"), nil, nil
			}
			if slices.Contains(argv, "sys.boot_completed") {
				_, bootCtxHadDeadline = ctx.Deadline()
				return []byte("1\n"), nil, nil
			}
			if len(argv) >= 5 && argv[0] == "adb" && argv[3] == "emu" && argv[4] == "kill" {
				killedCmd = slices.Clone(argv)
			}
			return nil, nil, nil
		},
		Start: func(_ context.Context, _ string, _, argv []string) (RunningProc, error) {
			if argv[0] != "emulator" || !slices.Contains(argv, "Pixel_8_API_35") {
				t.Fatalf("unexpected emulator argv: %q", argv)
			}
			return emuProc, nil
		},
		Sleep: func(context.Context, time.Duration) error { return nil },
	})
	if err != nil {
		t.Fatalf("OpenSession(android) = %v", err)
	}
	if !bootCtxHadDeadline {
		t.Fatal("expected sys.boot_completed query to have a bounded deadline context")
	}
	if s.Device().ID != "emulator-5554" || !s.Device().BootedByHarness {
		t.Fatalf("android device = %+v", s.Device())
	}
	if err := s.Close(t.Context()); err != nil {
		t.Fatalf("Close(android) = %v", err)
	}
	if !slices.Equal(killedCmd, []string{"adb", "-s", "emulator-5554", "emu", "kill"}) {
		t.Fatalf("killedCmd = %q", killedCmd)
	}
	if !emuProc.killed {
		t.Fatal("expected background emulator process to be killed")
	}
}

func TestPrepareTargetExpandsArgvAndScrubsLogs(t *testing.T) {
	verifyDir := t.TempDir()
	checkoutDir := t.TempDir()
	var ranArgv [][]string
	var ranEnv [][]string

	s := &Session{
		cfg: SessionConfig{
			Platform: uiverify.PlatformIOS,
			Exec: func(_ context.Context, dir string, env, argv []string) ([]byte, []byte, error) {
				if dir != checkoutDir {
					t.Errorf("dir = %q, want %q", dir, checkoutDir)
				}
				ranArgv = append(ranArgv, slices.Clone(argv))
				ranEnv = append(ranEnv, slices.Clone(env))
				return []byte("built ok\n" + "ghp_" + "123456" + strings.Repeat("7890", 7) + "12\n"), []byte("warn line"), nil
			},
		},
		device: DeviceInfo{Platform: uiverify.PlatformIOS, ID: "UDID-1", Name: "iPhone 16"},
	}

	err := s.PrepareTarget(t.Context(), verifyDir, checkoutDir, TargetConfig{
		AppID:      "com.example.app",
		Build:      []repoconfig.Command{{"xcodebuild", "-destination", "id=$AGY_DEVICE_ID"}},
		Install:    []repoconfig.Command{{"xcrun", "simctl", "install", "${AGY_DEVICE_ID}", "App.app"}},
		Start:      []repoconfig.Command{{"xcrun", "simctl", "launch", "$AGY_DEVICE_ID", "$AGY_APP_ID"}},
		ReadyCheck: []repoconfig.Command{{"echo", "$AGY_PLATFORM"}},
		Teardown:   []repoconfig.Command{{"xcrun", "simctl", "terminate", "$AGY_DEVICE_ID", "$AGY_APP_ID"}},
		Env:        map[string]string{"CI": "true"},
	})
	if err != nil {
		t.Fatalf("PrepareTarget = %v", err)
	}
	if len(ranArgv) != 4 {
		t.Fatalf("ran %d commands, want 4", len(ranArgv))
	}
	if ranArgv[0][2] != "id=UDID-1" || ranArgv[1][3] != "UDID-1" || ranArgv[2][4] != "com.example.app" || ranArgv[3][1] != "ios" {
		t.Fatalf("unexpected expanded argvs: %q", ranArgv)
	}
	if !slices.Contains(ranEnv[0], "AGY_DEVICE_ID=UDID-1") || !slices.Contains(ranEnv[0], "CI=true") {
		t.Fatalf("unexpected env: %q", ranEnv[0])
	}

	logBytes, err := os.ReadFile(filepath.Join(verifyDir, "logs", "build-1.log"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(logBytes), "ghp_123456") || !strings.Contains(string(logBytes), "[REDACTED:") {
		t.Fatalf("log not scrubbed: %s", logBytes)
	}
	if err := s.Close(t.Context()); err != nil {
		t.Fatalf("Close(teardown) = %v", err)
	}
	if len(ranArgv) != 5 || ranArgv[4][2] != "terminate" {
		t.Fatalf("expected teardown on Close, got %q", ranArgv)
	}
}

func TestRecordingScreenshotsAndCollectArtifacts(t *testing.T) {
	verifyDir := t.TempDir()
	recProc := newFakeProc()
	var pulled, removed, pkilled bool

	s := &Session{
		cfg: SessionConfig{
			Platform: uiverify.PlatformAndroid,
			Start: func(_ context.Context, _ string, _, argv []string) (RunningProc, error) {
				if argv[0] != "adb" || !slices.Contains(argv, "screenrecord") {
					t.Fatalf("unexpected recording argv: %q", argv)
				}
				return recProc, nil
			},
			Exec: func(_ context.Context, _ string, _, argv []string) ([]byte, []byte, error) {
				switch {
				case slices.Contains(argv, "pkill"):
					pkilled = true
					_ = recProc.Signal(os.Interrupt)
					return nil, nil, nil
				case slices.Contains(argv, "screencap"):
					return pngBytes(), nil, nil
				case slices.Contains(argv, "pull"):
					pulled = true
					_ = os.WriteFile(argv[len(argv)-1], mp4Bytes(), 0o600)
					return nil, nil, nil
				case slices.Contains(argv, "rm"):
					removed = true
					return nil, nil, nil
				}
				return nil, nil, nil
			},
		},
		device: DeviceInfo{Platform: uiverify.PlatformAndroid, ID: "emulator-5554"},
	}

	if err := s.CaptureScreenshot(t.Context(), verifyDir, "before.png"); err != nil {
		t.Fatalf("CaptureScreenshot = %v", err)
	}
	if err := s.StartRecording(t.Context(), verifyDir); err != nil {
		t.Fatalf("StartRecording = %v", err)
	}
	if err := s.StartRecording(t.Context(), verifyDir); err == nil {
		t.Fatal("expected error starting second concurrent recording")
	}
	if err := s.StopRecording(t.Context()); err != nil {
		t.Fatalf("StopRecording = %v", err)
	}
	if !pkilled || !pulled || !removed {
		t.Fatalf("pkilled=%v pulled=%v removed=%v, want all true", pkilled, pulled, removed)
	}

	// Write one valid YAML flow, one unsafe runScript YAML flow, and one fake PNG.
	if err := os.WriteFile(filepath.Join(verifyDir, "login.yaml"), []byte("appId: com.example.app\n---\n- tapOn: Login\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(verifyDir, "evil.yaml"), []byte("- runScript: pwn.js\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(verifyDir, "bogus.png"), []byte("not a png"), 0o600); err != nil {
		t.Fatal(err)
	}

	manifest, warns, err := CollectArtifacts(verifyDir, uiverify.Limits{}, false)
	if err != nil {
		t.Fatalf("CollectArtifacts = %v", err)
	}
	if len(manifest.Screenshots) != 1 || manifest.Screenshots[0].Path != "before.png" || manifest.Screenshots[0].CapturedBy != "harness" {
		t.Fatalf("screenshots = %+v, want [before.png harness]", manifest.Screenshots)
	}
	if manifest.Video != "recording.mp4" || manifest.VideoBytes == 0 {
		t.Fatalf("video = %q (%d bytes), want recording.mp4", manifest.Video, manifest.VideoBytes)
	}
	if !slices.Equal(manifest.Flows, []string{"login.yaml"}) {
		t.Fatalf("flows = %q, want [login.yaml]", manifest.Flows)
	}
	if len(warns) != 2 {
		t.Fatalf("warnings = %q, want 2 (bogus.png + evil.yaml)", warns)
	}
}

func TestRunMCPTurnAndReplayFlow(t *testing.T) {
	verifyDir := t.TempDir()
	var gotRunner agy.Runner
	var gotDir, gotPrompt string
	var gotReplayArgv []string

	s := &Session{
		cfg: SessionConfig{
			Platform:   uiverify.PlatformIOS,
			AgyBin:     "agy",
			MaestroBin: "maestro",
			Now:        time.Now,
			RunAgy: func(_ context.Context, runner agy.Runner, dir, prompt string) (agy.Run, error) {
				gotRunner = runner
				gotDir = dir
				gotPrompt = prompt
				return agy.Run{
					Envelope: agy.Envelope{
						Status:           "SUCCESS",
						StructuredOutput: json.RawMessage(`{"ok":true}`),
						Usage:            &agy.Usage{InputTokens: 100, OutputTokens: 50, TotalTokens: 150},
					},
				}, nil
			},
			Exec: func(_ context.Context, _ string, _, argv []string) ([]byte, []byte, error) {
				gotReplayArgv = slices.Clone(argv)
				return []byte("Flow passed"), nil, nil
			},
		},
		device: DeviceInfo{Platform: uiverify.PlatformIOS, ID: "UDID-99"},
	}

	res, err := s.RunMCPTurn(t.Context(), TurnRequest{
		VerifyDir:    verifyDir,
		Prompt:       "Verify V1",
		SchemaJSON:   `{"type":"object"}`,
		Model:        "gemini-4-hydrogen-high",
		AllowedTools: []string{"maestro/take_screenshot", "maestro/inspect_screen"},
	})
	if err != nil {
		t.Fatalf("RunMCPTurn = %v", err)
	}
	if gotDir != verifyDir || gotPrompt != "Verify V1" {
		t.Fatalf("gotDir=%q gotPrompt=%q", gotDir, gotPrompt)
	}
	if !strings.Contains(gotRunner.Settings, "mcp(maestro/take_screenshot)") || !strings.Contains(gotRunner.Settings, "read_file(*)") {
		t.Fatalf("unexpected verifier settings: %s", gotRunner.Settings)
	}
	if !res.Run.Envelope.HasStructuredOutput() {
		t.Fatal("expected structured output")
	}

	// ReplayFlow rejects unsafe YAML and executes safe YAML.
	if err := os.WriteFile(filepath.Join(verifyDir, "safe.yaml"), []byte("appId: com.example.app\n---\n- assertVisible: Home\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(verifyDir, "unsafe.yaml"), []byte("- runScript: bad.js\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReplayFlow(t.Context(), verifyDir, "unsafe.yaml", false); err == nil {
		t.Fatal("expected ReplayFlow to reject runScript when allowRunScript=false")
	}
	if _, err := s.ReplayFlow(t.Context(), verifyDir, "../escape.yaml", false); err == nil {
		t.Fatal("expected ReplayFlow to reject traversal path")
	}
	out, err := s.ReplayFlow(t.Context(), verifyDir, "safe.yaml", false)
	if err != nil {
		t.Fatalf("ReplayFlow(safe) = %v", err)
	}
	if !strings.Contains(string(out), "Flow passed") || !slices.Equal(gotReplayArgv, []string{"maestro", "--device", "UDID-99", "test", filepath.Join(verifyDir, "safe.yaml")}) {
		t.Fatalf("replay out=%q argv=%q", out, gotReplayArgv)
	}
}

func TestDriverEdgeCases(t *testing.T) {
	// Unsupported provider and platform.
	if _, err := OpenSession(t.Context(), SessionConfig{Provider: "playwright", Platform: uiverify.PlatformIOS}); err == nil {
		t.Fatal("expected unsupported provider error")
	}
	if _, err := OpenSession(t.Context(), SessionConfig{Provider: uiverify.ProviderMaestro, Platform: uiverify.PlatformWeb}); err == nil {
		t.Fatal("expected unsupported platform error")
	}

	// Android reuse online device without starting emulator.
	sAndroid, err := OpenSession(t.Context(), SessionConfig{
		Platform: uiverify.PlatformAndroid,
		Exec: func(_ context.Context, _ string, _, _ []string) ([]byte, []byte, error) {
			return []byte("List of devices attached\nemulator-5554\tdevice\n"), nil, nil
		},
	})
	if err != nil || sAndroid.Device().BootedByHarness || sAndroid.Platform() != uiverify.PlatformAndroid {
		t.Fatalf("android reuse = %+v, %v", sAndroid, err)
	}
	_ = sAndroid.Close(t.Context())

	// iOS screenshot + recording + closed-session error.
	iosDir := t.TempDir()
	recProc := newFakeProc()
	sIOS := &Session{
		cfg: SessionConfig{
			Platform: uiverify.PlatformIOS,
			Exec: func(_ context.Context, _ string, _, argv []string) ([]byte, []byte, error) {
				if slices.Contains(argv, "screenshot") {
					_ = os.WriteFile(argv[len(argv)-1], pngBytes(), 0o600)
				}
				return nil, nil, nil
			},
			Start: func(_ context.Context, _ string, _, _ []string) (RunningProc, error) {
				return recProc, nil
			},
		},
		device: DeviceInfo{Platform: uiverify.PlatformIOS, ID: "UDID-IOS"},
	}
	if err := sIOS.CaptureScreenshot(t.Context(), iosDir, "../bad.png"); err == nil {
		t.Fatal("expected invalid screenshot path error")
	}
	if err := sIOS.CaptureScreenshot(t.Context(), iosDir, "after.png"); err != nil {
		t.Fatalf("iOS CaptureScreenshot = %v", err)
	}
	if err := sIOS.StartRecording(t.Context(), iosDir); err != nil {
		t.Fatalf("iOS StartRecording = %v", err)
	}
	if err := sIOS.Close(t.Context()); err != nil {
		t.Fatalf("iOS Close = %v", err)
	}
	if err := sIOS.PrepareTarget(t.Context(), iosDir, iosDir, TargetConfig{}); err == nil {
		t.Fatal("expected closed session error on PrepareTarget")
	}
	if err := sIOS.StartRecording(t.Context(), iosDir); err == nil {
		t.Fatal("expected closed session error on StartRecording")
	}

	// CollectArtifacts caps screenshots and rejects invalid mp4.
	capDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(capDir, "a.png"), pngBytes(), 0o600)
	_ = os.WriteFile(filepath.Join(capDir, "b.png"), pngBytes(), 0o600)
	_ = os.WriteFile(filepath.Join(capDir, "bad.mp4"), []byte("not-an-mp4-header-at-all"), 0o600)
	m, warns, err := CollectArtifacts(capDir, uiverify.Limits{MaxScreenshots: 1}, false)
	if err != nil {
		t.Fatalf("CollectArtifacts(cap) = %v", err)
	}
	if len(m.Screenshots) != 1 || m.Video != "" || len(warns) != 2 {
		t.Fatalf("cap manifest=%+v warns=%q", m, warns)
	}
}

func TestDefaultExecStartAndMoreDevicePaths(t *testing.T) {
	// Exercise defaultExec and cappedBuffer.
	if _, _, err := defaultExec(t.Context(), "", nil, nil); err == nil {
		t.Fatal("expected error for empty argv")
	}
	out, stderr, err := defaultExec(t.Context(), t.TempDir(), []string{"FOO=bar"}, []string{"sh", "-c", "printf hello; printf err >&2"})
	if err != nil || string(out) != "hello" || string(stderr) != "err" {
		t.Fatalf("defaultExec = %q, %q, %v", out, stderr, err)
	}
	cb := cappedBuffer{limit: 4}
	_, _ = cb.Write([]byte("abcdef"))
	if string(cb.Bytes()) != "abcd" {
		t.Fatalf("cappedBuffer = %q, want abcd", cb.Bytes())
	}

	// Exercise defaultStart and osRunningProc Signal/Kill/Wait.
	if _, err := defaultStart(t.Context(), "", nil, nil); err == nil {
		t.Fatal("expected error for empty start argv")
	}
	p, err := defaultStart(t.Context(), t.TempDir(), nil, []string{"sleep", "10"})
	if err != nil {
		t.Fatalf("defaultStart = %v", err)
	}
	_ = p.Signal(os.Interrupt)
	_ = p.Kill()
	_ = p.Wait()

	// Exercise sleepWith (short duration + canceled context).
	if err := sleepWith(t.Context(), nil, time.Millisecond); err != nil {
		t.Fatalf("sleepWith = %v", err)
	}
	cctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := sleepWith(cctx, nil, time.Second); err == nil {
		t.Fatal("expected canceled sleepWith error")
	}

	// Exercise JPEG magic, pickIOSSimulator by UDID / missing / no devices, and Android errors.
	if !hasImageMagic([]byte{0xff, 0xd8, 0xff, 0xe0}, ".jpg") {
		t.Fatal("expected valid JPEG magic")
	}
	list := simctlList{Devices: map[string][]simctlDevice{
		"com.apple.CoreSimulator.SimRuntime.iOS-18-2": {
			{UDID: "U-1", Name: "iPhone 16", State: "Booted", IsAvailable: true},
			{UDID: "U-2", Name: "iPhone 15", State: "Shutdown", IsAvailable: false},
		},
	}}
	if d, err := pickIOSSimulator(list, "U-1"); err != nil || d.UDID != "U-1" {
		t.Fatalf("pick by UDID = %+v, %v", d, err)
	}
	if _, err := pickIOSSimulator(list, "Missing"); err == nil {
		t.Fatal("expected not-found error")
	}
	if _, err := pickIOSSimulator(simctlList{}, ""); err == nil {
		t.Fatal("expected no-available-simulators error")
	}
	_, err = OpenSession(t.Context(), SessionConfig{
		Platform: uiverify.PlatformAndroid,
		Exec: func(_ context.Context, _ string, _, _ []string) ([]byte, []byte, error) {
			return []byte("List of devices attached\n"), nil, nil
		},
	})
	if err == nil {
		t.Fatal("expected error when no Android device booted and no AVD configured")
	}
	_, err = OpenSession(t.Context(), SessionConfig{
		Platform: uiverify.PlatformAndroid,
		Device:   "emulator-5554",
		Exec: func(_ context.Context, _ string, _, _ []string) ([]byte, []byte, error) {
			return []byte("List of devices attached\nemulator-5554\tdevice\n"), nil, nil
		},
	})
	if err != nil {
		t.Fatalf("expected matching online Android serial reuse, got %v", err)
	}
}

func TestDriverErrorBranches(t *testing.T) {
	// iOS boot failure and bootstatus failure (triggers shutdown rollback).
	simJSON := `{"devices":{"com.apple.CoreSimulator.SimRuntime.iOS-18-2":[{"udid":"U-1","name":"iPhone 16","state":"Shutdown","isAvailable":true}]}}`
	_, err := OpenSession(t.Context(), SessionConfig{
		Platform: uiverify.PlatformIOS,
		Exec: func(_ context.Context, _ string, _, argv []string) ([]byte, []byte, error) {
			if len(argv) >= 3 && argv[2] == "list" {
				return []byte(simJSON), nil, nil
			}
			if len(argv) >= 3 && argv[2] == "boot" {
				return nil, []byte("boot failed"), errors.New("exit 1")
			}
			return nil, nil, nil
		},
	})
	if err == nil {
		t.Fatal("expected boot failure")
	}

	_, err = OpenSession(t.Context(), SessionConfig{
		Platform: uiverify.PlatformIOS,
		Exec: func(_ context.Context, _ string, _, argv []string) ([]byte, []byte, error) {
			if len(argv) >= 3 && argv[2] == "list" {
				return []byte(simJSON), nil, nil
			}
			if len(argv) >= 3 && argv[2] == "bootstatus" {
				return nil, []byte("timeout"), errors.New("exit 1")
			}
			return nil, nil, nil
		},
	})
	if err == nil {
		t.Fatal("expected bootstatus failure")
	}

	// Android start failure, timeout, and shutdown errors.
	_, err = OpenSession(t.Context(), SessionConfig{
		Platform: uiverify.PlatformAndroid,
		Device:   "Pixel_9",
		Exec: func(_ context.Context, _ string, _, _ []string) ([]byte, []byte, error) {
			return []byte("List of devices attached\n"), nil, nil
		},
		Start: func(_ context.Context, _ string, _, _ []string) (RunningProc, error) {
			return nil, errors.New("no emulator")
		},
	})
	if err == nil {
		t.Fatal("expected emulator start error")
	}

	now := time.Now()
	ticks := 0
	_, err = OpenSession(t.Context(), SessionConfig{
		Platform: uiverify.PlatformAndroid,
		Device:   "Pixel_9",
		Exec: func(_ context.Context, _ string, _, _ []string) ([]byte, []byte, error) {
			return []byte("List of devices attached\n"), nil, nil
		},
		Start: func(_ context.Context, _ string, _, _ []string) (RunningProc, error) {
			return newFakeProc(), nil
		},
		Now: func() time.Time {
			ticks++
			if ticks > 1 {
				return now.Add(androidBootMaxWait + time.Minute)
			}
			return now
		},
		Sleep: func(context.Context, time.Duration) error { return nil },
	})
	if err == nil {
		t.Fatal("expected android boot timeout")
	}

	// Media and turn error paths.
	sFail := &Session{
		cfg: SessionConfig{
			Platform: uiverify.PlatformAndroid,
			Exec: func(_ context.Context, _ string, _, _ []string) ([]byte, []byte, error) {
				return []byte("bad"), []byte("err"), errors.New("boom")
			},
			Start: func(_ context.Context, _ string, _, _ []string) (RunningProc, error) {
				return nil, errors.New("start boom")
			},
		},
		device: DeviceInfo{Platform: uiverify.PlatformAndroid, ID: "emu-1", BootedByHarness: true},
	}
	if err := sFail.CaptureScreenshot(t.Context(), t.TempDir(), "s.png"); err == nil {
		t.Fatal("expected android screenshot error")
	}
	if err := sFail.StartRecording(t.Context(), t.TempDir()); err == nil {
		t.Fatal("expected start recording error")
	}
	if err := sFail.StopRecording(t.Context()); err != nil {
		t.Fatalf("StopRecording when idle = %v", err)
	}
	if err := sFail.PrepareTarget(t.Context(), t.TempDir(), t.TempDir(), TargetConfig{Build: []repoconfig.Command{{"false"}}}); err == nil {
		t.Fatal("expected build failure")
	}
	if _, err := sFail.RunMCPTurn(t.Context(), TurnRequest{}); err == nil {
		t.Fatal("expected empty verify dir error")
	}
	if _, err := sFail.RunMCPTurn(t.Context(), TurnRequest{VerifyDir: t.TempDir(), AllowedTools: nil}); err == nil {
		t.Fatal("expected invalid VerifySettings error")
	}
	if err := sFail.Close(t.Context()); err == nil {
		t.Fatal("expected shutdown error on Close")
	}

	// CollectArtifacts rejects empty image, oversized image, short mp4, empty yaml, and missing dir.
	badDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(badDir, "empty.png"), nil, 0o600)
	_ = os.WriteFile(filepath.Join(badDir, "short.mp4"), []byte("123"), 0o600)
	_ = os.WriteFile(filepath.Join(badDir, "empty.yaml"), nil, 0o600)
	_, warns, err := CollectArtifacts(badDir, uiverify.Limits{}, false)
	if err != nil || len(warns) != 3 {
		t.Fatalf("badDir warns=%q err=%v", warns, err)
	}
	if _, _, err := CollectArtifacts(filepath.Join(badDir, "nope"), uiverify.Limits{}, false); err == nil {
		t.Fatal("expected missing dir error")
	}

	// Cover iOS screenshot/shutdown errors, Android bad-PNG screencap, and ReplayFlow missing file.
	sIOSErr := &Session{
		cfg: SessionConfig{
			Platform: uiverify.PlatformIOS,
			Exec: func(_ context.Context, _ string, _, _ []string) ([]byte, []byte, error) {
				return nil, []byte("simctl err"), errors.New("fail")
			},
		},
		device: DeviceInfo{Platform: uiverify.PlatformIOS, ID: "U-ERR", BootedByHarness: true},
	}
	if err := sIOSErr.CaptureScreenshot(t.Context(), badDir, "ios.png"); err == nil {
		t.Fatal("expected iOS screenshot error")
	}
	if err := sIOSErr.Close(t.Context()); err == nil {
		t.Fatal("expected iOS shutdown error")
	}
	sBadPNG := &Session{
		cfg: SessionConfig{
			Platform: uiverify.PlatformAndroid,
			Exec: func(_ context.Context, _ string, _, _ []string) ([]byte, []byte, error) {
				return []byte("notpng"), nil, nil
			},
		},
		device: DeviceInfo{Platform: uiverify.PlatformAndroid, ID: "emu-2"},
	}
	if err := sBadPNG.CaptureScreenshot(t.Context(), badDir, "a.png"); err == nil {
		t.Fatal("expected invalid PNG error")
	}
	if _, err := sBadPNG.ReplayFlow(t.Context(), badDir, "missing.yaml", false); err == nil {
		t.Fatal("expected missing flow error")
	}
}

func TestOpenSessionAndroidReusesMatchingAVD(t *testing.T) {
	started := false
	bootChecks := 0
	s, err := OpenSession(t.Context(), SessionConfig{
		Platform: uiverify.PlatformAndroid,
		Device:   "Pixel_8_Pro_API_34",
		Exec: func(_ context.Context, _ string, _, argv []string) ([]byte, []byte, error) {
			if slices.Equal(argv, []string{"adb", "devices"}) {
				return []byte("List of devices attached\nemulator-5554\tdevice\n"), nil, nil
			}
			if slices.Equal(argv, []string{"adb", "-s", "emulator-5554", "emu", "avd", "name"}) {
				return []byte("Pixel_8_Pro_API_34\r\nOK\r\n"), nil, nil
			}
			if slices.Contains(argv, "sys.boot_completed") {
				bootChecks++
				return []byte("1\n"), nil, nil
			}
			return nil, nil, nil
		},
		Start: func(_ context.Context, _ string, _, _ []string) (RunningProc, error) {
			started = true
			return newFakeProc(), nil
		},
	})
	if err != nil {
		t.Fatalf("OpenSession(android reuse) = %v", err)
	}
	if started {
		t.Fatal("expected already-running AVD to be reused without launching emulator")
	}
	if bootChecks != 1 {
		t.Fatalf("bootChecks = %d, want 1", bootChecks)
	}
	if s.Device().ID != "emulator-5554" || s.Device().Name != "Pixel_8_Pro_API_34" || s.Device().BootedByHarness {
		t.Fatalf("reused device = %+v", s.Device())
	}

	// Reused AVD that fails to finish booting returns an error without killing it.
	now := time.Now()
	ticks := 0
	killed := false
	_, err = OpenSession(t.Context(), SessionConfig{
		Platform: uiverify.PlatformAndroid,
		Device:   "Pixel_8_Pro_API_34",
		Exec: func(_ context.Context, _ string, _, argv []string) ([]byte, []byte, error) {
			if slices.Equal(argv, []string{"adb", "devices"}) {
				return []byte("List of devices attached\nemulator-5554\tdevice\n"), nil, nil
			}
			if slices.Equal(argv, []string{"adb", "-s", "emulator-5554", "emu", "avd", "name"}) {
				return []byte("Pixel_8_Pro_API_34\nOK\n"), nil, nil
			}
			if slices.Contains(argv, "sys.boot_completed") {
				return []byte("0\n"), nil, nil
			}
			if slices.Contains(argv, "kill") {
				killed = true
			}
			return nil, nil, nil
		},
		Now: func() time.Time {
			ticks++
			if ticks > 2 {
				return now.Add(androidBootMaxWait + time.Second)
			}
			return now
		},
		Sleep: func(context.Context, time.Duration) error { return nil },
	})
	if err == nil {
		t.Fatal("expected timeout error when reused AVD never finishes booting")
	}
	if killed {
		t.Fatal("must not kill a reused AVD when boot wait times out")
	}
}

func TestAndroidRecordingSegmentsConcatWithFFmpeg(t *testing.T) {
	verifyDir := t.TempDir()
	seg1 := newFakeProc()
	seg2 := newFakeProc()
	seg2Waiting := make(chan struct{})
	var waitOnce sync.Once
	seg2.onWait = func() { waitOnce.Do(func() { close(seg2Waiting) }) }
	var starts int
	var ffmpegCalled bool
	var pulled []string

	s := &Session{
		cfg: SessionConfig{
			Platform: uiverify.PlatformAndroid,
			Start: func(_ context.Context, _ string, _, argv []string) (RunningProc, error) {
				starts++
				if starts == 1 {
					return seg1, nil
				}
				return seg2, nil
			},
			Exec: func(_ context.Context, _ string, _, argv []string) ([]byte, []byte, error) {
				switch {
				case slices.Contains(argv, "pkill"):
					_ = seg2.Signal(os.Interrupt)
					return nil, nil, nil
				case slices.Contains(argv, "pull"):
					pulled = append(pulled, argv[len(argv)-2])
					_ = os.WriteFile(argv[len(argv)-1], mp4Bytes(), 0o600)
					return nil, nil, nil
				case argv[0] == "ffmpeg":
					ffmpegCalled = true
					_ = os.WriteFile(argv[len(argv)-1], mp4Bytes(), 0o600)
					return nil, nil, nil
				}
				return nil, nil, nil
			},
		},
		device: DeviceInfo{Platform: uiverify.PlatformAndroid, ID: "emulator-5554"},
	}

	if err := s.StartRecording(t.Context(), verifyDir); err != nil {
		t.Fatalf("StartRecording = %v", err)
	}
	// Simulate segment 1 completing its 180s limit cleanly.
	_ = seg1.Signal(os.Interrupt)
	select {
	case <-seg2Waiting:
	case <-time.After(2 * time.Second):
		t.Fatal("expected segment 2 to be registered and waiting after segment 1 finished")
	}
	if err := s.StopRecording(t.Context()); err != nil {
		t.Fatalf("StopRecording = %v", err)
	}
	if starts != 2 || len(pulled) != 2 || !ffmpegCalled {
		t.Fatalf("starts=%d pulled=%q ffmpegCalled=%v, want 2 segments + ffmpeg concat", starts, pulled, ffmpegCalled)
	}
	if _, err := os.Stat(filepath.Join(verifyDir, "recording.mp4")); err != nil {
		t.Fatalf("expected merged recording.mp4: %v", err)
	}

	// Verify ffmpeg concat failure keeps segment 1 at recording.mp4 and returns an error.
	verifyDir2 := t.TempDir()
	segA := newFakeProc()
	segB := newFakeProc()
	segBWaiting := make(chan struct{})
	var waitOnceB sync.Once
	segB.onWait = func() { waitOnceB.Do(func() { close(segBWaiting) }) }
	starts2 := 0
	s2 := &Session{
		cfg: SessionConfig{
			Platform: uiverify.PlatformAndroid,
			Start: func(_ context.Context, _ string, _, _ []string) (RunningProc, error) {
				starts2++
				if starts2 == 1 {
					return segA, nil
				}
				return segB, nil
			},
			Exec: func(_ context.Context, _ string, _, argv []string) ([]byte, []byte, error) {
				switch {
				case slices.Contains(argv, "pkill"):
					_ = segB.Signal(os.Interrupt)
					return nil, nil, nil
				case slices.Contains(argv, "pull"):
					_ = os.WriteFile(argv[len(argv)-1], mp4Bytes(), 0o600)
					return nil, nil, nil
				case argv[0] == "ffmpeg":
					return nil, []byte("ffmpeg not found"), errors.New("exit 127")
				}
				return nil, nil, nil
			},
		},
		device: DeviceInfo{Platform: uiverify.PlatformAndroid, ID: "emulator-5554"},
	}
	if err := s2.StartRecording(t.Context(), verifyDir2); err != nil {
		t.Fatalf("StartRecording(2) = %v", err)
	}
	_ = segA.Signal(os.Interrupt)
	select {
	case <-segBWaiting:
	case <-time.After(2 * time.Second):
		t.Fatal("expected segment B to be waiting")
	}
	err := s2.StopRecording(t.Context())
	if err == nil || !strings.Contains(err.Error(), "kept first segment only") {
		t.Fatalf("StopRecording(ffmpeg fail) = %v, want partial-video error", err)
	}
	if _, statErr := os.Stat(filepath.Join(verifyDir2, "recording.mp4")); statErr != nil {
		t.Fatalf("expected fallback first segment recording.mp4: %v", statErr)
	}
}

func TestWarmupDriverAndAllowReadWorkDir(t *testing.T) {
	verifyDir := t.TempDir()
	stateRoot := filepath.Join(t.TempDir(), "state")
	workRoot := filepath.Join(t.TempDir(), "work")
	var warmCalls int
	var turnDir string
	var gotSettings string
	var progressFired bool

	s := &Session{
		cfg: SessionConfig{
			Provider:   uiverify.ProviderMaestro,
			Platform:   uiverify.PlatformAndroid,
			MaestroBin: "maestro",
			Now:        time.Now,
			Exec: func(_ context.Context, _ string, _, argv []string) ([]byte, []byte, error) {
				if slices.Equal(argv, []string{"maestro", "--device", "emulator-5554", "hierarchy"}) {
					warmCalls++
					return []byte("{}"), nil, nil
				}
				return nil, nil, nil
			},
			RunAgy: func(_ context.Context, runner agy.Runner, dir, _ string) (agy.Run, error) {
				turnDir = dir
				gotSettings = runner.Settings
				if err := os.WriteFile(filepath.Join(dir, "v1-home.png"), pngBytes(), 0o600); err != nil {
					return agy.Run{}, err
				}
				return agy.Run{Envelope: agy.Envelope{Status: "SUCCESS"}}, nil
			},
		},
		device: DeviceInfo{Platform: uiverify.PlatformAndroid, ID: "emulator-5554"},
	}

	if err := s.WarmupDriver(t.Context()); err != nil {
		t.Fatalf("WarmupDriver(1) = %v", err)
	}
	if err := s.WarmupDriver(t.Context()); err != nil {
		t.Fatalf("WarmupDriver(2) = %v", err)
	}
	if warmCalls != 1 {
		t.Fatalf("warmCalls = %d, want 1 (cached per session)", warmCalls)
	}

	_, err := s.RunMCPTurn(t.Context(), TurnRequest{
		VerifyDir:        verifyDir,
		Prompt:           "verify",
		AllowedTools:     []string{"maestro/run"},
		AllowReadWorkDir: true,
		StateRoot:        stateRoot,
		WorkRoot:         workRoot,
		OnProgress:       func(agy.TurnProgress) { progressFired = true },
	})
	if err != nil {
		t.Fatalf("RunMCPTurn = %v", err)
	}
	if !progressFired {
		t.Fatal("expected OnProgress callback to fire")
	}
	if turnDir == verifyDir || turnDir == "" {
		t.Fatalf("expected isolated ephemeral turnDir, got %q", turnDir)
	}
	if strings.Contains(gotSettings, `"read_file(*)"`) || !strings.Contains(gotSettings, "read_file(") {
		t.Fatalf("expected scoped read_file allow on ephemeral dir, got %s", gotSettings)
	}
	if _, err := os.Stat(filepath.Join(verifyDir, "v1-home.png")); err != nil {
		t.Fatalf("expected synced v1-home.png in verifyDir: %v", err)
	}
}

func TestSyncEphemeralArtifactsIsolationAndValidation(t *testing.T) {
	verifyDir := t.TempDir()
	stateRoot := filepath.Join(t.TempDir(), "state")
	workRoot := filepath.Join(t.TempDir(), "work")
	if err := os.MkdirAll(stateRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(workRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	// Force TMPDIR inside workRoot to confirm createIsolatedTempDir falls back outside protected roots.
	t.Setenv("TMPDIR", workRoot)

	// Pre-populate a harness-owned before.png and repro.yaml to prove they cannot be overwritten.
	origBefore := append(pngBytes(), 'O', 'R', 'I', 'G')
	if err := os.WriteFile(filepath.Join(verifyDir, "before.png"), origBefore, 0o600); err != nil {
		t.Fatal(err)
	}
	origRepro := "appId: com.example.app\n---\n- assertVisible: Original\n"
	if err := os.WriteFile(filepath.Join(verifyDir, "repro.yaml"), []byte(origRepro), 0o600); err != nil {
		t.Fatal(err)
	}

	var turnDir string
	s := &Session{
		cfg: SessionConfig{
			Provider: uiverify.ProviderMaestro,
			Platform: uiverify.PlatformAndroid,
			Now:      time.Now,
			RunAgy: func(_ context.Context, _ agy.Runner, dir, _ string) (agy.Run, error) {
				turnDir = dir
				_ = os.WriteFile(filepath.Join(dir, "before.png"), pngBytes(), 0o600)
				_ = os.WriteFile(filepath.Join(dir, "repro.yaml"), []byte("appId: com.evil\n---\n- tapOn: X\n"), 0o600)
				_ = os.WriteFile(filepath.Join(dir, "evil.yaml"), []byte("- runScript: pwn.js\n"), 0o600)
				_ = os.MkdirAll(filepath.Join(dir, "flows"), 0o700)
				_ = os.WriteFile(filepath.Join(dir, "flows", "safe.yaml"), []byte("appId: com.example.app\n---\n- assertVisible: OK\n"), 0o600)
				return agy.Run{Envelope: agy.Envelope{Status: "SUCCESS"}}, nil
			},
		},
		device: DeviceInfo{Platform: uiverify.PlatformAndroid, ID: "emulator-5554"},
	}

	res, err := s.RunMCPTurn(t.Context(), TurnRequest{
		VerifyDir:        verifyDir,
		Prompt:           "verify",
		AllowedTools:     []string{"maestro/run"},
		AllowReadWorkDir: true,
		AllowRunScript:   false,
		StateRoot:        stateRoot,
		WorkRoot:         workRoot,
	})
	if err != nil {
		t.Fatalf("RunMCPTurn = %v", err)
	}
	if isPathWithin(canonicalPath(turnDir), canonicalPath(workRoot)) {
		t.Fatalf("turnDir %q leaked inside workRoot %q despite TMPDIR override", turnDir, workRoot)
	}
	gotBefore, err := os.ReadFile(filepath.Join(verifyDir, "before.png"))
	if err != nil || !slices.Equal(gotBefore, origBefore) {
		t.Fatalf("harness before.png was overwritten: %q, err=%v", gotBefore, err)
	}
	gotRepro, err := os.ReadFile(filepath.Join(verifyDir, "repro.yaml"))
	if err != nil || string(gotRepro) != origRepro {
		t.Fatalf("harness repro.yaml was overwritten: %q, err=%v", gotRepro, err)
	}
	if _, err := os.Stat(filepath.Join(verifyDir, "evil.yaml")); !os.IsNotExist(err) {
		t.Fatalf("unsafe evil.yaml should not have been synced, stat err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(verifyDir, "flows", "safe.yaml")); err != nil {
		t.Fatalf("expected flows/safe.yaml to sync cleanly: %v", err)
	}
	if len(res.SyncWarnings) < 3 {
		t.Fatalf("SyncWarnings = %q, want warnings for before.png, repro.yaml, and evil.yaml", res.SyncWarnings)
	}

	// Cover additional helper edge cases: invalid PNG header, ignored extension, missing dirs,
	// WarmupDriver error/closed branches, and path helpers.
	srcExtra := t.TempDir()
	dstExtra := t.TempDir()
	_ = os.WriteFile(filepath.Join(srcExtra, "bad.png"), []byte("not-a-png"), 0o600)
	_ = os.WriteFile(filepath.Join(srcExtra, "notes.txt"), []byte("ignored"), 0o600)
	extraWarns := syncEphemeralArtifacts(srcExtra, dstExtra, uiverify.Limits{}, false, nil)
	if len(extraWarns) != 1 || !strings.Contains(extraWarns[0], "bad.png") {
		t.Fatalf("extraWarns = %q, want 1 warning for bad.png", extraWarns)
	}
	if w := syncEphemeralArtifacts(filepath.Join(srcExtra, "missing"), dstExtra, uiverify.Limits{}, false, nil); len(w) == 0 {
		t.Fatal("expected warning when srcDir does not exist")
	}
	if w := syncEphemeralArtifacts(srcExtra, filepath.Join(dstExtra, "missing"), uiverify.Limits{}, false, nil); len(w) == 0 {
		t.Fatal("expected warning when dstDir does not exist")
	}
	if canonicalPath("") != "" || isPathWithin("", "/tmp") || !isPathWithin("/tmp/x", "/") {
		t.Fatal("unexpected path helper result")
	}
	if got := canonicalPath(filepath.Join(srcExtra, "sub", "leaf")); !strings.HasSuffix(got, filepath.Join("sub", "leaf")) {
		t.Fatalf("canonicalPath nested = %q", got)
	}
	if _, ok := androidAVDName(t.Context(), SessionConfig{}, "USB-1"); ok {
		t.Fatal("expected non-emulator serial to return ok=false")
	}
	errExecCfg := SessionConfig{
		Exec: func(_ context.Context, _ string, _, _ []string) ([]byte, []byte, error) {
			return nil, nil, errors.New("adb err")
		},
	}
	if _, ok := androidAVDName(t.Context(), errExecCfg, "emulator-5554"); ok {
		t.Fatal("expected exec error to return ok=false")
	}
	emptyExecCfg := SessionConfig{
		Exec: func(_ context.Context, _ string, _, _ []string) ([]byte, []byte, error) {
			return []byte("OK\n"), nil, nil
		},
	}
	if _, ok := androidAVDName(t.Context(), emptyExecCfg, "emulator-5554"); ok {
		t.Fatal("expected empty/OK-only output to return ok=false")
	}

	sWarmErr := &Session{
		cfg: SessionConfig{
			Provider:   uiverify.ProviderMaestro,
			MaestroBin: "maestro",
			Exec: func(_ context.Context, _ string, _, _ []string) ([]byte, []byte, error) {
				return nil, []byte("device offline"), errors.New("exit 1")
			},
		},
		device: DeviceInfo{Platform: uiverify.PlatformAndroid, ID: "emulator-5554"},
	}
	if err := sWarmErr.WarmupDriver(t.Context()); err == nil {
		t.Fatal("expected WarmupDriver error")
	}
	sWarmErr.closed = true
	if err := sWarmErr.WarmupDriver(t.Context()); err == nil {
		t.Fatal("expected closed-session WarmupDriver error")
	}
}

func TestAndroidRecordingErrorAndSingleValidSegmentBranches(t *testing.T) {
	// Single-segment pull failure surfaces error.
	verifyDir := t.TempDir()
	seg1 := newFakeProc()
	sPullErr := &Session{
		cfg: SessionConfig{
			Platform: uiverify.PlatformAndroid,
			Start: func(_ context.Context, _ string, _, _ []string) (RunningProc, error) {
				return seg1, nil
			},
			Exec: func(_ context.Context, _ string, _, argv []string) ([]byte, []byte, error) {
				switch {
				case slices.Contains(argv, "pkill"):
					_ = seg1.Signal(os.Interrupt)
				case slices.Contains(argv, "pull"):
					return nil, []byte("no such file"), errors.New("exit 1")
				}
				return nil, nil, nil
			},
		},
		device: DeviceInfo{Platform: uiverify.PlatformAndroid, ID: "emulator-5554"},
	}
	if err := sPullErr.StartRecording(t.Context(), verifyDir); err != nil {
		t.Fatal(err)
	}
	if err := sPullErr.StopRecording(t.Context()); err == nil || !strings.Contains(err.Error(), "pull Android screen recording") {
		t.Fatalf("expected pull error, got %v", err)
	}

	// Two segments where only 1 is pulled cleanly -> copied directly without ffmpeg.
	verifyDir2 := t.TempDir()
	segA := newFakeProc()
	segB := newFakeProc()
	segBWaiting := make(chan struct{})
	var once sync.Once
	segB.onWait = func() { once.Do(func() { close(segBWaiting) }) }
	starts := 0
	pullCalls := 0
	sOneValid := &Session{
		cfg: SessionConfig{
			Platform: uiverify.PlatformAndroid,
			Start: func(_ context.Context, _ string, _, _ []string) (RunningProc, error) {
				starts++
				if starts == 1 {
					return segA, nil
				}
				return segB, nil
			},
			Exec: func(_ context.Context, _ string, _, argv []string) ([]byte, []byte, error) {
				switch {
				case slices.Contains(argv, "pkill"):
					_ = segB.Signal(os.Interrupt)
				case slices.Contains(argv, "pull"):
					pullCalls++
					if pullCalls == 1 {
						_ = os.WriteFile(argv[len(argv)-1], mp4Bytes(), 0o600)
						return nil, nil, nil
					}
					return nil, []byte("empty"), errors.New("exit 1")
				case argv[0] == "ffmpeg":
					t.Fatal("did not expect ffmpeg when only 1 valid segment was pulled")
				}
				return nil, nil, nil
			},
		},
		device: DeviceInfo{Platform: uiverify.PlatformAndroid, ID: "emulator-5554"},
	}
	if err := sOneValid.StartRecording(t.Context(), verifyDir2); err != nil {
		t.Fatal(err)
	}
	_ = segA.Signal(os.Interrupt)
	<-segBWaiting
	if err := sOneValid.StopRecording(t.Context()); err != nil {
		t.Fatalf("StopRecording(one valid) = %v", err)
	}
	if _, err := os.Stat(filepath.Join(verifyDir2, "recording.mp4")); err != nil {
		t.Fatalf("expected single valid segment copied to recording.mp4: %v", err)
	}

	// Two segments where 0 are valid -> returns descriptive error.
	verifyDir3 := t.TempDir()
	segC := newFakeProc()
	segD := newFakeProc()
	segDWaiting := make(chan struct{})
	var onceD sync.Once
	segD.onWait = func() { onceD.Do(func() { close(segDWaiting) }) }
	starts3 := 0
	sZeroValid := &Session{
		cfg: SessionConfig{
			Platform: uiverify.PlatformAndroid,
			Start: func(_ context.Context, _ string, _, _ []string) (RunningProc, error) {
				starts3++
				if starts3 == 1 {
					return segC, nil
				}
				return segD, nil
			},
			Exec: func(_ context.Context, _ string, _, argv []string) ([]byte, []byte, error) {
				switch {
				case slices.Contains(argv, "pkill"):
					_ = segD.Signal(os.Interrupt)
				case slices.Contains(argv, "pull"):
					return nil, []byte("missing"), errors.New("exit 1")
				}
				return nil, nil, nil
			},
		},
		device: DeviceInfo{Platform: uiverify.PlatformAndroid, ID: "emulator-5554"},
	}
	if err := sZeroValid.StartRecording(t.Context(), verifyDir3); err != nil {
		t.Fatal(err)
	}
	_ = segC.Signal(os.Interrupt)
	<-segDWaiting
	if err := sZeroValid.StopRecording(t.Context()); err == nil || !strings.Contains(err.Error(), "no valid video segments") {
		t.Fatalf("expected no-valid-segments error, got %v", err)
	}

	// Context cancellation during StopRecording kills the active Android segment cleanly.
	segCancel := newFakeProc()
	sCancel := &Session{
		cfg: SessionConfig{
			Platform: uiverify.PlatformAndroid,
			Start: func(_ context.Context, _ string, _, _ []string) (RunningProc, error) {
				return segCancel, nil
			},
			Exec: func(_ context.Context, _ string, _, argv []string) ([]byte, []byte, error) {
				if slices.Contains(argv, "pull") {
					_ = os.WriteFile(argv[len(argv)-1], mp4Bytes(), 0o600)
				}
				return nil, nil, nil
			},
		},
		device: DeviceInfo{Platform: uiverify.PlatformAndroid, ID: "emulator-5554"},
	}
	if err := sCancel.StartRecording(t.Context(), t.TempDir()); err != nil {
		t.Fatal(err)
	}
	cctx, cancel := context.WithCancel(t.Context())
	cancel()
	_ = sCancel.StopRecording(cctx)
	if !segCancel.killed {
		t.Fatal("expected StopRecording with canceled context to kill active segment")
	}

	// createIsolatedTempDir fails closed when both candidate temp dirs are inside protected roots.
	if _, err := createIsolatedTempDir("/", "/"); err == nil {
		t.Fatal("expected createIsolatedTempDir to fail closed when root is protected")
	}

	// waitForAndroidBootComplete handles already-expired deadline and sleep error,
	// and resolveAndBootAndroid kills launched emulator on boot failure or canceled wait.
	now := time.Now()
	cfgExpired := SessionConfig{Now: func() time.Time { return now }}
	if err := waitForAndroidBootComplete(t.Context(), cfgExpired, "emulator-5554", now.Add(-time.Second)); err == nil {
		t.Fatal("expected expired-deadline error")
	}
	cfgSleepErr := SessionConfig{
		Now: func() time.Time { return now },
		Exec: func(_ context.Context, _ string, _, _ []string) ([]byte, []byte, error) {
			return []byte("0\n"), nil, nil
		},
		Sleep: func(context.Context, time.Duration) error { return context.Canceled },
	}
	if err := waitForAndroidBootComplete(t.Context(), cfgSleepErr, "emulator-5554", now.Add(time.Minute)); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	emuKill := newFakeProc()
	ticks := 0
	_, err := OpenSession(t.Context(), SessionConfig{
		Platform: uiverify.PlatformAndroid,
		Device:   "Pixel_Fail",
		Exec: func(_ context.Context, _ string, _, argv []string) ([]byte, []byte, error) {
			switch {
			case slices.Equal(argv, []string{"adb", "devices"}):
				ticks++
				if ticks == 1 {
					return []byte("List of devices attached\n"), nil, nil
				}
				return []byte("List of devices attached\nemulator-5558\tdevice\n"), nil, nil
			case slices.Contains(argv, "avd"):
				return []byte("Pixel_Fail\nOK\n"), nil, nil
			case slices.Contains(argv, "sys.boot_completed"):
				return []byte("0\n"), nil, nil
			}
			return nil, nil, nil
		},
		Start: func(_ context.Context, _ string, _, _ []string) (RunningProc, error) {
			return emuKill, nil
		},
		Sleep: func(context.Context, time.Duration) error { return context.Canceled },
	})
	if err == nil || !emuKill.killed {
		t.Fatalf("expected boot failure to kill launched emulator; err=%v killed=%v", err, emuKill.killed)
	}
	emuCancelPoll := newFakeProc()
	_, err = OpenSession(t.Context(), SessionConfig{
		Platform: uiverify.PlatformAndroid,
		Device:   "Pixel_Cancel",
		Exec: func(_ context.Context, _ string, _, _ []string) ([]byte, []byte, error) {
			return []byte("List of devices attached\n"), nil, nil
		},
		Start: func(_ context.Context, _ string, _, _ []string) (RunningProc, error) {
			return emuCancelPoll, nil
		},
		Sleep: func(context.Context, time.Duration) error { return context.Canceled },
	})
	if err == nil || !emuCancelPoll.killed {
		t.Fatalf("expected poll cancel to kill launched emulator; err=%v killed=%v", err, emuCancelPoll.killed)
	}
	if err := copyFile(filepath.Join(t.TempDir(), "missing.mp4"), filepath.Join(t.TempDir(), "out.mp4")); err == nil {
		t.Fatal("expected copyFile missing-source error")
	}
	// iOS finishRecording with canceled context kills the recording process.
	iosHang := &fakeProc{waitCh: make(chan error, 1)}
	sIOSCancel := &Session{
		cfg: SessionConfig{
			Platform: uiverify.PlatformIOS,
			Start: func(_ context.Context, _ string, _, _ []string) (RunningProc, error) {
				return iosHang, nil
			},
		},
		device: DeviceInfo{Platform: uiverify.PlatformIOS, ID: "UDID-IOS"},
	}
	if err := sIOSCancel.StartRecording(t.Context(), t.TempDir()); err != nil {
		t.Fatal(err)
	}
	// Prevent Signal from completing Wait so ctx.Done() triggers Kill.
	sIOSCancel.recording = &iosRecording{proc: &blockingSignalProc{waitCh: make(chan error, 1)}}
	cctx2, cancel2 := context.WithCancel(t.Context())
	cancel2()
	_ = sIOSCancel.StopRecording(cctx2)
}

type blockingSignalProc struct {
	waitCh chan error
}

func (p *blockingSignalProc) Signal(os.Signal) error { return nil }
func (p *blockingSignalProc) Wait() error            { return <-p.waitCh }
func (p *blockingSignalProc) Kill() error {
	select {
	case p.waitCh <- errors.New("killed"):
	default:
	}
	return nil
}
