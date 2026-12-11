package gitx

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type smartHTTPServer struct {
	srv            *httptest.Server
	wantAuth       string
	mu             sync.Mutex
	redirectTarget string
	echoAuthOnFail bool
	hits           atomic.Int64
}

func (s *smartHTTPServer) setRedirectTarget(target string) {
	s.mu.Lock()
	s.redirectTarget = target
	s.mu.Unlock()
}

func (s *smartHTTPServer) setEchoAuthOnFail(on bool) {
	s.mu.Lock()
	s.echoAuthOnFail = on
	s.mu.Unlock()
}

func newSmartHTTPServer(t *testing.T, repoDir, token string) *smartHTTPServer {
	t.Helper()
	wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+token))
	s := &smartHTTPServer{wantAuth: wantAuth}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.hits.Add(1)
		s.mu.Lock()
		redirectTarget := s.redirectTarget
		echoAuthOnFail := s.echoAuthOnFail
		s.mu.Unlock()
		if redirectTarget != "" {
			http.Redirect(w, r, redirectTarget, http.StatusFound)
			return
		}
		if r.Header.Get("Authorization") != s.wantAuth {
			w.WriteHeader(http.StatusUnauthorized)
			if echoAuthOnFail {
				_, _ = io.WriteString(w, "bad auth: "+r.Header.Get("Authorization"))
			}
			return
		}
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/info/refs") && r.URL.Query().Get("service") == "git-upload-pack":
			cmd := exec.CommandContext(r.Context(), "git", "-c", "uploadpack.allowAnySHA1InWant=true", "upload-pack", "--stateless-rpc", "--advertise-refs", repoDir)
			cmd.Env = testEnv()
			if proto := r.Header.Get("Git-Protocol"); proto != "" {
				cmd.Env = append(cmd.Env, "GIT_PROTOCOL="+proto)
			}
			out, err := cmd.Output()
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/x-git-upload-pack-advertisement")
			w.Header().Set("Cache-Control", "no-cache")
			_, _ = io.WriteString(w, "001e# service=git-upload-pack\n0000")
			_, _ = w.Write(out)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/git-upload-pack"):
			var body io.Reader = r.Body
			if r.Header.Get("Content-Encoding") == "gzip" {
				gz, err := gzip.NewReader(r.Body)
				if err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				defer gz.Close()
				body = gz
			}
			cmd := exec.CommandContext(r.Context(), "git", "-c", "uploadpack.allowAnySHA1InWant=true", "upload-pack", "--stateless-rpc", repoDir)
			cmd.Env = testEnv()
			if proto := r.Header.Get("Git-Protocol"); proto != "" {
				cmd.Env = append(cmd.Env, "GIT_PROTOCOL="+proto)
			}
			cmd.Stdin = body
			var out bytes.Buffer
			cmd.Stdout = &out
			if err := cmd.Run(); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/x-git-upload-pack-result")
			w.Header().Set("Cache-Control", "no-cache")
			_, _ = w.Write(out.Bytes())
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *smartHTTPServer) cloneURL() string { return s.srv.URL + "/owner/repo.git" }

func initBareRemoteWithHistory(t *testing.T) (bareDir, workDir string) {
	t.Helper()
	root := t.TempDir()
	bareDir = filepath.Join(root, "remote.git")
	workDir = filepath.Join(root, "work")
	runGitIn(t, "", "init", "--bare", "--initial-branch=main", bareDir)
	runGitIn(t, "", "clone", bareDir, workDir)
	runGitIn(t, workDir, "config", "user.name", "Test")
	runGitIn(t, workDir, "config", "user.email", "test@example.com")
	return bareDir, workDir
}

func runGitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(context.Background(), "git", args...)
	cmd.Env = testEnv()
	if dir != "" {
		cmd.Dir = dir
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func writeCommitAndPush(t *testing.T, workDir, branch, file, content, msg string) string {
	t.Helper()
	p := filepath.Join(workDir, file)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitIn(t, workDir, "add", file)
	runGitIn(t, workDir, "commit", "-m", msg)
	runGitIn(t, workDir, "push", "origin", branch)
	return runGitIn(t, workDir, "rev-parse", "HEAD")
}

func TestHTTPSOriginAndAuthValidation(t *testing.T) {
	origin, err := HTTPSOrigin("https://GitHub.com:443/Owner/Repo.git")
	if err != nil || origin != "https://github.com" {
		t.Fatalf("HTTPSOrigin = (%q, %v), want https://github.com", origin, err)
	}
	if !IsHTTPSURL("https://ghe.example.com:8443/o/r.git") {
		t.Fatal("expected custom https host to be accepted")
	}
	if !IsHTTPSURL("http://127.0.0.1:8080/o/r.git") {
		t.Fatal("expected loopback http URL to be accepted")
	}
	if IsHTTPSURL("http://example.com/o/r.git") {
		t.Fatal("expected non-loopback http URL to be rejected")
	}
	if IsHTTPSURL("https://user:pass@github.com/o/r.git") {
		t.Fatal("expected credentialed https URL to be rejected")
	}
	if IsHTTPSURL("git@github.com:o/r.git") {
		t.Fatal("expected ssh URL to be rejected")
	}
	if _, err := NewHTTPSAuth("https://github.com/path", "tok"); err == nil {
		t.Fatal("expected origin with path to fail")
	}
	if _, err := NewHTTPSAuth("https://github.com", ""); err == nil {
		t.Fatal("expected empty token to fail")
	}
	if _, err := NewHTTPSAuth("https://github.com", "bad\ntoken"); err == nil {
		t.Fatal("expected newline token to fail")
	}
	key := CopyName("https://github.com/owner/repo.git")
	if !ValidMirrorKey(key) {
		t.Fatalf("ValidMirrorKey(%q) = false", key)
	}
	for _, bad := range []string{"", "../escape-0123456789ab", "a/b-0123456789ab", "bad-key", "-abc-0123456789ab"} {
		if ValidMirrorKey(bad) {
			t.Fatalf("ValidMirrorKey(%q) = true, want false", bad)
		}
	}
}

func TestReachHTTPSRedirectAndScrubbing(t *testing.T) {
	ctx := context.Background()
	bare, work := initBareRemoteWithHistory(t)
	writeCommitAndPush(t, work, "main", "README.md", "hi\n", "init")

	token := "secret-" + "https-token-987654321"
	remote := newSmartHTTPServer(t, bare, token)
	auth, err := NewHTTPSAuth(remote.srv.URL, token)
	if err != nil {
		t.Fatal(err)
	}
	if err := ReachHTTPS(ctx, remote.cloneURL(), "main", auth); err != nil {
		t.Fatalf("ReachHTTPS(main): %v", err)
	}
	if err := ReachHTTPS(ctx, remote.cloneURL(), "missing", auth); !errors.Is(err, ErrNoBranch) {
		t.Fatalf("ReachHTTPS(missing) = %v, want ErrNoBranch", err)
	}

	// Origin mismatch must be refused before any network request.
	hitsBefore := remote.hits.Load()
	otherAuth, err := NewHTTPSAuth("https://github.com", token)
	if err != nil {
		t.Fatal(err)
	}
	if err := ReachHTTPS(ctx, remote.cloneURL(), "main", otherAuth); err == nil {
		t.Fatal("expected origin mismatch error")
	}
	if remote.hits.Load() != hitsBefore {
		t.Fatal("origin mismatch still contacted remote server")
	}

	// Redirect refusal: credentials must never reach the redirect target.
	var leakedHeader atomic.Value
	targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		leakedHeader.Store(r.Header.Get("Authorization"))
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(targetSrv.Close)
	remote.setRedirectTarget(targetSrv.URL + "/stolen/info/refs?service=git-upload-pack")
	if err := ReachHTTPS(ctx, remote.cloneURL(), "main", auth); err == nil {
		t.Fatal("expected redirect to be refused")
	}
	if got := leakedHeader.Load(); got != nil && got.(string) != "" {
		t.Fatalf("redirect leaked Authorization header: %q", got)
	}
	remote.setRedirectTarget("")

	// Scrubbing: even if an error embeds raw token or base64 header, scrubHTTPSAuth removes them.
	badToken := "wrong-" + "secret-token-xyz"
	badAuth, err := NewHTTPSAuth(remote.srv.URL, badToken)
	if err != nil {
		t.Fatal(err)
	}
	remote.setEchoAuthOnFail(true)
	if err := ReachHTTPS(ctx, remote.cloneURL(), "main", badAuth); err == nil {
		t.Fatal("expected 401 failure")
	} else if strings.Contains(err.Error(), badToken) || strings.Contains(err.Error(), badAuth.Header) {
		t.Fatalf("error leaked auth secret: %v", err)
	}
	b64 := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + badToken))
	leaked := fmt.Errorf("remote said %s and %s and %s", badAuth.Header, b64, badToken)
	scrubbed := scrubHTTPSAuth(leaked, badAuth)
	for _, secret := range []string{badAuth.Header, b64, badToken} {
		if strings.Contains(scrubbed.Error(), secret) {
			t.Fatalf("scrubbed error still contains secret %q: %v", secret, scrubbed)
		}
	}
}

func TestFetchHTTPSAndCloneOffline(t *testing.T) {
	ctx := context.Background()
	bare, work := initBareRemoteWithHistory(t)
	sha1 := writeCommitAndPush(t, work, "main", "a.txt", "v1\n", "c1")

	token := "fetch-" + "token-abcdef12345"
	remote := newSmartHTTPServer(t, bare, token)
	auth, err := NewHTTPSAuth(remote.srv.URL, token)
	if err != nil {
		t.Fatal(err)
	}
	copies := Copies{Dir: filepath.Join(t.TempDir(), "copies"), Locks: filepath.Join(t.TempDir(), "locks")}
	gotSHA, err := copies.FetchHTTPS(ctx, remote.cloneURL(), "main", auth)
	if err != nil {
		t.Fatalf("FetchHTTPS: %v", err)
	}
	if gotSHA != sha1 {
		t.Fatalf("FetchHTTPS SHA = %s, want %s", gotSHA, sha1)
	}

	// Advance main and fetch again; sha1 must remain pinned and cloneable offline.
	sha2 := writeCommitAndPush(t, work, "main", "a.txt", "v2\n", "c2")
	gotSHA2, err := copies.FetchHTTPS(ctx, remote.cloneURL(), "main", auth)
	if err != nil {
		t.Fatalf("second FetchHTTPS: %v", err)
	}
	if gotSHA2 != sha2 {
		t.Fatalf("second FetchHTTPS SHA = %s, want %s", gotSHA2, sha2)
	}

	// Offline clone without SSH_AUTH_SOCK or network hits.
	t.Setenv("SSH_AUTH_SOCK", "")
	t.Setenv("SSH_AGENT_PID", "")
	hitsBefore := remote.hits.Load()
	key := CopyName(remote.cloneURL())
	cleanOrigin := "https://github.com/owner/repo.git"

	slot := t.TempDir()
	r := Repo{GitDir: filepath.Join(slot, "git"), WorkTree: filepath.Join(slot, "work")}
	if err := copies.CloneOffline(ctx, key, cleanOrigin, "main", sha1, r); err != nil {
		t.Fatalf("CloneOffline(sha1): %v", err)
	}
	if remote.hits.Load() != hitsBefore {
		t.Fatal("CloneOffline unexpectedly touched remote HTTP server")
	}
	if head, err := r.HeadSHA(ctx); err != nil || head != sha1 {
		t.Fatalf("HeadSHA = (%s, %v), want %s", head, err, sha1)
	}
	originOut, err := r.git(ctx, "remote", "get-url", "origin")
	if err != nil || strings.TrimSpace(string(originOut)) != cleanOrigin {
		t.Fatalf("origin = (%q, %v), want %q", strings.TrimSpace(string(originOut)), err, cleanOrigin)
	}
	data, err := os.ReadFile(filepath.Join(r.WorkTree, "a.txt"))
	if err != nil || string(data) != "v1\n" {
		t.Fatalf("a.txt = (%q, %v), want v1", string(data), err)
	}

	// Tampered/missing pinned SHA must fail.
	slot2 := t.TempDir()
	r2 := Repo{GitDir: filepath.Join(slot2, "git"), WorkTree: filepath.Join(slot2, "work")}
	fakeSHA := strings.Repeat("a", 40)
	if err := copies.CloneOffline(ctx, key, cleanOrigin, "main", fakeSHA, r2); err == nil {
		t.Fatal("expected error for missing pinned SHA")
	}
}

func TestEnsureCommitsHTTPSOfflineMergeAndShallowBundle(t *testing.T) {
	ctx := context.Background()
	bare, work := initBareRemoteWithHistory(t)

	// Build history deep enough that a shallow mirror has a real shallow boundary.
	writeCommitAndPush(t, work, "main", "base.txt", "m0\n", "m0")
	writeCommitAndPush(t, work, "main", "base.txt", "m1\n", "m1")
	writeCommitAndPush(t, work, "main", "base.txt", "m2\n", "m2")
	mergeBaseSHA := writeCommitAndPush(t, work, "main", "shared.txt", "common\n", "mb")

	// Branch off at mergeBaseSHA for feature PR branch.
	runGitIn(t, work, "checkout", "-b", "feat", mergeBaseSHA)
	writeCommitAndPush(t, work, "feat", "feat.txt", "feat1\n", "f1")
	headSHA := writeCommitAndPush(t, work, "feat", "feat.txt", "feat2\n", "f2")

	// Also create an unrelated branch to verify CreateBundle does not leak its shallow SHAs.
	runGitIn(t, work, "checkout", "-b", "other", mergeBaseSHA)
	writeCommitAndPush(t, work, "other", "other.txt", "other\n", "o1")

	// Advance main after mergeBaseSHA.
	runGitIn(t, work, "checkout", "main")
	seedBaseSHA := writeCommitAndPush(t, work, "main", "main.txt", "main1\n", "m3")
	baseSHA := writeCommitAndPush(t, work, "main", "main.txt", "main2\n", "m4")

	token := "merge-" + "token-999888777"
	remote := newSmartHTTPServer(t, bare, token)
	auth, err := NewHTTPSAuth(remote.srv.URL, token)
	if err != nil {
		t.Fatal(err)
	}
	copies := Copies{Dir: filepath.Join(t.TempDir(), "copies"), Locks: filepath.Join(t.TempDir(), "locks")}

	// Fetch unrelated branch at depth 1 first so mirror has a shallow entry for "other".
	otherSHA, err := copies.FetchHTTPS(ctx, remote.cloneURL(), "other", auth)
	if err != nil {
		t.Fatalf("FetchHTTPS(other): %v", err)
	}

	// EnsureCommitsHTTPS deepens to find the complete merge-base of feat + main.
	if err := copies.EnsureCommitsHTTPS(ctx, remote.cloneURL(), "feat", "main", headSHA, baseSHA, auth); err != nil {
		t.Fatalf("EnsureCommitsHTTPS(feat, main): %v", err)
	}
	// Also ensure seedBaseSHA + baseSHA for Resume seed merge.
	if err := copies.EnsureCommitsHTTPS(ctx, remote.cloneURL(), "", "main", seedBaseSHA, baseSHA, auth); err != nil {
		t.Fatalf("EnsureCommitsHTTPS(seed, main): %v", err)
	}

	key := CopyName(remote.cloneURL())
	cleanOrigin := "https://github.com/owner/repo.git"
	t.Setenv("SSH_AUTH_SOCK", "")
	hitsBefore := remote.hits.Load()

	// 1. Offline clone + PrepareMergeOffline from Copies (--shared-user path).
	slot := t.TempDir()
	r := Repo{GitDir: filepath.Join(slot, "git"), WorkTree: filepath.Join(slot, "work")}
	if err := copies.CloneOffline(ctx, key, cleanOrigin, "feat", headSHA, r); err != nil {
		t.Fatalf("CloneOffline: %v", err)
	}
	diffDir := filepath.Join(slot, "diffs")
	prep, err := copies.PrepareMergeOffline(ctx, key, headSHA, baseSHA, diffDir, nil, r)
	if err != nil {
		t.Fatalf("PrepareMergeOffline: %v", err)
	}
	if prep.MergeBase != mergeBaseSHA {
		t.Fatalf("MergeBase = %s, want %s", prep.MergeBase, mergeBaseSHA)
	}
	if len(prep.Conflicts) != 0 {
		t.Fatalf("unexpected conflicts: %v", prep.Conflicts)
	}
	gotMain, err := os.ReadFile(filepath.Join(r.WorkTree, "main.txt"))
	if err != nil || string(gotMain) != "main2\n" {
		t.Fatalf("merged main.txt = (%q, %v), want main2", string(gotMain), err)
	}

	// 2. Offline EnsureCommitOffline + PrepareSeedMergeOffline for Resume.
	slotSeed := t.TempDir()
	rSeed := Repo{GitDir: filepath.Join(slotSeed, "git"), WorkTree: filepath.Join(slotSeed, "work")}
	if err := copies.CloneOffline(ctx, key, cleanOrigin, "main", baseSHA, rSeed); err != nil {
		t.Fatalf("CloneOffline(seed): %v", err)
	}
	if err := copies.EnsureCommitOffline(ctx, key, seedBaseSHA, baseSHA, rSeed); err != nil {
		t.Fatalf("EnsureCommitOffline: %v", err)
	}
	// Make a synthetic seed commit on seedBaseSHA and 3-way merge with baseSHA offline.
	patchPath := filepath.Join(slotSeed, "seed.patch")
	seedPatch := "diff --git a/seed.txt b/seed.txt\nnew file mode 100644\nindex 0000000..ce01362\n--- /dev/null\n+++ b/seed.txt\n@@ -0,0 +1 @@\n+hello\n"
	if err := os.WriteFile(patchPath, []byte(seedPatch), 0o600); err != nil {
		t.Fatal(err)
	}
	_, seedCommitSHA, err := rSeed.CommitPatch(ctx, seedBaseSHA, patchPath)
	if err != nil {
		t.Fatalf("CommitPatch: %v", err)
	}
	seedPrep, err := copies.PrepareSeedMergeOffline(ctx, key, seedCommitSHA, baseSHA, filepath.Join(slotSeed, "diffs"), nil, rSeed)
	if err != nil {
		t.Fatalf("PrepareSeedMergeOffline: %v", err)
	}
	if seedPrep.MergeBase != seedBaseSHA {
		t.Fatalf("seed MergeBase = %s, want %s", seedPrep.MergeBase, seedBaseSHA)
	}
	gotSeed, err := os.ReadFile(filepath.Join(rSeed.WorkTree, "seed.txt"))
	if err != nil || string(gotSeed) != "hello\n" {
		t.Fatalf("merged seed.txt = (%q, %v), want hello", string(gotSeed), err)
	}

	// 3. CreateBundle + UnpackBundle (two-user --worker-socket path) on shallow mirror.
	// Ensure the mirror has an explicit shallow boundary at mergeBaseSHA's parent or below
	// by verifying that unrelated "otherSHA" is never included in the bundle's shallow list.
	bundlePath := filepath.Join(t.TempDir(), "task.bundle")
	shallowSHAs, err := copies.CreateBundle(ctx, key, []string{headSHA, baseSHA}, bundlePath)
	if err != nil {
		t.Fatalf("CreateBundle: %v", err)
	}
	for _, s := range shallowSHAs {
		if s == otherSHA {
			t.Fatalf("CreateBundle leaked unrelated branch shallow SHA %s", otherSHA)
		}
	}
	unpackedDir := filepath.Join(t.TempDir(), "unpacked.git")
	if err := UnpackBundle(ctx, bundlePath, shallowSHAs, unpackedDir); err != nil {
		t.Fatalf("UnpackBundle: %v", err)
	}
	slotBundle := t.TempDir()
	rBundle := Repo{GitDir: filepath.Join(slotBundle, "git"), WorkTree: filepath.Join(slotBundle, "work")}
	if err := CloneOfflineFromDir(ctx, unpackedDir, cleanOrigin, "feat", headSHA, rBundle); err != nil {
		t.Fatalf("CloneOfflineFromDir: %v", err)
	}
	bPrep, err := rBundle.PrepareMergeOffline(ctx, unpackedDir, headSHA, baseSHA, filepath.Join(slotBundle, "diffs"), nil)
	if err != nil {
		t.Fatalf("PrepareMergeOffline(unpacked): %v", err)
	}
	if bPrep.MergeBase != mergeBaseSHA {
		t.Fatalf("bundle MergeBase = %s, want %s", bPrep.MergeBase, mergeBaseSHA)
	}
	if remote.hits.Load() != hitsBefore {
		t.Fatal("offline operations unexpectedly contacted remote server")
	}
}

func TestShallowSingleCommitBundleRoundTrip(t *testing.T) {
	ctx := context.Background()
	bare, work := initBareRemoteWithHistory(t)
	writeCommitAndPush(t, work, "main", "f.txt", "1\n", "c1")
	tipSHA := writeCommitAndPush(t, work, "main", "f.txt", "2\n", "c2")

	token := "shallow-" + "bundle-token-123"
	remote := newSmartHTTPServer(t, bare, token)
	auth, err := NewHTTPSAuth(remote.srv.URL, token)
	if err != nil {
		t.Fatal(err)
	}
	copies := Copies{Dir: filepath.Join(t.TempDir(), "copies"), Locks: filepath.Join(t.TempDir(), "locks")}
	gotSHA, err := copies.FetchHTTPS(ctx, remote.cloneURL(), "main", auth)
	if err != nil || gotSHA != tipSHA {
		t.Fatalf("FetchHTTPS = (%s, %v), want %s", gotSHA, err, tipSHA)
	}

	key := CopyName(remote.cloneURL())
	bundlePath := filepath.Join(t.TempDir(), "shallow.bundle")
	shallowSHAs, err := copies.CreateBundle(ctx, key, []string{tipSHA}, bundlePath)
	if err != nil {
		t.Fatalf("CreateBundle: %v", err)
	}
	if len(shallowSHAs) != 1 || shallowSHAs[0] != tipSHA {
		t.Fatalf("shallowSHAs = %v, want [%s]", shallowSHAs, tipSHA)
	}
	unpacked := filepath.Join(t.TempDir(), "unpacked.git")
	if err := UnpackBundle(ctx, bundlePath, shallowSHAs, unpacked); err != nil {
		t.Fatalf("UnpackBundle: %v", err)
	}
	slot := t.TempDir()
	r := Repo{GitDir: filepath.Join(slot, "git"), WorkTree: filepath.Join(slot, "work")}
	if err := CloneOfflineFromDir(ctx, unpacked, "https://github.com/owner/repo.git", "main", tipSHA, r); err != nil {
		t.Fatalf("CloneOfflineFromDir(shallow bundle): %v", err)
	}
	if head, err := r.HeadSHA(ctx); err != nil || head != tipSHA {
		t.Fatalf("HeadSHA = (%s, %v), want %s", head, err, tipSHA)
	}
}

func TestHTTPSMirrorEdgeCasesAndErrorPaths(t *testing.T) {
	ctx := context.Background()
	bare, work := initBareRemoteWithHistory(t)
	sha1 := writeCommitAndPush(t, work, "main", "f.txt", "v1\n", "c1")
	sha2 := writeCommitAndPush(t, work, "main", "f.txt", "v2\n", "c2")
	runGitIn(t, work, "checkout", "-b", "feat", sha1)
	featSHA := writeCommitAndPush(t, work, "feat", "feat.txt", "feat\n", "f1")

	// Origin parsing & validation edge cases.
	for _, tc := range []struct {
		raw  string
		want string
	}{
		{"http://localhost:80/owner/repo.git", "http://localhost"},
		{"http://[::1]:8080/owner/repo.git", "http://[::1]:8080"},
	} {
		got, err := HTTPSOrigin(tc.raw)
		if err != nil || got != tc.want {
			t.Fatalf("HTTPSOrigin(%q) = (%q, %v), want %q", tc.raw, got, err, tc.want)
		}
	}
	for _, bad := range []string{"", "https://github.com/a b", "https://[::1", "ftp://github.com/o/r.git", "https:///nohost"} {
		if _, err := HTTPSOrigin(bad); err == nil {
			t.Fatalf("HTTPSOrigin(%q) succeeded, want error", bad)
		}
	}
	if _, err := NewHTTPSAuth("https://github.com?x=1", "tok"); err == nil {
		t.Fatal("expected origin with query to fail")
	}

	token := "edge-" + "secret-token-777888"
	remote := newSmartHTTPServer(t, bare, token)
	auth, err := NewHTTPSAuth(remote.srv.URL, token)
	if err != nil {
		t.Fatal(err)
	}

	// validateHTTPSAuth and ReachHTTPS/FetchHTTPS input validation.
	if err := ReachHTTPS(ctx, remote.cloneURL(), "", auth); err == nil {
		t.Fatal("expected empty branch error in ReachHTTPS")
	}
	if err := ReachHTTPS(ctx, remote.cloneURL(), "main", HTTPSAuth{Origin: "http://example.com", Header: "Authorization: Basic abc"}); err == nil {
		t.Fatal("expected invalid auth origin error")
	}
	if err := ReachHTTPS(ctx, remote.cloneURL(), "main", HTTPSAuth{Origin: remote.srv.URL, Header: "no-colon"}); err == nil {
		t.Fatal("expected invalid auth header error")
	}

	// scrubHTTPSAuth nil, unchanged, and context error preservation.
	if scrubHTTPSAuth(nil, auth) != nil {
		t.Fatal("scrubHTTPSAuth(nil) != nil")
	}
	plainErr := errors.New("unrelated failure")
	if scrubHTTPSAuth(plainErr, auth) != plainErr {
		t.Fatal("scrubHTTPSAuth altered unrelated error")
	}
	cancelErr := scrubHTTPSAuth(fmt.Errorf("failed %s: %w", token, context.Canceled), auth)
	if !errors.Is(cancelErr, context.Canceled) || strings.Contains(cancelErr.Error(), token) {
		t.Fatalf("scrubHTTPSAuth(Canceled) = %v", cancelErr)
	}
	deadErr := scrubHTTPSAuth(fmt.Errorf("failed %s: %w", token, context.DeadlineExceeded), auth)
	if !errors.Is(deadErr, context.DeadlineExceeded) || strings.Contains(deadErr.Error(), token) {
		t.Fatalf("scrubHTTPSAuth(DeadlineExceeded) = %v", deadErr)
	}

	copies := Copies{Dir: filepath.Join(t.TempDir(), "copies"), Locks: filepath.Join(t.TempDir(), "locks")}
	if _, err := copies.FetchHTTPS(ctx, remote.cloneURL(), "", auth); err == nil {
		t.Fatal("expected empty branch error in FetchHTTPS")
	}
	if _, err := copies.FetchHTTPS(ctx, "git@github.com:o/r.git", "main", auth); err == nil {
		t.Fatal("expected non-https error in FetchHTTPS")
	}
	notADir := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(notADir, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	badDirCopies := Copies{Dir: notADir, Locks: filepath.Join(t.TempDir(), "bl1")}
	if _, err := badDirCopies.FetchHTTPS(ctx, remote.cloneURL(), "main", auth); err == nil {
		t.Fatal("expected ensureDir error in FetchHTTPS")
	}
	if err := badDirCopies.EnsureCommitsHTTPS(ctx, remote.cloneURL(), "main", "", sha2, "", auth); err == nil {
		t.Fatal("expected ensureDir error in EnsureCommitsHTTPS")
	}
	badLockCopies := Copies{Dir: filepath.Join(t.TempDir(), "bd2"), Locks: notADir}
	if _, err := badLockCopies.FetchHTTPS(ctx, remote.cloneURL(), "main", auth); err == nil {
		t.Fatal("expected lock error in FetchHTTPS")
	}
	if err := badLockCopies.EnsureCommitsHTTPS(ctx, remote.cloneURL(), "main", "", sha2, "", auth); err == nil {
		t.Fatal("expected lock error in EnsureCommitsHTTPS")
	}
	if _, err := copies.FetchHTTPS(ctx, remote.cloneURL(), "no-such-branch", auth); !errors.Is(err, ErrNoBranch) {
		t.Fatalf("FetchHTTPS(missing branch) = %v, want ErrNoBranch", err)
	}

	// FetchHTTPS tip mismatch recovery (got != want) and fresh-copy exhaustion error.
	mismatchCopies := Copies{Dir: filepath.Join(t.TempDir(), "mm"), Locks: filepath.Join(t.TempDir(), "mmlocks")}
	if got, err := mismatchCopies.FetchHTTPS(ctx, remote.cloneURL(), "feat", auth); err != nil || got != featSHA {
		t.Fatalf("FetchHTTPS(feat) = (%s, %v), want %s", got, err, featSHA)
	}
	rewroteTip := false
	mismatchCopies.between = func(step, dir string) {
		if step == "fetch" && !rewroteTip {
			rewroteTip = true
			runGitIn(t, "", "--git-dir="+dir, "update-ref", "refs/heads/main", featSHA)
		}
	}
	if got, err := mismatchCopies.FetchHTTPS(ctx, remote.cloneURL(), "main", auth); err != nil || got != sha2 {
		t.Fatalf("FetchHTTPS(tip mismatch recovery) = (%s, %v), want %s", got, err, sha2)
	}
	mismatchCopies.between = func(step, dir string) {
		if step == "fetch" {
			runGitIn(t, "", "--git-dir="+dir, "update-ref", "-d", "refs/heads/main")
		}
	}
	if _, err := mismatchCopies.FetchHTTPS(ctx, remote.cloneURL(), "main", auth); err == nil || !strings.Contains(err.Error(), "through a copy made afresh") {
		t.Fatalf("FetchHTTPS(persistent failure) = %v, want fresh-copy error", err)
	}
	mismatchCopies.between = nil

	// FetchHTTPS fresh-copy recovery when existing mirror fails on first attempt.
	key := CopyName(remote.cloneURL())
	mirrorDir := filepath.Join(copies.Dir, key+".git")
	corrupted := false
	copies.between = func(step, dir string) {
		if step == "prepare" && !corrupted {
			corrupted = true
			_ = os.WriteFile(filepath.Join(dir, "HEAD"), []byte("corrupt\n"), 0o600)
			_ = os.RemoveAll(filepath.Join(dir, "objects"))
		}
	}
	if got, err := copies.FetchHTTPS(ctx, remote.cloneURL(), "main", auth); err != nil || got != sha2 {
		t.Fatalf("FetchHTTPS recovery = (%s, %v), want %s", got, err, sha2)
	}
	copies.between = nil

	// EnsureCommitsHTTPS validation, single-SHA, fast path, direct SHA fetch, and missing SHA error.
	if err := copies.EnsureCommitsHTTPS(ctx, "git@github.com:o/r.git", "main", "", sha2, "", auth); err == nil {
		t.Fatal("expected non-https error in EnsureCommitsHTTPS")
	}
	if err := copies.EnsureCommitsHTTPS(ctx, remote.cloneURL(), "main", "", "", "", auth); err == nil {
		t.Fatal("expected empty SHA error")
	}
	if err := copies.EnsureCommitsHTTPS(ctx, remote.cloneURL(), "main", "", "bad", "", auth); err == nil {
		t.Fatal("expected invalid head SHA error")
	}
	if err := copies.EnsureCommitsHTTPS(ctx, remote.cloneURL(), "main", "", "", "bad", auth); err == nil {
		t.Fatal("expected invalid base SHA error")
	}
	if err := copies.EnsureCommitsHTTPS(ctx, remote.cloneURL(), "main", "", sha2, "", auth); err != nil {
		t.Fatalf("EnsureCommitsHTTPS(head only): %v", err)
	}
	if err := copies.EnsureCommitsHTTPS(ctx, remote.cloneURL(), "", "main", "", sha2, auth); err != nil {
		t.Fatalf("EnsureCommitsHTTPS(base only fast path): %v", err)
	}

	// Fresh Copies dir: direct SHA fetch without branch refs.
	directCopies := Copies{Dir: filepath.Join(t.TempDir(), "direct"), Locks: filepath.Join(t.TempDir(), "dlocks")}
	if err := directCopies.EnsureCommitsHTTPS(ctx, remote.cloneURL(), "", "", featSHA, "", auth); err != nil {
		t.Fatalf("EnsureCommitsHTTPS(direct single SHA): %v", err)
	}
	if err := directCopies.EnsureCommitsHTTPS(ctx, remote.cloneURL(), "", "", featSHA, sha2, auth); err != nil {
		t.Fatalf("EnsureCommitsHTTPS(direct pair): %v", err)
	}
	missingSHA := strings.Repeat("f", 40)
	missingCopies := Copies{Dir: filepath.Join(t.TempDir(), "missing"), Locks: filepath.Join(t.TempDir(), "mlocks")}
	if err := missingCopies.EnsureCommitsHTTPS(ctx, remote.cloneURL(), "", "", missingSHA, "", auth); err == nil {
		t.Fatal("expected missing SHA error")
	}
	// Refspec auth failure and refspec-exhaustion fallback to direct SHA fetch.
	badAuth, err := NewHTTPSAuth(remote.srv.URL, "wrong-"+"edge-token-999")
	if err != nil {
		t.Fatal(err)
	}
	if err := missingCopies.EnsureCommitsHTTPS(ctx, remote.cloneURL(), "main", "", sha2, "", badAuth); err == nil {
		t.Fatal("expected auth error in EnsureCommitsHTTPS")
	}
	fallbackCopies := Copies{Dir: filepath.Join(t.TempDir(), "fallback"), Locks: filepath.Join(t.TempDir(), "fblocks")}
	if err := fallbackCopies.EnsureCommitsHTTPS(ctx, remote.cloneURL(), "main", "", featSHA, "", auth); err != nil {
		t.Fatalf("EnsureCommitsHTTPS(refspec fallback to direct SHA): %v", err)
	}
	// Both commits already present shallow -> len(targets) == 0 unshallow path.
	shallowPairCopies := Copies{Dir: filepath.Join(t.TempDir(), "sp"), Locks: filepath.Join(t.TempDir(), "splocks")}
	if _, err := shallowPairCopies.FetchHTTPS(ctx, remote.cloneURL(), "main", auth); err != nil {
		t.Fatalf("FetchHTTPS(sp main): %v", err)
	}
	if _, err := shallowPairCopies.FetchHTTPS(ctx, remote.cloneURL(), "feat", auth); err != nil {
		t.Fatalf("FetchHTTPS(sp feat): %v", err)
	}
	if err := shallowPairCopies.EnsureCommitsHTTPS(ctx, remote.cloneURL(), "", "", featSHA, sha2, auth); err != nil {
		t.Fatalf("EnsureCommitsHTTPS(both already present shallow): %v", err)
	}
	if err := pinCommitDir(ctx, mirrorDir, missingSHA); err == nil {
		t.Fatal("expected pinCommitDir to fail for missing commit")
	}

	// Offline clone & lock error paths.
	slot := t.TempDir()
	r := Repo{GitDir: filepath.Join(slot, "git"), WorkTree: filepath.Join(slot, "work")}
	if err := copies.CloneOffline(ctx, "../bad", "https://github.com/o/r.git", "main", sha2, r); err == nil {
		t.Fatal("expected invalid mirror key error")
	}
	if err := copies.EnsureCommitOffline(ctx, "../bad", sha2, sha1, r); err == nil {
		t.Fatal("expected invalid mirror key error in EnsureCommitOffline")
	}
	if _, err := copies.PrepareMergeOffline(ctx, "../bad", sha2, sha1, "", nil, r); err == nil {
		t.Fatal("expected invalid mirror key error in PrepareMergeOffline")
	}
	if _, err := copies.PrepareSeedMergeOffline(ctx, "../bad", sha2, sha1, "", nil, r); err == nil {
		t.Fatal("expected invalid mirror key error in PrepareSeedMergeOffline")
	}
	if err := copies.CloneOffline(ctx, "missing-0123456789ab", "https://github.com/o/r.git", "main", sha2, r); err == nil {
		t.Fatal("expected missing mirror error")
	}
	if err := CloneOfflineFromDir(ctx, mirrorDir, "", "main", sha2, r); err == nil {
		t.Fatal("expected empty origin URL error")
	}
	if err := CloneOfflineFromDir(ctx, mirrorDir, "https://github.com/o/r.git", "", sha2, r); err == nil {
		t.Fatal("expected empty branch error")
	}
	if err := CloneOfflineFromDir(ctx, mirrorDir, "https://github.com/o/r.git", "main", "not-a-sha", r); err == nil {
		t.Fatal("expected invalid pinned SHA error")
	}
	if err := CloneOfflineFromDir(ctx, t.TempDir(), "https://github.com/o/r.git", "main", sha2, r); err == nil {
		t.Fatal("expected non-bare mirror error")
	}

	// CreateBundle and UnpackBundle error paths + non-shallow mirror bundle.
	bundleOut := filepath.Join(t.TempDir(), "out.bundle")
	if _, err := copies.CreateBundle(ctx, "../bad", []string{sha2}, bundleOut); err == nil {
		t.Fatal("expected invalid mirrorKey error in CreateBundle")
	}
	if _, err := copies.CreateBundle(ctx, "missing-0123456789ab", []string{sha2}, bundleOut); err == nil {
		t.Fatal("expected missing mirror error in CreateBundle")
	}
	if _, err := copies.CreateBundle(ctx, key, nil, bundleOut); err == nil {
		t.Fatal("expected empty commits error in CreateBundle")
	}
	if _, err := copies.CreateBundle(ctx, key, []string{"bad-sha"}, bundleOut); err == nil {
		t.Fatal("expected invalid SHA error in CreateBundle")
	}
	if _, err := copies.CreateBundle(ctx, key, []string{missingSHA}, bundleOut); err == nil {
		t.Fatal("expected missing pinned commit error in CreateBundle")
	}
	// directCopies was unshallowed by direct pair fetch, so CreateBundle returns nil shallow list.
	if sh, err := directCopies.CreateBundle(ctx, key, []string{"", featSHA, featSHA, sha2}, bundleOut); err != nil || len(sh) != 0 {
		t.Fatalf("CreateBundle(non-shallow) = (%v, %v), want (nil, nil)", sh, err)
	}
	directBare := filepath.Join(directCopies.Dir, key+".git")
	if err := os.WriteFile(filepath.Join(directBare, "shallow"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if sh, err := directCopies.CreateBundle(ctx, key, []string{sha2}, bundleOut); err != nil || len(sh) != 0 {
		t.Fatalf("CreateBundle(empty shallow) = (%v, %v), want (nil, nil)", sh, err)
	}
	if err := os.Remove(filepath.Join(directBare, "shallow")); err != nil {
		t.Fatal(err)
	}
	if err := UnpackBundle(ctx, bundleOut, []string{"not-a-sha"}, filepath.Join(t.TempDir(), "u1")); err == nil {
		t.Fatal("expected invalid shallow SHA error in UnpackBundle")
	}
	if err := UnpackBundle(ctx, filepath.Join(t.TempDir(), "missing.bundle"), nil, filepath.Join(t.TempDir(), "u2")); err == nil {
		t.Fatal("expected missing bundle error in UnpackBundle")
	}
	// A bundle with no refs/agy/commits/* refs is rejected.
	noPinsBundle := filepath.Join(t.TempDir(), "nopins.bundle")
	runGitIn(t, bare, "bundle", "create", noPinsBundle, "refs/heads/main")
	if err := UnpackBundle(ctx, noPinsBundle, nil, filepath.Join(t.TempDir(), "u3")); err == nil {
		t.Fatal("expected bundle without pinned commits to fail")
	}

	// PrepareMergeOfflineWithHeld and ensureMergeBaseOffline validation errors.
	if err := directCopies.CloneOffline(ctx, key, "https://github.com/o/r.git", "feat", featSHA, r); err != nil {
		t.Fatalf("CloneOffline: %v", err)
	}
	if _, err := r.PrepareMergeOffline(ctx, "", featSHA, sha2, "", nil); err == nil {
		t.Fatal("expected empty bareDir error")
	}
	if _, err := r.PrepareMergeOffline(ctx, mirrorDir, "bad", sha2, "", nil); err == nil {
		t.Fatal("expected invalid SHA error in PrepareMergeOffline")
	}
	if _, err := r.PrepareMergeOffline(ctx, t.TempDir(), featSHA, sha2, "", nil); err == nil {
		t.Fatal("expected non-bare dir error in PrepareMergeOffline")
	}
	if _, err := r.PrepareMergeOffline(ctx, mirrorDir, missingSHA, sha2, "", nil); err == nil {
		t.Fatal("expected incomplete merge-base error")
	}
	if _, err := r.PrepareMergeOffline(ctx, mirrorDir, missingSHA, strings.Repeat("e", 40), "", nil); err == nil {
		t.Fatal("expected missing pinned commits error")
	}
	if prep, err := r.PrepareMergeOfflineWithHeld(ctx, directBare, featSHA, sha2, filepath.Join(slot, "diffs"), nil, func(p string) bool { return p == "f.txt" }); err != nil || prep.MergeBase != sha1 {
		t.Fatalf("PrepareMergeOfflineWithHeld = (%+v, %v), want mergeBase=%s", prep, err, sha1)
	}
	// Fast path when merge-base is already complete in r.
	if err := r.EnsureCommitOffline(ctx, directBare, featSHA, sha2); err != nil {
		t.Fatalf("EnsureCommitOffline(fast path): %v", err)
	}
}

func TestHTTPSMirrorRecoveryAndErrorBranches(t *testing.T) {
	ctx := context.Background()
	bare, work := initBareRemoteWithHistory(t)
	sha1 := writeCommitAndPush(t, work, "main", "f.txt", "v1\n", "c1")
	sha2 := writeCommitAndPush(t, work, "main", "f.txt", "v2\n", "c2")
	runGitIn(t, work, "checkout", "-b", "feat", sha1)
	featSHA := writeCommitAndPush(t, work, "feat", "feat.txt", "f1\n", "f1")

	token := "recover-" + "token-444555666"
	remote := newSmartHTTPServer(t, bare, token)
	auth, err := NewHTTPSAuth(remote.srv.URL, token)
	if err != nil {
		t.Fatal(err)
	}
	key := CopyName(remote.cloneURL())

	notADir := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(notADir, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. FetchHTTPS recovery when second remoteHeadHTTPS fails after first attempt fails.
	recCopies := Copies{Dir: filepath.Join(t.TempDir(), "rec"), Locks: filepath.Join(t.TempDir(), "reclocks")}
	recCopies.between = func(step, dir string) {
		if step == "fetch" {
			runGitIn(t, "", "--git-dir="+dir, "update-ref", "-d", "refs/heads/main")
			remote.setRedirectTarget("http://127.0.0.1:1/fail")
		}
	}
	if _, err := recCopies.FetchHTTPS(ctx, remote.cloneURL(), "main", auth); err == nil {
		t.Fatal("expected second remoteHeadHTTPS failure during FetchHTTPS recovery")
	}
	remote.setRedirectTarget("")
	recCopies.between = nil

	// 2. hardenCopy error (config replaced by a non-empty directory):
	//    - lockOfflineCopy fails via hardenCopy
	//    - FetchHTTPS and EnsureCommitsHTTPS recover by rebuilding the copy afresh
	hardenCopies := Copies{Dir: filepath.Join(t.TempDir(), "harden"), Locks: filepath.Join(t.TempDir(), "hlocks")}
	if _, err := hardenCopies.FetchHTTPS(ctx, remote.cloneURL(), "main", auth); err != nil {
		t.Fatalf("FetchHTTPS(seed harden): %v", err)
	}
	hardenDir := filepath.Join(hardenCopies.Dir, key+".git")
	makeBadConfig := func() {
		cfgPath := filepath.Join(hardenDir, "config")
		if err := os.Remove(cfgPath); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(cfgPath, "blocker"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	makeBadConfig()
	slot := t.TempDir()
	r := Repo{GitDir: filepath.Join(slot, "git"), WorkTree: filepath.Join(slot, "work")}
	if err := hardenCopies.CloneOffline(ctx, key, "https://github.com/o/r.git", "main", sha2, r); err == nil {
		t.Fatal("expected hardenCopy error in CloneOffline")
	}
	if got, err := hardenCopies.FetchHTTPS(ctx, remote.cloneURL(), "main", auth); err != nil || got != sha2 {
		t.Fatalf("FetchHTTPS(recover from bad config) = (%s, %v), want %s", got, err, sha2)
	}
	makeBadConfig()
	if err := hardenCopies.EnsureCommitsHTTPS(ctx, remote.cloneURL(), "feat", "main", featSHA, sha2, auth); err != nil {
		t.Fatalf("EnsureCommitsHTTPS(recover from bad config): %v", err)
	}

	// 3. lockOfflineCopy ensureDir, lock, and isCopy error paths.
	badDirCopies := Copies{Dir: notADir, Locks: filepath.Join(t.TempDir(), "bl1")}
	if err := badDirCopies.CloneOffline(ctx, key, "https://github.com/o/r.git", "main", sha2, r); err == nil {
		t.Fatal("expected ensureDir error in CloneOffline")
	}
	badLockCopies := Copies{Dir: filepath.Join(t.TempDir(), "bd2"), Locks: notADir}
	if err := badLockCopies.CloneOffline(ctx, key, "https://github.com/o/r.git", "main", sha2, r); err == nil {
		t.Fatal("expected lock error in CloneOffline")
	}
	if os.Geteuid() != 0 {
		noPermCopies := Copies{Dir: filepath.Join(t.TempDir(), "noperm"), Locks: filepath.Join(t.TempDir(), "nplocks")}
		noPermDir := filepath.Join(noPermCopies.Dir, key+".git")
		if err := os.MkdirAll(noPermDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(noPermDir, 0o000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(noPermDir, 0o700) })
		if err := noPermCopies.CloneOffline(ctx, key, "https://github.com/o/r.git", "main", sha2, r); err == nil {
			t.Fatal("expected isCopy permission error in CloneOffline")
		}
	}

	// 4. CloneOfflineFromDir and ensureMergeBaseOffline error paths + same-SHA dedup.
	enotdirBare := filepath.Join(notADir, "mirror.git")
	if err := CloneOfflineFromDir(ctx, enotdirBare, "https://github.com/o/r.git", "main", sha2, r); err == nil {
		t.Fatal("expected isCopy error in CloneOfflineFromDir")
	}
	badRepo := Repo{GitDir: filepath.Join(notADir, "git"), WorkTree: filepath.Join(notADir, "work")}
	if err := CloneOfflineFromDir(ctx, hardenDir, "https://github.com/o/r.git", "main", sha2, badRepo); err == nil {
		t.Fatal("expected git init error in CloneOfflineFromDir")
	}
	if _, err := r.PrepareMergeOffline(ctx, enotdirBare, featSHA, sha2, "", nil); err == nil {
		t.Fatal("expected isCopy error in PrepareMergeOffline")
	}

	sameSlot := t.TempDir()
	rSame := Repo{GitDir: filepath.Join(sameSlot, "git"), WorkTree: filepath.Join(sameSlot, "work")}
	if err := hardenCopies.CloneOffline(ctx, key, "https://github.com/o/r.git", "main", sha2, rSame); err != nil {
		t.Fatalf("CloneOffline(same): %v", err)
	}
	if err := rSame.EnsureCommitOffline(ctx, hardenDir, featSHA, featSHA); err != nil {
		t.Fatalf("EnsureCommitOffline(same SHA): %v", err)
	}

	// Corrupt a bare copy's loose tree object while keeping the commit object readable so
	// commitMatchesRefDir passes but file:// upload-pack fails in CloneOfflineFromDir and EnsureCommitOffline.
	brokenCopies := Copies{Dir: filepath.Join(t.TempDir(), "broken"), Locks: filepath.Join(t.TempDir(), "brlocks")}
	if _, err := brokenCopies.FetchHTTPS(ctx, remote.cloneURL(), "main", auth); err != nil {
		t.Fatalf("FetchHTTPS(broken): %v", err)
	}
	brokenDir := filepath.Join(brokenCopies.Dir, key+".git")
	treeSHA := runGitIn(t, "", "--git-dir="+brokenDir, "rev-parse", sha2+"^{tree}")
	packDir := filepath.Join(brokenDir, "objects", "pack")
	if packs, _ := filepath.Glob(filepath.Join(packDir, "*.pack")); len(packs) > 0 {
		packData := make([][]byte, 0, len(packs))
		for _, p := range packs {
			raw, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			packData = append(packData, raw)
		}
		if entries, err := os.ReadDir(packDir); err == nil {
			for _, e := range entries {
				if err := os.Remove(filepath.Join(packDir, e.Name())); err != nil {
					t.Fatal(err)
				}
			}
		}
		for _, raw := range packData {
			cmd := exec.CommandContext(ctx, "git", "--git-dir="+brokenDir, "unpack-objects")
			cmd.Env = testEnv()
			cmd.Stdin = bytes.NewReader(raw)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("unpack-objects: %v\n%s", err, out)
			}
		}
	}
	treeObj := filepath.Join(brokenDir, "objects", treeSHA[:2], treeSHA[2:])
	if err := os.Remove(treeObj); err != nil {
		t.Fatalf("remove tree object %s: %v", treeObj, err)
	}
	brokenSlot := t.TempDir()
	rBroken := Repo{GitDir: filepath.Join(brokenSlot, "git"), WorkTree: filepath.Join(brokenSlot, "work")}
	if err := CloneOfflineFromDir(ctx, brokenDir, "https://github.com/o/r.git", "main", sha2, rBroken); err == nil {
		t.Fatal("expected fetch error in CloneOfflineFromDir for missing tree object")
	}
	brokenMergeSlot := t.TempDir()
	rBrokenMerge := Repo{GitDir: filepath.Join(brokenMergeSlot, "git"), WorkTree: filepath.Join(brokenMergeSlot, "work")}
	if err := hardenCopies.CloneOffline(ctx, key, "https://github.com/o/r.git", "feat", featSHA, rBrokenMerge); err != nil {
		t.Fatalf("CloneOffline(feat): %v", err)
	}
	if err := rBrokenMerge.EnsureCommitOffline(ctx, brokenDir, sha2, featSHA); err == nil {
		t.Fatal("expected fetch error in EnsureCommitOffline for missing tree object")
	}

	// 5. CreateBundle, UnpackBundle, tryCompleteMergeBaseDir, commitPresentDir, and isShallowDir error paths.
	if _, err := hardenCopies.CreateBundle(ctx, key, []string{sha2}, filepath.Join(notADir, "out.bundle")); err == nil {
		t.Fatal("expected git bundle create error")
	}
	shallowPath := filepath.Join(hardenDir, "shallow")
	_ = os.Remove(shallowPath)
	if err := os.WriteFile(shallowPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if mb, ok := tryCompleteMergeBaseDir(ctx, hardenDir, featSHA, sha2); !ok || mb != sha1 {
		t.Fatalf("tryCompleteMergeBaseDir(empty shallow) = (%s, %v), want (%s, true)", mb, ok, sha1)
	}
	if err := os.Remove(shallowPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(shallowPath, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := hardenCopies.CreateBundle(ctx, key, []string{sha2}, filepath.Join(t.TempDir(), "s.bundle")); err == nil {
		t.Fatal("expected shallow read error in CreateBundle")
	}
	if _, ok := tryCompleteMergeBaseDir(ctx, hardenDir, featSHA, sha2); ok {
		t.Fatal("expected tryCompleteMergeBaseDir to fail when shallow is a directory")
	}
	if err := os.Remove(shallowPath); err != nil {
		t.Fatal(err)
	}

	validBundle := filepath.Join(t.TempDir(), "valid.bundle")
	if _, err := hardenCopies.CreateBundle(ctx, key, []string{sha2}, validBundle); err != nil {
		t.Fatalf("CreateBundle(valid): %v", err)
	}
	if err := UnpackBundle(ctx, validBundle, nil, filepath.Join(notADir, "dst")); err == nil {
		t.Fatal("expected RemoveAll error in UnpackBundle")
	}
	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	if err := UnpackBundle(canceledCtx, validBundle, nil, filepath.Join(t.TempDir(), "canceled")); err == nil {
		t.Fatal("expected canceled prepare error in UnpackBundle")
	}
	unpackedMissingShallow := filepath.Join(t.TempDir(), "unpacked-missing-shallow")
	if err := UnpackBundle(ctx, validBundle, []string{strings.Repeat("d", 40)}, unpackedMissingShallow); err != nil {
		t.Fatalf("UnpackBundle(absent shallow SHA): %v", err)
	}
	if _, err := os.Stat(filepath.Join(unpackedMissingShallow, "shallow")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected no shallow file for absent shallow SHA, stat err = %v", err)
	}

	if commitPresentDir(ctx, hardenDir, "not-a-sha") {
		t.Fatal("commitPresentDir accepted invalid SHA")
	}
	if _, err := isShallowDir(ctx, t.TempDir()); err == nil {
		t.Fatal("expected isShallowDir error on non-git dir")
	}
}

func TestHTTPSMirrorPreservesPinsAndMergeAncestry(t *testing.T) {
	ctx := context.Background()
	bare, work := initBareRemoteWithHistory(t)
	writeCommitAndPush(t, work, "main", "base.txt", "m0\n", "m0")
	writeCommitAndPush(t, work, "main", "base.txt", "m1\n", "m1")
	mergeBaseSHA := writeCommitAndPush(t, work, "main", "shared.txt", "common\n", "mb")

	runGitIn(t, work, "checkout", "-b", "feat", mergeBaseSHA)
	writeCommitAndPush(t, work, "feat", "feat.txt", "f1\n", "f1")
	headSHA := writeCommitAndPush(t, work, "feat", "feat.txt", "f2\n", "f2")

	runGitIn(t, work, "checkout", "main")
	baseSHA := writeCommitAndPush(t, work, "main", "main.txt", "m2\n", "m2")

	token := "preserve-" + "token-11223344"
	remote := newSmartHTTPServer(t, bare, token)
	auth, err := NewHTTPSAuth(remote.srv.URL, token)
	if err != nil {
		t.Fatal(err)
	}
	copies := Copies{Dir: filepath.Join(t.TempDir(), "copies"), Locks: filepath.Join(t.TempDir(), "locks")}
	key := CopyName(remote.cloneURL())
	mirrorDir := filepath.Join(copies.Dir, key+".git")

	// 1. EnsureCommitsHTTPS pins headSHA and baseSHA with complete merge-base.
	if err := copies.EnsureCommitsHTTPS(ctx, remote.cloneURL(), "feat", "main", headSHA, baseSHA, auth); err != nil {
		t.Fatalf("EnsureCommitsHTTPS: %v", err)
	}

	// 2. A subsequent FetchHTTPS for main (still at baseSHA) must NOT mark baseSHA
	// shallow or sever the merge-base needed by queued offline merges.
	if got, err := copies.FetchHTTPS(ctx, remote.cloneURL(), "main", auth); err != nil || got != baseSHA {
		t.Fatalf("FetchHTTPS(main at baseSHA) = (%s, %v), want %s", got, err, baseSHA)
	}
	if mb, ok := tryCompleteMergeBaseDir(ctx, mirrorDir, headSHA, baseSHA); !ok || mb != mergeBaseSHA {
		t.Fatalf("merge-base after FetchHTTPS(main) = (%s, %v), want (%s, true)", mb, ok, mergeBaseSHA)
	}

	// Advance main and fetch again; also run single-SHA EnsureCommitsHTTPS.
	nextMainSHA := writeCommitAndPush(t, work, "main", "main.txt", "m3\n", "m3")
	if got, err := copies.FetchHTTPS(ctx, remote.cloneURL(), "main", auth); err != nil || got != nextMainSHA {
		t.Fatalf("FetchHTTPS(main advanced) = (%s, %v), want %s", got, err, nextMainSHA)
	}
	if err := copies.EnsureCommitsHTTPS(ctx, remote.cloneURL(), "", "main", "", nextMainSHA, auth); err != nil {
		t.Fatalf("EnsureCommitsHTTPS(nextMainSHA): %v", err)
	}
	if mb, ok := tryCompleteMergeBaseDir(ctx, mirrorDir, headSHA, baseSHA); !ok || mb != mergeBaseSHA {
		t.Fatalf("merge-base after advancing main = (%s, %v), want (%s, true)", mb, ok, mergeBaseSHA)
	}

	// 3. Transient fetch failure / branch-tip mismatch / missing SHA must NOT
	// delete the live mirror or drop existing queued task pins.
	badAuth, err := NewHTTPSAuth(remote.srv.URL, "wrong-"+"preserve-token")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := copies.FetchHTTPS(ctx, remote.cloneURL(), "main", badAuth); err == nil {
		t.Fatal("expected auth failure in FetchHTTPS")
	}
	if err := copies.EnsureCommitsHTTPS(ctx, remote.cloneURL(), "", "", strings.Repeat("e", 40), "", auth); err == nil {
		t.Fatal("expected missing SHA failure in EnsureCommitsHTTPS")
	}
	tipMismatchOnce := false
	copies.between = func(step, dir string) {
		if step == "fetch" && !tipMismatchOnce {
			tipMismatchOnce = true
			runGitIn(t, "", "--git-dir="+dir, "update-ref", "refs/heads/main", baseSHA)
		}
	}
	if got, err := copies.FetchHTTPS(ctx, remote.cloneURL(), "main", auth); err != nil || got != nextMainSHA {
		t.Fatalf("FetchHTTPS(tip mismatch in-place retry) = (%s, %v), want %s", got, err, nextMainSHA)
	}
	copies.between = nil

	slot := t.TempDir()
	r := Repo{GitDir: filepath.Join(slot, "git"), WorkTree: filepath.Join(slot, "work")}
	if err := copies.CloneOffline(ctx, key, "https://github.com/o/r.git", "feat", headSHA, r); err != nil {
		t.Fatalf("CloneOffline(headSHA after transient failures): %v", err)
	}
	if prep, err := copies.PrepareMergeOffline(ctx, key, headSHA, baseSHA, filepath.Join(slot, "diffs"), nil, r); err != nil || prep.MergeBase != mergeBaseSHA {
		t.Fatalf("PrepareMergeOffline = (%+v, %v), want MergeBase=%s", prep, err, mergeBaseSHA)
	}

	// 4. Rebuild after mirror damage (config replaced by a directory) restores
	// existing loose and packed-refs pins (ignoring stale unfetchable pins) and
	// preserves merge-base history.
	staleSHA := strings.Repeat("d", 40)
	packedRefs := filepath.Join(mirrorDir, "packed-refs")
	packedContent := fmt.Sprintf("# pack-refs with: peeled\n%s refs/agy/commits/%s\n%s refs/agy/commits/%s\n", headSHA, headSHA, staleSHA, staleSHA)
	if err := os.WriteFile(packedRefs, []byte(packedContent), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(filepath.Join(mirrorDir, "refs", "agy", "commits", headSHA))
	cfgPath := filepath.Join(mirrorDir, "config")
	if err := os.Remove(cfgPath); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(cfgPath, "blocker"), 0o700); err != nil {
		t.Fatal(err)
	}
	if got, err := copies.FetchHTTPS(ctx, remote.cloneURL(), "main", auth); err != nil || got != nextMainSHA {
		t.Fatalf("FetchHTTPS(damaged rebuild) = (%s, %v), want %s", got, err, nextMainSHA)
	}
	if mb, ok := tryCompleteMergeBaseDir(ctx, mirrorDir, headSHA, baseSHA); !ok || mb != mergeBaseSHA {
		t.Fatalf("merge-base after damaged rebuild = (%s, %v), want (%s, true)", mb, ok, mergeBaseSHA)
	}
	slot2 := t.TempDir()
	r2 := Repo{GitDir: filepath.Join(slot2, "git"), WorkTree: filepath.Join(slot2, "work")}
	if err := copies.CloneOffline(ctx, key, "https://github.com/o/r.git", "feat", headSHA, r2); err != nil {
		t.Fatalf("CloneOffline(headSHA after damaged rebuild): %v", err)
	}
	if _, err := copies.CreateBundle(ctx, key, []string{headSHA, baseSHA}, filepath.Join(t.TempDir(), "rebuilt.bundle")); err != nil {
		t.Fatalf("CreateBundle after damaged rebuild: %v", err)
	}

	// 5. replaceDir on non-existent dst succeeds cleanly.
	srcDir := filepath.Join(t.TempDir(), "src")
	dstDir := filepath.Join(t.TempDir(), "dst")
	if err := os.MkdirAll(srcDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := replaceDir(srcDir, dstDir); err != nil {
		t.Fatalf("replaceDir(new dst): %v", err)
	}
	if _, err := os.Stat(dstDir); err != nil {
		t.Fatalf("dst missing after replaceDir: %v", err)
	}
}

func TestHTTPSOperationsEnforceDeadlineAndLowSpeedArgs(t *testing.T) {
	if !slices.Contains(httpsFetchArgs, "http.lowSpeedLimit=1000") || !slices.Contains(httpsFetchArgs, "http.lowSpeedTime=60") {
		t.Fatalf("httpsFetchArgs = %v, want lowSpeedLimit and lowSpeedTime", httpsFetchArgs)
	}

	done := make(chan struct{})
	stalled := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-done:
		}
	}))
	t.Cleanup(func() {
		close(done)
		stalled.Close()
	})

	if got := (Copies{}).remoteHeadTimeout(); got != defaultHTTPSRemoteHeadTimeout {
		t.Fatalf("default remoteHeadTimeout = %s, want %s", got, defaultHTTPSRemoteHeadTimeout)
	}
	if got := (Copies{}).fetchTimeout(); got != defaultHTTPSFetchTimeout {
		t.Fatalf("default fetchTimeout = %s, want %s", got, defaultHTTPSFetchTimeout)
	}

	token := "timeout-" + "token-123456"
	auth, err := NewHTTPSAuth(stalled.URL, token)
	if err != nil {
		t.Fatal(err)
	}
	cloneURL := stalled.URL + "/owner/repo.git"
	copies := Copies{
		Dir:                    filepath.Join(t.TempDir(), "copies"),
		Locks:                  filepath.Join(t.TempDir(), "locks"),
		httpsRemoteHeadTimeout: 250 * time.Millisecond,
		httpsFetchTimeout:      300 * time.Millisecond,
	}

	start := time.Now()
	if _, err := remoteHeadHTTPS(context.Background(), cloneURL, "main", auth, 250*time.Millisecond); err == nil {
		t.Fatal("remoteHeadHTTPS against stalled origin succeeded; want timeout error")
	} else if strings.Contains(err.Error(), token) {
		t.Fatal("remoteHeadHTTPS timeout error leaked token")
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("remoteHeadHTTPS took %s against stalled origin", elapsed)
	}

	reachCtx, reachCancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer reachCancel()
	if err := ReachHTTPS(reachCtx, cloneURL, "main", auth); err == nil {
		t.Fatal("ReachHTTPS against stalled origin succeeded; want timeout error")
	} else if strings.Contains(err.Error(), token) {
		t.Fatal("ReachHTTPS timeout error leaked token")
	}

	start = time.Now()
	if _, err := copies.FetchHTTPS(context.Background(), cloneURL, "main", auth); err == nil {
		t.Fatal("FetchHTTPS against stalled origin succeeded; want timeout error")
	} else if strings.Contains(err.Error(), token) {
		t.Fatal("FetchHTTPS timeout error leaked token")
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("FetchHTTPS took %s against stalled origin", elapsed)
	}

	start = time.Now()
	if err := copies.EnsureCommitsHTTPS(context.Background(), cloneURL, "feat", "main", strings.Repeat("a", 40), strings.Repeat("b", 40), auth); err == nil {
		t.Fatal("EnsureCommitsHTTPS against stalled origin succeeded; want timeout error")
	} else if strings.Contains(err.Error(), token) {
		t.Fatal("EnsureCommitsHTTPS timeout error leaked token")
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("EnsureCommitsHTTPS took %s against stalled origin", elapsed)
	}
}
