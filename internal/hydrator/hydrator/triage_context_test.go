package hydrator

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
)

func TestTriageContextStageReadNoURLSmugglingAndMCPFingerprintInvariance(t *testing.T) {
	t.Parallel()
	st := Store{Root: t.TempDir()}
	synTok := strings.Join([]string{"gh", "p_"}, "") + strings.Repeat("a1B2", 9)

	// StageTriageNotes scrubs secrets, never creates bundle.json, and round-trips through ReadTriageNotes.
	tail := "UNIQUE-TRIAGE-TAIL-AFTER-4K"
	rawNotes := "Relevant files:\n- internal/api/handler.go\n\nNotes:\nLeak " + synTok + "\nSee https://evil.example.com/smuggled\n" + strings.Repeat("n", ctxbundle.TriageInlineBytes+200) + "\n" + tail
	stagedName, sha, size, err := st.StageTriageNotes("KW-TC-1", rawNotes)
	if err != nil {
		t.Fatalf("StageTriageNotes = %v", err)
	}
	if stagedName == "" || sha == "" || size == 0 {
		t.Fatalf("unexpected staged metadata: name=%q sha=%q size=%d", stagedName, sha, size)
	}
	if _, ok, _ := st.Load("KW-TC-1"); ok {
		t.Fatal("StageTriageNotes must not write bundle.json")
	}
	gotFull, ok := st.ReadTriageNotes("KW-TC-1", stagedName)
	if !ok || !strings.Contains(gotFull, tail) || strings.Contains(gotFull, synTok) {
		t.Fatalf("ReadTriageNotes ok=%v len=%d containsSecret=%v", ok, len(gotFull), strings.Contains(gotFull, synTok))
	}
	if _, ok := st.ReadTriageNotes("KW-TC-1", "../escape.md"); ok {
		t.Fatal("ReadTriageNotes accepted invalid path")
	}
	if _, ok := st.ReadTriageNotes("KW-TC-1", "aaaaaaaaaaaa-missing.md"); ok {
		t.Fatal("ReadTriageNotes accepted missing file")
	}

	h := Hydrator{Store: st}
	ticket := Ticket{RecordID: "KW-TC-1", Source: "jira", Key: "KW-TC-1", Title: "Fix handler", Body: "Ticket body"}
	enabled := []string{"docs/search"}

	// First hydrate WITHOUT TriageContext (as during TriageStage).
	bBefore, err := h.Hydrate(context.Background(), Input{Ticket: ticket})
	if err != nil {
		t.Fatalf("Hydrate(before) = %v", err)
	}
	fpBefore := mcpHydrationFingerprint(ticket, nil, nil, "", bBefore, enabled, ctxbundle.DefaultMaxTokens, func(it ctxbundle.Item) string {
		return h.nativeItemFingerprintBody(ticket.RecordID, it)
	})

	// Second hydrate WITH TriageContext (as during PlanStage).
	tc := &TriageContext{
		At:            time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC),
		Notes:         rawNotes[:200],
		RelevantFiles: []string{"internal/api/handler.go"},
		Truncated:     true,
		StagedFile:    stagedName,
		SHA256:        sha,
		Size:          size,
	}
	bAfter, err := h.Hydrate(context.Background(), Input{Ticket: ticket, TriageContext: tc})
	if err != nil {
		t.Fatalf("Hydrate(after) = %v", err)
	}

	// Verify Kind "triage" item kept its 4 KiB inline preview and overflow attachment.
	var foundTriage bool
	for _, it := range bAfter.Items {
		if ctxbundle.IsTriageItem(it) {
			foundTriage = true
			if len(it.Body) < ctxbundle.TriageInlineBytes || !it.Truncated || it.StagedFile != stagedName {
				t.Fatalf("triage item metadata = len:%d truncated:%v staged:%q", len(it.Body), it.Truncated, it.StagedFile)
			}
		}
	}
	if !foundTriage {
		t.Fatalf("missing Kind triage item in bundle: %+v", bAfter.Items)
	}
	// Verify URLs inside triage notes are NEVER extracted into UnresolvedLinks.
	for _, ln := range bAfter.UnresolvedLinks {
		if strings.Contains(ln.URL, "evil.example.com") {
			t.Fatalf("triage notes smuggled URL into UnresolvedLinks: %+v", bAfter.UnresolvedLinks)
		}
	}
	// Verify MCPFingerprint is invariant when Kind "triage" is added, and native MCP summary excludes it.
	fpAfter := mcpHydrationFingerprint(ticket, nil, nil, "", bAfter, enabled, ctxbundle.DefaultMaxTokens, func(it ctxbundle.Item) string {
		return h.nativeItemFingerprintBody(ticket.RecordID, it)
	})
	if fpBefore != fpAfter {
		t.Fatalf("adding TriageContext invalidated MCPFingerprint: %s != %s", fpBefore, fpAfter)
	}
	if summary := h.buildNativeContextSummary("KW-TC-1", bAfter); strings.Contains(summary, "Triage codebase notes") || strings.Contains(summary, "internal/api/handler.go") {
		t.Fatalf("Kind triage leaked into MCP native context summary:\n%s", summary)
	}

	// Verify unstaged inline fallback when StagedFile is empty.
	bInline, err := h.Hydrate(context.Background(), Input{
		Ticket: Ticket{RecordID: "KW-TC-2", Source: "jira", Key: "KW-TC-2", Title: "Inline"},
		TriageContext: &TriageContext{
			RelevantFiles: []string{"main.go"},
			Notes:         "Short inline note.",
		},
	})
	if err != nil {
		t.Fatalf("Hydrate(inline) = %v", err)
	}
	if len(bInline.Items) != 1 || !ctxbundle.IsTriageItem(bInline.Items[0]) || !strings.Contains(bInline.Items[0].Body, "main.go") || !strings.Contains(bInline.Items[0].Body, "Short inline note.") {
		t.Fatalf("Hydrate(inline) items = %+v", bInline.Items)
	}
}
