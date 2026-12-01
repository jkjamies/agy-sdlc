package run

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/gitx"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/proc"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/worker/workspace"
)

func TestMultiRoundReviewReusesCheckpointAndFiltersUntouchedDrift(t *testing.T) {
	t.Parallel()
	tk := newTask()
	tk.Budget.MaxCheckFixes = nil

	// 1. Round 1 touches touched.txt and untouched.txt; Review #1 flags touched.txt.
	//    Round 2 edits only touched.txt; Review #2 omits --fresh and emits brand-new
	//    major and minor drift on untouched.txt, which are deterministically filtered.
	r1 := `{"type":"finding","severity":"major","fileName":"touched.txt","startLine":1,"title":"Fix validation","comment":"Check input."}` + "\n" +
		`{"type":"complete","status":"review_completed","findings":1}`
	r2Drift := `{"type":"finding","severity":"major","fileName":"./untouched.txt","startLine":5,"title":"New major drift","comment":"Speculative concern."}` + "\n" +
		`{"type":"finding","severity":"minor","fileName":"untouched.txt","startLine":12,"title":"New minor drift","comment":"Style nit."}` + "\n" +
		`{"type":"complete","status":"review_completed","findings":2}`
	agent := &fakeAgent{t: t, steps: []step{
		{edit: both(write("touched.txt", "v1\n"), write("untouched.txt", "stable\n")), outcome: "done"},
		{edit: write("touched.txt", "v2\n"), outcome: "done", findings: `[{"id":"F1","verdict":"fixed","note":"validated"}]`},
	}}
	rev := &fakeReviewer{results: []string{r1, r2Drift}}
	res, _ := executeTask(context.Background(), t, tk, agent, rev, checkScript{})
	if res.Outcome != task.ReadyForPR || len(res.Rounds) != 2 || res.ReviewsUsed != 2 {
		t.Fatalf("untouched drift run = %+v", res)
	}
	if len(rev.opts) != 2 || !rev.opts[0].Deep || rev.opts[1].Deep || !rev.opts[0].Fresh || rev.opts[1].Fresh {
		t.Fatalf("review Deep/Fresh flags = %+v; want [true/true false/false]", rev.opts)
	}
	if rev2 := res.Rounds[1].Review; rev2 == nil || !rev2.Clean || rev2.Blocking != 0 || rev2.Filtered != 2 {
		t.Fatalf("round 2 review = %+v; want clean with 2 filtered drift findings", rev2)
	}
	if len(res.OpenFindings) != 0 || res.ReviewedFiles["touched.txt"] == "" || res.ReviewedFiles["untouched.txt"] == "" {
		t.Fatalf("result state after clean round 2 = %+v", res)
	}

	// 2. Open findings and critical findings on untouched files still trigger a fix round,
	//    while brand-new major drift on that same untouched file is filtered out.
	rOpen1 := `{"type":"finding","severity":"major","fileName":"other.txt","startLine":1,"title":"Still open","comment":"Fix other."}` + "\n" +
		`{"type":"finding","severity":"major","fileName":"touched.txt","startLine":1,"title":"Fix validation","comment":"Fix touched."}` + "\n" +
		`{"type":"complete","status":"review_completed","findings":2}`
	rOpen2 := `{"type":"finding","severity":"major","fileName":"other.txt","startLine":2,"title":"Still open","comment":"Fix other."}` + "\n" +
		`{"type":"finding","severity":"critical","fileName":"other.txt","startLine":40,"title":"Critical bug","comment":"Fix crash."}` + "\n" +
		`{"type":"finding","severity":"major","fileName":"other.txt","startLine":80,"title":"Brand new major drift","comment":"Out of scope."}` + "\n" +
		`{"type":"complete","status":"review_completed","findings":3}`
	agentOpen := &fakeAgent{t: t, steps: []step{
		{edit: both(write("touched.txt", "v1\n"), write("other.txt", "v1\n")), outcome: "done"},
		{edit: write("touched.txt", "v2\n"), outcome: "done", findings: `[{"id":"F1","verdict":"fixed","note":"missed other"},{"id":"F2","verdict":"fixed","note":"fixed touched"}]`},
		{edit: write("other.txt", "v2\n"), outcome: "done", findings: `[{"id":"F1","verdict":"fixed","note":"fixed crash"}]`},
	}}
	revOpen := &fakeReviewer{results: []string{rOpen1, rOpen2, clean}}
	resOpen, _ := executeTask(context.Background(), t, tk, agentOpen, revOpen, checkScript{})
	if resOpen.Outcome != task.ReadyForPR || len(resOpen.Rounds) != 3 || resOpen.ReviewsUsed != 3 {
		t.Fatalf("open/critical passthrough = %+v", resOpen)
	}
	if len(revOpen.opts) != 3 || !revOpen.opts[0].Deep || revOpen.opts[1].Deep || revOpen.opts[2].Deep || !revOpen.opts[0].Fresh || revOpen.opts[1].Fresh || revOpen.opts[2].Fresh {
		t.Fatalf("open/critical Deep/Fresh flags = %+v; want [true/true false/false false/false]", revOpen.opts)
	}
	if rev2 := resOpen.Rounds[1].Review; rev2 == nil || rev2.Filtered != 1 || rev2.Blocking != 2 {
		t.Fatalf("round 2 review = %+v; want 2 blocking (open+critical) and 1 filtered", rev2)
	}
	if !strings.Contains(agentOpen.prompts[2], "Critical bug") || !strings.Contains(agentOpen.prompts[2], "Still open") || strings.Contains(agentOpen.prompts[2], "Brand new major drift") {
		t.Fatalf("round 3 prompt = %q", agentOpen.prompts[2])
	}
}

func TestContinuePreservesReviewedFilesAndFiltersUntouchedDrift(t *testing.T) {
	t.Parallel()
	ly := layout.Layout{Work: t.TempDir(), State: t.TempDir()}
	tk1 := newTask()
	tk1.Budget.MaxReviews = 1
	tk1.Budget.MaxCheckFixes = ptr(5)
	r1 := `{"type":"finding","severity":"major","fileName":"a.txt","startLine":1,"title":"Fix a","comment":"Fix a."}` + "\n" +
		`{"type":"complete","status":"review_completed","findings":1}`
	agent1 := &fakeAgent{t: t, steps: []step{
		{edit: both(write("a.txt", "v1\n"), write("b.txt", "clean\n")), outcome: "done"},
	}}
	res1, err := Execute(context.Background(), tk1, config(), ly, newDeps(t, agent1, &fakeReviewer{results: []string{r1}}, checkScript{}))
	if err != nil || res1.Outcome != task.NeedsHuman || res1.Patch != "change.patch" {
		t.Fatalf("first run = %+v, %v", res1, err)
	}
	if res1.ReviewedFiles["a.txt"] == "" || res1.ReviewedFiles["b.txt"] == "" || len(res1.OpenFindings) != 1 {
		t.Fatalf("saved review state = reviewed:%+v open:%v", res1.ReviewedFiles, res1.OpenFindings)
	}

	tk2 := newTask()
	tk2.Resume = true
	tk2.Budget.MaxCheckFixes = ptr(5)

	// Legacy checkpoint missing OpenFindings falls back to the last completed review log.
	outDir := ly.For(tk1.ID).Out
	legacyDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(legacyDir, "logs"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"change.patch", "logs/review-1.ndjson"} {
		data, rerr := os.ReadFile(filepath.Join(outDir, rel))
		if rerr != nil {
			t.Fatal(rerr)
		}
		if werr := os.WriteFile(filepath.Join(legacyDir, rel), data, 0o600); werr != nil {
			t.Fatal(werr)
		}
	}
	rawPrev, err := os.ReadFile(filepath.Join(outDir, "result.json"))
	if err != nil {
		t.Fatal(err)
	}
	var legacy task.Result
	if err := json.Unmarshal(rawPrev, &legacy); err != nil {
		t.Fatal(err)
	}
	legacy.OpenFindings = nil
	bLegacy, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacyDir, "result.json"), bLegacy, 0o600); err != nil {
		t.Fatal(err)
	}
	cp, err := workspace.LoadCheckpoint(legacyDir, tk2, config())
	if err != nil || len(cp.OpenFindings) != 1 || len(cp.ReviewedFiles) != 2 {
		t.Fatalf("LoadCheckpoint fallback = reviewed:%v open:%v err=%v", cp.ReviewedFiles, cp.OpenFindings, err)
	}

	// Continued run starts in a fresh checkout (Fresh=true) and restores ReviewedFiles,
	// so brand-new non-critical drift on untouched b.txt is filtered out.
	r2 := `{"type":"finding","severity":"major","fileName":"b.txt","startLine":1,"title":"Speculative drift","comment":"Ignore."}` + "\n" +
		`{"type":"complete","status":"review_completed","findings":1}`
	agent2 := &fakeAgent{t: t, steps: []step{
		{edit: write("a.txt", "v2\n"), outcome: "done"},
	}}
	rev2 := &fakeReviewer{results: []string{r2}}
	res2, err := Execute(context.Background(), tk2, config(), ly, newDeps(t, agent2, rev2, checkScript{}))
	if err != nil || res2.Outcome != task.ReadyForPR || res2.ReviewsUsed != 1 {
		t.Fatalf("resumed run = %+v, %v", res2, err)
	}
	if len(rev2.opts) != 1 || !rev2.opts[0].Deep || !rev2.opts[0].Fresh {
		t.Fatalf("resumed checkout review #1 opts = %+v; want Deep=true, Fresh=true", rev2.opts)
	}
	if rev := res2.Rounds[0].Review; rev == nil || !rev.Clean || rev.Filtered != 1 {
		t.Fatalf("resumed review = %+v; want clean with Filtered=1", rev)
	}
}

func TestLoadCheckpointDiscardsReviewedFilesWhenOpenRecoveryFails(t *testing.T) {
	t.Parallel()
	copyDir := func(t *testing.T, src string, mutate func(dst string, legacy *task.Result)) string {
		t.Helper()
		dst := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dst, "logs"), 0o700); err != nil {
			t.Fatal(err)
		}
		for _, rel := range []string{"change.patch", "logs/review-1.ndjson"} {
			data, err := os.ReadFile(filepath.Join(src, rel))
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dst, rel), data, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		rawPrev, err := os.ReadFile(filepath.Join(src, "result.json"))
		if err != nil {
			t.Fatal(err)
		}
		var legacy task.Result
		if err := json.Unmarshal(rawPrev, &legacy); err != nil {
			t.Fatal(err)
		}
		legacy.OpenFindings = nil
		if mutate != nil {
			mutate(dst, &legacy)
		}
		bLegacy, err := json.Marshal(legacy)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dst, "result.json"), bLegacy, 0o600); err != nil {
			t.Fatal(err)
		}
		return dst
	}

	ly := layout.Layout{Work: t.TempDir(), State: t.TempDir()}
	tk1 := newTask()
	tk1.Budget.MaxReviews = 1
	tk1.Budget.MaxCheckFixes = ptr(5)
	r1 := `{"type":"finding","severity":"major","fileName":"b.txt","startLine":1,"title":"Unresolved major","comment":"Fix b."}` + "\n" +
		`{"type":"complete","status":"review_completed","findings":1}`
	agent1 := &fakeAgent{t: t, steps: []step{
		{edit: both(write("a.txt", "v1\n"), write("b.txt", "v1\n")), outcome: "done"},
	}}
	res1, err := Execute(context.Background(), tk1, config(), ly, newDeps(t, agent1, &fakeReviewer{results: []string{r1}}, checkScript{}))
	if err != nil || res1.Outcome != task.NeedsHuman || len(res1.ReviewedFiles) != 2 {
		t.Fatalf("seed run = %+v, %v", res1, err)
	}
	srcOut := ly.For(tk1.ID).Out
	tk2 := newTask()
	tk2.Resume = true

	cases := []struct {
		name   string
		mutate func(dst string, legacy *task.Result)
	}{
		{
			name: "missing review log",
			mutate: func(dst string, _ *task.Result) {
				if err := os.Remove(filepath.Join(dst, "logs/review-1.ndjson")); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "truncated review log",
			mutate: func(dst string, _ *task.Result) {
				oversize := strings.Repeat("x", workspace.MaxCheckpointReview+1)
				if err := os.WriteFile(filepath.Join(dst, "logs/review-1.ndjson"), []byte(oversize), 0o600); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "incomplete review log",
			mutate: func(dst string, _ *task.Result) {
				partial := `{"type":"finding","severity":"major","fileName":"b.txt","startLine":1,"title":"Unresolved major","comment":"Fix b."}` + "\n"
				if err := os.WriteFile(filepath.Join(dst, "logs/review-1.ndjson"), []byte(partial), 0o600); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "incomplete review summary",
			mutate: func(_ string, legacy *task.Result) {
				legacy.Rounds[0].Review.Incomplete = "timed out"
			},
		},
		{
			name: "empty review log name",
			mutate: func(_ string, legacy *task.Result) {
				legacy.Rounds[0].Review.Log = ""
			},
		},
		{
			name: "no review rounds",
			mutate: func(_ string, legacy *task.Result) {
				legacy.Rounds = nil
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dst := copyDir(t, srcOut, tc.mutate)
			cp, err := workspace.LoadCheckpoint(dst, tk2, config())
			if err != nil {
				t.Fatalf("LoadCheckpoint() error = %v", err)
			}
			if len(cp.ReviewedFiles) != 0 || len(cp.OpenFindings) != 0 {
				t.Fatalf("LoadCheckpoint() = reviewed:%v open:%v; want both empty when recovery fails", cp.ReviewedFiles, cp.OpenFindings)
			}
		})
	}

	// End-to-end Resume after incomplete log recovery fails closed: neither major nor
	// unknown-severity findings on untouched b.txt are filtered out.
	failLayout := layout.Layout{Work: t.TempDir(), State: t.TempDir()}
	failOut := failLayout.For(tk2.ID).Out
	rebuilt := copyDir(t, srcOut, func(dst string, _ *task.Result) {
		partial := `{"type":"finding","severity":"major","fileName":"b.txt","startLine":1,"title":"Unresolved major","comment":"Fix b."}` + "\n"
		if err := os.WriteFile(filepath.Join(dst, "logs/review-1.ndjson"), []byte(partial), 0o600); err != nil {
			t.Fatal(err)
		}
	})
	if err := os.MkdirAll(filepath.Dir(failOut), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(rebuilt, failOut); err != nil {
		t.Fatal(err)
	}
	tk2.Budget.MaxReviews = 1
	tk2.Budget.MaxCheckFixes = ptr(5)
	r2 := `{"type":"finding","severity":"major","fileName":"b.txt","startLine":1,"title":"Unresolved major","comment":"Still broken."}` + "\n" +
		`{"type":"finding","severity":"blocker","fileName":"b.txt","startLine":2,"title":"Unknown severity blocker","comment":"Also check."}` + "\n" +
		`{"type":"complete","status":"review_completed","findings":2}`
	agent2 := &fakeAgent{t: t, steps: []step{
		{edit: write("a.txt", "v2\n"), outcome: "done"},
	}}
	rev2 := &fakeReviewer{results: []string{r2}}
	res2, err := Execute(context.Background(), tk2, config(), failLayout, newDeps(t, agent2, rev2, checkScript{}))
	if err != nil || res2.Outcome != task.NeedsHuman || len(res2.Rounds) != 1 {
		t.Fatalf("resumed run after failed recovery = %+v, %v", res2, err)
	}
	if rev := res2.Rounds[0].Review; rev == nil || rev.Filtered != 0 || rev.Blocking != 2 || len(res2.OpenFindings) != 2 {
		t.Fatalf("resumed review = %+v open=%v; want Filtered=0, Blocking=2, OpenFindings=2", rev, res2.OpenFindings)
	}
}

func TestMergeSyncSeedsCleanMergeDigestsAndFiltersUntouchedPRFiles(t *testing.T) {
	t.Parallel()
	gitCmd := func(dir string, args ...string) string {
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

	// Build a local source repo with main (baseSHA) and agy/t-sync (headSHA).
	src := t.TempDir()
	gitCmd(src, "init", "-q", "-b", "main")
	write("AGENTS.md", "rules")(t, src)
	write("pr_only.txt", "base\n")(t, src)
	write("shared.txt", "base\n")(t, src)
	write("merged_clean.txt", "base\n")(t, src)
	write("conflict.txt", "base\n")(t, src)
	gitCmd(src, "add", "-A")
	gitCmd(src, "commit", "-q", "-m", "base")
	baseSHA := gitCmd(src, "rev-parse", "HEAD")

	gitCmd(src, "checkout", "-q", "-b", "agy/t-sync")
	write("pr_only.txt", "pr-change\n")(t, src)
	write("shared.txt", "pr-shared\n")(t, src)
	write("merged_clean.txt", "pr-merged-part\n")(t, src)
	write("conflict.txt", "pr-conflict\n")(t, src)
	gitCmd(src, "add", "-A")
	gitCmd(src, "commit", "-q", "-m", "pr head")
	headSHA := gitCmd(src, "rev-parse", "HEAD")

	// Review #1 reports:
	// - major drift on untouched pr_only.txt (filtered only when PriorReviewed is true),
	// - major on conflicted conflict.txt (kept),
	// - major on harmonized shared.txt (digest changed after PrepareMerge -> kept),
	// - major on cleanly 3-way-merged merged_clean.txt (changed vs headSHA during sync -> never seeded -> kept).
	r1 := `{"type":"finding","severity":"major","fileName":"pr_only.txt","startLine":1,"title":"Untouched PR drift","comment":"Out of scope."}` + "\n" +
		`{"type":"finding","severity":"major","fileName":"conflict.txt","startLine":1,"title":"Conflict bug","comment":"Fix conflict."}` + "\n" +
		`{"type":"finding","severity":"major","fileName":"shared.txt","startLine":1,"title":"Harmonize bug","comment":"Check shared."}` + "\n" +
		`{"type":"finding","severity":"major","fileName":"merged_clean.txt","startLine":1,"title":"Merged bug","comment":"Review new merged lines."}` + "\n" +
		`{"type":"complete","status":"review_completed","findings":4}`

	cases := []struct {
		name           string
		priorReviewed  bool
		step2Findings  string
		wantBlocking   int
		wantFiltered   int
		wantUntouchedP bool
	}{
		{
			name:           "prior reviewed seeds clean merge digests",
			priorReviewed:  true,
			step2Findings:  `[{"id":"F1","verdict":"fixed","note":"fixed conflict"},{"id":"F2","verdict":"invalid","note":"intentional contract"},{"id":"F3","verdict":"fixed","note":"fixed merged"}]`,
			wantBlocking:   3,
			wantFiltered:   1,
			wantUntouchedP: false,
		},
		{
			name:           "unreviewed adopted PR skips clean merge seeding",
			priorReviewed:  false,
			step2Findings:  `[{"id":"F1","verdict":"fixed","note":"fixed pr"},{"id":"F2","verdict":"fixed","note":"fixed conflict"},{"id":"F3","verdict":"invalid","note":"intentional contract"},{"id":"F4","verdict":"fixed","note":"fixed merged"}]`,
			wantBlocking:   4,
			wantFiltered:   0,
			wantUntouchedP: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			agent := &fakeAgent{t: t, steps: []step{
				{
					edit: func(t *testing.T, dir string) {
						t.Helper()
						// Resolve conflict.txt, harmonize shared.txt, and leave pr_only.txt and merged_clean.txt untouched.
						write("conflict.txt", "resolved\n")(t, dir)
						write("shared.txt", "harmonized\n")(t, dir)
					},
					outcome: "done",
				},
				{
					edit:     write("conflict.txt", "resolved-v2\n"),
					outcome:  "done",
					findings: tc.step2Findings,
				},
			}}
			rev := &fakeReviewer{results: []string{r1, clean}}

			d := newDeps(t, agent, rev, checkScript{})
			d.Clone = func(_ context.Context, _, branch string, repo gitx.Repo) error {
				if err := os.MkdirAll(filepath.Dir(repo.GitDir), 0o700); err != nil {
					return err
				}
				gitCmd(filepath.Dir(repo.GitDir), "clone", "-q", "--branch", branch, "--separate-git-dir="+repo.GitDir, src, repo.WorkTree)
				return nil
			}
			d.PrepareMerge = func(_ context.Context, _, _, _, _, _, _ string, _ func(string) bool, repo gitx.Repo) (gitx.MergePrep, error) {
				write("merged_clean.txt", "pr-merged-part\nupstream-addition\n")(t, repo.WorkTree)
				write("conflict.txt", "<<<<<<< HEAD\npr-conflict\n=======\nmain-conflict\n>>>>>>> main\n")(t, repo.WorkTree)
				return gitx.MergePrep{Conflicts: []string{"conflict.txt"}}, nil
			}

			ly := layout.Layout{Work: t.TempDir(), State: t.TempDir()}
			tk := task.Task{
				ID: "T-SYNC", Kind: task.KindResolve, Repo: "demo", BaseRef: "main",
				Ticket: task.Ticket{Source: "manual", Key: "T-SYNC", Title: "Sync"},
				Budget: task.Budget{MaxCheckFixes: ptr(3)},
				PR:     &task.PullRequest{Number: 7, HeadRef: "agy/t-sync", HeadSHA: headSHA, BaseSHA: baseSHA, Round: 1, PriorReviewed: tc.priorReviewed},
			}
			res, err := Execute(context.Background(), tk, config(), ly, d)
			if err != nil || res.Outcome != task.ReadyForPR || len(res.Rounds) != 2 || res.ReviewsUsed != 2 {
				t.Fatalf("merge sync run = %+v, %v", res, err)
			}
			if len(rev.opts) != 2 || rev.opts[0].BaseSHA != baseSHA || !rev.opts[0].Fresh || rev.opts[1].Fresh {
				t.Fatalf("merge sync review opts = %+v", rev.opts)
			}
			if rev1 := res.Rounds[0].Review; rev1 == nil || rev1.Blocking != tc.wantBlocking || rev1.Filtered != tc.wantFiltered {
				t.Fatalf("merge sync round 1 review = %+v; want Blocking=%d Filtered=%d", rev1, tc.wantBlocking, tc.wantFiltered)
			}
			hasUntouched := strings.Contains(agent.prompts[1], "Untouched PR drift")
			if !strings.Contains(agent.prompts[1], "Conflict bug") || !strings.Contains(agent.prompts[1], "Harmonize bug") || !strings.Contains(agent.prompts[1], "Merged bug") || hasUntouched != tc.wantUntouchedP {
				t.Fatalf("merge sync round 2 prompt = %q (want untouched=%v)", agent.prompts[1], tc.wantUntouchedP)
			}
		})
	}
}

func TestMergeSyncExcludesPendingThreadPathsFromSeededCoverage(t *testing.T) {
	t.Parallel()
	gitCmd := func(dir string, args ...string) string {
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
	gitCmd(src, "init", "-q", "-b", "main")
	write("AGENTS.md", "rules")(t, src)
	write("pr_only.txt", "base\n")(t, src)
	write("thread_file.txt", "base\n")(t, src)
	write("conflict.txt", "base\n")(t, src)
	gitCmd(src, "add", "-A")
	gitCmd(src, "commit", "-q", "-m", "base")
	baseSHA := gitCmd(src, "rev-parse", "HEAD")

	gitCmd(src, "checkout", "-q", "-b", "agy/t-sync-thread")
	write("pr_only.txt", "pr-change\n")(t, src)
	write("thread_file.txt", "pr-thread-bug\n")(t, src)
	write("conflict.txt", "pr-conflict\n")(t, src)
	gitCmd(src, "add", "-A")
	gitCmd(src, "commit", "-q", "-m", "pr head")
	headSHA := gitCmd(src, "rev-parse", "HEAD")

	r1 := `{"type":"finding","severity":"major","fileName":"pr_only.txt","startLine":1,"title":"Untouched PR drift","comment":"Out of scope."}` + "\n" +
		`{"type":"finding","severity":"major","fileName":"thread_file.txt","startLine":1,"title":"Pending thread bug","comment":"Fix thread issue."}` + "\n" +
		`{"type":"complete","status":"review_completed","findings":2}`
	agent := &fakeAgent{t: t, steps: []step{
		{
			edit:    write("conflict.txt", "resolved\n"),
			outcome: "done",
			threads: `[{"id":"T1","verdict":"invalid","note":"unchanged in round 1"}]`,
		},
		{
			edit:     write("thread_file.txt", "fixed-thread\n"),
			outcome:  "done",
			findings: `[{"id":"F1","verdict":"fixed","note":"fixed pending thread"}]`,
			threads:  `[{"id":"T1","verdict":"fixed","note":"fixed pending thread"}]`,
		},
	}}
	rev := &fakeReviewer{results: []string{r1, clean}}

	d := newDeps(t, agent, rev, checkScript{})
	d.Clone = func(_ context.Context, _, branch string, repo gitx.Repo) error {
		if err := os.MkdirAll(filepath.Dir(repo.GitDir), 0o700); err != nil {
			return err
		}
		gitCmd(filepath.Dir(repo.GitDir), "clone", "-q", "--branch", branch, "--separate-git-dir="+repo.GitDir, src, repo.WorkTree)
		return nil
	}
	d.PrepareMerge = func(_ context.Context, _, _, _, _, _, _ string, _ func(string) bool, repo gitx.Repo) (gitx.MergePrep, error) {
		write("conflict.txt", "<<<<<<< HEAD\npr-conflict\n=======\nmain-conflict\n>>>>>>> main\n")(t, repo.WorkTree)
		return gitx.MergePrep{Conflicts: []string{"conflict.txt"}}, nil
	}

	ly := layout.Layout{Work: t.TempDir(), State: t.TempDir()}
	tk := task.Task{
		ID: "T-SYNC-TH", Kind: task.KindResolve, Repo: "demo", BaseRef: "main",
		Ticket: task.Ticket{Source: "manual", Key: "T-SYNC-TH", Title: "Sync with thread"},
		Budget: task.Budget{MaxCheckFixes: ptr(3)},
		PR: &task.PullRequest{
			Number: 8, HeadRef: "agy/t-sync-thread", HeadSHA: headSHA, BaseSHA: baseSHA, Round: 1, PriorReviewed: true,
			Threads: []task.Thread{{
				ID: "T1", NodeID: "PRRT_1", CommentID: 1, Path: "./thread_file.txt", Line: 1, ByBot: true,
				Asks: []task.Ask{{Author: "coderabbitai[bot]", Role: task.RoleReviewBot, Body: "Fix thread issue"}},
			}},
		},
	}
	res, err := Execute(context.Background(), tk, config(), ly, d)
	if err != nil || res.Outcome != task.ReadyForPR || len(res.Rounds) != 2 || res.ReviewsUsed != 2 {
		t.Fatalf("merge sync with thread run = %+v, %v", res, err)
	}
	if rev1 := res.Rounds[0].Review; rev1 == nil || rev1.Blocking != 1 || rev1.Filtered != 1 {
		t.Fatalf("round 1 review = %+v; want Blocking=1 Filtered=1", rev1)
	}
	if !strings.Contains(agent.prompts[1], "Pending thread bug") || strings.Contains(agent.prompts[1], "Untouched PR drift") {
		t.Fatalf("round 2 prompt = %q; want Pending thread bug without Untouched PR drift", agent.prompts[1])
	}
}

func TestMultiRoundReviewSkipsDigestRecordingWhenTreeMovesDuringReview(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		result string
	}{
		{name: "blocking", result: blocking},
		{name: "clean", result: clean},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tk := newTask()
			agent := &fakeAgent{t: t, steps: []step{
				{edit: write("site.txt", "before-review\n"), outcome: "done"},
			}}
			rev := &fakeReviewer{
				results: []string{tc.result},
				during: func(dir string) {
					write("site.txt", "mutated-during-review\n")(t, dir)
				},
			}
			res, _ := executeTask(context.Background(), t, tk, agent, rev, checkScript{})
			if res.Outcome != task.NeedsHuman || !strings.Contains(res.Reason, "working tree changed while CodeRabbit was reviewing it") {
				t.Fatalf("%s tree move = %+v", tc.name, res)
			}
			if len(res.ReviewedFiles) != 0 || len(res.OpenFindings) != 0 {
				t.Fatalf("%s tree move recorded state: reviewed=%v open=%v", tc.name, res.ReviewedFiles, res.OpenFindings)
			}
		})
	}
}

func TestPreReviewDigestsPreservesLeadingSpaceGitPath(t *testing.T) {
	t.Parallel()
	t.Run("detects mutation during review", func(t *testing.T) {
		tk := newTask()
		agent := &fakeAgent{t: t, steps: []step{
			{edit: write(" spaced.txt", "before-review\n"), outcome: "done"},
		}}
		rev := &fakeReviewer{
			results: []string{clean},
			during: func(dir string) {
				write(" spaced.txt", "mutated-during-review\n")(t, dir)
			},
		}
		res, _ := executeTask(context.Background(), t, tk, agent, rev, checkScript{})
		if res.Outcome != task.NeedsHuman || !strings.Contains(res.Reason, "working tree changed while CodeRabbit was reviewing it") {
			t.Fatalf("spaced path tree move = %+v", res)
		}
	})

	t.Run("hashes exact path and filters drift", func(t *testing.T) {
		tk := newTask()
		tk.Budget.MaxCheckFixes = ptr(5)
		r1 := `{"type":"finding","severity":"major","fileName":"regular.txt","startLine":1,"title":"Fix regular","comment":"Fix."}` + "\n" +
			`{"type":"complete","status":"review_completed","findings":1}`
		r2 := `{"type":"finding","severity":"major","fileName":"spaced.txt","startLine":1,"title":"Drift on spaced","comment":"Ignore."}` + "\n" +
			`{"type":"complete","status":"review_completed","findings":1}`
		agent := &fakeAgent{t: t, steps: []step{
			{edit: both(write(" spaced.txt", "stable\n"), write("regular.txt", "v1\n")), outcome: "done"},
			{edit: write("regular.txt", "v2\n"), outcome: "done", findings: `[{"id":"F1","verdict":"fixed","note":"fixed regular"}]`},
		}}
		rev := &fakeReviewer{results: []string{r1, r2}}
		res, _ := executeTask(context.Background(), t, tk, agent, rev, checkScript{})
		if res.Outcome != task.ReadyForPR || len(res.Rounds) != 2 || res.Rounds[1].Review == nil || res.Rounds[1].Review.Filtered != 1 {
			t.Fatalf("spaced path drift run = %+v", res)
		}
		if d := res.ReviewedFiles["spaced.txt"]; d == "" || d == "missing" {
			t.Fatalf("ReviewedFiles[spaced.txt] = %q; want content digest", d)
		}
		if got := res.ReviewedFiles["spaced.txt"]; !strings.HasPrefix(got, "path=207370616365642e747874|") {
			t.Fatalf("ReviewedFiles[spaced.txt] = %q; want encoded leading-space path digest", got)
		}
	})

	t.Run("does not suppress distinct disk path with identical bytes", func(t *testing.T) {
		tk := newTask()
		tk.Budget.MaxReviews = 2
		tk.Budget.MaxCheckFixes = ptr(5)
		r1 := `{"type":"finding","severity":"major","fileName":"regular.txt","startLine":1,"title":"Fix regular","comment":"Fix."}` + "\n" +
			`{"type":"complete","status":"review_completed","findings":1}`
		r2 := `{"type":"finding","severity":"major","fileName":"spaced.txt","startLine":1,"title":"Real issue on trimmed file","comment":"Do not suppress."}` + "\n" +
			`{"type":"complete","status":"review_completed","findings":1}`
		replaceWithTrimmed := func(t *testing.T, dir string) {
			t.Helper()
			if err := os.Remove(filepath.Join(dir, " spaced.txt")); err != nil {
				t.Fatal(err)
			}
			write("spaced.txt", "stable\n")(t, dir)
		}
		agent := &fakeAgent{t: t, steps: []step{
			{edit: both(write(" spaced.txt", "stable\n"), write("regular.txt", "v1\n")), outcome: "done"},
			{edit: both(write("regular.txt", "v2\n"), replaceWithTrimmed), outcome: "done", findings: `[{"id":"F1","verdict":"fixed","note":"fixed regular"}]`},
		}}
		rev := &fakeReviewer{results: []string{r1, r2}}
		res, _ := executeTask(context.Background(), t, tk, agent, rev, checkScript{})
		if res.Outcome != task.NeedsHuman || len(res.Rounds) != 2 {
			t.Fatalf("cross-path run = %+v; want NeedsHuman on round 2", res)
		}
		if rev := res.Rounds[1].Review; rev == nil || rev.Filtered != 0 || rev.Blocking != 1 {
			t.Fatalf("round 2 review = %+v; want Filtered=0, Blocking=1", rev)
		}
	})
}
