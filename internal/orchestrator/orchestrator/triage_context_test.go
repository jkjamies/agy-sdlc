package orchestrator

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
	"github.com/jkjamies/agy-sdlc/internal/planner/planner"
	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

type triageFunc func(context.Context, planner.Input) (Triage, error)

func (f triageFunc) Triage(ctx context.Context, in planner.Input) (Triage, error) { return f(ctx, in) }

type planFunc func(context.Context, planner.Input) (string, error)

func (f planFunc) Plan(ctx context.Context, in planner.Input) (string, error) { return f(ctx, in) }

func TestTriageContextBridgesTriageToPlanAndClearsOnInvalidation(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	synTok := strings.Join([]string{"gh", "p_"}, "") + strings.Repeat("a1B2", 9)

	// buildTriageContext edge cases: empty, URLUserinfo redaction, >64 KiB clip, stage error fallback.
	if got := buildTriageContext("KW-0", Triage{Workable: true}, nil, now); got != nil {
		t.Fatalf("buildTriageContext(empty) = %+v, want nil", got)
	}
	tcUserInfo := buildTriageContext("KW-1", Triage{
		Workable:      true,
		Notes:         "Check https://alice:secret@example.com/api",
		RelevantFiles: []string{"internal/api.go", "../escape.go", "tok-" + synTok + ".go"},
	}, func(string, string) (string, string, int64, error) {
		return "", "", 0, context.Canceled
	}, now)
	if tcUserInfo == nil || !strings.Contains(tcUserInfo.Notes, "url-userinfo") || len(tcUserInfo.RelevantFiles) != 1 || tcUserInfo.StagedFile != "" {
		t.Fatalf("buildTriageContext(userinfo/err) = %+v", tcUserInfo)
	}
	tcBig := buildTriageContext("KW-2", Triage{
		Workable:      true,
		Notes:         strings.Repeat("a", maxTriageNotesRawBytes+100),
		RelevantFiles: []string{"main.go"},
	}, func(recordID, fullText string) (string, string, int64, error) {
		return "aaaaaaaaaaaa-triage-notes.md", strings.Repeat("a", 64), int64(len(fullText)), nil
	}, now)
	if tcBig == nil || !tcBig.Truncated || tcBig.StagedFile != "aaaaaaaaaaaa-triage-notes.md" {
		t.Fatalf("buildTriageContext(big) = %+v", tcBig)
	}

	// ensureTriageContext skips when matching Kind "triage" exists, strips stale
	// Kind "triage" when nil, and replaces stale Kind "triage" when updated.
	rec := store.Record{ID: "KW-2", TriageContext: tcBig}
	mat := ensureTriageContext(rec, nil)
	if mat == nil || len(mat.Items) != 1 || !ctxbundle.IsTriageItem(mat.Items[0]) || len(mat.Attachments) != 1 {
		t.Fatalf("ensureTriageContext(nil) = %+v", mat)
	}
	dup := ensureTriageContext(rec, mat)
	if len(dup.Items) != 1 {
		t.Fatalf("ensureTriageContext duplicated triage item: %+v", dup.Items)
	}
	// When rec.TriageContext is cleared to nil, stale Kind "triage" and its overflow attachment are stripped.
	if stripped := ensureTriageContext(store.Record{ID: "KW-2"}, mat); stripped != nil {
		t.Fatalf("ensureTriageContext(nil TriageContext) did not strip stale bundle: %+v", stripped)
	}
	// When rec.TriageContext is updated, stale Kind "triage" is replaced with the fresh one.
	updatedRec := store.Record{
		ID: "KW-2",
		TriageContext: &store.TriageContext{
			At:            now.Add(time.Minute),
			Notes:         "Updated triage note",
			RelevantFiles: []string{"updated.go"},
		},
	}
	replaced := ensureTriageContext(updatedRec, mat)
	if replaced == nil || len(replaced.Items) != 1 || !strings.Contains(replaced.Items[0].Body, "Updated triage note") || len(replaced.Attachments) != 0 {
		t.Fatalf("ensureTriageContext did not replace stale triage item/attachment: %+v", replaced)
	}
	// stripTriageContext keeps non-triage items intact.
	mixed := &ctxbundle.Bundle{
		Version:  1,
		RecordID: "KW-2",
		Items: []ctxbundle.Item{
			{ID: "discussion-1", Kind: "discussion", Source: "discussion", Body: "owner reply"},
			mat.Items[0],
		},
		Attachments: mat.Attachments,
	}
	keptOnly := stripTriageContext(mixed)
	if keptOnly == nil || len(keptOnly.Items) != 1 || !ctxbundle.IsDiscussionItem(keptOnly.Items[0]) || len(keptOnly.Attachments) != 0 {
		t.Fatalf("stripTriageContext(mixed) = %+v", keptOnly)
	}
	if stripTriageContext(nil) != nil {
		t.Fatal("stripTriageContext(nil) != nil")
	}
	// Empty TriageContext returns nil when cb is empty and preserves existing items otherwise.
	emptyTC := store.Record{ID: "KW-EMPTY", TriageContext: &store.TriageContext{At: now}}
	if got := ensureTriageContext(emptyTC, nil); got != nil {
		t.Fatalf("ensureTriageContext(empty, nil) = %+v, want nil", got)
	}
	if got := ensureTriageContext(emptyTC, keptOnly); got == nil || len(got.Items) != 1 {
		t.Fatalf("ensureTriageContext(empty, keptOnly) = %+v", got)
	}
	// Unstaged TriageContext matches exact body on reload and clips oversized inline notes.
	unstagedRec := store.Record{
		ID: "KW-UNSTAGED",
		TriageContext: &store.TriageContext{
			At:    now,
			Notes: strings.Repeat("u", ctxbundle.TriageInlineBytes+50),
		},
	}
	unstagedMat := ensureTriageContext(unstagedRec, &ctxbundle.Bundle{})
	if unstagedMat == nil || len(unstagedMat.Items) != 1 || !unstagedMat.Items[0].Truncated {
		t.Fatalf("ensureTriageContext(unstaged oversized) = %+v", unstagedMat)
	}
	if same := ensureTriageContext(unstagedRec, unstagedMat); same == nil || len(same.Items) != 1 {
		t.Fatalf("ensureTriageContext(unstaged matching) = %+v", same)
	}

	// changed() and cloneRecord() cover TriageContext.
	recClone := cloneRecord(rec)
	if changed(rec, recClone) {
		t.Fatal("changed(rec, cloneRecord(rec)) = true, want false")
	}
	recClone.TriageContext.Notes = "mutated"
	if !changed(rec, recClone) || rec.TriageContext.Notes == "mutated" {
		t.Fatal("changed/cloneRecord failed to isolate or detect TriageContext change")
	}

	// End-to-end sync orchestrator tick: Found -> Triage (stages notes) -> Triaged -> Plan receives Kind "triage".
	stagedByID := map[string]int{}
	var planInput planner.Input
	e := newEnv(t)
	e.o.StageTriage = func(recordID, fullText string) (string, string, int64, error) {
		stagedByID[recordID]++
		return "bbbbbbbbbbbb-triage-notes.md", strings.Repeat("b", 64), int64(len(fullText)), nil
	}
	e.o.Triager = triageFunc(func(_ context.Context, _ planner.Input) (Triage, error) {
		return Triage{
			Workable:      true,
			Kind:          "bugfix",
			Risk:          "low",
			Reason:        "confirmed root cause",
			Notes:         "Root cause is nil check in handler.\nSecret " + synTok,
			RelevantFiles: []string{"internal/api/handler.go"},
		}, nil
	})
	e.o.Planner = planFunc(func(_ context.Context, in planner.Input) (string, error) {
		if in.ID == "KW-BRIDGE" {
			planInput = in
		}
		return "1. Fix nil check in internal/api/handler.go.", nil
	})
	e.o.NeedsApproval = func(store.Record) bool { return true }
	e.src.tickets["KW-BRIDGE"] = tickets.Ticket{Source: "jira", Key: "KW-BRIDGE", Title: "Fix nil panic", Repo: "demo"}

	e.tick(t) // Intake -> Found -> Triaged
	got, ok, err := e.o.Table.Get("KW-BRIDGE")
	if err != nil || !ok {
		t.Fatalf("Table.Get(KW-BRIDGE) = (%v, %v)", ok, err)
	}
	if got.State != store.Triaged || got.TriageContext == nil || stagedByID["KW-BRIDGE"] != 1 {
		t.Fatalf("after triage: state=%s tc=%+v stagedCalls=%d", got.State, got.TriageContext, stagedByID["KW-BRIDGE"])
	}
	if strings.Contains(got.TriageContext.Notes, synTok) || !strings.Contains(got.TriageContext.Notes, "Root cause is nil check") {
		t.Fatalf("TriageContext notes not scrubbed properly: %q", got.TriageContext.Notes)
	}

	e.tick(t) // Triaged -> Planned (Plan receives Kind "triage" in Context)
	if planInput.Context == nil {
		t.Fatal("Plan did not receive Context with triage notes")
	}
	var gotTriageBody string
	for _, it := range planInput.Context.Items {
		if ctxbundle.IsTriageItem(it) {
			gotTriageBody = it.Body
		}
	}
	if !strings.Contains(gotTriageBody, "internal/api/handler.go") || !strings.Contains(gotTriageBody, "Root cause is nil check") {
		t.Fatalf("Plan Kind triage item body = %q", gotTriageBody)
	}

	// Verify TriageContext is cleared across all invalidation paths.
	testClear := func(name string, fn func(r *store.Record)) {
		t.Helper()
		r := store.Record{ID: "KW-CLR", State: store.Planned, Kind: "bugfix", Risk: "low", TriageContext: got.TriageContext.Clone()}
		fn(&r)
		if r.TriageContext != nil {
			t.Fatalf("%s left TriageContext non-nil: %+v", name, r.TriageContext)
		}
	}
	testClear("clearRepoScopedPlan", clearRepoScopedPlan)
	testClear("invalidateEditedTicket", func(r *store.Record) {
		invalidateEditedTicket(r, tickets.Ticket{Title: "edited"}, ticketEditPolicy{clearTriage: true}, now)
	})
	testClear("closePrePRCancel", func(r *store.Record) {
		e.o.closePrePRCancel(r, false, false)
	})
	testClear("resetRecordForFound", resetRecordForFound)
	testClear("applyTriageOutcome(!workable)", func(r *store.Record) {
		e.o.applyTriageOutcome(r, Triage{Workable: false, Reason: "no"}, now)
	})

	// Retry clears TriageContext when going back to Found.
	waitRec := got
	waitRec.State = store.Waiting
	waitRec.Task = task.Task{}
	if err := e.o.Table.Put(waitRec); err != nil {
		t.Fatal(err)
	}
	if err := e.o.Retry("KW-BRIDGE"); err != nil {
		t.Fatalf("Retry = %v", err)
	}
	afterRetry, ok, err := e.o.Table.Get("KW-BRIDGE")
	if err != nil || !ok || afterRetry.TriageContext != nil {
		t.Fatalf("Retry left TriageContext non-nil: ok=%v err=%v tc=%+v", ok, err, afterRetry.TriageContext)
	}

	// KindRepro receives Kind "triage" in rec.Task.Context.
	reproRec := store.Record{
		ID:            "KW-REPRO-TC",
		State:         store.Triaged,
		Kind:          "bugfix",
		Risk:          "low",
		Ticket:        tickets.Ticket{Source: "jira", Key: "KW-REPRO-TC", Title: "UI bug", Repo: "demo"},
		TriageContext: got.TriageContext.Clone(),
		Repro:         &store.ReproState{Needed: true},
	}
	e.o.Repos = func(string) (repoconfig.Config, error) {
		return repoconfig.Config{Name: "demo", CloneURL: "https://github.com/o/demo.git", BaseBranch: "main"}, nil
	}
	if err := e.o.startRepro(context.Background(), &reproRec, now); err != nil {
		t.Fatalf("startRepro = %v", err)
	}
	if reproRec.Task.Context == nil || !ctxbundle.IsTriageItem(reproRec.Task.Context.Items[0]) {
		t.Fatalf("KindRepro task missing Kind triage context: %+v", reproRec.Task.Context)
	}
}
