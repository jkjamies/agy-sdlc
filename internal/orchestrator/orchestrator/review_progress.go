package orchestrator

import (
	"fmt"
	"slices"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/publisher/flow"
	"github.com/jkjamies/agy-sdlc/internal/publisher/resolve"
)

func initialPublishedPRReview(draft bool) *store.PRReview {
	status := store.ReviewStatusWaitingForReview
	if draft {
		status = store.ReviewStatusDraft
	}
	return &store.PRReview{Status: status, Seeded: true}
}

func seedPRReview(hr resolve.HumanReview) *store.PRReview {
	r := &store.PRReview{
		Status:                     hr.Status,
		UnbackedThreads:            hr.UnbackedThreads,
		Approved:                   hr.Approved,
		ReadyToMerge:               hr.ReadyToMerge,
		Seeded:                     true,
		NotifiedReady:              hr.ReadyToMerge,
		NotifiedChangesRequestedAt: hr.ChangesRequestedAt,
		NotifiedFeedbackAt:         hr.LatestFeedbackAt,
		NotifiedCommentID:          hr.LatestCommentID,
		NotifiedThreadIDs:          store.MergePRReviewThreadIDs(nil, hr.UnbackedThreadIDs),
	}
	if hr.ReadyToMerge {
		r.NotifiedApprovedAt = hr.ApprovedAt
	}
	return r
}

func applyHumanReview(rec *store.Record, plan flow.Plan, now time.Time) (what, msg string, send bool) {
	hr := plan.HumanReview
	if hr.Status == "" {
		return "", "", false
	}
	if plan.MarkedReady && hr.Status == resolve.ReviewStatusDraft {
		hr.Status = resolve.ReviewStatusWaitingForReview
	}
	if rec.PRReview == nil || !rec.PRReview.Seeded {
		rec.PRReview = seedPRReview(hr)
		return "", "", false
	}
	prev := *rec.PRReview
	cur := &store.PRReview{
		Status:                     hr.Status,
		UnbackedThreads:            hr.UnbackedThreads,
		Approved:                   hr.Approved,
		ReadyToMerge:               hr.ReadyToMerge,
		Seeded:                     true,
		NotifiedReady:              prev.NotifiedReady,
		NotifiedApprovedAt:         prev.NotifiedApprovedAt,
		NotifiedChangesRequestedAt: prev.NotifiedChangesRequestedAt,
		NotifiedFeedbackAt:         prev.NotifiedFeedbackAt,
		NotifiedCommentID:          prev.NotifiedCommentID,
		NotifiedThreadIDs:          slices.Clone(prev.NotifiedThreadIDs),
	}
	if !hr.ReadyToMerge {
		cur.NotifiedReady = false
	}
	if !hr.Approved {
		cur.NotifiedApprovedAt = time.Time{}
	}

	changesEvent := !hr.ChangesRequestedAt.IsZero() && hr.ChangesRequestedAt.After(prev.NotifiedChangesRequestedAt)
	readyEvent := hr.ReadyToMerge && !cur.NotifiedReady
	newThread := hasNewUnbackedThread(hr.UnbackedThreadIDs, prev.NotifiedThreadIDs)
	newComment := isNewHumanFeedback(hr, prev)
	feedbackEvent := newThread || newComment

	if hr.ChangesRequestedAt.After(cur.NotifiedChangesRequestedAt) {
		cur.NotifiedChangesRequestedAt = hr.ChangesRequestedAt
	}
	if hr.ReadyToMerge {
		cur.NotifiedReady = true
		if hr.ApprovedAt.After(cur.NotifiedApprovedAt) {
			cur.NotifiedApprovedAt = hr.ApprovedAt
		}
	}
	if hr.LatestFeedbackAt.After(cur.NotifiedFeedbackAt) {
		cur.NotifiedFeedbackAt = hr.LatestFeedbackAt
	}
	if hr.LatestCommentID > cur.NotifiedCommentID {
		cur.NotifiedCommentID = hr.LatestCommentID
	}
	cur.NotifiedThreadIDs = store.MergePRReviewThreadIDs(cur.NotifiedThreadIDs, hr.UnbackedThreadIDs)
	rec.PRReview = cur

	var remark string
	switch {
	case changesEvent:
		what, msg, remark = changesRequestedAlert(hr.UnbackedThreads)
	case readyEvent:
		what, msg, remark = readyToMergeAlert()
	case feedbackEvent:
		what, msg, remark = feedbackAlert(hr.UnbackedThreads)
	default:
		return "", "", false
	}
	rec.Remark(remark, now)
	return what, msg, true
}

func hasNewUnbackedThread(current, seen []string) bool {
	for _, id := range current {
		if id != "" && !slices.Contains(seen, id) {
			return true
		}
	}
	return false
}

func isNewHumanFeedback(hr resolve.HumanReview, prev store.PRReview) bool {
	if !hr.LatestFeedbackAt.IsZero() {
		return hr.LatestFeedbackAt.After(prev.NotifiedFeedbackAt) && hr.LatestFeedbackAt.After(hr.OwnerActivityAt)
	}
	return hr.LatestCommentID > 0 && hr.LatestCommentID > prev.NotifiedCommentID && hr.OwnerActivityAt.IsZero()
}

func readyToMergeAlert() (what, msg, remark string) {
	return "is ready to merge", "Approved, checks green, and ready to merge.", "human review: approved and ready to merge"
}

func changesRequestedAlert(unbacked int) (what, msg, remark string) {
	switch unbacked {
	case 0:
		return "has changes requested", "A reviewer requested changes on the pull request.", "human review: changes requested"
	case 1:
		return "has changes requested", "A reviewer requested changes (1 unbacked thread).", "human review: changes requested (1 unbacked thread)"
	default:
		return "has changes requested",
			fmt.Sprintf("A reviewer requested changes (%d unbacked threads).", unbacked),
			fmt.Sprintf("human review: changes requested (%d unbacked threads)", unbacked)
	}
}

func feedbackAlert(unbacked int) (what, msg, remark string) {
	switch unbacked {
	case 0:
		return "has new review feedback", "A reviewer left a new comment on the pull request.", "human review: new comment"
	case 1:
		return "has new review feedback", "1 unbacked review thread waiting for your 👍, ❤️, or reply.", "human review: 1 unbacked thread"
	default:
		return "has new review feedback",
			fmt.Sprintf("%d unbacked review threads waiting for your 👍, ❤️, or reply.", unbacked),
			fmt.Sprintf("human review: %d unbacked threads", unbacked)
	}
}
