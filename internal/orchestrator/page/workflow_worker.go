package page

import (
	"fmt"
	"slices"
	"strings"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

func deriveWorkerStages(ctx workflowCtx) map[string]WorkflowStage {
	row := ctx.row
	out := map[string]WorkflowStage{
		"agent":  {State: StageTodo, Caption: "pending"},
		"checks": {State: StageTodo, Caption: "pending"},
		"review": {State: StageTodo, Caption: "pending"},
	}
	if !ctx.workerReached {
		return out
	}
	if row.State == store.Queued || row.State == store.Fixing {
		if row.LiveRun != nil {
			p := row.LiveRun
			switch p.Stage {
			case string(task.StageChecks):
				out["agent"] = WorkflowStage{State: StageDone, Caption: roundCaption(p.Round)}
				out["checks"] = WorkflowStage{State: StageActive, Caption: liveChecksCaption(p)}
				if liveReviewRan(p) {
					out["review"] = WorkflowStage{State: StageDone, Caption: liveReviewDoneCaption(p)}
				}
			case string(task.StageReview):
				out["agent"] = WorkflowStage{State: StageDone, Caption: roundCaption(p.Round)}
				out["checks"] = WorkflowStage{State: StageDone, Caption: liveChecksDoneCaption(p)}
				out["review"] = WorkflowStage{State: StageActive, Caption: liveReviewCaption(p)}
			case string(task.StageVerify):
				out["agent"] = WorkflowStage{State: StageDone, Caption: roundCaption(p.Round)}
				out["checks"] = WorkflowStage{State: StageDone, Caption: liveChecksDoneCaption(p)}
				if liveReviewRan(p) {
					out["review"] = WorkflowStage{State: StageDone, Caption: liveReviewDoneCaption(p)}
				} else {
					out["review"] = WorkflowStage{State: StageSkipped, Caption: "skipped"}
				}
			default:
				out["agent"] = WorkflowStage{State: StageActive, Caption: liveAgentCaption(p)}
				if liveReviewRan(p) {
					out["review"] = WorkflowStage{State: StageDone, Caption: liveReviewDoneCaption(p)}
				}
			}
			return out
		}
		if row.Done {
			return deriveDoneWorkerStages(row, ctx.left, out)
		}
		out["agent"] = WorkflowStage{State: StageActive, Caption: queuedWorkerCaption(row)}
		return out
	}

	publishable := hasPublishableRun(ctx.lastRun, ctx.hasWorker, ctx.left) && lastRoundFailed(ctx.left) == ""
	noWorkerFallback := !ctx.hasWorker && ctx.left == nil && !containsAnyLower(row.Reason, "spend cap", "left the queue", "cancelled", "paused", "fix round failed")
	settledOK := row.State == store.Merged ||
		(row.State == store.Verified && (publishable || noWorkerFallback)) ||
		(row.State == store.Published && (noWorkerFallback || (publishable && !containsAnyLower(row.Reason, "fix round failed", "left the queue"))))
	if !settledOK && row.PR > 0 && publishable && !containsAnyLower(row.Reason, "fix round failed", "fix round", "left the queue") {
		settledOK = true
	}
	if settledOK {
		if !ctx.hasWorker && ctx.left == nil {
			skipCap := "no worker run"
			if ctx.isAdoptedPR {
				skipCap = "adopted PR"
			}
			out["agent"] = WorkflowStage{State: StageSkipped, Caption: skipCap}
			out["checks"] = WorkflowStage{State: StageSkipped, Caption: skipCap}
			out["review"] = WorkflowStage{State: StageSkipped, Caption: skipCap}
			return out
		}
		out["agent"] = WorkflowStage{State: StageDone, Caption: finishedAgentCaption(ctx.lastRun, ctx.hasWorker, ctx.left)}
		out["checks"] = WorkflowStage{State: StageDone, Caption: finishedChecksCaption(ctx.left)}
		if capText := skippedReviewCaption(row, ctx.lastRun, ctx.hasWorker, ctx.left); capText != "" {
			out["review"] = WorkflowStage{State: StageSkipped, Caption: capText}
		} else {
			out["review"] = WorkflowStage{State: StageDone, Caption: doneReviewCaption(row, ctx.lastRun, ctx.hasWorker, ctx.left)}
		}
		return out
	}

	// Stopped in Waiting / Closed / Dropped or failed fix round in Published.
	tone := waitTone(row.State)
	if row.State == store.Published {
		tone = "fail"
	}
	if !ctx.hasWorker && ctx.left == nil && containsAnyLower(row.Reason, "spend cap", "left the queue", "cancelled", "paused") {
		out["agent"] = WorkflowStage{State: StageNeed, Tone: tone, Caption: stoppedAgentCaption(row)}
		return out
	}
	switch {
	case stoppedAtWorkerChecks(row, ctx.left):
		out["agent"] = WorkflowStage{State: StageDone, Caption: finishedAgentCaption(ctx.lastRun, ctx.hasWorker, ctx.left)}
		out["checks"] = WorkflowStage{State: StageNeed, Tone: tone, Caption: stoppedChecksCaption(row, ctx.left)}
	case stoppedAtWorkerReview(row, ctx.left):
		out["agent"] = WorkflowStage{State: StageDone, Caption: finishedAgentCaption(ctx.lastRun, ctx.hasWorker, ctx.left)}
		out["checks"] = WorkflowStage{State: StageDone, Caption: finishedChecksCaption(ctx.left)}
		out["review"] = WorkflowStage{State: StageNeed, Tone: tone, Caption: stoppedReviewCaption(row)}
	default:
		out["agent"] = WorkflowStage{State: StageNeed, Tone: tone, Caption: stoppedAgentCaption(row)}
	}
	return out
}

func doneLeftMatchesAttempt(row Row, l RunLeft) bool {
	if !row.Task.Issued.IsZero() {
		if !l.FinishedAt.IsZero() && l.FinishedAt.Before(row.Task.Issued) {
			return false
		}
		if !l.StartedAt.IsZero() && l.StartedAt.Before(row.Task.Issued) {
			return false
		}
		if !l.FinishedAt.IsZero() || !l.StartedAt.IsZero() {
			return true
		}
	}
	return !row.Task.Resume || (hasPublishableRun(store.Run{}, false, &l) && lastRoundFailed(&l) == "")
}

func doneRunLeft(row Row, left *RunLeft) *RunLeft {
	if left == nil {
		return nil
	}
	if row.DoneTaskID != "" && left.TaskID != "" && !strings.EqualFold(left.TaskID, row.DoneTaskID) {
		return nil
	}
	if !doneLeftMatchesAttempt(row, *left) {
		return nil
	}
	return left
}

func doneRunPublishable(row Row, left *RunLeft) bool {
	dl := doneRunLeft(row, left)
	return dl != nil && hasPublishableRun(store.Run{}, false, dl) && lastRoundFailed(dl) == ""
}

func donePendingStage(spinning bool) WorkflowStage {
	if spinning {
		return WorkflowStage{State: StageActive, Caption: "finishing"}
	}
	return WorkflowStage{State: StageTodo, Caption: "finished"}
}

func deriveDoneWorkerStages(row Row, left *RunLeft, out map[string]WorkflowStage) map[string]WorkflowStage {
	dl := doneRunLeft(row, left)
	if doneRunPublishable(row, dl) {
		out["agent"] = WorkflowStage{State: StageDone, Caption: finishedAgentCaption(store.Run{}, false, dl)}
		out["checks"] = WorkflowStage{State: StageDone, Caption: finishedChecksCaption(dl)}
		if capText := skippedReviewCaption(row, store.Run{}, false, dl); capText != "" {
			out["review"] = WorkflowStage{State: StageSkipped, Caption: capText}
		} else {
			out["review"] = WorkflowStage{State: StageDone, Caption: doneReviewCaption(row, store.Run{}, false, dl)}
		}
		return out
	}
	if dl == nil {
		out["agent"] = donePendingStage(row.Spinning)
		return out
	}
	reasonRow := row
	if dl.Reason != "" {
		reasonRow.Reason = dl.Reason
	}
	var lastReview *LeftReview
	if n := len(dl.Rounds); n > 0 {
		lastReview = dl.Rounds[n-1].Review
	}
	switch {
	case stoppedAtWorkerReview(reasonRow, dl) || lastReview != nil:
		out["agent"] = WorkflowStage{State: StageDone, Caption: finishedAgentCaption(store.Run{}, false, dl)}
		out["checks"] = WorkflowStage{State: StageDone, Caption: finishedChecksCaption(dl)}
		out["review"] = donePendingStage(row.Spinning)
	case stoppedAtWorkerChecks(reasonRow, dl) || len(lastRoundChecks(dl)) > 0:
		out["agent"] = WorkflowStage{State: StageDone, Caption: finishedAgentCaption(store.Run{}, false, dl)}
		out["checks"] = donePendingStage(row.Spinning)
	default:
		out["agent"] = donePendingStage(row.Spinning)
	}
	return out
}

func hasPlan(row Row, runs []store.Run) bool {
	return row.Plan != "" || len(row.Questions) > 0 || hasStageRun(runs, store.StagePlan)
}

func isLiveStage(stage string, names ...string) bool {
	low := strings.ToLower(strings.TrimSpace(stage))
	return slices.Contains(names, low)
}

func livePlanCaption(pp *PlanProgress, fallback string) string {
	if pp.StepIndex != nil && pp.StepTool != "" {
		return fmt.Sprintf("step %d · %s", *pp.StepIndex, short(18, pp.StepTool))
	}
	if pp.StepIndex != nil {
		return fmt.Sprintf("step %d", *pp.StepIndex)
	}
	if pp.StepBreadcrumb != "" {
		return short(26, pp.StepBreadcrumb)
	}
	if pp.StepTool != "" {
		return short(24, pp.StepTool)
	}
	if pp.Stage != "" {
		return short(20, pp.Stage)
	}
	return fallback
}

func waitModelOrRun(row Row, fallback string) string {
	if row.ModelWaiting {
		return "model slot"
	}
	return fallback
}

func waitTone(s store.State) string {
	if s == store.Declined || s == store.Closed || s == store.Dropped {
		return "fail"
	}
	return "need"
}

func routeStopCaption(s store.State) string {
	switch s {
	case store.Closed:
		return "closed"
	case store.Dropped:
		return "dropped"
	default:
		return "needs repo"
	}
}

func preStopCaption(row Row, fallback string) string {
	switch row.State {
	case store.Closed:
		return "closed"
	case store.Dropped:
		return "dropped"
	}
	return short(28, fallback)
}

func stoppedAtPreStage(row Row, recent []store.Event, runs []store.Run) string {
	if row.Ticket.Repo == "" {
		return store.StageRoute
	}
	restartedFound := false
	for i := len(recent) - 1; i >= 0; i-- {
		e := recent[i]
		if e.From == store.Approval && e.To == store.Found {
			restartedFound = true
			break
		}
		for _, s := range []store.State{e.To, e.From} {
			switch s {
			case store.Approval, store.Planned:
				return "approval"
			case store.Triaged:
				return store.StagePlan
			}
		}
	}
	if containsAnyLower(row.Reason, "while planning", "planning") {
		return store.StagePlan
	}
	if containsAnyLower(row.Reason, "approval", "replanned", "waited for approval") {
		return "approval"
	}
	if !restartedFound && latestStageName(runs) == store.StagePlan {
		return store.StagePlan
	}
	return store.StageTriage
}

func triageCaption(row Row) string {
	if row.Kind != "" && row.Risk != "" {
		return short(26, row.Kind+" · "+row.Risk)
	}
	if row.Kind != "" {
		return short(20, row.Kind)
	}
	return "workable"
}

func planCaption(row Row) string {
	if n := len(row.Questions); n > 0 {
		if n == 1 {
			return "1 question"
		}
		return fmt.Sprintf("%d questions", n)
	}
	return "planned"
}

func approvalCaption(row Row) string {
	if n := len(row.Questions); n > 0 {
		return fmt.Sprintf("%d Q · Approve / Replan", n)
	}
	return "Approve / Replan"
}

func roundCaption(round int) string {
	if round > 0 {
		return fmt.Sprintf("round %d", round)
	}
	return "ran"
}

func liveAgentCaption(p *RunProgress) string {
	switch p.Stage {
	case string(task.StageCloning):
		return "cloning repo"
	case string(task.StageSetup):
		if p.CheckTotal > 0 {
			return fmt.Sprintf("setup %d/%d", p.CheckIndex, p.CheckTotal)
		}
		return "setup"
	}
	if p.StepIndex != nil && p.StepTool != "" {
		return fmt.Sprintf("step %d · %s", *p.StepIndex, short(18, p.StepTool))
	}
	if p.StepIndex != nil {
		return fmt.Sprintf("step %d", *p.StepIndex)
	}
	if p.StepBreadcrumb != "" {
		return short(26, p.StepBreadcrumb)
	}
	if p.AgentReason != "" {
		return short(26, p.AgentReason)
	}
	return roundCaption(max(p.Round, 1))
}

func liveChecksCaption(p *RunProgress) string {
	round := max(p.Round, 1)
	if p.CurrentCheck != "" && p.CheckTotal > 0 {
		return fmt.Sprintf("round %d · %d/%d %s", round, p.CheckIndex, p.CheckTotal, short(14, p.CurrentCheck))
	}
	if p.CurrentCheck != "" {
		return fmt.Sprintf("round %d · %s", round, short(18, p.CurrentCheck))
	}
	return fmt.Sprintf("round %d · running", round)
}

func liveChecksDoneCaption(p *RunProgress) string {
	if n := len(p.RoundChecks); n > 0 {
		passed := 0
		for _, c := range p.RoundChecks {
			if c.OK {
				passed++
			}
		}
		return fmt.Sprintf("%d/%d passed", passed, n)
	}
	return "passed"
}

func liveReviewCaption(p *RunProgress) string {
	if p.RateLimitWait != "" {
		return short(24, p.RateLimitWait)
	}
	if p.ReviewAttempt > 0 {
		return fmt.Sprintf("review #%d", p.ReviewAttempt)
	}
	return "reviewing"
}

func liveReviewRan(p *RunProgress) bool {
	if p == nil {
		return false
	}
	for _, r := range p.Rounds {
		if r.Review != nil && r.Review.Incomplete == "" {
			return true
		}
	}
	return p.ReviewsUsed > 0
}

func liveReviewDoneCaption(p *RunProgress) string {
	for i := len(p.Rounds) - 1; i >= 0; i-- {
		if r := p.Rounds[i].Review; r != nil && r.Incomplete == "" {
			if r.Clean {
				return "clean"
			}
			return "findings"
		}
	}
	return "reviewed"
}

func doneReviewCaption(row Row, lastRun store.Run, hasWorker bool, left *RunLeft) string {
	if containsAnyLower(row.Reason, "bypassed") || (left != nil && containsAnyLower(left.Reason, "bypassed")) {
		return "bypassed findings"
	}
	if left != nil && len(left.Rounds) > 0 {
		lastVerdict := left.Rounds[len(left.Rounds)-1].Verdict
		if countRoundReviewFixes(left.Rounds, false, 0) > 0 && lastVerdict != "clean after finding triage" {
			return "fixed"
		}
		if containsAnyLower(lastVerdict, "fixed after review") || containsAnyLower(left.Reason, "addressing coderabbit cli findings", "post-fix adversarial agy audit was clean") {
			return "fixed"
		}
	} else if containsAnyLower(row.Reason, "addressing coderabbit cli findings", "post-fix adversarial agy audit was clean") || (hasWorker && lastRun.ReviewFixed && lastRun.ReviewStats.Accepted > 0) {
		return "fixed"
	}
	return "clean"
}

func queuedWorkerCaption(row Row) string {
	if row.Running {
		return "running"
	}
	if row.Waiting > 0 {
		return fmt.Sprintf("queued #%d", row.Waiting)
	}
	if row.RetryIn != "" {
		return "retrying in " + row.RetryIn
	}
	return "queued"
}

func finishedAgentCaption(lastRun store.Run, hasWorker bool, left *RunLeft) string {
	rounds := 0
	if left != nil && len(left.Rounds) > 0 {
		rounds = len(left.Rounds)
	} else if hasWorker && lastRun.Rounds > 0 {
		rounds = lastRun.Rounds
	}
	if rounds == 1 {
		return "1 round"
	}
	if rounds > 1 {
		return fmt.Sprintf("%d rounds", rounds)
	}
	return "edited"
}

func finishedChecksCaption(left *RunLeft) string {
	checks := lastRoundChecks(left)
	if len(checks) == 0 {
		return "passed"
	}
	passed := 0
	for _, c := range checks {
		if c.OK {
			passed++
		}
	}
	return fmt.Sprintf("%d/%d passed", passed, len(checks))
}

func hasPublishableRun(lastRun store.Run, hasWorker bool, left *RunLeft) bool {
	if left != nil && left.Outcome != "" {
		return left.Outcome == string(task.ReadyForPR) || left.Outcome == string(task.Unreviewed)
	}
	if hasWorker {
		return lastRun.Outcome == string(task.ReadyForPR) || lastRun.Outcome == string(task.Unreviewed)
	}
	return false
}

func isUnreviewedRun(lastRun store.Run, hasWorker bool, left *RunLeft) bool {
	if left != nil && left.Outcome != "" {
		return left.Outcome == string(task.Unreviewed)
	}
	if hasWorker {
		return lastRun.Outcome == string(task.Unreviewed)
	}
	return false
}

func skippedReviewCaption(row Row, lastRun store.Run, hasWorker bool, left *RunLeft) string {
	if isUnreviewedRun(lastRun, hasWorker, left) {
		return "unreviewed"
	}
	var lastVerdict, leftReason string
	if left != nil {
		switch left.ReviewSkippedReason {
		case task.ReviewSkippedLowRisk:
			return "low risk"
		case task.ReviewSkippedResolve:
			return "PR fix round"
		}
		leftReason = left.Reason
		for _, round := range left.Rounds {
			if round.Review != nil {
				return ""
			}
		}
		if len(left.Rounds) > 0 {
			lastVerdict = left.Rounds[len(left.Rounds)-1].Verdict
		}
	}
	if (left == nil || len(left.Rounds) == 0) && hasWorker && lastRun.ReviewStats.CLIReviews > 0 {
		return ""
	}
	texts := []string{row.Reason, lastVerdict, leftReason}
	for _, tc := range []struct {
		caption string
		subs    []string
	}{
		{"clean merge", []string{"clean 3-way merge", "clean merge"}},
		{"no diff", []string{"without changing anything", "without a change"}},
		{"low risk", []string{"low-risk", "low risk"}},
		{"PR fix round", []string{"pr fix round"}},
	} {
		for _, text := range texts {
			if containsAnyLower(text, tc.subs...) {
				return tc.caption
			}
		}
	}
	if left == nil && hasWorker && lastRun.ReviewStats.CLIReviews == 0 {
		if row.Task.Kind == task.KindResolve {
			return "PR fix round"
		}
		risk := row.Task.Risk
		if risk == "" && lastRun.Stage != store.StageFix {
			risk = row.Risk
		}
		if !row.Task.NoPR && strings.EqualFold(strings.TrimSpace(risk), task.RiskLow) {
			return "low risk"
		}
		return "0 reviews"
	}
	return ""
}

func stoppedAtWorkerChecks(row Row, left *RunLeft) bool {
	if lastRoundFailed(left) != "" {
		return true
	}
	return containsAnyLower(row.Reason, "failed check", "check-fix rounds", "symlinks", "credential", "unresolved conflict", "conflict markers", "failed setup")
}

func stoppedAtWorkerReview(row Row, left *RunLeft) bool {
	if containsAnyLower(row.Reason, "tree changed during review", "tree changed while coderabbit", "while the coderabbit", "while adversarial agy", "while the adversarial agy", "findings left unaddressed", "coderabbit findings unaddressed", "adversarial agy findings unaddressed", "bypassed blocking coderabbit findings", "bypassed blocking adversarial agy findings", "post-fix adversarial agy audit still found", "reverted its post-review changes") {
		return true
	}
	if left != nil && len(left.Rounds) > 0 {
		last := left.Rounds[len(left.Rounds)-1]
		if last.Review != nil && !last.Review.Clean && last.Review.Incomplete == "" {
			return true
		}
		if containsAnyLower(last.Verdict, "findings left unaddressed", "tree changed during review", "bypassed blocking findings", "post-fix audit found") {
			return true
		}
	}
	return false
}

func stoppedChecksCaption(row Row, left *RunLeft) string {
	base := "checks failed"
	switch failed := lastRoundFailed(left); {
	case failed != "":
		base = short(14, failed) + " failed"
	case containsAnyLower(row.Reason, "credential"):
		base = "credential"
	case containsAnyLower(row.Reason, "symlink"):
		base = "symlinks"
	case containsAnyLower(row.Reason, "conflict"):
		base = "conflicts"
	}
	if row.Can(ActionContinue) {
		return base + " · Continue"
	}
	return base
}

func stoppedReviewCaption(row Row) string {
	base := "review findings"
	if row.Can(ActionContinue) {
		return base + " · Continue"
	}
	return base
}

func stoppedAgentCaption(row Row) string {
	base := "needs you"
	switch {
	case row.State == store.Closed:
		base = "closed"
	case row.State == store.Dropped:
		base = "dropped"
	case containsAnyLower(row.Reason, "spend cap"):
		base = "spend cap"
	case containsAnyLower(row.Reason, "blocked"):
		base = "blocked"
	case containsAnyLower(row.Reason, "time budget"):
		base = "time spent"
	case containsAnyLower(row.Reason, "protected path"):
		base = "protected path"
	case containsAnyLower(row.Reason, "paused with saved checkpoint preserved"):
		base = "checkpoint kept"
	case containsAnyLower(row.Reason, "paused"):
		base = "paused"
	case containsAnyLower(row.Reason, "cancelled"):
		base = "cancelled"
	case containsAnyLower(row.Reason, "left the queue"):
		base = "left queue"
	case containsAnyLower(row.Reason, "failed"):
		base = "failed"
	case row.State == store.Published:
		base = "failed"
	}
	if row.Can(ActionContinue) {
		return base + " · Continue"
	}
	return base
}

func prOpenCaption(row Row) string {
	if row.PR <= 0 {
		return "open"
	}
	if containsAnyLower(row.Reason, "draft", "unreviewed", "bypassed") {
		return fmt.Sprintf("#%d · draft", row.PR)
	}
	return fmt.Sprintf("#%d · open", row.PR)
}
