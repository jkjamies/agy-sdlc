package resolve

import (
	"fmt"
	"strings"
	"time"
)

// Human-review status values reported on HumanReview.Status.
const (
	ReviewStatusDraft            = "draft"
	ReviewStatusWaitingForReview = "waiting_for_review"
	ReviewStatusChangesRequested = "changes_requested"
	ReviewStatusUnbackedThreads  = "unbacked_threads"
	ReviewStatusNewComment       = "new_comment"
	ReviewStatusReadyToMerge     = "ready_to_merge"
)

// HumanReview summarizes human reviewer progress on an open pull request
// using structured facts only (never raw untrusted comment text).
type HumanReview struct {
	Status             string
	UnbackedThreads    int
	UnbackedThreadIDs  []string
	Approved           bool
	ReadyToMerge       bool
	ApprovedAt         time.Time
	ChangesRequestedAt time.Time
	LatestFeedbackAt   time.Time
	LatestCommentID    int64
	OwnerActivityAt    time.Time
}

// EvaluateHumanReview computes structured human-review status and activity
// timestamps for pr without retaining untrusted comment bodies.
func EvaluateHumanReview(pr PR, p Policy, d Decision) HumanReview {
	if !strings.EqualFold(pr.State, "OPEN") {
		return HumanReview{}
	}
	ownerAt := humanOwnerActivityAt(pr, p, d)
	changesRequested, changesAt := humanChangesRequested(pr, p)
	approvedAt, approved := approvalTime(pr, p)

	var unbackedCount int
	var unbackedIDs []string
	seenIDs := map[string]bool{}
	var latestFeedbackAt, latestCommentAt time.Time
	var latestCommentID int64
	var zeroTSComment bool

	for _, t := range pr.Threads {
		if t.IsResolved || len(t.Comments) == 0 {
			continue
		}
		unbacked, start := threadFeedbackScope(t, p)
		if unbacked {
			root := t.Root()
			unbackedCount++
			id := t.ID
			if id == "" && root.DatabaseID > 0 {
				id = fmt.Sprintf("comment:%d", root.DatabaseID)
			}
			if id != "" && !seenIDs[id] {
				seenIDs[id] = true
				unbackedIDs = append(unbackedIDs, id)
			}
		}
		for _, c := range t.Comments[start:] {
			if !humanReviewer(c.Author, c.AuthorType, p) {
				continue
			}
			if c.CreatedAt.After(latestFeedbackAt) {
				latestFeedbackAt = c.CreatedAt
			}
			if c.DatabaseID > latestCommentID {
				latestCommentID = c.DatabaseID
			}
			if !unbacked {
				if c.CreatedAt.After(latestCommentAt) {
					latestCommentAt = c.CreatedAt
				}
				if c.CreatedAt.IsZero() {
					zeroTSComment = true
				}
			}
		}
	}

	for _, r := range pr.Reviews {
		if !humanReviewer(r.Author, r.AuthorType, p) || agentReview(r, p) {
			continue
		}
		if strings.EqualFold(r.State, "COMMENTED") && strings.TrimSpace(r.Body) != "" {
			if r.SubmittedAt.After(latestFeedbackAt) {
				latestFeedbackAt = r.SubmittedAt
			}
			if r.SubmittedAt.After(latestCommentAt) {
				latestCommentAt = r.SubmittedAt
			}
		}
	}

	for _, c := range pr.Comments {
		if !humanReviewer(c.Author, c.AuthorType, p) || strings.TrimSpace(c.Body) == "" {
			continue
		}
		if c.CreatedAt.After(latestFeedbackAt) {
			latestFeedbackAt = c.CreatedAt
		}
		if c.CreatedAt.After(latestCommentAt) {
			latestCommentAt = c.CreatedAt
		}
		if c.DatabaseID > latestCommentID {
			latestCommentID = c.DatabaseID
		}
		if c.CreatedAt.IsZero() {
			zeroTSComment = true
		}
	}

	hasNewComment := (!latestCommentAt.IsZero() && latestCommentAt.After(ownerAt)) ||
		(latestCommentAt.IsZero() && zeroTSComment && ownerAt.IsZero())

	conflicting := strings.EqualFold(pr.Mergeable, "CONFLICTING") || strings.EqualFold(pr.Mergeable, "UNKNOWN")
	noRunning := len(checksIn(pr, p, CheckRunning)) == 0
	noFailing := len(checksIn(pr, p, CheckFailed)) == 0
	readyToMerge := !pr.IsDraft && approved && !conflicting && !d.Act && !d.Cap && noRunning && noFailing

	status := ReviewStatusWaitingForReview
	switch {
	case pr.IsDraft:
		status = ReviewStatusDraft
	case changesRequested:
		status = ReviewStatusChangesRequested
	case readyToMerge:
		status = ReviewStatusReadyToMerge
	case unbackedCount > 0:
		status = ReviewStatusUnbackedThreads
	case hasNewComment:
		status = ReviewStatusNewComment
	}

	return HumanReview{
		Status:             status,
		UnbackedThreads:    unbackedCount,
		UnbackedThreadIDs:  unbackedIDs,
		Approved:           approved,
		ReadyToMerge:       readyToMerge,
		ApprovedAt:         approvedAt,
		ChangesRequestedAt: changesAt,
		LatestFeedbackAt:   latestFeedbackAt,
		LatestCommentID:    latestCommentID,
		OwnerActivityAt:    ownerAt,
	}
}

func humanReviewer(author, authorType string, p Policy) bool {
	if authorType != "User" {
		return false
	}
	login := strings.TrimSpace(author)
	if login == "" || strings.HasSuffix(strings.ToLower(login), "[bot]") {
		return false
	}
	if sameLogin(login, p.Owner) || sameLogin(login, p.ReviewBot) || counts(login, p.Reviewers) {
		return false
	}
	return true
}

func threadFeedbackScope(t Thread, p Policy) (unbacked bool, start int) {
	if lastAgent := lastAgentReplyIndex(t, p); lastAgent >= 0 {
		return false, lastAgent + 1
	}
	if how, idx := endorsementDetail(t, p); how != "" {
		return false, idx + 1
	}
	if !humanReviewer(t.Root().Author, t.Root().AuthorType, p) {
		return false, 1
	}
	return true, 0
}

func lastAgentReplyIndex(t Thread, p Policy) int {
	last := -1
	for i, c := range t.Comments {
		if byAgent(c, p) {
			last = i
		}
	}
	return last
}

func humanOwnerActivityAt(pr PR, p Policy, d Decision) time.Time {
	last := lastOwnerActivity(pr, p)
	if d.OwnerActivityAt.After(last) {
		last = d.OwnerActivityAt
	}
	for _, c := range pr.Comments {
		for _, r := range c.Reactions {
			if sameLogin(r.User, p.Owner) && r.CreatedAt.After(last) {
				last = r.CreatedAt
			}
		}
	}
	for _, t := range pr.Threads {
		if len(t.Comments) == 0 {
			continue
		}
		for _, r := range t.Root().Reactions {
			if sameLogin(r.User, p.Owner) && r.CreatedAt.After(last) {
				last = r.CreatedAt
			}
		}
	}
	for _, c := range pr.Commits {
		if hasTrailer(c.Message, SyncTrailer) {
			continue
		}
		at := c.CommittedAt
		if at.IsZero() {
			at = c.AuthoredAt
		}
		if at.After(last) {
			last = at
		}
	}
	return last
}

func humanChangesRequested(pr PR, p Policy) (bool, time.Time) {
	if strings.EqualFold(pr.ReviewDecision, "APPROVED") {
		return false, time.Time{}
	}
	type verdict struct {
		state string
		at    time.Time
	}
	byUser := map[string]verdict{}
	var anyReqAt time.Time
	for _, r := range pr.Reviews {
		if !humanReviewer(r.Author, r.AuthorType, p) || agentReview(r, p) {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(r.Author))
		state := strings.ToUpper(r.State)
		if state == "CHANGES_REQUESTED" && r.SubmittedAt.After(anyReqAt) {
			anyReqAt = r.SubmittedAt
		}
		prev := byUser[key]
		if key == "" || r.SubmittedAt.Before(prev.at) {
			continue
		}
		if state == "APPROVED" || state == "CHANGES_REQUESTED" || state == "DISMISSED" {
			byUser[key] = verdict{state: state, at: r.SubmittedAt}
		}
	}
	var latest time.Time
	found := false
	for _, v := range byUser {
		if v.state == "CHANGES_REQUESTED" {
			found = true
			if v.at.After(latest) {
				latest = v.at
			}
		}
	}
	if strings.EqualFold(pr.ReviewDecision, "CHANGES_REQUESTED") {
		found = true
		if latest.IsZero() {
			latest = anyReqAt
		}
	}
	if found && latest.IsZero() {
		latest = time.Unix(1, 0).UTC()
	}
	return found, latest
}
