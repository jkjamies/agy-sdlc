package orchestrator

import (
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/publisher/flow"
	"github.com/jkjamies/agy-sdlc/internal/publisher/resolve"
)

func TestHumanReviewAlertsTeamsRepliesAndSeparateMacOSGroup(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	told := e.told()
	teams := &fakeTeams{}
	e.o.Teams = teams

	// Newly published Draft PR seeds immediately as draft without firing human-review alerts.
	e.gh.draft = true
	toPublished(t, e)
	rec := e.record(t)
	if rec.PRReview == nil || !rec.PRReview.Seeded || rec.PRReview.Status != store.ReviewStatusDraft {
		t.Fatalf("PRReview after publish = %+v, want seeded draft", rec.PRReview)
	}
	if len(*told) != 0 {
		t.Fatalf("unexpected initial notices = %v", *told)
	}
	// Root Teams thread was created on pickup.
	if len(teams.threads) != 1 {
		t.Fatalf("Teams threads = %d, want 1", len(teams.threads))
	}
	teams.replies = nil

	// 1. Step 1 MarkReady updates PRReview to waiting_for_review quietly.
	e.gh.plans = []flow.Plan{{
		MarkedReady: true,
		Reason:      "checks settled",
		HumanReview: resolve.HumanReview{Status: resolve.ReviewStatusDraft},
	}}
	e.tick(t)
	rec = e.record(t)
	if rec.PRReview.Status != store.ReviewStatusWaitingForReview || len(*told) != 0 || len(teams.replies) != 1 || teams.replies[0].Reason != "checks settled" {
		t.Fatalf("after MarkReady: PRReview=%+v told=%v replies=%v", rec.PRReview, *told, teams.replies)
	}

	// 2. Step 2 Promoted fires ready-for-review under group KW-12; later human CHANGES_REQUESTED
	//    with an unbacked thread coalesces to ONE alert under group KW-12.review and replies to Teams.
	t1 := time.Date(2026, 10, 13, 13, 0, 0, 0, time.UTC)
	e.gh.plans = []flow.Plan{
		{
			Promoted:    true,
			Reason:      "ready for review: CodeRabbit reviewed abc",
			HumanReview: resolve.HumanReview{Status: resolve.ReviewStatusWaitingForReview},
		},
		{
			Reason: "no unanswered threads",
			HumanReview: resolve.HumanReview{
				Status:             resolve.ReviewStatusChangesRequested,
				UnbackedThreads:    1,
				UnbackedThreadIDs:  []string{"T1"},
				ChangesRequestedAt: t1,
				LatestFeedbackAt:   t1,
				LatestCommentID:    100,
			},
		},
	}
	e.tick(t)
	e.tick(t)
	if len(*told) != 2 {
		t.Fatalf("told = %q, want 2 notices (ready for review + changes requested)", *told)
	}
	if e.groups[0] != "KW-12" || e.groups[1] != "KW-12.review" {
		t.Fatalf("groups = %q, want [KW-12 KW-12.review]", e.groups)
	}
	if !strings.HasPrefix((*told)[1], "KW-12 has changes requested:") {
		t.Fatalf("second notice = %q, want changes requested", (*told)[1])
	}
	if len(teams.replies) < 2 || !strings.Contains(teams.replies[len(teams.replies)-1].Reason, "human review: changes requested (1 unbacked thread)") {
		t.Fatalf("Teams replies = %+v", teams.replies)
	}

	// 3. Re-running with identical state fires no duplicate alerts.
	teams.replies = nil
	e.gh.plans = []flow.Plan{{
		Reason: "no unanswered threads",
		HumanReview: resolve.HumanReview{
			Status:             resolve.ReviewStatusChangesRequested,
			UnbackedThreads:    1,
			UnbackedThreadIDs:  []string{"T1"},
			ChangesRequestedAt: t1,
			LatestFeedbackAt:   t1,
			LatestCommentID:    100,
		},
	}}
	e.tick(t)
	if len(*told) != 2 || len(teams.replies) != 0 {
		t.Fatalf("idempotent pass fired extra alerts: told=%v replies=%v", *told, teams.replies)
	}

	// 4. Approved + checks green (even with existing unbacked nit thread T1) fires ready to merge.
	t2 := t1.Add(10 * time.Minute)
	e.gh.plans = []flow.Plan{{
		Reason: "no unanswered threads",
		HumanReview: resolve.HumanReview{
			Status:            resolve.ReviewStatusReadyToMerge,
			UnbackedThreads:   1,
			UnbackedThreadIDs: []string{"T1"},
			Approved:          true,
			ReadyToMerge:      true,
			ApprovedAt:        t2,
			LatestFeedbackAt:  t1,
			LatestCommentID:   100,
		},
	}}
	e.tick(t)
	if len(*told) != 3 || (*told)[2] != "KW-12 is ready to merge: Approved, checks green, and ready to merge." {
		t.Fatalf("ready to merge notice = %q", *told)
	}
	if e.groups[2] != "KW-12.review" {
		t.Fatalf("ready to merge group = %q, want KW-12.review", e.groups[2])
	}

	// 5. Post-approval human comment after approval fires a feedback alert while keeping ready_to_merge.
	t3 := t2.Add(5 * time.Minute)
	e.gh.plans = []flow.Plan{{
		Reason: "no unanswered threads",
		HumanReview: resolve.HumanReview{
			Status:            resolve.ReviewStatusReadyToMerge,
			UnbackedThreads:   1,
			UnbackedThreadIDs: []string{"T1"},
			Approved:          true,
			ReadyToMerge:      true,
			ApprovedAt:        t2,
			LatestFeedbackAt:  t3,
			LatestCommentID:   105,
			OwnerActivityAt:   t2,
		},
	}}
	e.tick(t)
	if len(*told) != 4 || !strings.HasPrefix((*told)[3], "KW-12 has new review feedback:") {
		t.Fatalf("post-approval feedback notice = %q", *told)
	}

	// 6. Stale/dismissed approval followed by re-approval re-notifies ready to merge.
	e.gh.plans = []flow.Plan{
		{
			Reason: "no unanswered threads",
			HumanReview: resolve.HumanReview{
				Status:           resolve.ReviewStatusWaitingForReview,
				Approved:         false,
				ReadyToMerge:     false,
				LatestFeedbackAt: t3,
				LatestCommentID:  105,
				OwnerActivityAt:  t3.Add(time.Minute),
			},
		},
		{
			Reason: "no unanswered threads",
			HumanReview: resolve.HumanReview{
				Status:           resolve.ReviewStatusReadyToMerge,
				Approved:         true,
				ReadyToMerge:     true,
				ApprovedAt:       t3.Add(2 * time.Minute),
				LatestFeedbackAt: t3,
				LatestCommentID:  105,
				OwnerActivityAt:  t3.Add(time.Minute),
			},
		},
	}
	e.tick(t)
	e.tick(t)
	if len(*told) != 5 || (*told)[4] != "KW-12 is ready to merge: Approved, checks green, and ready to merge." {
		t.Fatalf("re-approval notice = %q", *told)
	}

	// 7. Losing merge readiness while remaining approved (e.g. check rerun) clears NotifiedReady,
	//    remains silent while unready, and emits the recovery alert and Teams Remark when ready again.
	teams.replies = nil
	readyAgain := resolve.HumanReview{
		Status:           resolve.ReviewStatusReadyToMerge,
		Approved:         true,
		ReadyToMerge:     true,
		ApprovedAt:       t3.Add(2 * time.Minute),
		LatestFeedbackAt: t3,
		LatestCommentID:  105,
		OwnerActivityAt:  t3.Add(time.Minute),
	}
	notReadyCheckRerun := resolve.HumanReview{
		Status:           resolve.ReviewStatusWaitingForReview,
		Approved:         true,
		ReadyToMerge:     false,
		ApprovedAt:       t3.Add(2 * time.Minute),
		LatestFeedbackAt: t3,
		LatestCommentID:  105,
		OwnerActivityAt:  t3.Add(time.Minute),
	}
	e.gh.plans = []flow.Plan{
		{Reason: "no unanswered threads", HumanReview: readyAgain},
		{Reason: "no unanswered threads", HumanReview: notReadyCheckRerun},
	}
	e.tick(t)
	e.tick(t)
	rec = e.record(t)
	if len(*told) != 5 || len(teams.replies) != 0 || rec.PRReview.NotifiedReady {
		t.Fatalf("check rerun while approved: told=%v replies=%v NotifiedReady=%v", *told, teams.replies, rec.PRReview.NotifiedReady)
	}
	e.gh.plans = []flow.Plan{
		{Reason: "no unanswered threads", HumanReview: readyAgain},
		{Reason: "no unanswered threads", HumanReview: readyAgain},
	}
	e.tick(t)
	e.tick(t)
	if len(*told) != 6 || (*told)[5] != "KW-12 is ready to merge: Approved, checks green, and ready to merge." || e.groups[5] != "KW-12.review" {
		t.Fatalf("recovery ready notice = told:%v groups:%v", *told, e.groups)
	}
	if len(teams.replies) != 1 || !strings.Contains(teams.replies[0].Reason, "human review: approved and ready to merge") {
		t.Fatalf("recovery Teams replies = %+v", teams.replies)
	}

	// 8. Follow-up feedback from an answered/endorsed thread (UnbackedThreads=0, new LatestFeedbackAt/LatestCommentID)
	//    triggers a new review feedback alert and Teams Remark.
	teams.replies = nil
	followUp := t3.Add(5 * time.Minute)
	e.gh.plans = []flow.Plan{{
		Reason: "no unanswered threads",
		HumanReview: resolve.HumanReview{
			Status:           resolve.ReviewStatusNewComment,
			Approved:         true,
			ReadyToMerge:     false,
			ApprovedAt:       t3.Add(2 * time.Minute),
			LatestFeedbackAt: followUp,
			LatestCommentID:  110,
			OwnerActivityAt:  t3.Add(3 * time.Minute),
		},
	}}
	e.tick(t)
	if len(*told) != 7 || !strings.HasPrefix((*told)[6], "KW-12 has new review feedback:") {
		t.Fatalf("follow-up thread feedback notice = %q", *told)
	}
	if len(teams.replies) != 1 || !strings.Contains(teams.replies[0].Reason, "human review: new comment") {
		t.Fatalf("follow-up thread Teams replies = %+v", teams.replies)
	}
}

func TestHumanReviewSeedsSilentlyOnFirstObservationAdoptAndDrop(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	told := e.told()
	teams := &fakeTeams{}
	e.o.Teams = teams

	// Pre-existing Published record without PRReview seeds silently on first observation.
	pre := store.Record{
		ID: "KW-99", Source: "jira", State: store.Published, PR: 9, PRURL: "https://github.com/o/r/pull/9", Linked: true,
		Ticket: e.ticket,
	}
	pre.Ticket.Key = "KW-99"
	if err := e.table.Put(pre); err != nil {
		t.Fatal(err)
	}
	e.src.tickets = nil
	t0 := time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC)
	e.gh.plans = []flow.Plan{{
		Reason: "no unanswered threads",
		HumanReview: resolve.HumanReview{
			Status:             resolve.ReviewStatusReadyToMerge,
			UnbackedThreads:    2,
			UnbackedThreadIDs:  []string{"T-old-1", "T-old-2"},
			Approved:           true,
			ReadyToMerge:       true,
			ApprovedAt:         t0,
			ChangesRequestedAt: t0.Add(-time.Hour),
			LatestFeedbackAt:   t0.Add(-30 * time.Minute),
			LatestCommentID:    55,
		},
	}}
	e.tick(t)
	got, ok, err := e.table.Get("KW-99")
	if err != nil || !ok {
		t.Fatalf("Get(KW-99) = %v, %v", ok, err)
	}
	if got.PRReview == nil || !got.PRReview.Seeded || got.PRReview.Status != store.ReviewStatusReadyToMerge {
		t.Fatalf("seeded PRReview = %+v", got.PRReview)
	}
	if len(*told) != 0 {
		t.Fatalf("pre-existing PR seeded with alerts = %v", *told)
	}
	if len(teams.replies) != 0 {
		t.Fatalf("pre-existing PR seeded with Teams replies = %v", teams.replies)
	}

	// Dropping clears PRReview so re-adoption also seeds silently without alert bursts.
	if _, err := e.o.Drop(ctx, "KW-99"); err != nil {
		t.Fatal(err)
	}
	dropped, _, err := e.table.Get("KW-99")
	if err != nil {
		t.Fatal(err)
	}
	if dropped.PRReview != nil {
		t.Fatalf("dropped PRReview = %+v, want nil", dropped.PRReview)
	}
	e.gh.adoptedPR = resolve.PR{Number: 9, URL: "https://github.com/o/r/pull/9", Title: "Adopted", HeadRef: "agy/KW-99", BaseRef: "main"}
	if _, err := e.o.Adopt(ctx, "KW-99"); err != nil {
		t.Fatal(err)
	}
	teams.replies = nil
	e.gh.plans = []flow.Plan{{
		Reason: "no unanswered threads",
		HumanReview: resolve.HumanReview{
			Status:             resolve.ReviewStatusChangesRequested,
			UnbackedThreads:    1,
			UnbackedThreadIDs:  []string{"T-while-dropped"},
			ChangesRequestedAt: t0.Add(time.Hour),
			LatestFeedbackAt:   t0.Add(time.Hour),
			LatestCommentID:    88,
		},
	}}
	e.tick(t)
	reAdopted, _, err := e.table.Get("KW-99")
	if err != nil {
		t.Fatal(err)
	}
	if reAdopted.PRReview == nil || !reAdopted.PRReview.Seeded || reAdopted.PRReview.Status != store.ReviewStatusChangesRequested {
		t.Fatalf("re-adopted PRReview = %+v", reAdopted.PRReview)
	}
	if len(*told) != 0 || len(teams.replies) != 0 {
		t.Fatalf("re-adopted PR fired stale alerts: told=%v replies=%v", *told, teams.replies)
	}
}

func TestApplyPublishOutcomeInitializesPRReviewByKind(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC)

	newRec := store.Record{ID: "KW-1", State: store.Verified, Task: task.Task{Kind: task.KindNew}}
	applyPublishOutcome(&newRec, flow.Published{PR: 1, URL: "https://github.com/o/r/pull/1", Draft: true}, now)
	if newRec.PRReview == nil || !newRec.PRReview.Seeded || newRec.PRReview.Status != store.ReviewStatusDraft {
		t.Fatalf("new draft PRReview = %+v", newRec.PRReview)
	}

	existing := &store.PRReview{Status: store.ReviewStatusReadyToMerge, Seeded: true, NotifiedReady: true}
	resolveRec := store.Record{ID: "KW-2", State: store.Verified, PR: 2, PRReview: existing, Task: task.Task{Kind: task.KindResolve}}
	applyPublishOutcome(&resolveRec, flow.Published{PR: 2, Commit: "abc"}, now)
	if resolveRec.PRReview != existing {
		t.Fatalf("resolve publish overwrote PRReview: %+v", resolveRec.PRReview)
	}
}
