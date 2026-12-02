package orchestrator

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
	"github.com/jkjamies/agy-sdlc/internal/planner/planner"
	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/publisher/flow"
)

func TestOrchestratorHydrationAndRecycling(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	var hydrateCalls int
	var gotExtra [][]string
	var loadCalls int
	cached := &ctxbundle.Bundle{
		Version:  1,
		RecordID: "KW-12",
		Items: []ctxbundle.Item{{
			ID:    "comment-1",
			Kind:  "comment",
			Title: "Pre-pickup comment",
			Body:  "See https://logs.example.com/trace/1",
		}},
		Attachments: []ctxbundle.Attachment{{
			Name:   "01-trace.log",
			MIME:   "text/plain",
			Kind:   "text",
			Size:   128,
			SHA256: strings.Repeat("a", 64),
		}},
	}
	e.o.Hydrate = func(_ context.Context, rec store.Record, _ []tickets.Source, extraTexts ...string) (*ctxbundle.Bundle, error) {
		hydrateCalls++
		gotExtra = append(gotExtra, append([]string(nil), extraTexts...))
		cp := cached.Clone()
		cp.RecordID = rec.ID
		return &cp, nil
	}
	e.o.LoadContext = func(recordID string) (*ctxbundle.Bundle, error) {
		loadCalls++
		cp := cached.Clone()
		cp.RecordID = recordID
		return &cp, nil
	}

	e.o.NeedsApproval = func(store.Record) bool { return true }
	e.src.postedAt = e.o.Now()
	e.tick(t) // intake + Found -> Triaged (hydrates)
	e.want(t, store.Triaged)
	if hydrateCalls != 1 {
		t.Fatalf("hydrateCalls = %d, want 1", hydrateCalls)
	}
	e.tick(t) // Triaged -> Planned
	e.want(t, store.Planned)
	e.tick(t) // Planned -> Approval
	e.want(t, store.Approval)

	// Human asks to replan with extra URL context in Approval comment.
	e.say(1, "/replan please check https://wiki.example.com/design")
	e.tick(t) // handles reply, rehydrates with extraTexts -> Triaged
	e.want(t, store.Triaged)
	if hydrateCalls != 2 || len(gotExtra) != 2 || len(gotExtra[1]) != 1 {
		t.Fatalf("after replan hydrateCalls=%d gotExtra=%v", hydrateCalls, gotExtra)
	}
	if !strings.Contains(gotExtra[1][0], "https://wiki.example.com/design") {
		t.Fatalf("gotExtra[1] = %v, want replan comment", gotExtra[1])
	}
	e.tick(t) // Triaged -> Planned
	e.want(t, store.Planned)
	e.tick(t) // Planned -> Approval
	e.want(t, store.Approval)
	e.say(2, "/approve")
	e.tick(t) // Approval -> Queued (loads cached context without re-hydrating)
	r := e.want(t, store.Queued)
	if r.Task.Context == nil || r.Task.Context.RecordID != "KW-12" || len(r.Task.Context.Attachments) != 1 {
		t.Fatalf("queued Task.Context = %+v", r.Task.Context)
	}
	if hydrateCalls != 2 || loadCalls == 0 {
		t.Fatalf("expected cached LoadContext reuse; hydrateCalls=%d loadCalls=%d", hydrateCalls, loadCalls)
	}

	// Retry recycles cached context without re-hydrating.
	beforeRetryLoad := loadCalls
	e.work(t, task.NeedsHuman, "flaky")
	e.tick(t) // Waiting
	e.want(t, store.Waiting)
	if err := e.o.Retry("KW-12"); err != nil {
		t.Fatalf("Retry: %v", err)
	}
	e.tick(t) // Retry dispatches -> Queued
	r = e.want(t, store.Queued)
	if r.Task.Context == nil || r.Task.Context.RecordID != "KW-12" {
		t.Fatalf("retried Task.Context = %+v", r.Task.Context)
	}
	if hydrateCalls != 2 || loadCalls <= beforeRetryLoad {
		t.Fatalf("retry must recycle cache: hydrateCalls=%d loadCalls=%d", hydrateCalls, loadCalls)
	}

	// Worker completes -> Published, then PR review triggers resolve round using cached context.
	e.work(t, task.ReadyForPR, "done")
	e.tick(t)
	e.want(t, store.Published)

	beforeResolveHydrate := hydrateCalls
	beforeResolveLoad := loadCalls
	fixTask := task.Task{
		ID:      "kodalitywasm-pr7-r1",
		Kind:    task.KindResolve,
		Repo:    "kodalitywasm",
		BaseRef: "main",
		PR:      &task.PullRequest{Number: 7, Round: 1},
	}
	e.gh.plans = []flow.Plan{{Task: &fixTask, Reason: "1 thread"}}
	e.tick(t) // Published -> Fixing resolve task
	r = e.want(t, store.Fixing)
	if r.Task.Kind != task.KindResolve || r.Task.Context == nil || r.Task.Context.RecordID != "KW-12" {
		t.Fatalf("resolve task = %+v, context = %+v", r.Task, r.Task.Context)
	}
	if hydrateCalls != beforeResolveHydrate {
		t.Fatalf("resolve round must recycle cache, not re-hydrate: before=%d after=%d", beforeResolveHydrate, hydrateCalls)
	}
	if loadCalls <= beforeResolveLoad {
		t.Fatalf("resolve round did not call LoadContext: before=%d after=%d", beforeResolveLoad, loadCalls)
	}
}

func TestFitTaskContextTrimsOversizedInlineBodies(t *testing.T) {
	t.Parallel()
	o := &Orchestrator{}
	hugeBody := strings.Repeat("log line with details\n", 8000)
	tk := task.Task{
		ID:      "KW-12",
		Kind:    task.KindNew,
		Repo:    "r",
		BaseRef: "main",
		Context: &ctxbundle.Bundle{
			Version:  1,
			RecordID: "KW-12",
			Items: []ctxbundle.Item{{
				ID:    "comment-1",
				Kind:  "comment",
				Title: "Huge comment",
				Body:  hugeBody,
			}},
			Attachments: []ctxbundle.Attachment{{
				Name:   "01-trace.log",
				MIME:   "text/plain",
				Kind:   "text",
				Size:   512,
				SHA256: strings.Repeat("b", 64),
			}},
		},
	}
	o.fitTaskContext(&tk)
	if tk.Context == nil {
		t.Fatal("fitTaskContext dropped Context unexpectedly")
	}
	if len(tk.Context.Attachments) != 1 {
		t.Fatalf("Attachments = %d, want 1 preserved", len(tk.Context.Attachments))
	}
	if _, err := queue.EncodeItem(queue.Item{Task: tk, Enqueued: tk.Issued}); err != nil {
		t.Fatalf("EncodeItem after fitTaskContext: %v", err)
	}

	// Huge item plus oversized unresolved links forces attachments-only trim,
	// and absurdly large attachments falls back to nil.
	var links []ctxbundle.Link
	for i := 0; i < 1600; i++ {
		links = append(links, ctxbundle.Link{URL: "https://example.com/" + strings.Repeat("x", 180)})
	}
	tkLinks := task.Task{
		ID: "KW-12", Kind: task.KindNew, Repo: "r", BaseRef: "main",
		Context: &ctxbundle.Bundle{
			Version: 1, RecordID: "KW-12",
			Items:           []ctxbundle.Item{{ID: "i", Kind: "comment", Title: strings.Repeat("t", 4000), Body: hugeBody}},
			UnresolvedLinks: links,
			Attachments:     []ctxbundle.Attachment{{Name: "01-trace.log", Kind: "text", Size: 64, SHA256: strings.Repeat("c", 64)}},
		},
	}
	o.fitTaskContext(&tkLinks)
	if tkLinks.Context == nil || len(tkLinks.Context.Attachments) != 1 || len(tkLinks.Context.Items) != 0 || !taskContextFits(tkLinks) {
		t.Fatalf("tkLinks.Context = %+v, want trimmed fit", tkLinks.Context)
	}

	var manyAtts []ctxbundle.Attachment
	for i := 0; i < 400; i++ {
		manyAtts = append(manyAtts, ctxbundle.Attachment{Name: strings.Repeat("a", 80), Kind: "text", Summary: strings.Repeat("s", 120), SHA256: strings.Repeat("d", 64)})
	}
	tkTooMany := task.Task{
		ID: "KW-12", Kind: task.KindNew, Repo: "r", BaseRef: "main",
		Context: &ctxbundle.Bundle{Version: 1, RecordID: "KW-12", Attachments: manyAtts},
	}
	o.fitTaskContext(&tkTooMany)
	if tkTooMany.Context != nil {
		t.Fatalf("expected unencodable Context to be dropped, got %+v", tkTooMany.Context)
	}
}

func TestOrchestratorLayer2MCPHydrationSyncAndAsync(t *testing.T) {
	t.Parallel()
	t.Run("sync lifecycle telemetry and recycling", func(t *testing.T) {
		e := newEnv(t)
		var mu sync.Mutex
		cached := &ctxbundle.Bundle{
			Version:         1,
			RecordID:        "KW-12",
			UnresolvedLinks: []ctxbundle.Link{{URL: "https://docs.example.com/spec", Host: "docs.example.com"}},
		}
		var hydrateCalls, mcpCalls, loadCalls int
		var triageSawMCP, planSawMCP bool

		e.o.Hydrate = func(_ context.Context, rec store.Record, _ []tickets.Source, extraTexts ...string) (*ctxbundle.Bundle, error) {
			mu.Lock()
			defer mu.Unlock()
			hydrateCalls++
			if len(extraTexts) > 0 {
				cached.UnresolvedLinks = append(cached.UnresolvedLinks, ctxbundle.Link{URL: "https://docs.example.com/replan", Host: "docs.example.com"})
			}
			cp := cached.Clone()
			cp.RecordID = rec.ID
			return &cp, nil
		}
		e.o.HydrateMCP = func(_ context.Context, rec store.Record, b *ctxbundle.Bundle, _ []string) (*ctxbundle.Bundle, *StageRun, string, error) {
			mu.Lock()
			defer mu.Unlock()
			mcpCalls++
			out := b.Clone()
			out.RecordID = rec.ID
			for i := range out.UnresolvedLinks {
				if !out.UnresolvedLinks[i].Hydrated {
					out.UnresolvedLinks[i].Hydrated = true
					out.Items = append(out.Items, ctxbundle.Item{
						ID:     "mcp-" + out.UnresolvedLinks[i].URL,
						Kind:   "mcp",
						Source: "mcp:docs/search_docs",
						URL:    out.UnresolvedLinks[i].URL,
						Body:   "hydrated content",
					})
				}
			}
			cached = &out
			cp := out.Clone()
			outcome := "hydrated"
			if mcpCalls == 2 {
				outcome = ""
			}
			return &cp, &StageRun{
				Model:        task.Model{ID: task.DefaultHydratorModel},
				Rounds:       1,
				Usage:        task.Usage{Input: 50, Output: 20},
				AgentSeconds: 1.5,
				FinishedAt:   e.o.Now(),
				Why:          "the built-in default",
			}, outcome, nil
		}
		e.o.LoadContext = func(recordID string) (*ctxbundle.Bundle, error) {
			mu.Lock()
			defer mu.Unlock()
			loadCalls++
			cp := cached.Clone()
			cp.RecordID = recordID
			return &cp, nil
		}

		mock := newAsyncModelMock()
		mock.triageFn = func(_ context.Context, in planner.Input) (Triage, error) {
			triageSawMCP = in.Context != nil && len(in.Context.Items) == 1 && in.Context.Items[0].Kind == "mcp"
			return Triage{Workable: true, Kind: "bugfix", Risk: "low", Reason: "ok"}, nil
		}
		mock.planFn = func(_ context.Context, in planner.Input) (string, []string, error) {
			planSawMCP = in.Context != nil && len(in.Context.Items) >= 1
			return "1. Fix it", nil, nil
		}
		e.o.Triager = mock
		e.o.Planner = mock
		e.o.NeedsApproval = func(store.Record) bool { return true }
		e.src.postedAt = e.o.Now()

		e.tick(t) // Found -> Triaged (Layer 1 + Layer 2b)
		r := e.want(t, store.Triaged)
		if !triageSawMCP || mcpCalls != 1 || len(r.Runs) != 1 || r.Runs[0].Stage != "hydrate" || r.Runs[0].Outcome != "hydrated" || r.Tokens != 0 || r.Attempts != 0 {
			t.Fatalf("after Found: triageSawMCP=%v mcpCalls=%d record=%+v", triageSawMCP, mcpCalls, r)
		}

		e.tick(t) // Triaged -> Planned (normal 2-stage must NOT re-call Layer 2b)
		e.want(t, store.Planned)
		if !planSawMCP || mcpCalls != 1 {
			t.Fatalf("after Triaged: planSawMCP=%v mcpCalls=%d, want 1", planSawMCP, mcpCalls)
		}
		e.tick(t) // Planned -> Approval
		e.want(t, store.Approval)

		// /replan reply carries a new URL -> Layer 1 in approval, Layer 2b in Triaged.
		e.say(1, "/replan check https://docs.example.com/replan")
		e.tick(t)
		e.want(t, store.Triaged)
		e.tick(t) // Triaged -> Planned (runs Layer 2b for new replan URL)
		r = e.want(t, store.Planned)
		if mcpCalls != 2 || len(r.Runs) != 2 || r.Runs[1].Stage != "hydrate" || r.Runs[1].Outcome != "hydrated" {
			t.Fatalf("after replan: mcpCalls=%d runs=%+v", mcpCalls, r.Runs)
		}

		e.tick(t) // Planned -> Approval
		e.say(2, "/approve")
		e.tick(t) // Approval -> Queued (recycles cache)
		e.want(t, store.Queued)
		if hydrateCalls != 2 || mcpCalls != 2 || loadCalls == 0 {
			t.Fatalf("after approve: hydrate=%d mcp=%d load=%d", hydrateCalls, mcpCalls, loadCalls)
		}

		// Continue recycles cache without re-running MCP.
		e.work(t, task.NeedsHuman, "paused")
		e.tick(t)
		e.want(t, store.Waiting)
		e.o.HasPatch = func(task.Task) error { return nil }
		if err := e.o.Continue("KW-12"); err != nil {
			t.Fatalf("Continue = %v", err)
		}
		e.tick(t)
		e.want(t, store.Queued)
		if mcpCalls != 2 {
			t.Fatalf("Continue must recycle cache: mcpCalls=%d", mcpCalls)
		}

		// PR resolve recycles cache without re-running MCP.
		e.work(t, task.ReadyForPR, "done")
		e.tick(t)
		e.want(t, store.Published)
		e.gh.plans = []flow.Plan{{Task: &task.Task{
			ID: "kodalitywasm-pr7-r1", Kind: task.KindResolve, Repo: "kodalitywasm", BaseRef: "main",
			PR: &task.PullRequest{Number: 7, Round: 1},
		}, Reason: "1 thread"}}
		e.tick(t)
		e.want(t, store.Fixing)
		if mcpCalls != 2 {
			t.Fatalf("resolve round must not re-call MCP: mcpCalls=%d", mcpCalls)
		}
	})

	t.Run("mcp helpers and fallbacks", func(t *testing.T) {
		orig := &ctxbundle.Bundle{Version: 1, RecordID: "KW-12"}
		var rec store.Record
		rec.ID = "KW-12"
		rec.Source = "jira"
		rec.Ticket = tickets.Ticket{Source: "jira", Key: "KW-12"}
		now := time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC)

		var gotCandidates []string
		o := &Orchestrator{
			HydrateMCP: func(_ context.Context, _ store.Record, _ *ctxbundle.Bundle, cands []string) (*ctxbundle.Bundle, *StageRun, string, error) {
				gotCandidates = slices.Clone(cands)
				return nil, &StageRun{
					Model:      task.Model{ID: task.DefaultHydratorModel},
					Rounds:     1,
					FinishedAt: now,
				}, "", errors.New("boom")
			},
		}
		got := o.hydrateRecordMCP(ctx, &rec, orig, []repoconfig.Config{{Name: "repo-a"}, {Name: "repo-b"}, {Name: "repo-a"}}, now)
		if got != orig || len(rec.Runs) != 1 || rec.Runs[0].Stage != "hydrate" || rec.Runs[0].Outcome != "failed" || !slices.Equal(gotCandidates, []string{"repo-a", "repo-b"}) {
			t.Fatalf("hydrateRecordMCP fallback = %v, runs=%+v, cands=%v", got == orig, rec.Runs, gotCandidates)
		}

		if !needsTriagedMCPHydration(store.Record{}, true) {
			t.Fatal("needsTriagedMCPHydration(fresh=true) = false, want true")
		}
		if needsTriagedMCPHydration(store.Record{}, false) {
			t.Fatal("needsTriagedMCPHydration(empty history) = true, want false")
		}
		if needsTriagedMCPHydration(store.Record{History: []store.Event{{From: store.Found, To: store.Triaged}}}, false) {
			t.Fatal("needsTriagedMCPHydration(Found->Triaged) = true, want false")
		}
		if !needsTriagedMCPHydration(store.Record{History: []store.Event{{From: store.Approval, To: store.Triaged}}}, false) {
			t.Fatal("needsTriagedMCPHydration(Approval->Triaged) = false, want true")
		}
	})

	t.Run("async pool execution soft failure and cancel", func(t *testing.T) {
		e := newEnv(t)
		pool := NewModelPool(1)
		defer pool.Close()
		var wakes atomic.Int32
		pool.SetWake(func() { wakes.Add(1) })
		e.o.Pool = pool

		finishedAt := time.Date(2026, 10, 13, 12, 0, 10, 0, time.UTC)
		var mcpEntered, planEntered sync.WaitGroup
		mcpEntered.Add(1)
		planEntered.Add(1)
		mcpGate := make(chan struct{})
		planGate := make(chan struct{})
		var mcpCalls atomic.Int32
		e.o.Hydrate = func(_ context.Context, rec store.Record, _ []tickets.Source, _ ...string) (*ctxbundle.Bundle, error) {
			return &ctxbundle.Bundle{
				Version:         1,
				RecordID:        rec.ID,
				UnresolvedLinks: []ctxbundle.Link{{URL: "https://docs.example.com/a", Host: "docs.example.com"}},
			}, nil
		}
		e.o.HydrateMCP = func(callCtx context.Context, _ store.Record, b *ctxbundle.Bundle, _ []string) (*ctxbundle.Bundle, *StageRun, string, error) {
			n := mcpCalls.Add(1)
			switch n {
			case 1:
				mcpEntered.Done()
				select {
				case <-mcpGate:
				case <-callCtx.Done():
					return b, nil, "failed", callCtx.Err()
				}
			case 2:
				// Soft failure returns warning + failed StageRun without blocking triage.
				out := b.Clone()
				out.Warnings = append(out.Warnings, "mcp hydration: temporary outage")
				return &out, &StageRun{
					Model:        task.Model{ID: task.DefaultHydratorModel},
					Rounds:       1,
					Usage:        task.Usage{Input: 10, Output: 5},
					AgentSeconds: 0.4,
					FinishedAt:   finishedAt,
					Why:          "the built-in default",
				}, "", errors.New("soft mcp error")
			case 3:
				planEntered.Done()
				select {
				case <-planGate:
				case <-callCtx.Done():
					return b, nil, "failed", callCtx.Err()
				}
			}
			out := b.Clone()
			out.Items = append(out.Items, ctxbundle.Item{
				ID:     "mcp-1",
				Kind:   "mcp",
				Source: "mcp:docs/search_docs",
				URL:    "https://docs.example.com/a",
				Body:   "hydrated plan content",
			})
			return &out, &StageRun{
				Model:        task.Model{ID: task.DefaultHydratorModel},
				Rounds:       1,
				Usage:        task.Usage{Input: 20, Output: 10},
				AgentSeconds: 0.5,
				FinishedAt:   finishedAt,
				Why:          "the built-in default",
			}, "hydrated", nil
		}

		mock := newAsyncModelMock()
		var sawWarning, planSawMCP atomic.Bool
		mock.triageFn = func(_ context.Context, in planner.Input) (Triage, error) {
			sawWarning.Store(in.Context != nil && len(in.Context.Warnings) == 1)
			return Triage{Workable: true, Kind: "bugfix", Risk: "low", Reason: "ok"}, nil
		}
		mock.planFn = func(_ context.Context, in planner.Input) (string, []string, error) {
			planSawMCP.Store(in.Context != nil && len(in.Context.Items) == 1 && in.Context.Items[0].Kind == "mcp")
			return "1. Plan", nil, nil
		}
		e.o.Triager = mock
		e.o.Planner = mock

		// Tick returns immediately while HydrateMCP runs in ModelPool.
		doneTick := make(chan error, 1)
		go func() { doneTick <- e.o.Tick(ctx) }()
		select {
		case err := <-doneTick:
			if err != nil {
				t.Fatalf("Tick = %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("Tick blocked on async HydrateMCP")
		}
		mcpEntered.Wait()

		// Cancel aborts in-flight HydrateMCP context cleanly.
		if _, err := e.o.Cancel("KW-12"); err != nil {
			t.Fatalf("Cancel = %v", err)
		}
		if err := e.o.Retry("KW-12"); err != nil {
			t.Fatalf("Retry = %v", err)
		}
		waitUntil(t, func() bool { return pool.canSubmit("KW-12") }, "pool slot released after cancel")

		close(mcpGate)
		wakes.Store(0)
		e.tick(t)
		waitUntil(t, func() bool { return wakes.Load() >= 1 }, "async HydrateMCP + Triage")
		e.tick(t)
		r := e.want(t, store.Triaged)
		if !sawWarning.Load() || len(r.Runs) != 1 || r.Runs[0].Stage != "hydrate" || r.Runs[0].Outcome != "failed" {
			t.Fatalf("after async soft failure: sawWarning=%v runs=%+v", sawWarning.Load(), r.Runs)
		}

		// Exercise stepTriagedAsync -> runPlan HydrateMCP, cancel in-flight, and recovery.
		e.tick(t)
		planEntered.Wait()
		pool.Cancel("KW-12")
		waitUntil(t, func() bool { return pool.canSubmit("KW-12") }, "plan slot released")
		close(planGate)
		wakes.Store(0)
		e.tick(t)
		waitUntil(t, func() bool { return wakes.Load() >= 1 }, "async HydrateMCP + Plan")
		e.tick(t)
		r = e.want(t, store.Queued)
		if !planSawMCP.Load() || len(r.Runs) != 2 || r.Runs[1].Stage != "hydrate" || r.Runs[1].Outcome != "hydrated" {
			t.Fatalf("after async plan hydration: planSawMCP=%v runs=%+v", planSawMCP.Load(), r.Runs)
		}
	})

	t.Run("sync and async routing forward candidate repo names to HydrateMCP", func(t *testing.T) {
		for _, async := range []bool{false, true} {
			e := newEnv(t)
			tk := e.src.tickets["KW-12"]
			tk.Repo = ""
			tk.Repos = nil
			e.src.tickets["KW-12"] = tk
			e.o.RouteRepos = func() ([]repoconfig.Config, error) {
				return []repoconfig.Config{
					{Name: "kodalitywasm"},
					{Name: "billing-api"},
				}, nil
			}
			e.o.LoadContext = func(recordID string) (*ctxbundle.Bundle, error) {
				return &ctxbundle.Bundle{Version: 1, RecordID: recordID}, nil
			}
			var mu sync.Mutex
			var gotCands []string
			e.o.HydrateMCP = func(_ context.Context, _ store.Record, b *ctxbundle.Bundle, cands []string) (*ctxbundle.Bundle, *StageRun, string, error) {
				mu.Lock()
				gotCands = slices.Clone(cands)
				mu.Unlock()
				return b, nil, "", nil
			}
			mock := newAsyncModelMock()
			mock.routeFn = func(_ context.Context, _ planner.Input, _ []repoconfig.Config) ([]string, error) {
				return []string{"kodalitywasm"}, nil
			}
			mock.triageFn = func(_ context.Context, _ planner.Input) (Triage, error) {
				return Triage{Workable: true, Kind: "bugfix", Risk: "low", Reason: "ok"}, nil
			}
			e.o.Triager = mock
			e.o.Planner = mock
			if async {
				pool := NewModelPool(1)
				defer pool.Close()
				var wakes atomic.Int32
				pool.SetWake(func() { wakes.Add(1) })
				e.o.Pool = pool
				e.tick(t)
				waitUntil(t, func() bool { return wakes.Load() >= 1 }, "async route + HydrateMCP")
				e.tick(t)
			} else {
				e.tick(t)
			}
			r := e.want(t, store.Triaged)
			if r.Ticket.Repo != "kodalitywasm" {
				t.Fatalf("async=%v routed repo = %q, want kodalitywasm", async, r.Ticket.Repo)
			}
			mu.Lock()
			seen := slices.Clone(gotCands)
			mu.Unlock()
			if !slices.Equal(seen, []string{"kodalitywasm", "billing-api"}) {
				t.Fatalf("async=%v HydrateMCP candidateRepos = %v, want [kodalitywasm billing-api]", async, seen)
			}
		}
	})
}
