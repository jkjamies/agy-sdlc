package run

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

func TestSinglePassReviewFindingsTriggerOneFixTurnThenFinishReadyForPR(t *testing.T) {
	t.Parallel()
	tk := newTask()
	agent := &fakeAgent{t: t, steps: []step{
		{edit: write("site.txt", "attempt 0\n"), outcome: "done"},
		{edit: write("site.txt", "attempt 1\n"), outcome: "done", findings: `[{"id":"F1","verdict":"fixed","note":"fixed greeting"}]`},
	}}
	rev := &fakeReviewer{results: []string{blocking}}
	res, p := executeTask(context.Background(), t, tk, agent, rev, checkScript{})
	if res.Outcome != task.ReadyForPR || len(res.Rounds) != 2 || res.ReviewsUsed != 1 || len(rev.opts) != 1 {
		t.Fatalf("result = %+v, calls=%d", res, len(rev.opts))
	}
	if !strings.Contains(agent.prompts[1], "[major] site.txt — Wrong") || !strings.Contains(agent.prompts[1], "Say hello properly.") {
		t.Fatalf("review feedback = %q", agent.prompts[1])
	}
	if _, err := os.Stat(filepath.Join(p.Out, "change.patch")); err != nil {
		t.Fatal("a ready_for_pr result should carry the verified patch")
	}
}

func TestAnIncompleteReviewLeavesTheChangeUnreviewed(t *testing.T) {
	t.Parallel()
	agent := &fakeAgent{t: t, steps: []step{{edit: write("site.txt", "hello\n"), outcome: "done"}}}
	res, out := execute(t, agent, &fakeReviewer{results: []string{broken}}, checkScript{})
	// Not fed back: the review, not the change, is what failed. The change
	// passed its checks, so it goes up for the owner, unreviewed.
	if res.Outcome != task.Unreviewed || !strings.Contains(res.Reason, "the CodeRabbit review didn't finish") || len(agent.prompts) != 1 {
		t.Fatalf("result = %+v, agent calls = %d", res, len(agent.prompts))
	}
	if res.ReviewsUsed != 1 {
		t.Fatalf("reviews used = %d; a review that came back incomplete still counts against the quota", res.ReviewsUsed)
	}
	if r := res.Rounds[0]; r.Verdict != "review incomplete" || r.Review == nil || r.Review.Incomplete == "" || r.Review.Clean {
		t.Fatalf("round = %+v; it says the review didn't finish, and isn't clean", r)
	}
	if patch, err := readFile(out, "change.patch"); err != nil || !strings.Contains(string(patch), "+hello") || res.Patch != "change.patch" {
		t.Fatalf("patch = %q, %v; the change that passed its checks goes up", patch, err)
	}
}

func TestAReviewThatFailsToRunLeavesTheChangeUnreviewed(t *testing.T) {
	t.Parallel()
	// No review scripted: the reviewer can't run, as with no CLI, or one
	// that isn't signed in.
	agent := &fakeAgent{t: t, steps: []step{{edit: write("site.txt", "hello\n"), outcome: "done"}}}
	res, out := execute(t, agent, &fakeReviewer{}, checkScript{})
	if res.Outcome != task.Unreviewed || !strings.Contains(res.Reason, "the CodeRabbit review failed to run: no review scripted") || len(agent.prompts) != 1 {
		t.Fatalf("result = %+v, agent calls = %d", res, len(agent.prompts))
	}
	if res.Rounds[0].Verdict != "review failed to run" {
		t.Fatalf("round = %+v", res.Rounds[0])
	}
	if patch, err := readFile(out, "change.patch"); err != nil || !strings.Contains(string(patch), "+hello") {
		t.Fatalf("patch = %q, %v", patch, err)
	}
}

func TestATreeThatMovesWhileTheReviewFailsNeedsAPerson(t *testing.T) {
	t.Parallel()
	// Stands in for a process a check left running: then the checks don't
	// cover the tree that would go up either.
	agent := &fakeAgent{t: t, steps: []step{{edit: write("site.txt", "hello\n"), outcome: "done"}}}
	reviewer := &fakeReviewer{during: func(dir string) { write("src/late.ts", "export {}\n")(t, dir) }}
	res, _ := execute(t, agent, reviewer, checkScript{})
	if res.Outcome != task.NeedsHuman || !strings.Contains(res.Reason, "changed after the checks") {
		t.Fatalf("result = %+v", res)
	}
}

func TestWithCodeRabbitOffAChangeGoesUpUnreviewed(t *testing.T) {
	t.Parallel()
	agent := &fakeAgent{t: t, steps: []step{{edit: write("site.txt", "hello\n"), outcome: "done"}}}
	reviewer := &fakeReviewer{results: []string{clean}}
	res, p := executeOff(t, newTask(), agent, reviewer)
	if res.Outcome != task.Unreviewed || !strings.Contains(res.Reason, "the repo config turns the CodeRabbit review off") {
		t.Fatalf("result = %+v", res)
	}
	if len(reviewer.envs) != 0 || res.ReviewsUsed != 0 || res.Rounds[0].Review != nil {
		t.Fatalf("the review ran %d times, used %d; with it off, nothing goes to CodeRabbit", len(reviewer.envs), res.ReviewsUsed)
	}
	if patch, err := readFile(p.Out, "change.patch"); err != nil || !strings.Contains(string(patch), "+hello") {
		t.Fatalf("patch = %q, %v", patch, err)
	}
}

func TestWithCodeRabbitOffTheChecksStillGateTheChange(t *testing.T) {
	t.Parallel()
	agent := &fakeAgent{t: t, steps: []step{
		{edit: write("site.txt", "hello?\n"), outcome: "done"},
		{edit: write("site.txt", "hello\n"), outcome: "done"},
	}}
	ly := layout.Layout{Work: t.TempDir(), State: t.TempDir()}
	cfg := config()
	cfg.CodeRabbitOff = true
	res, err := Execute(context.Background(), newTask(), cfg, ly, newDeps(t, agent, &fakeReviewer{}, checkScript{fail: map[string][]int{"a11y": {1}}}))
	if err != nil || res.Outcome != task.Unreviewed || len(res.Rounds) != 2 || res.Rounds[0].Verdict != "check a11y failed" {
		t.Fatalf("result = %+v, %v; a failing check still goes back to the agent", res, err)
	}
}

// refused is the CLI's answer when the account's reviews are used up for
// now, as it gave one live on KodalityWasm #55.
const refused = `{"type":"error","errorType":"rate_limit","message":"Rate limit exceeded","recoverable":true,"metadata":{"waitTime":"8 seconds"}}`

func TestARefusedReviewIsWaitedOut(t *testing.T) {
	t.Parallel()
	agent := &fakeAgent{t: t, steps: []step{{edit: write("site.txt", "hello\n"), outcome: "done"}}}
	reviewer := &fakeReviewer{results: []string{refused, clean}}
	var slept []time.Duration
	res, p := executeWith(t, newTask(), agent, reviewer, checkScript{}, func(d *Deps) {
		d.Sleep = func(_ context.Context, w time.Duration) error { slept = append(slept, w); return nil }
	})
	if res.Outcome != task.ReadyForPR || res.ReviewsUsed != 1 || len(res.Rounds) != 1 {
		t.Fatalf("result = %+v; a refusal is waited out, and costs no review", res)
	}
	if len(slept) != 1 || slept[0] != 18*time.Second {
		t.Fatalf("slept %v", slept)
	}
	log, err := os.ReadFile(filepath.Join(p.Out, "logs", "review-1.ndjson"))
	if err != nil || len(strings.Split(strings.TrimSpace(string(log)), "\n")) != 2 || !strings.Contains(string(log), "rate_limit") {
		t.Fatalf("log = %q, %v; it keeps every attempt, one event a line", log, err)
	}
}

func TestARefusalLongerThanTheRunsBudgetIsntWaitedOut(t *testing.T) {
	t.Parallel()
	agent := &fakeAgent{t: t, steps: []step{{edit: write("site.txt", "hello\n"), outcome: "done"}}}
	long := `{"type":"error","errorType":"rate_limit","recoverable":true,"metadata":{"waitTime":"3 hours"}}`
	reviewer := &fakeReviewer{results: []string{long}}
	slept := false
	res, _ := executeWith(t, newTask(), agent, reviewer, checkScript{}, func(d *Deps) {
		d.Sleep = func(context.Context, time.Duration) error { slept = true; return nil }
	})
	if res.Outcome != task.Unreviewed || !strings.Contains(res.Reason, "rate_limit") || slept || res.ReviewsUsed != 0 {
		t.Fatalf("result = %+v, slept = %v; a wait past the run's budget isn't taken, and the change goes up unreviewed", res, slept)
	}
}

func TestARefusalIsWaitedOutOnlyAFewTimes(t *testing.T) {
	t.Parallel()
	agent := &fakeAgent{t: t, steps: []step{{edit: write("site.txt", "hello\n"), outcome: "done"}}}
	reviewer := &fakeReviewer{results: []string{refused, refused, refused, refused, clean}}
	waits := 0
	res, _ := executeWith(t, newTask(), agent, reviewer, checkScript{}, func(d *Deps) {
		d.Sleep = func(context.Context, time.Duration) error { waits++; return nil }
	})
	if res.Outcome != task.Unreviewed || waits != 3 || len(reviewer.results) != 1 {
		t.Fatalf("result = %+v after %d waits, %d reviews left", res, waits, len(reviewer.results))
	}
}

// connErr is the CLI's answer when the WebSocket drops mid-stream and the CLI
// marks the connection failure recoverable.
const connErr = `{"type":"error","errorType":"connection","message":"Connection failed: WebSocket closed","recoverable":true,"details":{"cause":{"name":"TRPCWebSocketClosedError"},"name":"TRPCClientError"}}`

func TestATransientConnectionErrorIsRetried(t *testing.T) {
	t.Parallel()
	agent := &fakeAgent{t: t, steps: []step{{edit: write("site.txt", "hello\n"), outcome: "done"}}}
	reviewer := &fakeReviewer{results: []string{connErr, clean}}
	var slept []time.Duration
	res, p := executeWith(t, newTask(), agent, reviewer, checkScript{}, func(d *Deps) {
		d.Sleep = func(_ context.Context, w time.Duration) error { slept = append(slept, w); return nil }
	})
	if res.Outcome != task.ReadyForPR || res.ReviewsUsed != 1 || len(res.Rounds) != 1 {
		t.Fatalf("result = %+v; a transient connection error is retried and succeeds", res)
	}
	if len(slept) != 1 || slept[0] != 15*time.Second {
		t.Fatalf("slept %v", slept)
	}
	log, err := os.ReadFile(filepath.Join(p.Out, "logs", "review-1.ndjson"))
	if err != nil || len(strings.Split(strings.TrimSpace(string(log)), "\n")) != 2 || !strings.Contains(string(log), "TRPCWebSocketClosedError") {
		t.Fatalf("log = %q, %v; it keeps every attempt, one event a line", log, err)
	}
}

func TestMinorPiggybackingAndMinorThreshold(t *testing.T) {
	t.Parallel()
	oneMinor := `{"type":"finding","severity":"minor","fileName":"site.txt","startLine":1,"title":"Nit one","comment":"Use greeting."}` + "\n" +
		`{"type":"complete","status":"review_completed","findings":1}`
	twoMinors := `{"type":"finding","severity":"minor","fileName":"site.txt","startLine":1,"title":"Nit one","comment":"Use greeting."}` + "\n" +
		`{"type":"finding","severity":"minor","fileName":"site.txt","startLine":30,"title":"Nit two","comment":"Trim space."}` + "\n" +
		`{"type":"complete","status":"review_completed","findings":2}`
	threeMinors := `{"type":"finding","severity":"minor","fileName":"site.txt","startLine":1,"title":"Nit one","comment":"Use greeting."}` + "\n" +
		`{"type":"finding","severity":"minor","fileName":"site.txt","startLine":30,"title":"Nit two","comment":"Trim space."}` + "\n" +
		`{"type":"finding","severity":"minor","fileName":"site.txt","startLine":60,"title":"Nit three","comment":"Add doc."}` + "\n" +
		`{"type":"complete","status":"review_completed","findings":3}`
	majorAndMinor := `{"type":"finding","severity":"major","fileName":"site.txt","startLine":1,"title":"Bug","comment":"Fix crash."}` + "\n" +
		`{"type":"finding","severity":"minor","fileName":"site.txt","startLine":30,"title":"Nit two","comment":"Trim space."}` + "\n" +
		`{"type":"complete","status":"review_completed","findings":2}`

	// 1. One or two minors below minor_threshold (default 3) ship on Round 1 without extra turn.
	tkDefault := newTask()
	tkDefault.Budget.MaxCheckFixes = nil
	a1 := &fakeAgent{t: t, steps: []step{{edit: write("site.txt", "hello\n"), outcome: "done"}}}
	res1, _ := executeTask(context.Background(), t, tkDefault, a1, &fakeReviewer{results: []string{oneMinor}}, checkScript{})
	if res1.Outcome != task.ReadyForPR || len(res1.Rounds) != 1 || res1.ReviewsUsed != 1 {
		t.Fatalf("lone minor with default threshold = %+v", res1)
	}
	a1Two := &fakeAgent{t: t, steps: []step{{edit: write("site.txt", "hello\n"), outcome: "done"}}}
	res1Two, _ := executeTask(context.Background(), t, tkDefault, a1Two, &fakeReviewer{results: []string{twoMinors}}, checkScript{})
	if res1Two.Outcome != task.ReadyForPR || len(res1Two.Rounds) != 1 || res1Two.ReviewsUsed != 1 {
		t.Fatalf("two minors with default threshold 3 = %+v", res1Two)
	}

	// 2. Three minors (>= 3) trigger one local review-fix round and finish directly after checks pass.
	a2 := &fakeAgent{t: t, steps: []step{
		{edit: write("site.txt", "v1\n"), outcome: "done"},
		{edit: write("site.txt", "v2\n"), outcome: "done", findings: `[{"id":"F1","verdict":"fixed","note":"updated"},{"id":"F2","verdict":"fixed","note":"trimmed"},{"id":"F3","verdict":"fixed","note":"documented"}]`},
	}}
	rev2 := &fakeReviewer{results: []string{threeMinors}}
	res2, _ := executeTask(context.Background(), t, tkDefault, a2, rev2, checkScript{})
	if res2.Outcome != task.ReadyForPR || len(res2.Rounds) != 2 || res2.ReviewsUsed != 1 {
		t.Fatalf("three minors cluster = %+v", res2)
	}
	if len(rev2.opts) != 1 || !rev2.opts[0].Deep {
		t.Fatalf("review Deep flags = %+v; want [{Deep:true}]", rev2.opts)
	}
	if !strings.Contains(a2.prompts[1], "F1. [minor] site.txt:1 — Nit one") || !strings.Contains(a2.prompts[1], "F3. [minor] site.txt:60 — Nit three") {
		t.Fatalf("minor cluster prompt = %q", a2.prompts[1])
	}

	// 3. Explicit minor_threshold=0 skips minor-only clusters, explicit minor_threshold=2 triggers on 2,
	//    and blocking rounds send ONLY blocking findings without piggybacking active minors while staging DIFF-MANIFEST.
	tkZero := newTask()
	tkZero.Budget.MaxCheckFixes = nil
	tkZero.Budget.MinorThreshold = ptr(0)
	a3 := &fakeAgent{t: t, steps: []step{{edit: write("site.txt", "v1\n"), outcome: "done"}}}
	res3, _ := executeTask(context.Background(), t, tkZero, a3, &fakeReviewer{results: []string{threeMinors}}, checkScript{})
	if res3.Outcome != task.ReadyForPR || len(res3.Rounds) != 1 || res3.ReviewsUsed != 1 {
		t.Fatalf("minor_threshold=0 on minor cluster = %+v", res3)
	}
	tkTwo := newTask()
	tkTwo.Budget.MaxCheckFixes = nil
	tkTwo.Budget.MinorThreshold = ptr(2)
	aTwo := &fakeAgent{t: t, steps: []step{
		{edit: write("site.txt", "v1\n"), outcome: "done"},
		{edit: write("site.txt", "v2\n"), outcome: "done"},
	}}
	resTwo, _ := executeTask(context.Background(), t, tkTwo, aTwo, &fakeReviewer{results: []string{twoMinors}}, checkScript{})
	if resTwo.Outcome != task.ReadyForPR || len(resTwo.Rounds) != 2 || resTwo.ReviewsUsed != 1 {
		t.Fatalf("explicit minor_threshold=2 on two minors = %+v", resTwo)
	}
	var stagedChunkPath string
	var a4 *fakeAgent
	a4 = &fakeAgent{t: t, steps: []step{
		{edit: write("site.txt", "v1\n"), outcome: "done"},
		{
			edit: func(t *testing.T, dir string) {
				stagedChunkPath = extractStagedReviewDiffPath(t, a4.prompts[1])
				info, err := os.Stat(stagedChunkPath)
				if err != nil {
					t.Fatalf("staged review diff missing during fix turn: %v", err)
				}
				if info.Mode().Perm() != 0o400 {
					t.Fatalf("staged review diff mode = %04o, want 0400", info.Mode().Perm())
				}
				raw, err := os.ReadFile(stagedChunkPath)
				if err != nil || !strings.Contains(string(raw), "+v1") {
					t.Fatalf("staged review diff content = %q, %v", raw, err)
				}
				write("site.txt", "v2\n")(t, dir)
			},
			outcome:  "done",
			findings: `[{"id":"F1","verdict":"fixed","note":"fixed crash"}]`,
		},
	}}
	res4, _ := executeTask(context.Background(), t, tkDefault, a4, &fakeReviewer{results: []string{majorAndMinor}}, checkScript{})
	if res4.Outcome != task.ReadyForPR || !strings.Contains(a4.prompts[1], "F1. [major] site.txt:1 — Bug") || strings.Contains(a4.prompts[1], "Nit two") || strings.Contains(a4.prompts[1], "F2.") {
		t.Fatalf("blocking-only fix prompt = %+v, prompt=%q", res4, a4.prompts[1])
	}
	if stagedChunkPath == "" {
		t.Fatal("expected staged review diff path to be captured during fix turn")
	}
	if _, err := os.Stat(filepath.Dir(stagedChunkPath)); !os.IsNotExist(err) {
		t.Fatalf("staged DiffDir %q was not cleaned up on run exit: %v", filepath.Dir(stagedChunkPath), err)
	}
}

func extractStagedReviewDiffPath(t *testing.T, prompt string) string {
	t.Helper()
	for _, line := range strings.Split(prompt, "\n") {
		if !strings.HasPrefix(line, "- ") || !strings.Contains(line, "review-001.diff") {
			continue
		}
		rest := strings.TrimPrefix(line, "- ")
		if idx := strings.Index(rest, " ("); idx > 0 {
			return rest[:idx]
		}
	}
	t.Fatalf("no staged review-001.diff entry found in prompt:\n%s", prompt)
	return ""
}

func TestAdversarialInvalidVerdictSettlesUnchangedTreeWithoutExtraReview(t *testing.T) {
	t.Parallel()
	falsePosAndLoneMinor := `{"type":"finding","severity":"major","fileName":"site.txt","startLine":1,"title":"False positive","comment":"Wrong claim."}` + "\n" +
		`{"type":"finding","severity":"minor","fileName":"site.txt","startLine":40,"title":"Small nit","comment":"Optional."}` + "\n" +
		`{"type":"complete","status":"review_completed","findings":2}`
	tk := newTask()
	tk.Budget.MaxCheckFixes = nil

	// Unchanged tree + cited invalid verdict settles immediately with 1 review and no extra check run.
	agent := &fakeAgent{t: t, steps: []step{
		{edit: write("site.txt", "verified\n"), outcome: "done"},
		{outcome: "done", findings: `[{"id":"F1","verdict":"invalid","note":"already guarded per okf/standards/security.md"}]`},
	}}
	// Fail build on call 2 to prove Checks are NOT re-run when verifiedPatch is unchanged.
	cs := checkScript{fail: map[string][]int{"build": {2}}}
	res, p := executeTask(context.Background(), t, tk, agent, &fakeReviewer{results: []string{falsePosAndLoneMinor}}, cs)
	if res.Outcome != task.ReadyForPR || res.ReviewsUsed != 1 || len(res.Rounds) != 2 {
		t.Fatalf("unchanged invalid triage = %+v", res)
	}
	patch, err := readFile(p.Out, "change.patch")
	if err != nil || !strings.Contains(string(patch), "+verified") {
		t.Fatalf("verified patch = %q, %v", patch, err)
	}

	// Uncited invalid verdict (empty note) on unchanged tree is refused fail-closed.
	uncited := &fakeAgent{t: t, steps: []step{
		{edit: write("site.txt", "verified\n"), outcome: "done"},
		{outcome: "done", findings: `[{"id":"F1","verdict":"invalid","note":"   "}]`},
	}}
	resUncited, _ := executeTask(context.Background(), t, tk, uncited, &fakeReviewer{results: []string{falsePosAndLoneMinor}}, checkScript{})
	if resUncited.Outcome != task.NeedsHuman || !strings.Contains(resUncited.Reason, "left CodeRabbit findings unaddressed") {
		t.Fatalf("uncited invalid triage = %+v", resUncited)
	}

	// Mixed invalid + fixed verdicts record both FixedFindings and DeclinedFindings and finish after 1 CLI review.
	twoMajors := `{"type":"finding","severity":"major","fileName":"site.txt","startLine":1,"title":"False positive","comment":"Wrong claim."}` + "\n" +
		`{"type":"finding","severity":"major","fileName":"site.txt","startLine":50,"title":"Real bug","comment":"Fix typo."}` + "\n" +
		`{"type":"complete","status":"review_completed","findings":2}`
	mixed := &fakeAgent{t: t, steps: []step{
		{edit: write("site.txt", "v1\n"), outcome: "done"},
		{edit: write("site.txt", "v2\n"), outcome: "done", findings: `[{"id":"F1","verdict":"invalid","note":"deliberate contract"},{"id":"F2","verdict":"fixed","note":"fixed typo"}]`},
	}}
	resMixed, _ := executeTask(context.Background(), t, tk, mixed, &fakeReviewer{results: []string{twoMajors}}, checkScript{})
	if resMixed.Outcome != task.ReadyForPR || resMixed.ReviewsUsed != 1 || len(resMixed.FixedFindings) != 1 || len(resMixed.DeclinedFindings) != 1 {
		t.Fatalf("mixed invalid+fixed = %+v", resMixed)
	}
}

func TestNeedsPersonBypassFindingsSafely(t *testing.T) {
	t.Parallel()
	tk := newTask()
	tk.Budget.MaxCheckFixes = nil

	// needs_person scrubs credentials in notes and finishes ReadyForPR with BypassedFindings on PR tasks,
	// or NeedsHuman with patch on NoPR tasks.
	secret := "ghp_" + strings.Repeat("z", 36)
	npSteps := []step{
		{edit: write("site.txt", "v1\n"), outcome: "done"},
		{outcome: "done", findings: `[{"id":"F1","verdict":"needs_person","note":"owner choice: ` + secret + `"}]`},
	}
	resPR, _ := executeTask(context.Background(), t, tk, &fakeAgent{t: t, steps: npSteps}, &fakeReviewer{results: []string{blocking}}, checkScript{})
	if resPR.Outcome != task.ReadyForPR || !resPR.HasBypassedBlocking() || strings.Contains(resPR.BypassedFindings[0].Note, secret) || resPR.BypassedFindings[0].Note != "[credential withheld]" {
		t.Fatalf("needs_person PR result = %+v", resPR)
	}

	// needs_person alongside an edit for another finding still holds the PR with BypassedFindings after post-fix checks pass.
	twoFindings := `{"type":"finding","severity":"major","fileName":"site.txt","startLine":1,"title":"Owner policy","comment":"Decide."}` + "\n" +
		`{"type":"finding","severity":"major","fileName":"site.txt","startLine":40,"title":"Typo","comment":"Fix greeting."}` + "\n" +
		`{"type":"complete","status":"review_completed","findings":2}`
	editAndBypass := []step{
		{edit: write("site.txt", "v1\n"), outcome: "done"},
		{edit: write("site.txt", "v2\n"), outcome: "done", findings: `[{"id":"F1","verdict":"needs_person","note":"owner policy"},{"id":"F2","verdict":"fixed","note":"fixed greeting"}]`},
	}
	resMix, _ := executeTask(context.Background(), t, tk, &fakeAgent{t: t, steps: editAndBypass}, &fakeReviewer{results: []string{twoFindings}}, checkScript{})
	if resMix.Outcome != task.ReadyForPR || resMix.ReviewsUsed != 1 || !resMix.HasBypassedBlocking() || len(resMix.BypassedFindings) != 1 || resMix.BypassedFindings[0].Reason != task.BypassNeedsPerson {
		t.Fatalf("edit + needs_person result = %+v", resMix)
	}

	tkNoPR := tk
	tkNoPR.NoPR = true
	tkNoPR.ScheduleBranch = "agy/sched-nightly"
	npSteps2 := []step{
		{edit: write("site.txt", "v1\n"), outcome: "done"},
		{outcome: "done", findings: `[{"id":"F1","verdict":"needs_person","note":"owner must choose schema"}]`},
	}
	resNoPR, outNoPR := executeTask(context.Background(), t, tkNoPR, &fakeAgent{t: t, steps: npSteps2}, &fakeReviewer{results: []string{blocking}}, checkScript{})
	if resNoPR.Outcome != task.NeedsHuman || resNoPR.Patch != "change.patch" {
		t.Fatalf("needs_person NoPR result = %+v", resNoPR)
	}
	if _, err := os.Stat(filepath.Join(outNoPR.Out, "change.patch")); err != nil {
		t.Fatalf("NoPR patch missing: %v", err)
	}
}

func TestContinueRestoresBypassedFindings(t *testing.T) {
	t.Parallel()
	r1 := `{"type":"finding","severity":"major","fileName":"a.txt","startLine":1,"title":"Owner decision","comment":"Requires product call."}` + "\n" +
		`{"type":"finding","severity":"major","fileName":"b.txt","startLine":1,"title":"Fix b","comment":"Fix b."}` + "\n" +
		`{"type":"complete","status":"review_completed","findings":2}`
	reEmitted := `{"type":"finding","severity":"major","fileName":"a.txt","startLine":1,"title":"Owner decision","comment":"Requires product call."}` + "\n" +
		`{"type":"complete","status":"review_completed","findings":1}`

	cases := []struct {
		name          string
		resumedReview string
	}{
		{name: "clean resumed pass retains disposition", resumedReview: clean},
		{name: "re-emitted bypassed finding stays suppressed", resumedReview: reEmitted},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ly := layout.Layout{Work: t.TempDir(), State: t.TempDir()}
			tk1 := newTask()
			tk1.Budget.MaxCheckFixes = ptr(0)
			agent1 := &fakeAgent{t: t, steps: []step{
				{edit: both(write("a.txt", "v1\n"), write("b.txt", "v1\n")), outcome: "done"},
				{edit: write("b.txt", "v2\n"), outcome: "done", findings: `[{"id":"F1","verdict":"needs_person","note":"owner decision"},{"id":"F2","verdict":"fixed","note":"fixed b"}]`},
			}}
			rev1 := &fakeReviewer{results: []string{r1}}
			res1, err := Execute(context.Background(), tk1, config(), ly, newDeps(t, agent1, rev1, checkScript{fail: map[string][]int{"build": {2}}}))
			if err != nil || res1.Outcome != task.NeedsHuman || res1.Patch != "change.patch" {
				t.Fatalf("first run = %+v, %v", res1, err)
			}
			if len(res1.BypassedFindings) != 1 || res1.BypassedFindings[0].Reason != task.BypassNeedsPerson {
				t.Fatalf("saved bypassed findings = %+v", res1.BypassedFindings)
			}

			tk2 := newTask()
			tk2.Resume = true
			tk2.Budget.MaxCheckFixes = ptr(5)
			agent2 := &fakeAgent{t: t, steps: []step{
				{edit: write("b.txt", "v3\n"), outcome: "done"},
			}}
			rev2 := &fakeReviewer{results: []string{tc.resumedReview}}
			res2, err := Execute(context.Background(), tk2, config(), ly, newDeps(t, agent2, rev2, checkScript{}))
			if err != nil || res2.Outcome != task.ReadyForPR || len(res2.Rounds) != 1 || res2.ReviewsUsed != 1 {
				t.Fatalf("resumed run = %+v, %v", res2, err)
			}
			if !res2.HasBypassedBlocking() || len(res2.BypassedFindings) != 1 {
				t.Fatalf("resumed bypassed findings = %+v", res2.BypassedFindings)
			}
			got := res2.BypassedFindings[0]
			if got.Reason != task.BypassNeedsPerson || !got.Blocking || got.Note != "owner decision" {
				t.Fatalf("restored bypassed finding = %+v; want needs_person blocking", got)
			}
			if rev := res2.Rounds[0].Review; rev == nil || rev.Clean || rev.Blocking != 0 {
				t.Fatalf("resumed review = %+v; want non-clean with Blocking=0", rev)
			}
		})
	}
}

func TestSettledSameTreeReviewRoundWithDeniedToolFinishesReadyForPR(t *testing.T) {
	t.Parallel()
	t.Run("settled verdicts finish ReadyForPR despite mid-turn soft denial", func(t *testing.T) {
		agent := &fakeAgent{t: t, steps: []step{
			{edit: write("site.txt", "hello\n"), outcome: "done"},
			{
				outcome:  "done",
				stderr:   `tool denied: required the "command" permission`,
				findings: `[{"id":"F1","verdict":"invalid","note":"false positive"}]`,
			},
		}}
		res, p := executeTask(context.Background(), t, newTask(), agent, &fakeReviewer{results: []string{blocking}}, checkScript{})
		if res.Outcome != task.ReadyForPR || res.Patch != "change.patch" || !res.PatchVerified {
			t.Fatalf("result = %+v; want ReadyForPR with verified patch", res)
		}
		if res.Rounds[1].Verdict != "clean after finding triage" {
			t.Fatalf("round 2 verdict = %q; want clean after finding triage", res.Rounds[1].Verdict)
		}
		if patch, err := readFile(p.Out, "change.patch"); err != nil || !strings.Contains(string(patch), "+hello") {
			t.Fatalf("patch = %q, %v", patch, err)
		}
	})

	t.Run("unsettled verdicts with denial fail preserving verified patch", func(t *testing.T) {
		agent := &fakeAgent{t: t, steps: []step{
			{edit: write("site.txt", "hello\n"), outcome: "done"},
			{
				outcome:  "done",
				stderr:   `tool denied: required the "command" permission`,
				findings: `[{"id":"F1","verdict":"fixed","note":"claimed fixed without edits"}]`,
			},
		}}
		res, p := executeTask(context.Background(), t, newTask(), agent, &fakeReviewer{results: []string{blocking}}, checkScript{})
		if res.Outcome != task.Failed || !strings.Contains(res.Reason, "agy denied command") {
			t.Fatalf("result = %+v; want Failed citing denied tool", res)
		}
		if res.Patch != "change.patch" || !res.PatchVerified {
			t.Fatalf("result patch = %q, PatchVerified = %v; want preserved verified checkpoint", res.Patch, res.PatchVerified)
		}
		if patch, err := readFile(p.Out, "change.patch"); err != nil || !strings.Contains(string(patch), "+hello") {
			t.Fatalf("patch = %q, %v", patch, err)
		}
	})
}

func TestResultReviewStatsDispositionsAndDedup(t *testing.T) {
	t.Parallel()
	t.Run("fixed invalid and non-blocking computed from single-pass verdicts", func(t *testing.T) {
		tk := newTask()
		agent := &fakeAgent{
			t: t,
			steps: []step{
				{outcome: "done", edit: write("site.txt", "step1\n")},
				{
					outcome:  "done",
					edit:     write("site.txt", "step2\n"),
					findings: `[{"id":"F1","verdict":"fixed","note":"fixed crash"},{"id":"F2","verdict":"invalid","note":"handled by caller"}]`,
				},
			},
		}
		fCrit := `{"type":"finding","severity":"critical","fileName":"site.txt","title":"Fix crash","codegenInstructions":"fix it"}`
		fMaj := `{"type":"finding","severity":"major","fileName":"site.txt","title":"False alarm","codegenInstructions":"check it"}`
		fTriv := `{"type":"finding","severity":"trivial","fileName":"site.txt","title":"Style note"}`
		rev := &fakeReviewer{
			results: []string{
				fCrit + "\n" + fMaj + "\n" + fTriv + "\n" + `{"type":"complete","status":"review_completed","findings":3}`,
			},
		}
		res, _ := executeTask(context.Background(), t, tk, agent, rev, checkScript{})
		if res.Outcome != task.ReadyForPR {
			t.Fatalf("Outcome = %s (%s), want ready_for_pr", res.Outcome, res.Reason)
		}
		want := &task.ReviewStats{
			CLIReviews: 1,
			Critical:   1,
			Major:      1,
			Nitpick:    1,
			Accepted:   1,
			Rejected:   2,
		}
		if res.ReviewStats == nil || *res.ReviewStats != *want {
			t.Fatalf("ReviewStats = %+v, want %+v", res.ReviewStats, want)
		}
	})

	t.Run("needs_person counts as escalated while fixed verdicts count as accepted after checks pass", func(t *testing.T) {
		tk := newTask()
		agent := &fakeAgent{
			t: t,
			steps: []step{
				{outcome: "done", edit: write("site.txt", "step1\n")},
				{
					outcome:  "done",
					edit:     write("site.txt", "step2\n"),
					findings: `[{"id":"F1","verdict":"fixed","note":"fixed bug"},{"id":"F2","verdict":"needs_person","note":"needs product decision"}]`,
				},
			},
		}
		fCrit := `{"type":"finding","severity":"critical","fileName":"site.txt","title":"Fixed bug","codegenInstructions":"fix"}`
		fMaj := `{"type":"finding","severity":"major","fileName":"site.txt","title":"Policy question","codegenInstructions":"ask"}`
		fMin := `{"type":"finding","severity":"minor","fileName":"site.txt","title":"Minor detail","codegenInstructions":"tweak"}`
		rev := &fakeReviewer{
			results: []string{
				fCrit + "\n" + fMaj + "\n" + fMin + "\n" + `{"type":"complete","status":"review_completed","findings":3}`,
			},
		}
		res, _ := executeWith(t, tk, agent, rev, checkScript{}, nil)
		if res.Outcome != task.ReadyForPR || !res.HasBypassedBlocking() {
			t.Fatalf("Outcome = %s (%s), bypassed=%v", res.Outcome, res.Reason, res.BypassedFindings)
		}
		if strings.Contains(agent.prompts[1], "Minor detail") {
			t.Fatalf("blocking fix turn unexpectedly included minor finding:\n%s", agent.prompts[1])
		}
		want := &task.ReviewStats{
			CLIReviews: 1,
			Critical:   1,
			Major:      1,
			Minor:      1,
			Accepted:   1,
			Rejected:   1,
			Escalated:  1,
		}
		if res.ReviewStats == nil || *res.ReviewStats != *want {
			t.Fatalf("ReviewStats = %+v, want %+v", res.ReviewStats, want)
		}
	})

	t.Run("post-fix check failure escalates fixed verdicts instead of counting accepted", func(t *testing.T) {
		tk := newTask()
		tk.Budget.MaxCheckFixes = ptr(0)
		agent := &fakeAgent{
			t: t,
			steps: []step{
				{outcome: "done", edit: write("site.txt", "step1\n")},
				{
					outcome:  "done",
					edit:     write("site.txt", "step2\n"),
					findings: `[{"id":"F1","verdict":"fixed","note":"attempted fix"}]`,
				},
			},
		}
		fMaj := `{"type":"finding","severity":"major","fileName":"site.txt","title":"Fix bug","codegenInstructions":"fix"}`
		rev := &fakeReviewer{
			results: []string{
				fMaj + "\n" + `{"type":"complete","status":"review_completed","findings":1}`,
			},
		}
		res, _ := executeWith(t, tk, agent, rev, checkScript{fail: map[string][]int{"build": {2}}}, nil)
		if res.Outcome != task.NeedsHuman {
			t.Fatalf("Outcome = %s (%s), want needs_human", res.Outcome, res.Reason)
		}
		want := &task.ReviewStats{
			CLIReviews: 1,
			Major:      1,
			Escalated:  1,
		}
		if res.ReviewStats == nil || *res.ReviewStats != *want {
			t.Fatalf("ReviewStats = %+v, want %+v", res.ReviewStats, want)
		}
	})

	t.Run("unpiggybacked minor alongside blocking finding counts rejected after checks pass", func(t *testing.T) {
		tk := newTask()
		tk.Budget.MinorThreshold = ptr(2)
		agent := &fakeAgent{
			t: t,
			steps: []step{
				{outcome: "done", edit: write("site.txt", "step1\n")},
				{outcome: "done", edit: write("site.txt", "step2\n"), findings: `[{"id":"F1","verdict":"fixed","note":"fixed bug"}]`},
			},
		}
		fMaj := `{"type":"finding","severity":"major","fileName":"site.txt","title":"Fix bug","codegenInstructions":"fix"}`
		fMin := `{"type":"finding","severity":"minor","fileName":"site.txt","title":"Optional polish","codegenInstructions":"polish"}`
		rev := &fakeReviewer{
			results: []string{
				fMaj + "\n" + fMin + "\n" + `{"type":"complete","status":"review_completed","findings":2}`,
			},
		}
		res, _ := executeTask(context.Background(), t, tk, agent, rev, checkScript{})
		if res.Outcome != task.ReadyForPR {
			t.Fatalf("Outcome = %s (%s), want ready_for_pr", res.Outcome, res.Reason)
		}
		if strings.Contains(agent.prompts[1], "Optional polish") {
			t.Fatalf("blocking fix turn unexpectedly included minor finding:\n%s", agent.prompts[1])
		}
		want := &task.ReviewStats{
			CLIReviews: 1,
			Major:      1,
			Minor:      1,
			Accepted:   1,
			Rejected:   1,
		}
		if res.ReviewStats == nil || *res.ReviewStats != *want {
			t.Fatalf("ReviewStats = %+v, want %+v", res.ReviewStats, want)
		}
	})

	t.Run("clean first pass keeps CLI review count", func(t *testing.T) {
		tk := newTask()
		agent := &fakeAgent{t: t, steps: []step{{outcome: "done", edit: write("site.txt", "ok\n")}}}
		rev := &fakeReviewer{results: []string{clean}}
		res, _ := executeTask(context.Background(), t, tk, agent, rev, checkScript{})
		want := &task.ReviewStats{CLIReviews: 1}
		if res.ReviewStats == nil || *res.ReviewStats != *want {
			t.Fatalf("ReviewStats = %+v, want %+v", res.ReviewStats, want)
		}
	})
}

func TestReviewContextResetIncludesSingleDiffManifestWithoutDuplication(t *testing.T) {
	t.Parallel()
	resetTokens := int64(25000)
	tk := newTask()
	tk.Budget.ResetContextTokens = &resetTokens
	var stagedChunkPath string
	var agent *fakeAgent
	agent = &fakeAgent{t: t, steps: []step{
		{edit: write("site.txt", "round1\n"), outcome: "done", contextTokens: 30000, convID: "conv-1"},
		{
			edit: func(t *testing.T, dir string) {
				stagedChunkPath = extractStagedReviewDiffPath(t, agent.prompts[1])
				info, err := os.Stat(stagedChunkPath)
				if err != nil || info.Mode().Perm() != 0o400 {
					t.Fatalf("staged review diff stat = %v, %v; want 0400", info, err)
				}
				write("site.txt", "round2\n")(t, dir)
			},
			outcome:  "done",
			findings: `[{"id":"F1","verdict":"fixed","note":"fixed greeting"}]`,
			convID:   "conv-2",
		},
	}}
	res, _ := executeTask(context.Background(), t, tk, agent, &fakeReviewer{results: []string{blocking}}, checkScript{})
	if res.Outcome != task.ReadyForPR || len(res.Rounds) != 2 || !res.Rounds[1].ContextReset {
		t.Fatalf("context-reset review result = %+v", res)
	}
	if agent.convs[1] != "" {
		t.Fatalf("round 2 conv = %q, want empty fresh conversation on context reset", agent.convs[1])
	}
	if got := strings.Count(agent.prompts[1], "\n<<<DIFF-MANIFEST-"); got != 1 {
		t.Fatalf("context-reset review prompt has %d DIFF-MANIFEST fences, want 1:\n%s", got, agent.prompts[1])
	}
	if !strings.Contains(agent.prompts[1], "<<<CHANGED-FILES-") || !strings.Contains(agent.prompts[1], "starts in a fresh conversation") {
		t.Fatalf("context-reset review prompt missing FixResetBrief sections:\n%s", agent.prompts[1])
	}
	if _, err := os.Stat(filepath.Dir(stagedChunkPath)); !os.IsNotExist(err) {
		t.Fatalf("staged DiffDir %q was not cleaned up after context-reset run: %v", filepath.Dir(stagedChunkPath), err)
	}
}

func TestResumedReviewFixRoundDeniedToolRecoversAndAppliesFindings(t *testing.T) {
	t.Parallel()

	t.Run("recovers stale structured_output abort and applies fresh findings", func(t *testing.T) {
		abortedStream := strings.Join([]string{
			`{"event":"init","conversation_id":"conv-pr123"}`,
			`{"event":"step_update","step_update":{"step_index":1,"state":"DONE","tool_info":{"name":"edit_file","parameters":{"Path":"site.txt"}}}}`,
			`{"event":"step_update","step_update":{"step_index":111,"state":"ERROR","tool_info":{"name":"run_command","parameters":{"CommandLine":"grep -rn foo ."}}}}`,
			`{"event":"result","result":{"conversation_id":"conv-pr123","status":"SUCCESS","response":"","denied_actions":["command"],"structured_output":{"outcome":"done","summary":"round 1","files_changed":["site.txt"],"checks_run":[]},"usage":{"input_tokens":500,"output_tokens":50,"total_tokens":550}}}`,
		}, "\n") + "\n"
		agent := &fakeAgent{t: t, steps: []step{
			{edit: write("site.txt", "attempt 0\n"), outcome: "done", summary: "round 1", convID: "conv-pr123"},
			{
				edit:   write("site.txt", "partial fix\n"),
				stream: abortedStream,
				stderr: `jetski: no output produced — a tool required the "command" permission that headless mode cannot prompt for, so it was auto-denied.`,
			},
			{
				edit:     write("site.txt", "attempt 1\n"),
				outcome:  "done",
				summary:  "fixed after denial recovery",
				convID:   "conv-pr123",
				findings: `[{"id":"F1","verdict":"fixed","note":"fixed greeting"}]`,
			},
		}}
		res, p := executeTask(context.Background(), t, newTask(), agent, &fakeReviewer{results: []string{blocking}}, checkScript{})
		if res.Outcome != task.ReadyForPR || len(res.Rounds) != 2 || len(agent.prompts) != 3 {
			t.Fatalf("result = %+v, prompts=%d; want ReadyForPR with denial recovery", res, len(agent.prompts))
		}
		if res.HasBypassedBlocking() || len(res.BypassedFindings) != 0 || len(res.FixedFindings) != 1 {
			t.Fatalf("findings = fixed:%v bypassed:%+v; want 1 fixed and 0 bypassed", res.FixedFindings, res.BypassedFindings)
		}
		if agent.convs[0] != "" || agent.convs[1] != "conv-pr123" || agent.convs[2] != "conv-pr123" {
			t.Fatalf("convs = %v, want recovery on conv-pr123", agent.convs)
		}
		if !strings.Contains(agent.prompts[2], "<<<DENIALS-") || !strings.Contains(agent.prompts[2], "run_command: grep -rn foo .") {
			t.Fatalf("denial recovery prompt missing denial detail:\n%s", agent.prompts[2])
		}
		if len(res.Rounds[1].DeniedTools) != 1 || res.Rounds[1].DeniedTools[0] != "command" {
			t.Fatalf("round 2 DeniedTools = %q, want [command]", res.Rounds[1].DeniedTools)
		}
		if patch, err := readFile(p.Out, "change.patch"); err != nil || !strings.Contains(string(patch), "+attempt 1") {
			t.Fatalf("verified patch = %q, %v", patch, err)
		}
	})

	t.Run("unrecovered stale abort fails without escalating pending findings", func(t *testing.T) {
		abortedStream := strings.Join([]string{
			`{"event":"init","conversation_id":"conv-fail"}`,
			`{"event":"step_update","step_update":{"step_index":111,"state":"ERROR","tool_info":{"name":"run_command","parameters":{"CommandLine":"grep -rn bar ."}}}}`,
			`{"event":"result","result":{"conversation_id":"conv-fail","status":"SUCCESS","response":"","denied_actions":["command"],"structured_output":{"outcome":"done","summary":"round 1","files_changed":["site.txt"],"checks_run":[]},"usage":{"input_tokens":500,"output_tokens":50,"total_tokens":550}}}`,
		}, "\n") + "\n"
		agent := &fakeAgent{t: t, steps: []step{
			{edit: write("site.txt", "attempt 0\n"), outcome: "done", summary: "round 1", convID: "conv-fail"},
			{edit: write("site.txt", "partial fix\n"), stream: abortedStream},
			{edit: write("site.txt", "partial fix 2\n"), stream: abortedStream},
		}}
		res, p := executeTask(context.Background(), t, newTask(), agent, &fakeReviewer{results: []string{blocking}}, checkScript{})
		if res.Outcome != task.Failed || !strings.Contains(res.Reason, "no structured output") || !strings.Contains(res.Reason, "agy denied command") {
			t.Fatalf("unrecovered abort result = %+v; want Failed citing no structured output and denied command", res)
		}
		if len(res.BypassedFindings) != 0 {
			t.Fatalf("unrecovered abort bypassed findings = %+v; want none", res.BypassedFindings)
		}
		if res.PatchVerified || res.Patch != "change.patch" {
			t.Fatalf("result patch = %q, verified=%v; want unverified checkpoint", res.Patch, res.PatchVerified)
		}
		if patch, err := readFile(p.Out, "change.patch"); err != nil || !strings.Contains(string(patch), "+partial fix 2") {
			t.Fatalf("preserved patch = %q, %v", patch, err)
		}
	})
}
