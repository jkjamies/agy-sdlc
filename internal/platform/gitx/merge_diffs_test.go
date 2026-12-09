package gitx

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

func TestWriteMergeDiffsIsolatesLargeFilesCapsChunkSizeAndWritesIndex(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, mergeBase := newRepo(t)
	mustGit(t, r.WorkTree, "checkout", "-q", "-b", "agy/T-3")
	headSHA := commit(t, r, "small-b.go", "package b\n")

	mustGit(t, r.WorkTree, "checkout", "-q", "main")
	writeFile(t, filepath.Join(r.WorkTree, "a1.go"), "package a1\nfunc One() {}\n")
	// Build a > 90 KiB generated file so it is isolated (>32 KiB) and split into <= 40 KiB parts.
	var big strings.Builder
	for i := range 2200 {
		fmt.Fprintf(&big, "const line%04d = %q\n", i, strings.Repeat("x", 36))
	}
	writeFile(t, filepath.Join(r.WorkTree, "generated.bundle.js"), big.String())
	baseSHA := commit(t, r, "z2.go", "package z2\nfunc Two() {}\n")

	diffDir := t.TempDir()
	prep, err := r.PrepareMerge(ctx, "", "agy/T-3", "main", headSHA, baseSHA, diffDir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if prep.MergeBase != mergeBase {
		t.Fatalf("MergeBase = %s, want %s", prep.MergeBase, mergeBase)
	}
	if len(prep.ChangeAChunks) < 4 || prep.IndexFile != "index.txt" {
		t.Fatalf("ChangeAChunks = %+v, IndexFile = %q; want isolated multi-part chunks and index.txt", prep.ChangeAChunks, prep.IndexFile)
	}
	for _, ch := range append(slices.Clone(prep.ChangeBChunks), prep.ChangeAChunks...) {
		data, err := os.ReadFile(filepath.Join(diffDir, ch.Name))
		if err != nil {
			t.Fatal(err)
		}
		if len(data) != ch.Bytes || len(data) > maxDiffChunkBytes {
			t.Fatalf("chunk %s size = %d (meta %d), exceeds %d", ch.Name, len(data), ch.Bytes, maxDiffChunkBytes)
		}
		if slices.Contains(ch.Files, "generated.bundle.js") && len(ch.Files) != 1 {
			t.Fatalf("large file was not isolated in %+v", ch)
		}
	}
	idx, err := os.ReadFile(filepath.Join(diffDir, prep.IndexFile))
	if err != nil || !strings.Contains(string(idx), "generated.bundle.js") || !strings.Contains(string(idx), "a1.go") {
		t.Fatalf("index.txt = %q, %v", idx, err)
	}
}

func TestMergeDiffSecretWithholdingDeletedIgnoredSyncPathsAndSpecialProtectedFiles(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	origin, _ := newRepo(t)
	writeFile(t, filepath.Join(origin.WorkTree, ".gitignore"), "dist/\n")
	writeFile(t, filepath.Join(origin.WorkTree, "dist", "obsolete.js"), "tracked-before-pr\n")
	writeFile(t, filepath.Join(origin.WorkTree, ".github", "keep.yml"), "on: push\n")
	writeFile(t, filepath.Join(origin.WorkTree, "sub", "CODEOWNERS"), "@org/team\n")
	mustGit(t, origin.WorkTree, "add", "-A")
	mustGit(t, origin.WorkTree, "add", "-f", "dist/obsolete.js")
	mustGit(t, origin.WorkTree, "commit", "-q", "-m", "initial with ignored tracked file and CODEOWNERS")

	// PR branch deletes dist/obsolete.js while BaseSHA leaves it untouched.
	mustGit(t, origin.WorkTree, "checkout", "-q", "-b", "agy/T-sec")
	mustGit(t, origin.WorkTree, "rm", "-q", "dist/obsolete.js")
	writeFile(t, filepath.Join(origin.WorkTree, "feature.ts"), "export const ok = true;\n")
	mustGit(t, origin.WorkTree, "add", "-A")
	mustGit(t, origin.WorkTree, "commit", "-q", "-m", "pr removes obsolete artifact")
	headSHA := head(t, origin)

	// Base branch deletes sub/CODEOWNERS and introduces multi-chunk diffs, including a credential-like fixture alongside a clean file.
	mustGit(t, origin.WorkTree, "checkout", "-q", "main")
	mustGit(t, origin.WorkTree, "rm", "-q", "sub/CODEOWNERS")
	plantedTok := "ghp_" + strings.Repeat("a1B2", 9)
	writeFile(t, filepath.Join(origin.WorkTree, "aaa_clean.ts"), "export const cleanNeighbor = true;\n")
	writeFile(t, filepath.Join(origin.WorkTree, "auth_fixture.ts"), "export const sample = '"+plantedTok+"';\n")
	var pad strings.Builder
	for i := range 900 {
		fmt.Fprintf(&pad, "export const c%03d = %d;\n", i, i)
	}
	writeFile(t, filepath.Join(origin.WorkTree, "constants.ts"), pad.String())
	mustGit(t, origin.WorkTree, "add", "-A")
	mustGit(t, origin.WorkTree, "commit", "-q", "-m", "main updates")
	baseSHA := head(t, origin)

	shortTmp, err := os.MkdirTemp("/tmp", "agy-m-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(shortTmp) })

	url := "file://" + origin.WorkTree
	r := Repo{GitDir: filepath.Join(shortTmp, "git"), WorkTree: filepath.Join(shortTmp, "w")}
	if err := Clone(ctx, url, "agy/T-sec", r); err != nil {
		t.Fatal(err)
	}
	diffDir := t.TempDir()
	isProtected := func(p string) bool { return strings.HasPrefix(p, ".github/") || strings.HasSuffix(p, "CODEOWNERS") }
	prep, err := r.PrepareMerge(ctx, url, "agy/T-sec", "main", headSHA, baseSHA, diffDir, isProtected)
	if err != nil {
		t.Fatalf("PrepareMerge() = %v", err)
	}
	if len(prep.ChangeAChunks) < 2 || prep.IndexFile != "index.txt" {
		t.Fatalf("ChangeAChunks = %+v, IndexFile = %q; want multi-chunk diff and index.txt", prep.ChangeAChunks, prep.IndexFile)
	}

	// 1. File diff holding plantedTok is withheld by rule name while clean neighbor diffs stay readable; secret never reaches diffDir or index.txt.
	var sawWithheld, sawCleanNeighbor bool
	for _, ch := range prep.ChangeAChunks {
		raw, err := os.ReadFile(filepath.Join(diffDir, ch.Name))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), plantedTok) {
			t.Fatalf("chunk %s leaked secret bytes", ch.Name)
		}
		if strings.Contains(string(raw), "withheld: matched credential rule (GitHub token)") {
			sawWithheld = true
		}
		if strings.Contains(string(raw), "+export const cleanNeighbor = true;") {
			sawCleanNeighbor = true
		}
	}
	if !sawWithheld || !sawCleanNeighbor {
		t.Fatalf("sawWithheld=%v sawCleanNeighbor=%v in ChangeAChunks: %+v", sawWithheld, sawCleanNeighbor, prep.ChangeAChunks)
	}
	idxRaw, err := os.ReadFile(filepath.Join(diffDir, prep.IndexFile))
	if err != nil || strings.Contains(string(idxRaw), plantedTok) {
		t.Fatalf("index.txt read err=%v or leaked secret: %q", err, idxRaw)
	}

	// 2. Recreating PR-deleted dist/obsolete.js on disk (as a post-merge Setup step might) must NOT force-stage it.
	writeFile(t, filepath.Join(r.WorkTree, "dist", "obsolete.js"), "rebuilt-locally\n")
	changed, err := r.Changed(ctx, headSHA)
	if err != nil || slices.Contains(changed, "dist/obsolete.js") {
		t.Fatalf("Changed() = %v, %v; PR-deleted ignored file must stay unstaged", changed, err)
	}
	_, files, treeAfterSetup, err := r.PatchWithTree(ctx, headSHA)
	if err != nil || slices.Contains(files, "dist/obsolete.js") || treeAfterSetup != prep.CleanTreeSHA {
		t.Fatalf("PatchWithTree() files=%v tree=%q err=%v; want CleanTreeSHA %q without dist/obsolete.js", files, treeAfterSetup, err, prep.CleanTreeSHA)
	}

	// 3. Manifest read errors (e.g. EISDIR) on agy-sync-paths are returned rather than swallowed as len(raw)==0.
	syncFile := filepath.Join(r.GitDir, syncPathsFile)
	if err := os.Remove(syncFile); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(syncFile, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Changed(ctx, headSHA); err == nil {
		t.Fatal("Changed() with directory at agy-sync-paths succeeded, want read error")
	}
	if err := os.RemoveAll(syncFile); err != nil {
		t.Fatal(err)
	}

	// 4. Non-regular files (Unix sockets) at an existing or merge-deleted protected path are flagged without hashing.
	if err := os.Remove(filepath.Join(r.WorkTree, ".github", "keep.yml")); err != nil {
		t.Fatal(err)
	}
	lnKeep, err := net.Listen("unix", filepath.Join(r.WorkTree, ".github", "keep.yml"))
	if err != nil {
		t.Fatal(err)
	}
	defer lnKeep.Close()
	if err := os.MkdirAll(filepath.Join(r.WorkTree, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	lnDel, err := net.Listen("unix", filepath.Join(r.WorkTree, "sub", "CODEOWNERS"))
	if err != nil {
		t.Fatal(err)
	}
	defer lnDel.Close()
	touched, err := r.VerifyProtectedMerge(ctx, headSHA, prep, isProtected)
	if err != nil || !slices.Equal(touched, []string{".github/keep.yml", "sub/CODEOWNERS"}) {
		t.Fatalf("VerifyProtectedMerge(unix sockets) = %v, %v; want [.github/keep.yml sub/CODEOWNERS]", touched, err)
	}

	// 5. ConflictMarkers opens anchored to WorkTree nonblockingly and verifies SameFile/IsRegular against FIFO swaps.
	swapPath := filepath.Join(r.WorkTree, "swap.txt")
	writeFile(t, swapPath, "<<<<<<< ours\nours\n=======\ntheirs\n>>>>>>> theirs\n")
	root, err := os.OpenRoot(filepath.Clean(r.WorkTree))
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	origInfo, err := root.Lstat("swap.txt")
	if err != nil {
		t.Fatal(err)
	}
	// Hold an open descriptor on the original file so its inode cannot be
	// recycled by the kernel before the SameFile swap assertion below.
	origHold, err := os.Open(swapPath)
	if err != nil {
		t.Fatal(err)
	}
	defer origHold.Close()
	if err := os.Remove(swapPath); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(swapPath, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, ok, retry, err := openAndReadRegular(root, "swap.txt", origInfo); err != nil || ok || retry {
		t.Fatalf("openAndReadRegular(FIFO swap) = ok:%v retry:%v err:%v; want false, false, nil", ok, retry, err)
	}
	if markers, err := r.ConflictMarkers(ctx, headSHA, baseSHA, []string{"swap.txt"}); err != nil || len(markers) != 0 {
		t.Fatalf("ConflictMarkers(readerless FIFO) = %v, %v; want none without blocking", markers, err)
	}
	if err := os.Remove(swapPath); err != nil {
		t.Fatal(err)
	}
	writeFile(t, swapPath, "<<<<<<< ours\nnew\n=======\ntheirs\n>>>>>>> theirs\n")
	if _, _, ok, retry, err := openAndReadRegular(root, "swap.txt", origInfo); err != nil || ok || !retry {
		t.Fatalf("openAndReadRegular(inode swap) = ok:%v retry:%v err:%v; want retry=true", ok, retry, err)
	}
}

func TestDiffChunkingMinifiedLinesHeaderBoundsAndIndexTruncation(t *testing.T) {
	t.Parallel()
	if got := parseFileDiffs([]byte("   \n\t\n")); got != nil {
		t.Fatalf("parseFileDiffs(whitespace) = %+v, want nil", got)
	}
	if got := pathFromPlusMinus("/dev/null"); got != "" {
		t.Fatalf("pathFromPlusMinus(/dev/null) = %q, want empty", got)
	}
	if got := pathFromPlusMinus(`"b/dir/space file.go"`); got != "dir/space file.go" {
		t.Fatalf("pathFromPlusMinus(quoted b/) = %q", got)
	}
	if got := pathFromPlusMinus(`"a/deleted file.go"`); got != "deleted file.go" {
		t.Fatalf("pathFromPlusMinus(quoted a/) = %q", got)
	}
	if got := pathFromPlusMinus("plain.go"); got != "plain.go" {
		t.Fatalf("pathFromPlusMinus(plain) = %q", got)
	}
	if got := pathFromDiffGit(`diff --git "a/space file.go" "b/space file.go"`); got != "space file.go" {
		t.Fatalf("pathFromDiffGit(quoted) = %q", got)
	}
	if got := pathFromDiffGit("diff --git src/alt.go dst/alt.go"); got != "dst/alt.go" {
		t.Fatalf("pathFromDiffGit(custom prefix) = %q", got)
	}
	if got := pathFromDiffGit("diff --git unusual"); got != "unusual" {
		t.Fatalf("pathFromDiffGit(single token) = %q", got)
	}

	fdDel := buildFileDiff([]byte("diff --git \"a/removed file.go\" \"b/removed file.go\"\ndeleted file mode 100644\n--- \"a/removed file.go\"\n+++ /dev/null\n@@ -1 +0,0 @@\n-old\n"))
	if fdDel.path != "removed file.go" {
		t.Fatalf("buildFileDiff(deleted quoted) path = %q, want removed file.go", fdDel.path)
	}
	longWithNL := buildFileDiff([]byte("diff --git a/x.go b/x.go\n# " + strings.Repeat("h", 1200) + "\n@@ -1 +1 @@\n+x\n"))
	if string(longWithNL.header) != "diff --git a/x.go b/x.go\n" {
		t.Fatalf("buildFileDiff(long header with NL) = %q", longWithNL.header)
	}
	longNoNL := buildFileDiff([]byte("diff --git a/" + strings.Repeat("z", 1200)))
	if len(longNoNL.header) != 1024 {
		t.Fatalf("buildFileDiff(long header without NL) len = %d, want 1024", len(longNoNL.header))
	}

	isoRaw := []byte("diff --git a/med.ts b/med.ts\n--- a/med.ts\n+++ b/med.ts\n@@ -1 +1 @@\n+" + strings.Repeat("m", 34*1024) + "\n")
	partsIso := splitSingleFileDiff(buildFileDiff(isoRaw))
	if len(partsIso) != 1 {
		t.Fatalf("splitSingleFileDiff(34KiB single chunk) parts = %d, want 1", len(partsIso))
	}

	var noHdrBuf strings.Builder
	for i := range 750 {
		fmt.Fprintf(&noHdrBuf, "+line %d\n", i)
	}
	partsNoHdr := splitSingleFileDiff(fileDiff{path: "gen.ts", raw: []byte(noHdrBuf.String())})
	if len(partsNoHdr) < 2 || !strings.HasPrefix(string(partsNoHdr[0]), "diff --git a/gen.ts b/gen.ts\n") || !strings.Contains(string(partsNoHdr[1]), "# (continued gen.ts part 2)") {
		t.Fatalf("splitSingleFileDiff(empty header >700 lines) parts = %d", len(partsNoHdr))
	}

	minRaw := []byte("diff --git a/min.js b/min.js\n--- a/min.js\n+++ b/min.js\n@@ -1 +1,2 @@\n+keep\n+" + strings.Repeat("x", 90*1024))
	partsMin := splitSingleFileDiff(buildFileDiff(minRaw))
	if len(partsMin) < 3 {
		t.Fatalf("splitSingleFileDiff(90KiB minified line) parts = %d, want >= 3", len(partsMin))
	}
	for i, part := range partsMin {
		if len(part) > maxDiffChunkBytes {
			t.Fatalf("part %d len = %d > maxDiffChunkBytes %d", i, len(part), maxDiffChunkBytes)
		}
	}

	diffDir := t.TempDir()
	tokPath := "cfg/ghp_" + strings.Repeat("x9Y8", 9) + ".txt"
	file1 := fmt.Sprintf("diff --git a/%s b/%s\n--- a/%s\n+++ b/%s\n@@ -1 +1 @@\n+clean\n", tokPath, tokPath, tokPath, tokPath)
	file2 := "diff --git a/second.txt b/second.txt\n--- a/second.txt\n+++ b/second.txt\n@@ -1 +1 @@\n+" + strings.Repeat("b", 22*1024) + "\n"
	file3 := "diff --git a/third.txt b/third.txt\n--- a/third.txt\n+++ b/third.txt\n@@ -1 +1 @@\n+" + strings.Repeat("c", 22*1024) + "\n"
	chunks, idxText, err := writeChunkedDiff(diffDir, "change-a", "111", "222", []byte(file1+file2+file3), 0o600)
	if err != nil || len(chunks) != 2 {
		t.Fatalf("writeChunkedDiff(withheld + two 22KiB files) chunks=%d err=%v; want 2 chunks", len(chunks), err)
	}
	if len(chunks[0].Files) != 2 || !strings.HasPrefix(chunks[0].Files[0], "[path withheld:") || !slices.Equal(chunks[1].Files, []string{"third.txt"}) || strings.Contains(idxText, "ghp_") {
		t.Fatalf("secret-shaped path or chunk split mismatch: chunks=%+v idx=%q", chunks, idxText)
	}

	var hunkBuf strings.Builder
	fmt.Fprintf(&hunkBuf, "@@ -1,1 +1,1 @@ %s\n+x\n", strings.Repeat("context_", 20))
	for i := range 21 {
		fmt.Fprintf(&hunkBuf, "@@ -%d,1 +%d,1 @@ short\n+y\n", i+2, i+2)
	}
	var idxBuf strings.Builder
	writeChunkIndex(&idxBuf, "change-a-001.diff", hunkBuf.Len(), []string{"many.go"}, []byte(hunkBuf.String()))
	gotIdx := idxBuf.String()
	if !strings.Contains(gotIdx, "...") || !strings.Contains(gotIdx, "... (more hunks)") {
		t.Fatalf("writeChunkIndex(22 hunks + long header) = %q", gotIdx)
	}

	if countLines(nil) != 0 || countLines([]byte("no-nl")) != 1 {
		t.Fatalf("countLines edge cases = %d, %d; want 0, 1", countLines(nil), countLines([]byte("no-nl")))
	}
	if shortSHA("abc") != "abc" || shortSHA("0123456789abcdef") != "0123456789ab" {
		t.Fatalf("shortSHA edge cases = %q, %q", shortSHA("abc"), shortSHA("0123456789abcdef"))
	}
}

func TestWriteMergeDiffsAndPrepareMergeErrorPaths(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, mergeBase := newRepo(t)

	mustGit(t, r.WorkTree, "checkout", "-q", "-b", "agy/empty", mergeBase)
	mustGit(t, r.WorkTree, "commit", "-q", "--allow-empty", "-m", "empty")
	emptyHeadSHA := head(t, r)

	mustGit(t, r.WorkTree, "checkout", "-q", "-b", "agy/mod-only", mergeBase)
	modOnlyBaseSHA := commit(t, r, ".github/ci.yml", "on: workflow_dispatch\n")

	mustGit(t, r.WorkTree, "checkout", "-q", "-b", "agy/head", mergeBase)
	headSHA := commit(t, r, "feature.go", "package feature\n")

	mustGit(t, r.WorkTree, "checkout", "-q", "main")
	isoBody := strings.Repeat("i", 35*1024) + "\n"
	part1Body := strings.Repeat("p", 22*1024) + "\n"
	part2Body := strings.Repeat("q", 22*1024) + "\n"
	writeFile(t, filepath.Join(r.WorkTree, "aaa_isolated.txt"), isoBody)
	writeFile(t, filepath.Join(r.WorkTree, "part1.txt"), part1Body)
	baseSHA := commit(t, r, "part2.txt", part2Body)

	mustGit(t, r.WorkTree, "checkout", "-q", "agy/head")

	blockerFile := filepath.Join(t.TempDir(), "not-a-dir")
	writeFile(t, blockerFile, "x\n")
	if _, err := r.PrepareMerge(ctx, "", "agy/head", "main", headSHA, baseSHA, filepath.Join(blockerFile, "diffs"), nil); err == nil {
		t.Fatal("PrepareMerge(diffDir under regular file) succeeded, want error")
	}
	if _, _, _, err := r.writeMergeDiffs(ctx, mergeBase, "invalid-head", baseSHA, t.TempDir()); err == nil {
		t.Fatal("writeMergeDiffs(invalid headSHA) succeeded, want error")
	}
	if _, _, _, err := r.writeMergeDiffs(ctx, mergeBase, headSHA, "invalid-base", t.TempDir()); err == nil {
		t.Fatal("writeMergeDiffs(invalid baseSHA) succeeded, want error")
	}

	emptyDiffDir := t.TempDir()
	if err := os.Mkdir(filepath.Join(emptyDiffDir, "change-b-001.diff"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := r.writeMergeDiffs(ctx, mergeBase, emptyHeadSHA, baseSHA, emptyDiffDir); err == nil {
		t.Fatal("writeMergeDiffs(blocked empty diff chunk) succeeded, want error")
	}

	for _, blockedName := range []string{"change-a-001.diff", "change-a-002.diff", "change-a-003.diff", "index.txt"} {
		diffDir := t.TempDir()
		if err := os.Mkdir(filepath.Join(diffDir, blockedName), 0o700); err != nil {
			t.Fatal(err)
		}
		if _, _, _, err := r.writeMergeDiffs(ctx, mergeBase, headSHA, baseSHA, diffDir); err == nil {
			t.Fatalf("writeMergeDiffs(blocked %s) succeeded, want error", blockedName)
		}
	}

	missingWT := Repo{GitDir: r.GitDir, WorkTree: filepath.Join(t.TempDir(), "missing-wt")}
	if _, err := missingWT.PrepareMerge(ctx, "", "agy/head", "main", headSHA, baseSHA, "", nil); err == nil {
		t.Fatal("PrepareMerge(missing WorkTree) succeeded, want error")
	}

	syncDir := filepath.Join(r.GitDir, syncPathsFile)
	if err := os.RemoveAll(syncDir); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(syncDir, "keep"), "x\n")
	if _, err := r.PrepareMerge(ctx, "", "agy/head", "agy/mod-only", headSHA, modOnlyBaseSHA, "", nil); err == nil {
		t.Fatal("PrepareMerge(non-empty dir at agy-sync-paths on zero added paths) succeeded, want error")
	}
	if _, err := r.PrepareMerge(ctx, "", "agy/head", "main", headSHA, baseSHA, "", nil); err == nil {
		t.Fatal("PrepareMerge(dir at agy-sync-paths on added paths) succeeded, want error")
	}
	if err := os.RemoveAll(syncDir); err != nil {
		t.Fatal(err)
	}
}

func TestWriteReviewDiffRenamesCopiesPermissionsScrubbingAndRegeneration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, _ := newRepo(t)

	origBody := strings.Join([]string{
		"package demo",
		"",
		"func Alpha(x int) int {",
		"\tif x < 0 {",
		"\t\treturn -x",
		"\t}",
		"\treturn x * 2",
		"}",
		"",
	}, "\n")
	splitBody := strings.Join([]string{
		"package demo",
		"",
		"func Beta(a, b int) int {",
		"\tsum := a + b",
		"\tfor i := range 5 {",
		"\t\tsum += i",
		"\t}",
		"\treturn sum",
		"}",
		"",
	}, "\n")
	writeFile(t, filepath.Join(r.WorkTree, "orig.go"), origBody)
	writeFile(t, filepath.Join(r.WorkTree, "split_src.go"), splitBody)
	baseSHA := commit(t, r, "keep.go", "package demo\n")

	// 100% pure rename (orig.go -> renamed.go), modified source + copy (split_src.go -> split_copy.go),
	// untracked new file, credential-bearing file, and large file forcing multi-chunk + review-index.txt.
	if err := os.Remove(filepath.Join(r.WorkTree, "orig.go")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(r.WorkTree, "renamed.go"), origBody)
	writeFile(t, filepath.Join(r.WorkTree, "split_src.go"), splitBody+"\n// modified\n")
	writeFile(t, filepath.Join(r.WorkTree, "split_copy.go"), splitBody)
	writeFile(t, filepath.Join(r.WorkTree, "brand_new.go"), "package demo\nfunc Fresh() {}\n")
	synTok := strings.Join([]string{"gh", "p_"}, "") + strings.Repeat("c3D4", 9)
	writeFile(t, filepath.Join(r.WorkTree, "secret_fixture.go"), "package demo\nconst tok = \""+synTok+"\"\n")
	var big strings.Builder
	for i := range 1200 {
		fmt.Fprintf(&big, "line-%04d: %s\n", i, strings.Repeat("z", 36))
	}
	writeFile(t, filepath.Join(r.WorkTree, "large.txt"), big.String())

	_, _, treeSHA, err := r.PatchWithTree(ctx, baseSHA)
	if err != nil {
		t.Fatalf("PatchWithTree() = %v", err)
	}

	diffDir := filepath.Join(t.TempDir(), "diffs")
	if err := os.MkdirAll(diffDir, 0o700); err != nil {
		t.Fatal(err)
	}
	keepMerge := filepath.Join(diffDir, "change-a-001.diff")
	staleReview := filepath.Join(diffDir, "review-999.diff")
	if err := os.WriteFile(keepMerge, []byte("merge diff\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(staleReview, []byte("stale\n"), 0o400); err != nil {
		t.Fatal(err)
	}

	rd, err := r.WriteReviewDiff(ctx, baseSHA, treeSHA, diffDir)
	if err != nil {
		t.Fatalf("WriteReviewDiff() = %v", err)
	}
	if rd.Dir != diffDir || rd.BaseSHA != baseSHA || rd.TreeSHA != treeSHA || len(rd.Chunks) < 2 || rd.IndexFile != "review-index.txt" {
		t.Fatalf("WriteReviewDiff() = %+v; want multi-chunk diff with review-index.txt", rd)
	}
	if _, err := os.Stat(staleReview); !os.IsNotExist(err) {
		t.Fatalf("stale review-999.diff was not removed: %v", err)
	}
	if _, err := os.Stat(keepMerge); err != nil {
		t.Fatalf("change-a-001.diff should be preserved: %v", err)
	}

	var allChunks strings.Builder
	var allFiles []string
	for _, ch := range rd.Chunks {
		p := filepath.Join(diffDir, ch.Name)
		info, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o400 {
			t.Fatalf("%s mode = %04o, want 0400", ch.Name, info.Mode().Perm())
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), synTok) {
			t.Fatalf("%s leaked synthetic token", ch.Name)
		}
		allChunks.Write(raw)
		allFiles = append(allFiles, ch.Files...)
	}
	for _, wantFile := range []string{"renamed.go", "split_copy.go", "brand_new.go", "large.txt"} {
		if !slices.Contains(allFiles, wantFile) {
			t.Fatalf("staged chunks missing %q in files %v", wantFile, allFiles)
		}
	}
	combined := allChunks.String()
	for _, want := range []string{
		"rename from orig.go",
		"rename to renamed.go",
		"copy from split_src.go",
		"copy to split_copy.go",
		"withheld: matched credential rule (GitHub token)",
	} {
		if !strings.Contains(combined, want) {
			t.Fatalf("staged review diff missing %q", want)
		}
	}

	idxPath := filepath.Join(diffDir, rd.IndexFile)
	idxInfo, err := os.Stat(idxPath)
	if err != nil {
		t.Fatal(err)
	}
	if idxInfo.Mode().Perm() != 0o400 {
		t.Fatalf("review-index.txt mode = %04o, want 0400", idxInfo.Mode().Perm())
	}
	idxBytes, err := os.ReadFile(idxPath)
	if err != nil {
		t.Fatal(err)
	}
	idxStr := string(idxBytes)
	if strings.Contains(idxStr, synTok) || !strings.Contains(idxStr, "rename from orig.go -> renamed.go") || !strings.Contains(idxStr, "copy from split_src.go -> split_copy.go") {
		t.Fatalf("review-index.txt mismatch:\n%s", idxStr)
	}

	// Regenerating over existing 0400 review-* files succeeds without EACCES.
	if _, err := r.WriteReviewDiff(ctx, baseSHA, treeSHA, diffDir); err != nil {
		t.Fatalf("second WriteReviewDiff() over 0400 files = %v", err)
	}
	// Removing the 0700 diffDir containing 0400 files succeeds cleanly.
	if err := os.RemoveAll(diffDir); err != nil {
		t.Fatalf("os.RemoveAll(diffDir with 0400 files) = %v", err)
	}

	// Pure quoted rename/copy parsing, chunk manifest formatting, and index capping.
	fdRen := buildFileDiff([]byte("diff --git \"a/old dir/a.go\" \"b/new dir/b.go\"\nsimilarity index 100%\nrename from \"old dir/a.go\"\nrename to \"new dir/b.go\"\n"))
	if fdRen.path != "new dir/b.go" {
		t.Fatalf("buildFileDiff(pure quoted rename) path = %q, want new dir/b.go", fdRen.path)
	}
	fdCopy := buildFileDiff([]byte("diff --git \"a/src.go\" \"b/dst copy.go\"\nsimilarity index 100%\ncopy from \"src.go\"\ncopy to \"dst copy.go\"\n"))
	if fdCopy.path != "dst copy.go" {
		t.Fatalf("buildFileDiff(pure quoted copy) path = %q, want dst copy.go", fdCopy.path)
	}
	// Pure unquoted rename/copy with leading and trailing spaces preserves exact path across chunk metadata, index, and manifest.
	spaceDiff := strings.Join([]string{
		"diff --git a/old.go b/ new.go",
		"similarity index 100%",
		"rename from old.go",
		"rename to  new.go",
		"diff --git a/ src.go b/trailing.go ",
		"similarity index 100%",
		"copy from  src.go",
		"copy to trailing.go ",
		"",
	}, "\n")
	spaceDir := t.TempDir()
	spaceChunks, spaceIdx, err := writeChunkedDiff(spaceDir, "review", baseSHA, treeSHA, []byte(spaceDiff), 0o400)
	if err != nil {
		t.Fatalf("writeChunkedDiff(space rename/copy) = %v", err)
	}
	if len(spaceChunks) != 1 || !slices.Equal(spaceChunks[0].Files, []string{" new.go", "trailing.go "}) {
		t.Fatalf("space rename/copy chunks = %+v; want [\" new.go\", \"trailing.go \"]", spaceChunks)
	}
	if !strings.Contains(spaceIdx, "rename from old.go ->  new.go\n") || !strings.Contains(spaceIdx, "copy from  src.go -> trailing.go \n") {
		t.Fatalf("space rename/copy index mismatch:\n%s", spaceIdx)
	}
	var mSpace strings.Builder
	WriteChunkManifest(&mSpace, spaceDir, spaceChunks)
	if !strings.Contains(mSpace.String(), ":  new.go, trailing.go \n") {
		t.Fatalf("space rename/copy manifest = %q", mSpace.String())
	}

	var manyOrig strings.Builder
	for i := range 22 {
		fmt.Fprintf(&manyOrig, "rename from old/%02d_%s.go\nrename to new/%02d_😀%s.go\n", i, strings.Repeat("a", 45), i, strings.Repeat("b", 45))
	}
	var origIdx strings.Builder
	writeChunkIndex(&origIdx, "review-001.diff", manyOrig.Len(), []string{"new.go"}, []byte(manyOrig.String()))
	if !strings.Contains(origIdx.String(), "... (more renames/copies)") || !strings.Contains(origIdx.String(), "...") {
		t.Fatalf("writeChunkIndex(>20 renames + long UTF-8) = %q", origIdx.String())
	}

	var mEmpty strings.Builder
	WriteChunkManifest(&mEmpty, "/tmp/diffs", nil)
	if mEmpty.String() != "- (none)\n" {
		t.Fatalf("WriteChunkManifest(nil) = %q", mEmpty.String())
	}
	var mFull strings.Builder
	WriteChunkManifest(&mFull, "/tmp/diffs", []DiffChunk{
		{Name: "review-001.diff", Bytes: 12},
		{Name: "review-002.diff", Bytes: 99, Files: []string{"a\nb.go", "f2", "f3", "f4", "f5", "f6", "f7", "f8", "f9"}},
	})
	if !strings.Contains(mFull.String(), "(no diff)") || !strings.Contains(mFull.String(), `a\nb.go`) || !strings.Contains(mFull.String(), ", ... (+1 more)") {
		t.Fatalf("WriteChunkManifest(full) = %q", mFull.String())
	}

	// Error paths: missing args, invalid SHA, blocked MkdirAll, blocked chunk/index file.
	if _, err := r.WriteReviewDiff(ctx, "", treeSHA, t.TempDir()); err == nil {
		t.Fatal("WriteReviewDiff(empty baseSHA) succeeded, want error")
	}
	if _, err := r.WriteReviewDiff(ctx, baseSHA, "not-a-sha", t.TempDir()); err == nil {
		t.Fatal("WriteReviewDiff(invalid treeSHA) succeeded, want error")
	}
	blocker := filepath.Join(t.TempDir(), "file")
	writeFile(t, blocker, "x\n")
	if _, err := r.WriteReviewDiff(ctx, baseSHA, treeSHA, filepath.Join(blocker, "sub")); err == nil {
		t.Fatal("WriteReviewDiff(diffDir under file) succeeded, want error")
	}
	for _, blockedName := range []string{"review-001.diff", "review-index.txt"} {
		bDir := t.TempDir()
		if err := os.Mkdir(filepath.Join(bDir, blockedName), 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := r.WriteReviewDiff(ctx, baseSHA, treeSHA, bDir); err == nil {
			t.Fatalf("WriteReviewDiff(blocked %s) succeeded, want error", blockedName)
		}
	}
}
