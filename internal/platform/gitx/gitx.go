// Package gitx holds the git operations the worker performs itself. The agent
// never writes to git: it leaves its change in the working tree, and the worker
// reads and packages it from there.
//
// The agent can write anything in the work tree, including a .git file or
// directory there, and the worker's git runs outside agy's sandbox. So the git
// directory lives outside the work tree, where the agent can't write, every
// command names it explicitly, and system and global config are ignored.
package gitx

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/proc"
)

// Repo is a checkout whose git directory is kept outside the work tree.
type Repo struct {
	GitDir   string
	WorkTree string
	// HeldFn, when non-nil, classifies review-held paths so PrepareMerge
	// records their clean 3-way merge baselines in MergePrep.HeldBlobs.
	HeldFn func(string) bool
}

// Env makes a child process (a check, or the CodeRabbit CLI) use the trusted
// git directory rather than whatever the work tree's .git now points at.
func (r Repo) Env() []string {
	return append([]string{"GIT_DIR=" + r.GitDir, "GIT_WORK_TREE=" + r.WorkTree}, safeEnv...)
}

var safeEnv = []string{"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0"}

// safeArgs switch off every way a config file could make git run a program
// while the worker inspects the tree.
var safeArgs = []string{"-c", "core.fsmonitor=false", "-c", "core.hooksPath=/dev/null"}

// diffArgs make diff output independent of config and attributes.
var diffArgs = []string{"--no-ext-diff", "--no-textconv", "--no-color", "--src-prefix=a/", "--dst-prefix=b/"}

func run(ctx context.Context, env []string, args ...string) ([]byte, error) {
	return runInput(ctx, env, nil, args...)
}

func runInput(ctx context.Context, env []string, stdin []byte, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", append(append([]string{}, safeArgs...), args...)...)
	cmd.Env = env
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	proc.Group(cmd, 5*time.Second)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		// git hides a URL's user and password in what it says itself.
		shown := make([]string, len(args))
		for i, a := range args {
			shown[i] = Redacted(a)
		}
		if said := strings.TrimSpace(stderr.String()); said != "" {
			return nil, fmt.Errorf("git %s: %s: %w", strings.Join(shown, " "), said, err)
		}
		return nil, fmt.Errorf("git %s: %w", strings.Join(shown, " "), err)
	}
	return stdout.Bytes(), nil
}

// Redacted is url with the user and password it may hold hidden, as git
// hides them, for a message: a token can be written into a clone URL.
func Redacted(url string) string {
	scheme, rest, ok := strings.Cut(url, "://")
	if !ok {
		return url
	}
	host := rest
	if end := strings.IndexAny(rest, "/?#"); end >= 0 {
		host = rest[:end]
	}
	at := strings.LastIndex(host, "@")
	if at < 0 {
		return url
	}
	return scheme + "://***@" + rest[at+1:]
}

func (r Repo) git(ctx context.Context, args ...string) ([]byte, error) {
	full := append([]string{"--git-dir=" + r.GitDir, "--work-tree=" + r.WorkTree}, args...)
	return run(ctx, proc.CleanEnv(safeEnv...), full...)
}

// Clone makes a shallow clone of one branch, with the git directory at
// r.GitDir. It keeps the inherited environment so SSH agent auth still works.
func Clone(ctx context.Context, url, branch string, r Repo) error {
	env := append(proc.CleanEnv(safeEnv...), sshEnv()...)
	clone := []string{"clone", "--quiet", "--depth", "1", "--branch", branch, "--separate-git-dir=" + r.GitDir, "--", url, r.WorkTree}
	_, err := run(ctx, env, clone...)
	return err
}

// HeadSHA returns the commit HEAD points at in the trusted git directory.
func (r Repo) HeadSHA(ctx context.Context) (string, error) {
	out, err := r.git(ctx, "rev-parse", "HEAD")
	return strings.TrimSpace(string(out)), err
}

// Changed lists every path that differs from base: committed, staged and
// unstaged changes to tracked files, plus untracked files that aren't
// ignored (and any ignored files introduced by a prepared base sync). It
// measures against the same base as Patch. Renames are split into a deletion
// and an addition, so both paths are listed. Other ignored files are not
// listed; the run checks protected paths on disk as well, for that reason.
func (r Repo) Changed(ctx context.Context, base string) ([]string, error) {
	tracked, err := r.git(ctx, append(append([]string{"diff"}, diffArgs...), "--name-only", "-z", "--no-renames", base)...)
	if err != nil {
		return nil, err
	}
	untracked, err := r.git(ctx, "ls-files", "-z", "--others", "--exclude-standard")
	if err != nil {
		return nil, err
	}
	ignoredSync, err := r.ignoredSyncPaths(ctx, proc.CleanEnv(safeEnv...))
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var paths []string
	for _, p := range strings.Split(string(tracked)+string(untracked), "\x00") {
		if p != "" && !seen[p] {
			seen[p] = true
			paths = append(paths, p)
		}
	}
	for _, p := range ignoredSync {
		if p != "" && !seen[p] {
			seen[p] = true
			paths = append(paths, p)
		}
	}
	return paths, nil
}

// TrackedFiles returns the sorted list of unique repository-relative tracked
// file paths from the index in r's isolated git directory.
func (r Repo) TrackedFiles(ctx context.Context) ([]string, error) {
	out, err := r.git(ctx, "ls-files", "-z")
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var paths []string
	for _, p := range strings.Split(string(out), "\x00") {
		if p != "" && !seen[p] {
			seen[p] = true
			paths = append(paths, p)
		}
	}
	slices.Sort(paths)
	return paths, nil
}

// TreeFiles returns the sorted list of unique repository-relative regular file
// paths (mode 100644 or 100755 blobs, skipping symlinks and submodules) present
// in commit or tree rev without reading the working tree.
func (r Repo) TreeFiles(ctx context.Context, rev string) ([]string, error) {
	if strings.TrimSpace(rev) == "" || strings.HasPrefix(rev, "-") {
		return nil, fmt.Errorf("invalid revision %q", rev)
	}
	out, err := r.git(ctx, "ls-tree", "-r", "-z", rev)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var paths []string
	for _, rec := range strings.Split(string(out), "\x00") {
		meta, p, ok := strings.Cut(rec, "\t")
		if !ok || p == "" || seen[p] {
			continue
		}
		fields := strings.Fields(meta)
		if len(fields) != 3 || fields[1] != "blob" || (fields[0] != "100644" && fields[0] != "100755") {
			continue
		}
		seen[p] = true
		paths = append(paths, p)
	}
	slices.Sort(paths)
	return paths, nil
}

// DiffStat returns a color-free git diff --stat between fromRev and toRev
// using the repository's hardened git invocation.
func (r Repo) DiffStat(ctx context.Context, fromRev, toRev string) (string, error) {
	if strings.TrimSpace(fromRev) == "" || strings.HasPrefix(fromRev, "-") {
		return "", fmt.Errorf("invalid revision %q", fromRev)
	}
	if strings.TrimSpace(toRev) == "" || strings.HasPrefix(toRev, "-") {
		return "", fmt.Errorf("invalid revision %q", toRev)
	}
	out, err := r.git(ctx, "diff", "--stat", "--no-color", "--no-ext-diff", "--no-textconv", fromRev, toRev, "--")
	if err != nil {
		return "", err
	}
	return string(out), nil
}

// Patch stages everything (plus any ignored files introduced by a prepared
// base sync) and returns a binary diff against base, plus the list of changed
// files.
func (r Repo) Patch(ctx context.Context, base string) ([]byte, []string, error) {
	patch, files, _, err := r.PatchWithTree(ctx, base)
	return patch, files, err
}

// PatchWithTree stages everything (plus any ignored files introduced by a
// prepared base sync) once, captures the staged index as a tree object, and
// returns a binary diff and changed-file list from base to that tree SHA.
func (r Repo) PatchWithTree(ctx context.Context, base string) ([]byte, []string, string, error) {
	if _, err := r.git(ctx, "add", "--all"); err != nil {
		return nil, nil, "", err
	}
	if err := r.stageIgnoredSyncPaths(ctx, proc.CleanEnv(safeEnv...)); err != nil {
		return nil, nil, "", err
	}
	treeOut, err := r.git(ctx, "write-tree")
	if err != nil {
		return nil, nil, "", err
	}
	treeSHA := strings.TrimSpace(string(treeOut))
	patch, err := r.git(ctx, append(append([]string{"diff"}, diffArgs...), "--binary", base, treeSHA, "--")...)
	if err != nil {
		return nil, nil, "", err
	}
	names, err := r.git(ctx, append(append([]string{"diff"}, diffArgs...), "--name-only", "-z", "--no-renames", base, treeSHA, "--")...)
	if err != nil {
		return nil, nil, "", err
	}
	var files []string
	for _, n := range strings.Split(string(names), "\x00") {
		if n != "" {
			files = append(files, n)
		}
	}
	return patch, files, treeSHA, nil
}

// Apply applies patchFile to the working tree using the trusted git directory.
func (r Repo) Apply(ctx context.Context, patchFile string) error {
	if abs, err := filepath.Abs(patchFile); err == nil {
		patchFile = abs
	}
	full := []string{"-C", r.WorkTree, "--git-dir=" + r.GitDir, "--work-tree=" + r.WorkTree, "apply", "--whitespace=nowarn", "--", patchFile}
	_, err := run(ctx, proc.CleanEnv(safeEnv...), full...)
	return err
}

// PatchFile is one path a patch touches when staged against a base commit,
// independent of .gitignore rules and working-tree setup files.
type PatchFile struct {
	Status  byte   // A, M, D or T
	OldMode string // 000000 for additions
	Mode    string // 120000 is a symlink, 160000 a submodule
	Path    string
	After   []byte // staged post-image bytes when Status != 'D' and Mode != "160000"
}

// InspectPatch stages patchFile into a temporary index rooted at base, leaving
// both the checkout and the repository's real index untouched, and returns
// every path, mode and post-image blob the patch produces, including paths
// matched by .gitignore.
func (r Repo) InspectPatch(ctx context.Context, base, patchFile string) ([]PatchFile, error) {
	files, _, err := r.inspectPatch(ctx, base, patchFile, false)
	return files, err
}

// CommitPatch stages patchFile into a temporary index rooted at base as
// InspectPatch does and, when at least one path changed, writes a synthetic
// commit object parented at base into r.GitDir without moving HEAD, updating
// any ref, or modifying r.WorkTree.
func (r Repo) CommitPatch(ctx context.Context, base, patchFile string) ([]PatchFile, string, error) {
	return r.inspectPatch(ctx, base, patchFile, true)
}

func (r Repo) inspectPatch(ctx context.Context, base, patchFile string, commit bool) ([]PatchFile, string, error) {
	if abs, err := filepath.Abs(patchFile); err == nil {
		patchFile = abs
	}
	tmpDir, err := os.MkdirTemp(filepath.Dir(r.GitDir), "patch-index-*")
	if err != nil {
		return nil, "", err
	}
	defer os.RemoveAll(tmpDir)
	env := proc.CleanEnv(append(append([]string{}, safeEnv...), "GIT_INDEX_FILE="+filepath.Join(tmpDir, "index"))...)
	if _, err := run(ctx, env, "--git-dir="+r.GitDir, "read-tree", base); err != nil {
		return nil, "", err
	}
	apply := []string{"-C", r.WorkTree, "--git-dir=" + r.GitDir, "--work-tree=" + r.WorkTree, "apply", "--cached", "--whitespace=nowarn", "--", patchFile}
	if _, err := run(ctx, env, apply...); err != nil {
		return nil, "", err
	}
	out, err := run(ctx, env, "--git-dir="+r.GitDir, "diff", "--cached", "--no-ext-diff", "--raw", "--full-index", "-z", "--no-renames", base)
	if err != nil {
		return nil, "", err
	}
	fields := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	var files []PatchFile
	for i := 0; i+1 < len(fields); i += 2 {
		meta := strings.Fields(strings.TrimPrefix(fields[i], ":"))
		if len(meta) != 5 || meta[4] == "" {
			return nil, "", fmt.Errorf("unexpected diff entry %q", fields[i])
		}
		pf := PatchFile{Status: meta[4][0], OldMode: meta[0], Mode: meta[1], Path: fields[i+1]}
		if pf.Status != 'D' && pf.Mode != "160000" {
			after, err := run(ctx, env, "--git-dir="+r.GitDir, "cat-file", "blob", meta[3])
			if err != nil {
				return nil, "", err
			}
			pf.After = after
		}
		files = append(files, pf)
	}
	if !commit || len(files) == 0 {
		return files, "", nil
	}
	treeOut, err := run(ctx, env, "--git-dir="+r.GitDir, "write-tree")
	if err != nil {
		return nil, "", err
	}
	commitEnv := append(append([]string{}, env...),
		"GIT_AUTHOR_NAME=agy",
		"GIT_AUTHOR_EMAIL=agy@localhost",
		"GIT_COMMITTER_NAME=agy",
		"GIT_COMMITTER_EMAIL=agy@localhost",
		"GIT_AUTHOR_DATE=@0 +0000",
		"GIT_COMMITTER_DATE=@0 +0000",
	)
	commitOut, err := run(ctx, commitEnv, "--git-dir="+r.GitDir, "commit-tree", strings.TrimSpace(string(treeOut)), "-p", base, "-m", "seed")
	if err != nil {
		return nil, "", err
	}
	return files, strings.TrimSpace(string(commitOut)), nil
}

// Blob returns a file's content at rev, or nil when rev has no file at path.
func (r Repo) Blob(ctx context.Context, rev, path string) ([]byte, error) {
	// Literal pathspecs, so a path such as ":/x" or ":(glob)*" is a name.
	out, err := r.git(ctx, "--literal-pathspecs", "ls-tree", "-z", "--full-tree", rev, "--", path)
	if err != nil {
		return nil, err
	}
	// Each entry is "<mode> <type> <object>\t<path>".
	meta, _, ok := strings.Cut(string(out), "\t")
	fields := strings.Fields(meta)
	if !ok || len(fields) != 3 || fields[1] != "blob" {
		return nil, nil
	}
	return r.git(ctx, "cat-file", "blob", fields[2])
}

// TargetEntryKind classifies a repository tree entry resolved by TargetBlobs.
type TargetEntryKind int

const (
	// TargetAbsent means the path does not exist at the inspected commit.
	TargetAbsent TargetEntryKind = iota
	// TargetBlob means the path is a regular file (mode 100644 or 100755) with
	// a 40-character hexadecimal blob SHA.
	TargetBlob
	// TargetNonBlob means the path exists at the inspected commit but is not a
	// regular file (for example, a directory, symlink, or submodule).
	TargetNonBlob
)

// TargetEntry records the tree entry found for one path at a commit.
type TargetEntry struct {
	Kind    TargetEntryKind
	BlobSHA string
}

// TargetBlobs resolves paths at rev using batched literal-pathspec ls-tree
// queries with --, returning regular-file blob SHAs (mode 100644 or 100755)
// while distinguishing non-blob entries (directories, symlinks, submodules)
// from absent paths.
func (r Repo) TargetBlobs(ctx context.Context, rev string, paths []string) (map[string]TargetEntry, error) {
	seenReq := make(map[string]bool, len(paths))
	pending := make([]string, 0, len(paths))
	for _, p := range paths {
		if p == "" || strings.IndexByte(p, 0) >= 0 || seenReq[p] {
			continue
		}
		seenReq[p] = true
		pending = append(pending, p)
	}
	if len(pending) == 0 {
		return map[string]TargetEntry{}, nil
	}
	results := make(map[string]TargetEntry, len(pending))
	for start := 0; start < len(pending); start += gitArgBatch {
		end := min(start+gitArgBatch, len(pending))
		batch := pending[start:end]
		args := make([]string, 0, 7+len(batch))
		args = append(args, "--literal-pathspecs", "ls-tree", "-t", "-z", "--full-tree", rev, "--")
		args = append(args, batch...)
		out, err := r.git(ctx, args...)
		if err != nil {
			return nil, err
		}
		for _, rec := range strings.Split(string(out), "\x00") {
			meta, p, ok := strings.Cut(rec, "\t")
			if !ok || !seenReq[p] {
				continue
			}
			fields := strings.Fields(meta)
			if len(fields) != 3 {
				continue
			}
			mode, kind, obj := fields[0], fields[1], fields[2]
			if (mode == "100644" || mode == "100755") && kind == "blob" && isHex40(obj) {
				results[p] = TargetEntry{Kind: TargetBlob, BlobSHA: obj}
				continue
			}
			results[p] = TargetEntry{Kind: TargetNonBlob}
		}
	}
	return results, nil
}

func isHex40(s string) bool {
	if len(s) != 40 {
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

// Reach checks that url can be read, and has branch, the way Clone reads it:
// with the SSH agent alone, and no git config, the user's or that of a
// repository around the working directory. ls-remote looks for one there,
// where clone doesn't, and GIT_DIR=/dev/null stops it.
func Reach(ctx context.Context, url, branch string) error {
	ref := "refs/heads/" + branch
	env := append(append(proc.CleanEnv(safeEnv...), sshEnv()...), "GIT_DIR=/dev/null")
	out, err := run(ctx, env, "ls-remote", "--", url, ref)
	if err != nil {
		return err
	}
	// ls-remote matches the ends of names, so refs/x/refs/heads/main
	// answers for main, and a pattern in branch for any branch.
	for _, line := range strings.Split(string(out), "\n") {
		if _, name, _ := strings.Cut(line, "\t"); name == ref {
			return nil
		}
	}
	return fmt.Errorf("%w %s at %s", ErrNoBranch, branch, Redacted(url))
}

// ErrNoBranch is Reach's answer for a repo without the branch.
var ErrNoBranch = errors.New("no branch")

// MaxExpandedAliases bounds reverse symlink alias expansion for a single path.
// Callers treat an incomplete expansion (exceeding MaxExpandedAliases or
// maxAliasDepth) as fail-closed.
const (
	MaxExpandedAliases = 256
	maxAliasDepth      = 8
)

// SymlinkMapping records a tracked symlink Link in the repository and its
// canonical repo-relative Target inside the checkout.
type SymlinkMapping struct {
	Link   string
	Target string
}

// TreeSymlinks reads tracked 120000 symlink entries across revs and resolves
// each in-repo symlink to its repo-relative target. Symlinks that escape the
// repository root or loop are ignored.
func (r Repo) TreeSymlinks(ctx context.Context, revs ...string) ([]SymlinkMapping, error) {
	return r.TreeSymlinksFold(ctx, false, revs...)
}

// TreeSymlinksFold is TreeSymlinks with optional case-insensitive intermediate
// symlink matching for case-insensitive checkouts.
func (r Repo) TreeSymlinksFold(ctx context.Context, foldCase bool, revs ...string) ([]SymlinkMapping, error) {
	seen := map[SymlinkMapping]bool{}
	var out []SymlinkMapping
	for _, rev := range revs {
		if rev == "" {
			continue
		}
		rawLinks, err := r.rawTreeSymlinks(ctx, rev)
		if err != nil {
			return nil, err
		}
		for _, m := range ResolveRepoSymlinksFold(rawLinks, foldCase) {
			if !seen[m] {
				seen[m] = true
				out = append(out, m)
			}
		}
	}
	return out, nil
}

// IndexSymlinksFold reads stage-0 120000 symlink entries from the repository
// index and resolves each in-repo symlink to its repo-relative target.
func (r Repo) IndexSymlinksFold(ctx context.Context, foldCase bool) ([]SymlinkMapping, error) {
	ls, err := r.git(ctx, "ls-files", "-s", "-z")
	if err != nil {
		return nil, err
	}
	rawLinks := map[string]string{}
	for _, entry := range strings.Split(string(ls), "\x00") {
		meta, p, ok := strings.Cut(entry, "\t")
		if !ok || p == "" {
			continue
		}
		fields := strings.Fields(meta)
		if len(fields) != 3 || fields[0] != "120000" || fields[2] != "0" {
			continue
		}
		target, err := r.git(ctx, "cat-file", "blob", fields[1])
		if err != nil {
			return nil, err
		}
		rawLinks[p] = string(target)
	}
	return ResolveRepoSymlinksFold(rawLinks, foldCase), nil
}

// EscapingSymlinks returns sorted tracked 120000 symlink paths across revs
// whose targets resolve outside the repository root, exhaust the symlink hop
// limit without proving containment, contain NUL bytes, or traverse a .git
// segment.
func (r Repo) EscapingSymlinks(ctx context.Context, revs ...string) ([]string, error) {
	return r.EscapingSymlinksFold(ctx, false, revs...)
}

// EscapingSymlinksFold is EscapingSymlinks with optional case-insensitive
// intermediate symlink lookup for case-insensitive checkouts.
func (r Repo) EscapingSymlinksFold(ctx context.Context, foldCase bool, revs ...string) ([]string, error) {
	seen := map[string]bool{}
	var out []string
	for _, rev := range revs {
		if rev == "" {
			continue
		}
		rawLinks, err := r.rawTreeSymlinks(ctx, rev)
		if err != nil {
			return nil, err
		}
		for _, link := range escapingRawLinks(rawLinks, foldCase) {
			if !seen[link] {
				seen[link] = true
				out = append(out, link)
			}
		}
	}
	sort.Strings(out)
	return out, nil
}

// EscapingIndexSymlinksFold returns sorted 120000 symlink paths in the
// repository index whose targets escape the repository root in the merged
// index topology (including unmerged symlink stages).
func (r Repo) EscapingIndexSymlinksFold(ctx context.Context, foldCase bool) ([]string, error) {
	ls, err := r.git(ctx, "ls-files", "-s", "-z")
	if err != nil {
		return nil, err
	}
	stage0 := map[string]string{}
	type stageLink struct{ path, target string }
	var unmerged []stageLink
	for _, entry := range strings.Split(string(ls), "\x00") {
		meta, p, ok := strings.Cut(entry, "\t")
		if !ok || p == "" {
			continue
		}
		fields := strings.Fields(meta)
		if len(fields) != 3 || fields[0] != "120000" {
			continue
		}
		target, err := r.git(ctx, "cat-file", "blob", fields[1])
		if err != nil {
			return nil, err
		}
		if fields[2] == "0" {
			stage0[p] = string(target)
		} else {
			unmerged = append(unmerged, stageLink{path: p, target: string(target)})
		}
	}
	seen := map[string]bool{}
	out := escapingRawLinks(stage0, foldCase)
	for _, p := range out {
		seen[p] = true
	}
	for _, sl := range unmerged {
		if seen[sl.path] {
			continue
		}
		merged := make(map[string]string, len(stage0)+1)
		for k, v := range stage0 {
			merged[k] = v
		}
		merged[sl.path] = sl.target
		keys := make([]string, 0, len(merged))
		for k := range merged {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		if escapesRepoRoot(sl.path, keys, merged, foldCase, 0) {
			seen[sl.path] = true
			out = append(out, sl.path)
		}
	}
	sort.Strings(out)
	return out, nil
}

func escapingRawLinks(rawLinks map[string]string, foldCase bool) []string {
	if len(rawLinks) == 0 {
		return nil
	}
	keys := make([]string, 0, len(rawLinks))
	for k := range rawLinks {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var out []string
	for _, link := range keys {
		if escapesRepoRoot(link, keys, rawLinks, foldCase, 0) {
			out = append(out, link)
		}
	}
	return out
}

func (r Repo) rawTreeSymlinks(ctx context.Context, rev string) (map[string]string, error) {
	ls, err := r.git(ctx, "ls-tree", "-r", "-z", "--full-tree", rev)
	if err != nil {
		return nil, err
	}
	rawLinks := map[string]string{}
	for _, entry := range strings.Split(string(ls), "\x00") {
		meta, p, ok := strings.Cut(entry, "\t")
		if !ok || p == "" {
			continue
		}
		fields := strings.Fields(meta)
		if len(fields) != 3 || fields[0] != "120000" || fields[1] != "blob" {
			continue
		}
		target, err := r.git(ctx, "cat-file", "blob", fields[2])
		if err != nil {
			return nil, err
		}
		rawLinks[p] = string(target)
	}
	return rawLinks, nil
}

// MergeSymlinkMappings combines two symlink mapping slices in order, omitting
// duplicates.
func MergeSymlinkMappings(a, b []SymlinkMapping) []SymlinkMapping {
	if len(b) == 0 {
		return a
	}
	seen := make(map[SymlinkMapping]bool, len(a)+len(b))
	out := make([]SymlinkMapping, 0, len(a)+len(b))
	for _, list := range [][]SymlinkMapping{a, b} {
		for _, m := range list {
			if !seen[m] {
				seen[m] = true
				out = append(out, m)
			}
		}
	}
	return out
}

// ResolveRepoSymlinks resolves raw Link -> Target entries inside the repository
// root, rejecting absolute targets, '..' escapes above root, and loops.
func ResolveRepoSymlinks(rawLinks map[string]string) []SymlinkMapping {
	return ResolveRepoSymlinksFold(rawLinks, false)
}

// ResolveRepoSymlinksFold is ResolveRepoSymlinks with optional case-insensitive
// intermediate link lookup.
func ResolveRepoSymlinksFold(rawLinks map[string]string, foldCase bool) []SymlinkMapping {
	if len(rawLinks) == 0 {
		return nil
	}
	keys := make([]string, 0, len(rawLinks))
	for k := range rawLinks {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var out []SymlinkMapping
	for _, link := range keys {
		seenTarget := ""
		if target, ok := evalRepoPathFold(link, keys, rawLinks, false, 0); ok && target != "" && target != link {
			seenTarget = target
			out = append(out, SymlinkMapping{Link: link, Target: target})
		}
		if foldCase {
			if target, ok := evalRepoPathFold(link, keys, rawLinks, true, 0); ok && target != "" && target != link && target != seenTarget {
				out = append(out, SymlinkMapping{Link: link, Target: target})
			}
		}
	}
	return out
}

func isGitPathSeg(seg string) bool {
	trimmed := strings.TrimRight(strings.ToLower(seg), ". ")
	return trimmed == ".git"
}

const maxRepoSymlinkHops = 40

func escapesRepoRoot(p string, sortedKeys []string, rawLinks map[string]string, foldCase bool, hops int) bool {
	if hops > maxRepoSymlinkHops {
		return true
	}
	if strings.HasPrefix(p, "/") || strings.IndexByte(p, 0) >= 0 {
		return true
	}
	segs := strings.Split(p, "/")
	var built []string
	for i, seg := range segs {
		switch seg {
		case "", ".":
			continue
		case "..":
			if len(built) == 0 {
				return true
			}
			built = built[:len(built)-1]
			continue
		}
		if isGitPathSeg(seg) {
			return true
		}
		built = append(built, seg)
		prefix := strings.Join(built, "/")
		rawTarget, isLink := lookupRawLink(prefix, sortedKeys, rawLinks, foldCase)
		if !isLink {
			continue
		}
		if rawTarget == "" || strings.HasPrefix(rawTarget, "/") || strings.IndexByte(rawTarget, 0) >= 0 {
			return true
		}
		joined := rawTarget
		if idx := strings.LastIndexByte(prefix, '/'); idx > 0 {
			joined = prefix[:idx] + "/" + rawTarget
		}
		if i+1 < len(segs) {
			joined += "/" + strings.Join(segs[i+1:], "/")
		}
		return escapesRepoRoot(joined, sortedKeys, rawLinks, foldCase, hops+1)
	}
	return false
}

func lookupRawLink(prefix string, sortedKeys []string, rawLinks map[string]string, foldCase bool) (string, bool) {
	if target, ok := rawLinks[prefix]; ok {
		return target, true
	}
	if !foldCase {
		return "", false
	}
	for _, k := range sortedKeys {
		if strings.EqualFold(k, prefix) {
			return rawLinks[k], true
		}
	}
	return "", false
}

func evalRepoPathFold(p string, sortedKeys []string, rawLinks map[string]string, foldCase bool, hops int) (string, bool) {
	if hops > maxRepoSymlinkHops || strings.HasPrefix(p, "/") || strings.IndexByte(p, 0) >= 0 {
		return "", false
	}
	segs := strings.Split(p, "/")
	var built []string
	for i, seg := range segs {
		switch seg {
		case "", ".":
			continue
		case "..":
			if len(built) == 0 {
				return "", false
			}
			built = built[:len(built)-1]
			continue
		}
		if isGitPathSeg(seg) {
			return "", false
		}
		built = append(built, seg)
		prefix := strings.Join(built, "/")
		rawTarget, isLink := lookupRawLink(prefix, sortedKeys, rawLinks, foldCase)
		if !isLink {
			continue
		}
		if hops == maxRepoSymlinkHops || rawTarget == "" || strings.HasPrefix(rawTarget, "/") || strings.IndexByte(rawTarget, 0) >= 0 {
			return "", false
		}
		joined := rawTarget
		if idx := strings.LastIndexByte(prefix, '/'); idx > 0 {
			joined = prefix[:idx] + "/" + rawTarget
		}
		if i+1 < len(segs) {
			joined += "/" + strings.Join(segs[i+1:], "/")
		}
		return evalRepoPathFold(joined, sortedKeys, rawLinks, foldCase, hops+1)
	}
	if len(built) == 0 {
		return ".", true
	}
	return strings.Join(built, "/"), true
}

// AliasesForPath returns realPath plus every repo-relative alias path that
// resolves to realPath through committed symlinks in mappings, up to
// MaxExpandedAliases.
func AliasesForPath(realPath string, mappings []SymlinkMapping) []string {
	aliases, _ := AliasesForPathBounded(realPath, mappings, false)
	return aliases
}

type aliasExpansionItem struct {
	path string
	used []int
}

func matchTargetAlias(q string, m SymlinkMapping, foldCase bool) string {
	if m.Target == "." {
		return m.Link + "/" + q
	}
	if !foldCase {
		if q == m.Target {
			return m.Link
		}
		if strings.HasPrefix(q, m.Target+"/") {
			return m.Link + strings.TrimPrefix(q, m.Target)
		}
		return ""
	}
	suffix, exact, ok := matchPathPrefixFold(q, m.Target)
	if !ok {
		return ""
	}
	if exact {
		return m.Link
	}
	return m.Link + suffix
}

func matchPathPrefixFold(q, target string) (suffix string, exact, matched bool) {
	rem, tRem := q, target
	for {
		tSeg, tRest, tMore := strings.Cut(tRem, "/")
		qSeg, qRest, qMore := strings.Cut(rem, "/")
		if !strings.EqualFold(qSeg, tSeg) {
			return "", false, false
		}
		if !tMore {
			if !qMore {
				return "", true, true
			}
			return "/" + qRest, false, true
		}
		if !qMore {
			return "", false, false
		}
		tRem, rem = tRest, qRest
	}
}

// AliasesForPathBounded returns realPath plus repo-relative alias paths that
// resolve to realPath through mappings without revisiting the same symlink on a
// chain, bounded by MaxExpandedAliases and maxAliasDepth. complete is false
// when additional aliases existed beyond those bounds.
func AliasesForPathBounded(realPath string, mappings []SymlinkMapping, foldCase bool) ([]string, bool) {
	if realPath == "" {
		return nil, true
	}
	if len(mappings) == 0 {
		return []string{realPath}, true
	}
	seen := map[string]bool{realPath: true}
	out := []string{realPath}
	frontier := []aliasExpansionItem{{path: realPath}}
	complete := true
	for range maxAliasDepth {
		var next []aliasExpansionItem
		for _, item := range frontier {
			for idx, m := range mappings {
				if slices.Contains(item.used, idx) {
					continue
				}
				alias := matchTargetAlias(item.path, m, foldCase)
				if alias == "" || seen[alias] {
					continue
				}
				if len(out) >= MaxExpandedAliases {
					sort.Strings(out)
					return out, false
				}
				seen[alias] = true
				out = append(out, alias)
				usedNext := append(item.used[:len(item.used):len(item.used)], idx)
				next = append(next, aliasExpansionItem{path: alias, used: usedNext})
			}
		}
		if len(next) == 0 {
			frontier = nil
			break
		}
		frontier = next
	}
	if len(frontier) > 0 {
		complete = false
	}
	sort.Strings(out)
	return out, complete
}
