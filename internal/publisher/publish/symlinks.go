package publish

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
)

const (
	maxExpandedAliases = 256
	maxAliasDepth      = 8
)

type symlinkMapping struct {
	link   string
	target string
}

type aliasItem struct {
	path string
	used []int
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

func mergeSymlinkMappings(a, b []symlinkMapping) []symlinkMapping {
	if len(b) == 0 {
		return a
	}
	seen := make(map[symlinkMapping]bool, len(a)+len(b))
	out := make([]symlinkMapping, 0, len(a)+len(b))
	for _, list := range [][]symlinkMapping{a, b} {
		for _, m := range list {
			if !seen[m] {
				seen[m] = true
				out = append(out, m)
			}
		}
	}
	return out
}

func (g gitRunner) treeSymlinks(ctx context.Context, revs ...string) ([]symlinkMapping, error) {
	seen := map[symlinkMapping]bool{}
	var out []symlinkMapping
	for _, rev := range revs {
		if rev == "" {
			continue
		}
		lsOut, err := g.run(ctx, nil, "ls-tree", "-r", "-z", "--full-tree", rev)
		if err != nil {
			return nil, err
		}
		rawLinks := map[string]string{}
		for _, entry := range strings.Split(string(lsOut), "\x00") {
			meta, name, ok := strings.Cut(entry, "\t")
			if !ok || name == "" {
				continue
			}
			fields := strings.Fields(meta)
			if len(fields) != 3 || fields[0] != "120000" || fields[1] != "blob" {
				continue
			}
			targetRaw, err := g.run(ctx, nil, "cat-file", "blob", fields[2])
			if err != nil {
				return nil, err
			}
			rawLinks[name] = string(targetRaw)
		}
		for _, m := range resolveRepoSymlinks(rawLinks) {
			if !seen[m] {
				seen[m] = true
				out = append(out, m)
			}
		}
	}
	return out, nil
}

func (g gitRunner) indexSymlinks(ctx context.Context) ([]symlinkMapping, error) {
	lsOut, err := g.run(ctx, nil, "ls-files", "-s", "-z")
	if err != nil {
		return nil, err
	}
	rawLinks := map[string]string{}
	for _, entry := range strings.Split(string(lsOut), "\x00") {
		meta, name, ok := strings.Cut(entry, "\t")
		if !ok || name == "" {
			continue
		}
		fields := strings.Fields(meta)
		if len(fields) != 3 || fields[0] != "120000" || fields[2] != "0" {
			continue
		}
		targetRaw, err := g.run(ctx, nil, "cat-file", "blob", fields[1])
		if err != nil {
			return nil, err
		}
		rawLinks[name] = string(targetRaw)
	}
	return resolveRepoSymlinks(rawLinks), nil
}

func resolveRepoSymlinks(rawLinks map[string]string) []symlinkMapping {
	if len(rawLinks) == 0 {
		return nil
	}
	keys := make([]string, 0, len(rawLinks))
	for k := range rawLinks {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var out []symlinkMapping
	for _, link := range keys {
		seenTarget := ""
		if target, ok := evalRepoPath(link, keys, rawLinks, false, 0); ok && target != "" && target != link {
			seenTarget = target
			out = append(out, symlinkMapping{link: link, target: target})
		}
		if target, ok := evalRepoPath(link, keys, rawLinks, true, 0); ok && target != "" && target != link && target != seenTarget {
			out = append(out, symlinkMapping{link: link, target: target})
		}
	}
	return out
}

func isGitSeg(seg string) bool {
	trimmed := strings.TrimRight(strings.ToLower(seg), ". ")
	return trimmed == ".git"
}

func lookupRepoLink(prefix string, sortedKeys []string, rawLinks map[string]string, foldCase bool) (string, bool) {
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

func evalRepoPath(p string, sortedKeys []string, rawLinks map[string]string, foldCase bool, hops int) (string, bool) {
	const maxSymlinkHops = 40
	if hops > maxSymlinkHops || strings.HasPrefix(p, "/") || strings.IndexByte(p, 0) >= 0 {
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
		if isGitSeg(seg) {
			return "", false
		}
		built = append(built, seg)
		prefix := strings.Join(built, "/")
		rawTarget, isLink := lookupRepoLink(prefix, sortedKeys, rawLinks, foldCase)
		if !isLink {
			continue
		}
		if hops == maxSymlinkHops || rawTarget == "" || strings.HasPrefix(rawTarget, "/") || strings.IndexByte(rawTarget, 0) >= 0 {
			return "", false
		}
		joined := rawTarget
		if idx := strings.LastIndexByte(prefix, '/'); idx > 0 {
			joined = prefix[:idx] + "/" + rawTarget
		}
		if i+1 < len(segs) {
			joined += "/" + strings.Join(segs[i+1:], "/")
		}
		return evalRepoPath(joined, sortedKeys, rawLinks, foldCase, hops+1)
	}
	if len(built) == 0 {
		return ".", true
	}
	return strings.Join(built, "/"), true
}

func aliasesForPath(realPath string, mappings []symlinkMapping) ([]string, bool) {
	if realPath == "" {
		return nil, true
	}
	if len(mappings) == 0 {
		return []string{realPath}, true
	}
	seen := map[string]bool{realPath: true}
	out := []string{realPath}
	frontier := []aliasItem{{path: realPath}}
	complete := true
	for range maxAliasDepth {
		var next []aliasItem
		for _, item := range frontier {
			q := item.path
			for idx, m := range mappings {
				if slices.Contains(item.used, idx) {
					continue
				}
				alias := ""
				if m.target == "." {
					alias = m.link + "/" + q
				} else if suffix, exact, ok := matchPathPrefixFold(q, m.target); ok {
					if exact {
						alias = m.link
					} else {
						alias = m.link + suffix
					}
				}
				if alias == "" || seen[alias] {
					continue
				}
				if len(out) >= maxExpandedAliases {
					sort.Strings(out)
					return out, false
				}
				seen[alias] = true
				out = append(out, alias)
				usedNext := append(item.used[:len(item.used):len(item.used)], idx)
				next = append(next, aliasItem{path: alias, used: usedNext})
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

func scrubSinglePath(p string) string {
	return clip(scrub(escapePath(scrub(p))), 300)
}

func scrubJoinedPaths(paths []string) string {
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		if p != "" {
			out = append(out, scrubSinglePath(p))
		}
	}
	return strings.Join(out, ", ")
}

func matchProtectedAliases(paths []string, mappings []symlinkMapping, protectedFn func([]string) []string) ([]string, error) {
	if protectedFn == nil || len(paths) == 0 {
		return nil, nil
	}
	var expanded []string
	for _, p := range paths {
		aliases, complete := aliasesForPath(p, mappings)
		if !complete {
			return nil, fmt.Errorf("refusing to publish %s: symlink alias expansion exceeded %d paths", scrubSinglePath(p), maxExpandedAliases)
		}
		expanded = append(expanded, aliases...)
	}
	hits := slices.Clone(protectedFn(expanded))
	slices.Sort(hits)
	return slices.Compact(hits), nil
}

func matchHeldAliases(paths []string, mappings []symlinkMapping, protectedFn, heldFn func([]string) []string) []string {
	if heldFn == nil || len(paths) == 0 {
		return nil
	}
	var hits []string
	for _, p := range paths {
		aliases, _ := aliasesForPath(p, mappings)
		if protectedFn != nil && len(protectedFn(aliases)) > 0 {
			continue
		}
		if direct := heldFn([]string{p}); len(direct) > 0 {
			hits = append(hits, direct...)
			continue
		}
		hits = append(hits, heldFn(aliases)...)
	}
	slices.Sort(hits)
	return slices.Compact(hits)
}

func realProtectedMatcher(mappings []symlinkMapping, protectedFn func([]string) []string) func([]string) []string {
	if protectedFn == nil || len(mappings) == 0 {
		return protectedFn
	}
	return func(paths []string) []string {
		var out []string
		for _, p := range paths {
			aliases, complete := aliasesForPath(p, mappings)
			if !complete || len(protectedFn(aliases)) > 0 {
				out = append(out, p)
			}
		}
		return out
	}
}

func realHeldMatcher(mappings []symlinkMapping, protectedFn, heldFn func([]string) []string) func([]string) []string {
	if heldFn == nil || len(mappings) == 0 {
		return heldFn
	}
	return func(paths []string) []string {
		var out []string
		for _, p := range paths {
			aliases, complete := aliasesForPath(p, mappings)
			if !complete {
				continue
			}
			if protectedFn != nil && len(protectedFn(aliases)) > 0 {
				continue
			}
			if len(heldFn(aliases)) > 0 {
				out = append(out, p)
			}
		}
		return out
	}
}
