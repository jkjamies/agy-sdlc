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
	"fmt"
	"regexp"
	"strings"
	"time"
)

// RoundTrailer marks the commits of fix rounds, so rounds are counted from
// the pull request itself rather than from stored state.
const RoundTrailer = "Agy-Round:"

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
	CrossRepo  bool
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
	// Comments are the most recent comments on the pull request itself.
	Comments []Comment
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
	// HandoffMarker tags the agent's handoff comments, so one isn't posted
	// twice.
	HandoffMarker string
	// ReadyMarker tags the agent's note saying why this head went ready, so a
	// promotion retried after the note went out doesn't post it again.
	ReadyMarker string
	// AskReview says the agent asks the review bot to review each head of a
	// draft, since CodeRabbit doesn't review a draft on its own.
	// AskMarker tags that request for this head, so it is made once, and
	// AskedAt is when the publisher recorded making it, by its own clock,
	// which holds even once the comment is no longer among the recent ones.
	AskReview bool
	AskMarker string
	AskedAt   time.Time
	// Held says the pull request holds a change no CodeRabbit review
	// covers. Then it stays a draft until the owner makes it ready, and
	// while it waits for them, the review bot is asked to review each head.
	Held bool
	// ReviewBot is the code reviewer a draft waits for: CodeRabbit, when it
	// is among the review bots (see ReviewBotFrom). Without one, a draft
	// goes ready as soon as nothing is left to fix.
	ReviewBot string
	// IgnoreChecks are checks, by name, that count for nothing, such as
	// flaky or unrelated ones, from the repo config. CheckGrace is how long
	// a draft waits from HeadSeen for its other checks to finish, after
	// which it goes ready with them still running, and says so.
	IgnoreChecks []string
	CheckGrace   time.Duration
	// RequiresCurrent says the base requires a branch to be current with it
	// before it merges, by its rulesets or its branch protection, as the
	// login reads them: GitHub's BEHIND alone doesn't say so. Without it, a
	// branch behind is left as it is.
	RequiresCurrent bool
	// UpdateAsked is when the publisher asked GitHub to update the head's
	// branch with its base, by its own record, so it isn't asked twice for
	// one head. A branch still at that head UpdateWait after goes to a
	// person: GitHub accepted the update, and then didn't make it.
	UpdateAsked time.Time
	UpdateWait  time.Duration
	// AnsweredChecks are the checks, by name, the agent answered on the head,
	// as the publisher recorded them, and CheckMarker tags its answer to one
	// on the head, which finds an answer whose record was lost. Neither is
	// taken up again on that head.
	AnsweredChecks []string
	CheckMarker    func(name string) string
	// HeadSeen is when the resolver first saw the pull request's head, and
	// Grace how long a draft waits from then for the review bot's review of
	// it, as of Now. Settle is how long a summary that names the head must
	// stand before it counts, so the threads of the review it describes,
	// which the review bot posts around the same time, have landed.
	HeadSeen time.Time
	Grace    time.Duration
	Settle   time.Duration
	Now      time.Time
}

// CodeRabbit is the review bot a draft waits for. The summary markers
// reviewOf reads are its own, so no other bot can stand in for it.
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
	Act     bool // start a fix round for Threads
	Cap     bool // hand the pull request to a person and stop
	Unlabel bool // the owner reviewed since the cap label went on: take it off
	// Promote takes a draft out of draft and asks the owner to review it,
	// saying why in Note, unless Noted: an earlier try posted the note.
	Promote bool
	Note    string
	Noted   bool
	// Ask asks the review bot to review the draft's head, once.
	Ask bool
	// Update asks GitHub to bring the branch up to date with its base, once
	// for its head: a merge of the base into it, never a rewrite.
	Update bool
	// Round counts fix rounds since the owner's last review, this one
	// included. Seq numbers this round over the pull request's whole life,
	// for its trailer and its task ID.
	Round   int
	Seq     int
	Threads []Thread // the threads to fix, with Pending filled in
	Checks  []Check  // the head's checks that failed, to fix or to judge
	Reason  string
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
	case p.BranchPrefix == "" || !strings.HasPrefix(pr.HeadRef, p.BranchPrefix):
		return Decision{Reason: "the pull request is not on an agent branch"}
	}
	ownerAt := lastOwnerReview(pr, p)
	labeled := hasLabel(pr.Labels, p.CapLabel)
	if labeled && !ownerAt.After(pr.CapLabeledAt) {
		// A held draft gets CodeRabbit's review on GitHub for the owner to
		// read, though its threads wait for them like any others.
		if p.Held && pr.IsDraft {
			if d, ok := ask(pr, p); ok {
				return d
			}
		}
		return Decision{Reason: "the pull request is waiting for a person"}
	}
	if pr.ThreadsTruncated {
		return handOff(pr, p, ownerAt, nil, "the pull request has more review threads than the resolver reads")
	}
	// A conflict with the base is the owner's to resolve: the agent never
	// merges a branch or rewrites one, and a fix round can't settle it.
	if strings.EqualFold(pr.Mergeable, "CONFLICTING") {
		return handOff(pr, p, ownerAt, nil, "it conflicts with "+pr.BaseRef+", which the owner settles")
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
	if len(threads) == 0 && len(failing) == 0 {
		switch {
		case pr.IsDraft:
			return promoteOrWait(pr, p)
		case !strings.EqualFold(pr.MergeState, "BEHIND") || !p.RequiresCurrent:
			// Current, or behind where it needn't be current: nothing to do.
		case !p.UpdateAsked.IsZero() && p.Now.Sub(p.UpdateAsked) < p.UpdateWait:
			return Decision{Reason: "waiting for GitHub to update its branch with " + pr.BaseRef}
		case !p.UpdateAsked.IsZero():
			return handOff(pr, p, ownerAt, nil, fmt.Sprintf("GitHub was asked to update its branch with %s, and it is still behind %d minutes later",
				pr.BaseRef, int(p.UpdateWait.Minutes())))
		default:
			return Decision{Update: true, Reason: "behind " + pr.BaseRef + ", which the repository requires it to be current with"}
		}
		return Decision{Reason: "no unanswered threads from the reviewers that count"}
	}
	rounds, total, _ := countRounds(pr, ownerAt)
	if rounds >= p.MaxRounds {
		return handOff(pr, p, ownerAt, threads,
			fmt.Sprintf("%d fix rounds since %s's last review, and the cap is %d", rounds, p.Owner, p.MaxRounds))
	}
	reason := fmt.Sprintf("%d unanswered threads", len(threads))
	switch {
	case len(threads) == 0:
		reason = "failing checks: " + checkNames(failing)
	case len(failing) > 0:
		reason += ", and failing checks: " + checkNames(failing)
	}
	return Decision{Act: true, Unlabel: labeled, Round: rounds + 1, Seq: total + 1, Threads: threads, Checks: failing, Reason: reason}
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

// The CLI review was clean before the pull request was opened, and before
// every fix round was pushed; the notes say so when it was the only review.
const cliClean = "The CodeRabbit CLI review before this was pushed was clean."

// promoteOrWait decides about a draft with nothing left to fix: ready for
// review once the review bot's review of its head is in, or once it is
// clear that none is coming; otherwise wait for it.
func promoteOrWait(pr PR, p Policy) Decision {
	head := short(pr.HeadSHA)
	if pr.WasReady {
		return Decision{Reason: "a draft again since it was ready, which is the owner's to undo"}
	}
	if p.Held {
		if d, ok := ask(pr, p); ok {
			return d
		}
		return Decision{Reason: "it holds a change no CodeRabbit review covers, so it stays a draft until the owner makes it ready"}
	}
	ready := func(reason, note string) Decision {
		// The checks that are still running hold it back first, for a
		// while: a reviewer asked now could find them failing.
		if running := checksIn(pr, p, CheckRunning); len(running) > 0 {
			if p.HeadSeen.IsZero() || p.Now.Sub(p.HeadSeen) < p.CheckGrace {
				return Decision{Reason: "waiting for its checks on " + head + " to finish: " + checkNames(running)}
			}
			note += fmt.Sprintf(" Checks still running after %d minutes: %s.", int(p.CheckGrace.Minutes()), checkNames(running))
		}
		_, noted := postedAt(pr, p, p.ReadyMarker)
		return Decision{Promote: true, Reason: reason, Note: note, Noted: noted}
	}
	if p.ReviewBot == "" {
		return ready("no review bot to wait for", "Nothing is left to do. "+cliClean)
	}
	state, at := reviewOf(pr, p.ReviewBot)
	askedAt, asked := whenAsked(pr, p)
	switch {
	case state == reviewDone && !at.IsZero() && p.Now.Sub(at) < p.Settle:
		return Decision{Reason: "CodeRabbit just reviewed " + head + "; waiting for its threads to land"}
	case state == reviewDone:
		return ready("CodeRabbit reviewed "+head+", and nothing is left to do",
			"CodeRabbit reviewed "+head+", and nothing is left to do. "+cliClean)
	case p.AskReview && !asked:
		// It skips pull requests opened by bots unless asked, so ask, once
		// for each head.
		return Decision{Ask: true, Reason: "asking CodeRabbit to review " + head}
	case state == reviewSkipped && !p.AskReview:
		return ready("CodeRabbit skipped its review",
			"CodeRabbit skipped reviewing this pull request, and its summary says why. "+cliClean)
	}
	// No review of the head yet, one rate-limited for now, or a skip from
	// before it was asked: wait for it, from when this head was first seen,
	// which no commit date can move, or from when CodeRabbit was asked, if
	// that was later.
	since := p.HeadSeen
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
	note := fmt.Sprintf("CodeRabbit hasn't reviewed %s within %s. %s", head, wait, cliClean)
	switch {
	case state == reviewLimited:
		note = fmt.Sprintf("CodeRabbit's review of %s was rate-limited, and none came within %s. %s", head, wait, cliClean)
	case p.AskReview:
		note = fmt.Sprintf("CodeRabbit hasn't reviewed %s within %s of being asked. %s", head, wait, cliClean)
	}
	return ready("no review from CodeRabbit of "+head, note)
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

// ask is the decision to ask the review bot to review a draft's head, when
// the policy asks it of each head and nobody has asked about this one.
func ask(pr PR, p Policy) (Decision, bool) {
	if _, asked := whenAsked(pr, p); !p.AskReview || asked {
		return Decision{}, false
	}
	head := short(pr.HeadSHA)
	return Decision{Ask: true, Reason: "asking CodeRabbit to review " + head}, true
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
func handOff(pr PR, p Policy, ownerAt time.Time, threads []Thread, reason string) Decision {
	_, _, lastRound := countRounds(pr, ownerAt)
	if at := lastHandoff(pr, p); !at.IsZero() && at.After(ownerAt) && at.After(lastRound) {
		return Decision{Reason: "already handed to a person: " + reason}
	}
	return Decision{Cap: true, Threads: threads, Reason: reason}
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

// lastOwnerReview is when the owner last submitted a review, or zero. A
// review of the agent's own replies, which GitHub files under the owner,
// isn't one.
func lastOwnerReview(pr PR, p Policy) time.Time {
	var last time.Time
	for _, r := range pr.Reviews {
		if sameLogin(r.Author, p.Owner) && !agentReview(r, p) && r.SubmittedAt.After(last) {
			last = r.SubmittedAt
		}
	}
	return last
}

// countRounds counts fix-round commits: since the owner's last review, and
// in total. It also returns when the latest one was authored.
func countRounds(pr PR, ownerAt time.Time) (since, total int, last time.Time) {
	for _, c := range pr.Commits {
		if !isRound(c.Message) {
			continue
		}
		total++
		if c.AuthoredAt.After(ownerAt) {
			since++
		}
		if c.AuthoredAt.After(last) {
			last = c.AuthoredAt
		}
	}
	return since, total, last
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

func isRound(message string) bool {
	for _, line := range strings.Split(message, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), RoundTrailer) {
			return true
		}
	}
	return false
}

// agentPR reports whether the agent opened pr: the owner's account opened
// it, as the agent acts as them, and its description carries the agent's
// mark. Nobody else can open a pull request as the owner.
func agentPR(pr PR, p Policy) bool {
	return pr.AuthorType == "User" && sameLogin(pr.Author, p.Owner) && p.AgentMarker != "" &&
		strings.Contains(pr.Body, p.AgentMarker)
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

// maxThreads is how many review threads Fetch reads. A pull request with
// more is handed to a person rather than decided on a partial view.
const maxThreads = 100

const query = `query($owner:String!,$repo:String!,$number:Int!){
  repository(owner:$owner,name:$repo){
    pullRequest(number:$number){
      id isDraft number url title body state headRefName headRefOid baseRefName isCrossRepository mergeable mergeStateStatus
      author{login __typename}
      labels(first:50){nodes{name}}
      timelineItems(last:50,itemTypes:[LABELED_EVENT]){nodes{... on LabeledEvent{createdAt label{name}}}}
      readied: timelineItems(first:1,itemTypes:[READY_FOR_REVIEW_EVENT,CONVERT_TO_DRAFT_EVENT]){nodes{__typename}}
      reviews(last:100){nodes{author{login __typename} state submittedAt commit{oid} body comments(first:20){totalCount nodes{body}}}}
      commits(last:100){nodes{commit{oid message authoredDate}}}
      comments(last:50){nodes{databaseId author{login __typename} body createdAt updatedAt}}
      reviewThreads(first:100){totalCount nodes{
        id isResolved path line originalLine
        first: comments(first:1){nodes{...c reactions(first:20){nodes{content user{login}}}}}
        recent: comments(last:30){nodes{...c}}
      }}
    }
  }
}
fragment c on PullRequestReviewComment { databaseId author{login __typename} body createdAt updatedAt }`

type gqlComments struct {
	Nodes []gqlComment `json:"nodes"`
}

type gqlAuthor struct {
	Login string `json:"login"`
	Type  string `json:"__typename"`
}

type gqlComment struct {
	DatabaseID int64     `json:"databaseId"`
	Author     gqlAuthor `json:"author"`
	Body       string    `json:"body"`
	CreatedAt  time.Time `json:"createdAt"`
	UpdatedAt  time.Time `json:"updatedAt"`
	Reactions  struct {
		Nodes []struct {
			Content string `json:"content"`
			User    struct {
				Login string `json:"login"`
			} `json:"user"`
		} `json:"nodes"`
	} `json:"reactions"`
}

func (c gqlComment) comment() Comment {
	out := Comment{DatabaseID: c.DatabaseID, Author: c.Author.Login, AuthorType: c.Author.Type, Body: c.Body, CreatedAt: c.CreatedAt, UpdatedAt: c.UpdatedAt}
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
				ID                string    `json:"id"`
				IsDraft           bool      `json:"isDraft"`
				Number            int       `json:"number"`
				URL               string    `json:"url"`
				Title             string    `json:"title"`
				Body              string    `json:"body"`
				State             string    `json:"state"`
				HeadRefName       string    `json:"headRefName"`
				HeadRefOid        string    `json:"headRefOid"`
				BaseRefName       string    `json:"baseRefName"`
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
	pr := PR{ID: g.ID, IsDraft: g.IsDraft, WasReady: len(g.Readied.Nodes) > 0, Number: g.Number, URL: g.URL, Title: g.Title, Body: g.Body, State: g.State, Author: g.Author.Login, AuthorType: g.Author.Type,
		HeadRef: g.HeadRefName, HeadSHA: g.HeadRefOid, BaseRef: g.BaseRefName, CrossRepo: g.IsCrossRepository, Mergeable: g.Mergeable, MergeState: g.MergeStateStatus,
		ThreadsTruncated: g.ReviewThreads.TotalCount > len(g.ReviewThreads.Nodes) || g.ReviewThreads.TotalCount > maxThreads}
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
	for _, c := range g.Comments.Nodes {
		pr.Comments = append(pr.Comments, c.comment())
	}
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
				if !seen[c.DatabaseID] {
					seen[c.DatabaseID] = true
					th.Comments = append(th.Comments, c.comment())
				}
			}
		}
		pr.Threads = append(pr.Threads, th)
	}
	return pr, nil
}
