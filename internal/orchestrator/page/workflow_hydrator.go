package page

import (
	"fmt"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

func deriveWorkflowHydrator(ctx workflowCtx) WorkflowHydrator {
	liveHydrate := (ctx.row.State == store.Found || ctx.row.State == store.Triaged) &&
		ctx.row.LivePlan != nil && isLiveStage(ctx.row.LivePlan.Stage, store.StageHydrate, task.StageHydrating)
	native := deriveHydratorNative(ctx, liveHydrate)
	mcp := deriveHydratorMCP(ctx, liveHydrate)
	podState := ""
	switch {
	case mcp.State == StageActive:
		podState = "active"
	case mcp.State == StageNeed:
		podState = "warn"
	}
	triggers := "on found · edit · replan"
	return WorkflowHydrator{
		Label:      "hydrator",
		Triggers:   triggers,
		State:      podState,
		Native:     native,
		MCP:        mcp,
		Connectors: deriveHydratorConnectors(native, mcp),
		AriaLabel:  fmt.Sprintf("Hydrator (%s): %s; %s", triggers, native.AriaLabel, mcp.AriaLabel),
	}
}

func deriveHydratorNative(ctx workflowCtx, liveHydrate bool) WorkflowStage {
	st := WorkflowStage{
		ID:          "hydrator_native",
		Label:       "Native",
		Group:       "pre",
		ModuleLabel: "hydrator",
		Kind:        KindGo,
		KindLabel:   stageKindLabel(KindGo),
	}
	h := ctx.row.Hydration
	switch {
	case ctx.isSchedule:
		st.State, st.Caption = StageSkipped, "schedule"
	case ctx.isAdoptedPR:
		st.State, st.Caption = StageSkipped, "adopted PR"
	case h.NativeDisabled:
		st.State, st.Caption = StageSkipped, "disabled"
	case h.HasBundle:
		st.State, st.Caption = StageDone, nativeHydrationCaption(h)
	case liveHydrate || hasStageRun(ctx.runs, store.StageHydrate) || nativePastFound(ctx):
		st.State = StageDone
		if ctx.row.Pruned {
			st.Caption = "pruned"
		} else {
			st.Caption = "0 items"
		}
	default:
		st.State, st.Caption = StageTodo, "pending"
	}
	finalizeStage(&st)
	return st
}

func deriveHydratorMCP(ctx workflowCtx, liveHydrate bool) WorkflowStage {
	st := WorkflowStage{
		ID:          "hydrator_mcp",
		Label:       "MCP",
		Group:       "pre",
		ModuleLabel: "hydrator",
	}
	h := ctx.row.Hydration
	hasRun := hasStageRun(ctx.runs, store.StageHydrate)
	outcome := latestStageOutcome(ctx.runs, store.StageHydrate)
	hasWarn := outcome == "failed" || outcome == "capped" || h.MCPWarnings > 0 || h.LinkWarnings > 0
	switch {
	case ctx.isSchedule:
		st.State, st.Kind, st.Caption = StageSkipped, KindGo, "schedule"
	case ctx.isAdoptedPR:
		st.State, st.Kind, st.Caption = StageSkipped, KindGo, "adopted PR"
	case liveHydrate:
		st.State, st.Kind = StageActive, KindLLM
		pp := ctx.row.LivePlan
		switch {
		case pp.StepIndex != nil || pp.StepTool != "" || pp.StepBreadcrumb != "":
			st.Caption = livePlanCaption(pp, "hydrating")
		case h.TotalLinks > 0:
			st.Caption = fmt.Sprintf("%d/%d links", h.HydratedLinks, h.TotalLinks)
		default:
			st.Caption = "hydrating"
		}
	case hasWarn:
		st.State, st.Tone, st.StateLabel, st.Kind = StageNeed, "need", "warning", KindLLM
		switch {
		case h.HydratedLinks > 0 && h.TotalLinks > 0:
			st.Caption = fmt.Sprintf("%d/%d · warn", h.HydratedLinks, h.TotalLinks)
		case h.LinkWarnings > 0:
			st.Caption = pluralCount(h.LinkWarnings, "link warn")
		case h.MCPWarnings > 0:
			st.Caption = pluralCount(h.MCPWarnings, "warning")
		case outcome == "capped":
			st.Caption = "token cap"
		default:
			st.Caption = "soft failure"
		}
	case hasRun || h.HydratedLinks > 0 || h.MCPItems > 0:
		st.State, st.Kind = StageDone, KindLLM
		switch {
		case h.TotalLinks > 0 && h.MCPItems <= h.HydratedLinks:
			st.Caption = fmt.Sprintf("%d/%d links", h.HydratedLinks, h.TotalLinks)
		case h.MCPItems > 0:
			st.Caption = pluralCount(h.MCPItems, "item")
		case outcome == "unchanged":
			st.Caption = "unchanged"
		default:
			st.Caption = "hydrated"
		}
	case h.MCPDisabled:
		st.State, st.Kind, st.Caption = StageSkipped, KindGo, "disabled"
	case h.MCPTools == 0:
		st.State, st.Kind, st.Caption = StageSkipped, KindGo, "0 tools"
	case ctx.row.State == store.Found || ctx.row.State == store.Triaged:
		st.State, st.Kind = StageTodo, KindLLM
		if h.TotalLinks > 0 {
			st.Caption = fmt.Sprintf("%d/%d links", h.HydratedLinks, h.TotalLinks)
		} else {
			st.Caption = "pending"
		}
	default:
		st.State, st.Kind, st.Caption = StageSkipped, KindGo, "not run"
	}
	st.KindLabel = stageKindLabel(st.Kind)
	finalizeStage(&st)
	return st
}

func deriveHydratorConnectors(native, mcp WorkflowStage) []WorkflowConnector {
	callState := "unused"
	switch {
	case mcp.State == StageActive:
		callState = "active"
	case native.State == StageDone:
		callState = "done"
	}
	returnState := "unused"
	switch {
	case mcp.State == StageActive:
		returnState = "active"
	case mcp.State == StageNeed:
		returnState = "warn"
	case mcp.State == StageDone || (native.State == StageDone && mcp.State == StageSkipped):
		returnState = "done"
	}
	return []WorkflowConnector{
		{
			ID:        "call",
			Label:     "planner calls hydrator",
			State:     callState,
			Path:      "M 175 0 L 175 20",
			ArrowPath: "M 170 18 L 175 27 L 180 18 Z",
		},
		{
			ID:        "return",
			Label:     "hydrator returns to planner",
			State:     returnState,
			Path:      "M 325 28 L 325 8",
			ArrowPath: "M 320 10 L 325 1 L 330 10 Z",
		},
	}
}

func nativePastFound(ctx workflowCtx) bool {
	row := ctx.row
	if row.State != store.Found || ctx.workerReached {
		return true
	}
	if hasStageRun(ctx.runs, store.StageTriage) || hasStageRun(ctx.runs, store.StagePlan) {
		return true
	}
	if row.LivePlan != nil && isLiveStage(row.LivePlan.Stage, store.StageTriage, task.StageTriaging, store.StagePlan, task.StagePlanning) {
		return true
	}
	return visitedAny(ctx.recent, store.Triaged, store.Planned, store.Approval, store.Queued, store.Verified, store.Fixing, store.Published, store.Merged, store.Declined)
}

func nativeHydrationCaption(h HydrationInfo) string {
	switch {
	case h.NativeItems > 0 && h.StagedFiles > 0:
		return pluralCount(h.NativeItems, "item") + " · " + pluralCount(h.StagedFiles, "file")
	case h.StagedFiles > 0:
		return pluralCount(h.StagedFiles, "file")
	default:
		return pluralCount(h.NativeItems, "item")
	}
}

func pluralCount(n int, singular string) string {
	if n == 1 {
		return "1 " + singular
	}
	return fmt.Sprintf("%d %ss", n, singular)
}
