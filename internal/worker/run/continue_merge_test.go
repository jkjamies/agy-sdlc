package run

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/gitx"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/proc"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/worker/workspace"
)

func TestContinueThreeWayMergesWhenBaseBranchAdvances(t *testing.T) {
	t.Parallel()
	ly := layout.Layout{Work: t.TempDir(), State: t.TempDir()}

	withBaseFiles := func(d Deps, advance func(ctx context.Context, repo gitx.Repo) error) Deps {
		origClone := d.Clone
		d.Clone = func(ctx context.Context, url, branch string, repo gitx.Repo) error {
			if err := origClone(ctx, url, branch, repo); err != nil {
				return err
			}
			write("shared.txt", "top-1\n\n\n\nbottom-1\n")(t, repo.WorkTree)
			write("log.md", "# Log\n\n## 2026-11-15\n- initial\n")(t, repo.WorkTree)
			if err := runTestGitRepo(ctx, repo, "2026-10-13T12:05:00Z", "add", "-A"); err != nil {
				return err
			}
			if err := runTestGitRepo(ctx, repo, "2026-10-13T12:05:00Z", "commit", "-q", "-m", "seed-base"); err != nil {
				return err
			}
			if advance != nil {
				return advance(ctx, repo)
			}
			return nil
		}
		return d
	}

	// 1. Seed run writes a checkpoint patch rooted at res1.BaseSHA.
	first := newTask()
	first.Budget.MaxCheckFixes = ptr(0)
	first.Budget.MaxTokens = 10_000
	seedAgent := &fakeAgent{t: t, steps: []step{{
		edit: both(
			write("feature.txt", "new feature\n"),
			write("shared.txt", "top-1\n\n\n\nbottom-seed\n"),
			write("log.md", "# Log\n\n## 2026-11-16\n- seed log\n\n## 2026-11-15\n- initial\n"),
		),
		outcome: "done",
		tokens:  10_000,
	}}}
	res1, err := Execute(context.Background(), first, config(), ly, withBaseFiles(newDeps(t, seedAgent, &fakeReviewer{results: []string{blocking}}, checkScript{}), nil))
	if err != nil || res1.Patch != "change.patch" || !res1.PatchVerified {
		t.Fatalf("seed run = %+v, %v", res1, err)
	}

	advanceMain := func(ctx context.Context, repo gitx.Repo) error {
		write("shared.txt", "top-upstream\n\n\n\nbottom-1\n")(t, repo.WorkTree)
		write("log.md", "# Log\n\n## 2026-11-16\n- upstream log\n\n## 2026-11-15\n- initial\n")(t, repo.WorkTree)
		if err := runTestGitRepo(ctx, repo, "2026-10-13T12:10:00Z", "add", "-A"); err != nil {
			return err
		}
		return runTestGitRepo(ctx, repo, "2026-10-13T12:10:00Z", "commit", "-q", "-m", "main-advanced")
	}

	// 2. An aborted Continue (e.g. setup failure after main advances) preserves res1.BaseSHA in result.json
	// and marks PatchVerified=false so the next Continue still 3-way merges from res1.BaseSHA.
	contTask := newTask()
	contTask.Resume = true
	idle := &fakeAgent{t: t}
	resSetupFail, err := Execute(context.Background(), contTask, config(), ly,
		withBaseFiles(newDeps(t, idle, &fakeReviewer{}, checkScript{fail: map[string][]int{"ci": {1}}}), advanceMain))
	if err != nil || resSetupFail.Outcome != task.Failed || resSetupFail.Patch != "change.patch" {
		t.Fatalf("aborted continue on setup failure = %+v, %v", resSetupFail, err)
	}
	if resSetupFail.BaseSHA != res1.BaseSHA || resSetupFail.PatchVerified {
		t.Fatalf("aborted continue BaseSHA=%q PatchVerified=%v, want BaseSHA=%q and PatchVerified=false", resSetupFail.BaseSHA, resSetupFail.PatchVerified, res1.BaseSHA)
	}

	// 3. Subsequent Continue 3-way merges onto advanced main: Round 1 leaves conflict markers (caught by
	// UnresolvedConflicts before repo checks), Round 2 resolves log.md while preserving merged shared.txt
	// and feature.txt, and finishes ReadyForPR against the new main SHA.
	var sawMergedShared, sawConflictLog string
	contAgent := &fakeAgent{t: t, steps: []step{
		{
			edit: func(t *testing.T, dir string) {
				bShared, rerr := os.ReadFile(filepath.Join(dir, "shared.txt"))
				if rerr != nil {
					t.Fatal(rerr)
				}
				sawMergedShared = string(bShared)
				bLog, rerr := os.ReadFile(filepath.Join(dir, "log.md"))
				if rerr != nil {
					t.Fatal(rerr)
				}
				sawConflictLog = string(bLog)
			},
			outcome: "done",
		},
		{
			edit:    write("log.md", "# Log\n\n## 2026-11-16\n- seed log\n- upstream log\n\n## 2026-11-15\n- initial\n"),
			outcome: "done",
		},
	}}
	rev := &fakeReviewer{results: []string{clean}}
	resOK, err := Execute(context.Background(), contTask, config(), ly,
		withBaseFiles(newDeps(t, contAgent, rev, checkScript{}), advanceMain))
	if err != nil || resOK.Outcome != task.ReadyForPR {
		t.Fatalf("continue 3-way merge = %+v, %v", resOK, err)
	}
	if resOK.BaseSHA == "" || resOK.BaseSHA == res1.BaseSHA || resOK.MergeParent != "" || resOK.CleanMerge {
		t.Fatalf("resOK = %+v; want new BaseSHA != %q, empty MergeParent, CleanMerge=false", resOK, res1.BaseSHA)
	}
	if !strings.Contains(sawMergedShared, "top-upstream") || !strings.Contains(sawMergedShared, "bottom-seed") {
		t.Fatalf("shared.txt did not 3-way merge cleanly:\n%s", sawMergedShared)
	}
	if !strings.Contains(sawConflictLog, "<<<<<<< HEAD") || !strings.Contains(sawConflictLog, "seed log") || !strings.Contains(sawConflictLog, "upstream log") {
		t.Fatalf("log.md missing 3-way conflict markers in Round 1:\n%s", sawConflictLog)
	}
	p0 := contAgent.prompts[0]
	if !strings.Contains(p0, "Say hello properly.") || !strings.Contains(p0, "has advanced since the previous run's saved patch was created") || !strings.Contains(p0, "- log.md") || !strings.Contains(p0, "change-a-001.diff") {
		t.Fatalf("Round 1 resume prompt missing LAST-REPORT, CONFLICTS, or DIFF-MANIFEST:\n%s", p0)
	}
	if len(resOK.Rounds) != 2 || resOK.Rounds[0].Verdict != "unresolved conflict markers" {
		t.Fatalf("rounds = %+v; want Round 1 verdict 'unresolved conflict markers'", resOK.Rounds)
	}
	if len(rev.bases) != 1 || rev.bases[0] != resOK.BaseSHA {
		t.Fatalf("reviewer bases = %v, want [%s]", rev.bases, resOK.BaseSHA)
	}
	finalPatch, err := os.ReadFile(filepath.Join(ly.For(contTask.ID).Out, "change.patch"))
	if err != nil || !strings.Contains(string(finalPatch), "+new feature") || !strings.Contains(string(finalPatch), "+- seed log") {
		t.Fatalf("final change.patch = %q, %v", finalPatch, err)
	}

	// 4. Protected-path 3-way conflict (and clean upstream rename into a protected path) stops NeedsHuman before calling agy and preserves BaseSHA + change.patch.
	layoutProt := layout.Layout{Work: t.TempDir(), State: t.TempDir()}
	resSeedProt, err := Execute(context.Background(), first, config(), layoutProt,
		withBaseFiles(newDeps(t, &fakeAgent{t: t, steps: []step{{edit: write("shared.txt", "top-1\n\n\n\nbottom-seed\n"), outcome: "done", tokens: 10_000}}}, &fakeReviewer{results: []string{blocking}}, checkScript{}), nil))
	if err != nil || resSeedProt.Patch != "change.patch" {
		t.Fatalf("seed prot run = %+v, %v", resSeedProt, err)
	}
	protDeps := withBaseFiles(newDeps(t, idle, &fakeReviewer{}, checkScript{}), advanceMain)
	protDeps.PrepareSeedMerge = func(_ context.Context, _, _, _, _, _ string, _ func(string) bool, _ gitx.Repo) (gitx.MergePrep, error) {
		return gitx.MergePrep{ProtectedConflicts: []string{".github/workflows/check.yml"}}, nil
	}
	resProtConflict, err := Execute(context.Background(), contTask, config(), layoutProt, protDeps)
	if err != nil || resProtConflict.Outcome != task.NeedsHuman || !strings.Contains(resProtConflict.Reason, "conflicted on protected paths") || len(idle.prompts) != 0 {
		t.Fatalf("protected conflict continue = %+v, %v, calls = %d", resProtConflict, err, len(idle.prompts))
	}
	if resProtConflict.BaseSHA != resSeedProt.BaseSHA || resProtConflict.Patch != "change.patch" {
		t.Fatalf("protected conflict continue BaseSHA=%q Patch=%q, want %q and change.patch", resProtConflict.BaseSHA, resProtConflict.Patch, resSeedProt.BaseSHA)
	}
	renameToProtected := func(ctx context.Context, repo gitx.Repo) error {
		if merr := os.MkdirAll(filepath.Join(repo.WorkTree, ".github"), 0o700); merr != nil {
			return merr
		}
		if rerr := runTestGitRepo(ctx, repo, "2026-10-13T12:11:00Z", "mv", "shared.txt", ".github/policy.txt"); rerr != nil {
			return rerr
		}
		return runTestGitRepo(ctx, repo, "2026-10-13T12:11:00Z", "commit", "-q", "-m", "rename-to-protected")
	}
	resRenameProt, err := Execute(context.Background(), contTask, config(), layoutProt,
		withBaseFiles(newDeps(t, idle, &fakeReviewer{}, checkScript{}), renameToProtected))
	if err != nil || resRenameProt.Outcome != task.NeedsHuman || !strings.Contains(resRenameProt.Reason, "merging saved patch onto updated base touched protected paths") || len(idle.prompts) != 0 {
		t.Fatalf("rename into protected path = %+v, %v, calls = %d", resRenameProt, err, len(idle.prompts))
	}
	if resRenameProt.BaseSHA != resSeedProt.BaseSHA || resRenameProt.Patch != "change.patch" {
		t.Fatalf("rename into protected path BaseSHA=%q Patch=%q, want %q and change.patch", resRenameProt.BaseSHA, resRenameProt.Patch, resSeedProt.BaseSHA)
	}
	if _, serr := os.Stat(filepath.Join(layoutProt.For(contTask.ID).Out, "change.patch")); serr != nil {
		t.Fatalf("safe seed patch deleted after merged-tree protected rename: %v", serr)
	}

	// 5. Clean 3-way seed merge (zero conflicts, running runInitialMergeSetup) plus applySeedMerge error/safety paths.
	advanceCleanOnly := func(ctx context.Context, repo gitx.Repo) error {
		write("shared.txt", "top-upstream\n\n\n\nbottom-1\n")(t, repo.WorkTree)
		if err := runTestGitRepo(ctx, repo, "2026-10-13T12:12:00Z", "add", "-A"); err != nil {
			return err
		}
		return runTestGitRepo(ctx, repo, "2026-10-13T12:12:00Z", "commit", "-q", "-m", "main-clean-advance")
	}
	layoutClean := layout.Layout{Work: t.TempDir(), State: t.TempDir()}
	_, err = Execute(context.Background(), first, config(), layoutClean,
		withBaseFiles(newDeps(t, &fakeAgent{t: t, steps: []step{{edit: write("shared.txt", "top-1\n\n\n\nbottom-seed\n"), outcome: "done", tokens: 10_000}}}, &fakeReviewer{results: []string{blocking}}, checkScript{}), nil))
	if err != nil {
		t.Fatal(err)
	}
	// PrepareSeedMerge error path preserves checkpoint at seed base.
	errDeps := withBaseFiles(newDeps(t, idle, &fakeReviewer{}, checkScript{}), advanceCleanOnly)
	errDeps.PrepareSeedMerge = func(_ context.Context, _, _, _, _, _ string, _ func(string) bool, _ gitx.Repo) (gitx.MergePrep, error) {
		return gitx.MergePrep{}, errors.New("boom")
	}
	resMergeErr, err := Execute(context.Background(), contTask, config(), layoutClean, errDeps)
	if err != nil || resMergeErr.Outcome != task.Failed || !strings.Contains(resMergeErr.Reason, "prepare saved patch merge: boom") {
		t.Fatalf("PrepareSeedMerge error = %+v, %v", resMergeErr, err)
	}
	// Clean 3-way seed merge succeeds in 1 round with zero conflicts.
	cleanAgent := &fakeAgent{t: t, steps: []step{{edit: write("shared.txt", "top-upstream\n\n\n\nbottom-seed-fixed\n"), outcome: "done"}}}
	resCleanOK, err := Execute(context.Background(), contTask, config(), layoutClean,
		withBaseFiles(newDeps(t, cleanAgent, &fakeReviewer{results: []string{clean}}, checkScript{}), advanceCleanOnly))
	if err != nil || resCleanOK.Outcome != task.ReadyForPR {
		t.Fatalf("clean 3-way continue = %+v, %v", resCleanOK, err)
	}

	// Bad hunk against recorded seed BaseSHA and credential-bearing seed patch against seed BaseSHA.
	for _, tc := range []struct {
		patch string
		want  string
	}{
		{
			patch: "diff --git a/shared.txt b/shared.txt\n--- a/shared.txt\n+++ b/shared.txt\n@@ -1 +1 @@\n-nonexistent\n+changed\n",
			want:  "saved patch does not apply to its recorded base",
		},
		{
			patch: "diff --git a/feature.txt b/feature.txt\nnew file mode 100644\n--- /dev/null\n+++ b/feature.txt\n@@ -0,0 +1 @@\n+key=" + "AKIA" + strings.Repeat("Z", 16) + "\n",
			want:  "saved patch adds what looks like a credential",
		},
	} {
		layoutBad := layout.Layout{Work: t.TempDir(), State: t.TempDir()}
		resSeedBad, serr := Execute(context.Background(), first, config(), layoutBad,
			withBaseFiles(newDeps(t, &fakeAgent{t: t, steps: []step{{edit: write("feature.txt", "ok\n"), outcome: "done", tokens: 10_000}}}, &fakeReviewer{results: []string{blocking}}, checkScript{}), nil))
		if serr != nil || resSeedBad.BaseSHA == "" {
			t.Fatalf("seed bad setup = %+v, %v", resSeedBad, serr)
		}
		if werr := os.WriteFile(filepath.Join(layoutBad.For(contTask.ID).Out, "change.patch"), []byte(tc.patch), 0o600); werr != nil {
			t.Fatal(werr)
		}
		resBad, serr := Execute(context.Background(), contTask, config(), layoutBad,
			withBaseFiles(newDeps(t, idle, &fakeReviewer{}, checkScript{}), advanceCleanOnly))
		if serr != nil || resBad.Outcome != task.NeedsHuman || !strings.Contains(resBad.Reason, tc.want) {
			t.Fatalf("bad seed (%s) = %+v, %v", tc.want, resBad, serr)
		}
	}
}

func TestContinueDirectApplyFallbackChecksConflictMarkers(t *testing.T) {
	t.Parallel()
	conflictPatch := "diff --git a/notes.txt b/notes.txt\nnew file mode 100644\n--- /dev/null\n+++ b/notes.txt\n@@ -0,0 +1,5 @@\n+<<<<<<< HEAD\n+seed line\n+=======\n+upstream line\n+>>>>>>> main\n"
	missingBase := strings.Repeat("a", 40)

	writeConflictSeed := func(tk task.Task) layout.Layout {
		ly := layout.Layout{Work: t.TempDir(), State: t.TempDir()}
		outDir := ly.For(tk.ID).Out
		if err := os.MkdirAll(outDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(outDir, "change.patch"), []byte(conflictPatch), 0o600); err != nil {
			t.Fatal(err)
		}
		seedRes, err := json.Marshal(task.Result{
			TaskID:        tk.ID,
			Repo:          tk.Repo,
			Ticket:        tk.Ticket,
			BaseSHA:       missingBase,
			Outcome:       task.NeedsHuman,
			Reason:        "stopped with unresolved conflict markers",
			Patch:         "change.patch",
			PatchVerified: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(outDir, "result.json"), seedRes, 0o600); err != nil {
			t.Fatal(err)
		}
		return ly
	}

	// 1. When seed baseSHA cannot be fetched and applySeed falls back to direct Apply,
	// conflict markers inside change.patch are surfaced in Round 1's CONFLICTS fence and
	// block checks/review/publishing (stopping NeedsHuman immediately when MaxCheckFixes=0).
	noFixTask := newTask()
	noFixTask.Resume = true
	noFixTask.Budget.MaxCheckFixes = ptr(0)
	layoutNoFix := writeConflictSeed(noFixTask)
	noFixAgent := &fakeAgent{t: t, steps: []step{{outcome: "done"}}}
	noFixRev := &fakeReviewer{results: []string{clean}}
	resNoFix, err := Execute(context.Background(), noFixTask, config(), layoutNoFix, newDeps(t, noFixAgent, noFixRev, checkScript{}))
	if err != nil || resNoFix.Outcome != task.NeedsHuman || !strings.Contains(resNoFix.Reason, "unresolved conflict markers: notes.txt") {
		t.Fatalf("direct apply fallback (maxCheckFixes=0) = %+v, %v", resNoFix, err)
	}
	if len(noFixAgent.prompts) != 1 || !strings.Contains(noFixAgent.prompts[0], "- notes.txt") {
		t.Fatalf("Round 1 prompt missing CONFLICTS notes.txt:\n%v", noFixAgent.prompts)
	}
	if len(resNoFix.Rounds) != 1 || resNoFix.Rounds[0].Verdict != "unresolved conflict markers" || len(resNoFix.Rounds[0].Checks) != 0 {
		t.Fatalf("rounds = %+v; want pre-check unresolved conflict markers with 0 checks run", resNoFix.Rounds)
	}
	if len(noFixRev.bases) != 0 {
		t.Fatalf("reviewer called %d times despite unresolved conflict markers", len(noFixRev.bases))
	}

	// 2. With repair turns allowed, leaving markers in Round 1 triggers conflict feedback,
	// and resolving notes.txt in Round 2 lets checks and review finish ReadyForPR.
	fixTask := newTask()
	fixTask.Resume = true
	fixTask.Budget.MaxCheckFixes = ptr(2)
	layoutFix := writeConflictSeed(fixTask)
	fixAgent := &fakeAgent{t: t, steps: []step{
		{outcome: "done"},
		{edit: write("notes.txt", "seed line\nupstream line\n"), outcome: "done"},
	}}
	fixRev := &fakeReviewer{results: []string{clean}}
	resFix, err := Execute(context.Background(), fixTask, config(), layoutFix, newDeps(t, fixAgent, fixRev, checkScript{}))
	if err != nil || resFix.Outcome != task.ReadyForPR || len(resFix.Rounds) != 2 {
		t.Fatalf("direct apply fallback (resolved round 2) = %+v, %v", resFix, err)
	}
	if resFix.Rounds[0].Verdict != "unresolved conflict markers" || len(resFix.Rounds[0].Checks) != 0 {
		t.Fatalf("Round 1 = %+v; want unresolved conflict markers before checks", resFix.Rounds[0])
	}
	if !strings.Contains(fixAgent.prompts[1], "notes.txt") || !strings.Contains(fixAgent.prompts[1], "Unresolved 3-way merge conflict markers") || len(fixRev.bases) != 1 {
		t.Fatalf("prompts[1] missing conflict feedback for notes.txt or reviewer not called once (calls=%d):\n%s", len(fixRev.bases), fixAgent.prompts[1])
	}

	// 3. Even after the agent resolves notes.txt, if a check script leaves conflict markers
	// behind, the post-check gate stops NeedsHuman before review or publishing.
	postTask := newTask()
	postTask.Resume = true
	layoutPost := writeConflictSeed(postTask)
	postAgent := &fakeAgent{t: t, steps: []step{
		{edit: write("notes.txt", "resolved\n"), outcome: "done"},
	}}
	postRev := &fakeReviewer{results: []string{clean}}
	postCS := checkScript{effect: map[string]func(t *testing.T, dir string){
		"build": write("notes.txt", "<<<<<<< HEAD\nbroken\n=======\nby check\n>>>>>>> main\n"),
	}}
	resPost, err := Execute(context.Background(), postTask, config(), layoutPost, newDeps(t, postAgent, postRev, postCS))
	if err != nil || resPost.Outcome != task.NeedsHuman || !strings.Contains(resPost.Reason, "running the checks left unresolved conflict markers: notes.txt") {
		t.Fatalf("direct apply fallback (post-check markers) = %+v, %v", resPost, err)
	}
	if len(resPost.Rounds) != 1 || resPost.Rounds[0].Verdict != "checks left conflict markers" || len(postRev.bases) != 0 {
		t.Fatalf("rounds = %+v, reviewer calls = %d", resPost.Rounds, len(postRev.bases))
	}
}

func TestContinueThreeWayMergeDetectsSavedConflictMarkers(t *testing.T) {
	t.Parallel()
	ly := layout.Layout{Work: t.TempDir(), State: t.TempDir()}
	var seedBase string
	contTask := newTask()
	contTask.Resume = true
	contTask.Budget.MaxCheckFixes = ptr(2)

	savedMarkerPatch := "diff --git a/notes.txt b/notes.txt\n--- a/notes.txt\n+++ b/notes.txt\n@@ -1 +1,5 @@\n-line 1\n+<<<<<<< HEAD\n+seed edit\n+=======\n+prior conflict\n+>>>>>>> main\n"

	baseDeps := newDeps(t, nil, nil, checkScript{})
	origClone := baseDeps.Clone
	seedDepsClone := func(ctx context.Context, url, branch string, repo gitx.Repo) error {
		if err := origClone(ctx, url, branch, repo); err != nil {
			return err
		}
		write("notes.txt", "line 1\n")(t, repo.WorkTree)
		write("unrelated.txt", "v1\n")(t, repo.WorkTree)
		if err := runTestGitRepo(ctx, repo, "2026-10-13T12:05:00Z", "add", "-A"); err != nil {
			return err
		}
		if err := runTestGitRepo(ctx, repo, "2026-10-13T12:05:00Z", "commit", "-q", "-m", "seed-base"); err != nil {
			return err
		}
		var err error
		seedBase, err = repo.HeadSHA(ctx)
		return err
	}

	// Capture deterministic seedBase first without advancing unrelated.txt.
	seedRepo := gitx.Repo{GitDir: filepath.Join(t.TempDir(), "git"), WorkTree: t.TempDir()}
	if err := seedDepsClone(context.Background(), "", "main", seedRepo); err != nil {
		t.Fatal(err)
	}

	outDir := ly.For(contTask.ID).Out
	if err := os.MkdirAll(outDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outDir, "change.patch"), []byte(savedMarkerPatch), 0o600); err != nil {
		t.Fatal(err)
	}
	seedRes, err := json.Marshal(task.Result{
		TaskID:        contTask.ID,
		Repo:          contTask.Repo,
		Ticket:        contTask.Ticket,
		BaseSHA:       seedBase,
		Outcome:       task.NeedsHuman,
		Reason:        "stopped with unresolved conflict markers",
		Patch:         "change.patch",
		PatchVerified: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outDir, "result.json"), seedRes, 0o600); err != nil {
		t.Fatal(err)
	}

	var sawUnrelated string
	contAgent := &fakeAgent{t: t, steps: []step{
		{
			edit: func(t *testing.T, dir string) {
				b, rerr := os.ReadFile(filepath.Join(dir, "unrelated.txt"))
				if rerr != nil {
					t.Fatal(rerr)
				}
				sawUnrelated = string(b)
			},
			outcome: "done",
		},
		{edit: write("notes.txt", "resolved line\n"), outcome: "done"},
	}}
	rev := &fakeReviewer{results: []string{clean}}
	d := newDeps(t, contAgent, rev, checkScript{})
	d.Clone = func(ctx context.Context, url, branch string, repo gitx.Repo) error {
		if err := seedDepsClone(ctx, url, branch, repo); err != nil {
			return err
		}
		write("unrelated.txt", "v2\n")(t, repo.WorkTree)
		if err := runTestGitRepo(ctx, repo, "2026-10-13T12:10:00Z", "add", "-A"); err != nil {
			return err
		}
		return runTestGitRepo(ctx, repo, "2026-10-13T12:10:00Z", "commit", "-q", "-m", "upstream-unrelated")
	}

	res, err := Execute(context.Background(), contTask, config(), ly, d)
	if err != nil || res.Outcome != task.ReadyForPR || len(res.Rounds) != 2 {
		t.Fatalf("continue merge with saved conflict markers = %+v, %v", res, err)
	}
	if sawUnrelated != "v2\n" {
		t.Fatalf("unrelated.txt = %q; want upstream clean merge v2", sawUnrelated)
	}
	if !strings.Contains(contAgent.prompts[0], "- notes.txt") || !strings.Contains(contAgent.prompts[0], "change-a-001.diff") {
		t.Fatalf("Round 1 prompt missing CONFLICTS notes.txt or DIFF-MANIFEST:\n%s", contAgent.prompts[0])
	}
	if res.Rounds[0].Verdict != "unresolved conflict markers" || len(res.Rounds[0].Checks) != 0 {
		t.Fatalf("Round 1 = %+v; want unresolved conflict markers before checks", res.Rounds[0])
	}
	if !strings.Contains(contAgent.prompts[1], "notes.txt") || !strings.Contains(contAgent.prompts[1], "Unresolved 3-way merge conflict markers") || len(rev.bases) != 1 || rev.bases[0] != res.BaseSHA || res.BaseSHA == seedBase {
		t.Fatalf("Round 2 feedback or review = %+v, bases=%v, prompt[1]:\n%s", res, rev.bases, contAgent.prompts[1])
	}
}

type binaryConflictFixture struct {
	src    string
	cfg    repoconfig.Config
	layout layout.Layout
	b1     string
	b2     string
	res2   task.Result
	gitRun func(dir string, args ...string) string
	deps   func(agent *fakeAgent, reviewer *fakeReviewer) Deps
}

func setupBinaryConflictFixture(t *testing.T) binaryConflictFixture {
	t.Helper()
	gitRun := func(dir string, args ...string) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...)
		proc.Group(cmd, 5*time.Second)
		cmd.Dir = dir
		cmd.Env = append(testEnv(), "GIT_AUTHOR_DATE=2026-10-13T12:00:00Z", "GIT_COMMITTER_DATE=2026-10-13T12:00:00Z")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}

	src := t.TempDir()
	gitRun(src, "init", "-q", "-b", "main")
	write("AGENTS.md", "rules\n")(t, src)
	write("site.txt", "hi\n")(t, src)
	write(".github/workflows/check.yml", "on: pull_request\n")(t, src)
	writeBytes("bin.dat", []byte{0x00, 0x01, 0x02, 0x03})(t, src)
	gitRun(src, "add", "-A")
	gitRun(src, "commit", "-q", "-m", "base b1")
	b1 := gitRun(src, "rev-parse", "HEAD")

	cfg := config()
	cfg.CloneURL = src
	root := t.TempDir()
	ly := layout.Layout{Work: filepath.Join(root, "work"), State: filepath.Join(root, "state")}

	makeDeps := func(agent *fakeAgent, reviewer *fakeReviewer) Deps {
		d := newDeps(t, agent, reviewer, checkScript{})
		d.Clone = func(ctx context.Context, _, branch string, repo gitx.Repo) error {
			if err := os.MkdirAll(filepath.Dir(repo.GitDir), 0o700); err != nil {
				return err
			}
			cmd := exec.CommandContext(ctx, "git", "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false", "clone", "--quiet", "--branch", branch, "--separate-git-dir="+repo.GitDir, "--", src, repo.WorkTree)
			proc.Group(cmd, 5*time.Second)
			cmd.Env = testEnv()
			if out, err := cmd.CombinedOutput(); err != nil {
				return fmt.Errorf("%v: %s", err, out)
			}
			return nil
		}
		return d
	}

	// Run 1 modifies bin.dat on b1 and crashes to leave a saved checkpoint.
	tk1 := newTask()
	agent1 := &fakeAgent{t: t, steps: []step{
		{edit: writeBytes("bin.dat", []byte{0x00, 0x04, 0x05, 0x06}), status: "SUCCESS", noUsage: true, convID: "-"},
	}}
	res1, err := Execute(context.Background(), tk1, cfg, ly, makeDeps(agent1, &fakeReviewer{}))
	if err != nil || res1.Outcome != task.Failed || res1.BaseSHA != b1 || res1.Patch != "change.patch" {
		t.Fatalf("attempt 1 = %+v, err=%v", res1, err)
	}

	// Upstream advances main to b2 modifying the same binary file.
	writeBytes("bin.dat", []byte{0x00, 0xaa, 0xbb, 0xcc})(t, src)
	gitRun(src, "add", "-A")
	gitRun(src, "commit", "-q", "-m", "upstream b2 binary")
	b2 := gitRun(src, "rev-parse", "HEAD")

	// Continue #1 merges b1+patch onto b2 with a markerless binary conflict and stops unresolved.
	tk2 := newTask()
	tk2.Resume = true
	tk2.Budget.MaxCheckFixes = ptr(1)
	agent2 := &fakeAgent{t: t, steps: []step{
		{edit: write("notes.txt", "unrelated\n"), outcome: "done"},
		{outcome: "done"},
	}}
	rev2 := &fakeReviewer{results: []string{clean}}
	res2, err := Execute(context.Background(), tk2, cfg, ly, makeDeps(agent2, rev2))
	if err != nil {
		t.Fatalf("continue #1 Execute: %v", err)
	}
	if res2.Outcome != task.NeedsHuman || !strings.Contains(res2.Reason, "bin.dat") || res2.BaseSHA != b2 || res2.Patch != "change.patch" {
		t.Fatalf("continue #1 = %+v; want NeedsHuman with bin.dat at %s", res2, b2)
	}
	if mc := res2.MarkerlessConflicts["bin.dat"]; mc.PrepEntry == "" && mc.HeadOID == "" {
		t.Fatalf("continue #1 MarkerlessConflicts = %+v; want bin.dat persisted", res2.MarkerlessConflicts)
	}
	if len(rev2.envs) != 0 {
		t.Fatalf("continue #1 invoked reviewer %d times despite unresolved binary conflict", len(rev2.envs))
	}

	return binaryConflictFixture{
		src:    src,
		cfg:    cfg,
		layout: ly,
		b1:     b1,
		b2:     b2,
		res2:   res2,
		gitRun: gitRun,
		deps:   makeDeps,
	}
}

func TestContinuePersistsAndBlocksUnresolvedMarkerlessConflict(t *testing.T) {
	t.Parallel()
	fx := setupBinaryConflictFixture(t)

	// Continue #2 on the same base (b2) takes the direct-apply path and must keep blocking
	// even if the agent makes no edits or edits only an unrelated file.
	tk3 := newTask()
	tk3.Resume = true
	tk3.Budget.MaxCheckFixes = ptr(1)
	agent3 := &fakeAgent{t: t, steps: []step{
		{outcome: "done"},
		{edit: write("notes.txt", "still unrelated\n"), outcome: "done"},
	}}
	rev3 := &fakeReviewer{results: []string{clean}}
	res3, err := Execute(context.Background(), tk3, fx.cfg, fx.layout, fx.deps(agent3, rev3))
	if err != nil {
		t.Fatalf("continue #2 Execute: %v", err)
	}
	if res3.Outcome != task.NeedsHuman || !strings.Contains(res3.Reason, "bin.dat") || res3.PatchVerified {
		t.Fatalf("continue #2 = %+v; want NeedsHuman blocking on bin.dat", res3)
	}
	if len(rev3.envs) != 0 {
		t.Fatalf("continue #2 reached review %d times despite unresolved bin.dat", len(rev3.envs))
	}
	if !strings.Contains(agent3.prompts[0], "<<<CONFLICTS-") || !strings.Contains(agent3.prompts[0], "bin.dat") {
		t.Fatalf("continue #2 prompt missing CONFLICTS bin.dat:\n%s", agent3.prompts[0])
	}
	if !strings.Contains(agent3.prompts[1], "bin.dat") {
		t.Fatalf("continue #2 follow-up missing bin.dat:\n%s", agent3.prompts[1])
	}
	if mc := res3.MarkerlessConflicts["bin.dat"]; mc.PrepEntry == "" && mc.HeadOID == "" {
		t.Fatalf("continue #2 MarkerlessConflicts = %+v; want bin.dat retained", res3.MarkerlessConflicts)
	}

	// Pre-BaseSHA clone abort on a binary checkpoint keeps the existing
	// out/result.json (and its MarkerlessConflicts) intact on disk.
	tkCloneAbort := newTask()
	tkCloneAbort.Resume = true
	dCloneAbort := fx.deps(&fakeAgent{t: t}, &fakeReviewer{})
	dCloneAbort.Clone = func(context.Context, string, string, gitx.Repo) error {
		return errors.New("clone offline")
	}
	resCloneAbort, err := Execute(context.Background(), tkCloneAbort, fx.cfg, fx.layout, dCloneAbort)
	if err != nil {
		t.Fatalf("continue clone abort Execute: %v", err)
	}
	if resCloneAbort.Outcome != task.Failed || !resCloneAbort.KeptCheckpoint || resCloneAbort.Patch != "" {
		t.Fatalf("continue clone abort = %+v; want Failed keeping checkpoint", resCloneAbort)
	}
	keptRaw, err := os.ReadFile(filepath.Join(fx.layout.For(tkCloneAbort.ID).Out, "result.json"))
	if err != nil {
		t.Fatalf("read kept result.json: %v", err)
	}
	var keptRes task.Result
	if err := json.Unmarshal(keptRaw, &keptRes); err != nil {
		t.Fatalf("unmarshal kept result.json: %v", err)
	}
	if keptRes.Patch != "change.patch" || keptRes.BaseSHA != fx.b2 {
		t.Fatalf("kept result = %+v; want change.patch at %s", keptRes, fx.b2)
	}
	if mc := keptRes.MarkerlessConflicts["bin.dat"]; mc.PrepEntry == "" && mc.HeadOID == "" {
		t.Fatalf("kept result dropped MarkerlessConflicts: %+v", keptRes.MarkerlessConflicts)
	}

	// Post-clone abort restoring r.seed.patch also preserves MarkerlessConflicts.
	tkAbort := newTask()
	tkAbort.Resume = true
	dAbort := fx.deps(&fakeAgent{t: t}, &fakeReviewer{})
	dAbort.Exec = func(context.Context, string, []string, []string, io.Writer) error {
		return errors.New("setup offline")
	}
	resAbort, err := Execute(context.Background(), tkAbort, fx.cfg, fx.layout, dAbort)
	if err != nil {
		t.Fatalf("continue abort Execute: %v", err)
	}
	if resAbort.Outcome != task.Failed || resAbort.Patch != "change.patch" || resAbort.BaseSHA != fx.b2 {
		t.Fatalf("continue abort = %+v; want Failed restoring change.patch at %s", resAbort, fx.b2)
	}
	if mc := resAbort.MarkerlessConflicts["bin.dat"]; mc.PrepEntry == "" && mc.HeadOID == "" {
		t.Fatalf("continue abort dropped MarkerlessConflicts: %+v", resAbort.MarkerlessConflicts)
	}

	// Continue #4 rejects conflict markers introduced in changed files or while
	// repairing bin.dat, then resolves bin.dat and publishes cleanly with
	// MarkerlessConflicts cleared.
	tk4 := newTask()
	tk4.Resume = true
	tk4.Budget.MaxCheckFixes = ptr(2)
	agent4 := &fakeAgent{t: t, steps: []step{
		{edit: write("notes.txt", "<<<<<<< HEAD\na\n=======\nb\n>>>>>>> main\n"), outcome: "done"},
		{edit: func(t *testing.T, dir string) {
			write("notes.txt", "clean\n")(t, dir)
			write("bin.dat", "<<<<<<< HEAD\nx\n=======\ny\n>>>>>>> main\n")(t, dir)
		}, outcome: "done"},
		{edit: writeBytes("bin.dat", []byte{0x00, 0xde, 0xad, 0xbe}), outcome: "done"},
	}}
	rev4 := &fakeReviewer{results: []string{clean}}
	res4, err := Execute(context.Background(), tk4, fx.cfg, fx.layout, fx.deps(agent4, rev4))
	if err != nil {
		t.Fatalf("continue #4 Execute: %v", err)
	}
	if res4.Outcome != task.ReadyForPR || len(res4.MarkerlessConflicts) != 0 || len(rev4.envs) != 1 {
		t.Fatalf("continue #4 = %+v, reviews=%d; want ReadyForPR with cleared MarkerlessConflicts", res4, len(rev4.envs))
	}
	if len(agent4.prompts) != 3 {
		t.Fatalf("continue #4 prompt count = %d, want 3", len(agent4.prompts))
	}
	if !strings.Contains(agent4.prompts[1], "Unresolved 3-way merge conflict markers") || !strings.Contains(agent4.prompts[1], "notes.txt") || !strings.Contains(agent4.prompts[1], "bin.dat") {
		t.Fatalf("continue #4 follow-up #1 = %q; want notes.txt markers and unresolved bin.dat", agent4.prompts[1])
	}
	if !strings.Contains(agent4.prompts[2], "Unresolved 3-way merge conflict markers") || !strings.Contains(agent4.prompts[2], "bin.dat") {
		t.Fatalf("continue #4 follow-up #2 = %q; want bin.dat conflict markers", agent4.prompts[2])
	}
}

func TestContinueKeepsMarkerlessSnapshotAcrossIntermediateTextMarkers(t *testing.T) {
	t.Parallel()
	runMarkersCheckpoint := func(t *testing.T, fx binaryConflictFixture) {
		t.Helper()
		tk := newTask()
		tk.Resume = true
		tk.Budget.MaxCheckFixes = ptr(0)
		agent := &fakeAgent{t: t, steps: []step{
			{edit: write("bin.dat", "<<<<<<< HEAD\nx\n=======\ny\n>>>>>>> main\n"), outcome: "done"},
		}}
		rev := &fakeReviewer{results: []string{clean}}
		res, err := Execute(context.Background(), tk, fx.cfg, fx.layout, fx.deps(agent, rev))
		if err != nil {
			t.Fatalf("checkpoint text markers Execute: %v", err)
		}
		if res.Outcome != task.NeedsHuman || !strings.Contains(res.Reason, "bin.dat") || res.Patch != "change.patch" {
			t.Fatalf("checkpoint text markers = %+v; want NeedsHuman with bin.dat and saved change.patch", res)
		}
		if mc := res.MarkerlessConflicts["bin.dat"]; mc.PrepEntry == "" && mc.HeadOID == "" {
			t.Fatalf("checkpoint text markers dropped MarkerlessConflicts: %+v", res.MarkerlessConflicts)
		}
		if len(rev.envs) != 0 {
			t.Fatalf("checkpoint text markers invoked reviewer %d times", len(rev.envs))
		}
	}

	assertRestoreBlocksThenResolves := func(t *testing.T, fx binaryConflictFixture, wantBase string) {
		t.Helper()
		// Restoring Run 1's original binary bytes after intermediate text markers must still block.
		tkRestore := newTask()
		tkRestore.Resume = true
		tkRestore.Budget.MaxCheckFixes = ptr(1)
		agentRestore := &fakeAgent{t: t, steps: []step{
			{edit: writeBytes("bin.dat", []byte{0x00, 0x04, 0x05, 0x06}), outcome: "done"},
			{outcome: "done"},
		}}
		revRestore := &fakeReviewer{results: []string{clean}}
		resRestore, err := Execute(context.Background(), tkRestore, fx.cfg, fx.layout, fx.deps(agentRestore, revRestore))
		if err != nil {
			t.Fatalf("restore original binary Execute: %v", err)
		}
		if resRestore.Outcome != task.NeedsHuman || !strings.Contains(resRestore.Reason, "bin.dat") || resRestore.BaseSHA != wantBase || resRestore.PatchVerified {
			t.Fatalf("restore original binary = %+v; want NeedsHuman blocking on bin.dat at %s", resRestore, wantBase)
		}
		if len(revRestore.envs) != 0 {
			t.Fatalf("restore original binary invoked reviewer %d times", len(revRestore.envs))
		}
		if mc := resRestore.MarkerlessConflicts["bin.dat"]; mc.PrepEntry == "" && mc.HeadOID == "" {
			t.Fatalf("restore original binary dropped MarkerlessConflicts: %+v", resRestore.MarkerlessConflicts)
		}
		if len(agentRestore.prompts) != 2 || !strings.Contains(agentRestore.prompts[0], "<<<CONFLICTS-") || !strings.Contains(agentRestore.prompts[0], "bin.dat") || !strings.Contains(agentRestore.prompts[1], "bin.dat") {
			t.Fatalf("restore original binary prompts = %q; want CONFLICTS and follow-up referencing bin.dat", agentRestore.prompts)
		}

		// A genuinely resolved value matching neither snapshot and with no markers clears the entry.
		tkResolve := newTask()
		tkResolve.Resume = true
		tkResolve.Budget.MaxCheckFixes = ptr(1)
		agentResolve := &fakeAgent{t: t, steps: []step{
			{edit: writeBytes("bin.dat", []byte{0x00, 0xde, 0xad, 0xbe}), outcome: "done"},
		}}
		revResolve := &fakeReviewer{results: []string{clean}}
		resResolve, err := Execute(context.Background(), tkResolve, fx.cfg, fx.layout, fx.deps(agentResolve, revResolve))
		if err != nil {
			t.Fatalf("resolve binary Execute: %v", err)
		}
		if resResolve.Outcome != task.ReadyForPR || len(resResolve.MarkerlessConflicts) != 0 || len(revResolve.envs) != 1 || resResolve.BaseSHA != wantBase {
			t.Fatalf("resolve binary = %+v, reviews=%d; want ReadyForPR with cleared MarkerlessConflicts at %s", resResolve, len(revResolve.envs), wantBase)
		}
	}

	t.Run("direct-apply continue on same base", func(t *testing.T) {
		fx := setupBinaryConflictFixture(t)
		runMarkersCheckpoint(t, fx)
		assertRestoreBlocksThenResolves(t, fx, fx.b2)
	})

	t.Run("3-way continue when main advances unrelated file", func(t *testing.T) {
		fx := setupBinaryConflictFixture(t)
		runMarkersCheckpoint(t, fx)

		write("unrelated.txt", "upstream update\n")(t, fx.src)
		fx.gitRun(fx.src, "add", "-A")
		fx.gitRun(fx.src, "commit", "-q", "-m", "upstream b3 unrelated")
		b3 := fx.gitRun(fx.src, "rev-parse", "HEAD")

		assertRestoreBlocksThenResolves(t, fx, b3)
	})
}

func TestContinueCarriesMarkerlessConflictWhenBaseAdvancesUnrelatedAndClearsWhenResolvedUpstream(t *testing.T) {
	t.Parallel()
	t.Run("carries unresolved markerless conflict when main moves unrelated file", func(t *testing.T) {
		fx := setupBinaryConflictFixture(t)
		write("unrelated.txt", "upstream update\n")(t, fx.src)
		fx.gitRun(fx.src, "add", "-A")
		fx.gitRun(fx.src, "commit", "-q", "-m", "upstream b3 unrelated")
		b3 := fx.gitRun(fx.src, "rev-parse", "HEAD")

		tk := newTask()
		tk.Resume = true
		tk.Budget.MaxCheckFixes = ptr(1)
		agent := &fakeAgent{t: t, steps: []step{
			{outcome: "done"},
			{outcome: "done"},
		}}
		rev := &fakeReviewer{results: []string{clean}}
		res, err := Execute(context.Background(), tk, fx.cfg, fx.layout, fx.deps(agent, rev))
		if err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if res.Outcome != task.NeedsHuman || !strings.Contains(res.Reason, "bin.dat") || res.BaseSHA != b3 {
			t.Fatalf("result = %+v; want NeedsHuman on bin.dat at %s", res, b3)
		}
		if len(rev.envs) != 0 || len(res.MarkerlessConflicts) == 0 {
			t.Fatalf("reviews=%d markerless=%+v; want 0 reviews and retained markerless conflict", len(rev.envs), res.MarkerlessConflicts)
		}
		if !strings.Contains(agent.prompts[0], "<<<CONFLICTS-") || !strings.Contains(agent.prompts[0], "bin.dat") {
			t.Fatalf("prompt missing carried bin.dat conflict:\n%s", agent.prompts[0])
		}
	})

	t.Run("does not falsely block when main converges binary file", func(t *testing.T) {
		fx := setupBinaryConflictFixture(t)
		// Upstream b3 sets bin.dat to the exact bytes saved in Run 1's patch.
		writeBytes("bin.dat", []byte{0x00, 0x04, 0x05, 0x06})(t, fx.src)
		fx.gitRun(fx.src, "add", "-A")
		fx.gitRun(fx.src, "commit", "-q", "-m", "upstream b3 converged binary")

		tk := newTask()
		tk.Resume = true
		agent := &fakeAgent{t: t, steps: []step{
			{edit: write("site.txt", "converged\n"), outcome: "done"},
		}}
		rev := &fakeReviewer{results: []string{clean}}
		res, err := Execute(context.Background(), tk, fx.cfg, fx.layout, fx.deps(agent, rev))
		if err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if res.Outcome != task.ReadyForPR || len(res.MarkerlessConflicts) != 0 || len(rev.envs) != 1 {
			t.Fatalf("result = %+v, reviews=%d; want ReadyForPR with cleared MarkerlessConflicts", res, len(rev.envs))
		}
	})
}

func TestMarkerlessOverflowStopsWithKeptCheckpoint(t *testing.T) {
	t.Parallel()
	overflow := make(map[string]task.MarkerlessConflict, workspace.MaxCheckpointEntries+1)
	for i := range workspace.MaxCheckpointEntries + 1 {
		overflow[fmt.Sprintf("f-%04d.bin", i)] = task.MarkerlessConflict{PrepEntry: "100644:aaa"}
	}
	tk := newTask()
	tk.Resume = true
	ly := layout.Layout{Work: filepath.Join(t.TempDir(), "work"), State: filepath.Join(t.TempDir(), "state")}
	outDir := ly.For(tk.ID).Out
	if err := os.MkdirAll(outDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outDir, "change.patch"), []byte("diff --git a/a b/a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	resJSON, err := json.Marshal(task.Result{
		TaskID:              tk.ID,
		Repo:                tk.Repo,
		Ticket:              tk.Ticket,
		Patch:               "change.patch",
		MarkerlessConflicts: overflow,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outDir, "result.json"), resJSON, 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := Execute(context.Background(), tk, config(), ly, newDeps(t, &fakeAgent{t: t}, &fakeReviewer{}, checkScript{}))
	if err != nil {
		t.Fatalf("Execute(overflow) err = %v", err)
	}
	if res.Outcome != task.NeedsHuman || !res.KeptCheckpoint || !strings.Contains(res.Reason, "exceeding limit") {
		t.Fatalf("Execute(overflow) = %+v; want NeedsHuman with KeptCheckpoint and limit error", res)
	}
}

type separatorConflictFixture struct {
	src    string
	cfg    repoconfig.Config
	layout layout.Layout
	b1     string
	b2     string
	res2   task.Result
	gitRun func(dir string, args ...string) string
	deps   func(agent *fakeAgent, reviewer *fakeReviewer) Deps
}

func setupSeparatorConflictFixture(t *testing.T) separatorConflictFixture {
	t.Helper()
	gitRun := func(dir string, args ...string) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...)
		proc.Group(cmd, 5*time.Second)
		cmd.Dir = dir
		cmd.Env = append(testEnv(), "GIT_AUTHOR_DATE=2026-10-13T12:00:00Z", "GIT_COMMITTER_DATE=2026-10-13T12:00:00Z")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}

	src := t.TempDir()
	gitRun(src, "init", "-q", "-b", "main")
	write("AGENTS.md", "rules\n")(t, src)
	write(".gitattributes", "*.short conflict-marker-size=5\n")(t, src)
	write("GUIDE.md", "Overview\n=======\n\nbase body\n\nFooter\n------\nkeep\n")(t, src)
	write("a.short", "base-short\n")(t, src)
	write("unrelated.txt", "v1\n")(t, src)
	write(".github/workflows/check.yml", "on: pull_request\n")(t, src)
	gitRun(src, "add", "-A")
	gitRun(src, "commit", "-q", "-m", "base b1")
	b1 := gitRun(src, "rev-parse", "HEAD")

	cfg := config()
	cfg.CloneURL = src
	root := t.TempDir()
	ly := layout.Layout{Work: filepath.Join(root, "work"), State: filepath.Join(root, "state")}

	makeDeps := func(agent *fakeAgent, reviewer *fakeReviewer) Deps {
		d := newDeps(t, agent, reviewer, checkScript{})
		d.Clone = func(ctx context.Context, _, branch string, repo gitx.Repo) error {
			if err := os.MkdirAll(filepath.Dir(repo.GitDir), 0o700); err != nil {
				return err
			}
			cmd := exec.CommandContext(ctx, "git", "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false", "clone", "--quiet", "--branch", branch, "--separate-git-dir="+repo.GitDir, "--", src, repo.WorkTree)
			proc.Group(cmd, 5*time.Second)
			cmd.Env = testEnv()
			if out, err := cmd.CombinedOutput(); err != nil {
				return fmt.Errorf("%v: %s", err, out)
			}
			return nil
		}
		return d
	}

	// Run 1 modifies GUIDE.md and a.short on b1 and crashes to leave a saved checkpoint.
	tk1 := newTask()
	agent1 := &fakeAgent{t: t, steps: []step{{
		edit: both(
			write("GUIDE.md", "Overview\n=======\n\nBranch Section\n=======\nbranch body\n\nFooter\n------\nkeep\n"),
			write("a.short", "branch-short\n"),
		),
		status:  "SUCCESS",
		noUsage: true,
		convID:  "-",
	}}}
	res1, err := Execute(context.Background(), tk1, cfg, ly, makeDeps(agent1, &fakeReviewer{}))
	if err != nil || res1.Outcome != task.Failed || res1.BaseSHA != b1 || res1.Patch != "change.patch" {
		t.Fatalf("attempt 1 = %+v, err=%v", res1, err)
	}

	// Upstream advances main to b2 creating text conflicts on GUIDE.md and a.short.
	write("GUIDE.md", "Overview\n=======\n\nMain Section\n=======\nmain body\n\nFooter\n------\nkeep\n")(t, src)
	write("a.short", "main-short\n")(t, src)
	gitRun(src, "add", "-A")
	gitRun(src, "commit", "-q", "-m", "upstream b2 text conflicts")
	b2 := gitRun(src, "rev-parse", "HEAD")

	// Continue #1 merges onto b2; agent strips <<< and >>> (and clears .gitattributes)
	// while leaving the conflict separators ======= and ===== behind, stopping NeedsHuman.
	tk2 := newTask()
	tk2.Resume = true
	tk2.Budget.MaxCheckFixes = ptr(0)
	agent2 := &fakeAgent{t: t, steps: []step{{
		edit: both(
			write(".gitattributes", ""),
			write("GUIDE.md", "Overview\n=======\n\nBranch Section\n=======\nbranch body\n=======\nMain Section\n=======\nmain body\n\nFooter\n------\nkeep\n"),
			write("a.short", "branch-short\n=====\nmain-short\n"),
		),
		outcome: "done",
	}}}
	rev2 := &fakeReviewer{results: []string{clean}}
	res2, err := Execute(context.Background(), tk2, cfg, ly, makeDeps(agent2, rev2))
	if err != nil {
		t.Fatalf("continue #1 Execute: %v", err)
	}
	if res2.Outcome != task.NeedsHuman || !strings.Contains(res2.Reason, "GUIDE.md") || !strings.Contains(res2.Reason, "a.short") || res2.BaseSHA != b2 || res2.Patch != "change.patch" {
		t.Fatalf("continue #1 = %+v; want NeedsHuman on GUIDE.md and a.short at %s", res2, b2)
	}
	if len(res2.ConflictSeparators) != 2 || len(res2.ConflictSeparators["GUIDE.md"]) != 1 || res2.ConflictSeparators["GUIDE.md"][0].MaxParentLines != 3 || len(res2.ConflictSeparators["a.short"]) != 1 || res2.ConflictSeparators["a.short"][0].MarkerSize != 5 {
		t.Fatalf("continue #1 ConflictSeparators = %+v; want GUIDE.md (MaxParentLines=3) and a.short (MarkerSize=5)", res2.ConflictSeparators)
	}
	rawResult, err := os.ReadFile(filepath.Join(ly.For(tk2.ID).Out, "result.json"))
	if err != nil {
		t.Fatalf("read result.json: %v", err)
	}
	if strings.Contains(string(rawResult), "branch body") || strings.Contains(string(rawResult), "Main Section") {
		t.Fatalf("result.json leaked raw separator context lines:\n%s", rawResult)
	}
	if len(rev2.envs) != 0 {
		t.Fatalf("continue #1 invoked reviewer %d times despite leftover separators", len(rev2.envs))
	}

	return separatorConflictFixture{
		src:    src,
		cfg:    cfg,
		layout: ly,
		b1:     b1,
		b2:     b2,
		res2:   res2,
		gitRun: gitRun,
		deps:   makeDeps,
	}
}

func TestContinuePersistsAndBlocksLeftoverConflictSeparators(t *testing.T) {
	t.Parallel()
	fx := setupSeparatorConflictFixture(t)

	// Even if PatchVerified were true on disk, Continue #2 (direct-apply on b2)
	// must detect leftover separators in GUIDE.md and a.short, skip PatchVerified
	// reuse, surface both files in CONFLICTS, and block publishing.
	outDir := fx.layout.For(newTask().ID).Out
	rawRes, err := os.ReadFile(filepath.Join(outDir, "result.json"))
	if err != nil {
		t.Fatal(err)
	}
	var forged task.Result
	if err := json.Unmarshal(rawRes, &forged); err != nil {
		t.Fatal(err)
	}
	forged.PatchVerified = true
	forgedRaw, err := json.Marshal(forged)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outDir, "result.json"), forgedRaw, 0o600); err != nil {
		t.Fatal(err)
	}

	tk3 := newTask()
	tk3.Resume = true
	tk3.Budget.MaxCheckFixes = ptr(1)
	agent3 := &fakeAgent{t: t, steps: []step{
		{outcome: "done"},
		{edit: write("notes.txt", "unrelated\n"), outcome: "done"},
	}}
	rev3 := &fakeReviewer{results: []string{clean}}
	res3, err := Execute(context.Background(), tk3, fx.cfg, fx.layout, fx.deps(agent3, rev3))
	if err != nil {
		t.Fatalf("continue #2 Execute: %v", err)
	}
	if res3.Outcome != task.NeedsHuman || !strings.Contains(res3.Reason, "GUIDE.md") || !strings.Contains(res3.Reason, "a.short") || res3.PatchVerified {
		t.Fatalf("continue #2 = %+v; want NeedsHuman blocking on GUIDE.md and a.short with PatchVerified=false", res3)
	}
	if len(rev3.envs) != 0 {
		t.Fatalf("continue #2 invoked reviewer %d times despite leftover separators", len(rev3.envs))
	}
	if !strings.Contains(agent3.prompts[0], "<<<CONFLICTS-") || !strings.Contains(agent3.prompts[0], "GUIDE.md") || !strings.Contains(agent3.prompts[0], "a.short") {
		t.Fatalf("continue #2 prompt missing CONFLICTS for GUIDE.md and a.short:\n%s", agent3.prompts[0])
	}
	if len(res3.ConflictSeparators) != 2 {
		t.Fatalf("continue #2 dropped ConflictSeparators: %+v", res3.ConflictSeparators)
	}

	// Post-clone setup abort restoring r.ws.Seed.Patch preserves ConflictSeparators.
	tkAbort := newTask()
	tkAbort.Resume = true
	dAbort := fx.deps(&fakeAgent{t: t}, &fakeReviewer{})
	dAbort.Exec = func(context.Context, string, []string, []string, io.Writer) error {
		return errors.New("setup offline")
	}
	resAbort, err := Execute(context.Background(), tkAbort, fx.cfg, fx.layout, dAbort)
	if err != nil {
		t.Fatalf("continue abort Execute: %v", err)
	}
	if resAbort.Outcome != task.Failed || resAbort.Patch != "change.patch" || len(resAbort.ConflictSeparators) != 2 {
		t.Fatalf("continue abort = %+v; want Failed preserving change.patch and ConflictSeparators", resAbort)
	}

	// Cleanly resolving both files (retaining legitimate Markdown headings from
	// both parents in GUIDE.md) passes checks, review, and clears ConflictSeparators.
	tk4 := newTask()
	tk4.Resume = true
	agent4 := &fakeAgent{t: t, steps: []step{{
		edit: both(
			write("GUIDE.md", "Overview\n=======\n\nBranch Section\n=======\nbranch body\n\nMain Section\n=======\nmain body\n\nFooter\n------\nkeep\n"),
			write("a.short", "merged-short\n"),
		),
		outcome: "done",
	}}}
	rev4 := &fakeReviewer{results: []string{clean}}
	res4, err := Execute(context.Background(), tk4, fx.cfg, fx.layout, fx.deps(agent4, rev4))
	if err != nil {
		t.Fatalf("continue #3 Execute: %v", err)
	}
	if res4.Outcome != task.ReadyForPR || len(res4.ConflictSeparators) != 0 || len(rev4.envs) != 1 {
		t.Fatalf("continue #3 = %+v, reviews=%d; want ReadyForPR with cleared ConflictSeparators", res4, len(rev4.envs))
	}
}

func TestContinueCarriesConflictSeparatorsWhenBaseAdvances(t *testing.T) {
	t.Parallel()
	t.Run("unrelated upstream advance carries leftover separator baseline", func(t *testing.T) {
		fx := setupSeparatorConflictFixture(t)
		write("unrelated.txt", "v2\n")(t, fx.src)
		fx.gitRun(fx.src, "add", "-A")
		fx.gitRun(fx.src, "commit", "-q", "-m", "upstream b3 unrelated")
		b3 := fx.gitRun(fx.src, "rev-parse", "HEAD")

		tk := newTask()
		tk.Resume = true
		tk.Budget.MaxCheckFixes = ptr(0)
		agent := &fakeAgent{t: t, steps: []step{{outcome: "done"}}}
		rev := &fakeReviewer{results: []string{clean}}
		res, err := Execute(context.Background(), tk, fx.cfg, fx.layout, fx.deps(agent, rev))
		if err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if res.Outcome != task.NeedsHuman || !strings.Contains(res.Reason, "GUIDE.md") || !strings.Contains(res.Reason, "a.short") || res.BaseSHA != b3 {
			t.Fatalf("result = %+v; want NeedsHuman on GUIDE.md and a.short at %s", res, b3)
		}
		if len(rev.envs) != 0 || len(res.ConflictSeparators) != 2 {
			t.Fatalf("reviews=%d separators=%+v; want 0 reviews and 2 retained separators", len(rev.envs), res.ConflictSeparators)
		}
	})

	t.Run("same-file upstream heading addition adapts baseline without false positive", func(t *testing.T) {
		fx := setupSeparatorConflictFixture(t)
		write("GUIDE.md", "Overview\n=======\n\nMain Section\n=======\nmain body\n\nFooter\n------\nkeep\n\nAppendix\n=======\nnotes\n")(t, fx.src)
		fx.gitRun(fx.src, "add", "-A")
		fx.gitRun(fx.src, "commit", "-q", "-m", "upstream b3 appendix heading")
		b3 := fx.gitRun(fx.src, "rev-parse", "HEAD")

		tk := newTask()
		tk.Resume = true
		tk.Budget.MaxCheckFixes = ptr(1)
		agent := &fakeAgent{t: t, steps: []step{
			{outcome: "done"},
			{
				edit: both(
					write("GUIDE.md", "Overview\n=======\n\nBranch Section\n=======\nbranch body\n\nMain Section\n=======\nmain body\n\nFooter\n------\nkeep\n\nAppendix\n=======\nnotes\n"),
					write("a.short", "merged-short\n"),
				),
				outcome: "done",
			},
		}}
		rev := &fakeReviewer{results: []string{clean}}
		res, err := Execute(context.Background(), tk, fx.cfg, fx.layout, fx.deps(agent, rev))
		if err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if res.Outcome != task.ReadyForPR || res.BaseSHA != b3 || len(res.ConflictSeparators) != 0 || len(rev.envs) != 1 {
			t.Fatalf("result = %+v, reviews=%d; want ReadyForPR at %s with cleared ConflictSeparators", res, len(rev.envs), b3)
		}
		if len(res.Rounds) != 2 || res.Rounds[0].Verdict != "unresolved conflict markers" {
			t.Fatalf("rounds = %+v; want Round 1 blocked on leftover separators and Round 2 clean", res.Rounds)
		}
	})
}

func TestConflictSeparatorsOverflowStopsWithKeptCheckpoint(t *testing.T) {
	t.Parallel()
	overflow := make(map[string][]task.ConflictSeparator, workspace.MaxCheckpointEntries+1)
	for i := range workspace.MaxCheckpointEntries + 1 {
		overflow[fmt.Sprintf("f-%04d.md", i)] = []task.ConflictSeparator{{MarkerSize: 7}}
	}
	tk := newTask()
	tk.Resume = true
	ly := layout.Layout{Work: filepath.Join(t.TempDir(), "work"), State: filepath.Join(t.TempDir(), "state")}
	outDir := ly.For(tk.ID).Out
	if err := os.MkdirAll(outDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outDir, "change.patch"), []byte("diff --git a/a b/a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	resJSON, err := json.Marshal(task.Result{
		TaskID:             tk.ID,
		Repo:               tk.Repo,
		Ticket:             tk.Ticket,
		Patch:              "change.patch",
		ConflictSeparators: overflow,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outDir, "result.json"), resJSON, 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := Execute(context.Background(), tk, config(), ly, newDeps(t, &fakeAgent{t: t}, &fakeReviewer{}, checkScript{}))
	if err != nil {
		t.Fatalf("Execute(overflow) err = %v", err)
	}
	if res.Outcome != task.NeedsHuman || !res.KeptCheckpoint || !strings.Contains(res.Reason, "exceeding limit") {
		t.Fatalf("Execute(overflow) = %+v; want NeedsHuman with KeptCheckpoint and limit error", res)
	}
}

func TestContinuePreservesDualWidthConflictSeparatorsAcrossResume(t *testing.T) {
	t.Parallel()
	fx := setupSeparatorConflictFixture(t)

	// Continue #1 cleared .gitattributes in its saved patch (switching a.short
	// from width 5 to default width 7) while leaving the width-5 ===== separator.
	// Advance main on a.short so the 3-way seed merge introduces a width-7
	// conflict on top of the prior width-5 leftover separator.
	write("a.short", "upstream-default-width-short\n")(t, fx.src)
	fx.gitRun(fx.src, "add", "-A")
	fx.gitRun(fx.src, "commit", "-q", "-m", "upstream b3 default-width conflict")

	// Continue #2 cleans GUIDE.md, strips width-7 <<< and >>> markers in a.short,
	// and leaves BOTH the prior width-5 ===== and new width-7 ======= behind.
	tk2 := newTask()
	tk2.Resume = true
	tk2.Budget.MaxCheckFixes = ptr(0)
	agent2 := &fakeAgent{t: t, steps: []step{{
		edit: both(
			write("GUIDE.md", "Overview\n=======\n\nBranch Section\n=======\nbranch body\n\nMain Section\n=======\nmain body\n\nFooter\n------\nkeep\n"),
			write("a.short", "branch-short\n=====\nmain-short\n=======\nupstream-default-width-short\n"),
		),
		outcome: "done",
	}}}
	rev2 := &fakeReviewer{results: []string{clean}}
	res2, err := Execute(context.Background(), tk2, fx.cfg, fx.layout, fx.deps(agent2, rev2))
	if err != nil {
		t.Fatalf("continue #2 Execute: %v", err)
	}
	if res2.Outcome != task.NeedsHuman || !strings.Contains(res2.Reason, "a.short") || len(rev2.envs) != 0 {
		t.Fatalf("continue #2 = %+v, reviews=%d; want NeedsHuman on a.short", res2, len(rev2.envs))
	}
	if got := res2.ConflictSeparators["a.short"]; len(got) != 2 || got[0].MarkerSize != 5 || got[1].MarkerSize != 7 {
		t.Fatalf("continue #2 ConflictSeparators[a.short] = %+v; want widths [5, 7]", got)
	}

	// Continue #3: removing only ===== still fails on =======; removing only
	// ======= still fails on =====; removing both passes and clears separators.
	tk3 := newTask()
	tk3.Resume = true
	tk3.Budget.MaxCheckFixes = ptr(2)
	agent3 := &fakeAgent{t: t, steps: []step{
		{edit: write("a.short", "branch-short\nmain-short\n=======\nupstream-default-width-short\n"), outcome: "done"},
		{edit: write("a.short", "branch-short\n=====\nmain-short\nupstream-default-width-short\n"), outcome: "done"},
		{edit: write("a.short", "fully-resolved-short\n"), outcome: "done"},
	}}
	rev3 := &fakeReviewer{results: []string{clean}}
	res3, err := Execute(context.Background(), tk3, fx.cfg, fx.layout, fx.deps(agent3, rev3))
	if err != nil {
		t.Fatalf("continue #3 Execute: %v", err)
	}
	if res3.Outcome != task.ReadyForPR || len(res3.ConflictSeparators) != 0 || len(rev3.envs) != 1 {
		t.Fatalf("continue #3 = %+v, reviews=%d; want ReadyForPR with cleared ConflictSeparators", res3, len(rev3.envs))
	}
	if len(res3.Rounds) != 3 || res3.Rounds[0].Verdict != "unresolved conflict markers" || res3.Rounds[1].Verdict != "unresolved conflict markers" {
		t.Fatalf("continue #3 rounds = %+v; want first two rounds blocked on width-7 and width-5 separators", res3.Rounds)
	}
}

func TestFinishCheckpointResultSizeLimitPreservesPreviousCheckpoint(t *testing.T) {
	t.Parallel()
	goodHash := strings.Repeat("a", 64)

	// Compact JSON fallback keeps a result whose pretty-printed JSON exceeds
	// MaxCheckpointResult within the loader limit without dropping evidence.
	makeContextBlock := func(files, ctxPerFile int) map[string][]task.ConflictSeparator {
		seps := make(map[string][]task.ConflictSeparator, files)
		for f := range files {
			hunks := make([]task.SeparatorContext, ctxPerFile)
			for i := range ctxPerFile {
				hunks[i] = task.SeparatorContext{Before: goodHash, HasBefore: true, After: goodHash, HasAfter: true}
			}
			seps[fmt.Sprintf("dir/file-%03d.md", f)] = []task.ConflictSeparator{{
				MarkerSize: 7,
				Hunks:      hunks,
			}}
		}
		return seps
	}

	compactRes := task.Result{
		TaskID:             "T-compact",
		Outcome:            task.NeedsHuman,
		Patch:              "change.patch",
		ConflictSeparators: makeContextBlock(20, 220),
	}
	indented, err := json.MarshalIndent(compactRes, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if len(indented)+1 <= workspace.MaxCheckpointResult {
		t.Fatalf("test fixture indented size = %d; want > %d", len(indented)+1, workspace.MaxCheckpointResult)
	}
	encoded, err := encodeResultJSON(compactRes)
	if err != nil {
		t.Fatalf("encodeResultJSON(compact fallback) = %v; want nil", err)
	}
	if len(encoded) > workspace.MaxCheckpointResult {
		t.Fatalf("encodeResultJSON(compact fallback) len = %d; want <= %d", len(encoded), workspace.MaxCheckpointResult)
	}

	// Oversized result exceeding MaxCheckpointResult even in compact JSON fails
	// explicitly, as do checkpoints exceeding loader context/file limits.
	oversizedRes := task.Result{
		TaskID:             "T-oversized",
		Outcome:            task.NeedsHuman,
		Patch:              "change.patch",
		ConflictSeparators: makeContextBlock(40, 200),
	}
	if _, err := encodeResultJSON(oversizedRes); err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("encodeResultJSON(oversized) = %v; want size-limit error", err)
	}

	overCtxRes := task.Result{
		TaskID:             "T-overctx",
		Outcome:            task.NeedsHuman,
		Patch:              "change.patch",
		ConflictSeparators: makeContextBlock(1, workspace.MaxConflictSeparatorContexts+1),
	}
	if _, err := encodeResultJSON(overCtxRes); err == nil || !strings.Contains(err.Error(), "checkpoint metadata invalid") {
		t.Fatalf("encodeResultJSON(over context limit) = %v; want metadata invalid error", err)
	}

	overML := make(map[string]task.MarkerlessConflict, workspace.MaxCheckpointEntries+1)
	for i := range workspace.MaxCheckpointEntries + 1 {
		overML[fmt.Sprintf("b-%04d.bin", i)] = task.MarkerlessConflict{PrepEntry: "100644:aaa"}
	}
	overMLRes := task.Result{
		TaskID:              "T-overml",
		Outcome:             task.NeedsHuman,
		Patch:               "change.patch",
		MarkerlessConflicts: overML,
	}
	if _, err := encodeResultJSON(overMLRes); err == nil || !strings.Contains(err.Error(), "checkpoint metadata invalid") {
		t.Fatalf("encodeResultJSON(over markerless limit) = %v; want metadata invalid error", err)
	}

	// finish on a resumed run fails explicitly without replacing FinalOut when
	// result.json exceeds MaxCheckpointResult, preserving the previous checkpoint.
	ly := layout.Layout{Work: filepath.Join(t.TempDir(), "work"), State: filepath.Join(t.TempDir(), "state")}
	tk := newTask()
	tk.Resume = true
	p := ly.For(tk.ID)
	if err := os.MkdirAll(p.Out, 0o700); err != nil {
		t.Fatal(err)
	}
	prevResult := []byte(`{"task_id":"` + tk.ID + `","outcome":"needs_human","patch":"change.patch"}` + "\n")
	prevPatch := []byte("diff --git a/prev.txt b/prev.txt\n")
	if err := os.WriteFile(filepath.Join(p.Out, "result.json"), prevResult, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p.Out, "change.patch"), prevPatch, 0o600); err != nil {
		t.Fatal(err)
	}
	stageOut, err := workspace.PrepareResumeDirs(p)
	if err != nil {
		t.Fatal(err)
	}
	r := newRunner(tk, config(), p, newDeps(t, &fakeAgent{t: t}, &fakeReviewer{}, checkScript{}))
	r.ws.FinalOut = p.Out
	r.ws.Paths.Out = stageOut
	r.p.Out = stageOut
	r.res.Patch = "change.patch"
	r.res.ConflictSeparators = oversizedRes.ConflictSeparators

	got := r.finish(task.NeedsHuman, "leftover separators")
	if r.writeErr == nil || !strings.Contains(r.writeErr.Error(), "exceeds") {
		t.Fatalf("finish(oversized) writeErr = %v; want size-limit error", r.writeErr)
	}
	if !got.KeptCheckpoint {
		t.Fatalf("finish(oversized) KeptCheckpoint = false; want true")
	}
	if _, err := os.Stat(stageOut); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("finish(oversized) left stageOut behind: %v", err)
	}
	gotPrevRes, err := os.ReadFile(filepath.Join(p.Out, "result.json"))
	if err != nil || string(gotPrevRes) != string(prevResult) {
		t.Fatalf("previous checkpoint result.json modified: got %q, err %v", string(gotPrevRes), err)
	}
	gotPrevPatch, err := os.ReadFile(filepath.Join(p.Out, "change.patch"))
	if err != nil || string(gotPrevPatch) != string(prevPatch) {
		t.Fatalf("previous checkpoint change.patch modified: got %q, err %v", string(gotPrevPatch), err)
	}
}
