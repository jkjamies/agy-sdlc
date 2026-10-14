package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/lock"
	"github.com/jkjamies/agy-sdlc/internal/queue"
	"github.com/jkjamies/agy-sdlc/internal/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/run"
	"github.com/jkjamies/agy-sdlc/internal/task"
)

// serveCmd works through the orchestrator's queue: one task at a time, each
// run exactly as run runs it, with its outcome reported back.
func serveCmd(args []string) (int, error) {
	home, _ := os.UserHomeDir()
	fs, e := newFlags("serve")
	queueDir := fs.String("queue", filepath.Join(home, ".agy-sdlc", "queue"), "the orchestrator's task queue, when both run as one user")
	connect := fs.String("connect", "", "the orchestrator's worker socket, when it runs as another user; instead of --queue")
	shared := fs.Bool("shared-user", false, "run even though this user can read the GitHub App key; for a pilot only")
	idle := fs.Duration("idle", 30*time.Second, "how long to wait when the queue is empty")
	once := fs.Bool("once", false, "stop when the queue is empty")
	if err := fs.Parse(args); err != nil {
		return 1, err
	}
	if err := e.keyGuard(*shared); err != nil {
		return 1, err
	}
	layout, err := e.layout()
	if err != nil {
		return 1, err
	}
	// One worker per machine: the queue's claimed items are this worker's.
	release, err := lock.Acquire(e.locks(layout), "worker")
	if err != nil {
		return 1, err
	}
	defer release()
	var q workQueue = localQueue{queue.Dir{Root: *queueDir}}
	if *connect != "" {
		if flagSet(fs, "queue") {
			return 1, errors.New("--connect and --queue are two ways to the queue; give one")
		}
		q = queue.Remote{Socket: *connect}
	}
	// Anything claimed but unfinished belonged to a worker that died.
	if n, err := q.Requeue(); err != nil {
		return 1, err
	} else if n > 0 {
		fmt.Printf("requeued %d tasks a previous worker left unfinished\n", n)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	for ctx.Err() == nil {
		it, claim, ok, err := q.Claim()
		if err != nil {
			return 1, err
		}
		if !ok {
			if *once {
				return 0, nil
			}
			select {
			case <-ctx.Done():
			case <-time.After(*idle):
			}
			continue
		}
		done, out := e.work(ctx, it.Task, layout)
		if ctx.Err() != nil {
			// Interrupted: the claim goes back for the next worker to start over.
			break
		}
		if err := finish(ctx, q, claim, done, out); err != nil {
			return 1, err
		}
		fmt.Printf("%s: %s (%s)\n", done.TaskID, done.Outcome, done.Reason)
	}
	return 0, nil
}

// workQueue is the queue as the worker uses it: the directory itself when
// it and the orchestrator run as one user, or the orchestrator's socket
// when they don't.
type workQueue interface {
	Requeue() (int, error)
	Claim() (queue.Item, string, bool, error)
	// Finish reports on a claim. out is the task's output directory, for a
	// queue that carries the files publishing reads to the orchestrator.
	Finish(claim string, done queue.Done, out string) error
}

// finish reports on a claim, trying again for a minute: the orchestrator's
// socket goes away while it restarts, and a report lost here means running
// the whole task again, reviews and all.
func finish(ctx context.Context, q workQueue, claim string, done queue.Done, out string) error {
	var err error
	for try := 1; try <= finishTries; try++ {
		if err = q.Finish(claim, done, out); err == nil {
			return nil
		}
		fmt.Fprintf(os.Stderr, "agy-worker: reporting on %s failed (try %d of %d): %v\n", done.TaskID, try, finishTries, err)
		select {
		case <-ctx.Done():
			return err
		case <-time.After(finishWait):
		}
	}
	return err
}

var (
	finishTries = 6
	finishWait  = 10 * time.Second
)

// localQueue is the queue directory. The orchestrator, being the same user,
// reads the outputs where run left them.
type localQueue struct{ queue.Dir }

func (q localQueue) Finish(claim string, done queue.Done, _ string) error {
	return q.Dir.Finish(claim, done)
}

// flagSet reports whether a flag was given.
func flagSet(fs *flag.FlagSet, name string) bool {
	set := false
	fs.Visit(func(f *flag.Flag) { set = set || f.Name == name })
	return set
}

// work runs one task from the queue and says how it went, and where its
// outputs are: none for a task too malformed to have any. A task that can't
// even start is a failure, reported like any other.
func (e *env) work(ctx context.Context, t task.Task, layout run.Layout) (queue.Done, string) {
	out := ""
	fail := func(err error) (queue.Done, string) {
		return queue.Done{TaskID: t.ID, Outcome: task.Failed, Reason: err.Error(), Finished: time.Now()}, out
	}
	// Queue items skip task.Load, so the defaults it applies are applied here.
	t.ApplyDefaults()
	if err := t.Validate(); err != nil {
		return fail(fmt.Errorf("invalid task: %w", err))
	}
	// The ID is checked by now, so the path stays under the state root. What
	// an earlier run left there must not go with this report, if this one
	// fails before it writes its own.
	out = layout.For(t.ID).Out
	if err := os.RemoveAll(out); err != nil {
		return fail(err)
	}
	cfg, err := repoconfig.Load(e.configDir, t.Repo)
	if err != nil {
		return fail(err)
	}
	release, err := lock.Acquire(e.locks(layout), "task-"+t.ID)
	if err != nil {
		return fail(err)
	}
	defer release()
	res, err := e.execute(ctx, t, cfg, layout)
	if err != nil {
		return fail(err)
	}
	return queue.Done{TaskID: t.ID, Outcome: res.Outcome, Reason: res.Reason, Finished: time.Now()}, out
}
