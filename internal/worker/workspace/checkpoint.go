package workspace

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"

	"github.com/jkjamies/agy-sdlc/internal/platform/gitx"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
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
	BypassedFindings    []task.BypassedFinding
	MarkerlessConflicts map[string]gitx.MarkerlessConflict
	ConflictSeparators  map[string][]gitx.ConflictSeparator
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
	patchName, ok := validCheckpointFileName(prev.Patch)
	if !ok {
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
		BypassedFindings:    slices.Clone(prev.BypassedFindings),
		MarkerlessConflicts: markerless,
		ConflictSeparators:  separators,
	}, nil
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

func validCheckpointFileName(raw string) (string, bool) {
	if raw == "" {
		return "", false
	}
	base := slashBase(raw)
	if base == "" || base == "." || base == ".." || strings.Contains(base, "\\") {
		return "", false
	}
	return base, true
}

func openRootRegular(root *os.Root, name string) (*os.File, fs.FileInfo, error) {
	info, err := root.Lstat(name)
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("%s is not a regular file", name)
	}
	f, err := openVerifiedRegular(root, name, info)
	if err != nil {
		return nil, nil, err
	}
	return f, info, nil
}

func openVerifiedRegular(root *os.Root, name string, info fs.FileInfo) (*os.File, error) {
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	got, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	if !got.Mode().IsRegular() {
		_ = f.Close()
		return nil, fmt.Errorf("%s is not a regular file", name)
	}
	if !os.SameFile(info, got) {
		_ = f.Close()
		return nil, errors.New(name + " changed while it was read")
	}
	return f, nil
}

func readRootRegular(root *os.Root, name string, limit int64, tail bool) ([]byte, bool, error) {
	f, info, err := openRootRegular(root, name)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	size := info.Size()
	if got, serr := f.Stat(); serr == nil {
		size = got.Size()
	}
	cut := size > limit
	if cut && !tail {
		return nil, true, nil
	}
	if cut && tail {
		if _, err := f.Seek(size-limit, io.SeekStart); err != nil {
			return nil, false, err
		}
	}
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, false, err
	}
	if int64(len(b)) > limit {
		return b[:limit], true, nil
	}
	return b, cut, nil
}

func readRegularInRoot(root *os.Root, name string, limit int64) ([]byte, bool) {
	info, err := root.Lstat(name)
	if err != nil || !info.Mode().IsRegular() {
		return nil, false
	}
	return readRegularInRootVerified(root, name, info, limit)
}

func readRegularInRootVerified(root *os.Root, name string, info fs.FileInfo, limit int64) ([]byte, bool) {
	f, err := openVerifiedRegular(root, name, info)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, limit))
	if err != nil {
		return nil, false
	}
	return b, true
}

// SanitizeMarkerlessConflicts validates and converts serialized markerless
// conflict entries from a checkpoint result, rejecting maps over
// MaxCheckpointEntries.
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
	if len(out) > MaxCheckpointEntries {
		return nil, fmt.Errorf("markerless conflict metadata has %d entries, exceeding limit %d", len(out), MaxCheckpointEntries)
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
// MaxCheckpointEntries or entries with invalid bounds, duplicate marker widths, or
// malformed digests.
func SanitizeConflictSeparators(raw map[string][]task.ConflictSeparator) (map[string][]gitx.ConflictSeparator, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	if len(raw) > MaxCheckpointEntries {
		return nil, fmt.Errorf("conflict separator metadata has %d entries, exceeding limit %d", len(raw), MaxCheckpointEntries)
	}
	out := make(map[string][]gitx.ConflictSeparator, len(raw))
	for p, list := range raw {
		if !validMarkerlessPath(p) || len(list) == 0 {
			continue
		}
		specs, err := sanitizePathConflictSeparators(p, list)
		if err != nil {
			return nil, err
		}
		out[p] = specs
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

func sanitizePathConflictSeparators(p string, list []task.ConflictSeparator) ([]gitx.ConflictSeparator, error) {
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
	return specs, nil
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
// a credential rule with a rule-only placeholder and escaping control
// characters and newlines.
func ScrubPaths(paths []string) string {
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		if rules := secretscan.Found(p); len(rules) > 0 {
			out = append(out, "withheld ("+strings.Join(rules, ", ")+")")
			continue
		}
		out = append(out, gitx.EscapePath(p))
	}
	return strings.Join(out, ", ")
}

func shortSHA(sha string) string {
	if len(sha) > 8 {
		return sha[:8]
	}
	return sha
}
