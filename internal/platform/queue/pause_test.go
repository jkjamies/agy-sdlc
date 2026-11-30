package queue

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

func TestAPausedQueueHoldsEveryItem(t *testing.T) {
	now := time.Date(2026, 10, 15, 8, 0, 0, 0, time.UTC)
	q := Dir{Root: t.TempDir(), Now: func() time.Time { return now }}
	if err := q.Push(task.Task{ID: "KW-1"}); err != nil {
		t.Fatal(err)
	}
	if err := q.Pause(); err != nil {
		t.Fatal(err)
	}
	if at, ok, err := q.Paused(); err != nil || !ok || !at.Equal(now) {
		t.Fatalf("Paused() = %v, %v, %v; want paused since %v", at, ok, err, now)
	}
	if _, _, ok, err := q.Claim(); ok || err != nil {
		t.Fatalf("Claim() of a paused queue = %v, %v; want nothing", ok, err)
	}
	// Pausing again keeps when the pause began.
	now = now.Add(time.Hour)
	if err := q.Pause(); err != nil {
		t.Fatal(err)
	}
	if at, _, _ := q.Paused(); !at.Equal(now.Add(-time.Hour)) {
		t.Fatalf("a second pause moved its start to %v", at)
	}
	if err := q.Resume(); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := q.Paused(); ok || err != nil {
		t.Fatalf("Paused() after Resume = %v, %v", ok, err)
	}
	if it, _, ok, err := q.Claim(); !ok || err != nil || it.Task.ID != "KW-1" {
		t.Fatalf("Claim() after Resume = %+v, %v, %v", it, ok, err)
	}
	if err := q.Resume(); err != nil {
		t.Fatalf("resuming a queue that isn't paused: %v", err)
	}
}

func TestAnythingInThePausesPlaceIsAPause(t *testing.T) {
	q := Dir{Root: t.TempDir()}
	if err := q.Push(task.Task{ID: "KW-1"}); err != nil {
		t.Fatal(err)
	}
	// A pause written by hand, with no time in it.
	if err := os.Mkdir(filepath.Join(q.Root, pauseFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := q.Paused(); !ok {
		t.Fatal("a directory at the pause's place doesn't pause the queue")
	}
	if _, _, ok, _ := q.Claim(); ok {
		t.Fatal("a task was claimed while something sat at the pause's place")
	}
}

func TestASnapshotListsTheQueueByName(t *testing.T) {
	now := time.Date(2026, 10, 15, 8, 0, 0, 0, time.UTC)
	q := Dir{Root: t.TempDir(), Now: func() time.Time { return now }}
	for _, id := range []string{"KW-1", "KW-2", "KW-3"} {
		if err := q.Push(task.Task{ID: id}); err != nil {
			t.Fatal(err)
		}
		now = now.Add(time.Minute)
	}
	_, claim, ok, err := q.Claim()
	if !ok || err != nil {
		t.Fatal(err)
	}
	if _, _, ok, err := q.Claim(); !ok || err != nil {
		t.Fatal(err)
	}
	if err := q.Finish(claim, Done{TaskID: "KW-1", Outcome: task.Failed, Reason: "r", Finished: now}); err != nil {
		t.Fatal(err)
	}
	s, err := q.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	want := time.Date(2026, 10, 15, 8, 2, 0, 0, time.UTC)
	if len(s.Pending) != 1 || s.Pending[0].TaskID != "kw-3" || !s.Pending[0].Since.Equal(want) {
		t.Errorf("pending = %+v; want kw-3, queued at %v", s.Pending, want)
	}
	if len(s.Claimed) != 1 || s.Claimed[0].TaskID != "kw-2" {
		t.Errorf("claimed = %+v; want kw-2", s.Claimed)
	}
	if len(s.Done) != 1 || s.Done[0].TaskID != "kw-1" {
		t.Errorf("done = %+v; want kw-1", s.Done)
	}
	if s.Paused {
		t.Error("a queue never paused reads as paused")
	}
	if err := q.Pause(); err != nil {
		t.Fatal(err)
	}
	if s, err := q.Snapshot(); err != nil || !s.Paused || !s.Since.Equal(now) {
		t.Errorf("Snapshot() of a paused queue = %+v, %v", s, err)
	}
}

func TestAClaimRunsWhileItsWorkerAsksAfterIt(t *testing.T) {
	q := Dir{Root: t.TempDir()}
	for _, id := range []string{"KW-1", "KW-2"} {
		if err := q.Push(task.Task{ID: id}); err != nil {
			t.Fatal(err)
		}
	}
	// Tasks that waited longer than ClaimLapse: a claim of one is fresh all
	// the same, since claiming writes the item anew.
	waited := time.Now().Add(-2 * ClaimLapse)
	pending, err := filepath.Glob(filepath.Join(q.Root, "pending", "*.json"))
	if err != nil || len(pending) != 2 {
		t.Fatalf("pending = %q, %v", pending, err)
	}
	for _, p := range pending {
		if err := os.Chtimes(p, waited, waited); err != nil {
			t.Fatal(err)
		}
	}
	_, claim, ok, err := q.Claim()
	if !ok || err != nil {
		t.Fatalf("claim = %v, %v", ok, err)
	}
	running := func(now time.Time) bool {
		t.Helper()
		s, err := q.Snapshot()
		if err != nil {
			t.Fatal(err)
		}
		return s.Running(now)
	}
	if !running(time.Now()) {
		t.Error("a claim just made doesn't run")
	}
	if running(time.Now().Add(ClaimLapse + time.Second)) {
		t.Error("a claim nobody asked after for longer than ClaimLapse runs")
	}
	// A worker that crashed asks after its claim no more.
	old := time.Now().Add(-2 * ClaimLapse)
	if err := os.Chtimes(filepath.Join(q.Root, "claimed", claim), old, old); err != nil {
		t.Fatal(err)
	}
	if running(time.Now()) {
		t.Error("a claim left behind runs")
	}
	// One running asks every few seconds whether it was cancelled.
	if cancelled, err := q.Cancelled(claim); cancelled || err != nil {
		t.Fatalf("Cancelled = %v, %v", cancelled, err)
	}
	if !running(time.Now()) {
		t.Error("a claim its worker asked after doesn't run")
	}
	// Asking after a claim that finished marks nothing, and says so plainly.
	if err := q.Finish(claim, Done{TaskID: "KW-1", Outcome: task.Failed, Reason: "r", Finished: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if cancelled, err := q.Cancelled(claim); cancelled || err != nil {
		t.Errorf("Cancelled of a finished claim = %v, %v", cancelled, err)
	}
	if s, err := q.Snapshot(); err != nil || len(s.Claimed) != 0 || s.Running(time.Now()) {
		t.Errorf("Snapshot() = %+v, %v; want nothing claimed", s, err)
	}
}
