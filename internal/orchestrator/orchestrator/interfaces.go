package orchestrator

import (
	"context"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/notify"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/planner/planner"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/publisher/flow"
	"github.com/jkjamies/agy-sdlc/internal/publisher/resolve"
)

// Table is the task table.
type Table interface {
	Get(id string) (store.Record, bool, error)
	Put(store.Record) error
	List() ([]store.Record, error)
}

// Queue is the hand-off to the worker.
type Queue interface {
	Push(task.Task) error
	Pending(id string) (bool, error)
	Finished(id string) (bool, error)
	Results() ([]queue.Done, []string, error)
	Ack(name string) error
	Cancel(id string) (queue.CancelOutcome, error)
}

// GitHub is what the orchestrator does on GitHub, in the owner's name, using
// the pinned account when set or failing closed on unbound repos.
type GitHub interface {
	Publish(ctx context.Context, account string, t task.Task) (flow.Published, error)
	PlanRound(ctx context.Context, repo, account string, number int, risk string) (flow.Plan, error)
	ObservePR(ctx context.Context, repo, account string, number int) (flow.PRReviewObservation, error)
	State(ctx context.Context, repo, account string, number int) (flow.PRState, error)
	HandOff(ctx context.Context, repo, account string, number int, why string) error
	Adopt(ctx context.Context, repo, account string, number int, agentOpened bool) (resolve.PR, error)
	Disconnect(ctx context.Context, repo, account string, number int) error
}

// StageRun is model telemetry from one orchestrator pre-worker stage turn.
type StageRun = planner.StageRun

// Triage judges whether a ticket is work the agent should take.
type Triage = planner.Triage

// Triager and Planner are the steps a model can take. Without one, every
// ticket is workable and goes to the agent as written.
type Triager interface {
	Triage(ctx context.Context, in planner.Input) (Triage, error)
}

// StageTriager returns pre-worker triage telemetry alongside the decision.
type StageTriager interface {
	TriageStage(ctx context.Context, in planner.Input) (Triage, *StageRun, error)
}

// Router infers which of the configured repositories a ticket targets when
// its labels and components don't name them and more than one repository is
// configured. Returning no repositories leaves the ticket waiting for the
// owner to name one.
type Router interface {
	Route(ctx context.Context, in planner.Input, repos []repoconfig.Config) ([]string, error)
}

// StageRouter returns pre-worker routing telemetry alongside routed repositories.
type StageRouter interface {
	RouteStage(ctx context.Context, in planner.Input, repos []repoconfig.Config) ([]string, *StageRun, error)
}

// Planner writes a plan for the change, which the agent gets with the ticket.
type Planner interface {
	Plan(ctx context.Context, in planner.Input) (string, error)
}

// StagePlanner returns pre-worker planning telemetry alongside the written plan.
type StagePlanner interface {
	PlanStage(ctx context.Context, in planner.Input) (string, *StageRun, error)
}

// Griller inspects the codebase and ticket before planning to surface open
// questions (with recommended default assumptions) alongside the draft plan.
type Griller interface {
	GrillPlan(ctx context.Context, in planner.Input) (plan string, questions []string, err error)
}

// StageGriller returns pre-worker planning telemetry alongside the draft plan
// and open questions.
type StageGriller interface {
	GrillPlanStage(ctx context.Context, in planner.Input) (plan string, questions []string, run *StageRun, err error)
}

// PlanResult holds the prose plan, open questions, inspected checkout commit
// SHA, and verified symbol-anchored target hints produced by planning.
type PlanResult = planner.PlanResult

// StageTargetGriller returns pre-worker planning telemetry alongside the
// structured plan, open questions, inspected commit SHA, and verified
// symbol-anchored target hints.
type StageTargetGriller interface {
	TargetPlanStage(ctx context.Context, in planner.Input) (PlanResult, *StageRun, error)
}

// CombinedTriagePlan holds the decision and draft plan from a single-pass
// triage and planning turn.
type CombinedTriagePlan = planner.CombinedTriagePlan

// CombinedTriager runs triage and planning in a single repository pass when
// paired with a compatible Planner.
type CombinedTriager interface {
	CanCombine(other any) bool
	TriageAndPlan(ctx context.Context, in planner.Input) (CombinedTriagePlan, error)
}

// StageCombinedTriager returns pre-worker telemetry alongside a single-pass
// triage and planning result.
type StageCombinedTriager interface {
	CanCombine(other any) bool
	TriageAndPlanStage(ctx context.Context, in planner.Input) (CombinedTriagePlan, *StageRun, error)
}

// CheckoutHydrator reports whether a Triager or Planner runs unified
// post-route hydration (native Layer 1 + opt-in Layer 2 MCP) itself on its
// shared read-only repository checkout.
type CheckoutHydrator interface {
	HandlesHydration() bool
}

var (
	_ Triager              = planner.Agents{}
	_ StageTriager         = planner.Agents{}
	_ Router               = planner.Agents{}
	_ StageRouter          = planner.Agents{}
	_ Planner              = planner.Agents{}
	_ StagePlanner         = planner.Agents{}
	_ Triager              = (*planner.Agy)(nil)
	_ StageTriager         = (*planner.Agy)(nil)
	_ CombinedTriager      = (*planner.Agy)(nil)
	_ StageCombinedTriager = (*planner.Agy)(nil)
	_ Router               = (*planner.Agy)(nil)
	_ StageRouter          = (*planner.Agy)(nil)
	_ Planner              = (*planner.Agy)(nil)
	_ StagePlanner         = (*planner.Agy)(nil)
	_ Griller              = (*planner.Agy)(nil)
	_ StageGriller         = (*planner.Agy)(nil)
	_ StageTargetGriller   = (*planner.Agy)(nil)
	_ CheckoutHydrator     = (*planner.Agy)(nil)
)

// TeamsPoster posts a record's root thread card and its state changes to a
// Teams channel.
type TeamsPoster interface {
	PostThread(ctx context.Context, th notify.TeamsThread) error
	PostReply(ctx context.Context, r notify.TeamsReply) error
}

// teamsProvider lets serve read the Teams webhook URL from the config on
// each pass, so a change on the setup page takes effect on the next pass.
type teamsProvider interface {
	Poster() (TeamsPoster, error)
}
