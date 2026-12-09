// Package resolve decides when review feedback on an agent's pull request
// starts another fix round. It acts only on open pull requests the agent
// opened, in the owner's name, from its own branches. A thread counts when
// the owner or CodeRabbit started it, it is unresolved, and the agent hasn't
// answered it yet, or the owner replied after the agent did. Comments from
// anyone else are ignored, and so are bots' replies to the agent, so an
// acknowledgement can't start a round. After MaxRounds fix rounds the pull
// request is labeled for a person and nothing more runs on it, until a new
// review from the owner: that starts the count again and takes the label
// off.
package resolve

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// RoundTrailer marks the commits of fix rounds, so rounds are counted from
// the pull request itself rather than from stored state.
const RoundTrailer = "Agy-Round:"

// SyncTrailer marks pure base-sync commits that merge BaseRef without review
// threads or failing checks, so Seq advances without spending MaxRounds.
const SyncTrailer = "Agy-Sync:"

const (
	defaultConflictCooldown = 10 * time.Minute
	defaultConflictCap      = 30 * time.Minute
)

// PR is the state of a pull request, as fetched from GitHub.
type PR struct {
	ID      string // the GraphQL node ID, which marking it ready needs
	IsDraft bool
	// WasReady says the pull request has been ready for review before: it
	// was marked ready, or made a draft again. A draft now is someone's
	// choice, which the resolver leaves alone.
	WasReady bool
	Number   int
	URL      string
	Title    string
	Body     string
	State    string
	Author   string
	// AuthorType is "Bot" or "User", as GitHub reports it.
	AuthorType string
	HeadRef    string
	HeadSHA    string
	BaseRef    string
	BaseSHA    string
	// Behind says HeadSHA lacks commits on BaseRef, as read from the commit
	// comparison when BaseSHA has advanced.
	Behind         bool
	ReviewDecision string
	CrossRepo      bool
	// Mergeable is whether it merges into its base: MERGEABLE, CONFLICTING,
	// or UNKNOWN while GitHub works it out. MergeState is GitHub's
	// mergeStateStatus, BEHIND where the repository requires a branch to be
	// current with its base before it merges and this one isn't. GitHub
	// says DRAFT of a draft instead.
	Mergeable  string
	MergeState string
	Labels     []string
	// CapLabeledAt is when the cap label was last added, if ever.
	CapLabeledAt time.Time
	Reviews      []Review
	Commits      []Commit
	Threads      []Thread
	// ThreadsTruncated means the pull request has more review threads than
	// Fetch reads, so some could be missing.
	ThreadsTruncated bool
	// Comments are the comments on the pull request itself, CommentsTruncated
	// reports when the pull request has more comments than Fetch reads, and
	// CommentsTailFromID records the earliest DatabaseID in the trailing window
	// when truncated so an OwnerCommentID watermark at or after it can proceed.
	Comments           []Comment
	CommentsTruncated  bool
	CommentsTailFromID int64
	// Checks are the head's checks, which FetchChecks reads apart: none
	// where they weren't read.
	Checks []Check
}

// Review is one submitted review.
type Review struct {
	Author      string
	AuthorType  string // "Bot" or "User", as GitHub reports it
	State       string
	SubmittedAt time.Time
	Commit      string // the commit reviewed
	// Body and CommentBodies are what the review said. GitHub files every
	// reply in a thread as a review of its own, so these tell the agent's
	// replies, which it posts as the owner, from the owner's own reviews.
	// AllComments says CommentBodies holds every one.
	Body          string
	CommentBodies []string
	AllComments   bool
}

// Commit is one commit on the pull request. AuthoredAt survives a rebase,
// unlike the commit date, so "Update branch" doesn't make old rounds new.
type Commit struct {
	SHA        string
	Message    string
	AuthoredAt time.Time
}

// Thread is one review thread. Comments are oldest first: the comment that
// started the thread, then the most recent ones.
type Thread struct {
	ID         string
	IsResolved bool
	Path       string
	Line       int
	Comments   []Comment
	// Pending is filled in by Decide: what the reviewers asked since the
	// agent last answered.
	Pending []Comment
	// Endorsed is filled in by Decide for a thread someone other than the
	// owner or a review bot started: how it came to count.
	Endorsed string
}

// Root is the comment that started the thread, which replies go through.
func (t Thread) Root() Comment {
	if len(t.Comments) == 0 {
		return Comment{}
	}
	return t.Comments[0]
}

// Comment is a review comment, or a comment on the pull request itself.
type Comment struct {
	DatabaseID int64
	Author     string
	AuthorType string // "Bot" or "User", as GitHub reports it
	Body       string
	CreatedAt  time.Time
	UpdatedAt  time.Time
	Edited     bool // GitHub reported lastEditedAt != nil
	// Reactions are read for the comment that starts a thread alone.
	Reactions []Reaction
}

// Reaction is someone's reaction to a comment, such as THUMBS_UP or HEART.
type Reaction struct {
	Content string
	User    string
}

// Policy says whose feedback counts and when to stop.
type Policy struct {
	// AgentMarker tags everything the agent posts. The agent acts as the
	// owner, so only the owner's posts with it are the agent's.
	AgentMarker string
	Reviewers   []string // whose threads count: the owner and CodeRabbit
	// Teammates are the repo config's reviewers. A thread one of them starts
	// counts once the owner backs it, or the review bot answers it.
	Teammates []string
	// FollowUps are whose replies reopen a thread the agent answered: people,
	// not bots, since a bot acknowledging a fix would otherwise start a round.
	FollowUps    []string
	Owner        string // whose new review restarts the round count
	MaxRounds    int
	CapLabel     string // added when the cap is hit, such as "needs-human"
	BranchPrefix string // such as "agy/"
	// Adopted says the owner handed this pull request to the framework, so
	// it need not carry AgentMarker in its body and may sit on AllowedBranch.
	Adopted bool
	// AllowedBranch is the head branch of an adopted pull request.
	AllowedBranch string
	// HandoffMarker tags the agent's handoff comments, so one isn't posted
	// twice.
	HandoffMarker string
	// ReadyMarker tags the agent's note saying why this head was handed off
	// to reviewers, and ReadyMarkerPrefix matches any prior ready-handoff
	// note across heads so reviewer handoff runs at most once per pull
	// request.
	ReadyMarker       string
	ReadyMarkerPrefix string
	// AskReview says the agent asks the review bot to review each unreviewed
	// head of a ready pull request. AskMarker tags that request for this head,
	// so it is made once, and AskedAt is when the publisher recorded making it,
	// by its own clock, which holds even once the comment is no longer among
	// the recent ones.
	AskReview bool
	AskMarker string
	AskedAt   time.Time
	// AskVerify says the agent asks the review bot to verify a ready pull
	// request once per pull request when Risk is "medium" or "high" and
	// reviewer handoff has not yet completed. VerifyMarker tags that request
	// for this head, VerifyMarkerPrefix matches any prior agent verify-asked
	// comment across heads, and VerifyAskedAt is when the publisher recorded
	// making it, so follow-up fix rounds never automatically re-trigger verify.
	AskVerify          bool
	VerifyMarker       string
	VerifyMarkerPrefix string
	VerifyAskedAt      time.Time
	// Risk is the ticket's normalized triage risk ("low", "medium", "high",
	// or "" for untriaged or adopted pull requests), used to gate
	// @coderabbitai verify to medium/high risk ready pull requests.
	Risk string
	// Held says the pull request holds a change waiting on owner review (such
	// as an unreviewed change, bypassed CLI findings, or modified review-held
	// paths). Then it stays a draft until the owner makes it ready, without
	// asking CodeRabbit while it is a draft.
	Held bool
	// ReviewBot is the code reviewer a ready pull request waits for:
	// CodeRabbit, when it is among the review bots (see ReviewBotFrom).
	// Without one, a ready pull request hands off to reviewers as soon as
	// checks settle and nothing is left to fix.
	ReviewBot string
	// IgnoreChecks are checks, by name, that count for nothing, such as
	// flaky or unrelated ones, from the repo config. CheckGrace is how long
	// a draft waits from HeadSeen before going ready, or a ready pull request
	// waits from max(HeadSeen, ReadyAt) before handing off to reviewers, after
	// which it proceeds with checks still running.
	IgnoreChecks []string
	CheckGrace   time.Duration
	// RequiresCurrent says the base requires a branch to be current with it
	// before it merges, by its rulesets or its branch protection, as the
	// login reads them: GitHub's BEHIND alone doesn't say so.
	RequiresCurrent bool
	// ConflictFirstSeen is when the resolver first saw HeadSHA conflict with
	// BaseRef, and ConflictBaseSeen is when it first saw the current BaseSHA
	// while conflicting. ConflictCooldown (10m when <= 0) is how long BaseSHA
	// must stand without advancing before conflict resolution starts, bounded
	// by ConflictCap (30m when <= 0) from ConflictFirstSeen.
	ConflictFirstSeen time.Time
	ConflictBaseSeen  time.Time
	ConflictCooldown  time.Duration
	ConflictCap       time.Duration
	// SyncedBase is the BaseSHA already merged on this HeadSHA, so at most
	// one base sync runs per (HeadSHA, BaseSHA) pair.
	SyncedBase string
	// DraftSynced says Gate A already ran a base sync on this draft before
	// promotion, so a busy BaseRef cannot keep holding promotion back.
	DraftSynced bool
	// CleanMerge says the current HeadSHA is a clean 2-parent merge commit
	// with zero extra edits whose prior ready head already had CodeRabbit
	// review coverage, so a ready pull request skips asking CodeRabbit to
	// re-review the unchanged feature diff.
	CleanMerge bool
	// ApprovedSyncAt is the approval timestamp Gate C last synced for, so a
	// repository that doesn't require strict current branches syncs at most
	// once per approval.
	ApprovedSyncAt time.Time
	// SyncCommentID is the highest owner /sync comment ID already acted on.
	// SyncRecorded reports that the resolver holds base-sync state for this
	// pull request, so unhandled /sync comments newer than SyncCommentID stay
	// eligible even when their timestamp precedes a just-pushed sync commit.
	SyncCommentID int64
	SyncRecorded  bool
	// ForceSync is an explicit CLI request to sync BaseRef now, bypassing the
	// conflict settle window and waiting gates.
	ForceSync bool
	// RoundSeq is the highest completed round sequence number recorded for this
	// pull request, so Seq stays monotonic even after earlier trailered commits
	// scroll out of the last-100 commits window or an answer-only round pushes
	// no commit.
	RoundSeq int
	// AnsweredChecks are the checks, by name, the agent answered on the head,
	// as the publisher recorded them, and CheckMarker tags its answer to one
	// on the head, which finds an answer whose record was lost. Neither is
	// taken up again on that head.
	AnsweredChecks []string
	CheckMarker    func(name string) string
	// OwnerCommentID is the highest top-level owner pull request comment
	// DatabaseID already answered across contiguous rounds, AnsweredCommentIDs
	// records any higher IDs answered while an earlier oversized comment
	// remained open, OwnerReviewAt is the newest persisted owner review or
	// conversation-comment baseline, and CommentMarker tags the agent's reply
	// to a top-level comment ID so an answer whose record was lost isn't posted twice.
	OwnerCommentID     int64
	AnsweredCommentIDs []int64
	OwnerReviewAt      time.Time
	CommentMarker      func(id int64) string
	// HeadSeen is when the resolver first saw the pull request's head,
	// ReadyAt is when Step 1 marked a draft ready for review, and
	// ReadyHandedOff reports that Step 2 reviewer handoff has already
	// completed. Grace is how long a ready pull request waits from
	// max(HeadSeen, ReadyAt, askedAt) for the review bot's review of it, as
	// of Now. Settle is how long a summary that names the head must stand
	// before it counts, so the threads of the review it describes, which
	// the review bot posts around the same time, have landed.
	HeadSeen       time.Time
	ReadyAt        time.Time
	ReadyHandedOff bool
	Grace          time.Duration
	Settle         time.Duration
	Now            time.Time
}

// CodeRabbit is the review bot a ready pull request waits for. The summary
// markers reviewOf reads are its own, so no other bot can stand in for it.
const CodeRabbit = "coderabbitai"

// ReviewBotFrom picks CodeRabbit out of the configured review bots,
// wherever it is listed, or returns "" when it isn't one of them.
func ReviewBotFrom(bots []string) string {
	for _, b := range bots {
		if sameLogin(b, CodeRabbit) {
			return CodeRabbit
		}
	}
	return ""
}

// Decision is what to do about a pull request now.
type Decision struct {
	Act     bool // start a fix or base-sync round
	Cap     bool // hand the pull request to a person and stop
	Unlabel bool // the owner reviewed since the cap label went on: take it off
	// MarkReady transitions a draft pull request to ready for review (Step 1)
	// without requesting human reviewers or posting a ready note yet.
	MarkReady bool
	// HandOffReview completes Step 2 on a ready pull request: requesting repo
	// reviewers and posting Note once CodeRabbit review and checks settle.
	HandOffReview bool
	Note          string
	// Ask asks the review bot to review the ready pull request's head, once.
	// AskVerify asks the review bot to verify the ready pull request's head,
	// once per pull request.
	Ask       bool
	AskVerify bool
	// BaseSHA is the base commit to merge and harmonize into the head when
	// Act is true, or "" when the round fixes threads or checks alone.
	BaseSHA string
	// DraftSync marks a Gate A pre-promotion base sync on a draft pull request.
	DraftSync bool
	// SyncCommentID is the owner /sync comment ID that triggered this round,
	// if any.
	SyncCommentID int64
	// ApprovedAt is the approval timestamp that triggered a Gate C base sync,
	// if any.
	ApprovedAt time.Time
	// Round counts fix rounds since the owner's last review, this one
	// included (0 for a pure base sync). Seq numbers this round over the pull
	// request's whole life, for its trailer and its task ID.
	Round    int
	Seq      int
	Threads  []Thread  // the threads to fix, with Pending filled in
	Checks   []Check   // the head's checks that failed, to fix or to judge
	Comments []Comment // unhandled top-level pull request comments from the owner
	// OwnerReviewAt is when the owner last submitted a review or posted an
	// unedited top-level conversation comment, or zero.
	OwnerReviewAt time.Time
	// OwnerActivityAt is when the owner last submitted a review or posted a
	// pull request or review-thread comment of their own, or zero.
	OwnerActivityAt time.Time
	Reason          string
}

// Decide looks at a pull request and returns what to do.
func Decide(pr PR, p Policy) Decision {
	switch {
	case !strings.EqualFold(pr.State, "OPEN"):
		return Decision{Reason: "the pull request is not open"}
	case !agentPR(pr, p):
		return Decision{Reason: "the pull request was not opened by the agent"}
	case pr.CrossRepo:
		return Decision{Reason: "the pull request comes from a fork"}
	case !allowedBranch(pr, p):
		return Decision{Reason: "the pull request is not on an agent branch"}
	}
	d := decide(pr, p)
	d.OwnerReviewAt = liveOwnerReview(pr, p)
	d.OwnerActivityAt = lastOwnerActivity(pr, p)
	return d
}

func decide(pr PR, p Policy) Decision {
	liveOwnerAt := liveOwnerReview(pr, p)
	ownerAt := lastOwnerReview(pr, p)
	labeled := hasLabel(pr.Labels, p.CapLabel)
	if labeled && !liveOwnerAt.After(pr.CapLabeledAt) {
		return Decision{Reason: "the pull request is waiting for a person"}
	}
	if pr.ThreadsTruncated {
		return handOff(pr, p, ownerAt, nil, nil, nil, "the pull request has more review threads than the resolver reads")
	}
	commentsUncovered := pr.CommentsTruncated && (p.OwnerCommentID <= 0 || pr.CommentsTailFromID <= 0 || p.OwnerCommentID < pr.CommentsTailFromID)
	if commentsUncovered {
		return handOff(pr, p, ownerAt, nil, nil, nil, "the pull request has more comments than the resolver reads")
	}
	var threads []Thread
	for _, t := range pr.Threads {
		if t.IsResolved {
			continue
		}
		askers := p.Reviewers
		if !counts(t.Root().Author, p.Reviewers) {
			how := endorsement(t, p)
			if how == "" {
				continue
			}
			t.Endorsed = how
			askers = append(append([]string{}, p.Reviewers...), t.Root().Author)
		}
		if pending := pendingAsks(t, p, askers); len(pending) > 0 {
			t.Pending = pending
			threads = append(threads, t)
		}
	}
	failing := failingChecks(pr, p)
	comments := pendingOwnerComments(pr, p)
	hasWork := len(threads) > 0 || len(failing) > 0 || len(comments) > 0
	rounds, total, _ := countRounds(pr, ownerAt)
	baseSeq := max(p.RoundSeq, total)
	syncID := ownerSyncComment(pr, p)
	if strings.EqualFold(pr.Mergeable, "CONFLICTING") {
		if pr.BaseSHA == "" || pr.BaseSHA == pr.HeadSHA {
			return Decision{Reason: "waiting for " + pr.BaseRef + " base commit before resolving conflicts"}
		}
		if pr.BaseSHA == p.SyncedBase {
			return Decision{Reason: "already synced with " + pr.BaseRef + " at " + short(pr.BaseSHA)}
		}
		if hasWork && rounds >= p.MaxRounds {
			return handOff(pr, p, ownerAt, threads, failing, comments,
				fmt.Sprintf("%d fix rounds since %s's last review, and the cap is %d", rounds, p.Owner, p.MaxRounds))
		}
		if !conflictSettled(p, syncID) {
			return Decision{Reason: "waiting for " + pr.BaseRef + " to settle before resolving conflicts"}
		}
		reason := "conflicts with " + pr.BaseRef + " at " + short(pr.BaseSHA)
		round := 0
		if hasWork {
			round = rounds + 1
			reason += ", with " + roundDetail(threads, failing, comments)
		}
		return Decision{Act: true, Unlabel: labeled, BaseSHA: pr.BaseSHA, SyncCommentID: syncID, Round: round, Seq: baseSeq + 1, Threads: threads, Checks: failing, Comments: comments, Reason: reason}
	}
	if !hasWork {
		if pr.IsDraft {
			if (p.ForceSync || syncID != 0) && isBehind(pr) && canSyncBase(pr, p) {
				return Decision{Act: true, Unlabel: labeled, BaseSHA: pr.BaseSHA, SyncCommentID: syncID, Seq: baseSeq + 1, Reason: "syncing with " + pr.BaseRef + " at " + short(pr.BaseSHA)}
			}
			return decideDraft(pr, p, baseSeq, labeled)
		}
		if isBehind(pr) && canSyncBase(pr, p) {
			if p.ForceSync || syncID != 0 {
				return Decision{Act: true, Unlabel: labeled, BaseSHA: pr.BaseSHA, SyncCommentID: syncID, Seq: baseSeq + 1, Reason: "syncing with " + pr.BaseRef + " at " + short(pr.BaseSHA)}
			}
			approvedAt, approved := approvalTime(pr, p)
			needStrictSync := p.RequiresCurrent && len(checksIn(pr, p, CheckRunning)) == 0
			if approved && (p.ApprovedSyncAt.IsZero() || approvedAt.After(p.ApprovedSyncAt) || needStrictSync) {
				return Decision{Act: true, Unlabel: labeled, BaseSHA: pr.BaseSHA, ApprovedAt: approvedAt, Seq: baseSeq + 1, Reason: "behind " + pr.BaseRef + " at " + short(pr.BaseSHA) + ", ready to land"}
			}
		}
		return decideReady(pr, p)
	}
	if rounds >= p.MaxRounds {
		return handOff(pr, p, ownerAt, threads, failing, comments,
			fmt.Sprintf("%d fix rounds since %s's last review, and the cap is %d", rounds, p.Owner, p.MaxRounds))
	}
	reason := roundDetail(threads, failing, comments)
	var baseSHA string
	var usedSyncID int64
	if isBehind(pr) && canSyncBase(pr, p) {
		baseSHA, usedSyncID = pr.BaseSHA, syncID
		reason += ", syncing " + pr.BaseRef + " at " + short(pr.BaseSHA)
	}
	return Decision{Act: true, Unlabel: labeled, BaseSHA: baseSHA, SyncCommentID: usedSyncID, Round: rounds + 1, Seq: baseSeq + 1, Threads: threads, Checks: failing, Comments: comments, Reason: reason}
}

func roundDetail(threads []Thread, failing []Check, comments []Comment) string {
	if len(comments) == 0 {
		switch {
		case len(threads) == 0:
			return "failing checks: " + checkNames(failing)
		case len(failing) > 0:
			return fmt.Sprintf("%d unanswered threads, and failing checks: %s", len(threads), checkNames(failing))
		default:
			return fmt.Sprintf("%d unanswered threads", len(threads))
		}
	}
	commentLabel := fmt.Sprintf("%d unanswered PR comments", len(comments))
	if len(comments) == 1 {
		commentLabel = "1 unanswered PR comment"
	}
	var parts []string
	if len(threads) > 0 {
		parts = append(parts, fmt.Sprintf("%d unanswered threads", len(threads)))
	}
	parts = append(parts, commentLabel)
	if len(failing) > 0 {
		parts = append(parts, "failing checks: "+checkNames(failing))
	}
	switch len(parts) {
	case 1:
		return parts[0]
	case 2:
		return parts[0] + " and " + parts[1]
	default:
		return parts[0] + ", " + parts[1] + ", and " + parts[2]
	}
}

func isBehind(pr PR) bool {
	return pr.Behind || strings.EqualFold(pr.MergeState, "BEHIND")
}

func canSyncBase(pr PR, p Policy) bool {
	return pr.BaseSHA != "" && pr.BaseSHA != pr.HeadSHA && pr.BaseSHA != p.SyncedBase && !strings.EqualFold(pr.Mergeable, "UNKNOWN")
}

func conflictSettled(p Policy, syncID int64) bool {
	if p.ForceSync || syncID != 0 {
		return true
	}
	if p.ConflictFirstSeen.IsZero() || p.ConflictBaseSeen.IsZero() {
		return false
	}
	cooldown := p.ConflictCooldown
	if cooldown <= 0 {
		cooldown = defaultConflictCooldown
	}
	capWait := p.ConflictCap
	if capWait <= 0 {
		capWait = defaultConflictCap
	}
	return p.Now.Sub(p.ConflictBaseSeen) >= cooldown || p.Now.Sub(p.ConflictFirstSeen) >= capWait
}

// ownerSyncComment returns the newest unhandled /sync comment written by the
// owner and never edited: GitHub doesn't say who edited a comment, and anyone
// with write access can edit anyone's.
func ownerSyncComment(pr PR, p Policy) int64 {
	hasWatermark := p.SyncRecorded || p.SyncCommentID > 0 || p.SyncedBase != ""
	var lastSync time.Time
	if !hasWatermark {
		lastSync = lastSyncCommit(pr)
	}
	var id int64
	for _, c := range pr.Comments {
		unedited := !c.Edited && !c.CreatedAt.IsZero() && c.UpdatedAt.Equal(c.CreatedAt)
		afterSync := hasWatermark || lastSync.IsZero() || c.CreatedAt.After(lastSync)
		if byOwner(c, p) && unedited && c.DatabaseID > p.SyncCommentID && c.DatabaseID > id && afterSync && isSyncCommand(c.Body) {
			id = c.DatabaseID
		}
	}
	return id
}

func isSyncCommand(body string) bool {
	return strings.EqualFold(strings.TrimRight(strings.TrimLeft(body, "\r\n"), " \t\r\n"), "/sync")
}

func isStandaloneSyncText(body string) bool {
	sawSync := false
	for _, line := range strings.Split(body, "\n") {
		s := strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), ">"))
		if s == "" {
			continue
		}
		if sawSync || !strings.EqualFold(s, "/sync") {
			return false
		}
		sawSync = true
	}
	return sawSync
}

// maxCommentsARound bounds how many unhandled top-level owner PR comments one
// fix round takes up; any beyond wait for the next round.
const maxCommentsARound = 10

func ownerConversationComment(c Comment, p Policy) bool {
	unedited := !c.Edited && !c.CreatedAt.IsZero() && c.UpdatedAt.Equal(c.CreatedAt)
	if c.DatabaseID <= 0 || !byOwner(c, p) || !unedited {
		return false
	}
	trimmed := strings.TrimSpace(c.Body)
	if trimmed == "" || isSyncCommand(c.Body) || isStandaloneSyncText(c.Body) {
		return false
	}
	if !strings.ContainsAny(trimmed, "\r\n") {
		fields := strings.Fields(strings.ToLower(trimmed))
		if len(fields) > 0 && fields[0] == "@coderabbitai" {
			return false
		}
	}
	return true
}

func pendingOwnerComments(pr PR, p Policy) []Comment {
	const maxRoundCommentsJSON = 240 << 10
	var out []Comment
	normalCount := 0
	encodedBytes := 0
	for _, c := range pr.Comments {
		if normalCount == maxCommentsARound || len(out) == 2*maxCommentsARound {
			break
		}
		if !ownerConversationComment(c, p) || c.DatabaseID <= p.OwnerCommentID || slices.Contains(p.AnsweredCommentIDs, c.DatabaseID) {
			continue
		}
		if commentAnswered(pr, p, c.DatabaseID) {
			continue
		}
		b, _ := json.Marshal(c.Body)
		bodyJSONLen := len(b)
		if len(out) > 0 && encodedBytes > 0 && encodedBytes <= maxRoundCommentsJSON && encodedBytes+bodyJSONLen > maxRoundCommentsJSON {
			break
		}
		out = append(out, c)
		if bodyJSONLen <= maxRoundCommentsJSON {
			normalCount++
			encodedBytes += bodyJSONLen
		}
	}
	return out
}

// CommentsAnswered reports whether every positive comment ID in ids has been
// answered by an agent comment carrying Policy.CommentMarker(id) in its header
// before Policy.AgentMarker.
func CommentsAnswered(pr PR, p Policy, ids []int64) bool {
	if len(ids) == 0 {
		return false
	}
	for _, id := range ids {
		if id > 0 && !commentAnswered(pr, p, id) {
			return false
		}
	}
	return true
}

func commentAnswered(pr PR, p Policy, id int64) bool {
	if p.CommentMarker == nil || id <= 0 {
		return false
	}
	marker := p.CommentMarker(id)
	if marker == "" {
		return false
	}
	for _, c := range pr.Comments {
		unedited := !c.Edited && (c.CreatedAt.IsZero() || c.UpdatedAt.IsZero() || c.UpdatedAt.Equal(c.CreatedAt))
		if unedited && byAgent(c, p) && hasHeaderMarker(c.Body, p.AgentMarker, marker) {
			return true
		}
	}
	return false
}

func hasHeaderMarker(body, agentMarker, marker string) bool {
	header, _, ok := strings.Cut(body, agentMarker)
	if !ok {
		return false
	}
	for _, line := range strings.Split(header, "\n") {
		if strings.TrimSpace(line) == marker {
			return true
		}
	}
	return false
}

func approvalTime(pr PR, p Policy) (time.Time, bool) {
	if strings.EqualFold(pr.ReviewDecision, "CHANGES_REQUESTED") || strings.EqualFold(pr.ReviewDecision, "REVIEW_REQUIRED") {
		return time.Time{}, false
	}
	type verdict struct {
		state string
		at    time.Time
	}
	byUser := map[string]verdict{}
	for _, r := range pr.Reviews {
		if r.AuthorType == "Bot" || agentReview(r, p) {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(r.Author))
		prev := byUser[key]
		if key == "" || r.SubmittedAt.Before(prev.at) {
			continue
		}
		switch strings.ToUpper(r.State) {
		case "APPROVED", "CHANGES_REQUESTED", "DISMISSED":
			byUser[key] = verdict{state: strings.ToUpper(r.State), at: r.SubmittedAt}
		}
	}
	var latest time.Time
	for _, v := range byUser {
		if v.state == "CHANGES_REQUESTED" && !strings.EqualFold(pr.ReviewDecision, "APPROVED") {
			return time.Time{}, false
		}
		if v.state == "APPROVED" && v.at.After(latest) {
			latest = v.at
		}
	}
	if !latest.IsZero() {
		return latest, true
	}
	if strings.EqualFold(pr.ReviewDecision, "APPROVED") {
		return time.Unix(1, 0).UTC(), true
	}
	return time.Time{}, false
}

// What the review bot last did with a pull request's head.
type reviewState int

const (
	reviewPending reviewState = iota
	reviewDone
	reviewSkipped
	reviewLimited
)

// CodeRabbit keeps one summary comment on a pull request, which it edits
// in place, starting with summaryMark. Its recent-review section says which
// commits it last reviewed, "between" the one before and the newest; other
// markers say it skipped the pull request or was rate-limited. A
// rate-limited summary names the commits it would have reviewed too, in its
// own block, so only the recent-review section is evidence of a review.
const (
	summaryMark       = "<!-- This is an auto-generated comment: summarize by coderabbit.ai -->"
	skipMark          = "auto-generated comment: skip review by coderabbit.ai"
	limitMark         = "auto-generated comment: rate limited by coderabbit.ai"
	recentReviewStart = "<!-- recent_review_start -->"
	recentReviewEnd   = "<!-- recent_review_end -->"
)

var reviewedRange = regexp.MustCompile(`between ([0-9a-f]{40}) and ([0-9a-f]{40})`)

// reviewOf reads what the review bot did with the pull request's head, and
// since when, for a summary. A review counts only on positive evidence that
// it covered that very commit: a review of it, as paid plans post, or the
// head as the newest commit of the summary's recent-review section. A
// summary that says nothing about the head, as one does while a review is
// in progress or after one failed, is pending. The summary is the review
// bot's first comment that starts with its marker, so a later reply made to
// quote one can't stand in for it.
func reviewOf(pr PR, bot string) (reviewState, time.Time) {
	for _, r := range pr.Reviews {
		if r.AuthorType == "Bot" && sameLogin(r.Author, bot) && r.Commit != "" && r.Commit == pr.HeadSHA {
			return reviewDone, time.Time{}
		}
	}
	var summary *Comment
	for i := range pr.Comments {
		c := &pr.Comments[i]
		earliest := summary == nil || c.CreatedAt.Before(summary.CreatedAt)
		if byBot(*c, bot) && strings.HasPrefix(strings.TrimSpace(c.Body), summaryMark) && earliest {
			summary = c
		}
	}
	switch {
	case summary == nil:
		return reviewPending, time.Time{}
	case pr.HeadSHA != "" && reviewedHead(summary.Body) == pr.HeadSHA:
		return reviewDone, summary.UpdatedAt
	case strings.Contains(summary.Body, skipMark):
		return reviewSkipped, summary.UpdatedAt
	case strings.Contains(summary.Body, limitMark):
		return reviewLimited, summary.UpdatedAt
	}
	return reviewPending, time.Time{}
}

// HeadReviewed reports whether CodeRabbit reviewed pr's current HeadSHA on GitHub
// and any summary comment has settled so its review threads have landed.
func HeadReviewed(pr PR, bot string, now time.Time, settle time.Duration) bool {
	if bot == "" {
		return false
	}
	state, at := reviewOf(pr, bot)
	if state != reviewDone {
		return false
	}
	return at.IsZero() || now.Sub(at) >= settle
}

// BotThread summarizes one CodeRabbit pull request review thread without
// retaining untrusted comment text.
type BotThread struct {
	NodeID   string
	Severity string
}

// ReviewTelemetry holds deduplicated CodeRabbit GitHub review heads and bot
// review threads extracted from a pull request snapshot.
type ReviewTelemetry struct {
	ReviewedHeads []string
	BotThreads    []BotThread
}

// CollectReviewTelemetry extracts distinct commit SHAs reviewed by bot and
// distinct review threads started by bot on pr.
func CollectReviewTelemetry(pr PR, bot string) ReviewTelemetry {
	if bot == "" {
		return ReviewTelemetry{}
	}
	var out ReviewTelemetry
	seenHeads := map[string]bool{}
	addHead := func(sha string) {
		if sha != "" && !seenHeads[sha] {
			seenHeads[sha] = true
			out.ReviewedHeads = append(out.ReviewedHeads, sha)
		}
	}
	for _, r := range pr.Reviews {
		if r.AuthorType == "Bot" && sameLogin(r.Author, bot) {
			addHead(r.Commit)
		}
	}
	var summary *Comment
	for i := range pr.Comments {
		c := &pr.Comments[i]
		earliest := summary == nil || c.CreatedAt.Before(summary.CreatedAt)
		if byBot(*c, bot) && strings.HasPrefix(strings.TrimSpace(c.Body), summaryMark) && earliest {
			summary = c
		}
	}
	if summary != nil {
		addHead(reviewedHead(summary.Body))
	}
	seenThreads := map[string]bool{}
	for _, th := range pr.Threads {
		if th.ID == "" || seenThreads[th.ID] || len(th.Comments) == 0 || !byBot(th.Comments[0], bot) {
			continue
		}
		seenThreads[th.ID] = true
		out.BotThreads = append(out.BotThreads, BotThread{
			NodeID:   th.ID,
			Severity: ParseBotSeverity(th.Comments[0].Body),
		})
	}
	return out
}

// ParseBotSeverity extracts CodeRabbit's header severity badge in linear time
// and normalizes it to "critical", "major", "minor", or "nitpick".
func ParseBotSeverity(body string) string {
	bestRank := 0
	seenLines := 0
	for len(body) > 0 && seenLines < 2 {
		line := body
		if nl := strings.IndexByte(body, '\n'); nl >= 0 {
			line, body = body[:nl], body[nl+1:]
		} else {
			body = ""
		}
		line = strings.TrimSpace(line)
		if line == "" {
			if seenLines > 0 {
				break
			}
			continue
		}
		seenLines++
		if rank := headerSeverityRank(line); rank > bestRank {
			bestRank = rank
		}
		if bestRank > 0 {
			break
		}
	}
	switch bestRank {
	case 4:
		return "critical"
	case 3:
		return "major"
	case 2:
		return "minor"
	default:
		return "nitpick"
	}
}

func headerSeverityRank(line string) int {
	best := 0
	for i := 0; i < len(line); {
		if line[i] == '_' || line[i] == '*' {
			if rel := strings.IndexByte(line[i+1:], line[i]); rel >= 0 {
				if rank := severityBadgeTextRank(line[i+1 : i+1+rel]); rank > best {
					best = rank
				}
				i += 2 + rel
				continue
			}
		}
		if word, advance := emojiBadgeWord(line[i:]); advance > 0 {
			if rank := severityBadgeTextRank(word); rank > best {
				best = rank
			}
			i += advance
			continue
		}
		i++
	}
	return best
}

func severityBadgeTextRank(s string) int {
	i := 0
	for i < len(s) && !isASCIIAlpha(s[i]) {
		i++
	}
	switch strings.ToLower(strings.TrimSpace(s[i:])) {
	case "critical":
		return 4
	case "major":
		return 3
	case "minor":
		return 2
	case "nitpick", "trivial":
		return 1
	default:
		return 0
	}
}

func emojiBadgeWord(s string) (string, int) {
	for _, emoji := range []string{"🔴", "🟠", "🟡", "🔵"} {
		if strings.HasPrefix(s, emoji) {
			rest := s[len(emoji):]
			i := 0
			for i < len(rest) && (rest[i] == ' ' || rest[i] == '\t') {
				i++
			}
			j := i
			for j < len(rest) && isASCIIAlpha(rest[j]) {
				j++
			}
			return rest[i:j], len(emoji) + j
		}
	}
	return "", 0
}

func isASCIIAlpha(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

// HeadByAgent reports whether pr's current HeadSHA carries an agent fix or sync trailer.
func HeadByAgent(pr PR) bool {
	if pr.HeadSHA == "" {
		return false
	}
	for _, c := range pr.Commits {
		if c.SHA != pr.HeadSHA {
			continue
		}
		hasRound, _ := trailerSeq(c.Message, RoundTrailer)
		hasSync, _ := trailerSeq(c.Message, SyncTrailer)
		if hasRound || hasSync {
			return true
		}
	}
	return false
}

// reviewedHead is the newest commit the summary's recent-review section
// says was reviewed, or "".
func reviewedHead(body string) string {
	i := strings.Index(body, recentReviewStart)
	j := strings.Index(body, recentReviewEnd)
	if i < 0 || j < i {
		return ""
	}
	m := reviewedRange.FindStringSubmatch(body[i:j])
	if m == nil {
		return ""
	}
	return m[2]
}

// decideDraft decides about a draft with nothing left to fix: stay draft if
// held or previously ready, wait for counted checks, run Gate A base sync if
// behind, and then mark the pull request ready for review (Step 1) without
// asking CodeRabbit or requesting human reviewers yet.
func decideDraft(pr PR, p Policy, baseSeq int, labeled bool) Decision {
	head := short(pr.HeadSHA)
	if pr.WasReady {
		return Decision{Reason: "a draft again since it was ready, which is the owner's to undo"}
	}
	if p.Held {
		return Decision{Reason: "it holds a change waiting on owner review, so it stays a draft until the owner makes it ready"}
	}
	running := checksIn(pr, p, CheckRunning)
	if len(running) > 0 {
		if p.HeadSeen.IsZero() || p.Now.Sub(p.HeadSeen) < p.CheckGrace {
			return Decision{Reason: "waiting for its checks on " + head + " to finish: " + checkNames(running)}
		}
	}
	if isBehind(pr) && !p.DraftSynced {
		if pr.BaseSHA == "" {
			return Decision{Reason: "waiting for GitHub to check whether it merges cleanly"}
		}
		if pr.BaseSHA != pr.HeadSHA && pr.BaseSHA != p.SyncedBase {
			if strings.EqualFold(pr.Mergeable, "UNKNOWN") {
				return Decision{Reason: "waiting for GitHub to check whether it merges cleanly"}
			}
			return Decision{Act: true, Unlabel: labeled, BaseSHA: pr.BaseSHA, DraftSync: true, Seq: baseSeq + 1, Reason: "behind " + pr.BaseRef + " at " + short(pr.BaseSHA) + " before going ready"}
		}
	}
	if len(running) > 0 {
		return Decision{
			MarkReady: true,
			Reason:    fmt.Sprintf("check wait expired after %d minutes on %s (still running: %s); marking ready for review", int(p.CheckGrace.Minutes()), head, checkNames(running)),
		}
	}
	return Decision{MarkReady: true, Reason: "checks settled on " + head + "; marking ready for review"}
}

// decideReady decides about a ready pull request with nothing left to fix:
// ask CodeRabbit to review each unreviewed non-clean-merge head (and verify
// once per pull request on medium/high risk before Step 2 handoff), wait for
// CodeRabbit review and checks to settle, and then trigger Step 2 reviewer
// handoff once.
func decideReady(pr PR, p Policy) Decision {
	head := short(pr.HeadSHA)
	handedOff := readyHandedOff(pr, p)
	state, at := reviewPending, time.Time{}
	if p.ReviewBot != "" {
		state, at = reviewOf(pr, p.ReviewBot)
	}
	if d, ok := ask(pr, p, state != reviewDone, handedOff); ok {
		return d
	}
	if handedOff {
		return Decision{Reason: "no unanswered threads from the reviewers that count"}
	}
	finish := func(reason, note string) Decision {
		checkSince := p.HeadSeen
		if p.ReadyAt.After(checkSince) {
			checkSince = p.ReadyAt
		}
		if running := checksIn(pr, p, CheckRunning); len(running) > 0 {
			if p.HeadSeen.IsZero() || p.Now.Sub(checkSince) < p.CheckGrace {
				return Decision{Reason: "waiting for its checks on " + head + " to finish: " + checkNames(running)}
			}
			note += fmt.Sprintf(" Checks still running after %d minutes: %s.", int(p.CheckGrace.Minutes()), checkNames(running))
		}
		return Decision{HandOffReview: true, Reason: reason, Note: note}
	}
	if p.CleanMerge {
		return finish("synced with "+pr.BaseRef+", and nothing is left to do",
			"Synced cleanly with "+pr.BaseRef+", and nothing is left to do.")
	}
	if p.ReviewBot == "" {
		return finish("no review bot to wait for", "Nothing is left to do.")
	}
	if !p.AskReview {
		return finish("CodeRabbit review is off, and nothing is left to do",
			"CodeRabbit review is off, and nothing is left to do.")
	}
	askedAt, asked := whenAsked(pr, p)
	switch {
	case state == reviewDone && !at.IsZero() && p.Now.Sub(at) < p.Settle:
		return Decision{Reason: "CodeRabbit just reviewed " + head + "; waiting for its threads to land"}
	case state == reviewDone:
		return finish("CodeRabbit reviewed "+head+", and nothing is left to do",
			"CodeRabbit reviewed "+head+", and nothing is left to do.")
	}
	// No review of the head yet, one rate-limited for now, or a skip from
	// before it was asked: wait for it, from when this head was first seen,
	// from when the pull request became ready, or from when CodeRabbit was
	// asked, whichever is latest.
	since := p.HeadSeen
	if p.ReadyAt.After(since) {
		since = p.ReadyAt
	}
	if asked && askedAt.After(since) {
		since = askedAt
	}
	if p.HeadSeen.IsZero() || p.Now.Sub(since) < p.Grace {
		reason := "waiting for CodeRabbit's review of " + head
		if state == reviewLimited {
			reason += ", rate-limited for now"
		}
		return Decision{Reason: reason}
	}
	wait := fmt.Sprintf("%d minutes", int(p.Grace.Minutes()))
	note := fmt.Sprintf("CodeRabbit hasn't reviewed %s within %s of being asked.", head, wait)
	if state == reviewLimited {
		note = fmt.Sprintf("CodeRabbit's review of %s was rate-limited, and none came within %s.", head, wait)
	}
	return finish("no review from CodeRabbit of "+head, note)
}

func readyHandedOff(pr PR, p Policy) bool {
	if p.ReadyHandedOff {
		return true
	}
	if p.ReadyMarkerPrefix != "" {
		if _, ok := postedAt(pr, p, p.ReadyMarkerPrefix); ok {
			return true
		}
	}
	if p.ReadyMarker != "" {
		if _, ok := postedAt(pr, p, p.ReadyMarker); ok {
			return true
		}
	}
	return false
}

func verifyRisk(risk string) bool {
	r := strings.ToLower(strings.TrimSpace(risk))
	return r == "medium" || r == "high"
}

// whenAsked reports whether the review bot was asked to review the pull
// request's head, and when: by the agent's comment, or by the publisher's
// record of making it.
func whenAsked(pr PR, p Policy) (time.Time, bool) {
	if !p.AskedAt.IsZero() {
		return p.AskedAt, true
	}
	return postedAt(pr, p, p.AskMarker)
}

// whenVerifyAsked reports whether the review bot was already asked to verify
// the pull request, and when: by the publisher's record of making it, or by
// any prior agent comment carrying VerifyMarkerPrefix (or VerifyMarker).
func whenVerifyAsked(pr PR, p Policy) (time.Time, bool) {
	if !p.VerifyAskedAt.IsZero() {
		return p.VerifyAskedAt, true
	}
	if p.VerifyMarkerPrefix != "" {
		return postedAt(pr, p, p.VerifyMarkerPrefix)
	}
	return postedAt(pr, p, p.VerifyMarker)
}

// ask is the decision to ask the review bot to review and/or verify a ready
// pull request's head, when enabled and not already asked. Automatic PR verify
// runs at most once per pull request on medium/high risk tickets prior to Step
// 2 reviewer handoff.
func ask(pr PR, p Policy, wantReview, handedOff bool) (Decision, bool) {
	if p.CleanMerge || p.ReviewBot == "" {
		return Decision{}, false
	}
	_, asked := whenAsked(pr, p)
	_, verifyAsked := whenVerifyAsked(pr, p)
	needReview := wantReview && p.AskReview && !asked
	needVerify := !handedOff && p.AskVerify && verifyRisk(p.Risk) && !verifyAsked
	if !needReview && !needVerify {
		return Decision{}, false
	}
	head := short(pr.HeadSHA)
	switch {
	case needReview && needVerify:
		return Decision{Ask: true, AskVerify: true, Reason: "asking CodeRabbit to review and verify " + head}, true
	case needVerify:
		return Decision{AskVerify: true, Reason: "asking CodeRabbit to verify " + head}, true
	default:
		return Decision{Ask: true, Reason: "asking CodeRabbit to review " + head}, true
	}
}

// postedAt reports whether the agent commented with marker on the pull
// request, and when it first did.
func postedAt(pr PR, p Policy, marker string) (time.Time, bool) {
	var first time.Time
	found := false
	for _, c := range pr.Comments {
		if marker != "" && byAgent(c, p) && strings.Contains(c.Body, marker) && (!found || c.CreatedAt.Before(first)) {
			first, found = c.CreatedAt, true
		}
	}
	return first, found
}

// Unfinished reports whether a handoff the publisher started and recorded
// is still to finish: the pull request is open and labeled for a person,
// the owner hasn't reviewed since the label went on, and the agent's handoff
// comment hasn't gone up since then either. Otherwise it finished, if only
// its record was left, or no longer applies, and the decision is made
// afresh.
func Unfinished(pr PR, p Policy) bool {
	if !strings.EqualFold(pr.State, "OPEN") || !hasLabel(pr.Labels, p.CapLabel) {
		return false
	}
	if lastOwnerReview(pr, p).After(pr.CapLabeledAt) {
		return false
	}
	for _, c := range pr.Comments {
		if p.HandoffMarker != "" && byAgent(c, p) && strings.Contains(c.Body, p.HandoffMarker) && !c.CreatedAt.Before(pr.CapLabeledAt) {
			return false
		}
	}
	return true
}

// handOff is a Cap decision, unless the agent already handed the pull
// request off and nothing has happened since: no review from the owner, no
// round.
func handOff(pr PR, p Policy, ownerAt time.Time, threads []Thread, checks []Check, comments []Comment, reason string) Decision {
	_, _, lastRound := countRounds(pr, ownerAt)
	if at := lastHandoff(pr, p); !at.IsZero() && at.After(ownerAt) && at.After(lastRound) {
		return Decision{Reason: "already handed to a person: " + reason}
	}
	return Decision{Cap: true, Threads: threads, Checks: checks, Comments: comments, Reason: reason}
}

// pendingAsks returns what askers asked that the agent hasn't answered.
// Before the agent's first reply that is each of their comments; after a
// reply, only follow-ups from people count. Other comments are skipped.
func pendingAsks(t Thread, p Policy, askers []string) []Comment {
	var pending []Comment
	answered := false
	for _, c := range t.Comments {
		switch {
		case byAgent(c, p):
			pending, answered = nil, true
		case answered && counts(c.Author, p.FollowUps):
			pending = append(pending, c)
		case !answered && counts(c.Author, askers):
			pending = append(pending, c)
		}
	}
	return pending
}

// endorsement says how a thread that neither the owner nor a review bot
// started came to count, or returns "" when it doesn't. Nobody else's
// comment starts work by itself. It counts once the owner reacts to it with
// 👍 or ❤️, or replies in its thread; or, when a teammate started it, once
// the review bot replies in it.
func endorsement(t Thread, p Policy) string {
	if len(t.Comments) == 0 {
		return ""
	}
	root := t.Root()
	for _, r := range root.Reactions {
		if sameLogin(r.User, p.Owner) {
			switch r.Content {
			case "THUMBS_UP":
				return "the owner reacted 👍 to it"
			case "HEART":
				return "the owner reacted ❤️ to it"
			}
		}
	}
	teammate := counts(root.Author, p.Teammates)
	for _, c := range t.Comments[1:] {
		switch {
		case c.AuthorType == "User" && sameLogin(c.Author, p.Owner) && !byAgent(c, p):
			return "the owner replied in this thread"
		case teammate && p.ReviewBot != "" && byBot(c, p.ReviewBot):
			return "CodeRabbit replied in this thread"
		}
	}
	return ""
}

// liveOwnerReview is when the owner last submitted a review or posted a
// currently unedited top-level pull request comment on pr, without consulting
// Policy.OwnerReviewAt. Lifting needs-human requires live unedited evidence so
// a comment edited during cooldown cannot unlock a held pull request.
func liveOwnerReview(pr PR, p Policy) time.Time {
	var last time.Time
	for _, r := range pr.Reviews {
		if sameLogin(r.Author, p.Owner) && !agentReview(r, p) && r.SubmittedAt.After(last) {
			last = r.SubmittedAt
		}
	}
	for _, c := range pr.Comments {
		if ownerConversationComment(c, p) && c.CreatedAt.After(last) {
			last = c.CreatedAt
		}
	}
	return last
}

// lastOwnerReview is when the owner last submitted a review or posted an
// unedited top-level pull request comment, including any persisted round-reset
// baseline in Policy.OwnerReviewAt. A review of the agent's own replies, which
// GitHub files under the owner, isn't one.
func lastOwnerReview(pr PR, p Policy) time.Time {
	last := p.OwnerReviewAt
	if live := liveOwnerReview(pr, p); live.After(last) {
		last = live
	}
	return last
}

// lastOwnerActivity is when the owner last submitted a review or posted a
// pull request or review-thread comment of their own, or zero.
func lastOwnerActivity(pr PR, p Policy) time.Time {
	last := lastOwnerReview(pr, p)
	for _, c := range pr.Comments {
		if byOwner(c, p) && c.CreatedAt.After(last) {
			last = c.CreatedAt
		}
	}
	for _, t := range pr.Threads {
		for _, c := range t.Comments {
			if byOwner(c, p) && c.CreatedAt.After(last) {
				last = c.CreatedAt
			}
		}
	}
	return last
}

func byOwner(c Comment, p Policy) bool {
	if c.AuthorType != "" && c.AuthorType != "User" {
		return false
	}
	if !sameLogin(c.Author, p.Owner) {
		return false
	}
	return p.AgentMarker == "" || !strings.Contains(c.Body, p.AgentMarker)
}

// maxTrailerSeq bounds parsed trailer sequence integers so malformed trailers
// cannot overflow Seq arithmetic.
const maxTrailerSeq = 1_000_000

// countRounds counts fix-round commits since the owner's last review, and
// the highest round sequence visible on the pull request's commits (at least
// the number of trailered commits). It also returns when the latest trailered
// commit was authored.
func countRounds(pr PR, ownerAt time.Time) (since, total int, last time.Time) {
	var count, maxSeq int
	for _, c := range pr.Commits {
		round, roundSeq := trailerSeq(c.Message, RoundTrailer)
		sync, syncSeq := trailerSeq(c.Message, SyncTrailer)
		if !round && !sync {
			continue
		}
		count++
		maxSeq = max(maxSeq, roundSeq, syncSeq)
		if round && c.AuthoredAt.After(ownerAt) {
			since++
		}
		if c.AuthoredAt.After(last) {
			last = c.AuthoredAt
		}
	}
	return since, max(count, maxSeq), last
}

// lastSyncCommit is when the latest pure base-sync commit (Agy-Sync:) was
// authored, or zero. Fix-round commits (Agy-Round:) are excluded so an
// unhandled /sync comment posted while a non-sync fix round is running stays
// eligible on the next pass.
func lastSyncCommit(pr PR) time.Time {
	var last time.Time
	for _, c := range pr.Commits {
		if hasTrailer(c.Message, SyncTrailer) && c.AuthoredAt.After(last) {
			last = c.AuthoredAt
		}
	}
	return last
}

// lastHandoff is when the agent last posted a handoff comment, or zero.
func lastHandoff(pr PR, p Policy) time.Time {
	var last time.Time
	for _, c := range pr.Comments {
		if p.HandoffMarker != "" && byAgent(c, p) && strings.Contains(c.Body, p.HandoffMarker) && c.CreatedAt.After(last) {
			last = c.CreatedAt
		}
	}
	return last
}

func hasTrailer(message, trailer string) bool {
	ok, _ := trailerSeq(message, trailer)
	return ok
}

func trailerSeq(message, trailer string) (bool, int) {
	var matched bool
	var best int
	for _, line := range strings.Split(message, "\n") {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, trailer) {
			continue
		}
		matched = true
		val := strings.TrimSpace(strings.TrimPrefix(trimmed, trailer))
		if n, err := strconv.Atoi(val); err == nil && n > best && n <= maxTrailerSeq {
			best = n
		}
	}
	return matched, best
}

// agentPR reports whether the agent opened pr or the owner adopted it: the
// owner's account opened it, and either its description carries the agent's
// mark or the policy marks it adopted. Nobody else can open a pull request
// as the owner.
func agentPR(pr PR, p Policy) bool {
	if pr.AuthorType != "User" || !sameLogin(pr.Author, p.Owner) {
		return false
	}
	return p.Adopted || (p.AgentMarker != "" && strings.Contains(pr.Body, p.AgentMarker))
}

func allowedBranch(pr PR, p Policy) bool {
	if strings.EqualFold(pr.HeadRef, pr.BaseRef) || strings.EqualFold(pr.HeadRef, "main") || strings.EqualFold(pr.HeadRef, "master") {
		return false
	}
	if p.BranchPrefix != "" && strings.HasPrefix(pr.HeadRef, p.BranchPrefix) {
		return true
	}
	return p.Adopted && p.AllowedBranch != "" && pr.HeadRef == p.AllowedBranch
}

// byAgent reports whether the agent wrote c: the owner's account posted
// it, and it carries the agent's mark. The owner's own comments don't, and
// nobody else can post as the owner.
func byAgent(c Comment, p Policy) bool {
	return c.AuthorType == "User" && sameLogin(c.Author, p.Owner) && p.AgentMarker != "" &&
		strings.Contains(c.Body, p.AgentMarker)
}

// agentReview reports whether r is only the agent's replies: GitHub files
// every reply in a thread as a review, so each of the agent's makes one.
// Every comment of it must carry the agent's mark, and its body, if any.
func agentReview(r Review, p Policy) bool {
	if p.AgentMarker == "" || !r.AllComments || len(r.CommentBodies) == 0 {
		return false
	}
	if r.Body != "" && !strings.Contains(r.Body, p.AgentMarker) {
		return false
	}
	for _, b := range r.CommentBodies {
		if !strings.Contains(b, p.AgentMarker) {
			return false
		}
	}
	return true
}

// byBot reports whether a bot wrote c: a GitHub App's bot account by that
// login, which a user can't be, though one could take the bare name.
func byBot(c Comment, login string) bool { return c.AuthorType == "Bot" && sameLogin(c.Author, login) }

// sameLogin compares logins the way GitHub reports them: REST names an App's
// bot "name[bot]" while GraphQL names it "name".
func sameLogin(a, b string) bool {
	norm := func(s string) string { return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(s)), "[bot]") }
	return a != "" && norm(a) == norm(b)
}

func counts(author string, logins []string) bool {
	for _, l := range logins {
		if sameLogin(author, l) {
			return true
		}
	}
	return false
}

// HasLabel reports whether labels includes label, case-insensitively.
func HasLabel(labels []string, label string) bool {
	return hasLabel(labels, label)
}

func hasLabel(labels []string, label string) bool {
	for _, l := range labels {
		if label != "" && strings.EqualFold(l, label) {
			return true
		}
	}
	return false
}

// GraphQL is the one call Fetch needs.
type GraphQL interface {
	GraphQL(ctx context.Context, query string, vars map[string]any, out any) error
}

// maxThreads, maxComments, and maxCommentPages bound how many review threads
// and pull request comments Fetch reads before falling back to watermark-bounded
// tail inspection or handing off to a person.
const (
	maxThreads      = 100
	maxComments     = 100
	maxCommentPages = 20
)

const query = `query($owner:String!,$repo:String!,$number:Int!){
  repository(owner:$owner,name:$repo){
    pullRequest(number:$number){
      id isDraft number url title body state headRefName headRefOid baseRefName baseRef{target{oid}} reviewDecision isCrossRepository mergeable mergeStateStatus
      author{login __typename}
      labels(first:50){nodes{name}}
      timelineItems(last:50,itemTypes:[LABELED_EVENT]){nodes{... on LabeledEvent{createdAt label{name}}}}
      readied: timelineItems(first:1,itemTypes:[READY_FOR_REVIEW_EVENT,CONVERT_TO_DRAFT_EVENT]){nodes{__typename}}
      reviews(last:100){nodes{author{login __typename} state submittedAt commit{oid} body comments(first:20){totalCount nodes{body}}}}
      commits(last:100){nodes{commit{oid message authoredDate}}}
      comments(first:100){totalCount pageInfo{hasNextPage endCursor} nodes{fullDatabaseId author{login __typename} body createdAt updatedAt lastEditedAt}}
      reviewThreads(first:100){totalCount nodes{
        id isResolved path line originalLine
        first: comments(first:1){nodes{...c reactions(first:20){nodes{content user{login}}}}}
        recent: comments(last:30){nodes{...c}}
      }}
    }
  }
}
fragment c on PullRequestReviewComment { fullDatabaseId author{login __typename} body createdAt updatedAt lastEditedAt }`

const commentsPageQuery = `query($owner:String!,$repo:String!,$number:Int!,$cursor:String!){
  repository(owner:$owner,name:$repo){
    pullRequest(number:$number){
      comments(first:100,after:$cursor){totalCount pageInfo{hasNextPage endCursor} nodes{fullDatabaseId author{login __typename} body createdAt updatedAt lastEditedAt}}
    }
  }
}`

const commentsTailQuery = `query($owner:String!,$repo:String!,$number:Int!){
  repository(owner:$owner,name:$repo){
    pullRequest(number:$number){
      comments(last:100){totalCount nodes{fullDatabaseId author{login __typename} body createdAt updatedAt lastEditedAt}}
    }
  }
}`

type gqlPageInfo struct {
	HasNextPage bool   `json:"hasNextPage"`
	EndCursor   string `json:"endCursor"`
}

type gqlComments struct {
	TotalCount int          `json:"totalCount"`
	PageInfo   gqlPageInfo  `json:"pageInfo"`
	Nodes      []gqlComment `json:"nodes"`
}

type gqlAuthor struct {
	Login string `json:"login"`
	Type  string `json:"__typename"`
}

type gqlComment struct {
	FullDatabaseID json.RawMessage `json:"fullDatabaseId"`
	DatabaseID     int64           `json:"databaseId"`
	Author         gqlAuthor       `json:"author"`
	Body           string          `json:"body"`
	CreatedAt      time.Time       `json:"createdAt"`
	UpdatedAt      time.Time       `json:"updatedAt"`
	LastEditedAt   *time.Time      `json:"lastEditedAt"`
	Reactions      struct {
		Nodes []struct {
			Content string `json:"content"`
			User    struct {
				Login string `json:"login"`
			} `json:"user"`
		} `json:"nodes"`
	} `json:"reactions"`
}

func (c gqlComment) id() int64 {
	if len(c.FullDatabaseID) > 0 {
		s := strings.Trim(strings.TrimSpace(string(c.FullDatabaseID)), "\"")
		if s != "" && s != "null" {
			if v, err := strconv.ParseInt(s, 10, 64); err == nil {
				return v
			}
		}
	}
	return c.DatabaseID
}

func (c gqlComment) comment() Comment {
	authorType := c.Author.Type
	if authorType == "" {
		authorType = "Unknown"
	}
	out := Comment{
		DatabaseID: c.id(),
		Author:     c.Author.Login,
		AuthorType: authorType,
		Body:       c.Body,
		CreatedAt:  c.CreatedAt,
		UpdatedAt:  c.UpdatedAt,
		Edited:     c.LastEditedAt != nil,
	}
	for _, r := range c.Reactions.Nodes {
		out.Reactions = append(out.Reactions, Reaction{Content: r.Content, User: r.User.Login})
	}
	return out
}

// Fetch reads a pull request's state for Decide. capLabel names the label
// whose latest addition Decide needs to know.
func Fetch(ctx context.Context, api GraphQL, owner, repo string, number int, capLabel string) (PR, error) {
	var resp struct {
		Repository struct {
			PullRequest *struct {
				ID          string `json:"id"`
				IsDraft     bool   `json:"isDraft"`
				Number      int    `json:"number"`
				URL         string `json:"url"`
				Title       string `json:"title"`
				Body        string `json:"body"`
				State       string `json:"state"`
				HeadRefName string `json:"headRefName"`
				HeadRefOid  string `json:"headRefOid"`
				BaseRefName string `json:"baseRefName"`
				BaseRef     *struct {
					Target *struct {
						OID string `json:"oid"`
					} `json:"target"`
				} `json:"baseRef"`
				ReviewDecision    string    `json:"reviewDecision"`
				IsCrossRepository bool      `json:"isCrossRepository"`
				Mergeable         string    `json:"mergeable"`
				MergeStateStatus  string    `json:"mergeStateStatus"`
				Author            gqlAuthor `json:"author"`
				Labels            struct {
					Nodes []struct{ Name string } `json:"nodes"`
				} `json:"labels"`
				TimelineItems struct {
					Nodes []struct {
						CreatedAt time.Time `json:"createdAt"`
						Label     struct {
							Name string `json:"name"`
						} `json:"label"`
					} `json:"nodes"`
				} `json:"timelineItems"`
				// Its counts ignore itemTypes, so the nodes say whether any exist.
				Readied struct {
					Nodes []struct{} `json:"nodes"`
				} `json:"readied"`
				Reviews struct {
					Nodes []struct {
						Author      gqlAuthor `json:"author"`
						State       string    `json:"state"`
						SubmittedAt time.Time `json:"submittedAt"`
						Commit      *struct {
							OID string `json:"oid"`
						} `json:"commit"`
						Body     string `json:"body"`
						Comments struct {
							TotalCount int `json:"totalCount"`
							Nodes      []struct {
								Body string `json:"body"`
							} `json:"nodes"`
						} `json:"comments"`
					} `json:"nodes"`
				} `json:"reviews"`
				Commits struct {
					Nodes []struct {
						Commit struct {
							OID          string    `json:"oid"`
							Message      string    `json:"message"`
							AuthoredDate time.Time `json:"authoredDate"`
						} `json:"commit"`
					} `json:"nodes"`
				} `json:"commits"`
				Comments      gqlComments `json:"comments"`
				ReviewThreads struct {
					TotalCount int `json:"totalCount"`
					Nodes      []struct {
						ID           string      `json:"id"`
						IsResolved   bool        `json:"isResolved"`
						Path         string      `json:"path"`
						Line         *int        `json:"line"`
						OriginalLine *int        `json:"originalLine"`
						First        gqlComments `json:"first"`
						Recent       gqlComments `json:"recent"`
					} `json:"nodes"`
				} `json:"reviewThreads"`
			} `json:"pullRequest"`
		} `json:"repository"`
	}
	if err := api.GraphQL(ctx, query, map[string]any{"owner": owner, "repo": repo, "number": number}, &resp); err != nil {
		return PR{}, err
	}
	g := resp.Repository.PullRequest
	if g == nil {
		return PR{}, fmt.Errorf("pull request %s/%s#%d not found", owner, repo, number)
	}
	var baseSHA string
	if g.BaseRef != nil && g.BaseRef.Target != nil {
		baseSHA = g.BaseRef.Target.OID
	}
	allComments, truncated, tailFromID, err := fetchAllComments(ctx, api, owner, repo, number, g.Comments)
	if err != nil {
		return PR{}, err
	}
	pr := PR{ID: g.ID, IsDraft: g.IsDraft, WasReady: len(g.Readied.Nodes) > 0, Number: g.Number, URL: g.URL, Title: g.Title, Body: g.Body, State: g.State, Author: g.Author.Login, AuthorType: g.Author.Type,
		HeadRef: g.HeadRefName, HeadSHA: g.HeadRefOid, BaseRef: g.BaseRefName, BaseSHA: baseSHA, ReviewDecision: g.ReviewDecision, CrossRepo: g.IsCrossRepository, Mergeable: g.Mergeable, MergeState: g.MergeStateStatus,
		ThreadsTruncated:   g.ReviewThreads.TotalCount > len(g.ReviewThreads.Nodes) || g.ReviewThreads.TotalCount > maxThreads,
		CommentsTruncated:  truncated,
		CommentsTailFromID: tailFromID}
	for _, l := range g.Labels.Nodes {
		pr.Labels = append(pr.Labels, l.Name)
	}
	for _, e := range g.TimelineItems.Nodes {
		if capLabel != "" && strings.EqualFold(e.Label.Name, capLabel) && e.CreatedAt.After(pr.CapLabeledAt) {
			pr.CapLabeledAt = e.CreatedAt
		}
	}
	for _, r := range g.Reviews.Nodes {
		rv := Review{Author: r.Author.Login, AuthorType: r.Author.Type, State: r.State, SubmittedAt: r.SubmittedAt,
			Body: r.Body, AllComments: r.Comments.TotalCount <= len(r.Comments.Nodes)}
		if r.Commit != nil {
			rv.Commit = r.Commit.OID
		}
		for _, c := range r.Comments.Nodes {
			rv.CommentBodies = append(rv.CommentBodies, c.Body)
		}
		pr.Reviews = append(pr.Reviews, rv)
	}
	for _, c := range g.Commits.Nodes {
		pr.Commits = append(pr.Commits, Commit{SHA: c.Commit.OID, Message: c.Commit.Message, AuthoredAt: c.Commit.AuthoredDate})
	}
	pr.Comments = allComments
	for _, t := range g.ReviewThreads.Nodes {
		th := Thread{ID: t.ID, IsResolved: t.IsResolved, Path: t.Path}
		switch {
		case t.Line != nil:
			th.Line = *t.Line
		case t.OriginalLine != nil:
			th.Line = *t.OriginalLine
		}
		seen := map[int64]bool{}
		for _, list := range []gqlComments{t.First, t.Recent} {
			for _, c := range list.Nodes {
				id := c.id()
				if !seen[id] {
					seen[id] = true
					th.Comments = append(th.Comments, c.comment())
				}
			}
		}
		pr.Threads = append(pr.Threads, th)
	}
	return pr, nil
}

func fetchAllComments(ctx context.Context, api GraphQL, owner, repo string, number int, first gqlComments) ([]Comment, bool, int64, error) {
	seen := map[int64]int{}
	var out []Comment
	appendNodes := func(nodes []gqlComment) {
		for _, n := range nodes {
			c := n.comment()
			if c.DatabaseID > 0 {
				if idx, ok := seen[c.DatabaseID]; ok {
					out[idx] = c
					continue
				}
				seen[c.DatabaseID] = len(out)
			}
			out = append(out, c)
		}
	}
	appendNodes(first.Nodes)
	pageInfo := first.PageInfo
	totalCount := first.TotalCount
	for page := 1; page < maxCommentPages && pageInfo.HasNextPage && pageInfo.EndCursor != ""; page++ {
		var nextResp struct {
			Repository struct {
				PullRequest *struct {
					Comments gqlComments `json:"comments"`
				} `json:"pullRequest"`
			} `json:"repository"`
		}
		vars := map[string]any{"owner": owner, "repo": repo, "number": number, "cursor": pageInfo.EndCursor}
		if err := api.GraphQL(ctx, commentsPageQuery, vars, &nextResp); err != nil {
			return nil, false, 0, err
		}
		if nextResp.Repository.PullRequest == nil {
			break
		}
		pageComments := nextResp.Repository.PullRequest.Comments
		if pageComments.TotalCount > totalCount {
			totalCount = pageComments.TotalCount
		}
		appendNodes(pageComments.Nodes)
		pageInfo = pageComments.PageInfo
	}
	truncated := pageInfo.HasNextPage || totalCount > len(out)
	if !truncated {
		return out, false, 0, nil
	}
	if !pageInfo.HasNextPage {
		return out, true, 0, nil
	}
	var tailResp struct {
		Repository struct {
			PullRequest *struct {
				Comments gqlComments `json:"comments"`
			} `json:"pullRequest"`
		} `json:"repository"`
	}
	if err := api.GraphQL(ctx, commentsTailQuery, map[string]any{"owner": owner, "repo": repo, "number": number}, &tailResp); err != nil {
		return nil, false, 0, err
	}
	var tailFromID int64
	if tailResp.Repository.PullRequest != nil {
		tailNodes := tailResp.Repository.PullRequest.Comments.Nodes
		if len(tailNodes) > 0 {
			tailFromID = tailNodes[0].id()
		}
		appendNodes(tailNodes)
	}
	return out, true, tailFromID, nil
}
