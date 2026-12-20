package resolve

import (
	"fmt"
	"strings"
	"time"
)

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
	threads := pendingThreads(pr, p)
	failing := failingChecks(pr, p)
	comments := pendingOwnerComments(pr, p)
	hasWork := len(threads) > 0 || len(failing) > 0 || len(comments) > 0
	rounds, total, _ := countRounds(pr, ownerAt)
	baseSeq := max(p.RoundSeq, total)
	syncID := ownerSyncComment(pr, p)
	if strings.EqualFold(pr.Mergeable, "CONFLICTING") {
		return decideConflict(pr, p, ownerAt, threads, failing, comments, rounds, baseSeq, syncID, labeled)
	}
	if !hasWork {
		return decideIdle(pr, p, baseSeq, syncID, labeled)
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

func pendingThreads(pr PR, p Policy) []Thread {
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
		} else if skipBotThread(t, p) {
			continue
		}
		if pending := pendingAsks(t, p, askers); len(pending) > 0 {
			t.Pending = pending
			threads = append(threads, t)
		}
	}
	return threads
}

func decideConflict(pr PR, p Policy, ownerAt time.Time, threads []Thread, failing []Check, comments []Comment, rounds, baseSeq int, syncID int64, labeled bool) Decision {
	if pr.BaseSHA == "" || pr.BaseSHA == pr.HeadSHA {
		return Decision{Reason: "waiting for " + pr.BaseRef + " base commit before resolving conflicts"}
	}
	if pr.BaseSHA == p.SyncedBase {
		return Decision{Reason: "already synced with " + pr.BaseRef + " at " + short(pr.BaseSHA)}
	}
	hasWork := len(threads) > 0 || len(failing) > 0 || len(comments) > 0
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

func decideIdle(pr PR, p Policy, baseSeq int, syncID int64, labeled bool) Decision {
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
	return decideReady(pr, p, labeled)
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
		if !humanReviewer(r.Author, r.AuthorType, p) || agentReview(r, p) {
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
			Unlabel:   labeled,
			Reason:    fmt.Sprintf("check wait expired after %d minutes on %s (still running: %s); marking ready for review", int(p.CheckGrace.Minutes()), head, checkNames(running)),
		}
	}
	return Decision{MarkReady: true, Unlabel: labeled, Reason: "checks settled on " + head + "; marking ready for review"}
}

// decideReady decides about a ready pull request with nothing left to fix:
// ask CodeRabbit to review each unreviewed non-clean-merge head (and verify
// once per pull request on medium/high risk before Step 2 handoff), wait for
// CodeRabbit review and checks to settle, and then trigger Step 2 reviewer
// handoff once.
func decideReady(pr PR, p Policy, labeled bool) Decision {
	head := short(pr.HeadSHA)
	handedOff := readyHandedOff(pr, p)
	state, at := reviewPending, time.Time{}
	if p.ReviewBot != "" {
		state, at = reviewOf(pr, p.ReviewBot)
	}
	if d, ok := ask(pr, p, state != reviewDone, handedOff); ok {
		d.Unlabel = labeled
		return d
	}
	if handedOff {
		return Decision{Unlabel: labeled, Reason: "no unanswered threads from the reviewers that count"}
	}
	finish := func(reason, note string) Decision {
		checkSince := p.HeadSeen
		if p.ReadyAt.After(checkSince) {
			checkSince = p.ReadyAt
		}
		if running := checksIn(pr, p, CheckRunning); len(running) > 0 {
			if p.HeadSeen.IsZero() || p.Now.Sub(checkSince) < p.CheckGrace {
				return Decision{Unlabel: labeled, Reason: "waiting for its checks on " + head + " to finish: " + checkNames(running)}
			}
			note += fmt.Sprintf(" Checks still running after %d minutes: %s.", int(p.CheckGrace.Minutes()), checkNames(running))
		}
		return Decision{HandOffReview: true, Unlabel: labeled, Reason: reason, Note: note}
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
		return Decision{Unlabel: labeled, Reason: "CodeRabbit just reviewed " + head + "; waiting for its threads to land"}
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
		return Decision{Unlabel: labeled, Reason: reason}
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
		if _, ok := postedAt(pr, p, p.ReadyMarkerPrefix, true); ok {
			return true
		}
	}
	if p.ReadyMarker != "" {
		if _, ok := postedAt(pr, p, p.ReadyMarker, false); ok {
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
	return postedAt(pr, p, p.AskMarker, false)
}

// whenVerifyAsked reports whether the review bot was already asked to verify
// the pull request, and when: by the publisher's record of making it, or by
// any prior agent comment carrying VerifyMarkerPrefix (or VerifyMarker).
func whenVerifyAsked(pr PR, p Policy) (time.Time, bool) {
	if !p.VerifyAskedAt.IsZero() {
		return p.VerifyAskedAt, true
	}
	if p.VerifyMarkerPrefix != "" {
		return postedAt(pr, p, p.VerifyMarkerPrefix, true)
	}
	return postedAt(pr, p, p.VerifyMarker, false)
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

// postedAt reports whether an unedited agent comment carried marker on its own
// header line before AgentMarker, and when it first did.
func postedAt(pr PR, p Policy, marker string, prefix bool) (time.Time, bool) {
	if marker == "" || p.AgentMarker == "" {
		return time.Time{}, false
	}
	var first time.Time
	found := false
	for _, c := range pr.Comments {
		unedited := !c.Edited && (c.CreatedAt.IsZero() || c.UpdatedAt.IsZero() || c.UpdatedAt.Equal(c.CreatedAt))
		if !unedited || !byAgent(c, p) {
			continue
		}
		matched := false
		if prefix {
			matched = hasHeaderMarkerPrefix(c.Body, p.AgentMarker, marker)
		} else {
			matched = hasHeaderMarker(c.Body, p.AgentMarker, marker)
		}
		if matched && (!found || c.CreatedAt.Before(first)) {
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
