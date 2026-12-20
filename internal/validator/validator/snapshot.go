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
)

const (
	maxSnapshotVisits      = 100_000
	maxCheckoutSymlinkHops = 40
	dirReadBatchSize       = 256
)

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
		if e.IsDir() && !shouldSkipWildcardDir(e.Name(), baseWildcards, pathWildcards) {
			if err := walkWildcardsInRoot(ctx, osRoot, childPhys, baseWildcards, pathWildcards, budget, maxVisits, recordMatch); err != nil {
				return err
			}
		}
	}
	return nil
}

// defaultWildcardSkipDirs names common large dependency and build output
// directories skipped while recursing for custom **/ wildcards unless the
// caller explicitly targets that directory name in a wildcard pattern.
var defaultWildcardSkipDirs = map[string]bool{
	"node_modules": true,
	".venv":        true,
	"venv":         true,
	"target":       true,
	"dist":         true,
	"build":        true,
	".next":        true,
	".nuxt":        true,
	".gradle":      true,
	"pods":         true,
	"deriveddata":  true,
}

func shouldSkipWildcardDir(name string, baseWildcards []string, pathWildcards [][]string) bool {
	lower := strings.ToLower(name)
	if !defaultWildcardSkipDirs[lower] {
		return false
	}
	for _, bw := range baseWildcards {
		if strings.EqualFold(bw, name) {
			return false
		}
	}
	for _, parts := range pathWildcards {
		for _, seg := range parts {
			if strings.EqualFold(seg, name) {
				return false
			}
		}
	}
	return true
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
