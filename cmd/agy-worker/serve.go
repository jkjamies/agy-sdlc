package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
	"github.com/jkjamies/agy-sdlc/internal/worker/worker"
)

// serveCmd works through the orchestrator's queue: up to --concurrency tasks
// at a time, each run exactly as run runs it, with its outcome reported back.
func serveCmd(args []string) (int, error) {
	home, _ := os.UserHomeDir()
	fs, e := newFlags("serve")
	queueDir := fs.String("queue", filepath.Join(home, layout.HomeDirName, "queue"), "the orchestrator's task queue, when both run as one user")
	connect := fs.String("connect", "", "the orchestrator's worker socket, when it runs as another user; instead of --queue")
	shared := fs.Bool("shared-user", false, "run even though this user can read the owner's GitHub login; for a single-user machine")
	fs.BoolVar(&e.keepCheckout, "keep-checkout", false, "leave each task's checkout in place after its run, for debugging")
	concurrency := fs.Int("concurrency", worker.DefaultConcurrency, fmt.Sprintf("how many tasks to run at once (1..%d)", worker.MaxConcurrency))
	idle := fs.Duration("idle", 30*time.Second, "how long to wait when the queue is empty")
	once := fs.Bool("once", false, "stop when the queue is empty")
	if err := fs.Parse(args); err != nil {
		return 1, err
	}
	if *concurrency < 1 || *concurrency > worker.MaxConcurrency {
		return 1, fmt.Errorf("--concurrency %d isn't between 1 and %d", *concurrency, worker.MaxConcurrency)
	}
	if *idle <= 0 {
		return 1, errors.New("--idle must be more than 0: it is the pause between looks at an empty queue")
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
	ly, err := e.layout()
	if err != nil {
		return 1, err
	}
	w := e.worker(ly)
	w.Concurrency, w.Idle, w.Once = *concurrency, *idle, *once
	w.Reported = func(done queue.Done) { fmt.Printf("%s: %s (%s)\n", done.TaskID, done.Outcome, printable(done.Reason)) }
	// One worker per machine: the queue's claimed items are this worker's.
	release, err := w.Lock()
	if err != nil {
		return 1, err
	}
	defer release()
	var q worker.Queue = worker.Local{Dir: queue.Dir{Root: *queueDir, Lock: &sync.Mutex{}}}
	if *connect != "" {
		q = queue.Remote{Socket: *connect, Lock: &sync.Mutex{}}
	}
	ctx, stop := signal.NotifyContext(context.Background(), worker.StopSignals()...)
	defer stop()
	if err := w.Serve(ctx, q); err != nil {
		return 1, err
	}
	return 0, nil
}

// flagSet reports whether a flag was given.
func flagSet(fs *flag.FlagSet, name string) bool {
	set := false
	fs.Visit(func(f *flag.Flag) { set = set || f.Name == name })
	return set
}
