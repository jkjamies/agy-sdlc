package run

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"

	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
	"github.com/jkjamies/agy-sdlc/internal/validator/validator"
	"github.com/jkjamies/agy-sdlc/internal/verifier/driver"
	"github.com/jkjamies/agy-sdlc/internal/verifier/verifier"
	"github.com/jkjamies/agy-sdlc/internal/worker/workspace"
)

// MakeVerifyDir creates a task-scoped read-only staging directory under /tmp
// for UI verification failure screenshots handed to coding fix turns.
func MakeVerifyDir() (string, error) {
	return workspace.MakeVerifyDir()
}

// runnerUIVerifier adapts internal/verifier/verifier onto validator.UIVerifier,
// keeping a single driver.Session open across Verify #1 -> Fix Round -> Verify #2
// and closing it (shutting down the simulator/emulator only if booted by the
// harness) when the task run finishes.
type runnerUIVerifier struct {
	t               task.Task
	cfg             repoconfig.Config
	global          uiverify.GlobalConfig
	checkout        string
	outDir          string
	lockDir         string
	stateRoot       string
	workRoot        string
	contextDir      string
	sandbox         bool
	sandboxChecksFn func([]string) ([]string, error)
	fence           func(label string) string

	openSessionFn func(context.Context, driver.SessionConfig) (*driver.Session, error)
	verifyFn      func(context.Context, verifier.Request) (verifier.Response, error)
	reproFn       func(context.Context, verifier.ReproRequest) (verifier.ReproResponse, error)

	mu   sync.Mutex
	sess *driver.Session
}

func (u *runnerUIVerifier) setOutDir(dir string) {
	u.mu.Lock()
	u.outDir = dir
	u.mu.Unlock()
}

func (u *runnerUIVerifier) currentOutDir() string {
	u.mu.Lock()
	dir := u.outDir
	u.mu.Unlock()
	return dir
}

func (u *runnerUIVerifier) verifyDir() string {
	return filepath.Join(u.currentOutDir(), "verify")
}

func (u *runnerUIVerifier) reproDir() string {
	return filepath.Join(u.currentOutDir(), "repro")
}

func (u *runnerUIVerifier) VerifyUI(ctx context.Context, req validator.UIVerifyRequest) (validator.UIVerifyResponse, error) {
	uv := u.cfg.UIVerify
	if uv == nil || !uv.Enabled() {
		return validator.UIVerifyResponse{}, nil
	}
	sess, err := u.ensureSession(ctx, uv, u.verifyDir())
	if err != nil {
		return validator.UIVerifyResponse{}, err
	}

	model := cmp.Or(u.t.VerifyModel, uv.Model, task.DefaultVerifyModel)
	recordVideo := u.global.EffectiveRecordVideoForAttempt(req.Attempt)
	if uv.RecordVideo != nil {
		recordVideo = *uv.RecordVideo
	}
	allowedTools := u.effectiveTools(uv)
	_, _, _, defTimeout := u.global.Limits.EffectiveLimits()
	timeout := uv.EffectiveTimeout(defTimeout)

	vdir := u.verifyDir()
	_ = os.MkdirAll(vdir, layout.DirMode)

	var stepsWriter io.Writer
	logsDir := filepath.Join(u.currentOutDir(), layout.LogsDir)
	_ = os.MkdirAll(logsDir, layout.DirMode)
	stepLogPath := filepath.Join(logsDir, fmt.Sprintf("verify-%d.steps.log", max(req.Attempt, 1)))
	if f, ferr := os.OpenFile(stepLogPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, layout.FileMode); ferr == nil {
		defer f.Close()
		stepsWriter = f
	}

	verifyFn := u.verifyFn
	if verifyFn == nil {
		v := verifier.Verifier{Fence: u.fence}
		verifyFn = v.Verify
	}
	resp, err := verifyFn(ctx, verifier.Request{
		TaskID:            u.t.ID,
		TicketKey:         u.t.Ticket.Key,
		TicketTitle:       u.t.Ticket.Title,
		TicketSummary:     u.t.Ticket.Body,
		Plan:              req.Plan,
		ReviewDeltas:      req.ReviewDeltas,
		ReproFlow:         req.ReproFlow,
		ReachabilityNotes: req.ReachabilityNotes,
		CheckoutDir:       u.checkout,
		VerifyDir:         vdir,
		StateRoot:         u.stateRoot,
		WorkRoot:          u.workRoot,
		Provider:          uv.Provider,
		Platform:          uv.Platform,
		Device:            uv.Device,
		Model:             model,
		Attempt:           req.Attempt,
		Timeout:           timeout,
		AllowRunScript:    uv.AllowRunScript,
		StrictDeviations:  uv.StrictDeviations,
		RecordVideo:       recordVideo,
		AllowedTools:      allowedTools,
		Limits:            u.global.Limits,
		Steps:             stepsWriter,
		Session:           sess,
		Target: driver.TargetConfig{
			AppID:          uv.AppID,
			URL:            uv.URL,
			AllowedOrigins: uv.AllowedOrigins,
			Viewport:       uv.Viewport,
			Build:          uv.Build,
			Install:        uv.Install,
			Start:          uv.Start,
			ReadyCheck:     uv.ReadyCheck,
			Teardown:       uv.Teardown,
			Env:            u.cfg.Env,
			Timeout:        timeout,
			Sandbox:        u.targetSandbox(),
		},
	})
	if err != nil {
		return validator.UIVerifyResponse{}, err
	}
	return validator.UIVerifyResponse{
		Result: resp.Result,
		Usage: task.Usage{
			Input:     resp.Usage.InputTokens,
			Output:    resp.Usage.OutputTokens,
			Thinking:  resp.Usage.ThinkingTokens,
			CacheRead: resp.Usage.CacheReadTokens,
		},
		Elapsed: resp.Elapsed,
	}, nil
}

func (u *runnerUIVerifier) ensureSession(ctx context.Context, uv *repoconfig.UIVerifyConfig, closeDir string) (*driver.Session, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.sess != nil {
		return u.sess, nil
	}
	openFn := u.openSessionFn
	if openFn == nil {
		openFn = driver.OpenSession
	}
	sess, err := openFn(ctx, driver.SessionConfig{
		Provider:       uv.Provider,
		Platform:       uv.Platform,
		Device:         uv.Device,
		URL:            uv.URL,
		AllowedOrigins: uv.AllowedOrigins,
		Viewport:       uv.Viewport,
		LockDir:        u.lockDir,
		Sandbox:        u.sandbox,
		Limits:         u.global.Limits,
		CloseDir:       closeDir,
	})
	if err != nil {
		return nil, err
	}
	u.sess = sess
	return sess, nil
}

func (u *runnerUIVerifier) Close(ctx context.Context) {
	u.mu.Lock()
	sess := u.sess
	u.sess = nil
	u.mu.Unlock()
	if sess != nil {
		_ = sess.Close(ctx)
	}
}

func (u *runnerUIVerifier) targetSandbox() func([]string) ([]string, error) {
	if !u.cfg.SandboxChecks {
		return nil
	}
	if u.sandboxChecksFn == nil {
		return func([]string) ([]string, error) {
			return nil, errors.New("the repo config asks for sandbox_checks, and the Seatbelt sandbox is macOS's alone")
		}
	}
	return u.sandboxChecksFn
}

func (u *runnerUIVerifier) effectiveTools(uv *repoconfig.UIVerifyConfig) []string {
	return u.global.EffectiveToolsFor(uv.Provider, uv.MCPServer)
}
