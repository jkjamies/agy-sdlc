package driver

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
)

const (
	bgStopGrace        = 3 * time.Second
	bgKillGrace        = 3 * time.Second
	httpReadyInterval  = 200 * time.Millisecond
	httpProbeTimeout   = 3 * time.Second
	defaultHTTPTimeout = 2 * time.Minute
	bgExitTailBytes    = 400
)

type procOutput interface {
	Output() (stdout, stderr []byte)
}

type bgProcess struct {
	argv    []string
	logPath string
	proc    RunningProc
	cancel  context.CancelFunc
	done    chan struct{}

	exitMu  sync.Mutex
	exitErr error
	logMu   sync.Mutex
}

func newBGProcess(argv []string, logPath string, proc RunningProc, cancel context.CancelFunc) *bgProcess {
	p := &bgProcess{
		argv:    append([]string(nil), argv...),
		logPath: logPath,
		proc:    proc,
		cancel:  cancel,
		done:    make(chan struct{}),
	}
	if proc == nil {
		close(p.done)
		return p
	}
	go func() {
		err := proc.Wait()
		p.exitMu.Lock()
		p.exitErr = err
		p.exitMu.Unlock()
		p.flushLog()
		close(p.done)
	}()
	return p
}

func (p *bgProcess) flushLog() {
	if p == nil || p.logPath == "" {
		return
	}
	po, ok := p.proc.(procOutput)
	if !ok {
		return
	}
	stdout, stderr := po.Output()
	if len(stdout) == 0 && len(stderr) == 0 {
		return
	}
	p.logMu.Lock()
	defer p.logMu.Unlock()
	writeScrubbedLog(p.logPath, p.argv, stdout, stderr)
}

func (p *bgProcess) outputTail() string {
	if p == nil {
		return ""
	}
	po, ok := p.proc.(procOutput)
	if !ok {
		return ""
	}
	stdout, stderr := po.Output()
	raw := strings.TrimSpace(string(stderr))
	if raw == "" {
		raw = strings.TrimSpace(string(stdout))
	}
	if raw == "" {
		return ""
	}
	raw = scrubLogText(raw)
	raw = strings.ReplaceAll(strings.ReplaceAll(raw, "\r", " "), "\n", " | ")
	if len(raw) > bgExitTailBytes {
		i := len(raw) - bgExitTailBytes
		for i < len(raw) && !utf8.RuneStart(raw[i]) {
			i++
		}
		raw = raw[i:]
	}
	return raw
}

func (p *bgProcess) exitSummary(err error) string {
	cmd := scrubLogText(firstArg(p.argv))
	msg := fmt.Sprintf("%s exited with status 0", cmd)
	if err != nil {
		msg = fmt.Sprintf("%s exited: %s", cmd, scrubLogText(err.Error()))
	}
	if tail := p.outputTail(); tail != "" {
		msg += " (output: " + tail + ")"
	}
	return msg
}

func (p *bgProcess) exited() (bool, error) {
	select {
	case <-p.done:
		p.exitMu.Lock()
		defer p.exitMu.Unlock()
		return true, p.exitErr
	default:
		return false, nil
	}
}

func (p *bgProcess) stop(ctx context.Context) {
	if p == nil {
		return
	}
	if p.proc != nil {
		_ = p.proc.Signal(syscall.SIGTERM)
	}
	timer := time.NewTimer(bgStopGrace)
	defer timer.Stop()
	select {
	case <-p.done:
		if p.proc != nil {
			_ = p.proc.Kill()
		}
	case <-timer.C:
		p.forceKill()
	case <-ctx.Done():
		p.forceKill()
	}
	p.flushLog()
	if p.cancel != nil {
		p.cancel()
	}
}

func (p *bgProcess) forceKill() {
	if p.proc != nil {
		_ = p.proc.Kill()
	}
	if p.cancel != nil {
		p.cancel()
	}
	killTimer := time.NewTimer(bgKillGrace)
	defer killTimer.Stop()
	select {
	case <-p.done:
	case <-killTimer.C:
	}
}

func (s *Session) startsInBackground() bool {
	plat := s.platformOrNil()
	if plat == nil {
		return false
	}
	bg, ok := plat.(BackgroundStartPlatform)
	return ok && bg.StartsInBackground()
}

func (s *Session) stopBackgroundProcs(ctx context.Context) {
	s.mu.Lock()
	procs := s.bgProcs
	s.bgProcs = nil
	s.mu.Unlock()
	if len(procs) == 0 {
		return
	}
	if ctx == nil || ctx.Err() != nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), bgStopGrace*2)
		defer cancel()
	}
	for i := len(procs) - 1; i >= 0; i-- {
		procs[i].stop(ctx)
	}
}

func (s *Session) startTargetBackground(ctx context.Context, verifyDir, checkoutDir string, target TargetConfig) error {
	s.stopBackgroundProcs(ctx)
	if len(target.Start) == 0 {
		return nil
	}
	vars := s.targetVars(target, verifyDir, checkoutDir)
	env := targetEnv(target.Env, vars)

	started := make([]*bgProcess, 0, len(target.Start))
	cleanup := func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), bgStopGrace*2)
		defer cancel()
		for i := len(started) - 1; i >= 0; i-- {
			started[i].stop(stopCtx)
		}
	}

	for i, raw := range target.Start {
		if err := ctx.Err(); err != nil {
			cleanup()
			return fmt.Errorf("target start canceled before command %d: %w", i+1, err)
		}
		if s.isClosed() {
			cleanup()
			return errors.New("session is closed")
		}
		argv := expandArgv(raw, vars)
		runArgv := argv
		if target.Sandbox != nil {
			var err error
			runArgv, err = target.Sandbox(argv)
			if err != nil {
				cleanup()
				return fmt.Errorf("target start command %d (%s): sandbox: %s", i+1, scrubLogText(firstArg(argv)), scrubLogText(err.Error()))
			}
		}
		bgCtx, bgCancel := context.WithCancel(context.WithoutCancel(ctx))
		proc, err := s.cfg.Start(bgCtx, checkoutDir, env, runArgv)
		if err != nil {
			bgCancel()
			if verifyDir != "" {
				logPath := filepath.Join(verifyDir, "logs", fmt.Sprintf("start-%d.log", i+1))
				writeScrubbedLog(logPath, argv, nil, []byte(err.Error()))
			}
			cleanup()
			return fmt.Errorf("target start command %d (%s): %s", i+1, scrubLogText(firstArg(argv)), scrubLogText(err.Error()))
		}
		var logPath string
		if verifyDir != "" {
			logPath = filepath.Join(verifyDir, "logs", fmt.Sprintf("start-%d.log", i+1))
			writeScrubbedLog(logPath, argv, []byte("started in background\n"), nil)
		}
		started = append(started, newBGProcess(argv, logPath, proc, bgCancel))
	}

	if err := ctx.Err(); err != nil {
		cleanup()
		return fmt.Errorf("target start canceled: %w", err)
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		cleanup()
		return errors.New("session is closed")
	}
	s.bgProcs = started
	s.mu.Unlock()
	return nil
}

// FlushBackgroundLogs writes any captured stdout/stderr from running background
// target processes to their start-N.log files before artifact collection or
// failure feedback reads them.
func (s *Session) FlushBackgroundLogs() {
	s.mu.Lock()
	procs := append([]*bgProcess(nil), s.bgProcs...)
	s.mu.Unlock()
	for _, p := range procs {
		p.flushLog()
	}
}

func (s *Session) isClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

func (s *Session) watchBGProcExit(ctx context.Context) (context.Context, func(), func() (bool, string)) {
	s.mu.Lock()
	procs := append([]*bgProcess(nil), s.bgProcs...)
	s.mu.Unlock()
	watchCtx, cancel := context.WithCancel(ctx)
	if len(procs) == 0 {
		return watchCtx, cancel, func() (bool, string) { return false, "" }
	}
	var mu sync.Mutex
	var exited bool
	var detail string
	var wg sync.WaitGroup
	for _, p := range procs {
		wg.Add(1)
		go func(proc *bgProcess) {
			defer wg.Done()
			select {
			case <-proc.done:
				_, err := proc.exited()
				msg := proc.exitSummary(err)
				mu.Lock()
				if !exited {
					exited = true
					detail = msg
				}
				mu.Unlock()
				cancel()
			case <-watchCtx.Done():
			}
		}(p)
	}
	stop := func() {
		cancel()
		wg.Wait()
	}
	status := func() (bool, string) {
		mu.Lock()
		got, d := exited, detail
		mu.Unlock()
		if got {
			return true, d
		}
		return s.anyBGProcExited()
	}
	return watchCtx, stop, status
}

func (s *Session) waitTargetReady(ctx context.Context, verifyDir, checkoutDir string, target TargetConfig) error {
	watchCtx, stopWatch, bgExited := s.watchBGProcExit(ctx)
	defer stopWatch()

	if len(target.ReadyCheck) > 0 {
		if err := s.runTargetStage(watchCtx, verifyDir, checkoutDir, target, "ready", target.ReadyCheck); err != nil {
			if exited, detail := bgExited(); exited {
				s.stopBackgroundProcs(context.Background())
				return fmt.Errorf("target server exited before becoming ready: %s", detail)
			}
			s.stopBackgroundProcs(context.Background())
			return err
		}
		if exited, detail := s.anyBGProcExited(); exited {
			s.stopBackgroundProcs(context.Background())
			return fmt.Errorf("target server exited before becoming ready: %s", detail)
		}
		if s.isClosed() {
			s.stopBackgroundProcs(context.Background())
			return errors.New("session is closed")
		}
		return nil
	}
	targetURL := resolvedTargetURL(s.device, target.URL)
	if targetURL == "" {
		return nil
	}
	timeout := target.Timeout
	if timeout <= 0 {
		timeout = defaultHTTPTimeout
	}
	if err := s.waitHTTPReady(watchCtx, verifyDir, targetURL, timeout, bgExited); err != nil {
		s.stopBackgroundProcs(context.Background())
		return err
	}
	if s.isClosed() {
		s.stopBackgroundProcs(context.Background())
		return errors.New("session is closed")
	}
	return nil
}

func (s *Session) waitHTTPReady(ctx context.Context, verifyDir, targetURL string, timeout time.Duration, bgExited func() (bool, string)) error {
	client := s.cfg.HTTPClient
	if client == nil {
		tr := &http.Transport{Proxy: nil}
		defer tr.CloseIdleConnections()
		client = &http.Client{
			Timeout:   httpProbeTimeout,
			Transport: tr,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}

	probeCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var lastErr string
	attempts := 0
	for {
		if exited, detail := s.anyBGProcExited(); exited {
			writeReadyProbeLog(verifyDir, targetURL, attempts, detail)
			return fmt.Errorf("target server exited before becoming ready: %s", detail)
		}

		attempts++
		req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, targetURL, nil)
		if err != nil {
			return fmt.Errorf("build readiness probe request: %w", err)
		}
		resp, err := client.Do(req)
		if err == nil {
			status := resp.StatusCode
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			_ = resp.Body.Close()
			// Any non-gateway-error HTTP response proves the target HTTP server
			// is listening and accepting traffic (including HTTP 500 pages when
			// reproducing a server-side rendering bug on base_branch).
			if status >= 100 && status != http.StatusBadGateway && status != http.StatusServiceUnavailable && status != http.StatusGatewayTimeout {
				if exited, detail := s.anyBGProcExited(); exited {
					writeReadyProbeLog(verifyDir, targetURL, attempts, detail)
					return fmt.Errorf("target server exited before becoming ready: %s", detail)
				}
				if perr := probeCtx.Err(); perr != nil {
					writeReadyProbeLog(verifyDir, targetURL, attempts, "canceled: "+perr.Error())
					return fmt.Errorf("target readiness probe for %s canceled: %w", scrubLogText(targetURL), perr)
				}
				writeReadyProbeLog(verifyDir, targetURL, attempts, fmt.Sprintf("ready (HTTP %d)", status))
				return nil
			}
			lastErr = fmt.Sprintf("HTTP %d", status)
		} else {
			if exited, detail := bgExited(); exited {
				writeReadyProbeLog(verifyDir, targetURL, attempts, detail)
				return fmt.Errorf("target server exited before becoming ready: %s", detail)
			}
			lastErr = err.Error()
		}

		if err := s.sleep(probeCtx, httpReadyInterval); err != nil {
			if exited, detail := bgExited(); exited {
				writeReadyProbeLog(verifyDir, targetURL, attempts, detail)
				return fmt.Errorf("target server exited before becoming ready: %s", detail)
			}
			detail := lastErr
			if detail == "" {
				detail = err.Error()
			}
			writeReadyProbeLog(verifyDir, targetURL, attempts, "timed out: "+detail)
			return fmt.Errorf("target readiness probe for %s timed out (%s): %w", scrubLogText(targetURL), scrubLogText(detail), err)
		}
	}
}

func (s *Session) anyBGProcExited() (bool, string) {
	s.mu.Lock()
	procs := append([]*bgProcess(nil), s.bgProcs...)
	s.mu.Unlock()
	for _, p := range procs {
		if done, err := p.exited(); done {
			return true, p.exitSummary(err)
		}
	}
	return false, ""
}

func (s *Session) sleep(ctx context.Context, d time.Duration) error {
	if s.cfg.Sleep != nil {
		return s.cfg.Sleep(ctx, d)
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func writeReadyProbeLog(verifyDir, targetURL string, attempts int, outcome string) {
	if verifyDir == "" {
		return
	}
	logPath := filepath.Join(verifyDir, "logs", "ready-http.log")
	line := fmt.Sprintf("GET %s (%d attempt(s)): %s\n", scrubLogText(targetURL), attempts, scrubLogText(outcome))
	_ = os.WriteFile(logPath, []byte(line), layout.FileMode)
}

func firstArg(argv []string) string {
	if len(argv) == 0 {
		return ""
	}
	return argv[0]
}

// targetVars builds the template variable map for argv and environment
// expansion without invoking a shell.
func (s *Session) targetVars(target TargetConfig, verifyDir, checkoutDir string) map[string]string {
	resolvedURL := resolvedTargetURL(s.device, target.URL)
	viewport := strings.TrimSpace(target.Viewport)
	if viewport == "" {
		viewport = strings.TrimSpace(s.cfg.Viewport)
	}
	return map[string]string{
		"AGY_DEVICE_ID":   s.device.ID,
		"AGY_APP_ID":      target.AppID,
		"AGY_TARGET_URL":  resolvedURL,
		"AGY_TARGET_PORT": extractURLPort(resolvedURL),
		"AGY_VIEWPORT":    viewport,
		"AGY_PLATFORM":    s.device.Platform,
		"AGY_VERIFY_DIR":  verifyDir,
		"AGY_CHECKOUT":    checkoutDir,
	}
}
