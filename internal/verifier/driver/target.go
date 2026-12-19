package driver

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
)

const defaultTargetStepTimeout = 10 * time.Minute

// PrepareTarget runs the target's build, install, start, and ready_check argv
// command sequences in order inside checkoutDir, substituting $AGY_DEVICE_ID,
// $AGY_APP_ID, $AGY_TARGET_URL, $AGY_TARGET_PORT, $AGY_VIEWPORT,
// $AGY_PLATFORM, $AGY_VERIFY_DIR, and $AGY_CHECKOUT element-wise without ever
// invoking a shell. Scrubbed logs are persisted under verifyDir/logs/.
// For platforms implementing BackgroundStartPlatform, target.Start launches
// long-running background server processes and target.ReadyCheck (or a built-in
// HTTP readiness probe) waits until the server accepts traffic.
func (s *Session) PrepareTarget(ctx context.Context, verifyDir, checkoutDir string, target TargetConfig) error {
	s.prepareMu.Lock()
	defer s.prepareMu.Unlock()
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return fmt.Errorf("session is closed")
	}
	cp := target
	s.lastTarget = &cp
	s.lastCheckout = checkoutDir
	s.lastVerifyDir = verifyDir
	s.mu.Unlock()

	if err := os.MkdirAll(filepath.Join(verifyDir, "logs"), layout.DirMode); err != nil {
		return fmt.Errorf("prepare target log dir: %w", err)
	}

	if s.startsInBackground() {
		s.stopBackgroundProcs(ctx)
		if err := s.runTargetStage(ctx, verifyDir, checkoutDir, target, "build", target.Build); err != nil {
			return err
		}
		if s.isClosed() {
			return fmt.Errorf("session is closed")
		}
		if err := s.runTargetStage(ctx, verifyDir, checkoutDir, target, "install", target.Install); err != nil {
			return err
		}
		if s.isClosed() {
			return fmt.Errorf("session is closed")
		}
		if err := s.startTargetBackground(ctx, verifyDir, checkoutDir, target); err != nil {
			return err
		}
		return s.waitTargetReady(ctx, verifyDir, checkoutDir, target)
	}

	stages := []struct {
		name string
		cmds []repoconfig.Command
	}{
		{"build", target.Build},
		{"install", target.Install},
		{"start", target.Start},
		{"ready", target.ReadyCheck},
	}
	for _, st := range stages {
		if err := s.runTargetStage(ctx, verifyDir, checkoutDir, target, st.name, st.cmds); err != nil {
			return err
		}
	}
	return nil
}

// TeardownTarget executes target.Teardown commands best-effort, returning any
// combined failure while continuing through remaining teardown commands.
func (s *Session) TeardownTarget(ctx context.Context, verifyDir, checkoutDir string, target TargetConfig) error {
	if len(target.Teardown) == 0 {
		return nil
	}
	if verifyDir != "" {
		_ = os.MkdirAll(filepath.Join(verifyDir, "logs"), layout.DirMode)
	}
	return s.runTargetStage(ctx, verifyDir, checkoutDir, target, "teardown", target.Teardown)
}

func (s *Session) runTargetStage(ctx context.Context, verifyDir, checkoutDir string, target TargetConfig, stage string, cmds []repoconfig.Command) error {
	if len(cmds) == 0 {
		return nil
	}
	timeout := target.Timeout
	if timeout <= 0 {
		timeout = defaultTargetStepTimeout
	}
	vars := s.targetVars(target, verifyDir, checkoutDir)
	env := targetEnv(target.Env, vars)

	for i, raw := range cmds {
		argv := expandArgv(raw, vars)
		stepCtx, cancel := context.WithTimeout(ctx, timeout)
		stdout, stderr, err := s.cfg.Exec(stepCtx, checkoutDir, env, argv)
		cancel()

		if verifyDir != "" {
			logPath := filepath.Join(verifyDir, "logs", fmt.Sprintf("%s-%d.log", stage, i+1))
			writeScrubbedLog(logPath, argv, stdout, stderr)
		}
		if err != nil {
			return fmt.Errorf("target %s command %d (%s): %w", stage, i+1, argv[0], err)
		}
	}
	return nil
}

func targetVars(dev DeviceInfo, appID, targetURL, verifyDir, checkoutDir string) map[string]string {
	resolvedURL := resolvedTargetURL(dev, targetURL)
	return map[string]string{
		"AGY_DEVICE_ID":   dev.ID,
		"AGY_APP_ID":      appID,
		"AGY_TARGET_URL":  resolvedURL,
		"AGY_TARGET_PORT": extractURLPort(resolvedURL),
		"AGY_PLATFORM":    dev.Platform,
		"AGY_VERIFY_DIR":  verifyDir,
		"AGY_CHECKOUT":    checkoutDir,
	}
}

func targetEnv(extra map[string]string, vars map[string]string) []string {
	merged := make(map[string]string, len(extra)+len(vars))
	for k, v := range extra {
		merged[k] = v
	}
	for k, v := range vars {
		if v != "" {
			merged[k] = v
		}
	}
	keys := make([]string, 0, len(merged))
	for k := range merged {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+merged[k])
	}
	return out
}

func expandArgv(argv repoconfig.Command, vars map[string]string) []string {
	keys := make([]string, 0, len(vars))
	for k := range vars {
		keys = append(keys, k)
	}
	// Longer variable names first so prefix-sharing keys match deterministically
	// in a single pass without ever re-expanding tokens inside inserted values.
	sort.Slice(keys, func(i, j int) bool {
		if len(keys[i]) != len(keys[j]) {
			return len(keys[i]) > len(keys[j])
		}
		return keys[i] < keys[j]
	})
	pairs := make([]string, 0, len(keys)*4)
	for _, k := range keys {
		val := vars[k]
		pairs = append(pairs, "${"+k+"}", val, "$"+k, val)
	}
	repl := strings.NewReplacer(pairs...)
	out := make([]string, len(argv))
	for i, arg := range argv {
		out[i] = repl.Replace(arg)
	}
	return out
}

func writeScrubbedLog(path string, argv []string, stdout, stderr []byte) {
	var buf bytes.Buffer
	buf.WriteString("$ ")
	buf.WriteString(scrubLogText(strings.Join(argv, " ")))
	buf.WriteByte('\n')
	if len(stdout) > 0 {
		buf.WriteString(scrubLogText(string(stdout)))
		if !bytes.HasSuffix(stdout, []byte("\n")) {
			buf.WriteByte('\n')
		}
	}
	if len(stderr) > 0 {
		buf.WriteString("--- stderr ---\n")
		buf.WriteString(scrubLogText(string(stderr)))
		if !bytes.HasSuffix(stderr, []byte("\n")) {
			buf.WriteByte('\n')
		}
	}
	_ = os.WriteFile(path, buf.Bytes(), layout.FileMode)
}

func scrubLogText(s string) string {
	var out strings.Builder
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		if i > 0 {
			out.WriteByte('\n')
		}
		if rules := secretscan.Found(line); len(rules) > 0 {
			out.WriteString("[REDACTED: " + strings.Join(rules, ",") + "]")
		} else {
			out.WriteString(line)
		}
	}
	return out.String()
}
