package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/orchestrator"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/page"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/platform/agy"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/lock"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

const modelUsage = `usage: agy-orchestrator model list | model set [--default MODEL] [--route MODEL] [--triage MODEL] [--plan MODEL] [--review MODEL] [--hydrator MODEL] [--verify MODEL] [--rule "KIND RISK repo:NAME = MODEL"]... [--no-rules] | model pick ID MODEL|auto`

// modelCmd shows and sets how the model agy runs each ticket on is chosen,
// and picks one for a ticket.
func modelCmd(args []string) (int, error) {
	if len(args) == 0 {
		return 1, errors.New(modelUsage)
	}
	switch args[0] {
	case "list":
		return modelListCmd(args[1:])
	case "set":
		return modelSetCmd(args[1:])
	case "pick":
		return modelPickCmd(args[1:])
	}
	return 1, fmt.Errorf("%q isn't a model command; %s", args[0], modelUsage)
}

// modelListCmd prints the default, the rules, and the models agy lists.
func modelListCmd(args []string) (int, error) {
	fs, e := newFlags("model list")
	if err := fs.Parse(args); err != nil {
		return 1, err
	}
	if fs.NArg() > 0 {
		return 1, errors.New(modelUsage)
	}
	m, err := e.agentModel()
	if err != nil {
		return 1, err
	}
	fmt.Println(describeAgentModel(m))
	for _, r := range m.Rules {
		fmt.Println("  " + printable(r.String()))
	}
	ctx, cancel := context.WithTimeout(context.Background(), doctorWait)
	defer cancel()
	listed, err := e.agyModels(ctx)
	if err != nil {
		fmt.Printf("agy didn't list its models: %s\n", printable(err.Error()))
		return 0, nil
	}
	fmt.Println("agy can run:")
	for _, l := range listed {
		fmt.Printf("  %s\t%s\n", printable(l.ID), printable(l.Label))
	}
	return 0, nil
}

// modelSetCmd changes the default, route, triage, plan, review, hydrator, verify models, or rules.
func modelSetCmd(args []string) (int, error) {
	fs, e := newFlags("model set")
	def := fs.String("default", "", "the model for a ticket nothing else chooses one for; empty for the built-in "+task.DefaultModel)
	route := fs.String("route", "", "the model multi-repo routing runs with; empty falls back to default or "+task.DefaultRouteModel)
	triage := fs.String("triage", "", "the model ticket triage runs with; empty falls back to plan, the repo's model, default, or "+task.DefaultTriageModel)
	plan := fs.String("plan", "", "the model planning runs with; empty falls back to the repo's model, default, or "+task.DefaultPlanModel)
	reviewModel := fs.String("review", "", "the model read-only adversarial agy code review runs with; empty for the built-in "+task.DefaultReviewModel)
	hydratorModel := fs.String("hydrator", "", "the model context hydration runs with; empty for the built-in "+task.DefaultHydratorModel)
	verifyModel := fs.String("verify", "", "the model UI verification runs with; empty falls back to default or "+task.DefaultVerifyModel)
	var rules wordList
	fs.Var(&rules, "rule", `a rule, as "KIND RISK repo:NAME = MODEL" with any of the three; once per rule, in their order, in place of those there`)
	none := fs.Bool("no-rules", false, "remove every rule")
	if err := fs.Parse(args); err != nil {
		return 1, err
	}
	if fs.NArg() > 0 {
		return 1, errors.New(modelUsage)
	}
	var ch agentModelChange
	fs.Visit(func(fl *flag.Flag) {
		switch fl.Name {
		case "default":
			ch.Default = def
		case "route":
			ch.Route = route
		case "triage":
			ch.Triage = triage
		case "plan":
			ch.Plan = plan
		case "review":
			ch.Review = reviewModel
		case "hydrator":
			ch.Hydrator = hydratorModel
		case "verify":
			ch.Verify = verifyModel
		case "rule":
			ch.Rules = (*[]string)(&rules)
		}
	})
	if *none {
		if ch.Rules != nil {
			return 1, errors.New("--rule and --no-rules together say two things; give one")
		}
		ch.Rules = &[]string{}
	}
	if ch.Default == nil && ch.Route == nil && ch.Triage == nil && ch.Plan == nil && ch.Review == nil && ch.Hydrator == nil && ch.Verify == nil && ch.Rules == nil {
		return 1, errors.New("give a setting to change; " + modelUsage)
	}
	said, err := e.setAgentModel(ch)
	if err != nil {
		return 1, err
	}
	fmt.Println(said)
	return 0, nil
}

// modelPickCmd picks a model for one ticket's runs, or lets the rules choose
// again: at once with the orchestrator stopped, or, with it running, through
// a request it takes up between passes, as retry and approve do.
func modelPickCmd(args []string) (int, error) {
	pos, rest := leading(args)
	fs, e := newFlags("model pick")
	if err := fs.Parse(rest); err != nil {
		return 1, err
	}
	if pos = append(pos, fs.Args()...); len(pos) != 2 {
		return 1, errors.New(modelUsage)
	}
	id, model := pos[0], pos[1]
	if model == "auto" {
		model = ""
	}
	dirs, err := e.dirs()
	if err != nil {
		return 1, err
	}
	release, err := lock.Acquire(filepath.Join(dirs.Own, layout.LocksDir), "orchestrator")
	if errors.Is(err, lock.ErrBusy) {
		// The orchestrator is running: it takes the pick up between passes.
		return printAnswer(e.ask(context.Background(), request{Kind: page.ActionModel, ID: id, Model: model}))
	}
	if err != nil {
		return 1, err
	}
	defer release()
	o := &orchestrator.Orchestrator{Table: store.Dir{Root: filepath.Join(dirs.Own, layout.TableDir)}, Now: time.Now}
	rec, err := o.Pick(id, model)
	if err != nil {
		return 1, err
	}
	fmt.Println(picked(rec))
	return 0, nil
}

// picked says what a pick made of a record's model.
func picked(rec store.Record) string {
	if rec.Model == "" {
		return rec.ID + "'s runs have their model chosen by the rules again, from the next one."
	}
	return rec.ID + "'s runs use " + rec.Model + " from the next one, until you pick another."
}

// agentModel is how the orchestrator config chooses models, as serve reads
// it when it queues a task. With no config yet, nothing is set.
func (e *env) agentModel() (orchestrator.AgentModel, error) {
	c, err := loadConfig(e.orchPath)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return orchestrator.AgentModel{}, nil
	case err != nil || c.AgentModel == nil:
		return orchestrator.AgentModel{}, err
	}
	return *c.AgentModel, nil
}

// agyModels lists the models agy can run, from the orchestrator's own state
// folder, where no repository's files are.
func (e *env) agyModels(ctx context.Context) ([]agy.Model, error) {
	dirs, err := e.dirs()
	if err != nil {
		return nil, err
	}
	return agy.Runner{Bin: "agy"}.Models(ctx, dirs.Own)
}

// describeAgentModel says how models are chosen, in a line.
func describeAgentModel(m orchestrator.AgentModel) string {
	def := "the built-in " + task.DefaultModel
	if m.Default != "" {
		def = m.Default
	}
	rules := ""
	switch n := len(m.Rules); n {
	case 0:
	case 1:
		rules = " else the 1 rule's, if its triage fits it,"
	default:
		rules = fmt.Sprintf(" else the first of %d rules its triage fits,", n)
	}
	routeFallback := "the built-in " + task.DefaultRouteModel
	if m.Default != "" {
		routeFallback = m.Default
	}
	route := fmt.Sprintf(" Routing uses the model picked for the ticket, else %s.", routeFallback)
	if m.Route != "" {
		route = fmt.Sprintf(" Routing uses %s, unless a model is picked for the ticket.", m.Route)
	}
	triageFallback := "the built-in " + task.DefaultTriageModel
	if m.Default != "" {
		triageFallback = m.Default
	}
	triage := fmt.Sprintf(" Triage uses the model picked for the ticket, else its repo config's model, else %s.", triageFallback)
	switch {
	case m.Triage != "":
		triage = fmt.Sprintf(" Triage uses %s, unless a model is picked for the ticket.", m.Triage)
	case m.Plan != "":
		triage = fmt.Sprintf(" Triage uses %s (from plan), unless a model is picked for the ticket.", m.Plan)
	}
	planFallback := "the built-in " + task.DefaultPlanModel
	if m.Default != "" {
		planFallback = m.Default
	}
	plan := fmt.Sprintf(" Planning uses the model picked for the ticket, else its repo config's model, else %s.", planFallback)
	if m.Plan != "" {
		plan = fmt.Sprintf(" Planning uses %s, unless a model is picked for the ticket.", m.Plan)
	}
	reviewDef := "the built-in " + task.DefaultReviewModel
	if m.Review != "" {
		reviewDef = m.Review
	}
	rev := fmt.Sprintf(" Adversarial review uses %s.", reviewDef)
	hydratorDef := "the built-in " + task.DefaultHydratorModel
	if m.Hydrator != "" {
		hydratorDef = m.Hydrator
	}
	hyd := fmt.Sprintf(" Context hydration uses %s.", hydratorDef)
	ver := ""
	if m.Verify != "" {
		ver = fmt.Sprintf(" UI verification uses %s.", m.Verify)
	}
	return fmt.Sprintf("A ticket's runs use the model picked for it,%s else its repo config's model, else %s.%s%s%s%s%s%s", rules, def, route, triage, plan, rev, hyd, ver)
}

// agentModelChange is a change to the orchestrator config's agent_model:
// each stage override when non-nil, and the rules, as lines ParseModelRule
// reads, when Rules is set, in place of those there. The CLI's model set and
// the page's form both make one.
type agentModelChange struct {
	Default  *string
	Route    *string
	Triage   *string
	Plan     *string
	Review   *string
	Hydrator *string
	Verify   *string
	Rules    *[]string
}

// setAgentModel changes how models are chosen, as model set and the page's
// form do, checked as serve loads it, and says how they are chosen now. A
// task queued from then on is chosen so.
func (e *env) setAgentModel(ch agentModelChange) (string, error) {
	var rules []orchestrator.ModelRule
	if ch.Rules != nil {
		for _, line := range *ch.Rules {
			if strings.TrimSpace(line) == "" {
				continue
			}
			r, err := orchestrator.ParseModelRule(line)
			if err != nil {
				return "", err
			}
			rules = append(rules, r)
		}
	}
	var now orchestrator.AgentModel
	err := e.editConfig(func(m map[string]json.RawMessage) error {
		if raw, ok := m["agent_model"]; ok {
			if err := json.Unmarshal(raw, &now); err != nil {
				return fmt.Errorf("agent_model: %w", err)
			}
		}
		if ch.Default != nil {
			now.Default = strings.TrimSpace(*ch.Default)
		}
		if ch.Route != nil {
			now.Route = strings.TrimSpace(*ch.Route)
		}
		if ch.Triage != nil {
			now.Triage = strings.TrimSpace(*ch.Triage)
		}
		if ch.Plan != nil {
			now.Plan = strings.TrimSpace(*ch.Plan)
		}
		if ch.Review != nil {
			now.Review = strings.TrimSpace(*ch.Review)
		}
		if ch.Hydrator != nil {
			now.Hydrator = strings.TrimSpace(*ch.Hydrator)
		}
		if ch.Verify != nil {
			now.Verify = strings.TrimSpace(*ch.Verify)
		}
		if ch.Rules != nil {
			now.Rules = rules
		}
		if now.Default == "" && now.Route == "" && now.Triage == "" && now.Plan == "" && now.Review == "" && now.Hydrator == "" && now.Verify == "" && len(now.Rules) == 0 {
			delete(m, "agent_model")
			return nil
		}
		b, err := json.Marshal(now)
		m["agent_model"] = b
		return err
	}, nil)
	if err != nil {
		return "", err
	}
	return describeAgentModel(now) + " It holds for every task queued from now on.", nil
}
