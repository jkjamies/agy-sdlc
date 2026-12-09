package validator

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/jkjamies/agy-sdlc/internal/platform/gitx"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
)

// Baseline holds the on-disk protected and review-held path fingerprints and
// committed symlink-alias mappings for one checkout, catching edits even when
// hidden from git behind .gitignore or reached through symlink aliases.
type Baseline struct {
	Checkout        string
	Config          repoconfig.Config
	Repo            gitx.Repo
	BaseSHA         string
	MergeSync       bool
	MergePrep       gitx.MergePrep
	SymlinkMappings []gitx.SymlinkMapping
	CaseInsensitive bool

	protected map[string]string
	held      map[string]string
}

// Capture fingerprints all hard-protected and review-held paths straight off
// disk after setup (and after any 3-way base merge).
func (b *Baseline) Capture(ctx context.Context) error {
	prot, err := Snapshot(ctx, b.Checkout, b.Config.AllProtected())
	if err != nil {
		return fmt.Errorf("fingerprint protected paths: %w", err)
	}
	held, err := SnapshotFiltered(ctx, b.Checkout, b.Config.AllHeld(), b.IsProtected)
	if err != nil {
		return fmt.Errorf("fingerprint review-held paths: %w", err)
	}
	b.protected = prot
	b.held = held
	return nil
}

// Inspect lists what changed against BaseSHA and which paths are hard-protected
// (including any review-held path altered on disk behind .gitignore where git
// cannot see it), combining git state and on-disk fingerprints.
func (b *Baseline) Inspect(ctx context.Context) (changed, protected []string, err error) {
	if changed, err = b.Repo.Changed(ctx, b.BaseSHA); err != nil {
		return nil, nil, err
	}
	now, err := Snapshot(ctx, b.Checkout, b.Config.AllProtected())
	if err != nil {
		return nil, nil, err
	}
	gitHits := b.MatchProtected(changed)
	if b.MergeSync {
		rawHits, merr := b.Repo.VerifyProtectedMerge(ctx, b.BaseSHA, b.MergePrep, b.IsProtected)
		if merr != nil {
			return nil, nil, merr
		}
		gitHits = b.MatchProtected(rawHits)
	}
	var hiddenHeld []string
	if b.held != nil {
		nowHeld, herr := SnapshotFiltered(ctx, b.Checkout, b.Config.AllHeld(), b.IsProtected)
		if herr != nil {
			return nil, nil, herr
		}
		trackedHeld := b.AllHeldAliases(changed)
		if b.MergeSync {
			mergeHeld, merr := b.Repo.VerifyHeldMerge(ctx, b.BaseSHA, b.MergePrep, b.IsHeld)
			if merr != nil {
				return nil, nil, merr
			}
			trackedHeld = mergeStrings(trackedHeld, b.AllHeldAliases(mergeHeld))
		}
		caseInsensitive := CheckoutCaseInsensitive(b.Checkout)
		for _, p := range Differences(b.held, nowHeld) {
			if !SameTrackedHeldFile(b.Checkout, p, trackedHeld, caseInsensitive) {
				hiddenHeld = append(hiddenHeld, p)
			}
		}
	}
	seen := map[string]bool{}
	for _, p := range append(append(gitHits, Differences(b.protected, now)...), hiddenHeld...) {
		if !seen[p] {
			seen[p] = true
			protected = append(protected, p)
		}
	}
	sort.Strings(protected)
	return changed, protected, nil
}

// HeldFiles returns the review-held paths touched by the agent in files (using
// VerifyHeldMerge on a 2-parent base sync so upstream base updates pass through
// unheld).
func (b *Baseline) HeldFiles(ctx context.Context, files []string) ([]string, error) {
	if b.MergeSync {
		hits, err := b.Repo.VerifyHeldMerge(ctx, b.BaseSHA, b.MergePrep, b.IsHeld)
		if err != nil {
			return nil, err
		}
		return b.MatchHeld(hits), nil
	}
	return b.MatchHeld(files), nil
}

// MatchProtected returns the paths matching any hard-protected pattern,
// expanding committed symlink aliases and failing closed on alias overflow.
func (b *Baseline) MatchProtected(paths []string) []string {
	if len(paths) == 0 {
		return nil
	}
	var expanded []string
	var overflow []string
	for _, p := range paths {
		aliases, complete := gitx.AliasesForPathBounded(p, b.SymlinkMappings, b.CaseInsensitive)
		if !complete {
			overflow = append(overflow, p)
		}
		expanded = append(expanded, aliases...)
	}
	return mergeStrings(overflow, b.Config.Protected(expanded))
}

// MatchHeld returns the non-hard-protected paths matching any review-held
// pattern across committed symlink aliases.
func (b *Baseline) MatchHeld(paths []string) []string {
	if len(paths) == 0 {
		return nil
	}
	var hits []string
	for _, p := range paths {
		aliases, complete := gitx.AliasesForPathBounded(p, b.SymlinkMappings, b.CaseInsensitive)
		if !complete || len(b.Config.Protected(aliases)) > 0 {
			continue
		}
		if direct := b.Config.Held([]string{p}); len(direct) > 0 {
			hits = append(hits, direct...)
			continue
		}
		hits = append(hits, b.Config.Held(aliases)...)
	}
	return mergeStrings(nil, hits)
}

// AllHeldAliases returns both the review-held alias names and original paths
// for any non-hard-protected path resolving to a review-held target.
func (b *Baseline) AllHeldAliases(paths []string) []string {
	if len(paths) == 0 {
		return nil
	}
	var hits []string
	for _, p := range paths {
		aliases, complete := gitx.AliasesForPathBounded(p, b.SymlinkMappings, b.CaseInsensitive)
		if !complete || len(b.Config.Protected(aliases)) > 0 {
			continue
		}
		if matched := b.Config.Held(aliases); len(matched) > 0 {
			hits = append(hits, matched...)
			hits = append(hits, p)
		}
	}
	return mergeStrings(nil, hits)
}

// IsProtected reports whether path matches any hard-protected pattern or
// alias.
func (b *Baseline) IsProtected(path string) bool {
	return len(b.MatchProtected([]string{path})) > 0
}

// IsHeld reports whether path matches any review-held pattern or alias.
func (b *Baseline) IsHeld(path string) bool {
	return len(b.MatchHeld([]string{path})) > 0
}

// DisallowedSymlinks returns changed paths (or symlinked parent segments) that
// are symlinks not already unchanged at BaseSHA or mergeBaseSHA.
func (b *Baseline) DisallowedSymlinks(ctx context.Context, changed []string, mergeBaseSHA string) ([]string, error) {
	links := Symlinks(b.Checkout, changed)
	if !b.MergeSync || mergeBaseSHA == "" || len(links) == 0 {
		return links, nil
	}
	var disallowed []string
	for _, link := range links {
		target, err := os.Readlink(filepath.Join(b.Checkout, filepath.FromSlash(link)))
		if err != nil {
			return nil, err
		}
		headTarget, headOK, err := b.Repo.SymlinkTarget(ctx, b.BaseSHA, link)
		if err != nil {
			return nil, err
		}
		if headOK && headTarget == target {
			continue
		}
		baseTarget, baseOK, err := b.Repo.SymlinkTarget(ctx, mergeBaseSHA, link)
		if err != nil {
			return nil, err
		}
		if baseOK && baseTarget == target {
			continue
		}
		disallowed = append(disallowed, link)
	}
	return disallowed, nil
}

// Secrets lists the changed files that added a credential relative to BaseSHA
// (and any extraBases), using secretscan.Baseline across all touched files so
// moving or splitting existing test fixtures does not produce false positives.
func (b *Baseline) Secrets(ctx context.Context, changed []string, extraBases ...string) ([]string, error) {
	bases := []string{b.BaseSHA}
	for _, extra := range extraBases {
		if extra != "" && !slices.Contains(bases, extra) {
			bases = append(bases, extra)
		}
	}
	var prior secretscan.Baseline
	loadedPrior := false
	var found []string
	for _, p := range changed {
		after, ok, err := readTreeFile(b.Checkout, p)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		sameBefores := make([][]byte, 0, len(bases))
		for _, sha := range bases {
			blob, err := b.Repo.Blob(ctx, sha, p)
			if err != nil {
				return nil, err
			}
			sameBefores = append(sameBefores, blob)
		}
		if len(secretscan.AddedAll(after, sameBefores...)) == 0 {
			continue
		}
		if !loadedPrior {
			for _, q := range changed {
				for _, sha := range bases {
					blob, err := b.Repo.Blob(ctx, sha, q)
					if err != nil {
						return nil, err
					}
					prior.Add(blob)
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

// Symlinks lists the changed paths (or any symlinked parent directory along
// them) that are symlinks in root.
func Symlinks(root string, changed []string) []string {
	seen := map[string]bool{}
	var links []string
	for _, p := range changed {
		for cur := filepath.ToSlash(p); cur != "" && cur != "." && cur != "/"; {
			if !seen[cur] {
				if info, err := os.Lstat(filepath.Join(root, filepath.FromSlash(cur))); err == nil && info.Mode()&fs.ModeSymlink != 0 {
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

// CheckoutCaseInsensitive reports whether checkout's filesystem folds ASCII
// path casing, checked via .git vs .GIT.
func CheckoutCaseInsensitive(checkout string) bool {
	lower, err1 := os.Lstat(filepath.Join(checkout, ".git"))
	upper, err2 := os.Lstat(filepath.Join(checkout, ".GIT"))
	if err1 != nil || err2 != nil {
		return false
	}
	return os.SameFile(lower, upper)
}

// SameTrackedHeldFile reports whether a disk-fingerprint difference at
// diffPath corresponds to an already git-tracked review-held path in tracked.
func SameTrackedHeldFile(checkout, diffPath string, tracked []string, caseInsensitive bool) bool {
	if slices.Contains(tracked, diffPath) {
		return true
	}
	diffInfo, diffErr := os.Lstat(filepath.Join(checkout, diffPath))
	for _, tp := range tracked {
		if !strings.EqualFold(tp, diffPath) {
			continue
		}
		tpInfo, tpErr := os.Lstat(filepath.Join(checkout, tp))
		if diffErr == nil && tpErr == nil && os.SameFile(diffInfo, tpInfo) {
			return true
		}
		if caseInsensitive && errors.Is(diffErr, fs.ErrNotExist) && errors.Is(tpErr, fs.ErrNotExist) {
			return true
		}
	}
	return false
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

func mergeStrings(a, b []string) []string {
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

func withoutStrings(items, exclude []string) []string {
	out := make([]string, 0, len(items))
	for _, s := range items {
		if !slices.Contains(exclude, s) {
			out = append(out, s)
		}
	}
	return out
}
