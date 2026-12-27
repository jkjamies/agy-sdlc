// Package planner runs the pre-worker routing, triage, grill-me, and planning
// stages as ADK agents or headless agy turns. Triage decides whether a ticket
// is work the coding agent should take, and what kind of work at what risk;
// planning writes a short plan (and optional open questions) for the change.
//
// The ticket is untrusted. It goes in the user message, inside a fence it
// can't predict, and never in an agent's instruction: ADK fills {name}
// placeholders in instructions from session state, so a ticket with braces
// in it would break the run, or worse, read state. The instructions come
// through an InstructionProvider, which ADK leaves alone. And the models'
// answers are checked against the schema before anything uses them, since
// ADK doesn't validate output itself.
package planner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
	"google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/agent/llmagent"
	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/runner"
	"google.golang.org/adk/v2/session"
	"google.golang.org/genai"

	_ "embed"
)

var (
	//go:embed prompts/route.md
	routeTemplate string
	//go:embed prompts/triage.md
	triageTemplate string
	//go:embed prompts/plan.md
	planTemplate string
	//go:embed prompts/grill_plan.md
	grillPlanTemplate string
)

// Kinds and Risks are the values triage may answer with, and the values
// model-selection rules match on.
var (
	Kinds = []string{"bugfix", "feature", "docs", "test", "deps", "refactor", "other"}
	Risks = []string{"low", "medium", "high"}
)

// StageRun carries per-stage telemetry returned by pre-worker route, triage,
// and plan calls.
type StageRun struct {
	Model          task.Model
	Rounds         int
	Usage          task.Usage
	AgentSeconds   float64
	FinishedAt     time.Time
	Why            string
	HydrateRun     *StageRun
	HydrateOutcome string
}

// HydrateScope names the pre-worker stage that triggers post-route
// shared-checkout hydration so future stages (such as PR resolve) can attach
// without signature rewrites.
type HydrateScope string

// Supported post-route hydration scopes.
const (
	HydrateScopeTriage HydrateScope = "triage"
	HydrateScopePlan   HydrateScope = "plan"
)

// Triage is the triage step's judgement.
type Triage struct {
	Workable        bool
	Kind            string // bugfix, feature, docs, test, deps, refactor, other
	Risk            string // low, medium, high
	Reason          string
	Notes           string   // optional concise codebase discovery notes for planning
	RelevantFiles   []string // optional verified repo-relative tracked paths for planning
	NeedsUIRepro    bool
	ReproHypothesis *uiverify.ReproHypothesis
}

// PlanResult is the structured output of a planning turn, pairing the prose
// plan and open questions with the inspected checkout commit, verified
// symbol-anchored target hints, and optional upfront UI verification plan.
type PlanResult struct {
	Plan                   string
	Questions              []string
	PlanBaseSHA            string
	Targets                []task.PlanTarget
	VerificationPlan       *uiverify.Plan
	VerificationSkipReason string
}

type rawPlanTarget struct {
	Path    string   `json:"path"`
	Symbols []string `json:"symbols"`
	Why     string   `json:"why"`
	NewFile bool     `json:"new_file"`
}

// Input holds the ticket and prior-planning context a planner stage needs,
// decoupled from the orchestrator's record store.
type Input struct {
	ID                    string
	Source                string
	SourceName            string
	Key                   string
	URL                   string
	Title                 string
	Body                  string
	Repo                  string
	Components            []string
	Labels                []string
	Kind                  string
	Risk                  string
	Model                 string
	PriorPlan             string
	PriorTicket           string
	PriorTargets          []task.PlanTarget
	PriorVerificationPlan *uiverify.Plan
	Context               *ctxbundle.Bundle
	ContextDir            string
	HydrateScope          HydrateScope
	ReproSummary          string
	ReproObserved         string
	ReproFlow             string
	ReproBaseSHA          string
	ReproDir              string
	ReproScreenshots      []string
	stagedReproShots      []string
	repoFiles             []string
	repoFilesPath         string
	repoFilesMaxBytes     int
	routeSummaries        string
	routeNoTools          bool
}

// TicketSnapshot returns a bounded title-and-body snapshot for incremental
// delta replanning.
func TicketSnapshot(title, body string) string {
	title = strings.ReplaceAll(strings.ReplaceAll(title, "\r\n", "\n"), "\r", "\n")
	body = strings.ReplaceAll(strings.ReplaceAll(body, "\r\n", "\n"), "\r", "\n")
	snap := "Title: " + title
	if body != "" {
		snap += "\n\n" + body
	}
	return clip(snap, maxTicket)
}

const (
	maxTicket    = 24 * 1024 // of the ticket's text, in the message
	maxReason    = 1000
	maxPlan      = 8000
	maxQuestion  = 1000
	maxQuestions = 10
)

// Agents runs triage on the fast model and planning on the strong one.
type Agents struct {
	Fast, Strong       model.LLM
	FastWhy, StrongWhy string
	Timeout            time.Duration // per call; 5 minutes by default
	// ID makes each call's session name and fence marker; nil for a
	// random one, which every call but a test's has.
	ID func() string
}

var triageSchema = &genai.Schema{
	Type:     genai.TypeObject,
	Required: []string{"workable", "kind", "risk", "reason"},
	Properties: map[string]*genai.Schema{
		"workable": {Type: genai.TypeBoolean, Description: "whether the coding agent should take the ticket"},
		"kind":     {Type: genai.TypeString, Enum: Kinds},
		"risk":     {Type: genai.TypeString, Enum: Risks},
		"reason":   {Type: genai.TypeString, Description: "one or two sentences for the ticket's owner"},
	},
}

var planSchema = &genai.Schema{
	Type:     genai.TypeObject,
	Required: []string{"plan"},
	Properties: map[string]*genai.Schema{
		"plan": {Type: genai.TypeString, Description: "the plan, in at most 300 words"},
	},
}

// Route infers which of the configured repositories a ticket targets when its
// labels and components don't name them. It returns an empty slice when the
// ticket doesn't give enough information to choose.
func (a Agents) Route(ctx context.Context, in Input, repos []repoconfig.Config) ([]string, error) {
	routed, _, err := a.RouteStage(ctx, in, repos)
	return routed, err
}

// RouteStage runs Route and also returns stage telemetry when a model was called.
func (a Agents) RouteStage(ctx context.Context, in Input, repos []repoconfig.Config) ([]string, *StageRun, error) {
	if len(repos) == 0 {
		return nil, nil, nil
	}
	if len(repos) == 1 {
		return []string{repos[0].Name}, nil, nil
	}
	names := make([]string, 0, len(repos))
	for _, r := range repos {
		names = append(names, r.Name)
	}
	schema := &genai.Schema{
		Type:     genai.TypeObject,
		Required: []string{"repos"},
		Properties: map[string]*genai.Schema{
			"repos": {
				Type:        genai.TypeArray,
				Description: "the configured repositories the ticket requires changes in, or empty when ambiguous",
				Items:       &genai.Schema{Type: genai.TypeString, Enum: names},
			},
		},
	}
	why := a.FastWhy
	if why == "" {
		why = "fast model"
	}
	in.Context = nil
	in.ContextDir = ""
	answer, sr, err := a.ask(ctx, "route", a.Fast, why, routeInstruction(repos), schema, a.message(in, "route"))
	if err != nil {
		return nil, sr, err
	}
	routed, err := parseRoute(answer, names)
	if err != nil {
		return nil, sr, err
	}
	return routed, sr, nil
}

func routeInstruction(repos []repoconfig.Config) string {
	var list strings.Builder
	for _, r := range repos {
		var checkNames []string
		for _, ch := range r.Checks {
			checkNames = append(checkNames, ch.Name+": "+strings.Join(ch.Command, " "))
		}
		if len(checkNames) > 0 {
			fmt.Fprintf(&list, "- %s (%s; checks: %s)\n", r.Name, r.CloneURL, strings.Join(checkNames, ", "))
		} else {
			fmt.Fprintf(&list, "- %s (%s)\n", r.Name, r.CloneURL)
		}
	}
	return fmt.Sprintf(strings.TrimSpace(routeTemplate), list.String())
}

func parseRoute(answer string, allowed []string) ([]string, error) {
	var out struct {
		Repos []string `json:"repos"`
	}
	if err := json.Unmarshal([]byte(answer), &out); err != nil {
		return nil, fmt.Errorf("route answered with something other than its JSON: %w", err)
	}
	if out.Repos == nil {
		return nil, errors.New("route didn't list repos")
	}
	var chosen []string
	for _, r := range out.Repos {
		r = strings.TrimSpace(r)
		matched := false
		for _, a := range allowed {
			if strings.EqualFold(r, a) {
				matched = true
				if !slices.Contains(chosen, a) {
					chosen = append(chosen, a)
				}
				break
			}
		}
		if !matched {
			return nil, fmt.Errorf("route answered with unknown repo %q", clip(r, 40))
		}
	}
	return chosen, nil
}

// Triage judges a ticket.
func (a Agents) Triage(ctx context.Context, in Input) (Triage, error) {
	tr, _, err := a.TriageStage(ctx, in)
	return tr, err
}

// TriageStage runs Triage and returns stage telemetry for the turn.
func (a Agents) TriageStage(ctx context.Context, in Input) (Triage, *StageRun, error) {
	why := a.FastWhy
	if why == "" {
		why = "fast model"
	}
	instruction := triageInstruction(in.Repo)
	answer, sr, err := a.ask(ctx, "triage", a.Fast, why, instruction, triageSchema, a.message(in, "triage"))
	if err != nil {
		return Triage{}, sr, err
	}
	tr, err := parseTriage(answer)
	if err != nil {
		return Triage{}, sr, err
	}
	// Agents.TriageStage runs without a repository checkout and cannot verify
	// relevant_files against git TargetBlobs, so never carry unverified discovery.
	tr.Notes, tr.RelevantFiles = "", nil
	return tr, sr, nil
}

func triageInstruction(repo string) string {
	return fmt.Sprintf(strings.TrimSpace(triageTemplate), repo, strings.Join(Kinds, ", "))
}

func parseTriage(answer string) (Triage, error) {
	return parseTriageForConfig(answer, false)
}

const (
	maxTriageNotes         = 8192
	maxTriageRelevantFiles = task.MaxPlanTargets
)

func parseTriageForConfig(answer string, reproEnabled bool) (Triage, error) {
	var out struct {
		Workable        *bool                     `json:"workable"`
		Kind            string                    `json:"kind"`
		Risk            string                    `json:"risk"`
		Reason          string                    `json:"reason"`
		Notes           string                    `json:"notes"`
		RelevantFiles   []string                  `json:"relevant_files"`
		NeedsUIRepro    bool                      `json:"needs_ui_repro"`
		ReproHypothesis *uiverify.ReproHypothesis `json:"repro_hypothesis"`
	}
	if err := json.Unmarshal([]byte(answer), &out); err != nil {
		return Triage{}, fmt.Errorf("triage answered with something other than its JSON: %w", err)
	}
	switch {
	case out.Workable == nil:
		return Triage{}, errors.New("triage didn't say whether the ticket is workable")
	case !slices.Contains(Kinds, out.Kind):
		return Triage{}, fmt.Errorf("triage answered with kind %q", clip(out.Kind, 40))
	case !slices.Contains(Risks, out.Risk):
		return Triage{}, fmt.Errorf("triage answered with risk %q", clip(out.Risk, 40))
	case strings.TrimSpace(out.Reason) == "":
		return Triage{}, errors.New("triage gave no reason")
	}
	tr := Triage{
		Workable: *out.Workable,
		Kind:     out.Kind,
		Risk:     out.Risk,
		Reason:   clip(strings.TrimSpace(out.Reason), maxReason),
	}
	if tr.Workable {
		if rawNotes := strings.TrimSpace(out.Notes); rawNotes != "" {
			redacted, _ := secretscan.RedactLines(rawNotes)
			if ctxbundle.URLUserinfo(redacted) {
				redacted = "[credential withheld: url-userinfo]"
			}
			tr.Notes = strings.TrimSpace(clip(redacted, maxTriageNotes))
		}
		tr.RelevantFiles = cleanTriageRelevantFiles(out.RelevantFiles)
	}
	if reproEnabled && tr.Workable && tr.Kind == "bugfix" && out.NeedsUIRepro {
		tr.NeedsUIRepro = true
		if out.ReproHypothesis != nil {
			hyp := out.ReproHypothesis.Clone()
			hyp.Normalize()
			if hyp.Validate() == nil {
				tr.ReproHypothesis = hyp
			}
		}
	}
	return tr, nil
}

// Plan writes a plan for a triaged ticket. Its kind and risk are checked
// values from triage, so the instruction holds nothing a ticket wrote.
func (a Agents) Plan(ctx context.Context, in Input) (string, error) {
	plan, _, err := a.PlanStage(ctx, in)
	return plan, err
}

// PlanStage runs Plan and returns stage telemetry for the turn.
func (a Agents) PlanStage(ctx context.Context, in Input) (string, *StageRun, error) {
	instruction, err := planInstruction(in.Repo, in.Kind, in.Risk)
	if err != nil {
		return "", nil, err
	}
	why := a.StrongWhy
	if why == "" {
		why = "strong model"
	}
	answer, sr, err := a.ask(ctx, "plan", a.Strong, why, instruction, planSchema, a.message(in, "plan"))
	if err != nil {
		return "", sr, err
	}
	plan, err := parsePlan(answer)
	if err != nil {
		return "", sr, err
	}
	return plan, sr, nil
}

func planInstruction(repo, kind, risk string) (string, error) {
	if !slices.Contains(Kinds, kind) || !slices.Contains(Risks, risk) {
		return "", fmt.Errorf("can't plan %q work at %q risk", kind, risk)
	}
	return fmt.Sprintf(strings.TrimSpace(planTemplate), repo, kind, risk), nil
}

func grillPlanInstruction(repo, kind, risk string) (string, error) {
	if !slices.Contains(Kinds, kind) || !slices.Contains(Risks, risk) {
		return "", fmt.Errorf("can't plan %q work at %q risk", kind, risk)
	}
	return fmt.Sprintf(strings.TrimSpace(grillPlanTemplate), repo, kind, risk), nil
}

func parseGrillPlanWithTargets(answer string) (string, []string, []rawPlanTarget, error) {
	var out struct {
		Plan      string          `json:"plan"`
		Questions []string        `json:"questions"`
		Targets   []rawPlanTarget `json:"targets"`
	}
	if err := json.Unmarshal([]byte(answer), &out); err != nil {
		return "", nil, nil, fmt.Errorf("plan answered with something other than its JSON: %w", err)
	}
	plan := strings.TrimSpace(out.Plan)
	if plan == "" {
		return "", nil, nil, errors.New("the plan was empty")
	}
	var questions []string
	for _, q := range out.Questions {
		q = strings.TrimSpace(q)
		if q == "" {
			continue
		}
		questions = append(questions, clip(q, maxQuestion))
		if len(questions) == maxQuestions {
			break
		}
	}
	return clip(plan, maxPlan), questions, out.Targets, nil
}

func parseGrillPlan(answer string) (string, []string, error) {
	plan, questions, _, err := parseGrillPlanWithTargets(answer)
	return plan, questions, err
}

func parsePlan(answer string) (string, error) {
	plan, _, err := parseGrillPlan(answer)
	return plan, err
}

// ask runs one agent once, in a session of its own, and returns its answer and telemetry.
func (a Agents) ask(ctx context.Context, name string, llm model.LLM, why, instruction string, schema *genai.Schema, msg string) (string, *StageRun, error) {
	if llm == nil {
		return "", nil, fmt.Errorf("no model for %s", name)
	}
	ag, err := llmagent.New(llmagent.Config{
		Name:        name,
		Description: "the orchestrator's " + name + " step",
		Model:       llm,
		// A provider's instruction is used as written: ADK fills no
		// placeholders in it.
		InstructionProvider:      func(agent.ReadonlyContext) (string, error) { return instruction, nil },
		OutputSchema:             schema,
		GenerateContentConfig:    &genai.GenerateContentConfig{Temperature: genai.Ptr[float32](0)},
		DisallowTransferToParent: true,
		DisallowTransferToPeers:  true,
	})
	if err != nil {
		return "", nil, err
	}
	r, err := runner.New(runner.Config{AppName: "agy-sdlc", Agent: ag, SessionService: session.InMemoryService(), AutoCreateSession: true})
	if err != nil {
		return "", nil, err
	}
	timeout := a.Timeout
	if timeout == 0 {
		timeout = 5 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	started := time.Now()
	var answer strings.Builder
	var u task.Usage
	stageRun := func() *StageRun {
		return &StageRun{
			Model:        task.Model{ID: llm.Name()},
			Rounds:       1,
			Usage:        u,
			AgentSeconds: max(time.Since(started).Seconds(), 0),
			FinishedAt:   time.Now().UTC(),
			Why:          why,
		}
	}
	for ev, err := range r.Run(ctx, "orchestrator", name+"-"+a.id(), genai.NewContentFromText(msg, genai.RoleUser), agent.RunConfig{StreamingMode: agent.StreamingModeSSE}) {
		if err != nil {
			var sr *StageRun
			if u != (task.Usage{}) {
				sr = stageRun()
			}
			return "", sr, fmt.Errorf("%s: %w", name, err)
		}
		if ev == nil || ev.Partial {
			continue
		}
		if um := ev.UsageMetadata; um != nil {
			cand := max(int64(um.CandidatesTokenCount), 0)
			think := max(int64(um.ThoughtsTokenCount), 0)
			u.Input += max(int64(um.PromptTokenCount), 0)
			u.Output += cand + think
			u.Thinking += think
			u.CacheRead += max(int64(um.CachedContentTokenCount), 0)
		}
		if ev.Content == nil {
			continue
		}
		for _, p := range ev.Content.Parts {
			if p != nil && p.Text != "" && !p.Thought {
				answer.WriteString(p.Text)
			}
		}
	}
	return strings.TrimSpace(answer.String()), stageRun(), nil
}
