package workspace

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jkjamies/agy-sdlc/internal/platform/gitx"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/proc"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

func testEnv() []string {
	return proc.CleanEnv(
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_ALLOW_PROTOCOL=file",
	)
}

func runTestGit(t *testing.T, repo gitx.Repo, date string, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false", "-c", "core.hooksPath=/dev/null"}, args...)...)
	proc.Group(cmd, 5*time.Second)
	cmd.Dir = repo.WorkTree
	cmd.Env = append(testEnv(), repo.Env()...)
	cmd.Env = append(cmd.Env, "GIT_AUTHOR_DATE="+date, "GIT_COMMITTER_DATE="+date)
	out, err := cmd.CombinedOutput()
	proc.KillGroup(cmd)
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func writeFile(t *testing.T, root, rel, body string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestExecHelperProcess(t *testing.T) {
	mode := os.Getenv("AGY_TEST_EXEC_HELPER")
	if mode == "" {
		return
	}
	switch mode {
	case "print":
		wd, err := os.Getwd()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		home := os.Getenv("HOME")
		if _, ok := os.LookupEnv("HOME"); !ok {
			home = "no home"
		}
		fmt.Println(wd)
		fmt.Println(os.Getenv("CHECK_SAYS"))
		fmt.Println(home)
		fmt.Fprintln(os.Stderr, "oops")
		os.Exit(0)
	case "exit3":
		os.Exit(3)
	case "bg":
		exe, err := os.Executable()
		if err != nil {
			os.Exit(1)
		}
		pidFile := os.Getenv("PIDFILE")
		lockFile := os.Getenv("LOCKFILE")
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		child := exec.CommandContext(ctx, exe, "-test.run=^TestExecHelperProcess$")
		child.Env = []string{"PIDFILE=" + pidFile, "LOCKFILE=" + lockFile, "AGY_TEST_EXEC_HELPER=bgchild"}
		if err := child.Start(); err != nil {
			os.Exit(1)
		}
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(pidFile); err == nil {
				os.Exit(0)
			}
			time.Sleep(10 * time.Millisecond)
		}
		os.Exit(1)
	case "bgchild":
		lockFile := os.Getenv("LOCKFILE")
		f, err := os.OpenFile(lockFile, os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			os.Exit(1)
		}
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			_ = f.Close()
			os.Exit(1)
		}
		pidFile := os.Getenv("PIDFILE")
		tmp := pidFile + ".tmp"
		if err := os.WriteFile(tmp, []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
			_ = f.Close()
			os.Exit(1)
		}
		if err := os.Rename(tmp, pidFile); err != nil {
			_ = f.Close()
			os.Exit(1)
		}
		time.Sleep(30 * time.Second)
		_ = f.Close()
		os.Exit(0)
	case "sleep":
		time.Sleep(30 * time.Second)
		os.Exit(0)
	}
}

func TestExecCommandBehavior(t *testing.T) {
	t.Parallel()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	helperArgv := []string{exe, "-test.run=^TestExecHelperProcess$"}

	dir := t.TempDir()
	var log bytes.Buffer
	env := []string{"PATH=" + os.Getenv("PATH"), "CHECK_SAYS=hello", "AGY_TEST_EXEC_HELPER=print", "GOCOVERDIR=" + t.TempDir()}
	printCtx, printCancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer printCancel()
	if err := ExecCommand(printCtx, dir, env, helperArgv, &log); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(log.String()), "\n")
	want, _ := filepath.EvalSymlinks(dir)
	if len(lines) != 4 {
		t.Fatalf("log = %q", log.String())
	}
	if got, _ := filepath.EvalSymlinks(lines[0]); got != want {
		t.Errorf("ran in %s, not %s", got, want)
	}
	if lines[1] != "hello" || lines[2] != "no home" || lines[3] != "oops" {
		t.Errorf("log = %q", lines[1:])
	}

	exitCtx, exitCancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer exitCancel()
	err = ExecCommand(exitCtx, t.TempDir(), append(testEnv(), "AGY_TEST_EXEC_HELPER=exit3"), helperArgv, nil)
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 3 {
		t.Fatalf("ExecCommand() = %v; want exit 3", err)
	}
	emptyCtx, emptyCancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer emptyCancel()
	if err := ExecCommand(emptyCtx, t.TempDir(), testEnv(), nil, nil); err == nil || !strings.Contains(err.Error(), "empty command") {
		t.Fatalf("ExecCommand(empty) = %v", err)
	}

	bgDir := t.TempDir()
	pidFile := filepath.Join(bgDir, "bg.pid")
	lockFile := filepath.Join(bgDir, "bg.lock")
	envBg := append(testEnv(), "PIDFILE="+pidFile, "LOCKFILE="+lockFile, "AGY_TEST_EXEC_HELPER=bg")
	bgCtx, bgCancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer bgCancel()
	if err := ExecCommand(bgCtx, t.TempDir(), envBg, helperArgv, nil); err != nil {
		t.Fatal(err)
	}
	pidBytes, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("read background pid: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(pidBytes)))
	if err != nil {
		t.Fatalf("parse background pid %q: %v", string(pidBytes), err)
	}
	lockF, err := os.OpenFile(lockFile, os.O_RDWR, 0o600)
	if err != nil {
		t.Fatalf("open background lock: %v", err)
	}
	defer lockF.Close()
	// Probe the lock rather than syscall.Kill(pid, 0): the kernel releases flock
	// on process termination even if the child remains an unreaped zombie.
	dead := false
	for range 50 {
		err := syscall.Flock(int(lockF.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			_ = syscall.Flock(int(lockF.Fd()), syscall.LOCK_UN)
			dead = true
			break
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EAGAIN) && !errors.Is(err, syscall.EINTR) {
			t.Fatalf("flock background lock: %v", err)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !dead {
		_ = syscall.Kill(pid, syscall.SIGKILL)
		t.Fatal("background process outlived ExecCommand")
	}

	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	if err := ExecCommand(ctx, t.TempDir(), append(testEnv(), "AGY_TEST_EXEC_HELPER=sleep"), helperArgv, nil); err == nil || time.Since(start) > 15*time.Second {
		t.Fatalf("ExecCommand(timeout) = %v after %s", err, time.Since(start))
	}
}

func TestCloneSetupSandboxScopedDirsAndCheckpointDirSwap(t *testing.T) {
	t.Parallel()
	// ValidateSandbox
	wNoSB := &Workspace{Config: repoconfig.Config{SandboxChecks: true}}
	if err := wNoSB.ValidateSandbox(); err == nil || !strings.Contains(err.Error(), "Seatbelt") {
		t.Fatalf("ValidateSandbox(nil) = %v", err)
	}
	wBadSB := &Workspace{
		Config:    repoconfig.Config{SandboxChecks: true, Setup: []repoconfig.Command{{"npm", "ci"}}},
		SandboxFn: func([]string) ([]string, error) { return nil, errors.New("bad profile") },
	}
	if err := wBadSB.ValidateSandbox(); err == nil || !strings.Contains(err.Error(), "bad profile") {
		t.Fatalf("ValidateSandbox(err) = %v", err)
	}
	wOKSB := &Workspace{
		Config: repoconfig.Config{
			SandboxChecks: true,
			Setup:         []repoconfig.Command{{"echo", "ok"}},
			Checks:        []repoconfig.Check{{Name: "c", Command: []string{"echo", "c"}}},
		},
		SandboxFn: func(argv []string) ([]string, error) { return argv, nil },
	}
	if err := wOKSB.ValidateSandbox(); err != nil {
		t.Fatalf("ValidateSandbox(ok) = %v", err)
	}
	wUIBadSB := &Workspace{
		Config: repoconfig.Config{
			SandboxChecks: true,
			UIVerify: &repoconfig.UIVerifyConfig{
				Provider: "playwright",
				Platform: "web",
				URL:      "http://127.0.0.1:3000",
				Start:    []repoconfig.Command{{"npm", "start"}},
			},
		},
		SandboxFn: func(argv []string) ([]string, error) {
			if len(argv) > 0 && argv[0] == "npm" {
				return nil, errors.New("ui target sandbox rejected")
			}
			return argv, nil
		},
	}
	if err := wUIBadSB.ValidateSandbox(); err == nil || !strings.Contains(err.Error(), "ui target sandbox rejected") {
		t.Fatalf("ValidateSandbox(ui_verify err) = %v", err)
	}

	// Clone timeout vs external cancellation
	wClone := &Workspace{
		Config:       repoconfig.Config{CloneURL: "https://example.com/r.git"},
		CloneTimeout: 20 * time.Millisecond,
		CloneFn: func(ctx context.Context, _, _ string, _ gitx.Repo) error {
			<-ctx.Done()
			return errors.New("signal: killed")
		},
	}
	if err := wClone.Clone(context.Background(), "main"); err == nil || !strings.Contains(err.Error(), "the clone took longer than 20ms") {
		t.Fatalf("Clone(slow) = %v", err)
	}
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := wClone.Clone(cctx, "main"); err == nil || strings.Contains(err.Error(), "took longer") {
		t.Fatalf("Clone(canceled) = %v", err)
	}

	// PrepareMerge timeout
	wMerge := &Workspace{
		Task:         task.Task{BaseRef: "main", PR: &task.PullRequest{HeadRef: "agy/T-1", HeadSHA: "111", BaseSHA: "222"}},
		Config:       repoconfig.Config{CloneURL: "https://example.com/r.git"},
		CloneTimeout: 10 * time.Millisecond,
		PrepareMergeFn: func(ctx context.Context, _, _, _, _, _, _ string, _ func(string) bool, _ gitx.Repo) (gitx.MergePrep, error) {
			<-ctx.Done()
			return gitx.MergePrep{}, ctx.Err()
		},
	}
	if _, err := wMerge.PrepareMerge(context.Background()); err == nil || !strings.Contains(err.Error(), "preparing the merge took longer than") {
		t.Fatalf("PrepareMerge(timeout) = %v", err)
	}

	// EnsureDiffDir / EnsureLogDir preset and auto-created
	preset := t.TempDir()
	wDirs := &Workspace{}
	cleanPreset, err := wDirs.EnsureDiffDir(preset)
	if err != nil {
		t.Fatal(err)
	}
	cleanPreset()
	if wDirs.DiffDir != preset || len(wDirs.ReadOnlyDirs) != 1 {
		t.Fatalf("EnsureDiffDir(preset) = %q, %v", wDirs.DiffDir, wDirs.ReadOnlyDirs)
	}
	cleanAuto, err := wDirs.EnsureLogDir("")
	if err != nil {
		t.Fatal(err)
	}
	createdLog := wDirs.LogDir
	if _, err := os.Stat(createdLog); err != nil {
		t.Fatalf("auto LogDir missing: %v", err)
	}
	cleanAuto()
	if _, err := os.Stat(createdLog); !os.IsNotExist(err) {
		t.Fatalf("auto LogDir not removed: %v", err)
	}

	// StageReviewDiff with empty DiffDir returns zero ReviewDiff; with auto DiffDir writes 0400 chunk and cleans up.
	emptyWS := &Workspace{}
	if rd, err := emptyWS.StageReviewDiff(context.Background(), "aaa", "bbb"); err != nil || len(rd.Chunks) != 0 {
		t.Fatalf("StageReviewDiff(empty DiffDir) = %+v, %v", rd, err)
	}
	revRoot := t.TempDir()
	revRepo := gitx.Repo{GitDir: filepath.Join(revRoot, "git"), WorkTree: filepath.Join(revRoot, "wt")}
	if err := os.MkdirAll(revRepo.WorkTree, 0o700); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, revRepo, "2026-10-13T00:00:00Z", "init", "-q", "-b", "main")
	writeFile(t, revRepo.WorkTree, "a.go", "package a\n")
	runTestGit(t, revRepo, "2026-10-13T00:00:00Z", "add", "-A")
	runTestGit(t, revRepo, "2026-10-13T00:00:00Z", "commit", "-q", "-m", "base")
	revBase := runTestGit(t, revRepo, "2026-10-13T00:00:00Z", "rev-parse", "HEAD")
	writeFile(t, revRepo.WorkTree, "a.go", "package a\nfunc Changed() {}\n")
	writeFile(t, revRepo.WorkTree, "untracked.go", "package a\nfunc Added() {}\n")
	_, _, revTree, err := revRepo.PatchWithTree(context.Background(), revBase)
	if err != nil {
		t.Fatal(err)
	}
	wRev := &Workspace{Repo: revRepo}
	cleanDiff, err := wRev.EnsureDiffDir("")
	if err != nil {
		t.Fatal(err)
	}
	createdDiff := wRev.DiffDir
	if diffInfo, err := os.Stat(createdDiff); err != nil || diffInfo.Mode().Perm() != 0o700 {
		t.Fatalf("auto DiffDir stat = %v, %v; want 0700", diffInfo, err)
	}
	rd, err := wRev.StageReviewDiff(context.Background(), revBase, revTree)
	if err != nil || rd.Dir != createdDiff || len(rd.Chunks) != 1 {
		t.Fatalf("StageReviewDiff = %+v, %v", rd, err)
	}
	chunkPath := filepath.Join(createdDiff, rd.Chunks[0].Name)
	chunkInfo, err := os.Stat(chunkPath)
	if err != nil || chunkInfo.Mode().Perm() != 0o400 {
		t.Fatalf("staged review chunk stat = %v, %v; want 0400", chunkInfo, err)
	}
	chunkBody, err := os.ReadFile(chunkPath)
	if err != nil || !strings.Contains(string(chunkBody), "untracked.go") || !strings.Contains(string(chunkBody), "+func Changed()") {
		t.Fatalf("staged review chunk body = %q, %v", chunkBody, err)
	}
	// StageReviewDeltaDiff stages delta-001.diff without removing review-001.diff.
	writeFile(t, revRepo.WorkTree, "a.go", "package a\nfunc Changed() { _ = 1 }\n")
	_, _, revTree2, err := revRepo.PatchWithTree(context.Background(), revBase)
	if err != nil {
		t.Fatal(err)
	}
	deltaRD, err := wRev.StageReviewDeltaDiff(context.Background(), revTree, revTree2)
	if err != nil || len(deltaRD.Chunks) != 1 || deltaRD.Chunks[0].Name != "delta-001.diff" {
		t.Fatalf("StageReviewDeltaDiff = %+v, %v", deltaRD, err)
	}
	if _, err := os.Stat(chunkPath); err != nil {
		t.Fatalf("StageReviewDeltaDiff removed review-001.diff: %v", err)
	}
	deltaBody, err := os.ReadFile(filepath.Join(createdDiff, deltaRD.Chunks[0].Name))
	if err != nil || !strings.Contains(string(deltaBody), "+func Changed() { _ = 1 }") {
		t.Fatalf("delta chunk body = %q, %v", deltaBody, err)
	}
	if _, err := revRepo.WriteNamedReviewDiff(context.Background(), revBase, revTree, createdDiff, "../bad"); err == nil {
		t.Fatal("WriteNamedReviewDiff accepted path-traversal prefix")
	}
	if rdEmpty, err := emptyWS.StageReviewDeltaDiff(context.Background(), "aaa", "bbb"); err != nil || len(rdEmpty.Chunks) != 0 {
		t.Fatalf("StageReviewDeltaDiff(empty DiffDir) = %+v, %v", rdEmpty, err)
	}
	cleanDiff()
	if _, err := os.Stat(createdDiff); !os.IsNotExist(err) {
		t.Fatalf("auto DiffDir with 0400 files not removed: %v", err)
	}

	// RunSetup and InstructionFiles
	ly := layout.Layout{Work: t.TempDir(), State: t.TempDir()}
	p := ly.For("t-1")
	if err := os.MkdirAll(filepath.Join(p.Out, "logs"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(p.Checkout, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, p.Checkout, "AGENTS.md", "rules\n")
	writeFile(t, p.Checkout, "real.md", "real\n")
	if err := os.Symlink("real.md", filepath.Join(p.Checkout, "LINK.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc/hosts", filepath.Join(p.Checkout, "ESCAPE.md")); err != nil {
		t.Fatal(err)
	}
	var ranSetup []string
	wSetup := &Workspace{
		Paths: p,
		Config: repoconfig.Config{
			Setup:            []repoconfig.Command{{"echo", "hi"}},
			Env:              map[string]string{"A": "1"},
			InstructionFiles: []string{"AGENTS.md", "LINK.md", "ESCAPE.md", "MISSING.md"},
		},
		ExecFn: func(_ context.Context, _ string, _, argv []string, _ io.Writer) error {
			ranSetup = append(ranSetup, strings.Join(argv, " "))
			return nil
		},
		OnProgressFn: func(bool, func(*task.Progress)) {},
	}
	if err := wSetup.RunSetup(context.Background()); err != nil || len(ranSetup) != 1 {
		t.Fatalf("RunSetup = %v, ran=%v", err, ranSetup)
	}
	inst := wSetup.InstructionFiles()
	if len(inst) != 2 || inst[0] != "AGENTS.md" || inst[1] != "LINK.md" {
		t.Fatalf("InstructionFiles = %v", inst)
	}

	// RecoverInterruptedOut, PrepareResumeDirs, CommitCheckpointDir
	stateDir := p.State
	outDir := p.Out
	prevOut := filepath.Join(stateDir, "out.prev")
	if err := os.Rename(outDir, prevOut); err != nil {
		t.Fatal(err)
	}
	if err := RecoverInterruptedOut(stateDir, outDir); err != nil {
		t.Fatalf("RecoverInterruptedOut() = %v", err)
	}
	if _, err := os.Stat(outDir); err != nil {
		t.Fatalf("RecoverInterruptedOut did not restore outDir: %v", err)
	}
	// RecoverInterruptedOut returns error and keeps out.prev when rename fails.
	failState := t.TempDir()
	failPrev := filepath.Join(failState, "out.prev")
	if err := os.MkdirAll(failPrev, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := RecoverInterruptedOut(failState, filepath.Join(failState, "missing-parent", "out")); err == nil {
		t.Fatal("RecoverInterruptedOut succeeded when target parent is missing")
	}
	if _, err := os.Stat(failPrev); err != nil {
		t.Fatalf("RecoverInterruptedOut deleted out.prev on rename failure: %v", err)
	}
	stageOut, err := PrepareResumeDirs(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteAtomic(filepath.Join(stageOut, "result.json"), []byte("{}\n")); err != nil {
		t.Fatal(err)
	}
	if err := CommitCheckpointDir(stageOut, outDir, prevOut); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(outDir, "result.json")); err != nil {
		t.Fatalf("CommitCheckpointDir missing result.json: %v", err)
	}
}

func TestLogStagingRedactionTruncationAndFIFO(t *testing.T) {
	t.Parallel()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})

	logDir := t.TempDir()
	w := &Workspace{LogDir: logDir}
	raw := "BEFORE\n" + string(pemBytes) + "AFTER\n"
	stagedPath := w.StageLogFile("pem-check.log", "CHECK-LOG", raw)
	stagedBytes, err := os.ReadFile(stagedPath)
	if err != nil {
		t.Fatal(err)
	}
	gotStaged := string(stagedBytes)
	if !strings.Contains(gotStaged, "[REDACTED: private key]") || strings.Contains(gotStaged, "PRIVATE KEY") || !strings.Contains(gotStaged, "BEFORE") || !strings.Contains(gotStaged, "AFTER") {
		t.Fatalf("StageLogFile unexpected PEM redaction:\n%s", stagedBytes)
	}

	wRes := &Workspace{
		LogDir: logDir,
		Task: task.Task{
			Kind: task.KindResolve,
			PR: &task.PullRequest{
				Checks:   []task.Check{{ID: "C1", Name: "ci", Summary: "failed", Text: raw}},
				Comments: []task.PRComment{{ID: "P1", Author: "owner", Body: strings.Repeat("x", 7000)}},
			},
		},
	}
	cleanTask, paths := wRes.PrepareResolveChecks()
	if cleanTask.PR.Checks[0].Text != "BEFORE\n[REDACTED: private key]\nAFTER\n" || paths["C1"] == "" || paths["P1"] == "" {
		t.Fatalf("PrepareResolveChecks = text:%q paths:%v", cleanTask.PR.Checks[0].Text, paths)
	}

	// StageSeedCheckLog
	wSeed := &Workspace{LogDir: logDir, Seed: Checkpoint{CheckLog: []byte("check failed\n")}}
	if p := wSeed.StageSeedCheckLog(); p == "" {
		t.Fatal("StageSeedCheckLog returned empty path")
	}

	// Helpers & oversized clean truncation
	if got := safeLogToken("..//\\.."); got != "log" {
		t.Fatalf("safeLogToken = %q", got)
	}
	if got := safeLogName("Check Run #1"); got != "check-run--1.log" {
		t.Fatalf("safeLogName = %q", got)
	}
	if got := trailingLogTail("short", 10); got != "short" {
		t.Fatalf("trailingLogTail(short) = %q", got)
	}
	if got := trailingLogTail(strings.Repeat("é", 20), 5); !utf8.ValidString(got) || got != "éé" {
		t.Fatalf("trailingLogTail(utf8) = %q", got)
	}
	if got := trailingLogTail(strings.Repeat("x", 40)+"\n", 10); got != "xxxxxxxxx\n" {
		t.Fatalf("trailingLogTail(single-line trailing LF) = %q", got)
	}
	if got := trailingLogTail(strings.Repeat("é", 20)+"\n", 6); !utf8.ValidString(got) || got != "éé\n" {
		t.Fatalf("trailingLogTail(utf8 single-line trailing LF) = %q", got)
	}

	outDir := t.TempDir()
	logsDir := filepath.Join(outDir, "logs")
	if err := os.MkdirAll(logsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	wLoc := &Workspace{Paths: layout.Paths{Out: outDir}, LogDir: t.TempDir()}
	for _, bad := range []string{"", ".", "..", `a\b`, "absent.log"} {
		if tail, sp := wLoc.StageLocalLog(bad); tail != "(log unavailable)" || sp != "" {
			t.Fatalf("StageLocalLog(%q) = (%q, %q)", bad, tail, sp)
		}
	}
	cleanBig := "HEAD_MARKER\n" + strings.Repeat("x", 2048) + "\nTAIL_MARKER\n"
	if err := os.WriteFile(filepath.Join(logsDir, "clean-big.log"), []byte(cleanBig), 0o600); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(outDir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	got, overMax, withheld, err := readBoundedRootRegular(root, "logs/clean-big.log", 512)
	if err != nil || !overMax || withheld || !strings.Contains(string(got), "log truncated: omitted") {
		t.Fatalf("readBoundedRootRegular = over=%v withheld=%v err=%v", overMax, withheld, err)
	}

	// FIFO rejection
	fifoPath := filepath.Join(logsDir, "fifo.log")
	if err := syscall.Mkfifo(fifoPath, 0o600); err == nil {
		if tail, sp := wLoc.StageLocalLog("fifo.log"); tail != "(log unavailable)" || sp != "" {
			t.Fatalf("StageLocalLog(fifo) = (%q, %q)", tail, sp)
		}
	}

	// ScrubPaths
	tok := "ghp_" + strings.Repeat("a", 36)
	if scrubbed := ScrubPaths([]string{"safe.txt", tok}); !strings.Contains(scrubbed, "safe.txt") || strings.Contains(scrubbed, tok) {
		t.Fatalf("ScrubPaths = %q", scrubbed)
	}

	// Oversized (> 8 MiB) clean log bounds to head + notice + tail.
	bigDir := t.TempDir()
	bigLog := filepath.Join(bigDir, "huge.log")
	f, err := os.OpenFile(bigLog, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("HEAD_MARKER\n" + strings.Repeat("M", MaxStagedLog+512*1024) + "\nTAIL_END\n"); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	rf, err := os.Open(bigLog)
	if err != nil {
		t.Fatal(err)
	}
	defer rf.Close()
	bounded, overMax, withheld, err := readBoundedScanned(rf, MaxStagedLog)
	if err != nil || !overMax || withheld {
		t.Fatalf("readBoundedScanned = %d, %v, %v, %v", len(bounded), overMax, withheld, err)
	}
	if !strings.HasPrefix(string(bounded), "HEAD_MARKER\n") || !strings.HasSuffix(string(bounded), "\nTAIL_END\n") || !strings.Contains(string(bounded), "log truncated: omitted") {
		t.Fatalf("bounded output missing head, notice, or tail")
	}

	// Oversized log exceeding scan budget is withheld without exposing partial excerpts.
	budgetLog := filepath.Join(bigDir, "over-budget.log")
	if err := os.WriteFile(budgetLog, []byte("SECRET_UNSCANNED_PREFIX\n"+strings.Repeat("A", 4096)), 0o600); err != nil {
		t.Fatal(err)
	}
	bf, err := os.Open(budgetLog)
	if err != nil {
		t.Fatal(err)
	}
	defer bf.Close()
	gotBudget, overBudget, withheldBudget, err := readBoundedScannedWithLimit(bf, 512, 2048)
	if err != nil || !overBudget || !withheldBudget || !strings.HasPrefix(string(gotBudget), "[log withheld:") || strings.Contains(string(gotBudget), "SECRET_UNSCANNED_PREFIX") {
		t.Fatalf("readBoundedScannedWithLimit(over budget) = (%q, %v, %v, %v)", string(gotBudget), overBudget, withheldBudget, err)
	}
}

func TestOversizedLogScansMiddleAndSplitPEMBeforeTruncation(t *testing.T) {
	t.Parallel()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("rsa.GenerateKey: %v", err)
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	cases := []struct {
		name      string
		fileSize  int64
		secret    []byte
		offset    int64
		forbidden string
	}{
		{
			name:      "split_pem_across_tail_boundary",
			fileSize:  int64(MaxStagedLog) + 256*1024,
			secret:    pemBytes,
			offset:    int64(MaxStagedLog) + 256*1024 - int64(MaxStagedLog/2) - 128,
			forbidden: "PRIVATE KEY",
		},
		{
			name:      "token_in_discarded_middle_across_chunk_boundary",
			fileSize:  int64(10 << 20),
			secret:    []byte("ghp_" + strings.Repeat("A", 36)),
			offset:    int64(5<<20) - 10,
			forbidden: "ghp_",
		},
	}
	filler := strings.Repeat("log line ok\n", 1024)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			outDir := t.TempDir()
			logsDir := filepath.Join(outDir, "logs")
			if err := os.MkdirAll(logsDir, 0o755); err != nil {
				t.Fatal(err)
			}
			f, err := os.Create(filepath.Join(logsDir, "round-1-test.log"))
			if err != nil {
				t.Fatal(err)
			}
			var written int64
			for written < tc.fileSize {
				chunk := filler
				if remain := tc.fileSize - written; remain < int64(len(chunk)) {
					chunk = chunk[:remain]
				}
				if _, err := f.WriteString(chunk); err != nil {
					f.Close()
					t.Fatal(err)
				}
				written += int64(len(chunk))
			}
			if _, err := f.WriteAt(tc.secret, tc.offset); err != nil {
				f.Close()
				t.Fatal(err)
			}
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
			logDir := t.TempDir()
			w := &Workspace{Paths: layout.Paths{Out: outDir}, LogDir: logDir}
			tail, stagedPath := w.StageLocalLog("round-1-test.log")
			if stagedPath != "" || !strings.HasPrefix(tail, "[credential withheld: ") || strings.Contains(tail, tc.forbidden) {
				t.Fatalf("StageLocalLog = (%q, %q)", tail, stagedPath)
			}
			entries, err := os.ReadDir(logDir)
			if err != nil || len(entries) != 0 {
				t.Fatalf("ReadDir(logDir) = %d, %v", len(entries), err)
			}
		})
	}
}

func TestArchivePassAndPrepareDirsPreserveAttempts(t *testing.T) {
	t.Parallel()
	ly := layout.Layout{Work: t.TempDir(), State: t.TempDir()}
	p := ly.For("arch-1")
	if err := os.MkdirAll(filepath.Join(p.Out, "logs"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p.Out, "logs", "round-1-test.log"), []byte("ok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Symlink(outside, filepath.Join(p.Out, "logs", "leak.log"))

	for i := 1; i <= MaxArchivedPasses+2; i++ {
		resBytes := []byte(`{"task_id":"arch-1","outcome":"failed"}` + "\n")
		dst, err := ArchivePass(p.State, p.Out, resBytes)
		if err != nil {
			t.Fatalf("ArchivePass(%d) = %v", i, err)
		}
		if _, err := os.Stat(filepath.Join(dst, "logs", "round-1-test.log")); err != nil {
			t.Fatalf("archived log missing: %v", err)
		}
		if _, err := os.Lstat(filepath.Join(dst, "logs", "leak.log")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("symlink log was copied into archive: %v", err)
		}
	}
	attemptsDir := filepath.Join(p.State, AttemptsDir)
	entries, err := os.ReadDir(attemptsDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != MaxArchivedPasses {
		t.Fatalf("archived pass count = %d, want %d", len(entries), MaxArchivedPasses)
	}
	if _, err := os.Stat(filepath.Join(attemptsDir, "0001")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("oldest pass 0001 was not pruned: %v", err)
	}
	if _, err := os.Stat(filepath.Join(attemptsDir, "0012", "result.json")); err != nil {
		t.Fatalf("newest pass 0012 missing: %v", err)
	}

	if _, err := PrepareResumeDirs(p); err != nil {
		t.Fatalf("PrepareResumeDirs = %v", err)
	}
	if _, err := os.Stat(filepath.Join(attemptsDir, "0012", "result.json")); err != nil {
		t.Fatalf("PrepareResumeDirs wiped attempts: %v", err)
	}
	if err := PrepareCleanDirs(p); err != nil {
		t.Fatalf("PrepareCleanDirs = %v", err)
	}
	if _, err := os.Stat(filepath.Join(attemptsDir, "0012", "result.json")); err != nil {
		t.Fatalf("PrepareCleanDirs wiped attempts: %v", err)
	}
	if _, err := os.Stat(filepath.Join(p.Out, "logs", "round-1-test.log")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("PrepareCleanDirs kept old out log: %v", err)
	}

	// Symlinked out/logs pointing outside out/ must not copy files into the archive.
	symState := t.TempDir()
	symOut := filepath.Join(symState, "out")
	if err := os.MkdirAll(symOut, 0o700); err != nil {
		t.Fatal(err)
	}
	outsideDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(outsideDir, "secret.log"), []byte("top-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideDir, filepath.Join(symOut, "logs")); err != nil {
		t.Fatal(err)
	}
	symDst, err := ArchivePass(symState, symOut, []byte(`{"task_id":"sym-1","outcome":"failed"}`+"\n"))
	if err != nil {
		t.Fatalf("ArchivePass(symlinked logs dir) = %v", err)
	}
	symEntries, err := os.ReadDir(filepath.Join(symDst, "logs"))
	if err != nil {
		t.Fatal(err)
	}
	if len(symEntries) != 0 {
		t.Fatalf("symlinked out/logs copied %d outside files into archive", len(symEntries))
	}

	// Deterministic regression test for FIFO replacement between Lstat and open on archive inputs.
	fifoDir := t.TempDir()
	fifoTarget := filepath.Join(fifoDir, "round-1.log")
	if err := os.WriteFile(fifoTarget, []byte("ok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fifoRoot, err := os.OpenRoot(fifoDir)
	if err != nil {
		t.Fatal(err)
	}
	defer fifoRoot.Close()
	origInfo, err := fifoRoot.Lstat("round-1.log")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(fifoTarget); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(fifoTarget, 0o600); err != nil {
		t.Fatal(err)
	}
	doneCh := make(chan bool, 1)
	go func() {
		_, ok := readRegularInRootVerified(fifoRoot, "round-1.log", origInfo, MaxStagedLog)
		doneCh <- ok
	}()
	select {
	case ok := <-doneCh:
		if ok {
			t.Fatal("readRegularInRootVerified accepted FIFO swapped after Lstat")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("readRegularInRootVerified blocked on FIFO swapped after Lstat")
	}
}

func runTestGitCmd(t *testing.T, args ...string) ([]byte, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", args...)
	proc.Group(cmd, 5*time.Second)
	cmd.Env = testEnv()
	out, err := cmd.CombinedOutput()
	proc.KillGroup(cmd)
	return out, err
}

func TestResolvePlanTargetsShallowNonAncestryAllDriftCases(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git on PATH")
	}
	ctx := context.Background()

	// Create a bare remote and upstream repo at planBaseSHA.
	remote := filepath.Join(t.TempDir(), "remote.git")
	if out, err := runTestGitCmd(t, "init", "-q", "--bare", "-b", "main", remote); err != nil {
		t.Fatalf("init bare: %v: %s", err, out)
	}
	upDir := t.TempDir()
	upRepo := gitx.Repo{WorkTree: upDir, GitDir: filepath.Join(upDir, ".git")}
	if out, err := runTestGitCmd(t, "init", "-q", "-b", "main", upDir); err != nil {
		t.Fatalf("init upstream: %v: %s", err, out)
	}
	runTestGit(t, upRepo, "2026-11-25T10:00:00Z", "remote", "add", "origin", "file://"+remote)
	writeFile(t, upDir, "unchanged.go", "package main\n// stays identical\n")
	writeFile(t, upDir, "modified.go", "package main\n// v1\n")
	writeFile(t, upDir, "deleted.go", "package main\n// gone later\n")
	writeFile(t, upDir, "replaced.go", "package main\n// becomes symlink\n")
	runTestGit(t, upRepo, "2026-11-25T10:00:00Z", "add", "-A")
	runTestGit(t, upRepo, "2026-11-25T10:00:00Z", "commit", "-q", "-m", "plan base")
	planBaseSHA := runTestGit(t, upRepo, "2026-11-25T10:00:00Z", "rev-parse", "HEAD")

	planBlobs, err := upRepo.TargetBlobs(ctx, planBaseSHA, []string{"unchanged.go", "modified.go", "deleted.go", "replaced.go"})
	if err != nil {
		t.Fatal(err)
	}

	// Advance main on upstream by multiple commits so --depth 1 has zero shared local history with planBaseSHA.
	writeFile(t, upDir, "modified.go", "package main\n// v2 modified upstream\n")
	if err := os.Remove(filepath.Join(upDir, "deleted.go")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, upDir, "created_upstream.go", "package main\n// appeared upstream\n")
	if err := os.Remove(filepath.Join(upDir, "replaced.go")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("unchanged.go", filepath.Join(upDir, "replaced.go")); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, upRepo, "2026-11-25T10:01:00Z", "add", "-A")
	runTestGit(t, upRepo, "2026-11-25T10:01:00Z", "commit", "-q", "-m", "upstream drift")

	for i := range 3 {
		writeFile(t, upDir, fmt.Sprintf("unrelated-%d.txt", i), fmt.Sprintf("noise %d\n", i))
		runTestGit(t, upRepo, "2026-11-25T10:02:00Z", "add", "-A")
		runTestGit(t, upRepo, "2026-11-25T10:02:00Z", "commit", "-q", "-m", fmt.Sprintf("unrelated %d", i))
	}
	runTestGit(t, upRepo, "2026-11-25T10:03:00Z", "push", "-q", "origin", "main")

	// Shallow --depth 1 worker checkout: planBaseSHA does NOT exist in worker's git directory.
	workRoot := t.TempDir()
	workerRepo := gitx.Repo{WorkTree: filepath.Join(workRoot, "work"), GitDir: filepath.Join(workRoot, "git")}
	if err := gitx.Clone(ctx, "file://"+remote, "main", workerRepo); err != nil {
		t.Fatalf("gitx.Clone() = %v", err)
	}
	baseSHA, err := workerRepo.HeadSHA(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if baseSHA == planBaseSHA {
		t.Fatalf("expected baseSHA != planBaseSHA, both = %s", baseSHA)
	}
	// Confirm planBaseSHA is absent from the shallow clone.
	if _, err := runTestGitCmd(t, "--git-dir="+workerRepo.GitDir, "cat-file", "-e", planBaseSHA+"^{commit}"); err == nil {
		t.Fatalf("expected planBaseSHA %s to be absent in --depth 1 clone", planBaseSHA)
	}

	w := &Workspace{
		Repo:    workerRepo,
		BaseSHA: baseSHA,
		Task: task.Task{
			PlanBaseSHA: planBaseSHA,
			PlanTargets: []task.PlanTarget{
				{Path: "unchanged.go", BlobSHA: planBlobs["unchanged.go"].BlobSHA, Symbols: []string{"Stay"}},
				{Path: "modified.go", BlobSHA: planBlobs["modified.go"].BlobSHA, Symbols: []string{"Change"}},
				{Path: "deleted.go", BlobSHA: planBlobs["deleted.go"].BlobSHA, Symbols: []string{"Gone"}},
				{Path: "replaced.go", BlobSHA: planBlobs["replaced.go"].BlobSHA, Symbols: []string{"Rep"}},
				{Path: "created_upstream.go", Symbols: []string{"NewUp"}},
				{Path: "still_new.go", Symbols: []string{"StillNew"}},
				{Path: "../invalid.go", Symbols: []string{"Bad"}},
			},
		},
	}
	got, err := w.ResolvePlanTargets(ctx)
	if err != nil {
		t.Fatalf("ResolvePlanTargets() = %v", err)
	}
	if len(got) != 6 {
		t.Fatalf("ResolvePlanTargets() len = %d (%+v), want 6", len(got), got)
	}
	wantDrifts := []struct {
		path    string
		drift   task.PlanTargetDrift
		hasCurr bool
	}{
		{"unchanged.go", task.DriftUnchanged, true},
		{"modified.go", task.DriftModified, true},
		{"deleted.go", task.DriftDeleted, false},
		{"replaced.go", task.DriftModified, false},
		{"created_upstream.go", task.DriftCreatedUpstream, true},
		{"still_new.go", task.DriftPlannedNew, false},
	}
	for i, want := range wantDrifts {
		if got[i].Target.Path != want.path || got[i].Drift != want.drift || (got[i].CurrentSHA != "") != want.hasCurr {
			t.Errorf("got[%d] = %+v; want path=%q drift=%q hasCurr=%v", i, got[i], want.path, want.drift, want.hasCurr)
		}
	}
	if got[0].CurrentSHA != planBlobs["unchanged.go"].BlobSHA {
		t.Errorf("unchanged.go CurrentSHA = %q, want %q", got[0].CurrentSHA, planBlobs["unchanged.go"].BlobSHA)
	}
	if got[1].CurrentSHA == planBlobs["modified.go"].BlobSHA {
		t.Errorf("modified.go CurrentSHA stayed %q", got[1].CurrentSHA)
	}

	// Empty targets or invalid-only targets return nil without error.
	wEmpty := &Workspace{Repo: workerRepo, BaseSHA: baseSHA}
	if empty, err := wEmpty.ResolvePlanTargets(ctx); err != nil || empty != nil {
		t.Fatalf("ResolvePlanTargets(empty) = %+v, %v", empty, err)
	}
	wInvalidOnly := &Workspace{
		Repo:    workerRepo,
		BaseSHA: baseSHA,
		Task:    task.Task{PlanTargets: []task.PlanTarget{{Path: "../escape.go"}}},
	}
	if inv, err := wInvalidOnly.ResolvePlanTargets(ctx); err != nil || inv != nil {
		t.Fatalf("ResolvePlanTargets(invalid only) = %+v, %v", inv, err)
	}
}
