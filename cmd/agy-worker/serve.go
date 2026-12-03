package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/worker/worker"
	"github.com/jkjamies/agy-sdlc/internal/worker/workercli"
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
	return workercli.Serve(e.cliOptions(), workercli.ServeRequest{
		QueueDir:    *queueDir,
		QueueSet:    flagSet(fs, "queue"),
		Connect:     *connect,
		SharedUser:  *shared,
		Concurrency: *concurrency,
		Idle:        *idle,
		Once:        *once,
	})
}

// flagSet reports whether a flag was given.
func flagSet(fs *flag.FlagSet, name string) bool {
	set := false
	fs.Visit(func(f *flag.Flag) { set = set || f.Name == name })
	return set
}
