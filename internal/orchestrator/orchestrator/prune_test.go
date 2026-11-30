package orchestrator

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
)

func TestFinishedRecordsArePrunedOnceTheirDaysPass(t *testing.T) {
	t.Parallel()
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
		{ID: "KW-4", State: store.Merged, Updated: recent},                                       // not yet
		{ID: "KW-5", State: store.Waiting, Updated: old},                                         // not finished
		{ID: "KW-6", State: store.Merged, Updated: old, Pruned: true},                            // done before
		{ID: "KW-10", State: store.Declined, Updated: old, Notes: []string{"Declined: no repo"}}, // its note still to send
		{ID: "KW-11", State: store.Merged, Updated: old, HandOff: "The owner merged it."},        // its handoff still to send
	}
	for _, r := range recs {
		if err := e.table.Put(r); err != nil {
			t.Fatal(err)
		}
	}
	// The table's copy has a note still to send, where the pass's has
	// none, as when a step failed after changing it; and one the table
	// doesn't hold at all.
	if err := e.table.Put(store.Record{ID: "KW-12", State: store.Closed, Updated: old, Notes: []string{"Closed: the ticket went"}}); err != nil {
		t.Fatal(err)
	}
	recs = append(recs, store.Record{ID: "KW-12", State: store.Closed, Updated: old}, store.Record{ID: "KW-13", State: store.Merged, Updated: old})
	if err := e.o.prune(recs); err != nil {
		t.Fatal(err)
	}
	slices.Sort(pruned)
	if strings.Join(pruned, ",") != "KW-1,KW-2,KW-3" {
		t.Fatalf("pruned %v", pruned)
	}
	if r, _, _ := e.table.Get("KW-12"); r.Pruned || len(r.Notes) == 0 {
		t.Errorf("KW-12 = %+v; left as the table holds it, its note still to send", r)
	}
	if _, ok, _ := e.table.Get("KW-13"); ok {
		t.Error("a record the table doesn't hold was written")
	}
	for _, id := range []string{"KW-1", "KW-2", "KW-3"} {
		if r, _, _ := e.table.Get(id); !r.Pruned || r.State == store.Waiting || !r.Updated.Equal(old) {
			t.Errorf("%s = %+v; marked pruned, its state and when it changed as they were", id, r)
		}
	}
	// Once a day: the next try the same day prunes nothing.
	pruned = nil
	later := []store.Record{{ID: "KW-7", State: store.Merged, Updated: old}, {ID: "KW-8", State: store.Merged, Updated: old}, {ID: "KW-9", State: store.Merged, Updated: old}}
	for _, r := range later {
		if err := e.table.Put(r); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.o.prune(later[1:2]); err != nil || len(pruned) != 0 {
		t.Fatalf("a prune the same day = %v, pruned %v", err, pruned)
	}
	// A day on, a failure is said, and the record left to try again.
	e.jump(25 * time.Hour)
	fail = "KW-7"
	err := e.o.prune(later[:1])
	if err == nil || !strings.Contains(err.Error(), "prune KW-7: permission denied") {
		t.Fatalf("prune() = %v", err)
	}
	if r, ok, _ := e.table.Get("KW-7"); ok && r.Pruned {
		t.Error("a record whose pruning failed is marked pruned")
	}
	// With no days set, nothing is ever pruned.
	e.o.PruneAfter, pruned = 0, nil
	e.jump(25 * time.Hour)
	if err := e.o.prune(later[2:]); err != nil || len(pruned) != 0 {
		t.Fatalf("with PruneAfter 0, pruned %v, %v", pruned, err)
	}
}

func TestAPassPrunes(t *testing.T) {
	t.Parallel()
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

// troubledTable is a table whose reads of one record, and writes of
// another, fail.
type troubledTable struct {
	Table
	unread, unwritten string
}

func (t troubledTable) Get(id string) (store.Record, bool, error) {
	if id == t.unread {
		return store.Record{}, false, errors.New("read " + id + ": input/output error")
	}
	return t.Table.Get(id)
}

func (t troubledTable) Put(rec store.Record) error {
	if rec.ID == t.unwritten {
		return errors.New("write " + rec.ID + ": no space left on device")
	}
	return t.Table.Put(rec)
}

func TestPruneSaysWhatTheTableWouldntDo(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	var pruned []string
	e.o.Prune = func(rec store.Record) error {
		pruned = append(pruned, rec.ID)
		return nil
	}
	e.o.PruneAfter = 24 * time.Hour
	old := e.o.Now().Add(-48 * time.Hour)
	recs := []store.Record{{ID: "KW-1", State: store.Merged, Updated: old}, {ID: "KW-2", State: store.Merged, Updated: old}}
	for _, r := range recs {
		if err := e.table.Put(r); err != nil {
			t.Fatal(err)
		}
	}
	e.o.Table = troubledTable{Table: e.table, unread: "KW-1", unwritten: "KW-2"}
	err := e.o.prune(recs)
	if err == nil || !strings.Contains(err.Error(), "read KW-1") || !strings.Contains(err.Error(), "write KW-2") {
		t.Fatalf("prune() = %v", err)
	}
	// One it can't read isn't pruned; one it can't mark is, and is tried
	// again on another day, its files already gone.
	if strings.Join(pruned, ",") != "KW-2" {
		t.Errorf("pruned %v", pruned)
	}
	if r, _, _ := e.table.Get("KW-2"); r.Pruned {
		t.Error("KW-2 is marked pruned, though the table took no write")
	}
}
