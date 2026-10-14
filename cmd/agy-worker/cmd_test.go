package main

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/queue"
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
}

func (f *flakyQueue) Finish(string, queue.Done, string) error {
	f.calls++
	if f.calls <= f.fails {
		return errors.New("connection refused")
	}
	return nil
}

func TestAReportOutlastsAnOrchestratorRestart(t *testing.T) {
	saved := finishWait
	finishWait = time.Millisecond
	t.Cleanup(func() { finishWait = saved })
	q := &flakyQueue{fails: 2}
	if err := finish(context.Background(), q, "c", queue.Done{TaskID: "KW-1"}, ""); err != nil || q.calls != 3 {
		t.Fatalf("finish() = %v after %d calls; it must try again", err, q.calls)
	}
	q = &flakyQueue{fails: 100}
	if err := finish(context.Background(), q, "c", queue.Done{TaskID: "KW-1"}, ""); err == nil || q.calls != finishTries {
		t.Fatalf("finish() = %v after %d calls; it must give up after %d", err, q.calls, finishTries)
	}
}
