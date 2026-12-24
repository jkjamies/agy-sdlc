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
	"net/http"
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
// video recorder, web target server, or Android emulator) that can be
// interrupted and waited on.
type RunningProc interface {
	Signal(sig os.Signal) error
	Wait() error
	Kill() error
}

// StartFunc launches a long-running argv process inside dir with env.
type StartFunc func(ctx context.Context, dir string, env, argv []string) (RunningProc, error)

// AgyRunFunc runs one blind headless agy turn for testing overrides.
type AgyRunFunc func(ctx context.Context, runner agy.Runner, dir, prompt string) (agy.Run, error)

// DeviceInfo describes the simulator, emulator, or web target resolved for a Session.
type DeviceInfo struct {
	Platform        string
	ID              string
	Name            string
	BootedByHarness bool
}

// TargetConfig configures how the target application or service under test is
// built, installed, started, checked for readiness, and torn down.
type TargetConfig struct {
	AppID          string
	URL            string
	AllowedOrigins []string
	Viewport       string
	Build          []repoconfig.Command
	Install        []repoconfig.Command
	Start          []repoconfig.Command
	ReadyCheck     []repoconfig.Command
	Teardown       []repoconfig.Command
	Env            map[string]string
	Timeout        time.Duration
	// Sandbox optionally wraps every target argv command (build, install,
	// start, ready_check, teardown) in Seatbelt when repo sandbox_checks is on.
	Sandbox func(argv []string) ([]string, error)
}

// SessionConfig configures OpenSession.
type SessionConfig struct {
	Provider       string
	Platform       string
	Device         string
	URL            string
	AllowedOrigins []string
	Viewport       string
	LockDir        string
	AgyBin         string
	MaestroBin     string
	NodeBin        string
	Sandbox        bool
	Limits         uiverify.Limits

	// Optional interface overrides for custom/future providers (such as
	// BFF/API or cloud backends) and tests. When nil, OpenSession resolves
	// Provider and Platform via LookupProvider and LookupPlatform.
	ProviderImpl Provider
	PlatformImpl Platform

	// Test/runtime hooks; nil uses real OS executables and loopback HTTP client.
	Exec       ExecFunc
	Start      StartFunc
	RunAgy     AgyRunFunc
	HTTPClient *http.Client
	Sleep      func(ctx context.Context, d time.Duration) error
	Now        func() time.Time
	CloseDir   string // optional verify dir used if teardown runs on Close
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
	SyncVideo        bool
	StateRoot        string
	WorkRoot         string
	Timeout          time.Duration
	MaxDuration      time.Duration
	Steps            io.Writer
	OnProgress       func(agy.TurnProgress)
	Env              []string
	ConversationID   string
}

// TurnResult captures the outcome of one blind headless agy MCP turn.
type TurnResult struct {
	Run          agy.Run
	Elapsed      time.Duration
	Settings     string
	SyncWarnings []string
}

// Session owns an acquired verification target (simulator, emulator, web
// browser/server, BFF server, or cloud endpoint) across one or more target
// builds, recordings, and blind MCP turns. Call Close when finished so
// harness-started runtimes and background servers are shut down cleanly and
// any device lock is released.
type Session struct {
	cfg             SessionConfig
	provider        Provider
	platform        Platform
	device          DeviceInfo
	emuProc         RunningProc
	bgProcs         []*bgProcess
	releaseLock     func()
	prepareMu       sync.Mutex
	mu              sync.Mutex
	closed          bool
	warmed          bool
	harnessRecorded bool
	recording       Recording
	lastTarget      *TargetConfig
	lastCheckout    string
	lastVerifyDir   string
}

// OpenSession resolves the Provider and Platform implementations, acquires a
// per-device lock when required by the platform, acquires or boots the target,
// and returns a reusable Session.
func OpenSession(ctx context.Context, cfg SessionConfig) (*Session, error) {
	prov, err := resolveProvider(&cfg)
	if err != nil {
		return nil, err
	}
	plat, err := resolvePlatform(&cfg)
	if err != nil {
		return nil, err
	}
	if !prov.SupportsPlatform(cfg.Platform) {
		return nil, fmt.Errorf("provider %q does not support platform %q", cfg.Provider, cfg.Platform)
	}
	cfg.AgyBin = cmp.Or(strings.TrimSpace(cfg.AgyBin), "agy")
	cfg.MaestroBin = cmp.Or(strings.TrimSpace(cfg.MaestroBin), "maestro")
	cfg.NodeBin = cmp.Or(strings.TrimSpace(cfg.NodeBin), "node")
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
	if plat.NeedsDeviceLock() && strings.TrimSpace(cfg.LockDir) != "" {
		release, err = lock.AcquireDevice(ctx, cfg.LockDir, cfg.Platform, cfg.Device)
		if err != nil {
			return nil, fmt.Errorf("acquire device lock: %w", err)
		}
	}

	dev, emuProc, err := plat.Acquire(ctx, cfg)
	if err != nil {
		if release != nil {
			release()
		}
		return nil, err
	}
	if strings.TrimSpace(dev.Platform) == "" {
		dev.Platform = cfg.Platform
	}

	return &Session{
		cfg:         cfg,
		provider:    prov,
		platform:    plat,
		device:      dev,
		emuProc:     emuProc,
		releaseLock: release,
	}, nil
}

func resolveProvider(cfg *SessionConfig) (Provider, error) {
	if cfg.ProviderImpl != nil {
		name := strings.ToLower(strings.TrimSpace(cfg.ProviderImpl.Name()))
		if name == "" {
			return nil, errors.New("custom UI verification provider has empty name")
		}
		cfg.Provider = cmp.Or(strings.ToLower(strings.TrimSpace(cfg.Provider)), name)
		return cfg.ProviderImpl, nil
	}
	cfg.Provider = strings.ToLower(strings.TrimSpace(cfg.Provider))
	if cfg.Provider == "" {
		cfg.Provider = uiverify.ProviderMaestro
	}
	prov, ok := LookupProvider(cfg.Provider)
	if !ok {
		return nil, fmt.Errorf("unsupported UI verification provider %q", cfg.Provider)
	}
	return prov, nil
}

func resolvePlatform(cfg *SessionConfig) (Platform, error) {
	if cfg.PlatformImpl != nil {
		name := strings.ToLower(strings.TrimSpace(cfg.PlatformImpl.Name()))
		if name == "" {
			return nil, errors.New("custom UI verification platform has empty name")
		}
		cfg.Platform = cmp.Or(strings.ToLower(strings.TrimSpace(cfg.Platform)), name)
		return cfg.PlatformImpl, nil
	}
	cfg.Platform = strings.ToLower(strings.TrimSpace(cfg.Platform))
	plat, ok := LookupPlatform(cfg.Platform)
	if !ok {
		return nil, fmt.Errorf("unsupported UI verification platform %q", cfg.Platform)
	}
	return plat, nil
}

func (s *Session) providerOrDefault() Provider {
	if s != nil && s.provider != nil {
		return s.provider
	}
	return maestroProvider{}
}

func (s *Session) platformOrNil() Platform {
	if s == nil {
		return nil
	}
	if s.platform != nil {
		return s.platform
	}
	plat, _ := LookupPlatform(s.device.Platform)
	return plat
}

// Device returns the resolved target/device info for this session.
func (s *Session) Device() DeviceInfo { return s.device }

// Platform returns the normalized target platform name (such as "ios",
// "android", "web", or a custom platform).
func (s *Session) Platform() string { return s.device.Platform }

// Provider returns the normalized provider name (such as "maestro").
func (s *Session) Provider() string { return s.providerOrDefault().Name() }

// PromptHints returns the active provider's prompt instructions.
func (s *Session) PromptHints() PromptHints { return s.providerOrDefault().PromptHints() }

// IsActionTool reports whether toolName triggers lazy recording for the active
// provider.
func (s *Session) IsActionTool(toolName string) bool {
	return s.providerOrDefault().IsActionTool(toolName)
}

// FlowExtensions returns the filename extensions recognized as replayable
// verification flows by the active provider.
func (s *Session) FlowExtensions() []string { return s.providerOrDefault().FlowExtensions() }

// DefaultReproFlowFile returns the default filename used for deterministic
// bug-reproduction flows by the active provider (empty if unsupported).
func (s *Session) DefaultReproFlowFile() string {
	return s.providerOrDefault().DefaultReproFlowFile()
}

// ValidateFlow validates a raw flow file using the active provider's safety
// checks (including session origin confinement when supported by the provider).
func (s *Session) ValidateFlow(raw string, allowRunScript bool) error {
	prov := s.providerOrDefault()
	if scoped, ok := prov.(originScopedValidator); ok {
		return scoped.validateFlowForSession(raw, s.cfg, s.device, allowRunScript)
	}
	return prov.ValidateFlow(raw, allowRunScript)
}

// NormalizeReproFlow rewrites provider-specific ephemeral session details
// (such as same-origin ephemeral web ports) into portable form before
// persisting a confirmed reproduction flow.
func (s *Session) NormalizeReproFlow(raw string) string {
	prov := s.providerOrDefault()
	if norm, ok := prov.(reproFlowNormalizer); ok {
		return norm.normalizeReproFlow(raw, s.cfg, s.device)
	}
	return raw
}

// CollectArtifacts collects and validates media and flow artifacts in
// verifyDir using the active provider's flow validator and attribution.
func (s *Session) CollectArtifacts(verifyDir string, limits uiverify.Limits, allowRunScript bool) (uiverify.ArtifactManifest, []string, error) {
	return CollectArtifactsWithProvider(verifyDir, limits, allowRunScript, s.providerOrDefault())
}

// Close stops any active recording and background target servers, runs teardown
// for the last prepared target best-effort, shuts down the target runtime only
// if OpenSession started it, and releases any per-device lock. Safe to call
// more than once.
func (s *Session) Close(ctx context.Context) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	rec := s.recording
	s.recording = nil
	bgProcs := s.bgProcs
	s.bgProcs = nil
	target := s.lastTarget
	checkout := s.lastCheckout
	verifyDir := cmp.Or(s.lastVerifyDir, s.cfg.CloseDir)
	emuProc := s.emuProc
	s.emuProc = nil
	release := s.releaseLock
	s.releaseLock = nil
	plat := s.platformOrNil()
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
		if err := rec.Stop(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	for i := len(bgProcs) - 1; i >= 0; i-- {
		bgProcs[i].stop(ctx)
	}
	if target != nil && len(target.Teardown) > 0 {
		if err := s.TeardownTarget(ctx, verifyDir, checkout, *target); err != nil {
			errs = append(errs, err)
		}
	}
	if s.device.BootedByHarness && plat != nil {
		if err := plat.Shutdown(ctx, s.cfg, s.device, emuProc); err != nil {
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

const bgProcOutputLimit = 256 << 10

type osRunningProc struct {
	cmd    *exec.Cmd
	done   chan error
	stdout *syncCappedBuffer
	stderr *syncCappedBuffer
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

func (p *osRunningProc) Output() ([]byte, []byte) {
	if p == nil {
		return nil, nil
	}
	var out, errb []byte
	if p.stdout != nil {
		out = p.stdout.Bytes()
	}
	if p.stderr != nil {
		errb = p.stderr.Bytes()
	}
	return out, errb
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
	stdout := &syncCappedBuffer{limit: bgProcOutputLimit}
	stderr := &syncCappedBuffer{limit: bgProcOutputLimit}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	done := make(chan error, 1)
	go func() {
		done <- cmd.Wait()
	}()
	return &osRunningProc{cmd: cmd, done: done, stdout: stdout, stderr: stderr}, nil
}

type syncCappedBuffer struct {
	mu    sync.Mutex
	buf   cappedBuffer
	limit int
}

func (b *syncCappedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.buf.limit == 0 {
		b.buf.limit = b.limit
	}
	return b.buf.Write(p)
}

func (b *syncCappedBuffer) Bytes() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]byte(nil), b.buf.Bytes()...)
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
