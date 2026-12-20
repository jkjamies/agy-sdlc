package store

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func TestDiscussionRoundHelpers(t *testing.T) {
	t.Parallel()
	asked := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	at := asked.Add(5 * time.Minute)
	r1 := DiscussionRound{
		ID:         "discussion-1",
		AskedAt:    asked,
		At:         at,
		CommentIDs: []string{"101", "102"},
		Questions:  []string{"Which status code?"},
		Reply:      "Return 403.",
		Truncated:  true,
		StagedFile: "aaaaaaaaaaaa-discussion-1.md",
		SHA256:     strings.Repeat("a", 64),
		Size:       512,
	}
	if got := FormatDiscussionRound(r1, ""); !strings.Contains(got, "1. Which status code?\n\nOwner's reply:\nReturn 403.") {
		t.Fatalf("FormatDiscussionRound(questions) = %q", got)
	}
	multiQ := r1
	multiQ.Questions = []string{"First?", "Second?"}
	if got := FormatDiscussionRound(multiQ, "Full override."); !strings.Contains(got, "1. First?\n2. Second?\n\nOwner's reply:\nFull override.") {
		t.Fatalf("FormatDiscussionRound(multiQ) = %q", got)
	}
	if got := FormatDiscussionRound(DiscussionRound{Reply: "Revise error handling."}, ""); got != "Owner's feedback on plan:\nRevise error handling." {
		t.Fatalf("FormatDiscussionRound(feedback) = %q", got)
	}
	if got := FormatDiscussionRound(DiscussionRound{}, ""); got != "" {
		t.Fatalf("FormatDiscussionRound(empty) = %q, want empty", got)
	}
	cloned := CloneDiscussionRounds([]DiscussionRound{r1})
	cloned[0].CommentIDs[0] = "mutated"
	cloned[0].Questions[0] = "mutated"
	if r1.CommentIDs[0] != "101" || r1.Questions[0] != "Which status code?" {
		t.Fatal("CloneDiscussionRounds aliased slices")
	}
	if CloneDiscussionRounds(nil) != nil {
		t.Fatal("CloneDiscussionRounds(nil) != nil")
	}
	if !EqualDiscussionRounds([]DiscussionRound{r1}, []DiscussionRound{r1}) {
		t.Fatal("EqualDiscussionRounds identical = false")
	}
	if EqualDiscussionRounds([]DiscussionRound{r1}, nil) {
		t.Fatal("EqualDiscussionRounds different len = true")
	}
	diffAt := r1
	diffAt.At = at.Add(time.Second)
	diffIDs := r1
	diffIDs.CommentIDs = []string{"101"}
	diffReply := r1
	diffReply.Reply = "different"
	for name, other := range map[string]DiscussionRound{"at": diffAt, "ids": diffIDs, "reply": diffReply} {
		if EqualDiscussionRounds([]DiscussionRound{r1}, []DiscussionRound{other}) {
			t.Fatalf("EqualDiscussionRounds(%s) = true, want false", name)
		}
	}

	rec := Record{ID: "KW-1", Discussion: []string{"legacy round"}}
	if rec.DiscussionCount() != 1 || !slices.Equal(rec.EffectiveDiscussion(), []string{"legacy round"}) {
		t.Fatalf("legacy record = count:%d eff:%v", rec.DiscussionCount(), rec.EffectiveDiscussion())
	}
	rec.DiscussionRounds = []DiscussionRound{r1}
	if rec.DiscussionCount() != 1 || !strings.Contains(rec.EffectiveDiscussion()[0], "Return 403.") {
		t.Fatalf("rounds record = count:%d eff:%v", rec.DiscussionCount(), rec.EffectiveDiscussion())
	}
	rec.ClearDiscussion()
	if len(rec.DiscussionRounds) != 0 || len(rec.Discussion) != 0 || rec.DiscussionRev != 1 {
		t.Fatalf("after ClearDiscussion = %+v", rec)
	}
	// Clearing again when DiscussionRev > 0 still advances monotonically.
	rec.ClearDiscussion()
	if rec.DiscussionRev != 2 {
		t.Fatalf("second ClearDiscussion rev = %d, want 2", rec.DiscussionRev)
	}
}
