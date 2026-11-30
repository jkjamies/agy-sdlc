package orchestrator

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
	"github.com/jkjamies/agy-sdlc/internal/planner/planner"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/publisher/flow"
)

// failingTriager counts its calls, and fails every one.
type failingTriager struct {
	calls     int
	published func() int
	seen      []int
}

func (f *failingTriager) Triage(context.Context, planner.Input) (Triage, error) {
	f.calls++
	if f.published != nil {
		f.seen = append(f.seen, f.published())
	}
	return Triage{}, errors.New("ollama: connection refused")
}

func TestAFailingModelHoldsNothingUp(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	toPublished(t, e) // without a model
	// A fix round finishes, while two older records wait for triage.
	fix := task.Task{ID: "kodalitywasm-pr7-r1", Kind: task.KindResolve, PR: &task.PullRequest{Number: 7, Round: 1}}
	e.gh.plans = []flow.Plan{{Task: &fix}}
	e.tick(t)
	e.want(t, store.Fixing)
	e.work(t, task.ReadyForPR, "clean")
	for _, key := range []string{"KW-1", "KW-2"} {
		tk := tickets.Ticket{Source: "jira", Key: key, Title: "Old", Body: "Still to do.", Repo: "kodalitywasm"}
		e.src.tickets[key] = tk
		if err := e.table.Put(store.Record{ID: key, Source: "jira", State: store.Found, Ticket: tk, Created: time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)}); err != nil {
			t.Fatal(err)
		}
	}
	tr := &failingTriager{published: func() int { return len(e.gh.published) }}
	e.o.Triager = tr
	e.o.Tick(ctx)
	if tr.calls != 1 {
		t.Fatalf("%d model calls; after one fails, the rest of the pass makes none", tr.calls)
	}
	if tr.seen[0] != 2 {
		t.Fatalf("the model was called with %d publishes done; work that needs no model goes first", tr.seen[0])
	}
	if r := e.want(t, store.Published); r.Task.ID != fix.ID {
		t.Fatalf("record = %+v", r)
	}
}

type stageModelBot struct{}

func (stageModelBot) Route(context.Context, planner.Input, []repoconfig.Config) ([]string, error) {
	return []string{"kodalitywasm"}, nil
}

func (stageModelBot) RouteStage(context.Context, planner.Input, []repoconfig.Config) ([]string, *StageRun, error) {
	return []string{"kodalitywasm"}, &StageRun{
		Model:        task.Model{ID: "gemini-3.8-flash-high"},
		Rounds:       1,
		Usage:        task.Usage{Input: 100, Output: 20, Thinking: 5, CacheRead: 30},
		AgentSeconds: 1.5,
		Why:          "route fast",
	}, nil
}

func (stageModelBot) Triage(context.Context, planner.Input) (Triage, error) {
	return Triage{Workable: true, Kind: "bugfix", Risk: "low", Reason: "ok"}, nil
}

func (stageModelBot) TriageStage(context.Context, planner.Input) (Triage, *StageRun, error) {
	return Triage{Workable: true, Kind: "bugfix", Risk: "low", Reason: "ok"}, &StageRun{
		Model:        task.Model{ID: "gemini-3.8-flash-high"},
		Rounds:       2,
		Usage:        task.Usage{Input: -10, Output: 50, Thinking: 10, CacheRead: 60},
		AgentSeconds: 999_999,
		Why:          "triage rule",
	}, nil
}

func (stageModelBot) Plan(context.Context, planner.Input) (string, error) {
	return "1. Edit", nil
}

func (stageModelBot) GrillPlanStage(_ context.Context, in planner.Input) (string, []string, *StageRun, error) {
	plan := "1. Edit"
	if in.PriorPlan != "" {
		plan = "1. Edit replanned"
	}
	return plan, nil, &StageRun{
		Model:        task.Model{ID: "gemini-4-argon"},
		Rounds:       3,
		Usage:        task.Usage{Input: 300, Output: 80},
		AgentSeconds: 4.25,
		Why:          "plan strong",
	}, nil
}

func TestStageRunsRecordedSeparatelyAcrossRouteTriagePlanReplanRunAndFix(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tk := e.src.tickets["KW-12"]
	tk.Repo = ""
	e.src.tickets["KW-12"] = tk
	e.src.postedAt = e.o.Now()
	e.o.NeedsApproval = func(store.Record) bool { return true }
	e.o.RouteRepos = func() ([]repoconfig.Config, error) {
		return []repoconfig.Config{
			{Name: "kodalitywasm", CloneURL: "https://github.com/o/r.git", BaseBranch: "main"},
			{Name: "web", CloneURL: "https://github.com/o/web.git", BaseBranch: "main"},
		}, nil
	}
	var bot stageModelBot
	e.o.Triager, e.o.Planner = bot, bot

	e.tick(t) // route + triage -> Triaged
	rec := e.want(t, store.Triaged)
	if len(rec.Runs) != 2 || rec.Attempts != 0 || rec.Failures != 0 {
		t.Fatalf("after triage: runs=%+v attempts=%d failures=%d", rec.Runs, rec.Attempts, rec.Failures)
	}
	if rec.Runs[0].Stage != "route" || rec.Runs[0].TaskID != "" || rec.Runs[0].Why != "route fast" {
		t.Fatalf("route run = %+v", rec.Runs[0])
	}
	if rec.Runs[1].Stage != "triage" || rec.Runs[1].Usage.Input != 0 || rec.Runs[1].AgentSeconds != maxRunSeconds {
		t.Fatalf("triage run = %+v (want clamped Input=0, AgentSeconds=maxRunSeconds)", rec.Runs[1])
	}

	e.tick(t) // plan -> Planned
	e.want(t, store.Planned)
	e.tick(t) // Planned -> Approval
	e.want(t, store.Approval)

	// An owner /replan comment during Approval triggers a replan cycle with a second "plan" run.
	e.src.remarks = []tickets.Remark{{
		ByOwner: true,
		Created: e.o.Now(),
		Body:    "/replan Please update tests too.",
	}}
	e.tick(t) // Approval -> Triaged
	e.want(t, store.Triaged)
	e.src.remarks = nil
	e.src.postedAt = e.o.Now()
	e.tick(t) // Triaged -> Planned (second plan run)
	rec = e.want(t, store.Planned)
	if len(rec.Runs) != 4 || rec.Runs[2].Stage != "plan" || rec.Runs[3].Stage != "plan" || rec.Attempts != 0 {
		t.Fatalf("after replan: runs=%+v attempts=%d", rec.Runs, rec.Attempts)
	}

	e.tick(t) // Planned -> Approval
	e.want(t, store.Approval)
	if _, err := e.o.Approve("KW-12"); err != nil {
		t.Fatal(err)
	}
	e.tick(t) // ApprovedLocally -> Queued
	rec = e.want(t, store.Queued)
	if rec.Attempts != 1 {
		t.Fatalf("attempts = %d, want 1", rec.Attempts)
	}

	e.uses("KW-12", 500, 1)
	e.work(t, task.ReadyForPR, "done")
	e.tick(t) // Published (records "run")
	rec = e.want(t, store.Published)

	fix := task.Task{ID: "kodalitywasm-pr7-r1", Kind: task.KindResolve, PR: &task.PullRequest{Number: 7, Round: 1}}
	e.gh.plans = []flow.Plan{{Task: &fix}}
	e.tick(t) // Fixing
	e.want(t, store.Fixing)
	e.uses("kodalitywasm-pr7-r1", 300, 1)
	e.work(t, task.ReadyForPR, "fixed")
	e.tick(t) // Published (records "fix")
	rec = e.want(t, store.Published)

	wantStages := []string{"route", "triage", "plan", "plan", "run", "fix"}
	if rec.Total.Runs != len(wantStages) || len(rec.Runs) != len(wantStages) {
		t.Fatalf("total runs=%d len(Runs)=%d, want %d", rec.Total.Runs, len(rec.Runs), len(wantStages))
	}
	for i, wantStage := range wantStages {
		if got := rec.Runs[i].StageName(); got != wantStage {
			t.Errorf("Runs[%d].StageName() = %q, want %q", i, got, wantStage)
		}
	}
}

type stagePlannerOnly struct {
	plan string
	sr   *StageRun
}

func (s *stagePlannerOnly) Plan(context.Context, planner.Input) (string, error) {
	return s.plan, nil
}

func (s *stagePlannerOnly) PlanStage(context.Context, planner.Input) (string, *StageRun, error) {
	return s.plan, s.sr, nil
}

type grillerOnly struct {
	plan      string
	questions []string
}

func (g *grillerOnly) Plan(context.Context, planner.Input) (string, error) {
	return g.plan, nil
}

func (g *grillerOnly) GrillPlan(context.Context, planner.Input) (string, []string, error) {
	return g.plan, g.questions, nil
}

func TestStagePlannerAndGrillerFallbacksAndOutcomes(t *testing.T) {
	t.Parallel()
	if got := routeOutcome(nil); got != "unrouted" {
		t.Fatalf("routeOutcome(nil) = %q, want unrouted", got)
	}
	if got := routeOutcome([]string{"kodalitywasm"}); got != "routed" {
		t.Fatalf("routeOutcome(nonempty) = %q, want routed", got)
	}
	if got := triageOutcome(Triage{Workable: false}); got != "declined" {
		t.Fatalf("triageOutcome(false) = %q, want declined", got)
	}
	if got := triageOutcome(Triage{Workable: true}); got != "workable" {
		t.Fatalf("triageOutcome(true) = %q, want workable", got)
	}
	if got := planOutcome([]string{"which mode?"}); got != "questions" {
		t.Fatalf("planOutcome(questions) = %q, want questions", got)
	}
	if got := planOutcome(nil); got != "planned" {
		t.Fatalf("planOutcome(nil) = %q, want planned", got)
	}

	e1 := newEnv(t)
	e1.o.NeedsApproval = func(store.Record) bool { return true }
	e1.o.Planner = &stagePlannerOnly{
		plan: "step 1",
		sr: &StageRun{
			Model:        task.Model{ID: "m-stage-plan"},
			Rounds:       2,
			Usage:        task.Usage{Input: 120, Output: 30},
			AgentSeconds: 1.5,
			Why:          "plan stage",
		},
	}
	e1.tick(t) // Found -> Triaged
	e1.tick(t) // Triaged -> Planned (StagePlanner)
	e1.tick(t) // Planned -> Approval
	rec1 := e1.want(t, store.Approval)
	if len(rec1.Runs) != 1 || rec1.Runs[0].Stage != "plan" || rec1.Runs[0].Outcome != "planned" || rec1.Runs[0].Model.ID != "m-stage-plan" {
		t.Fatalf("StagePlanner runs = %+v", rec1.Runs)
	}

	e2 := newEnv(t)
	e2.o.NeedsApproval = func(store.Record) bool { return true }
	e2.o.Planner = &grillerOnly{plan: "draft plan", questions: []string{"which db?"}}
	e2.tick(t) // Found -> Triaged
	e2.tick(t) // Triaged -> Planned (Griller)
	e2.tick(t) // Planned -> Approval
	rec2 := e2.want(t, store.Approval)
	if len(rec2.Runs) != 0 {
		t.Fatalf("plain Griller recorded unexpected runs = %+v", rec2.Runs)
	}
}

type stageRouterOnly struct {
	routed []string
	sr     *StageRun
}

func (s *stageRouterOnly) Triage(context.Context, planner.Input) (Triage, error) {
	return Triage{Workable: true, Kind: "feature", Risk: "low", Reason: "ok"}, nil
}

func (s *stageRouterOnly) RouteStage(context.Context, planner.Input, []repoconfig.Config) ([]string, *StageRun, error) {
	return s.routed, s.sr, nil
}

func TestStageRouterOnlyWorksWithoutLegacyRouter(t *testing.T) {
	t.Parallel()
	candidates := []repoconfig.Config{
		{Name: "kodalitywasm", CloneURL: "https://github.com/o/r.git", BaseBranch: "main"},
		{Name: "web", CloneURL: "https://github.com/o/web.git", BaseBranch: "main"},
	}
	triager := &stageRouterOnly{
		routed: []string{"kodalitywasm"},
		sr: &StageRun{
			Model: task.Model{ID: "m-stage-route"},
			Usage: task.Usage{Input: 80, Output: 12},
			Why:   "route stage",
		},
	}

	e := newEnv(t)
	tk := e.src.tickets["KW-12"]
	tk.Repo = ""
	e.src.tickets["KW-12"] = tk
	e.o.Triager = triager
	e.o.RouteRepos = func() ([]repoconfig.Config, error) { return candidates, nil }

	e.tick(t)
	rec := e.want(t, store.Triaged)
	if rec.Ticket.Repo != "kodalitywasm" || len(rec.Runs) != 1 || rec.Runs[0].Stage != "route" || rec.Runs[0].Model.ID != "m-stage-route" {
		t.Fatalf("sync StageRouter record = repo=%q runs=%+v", rec.Ticket.Repo, rec.Runs)
	}

	pool := NewModelPool(1)
	defer pool.Close()
	woke := make(chan struct{}, 1)
	pool.SetWake(func() {
		select {
		case woke <- struct{}{}:
		default:
		}
	})
	poolRec := store.Record{ID: "KW-13", State: store.Found, Ticket: tickets.Ticket{Key: "KW-13"}}
	if !pool.SubmitFound(context.Background(), poolRec, candidates, nil, triager) {
		t.Fatal("SubmitFound() = false")
	}
	select {
	case <-woke:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for ModelPool.SubmitFound")
	}
	results := pool.Drain()
	if len(results) != 1 || results[0].err != nil || len(results[0].routed) != 1 || results[0].routed[0] != "kodalitywasm" {
		t.Fatalf("ModelPool StageRouter results = %+v", results)
	}
	if results[0].routeRun == nil || results[0].routeRun.Model.ID != "m-stage-route" {
		t.Fatalf("ModelPool routeRun = %+v", results[0].routeRun)
	}
}

type failingStageBot struct {
	routeErr  error
	routeRun  *StageRun
	triageErr error
	triageRun *StageRun
	planErr   error
	planRun   *StageRun
}

func (b *failingStageBot) Route(context.Context, planner.Input, []repoconfig.Config) ([]string, error) {
	return []string{"kodalitywasm"}, b.routeErr
}

func (b *failingStageBot) RouteStage(context.Context, planner.Input, []repoconfig.Config) ([]string, *StageRun, error) {
	if b.routeErr != nil {
		return nil, b.routeRun, b.routeErr
	}
	return []string{"kodalitywasm"}, b.routeRun, nil
}

func (b *failingStageBot) Triage(context.Context, planner.Input) (Triage, error) {
	return Triage{Workable: true, Kind: "bugfix", Risk: "low", Reason: "ok"}, b.triageErr
}

func (b *failingStageBot) TriageStage(context.Context, planner.Input) (Triage, *StageRun, error) {
	if b.triageErr != nil {
		return Triage{}, b.triageRun, b.triageErr
	}
	return Triage{Workable: true, Kind: "bugfix", Risk: "low", Reason: "ok"}, b.triageRun, nil
}

func (b *failingStageBot) Plan(context.Context, planner.Input) (string, error) {
	return "1. Edit", b.planErr
}

func (b *failingStageBot) GrillPlanStage(context.Context, planner.Input) (string, []string, *StageRun, error) {
	if b.planErr != nil {
		return "", nil, b.planRun, b.planErr
	}
	return "1. Edit", nil, b.planRun, nil
}

func TestStageRunsRecordedOnStageFailureAndPool(t *testing.T) {
	t.Parallel()
	candidates := []repoconfig.Config{
		{Name: "kodalitywasm", CloneURL: "https://github.com/o/r.git", BaseBranch: "main"},
		{Name: "web", CloneURL: "https://github.com/o/web.git", BaseBranch: "main"},
	}

	t.Run("sync stage failure and retry accumulates runs", func(t *testing.T) {
		e := newEnv(t)
		tk := e.src.tickets["KW-12"]
		tk.Repo = ""
		e.src.tickets["KW-12"] = tk
		e.src.postedAt = e.o.Now()
		e.o.RouteRepos = func() ([]repoconfig.Config, error) { return candidates, nil }

		bot := &failingStageBot{
			routeErr:  errors.New("invalid route"),
			routeRun:  &StageRun{Model: task.Model{ID: "m-route"}, Rounds: 1, Usage: task.Usage{Input: 100, Output: 20}, Why: "route fast"},
			triageRun: &StageRun{Model: task.Model{ID: "m-triage"}, Rounds: 1, Usage: task.Usage{Input: 200, Output: 40}, Why: "triage fast"},
			planRun:   &StageRun{Model: task.Model{ID: "m-plan"}, Rounds: 1, Usage: task.Usage{Input: 500, Output: 100}, Why: "plan strong"},
		}
		e.o.Triager, e.o.Planner = bot, bot

		if err := e.o.Tick(ctx); err == nil {
			t.Fatal("Tick() error = nil, want route failure")
		}
		rec := e.want(t, store.Found)
		if rec.Failures != 1 || len(rec.Runs) != 1 || rec.Total.Runs != 1 || rec.Total.Usage.Input != 100 {
			t.Fatalf("after failed route: failures=%d runs=%+v total=%+v", rec.Failures, rec.Runs, rec.Total)
		}
		if rec.Runs[0].Stage != "route" || rec.Runs[0].Outcome != "failed" {
			t.Fatalf("Runs[0] = %+v, want route failed", rec.Runs[0])
		}

		bot.routeErr = nil
		bot.triageErr = errors.New("invalid triage")
		if err := e.o.Tick(ctx); err == nil {
			t.Fatal("Tick() error = nil, want triage failure")
		}
		rec = e.want(t, store.Found)
		if rec.Failures != 2 || len(rec.Runs) != 3 || rec.Total.Runs != 3 || rec.Total.Usage.Input != 400 {
			t.Fatalf("after failed triage: failures=%d runs=%+v total=%+v", rec.Failures, rec.Runs, rec.Total)
		}
		if rec.Runs[1].Stage != "route" || rec.Runs[1].Outcome != "routed" || rec.Runs[2].Stage != "triage" || rec.Runs[2].Outcome != "failed" {
			t.Fatalf("runs after triage fail = %+v", rec.Runs)
		}

		bot.triageErr = nil
		bot.planErr = errors.New("empty plan")
		e.tick(t) // Found -> Triaged (repo already persisted on the record, so only triage retries)
		rec = e.want(t, store.Triaged)
		if len(rec.Runs) != 4 || rec.Runs[3].Stage != "triage" || rec.Runs[3].Outcome != "workable" {
			t.Fatalf("after Triaged: runs=%+v, want 4 runs ending with triage workable", rec.Runs)
		}
		if err := e.o.Tick(ctx); err == nil {
			t.Fatal("Tick() error = nil, want plan failure")
		}
		rec = e.want(t, store.Triaged)
		if rec.Failures != 1 || len(rec.Runs) != 5 || rec.Runs[4].Stage != "plan" || rec.Runs[4].Outcome != "failed" || rec.Runs[4].Usage.Input != 500 {
			t.Fatalf("after failed plan: failures=%d runs=%+v", rec.Failures, rec.Runs)
		}

		bot.planErr = nil
		e.tick(t) // Triaged -> Planned
		rec = e.want(t, store.Planned)
		if len(rec.Runs) != 6 || rec.Total.Runs != 6 || rec.Runs[5].Stage != "plan" || rec.Runs[5].Outcome != "planned" {
			t.Fatalf("after plan retry: runs=%+v total=%+v", rec.Runs, rec.Total)
		}
	})

	t.Run("pool preserves failed stage telemetry across found and plan", func(t *testing.T) {
		e := newEnv(t)
		pool := NewModelPool(1)
		defer pool.Close()
		woke := make(chan struct{}, 1)
		pool.SetWake(func() {
			select {
			case woke <- struct{}{}:
			default:
			}
		})

		bot := &failingStageBot{
			routeErr:  errors.New("invalid route"),
			routeRun:  &StageRun{Model: task.Model{ID: "m-route"}, Rounds: 1, Usage: task.Usage{Input: 100, Output: 20}, Why: "route fast"},
			triageRun: &StageRun{Model: task.Model{ID: "m-triage"}, Rounds: 1, Usage: task.Usage{Input: 200, Output: 40}, Why: "triage fast"},
			planRun:   &StageRun{Model: task.Model{ID: "m-plan"}, Rounds: 1, Usage: task.Usage{Input: 500, Output: 100}, Why: "plan strong"},
		}

		recA := store.Record{ID: "KW-20", State: store.Found, Ticket: tickets.Ticket{Key: "KW-20"}}
		if !pool.SubmitFound(ctx, recA, candidates, nil, bot) {
			t.Fatal("SubmitFound(route fail) = false")
		}
		waitPoolWake(t, woke)
		results := pool.Drain()
		if len(results) != 1 || e.o.applyModelResult(&recA, results[0], e.o.Now()) == nil {
			t.Fatalf("applyModelResult(route fail) results=%+v", results)
		}
		if recA.Failures != 1 || len(recA.Runs) != 1 || recA.Runs[0].Stage != "route" || recA.Runs[0].Outcome != "failed" || recA.Runs[0].Usage.Input != 100 {
			t.Fatalf("pool failed route rec = failures:%d runs:%+v", recA.Failures, recA.Runs)
		}

		bot.routeErr = nil
		bot.triageErr = errors.New("invalid triage")
		recB := store.Record{ID: "KW-21", State: store.Found, Ticket: tickets.Ticket{Key: "KW-21"}}
		if !pool.SubmitFound(ctx, recB, candidates, nil, bot) {
			t.Fatal("SubmitFound(triage fail) = false")
		}
		waitPoolWake(t, woke)
		results = pool.Drain()
		if len(results) != 1 || e.o.applyModelResult(&recB, results[0], e.o.Now()) == nil {
			t.Fatalf("applyModelResult(triage fail) results=%+v", results)
		}
		if recB.Failures != 1 || len(recB.Runs) != 2 {
			t.Fatalf("pool failed triage rec = failures:%d runs:%+v", recB.Failures, recB.Runs)
		}
		if recB.Runs[0].Stage != "route" || recB.Runs[0].Outcome != "routed" || recB.Runs[1].Stage != "triage" || recB.Runs[1].Outcome != "failed" {
			t.Fatalf("pool failed triage runs = %+v", recB.Runs)
		}

		bot.planErr = errors.New("empty plan")
		recC := store.Record{ID: "KW-22", State: store.Triaged, Ticket: tickets.Ticket{Key: "KW-22", Repo: "kodalitywasm"}}
		if !pool.SubmitPlan(ctx, recC, bot) {
			t.Fatal("SubmitPlan(plan fail) = false")
		}
		waitPoolWake(t, woke)
		results = pool.Drain()
		if len(results) != 1 || e.o.applyModelResult(&recC, results[0], e.o.Now()) == nil {
			t.Fatalf("applyModelResult(plan fail) results=%+v", results)
		}
		if recC.Failures != 1 || len(recC.Runs) != 1 || recC.Runs[0].Stage != "plan" || recC.Runs[0].Outcome != "failed" || recC.Runs[0].Usage.Input != 500 {
			t.Fatalf("pool failed plan rec = failures:%d runs:%+v", recC.Failures, recC.Runs)
		}
	})
}

func TestMultiRepoChildOwnershipEnforcedForSingleRepoTicket(t *testing.T) {
	t.Parallel()
	// 1. In Approval (reread), changing a multi-repo ticket (primary on A,
	// active child on B) to single-repo Repo="B" with empty Repos closes
	// primary rather than queueing duplicate work on B, while child B stays.
	e := newEnv(t)
	e.o.Repos = func(name string) (repoconfig.Config, error) {
		return repoconfig.Config{Name: name, BaseBranch: "main"}, nil
	}
	e.src.postedAt = time.Date(2026, 10, 13, 18, 0, 0, 0, time.UTC)
	e.src.tickets["KW-12"] = tickets.Ticket{
		Source: "jira", Key: "KW-12", Title: "Shared work", Body: "Details",
		Repo: "repo-a", Repos: []string{"repo-a", "repo-b"},
	}
	toApproval(t, e)
	childID := RecordIDForRepo(e.src.tickets["KW-12"], "repo-b")
	child, ok, err := e.table.Get(childID)
	if err != nil || !ok || child.State.Final() {
		t.Fatalf("child record = %+v, %v, %v", child, ok, err)
	}

	// Switch ticket to single-repo Repo="repo-b", Repos=nil.
	e.src.tickets["KW-12"] = tickets.Ticket{
		Source: "jira", Key: "KW-12", Title: "Shared work", Body: "Details",
		Repo: "repo-b",
	}
	e.tick(t)
	if r := e.want(t, store.Closed); r.Reason != "the ticket no longer qualifies" {
		t.Fatalf("primary after switch to child-owned single repo = %s (%q), want closed", r.State, r.Reason)
	}
	child, _, _ = e.table.Get(childID)
	if child.State == store.Closed || child.Ticket.Repo != "repo-b" {
		t.Fatalf("child after switch to its own single repo = %+v", child)
	}

	// 2. In Found (applyMultiRepo), a primary record with Repo="repo-b" and
	// empty Repos also enforces claimedByChild when child repo-b is active.
	e2 := newEnv(t)
	e2.o.Repos = func(name string) (repoconfig.Config, error) {
		return repoconfig.Config{Name: name, BaseBranch: "main"}, nil
	}
	now := e2.o.Now()
	tkSingle := tickets.Ticket{Source: "jira", Key: "KW-20", Title: "Single", Body: "Body", Repo: "repo-b"}
	e2.src.tickets = map[string]tickets.Ticket{"KW-20": tkSingle}
	primary := store.Record{ID: RecordID(tkSingle), Source: "jira", State: store.Found, Ticket: tickets.Ticket{Source: "jira", Key: "KW-20", Title: "Single", Body: "Body"}, Created: now}
	childRec := store.Record{ID: RecordIDForRepo(tkSingle, "repo-b"), Source: "jira", State: store.Triaged, Ticket: tkSingle, Created: now}
	if err := e2.table.Put(primary); err != nil {
		t.Fatal(err)
	}
	if err := e2.table.Put(childRec); err != nil {
		t.Fatal(err)
	}
	e2.tick(t)
	gotPrimary, _, _ := e2.table.Get(primary.ID)
	if gotPrimary.State != store.Closed {
		t.Fatalf("primary in Found with child-owned single repo = %s (%q), want closed", gotPrimary.State, gotPrimary.Reason)
	}

	// 3. Switching to single-repo Repo="repo-c" (not owned by any child)
	// closes child repo-b while allowing primary to take repo-c.
	e3 := newEnv(t)
	e3.o.Repos = func(name string) (repoconfig.Config, error) {
		return repoconfig.Config{Name: name, BaseBranch: "main"}, nil
	}
	e3.src.postedAt = time.Date(2026, 10, 13, 18, 0, 0, 0, time.UTC)
	e3.src.tickets["KW-12"] = tickets.Ticket{
		Source: "jira", Key: "KW-12", Title: "Shared work", Body: "Details",
		Repo: "repo-a", Repos: []string{"repo-a", "repo-b"},
	}
	toApproval(t, e3)
	e3.src.tickets["KW-12"] = tickets.Ticket{
		Source: "jira", Key: "KW-12", Title: "Shared work", Body: "Details",
		Repo: "repo-c",
	}
	e3.tick(t)
	if r := e3.want(t, store.Found); r.Ticket.Repo != "repo-a" {
		// Approval -> Found preserves old repo on rec until stepFoundSync rereads and updates it.
		t.Fatalf("primary after switch to unowned single repo = %+v", r)
	}
	e3.tick(t)
	if r := e3.want(t, store.Triaged); r.Ticket.Repo != "repo-c" {
		t.Fatalf("primary after Found step on unowned single repo = %+v, want repo-c", r)
	}
	child3, _, _ := e3.table.Get(RecordIDForRepo(e3.src.tickets["KW-12"], "repo-b"))
	if child3.State != store.Closed {
		t.Fatalf("child repo-b after switch to repo-c = %s, want closed", child3.State)
	}
}
