package driver

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/agy"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
)

const (
	defaultTurnInactivity = 5 * time.Minute
	defaultTurnMaxDur     = 15 * time.Minute
)

// RunMCPTurn runs one fresh, blind headless agy turn using agy.VerifySettings
// (exact MCP tool allowlist; read_file, write_file, command, and URL built-ins
// denied). The working directory is always req.VerifyDir, never a repo checkout.
func (s *Session) RunMCPTurn(ctx context.Context, req TurnRequest) (TurnResult, error) {
	if strings.TrimSpace(req.VerifyDir) == "" {
		return TurnResult{}, errors.New("verify directory is required")
	}
	if err := os.MkdirAll(req.VerifyDir, layout.DirMode); err != nil {
		return TurnResult{}, fmt.Errorf("prepare verify directory: %w", err)
	}
	settings, err := agy.VerifySettingsWithDirs(req.AllowedTools, req.StateRoot, req.WorkRoot, req.ReadOnlyDirs...)
	if err != nil {
		return TurnResult{}, fmt.Errorf("build verifier settings: %w", err)
	}

	var schemaPath string
	if strings.TrimSpace(req.SchemaJSON) != "" {
		f, err := os.CreateTemp("", "agy-verify-schema-*.json")
		if err != nil {
			return TurnResult{}, fmt.Errorf("create schema file: %w", err)
		}
		schemaPath = f.Name()
		defer os.Remove(schemaPath)
		if err := f.Chmod(layout.FileMode); err != nil {
			f.Close()
			return TurnResult{}, fmt.Errorf("chmod schema file: %w", err)
		}
		if _, err := f.WriteString(req.SchemaJSON); err != nil {
			f.Close()
			return TurnResult{}, fmt.Errorf("write schema file: %w", err)
		}
		if err := f.Close(); err != nil {
			return TurnResult{}, fmt.Errorf("close schema file: %w", err)
		}
	}

	maxDur := req.MaxDuration
	if maxDur <= 0 {
		_, _, _, maxDur = s.cfg.Limits.EffectiveLimits()
	}
	if maxDur <= 0 {
		maxDur = defaultTurnMaxDur
	}
	timeout := req.Timeout
	if timeout <= 0 || timeout > maxDur {
		timeout = min(defaultTurnInactivity, maxDur)
	}

	runner := agy.Runner{
		Bin:         s.cfg.AgyBin,
		Model:       strings.TrimSpace(req.Model),
		Timeout:     timeout,
		MaxDuration: maxDur,
		SchemaPath:  schemaPath,
		Settings:    settings,
		Sandbox:     s.cfg.Sandbox,
		Env:         req.Env,
		Steps:       req.Steps,
		Sleep:       s.cfg.Sleep,
	}

	start := s.cfg.Now()
	var run agy.Run
	if s.cfg.RunAgy != nil {
		run, err = s.cfg.RunAgy(ctx, runner, req.VerifyDir, req.Prompt)
	} else {
		run, err = runner.Run(ctx, req.VerifyDir, req.Prompt, "")
	}
	elapsed := s.cfg.Now().Sub(start)
	if elapsed < 0 {
		elapsed = 0
	}
	return TurnResult{Run: run, Elapsed: elapsed, Settings: settings}, err
}

// ReplayFlow validates flowRelPath inside verifyDir via os.OpenRoot and
// uiverify.ValidateMaestroYAML before replaying it deterministically through
// the maestro CLI against the session's resolved device.
func (s *Session) ReplayFlow(ctx context.Context, verifyDir, flowRelPath string, allowRunScript bool) ([]byte, error) {
	if !uiverify.ValidArtifactRelPath(flowRelPath) {
		return nil, fmt.Errorf("invalid Maestro flow path %q", flowRelPath)
	}
	root, err := os.OpenRoot(verifyDir)
	if err != nil {
		return nil, fmt.Errorf("open verify directory: %w", err)
	}
	defer root.Close()

	data, err := root.ReadFile(flowRelPath)
	if err != nil {
		return nil, fmt.Errorf("read Maestro flow %q: %w", flowRelPath, err)
	}
	if err := uiverify.ValidateMaestroYAML(string(data), allowRunScript); err != nil {
		return nil, fmt.Errorf("unsafe Maestro flow %q: %w", flowRelPath, err)
	}
	absFlow := filepath.Join(verifyDir, filepath.FromSlash(flowRelPath))
	argv := []string{s.cfg.MaestroBin, "--device", s.device.ID, "test", absFlow}
	stdout, stderr, err := s.cfg.Exec(ctx, verifyDir, nil, argv)
	combined := append(append([]byte(nil), stdout...), stderr...)
	if err != nil {
		return combined, fmt.Errorf("maestro replay %s: %w", flowRelPath, err)
	}
	return combined, nil
}
