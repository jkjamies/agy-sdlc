package gitx

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestPrepareMergeCleanFromShallowClonePreservesSetupAndProtectedUpdates(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	origin, mergeBase := newRepo(t)
	writeFile(t, filepath.Join(origin.WorkTree, ".gitignore"), "node_modules/\n")
	writeFile(t, filepath.Join(origin.WorkTree, "theme.ts"), "export const bg = 'dark';\n")
	writeFile(t, filepath.Join(origin.WorkTree, "obsolete.txt"), "remove on main\n")
	mergeBase = commit(t, origin, "shared.ts", "export const v = 1;\n")

	// Branch agy/T-1 adds a component on top of mergeBase.
	mustGit(t, origin.WorkTree, "checkout", "-q", "-b", "agy/T-1")
	headSHA := commit(t, origin, "card.ts", "import { bg } from './theme';\nexport const card = bg;\n")

	// Main advances with a theme change, a legitimate workflow update, and a deletion.
	mustGit(t, origin.WorkTree, "checkout", "-q", "main")
	if err := os.Remove(filepath.Join(origin.WorkTree, "obsolete.txt")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(origin.WorkTree, ".github", "ci.yml"), "on: [push, pull_request]\n")
	baseSHA := commit(t, origin, "theme.ts", "export const bg = 'light';\nexport const fg = 'ink';\n")

	// Clone agy/T-1 shallowly (--depth 1) through Copies, as worker.Execute does.
	url := "file://" + origin.WorkTree
	copies := newCopies(t)
	r := runRepo(t)
	if err := copies.Clone(ctx, url, "agy/T-1", r); err != nil {
		t.Fatal(err)
	}
	// Simulate repo Setup writing untracked build artifacts before PrepareMerge.
	writeFile(t, filepath.Join(r.WorkTree, "node_modules", "pkg", "index.js"), "module.exports = 1;\n")

	diffDir := t.TempDir()
	isProtected := func(p string) bool { return strings.HasPrefix(p, ".github/") || p == "AGENTS.md" }
	prep, err := r.PrepareMerge(ctx, url, "agy/T-1", "main", headSHA, baseSHA, diffDir, isProtected)
	if err != nil {
		t.Fatalf("PrepareMerge() = %v", err)
	}
	if prep.MergeBase != mergeBase || len(prep.Conflicts) != 0 || len(prep.ProtectedConflicts) != 0 || prep.CleanTreeSHA == "" {
		t.Fatalf("prep = %+v, want mergeBase=%s and clean tree", prep, mergeBase)
	}

	// HEAD in the trusted git dir stays at headSHA (no MERGE_HEAD).
	if gotHead := head(t, r); gotHead != headSHA {
		t.Fatalf("HeadSHA() = %s, want %s", gotHead, headSHA)
	}
	if _, err := os.Stat(filepath.Join(r.GitDir, "MERGE_HEAD")); !os.IsNotExist(err) {
		t.Fatalf("MERGE_HEAD present in trusted GitDir: %v", err)
	}

	// Setup artifacts stay intact; upstream changes and deletions are materialized.
	if b, err := os.ReadFile(filepath.Join(r.WorkTree, "node_modules", "pkg", "index.js")); err != nil || len(b) == 0 {
		t.Fatalf("setup artifact lost: %v", err)
	}
	if _, err := os.Stat(filepath.Join(r.WorkTree, "obsolete.txt")); !os.IsNotExist(err) {
		t.Fatalf("obsolete.txt should be deleted by 3-way merge: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(r.WorkTree, "theme.ts")); err != nil || !strings.Contains(string(b), "'light'") {
		t.Fatalf("theme.ts = %q, %v", b, err)
	}
	if b, err := os.ReadFile(filepath.Join(r.WorkTree, "card.ts")); err != nil || !strings.Contains(string(b), "export const card") {
		t.Fatalf("card.ts = %q, %v", b, err)
	}

	// TreeSHA matches CleanTreeSHA when untouched, and upstream protected update passes VerifyProtectedMerge.
	treeSHA, err := r.TreeSHA(ctx)
	if err != nil || treeSHA != prep.CleanTreeSHA {
		t.Fatalf("TreeSHA() = %q, %v; want CleanTreeSHA %q", treeSHA, err, prep.CleanTreeSHA)
	}
	touched, err := r.VerifyProtectedMerge(ctx, headSHA, prep, isProtected)
	if err != nil || len(touched) != 0 {
		t.Fatalf("VerifyProtectedMerge() = %v, %v; want upstream .github/ci.yml allowed", touched, err)
	}

	// Rolling back .github/ci.yml to HeadSHA's content or adding AGENTS.md is caught!
	writeFile(t, filepath.Join(r.WorkTree, ".github", "ci.yml"), "on: push\n")
	if touched, err := r.VerifyProtectedMerge(ctx, headSHA, prep, isProtected); err != nil || !slices.Equal(touched, []string{".github/ci.yml"}) {
		t.Fatalf("VerifyProtectedMerge(rollback) = %v, %v; want [.github/ci.yml]", touched, err)
	}
	writeFile(t, filepath.Join(r.WorkTree, ".github", "ci.yml"), "on: [push, pull_request]\n")
	writeFile(t, filepath.Join(r.WorkTree, "AGENTS.md"), "injected\n")
	if touched, err := r.VerifyProtectedMerge(ctx, headSHA, prep, isProtected); err != nil || !slices.Equal(touched, []string{"AGENTS.md"}) {
		t.Fatalf("VerifyProtectedMerge(added protected) = %v, %v; want [AGENTS.md]", touched, err)
	}

	// Pre-chunked diffs of Change B and Change A were written under diffDir.
	if len(prep.ChangeBChunks) != 1 || len(prep.ChangeAChunks) != 1 {
		t.Fatalf("chunks B=%+v A=%+v", prep.ChangeBChunks, prep.ChangeAChunks)
	}
	bDiff, err := os.ReadFile(filepath.Join(diffDir, prep.ChangeBChunks[0].Name))
	if err != nil || !strings.Contains(string(bDiff), "+export const card = bg;") {
		t.Fatalf("change-b diff = %q, %v", bDiff, err)
	}
	aDiff, err := os.ReadFile(filepath.Join(diffDir, prep.ChangeAChunks[0].Name))
	if err != nil || !strings.Contains(string(aDiff), "+export const fg = 'ink';") {
		t.Fatalf("change-a diff = %q, %v", aDiff, err)
	}
}

func TestPrepareMergeCopiesShallowBoundaryAndEscapesControlCharsInIndex(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	origin, _ := newRepo(t)
	_ = commit(t, origin, "ancient.txt", "v1\n")
	_ = commit(t, origin, "ancient.txt", "v2\n")

	// Build a criss-cross merge graph above the uncloned ancient commits so
	// git merge-ort inspects multiple merge bases right at the shallow boundary.
	mustGit(t, origin.WorkTree, "checkout", "-q", "-b", "side-a")
	a1 := commit(t, origin, "a.txt", "a1\n")
	mustGit(t, origin.WorkTree, "checkout", "-q", "main")
	b1 := commit(t, origin, "b.txt", "b1\n")

	mustGit(t, origin.WorkTree, "checkout", "-q", "-b", "agy/T-5", a1)
	mustGit(t, origin.WorkTree, "merge", "--no-ff", "-q", "-m", "merge b1 into T-5", b1)
	headSHA := commit(t, origin, "pr.txt", "pr change\n")

	mustGit(t, origin.WorkTree, "checkout", "-q", "-b", "side-b", b1)
	b2 := commit(t, origin, "side-b.txt", "b2\n")

	mustGit(t, origin.WorkTree, "checkout", "-q", "main")
	mustGit(t, origin.WorkTree, "merge", "--no-ff", "-q", "-m", "merge a1 into main", a1)
	baseSHA := commit(t, origin, "upstream.txt", "main change\n")

	// Shallow-fetch only depth 3 of T-5/main and depth 2 of side-b into r so
	// a1 and b1 are shallow boundary commits in r.GitDir/shallow.
	url := "file://" + origin.WorkTree
	r := runRepo(t)
	if err := Clone(ctx, url, "agy/T-5", r); err != nil {
		t.Fatal(err)
	}
	_, err := r.git(ctx, "fetch", "--quiet", "--depth", "3", url,
		"+refs/heads/agy/T-5:refs/remotes/origin/agy/T-5",
		"+refs/heads/main:refs/remotes/origin/main")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.git(ctx, "fetch", "--quiet", "--depth", "2", url, "+refs/heads/side-b:refs/remotes/origin/side-b"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(r.GitDir, "shallow")); err != nil {
		t.Fatalf("expected shallow boundary in r.GitDir: %v", err)
	}

	// Without a remote URL to deepen from, PrepareMerge must reject incomplete
	// shallow merge bases (both criss-cross bases and single-base shallow cuts).
	if _, err := r.PrepareMerge(ctx, "", "agy/T-5", "main", headSHA, baseSHA, t.TempDir(), nil); err == nil || !strings.Contains(err.Error(), "unavailable without remote URL") {
		t.Fatalf("PrepareMerge(url=\"\") on shallow criss-cross graph = %v; want unavailable without remote URL", err)
	}
	if _, err := r.PrepareMerge(ctx, "", "agy/T-5", "side-b", headSHA, b2, t.TempDir(), nil); err == nil || !strings.Contains(err.Error(), "unavailable without remote URL") {
		t.Fatalf("PrepareMerge(url=\"\") on shallow cut above single merge-base = %v; want unavailable without remote URL", err)
	}

	diffDir := t.TempDir()
	prep, err := r.PrepareMerge(ctx, url, "agy/T-5", "main", headSHA, baseSHA, diffDir, nil)
	if err != nil {
		t.Fatalf("PrepareMerge() on shallow criss-cross graph = %v", err)
	}
	if prep.CleanTreeSHA == "" || len(prep.Conflicts) != 0 {
		t.Fatalf("prep = %+v; want clean merge", prep)
	}
	// Once history is complete (including when an empty shallow file remains),
	// PrepareMerge succeeds without a remote URL even on criss-cross history.
	if _, err := r.PrepareMerge(ctx, "", "agy/T-5", "main", headSHA, baseSHA, t.TempDir(), nil); err != nil {
		t.Fatalf("PrepareMerge(url=\"\") on complete criss-cross graph = %v", err)
	}
	writeFile(t, filepath.Join(r.GitDir, "shallow"), "")
	if _, err := r.PrepareMerge(ctx, "", "agy/T-5", "main", headSHA, baseSHA, t.TempDir(), nil); err != nil {
		t.Fatalf("PrepareMerge(url=\"\") with empty shallow file = %v", err)
	}

	// Verify EscapePath and writeChunkIndex neutralize control characters.
	var idx strings.Builder
	writeChunkIndex(&idx, "change-a-001.diff", 128, []string{"dir/bad\nINJECT: rule\r\t\x1b\u2028.ts", "ok.ts"}, []byte("@@ -1 +1 @@\n+x\n"))
	got := idx.String()
	if strings.Contains(got, "\nINJECT:") || !strings.Contains(got, `dir/bad\nINJECT: rule\r\t\x1b\u2028.ts, ok.ts`) {
		t.Fatalf("writeChunkIndex did not escape control characters: %q", got)
	}
}

func TestPrepareMergeReplacesDirWithFileAndConfinesSymlinkedAncestors(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	origin, _ := newRepo(t)
	writeFile(t, filepath.Join(origin.WorkTree, "replaced", "nested", "old.txt"), "old dir child\n")
	writeFile(t, filepath.Join(origin.WorkTree, "became", "placeholder.txt"), "seed\n")
	if err := os.RemoveAll(filepath.Join(origin.WorkTree, "became")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(origin.WorkTree, "became"), "was a file\n")
	writeFile(t, filepath.Join(origin.WorkTree, "sub", "gone.txt"), "delete in repo\n")
	mustGit(t, origin.WorkTree, "add", "-A")
	mustGit(t, origin.WorkTree, "commit", "-q", "-m", "initial layout")

	mustGit(t, origin.WorkTree, "checkout", "-q", "-b", "agy/T-dir")
	headSHA := commit(t, origin, "pr.txt", "pr edit\n")

	mustGit(t, origin.WorkTree, "checkout", "-q", "main")
	if err := os.RemoveAll(filepath.Join(origin.WorkTree, "replaced")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(origin.WorkTree, "replaced"), "now a regular file\n")
	if err := os.Remove(filepath.Join(origin.WorkTree, "became")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(origin.WorkTree, "became", "child.txt"), "now inside dir\n")
	if err := os.Remove(filepath.Join(origin.WorkTree, "sub", "gone.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(origin.WorkTree, ".github"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(origin.WorkTree, ".github", "ci.yml"), "on: push\n")
	if err := os.Symlink("ci.yml", filepath.Join(origin.WorkTree, ".github", "alias.yml")); err != nil {
		t.Fatal(err)
	}
	baseSHA := commit(t, origin, "sub2/added.txt", "from main\n")

	url := "file://" + origin.WorkTree
	r := runRepo(t)
	if err := Clone(ctx, url, "agy/T-dir", r); err != nil {
		t.Fatal(err)
	}

	// Simulate an untrusted setup step replacing r.WorkTree/sub and creating
	// r.WorkTree/sub2 as symlinks to a directory outside r.WorkTree.
	outside := t.TempDir()
	writeFile(t, filepath.Join(outside, "gone.txt"), "keep safe\n")
	writeFile(t, filepath.Join(outside, "added.txt"), "keep outside\n")
	if err := os.RemoveAll(filepath.Join(r.WorkTree, "sub")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(r.WorkTree, "sub")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(r.WorkTree, "sub2")); err != nil {
		t.Fatal(err)
	}

	isProtected := func(p string) bool { return strings.HasPrefix(p, ".github/") }
	prep, err := r.PrepareMerge(ctx, url, "agy/T-dir", "main", headSHA, baseSHA, t.TempDir(), isProtected)
	if err != nil {
		t.Fatalf("PrepareMerge() = %v", err)
	}
	if prep.CleanTreeSHA == "" || len(prep.Conflicts) != 0 {
		t.Fatalf("prep = %+v; want clean merge", prep)
	}

	// Directory replaced by file, and file replaced by directory, both succeeded.
	repInfo, err := os.Lstat(filepath.Join(r.WorkTree, "replaced"))
	if err != nil || !repInfo.Mode().IsRegular() {
		t.Fatalf("replaced Lstat = %v, %v; want regular file", repInfo, err)
	}
	if b, err := os.ReadFile(filepath.Join(r.WorkTree, "replaced")); err != nil || string(b) != "now a regular file\n" {
		t.Fatalf("replaced = %q, %v", b, err)
	}
	if b, err := os.ReadFile(filepath.Join(r.WorkTree, "became", "child.txt")); err != nil || string(b) != "now inside dir\n" {
		t.Fatalf("became/child.txt = %q, %v", b, err)
	}
	if target, err := os.Readlink(filepath.Join(r.WorkTree, ".github", "alias.yml")); err != nil || target != "ci.yml" {
		t.Fatalf(".github/alias.yml Readlink = %q, %v", target, err)
	}

	// Files outside r.WorkTree were neither deleted nor overwritten through symlinks.
	if b, err := os.ReadFile(filepath.Join(outside, "gone.txt")); err != nil || string(b) != "keep safe\n" {
		t.Fatalf("outside/gone.txt = %q, %v; want untouched 'keep safe\\n'", b, err)
	}
	if b, err := os.ReadFile(filepath.Join(outside, "added.txt")); err != nil || string(b) != "keep outside\n" {
		t.Fatalf("outside/added.txt = %q, %v; want untouched 'keep outside\\n'", b, err)
	}
	sub2Info, err := os.Lstat(filepath.Join(r.WorkTree, "sub2"))
	if err != nil || !sub2Info.IsDir() {
		t.Fatalf("sub2 Lstat = %v, %v; want real directory", sub2Info, err)
	}
	if b, err := os.ReadFile(filepath.Join(r.WorkTree, "sub2", "added.txt")); err != nil || string(b) != "from main\n" {
		t.Fatalf("sub2/added.txt = %q, %v", b, err)
	}

	for _, bad := range []string{"", "/abs", "../escape", "a/../b", "a/.git/config", "a\\b"} {
		if _, err := cleanMergeRel(bad); err == nil {
			t.Fatalf("cleanMergeRel(%q) = nil, want error", bad)
		}
	}
}

func TestEnsureMergeBaseProtocolsEmptyRefspecsDirectFetchAndOrphanHistory(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	origin, mergeBase := newRepo(t)

	mustGit(t, origin.WorkTree, "checkout", "-q", "-b", "agy/T-fetch")
	headSHA := commit(t, origin, "pr.txt", "pr\n")

	mustGit(t, origin.WorkTree, "checkout", "-q", "main")
	baseSHA := commit(t, origin, "main.txt", "main\n")

	mustGit(t, origin.WorkTree, "checkout", "-q", "-b", "side-only", mergeBase)
	sideSHA := commit(t, origin, "side.txt", "side\n")

	mustGit(t, origin.WorkTree, "checkout", "-q", "--orphan", "orphan")
	mustGit(t, origin.WorkTree, "rm", "-rf", "-q", ".")
	orphanSHA := commit(t, origin, "orphan.txt", "orphan\n")
	mustGit(t, origin.WorkTree, "checkout", "-q", "main")

	url := "file://" + origin.WorkTree

	rProto := runRepo(t)
	if err := Clone(ctx, url, "agy/T-fetch", rProto); err != nil {
		t.Fatal(err)
	}
	if _, err := rProto.ensureMergeBase(ctx, "http://example.invalid/repo.git", "agy/T-fetch", "main", headSHA, baseSHA); err == nil || !strings.Contains(err.Error(), "supports https, ssh or file URLs") {
		t.Fatalf("ensureMergeBase(http) = %v; want protocol error", err)
	}

	rEmpty := runRepo(t)
	if err := Clone(ctx, url, "agy/T-fetch", rEmpty); err != nil {
		t.Fatal(err)
	}
	gotMB, err := rEmpty.ensureMergeBase(ctx, url, "", "", headSHA, baseSHA)
	if err != nil || gotMB != mergeBase {
		t.Fatalf("ensureMergeBase(empty refspecs) = %q, %v; want %s", gotMB, err, mergeBase)
	}

	rSide := runRepo(t)
	if err := Clone(ctx, url, "agy/T-fetch", rSide); err != nil {
		t.Fatal(err)
	}
	gotSideMB, err := rSide.ensureMergeBase(ctx, url, "agy/T-fetch", "main", headSHA, sideSHA)
	if err != nil || gotSideMB != mergeBase {
		t.Fatalf("ensureMergeBase(direct baseSHA fallback) = %q, %v; want %s", gotSideMB, err, mergeBase)
	}

	rOrphan := runRepo(t)
	if err := Clone(ctx, url, "agy/T-fetch", rOrphan); err != nil {
		t.Fatal(err)
	}
	if _, err := rOrphan.ensureMergeBase(ctx, url, "agy/T-fetch", "orphan", headSHA, orphanSHA); err == nil || !strings.Contains(err.Error(), "history incomplete after fetch") {
		t.Fatalf("ensureMergeBase(orphan) = %v; want history incomplete after fetch", err)
	}
}

func TestTryCompleteMergeBaseShallowBoundariesAndTreeSHAErrors(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, rootSHA := newRepo(t)
	midSHA := commit(t, r, "mid.txt", "mid\n")

	mustGit(t, r.WorkTree, "checkout", "-q", "-b", "side-a", midSHA)
	a1 := commit(t, r, "a.txt", "a1\n")

	mustGit(t, r.WorkTree, "checkout", "-q", "main")
	b1 := commit(t, r, "b.txt", "b1\n")

	mustGit(t, r.WorkTree, "checkout", "-q", "-b", "criss-head", a1)
	mustGit(t, r.WorkTree, "merge", "--no-ff", "-q", "-m", "merge b1", b1)
	crissHead := commit(t, r, "head.txt", "h\n")

	mustGit(t, r.WorkTree, "checkout", "-q", "-b", "side-b", b1)
	b2 := commit(t, r, "b2.txt", "b2\n")

	mustGit(t, r.WorkTree, "checkout", "-q", "main")
	mustGit(t, r.WorkTree, "merge", "--no-ff", "-q", "-m", "merge a1", a1)
	crissBase := commit(t, r, "base.txt", "b\n")

	if mb, ok := r.tryCompleteMergeBase(ctx, "invalid-head", b1); ok || mb != "" {
		t.Fatalf("tryCompleteMergeBase(invalid head) = %q, %v; want empty, false", mb, ok)
	}

	shallowPath := filepath.Join(r.GitDir, "shallow")
	writeFile(t, shallowPath, fmt.Sprintf("%s\n", rootSHA))
	if mb, ok := r.tryCompleteMergeBase(ctx, a1, b1); !ok || mb != midSHA {
		t.Fatalf("tryCompleteMergeBase(complete above shallow root) = %q, %v; want %s, true", mb, ok, midSHA)
	}

	writeFile(t, shallowPath, fmt.Sprintf("%s\n%s\n", a1, b1))
	if mb, ok := r.tryCompleteMergeBase(ctx, crissHead, crissBase); ok || mb != "" {
		t.Fatalf("tryCompleteMergeBase(multiple shallow bases) = %q, %v; want empty, false", mb, ok)
	}
	if mb, ok := r.tryCompleteMergeBase(ctx, crissHead, b2); ok || mb != "" {
		t.Fatalf("tryCompleteMergeBase(reachable shallow commit) = %q, %v; want empty, false", mb, ok)
	}
	if err := os.Remove(shallowPath); err != nil {
		t.Fatal(err)
	}

	badURL := "file://" + filepath.Join(t.TempDir(), "missing-remote")
	if _, err := r.ensureMergeBase(ctx, badURL, "criss-head", "main", crissHead, strings.Repeat("f", 40)); err == nil {
		t.Fatal("ensureMergeBase(missing remote) succeeded, want error")
	}

	invalidRepo := Repo{GitDir: filepath.Join(t.TempDir(), "not-a-git-dir"), WorkTree: t.TempDir()}
	if _, err := invalidRepo.isShallow(ctx); err == nil {
		t.Fatal("isShallow(invalid repo) succeeded, want error")
	}
	if _, err := invalidRepo.mergeNoCommit(ctx, crissBase); err == nil {
		t.Fatal("mergeNoCommit(invalid repo) succeeded, want error")
	}
	if _, err := r.mergeNoCommit(ctx, "invalid-merge-rev"); err == nil {
		t.Fatal("mergeNoCommit(invalid rev) succeeded, want error")
	}

	noParentRepo := Repo{GitDir: filepath.Join(t.TempDir(), "missing-parent", "git"), WorkTree: r.WorkTree}
	if _, err := noParentRepo.TreeSHA(ctx); err == nil {
		t.Fatal("TreeSHA(missing GitDir parent) succeeded, want error")
	}
	if _, err := invalidRepo.TreeSHA(ctx); err == nil {
		t.Fatal("TreeSHA(invalid GitDir) succeeded, want error")
	}
	noWorkRepo := Repo{GitDir: r.GitDir, WorkTree: filepath.Join(t.TempDir(), "missing-work")}
	if _, err := noWorkRepo.TreeSHA(ctx); err == nil {
		t.Fatal("TreeSHA(missing WorkTree) succeeded, want error")
	}
	syncDir := filepath.Join(r.GitDir, syncPathsFile)
	if err := os.Mkdir(syncDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := r.TreeSHA(ctx); err == nil {
		t.Fatal("TreeSHA(directory at agy-sync-paths) succeeded, want error")
	}
	if err := os.RemoveAll(syncDir); err != nil {
		t.Fatal(err)
	}
	if tree, err := r.TreeSHA(ctx); err != nil || tree == "" {
		t.Fatalf("TreeSHA(valid) = %q, %v; want non-empty tree SHA", tree, err)
	}
}

func TestCommitPatchEnsureCommitAndPrepareSeedMergeFromShallowClone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	origin, _ := newRepo(t)
	writeFile(t, filepath.Join(origin.WorkTree, ".gitignore"), "node_modules/\n")
	writeFile(t, filepath.Join(origin.WorkTree, "log.md"), "# Log\n\n## 2026-11-15\n- base entry\n")
	writeFile(t, filepath.Join(origin.WorkTree, "obsolete.txt"), "remove me\n")
	writeFile(t, filepath.Join(origin.WorkTree, ".github", "ci.yml"), "on: push\n")
	seedBase := commit(t, origin, "shared.go", "package demo\n\nconst Top = 1\n\n\n\nconst Bottom = 1\n")

	// Build a saved checkpoint patch rooted at seedBase on a scratch branch, then discard the branch.
	mustGit(t, origin.WorkTree, "checkout", "-q", "-b", "scratch-seed")
	if err := os.Remove(filepath.Join(origin.WorkTree, "obsolete.txt")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(origin.WorkTree, "feature.go"), "package demo\n\nconst Feature = true\n")
	writeFile(t, filepath.Join(origin.WorkTree, "shared.go"), "package demo\n\nconst Top = 1\n\n\n\nconst Bottom = 2\n")
	writeFile(t, filepath.Join(origin.WorkTree, "log.md"), "# Log\n\n## 2026-11-16\n- seed entry\n\n## 2026-11-15\n- base entry\n")
	seedPatch, _, err := origin.Patch(ctx, seedBase)
	if err != nil || len(seedPatch) == 0 {
		t.Fatalf("origin.Patch(seedBase) = %q, %v", seedPatch, err)
	}
	mustGit(t, origin.WorkTree, "checkout", "-q", "--force", "main")
	mustGit(t, origin.WorkTree, "branch", "-D", "scratch-seed")

	// Advance main across two commits: a clean same-file edit + workflow update, then a conflicting log.md prepend.
	writeFile(t, filepath.Join(origin.WorkTree, ".github", "ci.yml"), "on: [push, pull_request]\n")
	cleanMainSHA := commit(t, origin, "shared.go", "package demo\n\nconst Top = 2\n\n\n\nconst Bottom = 1\n")
	conflictedMainSHA := commit(t, origin, "log.md", "# Log\n\n## 2026-11-16\n- upstream entry\n\n## 2026-11-15\n- base entry\n")

	patchPath := filepath.Join(t.TempDir(), "seed.patch")
	writeFile(t, patchPath, string(seedPatch))
	url := "file://" + origin.WorkTree
	isProtected := func(p string) bool { return strings.HasPrefix(p, ".github/") }

	// 1. Conflicted 3-way seed merge from a shallow (--depth 1) clone of advanced main.
	copies := newCopies(t)
	r := runRepo(t)
	if err := copies.Clone(ctx, url, "main", r); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(r.WorkTree, "node_modules", "pkg", "index.js"), "module.exports = 1;\n")

	if err := r.EnsureCommit(ctx, url, "main", seedBase, conflictedMainSHA); err != nil {
		t.Fatalf("EnsureCommit() = %v", err)
	}
	files, seedCommitSHA, err := r.CommitPatch(ctx, seedBase, patchPath)
	if err != nil || seedCommitSHA == "" || len(files) != 4 {
		t.Fatalf("CommitPatch() = (%d files, %q, %v); want 4 files and synthetic commit", len(files), seedCommitSHA, err)
	}
	if gotHead := head(t, r); gotHead != conflictedMainSHA {
		t.Fatalf("HeadSHA after CommitPatch = %s, want %s", gotHead, conflictedMainSHA)
	}

	diffDir := t.TempDir()
	prep, err := r.PrepareSeedMerge(ctx, url, "main", seedCommitSHA, conflictedMainSHA, diffDir, isProtected)
	if err != nil {
		t.Fatalf("PrepareSeedMerge() = %v", err)
	}
	if prep.MergeBase != seedBase || !slices.Equal(prep.Conflicts, []string{"log.md"}) || len(prep.ProtectedConflicts) != 0 {
		t.Fatalf("prep = %+v, want mergeBase=%s and Conflicts=[log.md]", prep, seedBase)
	}
	if gotHead := head(t, r); gotHead != conflictedMainSHA {
		t.Fatalf("HeadSHA after PrepareSeedMerge = %s, want %s", gotHead, conflictedMainSHA)
	}
	if b, err := os.ReadFile(filepath.Join(r.WorkTree, "node_modules", "pkg", "index.js")); err != nil || len(b) == 0 {
		t.Fatalf("setup artifact lost: %v", err)
	}
	if _, err := os.Stat(filepath.Join(r.WorkTree, "obsolete.txt")); !os.IsNotExist(err) {
		t.Fatalf("obsolete.txt should be deleted by seed merge: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(r.WorkTree, "feature.go")); err != nil || !strings.Contains(string(b), "Feature = true") {
		t.Fatalf("feature.go = %q, %v", b, err)
	}
	sharedRaw, err := os.ReadFile(filepath.Join(r.WorkTree, "shared.go"))
	if err != nil || !strings.Contains(string(sharedRaw), "Top = 2") || !strings.Contains(string(sharedRaw), "Bottom = 2") {
		t.Fatalf("shared.go = %q, %v; want both Top=2 and Bottom=2", sharedRaw, err)
	}
	logRaw, err := os.ReadFile(filepath.Join(r.WorkTree, "log.md"))
	if err != nil || !strings.Contains(string(logRaw), "<<<<<<< HEAD") || !strings.Contains(string(logRaw), "seed entry") || !strings.Contains(string(logRaw), "upstream entry") {
		t.Fatalf("log.md missing 3-way conflict markers:\n%s (%v)", logRaw, err)
	}
	if len(prep.ChangeBChunks) == 0 || len(prep.ChangeAChunks) == 0 {
		t.Fatalf("expected ChangeB and ChangeA diff chunks, got B=%+v A=%+v", prep.ChangeBChunks, prep.ChangeAChunks)
	}

	markers, markerless, err := r.UnresolvedConflicts(ctx, seedCommitSHA, conflictedMainSHA, prep, []string{"log.md"})
	if err != nil || !slices.Equal(markers, []string{"log.md"}) || len(markerless) != 0 {
		t.Fatalf("UnresolvedConflicts(before resolve) = %v, %v, %v", markers, markerless, err)
	}
	writeFile(t, filepath.Join(r.WorkTree, "log.md"), "# Log\n\n## 2026-11-16\n- seed entry\n- upstream entry\n\n## 2026-11-15\n- base entry\n")
	markers, markerless, err = r.UnresolvedConflicts(ctx, seedCommitSHA, conflictedMainSHA, prep, []string{"log.md"})
	if err != nil || len(markers) != 0 || len(markerless) != 0 {
		t.Fatalf("UnresolvedConflicts(after resolve) = %v, %v, %v", markers, markerless, err)
	}
	finalPatch, changedFiles, err := r.Patch(ctx, conflictedMainSHA)
	if err != nil || len(finalPatch) == 0 || !slices.Equal(changedFiles, []string{"feature.go", "log.md", "obsolete.txt", "shared.go"}) {
		t.Fatalf("Patch(conflictedMainSHA) = %v, len=%d, err=%v", changedFiles, len(finalPatch), err)
	}

	// 2. Clean 3-way seed merge onto cleanMainSHA produces CleanTreeSHA with zero conflicts.
	rClean := runRepo(t)
	if err := copies.Clone(ctx, url, "main", rClean); err != nil {
		t.Fatal(err)
	}
	if err := rClean.EnsureCommit(ctx, url, "main", seedBase, conflictedMainSHA); err != nil {
		t.Fatal(err)
	}
	mustGit(t, rClean.WorkTree, "checkout", "-q", "--force", cleanMainSHA)
	_, cleanSeedSHA, err := rClean.CommitPatch(ctx, seedBase, patchPath)
	if err != nil {
		t.Fatal(err)
	}
	cleanPrep, err := rClean.PrepareSeedMerge(ctx, url, "main", cleanSeedSHA, cleanMainSHA, t.TempDir(), isProtected)
	if err != nil || len(cleanPrep.Conflicts) != 0 || cleanPrep.CleanTreeSHA == "" {
		t.Fatalf("PrepareSeedMerge(clean) = %+v, %v", cleanPrep, err)
	}

	// 3. Protected-path conflict in PrepareSeedMerge leaves rClean.WorkTree untouched.
	protPatchPath := filepath.Join(t.TempDir(), "prot.patch")
	writeFile(t, protPatchPath, "diff --git a/.github/ci.yml b/.github/ci.yml\n--- a/.github/ci.yml\n+++ b/.github/ci.yml\n@@ -1 +1 @@\n-on: push\n+on: workflow_dispatch\n")
	_, protSeedSHA, err := rClean.CommitPatch(ctx, seedBase, protPatchPath)
	if err != nil {
		t.Fatal(err)
	}
	protPrep, err := rClean.PrepareSeedMerge(ctx, url, "main", protSeedSHA, cleanMainSHA, t.TempDir(), isProtected)
	if err != nil || !slices.Equal(protPrep.ProtectedConflicts, []string{".github/ci.yml"}) {
		t.Fatalf("PrepareSeedMerge(protected conflict) = %+v, %v", protPrep, err)
	}
}

func TestDiffTreePaths(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, _ := newRepo(t)
	commit(t, r, "site.txt", "initial\n")
	if _, err := r.DiffTreePaths(ctx, "not-a-sha", strings.Repeat("a", 40)); err == nil {
		t.Fatal("DiffTreePaths(invalid from) succeeded, want error")
	}
	if _, err := r.DiffTreePaths(ctx, strings.Repeat("a", 40), "bad"); err == nil {
		t.Fatal("DiffTreePaths(invalid to) succeeded, want error")
	}
	treeA, err := r.TreeSHA(ctx)
	if err != nil {
		t.Fatalf("TreeSHA(A) = %v", err)
	}
	if same, err := r.DiffTreePaths(ctx, treeA, treeA); err != nil || len(same) != 0 {
		t.Fatalf("DiffTreePaths(same) = %v, %v; want nil, nil", same, err)
	}
	writeFile(t, filepath.Join(r.WorkTree, "added.txt"), "new\n")
	writeFile(t, filepath.Join(r.WorkTree, "site.txt"), "changed\n")
	treeB, err := r.TreeSHA(ctx)
	if err != nil {
		t.Fatalf("TreeSHA(B) = %v", err)
	}
	got, err := r.DiffTreePaths(ctx, treeA, treeB)
	if err != nil {
		t.Fatalf("DiffTreePaths(A, B) = %v", err)
	}
	if !slices.Equal(got, []string{"added.txt", "site.txt"}) {
		t.Fatalf("DiffTreePaths(A, B) = %v; want [added.txt site.txt]", got)
	}
}
