package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
	"github.com/jkjamies/agy-sdlc/internal/planner/planner"
	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/publisher/flow"
)

func TestContinueResumesFromSavedPatchPreservingPlanAndDiscussionWithoutReapproval(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.o.PickedUp = true
	e.o.NeedsApproval = func(store.Record) bool { return true }
	e.o.Planner = fixedPlanner("1. Edit parser\n2. Add unit test")
	patchOK := false
	e.o.HasPatch = func(tk task.Task) error {
		if !patchOK {
			return fmt.Errorf("%s's last run left no saved patch; use retry to start over", tk.ID)
		}
		return nil
	}

	e.tick(t) // Found -> Triaged
	e.tick(t) // Triaged -> Planned
	e.tick(t) // Planned -> Approval (asks once)
	rec := e.want(t, store.Approval)
	rec.Discussion = []string{"Questions asked:\n1. Strict mode?\n\nOwner's reply:\nYes, strict."}
	rec.ApprovedLocally = true
	if err := e.table.Put(rec); err != nil {
		t.Fatal(err)
	}
	e.tick(t) // Approval -> Queued (posts pickup note #2)
	firstQueued := e.want(t, store.Queued)
	if firstQueued.Task.Resume || firstQueued.Task.Context == nil || !slices.ContainsFunc(firstQueued.Task.Context.Items, ctxbundle.IsDiscussionItem) {
		t.Fatalf("first task = %+v", firstQueued.Task)
	}
	e.uses("KW-12", 750_000, 1)
	e.work(t, task.NeedsHuman, "the change still failed verification after 2 fix rounds")
	e.tick(t) // Queued -> Waiting (posts handoff note #3)
	waiting := e.want(t, store.Waiting)
	commentsBefore := len(e.src.comments)

	// Rejects missing saved patch with a retry hint, and CanContinue agrees.
	if e.o.CanContinue(waiting) {
		t.Fatal("CanContinue without saved patch = true")
	}
	if err := e.o.Continue("KW-12"); err == nil || !strings.Contains(err.Error(), "use retry") {
		t.Fatalf("Continue without saved patch = %v", err)
	}

	// With a saved patch present, Continue preserves Plan and Discussion, skips
	// re-approval and duplicate pickup comments, and dispatches Task.Resume = true.
	patchOK = true
	if !e.o.CanContinue(waiting) {
		t.Fatal("CanContinue with saved patch = false")
	}
	if err := e.o.Continue("kw-12"); err != nil {
		t.Fatalf("Continue: %v", err)
	}
	planned := e.want(t, store.Planned)
	if !planned.Resume || planned.Reason != "continued by the owner" || planned.Plan == "" || len(planned.Discussion) != 1 || planned.Attempts != 0 || planned.Tokens != 0 {
		t.Fatalf("after Continue: %+v", planned)
	}

	e.tick(t) // Planned -> Queued directly (no Approval, no new ticket comment)
	queued := e.want(t, store.Queued)
	if !queued.Task.Resume || queued.Task.Plan != planned.Plan || queued.Task.Context == nil || !slices.ContainsFunc(queued.Task.Context.Items, ctxbundle.IsDiscussionItem) || queued.Reason != "handed to the worker, continuing from the last run's patch" {
		t.Fatalf("continued task = %+v, reason = %q", queued.Task, queued.Reason)
	}
	if len(e.src.comments) != commentsBefore {
		t.Fatalf("Continue posted duplicate ticket comments: got %d, want %d (%v)", len(e.src.comments), commentsBefore, e.src.comments)
	}
	n := len(queued.History)
	if n < 2 || queued.History[n-2].Why == queued.History[n-1].Why {
		t.Fatalf("expected distinct history reasons on Continue -> Queued: %+v", queued.History)
	}

	// Transient worker failure retries with Task.Resume preserved; plain Retry clears Resume.
	e.work(t, task.Failed, "ssh connection reset")
	e.tick(t)
	retriedAuto := e.want(t, store.Queued)
	if !retriedAuto.Task.Resume || retriedAuto.Attempts != 2 {
		t.Fatalf("auto-retry of continued task = %+v, attempts=%d", retriedAuto.Task, retriedAuto.Attempts)
	}
	e.work(t, task.NeedsHuman, "stopped again")
	e.tick(t)
	waitingAgain := e.want(t, store.Waiting)
	if waitingAgain.Resume {
		t.Fatalf("Waiting record still had Resume=true: %+v", waitingAgain)
	}

	// Plain Retry clears Resume and Task.Resume even if Continue was called first, keeping Plan/Discussion in Planned; Reset wipes to Found.
	if err := e.o.Continue("KW-12"); err != nil {
		t.Fatal(err)
	}
	paused := e.record(t)
	paused.Move(store.Waiting, "paused", e.o.Now())
	if err := e.table.Put(paused); err != nil {
		t.Fatal(err)
	}
	if err := e.o.Retry("KW-12"); err != nil {
		t.Fatalf("Retry: %v", err)
	}
	kept := e.want(t, store.Planned)
	if kept.Resume || kept.Task.Resume || !kept.KeepPlan || kept.Plan == "" || len(kept.Discussion) != 1 {
		t.Fatalf("Retry left Resume or dropped plan: %+v", kept)
	}
	if err := e.table.Put(paused); err != nil {
		t.Fatal(err)
	}
	if err := e.o.Reset("KW-12"); err != nil {
		t.Fatalf("Reset: %v", err)
	}
	fresh := e.want(t, store.Found)
	if fresh.Resume || fresh.KeepPlan || fresh.Task.ID != "" || fresh.Plan != "" || len(fresh.Discussion) != 0 {
		t.Fatalf("Reset left stale fields: %+v", fresh)
	}

	// Guard checks: non-Waiting, open PR, pruned outputs, stale scope, missing hook, unknown ID.
	if e.o.CanContinue(fresh) {
		t.Fatal("CanContinue on Found = true")
	}
	if err := e.o.Continue("KW-12"); err == nil || !strings.Contains(err.Error(), "only a record waiting") {
		t.Fatalf("Continue on Found = %v", err)
	}
	if err := e.o.Continue("NOPE-1"); err == nil {
		t.Fatal("Continue on missing record = nil")
	}
	withPR := paused
	withPR.State, withPR.PR = store.Waiting, 7
	_ = e.table.Put(withPR)
	if e.o.CanContinue(withPR) {
		t.Fatal("CanContinue with PR = true")
	}
	if err := e.o.Continue("KW-12"); err == nil || !strings.Contains(err.Error(), "pull request #7") {
		t.Fatalf("Continue with PR = %v", err)
	}
	prunedRec := paused
	prunedRec.State, prunedRec.PR, prunedRec.Pruned = store.Waiting, 0, true
	_ = e.table.Put(prunedRec)
	if e.o.CanContinue(prunedRec) {
		t.Fatal("CanContinue when pruned = true")
	}
	if err := e.o.Continue("KW-12"); err == nil || !strings.Contains(err.Error(), "pruned") {
		t.Fatalf("Continue when pruned = %v", err)
	}
	staleScope := paused
	staleScope.State, staleScope.PR, staleScope.Pruned = store.Waiting, 0, false
	staleScope.Task.Repo = "otherrepo"
	if e.o.CanContinue(staleScope) {
		t.Fatal("CanContinue with stale Task scope = true")
	}
	noPatchHook := paused
	noPatchHook.State, noPatchHook.PR, noPatchHook.Pruned = store.Waiting, 0, false
	_ = e.table.Put(noPatchHook)
	e.o.HasPatch = nil
	if e.o.CanContinue(noPatchHook) {
		t.Fatal("CanContinue without HasPatch hook = true")
	}
	if err := e.o.Continue("KW-12"); err == nil || !strings.Contains(err.Error(), "use retry") {
		t.Fatalf("Continue without HasPatch hook = %v", err)
	}
}

func TestCanContinueChecksOnDiskSavedPatchAndScope(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	outputs := t.TempDir()
	dirs := flow.Dirs{Outputs: layout.Layout{State: outputs}}
	var calls int
	e.o.HasPatch = func(tk task.Task) error {
		calls++
		return dirs.HasPatch(tk)
	}

	e.tick(t) // Found -> Triaged
	e.tick(t) // Triaged -> Planned
	e.tick(t) // Planned -> Queued
	dispatched := e.work(t, task.NeedsHuman, "credential in the change: src/a.test.ts (GitHub token)")
	e.tick(t) // Queued -> Waiting
	waiting := e.want(t, store.Waiting)

	// No out/ directory yet -> false.
	if e.o.CanContinue(waiting) {
		t.Fatal("CanContinue without outputs = true")
	}

	// Unrecovered credential stop writes result.json with empty Patch and no change.patch -> false.
	outDir := filepath.Join(outputs, strings.ToLower(dispatched.ID), "out")
	if err := os.MkdirAll(outDir, 0o700); err != nil {
		t.Fatal(err)
	}
	resBytes, err := json.Marshal(task.Result{
		TaskID:  dispatched.ID,
		Repo:    dispatched.Repo,
		Ticket:  dispatched.Ticket,
		Outcome: task.NeedsHuman,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outDir, "result.json"), resBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if e.o.CanContinue(waiting) {
		t.Fatal("CanContinue without change.patch = true")
	}

	// Valid result.json + change.patch for current scope -> true.
	resBytes, err = json.Marshal(task.Result{
		TaskID:  dispatched.ID,
		Repo:    dispatched.Repo,
		Ticket:  dispatched.Ticket,
		Outcome: task.NeedsHuman,
		Patch:   "change.patch",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outDir, "result.json"), resBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outDir, "change.patch"), []byte("diff --git a/a.go b/a.go\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !e.o.CanContinue(waiting) {
		t.Fatal("CanContinue with valid change.patch = false")
	}

	// Stale on-disk result.json scope (e.g. edited ticket title) -> false.
	staleTicket := dispatched.Ticket
	staleTicket.Title = "Earlier title"
	resBytes, err = json.Marshal(task.Result{
		TaskID:  dispatched.ID,
		Repo:    dispatched.Repo,
		Ticket:  staleTicket,
		Outcome: task.NeedsHuman,
		Patch:   "change.patch",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outDir, "result.json"), resBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if e.o.CanContinue(waiting) {
		t.Fatal("CanContinue with stale on-disk result scope = true")
	}

	// In-memory preconditions short-circuit before calling HasPatch.
	callsBefore := calls
	staleRec := waiting
	staleRec.Task = task.Task{}
	if e.o.CanContinue(staleRec) || calls != callsBefore {
		t.Fatalf("CanContinue with empty Task called HasPatch (%d -> %d)", callsBefore, calls)
	}
}

type errPlanner struct {
	err error
}

func (p errPlanner) Plan(context.Context, planner.Input) (string, error) { return "", p.err }

func TestContinueRevalidatesTicketBeforeDispatching(t *testing.T) {
	t.Parallel()
	// 1. Ticket edited (and moved to another repo) after Continue: clears Resume,
	//    stale Plan, stale Task scope, and repo-bound Discussion, and rejects the
	//    earlier scope's checkpoint if planning subsequently stops in Waiting.
	e := newEnv(t)
	e.o.NeedsApproval = func(store.Record) bool { return true }
	e.o.Planner = fixedPlanner("Old plan")
	var savedScope task.Task
	e.o.HasPatch = func(tk task.Task) error {
		if !sameTaskScope(savedScope, tk) {
			return fmt.Errorf("%s's saved patch is from an earlier repository or ticket scope; use retry to start over", tk.ID)
		}
		return nil
	}

	toApproval(t, e)
	rec := e.record(t)
	rec.Discussion = []string{"Questions asked:\n1. Repo?\n\nOwner's reply:\nkodalitywasm."}
	rec.ApprovedLocally = true
	if err := e.table.Put(rec); err != nil {
		t.Fatal(err)
	}
	e.tick(t) // Approval -> Queued
	savedScope = e.work(t, task.NeedsHuman, "stopped with partial patch")
	e.tick(t) // Queued -> Waiting
	e.want(t, store.Waiting)

	if err := e.o.Continue("KW-12"); err != nil {
		t.Fatalf("Continue: %v", err)
	}
	tk := e.src.tickets["KW-12"]
	tk.Title = "Add lastmod and sitemap index"
	tk.Repo = "otherrepo"
	tk.Repos = []string{"otherrepo"}
	e.src.tickets["KW-12"] = tk

	e.tick(t)
	replanned := e.want(t, store.Found)
	pending, err := e.q.Pending("KW-12")
	if err != nil || pending || replanned.Resume || replanned.Task.ID != "" || replanned.Plan != "" || len(replanned.Discussion) != 0 || replanned.Replans != 1 {
		t.Fatalf("after ticket edit before continue: pending=%v (%v) rec=%+v", pending, err, replanned)
	}

	// If planning fails into Waiting in the new scope, the earlier scope's
	// checkpoint cannot pass Continue or be queued.
	e.tick(t) // Found -> Triaged (rec.Ticket is now otherrepo)
	e.o.Planner = errPlanner{err: errors.New("planner down")}
	for range stepFailures {
		if perr := e.o.Tick(ctx); perr == nil {
			t.Fatal("expected planning failure")
		}
	}
	planFailed := e.want(t, store.Waiting)
	if err := e.o.Continue("KW-12"); err == nil || !strings.Contains(err.Error(), "earlier repository or ticket scope") {
		t.Fatalf("Continue after scope change and failed planning = %v", err)
	}
	forced := planFailed
	forced.State = store.Planned
	forced.Resume = true
	if err := e.table.Put(forced); err != nil {
		t.Fatal(err)
	}
	e.tick(t)
	blockedResume := e.want(t, store.Waiting)
	forcedPending, err := e.q.Pending("KW-12")
	if err != nil || forcedPending || blockedResume.Resume || !strings.Contains(blockedResume.Reason, "earlier repository or ticket scope") {
		t.Fatalf("resumePlanned with stale checkpoint: pending=%v (%v) rec=%+v", forcedPending, err, blockedResume)
	}

	// Retry in the new scope replans, asks for fresh approval, and produces a
	// new checkpoint scoped to otherrepo.
	e.o.Planner = fixedPlanner("Updated plan for edited ticket")
	if err := e.o.Retry("KW-12"); err != nil {
		t.Fatal(err)
	}
	e.src.postedAt = e.src.postedAt.Add(time.Hour)
	for range 3 {
		e.tick(t)
	}
	reasked := e.want(t, store.Approval)
	if reasked.Plan != "Updated plan for edited ticket" || reasked.Ticket.Title != tk.Title || reasked.Ticket.Repo != "otherrepo" {
		t.Fatalf("reasked after edit = %+v", reasked)
	}
	reasked.ApprovedLocally = true
	if err := e.table.Put(reasked); err != nil {
		t.Fatal(err)
	}
	e.tick(t)
	savedScope = e.work(t, task.NeedsHuman, "stopped in otherrepo")
	e.tick(t)
	e.want(t, store.Waiting)

	// 2. Ticket edited past maxReplans stops for a person and invalidates the old checkpoint.
	capped := e.record(t)
	capped.Replans = maxReplans
	if err := e.table.Put(capped); err != nil {
		t.Fatal(err)
	}
	if err := e.o.Continue("KW-12"); err != nil {
		t.Fatalf("Continue at cap: %v", err)
	}
	tk.Body = "Changed yet again."
	e.src.tickets["KW-12"] = tk
	e.tick(t)
	stopped := e.want(t, store.Waiting)
	if stopped.Resume || stopped.Task.ID != "" || stopped.Ticket.Body != tk.Body || !strings.Contains(stopped.Reason, "changed 5 times before continuing") {
		t.Fatalf("stopped after maxReplans = %+v", stopped)
	}
	if err := e.o.Continue("KW-12"); err == nil || !strings.Contains(err.Error(), "earlier repository or ticket scope") {
		t.Fatalf("Continue after maxReplans scope change = %v", err)
	}

	// 3. Adding a secondary repository to t.Repos while t.Repo stays the same marks
	//    the ticket changed, routes through Found, and spawns the sibling record.
	eRepos := newEnv(t)
	eRepos.o.NeedsApproval = func(store.Record) bool { return true }
	eRepos.o.Planner = fixedPlanner("Single-repo plan")
	var reposScope task.Task
	eRepos.o.HasPatch = func(tk task.Task) error {
		if !sameTaskScope(reposScope, tk) {
			return fmt.Errorf("%s's saved patch is from an earlier repository or ticket scope; use retry to start over", tk.ID)
		}
		return nil
	}
	toApproval(t, eRepos)
	reposRec := eRepos.record(t)
	reposRec.Discussion = []string{"Keep backward compatibility."}
	reposRec.ApprovedLocally = true
	if err := eRepos.table.Put(reposRec); err != nil {
		t.Fatal(err)
	}
	eRepos.tick(t)
	reposScope = eRepos.work(t, task.NeedsHuman, "partial patch")
	eRepos.tick(t)
	eRepos.want(t, store.Waiting)
	if err := eRepos.o.Continue("KW-12"); err != nil {
		t.Fatalf("Continue before adding repo: %v", err)
	}
	multiTk := eRepos.src.tickets["KW-12"]
	multiTk.Repos = []string{"kodalitywasm", "other"}
	eRepos.src.tickets["KW-12"] = multiTk
	eRepos.tick(t)
	afterRepoAdd := eRepos.want(t, store.Found)
	multiPending, err := eRepos.q.Pending("KW-12")
	if err != nil || multiPending || afterRepoAdd.Resume || len(afterRepoAdd.Discussion) != 1 {
		t.Fatalf("after adding secondary repo: pending=%v (%v) rec=%+v", multiPending, err, afterRepoAdd)
	}
	eRepos.src.postedAt = eRepos.src.postedAt.Add(time.Hour)
	for range 3 {
		eRepos.tick(t)
	}
	eRepos.want(t, store.Approval)
	childRec, childOK, err := eRepos.table.Get(RecordIDForRepo(multiTk, "other"))
	if err != nil || !childOK || childRec.Ticket.Repo != "other" {
		t.Fatalf("child repo record = %+v, ok=%v, err=%v", childRec, childOK, err)
	}
	// Once the child record exists, subsequent passes in Approval do not re-trigger replans.
	eRepos.tick(t)
	if steady := eRepos.want(t, store.Approval); steady.Replans != 1 {
		t.Fatalf("unexpected replan loop after spawning child repo: %+v", steady)
	}

	// 4. Transient reread failure retries cleanly, and persistent failure stops for a person with Resume cleared.
	e2 := newEnv(t)
	e2.o.HasPatch = func(task.Task) error { return nil }
	for range 3 {
		e2.tick(t)
	}
	e2.work(t, task.NeedsHuman, "stopped")
	e2.tick(t)
	e2.want(t, store.Waiting)
	if err := e2.o.Continue("KW-12"); err != nil {
		t.Fatal(err)
	}
	e2.o.Sources = func(context.Context) ([]tickets.Source, error) { return nil, errors.New("jira down") }
	if err := e2.o.Tick(ctx); err == nil {
		t.Fatal("expected reread error while source is down")
	}
	stillPlanned := e2.want(t, store.Planned)
	if !stillPlanned.Resume || stillPlanned.Failures != 1 {
		t.Fatalf("after 1st reread failure = %+v", stillPlanned)
	}
	for range approvalFailures - 1 {
		if err := e2.o.Tick(ctx); err == nil {
			t.Fatal("expected reread error while source stays down")
		}
	}
	readStopped := e2.want(t, store.Waiting)
	wantReadFail := fmt.Sprintf("reading the ticket failed %d times", approvalFailures)
	if readStopped.Resume || !strings.Contains(readStopped.Reason, wantReadFail) {
		t.Fatalf("after %d reread failures = %+v", approvalFailures, readStopped)
	}

	// 5. Ticket that no longer qualifies closes without dispatching.
	e2.o.Sources = func(context.Context) ([]tickets.Source, error) { return []tickets.Source{e2.src}, nil }
	if err := e2.o.Continue("KW-12"); err != nil {
		t.Fatal(err)
	}
	delete(e2.src.tickets, "KW-12")
	e2.tick(t)
	closedRec := e2.want(t, store.Closed)
	closedPending, err := e2.q.Pending("KW-12")
	if err != nil || closedPending || closedRec.Resume || closedRec.Task.Resume || closedRec.Reason != "the ticket no longer qualifies" {
		t.Fatalf("closed continued record = %+v, pending=%v (%v)", closedRec, closedPending, err)
	}

	// 6. Scheduled prompt record has no external ticket source and dispatches directly on Continue.
	e3 := newEnv(t)
	e3.src.tickets = nil
	e3.o.HasPatch = func(task.Task) error { return nil }
	e3.o.BranchExists = func(context.Context, string, string) (bool, error) { return false, nil }
	sched := Schedule{ID: "nightly", Repo: "kodalitywasm", Title: "Sync docs", Prompt: "Update docs.", Cadence: CadenceOnce}
	schedRec := newScheduleRecord(sched, "SCHED-nightly-1", e3.o.Now(), "scheduled prompt (once)")
	if err := e3.table.Put(schedRec); err != nil {
		t.Fatal(err)
	}
	e3.tick(t) // Found -> Queued
	e3.work(t, task.NeedsHuman, "stopped")
	e3.tick(t) // Queued -> Waiting
	if err := e3.o.Continue("SCHED-nightly-1"); err != nil {
		t.Fatalf("Continue schedule: %v", err)
	}
	e3.tick(t) // Planned -> Queued without ticket reread
	gotSched, ok, err := e3.table.Get("SCHED-nightly-1")
	if err != nil || !ok || gotSched.State != store.Queued || !gotSched.Task.Resume {
		t.Fatalf("continued schedule = %+v, ok=%v, err=%v", gotSched, ok, err)
	}

	// 7. A transient HasPatch failure in resumePlanned keeps rec.Task so Continue can resume once readable.
	e3.work(t, task.NeedsHuman, "stopped again")
	e3.tick(t) // Queued -> Waiting
	if err := e3.o.Continue("SCHED-nightly-1"); err != nil {
		t.Fatalf("Continue schedule 2: %v", err)
	}
	e3.o.HasPatch = func(task.Task) error { return errors.New("saved patch could not be opened") }
	e3.tick(t) // Planned -> Waiting on HasPatch error
	patchStopped, ok, err := e3.table.Get("SCHED-nightly-1")
	if err != nil || !ok || patchStopped.State != store.Waiting || patchStopped.Resume || patchStopped.Task.ID != "SCHED-nightly-1" {
		t.Fatalf("after HasPatch error in resumePlanned = %+v, ok=%v, err=%v", patchStopped, ok, err)
	}
	e3.o.HasPatch = func(task.Task) error { return nil }
	if err := e3.o.Continue("SCHED-nightly-1"); err != nil {
		t.Fatalf("Continue after HasPatch recovered: %v", err)
	}
	e3.tick(t) // Planned -> Queued
	recoveredSched, ok, err := e3.table.Get("SCHED-nightly-1")
	if err != nil || !ok || recoveredSched.State != store.Queued || !recoveredSched.Task.Resume {
		t.Fatalf("recovered schedule = %+v, ok=%v, err=%v", recoveredSched, ok, err)
	}
}

func TestContinuePreservesRemoteCheckpointAndSkipsStaleCountingOnResumedFailures(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.q.Lock = &sync.Mutex{}
	e.o.Queue = e.q
	outputs := t.TempDir()
	dirs := flow.Dirs{Outputs: layout.Layout{State: outputs}, Own: t.TempDir()}
	e.o.Results = dirs.Result
	e.o.HasPatch = dirs.HasPatch

	sockDir, err := os.MkdirTemp("/tmp", "agyo-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(sockDir) })
	sock := filepath.Join(sockDir, "worker.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := (&queue.Server{Queue: e.q, Outputs: outputs}).HTTPServer()
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	remote := queue.Remote{Socket: sock}

	for range 3 {
		e.tick(t)
	}
	it, claim1, ok, err := remote.Claim()
	if err != nil || !ok {
		t.Fatalf("remote.Claim(1) = %v, %v", ok, err)
	}
	seedDir := t.TempDir()
	seedResult := task.Result{
		TaskID:      it.Task.ID,
		Repo:        it.Task.Repo,
		Ticket:      it.Task.Ticket,
		Outcome:     task.NeedsHuman,
		Reason:      "stopped at round cap",
		Patch:       "change.patch",
		TotalTokens: 120000,
		ReviewsUsed: 1,
		FinishedAt:  e.o.Now(),
		Rounds:      []task.Round{{N: 1, Usage: task.Usage{Input: 100000, Output: 20000}}},
	}
	seedBytes, err := json.Marshal(seedResult)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(seedDir, "result.json"), seedBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	const savedPatch = "diff --git a/a.txt b/a.txt\nnew file mode 100644\n--- /dev/null\n+++ b/a.txt\n@@ -0,0 +1 @@\n+checkpoint\n"
	if err := os.WriteFile(filepath.Join(seedDir, "change.patch"), []byte(savedPatch), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := remote.Finish(claim1, queue.Done{TaskID: it.Task.ID, Outcome: task.NeedsHuman, Reason: "stopped at round cap", Finished: e.o.Now()}, seedDir); err != nil {
		t.Fatalf("remote.Finish(seed) = %v", err)
	}
	e.tick(t)
	afterSeed := e.want(t, store.Waiting)
	if afterSeed.Tokens != 120000 || afterSeed.Reviews != 1 || len(afterSeed.Runs) != 1 {
		t.Fatalf("after seed run = %+v", afterSeed)
	}

	// Simulate an uncounted manual checkpoint (CountedAt zero) before Continue,
	// so any missing KeepOutputs guard in count would double-count seedResult.
	afterSeed.CountedAt = time.Time{}
	if err := e.table.Put(afterSeed); err != nil {
		t.Fatal(err)
	}
	if err := e.o.Continue("KW-12"); err != nil {
		t.Fatalf("Continue(1): %v", err)
	}
	e.tick(t) // Planned -> Queued (attempt 1)

	// Exhaust all 3 resumed attempts with empty-output execution failures over
	// the remote socket (KeepOutputs: true). Continue reset rec.Tokens and
	// rec.Reviews to 0 for the resumed budget, and count's KeepOutputs guard
	// keeps the uncounted seedResult (120000 tokens, 1 review) from being
	// counted on any of these empty-output reports.
	for attempt := 1; attempt <= e.o.maxAttempts(); attempt++ {
		resumedIt, claimN, claimed, cerr := remote.Claim()
		if cerr != nil || !claimed || !resumedIt.Task.Resume {
			t.Fatalf("attempt %d Claim = %+v, claimed=%v, err=%v", attempt, resumedIt, claimed, cerr)
		}
		doneAttempt := queue.Done{
			TaskID: resumedIt.Task.ID, Outcome: task.Failed, Reason: "all 8 agent slots are busy",
			Finished: e.o.Now(), KeepOutputs: true,
		}
		if ferr := remote.Finish(claimN, doneAttempt, ""); ferr != nil {
			t.Fatalf("attempt %d Finish = %v", attempt, ferr)
		}
		e.tick(t)
	}

	exhausted := e.want(t, store.Waiting)
	if exhausted.Tokens != 0 || exhausted.Reviews != 0 || len(exhausted.Runs) != 1 || !exhausted.CountedAt.IsZero() {
		t.Fatalf("stale checkpoint was counted on KeepOutputs report: tokens=%d reviews=%d runs=%d countedAt=%v",
			exhausted.Tokens, exhausted.Reviews, len(exhausted.Runs), exhausted.CountedAt)
	}
	// Dirs.HasPatch still sees the preserved checkpoint, so Continue works again!
	if err := e.o.Continue("KW-12"); err != nil {
		t.Fatalf("Continue(2) after remote resumed failures: %v", err)
	}
	e.tick(t) // Planned -> Queued

	// A resumed checkpoint rejection (NeedsHuman + KeepOutputs) likewise keeps
	// the orchestrator's saved patch without counting the prior result.
	rejIt, claimRej, ok, err := remote.Claim()
	if err != nil || !ok || !rejIt.Task.Resume {
		t.Fatalf("Claim(rej) = %+v, %v, %v", rejIt, ok, err)
	}
	doneRej := queue.Done{
		TaskID: rejIt.Task.ID, Outcome: task.NeedsHuman, Reason: "saved patch unavailable: transient read failure",
		Finished: e.o.Now(), KeepOutputs: true,
	}
	if err := remote.Finish(claimRej, doneRej, ""); err != nil {
		t.Fatalf("Finish(rej) = %v", err)
	}
	e.tick(t)
	afterRej := e.want(t, store.Waiting)
	if afterRej.Tokens != 0 || afterRej.Reviews != 0 || len(afterRej.Runs) != 1 || !afterRej.CountedAt.IsZero() {
		t.Fatalf("after rejection = %+v", afterRej)
	}
	if err := e.o.Continue("KW-12"); err != nil {
		t.Fatalf("Continue(3) after remote checkpoint rejection: %v", err)
	}
}
