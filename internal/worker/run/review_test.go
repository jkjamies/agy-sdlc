package run

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

func TestReviewFindingsUntilTheBudgetRunsOut(t *testing.T) {
	t.Parallel()
	tk := newTask()
	tk.Budget.MaxReviews = 3
	var steps []step
	for i := 0; i < 3; i++ {
		steps = append(steps, step{edit: write("site.txt", fmt.Sprintf("attempt %d\n", i)), outcome: "done"})
	}
	agent := &fakeAgent{t: t, steps: steps}
	res, p := executeTask(context.Background(), t, tk, agent, &fakeReviewer{results: []string{blocking, blocking, blocking}}, checkScript{})
	if res.Outcome != task.NeedsHuman || len(res.Rounds) != 3 || res.ReviewsUsed != 3 {
		t.Fatalf("result = %+v", res)
	}
	if !strings.Contains(agent.prompts[1], "[major] site.txt — Wrong") || !strings.Contains(agent.prompts[1], "Say hello properly.") {
		t.Fatalf("review feedback = %q", agent.prompts[1])
	}
	if _, err := os.Stat(filepath.Join(p.Out, "change.patch")); err != nil {
		t.Fatal("a needs_human result should still carry the patch for a person to inspect")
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

	// 2. Three minors (>= 3) trigger a local review-fix round, and follow-up review omits --fresh.
	a2 := &fakeAgent{t: t, steps: []step{
		{edit: write("site.txt", "v1\n"), outcome: "done"},
		{edit: write("site.txt", "v2\n"), outcome: "done", findings: `[{"id":"F1","verdict":"fixed","note":"updated"},{"id":"F2","verdict":"fixed","note":"trimmed"},{"id":"F3","verdict":"fixed","note":"documented"}]`},
	}}
	rev2 := &fakeReviewer{results: []string{threeMinors, clean}}
	res2, _ := executeTask(context.Background(), t, tkDefault, a2, rev2, checkScript{})
	if res2.Outcome != task.ReadyForPR || len(res2.Rounds) != 2 || res2.ReviewsUsed != 2 {
		t.Fatalf("three minors cluster = %+v", res2)
	}
	if len(rev2.opts) != 2 || !rev2.opts[0].Deep || rev2.opts[1].Deep || !rev2.opts[0].Fresh || rev2.opts[1].Fresh {
		t.Fatalf("review Deep/Fresh flags = %+v; want [true/true false/false]", rev2.opts)
	}
	if !strings.Contains(a2.prompts[1], "F1. [minor] site.txt:1 — Nit one") || !strings.Contains(a2.prompts[1], "F3. [minor] site.txt:60 — Nit three") {
		t.Fatalf("minor cluster prompt = %q", a2.prompts[1])
	}

	// 3. Explicit minor_threshold=0 skips minor-only clusters, explicit minor_threshold=2 still triggers on 2,
	//    and blocking rounds still piggyback active minors even with minor_threshold=0.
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
	resTwo, _ := executeTask(context.Background(), t, tkTwo, aTwo, &fakeReviewer{results: []string{twoMinors, clean}}, checkScript{})
	if resTwo.Outcome != task.ReadyForPR || len(resTwo.Rounds) != 2 || resTwo.ReviewsUsed != 2 {
		t.Fatalf("explicit minor_threshold=2 on two minors = %+v", resTwo)
	}
	a4 := &fakeAgent{t: t, steps: []step{
		{edit: write("site.txt", "v1\n"), outcome: "done"},
		{edit: write("site.txt", "v2\n"), outcome: "done"},
	}}
	res4, _ := executeTask(context.Background(), t, tkZero, a4, &fakeReviewer{results: []string{majorAndMinor, clean}}, checkScript{})
	if res4.Outcome != task.ReadyForPR || !strings.Contains(a4.prompts[1], "F2. [minor] site.txt:30 — Nit two") {
		t.Fatalf("minor piggybacking with minor_threshold=0 = %+v, prompt=%q", res4, a4.prompts[1])
	}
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

	// Declined fingerprint suppresses re-raised false positive when another finding edited the tree.
	twoMajors := `{"type":"finding","severity":"major","fileName":"site.txt","startLine":1,"title":"False positive","comment":"Wrong claim."}` + "\n" +
		`{"type":"finding","severity":"major","fileName":"site.txt","startLine":50,"title":"Real bug","comment":"Fix typo."}` + "\n" +
		`{"type":"complete","status":"review_completed","findings":2}`
	reRaised := `{"type":"finding","severity":"major","fileName":"site.txt","startLine":5,"title":"False positive","comment":"Wrong claim."}` + "\n" +
		`{"type":"complete","status":"review_completed","findings":1}`
	mixed := &fakeAgent{t: t, steps: []step{
		{edit: write("site.txt", "v1\n"), outcome: "done"},
		{edit: write("site.txt", "v2\n"), outcome: "done", findings: `[{"id":"F1","verdict":"invalid","note":"deliberate contract"},{"id":"F2","verdict":"fixed","note":"fixed typo"}]`},
	}}
	resMixed, _ := executeTask(context.Background(), t, tk, mixed, &fakeReviewer{results: []string{twoMajors, reRaised}}, checkScript{})
	if resMixed.Outcome != task.ReadyForPR || resMixed.ReviewsUsed != 2 {
		t.Fatalf("declined fingerprint suppression = %+v", resMixed)
	}
}

func TestCircuitBreakerAndNeedsPersonBypassFindingsSafely(t *testing.T) {
	t.Parallel()
	tk := newTask()
	tk.Budget.MaxCheckFixes = nil
	// Same finding in 4 consecutive review iterations (>3) trips the circuit breaker on pass 4.
	var steps []step
	for i := range 4 {
		steps = append(steps, step{
			edit:     write("site.txt", fmt.Sprintf("attempt-%d\n", i+1)),
			outcome:  "done",
			findings: `[{"id":"F1","verdict":"fixed","note":"tried again"}]`,
		})
	}
	res, _ := executeTask(context.Background(), t, tk, &fakeAgent{t: t, steps: steps}, &fakeReviewer{results: []string{blocking, blocking, blocking, blocking}}, checkScript{})
	if res.Outcome != task.ReadyForPR || res.ReviewsUsed != 4 || !res.HasBypassedBlocking() {
		t.Fatalf("circuit breaker = %+v", res)
	}
	if len(res.BypassedFindings) != 1 || res.BypassedFindings[0].Reason != task.BypassRepeated || res.BypassedFindings[0].Occurrences != 4 {
		t.Fatalf("bypassed findings = %+v", res.BypassedFindings)
	}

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

func TestBypassedFindingRefreshesSeverityAndPreservesBlockingStatus(t *testing.T) {
	t.Parallel()
	tk := newTask()
	tk.Budget.MaxCheckFixes = nil

	// 1. A bypassed minor finding whose severity rises to major on a later review pass
	//    updates its stored severity and becomes blocking.
	r1 := `{"type":"finding","severity":"minor","fileName":"site.txt","startLine":1,"title":"Plan question","comment":"Check spec."}` + "\n" +
		`{"type":"finding","severity":"major","fileName":"site.txt","startLine":40,"title":"Typo","comment":"Fix greeting."}` + "\n" +
		`{"type":"complete","status":"review_completed","findings":2}`
	r2Escalated := `{"type":"finding","severity":"major","fileName":"site.txt","startLine":2,"title":"Plan question","comment":"Actually blocks."}` + "\n" +
		`{"type":"complete","status":"review_completed","findings":1}`
	agentUp := &fakeAgent{t: t, steps: []step{
		{edit: write("site.txt", "v1\n"), outcome: "done"},
		{
			edit:     write("site.txt", "v2\n"),
			outcome:  "done",
			findings: `[{"id":"F1","verdict":"fixed","note":"fixed greeting"},{"id":"F2","verdict":"needs_person","note":"conflicts with approved plan"}]`,
		},
	}}
	resUp, _ := executeTask(context.Background(), t, tk, agentUp, &fakeReviewer{results: []string{r1, r2Escalated}}, checkScript{})
	if resUp.Outcome != task.ReadyForPR || resUp.ReviewsUsed != 2 || !resUp.HasBypassedBlocking() {
		t.Fatalf("escalated bypassed finding = %+v", resUp)
	}
	if len(resUp.BypassedFindings) != 1 || resUp.BypassedFindings[0].Severity != "major" || !resUp.BypassedFindings[0].Blocking || resUp.BypassedFindings[0].Occurrences != 2 {
		t.Fatalf("BypassedFindings(escalated) = %+v", resUp.BypassedFindings)
	}

	// 2. A previously blocking bypassed finding keeps Blocking=true (and its blocking severity)
	//    even if a later review reports the same fingerprint as minor.
	r1Blocking := `{"type":"finding","severity":"major","fileName":"site.txt","startLine":1,"title":"Owner policy","comment":"Decide."}` + "\n" +
		`{"type":"finding","severity":"major","fileName":"site.txt","startLine":40,"title":"Typo","comment":"Fix greeting."}` + "\n" +
		`{"type":"complete","status":"review_completed","findings":2}`
	r2Downgraded := `{"type":"finding","severity":"minor","fileName":"site.txt","startLine":2,"title":"Owner policy","comment":"Nit now."}` + "\n" +
		`{"type":"complete","status":"review_completed","findings":1}`
	agentDown := &fakeAgent{t: t, steps: []step{
		{edit: write("site.txt", "v1\n"), outcome: "done"},
		{
			edit:     write("site.txt", "v2\n"),
			outcome:  "done",
			findings: `[{"id":"F1","verdict":"needs_person","note":"owner policy"},{"id":"F2","verdict":"fixed","note":"fixed greeting"}]`,
		},
	}}
	resDown, _ := executeTask(context.Background(), t, tk, agentDown, &fakeReviewer{results: []string{r1Blocking, r2Downgraded}}, checkScript{})
	if resDown.Outcome != task.ReadyForPR || !resDown.HasBypassedBlocking() {
		t.Fatalf("downgraded bypassed finding = %+v", resDown)
	}
	if len(resDown.BypassedFindings) != 1 || resDown.BypassedFindings[0].Severity != "major" || !resDown.BypassedFindings[0].Blocking || resDown.BypassedFindings[0].Occurrences != 2 {
		t.Fatalf("BypassedFindings(downgraded) = %+v", resDown.BypassedFindings)
	}
}

func TestContinueRestoresBypassedFindings(t *testing.T) {
	t.Parallel()
	r1 := `{"type":"finding","severity":"major","fileName":"a.txt","startLine":1,"title":"Owner decision","comment":"Requires product call."}` + "\n" +
		`{"type":"finding","severity":"major","fileName":"b.txt","startLine":1,"title":"Fix b","comment":"Fix b."}` + "\n" +
		`{"type":"complete","status":"review_completed","findings":2}`
	r2 := `{"type":"finding","severity":"major","fileName":"b.txt","startLine":1,"title":"Second issue","comment":"Fix b again."}` + "\n" +
		`{"type":"complete","status":"review_completed","findings":1}`
	reEmitted := `{"type":"finding","severity":"major","fileName":"a.txt","startLine":1,"title":"Owner decision","comment":"Requires product call."}` + "\n" +
		`{"type":"complete","status":"review_completed","findings":1}`

	cases := []struct {
		name            string
		resumedReview   string
		wantOccurrences int
	}{
		{name: "clean resumed pass retains disposition", resumedReview: clean, wantOccurrences: 1},
		{name: "re-emitted bypassed finding increments occurrences", resumedReview: reEmitted, wantOccurrences: 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ly := layout.Layout{Work: t.TempDir(), State: t.TempDir()}
			tk1 := newTask()
			tk1.Budget.MaxReviews = 2
			tk1.Budget.MaxCheckFixes = ptr(5)
			agent1 := &fakeAgent{t: t, steps: []step{
				{edit: both(write("a.txt", "v1\n"), write("b.txt", "v1\n")), outcome: "done"},
				{edit: write("b.txt", "v2\n"), outcome: "done", findings: `[{"id":"F1","verdict":"needs_person","note":"owner decision"},{"id":"F2","verdict":"fixed","note":"fixed b"}]`},
			}}
			rev1 := &fakeReviewer{results: []string{r1, r2}}
			res1, err := Execute(context.Background(), tk1, config(), ly, newDeps(t, agent1, rev1, checkScript{}))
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
			if got.Reason != task.BypassNeedsPerson || !got.Blocking || got.Note != "owner decision" || got.Occurrences != tc.wantOccurrences {
				t.Fatalf("restored bypassed finding = %+v; want needs_person blocking occ=%d", got, tc.wantOccurrences)
			}
			if rev := res2.Rounds[0].Review; rev == nil || rev.Clean || rev.Blocking != 0 || rev.Filtered != 0 {
				t.Fatalf("resumed review = %+v; want non-clean with Blocking=0 and Filtered=0", rev)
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
	t.Run("fixed invalid non-blocking and deduplicated across rounds", func(t *testing.T) {
		tk := newTask()
		agent := &fakeAgent{
			t: t,
			steps: []step{
				{outcome: "done", edit: write("site.txt", "step1\n")},
				{
					outcome:  "done",
					edit:     write("site.txt", "step2\n"),
					findings: `[{"id":"F2","verdict":"invalid","note":"handled by caller"}]`,
				},
			},
		}
		fCrit := `{"type":"finding","severity":"critical","fileName":"site.txt","title":"Fix crash","codegenInstructions":"fix it"}`
		fMaj := `{"type":"finding","severity":"major","fileName":"site.txt","title":"False alarm","codegenInstructions":"check it"}`
		fTriv := `{"type":"finding","severity":"trivial","fileName":"site.txt","title":"Style note"}`
		rev := &fakeReviewer{
			results: []string{
				fCrit + "\n" + fMaj + "\n" + fTriv + "\n" + `{"type":"complete","status":"review_completed","findings":3}`,
				fMaj + "\n" + fTriv + "\n" + `{"type":"complete","status":"review_completed","findings":2}`,
			},
		}
		res, _ := executeTask(context.Background(), t, tk, agent, rev, checkScript{})
		if res.Outcome != task.ReadyForPR {
			t.Fatalf("Outcome = %s (%s), want ready_for_pr", res.Outcome, res.Reason)
		}
		want := &task.ReviewStats{
			CLIReviews: 2,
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

	t.Run("needs_person and exhausted max_reviews count as escalated", func(t *testing.T) {
		tk := newTask()
		tk.Budget.MaxReviews = 2
		agent := &fakeAgent{
			t: t,
			steps: []step{
				{outcome: "done", edit: write("site.txt", "step1\n")},
				{
					outcome:  "done",
					edit:     write("site.txt", "step2\n"),
					findings: `[{"id":"F2","verdict":"needs_person","note":"needs product decision"}]`,
				},
			},
		}
		fCrit := `{"type":"finding","severity":"critical","fileName":"site.txt","title":"Fixed bug","codegenInstructions":"fix"}`
		fMaj := `{"type":"finding","severity":"major","fileName":"site.txt","title":"Policy question","codegenInstructions":"ask"}`
		fMin := `{"type":"finding","severity":"minor","fileName":"site.txt","title":"Minor detail","codegenInstructions":"tweak"}`
		fNew := `{"type":"finding","severity":"major","fileName":"site.txt","title":"Remaining issue","codegenInstructions":"handle"}`
		rev := &fakeReviewer{
			results: []string{
				fCrit + "\n" + fMaj + "\n" + fMin + "\n" + `{"type":"complete","status":"review_completed","findings":3}`,
				fMin + "\n" + fNew + "\n" + `{"type":"complete","status":"review_completed","findings":2}`,
			},
		}
		res, _ := executeWith(t, tk, agent, rev, checkScript{}, nil)
		if res.Outcome != task.NeedsHuman {
			t.Fatalf("Outcome = %s (%s), want needs_human", res.Outcome, res.Reason)
		}
		want := &task.ReviewStats{
			CLIReviews: 2,
			Critical:   1,
			Major:      2,
			Minor:      1,
			Accepted:   1,
			Escalated:  3,
		}
		if res.ReviewStats == nil || *res.ReviewStats != *want {
			t.Fatalf("ReviewStats = %+v, want %+v", res.ReviewStats, want)
		}
	})

	t.Run("piggybacked minor left unfixed counts rejected on clean pass", func(t *testing.T) {
		tk := newTask()
		tk.Budget.MinorThreshold = ptr(2)
		agent := &fakeAgent{
			t: t,
			steps: []step{
				{outcome: "done", edit: write("site.txt", "step1\n")},
				{outcome: "done", edit: write("site.txt", "step2\n")},
			},
		}
		fMaj := `{"type":"finding","severity":"major","fileName":"site.txt","title":"Fix bug","codegenInstructions":"fix"}`
		fMin := `{"type":"finding","severity":"minor","fileName":"site.txt","title":"Optional polish","codegenInstructions":"polish"}`
		rev := &fakeReviewer{
			results: []string{
				fMaj + "\n" + fMin + "\n" + `{"type":"complete","status":"review_completed","findings":2}`,
				fMin + "\n" + `{"type":"complete","status":"review_completed","findings":1}`,
			},
		}
		res, _ := executeTask(context.Background(), t, tk, agent, rev, checkScript{})
		if res.Outcome != task.ReadyForPR {
			t.Fatalf("Outcome = %s (%s), want ready_for_pr", res.Outcome, res.Reason)
		}
		want := &task.ReviewStats{
			CLIReviews: 2,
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
