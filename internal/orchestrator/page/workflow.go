package page

import (
	"fmt"
	"strings"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

// StageState describes where an orchestrator workflow stage stands.
type StageState string

const (
	// StageDone indicates a stage completed successfully.
	StageDone StageState = "done"
	// StageActive indicates the currently executing or open stage.
	StageActive StageState = "active"
	// StageNeed indicates a gate awaiting human action, stopped, or failed.
	StageNeed StageState = "need"
	// StageSkipped indicates a bypassed stage such as single-repo routing or auto-approval.
	StageSkipped StageState = "skipped"
	// StageTodo indicates a stage not yet reached.
	StageTodo StageState = "todo"
)

// CycleState describes the state of a nested feedback cycle arc and counter pill.
type CycleState string

const (
	// CycleUnused indicates the feedback cycle has not fired in the current scope.
	CycleUnused CycleState = "unused"
	// CycleActive indicates the feedback cycle is currently looping back to an earlier stage.
	CycleActive CycleState = "active"
	// CycleWarn indicates the cycle hit its retry or budget cap and stopped for a person.
	CycleWarn CycleState = "warn"
	// CycleUsed indicates prior iterations of the cycle ran and settled cleanly.
	CycleUsed CycleState = "used"
)

// StageKind describes which executor runs a workflow stage.
type StageKind string

const (
	// KindLLM indicates a stage executed by an LLM call.
	KindLLM StageKind = "llm"
	// KindGo indicates a 0-token deterministic Go stage or short-circuit.
	KindGo StageKind = "go"
	// KindCLI indicates an external AI CLI review pass.
	KindCLI StageKind = "cli"
	// KindHuman indicates a human checkpoint or merge gate.
	KindHuman StageKind = "human"
)

// WorkflowModule describes a dashed subsystem boundary grouping workflow stages.
type WorkflowModule struct {
	ID    string
	Label string
	State string // "", "active", or "fail"
}

// WorkflowLegendItem tallies how many stages belong to an executor kind.
type WorkflowLegendItem struct {
	Kind  StageKind
	Label string
	Count int
}

// WorkflowStage is one declarative node in a record's orchestrator workflow diagram.
type WorkflowStage struct {
	ID          string
	Label       string
	Group       string // "pre", "worker", or "pr"
	ModuleLabel string // subsystem label, empty on standalone human checkpoints
	Kind        StageKind
	KindLabel   string
	State       StageState
	StateLabel  string
	Tone        string // "", "need", or "fail"
	Icon        string // sprite icon name: check, run, hand, x, skip, dot
	Caption     string
	Href        string
	External    bool
	AriaLabel   string
}

// WorkflowCycle is one planar, non-crossing feedback arc between workflow stages.
type WorkflowCycle struct {
	ID        string // replan, check-fix, review-fix, pr-fix
	Label     string
	From      string
	To        string
	Track     string // "top" or "bottom"
	Depth     int
	State     CycleState
	Count     int
	Cap       int
	Badge     string
	AriaLabel string
	Path      string
	ArrowPath string
}

// WorkflowConnector is one planar vertical arrow between planner and the
// off-flow hydrator utility pod.
type WorkflowConnector struct {
	ID        string // "call" or "return"
	Label     string
	State     string // "unused", "active", "done", or "warn"
	Path      string
	ArrowPath string
}

// WorkflowHydrator describes the off-flow Layer 1 Native and Layer 2b MCP
// hydration pod docked beneath planner.
type WorkflowHydrator struct {
	Label      string
	Triggers   string
	State      string // "", "active", or "warn"
	Native     WorkflowStage
	MCP        WorkflowStage
	Connectors []WorkflowConnector
	AriaLabel  string
}

// WorkflowView holds the derived stage nodes, subsystem outlines, off-flow
// hydrator pod, executor legend, and nested feedback cycles for /left.
type WorkflowView struct {
	Stages       []WorkflowStage
	Modules      []WorkflowModule
	Hydrator     WorkflowHydrator
	Legend       []WorkflowLegendItem
	TopCycles    []WorkflowCycle
	BottomCycles []WorkflowCycle
	Cycles       []WorkflowCycle
	Summary      string
}

type workflowStageSpec struct {
	id       string
	label    string
	group    string
	moduleID string
}

type workflowModuleSpec struct {
	id    string
	label string
}

type workflowCycleSpec struct {
	id        string
	label     string
	from      string
	to        string
	track     string
	depth     int
	path      string
	arrowPath string
}

var workflowModuleSpecs = []workflowModuleSpec{
	{id: "triage", label: "planner"},
	{id: "worker", label: "worker"},
	{id: "validator", label: "validator"},
	{id: "publisher", label: "publisher"},
}

var workflowStageSpecs = []workflowStageSpec{
	{id: "intake", label: "Intake", group: "pre"},
	{id: "route", label: "Route", group: "pre", moduleID: "triage"},
	{id: "triage", label: "Triage", group: "pre", moduleID: "triage"},
	{id: "plan", label: "Plan", group: "pre", moduleID: "triage"},
	{id: "approval", label: "Approval", group: "pre"},
	{id: "agent", label: "Agent", group: "worker", moduleID: "worker"},
	{id: "checks", label: "Checks", group: "worker", moduleID: "validator"},
	{id: "review", label: "Review", group: "worker", moduleID: "validator"},
	{id: "open_pr", label: "Open PR", group: "pr", moduleID: "publisher"},
	{id: "merged", label: "Merged", group: "pr"},
}

// Arc geometry aligns with the 10-column CSS grid centered at x = 50 + col*100.
// Top SVG viewBox is 0 0 1000 56; bottom SVG viewBox is 0 0 1000 140.
var workflowCycleSpecs = []workflowCycleSpec{
	{
		id:        "replan",
		label:     "replan",
		from:      "approval",
		to:        "plan",
		track:     "top",
		depth:     0,
		path:      "M 450 56 L 450 32 Q 450 20 438 20 L 362 20 Q 350 20 350 32 L 350 48",
		arrowPath: "M 345 46 L 350 55 L 355 46 Z",
	},
	{
		id:        "check-fix",
		label:     "check-fix",
		from:      "checks",
		to:        "agent",
		track:     "bottom",
		depth:     0,
		path:      "M 665 0 L 665 16 Q 665 28 653 28 L 578 28 Q 566 28 566 16 L 566 8",
		arrowPath: "M 561 10 L 566 1 L 571 10 Z",
	},
	{
		id:        "review-fix",
		label:     "review-fix",
		from:      "review",
		to:        "agent",
		track:     "bottom",
		depth:     1,
		path:      "M 750 0 L 750 56 Q 750 68 738 68 L 554 68 Q 542 68 542 56 L 542 8",
		arrowPath: "M 537 10 L 542 1 L 547 10 Z",
	},
	{
		id:        "pr-fix",
		label:     "PR fix",
		from:      "open_pr",
		to:        "agent",
		track:     "bottom",
		depth:     2,
		path:      "M 850 0 L 850 96 Q 850 108 838 108 L 530 108 Q 518 108 518 96 L 518 8",
		arrowPath: "M 513 10 L 518 1 L 523 10 Z",
	},
}

type workflowCtx struct {
	row           Row
	left          *RunLeft
	recent        []store.Event
	runs          []store.Run
	lastRun       store.Run
	hasWorker     bool
	isSchedule    bool
	isAdoptedPR   bool
	workerReached bool
	workerStages  map[string]WorkflowStage
	planHref      string
	agentHref     string
	checksHref    string
	reviewHref    string
	prHref        string
	prExternal    bool
}

// BuildWorkflow derives a record's declarative workflow graph, stage states,
// subsystem outlines, executor legend, and nested feedback cycle counters from
// row and optional worker outputs left.
func BuildWorkflow(row Row, left *RunLeft) WorkflowView {
	ctx := newWorkflowCtx(row, left)
	stages := make([]WorkflowStage, 0, len(workflowStageSpecs))
	for _, spec := range workflowStageSpecs {
		stages = append(stages, deriveWorkflowStage(spec, ctx))
	}
	hyd := deriveWorkflowHydrator(ctx)
	cycles := deriveWorkflowCycles(ctx)
	var topCycles, bottomCycles []WorkflowCycle
	for _, c := range cycles {
		if c.Track == "top" {
			topCycles = append(topCycles, c)
		} else {
			bottomCycles = append(bottomCycles, c)
		}
	}
	return WorkflowView{
		Stages:       stages,
		Modules:      deriveWorkflowModules(stages),
		Hydrator:     hyd,
		Legend:       deriveWorkflowLegend(stages, hyd),
		TopCycles:    topCycles,
		BottomCycles: bottomCycles,
		Cycles:       cycles,
		Summary:      workflowSummary(stages, hyd, cycles),
	}
}

func newWorkflowCtx(row Row, left *RunLeft) workflowCtx {
	recent := currentAttemptHistory(row.History)
	runs, hasReset := currentAttemptRuns(row.Runs, recent)
	lastRun, hasWorker := lastWorkerRun(runs)
	if hasReset && !hasWorker && !row.Done {
		left = nil
	}
	isSchedule := row.NoPR || row.Ticket.Source == task.SourceSchedule || strings.HasPrefix(row.Source, task.SourceSchedule+":")
	isAdoptedPR := (row.Ticket.Source == task.SourceGitHubPR || strings.HasPrefix(row.Source, task.SourceGitHubPR+":")) &&
		!visitedAny(recent, store.Found, store.Triaged, store.Planned, store.Approval)
	workerReached := hasWorker || (left != nil && !row.Pruned) ||
		row.State == store.Queued || row.State == store.Verified || row.State == store.Fixing ||
		row.State == store.Published || row.State == store.Merged ||
		visitedAny(recent, store.Queued, store.Verified, store.Fixing, store.Published) ||
		row.PR > 0
	var planHref string
	if !isSchedule && !isAdoptedPR && (row.Plan != "" || len(row.Questions) > 0) && row.Key != "" && row.ID != "" {
		planHref = "/" + row.Key + "/record/" + row.ID + "#plan"
	}
	agentHref, checksHref, reviewHref := workerAnchors(row, left)
	var prHref string
	var prExternal bool
	if !row.NoPR && row.PR > 0 {
		if u := httpsURL(row.PRURL); u != "" {
			prHref = u
			prExternal = true
		}
	}
	ctx := workflowCtx{
		row:           row,
		left:          left,
		recent:        recent,
		runs:          runs,
		lastRun:       lastRun,
		hasWorker:     hasWorker,
		isSchedule:    isSchedule,
		isAdoptedPR:   isAdoptedPR,
		workerReached: workerReached,
		planHref:      planHref,
		agentHref:     agentHref,
		checksHref:    checksHref,
		reviewHref:    reviewHref,
		prHref:        prHref,
		prExternal:    prExternal,
	}
	ctx.workerStages = deriveWorkerStages(ctx)
	return ctx
}

func workerAnchors(row Row, left *RunLeft) (agent, checks, review string) {
	if row.Pruned {
		return "", "", ""
	}
	if row.LiveRun != nil {
		p := row.LiveRun
		hasRounds := len(p.Rounds) > 0 || p.Round > len(p.Rounds)
		agent = "#live-progress"
		switch {
		case len(p.RoundChecks) > 0:
			checks = "#live-checks"
		case hasRounds:
			checks = "#live-rounds"
		default:
			checks = "#live-progress"
		}
		switch {
		case len(p.ReviewFindings) > 0:
			review = "#live-review"
		case hasRounds:
			review = "#live-rounds"
		default:
			review = "#live-progress"
		}
		return agent, checks, review
	}
	if left == nil {
		return "", "", ""
	}
	switch {
	case left.Steps != "":
		agent = "#agent-steps"
	case len(left.Rounds) > 0:
		agent = "#rounds"
	default:
		agent = "#how-ended"
	}
	switch {
	case len(left.Checks) > 0:
		checks = "#checks"
	case len(left.Rounds) > 0:
		checks = "#rounds"
	default:
		checks = "#how-ended"
	}
	switch {
	case len(left.Findings) > 0:
		review = "#review"
	case len(left.Rounds) > 0:
		review = "#rounds"
	default:
		review = "#how-ended"
	}
	return agent, checks, review
}

func moduleSpecLabel(id string) string {
	for _, m := range workflowModuleSpecs {
		if m.id == id {
			return m.label
		}
	}
	return ""
}

func stageKindLabel(k StageKind) string {
	switch k {
	case KindLLM:
		return "LLM"
	case KindGo:
		return "Go (0 tok)"
	case KindCLI:
		return "AI CLI"
	case KindHuman:
		return "Human"
	default:
		return string(k)
	}
}

var workflowKindOrder = []StageKind{KindLLM, KindGo, KindCLI, KindHuman}

func deriveWorkflowModules(stages []WorkflowStage) []WorkflowModule {
	byID := make(map[string]WorkflowStage, len(stages))
	for _, st := range stages {
		byID[st.ID] = st
	}
	out := make([]WorkflowModule, 0, len(workflowModuleSpecs))
	for _, ms := range workflowModuleSpecs {
		state := ""
		for _, sp := range workflowStageSpecs {
			if sp.moduleID != ms.id {
				continue
			}
			st := byID[sp.id]
			if st.State == StageActive {
				state = "active"
				break
			}
			if st.State == StageNeed && st.Tone == "fail" {
				state = "fail"
			}
		}
		out = append(out, WorkflowModule{
			ID:    ms.id,
			Label: ms.label,
			State: state,
		})
	}
	return out
}

func deriveWorkflowLegend(stages []WorkflowStage, hyd WorkflowHydrator) []WorkflowLegendItem {
	counts := make(map[StageKind]int, len(workflowKindOrder))
	for _, st := range stages {
		counts[st.Kind]++
	}
	counts[hyd.Native.Kind]++
	counts[hyd.MCP.Kind]++
	out := make([]WorkflowLegendItem, 0, len(workflowKindOrder))
	for _, k := range workflowKindOrder {
		out = append(out, WorkflowLegendItem{
			Kind:  k,
			Label: stageKindLabel(k),
			Count: counts[k],
		})
	}
	return out
}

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
	hasWarn := outcome == "failed" || h.MCPWarnings > 0 || h.LinkWarnings > 0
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
	case h.HasBundle && h.TotalLinks == 0 && !h.MCPTicketMode:
		st.State, st.Kind, st.Caption = StageSkipped, KindGo, "no links"
	case ctx.row.State == store.Found || ctx.row.State == store.Triaged:
		st.State, st.Kind = StageTodo, KindLLM
		if h.TotalLinks > 0 {
			st.Caption = fmt.Sprintf("%d/%d links", h.HydratedLinks, h.TotalLinks)
		} else {
			st.Caption = "pending"
		}
	default:
		st.State, st.Kind = StageSkipped, KindGo
		if (h.HasBundle && h.TotalLinks > 0) || h.MCPTicketMode {
			st.Caption = "not run"
		} else {
			st.Caption = "no links"
		}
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
