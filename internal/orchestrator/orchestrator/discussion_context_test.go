package orchestrator

import (
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

func TestEnsureDiscussionContextMergesStaleCacheAndLegacy(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	cached := &ctxbundle.Bundle{
		Version:  1,
		RecordID: "KW-MERGE",
		Items: []ctxbundle.Item{{
			ID:     "discussion-1",
			Kind:   "discussion",
			Source: "discussion",
			Body:   "Round 1 cached",
		}},
	}
	rec := store.Record{
		ID: "KW-MERGE",
		DiscussionRounds: []store.DiscussionRound{
			{ID: "discussion-1", At: now, Reply: "Round 1"},
			{ID: "discussion-2", At: now.Add(time.Minute), Reply: "Round 2 new", StagedFile: "bbbbbbbbbbbb-discussion-2.md", SHA256: strings.Repeat("b", 64), Size: 42},
		},
	}
	merged := ensureDiscussionContext(rec, cached)
	if merged == nil || len(merged.Items) != 2 {
		t.Fatalf("merged items = %+v, want 2 rounds", merged)
	}
	if merged.Items[0].Body != "Round 1 cached" || !strings.Contains(merged.Items[1].Body, "Round 2 new") {
		t.Fatalf("unexpected merged rounds: %+v", merged.Items)
	}
	if len(merged.Attachments) != 1 || merged.Attachments[0].Name != "bbbbbbbbbbbb-discussion-2.md" {
		t.Fatalf("missing staged attachment for round 2: %+v", merged.Attachments)
	}

	legacyRec := store.Record{ID: "KW-LEG", Discussion: []string{"Old legacy reply"}}
	leg := ensureDiscussionContext(legacyRec, nil)
	if leg == nil || len(leg.Items) != 1 || !ctxbundle.IsDiscussionItem(leg.Items[0]) {
		t.Fatalf("legacy bundle = %+v", leg)
	}
}

func TestFitTaskContextPreservesDiscussionAndDiscussionRevABA(t *testing.T) {
	t.Parallel()
	// Verify fitTaskContextPreserveDiscussion drops noisy comments/items while keeping Kind "discussion".
	tk := task.Task{
		ID:     "KW-FIT",
		Kind:   task.KindResolve,
		Repo:   "demo",
		Issued: time.Now(),
		Context: &ctxbundle.Bundle{
			Version:  1,
			RecordID: "KW-FIT",
			Items: []ctxbundle.Item{
				{ID: "c1", Kind: "comment", Source: "jira", Body: strings.Repeat("x", 10000)},
				{ID: "discussion-1", Kind: "discussion", Source: "discussion", Body: "KEEP_ME_OWNER_QA"},
			},
			Attachments: []ctxbundle.Attachment{
				{Name: "aaaaaaaaaaaa-c1.md", SourceID: "overflow:c1", Kind: "text", SHA256: strings.Repeat("a", 64)},
				{Name: "bbbbbbbbbbbb-d1.md", SourceID: "overflow:discussion-1", Kind: "text", SHA256: strings.Repeat("b", 64)},
			},
		},
	}
	fitTaskContextPreserveDiscussion(&tk)
	hasDisc := false
	for _, it := range tk.Context.Items {
		if ctxbundle.IsDiscussionItem(it) && strings.Contains(it.Body, "KEEP_ME_OWNER_QA") {
			hasDisc = true
		}
	}
	if !hasDisc {
		t.Fatalf("fitTaskContextPreserveDiscussion dropped discussion item: %+v", tk.Context)
	}

	// Verify monotonic DiscussionRev prevents ABA collisions after append -> clear -> append.
	rec := store.Record{ID: "KW-ABA"}
	appendDiscussionRound(&rec, "first", nil, nil, time.Now())
	rev1 := rec.DiscussionRev
	rec.ClearDiscussion()
	appendDiscussionRound(&rec, "first", nil, nil, time.Now())
	if rec.DiscussionRev <= rev1 {
		t.Fatalf("DiscussionRev was not monotonic across clear/re-append: %d -> %d", rev1, rec.DiscussionRev)
	}
}

func TestAppendDiscussionRoundAndExtremeFitFallbacks(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	synTok := strings.Join([]string{"gh", "p_"}, "") + strings.Repeat("a1B2", 9)

	// Legacy migration, secret scrubbing, questions scrubbing, stageFn metadata, and 25-round cap.
	rec := store.Record{
		ID:         "KW-MIG",
		Discussion: []string{"   ", "Legacy owner reply"},
		Questions:  []string{"Q with " + synTok, "Clean question?"},
	}
	stageFn := func(recordID, roundID, fullText string) (string, string, int64, error) {
		return "cccccccccccc-" + roundID + ".md", strings.Repeat("c", 64), int64(len(fullText)), nil
	}
	appendDiscussionRound(&rec, "Reply with "+synTok, []string{"c-1"}, stageFn, now)
	if len(rec.Discussion) != 0 || len(rec.DiscussionRounds) != 2 {
		t.Fatalf("migration rounds = %d legacy = %d", len(rec.DiscussionRounds), len(rec.Discussion))
	}
	if strings.Contains(rec.DiscussionRounds[1].Reply, synTok) || !strings.Contains(rec.DiscussionRounds[1].Reply, "[credential withheld:") {
		t.Fatalf("reply was not scrubbed: %q", rec.DiscussionRounds[1].Reply)
	}
	if rec.DiscussionRounds[1].StagedFile == "" || len(rec.DiscussionRounds[1].Questions) != 2 {
		t.Fatalf("staged metadata or questions missing: %+v", rec.DiscussionRounds[1])
	}
	if got := scrubDiscussionText("https://user:pass@example.com/path"); !strings.Contains(got, "url-userinfo") {
		t.Fatalf("scrubDiscussionText(url-userinfo) = %q", got)
	}
	if got := scrubDiscussionText("   "); got != "" {
		t.Fatalf("scrubDiscussionText(blank) = %q", got)
	}
	rec.Questions = nil
	for i := range maxDiscussionRounds + 3 {
		appendDiscussionRound(&rec, strings.Repeat("r", 10), nil, nil, now.Add(time.Duration(i)*time.Second))
	}
	if len(rec.DiscussionRounds) != maxDiscussionRounds {
		t.Fatalf("round cap = %d, want %d", len(rec.DiscussionRounds), maxDiscussionRounds)
	}
	// Raw reply > maxDiscussionRawBytes sets Truncated and clips.
	appendDiscussionRound(&rec, strings.Repeat("z", maxDiscussionRawBytes+50), nil, nil, now.Add(time.Hour))
	last := rec.DiscussionRounds[len(rec.DiscussionRounds)-1]
	if !last.Truncated {
		t.Fatal("oversized raw reply should be marked Truncated")
	}

	// ensureDiscussionContext handles empty ID and blank legacy entry.
	blankRec := store.Record{ID: "KW-BLK", DiscussionRounds: []store.DiscussionRound{{ID: "", Reply: "no-id"}}}
	if got := ensureDiscussionContext(blankRec, nil); got == nil || len(got.Items) != 1 || got.Items[0].ID != "discussion-1" {
		t.Fatalf("ensureDiscussionContext(empty ID) = %+v", got)
	}

	// Force fitTaskContextPreserveDiscussion and fitTaskContext into extreme fallback paths.
	huge := task.Task{
		ID:     "KW-HUGE",
		Kind:   task.KindNew,
		Repo:   "demo",
		Issued: now,
		Ticket: task.Ticket{Body: strings.Repeat("b", 265000)},
		Context: &ctxbundle.Bundle{
			Version:  1,
			RecordID: "KW-HUGE",
			Items: []ctxbundle.Item{
				{ID: "discussion-1", Kind: "discussion", Source: "discussion", Body: strings.Repeat("d", 3000), StagedFile: "dddddddddddd-d1.md"},
				{ID: "c1", Kind: "comment", Source: "jira", Body: strings.Repeat("x", 3000)},
			},
			Attachments: []ctxbundle.Attachment{
				{Name: "dddddddddddd-d1.md", SourceID: "overflow:discussion-1", Kind: "text", SHA256: strings.Repeat("d", 64)},
				{Name: "eeeeeeeeeeee-user.png", SourceID: "att-1", Kind: "image", SHA256: strings.Repeat("e", 64)},
				{Name: "ffffffffffff-c1.md", SourceID: "overflow:c1", Kind: "text", SHA256: strings.Repeat("f", 64)},
			},
		},
	}
	fitTaskContextPreserveDiscussion(&huge)
	if huge.Context == nil || len(huge.Context.Items) != 1 || huge.Context.Items[0].ID != "discussion-1" {
		t.Fatalf("preserve fallback unexpected context: %+v", huge.Context)
	}
	if len(huge.Context.Attachments) != 2 {
		t.Fatalf("preserve fallback attachments = %+v, want discussion overflow + user attachment", huge.Context.Attachments)
	}
	fitTaskContext(&huge)
	if huge.Context != nil {
		t.Fatalf("fitTaskContext on >MaxItem task should clear Context, got %+v", huge.Context)
	}
}
