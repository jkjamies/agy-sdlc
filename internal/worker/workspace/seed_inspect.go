package workspace

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/gitx"
	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
)

// SeedVerdict records the safety inspection result on a resumed checkpoint's
// saved patch before applying or restoring it.
type SeedVerdict struct {
	Checked    bool
	Unverified bool
	Creds      []string
	Problem    string
}

type stagedFindings struct {
	creds            []string
	paths            []string
	links            []string
	submodules       []string
	unverifiedStaged []string
	blobReadFailed   bool
}

type staticFindings struct {
	creds         []string
	paths         []string
	links         []string
	submodules    []string
	binary        []string
	unverifiedCtx []string
}

type sectionBaselines struct {
	befores        [][]byte
	authoritative  []bool
	prior          secretscan.Baseline
	blobReadFailed bool
}

// EnsureSeedVerdict validates Seed.Patch lazily when a resumed run ends
// non-publishably before ApplySeed evaluated the saved patch.
func (w *Workspace) EnsureSeedVerdict() SeedVerdict {
	if w.SeedVerdict.Checked {
		return w.SeedVerdict
	}
	seedUnreachable := w.BaseSHA != "" && w.Seed.BaseSHA != "" && w.Seed.BaseSHA != w.BaseSHA
	if w.BaseSHA != "" {
		if v, ok := w.inspectSeedStagedVerdict(&seedUnreachable); ok {
			w.SeedVerdict = v
			return w.SeedVerdict
		}
	}
	localCtx, localCancel := context.WithTimeout(context.Background(), DefaultSeedCheckTimeout)
	defer localCancel()
	w.SeedVerdict = w.InspectSeedStaticWith(localCtx, w.BaseSHA, false, seedUnreachable)
	return w.SeedVerdict
}

func (w *Workspace) inspectSeedStagedVerdict(seedUnreachable *bool) (SeedVerdict, bool) {
	tmp, err := WriteTempPatch(w.Paths.State, w.Seed.Patch)
	if err != nil {
		return SeedVerdict{}, false
	}
	defer os.Remove(tmp)
	if *seedUnreachable {
		fetchCtx, fetchCancel := context.WithTimeout(context.Background(), w.seedFetchBudget())
		fetchErr := w.fetchSeedForVerdict(fetchCtx)
		fetchCancel()
		if fetchErr == nil {
			*seedUnreachable = false
			if v, ok := w.inspectStagedPatchAt(w.Seed.BaseSHA, tmp); ok {
				return v, true
			}
		}
	}
	return w.inspectStagedPatchAt(w.BaseSHA, tmp)
}

func (w *Workspace) inspectStagedPatchAt(baseSHA, patchPath string) (SeedVerdict, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), DefaultSeedCheckTimeout)
	defer cancel()
	staged, err := w.Repo.InspectPatch(ctx, baseSHA, patchPath)
	if err != nil || len(staged) == 0 {
		return SeedVerdict{}, false
	}
	return w.InspectSeedWithStagedAt(ctx, baseSHA, staged), true
}

// InspectSeedWithStagedAt checks staged patch entries against baseSHA for
// symlinks, submodules, protected paths, and added credentials.
func (w *Workspace) InspectSeedWithStagedAt(ctx context.Context, baseSHA string, staged []gitx.PatchFile) SeedVerdict {
	v := w.InspectSeedStaticAt(ctx, baseSHA, true)
	findings := stagedFindings{creds: append([]string(nil), v.Creds...)}
	seenCreds := make(map[string]bool, len(v.Creds))
	for _, entry := range v.Creds {
		seenCreds[entry] = true
	}
	var prior secretscan.Baseline
	loadedPrior := false
	for _, f := range staged {
		findings.paths = append(findings.paths, f.Path)
		if f.Mode == "120000" {
			findings.links = append(findings.links, f.Path)
		}
		if f.Mode == "160000" || f.OldMode == "160000" {
			findings.submodules = append(findings.submodules, f.Path)
		}
		if f.Status == 'D' || f.Mode == "160000" {
			continue
		}
		before, err := w.blobAt(ctx, baseSHA, f.Path)
		if err != nil {
			findings.blobReadFailed = true
			if len(secretscan.Added(nil, f.After)) > 0 {
				findings.unverifiedStaged = append(findings.unverifiedStaged, f.Path)
			}
			continue
		}
		rules := secretscan.Added(before, f.After)
		if len(rules) > 0 {
			if !loadedPrior {
				var baseErr bool
				prior, baseErr = w.loadStagedBaseline(ctx, baseSHA, staged)
				if baseErr {
					findings.blobReadFailed = true
				}
				loadedPrior = true
			}
			rules = prior.Added(f.After, before)
		}
		if len(rules) > 0 {
			entry := formatSecretFinding(f.Path, rules)
			if !seenCreds[entry] {
				seenCreds[entry] = true
				findings.creds = append(findings.creds, entry)
			}
		}
	}
	return resolveStagedSeedVerdict(v, findings, w.matchProtected)
}

func (w *Workspace) loadStagedBaseline(ctx context.Context, baseSHA string, staged []gitx.PatchFile) (secretscan.Baseline, bool) {
	var prior secretscan.Baseline
	readFailed := false
	for _, df := range staged {
		if df.OldMode == "160000" {
			continue
		}
		b, err := w.blobAt(ctx, baseSHA, df.Path)
		if err != nil {
			readFailed = true
			continue
		}
		prior.Add(b)
	}
	return prior, readFailed
}

func resolveStagedSeedVerdict(v SeedVerdict, f stagedFindings, matchProtected func([]string) []string) SeedVerdict {
	sort.Strings(f.creds)
	v.Creds = f.creds
	if len(f.creds) > 0 && v.Unverified {
		v.Unverified = false
	}
	if v.Problem != "" && !v.Unverified {
		return v
	}
	switch {
	case len(f.links) > 0:
		v.Problem = "saved patch adds symlinks, which the worker refuses because they can point outside the repository: " + strings.Join(MergeStrings(nil, f.links), ", ")
		v.Unverified = false
	case len(f.submodules) > 0:
		v.Problem = "saved patch touches submodules: " + strings.Join(MergeStrings(nil, f.submodules), ", ")
		v.Unverified = false
	default:
		if hits := matchProtected(f.paths); len(hits) > 0 {
			v.Problem = "saved patch touches protected paths: " + ScrubPaths(hits)
			v.Unverified = false
		} else if v.Problem == "" && f.blobReadFailed && len(f.unverifiedStaged) > 0 && len(f.creds) == 0 {
			v.Problem = "saved patch files could not be verified against the base commit: " + strings.Join(MergeStrings(nil, f.unverifiedStaged), ", ")
			v.Unverified = true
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
	var findings staticFindings
	if rules := secretscan.Found(preamble); len(rules) > 0 {
		findings.creds = append(findings.creds, "patch header ("+strings.Join(rules, ", ")+")")
	}
	baselines := w.loadSectionBaselines(ctx, baseSHA, sections, seedUnreachable)
	for i, sec := range sections {
		findings.paths = append(findings.paths, sec.Paths...)
		label := sec.NewPath
		if label == "" {
			label = sec.OldPath
		}
		if sec.HasSymlink {
			findings.links = append(findings.links, label)
		}
		if sec.HasSubmodule {
			findings.submodules = append(findings.submodules, label)
		}
		if sec.HasBinary {
			findings.binary = append(findings.binary, label)
		}
		rules, unverifiedCtx := inspectStaticSection(sec, baselines.befores[i], baselines.authoritative[i], &baselines.prior)
		if unverifiedCtx {
			findings.unverifiedCtx = append(findings.unverifiedCtx, label)
		}
		if len(rules) > 0 {
			findings.creds = append(findings.creds, formatSecretFinding(label, rules))
		}
	}
	return buildStaticSeedVerdict(findings, baseSHA, allowBinary, seedUnreachable, baselines.blobReadFailed, w.matchProtected)
}

func (w *Workspace) loadSectionBaselines(ctx context.Context, baseSHA string, sections []PatchSection, seedUnreachable bool) sectionBaselines {
	res := sectionBaselines{
		befores:       make([][]byte, len(sections)),
		authoritative: make([]bool, len(sections)),
	}
	for i, sec := range sections {
		before, err := w.blobAt(ctx, baseSHA, sec.OldPath)
		if err != nil {
			before = nil
			res.blobReadFailed = true
		}
		res.befores[i] = before
		res.authoritative[i] = baseSHA != "" && err == nil && !seedUnreachable
		if res.authoritative[i] {
			res.prior.Add(before)
		}
	}
	return res
}

func inspectStaticSection(sec PatchSection, before []byte, authoritative bool, prior *secretscan.Baseline) ([]string, bool) {
	rules := secretscan.Added(before, []byte(sec.Headers))
	if authoritative {
		rules = append(rules, prior.Added(sec.BeforeHunk, before)...)
		rules = append(rules, prior.Added(sec.AfterHunk, before)...)
		return MergeStrings(nil, rules), false
	}
	rules = append(rules, secretscan.Added(before, sec.PlusHunk)...)
	rules = append(rules, secretscan.Added(before, sec.MinusHunk)...)
	rules = append(rules, secretscan.AddedAll(sec.BeforeHunk, before, sec.ContextHunk)...)
	rules = append(rules, secretscan.AddedAll(sec.AfterHunk, before, sec.ContextHunk)...)
	unverified := len(secretscan.Added(before, sec.ContextHunk)) > 0
	return MergeStrings(nil, rules), unverified
}

func buildStaticSeedVerdict(f staticFindings, baseSHA string, allowBinary, seedUnreachable, blobReadFailed bool, matchProtected func([]string) []string) SeedVerdict {
	creds := MergeStrings(nil, f.creds)
	var problem string
	unverified := false
	switch {
	case len(f.links) > 0:
		problem = "saved patch adds symlinks, which the worker refuses because they can point outside the repository: " + strings.Join(MergeStrings(nil, f.links), ", ")
	case len(f.submodules) > 0:
		problem = "saved patch touches submodules: " + strings.Join(MergeStrings(nil, f.submodules), ", ")
	default:
		if hits := matchProtected(MergeStrings(nil, f.paths)); len(hits) > 0 {
			problem = "saved patch touches protected paths: " + ScrubPaths(hits)
		} else if !allowBinary && len(f.binary) > 0 {
			problem = "saved patch contains binary hunks that could not be verified against the base commit: " + strings.Join(MergeStrings(nil, f.binary), ", ")
			unverified = (baseSHA == "" || seedUnreachable || blobReadFailed) && len(creds) == 0
		} else if len(f.unverifiedCtx) > 0 && len(creds) == 0 {
			problem = "saved patch context lines could not be verified against the base commit: " + strings.Join(MergeStrings(nil, f.unverifiedCtx), ", ")
			unverified = true
		}
	}
	return SeedVerdict{Checked: true, Unverified: unverified, Creds: creds, Problem: problem}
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
		sameBefores, err := w.blobsAtBases(ctx, bases, p)
		if err != nil {
			return nil, err
		}
		if len(secretscan.AddedAll(after, sameBefores...)) == 0 {
			continue
		}
		if !loadedPrior {
			prior, err = w.loadSecretBaseline(ctx, changed, bases)
			if err != nil {
				return nil, err
			}
			loadedPrior = true
		}
		if rules := prior.Added(after, sameBefores...); len(rules) > 0 {
			found = append(found, formatSecretFinding(p, rules))
		}
	}
	return found, nil
}

func (w *Workspace) blobsAtBases(ctx context.Context, bases []string, rel string) ([][]byte, error) {
	blobs := make([][]byte, 0, len(bases))
	for _, sha := range bases {
		b, err := w.Repo.Blob(ctx, sha, rel)
		if err != nil {
			return nil, err
		}
		blobs = append(blobs, b)
	}
	return blobs, nil
}

func (w *Workspace) loadSecretBaseline(ctx context.Context, paths, bases []string) (secretscan.Baseline, error) {
	var prior secretscan.Baseline
	for _, q := range paths {
		for _, sha := range bases {
			b, err := w.Repo.Blob(ctx, sha, q)
			if err != nil {
				return secretscan.Baseline{}, err
			}
			prior.Add(b)
		}
	}
	return prior, nil
}

func formatSecretFinding(rel string, rules []string) string {
	return ScrubPaths([]string{rel}) + " (" + strings.Join(rules, ", ") + ")"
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
