package resolve

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

const marker = "<!-- agy-sdlc:handoff -->"

// agentMark tags what the agent posts, as the owner.
const agentMark = "<!-- agy-sdlc:agent -->"

var policy = Policy{AgentMarker: agentMark, Reviewers: []string{"jkjamies", "coderabbitai[bot]"}, FollowUps: []string{"jkjamies"},
	Owner: "jkjamies", MaxRounds: 3, CapLabel: "needs-human", BranchPrefix: "agy/", HandoffMarker: marker}

func at(minute int) time.Time { return time.Date(2026, 10, 13, 12, minute, 0, 0, time.UTC) }

// bots are the logins tests use for GitHub Apps' bot accounts.
var bots = map[string]bool{"coderabbitai": true, "coderabbitai[bot]": true}

func comment(id int64, author, body string) Comment {
	c := Comment{DatabaseID: id, Author: author, Body: body, CreatedAt: at(int(id))}
	if bots[author] {
		c.AuthorType = "Bot"
	}
	return c
}

// agentSays is the agent's comment: the owner's account posts it, with the
// agent's mark.
func agentSays(id int64, body string) Comment {
	return Comment{DatabaseID: id, Author: "jkjamies", AuthorType: "User", Body: body + "\n" + agentMark, CreatedAt: at(int(id)), UpdatedAt: at(int(id))}
}

func thread(comments ...Comment) Thread {
	return Thread{ID: "T", Path: "a.ts", Line: 3, Comments: comments}
}

func basePR() PR {
	// The agent opens pull requests as the owner, with its mark.
	return PR{Number: 7, State: "OPEN", Author: "jkjamies", AuthorType: "User", Body: agentMark + "\nThe change.", HeadRef: "agy/KW-1",
		Reviews: []Review{{Author: "jkjamies", State: "CHANGES_REQUESTED", SubmittedAt: at(10)}},
		Threads: []Thread{thread(comment(1, "jkjamies", "rename this"))}}
}

func round(n, minute int) Commit {
	return Commit{SHA: "s", Message: "KW-1: address review\n\nAgy-Task: KW-1\n" + RoundTrailer + " " + strconv.Itoa(n), AuthoredAt: at(minute)}
}

func syncCommit(n, minute int) Commit {
	return Commit{SHA: "m", Message: "KW-1: sync with main\n\nAgy-Task: KW-1\n" + SyncTrailer + " " + strconv.Itoa(n), AuthoredAt: at(minute)}
}

const (
	headCommit = "1111111111111111111111111111111111111111"
	baseCommit = "2222222222222222222222222222222222222222"
	nextBase   = "3333333333333333333333333333333333333333"
)

func TestConflictsSettleBeforeSyncingAndBundleFeedback(t *testing.T) {
	t.Parallel()
	pr := basePR()
	pr.Threads, pr.BaseRef, pr.HeadSHA, pr.Mergeable = nil, "main", headCommit, "CONFLICTING"
	// Without BaseSHA, Decide waits for GitHub to populate the base OID rather than handing off permanently.
	if d := Decide(pr, policy); d.Act || d.Cap || d.Reason != "waiting for main base commit before resolving conflicts" {
		t.Fatalf("Decide() without BaseSHA = %+v", d)
	}
	pr.BaseSHA = baseCommit
	// First sight waits for main to settle rather than chasing back-to-back merges.
	if d := Decide(pr, policy); d.Act || d.Cap || d.Reason != "waiting for main to settle before resolving conflicts" {
		t.Fatalf("Decide() before conflict seen = %+v", d)
	}
	settling := policy
	settling.ConflictFirstSeen, settling.ConflictBaseSeen, settling.Now = at(10), at(15), at(24)
	if d := Decide(pr, settling); d.Act || d.Cap || d.Reason != "waiting for main to settle before resolving conflicts" {
		t.Fatalf("Decide() during cooldown = %+v", d)
	}
	// Ten minutes without main moving settles the conflict as a pure sync (Round 0).
	settling.Now = at(25)
	if d := Decide(pr, settling); !d.Act || d.BaseSHA != baseCommit || d.Round != 0 || d.Seq != 1 || d.Reason != "conflicts with main at 2222222" {
		t.Fatalf("Decide() after cooldown = %+v", d)
	}
	// If main keeps advancing, the 30-minute cap from first sight still fires.
	busy := policy
	busy.ConflictFirstSeen, busy.ConflictBaseSeen, busy.Now = at(10), at(38), at(40)
	if d := Decide(pr, busy); !d.Act || d.BaseSHA != baseCommit {
		t.Fatalf("Decide() at conflict cap = %+v", d)
	}
	// Custom cooldown and cap durations override the defaults.
	custom := policy
	custom.ConflictFirstSeen, custom.ConflictBaseSeen = at(10), at(10)
	custom.ConflictCooldown, custom.ConflictCap, custom.Now = 15*time.Minute, 45*time.Minute, at(22)
	if d := Decide(pr, custom); d.Act || d.Cap {
		t.Fatalf("Decide() within custom cooldown = %+v", d)
	}
	// A conflict already synced for this (HeadSHA, BaseSHA) pair does not start a second sync.
	already := settling
	already.SyncedBase = baseCommit
	if d := Decide(pr, already); d.Act || d.Cap || d.Reason != "already synced with main at 2222222" {
		t.Fatalf("Decide() on already synced conflict = %+v", d)
	}
	// Pure upstream conflicts do not spend or block on MaxRounds, while bundled
	// review threads still enforce MaxRounds.
	pr.Commits = []Commit{round(1, 11), round(2, 12), round(3, 13)}
	if d := Decide(pr, settling); !d.Act || d.Round != 0 || d.Seq != 4 {
		t.Fatalf("Decide() pure conflict at round cap = %+v", d)
	}
	withThreads := basePR()
	withThreads.BaseRef, withThreads.HeadSHA, withThreads.BaseSHA, withThreads.Mergeable = "main", headCommit, baseCommit, "CONFLICTING"
	withThreads.Checks = []Check{{Name: "test", State: CheckFailed}}
	if d := Decide(withThreads, settling); !d.Act || d.BaseSHA != baseCommit || d.Round != 1 || len(d.Threads) != 1 || len(d.Checks) != 1 {
		t.Fatalf("Decide() conflict bundling threads and checks = %+v", d)
	}
	withThreads.Commits = pr.Commits
	if d := Decide(withThreads, settling); !d.Cap {
		t.Fatalf("Decide() conflict with threads at round cap = %+v", d)
	}
	// ForceSync and an owner /sync comment bypass the conflict settle window.
	forced := policy
	forced.ForceSync = true
	pr.Commits = nil
	if d := Decide(pr, forced); !d.Act || d.BaseSHA != baseCommit {
		t.Fatalf("Decide() with ForceSync = %+v", d)
	}
	pr.Comments = []Comment{{DatabaseID: 44, Author: "jkjamies", AuthorType: "User", Body: "\n/sync  \r\n", CreatedAt: at(12), UpdatedAt: at(12)}}
	if d := Decide(pr, policy); !d.Act || d.BaseSHA != baseCommit || d.SyncCommentID != 44 {
		t.Fatalf("Decide() with /sync comment = %+v", d)
	}
}

func TestBehindBaseSyncsOnlyAtLifecycleGates(t *testing.T) {
	t.Parallel()
	// Gate B: behind BaseRef piggybacks onto active thread or check fix rounds,
	// unless mergeability is still UNKNOWN or BaseSHA was already synced.
	fix := basePR()
	fix.BaseRef, fix.HeadSHA, fix.BaseSHA, fix.Behind, fix.Mergeable = "main", headCommit, baseCommit, true, "MERGEABLE"
	fix.Comments = []Comment{{DatabaseID: 15, Author: "jkjamies", AuthorType: "User", Body: "/sync", CreatedAt: at(15), UpdatedAt: at(15)}}
	if d := Decide(fix, policy); !d.Act || d.BaseSHA != baseCommit || d.SyncCommentID != 15 || !strings.Contains(d.Reason, "syncing main at 2222222") {
		t.Fatalf("Gate B Decide() = %+v", d)
	}
	fix.Mergeable = "UNKNOWN"
	if d := Decide(fix, policy); !d.Act || d.BaseSHA != "" || d.SyncCommentID != 0 {
		t.Fatalf("Gate B while UNKNOWN = %+v", d)
	}

	// Gate A: a behind draft runs base sync while still Draft without asking
	// CodeRabbit, then marks Ready (Step 1) once DraftSynced is set.
	draft := draftPR(reviewed)
	draft.BaseRef, draft.BaseSHA, draft.Behind, draft.Mergeable = "main", "", false, "MERGEABLE"
	draft.MergeState = "BEHIND"
	dp := draftPolicy(6)
	dp.AskReview, dp.AskMarker = true, "<!-- agy-sdlc:review-asked "+reviewed+" -->"
	dp.AskVerify, dp.VerifyMarker, dp.Risk = true, "<!-- agy-sdlc:verify-asked "+reviewed+" -->", "high"
	if d := Decide(draft, dp); d.Act || d.MarkReady || d.Ask || d.AskVerify || !strings.Contains(d.Reason, "waiting for GitHub") {
		t.Fatalf("Gate A while BaseSHA is missing = %+v; want wait instead of premature promotion", d)
	}
	draft.BaseSHA, draft.Behind, draft.MergeState, draft.Mergeable = baseCommit, true, "DRAFT", "UNKNOWN"
	if d := Decide(draft, dp); d.Act || d.MarkReady || d.Ask || d.AskVerify || !strings.Contains(d.Reason, "waiting for GitHub") {
		t.Fatalf("Gate A while Mergeable is UNKNOWN = %+v; want wait instead of premature promotion", d)
	}
	draft.Mergeable = "MERGEABLE"
	if d := Decide(draft, dp); !d.Act || !d.DraftSync || d.Unlabel || d.BaseSHA != baseCommit || d.MarkReady || d.Ask || d.AskVerify || d.Reason != "behind main at 2222222 before going ready" {
		t.Fatalf("Gate A before going ready = %+v", d)
	}
	// When the owner's review lifts CapLabel on a behind draft, Gate A sets Unlabel=true.
	labeledDraft := draft
	labeledDraft.Labels = []string{"needs-human"}
	labeledDraft.CapLabeledAt = at(4)
	labeledDraft.Reviews = []Review{{Author: "jkjamies", AuthorType: "User", State: "COMMENTED", SubmittedAt: at(5)}}
	labeledPolicy := dp
	labeledPolicy.Owner, labeledPolicy.CapLabel = "jkjamies", "needs-human"
	if d := Decide(labeledDraft, labeledPolicy); !d.Act || !d.DraftSync || !d.Unlabel || d.BaseSHA != baseCommit {
		t.Fatalf("Gate A after owner review lifts cap label = %+v; want Unlabel=true", d)
	}
	// Once DraftSynced is set, another commit on main does not hold Step 1 MarkReady back, even while Mergeable is UNKNOWN.
	syncedDraft := dp
	syncedDraft.DraftSynced = true
	draft.BaseSHA, draft.Mergeable = nextBase, "UNKNOWN"
	if d := Decide(draft, syncedDraft); !d.MarkReady || d.Act || d.Ask || d.AskVerify {
		t.Fatalf("Gate A after DraftSynced = %+v", d)
	}
	draft.Mergeable = "MERGEABLE"
	// CleanMerge on a Ready PR waits for running checks, then hands off without
	// asking CodeRabbit to re-review the unchanged feature diff.
	cleanReady := readyPR(limited)
	cleanReady.BaseRef, cleanReady.BaseSHA, cleanReady.Mergeable = "main", baseCommit, "MERGEABLE"
	cleanReady.Checks = []Check{{Name: "ci", State: CheckRunning}}
	cp := draftPolicy(5)
	cp.AskReview, cp.AskMarker, cp.CheckGrace = true, "<!-- agy-sdlc:review-asked "+limited+" -->", 30*time.Minute
	cp.AskVerify, cp.VerifyMarker, cp.Risk = true, "<!-- agy-sdlc:verify-asked "+limited+" -->", "high"
	cp.CleanMerge = true
	if d := Decide(cleanReady, cp); d.Ask || d.AskVerify || d.HandOffReview || !strings.Contains(d.Reason, "waiting for its checks") {
		t.Fatalf("CleanMerge ready with running checks = %+v", d)
	}
	cleanReady.Checks = []Check{{Name: "ci", State: CheckDone}}
	if d := Decide(cleanReady, cp); !d.HandOffReview || d.Ask || d.AskVerify || !strings.Contains(d.Note, "Synced cleanly with main") {
		t.Fatalf("CleanMerge ready with green checks = %+v", d)
	}
	// ForceSync on a behind draft syncs immediately.
	forceDraft := dp
	forceDraft.ForceSync = true
	draft.Comments = nil
	if d := Decide(draft, forceDraft); !d.Act || d.BaseSHA != nextBase {
		t.Fatalf("ForceSync on draft = %+v", d)
	}

	// Gate C: a ready-for-review PR stays quiet while unapproved, even when
	// RequiresCurrent is true, and syncs once APPROVED (or on /sync / ForceSync).
	ready := basePR()
	ready.Threads, ready.Reviews = nil, nil
	ready.BaseRef, ready.HeadSHA, ready.BaseSHA, ready.Mergeable, ready.MergeState = "main", headCommit, baseCommit, "MERGEABLE", "BEHIND"
	strict := policy
	strict.RequiresCurrent = true
	if d := Decide(ready, strict); d.Act || d.Cap {
		t.Fatalf("Gate C unapproved ready PR must stay quiet: %+v", d)
	}
	ready.ReviewDecision = "REVIEW_REQUIRED"
	ready.Reviews = []Review{{Author: "teammate", AuthorType: "User", State: "APPROVED", SubmittedAt: at(20)}}
	if d := Decide(ready, policy); d.Act {
		t.Fatalf("Gate C with REVIEW_REQUIRED must stay quiet: %+v", d)
	}
	// Without branch-protection review rules (ReviewDecision == ""), human reviews decide:
	// bot reviews, agent-reply reviews, and blank logins are ignored, and CHANGES_REQUESTED
	// or DISMISSED blocks or clears approval.
	ready.ReviewDecision = ""
	ready.Reviews = []Review{
		{Author: "coderabbitai", AuthorType: "Bot", State: "APPROVED", SubmittedAt: at(18)},
		{Author: "jkjamies", AuthorType: "User", State: "APPROVED", SubmittedAt: at(19), CommentBodies: []string{"ok\n" + agentMark}, AllComments: true},
		{Author: " ", AuthorType: "User", State: "APPROVED", SubmittedAt: at(19)},
		{Author: "alice", AuthorType: "User", State: "APPROVED", SubmittedAt: at(20)},
		{Author: "alice", AuthorType: "User", State: "COMMENTED", SubmittedAt: at(15)},
		{Author: "bob", AuthorType: "User", State: "CHANGES_REQUESTED", SubmittedAt: at(21)},
	}
	if d := Decide(ready, policy); d.Act {
		t.Fatalf("Gate C with CHANGES_REQUESTED alongside approval = %+v", d)
	}
	ready.Reviews = []Review{
		{Author: "alice", AuthorType: "User", State: "APPROVED", SubmittedAt: at(20)},
		{Author: "alice", AuthorType: "User", State: "DISMISSED", SubmittedAt: at(22)},
	}
	if d := Decide(ready, policy); d.Act {
		t.Fatalf("Gate C after DISMISSED review = %+v", d)
	}
	ready.Reviews = []Review{{Author: "alice", AuthorType: "User", State: "APPROVED", SubmittedAt: at(20)}}
	d := Decide(ready, policy)
	if !d.Act || d.BaseSHA != baseCommit || !d.ApprovedAt.Equal(at(20)) || d.Reason != "behind main at 2222222, ready to land" {
		t.Fatalf("Gate C human APPROVED = %+v", d)
	}
	// Non-strict repo stays quiet after syncing that approval, unless re-approved.
	afterApprove := policy
	afterApprove.ApprovedSyncAt = at(20)
	ready.BaseSHA = nextBase
	if d := Decide(ready, afterApprove); d.Act {
		t.Fatalf("Gate C non-strict after syncing approval = %+v", d)
	}
	// Strict repo waits for running checks, then catches up once green so it can land.
	strictAfter := afterApprove
	strictAfter.RequiresCurrent = true
	ready.Checks = []Check{{Name: "ci", State: CheckRunning}}
	if d := Decide(ready, strictAfter); d.Act {
		t.Fatalf("Gate C strict while checks run = %+v", d)
	}
	ready.Checks = []Check{{Name: "ci", State: CheckDone}}
	if d := Decide(ready, strictAfter); !d.Act || d.BaseSHA != nextBase {
		t.Fatalf("Gate C strict once checks pass = %+v", d)
	}
	// ReviewDecision == "APPROVED" with no review entries still triggers once.
	ready.Reviews, ready.ReviewDecision = nil, "APPROVED"
	if d := Decide(ready, policy); !d.Act || d.ApprovedAt.IsZero() {
		t.Fatalf("Gate C with ReviewDecision APPROVED alone = %+v", d)
	}
}

func TestSyncTrailersAndSyncComments(t *testing.T) {
	t.Parallel()
	// Pure sync commits advance Seq and lastCommit without spending MaxRounds.
	pr := basePR()
	pr.Commits = []Commit{syncCommit(1, 11), syncCommit(2, 12), round(1, 13), round(2, 14), syncCommit(3, 15)}
	d := Decide(pr, policy)
	if !d.Act || d.Round != 3 || d.Seq != 6 {
		t.Fatalf("Decide() with sync and round trailers = %+v, want Round 3 Seq 6", d)
	}
	// When earlier trailered commits scroll out of commits(last:100), Policy.RoundSeq
	// and higher trailer numbers keep Seq monotonic instead of repeating IDs.
	scrolled := basePR()
	scrolled.Commits = []Commit{{SHA: headCommit, Message: "Merge main into branch", AuthoredAt: at(16)}}
	persisted := policy
	persisted.RoundSeq = 105
	if d := Decide(scrolled, persisted); !d.Act || d.Round != 1 || d.Seq != 106 {
		t.Fatalf("Decide() with persisted RoundSeq 105 = %+v, want Round 1 Seq 106", d)
	}
	scrolled.Commits = append(scrolled.Commits, syncCommit(120, 17))
	if d := Decide(scrolled, persisted); !d.Act || d.Round != 1 || d.Seq != 121 {
		t.Fatalf("Decide() with Agy-Sync: 120 trailer = %+v, want Round 1 Seq 121", d)
	}
	// Indented, quoted, non-owner, agent-marked, edited, older-than-commit, or
	// already-seen /sync comments never trigger a sync; the newest valid owner /sync wins.
	ready := basePR()
	ready.Threads, ready.Reviews = nil, nil
	ready.Commits = []Commit{syncCommit(1, 20)}
	ready.BaseRef, ready.HeadSHA, ready.BaseSHA, ready.Behind, ready.Mergeable = "main", headCommit, baseCommit, true, "MERGEABLE"
	ready.Comments = []Comment{
		{DatabaseID: 10, Author: "jkjamies", AuthorType: "User", Body: "/sync", CreatedAt: at(18), UpdatedAt: at(18)},
		{DatabaseID: 21, Author: "jkjamies", AuthorType: "User", Body: "    /sync", CreatedAt: at(21), UpdatedAt: at(21)},
		{DatabaseID: 22, Author: "jkjamies", AuthorType: "User", Body: "> /sync", CreatedAt: at(22), UpdatedAt: at(22)},
		{DatabaseID: 23, Author: "teammate", AuthorType: "User", Body: "/sync", CreatedAt: at(23), UpdatedAt: at(23)},
		agentSays(24, "/sync"),
		{DatabaseID: 25, Author: "jkjamies", AuthorType: "User", Body: "/sync", CreatedAt: at(25), UpdatedAt: at(25)},
	}
	seen := policy
	seen.SyncCommentID = 25
	seen.OwnerCommentID = 25
	if d := Decide(ready, seen); d.Act {
		t.Fatalf("Decide() when /sync already handled = %+v", d)
	}
	ready.Comments = append(ready.Comments,
		Comment{DatabaseID: 26, Author: "jkjamies", AuthorType: "User", Body: "/SYNC", CreatedAt: at(26), UpdatedAt: at(26)},
		Comment{DatabaseID: 29, Author: "jkjamies", AuthorType: "User", Body: "/sync\n", CreatedAt: at(29), UpdatedAt: at(29)},
	)
	if d := Decide(ready, seen); !d.Act || d.BaseSHA != baseCommit || d.SyncCommentID != 29 {
		t.Fatalf("Decide() with newer /sync comments = %+v", d)
	}
	// An unhandled /sync posted while a non-sync fix round (Agy-Round:) ran
	// remains eligible even after that Agy-Round: commit lands at a later timestamp.
	ready.Commits = append(ready.Commits, round(1, 35))
	if d := Decide(ready, seen); !d.Act || d.BaseSHA != baseCommit || d.SyncCommentID != 29 {
		t.Fatalf("Decide() after non-sync Agy-Round commit = %+v; want unhandled /sync 29 preserved", d)
	}
	// A /sync posted between pure-sync task planning and commit creation
	// (comment timestamp 31 < sync commit authored timestamp 40) remains
	// eligible both when SyncCommentID > 0 and when SyncRecorded reports
	// recorded sync coverage with SyncCommentID == 0, while comments edited
	// after creation (or missing UpdatedAt/CreatedAt) are rejected.
	ready.Comments = append(ready.Comments,
		Comment{DatabaseID: 30, Author: "jkjamies", AuthorType: "User", Body: "/sync", CreatedAt: at(31), UpdatedAt: at(31)},
		Comment{DatabaseID: 31, Author: "jkjamies", AuthorType: "User", Body: "/sync", CreatedAt: at(32), UpdatedAt: at(33)},
		Comment{DatabaseID: 32, Author: "jkjamies", AuthorType: "User", Body: "/sync", CreatedAt: at(33)},
		Comment{DatabaseID: 33, Author: "jkjamies", AuthorType: "User", Body: "/sync"},
	)
	ready.Commits = append(ready.Commits, syncCommit(4, 40))
	seen29 := seen
	seen29.SyncCommentID = 29
	if d := Decide(ready, seen29); !d.Act || d.BaseSHA != baseCommit || d.SyncCommentID != 30 {
		t.Fatalf("Decide() with /sync posted during pure sync (SyncCommentID=29) = %+v; want SyncCommentID 30", d)
	}
	firstSync := policy
	firstSync.SyncRecorded = true
	firstSync.OwnerCommentID = 25
	if d := Decide(ready, firstSync); !d.Act || d.BaseSHA != baseCommit || d.SyncCommentID != 30 {
		t.Fatalf("Decide() with first /sync posted during Gate A/C pure sync (SyncRecorded=true) = %+v; want SyncCommentID 30", d)
	}
	seen30 := seen29
	seen30.SyncCommentID = 30
	if d := Decide(ready, seen30); d.Act {
		t.Fatalf("Decide() with only edited or incomplete /sync comments after 30 = %+v; want no sync", d)
	}
}

func TestActsOnTheOwnersThread(t *testing.T) {
	t.Parallel()
	d := Decide(basePR(), policy)
	if !d.Act || d.Round != 1 || d.Seq != 1 || len(d.Threads) != 1 || len(d.Threads[0].Pending) != 1 {
		t.Fatalf("Decide() = %+v", d)
	}
}

func TestWhoseThreadsCount(t *testing.T) {
	t.Parallel()
	pr := basePR()
	pr.Threads = []Thread{
		thread(comment(1, "coderabbitai", "null check")),
		thread(comment(2, "someone-else", "nit")),
		{IsResolved: true, Comments: []Comment{comment(3, "jkjamies", "done already")}},
		// A teammate's reply doesn't revive a thread the agent answered.
		thread(comment(4, "jkjamies", "rename"), agentSays(5, "Fixed in abc."), comment(6, "teammate", "+1")),
		// Someone else's thread doesn't count even if the owner joins it.
		thread(comment(7, "teammate", "hm"), comment(8, "jkjamies", "agreed")),
	}
	d := Decide(pr, policy)
	if !d.Act || len(d.Threads) != 1 || d.Threads[0].Root().Author != "coderabbitai" {
		t.Fatalf("Decide() = %+v", d)
	}
}

func TestOwnersFollowUpReopensTheThread(t *testing.T) {
	t.Parallel()
	pr := basePR()
	pr.Threads = []Thread{thread(comment(1, "jkjamies", "rename this"), agentSays(2, "Fixed in abc."))}
	if d := Decide(pr, policy); d.Act {
		t.Fatalf("Decide() = %+v; the agent has the last word", d)
	}
	pr.Threads[0].Comments = append(pr.Threads[0].Comments, comment(3, "jkjamies", "not quite: use camelCase"))
	d := Decide(pr, policy)
	if !d.Act || len(d.Threads[0].Pending) != 1 || d.Threads[0].Pending[0].Body != "not quite: use camelCase" {
		t.Fatalf("Decide() = %+v", d)
	}
	if d.Threads[0].Root().DatabaseID != 1 {
		t.Fatal("replies must go through the comment that started the thread")
	}
}

func TestBotRepliesDontReopenThreads(t *testing.T) {
	t.Parallel()
	// CodeRabbit answers "Fixed in" by default. That must not start a round,
	// or every acknowledgement would buy another one until the cap.
	pr := basePR()
	pr.Threads = []Thread{thread(comment(1, "coderabbitai", "null check"), agentSays(2, "Fixed in abc."),
		comment(3, "coderabbitai", "Thanks for the fix! The null check looks right now."))}
	if d := Decide(pr, policy); d.Act || d.Cap {
		t.Fatalf("Decide() = %+v", d)
	}
}

func TestLeavesOtherPullRequestsAlone(t *testing.T) {
	t.Parallel()
	cases := map[string]func(*PR){
		"the owner's own":   func(p *PR) { p.Body = "My own change." },
		"someone else's":    func(p *PR) { p.Author = "teammate" },
		"from a fork":       func(p *PR) { p.CrossRepo = true },
		"not an agy branch": func(p *PR) { p.HeadRef = "feature/x" },
		"closed":            func(p *PR) { p.State = "MERGED" },
		"already capped":    func(p *PR) { p.Labels, p.CapLabeledAt = []string{"Needs-Human"}, at(20) },
		"nothing to fix":    func(p *PR) { p.Threads = nil },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			pr := basePR()
			mutate(&pr)
			if d := Decide(pr, policy); d.Act || d.Cap {
				t.Fatalf("Decide() = %+v", d)
			}
		})
	}
}

func TestAdoptedPullRequest(t *testing.T) {
	t.Parallel()
	pr := basePR()
	pr.Body = "Handwritten PR description without the agent marker."
	pr.HeadRef = "feature/custom-branch"
	pr.BaseRef = "develop"
	p := policy
	p.Adopted = true
	p.AllowedBranch = "feature/custom-branch"
	if d := Decide(pr, p); !d.Act || d.Round != 1 {
		t.Fatalf("Decide() on adopted PR = %+v, want Act", d)
	}
	// A different branch than AllowedBranch is refused.
	pr.HeadRef = "feature/other"
	if d := Decide(pr, p); d.Act || d.Reason != "the pull request is not on an agent branch" {
		t.Fatalf("Decide() on wrong branch = %+v", d)
	}
	// main, master, and BaseRef are always refused even if AllowedBranch names them.
	for _, forbidden := range []string{"main", "MAIN", "master", "develop"} {
		pr.HeadRef, p.AllowedBranch = forbidden, forbidden
		if d := Decide(pr, p); d.Act || d.Reason != "the pull request is not on an agent branch" {
			t.Fatalf("Decide() on %q = %+v", forbidden, d)
		}
	}
	// Someone else's PR is refused even if Adopted is true.
	pr.HeadRef, p.AllowedBranch = "feature/custom-branch", "feature/custom-branch"
	pr.Author = "teammate"
	if d := Decide(pr, p); d.Act || d.Reason != "the pull request was not opened by the agent" {
		t.Fatalf("Decide() on teammate's PR = %+v", d)
	}
	if !HasLabel([]string{"Needs-Human"}, "needs-human") || HasLabel([]string{"bug"}, "needs-human") {
		t.Fatal("HasLabel() failed case-insensitive match")
	}
}

func TestCapAfterThreeRounds(t *testing.T) {
	t.Parallel()
	pr := basePR()
	pr.Commits = []Commit{{Message: "KW-1: publish\n\nAgy-Task: KW-1", AuthoredAt: at(5)}, round(1, 11), round(2, 12)}
	if d := Decide(pr, policy); !d.Act || d.Round != 3 || d.Seq != 3 {
		t.Fatalf("after two rounds: %+v", d)
	}
	pr.Commits = append(pr.Commits, round(3, 13))
	d := Decide(pr, policy)
	if d.Act || !d.Cap || !strings.Contains(d.Reason, "3 fix rounds") {
		t.Fatalf("after three rounds: %+v", d)
	}
}

func TestOwnersNewReviewRestartsTheCount(t *testing.T) {
	t.Parallel()
	pr := basePR()
	pr.Commits = []Commit{round(1, 11), round(2, 12), round(3, 13)}
	// CodeRabbit's review after the third round doesn't restart the count...
	pr.Reviews = append(pr.Reviews, Review{Author: "coderabbitai", State: "CHANGES_REQUESTED", SubmittedAt: at(14)})
	if d := Decide(pr, policy); !d.Cap {
		t.Fatalf("Decide() = %+v; only the owner restarts it", d)
	}
	// ...but the owner's does. The round's number over the pull request's
	// life keeps counting, so its task doesn't reuse an earlier round's.
	pr.Reviews = append(pr.Reviews, Review{Author: "jkjamies", State: "CHANGES_REQUESTED", SubmittedAt: at(15)})
	if d := Decide(pr, policy); !d.Act || d.Round != 1 || d.Seq != 4 {
		t.Fatalf("Decide() = %+v", d)
	}
}

func TestOwnersReviewAfterTheCapResumes(t *testing.T) {
	t.Parallel()
	pr := basePR()
	pr.Commits = []Commit{round(1, 11), round(2, 12), round(3, 13)}
	pr.Labels, pr.CapLabeledAt = []string{"needs-human"}, at(20)
	// CodeRabbit's new threads don't restart a capped pull request...
	pr.Threads = append(pr.Threads, thread(comment(21, "coderabbitai", "another nit")))
	pr.Reviews = append(pr.Reviews, Review{Author: "coderabbitai", State: "COMMENTED", SubmittedAt: at(21)})
	if d := Decide(pr, policy); d.Act || d.Cap {
		t.Fatalf("Decide() = %+v; the pull request waits for a person", d)
	}
	// ...but a review from the owner does, and takes the label off.
	pr.Threads = append(pr.Threads, thread(comment(22, "jkjamies", "try it this way")))
	pr.Reviews = append(pr.Reviews, Review{Author: "jkjamies", State: "COMMENTED", SubmittedAt: at(22)})
	d := Decide(pr, policy)
	if !d.Act || !d.Unlabel || d.Round != 1 {
		t.Fatalf("Decide() = %+v", d)
	}
}

func TestHandsOffOnlyOnce(t *testing.T) {
	t.Parallel()
	pr := basePR()
	pr.Commits = []Commit{round(1, 11), round(2, 12), round(3, 13)}
	if d := Decide(pr, policy); !d.Cap {
		t.Fatalf("Decide() = %+v", d)
	}
	// Someone other than the owner took the label off after the handoff.
	pr.Comments = []Comment{{Author: "jkjamies", AuthorType: "User", Body: marker + "\n" + agentMark + "\nThe agent stopped", CreatedAt: at(14)}}
	if d := Decide(pr, policy); d.Act || d.Cap || !strings.HasPrefix(d.Reason, "already handed to a person") {
		t.Fatalf("Decide() = %+v; the handoff must not be posted again", d)
	}
	// A handoff comment from anyone else doesn't count.
	pr.Comments[0].Author = "teammate"
	if d := Decide(pr, policy); !d.Cap {
		t.Fatalf("Decide() = %+v", d)
	}
}

func TestTooManyThreadsHandsOff(t *testing.T) {
	t.Parallel()
	pr := basePR()
	pr.ThreadsTruncated = true
	if d := Decide(pr, policy); !d.Cap || !strings.Contains(d.Reason, "more review threads") {
		t.Fatalf("Decide() = %+v", d)
	}
}

type fakeGraphQL struct{ data string }

func (f fakeGraphQL) GraphQL(_ context.Context, _ string, _ map[string]any, out any) error {
	return json.Unmarshal([]byte(f.data), out)
}

func TestFetch(t *testing.T) {
	t.Parallel()
	if !strings.Contains(query, "baseRef{target{oid}}") || strings.Contains(query, "baseRefOid") {
		t.Fatalf("query must read live baseRef.target.oid rather than cached baseRefOid: %s", query)
	}
	data := `{"repository":{"pullRequest":{"id":"PR_kw","isDraft":true,"number":7,"state":"OPEN","headRefName":"agy/KW-1","headRefOid":"abc",
	  "mergeable":"MERGEABLE","mergeStateStatus":"BEHIND",
	  "baseRefName":"main","baseRefOid":"stale","baseRef":{"target":{"oid":"def"}},"reviewDecision":"APPROVED","author":{"login":"jkjamies","__typename":"User"},"labels":{"nodes":[{"name":"needs-human"}]},
	  "timelineItems":{"nodes":[{"createdAt":"2026-10-13T12:05:00Z","label":{"name":"needs-human"}},
	                            {"createdAt":"2026-10-13T12:09:00Z","label":{"name":"other"}},{}]},
	  "readied":{"nodes":[{"__typename":"ReadyForReviewEvent"}]},
	  "reviews":{"nodes":[{"author":{"login":"coderabbitai","__typename":"Bot"},"state":"COMMENTED","submittedAt":"2026-10-13T12:04:00Z","commit":{"oid":"abc"},
	                       "body":"","comments":{"totalCount":2,"nodes":[{"body":"x"},{"body":"y"}]}}]},
	  "commits":{"nodes":[{"commit":{"oid":"abc","message":"m","authoredDate":"2026-10-13T12:00:00Z","committedDate":"2026-10-13T12:01:00Z"}}]},
	  "comments":{"nodes":[{"databaseId":5,"author":{"login":"coderabbitai","__typename":"Bot"},"body":"hi","createdAt":"2026-10-13T12:03:00Z","updatedAt":"2026-10-13T12:06:00Z"}]},
	  "reviewThreads":{"totalCount":1,"nodes":[{"id":"T1","isResolved":false,"path":"a.ts","line":null,"originalLine":9,
	    "first":{"nodes":[{"databaseId":1,"author":{"login":"jkjamies"},"body":"a","createdAt":"2026-10-13T12:01:00Z"}]},
	    "recent":{"nodes":[{"databaseId":1,"author":{"login":"jkjamies"},"body":"a","createdAt":"2026-10-13T12:01:00Z"},
	                       {"databaseId":2,"author":{"login":"jkjamies","__typename":"User"},"body":"b","createdAt":"2026-10-13T12:02:00Z"}]}}]}}}}`
	pr, err := Fetch(context.Background(), fakeGraphQL{data}, "o", "r", 7, "needs-human")
	if err != nil {
		t.Fatal(err)
	}
	if !pr.CapLabeledAt.Equal(at(5)) || pr.ThreadsTruncated || len(pr.Comments) != 1 || !pr.Commits[0].AuthoredAt.Equal(at(0)) || !pr.Commits[0].CommittedAt.Equal(at(1)) || pr.MergeState != "BEHIND" || pr.Mergeable != "MERGEABLE" || pr.BaseSHA != "def" || pr.ReviewDecision != "APPROVED" {
		t.Fatalf("Fetch() = %+v", pr)
	}
	// What a draft's decision reads: its ID and state, whether it was ready
	// before, what each review was of, whether a bot wrote each review and
	// comment, and when a comment was last edited.
	if pr.ID != "PR_kw" || !pr.IsDraft || !pr.WasReady || len(pr.Reviews) == 0 || len(pr.Comments) == 0 {
		t.Fatalf("Fetch() = %+v", pr)
	}
	if pr.Reviews[0].Commit != "abc" || pr.Reviews[0].AuthorType != "Bot" || pr.Comments[0].AuthorType != "Bot" || !pr.Comments[0].UpdatedAt.Equal(at(6)) {
		t.Fatalf("Fetch() = %+v", pr)
	}
	// Who opened it, and what each review said, which tells the agent's
	// replies, made as the owner, from the owner's own reviews.
	if r := pr.Reviews[0]; pr.Author != "jkjamies" || pr.AuthorType != "User" || len(r.CommentBodies) != 2 || !r.AllComments {
		t.Fatalf("Fetch() = %+v", pr)
	}
	never := strings.Replace(data, `"readied":{"nodes":[{"__typename":"ReadyForReviewEvent"}]}`, `"readied":{"nodes":[]}`, 1)
	if pr, err := Fetch(context.Background(), fakeGraphQL{never}, "o", "r", 7, "needs-human"); err != nil || pr.WasReady {
		t.Fatalf("a draft never ready must say so: %v %v", pr.WasReady, err)
	}
	if len(pr.Threads) != 1 || len(pr.Threads[0].Comments) != 2 || pr.Threads[0].Line != 9 || pr.HeadSHA != "abc" {
		t.Fatalf("Fetch() threads = %+v", pr.Threads)
	}
	truncated := strings.Replace(data, `"totalCount":1`, `"totalCount":101`, 1)
	if pr, err := Fetch(context.Background(), fakeGraphQL{truncated}, "o", "r", 7, "needs-human"); err != nil || !pr.ThreadsTruncated {
		t.Fatalf("a pull request with more threads than were read must say so: %v %v", pr.ThreadsTruncated, err)
	}
	missingBase := strings.Replace(data, `"baseRef":{"target":{"oid":"def"}}`, `"baseRef":null`, 1)
	if pr, err := Fetch(context.Background(), fakeGraphQL{missingBase}, "o", "r", 7, "needs-human"); err != nil || pr.BaseSHA != "" {
		t.Fatalf("a deleted base ref must leave BaseSHA empty rather than reading stale baseRefOid: %q %v", pr.BaseSHA, err)
	}
	if _, err := Fetch(context.Background(), fakeGraphQL{`{"repository":{"pullRequest":null}}`}, "o", "r", 8, "needs-human"); err == nil {
		t.Fatal("a missing pull request must be an error")
	}
}

// The heads one of CodeRabbit's real summaries talks about, from this
// repo's own pull request for the socket step, before its history was
// rewritten: it reviewed reviewed, and was rate-limited on limited, the
// head after it.
const (
	reviewed = "76726c56a82ff6e109eabd3da5c9aeeb92355c21"
	limited  = "8aeadfb612e89b75eb0d7d95f3a23ebcc12f28a9"
)

// draftPR is a draft with nothing to fix, at head.
func draftPR(head string) PR {
	pr := basePR()
	pr.IsDraft, pr.ID, pr.HeadSHA = true, "PR_node", head
	pr.Reviews, pr.Threads = nil, nil
	pr.Commits = []Commit{{SHA: head, Message: "KW-1: add lastmod"}}
	return pr
}

// readyPR is a ready-for-review pull request with nothing to fix, at head.
func readyPR(head string) PR {
	pr := draftPR(head)
	pr.IsDraft = false
	return pr
}

// draftPolicy holds standard review and check grace settings from minute 0, as of minute nowMin.
func draftPolicy(nowMin int) Policy {
	p := policy
	p.ReviewBot, p.HeadSeen, p.Grace, p.Settle, p.Now = CodeRabbit, at(0), 30*time.Minute, 2*time.Minute, at(nowMin)
	p.ReadyMarker = "<!-- agy-sdlc:ready -->"
	p.ReadyMarkerPrefix = "<!-- agy-sdlc:ready "
	return p
}

// readyWaitPolicy is draftPolicy configured to wait for CodeRabbit on a Ready head
// that has already been asked at minute 0.
func readyWaitPolicy(nowMin int, head string) Policy {
	p := draftPolicy(nowMin)
	p.AskReview, p.AskMarker, p.AskedAt = true, "<!-- agy-sdlc:review-asked "+head+" -->", at(0)
	p.ReadyMarker = "<!-- agy-sdlc:ready " + head + " -->"
	return p
}

// fixture is one of CodeRabbit's real summary comments, trimmed.
func fixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// byCodeRabbit is a comment from CodeRabbit's bot, made at minute 0.
func byCodeRabbit(body string, updated int) Comment {
	return Comment{DatabaseID: 99, Author: "coderabbitai", AuthorType: "Bot", Body: body, CreatedAt: at(0), UpdatedAt: at(updated)}
}

const summaryHead = "<!-- This is an auto-generated comment: summarize by coderabbit.ai -->\n"

// recentReview is a summary whose recent-review section says CodeRabbit
// reviewed up to head, with other markers before it.
func recentReview(head string, marks ...string) string {
	body := summaryHead
	for _, m := range marks {
		body += "<!-- This is an auto-generated comment: " + m + " by coderabbit.ai -->\n"
	}
	return body + "<!-- recent_review_start -->\nReviewing files that changed from the base of the PR and between " +
		"059e0a04e291ccd8917489a6fc3ef9ec6c647a0e and " + head + ".\n<!-- recent_review_end -->\n"
}

func TestAReadyPRHandsOffOnlyOnceCodeRabbitReviewedItsHead(t *testing.T) {
	t.Parallel()
	limitedSummary := fixture(t, "summary-limited.md")
	for name, c := range map[string]struct {
		head     string
		comments []Comment
		reviews  []Review
		now      int
		handOff  bool
	}{
		"nothing from CodeRabbit yet": {head: reviewed, now: 5},
		"its summary of this head":    {head: reviewed, comments: []Comment{byCodeRabbit(limitedSummary, 3)}, now: 6, handOff: true},
		// The rate-limit block names the head it would have reviewed; only
		// the recent-review section is evidence of a review.
		"rate-limited on this head": {head: limited, comments: []Comment{byCodeRabbit(limitedSummary, 3)}, now: 6},
		"its summary of the head before": {head: limited,
			comments: []Comment{byCodeRabbit(recentReview(reviewed), 3)}, now: 6},
		"a review in progress": {head: limited,
			comments: []Comment{byCodeRabbit(recentReview(reviewed, "review in progress"), 3)}, now: 6},
		"a review that failed": {head: limited,
			comments: []Comment{byCodeRabbit(recentReview(reviewed, "failure"), 3)}, now: 6},
		"a summary that names the head only outside its review section": {head: limited,
			comments: []Comment{byCodeRabbit(summaryHead+"between "+reviewed+" and "+limited+"\n"+recentReview(reviewed)[len(summaryHead):], 3)}, now: 6},
		"a summary of this head, just edited": {head: reviewed, comments: []Comment{byCodeRabbit(limitedSummary, 5)}, now: 6},
		"a paid plan's review of this head": {head: limited,
			reviews: []Review{{Author: "coderabbitai", AuthorType: "Bot", State: "COMMENTED", SubmittedAt: at(4), Commit: limited}}, now: 5, handOff: true},
		"a paid plan's review of an older commit": {head: limited,
			reviews: []Review{{Author: "coderabbitai", AuthorType: "Bot", State: "COMMENTED", SubmittedAt: at(4), Commit: reviewed}}, now: 5},
		"a review of the head by a user who isn't the bot": {head: limited,
			reviews: []Review{{Author: "coderabbitai", AuthorType: "User", State: "COMMENTED", SubmittedAt: at(4), Commit: limited}}, now: 5},
	} {
		pr := readyPR(c.head)
		pr.Comments, pr.Reviews = c.comments, c.reviews
		d := Decide(pr, readyWaitPolicy(c.now, c.head))
		if d.HandOffReview != c.handOff || d.Act || d.Cap {
			t.Errorf("%s: Decide() = %+v, want HandOffReview %v", name, d, c.handOff)
		}
		if d.HandOffReview && !strings.Contains(d.Note, "reviewed "+c.head[:7]) {
			t.Errorf("%s: the note must say which head CodeRabbit reviewed: %q", name, d.Note)
		}
	}

	// Already-reviewed Ready head (e.g. target repo left draft auto-review enabled)
	// skips posting @coderabbitai review and hands off directly once settled.
	already := readyPR(reviewed)
	already.Comments = []Comment{byCodeRabbit(limitedSummary, 3)}
	pNoAsk := readyWaitPolicy(6, reviewed)
	pNoAsk.AskedAt = time.Time{}
	if d := Decide(already, pNoAsk); !d.HandOffReview || d.Ask || d.AskVerify {
		t.Fatalf("already-reviewed Ready head: Decide() = %+v; want HandOffReview without Ask", d)
	}
}

func TestOnlyCodeRabbitsOwnSummaryCounts(t *testing.T) {
	t.Parallel()
	limitedSummary := fixture(t, "summary-limited.md")
	for name, comments := range map[string][]Comment{
		"a user's comment that copies it": {{Author: "coderabbitai", AuthorType: "User", Body: recentReview(limited), CreatedAt: at(0), UpdatedAt: at(1)}},
		"another bot's":                   {{Author: "someone-else", AuthorType: "Bot", Body: recentReview(limited), CreatedAt: at(0), UpdatedAt: at(1)}},
		"a reply that quotes the marker":  {byCodeRabbit("You asked me to say: "+recentReview(limited), 1)},
		// The summary is CodeRabbit's first comment that starts with the
		// marker: a later reply made to look like one is not it.
		"a later reply made to look like it": {byCodeRabbit(limitedSummary, 1),
			{DatabaseID: 100, Author: "coderabbitai", AuthorType: "Bot", Body: recentReview(limited), CreatedAt: at(2), UpdatedAt: at(2)}},
	} {
		pr := readyPR(limited)
		pr.Comments = comments
		if d := Decide(pr, readyWaitPolicy(10, limited)); d.HandOffReview {
			t.Errorf("%s: Decide() = %+v; only CodeRabbit's own summary counts", name, d)
		}
	}
}

func TestAReadyPRHandsOffWhenNoReviewIsComing(t *testing.T) {
	t.Parallel()
	skipped, limitedSummary := fixture(t, "summary-skipped.md"), fixture(t, "summary-limited.md")
	for name, c := range map[string]struct {
		comments []Comment
		now      int
		off      bool
		handOff  bool
		want     string
	}{
		"coderabbit_off hands off immediately":   {nil, 2, true, true, "CodeRabbit review is off"},
		"stale draft skip waits while AskReview": {[]Comment{byCodeRabbit(skipped, 1)}, 10, false, false, ""},
		"stale draft skip hands off past Grace":  {[]Comment{byCodeRabbit(skipped, 1)}, 30, false, true, "hasn't reviewed"},
		"rate-limited, within the wait":          {[]Comment{byCodeRabbit(limitedSummary, 1)}, 29, false, false, ""},
		"rate-limited, past the wait":            {[]Comment{byCodeRabbit(limitedSummary, 1)}, 30, false, true, "rate-limited"},
		"nothing, within the wait":               {nil, 29, false, false, ""},
		"nothing, past the wait":                 {nil, 30, false, true, "hasn't reviewed"},
	} {
		pr := readyPR(limited)
		pr.Comments = c.comments
		p := readyWaitPolicy(c.now, limited)
		if c.off {
			p.AskReview, p.AskedAt = false, time.Time{}
		}
		d := Decide(pr, p)
		if d.HandOffReview != c.handOff {
			t.Errorf("%s: Decide() = %+v, want HandOffReview %v", name, d, c.handOff)
			continue
		}
		if c.handOff && !strings.Contains(d.Note, c.want) {
			t.Errorf("%s: the note %q must contain %q", name, d.Note, c.want)
		}
		if !c.handOff && !strings.Contains(d.Reason, "waiting") {
			t.Errorf("%s: Decide() = %+v; it must say it is waiting", name, d)
		}
	}
}

func TestTheWaitCountsFromHeadSeenAndReadyAt(t *testing.T) {
	t.Parallel()
	pr := readyPR(limited)
	for name, c := range map[string]struct {
		seen    time.Time
		readyAt time.Time
		now     int
		handOff bool
	}{
		"seen 29 minutes ago":                      {at(0), time.Time{}, 29, false},
		"seen 30 minutes ago":                      {at(0), time.Time{}, 30, true},
		"never seen":                               {time.Time{}, time.Time{}, 59, false},
		"seen after it is now":                     {at(40), time.Time{}, 35, false},
		"ready after head seen waits from ReadyAt": {at(0), at(25), 54, false},
		"ready after head seen expires at +30m":    {at(0), at(25), 55, true},
	} {
		p := readyWaitPolicy(c.now, limited)
		p.HeadSeen, p.ReadyAt = c.seen, c.readyAt
		if d := Decide(pr, p); d.HandOffReview != c.handOff {
			t.Errorf("%s: Decide() = %+v, want HandOffReview %v", name, d, c.handOff)
		}
	}
}

func TestADraftWithCodeRabbitsThreadsGetsAFixRound(t *testing.T) {
	t.Parallel()
	pr := draftPR(reviewed)
	pr.Comments = []Comment{byCodeRabbit(fixture(t, "summary-limited.md"), 1)}
	pr.Threads = []Thread{thread(comment(1, "coderabbitai", "null check"))}
	if d := Decide(pr, draftPolicy(10)); !d.Act || d.MarkReady {
		t.Fatalf("Decide() = %+v; threads to fix come before going ready", d)
	}
}

func TestAHandedOffDraftIsNotPromotedByTheResolver(t *testing.T) {
	t.Parallel()
	// Escalate readies a draft it hands off, saying why in the handoff, so
	// the decision is a handoff alone.
	atCap := draftPR(reviewed)
	atCap.Threads = []Thread{thread(comment(1, "coderabbitai", "null check"))}
	atCap.Commits = append(atCap.Commits, round(1, 1), round(2, 2), round(3, 3))
	tooMany := draftPR(reviewed)
	tooMany.ThreadsTruncated = true
	for name, pr := range map[string]PR{"at the cap": atCap, "with too many threads": tooMany} {
		if d := Decide(pr, draftPolicy(40)); !d.Cap || d.MarkReady || d.Act {
			t.Errorf("%s: Decide() = %+v", name, d)
		}
	}
}

func TestADraftThatWasReadyStaysADraft(t *testing.T) {
	t.Parallel()
	// Made a draft again since it was ready: that is the owner's choice,
	// whatever CodeRabbit says.
	for name, comments := range map[string][]Comment{
		"reviewed":     {byCodeRabbit(fixture(t, "summary-limited.md"), 1)},
		"skipped":      {byCodeRabbit(fixture(t, "summary-skipped.md"), 1)},
		"long waiting": nil,
	} {
		pr := draftPR(reviewed)
		pr.WasReady, pr.Comments = true, comments
		p := draftPolicy(90)
		p.AskReview, p.AskVerify, p.Risk = true, true, "high"
		if d := Decide(pr, p); d.MarkReady || d.Ask || d.AskVerify {
			t.Errorf("%s: Decide() = %+v", name, d)
		}
	}
}

func TestAReadyPullRequestHandsOffAtMostOnce(t *testing.T) {
	t.Parallel()
	note := func(author, head string) Comment {
		return Comment{Author: author, AuthorType: "User", Body: "<!-- agy-sdlc:ready " + head + " -->\n" + agentMark + "\nReady for review.", CreatedAt: at(2)}
	}
	for name, c := range map[string]struct {
		comments  []Comment
		handedOff bool
		want      bool
	}{
		"no note and not recorded":              {nil, false, true},
		"recorded ReadyHandedOff":               {nil, true, false},
		"the agent's note on this head":         {[]Comment{note("jkjamies", reviewed)}, false, false},
		"the agent's note on an older head":     {[]Comment{note("jkjamies", limited)}, false, false},
		"someone else's copy of the ready note": {[]Comment{note("someone", reviewed)}, false, true},
	} {
		pr := readyPR(reviewed)
		pr.Comments = append([]Comment{byCodeRabbit(recentReview(reviewed), 1)}, c.comments...)
		p := readyWaitPolicy(10, reviewed)
		p.ReadyHandedOff = c.handedOff
		d := Decide(pr, p)
		if d.HandOffReview != c.want {
			t.Errorf("%s: Decide() = %+v, want HandOffReview %v", name, d, c.want)
		}
	}

	// Post-Step-2 Ready fix round: after ReadyHandedOff is true, a new unreviewed
	// Ready head still posts @coderabbitai review once (unless coderabbit_off),
	// without re-running Step 2 or @coderabbitai verify.
	prPost := readyPR(limited)
	pPost := draftPolicy(10)
	pPost.AskReview, pPost.AskMarker = true, "<!-- agy-sdlc:review-asked "+limited+" -->"
	pPost.AskVerify, pPost.VerifyMarker, pPost.Risk = true, "<!-- agy-sdlc:verify-asked "+limited+" -->", "high"
	pPost.ReadyHandedOff = true
	if d := Decide(prPost, pPost); !d.Ask || d.AskVerify || d.HandOffReview {
		t.Fatalf("post-handoff unreviewed Ready head: Decide() = %+v; want Ask alone", d)
	}
	pPost.AskedAt = at(10)
	if d := Decide(prPost, pPost); d.Ask || d.AskVerify || d.HandOffReview {
		t.Fatalf("post-handoff after ask: Decide() = %+v; want quiet", d)
	}
}

// askedFor is the agent's request that CodeRabbit review head, made at minute.
func askedFor(head string, minute int) Comment {
	return Comment{Author: "jkjamies", AuthorType: "User", CreatedAt: at(minute),
		Body: "@coderabbitai review\n\n<!-- agy-sdlc:review-asked " + head + " -->\n" + agentMark + "\n"}
}

func TestAReadyPRAsksCodeRabbitToReviewEachHeadOnce(t *testing.T) {
	t.Parallel()
	skipped := fixture(t, "summary-skipped.md")
	for name, c := range map[string]struct {
		comments     []Comment
		now          int
		ask, handOff bool
		note         string
	}{
		"not asked, skipped":            {comments: []Comment{byCodeRabbit(skipped, 1)}, now: 2, ask: true},
		"not asked, nothing from it":    {now: 2, ask: true},
		"asked about an older head":     {comments: []Comment{askedFor(reviewed, 2)}, now: 3, ask: true},
		"someone else's copy of an ask": {comments: []Comment{{Author: "someone", Body: askedFor(limited, 2).Body, CreatedAt: at(2)}}, now: 3, ask: true},
		"asked, the skip from before":   {comments: []Comment{byCodeRabbit(skipped, 1), askedFor(limited, 2)}, now: 20},
		"asked, nothing in 30 minutes":  {comments: []Comment{byCodeRabbit(skipped, 1), askedFor(limited, 2)}, now: 32, handOff: true, note: "within 30 minutes of being asked"},
		// Asked long after the head was first seen: the wait counts from the ask.
		"asked late": {comments: []Comment{askedFor(limited, 40)}, now: 60},
		// CodeRabbit edits its one summary in place: the skip becomes a review.
		"reviewed after being asked": {comments: []Comment{askedFor(limited, 2), byCodeRabbit(recentReview(limited), 5)},
			now: 10, handOff: true, note: "reviewed 8aeadfb"},
	} {
		pr := readyPR(limited)
		pr.Comments = c.comments
		p := draftPolicy(c.now)
		p.AskReview, p.AskMarker = true, "<!-- agy-sdlc:review-asked "+limited+" -->"
		d := Decide(pr, p)
		if d.Ask != c.ask || d.HandOffReview != c.handOff || d.Act || d.Cap {
			t.Errorf("%s: Decide() = %+v, want Ask %v, HandOffReview %v", name, d, c.ask, c.handOff)
		}
		if c.handOff && !strings.Contains(d.Note, c.note) {
			t.Errorf("%s: note %q lacks %q", name, d.Note, c.note)
		}
	}
}

// heldPolicy is draftPolicy for a draft that holds a change waiting on owner review.
func heldPolicy(nowMin int, head string) Policy {
	p := draftPolicy(nowMin)
	p.AskReview, p.AskMarker, p.Held = true, "<!-- agy-sdlc:review-asked "+head+" -->", true
	p.AskVerify, p.VerifyMarker, p.Risk = true, "<!-- agy-sdlc:verify-asked "+head+" -->", "high"
	return p
}

func TestAHeldDraftNeverAsksCodeRabbitOrMarksReady(t *testing.T) {
	t.Parallel()
	// Unlabeled held draft stays a draft with zero CodeRabbit asks.
	pr := draftPR(reviewed)
	if d := Decide(pr, heldPolicy(40, reviewed)); d.Ask || d.AskVerify || d.MarkReady || d.Act || d.Cap || !strings.Contains(d.Reason, "until the owner makes it ready") {
		t.Fatalf("unlabeled held draft: Decide() = %+v; want held with zero asks", d)
	}
	// Labeled held draft waits for a person with zero CodeRabbit asks.
	pr.Labels, pr.CapLabeledAt = []string{"needs-human"}, at(1)
	if d := Decide(pr, heldPolicy(40, reviewed)); d.Ask || d.AskVerify || d.MarkReady || d.Act || d.Reason != "the pull request is waiting for a person" {
		t.Fatalf("labeled held draft: Decide() = %+v; want waiting with zero asks", d)
	}
	// Ready PR labeled needs-human also waits with zero asks.
	ready := pr
	ready.IsDraft = false
	if d := Decide(ready, heldPolicy(40, reviewed)); d.Ask || d.AskVerify || d.HandOffReview || d.Reason != "the pull request is waiting for a person" {
		t.Fatalf("labeled ready PR: Decide() = %+v; want waiting with zero asks", d)
	}
}

func TestReadyVerifyAskRiskGatingAndNonBlockingHandOff(t *testing.T) {
	t.Parallel()
	verifyComment := func(head string, minute int) Comment {
		return Comment{
			DatabaseID: 42,
			Author:     "jkjamies",
			AuthorType: "User",
			Body:       "@coderabbitai verify\n\n<!-- agy-sdlc:verify-asked " + head + " -->\n" + agentMark + "\n",
			CreatedAt:  at(minute),
			UpdatedAt:  at(minute),
		}
	}

	// 1. Medium/high risk Ready PR with both AskReview and AskVerify fires both
	// together, and someone else's copy of VerifyMarker does not suppress it.
	for _, risk := range []string{"medium", "high"} {
		pr := readyPR(limited)
		pr.Comments = []Comment{{Author: "someone", AuthorType: "User", Body: verifyComment(limited, 2).Body, CreatedAt: at(2), UpdatedAt: at(2)}}
		p := draftPolicy(2)
		p.AskReview, p.AskMarker = true, "<!-- agy-sdlc:review-asked "+limited+" -->"
		p.AskVerify, p.VerifyMarker, p.Risk = true, "<!-- agy-sdlc:verify-asked "+limited+" -->", risk
		if d := Decide(pr, p); !d.Ask || !d.AskVerify || d.HandOffReview || d.Act {
			t.Fatalf("risk=%q Ready PR both due: Decide() = %+v; want Ask and AskVerify", risk, d)
		}
	}

	// 2. Low-risk and untriaged (empty risk, e.g. adopted) Ready PRs skip Verify
	// while still posting @coderabbitai review.
	for _, risk := range []string{"", "low"} {
		pr := readyPR(limited)
		p := draftPolicy(2)
		p.AskReview, p.AskMarker = true, "<!-- agy-sdlc:review-asked "+limited+" -->"
		p.AskVerify, p.VerifyMarker, p.Risk = true, "<!-- agy-sdlc:verify-asked "+limited+" -->", risk
		if d := Decide(pr, p); !d.Ask || d.AskVerify || d.HandOffReview {
			t.Fatalf("risk=%q Ready PR: Decide() = %+v; want Ask alone without AskVerify", risk, d)
		}
	}

	// 3. When review is already asked (e.g. mid-pass partial retry), only AskVerify fires.
	pr := readyPR(limited)
	pMid := draftPolicy(2)
	pMid.AskReview, pMid.AskMarker, pMid.AskedAt = true, "<!-- agy-sdlc:review-asked "+limited+" -->", at(2)
	pMid.AskVerify, pMid.VerifyMarker, pMid.Risk = true, "<!-- agy-sdlc:verify-asked "+limited+" -->", "medium"
	if d := Decide(pr, pMid); d.Ask || !d.AskVerify || d.HandOffReview {
		t.Fatalf("mid-pass verify retry: Decide() = %+v; want AskVerify alone", d)
	}

	// 4. When CodeRabbit already reviewed the head (e.g. draft auto-review enabled),
	// AskVerify fires once without asking review, then Step 2 hands off immediately
	// without waiting for Verify even if coderabbitai[bot] has a running check run.
	revPR := readyPR(reviewed)
	revPR.Comments = []Comment{byCodeRabbit(recentReview(reviewed), 1)}
	revPR.Checks = []Check{{Name: "CodeRabbit Verify", By: "coderabbitai", State: CheckRunning}}
	rp := draftPolicy(10)
	rp.AskReview, rp.AskMarker = true, "<!-- agy-sdlc:review-asked "+reviewed+" -->"
	rp.AskVerify, rp.VerifyMarker, rp.Risk = true, "<!-- agy-sdlc:verify-asked "+reviewed+" -->", "high"
	if d := Decide(revPR, rp); d.Ask || !d.AskVerify || d.HandOffReview {
		t.Fatalf("already-reviewed Ready PR before verify ask: Decide() = %+v; want AskVerify alone", d)
	}
	revPR.Comments = append(revPR.Comments, verifyComment(reviewed, 5))
	d := Decide(revPR, rp)
	if d.Ask || d.AskVerify || !d.HandOffReview || !d.OwnerReviewAt.IsZero() || !d.OwnerActivityAt.IsZero() {
		t.Fatalf("after verify comment on reviewed Ready PR: Decide() = %+v; want HandOffReview without owner activity", d)
	}
	// VerifyAskedAt in Policy also prevents re-asking even without the comment.
	revPR.Comments = []Comment{byCodeRabbit(recentReview(reviewed), 1)}
	rp.VerifyAskedAt = at(5)
	if d := Decide(revPR, rp); d.Ask || d.AskVerify || !d.HandOffReview {
		t.Fatalf("with persisted VerifyAskedAt: Decide() = %+v; want HandOffReview", d)
	}

	// 5. coderabbit_off (AskReview=false) + AskVerify=true on high-risk Ready PR
	// posts Verify once and immediately hands off without waiting on CodeRabbit.
	offPR := readyPR(reviewed)
	op := draftPolicy(5)
	op.AskReview = false
	op.AskVerify, op.VerifyMarker, op.Risk = true, "<!-- agy-sdlc:verify-asked "+reviewed+" -->", "high"
	if d := Decide(offPR, op); d.Ask || !d.AskVerify || d.HandOffReview {
		t.Fatalf("Ready PR (review off, verify on, high risk): Decide() = %+v; want AskVerify alone", d)
	}
	op.VerifyAskedAt = at(5)
	if d := Decide(offPR, op); d.Ask || d.AskVerify || !d.HandOffReview {
		t.Fatalf("Ready PR (review off, verify asked): Decide() = %+v; want HandOffReview", d)
	}

	// 6. First Ready head after Draft CI-fix (Agy-Round:) or Gate A sync (Agy-Sync:)
	// still triggers one-time Verify before Step 2 handoff; subsequent Ready heads
	// are suppressed by VerifyMarkerPrefix, VerifyAskedAt, or ReadyHandedOff.
	head2 := strings.Repeat("d", 40)
	prDraftFixed := readyPR(head2)
	prDraftFixed.Commits = []Commit{{SHA: head2, Message: "chore: address review\n\nAgy-Round: 1\n", AuthoredAt: at(4)}}
	p2 := draftPolicy(5)
	p2.AskReview, p2.AskMarker = true, "<!-- agy-sdlc:review-asked "+head2+" -->"
	p2.AskVerify, p2.VerifyMarker, p2.VerifyMarkerPrefix, p2.Risk = true, "<!-- agy-sdlc:verify-asked "+head2+" -->", "<!-- agy-sdlc:verify-asked ", "high"
	if d := Decide(prDraftFixed, p2); !d.Ask || !d.AskVerify {
		t.Fatalf("first Ready head after Draft CI-fix must still trigger Verify: Decide() = %+v", d)
	}
	// Spoofed third-party verify marker on an earlier head does not suppress Verify.
	prDraftFixed.Comments = []Comment{{Author: "someone", AuthorType: "User", Body: verifyComment(limited, 2).Body, CreatedAt: at(2), UpdatedAt: at(2)}}
	if d := Decide(prDraftFixed, p2); !d.Ask || !d.AskVerify {
		t.Fatalf("spoofed prior-head verify marker must not suppress AskVerify: Decide() = %+v", d)
	}
	// Prior agent verify marker across heads suppresses Verify.
	prDraftFixed.Comments = append(prDraftFixed.Comments, verifyComment(limited, 3))
	if d := Decide(prDraftFixed, p2); !d.Ask || d.AskVerify {
		t.Fatalf("prior agent verify marker across heads must suppress AskVerify: Decide() = %+v", d)
	}
}

func TestWithoutCodeRabbitAReadyPRHandsOffAtOnce(t *testing.T) {
	t.Parallel()
	p := draftPolicy(1)
	p.ReviewBot, p.AskReview, p.AskVerify, p.Risk = "", true, true, "high"
	if d := Decide(readyPR(reviewed), p); !d.HandOffReview || d.Ask || d.AskVerify || !strings.Contains(d.Note, "Nothing is left to do") {
		t.Fatalf("Decide() = %+v", d)
	}
}

func TestOnlyTheOwnersMarkedCommentsAreTheAgents(t *testing.T) {
	t.Parallel()
	// The owner's own comments, without the mark, are theirs, and nobody
	// else's copy of the mark makes them the agent.
	for name, c := range map[string]Comment{
		"the owner's own":          {DatabaseID: 2, Author: "jkjamies", AuthorType: "User", Body: "Fixed in abc.", CreatedAt: at(2)},
		"a teammate's, with mark":  {DatabaseID: 2, Author: "teammate", AuthorType: "User", Body: "Fixed in abc.\n" + agentMark, CreatedAt: at(2)},
		"a bot's, with the mark":   {DatabaseID: 2, Author: "coderabbitai", AuthorType: "Bot", Body: "Fixed in abc.\n" + agentMark, CreatedAt: at(2)},
		"a bot named as the owner": {DatabaseID: 2, Author: "jkjamies", AuthorType: "Bot", Body: "Fixed in abc.\n" + agentMark, CreatedAt: at(2)},
	} {
		pr := basePR()
		pr.Threads = []Thread{thread(comment(1, "jkjamies", "rename this"), c)}
		if d := Decide(pr, policy); !d.Act {
			t.Errorf("%s: Decide() = %+v; only the agent's reply answers a thread", name, d)
		}
	}
	unmarked := func(id int64, body string) Comment {
		return Comment{DatabaseID: id, Author: "jkjamies", AuthorType: "User", Body: body, CreatedAt: at(int(id))}
	}
	capped := basePR()
	capped.Threads = []Thread{thread(comment(1, "jkjamies", "rename this"))}
	capped.Commits = []Commit{round(1, 11), round(2, 12), round(3, 13)}
	capped.Comments = []Comment{unmarked(20, marker+" handed off")}
	if d := Decide(capped, policy); !d.Cap {
		t.Fatalf("Decide() = %+v; the owner's copy of a handoff doesn't stop one", d)
	}
	ready := readyPR(reviewed)
	ready.Comments = []Comment{byCodeRabbit(recentReview(reviewed), 1), unmarked(3, "<!-- agy-sdlc:ready "+reviewed+" -->")}
	if d := Decide(ready, readyWaitPolicy(5, reviewed)); !d.HandOffReview {
		t.Fatalf("Decide() = %+v; the owner's copy of the ready note isn't the agent's", d)
	}
}

func TestOnlyTheOwnersMarkedPullRequestIsTheAgents(t *testing.T) {
	t.Parallel()
	for name, tweak := range map[string]func(*PR){
		"the owner's own, unmarked": func(pr *PR) { pr.Body = "My own change." },
		"a teammate's, marked":      func(pr *PR) { pr.Author = "teammate" },
		"a bot's, marked":           func(pr *PR) { pr.Author, pr.AuthorType = "agy-sdlc", "Bot" },
	} {
		pr := basePR()
		tweak(&pr)
		if d := Decide(pr, policy); d.Act || d.Reason != "the pull request was not opened by the agent" {
			t.Errorf("%s: Decide() = %+v", name, d)
		}
	}
}

func TestTheAgentsRepliesArentTheOwnersReviews(t *testing.T) {
	t.Parallel()
	// GitHub files each of the agent's replies, made as the owner, as a
	// review of the owner's. Counted, they would start the round count
	// again after every round, and the cap would never come.
	reply := func(minute int) Review {
		return Review{Author: "jkjamies", AuthorType: "User", State: "COMMENTED", SubmittedAt: at(minute),
			CommentBodies: []string{"Fixed in abc.\n" + agentMark}, AllComments: true}
	}
	pr := basePR()
	pr.Commits = []Commit{round(1, 11), round(2, 12), round(3, 13)}
	pr.Reviews = append(pr.Reviews, reply(14))
	if d := Decide(pr, policy); !d.Cap {
		t.Fatalf("Decide() = %+v; three rounds since the owner's review at minute 10", d)
	}
	// A review of the owner's own counts, even beside one of the agent's
	// replies, and so does one with more comments than were read.
	for name, r := range map[string]Review{
		"the owner's comment": {Author: "jkjamies", AuthorType: "User", State: "COMMENTED", SubmittedAt: at(14),
			CommentBodies: []string{"Fixed in abc.\n" + agentMark, "and this too"}, AllComments: true},
		"more than were read": {Author: "jkjamies", AuthorType: "User", State: "COMMENTED", SubmittedAt: at(14),
			CommentBodies: []string{"Fixed in abc.\n" + agentMark}},
		"a body of the owner's": {Author: "jkjamies", AuthorType: "User", State: "COMMENTED", SubmittedAt: at(14), Body: "Better.",
			CommentBodies: []string{"Fixed in abc.\n" + agentMark}, AllComments: true},
	} {
		pr := basePR()
		pr.Commits = []Commit{round(1, 11), round(2, 12), round(3, 13)}
		pr.Reviews = append(pr.Reviews, r)
		if d := Decide(pr, policy); d.Cap || !d.Act {
			t.Errorf("%s: Decide() = %+v; the owner's review at minute 14 starts the count again", name, d)
		}
	}
}

func TestTheReviewedHeadIsReadOnlyInItsSection(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		head, body string
		now        int
		handOff    bool
	}{
		"named after the section ends": {limited, summaryHead + "<!-- recent_review_start -->\nno range here\n<!-- recent_review_end -->\n" +
			"between " + reviewed + " and " + limited + "\n", 10, false},
		"a section that never ends": {limited, summaryHead + "<!-- recent_review_start -->\nbetween " + reviewed + " and " + limited + "\n", 10, false},
		"no head, no section":       {"", summaryHead + "Walkthrough", 10, false},
		"settled to the minute":     {limited, recentReview(limited), 3, true},
	} {
		pr := readyPR(c.head)
		pr.Comments = []Comment{byCodeRabbit(c.body, 1)}
		if d := Decide(pr, readyWaitPolicy(c.now, c.head)); d.HandOffReview != c.handOff {
			t.Errorf("%s: Decide() = %+v, want HandOffReview %v", name, d, c.handOff)
		}
	}
}

func TestReviewBotFrom(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		bots []string
		want string
	}{
		{[]string{"someone[bot]", "coderabbitai[bot]"}, CodeRabbit},
		{[]string{"CodeRabbitAI"}, CodeRabbit},
		{[]string{"someone[bot]"}, ""},
		{nil, ""},
	} {
		if got := ReviewBotFrom(c.bots); got != c.want {
			t.Errorf("ReviewBotFrom(%q) = %q, want %q", c.bots, got, c.want)
		}
	}
}

// teammatePolicy is policy with a teammate, and CodeRabbit as the review bot.
func teammatePolicy() Policy {
	p := policy
	p.Teammates = []string{"intern"}
	p.ReviewBot = "coderabbitai"
	return p
}

func asUser(c Comment) Comment {
	c.AuthorType = "User"
	return c
}

func withReactions(t Thread, rs ...Reaction) Thread {
	t.Comments[0].Reactions = rs
	return t
}

func TestATeammatesCommentWaitsForTheOwnerOrCodeRabbit(t *testing.T) {
	t.Parallel()
	ask := asUser(comment(2, "intern", "use Transmission log"))
	cases := []struct {
		name string
		th   Thread
		how  string // "" when the thread starts nothing
	}{
		{"alone", thread(ask), ""},
		{"the owner's 👍", withReactions(thread(ask), Reaction{Content: "THUMBS_UP", User: "jkjamies"}), "the owner reacted 👍 to it"},
		{"the owner's ❤️", withReactions(thread(ask), Reaction{Content: "HEART", User: "JKJamies"}), "the owner reacted ❤️ to it"},
		{"the owner's 😄", withReactions(thread(ask), Reaction{Content: "LAUGH", User: "jkjamies"}), ""},
		{"someone else's 👍", withReactions(thread(ask), Reaction{Content: "THUMBS_UP", User: "intern"}), ""},
		{"the owner's reply", thread(ask, asUser(comment(3, "jkjamies", "yes, do that"))), "the owner replied in this thread"},
		{"the agent's reply", thread(ask, agentSays(3, "Fixed in abc.")), ""},
		{"CodeRabbit's reply", thread(ask, comment(3, "coderabbitai", "Agreed.")), "CodeRabbit replied in this thread"},
	}
	for _, c := range cases {
		pr := basePR()
		pr.Threads = []Thread{c.th}
		d := Decide(pr, teammatePolicy())
		switch {
		case c.how == "" && d.Act:
			t.Errorf("%s: Decide() = %+v; it must start nothing", c.name, d)
		case c.how != "" && (!d.Act || len(d.Threads) != 1 || d.Threads[0].Endorsed != c.how):
			t.Errorf("%s: Decide() = %+v", c.name, d)
		}
	}
	// Backed, the teammate's comment is something to do, with the owner's
	// reply beside it.
	pr := basePR()
	pr.Threads = []Thread{thread(ask, asUser(comment(3, "jkjamies", "yes, do that")))}
	if d := Decide(pr, teammatePolicy()); len(d.Threads) != 1 || len(d.Threads[0].Pending) != 2 {
		t.Fatalf("Decide() = %+v", d)
	}
}

func TestCodeRabbitBacksOnlyATeammatesThread(t *testing.T) {
	t.Parallel()
	// Anyone can summon CodeRabbit, so its reply counts only in a thread a
	// teammate started.
	ask := asUser(comment(2, "drive-by", "rename it"))
	pr := basePR()
	pr.Threads = []Thread{thread(ask, comment(3, "coderabbitai", "Agreed."))}
	if d := Decide(pr, teammatePolicy()); d.Act {
		t.Fatalf("Decide() = %+v", d)
	}
	// The owner can back anyone's.
	pr.Threads = []Thread{withReactions(thread(ask), Reaction{Content: "THUMBS_UP", User: "jkjamies"})}
	if d := Decide(pr, teammatePolicy()); !d.Act {
		t.Fatalf("Decide() = %+v", d)
	}
}

func TestReactionsAreReadForTheFirstComment(t *testing.T) {
	t.Parallel()
	if !strings.Contains(query, "first: comments(first:1){nodes{...c reactions(first:20){nodes{content createdAt user{login}}}}}") {
		t.Fatal("the query doesn't read the first comment's reactions")
	}
	if !strings.Contains(query, "reactions(first:20){nodes{content createdAt user{login}}}") || !strings.Contains(commentsPageQuery, "reactions(first:20){nodes{content createdAt user{login}}}") || !strings.Contains(commentsTailQuery, "reactions(first:20){nodes{content createdAt user{login}}}") {
		t.Fatal("comment queries don't read reactions with createdAt")
	}
	var c gqlComment
	raw := `{"databaseId":1,"author":{"login":"intern","__typename":"User"},"body":"x",` +
		`"reactions":{"nodes":[{"content":"THUMBS_UP","createdAt":"2026-10-13T12:08:00Z","user":{"login":"jkjamies"}}]}}`
	if err := json.Unmarshal([]byte(raw), &c); err != nil {
		t.Fatal(err)
	}
	got := c.comment().Reactions
	if len(got) != 1 || got[0].Content != "THUMBS_UP" || got[0].User != "jkjamies" || !got[0].CreatedAt.Equal(at(8)) {
		t.Fatalf("reactions = %+v", got)
	}
}

func TestOwnerActivityTracksReviewsAndUnmarkedOwnerComments(t *testing.T) {
	t.Parallel()
	pr := basePR()
	if d := Decide(pr, policy); !d.OwnerActivityAt.Equal(at(10)) {
		t.Fatalf("OwnerActivityAt = %v, want %v", d.OwnerActivityAt, at(10))
	}
	// Agent replies, bot comments, and teammate comments do not advance owner activity.
	pr.Comments = []Comment{
		agentSays(15, "fixed"),
		comment(18, "coderabbitai", "looks good"),
		{DatabaseID: 19, Author: "intern", AuthorType: "User", Body: "lgtm", CreatedAt: at(19)},
	}
	if d := Decide(pr, policy); !d.OwnerActivityAt.Equal(at(10)) {
		t.Fatalf("OwnerActivityAt after non-owner comments = %v, want %v", d.OwnerActivityAt, at(10))
	}
	// An owner reply in a review thread advances OwnerActivityAt.
	pr.Threads = []Thread{thread(comment(1, "coderabbitai", "check nil"), Comment{
		DatabaseID: 22, Author: "jkjamies", AuthorType: "User", Body: "agreed, fix this", CreatedAt: at(22),
	})}
	if d := Decide(pr, policy); !d.OwnerActivityAt.Equal(at(22)) {
		t.Fatalf("OwnerActivityAt after owner thread reply = %v, want %v", d.OwnerActivityAt, at(22))
	}
	// An unmarked owner pull request comment advances OwnerActivityAt without
	// lifting the round cap, which still requires an owner review.
	pr.Commits = []Commit{round(1, 11), round(2, 12), round(3, 13)}
	pr.Comments = append(pr.Comments, Comment{
		DatabaseID: 25, Author: "jkjamies", AuthorType: "User", Body: "checking CI", CreatedAt: at(25),
	})
	d := Decide(pr, policy)
	if !d.Cap || !d.OwnerActivityAt.Equal(at(25)) {
		t.Fatalf("Decide() = %+v; want Cap=true and OwnerActivityAt=%v", d, at(25))
	}
	// Non-agent pull requests report zero owner activity.
	other := basePR()
	other.Author = "stranger"
	if d := Decide(other, policy); !d.OwnerActivityAt.IsZero() {
		t.Fatalf("non-agent OwnerActivityAt = %v, want zero", d.OwnerActivityAt)
	}
}

func TestHeadReviewedEnforcesSettleForSummary(t *testing.T) {
	t.Parallel()
	pr := draftPR(reviewed)
	sum := byCodeRabbit(recentReview(reviewed), 1)
	pr.Comments = []Comment{sum}
	if HeadReviewed(pr, "coderabbitai", at(2), 2*time.Minute) {
		t.Fatal("HeadReviewed() = true before settle elapsed, want false")
	}
	if !HeadReviewed(pr, "coderabbitai", at(3), 2*time.Minute) {
		t.Fatal("HeadReviewed() = false after settle elapsed, want true")
	}
	prReview := draftPR(reviewed)
	prReview.Reviews = []Review{{Author: "coderabbitai", AuthorType: "Bot", State: "COMMENTED", SubmittedAt: at(1), Commit: reviewed}}
	if !HeadReviewed(prReview, "coderabbitai", at(1), 2*time.Minute) {
		t.Fatal("HeadReviewed() = false for direct commit review, want true")
	}
	if HeadReviewed(prReview, "", at(3), 2*time.Minute) {
		t.Fatal("HeadReviewed() = true for empty bot name, want false")
	}
	if HeadReviewed(draftPR(reviewed), "coderabbitai", at(3), 2*time.Minute) {
		t.Fatal("HeadReviewed() = true with no review on head, want false")
	}
}

func TestEmptyThreadUnfinishedAndWaitCases(t *testing.T) {
	t.Parallel()
	if got := (Thread{}).Root(); got.Author != "" || got.Body != "" || got.DatabaseID != 0 {
		t.Fatalf("empty Thread.Root() = %+v, want zero Comment", got)
	}
	if got := endorsement(Thread{}, policy); got != "" {
		t.Fatalf("endorsement(empty Thread) = %q, want empty", got)
	}

	conflictingSame := basePR()
	conflictingSame.Threads = nil
	conflictingSame.BaseRef = "main"
	conflictingSame.HeadSHA = headCommit
	conflictingSame.BaseSHA = headCommit
	conflictingSame.Mergeable = "CONFLICTING"
	if d := Decide(conflictingSame, policy); d.Act || d.Reason != "waiting for main base commit before resolving conflicts" {
		t.Fatalf("CONFLICTING same SHA Decide() = %+v", d)
	}

	behindDraft := draftPR(reviewed)
	behindDraft.BaseRef = "main"
	behindDraft.Behind = true
	behindDraft.BaseSHA = ""
	pWait := draftPolicy(10)
	if d := Decide(behindDraft, pWait); d.Act || d.MarkReady || d.Reason != "waiting for GitHub to check whether it merges cleanly" {
		t.Fatalf("behind draft without BaseSHA Decide() = %+v", d)
	}
	behindDraft.BaseSHA = baseCommit
	behindDraft.Mergeable = "UNKNOWN"
	if d := Decide(behindDraft, pWait); d.Act || d.MarkReady || d.Reason != "waiting for GitHub to check whether it merges cleanly" {
		t.Fatalf("behind draft with UNKNOWN mergeable Decide() = %+v", d)
	}

	if Unfinished(PR{State: "CLOSED", Labels: []string{policy.CapLabel}}, policy) {
		t.Fatal("Unfinished() = true for closed PR, want false")
	}
	if Unfinished(PR{State: "OPEN"}, policy) {
		t.Fatal("Unfinished() = true without cap label, want false")
	}
	capPR := basePR()
	capPR.Labels = []string{policy.CapLabel}
	capPR.CapLabeledAt = at(5)
	if Unfinished(capPR, policy) {
		t.Fatal("Unfinished() = true when owner reviewed after label, want false")
	}
	capPR.CapLabeledAt = at(12)
	if !Unfinished(capPR, policy) {
		t.Fatal("Unfinished() = false while handoff still pending, want true")
	}
	capPR.Comments = []Comment{agentSays(15, marker)}
	if Unfinished(capPR, policy) {
		t.Fatal("Unfinished() = true after agent handoff comment, want false")
	}

	ctx := context.Background()
	if _, err := Fetch(ctx, failingGraphQL{os.ErrInvalid}, "o", "r", 7, ""); err == nil {
		t.Fatal("Fetch() with API error = nil, want error")
	}
	if _, err := Fetch(ctx, fakeGraphQL{`{"repository":{"pullRequest":null}}`}, "o", "r", 7, ""); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("Fetch() missing PR err = %v, want not found", err)
	}
	payload := `{"repository":{"pullRequest":{"id":"PR_1","number":7,"state":"OPEN","reviews":{"nodes":[{"author":{"login":"coderabbitai","__typename":"Bot"},"state":"COMMENTED","submittedAt":"2026-10-13T12:01:00Z","commit":null,"comments":{"totalCount":1,"nodes":[{"body":"note"}]}}]},"reviewThreads":{"totalCount":1,"nodes":[{"id":"T1","path":"a.go","line":null,"originalLine":9,"first":{"nodes":[{"databaseId":1,"author":{"login":"jkjamies","__typename":"User"},"body":"fix","createdAt":"2026-10-13T12:02:00Z"}]},"recent":{"nodes":[{"databaseId":1,"author":{"login":"jkjamies","__typename":"User"},"body":"fix","createdAt":"2026-10-13T12:02:00Z"}]}}]}}}}`
	fetched, err := Fetch(ctx, fakeGraphQL{payload}, "o", "r", 7, "")
	if err != nil || len(fetched.Threads) != 1 || fetched.Threads[0].Line != 9 || len(fetched.Threads[0].Comments) != 1 || len(fetched.Reviews) != 1 || len(fetched.Reviews[0].CommentBodies) != 1 {
		t.Fatalf("Fetch() = %+v, err=%v", fetched, err)
	}
}

func TestUnfinishedHandoffCases(t *testing.T) {
	t.Parallel()
	p := Policy{Owner: "jkjamies", CapLabel: "needs-human", AgentMarker: "<!-- agy -->", HandoffMarker: "<!-- handoff -->"}
	if Unfinished(PR{State: "CLOSED", Labels: []string{"needs-human"}}, p) {
		t.Fatal("Unfinished(closed) = true, want false")
	}
	open := PR{State: "OPEN", Labels: []string{"needs-human"}, CapLabeledAt: at(2)}
	if !Unfinished(open, p) {
		t.Fatal("Unfinished(open, no handoff or review) = false, want true")
	}
	withHandoff := open
	withHandoff.Comments = []Comment{{Author: "jkjamies", AuthorType: "User", Body: "<!-- agy --><!-- handoff -->", CreatedAt: at(3)}}
	if Unfinished(withHandoff, p) {
		t.Fatal("Unfinished(with handoff) = true, want false")
	}
	withReview := open
	withReview.Reviews = []Review{{Author: "jkjamies", State: "COMMENTED", SubmittedAt: at(3)}}
	if Unfinished(withReview, p) {
		t.Fatal("Unfinished(with owner review) = true, want false")
	}
}

func TestParseBotSeverityAndCollectReviewTelemetry(t *testing.T) {
	t.Parallel()
	sevCases := []struct {
		body string
		want string
	}{
		{"_⚠️ Potential issue_ | _🔴 Critical_\n\nfix crash", "critical"},
		{"\n_🛠️ Refactor suggestion_\n_🟠 Major_ and _🟡 Minor_\n\nbody", "major"},
		{"_⚠️ Potential issue_ | _🟡 Minor_\nsecond line", "minor"},
		{"_🟡 Minor_\nCritical race condition in cache", "minor"},
		{"_🟡 Minor_: Critical race condition in cache", "minor"},
		{"🟡 Minor - Major prose mention", "minor"},
		{"**🟠 Major** summary with Critical wording", "major"},
		{"_🧹 Nitpick_\n_Critical_ phrasing in follow-up line", "nitpick"},
		{"_🧹 Nitpick_\n_🔵 Trivial_\n\nCritical only inside body", "nitpick"},
		{"Plain comment without severity\n\nMajor is only in body", "nitpick"},
		{"Unmatched *star with Critical prose", "nitpick"},
		{"", "nitpick"},
	}
	for _, tc := range sevCases {
		if got := ParseBotSeverity(tc.body); got != tc.want {
			t.Errorf("ParseBotSeverity(%q) = %q, want %q", tc.body, got, tc.want)
		}
	}

	if got := CollectReviewTelemetry(PR{}, ""); len(got.ReviewedHeads) != 0 || len(got.BotThreads) != 0 {
		t.Fatalf("CollectReviewTelemetry(empty bot) = %+v", got)
	}

	pr := PR{
		Reviews: []Review{
			{Author: "coderabbitai", AuthorType: "Bot", Commit: headCommit},
			{Author: "coderabbitai", AuthorType: "Bot", Commit: headCommit},
			{Author: "other-bot", AuthorType: "Bot", Commit: baseCommit},
		},
		Comments: []Comment{
			{DatabaseID: 99, Author: "coderabbitai", AuthorType: "Bot", Body: recentReview(nextBase), CreatedAt: at(2), UpdatedAt: at(2)},
			{DatabaseID: 99, Author: "coderabbitai", AuthorType: "Bot", Body: recentReview(baseCommit), CreatedAt: at(1), UpdatedAt: at(1)},
			{DatabaseID: 99, Author: "coderabbitai", AuthorType: "Bot", Body: recentReview(nextBase), CreatedAt: at(3), UpdatedAt: at(3)},
		},
		Threads: []Thread{
			{ID: "T_EMPTY"},
			{ID: "T_HUMAN", Comments: []Comment{comment(1, "jkjamies", "_🔴 Critical_\nhuman")}},
			{ID: "T_CRIT", Comments: []Comment{byCodeRabbit("_⚠️ Potential issue_ | _🔴 Critical_\n\nCrash.", 3)}},
			{ID: "T_CRIT", Comments: []Comment{byCodeRabbit("_🟠 Major_", 4)}},
			{ID: "T_MIN", Comments: []Comment{byCodeRabbit("_🟡 Minor_", 5)}},
		},
	}
	got := CollectReviewTelemetry(pr, "coderabbitai[bot]")
	if strings.Join(got.ReviewedHeads, ",") != headCommit+","+baseCommit {
		t.Fatalf("ReviewedHeads = %v, want [%s %s]", got.ReviewedHeads, headCommit, baseCommit)
	}
	wantThreads := []BotThread{{NodeID: "T_CRIT", Severity: "critical"}, {NodeID: "T_MIN", Severity: "minor"}}
	if len(got.BotThreads) != len(wantThreads) {
		t.Fatalf("BotThreads = %+v, want %+v", got.BotThreads, wantThreads)
	}
	if got.BotThreads[0] != wantThreads[0] || got.BotThreads[1] != wantThreads[1] {
		t.Fatalf("BotThreads = %+v, want %+v", got.BotThreads, wantThreads)
	}
}

func TestTopLevelOwnerCommentsStartRoundLiftNeedsHumanAndDeduplicate(t *testing.T) {
	t.Parallel()
	commentMark := func(id int64) string { return "<!-- agy-sdlc:comment-" + strconv.FormatInt(id, 10) + " -->" }
	p := heldPolicy(40, reviewed)
	p.CommentMarker = commentMark

	// Held draft labeled needs-human after 3 rounds: an unedited top-level owner
	// comment lifts needs-human, resets the round counter, and starts a fix round,
	// while edited, non-owner, agent-marked, /sync, and @coderabbitai comments do not.
	pr := draftPR(reviewed)
	pr.Labels, pr.CapLabeledAt = []string{"needs-human"}, at(15)
	pr.Commits = []Commit{round(1, 11), round(2, 12), round(3, 13)}
	pr.Comments = []Comment{
		askedFor(reviewed, 2),
		{DatabaseID: 20, Author: "teammate", AuthorType: "User", Body: "please change AGENTS.md", CreatedAt: at(20), UpdatedAt: at(20)},
		{DatabaseID: 21, Author: "jkjamies", AuthorType: "User", Body: "edited later", CreatedAt: at(21), UpdatedAt: at(22)},
		{DatabaseID: 22, Author: "jkjamies", AuthorType: "User", Body: "@coderabbitai review", CreatedAt: at(22), UpdatedAt: at(22)},
		{DatabaseID: 23, Author: "jkjamies", AuthorType: "User", Body: "   ", CreatedAt: at(23), UpdatedAt: at(23)},
		agentSays(24, "handoff note"),
	}
	if d := Decide(pr, p); d.Act || d.Unlabel || d.Reason != "the pull request is waiting for a person" {
		t.Fatalf("Decide() with only ignored comments = %+v; want waiting for a person", d)
	}

	pr.Comments = append(pr.Comments, Comment{
		DatabaseID: 25, Author: "jkjamies", AuthorType: "User",
		Body: "Please also mention mv and rm in AGENTS.md.", CreatedAt: at(25), UpdatedAt: at(25),
	})
	d := Decide(pr, p)
	if !d.Act || !d.Unlabel || d.Round != 1 || d.Seq != 4 || len(d.Comments) != 1 || d.Comments[0].DatabaseID != 25 || d.Reason != "1 unanswered PR comment" {
		t.Fatalf("Decide() after owner PR comment = %+v", d)
	}

	// Marker on an agent reply suppresses re-running even when OwnerCommentID == 0.
	withReply := pr
	withReply.Labels = nil
	withReply.Comments = append(append([]Comment{}, pr.Comments...), agentSays(26, commentMark(25)+"\nFixed in abc."))
	if d2 := Decide(withReply, p); d2.Act || d2.MarkReady {
		t.Fatalf("Decide() after marker reply on held draft = %+v; want held draft waiting", d2)
	}

	// Watermark OwnerCommentID >= 25 also suppresses re-running.
	watermarked := p
	watermarked.OwnerCommentID = 25
	prUnlabeled := pr
	prUnlabeled.Labels = nil
	if d3 := Decide(prUnlabeled, watermarked); d3.Act || d3.MarkReady {
		t.Fatalf("Decide() with OwnerCommentID=25 = %+v; want held draft waiting", d3)
	}

	// Without CommentMarker wired, commentAnswered falls back cleanly to false.
	noMarker := p
	noMarker.CommentMarker = nil
	if dNoMark := Decide(withReply, noMarker); !dNoMark.Act || len(dNoMark.Comments) != 1 {
		t.Fatalf("Decide() with nil CommentMarker = %+v; want comment still pending", dNoMark)
	}

	// Two-part roundDetail (threads + 1 comment, no failing checks).
	twoPart := basePR()
	twoPart.Comments = []Comment{{
		DatabaseID: 29, Author: "jkjamies", AuthorType: "User",
		Body: "one comment", CreatedAt: at(29), UpdatedAt: at(29),
	}}
	if dTwo := Decide(twoPart, watermarked); !dTwo.Act || dTwo.Reason != "1 unanswered threads and 1 unanswered PR comment" {
		t.Fatalf("Decide() two-part = %+v", dTwo)
	}

	// Bundling threads + checks + multiple owner comments formats roundDetail and caps at 10 comments.
	bundled := basePR()
	bundled.Checks = []Check{{Name: "ci", State: CheckFailed}}
	for i := 30; i < 42; i++ {
		bundled.Comments = append(bundled.Comments, Comment{
			DatabaseID: int64(i), Author: "jkjamies", AuthorType: "User",
			Body: "comment " + strconv.Itoa(i), CreatedAt: at(i), UpdatedAt: at(i),
		})
	}
	db := Decide(bundled, watermarked)
	if !db.Act || len(db.Comments) != 10 || db.Reason != "1 unanswered threads, 10 unanswered PR comments, and failing checks: ci" {
		t.Fatalf("Decide() bundled = %+v", db)
	}

	// Marker injected in reply body after AgentMarker never marks another comment answered.
	forgedReply := pr
	forgedReply.Labels = nil
	forgedReply.Comments = append(append([]Comment{}, pr.Comments...), Comment{
		DatabaseID: 26, Author: "jkjamies", AuthorType: "User",
		Body:      agentMark + "\n" + commentMark(25),
		CreatedAt: at(26), UpdatedAt: at(26),
	})
	if dForged := Decide(forgedReply, p); !dForged.Act || len(dForged.Comments) != 1 {
		t.Fatalf("Decide() accepted marker after AgentMarker = %+v", dForged)
	}
	headerReply := pr
	headerReply.Labels = nil
	headerReply.Comments = append(append([]Comment{}, pr.Comments...), Comment{
		DatabaseID: 26, Author: "jkjamies", AuthorType: "User",
		Body:      commentMark(25) + "\n" + agentMark + "\nFixed.",
		CreatedAt: at(26), UpdatedAt: at(26),
	})
	if !CommentsAnswered(headerReply, p, []int64{25}) || CommentsAnswered(headerReply, p, nil) || CommentsAnswered(headerReply, p, []int64{99}) {
		t.Fatal("CommentsAnswered mismatch")
	}

	// Edited agent reply comments (Edited=true or UpdatedAt != CreatedAt) cannot satisfy CommentMarker.
	for name, reply := range map[string]Comment{
		"Edited flag": {
			DatabaseID: 26, Author: "jkjamies", AuthorType: "User",
			Body:      commentMark(25) + "\n" + agentMark + "\nFixed.",
			CreatedAt: at(26), UpdatedAt: at(26), Edited: true,
		},
		"UpdatedAt mismatch": {
			DatabaseID: 26, Author: "jkjamies", AuthorType: "User",
			Body:      commentMark(25) + "\n" + agentMark + "\nFixed.",
			CreatedAt: at(26), UpdatedAt: at(27),
		},
	} {
		editedAgentReply := pr
		editedAgentReply.Labels = nil
		editedAgentReply.Comments = append(append([]Comment{}, pr.Comments...), reply)
		if CommentsAnswered(editedAgentReply, p, []int64{25}) {
			t.Fatalf("%s: CommentsAnswered accepted edited agent reply", name)
		}
		if dEdited := Decide(editedAgentReply, p); !dEdited.Act || len(dEdited.Comments) != 1 || dEdited.Comments[0].DatabaseID != 25 {
			t.Fatalf("%s: Decide() accepted edited agent reply = %+v", name, dEdited)
		}
	}

	// Policy.AnsweredCommentIDs suppresses out-of-order answered comments without advancing OwnerCommentID.
	outOfOrderPolicy := p
	outOfOrderPolicy.AnsweredCommentIDs = []int64{25}
	prOutOfOrder := pr
	prOutOfOrder.Labels = nil
	if dOOO := Decide(prOutOfOrder, outOfOrderPolicy); dOOO.Act || dOOO.MarkReady {
		t.Fatalf("Decide() with AnsweredCommentIDs=[25] = %+v; want held draft waiting", dOOO)
	}

	// Same-second edit (Edited: true) and tab-separated @coderabbitai command are ignored.
	editedAndBotCmd := draftPR(reviewed)
	editedAndBotCmd.Labels, editedAndBotCmd.CapLabeledAt = []string{"needs-human"}, at(15)
	editedAndBotCmd.Comments = []Comment{
		askedFor(reviewed, 2),
		{DatabaseID: 70, Author: "jkjamies", AuthorType: "User", Body: "same-second edit", CreatedAt: at(20), UpdatedAt: at(20), Edited: true},
		{DatabaseID: 71, Author: "jkjamies", AuthorType: "User", Body: "@coderabbitai\treview", CreatedAt: at(21), UpdatedAt: at(21)},
	}
	if dIgnored := Decide(editedAndBotCmd, p); dIgnored.Act || dIgnored.Unlabel {
		t.Fatalf("Decide() with Edited/tab-bot comments = %+v; want waiting", dIgnored)
	}

	// CommentsTruncated hands off, Policy.OwnerReviewAt preserves baseline, and Cap includes unanswered comments.
	truncPR := basePR()
	truncPR.CommentsTruncated = true
	if dTrunc := Decide(truncPR, p); !dTrunc.Cap || !strings.Contains(dTrunc.Reason, "more comments than the resolver reads") {
		t.Fatalf("Decide(CommentsTruncated) = %+v", dTrunc)
	}
	cappedPR := basePR()
	cappedPR.Threads = nil
	cappedPR.Reviews = []Review{{Author: "jkjamies", State: "CHANGES_REQUESTED", SubmittedAt: at(5)}}
	cappedPR.Commits = []Commit{round(1, 11), round(2, 12), round(3, 13)}
	cappedPR.Comments = []Comment{{DatabaseID: 80, Author: "jkjamies", AuthorType: "User", Body: "please fix", CreatedAt: at(5), UpdatedAt: at(5)}}
	if dCap := Decide(cappedPR, p); !dCap.Cap || len(dCap.Comments) != 1 || dCap.Comments[0].DatabaseID != 80 {
		t.Fatalf("Decide(Cap with comment) = %+v", dCap)
	}
	withBaseline := p
	withBaseline.OwnerReviewAt = at(20)
	if dBase := Decide(cappedPR, withBaseline); !dBase.Act || dBase.Round != 1 {
		t.Fatalf("Decide(OwnerReviewAt=20) = %+v; want round reset to 1", dBase)
	}
	// A cached OwnerReviewAt baseline cannot lift needs-human after the comment was edited.
	heldLabeled := basePR()
	heldLabeled.Labels = append(heldLabeled.Labels, "needs-human")
	heldLabeled.CapLabeledAt = at(10)
	heldLabeled.Comments = []Comment{{DatabaseID: 81, Author: "jkjamies", AuthorType: "User", Body: "edited later", CreatedAt: at(15), UpdatedAt: at(16), Edited: true}}
	if dHeld := Decide(heldLabeled, withBaseline); dHeld.Act || !strings.Contains(dHeld.Reason, "waiting for a person") {
		t.Fatalf("Decide(needs-human + edited comment + cached OwnerReviewAt) = %+v; want waiting for a person", dHeld)
	}
	emptyMarkPolicy := p
	emptyMarkPolicy.CommentMarker = func(int64) string { return "" }
	if commentAnswered(headerReply, emptyMarkPolicy, 25) || hasHeaderMarker("no agent mark", agentMark, commentMark(25)) {
		t.Fatal("expected empty marker and missing agentMarker to return false")
	}
	ts := at(10)
	if got := (gqlComment{DatabaseID: 91, Body: "x", CreatedAt: ts, UpdatedAt: ts, LastEditedAt: &ts}).comment(); !got.Edited || got.AuthorType != "Unknown" {
		t.Fatalf("gqlComment.comment() = %+v, want Edited=true and AuthorType=Unknown", got)
	}

	// 64-bit fullDatabaseId (> 2^31-1) decodes without 32-bit Int overflow, Fetch paginates comments,
	// and Decide recovers from CommentsTruncated when Policy.OwnerCommentID covers CommentsTailFromID.
	const bigID int64 = 3_000_000_005
	pagedAPI := &pagedCommentsGQL{
		firstPayload:  `{"repository":{"pullRequest":{"id":"PR_big","number":7,"state":"OPEN","headRefName":"agy/KW-1","headRefOid":"h1","baseRefName":"main","author":{"login":"jkjamies","__typename":"User"},"comments":{"totalCount":2,"pageInfo":{"hasNextPage":true,"endCursor":"c1"},"nodes":[{"fullDatabaseId":"3000000001","author":{"login":"jkjamies","__typename":"User"},"body":"page 1","createdAt":"2026-10-13T12:01:00Z","updatedAt":"2026-10-13T12:01:00Z"}]}}}}`,
		secondPayload: `{"repository":{"pullRequest":{"comments":{"totalCount":2,"pageInfo":{"hasNextPage":false,"endCursor":""},"nodes":[{"fullDatabaseId":"` + strconv.FormatInt(bigID, 10) + `","author":{"login":"jkjamies","__typename":"User"},"body":"page 2","createdAt":"2026-10-13T12:02:00Z","updatedAt":"2026-10-13T12:02:00Z"}]}}}}`,
	}
	fetchedBig, err := Fetch(context.Background(), pagedAPI, "o", "r", 7, "needs-human")
	if err != nil || fetchedBig.CommentsTruncated || len(fetchedBig.Comments) != 2 || fetchedBig.Comments[1].DatabaseID != bigID {
		t.Fatalf("Fetch(paginated 64-bit fullDatabaseId) = %+v, %v", fetchedBig, err)
	}
	watermarkPR := basePR()
	watermarkPR.Threads = nil
	watermarkPR.CommentsTruncated = true
	watermarkPR.CommentsTailFromID = 5000
	watermarkPR.Comments = []Comment{
		{DatabaseID: 5000, Author: "coderabbitai", AuthorType: "Bot", Body: "old", CreatedAt: at(1), UpdatedAt: at(1)},
		{DatabaseID: 5005, Author: "jkjamies", AuthorType: "User", Body: "please update docs", CreatedAt: at(20), UpdatedAt: at(20)},
	}
	uncoveredPol := p
	uncoveredPol.OwnerCommentID = 4999
	if dUncov := Decide(watermarkPR, uncoveredPol); !dUncov.Cap {
		t.Fatalf("Decide(CommentsTruncated uncovered watermark) = %+v; want Cap handoff", dUncov)
	}
	coveredPol := p
	coveredPol.OwnerCommentID = 5000
	if dCov := Decide(watermarkPR, coveredPol); !dCov.Act || dCov.Cap || len(dCov.Comments) != 1 || dCov.Comments[0].DatabaseID != 5005 {
		t.Fatalf("Decide(CommentsTruncated covered watermark) = %+v; want Act on 5005", dCov)
	}

	// Exhausting maxCommentPages runs commentsTailQuery, deduplicates overlapping IDs, and populates CommentsTailFromID.
	tailAPI := &pagedCommentsGQL{
		firstPayload:  `{"repository":{"pullRequest":{"id":"PR_tail","number":8,"state":"OPEN","headRefName":"agy/KW-1","headRefOid":"h1","baseRefName":"main","author":{"login":"jkjamies","__typename":"User"},"comments":{"totalCount":2500,"pageInfo":{"hasNextPage":true,"endCursor":"c1"},"nodes":[{"fullDatabaseId":"100","author":{"login":"jkjamies","__typename":"User"},"body":"first","createdAt":"2026-10-13T12:01:00Z","updatedAt":"2026-10-13T12:01:00Z"}]}}}}`,
		secondPayload: `{"repository":{"pullRequest":{"comments":{"totalCount":2600,"pageInfo":{"hasNextPage":true,"endCursor":"cN"},"nodes":[{"fullDatabaseId":"100","author":{"login":"jkjamies","__typename":"User"},"body":"dup","createdAt":"2026-10-13T12:01:00Z","updatedAt":"2026-10-13T12:02:00Z","lastEditedAt":"2026-10-13T12:02:00Z"}]}}}}`,
		tailPayload:   `{"repository":{"pullRequest":{"comments":{"totalCount":2600,"nodes":[{"fullDatabaseId":"9000","author":{"login":"jkjamies","__typename":"User"},"body":"tail","createdAt":"2026-10-13T12:30:00Z","updatedAt":"2026-10-13T12:30:00Z"}]}}}}`,
	}
	fetchedTail, err := Fetch(context.Background(), tailAPI, "o", "r", 8, "needs-human")
	if err != nil || !fetchedTail.CommentsTruncated || fetchedTail.CommentsTailFromID != 9000 || len(fetchedTail.Comments) != 2 || !fetchedTail.Comments[0].Edited {
		t.Fatalf("Fetch(tail window) = %+v, %v", fetchedTail, err)
	}
	if _, err := Fetch(context.Background(), &pagedCommentsGQL{firstPayload: tailAPI.firstPayload, pageErr: errors.New("boom")}, "o", "r", 8, ""); err == nil {
		t.Fatal("expected commentsPageQuery error")
	}
	if _, err := Fetch(context.Background(), &pagedCommentsGQL{firstPayload: tailAPI.firstPayload, secondPayload: tailAPI.secondPayload, tailErr: errors.New("boom")}, "o", "r", 8, ""); err == nil {
		t.Fatal("expected commentsTailQuery error")
	}
	if gotNilPR, err := Fetch(context.Background(), &pagedCommentsGQL{firstPayload: tailAPI.firstPayload, secondPayload: `{"repository":{"pullRequest":null}}`, tailPayload: `{"repository":{"pullRequest":null}}`}, "o", "r", 8, ""); err != nil || !gotNilPR.CommentsTruncated {
		t.Fatalf("Fetch(nil PullRequest on page 2) = %+v, %v", gotNilPR, err)
	}
	manyFirst := make([]gqlComment, maxComments)
	for i := range manyFirst {
		manyFirst[i] = gqlComment{DatabaseID: int64(200 + i)}
	}
	if _, trunc, tailID, err := fetchAllComments(context.Background(), pagedAPI, "o", "r", 8, gqlComments{TotalCount: maxComments + 5, Nodes: manyFirst}); err != nil || !trunc || tailID != 0 {
		t.Fatalf("fetchAllComments(incomplete unpaged truncation) = trunc:%v tailID:%d err:%v", trunc, tailID, err)
	}
	tsQ := time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC)
	polQ := Policy{Owner: "jkjamies", AgentMarker: "<!-- agy-sdlc:agent -->"}
	if ownerConversationComment(Comment{DatabaseID: 1, Author: "jkjamies", AuthorType: "User", Body: "> /sync\n", CreatedAt: tsQ, UpdatedAt: tsQ}, polQ) {
		t.Fatal("standalone quoted /sync must not be treated as a conversation comment")
	}
	if !ownerConversationComment(Comment{DatabaseID: 2, Author: "jkjamies", AuthorType: "User", Body: "> /sync\nplease also update docs", CreatedAt: tsQ, UpdatedAt: tsQ}, polQ) {
		t.Fatal("quoted /sync with additional feedback must remain a conversation comment")
	}
	htmlHeavy := strings.Repeat("&", 30000)
	var heavyPR PR
	for i := 1; i <= 5; i++ {
		heavyPR.Comments = append(heavyPR.Comments, Comment{DatabaseID: int64(i), Author: "jkjamies", AuthorType: "User", Body: htmlHeavy, CreatedAt: tsQ, UpdatedAt: tsQ})
	}
	if got := pendingOwnerComments(heavyPR, polQ); len(got) != 1 {
		t.Fatalf("pendingOwnerComments(HTML-escaped JSON heavy) selected %d comments, want 1", len(got))
	}
}

func TestConsolidatedMultiMarkerCommentIsRecognizedByAllScanners(t *testing.T) {
	t.Parallel()
	checkMark := func(name string) string { return "<!-- agy-sdlc:check-" + name + " -->" }
	commentMark := func(id int64) string { return "<!-- agy-sdlc:comment-" + strconv.FormatInt(id, 10) + " -->" }
	p := policy
	p.CheckMarker = checkMark
	p.CommentMarker = commentMark

	consolidatedBody := strings.Join([]string{
		marker,
		checkMark("ci"),
		checkMark("lint"),
		commentMark(501),
		commentMark(502),
		agentMark,
		"🤖 **agy-sdlc agent:** consolidated handoff body",
		commentMark(999), // injected after AgentMarker must not count as a header marker
	}, "\n")

	ts := at(20)
	pr := basePR()
	pr.Threads = nil
	pr.Labels = []string{p.CapLabel}
	pr.CapLabeledAt = at(15)
	pr.Checks = []Check{
		{Name: "ci", State: CheckFailed},
		{Name: "lint", State: CheckFailed},
	}
	pr.Comments = []Comment{
		{DatabaseID: 501, Author: "jkjamies", AuthorType: "User", Body: "fix ci", CreatedAt: at(11), UpdatedAt: at(11)},
		{DatabaseID: 502, Author: "jkjamies", AuthorType: "User", Body: "fix lint", CreatedAt: at(12), UpdatedAt: at(12)},
		{DatabaseID: 503, Author: "jkjamies", AuthorType: "User", Body: consolidatedBody, CreatedAt: ts, UpdatedAt: ts},
	}

	if _, ok := postedAt(pr, p, checkMark("ci"), false); !ok {
		t.Fatal("postedAt did not recognize checkMark(ci) in consolidated comment")
	}
	if _, ok := postedAt(pr, p, checkMark("lint"), false); !ok {
		t.Fatal("postedAt did not recognize checkMark(lint) in consolidated comment")
	}
	if !CommentsAnswered(pr, p, []int64{501, 502}) {
		t.Fatal("CommentsAnswered did not recognize both comment markers in consolidated comment")
	}
	if CommentsAnswered(pr, p, []int64{999}) {
		t.Fatal("CommentsAnswered matched comment marker placed after AgentMarker")
	}
	if Unfinished(pr, p) {
		t.Fatal("Unfinished returned true despite HandoffMarker in consolidated comment")
	}
	if got := lastHandoff(pr, p); !got.Equal(ts) {
		t.Fatalf("lastHandoff() = %v, want %v", got, ts)
	}
	// With the cap label removed, neither checks nor comments from the consolidated comment re-trigger a round.
	pr.Labels = nil
	if d := Decide(pr, p); d.Act {
		t.Fatalf("Decide() after consolidated comment = %+v; want no re-trigger", d)
	}
}

func TestPostedAtRejectsBodySpoofAndEditedComments(t *testing.T) {
	t.Parallel()
	readyMark := "<!-- agy-sdlc:ready " + headCommit + " -->"
	verifyMark := "<!-- agy-sdlc:verify-asked " + headCommit + " -->"
	p := draftPolicy(10)
	p.ReadyMarkerPrefix = "<!-- agy-sdlc:ready "
	p.VerifyMarkerPrefix = "<!-- agy-sdlc:verify-asked "

	// Spoofed markers embedded AFTER AgentMarker (e.g., inside untrusted text in Handoff) must not match.
	prSpoof := readyPR(reviewed)
	prSpoof.Comments = []Comment{{
		Author:     "jkjamies",
		AuthorType: "User",
		Body:       marker + "\n" + agentMark + "\nQuoted untrusted text:\n" + readyMark + "\n" + verifyMark + "\n",
		CreatedAt:  at(5),
		UpdatedAt:  at(5),
	}}
	if readyHandedOff(prSpoof, p) {
		t.Fatal("readyHandedOff matched spoofed marker placed after AgentMarker")
	}
	if _, ok := whenVerifyAsked(prSpoof, p); ok {
		t.Fatal("whenVerifyAsked matched spoofed marker placed after AgentMarker")
	}

	// Edited agent comments must not suppress Step 2 or Verify.
	prEdited := readyPR(reviewed)
	prEdited.Comments = []Comment{{
		Author:     "jkjamies",
		AuthorType: "User",
		Body:       readyMark + "\n" + verifyMark + "\n" + agentMark + "\n",
		CreatedAt:  at(5),
		UpdatedAt:  at(6),
		Edited:     true,
	}}
	if readyHandedOff(prEdited, p) {
		t.Fatal("readyHandedOff matched edited comment")
	}
	if _, ok := whenVerifyAsked(prEdited, p); ok {
		t.Fatal("whenVerifyAsked matched edited comment")
	}

	// Valid unedited header markers before AgentMarker still match.
	prValid := readyPR(reviewed)
	prValid.Comments = []Comment{
		{Author: "jkjamies", AuthorType: "User", Body: readyMark + "\n" + agentMark + "\nReady.\n", CreatedAt: at(5), UpdatedAt: at(5)},
		{Author: "jkjamies", AuthorType: "User", Body: "@coderabbitai verify\n\n" + verifyMark + "\n" + agentMark + "\n", CreatedAt: at(6), UpdatedAt: at(6)},
	}
	if !readyHandedOff(prValid, p) {
		t.Fatal("readyHandedOff did not match valid unedited header marker")
	}
	if _, ok := whenVerifyAsked(prValid, p); !ok {
		t.Fatal("whenVerifyAsked did not match valid unedited header marker")
	}
	if hasHeaderMarkerPrefix("no agent marker", agentMark, p.ReadyMarkerPrefix) {
		t.Fatal("hasHeaderMarkerPrefix matched body without AgentMarker")
	}
	pExact := p
	pExact.ReadyMarkerPrefix = ""
	pExact.ReadyMarker = readyMark
	if !readyHandedOff(prValid, pExact) {
		t.Fatal("readyHandedOff exact ReadyMarker fallback did not match")
	}
}

func TestReadyUnlabelsAfterBareOwnerReviewOnHeldPR(t *testing.T) {
	t.Parallel()
	pr := readyPR(reviewed)
	pr.Labels = []string{policy.CapLabel}
	pr.CapLabeledAt = at(5)
	pr.Reviews = append(pr.Reviews, Review{Author: "jkjamies", AuthorType: "User", State: "COMMENTED", SubmittedAt: at(8), Body: "looks good"})
	p := draftPolicy(10)
	p.AskReview = false

	d := Decide(pr, p)
	if !d.HandOffReview || !d.Unlabel {
		t.Fatalf("Decide(held Ready PR after bare owner review) = %+v; want HandOffReview=true Unlabel=true", d)
	}

	p.ReadyHandedOff = true
	dIdle := Decide(pr, p)
	if !dIdle.Unlabel || dIdle.HandOffReview || dIdle.Act {
		t.Fatalf("Decide(already handed-off PR after bare owner review) = %+v; want Unlabel=true only", dIdle)
	}
}

func TestBotSeverityFloorAndQuestionProbes(t *testing.T) {
	t.Parallel()
	// Parenthetical nitpick badges now parse as rank 1 (nitpick) while prose stays untagged (0).
	if got := botSeverityRank("_🧹 Nitpick (assertive)_\nRename var"); got != 1 {
		t.Fatalf("botSeverityRank(Nitpick assertive) = %d, want 1", got)
	}
	if got := botSeverityRank("_🔵 Trivial (chill)_\nStyle tweak"); got != 1 {
		t.Fatalf("botSeverityRank(Trivial chill) = %d, want 1", got)
	}
	if got := botSeverityRank("Plain comment without badge\nCritical is only in body"); got != 0 {
		t.Fatalf("botSeverityRank(plain) = %d, want 0", got)
	}
	if got := botSeverityRank("<!-- fingerprinting:meta -->\n\n_⚠️ Potential issue_ | _🔴 Critical_\n\nQuestion: Auth bypass?"); got != 4 {
		t.Fatalf("botSeverityRank(HTML comment + critical) = %d, want 4", got)
	}
	if got := botSeverityRank("<!-- fingerprinting:meta -->\n\n_🧹 Nitpick (assertive)_\n\nRename"); got != 1 {
		t.Fatalf("botSeverityRank(HTML comment + nitpick) = %d, want 1", got)
	}
	if got := ParseBotSeverity("<!-- meta -->\n\n_🟠 Major_\n\nBug"); got != "major" {
		t.Fatalf("ParseBotSeverity(HTML comment + major) = %q, want major", got)
	}
	if got := minSeverityRank("critical"); got != 4 {
		t.Fatalf("minSeverityRank(critical) = %d, want 4", got)
	}
	if got := minSeverityRank("MAJOR"); got != 3 {
		t.Fatalf("minSeverityRank(MAJOR) = %d, want 3", got)
	}
	if got := minSeverityRank("minor"); got != 2 {
		t.Fatalf("minSeverityRank(minor) = %d, want 2", got)
	}
	if got := minSeverityRank(""); got != 0 {
		t.Fatalf("minSeverityRank(empty) = %d, want 0", got)
	}

	// isBotQuestion covers plain, formatted, HTML-comment-prefixed, and badge-header questions,
	// while protecting critical findings and actionable bugs that mention Question: later.
	qCases := []struct {
		body string
		want bool
	}{
		{"Question: Does this cache expire?", true},
		{"<!-- coderabbit-meta -->\n\n_🟡 Minor_\n_🔎 Verification_\n\n**Question:** Should foo be nil?", true},
		{"### Question: confirm fallback", true},
		{"_⚠️ Potential issue_ | _🔴 Critical_\n\nQuestion: Auth bypass?", false},
		{"<!-- fingerprinting:meta -->\n\n_⚠️ Potential issue_ | _🔴 Critical_\n\nQuestion: Auth bypass?", false},
		{"Fix the nil pointer dereference.\n\nQuestion: Also check callers?", false},
		{"_🟡 Minor_\n_🛠️ Refactor suggestion_\n\nRename var.", false},
		{"<!-- only comment -->\n", false},
	}
	for _, tc := range qCases {
		if got := isBotQuestion(tc.body, botSeverityRank(tc.body)); got != tc.want {
			t.Errorf("isBotQuestion(%q) = %v, want %v", tc.body, got, tc.want)
		}
	}

	// With MinBotSeverity="major", nitpick, minor, and non-critical Question threads are skipped;
	// major, critical, untagged bot threads, and human threads remain active.
	p := policy
	p.MinBotSeverity = "major"
	pr := basePR()
	pr.Threads = []Thread{
		{ID: "T_NIT", Path: "a.go", Line: 1, Comments: []Comment{comment(1, "coderabbitai", "_🧹 Nitpick (assertive)_\nRename var")}},
		{ID: "T_MIN", Path: "a.go", Line: 2, Comments: []Comment{comment(2, "coderabbitai", "_🟡 Minor_\nSmall cleanup")}},
		{ID: "T_Q", Path: "a.go", Line: 3, Comments: []Comment{comment(3, "coderabbitai", "_🟠 Major_\n\nQuestion: Is this intentional?")}},
		{ID: "T_Q_CRIT", Path: "a.go", Line: 4, Comments: []Comment{comment(4, "coderabbitai", "_🔴 Critical_\n\nQuestion: Auth check missing?")}},
		{ID: "T_Q_CRIT_HTML", Path: "a.go", Line: 11, Comments: []Comment{comment(12, "coderabbitai", "<!-- fingerprinting:meta -->\n\n_⚠️ Potential issue_ | _🔴 Critical_\n\nQuestion: Auth bypass?")}},
		{ID: "T_NIT_HTML", Path: "a.go", Line: 12, Comments: []Comment{comment(13, "coderabbitai", "<!-- fingerprinting:meta -->\n\n_🧹 Nitpick (assertive)_\n\nRename")}},
		{ID: "T_MAJ", Path: "a.go", Line: 5, Comments: []Comment{comment(5, "coderabbitai", "_🟠 Major_\nFix race")}},
		{ID: "T_UNTAGGED", Path: "a.go", Line: 6, Comments: []Comment{comment(6, "coderabbitai", "Possible nil dereference")}},
		{ID: "T_OWNER", Path: "a.go", Line: 7, Comments: []Comment{{DatabaseID: 7, Author: "jkjamies", AuthorType: "User", Body: "_🧹 Nitpick_\nQuestion: Please rename this", CreatedAt: at(7), UpdatedAt: at(7)}}},
		{ID: "T_ENDORSED_REACT", Path: "a.go", Line: 8, Comments: []Comment{{DatabaseID: 8, Author: "coderabbitai", AuthorType: "Bot", Body: "_🧹 Nitpick_\nRename helper", CreatedAt: at(8), Reactions: []Reaction{{Content: "THUMBS_UP", User: "jkjamies", CreatedAt: at(9)}}}}},
		{ID: "T_ENDORSED_REPLY", Path: "a.go", Line: 9, Comments: []Comment{
			comment(9, "coderabbitai", "Question: Should we log this?"),
			{DatabaseID: 10, Author: "jkjamies", AuthorType: "User", Body: "Yes, please log it.", CreatedAt: at(10), UpdatedAt: at(10)},
		}},
		{ID: "T_OTHER_REACT", Path: "a.go", Line: 10, Comments: []Comment{{DatabaseID: 11, Author: "coderabbitai", AuthorType: "Bot", Body: "_🟡 Minor_\nOther user liked", CreatedAt: at(11), Reactions: []Reaction{{Content: "HEART", User: "teammate", CreatedAt: at(12)}}}}},
	}
	d := Decide(pr, p)
	if !d.Act {
		t.Fatalf("Decide() = %+v, want Act=true", d)
	}
	var gotIDs []string
	for _, th := range d.Threads {
		gotIDs = append(gotIDs, th.ID)
	}
	wantIDs := "T_Q_CRIT,T_Q_CRIT_HTML,T_MAJ,T_UNTAGGED,T_OWNER,T_ENDORSED_REACT,T_ENDORSED_REPLY"
	if strings.Join(gotIDs, ",") != wantIDs {
		t.Fatalf("Decide(MinBotSeverity=major) threads = %v, want %s", gotIDs, wantIDs)
	}

	// Only skipped threads leaves the PR idle.
	idle := basePR()
	idle.Threads = []Thread{pr.Threads[0], pr.Threads[1], pr.Threads[2]}
	if dIdle := Decide(idle, p); dIdle.Act {
		t.Fatalf("Decide(only below-floor/Question threads) = %+v, want idle", dIdle)
	}

	// Empty floor keeps nitpick/minor threads while still skipping non-critical Question probes.
	pNoFloor := policy
	dNoFloor := Decide(idle, pNoFloor)
	if !dNoFloor.Act || len(dNoFloor.Threads) != 2 || dNoFloor.Threads[0].ID != "T_NIT" || dNoFloor.Threads[1].ID != "T_MIN" {
		t.Fatalf("Decide(empty floor) = %+v, want T_NIT and T_MIN", dNoFloor)
	}

	// An agent reply closes an owner-endorsed below-floor bot thread without reopening on bot reply.
	closed := basePR()
	closed.Threads = []Thread{{ID: "T_ENDORSED_CLOSED", Comments: []Comment{
		comment(1, "coderabbitai", "_🧹 Nitpick_\nRename helper"),
		{DatabaseID: 2, Author: "jkjamies", AuthorType: "User", Body: "good catch", CreatedAt: at(2), UpdatedAt: at(2)},
		agentSays(3, "Renamed helper."),
		comment(4, "coderabbitai", "Thanks!"),
	}}}
	if dClosed := Decide(closed, p); dClosed.Act {
		t.Fatalf("Decide(answered endorsed nitpick) = %+v, want idle", dClosed)
	}
}

func TestCasualOwnerRemarksAreIgnored(t *testing.T) {
	t.Parallel()
	ignored := []string{
		"LGTM",
		"lgtm!",
		"Looks good to me.",
		"thanks! 🚀",
		"👍",
		"LGTM 👍",
		"+1",
		"ship it",
		"approved!",
		"👍 ❤️",
		"ok",
		"Nice!",
	}
	for _, body := range ignored {
		c := Comment{DatabaseID: 30, Author: "jkjamies", AuthorType: "User", Body: body, CreatedAt: at(30), UpdatedAt: at(30)}
		if ownerConversationComment(c, policy) {
			t.Errorf("ownerConversationComment(%q) = true, want false", body)
		}
	}
	actionable := []string{
		"LGTM, please rename foo",
		"LGTM?",
		"LGTM\nplease also update docs",
		"👎",
		"fix this 👍",
		"...",
		"Please add a test for the empty case.",
	}
	for _, body := range actionable {
		c := Comment{DatabaseID: 31, Author: "jkjamies", AuthorType: "User", Body: body, CreatedAt: at(31), UpdatedAt: at(31)}
		if !ownerConversationComment(c, policy) {
			t.Errorf("ownerConversationComment(%q) = false, want true", body)
		}
	}

	// Casual owner remarks neither lift needs-human nor start a fix round.
	pr := draftPR(reviewed)
	pr.Labels, pr.CapLabeledAt = []string{"needs-human"}, at(15)
	pr.Commits = []Commit{round(1, 11), round(2, 12), round(3, 13)}
	pr.Comments = []Comment{
		askedFor(reviewed, 2),
		{DatabaseID: 25, Author: "jkjamies", AuthorType: "User", Body: "LGTM 👍", CreatedAt: at(25), UpdatedAt: at(25)},
	}
	p := heldPolicy(40, reviewed)
	if d := Decide(pr, p); d.Act || d.Unlabel || d.Reason != "the pull request is waiting for a person" {
		t.Fatalf("Decide(casual owner remark on capped PR) = %+v; want waiting for a person", d)
	}
}

type pagedCommentsGQL struct {
	calls         int
	firstPayload  string
	secondPayload string
	tailPayload   string
	pageErr       error
	tailErr       error
}

func (g *pagedCommentsGQL) GraphQL(_ context.Context, q string, _ map[string]any, out any) error {
	g.calls++
	if q == commentsTailQuery {
		if g.tailErr != nil {
			return g.tailErr
		}
		return json.Unmarshal([]byte(g.tailPayload), out)
	}
	raw := g.firstPayload
	if g.calls > 1 {
		if g.pageErr != nil {
			return g.pageErr
		}
		raw = g.secondPayload
	}
	return json.Unmarshal([]byte(raw), out)
}
