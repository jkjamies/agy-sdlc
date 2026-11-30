package gitx

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

func TestPrepareMergeConflictsProtectedPreCheckAndMarkerDetection(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	origin, _ := newRepo(t)
	commit(t, origin, "app.go", "package app\n\nconst Name = \"base\"\n")

	// Branch edits app.go; main edits app.go on the same line -> non-protected conflict.
	mustGit(t, origin.WorkTree, "checkout", "-q", "-b", "agy/T-2")
	headSHA := commit(t, origin, "app.go", "package app\n\nconst Name = \"branch\"\n")
	mustGit(t, origin.WorkTree, "checkout", "-q", "main")
	baseSHA := commit(t, origin, "app.go", "package app\n\nconst Name = \"main\"\n")

	url := "file://" + origin.WorkTree
	r := runRepo(t)
	if err := Clone(ctx, url, "agy/T-2", r); err != nil {
		t.Fatal(err)
	}
	isProtected := func(p string) bool { return strings.HasPrefix(p, ".github/") }
	prep, err := r.PrepareMerge(ctx, url, "agy/T-2", "main", headSHA, baseSHA, t.TempDir(), isProtected)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(prep.Conflicts, []string{"app.go"}) || prep.CleanTreeSHA != "" {
		t.Fatalf("prep = %+v; want conflict on app.go and empty CleanTreeSHA", prep)
	}
	if gotHead := head(t, r); gotHead != headSHA {
		t.Fatalf("HeadSHA() = %s, want %s", gotHead, headSHA)
	}
	rawApp, err := os.ReadFile(filepath.Join(r.WorkTree, "app.go"))
	if err != nil || !strings.Contains(string(rawApp), "<<<<<<<") || !strings.Contains(string(rawApp), ">>>>>>>") {
		t.Fatalf("conflict markers missing from app.go: %q, %v", rawApp, err)
	}

	// ConflictMarkers detects full markers, partial leftover markers, and ignores trailing spaces.
	hits, err := r.ConflictMarkers(ctx, headSHA, baseSHA, []string{"app.go"})
	if err != nil || !slices.Equal(hits, []string{"app.go"}) {
		t.Fatalf("ConflictMarkers(unresolved) = %v, %v", hits, err)
	}
	writeFile(t, filepath.Join(r.WorkTree, "app.go"), "package app\n\nconst Name = \"merged\"   \n>>>>>>> "+baseSHA+"\n")
	if hits, err := r.ConflictMarkers(ctx, headSHA, baseSHA, []string{"app.go"}); err != nil || !slices.Equal(hits, []string{"app.go"}) {
		t.Fatalf("ConflictMarkers(partial marker) = %v, %v", hits, err)
	}
	writeFile(t, filepath.Join(r.WorkTree, "app.go"), "package app\n\nconst Name = \"merged\"   \n")
	if hits, err := r.ConflictMarkers(ctx, headSHA, baseSHA, []string{"app.go"}); err != nil || len(hits) != 0 {
		t.Fatalf("ConflictMarkers(resolved with trailing space) = %v, %v; want none", hits, err)
	}

	// Now create a 3-way conflict on a protected path (.github/ci.yml): PrepareMerge
	// must report ProtectedConflicts without modifying the work tree!
	mustGit(t, origin.WorkTree, "checkout", "-q", "agy/T-2")
	protHead := commit(t, origin, ".github/ci.yml", "on: workflow_dispatch\n")
	mustGit(t, origin.WorkTree, "checkout", "-q", "main")
	protBase := commit(t, origin, ".github/ci.yml", "on: schedule\n")

	rProt := runRepo(t)
	if err := Clone(ctx, url, "agy/T-2", rProt); err != nil {
		t.Fatal(err)
	}
	protPrep, err := rProt.PrepareMerge(ctx, url, "agy/T-2", "main", protHead, protBase, t.TempDir(), isProtected)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(protPrep.ProtectedConflicts, []string{".github/ci.yml"}) {
		t.Fatalf("ProtectedConflicts = %v, want [.github/ci.yml]", protPrep.ProtectedConflicts)
	}
	// Work tree was left untouched at protHead (no conflict markers written).
	ciBytes, err := os.ReadFile(filepath.Join(rProt.WorkTree, ".github", "ci.yml"))
	if err != nil || string(ciBytes) != "on: workflow_dispatch\n" {
		t.Fatalf(".github/ci.yml = %q, %v; work tree should stay untouched on protected conflict", ciBytes, err)
	}
}

func TestBaseSyncProtectedDirTransitionsIgnoredUpstreamFilesAndMarkerWidths(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	origin, _ := newRepo(t)
	writeFile(t, filepath.Join(origin.WorkTree, ".gitignore"), "dist/\n")
	writeFile(t, filepath.Join(origin.WorkTree, ".gitattributes"), "*.short conflict-marker-size=5\n*.wide conflict-marker-size=11\n")
	writeFile(t, filepath.Join(origin.WorkTree, ".github", "policy"), "was-a-file\n")
	writeFile(t, filepath.Join(origin.WorkTree, ".github", "legacy", "old.yml"), "was-in-dir\n")
	writeFile(t, filepath.Join(origin.WorkTree, "a.short"), "root\n")
	writeFile(t, filepath.Join(origin.WorkTree, "b.wide"), "root\n")
	writeFile(t, filepath.Join(origin.WorkTree, "keep.short"), "<<<<< literal\n=====\n>>>>> literal\n")
	mustGit(t, origin.WorkTree, "add", "-A")
	mustGit(t, origin.WorkTree, "commit", "-q", "-m", "setup")

	mustGit(t, origin.WorkTree, "checkout", "-q", "-b", "agy/T-edge")
	writeFile(t, filepath.Join(origin.WorkTree, "pr-only.txt"), "feature\n")
	mustGit(t, origin.WorkTree, "add", "-A")
	mustGit(t, origin.WorkTree, "commit", "-q", "-m", "pr feature")
	cleanHeadSHA := head(t, origin)

	mustGit(t, origin.WorkTree, "checkout", "-q", "main")
	if err := os.Remove(filepath.Join(origin.WorkTree, ".github", "policy")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(origin.WorkTree, ".github", "policy", "rules.yml"), "now-in-dir\n")
	if err := os.RemoveAll(filepath.Join(origin.WorkTree, ".github", "legacy")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(origin.WorkTree, ".github", "legacy"), "now-a-file\n")
	writeFile(t, filepath.Join(origin.WorkTree, "dist", "manifest.json"), "{\"v\":1}\n")
	mustGit(t, origin.WorkTree, "add", "-A")
	mustGit(t, origin.WorkTree, "add", "-f", "dist/manifest.json")
	mustGit(t, origin.WorkTree, "commit", "-q", "-m", "upstream protected transitions and ignored tracked file")
	cleanBaseSHA := head(t, origin)

	url := "file://" + origin.WorkTree
	r := runRepo(t)
	if err := Clone(ctx, url, "agy/T-edge", r); err != nil {
		t.Fatal(err)
	}
	// Create an unrelated ignored artifact in dist/ that must NOT be staged.
	writeFile(t, filepath.Join(r.WorkTree, "dist", "local-cache.tmp"), "ephemeral\n")

	isProtected := func(p string) bool { return strings.HasPrefix(p, ".github/") }
	prep, err := r.PrepareMerge(ctx, url, "agy/T-edge", "main", cleanHeadSHA, cleanBaseSHA, t.TempDir(), isProtected)
	if err != nil {
		t.Fatalf("PrepareMerge(clean) = %v", err)
	}
	touched, err := r.VerifyProtectedMerge(ctx, cleanHeadSHA, prep, isProtected)
	if err != nil || len(touched) != 0 {
		t.Fatalf("VerifyProtectedMerge(dir<->file transitions) = %v, %v; want none", touched, err)
	}
	gotTree, err := r.TreeSHA(ctx)
	if err != nil || gotTree != prep.CleanTreeSHA {
		t.Fatalf("TreeSHA() = %q, %v; want CleanTreeSHA %q", gotTree, err, prep.CleanTreeSHA)
	}
	changed, err := r.Changed(ctx, cleanHeadSHA)
	if err != nil || !slices.Contains(changed, "dist/manifest.json") || slices.Contains(changed, "dist/local-cache.tmp") {
		t.Fatalf("Changed() = %v, %v; want dist/manifest.json included and dist/local-cache.tmp excluded", changed, err)
	}
	patch, files, patchTree, err := r.PatchWithTree(ctx, cleanHeadSHA)
	if err != nil || patchTree != prep.CleanTreeSHA || !slices.Contains(files, "dist/manifest.json") || slices.Contains(files, "dist/local-cache.tmp") || !strings.Contains(string(patch), "dist/manifest.json") {
		t.Fatalf("PatchWithTree() tree=%q files=%v, err=%v; want tree=%q and dist/manifest.json staged without dist/local-cache.tmp", patchTree, files, err, prep.CleanTreeSHA)
	}

	// Custom conflict-marker-size widths (5 and 11) in .gitattributes.
	mustGit(t, origin.WorkTree, "checkout", "-q", "agy/T-edge")
	writeFile(t, filepath.Join(origin.WorkTree, "a.short"), "ours-short\n")
	writeFile(t, filepath.Join(origin.WorkTree, "b.wide"), "ours-wide\n")
	mustGit(t, origin.WorkTree, "add", "-A")
	mustGit(t, origin.WorkTree, "commit", "-q", "-m", "pr conflict edits")
	confHeadSHA := head(t, origin)

	mustGit(t, origin.WorkTree, "checkout", "-q", "main")
	writeFile(t, filepath.Join(origin.WorkTree, "a.short"), "theirs-short\n")
	writeFile(t, filepath.Join(origin.WorkTree, "b.wide"), "theirs-wide\n")
	mustGit(t, origin.WorkTree, "add", "-A")
	mustGit(t, origin.WorkTree, "commit", "-q", "-m", "main conflict edits")
	confBaseSHA := head(t, origin)

	r2 := runRepo(t)
	if err := Clone(ctx, url, "agy/T-edge", r2); err != nil {
		t.Fatal(err)
	}
	prep2, err := r2.PrepareMerge(ctx, url, "agy/T-edge", "main", confHeadSHA, confBaseSHA, t.TempDir(), isProtected)
	if err != nil {
		t.Fatalf("PrepareMerge(custom marker widths) = %v", err)
	}
	if !slices.Equal(prep2.Conflicts, []string{"a.short", "b.wide"}) {
		t.Fatalf("Conflicts = %v, want [a.short b.wide]", prep2.Conflicts)
	}
	if prep2.ConflictMarkerSizes["a.short"] != 5 || prep2.ConflictMarkerSizes["b.wide"] != 11 {
		t.Fatalf("ConflictMarkerSizes = %v, want a.short=5 and b.wide=11", prep2.ConflictMarkerSizes)
	}
	hits, err := r2.ConflictMarkers(ctx, confHeadSHA, confBaseSHA, []string{"a.short", "b.wide", "keep.short"})
	if err != nil || !slices.Equal(hits, []string{"a.short", "b.wide"}) {
		t.Fatalf("ConflictMarkers(custom widths) = %v, %v; want [a.short b.wide]", hits, err)
	}
	// Editing .gitattributes to drop conflict-marker-size=5 while leaving the
	// 5-char markers intact in a.short must still report a.short as unresolved.
	writeFile(t, filepath.Join(r2.WorkTree, ".gitattributes"), "*.wide conflict-marker-size=11\n")
	markers, markerless, err := r2.UnresolvedConflicts(ctx, confHeadSHA, confBaseSHA, prep2, []string{"a.short", "b.wide", "keep.short"})
	if err != nil || !slices.Equal(markers, []string{"a.short", "b.wide"}) || len(markerless) != 0 {
		t.Fatalf("UnresolvedConflicts(after .gitattributes edit) = %v, %v, %v; want [a.short b.wide], []", markers, markerless, err)
	}
	writeFile(t, filepath.Join(r2.WorkTree, "a.short"), "merged-short\n")
	writeFile(t, filepath.Join(r2.WorkTree, "b.wide"), "merged-wide\n")
	markersAfter, markerlessAfter, err := r2.UnresolvedConflicts(ctx, confHeadSHA, confBaseSHA, prep2, []string{"a.short", "b.wide", "keep.short"})
	if err != nil || len(markersAfter) != 0 || len(markerlessAfter) != 0 {
		t.Fatalf("UnresolvedConflicts(resolved custom widths) = %v, %v, %v; want none", markersAfter, markerlessAfter, err)
	}
	hitsAfter, err := r2.ConflictMarkers(ctx, confHeadSHA, confBaseSHA, []string{"a.short", "b.wide", "keep.short"})
	if err != nil || len(hitsAfter) != 0 {
		t.Fatalf("ConflictMarkers(resolved custom widths) = %v, %v; want none", hitsAfter, err)
	}

	// Head width 5 vs incoming width 11 on the same conflicting file (a.short):
	// Git writes 5-char markers from head's .gitattributes while merging
	// incoming .gitattributes to 11; an unrelated edit must still leave a.short
	// reported as unresolved.
	mustGit(t, origin.WorkTree, "checkout", "-q", "main")
	writeFile(t, filepath.Join(origin.WorkTree, ".gitattributes"), "*.short conflict-marker-size=11\n*.wide conflict-marker-size=11\n")
	writeFile(t, filepath.Join(origin.WorkTree, "a.short"), "theirs-short-incoming11\n")
	writeFile(t, filepath.Join(origin.WorkTree, "b.wide"), "root\n")
	mustGit(t, origin.WorkTree, "add", "-A")
	mustGit(t, origin.WorkTree, "commit", "-q", "-m", "incoming changes .short marker size to 11")
	incoming11BaseSHA := head(t, origin)

	r3 := runRepo(t)
	if err := Clone(ctx, url, "agy/T-edge", r3); err != nil {
		t.Fatal(err)
	}
	prep3, err := r3.PrepareMerge(ctx, url, "agy/T-edge", "main", confHeadSHA, incoming11BaseSHA, t.TempDir(), isProtected)
	if err != nil {
		t.Fatalf("PrepareMerge(head width 5 vs incoming width 11) = %v", err)
	}
	if !slices.Equal(prep3.Conflicts, []string{"a.short"}) {
		t.Fatalf("Conflicts = %v, want [a.short]", prep3.Conflicts)
	}
	if prep3.ConflictMarkerSizes["a.short"] != 5 || len(prep3.MarkerlessConflicts) != 0 {
		t.Fatalf("ConflictMarkerSizes=%v MarkerlessConflicts=%v; want a.short=5 and empty markerless", prep3.ConflictMarkerSizes, prep3.MarkerlessConflicts)
	}
	writeFile(t, filepath.Join(r3.WorkTree, "pr-only.txt"), "unrelated edit\n")
	markers3, markerless3, err := r3.UnresolvedConflicts(ctx, confHeadSHA, incoming11BaseSHA, prep3, []string{"a.short", "pr-only.txt"})
	if err != nil || !slices.Equal(markers3, []string{"a.short"}) || len(markerless3) != 0 {
		t.Fatalf("UnresolvedConflicts(head 5 vs incoming 11 after unrelated edit) = %v, %v, %v; want [a.short], []", markers3, markerless3, err)
	}
	hits3, err := r3.ConflictMarkers(ctx, confHeadSHA, incoming11BaseSHA, []string{"a.short", "pr-only.txt"})
	if err != nil || !slices.Equal(hits3, []string{"a.short"}) {
		t.Fatalf("ConflictMarkers(head 5 vs incoming 11 after unrelated edit) = %v, %v; want [a.short]", hits3, err)
	}
	writeFile(t, filepath.Join(r3.WorkTree, "a.short"), "ours-short\n")
	markers3Done, markerless3Done, err := r3.UnresolvedConflicts(ctx, confHeadSHA, incoming11BaseSHA, prep3, []string{"a.short", "pr-only.txt"})
	if err != nil || len(markers3Done) != 0 || len(markerless3Done) != 0 {
		t.Fatalf("UnresolvedConflicts(resolved head 5 vs incoming 11) = %v, %v, %v; want none", markers3Done, markerless3Done, err)
	}
}

func TestPrepareMergeMovedAsideProtectedConflictAndMarkerlessBinaryConflict(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// 1. Protected policy.txt replaced by policy.txt/notes.txt reports policy.txt in
	// ProtectedConflicts (despite git moving the unmerged entry aside to policy.txt~...)
	// and leaves WorkTree untouched.
	originProt, _ := newRepo(t)
	commit(t, originProt, "policy.txt", "v0\n")
	mustGit(t, originProt.WorkTree, "checkout", "-q", "-b", "agy/T-policy")
	protHead := commit(t, originProt, "policy.txt", "v1-branch\n")
	mustGit(t, originProt.WorkTree, "checkout", "-q", "main")
	mustGit(t, originProt.WorkTree, "rm", "-q", "policy.txt")
	protBase := commit(t, originProt, "policy.txt/notes.txt", "dir-notes\n")

	protURL := "file://" + originProt.WorkTree
	rProt := runRepo(t)
	if err := Clone(ctx, protURL, "agy/T-policy", rProt); err != nil {
		t.Fatal(err)
	}
	isPolicyProtected := func(p string) bool { return p == "policy.txt" }
	protPrep, err := rProt.PrepareMerge(ctx, protURL, "agy/T-policy", "main", protHead, protBase, t.TempDir(), isPolicyProtected)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(protPrep.ProtectedConflicts, []string{"policy.txt"}) {
		t.Fatalf("ProtectedConflicts = %v, want [policy.txt]", protPrep.ProtectedConflicts)
	}
	policyBytes, err := os.ReadFile(filepath.Join(rProt.WorkTree, "policy.txt"))
	if err != nil || string(policyBytes) != "v1-branch\n" {
		t.Fatalf("policy.txt = %q, %v; WorkTree must stay untouched on protected conflict", policyBytes, err)
	}

	// 2. Binary/markerless conflicts in MergePrep.Conflicts cannot pass UnresolvedConflicts
	// while left at HeadSHA's content (even with a mode toggle), whereas text conflicts
	// resolved identically to HeadSHA pass once markers are removed.
	originBin, _ := newRepo(t)
	writeFile(t, filepath.Join(originBin.WorkTree, "assets", "logo.bin"), "PNG\x00v0\n")
	commit(t, originBin, "site.txt", "base\n")

	mustGit(t, originBin.WorkTree, "checkout", "-q", "-b", "agy/T-bin")
	writeFile(t, filepath.Join(originBin.WorkTree, "assets", "logo.bin"), "PNG\x00head\n")
	binHead := commit(t, originBin, "site.txt", "branch greeting\n")

	mustGit(t, originBin.WorkTree, "checkout", "-q", "main")
	writeFile(t, filepath.Join(originBin.WorkTree, "assets", "logo.bin"), "PNG\x00base\n")
	binBase := commit(t, originBin, "site.txt", "upstream greeting\n")

	binURL := "file://" + originBin.WorkTree
	rBin := runRepo(t)
	if err := Clone(ctx, binURL, "agy/T-bin", rBin); err != nil {
		t.Fatal(err)
	}
	isDotGitHub := func(p string) bool { return strings.HasPrefix(p, ".github/") }
	binPrep, err := rBin.PrepareMerge(ctx, binURL, "agy/T-bin", "main", binHead, binBase, t.TempDir(), isDotGitHub)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(binPrep.Conflicts, []string{"assets/logo.bin", "site.txt"}) {
		t.Fatalf("Conflicts = %v, want [assets/logo.bin site.txt]", binPrep.Conflicts)
	}
	if _, ok := binPrep.MarkerlessConflicts["assets/logo.bin"]; !ok {
		t.Fatalf("MarkerlessConflicts = %+v; want assets/logo.bin recorded", binPrep.MarkerlessConflicts)
	}
	if _, ok := binPrep.MarkerlessConflicts["site.txt"]; ok {
		t.Fatalf("MarkerlessConflicts = %+v; text conflict site.txt must not be recorded as markerless", binPrep.MarkerlessConflicts)
	}

	markers, markerless, err := rBin.UnresolvedConflicts(ctx, binHead, binBase, binPrep, binPrep.Conflicts)
	if err != nil || !slices.Equal(markers, []string{"site.txt"}) || !slices.Equal(markerless, []string{"assets/logo.bin"}) {
		t.Fatalf("initial UnresolvedConflicts = %v, %v, %v", markers, markerless, err)
	}

	// Resolve text conflict identically to HeadSHA, and chmod logo.bin without changing its HeadSHA bytes.
	writeFile(t, filepath.Join(rBin.WorkTree, "site.txt"), "branch greeting\n")
	if err := os.Chmod(filepath.Join(rBin.WorkTree, "assets", "logo.bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	markers, markerless, err = rBin.UnresolvedConflicts(ctx, binHead, binBase, binPrep, binPrep.Conflicts)
	if err != nil || len(markers) != 0 || !slices.Equal(markerless, []string{"assets/logo.bin"}) {
		t.Fatalf("after ours text + mode-only binary UnresolvedConflicts = %v, %v, %v; want empty markers and [assets/logo.bin]", markers, markerless, err)
	}

	// Explicitly resolving logo.bin clears markerless conflicts.
	writeFile(t, filepath.Join(rBin.WorkTree, "assets", "logo.bin"), "PNG\x00merged\n")
	markers, markerless, err = rBin.UnresolvedConflicts(ctx, binHead, binBase, binPrep, binPrep.Conflicts)
	if err != nil || len(markers) != 0 || len(markerless) != 0 {
		t.Fatalf("after binary resolution UnresolvedConflicts = %v, %v, %v; want none", markers, markerless, err)
	}

	// workTreeEntry hashes regular files from verified descriptors under root,
	// preserves executable mode and confined symlinks, and reports special files.
	wantMergedOID, err := rBin.hashBytes(ctx, []byte("PNG\x00merged\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := rBin.workTreeEntry(ctx, "assets/logo.bin"); err != nil || got != "100755:"+wantMergedOID {
		t.Fatalf("workTreeEntry(0755 regular) = %q, %v; want 100755:%s", got, err, wantMergedOID)
	}
	if err := os.Chmod(filepath.Join(rBin.WorkTree, "assets", "logo.bin"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, err := rBin.workTreeEntry(ctx, "assets/logo.bin"); err != nil || got != "100644:"+wantMergedOID {
		t.Fatalf("workTreeEntry(0644 regular) = %q, %v; want 100644:%s", got, err, wantMergedOID)
	}
	if err := os.Symlink("logo.bin", filepath.Join(rBin.WorkTree, "assets", "logo.link")); err != nil {
		t.Fatal(err)
	}
	wantLinkOID, err := rBin.hashBytes(ctx, []byte("logo.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := rBin.workTreeEntry(ctx, "assets/logo.link"); err != nil || got != "120000:"+wantLinkOID {
		t.Fatalf("workTreeEntry(symlink) = %q, %v; want 120000:%s", got, err, wantLinkOID)
	}
	fifoPath := filepath.Join(rBin.WorkTree, "assets", "pipe.fifo")
	if err := syscall.Mkfifo(fifoPath, 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := rBin.workTreeEntry(ctx, "assets/pipe.fifo"); err != nil || !strings.HasPrefix(got, "other:") {
		t.Fatalf("workTreeEntry(FIFO) = %q, %v; want other:...", got, err)
	}
}

func TestUnresolvedConflictsDetectsLeftoverSeparatorsWithoutMarkdownFalsePositives(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	origin, _ := newRepo(t)
	writeFile(t, filepath.Join(origin.WorkTree, ".gitattributes"), "*.short conflict-marker-size=5\n")
	writeFile(t, filepath.Join(origin.WorkTree, "app.go"), "package app\n\nconst Name = \"base\"\n")
	writeFile(t, filepath.Join(origin.WorkTree, "README.md"), "Heading\n=======\n\nintro\n\nSection\n-------\nbody\n")
	writeFile(t, filepath.Join(origin.WorkTree, "a.short"), "base\n")
	mustGit(t, origin.WorkTree, "add", "-A")
	mustGit(t, origin.WorkTree, "commit", "-q", "-m", "base")

	mustGit(t, origin.WorkTree, "checkout", "-q", "-b", "agy/T-sep")
	writeFile(t, filepath.Join(origin.WorkTree, "app.go"), "package app\n\nconst Name = \"branch\"\n")
	writeFile(t, filepath.Join(origin.WorkTree, "README.md"), "Heading\n=======\n\nbranch intro\n\nSection\n-------\nbody\n")
	writeFile(t, filepath.Join(origin.WorkTree, "a.short"), "branch-short\n")
	mustGit(t, origin.WorkTree, "add", "-A")
	mustGit(t, origin.WorkTree, "commit", "-q", "-m", "branch")
	headSHA := head(t, origin)

	mustGit(t, origin.WorkTree, "checkout", "-q", "main")
	writeFile(t, filepath.Join(origin.WorkTree, "app.go"), "package app\n\nconst Name = \"main\"\n")
	writeFile(t, filepath.Join(origin.WorkTree, "README.md"), "Heading\n=======\n\nmain intro\n\nSection\n-------\nbody\n\nNew Heading\n=======\nmore\n")
	writeFile(t, filepath.Join(origin.WorkTree, "a.short"), "main-short\n")
	mustGit(t, origin.WorkTree, "add", "-A")
	mustGit(t, origin.WorkTree, "commit", "-q", "-m", "main")
	baseSHA := head(t, origin)

	url := "file://" + origin.WorkTree
	r := runRepo(t)
	if err := Clone(ctx, url, "agy/T-sep", r); err != nil {
		t.Fatal(err)
	}
	prep, err := r.PrepareMerge(ctx, url, "agy/T-sep", "main", headSHA, baseSHA, t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if prep.ConflictSeparators["app.go"].MaxParentLines != 0 || prep.ConflictSeparators["README.md"].MaxParentLines != 2 || prep.ConflictSeparators["a.short"].MaxParentLines != 0 {
		t.Fatalf("ConflictSeparators = %+v, want MaxParentLines app.go=0 README.md=2 a.short=0", prep.ConflictSeparators)
	}

	// Removing <<< and >>> while leaving the conflict's === separator must still fail.
	writeFile(t, filepath.Join(r.WorkTree, "app.go"), "package app\n\nconst Name = \"branch\"\n=======\nconst Name = \"main\"\n")
	writeFile(t, filepath.Join(r.WorkTree, "README.md"), "Heading\n=======\n\nbranch intro\n=======\nmain intro\n\nSection\n-------\nbody\n\nNew Heading\n=======\nmore\n")
	// Even if .gitattributes drops conflict-marker-size=5, leftover ===== on a.short is caught.
	writeFile(t, filepath.Join(r.WorkTree, ".gitattributes"), "")
	writeFile(t, filepath.Join(r.WorkTree, "a.short"), "branch-short\n=====\nmain-short\n")
	// Adding a brand-new Markdown file with ======= (not a known conflict) must not false-positive.
	writeFile(t, filepath.Join(r.WorkTree, "NEW.md"), "Fresh Doc\n=======\n")

	markers, markerless, err := r.UnresolvedConflicts(ctx, headSHA, baseSHA, prep, []string{"README.md", "NEW.md", "a.short", "app.go"})
	if err != nil || !slices.Equal(markers, []string{"README.md", "a.short", "app.go"}) || len(markerless) != 0 {
		t.Fatalf("UnresolvedConflicts(leftover separators) = %v, %v, %v; want [README.md a.short app.go], []", markers, markerless, err)
	}

	// Cleanly resolving all conflicts while keeping legitimate Markdown ======= headings passes.
	writeFile(t, filepath.Join(r.WorkTree, "app.go"), "package app\n\nconst Name = \"merged\"\n")
	writeFile(t, filepath.Join(r.WorkTree, "README.md"), "Heading\n=======\n\nmerged intro\n\nSection\n-------\nbody\n\nNew Heading\n=======\nmore\n")
	writeFile(t, filepath.Join(r.WorkTree, "a.short"), "merged-short\n")
	markers, markerless, err = r.UnresolvedConflicts(ctx, headSHA, baseSHA, prep, []string{"README.md", "NEW.md", "a.short", "app.go"})
	if err != nil || len(markers) != 0 || len(markerless) != 0 {
		t.Fatalf("UnresolvedConflicts(cleanly resolved) = %v, %v, %v; want none", markers, markerless, err)
	}
}

func TestUnresolvedConflictsAllowsRetainingBothParentMarkdownSections(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	origin, _ := newRepo(t)
	writeFile(t, filepath.Join(origin.WorkTree, "GUIDE.md"), "Overview\n=======\n\nbase body\n")
	mustGit(t, origin.WorkTree, "add", "-A")
	mustGit(t, origin.WorkTree, "commit", "-q", "-m", "base")

	mustGit(t, origin.WorkTree, "checkout", "-q", "-b", "agy/T-md")
	writeFile(t, filepath.Join(origin.WorkTree, "GUIDE.md"), "Overview\n=======\n\nBranch Section\n=======\nbranch body\n")
	mustGit(t, origin.WorkTree, "add", "-A")
	mustGit(t, origin.WorkTree, "commit", "-q", "-m", "branch")
	headSHA := head(t, origin)

	mustGit(t, origin.WorkTree, "checkout", "-q", "main")
	writeFile(t, filepath.Join(origin.WorkTree, "GUIDE.md"), "Overview\n=======\n\nMain Section\n=======\nmain body\n")
	mustGit(t, origin.WorkTree, "add", "-A")
	mustGit(t, origin.WorkTree, "commit", "-q", "-m", "main")
	baseSHA := head(t, origin)

	url := "file://" + origin.WorkTree
	r := runRepo(t)
	if err := Clone(ctx, url, "agy/T-md", r); err != nil {
		t.Fatal(err)
	}
	prep, err := r.PrepareMerge(ctx, url, "agy/T-md", "main", headSHA, baseSHA, t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	spec, ok := prep.ConflictSeparators["GUIDE.md"]
	if !ok || spec.MaxParentLines != 3 || len(spec.Hunks) != 1 || spec.Hunks[0] != (SeparatorContext{Before: "branch body", HasBefore: true, After: "Main Section", HasAfter: true}) {
		t.Fatalf("ConflictSeparators[GUIDE.md] = %+v (ok=%v); want MaxParentLines=3 and hunk (branch body -> Main Section)", spec, ok)
	}

	// Retaining valid Markdown setext sections from both parents must pass even
	// though the total ======= count (3) exceeds either parent individually (2).
	writeFile(t, filepath.Join(r.WorkTree, "GUIDE.md"), "Overview\n=======\n\nBranch Section\n=======\nbranch body\n\nMain Section\n=======\nmain body\n")
	markers, markerless, err := r.UnresolvedConflicts(ctx, headSHA, baseSHA, prep, []string{"GUIDE.md"})
	if err != nil || len(markers) != 0 || len(markerless) != 0 {
		t.Fatalf("UnresolvedConflicts(retaining both Markdown sections) = %v, %v, %v; want none", markers, markerless, err)
	}

	// Keeping both sections plus the leftover conflict separator must still fail.
	writeFile(t, filepath.Join(r.WorkTree, "GUIDE.md"), "Overview\n=======\n\nBranch Section\n=======\nbranch body\n=======\nMain Section\n=======\nmain body\n")
	markers, markerless, err = r.UnresolvedConflicts(ctx, headSHA, baseSHA, prep, []string{"GUIDE.md"})
	if err != nil || !slices.Equal(markers, []string{"GUIDE.md"}) || len(markerless) != 0 {
		t.Fatalf("UnresolvedConflicts(both sections + leftover separator) = %v, %v, %v; want [GUIDE.md], []", markers, markerless, err)
	}

	// Dropping Main Section's heading while leaving the conflict separator has the
	// same total count (3) as the valid merge, but hunk context still catches it.
	writeFile(t, filepath.Join(r.WorkTree, "GUIDE.md"), "Overview\n=======\n\nBranch Section\n=======\nbranch body\n=======\nmain body\n")
	markers, markerless, err = r.UnresolvedConflicts(ctx, headSHA, baseSHA, prep, []string{"GUIDE.md"})
	if err != nil || !slices.Equal(markers, []string{"GUIDE.md"}) || len(markerless) != 0 {
		t.Fatalf("UnresolvedConflicts(same-count leftover before-match) = %v, %v, %v; want [GUIDE.md], []", markers, markerless, err)
	}

	// Dropping Branch Section's body and leaving a bare separator before Main Section
	// is also caught via after-match hunk evidence.
	writeFile(t, filepath.Join(r.WorkTree, "GUIDE.md"), "Overview\n=======\n\n=======\nMain Section\n=======\nmain body\n")
	markers, markerless, err = r.UnresolvedConflicts(ctx, headSHA, baseSHA, prep, []string{"GUIDE.md"})
	if err != nil || !slices.Equal(markers, []string{"GUIDE.md"}) || len(markerless) != 0 {
		t.Fatalf("UnresolvedConflicts(same-count leftover after-match) = %v, %v, %v; want [GUIDE.md], []", markers, markerless, err)
	}
}

func TestConflictSeparatorHelpers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// Exact separator matching handles default width, non-'=' same-length lines,
	// and arbitrarily large conflict-marker-size values without allocating.
	if !isExactSeparatorLine("=======", 0) || isExactSeparatorLine("Heading", 0) || isExactSeparatorLine("========", 0) || isExactSeparatorLine("=======", 1<<30) {
		t.Fatal("isExactSeparatorLine returned unexpected result")
	}

	sample := []byte("Heading\r\n=======\r\n>>>>>>> stray\r\n<<<<<<< HEAD\r\na\r\n=======\r\nb\r\n>>>>>>> main\r\n========\r\n======\r\n")
	spec, ok := analyzeConflictSeparators(sample, nil, nil, 0)
	if !ok || spec.MaxParentLines != 1 || len(spec.Hunks) != 1 || spec.Hunks[0] != (SeparatorContext{Before: "a", HasBefore: true, After: "b", HasAfter: true}) {
		t.Fatalf("analyzeConflictSeparators(default width) = %+v, %v; want MaxParentLines=1 and hunk (a -> b)", spec, ok)
	}
	if !hasLeftoverSeparator([]byte("Heading\n=======\na\n=======\nb"), 0, spec) {
		t.Fatal("hasLeftoverSeparator(leftover) = false, want true")
	}
	if hasLeftoverSeparator([]byte("Heading\n=======\n>>>>>>> stray\nmerged\n"), 0, spec) {
		t.Fatal("hasLeftoverSeparator(clean with parent pair) = true, want false")
	}

	// Literal parent markers outside a conflict do not confuse hunk parsing, and
	// empty ours/theirs sides inherit surrounding context lines.
	literalParent := []byte("<<<<<<< literal\n=======\n>>>>>>> literal\n")
	emptySidesPrep := []byte("<<<<<<< literal\n=======\n>>>>>>> literal\nbefore\n<<<<<<< HEAD\n=======\n>>>>>>> main\nafter\n")
	emptySpec, emptyOK := analyzeConflictSeparators(emptySidesPrep, literalParent, nil, 7)
	if !emptyOK || len(emptySpec.Hunks) != 1 || emptySpec.Hunks[0] != (SeparatorContext{Before: "before", HasBefore: true, After: "after", HasAfter: true}) {
		t.Fatalf("analyzeConflictSeparators(empty sides + literal parent) = %+v, %v", emptySpec, emptyOK)
	}

	// Multi-separator hunk resolution handles empty ours, empty theirs,
	// ambiguous splits, and unmatched splits cleanly.
	if idx, ok := findHunkSeparator([]string{"=======", "Main", "=======", "m"}, []int{0, 2}, []string{"Overview"}, []string{"Main", "=======", "m"}); !ok || idx != 0 {
		t.Fatalf("findHunkSeparator(empty ours) = %d, %v; want 0, true", idx, ok)
	}
	if idx, ok := findHunkSeparator([]string{"Branch", "=======", "b", "======="}, []int{1, 3}, []string{"Branch", "=======", "b"}, []string{"Overview"}); !ok || idx != 3 {
		t.Fatalf("findHunkSeparator(empty theirs) = %d, %v; want 3, true", idx, ok)
	}
	if _, ok := findHunkSeparator([]string{"x", "=======", "=======", "=======", "y"}, []int{1, 2, 3}, []string{"x", "=======", "======="}, []string{"=======", "=======", "y"}); ok {
		t.Fatal("findHunkSeparator(ambiguous) = true, want false")
	}
	if _, ok := findHunkSeparator([]string{"x", "=======", "y", "=======", "z"}, []int{1, 3}, []string{"other"}, []string{"other"}); ok {
		t.Fatal("findHunkSeparator(unmatched) = true, want false")
	}

	origin, _ := newRepo(t)
	writeFile(t, filepath.Join(origin.WorkTree, "conflict.txt"), "Heading\n=======\n<<<<<<< HEAD\na\n=======\nb\n>>>>>>> main\n")
	writeFile(t, filepath.Join(origin.WorkTree, "nosep.txt"), "<<<<<<< HEAD\na\n>>>>>>> main\n")
	if got, err := recordConflictSeparators(ctx, origin, "", "", nil, nil, nil); err != nil || got != nil {
		t.Fatalf("recordConflictSeparators(empty) = %v, %v; want nil, nil", got, err)
	}
	if _, err := recordConflictSeparators(ctx, Repo{WorkTree: filepath.Join(t.TempDir(), "missing")}, "", "", []string{"conflict.txt"}, nil, nil); err == nil {
		t.Fatal("recordConflictSeparators(missing worktree) succeeded, want error")
	}
	if _, err := recordConflictSeparators(ctx, origin, "", "", []string{"../escape"}, nil, nil); err == nil {
		t.Fatal("recordConflictSeparators(invalid path) succeeded, want error")
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := recordConflictSeparators(canceled, origin, "", "", []string{"conflict.txt"}, nil, nil); err == nil {
		t.Fatal("recordConflictSeparators(canceled ctx) succeeded, want error")
	}
	if _, err := recordConflictSeparators(ctx, origin, "not-a-rev", "", []string{"conflict.txt"}, nil, nil); err == nil {
		t.Fatal("recordConflictSeparators(bad rev) succeeded, want error")
	}
	got, err := recordConflictSeparators(ctx, origin, "", "", []string{"skip.bin", "missing.txt", "nosep.txt", "conflict.txt"}, nil, map[string]MarkerlessConflict{"skip.bin": {}})
	if err != nil || len(got) != 1 || got["conflict.txt"].MaxParentLines != 1 {
		t.Fatalf("recordConflictSeparators(mixed) = %+v, %v; want conflict.txt MaxParentLines=1", got, err)
	}

	// UnresolvedConflicts falls back to current width when ConflictMarkerSizes omits a known path.
	writeFile(t, filepath.Join(origin.WorkTree, "conflict.txt"), "a\n=======\nb\n")
	markers, markerless, err := origin.UnresolvedConflicts(ctx, "", "", MergePrep{ConflictSeparators: map[string]ConflictSeparator{"conflict.txt": {}}}, []string{"conflict.txt"})
	if err != nil || !slices.Equal(markers, []string{"conflict.txt"}) || len(markerless) != 0 {
		t.Fatalf("UnresolvedConflicts(fallback sep width) = %v, %v, %v; want [conflict.txt], []", markers, markerless, err)
	}
}

func TestConflictSeparatorHashedAdaptAndCombine(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// HashedSnapshot hashes non-empty lines once, preserves exact matching
	// (including whitespace-only before lines), and is idempotent.
	prepBytes := []byte("Overview\n=======\n\n<<<<<<< HEAD\nBranch Section\n=======\nbranch body\n=======\nMain Section\n=======\nmain body\n>>>>>>> main\n")
	headBytes := []byte("Overview\n=======\n\nBranch Section\n=======\nbranch body\n")
	baseBytes := []byte("Overview\n=======\n\nMain Section\n=======\nmain body\n")
	rawSpec, ok := analyzeConflictSeparators(prepBytes, headBytes, baseBytes, 7)
	if !ok || rawSpec.MarkerSize != 7 || rawSpec.MaxParentLines != 3 || len(rawSpec.Parents) != 3 {
		t.Fatalf("analyzeConflictSeparators = %+v, %v; want width=7 MaxParentLines=3 Parents=3", rawSpec, ok)
	}
	hashed := rawSpec.HashedSnapshot()
	if !hashed.Hashed || hashed.MarkerSize != 7 || hashed.MaxParentLines != 3 || len(hashed.Hunks) != 1 || len(hashed.Parents) != 3 {
		t.Fatalf("HashedSnapshot = %+v", hashed)
	}
	if hashed.Hunks[0].Before == "branch body" || len(hashed.Hunks[0].Before) != 64 || hashed.Hunks[0].After == "Main Section" || len(hashed.Hunks[0].After) != 64 {
		t.Fatalf("HashedSnapshot did not hash hunk neighbors: %+v", hashed.Hunks[0])
	}
	hashedAgain := hashed.HashedSnapshot()
	if !slices.Equal(hashedAgain.Hunks, hashed.Hunks) || !slices.Equal(hashedAgain.Parents, hashed.Parents) {
		t.Fatalf("HashedSnapshot was not idempotent: %+v vs %+v", hashedAgain, hashed)
	}
	if hasLeftoverSeparator([]byte("Overview\n=======\n\nBranch Section\n=======\nbranch body\n\nMain Section\n=======\nmain body\n"), 7, hashed) {
		t.Fatal("hashed baseline falsely flagged valid dual-heading Markdown resolution")
	}
	if !hasLeftoverSeparator([]byte("Overview\n=======\n\nBranch Section\n=======\nbranch body\n=======\nmain body\n"), 7, hashed) {
		t.Fatal("hashed baseline missed same-count before-match leftover separator")
	}
	if !hasLeftoverSeparator([]byte("Overview\n=======\n\n   \n=======\nMain Section\n=======\nmain body\n"), 7, hashed) {
		t.Fatal("hashed baseline missed whitespace-before after-match leftover separator")
	}

	// ConflictMarkersWithSeparators catches custom-width leftover separators via
	// persisted MarkerSize even after .gitattributes drops conflict-marker-size.
	origin, _ := newRepo(t)
	writeFile(t, filepath.Join(origin.WorkTree, ".gitattributes"), "*.short conflict-marker-size=5\n")
	writeFile(t, filepath.Join(origin.WorkTree, "a.short"), "base\n")
	mustGit(t, origin.WorkTree, "add", "-A")
	mustGit(t, origin.WorkTree, "commit", "-q", "-m", "base")
	baseSHA := head(t, origin)
	shortSpec, ok := analyzeConflictSeparators([]byte("<<<<< HEAD\nbranch\n=====\nmain\n>>>>> main\n"), []byte("branch\n"), []byte("main\n"), 5)
	if !ok || shortSpec.MarkerSize != 5 {
		t.Fatalf("analyzeConflictSeparators(width 5) = %+v, %v", shortSpec, ok)
	}
	shortHashed := shortSpec.HashedSnapshot()
	writeFile(t, filepath.Join(origin.WorkTree, ".gitattributes"), "")
	writeFile(t, filepath.Join(origin.WorkTree, "a.short"), "branch\n=====\nmain\n")
	hits, err := origin.ConflictMarkersWithSeparators(ctx, baseSHA, "", []string{"a.short"}, map[string][]ConflictSeparator{"a.short": {shortHashed}})
	if err != nil || !slices.Equal(hits, []string{"a.short"}) {
		t.Fatalf("ConflictMarkersWithSeparators(custom width) = %v, %v; want [a.short], nil", hits, err)
	}
	writeFile(t, filepath.Join(origin.WorkTree, "a.short"), "resolved\n")
	hits, err = origin.ConflictMarkersWithSeparators(ctx, baseSHA, "", []string{"a.short"}, map[string][]ConflictSeparator{"a.short": {shortHashed}})
	if err != nil || len(hits) != 0 {
		t.Fatalf("ConflictMarkersWithSeparators(resolved) = %v, %v; want none", hits, err)
	}

	// AdaptForBase does not inflate MaxParentLines when upstream only edits
	// neighboring body text after unchanged headings or bare separators, while
	// still recording the updated parent context and catching extra separators.
	bodyEditedBase := []byte("Overview\n=======\nupdated intro\n\nMain Section\n=======\nupdated main body\n")
	adaptedBodyEdit := hashed.AdaptForBase(baseBytes, bodyEditedBase)
	if adaptedBodyEdit.MaxParentLines != 3 {
		t.Fatalf("AdaptForBase(body edit) MaxParentLines = %d, want 3", adaptedBodyEdit.MaxParentLines)
	}
	if hasLeftoverSeparator([]byte("Overview\n=======\nupdated intro\n\nBranch Section\n=======\nbranch body\n\nMain Section\n=======\nupdated main body\n"), 7, adaptedBodyEdit) {
		t.Fatal("AdaptForBase(body edit) falsely flagged clean resolution with updated body lines")
	}
	if !hasLeftoverSeparator([]byte("Overview\n=======\nupdated intro\n\nBranch Section\n=======\nbranch body\n\nMain Section\n=======\nupdated main body\n\nfoo\n=======\nbar\n"), 7, adaptedBodyEdit) {
		t.Fatal("AdaptForBase(body edit) missed extra separator when MaxParentLines must not inflate")
	}
	bareSpec := NewHashedConflictSeparator(7, 1, nil, nil)
	if got := bareSpec.AdaptForBase([]byte("=======\nold after\n"), []byte("\n=======\nnew after\n")); got.MaxParentLines != 1 {
		t.Fatalf("AdaptForBase(bare body edit) MaxParentLines = %d, want 1", got.MaxParentLines)
	}
	if got := bareSpec.AdaptForBase([]byte("=======\nold after\n"), []byte("=======\nold after\n\n=======\nsecond\n")); got.MaxParentLines != 2 {
		t.Fatalf("AdaptForBase(added bare separator) MaxParentLines = %d, want 2", got.MaxParentLines)
	}

	// Duplicate hunk contexts in analyzeConflictSeparators and CombineConflictSeparators
	// stay deduplicated in order.
	dupPrep := []byte("<<<<<<< HEAD\na\n=======\nb\n>>>>>>> main\nmid\n<<<<<<< HEAD\na\n=======\nb\n>>>>>>> main\n")
	dupSpec, dupOK := analyzeConflictSeparators(dupPrep, []byte("a\n"), []byte("b\n"), 7)
	if !dupOK || len(dupSpec.Hunks) != 1 {
		t.Fatalf("analyzeConflictSeparators(duplicate hunks) = %+v, %v; want 1 deduplicated hunk", dupSpec, dupOK)
	}
	if combinedDup := CombineConflictSeparators([]ConflictSeparator{dupSpec.HashedSnapshot()}, []ConflictSeparator{dupSpec}); len(combinedDup) != 1 || len(combinedDup[0].Hunks) != 1 {
		t.Fatalf("CombineConflictSeparators(duplicate hunks) = %+v; want 1 deduplicated hunk", combinedDup)
	}

	// AdaptForBase absorbs an upstream Markdown heading addition into Parents
	// and MaxParentLines while still catching the prior leftover separator.
	newBaseBytes := append(slices.Clone(baseBytes), []byte("\nAppendix\n=======\nextra\n")...)
	adapted := hashed.AdaptForBase(baseBytes, newBaseBytes)
	if adapted.MaxParentLines != 4 {
		t.Fatalf("AdaptForBase MaxParentLines = %d, want 4", adapted.MaxParentLines)
	}
	if hasLeftoverSeparator([]byte("Overview\n=======\n\nBranch Section\n=======\nbranch body\n\nMain Section\n=======\nmain body\n\nAppendix\n=======\nextra\n"), 7, adapted) {
		t.Fatal("AdaptForBase falsely flagged clean resolution with new upstream heading")
	}
	if !hasLeftoverSeparator([]byte("Overview\n=======\n\nBranch Section\n=======\nbranch body\n=======\nMain Section\n=======\nmain body\n\nAppendix\n=======\nextra\n"), 7, adapted) {
		t.Fatal("AdaptForBase missed prior leftover separator after upstream heading addition")
	}

	// AdaptForBase also increases MaxParentLines when upstream replaces an
	// existing heading 1-for-1 (same total count), allowing a clean resolution
	// that retains both the old and replacement headings while still catching
	// the saved leftover conflict separator.
	replacedBaseBytes := []byte("Overview\n=======\n\nReplacement Section\n=======\nnew body\n")
	adaptedReplace := hashed.AdaptForBase(baseBytes, replacedBaseBytes)
	if adaptedReplace.MaxParentLines != 4 {
		t.Fatalf("AdaptForBase(replacement) MaxParentLines = %d, want 4", adaptedReplace.MaxParentLines)
	}
	if hasLeftoverSeparator([]byte("Overview\n=======\n\nBranch Section\n=======\nbranch body\n\nMain Section\n=======\nmain body\n\nReplacement Section\n=======\nnew body\n"), 7, adaptedReplace) {
		t.Fatal("AdaptForBase(replacement) falsely flagged clean resolution keeping old and replacement headings")
	}
	if !hasLeftoverSeparator([]byte("Overview\n=======\n\nBranch Section\n=======\nbranch body\n=======\nMain Section\n=======\nmain body\n\nReplacement Section\n=======\nnew body\n"), 7, adaptedReplace) {
		t.Fatal("AdaptForBase(replacement) missed saved leftover separator with all headings kept")
	}
	if !hasLeftoverSeparator([]byte("Overview\n=======\n\nBranch Section\n=======\nbranch body\n=======\nmain body\n\nReplacement Section\n=======\nnew body\n"), 7, adaptedReplace) {
		t.Fatal("AdaptForBase(replacement) missed same-count leftover separator")
	}

	// CombineConflictSeparators merges same-width prior and newer hunks while
	// stripping prior leftover separators that appeared in the newer seed parent.
	priorSpec, _ := analyzeConflictSeparators([]byte("<<<<<<< HEAD\nold-a\n=======\nold-b\n>>>>>>> main\n"), []byte("old-a\n"), []byte("old-b\n"), 7)
	newerPrep := []byte("old-a\n=======\nold-b\n\nLegit\n=======\nbody\n\n<<<<<<< HEAD\nnew-a\n=======\nnew-b\n>>>>>>> main\n")
	newerHead := []byte("old-a\n=======\nold-b\n\nLegit\n=======\nbody\n\nnew-a\n")
	newerBase := []byte("Legit\n=======\nbody\n\nnew-b\n")
	newerSpec, _ := analyzeConflictSeparators(newerPrep, newerHead, newerBase, 7)
	combinedList := CombineConflictSeparators([]ConflictSeparator{priorSpec.HashedSnapshot()}, []ConflictSeparator{newerSpec})
	if len(combinedList) != 1 || len(combinedList[0].Hunks) != 2 || combinedList[0].MaxParentLines != 0 {
		t.Fatalf("CombineConflictSeparators = %+v; want 1 width-7 spec with 2 hunks and MaxParentLines=0", combinedList)
	}
	if !hasLeftoverSeparator([]byte("old-a\n=======\nold-b\n"), 7, combinedList[0]) {
		t.Fatal("CombineConflictSeparators dropped prior leftover separator")
	}
	if !hasLeftoverSeparator([]byte("new-a\n=======\nnew-b\n"), 7, combinedList[0]) {
		t.Fatal("CombineConflictSeparators dropped newer leftover separator")
	}

	// Mismatched widths preserve BOTH baselines sorted by MarkerSize, and
	// ConflictMarkersWithSeparators catches leftovers at either width.
	dualWidth := CombineConflictSeparators([]ConflictSeparator{shortHashed}, []ConflictSeparator{newerSpec})
	if len(dualWidth) != 2 || dualWidth[0].MarkerSize != 5 || dualWidth[1].MarkerSize != 7 {
		t.Fatalf("CombineConflictSeparators(dual width) = %+v; want widths [5, 7]", dualWidth)
	}
	writeFile(t, filepath.Join(origin.WorkTree, "a.short"), "branch\n=====\nmain\n")
	hits, err = origin.ConflictMarkersWithSeparators(ctx, baseSHA, "", []string{"a.short"}, map[string][]ConflictSeparator{"a.short": dualWidth})
	if err != nil || !slices.Equal(hits, []string{"a.short"}) {
		t.Fatalf("ConflictMarkersWithSeparators(dual width, width-5 leftover) = %v, %v; want [a.short]", hits, err)
	}
	writeFile(t, filepath.Join(origin.WorkTree, "a.short"), "new-a\n=======\nnew-b\n")
	hits, err = origin.ConflictMarkersWithSeparators(ctx, baseSHA, "", []string{"a.short"}, map[string][]ConflictSeparator{"a.short": dualWidth})
	if err != nil || !slices.Equal(hits, []string{"a.short"}) {
		t.Fatalf("ConflictMarkersWithSeparators(dual width, width-7 leftover) = %v, %v; want [a.short]", hits, err)
	}
	writeFile(t, filepath.Join(origin.WorkTree, "a.short"), "clean\n")
	hits, err = origin.ConflictMarkersWithSeparators(ctx, baseSHA, "", []string{"a.short"}, map[string][]ConflictSeparator{"a.short": dualWidth})
	if err != nil || len(hits) != 0 {
		t.Fatalf("ConflictMarkersWithSeparators(dual width, clean) = %v, %v; want none", hits, err)
	}

	// Zero width normalizes to 7: combining with width-5 preserves both [5, 7],
	// while combining with width-7 merges into one entry. Empty inputs return nil.
	zeroPrior := NewHashedConflictSeparator(0, 0, []SeparatorContext{{Before: hashSeparatorLine("x"), HasBefore: true}, {Before: hashSeparatorLine("x"), HasBefore: true}}, nil)
	if len(zeroPrior.Hunks) != 1 {
		t.Fatalf("NewHashedConflictSeparator did not deduplicate hunks: %+v", zeroPrior.Hunks)
	}
	zeroAndFive := CombineConflictSeparators([]ConflictSeparator{zeroPrior}, []ConflictSeparator{shortHashed})
	if len(zeroAndFive) != 2 || zeroAndFive[0].MarkerSize != 5 || zeroAndFive[1].MarkerSize != 7 {
		t.Fatalf("CombineConflictSeparators(zero + width 5) = %+v; want widths [5, 7]", zeroAndFive)
	}
	zeroAndSeven := CombineConflictSeparators([]ConflictSeparator{zeroPrior}, []ConflictSeparator{newerSpec})
	if len(zeroAndSeven) != 1 || zeroAndSeven[0].MarkerSize != 7 {
		t.Fatalf("CombineConflictSeparators(zero + width 7) = %+v; want single width 7", zeroAndSeven)
	}
	if empty := CombineConflictSeparators(nil, nil); empty != nil {
		t.Fatalf("CombineConflictSeparators(nil, nil) = %+v; want nil", empty)
	}
}
