package main

import (
	"fmt"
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

func TestAWorkerOfItsOwnRefusesRepoConfigsItCouldChange(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can change anything")
	}
	home := t.TempDir()
	t.Setenv("HOME", home) // no login of the owner's here, so the key guard passes
	configs := filepath.Join(home, "configs")
	if err := os.MkdirAll(configs, 0o700); err != nil {
		t.Fatal(err)
	}
	shipped, err := os.ReadFile("../../config/repos/kodalitywasm.json")
	if err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(configs, "kodalitywasm.json")
	if err := os.WriteFile(cfg, shipped, 0o600); err != nil {
		t.Fatal(err)
	}
	args := []string{"--app", filepath.Join(home, "github-app.json"), "--config", configs, "--task", "unused.json"}
	// The guard names the folder as it resolves: on a Mac the temporary
	// folder is under /var, a link to /private/var.
	realConfigs, err := filepath.EvalSymlinks(configs)
	if err != nil {
		t.Fatal(err)
	}
	// Code a check runs, as this user, could rewrite them for every later
	// task.
	if code, err := runCmd(args); code != 1 || err == nil || !strings.Contains(err.Error(), "this user owns "+realConfigs) {
		t.Fatalf("runCmd() with configs it owns = %d, %v", code, err)
	}
	// Read-only isn't enough: it owns them, so it could make them writable
	// again.
	if err := os.Chmod(cfg, 0o400); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(configs, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(configs, 0o700) })
	if code, err := runCmd(args); code != 1 || err == nil || !strings.Contains(err.Error(), "this user owns "+realConfigs) {
		t.Fatalf("runCmd() with read-only configs it owns = %d, %v", code, err)
	}
	// Folders another user owns and this one can't write are taken, as far
	// as the missing task.
	if closed := closedFolder(); closed != "" {
		root := append([]string{}, args...)
		root[3] = closed
		if code, err := runCmd(root); code != 1 || err == nil || strings.Contains(err.Error(), "could rewrite") || !strings.Contains(err.Error(), "unused.json") {
			t.Fatalf("runCmd(--config %s) = %d, %v; want past the guard to the missing task", closed, code, err)
		}
	} else {
		t.Log("no system folder here is closed to this user, so that case goes untried")
	}
	// On a single-user machine the owner's own configs are taken.
	if code, err := runCmd(append(args, "--shared-user")); code != 1 || err == nil || strings.Contains(err.Error(), "could rewrite") {
		t.Fatalf("runCmd(--shared-user) = %d, %v; want past the guard", code, err)
	}
}

// closedFolder is a system folder another user owns and keeps closed to
// this one, all the way up, or "" where none of the usual ones is: on
// GitHub's runners, /usr/share is the runner's own to write.
func closedFolder() string {
	for _, dir := range []string{"/usr/share", "/usr/lib", "/usr/bin", "/bin", "/sbin", "/etc"} {
		realDir, err := filepath.EvalSymlinks(dir)
		if err != nil {
			continue
		}
		if judgeConfigs(realDir, nil, os.Getuid(), lookPath) == nil {
			return dir
		}
	}
	return ""
}

func TestTheConfigsAreReadThroughTheFolderJudged(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can change anything")
	}
	closed := closedFolder()
	if closed == "" {
		t.Skip("no system folder here is closed to this user")
	}
	realClosed, err := filepath.EvalSymlinks(closed)
	if err != nil {
		t.Fatal(err)
	}
	// A link this user owns, to a folder it can't change: judged by where
	// it leads, and then read there, so pointing the link elsewhere later
	// changes nothing.
	link := filepath.Join(t.TempDir(), "configs")
	if err := os.Symlink(closed, link); err != nil {
		t.Fatal(err)
	}
	e := &env{configDir: link}
	if err := e.configGuard(false); err != nil {
		t.Fatalf("configGuard() = %v", err)
	}
	if e.configDir != realClosed {
		t.Fatalf("configDir = %s after the guard; want the folder it judged, %s", e.configDir, realClosed)
	}
}

func TestTheConfigsMustBeAnotherUsersAndClosedAllTheWayUp(t *testing.T) {
	const me, owner, root = 501, 502, 0
	// A layout like Machine setup's: the owner's folder in /Users/Shared,
	// which root owns and leaves open to all, but sticky.
	good := map[string]pathState{
		"/":                                     {uid: root, dir: true},
		"/Users":                                {uid: root, dir: true},
		"/Users/Shared":                         {uid: root, dir: true, sticky: true, writable: true},
		"/Users/Shared/repos":                   {uid: owner, dir: true},
		"/Users/Shared/repos/kodalitywasm.json": {uid: owner},
	}
	judge := func(change func(map[string]pathState)) error {
		states := map[string]pathState{}
		for k, v := range good {
			states[k] = v
		}
		if change != nil {
			change(states)
		}
		look := func(p string) (pathState, error) {
			st, ok := states[p]
			if !ok {
				return pathState{}, fmt.Errorf("no %s", p)
			}
			return st, nil
		}
		return judgeConfigs("/Users/Shared/repos", []string{"/Users/Shared/repos/kodalitywasm.json"}, me, look)
	}
	if err := judge(nil); err != nil {
		t.Fatalf("judgeConfigs(the owner's folder in /Users/Shared) = %v", err)
	}
	for name, c := range map[string]struct {
		change func(map[string]pathState)
		says   string
	}{
		"a config this user owns": {func(m map[string]pathState) {
			m["/Users/Shared/repos/kodalitywasm.json"] = pathState{uid: me}
		}, "this user owns /Users/Shared/repos/kodalitywasm.json"},
		"a config it can write": {func(m map[string]pathState) {
			m["/Users/Shared/repos/kodalitywasm.json"] = pathState{uid: owner, writable: true}
		}, "this user can write /Users/Shared/repos/kodalitywasm.json"},
		"a config that is a link": {func(m map[string]pathState) {
			m["/Users/Shared/repos/kodalitywasm.json"] = pathState{uid: owner, link: true}
		}, "is a link"},
		"the folder, writable by its group": {func(m map[string]pathState) {
			m["/Users/Shared/repos"] = pathState{uid: owner, dir: true, writable: true}
		}, "this user can write /Users/Shared/repos"},
		"a folder above that it owns": {func(m map[string]pathState) {
			m["/Users"] = pathState{uid: me, dir: true}
		}, "this user owns /Users, so it could replace /Users/Shared"},
		"a folder above it can write, not sticky": {func(m map[string]pathState) {
			m["/Users/Shared"] = pathState{uid: root, dir: true, writable: true}
		}, "this user can write /Users/Shared, so it could replace /Users/Shared/repos"},
	} {
		if err := judge(c.change); err == nil || !strings.Contains(err.Error(), c.says) {
			t.Errorf("%s: judgeConfigs() = %v, want it refused, saying %q", name, err, c.says)
		}
	}
}

func TestEachCommandsConfigsDefaultToTheFrameworksFolder(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	_, e := newFlags("run")
	if want := filepath.Join(home, ".agy-sdlc", "repos"); e.configDir != want {
		t.Fatalf("--config defaults to %s, want %s", e.configDir, want)
	}
}

func TestVersionSaysWhichBuild(t *testing.T) {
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
