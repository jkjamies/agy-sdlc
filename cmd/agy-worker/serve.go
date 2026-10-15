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
	shared := fs.Bool("shared-user", false, "run even though this user can read the owner's GitHub login; for a single-user machine")
	fs.BoolVar(&e.keepCheckout, "keep-checkout", false, "leave each task's checkout in place after its run, for debugging")
	idle := fs.Duration("idle", 30*time.Second, "how long to wait when the queue is empty")
	once := fs.Bool("once", false, "stop when the queue is empty")
	if err := fs.Parse(args); err != nil {
		return 1, err
	}
	if *connect != "" && flagSet(fs, "queue") {
		return 1, errors.New("--connect and --queue are two ways to the queue; give one")
	}
	if *connect != "" && e.ownerLogin == "" && !*shared {
		// This user can't read the owner's App config to learn where the
		// login is, so the guard has to be told.
		return 1, errors.New("--connect needs --owner-login, the owner's GitHub login file, so the guard can check that this user can't read it")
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
		q = queue.Remote{Socket: *connect}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// Anything claimed but unfinished belonged to a worker that died.
	n, err := requeue(ctx, q, *idle)
	if err != nil {
		return 1, err
	}
	if n > 0 {
		fmt.Printf("requeued %d tasks a previous worker left unfinished\n", n)
	}
	failures, c := 0, &claimer{q: q}
	for ctx.Err() == nil {
		it, claim, ok, err := c.claim()
		if err != nil {
			// The orchestrator's socket is gone while it restarts, as it
			// is when the owner runs approve or retry; wait for it.
			if failures++; failures >= maxQueueFailures {
				return 1, fmt.Errorf("the queue failed %d times in a row: %w", failures, err)
			}
			fmt.Fprintf(os.Stderr, "agy-worker: claiming failed (%d in a row): %v\n", failures, err)
			pause(ctx, *idle)
			continue
		}
		failures = 0
		if !ok {
			if *once {
				return 0, nil
			}
			pause(ctx, *idle)
			continue
		}
		done, out := e.work(ctx, it.Task, layout)
		if ctx.Err() != nil {
			// Interrupted: the claim goes back for the next worker to start over.
			break
		}
		if err := finish(ctx, q, claim, done, out); err != nil {
			if queue.Refused(err) {
				// Turned down, not lost: asking again won't change that, and
				// the next task needn't wait for it.
				fmt.Fprintf(os.Stderr, "agy-worker: the orchestrator refused the report on %s: %v\n", done.TaskID, err)
				continue
			}
			return 1, err
		}
		fmt.Printf("%s: %s (%s)\n", done.TaskID, done.Outcome, done.Reason)
	}
	return 0, nil
}

// claimer claims tasks one at a time. A claim that failed may have gone
// through with its answer lost, leaving a task claimed that nobody runs;
// the worker holds no other claim then, so the next claim puts any back
// first.
type claimer struct {
	q    workQueue
	lost bool
}

func (c *claimer) claim() (queue.Item, string, bool, error) {
	if c.lost {
		if _, err := c.q.Requeue(); err == nil {
			c.lost = false
		}
	}
	it, claim, ok, err := c.q.Claim()
	if err != nil && !queue.Refused(err) {
		c.lost = true
	}
	return it, claim, ok, err
}

// maxQueueFailures is how often in a row the queue may fail before the
// worker gives up: at the default idle, about ten minutes.
const maxQueueFailures = 20

// requeue puts back what a crashed worker left claimed, waiting out an
// orchestrator that is restarting.
func requeue(ctx context.Context, q workQueue, idle time.Duration) (int, error) {
	for failures := 1; ; failures++ {
		n, err := q.Requeue()
		if err == nil {
			return n, nil
		}
		if failures >= maxQueueFailures || ctx.Err() != nil {
			return 0, err
		}
		fmt.Fprintf(os.Stderr, "agy-worker: requeueing failed (%d in a row): %v\n", failures, err)
		pause(ctx, idle)
	}
}

func pause(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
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
		if err = q.Finish(claim, done, out); err == nil || queue.Refused(err) {
			// Done, or turned down: a refusal is the orchestrator's answer,
			// and asking again won't change it.
			return err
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
// outputs are: none for a task that failed before it ran, so nothing an
// earlier run left goes with the report. A task that can't even start is a
// failure, reported like any other.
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
	// The ID is checked by now, so the path stays under the state root.
	dir := layout.For(t.ID).Out
	cfg, err := repoconfig.Load(e.configDir, t.Repo)
	if err != nil {
		return fail(err)
	}
	release, err := lock.Acquire(e.locks(layout), "task-"+t.ID)
	if err != nil {
		return fail(err)
	}
	defer release()
	// What an earlier run left must not go with this report, if this one
	// fails before it writes its own. Under the task's lock, so a run of
	// the same task by hand keeps its outputs.
	if err := os.RemoveAll(dir); err != nil {
		return fail(err)
	}
	// From here, whatever is in the outputs is this run's.
	out = dir
	res, err := e.execute(ctx, t, cfg, layout)
	if err != nil {
		return fail(err)
	}
	return queue.Done{TaskID: t.ID, Outcome: res.Outcome, Reason: res.Reason, Finished: time.Now()}, out
}
