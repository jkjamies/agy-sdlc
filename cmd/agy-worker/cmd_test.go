package main

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jkjamies/agy-sdlc/internal/platform/app"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/publisher/flow"
)

// writeConfig writes global github-app.json defaults and an accounts/<id>.json
// naming a login file, which it writes too.
func writeConfig(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	login := filepath.Join(dir, "github-user-jkjamies-app.json")
	tok := "ghu" + "_test"
	if err := os.WriteFile(login, []byte(`{"login":"jkjamies","access_token":"`+tok+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "github-app.json")
	if err := os.WriteFile(path, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	accts := filepath.Join(dir, "accounts")
	if err := os.MkdirAll(accts, 0o700); err != nil {
		t.Fatal(err)
	}
	acctPath := filepath.Join(accts, "jkjamies-app.json")
	if err := os.WriteFile(acctPath, []byte(strings.ReplaceAll(body, "LOGIN", login)), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRunRefusesAUserWhoCanReadTheLogin(t *testing.T) {
	t.Setenv("HOME", t.TempDir()) // so the guard sees only this test's login
	appPath := writeConfig(t, `{"id":"jkjamies-app","client_id":"Iv23test","login":"LOGIN","owner":"jkjamies"}`)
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

func TestResolveWorkerAccountAndFindOverride(t *testing.T) {
	reg := app.Registry{
		Order: []string{"alice-app", "bob-token"},
		Accounts: map[string]app.Account{
			"alice-app": {ID: "alice-app", ClientID: "Iv23A", Owner: "alice"},
			"bob-token": {ID: "bob-token", AuthMode: app.AuthToken, Owner: "bob"},
		},
	}
	soleReg := app.Registry{
		Order:    []string{"alice-app"},
		Accounts: map[string]app.Account{"alice-app": {ID: "alice-app", ClientID: "Iv23A", Owner: "alice"}},
	}
	overrides := []app.RepoOverride{
		{Repo: "svc", Account: "alice-app", FullName: "org-a/svc", CloneURL: "git@github.com:org-a/svc.git"},
		{Repo: "other", Account: "bob-token", CloneURL: "git@github.com:org-b/other.git"},
		{Repo: "ambig", Ambiguous: true, FullName: "org-shared/ambig"},
		{Repo: "unbound", FullName: "org-shared/unbound"},
	}
	stateRoot := t.TempDir()
	dirs := flow.Dirs{Own: stateRoot}
	prDir := filepath.Join(stateRoot, "prs")
	if err := os.MkdirAll(prDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(prDir, "svc-7.json"), []byte(`{"account":"bob-token"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(prDir, "svc-8.json"), []byte(`{not json`), 0o600); err != nil {
		t.Fatal(err)
	}

	// Flag takes precedence, then cfgAccount, then pinned PR record, then repo override, then sole account.
	if got, err := resolveWorkerAccount(reg, overrides, "alice-app", "bob-token", "svc", "", dirs, task.Task{}); err != nil || got != "alice-app" {
		t.Fatalf("flag override = %q, %v", got, err)
	}
	if got, err := resolveWorkerAccount(reg, overrides, "", "bob-token", "svc", "", dirs, task.Task{}); err != nil || got != "bob-token" {
		t.Fatalf("cfgAccount = %q, %v", got, err)
	}
	resolveTask := task.Task{Kind: task.KindResolve, PR: &task.PullRequest{Number: 7}}
	if got, err := resolveWorkerAccount(reg, overrides, "", "", "svc", "", dirs, resolveTask); err != nil || got != "bob-token" {
		t.Fatalf("pinned PR account = %q, %v", got, err)
	}
	if got, err := resolveWorkerAccount(reg, overrides, "", "", "org-a/svc", "", dirs, resolveTask); err != nil || got != "bob-token" {
		t.Fatalf("pinned PR account by FullName = %q, %v", got, err)
	}
	badPRTask := task.Task{Kind: task.KindResolve, PR: &task.PullRequest{Number: 8}}
	if _, err := resolveWorkerAccount(reg, overrides, "", "", "svc", "", dirs, badPRTask); err == nil {
		t.Fatal("corrupt PR record succeeded; want error")
	}
	if got, err := resolveWorkerAccount(reg, overrides, "", "", "org-a/svc", "", dirs, task.Task{}); err != nil || got != "alice-app" {
		t.Fatalf("override by FullName = %q, %v", got, err)
	}
	if got, err := resolveWorkerAccount(reg, overrides, "", "", "missing", "git@github.com:org-b/other.git", dirs, task.Task{}); err != nil || got != "bob-token" {
		t.Fatalf("override by CloneURL = %q, %v", got, err)
	}
	if _, err := resolveWorkerAccount(reg, overrides, "", "", "ambig", "", dirs, task.Task{}); !errors.Is(err, app.ErrUnboundAccount) {
		t.Fatalf("ambiguous repo = %v; want ErrUnboundAccount", err)
	}
	if _, err := resolveWorkerAccount(reg, overrides, "", "", "unbound", "", dirs, task.Task{}); !errors.Is(err, app.ErrUnboundAccount) {
		t.Fatalf("unbound repo = %v; want ErrUnboundAccount", err)
	}
	if got, err := resolveWorkerAccount(soleReg, overrides, "", "", "unknown", "", dirs, task.Task{}); err != nil || got != "alice-app" {
		t.Fatalf("sole default account = %q, %v", got, err)
	}
	if _, err := resolveWorkerAccount(reg, overrides, "", "", "unknown", "", dirs, task.Task{}); !errors.Is(err, app.ErrAccountRequired) {
		t.Fatalf("multi-account default = %v; want ErrAccountRequired", err)
	}
	if _, ok := findWorkerOverride(overrides, "no-match", "not-a-github-url"); ok {
		t.Fatal("findWorkerOverride matched unrelated repo")
	}
	if _, ok := findWorkerOverride(overrides, "org-z/none", ""); ok {
		t.Fatal("findWorkerOverride matched unknown owner/repo")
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
