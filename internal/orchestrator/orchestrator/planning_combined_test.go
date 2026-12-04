package orchestrator

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
	"github.com/jkjamies/agy-sdlc/internal/planner/planner"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

type nonComparableFake struct {
	tags []string
}

func (f nonComparableFake) Triage(context.Context, planner.Input) (Triage, error) {
	return Triage{Workable: true, Kind: "bugfix", Risk: "low", Reason: strings.Join(f.tags, ",")}, nil
}

func (f nonComparableFake) Plan(context.Context, planner.Input) (string, error) {
	return "1. Edit", nil
}

type plainCombinedBot struct {
	tags []string
	res  CombinedTriagePlan
	err  error
}

func (b plainCombinedBot) Triage(context.Context, planner.Input) (Triage, error) {
	return Triage{}, errors.New("separate Triage should not be called")
}

func (b plainCombinedBot) Plan(context.Context, planner.Input) (string, error) {
	return "", errors.New("separate Plan should not be called")
}

func (b plainCombinedBot) CanCombine(p any) bool {
	_, ok := p.(plainCombinedBot)
	return ok
}

func (b plainCombinedBot) TriageAndPlan(context.Context, planner.Input) (CombinedTriagePlan, error) {
	return b.res, b.err
}

type stageCombinedBot struct {
	mu       sync.Mutex
	seen     []planner.Input
	planSeen []planner.Input
	combFn   func(in planner.Input) (CombinedTriagePlan, *StageRun, error)
	planFn   func(in planner.Input) (string, []string, *StageRun, error)
}

func (b *stageCombinedBot) Triage(context.Context, planner.Input) (Triage, error) {
	return Triage{}, errors.New("separate Triage should not be called")
}

func (b *stageCombinedBot) Plan(context.Context, planner.Input) (string, error) {
	return "", errors.New("separate Plan should not be called")
}

func (b *stageCombinedBot) GrillPlanStage(_ context.Context, in planner.Input) (string, []string, *StageRun, error) {
	b.mu.Lock()
	b.planSeen = append(b.planSeen, in)
	fn := b.planFn
	b.mu.Unlock()
	if fn != nil {
		return fn(in)
	}
	return "1. Replanned", nil, &StageRun{Model: task.Model{ID: "m-plan"}, Rounds: 1, Usage: task.Usage{Input: 100, Output: 20}, Why: "plan"}, nil
}

func (b *stageCombinedBot) CanCombine(p any) bool {
	other, ok := p.(*stageCombinedBot)
	return ok && other == b
}

func (b *stageCombinedBot) TriageAndPlanStage(_ context.Context, in planner.Input) (CombinedTriagePlan, *StageRun, error) {
	b.mu.Lock()
	b.seen = append(b.seen, in)
	fn := b.combFn
	b.mu.Unlock()
	if fn != nil {
		return fn(in)
	}
	return CombinedTriagePlan{
		Triage: Triage{Workable: true, Kind: "feature", Risk: "low", Reason: "well scoped"},
		Plan:   "1. Edit main.go",
	}, &StageRun{Model: task.Model{ID: "m-comb"}, Rounds: 1, Usage: task.Usage{Input: 300, Output: 50}, Why: "combined"}, nil
}

func TestCombinedTriagerSyncFlowAndNonComparableSafety(t *testing.T) {
	t.Parallel()
	// Non-comparable struct fakes never panic in canCombine and fall back cleanly.
	nc := nonComparableFake{tags: []string{"ok"}}
	if canCombine(nc, nc) {
		t.Fatal("canCombine(nonComparableFake, nonComparableFake) = true, want false")
	}
	if canCombine(nil, nc) || canCombine(nc, nil) {
		t.Fatal("canCombine with nil returned true")
	}
	if _, _, err := callCombinedTriagePlan(ctx, nc, store.Record{}); err == nil {
		t.Fatal("callCombinedTriagePlan on unsupported Triager succeeded")
	}

	// Plain CombinedTriager (non-comparable struct) transitions Found -> Planned -> Queued, clearing PriorPlan on start.
	ePlain := newEnv(t)
	ePlain.o.NeedsApproval = nil
	pb := plainCombinedBot{
		tags: []string{"x"},
		res: CombinedTriagePlan{
			Triage: Triage{Workable: true, Kind: "docs", Risk: "low", Reason: "small docs"},
			Plan:   "1. Update README.md",
		},
	}
	ePlain.o.Triager, ePlain.o.Planner = pb, pb
	ePlain.tick(t) // Found -> Planned (skipping Triaged)
	rPlain := ePlain.want(t, store.Planned)
	if rPlain.Kind != "docs" || rPlain.Risk != "low" || rPlain.Plan != "1. Update README.md" || rPlain.PriorPlan != "1. Update README.md" || rPlain.PriorTicket != store.TicketSnapshot(rPlain.Ticket) {
		t.Fatalf("plain combined Planned = %+v", rPlain)
	}
	for _, ev := range rPlain.History {
		if ev.To == store.Triaged {
			t.Fatalf("combined pass visited Triaged: %+v", rPlain.History)
		}
	}
	ePlain.tick(t) // Planned -> Queued
	rPlainQ := ePlain.want(t, store.Queued)
	if rPlainQ.PriorPlan != "" || rPlainQ.PriorTicket != "" || rPlainQ.Task.Plan != "1. Update README.md" {
		t.Fatalf("after start() = %+v, want cleared PriorPlan/PriorTicket and task plan", rPlainQ)
	}

	// StageCombinedTriager: workable with plan records one "plan" run; unworkable records one "triage" run.
	e := newEnv(t)
	e.o.NeedsApproval = func(store.Record) bool { return true }
	e.src.postedAt = e.o.Now()
	bot := &stageCombinedBot{}
	e.o.Triager, e.o.Planner = bot, bot
	e.tick(t) // Found -> Planned
	r := e.want(t, store.Planned)
	if len(r.Runs) != 1 || r.Runs[0].Stage != "plan" || r.Runs[0].Outcome != "planned" || r.Runs[0].Usage.Input != 300 {
		t.Fatalf("combined workable runs = %+v", r.Runs)
	}

	eDec := newEnv(t)
	decBot := &stageCombinedBot{
		combFn: func(planner.Input) (CombinedTriagePlan, *StageRun, error) {
			return CombinedTriagePlan{
				Triage: Triage{Workable: false, Kind: "other", Risk: "high", Reason: "ops work"},
			}, &StageRun{Model: task.Model{ID: "m-comb"}, Rounds: 1, Usage: task.Usage{Input: 120, Output: 20}, Why: "combined"}, nil
		},
	}
	eDec.o.Triager, eDec.o.Planner = decBot, decBot
	eDec.tick(t)
	rDec := eDec.want(t, store.Declined)
	if len(rDec.Runs) != 1 || rDec.Runs[0].Stage != "triage" || rDec.Runs[0].Outcome != "declined" || len(eDec.src.comments) != 1 {
		t.Fatalf("combined declined = runs:%+v comments:%v", rDec.Runs, eDec.src.comments)
	}

	// Workable with empty plan records "triage" stage run; error records failed "triage" run and sets modelDown.
	eEmpty := newEnv(t)
	emptyBot := &stageCombinedBot{
		combFn: func(planner.Input) (CombinedTriagePlan, *StageRun, error) {
			return CombinedTriagePlan{
				Triage: Triage{Workable: true, Kind: "bugfix", Risk: "low", Reason: "ok"},
			}, &StageRun{Model: task.Model{ID: "m-comb"}, Rounds: 1, Usage: task.Usage{Input: 80}}, nil
		},
	}
	eEmpty.o.Triager, eEmpty.o.Planner = emptyBot, emptyBot
	eEmpty.tick(t)
	if rE := eEmpty.want(t, store.Planned); len(rE.Runs) != 1 || rE.Runs[0].Stage != "triage" || rE.Runs[0].Outcome != "workable" {
		t.Fatalf("empty plan combined runs = %+v", rE.Runs)
	}

	eErr := newEnv(t)
	errBot := &stageCombinedBot{
		combFn: func(planner.Input) (CombinedTriagePlan, *StageRun, error) {
			return CombinedTriagePlan{}, &StageRun{Model: task.Model{ID: "m-comb"}, Rounds: 1, Usage: task.Usage{Input: 90}}, errors.New("combined boom")
		},
	}
	eErr.o.Triager, eErr.o.Planner = errBot, errBot
	if err := eErr.o.Tick(ctx); err == nil {
		t.Fatal("expected combined error")
	}
	if rErr := eErr.want(t, store.Found); rErr.Failures != 1 || !eErr.o.modelDown || len(rErr.Runs) != 1 || rErr.Runs[0].Stage != "triage" || rErr.Runs[0].Outcome != "failed" {
		t.Fatalf("combined error state = %+v modelDown=%v", rErr, eErr.o.modelDown)
	}
}

func TestAtomicPriorPlanLifecycleAcrossQAEditsRepoChangeDropAndReset(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.o.NeedsApproval = func(store.Record) bool { return true }
	e.src.postedAt = time.Date(2026, 10, 13, 18, 0, 0, 0, time.UTC)

	v1Snap := store.TicketSnapshot(e.src.tickets["KW-12"])
	bot := &stageCombinedBot{
		combFn: func(in planner.Input) (CombinedTriagePlan, *StageRun, error) {
			return CombinedTriagePlan{
				Triage:    Triage{Workable: true, Kind: "feature", Risk: "low", Reason: "ok"},
				Plan:      "Plan for " + in.Body,
				Questions: []string{"Use JSON? (Recommended: yes)"},
			}, &StageRun{Model: task.Model{ID: "m"}, Rounds: 1, Usage: task.Usage{Input: 200}}, nil
		},
		planFn: func(in planner.Input) (string, []string, *StageRun, error) {
			return "Updated plan after Q&A", nil, &StageRun{Model: task.Model{ID: "m"}, Rounds: 1, Usage: task.Usage{Input: 150}}, nil
		},
	}
	e.o.Triager, e.o.Planner = bot, bot

	// 1. Initial combined pass captures (PriorPlan, PriorTicket) at v1.
	e.tick(t) // Found -> Planned
	e.tick(t) // Planned -> Approval
	r := e.want(t, store.Approval)
	wantV1Plan := "Plan for " + e.src.tickets["KW-12"].Body
	if r.PriorPlan != wantV1Plan || r.PriorTicket != v1Snap {
		t.Fatalf("after v1 approval = PriorPlan:%q PriorTicket:%q", r.PriorPlan, r.PriorTicket)
	}

	// 2. Q&A reply clears Plan/Questions for approval safety, keeps (PriorPlan, PriorTicket), moves to Triaged.
	e.say(1, "Yes, use JSON.")
	e.tick(t) // Approval -> Triaged
	r = e.want(t, store.Triaged)
	if r.Plan != "" || len(r.Questions) != 0 || r.PriorPlan != wantV1Plan || r.PriorTicket != v1Snap {
		t.Fatalf("after Q&A reply = %+v", r)
	}
	e.src.postedAt = e.src.postedAt.Add(5 * time.Minute)
	e.tick(t) // Triaged -> Planned (GrillPlanStage)
	r = e.want(t, store.Planned)
	if len(bot.planSeen) != 1 || bot.planSeen[0].PriorPlan != wantV1Plan || bot.planSeen[0].PriorTicket != v1Snap {
		t.Fatalf("Q&A planner saw %+v", bot.planSeen)
	}
	if r.PriorPlan != "Updated plan after Q&A" || r.PriorTicket != v1Snap {
		t.Fatalf("after Q&A replan = PriorPlan:%q PriorTicket:%q", r.PriorPlan, r.PriorTicket)
	}
	e.tick(t) // Planned -> Approval
	e.want(t, store.Approval)

	// 3. Same-repo edit v1 -> v2 moves to Found preserving (PriorPlan, PriorTicket);
	// a second edit v2 -> v3 before v2's plan finishes still passes v1's paired snapshot to v3!
	tk := e.src.tickets["KW-12"]
	tk.Body = "v2 body"
	e.src.tickets["KW-12"] = tk
	e.tick(t) // Approval -> Found
	r = e.want(t, store.Found)
	if r.Plan != "" || r.PriorPlan != "Updated plan after Q&A" || r.PriorTicket != v1Snap {
		t.Fatalf("after v2 edit = %+v", r)
	}
	// Simulate v2 failing before plan finishes, then owner edits to v3.
	bot.combFn = func(planner.Input) (CombinedTriagePlan, *StageRun, error) {
		return CombinedTriagePlan{}, nil, errors.New("transient v2 failure")
	}
	_ = e.o.Tick(ctx) // v2 attempt fails
	tk.Body = "v3 body"
	e.src.tickets["KW-12"] = tk
	bot.combFn = func(in planner.Input) (CombinedTriagePlan, *StageRun, error) {
		return CombinedTriagePlan{
			Triage: Triage{Workable: true, Kind: "feature", Risk: "medium", Reason: "v3"},
			Plan:   "Plan for v3",
		}, &StageRun{Model: task.Model{ID: "m"}, Rounds: 1, Usage: task.Usage{Input: 160}}, nil
	}
	e.src.postedAt = e.src.postedAt.Add(5 * time.Minute)
	e.tick(t) // v3 succeeds
	r = e.want(t, store.Planned)
	lastComb := bot.seen[len(bot.seen)-1]
	if lastComb.PriorPlan != "Updated plan after Q&A" || lastComb.PriorTicket != v1Snap || lastComb.Body != "v3 body" {
		t.Fatalf("v3 combined saw PriorPlan=%q PriorTicket=%q Body=%q", lastComb.PriorPlan, lastComb.PriorTicket, lastComb.Body)
	}
	if r.PriorPlan != "Plan for v3" || r.PriorTicket != store.TicketSnapshot(tk) {
		t.Fatalf("after v3 completion = PriorPlan:%q PriorTicket:%q", r.PriorPlan, r.PriorTicket)
	}
	e.tick(t) // Planned -> Approval
	e.want(t, store.Approval)

	// 4. Repo change in Approval clears PriorPlan and PriorTicket.
	tk.Repo = "otherrepo"
	tk.Repos = []string{"otherrepo"}
	e.src.tickets["KW-12"] = tk
	e.tick(t) // Approval -> Found
	if r = e.want(t, store.Found); r.PriorPlan != "" || r.PriorTicket != "" {
		t.Fatalf("repo change in Approval kept prior fields: %+v", r)
	}

	// 5. Repo change in Found and Reset() and Drop() clear PriorPlan and PriorTicket.
	r.Ticket.Repo = "kodalitywasm"
	r.Ticket.Repos = []string{"kodalitywasm"}
	r.PriorPlan = "stale plan"
	r.PriorTicket = "stale ticket"
	if err := e.table.Put(r); err != nil {
		t.Fatal(err)
	}
	// Reset from Waiting clears PriorPlan and PriorTicket.
	r.Move(store.Waiting, "paused", e.o.Now())
	if err := e.table.Put(r); err != nil {
		t.Fatal(err)
	}
	if err := e.o.Reset("KW-12"); err != nil {
		t.Fatal(err)
	}
	if r = e.want(t, store.Found); r.PriorPlan != "" || r.PriorTicket != "" {
		t.Fatalf("Reset() kept prior fields: %+v", r)
	}

	// Cancel clears PriorPlan and PriorTicket via closePrePRCancel.
	r.PriorPlan = "drop plan"
	r.PriorTicket = "drop ticket"
	if err := e.table.Put(r); err != nil {
		t.Fatal(err)
	}
	if _, err := e.o.Cancel(ctx, "KW-12"); err != nil {
		t.Fatal(err)
	}
	if r = e.want(t, store.Closed); r.PriorPlan != "" || r.PriorTicket != "" {
		t.Fatalf("Cancel() kept prior fields: %+v", r)
	}

	// 6. ask() dropping an unshowable plan clears PriorPlan and PriorTicket.
	eDrop := newEnv(t)
	eDrop.o.Planner = fixedPlanner("Too long " + strings.Repeat("word ", 2000))
	toApproval(t, eDrop)
	if rd := eDrop.record(t); rd.Plan != "" || rd.PriorPlan != "" || rd.PriorTicket != "" {
		t.Fatalf("dropped plan kept prior fields: Plan=%q PriorPlan=%q PriorTicket=%q", rd.Plan, rd.PriorPlan, rd.PriorTicket)
	}

	// 7. Repo change while in Found (stepFoundSync) clears PriorPlan and PriorTicket.
	eSyncRepo := newEnv(t)
	rSR := store.Record{
		ID:          "KW-12",
		Source:      "jira",
		State:       store.Found,
		PriorPlan:   "repoA plan",
		PriorTicket: "repoA ticket",
		Ticket:      tickets.Ticket{Source: "jira", Key: "KW-12", Repo: "repoA", Repos: []string{"repoA"}, Title: "T", Body: "B"},
	}
	if err := eSyncRepo.table.Put(rSR); err != nil {
		t.Fatal(err)
	}
	eSyncRepo.tick(t)
	if got := eSyncRepo.record(t); got.PriorPlan != "" || got.PriorTicket != "" {
		t.Fatalf("repo change in stepFoundSync kept prior fields: %+v", got)
	}

	// 8. Repo change in resumePlanned clears PriorPlan and PriorTicket.
	eRes := newEnv(t)
	rRes := store.Record{
		ID:          "KW-12",
		Source:      "jira",
		State:       store.Planned,
		KeepPlan:    true,
		Plan:        "repoA plan",
		PriorPlan:   "repoA plan",
		PriorTicket: "repoA ticket",
		Ticket:      tickets.Ticket{Source: "jira", Key: "KW-12", Repo: "repoA", Repos: []string{"repoA"}, Title: "T", Body: "B"},
	}
	if err := eRes.table.Put(rRes); err != nil {
		t.Fatal(err)
	}
	eRes.tick(t)
	if got := eRes.want(t, store.Found); got.PriorPlan != "" || got.PriorTicket != "" {
		t.Fatalf("repo change in resumePlanned kept prior fields: %+v", got)
	}
}

type targetPlanBot struct {
	mu       sync.Mutex
	combFn   func(in planner.Input) (CombinedTriagePlan, *StageRun, error)
	targetFn func(in planner.Input) (PlanResult, *StageRun, error)
}

func (b *targetPlanBot) Triage(context.Context, planner.Input) (Triage, error) {
	return Triage{}, errors.New("separate Triage not expected")
}

func (b *targetPlanBot) Plan(context.Context, planner.Input) (string, error) {
	return "", errors.New("separate Plan not expected")
}

func (b *targetPlanBot) CanCombine(other any) bool {
	p, ok := other.(*targetPlanBot)
	return ok && p == b
}

func (b *targetPlanBot) TriageAndPlanStage(_ context.Context, in planner.Input) (CombinedTriagePlan, *StageRun, error) {
	b.mu.Lock()
	fn := b.combFn
	b.mu.Unlock()
	return fn(in)
}

func (b *targetPlanBot) TargetPlanStage(_ context.Context, in planner.Input) (PlanResult, *StageRun, error) {
	b.mu.Lock()
	fn := b.targetFn
	b.mu.Unlock()
	return fn(in)
}

func TestPlanTargetsLifecyclePropagationReplacementAndClearing(t *testing.T) {
	t.Parallel()
	sha1 := strings.Repeat("1", 40)
	sha2 := strings.Repeat("2", 40)
	blob1 := strings.Repeat("a", 40)
	blob2 := strings.Repeat("b", 40)
	targets1 := []task.PlanTarget{{Path: "a.go", BlobSHA: blob1, Symbols: []string{"Alpha"}, Why: "v1"}}
	targets2 := []task.PlanTarget{{Path: "b.go", BlobSHA: blob2, Symbols: []string{"Beta"}, Why: "v2"}}

	// changed() detects PlanBaseSHA, PlanTargets, and PriorTargets differences.
	baseRec := store.Record{ID: "KW-12", PlanBaseSHA: sha1, PlanTargets: task.ClonePlanTargets(targets1), PriorTargets: task.ClonePlanTargets(targets1)}
	diffSHA := baseRec
	diffSHA.PlanBaseSHA = sha2
	diffTargets := baseRec
	diffTargets.PlanTargets = task.ClonePlanTargets(targets2)
	diffPriorTargets := baseRec
	diffPriorTargets.PriorTargets = task.ClonePlanTargets(targets2)
	if !changed(baseRec, diffSHA) || !changed(baseRec, diffTargets) || !changed(baseRec, diffPriorTargets) || changed(baseRec, baseRec) {
		t.Fatal("changed() did not track PlanBaseSHA / PlanTargets / PriorTargets accurately")
	}

	// 1. Combined pass -> Approval -> Q&A clears active targets while keeping PriorTargets -> TargetPlanStage replan replaces -> /approve copies into Task.
	e := newEnv(t)
	e.o.NeedsApproval = func(store.Record) bool { return true }
	e.src.postedAt = time.Date(2026, 10, 13, 18, 0, 0, 0, time.UTC)
	var seenReplanPriorTargets []task.PlanTarget
	bot := &targetPlanBot{
		combFn: func(planner.Input) (CombinedTriagePlan, *StageRun, error) {
			return CombinedTriagePlan{
				Triage:      Triage{Workable: true, Kind: "feature", Risk: "low", Reason: "ok"},
				Plan:        "1. Edit a.go",
				Questions:   []string{"Use v2? (Recommended: yes)"},
				PlanBaseSHA: sha1,
				Targets:     task.ClonePlanTargets(targets1),
			}, &StageRun{Model: task.Model{ID: "m"}, Rounds: 1, Usage: task.Usage{Input: 100}}, nil
		},
		targetFn: func(in planner.Input) (PlanResult, *StageRun, error) {
			seenReplanPriorTargets = task.ClonePlanTargets(in.PriorTargets)
			return PlanResult{
				Plan:        "1. Edit b.go",
				PlanBaseSHA: sha2,
				Targets:     task.ClonePlanTargets(targets2),
			}, &StageRun{Model: task.Model{ID: "m"}, Rounds: 1, Usage: task.Usage{Input: 80}}, nil
		},
	}
	e.o.Triager, e.o.Planner = bot, bot

	e.tick(t) // Found -> Planned
	e.tick(t) // Planned -> Approval
	r := e.want(t, store.Approval)
	if r.PlanBaseSHA != sha1 || !task.EqualPlanTargets(r.PlanTargets, targets1) || !task.EqualPlanTargets(r.PriorTargets, targets1) {
		t.Fatalf("after combined approval = sha:%q targets:%+v prior:%+v", r.PlanBaseSHA, r.PlanTargets, r.PriorTargets)
	}

	// Q&A reply clears PlanBaseSHA and PlanTargets while keeping PriorTargets for replanning.
	e.say(1, "Yes, use v2.")
	e.tick(t) // Approval -> Triaged
	r = e.want(t, store.Triaged)
	if r.PlanBaseSHA != "" || len(r.PlanTargets) != 0 || !task.EqualPlanTargets(r.PriorTargets, targets1) {
		t.Fatalf("Q&A reply targets state = sha:%q active:%+v prior:%+v", r.PlanBaseSHA, r.PlanTargets, r.PriorTargets)
	}
	e.src.postedAt = e.src.postedAt.Add(5 * time.Minute)
	e.tick(t) // Triaged -> Planned (TargetPlanStage sees PriorTargets and replaces with sha2 / targets2)
	if !task.EqualPlanTargets(seenReplanPriorTargets, targets1) {
		t.Fatalf("TargetPlanStage replan saw PriorTargets=%+v, want %+v", seenReplanPriorTargets, targets1)
	}
	r = e.want(t, store.Planned)
	if r.PlanBaseSHA != sha2 || !task.EqualPlanTargets(r.PlanTargets, targets2) || !task.EqualPlanTargets(r.PriorTargets, targets2) {
		t.Fatalf("after TargetPlanStage replan = sha:%q targets:%+v prior:%+v", r.PlanBaseSHA, r.PlanTargets, r.PriorTargets)
	}

	// Direct in-memory start() check before JSON reload: verifies PlanTargets are cloned (no aliasing),
	// PriorTargets are cleared on dispatch, and PriorTargets alone are never dispatched onto Task.
	inMem := r
	inMem.ID = "KW-12-mem"
	inMem.PlanTargets = task.ClonePlanTargets(targets2)
	inMem.PriorTargets = task.ClonePlanTargets(targets2)
	if err := e.o.start(ctx, &inMem, "in-memory start alias check"); err != nil {
		t.Fatalf("start(inMem) = %v", err)
	}
	if inMem.State != store.Queued || inMem.Task.PlanBaseSHA != sha2 || !task.EqualPlanTargets(inMem.Task.PlanTargets, targets2) || len(inMem.PriorTargets) != 0 {
		t.Fatalf("in-memory start() = state:%s task:%+v prior:%+v", inMem.State, inMem.Task, inMem.PriorTargets)
	}
	inMem.Task.PlanTargets[0].Symbols[0] = "Mutated"
	if inMem.PlanTargets[0].Symbols[0] != "Beta" {
		t.Fatal("start() aliased PlanTargets Symbols between Record and Task")
	}
	priorOnly := r
	priorOnly.ID = "KW-12-prioronly"
	priorOnly.PlanBaseSHA, priorOnly.PlanTargets = "", nil
	priorOnly.PriorTargets = task.ClonePlanTargets(targets1)
	if err := e.o.start(ctx, &priorOnly, "prior-only start check"); err != nil {
		t.Fatalf("start(priorOnly) = %v", err)
	}
	if len(priorOnly.Task.PlanTargets) != 0 || len(priorOnly.PriorTargets) != 0 {
		t.Fatalf("start() leaked PriorTargets into Task: task=%+v prior=%+v", priorOnly.Task.PlanTargets, priorOnly.PriorTargets)
	}

	e.tick(t) // Planned -> Approval
	e.say(1, "/approve")
	e.tick(t) // Approval -> Queued (start copies PlanBaseSHA and PlanTargets to Task and persists)
	r = e.want(t, store.Queued)
	if r.Task.PlanBaseSHA != sha2 || !task.EqualPlanTargets(r.Task.PlanTargets, targets2) || len(r.PriorTargets) != 0 {
		t.Fatalf("queued Task missing PlanBaseSHA/PlanTargets or kept PriorTargets: task=%+v prior=%+v", r.Task, r.PriorTargets)
	}

	// 2. KeepPlan Retry preserves PlanBaseSHA/PlanTargets; non-KeepPlan Retry and Reset clear them.
	r.Move(store.Waiting, "paused", e.o.Now())
	if err := e.table.Put(r); err != nil {
		t.Fatal(err)
	}
	if err := e.o.Retry("KW-12"); err != nil {
		t.Fatal(err)
	}
	if rKeep := e.want(t, store.Planned); !rKeep.KeepPlan || rKeep.PlanBaseSHA != sha2 || !task.EqualPlanTargets(rKeep.PlanTargets, targets2) {
		t.Fatalf("KeepPlan Retry lost PlanBaseSHA/PlanTargets: %+v", rKeep)
	}
	// Non-KeepPlan Retry (e.g., from Waiting with no Task) clears PlanBaseSHA/PlanTargets.
	rNoTask := e.record(t)
	rNoTask.Task = task.Task{}
	rNoTask.Move(store.Waiting, "pre-run pause", e.o.Now())
	if err := e.table.Put(rNoTask); err != nil {
		t.Fatal(err)
	}
	if err := e.o.Retry("KW-12"); err != nil {
		t.Fatal(err)
	}
	if rFresh := e.want(t, store.Found); rFresh.PlanBaseSHA != "" || len(rFresh.PlanTargets) != 0 {
		t.Fatalf("non-KeepPlan Retry kept PlanBaseSHA/PlanTargets: %+v", rFresh)
	}

	// 3. Reset() and Drop() (closePrePRDrop) clear PlanBaseSHA/PlanTargets/PriorTargets.
	rReset := e.record(t)
	rReset.PlanBaseSHA, rReset.PlanTargets, rReset.PriorTargets = sha1, task.ClonePlanTargets(targets1), task.ClonePlanTargets(targets1)
	rReset.Move(store.Waiting, "paused", e.o.Now())
	if err := e.table.Put(rReset); err != nil {
		t.Fatal(err)
	}
	if err := e.o.Reset("KW-12"); err != nil {
		t.Fatal(err)
	}
	if got := e.want(t, store.Found); got.PlanBaseSHA != "" || len(got.PlanTargets) != 0 || len(got.PriorTargets) != 0 {
		t.Fatalf("Reset() kept PlanBaseSHA/PlanTargets/PriorTargets: %+v", got)
	}
	rDrop := e.record(t)
	rDrop.PlanBaseSHA, rDrop.PlanTargets, rDrop.PriorTargets = sha1, task.ClonePlanTargets(targets1), task.ClonePlanTargets(targets1)
	if err := e.table.Put(rDrop); err != nil {
		t.Fatal(err)
	}
	if _, err := e.o.Cancel(ctx, "KW-12"); err != nil {
		t.Fatal(err)
	}
	if got := e.want(t, store.Closed); got.PlanBaseSHA != "" || len(got.PlanTargets) != 0 || len(got.PriorTargets) != 0 {
		t.Fatalf("Cancel() kept PlanBaseSHA/PlanTargets/PriorTargets: %+v", got)
	}

	// 4. ask() dropping an unshowable plan clears PlanBaseSHA/PlanTargets/PriorTargets.
	eDrop := newEnv(t)
	eDrop.o.Planner = &targetPlanBot{
		targetFn: func(planner.Input) (PlanResult, *StageRun, error) {
			return PlanResult{
				Plan:        "Too long " + strings.Repeat("word ", 2000),
				PlanBaseSHA: sha1,
				Targets:     task.ClonePlanTargets(targets1),
			}, nil, nil
		},
	}
	toApproval(t, eDrop)
	if rd := eDrop.record(t); rd.Plan != "" || rd.PlanBaseSHA != "" || len(rd.PlanTargets) != 0 || len(rd.PriorTargets) != 0 {
		t.Fatalf("ask() drop kept PlanBaseSHA/PlanTargets/PriorTargets: %+v", rd)
	}

	// 5. Same-repo edit in Approval clears active PlanBaseSHA/PlanTargets while preserving PriorTargets.
	eEdit := newEnv(t)
	eEdit.o.NeedsApproval = func(store.Record) bool { return true }
	eEdit.o.Triager, eEdit.o.Planner = bot, bot
	eEdit.tick(t) // Found -> Planned
	eEdit.tick(t) // Planned -> Approval
	tkEdit := eEdit.src.tickets["KW-12"]
	tkEdit.Body = "edited body"
	eEdit.src.tickets["KW-12"] = tkEdit
	eEdit.tick(t) // Approval -> Found
	if got := eEdit.want(t, store.Found); got.PlanBaseSHA != "" || len(got.PlanTargets) != 0 || !task.EqualPlanTargets(got.PriorTargets, targets1) {
		t.Fatalf("edit in Approval targets state = sha:%q active:%+v prior:%+v", got.PlanBaseSHA, got.PlanTargets, got.PriorTargets)
	}

	// 6. Repo change in Found (stepFoundSync), resumePlanned edit, and requeueEditedTriaged clear PlanBaseSHA/PlanTargets.
	eSync := newEnv(t)
	syncRec := store.Record{
		ID: "KW-12", Source: "jira", State: store.Found,
		PlanBaseSHA: sha1, PlanTargets: task.ClonePlanTargets(targets1),
		Ticket: tickets.Ticket{Source: "jira", Key: "KW-12", Repo: "repoA", Repos: []string{"repoA"}, Title: "T", Body: "B"},
	}
	if err := eSync.table.Put(syncRec); err != nil {
		t.Fatal(err)
	}
	eSync.tick(t)
	if got := eSync.record(t); got.PlanBaseSHA != "" || len(got.PlanTargets) != 0 {
		t.Fatalf("repo change in stepFoundSync kept PlanBaseSHA/PlanTargets: %+v", got)
	}

	eRes := newEnv(t)
	resRec := store.Record{
		ID: "KW-12", Source: "jira", State: store.Planned, KeepPlan: true,
		Plan: "old", PlanBaseSHA: sha1, PlanTargets: task.ClonePlanTargets(targets1),
		Ticket: tickets.Ticket{Source: "jira", Key: "KW-12", Repo: "repoA", Repos: []string{"repoA"}, Title: "T", Body: "B"},
	}
	if err := eRes.table.Put(resRec); err != nil {
		t.Fatal(err)
	}
	eRes.tick(t)
	if got := eRes.want(t, store.Found); got.PlanBaseSHA != "" || len(got.PlanTargets) != 0 {
		t.Fatalf("edit in resumePlanned kept PlanBaseSHA/PlanTargets: %+v", got)
	}

	rTri := store.Record{
		ID: "KW-12", Source: "jira", State: store.Triaged, Kind: "feature", Risk: "low",
		PlanBaseSHA: sha1, PlanTargets: task.ClonePlanTargets(targets1),
		Ticket: tickets.Ticket{Source: "jira", Key: "KW-12", Repo: "repoA", Repos: []string{"repoA"}, Title: "T", Body: "B"},
	}
	eSync.o.requeueEditedTriaged(&rTri, tickets.Ticket{Source: "jira", Key: "KW-12", Repo: "repoA", Repos: []string{"repoA"}, Title: "T2", Body: "B2"}, eSync.o.Now())
	if rTri.PlanBaseSHA != "" || len(rTri.PlanTargets) != 0 {
		t.Fatalf("requeueEditedTriaged kept PlanBaseSHA/PlanTargets: %+v", rTri)
	}

	// 7. Unworkable triage / combined clears PlanBaseSHA/PlanTargets.
	rDecl := store.Record{ID: "KW-12", State: store.Found, PlanBaseSHA: sha1, PlanTargets: task.ClonePlanTargets(targets1)}
	eSync.o.applyCombinedOutcome(&rDecl, CombinedTriagePlan{Triage: Triage{Workable: false, Kind: "other", Risk: "high", Reason: "nope"}}, nil, eSync.o.Now())
	if rDecl.State != store.Declined || rDecl.PlanBaseSHA != "" || len(rDecl.PlanTargets) != 0 {
		t.Fatalf("unworkable applyCombinedOutcome kept PlanBaseSHA/PlanTargets: %+v", rDecl)
	}
}
