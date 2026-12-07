package planner

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/jkjamies/agy-sdlc/internal/platform/agy"
	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/jkjamies/agy-sdlc/internal/platform/gitx"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"

	_ "embed"
)

var (
	//go:embed prompts/agy_triage.md
	agyTriageTemplate string
	//go:embed prompts/agy_plan.md
	agyPlanTemplate string
	//go:embed prompts/agy_triage_plan.md
	agyTriagePlanTemplate string
	//go:embed prompts/agy_plan_inspect.md
	agyPlanInspect string
	//go:embed prompts/agy_plan_inspect_instructions.md
	agyPlanInspectInstructionsTemplate string
	//go:embed prompts/agy_triage_plan_inspect.md
	agyTriagePlanInspect string
	//go:embed prompts/agy_triage_plan_inspect_instructions.md
	agyTriagePlanInspectInstructionsTemplate string
	//go:embed prompts/agy_prior_inspect.md
	agyPriorInspect string
	//go:embed prompts/agy_prior_inspect_instructions.md
	agyPriorInspectInstructionsTemplate string
)

// DefaultAgyTimeout bounds one headless agy triage or plan turn when
// Agy.Timeout is zero.
const DefaultAgyTimeout = 10 * time.Minute

// triageJSONSchema is passed to agy --json-schema for triage turns.
const triageJSONSchema = `{
  "type": "object",
  "required": ["workable", "kind", "risk", "reason"],
  "properties": {
    "workable": { "type": "boolean" },
    "kind": { "type": "string", "enum": ["bugfix", "feature", "docs", "test", "deps", "refactor", "other"] },
    "risk": { "type": "string", "enum": ["low", "medium", "high"] },
    "reason": { "type": "string" }
  }
}
`

// planJSONSchema is passed to agy --json-schema for grill-me and planning turns.
const planJSONSchema = `{
  "type": "object",
  "required": ["plan", "questions"],
  "properties": {
    "plan": { "type": "string" },
    "questions": {
      "type": "array",
      "items": { "type": "string" }
    },
    "targets": {
      "type": "array",
      "items": {
        "type": "object",
        "required": ["path"],
        "properties": {
          "path": { "type": "string" },
          "symbols": {
            "type": "array",
            "items": { "type": "string" }
          },
          "why": { "type": "string" },
          "new_file": { "type": "boolean" }
        }
      }
    }
  }
}
`

// triagePlanJSONSchema is passed to agy --json-schema for combined triage and
// grill-me planning turns.
const triagePlanJSONSchema = `{
  "type": "object",
  "required": ["workable", "kind", "risk", "reason", "plan", "questions"],
  "properties": {
    "workable": { "type": "boolean" },
    "kind": { "type": "string", "enum": ["bugfix", "feature", "docs", "test", "deps", "refactor", "other"] },
    "risk": { "type": "string", "enum": ["low", "medium", "high"] },
    "reason": { "type": "string" },
    "plan": { "type": "string" },
    "questions": {
      "type": "array",
      "items": { "type": "string" }
    },
    "targets": {
      "type": "array",
      "items": {
        "type": "object",
        "required": ["path"],
        "properties": {
          "path": { "type": "string" },
          "symbols": {
            "type": "array",
            "items": { "type": "string" }
          },
          "why": { "type": "string" },
          "new_file": { "type": "boolean" }
        }
      }
    }
  }
}
`

// HydrateRequest carries the shared read-only checkout inputs passed to
// Agy.HydrateMCP after routing and before triage or planning.
type HydrateRequest struct {
	Scope      HydrateScope
	Input      Input
	Bundle     *ctxbundle.Bundle
	Checkout   string
	ContextDir string
	RepoFiles  []string
}

// Agy runs triage and planning through the headless agy CLI in a fresh,
// read-only checkout of the target repo's base branch, updating the local
// repo copy from the remote first so the agent inspects the current codebase.
type Agy struct {
	// Layout names the state root (where bare repo copies, locks, JSON
	// schemas and private plans/<tmp>/work checkouts live) and whether
	// KeepCheckout retains temporary directories for debugging.
	Layout layout.Layout
	// Sandbox runs agy with --sandbox when true.
	Sandbox bool
	// Timeout is the sliding inactivity timeout per agy turn; 3 * Timeout is
	// enforced as the hard wall-clock ceiling. Zero uses DefaultAgyTimeout.
	Timeout time.Duration
	// Repos loads a target repo's configuration by name.
	Repos func(name string) (repoconfig.Config, error)
	// Model chooses the agy model ID for in in cfg. When nil or returning
	// "", cfg.Model and then task.DefaultPlanModel are used.
	Model func(in Input, cfg repoconfig.Config) (string, error)
	// ModelWhy chooses the agy model ID for in in cfg and explains why it
	// was chosen. When non-nil and returning a non-empty model, it takes
	// precedence over Model.
	ModelWhy func(in Input, cfg repoconfig.Config) (model, why string, err error)
	// Clone checks out branch of url into repo. When nil, a gitx.Copies
	// rooted at Layout.State updates its cached bare copy from the remote
	// and clones at depth 1.
	Clone func(ctx context.Context, url, branch string, repo gitx.Repo) error
	// Run executes agy in dir with prompt, model, schemaPath and timeout.
	// When nil, agy.Runner.Run is used with a fresh conversation.
	Run func(ctx context.Context, dir, prompt, model, schemaPath string, timeout time.Duration, sandbox bool) (agy.Run, error)
	// Sleep waits between agy pre-turn startup retries when Run is nil; nil
	// uses agy.Runner's default context-aware sleep.
	Sleep func(ctx context.Context, d time.Duration) error
	// StageContext stages read-only hydrated attachments into a temporary
	// directory outside State and Work for read_file inspection during planning.
	StageContext func(recordID string, b ctxbundle.Bundle) (string, error)
	// HydrateMCP runs opt-in Layer 2b read-only MCP hydration on the shared
	// read-only repository checkout before triage or planning begins.
	HydrateMCP func(ctx context.Context, req HydrateRequest) (*ctxbundle.Bundle, *StageRun, string, error)
	bin        string // test override for agy binary
}

// HandlesMCPHydration reports whether a runs post-route MCP hydration itself
// on its shared read-only checkout.
func (a *Agy) HandlesMCPHydration() bool {
	return a != nil && a.HydrateMCP != nil
}

const routeJSONSchema = `{
  "type": "object",
  "required": ["repos"],
  "properties": {
    "repos": {
      "type": "array",
      "items": { "type": "string" }
    }
  }
}
`

// Route inspects the configured repositories and the ticket with headless agy
// to infer which repository or repositories the ticket requires changes in.
func (a *Agy) Route(ctx context.Context, in Input, repos []repoconfig.Config) ([]string, error) {
	routed, _, err := a.RouteStage(ctx, in, repos)
	return routed, err
}

// RouteStage runs Route and also returns stage telemetry when headless agy was invoked.
func (a *Agy) RouteStage(ctx context.Context, in Input, repos []repoconfig.Config) ([]string, *StageRun, error) {
	if len(repos) == 0 {
		return nil, nil, nil
	}
	if len(repos) == 1 {
		return []string{repos[0].Name}, nil, nil
	}
	model, why, err := a.chooseModel(in, repos[0])
	if err != nil {
		return nil, nil, err
	}
	plansDir := filepath.Join(a.Layout.State, layout.PlansDir)
	if err := os.MkdirAll(plansDir, layout.DirMode); err != nil {
		return nil, nil, err
	}
	stateDir, err := os.MkdirTemp(plansDir, "route-")
	if err != nil {
		return nil, nil, err
	}
	if !a.Layout.KeepCheckout {
		defer func() {
			_ = os.RemoveAll(stateDir)
		}()
	}
	workDir := filepath.Join(stateDir, "work")
	if err := os.MkdirAll(workDir, layout.DirMode); err != nil {
		return nil, nil, err
	}

	stepLogPath := planStepLogPath(plansDir, in.ID, "route")
	tracker := startPlanProgress(plansDir, in.ID, task.StageRouting, filepath.Base(stepLogPath))
	defer tracker.close()

	type checkedOut struct {
		repo    gitx.Repo
		baseSHA string
	}
	var checkouts []checkedOut
	var names []string
	trackedByRepo := make(map[string][]string, len(repos))
	for _, cfg := range repos {
		dir := filepath.Join(workDir, cfg.Name)
		r := gitx.Repo{WorkTree: dir, GitDir: filepath.Join(stateDir, "git-"+cfg.Name)}
		if err := a.cloneRepo(ctx, cfg.CloneURL, cfg.BaseBranch, r); err != nil {
			return nil, nil, fmt.Errorf("checkout %s (%s): %w", cfg.Name, cfg.BaseBranch, err)
		}
		sha, err := r.HeadSHA(ctx)
		if err != nil {
			return nil, nil, fmt.Errorf("read base commit of %s: %w", cfg.Name, err)
		}
		if files, terr := r.TrackedFiles(ctx); terr == nil && len(files) > 0 {
			trackedByRepo[cfg.Name] = files
		}
		checkouts = append(checkouts, checkedOut{repo: r, baseSHA: sha})
		names = append(names, cfg.Name)
	}
	in.repoFiles = collectRouteRepoFiles(names, trackedByRepo)
	schemaPath := filepath.Join(stateDir, "schema.json")
	if err := os.WriteFile(schemaPath, []byte(routeJSONSchema), layout.FileMode); err != nil {
		return nil, nil, fmt.Errorf("write schema: %w", err)
	}
	cleanupCtx, settings, err := a.stageInputContext(&in)
	if err != nil {
		return nil, nil, err
	}
	defer cleanupCtx()
	prompt := fmt.Sprintf(
		"%s\n\nEach configured repository is checked out in its own subdirectory of the current workspace (%s). Do not modify any files or run git commands that change state.\n\n%s\n",
		routeInstruction(repos),
		strings.Join(names, ", "),
		strings.TrimSpace(fencedMessage(in, "route", "")),
	)
	started := time.Now()
	res, err := a.runAgyWithSettings(ctx, workDir, prompt, model, schemaPath, stepLogPath, settings, tracker)
	elapsed := time.Since(started)
	if err != nil {
		return nil, buildStageRun(res, model, why, elapsed), err
	}
	for _, c := range checkouts {
		if err := checkReadOnly(ctx, c.repo, c.baseSHA); err != nil {
			return nil, buildStageRun(res, model, why, elapsed), err
		}
	}
	raw, sr, err := extractStructured(res, model, why, elapsed)
	if err != nil {
		return nil, sr, err
	}
	routed, err := parseRoute(raw, names)
	if err != nil {
		return nil, sr, err
	}
	return routed, sr, nil
}

func collectRouteRepoFiles(names []string, byRepo map[string][]string) []string {
	if len(names) == 0 || len(byRepo) == 0 {
		return nil
	}
	total := 0
	for _, name := range names {
		total += len(byRepo[name])
	}
	if total == 0 {
		return nil
	}
	out := make([]string, 0, total)
	for idx := 0; len(out) < total; idx++ {
		for _, name := range names {
			if idx < len(byRepo[name]) {
				out = append(out, name+"/"+byRepo[name][idx])
			}
		}
	}
	return out
}

// Triage inspects the checked-out target repo and the ticket with headless agy
// to classify whether the ticket is workable, its kind and its risk.
func (a *Agy) Triage(ctx context.Context, in Input) (Triage, error) {
	tr, _, err := a.TriageStage(ctx, in)
	return tr, err
}

// TriageStage runs Triage and returns stage telemetry for the turn.
func (a *Agy) TriageStage(ctx context.Context, in Input) (Triage, *StageRun, error) {
	raw, sr, err := a.exec(ctx, in, "triage", triageJSONSchema, agyTriagePrompt, nil)
	if err != nil {
		return Triage{}, sr, err
	}
	tr, err := parseTriage(raw)
	if err != nil {
		return Triage{}, sr, err
	}
	return tr, sr, nil
}

// CanCombine reports whether a and other are the same headless Agy instance.
func (a *Agy) CanCombine(other any) bool {
	if a == nil {
		return false
	}
	b, ok := other.(*Agy)
	return ok && b == a
}

// TriageAndPlan inspects the checked-out target repo and the ticket in a single
// headless agy turn, evaluating workability and—when workable—producing open
// questions, a concrete implementation plan, and verified target hints.
func (a *Agy) TriageAndPlan(ctx context.Context, in Input) (CombinedTriagePlan, error) {
	res, _, err := a.TriageAndPlanStage(ctx, in)
	return res, err
}

// TriageAndPlanStage runs TriageAndPlan and returns stage telemetry for the turn.
func (a *Agy) TriageAndPlanStage(ctx context.Context, in Input) (CombinedTriagePlan, *StageRun, error) {
	var comb CombinedTriagePlan
	_, sr, err := a.exec(ctx, in, "plan", triagePlanJSONSchema, agyTriagePlanPrompt, func(ctx context.Context, repo gitx.Repo, baseSHA, raw string) error {
		parsed, rawTargets, perr := parseCombinedTriagePlanWithTargets(raw)
		if perr != nil {
			return perr
		}
		if !parsed.Triage.Workable {
			comb = parsed
			return nil
		}
		targets := resolvePlanTargets(ctx, repo, baseSHA, rawTargets)
		parsed.PlanBaseSHA = baseSHA
		parsed.Targets = targets
		comb = parsed
		return nil
	})
	if err != nil {
		return CombinedTriagePlan{}, sr, err
	}
	return comb, sr, nil
}

// GrillPlan inspects the checked-out target repo and the ticket with headless
// agy to surface any genuine open questions (with recommended default
// assumptions) alongside a concrete implementation plan.
func (a *Agy) GrillPlan(ctx context.Context, in Input) (string, []string, error) {
	plan, questions, _, err := a.GrillPlanStage(ctx, in)
	return plan, questions, err
}

// GrillPlanStage runs GrillPlan and returns stage telemetry for the turn.
func (a *Agy) GrillPlanStage(ctx context.Context, in Input) (string, []string, *StageRun, error) {
	res, sr, err := a.TargetPlanStage(ctx, in)
	if err != nil {
		return "", nil, sr, err
	}
	return res.Plan, res.Questions, sr, nil
}

// TargetPlanStage runs grill-me planning and returns the plan, open questions,
// inspected checkout commit SHA, verified symbol-anchored target hints, and
// stage telemetry for the turn.
func (a *Agy) TargetPlanStage(ctx context.Context, in Input) (PlanResult, *StageRun, error) {
	var out PlanResult
	_, sr, err := a.exec(ctx, in, "plan", planJSONSchema, agyPlanPrompt, func(ctx context.Context, repo gitx.Repo, baseSHA, raw string) error {
		plan, questions, rawTargets, perr := parseGrillPlanWithTargets(raw)
		if perr != nil {
			return perr
		}
		targets := resolvePlanTargets(ctx, repo, baseSHA, rawTargets)
		out = PlanResult{
			Plan:        plan,
			Questions:   questions,
			PlanBaseSHA: baseSHA,
			Targets:     targets,
		}
		return nil
	})
	if err != nil {
		return PlanResult{}, sr, err
	}
	return out, sr, nil
}

// Plan inspects the checked-out target repo and the ticket with headless agy
// to produce a concrete implementation plan before the worker starts.
func (a *Agy) Plan(ctx context.Context, in Input) (string, error) {
	plan, _, _, err := a.GrillPlanStage(ctx, in)
	return plan, err
}

// PlanStage runs Plan and returns stage telemetry for the turn.
func (a *Agy) PlanStage(ctx context.Context, in Input) (string, *StageRun, error) {
	plan, _, sr, err := a.GrillPlanStage(ctx, in)
	return plan, sr, err
}

type execAfterFn func(ctx context.Context, repo gitx.Repo, baseSHA, raw string) error

func (a *Agy) exec(ctx context.Context, in Input, stage, schema string, promptFn func(Input, repoconfig.Config, []string) (string, error), afterFn execAfterFn) (string, *StageRun, error) {
	if a.Repos == nil {
		return "", nil, errors.New("triage: no repo config loader")
	}
	if in.Repo == "" {
		return "", nil, errors.New("triage: ticket names no repo")
	}
	cfg, err := a.Repos(in.Repo)
	if err != nil {
		return "", nil, fmt.Errorf("load repo %s: %w", in.Repo, err)
	}
	model, why, err := a.chooseModel(in, cfg)
	if err != nil {
		return "", nil, err
	}
	plansDir := filepath.Join(a.Layout.State, layout.PlansDir)
	if err := os.MkdirAll(plansDir, layout.DirMode); err != nil {
		return "", nil, err
	}
	stateDir, err := os.MkdirTemp(plansDir, "plan-")
	if err != nil {
		return "", nil, err
	}
	if !a.Layout.KeepCheckout {
		defer func() {
			_ = os.RemoveAll(stateDir)
		}()
	}
	workDir := filepath.Join(stateDir, "work")
	if err := os.MkdirAll(workDir, layout.DirMode); err != nil {
		return "", nil, err
	}

	stepLogPath := planStepLogPath(plansDir, in.ID, stage)
	tracker := startPlanProgress(plansDir, in.ID, planProgressStage(stage), filepath.Base(stepLogPath))
	defer tracker.close()

	checkout := filepath.Join(workDir, "repo")
	repo := gitx.Repo{WorkTree: checkout, GitDir: filepath.Join(stateDir, "git")}
	if err := a.cloneRepo(ctx, cfg.CloneURL, cfg.BaseBranch, repo); err != nil {
		return "", nil, fmt.Errorf("checkout %s (%s): %w", cfg.Name, cfg.BaseBranch, err)
	}
	baseSHA, err := repo.HeadSHA(ctx)
	if err != nil {
		return "", nil, fmt.Errorf("read base commit: %w", err)
	}
	schemaPath := filepath.Join(stateDir, "schema.json")
	if err := os.WriteFile(schemaPath, []byte(schema), layout.FileMode); err != nil {
		return "", nil, fmt.Errorf("write schema: %w", err)
	}
	if files, terr := repo.TrackedFiles(ctx); terr == nil && len(files) > 0 {
		in.repoFiles = files
	}
	cleanupCtx, settings, err := a.stageInputContext(&in)
	if err != nil {
		return "", nil, err
	}
	defer func() {
		if cleanupCtx != nil {
			cleanupCtx()
		}
	}()
	var hydrateRun *StageRun
	var hydrateOutcome string
	attachHydrate := func(sr *StageRun) *StageRun {
		if hydrateRun == nil {
			return sr
		}
		if sr == nil {
			return &StageRun{HydrateRun: hydrateRun, HydrateOutcome: hydrateOutcome}
		}
		cp := *sr
		cp.HydrateRun = hydrateRun
		cp.HydrateOutcome = hydrateOutcome
		return &cp
	}
	if a.HydrateMCP != nil && in.HydrateScope != "" {
		req := HydrateRequest{
			Scope:      in.HydrateScope,
			Input:      in,
			Bundle:     in.Context,
			Checkout:   checkout,
			ContextDir: in.ContextDir,
			RepoFiles:  in.repoFiles,
		}
		updated, hRun, hOut, herr := a.HydrateMCP(ctx, req)
		if hRun != nil {
			hydrateRun = hRun
			if hOut != "" {
				hydrateOutcome = hOut
			} else if herr != nil {
				hydrateOutcome = "failed"
			} else {
				hydrateOutcome = "hydrated"
			}
		}
		if herr != nil && ctx.Err() != nil {
			return "", attachHydrate(nil), herr
		}
		if err := checkReadOnly(ctx, repo, baseSHA); err != nil {
			return "", attachHydrate(nil), err
		}
		if updated != nil {
			nextIn := in
			nextIn.Context = updated
			nextIn.ContextDir = ""
			nextCleanup, nextSettings, err := a.stageInputContext(&nextIn)
			if err != nil {
				return "", attachHydrate(nil), err
			}
			if cleanupCtx != nil {
				cleanupCtx()
			}
			in = nextIn
			cleanupCtx, settings = nextCleanup, nextSettings
		}
		tracker.reset()
	}
	prompt, err := promptFn(in, cfg, presentInstructions(checkout, cfg.InstructionFiles))
	if err != nil {
		return "", attachHydrate(nil), err
	}
	started := time.Now()
	res, err := a.runAgyWithSettings(ctx, checkout, prompt, model, schemaPath, stepLogPath, settings, tracker)
	elapsed := time.Since(started)
	if err != nil {
		return "", attachHydrate(buildStageRun(res, model, why, elapsed)), err
	}
	if err := checkReadOnly(ctx, repo, baseSHA); err != nil {
		return "", attachHydrate(buildStageRun(res, model, why, elapsed)), err
	}
	raw, sr, err := extractStructured(res, model, why, elapsed)
	if err != nil {
		return "", attachHydrate(sr), err
	}
	if afterFn != nil {
		if err := afterFn(ctx, repo, baseSHA, raw); err != nil {
			return "", attachHydrate(sr), err
		}
	}
	return raw, attachHydrate(sr), nil
}

const maxRawTargetCandidates = task.MaxPlanTargets * 4

func resolvePlanTargets(ctx context.Context, repo gitx.Repo, baseSHA string, raw []rawPlanTarget) []task.PlanTarget {
	if len(raw) == 0 {
		return nil
	}
	type candidate struct {
		path    string
		symbols []string
		why     string
		newFile bool
	}
	seenPath := make(map[string]bool, min(len(raw), maxRawTargetCandidates))
	cands := make([]candidate, 0, min(len(raw), maxRawTargetCandidates))
	paths := make([]string, 0, min(len(raw), maxRawTargetCandidates))
	for _, rt := range raw {
		clean, ok := task.CleanTargetPath(rt.Path)
		if !ok || seenPath[clean] {
			continue
		}
		if len(secretscan.Found(clean)) > 0 {
			continue
		}
		syms, symsOK := cleanTargetSymbols(rt.Symbols)
		if !symsOK {
			continue
		}
		why, whyOK := cleanTargetWhy(rt.Why)
		if !whyOK {
			continue
		}
		seenPath[clean] = true
		cands = append(cands, candidate{path: clean, symbols: syms, why: why, newFile: rt.NewFile})
		paths = append(paths, clean)
		if len(cands) == maxRawTargetCandidates {
			break
		}
	}
	if len(cands) == 0 {
		return nil
	}
	entries, err := repo.TargetBlobs(ctx, baseSHA, paths)
	if err != nil {
		return nil
	}
	var out []task.PlanTarget
	for _, c := range cands {
		entry := entries[c.path]
		switch entry.Kind {
		case gitx.TargetBlob:
			out = append(out, task.PlanTarget{
				Path:    c.path,
				BlobSHA: entry.BlobSHA,
				Symbols: c.symbols,
				Why:     c.why,
			})
		case gitx.TargetAbsent:
			if !c.newFile {
				continue
			}
			out = append(out, task.PlanTarget{
				Path:    c.path,
				Symbols: c.symbols,
				Why:     c.why,
			})
		}
		if len(out) == task.MaxPlanTargets {
			break
		}
	}
	return out
}

func sanitizeSingleLine(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			if r == '\n' || r == '\r' || r == '\t' {
				return ' '
			}
			return -1
		}
		return r
	}, s)
	return strings.Join(strings.Fields(s), " ")
}

func cleanTargetSymbols(raw []string) ([]string, bool) {
	if len(raw) == 0 {
		return nil, true
	}
	seen := make(map[string]bool, min(len(raw), task.MaxPlanTargetSymbols))
	var out []string
	for _, s := range raw {
		if len(secretscan.Found(s)) > 0 {
			return nil, false
		}
		cleaned := clip(sanitizeSingleLine(s), task.MaxPlanTargetSymbol)
		if cleaned == "" || seen[cleaned] {
			continue
		}
		if len(secretscan.Found(cleaned)) > 0 {
			return nil, false
		}
		seen[cleaned] = true
		out = append(out, cleaned)
		if len(out) == task.MaxPlanTargetSymbols {
			break
		}
	}
	return out, true
}

func cleanTargetWhy(raw string) (string, bool) {
	if len(secretscan.Found(raw)) > 0 {
		return "", false
	}
	cleaned := clip(sanitizeSingleLine(raw), task.MaxPlanTargetWhy)
	if len(secretscan.Found(cleaned)) > 0 {
		return "", false
	}
	return cleaned, true
}

func (a *Agy) chooseModel(in Input, cfg repoconfig.Config) (string, string, error) {
	if a.ModelWhy != nil {
		m, why, err := a.ModelWhy(in, cfg)
		if err != nil {
			return "", "", fmt.Errorf("choose plan model: %w", err)
		}
		if m != "" {
			return m, why, nil
		}
	}
	model := cfg.Model
	why := "repo setting"
	if a.Model != nil {
		m, err := a.Model(in, cfg)
		if err != nil {
			return "", "", fmt.Errorf("choose plan model: %w", err)
		}
		if m != "" {
			model, why = m, "model rule"
		}
	}
	if model == "" {
		model, why = task.DefaultPlanModel, "default model"
	}
	return model, why, nil
}

func (a *Agy) cloneRepo(ctx context.Context, url, branch string, repo gitx.Repo) error {
	if a.Clone != nil {
		return a.Clone(ctx, url, branch, repo)
	}
	copies := gitx.Copies{
		Dir:   filepath.Join(a.Layout.State, "copies"),
		Locks: filepath.Join(a.Layout.State, layout.LocksDir),
	}
	return copies.Clone(ctx, url, branch, repo)
}

func (a *Agy) stageInputContext(in *Input) (func(), string, error) {
	if in.Context == nil || !in.Context.HasStagedAttachments() || a.StageContext == nil {
		in.ContextDir = ""
		return func() {}, agy.ReadOnlySettings(), nil
	}
	ctxDir, err := a.StageContext(in.ID, *in.Context)
	if err != nil {
		return nil, "", fmt.Errorf("stage context: %w", err)
	}
	if ctxDir == "" {
		in.ContextDir = ""
		return func() {}, agy.ReadOnlySettings(), nil
	}
	settings, err := agy.ReadOnlySettingsWithDirs(a.Layout.State, a.Layout.Work, ctxDir)
	if err != nil {
		_ = os.RemoveAll(ctxDir)
		return nil, "", err
	}
	in.ContextDir = ctxDir
	return func() { _ = os.RemoveAll(ctxDir) }, settings, nil
}

func (a *Agy) runAgy(ctx context.Context, dir, prompt, model, schemaPath, stepLogPath string, tracker *planProgress) (agy.Run, error) {
	return a.runAgyWithSettings(ctx, dir, prompt, model, schemaPath, stepLogPath, "", tracker)
}

func (a *Agy) runAgyWithSettings(ctx context.Context, dir, prompt, model, schemaPath, stepLogPath, settings string, tracker *planProgress) (agy.Run, error) {
	timeout := a.Timeout
	if timeout <= 0 {
		timeout = DefaultAgyTimeout
	}
	if a.Run != nil {
		return a.Run(ctx, dir, prompt, model, schemaPath, timeout, a.Sandbox)
	}
	stepFile, err := os.OpenFile(stepLogPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, layout.FileMode)
	if err != nil {
		return agy.Run{}, fmt.Errorf("open step log: %w", err)
	}
	_ = stepFile.Chmod(layout.FileMode)
	defer stepFile.Close()
	if settings == "" {
		settings = agy.ReadOnlySettings()
	}
	runner := agy.Runner{
		Bin:         cmp.Or(a.bin, "agy"),
		Model:       model,
		SchemaPath:  schemaPath,
		Settings:    settings,
		Timeout:     timeout,
		MaxDuration: 3 * timeout,
		Sandbox:     a.Sandbox,
		Sleep:       a.Sleep,
	}
	return runner.RunTurnOpts(ctx, dir, prompt, "", agy.TurnOpts{
		Steps: stepFile,
		OnProgress: func(tp agy.TurnProgress) {
			tracker.step(tp)
		},
	})
}

func safePlanID(recordID string) string {
	id := strings.ToLower(strings.TrimSpace(recordID))
	if !task.ValidID(id) {
		return "unknown"
	}
	return id
}

func planStepLogPath(plansDir, recordID, stage string) string {
	return filepath.Join(plansDir, fmt.Sprintf("%s-%s.steps.log", safePlanID(recordID), stage))
}

func planProgressStage(stage string) string {
	switch stage {
	case "triage":
		return task.StageTriaging
	case "plan":
		return task.StagePlanning
	default:
		return stage
	}
}

type planProgress struct {
	path string
	snap task.PlanProgress
}

func startPlanProgress(plansDir, recordID, stage, stepLog string) *planProgress {
	id := safePlanID(recordID)
	if stepLog != "" {
		if base := filepath.Base(stepLog); base != "." && base != ".." {
			_ = os.Remove(filepath.Join(plansDir, base))
		}
	}
	now := time.Now()
	p := &planProgress{
		path: filepath.Join(plansDir, id+".progress.json"),
		snap: task.PlanProgress{
			RecordID:  recordID,
			Stage:     stage,
			StartedAt: now,
			UpdatedAt: now,
			StepLog:   stepLog,
		},
	}
	p.write()
	return p
}

func (p *planProgress) reset() {
	if p == nil {
		return
	}
	now := time.Now()
	p.snap.StartedAt = now
	p.snap.UpdatedAt = now
	p.snap.StepIndex = nil
	p.snap.StepTool = ""
	p.snap.StepBreadcrumb = ""
	p.write()
}

func (p *planProgress) step(tp agy.TurnProgress) {
	if p == nil {
		return
	}
	p.snap.UpdatedAt = time.Now()
	p.snap.StepIndex = tp.StepIndex
	p.snap.StepTool = tp.ToolName
	p.snap.StepBreadcrumb = tp.Breadcrumb
	p.write()
}

func (p *planProgress) write() {
	if p == nil || p.path == "" {
		return
	}
	b, err := json.MarshalIndent(p.snap, "", "  ")
	if err != nil {
		return
	}
	writePlanAtomic(p.path, append(b, '\n'))
}

func (p *planProgress) close() {
	if p != nil && p.path != "" {
		_ = os.Remove(p.path)
	}
}

func writePlanAtomic(path string, b []byte) {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*")
	if err != nil {
		return
	}
	tmp := f.Name()
	_, werr := f.Write(b)
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Chmod(tmp, layout.FileMode)
	}
	if werr == nil {
		werr = os.Rename(tmp, path)
	}
	if werr != nil {
		_ = os.Remove(tmp)
	}
}

func checkReadOnly(ctx context.Context, repo gitx.Repo, baseSHA string) error {
	headSHA, err := repo.HeadSHA(ctx)
	if err != nil {
		return fmt.Errorf("read HEAD after agy: %w", err)
	}
	if headSHA != baseSHA {
		return fmt.Errorf("agy moved HEAD from %s to %s during a read-only pass", baseSHA, headSHA)
	}
	changed, err := repo.Changed(ctx, baseSHA)
	if err != nil {
		return fmt.Errorf("read working tree after agy: %w", err)
	}
	if len(changed) > 0 {
		return fmt.Errorf("agy modified files during a read-only pass: %s", strings.Join(changed, ", "))
	}
	return nil
}

func buildStageRun(res agy.Run, model, why string, elapsed time.Duration) *StageRun {
	if res.Envelope.Usage == nil && res.Envelope.Status != "SUCCESS" {
		return nil
	}
	var u task.Usage
	if eu := res.Envelope.Usage; eu != nil {
		u = task.Usage{
			Input:     max(eu.InputTokens, 0),
			Output:    max(eu.OutputTokens, 0),
			Thinking:  max(eu.ThinkingTokens, 0),
			CacheRead: max(eu.CacheReadTokens, 0),
		}
	}
	secs := res.Envelope.DurationSeconds
	if math.IsNaN(secs) || secs <= 0 {
		secs = max(elapsed.Seconds(), 0)
	}
	rounds := res.Envelope.NumTurns
	if rounds <= 0 {
		rounds = 1
	}
	return &StageRun{
		Model:        task.Model{ID: model},
		Rounds:       rounds,
		Usage:        u,
		AgentSeconds: secs,
		FinishedAt:   time.Now().UTC(),
		Why:          why,
	}
}

func extractStructured(res agy.Run, model, why string, elapsed time.Duration) (string, *StageRun, error) {
	sr := buildStageRun(res, model, why, elapsed)
	switch {
	case res.Stalled > 0:
		return "", sr, fmt.Errorf("agy stalled for %s without output%s", res.Stalled, deniedSuffix(res.Denied))
	case res.TimedOut > 0:
		return "", sr, fmt.Errorf("agy exceeded %s max duration%s", res.TimedOut, deniedSuffix(res.Denied))
	case res.ExitCode != 0:
		return "", sr, fmt.Errorf("agy exited %d%s%s", res.ExitCode, errorDetailSuffix(res), deniedSuffix(res.Denied))
	case res.Envelope.Status != "SUCCESS":
		return "", sr, fmt.Errorf("agy status %q%s%s", res.Envelope.Status, errorDetailSuffix(res), deniedSuffix(res.Denied))
	case len(res.Envelope.StructuredOutput) == 0 || string(res.Envelope.StructuredOutput) == "null":
		return "", sr, fmt.Errorf("agy returned no structured output%s", deniedSuffix(res.Denied))
	}
	return string(res.Envelope.StructuredOutput), sr, nil
}

func errorDetailSuffix(res agy.Run) string {
	if detail := res.Envelope.ErrorDetail(); detail != "" {
		return ": " + detail
	}
	return ""
}

func deniedSuffix(denied []string) string {
	if len(denied) == 0 {
		return ""
	}
	return "; agy denied " + strings.Join(denied, ", ")
}

func presentInstructions(checkout string, files []string) []string {
	var out []string
	for _, f := range files {
		clean := filepath.Clean(f)
		if clean == "." || strings.HasPrefix(clean, "..") || filepath.IsAbs(clean) {
			continue
		}
		info, err := os.Stat(filepath.Join(checkout, clean))
		if err == nil && info.Mode().IsRegular() {
			out = append(out, clean)
		}
	}
	return out
}

func agyTriagePrompt(in Input, cfg repoconfig.Config, instructions []string) (string, error) {
	inspect := "Inspect the relevant source files in the repository to judge the ticket against the actual codebase."
	if len(instructions) > 0 {
		inspect = fmt.Sprintf("Read the repository's instruction files (%s) and inspect the relevant source files to judge the ticket against the actual codebase.", strings.Join(instructions, ", "))
	}
	return fmt.Sprintf(strings.TrimSpace(agyTriageTemplate)+"\n", cfg.Name, cfg.BaseBranch, inspect, triageInstruction(cfg.Name), strings.TrimSpace(fencedMessage(in, "triage", ""))), nil
}

func formatInspectPrompt(hasPrior bool, instructions []string, fresh, freshWithInst string) string {
	if hasPrior {
		if len(instructions) > 0 {
			return fmt.Sprintf(strings.TrimSpace(agyPriorInspectInstructionsTemplate), strings.Join(instructions, ", "))
		}
		return strings.TrimSpace(agyPriorInspect)
	}
	if len(instructions) > 0 {
		return fmt.Sprintf(strings.TrimSpace(freshWithInst), strings.Join(instructions, ", "))
	}
	return strings.TrimSpace(fresh)
}

func agyPlanPrompt(in Input, cfg repoconfig.Config, instructions []string) (string, error) {
	instruction, err := grillPlanInstruction(cfg.Name, in.Kind, in.Risk)
	if err != nil {
		return "", err
	}
	inspect := formatInspectPrompt(strings.TrimSpace(in.PriorPlan) != "", instructions, agyPlanInspect, agyPlanInspectInstructionsTemplate)
	return fmt.Sprintf(strings.TrimSpace(agyPlanTemplate)+"\n", cfg.Name, cfg.BaseBranch, inspect, instruction, strings.TrimSpace(fencedMessage(in, "plan", ""))), nil
}

func agyTriagePlanPrompt(in Input, cfg repoconfig.Config, instructions []string) (string, error) {
	inspect := formatInspectPrompt(strings.TrimSpace(in.PriorPlan) != "", instructions, agyTriagePlanInspect, agyTriagePlanInspectInstructionsTemplate)
	return fmt.Sprintf(strings.TrimSpace(agyTriagePlanTemplate)+"\n", cfg.Name, cfg.BaseBranch, inspect, cfg.Name, strings.Join(Kinds, ", "), strings.TrimSpace(fencedMessage(in, "triage and plan", ""))), nil
}
