package run

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/jkjamies/agy-sdlc/internal/platform/agy"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/validator/validator"
	"github.com/jkjamies/agy-sdlc/internal/worker/workspace"
)

// ending is how a round ended the task. withPatch packages the working tree
// so a person can inspect what the agent did. A publishable ending carries
// the exact patch that was verified, what the review saw or, unreviewed,
// what the checks passed, so the tree is never packaged again after it.
type ending struct {
	outcome   task.Outcome
	reason    string
	withPatch bool
	patch     []byte
	files     []string
}

func stop(o task.Outcome, reason string) *ending { return &ending{outcome: o, reason: reason} }
func stopWithPatch(o task.Outcome, reason string) *ending {
	return &ending{outcome: o, reason: reason, withPatch: true}
}

func (r *runner) finishLoadError(p layout.Paths, seedErr error) (task.Result, error) {
	reason := "saved patch unavailable: " + seedErr.Error()
	if _, err := os.Lstat(p.Out); !errors.Is(err, fs.ErrNotExist) {
		_ = os.RemoveAll(p.Checkout)
		r.res.Outcome, r.res.Reason, r.res.FinishedAt = task.NeedsHuman, reason, r.d.Now()
		r.res.KeptCheckpoint = true
		return r.res, nil
	}
	if err := workspace.PrepareCleanDirs(p); err != nil {
		return r.finish(task.Failed, err.Error()), r.writeErr
	}
	return r.finish(task.NeedsHuman, reason), r.writeErr
}

// failCheckpoint preserves a clean working-tree patch (or earlier
// check-verified patch) on task.Failed when a new-change task holds HEAD and
// touches no protected paths, letting automatic or manual resume continue from
// partial work instead of wiping it.
func (r *runner) failCheckpoint(ctx context.Context, reason string) *ending {
	if r.t.Kind != task.KindNew || ctx.Err() != nil {
		return stop(task.Failed, reason)
	}
	head, err := r.ws.Repo.HeadSHA(ctx)
	if err != nil || head != r.res.BaseSHA {
		return stop(task.Failed, reason)
	}
	_, hits, ierr := r.base.Inspect(ctx)
	if ierr == nil && len(hits) == 0 {
		if patch, files, perr := r.ws.Repo.Patch(ctx, r.res.BaseSHA); perr == nil && len(patch) > 0 {
			if r.checkpointPatchSafe(ctx, patch, files, hits) {
				return &ending{
					outcome:   task.Failed,
					reason:    reason,
					withPatch: true,
					patch:     patch,
					files:     files,
				}
			}
		}
	}
	lastPatch, lastFiles := r.val.LastVerifiedPatch()
	if len(lastPatch) > 0 && r.unsafeCheckpointPatch(ctx, lastPatch, r.cfg.Protected(lastFiles), nil, nil) == "" {
		return &ending{
			outcome:   task.Failed,
			reason:    reason,
			withPatch: true,
			patch:     lastPatch,
			files:     lastFiles,
		}
	}
	if len(hits) > 0 {
		return stop(task.Failed, reason+"; the patch was not written, because the patch touches protected paths: "+validator.ScrubPaths(hits))
	}
	if ierr == nil {
		return stopWithPatch(task.Failed, reason)
	}
	return stop(task.Failed, reason)
}

func (r *runner) checkpointPatchSafe(ctx context.Context, patch []byte, files, hits []string) bool {
	hits = appendUnique(slices.Clone(hits), r.cfg.Protected(files)...)
	if len(hits) > 0 {
		return false
	}
	var mergeBase string
	if r.ws.IsMergeSync() {
		mergeBase = r.t.PR.BaseSHA
	}
	found, serr := r.base.Secrets(ctx, files, mergeBase)
	if serr != nil || len(found) > 0 {
		return false
	}
	links, lerr := r.base.DisallowedSymlinks(ctx, files, mergeBase)
	if lerr != nil || len(links) > 0 {
		return false
	}
	return r.unsafeCheckpointPatch(ctx, patch, hits, links, lerr) == ""
}

func (r *runner) failWithVerifiedPatch(ctx context.Context, reason string, patch []byte, files []string) *ending {
	if len(patch) == 0 || ctx.Err() != nil {
		return r.failCheckpoint(ctx, reason)
	}
	head, err := r.ws.Repo.HeadSHA(ctx)
	if err != nil || head != r.res.BaseSHA {
		return stop(task.Failed, reason)
	}
	_, hits, err := r.base.Inspect(ctx)
	if err != nil || len(hits) > 0 {
		return stop(task.Failed, reason)
	}
	return &ending{
		outcome:   task.Failed,
		reason:    reason,
		withPatch: true,
		patch:     patch,
		files:     files,
	}
}

// finishWithPatch writes change.patch before finishing, so a person can
// inspect what the agent did whatever the outcome. A publishable ending
// brings the patch that was verified; any other packages the tree as it is
// now.
func (r *runner) finishWithPatch(ctx context.Context, end ending) task.Result {
	o, reason := end.outcome, end.reason
	if ctx.Err() != nil {
		return r.finish(task.Failed, "canceled: "+ctx.Err().Error())
	}
	patch, files, err := end.patch, end.files, error(nil)
	if patch == nil {
		patch, files, err = r.ws.Repo.Patch(ctx, r.res.BaseSHA)
	}
	lastPatch, _ := r.val.LastVerifiedPatch()
	snapshotFallback := o == task.Failed && end.patch != nil && lastPatch != nil && bytes.Equal(patch, lastPatch)
	var mergeBase string
	if r.ws.IsMergeSync() {
		mergeBase = r.t.PR.BaseSHA
	}
	if err == nil && len(patch) > 0 && !snapshotFallback {
		found, serr := r.base.Secrets(ctx, files, mergeBase)
		switch {
		case serr != nil:
			err = fmt.Errorf("scan for credentials: %w", serr)
		case len(found) > 0:
			if o.Publishable() {
				o = task.NeedsHuman
			}
			return r.finish(o, reason+"; the patch was not written, because the change adds what looks like a credential: "+strings.Join(found, "; "))
		}
	}
	switch {
	case err != nil:
		reason += "; packaging the patch failed: " + err.Error()
		if o.Publishable() {
			o = task.Failed
		}
	case len(patch) == 0 && o.Publishable() && !r.ws.IsMergeSync():
		o, reason = task.Failed, "the verified change produced an empty patch"
	case len(patch) == 0 && r.ws.IsMergeSync() && !snapshotFallback:
		if _, hits, ierr := r.base.Inspect(ctx); ierr != nil {
			if o.Publishable() {
				o, reason = task.Failed, "inspect protected paths in patch: "+ierr.Error()
			}
		} else if len(hits) > 0 && o.Publishable() {
			o, reason = task.NeedsHuman, "the patch touches protected paths: "+validator.ScrubPaths(hits)
		}
		if held, herr := r.base.HeldFiles(ctx, files); herr != nil && o.Publishable() {
			o, reason = task.Failed, "inspect review-held paths in patch: "+herr.Error()
		} else {
			if o == task.ReadyForPR && !r.t.NoPR && repoconfig.IsAlwaysHeld(held) {
				o, reason = task.Unreviewed, "the change modifies CodeRabbit's configuration, so its CLI review is not independent"
			}
			r.res.ProtectedFiles = held
		}
	case len(patch) > 0:
		hits := r.base.MatchProtected(files)
		var held []string
		var links []string
		var lerr error
		if !snapshotFallback {
			if r.ws.IsMergeSync() {
				livePatch, _, perr := r.ws.Repo.Patch(ctx, r.res.BaseSHA)
				if livePatch == nil {
					livePatch = []byte{}
				}
				if perr != nil && o.Publishable() {
					o, reason = task.Failed, "verify captured merge patch: "+perr.Error()
				} else if perr == nil && !bytes.Equal(livePatch, patch) && o.Publishable() {
					o, reason = task.NeedsHuman, "the working tree changed after the patch was captured, so merge path checks no longer cover it"
				}
				var ierr error
				if _, hits, ierr = r.base.Inspect(ctx); ierr != nil {
					o, reason = task.Failed, "inspect protected paths in patch: "+ierr.Error()
				}
			}
			if len(hits) > 0 && o.Publishable() {
				o, reason = task.NeedsHuman, "the patch touches protected paths: "+validator.ScrubPaths(hits)
			}
			var herr error
			if held, herr = r.base.HeldFiles(ctx, files); herr != nil && o.Publishable() {
				o, reason = task.Failed, "inspect review-held paths in patch: "+herr.Error()
			} else if len(held) > 0 && r.t.NoPR && o.Publishable() {
				o, reason = task.NeedsHuman, "the patch touches review-held paths that require a pull request: "+validator.ScrubPaths(held)
			} else if o == task.ReadyForPR {
				alwaysHeldPaths := files
				if r.ws.IsMergeSync() {
					alwaysHeldPaths = held
				}
				if repoconfig.IsAlwaysHeld(held) || repoconfig.IsAlwaysHeld(r.base.AllHeldAliases(alwaysHeldPaths)) {
					o, reason = task.Unreviewed, "the change modifies CodeRabbit's configuration, so its CLI review is not independent"
				}
			}
			links, lerr = r.base.DisallowedSymlinks(ctx, files, mergeBase)
			if lerr != nil && o.Publishable() {
				o, reason = task.Failed, "check symlinks in patch: "+lerr.Error()
			} else if len(links) > 0 && o.Publishable() {
				o, reason = task.NeedsHuman, "the patch adds symlinks: "+strings.Join(links, ", ")
			}
		}
		if o == task.Failed {
			if why := r.unsafeCheckpointPatch(ctx, patch, hits, links, lerr); why != "" {
				return r.finish(o, reason+"; the patch was not written, because "+why)
			}
		}
		werr := workspace.WriteAtomic(filepath.Join(r.p.Out, "change.patch"), patch)
		if werr != nil {
			reason += "; writing the patch failed: " + werr.Error()
			if o.Publishable() {
				o = task.Failed
			}
			if r.ws.FinalOut != "" {
				r.res.Outcome, r.res.Reason, r.res.FinishedAt = o, reason, r.d.Now()
				r.abortStage(werr)
				return r.res
			}
		}
		if werr == nil {
			r.res.Patch = "change.patch"
			r.res.FilesChanged = files
			r.res.ProtectedFiles = held
			r.res.PatchVerified = lastPatch != nil && bytes.Equal(patch, lastPatch)
			r.res.MarkerlessConflicts = nil
			r.res.ConflictSeparators = nil
			if !o.Publishable() && !snapshotFallback {
				r.res.MarkerlessConflicts = r.val.UnresolvedMarkerlessForCheckpoint(ctx)
				r.res.ConflictSeparators = r.val.UnresolvedSeparatorsForCheckpoint(ctx)
			}
		}
	}
	if r.ws.IsMergeSync() && o.Publishable() {
		r.res.MergeParent = r.t.PR.BaseSHA
	} else {
		r.res.MergeParent = ""
		r.res.CleanMerge = false
	}
	return r.finish(o, reason)
}

func (r *runner) unsafeCheckpointPatch(ctx context.Context, patch []byte, hits, links []string, lerr error) string {
	if len(hits) > 0 {
		return "the patch touches protected paths: " + validator.ScrubPaths(hits)
	}
	if lerr != nil {
		return "check symlinks in patch: " + lerr.Error()
	}
	if len(links) > 0 {
		return "the patch adds symlinks: " + strings.Join(links, ", ")
	}
	preamble, sections, perr := workspace.ParsePatch(patch)
	if perr != nil {
		return "the patch is malformed: " + perr.Error()
	}
	if rules := secretscan.Found(preamble); len(rules) > 0 {
		return "the patch adds what looks like a credential: " + strings.Join(rules, ", ")
	}
	var patchPaths, patchLinks, submodules []string
	var prior secretscan.Baseline
	loadedPrior := false
	for _, sec := range sections {
		patchPaths = append(patchPaths, sec.Paths...)
		label := sec.NewPath
		if label == "" {
			label = sec.OldPath
		}
		if sec.HasSymlink {
			patchLinks = append(patchLinks, label)
		}
		if sec.HasSubmodule {
			submodules = append(submodules, label)
		}
		rules := secretscan.Added(sec.BeforeHunk, sec.AfterHunk)
		if len(rules) > 0 {
			if !loadedPrior {
				bases := []string{r.res.BaseSHA}
				if r.ws.IsMergeSync() && r.t.PR.BaseSHA != "" && r.t.PR.BaseSHA != r.res.BaseSHA {
					bases = append(bases, r.t.PR.BaseSHA)
				}
				for _, s := range sections {
					for _, sha := range bases {
						if sha != "" && s.OldPath != "" {
							if b, berr := r.ws.Repo.Blob(ctx, sha, s.OldPath); berr == nil {
								prior.Add(b)
							}
						}
					}
				}
				loadedPrior = true
			}
			rules = prior.Added(sec.AfterHunk, sec.BeforeHunk)
		}
		if len(rules) > 0 {
			return "the patch adds what looks like a credential: " + validator.ScrubPaths([]string{label}) + " (" + strings.Join(rules, ", ") + ")"
		}
	}
	if len(patchLinks) > 0 {
		return "the patch adds symlinks: " + strings.Join(workspace.MergeStrings(nil, patchLinks), ", ")
	}
	if len(submodules) > 0 {
		return "the patch touches submodules: " + strings.Join(workspace.MergeStrings(nil, submodules), ", ")
	}
	if extraHits := r.base.MatchProtected(patchPaths); len(extraHits) > 0 {
		return "the patch touches protected paths: " + validator.ScrubPaths(extraHits)
	}
	return ""
}

func (r *runner) finish(o task.Outcome, reason string) task.Result {
	r.res.Outcome, r.res.Reason, r.res.FinishedAt = o, reason, r.d.Now()
	if r.t.PR != nil {
		r.res.Threads, r.res.FailedChecks, r.res.PRComments = r.threadOutcomes(), r.checkOutcomes(), r.commentOutcomes()
	}
	if r.val != nil {
		r.res.ReviewStats = r.val.ReviewStats()
		r.res.VerifiesUsed = r.val.VerifiesUsed()
		r.res.VerifySeconds = r.val.VerifySeconds()
		r.res.VerifySummary = r.val.VerifySummary()
		r.res.VerifyPatchDigest = r.val.VerifyPatchDigest()
	}
	if r.t.Resume && !o.Publishable() && r.res.Patch == "" && len(r.ws.Seed.Patch) > 0 {
		v := r.ws.EnsureSeedVerdict()
		switch {
		case len(v.Creds) > 0:
			if !strings.Contains(r.res.Reason, "what looks like a credential") {
				r.res.Reason += "; the saved patch was not written, because it adds what looks like a credential: " + strings.Join(v.Creds, "; ")
			}
		case v.Unverified && r.ws.FinalOut != "":
			if !strings.Contains(r.res.Reason, v.Problem) {
				r.res.Reason += "; earlier checkpoint kept: " + v.Problem
			}
			return r.keepCheckpoint()
		case v.Problem != "":
			if !strings.Contains(r.res.Reason, v.Problem) {
				r.res.Reason += "; the saved patch was not written: " + v.Problem
			}
		default:
			origRunBase := r.res.BaseSHA
			if r.ws.Seed.BaseSHA != "" {
				r.res.BaseSHA = r.ws.Seed.BaseSHA
			}
			werr := workspace.WriteAtomic(filepath.Join(r.p.Out, "change.patch"), r.ws.Seed.Patch)
			if werr != nil && r.ws.FinalOut != "" {
				r.abortStage(werr)
				return r.res
			}
			if werr == nil {
				r.res.Patch = "change.patch"
				r.res.PatchVerified = r.ws.Seed.PatchVerified && r.ws.Seed.BaseSHA != "" && (origRunBase == "" || r.ws.Seed.BaseSHA == origRunBase)
				r.res.MarkerlessConflicts = workspace.ToTaskMarkerless(r.ws.Seed.MarkerlessConflicts)
				r.res.ConflictSeparators = workspace.ToTaskConflictSeparators(r.ws.Seed.ConflictSeparators)
				if r.res.VerifySummary == nil && r.ws.Seed.VerifySummary != nil {
					r.res.VerifySummary = r.ws.Seed.VerifySummary.Clone()
					r.res.VerifyPatchDigest = r.ws.Seed.VerifyPatchDigest
					r.res.VerifiesUsed = max(r.res.VerifiesUsed, r.ws.Seed.VerifiesUsed)
				}
			}
			if err := r.ws.WriteSeedNotes(); err != nil && r.ws.FinalOut != "" {
				r.abortStage(err)
				return r.res
			}
		}
	} else if r.t.Resume && !o.Publishable() && r.res.Patch == "change.patch" && r.ws.Seed.Report != "" {
		if err := r.ws.WriteSeedNotes(); err != nil && r.ws.FinalOut != "" {
			r.abortStage(err)
			return r.res
		}
	}
	resultBytes, err := encodeResultJSON(r.res)
	if err == nil {
		err = workspace.WriteAtomic(filepath.Join(r.p.Out, layout.ResultFile), resultBytes)
	}
	if err != nil {
		r.abortStage(err)
		return r.res
	}
	r.closeProgress()
	if r.ws.FinalOut != "" {
		if err := workspace.CommitCheckpointDir(r.p.Out, r.ws.FinalOut, filepath.Join(r.p.State, "out.prev")); err != nil {
			r.abortStage(err)
			return r.res
		}
		r.p.Out = r.ws.FinalOut
		r.ws.Paths.Out = r.ws.FinalOut
		r.ws.FinalOut = ""
	}
	_, _ = workspace.ArchivePass(r.p.State, r.p.Out, resultBytes)
	return r.res
}

func encodeResultJSON(res task.Result) ([]byte, error) {
	if !res.Outcome.Publishable() && res.Patch != "" {
		if _, err := workspace.SanitizeMarkerlessConflicts(res.MarkerlessConflicts); err != nil {
			return nil, fmt.Errorf("checkpoint metadata invalid: %w", err)
		}
		if _, err := workspace.SanitizeConflictSeparators(res.ConflictSeparators); err != nil {
			return nil, fmt.Errorf("checkpoint metadata invalid: %w", err)
		}
	}
	b, err := json.MarshalIndent(res, "", "  ")
	if err != nil {
		return nil, err
	}
	resultBytes := append(b, '\n')
	if len(resultBytes) > workspace.MaxCheckpointResult {
		compact, cerr := json.Marshal(res)
		if cerr != nil {
			return nil, cerr
		}
		resultBytes = append(compact, '\n')
	}
	if len(resultBytes) > workspace.MaxCheckpointResult {
		return nil, fmt.Errorf("result.json exceeds %d bytes (%d bytes)", workspace.MaxCheckpointResult, len(resultBytes))
	}
	return resultBytes, nil
}

func (r *runner) keepCheckpoint() task.Result {
	r.res.KeptCheckpoint = true
	b, err := json.MarshalIndent(r.res, "", "  ")
	var resultBytes []byte
	if err == nil {
		resultBytes = append(b, '\n')
		err = workspace.WriteAtomic(filepath.Join(r.p.State, "last-result.json"), resultBytes)
	}
	if err != nil {
		r.abortStage(err)
		return r.res
	}
	r.closeProgress()
	_, _ = workspace.ArchivePass(r.p.State, r.p.Out, resultBytes)
	_ = os.RemoveAll(r.p.Out)
	r.p.Out = r.ws.FinalOut
	r.ws.Paths.Out = r.ws.FinalOut
	r.ws.FinalOut = ""
	return r.res
}

func (r *runner) abortStage(err error) {
	r.writeErr = err
	if r.ws != nil && r.ws.FinalOut != "" {
		r.res.KeptCheckpoint = true
		_ = os.RemoveAll(r.p.Out)
	}
}

func (r *runner) threadOutcomes() []task.ThreadOutcome {
	out := make([]task.ThreadOutcome, 0, len(r.t.PR.Threads))
	for _, th := range r.t.PR.Threads {
		o := r.outcome(th.ID, "thread")
		o.CommentID = th.CommentID
		out = append(out, o)
	}
	return out
}

func (r *runner) checkOutcomes() []task.ThreadOutcome {
	var out []task.ThreadOutcome
	for _, c := range r.t.PR.Checks {
		out = append(out, r.outcome(c.ID, "check"))
	}
	return out
}

func (r *runner) commentOutcomes() []task.ThreadOutcome {
	var out []task.ThreadOutcome
	for _, c := range r.t.PR.Comments {
		o := r.outcome(c.ID, "comment")
		o.CommentID = c.CommentID
		out = append(out, o)
	}
	return out
}

func (r *runner) outcome(id, kind string) task.ThreadOutcome {
	var a agy.ThreadReport
	ok := false
	for _, answer := range r.threads {
		if answer.ID == id {
			a, ok = answer, true
		}
	}
	o := task.ThreadOutcome{ID: id, Verdict: a.Verdict, Note: a.Note}
	switch {
	case !ok:
		o.Verdict, o.Note = task.VerdictNeedsPerson, "the agent did not answer this "+kind
	case a.Verdict != task.VerdictFixed && a.Verdict != task.VerdictInvalid && a.Verdict != task.VerdictNeedsPerson:
		o.Verdict, o.Note = task.VerdictNeedsPerson, "the agent's answer to this "+kind+" was not one it may give"
	case a.Verdict == task.VerdictFixed && r.res.Patch == "" && r.res.MergeParent == "":
		o.Verdict, o.Note = task.VerdictNeedsPerson, "the agent said it fixed this "+kind+", but the run changed nothing"
	case a.Verdict != task.VerdictFixed && strings.TrimSpace(a.Note) == "":
		o.Verdict, o.Note = task.VerdictNeedsPerson, "the agent turned this "+kind+" down without saying why"
	}
	return o
}

func appendUnique(dst []string, more ...string) []string {
	for _, s := range more {
		if !slices.Contains(dst, s) {
			dst = append(dst, s)
		}
	}
	return dst
}
