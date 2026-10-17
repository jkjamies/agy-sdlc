package main

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/lock"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator"
	"github.com/jkjamies/agy-sdlc/internal/queue"
	"github.com/jkjamies/agy-sdlc/internal/store"
)

const cancelUsage = "usage: agy-orchestrator cancel ID"

// cancelCmd cancels the task a record has queued or running, as the page's
// Cancel its task does: through a request a running orchestrator takes up
// between passes, or at once with it stopped, which reads the queue's
// report of it once it starts.
func cancelCmd(args []string) (int, error) {
	pos, rest := leading(args)
	fs, e := newFlags("cancel")
	if err := fs.Parse(rest); err != nil {
		return 1, err
	}
	if pos = append(pos, fs.Args()...); len(pos) != 1 {
		return 1, errors.New(cancelUsage)
	}
	dirs, err := e.dirs()
	if err != nil {
		return 1, err
	}
	release, err := lock.Acquire(filepath.Join(dirs.Own, "locks"), "orchestrator")
	if errors.Is(err, lock.ErrBusy) {
		return printAnswer(e.ask(context.Background(), request{Kind: "cancel", ID: pos[0]}))
	}
	if err != nil {
		return 1, err
	}
	defer release()
	o := &orchestrator.Orchestrator{Table: store.Dir{Root: filepath.Join(dirs.Own, "table")}, Queue: queue.Dir{Root: e.queueDir}, Now: time.Now}
	said, err := o.Cancel(pos[0])
	if err != nil {
		return 1, err
	}
	fmt.Println(printable(said))
	return 0, nil
}
