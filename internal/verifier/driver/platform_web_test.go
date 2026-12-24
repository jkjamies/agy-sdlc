package driver

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
)

type fakeBGProc struct {
	mu      sync.Mutex
	signals []os.Signal
	killed  bool
	waitCh  chan error
	once    sync.Once
}

func newFakeBGProc() *fakeBGProc {
	return &fakeBGProc{waitCh: make(chan error, 1)}
}

func (f *fakeBGProc) finish(err error) {
	f.once.Do(func() {
		f.waitCh <- err
	})
}

func (f *fakeBGProc) Signal(sig os.Signal) error {
	f.mu.Lock()
	f.signals = append(f.signals, sig)
	f.mu.Unlock()
	f.finish(nil)
	return nil
}

func (f *fakeBGProc) Wait() error {
	return <-f.waitCh
}

func (f *fakeBGProc) Kill() error {
	f.mu.Lock()
	f.killed = true
	f.mu.Unlock()
	f.finish(errors.New("killed"))
	return nil
}

func TestLookupWebPlatformAndAcquire(t *testing.T) {
	t.Parallel()
	plat, ok := LookupPlatform(uiverify.PlatformWeb)
	if !ok {
		t.Fatal("LookupPlatform(web) = false")
	}
	if plat.Name() != uiverify.PlatformWeb || plat.NeedsDeviceLock() {
		t.Fatalf("webPlatform Name=%q NeedsDeviceLock=%v", plat.Name(), plat.NeedsDeviceLock())
	}
	bg, ok := plat.(BackgroundStartPlatform)
	if !ok || !bg.StartsInBackground() {
		t.Fatal("webPlatform must implement BackgroundStartPlatform")
	}

	// Ephemeral port resolution for $AGY_TARGET_PORT and :0.
	for _, rawURL := range []string{
		"http://127.0.0.1:$AGY_TARGET_PORT",
		"http://127.0.0.1:${AGY_TARGET_PORT}/app",
		"http://[::1]:${AGY_TARGET_PORT}/app",
		"http://127.0.0.1:0/login",
		"http://localhost:0",
	} {
		sess, err := OpenSession(t.Context(), SessionConfig{
			Provider:       uiverify.ProviderPlaywright,
			Platform:       uiverify.PlatformWeb,
			URL:            rawURL,
			AllowedOrigins: []string{"http://127.0.0.1:4000"},
			Viewport:       "1440x900",
		})
		if err != nil {
			t.Fatalf("OpenSession(%q) = %v", rawURL, err)
		}
		dev := sess.Device()
		if dev.Platform != uiverify.PlatformWeb || dev.ID == "" || strings.Contains(dev.ID, "$AGY_TARGET_PORT") || strings.Contains(dev.ID, ":0") {
			t.Fatalf("resolved DeviceInfo for %q = %+v", rawURL, dev)
		}
		u, err := url.Parse(dev.ID)
		if err != nil || u.Port() == "" || u.Port() == "0" {
			t.Fatalf("expected non-zero resolved port for %q, got %q (err=%v)", rawURL, dev.ID, err)
		}
		if err := sess.CaptureScreenshot(t.Context(), t.TempDir(), "before.png"); !errors.Is(err, ErrUnsupported) {
			t.Fatalf("web CaptureScreenshot = %v, want ErrUnsupported", err)
		}
		if err := sess.StartRecording(t.Context(), t.TempDir()); !errors.Is(err, ErrUnsupported) {
			t.Fatalf("web StartRecording = %v, want ErrUnsupported", err)
		}
		if err := sess.WarmupDriver(t.Context()); err != nil {
			t.Fatalf("web WarmupDriver = %v", err)
		}
		if err := sess.Close(t.Context()); err != nil {
			t.Fatalf("web Close = %v", err)
		}
	}
}

func TestWebPlatformAcquireRejectsUnsafeConfig(t *testing.T) {
	t.Parallel()
	cases := []SessionConfig{
		{Provider: uiverify.ProviderPlaywright, Platform: uiverify.PlatformWeb, URL: ""},
		{Provider: uiverify.ProviderPlaywright, Platform: uiverify.PlatformWeb, URL: "http://169.254.169.254/latest/meta-data"},
		{Provider: uiverify.ProviderPlaywright, Platform: uiverify.PlatformWeb, URL: "http://metadata.google.internal"},
		{Provider: uiverify.ProviderPlaywright, Platform: uiverify.PlatformWeb, URL: "https://example.com:0"},
		{Provider: uiverify.ProviderPlaywright, Platform: uiverify.PlatformWeb, URL: "https://example.com:$AGY_TARGET_PORT"},
		{Provider: uiverify.ProviderPlaywright, Platform: uiverify.PlatformWeb, URL: "http://127.0.0.1:${AGY_TARGET_PORT}1/login"},
		{Provider: uiverify.ProviderPlaywright, Platform: uiverify.PlatformWeb, URL: "http://127.0.0.1:3000/$AGY_TARGET_PORT"},
		{Provider: uiverify.ProviderPlaywright, Platform: uiverify.PlatformWeb, URL: "http://[::1]$AGY_TARGET_PORT/app"},
		{Provider: uiverify.ProviderPlaywright, Platform: uiverify.PlatformWeb, URL: "127.0.0.1:$AGY_TARGET_PORT"},
		{Provider: uiverify.ProviderPlaywright, Platform: uiverify.PlatformWeb, URL: "http://127.0.0.1:3000", AllowedOrigins: []string{"http://169.254.169.254"}},
		{Provider: uiverify.ProviderPlaywright, Platform: uiverify.PlatformWeb, URL: "http://127.0.0.1:3000", Viewport: "100x100"},
		{Provider: uiverify.ProviderMaestro, Platform: uiverify.PlatformWeb, URL: "http://127.0.0.1:3000"},
	}
	for _, cfg := range cases {
		if _, err := OpenSession(t.Context(), cfg); err == nil {
			t.Errorf("OpenSession(%+v) = nil, want error", cfg)
		}
	}
	const secretVal = "custom-web-secret-value"
	for _, cfg := range []SessionConfig{
		{Provider: uiverify.ProviderPlaywright, Platform: uiverify.PlatformWeb, URL: "http://127.0.0.1:3000", Viewport: secretVal},
		{Provider: uiverify.ProviderPlaywright, Platform: uiverify.PlatformWeb, URL: "http://[::1/" + secretVal},
		{Provider: uiverify.ProviderPlaywright, Platform: uiverify.PlatformWeb, URL: "https://" + secretVal + ".example:0"},
	} {
		_, err := OpenSession(t.Context(), cfg)
		if err == nil {
			t.Error("expected OpenSession error for redacted secret fixture")
		} else if strings.Contains(err.Error(), secretVal) {
			t.Error("OpenSession error leaked rejected input value")
		}
	}
}

func TestWebPrepareTargetBackgroundServerAndHTTPReadiness(t *testing.T) {
	t.Parallel()

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := hits.Add(1)
		if n == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ready"))
	}))
	defer srv.Close()

	var buildArgv, startArgv, teardownArgv []string
	var startedProcs []*fakeBGProc

	sess, err := OpenSession(t.Context(), SessionConfig{
		Provider: uiverify.ProviderPlaywright,
		Platform: uiverify.PlatformWeb,
		URL:      srv.URL,
		Viewport: "1280x800",
		Exec: func(_ context.Context, _ string, _ []string, argv []string) ([]byte, []byte, error) {
			switch argv[0] {
			case "npm":
				buildArgv = append([]string(nil), argv...)
			case "cleanup":
				teardownArgv = append([]string(nil), argv...)
			}
			return []byte("ok\n"), nil, nil
		},
		Start: func(_ context.Context, _ string, _ []string, argv []string) (RunningProc, error) {
			startArgv = append([]string(nil), argv...)
			p := newFakeBGProc()
			startedProcs = append(startedProcs, p)
			return p, nil
		},
		Sleep: func(_ context.Context, _ time.Duration) error { return nil },
	})
	if err != nil {
		t.Fatalf("OpenSession = %v", err)
	}

	verifyDir := t.TempDir()
	checkoutDir := t.TempDir()
	target := TargetConfig{
		URL:      srv.URL,
		Build:    []repoconfig.Command{{"npm", "run", "build", "--", "$AGY_TARGET_PORT"}},
		Start:    []repoconfig.Command{{"next", "start", "-p", "$AGY_TARGET_PORT", "--url", "$AGY_TARGET_URL", "--vp", "$AGY_VIEWPORT"}},
		Teardown: []repoconfig.Command{{"cleanup", "$AGY_TARGET_PORT"}},
		Timeout:  5 * time.Second,
	}

	if err := sess.PrepareTarget(t.Context(), verifyDir, checkoutDir, target); err != nil {
		t.Fatalf("PrepareTarget #1 = %v", err)
	}
	u, _ := url.Parse(srv.URL)
	if len(buildArgv) == 0 || buildArgv[len(buildArgv)-1] != u.Port() {
		t.Fatalf("buildArgv = %q, want port %q", buildArgv, u.Port())
	}
	if len(startArgv) == 0 || startArgv[3] != u.Port() || startArgv[5] != srv.URL || startArgv[7] != "1280x800" {
		t.Fatalf("startArgv = %q", startArgv)
	}
	if hits.Load() < 2 {
		t.Fatalf("expected HTTP readiness probe retry after 503, hits=%d", hits.Load())
	}
	if _, err := os.Stat(filepath.Join(verifyDir, "logs", "start-1.log")); err != nil {
		t.Fatalf("start-1.log missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(verifyDir, "logs", "ready-http.log")); err != nil {
		t.Fatalf("ready-http.log missing: %v", err)
	}

	// Re-preparing stops the previous background proc before starting a new one.
	if err := sess.PrepareTarget(t.Context(), verifyDir, checkoutDir, target); err != nil {
		t.Fatalf("PrepareTarget #2 = %v", err)
	}
	if len(startedProcs) != 2 {
		t.Fatalf("startedProcs = %d, want 2", len(startedProcs))
	}
	if len(startedProcs[0].signals) == 0 {
		t.Fatal("expected first background proc to be signaled on re-prepare")
	}

	// Closing session stops the active background proc and runs teardown.
	if err := sess.Close(t.Context()); err != nil {
		t.Fatalf("Close = %v", err)
	}
	if len(startedProcs[1].signals) == 0 {
		t.Fatal("expected active background proc to be signaled on Close")
	}
	if len(teardownArgv) != 2 || teardownArgv[1] != u.Port() {
		t.Fatalf("teardownArgv = %q, want [cleanup %s]", teardownArgv, u.Port())
	}
}

func TestWebPrepareTargetEarlyExitAndReadinessTimeout(t *testing.T) {
	t.Parallel()

	// 1. Background server exits immediately before readiness -> fails fast.
	earlyProc := newFakeBGProc()
	earlyProc.finish(errors.New("port already in use"))

	sess, err := OpenSession(t.Context(), SessionConfig{
		Provider: uiverify.ProviderPlaywright,
		Platform: uiverify.PlatformWeb,
		URL:      "http://127.0.0.1:0",
		Start: func(_ context.Context, _ string, _ []string, _ []string) (RunningProc, error) {
			return earlyProc, nil
		},
		Sleep: func(_ context.Context, _ time.Duration) error { return nil },
	})
	if err != nil {
		t.Fatalf("OpenSession = %v", err)
	}
	defer sess.Close(t.Context())

	err = sess.PrepareTarget(t.Context(), t.TempDir(), t.TempDir(), TargetConfig{
		Start:   []repoconfig.Command{{"node", "server.js"}},
		Timeout: 2 * time.Second,
	})
	if err == nil || !strings.Contains(err.Error(), "exited before becoming ready") {
		t.Fatalf("PrepareTarget early exit = %v, want exited before becoming ready", err)
	}

	// 2. Explicit ReadyCheck failure stops background proc cleanly.
	bgProc := newFakeBGProc()
	sess2, err := OpenSession(t.Context(), SessionConfig{
		Provider: uiverify.ProviderPlaywright,
		Platform: uiverify.PlatformWeb,
		URL:      "http://127.0.0.1:0",
		Exec: func(_ context.Context, _ string, _ []string, _ []string) ([]byte, []byte, error) {
			return nil, []byte("not ready"), errors.New("exit 1")
		},
		Start: func(_ context.Context, _ string, _ []string, _ []string) (RunningProc, error) {
			return bgProc, nil
		},
	})
	if err != nil {
		t.Fatalf("OpenSession #2 = %v", err)
	}
	defer sess2.Close(t.Context())

	err = sess2.PrepareTarget(t.Context(), t.TempDir(), t.TempDir(), TargetConfig{
		Start:      []repoconfig.Command{{"node", "server.js"}},
		ReadyCheck: []repoconfig.Command{{"curl", "-sf", "$AGY_TARGET_URL"}},
		Timeout:    2 * time.Second,
	})
	if err == nil {
		t.Fatal("expected ReadyCheck failure")
	}
	if len(bgProc.signals) == 0 {
		t.Fatal("expected background proc stopped when ReadyCheck fails")
	}

	// 3. HTTP readiness timeout stops background proc cleanly.
	bgProc3 := newFakeBGProc()
	sess3, err := OpenSession(t.Context(), SessionConfig{
		Provider: uiverify.ProviderPlaywright,
		Platform: uiverify.PlatformWeb,
		URL:      "http://127.0.0.1:0",
		Start: func(_ context.Context, _ string, _ []string, _ []string) (RunningProc, error) {
			return bgProc3, nil
		},
		HTTPClient: &http.Client{
			Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				return nil, errors.New("connection refused")
			}),
		},
		Sleep: func(ctx context.Context, _ time.Duration) error {
			<-ctx.Done()
			return ctx.Err()
		},
	})
	if err != nil {
		t.Fatalf("OpenSession #3 = %v", err)
	}
	defer sess3.Close(t.Context())

	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	err = sess3.PrepareTarget(ctx, t.TempDir(), t.TempDir(), TargetConfig{
		Start:   []repoconfig.Command{{"node", "server.js"}},
		Timeout: 50 * time.Millisecond,
	})
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("PrepareTarget timeout = %v, want timed out", err)
	}
	if len(bgProc3.signals) == 0 {
		t.Fatal("expected background proc stopped on HTTP readiness timeout")
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type stubbornBGProc struct {
	waitCh chan error
	killed atomic.Bool
	once   sync.Once
}

func (p *stubbornBGProc) Signal(os.Signal) error { return nil } // ignores SIGTERM
func (p *stubbornBGProc) Wait() error            { return <-p.waitCh }
func (p *stubbornBGProc) Kill() error {
	p.killed.Store(true)
	p.once.Do(func() { p.waitCh <- errors.New("killed") })
	return nil
}

func TestWebServerEdgeCasesAndHelpers(t *testing.T) {
	t.Parallel()

	// Shutdown is a clean no-op; helper functions cover http/https/empty/invalid URLs.
	if err := (webPlatform{}).Shutdown(t.Context(), SessionConfig{}, DeviceInfo{}, nil); err != nil {
		t.Fatalf("webPlatform.Shutdown = %v", err)
	}
	if extractURLPort("http://example.test") != "80" || extractURLPort("https://example.test") != "443" || extractURLPort("://bad") != "" || extractURLPort("ftp://example.test") != "" {
		t.Fatalf("unexpected extractURLPort results")
	}
	if firstArg(nil) != "" {
		t.Fatalf("firstArg(nil) = %q", firstArg(nil))
	}
	if (*Session)(nil).startsInBackground() {
		t.Fatal("nil session should not start in background")
	}

	// Stubborn process ignoring SIGTERM is forcefully killed when stop ctx is canceled.
	stubborn := &stubbornBGProc{waitCh: make(chan error, 1)}
	var cancelCalled atomic.Bool
	bp := newBGProcess([]string{"node", "srv.js"}, "", stubborn, func() { cancelCalled.Store(true) })
	canceledCtx, cancel := context.WithCancel(t.Context())
	cancel()
	bp.stop(canceledCtx)
	if !stubborn.killed.Load() || !cancelCalled.Load() {
		t.Fatalf("expected stubborn proc killed (%v) and cancel called (%v)", stubborn.killed.Load(), cancelCalled.Load())
	}
	var nilBP *bgProcess
	nilBP.stop(t.Context())

	// Second target.Start failure cleans up the already-started first process.
	firstProc := newFakeBGProc()
	startIdx := 0
	sess, err := OpenSession(t.Context(), SessionConfig{
		Provider: uiverify.ProviderPlaywright,
		Platform: uiverify.PlatformWeb,
		URL:      "http://127.0.0.1:0",
		Start: func(_ context.Context, _ string, _ []string, _ []string) (RunningProc, error) {
			startIdx++
			if startIdx == 1 {
				return firstProc, nil
			}
			return nil, errors.New("spawn failed")
		},
	})
	if err != nil {
		t.Fatalf("OpenSession = %v", err)
	}
	err = sess.PrepareTarget(t.Context(), t.TempDir(), t.TempDir(), TargetConfig{
		Start: []repoconfig.Command{{"node", "a.js"}, {"node", "b.js"}},
	})
	if err == nil || !strings.Contains(err.Error(), "spawn failed") {
		t.Fatalf("PrepareTarget second start failure = %v", err)
	}
	if len(firstProc.signals) == 0 {
		t.Fatal("expected first started proc cleaned up on second start failure")
	}

	// Clean exit-0 background server before readiness reports status 0 clearly.
	zeroProc := newFakeBGProc()
	zeroProc.finish(nil)
	sess2, err := OpenSession(t.Context(), SessionConfig{
		Provider: uiverify.ProviderPlaywright,
		Platform: uiverify.PlatformWeb,
		URL:      "http://127.0.0.1:0",
		Start: func(_ context.Context, _ string, _ []string, _ []string) (RunningProc, error) {
			return zeroProc, nil
		},
	})
	if err != nil {
		t.Fatalf("OpenSession #2 = %v", err)
	}
	err = sess2.PrepareTarget(t.Context(), t.TempDir(), t.TempDir(), TargetConfig{
		Start: []repoconfig.Command{{"node", "quick.js"}},
	})
	if err == nil || !strings.Contains(err.Error(), "exited with status 0") {
		t.Fatalf("PrepareTarget exit-0 = %v", err)
	}

	// Default sleep helper honors both short timer and canceled ctx.
	if err := sess.sleep(t.Context(), time.Millisecond); err != nil {
		t.Fatalf("sleep(1ms) = %v", err)
	}
	if err := sess.sleep(canceledCtx, time.Second); !errors.Is(err, context.Canceled) {
		t.Fatalf("sleep(canceled) = %v, want Canceled", err)
	}

	// Empty Start with ReadyCheck succeeds; PrepareTarget build error stops before start.
	sess3, err := OpenSession(t.Context(), SessionConfig{
		Provider: uiverify.ProviderPlaywright,
		Platform: uiverify.PlatformWeb,
		URL:      "http://127.0.0.1:0",
		Exec: func(_ context.Context, _ string, _ []string, argv []string) ([]byte, []byte, error) {
			if argv[0] == "failbuild" {
				return nil, nil, errors.New("build err")
			}
			return nil, nil, nil
		},
	})
	if err != nil {
		t.Fatalf("OpenSession #3 = %v", err)
	}
	err = sess3.PrepareTarget(t.Context(), t.TempDir(), t.TempDir(), TargetConfig{
		Build: []repoconfig.Command{{"failbuild"}},
	})
	if err == nil {
		t.Fatal("expected build failure")
	}
	err = sess3.PrepareTarget(t.Context(), t.TempDir(), t.TempDir(), TargetConfig{
		ReadyCheck: []repoconfig.Command{{"ok"}},
	})
	if err != nil {
		t.Fatalf("PrepareTarget empty Start + ReadyCheck = %v", err)
	}
	_ = sess.Close(t.Context())
	_ = sess2.Close(t.Context())
	_ = sess3.Close(t.Context())

	// Canceled PrepareTarget stops before launching subsequent Start commands and cleans up earlier ones.
	cancelCtx, cancelFn := context.WithCancel(t.Context())
	cancelFirst := newFakeBGProc()
	launchCount := 0
	sess4, err := OpenSession(t.Context(), SessionConfig{
		Provider: uiverify.ProviderPlaywright,
		Platform: uiverify.PlatformWeb,
		URL:      "http://127.0.0.1:0",
		Start: func(_ context.Context, _ string, _ []string, _ []string) (RunningProc, error) {
			launchCount++
			cancelFn()
			return cancelFirst, nil
		},
	})
	if err != nil {
		t.Fatalf("OpenSession #4 = %v", err)
	}
	err = sess4.PrepareTarget(cancelCtx, t.TempDir(), t.TempDir(), TargetConfig{
		Start: []repoconfig.Command{{"node", "a.js"}, {"node", "b.js"}},
	})
	if !errors.Is(err, context.Canceled) || launchCount != 1 || len(cancelFirst.signals) == 0 {
		t.Fatalf("canceled start: err=%v launchCount=%d signals=%d", err, launchCount, len(cancelFirst.signals))
	}
	_ = sess4.Close(t.Context())

	// Background process exiting while ReadyCheck succeeds still fails readiness and scrubs credentials.
	secretTok := "ghp_" + strings.Repeat("z", 36)
	dyingProc := newFakeBGProc()
	var sess5 *Session
	sess5, err = OpenSession(t.Context(), SessionConfig{
		Provider: uiverify.ProviderPlaywright,
		Platform: uiverify.PlatformWeb,
		URL:      "http://127.0.0.1:0",
		Start: func(_ context.Context, _ string, _ []string, _ []string) (RunningProc, error) {
			return dyingProc, nil
		},
		Exec: func(_ context.Context, _ string, _ []string, _ []string) ([]byte, []byte, error) {
			dyingProc.finish(errors.New("boom " + secretTok))
			sess5.mu.Lock()
			done := sess5.bgProcs[0].done
			sess5.mu.Unlock()
			<-done
			return []byte("ok"), nil, nil
		},
	})
	if err != nil {
		t.Fatalf("OpenSession #5 = %v", err)
	}
	err = sess5.PrepareTarget(t.Context(), t.TempDir(), t.TempDir(), TargetConfig{
		Start:      []repoconfig.Command{{"node", "srv.js"}},
		ReadyCheck: []repoconfig.Command{{"true"}},
	})
	if err == nil || !strings.Contains(err.Error(), "exited before becoming ready") {
		t.Fatalf("readycheck early-exit fixture: missing expected error text (errNil=%t)", err == nil)
	}
	if strings.Contains(err.Error(), secretTok) {
		t.Fatal("readycheck early-exit fixture: error leaked credential fixture")
	}
	_ = sess5.Close(t.Context())

	// Background process exiting while ReadyCheck is blocked cancels ReadyCheck immediately.
	crashProc := newFakeBGProc()
	sess6, err := OpenSession(t.Context(), SessionConfig{
		Provider: uiverify.ProviderPlaywright,
		Platform: uiverify.PlatformWeb,
		URL:      "http://127.0.0.1:0",
		Start: func(_ context.Context, _ string, _ []string, _ []string) (RunningProc, error) {
			return crashProc, nil
		},
		Exec: func(ctx context.Context, _ string, _ []string, _ []string) ([]byte, []byte, error) {
			crashProc.finish(errors.New("crashed mid-ready"))
			<-ctx.Done()
			return nil, nil, ctx.Err()
		},
	})
	if err != nil {
		t.Fatalf("OpenSession #6 = %v", err)
	}
	err = sess6.PrepareTarget(t.Context(), t.TempDir(), t.TempDir(), TargetConfig{
		Start:      []repoconfig.Command{{"node", "srv.js"}},
		ReadyCheck: []repoconfig.Command{{"wait"}},
	})
	if err == nil || !strings.Contains(err.Error(), "exited before becoming ready") {
		t.Fatalf("expected early exit during blocked ReadyCheck, got %v", err)
	}
	_ = sess6.Close(t.Context())

	// Session closed during Build aborts before Install/Start; HTTP probe also aborts on mid-probe exit.
	var sess7 *Session
	installRan := false
	sess7, err = OpenSession(t.Context(), SessionConfig{
		Provider: uiverify.ProviderPlaywright,
		Platform: uiverify.PlatformWeb,
		URL:      "http://127.0.0.1:0",
		Exec: func(_ context.Context, _ string, _ []string, argv []string) ([]byte, []byte, error) {
			if argv[0] == "build-then-close" {
				_ = sess7.Close(t.Context())
				return nil, nil, nil
			}
			installRan = true
			return nil, nil, nil
		},
	})
	if err != nil {
		t.Fatalf("OpenSession #7 = %v", err)
	}
	err = sess7.PrepareTarget(t.Context(), t.TempDir(), t.TempDir(), TargetConfig{
		Build:   []repoconfig.Command{{"build-then-close"}},
		Install: []repoconfig.Command{{"install-should-not-run"}},
	})
	if err == nil || installRan {
		t.Fatalf("expected closed-mid-build error without running install: err=%v installRan=%t", err, installRan)
	}

	midHTTPProc := newFakeBGProc()
	sess8, err := OpenSession(t.Context(), SessionConfig{
		Provider: uiverify.ProviderPlaywright,
		Platform: uiverify.PlatformWeb,
		URL:      "http://127.0.0.1:0",
		Start: func(_ context.Context, _ string, _ []string, _ []string) (RunningProc, error) {
			return midHTTPProc, nil
		},
		HTTPClient: &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				midHTTPProc.finish(errors.New("crashed mid-http"))
				<-req.Context().Done()
				return nil, req.Context().Err()
			}),
		},
	})
	if err != nil {
		t.Fatalf("OpenSession #8 = %v", err)
	}
	err = sess8.PrepareTarget(t.Context(), t.TempDir(), t.TempDir(), TargetConfig{
		Start:   []repoconfig.Command{{"node", "srv.js"}},
		Timeout: 2 * time.Second,
	})
	if err == nil || !strings.Contains(err.Error(), "exited before becoming ready") {
		t.Fatalf("expected early exit during HTTP probe, got %v", err)
	}
	if err := sess8.PrepareTarget(canceledCtx, t.TempDir(), t.TempDir(), TargetConfig{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("PrepareTarget(pre-canceled) = %v, want Canceled", err)
	}
	_ = sess8.Close(t.Context())

	// Session closed after Start #1 prevents Start #2 from launching and cleans up Start #1.
	var sess9 *Session
	closeFirst := newFakeBGProc()
	closeStarts := 0
	sess9, err = OpenSession(t.Context(), SessionConfig{
		Provider: uiverify.ProviderPlaywright,
		Platform: uiverify.PlatformWeb,
		URL:      "http://127.0.0.1:0",
		Start: func(_ context.Context, _ string, _ []string, _ []string) (RunningProc, error) {
			closeStarts++
			_ = sess9.Close(t.Context())
			return closeFirst, nil
		},
	})
	if err != nil {
		t.Fatalf("OpenSession #9 = %v", err)
	}
	err = sess9.PrepareTarget(t.Context(), t.TempDir(), t.TempDir(), TargetConfig{
		Start: []repoconfig.Command{{"node", "a.js"}, {"node", "b.js"}},
	})
	if err == nil || closeStarts != 1 || len(closeFirst.signals) == 0 {
		t.Fatalf("close-mid-start: err=%v starts=%d signals=%d", err, closeStarts, len(closeFirst.signals))
	}
}

type outputBGProc struct {
	*fakeBGProc
	stdout, stderr []byte
}

func (p *outputBGProc) Output() ([]byte, []byte) { return p.stdout, p.stderr }

func TestScrubLogTextMultilinePEMAndRuneSafeTail(t *testing.T) {
	t.Parallel()
	pem := "boot\n-----BEGIN RSA PRIVATE KEY-----\nSECRETBODYLINE\n-----END RSA PRIVATE KEY-----\ndone\n"
	got := scrubLogText(pem)
	if strings.Contains(got, "SECRETBODYLINE") || strings.Contains(got, "PRIVATE KEY") || !strings.Contains(got, "[REDACTED: private key]") {
		t.Fatalf("scrubLogText leaked multiline PEM: %q", got)
	}
	if !strings.Contains(got, "boot\n") || !strings.Contains(got, "\ndone\n") {
		t.Fatalf("scrubLogText (multiline-pem fixture) dropped surrounding lines (hasBoot=%v hasDone=%v)",
			strings.Contains(got, "boot\n"), strings.Contains(got, "\ndone\n"))
	}
	if clean := scrubLogText("ready on port 3000\n"); clean != "ready on port 3000\n" {
		t.Fatalf("scrubLogText altered clean text: %q", clean)
	}
	proc := &outputBGProc{
		fakeBGProc: newFakeBGProc(),
		stderr:     []byte("boot\nMIIEowIBAAKCAQEA" + strings.Repeat("A", 16) + "\n" + strings.Repeat("B", 24) + "\n"),
	}
	bp := newBGProcess([]string{"node", "srv.js"}, "", proc, nil)
	if tail := bp.outputTail(); strings.Contains(tail, strings.Repeat("B", 24)) || !strings.Contains(tail, "[REDACTED: private key]") {
		t.Fatalf("outputTail leaked bare multi-line key: %q", tail)
	}
}

func TestTargetConfigSandboxWrapsAllStagesAndFailsClosed(t *testing.T) {
	t.Parallel()
	var execArgvs [][]string
	var startArgvs [][]string
	bgProc := newFakeBGProc()
	sess, err := OpenSession(t.Context(), SessionConfig{
		Provider: uiverify.ProviderPlaywright,
		Platform: uiverify.PlatformWeb,
		URL:      "http://127.0.0.1:0",
		Exec: func(_ context.Context, _ string, _ []string, argv []string) ([]byte, []byte, error) {
			execArgvs = append(execArgvs, append([]string(nil), argv...))
			return []byte("ok\n"), nil, nil
		},
		Start: func(_ context.Context, _ string, _ []string, argv []string) (RunningProc, error) {
			startArgvs = append(startArgvs, append([]string(nil), argv...))
			return bgProc, nil
		},
	})
	if err != nil {
		t.Fatalf("OpenSession = %v", err)
	}
	wrap := func(argv []string) ([]string, error) {
		return append([]string{"sandbox-exec", "-p", "profile", "--"}, argv...), nil
	}
	target := TargetConfig{
		Build:      []repoconfig.Command{{"npm", "run", "build"}},
		Install:    []repoconfig.Command{{"npm", "ci"}},
		Start:      []repoconfig.Command{{"node", "server.js"}},
		ReadyCheck: []repoconfig.Command{{"curl", "-sf", "$AGY_TARGET_URL"}},
		Teardown:   []repoconfig.Command{{"rm", "-f", "tmp.pid"}},
		Sandbox:    wrap,
	}
	vdir := t.TempDir()
	if err := sess.PrepareTarget(t.Context(), vdir, t.TempDir(), target); err != nil {
		t.Fatalf("PrepareTarget(sandboxed) = %v", err)
	}
	if err := sess.Close(t.Context()); err != nil {
		t.Fatalf("Close = %v", err)
	}
	if len(execArgvs) != 4 || len(startArgvs) != 1 {
		t.Fatalf("execArgvs=%v startArgvs=%v; want 4 exec + 1 start", execArgvs, startArgvs)
	}
	for _, argv := range append(execArgvs, startArgvs...) {
		if len(argv) < 5 || argv[0] != "sandbox-exec" {
			t.Fatalf("target command was not wrapped by Sandbox: %v", argv)
		}
	}

	// Fail closed when Sandbox returns an error: never invoke Exec or Start.
	called := false
	sessFail, err := OpenSession(t.Context(), SessionConfig{
		Provider: uiverify.ProviderPlaywright,
		Platform: uiverify.PlatformWeb,
		URL:      "http://127.0.0.1:0",
		Exec: func(_ context.Context, _ string, _ []string, _ []string) ([]byte, []byte, error) {
			called = true
			return nil, nil, nil
		},
		Start: func(_ context.Context, _ string, _ []string, _ []string) (RunningProc, error) {
			called = true
			return newFakeBGProc(), nil
		},
	})
	if err != nil {
		t.Fatalf("OpenSession(fail) = %v", err)
	}
	defer sessFail.Close(t.Context())
	failWrap := func([]string) ([]string, error) { return nil, errors.New("seatbelt unavailable") }
	buildTarget := TargetConfig{Build: []repoconfig.Command{{"npm", "run", "build"}}, Sandbox: failWrap}
	if err := sessFail.PrepareTarget(t.Context(), t.TempDir(), t.TempDir(), buildTarget); err == nil || !strings.Contains(err.Error(), "seatbelt unavailable") {
		t.Fatalf("PrepareTarget(build sandbox err) = %v", err)
	}
	startTarget := TargetConfig{Start: []repoconfig.Command{{"node", "server.js"}}, Sandbox: failWrap}
	if err := sessFail.PrepareTarget(t.Context(), t.TempDir(), t.TempDir(), startTarget); err == nil || !strings.Contains(err.Error(), "seatbelt unavailable") {
		t.Fatalf("PrepareTarget(start sandbox err) = %v", err)
	}
	if called {
		t.Fatal("target command ran bare after Sandbox returned an error")
	}
}
