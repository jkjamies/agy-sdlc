package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeConfig writes an App config naming a login file, which it writes
// too.
func writeConfig(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	login := filepath.Join(dir, "github-user.json")
	if err := os.WriteFile(login, []byte(`{"login":"jkjamies","access_token":"ghu_test"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "github-app.json")
	if err := os.WriteFile(path, []byte(strings.ReplaceAll(body, "LOGIN", login)), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRunRefusesAUserWhoCanReadTheLogin(t *testing.T) {
	t.Setenv("HOME", t.TempDir()) // so the guard sees only this test's login
	appPath := writeConfig(t, `{"client_id":"Iv23test","login":"LOGIN","owner":"jkjamies"}`)
	code, err := runCmd([]string{"--app", appPath, "--task", "unused.json"})
	if code != 1 || err == nil || !strings.Contains(err.Error(), "a GitHub credential of the owner's") {
		t.Fatalf("runCmd() = %d, %v", code, err)
	}
	// --shared-user gets past the guard, to the missing task file.
	code, err = runCmd([]string{"--app", appPath, "--task", "unused.json", "--shared-user"})
	if code != 1 || err == nil || strings.Contains(err.Error(), "credential") {
		t.Fatalf("runCmd(--shared-user) = %d, %v", code, err)
	}
}

func TestServeTakesOneWayToTheQueue(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	code, err := serveCmd([]string{"--work", filepath.Join(root, "work"), "--state", filepath.Join(root, "state"),
		"--app", filepath.Join(root, "no-app.json"), "--queue", filepath.Join(root, "queue"), "--connect", filepath.Join(root, "worker.sock"), "--once"})
	if code != 1 || err == nil || !strings.Contains(err.Error(), "give one") {
		t.Fatalf("serveCmd() = %d, %v; --connect and --queue together must be refused", code, err)
	}
}

func TestConnectNeedsTheOwnersLogin(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	code, err := serveCmd([]string{"--work", filepath.Join(root, "work"), "--state", filepath.Join(root, "state"),
		"--app", filepath.Join(root, "no-app.json"), "--connect", filepath.Join(root, "worker.sock"), "--once"})
	if code != 1 || err == nil || !strings.Contains(err.Error(), "--owner-login") {
		t.Fatalf("serveCmd() = %d, %v; the guard must be told where the owner's login is", code, err)
	}
}

func TestTheOwnersLoginIsChecked(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	login := filepath.Join(t.TempDir(), "github-user.json")
	if err := os.WriteFile(login, []byte("not really a login"), 0o600); err != nil {
		t.Fatal(err)
	}
	e := &env{appPath: filepath.Join(t.TempDir(), "none.json"), ownerLogin: login}
	if err := e.keyGuard(false); err == nil || !strings.Contains(err.Error(), login) {
		t.Fatalf("keyGuard() = %v; a readable owner's login must stop the worker", err)
	}
	e.ownerLogin = filepath.Join(t.TempDir(), "elsewhere.json") // one this user can't open
	if err := e.keyGuard(false); err != nil {
		t.Fatalf("keyGuard() = %v", err)
	}
}

func TestTheAgentsWordsDriveNoTerminal(t *testing.T) {
	got := printable("blocked\nKW-9: ready_for_pr (verified)\x1b]0;PWNED\x07\x1b[2J\u009b\u202e")
	if strings.ContainsAny(got, "\n\x1b\x07\u009b\u202e") {
		t.Fatalf("printable() = %q", got)
	}
}

func TestServeNeedsAPauseOnAnEmptyQueue(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	code, err := serveCmd([]string{"--work", filepath.Join(root, "work"), "--state", filepath.Join(root, "state"),
		"--app", filepath.Join(root, "no-app.json"), "--queue", filepath.Join(root, "queue"), "--idle", "0", "--once"})
	if code != 1 || err == nil || !strings.Contains(err.Error(), "--idle") {
		t.Fatalf("serveCmd(--idle 0) = %d, %v; a zero pause would poll the queue without rest", code, err)
	}
}

func TestEachCommandsFlagsDefaultToTheFrameworksFolder(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	_, e := newFlags("run")
	if want := filepath.Join(home, ".agy-sdlc", "work"); e.workRoot != want {
		t.Fatalf("--work defaults to %s, want %s", e.workRoot, want)
	}
	if want := filepath.Join(home, ".agy-sdlc", "state"); e.stateRoot != want {
		t.Fatalf("--state defaults to %s, want %s", e.stateRoot, want)
	}
	if want := filepath.Join(home, ".agy-sdlc", "github-app.json"); e.appPath != want {
		t.Fatalf("--app defaults to %s, want %s", e.appPath, want)
	}
}

func TestServeStopsOnAnEmptyQueueWithOnce(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	code, err := serveCmd([]string{
		"--work", filepath.Join(root, "work"),
		"--state", filepath.Join(root, "state"),
		"--app", filepath.Join(root, "no-app.json"),
		"--queue", filepath.Join(root, "queue"),
		"--once",
	})
	if code != 0 || err != nil {
		t.Fatalf("serveCmd(--once) on empty queue = %d, %v", code, err)
	}
}

func TestVersionSaysWhichBuild(t *testing.T) {
	if len(commands()) == 0 {
		t.Fatal("commands() is empty")
	}
	out := captureStdout(t, func() {
		if code, err := versionCmd(nil); code != 0 || err != nil {
			t.Fatalf("versionCmd() = %d, %v", code, err)
		}
	})
	if !strings.HasPrefix(out, "agy-worker dev") {
		t.Fatalf("version printed %q", out)
	}
	if code, err := versionCmd([]string{"extra"}); code != 1 || err == nil {
		t.Fatalf("versionCmd(extra) = %d, %v", code, err)
	}
}

// captureStdout is what f prints.
func captureStdout(t *testing.T, f func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	saved := os.Stdout
	os.Stdout = w
	defer func() { os.Stdout = saved }()
	f()
	w.Close()
	b, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
