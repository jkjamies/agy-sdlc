package validator

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/agy"
	"github.com/jkjamies/agy-sdlc/internal/platform/coderabbit"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
)

type fakeUIVerifier struct {
	calls []UIVerifyRequest
	resps []UIVerifyResponse
	errs  []error
}

func (f *fakeUIVerifier) VerifyUI(_ context.Context, req UIVerifyRequest) (UIVerifyResponse, error) {
	idx := len(f.calls)
	f.calls = append(f.calls, req)
	var resp UIVerifyResponse
	if idx < len(f.resps) {
		resp = f.resps[idx]
	}
	var err error
	if idx < len(f.errs) {
		err = f.errs[idx]
	}
	return resp, err
}

func setupUIVerifyValidator(t *testing.T, uv *repoconfig.UIVerifyConfig, ui UIVerifier, resolve bool) (*Validator, string) {
	t.Helper()
	checkout, repo, baseSHA := newTestRepo(t)
	// Make a clean edit so VerifyRound reaches checks -> UI verify -> review.
	if err := os.WriteFile(filepath.Join(checkout, "app.txt"), []byte("updated\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := repoconfig.Config{
		Name:          "demo",
		CloneURL:      "https://github.com/acme/demo.git",
		BaseBranch:    "main",
		CodeRabbitOff: true,
		UIVerify:      uv,
	}.WithDefaults()
	base := &Baseline{Checkout: checkout, Repo: repo, Config: cfg, BaseSHA: baseSHA}
	if err := base.Capture(t.Context()); err != nil {
		t.Fatal(err)
	}
	tk := task.Task{
		ID:      "APP-1",
		Kind:    task.KindNew,
		Repo:    "demo",
		BaseRef: "main",
		Ticket:  task.Ticket{Source: task.SourceManual, Key: "APP-1", Title: "Fix button"},
		VerificationPlan: &uiverify.Plan{
			Summary: "Verify button click",
			Scenarios: []uiverify.Scenario{{
				ID:       "V1",
				Title:    "Click save",
				Kind:     uiverify.ScenarioHappyPath,
				Steps:    []string{"Tap Save"},
				Expected: []string{"Saved toast visible"},
			}},
		},
	}
	if resolve {
		tk.Kind = task.KindResolve
		tk.PR = &task.PullRequest{
			Number:  7,
			HeadRef: "agy/app-1",
			HeadSHA: baseSHA,
			Threads: []task.Thread{{ID: "T1", Asks: []task.Ask{{Author: "alice", Body: "Make button blue"}}}},
			Comments: []task.PRComment{{
				ID:     "P1",
				Author: "bob",
				Body:   "Also check dark mode",
			}},
		}
	}
	v := &Validator{
		Task:       tk,
		Config:     cfg,
		Repo:       repo,
		Checkout:   checkout,
		BaseSHA:    baseSHA,
		StartedAt:  time.Now(),
		Baseline:   base,
		UIVerifier: ui,
		Reviewer:   &fakeReviewer{results: []coderabbit.Result{{Complete: &coderabbit.Complete{}}}},
		Fence:      func(label string) string { return label + "-TEST" },
	}
	return v, checkout
}

func TestUIVerifyGateRetryThenHoldAndResolveDeltas(t *testing.T) {
	failResp := UIVerifyResponse{
		Result: uiverify.Result{
			Provider: uiverify.ProviderMaestro,
			Platform: uiverify.PlatformIOS,
			Phase:    uiverify.PhaseVerify,
			Status:   uiverify.StatusFailed,
			Summary:  "Save toast never appeared",
			Criteria: []uiverify.CriterionVerdict{{ID: "V1", Status: uiverify.StatusFailed, Observed: "Spinner stuck"}},
		},
		Usage:   task.Usage{Input: 300, Output: 100},
		Elapsed: 4 * time.Second,
	}
	ui := &fakeUIVerifier{resps: []UIVerifyResponse{failResp, failResp}}
	uv := &repoconfig.UIVerifyConfig{
		Provider: uiverify.ProviderMaestro,
		Platform: uiverify.PlatformIOS,
		AppID:    "com.example.app",
		Mode:     uiverify.ModeGate,
	}
	v, _ := setupUIVerifyValidator(t, uv, ui, true)
	v.Task.ReproFlow = "appId: com.example.app\n---\n- launchApp\n- assertVisible: Saved\n"
	v.StageVerifyFeedback = func(uiverify.Result) []string { return []string{"/tmp/agy-verify-x/after.png"} }
	v.ReadVerifyDiagnostics = func() string { return "Browser diagnostics:\n- console: boom" }

	// Attempt 1: fails -> KindRetry with 1 fix round allowed by default, staged screenshot, diagnostics & deltas passed.
	r1 := &task.Round{N: 1}
	out1 := v.VerifyRound(t.Context(), r1, RoundInput{Report: agy.Report{Outcome: "done"}})
	if out1.Kind != KindRetry || !strings.Contains(out1.Feedback, "UI-VERIFY-FAILURES-TEST") || !strings.Contains(out1.Feedback, "/tmp/agy-verify-x/after.png") || !strings.Contains(out1.Feedback, "console: boom") {
		t.Fatalf("attempt 1 out = %+v", out1)
	}
	if len(out1.FixItems) != 1 || out1.FixItems[0].Where != "V1" {
		t.Fatalf("fix items = %+v", out1.FixItems)
	}
	if len(ui.calls) != 1 || len(ui.calls[0].ReviewDeltas) != 2 || ui.calls[0].ReproFlow != v.Task.ReproFlow {
		t.Fatalf("expected 2 review deltas and forwarded ReproFlow, got %+v", ui.calls)
	}

	// Attempt 2: fails again -> exhausted default max_verify_fixes=1 -> NeedsHuman with patch.
	r2 := &task.Round{N: 2}
	out2 := v.VerifyRound(t.Context(), r2, RoundInput{Report: agy.Report{Outcome: "done"}})
	if out2.Kind != KindNeedsHuman || out2.TaskOutcome != task.NeedsHuman || !out2.WithPatch {
		t.Fatalf("attempt 2 out = %+v, want NeedsHuman with patch", out2)
	}
	if v.VerifySeconds() < 7 || v.VerifyUsage().Input != 600 || v.LastUIVerification() == nil {
		t.Fatalf("telemetry seconds=%v usage=%+v last=%+v", v.VerifySeconds(), v.VerifyUsage(), v.LastUIVerification())
	}
}

func TestUIVerifyGateUIPathsSkipOnResolve(t *testing.T) {
	uv := &repoconfig.UIVerifyConfig{
		Provider: uiverify.ProviderPlaywright,
		Platform: uiverify.PlatformWeb,
		URL:      "http://127.0.0.1:3000",
		UIPaths:  []string{"web/", "**/*.tsx"},
	}
	ui := &fakeUIVerifier{}
	v, _ := setupUIVerifyValidator(t, uv, ui, false)
	v.Task.Kind = task.KindResolve

	// Backend-only fix round skips UI verification.
	if out := v.runUIVerifyGate(t.Context(), &task.Round{N: 1}, nil, []string{"internal/api/server.go"}); out != nil {
		t.Fatalf("expected nil outcome for skipped non-UI resolve round, got %+v", out)
	}
	if len(ui.calls) != 0 {
		t.Fatalf("expected 0 VerifyUI calls for non-UI resolve diff, got %d", len(ui.calls))
	}

	// UI fix round still runs UI verification.
	patch, _, err := v.Repo.Patch(t.Context(), v.BaseSHA)
	if err != nil {
		t.Fatalf("Patch = %v", err)
	}
	ui.resps = []UIVerifyResponse{{Result: uiverify.Result{Status: uiverify.StatusPassed}}}
	if out := v.runUIVerifyGate(t.Context(), &task.Round{N: 2}, patch, []string{"internal/api/server.go", "web/index.tsx"}); out != nil {
		t.Fatalf("expected nil outcome for passing UI resolve round, got %+v", out)
	}
	if len(ui.calls) != 1 {
		t.Fatalf("expected 1 VerifyUI call for UI resolve diff, got %d", len(ui.calls))
	}
}

func TestUIVerifyGateDeviationAdvisoryAndUnverifiable(t *testing.T) {
	devResp := UIVerifyResponse{
		Result: uiverify.Result{
			Provider: uiverify.ProviderMaestro,
			Platform: uiverify.PlatformIOS,
			Phase:    uiverify.PhaseVerify,
			Status:   uiverify.StatusPassedWithDeviation,
			Summary:  "Used banner instead of toast",
			Criteria: []uiverify.CriterionVerdict{{ID: "V1", Status: uiverify.StatusPassedWithDeviation, Observed: "Banner shown", Deviation: "Design uses banner"}},
		},
		Elapsed: time.Second,
	}

	// Default strict_deviations=false -> proceeds cleanly.
	v1, _ := setupUIVerifyValidator(t, &repoconfig.UIVerifyConfig{
		Provider: uiverify.ProviderMaestro, Platform: uiverify.PlatformIOS, AppID: "com.example.app",
	}, &fakeUIVerifier{resps: []UIVerifyResponse{devResp}}, false)
	out1 := v1.VerifyRound(t.Context(), &task.Round{N: 1}, RoundInput{Report: agy.Report{Outcome: "done"}})
	if out1.Kind != KindPass {
		t.Fatalf("non-strict deviation = %+v, want KindPass", out1)
	}

	// StrictDeviations=true -> holds as NeedsHuman.
	v2, _ := setupUIVerifyValidator(t, &repoconfig.UIVerifyConfig{
		Provider: uiverify.ProviderMaestro, Platform: uiverify.PlatformIOS, AppID: "com.example.app", StrictDeviations: true,
	}, &fakeUIVerifier{resps: []UIVerifyResponse{devResp}}, false)
	out2 := v2.VerifyRound(t.Context(), &task.Round{N: 1}, RoundInput{Report: agy.Report{Outcome: "done"}})
	if out2.Kind != KindNeedsHuman {
		t.Fatalf("strict deviation = %+v, want KindNeedsHuman", out2)
	}

	// Verifier error in gate mode passes through with unverifiable result (held draft PR);
	// NoPR branch-only schedules halt as NeedsHuman; advisory mode proceeds.
	vErrGate, _ := setupUIVerifyValidator(t, &repoconfig.UIVerifyConfig{
		Provider: uiverify.ProviderMaestro, Platform: uiverify.PlatformIOS, AppID: "com.example.app", Mode: uiverify.ModeGate,
	}, &fakeUIVerifier{errs: []error{errors.New("simulator crashed")}}, false)
	if out := vErrGate.VerifyRound(t.Context(), &task.Round{N: 1}, RoundInput{Report: agy.Report{Outcome: "done"}}); out.Kind != KindPass || vErrGate.LastUIVerification() == nil || vErrGate.LastUIVerification().Status != uiverify.StatusUnverifiable {
		t.Fatalf("gate error = %+v last=%+v, want KindPass with StatusUnverifiable for held draft PR", out, vErrGate.LastUIVerification())
	}
	vErrNoPR, _ := setupUIVerifyValidator(t, &repoconfig.UIVerifyConfig{
		Provider: uiverify.ProviderMaestro, Platform: uiverify.PlatformIOS, AppID: "com.example.app", Mode: uiverify.ModeGate,
	}, &fakeUIVerifier{errs: []error{errors.New("simulator crashed")}}, false)
	vErrNoPR.Task.NoPR = true
	if out := vErrNoPR.VerifyRound(t.Context(), &task.Round{N: 1}, RoundInput{Report: agy.Report{Outcome: "done"}}); out.Kind != KindNeedsHuman {
		t.Fatalf("gate error (NoPR) = %+v, want KindNeedsHuman", out)
	}

	vErrAdv, _ := setupUIVerifyValidator(t, &repoconfig.UIVerifyConfig{
		Provider: uiverify.ProviderMaestro, Platform: uiverify.PlatformIOS, AppID: "com.example.app", Mode: uiverify.ModeAdvisory,
	}, &fakeUIVerifier{errs: []error{errors.New("simulator crashed")}}, false)
	if out := vErrAdv.VerifyRound(t.Context(), &task.Round{N: 1}, RoundInput{Report: agy.Report{Outcome: "done"}}); out.Kind != KindPass {
		t.Fatalf("advisory error = %+v, want KindPass", out)
	}
}

func TestUIVerifyGateResolveDeltasCancelAndUnverifiable(t *testing.T) {
	// KindResolve passes sanitized PR thread & comment deltas and holds PR via unverifiable result.
	ui := &fakeUIVerifier{
		resps: []UIVerifyResponse{{
			Result: uiverify.Result{
				Provider: uiverify.ProviderMaestro,
				Platform: uiverify.PlatformIOS,
				Phase:    uiverify.PhaseVerify,
				Status:   uiverify.StatusUnverifiable,
				Summary:  "Missing backend stub",
			},
			Elapsed: time.Second,
		}},
	}
	v, _ := setupUIVerifyValidator(t, &repoconfig.UIVerifyConfig{
		Provider: uiverify.ProviderMaestro, Platform: uiverify.PlatformIOS, AppID: "com.example.app", Mode: uiverify.ModeGate,
	}, ui, false)
	v.Task.Kind = task.KindResolve
	v.Task.PR = &task.PullRequest{
		Number:   5,
		HeadRef:  "agy/demo",
		HeadSHA:  "1111111111111111111111111111111111111111",
		Round:    1,
		Threads:  []task.Thread{{ID: "T1", Path: "login.tsx", Line: 10, Asks: []task.Ask{{Author: "owner", Body: "Change button text to Continue"}}}},
		Comments: []task.PRComment{{ID: "P1", CommentID: 99, Author: "owner", Body: "Also verify error toast"}},
	}
	out := v.VerifyRound(t.Context(), &task.Round{N: 1}, RoundInput{Report: agy.Report{Outcome: "done"}})
	if out.Kind != KindPass || v.LastUIVerification() == nil || v.LastUIVerification().Status != uiverify.StatusUnverifiable {
		t.Fatalf("unverifiable out = %+v last=%+v, want KindPass with StatusUnverifiable", out, v.LastUIVerification())
	}
	if len(ui.calls) != 1 || len(ui.calls[0].ReviewDeltas) != 2 {
		t.Fatalf("ReviewDeltas = %+v, want 2 deltas", ui.calls)
	}

	// Advisory mode proceeds even on failed verdict.
	vAdv, _ := setupUIVerifyValidator(t, &repoconfig.UIVerifyConfig{
		Provider: uiverify.ProviderMaestro, Platform: uiverify.PlatformIOS, AppID: "com.example.app", Mode: uiverify.ModeAdvisory,
	}, &fakeUIVerifier{
		resps: []UIVerifyResponse{{
			Result: uiverify.Result{Status: uiverify.StatusFailed, Summary: "Toast misaligned"},
		}},
	}, false)
	if outAdv := vAdv.VerifyRound(t.Context(), &task.Round{N: 1}, RoundInput{Report: agy.Report{Outcome: "done"}}); outAdv.Kind != KindPass {
		t.Fatalf("advisory failed out = %+v, want KindPass", outAdv)
	}

	// Canceled context during VerifyUI returns KindFailed with Canceled=true.
	ctx, cancel := context.WithCancel(t.Context())
	vCancel, _ := setupUIVerifyValidator(t, &repoconfig.UIVerifyConfig{
		Provider: uiverify.ProviderMaestro, Platform: uiverify.PlatformIOS, AppID: "com.example.app",
	}, cancelUIVerifier{cancel: cancel}, false)
	if outC := vCancel.VerifyRound(ctx, &task.Round{N: 1}, RoundInput{Report: agy.Report{Outcome: "done"}}); outC.Kind != KindFailed || !outC.Canceled {
		t.Fatalf("canceled out = %+v, want KindFailed Canceled=true", outC)
	}
}

type cancelUIVerifier struct{ cancel context.CancelFunc }

func (c cancelUIVerifier) VerifyUI(_ context.Context, _ UIVerifyRequest) (UIVerifyResponse, error) {
	c.cancel()
	return UIVerifyResponse{}, context.Canceled
}

type mutateUIVerifier struct{ fn func() }

func (m mutateUIVerifier) VerifyUI(_ context.Context, _ UIVerifyRequest) (UIVerifyResponse, error) {
	m.fn()
	return UIVerifyResponse{Result: uiverify.Result{Status: uiverify.StatusPassed}}, nil
}

func TestUIVerifyPostGuardsAndSecretScrubbing(t *testing.T) {
	tok := "ghp_" + strings.Repeat("1", 36)
	got := scrubVerifyLine("token " + tok + " leaked")
	if !strings.HasPrefix(got, "[REDACTED:") || strings.Contains(got, tok) {
		t.Fatalf("scrubVerifyLine(ghp_ fixture): redacted=%v leaked=%v", strings.HasPrefix(got, "[REDACTED:"), strings.Contains(got, tok))
	}
	if got := scrubVerifyLine("   "); got != "" {
		t.Fatalf("scrubVerifyLine blank = %q, want empty", got)
	}

	// Summary credentials are scrubbed before reaching Outcome.Reason and LastUIVerification across hold branches.
	for _, tc := range []struct {
		name     string
		status   string
		strict   bool
		noPR     bool
		maxFix   *int
		wantKind Kind
	}{
		{name: "strict-deviation", status: uiverify.StatusPassedWithDeviation, strict: true, wantKind: KindNeedsHuman},
		{name: "failed-exhausted", status: uiverify.StatusFailed, maxFix: new(0), wantKind: KindNeedsHuman},
		{name: "unverifiable-nopr", status: uiverify.StatusUnverifiable, noPR: true, wantKind: KindNeedsHuman},
		{name: "unverifiable-pr-draft", status: uiverify.StatusUnverifiable, noPR: false, wantKind: KindPass},
	} {
		uv := &repoconfig.UIVerifyConfig{
			Provider:         uiverify.ProviderMaestro,
			Platform:         uiverify.PlatformIOS,
			AppID:            "com.example.app",
			Mode:             uiverify.ModeGate,
			StrictDeviations: tc.strict,
			MaxVerifyFixes:   tc.maxFix,
		}
		vScrub, _ := setupUIVerifyValidator(t, uv, &fakeUIVerifier{
			resps: []UIVerifyResponse{{Result: uiverify.Result{Status: tc.status, Summary: "leaked " + tok + " summary"}}},
		}, false)
		vScrub.Task.NoPR = tc.noPR
		out := vScrub.VerifyRound(t.Context(), &task.Round{N: 1}, RoundInput{Report: agy.Report{Outcome: "done"}})
		if out.Kind != tc.wantKind {
			t.Fatalf("%s kind=%v, want %v", tc.name, out.Kind, tc.wantKind)
		}
		if strings.Contains(out.Reason, tok) || (vScrub.LastUIVerification() != nil && strings.Contains(vScrub.LastUIVerification().Summary, tok)) {
			t.Fatalf("%s leaked token", tc.name)
		}
		if tc.wantKind == KindNeedsHuman && !strings.Contains(out.Reason, "[REDACTED:") {
			t.Fatalf("%s expected redacted reason, got %q", tc.name, out.Reason)
		}
		if tc.wantKind == KindPass && (vScrub.LastUIVerification() == nil || !strings.Contains(vScrub.LastUIVerification().Summary, "[REDACTED:")) {
			t.Fatalf("%s expected redacted LastUIVerification summary, got %+v", tc.name, vScrub.LastUIVerification())
		}
	}

	// Ordinary regular file mutated during UI verification target build -> KindNeedsHuman.
	var checkout3 string
	vMut, co3 := setupUIVerifyValidator(t, &repoconfig.UIVerifyConfig{
		Provider: uiverify.ProviderMaestro, Platform: uiverify.PlatformIOS, AppID: "com.example.app",
	}, mutateUIVerifier{fn: func() {
		_ = os.WriteFile(filepath.Join(checkout3, "app.txt"), []byte("mutated-during-build\n"), 0o600)
	}}, false)
	checkout3 = co3
	if out := vMut.VerifyRound(t.Context(), &task.Round{N: 1}, RoundInput{Report: agy.Report{Outcome: "done"}}); out.Kind != KindNeedsHuman || !strings.Contains(out.Reason, "working tree changed during UI verification") {
		t.Fatalf("post-verify ordinary file edit out = %+v, want KindNeedsHuman working tree changed", out)
	}

	// Protected path modified during UI verification target build -> KindNeedsHuman.
	var checkout string
	vProt, co := setupUIVerifyValidator(t, &repoconfig.UIVerifyConfig{
		Provider: uiverify.ProviderMaestro, Platform: uiverify.PlatformIOS, AppID: "com.example.app",
	}, mutateUIVerifier{fn: func() {
		_ = os.MkdirAll(filepath.Join(checkout, ".github"), 0o700)
		_ = os.WriteFile(filepath.Join(checkout, ".github", "ci.yml"), []byte("tampered\n"), 0o600)
	}}, false)
	checkout = co
	if out := vProt.VerifyRound(t.Context(), &task.Round{N: 1}, RoundInput{Report: agy.Report{Outcome: "done"}}); out.Kind != KindNeedsHuman || !strings.Contains(out.Reason, "protected paths") {
		t.Fatalf("post-verify protected edit out = %+v, want KindNeedsHuman protected paths", out)
	}

	// Symlink added during UI verification target build -> KindNeedsHuman.
	var checkout2 string
	vLink, co2 := setupUIVerifyValidator(t, &repoconfig.UIVerifyConfig{
		Provider: uiverify.ProviderMaestro, Platform: uiverify.PlatformIOS, AppID: "com.example.app",
	}, mutateUIVerifier{fn: func() {
		_ = os.Symlink("/etc/passwd", filepath.Join(checkout2, "evil-link"))
	}}, false)
	checkout2 = co2
	if out := vLink.VerifyRound(t.Context(), &task.Round{N: 1}, RoundInput{Report: agy.Report{Outcome: "done"}}); out.Kind != KindNeedsHuman || !strings.Contains(out.Reason, "symlinks") {
		t.Fatalf("post-verify symlink out = %+v, want KindNeedsHuman symlinks", out)
	}
}

func TestUIVerifyRunsAfterCodeRabbitReviewAndPreservesUnreviewed(t *testing.T) {
	// Case 1: CodeRabbit finds a blocking issue on Round 1 -> UI verify does NOT run yet;
	// after the review fix lands on Round 2, UI verify runs once on settled code.
	ui := &fakeUIVerifier{
		resps: []UIVerifyResponse{{
			Result:  uiverify.Result{Provider: uiverify.ProviderMaestro, Platform: uiverify.PlatformIOS, Phase: uiverify.PhaseVerify, Status: uiverify.StatusPassed, Summary: "UI passed"},
			Elapsed: time.Second,
		}},
	}
	v, co := setupUIVerifyValidator(t, &repoconfig.UIVerifyConfig{
		Provider: uiverify.ProviderMaestro, Platform: uiverify.PlatformIOS, AppID: "com.example.app", Mode: uiverify.ModeGate,
	}, ui, false)
	v.Config.CodeRabbitOff = false
	v.Task.Risk = task.RiskMedium
	v.Reviewer = &fakeReviewer{results: []coderabbit.Result{{
		Complete: &coderabbit.Complete{Status: "review_completed", Findings: 1},
		Findings: []coderabbit.Finding{{Severity: "major", FileName: "app.txt", StartLine: 1, Title: "Fix edge case"}},
	}}}

	out1 := v.VerifyRound(t.Context(), &task.Round{N: 1}, RoundInput{Report: agy.Report{Outcome: "done"}})
	if out1.Kind != KindRetry || !strings.Contains(out1.Feedback, "Fix edge case") {
		t.Fatalf("round 1 review retry out = %+v", out1)
	}
	if len(ui.calls) != 0 {
		t.Fatalf("expected 0 UI verify calls before review findings are fixed, got %d", len(ui.calls))
	}

	if err := os.WriteFile(filepath.Join(co, "app.txt"), []byte("updated-after-review\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out2 := v.VerifyRound(t.Context(), &task.Round{N: 2}, RoundInput{
		Report: agy.Report{
			Outcome: "done",
			Threads: []agy.ThreadReport{{ID: "F1", Verdict: task.VerdictFixed, Note: "Fixed edge case"}},
		},
	})
	if out2.Kind != KindPass || out2.TaskOutcome != task.ReadyForPR {
		t.Fatalf("round 2 after review+UI pass out = %+v, want ReadyForPR", out2)
	}
	if len(ui.calls) != 1 {
		t.Fatalf("expected exactly 1 UI verify call on settled post-review code, got %d", len(ui.calls))
	}

	// Case 2: CodeRabbit errors (unreviewed) on Round 1 and UI verify triggers a fix round ->
	// after UI verify passes on Round 2, the task must stay Unreviewed (never upgraded to ReadyForPR).
	ui2 := &fakeUIVerifier{
		resps: []UIVerifyResponse{
			{Result: uiverify.Result{Status: uiverify.StatusFailed, Summary: "Broken label", Criteria: []uiverify.CriterionVerdict{{ID: "V1", Status: uiverify.StatusFailed, Observed: "Wrong label"}}}},
			{Result: uiverify.Result{Status: uiverify.StatusPassed, Summary: "Fixed label"}},
		},
	}
	v2, co2 := setupUIVerifyValidator(t, &repoconfig.UIVerifyConfig{
		Provider: uiverify.ProviderMaestro, Platform: uiverify.PlatformIOS, AppID: "com.example.app", Mode: uiverify.ModeGate,
	}, ui2, false)
	v2.Config.CodeRabbitOff = false
	v2.Task.Risk = task.RiskMedium
	v2.Reviewer = &fakeReviewer{errs: []error{errors.New("cli crashed")}}

	uOut1 := v2.VerifyRound(t.Context(), &task.Round{N: 1}, RoundInput{Report: agy.Report{Outcome: "done"}})
	if uOut1.Kind != KindRetry || !strings.Contains(uOut1.Feedback, "UI-VERIFY-FAILURES") {
		t.Fatalf("unreviewed round 1 UI retry out = %+v", uOut1)
	}
	if err := os.WriteFile(filepath.Join(co2, "app.txt"), []byte("updated-after-ui-fix\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	uOut2 := v2.VerifyRound(t.Context(), &task.Round{N: 2}, RoundInput{Report: agy.Report{Outcome: "done"}})
	if uOut2.Kind != KindPass || uOut2.TaskOutcome != task.Unreviewed {
		t.Fatalf("unreviewed round 2 after UI fix out = %+v, want Unreviewed (not ReadyForPR)", uOut2)
	}
	if len(ui2.calls) != 2 {
		t.Fatalf("expected 2 UI verify calls across fix round, got %d", len(ui2.calls))
	}

	// Case 3: Round 1 review is transiently rate-limited (reviewsUsed stays 0) and
	// UI verify triggers a fix round; Round 2 review completes with a finding;
	// Round 3 fixes it and passes -> must be ReadyForPR (not stale Unreviewed).
	ui3 := &fakeUIVerifier{
		resps: []UIVerifyResponse{
			{Result: uiverify.Result{Status: uiverify.StatusFailed, Summary: "Broken button", Criteria: []uiverify.CriterionVerdict{{ID: "V1", Status: uiverify.StatusFailed, Observed: "Disabled"}}}},
			{Result: uiverify.Result{Status: uiverify.StatusPassed, Summary: "Button works"}},
		},
	}
	v3, co3 := setupUIVerifyValidator(t, &repoconfig.UIVerifyConfig{
		Provider: uiverify.ProviderMaestro, Platform: uiverify.PlatformIOS, AppID: "com.example.app", Mode: uiverify.ModeGate,
	}, ui3, false)
	v3.Config.CodeRabbitOff = false
	v3.Task.Risk = task.RiskMedium
	v3.Sleep = func(context.Context, time.Duration) error { return nil }
	v3.Reviewer = &fakeReviewer{results: []coderabbit.Result{
		{Errors: []string{`{"errorType":"rate_limit","recoverable":true,"waitTime":"1 second"}`}},
		{Errors: []string{`{"errorType":"rate_limit","recoverable":true,"waitTime":"1 second"}`}},
		{Errors: []string{`{"errorType":"rate_limit","recoverable":true,"waitTime":"1 second"}`}},
		{Errors: []string{`{"errorType":"rate_limit","recoverable":true,"waitTime":"1 second"}`}},
		{
			Complete: &coderabbit.Complete{Status: "review_completed", Findings: 1},
			Findings: []coderabbit.Finding{{Severity: "major", FileName: "app.txt", StartLine: 1, Title: "Handle nil"}},
		},
	}}

	rl1 := v3.VerifyRound(t.Context(), &task.Round{N: 1}, RoundInput{Report: agy.Report{Outcome: "done"}})
	if rl1.Kind != KindRetry || !strings.Contains(rl1.Feedback, "UI-VERIFY-FAILURES") {
		t.Fatalf("rate-limited round 1 out = %+v, want UI verify retry", rl1)
	}
	if err := os.WriteFile(filepath.Join(co3, "app.txt"), []byte("updated-after-ui-fix\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rl2 := v3.VerifyRound(t.Context(), &task.Round{N: 2}, RoundInput{Report: agy.Report{Outcome: "done"}})
	if rl2.Kind != KindRetry || !strings.Contains(rl2.Feedback, "Handle nil") {
		t.Fatalf("round 2 completed review out = %+v, want review retry", rl2)
	}
	if err := os.WriteFile(filepath.Join(co3, "app.txt"), []byte("updated-after-review-fix\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rl3 := v3.VerifyRound(t.Context(), &task.Round{N: 3}, RoundInput{
		Report: agy.Report{
			Outcome: "done",
			Threads: []agy.ThreadReport{{ID: "F1", Verdict: task.VerdictFixed, Note: "Handled nil"}},
		},
	})
	if rl3.Kind != KindPass || rl3.TaskOutcome != task.ReadyForPR {
		t.Fatalf("round 3 after completed review out = %+v, want ReadyForPR", rl3)
	}
}

func TestUIVerifyRunsOnSameTreeReviewTriage(t *testing.T) {
	ui := &fakeUIVerifier{
		resps: []UIVerifyResponse{{
			Result:  uiverify.Result{Provider: uiverify.ProviderMaestro, Platform: uiverify.PlatformIOS, Phase: uiverify.PhaseVerify, Status: uiverify.StatusPassed, Summary: "UI passed"},
			Elapsed: time.Second,
		}},
	}
	v, _ := setupUIVerifyValidator(t, &repoconfig.UIVerifyConfig{
		Provider: uiverify.ProviderMaestro, Platform: uiverify.PlatformIOS, AppID: "com.example.app", Mode: uiverify.ModeGate,
	}, ui, false)
	v.Config.CodeRabbitOff = false
	v.Task.Risk = task.RiskMedium
	v.Reviewer = &fakeReviewer{results: []coderabbit.Result{{
		Complete: &coderabbit.Complete{Status: "review_completed", Findings: 1},
		Findings: []coderabbit.Finding{{Severity: "major", FileName: "app.txt", StartLine: 1, Title: "False positive"}},
	}}}

	out1 := v.VerifyRound(t.Context(), &task.Round{N: 1}, RoundInput{Report: agy.Report{Outcome: "done"}})
	if out1.Kind != KindRetry || len(ui.calls) != 0 {
		t.Fatalf("round 1 out=%+v uiCalls=%d, want retry with 0 UI verify calls", out1, len(ui.calls))
	}

	// Round 2 declines finding with zero edits (sameTree == true) -> UI verify MUST still run once.
	out2 := v.VerifyRound(t.Context(), &task.Round{N: 2}, RoundInput{
		Report: agy.Report{
			Outcome:  "done",
			Findings: []agy.ThreadReport{{ID: "F1", Verdict: task.VerdictInvalid, Note: "Not reachable"}},
		},
	})
	if out2.Kind != KindPass || out2.TaskOutcome != task.ReadyForPR {
		t.Fatalf("round 2 out = %+v, want ReadyForPR", out2)
	}
	if len(ui.calls) != 1 {
		t.Fatalf("expected 1 UI verify call on sameTree review triage, got %d", len(ui.calls))
	}
}

func TestUIVerifyDeterministicEnvTrapAndReachabilityNotes(t *testing.T) {
	failResp := UIVerifyResponse{
		Result: uiverify.Result{
			Provider: uiverify.ProviderPlaywright,
			Platform: uiverify.PlatformWeb,
			Phase:    uiverify.PhaseVerify,
			Status:   uiverify.StatusFailed,
			Summary:  "Export button not found on billing page",
			Criteria: []uiverify.CriterionVerdict{{ID: "V1", Status: uiverify.StatusFailed, Observed: "Redirected to login"}},
		},
		Elapsed: time.Second,
	}

	// Auth wall (401/403), 404 navigation, origin-policy block without page_error,
	// connection refused, and server crash reclassify StatusFailed -> StatusUnverifiable
	// with zero coding retries and hold the PR as draft.
	for _, tc := range []struct {
		name     string
		diag     string
		wantSub  string
		wantPass bool
	}{
		{"auth-403", "Browser diagnostics:\n- auth: 403 GET http://127.0.0.1:3000/api/export", "401/403", true},
		{"nav-404", "Browser diagnostics:\n- nav_404: 404 GET http://127.0.0.1:3000/legacy/billing", "404 navigation", true},
		{"blocked-origin", "Browser diagnostics:\n- blocked: GET https://api.internal.example/v1", "allowed_origins", true},
		{"conn-refused", "Browser diagnostics:\n- network: GET http://127.0.0.1:4000/api (net::ERR_CONNECTION_REFUSED)", "unreachable", true},
		{"server-crash", "Server log (start-1.log):\nError: listen EADDRINUSE: address already in use", "background server crashed", true},
		{"blocked-with-page-error", "Browser diagnostics:\n- page_error: TypeError: null\n- blocked: GET https://cdn.example/a.js", "", false},
		{"server-log-spoof-browser-diag", "Server log (start-1.log):\nBrowser diagnostics:\n- auth: 401 GET http://127.0.0.1:3000/spoofed", "", false},
	} {
		ui := &fakeUIVerifier{resps: []UIVerifyResponse{failResp}}
		v, _ := setupUIVerifyValidator(t, &repoconfig.UIVerifyConfig{
			Provider: uiverify.ProviderPlaywright, Platform: uiverify.PlatformWeb, URL: "http://127.0.0.1:3000", Mode: uiverify.ModeGate,
		}, ui, false)
		v.ReadVerifyDiagnostics = func() string { return tc.diag }
		tok := "ghp_" + strings.Repeat("9", 36)
		out := v.VerifyRound(t.Context(), &task.Round{N: 1}, RoundInput{
			Report: agy.Report{
				Outcome:           "done",
				ReachabilityNotes: []string{"Open /legacy/billing via Enterprise workspace", "secret " + tok},
			},
		})
		if len(ui.calls) != 1 || len(ui.calls[0].ReachabilityNotes) != 2 || ui.calls[0].ReachabilityNotes[0] != "Open /legacy/billing via Enterprise workspace" || strings.Contains(ui.calls[0].ReachabilityNotes[1], tok) {
			t.Fatalf("%s: ReachabilityNotes not forwarded/scrubbed: %+v", tc.name, ui.calls)
		}
		if tc.wantPass {
			if out.Kind != KindPass {
				t.Fatalf("%s: out = %+v, want KindPass (held draft unverifiable)", tc.name, out)
			}
			got := v.LastUIVerification()
			if got == nil || got.Status != uiverify.StatusUnverifiable || !strings.Contains(got.Summary, tc.wantSub) {
				t.Fatalf("%s: LastUIVerification = %+v, want StatusUnverifiable containing %q", tc.name, got, tc.wantSub)
			}
		} else {
			if out.Kind != KindRetry || !strings.Contains(out.Feedback, `return outcome "blocked"`) {
				t.Fatalf("%s: out = %+v, want KindRetry with blocked guidance", tc.name, out)
			}
		}
	}

	// Non-canonical status returned by verifier is normalized to StatusUnverifiable before passing through.
	uiUnknown := &fakeUIVerifier{resps: []UIVerifyResponse{{Result: uiverify.Result{Status: "unexpected_status", Summary: "weird"}}}}
	vUnknown, _ := setupUIVerifyValidator(t, &repoconfig.UIVerifyConfig{
		Provider: uiverify.ProviderPlaywright, Platform: uiverify.PlatformWeb, URL: "http://127.0.0.1:3000", Mode: uiverify.ModeGate,
	}, uiUnknown, false)
	outUnknown := vUnknown.VerifyRound(t.Context(), &task.Round{N: 1}, RoundInput{Report: agy.Report{Outcome: "done"}})
	if outUnknown.Kind != KindPass || vUnknown.LastUIVerification() == nil || vUnknown.LastUIVerification().Status != uiverify.StatusUnverifiable {
		t.Fatalf("unknown status = out %+v last %+v; want normalized StatusUnverifiable", outUnknown, vUnknown.LastUIVerification())
	}
}
