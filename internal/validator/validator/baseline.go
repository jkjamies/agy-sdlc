package validator

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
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
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

const (
	maxSnapshotVisits      = 100_000
	maxCheckoutSymlinkHops = 40
	dirReadBatchSize       = 256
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

// Snapshot fingerprints every file matching patterns straight off disk under
// root using os.OpenRoot, resolving confined symlink ancestors and targets.
func Snapshot(ctx context.Context, root string, patterns []string) (map[string]string, error) {
	return snapshotFilteredWithContext(ctx, root, patterns, nil, maxSnapshotVisits)
}

// SnapshotFiltered fingerprints every file matching patterns under root except
// logical paths where skip returns true.
func SnapshotFiltered(ctx context.Context, root string, patterns []string, skip func(string) bool) (map[string]string, error) {
	return snapshotFilteredWithContext(ctx, root, patterns, skip, maxSnapshotVisits)
}

func consumeSnapshotVisit(ctx context.Context, budget *int, maxVisits int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if *budget <= 0 {
		return fmt.Errorf("protected-path snapshot exceeded %d visited entries", maxVisits)
	}
	*budget--
	return nil
}

func snapshotFilteredWithContext(ctx context.Context, root string, patterns []string, skip func(string) bool, maxVisits int) (map[string]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	fp := map[string]string{}
	osRoot, err := os.OpenRoot(root)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return fp, nil
		}
		return nil, err
	}
	defer osRoot.Close()
	rootInfo, err := osRoot.Lstat(".")
	if err != nil {
		return nil, err
	}
	remaining := maxVisits
	addAt := func(logicalRel, physRel string) error {
		if err := consumeSnapshotVisit(ctx, &remaining, maxVisits); err != nil {
			return err
		}
		logicalRel = filepath.ToSlash(logicalRel)
		if skip != nil && skip(logicalRel) {
			return nil
		}
		info, err := osRoot.Lstat(physRel)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		switch {
		case info.Mode()&fs.ModeSymlink != 0:
			target, err := osRoot.Readlink(physRel)
			if err != nil {
				return err
			}
			val := "link:" + target
			resolvedRel, tInfo, ok := evalRelInRoot(osRoot, physRel, 0)
			if !ok {
				val += "->out"
			} else if tInfo.Mode().IsRegular() {
				sum, rerr := hashRegularInRoot(osRoot, resolvedRel, tInfo)
				if rerr != nil {
					return rerr
				}
				val += "->" + regularFileTag(tInfo) + ":" + sum
			} else if tInfo.IsDir() {
				val += "->dir"
			}
			fp[logicalRel] = val
		case info.Mode().IsRegular():
			sum, err := hashRegularInRoot(osRoot, physRel, info)
			if err != nil {
				return err
			}
			fp[logicalRel] = regularFileTag(info) + ":" + sum
		default:
			fp[logicalRel] = "other:" + info.Mode().String()
		}
		return nil
	}
	recordMatchedRel := func(rel string) error {
		info, err := osRoot.Lstat(rel)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if info.IsDir() {
			return walkDirInRoot(ctx, osRoot, rel, rel, 0, []fs.FileInfo{rootInfo}, &remaining, maxVisits, addAt)
		}
		if err := addAt(rel, rel); err != nil {
			return err
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			resolvedDir, tInfo, ok := evalRelInRoot(osRoot, rel, 0)
			if ok && tInfo.IsDir() {
				var startAncestors []fs.FileInfo
				if resolvedDir != "." {
					startAncestors = []fs.FileInfo{rootInfo}
				}
				return walkDirInRoot(ctx, osRoot, resolvedDir, rel, 1, startAncestors, &remaining, maxVisits, addAt)
			}
		}
		return nil
	}
	var baseWildcards []string
	var pathWildcards [][]string
	for _, pattern := range patterns {
		if after, ok := strings.CutPrefix(filepath.ToSlash(pattern), "**/"); ok {
			trimmed := strings.TrimSuffix(after, "/")
			if trimmed == "" {
				continue
			}
			if strings.Contains(trimmed, "/") {
				pathWildcards = append(pathWildcards, strings.Split(trimmed, "/"))
			} else {
				baseWildcards = append(baseWildcards, trimmed)
			}
			continue
		}
		trimmed := strings.TrimSuffix(filepath.ToSlash(pattern), "/")
		if trimmed == "" {
			continue
		}
		matches, err := resolveCaseInsensitiveInRoot(ctx, osRoot, ".", strings.Split(trimmed, "/"), 0, &remaining, maxVisits)
		if err != nil {
			return nil, err
		}
		for _, rel := range matches {
			if err := recordMatchedRel(rel); err != nil {
				return nil, err
			}
		}
	}
	if len(baseWildcards) > 0 || len(pathWildcards) > 0 {
		if err := walkWildcardsInRoot(ctx, osRoot, ".", baseWildcards, pathWildcards, &remaining, maxVisits, recordMatchedRel); err != nil {
			return nil, err
		}
	}
	return fp, nil
}

func hashRegularInRoot(osRoot *os.Root, rel string, info fs.FileInfo) (string, error) {
	f, err := openVerifiedRegular(osRoot, rel, info)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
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

func readDirInRoot(ctx context.Context, osRoot *os.Root, relDir string, budget *int, maxVisits int) ([]fs.DirEntry, fs.FileInfo, error) {
	openArg := relDir
	if openArg == "" {
		openArg = "."
	}
	info, err := osRoot.Lstat(openArg)
	if err != nil {
		return nil, nil, err
	}
	if !info.IsDir() {
		return nil, nil, fs.ErrInvalid
	}
	f, err := osRoot.OpenFile(openArg, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	got, err := f.Stat()
	if err != nil {
		return nil, nil, err
	}
	if !got.IsDir() || !os.SameFile(info, got) {
		return nil, nil, fmt.Errorf("%s changed while opening directory", openArg)
	}
	var entries []fs.DirEntry
	for {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		batch := min(dirReadBatchSize, max(*budget, 0)+1)
		chunk, rerr := f.ReadDir(batch)
		if len(chunk) > 0 {
			if len(chunk) > *budget {
				*budget = 0
				return nil, nil, fmt.Errorf("protected-path snapshot exceeded %d visited entries", maxVisits)
			}
			*budget -= len(chunk)
			entries = append(entries, chunk...)
		}
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			return nil, nil, rerr
		}
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	return entries, got, nil
}

func walkWildcardsInRoot(ctx context.Context, osRoot *os.Root, physDir string, baseWildcards []string, pathWildcards [][]string, budget *int, maxVisits int, recordMatch func(rel string) error) error {
	if err := consumeSnapshotVisit(ctx, budget, maxVisits); err != nil {
		return err
	}
	entries, _, err := readDirInRoot(ctx, osRoot, physDir, budget, maxVisits)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrInvalid) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if isGitDirName(e.Name()) {
			continue
		}
		childPhys := e.Name()
		if physDir != "" && physDir != "." {
			childPhys = physDir + "/" + e.Name()
		}
		for _, bw := range baseWildcards {
			if strings.EqualFold(e.Name(), bw) {
				if err := recordMatch(childPhys); err != nil {
					return err
				}
				break
			}
		}
		for _, parts := range pathWildcards {
			if !strings.EqualFold(e.Name(), parts[0]) {
				continue
			}
			if e.IsDir() {
				sub, err := resolveCaseInsensitiveInRoot(ctx, osRoot, childPhys, parts[1:], 0, budget, maxVisits)
				if err != nil {
					return err
				}
				for _, rel := range sub {
					if err := recordMatch(rel); err != nil {
						return err
					}
				}
				continue
			}
			if e.Type()&fs.ModeSymlink != 0 {
				resolvedDir, tInfo, ok := evalRelInRoot(osRoot, childPhys, 0)
				if ok && tInfo.IsDir() {
					sub, err := resolveCaseInsensitiveInRoot(ctx, osRoot, resolvedDir, parts[1:], 1, budget, maxVisits)
					if err != nil {
						return err
					}
					for _, s := range sub {
						tail := s
						if resolvedDir != "." {
							tail = strings.TrimPrefix(s, resolvedDir+"/")
						}
						if err := recordMatch(childPhys + "/" + tail); err != nil {
							return err
						}
					}
				}
			}
		}
		if e.IsDir() {
			if err := walkWildcardsInRoot(ctx, osRoot, childPhys, baseWildcards, pathWildcards, budget, maxVisits, recordMatch); err != nil {
				return err
			}
		}
	}
	return nil
}

func isGitDirName(name string) bool {
	trimmed := strings.TrimRight(strings.ToLower(name), ". ")
	return trimmed == ".git"
}

func evalRelInRoot(osRoot *os.Root, rel string, hops int) (string, fs.FileInfo, bool) {
	clean := filepath.ToSlash(rel)
	if hops > maxCheckoutSymlinkHops || strings.HasPrefix(clean, "/") || strings.IndexByte(clean, 0) >= 0 {
		return "", nil, false
	}
	segs := strings.Split(clean, "/")
	var built []string
	for i, seg := range segs {
		switch seg {
		case "", ".":
			continue
		case "..":
			if len(built) == 0 {
				return "", nil, false
			}
			built = built[:len(built)-1]
			continue
		}
		if isGitDirName(seg) {
			return "", nil, false
		}
		built = append(built, seg)
		prefix := strings.Join(built, "/")
		info, err := osRoot.Lstat(prefix)
		if err != nil {
			return "", nil, false
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			if hops == maxCheckoutSymlinkHops {
				return "", nil, false
			}
			rawTarget, rerr := osRoot.Readlink(prefix)
			if rerr != nil {
				return "", nil, false
			}
			target := filepath.ToSlash(rawTarget)
			if target == "" || strings.HasPrefix(target, "/") || strings.IndexByte(target, 0) >= 0 {
				return "", nil, false
			}
			joined := target
			if idx := strings.LastIndexByte(prefix, '/'); idx > 0 {
				joined = prefix[:idx] + "/" + target
			}
			if i+1 < len(segs) {
				joined += "/" + strings.Join(segs[i+1:], "/")
			}
			return evalRelInRoot(osRoot, joined, hops+1)
		}
		if i+1 < len(segs) && !info.IsDir() {
			return "", nil, false
		}
	}
	finalRel := "."
	if len(built) > 0 {
		finalRel = strings.Join(built, "/")
	}
	info, err := osRoot.Lstat(finalRel)
	if err != nil {
		return "", nil, false
	}
	return finalRel, info, true
}

func walkDirInRoot(ctx context.Context, osRoot *os.Root, physDir, logicalPrefix string, linkHops int, ancestors []fs.FileInfo, budget *int, maxVisits int, addAt func(logicalRel, physRel string) error) error {
	if linkHops > maxCheckoutSymlinkHops {
		return nil
	}
	if err := consumeSnapshotVisit(ctx, budget, maxVisits); err != nil {
		return err
	}
	entries, dirInfo, err := readDirInRoot(ctx, osRoot, physDir, budget, maxVisits)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrInvalid) {
		return nil
	}
	if err != nil {
		return err
	}
	if slices.ContainsFunc(ancestors, func(a fs.FileInfo) bool { return os.SameFile(a, dirInfo) }) {
		return nil
	}
	nextAncestors := append(ancestors[:len(ancestors):len(ancestors)], dirInfo)
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if isGitDirName(e.Name()) {
			continue
		}
		childPhys := e.Name()
		if physDir != "" && physDir != "." {
			childPhys = physDir + "/" + e.Name()
		}
		childLogical := e.Name()
		if logicalPrefix != "" && logicalPrefix != "." {
			childLogical = logicalPrefix + "/" + e.Name()
		}
		if e.IsDir() {
			if err := walkDirInRoot(ctx, osRoot, childPhys, childLogical, linkHops, nextAncestors, budget, maxVisits, addAt); err != nil {
				return err
			}
			continue
		}
		if err := addAt(childLogical, childPhys); err != nil {
			return err
		}
		if e.Type()&fs.ModeSymlink != 0 {
			resolvedDir, tInfo, ok := evalRelInRoot(osRoot, childPhys, 0)
			if ok && tInfo.IsDir() {
				if err := walkDirInRoot(ctx, osRoot, resolvedDir, childLogical, linkHops+1, nextAncestors, budget, maxVisits, addAt); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func resolveCaseInsensitiveInRoot(ctx context.Context, osRoot *os.Root, physDir string, parts []string, linkHops int, budget *int, maxVisits int) ([]string, error) {
	if linkHops > maxCheckoutSymlinkHops {
		return nil, nil
	}
	if len(parts) == 0 {
		if physDir == "." {
			return nil, nil
		}
		return []string{physDir}, nil
	}
	if err := consumeSnapshotVisit(ctx, budget, maxVisits); err != nil {
		return nil, err
	}
	entries, _, err := readDirInRoot(ctx, osRoot, physDir, budget, maxVisits)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrInvalid) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !strings.EqualFold(e.Name(), parts[0]) {
			continue
		}
		next := e.Name()
		if physDir != "" && physDir != "." {
			next = physDir + "/" + e.Name()
		}
		if len(parts) == 1 {
			out = append(out, next)
			continue
		}
		if e.IsDir() {
			sub, err := resolveCaseInsensitiveInRoot(ctx, osRoot, next, parts[1:], linkHops, budget, maxVisits)
			if err != nil {
				return nil, err
			}
			out = append(out, sub...)
			continue
		}
		if e.Type()&fs.ModeSymlink != 0 {
			resolvedDir, tInfo, ok := evalRelInRoot(osRoot, next, 0)
			if ok && tInfo.IsDir() {
				sub, err := resolveCaseInsensitiveInRoot(ctx, osRoot, resolvedDir, parts[1:], linkHops+1, budget, maxVisits)
				if err != nil {
					return nil, err
				}
				for _, s := range sub {
					tail := s
					if resolvedDir != "." {
						tail = strings.TrimPrefix(s, resolvedDir+"/")
					}
					out = append(out, next+"/"+tail)
				}
			}
		}
	}
	return out, nil
}

// Differences lists the paths added, removed, or changed between two
// snapshots.
func Differences(before, after map[string]string) []string {
	var out []string
	for p, v := range after {
		if before[p] != v {
			out = append(out, p)
		}
	}
	for p := range before {
		if _, ok := after[p]; !ok {
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out
}

func regularFileTag(info fs.FileInfo) string {
	if info.Mode()&0o111 != 0 {
		return "exec"
	}
	return "file"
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

func markerlessPaths(src map[string]gitx.MarkerlessConflict) []string {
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

func withoutStrings(items, exclude []string) []string {
	out := make([]string, 0, len(items))
	for _, s := range items {
		if !slices.Contains(exclude, s) {
			out = append(out, s)
		}
	}
	return out
}

func filterMarkerless(src map[string]gitx.MarkerlessConflict, keep []string) map[string]gitx.MarkerlessConflict {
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

func toTaskMarkerless(src map[string]gitx.MarkerlessConflict) map[string]task.MarkerlessConflict {
	if len(src) == 0 {
		return nil
	}
	out := make(map[string]task.MarkerlessConflict, len(src))
	for p, mc := range src {
		if !fs.ValidPath(p) || p == "." || strings.Contains(p, "\\") || strings.ContainsRune(p, '\x00') || (mc.PrepEntry == "" && mc.HeadOID == "") {
			continue
		}
		out[p] = task.MarkerlessConflict{PrepEntry: mc.PrepEntry, HeadOID: mc.HeadOID}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func singleConflictSeparatorPaths(src map[string]gitx.ConflictSeparator) []string {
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

func filterSingleConflictSeparators(src map[string]gitx.ConflictSeparator, keep []string) map[string]gitx.ConflictSeparator {
	if len(src) == 0 || len(keep) == 0 {
		return nil
	}
	out := make(map[string]gitx.ConflictSeparator, len(keep))
	for _, p := range keep {
		if spec, ok := src[p]; ok {
			out[p] = spec
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func conflictSeparatorPaths(src map[string][]gitx.ConflictSeparator) []string {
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

func filterConflictSeparators(src map[string][]gitx.ConflictSeparator, keep []string) map[string][]gitx.ConflictSeparator {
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

func toTaskConflictSeparators(src map[string][]gitx.ConflictSeparator) map[string][]task.ConflictSeparator {
	if len(src) == 0 {
		return nil
	}
	out := make(map[string][]task.ConflictSeparator, len(src))
	for p, specs := range src {
		if !fs.ValidPath(p) || p == "." || strings.Contains(p, "\\") || strings.ContainsRune(p, '\x00') || len(specs) == 0 {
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
