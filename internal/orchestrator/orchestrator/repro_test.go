package orchestrator

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
	"github.com/jkjamies/agy-sdlc/internal/planner/planner"
	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
	"github.com/jkjamies/agy-sdlc/internal/publisher/flow"
)

type reproTriager struct {
	tr Triage
}

func (r reproTriager) Triage(_ context.Context, _ planner.Input) (Triage, error) {
	return r.tr, nil
}

type reproCapturePlanner struct {
	inputs []planner.Input
}

func (p *reproCapturePlanner) Plan(_ context.Context, in planner.Input) (string, error) {
	p.inputs = append(p.inputs, in)
	return "Fix the blank password guard.", nil
}

func enableReproConfig(e *env, enabled bool) {
	e.o.Repos = func(name string) (repoconfig.Config, error) {
		return repoconfig.Config{
			Name:       name,
			CloneURL:   "https://github.com/o/r.git",
			BaseBranch: "main",
			Budget:     task.Budget{MaxTokens: 750_000},
			Spend:      e.spend,
			UIVerify: &repoconfig.UIVerifyConfig{
				Provider:      uiverify.ProviderMaestro,
				Platform:      uiverify.PlatformIOS,
				AppID:         "com.example.app",
				ReproduceBugs: enabled,
			},
		}, nil
	}
}

func TestReproFlowReproducedAdvancesToPlanAndCodingTask(t *testing.T) {
	e := newEnv(t)
	enableReproConfig(e, true)
	reproOut := t.TempDir()
	e.o.ReproDir = func(id string) string {
		if id == ReproTaskID("KW-12") {
			return reproOut
		}
		return ""
	}
	e.o.Triager = reproTriager{
		tr: Triage{
			Workable:     true,
			Kind:         "bugfix",
			Risk:         "medium",
			Reason:       "UI login freeze",
			NeedsUIRepro: true,
			ReproHypothesis: &uiverify.ReproHypothesis{
				SuspectedPath: "Login button",
				Steps:         []string{"Open Login", "Tap Sign In"},
			},
		},
	}
	pl := &reproCapturePlanner{}
	e.o.Planner = pl

	// Tick 1: Found -> Triaged (saves NeedsUIRepro + Hypothesis).
	e.tick(t)
	rec := e.record(t)
	if rec.State != store.Triaged || rec.Repro == nil || !rec.Repro.Needed {
		t.Fatalf("after triage: state=%s repro=%+v", rec.State, rec.Repro)
	}

	// Tick 2: Triaged -> Reproducing (dispatches KindRepro on main).
	e.tick(t)
	rec = e.record(t)
	if rec.State != store.Reproducing || rec.Task.Kind != task.KindRepro || rec.Task.ID != "KW-12-repro" {
		t.Fatalf("after repro dispatch: state=%s task=%+v", rec.State, rec.Task)
	}
	if rec.Repro.Attempts != 1 {
		t.Fatalf("repro attempts = %d, want 1", rec.Repro.Attempts)
	}

	// Worker completes KindRepro with status=reproduced + ReplayConfirmedRed=true.
	it, claim, ok, err := e.q.Claim()
	if err != nil || !ok || it.Task.Kind != task.KindRepro {
		t.Fatalf("Claim repro = %+v, %v, %v", it.Task.Kind, ok, err)
	}
	flowYAML := "appId: com.example.app\n---\n- launchApp\n- tapOn: Sign In\n- assertVisible: Error\n"
	e.used[it.Task.ID] = task.Result{
		TaskID:       it.Task.ID,
		Issued:       it.Task.Issued,
		Outcome:      task.ReadyForPR,
		Mode:         "reproducing",
		ReproSeconds: 12.5,
		ReproUsage:   task.Usage{Input: 400, Output: 100},
		FinishedAt:   e.o.Now(),
		Repro: &uiverify.ReproResult{
			Provider:           uiverify.ProviderMaestro,
			Platform:           uiverify.PlatformIOS,
			Phase:              uiverify.PhaseRepro,
			Status:             uiverify.ReproStatusReproduced,
			BaseSHA:            "0123456789abcdef0123456789abcdef01234567",
			Summary:            "Reproduced freeze on main",
			Observed:           "Spinner froze indefinitely",
			StepsTried:         []string{"Launched app", "Tapped Sign In"},
			FlowPath:           "repro.yaml",
			FlowYAML:           flowYAML,
			ReplayConfirmedRed: true,
			Artifacts: uiverify.ArtifactManifest{
				Screenshots: []uiverify.ScreenshotMeta{{Path: "bug.png"}},
				Video:       "recording.mp4",
			},
		},
	}
	if err := e.q.Finish(claim, queue.Done{TaskID: it.Task.ID, Outcome: task.ReadyForPR, Reason: "reproduced"}); err != nil {
		t.Fatal(err)
	}

	// Tick 3: collect moves to Triaged (reproduced), stepTriaged runs Plan with BUG-REPRO + ReproDir -> Planned!
	e.tick(t)
	rec = e.record(t)
	if rec.State != store.Planned {
		t.Fatalf("after repro+plan: state=%s reason=%q", rec.State, rec.Reason)
	}
	if rec.Tokens != 500 || rec.Total.ReproSeconds != 12.5 {
		t.Fatalf("expected StageRepro spend tokens=500 & ReproSeconds=12.5, got tokens=%d sec=%v", rec.Tokens, rec.Total.ReproSeconds)
	}
	if len(pl.inputs) != 1 || pl.inputs[0].ReproFlow != flowYAML || pl.inputs[0].ReproDir != reproOut || len(pl.inputs[0].ReproScreenshots) != 1 {
		t.Fatalf("planner inputs = %+v", pl.inputs)
	}

	// Tick 4: Planned -> Queued coding task carrying ReproFlow/ReproSummary/ReproScreenshots.
	e.tick(t)
	rec = e.record(t)
	if rec.State != store.Queued || rec.Task.Kind != task.KindNew || rec.Task.ReproFlow != flowYAML || rec.Task.ReproSummary != "Reproduced freeze on main" || len(rec.Task.ReproScreenshots) != 1 {
		t.Fatalf("coding task = %+v", rec.Task)
	}
}

func TestNotReproducedPostsOnceNoLoopAndAutoRetriesOnUpdatesUpToCap(t *testing.T) {
	e := newEnv(t)
	enableReproConfig(e, true)
	postedAt := time.Date(2026, 10, 13, 12, 5, 0, 0, time.UTC)
	e.src.postedAt = postedAt
	e.o.Triager = reproTriager{
		tr: Triage{Workable: true, Kind: "bugfix", Risk: "medium", Reason: "UI bug", NeedsUIRepro: true},
	}
	e.o.Planner = &reproCapturePlanner{}

	var ctxBundle *ctxbundle.Bundle
	e.o.LoadContext = func(string) (*ctxbundle.Bundle, error) { return ctxBundle, nil }
	e.o.Hydrate = func(_ context.Context, _ store.Record, _ planner.HydrateScope) (*ctxbundle.Bundle, *StageRun, string, error) {
		return ctxBundle, nil, "hydrated", nil
	}

	finishNotReproduced := func() {
		it, claim, ok, err := e.q.Claim()
		if err != nil || !ok {
			t.Fatalf("Claim = %v, %v", ok, err)
		}
		e.used[it.Task.ID] = task.Result{
			TaskID:     it.Task.ID,
			Issued:     it.Task.Issued,
			Outcome:    task.NeedsHuman,
			FinishedAt: e.o.Now(),
			Repro: &uiverify.ReproResult{
				Status:     uiverify.ReproStatusNotReproduced,
				BaseSHA:    "0123456789abcdef",
				Summary:    "Could not trigger freeze on main",
				Observed:   "Login showed inline error normally",
				StepsTried: []string{"Opened Login", "Tapped Sign In"},
				Artifacts: uiverify.ArtifactManifest{
					Screenshots: []uiverify.ScreenshotMeta{{Path: "after.png"}},
					Video:       "recording.mp4",
				},
			},
		}
		if err := e.q.Finish(claim, queue.Done{TaskID: it.Task.ID, Outcome: task.NeedsHuman, Reason: "not reproduced"}); err != nil {
			t.Fatal(err)
		}
	}

	// Tick 1: Found -> Triaged; Tick 2: Triaged -> Reproducing (attempt 1).
	e.tick(t)
	e.tick(t)
	finishNotReproduced()

	// Tick 3: collect moves to Waiting; stepWaitingRepro posts the defused text-only comment ONCE.
	e.tick(t)
	rec := e.record(t)
	if rec.State != store.Waiting || rec.Repro.Status != uiverify.ReproStatusNotReproduced || rec.Repro.AskedAt.IsZero() {
		t.Fatalf("after not_reproduced: state=%s repro=%+v", rec.State, rec.Repro)
	}
	if len(e.src.comments) != 1 || !strings.Contains(e.src.comments[0], "cannot be reliably scanned for secrets") {
		t.Fatalf("comments = %q", e.src.comments)
	}

	// Tick 4: nothing changed -> MUST NOT loop or re-comment!
	e.tick(t)
	rec = e.record(t)
	if rec.State != store.Waiting || len(e.src.comments) != 1 || rec.Repro.Attempts != 1 {
		t.Fatalf("unexpected retry when nothing changed: state=%s comments=%d attempts=%d", rec.State, len(e.src.comments), rec.Repro.Attempts)
	}

	// Non-owner comment -> MUST NOT trigger auto-retry!
	e.src.remarks = append(e.src.remarks, tickets.Remark{ByOwner: false, Body: "me too", Created: postedAt.Add(time.Minute)})
	e.tick(t)
	if e.record(t).State != store.Waiting {
		t.Fatal("non-owner comment triggered auto-retry")
	}

	// Owner comment after AskedAt -> triggers auto-retry (attempt 2)!
	e.src.remarks = append(e.src.remarks, tickets.Remark{ByOwner: true, Body: "Try with Dark Mode enabled", Created: postedAt.Add(2 * time.Minute)})
	e.tick(t)
	if e.record(t).State != store.Triaged {
		t.Fatalf("owner comment did not trigger retry: state=%s", e.record(t).State)
	}
	// Tick 5: Triaged -> Reproducing (attempt 2).
	e.tick(t)
	if e.record(t).State != store.Reproducing || e.record(t).Repro.Attempts != 2 {
		t.Fatalf("attempt 2 state=%s attempts=%d", e.record(t).State, e.record(t).Repro.Attempts)
	}
	finishNotReproduced()
	e.src.postedAt = postedAt.Add(10 * time.Minute)
	e.tick(t) // Waiting + post comment #2.

	// Even with another owner comment, cap maxAutoReproAttempts == 2 prevents a 3rd auto-retry.
	e.src.remarks = append(e.src.remarks, tickets.Remark{ByOwner: true, Body: "Try once more", Created: postedAt.Add(15 * time.Minute)})
	e.tick(t)
	if e.record(t).State != store.Waiting || e.record(t).Repro.Attempts != 2 {
		t.Fatalf("expected cap at 2 auto attempts, got state=%s attempts=%d", e.record(t).State, e.record(t).Repro.Attempts)
	}

	// Owner manual RetryRepro resets cap and moves to Triaged.
	if err := e.o.RetryRepro("KW-12"); err != nil {
		t.Fatalf("RetryRepro = %v", err)
	}
	rec = e.record(t)
	if rec.State != store.Triaged || rec.Repro.Attempts != 0 {
		t.Fatalf("after RetryRepro: state=%s attempts=%d", rec.State, rec.Repro.Attempts)
	}

	// Attachment update trigger test on a fresh not_reproduced hold.
	e.tick(t) // Reproducing (attempt 1)
	finishNotReproduced()
	e.src.postedAt = postedAt.Add(20 * time.Minute)
	e.tick(t) // Waiting + posted comment
	// Simulate updated attachment on Jira (Updated > AskedAt + new attachment in bundle).
	tk := e.src.tickets["KW-12"]
	tk.Updated = postedAt.Add(25 * time.Minute)
	e.src.tickets["KW-12"] = tk
	ctxBundle = &ctxbundle.Bundle{
		Version:     1,
		Attachments: []ctxbundle.Attachment{{Name: "01-new-shot.png", Kind: "image", Size: 512, SHA256: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}},
	}
	e.tick(t)
	if e.record(t).State != store.Triaged {
		t.Fatalf("attachment update did not trigger repro retry: state=%s", e.record(t).State)
	}
}

func TestUnverifiableHoldsLocallyWithoutCommentAndSkipReproAdvancesToPlan(t *testing.T) {
	e := newEnv(t)
	enableReproConfig(e, true)
	e.o.Triager = reproTriager{
		tr: Triage{Workable: true, Kind: "bugfix", Risk: "medium", Reason: "UI bug", NeedsUIRepro: true},
	}
	pl := &reproCapturePlanner{}
	e.o.Planner = pl

	e.tick(t) // Found -> Triaged
	e.tick(t) // Triaged -> Reproducing

	it, claim, ok, err := e.q.Claim()
	if err != nil || !ok {
		t.Fatalf("Claim = %v, %v", ok, err)
	}
	e.used[it.Task.ID] = task.Result{
		TaskID:     it.Task.ID,
		Issued:     it.Task.Issued,
		Outcome:    task.NeedsHuman,
		FinishedAt: e.o.Now(),
		Repro: &uiverify.ReproResult{
			Status:  uiverify.ReproStatusUnverifiable,
			Summary: "Simulator failed to boot",
		},
	}
	if err := e.q.Finish(claim, queue.Done{TaskID: it.Task.ID, Outcome: task.NeedsHuman, Reason: "unverifiable"}); err != nil {
		t.Fatal(err)
	}

	e.tick(t)
	rec := e.record(t)
	if rec.State != store.Waiting || rec.Repro.Status != uiverify.ReproStatusUnverifiable {
		t.Fatalf("unverifiable state=%s repro=%+v", rec.State, rec.Repro)
	}
	if len(e.src.comments) != 0 {
		t.Fatalf("unverifiable must not comment on ticket, got %q", e.src.comments)
	}

	// Owner clicks Plan without repro (SkipRepro) -> advances to Triaged -> Plan!
	if err := e.o.SkipRepro("KW-12"); err != nil {
		t.Fatalf("SkipRepro = %v", err)
	}
	e.tick(t)
	if e.record(t).State != store.Planned || len(pl.inputs) != 1 {
		t.Fatalf("after SkipRepro: state=%s planCalls=%d", e.record(t).State, len(pl.inputs))
	}

	// Error paths for RetryRepro / SkipRepro.
	if err := e.o.RetryRepro("MISSING"); err == nil {
		t.Error("RetryRepro(MISSING) succeeded")
	}
	if err := e.o.RetryRepro("KW-12"); err == nil {
		t.Error("RetryRepro on Planned succeeded")
	}
	if err := e.o.SkipRepro("MISSING"); err == nil {
		t.Error("SkipRepro(MISSING) succeeded")
	}
	if err := e.o.SkipRepro("KW-12"); err == nil {
		t.Error("SkipRepro on Planned succeeded")
	}
}

func TestStepReproducingTicketEditAndSkipWhileRunning(t *testing.T) {
	e := newEnv(t)
	enableReproConfig(e, true)
	e.o.Triager = reproTriager{
		tr: Triage{Workable: true, Kind: "bugfix", Risk: "medium", Reason: "UI bug", NeedsUIRepro: true},
	}
	e.o.Planner = &reproCapturePlanner{}

	e.tick(t) // Triaged
	e.tick(t) // Reproducing

	// Ticket edit while Reproducing cancels task and moves back to Found.
	tk := e.src.tickets["KW-12"]
	tk.Title = "Updated bug title"
	e.src.tickets["KW-12"] = tk
	e.tick(t)
	if e.record(t).State != store.Found || e.record(t).Repro != nil {
		t.Fatalf("after edit while reproducing: state=%s repro=%+v", e.record(t).State, e.record(t).Repro)
	}

	// Re-enter Reproducing and SkipRepro while actively Reproducing.
	e.tick(t) // Triaged
	e.tick(t) // Reproducing
	if err := e.o.SkipRepro("KW-12"); err != nil {
		t.Fatalf("SkipRepro while Reproducing = %v", err)
	}
	if e.record(t).State != store.Triaged || !e.record(t).Repro.Skipped {
		t.Fatalf("after SkipRepro while Reproducing: state=%s repro=%+v", e.record(t).State, e.record(t).Repro)
	}
}

func TestStepReproducingEdgeCasesAndQueueLoss(t *testing.T) {
	e := newEnv(t)
	enableReproConfig(e, true)
	e.o.MaxAttempts = 2
	e.o.Triager = reproTriager{
		tr: Triage{Workable: true, Kind: "bugfix", Risk: "medium", Reason: "UI bug", NeedsUIRepro: true},
	}
	e.o.Planner = &reproCapturePlanner{}

	e.tick(t) // Found -> Triaged
	e.tick(t) // Triaged -> Reproducing (task pending in queue, Attempts=1)

	// While task is still pending in queue, Tick leaves it in Reproducing.
	e.tick(t)
	if e.record(t).State != store.Reproducing {
		t.Fatalf("state while pending = %s", e.record(t).State)
	}

	// Simulate task lost from queue (remove pending file without writing a result): re-queues once, then hits maxAttempts -> unverifiable.
	dropQueued := func() {
		t.Helper()
		matches, err := filepath.Glob(filepath.Join(e.q.Root, "pending", "*"))
		if err != nil || len(matches) == 0 {
			t.Fatalf("expected pending queue file, got %v, %v", matches, err)
		}
		for _, m := range matches {
			if err := os.Remove(m); err != nil {
				t.Fatal(err)
			}
		}
	}
	dropQueued()
	e.tick(t) // Re-dispatched (Attempts=2)
	if e.record(t).State != store.Reproducing || e.record(t).Attempts != 2 {
		t.Fatalf("after 1st loss: state=%s attempts=%d", e.record(t).State, e.record(t).Attempts)
	}
	dropQueued()
	e.tick(t) // Exhausted maxAttempts -> Waiting (unverifiable)
	if rec := e.record(t); rec.State != store.Waiting || rec.Repro == nil || rec.Repro.Status != uiverify.ReproStatusUnverifiable {
		t.Fatalf("after maxAttempts loss: state=%s repro=%+v", rec.State, rec.Repro)
	}

	// RetryRepro -> Reproducing, then cancelled outcome in collect -> Waiting.
	if err := e.o.RetryRepro("KW-12"); err != nil {
		t.Fatal(err)
	}
	e.tick(t) // Triaged -> Reproducing
	it, claim, ok, err := e.q.Claim()
	if err != nil || !ok {
		t.Fatalf("Claim = %v, %v", ok, err)
	}
	if err := e.q.Finish(claim, queue.Done{TaskID: it.Task.ID, Outcome: task.Cancelled, Reason: "cancelled by owner"}); err != nil {
		t.Fatal(err)
	}
	e.tick(t)
	if rec := e.record(t); rec.State != store.Waiting || rec.Reason != "cancelled by owner" {
		t.Fatalf("after cancelled repro: state=%s reason=%q", rec.State, rec.Reason)
	}

	// Operator can immediately RetryRepro after a cancelled reproduction without rewriting state.
	if err := e.o.RetryRepro("KW-12"); err != nil {
		t.Fatalf("RetryRepro after cancelled repro = %v", err)
	}
	e.tick(t) // Triaged -> Reproducing
	delete(e.src.tickets, "KW-12")
	e.tick(t)
	if e.record(t).State != store.Closed {
		t.Fatalf("expected Closed when ticket ineligible during Reproducing, got %s", e.record(t).State)
	}
}

func TestStepWaitingReproTicketEditAndIneligible(t *testing.T) {
	e := newEnv(t)
	enableReproConfig(e, true)
	postedAt := time.Date(2026, 10, 13, 12, 5, 0, 0, time.UTC)
	e.src.postedAt = postedAt
	e.o.Triager = reproTriager{
		tr: Triage{Workable: true, Kind: "bugfix", Risk: "medium", Reason: "UI bug", NeedsUIRepro: true},
	}
	e.o.Planner = &reproCapturePlanner{}

	e.tick(t) // Triaged
	e.tick(t) // Reproducing
	it, claim, ok, err := e.q.Claim()
	if err != nil || !ok {
		t.Fatalf("Claim = %v, %v", ok, err)
	}
	e.used[it.Task.ID] = task.Result{
		TaskID:     it.Task.ID,
		Issued:     it.Task.Issued,
		Outcome:    task.NeedsHuman,
		FinishedAt: e.o.Now(),
		Repro: &uiverify.ReproResult{
			Status:   uiverify.ReproStatusNotReproduced,
			BaseSHA:  "abc1234",
			Summary:  "Did not reproduce",
			Observed: "No freeze",
		},
	}
	if err := e.q.Finish(claim, queue.Done{TaskID: it.Task.ID, Outcome: task.NeedsHuman, Reason: "not reproduced"}); err != nil {
		t.Fatal(err)
	}
	e.tick(t) // Waiting + comment posted

	// Ticket edit while waiting on not_reproduced triggers auto-retry (back to Triaged).
	tk := e.src.tickets["KW-12"]
	tk.Body = "Updated repro steps: turn on airplane mode first"
	e.src.tickets["KW-12"] = tk
	e.tick(t)
	if e.record(t).State != store.Triaged {
		t.Fatalf("expected Triaged on ticket edit during not_reproduced, got %s", e.record(t).State)
	}

	// Run attempt 2 -> not_reproduced -> Waiting, then ticket becomes ineligible -> Closed.
	e.tick(t) // Reproducing
	it, claim, ok, err = e.q.Claim()
	if err != nil || !ok {
		t.Fatalf("Claim 2 = %v, %v", ok, err)
	}
	e.used[it.Task.ID] = task.Result{
		TaskID:     it.Task.ID,
		Issued:     it.Task.Issued,
		Outcome:    task.NeedsHuman,
		FinishedAt: e.o.Now(),
		Repro:      &uiverify.ReproResult{Status: uiverify.ReproStatusNotReproduced, Summary: "Still not repro"},
	}
	if err := e.q.Finish(claim, queue.Done{TaskID: it.Task.ID, Outcome: task.NeedsHuman, Reason: "not reproduced"}); err != nil {
		t.Fatal(err)
	}
	e.tick(t) // Waiting + comment 2 posted
	delete(e.src.tickets, "KW-12")
	e.tick(t) // Ineligible -> Closed
	if e.record(t).State != store.Closed {
		t.Fatalf("expected Closed when ticket ineligible during not_reproduced wait, got %s", e.record(t).State)
	}
}

func TestReproHelpersAndErrorPaths(t *testing.T) {
	e := newEnv(t)
	enableReproConfig(e, true)

	// needsRepro when Repos is nil or returns error.
	oNil := &Orchestrator{}
	if oNil.needsRepro(store.Record{Kind: "bugfix", Ticket: tickets.Ticket{Repo: "demo"}, Repro: &store.ReproState{Needed: true}}) {
		t.Error("needsRepro true with nil Repos")
	}
	oErr := &Orchestrator{Repos: func(string) (repoconfig.Config, error) { return repoconfig.Config{}, os.ErrNotExist }}
	if oErr.needsRepro(store.Record{Kind: "bugfix", Ticket: tickets.Ticket{Repo: "demo"}, Repro: &store.ReproState{Needed: true}}) {
		t.Error("needsRepro true on Repos error")
	}

	// startRepro errors: Repos error and invalid repo config; plus cfg.Account inheritance.
	rec := store.Record{ID: "KW-9", Ticket: tickets.Ticket{Repo: "demo", Key: "KW-9", Title: "Bug"}}
	if err := oErr.startRepro(context.Background(), &rec, e.o.Now()); err == nil {
		t.Error("expected startRepro error on Repos failure")
	}
	badRepo := &Orchestrator{
		Repos: func(string) (repoconfig.Config, error) { return repoconfig.Config{Name: "demo"}, nil },
	}
	if err := badRepo.startRepro(context.Background(), &rec, e.o.Now()); err == nil {
		t.Error("expected startRepro error on invalid repo config")
	}
	origRepos := e.o.Repos
	e.o.Repos = func(name string) (repoconfig.Config, error) {
		cfg, err := origRepos(name)
		cfg.Account = "acct-1"
		return cfg, err
	}
	rec.Repro = nil
	if err := e.o.startRepro(context.Background(), &rec, e.o.Now()); err != nil || rec.Account != "acct-1" || rec.Repro == nil {
		t.Fatalf("startRepro(acct) = %v, acct=%q repro=%+v", err, rec.Account, rec.Repro)
	}

	// applyRepro with nil Repro and nil reproRes (infra failure) -> unverifiable with scrubbed reason.
	recNoRepro := store.Record{ID: "KW-9", State: store.Reproducing}
	if err := e.o.applyRepro(&recNoRepro, queue.Done{TaskID: "KW-9-repro", Outcome: task.Failed, Reason: "worker crashed"}, e.o.Now()); err != nil {
		t.Fatal(err)
	}
	if recNoRepro.State != store.Waiting || recNoRepro.Repro == nil || recNoRepro.Repro.Status != uiverify.ReproStatusUnverifiable || recNoRepro.Repro.Summary != "worker crashed" {
		t.Fatalf("applyRepro infra = %s %+v", recNoRepro.State, recNoRepro.Repro)
	}

	// hasOwnerReproComment: zero AskedAt, missing source, agent-prefixed comment ignored.
	if ok, err := e.o.hasOwnerReproComment(context.Background(), &store.Record{Repro: &store.ReproState{}}, nil); ok || err != nil {
		t.Fatalf("zero AskedAt = %v, %v", ok, err)
	}
	asked := e.o.Now()
	if _, err := e.o.hasOwnerReproComment(context.Background(), &store.Record{Source: "missing", Repro: &store.ReproState{AskedAt: asked}}, nil); err == nil {
		t.Error("expected error on missing source")
	}
	e.src.remarks = []tickets.Remark{{ByOwner: true, Body: "The agent could not reproduce this bug on `main`", Created: asked.Add(time.Minute)}}
	if ok, err := e.o.hasOwnerReproComment(context.Background(), &store.Record{Source: e.src.Name(), Ticket: tickets.Ticket{Key: "KW-12"}, Repro: &store.ReproState{AskedAt: asked}}, []tickets.Source{e.src}); ok || err != nil {
		t.Fatalf("agent-prefixed remark should be ignored: %v, %v", ok, err)
	}
	e.src.commentsErr = os.ErrPermission
	if _, err := e.o.hasOwnerReproComment(context.Background(), &store.Record{Source: e.src.Name(), Ticket: tickets.Ticket{Key: "KW-12"}, Repro: &store.ReproState{AskedAt: asked}}, []tickets.Source{e.src}); err == nil {
		t.Error("expected Comments error")
	}
	e.src.commentsErr = nil

	// stepReproducing returns nil when task already moved to done/ waiting for next collect.
	if err := e.q.Push(task.Task{ID: "KW-FIN-repro", Kind: task.KindRepro}); err != nil {
		t.Fatal(err)
	}
	_, finClaim, ok, err := e.q.Claim()
	if err != nil || !ok {
		t.Fatalf("Claim fin = %v, %v", ok, err)
	}
	if err := e.q.Finish(finClaim, queue.Done{TaskID: "KW-FIN-repro", Outcome: task.ReadyForPR}); err != nil {
		t.Fatal(err)
	}
	finRec := store.Record{ID: "KW-12", Source: e.src.Name(), State: store.Reproducing, Ticket: e.src.tickets["KW-12"], Task: task.Task{ID: "KW-FIN-repro", Kind: task.KindRepro}}
	if err := e.o.stepReproducing(context.Background(), &finRec, []tickets.Source{e.src}, e.o.Now()); err != nil || finRec.State != store.Reproducing {
		t.Fatalf("stepReproducing(finished) = %v, state=%s", err, finRec.State)
	}

	// stepWaitingRepro comment error path.
	e.src.commentErr = os.ErrPermission
	waitRec := store.Record{
		ID: "KW-12", Source: e.src.Name(), State: store.Waiting,
		Ticket: tickets.Ticket{Key: "KW-12", Repo: "demo"},
		Repro:  &store.ReproState{Needed: true, Status: uiverify.ReproStatusNotReproduced, Summary: "nope"},
	}
	if handled, err := e.o.stepWaitingRepro(context.Background(), &waitRec, []tickets.Source{e.src}, e.o.Now()); !handled || err == nil {
		t.Fatalf("stepWaitingRepro commentErr = %v, %v", handled, err)
	}
	e.src.commentErr = nil

	// reproAttachmentsUpdated with nil Hydrate, reproInputFingerprint with attachments, reproScreenshotPaths invalid path.
	if (&Orchestrator{}).reproAttachmentsUpdated(context.Background(), &waitRec, waitRec.Ticket, e.o.Now()) {
		t.Error("expected false with nil Hydrate")
	}
	fp1 := reproInputFingerprint(waitRec.Ticket, &ctxbundle.Bundle{Attachments: []ctxbundle.Attachment{{Name: "a.png", SHA256: "111"}}})
	fp2 := reproInputFingerprint(waitRec.Ticket, &ctxbundle.Bundle{Attachments: []ctxbundle.Attachment{{Name: "b.png", SHA256: "222"}}})
	if fp1 == "" || fp1 == fp2 {
		t.Fatalf("expected distinct fingerprints, got %q and %q", fp1, fp2)
	}
	paths := reproScreenshotPaths([]uiverify.ScreenshotMeta{{Path: "../bad.png"}, {Path: "ok.png"}})
	if len(paths) != 1 || paths[0] != "ok.png" {
		t.Fatalf("reproScreenshotPaths = %v", paths)
	}

	// StageRepro telemetry with ReproUsage fallback when Usage is zero.
	run := runOf(task.Result{
		TaskID:       "KW-12-repro",
		Outcome:      task.ReadyForPR,
		FinishedAt:   e.o.Now(),
		ReproSeconds: 9.5,
		ReproUsage:   task.Usage{Input: 300, Output: 50},
	}, task.Budget{})
	if run.Usage.Input != 300 || run.ReproSeconds != 9.5 {
		t.Fatalf("runOf StageRepro fallback = %+v", run)
	}
	if workerStage(store.Record{State: store.Reproducing}) != store.StageRepro {
		t.Fatal("workerStage(Reproducing) != StageRepro")
	}
}

type failingCancelQueue struct {
	Queue
	cancelErr error
}

func (q *failingCancelQueue) Cancel(id string) (queue.CancelOutcome, error) {
	if q.cancelErr != nil {
		return queue.NotQueued, q.cancelErr
	}
	return q.Queue.Cancel(id)
}

func TestReproCancelPendingDrainAndLateReportIsolation(t *testing.T) {
	e := newEnv(t)
	enableReproConfig(e, true)
	e.o.Triager = reproTriager{
		tr: Triage{Workable: true, Kind: "bugfix", Risk: "medium", Reason: "UI bug", NeedsUIRepro: true},
	}
	e.o.Planner = &reproCapturePlanner{}

	// Attempt 1 enters Reproducing and is claimed by a worker.
	e.tick(t) // Found -> Triaged
	e.tick(t) // Triaged -> Reproducing (Attempt 1)
	it1, claim1, ok, err := e.q.Claim()
	if err != nil || !ok {
		t.Fatalf("Claim 1 = %v, %v", ok, err)
	}

	// Ticket edit while Attempt 1 is claimed sets CancelPending and keeps Task ID until Attempt 1 drains.
	tk := e.src.tickets["KW-12"]
	tk.Title = "Edited while claimed"
	e.src.tickets["KW-12"] = tk
	e.tick(t)
	rec := e.record(t)
	if rec.State != store.Found || !rec.CancelPending || rec.Task.ID != it1.Task.ID {
		t.Fatalf("after edit while claimed: state=%s cancelPending=%v task=%q", rec.State, rec.CancelPending, rec.Task.ID)
	}

	// While Attempt 1 is still claimed, another tick must NOT triage or dispatch Attempt 2.
	e.tick(t)
	if rec = e.record(t); rec.State != store.Found || !rec.CancelPending {
		t.Fatalf("advanced while CancelPending active: state=%s cancelPending=%v", rec.State, rec.CancelPending)
	}

	// Attempt 1 finishes late with old reproduced evidence -> collect discards/acks it, CancelPending clears,
	// and record re-triages without installing Attempt 1's evidence.
	oldFlow := "appId: com.example.app\n---\n- launchApp\n# old-attempt-1\n"
	e.used[it1.Task.ID] = task.Result{
		TaskID:     it1.Task.ID,
		Issued:     it1.Task.Issued,
		Outcome:    task.ReadyForPR,
		FinishedAt: e.o.Now(),
		Repro: &uiverify.ReproResult{
			Status:             uiverify.ReproStatusReproduced,
			BaseSHA:            "1111111111111111",
			Summary:            "Old attempt 1 evidence",
			FlowYAML:           oldFlow,
			ReplayConfirmedRed: true,
		},
	}
	if err := e.q.Finish(claim1, queue.Done{TaskID: it1.Task.ID, Outcome: task.ReadyForPR, Reason: "old reproduced", Finished: e.o.Now()}); err != nil {
		t.Fatal(err)
	}
	e.tick(t) // collect acks old report, settlePendingCancel clears CancelPending, stepFound -> Triaged
	rec = e.record(t)
	if rec.State != store.Triaged || rec.CancelPending || (rec.Repro != nil && rec.Repro.FlowYAML == oldFlow) {
		t.Fatalf("after old report drained: state=%s cancelPending=%v repro=%+v", rec.State, rec.CancelPending, rec.Repro)
	}

	// Attempt 2 runs with a newer Issued timestamp and is accepted cleanly.
	e.tick(t) // Triaged -> Reproducing (Attempt 2)
	it2, claim2, ok, err := e.q.Claim()
	if err != nil || !ok {
		t.Fatalf("Claim 2 = %v, %v", ok, err)
	}
	newFlow := "appId: com.example.app\n---\n- launchApp\n# new-attempt-2\n"
	e.used[it2.Task.ID] = task.Result{
		TaskID:     it2.Task.ID,
		Issued:     it2.Task.Issued,
		Outcome:    task.ReadyForPR,
		FinishedAt: e.o.Now(),
		Repro: &uiverify.ReproResult{
			Status:             uiverify.ReproStatusReproduced,
			BaseSHA:            "2222222222222222",
			Summary:            "Attempt 2 evidence",
			FlowYAML:           newFlow,
			ReplayConfirmedRed: true,
		},
	}
	if err := e.q.Finish(claim2, queue.Done{TaskID: it2.Task.ID, Outcome: task.ReadyForPR, Reason: "reproduced", Finished: e.o.Now()}); err != nil {
		t.Fatal(err)
	}
	e.tick(t)
	if rec = e.record(t); rec.State != store.Planned || rec.Repro == nil || rec.Repro.FlowYAML != newFlow {
		t.Fatalf("after attempt 2: state=%s repro=%+v", rec.State, rec.Repro)
	}

	// Failed Queue.Cancel during SkipRepro, ticket edit, and ticket removal retains CancelPending until cancel succeeds.
	e2 := newEnv(t)
	enableReproConfig(e2, true)
	e2.o.Triager = reproTriager{
		tr: Triage{Workable: true, Kind: "bugfix", Risk: "medium", Reason: "UI bug", NeedsUIRepro: true},
	}
	e2.o.Planner = &reproCapturePlanner{}
	fq := &failingCancelQueue{Queue: e2.q, cancelErr: os.ErrPermission}
	e2.o.Queue = fq

	e2.tick(t) // Triaged
	e2.tick(t) // Reproducing
	if err := e2.o.SkipRepro("KW-12"); err == nil {
		t.Fatal("expected SkipRepro to surface cancel error")
	}
	if rec2 := e2.record(t); rec2.State != store.Triaged || !rec2.CancelPending || rec2.Task.ID != ReproTaskID("KW-12") {
		t.Fatalf("after failed SkipRepro cancel: state=%s cancelPending=%v task=%q", rec2.State, rec2.CancelPending, rec2.Task.ID)
	}
	// While cancel still fails, Tick does NOT plan.
	if err := e2.o.Tick(context.Background()); err == nil {
		t.Fatal("expected Tick error while cancel still fails")
	}
	if rec2 := e2.record(t); rec2.State != store.Triaged || !rec2.CancelPending {
		t.Fatalf("planned despite failing cancel: state=%s cancelPending=%v", rec2.State, rec2.CancelPending)
	}
	// Once cancel recovers, next ticks drain the dropped task and advance to Planned.
	fq.cancelErr = nil
	e2.tick(t) // cancels pending -> done
	e2.tick(t) // collects done, clears CancelPending, plans -> Planned
	if rec2 := e2.record(t); rec2.State != store.Planned || rec2.CancelPending {
		t.Fatalf("after cancel recovery: state=%s cancelPending=%v", rec2.State, rec2.CancelPending)
	}
}

func TestApplyReproRejectsStaleIssuanceKeepOutputsAndBadSHA(t *testing.T) {
	e := newEnv(t)
	enableReproConfig(e, true)
	t1 := e.o.Now()
	t2 := t1.Add(5 * time.Minute)
	e.used["KW-12-repro"] = task.Result{
		TaskID:     "KW-12-repro",
		Issued:     t1,
		Outcome:    task.ReadyForPR,
		FinishedAt: t1.Add(time.Minute),
		Repro: &uiverify.ReproResult{
			Status:             uiverify.ReproStatusReproduced,
			BaseSHA:            "0123456789abcdef",
			Summary:            "Stale attempt 1 repro",
			FlowYAML:           "appId: com.example.app\n---\n- launchApp\n",
			ReplayConfirmedRed: true,
		},
	}

	// Attempt 2 with Issued=t2 must reject attempt 1's stale result (Issued=t1) -> unverifiable.
	rec := store.Record{
		ID:    "KW-12",
		State: store.Reproducing,
		Task:  task.Task{ID: "KW-12-repro", Kind: task.KindRepro, Issued: t2},
		Repro: &store.ReproState{Needed: true, Attempts: 2},
	}
	if err := e.o.applyRepro(&rec, queue.Done{TaskID: "KW-12-repro", Outcome: task.ReadyForPR, Reason: "done"}, t2.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if rec.State != store.Waiting || rec.Repro.Status != uiverify.ReproStatusUnverifiable || rec.Repro.FlowYAML != "" {
		t.Fatalf("stale result was not rejected: state=%s repro=%+v", rec.State, rec.Repro)
	}

	// KeepOutputs=true must also ignore retained out/result.json even when Issued matches.
	recKeep := store.Record{
		ID:    "KW-12",
		State: store.Reproducing,
		Task:  task.Task{ID: "KW-12-repro", Kind: task.KindRepro, Issued: t1},
		Repro: &store.ReproState{Needed: true, Attempts: 1},
	}
	if err := e.o.applyRepro(&recKeep, queue.Done{TaskID: "KW-12-repro", Outcome: task.ReadyForPR, Reason: "kept", KeepOutputs: true}, t1.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if recKeep.State != store.Waiting || recKeep.Repro.Status != uiverify.ReproStatusUnverifiable {
		t.Fatalf("KeepOutputs did not ignore retained result: state=%s repro=%+v", recKeep.State, recKeep.Repro)
	}

	// Non-hex BaseSHA in a matching result is dropped.
	e.used["KW-12-repro"] = task.Result{
		TaskID:     "KW-12-repro",
		Issued:     t2,
		Outcome:    task.ReadyForPR,
		FinishedAt: t2.Add(time.Minute),
		Repro: &uiverify.ReproResult{
			Status:             uiverify.ReproStatusReproduced,
			BaseSHA:            "not-a-hex-sha!",
			Summary:            "Valid repro",
			FlowYAML:           "appId: com.example.app\n---\n- launchApp\n",
			ReplayConfirmedRed: true,
		},
	}
	recSHA := store.Record{
		ID:    "KW-12",
		State: store.Reproducing,
		Task:  task.Task{ID: "KW-12-repro", Kind: task.KindRepro, Issued: t2},
		Repro: &store.ReproState{Needed: true, Attempts: 2},
	}
	if err := e.o.applyRepro(&recSHA, queue.Done{TaskID: "KW-12-repro", Outcome: task.ReadyForPR, Reason: "ok"}, t2.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if recSHA.State != store.Triaged || recSHA.Repro.BaseSHA != "" {
		t.Fatalf("expected Triaged with empty sanitized BaseSHA, got state=%s baseSHA=%q", recSHA.State, recSHA.Repro.BaseSHA)
	}

	// staleReproDone rejects reports finished before Task.Issued or carrying mismatched Telemetry.Issued.
	if !staleReproDone(store.Record{Task: task.Task{Kind: task.KindRepro, Issued: t2}}, queue.Done{Finished: t1}) {
		t.Error("expected staleReproDone true for Finished < Issued")
	}
	if !staleReproDone(store.Record{Task: task.Task{Kind: task.KindRepro, Issued: t2}}, queue.Done{Telemetry: &queue.DoneTelemetry{Issued: t1}}) {
		t.Error("expected staleReproDone true for Telemetry.Issued != Task.Issued")
	}

	// Cover reproCanRecover, cancelReproTask, and reproResultMatchesAttempt edge branches.
	if reproCanRecover(nil) {
		t.Error("reproCanRecover(nil) = true")
	}
	if pending, err := e.o.cancelReproTask(""); pending || err != nil {
		t.Fatalf("cancelReproTask(empty) = %v, %v", pending, err)
	}
	if pending, err := e.o.cancelReproTask("NO-SUCH-TASK-repro"); pending || err != nil {
		t.Fatalf("cancelReproTask(absent) = %v, %v", pending, err)
	}
	if !reproResultMatchesAttempt(&store.Record{}, task.Result{}) {
		t.Error("expected zero Issued to match")
	}
	if reproResultMatchesAttempt(&store.Record{Task: task.Task{Issued: t2}}, task.Result{StartedAt: t1}) {
		t.Error("expected StartedAt < Issued to be rejected")
	}
	if reproResultMatchesAttempt(&store.Record{Task: task.Task{Issued: t2}, Repro: &store.ReproState{Attempts: 2}}, task.Result{FinishedAt: t1}) {
		t.Error("expected retry FinishedAt < Issued to be rejected")
	}
	if !reproResultMatchesAttempt(&store.Record{Task: task.Task{Issued: t2}, Repro: &store.ReproState{Attempts: 2}}, task.Result{FinishedAt: t2}) {
		t.Error("expected retry FinishedAt == Issued to match")
	}
	// Failed Queue.Cancel during ticket edit and ticket removal in stepReproducing.
	fq := &failingCancelQueue{Queue: e.q, cancelErr: os.ErrPermission}
	e.o.Queue = fq
	editRec := store.Record{
		ID: "KW-12", Source: e.src.Name(), State: store.Reproducing,
		Ticket: tickets.Ticket{Key: "KW-12", Title: "Old", Repo: "kodalitywasm"},
		Task:   task.Task{ID: "KW-12-repro", Kind: task.KindRepro},
	}
	if err := e.o.stepReproducing(context.Background(), &editRec, []tickets.Source{e.src}, t2); err == nil || !editRec.CancelPending || editRec.Task.ID != "KW-12-repro" {
		t.Fatalf("stepReproducing(edit cancel fail) = %v, pending=%v task=%q", err, editRec.CancelPending, editRec.Task.ID)
	}
	delete(e.src.tickets, "KW-12")
	rmRec := store.Record{
		ID: "KW-12", Source: e.src.Name(), State: store.Reproducing,
		Ticket: tickets.Ticket{Key: "KW-12", Title: "Old", Repo: "kodalitywasm"},
		Task:   task.Task{ID: "KW-12-repro", Kind: task.KindRepro},
	}
	if err := e.o.stepReproducing(context.Background(), &rmRec, []tickets.Source{e.src}, t2); err == nil || !rmRec.CancelPending || rmRec.State != store.Closed {
		t.Fatalf("stepReproducing(remove cancel fail) = %v, state=%s pending=%v", err, rmRec.State, rmRec.CancelPending)
	}
	// NotQueued + !Finished clears rec.Task cleanly on removal and SkipRepro.
	fq.cancelErr = nil
	rmClean := store.Record{
		ID: "KW-12", Source: e.src.Name(), State: store.Reproducing,
		Ticket: tickets.Ticket{Key: "KW-12", Title: "Old", Repo: "kodalitywasm"},
		Task:   task.Task{ID: "KW-ABSENT-repro", Kind: task.KindRepro},
	}
	if err := e.o.stepReproducing(context.Background(), &rmClean, []tickets.Source{e.src}, t2); err != nil || rmClean.CancelPending || rmClean.Task.ID != "" {
		t.Fatalf("stepReproducing(remove clean) = %v, pending=%v task=%q", err, rmClean.CancelPending, rmClean.Task.ID)
	}
	skipRec := store.Record{
		ID: "KW-SKIP", State: store.Reproducing,
		Task:  task.Task{ID: "KW-SKIP-repro", Kind: task.KindRepro},
		Repro: &store.ReproState{Needed: true},
	}
	if err := e.table.Put(skipRec); err != nil {
		t.Fatal(err)
	}
	if err := e.o.SkipRepro("KW-SKIP"); err != nil {
		t.Fatalf("SkipRepro(not queued) = %v", err)
	}
	waitDoneRec := store.Record{
		ID: "KW-DONE", State: store.Waiting,
		Repro: &store.ReproState{Needed: true, Status: uiverify.ReproStatusReproduced},
	}
	if err := e.table.Put(waitDoneRec); err != nil {
		t.Fatal(err)
	}
	if err := e.o.SkipRepro("KW-DONE"); err == nil {
		t.Fatal("expected SkipRepro to reject Waiting record with Status=reproduced")
	}
}

func TestReproOverflowExcludedCheckedAtWatermarkAndResolveReproFlow(t *testing.T) {
	baseTime := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	tk := tickets.Ticket{Key: "KW-99", Title: "Bug", Body: "Fails", Repo: "kodalitywasm", Updated: baseTime.Add(5 * time.Minute)}
	baseBundle := &ctxbundle.Bundle{
		Version:     1,
		Attachments: []ctxbundle.Attachment{{Name: "real.png", SourceID: "att-1", Kind: "image", Size: 100, SHA256: "aaaa"}},
	}
	fp1 := reproInputFingerprint(tk, baseBundle)
	withOverflow := baseBundle.Clone()
	withOverflow.Attachments = append(withOverflow.Attachments, ctxbundle.Attachment{
		Name: "overflow-random-1.md", SourceID: "overflow:item-1", Kind: "text", Size: 200, SHA256: "bbbb",
	})
	fp2 := reproInputFingerprint(tk, &withOverflow)
	if fp1 != fp2 {
		t.Fatalf("overflow: attachment changed reproInputFingerprint: %s vs %s", fp1, fp2)
	}
	withOverflow.Attachments[1].SHA256 = "cccc"
	withOverflow.Attachments[1].Name = "overflow-random-2.md"
	if fp1 != reproInputFingerprint(tk, &withOverflow) {
		t.Fatal("mutated overflow: attachment changed reproInputFingerprint")
	}

	// CheckedAt watermark prevents repeated hydrateRecord calls on the same tk.Updated timestamp.
	e := newEnv(t)
	hydrateCalls := 0
	e.o.Hydrate = func(_ context.Context, _ store.Record, _ planner.HydrateScope) (*ctxbundle.Bundle, *StageRun, string, error) {
		hydrateCalls++
		return &withOverflow, nil, "ok", nil
	}
	rec := &store.Record{
		ID:     "KW-99",
		Source: e.src.Name(),
		State:  store.Waiting,
		Ticket: tk,
		Repro: &store.ReproState{
			Needed:      true,
			Status:      uiverify.ReproStatusNotReproduced,
			AskedAt:     baseTime,
			Fingerprint: fp1,
		},
	}
	if e.o.reproAttachmentsUpdated(context.Background(), rec, tk, baseTime.Add(6*time.Minute)) {
		t.Fatal("overflow-only update should not report changed attachments")
	}
	if hydrateCalls != 1 || !rec.Repro.CheckedAt.Equal(tk.Updated) {
		t.Fatalf("after first check: hydrateCalls=%d checkedAt=%v want 1 and %v", hydrateCalls, rec.Repro.CheckedAt, tk.Updated)
	}
	// Second check with same tk.Updated must not call Hydrate again.
	if e.o.reproAttachmentsUpdated(context.Background(), rec, tk, baseTime.Add(8*time.Minute)) {
		t.Fatal("unchanged tk.Updated should not report changed attachments")
	}
	if hydrateCalls != 1 {
		t.Fatalf("expected 1 hydrate call after watermark, got %d", hydrateCalls)
	}
	// Advancing tk.Updated triggers a single new check.
	tk.Updated = baseTime.Add(10 * time.Minute)
	if e.o.reproAttachmentsUpdated(context.Background(), rec, tk, baseTime.Add(11*time.Minute)) {
		t.Fatal("overflow-only update after newer tk.Updated should still match fingerprint")
	}
	if hydrateCalls != 2 || !rec.Repro.CheckedAt.Equal(tk.Updated) {
		t.Fatalf("after newer tk.Updated: hydrateCalls=%d checkedAt=%v want 2 and %v", hydrateCalls, rec.Repro.CheckedAt, tk.Updated)
	}

	// applyPlanRound copies ReproFlow onto KindResolve tasks when VerificationPlan is present.
	planRec := &store.Record{
		ID:    "KW-99",
		State: store.Published,
		PR:    42,
		VerificationPlan: &uiverify.Plan{
			Summary:   "Check login",
			Scenarios: []uiverify.Scenario{{ID: "V1", Title: "Login", Kind: uiverify.ScenarioBugRepro, Expected: []string{"works"}}},
		},
		Repro: &store.ReproState{
			Status:   uiverify.ReproStatusReproduced,
			FlowYAML: "appId: com.example.app\n---\n- launchApp\n",
		},
	}
	resolveTask := &task.Task{
		ID:   "KW-99-pr42-r1",
		Kind: task.KindResolve,
		PR:   &task.PullRequest{Number: 42, Round: 1},
	}
	applyPlanRound(planRec, flow.Plan{Task: resolveTask, Reason: "address review"}, baseTime)
	if planRec.Task.VerificationPlan == nil {
		t.Fatal("expected VerificationPlan copied onto KindResolve task")
	}
	if planRec.Task.ReproFlow != planRec.Repro.FlowYAML {
		t.Fatalf("ReproFlow = %q, want %q", planRec.Task.ReproFlow, planRec.Repro.FlowYAML)
	}

	// Transient hydration error must NOT advance CheckedAt and must return false;
	// subsequent call retries and detects a newly added attachment.
	tk.Updated = baseTime.Add(15 * time.Minute)
	prevChecked := rec.Repro.CheckedAt
	hydErr := os.ErrDeadlineExceeded
	e.o.Hydrate = func(_ context.Context, _ store.Record, _ planner.HydrateScope) (*ctxbundle.Bundle, *StageRun, string, error) {
		hydrateCalls++
		if hydErr != nil {
			return nil, &StageRun{FinishedAt: baseTime.Add(16 * time.Minute)}, "failed", hydErr
		}
		updated := baseBundle.Clone()
		updated.Attachments = append(updated.Attachments, ctxbundle.Attachment{
			Name: "new.png", SourceID: "att-2", Kind: "image", Size: 50, SHA256: "dddd",
		})
		return &updated, nil, "ok", nil
	}
	if e.o.reproAttachmentsUpdated(context.Background(), rec, tk, baseTime.Add(16*time.Minute)) {
		t.Fatal("transient hydrate error should not trigger retry")
	}
	if !rec.Repro.CheckedAt.Equal(prevChecked) {
		t.Fatalf("transient hydrate error advanced CheckedAt to %v, want %v", rec.Repro.CheckedAt, prevChecked)
	}
	hydErr = nil
	if !e.o.reproAttachmentsUpdated(context.Background(), rec, tk, baseTime.Add(17*time.Minute)) {
		t.Fatal("expected retry after transient error to detect new attachment")
	}
	if !rec.Repro.CheckedAt.Equal(tk.Updated) || hydrateCalls != 4 {
		t.Fatalf("after recovery: CheckedAt=%v hydrateCalls=%d, want %v and 4", rec.Repro.CheckedAt, hydrateCalls, tk.Updated)
	}

	// startRepro must clear any stale CheckedAt watermark.
	enableReproConfig(e, true)
	startRec := &store.Record{
		ID:     "KW-START",
		Source: e.src.Name(),
		State:  store.Triaged,
		Kind:   "bugfix",
		Ticket: tickets.Ticket{Key: "KW-START", Title: "Bug", Body: "Fails", Repo: "demo"},
		Repro: &store.ReproState{
			Needed:       true,
			Status:       uiverify.ReproStatusNotReproduced,
			AskedAt:      baseTime,
			AskedLocalAt: baseTime,
			CheckedAt:    baseTime.Add(time.Minute),
		},
	}
	if err := e.o.startRepro(context.Background(), startRec, baseTime.Add(2*time.Minute)); err != nil {
		t.Fatalf("startRepro() = %v", err)
	}
	if !startRec.Repro.CheckedAt.IsZero() {
		t.Fatalf("startRepro kept stale CheckedAt=%v", startRec.Repro.CheckedAt)
	}
}
