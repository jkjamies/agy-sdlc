package queue

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

func TestMirrorEndpointAndRemoteFetchMirror(t *testing.T) {
	q := Dir{Root: filepath.Join(t.TempDir(), "queue")}
	shaA := strings.Repeat("a", 40)
	shaB := strings.Repeat("b", 40)

	tMirrored := task.Task{
		ID:        "MIRROR-1",
		Kind:      task.KindNew,
		Repo:      "demo",
		BaseRef:   "main",
		BaseSHA:   shaA,
		MirrorKey: "demo-0123456789ab",
		Ticket:    task.Ticket{Title: "Mirrored task"},
	}
	if err := q.Push(tMirrored); err != nil {
		t.Fatal(err)
	}
	_, claim, ok, err := q.Claim()
	if err != nil || !ok {
		t.Fatalf("Claim() = (%q, %v, %v)", claim, ok, err)
	}

	bundleBytes := []byte("synthetic-git-bundle-payload")
	var prepareErr error
	srv := &Server{
		Queue:   q,
		Outputs: filepath.Join(t.TempDir(), "outputs"),
		PrepareMirror: func(_ context.Context, got task.Task, dstPath string) ([]string, error) {
			if prepareErr != nil {
				return nil, prepareErr
			}
			if got.ID != tMirrored.ID || got.MirrorKey != tMirrored.MirrorKey {
				return nil, errors.New("unexpected task in PrepareMirror")
			}
			if err := os.WriteFile(dstPath, bundleBytes, 0o600); err != nil {
				return nil, err
			}
			return []string{shaA, shaB}, nil
		},
	}
	ts := httptest.NewServer(srv)
	defer ts.Close()

	remote := Remote{HTTP: &http.Client{Transport: rewriteHostTransport{target: ts.URL, base: ts.Client().Transport}}}
	dst := filepath.Join(t.TempDir(), "downloaded.bundle")
	shallow, err := remote.FetchMirror(claim, dst)
	if err != nil {
		t.Fatalf("FetchMirror: %v", err)
	}
	if !slices.Equal(shallow, []string{shaA, shaB}) {
		t.Fatalf("shallow = %v, want [%s %s]", shallow, shaA, shaB)
	}
	gotBytes, err := os.ReadFile(dst)
	if err != nil || string(gotBytes) != string(bundleBytes) {
		t.Fatalf("downloaded bundle = (%q, %v), want %q", gotBytes, err, bundleBytes)
	}

	// Bad claim name rejected client-side.
	if _, err := remote.FetchMirror("../bad", dst); err == nil {
		t.Fatal("expected invalid claim error")
	}

	// Unclaimed task returns 409.
	if _, err := remote.FetchMirror("00000000000000000000-other.json", dst); err == nil {
		t.Fatal("expected unclaimed error")
	} else {
		var se *StatusError
		if !errors.As(err, &se) || se.Code != http.StatusConflict {
			t.Fatalf("unclaimed err = %v, want 409 StatusError", err)
		}
	}

	// PrepareMirror error returns 500.
	prepareErr = errors.New("boom")
	if _, err := remote.FetchMirror(claim, dst); err == nil {
		t.Fatal("expected 500 error")
	} else {
		var se *StatusError
		if !errors.As(err, &se) || se.Code != http.StatusInternalServerError {
			t.Fatalf("prepareErr = %v, want 500 StatusError", err)
		}
	}
	prepareErr = nil

	// Unmirrored task returns 404.
	tPlain := task.Task{
		ID:      "PLAIN-1",
		Kind:    task.KindNew,
		Repo:    "demo",
		BaseRef: "main",
		Ticket:  task.Ticket{Title: "Plain task"},
	}
	if err := q.Push(tPlain); err != nil {
		t.Fatal(err)
	}
	_, plainClaim, ok, err := q.Claim()
	if err != nil || !ok {
		t.Fatalf("Claim(plain) = (%q, %v, %v)", plainClaim, ok, err)
	}
	if _, err := remote.FetchMirror(plainClaim, dst); err == nil {
		t.Fatal("expected 404 for unmirrored task")
	} else {
		var se *StatusError
		if !errors.As(err, &se) || se.Code != http.StatusNotFound {
			t.Fatalf("unmirrored err = %v, want 404 StatusError", err)
		}
	}

	// Invalid claim path sent directly to server returns 400.
	resp, err := ts.Client().Post(ts.URL+"/v1/mirror/not-a-claim", "application/octet-stream", http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("invalid claim status = %d, want 400", resp.StatusCode)
	}

	// PrepareMirror missing file returns 500.
	origPrep := srv.PrepareMirror
	srv.PrepareMirror = func(_ context.Context, _ task.Task, _ string) ([]string, error) {
		return nil, nil
	}
	if _, err := remote.FetchMirror(claim, dst); err == nil {
		t.Fatal("expected 500 when bundle file not written")
	} else {
		var se *StatusError
		if !errors.As(err, &se) || se.Code != http.StatusInternalServerError {
			t.Fatalf("missing bundle err = %v, want 500 StatusError", err)
		}
	}

	// PrepareMirror writing a directory instead of regular file returns 500.
	srv.PrepareMirror = func(_ context.Context, _ task.Task, dstPath string) ([]string, error) {
		return nil, os.MkdirAll(dstPath, 0o700)
	}
	if _, err := remote.FetchMirror(claim, dst); err == nil {
		t.Fatal("expected 500 when bundle path is a directory")
	} else {
		var se *StatusError
		if !errors.As(err, &se) || se.Code != http.StatusInternalServerError {
			t.Fatalf("dir bundle err = %v, want 500 StatusError", err)
		}
	}

	// Nil PrepareMirror callback returns 404.
	srv.PrepareMirror = nil
	if _, err := remote.FetchMirror(claim, dst); err == nil {
		t.Fatal("expected 404 when PrepareMirror is nil")
	} else {
		var se *StatusError
		if !errors.As(err, &se) || se.Code != http.StatusNotFound {
			t.Fatalf("nil PrepareMirror err = %v, want 404 StatusError", err)
		}
	}
	srv.PrepareMirror = origPrep

	// Corrupt claimed file returns 500.
	badClaim := "00000000000000000000-corrupt.json"
	if err := os.WriteFile(filepath.Join(q.Root, "claimed", badClaim), []byte("{not-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := remote.FetchMirror(badClaim, dst); err == nil {
		t.Fatal("expected 500 for corrupt claimed file")
	} else {
		var se *StatusError
		if !errors.As(err, &se) || se.Code != http.StatusInternalServerError {
			t.Fatalf("corrupt claim err = %v, want 500 StatusError", err)
		}
	}

	// Missing parent directory for destination fails cleanly.
	if _, err := remote.FetchMirror(claim, filepath.Join(t.TempDir(), "no-such-dir", "b.bundle")); err == nil {
		t.Fatal("expected error when destination parent directory does not exist")
	}

	// Rename failure when destination is a non-empty directory cleans up temp file.
	nonEmptyDir := filepath.Join(t.TempDir(), "existing-dir")
	if err := os.MkdirAll(nonEmptyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nonEmptyDir, "keep"), []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := remote.FetchMirror(claim, nonEmptyDir); err == nil {
		t.Fatal("expected rename error when destination is a non-empty directory")
	}

	// Long error response body is truncated to 200 bytes.
	longErrSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, strings.Repeat("x", 240), http.StatusBadGateway)
	}))
	defer longErrSrv.Close()
	longErrRemote := Remote{HTTP: &http.Client{Transport: rewriteHostTransport{target: longErrSrv.URL, base: longErrSrv.Client().Transport}}}
	if _, err := longErrRemote.FetchMirror(claim, dst); err == nil {
		t.Fatal("expected 502 error")
	} else {
		var se *StatusError
		if !errors.As(err, &se) || se.Code != http.StatusBadGateway || len(se.Msg) != 200 {
			t.Fatalf("long error = %v, want 502 with 200-byte message", err)
		}
	}

	// Mid-stream read error cleans up temp file and surfaces error.
	errRemote := Remote{HTTP: &http.Client{Transport: errBodyTransport{err: errors.New("stream broken")}}}
	if _, err := errRemote.FetchMirror(claim, filepath.Join(t.TempDir(), "broken.bundle")); err == nil || !strings.Contains(err.Error(), "stream broken") {
		t.Fatalf("errRemote.FetchMirror = %v, want stream broken", err)
	}

	// Closed server surfaces transport error.
	ts.Close()
	if _, err := remote.FetchMirror(claim, dst); err == nil {
		t.Fatal("expected transport error against closed server")
	}
}

func TestMirrorEndpointSeparatesPrepAndTransferDeadlines(t *testing.T) {
	q := Dir{Root: filepath.Join(t.TempDir(), "queue")}
	shaA := strings.Repeat("a", 40)
	tMirrored := task.Task{
		ID:        "MIRROR-DEADLINE-1",
		Kind:      task.KindNew,
		Repo:      "demo",
		BaseRef:   "main",
		BaseSHA:   shaA,
		MirrorKey: "demo-0123456789ab",
		Ticket:    task.Ticket{Title: "Mirrored task"},
	}
	if err := q.Push(tMirrored); err != nil {
		t.Fatal(err)
	}
	_, claim, ok, err := q.Claim()
	if err != nil || !ok {
		t.Fatalf("Claim() = (%q, %v, %v)", claim, ok, err)
	}

	var onDone atomic.Pointer[chan struct{}]
	srv := &Server{
		Queue:              q,
		Outputs:            filepath.Join(t.TempDir(), "outputs"),
		mirrorPrepTimeout:  800 * time.Millisecond,
		mirrorWriteTimeout: 500 * time.Millisecond,
	}
	httpSrv := srv.HTTPServer()
	httpSrv.WriteTimeout = 100 * time.Millisecond
	baseHandler := httpSrv.Handler
	httpSrv.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if ch := onDone.Swap(nil); ch != nil {
				close(*ch)
			}
		}()
		baseHandler.ServeHTTP(w, r)
	})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = httpSrv.Serve(ln) }()
	t.Cleanup(func() { _ = httpSrv.Close() })

	baseURL := "http://" + ln.Addr().String()
	remote := Remote{HTTP: &http.Client{
		Timeout:   5 * time.Second,
		Transport: rewriteHostTransport{target: baseURL, base: http.DefaultTransport},
	}}

	// 1. Preparation taking longer than HTTPServer's WriteTimeout (100ms) succeeds
	// within mirrorPrepTimeout and receives a bounded context deadline.
	payload := []byte("bundle-after-slow-prep")
	srv.PrepareMirror = func(ctx context.Context, _ task.Task, dstPath string) ([]string, error) {
		if _, ok := ctx.Deadline(); !ok {
			return nil, errors.New("PrepareMirror context missing deadline")
		}
		time.Sleep(200 * time.Millisecond)
		if err := os.WriteFile(dstPath, payload, 0o600); err != nil {
			return nil, err
		}
		return []string{shaA}, nil
	}
	done1 := make(chan struct{})
	onDone.Store(&done1)
	dst := filepath.Join(t.TempDir(), "ok.bundle")
	shallow, err := remote.FetchMirror(claim, dst)
	if err != nil {
		t.Fatalf("FetchMirror after prep > WriteTimeout: %v", err)
	}
	<-done1
	if !slices.Equal(shallow, []string{shaA}) {
		t.Fatalf("shallow = %v, want [%s]", shallow, shaA)
	}
	if got, err := os.ReadFile(dst); err != nil || string(got) != string(payload) {
		t.Fatalf("bundle = (%q, %v), want %q", got, err, payload)
	}

	// 2. Preparation exceeding mirrorPrepTimeout is cancelled by its bounded context.
	srv.mirrorPrepTimeout = 150 * time.Millisecond
	srv.PrepareMirror = func(ctx context.Context, _ task.Task, _ string) ([]string, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	done2 := make(chan struct{})
	onDone.Store(&done2)
	if _, err := remote.FetchMirror(claim, dst); err == nil {
		t.Fatal("expected error when PrepareMirror exceeds mirrorPrepTimeout")
	} else {
		var se *StatusError
		if !errors.As(err, &se) || se.Code != http.StatusInternalServerError {
			t.Fatalf("prep timeout err = %v, want 500 StatusError", err)
		}
	}
	<-done2

	// 3. A slow reader during bundle transfer still hits the finite mirrorWriteTimeout.
	srv.mirrorPrepTimeout = 500 * time.Millisecond
	srv.mirrorWriteTimeout = 120 * time.Millisecond
	bigPayload := bytes.Repeat([]byte("b"), 8<<20)
	srv.PrepareMirror = func(_ context.Context, _ task.Task, dstPath string) ([]string, error) {
		return nil, os.WriteFile(dstPath, bigPayload, 0o600)
	}
	done := make(chan struct{})
	onDone.Store(&done)
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Post(baseURL+"/v1/mirror/"+claim, "application/octet-stream", http.NoBody)
	if err != nil {
		t.Fatalf("slow-reader Post: %v", err)
	}
	defer resp.Body.Close()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("mirror handler did not terminate stalled transfer within finite write deadline")
	}
}

type errBodyTransport struct {
	err error
}

func (t errBodyTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     make(http.Header),
		Body:       errReadCloser{err: t.err},
	}, nil
}

type errReadCloser struct{ err error }

func (e errReadCloser) Read([]byte) (int, error) { return 0, e.err }
func (e errReadCloser) Close() error             { return nil }

type rewriteHostTransport struct {
	target string
	base   http.RoundTripper
}

func (t rewriteHostTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	raw := strings.Replace(req.URL.String(), "http://orchestrator", t.target, 1)
	u, err := req.URL.Parse(raw)
	if err != nil {
		return nil, err
	}
	clone.URL = u
	clone.Host = u.Host
	return t.base.RoundTrip(clone)
}
