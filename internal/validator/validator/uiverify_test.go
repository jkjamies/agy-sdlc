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
	v.StageVerifyFeedback = func(uiverify.Result) []string { return []string{"/tmp/agy-verify-x/after.png"} }

	// Attempt 1: fails -> KindRetry with 1 fix round allowed by default, staged screenshot & deltas passed.
	r1 := &task.Round{N: 1}
	out1 := v.VerifyRound(t.Context(), r1, RoundInput{Report: agy.Report{Outcome: "done"}})
	if out1.Kind != KindRetry || !strings.Contains(out1.Feedback, "UI-VERIFY-FAILURES-TEST") || !strings.Contains(out1.Feedback, "/tmp/agy-verify-x/after.png") {
		t.Fatalf("attempt 1 out = %+v", out1)
	}
	if len(out1.FixItems) != 1 || out1.FixItems[0].Where != "V1" {
		t.Fatalf("fix items = %+v", out1.FixItems)
	}
	if len(ui.calls) != 1 || len(ui.calls[0].ReviewDeltas) != 2 {
		t.Fatalf("expected 2 review deltas on resolve round, got %+v", ui.calls)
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

	// Verifier error in gate mode holds immediately; advisory mode proceeds.
	vErrGate, _ := setupUIVerifyValidator(t, &repoconfig.UIVerifyConfig{
		Provider: uiverify.ProviderMaestro, Platform: uiverify.PlatformIOS, AppID: "com.example.app", Mode: uiverify.ModeGate,
	}, &fakeUIVerifier{errs: []error{errors.New("simulator crashed")}}, false)
	if out := vErrGate.VerifyRound(t.Context(), &task.Round{N: 1}, RoundInput{Report: agy.Report{Outcome: "done"}}); out.Kind != KindNeedsHuman {
		t.Fatalf("gate error = %+v, want KindNeedsHuman", out)
	}

	vErrAdv, _ := setupUIVerifyValidator(t, &repoconfig.UIVerifyConfig{
		Provider: uiverify.ProviderMaestro, Platform: uiverify.PlatformIOS, AppID: "com.example.app", Mode: uiverify.ModeAdvisory,
	}, &fakeUIVerifier{errs: []error{errors.New("simulator crashed")}}, false)
	if out := vErrAdv.VerifyRound(t.Context(), &task.Round{N: 1}, RoundInput{Report: agy.Report{Outcome: "done"}}); out.Kind != KindPass {
		t.Fatalf("advisory error = %+v, want KindPass", out)
	}
}

func TestUIVerifyGateResolveDeltasCancelAndUnverifiable(t *testing.T) {
	// KindResolve passes sanitized PR thread & comment deltas and holds immediately on unverifiable.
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
	if out.Kind != KindNeedsHuman {
		t.Fatalf("unverifiable out = %+v, want KindNeedsHuman", out)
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
	if got := scrubVerifyLine("token ghp_123456789012345678901234567890123456 leaked"); !strings.HasPrefix(got, "[REDACTED:") {
		t.Fatalf("scrubVerifyLine did not redact secret: %q", got)
	}
	if got := scrubVerifyLine("   "); got != "" {
		t.Fatalf("scrubVerifyLine blank = %q, want empty", got)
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
