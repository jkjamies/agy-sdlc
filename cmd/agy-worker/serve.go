package main

import (
	"context"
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
	queueDir := fs.String("queue", filepath.Join(home, ".agy-sdlc", "queue"), "the orchestrator's task queue")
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
	q := queue.Dir{Root: *queueDir}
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
		done := e.work(ctx, it.Task, layout)
		if ctx.Err() != nil {
			// Interrupted: the claim goes back for the next worker to start over.
			break
		}
		if err := q.Finish(claim, done); err != nil {
			return 1, err
		}
		fmt.Printf("%s: %s (%s)\n", done.TaskID, done.Outcome, done.Reason)
	}
	return 0, nil
}

// work runs one task from the queue and says how it went. A task that can't
// even start is a failure, reported like any other.
func (e *env) work(ctx context.Context, t task.Task, layout run.Layout) queue.Done {
	fail := func(err error) queue.Done {
		return queue.Done{TaskID: t.ID, Outcome: task.Failed, Reason: err.Error(), Finished: time.Now()}
	}
	// Queue items skip task.Load, so the defaults it applies are applied here.
	t.ApplyDefaults()
	if err := t.Validate(); err != nil {
		return fail(fmt.Errorf("invalid task: %w", err))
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
	return queue.Done{TaskID: t.ID, Outcome: res.Outcome, Reason: res.Reason, Finished: time.Now()}
}
