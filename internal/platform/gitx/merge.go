package gitx

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/proc"
)

const (
	syncPathsFile = "agy-sync-paths"
	gitArgBatch   = 200
)

// DiffChunk describes one unified diff chunk file written into diffDir.
type DiffChunk struct {
	Name  string   // basename inside diffDir, e.g. "change-a-001.diff"
	Bytes int      // size of the chunk file in bytes
	Files []string // repository paths included in this chunk
}

// MarkerlessConflict records the initial post-merge state of a 3-way
// conflicted path that had no conflict markers in the merge worktree (such as
// a binary, -merge, modify/delete, mode, or file/directory conflict).
type MarkerlessConflict struct {
	PrepEntry string // "<mode>:<oid>" or "" materialized by PrepareMerge
	HeadOID   string // blob OID at HeadSHA when HeadSHA and BaseSHA content differ
}

// ConflictSeparator records separator-line evidence captured for a known
// text-conflict path during PrepareMerge so UnresolvedConflicts can flag
// leftover conflict-introduced separator lines without false positives on
// valid Markdown resolutions that retain headings from both parents.
type ConflictSeparator struct {
	MarkerSize     int                // exact conflict-marker-size width recorded at preparation (default 7 when <= 0)
	MaxParentLines int                // max exact-width '=' lines retainable from outside conflicts and both parents
	Hunks          []SeparatorContext // neighboring lines around each conflict-introduced separator
	Parents        []SeparatorContext // deduplicated parent/outside separator contexts suppressing parent false positives
	Hashed         bool               // true when Hunks and Parents hold SHA-256 hex digests of non-empty neighbor lines
	parentBefore   map[string]bool
	parentAfter    map[string]bool
	parentPairs    map[SeparatorContext]bool
}

// SeparatorContext records the lines immediately surrounding an exact-width
// separator line.
type SeparatorContext struct {
	Before    string
	HasBefore bool
	After     string
	HasAfter  bool
}

// MergePrep describes a deterministic 3-way merge of BaseSHA into HeadSHA and
// the pre-chunked code diffs staged for the agent.
type MergePrep struct {
	MergeBase           string
	CleanTreeSHA        string                        // 3-way merged tree SHA when Conflicts is empty
	Conflicts           []string                      // sorted non-protected paths with 3-way conflicts
	ConflictMarkerSizes map[string]int                // conflicted path -> preparation-time conflict-marker-size
	ConflictSeparators  map[string]ConflictSeparator  // known text-conflict path -> prepared separator baseline and hunk context
	MarkerlessConflicts map[string]MarkerlessConflict // markerless conflict path -> initial post-merge state
	ProtectedConflicts  []string                      // sorted protected paths with 3-way conflicts
	ProtectedBlobs      map[string]string             // protected path -> "<mode>:<blobSHA>" or "" when deleted
	HeldBlobs           map[string]string             // review-held path -> "<mode>:<blobSHA>", "" when deleted, or "conflict"
	EscapingSymlinks    []string                      // sorted symlinks escaping the repo root in either parent or merged index
	Symlinks            []SymlinkMapping              // committed repo-internal symlinks across HeadSHA and BaseSHA
	ChangeBChunks       []DiffChunk                   // MergeBase..HeadSHA diff chunks
	ChangeAChunks       []DiffChunk                   // MergeBase..BaseSHA diff chunks
	IndexFile           string                        // basename in diffDir when multi-chunk index is written
}

// EnsureCommit fetches sufficient history from url (when commitSHA and
// currentBaseSHA do not yet share a complete local merge-base in r.GitDir) so
// commitSHA can be inspected and 3-way merged with currentBaseSHA.
func (r Repo) EnsureCommit(ctx context.Context, url, baseRef, commitSHA, currentBaseSHA string) error {
	_, err := r.ensureMergeBase(ctx, url, "", baseRef, commitSHA, currentBaseSHA)
	return err
}

// PrepareMerge fetches sufficient history from url (when HeadSHA and BaseSHA
// do not yet have a local merge-base in r.GitDir), computes the non-committing
// 3-way merge of BaseSHA into HeadSHA in an isolated scratch checkout, rejects
// 3-way conflicts on protected paths before modifying r.WorkTree, materializes
// merged and conflict-marked files into r.WorkTree while preserving untracked
// setup artifacts and keeping r.GitDir's HEAD and index at headSHA, and writes
// pre-chunked unified diffs of Change B (MergeBase..HeadSHA) and Change A
// (MergeBase..BaseSHA) into diffDir.
func (r Repo) PrepareMerge(ctx context.Context, url, headRef, baseRef, headSHA, baseSHA, diffDir string, protectedFn func(string) bool) (MergePrep, error) {
	return r.prepareMerge(ctx, url, headRef, baseRef, headSHA, baseSHA, headSHA, diffDir, protectedFn, r.HeldFn)
}

// PrepareMergeWithHeld is PrepareMerge that also records clean 3-way merge
// baselines for review-held paths in MergePrep.HeldBlobs.
func (r Repo) PrepareMergeWithHeld(ctx context.Context, url, headRef, baseRef, headSHA, baseSHA, diffDir string, protectedFn, heldFn func(string) bool) (MergePrep, error) {
	return r.prepareMerge(ctx, url, headRef, baseRef, headSHA, baseSHA, headSHA, diffDir, protectedFn, heldFn)
}

// PrepareSeedMerge computes the non-committing 3-way merge of baseSHA into
// seedCommitSHA in an isolated scratch checkout, rejects 3-way conflicts on
// protected paths before modifying r.WorkTree, materializes merged and
// conflict-marked files onto r.WorkTree (which starts at baseSHA and keeps
// r.GitDir's HEAD and index at baseSHA while preserving untracked setup
// artifacts), and writes pre-chunked unified diffs of Change B
// (MergeBase..seedCommitSHA) and Change A (MergeBase..baseSHA) into diffDir.
func (r Repo) PrepareSeedMerge(ctx context.Context, url, baseRef, seedCommitSHA, baseSHA, diffDir string, protectedFn func(string) bool) (MergePrep, error) {
	return r.prepareMerge(ctx, url, "", baseRef, seedCommitSHA, baseSHA, baseSHA, diffDir, protectedFn, nil)
}

// EnsureCommitOffline fetches sufficient history from the local bare mirror
// at bareDir over file:// (without SSH_AUTH_SOCK) so commitSHA can be
// inspected and 3-way merged with currentBaseSHA.
func (r Repo) EnsureCommitOffline(ctx context.Context, bareDir, commitSHA, currentBaseSHA string) error {
	_, err := r.ensureMergeBaseOffline(ctx, bareDir, commitSHA, currentBaseSHA)
	return err
}

// PrepareMergeOffline runs PrepareMerge strictly offline against the local
// bare mirror at bareDir over file:// without SSH_AUTH_SOCK.
func (r Repo) PrepareMergeOffline(ctx context.Context, bareDir, headSHA, baseSHA, diffDir string, protectedFn func(string) bool) (MergePrep, error) {
	return r.prepareMergeOffline(ctx, bareDir, headSHA, baseSHA, headSHA, diffDir, protectedFn, r.HeldFn)
}

// PrepareMergeOfflineWithHeld is PrepareMergeOffline that also records clean
// 3-way merge baselines for review-held paths in MergePrep.HeldBlobs.
func (r Repo) PrepareMergeOfflineWithHeld(ctx context.Context, bareDir, headSHA, baseSHA, diffDir string, protectedFn, heldFn func(string) bool) (MergePrep, error) {
	return r.prepareMergeOffline(ctx, bareDir, headSHA, baseSHA, headSHA, diffDir, protectedFn, heldFn)
}

// PrepareSeedMergeOffline runs PrepareSeedMerge strictly offline against the
// local bare mirror at bareDir over file:// without SSH_AUTH_SOCK.
func (r Repo) PrepareSeedMergeOffline(ctx context.Context, bareDir, seedCommitSHA, baseSHA, diffDir string, protectedFn func(string) bool) (MergePrep, error) {
	return r.prepareMergeOffline(ctx, bareDir, seedCommitSHA, baseSHA, baseSHA, diffDir, protectedFn, nil)
}

func (r Repo) prepareMerge(ctx context.Context, url, headRef, baseRef, headSHA, baseSHA, workTreeSHA, diffDir string, protectedFn, heldFn func(string) bool) (MergePrep, error) {
	mergeBase, err := r.ensureMergeBase(ctx, url, headRef, baseRef, headSHA, baseSHA)
	if err != nil {
		return MergePrep{}, err
	}
	return r.prepareMergeFromBase(ctx, mergeBase, headSHA, baseSHA, workTreeSHA, diffDir, protectedFn, heldFn)
}

func (r Repo) prepareMergeOffline(ctx context.Context, bareDir, headSHA, baseSHA, workTreeSHA, diffDir string, protectedFn, heldFn func(string) bool) (MergePrep, error) {
	mergeBase, err := r.ensureMergeBaseOffline(ctx, bareDir, headSHA, baseSHA)
	if err != nil {
		return MergePrep{}, err
	}
	return r.prepareMergeFromBase(ctx, mergeBase, headSHA, baseSHA, workTreeSHA, diffDir, protectedFn, heldFn)
}

func (r Repo) prepareMergeFromBase(ctx context.Context, mergeBase, headSHA, baseSHA, workTreeSHA, diffDir string, protectedFn, heldFn func(string) bool) (MergePrep, error) {
	foldCase := workTreeCaseInsensitive(r.WorkTree)
	escaping, err := r.EscapingSymlinksFold(ctx, foldCase, headSHA, baseSHA)
	if err != nil {
		return MergePrep{}, err
	}
	if len(escaping) > 0 {
		return MergePrep{MergeBase: mergeBase, EscapingSymlinks: escaping}, nil
	}
	symlinks, err := r.TreeSymlinksFold(ctx, foldCase, headSHA, baseSHA)
	if err != nil {
		return MergePrep{}, err
	}
	rawProtectedFn, rawHeldFn := protectedFn, heldFn
	prepDir, err := os.MkdirTemp(filepath.Dir(r.GitDir), "merge-prep-*")
	if err != nil {
		return MergePrep{}, err
	}
	defer os.RemoveAll(prepDir)

	prep := Repo{GitDir: filepath.Join(prepDir, "git"), WorkTree: filepath.Join(prepDir, "work")}
	if _, err := run(ctx, proc.CleanEnv(safeEnv...), "init", "--quiet", "--template=", "--separate-git-dir="+prep.GitDir, prep.WorkTree); err != nil {
		return MergePrep{}, err
	}
	altPath := filepath.Join(prep.GitDir, "objects", "info", "alternates")
	if err := os.WriteFile(altPath, []byte(filepath.Join(r.GitDir, "objects")+"\n"), layout.FileMode); err != nil {
		return MergePrep{}, err
	}
	if shallow, err := os.ReadFile(filepath.Join(r.GitDir, "shallow")); err == nil {
		if err := os.WriteFile(filepath.Join(prep.GitDir, "shallow"), shallow, layout.FileMode); err != nil {
			return MergePrep{}, err
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return MergePrep{}, err
	}
	if _, err := prep.git(ctx, "checkout", "--quiet", "--force", headSHA); err != nil {
		return MergePrep{}, err
	}

	unmerged, err := prep.mergeNoCommit(ctx, baseSHA)
	if err != nil {
		return MergePrep{}, err
	}
	idxEscaping, err := prep.EscapingIndexSymlinksFold(ctx, foldCase)
	if err != nil {
		return MergePrep{}, err
	}
	if len(idxEscaping) > 0 {
		return MergePrep{MergeBase: mergeBase, EscapingSymlinks: idxEscaping, Symlinks: symlinks}, nil
	}
	idxLinks, err := prep.IndexSymlinksFold(ctx, foldCase)
	if err != nil {
		return MergePrep{}, err
	}
	symlinks = MergeSymlinkMappings(symlinks, idxLinks)
	protectedFn = wrapAliasMatch(rawProtectedFn, symlinks, foldCase)
	heldFn = wrapAliasHeldMatch(rawHeldFn, protectedFn, symlinks, foldCase)
	var prepStage0, headTree, baseTree map[string]string
	var protectedConflicts, conflicts []string
	if len(unmerged) > 0 {
		var serr error
		prepStage0, serr = prep.indexStage0(ctx)
		if serr != nil {
			return MergePrep{}, serr
		}
		headTree, err = r.treeEntries(ctx, headSHA)
		if err != nil {
			return MergePrep{}, err
		}
		baseTree, err = r.treeEntries(ctx, baseSHA)
		if err != nil {
			return MergePrep{}, err
		}
		protSeen := map[string]bool{}
		addProt := func(p string) {
			if p != "" && !protSeen[p] {
				protSeen[p] = true
				protectedConflicts = append(protectedConflicts, p)
			}
		}
		for _, u := range unmerged {
			isProt := false
			if protectedFn != nil {
				for _, orig := range movedAsidePaths(u, prepStage0, headTree, baseTree) {
					if protectedFn(orig) {
						addProt(orig)
						isProt = true
					}
				}
				if !isProt && protectedFn(u.path) {
					addProt(u.path)
					isProt = true
				}
			}
			if !isProt {
				conflicts = append(conflicts, u.path)
			}
		}
		if len(protectedConflicts) > 0 {
			sort.Strings(protectedConflicts)
			return MergePrep{MergeBase: mergeBase, ProtectedConflicts: protectedConflicts, Symlinks: symlinks}, nil
		}
	}

	protectedBlobs, err := r.collectProtectedBlobs(ctx, prep, headSHA, baseSHA, protectedFn)
	if err != nil {
		return MergePrep{}, err
	}
	var heldBlobs map[string]string
	if heldFn != nil {
		heldBlobs, err = r.collectHeldBlobs(ctx, prep, headSHA, baseSHA, unmerged, prepStage0, headTree, baseTree, heldFn)
		if err != nil {
			return MergePrep{}, err
		}
	}
	cleanTree := ""
	var markerSizes map[string]int
	var sepBaselines map[string]ConflictSeparator
	var markerless map[string]MarkerlessConflict
	if len(conflicts) == 0 {
		out, err := prep.git(ctx, "write-tree")
		if err != nil {
			return MergePrep{}, err
		}
		cleanTree = strings.TrimSpace(string(out))
	} else {
		markerSizes, err = prep.conflictMarkerSizesAt(ctx, headSHA, conflicts)
		if err != nil {
			return MergePrep{}, err
		}
		for _, p := range conflicts {
			if markerSizes[p] <= 0 {
				markerSizes[p] = 7
			}
		}
		markerless, err = recordMarkerlessConflicts(ctx, prep, headSHA, baseSHA, conflicts, markerSizes, headTree, baseTree)
		if err != nil {
			return MergePrep{}, err
		}
		sepBaselines, err = recordConflictSeparators(ctx, prep, headSHA, baseSHA, conflicts, markerSizes, markerless)
		if err != nil {
			return MergePrep{}, err
		}
	}
	if err := syncMergedWorkTree(ctx, prep, r.WorkTree, workTreeSHA, conflicts); err != nil {
		return MergePrep{}, err
	}
	if err := r.writeSyncPaths(ctx, prep, workTreeSHA); err != nil {
		return MergePrep{}, err
	}

	var bChunks, aChunks []DiffChunk
	var indexFile string
	if diffDir != "" {
		bChunks, aChunks, indexFile, err = r.writeMergeDiffs(ctx, mergeBase, headSHA, baseSHA, diffDir)
		if err != nil {
			return MergePrep{}, err
		}
	}
	return MergePrep{
		MergeBase:           mergeBase,
		CleanTreeSHA:        cleanTree,
		Conflicts:           conflicts,
		ConflictMarkerSizes: markerSizes,
		ConflictSeparators:  sepBaselines,
		MarkerlessConflicts: markerless,
		ProtectedBlobs:      protectedBlobs,
		HeldBlobs:           heldBlobs,
		Symlinks:            symlinks,
		ChangeBChunks:       bChunks,
		ChangeAChunks:       aChunks,
		IndexFile:           indexFile,
	}, nil
}

func (r Repo) ensureMergeBase(ctx context.Context, url, headRef, baseRef, headSHA, baseSHA string) (string, error) {
	if mb, ok := r.tryCompleteMergeBase(ctx, headSHA, baseSHA); ok {
		return mb, nil
	}
	if url == "" {
		return "", fmt.Errorf("merge-base %s %s unavailable without remote URL", headSHA, baseSHA)
	}
	switch p := protocolOf(url); p {
	case "https", "ssh", "file":
	default:
		return "", fmt.Errorf("merge fetch supports https, ssh or file URLs, got %q", p)
	}
	var refspecs []string
	if headRef != "" {
		refspecs = append(refspecs, "+refs/heads/"+headRef+":refs/remotes/origin/"+headRef)
	}
	if baseRef != "" {
		refspecs = append(refspecs, "+refs/heads/"+baseRef+":refs/remotes/origin/"+baseRef)
	}
	if len(refspecs) == 0 {
		refspecs = []string{headSHA, baseSHA}
	}
	steps := []string{"--depth=64", "--deepen=256", "--deepen=1024", "--unshallow"}
	for _, flag := range steps {
		if flag == "--unshallow" {
			shallow, err := r.isShallow(ctx)
			if err != nil || !shallow {
				break
			}
		}
		args := append(append([]string{"--git-dir=" + r.GitDir}, fetchArgs...),
			"fetch", "--quiet", flag, "--no-tags", "--no-recurse-submodules", "--upload-pack=git-upload-pack", "--", url)
		args = append(args, refspecs...)
		if _, err := run(ctx, remoteEnv(url), args...); err != nil {
			return "", err
		}
		if mb, ok := r.tryCompleteMergeBase(ctx, headSHA, baseSHA); ok {
			return mb, nil
		}
	}
	// If baseRef advanced past baseSHA and baseSHA was not reachable on the
	// branch tip alone, try fetching missing target commits directly once (and unshallowing if needed).
	var targets []string
	if headSHA != "" {
		if _, err := r.git(ctx, "rev-parse", "--verify", "--end-of-options", headSHA+"^{commit}"); err != nil {
			targets = append(targets, headSHA)
		}
	}
	if baseSHA != "" && baseSHA != headSHA {
		targets = append(targets, baseSHA)
	}
	if len(targets) > 0 {
		direct := append(append(append([]string{"--git-dir=" + r.GitDir}, fetchArgs...),
			"fetch", "--quiet", "--no-tags", "--no-recurse-submodules", "--upload-pack=git-upload-pack", "--", url), targets...)
		_, _ = run(ctx, remoteEnv(url), direct...)
		if mb, ok := r.tryCompleteMergeBase(ctx, headSHA, baseSHA); ok {
			return mb, nil
		}
	}
	if shallow, serr := r.isShallow(ctx); serr == nil && shallow && len(targets) > 0 {
		unshallow := append(append(append([]string{"--git-dir=" + r.GitDir}, fetchArgs...),
			"fetch", "--quiet", "--unshallow", "--no-tags", "--no-recurse-submodules", "--upload-pack=git-upload-pack", "--", url), targets...)
		_, _ = run(ctx, remoteEnv(url), unshallow...)
	}
	if mb, ok := r.tryCompleteMergeBase(ctx, headSHA, baseSHA); ok {
		return mb, nil
	}
	return "", fmt.Errorf("merge-base %s %s history incomplete after fetch", headSHA, baseSHA)
}

func (r Repo) ensureMergeBaseOffline(ctx context.Context, bareDir, headSHA, baseSHA string) (string, error) {
	if mb, ok := r.tryCompleteMergeBase(ctx, headSHA, baseSHA); ok {
		return mb, nil
	}
	if strings.TrimSpace(bareDir) == "" {
		return "", fmt.Errorf("merge-base %s %s unavailable without local mirror", headSHA, baseSHA)
	}
	if !objectName.MatchString(headSHA) || !objectName.MatchString(baseSHA) {
		return "", fmt.Errorf("invalid commit SHA for offline merge-base")
	}
	ok, err := isCopy(bareDir)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", fmt.Errorf("mirror %s is not a valid bare copy", bareDir)
	}
	absBare, err := filepath.Abs(bareDir)
	if err != nil {
		return "", err
	}
	var refspecs []string
	seen := map[string]bool{}
	for _, sha := range []string{headSHA, baseSHA} {
		if seen[sha] {
			continue
		}
		seen[sha] = true
		ref := pinnedCommitRef(sha)
		if commitMatchesRefDir(ctx, absBare, ref, sha) {
			refspecs = append(refspecs, "+"+ref+":"+ref)
		}
	}
	if len(refspecs) == 0 {
		return "", fmt.Errorf("offline mirror does not hold pinned commits for %s or %s", headSHA, baseSHA)
	}
	args := append([]string{"--git-dir=" + r.GitDir}, offlineFetchArgs...)
	args = append(args, "fetch", "--quiet", "--update-shallow")
	if shallow, serr := r.isShallow(ctx); serr == nil && shallow {
		args = append(args, "--unshallow")
	}
	args = append(args, "--no-tags", "--no-recurse-submodules", "--upload-pack=git-upload-pack", "--", "file://"+absBare)
	args = append(args, refspecs...)
	if _, err := run(ctx, offlineFileEnv(), args...); err != nil {
		return "", err
	}
	if mb, ok := r.tryCompleteMergeBase(ctx, headSHA, baseSHA); ok {
		return mb, nil
	}
	return "", fmt.Errorf("merge-base %s %s history incomplete after offline fetch", headSHA, baseSHA)
}

func (r Repo) tryCompleteMergeBase(ctx context.Context, headSHA, baseSHA string) (string, bool) {
	return tryCompleteMergeBaseDir(ctx, r.GitDir, headSHA, baseSHA)
}

func tryCompleteMergeBaseDir(ctx context.Context, gitDir, headSHA, baseSHA string) (string, bool) {
	bases := allMergeBasesDir(ctx, gitDir, headSHA, baseSHA)
	if len(bases) == 0 {
		return "", false
	}
	shallowRaw, err := os.ReadFile(filepath.Join(gitDir, "shallow"))
	if errors.Is(err, fs.ErrNotExist) {
		return bases[0], true
	}
	if err != nil {
		return "", false
	}
	shallow := map[string]bool{}
	for _, s := range strings.Fields(string(shallowRaw)) {
		shallow[s] = true
	}
	if len(shallow) == 0 {
		return bases[0], true
	}
	if len(bases) > 1 {
		return "", false
	}
	revs, err := run(ctx, copyEnv(), "--git-dir="+gitDir, "rev-list", headSHA, baseSHA, "^"+bases[0])
	if err != nil {
		return "", false
	}
	for _, oid := range strings.Fields(string(revs)) {
		if shallow[oid] {
			return "", false
		}
	}
	return bases[0], true
}

func allMergeBasesDir(ctx context.Context, gitDir, headSHA, baseSHA string) []string {
	if !commitPresentDir(ctx, gitDir, headSHA) || !commitPresentDir(ctx, gitDir, baseSHA) {
		return nil
	}
	out, err := run(ctx, copyEnv(), "--git-dir="+gitDir, "merge-base", "--all", headSHA, baseSHA)
	if err != nil {
		return nil
	}
	var bases []string
	for _, b := range strings.Fields(string(out)) {
		if objectName.MatchString(b) {
			bases = append(bases, b)
		}
	}
	return bases
}

func commitPresentDir(ctx context.Context, gitDir, sha string) bool {
	if !objectName.MatchString(sha) {
		return false
	}
	out, err := run(ctx, copyEnv(), "--git-dir="+gitDir, "rev-parse", "--verify", "--end-of-options", sha+"^{commit}")
	return err == nil && strings.TrimSpace(string(out)) == sha
}

func (r Repo) isShallow(ctx context.Context) (bool, error) {
	return isShallowDir(ctx, r.GitDir)
}

func isShallowDir(ctx context.Context, gitDir string) (bool, error) {
	out, err := run(ctx, copyEnv(), "--git-dir="+gitDir, "rev-parse", "--is-shallow-repository")
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(string(out)) == "true", nil
}

type unmergedEntry struct {
	path   string
	stage2 string
	stage3 string
}

func (r Repo) mergeNoCommit(ctx context.Context, baseSHA string) ([]unmergedEntry, error) {
	args := []string{
		"-C", r.WorkTree, "--git-dir=" + r.GitDir, "--work-tree=" + r.WorkTree,
		"-c", "user.name=agy", "-c", "user.email=agy@localhost",
		"merge", "--no-commit", "--no-ff", baseSHA,
	}
	_, mergeErr := run(ctx, proc.CleanEnv(safeEnv...), args...)
	unmerged, uerr := r.unmergedEntries(ctx)
	if uerr != nil {
		return nil, uerr
	}
	if mergeErr != nil && len(unmerged) == 0 {
		return nil, mergeErr
	}
	return unmerged, nil
}

func (r Repo) unmergedEntries(ctx context.Context) ([]unmergedEntry, error) {
	out, err := r.git(ctx, "ls-files", "-u", "-z")
	if err != nil {
		return nil, err
	}
	byPath := map[string]unmergedEntry{}
	var paths []string
	for _, entry := range strings.Split(string(out), "\x00") {
		if entry == "" {
			continue
		}
		meta, p, ok := strings.Cut(entry, "\t")
		if !ok || p == "" {
			continue
		}
		u, seen := byPath[p]
		if !seen {
			u = unmergedEntry{path: p}
			paths = append(paths, p)
		}
		fields := strings.Fields(meta)
		if len(fields) == 3 {
			switch fields[2] {
			case "2":
				u.stage2 = fields[0] + ":" + fields[1]
			case "3":
				u.stage3 = fields[0] + ":" + fields[1]
			}
		}
		byPath[p] = u
	}
	sort.Strings(paths)
	entries := make([]unmergedEntry, len(paths))
	for i, p := range paths {
		entries[i] = byPath[p]
	}
	return entries, nil
}

func (r Repo) indexStage0(ctx context.Context) (map[string]string, error) {
	out, err := r.git(ctx, "ls-files", "-s", "-z")
	if err != nil {
		return nil, err
	}
	entries := map[string]string{}
	for _, entry := range strings.Split(string(out), "\x00") {
		meta, p, ok := strings.Cut(entry, "\t")
		if !ok || p == "" {
			continue
		}
		fields := strings.Fields(meta)
		if len(fields) == 3 && fields[2] == "0" {
			entries[p] = fields[0] + ":" + fields[1]
		}
	}
	return entries, nil
}

func (r Repo) treeEntries(ctx context.Context, rev string) (map[string]string, error) {
	raw, err := r.git(ctx, "ls-tree", "-r", "-z", rev)
	if err != nil {
		return nil, err
	}
	entries := map[string]string{}
	for _, entry := range strings.Split(string(raw), "\x00") {
		meta, p, ok := strings.Cut(entry, "\t")
		if !ok || p == "" {
			continue
		}
		fields := strings.Fields(meta)
		if len(fields) == 3 {
			entries[p] = fields[0] + ":" + fields[2]
		}
	}
	return entries, nil
}

func movedAsidePaths(u unmergedEntry, stage0, headTree, baseTree map[string]string) []string {
	var out []string
	uKnown := headTree[u.path] != "" || baseTree[u.path] != ""
	for i := 1; i < len(u.path); i++ {
		if u.path[i] != '~' {
			continue
		}
		orig := u.path[:i]
		hEntry, bEntry := headTree[orig], baseTree[orig]
		if (hEntry == "" && bEntry == "") || stage0[orig] != "" {
			continue
		}
		matchesOrig := (u.stage2 != "" && u.stage2 == hEntry) || (u.stage3 != "" && u.stage3 == bEntry)
		if !uKnown || matchesOrig {
			out = append(out, orig)
		}
	}
	return out
}

func (r Repo) treePaths(ctx context.Context, rev string) ([]string, error) {
	out, err := r.git(ctx, "ls-tree", "-r", "-z", "--name-only", rev)
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, p := range strings.Split(string(out), "\x00") {
		if p != "" {
			paths = append(paths, p)
		}
	}
	return paths, nil
}

type mergeWrite struct {
	rel  string
	src  string
	info fs.FileInfo
}

func syncMergedWorkTree(ctx context.Context, prep Repo, dstDir, headSHA string, conflicts []string) error {
	diffOut, err := prep.git(ctx, append(append([]string{"diff"}, diffArgs...), "--name-only", "-z", "--no-renames", headSHA)...)
	if err != nil {
		return err
	}
	otherOut, err := prep.git(ctx, "ls-files", "-z", "--others")
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	var touched []string
	addPath := func(p string) {
		if p != "" && !strings.EqualFold(p, ".git") && !seen[p] {
			seen[p] = true
			touched = append(touched, p)
		}
	}
	for _, p := range strings.Split(string(diffOut)+string(otherOut), "\x00") {
		addPath(p)
	}
	for _, p := range conflicts {
		addPath(p)
	}
	sort.Strings(touched)

	srcRoot, err := os.OpenRoot(filepath.Clean(prep.WorkTree))
	if err != nil {
		return err
	}
	defer srcRoot.Close()

	dstRoot, err := os.OpenRoot(filepath.Clean(dstDir))
	if err != nil {
		return err
	}
	defer dstRoot.Close()

	var removals []string
	var writes []mergeWrite
	for _, rawRel := range touched {
		rel, err := cleanMergeRel(rawRel)
		if err != nil {
			return err
		}
		info, exists, err := lstatUnderRealDirs(srcRoot, rel)
		if err != nil {
			return err
		}
		if !exists {
			removals = append(removals, rel)
			continue
		}
		writes = append(writes, mergeWrite{rel: rel, src: filepath.Join(prep.WorkTree, rel), info: info})
	}
	for i := len(removals) - 1; i >= 0; i-- {
		if err := removeUnderRealDirs(dstRoot, removals[i]); err != nil {
			return err
		}
	}
	for _, w := range writes {
		if err := copyEntry(dstRoot, w.src, w.rel, w.info); err != nil {
			return err
		}
	}
	return nil
}

// TreeSHA returns the git tree SHA of the current working tree staged atop
// HEAD using a temporary index, leaving HEAD and the real index untouched.
func (r Repo) TreeSHA(ctx context.Context) (string, error) {
	tmpDir, err := os.MkdirTemp(filepath.Dir(r.GitDir), "tree-index-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmpDir)
	env := proc.CleanEnv(append(append([]string{}, safeEnv...), "GIT_INDEX_FILE="+filepath.Join(tmpDir, "index"))...)
	if _, err := run(ctx, env, "--git-dir="+r.GitDir, "read-tree", "HEAD"); err != nil {
		return "", err
	}
	if _, err := run(ctx, env, "--git-dir="+r.GitDir, "--work-tree="+r.WorkTree, "add", "--all"); err != nil {
		return "", err
	}
	if err := r.stageIgnoredSyncPaths(ctx, env); err != nil {
		return "", err
	}
	out, err := run(ctx, env, "--git-dir="+r.GitDir, "write-tree")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func (r Repo) writeSyncPaths(ctx context.Context, prep Repo, headSHA string) error {
	headPaths, err := r.treePaths(ctx, headSHA)
	if err != nil {
		return err
	}
	prepOut, err := prep.git(ctx, "ls-files", "-z")
	if err != nil {
		return err
	}
	headSet := make(map[string]bool, len(headPaths))
	for _, p := range headPaths {
		headSet[p] = true
	}
	seen := map[string]bool{}
	var added []string
	for _, p := range strings.Split(string(prepOut), "\x00") {
		if p != "" && !headSet[p] && !seen[p] {
			seen[p] = true
			added = append(added, p)
		}
	}
	sort.Strings(added)
	dest := filepath.Join(r.GitDir, syncPathsFile)
	if len(added) == 0 {
		if err := os.Remove(dest); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	return os.WriteFile(dest, []byte(strings.Join(added, "\x00")), layout.FileMode)
}

func (r Repo) ignoredSyncPaths(ctx context.Context, env []string) ([]string, error) {
	raw, err := os.ReadFile(filepath.Join(r.GitDir, syncPathsFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 {
		return nil, nil
	}
	root, err := os.OpenRoot(filepath.Clean(r.WorkTree))
	if err != nil {
		return nil, err
	}
	defer root.Close()
	var present []string
	for _, p := range strings.Split(string(raw), "\x00") {
		if p == "" {
			continue
		}
		cleanRel, err := cleanMergeRel(p)
		if err != nil {
			continue
		}
		info, exists, err := lstatUnderRealDirs(root, cleanRel)
		if err != nil {
			return nil, err
		}
		if exists && !info.IsDir() {
			present = append(present, p)
		}
	}
	if len(present) == 0 {
		return nil, nil
	}
	stdin := []byte(strings.Join(present, "\x00") + "\x00")
	args := []string{"-C", r.WorkTree, "--git-dir=" + r.GitDir, "--work-tree=" + r.WorkTree, "check-ignore", "--no-index", "-z", "--stdin"}
	out, err := runInput(ctx, env, stdin, args...)
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
			return nil, nil
		}
		return nil, err
	}
	var ignored []string
	seen := map[string]bool{}
	for _, p := range strings.Split(string(out), "\x00") {
		if p != "" && !seen[p] {
			seen[p] = true
			ignored = append(ignored, p)
		}
	}
	sort.Strings(ignored)
	return ignored, nil
}

func (r Repo) stageIgnoredSyncPaths(ctx context.Context, env []string) error {
	ignored, err := r.ignoredSyncPaths(ctx, env)
	if err != nil || len(ignored) == 0 {
		return err
	}
	prefix := []string{"-C", r.WorkTree, "--git-dir=" + r.GitDir, "--work-tree=" + r.WorkTree, "--literal-pathspecs", "add", "--force", "--"}
	for start := 0; start < len(ignored); start += gitArgBatch {
		batch := ignored[start:min(start+gitArgBatch, len(ignored))]
		if _, err := run(ctx, env, append(slices.Clone(prefix), batch...)...); err != nil {
			return err
		}
	}
	return nil
}

// DiffTreePaths returns the sorted unique repository-relative paths that differ
// between fromTree and toTree without following renames.
func (r Repo) DiffTreePaths(ctx context.Context, fromTree, toTree string) ([]string, error) {
	if !objectName.MatchString(fromTree) || !objectName.MatchString(toTree) {
		return nil, fmt.Errorf("diff trees: invalid object ID")
	}
	if fromTree == toTree {
		return nil, nil
	}
	args := append(append([]string{"diff"}, diffArgs...), "--name-only", "-z", "--no-renames", fromTree, toTree, "--")
	out, err := r.git(ctx, args...)
	if err != nil {
		return nil, fmt.Errorf("diff trees %s %s: %w", fromTree, toTree, err)
	}
	var paths []string
	seen := map[string]bool{}
	for _, p := range strings.Split(string(out), "\x00") {
		if p != "" && !seen[p] {
			seen[p] = true
			paths = append(paths, p)
		}
	}
	sort.Strings(paths)
	return paths, nil
}
