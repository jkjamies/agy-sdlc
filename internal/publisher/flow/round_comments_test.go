package flow

import (
	"slices"
	"strings"
	"testing"

	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/publisher/resolve"
)

func sampleCommentTask(comments ...task.PRComment) task.Task {
	return task.Task{
		ID:      "kw-pr7-r1",
		Kind:    task.KindResolve,
		Repo:    "kw",
		BaseRef: "main",
		Ticket:  task.Ticket{Source: task.SourceGitHubPR, Key: "KW-7", Title: "Fix comments"},
		PR: &task.PullRequest{
			Number:   7,
			HeadRef:  "agy/KW-7",
			HeadSHA:  strings.Repeat("a", 40),
			Round:    1,
			Comments: comments,
		},
	}
}

func TestFitPRCommentsPureHelpers(t *testing.T) {
	t.Run("trimTicketBody", func(t *testing.T) {
		tk := sampleCommentTask(task.PRComment{ID: "P1", CommentID: 10, Author: "owner", Body: "short"})
		tk.Ticket.Body = strings.Repeat("x", queue.MaxItem)
		if !trimTicketBody(&tk, maxContextBody) {
			t.Fatalf("trimTicketBody() = false, want true once body trimmed below queue.MaxItem")
		}
		if len([]rune(tk.Ticket.Body)) != maxContextBody {
			t.Fatalf("len(Ticket.Body) = %d, want %d", len([]rune(tk.Ticket.Body)), maxContextBody)
		}
		if trimTicketBody(&tk, maxContextBody) {
			t.Fatalf("trimTicketBody() on already-bounded body = true, want false")
		}
	})

	t.Run("reconcileSkippedCommentID", func(t *testing.T) {
		pr := &task.PullRequest{
			SkippedCommentID: 50,
			Comments:         []task.PRComment{{CommentID: 20}, {CommentID: 40}},
		}
		reconcileSkippedCommentID(pr)
		if pr.SkippedCommentID != 0 {
			t.Fatalf("SkippedCommentID = %d, want 0 when all kept IDs are below it", pr.SkippedCommentID)
		}

		pr2 := &task.PullRequest{
			SkippedCommentID: 50,
			Comments:         []task.PRComment{{CommentID: 20}, {CommentID: 60}},
		}
		reconcileSkippedCommentID(pr2)
		if pr2.SkippedCommentID != 50 {
			t.Fatalf("SkippedCommentID = %d, want 50 when a kept ID exceeds it", pr2.SkippedCommentID)
		}
	})

	t.Run("dropOversizedComments", func(t *testing.T) {
		tk := sampleCommentTask(
			task.PRComment{ID: "P1", CommentID: 100, Author: "owner", Body: strings.Repeat("z", queue.MaxItem)},
			task.PRComment{ID: "P2", CommentID: 200, Author: "owner", Body: "please rename helper"},
		)
		if !dropOversizedComments(&tk, 1) {
			t.Fatalf("dropOversizedComments() = false, want true")
		}
		if tk.PR.SkippedCommentID != 100 {
			t.Fatalf("SkippedCommentID = %d, want 100", tk.PR.SkippedCommentID)
		}
		if len(tk.PR.Comments) != 1 || tk.PR.Comments[0].ID != "P1" || tk.PR.Comments[0].CommentID != 200 {
			t.Fatalf("Comments = %+v, want single renumbered comment 200", tk.PR.Comments)
		}
	})

	t.Run("dropHighestIDComments", func(t *testing.T) {
		half := strings.Repeat("m", queue.MaxItem*2/3)
		tk := sampleCommentTask(
			task.PRComment{ID: "P1", CommentID: 300, Author: "owner", Body: half},
			task.PRComment{ID: "P2", CommentID: 100, Author: "owner", Body: half},
		)
		if !dropHighestIDComments(&tk, 1) {
			t.Fatalf("dropHighestIDComments() = false, want true")
		}
		if len(tk.PR.Comments) != 1 || tk.PR.Comments[0].ID != "P1" || tk.PR.Comments[0].CommentID != 100 {
			t.Fatalf("Comments = %+v, want lower CommentID 100 kept and renumbered to P1", tk.PR.Comments)
		}
	})

	t.Run("truncateLoneComment", func(t *testing.T) {
		tk := sampleCommentTask(task.PRComment{ID: "P1", CommentID: 400, Author: "owner", Body: strings.Repeat("q", queue.MaxItem+1024)})
		truncateLoneComment(&tk)
		if !tk.PR.Comments[0].Truncated {
			t.Fatalf("Comments[0].Truncated = false, want true")
		}
		if !fitsQueueItem(tk) {
			t.Fatalf("truncated task still exceeds queue.MaxItem")
		}
		if tk.PR.Comments[0].Body == "" {
			t.Fatalf("Comments[0].Body is empty, want bounded prefix")
		}
	})

	t.Run("FitResolveTask", func(t *testing.T) {
		tk := sampleCommentTask(task.PRComment{ID: "P1", CommentID: 500, Author: "owner", Body: "ok"})
		if !FitResolveTask(&tk) {
			t.Fatal("FitResolveTask(small) = false, want true")
		}
		nilPR := task.Task{ID: "kw-pr7-r1", Kind: task.KindResolve, Ticket: task.Ticket{Body: strings.Repeat("b", queue.MaxItem)}}
		if FitResolveTask(&nilPR) {
			t.Fatal("FitResolveTask(nil PR oversized) = true, want false")
		}

		// A resolve round packed to queue.MaxItem with check text + body still fits
		// after dispatch adds MirrorKey and SeedBaseSHA.
		tight := sampleCommentTask()
		tight.Ticket.Body = strings.Repeat("b", maxContextBody+1024)
		tight.PR.Checks = []task.Check{{ID: "C1", Name: "ci", Text: strings.Repeat("c", maxCheckText)}}
		tight.Ticket.Body = strings.Repeat("b", queue.MaxItem)
		tight.MirrorKey = "kw-0123456789ab"
		tight.SeedBaseSHA = strings.Repeat("d", 40)
		if !FitResolveTask(&tight) || !fitsQueueItem(tight) {
			t.Fatalf("FitResolveTask(oversized body+check) failed to fit within queue.MaxItem")
		}

		// An unshrinkable oversized thread ask cannot fit and returns false.
		unshrinkable := sampleCommentTask()
		unshrinkable.PR.Threads = []task.Thread{{ID: "T1", Asks: []task.Ask{{Body: strings.Repeat("u", queue.MaxItem+1024)}}}}
		if FitResolveTask(&unshrinkable) {
			t.Fatal("FitResolveTask(unshrinkable) = true, want false")
		}
	})
}

func TestApplyThreadDispositions(t *testing.T) {
	p := &Published{
		ReviewDispositions: []ReviewDisposition{{Key: "existing:1", Verdict: task.VerdictFixed}},
	}
	seen := map[string]bool{"persisted:1": true}
	items := []ReviewDisposition{
		{Key: "", Verdict: task.VerdictFixed},
		{Key: "persisted:1", Verdict: task.VerdictFixed},
		{Key: "existing:1", Verdict: task.VerdictInvalid},
		{Key: "th1:1", Verdict: task.VerdictFixed},
		{Key: "th1:1", Verdict: task.VerdictInvalid},
		{Key: "th2:1", Verdict: task.VerdictInvalid},
		{Key: "th3:1", Verdict: task.VerdictNeedsPerson},
		{Key: "th4:1", Verdict: "unknown"},
	}
	applyThreadDispositions(seen, items, p)

	wantStats := task.ReviewStats{Accepted: 1, Rejected: 1, Escalated: 2}
	if p.ReviewStats != wantStats {
		t.Fatalf("ReviewStats = %+v, want %+v", p.ReviewStats, wantStats)
	}
	if len(p.ReviewDispositions) != 5 {
		t.Fatalf("ReviewDispositions = %+v, want 5 entries", p.ReviewDispositions)
	}

	pNilSeen := &Published{}
	applyThreadDispositions(nil, []ReviewDisposition{{Key: "th9:2", Verdict: task.VerdictFixed}}, pNilSeen)
	if pNilSeen.ReviewStats.Accepted != 1 || len(pNilSeen.ReviewDispositions) != 1 {
		t.Fatalf("applyThreadDispositions(nil seen) = %+v, want 1 accepted", pNilSeen)
	}
}

func TestComputePRReviewObservation(t *testing.T) {
	tel := resolve.ReviewTelemetry{
		ReviewedHeads: []string{"sha-rec", "sha-prior", "sha-new", "sha-new"},
		BotThreads: []resolve.BotThread{
			{NodeID: "T-rec", Severity: "major"},
			{NodeID: "T-prior", Severity: "minor"},
			{NodeID: "T-new-1", Severity: "critical"},
			{NodeID: "T-new-1", Severity: "major"},
			{NodeID: "T-new-2", Severity: "minor"},
		},
	}
	rec := prRecord{CountedHeads: []string{"sha-rec"}, CountedThreads: []string{"T-rec"}}
	prior := PRReviewSeen{Heads: []string{"sha-prior"}, Threads: []string{"T-prior"}}

	obs := computePRReviewObservation(tel, rec, prior)
	wantDelta := task.ReviewStats{PRReviews: 1, Critical: 1, Minor: 1}
	if obs.Delta != wantDelta {
		t.Fatalf("Delta = %+v, want %+v", obs.Delta, wantDelta)
	}
	if !slices.Equal(obs.Seen.Heads, []string{"sha-new"}) {
		t.Fatalf("Seen.Heads = %v, want [sha-new]", obs.Seen.Heads)
	}
	if !slices.Equal(obs.Seen.Threads, []string{"T-new-1", "T-new-2"}) {
		t.Fatalf("Seen.Threads = %v, want [T-new-1 T-new-2]", obs.Seen.Threads)
	}
	if len(obs.Threads) != 2 || obs.Threads[0].NodeID != "T-new-1" || obs.Threads[1].NodeID != "T-new-2" {
		t.Fatalf("Threads = %+v, want T-new-1 and T-new-2", obs.Threads)
	}
}

func TestChangePathFilters(t *testing.T) {
	cfg := repoconfig.Config{Name: "kw"}.WithDefaults()
	paths := []string{"README.md", "AGENTS.md", ".github/workflows/ci.yml", ".coderabbit.yaml"}

	prot, held := changePathFilters(cfg, false)
	if held == nil {
		t.Fatalf("changePathFilters(noPR=false) heldFn = nil, want non-nil")
	}
	if got := prot(paths); !slices.Equal(got, []string{".github/workflows/ci.yml"}) {
		t.Fatalf("noPR=false protected = %v, want [.github/workflows/ci.yml]", got)
	}
	if got := held(paths); !slices.Equal(got, []string{"AGENTS.md", ".coderabbit.yaml"}) {
		t.Fatalf("noPR=false held = %v, want [AGENTS.md .coderabbit.yaml]", got)
	}

	protNoPR, heldNoPR := changePathFilters(cfg, true)
	if heldNoPR != nil {
		t.Fatalf("changePathFilters(noPR=true) heldFn = non-nil, want nil")
	}
	if got := protNoPR(paths); !slices.Equal(got, []string{".coderabbit.yaml", ".github/workflows/ci.yml", "AGENTS.md"}) {
		t.Fatalf("noPR=true protected = %v, want sorted union of protected and held paths", got)
	}
}

func TestRoundItemsLabel(t *testing.T) {
	cases := []struct {
		name string
		pr   *task.PullRequest
		want string
	}{
		{name: "none", pr: &task.PullRequest{}, want: "item"},
		{name: "threadsOnly", pr: &task.PullRequest{Threads: []task.Thread{{ID: "T1"}}}, want: "every thread"},
		{name: "checksAndComments", pr: &task.PullRequest{Checks: []task.Check{{ID: "C1"}}, Comments: []task.PRComment{{ID: "P1"}}}, want: "every failing check and pull request comment"},
		{name: "allThree", pr: &task.PullRequest{Threads: []task.Thread{{ID: "T1"}}, Checks: []task.Check{{ID: "C1"}}, Comments: []task.PRComment{{ID: "P1"}}}, want: "every thread, failing check, and pull request comment"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := roundItemsLabel(tc.pr); got != tc.want {
				t.Fatalf("roundItemsLabel() = %q, want %q", got, tc.want)
			}
		})
	}
}
