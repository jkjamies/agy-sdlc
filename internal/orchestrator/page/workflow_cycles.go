package page

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

func deriveWorkflowCycles(ctx workflowCtx) []WorkflowCycle {
	out := make([]WorkflowCycle, 0, len(workflowCycleSpecs))
	for _, spec := range workflowCycleSpecs {
		var c WorkflowCycle
		switch spec.id {
		case "replan":
			c = deriveReplanCycle(spec, ctx)
		case "check-fix":
			c = deriveCheckFixCycle(spec, ctx)
		case "review-fix":
			c = deriveReviewFixCycle(spec, ctx)
		case "pr-fix":
			c = derivePRFixCycle(spec, ctx)
		}
		out = append(out, c)
	}
	return out
}

func deriveReplanCycle(spec workflowCycleSpec, ctx workflowCtx) WorkflowCycle {
	row := ctx.row
	recentReplans := 0
	for _, e := range ctx.recent {
		if e.From == store.Approval && (e.To == store.Triaged || e.To == store.Found) {
			recentReplans++
		}
	}
	n := max(row.Replans, len(row.Discussion), recentReplans)
	warn := row.State == store.Waiting && containsAnyLower(row.Reason, "replanned", "times while planning", "times while it waited for approval", "times before continuing", "times before retrying")
	if warn && n == 0 {
		n = 1
	}
	active := n > 0 && (row.State == store.Triaged || (row.State == store.Found && visitedState(ctx.recent, store.Approval)))
	state := CycleUnused
	badge := "replan 0"
	switch {
	case warn:
		state = CycleWarn
		badge = fmt.Sprintf("! replan ×%d", n)
	case active:
		state = CycleActive
		badge = fmt.Sprintf("replan ×%d", n)
	case n > 0:
		state = CycleUsed
		badge = fmt.Sprintf("replan ×%d", n)
	}
	return WorkflowCycle{
		ID:        spec.id,
		Label:     spec.label,
		From:      spec.from,
		To:        spec.to,
		Track:     spec.track,
		Depth:     spec.depth,
		State:     state,
		Count:     n,
		Badge:     badge,
		AriaLabel: fmt.Sprintf("Approval to Plan cycle: %s (%s)", badge, state),
		Path:      spec.path,
		ArrowPath: spec.arrowPath,
	}
}

func deriveCheckFixCycle(spec workflowCycleSpec, ctx workflowCtx) WorkflowCycle {
	row := ctx.row
	capVal := row.Task.Budget.CheckFixes()
	if row.LiveRun != nil && row.LiveRun.MaxCheckFixes > 0 {
		capVal = row.LiveRun.MaxCheckFixes
	}
	var count int
	var active, warn bool
	if row.LiveRun != nil {
		p := row.LiveRun
		count = max(p.CheckFixes, countRoundCheckFixes(p.Rounds, true, p.Round))
		if isLiveCheckFixStage(p) && !isReviewFixReason(p.AgentReason) && (p.CheckFixes > 0 || isCheckFixReason(p.AgentReason)) {
			active = true
		}
	} else if ctx.workerReached && !isPendingWorkerPass(row) {
		warn = checkCapExhausted(row, capVal)
		cycleLeft := ctx.left
		if row.Done {
			cycleLeft = doneRunLeft(row, ctx.left)
		}
		if hasRoundTrajectory(cycleLeft) {
			count = countRoundCheckFixes(cycleLeft.Rounds, false, 0)
		} else if ctx.hasWorker && !row.Done {
			count = inferRunCheckFixes(ctx.lastRun, capVal)
		}
		if parsed := parseCountBefore(row.Reason, "check-fix rounds"); parsed > count {
			count = parsed
		}
		if warn && count < capVal {
			count = capVal
		}
	}
	state := CycleUnused
	switch {
	case warn:
		state = CycleWarn
	case active:
		state = CycleActive
	case count > 0:
		state = CycleUsed
	}
	badge := fmt.Sprintf("check-fix %d/%d", count, capVal)
	if state == CycleWarn {
		badge = "! " + badge
	}
	return WorkflowCycle{
		ID:        spec.id,
		Label:     spec.label,
		From:      spec.from,
		To:        spec.to,
		Track:     spec.track,
		Depth:     spec.depth,
		State:     state,
		Count:     count,
		Cap:       capVal,
		Badge:     badge,
		AriaLabel: fmt.Sprintf("Checks to Agent cycle: %s (%s)", badge, state),
		Path:      spec.path,
		ArrowPath: spec.arrowPath,
	}
}

func deriveReviewFixCycle(spec workflowCycleSpec, ctx workflowCtx) WorkflowCycle {
	row := ctx.row
	capVal := row.Task.Budget.Reviews()
	if row.LiveRun != nil && row.LiveRun.MaxReviews > 0 {
		capVal = row.LiveRun.MaxReviews
	}
	var count int
	var active, warn bool
	if row.LiveRun != nil {
		p := row.LiveRun
		count = countRoundReviewFixes(p.Rounds, true, p.Round, false)
		checkFixRunning := isLiveCheckFixStage(p) && !isReviewFixReason(p.AgentReason) && (p.CheckFixes > 0 || isCheckFixReason(p.AgentReason))
		if count > 0 && !checkFixRunning {
			active = true
		}
	} else if ctx.workerReached && !isPendingWorkerPass(row) {
		warn = reviewCapExhausted(row, capVal)
		cycleLeft := ctx.left
		if row.Done {
			cycleLeft = doneRunLeft(row, ctx.left)
		}
		if hasRoundTrajectory(cycleLeft) {
			count = countRoundReviewFixes(cycleLeft.Rounds, false, 0, warn)
		} else if ctx.hasWorker && !row.Done {
			count = inferRunReviewFixes(ctx.lastRun, warn)
		}
		if parsed := parseCountBefore(row.Reason, "reviews"); parsed > count {
			count = parsed
		}
		if warn && count < capVal {
			count = capVal
		}
	}
	state := CycleUnused
	switch {
	case warn:
		state = CycleWarn
	case active:
		state = CycleActive
	case count > 0:
		state = CycleUsed
	}
	badge := fmt.Sprintf("review-fix %d/%d", count, capVal)
	if state == CycleWarn {
		badge = "! " + badge
	}
	return WorkflowCycle{
		ID:        spec.id,
		Label:     spec.label,
		From:      spec.from,
		To:        spec.to,
		Track:     spec.track,
		Depth:     spec.depth,
		State:     state,
		Count:     count,
		Cap:       capVal,
		Badge:     badge,
		AriaLabel: fmt.Sprintf("Review to Agent cycle: %s (%s)", badge, state),
		Path:      spec.path,
		ArrowPath: spec.arrowPath,
	}
}

func derivePRFixCycle(spec workflowCycleSpec, ctx workflowCtx) WorkflowCycle {
	row := ctx.row
	rNum := countPRFixRounds(row, ctx.recent, ctx.runs)
	if row.State == store.Fixing && rNum == 0 {
		rNum = 1
	}
	warn := rNum > 0 && row.State == store.Waiting && row.PR > 0 &&
		(containsAnyLower(row.Reason, "fix round") || row.FixFailures > 0 ||
			(ctx.hasWorker && ctx.lastRun.StageName() == store.StageFix &&
				(ctx.lastRun.Outcome == string(task.Failed) || ctx.lastRun.Outcome == string(task.Cancelled) || ctx.lastRun.Outcome == string(task.NeedsHuman))))
	active := row.State == store.Fixing && !(row.Done && doneRunPublishable(row, ctx.left))
	state := CycleUnused
	badge := "PR fix 0"
	switch {
	case warn:
		state = CycleWarn
		badge = fmt.Sprintf("! PR fix r%d", rNum)
	case active:
		state = CycleActive
		badge = fmt.Sprintf("PR fix r%d", rNum)
	case rNum > 0:
		state = CycleUsed
		badge = fmt.Sprintf("PR fix r%d", rNum)
	}
	return WorkflowCycle{
		ID:        spec.id,
		Label:     spec.label,
		From:      spec.from,
		To:        spec.to,
		Track:     spec.track,
		Depth:     spec.depth,
		State:     state,
		Count:     rNum,
		Badge:     badge,
		AriaLabel: fmt.Sprintf("Open PR to Agent cycle: %s (%s)", badge, state),
		Path:      spec.path,
		ArrowPath: spec.arrowPath,
	}
}

func workflowSummary(stages []WorkflowStage, hyd WorkflowHydrator, cycles []WorkflowCycle) string {
	var head string
	for _, st := range stages {
		if st.State == StageActive || st.State == StageNeed {
			head = st.Label + " (" + st.StateLabel + ")"
			break
		}
	}
	if head == "" && hyd.MCP.State == StageActive {
		head = "Hydrator MCP (" + hyd.MCP.StateLabel + ")"
	}
	if head == "" {
		for i := len(stages) - 1; i >= 0; i-- {
			if stages[i].State == StageDone {
				head = stages[i].Label + " (" + stages[i].StateLabel + ")"
				break
			}
		}
	}
	var notes []string
	if hyd.MCP.State == StageNeed {
		notes = append(notes, "hydrator MCP warning")
	}
	for _, c := range cycles {
		if c.State != CycleUnused {
			notes = append(notes, c.Badge)
		}
	}
	if len(notes) == 0 {
		return head
	}
	if head == "" {
		return strings.Join(notes, " · ")
	}
	return head + " · " + strings.Join(notes, " · ")
}

func isResetEvent(e store.Event) bool {
	return e.To == store.Found && (e.From == store.Closed || e.Why == "reset by the owner" || e.Why == "retried by the owner")
}

func currentAttemptHistory(hist []store.Event) []store.Event {
	start := 0
	for i := len(hist) - 1; i >= 0; i-- {
		if isResetEvent(hist[i]) {
			start = i
			break
		}
	}
	return hist[start:]
}

func currentAttemptRuns(runs []store.Run, recent []store.Event) ([]store.Run, bool) {
	if len(recent) == 0 || !isResetEvent(recent[0]) {
		return runs, false
	}
	resetAt := recent[0].At
	if resetAt.IsZero() {
		return nil, true
	}
	var out []store.Run
	for _, run := range runs {
		if run.FinishedAt.After(resetAt) {
			out = append(out, run)
		}
	}
	return out, true
}

func lastWorkerRun(runs []store.Run) (store.Run, bool) {
	for i := len(runs) - 1; i >= 0; i-- {
		if runs[i].TaskID != "" && !runs[i].InProgress {
			return runs[i], true
		}
	}
	return store.Run{}, false
}

func hasRoundTrajectory(left *RunLeft) bool {
	return left != nil && len(left.Rounds) > 0
}

func visitedState(hist []store.Event, target store.State) bool {
	return slices.ContainsFunc(hist, func(e store.Event) bool {
		return e.To == target || e.From == target
	})
}

func visitedAny(hist []store.Event, targets ...store.State) bool {
	for _, target := range targets {
		if visitedState(hist, target) {
			return true
		}
	}
	return false
}

func hasStageRun(runs []store.Run, stage string) bool {
	for _, run := range runs {
		if run.TaskID == "" && run.Stage == stage {
			return true
		}
	}
	return false
}

func latestStageOutcome(runs []store.Run, stage string) string {
	for i := len(runs) - 1; i >= 0; i-- {
		if runs[i].TaskID == "" && runs[i].Stage == stage {
			return runs[i].Outcome
		}
	}
	return ""
}

func latestStageName(runs []store.Run) string {
	for i := len(runs) - 1; i >= 0; i-- {
		if runs[i].TaskID == "" && runs[i].Stage != "" {
			return runs[i].Stage
		}
	}
	return ""
}

func isPendingWorkerPass(row Row) bool {
	return (row.State == store.Queued || row.State == store.Fixing) && row.LiveRun == nil && !row.Done
}

func isLiveCheckFixStage(p *RunProgress) bool {
	return p.Stage == "" || p.Stage == string(task.StageAgent) || p.Stage == string(task.StageChecks) ||
		p.Stage == string(task.StageSetup) || p.Stage == string(task.StageCloning)
}

func isCheckFixReason(reason string) bool {
	return containsAnyLower(reason, "fixing check", "resolving merge conflicts", "removing added symlinks", "removing credential", "fixing setup")
}

func isReviewFixReason(reason string) bool {
	return containsAnyLower(reason, "blocking finding", "minor finding")
}

func checkCapExhausted(row Row, capVal int) bool {
	if row.State != store.Waiting {
		return false
	}
	if containsAnyLower(row.Reason, "check-fix rounds") {
		return true
	}
	return capVal >= 0 && containsAnyLower(row.Reason, "symlinks", "credential", "unresolved conflict", "failed setup")
}

func reviewCapExhausted(row Row, capVal int) bool {
	if row.State != store.Waiting {
		return false
	}
	return capVal > 0 && containsAnyLower(row.Reason, "coderabbit findings after", "budget of coderabbit reviews")
}

func countRoundCheckFixes(rounds []RoundSummary, live bool, liveRound int) int {
	count := 0
	for i, rs := range rounds {
		hasNext := i < len(rounds)-1 || (live && liveRound > rs.N)
		if !hasNext {
			continue
		}
		if rs.Review != nil {
			if !rs.Review.Clean && rs.Review.Incomplete == "" {
				count = 0
			}
			continue
		}
		if hasFailedCheck(rs.Checks) || containsAnyLower(rs.Verdict, "check", "conflict", "symlink", "credential", "setup") {
			count++
		}
	}
	return count
}

func countRoundReviewFixes(rounds []RoundSummary, live bool, liveRound int, warn bool) int {
	count := 0
	for i, rs := range rounds {
		if rs.Review == nil || rs.Review.Clean || rs.Review.Incomplete != "" {
			continue
		}
		hasNext := i < len(rounds)-1 || (live && liveRound > rs.N)
		if hasNext || warn {
			count++
		}
	}
	return count
}

func hasFailedCheck(checks []LeftCheck) bool {
	for _, c := range checks {
		if !c.OK {
			return true
		}
	}
	return false
}

func inferRunCheckFixes(run store.Run, capVal int) int {
	if run.Rounds <= 1 {
		return 0
	}
	// Without per-round history (for example after outputs are pruned), we
	// cannot tell which check-fixes happened before vs. after a review-fix reset.
	if inferRunReviewFixes(run, false) > 0 {
		return 0
	}
	count := run.Rounds - 1
	if capVal >= 0 && count > capVal {
		return capVal
	}
	return count
}

func inferRunReviewFixes(run store.Run, warn bool) int {
	reviews := run.ReviewStats.CLIReviews
	if reviews <= 0 {
		return 0
	}
	if warn {
		return reviews
	}
	if reviews > 1 {
		return reviews - 1
	}
	return 0
}

func countPRFixRounds(row Row, recent []store.Event, runs []store.Run) int {
	best := 0
	if row.Task.PR != nil && row.Task.PR.Round > best {
		best = row.Task.PR.Round
	}
	if n := parseFixRoundFromID(row.Task.ID); n > best {
		best = n
	}
	hasExplicitRound := best > 0
	fixRuns := 0
	seenFixTasks := map[string]bool{}
	for _, run := range runs {
		if n := parseFixRoundFromID(run.TaskID); n > 0 {
			hasExplicitRound = true
			if n > best {
				best = n
			}
			continue
		}
		if run.StageName() != store.StageFix {
			continue
		}
		if id := strings.ToLower(strings.TrimSpace(run.TaskID)); id != "" {
			if seenFixTasks[id] {
				continue
			}
			seenFixTasks[id] = true
		}
		fixRuns++
	}
	histFixes := 0
	seenRounds := map[int]bool{}
	for _, e := range recent {
		if e.To != store.Fixing || e.From == store.Fixing {
			continue
		}
		n := parsePRFixEventRound(e.Why)
		if n > 0 {
			hasExplicitRound = true
			if n > best {
				best = n
			}
			if seenRounds[n] {
				continue
			}
			seenRounds[n] = true
		}
		histFixes++
	}
	if !hasExplicitRound && fixRuns > best {
		best = fixRuns
	}
	if histFixes > best {
		best = histFixes
	}
	return best
}

func parseFixRoundFromID(id string) int {
	low := strings.ToLower(id)
	idx := strings.LastIndex(low, "-r")
	if idx < 0 {
		return 0
	}
	n, err := strconv.Atoi(low[idx+2:])
	if err != nil || n < 0 {
		return 0
	}
	return n
}

func parsePRFixEventRound(why string) int {
	for _, prefix := range []string{"fix round ", "base sync "} {
		if rest, ok := strings.CutPrefix(strings.ToLower(why), prefix); ok {
			numPart, _, _ := strings.Cut(rest, ":")
			if n, err := strconv.Atoi(strings.TrimSpace(numPart)); err == nil && n > 0 {
				return n
			}
		}
	}
	return 0
}

func parseCountBefore(reason, suffix string) int {
	low := strings.ToLower(reason)
	idx := strings.Index(low, " "+suffix)
	if idx <= 0 {
		return 0
	}
	fields := strings.Fields(low[:idx])
	if len(fields) == 0 {
		return 0
	}
	n, err := strconv.Atoi(fields[len(fields)-1])
	if err != nil || n <= 0 {
		return 0
	}
	return n
}

func containsAnyLower(s string, subs ...string) bool {
	low := strings.ToLower(s)
	for _, sub := range subs {
		if strings.Contains(low, sub) {
			return true
		}
	}
	return false
}
