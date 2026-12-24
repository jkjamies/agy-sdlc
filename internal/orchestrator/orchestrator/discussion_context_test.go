package orchestrator

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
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

	// Force fitTaskContextPreserveDiscussion:
	// (a) When Ticket.Body is slightly below MaxItem and orig has bloated items,
	// keep bounds discussion items instead of restoring unclipped bodies.
	tight := task.Task{
		ID:     "KW-TIGHT",
		Kind:   task.KindNew,
		Repo:   "demo",
		Issued: now,
		Ticket: task.Ticket{Body: strings.Repeat("b", 259000)},
		Context: &ctxbundle.Bundle{
			Version:  1,
			RecordID: "KW-TIGHT",
			Items: []ctxbundle.Item{
				{ID: "discussion-1", Kind: "discussion", Source: "discussion", Body: strings.Repeat("d", 3500), StagedFile: "dddddddddddd-d1.md"},
				{ID: "c1", Kind: "comment", Source: "jira", Body: strings.Repeat("x", 3500)},
			},
			Attachments: []ctxbundle.Attachment{
				{Name: "dddddddddddd-d1.md", SourceID: "overflow:discussion-1", Kind: "text", SHA256: strings.Repeat("d", 64)},
				{Name: "eeeeeeeeeeee-user.png", SourceID: "att-1", Kind: "image", SHA256: strings.Repeat("e", 64)},
				{Name: "ffffffffffff-c1.md", SourceID: "overflow:c1", Kind: "text", SHA256: strings.Repeat("f", 64)},
			},
		},
	}
	fitTaskContextPreserveDiscussion(&tight)
	if tight.Context == nil || len(tight.Context.Items) == 0 || tight.Context.Items[0].ID != "discussion-1" || !tight.Context.Items[0].Truncated {
		t.Fatalf("tight preserve fallback unexpected items: %+v", tight.Context)
	}
	if len(tight.Context.Items[0].Body) > 1030 {
		t.Fatalf("tight preserve fallback did not bound discussion body: len=%d", len(tight.Context.Items[0].Body))
	}
	// (b) When Ticket.Body alone exceeds queue.MaxItem, oldest discussion items
	// and dangling overflow attachments are shed cleanly.
	huge := tight
	huge.Ticket.Body = strings.Repeat("b", 265000)
	fitTaskContextPreserveDiscussion(&huge)
	if huge.Context == nil || len(huge.Context.Items) != 0 {
		t.Fatalf("huge preserve fallback should shed discussion items when Ticket.Body > MaxItem: %+v", huge.Context)
	}
	if len(huge.Context.Attachments) != 1 || huge.Context.Attachments[0].SourceID != "att-1" {
		t.Fatalf("huge preserve fallback left dangling overflow attachment: %+v", huge.Context.Attachments)
	}
	fitTaskContext(&huge)
	if huge.Context != nil {
		t.Fatalf("fitTaskContext on >MaxItem task should clear Context, got %+v", huge.Context)
	}

	// Verify legacy formatted Q&A and feedback migration avoids double-wrapping,
	// stages >4 KiB legacy entries, handles stageFn errors, and marks Truncated
	// when large Questions push fullText over maxDiscussionRawBytes.
	longLegacy := "Owner's feedback on plan:\n" + strings.Repeat("é", 2500) // >4 KiB UTF-8
	legRec := store.Record{
		ID: "KW-LEG-MIG",
		Discussion: []string{
			"Questions asked:\n1. Pick auth?\n2. Use OIDC?\n\nOwner's reply:\nYes, OIDC.",
			longLegacy,
		},
	}
	var stagedIDs []string
	legStage := func(recordID, roundID, fullText string) (string, string, int64, error) {
		stagedIDs = append(stagedIDs, roundID)
		return "111111111111-" + roundID + ".md", strings.Repeat("1", 64), int64(len(fullText)), nil
	}
	legRec.Questions = []string{strings.Repeat("q", maxDiscussionRawBytes+10)}
	appendDiscussionRound(&legRec, "short", nil, legStage, now)
	if len(legRec.DiscussionRounds) != 3 {
		t.Fatalf("legacy migration rounds = %d, want 3", len(legRec.DiscussionRounds))
	}
	r0 := legRec.DiscussionRounds[0]
	if len(r0.Questions) != 2 || r0.Questions[0] != "Pick auth?" || r0.Reply != "Yes, OIDC." {
		t.Fatalf("legacy Q&A mis-parsed: %+v", r0)
	}
	if strings.Contains(store.FormatDiscussionRound(r0, ""), "Owner's feedback on plan:\nQuestions asked:") {
		t.Fatalf("legacy Q&A double-wrapped: %q", store.FormatDiscussionRound(r0, ""))
	}
	r1 := legRec.DiscussionRounds[1]
	if !r1.Truncated || r1.StagedFile == "" {
		t.Fatalf("long multi-byte legacy entry should be truncated and staged: %+v", r1)
	}
	r2 := legRec.DiscussionRounds[2]
	if !r2.Truncated {
		t.Fatalf("round pushed over 1 MiB by Questions should set Truncated=true: %+v", r2)
	}
	if len(stagedIDs) < 2 {
		t.Fatalf("expected legacy >4 KiB entry and new round staged, got %v", stagedIDs)
	}
	// stageFn error does not fail or populate StagedFile (new and legacy rounds).
	errStage := func(string, string, string) (string, string, int64, error) {
		return "", "", 0, contextCanceledErr{}
	}
	legRec.Questions = nil
	appendDiscussionRound(&legRec, "ok", nil, errStage, now)
	if got := legRec.DiscussionRounds[len(legRec.DiscussionRounds)-1]; got.StagedFile != "" {
		t.Fatalf("failed stageFn should leave StagedFile empty: %+v", got)
	}
	legErrRec := store.Record{ID: "KW-LEG-ERR", Discussion: []string{strings.Repeat("é", 2500)}}
	appendDiscussionRound(&legErrRec, "ok", nil, errStage, now)
	if len(legErrRec.DiscussionRounds) != 2 || legErrRec.DiscussionRounds[0].StagedFile != "" {
		t.Fatalf("failed legacy stageFn unexpected rounds: %+v", legErrRec.DiscussionRounds)
	}
	if got := clipUTF8Bytes("abc", 10); got != "abc" {
		t.Fatalf("clipUTF8Bytes(short) = %q", got)
	}
	if got := clipUTF8Bytes("aéé", 2); got != "a" {
		t.Fatalf("clipUTF8Bytes(multibyte) = %q, want %q", got, "a")
	}
}

type contextCanceledErr struct{}

func (contextCanceledErr) Error() string { return "disk full" }

func TestStartAndStartReproFitOversizedContextBeforeValidation(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	nearCapCached := &ctxbundle.Bundle{
		Version:  1,
		RecordID: "KW-OVER",
		Items: []ctxbundle.Item{
			{ID: "c1", Kind: "comment", Source: "jira", Body: strings.Repeat("a", 31000)},
			{ID: "c2", Kind: "comment", Source: "jira", Body: strings.Repeat("b", 31000)},
		},
	}
	cfg := repoconfig.Config{
		Name:       "demo",
		CloneURL:   "git@github.com:o/demo.git",
		BaseBranch: "main",
		Checks:     []repoconfig.Check{{Name: "test", Command: repoconfig.Command{"true"}}},
		UIVerify: &repoconfig.UIVerifyConfig{
			Provider:      uiverify.ProviderPlaywright,
			Platform:      uiverify.PlatformWeb,
			URL:           "http://127.0.0.1:3000",
			ReproduceBugs: true,
		},
	}
	q := queue.Dir{Root: t.TempDir()}
	o := &Orchestrator{
		Queue: q,
		Repos: func(string) (repoconfig.Config, error) { return cfg, nil },
		LoadContext: func(string) (*ctxbundle.Bundle, error) {
			cp := nearCapCached.Clone()
			return &cp, nil
		},
		Now: func() time.Time { return now },
	}

	// 1. start() merges discussion previews that push the bundle over 64 KiB;
	// fitting must run before rec.Task.Validate() so start() succeeds.
	rec := store.Record{
		ID:     "KW-OVER",
		State:  store.Planned,
		Ticket: tickets.Ticket{Source: "jira", Key: "KW-OVER", Repo: "demo", Title: "Fix", Body: "Body"},
		Plan:   "1. Edit handler.go",
		DiscussionRounds: []store.DiscussionRound{
			{ID: "discussion-1", At: now, Reply: "KEEP_OWNER_DISCUSSION " + strings.Repeat("d", 4000)},
		},
	}
	if err := o.start(context.Background(), &rec, "approved"); err != nil {
		t.Fatalf("start(oversized merged discussion context) = %v, want nil", err)
	}
	if rec.Task.Context == nil {
		t.Fatal("start() dropped entire Context instead of fitting")
	}
	raw, err := json.Marshal(rec.Task.Context)
	if err != nil || len(raw) > ctxbundle.MaxInlineJSONBytes {
		t.Fatalf("fitted start Context JSON = %d bytes (err=%v), want <= %d", len(raw), err, ctxbundle.MaxInlineJSONBytes)
	}
	hasDisc := false
	for _, it := range rec.Task.Context.Items {
		if ctxbundle.IsDiscussionItem(it) && strings.Contains(it.Body, "KEEP_OWNER_DISCUSSION") {
			hasDisc = true
		}
	}
	if !hasDisc {
		t.Fatalf("start() did not preserve discussion item after fitting: %+v", rec.Task.Context.Items)
	}

	// 2. startRepro() merges triage context that pushes the bundle over 64 KiB;
	// fitting must run before rec.Task.Validate() so startRepro() succeeds.
	reproRec := store.Record{
		ID:     "KW-OVER-REPRO",
		State:  store.Triaged,
		Ticket: tickets.Ticket{Source: "jira", Key: "KW-OVER-REPRO", Repo: "demo", Title: "Bug", Body: "Body"},
		TriageContext: &store.TriageContext{
			At:    now,
			Notes: strings.Repeat("t", 4000),
		},
	}
	if err := o.startRepro(context.Background(), &reproRec, now); err != nil {
		t.Fatalf("startRepro(oversized merged triage context) = %v, want nil", err)
	}
	if reproRec.Task.Context != nil {
		reproRaw, merr := json.Marshal(reproRec.Task.Context)
		if merr != nil || len(reproRaw) > ctxbundle.MaxInlineJSONBytes {
			t.Fatalf("fitted startRepro Context JSON = %d bytes (err=%v), want <= %d", len(reproRaw), merr, ctxbundle.MaxInlineJSONBytes)
		}
	}
}
