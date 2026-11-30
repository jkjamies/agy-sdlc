package queue

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/task"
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

func TestBadFilesAreRejectedAndTheRestStillFlow(t *testing.T) {
	q := Dir{Root: t.TempDir(), Now: clock()}
	q.Push(task.Task{ID: "KW-1"})
	q.Push(task.Task{ID: "KW-2"})
	pending := filepath.Join(q.Root, "pending")
	names, _ := os.ReadDir(pending)
	// The oldest item is garbage: it is set aside, and the next is claimed.
	os.WriteFile(filepath.Join(pending, names[0].Name()), []byte("{not json"), 0o600)
	it, claim, ok, err := q.Claim()
	if err != nil || !ok || it.Task.ID != "KW-2" {
		t.Fatalf("Claim() = %+v, %v, %v", it.Task, ok, err)
	}
	// Reports: one fine, one garbage, one too big, one for another task.
	q.Finish(claim, Done{TaskID: "KW-2", Outcome: task.ReadyForPR})
	done := filepath.Join(q.Root, "done")
	os.WriteFile(filepath.Join(done, "00000000000000000001-kw-3.json"), []byte("{"), 0o600)
	os.WriteFile(filepath.Join(done, "00000000000000000002-kw-4.json"), make([]byte, MaxItem+1), 0o600)
	os.WriteFile(filepath.Join(done, "00000000000000000003-kw-5.json"), []byte(`{"task_id":"KW-2","outcome":"ready_for_pr"}`), 0o600)
	results, kept, err := q.Results()
	if err == nil || len(results) != 1 || results[0].TaskID != "KW-2" || len(kept) != 1 {
		t.Fatalf("Results() = %+v, %v, %v", results, kept, err)
	}
	rejected, _ := os.ReadDir(filepath.Join(q.Root, "rejected"))
	if len(rejected) != 4 {
		t.Fatalf("%d files rejected, want 4", len(rejected))
	}
	// A second look finds only the good report: the bad ones are gone.
	if results, _, err := q.Results(); err != nil || len(results) != 1 {
		t.Fatalf("Results() again = %+v, %v", results, err)
	}
}

func TestIDsMatchWhole(t *testing.T) {
	q := Dir{Root: t.TempDir(), Now: clock()}
	q.Push(task.Task{ID: "acme-WEB-12"})
	if ok, _ := q.Pending("WEB-12"); ok {
		t.Fatal("WEB-12 matched acme-web-12")
	}
	if ok, _ := q.Pending("ACME-web-12"); !ok {
		t.Fatal("the same ID in another case must match")
	}
	_, claim, _, _ := q.Claim()
	q.Finish(claim, Done{TaskID: "acme-WEB-12", Outcome: task.Failed})
	if ok, _ := q.Finished("acme-web-12"); !ok {
		t.Fatal("Finished() missed a waiting report")
	}
	if ok, _ := q.Finished("web-12"); ok {
		t.Fatal("Finished() matched a suffix")
	}
}

func TestTheQueueWontFollowALink(t *testing.T) {
	root := t.TempDir()
	elsewhere := t.TempDir()
	if err := os.Symlink(elsewhere, filepath.Join(root, "pending")); err != nil {
		t.Fatal(err)
	}
	q := Dir{Root: root, Now: clock()}
	if err := q.Push(task.Task{ID: "KW-1"}); err == nil {
		t.Fatal("Push wrote through a linked pending/")
	}
	if entries, _ := os.ReadDir(elsewhere); len(entries) != 0 {
		t.Fatal("a file landed outside the queue")
	}
}

func TestAnItemThatKeepsDyingIsReportedFailed(t *testing.T) {
	q := Dir{Root: t.TempDir(), Now: clock()}
	if err := q.Push(task.Task{ID: "KW-1"}); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= maxClaims; i++ {
		it, _, ok, err := q.Claim()
		if err != nil || !ok || it.Claims != i {
			t.Fatalf("claim %d: %+v, %v, %v", i, it, ok, err)
		}
		// The worker died: a restart puts the claim back.
		if _, err := q.Requeue(); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, ok, err := q.Claim(); err != nil || ok {
		t.Fatalf("Claim() = %v, %v; an item past its claims must not run again", ok, err)
	}
	results, _, err := q.Results()
	if err != nil || len(results) != 1 || results[0].Outcome != task.Failed || !strings.Contains(results[0].Reason, "without a report") {
		t.Fatalf("Results() = %+v, %v", results, err)
	}
}

func TestOnlyALiveClaimCanBeReportedOn(t *testing.T) {
	q := Dir{Root: t.TempDir(), Now: clock()}
	if err := q.Finish("00000000000000000001-kw-1.json", Done{TaskID: "KW-1", Outcome: task.ReadyForPR}); err == nil {
		t.Fatal("a report was taken for an item never claimed")
	}
	if results, _, _ := q.Results(); len(results) != 0 {
		t.Fatalf("Results() = %+v", results)
	}
	// A claim put back, as another worker's start puts every claim back,
	// is turned down like the socket turns it down: asking again won't help.
	if err := q.Push(task.Task{ID: "KW-2"}); err != nil {
		t.Fatal(err)
	}
	_, claim, _, err := q.Claim()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := q.Requeue(); err != nil {
		t.Fatal(err)
	}
	if err := q.Finish(claim, Done{TaskID: "KW-2", Outcome: task.ReadyForPR}); !errors.Is(err, ErrNotClaimed) || !Refused(err) {
		t.Fatalf("Finish() = %v; a claim put back must be refused", err)
	}
}

func TestEveryOutcomeTheOrchestratorKnowsIsTaken(t *testing.T) {
	for _, o := range []task.Outcome{task.ReadyForPR, task.Unreviewed, task.NeedsHuman, task.Failed, task.Cancelled} {
		q := Dir{Root: t.TempDir(), Now: clock()}
		if err := q.Push(task.Task{ID: "KW-1"}); err != nil {
			t.Fatal(err)
		}
		_, claim, _, _ := q.Claim()
		if err := q.Finish(claim, Done{TaskID: "KW-1", Outcome: o}); err != nil {
			t.Fatal(err)
		}
		if results, _, err := q.Results(); err != nil || len(results) != 1 || results[0].Outcome != o {
			t.Errorf("%s: Results() = %+v, %v", o, results, err)
		}
	}
}

func TestAReportWithAnUnknownOutcomeIsRejected(t *testing.T) {
	q := Dir{Root: t.TempDir(), Now: clock()}
	if err := q.Push(task.Task{ID: "KW-1"}); err != nil {
		t.Fatal(err)
	}
	_, claim, _, _ := q.Claim()
	if err := q.Finish(claim, Done{TaskID: "KW-1", Outcome: "merged"}); err != nil {
		t.Fatal(err)
	}
	// Applied, it would fail every pass and never be acknowledged.
	results, _, err := q.Results()
	if err == nil || len(results) != 0 {
		t.Fatalf("Results() = %+v, %v; an unknown outcome must be rejected", results, err)
	}
	if entries, _ := os.ReadDir(filepath.Join(q.Root, "rejected")); len(entries) != 1 {
		t.Fatalf("rejected/ holds %d files", len(entries))
	}
}

func TestASharedLockKeepsPendingExact(t *testing.T) {
	lock := &sync.Mutex{}
	q := Dir{Root: t.TempDir(), Now: clock(), Lock: lock}
	if err := q.Push(task.Task{ID: "KW-1"}); err != nil {
		t.Fatal(err)
	}
	pending, _ := q.dir("pending")
	claimed, _ := q.dir("claimed")
	names, _ := list(pending)
	// A client flips the item between pending/ and claimed/, as claims and
	// requeues do under the lock, while the orchestrator asks whether it
	// is still queued.
	flip := func(from, to string) {
		lock.Lock()
		defer lock.Unlock()
		os.Rename(filepath.Join(from, names[0]), filepath.Join(to, names[0]))
	}
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			flip(pending, claimed)
			flip(claimed, pending)
		}
	}()
	misses := 0
	for i := 0; i < 2000; i++ {
		if ok, err := q.Pending("KW-1"); err != nil || !ok {
			misses++
		}
	}
	close(stop)
	wg.Wait()
	if misses != 0 {
		t.Fatalf("Pending missed a queued task %d times", misses)
	}
}

func TestClaimersWithNoLockShareEachItemOut(t *testing.T) {
	// With no Lock, claimers race to rename the same items, and each that
	// loses goes on to the next: so many, all set off at once, that they
	// lose every time, round after round, and still no item goes twice.
	q := Dir{Root: t.TempDir(), Now: clock()}
	for round := 0; round < 20; round++ {
		for i := 0; i < 3; i++ {
			if err := q.Push(task.Task{ID: fmt.Sprintf("r%d-%d", round, i)}); err != nil {
				t.Fatal(err)
			}
		}
		var mu sync.Mutex
		got := map[string]int{}
		start := make(chan struct{})
		var wg sync.WaitGroup
		for c := 0; c < 16; c++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				if it, _, ok, err := q.Claim(); err == nil && ok {
					mu.Lock()
					got[it.Task.ID]++
					mu.Unlock()
				}
			}()
		}
		close(start)
		wg.Wait()
		if len(got) != 3 {
			t.Fatalf("round %d: claims = %v; want each of the three, once", round, got)
		}
		for id, n := range got {
			if n != 1 {
				t.Fatalf("round %d: %s claimed %d times", round, id, n)
			}
		}
	}
}

func TestTheOwnersCancelDropsAWaitingTaskAndMarksARunningOne(t *testing.T) {
	q := Dir{Root: t.TempDir(), Now: clock()}
	for _, id := range []string{"KW-1", "KW-2"} {
		if err := q.Push(task.Task{ID: id}); err != nil {
			t.Fatal(err)
		}
	}
	// KW-1 runs; KW-2 waits.
	_, claim, ok, err := q.Claim()
	if err != nil || !ok {
		t.Fatalf("Claim() = %v, %v", ok, err)
	}
	// One waiting never runs: it is reported cancelled, under its own ID.
	if c, err := q.Cancel("kw-2"); err != nil || c != Dropped {
		t.Fatalf("Cancel() of a waiting task = %v, %v", c, err)
	}
	if pending, _ := q.Pending("KW-2"); pending {
		t.Fatal("a cancelled task is still waiting")
	}
	results, _, err := q.Results()
	if err != nil || len(results) != 1 || results[0].TaskID != "KW-2" || results[0].Outcome != task.Cancelled {
		t.Fatalf("Results() = %+v, %v", results, err)
	}
	// One running is marked, for its worker to stop.
	if cancelled, err := q.Cancelled(claim); err != nil || cancelled {
		t.Fatalf("Cancelled() before the cancel = %v, %v", cancelled, err)
	}
	if c, err := q.Cancel("KW-1"); err != nil || c != Stopping {
		t.Fatalf("Cancel() of a running task = %v, %v", c, err)
	}
	if cancelled, err := q.Cancelled(claim); err != nil || !cancelled {
		t.Fatalf("Cancelled() = %v, %v", cancelled, err)
	}
	// Its report clears the mark.
	if err := q.Finish(claim, Done{TaskID: "KW-1", Outcome: task.Cancelled}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(q.Root, "cancel", claim)); !os.IsNotExist(err) {
		t.Fatalf("the mark outlived the report: %v", err)
	}
	if c, err := q.Cancel("KW-1"); err != nil || c != NotQueued {
		t.Fatalf("Cancel() of a task neither waiting nor running = %v, %v", c, err)
	}
	if _, err := q.Cancelled("../x"); err == nil {
		t.Fatal("Cancelled() of a name no claim has = nil")
	}
}

func TestACancelledTaskACrashLeftClaimedDoesntStartOver(t *testing.T) {
	q := Dir{Root: t.TempDir(), Now: clock()}
	for _, id := range []string{"KW-1", "KW-2"} {
		if err := q.Push(task.Task{ID: id}); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if _, _, ok, err := q.Claim(); err != nil || !ok {
			t.Fatalf("Claim() = %v, %v", ok, err)
		}
	}
	if _, err := q.Cancel("KW-1"); err != nil {
		t.Fatal(err)
	}
	// The worker died with both: KW-2 starts over, KW-1 is reported.
	if n, err := q.Requeue(); err != nil || n != 1 {
		t.Fatalf("Requeue() = %d, %v", n, err)
	}
	if pending, _ := q.Pending("KW-2"); !pending {
		t.Fatal("KW-2 should be waiting again")
	}
	results, _, _ := q.Results()
	if len(results) != 1 || results[0].TaskID != "KW-1" || results[0].Outcome != task.Cancelled {
		t.Fatalf("Results() = %+v", results)
	}
}

func TestACancelOfWhatCantBeReadIsRejectedNotRun(t *testing.T) {
	// A waiting item that can't be read goes to rejected/, and is no
	// cancel's to report.
	q := Dir{Root: t.TempDir(), Now: clock()}
	pending := filepath.Join(q.Root, "pending")
	if err := os.MkdirAll(pending, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pending, "00000000000000000001-kw-1.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if c, err := q.Cancel("KW-1"); err == nil || c != NotQueued {
		t.Fatalf("Cancel() of an unreadable item = %v, %v", c, err)
	}
	if entries, _ := os.ReadDir(filepath.Join(q.Root, "rejected")); len(entries) != 1 {
		t.Fatalf("rejected/ holds %v", entries)
	}
	// So is a cancelled claim a crash left that can't be read.
	q = Dir{Root: t.TempDir(), Now: clock()}
	if err := q.Push(task.Task{ID: "KW-2"}); err != nil {
		t.Fatal(err)
	}
	_, claim, _, _ := q.Claim()
	if _, err := q.Cancel("KW-2"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(q.Root, "claimed", claim), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := q.Requeue(); err == nil {
		t.Fatal("Requeue() of an unreadable cancelled claim = nil")
	}
	if pending, _ := q.Pending("KW-2"); pending {
		t.Fatal("the unreadable cancelled claim started over")
	}
	// And a queue that isn't a real directory cancels nothing.
	linked := filepath.Join(t.TempDir(), "queue")
	if err := os.Symlink(t.TempDir(), linked); err != nil {
		t.Fatal(err)
	}
	if _, err := (Dir{Root: linked}).Cancel("KW-1"); err == nil {
		t.Fatal("Cancel() through a link = nil")
	}
	if _, err := (Dir{Root: linked}).Cancelled(claim); err == nil {
		t.Fatal("Cancelled() through a link = nil")
	}
}

func TestKeepOutputsPreservedOnSyntheticResumedReportsAndRejectedWhenPublishable(t *testing.T) {
	q := Dir{Root: t.TempDir(), Now: clock()}
	// 1. Waiting resumed item dropped by Cancel sets KeepOutputs.
	if err := q.Push(task.Task{ID: "KW-1", Resume: true}); err != nil {
		t.Fatal(err)
	}
	if c, err := q.Cancel("KW-1"); err != nil || c != Dropped {
		t.Fatalf("Cancel(KW-1) = %v, %v", c, err)
	}
	// 2. Claimed resumed item cancelled before Requeue sets KeepOutputs.
	if err := q.Push(task.Task{ID: "KW-2", Resume: true}); err != nil {
		t.Fatal(err)
	}
	if _, _, ok, err := q.Claim(); err != nil || !ok {
		t.Fatalf("Claim(KW-2) = %v, %v", ok, err)
	}
	if _, err := q.Cancel("KW-2"); err != nil {
		t.Fatal(err)
	}
	if n, err := q.Requeue(); err != nil || n != 0 {
		t.Fatalf("Requeue(KW-2) = %d, %v", n, err)
	}
	// 3. Resumed item exceeding maxClaims sets KeepOutputs.
	if err := q.Push(task.Task{ID: "KW-3", Resume: true}); err != nil {
		t.Fatal(err)
	}
	for range maxClaims {
		if _, _, ok, err := q.Claim(); err != nil || !ok {
			t.Fatalf("Claim(KW-3) = %v, %v", ok, err)
		}
		if _, err := q.Requeue(); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, ok, err := q.Claim(); err != nil || ok {
		t.Fatalf("Claim(KW-3 past maxClaims) = %v, %v", ok, err)
	}
	// 4. Forged publishable Done with KeepOutputs is rejected by Results.
	if err := q.Push(task.Task{ID: "KW-4", Resume: true}); err != nil {
		t.Fatal(err)
	}
	_, badClaim, ok, err := q.Claim()
	if err != nil || !ok {
		t.Fatalf("Claim(KW-4) = %v, %v", ok, err)
	}
	if err := q.Finish(badClaim, Done{TaskID: "KW-4", Outcome: task.ReadyForPR, KeepOutputs: true}); err != nil {
		t.Fatal(err)
	}

	results, names, err := q.Results()
	if err == nil || !strings.Contains(err.Error(), "keeps prior outputs on publishable outcome") {
		t.Fatalf("Results() err = %v; want publishable KeepOutputs error", err)
	}
	if len(results) != 3 || len(names) != 3 {
		t.Fatalf("Results() = %+v; want 3 valid resumed reports", results)
	}
	for _, r := range results {
		if !r.KeepOutputs {
			t.Fatalf("expected KeepOutputs on %+v", r)
		}
	}
	if _, _, err := q.claimedItem("../bad"); err == nil {
		t.Fatal("claimedItem(bad) = nil")
	}
	if _, ok, err := q.claimedItem(badClaim); err != nil || ok {
		t.Fatalf("claimedItem(missing) = %v, %v", ok, err)
	}
}

func TestEncodeItemMatchesPushEncoding(t *testing.T) {
	fixedNow := time.Date(2026, 11, 15, 19, 30, 0, 123456789, time.UTC)
	q := Dir{Root: t.TempDir(), Now: func() time.Time { return fixedNow }}
	tk := task.Task{ID: "KE-1", Kind: task.KindNew, Repo: "demo", BaseRef: "main", Ticket: task.Ticket{Title: "hi"}}
	if err := q.Push(tk); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(filepath.Join(q.Root, "pending"))
	if err != nil || len(entries) != 1 {
		t.Fatalf("pending = %v, %v", entries, err)
	}
	onDisk, err := os.ReadFile(filepath.Join(q.Root, "pending", entries[0].Name()))
	if err != nil {
		t.Fatal(err)
	}
	want, err := EncodeItem(Item{Task: tk, Enqueued: fixedNow})
	if err != nil {
		t.Fatal(err)
	}
	if string(onDisk) != string(want) {
		t.Fatalf("Push wrote %d bytes != EncodeItem %d bytes", len(onDisk), len(want))
	}
}

func TestDoneTelemetryValidation(t *testing.T) {
	q := Dir{Root: t.TempDir(), Now: clock()}
	issued := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)

	// Valid DoneTelemetry round-trips cleanly.
	if err := q.Push(task.Task{ID: "KW-T1", Resume: true}); err != nil {
		t.Fatal(err)
	}
	_, claim1, ok, err := q.Claim()
	if err != nil || !ok {
		t.Fatalf("Claim(KW-T1) = %v, %v", ok, err)
	}
	wantTel := &DoneTelemetry{
		Issued:        issued,
		Mode:          "continue",
		Model:         task.Model{ID: "gemini-3.8-pro", Label: "Pro", Effort: "high"},
		Rounds:        2,
		Tokens:        1500,
		Usage:         task.Usage{Input: 1200, Output: 300, CacheRead: 4000},
		Reviews:       1,
		ReviewStats:   task.ReviewStats{CLIReviews: 1, Major: 1},
		AgentSeconds:  25,
		CheckSeconds:  8,
		ReviewSeconds: 12,
		FinishedAt:    issued.Add(time.Minute),
	}
	if err := q.Finish(claim1, Done{TaskID: "KW-T1", Outcome: task.NeedsHuman, KeepOutputs: true, Telemetry: wantTel}); err != nil {
		t.Fatal(err)
	}
	results, _, err := q.Results()
	if err != nil || len(results) != 1 || results[0].Telemetry == nil || *results[0].Telemetry != *wantTel {
		t.Fatalf("Results() = %+v, %v; want %+v", results, err, wantTel)
	}

	// Invalid telemetry reports (negative counts or oversized model ID) are rejected by Results.
	badCases := []struct {
		id  string
		tel *DoneTelemetry
	}{
		{id: "KW-T2", tel: &DoneTelemetry{Tokens: -1}},
		{id: "KW-T3", tel: &DoneTelemetry{Model: task.Model{ID: strings.Repeat("x", 201)}}},
		{id: "KW-T4", tel: &DoneTelemetry{AgentSeconds: -5}},
	}
	for _, tc := range badCases {
		badQ := Dir{Root: t.TempDir(), Now: clock()}
		if err := badQ.Push(task.Task{ID: tc.id}); err != nil {
			t.Fatal(err)
		}
		_, claim, ok, err := badQ.Claim()
		if err != nil || !ok {
			t.Fatalf("Claim(%s) = %v, %v", tc.id, ok, err)
		}
		if err := badQ.Finish(claim, Done{TaskID: tc.id, Outcome: task.Failed, Telemetry: tc.tel}); err != nil {
			t.Fatal(err)
		}
		got, _, err := badQ.Results()
		if err == nil || len(got) != 0 {
			t.Fatalf("Results(%s) = %+v, %v; want error and 0 accepted reports", tc.id, got, err)
		}
	}
}
