package run

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The repo's setup and checks run through execCommand, as the code the
// agent changed. These pin what it promises them.

func TestACheckRunsInTheCheckoutWithOnlyItsEnvironment(t *testing.T) {
	dir := t.TempDir()
	var log bytes.Buffer
	env := []string{"PATH=" + os.Getenv("PATH"), "CHECK_SAYS=hello"}
	script := `pwd; echo "$CHECK_SAYS"; echo "${HOME-no home}"; echo oops >&2`
	if err := execCommand(t.Context(), dir, env, []string{"sh", "-c", script}, &log); err != nil {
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
	// It gets the environment it is given, and nothing of the worker's own.
	if lines[1] != "hello" || lines[2] != "no home" || lines[3] != "oops" {
		t.Errorf("log = %q; want its own variable, no HOME, and stderr logged too", lines[1:])
	}
}

func TestAFailingCheckFails(t *testing.T) {
	err := execCommand(t.Context(), t.TempDir(), testEnv(), []string{"sh", "-c", "exit 3"}, nil)
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 3 {
		t.Fatalf("execCommand() = %v; want its exit status", err)
	}
}

func TestAnEmptyCommandIsRefused(t *testing.T) {
	if err := execCommand(t.Context(), t.TempDir(), testEnv(), nil, nil); err == nil || !strings.Contains(err.Error(), "empty command") {
		t.Fatalf("execCommand() = %v", err)
	}
}

func TestWhatACheckLeavesRunningIsKilled(t *testing.T) {
	// The check leaves a job behind that would mark a file a second later.
	// Its output goes elsewhere, so it doesn't hold the log open.
	marker := filepath.Join(t.TempDir(), "outlived")
	env := append(testEnv(), "MARKER="+marker)
	script := `(sleep 1; touch "$MARKER") >/dev/null 2>&1 &`
	if err := execCommand(t.Context(), t.TempDir(), env, []string{"sh", "-c", script}, nil); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Second)
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("what the check left running outlived it")
	}
}

func TestACheckPastItsTimeIsStopped(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := execCommand(ctx, t.TempDir(), testEnv(), []string{"sleep", "30"}, nil)
	if took := time.Since(start); err == nil || took > 15*time.Second {
		t.Fatalf("execCommand() = %v after %s", err, took)
	}
}
