package resolve

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Root is the comment that started the thread, which replies go through.
func (t Thread) Root() Comment {
	if len(t.Comments) == 0 {
		return Comment{}
	}
	return t.Comments[0]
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

var casualRemarks = map[string]bool{
	"lgtm": true, "looks good": true, "looks good to me": true,
	"looks great": true, "looks great to me": true, "sgtm": true,
	"sounds good": true, "sounds good to me": true, "good to go": true,
	"gtg": true, "ship it": true, "shipit": true, "approved": true,
	"approve": true, "ack": true, "ok": true, "okay": true, "cool": true,
	"nice": true, "great": true, "awesome": true, "thanks": true,
	"thank you": true, "thx": true, "ty": true, "merging": true,
	"merging now": true, "+1": true, ":+1:": true, ":lgtm:": true,
	":shipit:": true, ":tada:": true, ":rocket:": true, ":white_check_mark:": true,
}

var ackEmojiTokens = []string{"👍", "❤️", "❤", "🚀", "✅", "🎉", "🙌", "👏", "💯", "🔥", "👌", "🙏"}

func isCasualOwnerRemark(trimmed string) bool {
	if strings.ContainsAny(trimmed, "\r\n") || strings.Contains(trimmed, "?") {
		return false
	}
	s := strings.Join(strings.Fields(strings.ToLower(trimmed)), " ")
	hadEmoji := false
	for {
		s = strings.TrimRight(s, " \t!.,")
		matched := false
		for _, tok := range ackEmojiTokens {
			if strings.HasSuffix(s, tok) {
				s = strings.TrimSuffix(s, tok)
				hadEmoji, matched = true, true
				break
			}
		}
		if !matched {
			break
		}
	}
	if s == "" {
		return hadEmoji
	}
	return casualRemarks[s]
}

func ownerConversationComment(c Comment, p Policy) bool {
	unedited := !c.Edited && !c.CreatedAt.IsZero() && c.UpdatedAt.Equal(c.CreatedAt)
	if c.DatabaseID <= 0 || !byOwner(c, p) || !unedited {
		return false
	}
	trimmed := strings.TrimSpace(c.Body)
	if trimmed == "" || isSyncCommand(c.Body) || isStandaloneSyncText(c.Body) || isCasualOwnerRemark(trimmed) {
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

func hasHeaderMarkerPrefix(body, agentMarker, prefix string) bool {
	header, _, ok := strings.Cut(body, agentMarker)
	if !ok {
		return false
	}
	for _, line := range strings.Split(header, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, prefix) && strings.HasSuffix(trimmed, " -->") {
			return true
		}
	}
	return false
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
	how, _ := endorsementDetail(t, p)
	return how
}

func endorsementDetail(t Thread, p Policy) (string, int) {
	if len(t.Comments) == 0 {
		return "", -1
	}
	root := t.Root()
	for _, r := range root.Reactions {
		if sameLogin(r.User, p.Owner) {
			switch r.Content {
			case "THUMBS_UP":
				return "the owner reacted 👍 to it", 0
			case "HEART":
				return "the owner reacted ❤️ to it", 0
			}
		}
	}
	teammate := counts(root.Author, p.Teammates)
	for i := 1; i < len(t.Comments); i++ {
		c := t.Comments[i]
		switch {
		case c.AuthorType == "User" && sameLogin(c.Author, p.Owner) && !byAgent(c, p):
			return "the owner replied in this thread", i
		case teammate && p.ReviewBot != "" && byBot(c, p.ReviewBot):
			return "CodeRabbit replied in this thread", i
		}
	}
	return "", -1
}

func isBotReviewer(c Comment, p Policy) bool {
	return c.AuthorType == "Bot" && !sameLogin(c.Author, p.Owner) && counts(c.Author, p.Reviewers)
}

func ownerEndorsed(t Thread, p Policy) bool {
	for _, r := range t.Root().Reactions {
		if sameLogin(r.User, p.Owner) && (r.Content == "THUMBS_UP" || r.Content == "HEART") {
			return true
		}
	}
	for _, c := range t.Comments[1:] {
		if c.AuthorType == "User" && sameLogin(c.Author, p.Owner) && !byAgent(c, p) {
			return true
		}
	}
	return false
}

func skipBotThread(t Thread, p Policy) bool {
	root := t.Root()
	if !isBotReviewer(root, p) {
		return false
	}
	rank := botSeverityRank(root.Body)
	minRank := minSeverityRank(p.MinBotSeverity)
	belowFloor := minRank > 0 && rank > 0 && rank < minRank
	if !belowFloor && !isBotQuestion(root.Body, rank) {
		return false
	}
	return !ownerEndorsed(t, p)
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
