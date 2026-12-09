package orchestrator

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/publisher/flow"
)

func TestTheOwnerPausesATaskBeforeItRuns(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for range 3 {
		e.tick(t)
	}
	e.want(t, store.Queued)
	said, err := e.o.Pause("KW-12")
	if err != nil || !strings.Contains(said, "was paused before it ran") {
		t.Fatalf("Pause() = %q, %v", said, err)
	}
	if pending, _ := e.q.Pending("KW-12"); pending {
		t.Fatal("the paused task is still in the queue")
	}
	// The next pass takes the queue's report: it waits for the owner, and
	// nothing counts against it.
	e.tick(t)
	r := e.want(t, store.Waiting)
	if r.Reason != "the owner cancelled it before it ran" || r.Failures != 0 || r.HandOff != "" {
		t.Fatalf("record = %+v", r)
	}
	// With no task in flight, there is nothing to pause.
	if _, err := e.o.Pause("KW-12"); err == nil || !strings.Contains(err.Error(), "no task queued or running") {
		t.Fatalf("Pause() of a record waiting = %v", err)
	}
	if _, err := e.o.Pause("KW-99"); err == nil {
		t.Fatal("Pause() of no record = nil")
	}
}

func TestTheOwnerPausesARunningTask(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for range 3 {
		e.tick(t)
	}
	// A worker runs it.
	it, claim, ok, err := e.q.Claim()
	if err != nil || !ok {
		t.Fatalf("Claim() = %v, %v", ok, err)
	}
	said, err := e.o.Pause("KW-12")
	if err != nil || !strings.Contains(said, "is pausing") {
		t.Fatalf("Pause() = %q, %v", said, err)
	}
	if last := e.record(t).History; !strings.Contains(last[len(last)-1].Why, "the owner paused its run") {
		t.Fatalf("history = %+v", last)
	}
	if cancelled, _ := e.q.Cancelled(claim); !cancelled {
		t.Fatal("the worker's claim isn't marked")
	}
	// The worker stops it and reports it so.
	if err := e.q.Finish(claim, queue.Done{TaskID: it.Task.ID, Outcome: task.Cancelled, Reason: "the owner cancelled it while it ran"}); err != nil {
		t.Fatal(err)
	}
	e.tick(t)
	if r := e.want(t, store.Waiting); r.Failures != 0 || !strings.Contains(r.Reason, "while it ran") {
		t.Fatalf("record = %+v", r)
	}
}

func TestAPausedFixRoundGoesToTheOwnerSoItIsntPlannedBack(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	toPublished(t, e)
	fix := task.Task{ID: "kodalitywasm-pr7-r2", Kind: task.KindResolve, PR: &task.PullRequest{Number: 7, Round: 2}}
	e.gh.plans = []flow.Plan{{Task: &fix}}
	e.tick(t)
	e.want(t, store.Fixing)
	if _, err := e.o.Pause("KW-12"); err != nil {
		t.Fatal(err)
	}
	// The queue's report, then the handoff, which a pass posts.
	e.tick(t)
	e.tick(t)
	r := e.want(t, store.Waiting)
	if len(e.gh.handOffs) != 1 || e.gh.handOffs[0] != "The owner paused fix round 2." || r.FixFailures != 0 {
		t.Fatalf("handoffs = %q, record = %+v; the pull request goes to the owner, saying why, so the round isn't planned back", e.gh.handOffs, r)
	}
}

func TestAPauseThatCantBeMadeSaysWhy(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for range 3 {
		e.tick(t)
	}
	// Its result came in before the pause did.
	e.work(t, task.ReadyForPR, "clean")
	if _, err := e.o.Pause("KW-12"); err == nil || !strings.Contains(err.Error(), "neither queued nor running") {
		t.Fatalf("Pause() of a finished task = %v", err)
	}
	if _, err := e.o.Pause("../x"); err == nil {
		t.Fatal("Pause() of a name no record has = nil")
	}
	// A queue that fails, fails the pause.
	e = newEnv(t)
	for range 3 {
		e.tick(t)
	}
	e.o.Queue = queue.Dir{Root: "/dev/null/queue"}
	if _, err := e.o.Pause("KW-12"); err == nil {
		t.Fatal("Pause() with the queue failing = nil")
	}
}

func TestCancelPrePRFromWaitingAndReAddLabel(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for range 3 {
		e.tick(t)
	}
	e.want(t, store.Queued)
	if _, err := e.o.Pause("KW-12"); err != nil {
		t.Fatal(err)
	}
	e.tick(t)
	e.want(t, store.Waiting)

	// Attach pending messages and retry state to verify pre-PR cancel clears them and calls ClearState.
	r := e.record(t)
	r.Notes = []string{"pending note"}
	r.NoteAttempts = 2
	r.HandOff = "stale handoff"
	r.PostAttempts = 1
	r.RetryAfter = e.o.Now().Add(time.Minute)
	r.KeepPlan = true
	if err := e.o.Table.Put(r); err != nil {
		t.Fatal(err)
	}
	var clearedTaskID string
	clearCalls := 0
	e.o.ClearState = func(rec store.Record) error {
		clearCalls++
		clearedTaskID = rec.Task.ID
		return nil
	}

	said, err := e.o.Cancel(ctx, "KW-12")
	if err != nil {
		t.Fatalf("Cancel(KW-12) = %v", err)
	}
	if !strings.Contains(said, "Cancelled KW-12") || !strings.Contains(said, "AGY") {
		t.Fatalf("Cancel(KW-12) message = %q", said)
	}
	if clearCalls != 1 || clearedTaskID != "KW-12" {
		t.Fatalf("ClearState calls=%d taskID=%q, want 1 and KW-12", clearCalls, clearedTaskID)
	}
	if !slices.Equal(e.src.unlabeled, []string{"KW-12"}) {
		t.Fatalf("unlabeled = %v, want [KW-12]", e.src.unlabeled)
	}
	r = e.want(t, store.Closed)
	if r.Reason != "cancelled by the owner" || len(r.Notes) != 0 || r.NoteAttempts != 0 || r.HandOff != "" || r.PostAttempts != 0 || !r.RetryAfter.IsZero() || r.KeepPlan || r.Plan != "" || r.SuppressRepickup {
		t.Fatalf("cancelled pre-PR record = %+v", r)
	}

	// Next poll without AGY keeps the record closed.
	e.tick(t)
	e.want(t, store.Closed)

	// Cancelling again returns a finished error.
	if _, err := e.o.Cancel(ctx, "KW-12"); err == nil {
		t.Fatal("Cancel(closed KW-12) = nil, want error")
	}

	// Re-adding AGY on a future poll cleanly re-picks up the ticket.
	e.src.tickets["KW-12"] = tickets.Ticket{
		Source: "jira", Key: "KW-12", Repo: "kodalitywasm",
		Title: "Add a dark theme (re-opened)", Labels: []string{"AGY"},
	}
	e.tick(t)
	r = e.want(t, store.Triaged)
	reopenedFound := false
	for _, ev := range r.History {
		if ev.From == store.Closed && ev.To == store.Found && ev.Why == "assigned to the owner and labeled AGY" {
			reopenedFound = true
			break
		}
	}
	if !reopenedFound || r.Attempts != 0 || r.Failures != 0 || r.Plan != "" || r.Task.ID != "" {
		t.Fatalf("reopened record = %+v", r)
	}
}

func TestCancelPrePRFromApprovalQueuedAndSchedule(t *testing.T) {
	t.Parallel()
	// Approval state -> Cancel removes label and closes cleanly.
	e := newEnv(t)
	e.o.NeedsApproval = func(store.Record) bool { return true }
	for range 3 {
		e.tick(t)
	}
	e.want(t, store.Approval)
	if _, err := e.o.Cancel(ctx, "KW-12"); err != nil {
		t.Fatalf("Cancel from Approval = %v", err)
	}
	e.want(t, store.Closed)
	if !slices.Equal(e.src.unlabeled, []string{"KW-12"}) {
		t.Fatalf("unlabeled = %v", e.src.unlabeled)
	}

	// Queued state removes pending task from queue and closes cleanly.
	e = newEnv(t)
	for range 3 {
		e.tick(t)
	}
	e.want(t, store.Queued)
	if pending, _ := e.q.Pending("KW-12"); !pending {
		t.Fatal("expected pending task before Cancel")
	}
	if _, err := e.o.Cancel(ctx, "KW-12"); err != nil {
		t.Fatalf("Cancel from Queued = %v", err)
	}
	if pending, _ := e.q.Pending("KW-12"); pending {
		t.Fatal("expected task to be removed from queue")
	}
	e.want(t, store.Closed)

	// Cooldown / missing queue item ignores os.ErrNotExist.
	e = newEnv(t)
	e.src.tickets["KW-12"] = tickets.Ticket{Source: "jira", Key: "KW-12", Repo: "kodalitywasm", Title: "t"}
	rec := store.Record{
		ID: "KW-12", State: store.Queued, Source: "jira",
		Ticket: e.src.tickets["KW-12"],
		Task:   task.Task{ID: "KW-12", Kind: task.KindNew, Repo: "kodalitywasm"},
	}
	if err := e.o.Table.Put(rec); err != nil {
		t.Fatal(err)
	}
	if _, err := e.o.Cancel(ctx, "KW-12"); err != nil {
		t.Fatalf("Cancel(Queued missing queue item) = %v", err)
	}
	e.want(t, store.Closed)

	// Schedule record closes without requiring Sources.
	e = newEnv(t)
	e.o.Sources = nil
	sched := store.Record{
		ID: "sched-nightly-1", State: store.Queued, Source: "schedule:nightly",
		Ticket: tickets.Ticket{Source: "schedule", Key: "sched-nightly-1", Repo: "kodalitywasm", Title: "Nightly"},
		Task:   task.Task{ID: "sched-nightly-1", Kind: task.KindNew, Repo: "kodalitywasm"},
	}
	if err := e.o.Table.Put(sched); err != nil {
		t.Fatal(err)
	}
	if _, err := e.o.Cancel(ctx, "sched-nightly-1"); err != nil {
		t.Fatalf("Cancel(schedule) = %v", err)
	}
	got, _, err := e.o.Table.Get("sched-nightly-1")
	if err != nil || got.State != store.Closed {
		t.Fatalf("schedule after Cancel = %+v, %v", got, err)
	}
}

func TestCancelPrePRUnlabelFailurePreservesState(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for range 3 {
		e.tick(t)
	}
	e.want(t, store.Queued)
	e.src.unlabelErr = errors.New("jira unavailable")
	if _, err := e.o.Cancel(ctx, "KW-12"); err == nil || !strings.Contains(err.Error(), "jira unavailable") {
		t.Fatalf("Cancel with failing Unlabel = %v", err)
	}
	e.want(t, store.Queued)
	if pending, _ := e.q.Pending("KW-12"); !pending {
		t.Fatal("queue task was cancelled despite Unlabel failure")
	}

	e.src.unlabelErr = nil
	e.o.Sources = nil
	if _, err := e.o.Cancel(ctx, "KW-12"); err == nil {
		t.Fatal("Cancel without Sources = nil, want error")
	}
	e.want(t, store.Queued)
}

func TestCancelPrePRMultiRepoWithRepoLabels(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.o.NeedsApproval = func(store.Record) bool { return true }
	e.src.tickets["KW-12"] = tickets.Ticket{
		Source: "jira", Key: "KW-12", Repo: "kodalitywasm",
		Repos:  []string{"kodalitywasm", "docs"},
		Labels: []string{"AGY", "repo:kodalitywasm", "repo:docs"},
		Title:  "Multi-repo work",
	}
	for range 3 {
		e.tick(t)
	}

	primary, _, _ := e.o.Table.Get("KW-12")
	childID := RecordIDForRepo(e.src.tickets["KW-12"], "docs")
	child, _, _ := e.o.Table.Get(childID)
	if primary.State != store.Approval || child.State != store.Approval {
		t.Fatalf("primary=%s child=%s, want both approval", primary.State, child.State)
	}

	// Cancelling primary while sibling is active strips only repo:kodalitywasm.
	said, err := e.o.Cancel(ctx, "KW-12")
	if err != nil {
		t.Fatalf("Cancel(primary) = %v", err)
	}
	if !strings.Contains(said, "repo:kodalitywasm") || len(e.src.unlabeled) != 0 {
		t.Fatalf("said=%q unlabeled=%v", said, e.src.unlabeled)
	}
	primary, _, _ = e.o.Table.Get("KW-12")
	child, _, _ = e.o.Table.Get(childID)
	if primary.State != store.Closed || primary.SuppressRepickup || child.State != store.Approval {
		t.Fatalf("after primary cancel: primary=%+v child=%s", primary, child.State)
	}

	// Polling again keeps primary closed (even though ticket still matches for child).
	e.tick(t)
	primary, _, _ = e.o.Table.Get("KW-12")
	child, _, _ = e.o.Table.Get(childID)
	if primary.State != store.Closed || child.State != store.Approval {
		t.Fatalf("after tick: primary=%s child=%s", primary.State, child.State)
	}

	// Cancelling the last active sibling strips AGY.
	if _, err := e.o.Cancel(ctx, childID); err != nil {
		t.Fatalf("Cancel(child) = %v", err)
	}
	if !slices.Equal(e.src.unlabeled, []string{"KW-12"}) {
		t.Fatalf("unlabeled after final sibling cancel = %v", e.src.unlabeled)
	}
	child, _, _ = e.o.Table.Get(childID)
	if child.State != store.Closed {
		t.Fatalf("child after cancel = %s, want closed", child.State)
	}

	// Re-adding only AGY + repo:docs reopens childID cleanly without hijacking primary KW-12.
	e.src.tickets["KW-12"] = tickets.Ticket{
		Source: "jira", Key: "KW-12", Repo: "docs",
		Repos:  []string{"docs"},
		Labels: []string{"AGY", "repo:docs"},
		Title:  "Multi-repo work",
	}
	e.tick(t)
	primary, _, _ = e.o.Table.Get("KW-12")
	child, _, _ = e.o.Table.Get(childID)
	if primary.State != store.Closed || child.State != store.Triaged {
		t.Fatalf("after re-adding repo:docs: primary=%s child=%s", primary.State, child.State)
	}

	// Cancelling child again and re-adding both repos reopens primary and child together.
	if _, err := e.o.Cancel(ctx, childID); err != nil {
		t.Fatalf("Cancel(child 2) = %v", err)
	}
	e.src.tickets["KW-12"] = tickets.Ticket{
		Source: "jira", Key: "KW-12", Repo: "kodalitywasm",
		Repos:  []string{"kodalitywasm", "docs"},
		Labels: []string{"AGY", "repo:kodalitywasm", "repo:docs"},
		Title:  "Multi-repo work",
	}
	if err := e.o.intake(ctx, []tickets.Source{e.src}); err != nil {
		t.Fatal(err)
	}
	primary, _, _ = e.o.Table.Get("KW-12")
	child, _, _ = e.o.Table.Get(childID)
	if primary.State != store.Found || child.State != store.Found {
		t.Fatalf("after re-adding both repos: primary=%s child=%s", primary.State, child.State)
	}
}

func TestCancelPrePRMultiRepoWithoutRepoLabelsSuppressesRepickup(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.o.NeedsApproval = func(store.Record) bool { return true }
	e.src.tickets["KW-12"] = tickets.Ticket{
		Source: "jira", Key: "KW-12", Repo: "kodalitywasm",
		Repos:  []string{"kodalitywasm", "docs"},
		Labels: []string{"AGY"},
		Title:  "Component-routed multi-repo",
	}
	for range 3 {
		e.tick(t)
	}

	childID := RecordIDForRepo(e.src.tickets["KW-12"], "docs")
	said, err := e.o.Cancel(ctx, "KW-12")
	if err != nil {
		t.Fatalf("Cancel(KW-12) = %v", err)
	}
	if !strings.Contains(said, "active sibling") {
		t.Fatalf("said = %q", said)
	}
	primary, _, _ := e.o.Table.Get("KW-12")
	child, _, _ := e.o.Table.Get(childID)
	if primary.State != store.Closed || !primary.SuppressRepickup || len(e.src.unlabeled) != 0 || child.State != store.Approval {
		t.Fatalf("primary = %+v, child = %s, unlabeled = %v", primary, child.State, e.src.unlabeled)
	}

	// Subsequent poll still sees KW-12 for sibling; SuppressRepickup blocks re-pickup.
	e.tick(t)
	primary, _, _ = e.o.Table.Get("KW-12")
	if primary.State != store.Closed || !primary.SuppressRepickup {
		t.Fatalf("primary after tick with AGY = %+v", primary)
	}

	// Failing Find does not clear SuppressRepickup.
	e.src.findErr = errors.New("temporary jira outage")
	_ = e.o.intake(ctx, []tickets.Source{e.src})
	primary, _, _ = e.o.Table.Get("KW-12")
	if !primary.SuppressRepickup {
		t.Fatal("SuppressRepickup cleared during unhealthy Find")
	}

	// Healthy Find where ticket is absent clears SuppressRepickup.
	e.src.findErr = nil
	delete(e.src.tickets, "KW-12")
	if err := e.o.intake(ctx, []tickets.Source{e.src}); err != nil {
		t.Fatal(err)
	}
	primary, _, _ = e.o.Table.Get("KW-12")
	if primary.SuppressRepickup || primary.State != store.Closed {
		t.Fatalf("after healthy Find omission: primary = %+v", primary)
	}

	// Re-adding ticket now reopens primary cleanly (including when relabeled to another repo with no child record).
	e.o.Label = ""
	e.src.tickets["KW-12"] = tickets.Ticket{
		Source: "jira", Key: "KW-12", Repo: "infra",
		Repos:  []string{"infra"},
		Labels: []string{"AGY"},
		Title:  "Component-routed multi-repo",
	}
	if err := e.o.intake(ctx, []tickets.Source{e.src}); err != nil {
		t.Fatal(err)
	}
	primary, _, _ = e.o.Table.Get("KW-12")
	if primary.State != store.Found || primary.SuppressRepickup || primary.Ticket.Repo != "infra" {
		t.Fatalf("after re-add: primary = %+v", primary)
	}
}

func TestCancelPrePRErrorPathsAndExplicitRepoRepickup(t *testing.T) {
	t.Parallel()
	// Source builder error + missing source surfaces both errors.
	e := newEnv(t)
	for range 3 {
		e.tick(t)
	}
	e.o.Sources = func(context.Context) ([]tickets.Source, error) {
		return nil, errors.New("config unreadable")
	}
	if _, err := e.o.Cancel(ctx, "KW-12"); err == nil || !strings.Contains(err.Error(), "config unreadable") {
		t.Fatalf("Cancel with source build error = %v", err)
	}

	// Queued task queue cancellation error aborts pre-PR Cancel before closing.
	e.o.Sources = func(context.Context) ([]tickets.Source, error) { return []tickets.Source{e.src}, nil }
	e.o.Queue = queue.Dir{Root: "/dev/null/queue"}
	if _, err := e.o.Cancel(ctx, "KW-12"); err == nil {
		t.Fatal("Cancel with failing Queue.Cancel = nil, want error")
	}

	// UnlabelRepo error with an active sibling leaves record state untouched.
	e = newEnv(t)
	e.o.NeedsApproval = func(store.Record) bool { return true }
	e.src.tickets["KW-12"] = tickets.Ticket{
		Source: "jira", Key: "KW-12", Repo: "kodalitywasm",
		Repos:  []string{"kodalitywasm", "docs"},
		Labels: []string{"AGY", "repo:kodalitywasm", "repo:docs"},
		Title:  "Sibling error test",
	}
	for range 3 {
		e.tick(t)
	}
	e.src.unlabelRepoErr = errors.New("repo unlabel denied")
	if _, err := e.o.Cancel(ctx, "KW-12"); err == nil || !strings.Contains(err.Error(), "repo unlabel denied") {
		t.Fatalf("Cancel with failing UnlabelRepo = %v", err)
	}
	e.src.unlabelRepoErr = nil

	// hasRepoRecord respects SuppressRepickup on closed child until repo:<repo> returns.
	childID := RecordIDForRepo(e.src.tickets["KW-12"], "docs")
	e.src.tickets["KW-12"] = tickets.Ticket{
		Source: "jira", Key: "KW-12", Repo: "kodalitywasm",
		Repos:  []string{"kodalitywasm", "docs"},
		Labels: []string{"AGY"},
		Title:  "Sibling error test",
	}
	if _, err := e.o.Cancel(ctx, childID); err != nil {
		t.Fatalf("Cancel(child) = %v", err)
	}
	tkNoLabel := e.src.tickets["KW-12"]
	if !e.o.hasRepoRecord(tkNoLabel, "docs") {
		t.Fatal("hasRepoRecord = false while SuppressRepickup holds without repo label")
	}
	tkWithLabel := tkNoLabel
	tkWithLabel.Labels = []string{"AGY", "repo:docs"}
	if e.o.hasRepoRecord(tkWithLabel, "docs") {
		t.Fatal("hasRepoRecord = true after repo:docs was re-added")
	}
	// TriggerLabel default falls back to AGY when Label is empty.
	e.o.Label = ""
	if got := e.o.triggerLabel(); got != "AGY" {
		t.Fatalf("triggerLabel() = %q, want AGY", got)
	}
}

func TestIntakeSkipsClosedWithPendingNotesUntilNotesDrain(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	closed := store.Record{
		ID: "KW-12", State: store.Closed, Source: "jira",
		Ticket: e.src.tickets["KW-12"],
		Notes:  []string{"closing note"},
	}
	if err := e.o.Table.Put(closed); err != nil {
		t.Fatal(err)
	}
	if err := e.o.intake(ctx, []tickets.Source{e.src}); err != nil {
		t.Fatal(err)
	}
	got, _, _ := e.o.Table.Get("KW-12")
	if got.State != store.Closed {
		t.Fatalf("reopened record with pending notes: %+v", got)
	}
	closed.Notes = nil
	if err := e.o.Table.Put(closed); err != nil {
		t.Fatal(err)
	}
	if err := e.o.intake(ctx, []tickets.Source{e.src}); err != nil {
		t.Fatal(err)
	}
	got, _, _ = e.o.Table.Get("KW-12")
	if got.State != store.Found {
		t.Fatalf("closed record with empty notes did not reopen: %+v", got)
	}
}

type faultTable struct {
	Table
	onGet     func(string) error
	onPut     func(store.Record) error
	putErr    error
	listErr   error
	listCalls int
}

func (f *faultTable) Get(id string) (store.Record, bool, error) {
	if f.onGet != nil {
		if err := f.onGet(id); err != nil {
			return store.Record{}, false, err
		}
	}
	return f.Table.Get(id)
}

func (f *faultTable) Put(r store.Record) error {
	if f.onPut != nil {
		if err := f.onPut(r); err != nil {
			return err
		}
	}
	if f.putErr != nil {
		return f.putErr
	}
	return f.Table.Put(r)
}

func (f *faultTable) List() ([]store.Record, error) {
	f.listCalls++
	if f.listErr != nil {
		return nil, f.listErr
	}
	return f.Table.List()
}

func TestCancelPrePRTableErrorsAndEdgeCases(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	_ = e.o.Table.Put(store.Record{ID: "OTHER-1", State: store.Found, Source: "jira", Ticket: tickets.Ticket{Source: "jira", Key: "OTHER-1", Repo: "docs"}})
	_ = e.o.Table.Put(store.Record{ID: "KW-12", State: store.Waiting, Source: "jira", Ticket: e.src.tickets["KW-12"]})
	if _, err := e.o.Cancel(ctx, "KW-12"); err != nil {
		t.Fatalf("Cancel(KW-12) with unrelated OTHER-1 = %v", err)
	}
	if !slices.Equal(e.src.unlabeled, []string{"KW-12"}) {
		t.Fatalf("unlabeled = %v, want [KW-12]", e.src.unlabeled)
	}

	_ = e.o.Table.Put(store.Record{ID: "KW-90", State: store.Dropped, Source: "jira", PR: 7, Ticket: tickets.Ticket{Source: "jira", Key: "KW-90", Repo: "docs"}})
	if _, err := e.o.Drop(ctx, "KW-90"); err == nil || !strings.Contains(err.Error(), "already dropped") {
		t.Fatalf("Drop(Dropped) = %v", err)
	}
	if _, err := e.o.Cancel(ctx, "KW-90"); err == nil || !strings.Contains(err.Error(), "already dropped") {
		t.Fatalf("Cancel(Dropped) = %v", err)
	}

	_ = e.o.Table.Put(store.Record{ID: "KW-12", State: store.Closed, Source: "jira", SuppressRepickup: true, Ticket: tickets.Ticket{Source: "jira", Key: "KW-12", Repo: "kodalitywasm"}})
	e.src.tickets["KW-12"] = tickets.Ticket{Source: "jira", Key: "KW-12", Repo: "kodalitywasm", Repos: []string{"kodalitywasm"}, Labels: []string{"AGY", "repo:kodalitywasm"}, Title: "Explicit reopen"}
	if err := e.o.intake(ctx, []tickets.Source{e.src}); err != nil {
		t.Fatalf("intake explicit repo reopen = %v", err)
	}
	got, _, _ := e.o.Table.Get("KW-12")
	if got.State != store.Found || got.SuppressRepickup {
		t.Fatalf("explicit repo label did not reopen suppressed primary: %+v", got)
	}

	ft := &faultTable{Table: e.o.Table}
	e.o.Table = ft
	_ = ft.Table.Put(store.Record{ID: "KW-12", State: store.Waiting, Source: "jira", Ticket: e.src.tickets["KW-12"]})
	ft.listErr = errors.New("list failed")
	if _, err := e.o.Cancel(ctx, "KW-12"); err == nil || !strings.Contains(err.Error(), "list failed") {
		t.Fatalf("Cancel with Table.List error = %v", err)
	}
	if err := e.o.clearSuppressedMissing("jira", map[string]bool{}); err == nil {
		t.Fatal("clearSuppressedMissing with Table.List error = nil")
	}
	ft.listErr = nil

	ft.putErr = errors.New("put failed")
	if _, err := e.o.Cancel(ctx, "KW-12"); err == nil || !strings.Contains(err.Error(), "put failed") {
		t.Fatalf("Cancel with Table.Put error = %v", err)
	}
	e.src.tickets["KW-12"] = tickets.Ticket{Source: "jira", Key: "KW-12", Repo: "kodalitywasm", Repos: []string{"kodalitywasm"}, Labels: []string{"AGY"}, Title: "Put error"}
	_ = ft.Table.Put(store.Record{ID: "KW-12", State: store.Closed, Source: "jira", Ticket: e.src.tickets["KW-12"]})
	if err := e.o.intake(ctx, []tickets.Source{e.src}); err == nil {
		t.Fatal("intake reopenPrimary with Table.Put error = nil")
	}
	_ = ft.Table.Put(store.Record{ID: "KW-12", State: store.Closed, Source: "jira", SuppressRepickup: true, Ticket: e.src.tickets["KW-12"]})
	delete(e.src.tickets, "KW-12")
	if err := e.o.intake(ctx, []tickets.Source{e.src}); err == nil {
		t.Fatal("clearSuppressedMissing with Table.Put error = nil")
	}
	ft.putErr = nil

	e.src.tickets["KW-12"] = tickets.Ticket{Source: "jira", Key: "KW-12", Repo: "kodalitywasm", Repos: []string{"kodalitywasm", "docs"}, Labels: []string{"AGY"}, Title: "Child get fail"}
	childDocsID := RecordIDForRepo(e.src.tickets["KW-12"], "docs")
	ft.onGet = func(id string) error {
		if id == childDocsID {
			return errors.New("get child failed")
		}
		return nil
	}
	_ = ft.Table.Put(store.Record{ID: "KW-12", State: store.Triaged, Source: "jira", Ticket: e.src.tickets["KW-12"]})
	if err := e.o.intake(ctx, []tickets.Source{e.src}); err == nil {
		t.Fatal("intakeExistingRepos Get error = nil")
	}
	_ = ft.Table.Put(store.Record{ID: "KW-12", State: store.Closed, Source: "jira", Ticket: e.src.tickets["KW-12"]})
	if err := e.o.intake(ctx, []tickets.Source{e.src}); err == nil {
		t.Fatal("intakeExistingRepos spawnRepoRecord error = nil")
	}

	// Child-record lookup error in pickReopenPrimaryRepo propagates and keeps primary closed (F2).
	e.src.tickets["KW-12"] = tickets.Ticket{Source: "jira", Key: "KW-12", Repo: "docs", Repos: []string{"docs"}, Labels: []string{"AGY"}, Title: "Child lookup fail"}
	_ = ft.Table.Put(store.Record{ID: "KW-12", State: store.Closed, Source: "jira", Ticket: tickets.Ticket{Source: "jira", Key: "KW-12", Repo: "docs"}})
	if err := e.o.intake(ctx, []tickets.Source{e.src}); err == nil || !strings.Contains(err.Error(), "get child failed") {
		t.Fatalf("intake with child Get error = %v", err)
	}
	got, _, _ = ft.Table.Get("KW-12")
	if got.State != store.Closed {
		t.Fatalf("primary reopened despite child Get error: %+v", got)
	}
}

func TestCancelPrePRComponentRoutingSuppressionAndPrunedReset(t *testing.T) {
	t.Parallel()
	// F1: Removing repo:<cancelled> when Jira components still route to the cancelled repo sets SuppressRepickup.
	e := newEnv(t)
	e.o.NeedsApproval = func(store.Record) bool { return true }
	e.src.tickets["KW-12"] = tickets.Ticket{
		Source: "jira", Key: "KW-12", Repo: "docs",
		Repos:      []string{"docs", "kodalitywasm"},
		Components: []string{"docs", "kodalitywasm"},
		Labels:     []string{"AGY", "repo:kodalitywasm"},
		Title:      "Component routed after repo label removal",
	}
	for range 3 {
		e.tick(t)
	}
	childKW := RecordIDForRepo(e.src.tickets["KW-12"], "kodalitywasm")
	said, err := e.o.Cancel(ctx, childKW)
	if err != nil {
		t.Fatalf("Cancel(childKW) = %v", err)
	}
	if !strings.Contains(said, "active sibling") {
		t.Fatalf("said = %q, want active sibling suppression notice", said)
	}
	child, _, _ := e.o.Table.Get(childKW)
	if child.State != store.Closed || !child.SuppressRepickup {
		t.Fatalf("child after component-fallback cancel = %+v", child)
	}
	// Next poll sees KW-12 routing to [docs, kodalitywasm] via components; child must stay Closed and not respawn.
	e.tick(t)
	child, _, _ = e.o.Table.Get(childKW)
	primary, _, _ := e.o.Table.Get("KW-12")
	if child.State != store.Closed || primary.State != store.Approval {
		t.Fatalf("after tick: child=%s primary=%s", child.State, primary.State)
	}

	// Remaining repo: label for a different repo stays routable and does not suppress unnecessarily.
	e.src.tickets["KW-13"] = tickets.Ticket{
		Source: "jira", Key: "KW-13", Repo: "kodalitywasm",
		Repos:      []string{"kodalitywasm", "docs"},
		Components: []string{"docs"},
		Labels:     []string{"AGY", "repo:kodalitywasm", "repo:docs"},
		Title:      "Other repo label stays routable",
	}
	for range 3 {
		e.tick(t)
	}
	child13Docs := RecordIDForRepo(e.src.tickets["KW-13"], "docs")
	said, err = e.o.Cancel(ctx, "KW-13")
	if err != nil || !strings.Contains(said, "removed repo:kodalitywasm") {
		t.Fatalf("Cancel(KW-13) = %q, %v", said, err)
	}
	p13, _, _ := e.o.Table.Get("KW-13")
	c13Docs, _, _ := e.o.Table.Get(child13Docs)
	if p13.State != store.Closed || p13.SuppressRepickup || c13Docs.State != store.Approval {
		t.Fatalf("KW-13=%+v childDocs=%s", p13, c13Docs.State)
	}

	// src.Get error after UnlabelRepo fails closed with SuppressRepickup = true without aborting Cancel.
	e.src.getErr = errors.New("temporary get error")
	_ = e.o.Table.Put(store.Record{ID: "KW-14", State: store.Waiting, Source: "jira", Ticket: tickets.Ticket{Source: "jira", Key: "KW-14", Repo: "kodalitywasm"}})
	_ = e.o.Table.Put(store.Record{ID: "KW-14-docs", State: store.Approval, Source: "jira", Ticket: tickets.Ticket{Source: "jira", Key: "KW-14", Repo: "docs"}})
	e.src.tickets["KW-14"] = tickets.Ticket{Source: "jira", Key: "KW-14", Repo: "kodalitywasm", Labels: []string{"AGY", "repo:kodalitywasm"}}
	if _, err := e.o.Cancel(ctx, "KW-14"); err != nil {
		t.Fatalf("Cancel with post-unlabel Get error = %v", err)
	}
	p14, _, _ := e.o.Table.Get("KW-14")
	if !p14.SuppressRepickup || p14.State != store.Closed {
		t.Fatalf("KW-14 after post-unlabel Get error = %+v", p14)
	}
	e.src.getErr = nil

	// F4: resetRecordForFound clears Pruned when a pruned closed record reopens.
	_ = e.o.Table.Put(store.Record{ID: "KW-15", State: store.Closed, Source: "jira", Pruned: true, Ticket: tickets.Ticket{Source: "jira", Key: "KW-15", Repo: "kodalitywasm"}})
	e.src.tickets["KW-15"] = tickets.Ticket{Source: "jira", Key: "KW-15", Repo: "kodalitywasm", Repos: []string{"kodalitywasm"}, Labels: []string{"AGY"}, Title: "Reopen pruned"}
	if err := e.o.intake(ctx, []tickets.Source{e.src}); err != nil {
		t.Fatalf("intake pruned closed = %v", err)
	}
	p15, _, _ := e.o.Table.Get("KW-15")
	if p15.State != store.Found || p15.Pruned {
		t.Fatalf("KW-15 after reopen = %+v", p15)
	}

	// ticketRoutesToRepo direct checks for empty repo, single Repo without Repos, and unrouted fallback.
	if !ticketRoutesToRepo(tickets.Ticket{Labels: []string{"AGY"}}, "") {
		t.Fatal("ticketRoutesToRepo unrouted empty repo = false")
	}
	if !ticketRoutesToRepo(tickets.Ticket{Repo: "docs"}, "docs") || ticketRoutesToRepo(tickets.Ticket{Repo: "docs"}, "web") {
		t.Fatal("ticketRoutesToRepo single Repo mismatch")
	}
	if !ticketRoutesToRepo(tickets.Ticket{Labels: []string{"AGY"}}, "docs") || ticketRoutesToRepo(tickets.Ticket{Labels: []string{"AGY", "repo:other"}}, "docs") {
		t.Fatal("ticketRoutesToRepo unrouted fallback mismatch")
	}
	if !ticketRoutesToRepo(tickets.Ticket{Repos: []string{"docs"}, Components: []string{"kodalitywasm", "docs"}, Labels: []string{"AGY", "repo:docs"}}, "kodalitywasm") {
		t.Fatal("ticketRoutesToRepo component fallback = false, want true")
	}
}

type faultQueue struct {
	Queue
	pendingErr  error
	finishedErr error
	cancelErr   error
}

func (f *faultQueue) Pending(id string) (bool, error) {
	if f.pendingErr != nil {
		return false, f.pendingErr
	}
	return f.Queue.Pending(id)
}

func (f *faultQueue) Finished(id string) (bool, error) {
	if f.finishedErr != nil {
		return false, f.finishedErr
	}
	return f.Queue.Finished(id)
}

func (f *faultQueue) Cancel(id string) (queue.CancelOutcome, error) {
	if f.cancelErr != nil {
		return queue.NotQueued, f.cancelErr
	}
	return f.Queue.Cancel(id)
}

func TestCancelPrePRBlocksReopenUntilCancelledClaimAckedAndClearsState(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	var clearCalls int
	var clearErr error
	e.o.ClearState = func(store.Record) error {
		clearCalls++
		return clearErr
	}
	for range 3 {
		e.tick(t)
	}
	e.want(t, store.Queued)

	// Worker claims attempt 1, then owner cancels KW-12 while the claim is still running.
	it, claim1, ok, err := e.q.Claim()
	if err != nil || !ok {
		t.Fatalf("Claim() = %v, %v", ok, err)
	}
	if _, err := e.o.Cancel(ctx, "KW-12"); err != nil {
		t.Fatalf("Cancel(claimed) = %v", err)
	}
	if clearCalls != 0 {
		t.Fatalf("ClearState ran while claimed task was still draining: calls=%d", clearCalls)
	}
	rec := e.want(t, store.Closed)
	if !rec.CancelPending {
		t.Fatal("CancelPending = false after cancelling a claimed task")
	}

	// Owner immediately re-adds AGY while claim1 is still running; tick must keep KW-12 closed.
	e.src.tickets["KW-12"] = tickets.Ticket{
		Source: "jira", Key: "KW-12", Repo: "kodalitywasm",
		Labels: []string{"AGY"}, Title: "Reopened quickly",
	}
	e.tick(t)
	rec = e.want(t, store.Closed)
	if !rec.CancelPending || clearCalls != 0 {
		t.Fatalf("CancelPending=%v clearCalls=%d while claim1 was still claimed", rec.CancelPending, clearCalls)
	}

	// Worker finishes claim1 (with Cancelled); if ClearState fails, CancelPending stays set
	// so intake still refuses to reopen on the following tick until ClearState succeeds.
	clearErr = errors.New("disk busy")
	if err := e.q.Finish(claim1, queue.Done{TaskID: it.Task.ID, Outcome: task.Cancelled, Reason: "stopped"}); err != nil {
		t.Fatal(err)
	}
	if err := e.o.Tick(ctx); err == nil || !strings.Contains(err.Error(), "disk busy") {
		t.Fatalf("Tick with ClearState error = %v, want disk busy", err)
	}
	rec = e.want(t, store.Closed)
	if !rec.CancelPending || clearCalls != 1 {
		t.Fatalf("after failed ClearState: CancelPending=%v clearCalls=%d", rec.CancelPending, clearCalls)
	}

	// Next tick with ClearState recovered runs ClearState, clears CancelPending, and stays Closed for that tick
	// because intake ran before cancelSettledTask cleared CancelPending.
	clearErr = nil
	e.tick(t)
	rec = e.want(t, store.Closed)
	if rec.CancelPending || clearCalls != 2 {
		t.Fatalf("after settled ClearState: CancelPending=%v clearCalls=%d", rec.CancelPending, clearCalls)
	}

	// Next tick reopens cleanly and reaches a fresh Queued attempt without stale report interference.
	for range 3 {
		e.tick(t)
	}
	rec = e.want(t, store.Queued)
	if finished, _ := e.q.Finished("KW-12"); finished {
		t.Fatal("stale finished report still in done/ for reopened attempt")
	}
	if pending, _ := e.q.Pending("KW-12"); !pending {
		t.Fatal("reopened attempt was not pushed to queue")
	}
	if rec.Task.ID != "KW-12" {
		t.Fatalf("reopened Task.ID = %q, want KW-12", rec.Task.ID)
	}

	// Cancelling a pending task (Cancelled report sits in done/) also waits for Ack and ClearState before reopen.
	e = newEnv(t)
	clearCalls = 0
	e.o.ClearState = func(store.Record) error {
		clearCalls++
		return nil
	}
	for range 3 {
		e.tick(t)
	}
	if _, err := e.o.Cancel(ctx, "KW-12"); err != nil {
		t.Fatalf("Cancel(pending) = %v", err)
	}
	if clearCalls != 0 {
		t.Fatalf("ClearState called before cancelled pending report acked: %d", clearCalls)
	}
	e.src.tickets["KW-12"] = tickets.Ticket{
		Source: "jira", Key: "KW-12", Repo: "kodalitywasm",
		Labels: []string{"AGY"}, Title: "Readded before collect",
	}
	e.tick(t)
	if got := e.want(t, store.Closed); got.CancelPending || clearCalls != 1 {
		t.Fatalf("after collect acked cancelled pending report: CancelPending=%v clearCalls=%d", got.CancelPending, clearCalls)
	}
	e.tick(t)
	e.want(t, store.Triaged)

	// Child record cancelled while claimed also stays closed in spawnRepoRecord until acked.
	e = newEnv(t)
	e.src.tickets["KW-20"] = tickets.Ticket{
		Source: "jira", Key: "KW-20", Repo: "kodalitywasm",
		Repos:  []string{"kodalitywasm", "docs"},
		Labels: []string{"AGY", "repo:kodalitywasm", "repo:docs"},
		Title:  "Multi-repo claimed child",
	}
	for range 3 {
		e.tick(t)
	}
	childID := RecordIDForRepo(e.src.tickets["KW-20"], "docs")
	it, claimChild, ok, err := e.q.Claim()
	for ok && err == nil && !strings.EqualFold(it.Task.ID, childID) {
		it, claimChild, ok, err = e.q.Claim()
	}
	if !ok || err != nil {
		t.Fatalf("failed to claim %s: ok=%v err=%v", childID, ok, err)
	}
	if _, err := e.o.Cancel(ctx, childID); err != nil {
		t.Fatalf("Cancel(claimed child) = %v", err)
	}
	e.src.tickets["KW-20"] = tickets.Ticket{
		Source: "jira", Key: "KW-20", Repo: "kodalitywasm",
		Repos:  []string{"kodalitywasm", "docs"},
		Labels: []string{"AGY", "repo:kodalitywasm", "repo:docs"},
		Title:  "Multi-repo claimed child",
	}
	e.tick(t)
	cRec, ok, err := e.o.Table.Get(childID)
	if err != nil || !ok || cRec.State != store.Closed || !cRec.CancelPending {
		t.Fatalf("child reopened while claim still active: rec=%+v ok=%v err=%v", cRec, ok, err)
	}
	if err := e.q.Finish(claimChild, queue.Done{TaskID: childID, Outcome: task.Cancelled, Reason: "stopped"}); err != nil {
		t.Fatal(err)
	}
	e.tick(t)
	cRec, ok, err = e.o.Table.Get(childID)
	if err != nil || !ok || cRec.State != store.Closed || cRec.CancelPending {
		t.Fatalf("child state after ack: rec=%+v ok=%v err=%v", cRec, ok, err)
	}
	e.tick(t)
	cRec, ok, err = e.o.Table.Get(childID)
	if err != nil || !ok {
		t.Fatalf("Table.Get(%s) after ack = (%+v, %v, %v), want record", childID, cRec, ok, err)
	}
	if cRec.State != store.Triaged {
		t.Fatalf("child state after ack = %s, want %s: %+v", cRec.State, store.Triaged, cRec)
	}
}

func TestDropPrePRCancelledQueueEdgeCasesAndErrors(t *testing.T) {
	t.Parallel()
	// o.Queue == nil respects CancelPending on Closed records.
	e := newEnv(t)
	e.o.Queue = nil
	_ = e.o.Table.Put(store.Record{ID: "KW-12", State: store.Closed, Source: "jira", CancelPending: true, Ticket: tickets.Ticket{Source: "jira", Key: "KW-12", Repo: "kodalitywasm"}})
	if err := e.o.intake(ctx, []tickets.Source{e.src}); err != nil {
		t.Fatal(err)
	}
	if got := e.want(t, store.Closed); !got.CancelPending {
		t.Fatalf("CancelPending cleared without Queue: %+v", got)
	}
	rec := e.want(t, store.Closed)
	if err := e.o.cancelSettledTask(&rec, true); err != nil || rec.CancelPending {
		t.Fatalf("cancelSettledTask(nil queue) = (%v, CancelPending=%v)", err, rec.CancelPending)
	}

	// Queue errors during reopen/cancelSettledTask/dropPrePR propagate cleanly.
	e = newEnv(t)
	fq := &faultQueue{Queue: e.q}
	e.o.Queue = fq
	_ = e.o.Table.Put(store.Record{ID: "KW-12", State: store.Closed, Source: "jira", CancelPending: true, Ticket: tickets.Ticket{Source: "jira", Key: "KW-12", Repo: "kodalitywasm"}})
	fq.pendingErr = errors.New("pending err")
	if err := e.o.intake(ctx, []tickets.Source{e.src}); err == nil || !strings.Contains(err.Error(), "pending err") {
		t.Fatalf("intake with Pending error = %v", err)
	}
	rec = e.want(t, store.Closed)
	if err := e.o.cancelSettledTask(&rec, true); err == nil {
		t.Fatal("cancelSettledTask with Pending error = nil")
	}
	fq.pendingErr = nil
	fq.finishedErr = errors.New("finished err")
	if err := e.o.cancelSettledTask(&rec, true); err == nil {
		t.Fatal("cancelSettledTask with Finished error = nil")
	}
	// Cancel error in cancelSettledTask for pending pre-PR task preserves CancelPending.
	fq.finishedErr = nil
	if err := e.q.Push(task.Task{ID: "KW-12", Kind: task.KindNew, Repo: "kodalitywasm"}); err != nil {
		t.Fatal(err)
	}
	fq.cancelErr = errors.New("cancel err")
	if err := e.o.cancelSettledTask(&rec, true); err == nil || !rec.CancelPending {
		t.Fatalf("cancelSettledTask with Cancel error = (%v, CancelPending=%v)", err, rec.CancelPending)
	}
	fq.cancelErr = nil
	// Unacked report in done/ keeps CancelPending=true in cancelSettledTask.
	_, _ = e.q.Cancel("KW-12")
	if err := e.o.cancelSettledTask(&rec, true); err != nil || !rec.CancelPending {
		t.Fatalf("cancelSettledTask with report in done/ = (%v, CancelPending=%v)", err, rec.CancelPending)
	}
}

type disabledSourceStub struct {
	tickets.Source
}

func (disabledSourceStub) IntakeEnabled() bool { return false }

func (disabledSourceStub) Find(context.Context) ([]tickets.Ticket, error) { return nil, nil }

func TestDropPrePRPreservesSuppressionWhileSourceIsOff(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.o.Sources = func(context.Context) ([]tickets.Source, error) { return []tickets.Source{e.src}, nil }
	// Multi-repo drop where UnlabelRepo returns false sets SuppressRepickup.
	tk := tickets.Ticket{Source: "jira", Key: "KW-12", Repo: "kodalitywasm", Repos: []string{"kodalitywasm", "other"}, Labels: []string{"AGY"}, Components: []string{"kodalitywasm", "other"}}
	e.src.tickets["KW-12"] = tk
	if err := e.table.Put(store.Record{ID: "KW-12", Source: "jira", State: store.Waiting, Ticket: tk}); err != nil {
		t.Fatal(err)
	}
	if err := e.table.Put(store.Record{ID: "KW-12-other", Source: "jira", State: store.Waiting, Ticket: tickets.Ticket{Source: "jira", Key: "KW-12", Repo: "other"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.o.Cancel(ctx, "KW-12"); err != nil {
		t.Fatalf("Cancel(KW-12) = %v", err)
	}
	rec := e.want(t, store.Closed)
	if !rec.SuppressRepickup {
		t.Fatalf("SuppressRepickup = false after cancel with preserved label")
	}

	// Turning the source off via IntakeState preserves SuppressRepickup even though Find returns no tickets.
	e.src.off = true
	e.tick(t)
	rec = e.want(t, store.Closed)
	if !rec.SuppressRepickup {
		t.Fatalf("SuppressRepickup cleared while fakeSource.off = true: %+v", rec)
	}

	// Wrapper-style offSource (returning nil, nil from Find and false from IntakeEnabled) preserves SuppressRepickup too.
	e.o.Sources = func(context.Context) ([]tickets.Source, error) {
		return []tickets.Source{disabledSourceStub{Source: e.src}}, nil
	}
	e.tick(t)
	rec = e.want(t, store.Closed)
	if !rec.SuppressRepickup {
		t.Fatalf("SuppressRepickup cleared while disabledSourceStub active: %+v", rec)
	}

	// Empty-projects Jira source also preserves SuppressRepickup.
	if err := e.o.intake(ctx, []tickets.Source{&tickets.Jira{}}); err != nil {
		t.Fatalf("intake(empty Jira projects) = %v", err)
	}
	rec = e.want(t, store.Closed)
	if !rec.SuppressRepickup {
		t.Fatalf("SuppressRepickup cleared while Jira projects empty: %+v", rec)
	}

	// Turning the source back on while ticket still routes keeps SuppressRepickup and does not reopen.
	e.src.off = false
	e.o.Sources = func(context.Context) ([]tickets.Source, error) { return []tickets.Source{e.src}, nil }
	e.tick(t)
	rec = e.want(t, store.Closed)
	if !rec.SuppressRepickup {
		t.Fatalf("SuppressRepickup cleared while ticket still qualifying: %+v", rec)
	}

	// Removing ticket from an enabled healthy Find clears SuppressRepickup; re-adding reopens cleanly.
	delete(e.src.tickets, "KW-12")
	e.tick(t)
	rec = e.want(t, store.Closed)
	if rec.SuppressRepickup {
		t.Fatalf("SuppressRepickup remained true after healthy enabled Find missed ticket: %+v", rec)
	}
	e.src.tickets["KW-12"] = tk
	e.tick(t)
	if got := e.want(t, store.Triaged); got.SuppressRepickup {
		t.Fatalf("reopened record kept SuppressRepickup: %+v", got)
	}
}

type labeledSource struct {
	tickets.Source
	label string
}

func (s labeledSource) TriggerLabel() string { return s.label }

func TestCancelAndDropVerifiedRecordChecksPublisherStateForOpenPR(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	verified := store.Record{
		ID:     "KW-12",
		Source: "jira",
		State:  store.Verified,
		Ticket: e.src.tickets["KW-12"],
		Task:   task.Task{ID: "KW-12", Kind: task.KindNew, Repo: "kodalitywasm"},
	}
	if err := e.table.Put(verified); err != nil {
		t.Fatal(err)
	}

	// Verified with nil GitHub refuses to cancel blindly.
	e.o.GitHub = nil
	if _, err := e.o.Cancel(ctx, "KW-12"); err == nil {
		t.Fatal("Cancel(Verified) with nil GitHub = nil, want error")
	}

	// Publisher lookup failure aborts Cancel and preserves Verified.
	e.o.GitHub = e.gh
	e.gh.publishedPRErr = errors.New("github unreachable")
	if _, err := e.o.Cancel(ctx, "KW-12"); err == nil || !strings.Contains(err.Error(), "github unreachable") {
		t.Fatalf("Cancel(Verified) with PublishedPR error = %v", err)
	}
	e.want(t, store.Verified)

	// Publisher reporting an open PR causes Cancel to persist PR metadata, refuse, and direct to drop.
	e.gh.publishedPRErr = nil
	e.gh.publishedPRNum = 42
	e.gh.publishedPRURL = "https://github.com/o/r/pull/42"
	if _, err := e.o.Cancel(ctx, "KW-12"); err == nil || !strings.Contains(err.Error(), "already opened pull request #42; use drop to disconnect it") {
		t.Fatalf("Cancel(Verified with open PR) = %v, want pointer to drop #42", err)
	}
	got := e.want(t, store.Verified)
	if got.PR != 42 || got.PRURL != "https://github.com/o/r/pull/42" {
		t.Fatalf("record after refused Cancel = %+v, want persisted PR #42", got)
	}
	if len(e.src.unlabeled) != 0 {
		t.Fatalf("unlabeled = %v, want none when Cancel refused for open PR", e.src.unlabeled)
	}

	// Drop then disconnects PR #42 cleanly, keeping the trigger label.
	said, err := e.o.Drop(ctx, "KW-12")
	if err != nil || !strings.Contains(said, "pull request #42") {
		t.Fatalf("Drop(Verified with open PR) = %q, %v", said, err)
	}
	got = e.want(t, store.Dropped)
	if got.PR != 42 || got.PRURL != "https://github.com/o/r/pull/42" {
		t.Fatalf("dropped record = %+v, want PR #42", got)
	}
	if !slices.Equal(e.gh.disconnected, []string{"kodalitywasm#42"}) {
		t.Fatalf("disconnected = %v, want [kodalitywasm#42]", e.gh.disconnected)
	}
	if len(e.src.unlabeled) != 0 {
		t.Fatalf("unlabeled = %v, want none on PR drop", e.src.unlabeled)
	}

	// Cancel on an already-published PR record also refuses and directs to drop.
	e.gh.publishedPRNum = 0
	e.gh.publishedPRURL = ""
	pubRec := verified
	pubRec.ID = "KW-14"
	pubRec.State = store.Published
	pubRec.PR = 77
	pubRec.PRURL = "https://github.com/o/r/pull/77"
	if err := e.table.Put(pubRec); err != nil {
		t.Fatal(err)
	}
	if _, err := e.o.Cancel(ctx, "KW-14"); err == nil || !strings.Contains(err.Error(), "already opened pull request #77; use drop to disconnect it") {
		t.Fatalf("Cancel(Published PR #77) = %v, want pointer to drop #77", err)
	}

	// Drop on a Verified record with PR == 0 also checks PublishedPR: error propagates,
	// and an already-opened PR disconnects directly into Dropped.
	verifiedDrop := verified
	verifiedDrop.ID = "KW-15"
	verifiedDrop.Ticket.Key = "KW-15"
	verifiedDrop.Task.ID = "KW-15"
	if err := e.table.Put(verifiedDrop); err != nil {
		t.Fatal(err)
	}
	e.gh.publishedPRErr = errors.New("github lookup failed")
	if _, err := e.o.Drop(ctx, "KW-15"); err == nil || !strings.Contains(err.Error(), "github lookup failed") {
		t.Fatalf("Drop(Verified with PublishedPR error) = %v", err)
	}
	e.gh.publishedPRErr = nil
	e.gh.publishedPRNum = 55
	e.gh.publishedPRURL = "https://github.com/o/r/pull/55"
	if said, err := e.o.Drop(ctx, "KW-15"); err != nil || !strings.Contains(said, "pull request #55") {
		t.Fatalf("Drop(Verified finding PR #55) = %q, %v", said, err)
	}
	if got15, _, _ := e.table.Get("KW-15"); got15.State != store.Dropped || got15.PR != 55 {
		t.Fatalf("KW-15 after Drop = %+v, want Dropped PR #55", got15)
	}

	// Verified without an opened PR is refused by Drop (directing to cancel) and succeeds via Cancel.
	e.gh.publishedPRNum = 0
	e.gh.publishedPRURL = ""
	verified2 := verified
	verified2.ID = "KW-13"
	verified2.Ticket.Key = "KW-13"
	verified2.Task.ID = "KW-13"
	e.src.tickets["KW-13"] = verified2.Ticket
	if err := e.table.Put(verified2); err != nil {
		t.Fatal(err)
	}
	if _, err := e.o.Drop(ctx, "KW-13"); err == nil || !strings.Contains(err.Error(), "use cancel") {
		t.Fatalf("Drop(Verified without PR) = %v, want pointer to cancel", err)
	}
	if _, err := e.o.Cancel(ctx, "KW-13"); err != nil {
		t.Fatalf("Cancel(Verified without PR) = %v", err)
	}
	got2, _, _ := e.table.Get("KW-13")
	if got2.State != store.Closed {
		t.Fatalf("KW-13 state = %s, want Closed", got2.State)
	}
}

func TestCancelPrePRRetryAfterQueueOrTableFailureAndLiveLabelReporting(t *testing.T) {
	t.Parallel()
	// Single-repo Cancel failing on Queue.Cancel and then Table.Put finishes on retry with label already absent.
	e := newEnv(t)
	for range 3 {
		e.tick(t)
	}
	fq := &faultQueue{Queue: e.q, cancelErr: errors.New("queue locked")}
	ft := &faultTable{Table: e.table}
	e.o.Queue = fq
	e.o.Table = ft
	if _, err := e.o.Cancel(ctx, "KW-12"); err == nil || !strings.Contains(err.Error(), "queue locked") {
		t.Fatalf("first Cancel(Cancel err) = %v", err)
	}
	if len(e.src.tickets) != 0 {
		t.Fatalf("tickets remaining after Unlabel = %v", e.src.tickets)
	}
	e.want(t, store.Queued)

	fq.cancelErr = nil
	ft.putErr = errors.New("table busy")
	if _, err := e.o.Cancel(ctx, "KW-12"); err == nil || !strings.Contains(err.Error(), "table busy") {
		t.Fatalf("second Cancel(Put err) = %v", err)
	}
	e.want(t, store.Queued)

	ft.putErr = nil
	if _, err := e.o.Cancel(ctx, "KW-12"); err != nil {
		t.Fatalf("retry Cancel after label absent and cancel done = %v", err)
	}
	e.want(t, store.Closed)

	// Sibling multi-repo Cancel whose Queue.Cancel fails after UnlabelRepo still finishes without spurious SuppressRepickup.
	e = newEnv(t)
	tk := tickets.Ticket{
		Source: "jira", Key: "KW-13", Repo: "kodalitywasm",
		Repos:  []string{"kodalitywasm", "docs"},
		Labels: []string{"BOT-LIVE", "repo:kodalitywasm", "repo:docs"},
	}
	e.src.tickets["KW-13"] = tk
	_ = e.table.Put(store.Record{ID: "KW-13", State: store.Queued, Source: "jira", Ticket: tk, Task: task.Task{ID: "KW-13", Kind: task.KindNew, Repo: "kodalitywasm"}})
	_ = e.table.Put(store.Record{ID: RecordIDForRepo(tk, "docs"), State: store.Approval, Source: "jira", Ticket: tk})
	_ = e.q.Push(task.Task{ID: "KW-13", Kind: task.KindNew, Repo: "kodalitywasm"})
	fq = &faultQueue{Queue: e.q, cancelErr: errors.New("queue busy")}
	e.o.Queue = fq
	if _, err := e.o.Cancel(ctx, "KW-13"); err == nil {
		t.Fatal("sibling Cancel with Queue.Cancel error = nil")
	}
	fq.cancelErr = nil
	said, err := e.o.Cancel(ctx, "KW-13")
	if err != nil {
		t.Fatalf("retry sibling Cancel = %v", err)
	}
	gotSib, _, _ := e.table.Get("KW-13")
	if gotSib.State != store.Closed || gotSib.SuppressRepickup || !strings.Contains(said, "repo:kodalitywasm was already absent") {
		t.Fatalf("retried sibling Cancel = (%q, %+v); want Closed, SuppressRepickup=false, already-absent note", said, gotSib)
	}

	// Live source TriggerLabel wins over stale startup o.Label, and suppression explains both clearing paths.
	e = newEnv(t)
	e.o.Label = "STALE"
	e.o.Sources = func(context.Context) ([]tickets.Source, error) {
		return []tickets.Source{labeledSource{Source: e.src, label: "BOT-LIVE"}}, nil
	}
	_ = e.table.Put(store.Record{ID: "KW-14", State: store.Waiting, Source: "jira", Ticket: tickets.Ticket{Source: "jira", Key: "KW-14", Repo: "kodalitywasm"}})
	said, err = e.o.Cancel(ctx, "KW-14")
	if err != nil || !strings.Contains(said, "BOT-LIVE") || strings.Contains(said, "STALE") {
		t.Fatalf("live label Cancel = %q, %v; want BOT-LIVE without STALE", said, err)
	}

	tkSup := tickets.Ticket{
		Source: "jira", Key: "KW-15", Repo: "kodalitywasm",
		Repos: []string{"kodalitywasm", "docs"}, Components: []string{"kodalitywasm", "docs"},
		Labels: []string{"BOT-LIVE"},
	}
	e.src.tickets["KW-15"] = tkSup
	_ = e.table.Put(store.Record{ID: "KW-15", State: store.Waiting, Source: "jira", Ticket: tkSup})
	_ = e.table.Put(store.Record{ID: RecordIDForRepo(tkSup, "docs"), State: store.Waiting, Source: "jira", Ticket: tkSup})
	said, err = e.o.Cancel(ctx, "KW-15")
	if err != nil {
		t.Fatalf("Cancel(suppressed) = %v", err)
	}
	for _, want := range []string{"BOT-LIVE", "repo:kodalitywasm", "healthy scan no longer finds the ticket"} {
		if !strings.Contains(said, want) {
			t.Errorf("suppression notice %q lacks %q", said, want)
		}
	}
	if strings.Contains(said, "STALE") {
		t.Errorf("suppression notice leaked stale startup label: %q", said)
	}
}

func TestCancelPrePRQueueFailureBlocksResultAndPublishUntilRetry(t *testing.T) {
	t.Parallel()
	// Queued cancel whose Queue.Cancel fails persists CancelPending, rejects worker ReadyForPR results,
	// never publishes, and closes cleanly on retry even after the trigger label is already gone.
	e := newEnv(t)
	for range 3 {
		e.tick(t)
	}
	e.want(t, store.Queued)

	_, claim, ok, err := e.q.Claim()
	if err != nil || !ok {
		t.Fatalf("Claim() = %v, %v", ok, err)
	}
	fq := &faultQueue{Queue: e.q, cancelErr: errors.New("queue locked")}
	e.o.Queue = fq
	if _, err := e.o.Cancel(ctx, "KW-12"); err == nil || !strings.Contains(err.Error(), "queue locked") {
		t.Fatalf("Cancel(Queue.Cancel err) = %v", err)
	}
	if len(e.src.tickets) != 0 {
		t.Fatalf("tickets after unlabel = %v, want empty", e.src.tickets)
	}
	got := e.want(t, store.Queued)
	if !got.CancelPending {
		t.Fatal("CancelPending = false after failed Queue.Cancel in cancelPrePR")
	}

	// Worker writes ReadyForPR after the failed Cancel; Tick must discard the result and never publish.
	if err := e.q.Finish(claim, queue.Done{TaskID: "KW-12", Outcome: task.ReadyForPR, Reason: "done"}); err != nil {
		t.Fatal(err)
	}
	e.tick(t)
	got = e.want(t, store.Queued)
	if !got.CancelPending || len(e.gh.published) != 0 {
		t.Fatalf("after Tick with failed Cancel: rec=%+v, published=%d", got, len(e.gh.published))
	}
	if fin, err := e.q.Finished("KW-12"); err != nil || fin {
		t.Fatalf("Finished(KW-12) after collect = (%v, %v), want false", fin, err)
	}

	// Retrying Cancel once Queue recovers completes cleanly.
	fq.cancelErr = nil
	if _, err := e.o.Cancel(ctx, "KW-12"); err != nil {
		t.Fatalf("retry Cancel = %v", err)
	}
	if closed := e.want(t, store.Closed); closed.CancelPending {
		t.Fatalf("closed record kept CancelPending = %+v", closed)
	}

	// Verified pre-PR record whose cancelQueueForDrop fails also refuses publication until retry.
	e = newEnv(t)
	delete(e.src.tickets, "KW-12")
	_ = e.table.Put(store.Record{
		ID:     "KW-16",
		State:  store.Verified,
		Source: "jira",
		Ticket: tickets.Ticket{Source: "jira", Key: "KW-16", Repo: "kodalitywasm"},
		Task:   task.Task{ID: "KW-16", Kind: task.KindNew, Repo: "kodalitywasm"},
	})
	e.src.tickets["KW-16"] = tickets.Ticket{Source: "jira", Key: "KW-16", Repo: "kodalitywasm", Labels: []string{"AGY"}}
	fq = &faultQueue{Queue: e.q, pendingErr: errors.New("queue unreadable")}
	e.o.Queue = fq
	if _, err := e.o.Cancel(ctx, "KW-16"); err == nil || !strings.Contains(err.Error(), "queue unreadable") {
		t.Fatalf("Cancel(Verified pendingErr) = %v", err)
	}
	if err := e.o.Tick(ctx); err == nil || !strings.Contains(err.Error(), "queue unreadable") {
		t.Fatalf("Tick with Pending error = %v, want queue unreadable", err)
	}
	if got16, _, _ := e.table.Get("KW-16"); got16.State != store.Verified || !got16.CancelPending || len(e.gh.published) != 0 {
		t.Fatalf("Verified after failed Cancel + Tick = (%+v, published=%d)", got16, len(e.gh.published))
	}
	fq.pendingErr = nil
	fq.finishedErr = errors.New("done unreadable")
	if err := e.o.Tick(ctx); err == nil || !strings.Contains(err.Error(), "done unreadable") {
		t.Fatalf("Tick with Finished error = %v, want done unreadable", err)
	}
	if got16, _, _ := e.table.Get("KW-16"); got16.State != store.Verified || !got16.CancelPending || len(e.gh.published) != 0 {
		t.Fatalf("Verified after Finished error + Tick = (%+v, published=%d)", got16, len(e.gh.published))
	}
	fq.finishedErr = nil
	if err := e.q.Push(task.Task{ID: "KW-16", Kind: task.KindNew, Repo: "kodalitywasm"}); err != nil {
		t.Fatal(err)
	}
	fq.cancelErr = errors.New("cancel unreadable")
	if err := e.o.Tick(ctx); err == nil || !strings.Contains(err.Error(), "cancel unreadable") {
		t.Fatalf("Tick with Cancel error = %v, want cancel unreadable", err)
	}
	if got16, _, _ := e.table.Get("KW-16"); got16.State != store.Verified || !got16.CancelPending || len(e.gh.published) != 0 {
		t.Fatalf("Verified after Cancel error + Tick = (%+v, published=%d)", got16, len(e.gh.published))
	}
	fq.cancelErr = nil
	if _, err := e.o.Cancel(ctx, "KW-16"); err != nil {
		t.Fatalf("retry Cancel(KW-16) = %v", err)
	}
	if got16, _, _ := e.table.Get("KW-16"); got16.State != store.Closed || !got16.CancelPending {
		t.Fatalf("KW-16 after retry Cancel while cancelled report awaits ack = %+v", got16)
	}
	e.tick(t)
	if got16, _, _ := e.table.Get("KW-16"); got16.State != store.Closed || got16.CancelPending || len(e.gh.published) != 0 {
		t.Fatalf("KW-16 after Tick acked cancelled report = %+v, published=%d", got16, len(e.gh.published))
	}
}

func TestCancelPrePRSiblingKeepsComponentRoutingSuppressedUntilExplicitRepoLabel(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.o.NeedsApproval = func(store.Record) bool { return true }
	tk := tickets.Ticket{
		Source: "jira", Key: "KW-17", Repo: "kodalitywasm",
		Repos:      []string{"kodalitywasm", "docs"},
		Components: []string{"kodalitywasm", "docs"},
		Labels:     []string{"AGY", "repo:kodalitywasm", "repo:docs"},
		Title:      "Multi-repo with components",
	}
	e.src.tickets["KW-17"] = tk
	for range 3 {
		e.tick(t)
	}

	said, err := e.o.Cancel(ctx, "KW-17")
	if err != nil {
		t.Fatalf("Cancel(KW-17) = %v", err)
	}
	if !strings.Contains(said, "removed repo:kodalitywasm") || !strings.Contains(said, "active sibling") {
		t.Fatalf("Cancel(KW-17) said = %q", said)
	}
	primary, _, _ := e.table.Get("KW-17")
	if primary.State != store.Closed || !primary.SuppressRepickup {
		t.Fatalf("primary after Cancel = %+v, want Closed with SuppressRepickup=true", primary)
	}

	// Removing the remaining repo:docs label falls back to Components ([kodalitywasm docs]),
	// which must NOT reopen KW-17 without an explicit repo:kodalitywasm label.
	e.src.tickets["KW-17"] = tickets.Ticket{
		Source: "jira", Key: "KW-17", Repo: "kodalitywasm",
		Repos:      []string{"kodalitywasm", "docs"},
		Components: []string{"kodalitywasm", "docs"},
		Labels:     []string{"AGY"},
		Title:      "Multi-repo with components",
	}
	if err := e.o.intake(ctx, []tickets.Source{e.src}); err != nil {
		t.Fatal(err)
	}
	primary, _, _ = e.table.Get("KW-17")
	if primary.State != store.Closed || !primary.SuppressRepickup {
		t.Fatalf("KW-17 reopened via component fallback while suppressed: %+v", primary)
	}

	// Explicitly re-adding repo:kodalitywasm reopens KW-17.
	e.src.tickets["KW-17"] = tickets.Ticket{
		Source: "jira", Key: "KW-17", Repo: "kodalitywasm",
		Repos:      []string{"kodalitywasm", "docs"},
		Components: []string{"kodalitywasm", "docs"},
		Labels:     []string{"AGY", "repo:kodalitywasm", "repo:docs"},
		Title:      "Multi-repo with components",
	}
	if err := e.o.intake(ctx, []tickets.Source{e.src}); err != nil {
		t.Fatal(err)
	}
	primary, _, _ = e.table.Get("KW-17")
	if primary.State != store.Found || primary.SuppressRepickup {
		t.Fatalf("KW-17 failed to reopen on explicit repo:kodalitywasm label: %+v", primary)
	}
}

func TestCancelPrePRFinalSaveAndClearStateFailureBlockPublishUntilRetry(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for range 3 {
		e.tick(t)
	}
	e.work(t, task.ReadyForPR, "clean")
	e.gh.publishErr = errors.New("temporary publish block")
	if err := e.o.Tick(ctx); err == nil {
		t.Fatal("Tick with publishErr = nil, want error")
	}
	e.gh.publishErr = nil
	e.want(t, store.Verified)

	// A pre-write HTTP 4xx rejection must roll back a newly set CancelPending.
	e.src.unlabelErr = dropStatusError(http.StatusForbidden)
	if _, err := e.o.Cancel(ctx, "KW-12"); err == nil {
		t.Fatal("Cancel(KW-12) with 403 unlabel error = nil, want error")
	}
	if rec := e.record(t); rec.CancelPending || rec.UnlabelPending != "" {
		t.Fatalf("CancelPending/UnlabelPending stayed set after 403 rollback: %+v", rec)
	}

	// If ClearState fails during synchronous Cancel, CancelPending and UnlabelPending
	// stay persisted so Publish stays blocked until Cancel retries cleanly.
	e.src.unlabelErr = nil
	clearErr := errors.New("plans unreadable")
	e.o.ClearState = func(store.Record) error { return clearErr }
	if _, err := e.o.Cancel(ctx, "KW-12"); err == nil || !strings.Contains(err.Error(), "plans unreadable") {
		t.Fatalf("Cancel(KW-12) with ClearState error = %v", err)
	}
	rec := e.record(t)
	if rec.State != store.Verified || !rec.CancelPending || rec.UnlabelPending != unlabelTrigger {
		t.Fatalf("record after ClearState failure = %+v, want Verified with CancelPending and UnlabelPending", rec)
	}
	e.tick(t)
	if len(e.gh.published) != 0 {
		t.Fatalf("Publish ran despite ClearState failure barrier: %+v", e.gh.published)
	}
	clearErr = nil

	// If Unlabel and ClearState succeed but the final Closed Put fails, CancelPending and
	// UnlabelPending stay persisted so subsequent ticks do not publish until
	// Cancel retries cleanly.
	ft := &faultTable{Table: e.table}
	ft.onPut = func(r store.Record) error {
		if r.ID == "KW-12" && r.State == store.Closed {
			return errors.New("disk full on final save")
		}
		return nil
	}
	e.o.Table = ft
	if _, err := e.o.Cancel(ctx, "KW-12"); err == nil {
		t.Fatal("Cancel(KW-12) with final Put error = nil, want error")
	}
	rec = e.record(t)
	if rec.State != store.Verified || !rec.CancelPending || rec.UnlabelPending != unlabelTrigger {
		t.Fatalf("record after final Put failure = %+v, want Verified with CancelPending and UnlabelPending", rec)
	}

	ft.onPut = nil
	if err := e.o.Tick(ctx); err != nil {
		t.Fatalf("Tick while Cancel is unreconciled = %v", err)
	}
	if len(e.gh.published) != 0 {
		t.Fatalf("Publish ran despite persisted CancelPending: %+v", e.gh.published)
	}
	if _, err := e.o.Cancel(ctx, "KW-12"); err != nil {
		t.Fatalf("retry Cancel(KW-12) = %v", err)
	}
	rec = e.record(t)
	if rec.State != store.Closed || rec.CancelPending || rec.UnlabelPending != "" {
		t.Fatalf("record after retry Cancel = %+v, want Closed without pending flags", rec)
	}
	if len(e.gh.published) != 0 {
		t.Fatalf("published = %+v, want empty", e.gh.published)
	}
}

func TestIntakeRetriesMissingSiblingAfterPrimaryReopen(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	multi := tickets.Ticket{
		Source: "jira", Key: "KW-12", Repo: "kodalitywasm",
		Repos: []string{"kodalitywasm", "docs"},
		Title: "Multi-repo ticket",
	}
	e.src.tickets["KW-12"] = multi
	primary := store.Record{ID: "KW-12", State: store.Closed, Source: "jira", Reason: "dropped by the owner", Ticket: tickets.Ticket{Source: "jira", Key: "KW-12", Repo: "kodalitywasm"}}
	if err := e.table.Put(primary); err != nil {
		t.Fatal(err)
	}

	ft := &faultTable{Table: e.table}
	ft.onPut = func(r store.Record) error {
		if r.ID == "KW-12-docs" {
			return errors.New("transient sibling write failure")
		}
		return nil
	}
	e.o.Table = ft
	if err := e.o.intake(ctx, []tickets.Source{e.src}); err == nil {
		t.Fatal("intake with failing sibling Put = nil, want error")
	}
	if got := e.record(t); got.State != store.Found {
		t.Fatalf("primary after reopen = %+v, want Found", got)
	}
	if _, ok, _ := e.table.Get("KW-12-docs"); ok {
		t.Fatal("KW-12-docs unexpectedly exists after Put error")
	}

	// Next pass with non-reopened Found primary must retry missing sibling creation.
	ft.onPut = nil
	if err := e.o.intake(ctx, []tickets.Source{e.src}); err != nil {
		t.Fatalf("second intake = %v", err)
	}
	sibling, ok, err := e.table.Get("KW-12-docs")
	if err != nil || !ok || sibling.State != store.Found {
		t.Fatalf("KW-12-docs after retry = (%+v, %v, %v), want Found", sibling, ok, err)
	}

	// Finished Merged primary must not spawn missing siblings.
	e.src.tickets["KW-13"] = tickets.Ticket{Source: "jira", Key: "KW-13", Repo: "kodalitywasm", Repos: []string{"kodalitywasm", "docs"}, Title: "Merged"}
	if err := e.table.Put(store.Record{ID: "KW-13", State: store.Merged, PR: 8, Source: "jira", Ticket: tickets.Ticket{Source: "jira", Key: "KW-13", Repo: "kodalitywasm"}}); err != nil {
		t.Fatal(err)
	}
	if err := e.o.intake(ctx, []tickets.Source{e.src}); err != nil {
		t.Fatalf("intake with Merged primary = %v", err)
	}
	if _, ok, _ := e.table.Get("KW-13-docs"); ok {
		t.Fatal("Merged primary unexpectedly spawned missing sibling KW-13-docs")
	}
}

func TestResetWaitsForPendingAndUncollectedCancellationToSettle(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for range 3 {
		e.tick(t)
	}
	it, claim, ok, err := e.q.Claim()
	if err != nil || !ok {
		t.Fatalf("Claim() = %v, %v", ok, err)
	}
	rec := e.record(t)
	rec.Move(store.Waiting, "waiting with active task", e.o.Now())
	if err := e.table.Put(rec); err != nil {
		t.Fatal(err)
	}

	// While the claimed task is running, Reset must request cancellation, keep
	// CancelPending persisted, and refuse to reset until it settles.
	if err := e.o.Reset("KW-12"); err == nil {
		t.Fatal("Reset while task running = nil, want error")
	}
	if cancelled, _ := e.q.Cancelled(claim); !cancelled {
		t.Fatal("running claim was not marked cancelled by Reset")
	}
	rec = e.record(t)
	if rec.State != store.Waiting || !rec.CancelPending || rec.Task.ID != it.Task.ID {
		t.Fatalf("record while stopping = %+v, want Waiting with CancelPending and Task.ID %q", rec, it.Task.ID)
	}
	e.tick(t)
	if err := e.o.Reset("KW-12"); err == nil {
		t.Fatal("Reset before worker finishes = nil, want error")
	}

	// Once the worker finishes into done/, Reset must still wait until Tick
	// collects/acknowledges the report.
	if err := e.q.Finish(claim, queue.Done{TaskID: it.Task.ID, Outcome: task.ReadyForPR, Reason: "late"}); err != nil {
		t.Fatal(err)
	}
	if err := e.o.Reset("KW-12"); err == nil {
		t.Fatal("Reset with uncollected done report = nil, want error")
	}

	e.tick(t)
	if len(e.gh.published) != 0 {
		t.Fatalf("stale report caused Publish: %+v", e.gh.published)
	}
	if err := e.o.Reset("KW-12"); err != nil {
		t.Fatalf("Reset after settlement = %v", err)
	}
	rec = e.record(t)
	if rec.State != store.Found || rec.CancelPending || rec.Task.ID != "" {
		t.Fatalf("record after settled Reset = %+v, want Found without CancelPending or Task.ID", rec)
	}
	for range 3 {
		e.tick(t)
	}
	e.want(t, store.Queued)
}

type namedFakeSource struct {
	*fakeSource
	name string
}

func (s namedFakeSource) Name() string { return s.name }

func TestIntakeSingleTableScanAcrossSources(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.src.tickets = nil
	src2 := &fakeSource{tickets: map[string]tickets.Ticket{}}
	srcDown := &fakeSource{findErr: errors.New("jira-down unavailable")}

	for _, r := range []store.Record{
		{ID: "KW-10", State: store.Closed, Source: "jira", SuppressRepickup: true, Ticket: tickets.Ticket{Source: "jira", Key: "KW-10", Repo: "kodalitywasm"}},
		{ID: "J2-10", State: store.Closed, Source: "jira-2", SuppressRepickup: true, Ticket: tickets.Ticket{Source: "jira-2", Key: "J2-10", Repo: "kodalitywasm"}},
		{ID: "JD-10", State: store.Closed, Source: "jira-down", SuppressRepickup: true, Ticket: tickets.Ticket{Source: "jira-down", Key: "JD-10", Repo: "kodalitywasm"}},
	} {
		if err := e.table.Put(r); err != nil {
			t.Fatal(err)
		}
	}

	ft := &faultTable{Table: e.table}
	e.o.Table = ft
	err := e.o.intake(ctx, []tickets.Source{
		e.src,
		namedFakeSource{fakeSource: src2, name: "jira-2"},
		namedFakeSource{fakeSource: srcDown, name: "jira-down"},
	})
	if err == nil {
		t.Fatal("intake with failing source = nil, want error")
	}
	if ft.listCalls != 1 {
		t.Fatalf("Table.List calls = %d, want 1 across all sources", ft.listCalls)
	}
	for _, id := range []string{"KW-10", "J2-10"} {
		if rec, _, _ := e.table.Get(id); rec.SuppressRepickup {
			t.Fatalf("%s stayed suppressed after healthy scan: %+v", id, rec)
		}
	}
	if rec, _, _ := e.table.Get("JD-10"); !rec.SuppressRepickup {
		t.Fatalf("JD-10 lost suppression despite failing source scan: %+v", rec)
	}
}

func TestReopenRecordsLiveSourceTriggerLabel(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.o.Label = "STALE"
	live := labeledSource{Source: e.src, label: "BOT-LIVE"}
	tk := tickets.Ticket{
		Source: "jira", Key: "KW-12", Repo: "kodalitywasm",
		Repos:  []string{"kodalitywasm", "docs"},
		Labels: []string{"BOT-LIVE", "repo:kodalitywasm", "repo:docs"},
		Title:  "Live trigger label",
	}
	e.src.tickets["KW-12"] = tk
	for _, r := range []store.Record{
		{ID: "KW-12", State: store.Closed, Source: "jira", Reason: "cancelled by the owner", Ticket: tickets.Ticket{Source: "jira", Key: "KW-12", Repo: "kodalitywasm"}},
		{ID: "KW-12-docs", State: store.Closed, Source: "jira", Reason: "cancelled by the owner", Ticket: tickets.Ticket{Source: "jira", Key: "KW-12", Repo: "docs"}},
	} {
		if err := e.table.Put(r); err != nil {
			t.Fatal(err)
		}
	}

	if err := e.o.intake(ctx, []tickets.Source{live}); err != nil {
		t.Fatalf("intake(live) = %v", err)
	}
	for _, id := range []string{"KW-12", "KW-12-docs"} {
		rec, ok, _ := e.table.Get(id)
		if !ok || rec.State != store.Found {
			t.Fatalf("%s = (%+v, %v), want Found", id, rec, ok)
		}
		if !strings.Contains(rec.Reason, "BOT-LIVE") || strings.Contains(rec.Reason, "STALE") {
			t.Fatalf("%s reopen reason = %q, want BOT-LIVE without STALE", id, rec.Reason)
		}
	}
}

func TestCancelPrePRCancelsPendingTaskWhenNotWaiting(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for range 3 {
		e.tick(t)
	}
	it, claim, ok, err := e.q.Claim()
	if err != nil || !ok {
		t.Fatalf("Claim() = %v, %v", ok, err)
	}
	rec := e.record(t)
	rec.Move(store.Waiting, "waiting with pending task", e.o.Now())
	if err := e.table.Put(rec); err != nil {
		t.Fatal(err)
	}

	if _, err := e.o.Cancel(ctx, "KW-12"); err != nil {
		t.Fatalf("Cancel(KW-12) = %v", err)
	}
	if cancelled, err := e.q.Cancelled(claim); err != nil || !cancelled {
		t.Fatalf("Cancelled(claim) = (%v, %v), want (true, nil)", cancelled, err)
	}
	got := e.want(t, store.Closed)
	if !got.CancelPending {
		t.Fatalf("Closed record after Cancel = %+v, want CancelPending=true while stopping", got)
	}

	if err := e.q.Finish(claim, queue.Done{TaskID: it.Task.ID, Outcome: task.Cancelled, Reason: "stopped"}); err != nil {
		t.Fatal(err)
	}
	e.tick(t)
	if fin, err := e.q.Finished(it.Task.ID); err != nil || fin {
		t.Fatalf("Finished(%s) after Tick = (%v, %v), want (false, nil)", it.Task.ID, fin, err)
	}
	got = e.want(t, store.Closed)
	if got.CancelPending {
		t.Fatalf("Closed record after Tick settlement = %+v, want CancelPending=false", got)
	}
}

type dropStatusError int

func (e dropStatusError) Error() string   { return http.StatusText(int(e)) }
func (e dropStatusError) HTTPStatus() int { return int(e) }

type unlabelHookSource struct {
	*fakeSource
	onUnlabel     func(context.Context, string) error
	onUnlabelRepo func(context.Context, string, string) (bool, error)
}

func (s *unlabelHookSource) Unlabel(ctx context.Context, key string) error {
	if s.onUnlabel != nil {
		return s.onUnlabel(ctx, key)
	}
	return s.fakeSource.Unlabel(ctx, key)
}

func (s *unlabelHookSource) UnlabelRepo(ctx context.Context, key, repo string) (bool, error) {
	if s.onUnlabelRepo != nil {
		return s.onUnlabelRepo(ctx, key, repo)
	}
	return s.fakeSource.UnlabelRepo(ctx, key, repo)
}

func TestDropPRIgnoresUnreadableDoneDirectory(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	toPublished(t, e)
	rec := e.record(t)
	if rec.Task.ID == "" {
		t.Fatal("expected published record to retain Task.ID")
	}

	donePath := filepath.Join(e.q.Root, "done")
	if err := os.RemoveAll(donePath); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(donePath, []byte("not-a-dir"), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := e.o.Drop(ctx, "KW-12"); err != nil {
		t.Fatalf("Drop(published PR) with unreadable done dir = %v, want nil", err)
	}
	got := e.want(t, store.Dropped)
	if got.CancelPending || got.UnlabelPending != "" {
		t.Fatalf("dropped PR record = %+v, want pending flags cleared", got)
	}
}

func TestDropAllowsFixingOpenPR(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	toPublished(t, e)
	e.gh.plans = []flow.Plan{{Task: &task.Task{ID: "kodalitywasm-pr7-r2", Kind: task.KindResolve, PR: &task.PullRequest{Number: 7, Round: 2}}}}
	e.tick(t)
	e.want(t, store.Fixing)

	msg, err := e.o.Drop(ctx, "KW-12")
	if err != nil {
		t.Fatalf("Drop(Fixing with PR > 0) = %v, want nil", err)
	}
	if !strings.Contains(msg, "pull request #7") {
		t.Fatalf("Drop(Fixing) message = %q, want pull request #7", msg)
	}
	rec := e.want(t, store.Dropped)
	if rec.PR != 7 || rec.CancelPending {
		t.Fatalf("dropped Fixing record = %+v, want PR=7 and CancelPending=false", rec)
	}
	pending, err := e.q.Pending("kodalitywasm-pr7-r2")
	if err != nil {
		t.Fatalf("Pending(kodalitywasm-pr7-r2) = %v", err)
	}
	if pending {
		t.Fatal("expected pending fix task to be cancelled on Drop")
	}
	if len(e.src.unlabeled) != 0 {
		t.Fatalf("Drop(Fixing with PR > 0) unexpectedly unlabeled: %+v", e.src.unlabeled)
	}
}

func TestCancelPrePRUnknownUnlabelOutcomeBlocksPublishUntilReconciled(t *testing.T) {
	t.Parallel()
	// Case 1: Trigger label write succeeded remotely before returning 502;
	// step reconciles against source, keeps CancelPending blocking Publish when
	// the label is gone, and lets a Cancel retry close the record.
	e := newEnv(t)
	hookSrc := &unlabelHookSource{fakeSource: e.src}
	e.o.Sources = func(context.Context) ([]tickets.Source, error) { return []tickets.Source{hookSrc}, nil }
	for range 3 {
		e.tick(t)
	}
	e.work(t, task.ReadyForPR, "clean")
	e.gh.publishErr = errors.New("temporary publish pause")
	if err := e.o.Tick(ctx); err == nil {
		t.Fatal("Tick with publishErr = nil, want error")
	}
	e.gh.publishErr = nil
	e.want(t, store.Verified)

	hookSrc.onUnlabel = func(context.Context, string) error {
		delete(e.src.tickets, "KW-12")
		return dropStatusError(http.StatusBadGateway)
	}
	if _, err := e.o.Cancel(ctx, "KW-12"); err == nil {
		t.Fatal("Cancel(Verified with 502) = nil, want error")
	}
	rec := e.record(t)
	if !rec.CancelPending || rec.UnlabelPending != unlabelTrigger || rec.State != store.Verified {
		t.Fatalf("after 502 Cancel = %+v, want Verified with CancelPending and UnlabelPending", rec)
	}

	// While source reads fail or confirm the label is already gone, step keeps
	// CancelPending and never publishes.
	e.src.getErr = errors.New("jira still down")
	if err := e.o.Tick(ctx); err != nil {
		t.Fatalf("Tick while unreconciled = %v", err)
	}
	if len(e.gh.published) != 0 {
		t.Fatalf("Publish ran before label reconciliation: %+v", e.gh.published)
	}
	e.want(t, store.Verified)

	e.src.getErr = nil
	e.tick(t)
	if len(e.gh.published) != 0 {
		t.Fatalf("Publish ran after remote label removal: %+v", e.gh.published)
	}
	rec = e.want(t, store.Verified)
	if !rec.CancelPending || rec.UnlabelPending != unlabelTrigger {
		t.Fatalf("after label-gone reconciliation = %+v, want CancelPending and UnlabelPending kept", rec)
	}
	hookSrc.onUnlabel = nil
	if _, err := e.o.Cancel(ctx, "KW-12"); err != nil {
		t.Fatalf("retry Cancel(KW-12) = %v", err)
	}
	rec = e.want(t, store.Closed)
	if rec.CancelPending || rec.UnlabelPending != "" {
		t.Fatalf("after retry Cancel close = %+v, want flags cleared", rec)
	}

	// Case 2: 502/timeout occurred without removing the remote trigger label; a
	// subsequent Get showing the label still present does NOT release the barrier
	// (an in-flight write could commit after the read), so Verified stays blocked
	// from Publish until Cancel retries and confirms removal.
	e = newEnv(t)
	hookSrc = &unlabelHookSource{fakeSource: e.src}
	e.o.Sources = func(context.Context) ([]tickets.Source, error) { return []tickets.Source{hookSrc}, nil }
	for range 3 {
		e.tick(t)
	}
	e.work(t, task.ReadyForPR, "clean")
	e.gh.publishErr = errors.New("temporary publish pause")
	_ = e.o.Tick(ctx)
	e.gh.publishErr = nil
	hookSrc.onUnlabel = func(context.Context, string) error {
		return dropStatusError(http.StatusBadGateway)
	}
	if _, err := e.o.Cancel(ctx, "KW-12"); err == nil {
		t.Fatal("Cancel(502 unchanged) = nil, want error")
	}
	hookSrc.onUnlabel = nil
	e.tick(t)
	rec = e.want(t, store.Verified)
	if !rec.CancelPending || rec.UnlabelPending != unlabelTrigger || len(e.gh.published) != 0 {
		t.Fatalf("after unchanged label Tick = %+v (published=%v), want barrier kept", rec, e.gh.published)
	}
	if _, err := e.o.Cancel(ctx, "KW-12"); err != nil {
		t.Fatalf("retry Cancel(unchanged KW-12) = %v", err)
	}
	rec = e.want(t, store.Closed)
	if rec.CancelPending || rec.UnlabelPending != "" || len(e.gh.published) != 0 {
		t.Fatalf("after retry Cancel(unchanged KW-12) = %+v (published=%v)", rec, e.gh.published)
	}

	// Case 3: Sibling UnlabelRepo removes repo:<repo> before returning 502;
	// step keeps CancelPending blocking Publish, and retry Cancel closes cleanly.
	e = newEnv(t)
	e.o.NeedsApproval = func(r store.Record) bool { return r.ID != "KW-12" }
	hookSrc = &unlabelHookSource{fakeSource: e.src}
	e.o.Sources = func(context.Context) ([]tickets.Source, error) { return []tickets.Source{hookSrc}, nil }
	e.src.tickets["KW-12"] = tickets.Ticket{
		Source: "jira", Key: "KW-12", Repo: "kodalitywasm",
		Repos:  []string{"kodalitywasm", "docs"},
		Labels: []string{"AGY", "repo:kodalitywasm", "repo:docs"},
		Title:  "Multi-repo verified",
	}
	for range 3 {
		e.tick(t)
	}
	e.work(t, task.ReadyForPR, "clean")
	e.gh.publishErr = errors.New("temporary publish pause")
	_ = e.o.Tick(ctx)
	e.gh.publishErr = nil
	e.want(t, store.Verified)

	hookSrc.onUnlabelRepo = func(c context.Context, key, repo string) (bool, error) {
		_, _ = e.src.UnlabelRepo(c, key, repo)
		return true, dropStatusError(http.StatusBadGateway)
	}
	if _, err := e.o.Cancel(ctx, "KW-12"); err == nil {
		t.Fatal("Cancel(sibling UnlabelRepo 502) = nil, want error")
	}
	rec = e.record(t)
	if !rec.CancelPending || rec.UnlabelPending != unlabelRepo || rec.State != store.Verified {
		t.Fatalf("after sibling 502 Cancel = %+v, want Verified with CancelPending and UnlabelPending=repo", rec)
	}
	e.tick(t)
	if len(e.gh.published) != 0 {
		t.Fatalf("Publish ran after sibling UnlabelRepo removed label: %+v", e.gh.published)
	}
	rec = e.want(t, store.Verified)
	if !rec.CancelPending || rec.UnlabelPending != unlabelRepo {
		t.Fatalf("after sibling reconciliation = %+v, want CancelPending and UnlabelPending=repo kept", rec)
	}
	hookSrc.onUnlabelRepo = nil
	if _, err := e.o.Cancel(ctx, "KW-12"); err != nil {
		t.Fatalf("retry Cancel(sibling KW-12) = %v", err)
	}
	rec = e.want(t, store.Closed)
	if rec.CancelPending || rec.UnlabelPending != "" {
		t.Fatalf("after sibling retry Cancel close = %+v", rec)
	}
}

func TestResetCancelledTaskUnblocksAfterRetryAndAck(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for range 3 {
		e.tick(t)
	}
	e.want(t, store.Queued)
	it, claim, ok, err := e.q.Claim()
	if err != nil || !ok {
		t.Fatalf("Claim() = %v, %v", ok, err)
	}

	// Move to Waiting while claimed task still runs, then Reset marks CancelPending.
	rec := e.record(t)
	rec.Move(store.Waiting, "paused for reset", e.o.Now())
	if err := e.table.Put(rec); err != nil {
		t.Fatal(err)
	}
	if err := e.o.Reset("KW-12"); err == nil {
		t.Fatal("Reset while claim active = nil, want error")
	}
	rec = e.record(t)
	if !rec.CancelPending {
		t.Fatal("expected CancelPending=true after Reset saw Stopping")
	}

	// Retry moves Waiting -> Planned while CancelPending is still true.
	if err := e.o.Retry("KW-12"); err != nil {
		t.Fatalf("Retry(KW-12) = %v", err)
	}
	e.want(t, store.Planned)

	// While the claimed task is still pending, step keeps Planned blocked.
	e.tick(t)
	rec = e.want(t, store.Planned)
	if !rec.CancelPending {
		t.Fatalf("record while claim still active = %+v, want CancelPending=true", rec)
	}

	// Once finished and acked by collect, step clears CancelPending and dispatches Planned -> Queued.
	if err := e.q.Finish(claim, queue.Done{TaskID: it.Task.ID, Outcome: task.Cancelled, Reason: "stopped"}); err != nil {
		t.Fatal(err)
	}
	e.tick(t)
	rec = e.want(t, store.Queued)
	if rec.CancelPending {
		t.Fatalf("record after Tick settlement and retry = %+v, want CancelPending=false", rec)
	}
	if pending, _ := e.q.Pending("KW-12"); !pending {
		t.Fatal("expected retried task to be queued again once CancelPending cleared")
	}
}

func TestResetRefusesUnsettledUnlabelPending(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	hookSrc := &unlabelHookSource{fakeSource: e.src}
	e.o.Sources = func(context.Context) ([]tickets.Source, error) { return []tickets.Source{hookSrc}, nil }
	for range 3 {
		e.tick(t)
	}
	e.want(t, store.Queued)
	if _, err := e.o.Pause("KW-12"); err != nil {
		t.Fatalf("Pause(KW-12) = %v", err)
	}
	e.tick(t)
	e.want(t, store.Waiting)

	// Simulate an interrupted pre-PR cancel that removed the trigger label remotely
	// and failed with 502, leaving both CancelPending and UnlabelPending persisted.
	tk := e.src.tickets["KW-12"]
	hookSrc.onUnlabel = func(context.Context, string) error {
		delete(e.src.tickets, "KW-12")
		return dropStatusError(http.StatusBadGateway)
	}
	if _, err := e.o.Cancel(ctx, "KW-12"); err == nil {
		t.Fatal("Cancel(Waiting with 502) = nil, want error")
	}

	if err := e.o.Reset("KW-12"); err == nil {
		t.Fatal("Reset while UnlabelPending is set = nil, want error")
	}
	rec := e.want(t, store.Waiting)
	if !rec.CancelPending || rec.UnlabelPending != unlabelTrigger {
		t.Fatalf("after refused Reset = %+v, want CancelPending and UnlabelPending preserved", rec)
	}

	// While the label remains gone on source, Tick keeps the barrier and Reset still refuses.
	e.tick(t)
	if err := e.o.Reset("KW-12"); err == nil {
		t.Fatal("Reset while remote label stays gone = nil, want error")
	}
	rec = e.want(t, store.Waiting)
	if !rec.CancelPending || rec.UnlabelPending != unlabelTrigger {
		t.Fatalf("after Tick + refused Reset = %+v, want CancelPending and UnlabelPending preserved", rec)
	}

	// Even when source shows the trigger label intact, Tick keeps the barrier and
	// Reset still refuses until Cancel retries and confirms completion.
	e.src.tickets["KW-12"] = tk
	e.tick(t)
	rec = e.want(t, store.Waiting)
	if !rec.CancelPending || rec.UnlabelPending != unlabelTrigger {
		t.Fatalf("after Tick with label intact = %+v, want barrier preserved", rec)
	}
	if err := e.o.Reset("KW-12"); err == nil {
		t.Fatal("Reset after Get-only Tick = nil, want error")
	}
	hookSrc.onUnlabel = nil
	if _, err := e.o.Cancel(ctx, "KW-12"); err != nil {
		t.Fatalf("retry Cancel(KW-12) = %v", err)
	}
	rec = e.want(t, store.Closed)
	if rec.CancelPending || rec.UnlabelPending != "" {
		t.Fatalf("after retry Cancel close = %+v, want flags cleared", rec)
	}

	// A pre-change rejection (403) rolls back CancelPending and UnlabelPending
	// so Reset succeeds cleanly.
	e.src.tickets["KW-13"] = tickets.Ticket{Source: "jira", Key: "KW-13", Repo: "kodalitywasm", Labels: []string{"AGY"}, Title: "Pre-change reject"}
	if err := e.table.Put(store.Record{ID: "KW-13", State: store.Waiting, Source: "jira", Ticket: e.src.tickets["KW-13"]}); err != nil {
		t.Fatal(err)
	}
	hookSrc.onUnlabel = func(context.Context, string) error {
		return dropStatusError(http.StatusForbidden)
	}
	if _, err := e.o.Cancel(ctx, "KW-13"); err == nil {
		t.Fatal("Cancel(Waiting with 403) = nil, want error")
	}
	if err := e.o.Reset("KW-13"); err != nil {
		t.Fatalf("Reset after pre-change 403 Cancel = %v", err)
	}
	if got13, _, _ := e.table.Get("KW-13"); got13.State != store.Found || got13.CancelPending || got13.UnlabelPending != "" {
		t.Fatalf("KW-13 after Reset = %+v, want Found with cleared flags", got13)
	}

	// Non-ticket record clears any stale UnlabelPending in settlePendingCancel.
	sched := store.Record{ID: "sched-nightly-1", State: store.Waiting, Source: "schedule:nightly", CancelPending: true, UnlabelPending: unlabelTrigger}
	if settled, err := e.o.settlePendingCancel(&sched); err != nil || !settled || sched.CancelPending || sched.UnlabelPending != "" {
		t.Fatalf("settlePendingCancel(schedule) = (%v, %v, %+v)", settled, err, sched)
	}
}

func TestAdoptAndFindRecordPartialTableListError(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	otherRec := store.Record{
		ID:     "OTHER-1",
		State:  store.Published,
		Source: "github-pr:kodalitywasm",
		PR:     7,
		Ticket: tickets.Ticket{Source: task.SourceGitHubPR, Key: "o/r#7", Repo: "kodalitywasm"},
	}
	if err := e.table.Put(otherRec); err != nil {
		t.Fatal(err)
	}
	kwRec := store.Record{
		ID:     "KW-12",
		State:  store.Published,
		Source: "jira",
		PR:     42,
		Ticket: tickets.Ticket{Source: "jira", Key: "KW-12", Repo: "kodalitywasm"},
	}
	if err := e.table.Put(kwRec); err != nil {
		t.Fatal(err)
	}
	pt := &partialListTable{Table: e.table, hideID: "KW-12", listErr: errors.New("corrupt kw-12.json")}
	e.o.Table = pt

	// Adopt must refuse to proceed on a partial Table.List() error (even when len(recs) > 0).
	if _, err := e.o.Adopt(ctx, "o/r#42"); err == nil || !strings.Contains(err.Error(), "corrupt kw-12.json") {
		t.Fatalf("Adopt(o/r#42) on partial List error = %v, want corrupt kw-12.json", err)
	}
	if len(e.gh.adoptedCalls) != 0 {
		t.Fatalf("Adopt called GitHub despite partial Table.List error: %v", e.gh.adoptedCalls)
	}
	if recs, err := e.table.List(); err != nil || len(recs) != 2 {
		t.Fatalf("table.List() = len:%d err:%v, want 2 records with no duplicate", len(recs), err)
	}

	// findRecord, Cancel, and Drop must surface the Table.List() error when missing from partial results.
	if _, ok, err := e.o.findRecord("o/r#42"); ok || err == nil || !strings.Contains(err.Error(), "corrupt kw-12.json") {
		t.Fatalf("findRecord(o/r#42) = (ok=%v, err=%v), want false + corrupt kw-12.json", ok, err)
	}
	if _, err := e.o.Cancel(ctx, "o/r#42"); err == nil || !strings.Contains(err.Error(), "corrupt kw-12.json") || strings.Contains(err.Error(), "no record") {
		t.Fatalf("Cancel(o/r#42) = %v, want Table.List error instead of no record", err)
	}
	if _, err := e.o.Drop(ctx, "o/r#42"); err == nil || !strings.Contains(err.Error(), "corrupt kw-12.json") || strings.Contains(err.Error(), "no record") {
		t.Fatalf("Drop(o/r#42) = %v, want Table.List error instead of no record", err)
	}
	if _, err := e.o.Cancel(ctx, "MISSING-99"); err == nil || !strings.Contains(err.Error(), "corrupt kw-12.json") || strings.Contains(err.Error(), "no record") {
		t.Fatalf("Cancel(MISSING-99) = %v, want Table.List error instead of no record", err)
	}

	// findRecord still returns a match when present in partial results.
	got, ok, err := e.o.findRecord("o/r#7")
	if err != nil || !ok || got.ID != "OTHER-1" {
		t.Fatalf("findRecord(o/r#7) = (%+v, %v, %v), want OTHER-1, true, nil", got, ok, err)
	}
}
