package orchestrator

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

// StageModelDefaults holds runtime-scoped fallback defaults and stage runtime
// assignments populated from orchestrator.json's runtime block so ADK and AGY
// stages never cross-contaminate defaults in hybrid deployments.
type StageModelDefaults struct {
	CodeRuntime      string // "agy" (or "") or "adk"
	PlanRuntime      string // "agy" (or "") or "adk"
	HydrateRuntime   string // "agy" (or "") or "adk"
	CodeOverride     string // configured ADK default_model
	PlanOverride     string // configured ADK plan_model
	HydratorOverride string // configured ADK hydrator_model
	CodeBuiltin      string // built-in ADK default model
	PlanBuiltin      string // built-in ADK plan model
	HydratorBuiltin  string // built-in ADK hydrator model
}

// AgentModel says which model each stage runs on. For coding tasks, the most
// specific choice wins: the owner's pick for the ticket, then the first rule
// that matches its triage, then its repo config's model, then the active code
// runtime's default. For planning and triage, ChoosePlan inherits the owner's
// pick and repo model only when the plan and code stages share a runtime, and
// otherwise resolves strictly from the active plan runtime's own defaults.
// ChooseHydrator resolves from the active hydrate runtime's defaults.
type AgentModel struct {
	Default       string             `json:"default,omitempty"`
	Plan          string             `json:"plan,omitempty"`
	Hydrator      string             `json:"hydrator,omitempty"`
	Rules         []ModelRule        `json:"rules,omitempty"`
	StageDefaults StageModelDefaults `json:"-"`
}

// ModelRule picks Model for a ticket triage judged of Kind, at Risk, in
// Repo. A field left empty matches any, but a rule names a kind or a risk:
// a repo's own model is its repo config's.
type ModelRule struct {
	Kind  string `json:"kind,omitempty"`
	Risk  string `json:"risk,omitempty"`
	Repo  string `json:"repo,omitempty"`
	Model string `json:"model"`
}

// Validate refuses a default, plan model, hydrator model, or rule that names
// no model agy could run, a kind or risk triage never answers with, or a rule
// that matches by repo alone.
func (m AgentModel) Validate() error {
	var errs []error
	if m.Default != "" && !task.ValidModel(m.Default) {
		errs = append(errs, fmt.Errorf("default %q isn't a model's name, such as %s", m.Default, task.DefaultModel))
	}
	if m.Plan != "" && !task.ValidModel(m.Plan) {
		errs = append(errs, fmt.Errorf("plan %q isn't a model's name, such as %s", m.Plan, task.DefaultPlanModel))
	}
	if m.Hydrator != "" && !task.ValidModel(m.Hydrator) {
		errs = append(errs, fmt.Errorf("hydrator %q isn't a model's name, such as %s", m.Hydrator, task.DefaultHydratorModel))
	}
	for i, r := range m.Rules {
		if err := r.validate(); err != nil {
			errs = append(errs, fmt.Errorf("rule %d, %s: %w", i+1, r, err))
		}
	}
	return errors.Join(errs...)
}

func (r ModelRule) validate() error {
	switch {
	case r.Kind == "" && r.Risk == "":
		return errors.New("it names neither a kind nor a risk; a repo's own model goes in its repo config")
	case r.Kind != "" && !slices.Contains(store.Kinds, r.Kind):
		return fmt.Errorf("the kind %q is none of %s", r.Kind, strings.Join(store.Kinds, ", "))
	case r.Risk != "" && !slices.Contains(store.Risks, r.Risk):
		return fmt.Errorf("the risk %q is none of %s", r.Risk, strings.Join(store.Risks, ", "))
	case r.Repo != "" && !repoconfig.ValidName(r.Repo):
		return fmt.Errorf("%q can't name a repo config", r.Repo)
	case !task.ValidModel(r.Model):
		return fmt.Errorf("%q isn't a model's name, such as %s", r.Model, task.DefaultModel)
	}
	return nil
}

// ParseModelRule reads a rule as a line: what it matches, then "=" and the
// model, such as "feature high = gemini-4-neon-high", "docs = gemini-3.8-flash-low"
// or "high repo:agy-sdlc = gemini-4-hydrogen-high". The CLI and the
// page both take rules this way, and String writes them back so.
func ParseModelRule(line string) (ModelRule, error) {
	match, model, ok := strings.Cut(line, "=")
	var r ModelRule
	if !ok {
		return r, fmt.Errorf("the rule %q has no \"= MODEL\"", strings.TrimSpace(line))
	}
	r.Model = strings.TrimSpace(model)
	for _, w := range strings.Fields(match) {
		name, isRepo := strings.CutPrefix(w, "repo:")
		switch {
		case isRepo && r.Repo == "" && name != "":
			r.Repo = name
		case slices.Contains(store.Kinds, w) && r.Kind == "":
			r.Kind = w
		case slices.Contains(store.Risks, w) && r.Risk == "":
			r.Risk = w
		default:
			return r, fmt.Errorf("in the rule %q, %q is no kind (%s), risk (%s) or repo:NAME, or names a second one",
				strings.TrimSpace(line), w, strings.Join(store.Kinds, ", "), strings.Join(store.Risks, ", "))
		}
	}
	return r, r.validate()
}

func (r ModelRule) String() string {
	var match []string
	for _, w := range []string{r.Kind, r.Risk} {
		if w != "" {
			match = append(match, w)
		}
	}
	if r.Repo != "" {
		match = append(match, "repo:"+r.Repo)
	}
	return strings.Join(match, " ") + " = " + r.Model
}

func (r ModelRule) matches(rec store.Record, repo string) bool {
	return (r.Kind == "" || r.Kind == rec.Kind) && (r.Risk == "" || r.Risk == rec.Risk) && (r.Repo == "" || r.Repo == repo)
}

// choose picks the model for rec's next run in its repo, and says why.
func (m AgentModel) choose(rec store.Record, repo repoconfig.Config) (model, why string) {
	if rec.Model != "" {
		return rec.Model, "picked for this ticket"
	}
	for _, r := range m.Rules {
		if r.matches(rec, repo.Name) {
			return r.Model, "the rule " + r.String()
		}
	}
	if repo.Model != "" {
		return repo.Model, repo.Name + "'s model"
	}
	if cmp.Or(m.StageDefaults.CodeRuntime, "agy") == "adk" {
		if m.StageDefaults.CodeOverride != "" {
			return m.StageDefaults.CodeOverride, "the ADK default"
		}
		return cmp.Or(m.StageDefaults.CodeBuiltin, task.DefaultModel), "the built-in ADK default"
	}
	if m.Default != "" {
		return m.Default, "the default"
	}
	return task.DefaultModel, "the built-in default"
}

// ChoosePlan picks the model for rec's planning and triage in its repo, and
// says why. In hybrid deployments where plan and code use different runtimes,
// ticket picks and repo models stay bound to code so ADK and AGY model names
// never cross-contaminate.
func (m AgentModel) ChoosePlan(rec store.Record, repo repoconfig.Config) (model, why string) {
	codeRt := cmp.Or(m.StageDefaults.CodeRuntime, "agy")
	planRt := cmp.Or(m.StageDefaults.PlanRuntime, "agy")
	sameRuntime := planRt == codeRt
	if planRt == "adk" {
		switch {
		case sameRuntime && rec.Model != "":
			return rec.Model, "picked for this ticket"
		case m.StageDefaults.PlanOverride != "":
			return m.StageDefaults.PlanOverride, "the ADK plan model"
		case sameRuntime && repo.Model != "":
			return repo.Model, repo.Name + "'s model"
		case m.StageDefaults.CodeOverride != "":
			return m.StageDefaults.CodeOverride, "the ADK default"
		}
		return cmp.Or(m.StageDefaults.PlanBuiltin, task.DefaultPlanModel), "the built-in ADK default"
	}
	switch {
	case sameRuntime && rec.Model != "":
		return rec.Model, "picked for this ticket"
	case m.Plan != "":
		return m.Plan, "the plan model"
	case sameRuntime && repo.Model != "":
		return repo.Model, repo.Name + "'s model"
	case m.Default != "":
		return m.Default, "the default"
	}
	return task.DefaultPlanModel, "the built-in default"
}

// ChooseHydrator picks the model for headless context hydration passes, and
// says why.
func (m AgentModel) ChooseHydrator() (model, why string) {
	if cmp.Or(m.StageDefaults.HydrateRuntime, "agy") == "adk" {
		if m.StageDefaults.HydratorOverride != "" {
			return m.StageDefaults.HydratorOverride, "the ADK hydrator model"
		}
		if m.StageDefaults.CodeOverride != "" {
			return m.StageDefaults.CodeOverride, "the ADK default"
		}
		return cmp.Or(m.StageDefaults.HydratorBuiltin, task.DefaultHydratorModel), "the built-in ADK default"
	}
	if m.Hydrator != "" {
		return m.Hydrator, "the hydrator model"
	}
	return task.DefaultHydratorModel, "the built-in default"
}

// Pick sets the agent model for a ticket's runs, at the owner's word, on
// the page or at the command line: model for every run from the next one
// on, or "" to let the rules choose again. A run under way keeps the model
// it started on.
func (o *Orchestrator) Pick(id, model string) (store.Record, error) {
	if model != "" && !task.ValidModel(model) {
		return store.Record{}, fmt.Errorf("%q isn't a model's name, such as %s", model, task.DefaultModel)
	}
	rec, ok, err := o.Table.Get(id)
	if err != nil {
		return store.Record{}, err
	}
	if !ok {
		return store.Record{}, fmt.Errorf("no record %s", id)
	}
	if rec.State == store.Merged || rec.State == store.Closed || rec.State == store.Dropped {
		return store.Record{}, fmt.Errorf("%s is %s: it has no more runs to pick a model for", id, rec.State)
	}
	rec.Model = model
	why := "the owner picked " + model + " for its runs"
	if model == "" {
		why = "the owner let the rules choose its model"
	}
	rec.Remark(why, o.Now())
	return rec, o.Table.Put(rec)
}
