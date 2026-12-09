package page

import (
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
	case hasAnyChecks(left):
		checks = "#checks"
	case len(left.Rounds) > 0:
		checks = "#rounds"
	default:
		checks = "#how-ended"
	}
	switch {
	case hasAnyReview(left):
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
