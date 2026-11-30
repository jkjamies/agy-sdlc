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

func TestSymlinkTargetEmptyDiffAndExecModeInVerifyProtectedMerge(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, _ := newRepo(t)
	if err := os.Symlink("ci.yml", filepath.Join(r.WorkTree, ".github", "link.yml")); err != nil {
		t.Fatal(err)
	}
	scriptPath := filepath.Join(r.WorkTree, ".github", "run.sh")
	if err := os.WriteFile(scriptPath, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	mustGit(t, r.WorkTree, "add", "-A")
	mustGit(t, r.WorkTree, "commit", "-q", "-m", "add symlink and script")
	mergeBase := head(t, r)

	// Empty commit on PR branch so Change B diff is empty.
	mustGit(t, r.WorkTree, "checkout", "-q", "-b", "agy/T-4")
	mustGit(t, r.WorkTree, "commit", "-q", "--allow-empty", "-m", "empty")
	headSHA := head(t, r)

	mustGit(t, r.WorkTree, "checkout", "-q", "main")
	baseSHA := commit(t, r, "readme.md", "hi\n")

	target, ok, err := r.SymlinkTarget(ctx, mergeBase, ".github/link.yml")
	if err != nil || !ok || target != "ci.yml" {
		t.Fatalf("SymlinkTarget(link.yml) = %q, %v, %v", target, ok, err)
	}
	if _, ok, err := r.SymlinkTarget(ctx, mergeBase, ".github/run.sh"); err != nil || ok {
		t.Fatalf("SymlinkTarget(run.sh) = %v, %v; want false", ok, err)
	}

	mustGit(t, r.WorkTree, "checkout", "-q", "agy/T-4")
	diffDir := t.TempDir()
	isProtected := func(p string) bool { return strings.HasPrefix(p, ".github/") }
	prep, err := r.PrepareMerge(ctx, "", "agy/T-4", "main", headSHA, baseSHA, diffDir, isProtected)
	if err != nil {
		t.Fatal(err)
	}
	if len(prep.ChangeBChunks) != 1 || len(prep.ChangeBChunks[0].Files) != 0 {
		t.Fatalf("empty Change B chunk = %+v", prep.ChangeBChunks)
	}
	if touched, err := r.VerifyProtectedMerge(ctx, headSHA, prep, isProtected); err != nil || len(touched) != 0 {
		t.Fatalf("VerifyProtectedMerge() = %v, %v", touched, err)
	}
	// Changing executable mode on .github/run.sh is detected.
	if err := os.Chmod(scriptPath, 0o644); err != nil {
		t.Fatal(err)
	}
	if touched, err := r.VerifyProtectedMerge(ctx, headSHA, prep, isProtected); err != nil || !slices.Equal(touched, []string{".github/run.sh"}) {
		t.Fatalf("VerifyProtectedMerge(chmod) = %v, %v; want [.github/run.sh]", touched, err)
	}
}

func TestVerifyProtectedMergeAllowsUntouchedEOLConvertedProtectedFile(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	origin, _ := newRepo(t)
	writeFile(t, filepath.Join(origin.WorkTree, ".gitattributes"), ".github/*.ps1 text eol=crlf\n")
	writeFile(t, filepath.Join(origin.WorkTree, ".github", "win.ps1"), "Write-Host 'one'\r\nWrite-Host 'two'\r\n")
	mustGit(t, origin.WorkTree, "add", "-A")
	mustGit(t, origin.WorkTree, "commit", "-q", "-m", "add crlf protected script")

	mustGit(t, origin.WorkTree, "checkout", "-q", "-b", "agy/T-crlf")
	headSHA := commit(t, origin, "feature.go", "package feature\n")

	mustGit(t, origin.WorkTree, "checkout", "-q", "main")
	baseSHA := commit(t, origin, "upstream.go", "package upstream\n")

	url := "file://" + origin.WorkTree
	r := runRepo(t)
	if err := Clone(ctx, url, "agy/T-crlf", r); err != nil {
		t.Fatal(err)
	}
	rawPS1, err := os.ReadFile(filepath.Join(r.WorkTree, ".github", "win.ps1"))
	if err != nil || !strings.Contains(string(rawPS1), "\r\n") {
		t.Fatalf("expected CRLF checkout of .github/win.ps1, got %q, %v", rawPS1, err)
	}

	isProtected := func(p string) bool { return strings.HasPrefix(p, ".github/") }
	prep, err := r.PrepareMerge(ctx, url, "agy/T-crlf", "main", headSHA, baseSHA, t.TempDir(), isProtected)
	if err != nil {
		t.Fatalf("PrepareMerge() = %v", err)
	}
	touched, err := r.VerifyProtectedMerge(ctx, headSHA, prep, isProtected)
	if err != nil || len(touched) != 0 {
		t.Fatalf("VerifyProtectedMerge(untouched CRLF) = %v, %v; want none", touched, err)
	}

	writeFile(t, filepath.Join(r.WorkTree, ".github", "win.ps1"), "Write-Host 'tampered'\r\n")
	if touched, err := r.VerifyProtectedMerge(ctx, headSHA, prep, isProtected); err != nil || !slices.Equal(touched, []string{".github/win.ps1"}) {
		t.Fatalf("VerifyProtectedMerge(tampered CRLF) = %v, %v; want [.github/win.ps1]", touched, err)
	}
}

func TestCopyEntryDirectoriesRootHelpersAndIgnoredSyncBatches(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	srcDir := t.TempDir()
	writeFile(t, filepath.Join(srcDir, "bundle", "sub", "item.txt"), "hello\n")
	if err := os.Symlink("item.txt", filepath.Join(srcDir, "bundle", "sub", "item.link")); err != nil {
		t.Fatal(err)
	}

	dstDir := t.TempDir()
	writeFile(t, filepath.Join(dstDir, "bundle"), "blocking regular file\n")
	dstRoot, err := os.OpenRoot(filepath.Clean(dstDir))
	if err != nil {
		t.Fatal(err)
	}
	defer dstRoot.Close()

	bundleSrc := filepath.Join(srcDir, "bundle")
	bundleInfo, err := os.Lstat(bundleSrc)
	if err != nil {
		t.Fatal(err)
	}
	if err := copyEntry(dstRoot, bundleSrc, "bundle", bundleInfo); err != nil {
		t.Fatalf("copyEntry(replace file with dir) = %v", err)
	}
	if err := copyEntry(dstRoot, bundleSrc, "bundle", bundleInfo); err != nil {
		t.Fatalf("copyEntry(existing dir) = %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(dstDir, "bundle", "sub", "item.txt")); err != nil || string(b) != "hello\n" {
		t.Fatalf("copied item.txt = %q, %v", b, err)
	}
	if gotLink, err := os.Readlink(filepath.Join(dstDir, "bundle", "sub", "item.link")); err != nil || gotLink != "item.txt" {
		t.Fatalf("copied item.link = %q, %v", gotLink, err)
	}

	writeFile(t, filepath.Join(dstDir, "plain"), "not a dir\n")
	if err := mkdirAllInRoot(dstRoot, filepath.Join("plain", "child.txt")); err == nil || !strings.Contains(err.Error(), "non-directory ancestor") {
		t.Fatalf("mkdirAllInRoot(regular ancestor) = %v; want non-directory ancestor error", err)
	}

	writeFile(t, filepath.Join(dstDir, "keep", "sibling.txt"), "stay\n")
	writeFile(t, filepath.Join(dstDir, "keep", "empty", "leaf.txt"), "go\n")
	if err := removeUnderRealDirs(dstRoot, filepath.Join("keep", "empty", "leaf.txt")); err != nil {
		t.Fatalf("removeUnderRealDirs() = %v", err)
	}
	if _, err := os.Stat(filepath.Join(dstDir, "keep", "empty")); !os.IsNotExist(err) {
		t.Fatalf("expected empty parent pruned, stat err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(dstDir, "keep", "sibling.txt")); err != nil {
		t.Fatalf("expected non-empty parent preserved: %v", err)
	}
	if err := removeInRoot(dstRoot, "nonexistent.txt"); err != nil {
		t.Fatalf("removeInRoot(missing) = %v", err)
	}

	if got := entryOID("other:p---------"); got != "" {
		t.Fatalf("entryOID(other) = %q, want empty", got)
	}
	if got := entryOID("no-colon"); got != "" {
		t.Fatalf("entryOID(no-colon) = %q, want empty", got)
	}
	if got := entryOID("100644:deadbeef"); got != "deadbeef" {
		t.Fatalf("entryOID(blob) = %q, want deadbeef", got)
	}

	if got := movedAsidePaths(unmergedEntry{path: "plain.txt"}, nil, nil, nil); len(got) != 0 {
		t.Fatalf("movedAsidePaths(no tilde) = %v, want empty", got)
	}
	u := unmergedEntry{path: "cfg.yml~HEAD", stage2: "100644:aaa"}
	headTree := map[string]string{"cfg.yml": "100644:aaa", "cfg.yml~HEAD": "100644:other"}
	if got := movedAsidePaths(u, map[string]string{"cfg.yml": "100644:resolved"}, headTree, nil); len(got) != 0 {
		t.Fatalf("movedAsidePaths(stage0 resolved) = %v, want empty", got)
	}
	if got := movedAsidePaths(u, nil, headTree, nil); !slices.Equal(got, []string{"cfg.yml"}) {
		t.Fatalf("movedAsidePaths(matches stage2) = %v, want [cfg.yml]", got)
	}

	repo, _ := newRepo(t)
	writeFile(t, filepath.Join(repo.WorkTree, ".gitignore"), "dist/\n")
	headSHA := commit(t, repo, "tracked.txt", "v1\n")

	writeFile(t, filepath.Join(repo.GitDir, syncPathsFile), "")
	if changed, err := repo.Changed(ctx, headSHA); err != nil || len(changed) != 0 {
		t.Fatalf("Changed(empty syncPaths) = %v, %v; want empty", changed, err)
	}

	writeFile(t, filepath.Join(repo.GitDir, syncPathsFile), "../escape\x00.git/config\x00tracked.txt\x00")
	if changed, err := repo.Changed(ctx, headSHA); err != nil || len(changed) != 0 {
		t.Fatalf("Changed(unsafe and unignored syncPaths) = %v, %v; want empty", changed, err)
	}

	var batchPaths []string
	for i := range 205 {
		rel := fmt.Sprintf("dist/f%03d.js", i)
		writeFile(t, filepath.Join(repo.WorkTree, filepath.FromSlash(rel)), "1\n")
		batchPaths = append(batchPaths, rel)
	}
	writeFile(t, filepath.Join(repo.GitDir, syncPathsFile), strings.Join(batchPaths, "\x00"))
	changed, err := repo.Changed(ctx, headSHA)
	if err != nil || len(changed) != 205 {
		t.Fatalf("Changed(205 ignored sync paths) len=%d, err=%v; want 205", len(changed), err)
	}

	if _, ok, err := repo.SymlinkTarget(ctx, headSHA, "missing.txt"); err != nil || ok {
		t.Fatalf("SymlinkTarget(missing) = %v, %v; want false, nil", ok, err)
	}
	if _, _, err := repo.SymlinkTarget(ctx, "invalid-rev", "tracked.txt"); err == nil {
		t.Fatal("SymlinkTarget(invalid-rev) succeeded, want error")
	}
	if _, err := repo.workTreeEntry(ctx, "../escape"); err == nil {
		t.Fatal("workTreeEntry(unsafe) succeeded, want error")
	}
	if got, err := repo.workTreeEntry(ctx, "missing.txt"); err != nil || got != "" {
		t.Fatalf("workTreeEntry(missing) = %q, %v; want empty", got, err)
	}
	if got, err := repo.workTreeEntry(ctx, "dist"); err != nil || got != "" {
		t.Fatalf("workTreeEntry(dir) = %q, %v; want empty", got, err)
	}

	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := repo.workTreeEntry(canceledCtx, "tracked.txt"); err == nil {
		t.Fatal("workTreeEntry(canceled) succeeded, want error")
	}
	if _, _, _, err := readRegularInRoot(canceledCtx, dstRoot, "plain"); err == nil {
		t.Fatal("readRegularInRoot(canceled) succeeded, want error")
	}
	plainInfo, err := dstRoot.Lstat("plain")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("loop.link", filepath.Join(dstDir, "loop.link")); err != nil {
		t.Fatal(err)
	}
	if _, _, ok, retry, err := openAndReadRegular(dstRoot, "loop.link", plainInfo); err != nil || ok || retry {
		t.Fatalf("openAndReadRegular(loop symlink) = ok:%v retry:%v err:%v; want false, false, nil", ok, retry, err)
	}
	if _, _, ok, retry, err := openAndReadRegular(dstRoot, "no-such-file", plainInfo); err != nil || ok || retry {
		t.Fatalf("openAndReadRegular(missing) = ok:%v retry:%v err:%v; want false, false, nil", ok, retry, err)
	}

	if markers, err := repo.ConflictMarkers(ctx, headSHA, headSHA, nil); err != nil || len(markers) != 0 {
		t.Fatalf("ConflictMarkers(nil) = %v, %v; want empty", markers, err)
	}
	if sizes, err := repo.conflictMarkerSizesAt(ctx, "", []string{"tracked.txt"}); err != nil || len(sizes) != 0 {
		t.Fatalf("conflictMarkerSizesAt(empty rev) = %v, %v; want empty", sizes, err)
	}
	extracted := extractMarkerLines([]byte("<<<<<<< ours\r\nours\r\n||||||| base\r\nbase\r\n=======\r\ntheirs\r\n>>>>>>> theirs\r\n"), 0)
	if !slices.Contains(extracted, "||||||| base") || !slices.Contains(extracted, "=======") {
		t.Fatalf("extractMarkerLines(diff3 CRLF) = %v; want diff3 base and separator markers", extracted)
	}
}

func TestRootHelpersRemoveNestedDirsOpenRegularAndWorkTreeEntryErrors(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	srcDir := t.TempDir()
	execSrc := filepath.Join(srcDir, "run.sh")
	if err := os.WriteFile(execSrc, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	execInfo, err := os.Lstat(execSrc)
	if err != nil {
		t.Fatal(err)
	}
	linkSrc := filepath.Join(srcDir, "run.link")
	if err := os.Symlink("run.sh", linkSrc); err != nil {
		t.Fatal(err)
	}
	linkInfo, err := os.Lstat(linkSrc)
	if err != nil {
		t.Fatal(err)
	}
	subDirSrc := filepath.Join(srcDir, "pkg")
	if err := os.MkdirAll(subDirSrc, 0o755); err != nil {
		t.Fatal(err)
	}
	dirInfo, err := os.Lstat(subDirSrc)
	if err != nil {
		t.Fatal(err)
	}

	dstDir := t.TempDir()
	writeFile(t, filepath.Join(dstDir, "plain"), "regular file\n")
	writeFile(t, filepath.Join(dstDir, "nested", "inner", "a.txt"), "a\n")
	writeFile(t, filepath.Join(dstDir, "nested", "b.txt"), "b\n")
	if err := os.Symlink("b.txt", filepath.Join(dstDir, "nested", "b.link")); err != nil {
		t.Fatal(err)
	}

	dstRoot, err := os.OpenRoot(filepath.Clean(dstDir))
	if err != nil {
		t.Fatal(err)
	}
	defer dstRoot.Close()

	if err := removeInRoot(dstRoot, "nested"); err != nil {
		t.Fatalf("removeInRoot(nested dir) = %v", err)
	}
	if _, err := os.Stat(filepath.Join(dstDir, "nested")); !os.IsNotExist(err) {
		t.Fatalf("expected nested dir removed, stat err = %v", err)
	}
	if err := removeInRoot(dstRoot, filepath.Join("plain", "child")); err == nil {
		t.Fatal("removeInRoot(file ancestor) succeeded, want error")
	}

	pruneEmptyParents(dstRoot, filepath.Join("plain", "child.txt"))
	pruneEmptyParents(dstRoot, filepath.Join("missing-anc", "child.txt"))
	if _, err := os.Stat(filepath.Join(dstDir, "plain")); err != nil {
		t.Fatalf("pruneEmptyParents removed regular file ancestor: %v", err)
	}

	if err := copyEntry(dstRoot, execSrc, filepath.Join("bin", "run.sh"), execInfo); err != nil {
		t.Fatalf("copyEntry(exec file) = %v", err)
	}
	copiedExec, err := os.Lstat(filepath.Join(dstDir, "bin", "run.sh"))
	if err != nil || copiedExec.Mode()&0o111 == 0 {
		t.Fatalf("copied exec mode = %v, %v; want executable bit set", copiedExec, err)
	}
	if err := copyEntry(dstRoot, filepath.Join(srcDir, "missing-dir"), "out-dir", dirInfo); err == nil {
		t.Fatal("copyEntry(missing source dir) succeeded, want error")
	}
	if err := copyEntry(dstRoot, filepath.Join(srcDir, "missing.link"), "out.link", linkInfo); err == nil {
		t.Fatal("copyEntry(missing source symlink) succeeded, want error")
	}
	if err := copyEntry(dstRoot, filepath.Join(srcDir, "missing.sh"), "out.sh", execInfo); err == nil {
		t.Fatal("copyEntry(missing source file) succeeded, want error")
	}

	plainInfo, err := dstRoot.Lstat("plain")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, ok, retry, err := openAndReadRegular(dstRoot, filepath.Join("plain", "child"), plainInfo); err != nil || ok || retry {
		t.Fatalf("openAndReadRegular(non-dir ancestor) = ok:%v retry:%v err:%v; want false, false, nil", ok, retry, err)
	}

	closedRoot, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := closedRoot.Close(); err != nil {
		t.Fatal(err)
	}
	if _, _, _, _, err := openAndReadRegular(closedRoot, "plain", plainInfo); err == nil {
		t.Fatal("openAndReadRegular(closed root) succeeded, want error")
	}
	if _, _, _, err := readRegularInRoot(ctx, closedRoot, filepath.Join("sub", "plain")); err == nil {
		t.Fatal("readRegularInRoot(closed root) succeeded, want error")
	}
	if err := copyEntry(closedRoot, subDirSrc, filepath.Join("sub", "pkg"), dirInfo); err == nil {
		t.Fatal("copyEntry(closed root with ancestor) succeeded, want error")
	}
	if err := copyEntry(closedRoot, subDirSrc, "pkg", dirInfo); err == nil {
		t.Fatal("copyEntry(closed root dir) succeeded, want error")
	}
	if err := copyEntry(closedRoot, execSrc, "run.sh", execInfo); err == nil {
		t.Fatal("copyEntry(closed root file) succeeded, want error")
	}
	if err := removeUnderRealDirs(closedRoot, "run.sh"); err == nil {
		t.Fatal("removeUnderRealDirs(closed root) succeeded, want error")
	}

	r, headSHA := newRepo(t)
	writeFile(t, filepath.Join(r.WorkTree, "app.txt"), "hello\n")
	if err := os.Symlink("app.txt", filepath.Join(r.WorkTree, "app.link")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(r.WorkTree, "marked.txt"), "<<<<<<< ours\nours\n=======\ntheirs\n>>>>>>> theirs\n")

	missingWT := Repo{GitDir: r.GitDir, WorkTree: filepath.Join(t.TempDir(), "missing-wt")}
	if _, err := missingWT.workTreeEntry(ctx, "app.txt"); err == nil {
		t.Fatal("workTreeEntry(missing WorkTree) succeeded, want error")
	}
	noGitParent := Repo{GitDir: filepath.Join(t.TempDir(), "no-parent", "git"), WorkTree: r.WorkTree}
	if _, err := noGitParent.workTreeEntry(ctx, "app.link"); err == nil {
		t.Fatal("workTreeEntry(symlink hashBytes CreateTemp error) succeeded, want error")
	}
	if _, err := noGitParent.workTreeEntry(ctx, "app.txt"); err == nil {
		t.Fatal("workTreeEntry(regular hashBytes CreateTemp error) succeeded, want error")
	}
	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := r.hashBytes(canceledCtx, []byte("x")); err == nil {
		t.Fatal("hashBytes(canceled) succeeded, want error")
	}

	if touched, err := r.VerifyProtectedMerge(ctx, headSHA, MergePrep{}, nil); err != nil || len(touched) != 0 {
		t.Fatalf("VerifyProtectedMerge(nil fn) = %v, %v; want nil, nil", touched, err)
	}
	if touched, err := r.VerifyHeldMerge(ctx, headSHA, MergePrep{}, nil); err != nil || len(touched) != 0 {
		t.Fatalf("VerifyHeldMerge(nil fn) = %v, %v; want nil, nil", touched, err)
	}
	if touched, err := r.VerifyHeldMerge(ctx, headSHA, MergePrep{}, func(p string) bool { return p == "app.txt" }); err != nil || !slices.Equal(touched, []string{"app.txt"}) {
		t.Fatalf("VerifyHeldMerge(nil HeldBlobs) = %v, %v; want [app.txt], nil", touched, err)
	}
	if _, err := r.VerifyHeldMerge(ctx, "invalid-rev", MergePrep{}, func(string) bool { return true }); err == nil {
		t.Fatal("VerifyHeldMerge(invalid rev with nil HeldBlobs) succeeded, want error")
	}
	badProtPrep := MergePrep{ProtectedBlobs: map[string]string{"../escape": "100644:aaa"}}
	if _, err := r.VerifyProtectedMerge(ctx, headSHA, badProtPrep, func(string) bool { return true }); err == nil {
		t.Fatal("VerifyProtectedMerge(unsafe protected path) succeeded, want error")
	}

	if _, err := missingWT.ConflictMarkers(ctx, "", "", []string{"marked.txt"}); err == nil {
		t.Fatal("ConflictMarkers(missing WorkTree) succeeded, want error")
	}
	if _, err := r.ConflictMarkers(ctx, headSHA, headSHA, []string{"../escape"}); err == nil {
		t.Fatal("ConflictMarkers(unsafe path) succeeded, want error")
	}
	if hits, err := r.ConflictMarkers(ctx, "", "", []string{"marked.txt"}); err != nil || !slices.Equal(hits, []string{"marked.txt"}) {
		t.Fatalf("ConflictMarkers(empty revs) = %v, %v; want [marked.txt], nil", hits, err)
	}
	if _, err := r.ConflictMarkers(ctx, headSHA, "invalid-base-rev", []string{"marked.txt"}); err == nil {
		t.Fatal("ConflictMarkers(invalid base rev) succeeded, want error")
	}

	badMarkerless := MergePrep{
		MarkerlessConflicts: map[string]MarkerlessConflict{
			"marked.txt":    {PrepEntry: "100644:aaa"},
			"z/../bad-path": {PrepEntry: "100644:bbb"},
		},
	}
	if _, _, err := r.UnresolvedConflicts(ctx, headSHA, headSHA, badMarkerless, []string{"marked.txt"}); err == nil {
		t.Fatal("UnresolvedConflicts(unsafe markerless path) succeeded, want error")
	}
}

func TestPrepareMergeWithHeldPreservesCleanUpstreamAndFlagsConflictsOrEdits(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	origin, _ := newRepo(t)
	commit(t, origin, "AGENTS.md", "# Rules\nv1\n")

	mustGit(t, origin.WorkTree, "checkout", "-q", "-b", "agy/T-held")
	headClean := commit(t, origin, "app.go", "package app\n")

	mustGit(t, origin.WorkTree, "checkout", "-q", "main")
	baseClean := commit(t, origin, "AGENTS.md", "# Rules\nv2 on main\n")

	url := "file://" + origin.WorkTree
	isProtected := func(p string) bool { return strings.HasPrefix(p, ".github/") }
	isHeld := func(p string) bool { return p == "AGENTS.md" || p == ".coderabbit.yaml" }

	r := runRepo(t)
	if err := Clone(ctx, url, "agy/T-held", r); err != nil {
		t.Fatal(err)
	}
	prep, err := r.PrepareMergeWithHeld(ctx, url, "agy/T-held", "main", headClean, baseClean, t.TempDir(), isProtected, isHeld)
	if err != nil {
		t.Fatal(err)
	}
	// Clean upstream AGENTS.md update does not count as an agent-held modification.
	if touched, err := r.VerifyHeldMerge(ctx, headClean, prep, isHeld); err != nil || len(touched) != 0 {
		t.Fatalf("VerifyHeldMerge(clean upstream) = %v, %v; want empty", touched, err)
	}
	// Agent rolling back AGENTS.md or adding .coderabbit.yaml is flagged.
	writeFile(t, filepath.Join(r.WorkTree, "AGENTS.md"), "# Rules\nv1\n")
	writeFile(t, filepath.Join(r.WorkTree, ".coderabbit.yaml"), "reviews: {}\n")
	if touched, err := r.VerifyHeldMerge(ctx, headClean, prep, isHeld); err != nil || !slices.Equal(touched, []string{".coderabbit.yaml", "AGENTS.md"}) {
		t.Fatalf("VerifyHeldMerge(rollback+add) = %v, %v; want [.coderabbit.yaml AGENTS.md]", touched, err)
	}

	// Conflicted review-held path is allowed into the merge worktree (not in ProtectedConflicts)
	// and always flagged by VerifyHeldMerge even if resolved by deletion.
	mustGit(t, origin.WorkTree, "checkout", "-q", "agy/T-held")
	headConflict := commit(t, origin, "AGENTS.md", "# Rules\nbranch edit\n")

	rConf := runRepo(t)
	if err := Clone(ctx, url, "agy/T-held", rConf); err != nil {
		t.Fatal(err)
	}
	rConf.HeldFn = isHeld
	confPrep, err := rConf.PrepareMerge(ctx, url, "agy/T-held", "main", headConflict, baseClean, t.TempDir(), isProtected)
	if err != nil {
		t.Fatal(err)
	}
	if len(confPrep.ProtectedConflicts) != 0 || !slices.Equal(confPrep.Conflicts, []string{"AGENTS.md"}) {
		t.Fatalf("confPrep = %+v; want conflict on AGENTS.md, no ProtectedConflicts", confPrep)
	}
	if err := os.Remove(filepath.Join(rConf.WorkTree, "AGENTS.md")); err != nil {
		t.Fatal(err)
	}
	if touched, err := rConf.VerifyHeldMerge(ctx, headConflict, confPrep, isHeld); err != nil || !slices.Equal(touched, []string{"AGENTS.md"}) {
		t.Fatalf("VerifyHeldMerge(conflict resolved by deletion) = %v, %v; want [AGENTS.md]", touched, err)
	}
	if touched, err := r.VerifyHeldMerge(ctx, headClean, prep, nil); err != nil || touched != nil {
		t.Fatalf("VerifyHeldMerge(nil fn) = %v, %v; want nil", touched, err)
	}
	if touched, err := r.VerifyHeldMerge(ctx, baseClean, MergePrep{}, isHeld); err != nil || !slices.Equal(touched, []string{".coderabbit.yaml", "AGENTS.md"}) {
		t.Fatalf("VerifyHeldMerge(nil HeldBlobs) = %v, %v; want [.coderabbit.yaml AGENTS.md]", touched, err)
	}
	// When a file is already covered by ProtectedBlobs (for example via a hard-protected alias),
	// VerifyHeldMerge excludes it rather than flagging a missing HeldBlobs baseline.
	overlapPrep := prep
	overlapPrep.ProtectedBlobs = map[string]string{"AGENTS.md": "100644:deadbeef"}
	overlapPrep.HeldBlobs = map[string]string{}
	if touched, err := r.VerifyHeldMerge(ctx, headClean, overlapPrep, func(p string) bool { return p == "AGENTS.md" }); err != nil || len(touched) != 0 {
		t.Fatalf("VerifyHeldMerge(protected precedence) = %v, %v; want empty", touched, err)
	}
	if _, err := r.VerifyHeldMerge(ctx, "not-a-valid-rev", MergePrep{}, isHeld); err == nil {
		t.Fatal("VerifyHeldMerge(invalid rev) = nil; want error")
	}
	aside, err := r.collectHeldBlobs(ctx, r, headClean, baseClean, []unmergedEntry{{path: "AGENTS.md~HEAD", stage2: "100644:abc"}}, map[string]string{}, map[string]string{"AGENTS.md": "100644:abc"}, map[string]string{}, isHeld)
	if err != nil || aside["AGENTS.md"] != "conflict" {
		t.Fatalf("collectHeldBlobs(moved aside) = %v, %v; want AGENTS.md=conflict", aside, err)
	}
	if _, err := r.collectHeldBlobs(ctx, r, "not-a-valid-rev", baseClean, nil, nil, nil, nil, isHeld); err == nil {
		t.Fatal("collectHeldBlobs(invalid rev) = nil; want error")
	}

	// Cross-parent symlink combination (dir/link1 -> sub/../../README.md + dir/sub -> ..)
	// and conflicted symlink stage are caught in PrepareMerge before copying WorkTree.
	mustGit(t, origin.WorkTree, "checkout", "-q", "-b", "agy/T-cross-esc", baseClean)
	if err := os.MkdirAll(filepath.Join(origin.WorkTree, "dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("sub/../../README.md", filepath.Join(origin.WorkTree, "dir", "link1")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("sub/../../README.md", filepath.Join(origin.WorkTree, "dir", "conf-link")); err != nil {
		t.Fatal(err)
	}
	mustGit(t, origin.WorkTree, "add", "-A")
	mustGit(t, origin.WorkTree, "commit", "-q", "-m", "parent1 dangling sub")
	crossHead := head(t, origin)

	mustGit(t, origin.WorkTree, "checkout", "-q", "main")
	if err := os.MkdirAll(filepath.Join(origin.WorkTree, "dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("..", filepath.Join(origin.WorkTree, "dir", "sub")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../README.md", filepath.Join(origin.WorkTree, "dir", "conf-link")); err != nil {
		t.Fatal(err)
	}
	mustGit(t, origin.WorkTree, "add", "-A")
	mustGit(t, origin.WorkTree, "commit", "-q", "-m", "parent2 root link")
	crossBase := head(t, origin)

	rCross := runRepo(t)
	if err := Clone(ctx, url, "agy/T-cross-esc", rCross); err != nil {
		t.Fatal(err)
	}
	crossPrep, err := rCross.PrepareMerge(ctx, url, "agy/T-cross-esc", "main", crossHead, crossBase, t.TempDir(), isProtected)
	if err != nil || !slices.Equal(crossPrep.EscapingSymlinks, []string{"dir/conf-link", "dir/link1"}) {
		t.Fatalf("PrepareMerge(cross-parent symlink escape) = %+v, %v; want EscapingSymlinks=[dir/conf-link dir/link1]", crossPrep, err)
	}
}
