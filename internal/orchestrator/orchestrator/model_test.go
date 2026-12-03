package orchestrator

import (
	"errors"
	"math"
	"strings"
	"testing"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/publisher/flow"
)

func TestTheMostSpecificModelChoiceWins(t *testing.T) {
	t.Parallel()
	m := AgentModel{Default: "flash-medium", Rules: []ModelRule{
		{Kind: "feature", Risk: "high", Model: "argon"},
		{Kind: "docs", Model: "flash-low"},
		{Risk: "high", Repo: "kw", Model: "argon-high"},
	}}
	kw, other := repoconfig.Config{Name: "kw"}, repoconfig.Config{Name: "other", Model: "flash-high"}
	for name, c := range map[string]struct {
		m          AgentModel
		rec        store.Record
		repo       repoconfig.Config
		model, why string
	}{
		"the owner's pick":         {m, store.Record{Model: "pick", Kind: "feature", Risk: "high"}, other, "pick", "picked for this ticket"},
		"a rule by kind and risk":  {m, store.Record{Kind: "feature", Risk: "high"}, other, "argon", "the rule feature high = argon"},
		"a rule by kind alone":     {m, store.Record{Kind: "docs", Risk: "low"}, other, "flash-low", "the rule docs = flash-low"},
		"a rule for one repo":      {m, store.Record{Kind: "bugfix", Risk: "high"}, kw, "argon-high", "the rule high repo:kw = argon-high"},
		"the repo's model":         {m, store.Record{Kind: "bugfix", Risk: "high"}, other, "flash-high", "other's model"},
		"the default":              {m, store.Record{Kind: "bugfix", Risk: "low"}, kw, "flash-medium", "the default"},
		"untriaged, no rule fits":  {m, store.Record{}, kw, "flash-medium", "the default"},
		"nothing set at all":       {AgentModel{}, store.Record{Kind: "feature", Risk: "high"}, kw, task.DefaultModel, "the built-in default"},
		"the first rule that fits": {AgentModel{Rules: []ModelRule{{Risk: "high", Model: "a"}, {Kind: "feature", Model: "b"}}}, store.Record{Kind: "feature", Risk: "high"}, kw, "a", "the rule high = a"},
	} {
		if model, why := c.m.choose(c.rec, c.repo); model != c.model || why != c.why {
			t.Errorf("%s: choose() = %q, %q; want %q, %q", name, model, why, c.model, c.why)
		}
	}
	for name, c := range map[string]struct {
		m          AgentModel
		rec        store.Record
		repo       repoconfig.Config
		model, why string
	}{
		"the owner's pick":   {AgentModel{Default: "flash-medium", Plan: "argon"}, store.Record{Model: "pick"}, other, "pick", "picked for this ticket"},
		"the plan model":     {AgentModel{Default: "flash-medium", Plan: "argon"}, store.Record{}, other, "argon", "the plan model"},
		"the repo's model":   {AgentModel{Default: "flash-medium"}, store.Record{}, other, "flash-high", "other's model"},
		"the default":        {AgentModel{Default: "flash-medium"}, store.Record{}, kw, "flash-medium", "the default"},
		"nothing set at all": {AgentModel{}, store.Record{}, kw, task.DefaultPlanModel, "the built-in default"},
	} {
		if model, why := c.m.ChoosePlan(c.rec, c.repo); model != c.model || why != c.why {
			t.Errorf("%s: ChoosePlan() = %q, %q; want %q, %q", name, model, why, c.model, c.why)
		}
	}
	for name, c := range map[string]struct {
		m          AgentModel
		model, why string
	}{
		"hydrator override":  {AgentModel{Hydrator: "gemini-4-neon-high"}, "gemini-4-neon-high", "the hydrator model"},
		"nothing set at all": {AgentModel{}, task.DefaultHydratorModel, "the built-in default"},
	} {
		if model, why := c.m.ChooseHydrator(); model != c.model || why != c.why {
			t.Errorf("%s: ChooseHydrator() = %q, %q; want %q, %q", name, model, why, c.model, c.why)
		}
	}
}

func TestModelRulesReadAsLinesAndBack(t *testing.T) {
	t.Parallel()
	for line, want := range map[string]ModelRule{
		"feature high = gemini-4-argon":                  {Kind: "feature", Risk: "high", Model: "gemini-4-argon"},
		"  docs=gemini-3.8-flash-low  ":                  {Kind: "docs", Model: "gemini-3.8-flash-low"},
		"high repo:kodalitywasm = argon-high":            {Risk: "high", Repo: "kodalitywasm", Model: "argon-high"},
		"repo:kw low refactor = gemini-3.8-flash-medium": {Kind: "refactor", Risk: "low", Repo: "kw", Model: "gemini-3.8-flash-medium"},
	} {
		r, err := ParseModelRule(line)
		if err != nil || r != want {
			t.Errorf("ParseModelRule(%q) = %+v, %v; want %+v", line, r, err, want)
			continue
		}
		// What String writes, ParseModelRule reads back the same.
		if again, err := ParseModelRule(r.String()); err != nil || again != r {
			t.Errorf("ParseModelRule(%q) = %+v, %v; want it read back", r.String(), again, err)
		}
	}
	for _, line := range []string{
		"feature high gemini-4-argon", // no "="
		"feature = ",                  // no model
		"feature = -x",                // a model agy would read as a flag
		"urgent = argon",              // no such kind or risk
		"feature docs = argon",        // two kinds
		"repo:kw = argon",             // a repo's own model is its config's
		" = argon",                    // matches nothing in particular
		"high repo:../x = argon",      // no repo config's name
		"high repo: = argon",          // a repo: naming none, which would match every repo
	} {
		if r, err := ParseModelRule(line); err == nil {
			t.Errorf("ParseModelRule(%q) = %+v; want it refused", line, r)
		}
	}
}

func TestAnAgentModelNamesOnlyModelsAndKnownKinds(t *testing.T) {
	t.Parallel()
	if err := (AgentModel{Default: "gemini-4-hydrogen-high", Plan: "gemini-4-neon-high", Hydrator: "gemini-4-hydrogen-high", Rules: []ModelRule{{Kind: "docs", Model: "flash-low"}}}).Validate(); err != nil {
		t.Fatal(err)
	}
	for name, m := range map[string]AgentModel{
		"a default that isn't a model":  {Default: "--sandbox=false"},
		"a plan that isn't a model":     {Plan: "--sandbox=false"},
		"a hydrator that isn't a model": {Hydrator: "--sandbox=false"},
		"a rule of no kind or risk":     {Rules: []ModelRule{{Repo: "kw", Model: "x"}}},
		"a kind triage never answers":   {Rules: []ModelRule{{Kind: "urgent", Model: "x"}}},
		"a risk triage never answers":   {Rules: []ModelRule{{Risk: "severe", Model: "x"}}},
		"a rule naming no model":        {Rules: []ModelRule{{Kind: "docs"}}},
	} {
		if err := m.Validate(); err == nil {
			t.Errorf("%s: Validate() = nil", name)
		}
	}
}

func TestEachQueuedTaskCarriesTheModelChosenForIt(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.o.AgentModel = func() (AgentModel, error) { return AgentModel{Default: "flash-medium"}, nil }
	for range 3 {
		e.tick(t)
	}
	r := e.want(t, store.Queued)
	if r.Task.Budget.Model != "flash-medium" || r.ModelWhy != "the default" {
		t.Fatalf("task model %q, why %q", r.Task.Budget.Model, r.ModelWhy)
	}
	// It is the queued task's own, which the worker runs.
	if got := e.work(t, task.ReadyForPR, "clean"); got.Budget.Model != "flash-medium" {
		t.Fatalf("the worker got model %q", got.Budget.Model)
	}
}

func TestAModelChoiceThatCantBeReadHoldsTheTaskBack(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.o.AgentModel = func() (AgentModel, error) {
		return AgentModel{}, errors.New("orchestrator.json: unexpected end of JSON input")
	}
	for range 2 {
		e.tick(t)
	}
	if err := e.o.Tick(ctx); err == nil || !strings.Contains(err.Error(), "read how models are chosen") {
		t.Fatalf("Tick() = %v", err)
	}
	e.want(t, store.Planned)
}

func TestAPickHoldsForTheTicketsLaterRuns(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.o.AgentModel = func() (AgentModel, error) { return AgentModel{Default: "flash-medium"}, nil }
	toPublished(t, e)
	before := e.record(t)
	rec, err := e.o.Pick("KW-12", "gemini-4-argon")
	if err != nil {
		t.Fatal(err)
	}
	last := rec.History[len(rec.History)-1]
	if rec.Model != "gemini-4-argon" || rec.State != before.State || rec.Reason != before.Reason || !strings.Contains(last.Why, "picked gemini-4-argon") {
		t.Fatalf("record = %+v; the pick is in its history, and it stays where it was, for the same reason", rec)
	}
	// Its next fix round runs on the pick.
	fix := task.Task{ID: "kodalitywasm-pr7-r1", Kind: task.KindResolve, PR: &task.PullRequest{Number: 7, Round: 1}}
	e.gh.plans = []flow.Plan{{Task: &fix}}
	e.tick(t)
	if r := e.want(t, store.Fixing); r.Task.Budget.Model != "gemini-4-argon" || r.ModelWhy != "picked for this ticket" {
		t.Fatalf("the fix round got model %q, why %q", r.Task.Budget.Model, r.ModelWhy)
	}
	// Picking nothing lets the rules choose again.
	if rec, err = e.o.Pick("KW-12", ""); err != nil || rec.Model != "" || !strings.Contains(rec.History[len(rec.History)-1].Why, "let the rules choose") {
		t.Fatalf("Pick(\"\") = %+v, %v", rec, err)
	}
}

func TestAPickNamesAModelForATicketWithRunsAhead(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	toPublished(t, e)
	for name, c := range map[string]struct{ id, model string }{
		"a model agy would read as a flag": {"KW-12", "--sandbox=false"},
		"no such record":                   {"KW-99", "argon"},
	} {
		if _, err := e.o.Pick(c.id, c.model); err == nil {
			t.Errorf("%s: Pick() = nil", name)
		}
	}
	e.gh.state = flow.PRMerged
	e.tick(t)
	e.want(t, store.Merged)
	if _, err := e.o.Pick("KW-12", "argon"); err == nil {
		t.Error("Pick() on a merged record = nil; it has no runs ahead")
	}
}

func TestARunsTimesAreCountedEachWithinADay(t *testing.T) {
	t.Parallel()
	var b task.Budget // its methods give the defaults
	res := task.Result{TaskID: "KW-1", Rounds: []task.Round{
		{AgentSeconds: 60, Checks: []task.CheckResult{{Seconds: 20}, {Seconds: 10}}, Review: &task.Review{Seconds: 15}},
		// A result's claims: one of nonsense, and one of more than a day.
		{AgentSeconds: math.NaN(), Checks: []task.CheckResult{{Seconds: -5}}, Review: &task.Review{Seconds: 1e12}},
	}}
	run := runOf(res, b)
	if run.AgentSeconds != 60 || run.CheckSeconds != 30 || run.ReviewSeconds != maxRunSeconds {
		t.Fatalf("runOf() = agent %v, checks %v, reviews %v", run.AgentSeconds, run.CheckSeconds, run.ReviewSeconds)
	}
	// A record's total grows with each run counted, past the runs it keeps.
	var rec store.Record
	for range store.MaxRuns + 1 {
		rec.AddRun(run)
	}
	if rec.Total.Runs != store.MaxRuns+1 || rec.Total.AgentSeconds != 60*float64(store.MaxRuns+1) || len(rec.Runs) != store.MaxRuns {
		t.Fatalf("total = %+v, %d runs kept", rec.Total, len(rec.Runs))
	}
}

func TestHybridAndADKRuntimeScopedModelDefaults(t *testing.T) {
	t.Parallel()
	adkBuiltins := StageModelDefaults{
		CodeBuiltin:     "gemini-2.5-pro",
		PlanBuiltin:     "gemini-2.5-pro",
		HydratorBuiltin: "gemini-2.5-flash",
	}

	// Hybrid: plan=adk, code=agy. Ticket pick, repo model, and agent_model stay bound to code (agy),
	// while plan (adk) uses only ADK plan_model -> default_model -> ADK built-in default.
	hybridPlanADK := AgentModel{
		Default:  "gemini-4-hydrogen-high",
		Plan:     "gemini-4-neon-high",
		Hydrator: "gemini-4-hydrogen-high",
		StageDefaults: StageModelDefaults{
			CodeRuntime:     "agy",
			PlanRuntime:     "adk",
			HydrateRuntime:  "agy",
			CodeOverride:    "gemini-2.5-pro-custom",
			PlanOverride:    "gemini-2.5-pro-plan",
			CodeBuiltin:     adkBuiltins.CodeBuiltin,
			PlanBuiltin:     adkBuiltins.PlanBuiltin,
			HydratorBuiltin: adkBuiltins.HydratorBuiltin,
		},
	}
	recAgy := store.Record{Model: "gemini-4-argon"}
	repoAgy := repoconfig.Config{Name: "kw", Model: "gemini-4-hydrogen-high"}
	if got, why := hybridPlanADK.choose(recAgy, repoAgy); got != "gemini-4-argon" || why != "picked for this ticket" {
		t.Fatalf("hybrid code pick = %q, %q", got, why)
	}
	if got, why := hybridPlanADK.ChoosePlan(recAgy, repoAgy); got != "gemini-2.5-pro-plan" || why != "the ADK plan model" {
		t.Fatalf("hybrid plan(adk) leaked agy pick/repo: %q, %q", got, why)
	}
	hybridPlanADK.StageDefaults.PlanOverride = ""
	if got, why := hybridPlanADK.ChoosePlan(recAgy, repoAgy); got != "gemini-2.5-pro-custom" || why != "the ADK default" {
		t.Fatalf("hybrid plan(adk) fallback to default_model = %q, %q", got, why)
	}
	hybridPlanADK.StageDefaults.CodeOverride = ""
	if got, why := hybridPlanADK.ChoosePlan(recAgy, repoAgy); got != "gemini-2.5-pro" || why != "the built-in ADK default" {
		t.Fatalf("hybrid plan(adk) fallback to builtin = %q, %q", got, why)
	}

	// Reverse hybrid: plan=agy, code=adk. Ticket pick and repo model bind to code (adk) and never reach plan (agy).
	hybridCodeADK := AgentModel{
		Default: "gemini-4-hydrogen-high",
		Plan:    "gemini-4-neon-high",
		StageDefaults: StageModelDefaults{
			CodeRuntime:     "adk",
			PlanRuntime:     "agy",
			HydrateRuntime:  "adk",
			CodeOverride:    "publishers/google/models/gemini-2.5-pro",
			CodeBuiltin:     adkBuiltins.CodeBuiltin,
			PlanBuiltin:     adkBuiltins.PlanBuiltin,
			HydratorBuiltin: adkBuiltins.HydratorBuiltin,
		},
	}
	recADK := store.Record{Model: "publishers/google/models/gemini-2.5-flash"}
	repoADK := repoconfig.Config{Name: "kw", Model: "gemini-2.5-pro"}
	if got, why := hybridCodeADK.choose(store.Record{}, repoconfig.Config{Name: "kw"}); got != "publishers/google/models/gemini-2.5-pro" || why != "the ADK default" {
		t.Fatalf("code(adk) default_model = %q, %q", got, why)
	}
	if got, why := hybridCodeADK.ChoosePlan(recADK, repoADK); got != "gemini-4-neon-high" || why != "the plan model" {
		t.Fatalf("hybrid plan(agy) leaked adk pick/repo: %q, %q", got, why)
	}
	if got, why := hybridCodeADK.ChooseHydrator(); got != "publishers/google/models/gemini-2.5-pro" || why != "the ADK default" {
		t.Fatalf("hydrate(adk) default fallback = %q, %q", got, why)
	}
	hybridCodeADK.StageDefaults.HydratorOverride = "gemini-2.5-flash-lite"
	if got, why := hybridCodeADK.ChooseHydrator(); got != "gemini-2.5-flash-lite" || why != "the ADK hydrator model" {
		t.Fatalf("hydrate(adk) override = %q, %q", got, why)
	}
	hybridCodeADK.StageDefaults.HydratorOverride = ""
	hybridCodeADK.StageDefaults.CodeOverride = ""
	if got, why := hybridCodeADK.ChooseHydrator(); got != "gemini-2.5-flash" || why != "the built-in ADK default" {
		t.Fatalf("hydrate(adk) builtin = %q, %q", got, why)
	}
	if got, why := hybridCodeADK.choose(store.Record{}, repoconfig.Config{Name: "kw"}); got != "gemini-2.5-pro" || why != "the built-in ADK default" {
		t.Fatalf("code(adk) builtin = %q, %q", got, why)
	}

	// Pure ADK (plan=adk, code=adk): rec.Model and repo.Model flow into plan too.
	allADK := AgentModel{
		Default: "gemini-4-hydrogen-high", // ignored for ADK
		Plan:    "gemini-4-neon-high",     // ignored for ADK
		StageDefaults: StageModelDefaults{
			CodeRuntime:     "adk",
			PlanRuntime:     "adk",
			HydrateRuntime:  "adk",
			CodeBuiltin:     adkBuiltins.CodeBuiltin,
			PlanBuiltin:     adkBuiltins.PlanBuiltin,
			HydratorBuiltin: adkBuiltins.HydratorBuiltin,
		},
	}
	if got, why := allADK.ChoosePlan(recADK, repoADK); got != "publishers/google/models/gemini-2.5-flash" || why != "picked for this ticket" {
		t.Fatalf("allADK plan pick = %q, %q", got, why)
	}
	if got, why := allADK.ChoosePlan(store.Record{}, repoADK); got != "gemini-2.5-pro" || why != "kw's model" {
		t.Fatalf("allADK plan repo model = %q, %q", got, why)
	}
	if err := (AgentModel{Default: "publishers/google/models/gemini-2.5-pro", Rules: []ModelRule{{Kind: "docs", Model: "gemini-2.5-flash"}}}).Validate(); err != nil {
		t.Fatalf("Validate(vertex model) = %v", err)
	}
}
