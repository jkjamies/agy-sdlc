package workspace

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/jkjamies/agy-sdlc/internal/platform/gitx"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

// SeedOutcome describes why applying a saved checkpoint halted before the
// first agent turn.
type SeedOutcome struct {
	Outcome task.Outcome
	Reason  string
}

func seedVerdictOutcome(v SeedVerdict, ignoreUnverified bool) *SeedOutcome {
	if len(v.Creds) > 0 {
		return &SeedOutcome{Outcome: task.NeedsHuman, Reason: "saved patch adds what looks like a credential, so it goes no further than this machine: " + strings.Join(v.Creds, "; ")}
	}
	if v.Problem != "" && (!ignoreUnverified || !v.Unverified) {
		return &SeedOutcome{Outcome: task.NeedsHuman, Reason: v.Problem}
	}
	return nil
}

func canceledSeedOutcome(ctx context.Context) *SeedOutcome {
	if ctx.Err() != nil {
		return &SeedOutcome{Outcome: task.Failed, Reason: "canceled: " + ctx.Err().Error()}
	}
	return nil
}

// ApplySeed verifies and applies Seed.Patch onto the checkout, performing a
// 3-way seed merge when BaseRef has advanced past Seed.BaseSHA or falling back
// to direct 2-way Apply. When the seed applies cleanly with PatchVerified true
// on an unchanged base, it returns the verified patch and file list.
func (w *Workspace) ApplySeed(ctx context.Context, branch string) ([]byte, []string, *SeedOutcome) {
	tmp, err := WriteTempPatch(w.Paths.State, w.Seed.Patch)
	if err != nil {
		return nil, nil, &SeedOutcome{Outcome: task.Failed, Reason: "stage saved patch: " + err.Error()}
	}
	defer os.Remove(tmp)

	var fetchErr error
	if w.Seed.BaseSHA != "" && w.Seed.BaseSHA != w.BaseSHA {
		fetchErr = w.EnsureSeedCommit(ctx, branch, w.Seed.BaseSHA, w.BaseSHA)
		if fetchErr == nil {
			return nil, nil, w.ApplySeedMerge(ctx, branch, tmp)
		}
		if stop := canceledSeedOutcome(ctx); stop != nil {
			return nil, nil, stop
		}
	}

	staged, stop := w.inspectDirectSeedPatch(ctx, branch, tmp, fetchErr)
	if stop != nil {
		return nil, nil, stop
	}
	if applyErr := w.Repo.Apply(ctx, tmp); applyErr != nil {
		if stop := canceledSeedOutcome(ctx); stop != nil {
			return nil, nil, stop
		}
		return nil, nil, &SeedOutcome{Outcome: task.NeedsHuman, Reason: fmt.Sprintf("saved patch no longer applies cleanly to %s: %v", branch, applyErr)}
	}
	paths := stagedPaths(staged)
	if stop := w.VerifyAppliedSeedTree(ctx, paths, ""); stop != nil {
		return nil, nil, stop
	}
	seedClean, stop := w.checkAppliedSeedConflicts(ctx, paths)
	if stop != nil {
		return nil, nil, stop
	}
	if !seedClean {
		w.Seed.PatchVerified = false
		return nil, nil, nil
	}
	if w.Seed.PatchVerified && w.Seed.BaseSHA != "" && w.Seed.BaseSHA == w.BaseSHA {
		return w.reuseVerifiedSeedPatch(ctx)
	}
	return nil, nil, nil
}

func (w *Workspace) inspectDirectSeedPatch(ctx context.Context, branch, tmp string, fetchErr error) ([]gitx.PatchFile, *SeedOutcome) {
	staged, stageErr := w.Repo.InspectPatch(ctx, w.BaseSHA, tmp)
	if stageErr != nil {
		if stop := canceledSeedOutcome(ctx); stop != nil {
			return nil, stop
		}
		v := w.InspectSeedStaticWith(ctx, w.BaseSHA, false, fetchErr != nil)
		w.SeedVerdict = v
		if stop := seedVerdictOutcome(v, true); stop != nil {
			return nil, stop
		}
		if fetchErr != nil {
			return nil, &SeedOutcome{Outcome: task.NeedsHuman, Reason: fmt.Sprintf("saved patch no longer applies cleanly to %s (and prior base %s could not be fetched: %v): %v", branch, shortSHA(w.Seed.BaseSHA), fetchErr, stageErr)}
		}
		return nil, &SeedOutcome{Outcome: task.NeedsHuman, Reason: fmt.Sprintf("saved patch no longer applies cleanly to %s: %v", branch, stageErr)}
	}
	if len(staged) == 0 {
		w.SeedVerdict = SeedVerdict{Checked: true, Problem: "saved patch changes nothing"}
		return nil, &SeedOutcome{Outcome: task.NeedsHuman, Reason: w.SeedVerdict.Problem}
	}
	v := w.InspectSeedWithStagedAt(ctx, w.BaseSHA, staged)
	w.SeedVerdict = v
	if stop := seedVerdictOutcome(v, false); stop != nil {
		return nil, stop
	}
	return staged, nil
}

func (w *Workspace) checkAppliedSeedConflicts(ctx context.Context, paths []string) (bool, *SeedOutcome) {
	checkPaths := MergeStrings(paths, ConflictSeparatorPaths(w.Seed.ConflictSeparators))
	markers, err := w.Repo.ConflictMarkersWithSeparators(ctx, w.BaseSHA, "", checkPaths, w.Seed.ConflictSeparators)
	if err != nil {
		return false, &SeedOutcome{Outcome: task.Failed, Reason: "check saved patch conflict markers: " + err.Error()}
	}
	w.SeedConflicts = markers
	w.SeedSeparators = FilterConflictSeparators(w.Seed.ConflictSeparators, markers)
	var markerless []string
	if len(w.Seed.MarkerlessConflicts) > 0 {
		prep := gitx.MergePrep{MarkerlessConflicts: w.Seed.MarkerlessConflicts}
		var textMarkerless []string
		textMarkerless, markerless, err = w.Repo.UnresolvedConflicts(ctx, w.BaseSHA, "", prep, MarkerlessPaths(prep.MarkerlessConflicts))
		if err != nil {
			return false, &SeedOutcome{Outcome: task.Failed, Reason: "check saved patch markerless conflicts: " + err.Error()}
		}
		markerless = MergeStrings(textMarkerless, markerless)
		w.SeedMarkerless = FilterMarkerless(w.Seed.MarkerlessConflicts, markerless)
	}
	return len(markers) == 0 && len(markerless) == 0, nil
}

func (w *Workspace) reuseVerifiedSeedPatch(ctx context.Context) ([]byte, []string, *SeedOutcome) {
	p, f, err := w.Repo.Patch(ctx, w.BaseSHA)
	if err != nil {
		if stop := canceledSeedOutcome(ctx); stop != nil {
			return nil, nil, stop
		}
		return nil, nil, &SeedOutcome{Outcome: task.Failed, Reason: "package applied saved patch: " + err.Error()}
	}
	if len(p) > 0 && bytes.Equal(p, w.Seed.Patch) {
		return p, f, nil
	}
	w.Seed.PatchVerified = false
	return nil, nil, nil
}

// ApplySeedMerge commits Seed.Patch onto Seed.BaseSHA in a temporary index and
// performs a 3-way seed merge onto the current BaseSHA.
func (w *Workspace) ApplySeedMerge(ctx context.Context, branch, tmp string) *SeedOutcome {
	staged, seedCommitSHA, stop := w.commitAndInspectSeedPatch(ctx, tmp)
	if stop != nil {
		return stop
	}
	prep, merr := w.PrepareSeedMerge(ctx, branch, seedCommitSHA, w.BaseSHA)
	if merr != nil {
		if stop := canceledSeedOutcome(ctx); stop != nil {
			return stop
		}
		return &SeedOutcome{Outcome: task.Failed, Reason: "prepare saved patch merge: " + merr.Error()}
	}
	if stop := w.validateSeedMergePrep(branch, prep); stop != nil {
		return stop
	}
	extraPaths := MergeStrings(stagedPaths(staged), prep.Conflicts)
	if stop := w.VerifyAppliedSeedTree(ctx, extraPaths, w.Seed.BaseSHA); stop != nil {
		return stop
	}
	pendingSeps, stop := w.adaptSeedSeparators(ctx)
	if stop != nil {
		return stop
	}
	seedPaths := MergeStrings(extraPaths, ConflictSeparatorPaths(pendingSeps))
	seedMarkers, merr := w.Repo.ConflictMarkersWithSeparators(ctx, w.BaseSHA, w.Seed.BaseSHA, seedPaths, pendingSeps)
	if merr != nil {
		return &SeedOutcome{Outcome: task.Failed, Reason: "check saved patch conflict markers: " + merr.Error()}
	}
	if stop := w.carrySeedMarkerless(ctx, &prep); stop != nil {
		return stop
	}
	w.carrySeedSeparators(&prep, pendingSeps, seedMarkers)
	if len(seedMarkers) > 0 {
		prep.Conflicts = MergeStrings(prep.Conflicts, seedMarkers)
		prep.CleanTreeSHA = ""
	}
	w.MergePrep, w.HasMergePrep = prep, true
	w.MergeHeadSHA, w.MergeBaseSHA = w.Seed.BaseSHA, w.BaseSHA
	return nil
}

func (w *Workspace) commitAndInspectSeedPatch(ctx context.Context, tmp string) ([]gitx.PatchFile, string, *SeedOutcome) {
	staged, seedCommitSHA, stageErr := w.Repo.CommitPatch(ctx, w.Seed.BaseSHA, tmp)
	if stageErr != nil {
		if stop := canceledSeedOutcome(ctx); stop != nil {
			return nil, "", stop
		}
		v := w.InspectSeedStaticAt(ctx, w.Seed.BaseSHA, false)
		w.SeedVerdict = v
		if stop := seedVerdictOutcome(v, false); stop != nil {
			return nil, "", stop
		}
		return nil, "", &SeedOutcome{Outcome: task.NeedsHuman, Reason: fmt.Sprintf("saved patch does not apply to its recorded base %s: %v", shortSHA(w.Seed.BaseSHA), stageErr)}
	}
	if len(staged) == 0 {
		w.SeedVerdict = SeedVerdict{Checked: true, Problem: "saved patch changes nothing"}
		return nil, "", &SeedOutcome{Outcome: task.NeedsHuman, Reason: w.SeedVerdict.Problem}
	}
	v := w.InspectSeedWithStagedAt(ctx, w.Seed.BaseSHA, staged)
	w.SeedVerdict = v
	if stop := seedVerdictOutcome(v, false); stop != nil {
		return nil, "", stop
	}
	return staged, seedCommitSHA, nil
}

func (w *Workspace) validateSeedMergePrep(branch string, prep gitx.MergePrep) *SeedOutcome {
	if len(prep.Symlinks) > 0 && w.OnSymlinksFn != nil {
		w.OnSymlinksFn(prep.Symlinks)
	}
	if len(prep.EscapingSymlinks) > 0 {
		return &SeedOutcome{Outcome: task.NeedsHuman, Reason: "repository contains committed symlinks outside the checkout: " + ScrubPaths(prep.EscapingSymlinks)}
	}
	if len(prep.ProtectedConflicts) > 0 {
		return &SeedOutcome{Outcome: task.NeedsHuman, Reason: "merging " + branch + " into saved patch conflicted on protected paths: " + ScrubPaths(w.matchProtected(prep.ProtectedConflicts))}
	}
	return nil
}

func (w *Workspace) carrySeedMarkerless(ctx context.Context, prep *gitx.MergePrep) *SeedOutcome {
	if len(w.Seed.MarkerlessConflicts) == 0 {
		return nil
	}
	pending := make(map[string]gitx.MarkerlessConflict, len(w.Seed.MarkerlessConflicts))
	for p, mc := range w.Seed.MarkerlessConflicts {
		if _, exists := prep.MarkerlessConflicts[p]; exists {
			continue
		}
		if slices.Contains(prep.Conflicts, p) {
			continue
		}
		same, err := w.sameBlobAcrossBases(ctx, w.Seed.BaseSHA, w.BaseSHA, p)
		if err != nil {
			return &SeedOutcome{Outcome: task.Failed, Reason: "compare saved markerless conflict base blobs: " + err.Error()}
		}
		if same {
			pending[p] = mc
		}
	}
	if len(pending) == 0 {
		return nil
	}
	prepCheck := gitx.MergePrep{
		MarkerlessConflicts: pending,
		ConflictMarkerSizes: prep.ConflictMarkerSizes,
	}
	textStill, still, err := w.Repo.UnresolvedConflicts(ctx, w.BaseSHA, w.Seed.BaseSHA, prepCheck, MarkerlessPaths(pending))
	if err != nil {
		return &SeedOutcome{Outcome: task.Failed, Reason: "check saved patch markerless conflicts: " + err.Error()}
	}
	still = MergeStrings(textStill, still)
	if len(still) == 0 {
		return nil
	}
	if prep.MarkerlessConflicts == nil {
		prep.MarkerlessConflicts = make(map[string]gitx.MarkerlessConflict, len(still))
	}
	for _, p := range still {
		prep.MarkerlessConflicts[p] = pending[p]
	}
	prep.Conflicts = MergeStrings(prep.Conflicts, still)
	prep.CleanTreeSHA = ""
	return nil
}

func (w *Workspace) adaptSeedSeparators(ctx context.Context) (map[string][]gitx.ConflictSeparator, *SeedOutcome) {
	if len(w.Seed.ConflictSeparators) == 0 {
		return nil, nil
	}
	out := make(map[string][]gitx.ConflictSeparator, len(w.Seed.ConflictSeparators))
	for p, specs := range w.Seed.ConflictSeparators {
		if len(specs) == 0 {
			continue
		}
		oldBlob, err := w.Repo.Blob(ctx, w.Seed.BaseSHA, p)
		if err != nil {
			return nil, &SeedOutcome{Outcome: task.Failed, Reason: "compare saved conflict separator base blobs: " + err.Error()}
		}
		newBlob, err := w.Repo.Blob(ctx, w.BaseSHA, p)
		if err != nil {
			return nil, &SeedOutcome{Outcome: task.Failed, Reason: "compare saved conflict separator base blobs: " + err.Error()}
		}
		if bytes.Equal(oldBlob, newBlob) {
			out[p] = slices.Clone(specs)
			continue
		}
		adapted := make([]gitx.ConflictSeparator, len(specs))
		for i, spec := range specs {
			adapted[i] = spec.AdaptForBase(oldBlob, newBlob)
		}
		out[p] = adapted
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

func (w *Workspace) carrySeedSeparators(prep *gitx.MergePrep, pending map[string][]gitx.ConflictSeparator, seedMarkers []string) {
	if len(pending) == 0 {
		return
	}
	carried := FilterConflictSeparators(pending, MergeStrings(seedMarkers, prep.Conflicts))
	if len(carried) == 0 {
		return
	}
	for p, specs := range carried {
		if _, exists := prep.ConflictSeparators[p]; exists || len(specs) > 1 {
			if w.SeedSeparators == nil {
				w.SeedSeparators = make(map[string][]gitx.ConflictSeparator)
			}
			w.SeedSeparators[p] = specs
			continue
		}
		if prep.ConflictSeparators == nil {
			prep.ConflictSeparators = make(map[string]gitx.ConflictSeparator)
		}
		prep.ConflictSeparators[p] = specs[0]
	}
}

func (w *Workspace) sameBlobAcrossBases(ctx context.Context, oldBase, newBase, rel string) (bool, error) {
	oldBlob, err := w.Repo.Blob(ctx, oldBase, rel)
	if err != nil {
		return false, err
	}
	newBlob, err := w.Repo.Blob(ctx, newBase, rel)
	if err != nil {
		return false, err
	}
	return bytes.Equal(oldBlob, newBlob), nil
}

// VerifyAppliedSeedTree verifies HEAD, protected paths, symlinks, and added
// credentials immediately after applying a saved checkpoint onto the checkout.
func (w *Workspace) VerifyAppliedSeedTree(ctx context.Context, extraPaths []string, seedBaseSHA string) *SeedOutcome {
	recordSeedProblem := seedBaseSHA == "" || seedBaseSHA == w.BaseSHA
	head, err := w.Repo.HeadSHA(ctx)
	if err != nil {
		return &SeedOutcome{Outcome: task.Failed, Reason: "read HEAD after applying saved patch: " + err.Error()}
	}
	if head != w.BaseSHA {
		suffix := " moved HEAD from " + shortSHA(w.BaseSHA) + " to " + shortSHA(head)
		return w.recordSeedTreeProblem(recordSeedProblem, "saved patch"+suffix, "merging saved patch onto updated base"+suffix)
	}
	changed, hits, err := w.inspectTree(ctx)
	if err != nil {
		return &SeedOutcome{Outcome: task.Failed, Reason: "inspect saved patch: " + err.Error()}
	}
	allPaths := MergeStrings(changed, extraPaths)
	if hits = MergeStrings(hits, w.matchProtected(allPaths)); len(hits) > 0 {
		scrubbed := ScrubPaths(hits)
		return w.recordSeedTreeProblem(recordSeedProblem, "saved patch touches protected paths: "+scrubbed, "merging saved patch onto updated base touched protected paths: "+scrubbed)
	}
	if links := w.findSymlinks(allPaths); len(links) > 0 {
		suffix := " adds symlinks, which the worker refuses because they can point outside the repository: " + strings.Join(links, ", ")
		return w.recordSeedTreeProblem(recordSeedProblem, "saved patch"+suffix, "merging saved patch onto updated base"+suffix)
	}
	found, err := w.SecretsAgainstSeed(ctx, allPaths, seedBaseSHA)
	if err != nil {
		return &SeedOutcome{Outcome: task.Failed, Reason: "scan saved patch for credentials: " + err.Error()}
	}
	if len(found) > 0 {
		if recordSeedProblem {
			w.SeedVerdict.Creds = found
			return &SeedOutcome{Outcome: task.NeedsHuman, Reason: "saved patch adds what looks like a credential, so it goes no further than this machine: " + strings.Join(found, "; ")}
		}
		return &SeedOutcome{Outcome: task.NeedsHuman, Reason: "merging saved patch onto updated base produced what looks like a credential, so it goes no further than this machine: " + strings.Join(found, "; ")}
	}
	return nil
}

func (w *Workspace) recordSeedTreeProblem(recordSeedProblem bool, directMsg, mergeMsg string) *SeedOutcome {
	problem := mergeMsg
	if recordSeedProblem {
		problem = directMsg
		w.SeedVerdict.Problem = problem
	}
	return &SeedOutcome{Outcome: task.NeedsHuman, Reason: problem}
}
