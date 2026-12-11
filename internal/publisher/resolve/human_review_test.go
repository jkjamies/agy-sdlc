package resolve

import (
	"slices"
	"testing"
	"time"
)

func TestEvaluateHumanReviewFilteringAndStatuses(t *testing.T) {
	t.Parallel()
	p := policy
	p.ReviewBot = CodeRabbit
	p.Teammates = []string{"alice"}

	// Draft PR stays draft even if comments exist.
	draft := readyPR(headCommit)
	draft.IsDraft = true
	draft.Comments = []Comment{{DatabaseID: 10, Author: "alice", AuthorType: "User", Body: "looks early", CreatedAt: at(20)}}
	hr := EvaluateHumanReview(draft, p, Decision{})
	if hr.Status != ReviewStatusDraft || hr.ReadyToMerge || hr.Approved {
		t.Fatalf("draft HumanReview = %+v", hr)
	}

	// Non-User accounts, bots, CodeRabbit, and the owner do not trigger human feedback statuses.
	ready := readyPR(headCommit)
	ready.Mergeable = "MERGEABLE"
	ready.Reviews = []Review{
		{Author: "coderabbitai", AuthorType: "Bot", State: "COMMENTED", SubmittedAt: at(12), Body: "summary"},
		{Author: "codecov", AuthorType: "Bot", State: "COMMENTED", SubmittedAt: at(13), Body: "coverage 90%"},
		{Author: "ghost", AuthorType: "Unknown", State: "COMMENTED", SubmittedAt: at(14), Body: "unknown type"},
		{Author: "helper[bot]", AuthorType: "User", State: "COMMENTED", SubmittedAt: at(15), Body: "bot suffix"},
		{Author: "jkjamies", AuthorType: "User", State: "COMMENTED", SubmittedAt: at(16), Body: "owner comment"},
		// Empty-body COMMENTED review (GitHub inline-reply wrapper) is ignored.
		{Author: "alice", AuthorType: "User", State: "COMMENTED", SubmittedAt: at(17), Body: "   "},
	}
	ready.Comments = []Comment{
		{DatabaseID: 20, Author: "codecov", AuthorType: "Bot", Body: "report", CreatedAt: at(18)},
		{DatabaseID: 21, Author: "jkjamies", AuthorType: "User", Body: "note", CreatedAt: at(19)},
	}
	hr = EvaluateHumanReview(ready, p, Decision{})
	if hr.Status != ReviewStatusWaitingForReview || hr.UnbackedThreads != 0 || !hr.LatestFeedbackAt.IsZero() {
		t.Fatalf("noise-filtered HumanReview = %+v", hr)
	}

	// Top-level human comment produces new_comment, cleared by owner reply/reaction/push (non-Agy-Sync).
	ready.Comments = append(ready.Comments, Comment{
		DatabaseID: 22, Author: "alice", AuthorType: "User", Body: "Can we rename this?", CreatedAt: at(25),
	})
	hr = EvaluateHumanReview(ready, p, Decision{})
	if hr.Status != ReviewStatusNewComment || !hr.LatestFeedbackAt.Equal(at(25)) || hr.LatestCommentID != 22 {
		t.Fatalf("top-level human comment = %+v", hr)
	}

	// Agy-Sync commit does NOT clear feedback.
	withSync := ready
	withSync.Commits = []Commit{{SHA: "sync1", Message: "sync main\n\n" + SyncTrailer + " 1", AuthoredAt: at(26), CommittedAt: at(26)}}
	if hrSync := EvaluateHumanReview(withSync, p, Decision{}); hrSync.Status != ReviewStatusNewComment {
		t.Fatalf("Agy-Sync commit cleared feedback: %+v", hrSync)
	}

	// Owner reaction with CreatedAt on top-level comment clears new_comment.
	withReaction := ready
	withReaction.Comments = slices.Clone(ready.Comments)
	withReaction.Comments[2].Reactions = []Reaction{{Content: "THUMBS_UP", User: "jkjamies", CreatedAt: at(27)}}
	if hrReact := EvaluateHumanReview(withReaction, p, Decision{}); hrReact.Status != ReviewStatusWaitingForReview {
		t.Fatalf("owner reaction did not clear feedback: %+v", hrReact)
	}

	// Owner push (CommittedAt newer than feedback, even when AuthoredAt is older due to rebase) clears new_comment.
	withPush := ready
	withPush.Commits = []Commit{{SHA: "push1", Message: "rebase fix", AuthoredAt: at(5), CommittedAt: at(28)}}
	if hrPush := EvaluateHumanReview(withPush, p, Decision{}); hrPush.Status != ReviewStatusWaitingForReview {
		t.Fatalf("owner rebased push did not clear feedback: %+v", hrPush)
	}

	// Unbacked human thread takes precedence over new_comment; owner endorsement clears it.
	ready.Threads = []Thread{{
		ID: "T-human", Path: "main.go", Line: 10,
		Comments: []Comment{{DatabaseID: 30, Author: "bob", AuthorType: "User", Body: "Check nil", CreatedAt: at(30)}},
	}}
	hr = EvaluateHumanReview(ready, p, Decision{})
	if hr.Status != ReviewStatusUnbackedThreads || hr.UnbackedThreads != 1 || !slices.Equal(hr.UnbackedThreadIDs, []string{"T-human"}) {
		t.Fatalf("unbacked thread = %+v", hr)
	}
	endorsed := ready
	endorsed.Threads = []Thread{{
		ID: "T-human", Path: "main.go", Line: 10,
		Comments: []Comment{{
			DatabaseID: 30, Author: "bob", AuthorType: "User", Body: "Check nil", CreatedAt: at(30),
			Reactions: []Reaction{{Content: "HEART", User: "jkjamies", CreatedAt: at(31)}},
		}},
	}}
	if hrEnd := EvaluateHumanReview(endorsed, p, Decision{}); hrEnd.Status != ReviewStatusWaitingForReview || hrEnd.UnbackedThreads != 0 {
		t.Fatalf("endorsed thread should not count as unbacked: %+v", hrEnd)
	}
	endorsed.Comments = append(slices.Clone(endorsed.Comments), Comment{
		DatabaseID: 23, Author: "alice", AuthorType: "User", Body: "Follow-up after endorsement", CreatedAt: at(32),
	})
	if hrAfter := EvaluateHumanReview(endorsed, p, Decision{}); hrAfter.Status != ReviewStatusNewComment || hrAfter.UnbackedThreads != 0 {
		t.Fatalf("post-endorsement comment = %+v", hrAfter)
	}
}

func TestEvaluateHumanReviewReadyToMergeAndChangesRequested(t *testing.T) {
	t.Parallel()
	p := policy
	p.ReviewBot = CodeRabbit
	p.IgnoreChecks = []string{"flaky"}

	// Approved with green counted checks (ignoring flaky and CodeRabbit) -> ready_to_merge,
	// even when an unbacked nit thread or post-approval comment also exists.
	pr := readyPR(headCommit)
	pr.Mergeable = "MERGEABLE"
	pr.Reviews = []Review{{Author: "alice", AuthorType: "User", State: "APPROVED", SubmittedAt: at(20)}}
	pr.Checks = []Check{
		{Name: "test", State: CheckDone},
		{Name: "flaky", State: CheckFailed},
		{Name: "CodeRabbit", By: CodeRabbit, State: CheckRunning},
	}
	pr.Threads = []Thread{{
		ID: "T-nit", Path: "a.go", Line: 1,
		Comments: []Comment{{DatabaseID: 50, Author: "alice", AuthorType: "User", Body: "nit", CreatedAt: at(20)}},
	}}
	pr.Comments = []Comment{{DatabaseID: 51, Author: "alice", AuthorType: "User", Body: "Approve with nit", CreatedAt: at(22)}}

	hr := EvaluateHumanReview(pr, p, Decision{})
	if hr.Status != ReviewStatusReadyToMerge || !hr.Approved || !hr.ReadyToMerge || !hr.ApprovedAt.Equal(at(20)) || hr.UnbackedThreads != 1 || !hr.LatestFeedbackAt.Equal(at(22)) {
		t.Fatalf("approved with nit HumanReview = %+v", hr)
	}

	// Empty Checks (missing Checks: Read-only permission) degrades cleanly to ready_to_merge.
	noChecks := pr
	noChecks.Checks = nil
	if hrNoChecks := EvaluateHumanReview(noChecks, p, Decision{}); hrNoChecks.Status != ReviewStatusReadyToMerge || !hrNoChecks.ReadyToMerge {
		t.Fatalf("empty checks should degrade cleanly to ready_to_merge: %+v", hrNoChecks)
	}

	// Running check, failing check, CONFLICTING, UNKNOWN, or Decision.Act blocks ready_to_merge.
	running := pr
	running.Checks = []Check{{Name: "test", State: CheckRunning}}
	if hrRun := EvaluateHumanReview(running, p, Decision{}); hrRun.ReadyToMerge || hrRun.Status != ReviewStatusUnbackedThreads {
		t.Fatalf("running check should block ready_to_merge: %+v", hrRun)
	}
	failing := pr
	failing.Checks = []Check{{Name: "test", State: CheckFailed}}
	if hrFail := EvaluateHumanReview(failing, p, Decision{}); hrFail.ReadyToMerge {
		t.Fatalf("failing check should block ready_to_merge: %+v", hrFail)
	}
	for _, m := range []string{"CONFLICTING", "UNKNOWN"} {
		badMerge := noChecks
		badMerge.Mergeable = m
		if hrMerge := EvaluateHumanReview(badMerge, p, Decision{}); hrMerge.ReadyToMerge {
			t.Fatalf("Mergeable=%s should block ready_to_merge: %+v", m, hrMerge)
		}
	}
	if hrAct := EvaluateHumanReview(noChecks, p, Decision{Act: true}); hrAct.ReadyToMerge {
		t.Fatalf("Decision.Act should block ready_to_merge: %+v", hrAct)
	}

	// CHANGES_REQUESTED beats ready_to_merge, unbacked_threads, and new_comment; later approval clears it.
	req := readyPR(headCommit)
	req.Mergeable = "MERGEABLE"
	req.Reviews = []Review{
		{Author: "alice", AuthorType: "User", State: "APPROVED", SubmittedAt: at(10)},
		{Author: "bob", AuthorType: "User", State: "CHANGES_REQUESTED", SubmittedAt: at(15), Body: "Please fix"},
	}
	req.Threads = pr.Threads
	hrReq := EvaluateHumanReview(req, p, Decision{})
	if hrReq.Status != ReviewStatusChangesRequested || hrReq.Approved || hrReq.ReadyToMerge || !hrReq.ChangesRequestedAt.Equal(at(15)) {
		t.Fatalf("CHANGES_REQUESTED HumanReview = %+v", hrReq)
	}
	req.Reviews = append(req.Reviews, Review{Author: "bob", AuthorType: "User", State: "APPROVED", SubmittedAt: at(25)})
	hrCleared := EvaluateHumanReview(req, p, Decision{})
	if hrCleared.Status != ReviewStatusReadyToMerge || !hrCleared.ReadyToMerge || !hrCleared.ChangesRequestedAt.IsZero() {
		t.Fatalf("re-approved HumanReview = %+v", hrCleared)
	}
}

func TestEvaluateHumanReviewEdgeCases(t *testing.T) {
	t.Parallel()
	p := policy
	p.ReviewBot = CodeRabbit

	// Non-OPEN PR returns a zero HumanReview.
	closed := readyPR(headCommit)
	closed.State = "CLOSED"
	closed.Reviews = []Review{{Author: "alice", AuthorType: "User", State: "APPROVED", SubmittedAt: at(10)}}
	if got := EvaluateHumanReview(closed, p, Decision{}); got.Status != "" || got.Approved || got.ReadyToMerge {
		t.Fatalf("closed PR HumanReview = %+v, want zero", got)
	}

	// Threads filter out resolved, empty, non-human, and agent-answered threads;
	// fallback thread ID uses root DatabaseID, and inner comment loop skips bots.
	threadsPR := readyPR(headCommit)
	threadsPR.Threads = []Thread{
		{ID: "T-resolved", IsResolved: true, Comments: []Comment{{DatabaseID: 1, Author: "alice", AuthorType: "User", Body: "done", CreatedAt: at(10)}}},
		{ID: "T-empty"},
		{ID: "T-bot", Comments: []Comment{{DatabaseID: 2, Author: "codecov", AuthorType: "Bot", Body: "report", CreatedAt: at(11)}}},
		{ID: "T-answered", Comments: []Comment{
			{DatabaseID: 3, Author: "alice", AuthorType: "User", Body: "fix?", CreatedAt: at(12)},
			agentSays(4, "fixed"),
		}},
		{ID: "", Comments: []Comment{
			{DatabaseID: 41, Author: "alice", AuthorType: "User", Body: "check edge", CreatedAt: at(20)},
			{DatabaseID: 42, Author: "codecov", AuthorType: "Bot", Body: "bot note", CreatedAt: at(21)},
			{DatabaseID: 43, Author: "bob", AuthorType: "User", Body: "second look", CreatedAt: at(25)},
		}},
	}
	hrThreads := EvaluateHumanReview(threadsPR, p, Decision{})
	if hrThreads.Status != ReviewStatusUnbackedThreads || hrThreads.UnbackedThreads != 1 || !slices.Equal(hrThreads.UnbackedThreadIDs, []string{"comment:41"}) {
		t.Fatalf("thread edge cases = %+v", hrThreads)
	}
	if !hrThreads.LatestFeedbackAt.Equal(at(25)) || hrThreads.LatestCommentID != 43 {
		t.Fatalf("thread edge cases feedback = %+v", hrThreads)
	}

	// Human COMMENTED review with non-empty body triggers new_comment; Decision.OwnerActivityAt
	// and non-sync commits falling back to AuthoredAt clear it.
	revPR := readyPR(headCommit)
	revPR.Reviews = []Review{
		{Author: "  ", AuthorType: "User", State: "COMMENTED", SubmittedAt: at(10), Body: "blank login"},
		{Author: "alice", AuthorType: "User", State: "COMMENTED", SubmittedAt: at(26), Body: "Overall looks close"},
	}
	hrRev := EvaluateHumanReview(revPR, p, Decision{})
	if hrRev.Status != ReviewStatusNewComment || !hrRev.LatestFeedbackAt.Equal(at(26)) {
		t.Fatalf("COMMENTED review = %+v", hrRev)
	}
	hrDec := EvaluateHumanReview(revPR, p, Decision{OwnerActivityAt: at(30)})
	if hrDec.Status != ReviewStatusWaitingForReview || !hrDec.OwnerActivityAt.Equal(at(30)) {
		t.Fatalf("Decision.OwnerActivityAt did not clear feedback: %+v", hrDec)
	}
	authoredPR := revPR
	authoredPR.Commits = []Commit{{SHA: "c1", Message: "follow-up", AuthoredAt: at(31)}}
	if hrAuth := EvaluateHumanReview(authoredPR, p, Decision{}); hrAuth.Status != ReviewStatusWaitingForReview || !hrAuth.OwnerActivityAt.Equal(at(31)) {
		t.Fatalf("commit AuthoredAt fallback did not clear feedback: %+v", hrAuth)
	}

	// Zero-timestamp human top-level comment still triggers new_comment when owner has no activity.
	zeroPR := readyPR(headCommit)
	zeroPR.Commits = nil
	zeroPR.Comments = []Comment{{DatabaseID: 60, Author: "alice", AuthorType: "User", Body: "Zero ts comment"}}
	if hrZero := EvaluateHumanReview(zeroPR, p, Decision{}); hrZero.Status != ReviewStatusNewComment || hrZero.LatestCommentID != 60 {
		t.Fatalf("zero-timestamp comment = %+v", hrZero)
	}

	// humanChangesRequested edge cases: ReviewDecision=="APPROVED" overrides stale reviews,
	// out-of-order reviews keep newer verdict, ReviewDecision=="CHANGES_REQUESTED" falls back
	// to anyReqAt or Unix(1).
	approvedDecision := readyPR(headCommit)
	approvedDecision.Mergeable = "MERGEABLE"
	approvedDecision.ReviewDecision = "APPROVED"
	approvedDecision.Reviews = []Review{{Author: "bob", AuthorType: "User", State: "CHANGES_REQUESTED", SubmittedAt: at(10)}}
	if hrApp := EvaluateHumanReview(approvedDecision, p, Decision{}); hrApp.Status != ReviewStatusReadyToMerge || !hrApp.ReadyToMerge || !hrApp.ChangesRequestedAt.IsZero() {
		t.Fatalf("ReviewDecision APPROVED override = %+v", hrApp)
	}

	outOfOrder := readyPR(headCommit)
	outOfOrder.Mergeable = "MERGEABLE"
	outOfOrder.Reviews = []Review{
		{Author: "alice", AuthorType: "User", State: "APPROVED", SubmittedAt: at(25)},
		{Author: "alice", AuthorType: "User", State: "CHANGES_REQUESTED", SubmittedAt: at(15)},
	}
	if hrOrder := EvaluateHumanReview(outOfOrder, p, Decision{}); hrOrder.Status != ReviewStatusReadyToMerge || !hrOrder.ReadyToMerge {
		t.Fatalf("out-of-order review verdict = %+v", hrOrder)
	}

	dismissedReq := readyPR(headCommit)
	dismissedReq.ReviewDecision = "CHANGES_REQUESTED"
	dismissedReq.Reviews = []Review{
		{Author: "bob", AuthorType: "User", State: "CHANGES_REQUESTED", SubmittedAt: at(14)},
		{Author: "bob", AuthorType: "User", State: "DISMISSED", SubmittedAt: at(18)},
	}
	if hrDis := EvaluateHumanReview(dismissedReq, p, Decision{}); hrDis.Status != ReviewStatusChangesRequested || !hrDis.ChangesRequestedAt.Equal(at(14)) {
		t.Fatalf("ReviewDecision CHANGES_REQUESTED anyReqAt fallback = %+v", hrDis)
	}

	bareReq := readyPR(headCommit)
	bareReq.ReviewDecision = "CHANGES_REQUESTED"
	if hrBare := EvaluateHumanReview(bareReq, p, Decision{}); hrBare.Status != ReviewStatusChangesRequested || !hrBare.ChangesRequestedAt.Equal(time.Unix(1, 0).UTC()) {
		t.Fatalf("ReviewDecision CHANGES_REQUESTED Unix(1) fallback = %+v", hrBare)
	}
}

func TestEvaluateHumanReviewBotUserApprovalAndFollowUpThreadReplies(t *testing.T) {
	t.Parallel()
	p := policy
	p.ReviewBot = CodeRabbit
	p.Reviewers = append(slices.Clone(policy.Reviewers), "review-bot-user")
	p.Teammates = []string{"alice", "bob"}

	// Configured review bots (and [bot]-suffixed logins or owner) using ordinary User accounts
	// must not establish approval evidence when ReviewDecision is empty, while valid human
	// approvals and ReviewDecision vetoes continue to apply.
	botUser := readyPR(headCommit)
	botUser.Mergeable = "MERGEABLE"
	botUser.Reviews = []Review{
		{Author: CodeRabbit, AuthorType: "User", State: "APPROVED", SubmittedAt: at(10)},
		{Author: "review-bot-user", AuthorType: "User", State: "APPROVED", SubmittedAt: at(11)},
		{Author: "helper[bot]", AuthorType: "User", State: "APPROVED", SubmittedAt: at(12)},
		{Author: "jkjamies", AuthorType: "User", State: "APPROVED", SubmittedAt: at(13)},
	}
	hrBot := EvaluateHumanReview(botUser, p, Decision{})
	if hrBot.Approved || hrBot.ReadyToMerge || hrBot.Status != ReviewStatusWaitingForReview {
		t.Fatalf("bot User approval = %+v, want unapproved waiting_for_review", hrBot)
	}
	behindBot := botUser
	behindBot.BaseRef, behindBot.BaseSHA, behindBot.MergeState = "main", "2222222", "BEHIND"
	if d := Decide(behindBot, p); d.Act {
		t.Fatalf("Gate C with bot User approval = %+v, want quiet", d)
	}

	// Valid human approval works, and ReviewDecision vetoes still override it.
	botUser.Reviews = append(botUser.Reviews, Review{Author: "alice", AuthorType: "User", State: "APPROVED", SubmittedAt: at(15)})
	hrHuman := EvaluateHumanReview(botUser, p, Decision{})
	if !hrHuman.Approved || !hrHuman.ReadyToMerge || hrHuman.Status != ReviewStatusReadyToMerge {
		t.Fatalf("human approval alongside bot User = %+v, want ready_to_merge", hrHuman)
	}
	behindHuman := botUser
	behindHuman.BaseRef, behindHuman.BaseSHA, behindHuman.MergeState = "main", "2222222", "BEHIND"
	if d := Decide(behindHuman, p); !d.Act || d.BaseSHA != "2222222" {
		t.Fatalf("Gate C with human approval alongside bot User = %+v, want base sync", d)
	}
	for _, veto := range []string{"REVIEW_REQUIRED", "CHANGES_REQUESTED"} {
		vetoed := botUser
		vetoed.ReviewDecision = veto
		hrVeto := EvaluateHumanReview(vetoed, p, Decision{})
		if hrVeto.Approved || hrVeto.ReadyToMerge {
			t.Fatalf("ReviewDecision=%s veto failed: %+v", veto, hrVeto)
		}
	}

	// Human replies after an agent reply in a previously answered thread stay excluded from
	// UnbackedThreads while remaining available for feedback tracking without a COMMENTED wrapper.
	answered := readyPR(headCommit)
	answered.Reviews = []Review{{Author: "alice", AuthorType: "User", State: "COMMENTED", SubmittedAt: at(25), Body: "   "}}
	answered.Threads = []Thread{{
		ID: "T-answered", Path: "a.go", Line: 5,
		Comments: []Comment{
			{DatabaseID: 100, Author: "alice", AuthorType: "User", Body: "check nil", CreatedAt: at(10)},
			{DatabaseID: 101, Author: "jkjamies", AuthorType: "User", Body: "done\n" + agentMark, CreatedAt: at(12), UpdatedAt: at(12)},
			{DatabaseID: 102, Author: "alice", AuthorType: "User", Body: "one more case", CreatedAt: at(25)},
		},
	}}
	hrAnswered := EvaluateHumanReview(answered, p, Decision{})
	if hrAnswered.UnbackedThreads != 0 || hrAnswered.Status != ReviewStatusNewComment {
		t.Fatalf("post-agent reply = %+v, want UnbackedThreads=0 and new_comment", hrAnswered)
	}
	if !hrAnswered.LatestFeedbackAt.Equal(at(25)) || hrAnswered.LatestCommentID != 102 {
		t.Fatalf("post-agent reply feedback = %+v, want at(25) and ID 102", hrAnswered)
	}

	// Human replies after owner endorsement stay excluded from UnbackedThreads and preserve
	// feedback timestamps and IDs for alert detection.
	endorsed := readyPR(headCommit)
	endorsed.Threads = []Thread{{
		ID: "T-endorsed", Path: "b.go", Line: 8,
		Comments: []Comment{
			{
				DatabaseID: 200, Author: "bob", AuthorType: "User", Body: "nit", CreatedAt: at(20),
				Reactions: []Reaction{{Content: "HEART", User: "jkjamies", CreatedAt: at(22)}},
			},
			{DatabaseID: 201, Author: "bob", AuthorType: "User", Body: "actually please rename", CreatedAt: at(28)},
		},
	}}
	hrEndorsed := EvaluateHumanReview(endorsed, p, Decision{})
	if hrEndorsed.UnbackedThreads != 0 || hrEndorsed.Status != ReviewStatusNewComment {
		t.Fatalf("post-endorsement reply = %+v, want UnbackedThreads=0 and new_comment", hrEndorsed)
	}
	if !hrEndorsed.LatestFeedbackAt.Equal(at(28)) || hrEndorsed.LatestCommentID != 201 {
		t.Fatalf("post-endorsement feedback = %+v, want at(28) and ID 201", hrEndorsed)
	}

	// Human replies in a CodeRabbit-started thread are also tracked without counting as unbacked.
	botThread := readyPR(headCommit)
	botThread.Threads = []Thread{{
		ID: "T-cr", Path: "c.go", Line: 12,
		Comments: []Comment{
			{DatabaseID: 300, Author: CodeRabbit, AuthorType: "Bot", Body: "minor issue", CreatedAt: at(15)},
			{DatabaseID: 301, Author: "alice", AuthorType: "User", Body: "please fix this too", CreatedAt: at(30)},
		},
	}}
	hrBotThread := EvaluateHumanReview(botThread, p, Decision{})
	if hrBotThread.UnbackedThreads != 0 || hrBotThread.Status != ReviewStatusNewComment {
		t.Fatalf("human reply on bot thread = %+v, want UnbackedThreads=0 and new_comment", hrBotThread)
	}
	if !hrBotThread.LatestFeedbackAt.Equal(at(30)) || hrBotThread.LatestCommentID != 301 {
		t.Fatalf("human reply on bot thread feedback = %+v, want at(30) and ID 301", hrBotThread)
	}
}
