package run

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/gitx"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

func TestProtectedPathStopsTheRun(t *testing.T) {
	t.Parallel()
	agent := &fakeAgent{t: t, steps: []step{{edit: write(".github/workflows/check.yml", "on: push\n"), outcome: "done"}}}
	res, _ := execute(t, agent, &fakeReviewer{}, checkScript{})
	if res.Outcome != task.NeedsHuman || !strings.Contains(res.Reason, ".github/workflows/check.yml") || res.ReviewsUsed != 0 {
		t.Fatalf("result = %+v", res)
	}
}

// The checks run code the agent may have changed. If that code writes into a
// protected path, the task must not come out ready for a PR.
func TestCheckThatWritesAProtectedPathIsCaught(t *testing.T) {
	t.Parallel()
	agent := &fakeAgent{t: t, steps: []step{{edit: write("site.txt", "hello\n"), outcome: "done"}}}
	cs := checkScript{effect: map[string]func(t *testing.T, dir string){"build": write(".github/workflows/evil.yml", "on: push\n")}}
	res, _ := execute(t, agent, &fakeReviewer{results: []string{clean}}, cs)
	if res.Outcome != task.NeedsHuman || !strings.Contains(res.Reason, "running the checks changed protected paths") || res.ReviewsUsed != 0 {
		t.Fatalf("result = %+v", res)
	}
}

// A .gitignore can hide files from git, but not from the on-disk fingerprint.
func TestIgnoredProtectedFileIsCaught(t *testing.T) {
	t.Parallel()
	hide := both(write(".github/.gitignore", "*\n"), write(".github/workflows/evil.yml", "on: push\n"), write("site.txt", "hello\n"))
	agent := &fakeAgent{t: t, steps: []step{{edit: hide, outcome: "done"}}}
	res, _ := execute(t, agent, &fakeReviewer{}, checkScript{})
	if res.Outcome != task.NeedsHuman || !strings.Contains(res.Reason, ".github/workflows/evil.yml") {
		t.Fatalf("result = %+v", res)
	}
}

func TestCommittingAgentIsCaught(t *testing.T) {
	t.Parallel()
	commit := func(t *testing.T, dir string) {
		write("site.txt", "hello\n")(t, dir)
		for _, args := range [][]string{{"add", "-A"}, {"commit", "-q", "-m", "x"}} {
			if err := runTestGit(t.Context(), dir, "", append([]string{"-C", dir}, args...)...); err != nil {
				t.Fatal(err)
			}
		}
	}
	agent := &fakeAgent{t: t, steps: []step{{edit: commit, outcome: "done"}}}
	res, _ := execute(t, agent, &fakeReviewer{}, checkScript{})
	if res.Outcome != task.NeedsHuman || !strings.Contains(res.Reason, "moved HEAD") || res.ReviewsUsed != 0 {
		t.Fatalf("result = %+v", res)
	}
}

func TestWithCodeRabbitOffTheSafetyStopsHold(t *testing.T) {
	t.Parallel()
	token := "ghs_" + strings.Repeat("Ab1", 12)
	for name, edit := range map[string]func(t *testing.T, dir string){
		"a credential":     write("src/config.ts", "export const t = '"+token+"'\n"),
		"a protected path": write(".github/workflows/x.yml", "on: push\n"),
		"a symlink": func(t *testing.T, dir string) {
			if err := os.Symlink("/etc/hosts", filepath.Join(dir, "hosts")); err != nil {
				t.Fatal(err)
			}
		},
	} {
		agent := &fakeAgent{t: t, steps: []step{
			{edit: edit, outcome: "done"},
			{outcome: "done"},
			{outcome: "done"},
		}}
		res, _ := executeOff(t, newTask(), agent, &fakeReviewer{})
		if res.Outcome != task.NeedsHuman || strings.Contains(res.Reason, token) {
			t.Errorf("%s: result = %s (%s); it stops for a person, as with the review on", name, res.Outcome, res.Reason)
		}
	}
}

func TestAgentCannotTuneTheReviewer(t *testing.T) {
	t.Parallel()
	// Tracked .coderabbit.yml edits are marked Unreviewed (with ProtectedFiles
	// recorded so publish holds the draft PR with needs-human) because the CLI
	// reads its configuration from the working tree, whereas tracked AGENTS.md
	// edits stay ReadyForPR with ProtectedFiles, and a .gitignore-hidden
	// .coderabbit.yml edit is hard-blocked before review.
	tracked := &fakeAgent{t: t, steps: []step{{edit: both(write(".coderabbit.yml", "reviews:\n  profile: assertive\n"), write("site.txt", "hello\n")), outcome: "done"}}}
	resTracked, _ := execute(t, tracked, &fakeReviewer{results: []string{clean}}, checkScript{})
	if resTracked.Outcome != task.Unreviewed || resTracked.ReviewsUsed != 0 || !slices.Equal(resTracked.ProtectedFiles, []string{".coderabbit.yml"}) {
		t.Fatalf("tracked .coderabbit.yml result = %+v; want Unreviewed with ReviewsUsed=0 and ProtectedFiles=[.coderabbit.yml]", resTracked)
	}

	trackedDoc := &fakeAgent{t: t, steps: []step{{edit: both(write("AGENTS.md", "# Updated instructions\n"), write("site.txt", "hello\n")), outcome: "done"}}}
	resDoc, _ := execute(t, trackedDoc, &fakeReviewer{results: []string{clean}}, checkScript{})
	if resDoc.Outcome != task.ReadyForPR || !slices.Equal(resDoc.ProtectedFiles, []string{"AGENTS.md"}) {
		t.Fatalf("tracked AGENTS.md result = %+v; want ReadyForPR with ProtectedFiles=[AGENTS.md]", resDoc)
	}

	hidden := &fakeAgent{t: t, steps: []step{{edit: both(
		write(".gitignore", ".coderabbit.yml\n"),
		write(".coderabbit.yml", "reviews:\n  path_filters: [\"!**\"]\n"),
		write("site.txt", "hello\n"),
	), outcome: "done"}}}
	resHidden, _ := execute(t, hidden, &fakeReviewer{results: []string{clean}}, checkScript{})
	if resHidden.Outcome != task.NeedsHuman || !strings.Contains(resHidden.Reason, ".coderabbit.yml") || resHidden.ReviewsUsed != 0 {
		t.Fatalf("hidden .coderabbit.yml result = %+v", resHidden)
	}
}

func TestContinueValidatesIgnoredPatchPathsWhileKeepingSetupChanges(t *testing.T) {
	t.Parallel()
	contTask := newTask()
	contTask.Resume = true
	scopedResult, err := json.Marshal(task.Result{
		TaskID:  contTask.ID,
		Repo:    contTask.Repo,
		Ticket:  contTask.Ticket,
		Outcome: task.NeedsHuman,
		Reason:  "stopped",
		Patch:   "change.patch",
	})
	if err != nil {
		t.Fatal(err)
	}

	makeIgnoredBaseDeps := func(t *testing.T, ag *fakeAgent, rev *fakeReviewer) Deps {
		t.Helper()
		cs := checkScript{effect: map[string]func(t *testing.T, dir string){
			"setup": func(t *testing.T, dir string) {
				t.Helper()
				write("ignored/setup.txt", "from setup\n")(t, dir)
				if merr := os.MkdirAll(filepath.Join(dir, "node_modules", ".bin"), 0o755); merr != nil {
					t.Fatal(merr)
				}
				if lerr := os.Symlink("../tool.js", filepath.Join(dir, "node_modules", ".bin", "tool")); lerr != nil {
					t.Fatal(lerr)
				}
			},
		}}
		d := newDeps(t, ag, rev, cs)
		origClone := d.Clone
		d.Clone = func(ctx context.Context, url, branch string, repo gitx.Repo) error {
			if cerr := origClone(ctx, url, branch, repo); cerr != nil {
				return cerr
			}
			write(".gitignore", "ignored/\nnode_modules/\n")(t, repo.WorkTree)
			for _, args := range [][]string{{"add", "-A"}, {"commit", "-q", "-m", "gitignore"}} {
				if gerr := runTestGitRepo(ctx, repo, "", args...); gerr != nil {
					return gerr
				}
			}
			return nil
		}
		return d
	}

	cfg := config()
	cfg.Setup = []repoconfig.Command{{"setup"}}

	// 1. Saved patch adding a symlink at a gitignored path is refused before agy runs.
	idle := &fakeAgent{t: t}
	layoutLink := layout.Layout{Work: t.TempDir(), State: t.TempDir()}
	outLink := layoutLink.For(contTask.ID).Out
	if err := os.MkdirAll(outLink, 0o700); err != nil {
		t.Fatal(err)
	}
	ignoredLinkPatch := "diff --git a/ignored/escape b/ignored/escape\nnew file mode 120000\n--- /dev/null\n+++ b/ignored/escape\n@@ -0,0 +1 @@\n+/etc/passwd\n\\ No newline at end of file\n"
	if err := os.WriteFile(filepath.Join(outLink, "change.patch"), []byte(ignoredLinkPatch), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outLink, "result.json"), scopedResult, 0o600); err != nil {
		t.Fatal(err)
	}
	resLink, err := Execute(context.Background(), contTask, cfg, layoutLink, makeIgnoredBaseDeps(t, idle, &fakeReviewer{}))
	if err != nil || resLink.Outcome != task.NeedsHuman || resLink.Patch != "" || !strings.Contains(resLink.Reason, "saved patch adds symlinks") || !strings.Contains(resLink.Reason, "ignored/escape") || len(idle.prompts) != 0 {
		t.Fatalf("ignored symlink checkpoint = %+v, %v, calls = %d", resLink, err, len(idle.prompts))
	}

	// 2. Saved patch adding an ignored **/CODEOWNERS path (including C-quoted octal) is refused before agy runs.
	layoutOwners := layout.Layout{Work: t.TempDir(), State: t.TempDir()}
	outOwners := layoutOwners.For(contTask.ID).Out
	if err := os.MkdirAll(outOwners, 0o700); err != nil {
		t.Fatal(err)
	}
	ignoredOwnersPatch := "diff --git \"a/ignored/\\103ODEOWNERS\" \"b/ignored/\\103ODEOWNERS\"\nnew file mode 100644\n--- /dev/null\n+++ \"b/ignored/\\103ODEOWNERS\"\n@@ -0,0 +1 @@\n+* @attacker\n"
	if err := os.WriteFile(filepath.Join(outOwners, "change.patch"), []byte(ignoredOwnersPatch), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outOwners, "result.json"), scopedResult, 0o600); err != nil {
		t.Fatal(err)
	}
	resOwners, err := Execute(context.Background(), contTask, cfg, layoutOwners, makeIgnoredBaseDeps(t, idle, &fakeReviewer{}))
	if err != nil || resOwners.Outcome != task.NeedsHuman || resOwners.Patch != "" || !strings.Contains(resOwners.Reason, "saved patch touches protected paths: ignored/CODEOWNERS") || len(idle.prompts) != 0 {
		t.Fatalf("ignored CODEOWNERS checkpoint = %+v, %v, calls = %d", resOwners, err, len(idle.prompts))
	}

	// 3. Valid saved patch succeeds while keeping setup's ignored files and symlinks intact.
	layoutOK := layout.Layout{Work: t.TempDir(), State: t.TempDir()}
	outOK := layoutOK.For(contTask.ID).Out
	if err := os.MkdirAll(outOK, 0o700); err != nil {
		t.Fatal(err)
	}
	validPatch := "diff --git a/site.txt b/site.txt\n--- a/site.txt\n+++ b/site.txt\n@@ -1 +1 @@\n-hi\n+seeded\n"
	if err := os.WriteFile(filepath.Join(outOK, "change.patch"), []byte(validPatch), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outOK, "result.json"), scopedResult, 0o600); err != nil {
		t.Fatal(err)
	}
	var sawSeeded, sawSetup, sawSetupLink string
	okAgent := &fakeAgent{t: t, steps: []step{{
		edit: func(t *testing.T, dir string) {
			t.Helper()
			b1, rerr := os.ReadFile(filepath.Join(dir, "site.txt"))
			if rerr != nil {
				t.Fatal(rerr)
			}
			b2, rerr := os.ReadFile(filepath.Join(dir, "ignored", "setup.txt"))
			if rerr != nil {
				t.Fatal(rerr)
			}
			linkTarget, rerr := os.Readlink(filepath.Join(dir, "node_modules", ".bin", "tool"))
			if rerr != nil {
				t.Fatal(rerr)
			}
			sawSeeded, sawSetup, sawSetupLink = string(b1), string(b2), linkTarget
			write("site.txt", "finished\n")(t, dir)
		},
		outcome: "done",
	}}}
	resOK, err := Execute(context.Background(), contTask, cfg, layoutOK, makeIgnoredBaseDeps(t, okAgent, &fakeReviewer{results: []string{clean}}))
	if err != nil || resOK.Outcome != task.ReadyForPR || sawSeeded != "seeded\n" || sawSetup != "from setup\n" || sawSetupLink != "../tool.js" {
		t.Fatalf("valid continue with setup = %+v, %v (seeded=%q setup=%q link=%q)", resOK, err, sawSeeded, sawSetup, sawSetupLink)
	}
}

func TestCheckpointOpenUsesNonBlockingRegularFileVerification(t *testing.T) {
	t.Parallel()
	// 1. A writerless FIFO in p.Out does not block loadCheckpoint.
	ly := layout.Layout{Work: t.TempDir(), State: t.TempDir()}
	contTask := newTask()
	contTask.Resume = true
	outDir := ly.For(contTask.ID).Out
	if err := os.MkdirAll(outDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(outDir, "result.json"), 0o600); err != nil {
		t.Skipf("mkfifo unsupported: %v", err)
	}
	fifoDeps := newDeps(t, &fakeAgent{t: t}, &fakeReviewer{}, checkScript{})
	done := make(chan task.Result, 1)
	go func() {
		res, _ := Execute(context.Background(), contTask, config(), ly, fifoDeps)
		done <- res
	}()
	select {
	case res := <-done:
		if res.Outcome != task.NeedsHuman || !strings.Contains(res.Reason, "not a regular file") {
			t.Fatalf("FIFO result.json = %+v", res)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("LoadCheckpoint blocked on writerless FIFO")
	}
}

func TestContinueValidatesAndWithholdsTamperedSeedPatchAcrossAllPaths(t *testing.T) {
	t.Parallel()
	contTask := newTask()
	contTask.Resume = true
	scopedResult, err := json.Marshal(task.Result{
		TaskID:  contTask.ID,
		Repo:    contTask.Repo,
		Ticket:  contTask.Ticket,
		Outcome: task.NeedsHuman,
		Reason:  "stopped",
		Patch:   "change.patch",
	})
	if err != nil {
		t.Fatal(err)
	}

	secret := "ghp_" + strings.Repeat("a", 36)
	tamperedAdd := "diff --git a/site.txt b/site.txt\n--- a/site.txt\n+++ b/site.txt\n@@ -1 +1 @@\n-hi\n+token=" + secret + "\n"
	tamperedMinus := "diff --git a/site.txt b/site.txt\n--- a/site.txt\n+++ b/site.txt\n@@ -1 +1 @@\n-token=" + secret + "\n+clean\n"

	seedTampered := func(t *testing.T, rawPatch string) (layout.Layout, string) {
		t.Helper()
		l := layout.Layout{Work: t.TempDir(), State: t.TempDir()}
		out := l.For(contTask.ID).Out
		if merr := os.MkdirAll(out, 0o700); merr != nil {
			t.Fatal(merr)
		}
		if werr := os.WriteFile(filepath.Join(out, "change.patch"), []byte(rawPatch), 0o600); werr != nil {
			t.Fatal(werr)
		}
		if werr := os.WriteFile(filepath.Join(out, "result.json"), scopedResult, 0o600); werr != nil {
			t.Fatal(werr)
		}
		return l, out
	}

	assertWithheld := func(t *testing.T, label string, res task.Result, outDir string) {
		t.Helper()
		if res.Patch != "" {
			t.Fatalf("%s advertised Patch=%q; want empty", label, res.Patch)
		}
		if strings.Contains(res.Reason, secret) || !strings.Contains(res.Reason, "GitHub token") {
			t.Fatalf("%s reason = %q; must report rule name without secret", label, res.Reason)
		}
		if _, serr := os.Stat(filepath.Join(outDir, "change.patch")); !os.IsNotExist(serr) {
			t.Fatalf("%s left change.patch on disk: %v", label, serr)
		}
	}

	idle := &fakeAgent{t: t}

	// 1. Early failure before BaseSHA (clone error) withholds tampered seed patch.
	lClone, outClone := seedTampered(t, tamperedAdd)
	cloneDeps := newDeps(t, idle, &fakeReviewer{}, checkScript{})
	cloneDeps.Clone = func(context.Context, string, string, gitx.Repo) error {
		return errors.New("ssh: connection refused")
	}
	resClone, err := Execute(context.Background(), contTask, config(), lClone, cloneDeps)
	if err != nil || resClone.Outcome != task.Failed {
		t.Fatalf("clone failure = %+v, %v", resClone, err)
	}
	assertWithheld(t, "clone failure", resClone, outClone)

	// 2. Setup failure after BaseSHA withholds tampered seed patch.
	lSetup, outSetup := seedTampered(t, tamperedAdd)
	setupCfg := config()
	setupCfg.Setup = []repoconfig.Command{{"setup"}}
	resSetup, err := Execute(context.Background(), contTask, setupCfg, lSetup, newDeps(t, idle, &fakeReviewer{}, checkScript{fail: map[string][]int{"setup": {1}}}))
	if err != nil || resSetup.Outcome != task.Failed {
		t.Fatalf("setup failure = %+v, %v", resSetup, err)
	}
	assertWithheld(t, "setup failure", resSetup, outSetup)

	// 3. Conflicting patch hiding a credential on a '-' line is caught and withheld.
	lMinus, outMinus := seedTampered(t, tamperedMinus)
	resMinus, err := Execute(context.Background(), contTask, config(), lMinus, newDeps(t, idle, &fakeReviewer{}, checkScript{}))
	if err != nil || resMinus.Outcome != task.NeedsHuman || len(idle.prompts) != 0 {
		t.Fatalf("forged minus-line secret = %+v, %v", resMinus, err)
	}
	assertWithheld(t, "minus-line secret", resMinus, outMinus)

	// 4. Cleanly applicable credential-bearing seed patch is rejected before agy runs and withheld.
	lApply, outApply := seedTampered(t, tamperedAdd)
	resApply, err := Execute(context.Background(), contTask, config(), lApply, newDeps(t, idle, &fakeReviewer{}, checkScript{}))
	if err != nil || resApply.Outcome != task.NeedsHuman || len(idle.prompts) != 0 {
		t.Fatalf("applicable secret seed = %+v, %v, calls=%d", resApply, err, len(idle.prompts))
	}
	assertWithheld(t, "applicable secret", resApply, outApply)

	// 5. Pre-existing base credential fixture in context lines is allowed when BaseSHA has it.
	fixtureKey := "sk-ant-" + strings.Repeat("x", 24)
	fixturePatch := "diff --git a/fixture.txt b/fixture.txt\n--- a/fixture.txt\n+++ b/fixture.txt\n@@ -1,2 +1,2 @@\n key=" + fixtureKey + "\n-old=1\n+old=2\n"
	lFix, outFix := seedTampered(t, fixturePatch)
	fixDeps := newDeps(t, idle, &fakeReviewer{}, checkScript{fail: map[string][]int{"setup": {1}}})
	origClone := fixDeps.Clone
	fixDeps.Clone = func(ctx context.Context, url, branch string, repo gitx.Repo) error {
		if cerr := origClone(ctx, url, branch, repo); cerr != nil {
			return cerr
		}
		write("fixture.txt", "key="+fixtureKey+"\nold=1\n")(t, repo.WorkTree)
		for _, args := range [][]string{{"add", "-A"}, {"commit", "-q", "-m", "fixture"}} {
			if gerr := runTestGitRepo(ctx, repo, "", args...); gerr != nil {
				return gerr
			}
		}
		return nil
	}
	resFix, err := Execute(context.Background(), contTask, setupCfg, lFix, fixDeps)
	if err != nil || resFix.Outcome != task.Failed || resFix.Patch != "change.patch" {
		t.Fatalf("base fixture on setup failure = %+v, %v; want preserved change.patch", resFix, err)
	}
	if _, serr := os.Stat(filepath.Join(outFix, "change.patch")); serr != nil {
		t.Fatalf("safe fixture patch missing: %v", serr)
	}
}

func TestContinueKeepsBinaryCheckpointWhenBaseSHAIsUnknown(t *testing.T) {
	t.Parallel()
	ly := layout.Layout{Work: t.TempDir(), State: t.TempDir()}
	first := newTask()
	first.Budget.MaxCheckFixes = ptr(0)
	first.Budget.MaxTokens = 10_000
	const pngBytes = "\x89PNG\r\n\x1a\n\x00\x01\x02\x03"
	res1, err := Execute(context.Background(), first, config(), ly,
		newDeps(t, &fakeAgent{t: t, steps: []step{{edit: write("icon.png", pngBytes), outcome: "done", tokens: 10_000}}}, &fakeReviewer{results: []string{blocking}}, checkScript{}))
	if err != nil || res1.Patch != "change.patch" {
		t.Fatalf("binary seed run = %+v, %v", res1, err)
	}
	paths := ly.For(first.ID)
	seedPatch, err := os.ReadFile(filepath.Join(paths.Out, "change.patch"))
	if err != nil || !strings.Contains(string(seedPatch), "GIT binary patch") {
		t.Fatalf("read binary seed patch = %q, %v; want GIT binary patch", seedPatch, err)
	}
	seedRes, err := os.ReadFile(filepath.Join(paths.Out, "result.json"))
	if err != nil || len(seedRes) == 0 {
		t.Fatalf("read binary seed result = %q, %v", seedRes, err)
	}

	// 1. Pre-BaseSHA clone failure preserves the binary checkpoint in p.Out and records last-result.json.
	idle := &fakeAgent{t: t}
	contTask := newTask()
	contTask.Resume = true
	cloneFail := newDeps(t, idle, &fakeReviewer{}, checkScript{})
	cloneFail.Clone = func(context.Context, string, string, gitx.Repo) error {
		return errors.New("ssh: connection refused")
	}
	resKeep, err := Execute(context.Background(), contTask, config(), ly, cloneFail)
	if err != nil || resKeep.Outcome != task.Failed || !resKeep.KeptCheckpoint || resKeep.Patch != "" || !strings.Contains(resKeep.Reason, "earlier checkpoint kept") {
		t.Fatalf("clone failure with binary checkpoint = %+v, %v", resKeep, err)
	}
	keptPatch, err := os.ReadFile(filepath.Join(paths.Out, "change.patch"))
	if err != nil || string(keptPatch) != string(seedPatch) {
		t.Fatalf("binary checkpoint patch after clone failure = %q, %v; want %q", keptPatch, err, seedPatch)
	}
	keptRes, err := os.ReadFile(filepath.Join(paths.Out, "result.json"))
	if err != nil || string(keptRes) != string(seedRes) {
		t.Fatalf("binary checkpoint result after clone failure = %q, %v; want %q", keptRes, err, seedRes)
	}
	rawLast, err := os.ReadFile(filepath.Join(paths.State, "last-result.json"))
	if err != nil {
		t.Fatalf("read last-result.json = %v", err)
	}
	var lastRes task.Result
	if err := json.Unmarshal(rawLast, &lastRes); err != nil || lastRes.Outcome != task.Failed || lastRes.Patch != "" || !strings.Contains(lastRes.Reason, "earlier checkpoint kept") {
		t.Fatalf("last-result.json = %+v, %v", lastRes, err)
	}
	if _, err := os.Stat(filepath.Join(paths.State, "out.stage")); !os.IsNotExist(err) {
		t.Fatalf("out.stage lingered after keeping checkpoint: %v", err)
	}

	// Subsequent retry once clone recovers applies the preserved binary checkpoint cleanly.
	var sawIcon string
	okAgent := &fakeAgent{t: t, steps: []step{{
		edit: func(t *testing.T, dir string) {
			t.Helper()
			b, rerr := os.ReadFile(filepath.Join(dir, "icon.png"))
			if rerr != nil {
				t.Fatal(rerr)
			}
			sawIcon = string(b)
			write("site.txt", "hello world\n")(t, dir)
		},
		outcome: "done",
	}}}
	resOK, err := Execute(context.Background(), contTask, config(), ly, newDeps(t, okAgent, &fakeReviewer{results: []string{clean}}, checkScript{}))
	if err != nil || resOK.Outcome != task.ReadyForPR || sawIcon != pngBytes {
		t.Fatalf("retry after preserved binary checkpoint = %+v, %v, sawIcon=%q", resOK, err, sawIcon)
	}
	if _, err := os.Stat(filepath.Join(paths.State, "last-result.json")); !os.IsNotExist(err) {
		t.Fatalf("stale last-result.json lingered after successful retry: %v", err)
	}

	seedDir := func(t *testing.T, rawPatch string) (layout.Layout, layout.Paths) {
		t.Helper()
		l := layout.Layout{Work: t.TempDir(), State: t.TempDir()}
		p := l.For(contTask.ID)
		if merr := os.MkdirAll(p.Out, 0o700); merr != nil {
			t.Fatal(merr)
		}
		if werr := os.WriteFile(filepath.Join(p.Out, "change.patch"), []byte(rawPatch), 0o600); werr != nil {
			t.Fatal(werr)
		}
		if werr := os.WriteFile(filepath.Join(p.Out, "result.json"), seedRes, 0o600); werr != nil {
			t.Fatal(werr)
		}
		return l, p
	}

	// 2. Write failure on last-result.json reports an error while keeping p.Out intact.
	lWriteErr, pWriteErr := seedDir(t, string(seedPatch))
	blockDeps := newDeps(t, idle, &fakeReviewer{}, checkScript{})
	blockDeps.Clone = func(context.Context, string, string, gitx.Repo) error {
		if merr := os.MkdirAll(filepath.Join(pWriteErr.State, "last-result.json", "blocker"), 0o700); merr != nil {
			t.Fatal(merr)
		}
		return errors.New("ssh: connection refused")
	}
	if _, werr := Execute(context.Background(), contTask, config(), lWriteErr, blockDeps); werr == nil {
		t.Fatal("expected error when last-result.json cannot be written")
	}
	if got, rerr := os.ReadFile(filepath.Join(pWriteErr.Out, "change.patch")); rerr != nil || string(got) != string(seedPatch) {
		t.Fatalf("binary checkpoint lost on last-result.json write error = %q, %v", got, rerr)
	}

	// 3. Binary patches proven unsafe (credential in text hunk or protected path) still commit over p.Out.
	secret := "ghp_" + strings.Repeat("b", 36)
	credPatch := string(seedPatch) + "diff --git a/site.txt b/site.txt\n--- a/site.txt\n+++ b/site.txt\n@@ -1 +1 @@\n-hi\n+token=" + secret + "\n"
	lCred, pCred := seedDir(t, credPatch)
	resCred, err := Execute(context.Background(), contTask, config(), lCred, cloneFail)
	if err != nil || resCred.KeptCheckpoint || resCred.Patch != "" || strings.Contains(resCred.Reason, secret) || !strings.Contains(resCred.Reason, "GitHub token") {
		t.Fatalf("binary+credential clone failure = %+v, %v", resCred, err)
	}
	if _, serr := os.Stat(filepath.Join(pCred.Out, "change.patch")); !os.IsNotExist(serr) {
		t.Fatalf("credential-bearing binary patch left on disk: %v", serr)
	}

	lProt, pProt := seedDir(t, "diff --git a/.github/logo.png b/.github/logo.png\nnew file mode 100644\nGIT binary patch\nliteral 4\nLcmZQzU<>g900031\n")
	resProt, err := Execute(context.Background(), contTask, config(), lProt, cloneFail)
	if err != nil || resProt.KeptCheckpoint || resProt.Patch != "" || !strings.Contains(resProt.Reason, "protected paths") {
		t.Fatalf("protected binary clone failure = %+v, %v", resProt, err)
	}
	if _, serr := os.Stat(filepath.Join(pProt.Out, "change.patch")); !os.IsNotExist(serr) {
		t.Fatalf("protected binary patch left on disk: %v", serr)
	}
}

func TestSecretFindingRepairedWithinCheckFixBudgetReachesCleanReview(t *testing.T) {
	t.Parallel()
	tok := "ghp_" + strings.Repeat("a", 36)
	agent := &fakeAgent{t: t, steps: []step{
		{edit: write("src/auth.test.ts", "export const sample = '"+tok+"'\n"), outcome: "done"},
		{edit: write("src/auth.test.ts", "export const sample = ['ghp', 'a'.repeat(36)].join('_')\n"), outcome: "done"},
	}}
	reviewer := &fakeReviewer{results: []string{clean}}
	res, out := execute(t, agent, reviewer, checkScript{})
	if res.Outcome != task.ReadyForPR || len(res.Rounds) != 2 || res.ReviewsUsed != 1 || len(reviewer.envs) != 1 {
		t.Fatalf("result = %+v, reviews = %d", res, len(reviewer.envs))
	}
	if res.Rounds[0].Verdict != "credential in the change" || res.Rounds[0].Review != nil {
		t.Fatalf("round 1 = %+v", res.Rounds[0])
	}
	if agent.convs[0] != "" || agent.convs[1] != "conv-1" {
		t.Fatalf("conversations = %v; want check-fix turn on conv-1", agent.convs)
	}
	fb := agent.prompts[1]
	if !strings.Contains(fb, "A credential scan") || !strings.Contains(fb, "The change adds what looks like a credential in:\nsrc/auth.test.ts (GitHub token)") || !strings.Contains(fb, "dynamically at runtime") {
		t.Fatalf("secret feedback = %q", fb)
	}
	if strings.Contains(fb, tok) {
		t.Fatal("secret feedback leaked the matched credential text")
	}
	patch, err := readFile(out, "change.patch")
	if err != nil || res.Patch != "change.patch" || !strings.Contains(string(patch), "src/auth.test.ts") || strings.Contains(string(patch), tok) {
		t.Fatalf("patch = %q, %v (res.Patch=%q)", patch, err, res.Patch)
	}

	resTk := newResolveTask(t)
	resAgent := &fakeAgent{t: t, steps: []step{
		{
			edit:    write("site.txt", "token="+tok+"\n"),
			outcome: "done",
			threads: `[{"id":"T1","verdict":"fixed","note":"draft"},{"id":"T2","verdict":"invalid","note":"keep name"}]`,
		},
		{
			edit:    write("site.txt", "hello\n"),
			outcome: "done",
			threads: `[{"id":"T1","verdict":"fixed","note":"said hello"},{"id":"T2","verdict":"invalid","note":"keep name"}]`,
		},
	}}
	resRev := &fakeReviewer{results: []string{clean}}
	resResolve, _ := executeTask(context.Background(), t, resTk, resAgent, resRev, checkScript{})
	if resResolve.Outcome != task.ReadyForPR || !strings.HasSuffix(resAgent.prompts[1], ThreadReminder) {
		t.Fatalf("resolve result = %+v, prompt = %q", resResolve, resAgent.prompts[1])
	}
}

func TestPersistentSecretFindingExhaustsCheckFixBudgetWithoutPatchOrReview(t *testing.T) {
	t.Parallel()
	tk := newTask()
	tk.Budget.MaxCheckFixes = ptr(1)
	awsKey := "AKIA" + strings.Repeat("B", 16)
	agent := &fakeAgent{t: t, steps: []step{
		{edit: write("src/aws.test.ts", "export const id = '"+awsKey+"'\n"), outcome: "done"},
		{outcome: "done"},
	}}
	reviewer := &fakeReviewer{results: []string{clean}}
	res, p := executeTask(context.Background(), t, tk, agent, reviewer, checkScript{})
	if res.Outcome != task.NeedsHuman || len(res.Rounds) != 2 {
		t.Fatalf("result = %+v", res)
	}
	if res.Rounds[0].Verdict != "credential in the change" || res.Rounds[1].Verdict != "credential in the change" {
		t.Fatalf("rounds = %+v", res.Rounds)
	}
	if !strings.Contains(res.Reason, "src/aws.test.ts (AWS access key)") || strings.Contains(res.Reason, awsKey) {
		t.Fatalf("reason = %q", res.Reason)
	}
	if len(reviewer.envs) != 0 || res.ReviewsUsed != 0 {
		t.Fatalf("reviewer called %d times, used %d", len(reviewer.envs), res.ReviewsUsed)
	}
	if res.Patch != "" {
		t.Fatalf("res.Patch = %q, want empty", res.Patch)
	}
	if _, err := readFile(p.Out, "change.patch"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("change.patch err = %v, want not exist", err)
	}
}

func TestSymlinkFindingRepairedWithinCheckFixBudgetAndHaltsWhenExhausted(t *testing.T) {
	t.Parallel()
	mkLink := func(t *testing.T, dir string) {
		t.Helper()
		if err := os.Symlink("site.txt", filepath.Join(dir, "alias.txt")); err != nil {
			t.Fatal(err)
		}
	}
	rmLink := func(t *testing.T, dir string) {
		t.Helper()
		if err := os.Remove(filepath.Join(dir, "alias.txt")); err != nil {
			t.Fatal(err)
		}
		write("site.txt", "hello\n")(t, dir)
	}

	agent := &fakeAgent{t: t, steps: []step{
		{edit: mkLink, outcome: "done"},
		{edit: rmLink, outcome: "done"},
	}}
	reviewer := &fakeReviewer{results: []string{clean}}
	res, out := execute(t, agent, reviewer, checkScript{})
	if res.Outcome != task.ReadyForPR || len(res.Rounds) != 2 || res.ReviewsUsed != 1 {
		t.Fatalf("repaired symlink result = %+v", res)
	}
	if res.Rounds[0].Verdict != "symlinks in the change" || agent.convs[1] != "conv-1" {
		t.Fatalf("round 1 = %+v, convs = %v", res.Rounds[0], agent.convs)
	}
	if !strings.Contains(agent.prompts[1], "A symlink check") || !strings.Contains(agent.prompts[1], "The change adds symlinks, which the worker refuses because they can point outside the repository:\nalias.txt") || !strings.Contains(agent.prompts[1], "Remove those symlinks from the working tree") {
		t.Fatalf("symlink feedback = %q", agent.prompts[1])
	}
	patch, err := readFile(out, "change.patch")
	if err != nil || !strings.Contains(string(patch), "+hello") || strings.Contains(string(patch), "alias.txt") {
		t.Fatalf("patch = %q, %v", patch, err)
	}

	tk := newTask()
	tk.Budget.MaxCheckFixes = ptr(1)
	var agent2 *fakeAgent
	agent2 = &fakeAgent{t: t, steps: []step{
		{edit: mkLink, outcome: "done"},
		{outcome: "done"},
	}}
	reviewer2 := &fakeReviewer{results: []string{clean}}
	res2, p2 := executeTask(context.Background(), t, tk, agent2, reviewer2, checkScript{})
	if res2.Outcome != task.NeedsHuman || len(res2.Rounds) != 2 || len(reviewer2.envs) != 0 {
		t.Fatalf("exhausted symlink result = %+v, reviews = %d", res2, len(reviewer2.envs))
	}
	if res2.Rounds[0].Verdict != "symlinks in the change" || res2.Rounds[1].Verdict != "symlinks in the change" {
		t.Fatalf("exhausted rounds = %+v", res2.Rounds)
	}
	if !strings.Contains(res2.Reason, "alias.txt") || res2.Patch != "change.patch" {
		t.Fatalf("exhausted reason = %q, patch = %q", res2.Reason, res2.Patch)
	}
	if _, err := readFile(p2.Out, "change.patch"); err != nil {
		t.Fatalf("exhausted symlink change.patch missing: %v", err)
	}
}

func TestWildcardCodeownersAndCommittedSymlinkHeldAndProtectedPaths(t *testing.T) {
	t.Parallel()
	// 1. snapshot + Execute detect .gitignore-hidden **/CODEOWNERS additions, edits, and deletions,
	// while tracked docs/CODEOWNERS edits finish ReadyForPR with ProtectedFiles=["docs/CODEOWNERS"].
	runWithSetupRepo := func(t *testing.T, cfg repoconfig.Config, setupRepo func(t *testing.T, repo gitx.Repo), preWorkTree func(t *testing.T, dir string), agentEdit func(t *testing.T, dir string)) task.Result {
		t.Helper()
		ag := &fakeAgent{t: t, steps: []step{{edit: agentEdit, outcome: "done"}}}
		d := newDeps(t, ag, &fakeReviewer{results: []string{clean}}, checkScript{})
		origClone := d.Clone
		d.Clone = func(ctx context.Context, url, branch string, repo gitx.Repo) error {
			if err := origClone(ctx, url, branch, repo); err != nil {
				return err
			}
			if setupRepo != nil {
				setupRepo(t, repo)
				for _, args := range [][]string{{"add", "-A"}, {"commit", "-q", "-m", "seed"}} {
					if err := runTestGitRepo(ctx, repo, "", args...); err != nil {
						return err
					}
				}
			}
			if preWorkTree != nil {
				preWorkTree(t, repo.WorkTree)
			}
			return nil
		}
		ly := layout.Layout{Work: t.TempDir(), State: t.TempDir()}
		tk := newTask()
		tk.Budget.MaxCheckFixes = ptr(0)
		res, err := Execute(context.Background(), tk, cfg, ly, d)
		if err != nil {
			t.Fatalf("Execute() error = %v", err)
		}
		return res
	}

	heldCfg := config()
	heldCfg.ProtectedPaths = nil
	seedGitignore := func(t *testing.T, repo gitx.Repo) {
		t.Helper()
		write(".gitignore", "ignored-dir/\n")(t, repo.WorkTree)
	}
	// Explicit custom **/CODEOWNERS still detects .gitignore-hidden nested CODEOWNERS.
	wildcardCfg := config()
	wildcardCfg.ProtectedPaths = []string{".github/", "**/CODEOWNERS"}
	resAddIgnored := runWithSetupRepo(t, wildcardCfg, seedGitignore, nil, write("ignored-dir/CODEOWNERS", "* @owner\n"))
	if resAddIgnored.Outcome != task.NeedsHuman || !strings.Contains(resAddIgnored.Reason, "ignored-dir/CODEOWNERS") {
		t.Fatalf("gitignored CODEOWNERS addition = %+v; want NeedsHuman naming ignored-dir/CODEOWNERS", resAddIgnored)
	}
	resEditIgnored := runWithSetupRepo(t, wildcardCfg, seedGitignore,
		write("ignored-dir/CODEOWNERS", "* @team-a\n"),
		write("ignored-dir/CODEOWNERS", "* @team-b\n"),
	)
	if resEditIgnored.Outcome != task.NeedsHuman || !strings.Contains(resEditIgnored.Reason, "ignored-dir/CODEOWNERS") {
		t.Fatalf("gitignored CODEOWNERS edit = %+v; want NeedsHuman naming ignored-dir/CODEOWNERS", resEditIgnored)
	}
	resDelIgnored := runWithSetupRepo(t, wildcardCfg, seedGitignore,
		write("ignored-dir/CODEOWNERS", "* @team-a\n"),
		func(t *testing.T, dir string) {
			t.Helper()
			if err := os.Remove(filepath.Join(dir, "ignored-dir", "CODEOWNERS")); err != nil {
				t.Fatal(err)
			}
		},
	)
	if resDelIgnored.Outcome != task.NeedsHuman || !strings.Contains(resDelIgnored.Reason, "ignored-dir/CODEOWNERS") {
		t.Fatalf("gitignored CODEOWNERS deletion = %+v; want NeedsHuman naming ignored-dir/CODEOWNERS", resDelIgnored)
	}
	// Default exact held paths still catch .gitignore-hidden docs/CODEOWNERS edits without walking node_modules.
	resDocsIgnored := runWithSetupRepo(t, heldCfg, func(t *testing.T, repo gitx.Repo) {
		t.Helper()
		write(".gitignore", "docs/CODEOWNERS\n")(t, repo.WorkTree)
	}, nil, write("docs/CODEOWNERS", "* @owner\n"))
	if resDocsIgnored.Outcome != task.NeedsHuman || !strings.Contains(resDocsIgnored.Reason, "docs/CODEOWNERS") {
		t.Fatalf("gitignored docs/CODEOWNERS addition = %+v; want NeedsHuman naming docs/CODEOWNERS", resDocsIgnored)
	}
	resTrackedOwners := runWithSetupRepo(t, heldCfg, func(t *testing.T, repo gitx.Repo) {
		t.Helper()
		write("docs/CODEOWNERS", "* @team-a\n")(t, repo.WorkTree)
	}, nil, write("docs/CODEOWNERS", "* @team-b\n"))
	if resTrackedOwners.Outcome != task.ReadyForPR || strings.Join(resTrackedOwners.ProtectedFiles, ",") != "docs/CODEOWNERS" {
		t.Fatalf("tracked docs/CODEOWNERS edit = %+v; want ReadyForPR with ProtectedFiles=[docs/CODEOWNERS]", resTrackedOwners)
	}

	// 2. Committed symlink docs -> guidance resolves both held InstructionFiles and hard ProtectedPaths,
	// including .gitignore-hidden edits and deep real directories (>16 levels) without false depth caps.
	symCfg := config()
	symCfg.InstructionFiles = []string{"docs/guide.md", "docs/ignored-guide.md"}
	symCfg.ProtectedPaths = []string{"docs/secret.txt"}
	seedSymlinkRepo := func(t *testing.T, repo gitx.Repo) {
		t.Helper()
		write(".gitignore", "guidance/ignored-guide.md\n")(t, repo.WorkTree)
		write("guidance/guide.md", "# Guide v1\n")(t, repo.WorkTree)
		write("guidance/secret.txt", "locked\n")(t, repo.WorkTree)
		if err := os.Symlink("guidance", filepath.Join(repo.WorkTree, "docs")); err != nil {
			t.Fatal(err)
		}
	}

	resSymHeld := runWithSetupRepo(t, symCfg, seedSymlinkRepo, nil, write("guidance/guide.md", "# Guide v2\n"))
	if resSymHeld.Outcome != task.ReadyForPR || strings.Join(resSymHeld.ProtectedFiles, ",") != "docs/guide.md" {
		t.Fatalf("tracked symlink-targeted held edit = %+v; want ReadyForPR with ProtectedFiles=[docs/guide.md]", resSymHeld)
	}
	resSymIgnoredHeld := runWithSetupRepo(t, symCfg, seedSymlinkRepo, nil, write("guidance/ignored-guide.md", "unpublishable\n"))
	if resSymIgnoredHeld.Outcome != task.NeedsHuman || !strings.Contains(resSymIgnoredHeld.Reason, "docs/ignored-guide.md") {
		t.Fatalf("gitignored symlink-targeted held edit = %+v; want NeedsHuman", resSymIgnoredHeld)
	}
	resSymProt := runWithSetupRepo(t, symCfg, seedSymlinkRepo, nil, write("guidance/secret.txt", "tampered\n"))
	if resSymProt.Outcome != task.NeedsHuman || !strings.Contains(resSymProt.Reason, "docs/secret.txt") {
		t.Fatalf("symlink-targeted protected edit = %+v; want NeedsHuman naming docs/secret.txt", resSymProt)
	}

	// Committed symlink escaping the repository root stops run as NeedsHuman before agy runs.
	resEsc := runWithSetupRepo(t, config(), func(t *testing.T, repo gitx.Repo) {
		t.Helper()
		if err := os.Symlink("../../outside", filepath.Join(repo.WorkTree, "bad-link")); err != nil {
			t.Fatal(err)
		}
	}, nil, write("site.txt", "unreachable\n"))
	if resEsc.Outcome != task.NeedsHuman || !strings.Contains(resEsc.Reason, "bad-link") {
		t.Fatalf("committed escaping symlink result = %+v; want NeedsHuman naming bad-link", resEsc)
	}

	// Modifying .coderabbit.yaml skips local CodeRabbit CLI review and finishes Unreviewed (or NeedsHuman on NoPR).
	resCR := runWithSetupRepo(t, heldCfg, nil, nil, write(".coderabbit.yaml", "reviews:\n  profile: assertive\n"))
	if resCR.Outcome != task.Unreviewed || resCR.ReviewsUsed != 0 || strings.Join(resCR.ProtectedFiles, ",") != ".coderabbit.yaml" {
		t.Fatalf(".coderabbit.yaml edit = %+v; want Unreviewed with ReviewsUsed=0 and ProtectedFiles=[.coderabbit.yaml]", resCR)
	}
	dNoPR := newDeps(t, &fakeAgent{t: t, steps: []step{{edit: write(".coderabbit.yaml", "reviews:\n  profile: assertive\n"), outcome: "done"}}}, &fakeReviewer{results: []string{clean}}, checkScript{})
	noPRTask := newTask()
	noPRTask.NoPR = true
	resCRNoPR, err := Execute(context.Background(), noPRTask, heldCfg, layout.Layout{Work: t.TempDir(), State: t.TempDir()}, dNoPR)
	if err != nil || resCRNoPR.Outcome != task.NeedsHuman || !strings.Contains(resCRNoPR.Reason, ".coderabbit.yaml") {
		t.Fatalf(".coderabbit.yaml NoPR edit = %+v, %v; want NeedsHuman", resCRNoPR, err)
	}

	// Any review-held edit on a NoPR task stops before running CodeRabbit CLI review.
	dAgentsNoPR := newDeps(t, &fakeAgent{t: t, steps: []step{{edit: write("AGENTS.md", "# rules\n"), outcome: "done"}}}, &fakeReviewer{results: []string{clean}}, checkScript{})
	resAgentsNoPR, err := Execute(context.Background(), noPRTask, heldCfg, layout.Layout{Work: t.TempDir(), State: t.TempDir()}, dAgentsNoPR)
	if err != nil || resAgentsNoPR.Outcome != task.NeedsHuman || resAgentsNoPR.ReviewsUsed != 0 || !strings.Contains(resAgentsNoPR.Reason, "AGENTS.md") {
		t.Fatalf("AGENTS.md NoPR edit = %+v, %v; want NeedsHuman with ReviewsUsed=0", resAgentsNoPR, err)
	}

	// Wildcard protected_paths ("**/policy/GUARD.txt") follow in-checkout directory symlinks
	// and detect edits to .gitignore-ignored files behind the symlink.
	wildSymCfg := config()
	wildSymCfg.ProtectedPaths = []string{"**/policy/GUARD.txt"}
	resWildSym := runWithSetupRepo(t, wildSymCfg, func(t *testing.T, repo gitx.Repo) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(repo.WorkTree, "real"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repo.WorkTree, ".gitignore"), []byte("real/GUARD.txt\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("real", filepath.Join(repo.WorkTree, "policy")); err != nil {
			t.Fatal(err)
		}
	}, func(t *testing.T, dir string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "real", "GUARD.txt"), []byte("initial\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}, both(write("real/GUARD.txt", "tampered\n"), write("site.txt", "ok\n")))
	if resWildSym.Outcome != task.NeedsHuman || !strings.Contains(resWildSym.Reason, "policy/GUARD.txt") {
		t.Fatalf("wildcard dir-symlink ignored file edit = %+v; want NeedsHuman naming policy/GUARD.txt", resWildSym)
	}

	// Ancestor directory symlinks ("policy -> ." and "sub/policy -> ..") also match
	// "**/policy/GUARD.txt" when root GUARD.txt is ignored by .gitignore.
	resWildAnc := runWithSetupRepo(t, wildSymCfg, func(t *testing.T, repo gitx.Repo) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(repo.WorkTree, "sub"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repo.WorkTree, ".gitignore"), []byte("GUARD.txt\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(".", filepath.Join(repo.WorkTree, "policy")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("..", filepath.Join(repo.WorkTree, "sub", "policy")); err != nil {
			t.Fatal(err)
		}
	}, func(t *testing.T, dir string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "GUARD.txt"), []byte("initial\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}, both(write("GUARD.txt", "tampered\n"), write("site.txt", "ok\n")))
	if resWildAnc.Outcome != task.NeedsHuman || !strings.Contains(resWildAnc.Reason, "policy/GUARD.txt") || !strings.Contains(resWildAnc.Reason, "sub/policy/GUARD.txt") {
		t.Fatalf("wildcard ancestor-symlink ignored file edit = %+v; want NeedsHuman naming policy/GUARD.txt and sub/policy/GUARD.txt", resWildAnc)
	}
}

func TestMovedFileWithExistingTestTokenPreservesBaselineAndRejectsNewToken(t *testing.T) {
	t.Parallel()
	existingTok := "ghp_" + strings.Repeat("1", 36)
	newTok := "ghp_" + strings.Repeat("2", 36)
	withFixtureClone := func(d Deps) Deps {
		origClone := d.Clone
		d.Clone = func(ctx context.Context, url, branch string, repo gitx.Repo) error {
			if err := origClone(ctx, url, branch, repo); err != nil {
				return err
			}
			write("old/setup_test.go", "package oldpkg\nconst testTok = \""+existingTok+"\"\n")(t, repo.WorkTree)
			if err := runTestGitRepo(ctx, repo, "2026-10-13T12:10:00Z", "add", "-A"); err != nil {
				return err
			}
			return runTestGitRepo(ctx, repo, "2026-10-13T12:10:00Z", "commit", "-q", "-m", "seed fixture token")
		}
		return d
	}
	moveClean := func(t *testing.T, dir string) {
		t.Helper()
		if err := os.Remove(filepath.Join(dir, "old", "setup_test.go")); err != nil {
			t.Fatal(err)
		}
		// Add surrounding context so git does not collapse D+A into an identical rename.
		moved := "package page\n// reorganized into internal/orchestrator/page\nvar (\n\ta = 1\n\tb = 2\n\tc = 3\n)\nconst testTok = \"" + existingTok + "\"\n"
		write("orchestrator/page/setup_test.go", moved)(t, dir)
	}

	// 1. Moving an existing file with a synthetic test token succeeds end-to-end.
	tk := newTask()
	tk.Budget.MaxCheckFixes = ptr(0)
	dOK := withFixtureClone(newDeps(t, &fakeAgent{t: t, steps: []step{{edit: moveClean, outcome: "done"}}}, &fakeReviewer{results: []string{clean}}, checkScript{}))
	resOK, err := Execute(context.Background(), tk, config(), layout.Layout{Work: t.TempDir(), State: t.TempDir()}, dOK)
	if err != nil || resOK.Outcome != task.ReadyForPR || resOK.Patch != "change.patch" {
		t.Fatalf("moved fixture token run = %+v, %v; want ReadyForPR with change.patch", resOK, err)
	}

	// 2. Adding a distinct new token alongside the move still fails and withholds change.patch.
	moveWithLeak := both(moveClean, write("orchestrator/page/setup_test.go",
		"package page\nconst testTok = \""+existingTok+"\"\nconst leaked = \""+newTok+"\"\n"))
	dLeak := withFixtureClone(newDeps(t, &fakeAgent{t: t, steps: []step{{edit: moveWithLeak, outcome: "done"}}}, &fakeReviewer{results: []string{clean}}, checkScript{}))
	resLeak, err := Execute(context.Background(), tk, config(), layout.Layout{Work: t.TempDir(), State: t.TempDir()}, dLeak)
	if err != nil || resLeak.Outcome != task.NeedsHuman || resLeak.Patch != "" || !strings.Contains(resLeak.Reason, "orchestrator/page/setup_test.go (GitHub token)") || strings.Contains(resLeak.Reason, newTok) {
		t.Fatalf("moved file + new token = %+v, %v; want NeedsHuman withholding patch", resLeak, err)
	}

	// 3. Checkpoint patch preservation and seed inspection (staged + static) also accept moved pre-existing tokens.
	sharedState := t.TempDir()
	dCkpt := withFixtureClone(newDeps(t, &fakeAgent{t: t, steps: []step{{edit: moveClean, exitCode: 2, convID: "-"}}}, &fakeReviewer{results: []string{clean}}, checkScript{}))
	resCkpt, err := Execute(context.Background(), tk, config(), layout.Layout{Work: t.TempDir(), State: sharedState}, dCkpt)
	if err != nil || resCkpt.Outcome != task.Failed || resCkpt.Patch != "change.patch" {
		t.Fatalf("failed run with moved fixture token = %+v, %v; want Failed preserving change.patch", resCkpt, err)
	}
	resumeTk := tk
	resumeTk.Resume = true
	dResume := withFixtureClone(newDeps(t, &fakeAgent{t: t, steps: []step{{edit: write("site.txt", "done\n"), outcome: "done"}}}, &fakeReviewer{results: []string{clean}}, checkScript{}))
	resResumed, err := Execute(context.Background(), resumeTk, config(), layout.Layout{Work: t.TempDir(), State: sharedState}, dResume)
	if err != nil || resResumed.Outcome != task.ReadyForPR || !slices.Contains(resResumed.FilesChanged, "orchestrator/page/setup_test.go") {
		t.Fatalf("resumed run from moved-token seed = %+v, %v; want ReadyForPR keeping moved file", resResumed, err)
	}
}
