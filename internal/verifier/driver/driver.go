// Package driver provides the reusable, flow-agnostic UI MCP interactor and
// target/recording harness shared by UI verification flows (such as post-edit
// verification and future bug reproduction). It manages per-device locking,
// simulator/emulator discovery and auto-boot, argv-only target app lifecycle,
// harness-owned MP4 video and screenshot capture, blind headless agy MCP turns,
// and deterministic Maestro flow replay.
package driver

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/agy"
	"github.com/jkjamies/agy-sdlc/internal/platform/lock"
	"github.com/jkjamies/agy-sdlc/internal/platform/proc"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
)

// ExecFunc executes a single argv command inside dir with env and returns
// combined stdout/stderr output or stdout/stderr separately.
type ExecFunc func(ctx context.Context, dir string, env, argv []string) (stdout, stderr []byte, err error)

// RunningProc represents a long-running background harness process (such as a
// video recorder or Android emulator) that can be interrupted and waited on.
type RunningProc interface {
	Signal(sig os.Signal) error
	Wait() error
	Kill() error
}

// StartFunc launches a long-running argv process inside dir with env.
type StartFunc func(ctx context.Context, dir string, env, argv []string) (RunningProc, error)

// AgyRunFunc runs one blind headless agy turn for testing overrides.
type AgyRunFunc func(ctx context.Context, runner agy.Runner, dir, prompt string) (agy.Run, error)

// DeviceInfo describes the simulator or emulator resolved for a Session.
type DeviceInfo struct {
	Platform        string
	ID              string
	Name            string
	BootedByHarness bool
}

// TargetConfig configures how the target application under test is built,
// installed, started, checked for readiness, and torn down.
type TargetConfig struct {
	AppID      string
	Build      []repoconfig.Command
	Install    []repoconfig.Command
	Start      []repoconfig.Command
	ReadyCheck []repoconfig.Command
	Teardown   []repoconfig.Command
	Env        map[string]string
	Timeout    time.Duration
}

// SessionConfig configures OpenSession.
type SessionConfig struct {
	Provider   string
	Platform   string
	Device     string
	LockDir    string
	AgyBin     string
	MaestroBin string
	Sandbox    bool
	Limits     uiverify.Limits

	// Test/runtime hooks; nil uses real OS executables.
	Exec     ExecFunc
	Start    StartFunc
	RunAgy   AgyRunFunc
	Sleep    func(ctx context.Context, d time.Duration) error
	Now      func() time.Time
	CloseDir string // optional verify dir used if teardown runs on Close
}

// TurnRequest configures a single blind headless agy MCP turn.
type TurnRequest struct {
	VerifyDir        string
	Prompt           string
	SchemaJSON       string
	Model            string
	AllowedTools     []string
	ReadOnlyDirs     []string
	AllowReadWorkDir bool
	AllowRunScript   bool
	StateRoot        string
	WorkRoot         string
	Timeout          time.Duration
	MaxDuration      time.Duration
	Steps            io.Writer
	OnProgress       func(agy.TurnProgress)
	Env              []string
}

// TurnResult captures the outcome of one blind headless agy MCP turn.
type TurnResult struct {
	Run          agy.Run
	Elapsed      time.Duration
	Settings     string
	SyncWarnings []string
}

// Session owns a locked simulator/emulator target across one or more target
// builds, recordings, and blind MCP turns. Call Close when finished so the
// device is shut down (only if booted by the harness) and the lock is released.
type Session struct {
	cfg           SessionConfig
	device        DeviceInfo
	emuProc       RunningProc
	releaseLock   func()
	mu            sync.Mutex
	closed        bool
	warmed        bool
	recording     *activeRecording
	lastTarget    *TargetConfig
	lastCheckout  string
	lastVerifyDir string
}

// OpenSession acquires the per-device lock, discovers or boots the requested
// simulator/emulator, and returns a reusable Session.
func OpenSession(ctx context.Context, cfg SessionConfig) (*Session, error) {
	cfg.Provider = strings.ToLower(strings.TrimSpace(cfg.Provider))
	if cfg.Provider == "" {
		cfg.Provider = uiverify.ProviderMaestro
	}
	if cfg.Provider != uiverify.ProviderMaestro {
		return nil, fmt.Errorf("unsupported UI verification provider %q", cfg.Provider)
	}
	cfg.Platform = strings.ToLower(strings.TrimSpace(cfg.Platform))
	if cfg.Platform != uiverify.PlatformIOS && cfg.Platform != uiverify.PlatformAndroid {
		return nil, fmt.Errorf("unsupported UI verification platform %q", cfg.Platform)
	}
	cfg.AgyBin = cmp.Or(strings.TrimSpace(cfg.AgyBin), "agy")
	cfg.MaestroBin = cmp.Or(strings.TrimSpace(cfg.MaestroBin), "maestro")
	if cfg.Exec == nil {
		cfg.Exec = defaultExec
	}
	if cfg.Start == nil {
		cfg.Start = defaultStart
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}

	var release func()
	if strings.TrimSpace(cfg.LockDir) != "" {
		var err error
		release, err = lock.AcquireDevice(ctx, cfg.LockDir, cfg.Platform, cfg.Device)
		if err != nil {
			return nil, fmt.Errorf("acquire device lock: %w", err)
		}
	}

	dev, emuProc, err := resolveAndBootDevice(ctx, cfg)
	if err != nil {
		if release != nil {
			release()
		}
		return nil, err
	}

	return &Session{
		cfg:         cfg,
		device:      dev,
		emuProc:     emuProc,
		releaseLock: release,
	}, nil
}

// Device returns the resolved simulator or emulator info for this session.
func (s *Session) Device() DeviceInfo { return s.device }

// Platform returns the normalized target platform ("ios" or "android").
func (s *Session) Platform() string { return s.device.Platform }

// Close stops any active recording, runs teardown for the last prepared target
// best-effort, shuts down the simulator/emulator only if OpenSession booted it,
// and releases the per-device lock. Safe to call more than once.
func (s *Session) Close(ctx context.Context) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	rec := s.recording
	s.recording = nil
	target := s.lastTarget
	checkout := s.lastCheckout
	verifyDir := cmp.Or(s.lastVerifyDir, s.cfg.CloseDir)
	emuProc := s.emuProc
	s.emuProc = nil
	release := s.releaseLock
	s.releaseLock = nil
	s.mu.Unlock()

	if release != nil {
		defer release()
	}
	if ctx == nil || ctx.Err() != nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
	}

	var errs []error
	if rec != nil {
		if err := s.finishRecording(ctx, rec); err != nil {
			errs = append(errs, err)
		}
	}
	if target != nil && len(target.Teardown) > 0 {
		if err := s.TeardownTarget(ctx, verifyDir, checkout, *target); err != nil {
			errs = append(errs, err)
		}
	}
	if s.device.BootedByHarness {
		if err := shutdownDevice(ctx, s.cfg, s.device, emuProc); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func defaultExec(ctx context.Context, dir string, env, argv []string) ([]byte, []byte, error) {
	if len(argv) == 0 {
		return nil, nil, errors.New("empty command")
	}
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	proc.Group(cmd, 5*time.Second)
	if dir != "" {
		cmd.Dir = dir
	}
	cmd.Env = proc.CleanEnv(env...)
	var outBuf, errBuf cappedBuffer
	outBuf.limit = 4 << 20
	errBuf.limit = 1 << 20
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err := cmd.Run()
	proc.KillGroup(cmd)
	return outBuf.Bytes(), errBuf.Bytes(), err
}

type osRunningProc struct {
	cmd  *exec.Cmd
	done chan error
}

func (p *osRunningProc) Signal(sig os.Signal) error {
	if p.cmd.Process == nil {
		return nil
	}
	if s, ok := sig.(syscall.Signal); ok {
		return syscall.Kill(-p.cmd.Process.Pid, s)
	}
	return p.cmd.Process.Signal(sig)
}

func (p *osRunningProc) Wait() error {
	return <-p.done
}

func (p *osRunningProc) Kill() error {
	proc.KillGroup(p.cmd)
	return nil
}

func defaultStart(ctx context.Context, dir string, env, argv []string) (RunningProc, error) {
	if len(argv) == 0 {
		return nil, errors.New("empty command")
	}
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	proc.Group(cmd, 5*time.Second)
	if dir != "" {
		cmd.Dir = dir
	}
	cmd.Env = proc.CleanEnv(env...)
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	done := make(chan error, 1)
	go func() {
		done <- cmd.Wait()
	}()
	return &osRunningProc{cmd: cmd, done: done}, nil
}

type cappedBuffer struct {
	buf   []byte
	limit int
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if b.limit <= 0 {
		return n, nil
	}
	rem := b.limit - len(b.buf)
	if rem > 0 {
		if len(p) > rem {
			p = p[:rem]
		}
		b.buf = append(b.buf, p...)
	}
	return n, nil
}

func (b *cappedBuffer) Bytes() []byte { return b.buf }
