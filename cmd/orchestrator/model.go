package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/agent/adk"
	"github.com/jkjamies/agy-sdlc/internal/agent/agy"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/orchestrator"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/page"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/platform/agentrt"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/lock"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

const modelUsage = `usage: orchestrator model list | model set [--default MODEL] [--plan MODEL] [--hydrator MODEL] [--rule "KIND RISK repo:NAME = MODEL"]... [--no-rules] | model pick ID MODEL|auto`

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

// modelListCmd prints the default, the rules, and the models each active
// runtime can execute.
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
	dirs, err := e.dirs()
	if err != nil {
		fmt.Printf("couldn't list models: %s\n", printable(err.Error()))
		return 0, nil
	}
	for _, entry := range e.modelListers() {
		listed, lerr := entry.lister.Models(ctx, dirs.Own)
		if lerr != nil {
			fmt.Printf("%s didn't list its models: %s\n", entry.label, printable(lerr.Error()))
			continue
		}
		fmt.Printf("%s can run:\n", entry.label)
		for _, l := range listed {
			fmt.Printf("  %s\t%s\n", printable(l.ID), printable(l.Label))
		}
	}
	return 0, nil
}

type labeledModelLister struct {
	label  string
	lister agentrt.ModelLister
}

func (e *env) modelListers() []labeledModelLister {
	c, err := loadConfig(e.orchPath)
	if err != nil {
		return []labeledModelLister{{label: runtimeAgy, lister: agy.Runner{Bin: "agy"}}}
	}
	var out []labeledModelLister
	if c.usesRuntime(runtimeAgy) {
		out = append(out, labeledModelLister{label: runtimeAgy, lister: agy.Runner{Bin: "agy"}})
	}
	if c.usesRuntime(runtimeADK) && c.Runtime != nil && c.Runtime.ADK != nil {
		out = append(out, labeledModelLister{label: runtimeADK, lister: &adk.Runner{ModelsConfig: *c.Runtime.ADK}})
	}
	return out
}

// modelSetCmd changes the default, the plan model, the hydrator model, the rules, or any of them.
func modelSetCmd(args []string) (int, error) {
	fs, e := newFlags("model set")
	def := fs.String("default", "", "the model for a ticket nothing else chooses one for; empty for the built-in "+task.DefaultModel)
	plan := fs.String("plan", "", "the model planning and triage run with; empty falls back to the repo's model, default, or "+task.DefaultPlanModel)
	hydratorModel := fs.String("hydrator", "", "the model context hydration runs with; empty for the built-in "+task.DefaultHydratorModel)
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
		case "plan":
			ch.Plan = plan
		case "hydrator":
			ch.Hydrator = hydratorModel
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
	if ch.Default == nil && ch.Plan == nil && ch.Hydrator == nil && ch.Rules == nil {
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
func (c config) resolvedAgentModel() orchestrator.AgentModel {
	var m orchestrator.AgentModel
	if c.AgentModel != nil {
		m = *c.AgentModel
	}
	m.StageDefaults = c.stageModelDefaults()
	return m
}

func (e *env) agentModel() (orchestrator.AgentModel, error) {
	c, err := loadConfig(e.orchPath)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return orchestrator.AgentModel{}, nil
	case err != nil:
		return orchestrator.AgentModel{}, err
	}
	return c.resolvedAgentModel(), nil
}

// agyModels lists the models agy can run, from the orchestrator's own state
// folder, where no repository's files are.
func (e *env) agyModels(ctx context.Context) ([]agentrt.Model, error) {
	dirs, err := e.dirs()
	if err != nil {
		return nil, err
	}
	listers := e.modelListers()
	multi := len(listers) > 1
	var out []agentrt.Model
	var errs []error
	for _, entry := range listers {
		listed, lerr := entry.lister.Models(ctx, dirs.Own)
		if lerr != nil {
			errs = append(errs, fmt.Errorf("%s: %w", entry.label, lerr))
			continue
		}
		for _, m := range listed {
			if multi {
				if m.Label != "" {
					m.Label = entry.label + " · " + m.Label
				} else {
					m.Label = entry.label
				}
			}
			out = append(out, m)
		}
	}
	if len(errs) > 0 {
		return out, errors.Join(errs...)
	}
	return out, nil
}

// describeAgentModel says how models are chosen, in a line.
func describeAgentModel(m orchestrator.AgentModel) string {
	codeRt := cmp.Or(m.StageDefaults.CodeRuntime, runtimeAgy)
	planRt := cmp.Or(m.StageDefaults.PlanRuntime, runtimeAgy)
	hydRt := cmp.Or(m.StageDefaults.HydrateRuntime, runtimeAgy)
	samePlanCode := planRt == codeRt

	def := "the built-in " + task.DefaultModel
	if codeRt == runtimeADK {
		def = "the built-in " + cmp.Or(m.StageDefaults.CodeBuiltin, task.DefaultModel)
		if m.StageDefaults.CodeOverride != "" {
			def = m.StageDefaults.CodeOverride
		}
	} else if m.Default != "" {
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
	var plan string
	switch {
	case planRt == runtimeADK && m.StageDefaults.PlanOverride != "":
		if samePlanCode {
			plan = fmt.Sprintf(" Planning and triage use %s, unless a model is picked for the ticket.", m.StageDefaults.PlanOverride)
		} else {
			plan = fmt.Sprintf(" Planning and triage (%s) use %s.", runtimeADK, m.StageDefaults.PlanOverride)
		}
	case planRt == runtimeADK:
		planFallback := "the built-in " + cmp.Or(m.StageDefaults.PlanBuiltin, task.DefaultPlanModel)
		if m.StageDefaults.CodeOverride != "" {
			planFallback = m.StageDefaults.CodeOverride
		}
		if samePlanCode {
			plan = fmt.Sprintf(" Planning and triage use the model picked for the ticket, else its repo config's model, else %s.", planFallback)
		} else {
			plan = fmt.Sprintf(" Planning and triage (%s) use %s.", runtimeADK, planFallback)
		}
	case m.Plan != "":
		if samePlanCode {
			plan = fmt.Sprintf(" Planning and triage use %s, unless a model is picked for the ticket.", m.Plan)
		} else {
			plan = fmt.Sprintf(" Planning and triage (%s) use %s.", runtimeAgy, m.Plan)
		}
	default:
		planFallback := "the built-in " + task.DefaultPlanModel
		if m.Default != "" {
			planFallback = m.Default
		}
		if samePlanCode {
			plan = fmt.Sprintf(" Planning and triage use the model picked for the ticket, else its repo config's model, else %s.", planFallback)
		} else {
			plan = fmt.Sprintf(" Planning and triage (%s) use %s.", runtimeAgy, planFallback)
		}
	}
	hydratorDef := "the built-in " + task.DefaultHydratorModel
	if hydRt == runtimeADK {
		hydratorDef = "the built-in " + cmp.Or(m.StageDefaults.HydratorBuiltin, task.DefaultHydratorModel)
		if m.StageDefaults.HydratorOverride != "" {
			hydratorDef = m.StageDefaults.HydratorOverride
		} else if m.StageDefaults.CodeOverride != "" {
			hydratorDef = m.StageDefaults.CodeOverride
		}
	} else if m.Hydrator != "" {
		hydratorDef = m.Hydrator
	}
	hyd := fmt.Sprintf(" Context hydration uses %s.", hydratorDef)
	return fmt.Sprintf("A ticket's runs use the model picked for it,%s else its repo config's model, else %s.%s%s", rules, def, plan, hyd)
}

// agentModelChange is a change to the orchestrator config's agent_model:
// the default, when Default is set, the plan model, when Plan is set, the
// hydrator model, when Hydrator is set, and the rules, as lines ParseModelRule
// reads, when Rules is, in place of those there. The CLI's model set and the
// page's form both make one.
type agentModelChange struct {
	Default  *string
	Plan     *string
	Hydrator *string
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
		var (
			rt        runtimeConfig
			hasRT     bool
			rtChanged bool
		)
		if raw, ok := m["runtime"]; ok {
			if err := json.Unmarshal(raw, &rt); err != nil {
				return fmt.Errorf("runtime: %w", err)
			}
			hasRT = true
		}
		var cfg config
		if hasRT {
			cfg.Runtime = &rt
		}
		if ch.Default != nil {
			val := strings.TrimSpace(*ch.Default)
			if cfg.codeRuntime() == runtimeADK && rt.ADK != nil {
				rt.ADK.DefaultModel = val
				rtChanged = true
			} else {
				now.Default = val
			}
		}
		if ch.Plan != nil {
			val := strings.TrimSpace(*ch.Plan)
			if cfg.planRuntime() == runtimeADK && rt.ADK != nil {
				rt.ADK.PlanModel = val
				rtChanged = true
			} else {
				now.Plan = val
			}
		}
		if ch.Hydrator != nil {
			val := strings.TrimSpace(*ch.Hydrator)
			if cfg.hydrateRuntime() == runtimeADK && rt.ADK != nil {
				rt.ADK.HydratorModel = val
				rtChanged = true
			} else {
				now.Hydrator = val
			}
		}
		if ch.Rules != nil {
			now.Rules = rules
		}
		if rtChanged {
			b, err := json.Marshal(rt)
			if err != nil {
				return err
			}
			m["runtime"] = b
		}
		if now.Default == "" && now.Plan == "" && now.Hydrator == "" && len(now.Rules) == 0 {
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
	if c, cerr := loadConfig(e.orchPath); cerr == nil {
		now.StageDefaults = c.stageModelDefaults()
	}
	return describeAgentModel(now) + " It holds for every task queued from now on.", nil
}
