package workspace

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
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jkjamies/agy-sdlc/internal/platform/coderabbit"
	"github.com/jkjamies/agy-sdlc/internal/platform/gitx"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/worker/turn"
)

// Checkpoint holds the saved patch, failure context, and review state loaded
// from a previous attempt before a resumed run modifies the task directory.
type Checkpoint struct {
	Patch               []byte
	BaseSHA             string
	PatchVerified       bool
	Source              string
	Report              string
	CheckLog            []byte
	ReviewedFiles       map[string]string
	OpenFindings        []string
	BypassedFindings    []task.BypassedFinding
	VerifiesUsed        int
	VerifySummary       *task.VerifySummary
	VerifyPatchDigest   string
	MarkerlessConflicts map[string]gitx.MarkerlessConflict
	ConflictSeparators  map[string][]gitx.ConflictSeparator
}

// SeedVerdict records the safety inspection result on a resumed checkpoint's
// saved patch before applying or restoring it.
type SeedVerdict struct {
	Checked    bool
	Unverified bool
	Creds      []string
	Problem    string
}

// SeedOutcome describes why applying a saved checkpoint halted before the
// first agent turn.
type SeedOutcome struct {
	Outcome task.Outcome
	Reason  string
}

type seedNote struct {
	Source string `json:"source"`
	Report string `json:"report"`
}

// LoadCheckpoint reads result.json, the saved patch, prior failure context,
// and review/conflict checkpoint metadata from outDir via os.OpenRoot.
func LoadCheckpoint(outDir string, t task.Task, cfg repoconfig.Config) (Checkpoint, error) {
	root, err := os.OpenRoot(outDir)
	if err != nil {
		return Checkpoint{}, fmt.Errorf("open saved output directory: %w", err)
	}
	defer root.Close()
	rawRes, cut, err := readRootRegular(root, layout.ResultFile, MaxCheckpointResult, false)
	if err != nil {
		return Checkpoint{}, fmt.Errorf("read result.json: %w", err)
	}
	if cut {
		return Checkpoint{}, fmt.Errorf("result.json exceeds %d bytes", MaxCheckpointResult)
	}
	var prev task.Result
	if err := json.Unmarshal(rawRes, &prev); err != nil {
		return Checkpoint{}, fmt.Errorf("parse result.json: %w", err)
	}
	if !strings.EqualFold(prev.TaskID, t.ID) {
		return Checkpoint{}, fmt.Errorf("result.json is for task %q, not %q", prev.TaskID, t.ID)
	}
	patchName := slashBase(prev.Patch)
	if prev.Patch == "" || patchName == "" || patchName == "." || patchName == ".." || strings.Contains(patchName, "\\") {
		return Checkpoint{}, errors.New("last run left no saved patch")
	}
	if !prev.MatchesScope(t) {
		return Checkpoint{}, errors.New("saved patch is from an earlier repository or ticket scope")
	}
	patch, cut, err := readRootRegular(root, patchName, MaxCheckpointPatch, false)
	if err != nil {
		return Checkpoint{}, fmt.Errorf("read %s: %w", patchName, err)
	}
	if cut {
		return Checkpoint{}, fmt.Errorf("%s exceeds %d bytes", patchName, MaxCheckpointPatch)
	}
	if len(patch) == 0 {
		return Checkpoint{}, fmt.Errorf("%s is empty", patchName)
	}
	src, rep, checkLog := checkpointReport(root, prev, t, cfg)
	reviewed := sanitizeReviewedFiles(prev.ReviewedFiles)
	openFPs, recovered := checkpointOpenFindings(root, prev, t, cfg, len(reviewed) > 0)
	if !recovered {
		reviewed = nil
	}
	markerless, err := SanitizeMarkerlessConflicts(prev.MarkerlessConflicts)
	if err != nil {
		return Checkpoint{}, err
	}
	separators, err := SanitizeConflictSeparators(prev.ConflictSeparators)
	if err != nil {
		return Checkpoint{}, err
	}
	return Checkpoint{
		Patch:               patch,
		BaseSHA:             prev.BaseSHA,
		PatchVerified:       prev.PatchVerified,
		Source:              src,
		Report:              rep,
		CheckLog:            checkLog,
		ReviewedFiles:       reviewed,
		OpenFindings:        openFPs,
		BypassedFindings:    slices.Clone(prev.BypassedFindings),
		VerifiesUsed:        max(prev.VerifiesUsed, 0),
		VerifySummary:       sanitizeVerifySummary(prev.VerifySummary),
		VerifyPatchDigest:   sanitizeVerifyDigest(prev.VerifyPatchDigest),
		MarkerlessConflicts: markerless,
		ConflictSeparators:  separators,
	}, nil
}

func sanitizeVerifyDigest(raw string) string {
	s := strings.TrimSpace(raw)
	if len(s) != 64 {
		return ""
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return ""
		}
	}
	return s
}

func sanitizeVerifySummary(in *task.VerifySummary) *task.VerifySummary {
	if in == nil || strings.TrimSpace(in.Status) == "" {
		return nil
	}
	scrubField := func(s string, maxRunes int) string {
		if len(secretscan.Found(s)) > 0 {
			return "[credential withheld]"
		}
		clean := strings.ToValidUTF8(s, "")
		norm := task.ClipProgressLine(clean, utf8.RuneCountInString(clean))
		if len(secretscan.Found(norm)) > 0 {
			return "[credential withheld]"
		}
		return task.ClipProgressLine(norm, maxRunes)
	}
	out := &task.VerifySummary{
		Status:           scrubField(strings.ToLower(in.Status), 32),
		RunID:            scrubField(in.RunID, 128),
		ReportURL:        coderabbit.ValidateVerifyURL(in.ReportURL),
		Summary:          scrubField(in.Summary, 400),
		Reason:           scrubField(in.Reason, 400),
		Log:              scrubField(in.Log, 128),
		ScenariosTotal:   max(in.ScenariosTotal, 0),
		ScenariosPassed:  max(in.ScenariosPassed, 0),
		ScenariosFailed:  max(in.ScenariosFailed, 0),
		ScenariosBlocked: max(in.ScenariosBlocked, 0),
	}
	for _, b := range in.Bugs {
		if len(out.Bugs) >= 20 {
			break
		}
		out.Bugs = append(out.Bugs, task.VerifyBugSummary{
			Scenario: scrubField(b.Scenario, 120),
			Severity: scrubField(b.Severity, 32),
			Title:    scrubField(b.Title, 240),
			Detail:   scrubField(b.Detail, 400),
			Note:     scrubField(b.Note, 300),
		})
	}
	for _, b := range in.DeclinedBugs {
		if len(out.DeclinedBugs) >= 20 {
			break
		}
		out.DeclinedBugs = append(out.DeclinedBugs, task.VerifyBugSummary{
			Scenario: scrubField(b.Scenario, 120),
			Severity: scrubField(b.Severity, 32),
			Title:    scrubField(b.Title, 240),
			Detail:   scrubField(b.Detail, 400),
			Note:     scrubField(b.Note, 300),
		})
	}
	for _, bl := range in.Blockers {
		if len(out.Blockers) >= 20 {
			break
		}
		out.Blockers = append(out.Blockers, task.VerifyBlockerSummary{
			Scenario: scrubField(bl.Scenario, 120),
			Title:    scrubField(bl.Title, 240),
			Reason:   scrubField(bl.Reason, 400),
		})
	}
	return out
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
		if ctx.Err() != nil {
			return nil, nil, &SeedOutcome{Outcome: task.Failed, Reason: "canceled: " + ctx.Err().Error()}
		}
	}

	staged, stageErr := w.Repo.InspectPatch(ctx, w.BaseSHA, tmp)
	if stageErr != nil {
		if ctx.Err() != nil {
			return nil, nil, &SeedOutcome{Outcome: task.Failed, Reason: "canceled: " + ctx.Err().Error()}
		}
		v := w.InspectSeedStaticWith(ctx, w.BaseSHA, false, fetchErr != nil)
		w.SeedVerdict = v
		if len(v.Creds) > 0 {
			return nil, nil, &SeedOutcome{Outcome: task.NeedsHuman, Reason: "saved patch adds what looks like a credential, so it goes no further than this machine: " + strings.Join(v.Creds, "; ")}
		}
		if v.Problem != "" && !v.Unverified {
			return nil, nil, &SeedOutcome{Outcome: task.NeedsHuman, Reason: v.Problem}
		}
		if fetchErr != nil {
			return nil, nil, &SeedOutcome{Outcome: task.NeedsHuman, Reason: fmt.Sprintf("saved patch no longer applies cleanly to %s (and prior base %s could not be fetched: %v): %v", branch, shortSHA(w.Seed.BaseSHA), fetchErr, stageErr)}
		}
		return nil, nil, &SeedOutcome{Outcome: task.NeedsHuman, Reason: fmt.Sprintf("saved patch no longer applies cleanly to %s: %v", branch, stageErr)}
	}
	if len(staged) == 0 {
		w.SeedVerdict = SeedVerdict{Checked: true, Problem: "saved patch changes nothing"}
		return nil, nil, &SeedOutcome{Outcome: task.NeedsHuman, Reason: w.SeedVerdict.Problem}
	}
	v := w.InspectSeedWithStagedAt(ctx, w.BaseSHA, staged)
	w.SeedVerdict = v
	if len(v.Creds) > 0 {
		return nil, nil, &SeedOutcome{Outcome: task.NeedsHuman, Reason: "saved patch adds what looks like a credential, so it goes no further than this machine: " + strings.Join(v.Creds, "; ")}
	}
	if v.Problem != "" {
		return nil, nil, &SeedOutcome{Outcome: task.NeedsHuman, Reason: v.Problem}
	}

	if applyErr := w.Repo.Apply(ctx, tmp); applyErr != nil {
		if ctx.Err() != nil {
			return nil, nil, &SeedOutcome{Outcome: task.Failed, Reason: "canceled: " + ctx.Err().Error()}
		}
		return nil, nil, &SeedOutcome{Outcome: task.NeedsHuman, Reason: fmt.Sprintf("saved patch no longer applies cleanly to %s: %v", branch, applyErr)}
	}
	paths := stagedPaths(staged)
	if stop := w.VerifyAppliedSeedTree(ctx, paths, ""); stop != nil {
		return nil, nil, stop
	}
	checkPaths := MergeStrings(paths, ConflictSeparatorPaths(w.Seed.ConflictSeparators))
	markers, merr := w.Repo.ConflictMarkersWithSeparators(ctx, w.BaseSHA, "", checkPaths, w.Seed.ConflictSeparators)
	if merr != nil {
		return nil, nil, &SeedOutcome{Outcome: task.Failed, Reason: "check saved patch conflict markers: " + merr.Error()}
	}
	w.SeedConflicts = markers
	w.SeedSeparators = FilterConflictSeparators(w.Seed.ConflictSeparators, markers)
	var markerless []string
	if len(w.Seed.MarkerlessConflicts) > 0 {
		prep := gitx.MergePrep{MarkerlessConflicts: w.Seed.MarkerlessConflicts}
		var textMarkerless []string
		textMarkerless, markerless, merr = w.Repo.UnresolvedConflicts(ctx, w.BaseSHA, "", prep, MarkerlessPaths(prep.MarkerlessConflicts))
		if merr != nil {
			return nil, nil, &SeedOutcome{Outcome: task.Failed, Reason: "check saved patch markerless conflicts: " + merr.Error()}
		}
		markerless = MergeStrings(textMarkerless, markerless)
		w.SeedMarkerless = FilterMarkerless(w.Seed.MarkerlessConflicts, markerless)
	}
	seedClean := len(markers) == 0 && len(markerless) == 0
	if !seedClean {
		w.Seed.PatchVerified = false
	}
	if seedClean && w.Seed.PatchVerified && w.Seed.BaseSHA != "" && w.Seed.BaseSHA == w.BaseSHA {
		p, f, perr := w.Repo.Patch(ctx, w.BaseSHA)
		if perr != nil {
			if ctx.Err() != nil {
				return nil, nil, &SeedOutcome{Outcome: task.Failed, Reason: "canceled: " + ctx.Err().Error()}
			}
			return nil, nil, &SeedOutcome{Outcome: task.Failed, Reason: "package applied saved patch: " + perr.Error()}
		}
		if len(p) > 0 && bytes.Equal(p, w.Seed.Patch) {
			return p, f, nil
		}
		w.Seed.PatchVerified = false
	}
	return nil, nil, nil
}

// ApplySeedMerge commits Seed.Patch onto Seed.BaseSHA in a temporary index and
// performs a 3-way seed merge onto the current BaseSHA.
func (w *Workspace) ApplySeedMerge(ctx context.Context, branch, tmp string) *SeedOutcome {
	staged, seedCommitSHA, stageErr := w.Repo.CommitPatch(ctx, w.Seed.BaseSHA, tmp)
	if stageErr != nil {
		if ctx.Err() != nil {
			return &SeedOutcome{Outcome: task.Failed, Reason: "canceled: " + ctx.Err().Error()}
		}
		v := w.InspectSeedStaticAt(ctx, w.Seed.BaseSHA, false)
		w.SeedVerdict = v
		if len(v.Creds) > 0 {
			return &SeedOutcome{Outcome: task.NeedsHuman, Reason: "saved patch adds what looks like a credential, so it goes no further than this machine: " + strings.Join(v.Creds, "; ")}
		}
		if v.Problem != "" {
			return &SeedOutcome{Outcome: task.NeedsHuman, Reason: v.Problem}
		}
		return &SeedOutcome{Outcome: task.NeedsHuman, Reason: fmt.Sprintf("saved patch does not apply to its recorded base %s: %v", shortSHA(w.Seed.BaseSHA), stageErr)}
	}
	if len(staged) == 0 {
		w.SeedVerdict = SeedVerdict{Checked: true, Problem: "saved patch changes nothing"}
		return &SeedOutcome{Outcome: task.NeedsHuman, Reason: w.SeedVerdict.Problem}
	}
	v := w.InspectSeedWithStagedAt(ctx, w.Seed.BaseSHA, staged)
	w.SeedVerdict = v
	if len(v.Creds) > 0 {
		return &SeedOutcome{Outcome: task.NeedsHuman, Reason: "saved patch adds what looks like a credential, so it goes no further than this machine: " + strings.Join(v.Creds, "; ")}
	}
	if v.Problem != "" {
		return &SeedOutcome{Outcome: task.NeedsHuman, Reason: v.Problem}
	}
	prep, merr := w.PrepareSeedMerge(ctx, branch, seedCommitSHA, w.BaseSHA)
	if merr != nil {
		if ctx.Err() != nil {
			return &SeedOutcome{Outcome: task.Failed, Reason: "canceled: " + ctx.Err().Error()}
		}
		return &SeedOutcome{Outcome: task.Failed, Reason: "prepare saved patch merge: " + merr.Error()}
	}
	if len(prep.Symlinks) > 0 && w.OnSymlinksFn != nil {
		w.OnSymlinksFn(prep.Symlinks)
	}
	if len(prep.EscapingSymlinks) > 0 {
		return &SeedOutcome{Outcome: task.NeedsHuman, Reason: "repository contains committed symlinks outside the checkout: " + ScrubPaths(prep.EscapingSymlinks)}
	}
	if len(prep.ProtectedConflicts) > 0 {
		return &SeedOutcome{Outcome: task.NeedsHuman, Reason: "merging " + branch + " into saved patch conflicted on protected paths: " + ScrubPaths(w.matchProtected(prep.ProtectedConflicts))}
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
		problem := "saved patch moved HEAD from " + shortSHA(w.BaseSHA) + " to " + shortSHA(head)
		if !recordSeedProblem {
			problem = "merging saved patch onto updated base moved HEAD from " + shortSHA(w.BaseSHA) + " to " + shortSHA(head)
		}
		if recordSeedProblem {
			w.SeedVerdict.Problem = problem
		}
		return &SeedOutcome{Outcome: task.NeedsHuman, Reason: problem}
	}
	changed, hits, err := w.inspectTree(ctx)
	if err != nil {
		return &SeedOutcome{Outcome: task.Failed, Reason: "inspect saved patch: " + err.Error()}
	}
	allPaths := MergeStrings(changed, extraPaths)
	if hits = MergeStrings(hits, w.matchProtected(allPaths)); len(hits) > 0 {
		problem := "saved patch touches protected paths: " + ScrubPaths(hits)
		if !recordSeedProblem {
			problem = "merging saved patch onto updated base touched protected paths: " + ScrubPaths(hits)
		}
		if recordSeedProblem {
			w.SeedVerdict.Problem = problem
		}
		return &SeedOutcome{Outcome: task.NeedsHuman, Reason: problem}
	}
	if links := w.findSymlinks(allPaths); len(links) > 0 {
		problem := "saved patch adds symlinks, which the worker refuses because they can point outside the repository: " + strings.Join(links, ", ")
		if !recordSeedProblem {
			problem = "merging saved patch onto updated base adds symlinks, which the worker refuses because they can point outside the repository: " + strings.Join(links, ", ")
		}
		if recordSeedProblem {
			w.SeedVerdict.Problem = problem
		}
		return &SeedOutcome{Outcome: task.NeedsHuman, Reason: problem}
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

// SecretsAgainstSeed scans paths for added credentials against BaseSHA (and
// merge/seed bases when applicable).
func (w *Workspace) SecretsAgainstSeed(ctx context.Context, paths []string, seedBaseSHA string) ([]string, error) {
	var extra []string
	if w.IsMergeSync() {
		extra = append(extra, w.Task.PR.BaseSHA)
	}
	if seedBaseSHA != "" && seedBaseSHA != w.BaseSHA {
		extra = append(extra, seedBaseSHA)
	}
	if w.ScanSecretsFn != nil {
		return w.ScanSecretsFn(ctx, paths, extra...)
	}
	return w.scanSecretsAtBases(ctx, paths, extra...)
}

func (w *Workspace) scanSecretsAtBases(ctx context.Context, changed []string, extraBases ...string) ([]string, error) {
	bases := []string{w.BaseSHA}
	for _, b := range extraBases {
		if b != "" && !slices.Contains(bases, b) {
			bases = append(bases, b)
		}
	}
	var prior secretscan.Baseline
	loadedPrior := false
	var found []string
	for _, p := range changed {
		after, ok, err := readTreeFile(w.Paths.Checkout, p)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		sameBefores := make([][]byte, 0, len(bases))
		for _, sha := range bases {
			b, err := w.Repo.Blob(ctx, sha, p)
			if err != nil {
				return nil, err
			}
			sameBefores = append(sameBefores, b)
		}
		if len(secretscan.AddedAll(after, sameBefores...)) == 0 {
			continue
		}
		if !loadedPrior {
			for _, q := range changed {
				for _, sha := range bases {
					b, err := w.Repo.Blob(ctx, sha, q)
					if err != nil {
						return nil, err
					}
					prior.Add(b)
				}
			}
			loadedPrior = true
		}
		if rules := prior.Added(after, sameBefores...); len(rules) > 0 {
			found = append(found, ScrubPaths([]string{p})+" ("+strings.Join(rules, ", ")+")")
		}
	}
	return found, nil
}

func readTreeFile(root, rel string) (b []byte, ok bool, err error) {
	abs := filepath.Join(root, filepath.FromSlash(rel))
	info, err := os.Lstat(abs)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, false, nil
	case err != nil:
		return nil, false, err
	case info.Mode()&fs.ModeSymlink != 0:
		target, err := os.Readlink(abs)
		return []byte(target), err == nil, err
	case info.Mode().IsRegular():
		b, err := os.ReadFile(abs)
		return b, err == nil, err
	}
	return nil, false, nil
}

func (w *Workspace) inspectTree(ctx context.Context) ([]string, []string, error) {
	if w.InspectTreeFn != nil {
		return w.InspectTreeFn(ctx)
	}
	changed, err := w.Repo.Changed(ctx, w.BaseSHA)
	if err != nil {
		return nil, nil, err
	}
	return changed, w.matchProtected(changed), nil
}

func (w *Workspace) findSymlinks(paths []string) []string {
	if w.FindSymlinksFn != nil {
		return w.FindSymlinksFn(paths)
	}
	seen := map[string]bool{}
	var links []string
	for _, p := range paths {
		for cur := filepath.ToSlash(p); cur != "" && cur != "." && cur != "/"; {
			if !seen[cur] {
				if info, err := os.Lstat(filepath.Join(w.Paths.Checkout, filepath.FromSlash(cur))); err == nil && info.Mode()&fs.ModeSymlink != 0 {
					seen[cur] = true
					links = append(links, cur)
				}
			}
			i := strings.LastIndexByte(cur, '/')
			if i < 0 {
				break
			}
			cur = cur[:i]
		}
	}
	sort.Strings(links)
	return links
}

func (w *Workspace) seedFetchBudget() time.Duration {
	if w.SeedFetchTimeout > 0 {
		return w.SeedFetchTimeout
	}
	return DefaultSeedCheckTimeout
}

func (w *Workspace) fetchSeedForVerdict(ctx context.Context) error {
	if w.FetchSeedFn != nil {
		return w.FetchSeedFn(ctx, w.Config.CloneURL, w.Task.BaseRef, w.Seed.BaseSHA, w.BaseSHA)
	}
	return w.Repo.EnsureCommit(ctx, w.Config.CloneURL, w.Task.BaseRef, w.Seed.BaseSHA, w.BaseSHA)
}

// EnsureSeedVerdict validates Seed.Patch lazily when a resumed run ends
// non-publishably before ApplySeed evaluated the saved patch.
func (w *Workspace) EnsureSeedVerdict() SeedVerdict {
	if w.SeedVerdict.Checked {
		return w.SeedVerdict
	}
	fetchTimeout := w.seedFetchBudget()
	seedUnreachable := w.BaseSHA != "" && w.Seed.BaseSHA != "" && w.Seed.BaseSHA != w.BaseSHA
	if w.BaseSHA != "" {
		if tmp, err := WriteTempPatch(w.Paths.State, w.Seed.Patch); err == nil {
			defer os.Remove(tmp)
			if seedUnreachable {
				fetchCtx, fetchCancel := context.WithTimeout(context.Background(), fetchTimeout)
				fetchErr := w.fetchSeedForVerdict(fetchCtx)
				fetchCancel()
				if fetchErr == nil {
					seedUnreachable = false
					localCtx, localCancel := context.WithTimeout(context.Background(), DefaultSeedCheckTimeout)
					staged, serr := w.Repo.InspectPatch(localCtx, w.Seed.BaseSHA, tmp)
					if serr == nil && len(staged) > 0 {
						v := w.InspectSeedWithStagedAt(localCtx, w.Seed.BaseSHA, staged)
						localCancel()
						w.SeedVerdict = v
						return w.SeedVerdict
					}
					localCancel()
				}
			}
			localCtx, localCancel := context.WithTimeout(context.Background(), DefaultSeedCheckTimeout)
			staged, serr := w.Repo.InspectPatch(localCtx, w.BaseSHA, tmp)
			if serr == nil && len(staged) > 0 {
				v := w.InspectSeedWithStagedAt(localCtx, w.BaseSHA, staged)
				localCancel()
				w.SeedVerdict = v
				return w.SeedVerdict
			}
			localCancel()
		}
	}
	localCtx, localCancel := context.WithTimeout(context.Background(), DefaultSeedCheckTimeout)
	defer localCancel()
	w.SeedVerdict = w.InspectSeedStaticWith(localCtx, w.BaseSHA, false, seedUnreachable)
	return w.SeedVerdict
}

// InspectSeedWithStagedAt checks staged patch entries against baseSHA for
// symlinks, submodules, protected paths, and added credentials.
func (w *Workspace) InspectSeedWithStagedAt(ctx context.Context, baseSHA string, staged []gitx.PatchFile) SeedVerdict {
	v := w.InspectSeedStaticAt(ctx, baseSHA, true)
	var paths, links, submodules, unverifiedStaged []string
	credRules := map[string][]string{}
	for _, entry := range v.Creds {
		credRules[entry] = nil
	}
	var creds []string
	creds = append(creds, v.Creds...)
	blobReadFailed := false
	var prior secretscan.Baseline
	loadedPrior := false
	for _, f := range staged {
		paths = append(paths, f.Path)
		if f.Mode == "120000" {
			links = append(links, f.Path)
		}
		if f.Mode == "160000" || f.OldMode == "160000" {
			submodules = append(submodules, f.Path)
		}
		if f.Status == 'D' || f.Mode == "160000" {
			continue
		}
		before, err := w.blobAt(ctx, baseSHA, f.Path)
		if err != nil {
			blobReadFailed = true
			if len(secretscan.Added(nil, f.After)) > 0 {
				unverifiedStaged = append(unverifiedStaged, f.Path)
			}
			continue
		}
		rules := secretscan.Added(before, f.After)
		if len(rules) > 0 {
			if !loadedPrior {
				for _, df := range staged {
					if df.OldMode == "160000" {
						continue
					}
					b, derr := w.blobAt(ctx, baseSHA, df.Path)
					if derr != nil {
						blobReadFailed = true
						continue
					}
					prior.Add(b)
				}
				loadedPrior = true
			}
			rules = prior.Added(f.After, before)
		}
		if len(rules) > 0 {
			entry := ScrubPaths([]string{f.Path}) + " (" + strings.Join(rules, ", ") + ")"
			if _, dup := credRules[entry]; !dup {
				credRules[entry] = rules
				creds = append(creds, entry)
			}
		}
	}
	sort.Strings(creds)
	v.Creds = creds
	if len(creds) > 0 && v.Unverified {
		v.Unverified = false
	}
	if v.Problem == "" || v.Unverified {
		switch {
		case len(links) > 0:
			v.Problem = "saved patch adds symlinks, which the worker refuses because they can point outside the repository: " + strings.Join(MergeStrings(nil, links), ", ")
			v.Unverified = false
		case len(submodules) > 0:
			v.Problem = "saved patch touches submodules: " + strings.Join(MergeStrings(nil, submodules), ", ")
			v.Unverified = false
		default:
			if hits := w.matchProtected(paths); len(hits) > 0 {
				v.Problem = "saved patch touches protected paths: " + ScrubPaths(hits)
				v.Unverified = false
			} else if v.Problem == "" && blobReadFailed && len(unverifiedStaged) > 0 && len(creds) == 0 {
				v.Problem = "saved patch files could not be verified against the base commit: " + strings.Join(MergeStrings(nil, unverifiedStaged), ", ")
				v.Unverified = true
			}
		}
	}
	return v
}

// InspectSeedStatic runs static diff inspection on Seed.Patch against BaseSHA.
func (w *Workspace) InspectSeedStatic(ctx context.Context, allowBinary bool) SeedVerdict {
	return w.InspectSeedStaticAt(ctx, w.BaseSHA, allowBinary)
}

// InspectSeedStaticAt runs static diff inspection on Seed.Patch against
// baseSHA.
func (w *Workspace) InspectSeedStaticAt(ctx context.Context, baseSHA string, allowBinary bool) SeedVerdict {
	return w.InspectSeedStaticWith(ctx, baseSHA, allowBinary, false)
}

// InspectSeedStaticWith parses Seed.Patch and verifies paths, modes, binary
// hunks, and added credentials against baseSHA when reachable.
func (w *Workspace) InspectSeedStaticWith(ctx context.Context, baseSHA string, allowBinary, seedUnreachable bool) SeedVerdict {
	preamble, sections, err := ParsePatch(w.Seed.Patch)
	if err != nil {
		return SeedVerdict{Checked: true, Problem: err.Error()}
	}
	var creds, paths, links, submodules, binary, unverifiedCtx []string
	if rules := secretscan.Found(preamble); len(rules) > 0 {
		creds = append(creds, "patch header ("+strings.Join(rules, ", ")+")")
	}
	blobReadFailed := false
	secBefores := make([][]byte, len(sections))
	secAuth := make([]bool, len(sections))
	var priorBase secretscan.Baseline
	for i, sec := range sections {
		before, berr := w.blobAt(ctx, baseSHA, sec.OldPath)
		if berr != nil {
			before = nil
			blobReadFailed = true
		}
		secBefores[i] = before
		secAuth[i] = baseSHA != "" && berr == nil && !seedUnreachable
		if secAuth[i] {
			priorBase.Add(before)
		}
	}
	for i, sec := range sections {
		paths = append(paths, sec.Paths...)
		label := sec.NewPath
		if label == "" {
			label = sec.OldPath
		}
		if sec.HasSymlink {
			links = append(links, label)
		}
		if sec.HasSubmodule {
			submodules = append(submodules, label)
		}
		if sec.HasBinary {
			binary = append(binary, label)
		}
		before := secBefores[i]
		authoritative := secAuth[i]
		var secRules []string
		secRules = append(secRules, secretscan.Added(before, []byte(sec.Headers))...)
		if authoritative {
			secRules = append(secRules, priorBase.Added(sec.BeforeHunk, before)...)
			secRules = append(secRules, priorBase.Added(sec.AfterHunk, before)...)
		} else {
			secRules = append(secRules, secretscan.Added(before, sec.PlusHunk)...)
			secRules = append(secRules, secretscan.Added(before, sec.MinusHunk)...)
			secRules = append(secRules, secretscan.AddedAll(sec.BeforeHunk, before, sec.ContextHunk)...)
			secRules = append(secRules, secretscan.AddedAll(sec.AfterHunk, before, sec.ContextHunk)...)
			if len(secretscan.Added(before, sec.ContextHunk)) > 0 {
				unverifiedCtx = append(unverifiedCtx, label)
			}
		}
		if merged := MergeStrings(nil, secRules); len(merged) > 0 {
			creds = append(creds, ScrubPaths([]string{label})+" ("+strings.Join(merged, ", ")+")")
		}
	}
	creds = MergeStrings(nil, creds)
	var problem string
	unverified := false
	switch {
	case len(links) > 0:
		problem = "saved patch adds symlinks, which the worker refuses because they can point outside the repository: " + strings.Join(MergeStrings(nil, links), ", ")
	case len(submodules) > 0:
		problem = "saved patch touches submodules: " + strings.Join(MergeStrings(nil, submodules), ", ")
	default:
		if hits := w.matchProtected(MergeStrings(nil, paths)); len(hits) > 0 {
			problem = "saved patch touches protected paths: " + ScrubPaths(hits)
		} else if !allowBinary && len(binary) > 0 {
			problem = "saved patch contains binary hunks that could not be verified against the base commit: " + strings.Join(MergeStrings(nil, binary), ", ")
			unverified = (baseSHA == "" || seedUnreachable || blobReadFailed) && len(creds) == 0
		} else if len(unverifiedCtx) > 0 && len(creds) == 0 {
			problem = "saved patch context lines could not be verified against the base commit: " + strings.Join(MergeStrings(nil, unverifiedCtx), ", ")
			unverified = true
		}
	}
	return SeedVerdict{Checked: true, Unverified: unverified, Creds: creds, Problem: problem}
}

// WriteSeedNotes preserves the checkpoint failure note and optional check log
// under Paths.Out/logs when neither contains a credential match.
func (w *Workspace) WriteSeedNotes() error {
	if w.Seed.Report == "" || len(secretscan.Found(w.Seed.Report)) > 0 {
		return nil
	}
	if raw, err := json.Marshal(seedNote{Source: w.Seed.Source, Report: w.Seed.Report}); err == nil {
		if err := WriteAtomic(filepath.Join(w.Paths.Out, layout.LogsDir, "seed.json"), append(raw, '\n')); err != nil {
			return err
		}
	}
	if len(w.Seed.CheckLog) > 0 && len(secretscan.Found(string(w.Seed.CheckLog))) == 0 {
		if err := WriteAtomic(filepath.Join(w.Paths.Out, layout.LogsDir, "seed-check.log"), w.Seed.CheckLog); err != nil {
			return err
		}
	}
	return nil
}

func (w *Workspace) blobAt(ctx context.Context, rev, relPath string) ([]byte, error) {
	if rev == "" || relPath == "" {
		return nil, nil
	}
	return w.Repo.Blob(ctx, rev, relPath)
}

func stagedPaths(staged []gitx.PatchFile) []string {
	paths := make([]string, 0, len(staged))
	for _, f := range staged {
		paths = append(paths, f.Path)
	}
	return paths
}

// SanitizeMarkerlessConflicts validates and converts serialized markerless
// conflict entries from a checkpoint result, rejecting maps over
// MaxReviewedFiles.
func SanitizeMarkerlessConflicts(raw map[string]task.MarkerlessConflict) (map[string]gitx.MarkerlessConflict, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	out := make(map[string]gitx.MarkerlessConflict, len(raw))
	for p, mc := range raw {
		if !validMarkerlessPath(p) || (mc.PrepEntry == "" && mc.HeadOID == "") {
			continue
		}
		out[p] = gitx.MarkerlessConflict{PrepEntry: mc.PrepEntry, HeadOID: mc.HeadOID}
	}
	if len(out) == 0 {
		return nil, nil
	}
	if len(out) > MaxReviewedFiles {
		return nil, fmt.Errorf("markerless conflict metadata has %d entries, exceeding limit %d", len(out), MaxReviewedFiles)
	}
	return out, nil
}

func validMarkerlessPath(p string) bool {
	return fs.ValidPath(p) && p != "." && !strings.Contains(p, "\\") && !strings.ContainsRune(p, '\x00')
}

// ToTaskMarkerless converts gitx markerless conflict metadata to its task
// serialization form, dropping invalid entries.
func ToTaskMarkerless(src map[string]gitx.MarkerlessConflict) map[string]task.MarkerlessConflict {
	if len(src) == 0 {
		return nil
	}
	out := make(map[string]task.MarkerlessConflict, len(src))
	for p, mc := range src {
		if !validMarkerlessPath(p) || (mc.PrepEntry == "" && mc.HeadOID == "") {
			continue
		}
		out[p] = task.MarkerlessConflict{PrepEntry: mc.PrepEntry, HeadOID: mc.HeadOID}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// FilterMarkerless retains only the entries of src whose path appears in keep.
func FilterMarkerless(src map[string]gitx.MarkerlessConflict, keep []string) map[string]gitx.MarkerlessConflict {
	if len(src) == 0 || len(keep) == 0 {
		return nil
	}
	out := make(map[string]gitx.MarkerlessConflict, len(keep))
	for _, p := range keep {
		if mc, ok := src[p]; ok {
			out[p] = mc
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// MarkerlessPaths returns the sorted keys of src.
func MarkerlessPaths(src map[string]gitx.MarkerlessConflict) []string {
	if len(src) == 0 {
		return nil
	}
	out := make([]string, 0, len(src))
	for p := range src {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

// SanitizeConflictSeparators validates and converts serialized conflict
// separator baselines from a checkpoint result, rejecting maps over
// MaxReviewedFiles or entries with invalid bounds, duplicate marker widths, or
// malformed digests.
func SanitizeConflictSeparators(raw map[string][]task.ConflictSeparator) (map[string][]gitx.ConflictSeparator, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	if len(raw) > MaxReviewedFiles {
		return nil, fmt.Errorf("conflict separator metadata has %d entries, exceeding limit %d", len(raw), MaxReviewedFiles)
	}
	out := make(map[string][]gitx.ConflictSeparator, len(raw))
	for p, list := range raw {
		if !validMarkerlessPath(p) || len(list) == 0 {
			continue
		}
		if len(list) > MaxConflictSeparatorWidths {
			return nil, fmt.Errorf("conflict separator metadata for %q has %d widths, exceeding limit %d", p, len(list), MaxConflictSeparatorWidths)
		}
		seenWidth := make(map[int]bool, len(list))
		specs := make([]gitx.ConflictSeparator, 0, len(list))
		for _, cs := range list {
			if cs.MarkerSize < 0 || cs.MaxParentLines < 0 {
				return nil, fmt.Errorf("conflict separator metadata for %q has negative count", p)
			}
			width := cs.MarkerSize
			if width == 0 {
				width = 7
			}
			if seenWidth[width] {
				return nil, fmt.Errorf("conflict separator metadata for %q has duplicate marker width %d", p, width)
			}
			seenWidth[width] = true
			if len(cs.Hunks) > MaxConflictSeparatorContexts || len(cs.Parents) > MaxConflictSeparatorContexts {
				return nil, fmt.Errorf("conflict separator metadata for %q exceeds context limit %d", p, MaxConflictSeparatorContexts)
			}
			hunks, err := sanitizeSeparatorContexts(cs.Hunks)
			if err != nil {
				return nil, fmt.Errorf("conflict separator metadata for %q: %w", p, err)
			}
			parents, err := sanitizeSeparatorContexts(cs.Parents)
			if err != nil {
				return nil, fmt.Errorf("conflict separator metadata for %q: %w", p, err)
			}
			specs = append(specs, gitx.NewHashedConflictSeparator(width, cs.MaxParentLines, hunks, parents))
		}
		sort.Slice(specs, func(i, j int) bool { return specs[i].MarkerSize < specs[j].MarkerSize })
		out[p] = specs
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

func sanitizeSeparatorContexts(raw []task.SeparatorContext) ([]gitx.SeparatorContext, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	out := make([]gitx.SeparatorContext, len(raw))
	for i, sc := range raw {
		if !validSeparatorHash(sc.Before, sc.HasBefore) || !validSeparatorHash(sc.After, sc.HasAfter) {
			return nil, errors.New("invalid separator context digest")
		}
		out[i] = gitx.SeparatorContext{
			Before:    sc.Before,
			HasBefore: sc.HasBefore,
			After:     sc.After,
			HasAfter:  sc.HasAfter,
		}
	}
	return out, nil
}

func validSeparatorHash(s string, present bool) bool {
	if !present {
		return s == ""
	}
	if s == "" {
		return true
	}
	if len(s) != 64 {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

// ToTaskConflictSeparators converts gitx conflict separator baselines to their
// hashed task serialization form, dropping invalid paths while preserving all
// width baselines and separator contexts intact.
func ToTaskConflictSeparators(src map[string][]gitx.ConflictSeparator) map[string][]task.ConflictSeparator {
	if len(src) == 0 {
		return nil
	}
	out := make(map[string][]task.ConflictSeparator, len(src))
	for p, specs := range src {
		if !validMarkerlessPath(p) || len(specs) == 0 {
			continue
		}
		combined := gitx.CombineConflictSeparators(specs, nil)
		converted := make([]task.ConflictSeparator, len(combined))
		for i, hashed := range combined {
			converted[i] = task.ConflictSeparator{
				MarkerSize:     hashed.MarkerSize,
				MaxParentLines: hashed.MaxParentLines,
				Hunks:          toTaskSeparatorContexts(hashed.Hunks),
				Parents:        toTaskSeparatorContexts(hashed.Parents),
			}
		}
		out[p] = converted
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func toTaskSeparatorContexts(src []gitx.SeparatorContext) []task.SeparatorContext {
	if len(src) == 0 {
		return nil
	}
	out := make([]task.SeparatorContext, len(src))
	for i, sc := range src {
		out[i] = task.SeparatorContext{
			Before:    sc.Before,
			HasBefore: sc.HasBefore,
			After:     sc.After,
			HasAfter:  sc.HasAfter,
		}
	}
	return out
}

// FilterConflictSeparators retains only the entries of src whose path appears
// in keep.
func FilterConflictSeparators(src map[string][]gitx.ConflictSeparator, keep []string) map[string][]gitx.ConflictSeparator {
	if len(src) == 0 || len(keep) == 0 {
		return nil
	}
	out := make(map[string][]gitx.ConflictSeparator, len(keep))
	for _, p := range keep {
		if specs := src[p]; len(specs) > 0 {
			out[p] = specs
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// ConflictSeparatorPaths returns the sorted keys of src.
func ConflictSeparatorPaths(src map[string][]gitx.ConflictSeparator) []string {
	if len(src) == 0 {
		return nil
	}
	out := make([]string, 0, len(src))
	for p, specs := range src {
		if len(specs) > 0 {
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out
}

// WithoutStrings returns items with any element in exclude removed.
func WithoutStrings(items, exclude []string) []string {
	out := make([]string, 0, len(items))
	for _, s := range items {
		if !slices.Contains(exclude, s) {
			out = append(out, s)
		}
	}
	return out
}

// MergeStrings returns the sorted, deduplicated union of non-empty strings
// from a and b.
func MergeStrings(a, b []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range append(append([]string{}, a...), b...) {
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}

// ScrubPaths formats paths for error messages, replacing any path that matches
// a credential rule with a rule-only placeholder.
func ScrubPaths(paths []string) string {
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		if rules := secretscan.Found(p); len(rules) > 0 {
			out = append(out, "withheld ("+strings.Join(rules, ", ")+")")
			continue
		}
		out = append(out, p)
	}
	return strings.Join(out, ", ")
}

func shortSHA(sha string) string {
	if len(sha) > 8 {
		return sha[:8]
	}
	return sha
}

func sanitizeReviewedFiles(raw map[string]string) map[string]string {
	if len(raw) == 0 {
		return nil
	}
	out := make(map[string]string, len(raw))
	for rawPath, digest := range raw {
		norm := coderabbit.NormalizedPath(rawPath)
		if norm == "" || digest == "" {
			continue
		}
		out[norm] = digest
	}
	if len(out) == 0 || len(out) > MaxReviewedFiles {
		return nil
	}
	return out
}

func checkpointOpenFindings(root *os.Root, prev task.Result, t task.Task, cfg repoconfig.Config, hasReviewed bool) ([]string, bool) {
	var out []string
	seen := map[string]bool{}
	add := func(fp string) {
		if fp != "" && !seen[fp] {
			seen[fp] = true
			out = append(out, fp)
		}
	}
	if len(prev.OpenFindings) > 0 {
		for _, fp := range prev.OpenFindings {
			add(fp)
		}
		if len(out) == 0 {
			return nil, !hasReviewed
		}
		sort.Strings(out)
		return out, true
	}
	if !hasReviewed {
		return nil, true
	}
	for i := len(prev.Rounds) - 1; i >= 0; i-- {
		rev := prev.Rounds[i].Review
		if rev == nil {
			continue
		}
		if rev.Incomplete != "" || rev.Log == "" {
			return nil, false
		}
		revBase := slashBase(rev.Log)
		if revBase == "" || revBase == "." || revBase == ".." || strings.Contains(revBase, "\\") {
			return nil, false
		}
		rawRev, cut, err := readRootRegular(root, layout.LogsDir+"/"+revBase, MaxCheckpointReview, false)
		if err != nil || cut {
			return nil, false
		}
		parsed := coderabbit.Parse(rawRev)
		if parsed.Incomplete() != "" {
			return nil, false
		}
		blocking := parsed.Blocking(cfg.Blocking)
		minors := parsed.Minor()
		minorThreshold := t.Budget.Minors()
		if len(blocking) == 0 && (minorThreshold == 0 || len(minors) < minorThreshold) {
			return nil, true
		}
		for _, f := range append(slices.Clone(blocking), minors...) {
			add(f.Fingerprint())
		}
		if len(out) == 0 {
			return nil, false
		}
		sort.Strings(out)
		return out, true
	}
	return nil, false
}

const checkpointVerifiedPrefix = "Patch verification status (patch_verified="

func roundPassedChecks(rd task.Round) bool {
	if len(rd.Checks) == 0 {
		return false
	}
	for _, c := range rd.Checks {
		if !c.OK {
			return false
		}
	}
	return true
}

func withCheckpointVerification(report string, verified bool) string {
	header := checkpointVerifiedPrefix + "false): the saved patch has not passed repository checks yet."
	if verified {
		header = checkpointVerifiedPrefix + "true): the saved patch passed repository checks in the previous run."
	}
	body := strings.TrimSpace(report)
	if strings.HasPrefix(body, checkpointVerifiedPrefix) {
		if idx := strings.Index(body, "\n"); idx >= 0 {
			body = strings.TrimSpace(body[idx+1:])
		} else {
			body = ""
		}
	}
	if body == "" {
		return header
	}
	return header + "\n\n" + body
}

func checkpointReport(root *os.Root, prev task.Result, t task.Task, cfg repoconfig.Config) (source, report string, checkLog []byte) {
	interruptedNote := ""
	if len(prev.Rounds) > 0 && prev.Outcome == task.Failed && strings.TrimSpace(prev.Reason) != "" {
		interruptedNote = " A later round stopped before re-verifying (" + strings.TrimSpace(prev.Reason) + ")."
	}
	supersededChecks := false
	supersededReviews := false
	for i := len(prev.Rounds) - 1; i >= 0; i-- {
		rd := prev.Rounds[i]
		if !supersededChecks {
			for _, c := range rd.Checks {
				if c.OK {
					continue
				}
				label := c.Name
				for _, ch := range cfg.Checks {
					if ch.Name == c.Name && len(ch.Command) > 0 {
						label = strings.Join(ch.Command, " ")
						break
					}
				}
				note := ""
				if i < len(prev.Rounds)-1 {
					note = interruptedNote
				}
				logBase := slashBase(c.Log)
				if logBase != "" && logBase != "." && logBase != ".." && !strings.Contains(logBase, "\\") {
					if bounded, overMax, withheld, err := readBoundedRootRegular(root, layout.LogsDir+"/"+logBase, MaxStagedLog); err == nil && len(bounded) > 0 {
						clean := redactLogCredentials(string(bounded))
						tail := clean
						if !withheld && (overMax || len(clean) > MaxCheckpointTail) {
							tail = trailingLogTail(clean, MaxCheckpointTail)
							checkLog = []byte(clean)
						}
						return "A repository check", withCheckpointVerification(fmt.Sprintf("The check `%s` failed.%s The end of its output:\n%s", label, note, tail), prev.PatchVerified), checkLog
					}
				}
				return "A repository check", withCheckpointVerification(fmt.Sprintf("The check `%s` failed.%s", label, note), prev.PatchVerified), nil
			}
		}
		if !supersededReviews && rd.Review != nil {
			if rd.Review.Clean {
				supersededReviews = true
			} else if rd.Review.Log != "" {
				revBase := slashBase(rd.Review.Log)
				if revBase != "" && revBase != "." && revBase != ".." && !strings.Contains(revBase, "\\") {
					if rawRev, cut, err := readRootRegular(root, layout.LogsDir+"/"+revBase, MaxCheckpointReview, false); err == nil && !cut {
						parsed := coderabbit.Parse(rawRev)
						if parsed.Incomplete() == "" {
							blocking := parsed.Blocking(cfg.Blocking)
							minors := parsed.Minor()
							minorThreshold := t.Budget.Minors()
							if len(blocking) > 0 || (minorThreshold > 0 && len(minors) >= minorThreshold) {
								findings := formatCheckpointFindings(append(slices.Clone(blocking), minors...))
								if i < len(prev.Rounds)-1 && interruptedNote != "" {
									findings = strings.TrimSpace(interruptedNote) + "\n\n" + findings
								}
								return "CodeRabbit's review", withCheckpointVerification(findings, prev.PatchVerified), nil
							}
							supersededReviews = true
						}
					}
				}
			}
		}
		if roundPassedChecks(rd) {
			supersededChecks = true
		}
		if supersededChecks && supersededReviews {
			break
		}
	}
	if !supersededChecks || !supersededReviews {
		if rawSeed, cut, err := readRootRegular(root, layout.LogsDir+"/seed.json", MaxSeedNote, false); err == nil && !cut {
			var note seedNote
			if json.Unmarshal(rawSeed, &note) == nil && strings.TrimSpace(note.Report) != "" {
				switch note.Source {
				case "A repository check", "CodeRabbit's review", "The previous run":
				default:
					note.Source = "The previous run"
				}
				skipSeed := (note.Source == "A repository check" && supersededChecks) || (note.Source == "CodeRabbit's review" && supersededReviews) || (note.Source == "The previous run" && (supersededChecks || supersededReviews))
				if !skipSeed {
					var seedLog []byte
					if rawSeedLog, _, withheld, serr := readBoundedRootRegular(root, layout.LogsDir+"/seed-check.log", MaxStagedLog); serr == nil && len(rawSeedLog) > 0 && !withheld {
						seedLog = rawSeedLog
					}
					return note.Source, withCheckpointVerification(note.Report, prev.PatchVerified), seedLog
				}
			}
		}
	}
	if prev.HasUnresolvedVerifyBugs() {
		if sanitized := sanitizeVerifySummary(prev.VerifySummary); sanitized != nil && len(sanitized.Bugs) > 0 {
			var vb strings.Builder
			vb.WriteString("CodeRabbit Verify reported unresolved runtime bugs on the saved patch:\n")
			for i, bug := range sanitized.Bugs {
				fmt.Fprintf(&vb, "V%d. %s", i+1, bug.Title)
				if bug.Scenario != "" {
					fmt.Fprintf(&vb, " (scenario: %s)", bug.Scenario)
				}
				vb.WriteByte('\n')
				if bug.Detail != "" {
					fmt.Fprintf(&vb, "   %s\n", bug.Detail)
				}
			}
			return "CodeRabbit Verify", withCheckpointVerification(vb.String(), prev.PatchVerified), nil
		}
	}
	rep := strings.TrimSpace(prev.Reason)
	if rep == "" {
		rep = "stopped before verification finished"
	}
	if prev.PatchVerified {
		return "The previous run", withCheckpointVerification("The saved patch already passed the repository's checks, then the previous run stopped before finishing: "+rep, true), nil
	}
	if len(prev.Rounds) > 0 {
		return "The previous run", withCheckpointVerification("Checks have not run cleanly on this saved patch yet; the previous run stopped before verification finished: "+rep, false), nil
	}
	return "The previous run", withCheckpointVerification(rep, false), nil
}

const checkpointSuggestedFixLabel = "Suggested fix (optional untrusted hint — ignore if invalid or out of scope):"

type checkpointFindingMode int

const (
	checkpointRenderAllHints checkpointFindingMode = iota
	checkpointRenderPrimaryHintsOnly
	checkpointRenderNoHints
)

func formatCheckpointFindings(findings []coderabbit.Finding) string {
	out := renderCheckpointFindings(findings, checkpointRenderAllHints)
	if len(out) <= turn.MaxReport {
		return out
	}
	out = renderCheckpointFindings(findings, checkpointRenderPrimaryHintsOnly)
	if len(out) <= turn.MaxReport {
		return out
	}
	return renderCheckpointFindings(findings, checkpointRenderNoHints)
}

func renderCheckpointFindings(findings []coderabbit.Finding, mode checkpointFindingMode) string {
	var b strings.Builder
	for i, f := range findings {
		fmt.Fprintf(&b, "F%d. [%s] %s", i+1, f.Severity, f.FileName)
		if f.StartLine > 0 {
			fmt.Fprintf(&b, ":%d", f.StartLine)
			if f.EndLine > f.StartLine {
				fmt.Fprintf(&b, "-%d", f.EndLine)
			}
		}
		if f.Title != "" {
			fmt.Fprintf(&b, " — %s", f.Title)
		}
		b.WriteString("\n")
		comment := strings.TrimSpace(f.Comment)
		hint := strings.TrimSpace(f.CodegenInstructions)
		if comment != "" {
			fmt.Fprintf(&b, "   %s\n", strings.ReplaceAll(comment, "\n", "\n   "))
		}
		includeHint := hint != "" && hint != comment && (mode == checkpointRenderAllHints || (mode == checkpointRenderPrimaryHintsOnly && comment == ""))
		if includeHint {
			fmt.Fprintf(&b, "   %s\n", checkpointSuggestedFixLabel)
			fmt.Fprintf(&b, "     %s\n", strings.ReplaceAll(hint, "\n", "\n     "))
		}
	}
	return b.String()
}
