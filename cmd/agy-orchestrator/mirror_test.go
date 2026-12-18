package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/doctor"
	"github.com/jkjamies/agy-sdlc/internal/platform/app"
	"github.com/jkjamies/agy-sdlc/internal/platform/gitx"
	"github.com/jkjamies/agy-sdlc/internal/platform/proc"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

func mirrorGitEnv() []string {
	return proc.CleanEnv("GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0", "GIT_ALLOW_PROTOCOL=file")
}

func newTestSmartHTTP(t *testing.T, bareDir, token string) *httptest.Server {
	t.Helper()
	wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+token))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != wantAuth {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/info/refs") && r.URL.Query().Get("service") == "git-upload-pack":
			cmd := exec.CommandContext(r.Context(), "git", "-c", "uploadpack.allowAnySHA1InWant=true", "upload-pack", "--stateless-rpc", "--advertise-refs", bareDir)
			cmd.Env = mirrorGitEnv()
			if proto := r.Header.Get("Git-Protocol"); proto != "" {
				cmd.Env = append(cmd.Env, "GIT_PROTOCOL="+proto)
			}
			proc.Group(cmd, 5*time.Second)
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
			cmd := exec.CommandContext(r.Context(), "git", "-c", "uploadpack.allowAnySHA1InWant=true", "upload-pack", "--stateless-rpc", bareDir)
			cmd.Env = mirrorGitEnv()
			if proto := r.Header.Get("Git-Protocol"); proto != "" {
				cmd.Env = append(cmd.Env, "GIT_PROTOCOL="+proto)
			}
			cmd.Stdin = body
			proc.Group(cmd, 5*time.Second)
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
	t.Cleanup(srv.Close)
	return srv
}

func runMirrorGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Env = mirrorGitEnv()
	if dir != "" {
		cmd.Dir = dir
	}
	proc.Group(cmd, 5*time.Second)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestOrchestratorHTTPSMirrorDoctorPlannerAndSocketBundle(t *testing.T) {
	ctx := context.Background()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("SSH_AUTH_SOCK", "")
	e, _ := sharedEnv(t)

	// Create a bare remote repo with main + feat branches.
	root := t.TempDir()
	bare := filepath.Join(root, "remote.git")
	work := filepath.Join(root, "work")
	runMirrorGit(t, "", "init", "--bare", "--initial-branch=main", bare)
	runMirrorGit(t, "", "clone", bare, work)
	runMirrorGit(t, work, "config", "user.name", "Test")
	runMirrorGit(t, work, "config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(work, "a.txt"), []byte("base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runMirrorGit(t, work, "add", "a.txt")
	runMirrorGit(t, work, "commit", "-m", "base")
	runMirrorGit(t, work, "push", "origin", "main")
	seedSHA := runMirrorGit(t, work, "rev-parse", "HEAD")

	runMirrorGit(t, work, "checkout", "-b", "agy/T-1")
	if err := os.WriteFile(filepath.Join(work, "feat.txt"), []byte("feat\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runMirrorGit(t, work, "add", "feat.txt")
	runMirrorGit(t, work, "commit", "-m", "feat")
	runMirrorGit(t, work, "push", "origin", "agy/T-1")
	headSHA := runMirrorGit(t, work, "rev-parse", "HEAD")

	runMirrorGit(t, work, "checkout", "main")
	if err := os.WriteFile(filepath.Join(work, "b.txt"), []byte("main2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runMirrorGit(t, work, "add", "b.txt")
	runMirrorGit(t, work, "commit", "-m", "main2")
	runMirrorGit(t, work, "push", "origin", "main")
	mainSHA := runMirrorGit(t, work, "rev-parse", "HEAD")

	tok := synthPAT("mirror1234567890")
	gitSrv := newTestSmartHTTP(t, bare, tok)

	// Configure a bound PAT account whose Web origin is gitSrv.URL.
	loginPath := filepath.Join(home, ".agy-sdlc", "secrets", "github-user-alice-token.json")
	if err := os.MkdirAll(filepath.Dir(loginPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(loginPath, []byte(`{"login":"alice","id":1,"access_token":"`+tok+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(e.appPath, []byte(`{"review_bots":["coderabbitai[bot]"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	acctDir := app.AccountsDir(e.appPath)
	if err := os.MkdirAll(acctDir, 0o700); err != nil {
		t.Fatal(err)
	}
	acctJSON := `{"id":"alice-token","auth_mode":"token","owner":"alice","login":"` + loginPath + `","web":"` + gitSrv.URL + `"}`
	if err := os.WriteFile(filepath.Join(acctDir, "alice-token.json"), []byte(acctJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	cloneURL := gitSrv.URL + "/alice/demo.git"
	cfg := repoconfig.Config{
		Name:       "demo",
		Account:    "alice-token",
		FullName:   "alice/demo",
		CloneURL:   cloneURL,
		BaseBranch: "main",
	}

	// 1. doctor reachCheck verifies HTTPS reachability with zero SSH agent.
	results := e.reachCheck(ctx, "demo", cfg)
	if len(results) != 1 || results[0].Status != doctor.OK {
		t.Fatalf("reachCheck(HTTPS) = %+v, want single OK", results)
	}

	// 2. branchExistsFor checks HTTPS branches accurately.
	if ok, err := e.branchExistsFor(ctx, "alice-token", cfg, "main"); err != nil || !ok {
		t.Fatalf("branchExistsFor(main) = (%v, %v), want (true, nil)", ok, err)
	}
	if ok, err := e.branchExistsFor(ctx, "alice-token", cfg, "no-such-branch"); err != nil || ok {
		t.Fatalf("branchExistsFor(missing) = (%v, %v), want (false, nil)", ok, err)
	}

	// 3. cloneForPlanner fetches over HTTPS and clones offline.
	stateDir := filepath.Join(t.TempDir(), "state")
	planSlot := t.TempDir()
	planRepo := gitx.Repo{GitDir: filepath.Join(planSlot, "git"), WorkTree: filepath.Join(planSlot, "work")}
	if err := e.cloneForPlanner(stateDir)(ctx, cfg, planRepo); err != nil {
		t.Fatalf("cloneForPlanner: %v", err)
	}
	if head, err := planRepo.HeadSHA(ctx); err != nil || head != mainSHA {
		t.Fatalf("planner HeadSHA = (%s, %v), want %s", head, err, mainSHA)
	}

	// 4. prepareMirror for KindNew with Resume + SeedBaseSHA and KindResolve with BaseSHA.
	prep := e.prepareMirror(stateDir)
	tkNew := task.Task{
		ID:          "T-NEW",
		Kind:        task.KindNew,
		Repo:        "demo",
		BaseRef:     "main",
		Resume:      true,
		SeedBaseSHA: seedSHA,
	}
	if err := prep(ctx, "alice-token", cfg, &tkNew); err != nil {
		t.Fatalf("prepareMirror(new+resume): %v", err)
	}
	if tkNew.BaseSHA != mainSHA || tkNew.MirrorKey != gitx.CopyName(cloneURL) {
		t.Fatalf("tkNew mirror = (%s, %s)", tkNew.BaseSHA, tkNew.MirrorKey)
	}

	tkRepro := task.Task{
		ID:      "T-REPRO",
		Kind:    task.KindRepro,
		Repo:    "demo",
		BaseRef: "main",
	}
	if err := prep(ctx, "alice-token", cfg, &tkRepro); err != nil {
		t.Fatalf("prepareMirror(repro): %v", err)
	}
	if tkRepro.BaseSHA != mainSHA || tkRepro.MirrorKey != gitx.CopyName(cloneURL) {
		t.Fatalf("tkRepro mirror = (%s, %s)", tkRepro.BaseSHA, tkRepro.MirrorKey)
	}
	reproBundle := filepath.Join(t.TempDir(), "repro.bundle")
	if _, err := e.prepareSocketMirror(stateDir)(ctx, tkRepro, reproBundle); err != nil {
		t.Fatalf("prepareSocketMirror(repro): %v", err)
	}

	tkResolve := task.Task{
		ID:      "T-RES",
		Kind:    task.KindResolve,
		Repo:    "demo",
		BaseRef: "main",
		PR: &task.PullRequest{
			Number:  1,
			HeadRef: "agy/T-1",
			HeadSHA: headSHA,
			BaseSHA: mainSHA,
			Round:   1,
		},
	}
	if err := prep(ctx, "alice-token", cfg, &tkResolve); err != nil {
		t.Fatalf("prepareMirror(resolve): %v", err)
	}

	// 5. prepareSocketMirror streams a bundle unpackable by an offline worker.
	bundlePath := filepath.Join(t.TempDir(), "resolve.bundle")
	shallow, err := e.prepareSocketMirror(stateDir)(ctx, tkResolve, bundlePath)
	if err != nil {
		t.Fatalf("prepareSocketMirror: %v", err)
	}
	unpacked := filepath.Join(t.TempDir(), "unpacked.git")
	if err := gitx.UnpackBundle(ctx, bundlePath, shallow, unpacked); err != nil {
		t.Fatalf("UnpackBundle: %v", err)
	}
	wSlot := t.TempDir()
	wRepo := gitx.Repo{GitDir: filepath.Join(wSlot, "git"), WorkTree: filepath.Join(wSlot, "work")}
	if err := gitx.CloneOfflineFromDir(ctx, unpacked, cloneURL, "agy/T-1", headSHA, wRepo); err != nil {
		t.Fatalf("CloneOfflineFromDir: %v", err)
	}
	if _, err := wRepo.PrepareMergeOffline(ctx, unpacked, headSHA, mainSHA, filepath.Join(wSlot, "diffs"), nil); err != nil {
		t.Fatalf("PrepareMergeOffline: %v", err)
	}

	// 6. SSH override skips HTTPS mirror preparation.
	sshCfg := cfg
	sshCfg.CloneURL = "git@github.com:alice/demo.git"
	tkSSH := task.Task{ID: "T-SSH", Kind: task.KindNew, Repo: "demo", BaseRef: "main"}
	if err := prep(ctx, "alice-token", sshCfg, &tkSSH); err != nil {
		t.Fatalf("prepareMirror(ssh): %v", err)
	}
	if tkSSH.MirrorKey != "" || tkSSH.BaseSHA != "" {
		t.Fatalf("ssh task should not set mirror fields: %+v", tkSSH)
	}
}

func TestRepoSyncLeavesExistingSSHOverridesAndUsesHTTPSForNewRepos(t *testing.T) {
	discovered := map[string]*discoveredRepo{
		"alice/existing-ssh": {
			accounts:  []string{"alice-token"},
			tokenAuth: map[string]bool{"alice-token": true},
			inst: app.InstalledRepo{
				FullName:      "alice/existing-ssh",
				CloneURL:      "https://github.com/alice/existing-ssh.git",
				DefaultBranch: "main",
			},
		},
		"alice/brand-new": {
			accounts:  []string{"alice-token"},
			tokenAuth: map[string]bool{"alice-token": true},
			inst: app.InstalledRepo{
				FullName:      "alice/brand-new",
				CloneURL:      "https://github.com/alice/brand-new.git",
				DefaultBranch: "main",
			},
		},
	}
	existing := []githubRepo{{
		Repo:       "existing-ssh",
		Account:    "alice-token",
		FullName:   "alice/existing-ssh",
		CloneURL:   "git@github.com:alice/existing-ssh.git",
		BaseBranch: "main",
	}}
	items, _ := planMultiSyncItems(discovered, existing, true)
	list := slices.Clone(existing)
	for _, it := range items {
		cfg := repoconfig.Config{
			Account:    it.account,
			FullName:   it.inst.FullName,
			CloneURL:   it.inst.CloneURL,
			BaseBranch: it.inst.DefaultBranch,
		}
		list, _ = applySyncedRepo(list, it, cfg)
	}
	byName := map[string]githubRepo{}
	for _, g := range list {
		byName[g.Repo] = g
	}
	if got := byName["existing-ssh"].CloneURL; got != "git@github.com:alice/existing-ssh.git" {
		t.Fatalf("existing SSH clone_url was modified: %q", got)
	}
	if got := byName["brand-new"].CloneURL; got != "https://github.com/alice/brand-new.git" {
		t.Fatalf("newly synced clone_url = %q, want HTTPS", got)
	}
}

func runMirrorFastImport(t *testing.T, bareDir string, stream []byte) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "--git-dir="+bareDir, "fast-import", "--quiet")
	cmd.Env = mirrorGitEnv()
	cmd.Stdin = bytes.NewReader(stream)
	proc.Group(cmd, 5*time.Second)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git fast-import: %v\n%s", err, out)
	}
}

func TestShallowMirrorOfflineMergeBeyondInitialFetchDepth(t *testing.T) {
	ctx := context.Background()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("SSH_AUTH_SOCK", "")
	e, _ := sharedEnv(t)

	// Build a bare remote whose history has 300 commits before the fork and 66
	// commits on each branch after the fork: farther than EnsureCommitsHTTPS's
	// initial --depth=64 step, yet shallow after the --deepen=256 step.
	bare := filepath.Join(t.TempDir(), "remote.git")
	runMirrorGit(t, "", "init", "--bare", "--initial-branch=main", bare)
	var stream bytes.Buffer
	const (
		preForkCommits = 300
		branchCommits  = 66
	)
	ts := 1700000000
	writeCommit := func(ref string, mark, from int, file, body, msg string) {
		ts++
		fmt.Fprintf(&stream, "commit %s\n", ref)
		fmt.Fprintf(&stream, "mark :%d\n", mark)
		fmt.Fprintf(&stream, "author Test <test@example.com> %d +0000\n", ts)
		fmt.Fprintf(&stream, "committer Test <test@example.com> %d +0000\n", ts)
		fmt.Fprintf(&stream, "data %d\n%s\n", len(msg), msg)
		if from > 0 {
			fmt.Fprintf(&stream, "from :%d\n", from)
		}
		fmt.Fprintf(&stream, "M 100644 inline %s\n", file)
		fmt.Fprintf(&stream, "data %d\n%s\n", len(body), body)
	}
	for i := 1; i <= preForkCommits; i++ {
		writeCommit("refs/heads/main", i, i-1, "base.txt", fmt.Sprintf("v%d\n", i), fmt.Sprintf("base-%d", i))
	}
	forkMark := preForkCommits
	mark := preForkCommits
	for i := 1; i <= branchCommits; i++ {
		mark++
		writeCommit("refs/heads/main", mark, mark-1, "main.txt", fmt.Sprintf("main-%d\n", i), fmt.Sprintf("main-%d", i))
	}
	for i := 1; i <= branchCommits; i++ {
		mark++
		from := mark - 1
		if i == 1 {
			from = forkMark
		}
		writeCommit("refs/heads/agy/T-shallow", mark, from, "feat.txt", fmt.Sprintf("feat-%d\n", i), fmt.Sprintf("feat-%d", i))
	}
	runMirrorFastImport(t, bare, stream.Bytes())

	mainSHA := runMirrorGit(t, bare, "rev-parse", "refs/heads/main")
	headSHA := runMirrorGit(t, bare, "rev-parse", "refs/heads/agy/T-shallow")
	forkSHA := runMirrorGit(t, bare, "merge-base", "refs/heads/main", "refs/heads/agy/T-shallow")
	if forkSHA == "" || forkSHA == mainSHA || forkSHA == headSHA {
		t.Fatalf("unexpected fixture merge-base=%q main=%q head=%q", forkSHA, mainSHA, headSHA)
	}

	tok := synthPAT("shallowmerge12345")
	gitSrv := newTestSmartHTTP(t, bare, tok)

	loginPath := filepath.Join(home, ".agy-sdlc", "secrets", "github-user-alice-token.json")
	if err := os.MkdirAll(filepath.Dir(loginPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(loginPath, []byte(`{"login":"alice","id":1,"access_token":"`+tok+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(e.appPath, []byte(`{"review_bots":["coderabbitai[bot]"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	acctDir := app.AccountsDir(e.appPath)
	if err := os.MkdirAll(acctDir, 0o700); err != nil {
		t.Fatal(err)
	}
	acctJSON := `{"id":"alice-token","auth_mode":"token","owner":"alice","login":"` + loginPath + `","web":"` + gitSrv.URL + `"}`
	if err := os.WriteFile(filepath.Join(acctDir, "alice-token.json"), []byte(acctJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	if web, err := e.accountWeb("alice-token"); err != nil || web != gitSrv.URL {
		t.Fatalf("accountWeb(alice-token) = (%q, %v), want %q", web, err, gitSrv.URL)
	}
	if _, err := e.accountWeb(""); err == nil {
		t.Fatal("accountWeb(\"\") succeeded; want unbound error")
	}

	cloneURL := gitSrv.URL + "/alice/deep.git"
	cfg := repoconfig.Config{
		Name:       "deep",
		Account:    "alice-token",
		FullName:   "alice/deep",
		CloneURL:   cloneURL,
		BaseBranch: "main",
	}

	stateDir := filepath.Join(t.TempDir(), "state")
	tkResolve := task.Task{
		ID:      "T-SHALLOW",
		Kind:    task.KindResolve,
		Repo:    "deep",
		BaseRef: "main",
		PR: &task.PullRequest{
			Number:  7,
			HeadRef: "agy/T-shallow",
			HeadSHA: headSHA,
			BaseSHA: mainSHA,
			Round:   1,
		},
	}
	if err := e.prepareMirror(stateDir)(ctx, "alice-token", cfg, &tkResolve); err != nil {
		t.Fatalf("prepareMirror(shallow resolve): %v", err)
	}
	mirrorDir := filepath.Join(stateDir, "copies", tkResolve.MirrorKey+".git")
	if got := runMirrorGit(t, mirrorDir, "rev-parse", "--is-shallow-repository"); got != "true" {
		t.Fatalf("mirror rev-parse --is-shallow-repository = %q, want true", got)
	}

	// 1. Local-mirror path (--shared-user): depth-1 offline clone + PrepareMergeOffline from shallow mirror.
	localSlot := t.TempDir()
	localRepo := gitx.Repo{GitDir: filepath.Join(localSlot, "git"), WorkTree: filepath.Join(localSlot, "work")}
	copies := copiesIn(stateDir)
	if err := copies.CloneOffline(ctx, tkResolve.MirrorKey, cloneURL, "agy/T-shallow", headSHA, localRepo); err != nil {
		t.Fatalf("CloneOffline(local shallow mirror): %v", err)
	}
	localPrep, err := copies.PrepareMergeOffline(ctx, tkResolve.MirrorKey, headSHA, mainSHA, filepath.Join(localSlot, "diffs"), nil, localRepo)
	if err != nil {
		t.Fatalf("PrepareMergeOffline(local shallow mirror): %v", err)
	}
	if localPrep.MergeBase != forkSHA {
		t.Fatalf("local MergeBase = %s, want %s", localPrep.MergeBase, forkSHA)
	}
	if _, err := os.Stat(filepath.Join(localRepo.WorkTree, "main.txt")); err != nil {
		t.Fatalf("local merged worktree missing main.txt: %v", err)
	}

	// 2. Socket-bundle path (--worker-socket): bundle + X-Agy-Shallow + UnpackBundle + PrepareMergeOffline.
	bundlePath := filepath.Join(t.TempDir(), "shallow.bundle")
	shallow, err := e.prepareSocketMirror(stateDir)(ctx, tkResolve, bundlePath)
	if err != nil {
		t.Fatalf("prepareSocketMirror(shallow): %v", err)
	}
	if len(shallow) == 0 {
		t.Fatal("prepareSocketMirror returned no shallow boundary SHAs for shallow mirror")
	}
	unpacked := filepath.Join(t.TempDir(), "unpacked.git")
	if err := gitx.UnpackBundle(ctx, bundlePath, shallow, unpacked); err != nil {
		t.Fatalf("UnpackBundle(shallow): %v", err)
	}
	bundleSlot := t.TempDir()
	bundleRepo := gitx.Repo{GitDir: filepath.Join(bundleSlot, "git"), WorkTree: filepath.Join(bundleSlot, "work")}
	if err := gitx.CloneOfflineFromDir(ctx, unpacked, cloneURL, "agy/T-shallow", headSHA, bundleRepo); err != nil {
		t.Fatalf("CloneOfflineFromDir(shallow bundle): %v", err)
	}
	bundlePrep, err := bundleRepo.PrepareMergeOffline(ctx, unpacked, headSHA, mainSHA, filepath.Join(bundleSlot, "diffs"), nil)
	if err != nil {
		t.Fatalf("PrepareMergeOffline(shallow bundle): %v", err)
	}
	if bundlePrep.MergeBase != forkSHA {
		t.Fatalf("bundle MergeBase = %s, want %s", bundlePrep.MergeBase, forkSHA)
	}
	if _, err := os.Stat(filepath.Join(bundleRepo.WorkTree, "main.txt")); err != nil {
		t.Fatalf("bundle merged worktree missing main.txt: %v", err)
	}
}
