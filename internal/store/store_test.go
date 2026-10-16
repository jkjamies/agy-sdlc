package store

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jkjamies/agy-sdlc/internal/task"
	"github.com/jkjamies/agy-sdlc/internal/tickets"
)

func at(minute int) time.Time { return time.Date(2026, 10, 13, 12, minute, 0, 0, time.UTC) }

func TestRecordsRoundTripAndKeepTheirHistory(t *testing.T) {
	d := Dir{Root: t.TempDir()}
	r := Record{ID: "KW-12", Source: "jira", Ticket: tickets.Ticket{Key: "KW-12", Title: "x"}, Created: at(0)}
	r.Move(Found, "assigned to the owner and labeled AGY", at(1))
	r.Move(Queued, "handed to the worker", at(2))
	if err := d.Put(r); err != nil {
		t.Fatal(err)
	}
	// IDs are case-insensitive on disk.
	got, ok, err := d.Get("kw-12")
	if err != nil || !ok || got.State != Queued || len(got.History) != 2 || got.History[1].From != Found || got.Reason != "handed to the worker" {
		t.Fatalf("Get() = %+v, %v, %v", got, ok, err)
	}
	if _, ok, _ := d.Get("KW-13"); ok {
		t.Fatal("found a record that was never written")
	}
}

func TestListIsOldestFirst(t *testing.T) {
	d := Dir{Root: t.TempDir()}
	for i, id := range []string{"KW-3", "KW-1", "KW-2"} {
		d.Put(Record{ID: id, Created: at([]int{3, 1, 2}[i])})
	}
	got, err := d.List()
	if err != nil || len(got) != 3 || got[0].ID != "KW-1" || got[2].ID != "KW-3" {
		t.Fatalf("List() = %+v, %v", got, err)
	}
}

func TestRejectsIDsThatArentNames(t *testing.T) {
	d := Dir{Root: t.TempDir()}
	for _, bad := range []string{"../x", "a/b", "", ".hidden"} {
		if err := d.Put(Record{ID: bad}); err == nil {
			t.Errorf("Put(%q) was accepted", bad)
		}
	}
}

func TestFinalStates(t *testing.T) {
	for s, final := range map[State]bool{Merged: true, Closed: true, Declined: true, Waiting: false, Published: false} {
		if s.Final() != final {
			t.Errorf("%s.Final() = %v", s, !final)
		}
	}
}

func TestOneBadFileDoesntHideTheRest(t *testing.T) {
	d := Dir{Root: t.TempDir()}
	d.Put(Record{ID: "KW-1", Created: at(1)})
	os.WriteFile(filepath.Join(d.Root, "bad name!.json"), []byte("{}"), 0o600)
	os.WriteFile(filepath.Join(d.Root, "kw-2.json"), []byte("{not json"), 0o600)
	got, err := d.List()
	if err == nil || len(got) != 1 || got[0].ID != "KW-1" {
		t.Fatalf("List() = %+v, %v", got, err)
	}
}

func TestReasonsAreBounded(t *testing.T) {
	var r Record
	// An error can quote whatever a server sent; a record must stay small.
	r.Move(Waiting, "triage failed: "+strings.Repeat("é", 4<<20), at(1))
	if len(r.Reason) > maxWhy+len("…") || len(r.History[0].Why) > maxWhy+len("…") || !utf8.ValidString(r.Reason) {
		t.Fatalf("reason is %d bytes; at most %d", len(r.Reason), maxWhy)
	}
	if !strings.HasPrefix(r.Reason, "triage failed: ") {
		t.Fatalf("reason = %.40q; the start must survive", r.Reason)
	}
}

func TestARecordKeepsItsLastRuns(t *testing.T) {
	d := Dir{Root: t.TempDir()}
	r := Record{ID: "KW-12", Created: at(0)}
	for i := range MaxRuns + 3 {
		r.AddRun(Run{TaskID: fmt.Sprintf("KW-12-%d", i), FinishedAt: at(i), Outcome: "failed",
			Model: task.Model{ID: "gemini-3.8-flash-high"}, Rounds: 1, Usage: task.Usage{Input: 900, Output: 100}})
	}
	if err := d.Put(r); err != nil {
		t.Fatal(err)
	}
	got, _, err := d.Get("KW-12")
	if err != nil || len(got.Runs) != MaxRuns || got.Runs[0].TaskID != "KW-12-3" || got.Runs[MaxRuns-1].TaskID != fmt.Sprintf("KW-12-%d", MaxRuns+2) {
		t.Fatalf("Runs = %+v, %v; want the last %d, oldest first", got.Runs, err, MaxRuns)
	}
	if run := got.Runs[0]; run.Model.ID != "gemini-3.8-flash-high" || run.Usage.Input != 900 {
		t.Errorf("a run read back = %+v", run)
	}
}

func TestARemarkKeepsTheStateAndItsReason(t *testing.T) {
	var r Record
	r.Move(Waiting, "handed to the owner", at(1))
	r.Remark("the owner picked gemini-4-argon for its runs", at(2))
	last := r.History[len(r.History)-1]
	if r.State != Waiting || r.Reason != "handed to the owner" || last.From != Waiting || last.To != Waiting || !r.Updated.Equal(at(2)) {
		t.Fatalf("record = %+v", r)
	}
	r.Remark(strings.Repeat("é", 4<<20), at(3))
	if why := r.History[len(r.History)-1].Why; len(why) > maxWhy+len("…") || !utf8.ValidString(why) {
		t.Fatalf("a remark is %d bytes; at most %d", len(why), maxWhy)
	}
}

func TestTriagesKindsAndRisksAreNamed(t *testing.T) {
	if !slices.Contains(Kinds, "docs") || !slices.Contains(Risks, "high") || len(Risks) != 3 {
		t.Fatalf("Kinds = %q, Risks = %q", Kinds, Risks)
	}
}
