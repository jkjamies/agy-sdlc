package validator

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/agy"
	"github.com/jkjamies/agy-sdlc/internal/platform/coderabbit"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

type fakeVerifier struct {
	results []coderabbit.VerifyResult
	errs    []error
	opts    []coderabbit.VerifyOpts
	during  func(dir string)
	calls   int
}

func (f *fakeVerifier) VerifyWith(_ context.Context, dir string, opts coderabbit.VerifyOpts) (coderabbit.VerifyResult, error) {
	i := f.calls
	f.calls++
	f.opts = append(f.opts, opts)
	if f.during != nil {
		f.during(dir)
	}
	var err error
	if i < len(f.errs) {
		err = f.errs[i]
	}
	var res coderabbit.VerifyResult
	if i < len(f.results) {
		res = f.results[i]
	}
	if opts.Stream != nil && len(res.Raw) > 0 {
		_, _ = opts.Stream.Write(res.Raw)
	}
	if opts.OnEvent != nil {
		opts.OnEvent(coderabbit.VerifyEvent{Type: "verify", Phase: "running", Message: "Running scenarios", RunID: res.RunID})
	}
	return res, err
}

func cleanReview() coderabbit.Result {
	return coderabbit.Result{Complete: &coderabbit.Complete{Status: "review_completed"}}
}

func passVerify(runID string) coderabbit.VerifyResult {
	return coderabbit.VerifyResult{
		Raw:             []byte(`{"type":"complete","command":"verify","status":"passed"}` + "\n"),
		RunID:           runID,
		ReportURL:       "https://app.coderabbit.ai/verify/runs/" + runID,
		Status:          "passed",
		Summary:         "All scenarios passed",
		ScenariosTotal:  2,
		ScenariosPassed: 2,
		HasResult:       true,
		Complete:        &coderabbit.VerifyComplete{Command: "verify", Status: "passed", Message: "Passed"},
	}
}

func bugVerify(runID, title string) coderabbit.VerifyResult {
	return coderabbit.VerifyResult{
		Raw:             []byte(`{"type":"complete","command":"verify","status":"failed"}` + "\n"),
		ExitCode:        2,
		RunID:           runID,
		Status:          "failed",
		Summary:         "Runtime bug found",
		ScenariosTotal:  1,
		ScenariosFailed: 1,
		HasResult:       true,
		Bugs:            []coderabbit.VerifyBug{{Scenario: "checkout", Severity: "high", Title: title, Description: "Null deref", Repro: "Click pay", Evidence: "500 error", Suggestion: "Guard nil"}},
		Complete:        &coderabbit.VerifyComplete{Command: "verify", Status: "failed", Message: "Failed"},
	}
}

func TestVerifyGatePassAndFixLoopAndFinalCap(t *testing.T) {
	dir, repo, baseSHA := newTestRepo(t)
	writeFile(t, dir, "site.txt", "changed\n")
	rev := &fakeReviewer{results: []coderabbit.Result{cleanReview(), cleanReview()}}
	ver := &fakeVerifier{results: []coderabbit.VerifyResult{
		bugVerify("run-1", "Total crashes"),
		bugVerify("run-2", "Still crashes"),
	}}
	v := newValidatorFor(t, dir, repo, baseSHA, rev)
	v.Config.CodeRabbitVerify = true
	v.Verifier = ver
	logsDir := t.TempDir()
	v.OpenLog = func(name string) (*os.File, error) {
		return os.OpenFile(filepath.Join(logsDir, name), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	}
	var events []coderabbit.VerifyEvent
	v.OnVerifyEvent = func(ev coderabbit.VerifyEvent) { events = append(events, ev) }

	r1 := task.Round{N: 1}
	out1 := v.VerifyRound(context.Background(), &r1, RoundInput{Report: agy.Report{Outcome: "done"}})
	if out1.Kind != KindRetry || !strings.Contains(out1.Feedback, "VERIFY-FINDINGS") || len(out1.FixItems) != 1 {
		t.Fatalf("round 1 = %+v, want KindRetry with VERIFY-FINDINGS", out1)
	}
	if ver.calls != 1 || v.VerifiesUsed() != 1 || len(events) != 1 {
		t.Fatalf("ver.calls=%d VerifiesUsed=%d events=%d", ver.calls, v.VerifiesUsed(), len(events))
	}

	// Agent edits the file to fix the Verify bug -> flows through checks, incremental review, and Verify #2.
	writeFile(t, dir, "site.txt", "fixed\n")
	r2 := task.Round{N: 2}
	out2 := v.VerifyRound(context.Background(), &r2, RoundInput{Report: agy.Report{Outcome: "done", Findings: []agy.ThreadReport{{ID: "V1", Verdict: "fixed", Note: "guarded"}}}})
	if out2.Kind != KindPass || out2.TaskOutcome != task.ReadyForPR {
		t.Fatalf("round 2 = %+v, want KindPass ReadyForPR (held PR draft)", out2)
	}
	if ver.calls != 2 || v.VerifiesUsed() != 2 || v.VerifySummary() == nil || !v.VerifySummary().HasUnresolvedBugs() {
		t.Fatalf("final verify state: calls=%d used=%d summary=%+v", ver.calls, v.VerifiesUsed(), v.VerifySummary())
	}
}

func TestVerifyScalesFixRoundsWithMaxVerifies(t *testing.T) {
	t.Run("max_verifies 1 runs zero fix rounds", func(t *testing.T) {
		dir, repo, baseSHA := newTestRepo(t)
		writeFile(t, dir, "site.txt", "v1\n")
		one := 1
		rev := &fakeReviewer{results: []coderabbit.Result{cleanReview()}}
		ver := &fakeVerifier{results: []coderabbit.VerifyResult{bugVerify("run-1", "Single-pass bug")}}
		v := newValidatorFor(t, dir, repo, baseSHA, rev)
		v.Config.CodeRabbitVerify = true
		v.Task.Budget.MaxVerifies = &one
		v.Verifier = ver

		r1 := task.Round{N: 1}
		out := v.VerifyRound(context.Background(), &r1, RoundInput{Report: agy.Report{Outcome: "done"}})
		if out.Kind != KindPass || out.TaskOutcome != task.ReadyForPR {
			t.Fatalf("max_verifies=1 round 1 = %+v, want KindPass ReadyForPR", out)
		}
		if ver.calls != 1 || v.VerifiesUsed() != 1 || v.VerifySummary() == nil || !v.VerifySummary().HasUnresolvedBugs() {
			t.Fatalf("max_verifies=1 verify state: calls=%d used=%d summary=%+v", ver.calls, v.VerifiesUsed(), v.VerifySummary())
		}
	})

	t.Run("max_verifies 3 runs two fix rounds and third final verify", func(t *testing.T) {
		dir, repo, baseSHA := newTestRepo(t)
		writeFile(t, dir, "site.txt", "v1\n")
		three := 3
		rev := &fakeReviewer{results: []coderabbit.Result{cleanReview(), cleanReview(), cleanReview()}}
		ver := &fakeVerifier{results: []coderabbit.VerifyResult{
			bugVerify("run-1", "Bug round 1"),
			bugVerify("run-2", "Bug round 2"),
			bugVerify("run-3", "Bug round 3"),
		}}
		v := newValidatorFor(t, dir, repo, baseSHA, rev)
		v.Config.CodeRabbitVerify = true
		v.Task.Budget.MaxVerifies = &three
		v.Verifier = ver

		r1 := task.Round{N: 1}
		out1 := v.VerifyRound(context.Background(), &r1, RoundInput{Report: agy.Report{Outcome: "done"}})
		if out1.Kind != KindRetry || !strings.Contains(out1.Feedback, "VERIFY-FINDINGS") || ver.calls != 1 || v.VerifiesUsed() != 1 {
			t.Fatalf("round 1 = %+v, calls=%d used=%d; want KindRetry after verify #1", out1, ver.calls, v.VerifiesUsed())
		}

		writeFile(t, dir, "site.txt", "v2\n")
		r2 := task.Round{N: 2}
		out2 := v.VerifyRound(context.Background(), &r2, RoundInput{Report: agy.Report{
			Outcome:  "done",
			Findings: []agy.ThreadReport{{ID: "V1", Verdict: "fixed", Note: "first fix"}},
		}})
		if out2.Kind != KindRetry || !strings.Contains(out2.Feedback, "VERIFY-FINDINGS") || ver.calls != 2 || v.VerifiesUsed() != 2 {
			t.Fatalf("round 2 = %+v, calls=%d used=%d; want KindRetry after verify #2", out2, ver.calls, v.VerifiesUsed())
		}

		writeFile(t, dir, "site.txt", "v3\n")
		r3 := task.Round{N: 3}
		out3 := v.VerifyRound(context.Background(), &r3, RoundInput{Report: agy.Report{
			Outcome:  "done",
			Findings: []agy.ThreadReport{{ID: "V1", Verdict: "fixed", Note: "second fix"}},
		}})
		if out3.Kind != KindPass || out3.TaskOutcome != task.ReadyForPR {
			t.Fatalf("round 3 = %+v, want KindPass ReadyForPR after verify #3", out3)
		}
		if ver.calls != 3 || v.VerifiesUsed() != 3 || v.VerifySummary() == nil || v.VerifySummary().RunID != "run-3" || !v.VerifySummary().HasUnresolvedBugs() {
			t.Fatalf("final verify #3 state: calls=%d used=%d summary=%+v", ver.calls, v.VerifiesUsed(), v.VerifySummary())
		}
	})
}

func TestVerifyZeroEditDeclinedSkipsSecondRun(t *testing.T) {
	dir, repo, baseSHA := newTestRepo(t)
	writeFile(t, dir, "site.txt", "changed\n")
	rev := &fakeReviewer{results: []coderabbit.Result{cleanReview()}}
	ver := &fakeVerifier{results: []coderabbit.VerifyResult{bugVerify("run-1", "False positive")}}
	v := newValidatorFor(t, dir, repo, baseSHA, rev)
	v.Config.CodeRabbitVerify = true
	v.Verifier = ver

	r1 := task.Round{N: 1}
	out1 := v.VerifyRound(context.Background(), &r1, RoundInput{Report: agy.Report{Outcome: "done"}})
	if out1.Kind != KindRetry {
		t.Fatalf("round 1 = %+v", out1)
	}

	// Zero edits and V1 declined as invalid -> settles cleanly without spending Verify #2.
	r2 := task.Round{N: 2}
	out2 := v.VerifyRound(context.Background(), &r2, RoundInput{Report: agy.Report{
		Outcome:  "done",
		Findings: []agy.ThreadReport{{ID: "V1", Verdict: task.VerdictInvalid, Note: "sandbox artifact"}},
	}})
	if out2.Kind != KindPass || out2.TaskOutcome != task.ReadyForPR {
		t.Fatalf("round 2 = %+v, want KindPass", out2)
	}
	if ver.calls != 1 || v.VerifySummary() == nil || v.VerifySummary().Status != task.VerifyStatusPassed || len(v.VerifySummary().DeclinedBugs) != 1 {
		t.Fatalf("after decline: calls=%d summary=%+v", ver.calls, v.VerifySummary())
	}
}

func TestVerifySoftDegradesBlockersErrorsAndBudget(t *testing.T) {
	cases := map[string]struct {
		res        coderabbit.VerifyResult
		err        error
		wantStatus string
	}{
		"blocker": {
			res: coderabbit.VerifyResult{
				Status:           "blocked",
				Summary:          "No DB seed",
				ScenariosTotal:   1,
				ScenariosBlocked: 1,
				Blockers:         []coderabbit.VerifyBlocker{{Scenario: "auth", Reason: "missing creds"}},
				HasResult:        true,
				Complete:         &coderabbit.VerifyComplete{Command: "verify", Status: "blocked"},
			},
			wantStatus: task.VerifyStatusBlocked,
		},
		"unconfigured": {
			res: coderabbit.VerifyResult{
				ExitCode: 1,
				Summary:  "Verify environment is not configured",
				Complete: &coderabbit.VerifyComplete{Command: "verify", Status: "incomplete", Message: "not configured"},
			},
			wantStatus: task.VerifyStatusUnconfigured,
		},
		"out_of_credits": {
			res: coderabbit.VerifyResult{
				ExitCode: 1,
				Complete: &coderabbit.VerifyComplete{Command: "verify", Status: "error", Message: "Insufficient Verify credits"},
			},
			wantStatus: task.VerifyStatusOutOfCredits,
		},
		"rate_limited": {
			res: coderabbit.VerifyResult{
				ExitCode: 1,
				Errors:   []string{`{"type":"error","errorType":"rate_limit","recoverable":true,"waitTime":"10 seconds"}`},
			},
			wantStatus: task.VerifyStatusRateLimited,
		},
		"skipped": {
			res: coderabbit.VerifyResult{
				Complete: &coderabbit.VerifyComplete{Command: "verify", Status: "skipped", Message: "No selected changes"},
			},
			wantStatus: task.VerifyStatusSkipped,
		},
		"start_error": {
			err:        errors.New("exec failed"),
			wantStatus: task.VerifyStatusIncomplete,
		},
		"child_timeout": {
			err:        fmt.Errorf("coderabbit verify: %w", context.DeadlineExceeded),
			wantStatus: task.VerifyStatusTimeout,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			dir, repo, baseSHA := newTestRepo(t)
			writeFile(t, dir, "site.txt", "changed\n")
			rev := &fakeReviewer{results: []coderabbit.Result{cleanReview()}}
			ver := &fakeVerifier{results: []coderabbit.VerifyResult{tc.res}, errs: []error{tc.err}}
			v := newValidatorFor(t, dir, repo, baseSHA, rev)
			v.Config.CodeRabbitVerify = true
			v.Verifier = ver
			r := task.Round{N: 1}
			out := v.VerifyRound(context.Background(), &r, RoundInput{Report: agy.Report{Outcome: "done"}})
			if out.Kind != KindPass || out.TaskOutcome != task.ReadyForPR {
				t.Fatalf("outcome = %+v, want soft-degraded KindPass ReadyForPR", out)
			}
			if v.VerifySummary() == nil || v.VerifySummary().Status != tc.wantStatus {
				t.Fatalf("VerifySummary = %+v, want status %q", v.VerifySummary(), tc.wantStatus)
			}
		})
	}
}

func TestVerifyEligibilityCheckpointAndPostFixReviewSoftDegrade(t *testing.T) {
	// 1. KindResolve skips CLI Verify.
	dir, repo, baseSHA := newTestRepo(t)
	writeFile(t, dir, "site.txt", "changed\n")
	ver := &fakeVerifier{results: []coderabbit.VerifyResult{passVerify("run-x")}}
	v := newValidatorFor(t, dir, repo, baseSHA, &fakeReviewer{results: []coderabbit.Result{cleanReview()}})
	v.Task.Kind = task.KindResolve
	v.Config.CodeRabbitVerify = true
	v.Verifier = ver
	r := task.Round{N: 1}
	out := v.VerifyRound(context.Background(), &r, RoundInput{Report: agy.Report{Outcome: "done"}})
	if out.Kind != KindPass || ver.calls != 0 {
		t.Fatalf("KindResolve ran Verify: calls=%d out=%+v", ver.calls, out)
	}

	// 2. max_verifies: 0 skips local CLI Verify.
	zero := 0
	vZero := newValidatorFor(t, dir, repo, baseSHA, &fakeReviewer{results: []coderabbit.Result{cleanReview()}})
	vZero.Config.CodeRabbitVerify = true
	vZero.Task.Budget.MaxVerifies = &zero
	vZero.Verifier = ver
	rZero := task.Round{N: 1}
	if out := vZero.VerifyRound(context.Background(), &rZero, RoundInput{Report: agy.Report{Outcome: "done"}}); out.Kind != KindPass || ver.calls != 0 {
		t.Fatalf("max_verifies=0 ran Verify: calls=%d out=%+v", ver.calls, out)
	}

	// 3. CodeRabbitOff=true still runs Verify when CodeRabbitVerify=true.
	vOff := newValidatorFor(t, dir, repo, baseSHA, nil)
	vOff.Config.CodeRabbitOff = true
	vOff.Config.CodeRabbitVerify = true
	vOff.Verifier = ver
	rOff := task.Round{N: 1}
	outOff := vOff.VerifyRound(context.Background(), &rOff, RoundInput{Report: agy.Report{Outcome: "done"}})
	if outOff.Kind != KindPass || outOff.TaskOutcome != task.Unreviewed || ver.calls != 1 || vOff.VerifySummary().Status != task.VerifyStatusPassed {
		t.Fatalf("CodeRabbitOff+Verify: out=%+v calls=%d summary=%+v", outOff, ver.calls, vOff.VerifySummary())
	}

	// 4. Checkpoint restore skips Verify on identical passed patch; clamps used on prior bugs.
	verSkip := &fakeVerifier{results: []coderabbit.VerifyResult{passVerify("run-should-not-run")}}
	vRes := newValidatorFor(t, dir, repo, baseSHA, nil)
	vRes.Config.CodeRabbitOff = true
	vRes.Config.CodeRabbitVerify = true
	vRes.Verifier = verSkip
	vRes.RestoreVerifyCheckpoint(1, vOff.VerifyPatchDigest(), vOff.VerifySummary())
	rRes := task.Round{N: 1}
	if out := vRes.VerifyRound(context.Background(), &rRes, RoundInput{Report: agy.Report{Outcome: "done"}}); out.Kind != KindPass || verSkip.calls != 0 {
		t.Fatalf("Restored passed patch re-ran Verify: calls=%d out=%+v", verSkip.calls, out)
	}
	vClamp := newValidatorFor(t, dir, repo, baseSHA, nil)
	vClamp.RestoreVerifyCheckpoint(2, "abc", &task.VerifySummary{Status: task.VerifyStatusBugs})
	if vClamp.VerifiesUsed() != 1 {
		t.Fatalf("RestoreVerifyCheckpoint(bugs) VerifiesUsed = %d, want 1", vClamp.VerifiesUsed())
	}

	// 5. Post-verify-fix review budget exhaustion soft-degrades to unreviewed so Verify #2 runs,
	//    and NoPR with unresolved final bugs returns NeedsHuman with patch.
	dir2, repo2, base2 := newTestRepo(t)
	writeFile(t, dir2, "site.txt", "v1\n")
	revExhaust := &fakeReviewer{results: []coderabbit.Result{cleanReview()}}
	verExhaust := &fakeVerifier{results: []coderabbit.VerifyResult{
		bugVerify("run-a", "Bug 1"),
		bugVerify("run-b", "Bug 2"),
	}}
	vEx := newValidatorFor(t, dir2, repo2, base2, revExhaust)
	vEx.Config.CodeRabbitVerify = true
	vEx.Task.Budget.MaxReviews = 1
	vEx.Task.NoPR = true
	vEx.Verifier = verExhaust
	rEx1 := task.Round{N: 1}
	if out := vEx.VerifyRound(context.Background(), &rEx1, RoundInput{Report: agy.Report{Outcome: "done"}}); out.Kind != KindRetry {
		t.Fatalf("round 1 = %+v", out)
	}
	writeFile(t, dir2, "site.txt", "v2\n")
	rEx2 := task.Round{N: 2}
	outEx2 := vEx.VerifyRound(context.Background(), &rEx2, RoundInput{Report: agy.Report{Outcome: "done"}})
	if outEx2.Kind != KindNeedsHuman || outEx2.TaskOutcome != task.NeedsHuman || !outEx2.WithPatch || verExhaust.calls != 2 {
		t.Fatalf("NoPR exhausted review + unresolved Verify #2 = %+v, calls=%d", outEx2, verExhaust.calls)
	}

	// 6. Working tree tampered during Verify fails closed as NeedsHuman.
	dir3, repo3, base3 := newTestRepo(t)
	writeFile(t, dir3, "site.txt", "before\n")
	verTamper := &fakeVerifier{
		results: []coderabbit.VerifyResult{passVerify("run-t")},
		during:  func(d string) { writeFile(t, d, "site.txt", "tampered\n") },
	}
	vTamper := newValidatorFor(t, dir3, repo3, base3, nil)
	vTamper.Config.CodeRabbitOff = true
	vTamper.Config.CodeRabbitVerify = true
	vTamper.Verifier = verTamper
	rT := task.Round{N: 1}
	if out := vTamper.VerifyRound(context.Background(), &rT, RoundInput{Report: agy.Report{Outcome: "done"}}); out.Kind != KindNeedsHuman || !strings.Contains(out.Reason, "working tree changed") {
		t.Fatalf("tampered tree during Verify = %+v", out)
	}

	// 7. Time budget already exhausted soft-degrades to timeout without running CLI.
	vTime := newValidatorFor(t, dir3, repo3, base3, nil)
	vTime.Config.CodeRabbitOff = true
	vTime.Config.CodeRabbitVerify = true
	vTime.StartedAt = vTime.StartedAt.Add(-5 * time.Hour)
	verUnused := &fakeVerifier{}
	vTime.Verifier = verUnused
	rTime := task.Round{N: 1}
	if out := vTime.VerifyRound(context.Background(), &rTime, RoundInput{Report: agy.Report{Outcome: "done"}}); out.Kind != KindPass || verUnused.calls != 0 || vTime.VerifySummary().Status != task.VerifyStatusTimeout {
		t.Fatalf("exhausted time budget = %+v, calls=%d, summary=%+v", out, verUnused.calls, vTime.VerifySummary())
	}
}

func TestVerifyBudgetExhaustedClearsStaleSummaryOnPatchDivergence(t *testing.T) {
	t.Run("stale passed summary", func(t *testing.T) {
		dir, repo, baseSHA := newTestRepo(t)
		writeFile(t, dir, "site.txt", "v1\n")
		one := 1
		ver := &fakeVerifier{results: []coderabbit.VerifyResult{passVerify("run-1")}}
		v1 := newValidatorFor(t, dir, repo, baseSHA, nil)
		v1.Config.CodeRabbitOff = true
		v1.Config.CodeRabbitVerify = true
		v1.Task.Budget.MaxVerifies = &one
		v1.Verifier = ver
		r1 := task.Round{N: 1}
		if out := v1.VerifyRound(context.Background(), &r1, RoundInput{Report: agy.Report{Outcome: "done"}}); out.Kind != KindPass || v1.VerifySummary() == nil || v1.VerifySummary().Status != task.VerifyStatusPassed {
			t.Fatalf("initial verify = %+v, summary=%+v", out, v1.VerifySummary())
		}

		// Resume with the exhausted budget and a modified patch: stale passed summary must be cleared.
		writeFile(t, dir, "site.txt", "v2\n")
		verUnused := &fakeVerifier{results: []coderabbit.VerifyResult{passVerify("run-should-not-run")}}
		v2 := newValidatorFor(t, dir, repo, baseSHA, nil)
		v2.Config.CodeRabbitOff = true
		v2.Config.CodeRabbitVerify = true
		v2.Task.Budget.MaxVerifies = &one
		v2.Verifier = verUnused
		v2.RestoreVerifyCheckpoint(v1.VerifiesUsed(), v1.VerifyPatchDigest(), v1.VerifySummary())
		r2 := task.Round{N: 1}
		out := v2.VerifyRound(context.Background(), &r2, RoundInput{Report: agy.Report{Outcome: "done"}})
		if out.Kind != KindPass || verUnused.calls != 0 {
			t.Fatalf("diverged patch outcome = %+v, calls=%d; want KindPass with 0 calls", out, verUnused.calls)
		}
		if v2.VerifySummary() != nil || v2.VerifyPatchDigest() != "" {
			t.Fatalf("stale passed verify state not cleared: summary=%+v digest=%q", v2.VerifySummary(), v2.VerifyPatchDigest())
		}
	})

	t.Run("stale bugs summary", func(t *testing.T) {
		dir, repo, baseSHA := newTestRepo(t)
		writeFile(t, dir, "site.txt", "v1\n")
		one := 1
		ver := &fakeVerifier{results: []coderabbit.VerifyResult{bugVerify("run-1", "Old bug")}}
		v := newValidatorFor(t, dir, repo, baseSHA, nil)
		v.Config.CodeRabbitOff = true
		v.Config.CodeRabbitVerify = true
		v.Task.Budget.MaxVerifies = &one
		v.Verifier = ver
		r1 := task.Round{N: 1}
		if out := v.VerifyRound(context.Background(), &r1, RoundInput{Report: agy.Report{Outcome: "done"}}); out.Kind != KindPass || v.VerifySummary() == nil || v.VerifySummary().Status != task.VerifyStatusBugs {
			t.Fatalf("initial bug verify = %+v, summary=%+v", out, v.VerifySummary())
		}

		// Patch changes after verify budget is exhausted: stale bugs summary must be cleared.
		writeFile(t, dir, "site.txt", "v2\n")
		r2 := task.Round{N: 2}
		out := v.VerifyRound(context.Background(), &r2, RoundInput{Report: agy.Report{Outcome: "done"}})
		if out.Kind != KindPass || ver.calls != 1 {
			t.Fatalf("diverged patch outcome = %+v, calls=%d; want KindPass with 1 total call", out, ver.calls)
		}
		if v.VerifySummary() != nil || v.VerifyPatchDigest() != "" {
			t.Fatalf("stale bugs verify state not cleared: summary=%+v digest=%q", v.VerifySummary(), v.VerifyPatchDigest())
		}
	})
}
