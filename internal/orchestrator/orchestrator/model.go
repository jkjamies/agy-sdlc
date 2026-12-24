package orchestrator

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

// AgentModel says which model agy runs a ticket's work on. The most
// specific choice wins: the owner's pick for the ticket, then the first
// rule that matches its triage, then its repo config's model, then
// Default, then task.DefaultModel. A ticket's fix rounds are chosen the
// same way, so they keep its model. For routing, ChooseRoute uses the
// owner's pick, then Route, then Default, then task.DefaultRouteModel
// without consulting any single repository's model. For triage, ChooseTriage
// uses the owner's pick, then Triage, then Plan, then the repo's model,
// Default, and task.DefaultTriageModel. For planning, ChoosePlan uses the
// owner's pick, then Plan, then the repo's model, Default, and
// task.DefaultPlanModel. ChooseHydrator uses Hydrator then
// task.DefaultHydratorModel.
type AgentModel struct {
	Default  string      `json:"default,omitempty"`
	Route    string      `json:"route,omitempty"`
	Triage   string      `json:"triage,omitempty"`
	Plan     string      `json:"plan,omitempty"`
	Review   string      `json:"review,omitempty"`
	Hydrator string      `json:"hydrator,omitempty"`
	Verify   string      `json:"verify,omitempty"`
	Rules    []ModelRule `json:"rules,omitempty"`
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

// Validate refuses a default, route model, triage model, plan model, review
// model, hydrator model, verify model, or rule that names no model agy could
// run, a kind or risk triage never answers with, or a rule that matches by
// repo alone.
func (m AgentModel) Validate() error {
	var errs []error
	if m.Default != "" && !task.ValidModel(m.Default) {
		errs = append(errs, fmt.Errorf("default %q isn't a model's name, such as %s", m.Default, task.DefaultModel))
	}
	if m.Route != "" && !task.ValidModel(m.Route) {
		errs = append(errs, fmt.Errorf("route %q isn't a model's name, such as %s", m.Route, task.DefaultRouteModel))
	}
	if m.Triage != "" && !task.ValidModel(m.Triage) {
		errs = append(errs, fmt.Errorf("triage %q isn't a model's name, such as %s", m.Triage, task.DefaultTriageModel))
	}
	if m.Plan != "" && !task.ValidModel(m.Plan) {
		errs = append(errs, fmt.Errorf("plan %q isn't a model's name, such as %s", m.Plan, task.DefaultPlanModel))
	}
	if m.Review != "" && !task.ValidModel(m.Review) {
		errs = append(errs, fmt.Errorf("review %q isn't a model's name, such as %s", m.Review, task.DefaultReviewModel))
	}
	if m.Hydrator != "" && !task.ValidModel(m.Hydrator) {
		errs = append(errs, fmt.Errorf("hydrator %q isn't a model's name, such as %s", m.Hydrator, task.DefaultHydratorModel))
	}
	if m.Verify != "" && !task.ValidModel(m.Verify) {
		errs = append(errs, fmt.Errorf("verify %q isn't a model's name, such as %s", m.Verify, task.DefaultVerifyModel))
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
// or "high repo:agy-sdlc = gemini-helium-high". The CLI and the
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
	switch {
	case repo.Model != "":
		return repo.Model, repo.Name + "'s model"
	case m.Default != "":
		return m.Default, "the default"
	}
	return task.DefaultModel, "the built-in default"
}

// ChooseRoute picks the model for multi-repo ticket routing, and says why.
// Routing runs before a target repository is chosen, so it never consults a
// single repository's model override.
func (m AgentModel) ChooseRoute(rec store.Record) (model, why string) {
	switch {
	case rec.Model != "":
		return rec.Model, "picked for this ticket"
	case m.Route != "":
		return m.Route, "the route model"
	case m.Default != "":
		return m.Default, "the default"
	}
	return task.DefaultRouteModel, "the built-in default"
}

// ChooseTriage picks the model for rec's triage in its repo, and says why.
func (m AgentModel) ChooseTriage(rec store.Record, repo repoconfig.Config) (model, why string) {
	switch {
	case rec.Model != "":
		return rec.Model, "picked for this ticket"
	case m.Triage != "":
		return m.Triage, "the triage model"
	case m.Plan != "":
		return m.Plan, "the plan model"
	case repo.Model != "":
		return repo.Model, repo.Name + "'s model"
	case m.Default != "":
		return m.Default, "the default"
	}
	return task.DefaultTriageModel, "the built-in default"
}

// ChoosePlan picks the model for rec's planning in its repo, and says why.
func (m AgentModel) ChoosePlan(rec store.Record, repo repoconfig.Config) (model, why string) {
	switch {
	case rec.Model != "":
		return rec.Model, "picked for this ticket"
	case m.Plan != "":
		return m.Plan, "the plan model"
	case repo.Model != "":
		return repo.Model, repo.Name + "'s model"
	case m.Default != "":
		return m.Default, "the default"
	}
	return task.DefaultPlanModel, "the built-in default"
}

// ChooseReview picks the model for read-only adversarial agy review passes,
// defaulting to task.DefaultReviewModel (gemini-4-neon-high) when Review is
// unset so strong reasoning is preserved even if Default is a faster coding
// model.
func (m AgentModel) ChooseReview() (model, why string) {
	if m.Review != "" {
		return m.Review, "the review model"
	}
	return task.DefaultReviewModel, "the built-in default"
}

// ChooseHydrator picks the model for headless context hydration passes, and
// says why.
func (m AgentModel) ChooseHydrator() (model, why string) {
	if m.Hydrator != "" {
		return m.Hydrator, "the hydrator model"
	}
	return task.DefaultHydratorModel, "the built-in default"
}

// ChooseVerify picks the model for blind UI verification passes in repo, and
// says why.
func (m AgentModel) ChooseVerify(repo repoconfig.Config) (model, why string) {
	switch {
	case repo.UIVerify != nil && repo.UIVerify.Model != "":
		return repo.UIVerify.Model, repo.Name + "'s verify model"
	case m.Verify != "":
		return m.Verify, "the verify model"
	case m.Default != "":
		return m.Default, "the default"
	}
	return task.DefaultVerifyModel, "the built-in default"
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
