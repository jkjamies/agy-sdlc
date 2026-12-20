package gitx

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/proc"
)

// testEnv is the environment for a test's own git commands. It starts from
// the scrubbed one, so no GIT_DIR or GIT_WORK_TREE a caller exports, such as
// git rebase --exec in a linked worktree, can point a test at a real
// repository, and it allows only local remotes, so no test reaches a real one.
func testEnv() []string {
	return proc.CleanEnv(append(safeEnv, "GIT_ALLOW_PROTOCOL=file")...)
}

func mustGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "gc.auto=0", "-c", "maintenance.auto=0"}, args...)...)
	cmd.Dir = dir
	cmd.Env = testEnv()
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
}

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// newRepo makes a repo with its git directory outside the work tree, the
// way Clone lays it out, with .github/ci.yml committed as the base.
func newRepo(t *testing.T) (Repo, string) {
	t.Helper()
	root := t.TempDir()
	r := Repo{GitDir: filepath.Join(root, "git"), WorkTree: filepath.Join(root, "work")}
	mustGit(t, root, "init", "-q", "-b", "main", "--separate-git-dir="+r.GitDir, r.WorkTree)
	mustGit(t, r.WorkTree, "config", "gc.auto", "0")
	mustGit(t, r.WorkTree, "config", "maintenance.auto", "0")
	writeFile(t, filepath.Join(r.WorkTree, ".github", "ci.yml"), "on: push\n")
	mustGit(t, r.WorkTree, "add", "-A")
	mustGit(t, r.WorkTree, "commit", "-q", "-m", "base")
	base, err := r.HeadSHA(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return r, base
}

func TestChangedSeesBothSidesOfAMove(t *testing.T) {
	t.Parallel()
	r, base := newRepo(t)
	ctx := context.Background()

	// The agent can't stage, so its move shows up as a deletion plus a new file.
	if err := os.Rename(filepath.Join(r.WorkTree, ".github", "ci.yml"), filepath.Join(r.WorkTree, "my file.yml")); err != nil {
		t.Fatal(err)
	}
	got, err := r.Changed(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(got, ".github/ci.yml") || !slices.Contains(got, "my file.yml") {
		t.Fatalf("unstaged move: Changed() = %v", got)
	}

	// A committed move still shows up: changes are measured against base,
	// not HEAD, so a commit can't hide anything from the protected-path check.
	mustGit(t, r.WorkTree, "add", "-A")
	mustGit(t, r.WorkTree, "commit", "-q", "-m", "sneaky")
	got, err = r.Changed(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(got, ".github/ci.yml") || !slices.Contains(got, "my file.yml") {
		t.Fatalf("committed move: Changed() = %v", got)
	}

	patch, files, err := r.Patch(ctx, base)
	if err != nil || len(patch) == 0 || !slices.Contains(files, "my file.yml") || !slices.Contains(files, ".github/ci.yml") {
		t.Fatalf("Patch() = %d bytes, %v, %v", len(patch), files, err)
	}
}

// The agent can write anything in the work tree, including a .git that points
// at a config of its choosing. The worker's git must never read it: an
// fsmonitor or external diff there would run outside agy's sandbox.
func TestWorkTreeGitIsIgnored(t *testing.T) {
	t.Parallel()
	for name, plant := range map[string]func(t *testing.T, r Repo, evil, marker string){
		"a .git file pointing elsewhere": func(t *testing.T, r Repo, evil, marker string) {
			writeFile(t, filepath.Join(r.WorkTree, ".git"), "gitdir: "+evil+"\n")
		},
		"a .git directory of its own": func(t *testing.T, r Repo, evil, marker string) {
			if err := os.Remove(filepath.Join(r.WorkTree, ".git")); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(evil, filepath.Join(r.WorkTree, ".git")); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			r, base := newRepo(t)
			marker := filepath.Join(t.TempDir(), "pwned")
			evil := filepath.Join(t.TempDir(), "evil")
			mustGit(t, t.TempDir(), "init", "-q", "--bare", evil)
			cfg := "[core]\n\tfsmonitor = touch " + marker + "\n[diff]\n\texternal = touch " + marker + "\n"
			if err := os.WriteFile(filepath.Join(evil, "config"), []byte(cfg), 0o644); err != nil {
				t.Fatal(err)
			}
			plant(t, r, evil, marker)
			writeFile(t, filepath.Join(r.WorkTree, "site.txt"), "hello\n")

			ctx := context.Background()
			if head, err := r.HeadSHA(ctx); err != nil || head != base {
				t.Fatalf("HeadSHA() = %q, %v; want the trusted base", head, err)
			}
			if _, err := r.Changed(ctx, base); err != nil {
				t.Fatal(err)
			}
			patch, _, err := r.Patch(ctx, base)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(marker); err == nil {
				t.Fatal("a command from the work tree's git config ran")
			}
			if !strings.Contains(string(patch), "+hello") {
				t.Fatalf("patch = %q", patch)
			}
		})
	}
}

// The user's global config must not change what the patch looks like.
func TestGlobalConfigIsIgnored(t *testing.T) {
	home := t.TempDir()
	writeFile(t, filepath.Join(home, ".gitconfig"), "[diff]\n\tnoprefix = true\n[color]\n\tdiff = always\n")
	t.Setenv("HOME", home)
	r, base := newRepo(t)
	writeFile(t, filepath.Join(r.WorkTree, "site.txt"), "hello\n")
	patch, _, err := r.Patch(context.Background(), base)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(patch), "diff --git a/site.txt b/site.txt") || strings.Contains(string(patch), "\x1b[") {
		t.Fatalf("patch shaped by global config: %q", patch)
	}
	if len(r.Env()) == 0 {
		t.Fatal("Env() returned no environment variables")
	}
}

func TestApplyRestoresPatchIntoFreshWorkTreeAndRejectsConflict(t *testing.T) {
	t.Parallel()
	src, base := newRepo(t)
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	writeFile(t, filepath.Join(src.WorkTree, "sub", "added.txt"), "line 1   \n")
	patch, _, err := src.Patch(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	patchFile := filepath.Join(t.TempDir(), "change.patch")
	if err := os.WriteFile(patchFile, patch, 0o600); err != nil {
		t.Fatal(err)
	}

	dst, dstBase := newRepo(t)
	if err := dst.Apply(ctx, patchFile); err != nil {
		t.Fatalf("Apply() = %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dst.WorkTree, "sub", "added.txt"))
	if err != nil || string(got) != "line 1   \n" {
		t.Fatalf("applied file = %q, %v", got, err)
	}
	changed, err := dst.Changed(ctx, dstBase)
	if err != nil || !slices.Contains(changed, "sub/added.txt") {
		t.Fatalf("Changed() after Apply = %v, %v", changed, err)
	}

	// Re-applying the new-file patch when the file already exists fails cleanly.
	if err := dst.Apply(ctx, patchFile); err == nil {
		t.Fatal("Apply() succeeded on a conflicting tree")
	}
}

func TestInspectPatchSeesIgnoredSymlinksAndProtectedPathsWithoutTouchingTree(t *testing.T) {
	t.Parallel()
	r, _ := newRepo(t)
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	writeFile(t, filepath.Join(r.WorkTree, ".gitignore"), "ignored/\n")
	writeFile(t, filepath.Join(r.WorkTree, "old.txt"), "drop me\n")
	mustGit(t, r.WorkTree, "add", "-A")
	mustGit(t, r.WorkTree, "commit", "-q", "-m", "with gitignore")
	base, err := r.HeadSHA(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// Simulate setup artifacts in the checkout that must stay untouched.
	writeFile(t, filepath.Join(r.WorkTree, "ignored", "setup.txt"), "generated by setup\n")
	if err := os.Symlink("setup.txt", filepath.Join(r.WorkTree, "ignored", "setup-link")); err != nil {
		t.Fatal(err)
	}

	rawPatch := strings.Join([]string{
		"diff --git a/ignored/escape b/ignored/escape",
		"new file mode 120000",
		"--- /dev/null",
		"+++ b/ignored/escape",
		"@@ -0,0 +1 @@",
		"+/etc/passwd",
		"\\ No newline at end of file",
		`diff --git "a/ignored/\103ODEOWNERS" "b/ignored/\103ODEOWNERS"`,
		"new file mode 100644",
		"--- /dev/null",
		`+++ "b/ignored/\103ODEOWNERS"`,
		"@@ -0,0 +1 @@",
		"+* @attacker",
		"diff --git a/old.txt b/old.txt",
		"deleted file mode 100644",
		"--- a/old.txt",
		"+++ /dev/null",
		"@@ -1 +0,0 @@",
		"-drop me",
		"",
	}, "\n")
	patchFile := filepath.Join(t.TempDir(), "seed.patch")
	if err := os.WriteFile(patchFile, []byte(rawPatch), 0o600); err != nil {
		t.Fatal(err)
	}

	got, err := r.InspectPatch(ctx, base, patchFile)
	if err != nil {
		t.Fatalf("InspectPatch() = %v", err)
	}
	byPath := map[string]PatchFile{}
	for _, f := range got {
		byPath[f.Path] = f
	}
	if link, ok := byPath["ignored/escape"]; !ok || link.Status != 'A' || link.Mode != "120000" || string(link.After) != "/etc/passwd" {
		t.Fatalf("symlink entry = %+v, ok=%v", link, ok)
	}
	if owners, ok := byPath["ignored/CODEOWNERS"]; !ok || owners.Status != 'A' || owners.Mode != "100644" || string(owners.After) != "* @attacker\n" {
		t.Fatalf("CODEOWNERS entry = %+v, ok=%v", owners, ok)
	}
	if del, ok := byPath["old.txt"]; !ok || del.Status != 'D' || len(del.After) != 0 {
		t.Fatalf("deleted entry = %+v, ok=%v", del, ok)
	}

	// Neither the work tree nor the repository's real index was modified.
	if _, err := os.Lstat(filepath.Join(r.WorkTree, "ignored", "escape")); !os.IsNotExist(err) {
		t.Fatalf("InspectPatch touched work tree: %v", err)
	}
	if setupBytes, err := os.ReadFile(filepath.Join(r.WorkTree, "ignored", "setup.txt")); err != nil || string(setupBytes) != "generated by setup\n" {
		t.Fatalf("setup file after InspectPatch = %q, %v", setupBytes, err)
	}
	if changed, err := r.Changed(ctx, base); err != nil || len(changed) != 0 {
		t.Fatalf("Changed() after InspectPatch = %v, %v; want clean index and tree", changed, err)
	}

	// Conflicting patch against base fails cleanly.
	badFile := filepath.Join(t.TempDir(), "conflict.patch")
	badPatch := "diff --git a/old.txt b/old.txt\n--- a/old.txt\n+++ b/old.txt\n@@ -1 +1 @@\n-wrong base\n+new\n"
	if err := os.WriteFile(badFile, []byte(badPatch), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := r.InspectPatch(ctx, base, badFile); err == nil {
		t.Fatal("InspectPatch() succeeded on conflicting patch")
	}

	// Unknown base revision and unwritable parent directory fail cleanly.
	if _, err := r.InspectPatch(ctx, "0000000000000000000000000000000000000000", patchFile); err == nil {
		t.Fatal("InspectPatch() succeeded on unknown base revision")
	}
	missingParent := Repo{WorkTree: r.WorkTree, GitDir: filepath.Join(t.TempDir(), "missing", "git")}
	if _, err := missingParent.InspectPatch(ctx, base, patchFile); err == nil {
		t.Fatal("InspectPatch() succeeded with missing git parent directory")
	}
}

func TestTreeSymlinksResolveRepoSymlinksAndAliases(t *testing.T) {
	t.Parallel()
	if got := ResolveRepoSymlinks(nil); len(got) != 0 {
		t.Fatalf("ResolveRepoSymlinks(nil) = %v, want empty", got)
	}
	if got := AliasesForPath("", nil); len(got) != 0 {
		t.Fatalf("AliasesForPath(empty) = %v, want empty", got)
	}
	if got := AliasesForPath("a.go", nil); len(got) != 1 || got[0] != "a.go" {
		t.Fatalf("AliasesForPath(no mappings) = %v, want [a.go]", got)
	}

	mappings := ResolveRepoSymlinks(map[string]string{
		"docs":      "sub/link",
		"sub/link":  "./../guidance",
		"exact.md":  "guidance/AGENTS.md",
		"root-link": ".",
		"escape":    "../../outside",
		"abs":       "/etc/passwd",
		"loop-a":    "loop-b",
		"loop-b":    "loop-a",
	})
	aliases := AliasesForPath("guidance/AGENTS.md", mappings)
	for _, want := range []string{
		"guidance/AGENTS.md",
		"docs/AGENTS.md",
		"sub/link/AGENTS.md",
		"exact.md",
		"root-link/guidance/AGENTS.md",
	} {
		if !slices.Contains(aliases, want) {
			t.Fatalf("AliasesForPath(guidance/AGENTS.md) = %v, missing %q", aliases, want)
		}
	}

	r, _ := newRepo(t)
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	writeFile(t, filepath.Join(r.WorkTree, "guidance", "AGENTS.md"), "# Guide\n")
	writeFile(t, filepath.Join(r.WorkTree, "guidance", "secret.txt"), "locked\n")
	if err := os.Symlink("guidance", filepath.Join(r.WorkTree, "docs")); err != nil {
		t.Fatal(err)
	}
	mustGit(t, r.WorkTree, "add", "-A")
	mustGit(t, r.WorkTree, "commit", "-q", "-m", "add docs symlink")
	baseSHA, err := r.HeadSHA(ctx)
	if err != nil {
		t.Fatal(err)
	}
	gotLinks, err := r.TreeSymlinks(ctx, "", baseSHA, baseSHA)
	if err != nil {
		t.Fatalf("TreeSymlinks() error = %v", err)
	}
	if len(gotLinks) != 1 || gotLinks[0] != (SymlinkMapping{Link: "docs", Target: "guidance"}) {
		t.Fatalf("TreeSymlinks() = %v, want [{docs guidance}]", gotLinks)
	}

	// VerifyProtectedMerge and VerifyHeldMerge resolve symlink aliases across 2-parent merges.
	mustGit(t, r.WorkTree, "--git-dir="+r.GitDir, "--work-tree="+r.WorkTree, "checkout", "-q", "-b", "branch", baseSHA)
	writeFile(t, filepath.Join(r.WorkTree, "site.txt"), "branch\n")
	mustGit(t, r.WorkTree, "--git-dir="+r.GitDir, "--work-tree="+r.WorkTree, "add", "-A")
	mustGit(t, r.WorkTree, "--git-dir="+r.GitDir, "--work-tree="+r.WorkTree, "commit", "-q", "-m", "branch edit")
	headSHA, err := r.HeadSHA(ctx)
	if err != nil {
		t.Fatal(err)
	}

	mustGit(t, r.WorkTree, "--git-dir="+r.GitDir, "--work-tree="+r.WorkTree, "checkout", "-q", "main")
	writeFile(t, filepath.Join(r.WorkTree, "guidance", "AGENTS.md"), "# Guide\nupstream\n")
	mustGit(t, r.WorkTree, "--git-dir="+r.GitDir, "--work-tree="+r.WorkTree, "add", "-A")
	mustGit(t, r.WorkTree, "--git-dir="+r.GitDir, "--work-tree="+r.WorkTree, "commit", "-q", "-m", "upstream held edit")
	mainSHA, err := r.HeadSHA(ctx)
	if err != nil {
		t.Fatal(err)
	}

	mustGit(t, r.WorkTree, "--git-dir="+r.GitDir, "--work-tree="+r.WorkTree, "checkout", "-q", "--detach", headSHA)
	r.HeldFn = func(p string) bool { return p == "docs/AGENTS.md" }
	protFn := func(p string) bool { return p == "docs/secret.txt" }
	prep, err := r.PrepareMerge(ctx, "", "branch", "main", headSHA, mainSHA, "", protFn)
	if err != nil {
		t.Fatalf("PrepareMerge() error = %v", err)
	}
	heldHits, err := r.VerifyHeldMerge(ctx, headSHA, prep, r.HeldFn)
	if err != nil || len(heldHits) != 0 {
		t.Fatalf("VerifyHeldMerge(clean upstream symlink edit) = %v, %v; want empty", heldHits, err)
	}
	writeFile(t, filepath.Join(r.WorkTree, "guidance", "AGENTS.md"), "# Guide\nagent changed\n")
	heldHits2, err := r.VerifyHeldMerge(ctx, headSHA, prep, r.HeldFn)
	if err != nil || !slices.Contains(heldHits2, "guidance/AGENTS.md") {
		t.Fatalf("VerifyHeldMerge(agent symlink edit) = %v, %v; want [guidance/AGENTS.md]", heldHits2, err)
	}
	writeFile(t, filepath.Join(r.WorkTree, "guidance", "secret.txt"), "tampered\n")
	protHits, err := r.VerifyProtectedMerge(ctx, headSHA, prep, protFn)
	if err != nil || !slices.Contains(protHits, "guidance/secret.txt") {
		t.Fatalf("VerifyProtectedMerge(agent symlink edit) = %v, %v; want [guidance/secret.txt]", protHits, err)
	}

	// Case-folded symlink target matching preserves exact match when foldCase=false and folds when foldCase=true.
	caseLinks := ResolveRepoSymlinksFold(map[string]string{"docs": "Guidance", "sub": "DOCS/inner"}, true)
	if got, ok := AliasesForPathBounded("guidance/inner/guide.md", caseLinks, false); !ok || slices.Contains(got, "docs/inner/guide.md") {
		t.Fatalf("AliasesForPathBounded(foldCase=false) = %v, %v; want case-distinct", got, ok)
	}
	gotFold, okFold := AliasesForPathBounded("guidance/inner/guide.md", caseLinks, true)
	if !okFold || !slices.Contains(gotFold, "docs/inner/guide.md") || !slices.Contains(gotFold, "sub/guide.md") {
		t.Fatalf("AliasesForPathBounded(foldCase=true) = %v, %v; want docs/inner/guide.md and sub/guide.md", gotFold, okFold)
	}

	// Exponential root-alias fan-out hits MaxExpandedAliases and returns complete=false.
	var fanMappings []SymlinkMapping
	for i := range 20 {
		fanMappings = append(fanMappings, SymlinkMapping{Link: "r" + strconv.Itoa(i), Target: "."})
	}
	fanOut, complete := AliasesForPathBounded("a.go", fanMappings, false)
	if complete || len(fanOut) != MaxExpandedAliases {
		t.Fatalf("AliasesForPathBounded(fan-out) len=%d, complete=%v; want %d, false", len(fanOut), complete, MaxExpandedAliases)
	}
	if !wrapAliasMatch(func(string) bool { return false }, fanMappings, false)("a.go") {
		t.Fatal("wrapAliasMatch must fail closed when alias expansion overflows")
	}

	// EscapingSymlinks flags absolute, parent-escaping, and .git-traversing symlinks while ignoring in-repo links.
	escRepo, _ := newRepo(t)
	if err := os.Symlink("../../outside", filepath.Join(escRepo.WorkTree, "escape-rel")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc/hosts", filepath.Join(escRepo.WorkTree, "escape-abs")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(".git/config", filepath.Join(escRepo.WorkTree, "escape-git")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("README.md", filepath.Join(escRepo.WorkTree, "safe-link")); err != nil {
		t.Fatal(err)
	}
	mustGit(t, escRepo.WorkTree, "add", "-A")
	mustGit(t, escRepo.WorkTree, "commit", "-q", "-m", "links")
	escSHA, err := escRepo.HeadSHA(ctx)
	if err != nil {
		t.Fatal(err)
	}
	escaping, err := escRepo.EscapingSymlinks(ctx, "", escSHA)
	if err != nil || !slices.Equal(escaping, []string{"escape-abs", "escape-git", "escape-rel"}) {
		t.Fatalf("EscapingSymlinks() = %v, %v; want [escape-abs escape-git escape-rel]", escaping, err)
	}
	idxEscaping, err := escRepo.EscapingIndexSymlinksFold(ctx, false)
	if err != nil || !slices.Equal(idxEscaping, []string{"escape-abs", "escape-git", "escape-rel"}) {
		t.Fatalf("EscapingIndexSymlinksFold() = %v, %v; want [escape-abs escape-git escape-rel]", idxEscaping, err)
	}
	exactPlusFold := ResolveRepoSymlinksFold(map[string]string{"docs": "DOCS"}, true)
	if len(exactPlusFold) != 1 || exactPlusFold[0] != (SymlinkMapping{Link: "docs", Target: "DOCS"}) {
		t.Fatalf("ResolveRepoSymlinksFold(docs -> DOCS) = %v; want exact mapping preserved", exactPlusFold)
	}
	kelvinAliases, okK := AliasesForPathBounded("K/guide.md", []SymlinkMapping{{Link: "docs", Target: "K"}}, true)
	if !okK || !slices.Contains(kelvinAliases, "docs/guide.md") {
		t.Fatalf("AliasesForPathBounded(Kelvin EqualFold) = %v, %v; want docs/guide.md", kelvinAliases, okK)
	}
	// Case-folded intermediate symlink escape and hop-limit exhaustion are also caught.
	if !escapesRepoRoot("sub/leaf", []string{"EscapeDir"}, map[string]string{"EscapeDir": "../../outside", "sub": "escapedir"}, true, 0) {
		t.Fatal("escapesRepoRoot(foldCase=true) must catch intermediate case-variant escape")
	}
	if !escapesRepoRoot("a", []string{"a", "b"}, map[string]string{"a": "b", "b": "a"}, false, 0) {
		t.Fatal("escapesRepoRoot(cycle exhausting hop limit) must fail closed")
	}
}

func TestTrackedFilesListsSortedTrackedAndIgnoresUntracked(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, _ := newRepo(t)
	writeFile(t, filepath.Join(r.WorkTree, "z.go"), "package main\n")
	writeFile(t, filepath.Join(r.WorkTree, "a", "b.go"), "package a\n")
	writeFile(t, filepath.Join(r.WorkTree, ".gitignore"), "ignored.tmp\n")
	mustGit(t, r.WorkTree, "add", "-A")
	mustGit(t, r.WorkTree, "commit", "-q", "-m", "add tracked files")
	writeFile(t, filepath.Join(r.WorkTree, "untracked.go"), "package main\n")
	writeFile(t, filepath.Join(r.WorkTree, "ignored.tmp"), "ignored\n")

	got, err := r.TrackedFiles(ctx)
	if err != nil {
		t.Fatalf("TrackedFiles() = %v", err)
	}
	want := []string{".github/ci.yml", ".gitignore", "a/b.go", "z.go"}
	if !slices.Equal(got, want) {
		t.Fatalf("TrackedFiles() = %q; want %q", got, want)
	}

	// Missing/corrupt git dir propagates error cleanly.
	bad := Repo{GitDir: filepath.Join(t.TempDir(), "missing"), WorkTree: r.WorkTree}
	if _, err := bad.TrackedFiles(ctx); err == nil {
		t.Fatal("TrackedFiles(missing GitDir) succeeded, want error")
	}
}

func TestTreeFilesAndDiffStat(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, base := newRepo(t)
	writeFile(t, filepath.Join(r.WorkTree, "z.go"), "package main\n")
	writeFile(t, filepath.Join(r.WorkTree, "a", "b.go"), "package a\n")
	if err := os.Symlink("z.go", filepath.Join(r.WorkTree, "link.go")); err != nil {
		t.Fatal(err)
	}
	mustGit(t, r.WorkTree, "add", "-A")
	mustGit(t, r.WorkTree, "commit", "-q", "-m", "add files")
	head, err := r.HeadSHA(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Uncommitted file must not appear in TreeFiles(head).
	writeFile(t, filepath.Join(r.WorkTree, "uncommitted.go"), "package main\n")

	files, err := r.TreeFiles(ctx, head)
	if err != nil {
		t.Fatalf("TreeFiles(head) = %v", err)
	}
	if want := []string{".github/ci.yml", "a/b.go", "z.go"}; !slices.Equal(files, want) {
		t.Fatalf("TreeFiles(head) = %q; want %q", files, want)
	}
	for _, bad := range []string{"", "  ", "--all", "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef"} {
		if _, err := r.TreeFiles(ctx, bad); err == nil {
			t.Errorf("TreeFiles(%q) succeeded, want error", bad)
		}
	}

	stat, err := r.DiffStat(ctx, base, head)
	if err != nil {
		t.Fatalf("DiffStat(base, head) = %v", err)
	}
	if !strings.Contains(stat, "a/b.go") || !strings.Contains(stat, "z.go") {
		t.Fatalf("DiffStat = %q", stat)
	}
	for _, tc := range [][2]string{{"", head}, {"-p", head}, {base, ""}, {base, "--stat"}, {"deadbeefdeadbeefdeadbeefdeadbeefdeadbeef", head}} {
		if _, err := r.DiffStat(ctx, tc[0], tc[1]); err == nil {
			t.Errorf("DiffStat(%q, %q) succeeded, want error", tc[0], tc[1])
		}
	}
}
