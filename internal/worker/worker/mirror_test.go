package worker

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jkjamies/agy-sdlc/internal/platform/gitx"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/proc"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/worker/run"
)

type stubMirrorQueue struct {
	Queue
	fetchFn func(claim, dstPath string) ([]string, error)
}

func (s stubMirrorQueue) FetchMirror(claim, dstPath string) ([]string, error) {
	return s.fetchFn(claim, dstPath)
}

func workerMirrorGitEnv() []string {
	return proc.CleanEnv("GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0", "GIT_ALLOW_PROTOCOL=file")
}

func runWorkerMirrorGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(context.Background(), "git", args...)
	cmd.Env = workerMirrorGitEnv()
	if dir != "" {
		cmd.Dir = dir
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func newWorkerSmartHTTP(t *testing.T, bareDir, token string) *httptest.Server {
	t.Helper()
	wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+token))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != wantAuth {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/info/refs") && r.URL.Query().Get("service") == "git-upload-pack":
			cmd := exec.CommandContext(r.Context(), "git", "upload-pack", "--stateless-rpc", "--advertise-refs", bareDir)
			cmd.Env = workerMirrorGitEnv()
			out, err := cmd.Output()
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/x-git-upload-pack-advertisement")
			_, _ = io.WriteString(w, "001e# service=git-upload-pack\n0000")
			_, _ = w.Write(out)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/git-upload-pack"):
			cmd := exec.CommandContext(r.Context(), "git", "upload-pack", "--stateless-rpc", bareDir)
			cmd.Env = workerMirrorGitEnv()
			cmd.Stdin = r.Body
			var out bytes.Buffer
			cmd.Stdout = &out
			if err := cmd.Run(); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/x-git-upload-pack-result")
			_, _ = w.Write(out.Bytes())
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestConfigureMirrorDepsSharedAndSocketModes(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	bare := filepath.Join(root, "remote.git")
	work := filepath.Join(root, "work")
	runWorkerMirrorGit(t, "", "init", "--bare", "--initial-branch=main", bare)
	runWorkerMirrorGit(t, "", "clone", bare, work)
	runWorkerMirrorGit(t, work, "config", "user.name", "Test")
	runWorkerMirrorGit(t, work, "config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(work, "a.txt"), []byte("base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runWorkerMirrorGit(t, work, "add", "a.txt")
	runWorkerMirrorGit(t, work, "commit", "-m", "base")
	runWorkerMirrorGit(t, work, "push", "origin", "main")
	seedSHA := runWorkerMirrorGit(t, work, "rev-parse", "HEAD")

	runWorkerMirrorGit(t, work, "checkout", "-b", "agy/W-1")
	if err := os.WriteFile(filepath.Join(work, "f.txt"), []byte("feat\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runWorkerMirrorGit(t, work, "add", "f.txt")
	runWorkerMirrorGit(t, work, "commit", "-m", "feat")
	runWorkerMirrorGit(t, work, "push", "origin", "agy/W-1")
	headSHA := runWorkerMirrorGit(t, work, "rev-parse", "HEAD")

	runWorkerMirrorGit(t, work, "checkout", "main")
	if err := os.WriteFile(filepath.Join(work, "m.txt"), []byte("main2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runWorkerMirrorGit(t, work, "add", "m.txt")
	runWorkerMirrorGit(t, work, "commit", "-m", "main2")
	runWorkerMirrorGit(t, work, "push", "origin", "main")
	mainSHA := runWorkerMirrorGit(t, work, "rev-parse", "HEAD")

	tok := "worker-" + "mirror-secret-123"
	srv := newWorkerSmartHTTP(t, bare, tok)
	cloneURL := srv.URL + "/owner/repo.git"
	auth, err := gitx.NewHTTPSAuth(srv.URL, tok)
	if err != nil {
		t.Fatal(err)
	}

	ly, err := layout.New(filepath.Join(root, "w-work"), filepath.Join(root, "w-state"))
	if err != nil {
		t.Fatal(err)
	}
	w := Worker{Layout: ly}
	copies := gitx.Copies{Dir: filepath.Join(ly.State, "copies"), Locks: w.locks()}
	if err := copies.EnsureCommitsHTTPS(ctx, cloneURL, "agy/W-1", "main", headSHA, mainSHA, auth); err != nil {
		t.Fatal(err)
	}
	if err := copies.EnsureCommitsHTTPS(ctx, cloneURL, "", "main", seedSHA, mainSHA, auth); err != nil {
		t.Fatal(err)
	}
	key := gitx.CopyName(cloneURL)

	// 1. Shared-user offline mode (copies/).
	t.Setenv("SSH_AUTH_SOCK", "")
	tkResolve := task.Task{
		ID:        "W-1",
		Kind:      task.KindResolve,
		Repo:      "repo",
		BaseRef:   "main",
		MirrorKey: key,
		PR:        &task.PullRequest{Number: 1, HeadRef: "agy/W-1", HeadSHA: headSHA, BaseSHA: mainSHA, Round: 1},
	}
	var sharedDeps run.Deps
	cleanShared, err := w.configureMirrorDeps(ctx, nil, "", tkResolve, &sharedDeps)
	if err != nil {
		t.Fatalf("configureMirrorDeps(shared): %v", err)
	}
	defer cleanShared()

	slot1 := t.TempDir()
	r1 := gitx.Repo{GitDir: filepath.Join(slot1, "git"), WorkTree: filepath.Join(slot1, "work")}
	if err := sharedDeps.Clone(ctx, "https://github.com/owner/repo.git", "agy/W-1", r1); err != nil {
		t.Fatalf("shared offline Clone: %v", err)
	}
	if _, err := sharedDeps.PrepareMerge(ctx, cloneURL, "agy/W-1", "main", headSHA, mainSHA, filepath.Join(slot1, "diffs"), nil, r1); err != nil {
		t.Fatalf("shared offline PrepareMerge: %v", err)
	}
	// Shared-user EnsureCommit and PrepareSeedMerge callbacks.
	tkSharedNew := task.Task{
		ID:          "W-1S",
		Kind:        task.KindNew,
		Repo:        "repo",
		BaseRef:     "main",
		BaseSHA:     mainSHA,
		SeedBaseSHA: seedSHA,
		Resume:      true,
		MirrorKey:   key,
	}
	var sharedNewDeps run.Deps
	cleanSharedNew, err := w.configureMirrorDeps(ctx, nil, "", tkSharedNew, &sharedNewDeps)
	if err != nil {
		t.Fatalf("configureMirrorDeps(shared new): %v", err)
	}
	defer cleanSharedNew()
	slot1Seed := t.TempDir()
	r1Seed := gitx.Repo{GitDir: filepath.Join(slot1Seed, "git"), WorkTree: filepath.Join(slot1Seed, "work")}
	if err := sharedNewDeps.Clone(ctx, "https://github.com/owner/repo.git", "main", r1Seed); err != nil {
		t.Fatalf("shared offline Clone(main): %v", err)
	}
	if err := sharedNewDeps.EnsureCommit(ctx, cloneURL, "main", seedSHA, mainSHA, r1Seed); err != nil {
		t.Fatalf("shared offline EnsureCommit: %v", err)
	}
	patchPath1 := filepath.Join(slot1Seed, "seed.patch")
	seedPatch := "diff --git a/seed.txt b/seed.txt\nnew file mode 100644\nindex 0000000..ce01362\n--- /dev/null\n+++ b/seed.txt\n@@ -0,0 +1 @@\n+hello\n"
	if err := os.WriteFile(patchPath1, []byte(seedPatch), 0o600); err != nil {
		t.Fatal(err)
	}
	_, seedCommit1, err := r1Seed.CommitPatch(ctx, seedSHA, patchPath1)
	if err != nil {
		t.Fatalf("CommitPatch(shared): %v", err)
	}
	if _, err := sharedNewDeps.PrepareSeedMerge(ctx, cloneURL, "main", seedCommit1, mainSHA, filepath.Join(slot1Seed, "diffs"), nil, r1Seed); err != nil {
		t.Fatalf("shared offline PrepareSeedMerge: %v", err)
	}

	// 2. Two-user socket mode (MirrorQueue bundle streaming + shallow unpack).
	wRemoteLayout, err := layout.New(filepath.Join(root, "r-work"), filepath.Join(root, "r-state"))
	if err != nil {
		t.Fatal(err)
	}
	wRemote := Worker{Layout: wRemoteLayout}
	mq := stubMirrorQueue{
		fetchFn: func(_ string, dstPath string) ([]string, error) {
			return copies.CreateBundle(ctx, key, []string{headSHA, mainSHA, seedSHA}, dstPath)
		},
	}
	tkNew := task.Task{
		ID:          "W-2",
		Kind:        task.KindNew,
		Repo:        "repo",
		BaseRef:     "main",
		BaseSHA:     mainSHA,
		SeedBaseSHA: seedSHA,
		Resume:      true,
		MirrorKey:   key,
	}
	var remoteDeps run.Deps
	cleanRemote, err := wRemote.configureMirrorDeps(ctx, mq, "w-2-0000000000000000000.json", tkNew, &remoteDeps)
	if err != nil {
		t.Fatalf("configureMirrorDeps(socket): %v", err)
	}
	defer cleanRemote()

	slot2 := t.TempDir()
	r2 := gitx.Repo{GitDir: filepath.Join(slot2, "git"), WorkTree: filepath.Join(slot2, "work")}
	if err := remoteDeps.Clone(ctx, "https://github.com/owner/repo.git", "main", r2); err != nil {
		t.Fatalf("socket offline Clone: %v", err)
	}
	if err := remoteDeps.EnsureCommit(ctx, cloneURL, "main", seedSHA, mainSHA, r2); err != nil {
		t.Fatalf("socket offline EnsureCommit: %v", err)
	}
	patchPath2 := filepath.Join(slot2, "seed.patch")
	if err := os.WriteFile(patchPath2, []byte(seedPatch), 0o600); err != nil {
		t.Fatal(err)
	}
	_, seedCommit2, err := r2.CommitPatch(ctx, seedSHA, patchPath2)
	if err != nil {
		t.Fatalf("CommitPatch(socket): %v", err)
	}
	if _, err := remoteDeps.PrepareSeedMerge(ctx, cloneURL, "main", seedCommit2, mainSHA, filepath.Join(slot2, "diffs"), nil, r2); err != nil {
		t.Fatalf("socket offline PrepareSeedMerge: %v", err)
	}
	slot2Resolve := t.TempDir()
	r2Res := gitx.Repo{GitDir: filepath.Join(slot2Resolve, "git"), WorkTree: filepath.Join(slot2Resolve, "work")}
	var remoteResDeps run.Deps
	cleanRemoteRes, err := wRemote.configureMirrorDeps(ctx, mq, "w-2r-0000000000000000000.json", tkResolve, &remoteResDeps)
	if err != nil {
		t.Fatalf("configureMirrorDeps(socket resolve): %v", err)
	}
	defer cleanRemoteRes()
	if err := remoteResDeps.Clone(ctx, "https://github.com/owner/repo.git", "agy/W-1", r2Res); err != nil {
		t.Fatalf("socket offline Clone(resolve): %v", err)
	}
	if _, err := remoteResDeps.PrepareMerge(ctx, cloneURL, "agy/W-1", "main", headSHA, mainSHA, filepath.Join(slot2Resolve, "diffs"), nil, r2Res); err != nil {
		t.Fatalf("socket offline PrepareMerge: %v", err)
	}

	// Socket fetch error and corrupt bundle unpack error fail closed.
	mqFail := stubMirrorQueue{
		fetchFn: func(_, _ string) ([]string, error) {
			return nil, errors.New("socket down")
		},
	}
	if _, err := wRemote.configureMirrorDeps(ctx, mqFail, "w-fail-0000000000000000000.json", tkNew, &remoteDeps); err == nil {
		t.Fatal("expected socket fetch error")
	}
	mqCorrupt := stubMirrorQueue{
		fetchFn: func(_ string, dstPath string) ([]string, error) {
			return nil, os.WriteFile(dstPath, []byte("not-a-bundle"), 0o600)
		},
	}
	if _, err := wRemote.configureMirrorDeps(ctx, mqCorrupt, "w-bad-0000000000000000000.json", tkNew, &remoteDeps); err == nil {
		t.Fatal("expected unpack error for corrupt bundle")
	}

	// 3. Unmirrored task preserves default Copies.Clone fallback.
	var plainDeps run.Deps
	cleanPlain, err := w.configureMirrorDeps(ctx, Local{Dir: queue.Dir{}}, "", task.Task{ID: "W-3", Kind: task.KindNew}, &plainDeps)
	if err != nil || plainDeps.Clone == nil || plainDeps.EnsureCommit != nil {
		t.Fatalf("configureMirrorDeps(plain) = (%v, clone=%v, ensure=%v)", err, plainDeps.Clone != nil, plainDeps.EnsureCommit != nil)
	}
	cleanPlain()

	// 4. Missing pinned SHA on mirrored task fails closed.
	if _, err := w.configureMirrorDeps(ctx, nil, "", task.Task{ID: "W-4", Kind: task.KindNew, MirrorKey: key}, &plainDeps); err == nil {
		t.Fatal("expected error for mirrored new task without BaseSHA")
	}
	if _, err := w.configureMirrorDeps(ctx, nil, "", task.Task{ID: "W-5", Kind: task.KindResolve, MirrorKey: key}, &plainDeps); err == nil {
		t.Fatal("expected error for mirrored resolve task without PR.HeadSHA")
	}
}
