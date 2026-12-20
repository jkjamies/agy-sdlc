package run

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jkjamies/agy-sdlc/internal/platform/gitx"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

func TestBaseSyncEarlyAbortRunsZeroSetups(t *testing.T) {
	t.Parallel()
	origin, headSHA, baseSHA := newMergeSyncRemote(t,
		map[string]string{".github/workflows/check.yml": "name: base\n"},
		map[string]string{".github/workflows/check.yml": "name: head\n"},
		nil,
	)
	cfg := config()
	cfg.CloneURL = origin
	tk := newTask()
	tk.ID, tk.Kind = "demo-pr7-abort-zero-setup", task.KindResolve
	tk.Ticket = task.Ticket{Source: "github-pr", Key: "T-1", Title: "T-1: Abort", Body: "Protected conflict."}
	tk.PR = &task.PullRequest{Number: 7, HeadRef: "agy/T-1", HeadSHA: headSHA, BaseSHA: baseSHA, Round: 1}

	var setupCalls int
	cs := checkScript{
		effect: map[string]func(t *testing.T, dir string){
			"ci": func(_ *testing.T, _ string) { setupCalls++ },
		},
	}
	res, _ := runMergeSyncTask(t, tk, cfg, &fakeAgent{t: t}, &fakeReviewer{results: []string{clean}}, cs, nil)
	if res.Outcome != task.NeedsHuman || !strings.Contains(res.Reason, "protected paths") {
		t.Fatalf("protected conflict abort = %+v; want NeedsHuman naming protected paths", res)
	}
	if setupCalls != 0 {
		t.Fatalf("setupCalls = %d on early PrepareMerge abort; want 0", setupCalls)
	}
}

func TestBaseSyncSetupGatingNonManifestVsManifestAndConflictFailOpen(t *testing.T) {
	t.Parallel()
	// 1. Clean merge + Round 1 editing only non-manifest code skips refreshMergeSetup (1 setup call).
	origin, headSHA, baseSHA := newMergeSyncRemote(t,
		map[string]string{"tokens.ts": "export const v = 2\n"},
		map[string]string{"site.txt": "pr\n"},
		nil,
	)
	cfg := config()
	cfg.CloneURL = origin
	tk := newTask()
	tk.ID, tk.Kind = "demo-pr7-nonmanifest", task.KindResolve
	tk.Ticket = task.Ticket{Source: "github-pr", Key: "T-1", Title: "T-1: Code", Body: "Sync."}
	tk.PR = &task.PullRequest{Number: 7, HeadRef: "agy/T-1", HeadSHA: headSHA, BaseSHA: baseSHA, Round: 1}

	var nonManifestSetups int
	csNonManifest := checkScript{
		effect: map[string]func(t *testing.T, dir string){
			"ci": func(_ *testing.T, _ string) { nonManifestSetups++ },
		},
	}
	agentNonManifest := &fakeAgent{t: t, steps: []step{{edit: write("site.txt", "harmonized\n"), outcome: "done", threads: "[]"}}}
	res1, _ := runMergeSyncTask(t, tk, cfg, agentNonManifest, &fakeReviewer{results: []string{clean}}, csNonManifest, nil)
	if res1.Outcome != task.ReadyForPR || nonManifestSetups != 1 {
		t.Fatalf("non-manifest edit: outcome=%v setupCalls=%d; want ReadyForPR, 1", res1.Outcome, nonManifestSetups)
	}

	// 2. Clean merge + Round 1 editing a lockfile triggers refreshMergeSetup (2 setup calls).
	tk2 := tk
	tk2.ID = "demo-pr7-manifest"
	var manifestSetups int
	csManifest := checkScript{
		effect: map[string]func(t *testing.T, dir string){
			"ci": func(_ *testing.T, _ string) { manifestSetups++ },
		},
	}
	agentManifest := &fakeAgent{t: t, steps: []step{{edit: write("deps.lock", "pkg@2.0.0\n"), outcome: "done", threads: "[]"}}}
	res2, _ := runMergeSyncTask(t, tk2, cfg, agentManifest, &fakeReviewer{results: []string{clean}}, csManifest, nil)
	if res2.Outcome != task.ReadyForPR || manifestSetups != 2 {
		t.Fatalf("manifest edit: outcome=%v setupCalls=%d; want ReadyForPR, 2", res2.Outcome, manifestSetups)
	}

	// 3. Conflicted non-manifest merge defers setup until conflict resolution and fail-opens (1 setup call).
	confOrigin, confHead, confBase := newMergeSyncRemote(t,
		map[string]string{"site.txt": "base line\n"},
		map[string]string{"site.txt": "head line\n"},
		nil,
	)
	confCfg := config()
	confCfg.CloneURL = confOrigin
	tk3 := tk
	tk3.ID = "demo-pr7-conf-nonmanifest"
	tk3.PR = &task.PullRequest{Number: 7, HeadRef: "agy/T-1", HeadSHA: confHead, BaseSHA: confBase, Round: 1}
	var confSetups int
	csConf := checkScript{
		effect: map[string]func(t *testing.T, dir string){
			"ci": func(t *testing.T, dir string) {
				t.Helper()
				confSetups++
				b, err := os.ReadFile(filepath.Join(dir, "site.txt"))
				if err != nil || strings.Contains(string(b), "<<<<<<<") {
					t.Fatalf("setup ran with conflict markers: %q err=%v", b, err)
				}
			},
		},
	}
	agentConf := &fakeAgent{t: t, steps: []step{{edit: write("site.txt", "resolved\n"), outcome: "done", threads: "[]"}}}
	res3, _ := runMergeSyncTask(t, tk3, confCfg, agentConf, &fakeReviewer{results: []string{clean}}, csConf, nil)
	if res3.Outcome != task.ReadyForPR || confSetups != 1 {
		t.Fatalf("conflicted non-manifest: outcome=%v setupCalls=%d; want ReadyForPR, 1", res3.Outcome, confSetups)
	}
}

func TestResumeSeedMergeNonManifestRunsSetupOnce(t *testing.T) {
	t.Parallel()
	ly := layout.Layout{Work: t.TempDir(), State: t.TempDir()}
	withBaseFiles := func(d Deps, advance func(ctx context.Context, repo gitx.Repo) error) Deps {
		origClone := d.Clone
		d.Clone = func(ctx context.Context, url, branch string, repo gitx.Repo) error {
			if err := origClone(ctx, url, branch, repo); err != nil {
				return err
			}
			write("shared.txt", "top-1\n\n\n\nbottom-1\n")(t, repo.WorkTree)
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

	first := newTask()
	first.Budget.MaxCheckFixes = ptr(0)
	first.Budget.MaxTokens = 10_000
	seedAgent := &fakeAgent{t: t, steps: []step{{
		edit:    write("feature.txt", "seed edit\n"),
		outcome: "done",
		tokens:  10_000,
	}}}
	res1, err := Execute(context.Background(), first, config(), ly, withBaseFiles(newDeps(t, seedAgent, &fakeReviewer{results: []string{blocking}}, checkScript{}), nil))
	if err != nil || res1.Patch != "change.patch" || !res1.PatchVerified {
		t.Fatalf("seed run = %+v, %v", res1, err)
	}

	advanceNonManifest := func(ctx context.Context, repo gitx.Repo) error {
		write("shared.txt", "top-upstream\n\n\n\nbottom-1\n")(t, repo.WorkTree)
		if err := runTestGitRepo(ctx, repo, "2026-10-13T12:10:00Z", "add", "-A"); err != nil {
			return err
		}
		return runTestGitRepo(ctx, repo, "2026-10-13T12:10:00Z", "commit", "-q", "-m", "main-nonmanifest")
	}

	var setupCalls int
	cont := newTask()
	cont.Resume = true
	contAgent := &fakeAgent{t: t, steps: []step{{
		edit:    write("feature.txt", "final edit\n"),
		outcome: "done",
		tokens:  1_000,
	}}}
	cs := checkScript{
		effect: map[string]func(t *testing.T, dir string){
			"ci": func(_ *testing.T, _ string) { setupCalls++ },
		},
	}
	res2, err := Execute(context.Background(), cont, config(), ly, withBaseFiles(newDeps(t, contAgent, &fakeReviewer{results: []string{clean}}, cs), advanceNonManifest))
	if err != nil || res2.Outcome != task.ReadyForPR || setupCalls != 1 {
		t.Fatalf("resume non-manifest seed merge = %+v, err=%v, setupCalls=%d; want ReadyForPR, 1", res2, err, setupCalls)
	}
}

func TestResumeSeedMergeManifestTriggersSetupRefresh(t *testing.T) {
	t.Parallel()
	ly := layout.Layout{Work: t.TempDir(), State: t.TempDir()}
	withBaseFiles := func(d Deps, advance func(ctx context.Context, repo gitx.Repo) error) Deps {
		origClone := d.Clone
		d.Clone = func(ctx context.Context, url, branch string, repo gitx.Repo) error {
			if err := origClone(ctx, url, branch, repo); err != nil {
				return err
			}
			write("deps.lock", "pkg@1.0.0\n")(t, repo.WorkTree)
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

	first := newTask()
	first.Budget.MaxCheckFixes = ptr(0)
	first.Budget.MaxTokens = 10_000
	seedAgent := &fakeAgent{t: t, steps: []step{{
		edit:    write("deps.lock", "pkg@2.0.0\n"),
		outcome: "done",
		tokens:  10_000,
	}}}
	res1, err := Execute(context.Background(), first, config(), ly, withBaseFiles(newDeps(t, seedAgent, &fakeReviewer{results: []string{blocking}}, checkScript{}), nil))
	if err != nil || res1.Patch != "change.patch" || !res1.PatchVerified {
		t.Fatalf("seed run = %+v, %v", res1, err)
	}

	advanceOther := func(ctx context.Context, repo gitx.Repo) error {
		write("notes.txt", "upstream note\n")(t, repo.WorkTree)
		if err := runTestGitRepo(ctx, repo, "2026-10-13T12:10:00Z", "add", "-A"); err != nil {
			return err
		}
		return runTestGitRepo(ctx, repo, "2026-10-13T12:10:00Z", "commit", "-q", "-m", "main-advanced")
	}

	var setupCalls int
	cont := newTask()
	cont.Resume = true
	contAgent := &fakeAgent{t: t, steps: []step{{
		edit:    write("feature.txt", "final edit\n"),
		outcome: "done",
		tokens:  1_000,
	}}}
	cs := checkScript{
		effect: map[string]func(t *testing.T, dir string){
			"ci": func(_ *testing.T, _ string) { setupCalls++ },
		},
	}
	res2, err := Execute(context.Background(), cont, config(), ly, withBaseFiles(newDeps(t, contAgent, &fakeReviewer{results: []string{clean}}, cs), advanceOther))
	if err != nil || res2.Outcome != task.ReadyForPR || setupCalls != 2 {
		t.Fatalf("resume manifest seed merge = %+v, err=%v, setupCalls=%d; want ReadyForPR, 2", res2, err, setupCalls)
	}
}
