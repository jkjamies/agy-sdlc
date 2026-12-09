package page

import (
	"fmt"
	"strings"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

func deriveStageKind(st WorkflowStage, ctx workflowCtx) StageKind {
	switch st.ID {
	case "intake", "checks", "open_pr":
		return KindGo
	case "route":
		if !ctx.isSchedule && !ctx.isAdoptedPR && (hasStageRun(ctx.runs, store.StageRoute) || st.State == StageActive || st.State == StageNeed) {
			return KindLLM
		}
		return KindGo
	case "triage":
		if st.State == StageSkipped || ctx.isSchedule || ctx.isAdoptedPR {
			return KindGo
		}
		return KindLLM
	case "plan":
		if st.State == StageSkipped {
			return KindGo
		}
		return KindLLM
	case "approval":
		if st.State == StageSkipped {
			return KindGo
		}
		return KindHuman
	case "agent":
		if st.State == StageSkipped {
			return KindGo
		}
		return KindLLM
	case "review":
		if st.State == StageSkipped {
			return KindGo
		}
		return KindCLI
	case "merged":
		if ctx.row.NoPR {
			return KindGo
		}
		return KindHuman
	default:
		return KindGo
	}
}

func deriveWorkflowStage(spec workflowStageSpec, ctx workflowCtx) WorkflowStage {
	st := WorkflowStage{
		ID:          spec.id,
		Label:       spec.label,
		Group:       spec.group,
		ModuleLabel: moduleSpecLabel(spec.moduleID),
	}
	switch spec.id {
	case "intake":
		fillIntakeStage(&st, ctx)
	case "route":
		fillRouteStage(&st, ctx)
	case "triage":
		fillTriageStage(&st, ctx)
	case "plan":
		fillPlanStage(&st, ctx)
	case "approval":
		fillApprovalStage(&st, ctx)
	case "agent", "checks", "review":
		ws := ctx.workerStages[spec.id]
		st.State, st.Tone, st.Caption = ws.State, ws.Tone, ws.Caption
		if spec.id == "agent" {
			st.Href = ctx.agentHref
		} else if spec.id == "checks" {
			st.Href = ctx.checksHref
		} else {
			st.Href = ctx.reviewHref
		}
	case "open_pr":
		fillOpenPRStage(&st, ctx)
	case "merged":
		fillMergedStage(&st, ctx)
	}
	st.Kind = deriveStageKind(st, ctx)
	st.KindLabel = stageKindLabel(st.Kind)
	finalizeStage(&st)
	return st
}

func finalizeStage(st *WorkflowStage) {
	if st.State == "" {
		st.State = StageTodo
	}
	if st.Kind != "" && st.KindLabel == "" {
		st.KindLabel = stageKindLabel(st.Kind)
	}
	st.Caption = short(36, st.Caption)
	switch st.State {
	case StageDone:
		st.Icon = "check"
		if st.StateLabel == "" {
			st.StateLabel = "done"
		}
	case StageActive:
		st.Icon = "run"
		if st.StateLabel == "" {
			st.StateLabel = "active"
		}
	case StageNeed:
		if st.Tone == "fail" {
			st.Icon = "x"
			if st.StateLabel == "" {
				st.StateLabel = "stopped"
			}
		} else {
			st.Tone = "need"
			st.Icon = "hand"
			if st.StateLabel == "" {
				st.StateLabel = "needs you"
			}
		}
	case StageSkipped:
		st.Icon = "skip"
		if st.StateLabel == "" {
			st.StateLabel = "skipped"
		}
	default:
		st.Icon = "dot"
		if st.StateLabel == "" {
			st.StateLabel = "todo"
		}
	}
	var meta []string
	if st.ModuleLabel != "" {
		meta = append(meta, st.ModuleLabel)
	}
	if st.KindLabel != "" {
		meta = append(meta, st.KindLabel)
	}
	label := st.Label
	if len(meta) > 0 {
		label += " (" + strings.Join(meta, " · ") + ")"
	}
	label += ": " + st.StateLabel
	if st.Caption != "" {
		label += " (" + st.Caption + ")"
	}
	st.AriaLabel = label
}

func fillIntakeStage(st *WorkflowStage, ctx workflowCtx) {
	st.State = StageDone
	switch {
	case ctx.isSchedule:
		st.Caption = "schedule"
	case ctx.isAdoptedPR:
		st.Caption = "adopted PR"
	case ctx.row.Ticket.Source != "":
		st.Caption = short(18, ctx.row.Ticket.Source)
	default:
		st.Caption = "found"
	}
}

func fillRouteStage(st *WorkflowStage, ctx workflowCtx) {
	row := ctx.row
	switch {
	case ctx.isSchedule:
		st.State, st.Caption = StageSkipped, "schedule"
	case ctx.isAdoptedPR:
		st.State, st.Caption = StageSkipped, "adopted PR"
	case row.State == store.Found && row.LivePlan != nil && isLiveStage(row.LivePlan.Stage, store.StageRoute, task.StageRouting):
		st.State, st.Caption = StageActive, livePlanCaption(row.LivePlan, "routing")
	case row.State == store.Found && row.Ticket.Repo == "" && row.LivePlan == nil:
		if row.Spinning || row.ModelWaiting {
			st.State, st.Caption = StageActive, waitModelOrRun(row, "routing")
		} else {
			st.State, st.Caption = StageTodo, "pending"
		}
	case hasStageRun(ctx.runs, store.StageRoute):
		if (row.State == store.Waiting || row.State == store.Closed) && !visitedAny(ctx.recent, store.Triaged, store.Planned, store.Approval) && !ctx.workerReached {
			if row.Ticket.Repo == "" && row.State == store.Waiting {
				st.State, st.Tone, st.Caption = StageNeed, "need", "needs repo"
				return
			}
			if latestStageOutcome(ctx.runs, store.StageRoute) == "failed" || row.State == store.Closed {
				st.State, st.Tone, st.Caption = StageNeed, "fail", routeStopCaption(row.State)
				return
			}
		}
		st.State = StageDone
		if row.Ticket.Repo != "" {
			st.Caption = short(18, row.Ticket.Repo)
		} else {
			st.Caption = "routed"
		}
	case row.State == store.Found:
		if row.Ticket.Repo != "" {
			st.State, st.Caption = StageSkipped, "single repo"
			return
		}
		st.State, st.Caption = StageDone, "routed"
	case (row.State == store.Waiting || row.State == store.Closed || row.State == store.Dropped) && row.Ticket.Repo == "":
		st.State, st.Tone, st.Caption = StageNeed, waitTone(row.State), routeStopCaption(row.State)
	default:
		st.State, st.Caption = StageSkipped, "single repo"
	}
}

func fillTriageStage(st *WorkflowStage, ctx workflowCtx) {
	row := ctx.row
	switch {
	case ctx.isSchedule:
		st.State, st.Caption = StageSkipped, "schedule"
	case ctx.isAdoptedPR:
		st.State, st.Caption = StageSkipped, "adopted PR"
	case row.State == store.Found:
		if row.LivePlan != nil {
			if isLiveStage(row.LivePlan.Stage, store.StageHydrate, task.StageHydrating) {
				st.State, st.Caption = StageTodo, "waiting hydrate"
				return
			}
			if isLiveStage(row.LivePlan.Stage, store.StageTriage, task.StageTriaging) {
				st.State, st.Caption = StageActive, livePlanCaption(row.LivePlan, "triaging")
				return
			}
			if isLiveStage(row.LivePlan.Stage, store.StagePlan, task.StagePlanning) {
				st.State, st.Caption = StageActive, livePlanCaption(row.LivePlan, "planning")
				return
			}
			st.State, st.Caption = StageTodo, "pending"
			return
		}
		if row.Ticket.Repo != "" && (row.Spinning || row.ModelWaiting) {
			st.State, st.Caption = StageActive, waitModelOrRun(row, "triaging")
			return
		}
		st.State, st.Caption = StageTodo, "pending"
	case row.State == store.Declined:
		st.State, st.Tone, st.Caption = StageNeed, "fail", "declined"
	case (row.State == store.Waiting || row.State == store.Closed || row.State == store.Dropped) && !ctx.workerReached:
		stop := stoppedAtPreStage(row, ctx.recent, ctx.runs)
		if stop == store.StageRoute {
			st.State, st.Caption = StageTodo, "pending"
		} else if stop == store.StageTriage {
			st.State, st.Tone, st.Caption = StageNeed, waitTone(row.State), preStopCaption(row, "triage failed")
		} else {
			st.State, st.Caption = StageDone, triageCaption(row)
		}
	default:
		st.State, st.Caption = StageDone, triageCaption(row)
	}
}

func fillPlanStage(st *WorkflowStage, ctx workflowCtx) {
	row := ctx.row
	st.Href = ctx.planHref
	switch {
	case ctx.isSchedule:
		st.State, st.Caption = StageSkipped, "schedule"
	case ctx.isAdoptedPR:
		st.State, st.Caption = StageSkipped, "adopted PR"
	case row.State == store.Found:
		if row.LivePlan != nil {
			if isLiveStage(row.LivePlan.Stage, store.StageHydrate, task.StageHydrating) {
				st.State, st.Caption = StageTodo, "waiting hydrate"
				return
			}
			if isLiveStage(row.LivePlan.Stage, store.StagePlan, task.StagePlanning) {
				st.State, st.Caption = StageActive, livePlanCaption(row.LivePlan, "planning")
				return
			}
		}
		st.State, st.Caption = StageTodo, "pending"
	case row.State == store.Declined:
		st.State, st.Caption = StageTodo, "pending"
	case row.State == store.Triaged:
		if row.LivePlan != nil {
			if isLiveStage(row.LivePlan.Stage, store.StageHydrate, task.StageHydrating) {
				st.State, st.Caption = StageTodo, "waiting hydrate"
				return
			}
			st.State, st.Caption = StageActive, livePlanCaption(row.LivePlan, "planning")
		} else if row.Spinning || row.ModelWaiting {
			st.State, st.Caption = StageActive, waitModelOrRun(row, "planning")
		} else {
			st.State, st.Caption = StageTodo, "pending"
		}
	case (row.State == store.Waiting || row.State == store.Closed || row.State == store.Dropped) && !ctx.workerReached:
		stop := stoppedAtPreStage(row, ctx.recent, ctx.runs)
		switch stop {
		case store.StageRoute, store.StageTriage:
			st.State, st.Caption = StageTodo, "pending"
		case store.StagePlan:
			st.State, st.Tone, st.Caption = StageNeed, waitTone(row.State), preStopCaption(row, "planning failed")
		default:
			if hasPlan(row, ctx.runs) {
				st.State, st.Caption = StageDone, planCaption(row)
			} else {
				st.State, st.Caption = StageSkipped, "no planner"
			}
		}
	default:
		if hasPlan(row, ctx.runs) {
			st.State, st.Caption = StageDone, planCaption(row)
		} else {
			st.State, st.Caption = StageSkipped, "no planner"
		}
	}
}

func fillApprovalStage(st *WorkflowStage, ctx workflowCtx) {
	row := ctx.row
	switch {
	case ctx.isSchedule:
		st.State, st.Caption = StageSkipped, "schedule"
	case ctx.isAdoptedPR:
		st.State, st.Caption = StageSkipped, "adopted PR"
	case row.State == store.Found || row.State == store.Triaged || row.State == store.Declined:
		st.State, st.Caption = StageTodo, "pending"
	case row.State == store.Planned:
		if row.Spinning {
			st.State, st.Caption = StageActive, "checking gate"
		} else {
			st.State, st.Caption = StageTodo, "pending"
		}
	case row.State == store.Approval:
		if row.ApprovedLocally {
			st.State, st.Caption = StageActive, "approved · starting"
		} else {
			st.State, st.Tone, st.Caption = StageNeed, "need", approvalCaption(row)
		}
	case (row.State == store.Waiting || row.State == store.Closed || row.State == store.Dropped) && !ctx.workerReached:
		if stoppedAtPreStage(row, ctx.recent, ctx.runs) == "approval" {
			st.State, st.Tone, st.Caption = StageNeed, waitTone(row.State), preStopCaption(row, "approval stopped")
		} else {
			st.State, st.Caption = StageTodo, "pending"
		}
	default:
		if visitedState(ctx.recent, store.Approval) {
			st.State, st.Caption = StageDone, "approved"
		} else {
			st.State, st.Caption = StageSkipped, "auto-approved"
		}
	}
}

func fillOpenPRStage(st *WorkflowStage, ctx workflowCtx) {
	row := ctx.row
	st.Href = ctx.prHref
	st.External = ctx.prExternal
	donePub := (row.State == store.Queued || row.State == store.Fixing) && row.Done && doneRunPublishable(row, ctx.left)
	switch {
	case row.NoPR:
		if row.State == store.Merged {
			st.State, st.Caption = StageSkipped, "no PR"
		} else {
			st.State, st.Caption = StageTodo, "no PR"
		}
	case row.State == store.Verified || donePub:
		if row.Spinning {
			st.State, st.Caption = StageActive, "publishing"
		} else {
			st.State, st.Caption = StageTodo, "ready"
		}
	case row.State == store.Published:
		st.State, st.Caption = StageActive, prOpenCaption(row)
	case row.State == store.Fixing:
		st.State = StageDone
		if row.PR > 0 {
			st.Caption = fmt.Sprintf("#%d", row.PR)
		} else {
			st.Caption = "fixing"
		}
	case row.State == store.Merged:
		st.State = StageDone
		if row.PR > 0 {
			st.Caption = fmt.Sprintf("#%d", row.PR)
		} else {
			st.Caption = "opened"
		}
	case row.PR > 0:
		if row.State == store.Waiting && hasPublishableRun(ctx.lastRun, ctx.hasWorker, ctx.left) && !containsAnyLower(row.Reason, "fix round failed") {
			st.State, st.Tone, st.Caption = StageNeed, "need", fmt.Sprintf("#%d · needs you", row.PR)
		} else {
			st.State, st.Caption = StageDone, fmt.Sprintf("#%d", row.PR)
		}
	default:
		st.State, st.Caption = StageTodo, "pending"
	}
}

func fillMergedStage(st *WorkflowStage, ctx workflowCtx) {
	row := ctx.row
	switch row.State {
	case store.Merged:
		if row.NoPR {
			st.State, st.Caption = StageDone, "pushed"
		} else {
			st.State, st.Caption = StageDone, "merged"
		}
	case store.Queued:
		if row.NoPR && row.Done && doneRunPublishable(row, ctx.left) {
			if row.Spinning {
				st.State, st.Caption = StageActive, "pushing"
			} else {
				st.State, st.Caption = StageTodo, "ready"
			}
			return
		}
		st.State, st.Caption = StageTodo, "pending"
	case store.Dropped:
		st.State, st.Tone, st.Caption = StageNeed, "fail", "dropped"
	case store.Closed:
		if row.PR > 0 {
			st.State, st.Tone, st.Caption = StageNeed, "fail", "closed"
		} else {
			st.State, st.Caption = StageTodo, "closed"
		}
	default:
		st.State, st.Caption = StageTodo, "pending"
	}
}
