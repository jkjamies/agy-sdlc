package workspace

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/gitx"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

func TestParsePatchAndStaticSeedInspection(t *testing.T) {
	t.Parallel()
	w := &Workspace{Config: repoconfig.Config{Name: "demo", ProtectedPaths: []string{".github/"}}}
	for name, raw := range map[string]string{
		"empty":             "",
		"non-git unified":   "--- a/site.txt\n+++ b/site.txt\n@@ -0,0 +1 @@\n+hi\n",
		"traversal":         "diff --git a/../evil b/../evil\nnew file mode 100644\n--- /dev/null\n+++ b/../evil\n@@ -0,0 +1 @@\n+hi\n",
		"git dir":           "diff --git a/.git/config b/.git/config\n--- a/.git/config\n+++ b/.git/config\n@@ -1 +1 @@\n-a\n+b\n",
		"control char":      "diff --git a/bad\x7fname b/bad\x7fname\nnew file mode 100644\n",
		"submodule":         "diff --git a/sub b/sub\nnew file mode 160000\n@@ -0,0 +1 @@\n+Subproject commit 1111111111111111111111111111111111111111\n",
		"bad mode":          "diff --git a/site.txt b/site.txt\nnew file mode 100666\n",
		"old link kept":     "diff --git a/link b/link\nold mode 120000\n--- a/link\n+++ b/link\n@@ -1 +1 @@\n-old\n+new\n",
		"binary unverified": "diff --git a/icon.png b/icon.png\nnew file mode 100644\nGIT binary patch\nliteral 4\nLcmZQzU<>g900031\n",
		"bad escape":        "diff --git \"a/bad\\9\" \"b/bad\\9\"\nnew file mode 100644\n",
		"unclosed quote":    "diff --git \"a/bad b/bad\nnew file mode 100644\n",
		"backslash":         "diff --git \"a/win\\\\path\" \"b/win\\\\path\"\nnew file mode 100644\n",
		"bad hunk":          "diff --git a/site.txt b/site.txt\n--- a/site.txt\n+++ b/site.txt\n@@ -1 +1 @@\ncorrupt line\n",
		"incomplete eof":    "diff --git a/site.txt b/site.txt\n--- a/site.txt\n+++ b/site.txt\n@@ -1,2 +1,2 @@\n-a\n+b\n",
		"incomplete hunk":   "diff --git a/site.txt b/site.txt\n--- a/site.txt\n+++ b/site.txt\n@@ -1,2 +1,2 @@\n-a\n+b\n@@ -5 +5 @@\n-c\n+d\n",
		"incomplete sec":    "diff --git a/a.txt b/a.txt\n--- a/a.txt\n+++ b/a.txt\n@@ -1,2 +1,2 @@\n-a\n+b\ndiff --git a/b.txt b/b.txt\n--- a/b.txt\n+++ b/b.txt\n@@ -1 +1 @@\n-x\n+y\n",
		"extra hunk line":   "diff --git a/site.txt b/site.txt\n--- a/site.txt\n+++ b/site.txt\n@@ -1 +1 @@\n-a\n+b\n+c\n",
		"bad hunk header":   "diff --git a/site.txt b/site.txt\n--- a/site.txt\n+++ b/site.txt\n@@ broken @@\n-a\n+b\n",
	} {
		w.Seed = Checkpoint{Patch: []byte(raw)}
		if v := w.InspectSeedStatic(context.Background(), false); v.Problem == "" {
			t.Fatalf("InspectSeedStatic(%s) accepted unsafe patch", name)
		}
	}
	for name, raw := range map[string]string{
		"quoted first":  "diff --git \"a/tab\\tname.txt\" b/renamed.txt\nsimilarity index 100%\nrename from \"tab\\tname.txt\"\nrename to renamed.txt\n",
		"quoted second": "diff --git a/plain.txt \"b/space \\\"quote\\\" caf\\303\\251.txt\"\ncopy from plain.txt\ncopy to \"space \\\"quote\\\" caf\\303\\251.txt\"\nold mode 100644\nnew mode 100755\n",
		"deleted":       "diff --git a/gone.txt b/gone.txt\ndeleted file mode 100644\n--- a/gone.txt\t2026-01-01\n+++ /dev/null\n@@ -1,2 +0,0 @@\n-line1\n-line2\n\\ No newline at end of file\n",
		"no eof lf":     "diff --git a/site.txt b/site.txt\n--- a/site.txt\n+++ b/site.txt\n@@ -1 +1 @@\n ctx\n\\ No newline at end of file\n@@ -2 +2 @@\n-old\n+new\n\\ No newline at end of file\n",
	} {
		w.Seed = Checkpoint{Patch: []byte(raw)}
		if v := w.InspectSeedStatic(context.Background(), false); v.Problem != "" || len(v.Creds) != 0 {
			t.Fatalf("InspectSeedStatic(%s) = %+v", name, v)
		}
	}
	if dec, rem, err := takeQuotedGitToken(`"a\a\b\f\n\r\t\v\"\\\101" tail`); err != nil || dec != "a\a\b\f\n\r\t\v\"\\A" || rem != " tail" {
		t.Fatalf("takeQuotedGitToken() = (%q, %q, %v)", dec, rem, err)
	}
	if _, _, err := takeQuotedGitToken("unquoted"); err == nil {
		t.Fatal("takeQuotedGitToken accepted unquoted token")
	}
	for name, rest := range map[string]string{
		"quoted1 missing space": `"a/one"`,
		"quoted2 trailing junk": `"a/one" "b/two" extra`,
		"quoted1 unquoted b\\":  `"a/one" b/two\three`,
		"quoted1 missing b/":    `"a/one" c/two`,
		"quoted2 no space":      `a/one"b/two"`,
		"quoted2 tok1 quote":    `a/o\ne "b/two"`,
		"quoted2 missing a/":    `x/one "b/two"`,
		"unquoted missing a/":   `x/one b/two`,
	} {
		if _, _, _, perr := parseDiffGitPaths(rest); perr == nil {
			t.Fatalf("parseDiffGitPaths(%s) succeeded", name)
		}
	}
	if _, _, amb, perr := parseDiffGitPaths("a/one b/two b/three"); perr != nil || !amb {
		t.Fatalf("parseDiffGitPaths(ambiguous) = (%v, %v); want ambiguous", amb, perr)
	}
	for name, spec := range map[string]string{
		"quoted trailing junk": `"a/one" extra`,
		"unquoted backslash":   `a/one\two`,
		"wrong prefix":         `c/one`,
	} {
		if _, perr := parseHeaderPath(spec, "a/"); perr == nil {
			t.Fatalf("parseHeaderPath(%s) succeeded", name)
		}
	}
	if got := string(trimToLineStart([]byte("part\nfull line\n"))); got != "full line\n" {
		t.Fatalf("trimToLineStart(with newline) = %q", got)
	}
	if got := string(trimToLineStart([]byte("single line"))); got != "single line" {
		t.Fatalf("trimToLineStart(no newline) = %q", got)
	}
	subVerdict := w.InspectSeedWithStagedAt(context.Background(), "", []gitx.PatchFile{
		{Status: 'A', OldMode: "000000", Mode: "160000", Path: "vendor/sub"},
	})
	if !strings.Contains(subVerdict.Problem, "submodules") {
		t.Fatalf("InspectSeedWithStagedAt(submodule) = %+v", subVerdict)
	}
	stageTmp := t.TempDir()
	stageOut := filepath.Join(stageTmp, "out.stage")
	finalOut := filepath.Join(stageTmp, "out")
	prevOut := filepath.Join(stageTmp, "out.prev")
	if merr := os.MkdirAll(stageOut, 0o700); merr != nil {
		t.Fatal(merr)
	}
	if werr := os.WriteFile(filepath.Join(stageOut, "result.json"), []byte("{}\n"), 0o600); werr != nil {
		t.Fatal(werr)
	}
	if cerr := CommitCheckpointDir(stageOut, finalOut, prevOut); cerr != nil {
		t.Fatalf("CommitCheckpointDir(no prior out) = %v", cerr)
	}
	if cerr := CommitCheckpointDir(filepath.Join(stageTmp, "missing.stage"), finalOut, prevOut); cerr == nil {
		t.Fatal("CommitCheckpointDir succeeded with missing stage dir")
	}
	if _, serr := os.Stat(filepath.Join(finalOut, "result.json")); serr != nil {
		t.Fatalf("CommitCheckpointDir failed to restore finalOut: %v", serr)
	}
}

func TestApplySeedMergeAndEnsureSeedVerdict(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ly := layout.Layout{Work: t.TempDir(), State: t.TempDir()}
	p := ly.For("seed-1")
	if err := os.MkdirAll(p.Checkout, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(p.State, 0o700); err != nil {
		t.Fatal(err)
	}
	repo := gitx.Repo{GitDir: p.GitDir, WorkTree: p.Checkout}
	runTestGit(t, repo, "2026-10-13T12:00:00Z", "init", "-q", "-b", "main")
	fixtureTok := "ghp_" + strings.Repeat("f", 36)
	writeFile(t, p.Checkout, "site.txt", "hi\n")
	writeFile(t, p.Checkout, ".github/workflows/check.yml", "on: pull_request\n")
	writeFile(t, p.Checkout, "fixture.txt", "key="+fixtureTok+"\nold=1\n")
	writeFile(t, p.Checkout, "kept_fixture.txt", "key="+fixtureTok+"\nkeep=1\n")
	runTestGit(t, repo, "2026-10-13T12:00:00Z", "add", "-A")
	runTestGit(t, repo, "2026-10-13T12:00:00Z", "commit", "-q", "-m", "root")
	seedBase, err := repo.HeadSHA(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(filepath.Join(p.Checkout, "fixture.txt"))
	runTestGit(t, repo, "2026-10-13T12:15:00Z", "add", "-A")
	runTestGit(t, repo, "2026-10-13T12:15:00Z", "commit", "-q", "-m", "advance")
	curBase, err := repo.HeadSHA(ctx)
	if err != nil {
		t.Fatal(err)
	}

	cfg := repoconfig.Config{Name: "demo", ProtectedPaths: []string{".github/"}}
	awsTok := "AKIA" + strings.Repeat("W", 16)
	for _, tc := range []struct {
		name  string
		patch string
		want  string
	}{
		{
			name:  "bad hunk with credential",
			patch: "diff --git a/site.txt b/site.txt\n--- a/site.txt\n+++ b/site.txt\n@@ -1 +1 @@\n-missing\n+tok=" + awsTok + "\n",
			want:  "what looks like a credential",
		},
		{
			name:  "bad hunk touching protected path",
			patch: "diff --git a/.github/workflows/check.yml b/.github/workflows/check.yml\n--- a/.github/workflows/check.yml\n+++ b/.github/workflows/check.yml\n@@ -1 +1 @@\n-missing\n+on: push\n",
			want:  "touches protected paths",
		},
		{
			name:  "valid hunk touching protected path",
			patch: "diff --git a/.github/workflows/check.yml b/.github/workflows/check.yml\n--- a/.github/workflows/check.yml\n+++ b/.github/workflows/check.yml\n@@ -1 +1 @@\n-on: pull_request\n+on: push\n",
			want:  "touches protected paths",
		},
	} {
		w := &Workspace{
			Task:    task.Task{ID: "seed-1", BaseRef: "main"},
			Config:  cfg,
			Paths:   p,
			Repo:    repo,
			BaseSHA: curBase,
			Seed:    Checkpoint{Patch: []byte(tc.patch), BaseSHA: seedBase},
		}
		tmp, werr := WriteTempPatch(p.State, w.Seed.Patch)
		if werr != nil {
			t.Fatal(werr)
		}
		stop := w.ApplySeedMerge(ctx, "main", tmp)
		_ = os.Remove(tmp)
		if stop == nil || stop.Outcome != task.NeedsHuman || !strings.Contains(stop.Reason, tc.want) {
			t.Fatalf("%s: ApplySeedMerge = %+v, want %q", tc.name, stop, tc.want)
		}
	}

	// VerifyAppliedSeedTree: secret, symlink, moved HEAD.
	wCheck := &Workspace{Task: task.Task{ID: "seed-1", BaseRef: "main"}, Config: cfg, Paths: p, Repo: repo, BaseSHA: curBase}
	writeFile(t, p.Checkout, "secret.txt", "key="+awsTok+"\n")
	if found, err := wCheck.SecretsAgainstSeed(ctx, []string{"missing.txt", "secret.txt"}, seedBase); err != nil || len(found) != 1 {
		t.Fatalf("SecretsAgainstSeed = %v, %v", found, err)
	}
	if stop := wCheck.VerifyAppliedSeedTree(ctx, []string{"secret.txt"}, seedBase); stop == nil || !strings.Contains(stop.Reason, "what looks like a credential") {
		t.Fatalf("VerifyAppliedSeedTree(secret) = %+v", stop)
	}
	_ = os.Remove(filepath.Join(p.Checkout, "secret.txt"))
	if err := os.Symlink("/etc/hosts", filepath.Join(p.Checkout, "bad-link")); err != nil {
		t.Fatal(err)
	}
	if stop := wCheck.VerifyAppliedSeedTree(ctx, []string{"bad-link"}, seedBase); stop == nil || !strings.Contains(stop.Reason, "adds symlinks") {
		t.Fatalf("VerifyAppliedSeedTree(symlink) = %+v", stop)
	}
	_ = os.Remove(filepath.Join(p.Checkout, "bad-link"))
	wMoved := &Workspace{Task: task.Task{ID: "seed-1", BaseRef: "main"}, Config: cfg, Paths: p, Repo: repo, BaseSHA: seedBase}
	if stop := wMoved.VerifyAppliedSeedTree(ctx, nil, seedBase); stop == nil || !strings.Contains(stop.Reason, "moved HEAD") {
		t.Fatalf("VerifyAppliedSeedTree(moved HEAD) = %+v", stop)
	}

	// EnsureSeedVerdict slow fetch isolation.
	slowFetch := func(fctx context.Context, _, _, _, _ string) error {
		<-fctx.Done()
		return fctx.Err()
	}
	keptPatch := "diff --git a/kept_fixture.txt b/kept_fixture.txt\n--- a/kept_fixture.txt\n+++ b/kept_fixture.txt\n@@ -1,2 +1,2 @@\n key=" + fixtureTok + "\n-keep=1\n+keep=2\n"
	wSlowClean := &Workspace{
		Task:             task.Task{ID: "seed-1", BaseRef: "main"},
		Config:           cfg,
		Paths:            p,
		Repo:             repo,
		BaseSHA:          curBase,
		Seed:             Checkpoint{Patch: []byte(keptPatch), BaseSHA: seedBase},
		SeedFetchTimeout: 20 * time.Millisecond,
		FetchSeedFn:      slowFetch,
	}
	if v := wSlowClean.EnsureSeedVerdict(); len(v.Creds) != 0 || v.Problem != "" || v.Unverified {
		t.Fatalf("EnsureSeedVerdict(clean) = %+v", v)
	}
	addedCredPatch := "diff --git a/fixture.txt b/fixture.txt\n--- a/fixture.txt\n+++ b/fixture.txt\n@@ -1 +1 @@\n-old=1\n+tok=" + awsTok + "\n"
	wSlowAdded := &Workspace{
		Task:             task.Task{ID: "seed-1", BaseRef: "main"},
		Config:           cfg,
		Paths:            p,
		Repo:             repo,
		BaseSHA:          curBase,
		Seed:             Checkpoint{Patch: []byte(addedCredPatch), BaseSHA: seedBase},
		SeedFetchTimeout: 20 * time.Millisecond,
		FetchSeedFn:      slowFetch,
	}
	if v := wSlowAdded.EnsureSeedVerdict(); len(v.Creds) == 0 || v.Unverified {
		t.Fatalf("EnsureSeedVerdict(added cred) = %+v", v)
	}
}

func TestApplySeedDoesNotReuseVerifiedPatchWhenSetupMutatedTree(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ly := layout.Layout{Work: t.TempDir(), State: t.TempDir()}
	p := ly.For("seed-setup")
	if err := os.MkdirAll(p.Checkout, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(p.State, 0o700); err != nil {
		t.Fatal(err)
	}
	repo := gitx.Repo{GitDir: p.GitDir, WorkTree: p.Checkout}
	runTestGit(t, repo, "2026-10-13T12:00:00Z", "init", "-q", "-b", "main")
	writeFile(t, p.Checkout, "site.txt", "hi\n")
	writeFile(t, p.Checkout, "lockfile.txt", "v1\n")
	runTestGit(t, repo, "2026-10-13T12:00:00Z", "add", "-A")
	runTestGit(t, repo, "2026-10-13T12:00:00Z", "commit", "-q", "-m", "root")
	baseSHA, err := repo.HeadSHA(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// Produce exact seed patch for site.txt, then restore clean checkout.
	writeFile(t, p.Checkout, "site.txt", "hello\n")
	seedPatch, _, err := repo.Patch(ctx, baseSHA)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, p.Checkout, "site.txt", "hi\n")

	// 1. Clean checkout with exact match returns verified patch.
	wExact := &Workspace{
		Task:    task.Task{ID: "seed-setup", BaseRef: "main"},
		Config:  repoconfig.Config{Name: "demo"},
		Paths:   p,
		Repo:    repo,
		BaseSHA: baseSHA,
		Seed:    Checkpoint{Patch: seedPatch, BaseSHA: baseSHA, PatchVerified: true},
	}
	gotPatch, gotFiles, stop := wExact.ApplySeed(ctx, "main")
	if stop != nil || !bytes.Equal(gotPatch, seedPatch) || len(gotFiles) != 1 || !wExact.Seed.PatchVerified {
		t.Fatalf("ApplySeed(exact) = len:%d files:%v stop:%+v verified:%v", len(gotPatch), gotFiles, stop, wExact.Seed.PatchVerified)
	}

	// 2. Setup-induced tracked edit makes repacked patch differ -> must not reuse as verified.
	writeFile(t, p.Checkout, "site.txt", "hi\n")
	writeFile(t, p.Checkout, "lockfile.txt", "setup-changed\n")
	wSetup := &Workspace{
		Task:    task.Task{ID: "seed-setup", BaseRef: "main"},
		Config:  repoconfig.Config{Name: "demo"},
		Paths:   p,
		Repo:    repo,
		BaseSHA: baseSHA,
		Seed:    Checkpoint{Patch: seedPatch, BaseSHA: baseSHA, PatchVerified: true},
	}
	gotPatch, gotFiles, stop = wSetup.ApplySeed(ctx, "main")
	if stop != nil || gotPatch != nil || gotFiles != nil || wSetup.Seed.PatchVerified {
		t.Fatalf("ApplySeed(setup-modified) = len:%d files:%v stop:%+v verified:%v; want unverified nil", len(gotPatch), gotFiles, stop, wSetup.Seed.PatchVerified)
	}
}

func TestSeedVerdictAndStaticHelpers(t *testing.T) {
	t.Parallel()
	if stop := seedVerdictOutcome(SeedVerdict{Problem: "unverified", Unverified: true}, true); stop != nil {
		t.Fatalf("seedVerdictOutcome(ignoreUnverified=true) = %+v; want nil", stop)
	}
	if stop := seedVerdictOutcome(SeedVerdict{Problem: "unverified", Unverified: true}, false); stop == nil || stop.Outcome != task.NeedsHuman || stop.Reason != "unverified" {
		t.Fatalf("seedVerdictOutcome(ignoreUnverified=false) = %+v", stop)
	}
	if stop := seedVerdictOutcome(SeedVerdict{Creds: []string{"a.txt (rule)"}, Problem: "other", Unverified: true}, true); stop == nil || !strings.Contains(stop.Reason, "a.txt (rule)") {
		t.Fatalf("seedVerdictOutcome(creds) = %+v", stop)
	}
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	if stop := canceledSeedOutcome(cctx); stop == nil || stop.Outcome != task.Failed || !strings.HasPrefix(stop.Reason, "canceled: ") {
		t.Fatalf("canceledSeedOutcome(canceled) = %+v", stop)
	}
	if stop := canceledSeedOutcome(context.Background()); stop != nil {
		t.Fatalf("canceledSeedOutcome(active) = %+v; want nil", stop)
	}

	noProtected := func([]string) []string { return nil }
	vUnverified := buildStaticSeedVerdict(staticFindings{unverifiedCtx: []string{"a.txt"}}, "", false, true, false, noProtected)
	if !vUnverified.Checked || !vUnverified.Unverified || !strings.Contains(vUnverified.Problem, "context lines") {
		t.Fatalf("buildStaticSeedVerdict(unverifiedCtx) = %+v", vUnverified)
	}
	vStaged := resolveStagedSeedVerdict(SeedVerdict{Checked: true, Unverified: true}, stagedFindings{blobReadFailed: true, unverifiedStaged: []string{"b.txt"}}, noProtected)
	if !vStaged.Unverified || !strings.Contains(vStaged.Problem, "b.txt") {
		t.Fatalf("resolveStagedSeedVerdict(unverifiedStaged) = %+v", vStaged)
	}

	var prior secretscan.Baseline
	synth := strings.Join([]string{"AK", "IA", strings.Repeat("Z", 16)}, "")
	sec := PatchSection{ContextHunk: []byte("key=" + synth + "\n")}
	rules, unverifiedCtx := inspectStaticSection(sec, nil, false, &prior)
	if len(rules) != 0 || !unverifiedCtx {
		t.Fatalf("inspectStaticSection(unverified ctx) = (%v, %v); want ([], true)", rules, unverifiedCtx)
	}
	if got := formatSecretFinding("a.txt", []string{"r1", "r2"}); got != "a.txt (r1, r2)" {
		t.Fatalf("formatSecretFinding = %q", got)
	}
}

func TestSeedDiagnosticsScrubPaths(t *testing.T) {
	t.Parallel()
	tok := strings.Join([]string{"gh", "p_", strings.Repeat("a", 36)}, "")
	credPath := "dir/" + tok
	ctrlPath := "dir/bad\nname\t\r\x7f\u2028"
	escapedCtrl := `dir/bad\nname\t\r\x7f\u2028`

	wantScrubbed := escapedCtrl + ", withheld (GitHub token), withheld (GitHub token)"
	if got := ScrubPaths([]string{ctrlPath, credPath, credPath + "\n@evil"}); got != wantScrubbed {
		t.Fatalf("ScrubPaths = %q, want %q", got, wantScrubbed)
	}

	assertScrubbed := func(t *testing.T, msg string) {
		t.Helper()
		if !strings.Contains(msg, escapedCtrl) || !strings.Contains(msg, "withheld (GitHub token)") {
			t.Fatalf("diagnostic %q missing scrubbed path", msg)
		}
		if strings.ContainsAny(msg, "\n\r\t\x7f\u2028") || strings.Contains(msg, tok) {
			t.Fatalf("diagnostic %q leaked raw control char or credential", msg)
		}
	}

	ctx := context.Background()
	ly := layout.Layout{Work: t.TempDir(), State: t.TempDir()}
	p := ly.For("seed-scrub")
	if err := os.MkdirAll(p.Checkout, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(p.State, 0o700); err != nil {
		t.Fatal(err)
	}
	repo := gitx.Repo{GitDir: p.GitDir, WorkTree: p.Checkout}
	runTestGit(t, repo, "2026-10-13T12:00:00Z", "init", "-q", "-b", "main")
	writeFile(t, p.Checkout, "site.txt", "hi\n")
	runTestGit(t, repo, "2026-10-13T12:00:00Z", "add", "-A")
	runTestGit(t, repo, "2026-10-13T12:00:00Z", "commit", "-q", "-m", "root")
	baseSHA, err := repo.HeadSHA(ctx)
	if err != nil {
		t.Fatal(err)
	}
	w := &Workspace{
		Task:           task.Task{ID: "seed-scrub", BaseRef: "main"},
		Paths:          p,
		Repo:           repo,
		BaseSHA:        baseSHA,
		InspectTreeFn:  func(context.Context) ([]string, []string, error) { return nil, nil, nil },
		FindSymlinksFn: func([]string) []string { return []string{ctrlPath, credPath} },
	}
	stop := w.VerifyAppliedSeedTree(ctx, nil, baseSHA)
	if stop == nil || stop.Outcome != task.NeedsHuman || !strings.Contains(stop.Reason, "adds symlinks") {
		t.Fatalf("VerifyAppliedSeedTree(symlinks) = %+v", stop)
	}
	assertScrubbed(t, stop.Reason)

	noProtected := func([]string) []string { return nil }
	for _, tc := range []struct {
		name string
		got  SeedVerdict
		want string
	}{
		{
			name: "staged_links",
			got:  resolveStagedSeedVerdict(SeedVerdict{Checked: true}, stagedFindings{links: []string{ctrlPath, credPath}}, noProtected),
			want: "adds symlinks",
		},
		{
			name: "staged_submodules",
			got:  resolveStagedSeedVerdict(SeedVerdict{Checked: true}, stagedFindings{submodules: []string{ctrlPath, credPath}}, noProtected),
			want: "touches submodules",
		},
		{
			name: "staged_unverified",
			got:  resolveStagedSeedVerdict(SeedVerdict{Checked: true}, stagedFindings{blobReadFailed: true, unverifiedStaged: []string{ctrlPath, credPath}}, noProtected),
			want: "could not be verified",
		},
		{
			name: "static_links",
			got:  buildStaticSeedVerdict(staticFindings{links: []string{ctrlPath, credPath}}, "base", false, false, false, noProtected),
			want: "adds symlinks",
		},
		{
			name: "static_submodules",
			got:  buildStaticSeedVerdict(staticFindings{submodules: []string{ctrlPath, credPath}}, "base", false, false, false, noProtected),
			want: "touches submodules",
		},
		{
			name: "static_binary",
			got:  buildStaticSeedVerdict(staticFindings{binary: []string{ctrlPath, credPath}}, "base", false, false, false, noProtected),
			want: "binary hunks",
		},
		{
			name: "static_unverified_ctx",
			got:  buildStaticSeedVerdict(staticFindings{unverifiedCtx: []string{ctrlPath, credPath}}, "", false, true, false, noProtected),
			want: "context lines",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !strings.Contains(tc.got.Problem, tc.want) {
				t.Fatalf("%s Problem = %q, want %q", tc.name, tc.got.Problem, tc.want)
			}
			assertScrubbed(t, tc.got.Problem)
		})
	}
}
