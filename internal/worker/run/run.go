// Package run executes one task. It coordinates checkout setup
// (internal/worker/workspace), agent turns (internal/worker/turn), and
// post-turn verification (internal/validator/validator), packaging the
// verified patch and result.json when the loop ends. The agent only edits;
// every decision about the change is made here and in the validator.
package run

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/agy"
	"github.com/jkjamies/agy-sdlc/internal/platform/gitx"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
	"github.com/jkjamies/agy-sdlc/internal/validator/validator"
	"github.com/jkjamies/agy-sdlc/internal/worker/turn"
	"github.com/jkjamies/agy-sdlc/internal/worker/workspace"
)

// Agent makes the change, and says which model it makes it with.
type Agent = turn.Agent

// Reviewer reviews the working tree against opts. opts.BaseSHA sets the base
// commit and opts.Env passes environment overrides such as GIT_DIR.
type Reviewer = validator.Reviewer

// ReviewAgent runs one headless read-only agy turn for adversarial code review.
type ReviewAgent = validator.ReviewAgent

// ThreadReminder follows every fix-round prompt in a resolve task, so the
// final answer covers every thread, check, and comment rather than only the
// round's work.
var ThreadReminder = turn.ThreadReminder

// SyncReminder follows fix-round prompts in a pure base-sync task that has no
// review threads or failing CI checks.
var SyncReminder = turn.SyncReminder

// Deps are the effects the loop needs. Tests replace them.
type Deps struct {
	Agent        Agent
	Reviewer     Reviewer
	ReviewAgent  ReviewAgent
	UIVerifier   validator.UIVerifier
	UIReproducer UIReproducer
	// VerifierConfig holds global UI verifier defaults (MCP server, tool
	// allowlist, video recording, media limits) when UIVerifier/UIReproducer is
	// nil and cfg.UIVerify is enabled.
	VerifierConfig *uiverify.GlobalConfig
	// VerifyStageDir is an optional task-scoped read-only directory where
	// failing UI verification and bug reproduction screenshots are staged for
	// coding turns.
	VerifyStageDir string
	// ReproOutDir optionally names the directory holding pre-planning bug
	// reproduction artifacts (screenshots) to stage 0400 into VerifyStageDir
	// for coding turns.
	ReproOutDir string
	Clone       func(ctx context.Context, url, branch string, repo gitx.Repo) error
	Exec        func(ctx context.Context, dir string, env, argv []string, log io.Writer) error
	Now         func() time.Time
	// Sleep waits out a review the CLI refused for its rate limit; nil
	// waits for real.
	Sleep func(ctx context.Context, d time.Duration) error
	// Sandbox wraps a setup command or a check to run in the Seatbelt
	// sandbox, for a repo whose config asks for it; nil where there is
	// none, and then such a repo's run fails rather than run them bare.
	Sandbox func(argv []string) ([]string, error)
	// Fence makes the marker that fences each piece of untrusted text in a
	// prompt; nil for a random one, which every run but a test's has.
	Fence func(label string) string
	// ReadOnlyDirs lists optional worker-staged read-only directories outside
	// the checkout that prompts name alongside the checkout's own files.
	ReadOnlyDirs []string
	// UnsandboxedAgent reports that agy is running with --sandbox=false, so
	// prompts omit mkdir, mv, and rm shell tree commands alongside SlotSettingsForMode.
	UnsandboxedAgent bool
	// DiffDir is an optional task-scoped read-only directory where PrepareMerge
	// writes pre-chunked merge diffs and StageReviewDiff writes review-triage
	// diffs; when empty, Execute creates and removes a temporary directory
	// automatically.
	DiffDir string
	// LogDir is an optional task-scoped read-only directory where failed local
	// setup/check logs and full CI check outputs are staged; when empty,
	// Execute creates and removes a temporary directory automatically.
	LogDir string
	// ContextDir is an optional task-scoped read-only directory where hydrated
	// ticket attachments and spilled items are staged.
	ContextDir string
	// PrepareMerge prepares the 3-way merged working tree and pre-chunked code
	// diffs for a base-sync resolve task; nil uses repo.PrepareMerge.
	PrepareMerge func(ctx context.Context, url, headRef, baseRef, headSHA, baseSHA, diffDir string, protectedFn func(string) bool, repo gitx.Repo) (gitx.MergePrep, error)
	// PrepareSeedMerge prepares the 3-way merged working tree and pre-chunked
	// code diffs when a resumed task's saved patch is rooted at an older base
	// commit than the current BaseRef tip; nil uses repo.PrepareSeedMerge.
	PrepareSeedMerge func(ctx context.Context, url, baseRef, seedCommitSHA, baseSHA, diffDir string, protectedFn func(string) bool, repo gitx.Repo) (gitx.MergePrep, error)
	// EnsureCommit fetches commitSHA and its merge-base with currentBaseSHA
	// into repo when a resumed checkpoint sits on an older base commit; nil
	// uses repo.EnsureCommit.
	EnsureCommit func(ctx context.Context, url, baseRef, commitSHA, currentBaseSHA string, repo gitx.Repo) error
}

// DefaultDeps wires the real git, process and clock implementations.
func DefaultDeps(agent Agent, reviewer Reviewer) Deps {
	return Deps{
		Agent: agent, Reviewer: reviewer,
		Clone: gitx.Clone, PrepareMerge: workspace.DefaultPrepareMerge, PrepareSeedMerge: workspace.DefaultPrepareSeedMerge,
		Exec: workspace.ExecCommand, Now: time.Now,
	}
}

// MakeDiffDir creates a task-scoped directory under /tmp (falling back to the
// OS temp directory) with resolved symlinks and 0700 permissions for staging
// read-only unified diff chunks.
func MakeDiffDir() (string, error) {
	return workspace.MakeDiffDir()
}

// MakeLogDir creates a task-scoped directory under /tmp (falling back to the
// OS temp directory) with resolved symlinks and 0700 permissions for staging
// read-only check logs and CI check outputs.
func MakeLogDir() (string, error) {
	return workspace.MakeLogDir()
}

// MakeContextDir creates a task-scoped directory under /tmp (falling back to
// the OS temp directory) with resolved symlinks and 0700 permissions for
// staging read-only hydrated context attachments.
func MakeContextDir() (string, error) {
	return workspace.MakeContextDir()
}

// Execute runs t and writes result.json, the patch and the logs to its output
// directory. The error is non-nil only if result.json could not be written.
func Execute(ctx context.Context, t task.Task, cfg repoconfig.Config, ly layout.Layout, d Deps) (task.Result, error) {
	if d.PrepareMerge == nil {
		d.PrepareMerge = workspace.DefaultPrepareMerge
	}
	if d.PrepareSeedMerge == nil {
		d.PrepareSeedMerge = workspace.DefaultPrepareSeedMerge
	}
	p := ly.For(t.ID)
	r := newRunner(t, cfg, p, d)
	if r.uiCloser != nil {
		defer func() {
			closeCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			r.uiCloser(closeCtx)
		}()
	}

	if res, done, err := r.prepareDirs(p); done {
		return res, err
	}
	r.initProgress()
	res := r.execute(ctx)
	if !ly.KeepCheckout {
		// Publishing reads only the outputs, so the checkout and its git
		// directory go now. A removal that fails is left to the next run's
		// clean start.
		os.RemoveAll(p.Checkout)
		os.RemoveAll(p.GitDir)
	}
	return res, r.writeErr
}

type runner struct {
	t        task.Task
	cfg      repoconfig.Config
	d        Deps
	p        layout.Paths
	ws       *workspace.Workspace
	base     *validator.Baseline
	val      *validator.Validator
	turns    *turn.Runner
	usage    *turn.UsageTracker
	res      task.Result
	threads  []agy.ThreadReport
	writeErr error

	resolveTask  task.Task
	stagedChecks map[string]string
	roundHistory []turn.RoundNote

	progMu            sync.Mutex
	prog              task.Progress
	lastProgWrite     time.Time
	progClosed        bool
	runUsage          task.Usage
	totalOnlyTokens   int64
	roundTokens       int64
	roundUsage        task.Usage
	intraTokens       int64
	intraUsage        task.Usage
	activeRound       *task.Round
	completedAgentSec float64
	curRoundAgentSec  float64
	activeReason      string
	activeAddressing  []task.ProgressItem
	uiCloser          func(context.Context)
	uiVerifier        *runnerUIVerifier
	reproducer        UIReproducer
	stagedReproShots  []string
	verifyTokensAdded int64
}

func newRunner(t task.Task, cfg repoconfig.Config, p layout.Paths, d Deps) *runner {
	repo := gitx.Repo{GitDir: p.GitDir, WorkTree: p.Checkout}
	started := d.Now()
	r := &runner{
		t:     t,
		cfg:   cfg,
		d:     d,
		p:     p,
		usage: &turn.UsageTracker{},
		res:   task.Result{TaskID: t.ID, Issued: t.Issued, Repo: t.Repo, Ticket: t.Ticket, Mode: t.PassMode(), StartedAt: started},
	}
	r.base = &validator.Baseline{
		Checkout:  p.Checkout,
		Config:    cfg,
		Repo:      repo,
		MergeSync: t.PR != nil && t.PR.BaseSHA != "",
	}
	repo.HeldFn = r.base.IsHeld
	r.base.Repo = repo
	r.ws = &workspace.Workspace{
		Task:               t,
		Config:             cfg,
		Paths:              p,
		Repo:               repo,
		ReadOnlyDirs:       slices.Clone(d.ReadOnlyDirs),
		CloneTimeout:       workspace.CloneTimeout,
		CloneFn:            d.Clone,
		PrepareMergeFn:     d.PrepareMerge,
		PrepareSeedMergeFn: d.PrepareSeedMerge,
		ExecFn:             d.Exec,
		SandboxFn:          d.Sandbox,
		FenceFn:            d.Fence,
		MatchProtectedFn:   r.base.MatchProtected,
		InspectTreeFn:      r.base.Inspect,
		ScanSecretsFn:      r.base.Secrets,
		FindSymlinksFn:     func(paths []string) []string { return validator.Symlinks(p.Checkout, paths) },
		OnSymlinksFn:       func(m []gitx.SymlinkMapping) { r.base.SymlinkMappings = m },
		OnProgressFn:       r.updateProgress,
	}
	if d.EnsureCommit != nil {
		r.ws.FetchSeedFn = func(ctx context.Context, url, baseRef, seedBaseSHA, currentBaseSHA string) error {
			return d.EnsureCommit(ctx, url, baseRef, seedBaseSHA, currentBaseSHA, repo)
		}
	}
	uiVerifier := d.UIVerifier
	r.reproducer = d.UIReproducer
	needVerifier := uiVerifier == nil && t.VerificationPlan != nil
	needReproducer := r.reproducer == nil && t.Kind == task.KindRepro
	if (needVerifier || needReproducer) && cfg.UIVerify != nil && cfg.UIVerify.Enabled() {
		rv := newRunnerUIVerifier(t, cfg, p, d)
		r.uiVerifier = rv
		if needVerifier {
			uiVerifier = rv
		}
		if needReproducer {
			r.reproducer = rv
		}
		r.uiCloser = rv.Close
	}
	reviewer := d.Reviewer
	if reviewer == nil && cfg.EffectiveReviewProvider() == repoconfig.ReviewProviderAgy && d.ReviewAgent != nil {
		reviewer = &validator.AgyReviewer{
			Agent:       d.ReviewAgent,
			Repo:        repo,
			Task:        t,
			Config:      cfg,
			Fence:       d.Fence,
			MaxTokens:   r.remainingReviewTokens,
			MaxDuration: r.remainingReviewDuration,
			OnUsage:     r.recordReviewUsage,
		}
	}
	r.val = &validator.Validator{
		Task:                 t,
		Config:               cfg,
		Repo:                 repo,
		Checkout:             p.Checkout,
		StartedAt:            started,
		Baseline:             r.base,
		Reviewer:             reviewer,
		UIVerifier:           uiVerifier,
		Exec:                 r.ws.Exec,
		StageLocalLog:        r.ws.StageLocalLog,
		StageReviewDiff:      r.ws.StageReviewDiff,
		StageReviewDeltaDiff: r.ws.StageReviewDeltaDiff,
		StageVerifyFeedback: func(res uiverify.Result) []string {
			return workspace.StageVerifyScreenshots(filepath.Join(r.p.Out, "verify"), d.VerifyStageDir, res)
		},
		ReadVerifyDiagnostics: func() string {
			return workspace.ReadVerifyDiagnostics(filepath.Join(r.p.Out, "verify"))
		},
		OpenLog:           r.ws.OpenLog,
		Now:               d.Now,
		Sleep:             r.sleep,
		Fence:             d.Fence,
		OnProgress:        r.updateProgress,
		OnReviewEvent:     r.recordReviewEvent,
		OnSeedInvalidated: func() { r.ws.Seed.PatchVerified = false },
	}
	r.turns = &turn.Runner{
		Agent:          d.Agent,
		Task:           t,
		Config:         cfg,
		Checkout:       p.Checkout,
		StateDir:       p.State,
		OutDir:         p.Out,
		StartedAt:      started,
		Now:            d.Now,
		Sleep:          r.sleep,
		Prompts:        r.prompts,
		TreeIntact:     r.treeIntact,
		Usage:          r.usage,
		TotalTokens:    func() int64 { return r.res.TotalTokens },
		BudgetTokens:   r.budgetTokens,
		OnBeginRound:   r.beginRoundProgress,
		OnProgress:     r.updateProgress,
		OnStepProgress: r.recordAgentStepProgress,
		OnTurnRecorded: r.onTurnRecorded,
		OnClearIntra:   r.clearIntraTokens,
	}
	return r
}

func (r *runner) prompts() turn.Prompts {
	var mp *gitx.MergePrep
	if r.ws.HasMergePrep {
		mp = &r.ws.MergePrep
	}
	return turn.Prompts{
		Fence:            r.d.Fence,
		ReadOnlyDirs:     r.ws.ReadOnlyDirs,
		UnsandboxedAgent: r.d.UnsandboxedAgent,
		MergePrep:        mp,
		SeedConflicts:    workspace.MergeStrings(workspace.MergeStrings(r.ws.SeedConflicts, workspace.MarkerlessPaths(r.ws.SeedMarkerless)), workspace.ConflictSeparatorPaths(r.ws.SeedSeparators)),
		DiffDir:          r.ws.DiffDir,
		ContextDir:       r.d.ContextDir,
		BaseRef:          r.t.BaseRef,
		SeedBaseSHA:      r.ws.Seed.BaseSHA,
		CurrentBaseSHA:   r.res.BaseSHA,
		PlanTargets:      r.ws.PlanTargets,
		ReproScreenshots: r.stagedReproShots,
	}
}

func (r *runner) prepareDirs(p layout.Paths) (task.Result, bool, error) {
	if r.t.Resume {
		if err := workspace.RecoverInterruptedOut(p.State, p.Out); err != nil {
			r.res.Outcome, r.res.Reason, r.res.FinishedAt = task.Failed, err.Error(), r.d.Now()
			r.res.KeptCheckpoint = true
			return r.res, true, err
		}
		seed, seedErr := workspace.LoadCheckpoint(p.Out, r.t, r.cfg)
		if seedErr != nil {
			res, err := r.finishLoadError(p, seedErr)
			return res, true, err
		}
		r.ws.Seed = seed
		r.val.SeedPatch, r.val.SeedPatchVerified = seed.Patch, seed.PatchVerified
		r.val.RestoreCheckpoint(seed.BypassedFindings)
		r.syncReviewResult()
		stageOut, err := workspace.PrepareResumeDirs(p)
		if err != nil {
			r.res.Outcome, r.res.Reason, r.res.FinishedAt = task.Failed, err.Error(), r.d.Now()
			return r.res, true, err
		}
		r.ws.FinalOut = p.Out
		r.ws.Paths.Out = stageOut
		r.p.Out = stageOut
		r.turns.OutDir = stageOut
		if r.uiVerifier != nil {
			r.uiVerifier.setOutDir(stageOut)
		}
		return task.Result{}, false, nil
	}
	if err := workspace.PrepareCleanDirs(p); err != nil {
		return r.finish(task.Failed, err.Error()), true, r.writeErr
	}
	return task.Result{}, false, nil
}

func (r *runner) execute(ctx context.Context) task.Result {
	if err := r.ws.ValidateSandbox(); err != nil {
		return r.finish(task.Failed, err.Error())
	}
	branch := r.t.BaseRef
	if r.t.PR != nil {
		branch = r.t.PR.HeadRef
	}
	r.setStage(task.StageCloning, "")
	if err := r.ws.Clone(ctx, branch); err != nil {
		return r.finish(task.Failed, "checkout: "+err.Error())
	}
	base, err := r.ws.Repo.HeadSHA(ctx)
	if err != nil {
		return r.finish(task.Failed, "read base commit: "+err.Error())
	}
	r.setBaseSHA(base)
	if r.t.PR != nil && base != r.t.PR.HeadSHA {
		return r.finish(task.Failed, fmt.Sprintf("%s is at %s, not at %s where its threads were read; read them again",
			branch, short(base), short(r.t.PR.HeadSHA)))
	}
	if (r.t.Kind == task.KindNew || r.t.Kind == task.KindRepro) && r.t.BaseSHA != "" && base != r.t.BaseSHA {
		return r.finish(task.Failed, fmt.Sprintf("%s is at %s, not at pinned %s",
			branch, short(base), short(r.t.BaseSHA)))
	}
	r.base.CaseInsensitive = validator.CheckoutCaseInsensitive(r.p.Checkout)
	escaping, err := r.ws.Repo.EscapingSymlinksFold(ctx, r.base.CaseInsensitive, r.res.BaseSHA)
	if err != nil {
		return r.finish(task.Failed, "read repository symlinks: "+err.Error())
	}
	if len(escaping) > 0 {
		return r.finish(task.NeedsHuman, "repository contains committed symlinks outside the checkout: "+validator.ScrubPaths(escaping))
	}
	symLinks, err := r.ws.Repo.TreeSymlinksFold(ctx, r.base.CaseInsensitive, r.res.BaseSHA)
	if err != nil {
		return r.finish(task.Failed, "read repository symlinks: "+err.Error())
	}
	r.base.SymlinkMappings = symLinks
	if r.t.Kind == task.KindNew && len(r.t.PlanTargets) > 0 {
		resolved, err := r.ws.ResolvePlanTargets(ctx)
		if err != nil && ctx.Err() != nil {
			return r.finish(task.Failed, "canceled: "+ctx.Err().Error())
		}
		if err == nil {
			r.ws.PlanTargets = resolved
		}
	}

	if !r.ws.IsMergeSync() {
		r.setStage(task.StageSetup, "")
		if err := r.ws.RunSetup(ctx); err != nil {
			return r.finish(task.Failed, err.Error())
		}
		if len(r.cfg.Setup) > 0 && r.t.Resume {
			tree, err := r.ws.Repo.TreeSHA(ctx)
			if err != nil {
				return r.finish(task.Failed, "hash tree after setup: "+err.Error())
			}
			r.val.MergeSetupTree = tree
		}
	}
	cleanupDiff, err := r.ws.EnsureDiffDir(r.d.DiffDir)
	if err != nil {
		return r.finish(task.Failed, "create diff directory: "+err.Error())
	}
	defer cleanupDiff()
	if r.ws.IsMergeSync() {
		prep, err := r.ws.PrepareMerge(ctx)
		if err != nil {
			return r.finish(task.Failed, "prepare merge: "+err.Error())
		}
		if len(prep.Symlinks) > 0 {
			r.base.SymlinkMappings = prep.Symlinks
		}
		if len(prep.EscapingSymlinks) > 0 {
			return r.finish(task.NeedsHuman, "repository contains committed symlinks outside the checkout: "+validator.ScrubPaths(prep.EscapingSymlinks))
		}
		if len(prep.ProtectedConflicts) > 0 {
			return r.finish(task.NeedsHuman, "merging "+r.t.BaseRef+" conflicted on protected paths: "+validator.ScrubPaths(r.base.MatchProtected(prep.ProtectedConflicts)))
		}
		r.ws.MergePrep, r.ws.HasMergePrep = prep, true
		r.ws.MergeHeadSHA, r.ws.MergeBaseSHA = r.res.BaseSHA, r.t.PR.BaseSHA
		r.syncWorkspaceState()
	}
	if err := r.base.Capture(ctx); err != nil {
		return r.finish(task.Failed, err.Error())
	}
	if r.t.Kind == task.KindRepro {
		return r.executeRepro(ctx)
	}
	if r.t.Resume {
		verifiedPatch, verifiedFiles, seedStop := r.ws.ApplySeed(ctx, branch)
		if seedStop != nil {
			return r.finish(seedStop.Outcome, seedStop.Reason)
		}
		r.syncWorkspaceState()
		if len(verifiedPatch) > 0 {
			r.val.SetLastVerifiedPatch(verifiedPatch, verifiedFiles)
		}
	}
	if initOut := r.val.RunInitialMergeSetup(ctx); initOut != nil {
		if initOut.WithPatch {
			return r.finishWithPatch(ctx, ending{outcome: initOut.TaskOutcome, reason: initOut.Reason, withPatch: true})
		}
		return r.finish(initOut.TaskOutcome, initOut.Reason)
	}

	cleanupLog, err := r.ws.EnsureLogDir(r.d.LogDir)
	if err != nil {
		return r.finish(task.Failed, "create log directory: "+err.Error())
	}
	defer cleanupLog()

	r.res.Model = r.turns.ResolveModel(ctx)
	if r.res.Model != nil {
		model := *r.res.Model
		r.updateProgress(true, func(p *task.Progress) {
			p.Model = model
		})
	}
	r.activeReason = r.initialAgentReason()
	if len(r.t.ReproScreenshots) > 0 && r.d.ReproOutDir != "" && r.d.VerifyStageDir != "" {
		r.stagedReproShots = workspace.StageReproScreenshots(r.d.ReproOutDir, r.d.VerifyStageDir, r.t.ReproScreenshots)
	}
	var prompt string
	if r.t.Kind == task.KindResolve {
		r.resolveTask, r.stagedChecks = r.ws.PrepareResolveChecks()
		r.activeAddressing = buildResolveAddressing(r.t.PR)
		prompt = r.prompts().ResolveBrief(r.resolveTask, r.cfg, r.p.Checkout, r.ws.InstructionFiles(), r.stagedChecks)
	} else {
		prompt = r.prompts().Brief(r.t, r.cfg, r.p.Checkout, r.ws.InstructionFiles())
		if r.t.Resume {
			prompt = r.prompts().ResumeBrief(prompt, r.ws.Seed.Source, r.ws.Seed.Report, r.ws.StageSeedCheckLog())
		}
	}
	conversation := ""
	nextContextReset := false
	maxTurns := r.t.Budget.MaxRounds() + 1
	for n := 1; n <= maxTurns; n++ {
		if spent, budget := r.budgetTokens(), r.t.Budget.Tokens(); n > 1 && spent >= budget {
			return r.finishWithPatch(ctx, ending{outcome: task.NeedsHuman,
				reason: fmt.Sprintf("the agent used %d tokens, and the task's budget is %d, so fix round %d didn't start", spent, budget, n-1)})
		}
		if n > 1 {
			if took, budget := r.d.Now().Sub(r.res.StartedAt), r.t.Budget.Duration(); took >= budget {
				return r.finishWithPatch(ctx, ending{outcome: task.NeedsHuman,
					reason: fmt.Sprintf("the run took %s, and the task's budget is %s, so fix round %d didn't start",
						took.Round(time.Second), budget, n-1)})
			}
		}
		round := task.Round{N: n, ContextReset: nextContextReset}
		nextContextReset = false
		r.progMu.Lock()
		r.activeRound = &round
		r.curRoundAgentSec = 0
		r.progMu.Unlock()
		next, resetNext, end := r.round(ctx, &round, prompt, &conversation)
		r.res.Rounds = append(r.res.Rounds, round)
		r.updateProgress(true, func(p *task.Progress) {
			r.completedAgentSec += max(round.AgentSeconds, 0)
			r.curRoundAgentSec = 0
			r.activeRound = nil
			p.Rounds = task.SummarizeRounds(r.res.Rounds)
		})
		if ctx.Err() != nil {
			return r.finish(task.Failed, "canceled: "+ctx.Err().Error())
		}
		if end != nil {
			if end.withPatch {
				return r.finishWithPatch(ctx, *end)
			}
			return r.finish(end.outcome, end.reason)
		}
		prompt = next
		nextContextReset = resetNext
	}
	return r.finishWithPatch(ctx, ending{outcome: task.NeedsHuman,
		reason: fmt.Sprintf("the change still failed verification after %d rounds", maxTurns)})
}

func (r *runner) round(ctx context.Context, round *task.Round, prompt string, conversation *string) (string, bool, *ending) {
	turnOut := r.turns.RunRound(ctx, round, prompt, conversation)
	if turnOut.Summary != "" {
		r.res.AgentSummary = turnOut.Summary
	}
	if turnOut.HasThreads {
		r.threads = turnOut.Threads
	}
	if turnOut.Canceled {
		return "", false, nil
	}
	if turnOut.TimeBudgetExceeded {
		return "", false, stopWithPatch(task.NeedsHuman, turnOut.TimeBudgetReason)
	}
	if turnOut.TokenBudgetExceeded {
		return "", false, stopWithPatch(task.NeedsHuman, turnOut.TokenBudgetReason)
	}
	if turnOut.FailReason != "" {
		return "", false, r.failCheckpoint(ctx, turnOut.FailReason)
	}

	valOut := r.val.VerifyRound(ctx, round, validator.RoundInput{
		Report: turnOut.Run.Report,
		Denied: turnOut.Run.Denied,
	})
	r.syncReviewResult()
	r.res.CleanMerge = valOut.CleanMerge
	r.res.ReviewSkippedReason = valOut.ReviewSkippedReason
	if valOut.Canceled {
		return "", false, nil
	}
	if valOut.Kind == validator.KindRetry {
		r.activeReason = valOut.AgentReason
		r.activeAddressing = slices.Clone(valOut.FixItems)
		r.roundHistory = append(r.roundHistory, turn.RoundNote{
			N:       round.N,
			Verdict: round.Verdict,
			Summary: turnOut.Summary,
		})
		if r.shouldResetContext(round, turnOut.Run.Report.Outcome) {
			*conversation = ""
			return r.turns.FollowUp(r.fixResetPrompt(round, valOut.Feedback)), true, nil
		}
		return r.turns.FollowUp(valOut.Feedback), false, nil
	}
	r.activeAddressing = nil
	if valOut.FailWithPatch {
		return "", false, r.failWithVerifiedPatch(ctx, valOut.Reason, valOut.Patch, valOut.Files)
	}
	if valOut.FailCheckpoint {
		return "", false, r.failCheckpoint(ctx, valOut.Reason)
	}
	return "", false, &ending{
		outcome:   valOut.TaskOutcome,
		reason:    valOut.Reason,
		withPatch: valOut.WithPatch,
		patch:     valOut.Patch,
		files:     valOut.Files,
	}
}

func (r *runner) shouldResetContext(round *task.Round, outcome string) bool {
	threshold := r.t.Budget.ResetContext()
	if threshold <= 0 || round.ContextTokens < threshold {
		return false
	}
	return outcome == "done" || outcome == "blocked"
}

func (r *runner) fixResetPrompt(round *task.Round, feedback string) string {
	p := r.prompts()
	p.PlanTargets = nil
	conflictsCleared := round.Verdict != "unresolved merge conflicts" && round.Verdict != "unresolved conflict markers"
	if conflictsCleared {
		p.MergePrep = nil
		p.SeedConflicts = nil
	}
	var baseBrief string
	if r.t.Kind == task.KindResolve {
		baseBrief = p.ResolveBrief(r.resolveTask, r.cfg, r.p.Checkout, r.ws.InstructionFiles(), r.stagedChecks)
	} else {
		baseBrief = p.Brief(r.t, r.cfg, r.p.Checkout, r.ws.InstructionFiles())
	}
	totalFiles := len(round.FilesChanged)
	shown := round.FilesChanged
	if len(shown) > turn.MaxResetFiles {
		shown = shown[:turn.MaxResetFiles]
	}
	scrubbedFiles := make([]string, len(shown))
	for i, fp := range shown {
		scrubbedFiles[i] = validator.ScrubPaths([]string{fp})
	}
	var priorThreads []agy.ThreadReport
	if r.t.Kind == task.KindResolve && len(r.threads) > 0 {
		priorThreads = r.threads
	}
	return p.FixResetBrief(turn.FixResetInput{
		BaseBrief:    baseBrief,
		History:      r.roundHistory,
		FilesChanged: scrubbedFiles,
		TotalFiles:   totalFiles,
		PriorThreads: priorThreads,
		Feedback:     feedback,
	})
}

func (r *runner) setBaseSHA(base string) {
	r.res.BaseSHA = base
	r.ws.BaseSHA = base
	r.base.BaseSHA = base
	r.val.BaseSHA = base
}

func (r *runner) syncWorkspaceState() {
	r.val.HasMergePrep = r.ws.HasMergePrep
	r.val.MergePrep = r.ws.MergePrep
	r.val.MergeHeadSHA = r.ws.MergeHeadSHA
	r.val.MergeBaseSHA = r.ws.MergeBaseSHA
	r.val.SeedConflicts = r.ws.SeedConflicts
	r.val.SeedMarkerless = r.ws.SeedMarkerless
	r.val.SeedSeparators = r.ws.SeedSeparators
	r.val.SeedPatchVerified = r.ws.Seed.PatchVerified
	if r.ws.HasMergePrep {
		r.base.MergePrep = r.ws.MergePrep
	}
}

func (r *runner) syncReviewResult() {
	r.res.ReviewsUsed = r.val.ReviewsUsed()
	r.res.BypassedFindings = r.val.BypassedFindings()
	r.res.FixedFindings = r.val.FixedFindings()
	r.res.DeclinedFindings = r.val.DeclinedFindings()
	r.res.UIVerification = r.val.LastUIVerification()
	r.res.VerifySeconds = r.val.VerifySeconds()
	vu := r.val.VerifyUsage().Clamp()
	r.res.VerifyUsage = vu
	verifyTokens := vu.Input + vu.Output
	if delta := verifyTokens - r.verifyTokensAdded; delta > 0 {
		r.res.TotalTokens += delta
		r.verifyTokensAdded = verifyTokens
	}
}

func (r *runner) treeIntact(ctx context.Context) bool {
	head, err := r.ws.Repo.HeadSHA(ctx)
	if err != nil || head != r.res.BaseSHA {
		return false
	}
	_, hits, err := r.base.Inspect(ctx)
	return err == nil && len(hits) == 0
}

func (r *runner) sleep(ctx context.Context, d time.Duration) error {
	if r.d.Sleep != nil {
		return r.d.Sleep(ctx, d)
	}
	tm := time.NewTimer(d)
	defer tm.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-tm.C:
		return nil
	}
}

func (r *runner) recordReviewUsage(u agy.Usage) {
	clamped := turn.ClampUsage(u)
	cu := turn.TaskUsageFromAgy(clamped)
	if cu == (task.Usage{}) {
		if clamped.TotalTokens <= 0 {
			return
		}
		r.progMu.Lock()
		r.res.TotalTokens += clamped.TotalTokens
		r.totalOnlyTokens += clamped.TotalTokens
		r.progMu.Unlock()
		return
	}
	r.progMu.Lock()
	r.res.ReviewUsage = turn.AddTaskUsage(r.res.ReviewUsage, cu)
	r.res.TotalTokens += cu.Input + cu.Output
	r.progMu.Unlock()
}

func (r *runner) remainingReviewTokens() int64 {
	return r.t.Budget.Tokens() - r.budgetTokens()
}

func (r *runner) remainingReviewDuration() time.Duration {
	return r.t.Budget.Duration() - r.d.Now().Sub(r.res.StartedAt)
}

func (r *runner) budgetTokens() int64 {
	r.progMu.Lock()
	extra := turn.AddTaskUsage(r.res.VerifyUsage, turn.AddTaskUsage(r.res.ReproUsage, r.res.ReviewUsage))
	combined := turn.AddTaskUsage(r.runUsage, extra)
	totalOnly := r.totalOnlyTokens
	r.progMu.Unlock()
	return combined.BudgetTokens() + totalOnly
}

func short(sha string) string {
	if len(sha) > 8 {
		return sha[:8]
	}
	return sha
}
