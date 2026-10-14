package main

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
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

// writeConfig writes an App config naming a fresh key with keyMode.
func writeConfig(t *testing.T, keyMode os.FileMode, body string) string {
	t.Helper()
	dir := t.TempDir()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	keyPath := filepath.Join(dir, "app.pem")
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	if err := os.WriteFile(keyPath, pemBytes, keyMode); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "github-app.json")
	if err := os.WriteFile(path, []byte(strings.ReplaceAll(body, "KEY", keyPath)), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRunRefusesAUserWhoCanReadTheKey(t *testing.T) {
	t.Setenv("HOME", t.TempDir()) // so the guard sees only this test's key
	appPath := writeConfig(t, 0o600, `{"client_id":"Iv23test","private_key":"KEY","owner":"jkjamies"}`)
	code, err := runCmd([]string{"--app", appPath, "--task", "unused.json"})
	if code != 1 || err == nil || !strings.Contains(err.Error(), "can read the GitHub App key") {
		t.Fatalf("runCmd() = %d, %v", code, err)
	}
	// --shared-user gets past the guard, to the missing task file.
	code, err = runCmd([]string{"--app", appPath, "--task", "unused.json", "--shared-user"})
	if code != 1 || err == nil || strings.Contains(err.Error(), "GitHub App key") {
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

func TestConnectNeedsTheOwnersKey(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	code, err := serveCmd([]string{"--work", filepath.Join(root, "work"), "--state", filepath.Join(root, "state"),
		"--app", filepath.Join(root, "no-app.json"), "--connect", filepath.Join(root, "worker.sock"), "--once"})
	if code != 1 || err == nil || !strings.Contains(err.Error(), "--owner-key") {
		t.Fatalf("serveCmd() = %d, %v; the guard must be told where the owner's key is", code, err)
	}
}

func TestTheOwnersKeyIsChecked(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	key := filepath.Join(t.TempDir(), "github-app.pem")
	if err := os.WriteFile(key, []byte("not really a key"), 0o600); err != nil {
		t.Fatal(err)
	}
	e := &env{appPath: filepath.Join(t.TempDir(), "none.json"), ownerKey: key}
	if err := e.keyGuard(false); err == nil || !strings.Contains(err.Error(), key) {
		t.Fatalf("keyGuard() = %v; a readable owner's key must stop the worker", err)
	}
	e.ownerKey = filepath.Join(t.TempDir(), "elsewhere.pem") // one this user can't open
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
