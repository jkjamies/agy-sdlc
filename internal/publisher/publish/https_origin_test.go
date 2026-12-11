package publish

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestRemoteOriginValidation(t *testing.T) {
	got, err := remoteOrigin("/tmp/local.git")
	if err != nil || got != "" {
		t.Fatalf("remoteOrigin(local) = (%q, %v)", got, err)
	}
	got, err = remoteOrigin("file:///tmp/local.git")
	if err != nil || got != "" {
		t.Fatalf("remoteOrigin(file) = (%q, %v)", got, err)
	}
	got, err = remoteOrigin("https://GitHub.com:443/o/r.git")
	if err != nil || got != "https://github.com" {
		t.Fatalf("remoteOrigin(github) = (%q, %v)", got, err)
	}
	got, err = remoteOrigin("https://ghe.example.com:8443/o/r.git")
	if err != nil || got != "https://ghe.example.com:8443" {
		t.Fatalf("remoteOrigin(ghe) = (%q, %v)", got, err)
	}
	got, err = remoteOrigin("http://127.0.0.1:9999/o/r.git")
	if err != nil || got != "http://127.0.0.1:9999" {
		t.Fatalf("remoteOrigin(loopback) = (%q, %v)", got, err)
	}
	for _, bad := range []string{
		"http://example.com/o/r.git",
		"https://user:pass@github.com/o/r.git",
		"ftp://github.com/o/r.git",
	} {
		if _, err := remoteOrigin(bad); err == nil {
			t.Fatalf("remoteOrigin(%q) succeeded, want error", bad)
		}
	}
}

func TestGitRunnerScopesExtraHeaderAndRefusesRedirects(t *testing.T) {
	ctx := context.Background()
	tok := "pub-" + "secret-token-777"
	wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+tok))

	var seenAuth atomic.Value
	var redirectLeaked atomic.Value
	redirectTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redirectLeaked.Store(r.Header.Get("Authorization"))
		w.WriteHeader(http.StatusOK)
	}))
	defer redirectTarget.Close()

	var doRedirect atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAuth.Store(r.Header.Get("Authorization"))
		if doRedirect.Load() {
			http.Redirect(w, r, redirectTarget.URL+"/o/r.git/info/refs?service=git-upload-pack", http.StatusFound)
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()

	origin, err := remoteOrigin(srv.URL + "/o/r.git")
	if err != nil {
		t.Fatal(err)
	}
	g := gitRunner{dir: t.TempDir(), token: tok, origin: origin}
	if _, err := g.run(ctx, nil, "ls-remote", srv.URL+"/o/r.git"); err == nil {
		t.Fatal("expected 401 failure")
	} else if strings.Contains(err.Error(), tok) {
		t.Fatalf("error leaked token: %v", err)
	}
	if got, _ := seenAuth.Load().(string); got != wantAuth {
		t.Fatalf("Authorization header = %q, want %q", got, wantAuth)
	}

	// Redirect must be refused and never receive Authorization.
	doRedirect.Store(true)
	if _, err := g.run(ctx, nil, "ls-remote", srv.URL+"/o/r.git"); err == nil {
		t.Fatal("expected redirect refusal")
	}
	if got, _ := redirectLeaked.Load().(string); got != "" {
		t.Fatalf("redirect target received Authorization header %q", got)
	}
}
