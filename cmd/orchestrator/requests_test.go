package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/page"
	"github.com/jkjamies/agy-sdlc/internal/platform/lock"
)

// quickRequests makes requests quick to take up, and to give up on.
func quickRequests(t *testing.T) {
	t.Helper()
	poll, wait := requestPoll, requestWait
	requestPoll, requestWait = 10*time.Millisecond, 2*time.Second
	t.Cleanup(func() { requestPoll, requestWait = poll, wait })
}

func TestTheCLIReachesARunningOrchestratorThroughARequest(t *testing.T) {
	quickRequests(t)
	root := t.TempDir()
	own := filepath.Join(root, "own")
	flags := []string{"--state", own, "--outputs", filepath.Join(root, "out")}
	// The orchestrator runs: it holds its lock, and takes requests up.
	release, err := lock.Acquire(filepath.Join(own, "locks"), "orchestrator")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	dir, err := requestsDir(own)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var asked []page.Action
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		serveRequests(ctx, dir, 10*time.Millisecond, func(_ context.Context, a page.Action) (string, error) {
			mu.Lock()
			asked = append(asked, a)
			mu.Unlock()
			if a.ID == "KW-99" {
				return "", errors.New("no record KW-99")
			}
			return "The " + a.Kind + " of " + a.ID + " is done.\x1b[2J", nil
		})
	}()
	defer func() {
		cancel()
		<-stopped
	}()
	for _, c := range []struct {
		cmd  func([]string) (int, error)
		args []string
		kind string
	}{
		{retryCmd, []string{"--id", "KW-12"}, "retry"},
		{retryCmd, []string{"--id", "KW-12", "--reset"}, "reset"},
		{retryCmd, []string{"--id", "KW-12", "--continue"}, "continue"},
		{approveCmd, []string{"--id", "KW-12"}, "approve"},
		{modelCmd, []string{"pick", "KW-12", "argon"}, "model"},
		{pauseCmd, []string{"KW-12"}, page.ActionPauseRecord},
		{cancelCmd, []string{"KW-12"}, "cancel"},
		{adoptCmd, []string{"KW-12"}, "adopt"},
		{dropCmd, []string{"KW-12"}, "drop"},
	} {
		out, code, err := printed(t, c.cmd, append(c.args, flags...)...)
		// What the orchestrator says is printed, as text.
		if code != 0 || err != nil || out != "The "+c.kind+" of KW-12 is done.[2J\n" {
			t.Errorf("%s while running = %d, %v, printing %q", c.kind, code, err, out)
		}
	}
	if _, code, err := printed(t, retryCmd, append([]string{"--id", "KW-99"}, flags...)...); code != 1 || err == nil || err.Error() != "no record KW-99" {
		t.Errorf("a refused request = %d, %v", code, err)
	}
	mu.Lock()
	defer mu.Unlock()
	badRetry := len(asked) != 10 || asked[1] != (page.Action{Kind: "reset", ID: "KW-12"}) || asked[2] != (page.Action{Kind: "continue", ID: "KW-12"})
	badModel := badRetry || asked[4] != (page.Action{Kind: "model", ID: "KW-12", Model: "argon"}) || asked[5] != (page.Action{Kind: page.ActionPauseRecord, ID: "KW-12"}) || asked[6] != (page.Action{Kind: "cancel", ID: "KW-12"})
	if badModel || asked[7] != (page.Action{Kind: "adopt", ID: "KW-12"}) || asked[8] != (page.Action{Kind: "drop", ID: "KW-12"}) {
		t.Fatalf("asked %+v", asked)
	}
	// Each request and its answer are gone once taken.
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("left in the requests folder: %v", entries)
	}
}

func TestARequestNobodyTakesUpIsGivenUpOn(t *testing.T) {
	quickRequests(t)
	requestWait = 50 * time.Millisecond
	root := t.TempDir()
	_, e := newFlags("retry")
	e.stateRoot, e.outputs = filepath.Join(root, "own"), filepath.Join(root, "out")
	if _, err := e.ask(context.Background(), request{Kind: "retry", ID: "KW-12"}); err == nil || !strings.Contains(err.Error(), "hasn't taken up the retry of KW-12") {
		t.Fatalf("ask() = %v", err)
	}
}

func TestARequestIsReadWithCare(t *testing.T) {
	dir, err := requestsDir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	name := func(n int) string { return strings.Repeat("0", 19) + string(rune('0'+n)) + "-0123456789abcdef" }
	write := func(file, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, file), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(name(1)+".json", `{"kind":"pause"}`)
	if err := os.Symlink("/etc/hosts", filepath.Join(dir, name(2)+".json")); err != nil {
		t.Fatal(err)
	}
	write(name(3)+".json", `{"kind":"retry","id":"`+strings.Repeat("x", maxRequest)+`"}`)
	write(name(4)+".json", `{`)
	write("not-a-request.json", `{"kind":"retry","id":"KW-1"}`)
	// An answer nobody took is cleared, once it is old.
	write(name(5)+".answer", `{}`)
	old := time.Now().Add(-answerKept - time.Minute)
	if err := os.Chtimes(filepath.Join(dir, name(5)+".answer"), old, old); err != nil {
		t.Fatal(err)
	}
	write(name(6)+".answer", `{}`)
	takeRequests(context.Background(), dir, func(context.Context, page.Action) (string, error) {
		t.Error("a request that should be refused was acted on")
		return "", nil
	})
	for n, want := range map[int]string{1: `can't ask \"pause\"`, 2: "isn't a small regular file", 3: "isn't a small regular file", 4: "can't be read"} {
		b, err := os.ReadFile(filepath.Join(dir, name(n)+".answer"))
		if err != nil || !strings.Contains(string(b), want) {
			t.Errorf("request %d's answer = %s, %v; want %q", n, b, err, want)
		}
		if _, err := os.Lstat(filepath.Join(dir, name(n)+".json")); err == nil {
			t.Errorf("request %d was left", n)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "not-a-request.json")); err != nil {
		t.Error("a file that isn't a request was taken")
	}
	if _, err := os.Stat(filepath.Join(dir, name(5)+".answer")); err == nil {
		t.Error("an old answer was kept")
	}
	if _, err := os.Stat(filepath.Join(dir, name(6)+".answer")); err != nil {
		t.Error("a fresh answer was cleared")
	}
}

func TestTheRequestsFolderIsTheOwnersAlone(t *testing.T) {
	own := t.TempDir()
	if err := os.MkdirAll(filepath.Join(own, requestsFolder), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := requestsDir(own); err == nil || !strings.Contains(err.Error(), "chmod 700") {
		t.Fatalf("requestsDir() of a folder others can use = %v", err)
	}
	linked := t.TempDir()
	if err := os.Symlink(t.TempDir(), filepath.Join(linked, requestsFolder)); err != nil {
		t.Fatal(err)
	}
	if _, err := requestsDir(linked); err == nil {
		t.Fatal("requestsDir() of a link = nil")
	}
}

func TestTheCLIHearsServesAnswerBeforeItGivesUp(t *testing.T) {
	// serve answers a request whose pass runs long that it applies once
	// the pass ends; the CLI must still be waiting to hear it, and both
	// wait longer than the page's action, which shows its record anyway.
	if !(actionWait < requestActWait && requestActWait < requestWait) {
		t.Fatalf("waits: the page's %s, serve's for a request %s, the CLI's %s", actionWait, requestActWait, requestWait)
	}
}
