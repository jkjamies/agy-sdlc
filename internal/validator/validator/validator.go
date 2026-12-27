// Package validator runs post-turn verification on a worker checkout in
// explicit order: protected and review-held Baseline snapshots and integrity
// checks, unresolved merge conflict verification, post-merge setup refresh,
// repository checks, post-check protected/conflict/symlink/credential guards,
// and risk-tiered single-pass CodeRabbit CLI review triage. It trusts nothing
// in the working tree or the agent's report.
package validator

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/agy"
	"github.com/jkjamies/agy-sdlc/internal/platform/coderabbit"
	"github.com/jkjamies/agy-sdlc/internal/platform/gitx"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
)

// Reviewer reviews the working tree against opts. opts.BaseSHA sets the base
// commit and opts.Env passes environment overrides such as GIT_DIR.
type Reviewer interface {
	ReviewWith(ctx context.Context, dir string, opts coderabbit.ReviewOpts) (coderabbit.Result, error)
}

// Kind classifies the outcome of post-turn verification for one round.
type Kind string

// Verification outcomes returned by Validator.VerifyRound.
const (
	KindPass       Kind = "pass"
	KindRetry      Kind = "retry"
	KindNeedsHuman Kind = "needs_human"
	KindFailed     Kind = "failed"
)

// Outcome is the typed result of validating one agent round.
type Outcome struct {
	Kind                Kind
	TaskOutcome         task.Outcome
	Reason              string
	ReviewSkippedReason string
	Feedback            string
	AgentReason         string
	FixItems            []task.ProgressItem
	WithPatch           bool
	FailCheckpoint      bool
	FailWithPatch       bool
	Patch               []byte
	Files               []string
	CleanMerge          bool
	Canceled            bool
}

// RoundInput carries the untrusted agent report and denied-tool list from the
// turn just completed.
type RoundInput struct {
	Report agy.Report
	Denied []string
}

const (
	defaultCheckTimeout = 10 * time.Minute
	maxReviewWaits      = 3
	reviewWaitMargin    = 10 * time.Second
)

var transientReviewBackoff = []time.Duration{
	15 * time.Second,
	45 * time.Second,
	90 * time.Second,
}

// Validator runs post-turn verification gates and maintains review-loop state
// across rounds of one task.
type Validator struct {
	Task              task.Task
	Config            repoconfig.Config
	Repo              gitx.Repo
	Checkout          string
	BaseSHA           string
	StartedAt         time.Time
	Baseline          *Baseline
	Reviewer          Reviewer
	UIVerifier        UIVerifier
	HasMergePrep      bool
	MergePrep         gitx.MergePrep
	MergeHeadSHA      string
	MergeBaseSHA      string
	MergeSetupTree    string
	SeedConflicts     []string
	SeedMarkerless    map[string]gitx.MarkerlessConflict
	SeedSeparators    map[string][]gitx.ConflictSeparator
	SeedPatch         []byte
	SeedPatchVerified bool

	OnSeedInvalidated     func()
	Exec                  func(ctx context.Context, argv []string, timeout time.Duration, logName string) error
	StageLocalLog         func(logName string) (tail, stagedPath string)
	StageReviewDiff       func(ctx context.Context, baseSHA, treeSHA string) (gitx.ReviewDiff, error)
	StageReviewDeltaDiff  func(ctx context.Context, fromSHA, toSHA string) (gitx.ReviewDiff, error)
	StageVerifyFeedback   func(res uiverify.Result) []string
	ReadVerifyDiagnostics func() string
	OpenLog               func(name string) (*os.File, error)
	Now                   func() time.Time
	Sleep                 func(ctx context.Context, d time.Duration) error
	Fence                 func(label string) string
	OnProgress            func(force bool, fn func(*task.Progress))
	OnReviewEvent         func(ev coderabbit.Event)

	checkFixes          int
	verifyFixes         int
	reviewsUsed         int
	checkSeconds        float64
	verifySeconds       float64
	reviewSeconds       float64
	verifyUsage         task.Usage
	lastUIVerify        *uiverify.Result
	reachabilityNotes   []string
	verifiedPatch       []byte
	verifiedFiles       []string
	reviewedPatch       []byte
	reviewedTreeSHA     string
	reviewedFindings    []NumberedFinding
	postFixAudited      bool
	lastVerifiedPatch   []byte
	lastVerifiedFiles   []string
	pendingFindings     []NumberedFinding
	actionableFindings  map[string]bool
	fixedFindings       map[string]bool
	declinedFindings    map[string]string
	bypassedFindings    map[string]task.BypassedFinding
	bypassedOrder       []string
	findingSeverities   map[string]string
	postFixChecksPassed bool
	unreviewedReason    string
}

// CheckFixes returns the count of consecutive pre-review check/conflict/
// symlink/credential fix rounds in the current cycle.
func (v *Validator) CheckFixes() int { return v.checkFixes }

// ReviewsUsed returns how many CodeRabbit CLI reviews have been spent so far.
func (v *Validator) ReviewsUsed() int { return v.reviewsUsed }

// CheckSeconds returns the cumulative seconds spent running repository setup
// and check commands so far.
func (v *Validator) CheckSeconds() float64 { return v.checkSeconds }

// VerifySeconds returns the cumulative seconds spent running UI verification.
func (v *Validator) VerifySeconds() float64 { return v.verifySeconds }

// VerifyUsage returns the cumulative token usage spent by UI verification turns.
func (v *Validator) VerifyUsage() task.Usage { return v.verifyUsage }

// LastUIVerification returns the most recent validated UI verification result.
func (v *Validator) LastUIVerification() *uiverify.Result { return v.lastUIVerify }

// ReviewSeconds returns the cumulative seconds spent running CodeRabbit CLI
// reviews so far.
func (v *Validator) ReviewSeconds() float64 { return v.reviewSeconds }

// LastVerifiedPatch returns the most recent patch and changed-file list that
// passed every repository check and local safety gate in this run.
func (v *Validator) LastVerifiedPatch() ([]byte, []string) {
	return v.lastVerifiedPatch, v.lastVerifiedFiles
}

// SetLastVerifiedPatch records a check-verified patch (for instance when
// resuming from a clean, previously verified checkpoint).
func (v *Validator) SetLastVerifiedPatch(patch []byte, files []string) {
	v.lastVerifiedPatch, v.lastVerifiedFiles = patch, files
}

// FixedFindings returns the sorted sha256 fingerprint IDs of CodeRabbit CLI
// findings explicitly marked fixed once post-review checks have passed.
func (v *Validator) FixedFindings() []string {
	if !v.postFixChecksPassed || len(v.fixedFindings) == 0 {
		return nil
	}
	ids := make([]string, 0, len(v.fixedFindings))
	for fp := range v.fixedFindings {
		ids = append(ids, bypassFingerprintID(fp))
	}
	slices.Sort(ids)
	return ids
}

// DeclinedFindings returns the sorted sha256 fingerprint IDs of CodeRabbit CLI
// findings explicitly declined as invalid by the agent.
func (v *Validator) DeclinedFindings() []string {
	if len(v.declinedFindings) == 0 {
		return nil
	}
	ids := make([]string, 0, len(v.declinedFindings))
	for fp := range v.declinedFindings {
		ids = append(ids, bypassFingerprintID(fp))
	}
	slices.Sort(ids)
	return ids
}

// BypassedFindings returns bypassed findings in first-bypassed order.
func (v *Validator) BypassedFindings() []task.BypassedFinding {
	return v.collectBypassed()
}

// HasBypassedBlocking reports whether any bypassed finding is blocking.
func (v *Validator) HasBypassedBlocking() bool {
	return v.hasBypassedBlocking()
}

// ReviewStats summarizes local CodeRabbit CLI review counts and finding
// dispositions across the run, or nil if no review ran and no findings were
// observed.
func (v *Validator) ReviewStats() *task.ReviewStats {
	return v.buildReviewStats()
}

func (v *Validator) isMergeSync() bool {
	return v.Task.PR != nil && v.Task.PR.BaseSHA != ""
}

func (v *Validator) feedback() Feedback {
	return Feedback{Fence: v.Fence}
}

func (v *Validator) now() time.Time {
	if v.Now != nil {
		return v.Now()
	}
	return time.Now()
}

func (v *Validator) sleep(ctx context.Context, d time.Duration) error {
	if v.Sleep != nil {
		return v.Sleep(ctx, d)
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

func (v *Validator) updateProgress(force bool, fn func(*task.Progress)) {
	if v.OnProgress != nil {
		v.OnProgress(force, fn)
	}
}

func (v *Validator) stageLocalLog(logName string) (string, string) {
	if v.StageLocalLog != nil {
		return v.StageLocalLog(logName)
	}
	return "(log unavailable)", ""
}

// RunInitialMergeSetup refreshes repo dependencies when a 3-way merge cleanly
// materialized upstream BaseRef changes without conflict markers and changed
// a manifest, lockfile, or setup script (or when no setup has succeeded yet).
// If a setup command fails before Round 1, MergeSetupTree stays empty so
// Round 1 can harmonize and refreshMergeSetup runs before repository checks.
func (v *Validator) RunInitialMergeSetup(ctx context.Context) *Outcome {
	if !v.HasMergePrep || len(v.Config.Setup) == 0 || len(v.MergePrep.Conflicts) > 0 {
		return nil
	}
	curTree, err := v.Repo.TreeSHA(ctx)
	if err != nil {
		return &Outcome{Kind: KindFailed, TaskOutcome: task.Failed, Reason: "hash tree before initial merge setup: " + err.Error()}
	}
	need, err := v.needsMergeSetupRefresh(ctx, curTree)
	if err != nil {
		return &Outcome{Kind: KindFailed, TaskOutcome: task.Failed, Reason: "diff tree before initial merge setup: " + err.Error()}
	}
	if !need {
		return nil
	}
	v.MergeSetupTree = ""
	v.updateProgress(true, func(p *task.Progress) {
		p.Stage = task.StageSetup
	})
	allOK := true
	for i, argv := range v.Config.Setup {
		if err := v.Exec(ctx, argv, defaultCheckTimeout, fmt.Sprintf("setup-merge-%d.log", i+1)); err != nil {
			allOK = false
			break
		}
	}
	if ctx.Err() != nil {
		return &Outcome{Kind: KindFailed, TaskOutcome: task.Failed, Reason: "canceled: " + ctx.Err().Error(), Canceled: true}
	}
	_, hits, err := v.Baseline.Inspect(ctx)
	if err != nil {
		return &Outcome{Kind: KindFailed, TaskOutcome: task.Failed, Reason: "read changes after merge setup: " + err.Error()}
	}
	if len(hits) > 0 {
		return &Outcome{Kind: KindNeedsHuman, TaskOutcome: task.NeedsHuman, Reason: "running setup after merge changed protected paths: " + ScrubPaths(hits), WithPatch: true}
	}
	if !allOK {
		return nil
	}
	tree, err := v.Repo.TreeSHA(ctx)
	if err != nil {
		return &Outcome{Kind: KindFailed, TaskOutcome: task.Failed, Reason: "hash tree after merge setup: " + err.Error()}
	}
	v.MergeSetupTree = tree
	return nil
}

// VerifyRound runs post-turn verification in explicit order: HEAD and
// protected-path integrity, blocked outcome check, unresolved merge conflicts,
// same-tree review finding triage, empty-diff check, post-merge setup refresh,
// cfg.Checks, post-check protected/conflict/symlink/credential gates, clean
// 3-way merge shortcut, and CodeRabbit CLI review triage.
func (v *Validator) VerifyRound(ctx context.Context, round *task.Round, in RoundInput) Outcome {
	head, err := v.Repo.HeadSHA(ctx)
	if err != nil {
		round.Verdict = "could not read HEAD"
		return Outcome{Kind: KindFailed, TaskOutcome: task.Failed, Reason: "read HEAD: " + err.Error()}
	}
	if head != v.BaseSHA {
		round.Verdict = "agent moved HEAD"
		return Outcome{Kind: KindNeedsHuman, TaskOutcome: task.NeedsHuman, WithPatch: true, Reason: "the agent moved HEAD from " + shortSHA(v.BaseSHA) + " to " + shortSHA(head) + "; it must not commit or switch branches"}
	}
	changed, hits, err := v.Baseline.Inspect(ctx)
	if err != nil {
		round.Verdict = "could not read the working tree"
		return Outcome{Kind: KindFailed, TaskOutcome: task.Failed, Reason: "read changes: " + err.Error()}
	}
	round.FilesChanged = changed
	if len(hits) > 0 {
		round.Verdict = "changed protected paths"
		return Outcome{Kind: KindNeedsHuman, TaskOutcome: task.NeedsHuman, WithPatch: true, Reason: "the agent changed protected paths: " + ScrubPaths(hits)}
	}
	if notes := sanitizeReachabilityNotes(in.Report.ReachabilityNotes); len(notes) > 0 {
		v.reachabilityNotes = notes
	}
	if in.Report.Outcome == "blocked" {
		round.Verdict = "agent reported the ticket blocked"
		return Outcome{Kind: KindNeedsHuman, TaskOutcome: task.NeedsHuman, WithPatch: true, Reason: "the agent reported the ticket blocked: " + strings.Join(in.Report.OpenQuestions, "; ")}
	}
	if v.HasMergePrep || len(v.SeedConflicts) > 0 || len(v.SeedMarkerless) > 0 || len(v.SeedSeparators) > 0 {
		markers, markerless, merr := v.UnresolvedConflicts(ctx, changed)
		if merr != nil {
			round.Verdict = "could not check conflict markers"
			return Outcome{Kind: KindFailed, TaskOutcome: task.Failed, FailCheckpoint: true, Reason: "check merge conflicts: " + merr.Error()}
		}
		if unresolved := mergeStrings(markers, markerless); len(unresolved) > 0 {
			round.Verdict = "unresolved merge conflicts"
			reason := "the merge still has unresolved conflicts: " + strings.Join(unresolved, ", ")
			if len(markers) > 0 && len(markerless) == 0 {
				round.Verdict = "unresolved conflict markers"
				reason = "the merge still has unresolved conflict markers: " + strings.Join(markers, ", ")
			}
			maxCheckFixes := v.Task.Budget.CheckFixes()
			if v.checkFixes >= maxCheckFixes {
				return Outcome{Kind: KindNeedsHuman, TaskOutcome: task.NeedsHuman, WithPatch: true, Reason: reason}
			}
			v.checkFixes++
			return Outcome{
				Kind:        KindRetry,
				Feedback:    v.feedback().UnresolvedConflict(markers, markerless),
				AgentReason: "resolving merge conflicts",
			}
		}
	}
	if len(v.pendingFindings) > 0 {
		v.applyFindingVerdicts(in.Report.Findings)
		curPatch, _, perr := v.Repo.Patch(ctx, v.BaseSHA)
		if perr != nil {
			round.Verdict = "could not package the change"
			return Outcome{Kind: KindFailed, TaskOutcome: task.Failed, FailCheckpoint: true, Reason: "package the change: " + perr.Error()}
		}
		sameTree := v.verifiedPatch != nil && bytes.Equal(curPatch, v.verifiedPatch)
		pending := v.pendingFindings
		verifiedPatch, verifiedFiles := v.verifiedPatch, v.verifiedFiles
		v.pendingFindings, v.verifiedPatch, v.verifiedFiles = nil, nil, nil
		if sameTree {
			v.fixedFindings = nil
			if v.pendingSettled(pending) {
				var out Outcome
				if v.Config.EffectiveReviewProvider() == repoconfig.ReviewProviderAgy && !v.postFixAudited && v.hasDeclinedPending(pending) {
					v.postFixAudited = true
					out = v.runPostFixAudit(ctx, round, verifiedPatch, verifiedFiles, v.reviewedTreeSHA)
				} else {
					out = v.finishVerified(ctx, round, verifiedPatch, verifiedFiles, true)
				}
				if out.Kind != KindPass {
					return out
				}
				if uiOut := v.runUIVerifyGate(ctx, round, verifiedPatch, verifiedFiles); uiOut != nil {
					return *uiOut
				}
				return out
			}
			if len(in.Denied) > 0 {
				round.Verdict = "no change"
				return Outcome{
					Kind:          KindFailed,
					TaskOutcome:   task.Failed,
					FailWithPatch: true,
					Reason:        "agy denied " + strings.Join(in.Denied, ", ") + " and nothing changed",
					Patch:         verifiedPatch,
					Files:         verifiedFiles,
				}
			}
			round.Verdict = "findings left unaddressed"
			return Outcome{Kind: KindNeedsHuman, TaskOutcome: task.NeedsHuman, WithPatch: true, Reason: "the agent left " + v.reviewProviderLabel() + " findings unaddressed without changing the working tree"}
		}
		v.escalateUnansweredFindings(pending)
	}
	if len(changed) == 0 && !v.isMergeSync() {
		round.Verdict = "no change"
		if len(in.Denied) > 0 {
			return Outcome{Kind: KindFailed, TaskOutcome: task.Failed, FailCheckpoint: true, Reason: "agy denied " + strings.Join(in.Denied, ", ") + " and nothing changed"}
		}
		if v.Task.Kind == task.KindResolve {
			round.Verdict = "threads answered without a change"
			return Outcome{Kind: KindPass, TaskOutcome: task.ReadyForPR, Reason: "the agent answered every thread without changing anything"}
		}
		return Outcome{Kind: KindNeedsHuman, TaskOutcome: task.NeedsHuman, Reason: "the agent finished without changing anything"}
	}
	if len(changed) == 0 && len(in.Denied) > 0 {
		round.Verdict = "no change"
		return Outcome{Kind: KindFailed, TaskOutcome: task.Failed, FailCheckpoint: true, Reason: "agy denied " + strings.Join(in.Denied, ", ") + " and nothing changed"}
	}

	if out := v.refreshMergeSetup(ctx, round); out != nil {
		return *out
	}
	if ctx.Err() != nil {
		return Outcome{Kind: KindFailed, TaskOutcome: task.Failed, Canceled: true}
	}
	var preCheckTreeSHA string
	if v.isMergeSync() && len(v.MergePrep.Conflicts) == 0 && v.MergePrep.CleanTreeSHA != "" {
		preTree, terr := v.Repo.TreeSHA(ctx)
		if terr != nil {
			round.Verdict = "could not hash merged tree"
			return Outcome{Kind: KindFailed, TaskOutcome: task.Failed, FailCheckpoint: true, Reason: "hash tree before checks: " + terr.Error()}
		}
		preCheckTreeSHA = preTree
	}
	var preCheckPatch []byte
	var prePatchErr error
	if v.lastVerifiedPatch != nil || v.SeedPatchVerified {
		preCheckPatch, _, prePatchErr = v.Repo.Patch(ctx, v.BaseSHA)
	}
	failed, tail, stagedPath := v.checks(ctx, round)
	if ctx.Err() != nil {
		return Outcome{Kind: KindFailed, TaskOutcome: task.Failed, Canceled: true}
	}
	if failed != nil && (v.lastVerifiedPatch != nil || v.SeedPatchVerified) {
		sameVerified := v.lastVerifiedPatch != nil && bytes.Equal(preCheckPatch, v.lastVerifiedPatch)
		sameSeed := len(v.SeedPatch) > 0 && bytes.Equal(preCheckPatch, v.SeedPatch)
		if prePatchErr != nil || sameVerified {
			v.lastVerifiedPatch, v.lastVerifiedFiles = nil, nil
		}
		if prePatchErr != nil || sameSeed {
			v.SeedPatchVerified = false
			if v.OnSeedInvalidated != nil {
				v.OnSeedInvalidated()
			}
		}
	}
	head, err = v.Repo.HeadSHA(ctx)
	if err != nil {
		round.Verdict = "could not read HEAD"
		return Outcome{Kind: KindFailed, TaskOutcome: task.Failed, Reason: "read HEAD after checks: " + err.Error()}
	}
	if head != v.BaseSHA {
		round.Verdict = "checks moved HEAD"
		return Outcome{Kind: KindNeedsHuman, TaskOutcome: task.NeedsHuman, WithPatch: true, Reason: "running the checks moved HEAD from " + shortSHA(v.BaseSHA) + " to " + shortSHA(head)}
	}
	changed, hits, err = v.Baseline.Inspect(ctx)
	if err != nil {
		round.Verdict = "could not read the working tree"
		return Outcome{Kind: KindFailed, TaskOutcome: task.Failed, Reason: "read changes after checks: " + err.Error()}
	}
	round.FilesChanged = changed
	if len(hits) > 0 {
		round.Verdict = "checks changed protected paths"
		return Outcome{Kind: KindNeedsHuman, TaskOutcome: task.NeedsHuman, WithPatch: true, Reason: "running the checks changed protected paths: " + ScrubPaths(hits)}
	}
	if v.HasMergePrep || len(v.SeedConflicts) > 0 || len(v.SeedMarkerless) > 0 || len(v.SeedSeparators) > 0 {
		markers, markerless, merr := v.UnresolvedConflicts(ctx, changed)
		if merr != nil {
			round.Verdict = "could not check conflict markers"
			return Outcome{Kind: KindFailed, TaskOutcome: task.Failed, FailCheckpoint: true, Reason: "check merge conflicts after checks: " + merr.Error()}
		}
		if unresolved := mergeStrings(markers, markerless); len(unresolved) > 0 {
			if len(markers) > 0 && len(markerless) == 0 {
				round.Verdict = "checks left conflict markers"
				return Outcome{Kind: KindNeedsHuman, TaskOutcome: task.NeedsHuman, WithPatch: true, Reason: "running the checks left unresolved conflict markers: " + strings.Join(markers, ", ")}
			}
			round.Verdict = "checks left unresolved conflicts"
			return Outcome{Kind: KindNeedsHuman, TaskOutcome: task.NeedsHuman, WithPatch: true, Reason: "running the checks left unresolved merge conflicts: " + strings.Join(unresolved, ", ")}
		}
	}
	if failed != nil {
		round.Verdict = fmt.Sprintf("check %s failed", failed.Name)
		maxCheckFixes := v.Task.Budget.CheckFixes()
		if v.checkFixes >= maxCheckFixes {
			return Outcome{Kind: KindNeedsHuman, TaskOutcome: task.NeedsHuman, WithPatch: true, Reason: fmt.Sprintf("the change still failed check %s after %d check-fix rounds", failed.Name, maxCheckFixes)}
		}
		v.checkFixes++
		return Outcome{
			Kind:        KindRetry,
			Feedback:    v.feedback().Check(*failed, tail, stagedPath),
			AgentReason: fmt.Sprintf("fixing check %q", failed.Name),
		}
	}

	var mergeBase string
	if v.isMergeSync() {
		mergeBase = v.Task.PR.BaseSHA
	}
	links, err := v.Baseline.DisallowedSymlinks(ctx, changed, mergeBase)
	if err != nil {
		round.Verdict = "could not check symlinks"
		return Outcome{Kind: KindFailed, TaskOutcome: task.Failed, FailCheckpoint: true, Reason: "check symlinks: " + err.Error()}
	}
	if len(links) > 0 {
		round.Verdict = "symlinks in the change"
		if v.checkFixes >= v.Task.Budget.CheckFixes() {
			return Outcome{Kind: KindNeedsHuman, TaskOutcome: task.NeedsHuman, WithPatch: true, Reason: "the change adds symlinks, which the worker refuses because they can point outside the repository: " + strings.Join(links, ", ")}
		}
		v.checkFixes++
		return Outcome{
			Kind:        KindRetry,
			Feedback:    v.feedback().Symlink(links),
			AgentReason: "removing added symlinks",
		}
	}
	found, err := v.Baseline.Secrets(ctx, changed, mergeBase)
	if err != nil {
		round.Verdict = "could not scan the change"
		return Outcome{Kind: KindFailed, TaskOutcome: task.Failed, FailCheckpoint: true, Reason: "scan for credentials: " + err.Error()}
	}
	if len(found) > 0 {
		round.Verdict = "credential in the change"
		if v.checkFixes >= v.Task.Budget.CheckFixes() {
			return Outcome{Kind: KindNeedsHuman, TaskOutcome: task.NeedsHuman, Reason: "the change adds what looks like a credential, so it goes no further than this machine: " + strings.Join(found, "; ")}
		}
		v.checkFixes++
		return Outcome{
			Kind:        KindRetry,
			Feedback:    v.feedback().Secret(found),
			AgentReason: "removing credential findings",
		}
	}

	if v.isMergeSync() && len(v.MergePrep.Conflicts) == 0 && v.MergePrep.CleanTreeSHA != "" && !v.hasBypassedBlocking() {
		patch, files, treeSHA, perr := v.Repo.PatchWithTree(ctx, v.BaseSHA)
		if perr != nil {
			round.Verdict = "could not package the change"
			return Outcome{Kind: KindFailed, TaskOutcome: task.Failed, FailCheckpoint: true, Reason: "package the change: " + perr.Error()}
		}
		if treeSHA == preCheckTreeSHA && treeSHA == v.MergePrep.CleanTreeSHA {
			if patch == nil {
				patch = []byte{}
			}
			if len(patch) > 0 {
				v.lastVerifiedPatch, v.lastVerifiedFiles = patch, files
			}
			round.Verdict = "clean 3-way merge"
			return Outcome{
				Kind:        KindPass,
				TaskOutcome: task.ReadyForPR,
				Reason:      "every check passed on the clean 3-way merge with " + v.Task.BaseRef,
				WithPatch:   true,
				Patch:       patch,
				Files:       files,
				CleanMerge:  true,
			}
		}
	}

	patch, files, treeSHA, err := v.Repo.PatchWithTree(ctx, v.BaseSHA)
	if err != nil {
		round.Verdict = "could not package the change"
		return Outcome{Kind: KindFailed, TaskOutcome: task.Failed, FailCheckpoint: true, Reason: "package the change: " + err.Error()}
	}
	if patch == nil {
		patch = []byte{}
	}
	if len(patch) > 0 {
		v.lastVerifiedPatch, v.lastVerifiedFiles = patch, files
	}

	reviewOut := v.verifyReviewStep(ctx, round, patch, files, treeSHA)
	if reviewOut.Kind != KindPass {
		return reviewOut
	}
	if uiOut := v.runUIVerifyGate(ctx, round, patch, files); uiOut != nil {
		return *uiOut
	}
	return reviewOut
}

func (v *Validator) verifyReviewStep(ctx context.Context, round *task.Round, patch []byte, files []string, treeSHA string) Outcome {
	provider := v.Config.EffectiveReviewProvider()
	if provider == repoconfig.ReviewProviderOff {
		if v.Config.CodeRabbitOff {
			round.Verdict = "passed its checks, with CodeRabbit off"
			return unreviewed("every check passed; the repo config turns the CodeRabbit review off", patch, files)
		}
		round.Verdict = "passed its checks, with code review off"
		return unreviewed("every check passed; the repo config turns automated code review off", patch, files)
	}
	heldBeforeReview, herr := v.Baseline.HeldFiles(ctx, files)
	if herr != nil {
		round.Verdict = "could not inspect review-held paths"
		return Outcome{Kind: KindFailed, TaskOutcome: task.Failed, FailCheckpoint: true, Reason: "inspect review-held paths in patch: " + herr.Error()}
	}
	if v.Task.NoPR && len(heldBeforeReview) > 0 {
		round.Verdict = "review-held paths need a pull request"
		return Outcome{
			Kind:        KindNeedsHuman,
			TaskOutcome: task.NeedsHuman,
			Reason:      "every check passed, but review-held paths require a pull request: " + ScrubPaths(heldBeforeReview),
			WithPatch:   true,
			Patch:       patch,
			Files:       files,
		}
	}
	alwaysHeldSource := files
	if v.isMergeSync() {
		alwaysHeldSource = heldBeforeReview
	}
	if repoconfig.IsAlwaysHeld(heldBeforeReview) || repoconfig.IsAlwaysHeld(v.Baseline.AllHeldAliases(alwaysHeldSource)) {
		if v.Task.NoPR {
			round.Verdict = "review-held paths need a pull request"
			return Outcome{
				Kind:        KindNeedsHuman,
				TaskOutcome: task.NeedsHuman,
				Reason:      "every check passed, but review-held paths require a pull request: " + ScrubPaths(v.Baseline.AllHeldAliases(alwaysHeldSource)),
				WithPatch:   true,
				Patch:       patch,
				Files:       files,
			}
		}
		if provider == repoconfig.ReviewProviderCodeRabbit {
			round.Verdict = "modified review configuration"
			return unreviewed("the change modifies CodeRabbit's configuration, so its CLI review is not independent", patch, files)
		}
	}
	if v.Task.Kind == task.KindResolve {
		round.Verdict = "checks passed (PR fix round)"
		reason := "every check passed; local CodeRabbit CLI review skipped on PR fix round"
		if provider == repoconfig.ReviewProviderAgy {
			reason = "every check passed; local adversarial agy review skipped on PR fix round"
		}
		return Outcome{
			Kind:                KindPass,
			TaskOutcome:         task.ReadyForPR,
			Reason:              reason,
			ReviewSkippedReason: task.ReviewSkippedResolve,
			WithPatch:           true,
			Patch:               patch,
			Files:               files,
		}
	}
	if v.Task.Kind == task.KindNew && !v.Task.NoPR && v.Task.Risk == task.RiskLow {
		if v.hasBypassedBlocking() {
			out := v.finishVerified(ctx, round, patch, files, false)
			out.ReviewSkippedReason = task.ReviewSkippedLowRisk
			return out
		}
		round.Verdict = "checks passed (low risk)"
		reason := "every check passed; local CodeRabbit CLI review skipped for low-risk change"
		if provider == repoconfig.ReviewProviderAgy {
			reason = "every check passed; local adversarial agy review skipped for low-risk change"
		}
		return Outcome{
			Kind:                KindPass,
			TaskOutcome:         task.ReadyForPR,
			Reason:              reason,
			ReviewSkippedReason: task.ReviewSkippedLowRisk,
			WithPatch:           true,
			Patch:               patch,
			Files:               files,
		}
	}

	return v.runReviewGate(ctx, round, patch, files, treeSHA)
}

func (v *Validator) refreshMergeSetup(ctx context.Context, round *task.Round) *Outcome {
	if !v.HasMergePrep || len(v.Config.Setup) == 0 {
		return nil
	}
	curTree, err := v.Repo.TreeSHA(ctx)
	if err != nil {
		round.Verdict = "could not hash merged tree"
		return &Outcome{Kind: KindFailed, TaskOutcome: task.Failed, Reason: "hash tree before merge setup: " + err.Error()}
	}
	need, err := v.needsMergeSetupRefresh(ctx, curTree)
	if err != nil {
		round.Verdict = "could not diff merged tree"
		return &Outcome{Kind: KindFailed, TaskOutcome: task.Failed, Reason: "diff tree before merge setup: " + err.Error()}
	}
	if !need {
		return nil
	}
	v.MergeSetupTree = ""
	var failedCmd repoconfig.Command
	var failedLog string
	for i, argv := range v.Config.Setup {
		logName := fmt.Sprintf("round-%d-setup-%d.log", round.N, i+1)
		checkName := fmt.Sprintf("setup-%d", i+1)
		v.updateProgress(true, func(p *task.Progress) {
			p.Stage = task.StageChecks
			p.CheckIndex = i + 1
			p.CheckTotal = len(v.Config.Setup)
			p.CurrentCheck = checkName
			p.ActiveLog = layout.LogsDir + "/" + logName
			p.RoundChecks = slices.Clone(round.Checks)
		})
		started := v.now()
		setupErr := v.Exec(ctx, argv, defaultCheckTimeout, logName)
		took := max(v.now().Sub(started).Seconds(), 0)
		v.checkSeconds += took
		round.Checks = append(round.Checks, task.CheckResult{
			Name: checkName, OK: setupErr == nil, Seconds: took, Log: layout.LogsDir + "/" + logName,
		})
		v.updateProgress(true, func(p *task.Progress) {
			p.RoundChecks = slices.Clone(round.Checks)
		})
		if ctx.Err() != nil {
			return &Outcome{Kind: KindFailed, TaskOutcome: task.Failed, Canceled: true}
		}
		if setupErr != nil {
			failedCmd = argv
			failedLog = logName
			break
		}
	}
	changedAfterSetup, hits, ierr := v.Baseline.Inspect(ctx)
	if ierr != nil {
		round.Verdict = "could not read the working tree"
		return &Outcome{Kind: KindFailed, TaskOutcome: task.Failed, Reason: "read changes after merge setup: " + ierr.Error()}
	}
	round.FilesChanged = changedAfterSetup
	if len(hits) > 0 {
		round.Verdict = "setup changed protected paths"
		return &Outcome{Kind: KindNeedsHuman, TaskOutcome: task.NeedsHuman, WithPatch: true, Reason: "running setup after merge changed protected paths: " + ScrubPaths(hits)}
	}
	if failedLog != "" {
		ch := repoconfig.Check{Name: "setup", Command: failedCmd}
		round.Verdict = "setup failed after merge"
		maxCheckFixes := v.Task.Budget.CheckFixes()
		if v.checkFixes >= maxCheckFixes {
			return &Outcome{Kind: KindNeedsHuman, TaskOutcome: task.NeedsHuman, WithPatch: true, Reason: fmt.Sprintf("the change still failed setup `%s` after %d check-fix rounds", strings.Join(failedCmd, " "), maxCheckFixes)}
		}
		v.checkFixes++
		tail, stagedPath := v.stageLocalLog(failedLog)
		return &Outcome{
			Kind:        KindRetry,
			Feedback:    v.feedback().Check(ch, tail, stagedPath),
			AgentReason: "fixing setup failure",
		}
	}
	afterTree, err := v.Repo.TreeSHA(ctx)
	if err != nil {
		round.Verdict = "could not hash merged tree"
		return &Outcome{Kind: KindFailed, TaskOutcome: task.Failed, Reason: "hash tree after merge setup: " + err.Error()}
	}
	v.MergeSetupTree = afterTree
	return nil
}

func (v *Validator) checks(ctx context.Context, round *task.Round) (*repoconfig.Check, string, string) {
	for i, ch := range v.Config.Checks {
		timeout := time.Duration(ch.Timeout)
		if timeout == 0 {
			timeout = defaultCheckTimeout
		}
		logName := fmt.Sprintf("round-%d-%s.log", round.N, ch.Name)
		v.updateProgress(true, func(p *task.Progress) {
			p.Stage = task.StageChecks
			p.CheckIndex = i + 1
			p.CheckTotal = len(v.Config.Checks)
			p.CurrentCheck = ch.Name
			p.ActiveLog = layout.LogsDir + "/" + logName
			p.RoundChecks = slices.Clone(round.Checks)
		})
		started := v.now()
		err := v.Exec(ctx, ch.Command, timeout, logName)
		took := max(v.now().Sub(started).Seconds(), 0)
		v.checkSeconds += took
		round.Checks = append(round.Checks, task.CheckResult{
			Name: ch.Name, OK: err == nil, Seconds: took, Log: layout.LogsDir + "/" + logName,
		})
		v.updateProgress(true, func(p *task.Progress) {
			p.RoundChecks = slices.Clone(round.Checks)
		})
		if err != nil {
			failed := ch
			tail, stagedPath := v.stageLocalLog(logName)
			return &failed, tail, stagedPath
		}
	}
	return nil, "", ""
}

// UnresolvedConflicts reports any remaining conflict markers or markerless
// conflicts across changed paths and tracked merge/seed conflict sets.
func (v *Validator) UnresolvedConflicts(ctx context.Context, changed []string) (markers, markerless []string, err error) {
	if v.HasMergePrep {
		markers, markerless, err = v.Repo.UnresolvedConflicts(ctx, v.MergeHeadSHA, v.MergeBaseSHA, v.MergePrep, mergeStrings(changed, v.MergePrep.Conflicts))
		if err != nil {
			return nil, nil, err
		}
		if len(v.SeedSeparators) > 0 {
			seedMarkers, serr := v.Repo.ConflictMarkersWithSeparators(ctx, v.MergeHeadSHA, v.MergeBaseSHA, mergeStrings(changed, conflictSeparatorPaths(v.SeedSeparators)), v.SeedSeparators)
			if serr != nil {
				return nil, nil, serr
			}
			markers = mergeStrings(markers, seedMarkers)
			if len(markers) > 0 {
				markerless = withoutStrings(markerless, markers)
			}
		}
		return markers, markerless, nil
	}
	if len(v.SeedConflicts) > 0 || len(v.SeedSeparators) > 0 {
		paths := mergeStrings(changed, mergeStrings(v.SeedConflicts, conflictSeparatorPaths(v.SeedSeparators)))
		markers, err = v.Repo.ConflictMarkersWithSeparators(ctx, v.BaseSHA, "", paths, v.SeedSeparators)
		if err != nil {
			return nil, nil, err
		}
	}
	if len(v.SeedMarkerless) > 0 {
		prep := gitx.MergePrep{MarkerlessConflicts: v.SeedMarkerless}
		var mlMarkers []string
		mlMarkers, markerless, err = v.Repo.UnresolvedConflicts(ctx, v.BaseSHA, "", prep, mergeStrings(changed, markerlessPaths(v.SeedMarkerless)))
		if err != nil {
			return nil, nil, err
		}
		markers = mergeStrings(markers, mlMarkers)
		if len(markers) > 0 {
			markerless = withoutStrings(markerless, markers)
		}
	}
	return markers, markerless, nil
}

// UnresolvedSeparatorsForCheckpoint returns any still-unresolved conflict
// separator baselines for serialization onto a non-publishable checkpoint
// result, preserving distinct marker widths per path.
func (v *Validator) UnresolvedSeparatorsForCheckpoint(ctx context.Context) map[string][]task.ConflictSeparator {
	var out map[string][]gitx.ConflictSeparator
	addPrep := func(src map[string]gitx.ConflictSeparator) {
		for p, spec := range src {
			if out == nil {
				out = make(map[string][]gitx.ConflictSeparator, len(src))
			}
			out[p] = []gitx.ConflictSeparator{spec}
		}
	}
	addSeed := func(src map[string][]gitx.ConflictSeparator) {
		for p, specs := range src {
			if len(specs) == 0 {
				continue
			}
			if out == nil {
				out = make(map[string][]gitx.ConflictSeparator, len(src))
			}
			if existing, ok := out[p]; ok {
				out[p] = gitx.CombineConflictSeparators(specs, existing)
			} else {
				out[p] = gitx.CombineConflictSeparators(specs, nil)
			}
		}
	}
	if v.HasMergePrep && len(v.MergePrep.ConflictSeparators) > 0 {
		prep := gitx.MergePrep{
			ConflictMarkerSizes: v.MergePrep.ConflictMarkerSizes,
			ConflictSeparators:  v.MergePrep.ConflictSeparators,
		}
		markers, _, err := v.Repo.UnresolvedConflicts(ctx, v.MergeHeadSHA, v.MergeBaseSHA, prep, singleConflictSeparatorPaths(v.MergePrep.ConflictSeparators))
		if err != nil {
			addPrep(v.MergePrep.ConflictSeparators)
		} else {
			addPrep(filterSingleConflictSeparators(v.MergePrep.ConflictSeparators, markers))
		}
	}
	if len(v.SeedSeparators) > 0 {
		headSHA, baseSHA := v.BaseSHA, ""
		if v.HasMergePrep {
			headSHA, baseSHA = v.MergeHeadSHA, v.MergeBaseSHA
		}
		markers, err := v.Repo.ConflictMarkersWithSeparators(ctx, headSHA, baseSHA, conflictSeparatorPaths(v.SeedSeparators), v.SeedSeparators)
		if err != nil {
			addSeed(v.SeedSeparators)
		} else {
			addSeed(filterConflictSeparators(v.SeedSeparators, markers))
		}
	}
	return toTaskConflictSeparators(out)
}

// UnresolvedMarkerlessForCheckpoint returns any still-unresolved markerless
// conflicts for serialization onto a non-publishable checkpoint result.
func (v *Validator) UnresolvedMarkerlessForCheckpoint(ctx context.Context) map[string]task.MarkerlessConflict {
	active := v.SeedMarkerless
	if v.HasMergePrep {
		active = v.MergePrep.MarkerlessConflicts
	}
	if len(active) == 0 {
		return nil
	}
	headSHA := v.BaseSHA
	baseSHA := ""
	prep := gitx.MergePrep{MarkerlessConflicts: active}
	if v.HasMergePrep {
		headSHA, baseSHA = v.MergeHeadSHA, v.MergeBaseSHA
		prep.ConflictMarkerSizes = v.MergePrep.ConflictMarkerSizes
	}
	markers, unresolved, err := v.Repo.UnresolvedConflicts(ctx, headSHA, baseSHA, prep, markerlessPaths(active))
	if err != nil {
		return toTaskMarkerless(active)
	}
	return toTaskMarkerless(filterMarkerless(active, mergeStrings(markers, unresolved)))
}

func shortSHA(sha string) string {
	if len(sha) > 8 {
		return sha[:8]
	}
	return sha
}
