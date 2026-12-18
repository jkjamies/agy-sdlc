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

func (p *fakeProc) Wait() error { return <-p.waitCh }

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
	s, err := OpenSession(t.Context(), SessionConfig{
		Platform: uiverify.PlatformAndroid,
		Device:   "Pixel_8_API_35",
		Exec: func(_ context.Context, _ string, _, argv []string) ([]byte, []byte, error) {
			if slices.Equal(argv, []string{"adb", "devices"}) {
				polls++
				if polls < 2 {
					return []byte("List of devices attached\n"), nil, nil
				}
				return []byte("List of devices attached\nemulator-5554\tdevice\n"), nil, nil
			}
			if len(argv) >= 4 && argv[0] == "adb" && argv[3] == "emu" {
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
	var pulled, removed bool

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
	if !pulled || !removed {
		t.Fatalf("pulled=%v removed=%v, want both true", pulled, removed)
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
