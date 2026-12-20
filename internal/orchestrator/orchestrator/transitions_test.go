package orchestrator

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/publisher/flow"
	"github.com/jkjamies/agy-sdlc/internal/publisher/publish"
	"github.com/jkjamies/agy-sdlc/internal/publisher/resolve"
)

func TestCanReopenClosedRecord(t *testing.T) {
	t.Parallel()
	closedRec := store.Record{ID: "KW-1", State: store.Closed, Ticket: tickets.Ticket{Repo: "repo-a"}}
	if !canReopenClosedRecord(closedRec, nil, "repo-a") {
		t.Fatal("plain closed pre-PR record should reopen")
	}
	if canReopenClosedRecord(store.Record{ID: "KW-1", State: store.Waiting}, nil, "repo-a") {
		t.Fatal("non-closed record should not reopen")
	}
	if canReopenClosedRecord(store.Record{ID: "KW-1", State: store.Closed, PR: 5}, nil, "repo-a") {
		t.Fatal("PR-backed closed record should not reopen")
	}
	if canReopenClosedRecord(store.Record{ID: "KW-1", State: store.Closed, Notes: []string{"pending"}}, nil, "repo-a") {
		t.Fatal("closed record with pending notes should not reopen")
	}
	suppressed := store.Record{ID: "KW-1", State: store.Closed, SuppressRepickup: true, Ticket: tickets.Ticket{Repo: "repo-a"}}
	if canReopenClosedRecord(suppressed, []string{"AGY"}, "repo-a") {
		t.Fatal("suppressed record without repo label should not reopen")
	}
	if !canReopenClosedRecord(suppressed, []string{"AGY", "repo:repo-a"}, "repo-a") {
		t.Fatal("suppressed record with explicit repo label should reopen")
	}
}

func TestApprovalRequirementAndPublishTransitions(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)

	why, ok := approvalRequirement(store.Record{Questions: []string{"Q1?"}}, nil)
	if !ok || why != "1 open question needs the owner's answer or approval" {
		t.Fatalf("1 question approvalRequirement = (%q, %v)", why, ok)
	}
	why, ok = approvalRequirement(store.Record{Questions: []string{"Q1?", "Q2?"}}, nil)
	if !ok || why != "2 open questions need the owner's answer or approval" {
		t.Fatalf("2 questions approvalRequirement = (%q, %v)", why, ok)
	}
	why, ok = approvalRequirement(store.Record{Kind: "feature", Risk: "high"}, func(store.Record) bool { return true })
	if !ok || why != "feature work at high risk needs the owner's approval" {
		t.Fatalf("policy approvalRequirement = (%q, %v)", why, ok)
	}
	if _, ok := approvalRequirement(store.Record{}, nil); ok {
		t.Fatal("expected no approval requirement")
	}

	resolveRec := store.Record{ID: "KW-2", State: store.Verified, Failures: 2, Task: task.Task{Kind: task.KindResolve}}
	if applyResolvePublishConflict(&resolveRec, errors.New("other"), now) {
		t.Fatal("unexpected conflict match for generic error")
	}
	if !applyResolvePublishConflict(&resolveRec, flow.ErrPRNotOpen, now) || resolveRec.State != store.Published || resolveRec.Failures != 0 {
		t.Fatalf("ErrPRNotOpen transition = %+v", resolveRec)
	}
	resolveRec.State, resolveRec.Failures = store.Verified, 2
	if !applyResolvePublishConflict(&resolveRec, publish.ErrBranchMoved, now) || resolveRec.State != store.Published || resolveRec.Failures != 0 {
		t.Fatalf("ErrBranchMoved transition = %+v", resolveRec)
	}

	noPRRec := store.Record{ID: "SCHED-1", NoPR: true, State: store.Verified}
	if shouldLink := applyPublishOutcome(&noPRRec, flow.Published{Commit: "abcdef123456", Branch: "agy/sched-1", Unreviewed: "cli off"}, now); shouldLink || noPRRec.State != store.Merged || !strings.Contains(noPRRec.Reason, "abcdef1") {
		t.Fatalf("NoPR publish outcome: shouldLink=%v rec=%+v", shouldLink, noPRRec)
	}

	planRec := store.Record{ID: "KW-3", State: store.Waiting, PR: 7, FixFailures: 2, Tokens: 100, Reviews: 1}
	eff := applyPlanRound(&planRec, flow.Plan{
		Promoted: true,
		Reason:   "ready for review: clean",
		Decision: resolve.Decision{Unlabel: true, OwnerActivityAt: now},
	}, now)
	if !eff.notifyReady || eff.readyMsg != "clean" || planRec.State != store.Published || planRec.FixFailures != 0 || planRec.Tokens != 0 || planRec.Reviews != 0 {
		t.Fatalf("applyPlanRound promoted+unlabel: eff=%+v rec=%+v", eff, planRec)
	}
}

func TestReconcileTicketRepos(t *testing.T) {
	t.Parallel()
	primary := store.Record{ID: "KW-10", Ticket: tickets.Ticket{Key: "KW-10", Repo: "repo-a", Repos: []string{"repo-a"}}}

	// Unmatched explicit repo label clears Repo so ticket returns to unrouted handling.
	got, ok := reconcileTicketRepos(primary, tickets.Ticket{Key: "KW-10", Labels: []string{"repo:typo"}}, func(string) bool { return false }, func() []string { return nil })
	if !ok || got.Repo != "" {
		t.Fatalf("invalid repo label = (%+v, %v), want empty Repo", got, ok)
	}

	// Child record whose repo was dropped no longer qualifies.
	child := store.Record{ID: RecordIDForRepo(tickets.Ticket{Key: "KW-10"}, "repo-b"), Ticket: tickets.Ticket{Key: "KW-10", Repo: "repo-b"}}
	if _, ok := reconcileTicketRepos(child, tickets.Ticket{Key: "KW-10", Repo: "repo-a", Repos: []string{"repo-a"}}, func(string) bool { return false }, func() []string { return nil }); ok {
		t.Fatal("child record with dropped repo should not qualify")
	}

	// Primary record whose repo was swapped to an unclaimed repo adopts the unclaimed repo.
	got, ok = reconcileTicketRepos(primary, tickets.Ticket{Key: "KW-10", Repo: "repo-b", Repos: []string{"repo-b", "repo-c"}}, func(r string) bool { return r == "repo-b" }, func() []string { return nil })
	if !ok || got.Repo != "repo-c" {
		t.Fatalf("swapped primary repo = (%+v, %v), want repo-c", got, ok)
	}
}

func TestDecideFailedAttemptResume(t *testing.T) {
	t.Parallel()
	issued := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)

	// Fresh verified checkpoint on first attempt enables auto-resume with verified state.
	dec := decideFailedAttemptResume(failedAttemptResumeInput{
		hasPatchInScope: true,
		issued:          issued,
		haveRes:         true,
		res:             task.Result{Patch: "change.patch", PatchVerified: true, StartedAt: issued, FinishedAt: issued.Add(time.Minute)},
	})
	if !dec.resumeNext || dec.unverifiedCheckpoint || dec.pausePreserve {
		t.Fatalf("fresh verified checkpoint decision = %+v", dec)
	}

	// Stale checkpoint from before Issued cannot auto-resume an unresumed attempt.
	dec = decideFailedAttemptResume(failedAttemptResumeInput{
		hasPatchInScope: true,
		issued:          issued,
		haveRes:         true,
		res:             task.Result{Patch: "change.patch", PatchVerified: true, FinishedAt: issued.Add(-time.Second)},
	})
	if dec.resumeNext || dec.pausePreserve {
		t.Fatalf("stale checkpoint decision = %+v, want fresh retry", dec)
	}

	// Saved-patch seed apply failure pauses to preserve checkpoint.
	dec = decideFailedAttemptResume(failedAttemptResumeInput{
		wasResuming:     true,
		keepOutputs:     true,
		hasPatchInScope: true,
		reason:          "applying saved patch failed",
	})
	if !dec.pausePreserve || !strings.Contains(dec.pauseLead, "could not apply the saved checkpoint") {
		t.Fatalf("applySeedFailed decision = %+v", dec)
	}

	// Second non-infra unverified failure pauses to preserve checkpoint.
	dec = decideFailedAttemptResume(failedAttemptResumeInput{
		wasResuming:          true,
		unverifiedCheckpoint: true,
		hasPatchInScope:      true,
		reason:               "tests failed",
		haveRes:              true,
		res:                  task.Result{Rounds: []task.Round{{Checks: []task.CheckResult{{Name: "test", OK: false}}}}},
	})
	if !dec.pausePreserve || !strings.Contains(dec.pauseLead, "instead of restarting from scratch") {
		t.Fatalf("unverifiedSecondFail decision = %+v", dec)
	}
}

func TestEvaluateTicketRemarksAndEditInvalidation(t *testing.T) {
	t.Parallel()
	askedAt := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	remarks := []tickets.Remark{
		{ID: "1", ByOwner: false, Created: askedAt.Add(time.Minute), Body: "/approve"},
		{ID: "2", ByOwner: true, Created: askedAt, Body: "/approve"},
		{ID: "3", ByOwner: true, Created: askedAt.Add(2 * time.Minute), Body: askWithQuestions},
		{ID: "4", ByOwner: true, Created: askedAt.Add(3 * time.Minute), Body: "Use option 2."},
		{ID: "5", ByOwner: true, Created: askedAt.Add(4 * time.Minute), Body: "/replan focus on errors"},
	}
	approved, reply, commentIDs := evaluateTicketRemarks(remarks, askedAt, true)
	if approved || reply != "Use option 2.\n\nfocus on errors" || !slices.Equal(commentIDs, []string{"4", "5"}) {
		t.Fatalf("evaluateTicketRemarks = (%v, %q, %v)", approved, reply, commentIDs)
	}
	approved, reply, commentIDs = evaluateTicketRemarks([]tickets.Remark{{ID: "6", ByOwner: true, Created: askedAt.Add(time.Minute), Body: "/approve"}}, askedAt, false)
	if !approved || reply != "" || len(commentIDs) != 0 {
		t.Fatalf("evaluateTicketRemarks approve = (%v, %q, %v)", approved, reply, commentIDs)
	}

	rec := store.Record{
		ID:           "KW-20",
		Source:       "jira",
		State:        store.Approval,
		Ticket:       tickets.Ticket{Key: "KW-20", Repo: "repo-a", Title: "Old", Body: "Body"},
		Plan:         "plan",
		Questions:    []string{"Q?"},
		Discussion:   []string{"round 1"},
		PriorPlan:    "prior",
		PriorTicket:  "snap",
		AskedAt:      askedAt,
		AskedLocalAt: askedAt,
	}
	edited := tickets.Ticket{Key: "KW-20", Repo: "repo-b", Title: "New", Body: "Body"}
	if !ticketEdited(edited, rec.Ticket) {
		t.Fatal("ticketEdited should detect title/repo change")
	}
	invalidateEditedTicket(&rec, edited, ticketEditPolicy{
		clearApproval: true,
		clearResume:   true,
		noteContext:   "while waiting for approval",
		reasonContext: "while it waited for approval",
	}, askedAt.Add(time.Minute))
	if rec.State != store.Found || rec.Ticket.Repo != "repo-a" || rec.Plan != "" || len(rec.Discussion) != 0 || rec.PriorPlan != "" || rec.Replans != 1 {
		t.Fatalf("invalidateEditedTicket = %+v", rec)
	}
}

func TestBuildAdoptedRecordAndFormatCancelMessage(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)

	rec := buildAdoptedRecord(adoptTarget{
		cfg:    repoconfig.Config{Name: "my-repo"},
		owner:  "acme",
		repo:   "my-repo",
		number: 42,
	}, resolve.PR{Title: "Fix bug", Body: "details"}, now)
	if rec.State != store.Published || rec.PR != 42 || rec.PRURL != "https://github.com/acme/my-repo/pull/42" || !rec.Linked {
		t.Fatalf("buildAdoptedRecord new = %+v", rec)
	}

	dropped := rec
	dropped.State = store.Dropped
	dropped.Notes = []string{"stale"}
	dropped.HandOff = "old"
	re := buildAdoptedRecord(adoptTarget{
		cfg:      repoconfig.Config{Name: "my-repo"},
		owner:    "acme",
		repo:     "my-repo",
		number:   42,
		existing: &dropped,
	}, resolve.PR{URL: "https://github.com/acme/my-repo/pull/42", Title: "Updated"}, now.Add(time.Minute))
	if re.State != store.Published || re.Reason != "re-adopted by the owner" || len(re.Notes) != 0 || re.HandOff != "" || re.Ticket.Title != "Updated" {
		t.Fatalf("buildAdoptedRecord re-adopt = %+v", re)
	}

	sched := store.Record{ID: "SCHED-1", Source: "schedule:daily"}
	if got := formatCancelMessage(sched, dropUnlabelResult{}); got != "Cancelled SCHED-1." {
		t.Fatalf("schedule cancel message = %q", got)
	}
	tkRec := store.Record{ID: "KW-30", Source: "jira", Ticket: tickets.Ticket{Source: "jira", Key: "KW-30", Repo: "web"}}
	if got := formatCancelMessage(tkRec, dropUnlabelResult{label: "AGY"}); got != "Cancelled KW-30 and removed AGY from KW-30." {
		t.Fatalf("trigger unlabel message = %q", got)
	}
	if got := formatCancelMessage(tkRec, dropUnlabelResult{}); got != "Cancelled KW-30 and removed the trigger label from KW-30." {
		t.Fatalf("fallback trigger unlabel message = %q", got)
	}
	if got := formatCancelMessage(tkRec, dropUnlabelResult{sibling: true, repoRemoved: true}); got != "Cancelled KW-30 and removed repo:web from KW-30." {
		t.Fatalf("sibling repo removed message = %q", got)
	}
	if got := formatCancelMessage(tkRec, dropUnlabelResult{sibling: true}); got != "Cancelled KW-30 (repo:web was already absent from KW-30)." {
		t.Fatalf("sibling repo absent message = %q", got)
	}
	noRepoRec := store.Record{ID: "KW-31", Source: "jira", Ticket: tickets.Ticket{Source: "jira", Key: "KW-31"}}
	if got := formatCancelMessage(noRepoRec, dropUnlabelResult{sibling: true}); got != "Cancelled KW-31 (repo label was already absent from KW-31)." {
		t.Fatalf("sibling empty repo message = %q", got)
	}
	if got := formatCancelMessage(tkRec, dropUnlabelResult{suppressRepickup: true, repoRemoved: true, label: "AGY"}); !strings.Contains(got, "removed repo:web") || !strings.Contains(got, "Left AGY on KW-30") {
		t.Fatalf("suppressed cancel message = %q", got)
	}
}

func TestProgressHelpersAndTeamsThreadPayload(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)

	if got := progressOutcome(flow.Progress{Stage: ""}, true, ""); got != "running (agent)" {
		t.Fatalf("progressOutcome empty stage = %q", got)
	}
	if got := progressOutcome(flow.Progress{}, false, "ready_for_pr"); got != "ready_for_pr" {
		t.Fatalf("progressOutcome final = %q", got)
	}

	rec := store.Record{
		ID:      "KW-40",
		State:   store.Triaged,
		Reason:  "triage: no triage model is configured",
		History: []store.Event{{At: now, To: store.Found, Why: "assigned to the owner and labeled AGY"}},
		Ticket:  tickets.Ticket{Key: "KW-40", Title: "Title", Repo: "web"},
	}
	th := teamsThreadPayload(rec, "KW-40")
	if th.State != string(store.Found) || th.Reason != "assigned to the owner and labeled AGY" {
		t.Fatalf("teamsThreadPayload = %+v", th)
	}
}
