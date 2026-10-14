package main

import (
	"context"
	"errors"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/queue"
	"github.com/jkjamies/agy-sdlc/internal/task"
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

type flakyQueue struct {
	localQueue
	fails, calls int
	err          error
}

func (f *flakyQueue) Finish(string, queue.Done, string) error {
	f.calls++
	if f.calls <= f.fails {
		return f.err
	}
	return nil
}

func (f *flakyQueue) Requeue() (int, error) {
	f.calls++
	if f.calls <= f.fails {
		return 0, f.err
	}
	return 0, nil
}

func TestAReportIsTriedAgainOnlyWhenItWasLost(t *testing.T) {
	saved := finishWait
	finishWait = time.Millisecond
	t.Cleanup(func() { finishWait = saved })
	lost := errors.New("the orchestrator's socket: connection refused")
	q := &flakyQueue{fails: 2, err: lost}
	if err := finish(context.Background(), q, "c", queue.Done{TaskID: "KW-1"}, ""); err != nil || q.calls != 3 {
		t.Fatalf("finish() = %v after %d calls; a lost report must be tried again", err, q.calls)
	}
	q = &flakyQueue{fails: 100, err: lost}
	if err := finish(context.Background(), q, "c", queue.Done{TaskID: "KW-1"}, ""); err == nil || q.calls != finishTries {
		t.Fatalf("finish() = %v after %d calls; it must give up after %d", err, q.calls, finishTries)
	}
	// A refusal is the orchestrator's answer; asking again won't change it.
	q = &flakyQueue{fails: 100, err: &queue.StatusError{Code: 409, Msg: "not claimed"}}
	if err := finish(context.Background(), q, "c", queue.Done{TaskID: "KW-1"}, ""); !queue.Refused(err) || q.calls != 1 {
		t.Fatalf("finish() = %v after %d calls; a refusal must not be tried again", err, q.calls)
	}
}

func TestStartingWaitsForTheOrchestrator(t *testing.T) {
	q := &flakyQueue{fails: 3, err: errors.New("the orchestrator's socket: no such file or directory")}
	if _, err := requeue(context.Background(), q, time.Millisecond); err != nil || q.calls != 4 {
		t.Fatalf("requeue() = %v after %d calls; it must wait for the socket", err, q.calls)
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

// socketGroup is a group the current user is in that a worker socket may
// use: not its primary group, and not one every user is in.
func socketGroup(t *testing.T) string {
	t.Helper()
	me, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	ids, err := me.GroupIds()
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		g, err := user.LookupGroupId(id)
		if err != nil || id == me.Gid {
			continue
		}
		switch strings.ToLower(g.Name) {
		case "staff", "everyone", "admin", "wheel", "users", "localaccounts", "root":
			continue
		}
		return g.Name
	}
	t.Skip("this user is in no group a socket could be shared through")
	return ""
}

func TestAReportOutlastsARealOrchestratorRestart(t *testing.T) {
	saved := finishWait
	finishWait = 100 * time.Millisecond
	t.Cleanup(func() { finishWait = saved })
	group := socketGroup(t)
	short, err := os.MkdirTemp("/tmp", "agyw-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(short) })
	sock := filepath.Join(short, "s", "worker.sock")
	q := queue.Dir{Root: t.TempDir(), Lock: &sync.Mutex{}}
	outputs := t.TempDir()
	start := func() *http.Server {
		ln, err := queue.ListenUnix(sock, group)
		if err != nil {
			t.Fatal(err)
		}
		srv := (&queue.Server{Queue: q, Outputs: outputs}).HTTPServer()
		go srv.Serve(ln)
		return srv
	}
	srv := start()
	if err := q.Push(task.Task{ID: "KW-1"}); err != nil {
		t.Fatal(err)
	}
	remote := queue.Remote{Socket: sock}
	_, claim, _, err := remote.Claim()
	if err != nil {
		t.Fatal(err)
	}
	// The orchestrator stops while the worker is about to report.
	srv.Close()
	done := make(chan error, 1)
	go func() {
		done <- finish(context.Background(), remote, claim, queue.Done{TaskID: "KW-1", Outcome: task.Failed, Reason: "x"}, "")
	}()
	time.Sleep(250 * time.Millisecond)
	srv = start() // and comes back
	defer srv.Close()
	if err := <-done; err != nil {
		t.Fatalf("finish() = %v; the report must outlast a restart", err)
	}
	if results, _, _ := q.Results(); len(results) != 1 {
		t.Fatalf("Results() = %+v", results)
	}
}

// orderQueue records the calls made to it, and fails the first claim as
// if its answer were lost.
type orderQueue struct {
	localQueue
	calls []string
}

func (o *orderQueue) Claim() (queue.Item, string, bool, error) {
	o.calls = append(o.calls, "claim")
	if len(o.calls) == 1 {
		return queue.Item{}, "", false, errors.New("the orchestrator's socket: EOF")
	}
	return queue.Item{}, "", false, nil
}

func (o *orderQueue) Requeue() (int, error) {
	o.calls = append(o.calls, "requeue")
	return 1, nil
}

func TestAClaimWhoseAnswerWasLostIsPutBack(t *testing.T) {
	q := &orderQueue{}
	c := &claimer{q: q}
	c.claim()
	c.claim()
	c.claim()
	if got := strings.Join(q.calls, ","); got != "claim,requeue,claim,claim" {
		t.Fatalf("calls = %s; a lost claim must be put back, once, before the next", got)
	}
}
