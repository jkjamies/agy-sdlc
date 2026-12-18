package driver

import (
	"context"
	"errors"
	"strings"
)

// ErrUnsupported signals that a Platform or Provider intentionally does not
// implement an optional capability (such as screen recording, screenshots, or
// deterministic flow replay on headless, BFF, or cloud targets). Callers treat
// ErrUnsupported as a clean no-op rather than a warning or failure.
var ErrUnsupported = errors.New("operation unsupported by platform or provider")

// ErrReplayInfra signals that Provider.ReplayFlow failed due to a harness or
// infrastructure error (such as a missing CLI binary, unreadable flow file, or
// unreachable driver) rather than a deterministic assertion failure (Red).
// Verifier.Reproduce treats ErrReplayInfra as unverifiable instead of confirmed
// bug reproduction.
var ErrReplayInfra = errors.New("replay infrastructure error")

// Recording represents an active harness-owned recording session (such as an
// iOS Simulator H.264 stream, segmented Android screenrecord capture, or future
// browser/trace recorder) that can be finalized cleanly via Stop.
type Recording interface {
	Stop(ctx context.Context) error
}

// Platform encapsulates target-surface lifecycle and optional harness-owned
// media capture (iOS Simulator, Android Emulator, or future web, BFF, and cloud
// runtimes). Implementations that do not have a visual screen or video recorder
// should return ErrUnsupported from CaptureScreenshot and/or StartRecording.
type Platform interface {
	Name() string
	NeedsDeviceLock() bool
	Acquire(ctx context.Context, cfg SessionConfig) (DeviceInfo, RunningProc, error)
	Shutdown(ctx context.Context, cfg SessionConfig, dev DeviceInfo, proc RunningProc) error
	CaptureScreenshot(ctx context.Context, cfg SessionConfig, dev DeviceInfo, verifyDir, dstPath string) error
	StartRecording(ctx context.Context, cfg SessionConfig, dev DeviceInfo, verifyDir, localPath string) (Recording, error)
}

// PromptHints carries provider-specific instructions interpolated into the
// blind verification and bug reproduction prompts so verifier orchestration
// stays independent of any single MCP toolset.
type PromptHints struct {
	// VerifyEvidence explains how to capture and visually inspect evidence
	// during blind verification.
	VerifyEvidence string
	// VerifyTargetNote adds provider-specific target invocation guidance for
	// blind verification.
	VerifyTargetNote string
	// ReproEvidence explains how to capture evidence during bug reproduction.
	ReproEvidence string
	// ReproFlowRules explains how to produce a deterministic Red->Green repro
	// flow for the provider (optional for providers without flow replay).
	ReproFlowRules string
	// ReproTargetNote adds provider-specific target invocation guidance for
	// bug reproduction.
	ReproTargetNote string
}

// Provider encapsulates the verification MCP driver (Maestro today; future
// Playwright, BFF/API, or cloud providers) independently of target-surface
// lifecycle and blind verifier orchestration.
type Provider interface {
	Name() string
	SupportsPlatform(platform string) bool
	Warmup(ctx context.Context, cfg SessionConfig, dev DeviceInfo) error
	IsActionTool(toolName string) bool
	FlowExtensions() []string
	DefaultReproFlowFile() string
	ValidateFlow(raw string, allowRunScript bool) error
	ReplayFlow(ctx context.Context, cfg SessionConfig, dev DeviceInfo, verifyDir, flowRelPath string, allowRunScript bool) ([]byte, error)
	PromptHints() PromptHints
}

// LookupPlatform returns the built-in Platform implementation for name.
func LookupPlatform(name string) (Platform, bool) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "ios":
		return iosPlatform{}, true
	case "android":
		return androidPlatform{}, true
	default:
		return nil, false
	}
}

// LookupProvider returns the built-in Provider implementation for name.
func LookupProvider(name string) (Provider, bool) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "maestro":
		return maestroProvider{}, true
	default:
		return nil, false
	}
}
