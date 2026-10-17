package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jkjamies/agy-sdlc/internal/page"
	"github.com/jkjamies/agy-sdlc/internal/queue"
	"github.com/jkjamies/agy-sdlc/internal/store"
	"github.com/jkjamies/agy-sdlc/internal/task"
	"github.com/jkjamies/agy-sdlc/internal/tickets"
)

func TestCancelWithTheOrchestratorStoppedDropsAWaitingTask(t *testing.T) {
	root := t.TempDir()
	own, queueDir := filepath.Join(root, "own"), filepath.Join(root, "queue")
	flags := []string{"--state", own, "--outputs", filepath.Join(root, "out"), "--queue", queueDir}
	tk := task.Task{ID: "KW-12", Kind: task.KindNew}
	if err := (store.Dir{Root: filepath.Join(own, "table")}).Put(store.Record{ID: "KW-12", State: store.Queued, Task: tk, Ticket: tickets.Ticket{Key: "KW-12"}}); err != nil {
		t.Fatal(err)
	}
	q := queue.Dir{Root: queueDir}
	if err := q.Push(tk); err != nil {
		t.Fatal(err)
	}
	out, code, err := printed(t, cancelCmd, append([]string{"KW-12"}, flags...)...)
	if code != 0 || err != nil || !strings.Contains(out, "KW-12's task won't run") {
		t.Fatalf("cancel = %d, %v, printing %q", code, err, out)
	}
	// The queue's report waits for the orchestrator to start and take it.
	if results, _, _ := q.Results(); len(results) != 1 || results[0].Outcome != task.Cancelled {
		t.Fatalf("Results() = %+v", results)
	}
	for _, args := range [][]string{{}, {"KW-12", "KW-13"}, {"KW-99"}} {
		if code, err := cancelCmd(append(args, flags...)); code == 0 || err == nil {
			t.Errorf("cancel %q = %d, %v; want a refusal", args, code, err)
		}
	}
}

func TestThePagesCancelRunsBetweenPasses(t *testing.T) {
	_, o, q, table := pageEnv(t)
	o.Queue = q // as serve's is
	tk := task.Task{ID: "KW-3", Kind: task.KindNew}
	if err := table.Put(store.Record{ID: "KW-3", State: store.Queued, Task: tk, Ticket: tickets.Ticket{Key: "KW-3"}}); err != nil {
		t.Fatal(err)
	}
	if err := q.Push(tk); err != nil {
		t.Fatal(err)
	}
	between := make(chan func() bool, 1)
	do := act(o, q, between, nil, actionWait)
	answered := make(chan string, 1)
	go func() {
		said, err := do(context.Background(), page.Action{Kind: "cancel", ID: "KW-3"})
		if err != nil {
			said = err.Error()
		}
		answered <- said
	}()
	(<-between)()
	if said := <-answered; !strings.Contains(said, "KW-3's task won't run") {
		t.Fatalf("the page's cancel said %q", said)
	}
}
