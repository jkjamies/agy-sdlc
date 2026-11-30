package orchestrator

import (
	"context"
	"strings"
	"testing"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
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
