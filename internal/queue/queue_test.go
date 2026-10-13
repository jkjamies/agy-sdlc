package queue

import (
	"sync"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/task"
)

func clock() func() time.Time {
	t := time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC)
	return func() time.Time { t = t.Add(time.Second); return t }
}

func TestItemsAreClaimedInOrderAndOnce(t *testing.T) {
	q := Dir{Root: t.TempDir(), Now: clock()}
	for _, id := range []string{"KW-1", "KW-2", "KW-3"} {
		if err := q.Push(task.Task{ID: id}); err != nil {
			t.Fatal(err)
		}
	}
	if ok, _ := q.Pending("kw-2"); !ok {
		t.Fatal("KW-2 should be pending")
	}
	var mu sync.Mutex
	got := map[string]int{}
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if it, _, ok, err := q.Claim(); err == nil && ok {
				mu.Lock()
				got[it.Task.ID]++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if len(got) != 3 || got["KW-1"] != 1 || got["KW-2"] != 1 || got["KW-3"] != 1 {
		t.Fatalf("claims = %v; each item must be claimed exactly once", got)
	}
	if _, _, ok, _ := q.Claim(); ok {
		t.Fatal("claimed from an empty queue")
	}
}

func TestFinishResultsAndAck(t *testing.T) {
	q := Dir{Root: t.TempDir(), Now: clock()}
	q.Push(task.Task{ID: "KW-1"})
	it, claim, ok, err := q.Claim()
	if err != nil || !ok || it.Task.ID != "KW-1" {
		t.Fatalf("Claim() = %+v, %v, %v", it, ok, err)
	}
	if err := q.Finish(claim, Done{TaskID: "KW-1", Outcome: task.ReadyForPR}); err != nil {
		t.Fatal(err)
	}
	if ok, _ := q.Pending("KW-1"); ok {
		t.Fatal("a finished item is still pending")
	}
	results, names, err := q.Results()
	if err != nil || len(results) != 1 || results[0].Outcome != task.ReadyForPR {
		t.Fatalf("Results() = %+v, %v", results, err)
	}
	if err := q.Ack(names[0]); err != nil {
		t.Fatal(err)
	}
	if results, _, _ := q.Results(); len(results) != 0 {
		t.Fatal("an acknowledged result came back")
	}
}

func TestRequeueAfterACrash(t *testing.T) {
	q := Dir{Root: t.TempDir(), Now: clock()}
	q.Push(task.Task{ID: "KW-1"})
	if _, _, ok, _ := q.Claim(); !ok {
		t.Fatal("no claim")
	}
	if n, err := q.Requeue(); err != nil || n != 1 {
		t.Fatalf("Requeue() = %d, %v", n, err)
	}
	if it, _, ok, _ := q.Claim(); !ok || it.Task.ID != "KW-1" {
		t.Fatal("the requeued item wasn't claimable")
	}
}

func TestRejectsNamesOutsideTheQueue(t *testing.T) {
	q := Dir{Root: t.TempDir()}
	if err := q.Push(task.Task{ID: "../escape"}); err == nil {
		t.Error("a task ID with a path in it named a queue item")
	}
	for _, bad := range []string{"../x.json", "x"} {
		if err := q.Ack(bad); err == nil {
			t.Errorf("Ack(%q) was accepted", bad)
		}
		if err := q.Finish(bad, Done{}); err == nil {
			t.Errorf("Finish(%q) was accepted", bad)
		}
	}
}
