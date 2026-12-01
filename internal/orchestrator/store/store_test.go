package store

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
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
	for s, final := range map[State]bool{Merged: true, Closed: true, Declined: true, Dropped: false, Waiting: false, Published: false} {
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

func TestStageNameAndLastWorkerRun(t *testing.T) {
	if got := (Run{}).StageName(); got != "run" {
		t.Fatalf("StageName() = %q, want run", got)
	}
	if got := (Run{Stage: "triage"}).StageName(); got != "triage" {
		t.Fatalf("StageName() = %q, want triage", got)
	}

	var r Record
	r.AddRun(Run{Stage: "route", FinishedAt: at(1), Outcome: "routed", Usage: task.Usage{Input: 10}})
	r.AddRun(Run{Stage: "triage", FinishedAt: at(2), Outcome: "triaged", Usage: task.Usage{Input: 20}})
	if _, ok := r.LastWorkerRun(); ok {
		t.Fatal("LastWorkerRun() = true before any worker run")
	}

	r.AddRun(Run{TaskID: "KW-1-1", Stage: "run", FinishedAt: at(3), Outcome: "passed", Usage: task.Usage{Input: 30}})
	r.AddRun(Run{Stage: "plan", FinishedAt: at(4), Outcome: "planned", Usage: task.Usage{Input: 40}})
	got, ok := r.LastWorkerRun()
	if !ok || got.TaskID != "KW-1-1" {
		t.Fatalf("LastWorkerRun() = %+v, %v; want KW-1-1", got, ok)
	}
	if r.Total.Runs != 4 || r.Total.Usage.Input != 100 {
		t.Fatalf("Total = %+v; want 4 runs and 100 input tokens", r.Total)
	}
}

func TestPRReviewStatsAndDedupSync(t *testing.T) {
	var r Record
	r.AddRun(Run{
		TaskID:      "KW-1-1",
		Stage:       "fix",
		FinishedAt:  at(1),
		ReviewStats: task.ReviewStats{CLIReviews: 1, Major: 1, Accepted: 1},
	})
	// Zero-activity delta is ignored.
	r.AddPRReviewStats(at(2), task.ReviewStats{}, "KW-1-1")
	if len(r.PRReviews) != 0 {
		t.Fatalf("empty delta appended PRReviews: %+v", r.PRReviews)
	}
	// Resolve disposition delta with matching Run updates the Run and Total without adding a duplicate PRReviewEvent.
	r.AddPRReviewStats(at(2), task.ReviewStats{Accepted: 2, Rejected: 1}, "KW-1-1")
	if len(r.PRReviews) != 0 || r.Runs[0].ReviewStats.Accepted != 3 || r.Total.ReviewStats.Accepted != 3 || r.Total.ReviewStats.Rejected != 1 {
		t.Fatalf("after resolve delta: PRReviews=%+v Run=%+v Total=%+v", r.PRReviews, r.Runs[0].ReviewStats, r.Total.ReviewStats)
	}
	// PR observation events accumulate up to MaxPRReviewEvents while Total retains everything.
	for i := range MaxPRReviewEvents + 5 {
		r.AddPRReviewStats(at(i), task.ReviewStats{PRReviews: 1, Minor: 1}, "")
	}
	if len(r.PRReviews) != MaxPRReviewEvents || r.Total.ReviewStats.PRReviews != MaxPRReviewEvents+5 {
		t.Fatalf("len(PRReviews)=%d total PRReviews=%d", len(r.PRReviews), r.Total.ReviewStats.PRReviews)
	}
	r.SyncPRReviewSeen(nil, nil, nil)
	heads := make([]string, maxPRReviewDedup+3)
	for i := range heads {
		heads[i] = fmt.Sprintf("sha-%d", i)
	}
	r.SyncPRReviewSeen([]string{"sha-0", "", "sha-1"}, []string{"T1"}, []string{"T1:1"})
	r.SyncPRReviewSeen(heads, []string{"T1", "T2"}, []string{"T1:1", "T2:1"})
	if len(r.PRReviewHeadSHAs) != maxPRReviewDedup || r.PRReviewHeadSHAs[0] != "sha-3" {
		t.Fatalf("PRReviewHeadSHAs len=%d first=%q", len(r.PRReviewHeadSHAs), r.PRReviewHeadSHAs[0])
	}
	if !slices.Equal(r.PRReviewThreadIDs, []string{"T1", "T2"}) || !slices.Equal(r.PRReviewDispositions, []string{"T1:1", "T2:1"}) {
		t.Fatalf("threads=%v disps=%v", r.PRReviewThreadIDs, r.PRReviewDispositions)
	}
}

func TestRetryAfterRoundTripsAndOmitsZero(t *testing.T) {
	d := Dir{Root: t.TempDir()}
	r := Record{ID: "KW-99", State: Queued, RetryAfter: at(15), Created: at(0)}
	if err := d.Put(r); err != nil {
		t.Fatal(err)
	}
	got, ok, err := d.Get("KW-99")
	if err != nil || !ok || !got.RetryAfter.Equal(at(15)) {
		t.Fatalf("Get() RetryAfter = %v, %v, %v; want %v", got.RetryAfter, ok, err, at(15))
	}
	r.RetryAfter = time.Time{}
	if err := d.Put(r); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(d.Root, "kw-99.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "retry_after") {
		t.Fatalf("zero RetryAfter serialized in JSON:\n%s", raw)
	}
}

func TestUpsertRunMonotonicDeltasAndFinalization(t *testing.T) {
	var r Record
	// UpsertRun ignores runs missing TaskID or Issued (pre-worker stages use AddRun).
	r.UpsertRun(Run{Stage: "plan", FinishedAt: at(1), Outcome: "planned", Rounds: 1, Usage: task.Usage{Input: 100, Output: 50}, AgentSeconds: 3})
	r.UpsertRun(Run{TaskID: "KW-1", Stage: "run", FinishedAt: at(2), Outcome: "failed", Rounds: 1, Usage: task.Usage{Input: 200, Output: 100}})
	if len(r.Runs) != 0 || r.Total.Runs != 0 {
		t.Fatalf("missing TaskID/Issued upserts recorded: runs=%d total.Runs=%d; want 0, 0", len(r.Runs), r.Total.Runs)
	}
	r.AddRun(Run{Stage: "plan", FinishedAt: at(1), Outcome: "planned", Rounds: 1, Usage: task.Usage{Input: 100, Output: 50}, AgentSeconds: 3})
	r.AddRun(Run{TaskID: "KW-1", Issued: at(2), Stage: "run", FinishedAt: at(2), Outcome: "failed", Rounds: 1, Usage: task.Usage{Input: 200, Output: 100}})
	if len(r.Runs) != 2 || r.Total.Runs != 2 {
		t.Fatalf("AddRun setup = %d runs, total.Runs=%d; want 2, 2", len(r.Runs), r.Total.Runs)
	}

	issued := at(5)
	// First checkpoint inserts an InProgress run and increments Total.Runs once.
	r.UpsertRun(Run{
		TaskID:       "KW-1",
		Issued:       issued,
		FinishedAt:   at(6),
		InProgress:   true,
		Outcome:      "running (checks)",
		Stage:        "run",
		Mode:         "continue",
		Model:        task.Model{ID: "gemini-3.8-pro", Label: "Pro", Effort: "high"},
		Rounds:       1,
		Usage:        task.Usage{Input: 1000, Output: 200, Thinking: 40, CacheRead: 5000},
		AgentSeconds: 18,
	})
	if len(r.Runs) != 3 || r.Total.Runs != 3 || !r.Runs[2].InProgress || r.Runs[2].Tokens() != 1200 {
		t.Fatalf("after round 1 checkpoint: runs=%+v total=%+v", r.Runs, r.Total)
	}
	// LastWorkerRun skips InProgress runs and returns the prior finished worker run.
	if last, ok := r.LastWorkerRun(); !ok || last.InProgress || !last.FinishedAt.Equal(at(2)) {
		t.Fatalf("LastWorkerRun during active checkpoint = %+v, %v; want finished at(2)", last, ok)
	}

	// Shallow copy before in-place update must not be mutated by UpsertRun.
	before := r
	// Round 2 checkpoint with a lower/negative value clamps monotonically and adds only positive deltas.
	r.UpsertRun(Run{
		TaskID:        "kw-1",
		Issued:        issued,
		FinishedAt:    at(8),
		InProgress:    true,
		Outcome:       "running (review)",
		Model:         task.Model{ID: "gemini-3.8-pro"},
		Rounds:        2,
		Usage:         task.Usage{Input: 900, Output: 500, Thinking: -5, CacheRead: 9000},
		ReviewStats:   task.ReviewStats{CLIReviews: 1, Major: 2},
		AgentSeconds:  30,
		CheckSeconds:  12,
		ReviewSeconds: 20,
	})
	if slices.Equal(before.Runs, r.Runs) {
		t.Fatal("UpsertRun mutated caller's backing slice in place")
	}
	if len(r.Runs) != 3 || r.Total.Runs != 3 {
		t.Fatalf("round 2 upsert created duplicate row: len=%d total.Runs=%d", len(r.Runs), r.Total.Runs)
	}
	got := r.Runs[2]
	if got.Mode != "continue" || got.Model.Label != "Pro" || got.Model.Effort != "high" {
		t.Fatalf("round 2 upsert lost Mode/Model metadata: %+v", got)
	}
	if got.Usage != (task.Usage{Input: 1000, Output: 500, Thinking: 40, CacheRead: 9000}) || got.Tokens() != 1500 || got.ReviewStats.CLIReviews != 1 || got.ReviewStats.Major != 2 {
		t.Fatalf("round 2 upsert usage/reviews = %+v", got)
	}
	if r.Total.Usage != (task.Usage{Input: 1300, Output: 650, Thinking: 40, CacheRead: 9000}) || r.Total.ReviewStats.CLIReviews != 1 || r.Total.Rounds != 4 {
		t.Fatalf("Total after round 2 upsert = %+v", r.Total)
	}

	// Finalization settles the same row without double-counting and exposes it via LastWorkerRun.
	r.UpsertRun(Run{
		TaskID:        "KW-1",
		Issued:        issued,
		FinishedAt:    at(10),
		InProgress:    false,
		Outcome:       "ready_for_pr",
		Rounds:        2,
		Usage:         task.Usage{Input: 1000, Output: 500, Thinking: 40, CacheRead: 9000},
		ReviewStats:   task.ReviewStats{CLIReviews: 1, Major: 2, Accepted: 2},
		AgentSeconds:  30,
		CheckSeconds:  14,
		ReviewSeconds: 25,
	})
	if len(r.Runs) != 3 || r.Total.Runs != 3 || r.Runs[2].InProgress || r.Runs[2].Outcome != "ready_for_pr" {
		t.Fatalf("after finalization: run=%+v total=%+v", r.Runs[2], r.Total)
	}
	if r.Total.ReviewStats.Accepted != 2 || r.Total.CheckSeconds != 14 || r.Total.ReviewSeconds != 25 {
		t.Fatalf("Total after finalization = %+v", r.Total)
	}
	if last, ok := r.LastWorkerRun(); !ok || last.InProgress || !last.FinishedAt.Equal(at(10)) {
		t.Fatalf("LastWorkerRun after finalization = %+v, %v; want finished at(10)", last, ok)
	}

	// A stale InProgress checkpoint never regresses a finalized run.
	r.UpsertRun(Run{TaskID: "KW-1", Issued: issued, FinishedAt: at(11), InProgress: true, Outcome: "running (checks)", Rounds: 3, Usage: task.Usage{Input: 9999}})
	if r.Runs[2].InProgress || r.Runs[2].Outcome != "ready_for_pr" || r.Total.Usage.Input != 1300 {
		t.Fatalf("stale InProgress regressed finalized run: run=%+v total=%+v", r.Runs[2], r.Total)
	}

	// Dir.Get stays tolerant of archived JSON carrying removed legacy Run/Total keys.
	d := Dir{Root: t.TempDir()}
	legacyJSON := `{"id":"KW-OLD","state":"merged","runs":[{"task_id":"KW-OLD","rounds":1,"tokens":500,"reviews":2,"usage":{"input_tokens":400,"output_tokens":100},"review_stats":{"cli_reviews":2}}],"total":{"runs":1,"rounds":1,"reviews":2,"usage":{"input_tokens":400,"output_tokens":100},"review_stats":{"cli_reviews":2}}}`
	if err := os.WriteFile(filepath.Join(d.Root, "kw-old.json"), []byte(legacyJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	oldRec, ok, err := d.Get("KW-OLD")
	if err != nil || !ok || len(oldRec.Runs) != 1 || oldRec.Runs[0].Tokens() != 500 || oldRec.Total.ReviewStats.CLIReviews != 2 {
		t.Fatalf("Get(legacy JSON) = %+v, %v, %v", oldRec, ok, err)
	}
}

func TestPriorPlanAndTicketSnapshotRoundTripAndBounds(t *testing.T) {
	d := Dir{Root: t.TempDir()}
	tk := tickets.Ticket{Key: "KW-55", Title: "Add flag\r\n", Body: "Line 1\r\nLine 2\rLine 3"}
	snap := TicketSnapshot(tk)
	wantSnap := "Title: Add flag\n\n\nLine 1\nLine 2\nLine 3"
	if snap != wantSnap {
		t.Fatalf("TicketSnapshot() = %q, want %q", snap, wantSnap)
	}
	if titleOnly := TicketSnapshot(tickets.Ticket{Title: "Only title"}); titleOnly != "Title: Only title" {
		t.Fatalf("TicketSnapshot(title only) = %q", titleOnly)
	}
	if got := ClipBytes("abc", 0); got != "" {
		t.Fatalf("ClipBytes(0) = %q, want empty", got)
	}
	if got := ClipBytes("abc", 10); got != "abc" {
		t.Fatalf("ClipBytes(10) = %q, want abc", got)
	}
	multi := strings.Repeat("é", MaxPriorTicket)
	clipped := ClipBytes(multi, 5)
	if len(clipped) > 5 || !utf8.ValidString(clipped) || clipped != "éé" {
		t.Fatalf("ClipBytes(multi, 5) = %q (%d bytes)", clipped, len(clipped))
	}
	bigSnap := TicketSnapshot(tickets.Ticket{Title: "Big", Body: multi})
	if len(bigSnap) > MaxPriorTicket || !utf8.ValidString(bigSnap) {
		t.Fatalf("TicketSnapshot(big) len=%d valid=%v", len(bigSnap), utf8.ValidString(bigSnap))
	}

	r := Record{ID: "KW-55", State: Planned, Ticket: tk, PriorPlan: "1. Edit main.go", PriorTicket: snap, Created: at(0)}
	if err := d.Put(r); err != nil {
		t.Fatal(err)
	}
	got, ok, err := d.Get("KW-55")
	if err != nil || !ok || got.PriorPlan != "1. Edit main.go" || got.PriorTicket != snap {
		t.Fatalf("Get() = %+v, %v, %v", got, ok, err)
	}
	r.PriorPlan, r.PriorTicket = "", ""
	if err := d.Put(r); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(d.Root, "kw-55.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "prior_plan") || strings.Contains(string(raw), "prior_ticket") {
		t.Fatalf("empty prior fields serialized in JSON:\n%s", raw)
	}
}

func TestPlanBaseSHAAndPlanTargetsRoundTripAndOmitEmpty(t *testing.T) {
	d := Dir{Root: t.TempDir()}
	sha := strings.Repeat("a", 40)
	blob := strings.Repeat("b", 40)
	targets := []task.PlanTarget{
		{Path: "internal/foo.go", BlobSHA: blob, Symbols: []string{"Foo"}, Why: "update"},
		{Path: "internal/new.go", Symbols: []string{"Bar"}, Why: "create"},
	}
	r := Record{
		ID:           "KW-56",
		State:        Planned,
		Ticket:       tickets.Ticket{Key: "KW-56", Title: "Targets"},
		Plan:         "1. Update foo.go",
		PlanBaseSHA:  sha,
		PlanTargets:  targets,
		PriorTargets: targets,
		Created:      at(0),
	}
	if err := d.Put(r); err != nil {
		t.Fatal(err)
	}
	got, ok, err := d.Get("KW-56")
	if err != nil || !ok || got.PlanBaseSHA != sha || !task.EqualPlanTargets(got.PlanTargets, targets) || !task.EqualPlanTargets(got.PriorTargets, targets) {
		t.Fatalf("Get() = %+v, %v, %v", got, ok, err)
	}
	r.PlanBaseSHA, r.PlanTargets, r.PriorTargets = "", nil, nil
	if err := d.Put(r); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(d.Root, "kw-56.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "plan_base_sha") || strings.Contains(string(raw), "plan_targets") || strings.Contains(string(raw), "prior_targets") {
		t.Fatalf("empty plan target fields serialized in JSON:\n%s", raw)
	}
}

func TestApprovalAndTeamsThreadHelpersRoundTrip(t *testing.T) {
	d := Dir{Root: t.TempDir()}
	var empty Record
	if empty.HasAsked() || empty.ApprovalStamp() != "" || empty.HasTeamsThread() {
		t.Fatalf("zero record helpers = HasAsked:%v Stamp:%q HasTeamsThread:%v", empty.HasAsked(), empty.ApprovalStamp(), empty.HasTeamsThread())
	}

	localOnly := Record{ID: "KW-57", AskedLocalAt: at(10), TeamsSent: 2, TeamsThreadFailed: true, Created: at(0)}
	if !localOnly.HasAsked() || localOnly.ApprovalStamp() != "local:"+at(10).UTC().Format(time.RFC3339Nano) || localOnly.HasTeamsThread() {
		t.Fatalf("localOnly helpers = HasAsked:%v Stamp:%q HasTeamsThread:%v", localOnly.HasAsked(), localOnly.ApprovalStamp(), localOnly.HasTeamsThread())
	}
	if err := d.Put(localOnly); err != nil {
		t.Fatal(err)
	}
	got, ok, err := d.Get("KW-57")
	if err != nil || !ok || !got.AskedLocalAt.Equal(at(10)) || !got.TeamsThreadFailed || got.TeamsThreadPosted {
		t.Fatalf("Get(localOnly) = %+v, %v, %v", got, ok, err)
	}

	withRemote := Record{ID: "KW-58", AskedAt: at(12), AskedLocalAt: at(10), TeamsSent: 3, TeamsThreadPosted: true, Created: at(0)}
	if !withRemote.HasAsked() || withRemote.ApprovalStamp() != at(12).UTC().Format(time.RFC3339Nano) || !withRemote.HasTeamsThread() {
		t.Fatalf("withRemote helpers = HasAsked:%v Stamp:%q HasTeamsThread:%v", withRemote.HasAsked(), withRemote.ApprovalStamp(), withRemote.HasTeamsThread())
	}
	unposted := Record{ID: "KW-59", TeamsSent: 2}
	if unposted.HasTeamsThread() {
		t.Fatal("record with TeamsSent > 0 without TeamsThreadPosted must report HasTeamsThread == false")
	}
	postedAndFailed := Record{ID: "KW-59b", TeamsSent: 2, TeamsThreadPosted: true, TeamsThreadFailed: true}
	if postedAndFailed.HasTeamsThread() {
		t.Fatal("record with TeamsThreadFailed == true must report HasTeamsThread == false")
	}

	minimal := Record{ID: "KW-60", Created: at(0)}
	if err := d.Put(minimal); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(d.Root, "kw-60.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"asked_local_at", "teams_thread_posted", "teams_thread_failed"} {
		if strings.Contains(string(raw), field) {
			t.Errorf("zero field %q serialized in JSON:\n%s", field, raw)
		}
	}
}

func TestUpsertRunMetadataFillAndSecondsClamping(t *testing.T) {
	var r Record
	issued := at(1)
	r.UpsertRun(Run{
		TaskID:        "KW-70",
		Issued:        issued,
		FinishedAt:    at(2),
		InProgress:    true,
		Outcome:       "running",
		AgentSeconds:  -5,
		CheckSeconds:  math.NaN(),
		ReviewSeconds: math.Inf(1),
	})
	if len(r.Runs) != 1 {
		t.Fatalf("len(Runs) = %d, want 1", len(r.Runs))
	}
	if got := r.Runs[0]; got.AgentSeconds != 0 || got.CheckSeconds != 0 || got.ReviewSeconds != 0 {
		t.Fatalf("non-finite/negative seconds not clamped: %+v", got)
	}

	// Update without Model.ID fills missing Label/Effort, plus Stage, Mode, and Why.
	r.UpsertRun(Run{
		TaskID:     "KW-70",
		Issued:     issued,
		FinishedAt: at(3),
		InProgress: false,
		Outcome:    "ready_for_pr",
		Model:      task.Model{Label: "Flash", Effort: "medium"},
		Stage:      "fix",
		Mode:       "fix round 1",
		Why:        "rule: bugfix",
	})
	got := r.Runs[0]
	if got.Model.Label != "Flash" || got.Model.Effort != "medium" || got.Stage != "fix" || got.Mode != "fix round 1" || got.Why != "rule: bugfix" {
		t.Fatalf("metadata update = %+v", got)
	}
}

func TestValidIDAndDirEdgeCases(t *testing.T) {
	for _, id := range []string{"KW-1", "repo_1.2"} {
		if !ValidID(id) {
			t.Errorf("ValidID(%q) = false, want true", id)
		}
	}
	for _, id := range []string{"", "../x", ".hidden", "bad name"} {
		if ValidID(id) {
			t.Errorf("ValidID(%q) = true, want false", id)
		}
	}

	// Missing root directory returns nil slice and nil error.
	missing := Dir{Root: filepath.Join(t.TempDir(), "does-not-exist")}
	if got, err := missing.List(); err != nil || got != nil {
		t.Fatalf("List(missing) = %+v, %v; want nil, nil", got, err)
	}

	// List ignores non-regular entries, dotfiles, and non-JSON files, and breaks Created ties by ID.
	d := Dir{Root: t.TempDir()}
	for _, id := range []string{"KW-B", "KW-A"} {
		if err := d.Put(Record{ID: id, Created: at(1)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(d.Root, "subdir.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d.Root, ".hidden.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d.Root, "notes.txt"), []byte("hi"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := d.List()
	if err != nil || len(got) != 2 || got[0].ID != "KW-A" || got[1].ID != "KW-B" {
		t.Fatalf("List() = %+v, %v; want [KW-A, KW-B], nil", got, err)
	}

	// Non-NotExist read error on Get and rename failure on Put when target path is a directory.
	if err := os.Mkdir(filepath.Join(d.Root, "kw-dir.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, _, err := d.Get("KW-DIR"); err == nil {
		t.Fatal("Get(directory) succeeded, want error")
	}
	if err := d.Put(Record{ID: "KW-DIR"}); err == nil {
		t.Fatal("Put(directory target) succeeded, want error")
	}

	// JSON marshal error (NaN float) fails Put cleanly.
	if err := d.Put(Record{ID: "KW-NAN", Total: Total{AgentSeconds: math.NaN()}}); err == nil {
		t.Fatal("Put(NaN) succeeded, want error")
	}

	// Regular file as Root fails MkdirAll in Put and ReadDir in List.
	fileRoot := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(fileRoot, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	badDir := Dir{Root: fileRoot}
	if err := badDir.Put(Record{ID: "KW-1"}); err == nil {
		t.Fatal("Put(file root) succeeded, want error")
	}
	if _, err := badDir.List(); err == nil {
		t.Fatal("List(file root) succeeded, want error")
	}
}
