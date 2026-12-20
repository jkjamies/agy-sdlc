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

import "time"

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
// unlike the commit date, so "Update branch" doesn't make old rounds new;
// CommittedAt records when the commit was committed/pushed on the branch.
type Commit struct {
	SHA         string
	Message     string
	AuthoredAt  time.Time
	CommittedAt time.Time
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
	Content   string
	User      string
	CreatedAt time.Time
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
	// MinBotSeverity sets the minimum severity floor for bot review threads
	// ("minor", "major", or "critical"; empty means no floor). Bot threads
	// explicitly tagged below the floor and non-critical speculative
	// "Question:" probes are skipped unless endorsed by the owner.
	MinBotSeverity string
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
