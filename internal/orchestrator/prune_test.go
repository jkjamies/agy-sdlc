package orchestrator

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/store"
)

func TestFinishedRecordsArePrunedOnceTheirDaysPass(t *testing.T) {
	e := newEnv(t)
	var pruned []string
	fail := ""
	e.o.Prune = func(rec store.Record) error {
		if rec.ID == fail {
			return errors.New("permission denied")
		}
		pruned = append(pruned, rec.ID)
		return nil
	}
	e.o.PruneAfter = 14 * 24 * time.Hour
	now := e.o.Now()
	old, recent := now.Add(-15*24*time.Hour), now.Add(-time.Hour)
	recs := []store.Record{
		{ID: "KW-1", State: store.Merged, Updated: old},
		{ID: "KW-2", State: store.Closed, Updated: old},
		{ID: "KW-3", State: store.Declined, Updated: old},
		{ID: "KW-4", State: store.Merged, Updated: recent},            // not yet
		{ID: "KW-5", State: store.Waiting, Updated: old},              // not finished
		{ID: "KW-6", State: store.Merged, Updated: old, Pruned: true}, // done before
	}
	for _, r := range recs {
		if err := e.table.Put(r); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.o.prune(recs); err != nil {
		t.Fatal(err)
	}
	slices.Sort(pruned)
	if strings.Join(pruned, ",") != "KW-1,KW-2,KW-3" {
		t.Fatalf("pruned %v", pruned)
	}
	for _, id := range []string{"KW-1", "KW-2", "KW-3"} {
		if r, _, _ := e.table.Get(id); !r.Pruned || r.State == store.Waiting || !r.Updated.Equal(old) {
			t.Errorf("%s = %+v; marked pruned, its state and when it changed as they were", id, r)
		}
	}
	// Once a day: the next try the same day prunes nothing.
	pruned = nil
	if err := e.o.prune([]store.Record{{ID: "KW-8", State: store.Merged, Updated: old}}); err != nil || len(pruned) != 0 {
		t.Fatalf("a prune the same day = %v, pruned %v", err, pruned)
	}
	// A day on, a failure is said, and the record left to try again.
	e.jump(25 * time.Hour)
	fail = "KW-7"
	err := e.o.prune([]store.Record{{ID: "KW-7", State: store.Merged, Updated: old}})
	if err == nil || !strings.Contains(err.Error(), "prune KW-7: permission denied") {
		t.Fatalf("prune() = %v", err)
	}
	if r, ok, _ := e.table.Get("KW-7"); ok && r.Pruned {
		t.Error("a record whose pruning failed is marked pruned")
	}
	// With no days set, nothing is ever pruned.
	e.o.PruneAfter, pruned = 0, nil
	e.jump(25 * time.Hour)
	if err := e.o.prune([]store.Record{{ID: "KW-9", State: store.Merged, Updated: old}}); err != nil || len(pruned) != 0 {
		t.Fatalf("with PruneAfter 0, pruned %v, %v", pruned, err)
	}
}

func TestAPassPrunes(t *testing.T) {
	e := newEnv(t)
	var pruned []string
	e.o.Prune = func(rec store.Record) error {
		pruned = append(pruned, rec.ID)
		return nil
	}
	e.o.PruneAfter = 24 * time.Hour
	e.src.tickets = nil
	if err := e.table.Put(store.Record{ID: "KW-1", State: store.Merged, Updated: e.o.Now().Add(-48 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	e.tick(t)
	if len(pruned) != 1 || pruned[0] != "KW-1" {
		t.Fatalf("a pass pruned %v", pruned)
	}
}
