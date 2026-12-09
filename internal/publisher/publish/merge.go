package publish

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
)

func (g gitRunner) buildMergeCommit(ctx context.Context, remote string, names []string, ch Change) ([]string, []string, bool, error) {
	for _, args := range [][]string{
		{"init", "--quiet", "--initial-branch", "agy-publish"},
		{"remote", "add", "origin", remote},
	} {
		if _, err := g.run(ctx, nil, args...); err != nil {
			return nil, nil, false, err
		}
	}
	if err := g.fetchMergeParents(ctx, ch.Parent, ch.MergeParent); err != nil {
		return nil, nil, false, err
	}
	symLinks, err := g.treeSymlinks(ctx, ch.Parent, ch.MergeParent)
	if err != nil {
		return nil, nil, false, err
	}
	expectedProtected, expectedHeld, cleanMergeTree, symLinks, err := g.expectedProtectedMerge(ctx, ch.Parent, ch.MergeParent, symLinks, ch.Protected, ch.Held)
	if err != nil {
		return nil, nil, false, err
	}
	if len(ch.Patch) > 0 {
		patchFile := filepath.Join(g.dir, ".git", "agy-change.patch")
		if err := os.WriteFile(patchFile, ch.Patch, layout.FileMode); err != nil {
			return nil, nil, false, err
		}
		if _, err := g.run(ctx, nil, "apply", "--index", "--whitespace=nowarn", patchFile); err != nil {
			return nil, nil, false, fmt.Errorf("apply the patch to %s: %w", short(ch.Parent), err)
		}
	}
	files, held, err := g.verifyMergeStaged(ctx, ch, symLinks, expectedProtected, expectedHeld)
	if err != nil {
		return nil, nil, false, err
	}
	treeOut, err := g.run(ctx, nil, "write-tree")
	if err != nil {
		return nil, nil, false, err
	}
	finalTree := strings.TrimSpace(string(treeOut))
	commitOut, err := g.run(ctx, names, "commit-tree", finalTree, "-p", ch.Parent, "-p", ch.MergeParent, "-m", ch.Message)
	if err != nil {
		return nil, nil, false, err
	}
	if _, err := g.run(ctx, nil, "update-ref", "HEAD", strings.TrimSpace(string(commitOut))); err != nil {
		return nil, nil, false, err
	}
	return files, held, cleanMergeTree != "" && finalTree == cleanMergeTree, nil
}

func (g gitRunner) verifyMergeStaged(ctx context.Context, ch Change, symLinks []symlinkMapping, expectedProtected, expectedHeld map[string]string) ([]string, []string, error) {
	idxLinks, err := g.indexSymlinks(ctx)
	if err != nil {
		return nil, nil, err
	}
	symLinks = mergeSymlinkMappings(symLinks, idxLinks)
	realProtected := realProtectedMatcher(symLinks, ch.Protected)
	realHeld := realHeldMatcher(symLinks, ch.Protected, ch.Held)
	staged, err := g.staged(ctx)
	if err != nil {
		return nil, nil, err
	}
	files := make([]string, 0, len(staged))
	for _, f := range staged {
		files = append(files, f.path)
	}
	links, err := g.disallowedMergeLinks(ctx, staged, ch.Parent, ch.MergeParent)
	if err != nil {
		return nil, nil, err
	}
	if len(links) > 0 {
		return nil, nil, fmt.Errorf("refusing to publish symlinks or submodules: %s", scrubJoinedPaths(links))
	}
	rawHits, err := g.verifyProtectedIndex(ctx, files, expectedProtected, realProtected)
	if err != nil {
		return nil, nil, err
	}
	hits, err := matchProtectedAliases(rawHits, symLinks, ch.Protected)
	if err != nil {
		return nil, nil, err
	}
	if len(hits) > 0 {
		return nil, nil, fmt.Errorf("refusing to publish changes to protected paths: %s", scrubJoinedPaths(hits))
	}
	var held []string
	if ch.Held != nil {
		rawHeld, herr := g.verifyProtectedIndex(ctx, files, expectedHeld, realHeld)
		if herr != nil {
			return nil, nil, herr
		}
		held = matchHeldAliases(rawHeld, symLinks, ch.Protected, ch.Held)
	}
	found, err := g.secrets(ctx, staged, ch.MergeParent)
	if err != nil {
		return nil, nil, err
	}
	if len(found) > 0 {
		return nil, nil, fmt.Errorf("refusing to publish what looks like a credential: %s", strings.Join(found, "; "))
	}
	return files, held, nil
}

func (g gitRunner) fetchMergeParents(ctx context.Context, parent, mergeParent string) error {
	if _, err := g.run(ctx, nil, "fetch", "--quiet", "--depth", "64", "origin", parent, mergeParent); err != nil {
		return err
	}
	for _, flag := range []string{"--deepen=256", "--deepen=1024", "--unshallow"} {
		if g.hasCompleteMergeBase(ctx, parent, mergeParent) {
			return nil
		}
		if flag == "--unshallow" {
			shallowOut, serr := g.run(ctx, nil, "rev-parse", "--is-shallow-repository")
			if serr != nil || strings.TrimSpace(string(shallowOut)) != "true" {
				break
			}
		}
		if _, err := g.run(ctx, nil, "fetch", "--quiet", flag, "origin", parent, mergeParent); err != nil {
			return err
		}
	}
	if _, err := g.run(ctx, nil, "merge-base", parent, mergeParent); err != nil {
		return fmt.Errorf("merge-base %s %s: %w", short(parent), short(mergeParent), err)
	}
	if !g.hasCompleteMergeBase(ctx, parent, mergeParent) {
		return fmt.Errorf("merge-base %s %s: history incomplete after fetch", short(parent), short(mergeParent))
	}
	return nil
}

func (g gitRunner) hasCompleteMergeBase(ctx context.Context, parent, mergeParent string) bool {
	out, err := g.run(ctx, nil, "merge-base", "--all", parent, mergeParent)
	if err != nil {
		return false
	}
	bases := strings.Fields(string(out))
	if len(bases) == 0 {
		return false
	}
	shallowRaw, err := os.ReadFile(filepath.Join(g.dir, ".git", "shallow"))
	if errors.Is(err, os.ErrNotExist) {
		return true
	}
	if err != nil || len(bases) > 1 {
		return false
	}
	shallow := map[string]bool{}
	for _, s := range strings.Fields(string(shallowRaw)) {
		shallow[s] = true
	}
	if len(shallow) == 0 {
		return true
	}
	revs, err := g.run(ctx, nil, "rev-list", parent, mergeParent, "^"+bases[0])
	if err != nil {
		return false
	}
	for _, oid := range strings.Fields(string(revs)) {
		if shallow[oid] {
			return false
		}
	}
	return true
}

func (g gitRunner) expectedProtectedMerge(ctx context.Context, parent, mergeParent string, symLinks []symlinkMapping, rawProtectedFn, rawHeldFn func([]string) []string) (map[string]string, map[string]string, string, []symlinkMapping, error) {
	if _, err := g.run(ctx, nil, "checkout", "--quiet", "--force", "--detach", parent); err != nil {
		return nil, nil, "", nil, err
	}
	mergeIdent := []string{
		"GIT_AUTHOR_NAME=agy", "GIT_AUTHOR_EMAIL=agy@localhost",
		"GIT_COMMITTER_NAME=agy", "GIT_COMMITTER_EMAIL=agy@localhost",
	}
	_, mergeErr := g.run(ctx, mergeIdent, "merge", "--no-commit", "--no-ff", mergeParent)
	unmerged, err := g.unmergedEntries(ctx)
	if err != nil {
		return nil, nil, "", nil, err
	}
	if mergeErr != nil && len(unmerged) == 0 {
		return nil, nil, "", nil, mergeErr
	}
	idxLinks, err := g.indexSymlinks(ctx)
	if err != nil {
		return nil, nil, "", nil, err
	}
	symLinks = mergeSymlinkMappings(symLinks, idxLinks)
	protectedFn := realProtectedMatcher(symLinks, rawProtectedFn)
	heldFn := realHeldMatcher(symLinks, rawProtectedFn, rawHeldFn)
	mergedStage0, err := g.indexStage0(ctx)
	if err != nil {
		return nil, nil, "", nil, err
	}
	parentTree, err := g.treeEntries(ctx, parent)
	if err != nil {
		return nil, nil, "", nil, err
	}
	mergeTree, err := g.treeEntries(ctx, mergeParent)
	if err != nil {
		return nil, nil, "", nil, err
	}
	heldConflicts, err := checkMergeConflicts(unmerged, mergedStage0, parentTree, mergeTree, symLinks, rawProtectedFn, protectedFn, heldFn)
	if err != nil {
		return nil, nil, "", nil, err
	}
	cleanMergeTree := ""
	if mergeErr == nil && len(unmerged) == 0 {
		treeOut, err := g.run(ctx, nil, "write-tree")
		if err != nil {
			return nil, nil, "", nil, err
		}
		cleanMergeTree = strings.TrimSpace(string(treeOut))
	}
	expected, expectedHeld := buildExpectedEntries(mergedStage0, parentTree, mergeTree, protectedFn, heldFn, heldConflicts)
	if _, err := g.run(ctx, nil, "reset", "--quiet", "--hard", parent); err != nil {
		return nil, nil, "", nil, err
	}
	if _, err := g.run(ctx, nil, "clean", "-fdq"); err != nil {
		return nil, nil, "", nil, err
	}
	_ = os.Remove(filepath.Join(g.dir, ".git", "MERGE_HEAD"))
	return expected, expectedHeld, cleanMergeTree, symLinks, nil
}

func checkMergeConflicts(unmerged []unmergedEntry, mergedStage0, parentTree, mergeTree map[string]string, symLinks []symlinkMapping, rawProtectedFn, protectedFn, heldFn func([]string) []string) (map[string]bool, error) {
	heldConflicts := map[string]bool{}
	if len(unmerged) == 0 {
		return heldConflicts, nil
	}
	hitSet := map[string]bool{}
	var hits []string
	addHits := func(ps []string) {
		for _, p := range ps {
			if p != "" && !hitSet[p] {
				hitSet[p] = true
				hits = append(hits, p)
			}
		}
	}
	for _, u := range unmerged {
		aside := movedAsidePaths(u, mergedStage0, parentTree, mergeTree)
		origHits := protectedFn(aside)
		addHits(origHits)
		if len(origHits) == 0 {
			addHits(protectedFn([]string{u.path}))
		}
		if heldFn != nil {
			origHeld := heldFn(aside)
			for _, p := range origHeld {
				heldConflicts[p] = true
			}
			if len(origHeld) == 0 {
				for _, p := range heldFn([]string{u.path}) {
					heldConflicts[p] = true
				}
			}
		}
	}
	if len(hits) > 0 {
		reported, rerr := matchProtectedAliases(hits, symLinks, rawProtectedFn)
		if rerr != nil {
			return nil, rerr
		}
		return nil, fmt.Errorf("refusing to publish merge conflict on protected paths: %s", scrubJoinedPaths(reported))
	}
	return heldConflicts, nil
}

func buildExpectedEntries(mergedStage0, parentTree, mergeTree map[string]string, protectedFn, heldFn func([]string) []string, heldConflicts map[string]bool) (map[string]string, map[string]string) {
	candidates := unionTreePaths(mergedStage0, parentTree, mergeTree)
	expected := map[string]string{}
	for _, p := range protectedFn(candidates) {
		expected[p] = mergedStage0[p]
	}
	var expectedHeld map[string]string
	if heldFn != nil {
		expectedHeld = map[string]string{}
		for _, p := range heldFn(candidates) {
			expectedHeld[p] = mergedStage0[p]
		}
		for p := range heldConflicts {
			expectedHeld[p] = "conflict"
		}
	}
	return expected, expectedHeld
}

type unmergedEntry struct {
	path   string
	stage2 string
	stage3 string
}

func (g gitRunner) unmergedEntries(ctx context.Context) ([]unmergedEntry, error) {
	out, err := g.run(ctx, nil, "ls-files", "-u", "-z")
	if err != nil {
		return nil, err
	}
	idx := map[string]int{}
	var entries []unmergedEntry
	for _, entry := range strings.Split(string(out), "\x00") {
		meta, p, ok := strings.Cut(entry, "\t")
		if !ok || p == "" {
			continue
		}
		pos, seen := idx[p]
		if !seen {
			pos = len(entries)
			idx[p] = pos
			entries = append(entries, unmergedEntry{path: p})
		}
		fields := strings.Fields(meta)
		if len(fields) != 3 {
			continue
		}
		switch fields[2] {
		case "2":
			entries[pos].stage2 = fields[0] + ":" + fields[1]
		case "3":
			entries[pos].stage3 = fields[0] + ":" + fields[1]
		}
	}
	return entries, nil
}

func (g gitRunner) indexStage0(ctx context.Context) (map[string]string, error) {
	out, err := g.run(ctx, nil, "ls-files", "-s", "-z")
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

func (g gitRunner) treeEntries(ctx context.Context, rev string) (map[string]string, error) {
	raw, err := g.run(ctx, nil, "ls-tree", "-r", "-z", rev)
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

func movedAsidePaths(u unmergedEntry, stage0, parentTree, mergeTree map[string]string) []string {
	var out []string
	uKnown := parentTree[u.path] != "" || mergeTree[u.path] != ""
	for i := 1; i < len(u.path); i++ {
		if u.path[i] != '~' {
			continue
		}
		orig := u.path[:i]
		pEntry, mEntry := parentTree[orig], mergeTree[orig]
		if (pEntry == "" && mEntry == "") || stage0[orig] != "" {
			continue
		}
		matchesOrig := (u.stage2 != "" && u.stage2 == pEntry) || (u.stage3 != "" && u.stage3 == mEntry)
		if !uKnown || matchesOrig {
			out = append(out, orig)
		}
	}
	return out
}

func unionTreePaths(stage0, parentTree, mergeTree map[string]string) []string {
	seen := map[string]bool{}
	var out []string
	for _, m := range []map[string]string{stage0, parentTree, mergeTree} {
		for p := range m {
			if p != "" && !seen[p] {
				seen[p] = true
				out = append(out, p)
			}
		}
	}
	return out
}

func (g gitRunner) verifyProtectedIndex(ctx context.Context, stagedPaths []string, expected map[string]string, protectedFn func([]string) []string) ([]string, error) {
	stage0, err := g.indexStage0(ctx)
	if err != nil {
		return nil, err
	}
	checkSet := map[string]bool{}
	for p := range expected {
		checkSet[p] = true
	}
	for _, p := range protectedFn(stagedPaths) {
		checkSet[p] = true
	}
	var hits []string
	for p := range checkSet {
		if stage0[p] != expected[p] {
			hits = append(hits, p)
		}
	}
	sort.Strings(hits)
	return hits, nil
}

func (g gitRunner) disallowedMergeLinks(ctx context.Context, staged []stagedFile, parent, mergeParent string) ([]string, error) {
	var links []string
	for _, f := range staged {
		if f.mode != "120000" && f.mode != "160000" && f.oldMode != "160000" {
			continue
		}
		pMode, _, pOID, err := g.entryAt(ctx, parent, f.path)
		if err != nil {
			return nil, err
		}
		mMode, _, mOID, err := g.entryAt(ctx, mergeParent, f.path)
		if err != nil {
			return nil, err
		}
		if f.status == 'D' && f.oldMode == "160000" && mMode == "" {
			continue
		}
		if f.mode == "120000" {
			got := f.mode + ":" + f.newID
			if got == pMode+":"+pOID || got == mMode+":"+mOID {
				continue
			}
		}
		links = append(links, f.path)
	}
	return links, nil
}
