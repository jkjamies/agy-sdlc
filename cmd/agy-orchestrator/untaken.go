package main

import (
	"context"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/notify"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
)

// untakenAfter is how long tasks may wait in the queue, with none running
// and no pause, before the page and a notification say nothing is taking
// them. A worker that is up takes the next within seconds of the last, and
// agy-worker serve looks every 30 seconds when the queue is empty. Tests
// shorten it.
var untakenAfter = 5 * time.Minute

// untakenLook is how often serve looks at the queue for that. Tests shorten
// it.
var untakenLook = 30 * time.Second

// untaken watches for tasks that wait with nothing taking them: some
// pending, none running and no pause, look after look, for untakenAfter. A
// claim a worker that stopped left behind runs nothing (queue.ClaimLapse).
type untaken struct {
	fix   string // what to do about it, by what was meant to take them
	mu    sync.Mutex
	since time.Time // the first look of the looks in a row that found them so
	long  bool      // they have been so for untakenAfter
}

// see is one look at the queue, at now. It reports whether this look is the
// first to find the tasks untaken for untakenAfter, so the owner hears of
// each stretch once.
func (u *untaken) see(s queue.Snapshot, now time.Time) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	if s.Paused || len(s.Pending) == 0 || s.Running(now) {
		u.since, u.long = time.Time{}, false
		return false
	}
	if u.since.IsZero() {
		u.since = now
	}
	if u.long || now.Sub(u.since) < untakenAfter {
		return false
	}
	u.long = true
	return true
}

// text is what the page says while the tasks are untaken, or nothing.
func (u *untaken) text() string {
	u.mu.Lock()
	defer u.mu.Unlock()
	if !u.long {
		return ""
	}
	return fmt.Sprintf("Nothing is taking tasks: some have waited %s with none running. %s", waited(untakenAfter), u.fix)
}

// waited says how long, in whole minutes.
func waited(d time.Duration) string {
	if m := int(d / time.Minute); m != 1 {
		return fmt.Sprintf("%d minutes", m)
	}
	return "a minute"
}

// untakenFix says what to do when tasks wait with nothing taking them, by
// what was meant to take them: this process, with --shared-user, a worker
// of another user, through the socket, or agy-worker serve as this one.
// again is the command that starts the orchestrator again (againCmd).
func untakenFix(shared, socket bool, again string) string {
	switch {
	case shared:
		return "This orchestrator runs them itself, so its log says what keeps it from them."
	case socket:
		return "The worker, agy-worker serve as its own user, takes them through the socket, and none has: start it, or read its log."
	}
	return "This orchestrator runs no task without --shared-user, and no agy-worker serve has taken one. On a single-user machine, start it again with --shared-user: agy-orchestrator " + again + " --shared-user."
}

// againCmd is the command that starts the orchestrator again on goos: start,
// which runs it under launchd, on macOS, and serve anywhere else, where
// start refuses.
func againCmd(goos string) string {
	if goos == "darwin" {
		return "start"
	}
	return "serve"
}

// noTasksHere is the warning for an orchestrator that cmd starts with
// neither --shared-user nor --worker-socket: no task runs in it, and none
// goes to another user's worker, so they wait for agy-worker serve.
func noTasksHere(cmd string) string {
	return "this orchestrator runs no task without --shared-user: they wait in the queue for agy-worker serve. On a single-user machine, agy-orchestrator " + cmd + " --shared-user runs them here"
}

// watchUntaken looks at the queue every untakenLook until ctx is done. The
// first look of a stretch in which tasks have waited untaken for
// untakenAfter logs it and tells the owner, when tell is set; the page reads
// u for as long as it lasts.
func watchUntaken(ctx context.Context, q queue.Dir, u *untaken, tell func(context.Context, notify.Notice) error) {
	t := time.NewTicker(untakenLook)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		s, err := q.Snapshot()
		if err != nil || !u.see(s, time.Now()) {
			continue
		}
		logLine(os.Stderr, "nothing has taken a task for %s: %s", waited(untakenAfter), u.fix)
		if tell == nil {
			continue
		}
		if err := tell(ctx, notify.Notice{Subtitle: "Nothing is taking tasks", Message: u.fix, Group: "untaken"}); err != nil {
			logLine(os.Stderr, "the notification that nothing is taking tasks: %v", err)
		}
	}
}
