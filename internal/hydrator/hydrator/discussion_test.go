package hydrator

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
)

func TestDiscussionStageReadRoundtripAndURLSmugglingBlocked(t *testing.T) {
	t.Parallel()
	st := Store{Root: t.TempDir()}
	tail := "UNIQUE-LOSSLESS-TAIL-AFTER-4K"
	fullReply := strings.Repeat("a", ctxbundle.DiscussionInlineBytes+400) + "\nSee https://docs.example.com/original\n" + tail
	stagedName, sha, size, err := st.StageDiscussionRound("KW-DISC-1", "discussion-1", fullReply)
	if err != nil {
		t.Fatalf("StageDiscussionRound = %v", err)
	}
	if stagedName == "" || sha == "" || size == 0 {
		t.Fatalf("unexpected staged metadata: name=%q sha=%q size=%d", stagedName, sha, size)
	}
	// StageDiscussionRound must never create or touch bundle.json.
	if _, ok, _ := st.Load("KW-DISC-1"); ok {
		t.Fatal("StageDiscussionRound must not write bundle.json")
	}
	gotFull, ok := st.ReadDiscussionRound("KW-DISC-1", stagedName)
	if !ok || !strings.Contains(gotFull, tail) {
		t.Fatalf("ReadDiscussionRound ok=%v len=%d missing tail", ok, len(gotFull))
	}

	// Captured comment ID must be skipped BEFORE URL extraction so a post-hoc
	// edit on that comment cannot smuggle https://evil.example.com/smuggled.
	js := &fakeJiraSource{
		data: JiraData{
			Comments: []Remark{
				{ID: "9001", ByOwner: true, Body: "Edited after capture https://evil.example.com/smuggled", Created: time.Now()},
				{ID: "9002", ByOwner: false, Body: "Unrelated comment https://docs.example.com/other", Created: time.Now()},
			},
		},
	}
	h := Hydrator{Store: st}
	b, err := h.Hydrate(context.Background(), Input{
		Ticket: Ticket{RecordID: "KW-DISC-1", Source: "jira", Key: "KW-DISC-1", Title: "Smuggle test"},
		Jira:   js,
		DiscussionRounds: []DiscussionRound{{
			ID:         "discussion-1",
			CommentIDs: []string{"9001"},
			Reply:      fullReply[:ctxbundle.DiscussionInlineBytes],
			Truncated:  true,
			StagedFile: stagedName,
			SHA256:     sha,
			Size:       size,
		}},
	})
	if err != nil {
		t.Fatalf("Hydrate = %v", err)
	}
	for _, ln := range b.UnresolvedLinks {
		if strings.Contains(ln.URL, "evil.example.com") {
			t.Fatalf("post-hoc edited captured comment smuggled URL into UnresolvedLinks: %+v", b.UnresolvedLinks)
		}
	}
	hasOrig, hasOther := false, false
	for _, ln := range b.UnresolvedLinks {
		if ln.URL == "https://docs.example.com/original" {
			hasOrig = true
		}
		if ln.URL == "https://docs.example.com/other" {
			hasOther = true
		}
	}
	if !hasOrig || !hasOther {
		t.Fatalf("UnresolvedLinks = %+v, want original staged discussion URL and unrelated comment URL", b.UnresolvedLinks)
	}
	// Verify discussion item kept its 4 KiB inline preview and was not shrunk to 400 bytes by spillOverflow.
	var foundDisc bool
	for _, it := range b.Items {
		if ctxbundle.IsDiscussionItem(it) {
			foundDisc = true
			if len(it.Body) < ctxbundle.DiscussionInlineBytes {
				t.Fatalf("discussion inline preview shrunk to %d bytes, want >= %d", len(it.Body), ctxbundle.DiscussionInlineBytes)
			}
			if !it.Truncated || it.StagedFile != stagedName {
				t.Fatalf("discussion item metadata = %+v", it)
			}
		}
	}
	if !foundDisc {
		t.Fatal("missing Kind discussion item in hydrated bundle")
	}
}

func TestHydrateChecksCtxErrBeforeSave(t *testing.T) {
	t.Parallel()
	st := Store{Root: t.TempDir()}
	h := Hydrator{Store: st}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := h.Hydrate(ctx, Input{Ticket: Ticket{RecordID: "KW-CANCEL", Source: "jira", Key: "KW-CANCEL", Title: "Canceled"}}); err == nil {
		t.Fatal("expected context canceled error from Hydrate")
	}
	if _, ok, _ := st.Load("KW-CANCEL"); ok {
		t.Fatal("Hydrate saved bundle.json despite canceled context")
	}
}

func TestMCPNativeItemCapNeverCrowdsOutDiscussion(t *testing.T) {
	t.Parallel()
	h := Hydrator{Store: Store{Root: t.TempDir()}}
	b := ctxbundle.Bundle{Version: 1, RecordID: "KW-25"}
	for i := range maxMCPNativeItems + 5 {
		b.Items = append(b.Items, ctxbundle.Item{
			ID:     "c-" + string(rune('a'+i)),
			Kind:   "comment",
			Source: "jira",
			Body:   "noisy comment",
		})
	}
	b.Items = append(b.Items, ctxbundle.Item{
		ID:     "discussion-1",
		Kind:   "discussion",
		Source: "discussion",
		Body:   "CRITICAL_OWNER_ANSWER",
	})
	nativeSummary := h.buildNativeContextSummary("KW-25", b)
	discSummary := h.buildDiscussionContextSummary("KW-25", b)
	if strings.Contains(nativeSummary, "CRITICAL_OWNER_ANSWER") {
		t.Fatalf("discussion item leaked into native item cap summary:\n%s", nativeSummary)
	}
	if !strings.Contains(discSummary, "CRITICAL_OWNER_ANSWER") {
		t.Fatalf("discussion summary dropped owner answer:\n%s", discSummary)
	}
}

func TestDiscussionRoundsQuestionsLegacyAndReadEdgeCases(t *testing.T) {
	t.Parallel()
	st := Store{Root: t.TempDir()}
	h := Hydrator{Store: st}

	// ReadDiscussionRound rejects empty/invalid/missing files.
	if _, ok := st.ReadDiscussionRound("KW-EDGE", "../escape.md"); ok {
		t.Fatal("ReadDiscussionRound accepted invalid filename")
	}
	if _, ok := st.ReadDiscussionRound("KW-EDGE", "aaaaaaaaaaaa-missing.md"); ok {
		t.Fatal("ReadDiscussionRound accepted missing file")
	}
	if got := formatHydratorDiscussionRound(DiscussionRound{Questions: []string{"Q1?", "Q2?"}, Reply: "A1"}, "Override"); !strings.Contains(got, "1. Q1?\n2. Q2?\n\nOwner's reply:\nOverride") {
		t.Fatalf("formatHydratorDiscussionRound(override) = %q", got)
	}
	if got := formatHydratorDiscussionRound(DiscussionRound{Reply: "Just feedback"}, ""); got != "Owner's feedback on plan:\nJust feedback" {
		t.Fatalf("formatHydratorDiscussionRound(feedback) = %q", got)
	}
	if got := formatHydratorDiscussionRound(DiscussionRound{}, ""); got != "" {
		t.Fatalf("formatHydratorDiscussionRound(empty) = %q", got)
	}

	b, err := h.Hydrate(context.Background(), Input{
		Ticket: Ticket{RecordID: "KW-QNA", Source: "jira", Key: "KW-QNA", Title: "Q&A fallback"},
		DiscussionRounds: []DiscussionRound{
			{ID: "", Questions: []string{"Which API?", "Which status?"}, Reply: "Use v2 with 200."},
			{ID: "empty-round"},
		},
	})
	if err != nil {
		t.Fatalf("Hydrate(Q&A) = %v", err)
	}
	if len(b.Items) == 0 || !strings.Contains(b.Items[0].Body, "1. Which API?\n2. Which status?") {
		t.Fatalf("Hydrate(Q&A) items = %+v", b.Items)
	}

	bLeg, err := h.Hydrate(context.Background(), Input{
		Ticket: Ticket{RecordID: "KW-LEG", Source: "jira", Key: "KW-LEG", Title: "Legacy"},
		LegacyDiscussion: []string{
			"  ",
			"Questions asked:\n1. Pick DB?\n\nOwner's reply:\nPostgres",
			"Owner's feedback on plan:\nKeep it simple",
		},
	})
	if err != nil {
		t.Fatalf("Hydrate(Legacy) = %v", err)
	}
	if len(bLeg.Items) != 2 {
		t.Fatalf("Hydrate(Legacy) items = %d, want 2: %+v", len(bLeg.Items), bLeg.Items)
	}
	// Verify nativeItemFingerprintBody handles DISCUSSION-ROUND fence.
	if name, _, _, err := st.StageDiscussionRound("KW-FP", "discussion-1", "FENCED_BODY"); err == nil {
		got := h.nativeItemFingerprintBody("KW-FP", ctxbundle.Item{StagedFile: name, Truncated: true})
		if !strings.Contains(got, "FENCED_BODY") {
			t.Fatalf("nativeItemFingerprintBody = %q", got)
		}
	} else {
		t.Fatalf("StageDiscussionRound = %v", err)
	}
}
