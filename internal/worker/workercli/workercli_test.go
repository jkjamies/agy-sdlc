package workercli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/lock"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/worker/worker"
)

func TestKeyGuardAndOwnerLoginHelpers(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	work, state, queue := DefaultPaths(home)
	if !strings.HasSuffix(work, "work") || !strings.HasSuffix(state, "state") || !strings.HasSuffix(queue, "queue") {
		t.Fatalf("DefaultPaths = %q %q %q", work, state, queue)
	}
	if _, ok := ReadableOwnerLogin(""); ok {
		t.Fatal("ReadableOwnerLogin found nonexistent file")
	}

	login := filepath.Join(home, "owner-login.json")
	if err := os.WriteFile(login, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if p, ok := ReadableOwnerLogin(login); !ok || p != login {
		t.Fatalf("ReadableOwnerLogin = %q, %v; want %q, true", p, ok, login)
	}
	if paths := OwnerLoginSecretPaths("~/owner-login.json"); len(paths) != 2 || paths[0] != login {
		t.Fatalf("OwnerLoginSecretPaths = %v", paths)
	}

	var stderr bytes.Buffer
	opts := Options{
		Binary:         "adk-worker",
		ReadableSecret: func() (string, bool) { return login, true },
		Stderr:         &stderr,
	}
	if err := KeyGuard(opts, false); err == nil || !strings.Contains(err.Error(), login) {
		t.Fatalf("KeyGuard(false) = %v", err)
	}
	if err := KeyGuard(opts, true); err != nil || !strings.Contains(stderr.String(), "warning:") {
		t.Fatalf("KeyGuard(true) = %v, stderr=%q", err, stderr.String())
	}
}

func TestLoadTaskReportExitCodeAndPrintable(t *testing.T) {
	t.Parallel()
	if _, _, err := LoadTask(""); err == nil || !strings.Contains(err.Error(), "--task is required") {
		t.Fatalf("LoadTask(\"\") = %v", err)
	}
	dir := t.TempDir()
	taskFile := filepath.Join(dir, "t.json")
	valid := `{"id":"t-1","kind":"new","repo":"demo","base_ref":"main","ticket":{"source":"github","key":"o/r#1","title":"Fix"},"repo_config":{"clone_url":"git@github.com:o/r.git","base_branch":"main"}}`
	if err := os.WriteFile(taskFile, []byte(valid), 0o600); err != nil {
		t.Fatal(err)
	}
	tk, cfg, err := LoadTask(taskFile)
	if err != nil || tk.ID != "t-1" || cfg.Name != "demo" {
		t.Fatalf("LoadTask() = %+v, %+v, %v", tk, cfg, err)
	}

	var out bytes.Buffer
	ly := layout.Layout{Work: filepath.Join(dir, "w"), State: filepath.Join(dir, "s")}
	Report(&out, task.Result{TaskID: "t-1", Outcome: task.ReadyForPR, Reason: "ok\x1b[31m", Model: &task.Model{ID: "gemini-2.5-pro"}}, ly, "adk")
	if !strings.Contains(out.String(), "t-1: ready_for_pr") || strings.Contains(out.String(), "\x1b") {
		t.Fatalf("Report() = %q", out.String())
	}
	out.Reset()
	Report(&out, task.Result{TaskID: "t-2", Outcome: task.Failed}, ly, "adk")
	if !strings.Contains(out.String(), "a model adk didn't name") {
		t.Fatalf("Report(nil model) = %q", out.String())
	}

	for o, want := range map[task.Outcome]int{
		task.ReadyForPR: 0,
		task.NeedsHuman: 2,
		task.Unreviewed: 3,
		task.Failed:     1,
	} {
		if got := ExitCode(o); got != want {
			t.Errorf("ExitCode(%s) = %d, want %d", o, got, want)
		}
	}
	if got := Printable("a\nb\x1b[2Jc\u202e"); got != "ab[2Jc" {
		t.Fatalf("Printable() = %q", got)
	}
}

func TestServeValidationEmptyQueueAndVersion(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	var out bytes.Buffer
	if code, err := Version(&out, "adk-worker", "v1.0.0", nil); code != 0 || err != nil || !strings.Contains(out.String(), "adk-worker v1.0.0") {
		t.Fatalf("Version() = %d, %v, %q", code, err, out.String())
	}
	if code, err := Version(&out, "adk-worker", "dev", []string{"extra"}); code != 1 || err == nil {
		t.Fatalf("Version(extra) = %d, %v", code, err)
	}

	opts := Options{
		Binary:    "adk-worker",
		WorkRoot:  filepath.Join(home, "work"),
		StateRoot: filepath.Join(home, "state"),
		Stdout:    &out,
		Stderr:    &out,
	}
	for _, bad := range []ServeRequest{
		{Concurrency: 0, Idle: time.Second},
		{Concurrency: worker.MaxConcurrency + 1, Idle: time.Second},
		{Concurrency: 1, Idle: 0},
		{Concurrency: 1, Idle: time.Second, Connect: "/tmp/sock", QueueSet: true},
		{Concurrency: 1, Idle: time.Second, Connect: "/tmp/sock"},
	} {
		if code, err := Serve(opts, bad); code == 0 || err == nil {
			t.Errorf("Serve(%+v) = %d, %v; want error", bad, code, err)
		}
	}
	code, err := Serve(opts, ServeRequest{
		QueueDir:    filepath.Join(home, "queue"),
		Concurrency: 2,
		Idle:        time.Second,
		Once:        true,
	})
	if code != 0 || err != nil {
		t.Fatalf("Serve(once empty) = %d, %v", code, err)
	}

	// Serve refuses readable secret without --shared-user, bad layout, busy worker lock, and bad remote socket.
	optsGuard := opts
	optsGuard.ReadableSecret = func() (string, bool) { return "/secret/login.json", true }
	if code, err := Serve(optsGuard, ServeRequest{QueueDir: filepath.Join(home, "queue"), Concurrency: 1, Idle: time.Second, Once: true}); code == 0 || err == nil {
		t.Fatalf("Serve(readable secret) = %d, %v; want error", code, err)
	}
	optsBadLayout := opts
	optsBadLayout.StateRoot = filepath.Join(opts.WorkRoot, "nested")
	if code, err := Serve(optsBadLayout, ServeRequest{QueueDir: filepath.Join(home, "queue"), Concurrency: 1, Idle: time.Second, Once: true}); code == 0 || err == nil {
		t.Fatalf("Serve(bad layout) = %d, %v; want error", code, err)
	}
	optsSecrets := opts
	optsSecrets.Secrets = func() []string { return []string{"/secret/a"} }
	if code, err := Serve(optsSecrets, ServeRequest{Connect: filepath.Join(home, "missing.sock"), SharedUser: true, Concurrency: 1, Idle: time.Second, Once: true}); code == 0 || err == nil {
		t.Fatalf("Serve(missing remote socket) = %d, %v; want error", code, err)
	}

	ly, err := layout.New(opts.WorkRoot, opts.StateRoot)
	if err != nil {
		t.Fatal(err)
	}
	relWorker, err := lock.Acquire(filepath.Join(ly.State, layout.LocksDir), "worker")
	if err != nil {
		t.Fatal(err)
	}
	if code, err := Serve(opts, ServeRequest{QueueDir: filepath.Join(home, "queue"), Concurrency: 1, Idle: time.Second, Once: true}); code == 0 || err == nil {
		t.Fatalf("Serve(worker lock busy) = %d, %v; want error", code, err)
	}
	relWorker()
}

func TestRunValidationLocksAndDefaultHelpers(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	var out bytes.Buffer
	opts := Options{
		WorkRoot:  filepath.Join(home, "work"),
		StateRoot: filepath.Join(home, "state"),
		Stdout:    &out,
		Stderr:    &out,
	}
	if opts.binary() != "worker" || opts.runtimeLabel() != "the agent" {
		t.Fatalf("default labels = %q, %q", opts.binary(), opts.runtimeLabel())
	}
	var empty Options
	if empty.stdout() == nil || empty.stderr() == nil {
		t.Fatal("default stdout/stderr should not be nil")
	}
	if err := KeyGuard(empty, false); err != nil {
		t.Fatalf("KeyGuard(nil) = %v", err)
	}
	if err := KeyGuard(Options{ReadableSecret: func() (string, bool) { return "", false }}, false); err != nil {
		t.Fatalf("KeyGuard(false) = %v", err)
	}

	// KeyGuard failure.
	guarded := opts
	guarded.ReadableSecret = func() (string, bool) { return "/secret/login.json", true }
	if code, err := Run(guarded, RunRequest{TaskPath: "unused.json"}); code != 1 || err == nil {
		t.Fatalf("Run(guarded) = %d, %v; want error", code, err)
	}
	// Missing task path.
	if code, err := Run(opts, RunRequest{}); code != 1 || err == nil {
		t.Fatalf("Run(empty task) = %d, %v; want error", code, err)
	}

	taskFile := filepath.Join(home, "task.json")
	valid := `{"id":"t-run-1","kind":"new","repo":"demo","base_ref":"main","ticket":{"source":"github","key":"o/r#1","title":"Fix"},"repo_config":{"clone_url":"git@github.com:o/r.git","base_branch":"main"}}`
	if err := os.WriteFile(taskFile, []byte(valid), 0o600); err != nil {
		t.Fatal(err)
	}
	// Bad layout (state inside work).
	badLayout := opts
	badLayout.StateRoot = filepath.Join(opts.WorkRoot, "state")
	if code, err := Run(badLayout, RunRequest{TaskPath: taskFile}); code != 1 || err == nil {
		t.Fatalf("Run(bad layout) = %d, %v; want error", code, err)
	}
	// Task lock already held.
	ly, err := layout.New(opts.WorkRoot, opts.StateRoot)
	if err != nil {
		t.Fatal(err)
	}
	relTask, err := lock.Acquire(filepath.Join(ly.State, layout.LocksDir), "task-t-run-1")
	if err != nil {
		t.Fatal(err)
	}
	if code, err := Run(opts, RunRequest{TaskPath: taskFile}); code != 1 || err == nil {
		t.Fatalf("Run(task lock held) = %d, %v; want error", code, err)
	}
	relTask()

	// Execute error (no NewAgent configured).
	if code, err := Run(opts, RunRequest{TaskPath: taskFile}); code != 1 || err == nil {
		t.Fatalf("Run(no factory) = %d, %v; want error", code, err)
	}
	// Report with empty runtime label uses default phrasing.
	out.Reset()
	Report(&out, task.Result{TaskID: "t-3", Outcome: task.Failed}, ly, "")
	if !strings.Contains(out.String(), "a model the agent didn't name") {
		t.Fatalf("Report(empty label) = %q", out.String())
	}
}
