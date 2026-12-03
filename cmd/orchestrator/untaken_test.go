package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/notify"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

func TestTasksNothingTakesAreToldOfOnceAStretch(t *testing.T) {
	u := &untaken{fix: "Start a worker."}
	start := time.Date(2026, 10, 17, 10, 0, 0, 0, time.UTC)
	waiting := []queue.Entry{{TaskID: "kw-1", Since: start}}
	untakenSnap := queue.Snapshot{Pending: waiting}
	for _, look := range []struct {
		name       string
		snap       queue.Snapshot
		at         time.Duration
		tell, long bool
	}{
		{"a task waits", untakenSnap, 0, false, false},
		{"not for long enough yet", untakenSnap, untakenAfter - time.Second, false, false},
		{"long enough", untakenSnap, untakenAfter, true, true},
		{"and told only once", untakenSnap, untakenAfter + time.Minute, false, true},
		{"one is taken", queue.Snapshot{Pending: waiting, Claimed: []queue.Entry{{TaskID: "kw-2", Seen: start.Add(untakenAfter + 2*time.Minute)}}}, untakenAfter + 2*time.Minute, false, false},
		{"waiting again starts a stretch of its own", untakenSnap, untakenAfter + 3*time.Minute, false, false},
		{"which is told of too", untakenSnap, 2*untakenAfter + 3*time.Minute, true, true},
		{"a pause", queue.Snapshot{Pending: waiting, Paused: true}, 2*untakenAfter + 4*time.Minute, false, false},
		{"after it", untakenSnap, 2*untakenAfter + 5*time.Minute, false, false},
		{"nothing waits", queue.Snapshot{}, 4 * untakenAfter, false, false},
		// A worker that crashed leaves its claim until a worker starts.
		{"a claim no worker has asked after", queue.Snapshot{Pending: waiting, Claimed: []queue.Entry{{TaskID: "kw-2", Seen: start}}}, 5 * untakenAfter, false, false},
		{"runs nothing", queue.Snapshot{Pending: waiting, Claimed: []queue.Entry{{TaskID: "kw-2", Seen: start}}}, 6 * untakenAfter, true, true},
	} {
		if tell := u.see(look.snap, start.Add(look.at)); tell != look.tell {
			t.Errorf("%s: see = %v; want %v", look.name, tell, look.tell)
		}
		said := u.text()
		if long := said != ""; long != look.long {
			t.Errorf("%s: the page says %q", look.name, said)
		}
		if look.long && (!strings.HasPrefix(said, "Nothing is taking tasks: some have waited 5 minutes with none running.") || !strings.HasSuffix(said, " Start a worker.")) {
			t.Errorf("%s: the page says %q", look.name, said)
		}
	}
}

func TestWhatToDoNamesWhatWasMeantToTakeTheTasks(t *testing.T) {
	for _, c := range []struct {
		shared, socket bool
		want           string
	}{
		{false, false, ": orchestrator start --shared-user"},
		{false, true, "through the socket"},
		{true, false, "its log"},
	} {
		if got := untakenFix(c.shared, c.socket, "start"); !strings.Contains(got, c.want) || strings.Contains(got, "agy-orchestrator") {
			t.Errorf("untakenFix(%v, %v) = %q; want it to say %q without agy-orchestrator", c.shared, c.socket, got, c.want)
		}
	}
	// start runs it under launchd, which is macOS's alone.
	if mac, linux := againCmd("darwin"), againCmd("linux"); mac != "start" || linux != "serve" {
		t.Errorf("againCmd = %q on macOS, %q on Linux", mac, linux)
	}
	if got := waited(time.Minute); got != "a minute" {
		t.Errorf("waited(1m) = %q", got)
	}
	if got := noTasksHere("serve"); !strings.Contains(got, ", orchestrator serve --shared-user") || strings.Contains(got, "agy-orchestrator") {
		t.Errorf("noTasksHere(serve) = %q", got)
	}
}

// eventually waits up to 5 seconds for cond to hold.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !cond(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%s never happened", what)
		}
	}
}

// shortLooks has the watch look every few milliseconds, and find tasks
// untaken after a few more, until the test ends.
func shortLooks(t *testing.T) {
	t.Helper()
	savedAfter, savedLook := untakenAfter, untakenLook
	t.Cleanup(func() { untakenAfter, untakenLook = savedAfter, savedLook })
	untakenAfter, untakenLook = 50*time.Millisecond, 5*time.Millisecond
}

// waitingQueue is the queue at root, with a task waiting in it.
func waitingQueue(t *testing.T, root string) queue.Dir {
	t.Helper()
	q := queue.Dir{Root: root}
	if err := q.Push(task.Task{ID: "KW-1", Repo: "demo", BaseRef: "main", Ticket: task.Ticket{Title: "a change"}}); err != nil {
		t.Fatal(err)
	}
	return q
}

// watch runs watchUntaken until the test ends.
func watch(t *testing.T, q queue.Dir, u *untaken, tell func(context.Context, notify.Notice) error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		watchUntaken(ctx, q, u, tell)
		close(done)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
}

func TestTheWatchTellsTheOwnerOnceAndThePageSaysSo(t *testing.T) {
	shortLooks(t)
	q := waitingQueue(t, filepath.Join(t.TempDir(), "queue"))
	var mu sync.Mutex
	var told []notify.Notice
	notices := func() []notify.Notice {
		mu.Lock()
		defer mu.Unlock()
		return append([]notify.Notice(nil), told...)
	}
	u := &untaken{fix: untakenFix(false, false, "start")}
	status := &passStatus{untaken: u}
	watch(t, q, u, func(_ context.Context, n notify.Notice) error {
		mu.Lock()
		defer mu.Unlock()
		told = append(told, n)
		return nil
	})
	eventually(t, "the owner's notice", func() bool { return len(notices()) == 1 })
	if said := status.get().Untaken; !strings.Contains(said, "orchestrator start --shared-user") {
		t.Errorf("the page says %q", said)
	}
	// No link: the page's carries its key, which a notifier's argv would
	// show every user.
	if n := notices()[0]; n.Subtitle != "Nothing is taking tasks" || n.Message != u.fix || n.Link != "" || n.Group != "untaken" {
		t.Errorf("the notice = %+v", n)
	}
	time.Sleep(10 * untakenLook)
	if n := len(notices()); n != 1 {
		t.Errorf("the owner heard of one stretch %d times", n)
	}
	// A worker takes the task, and the page stops saying so.
	if _, _, ok, err := q.Claim(); !ok || err != nil {
		t.Fatalf("claim = %v, %v", ok, err)
	}
	eventually(t, "the page to stop saying so", func() bool { return status.get().Untaken == "" })
	// The task goes back, as one a crashed worker held does, and waits
	// again: a stretch of its own, which the owner hears of too.
	if _, err := q.Requeue(); err != nil {
		t.Fatal(err)
	}
	eventually(t, "a second notice", func() bool { return len(notices()) == 2 })
	// A worker claims it and asks after it as it runs: it runs.
	_, claim, ok, err := q.Claim()
	if !ok || err != nil {
		t.Fatalf("claim = %v, %v", ok, err)
	}
	if err := q.Push(task.Task{ID: "KW-2", Repo: "demo", BaseRef: "main", Ticket: task.Ticket{Title: "another"}}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the page to stop saying so again", func() bool { return status.get().Untaken == "" })
	// Then it stops, as a crash stops it, leaving the claim: nobody asks
	// after it again, and the task behind it waits.
	old := time.Now().Add(-2 * queue.ClaimLapse)
	if err := os.Chtimes(filepath.Join(q.Root, "claimed", claim), old, old); err != nil {
		t.Fatal(err)
	}
	eventually(t, "a third notice", func() bool { return len(notices()) == 3 })
	// A worker asking after its claim runs it again.
	if _, err := q.Cancelled(claim); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the page to stop saying so once more", func() bool { return status.get().Untaken == "" })
}

func TestThePageSaysSoWithoutNotifications(t *testing.T) {
	shortLooks(t)
	q := waitingQueue(t, filepath.Join(t.TempDir(), "queue"))
	for _, tell := range []func(context.Context, notify.Notice) error{
		nil, // notifications off
		func(context.Context, notify.Notice) error { return errors.New("no notifier") },
	} {
		u := &untaken{fix: "Start one."}
		watch(t, q, u, tell)
		eventually(t, "the page to say so", func() bool { return u.text() != "" })
	}
}

func TestServeWithoutSharedUserSaysOnItsPageThatNothingTakesItsTasks(t *testing.T) {
	e, _ := setupEnv(t, "")
	// No notification: one would reach this Mac's own Notification Center.
	if err := os.WriteFile(e.orchPath, []byte(`{"github": [{"repo": "demo"}], "every": "5m", "approval": {"skip": ["docs:low"]}, "notify": false}`), 0o600); err != nil {
		t.Fatal(err)
	}
	shortLooks(t)
	waitingQueue(t, e.queueDir)
	link, done := servePage(t, e)
	client := &http.Client{Transport: &http.Transport{Proxy: nil}}
	eventually(t, "the page saying nothing takes the task", func() bool {
		resp, err := client.Get(link)
		if err != nil {
			return false
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return strings.Contains(string(b), "Nothing is taking tasks") && strings.Contains(string(b), "orchestrator "+againCmd(runtime.GOOS)+" --shared-user")
	})
	if code := postPage(t, link, "setup/stop", done); code != 0 {
		t.Fatalf("serve ended with %d", code)
	}
}
