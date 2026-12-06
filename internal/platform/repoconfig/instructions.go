package repoconfig

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode"
)

const maxInstructionSymlinkHops = 40

// ResolveInstructionFiles resolves the configured checkout-relative
// instruction file paths inside checkout using os.Root confinement, falling back
// to case-insensitive directory matching on case-sensitive filesystems,
// rejecting traversal, .git segments, and escaping symlinks, and deduplicating
// matched paths case-insensitively while preserving on-disk casing and leaf
// symlink names.
func ResolveInstructionFiles(checkout string, files []string) []string {
	if strings.TrimSpace(checkout) == "" || len(files) == 0 {
		return nil
	}
	osRoot, err := os.OpenRoot(checkout)
	if err != nil {
		return nil
	}
	defer osRoot.Close()

	seen := make(map[string]bool, len(files))
	var present []string
	for _, f := range files {
		matched, ok := resolveInstructionFile(osRoot, f)
		if !ok {
			continue
		}
		key := strings.ToLower(matched)
		if seen[key] {
			continue
		}
		seen[key] = true
		present = append(present, matched)
	}
	return present
}

func isGitSegment(seg string) bool {
	return strings.TrimRight(strings.ToLower(seg), ". ") == ".git"
}

func cleanInstructionSegments(raw string) ([]string, bool) {
	if raw == "" || strings.Contains(raw, "\\") || strings.HasPrefix(raw, "/") || strings.HasSuffix(raw, "/") || filepath.IsAbs(raw) {
		return nil, false
	}
	for _, r := range raw {
		if unicode.IsControl(r) {
			return nil, false
		}
	}
	parts := strings.Split(raw, "/")
	segs := make([]string, 0, len(parts))
	for _, seg := range parts {
		switch seg {
		case "", ".":
			continue
		case "..":
			return nil, false
		}
		if isGitSegment(seg) {
			return nil, false
		}
		segs = append(segs, seg)
	}
	if len(segs) == 0 {
		return nil, false
	}
	return segs, true
}

func resolveInstructionFile(osRoot *os.Root, raw string) (string, bool) {
	segs, ok := cleanInstructionSegments(raw)
	if !ok {
		return "", false
	}
	display := make([]string, 0, len(segs))
	phys := make([]string, 0, len(segs))
	for i, seg := range segs {
		parent := "."
		if len(phys) > 0 {
			parent = strings.Join(phys, "/")
		}
		matchedName := seg
		cand := matchedName
		if parent != "." {
			cand = parent + "/" + matchedName
		}
		info, err := osRoot.Lstat(cand)
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				return "", false
			}
			found, ok := findEntryFold(osRoot, parent, seg)
			if !ok {
				return "", false
			}
			matchedName = found
			cand = matchedName
			if parent != "." {
				cand = parent + "/" + matchedName
			}
			info, err = osRoot.Lstat(cand)
			if err != nil {
				return "", false
			}
		}
		display = append(display, matchedName)
		isLeaf := i == len(segs)-1
		if info.Mode()&fs.ModeSymlink != 0 {
			resolvedRel, tInfo, ok := evalTargetInRoot(osRoot, cand, 0)
			if !ok {
				return "", false
			}
			if isLeaf {
				if !tInfo.Mode().IsRegular() {
					return "", false
				}
			} else {
				if !tInfo.IsDir() {
					return "", false
				}
				if resolvedRel == "." {
					phys = nil
				} else {
					phys = strings.Split(resolvedRel, "/")
				}
			}
			continue
		}
		if isLeaf {
			if !info.Mode().IsRegular() {
				return "", false
			}
		} else {
			if !info.IsDir() {
				return "", false
			}
			phys = append(phys, matchedName)
		}
	}
	return strings.Join(display, "/"), true
}

func findEntryFold(osRoot *os.Root, parent, want string) (string, bool) {
	dirFile, err := osRoot.Open(parent)
	if err != nil {
		return "", false
	}
	entries, rerr := dirFile.ReadDir(-1)
	_ = dirFile.Close()
	if rerr != nil {
		return "", false
	}
	sort.Slice(entries, func(a, b int) bool { return entries[a].Name() < entries[b].Name() })
	for _, e := range entries {
		name := e.Name()
		if !isGitSegment(name) && strings.EqualFold(name, want) {
			return name, true
		}
	}
	return "", false
}

func evalTargetInRoot(osRoot *os.Root, rel string, hops int) (string, fs.FileInfo, bool) {
	if hops > maxInstructionSymlinkHops || rel == "" || strings.Contains(rel, "\\") || strings.HasPrefix(rel, "/") || filepath.IsAbs(rel) {
		return "", nil, false
	}
	for _, r := range rel {
		if unicode.IsControl(r) {
			return "", nil, false
		}
	}
	clean := filepath.ToSlash(rel)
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
		if isGitSegment(seg) {
			return "", nil, false
		}
		built = append(built, seg)
		prefix := strings.Join(built, "/")
		info, err := osRoot.Lstat(prefix)
		if err != nil {
			return "", nil, false
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			if hops == maxInstructionSymlinkHops {
				return "", nil, false
			}
			rawTarget, rerr := osRoot.Readlink(prefix)
			if rerr != nil {
				return "", nil, false
			}
			target := filepath.ToSlash(rawTarget)
			if target == "" || strings.HasPrefix(target, "/") || filepath.IsAbs(rawTarget) || strings.Contains(rawTarget, "\\") {
				return "", nil, false
			}
			for _, r := range rawTarget {
				if unicode.IsControl(r) {
					return "", nil, false
				}
			}
			joined := target
			if idx := strings.LastIndexByte(prefix, '/'); idx >= 0 {
				joined = prefix[:idx] + "/" + target
			}
			if i+1 < len(segs) {
				joined += "/" + strings.Join(segs[i+1:], "/")
			}
			return evalTargetInRoot(osRoot, joined, hops+1)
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
