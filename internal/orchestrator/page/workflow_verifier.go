package page

import (
	"fmt"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
)

// WorkflowVerifier describes the off-flow UI Verifier pod (pre-planning bug
// reproduction and post-review UI verification) docked beneath validator.
type WorkflowVerifier struct {
	Label      string
	Triggers   string
	State      string // "", "active", "done", "warn", or "fail"
	Repro      WorkflowStage
	Verify     WorkflowStage
	Connectors []WorkflowConnector
	AriaLabel  string
}

func deriveWorkflowVerifier(ctx workflowCtx) *WorkflowVerifier {
	repro := deriveVerifierRepro(ctx)
	verify := deriveVerifierVerify(ctx)
	// Keep the pod visible whenever any repro/verify activity, plan, or result exists
	// or as a standard off-flow utility pod (matching hydrator).
	podState := ""
	switch {
	case (repro.State == StageNeed && repro.Tone == "fail") || (verify.State == StageNeed && verify.Tone == "fail"):
		podState = "fail"
	case repro.State == StageNeed || verify.State == StageNeed:
		podState = "warn"
	case repro.State == StageActive || verify.State == StageActive:
		podState = "active"
	case repro.State == StageDone || verify.State == StageDone:
		podState = "done"
	}
	triggers := "repro · verify"
	return &WorkflowVerifier{
		Label:      "verifier",
		Triggers:   triggers,
		State:      podState,
		Repro:      repro,
		Verify:     verify,
		Connectors: deriveVerifierConnectors(repro, verify),
		AriaLabel:  fmt.Sprintf("Verifier (%s): %s; %s", triggers, repro.AriaLabel, verify.AriaLabel),
	}
}

func deriveVerifierRepro(ctx workflowCtx) WorkflowStage {
	st := WorkflowStage{
		ID:          "verifier_repro",
		Label:       "Repro",
		Group:       "pre",
		ModuleLabel: "verifier",
		Kind:        KindLLM,
	}
	row := ctx.row
	repro := row.Repro
	switch {
	case ctx.isSchedule:
		st.State, st.Kind, st.Caption = StageSkipped, KindGo, "schedule"
	case ctx.isAdoptedPR:
		st.State, st.Kind, st.Caption = StageSkipped, KindGo, "adopted PR"
	case row.State == store.Reproducing:
		st.State, st.Kind = StageActive, KindLLM
		if row.LiveRun != nil {
			st.Caption = liveAgentCaption(row.LiveRun)
		} else {
			st.Caption = "reproducing"
		}
	case repro != nil && repro.Skipped:
		st.State, st.Kind, st.Caption = StageSkipped, KindGo, "skipped"
	case repro != nil && repro.Status == uiverify.ReproStatusReproduced:
		st.State, st.Kind, st.Caption = StageDone, KindLLM, "reproduced"
	case repro != nil && repro.Status == uiverify.ReproStatusNotReproduced:
		st.State, st.Tone, st.StateLabel, st.Kind, st.Caption = StageNeed, "need", "needs you", KindLLM, "not reproduced"
	case repro != nil && repro.Status == uiverify.ReproStatusUnverifiable:
		st.State, st.Tone, st.StateLabel, st.Kind, st.Caption = StageNeed, "need", "needs you", KindLLM, "unverifiable"
	case repro != nil && repro.Needed:
		st.State, st.Kind, st.Caption = StageTodo, KindLLM, "pending"
	case row.State == store.Found || row.State == store.Triaged:
		st.State, st.Kind, st.Caption = StageTodo, KindLLM, "if bugfix"
	default:
		st.State, st.Kind, st.Caption = StageSkipped, KindGo, "not needed"
	}
	st.KindLabel = stageKindLabel(st.Kind)
	finalizeStage(&st)
	return st
}

func deriveVerifierVerify(ctx workflowCtx) WorkflowStage {
	st := WorkflowStage{
		ID:          "verifier_verify",
		Label:       "Verify",
		Group:       "worker",
		ModuleLabel: "verifier",
		Kind:        KindLLM,
	}
	row := ctx.row
	liveVerify := (row.State == store.Queued || row.State == store.Fixing) &&
		row.LiveRun != nil && row.LiveRun.Stage == string(task.StageVerify)
	var uiRes *uiverify.Result
	if ctx.left != nil && ctx.left.UIVerification != nil {
		uiRes = ctx.left.UIVerification
	}
	switch {
	case liveVerify:
		st.State, st.Kind, st.Caption = StageActive, KindLLM, "verifying UI"
	case uiRes != nil:
		st.Kind = KindLLM
		switch uiRes.Status {
		case uiverify.StatusPassed:
			st.State, st.Caption = StageDone, "passed"
		case uiverify.StatusPassedWithDeviation:
			st.State, st.Caption = StageDone, "deviation"
		case uiverify.StatusFailed:
			st.State, st.Tone, st.StateLabel, st.Caption = StageNeed, "fail", "failed", "failed"
		default:
			st.State, st.Tone, st.StateLabel, st.Caption = StageNeed, "need", "needs you", "unverifiable"
		}
	case row.VerificationPlan != nil:
		if row.Pruned {
			st.State, st.Kind, st.Caption = StageDone, KindLLM, "pruned"
		} else {
			st.State, st.Kind, st.Caption = StageTodo, KindLLM, "planned"
		}
	case ctx.workerReached && !row.Running && row.State != store.Queued && row.State != store.Fixing:
		st.State, st.Kind, st.Caption = StageSkipped, KindGo, "off"
	default:
		st.State, st.Kind, st.Caption = StageTodo, KindLLM, "if enabled"
	}
	st.KindLabel = stageKindLabel(st.Kind)
	finalizeStage(&st)
	return st
}

func deriveVerifierConnectors(repro, verify WorkflowStage) []WorkflowConnector {
	stateFor := func(st WorkflowStage) string {
		switch st.State {
		case StageActive:
			return "active"
		case StageDone:
			return "done"
		case StageNeed:
			return "warn"
		default:
			return "unused"
		}
	}
	reproState := stateFor(repro)
	verifyState := stateFor(verify)
	return []WorkflowConnector{
		{ID: "repro-call", Label: "triage calls repro", State: reproState},
		{ID: "repro-return", Label: "repro returns to plan", State: reproState},
		{ID: "verify-call", Label: "validator calls verify", State: verifyState},
		{ID: "verify-return", Label: "verify returns to publisher", State: verifyState},
	}
}
