package orchestrator

import (
	"context"
	"errors"
	"fmt"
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
	var gotScopes []planner.HydrateScope
	var gotDiscussions [][]string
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
	e.o.Hydrate = func(_ context.Context, rec store.Record, scope planner.HydrateScope) (*ctxbundle.Bundle, *StageRun, string, error) {
		hydrateCalls++
		gotScopes = append(gotScopes, scope)
		gotDiscussions = append(gotDiscussions, slices.Clone(rec.Discussion))
		cp := cached.Clone()
		cp.RecordID = rec.ID
		return &cp, nil, "", nil
	}
	e.o.LoadContext = func(recordID string) (*ctxbundle.Bundle, error) {
		loadCalls++
		cp := cached.Clone()
		cp.RecordID = recordID
		return &cp, nil
	}
	mock := newAsyncModelMock()
	mock.planFn = func(_ context.Context, in planner.Input) (string, []string, error) {
		return "1. Fix it", nil, nil
	}
	e.o.Planner = mock

	e.o.NeedsApproval = func(store.Record) bool { return true }
	e.src.postedAt = e.o.Now()
	e.tick(t) // intake + Found -> Triaged (hydrates post-route with no Triager)
	e.want(t, store.Triaged)
	if hydrateCalls != 1 || gotScopes[0] != planner.HydrateScopeTriage {
		t.Fatalf("after Found: hydrateCalls=%d scopes=%v, want 1 [triage]", hydrateCalls, gotScopes)
	}
	e.tick(t) // Triaged -> Planned (hydrates with HydrateScopePlan)
	e.want(t, store.Planned)
	if hydrateCalls != 2 || gotScopes[1] != planner.HydrateScopePlan {
		t.Fatalf("after Triaged: hydrateCalls=%d scopes=%v, want 2 [triage plan]", hydrateCalls, gotScopes)
	}
	e.tick(t) // Planned -> Approval
	e.want(t, store.Approval)

	// Human asks to replan with extra URL context in Approval comment.
	// approval() itself does NOT run hydration; the next Triaged planning pass runs unified hydration with Discussion.
	e.say(1, "/replan please check https://wiki.example.com/design")
	e.tick(t) // Approval -> Triaged (no hydration inside approval())
	e.want(t, store.Triaged)
	if hydrateCalls != 2 {
		t.Fatalf("approval() unexpectedly hydrated: hydrateCalls=%d, want 2", hydrateCalls)
	}
	e.tick(t) // Triaged -> Planned (hydrates with Discussion carrying replan URL)
	e.want(t, store.Planned)
	if hydrateCalls != 3 || gotScopes[2] != planner.HydrateScopePlan || len(gotDiscussions[2]) != 1 {
		t.Fatalf("after replan hydrateCalls=%d scopes=%v gotDiscussions=%v", hydrateCalls, gotScopes, gotDiscussions)
	}
	if !strings.Contains(gotDiscussions[2][0], "https://wiki.example.com/design") {
		t.Fatalf("gotDiscussions[2] = %v, want replan comment URL", gotDiscussions[2])
	}
	e.tick(t) // Planned -> Approval
	e.want(t, store.Approval)
	e.say(2, "/approve")
	e.tick(t) // Approval -> Queued (loads cached context without re-hydrating)
	r := e.want(t, store.Queued)
	if r.Task.Context == nil || r.Task.Context.RecordID != "KW-12" || len(r.Task.Context.Attachments) != 1 {
		t.Fatalf("queued Task.Context = %+v", r.Task.Context)
	}
	if hydrateCalls != 3 || loadCalls == 0 {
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
	if hydrateCalls != 3 || loadCalls <= beforeRetryLoad {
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

	var maxUserAtts []ctxbundle.Attachment
	for i := 0; i < ctxbundle.MaxConfigFiles; i++ {
		maxUserAtts = append(maxUserAtts, ctxbundle.Attachment{
			Name:     fmt.Sprintf("%012x-file-%03d.log", i+1, i+1),
			OrigName: fmt.Sprintf("application-log-%03d.log", i+1),
			SourceID: fmt.Sprintf("jira:%d", i+1),
			Source:   "jira",
			MIME:     "text/plain",
			Kind:     "text",
			Size:     1024,
			SHA256:   strings.Repeat("d", 64),
			Summary:  strings.Repeat("s", 160),
		})
	}
	tkMaxFiles := task.Task{
		ID: "KW-12", Kind: task.KindNew, Repo: "r", BaseRef: "main",
		Context: &ctxbundle.Bundle{Version: 1, RecordID: "KW-12", Attachments: maxUserAtts},
	}
	o.fitTaskContext(&tkMaxFiles)
	if tkMaxFiles.Context == nil || len(tkMaxFiles.Context.Attachments) != ctxbundle.MaxConfigFiles || !taskContextFits(tkMaxFiles) {
		t.Fatalf("tkMaxFiles.Context = %+v, want all %d user attachments preserved within MaxInlineJSONBytes", tkMaxFiles.Context, ctxbundle.MaxConfigFiles)
	}

	var manyAtts []ctxbundle.Attachment
	for i := 0; i < 400; i++ {
		manyAtts = append(manyAtts, ctxbundle.Attachment{Name: fmt.Sprintf("%03d-%s", i, strings.Repeat("a", 76)), Kind: "text", Summary: strings.Repeat("s", 120), SHA256: strings.Repeat("d", 64)})
	}
	tkTooMany := task.Task{
		ID: "KW-12", Kind: task.KindNew, Repo: "r", BaseRef: "main",
		Context: &ctxbundle.Bundle{Version: 1, RecordID: "KW-12", Attachments: manyAtts},
	}
	o.fitTaskContext(&tkTooMany)
	if tkTooMany.Context != nil {
		t.Fatalf("tkTooMany.Context = %+v, want nil when even minimal user attachment manifests exceed MaxInlineJSONBytes", tkTooMany.Context)
	}

	// When Plan leaves only enough room in queue.MaxItem for attachments-only Context,
	// fitTaskContext drops items/links and keeps Attachments; when even that won't fit, Context becomes nil.
	baseTask := task.Task{ID: "KW-12", Kind: task.KindNew, Repo: "r", BaseRef: "main"}
	baseEncoded, err := queue.EncodeItem(queue.Item{Task: baseTask})
	if err != nil {
		t.Fatal(err)
	}
	tkAttachOnly := baseTask
	tkAttachOnly.Plan = strings.Repeat("p", queue.MaxItem-len(baseEncoded)-500)
	tkAttachOnly.Context = &ctxbundle.Bundle{
		Version:     1,
		RecordID:    "KW-12",
		Items:       []ctxbundle.Item{{ID: "i", Kind: "comment", Body: strings.Repeat("b", 550)}},
		Attachments: []ctxbundle.Attachment{{Name: "01-trace.log", Kind: "text", Size: 64, SHA256: strings.Repeat("c", 64)}},
	}
	o.fitTaskContext(&tkAttachOnly)
	if tkAttachOnly.Context == nil || len(tkAttachOnly.Context.Items) != 0 || len(tkAttachOnly.Context.Attachments) != 1 || !taskContextFits(tkAttachOnly) {
		t.Fatalf("tkAttachOnly.Context = %+v, want attachments-only trim", tkAttachOnly.Context)
	}

	tkNoRoom := baseTask
	tkNoRoom.Plan = strings.Repeat("p", queue.MaxItem-len(baseEncoded)-20)
	tkNoRoom.Context = &ctxbundle.Bundle{
		Version:     1,
		RecordID:    "KW-12",
		Attachments: []ctxbundle.Attachment{{Name: "01-trace.log", Kind: "text", Size: 64, SHA256: strings.Repeat("c", 64)}},
	}
	o.fitTaskContext(&tkNoRoom)
	if tkNoRoom.Context != nil {
		t.Fatalf("expected unencodable Context to be dropped, got %+v", tkNoRoom.Context)
	}
}

func TestOrchestratorUnifiedHydrationSyncAndAsync(t *testing.T) {
	t.Parallel()
	t.Run("sync lifecycle telemetry fingerprint skip and recycling", func(t *testing.T) {
		e := newEnv(t)
		var mu sync.Mutex
		cached := &ctxbundle.Bundle{
			Version:         1,
			RecordID:        "KW-12",
			UnresolvedLinks: []ctxbundle.Link{{URL: "https://docs.example.com/spec", Host: "docs.example.com"}},
		}
		var hydrateCalls, mcpRuns, loadCalls int
		var lastDiscLen int
		var triageSawMCP, planSawMCP bool

		e.o.Hydrate = func(_ context.Context, rec store.Record, scope planner.HydrateScope) (*ctxbundle.Bundle, *StageRun, string, error) {
			mu.Lock()
			defer mu.Unlock()
			hydrateCalls++
			if len(rec.Discussion) > lastDiscLen {
				lastDiscLen = len(rec.Discussion)
				cached.UnresolvedLinks = append(cached.UnresolvedLinks, ctxbundle.Link{URL: "https://docs.example.com/replan", Host: "docs.example.com"})
			}
			out := cached.Clone()
			out.RecordID = rec.ID
			ranMCP := false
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
					ranMCP = true
				}
			}
			cached = &out
			cp := out.Clone()
			if !ranMCP {
				// Simulate MCPFingerprint fast-skip (zero tokens, nil StageRun).
				return &cp, nil, "", nil
			}
			mcpRuns++
			outcome := "hydrated"
			if mcpRuns == 2 {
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

		e.tick(t) // Found -> Triaged (unified Layer 1 + Layer 2)
		r := e.want(t, store.Triaged)
		if !triageSawMCP || hydrateCalls != 1 || mcpRuns != 1 || len(r.Runs) != 1 || r.Runs[0].Stage != "hydrate" || r.Runs[0].Outcome != "hydrated" || r.Tokens != 0 || r.Attempts != 0 {
			t.Fatalf("after Found: triageSawMCP=%v hydrateCalls=%d mcpRuns=%d record=%+v", triageSawMCP, hydrateCalls, mcpRuns, r)
		}

		e.tick(t) // Triaged -> Planned (calls unified hydrator; MCP fast-skips via fingerprint)
		r = e.want(t, store.Planned)
		if !planSawMCP || hydrateCalls != 2 || mcpRuns != 1 || len(r.Runs) != 1 {
			t.Fatalf("after Triaged: planSawMCP=%v hydrateCalls=%d mcpRuns=%d runs=%+v", planSawMCP, hydrateCalls, mcpRuns, r.Runs)
		}
		e.tick(t) // Planned -> Approval
		e.want(t, store.Approval)

		// /replan reply carries a new URL -> approval() moves to Triaged without hydrating,
		// then Triaged planning runs unified hydration with Discussion.
		e.say(1, "/replan check https://docs.example.com/replan")
		e.tick(t)
		e.want(t, store.Triaged)
		if hydrateCalls != 2 {
			t.Fatalf("approval() should not hydrate directly: hydrateCalls=%d", hydrateCalls)
		}
		e.tick(t) // Triaged -> Planned (unified hydration picks up new replan URL)
		r = e.want(t, store.Planned)
		if hydrateCalls != 3 || mcpRuns != 2 || len(r.Runs) != 2 || r.Runs[1].Stage != "hydrate" || r.Runs[1].Outcome != "hydrated" {
			t.Fatalf("after replan: hydrateCalls=%d mcpRuns=%d runs=%+v", hydrateCalls, mcpRuns, r.Runs)
		}

		e.tick(t) // Planned -> Approval
		e.say(2, "/approve")
		e.tick(t) // Approval -> Queued (recycles cache)
		e.want(t, store.Queued)
		if hydrateCalls != 3 || mcpRuns != 2 || loadCalls == 0 {
			t.Fatalf("after approve: hydrate=%d mcpRuns=%d load=%d", hydrateCalls, mcpRuns, loadCalls)
		}

		// Continue recycles cache without re-running hydrator.
		e.work(t, task.NeedsHuman, "paused")
		e.tick(t)
		e.want(t, store.Waiting)
		e.o.HasPatch = func(task.Task) error { return nil }
		if err := e.o.Continue("KW-12"); err != nil {
			t.Fatalf("Continue = %v", err)
		}
		e.tick(t)
		e.want(t, store.Queued)
		if hydrateCalls != 3 {
			t.Fatalf("Continue must recycle cache: hydrateCalls=%d", hydrateCalls)
		}

		// PR resolve recycles cache without re-running hydrator.
		e.work(t, task.ReadyForPR, "done")
		e.tick(t)
		e.want(t, store.Published)
		e.gh.plans = []flow.Plan{{Task: &task.Task{
			ID: "kodalitywasm-pr7-r1", Kind: task.KindResolve, Repo: "kodalitywasm", BaseRef: "main",
			PR: &task.PullRequest{Number: 7, Round: 1},
		}, Reason: "1 thread"}}
		e.tick(t)
		e.want(t, store.Fixing)
		if hydrateCalls != 3 {
			t.Fatalf("resolve round must not re-call hydrator: hydrateCalls=%d", hydrateCalls)
		}
	})

	t.Run("hydrateRecord fallbacks", func(t *testing.T) {
		orig := &ctxbundle.Bundle{Version: 1, RecordID: "KW-12"}
		var rec store.Record
		rec.ID = "KW-12"
		rec.Source = "jira"
		rec.Ticket = tickets.Ticket{Source: "jira", Key: "KW-12"}
		now := time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC)

		o := &Orchestrator{
			Hydrate: func(_ context.Context, _ store.Record, _ planner.HydrateScope) (*ctxbundle.Bundle, *StageRun, string, error) {
				return nil, &StageRun{
					Model:      task.Model{ID: task.DefaultHydratorModel},
					Rounds:     1,
					FinishedAt: now,
				}, "", errors.New("boom")
			},
			LoadContext: func(string) (*ctxbundle.Bundle, error) { return orig, nil },
		}
		got := o.hydrateRecord(ctx, &rec, planner.HydrateScopeTriage, now)
		if got != orig || len(rec.Runs) != 1 || rec.Runs[0].Stage != "hydrate" || rec.Runs[0].Outcome != "failed" {
			t.Fatalf("hydrateRecord fallback = %v, runs=%+v", got == orig, rec.Runs)
		}
		oNil := &Orchestrator{
			Hydrate: func(_ context.Context, _ store.Record, _ planner.HydrateScope) (*ctxbundle.Bundle, *StageRun, string, error) {
				return nil, nil, "", nil
			},
		}
		if gotNil := oNil.hydrateRecord(ctx, &rec, planner.HydrateScopeTriage, now); gotNil != nil {
			t.Fatalf("hydrateRecord(nil, nil) = %+v, want nil", gotNil)
		}

		// runHydration covers nil-fn LoadContext fallback, soft-error LoadContext fallback, and nil return.
		var mr modelResult
		bNilFn, okNilFn := runHydration(ctx, rec, planner.HydrateScopeTriage, nil, func(string) (*ctxbundle.Bundle, error) { return orig, nil }, &mr)
		if !okNilFn || bNilFn != orig {
			t.Fatalf("runHydration(nil fn) = (%v, %v), want cached bundle", bNilFn == orig, okNilFn)
		}
		bErrCache, okErrCache := runHydration(ctx, rec, planner.HydrateScopeTriage, func(context.Context, store.Record, planner.HydrateScope) (*ctxbundle.Bundle, *StageRun, string, error) {
			return nil, nil, "", errors.New("hydrate failed")
		}, func(string) (*ctxbundle.Bundle, error) { return orig, nil }, &mr)
		if !okErrCache || bErrCache != orig {
			t.Fatalf("runHydration(err fallback) = (%v, %v), want cached bundle", bErrCache == orig, okErrCache)
		}
		bEmpty, okEmpty := runHydration(ctx, rec, planner.HydrateScopeTriage, func(context.Context, store.Record, planner.HydrateScope) (*ctxbundle.Bundle, *StageRun, string, error) {
			return nil, nil, "", nil
		}, nil, &mr)
		if !okEmpty || bEmpty != nil {
			t.Fatalf("runHydration(empty) = (%+v, %v), want (nil, true)", bEmpty, okEmpty)
		}
	})

	t.Run("async pool execution soft failure cancel and no-triager fallback", func(t *testing.T) {
		e := newEnv(t)
		pool := NewModelPool(1)
		defer pool.Close()
		var wakes atomic.Int32
		pool.SetWake(func() { wakes.Add(1) })
		e.o.Pool = pool

		finishedAt := time.Date(2026, 10, 13, 12, 0, 10, 0, time.UTC)
		var hydEntered, planEntered sync.WaitGroup
		hydEntered.Add(1)
		planEntered.Add(1)
		hydGate := make(chan struct{})
		planGate := make(chan struct{})
		var hydCalls atomic.Int32
		e.o.Hydrate = func(callCtx context.Context, rec store.Record, scope planner.HydrateScope) (*ctxbundle.Bundle, *StageRun, string, error) {
			n := hydCalls.Add(1)
			base := ctxbundle.Bundle{
				Version:         1,
				RecordID:        rec.ID,
				UnresolvedLinks: []ctxbundle.Link{{URL: "https://docs.example.com/a", Host: "docs.example.com"}},
			}
			switch n {
			case 1:
				hydEntered.Done()
				select {
				case <-hydGate:
				case <-callCtx.Done():
					return nil, nil, "failed", callCtx.Err()
				}
			case 2:
				// Soft failure returns warning + failed StageRun without blocking triage.
				base.Warnings = append(base.Warnings, "mcp hydration: temporary outage")
				return &base, &StageRun{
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
					return nil, nil, "failed", callCtx.Err()
				}
			}
			base.Items = append(base.Items, ctxbundle.Item{
				ID:     "mcp-1",
				Kind:   "mcp",
				Source: "mcp:docs/search_docs",
				URL:    "https://docs.example.com/a",
				Body:   "hydrated plan content",
			})
			return &base, &StageRun{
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

		// Tick returns immediately while unified Hydrate runs in ModelPool.
		doneTick := make(chan error, 1)
		go func() { doneTick <- e.o.Tick(ctx) }()
		select {
		case err := <-doneTick:
			if err != nil {
				t.Fatalf("Tick = %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("Tick blocked on async Hydrate")
		}
		hydEntered.Wait()

		// Pause aborts in-flight Hydrate context cleanly.
		if _, err := e.o.Pause("KW-12"); err != nil {
			t.Fatalf("Pause = %v", err)
		}
		if err := e.o.Retry("KW-12"); err != nil {
			t.Fatalf("Retry = %v", err)
		}
		waitUntil(t, func() bool { return pool.canSubmit("KW-12") }, "pool slot released after cancel")

		close(hydGate)
		wakes.Store(0)
		e.tick(t)
		waitUntil(t, func() bool { return wakes.Load() >= 1 }, "async Hydrate + Triage")
		e.tick(t)
		r := e.want(t, store.Triaged)
		if !sawWarning.Load() || len(r.Runs) != 1 || r.Runs[0].Stage != "hydrate" || r.Runs[0].Outcome != "failed" {
			t.Fatalf("after async soft failure: sawWarning=%v runs=%+v", sawWarning.Load(), r.Runs)
		}

		// Exercise stepTriagedAsync -> runPlan Hydrate, cancel in-flight, and recovery.
		e.tick(t)
		planEntered.Wait()
		pool.Cancel("KW-12")
		waitUntil(t, func() bool { return pool.canSubmit("KW-12") }, "plan slot released")
		close(planGate)
		wakes.Store(0)
		e.tick(t)
		waitUntil(t, func() bool { return wakes.Load() >= 1 }, "async Hydrate + Plan")
		e.tick(t)
		r = e.want(t, store.Queued)
		if !planSawMCP.Load() || len(r.Runs) != 2 || r.Runs[1].Stage != "hydrate" || r.Runs[1].Outcome != "hydrated" {
			t.Fatalf("after async plan hydration: planSawMCP=%v runs=%+v", planSawMCP.Load(), r.Runs)
		}

		// No-Triager async run executes unified Hydrate inside ModelPool off the tick loop,
		// and unrouted tickets skip hydration completely.
		eNoTr := newEnv(t)
		poolNoTr := NewModelPool(1)
		defer poolNoTr.Close()
		var noTrWakes atomic.Int32
		poolNoTr.SetWake(func() { noTrWakes.Add(1) })
		eNoTr.o.Pool = poolNoTr
		var noTrHydCalls atomic.Int32
		var noTrScope atomic.Value
		eNoTr.o.Hydrate = func(_ context.Context, rec store.Record, scope planner.HydrateScope) (*ctxbundle.Bundle, *StageRun, string, error) {
			noTrHydCalls.Add(1)
			noTrScope.Store(scope)
			return &ctxbundle.Bundle{Version: 1, RecordID: rec.ID}, &StageRun{
				Model:      task.Model{ID: task.DefaultHydratorModel},
				Rounds:     1,
				FinishedAt: finishedAt,
			}, "hydrated", nil
		}
		eNoTr.tick(t) // submits no-triager hydration to ModelPool
		waitUntil(t, func() bool { return noTrWakes.Load() >= 1 }, "async no-triager Hydrate")
		eNoTr.tick(t) // collects hydration -> Triaged -> Planned (Planner == nil)
		rNoTr := eNoTr.want(t, store.Planned)
		if noTrHydCalls.Load() != 1 || noTrScope.Load() != planner.HydrateScopeTriage || len(rNoTr.Runs) != 1 || rNoTr.Runs[0].Stage != store.StageHydrate {
			t.Fatalf("async no-triager: calls=%d scope=%v runs=%+v", noTrHydCalls.Load(), noTrScope.Load(), rNoTr.Runs)
		}

		// No-Triager async run with unrouted ticket skips hydration and moves to Waiting.
		eNoTrUn := newEnv(t)
		poolNoTrUn := NewModelPool(1)
		defer poolNoTrUn.Close()
		eNoTrUn.o.Pool = poolNoTrUn
		tkNoTrUn := eNoTrUn.src.tickets["KW-12"]
		tkNoTrUn.Repo = ""
		tkNoTrUn.Repos = nil
		tkNoTrUn.Unrouted = "names no repo"
		eNoTrUn.src.tickets["KW-12"] = tkNoTrUn
		var unNoTrCalls atomic.Int32
		eNoTrUn.o.Hydrate = func(_ context.Context, _ store.Record, _ planner.HydrateScope) (*ctxbundle.Bundle, *StageRun, string, error) {
			unNoTrCalls.Add(1)
			return nil, nil, "", nil
		}
		eNoTrUn.tick(t)
		eNoTrUn.want(t, store.Waiting)
		if unNoTrCalls.Load() != 0 {
			t.Fatalf("async no-triager unrouted called Hydrate %d times, want 0", unNoTrCalls.Load())
		}

		// No-Triager async run while paused does not submit hydration.
		eNoTrPaused := newEnv(t)
		poolNoTrPaused := NewModelPool(1)
		defer poolNoTrPaused.Close()
		eNoTrPaused.o.Pool = poolNoTrPaused
		eNoTrPaused.o.Paused = func() bool { return true }
		var pausedNoTrCalls atomic.Int32
		eNoTrPaused.o.Hydrate = func(_ context.Context, _ store.Record, _ planner.HydrateScope) (*ctxbundle.Bundle, *StageRun, string, error) {
			pausedNoTrCalls.Add(1)
			return nil, nil, "", nil
		}
		eNoTrPaused.tick(t)
		eNoTrPaused.want(t, store.Found)
		if pausedNoTrCalls.Load() != 0 {
			t.Fatalf("async no-triager paused called Hydrate %d times, want 0", pausedNoTrCalls.Load())
		}
	})

	t.Run("post-route hydration ordering hydration-free Route and skip on unroutable", func(t *testing.T) {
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
			var order []string
			var hydRepo string
			var routeHadContext bool
			e.o.Hydrate = func(_ context.Context, rec store.Record, scope planner.HydrateScope) (*ctxbundle.Bundle, *StageRun, string, error) {
				if scope == planner.HydrateScopePlan {
					return &ctxbundle.Bundle{Version: 1, RecordID: rec.ID}, nil, "", nil
				}
				mu.Lock()
				order = append(order, "hydrate")
				hydRepo = rec.Ticket.Repo
				mu.Unlock()
				return &ctxbundle.Bundle{Version: 1, RecordID: rec.ID}, nil, "", nil
			}
			mock := newAsyncModelMock()
			mock.routeFn = func(_ context.Context, in planner.Input, _ []repoconfig.Config) ([]string, error) {
				mu.Lock()
				order = append(order, "route")
				routeHadContext = in.Context != nil || in.ContextDir != ""
				mu.Unlock()
				return []string{"kodalitywasm"}, nil
			}
			mock.triageFn = func(_ context.Context, _ planner.Input) (Triage, error) {
				mu.Lock()
				order = append(order, "triage")
				mu.Unlock()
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
				waitUntil(t, func() bool { return wakes.Load() >= 1 }, "async route + Hydrate")
				e.tick(t)
			} else {
				e.tick(t)
			}
			r := e.want(t, store.Triaged)
			if r.Ticket.Repo != "kodalitywasm" {
				t.Fatalf("async=%v routed repo = %q, want kodalitywasm", async, r.Ticket.Repo)
			}
			mu.Lock()
			gotOrder := slices.Clone(order)
			gotRepo := hydRepo
			gotRouteCtx := routeHadContext
			mu.Unlock()
			if gotRouteCtx {
				t.Fatalf("async=%v Route received non-nil Context", async)
			}
			if !slices.Equal(gotOrder, []string{"route", "hydrate", "triage"}) || gotRepo != "kodalitywasm" {
				t.Fatalf("async=%v order=%v hydRepo=%q, want [route hydrate triage] with kodalitywasm", async, gotOrder, gotRepo)
			}

			// Unroutable ticket must never invoke Hydrate (neither native nor MCP).
			eUn := newEnv(t)
			tkUn := eUn.src.tickets["KW-12"]
			tkUn.Repo = ""
			tkUn.Repos = nil
			tkUn.Unrouted = "names no repo"
			eUn.src.tickets["KW-12"] = tkUn
			eUn.o.RouteRepos = e.o.RouteRepos
			var unCalls atomic.Int32
			eUn.o.Hydrate = func(_ context.Context, _ store.Record, _ planner.HydrateScope) (*ctxbundle.Bundle, *StageRun, string, error) {
				unCalls.Add(1)
				return nil, nil, "", nil
			}
			unMock := newAsyncModelMock()
			unMock.routeFn = func(_ context.Context, _ planner.Input, _ []repoconfig.Config) ([]string, error) {
				return nil, nil
			}
			eUn.o.Triager = unMock
			eUn.o.Planner = unMock
			if async {
				pool := NewModelPool(1)
				defer pool.Close()
				var wakes atomic.Int32
				pool.SetWake(func() { wakes.Add(1) })
				eUn.o.Pool = pool
				eUn.tick(t)
				waitUntil(t, func() bool { return wakes.Load() >= 1 }, "async unrouted")
				eUn.tick(t)
			} else {
				eUn.tick(t)
			}
			eUn.want(t, store.Waiting)
			if unCalls.Load() != 0 {
				t.Fatalf("async=%v Hydrate called %d times for unroutable ticket, want 0", async, unCalls.Load())
			}
		}
	})

	t.Run("CheckoutHydrator avoids duplicate Hydrate and records StageHydrate", func(t *testing.T) {
		for _, async := range []bool{false, true} {
			e := newEnv(t)
			var dupCalls atomic.Int32
			e.o.Hydrate = func(_ context.Context, _ store.Record, _ planner.HydrateScope) (*ctxbundle.Bundle, *StageRun, string, error) {
				dupCalls.Add(1)
				return nil, nil, "", nil
			}
			now := e.o.Now()
			ch := &checkoutHydrateMock{
				triageStageFn: func(_ context.Context, in planner.Input) (Triage, *StageRun, error) {
					if in.HydrateScope != planner.HydrateScopeTriage || in.Context != nil {
						t.Errorf("async=%v triage HydrateScope=%q Context=%+v", async, in.HydrateScope, in.Context)
					}
					return Triage{Workable: true, Kind: "bugfix", Risk: "low", Reason: "ok"}, &StageRun{
						Model:      task.Model{ID: task.DefaultPlanModel},
						Rounds:     1,
						FinishedAt: now,
						HydrateRun: &StageRun{
							Model:      task.Model{ID: task.DefaultHydratorModel},
							Rounds:     1,
							Usage:      task.Usage{Input: 30, Output: 10},
							FinishedAt: now,
						},
						HydrateOutcome: "hydrated",
					}, nil
				},
			}
			e.o.Triager = ch
			e.o.Planner = ch
			ch.planStageFn = func(_ context.Context, in planner.Input) (string, *StageRun, error) {
				if in.HydrateScope != planner.HydrateScopePlan || in.Context != nil {
					t.Errorf("async=%v plan HydrateScope=%q Context=%+v", async, in.HydrateScope, in.Context)
				}
				return "1. Edit file", &StageRun{
					Model:      task.Model{ID: task.DefaultPlanModel},
					Rounds:     1,
					FinishedAt: now,
					HydrateRun: &StageRun{
						Model:      task.Model{ID: task.DefaultHydratorModel},
						Rounds:     1,
						Usage:      task.Usage{Input: 20, Output: 5},
						FinishedAt: now,
					},
					HydrateOutcome: "hydrated",
				}, nil
			}
			if async {
				pool := NewModelPool(1)
				defer pool.Close()
				var wakes atomic.Int32
				pool.SetWake(func() { wakes.Add(1) })
				e.o.Pool = pool
				e.tick(t)
				waitUntil(t, func() bool { return wakes.Load() >= 1 }, "async checkout hydrate triage")
				e.tick(t)
				r := e.want(t, store.Triaged)
				if dupCalls.Load() != 0 {
					t.Fatalf("async=true o.Hydrate called %d times despite CheckoutHydrator", dupCalls.Load())
				}
				if len(r.Runs) != 2 || r.Runs[0].Stage != store.StageHydrate || r.Runs[0].Outcome != "hydrated" || r.Runs[1].Stage != store.StageTriage {
					t.Fatalf("async=true runs = %+v, want [hydrate, triage]", r.Runs)
				}
				// Plan step always passes HydrateScopePlan to CheckoutHydrator.
				waitUntil(t, func() bool { return wakes.Load() >= 2 }, "async checkout hydrate plan")
				e.tick(t)
				r = e.want(t, store.Queued)
				if len(r.Runs) != 4 || r.Runs[2].Stage != store.StageHydrate || r.Runs[3].Stage != store.StagePlan {
					t.Fatalf("async=true plan runs = %+v, want [hydrate, triage, hydrate, plan]", r.Runs)
				}
			} else {
				e.tick(t)
				r := e.want(t, store.Triaged)
				if dupCalls.Load() != 0 {
					t.Fatalf("async=false o.Hydrate called %d times despite CheckoutHydrator", dupCalls.Load())
				}
				if len(r.Runs) != 2 || r.Runs[0].Stage != store.StageHydrate || r.Runs[0].Outcome != "hydrated" || r.Runs[1].Stage != store.StageTriage {
					t.Fatalf("async=false runs = %+v, want [hydrate, triage]", r.Runs)
				}
				e.tick(t)
				r = e.want(t, store.Planned)
				if len(r.Runs) != 4 || r.Runs[2].Stage != store.StageHydrate || r.Runs[3].Stage != store.StagePlan {
					t.Fatalf("async=false plan runs = %+v, want [hydrate, triage, hydrate, plan]", r.Runs)
				}
			}

			// Combined TriageAndPlan with CheckoutHydrator (sync and async).
			eComb := newEnv(t)
			var combDup atomic.Int32
			eComb.o.Hydrate = func(_ context.Context, _ store.Record, _ planner.HydrateScope) (*ctxbundle.Bundle, *StageRun, string, error) {
				combDup.Add(1)
				return nil, nil, "", nil
			}
			chComb := &checkoutHydrateMock{
				combine: true,
				combinedStageFn: func(_ context.Context, in planner.Input) (CombinedTriagePlan, *StageRun, error) {
					if in.HydrateScope != planner.HydrateScopeTriagePlan || in.Context != nil {
						t.Errorf("async=%v combined HydrateScope=%q Context=%+v", async, in.HydrateScope, in.Context)
					}
					return CombinedTriagePlan{
						Triage: Triage{Workable: true, Kind: "bugfix", Risk: "low", Reason: "ok"},
						Plan:   "1. Fix bug",
					}, &StageRun{
						Model:      task.Model{ID: task.DefaultPlanModel},
						Rounds:     1,
						FinishedAt: now,
						HydrateRun: &StageRun{
							Model:      task.Model{ID: task.DefaultHydratorModel},
							Rounds:     1,
							Usage:      task.Usage{Input: 25, Output: 8},
							FinishedAt: now,
						},
						HydrateOutcome: "hydrated",
					}, nil
				},
			}
			eComb.o.Triager = chComb
			eComb.o.Planner = chComb
			var rc store.Record
			if async {
				pool := NewModelPool(1)
				defer pool.Close()
				var wakes atomic.Int32
				pool.SetWake(func() { wakes.Add(1) })
				eComb.o.Pool = pool
				eComb.tick(t)
				waitUntil(t, func() bool { return wakes.Load() >= 1 }, "async checkout combined")
				eComb.tick(t)
				rc = eComb.want(t, store.Queued)
			} else {
				eComb.tick(t)
				rc = eComb.want(t, store.Planned)
			}
			if combDup.Load() != 0 {
				t.Fatalf("async=%v combined Hydrate called %d times, want 0", async, combDup.Load())
			}
			if len(rc.Runs) != 2 || rc.Runs[0].Stage != store.StageHydrate || rc.Runs[1].Stage != store.StagePlan {
				t.Fatalf("async=%v combined runs = %+v, want [hydrate, plan]", async, rc.Runs)
			}
		}

		// extractHydrateRun returns nil primary StageRun when only HydrateRun is populated.
		hOnly := &StageRun{Model: task.Model{ID: task.DefaultHydratorModel}, Rounds: 1}
		primary, extracted, outcome := extractHydrateRun(&StageRun{HydrateRun: hOnly, HydrateOutcome: "hydrated"})
		if primary != nil || extracted != hOnly || outcome != "hydrated" {
			t.Fatalf("extractHydrateRun(hydrate-only) = (%+v, %+v, %q)", primary, extracted, outcome)
		}
	})
}

type checkoutHydrateMock struct {
	combine         bool
	triageStageFn   func(context.Context, planner.Input) (Triage, *StageRun, error)
	combinedStageFn func(context.Context, planner.Input) (CombinedTriagePlan, *StageRun, error)
	planStageFn     func(context.Context, planner.Input) (string, *StageRun, error)
}

func (m *checkoutHydrateMock) HandlesHydration() bool { return true }

func (m *checkoutHydrateMock) CanCombine(p any) bool { return m.combine && p == m }

func (m *checkoutHydrateMock) Triage(ctx context.Context, in planner.Input) (Triage, error) {
	tr, _, err := m.triageStageFn(ctx, in)
	return tr, err
}

func (m *checkoutHydrateMock) TriageStage(ctx context.Context, in planner.Input) (Triage, *StageRun, error) {
	return m.triageStageFn(ctx, in)
}

func (m *checkoutHydrateMock) TriageAndPlan(ctx context.Context, in planner.Input) (CombinedTriagePlan, error) {
	c, _, err := m.combinedStageFn(ctx, in)
	return c, err
}

func (m *checkoutHydrateMock) TriageAndPlanStage(ctx context.Context, in planner.Input) (CombinedTriagePlan, *StageRun, error) {
	return m.combinedStageFn(ctx, in)
}

func (m *checkoutHydrateMock) Plan(ctx context.Context, in planner.Input) (string, error) {
	p, _, err := m.planStageFn(ctx, in)
	return p, err
}

func (m *checkoutHydrateMock) PlanStage(ctx context.Context, in planner.Input) (string, *StageRun, error) {
	return m.planStageFn(ctx, in)
}
