package gitx

import (
	"context"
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
)

func (r Repo) collectProtectedBlobs(ctx context.Context, prep Repo, headSHA, baseSHA string, protectedFn func(string) bool) (map[string]string, error) {
	blobs := map[string]string{}
	if protectedFn == nil {
		return blobs, nil
	}
	for _, rev := range []string{headSHA, baseSHA} {
		names, err := r.treePaths(ctx, rev)
		if err != nil {
			return nil, err
		}
		for _, p := range names {
			if protectedFn(p) {
				blobs[p] = ""
			}
		}
	}
	staged, err := prep.git(ctx, "ls-files", "-s", "-z")
	if err != nil {
		return nil, err
	}
	for _, entry := range strings.Split(string(staged), "\x00") {
		if entry == "" {
			continue
		}
		meta, p, ok := strings.Cut(entry, "\t")
		if !ok || !protectedFn(p) {
			continue
		}
		fields := strings.Fields(meta)
		if len(fields) == 3 && fields[2] == "0" {
			got, err := prep.workTreeEntry(ctx, p)
			if err != nil {
				return nil, err
			}
			blobs[p] = got
		}
	}
	return blobs, nil
}

func (r Repo) collectHeldBlobs(ctx context.Context, prep Repo, headSHA, baseSHA string, unmerged []unmergedEntry, prepStage0, headTree, baseTree map[string]string, heldFn func(string) bool) (map[string]string, error) {
	blobs, err := r.collectProtectedBlobs(ctx, prep, headSHA, baseSHA, heldFn)
	if err != nil {
		return nil, err
	}
	for _, u := range unmerged {
		matchedOrig := false
		for _, orig := range movedAsidePaths(u, prepStage0, headTree, baseTree) {
			if heldFn(orig) {
				blobs[orig] = "conflict"
				matchedOrig = true
			}
		}
		if !matchedOrig && heldFn(u.path) {
			blobs[u.path] = "conflict"
		}
	}
	return blobs, nil
}

func cleanMergeRel(p string) (string, error) {
	if p == "" || strings.HasPrefix(p, "/") || strings.ContainsRune(p, '\\') || strings.ContainsRune(p, 0) {
		return "", fmt.Errorf("unsafe merge path %q", p)
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." || seg == ".." || strings.EqualFold(seg, ".git") {
			return "", fmt.Errorf("unsafe merge path %q", p)
		}
	}
	return filepath.FromSlash(p), nil
}

func ancestorDirs(rel string) []string {
	dir := filepath.Dir(rel)
	if dir == "." || dir == "" {
		return nil
	}
	parts := strings.Split(filepath.ToSlash(dir), "/")
	out := make([]string, 0, len(parts))
	cur := ""
	for _, p := range parts {
		if cur == "" {
			cur = p
		} else {
			cur = filepath.Join(cur, p)
		}
		out = append(out, cur)
	}
	return out
}

func hasRealDirAncestors(root *os.Root, rel string) (bool, error) {
	for _, anc := range ancestorDirs(rel) {
		info, err := root.Lstat(anc)
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if !info.IsDir() {
			return false, nil
		}
	}
	return true, nil
}

func lstatUnderRealDirs(root *os.Root, rel string) (fs.FileInfo, bool, error) {
	ok, err := hasRealDirAncestors(root, rel)
	if err != nil || !ok {
		return nil, false, err
	}
	info, err := root.Lstat(rel)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return info, true, nil
}

func removeUnderRealDirs(root *os.Root, rel string) error {
	ok, err := hasRealDirAncestors(root, rel)
	if err != nil || !ok {
		return err
	}
	if err := removeInRoot(root, rel); err != nil {
		return err
	}
	pruneEmptyParents(root, rel)
	return nil
}

func removeInRoot(root *os.Root, rel string) error {
	info, err := root.Lstat(rel)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return root.Remove(rel)
	}
	f, err := root.Open(rel)
	if err != nil {
		return err
	}
	names, readErr := f.Readdirnames(-1)
	_ = f.Close()
	if readErr != nil {
		return readErr
	}
	for _, name := range names {
		if err := removeInRoot(root, filepath.Join(rel, name)); err != nil {
			return err
		}
	}
	return root.Remove(rel)
}

func copyEntry(dstRoot *os.Root, src, rel string, info fs.FileInfo) error {
	if err := clearBlockingAncestors(dstRoot, rel); err != nil {
		return err
	}
	if err := mkdirAllInRoot(dstRoot, rel); err != nil {
		return err
	}
	if info.IsDir() {
		curInfo, err := dstRoot.Lstat(rel)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if err == nil && !curInfo.IsDir() {
			if err := removeInRoot(dstRoot, rel); err != nil {
				return err
			}
			err = fs.ErrNotExist
		}
		if errors.Is(err, fs.ErrNotExist) {
			if err := dstRoot.Mkdir(rel, 0o755); err != nil {
				return err
			}
		}
		entries, err := os.ReadDir(src)
		if err != nil {
			return err
		}
		for _, d := range entries {
			subInfo, err := d.Info()
			if err != nil {
				return err
			}
			if err := copyEntry(dstRoot, filepath.Join(src, d.Name()), filepath.Join(rel, d.Name()), subInfo); err != nil {
				return err
			}
		}
		return nil
	}
	if err := removeInRoot(dstRoot, rel); err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		target, err := os.Readlink(src)
		if err != nil {
			return err
		}
		return dstRoot.Symlink(target, rel)
	}
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	perm := fs.FileMode(0o644)
	if info.Mode()&0o111 != 0 {
		perm = 0o755
	}
	file, err := dstRoot.OpenFile(rel, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	_, werr := file.Write(data)
	if cerr := file.Close(); werr == nil {
		werr = cerr
	}
	return werr
}

func clearBlockingAncestors(root *os.Root, rel string) error {
	for _, anc := range ancestorDirs(rel) {
		info, err := root.Lstat(anc)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return root.Remove(anc)
		}
	}
	return nil
}

func mkdirAllInRoot(root *os.Root, rel string) error {
	for _, anc := range ancestorDirs(rel) {
		info, err := root.Lstat(anc)
		if errors.Is(err, fs.ErrNotExist) {
			if err := root.Mkdir(anc, 0o755); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return fmt.Errorf("non-directory ancestor %q", anc)
		}
	}
	return nil
}

func pruneEmptyParents(root *os.Root, rel string) {
	ancs := ancestorDirs(rel)
	for i := len(ancs) - 1; i >= 0; i-- {
		cur := ancs[i]
		info, err := root.Lstat(cur)
		if err != nil || !info.IsDir() {
			return
		}
		f, err := root.Open(cur)
		if err != nil {
			return
		}
		names, readErr := f.Readdirnames(1)
		_ = f.Close()
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return
		}
		if len(names) > 0 {
			return
		}
		if root.Remove(cur) != nil {
			return
		}
	}
}

func workTreeCaseInsensitive(workTree string) bool {
	if workTree == "" {
		return false
	}
	lower, err1 := os.Lstat(filepath.Join(workTree, ".git"))
	upper, err2 := os.Lstat(filepath.Join(workTree, ".GIT"))
	if err1 != nil || err2 != nil {
		return false
	}
	return os.SameFile(lower, upper)
}

func wrapAliasMatch(fn func(string) bool, links []SymlinkMapping, foldCase bool) func(string) bool {
	if fn == nil || len(links) == 0 {
		return fn
	}
	return func(p string) bool {
		aliases, complete := AliasesForPathBounded(p, links, foldCase)
		if !complete {
			return true
		}
		return slices.ContainsFunc(aliases, fn)
	}
}

func wrapAliasHeldMatch(heldFn, protectedFn func(string) bool, links []SymlinkMapping, foldCase bool) func(string) bool {
	if heldFn == nil {
		return nil
	}
	return func(p string) bool {
		if protectedFn != nil && protectedFn(p) {
			return false
		}
		if len(links) == 0 {
			return heldFn(p)
		}
		aliases, _ := AliasesForPathBounded(p, links, foldCase)
		return slices.ContainsFunc(aliases, heldFn)
	}
}

func (r Repo) mergeSymlinks(ctx context.Context, base string, prep MergePrep, foldCase bool) ([]SymlinkMapping, error) {
	if len(prep.Symlinks) > 0 {
		return prep.Symlinks, nil
	}
	if base == "" {
		return nil, nil
	}
	return r.TreeSymlinksFold(ctx, foldCase, base)
}

// VerifyProtectedMerge checks that every protected path in r.WorkTree matches
// the exact clean 3-way merge recorded in prep, flagging any agent edit,
// creation, deletion, mode change, or rollback of an upstream BaseSHA update.
func (r Repo) VerifyProtectedMerge(ctx context.Context, base string, prep MergePrep, protectedFn func(string) bool) ([]string, error) {
	if protectedFn == nil {
		return nil, nil
	}
	foldCase := workTreeCaseInsensitive(r.WorkTree)
	links, err := r.mergeSymlinks(ctx, base, prep, foldCase)
	if err != nil {
		return nil, err
	}
	return r.verifyMergeBlobs(ctx, base, prep.ProtectedBlobs, wrapAliasMatch(protectedFn, links, foldCase))
}

// VerifyHeldMerge reports every review-held path in r.WorkTree that differs
// from a clean, unconflicted 3-way merge recorded in prep.HeldBlobs.
func (r Repo) VerifyHeldMerge(ctx context.Context, base string, prep MergePrep, heldFn func(string) bool) ([]string, error) {
	if heldFn == nil {
		return nil, nil
	}
	foldCase := workTreeCaseInsensitive(r.WorkTree)
	links, err := r.mergeSymlinks(ctx, base, prep, foldCase)
	if err != nil {
		return nil, err
	}
	rawMatch := wrapAliasMatch(heldFn, links, foldCase)
	matchFn := func(p string) bool {
		if prep.ProtectedBlobs != nil {
			if _, ok := prep.ProtectedBlobs[p]; ok {
				return false
			}
		}
		return rawMatch(p)
	}
	if prep.HeldBlobs == nil {
		changed, err := r.Changed(ctx, base)
		if err != nil {
			return nil, err
		}
		var out []string
		for _, p := range changed {
			if matchFn(p) {
				out = append(out, p)
			}
		}
		sort.Strings(out)
		return out, nil
	}
	return r.verifyMergeBlobs(ctx, base, prep.HeldBlobs, matchFn)
}

func (r Repo) verifyMergeBlobs(ctx context.Context, base string, expected map[string]string, matchFn func(string) bool) ([]string, error) {
	if matchFn == nil {
		return nil, nil
	}
	seen := map[string]bool{}
	var touched []string
	keys := make([]string, 0, len(expected))
	for k := range expected {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, p := range keys {
		got, err := r.workTreeEntry(ctx, p)
		if err != nil {
			return nil, err
		}
		if got != expected[p] {
			seen[p] = true
			touched = append(touched, p)
		}
	}
	changed, err := r.Changed(ctx, base)
	if err != nil {
		return nil, err
	}
	for _, p := range changed {
		if !matchFn(p) || seen[p] {
			continue
		}
		if _, known := expected[p]; !known {
			seen[p] = true
			touched = append(touched, p)
		}
	}
	sort.Strings(touched)
	return touched, nil
}

func (r Repo) workTreeEntry(ctx context.Context, rel string) (string, error) {
	cleanRel, err := cleanMergeRel(rel)
	if err != nil {
		return "", err
	}
	root, err := os.OpenRoot(filepath.Clean(r.WorkTree))
	if err != nil {
		return "", err
	}
	defer root.Close()
	for range 3 {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		info, exists, err := lstatUnderRealDirs(root, cleanRel)
		if err != nil || !exists || info.IsDir() {
			return "", err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			target, err := root.Readlink(cleanRel)
			if err != nil {
				if isReplacedPathErr(err) || errors.Is(err, syscall.EINVAL) || errors.Is(err, syscall.ENOTDIR) {
					continue
				}
				return "", err
			}
			oid, err := r.hashBytes(ctx, []byte(target))
			if err != nil {
				return "", err
			}
			return "120000:" + oid, nil
		}
		if !info.Mode().IsRegular() {
			return "other:" + info.Mode().String(), nil
		}
		data, fileMode, ok, err := readRegularInRoot(ctx, root, cleanRel)
		if err != nil {
			return "", err
		}
		if !ok {
			continue
		}
		oid, err := r.hashBytes(ctx, data)
		if err != nil {
			return "", err
		}
		mode := "100644"
		if fileMode&0o111 != 0 {
			mode = "100755"
		}
		return mode + ":" + oid, nil
	}
	return "", fmt.Errorf("read %s: file changed repeatedly during open", cleanRel)
}

func (r Repo) hashBytes(ctx context.Context, b []byte) (string, error) {
	tmp, err := os.CreateTemp(filepath.Dir(r.GitDir), "hash-blob-*")
	if err != nil {
		return "", err
	}
	name := tmp.Name()
	defer os.Remove(name)
	_, werr := tmp.Write(b)
	if cerr := tmp.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		return "", werr
	}
	out, err := r.git(ctx, "hash-object", "--no-filters", "--", name)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// SymlinkTarget returns the symlink target stored at path in rev, and true,
// when rev has a 120000 symlink entry at path.
func (r Repo) SymlinkTarget(ctx context.Context, rev, rel string) (string, bool, error) {
	out, err := r.git(ctx, "--literal-pathspecs", "ls-tree", "-r", "-z", "--full-tree", rev, "--", rel)
	if err != nil {
		return "", false, err
	}
	for _, entry := range strings.Split(string(out), "\x00") {
		meta, name, ok := strings.Cut(entry, "\t")
		if !ok || name != rel {
			continue
		}
		fields := strings.Fields(meta)
		if len(fields) != 3 || fields[0] != "120000" || fields[1] != "blob" {
			return "", false, nil
		}
		target, err := r.git(ctx, "cat-file", "blob", fields[2])
		if err != nil {
			return "", false, err
		}
		return string(target), true, nil
	}
	return "", false, nil
}

func readRegularInRoot(ctx context.Context, root *os.Root, cleanRel string) ([]byte, fs.FileMode, bool, error) {
	for range 3 {
		if err := ctx.Err(); err != nil {
			return nil, 0, false, err
		}
		info, exists, err := lstatUnderRealDirs(root, cleanRel)
		if err != nil || !exists || !info.Mode().IsRegular() {
			return nil, 0, false, err
		}
		data, mode, matched, retry, err := openAndReadRegular(root, cleanRel, info)
		if err != nil || matched {
			return data, mode, matched, err
		}
		if !retry {
			return nil, 0, false, nil
		}
	}
	return nil, 0, false, fmt.Errorf("read %s: file changed repeatedly during open", cleanRel)
}

func openAndReadRegular(root *os.Root, cleanRel string, want fs.FileInfo) (data []byte, mode fs.FileMode, ok, retry bool, err error) {
	f, err := root.OpenFile(cleanRel, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		if isReplacedPathErr(err) {
			return nil, 0, false, false, nil
		}
		cur, exists, lerr := lstatUnderRealDirs(root, cleanRel)
		if lerr == nil && (!exists || !cur.Mode().IsRegular()) {
			return nil, 0, false, false, nil
		}
		return nil, 0, false, false, err
	}
	defer f.Close()
	got, err := f.Stat()
	if err != nil {
		return nil, 0, false, false, err
	}
	if !got.Mode().IsRegular() {
		return nil, 0, false, false, nil
	}
	if !os.SameFile(want, got) {
		return nil, 0, false, true, nil
	}
	b, err := io.ReadAll(f)
	if err != nil {
		return nil, 0, false, false, err
	}
	return b, got.Mode(), true, false, nil
}

func isReplacedPathErr(err error) bool {
	for _, target := range []error{fs.ErrNotExist, syscall.ELOOP, syscall.EMLINK, syscall.EISDIR, syscall.ENXIO, syscall.ENODEV, syscall.EOPNOTSUPP} {
		if errors.Is(err, target) {
			return true
		}
	}
	return false
}
