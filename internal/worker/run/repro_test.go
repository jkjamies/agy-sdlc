package run

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/agy"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
	"github.com/jkjamies/agy-sdlc/internal/verifier/driver"
	"github.com/jkjamies/agy-sdlc/internal/verifier/verifier"
)

type stubUIReproducer struct {
	fn func(ctx context.Context, baseSHA string) (UIReproResponse, error)
}

func (s *stubUIReproducer) ReproduceUI(ctx context.Context, baseSHA string) (UIReproResponse, error) {
	return s.fn(ctx, baseSHA)
}

func newReproTask() task.Task {
	return task.Task{
		ID:      "REPRO-1-repro",
		Kind:    task.KindRepro,
		Repo:    "site",
		BaseRef: "main",
		Ticket:  task.Ticket{Source: task.SourceManual, Key: "REPRO-1", Title: "Button freezes"},
		ReproHypothesis: &uiverify.ReproHypothesis{
			SuspectedPath: "Login screen Sign In button",
			Steps:         []string{"Launch app", "Tap Sign In"},
		},
	}
}

func TestExecuteKindReproOutcomesAndTreeGuard(t *testing.T) {
	t.Parallel()
	cfg := config()
	cfg.UIVerify = &repoconfig.UIVerifyConfig{
		Provider:      uiverify.ProviderMaestro,
		Platform:      uiverify.PlatformIOS,
		AppID:         "com.example.app",
		ReproduceBugs: true,
	}

	// 1. Reproduced -> ReadyForPR with Repro telemetry and zero coding agent turns.
	agent := &fakeAgent{t: t}
	ly := layout.Layout{Work: t.TempDir(), State: t.TempDir()}
	d := newDeps(t, agent, &fakeReviewer{}, checkScript{})
	d.UIReproducer = &stubUIReproducer{
		fn: func(_ context.Context, baseSHA string) (UIReproResponse, error) {
			return UIReproResponse{
				Result: uiverify.ReproResult{
					Provider:           uiverify.ProviderMaestro,
					Platform:           uiverify.PlatformIOS,
					Phase:              uiverify.PhaseRepro,
					Status:             uiverify.ReproStatusReproduced,
					BaseSHA:            baseSHA,
					Summary:            "Reproduced on main",
					FlowYAML:           "appId: com.example.app\n---\n- launchApp\n- assertVisible: Error\n",
					ReplayConfirmedRed: true,
				},
				Usage:   task.Usage{Input: 180, Output: 40},
				Elapsed: 2 * time.Second,
			}, nil
		},
	}
	res, err := Execute(t.Context(), newReproTask(), cfg, ly, d)
	if err != nil {
		t.Fatalf("Execute(reproduced) = %v", err)
	}
	if res.Outcome != task.ReadyForPR || res.Repro == nil || res.Repro.Status != uiverify.ReproStatusReproduced {
		t.Fatalf("reproduced res = %+v", res)
	}
	if len(agent.prompts) != 0 || res.ReproUsage.Input != 180 || res.ReproSeconds < 1.9 {
		t.Fatalf("expected 0 coding turns and repro telemetry, got turns=%d usage=%+v sec=%v", len(agent.prompts), res.ReproUsage, res.ReproSeconds)
	}

	// 2. Not reproduced -> NeedsHuman with Repro result preserved.
	ly2 := layout.Layout{Work: t.TempDir(), State: t.TempDir()}
	d2 := newDeps(t, &fakeAgent{t: t}, &fakeReviewer{}, checkScript{})
	d2.UIReproducer = &stubUIReproducer{
		fn: func(_ context.Context, _ string) (UIReproResponse, error) {
			return UIReproResponse{
				Result: uiverify.ReproResult{
					Status:  uiverify.ReproStatusNotReproduced,
					Summary: "Could not trigger freeze on main",
				},
			}, nil
		},
	}
	res2, err := Execute(t.Context(), newReproTask(), cfg, ly2, d2)
	if err != nil || res2.Outcome != task.NeedsHuman || res2.Repro == nil || res2.Repro.Status != uiverify.ReproStatusNotReproduced {
		t.Fatalf("not_reproduced res = %+v, %v", res2, err)
	}

	// 3. Reproducer error -> NeedsHuman with unverifiable ReproResult.
	ly3 := layout.Layout{Work: t.TempDir(), State: t.TempDir()}
	d3 := newDeps(t, &fakeAgent{t: t}, &fakeReviewer{}, checkScript{})
	d3.UIReproducer = &stubUIReproducer{
		fn: func(_ context.Context, _ string) (UIReproResponse, error) {
			return UIReproResponse{}, errors.New("simulator unavailable")
		},
	}
	res3, err := Execute(t.Context(), newReproTask(), cfg, ly3, d3)
	if err != nil || res3.Outcome != task.NeedsHuman || res3.Repro == nil || res3.Repro.Status != uiverify.ReproStatusUnverifiable {
		t.Fatalf("error res = %+v, %v", res3, err)
	}

	// 4. Disabled ui_verify without injected reproducer -> Failed.
	cfgOff := config()
	ly4 := layout.Layout{Work: t.TempDir(), State: t.TempDir()}
	d4 := newDeps(t, &fakeAgent{t: t}, &fakeReviewer{}, checkScript{})
	res4, err := Execute(t.Context(), newReproTask(), cfgOff, ly4, d4)
	if err != nil || res4.Outcome != task.Failed {
		t.Fatalf("disabled res = %+v, %v", res4, err)
	}

	// 5. Pinned BaseSHA mismatch -> Failed before repro runs.
	tkPin := newReproTask()
	tkPin.BaseSHA = "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef"
	ly5 := layout.Layout{Work: t.TempDir(), State: t.TempDir()}
	d5 := newDeps(t, &fakeAgent{t: t}, &fakeReviewer{}, checkScript{})
	d5.UIReproducer = d.UIReproducer
	res5, err := Execute(t.Context(), tkPin, cfg, ly5, d5)
	if err != nil || res5.Outcome != task.Failed || !strings.Contains(res5.Reason, "not at pinned") {
		t.Fatalf("pinned mismatch res = %+v, %v", res5, err)
	}

	// 6. Tree mutation during repro (e.g. dirty build script) -> Failed.
	ly6 := layout.Layout{Work: t.TempDir(), State: t.TempDir()}
	d6 := newDeps(t, &fakeAgent{t: t}, &fakeReviewer{}, checkScript{})
	tkDirty := newReproTask()
	d6.UIReproducer = &stubUIReproducer{
		fn: func(_ context.Context, _ string) (UIReproResponse, error) {
			p := ly6.For(tkDirty.ID)
			_ = os.WriteFile(filepath.Join(p.Checkout, "site.txt"), []byte("mutated during repro\n"), 0o600)
			return UIReproResponse{Result: uiverify.ReproResult{Status: uiverify.ReproStatusReproduced}}, nil
		},
	}
	res6, err := Execute(t.Context(), tkDirty, cfg, ly6, d6)
	if err != nil || res6.Outcome != task.Failed || !strings.Contains(res6.Reason, "modified repository files") {
		t.Fatalf("dirty tree res = %+v, %v", res6, err)
	}

	// 7. Unverifiable verdict -> NeedsHuman.
	ly7 := layout.Layout{Work: t.TempDir(), State: t.TempDir()}
	d7 := newDeps(t, &fakeAgent{t: t}, &fakeReviewer{}, checkScript{})
	d7.UIReproducer = &stubUIReproducer{
		fn: func(_ context.Context, _ string) (UIReproResponse, error) {
			return UIReproResponse{
				Result: uiverify.ReproResult{Status: uiverify.ReproStatusUnverifiable, Summary: "Missing test account"},
			}, nil
		},
	}
	res7, err := Execute(t.Context(), newReproTask(), cfg, ly7, d7)
	if err != nil || res7.Outcome != task.NeedsHuman || res7.Repro == nil || res7.Repro.Status != uiverify.ReproStatusUnverifiable {
		t.Fatalf("unverifiable res = %+v, %v", res7, err)
	}

	// 8. Canceled context during ReproduceUI -> Failed with canceled reason.
	ctxCancel, cancel := context.WithCancel(t.Context())
	ly8 := layout.Layout{Work: t.TempDir(), State: t.TempDir()}
	d8 := newDeps(t, &fakeAgent{t: t}, &fakeReviewer{}, checkScript{})
	d8.UIReproducer = &stubUIReproducer{
		fn: func(_ context.Context, _ string) (UIReproResponse, error) {
			cancel()
			return UIReproResponse{}, context.Canceled
		},
	}
	res8, err := Execute(ctxCancel, newReproTask(), cfg, ly8, d8)
	if err != nil || res8.Outcome != task.Failed || !strings.Contains(res8.Reason, "canceled") {
		t.Fatalf("canceled res = %+v, %v", res8, err)
	}

	// 9. Protected path mutation during repro -> Failed mentioning protected paths.
	ly9 := layout.Layout{Work: t.TempDir(), State: t.TempDir()}
	d9 := newDeps(t, &fakeAgent{t: t}, &fakeReviewer{}, checkScript{})
	tkProt := newReproTask()
	d9.UIReproducer = &stubUIReproducer{
		fn: func(_ context.Context, _ string) (UIReproResponse, error) {
			p := ly9.For(tkProt.ID)
			_ = os.MkdirAll(filepath.Join(p.Checkout, ".github"), 0o700)
			_ = os.WriteFile(filepath.Join(p.Checkout, ".github", "ci.yml"), []byte("bad\n"), 0o600)
			return UIReproResponse{Result: uiverify.ReproResult{Status: uiverify.ReproStatusReproduced}}, nil
		},
	}
	res9, err := Execute(t.Context(), tkProt, cfg, ly9, d9)
	if err != nil || res9.Outcome != task.Failed || !strings.Contains(res9.Reason, "protected paths") {
		t.Fatalf("protected path res = %+v, %v", res9, err)
	}
}

func TestRunnerUIVerifierReproduceUIAndCodingReproScreenshots(t *testing.T) {
	t.Parallel()
	outDir := t.TempDir()
	recOff := false
	fakeSess := &driver.Session{}
	u := &runnerUIVerifier{
		t: newReproTask(),
		cfg: repoconfig.Config{
			UIVerify: &repoconfig.UIVerifyConfig{
				Provider:      uiverify.ProviderMaestro,
				Platform:      uiverify.PlatformIOS,
				AppID:         "com.example.app",
				RecordVideo:   &recOff,
				ReproduceBugs: true,
			},
		},
		global: uiverify.GlobalConfig{MCPServer: "maestro"},
		outDir: outDir,
		openSessionFn: func(_ context.Context, _ driver.SessionConfig) (*driver.Session, error) {
			return fakeSess, nil
		},
		reproFn: func(_ context.Context, req verifier.ReproRequest) (verifier.ReproResponse, error) {
			if req.BaseSHA != "abc123" || req.RecordVideo {
				t.Fatalf("unexpected ReproRequest: %+v", req)
			}
			return verifier.ReproResponse{
				Result:  uiverify.ReproResult{Status: uiverify.ReproStatusReproduced, ReplayConfirmedRed: true},
				Usage:   agy.Usage{InputTokens: 90, OutputTokens: 30},
				Elapsed: time.Second,
			}, nil
		},
	}
	resp, err := u.ReproduceUI(t.Context(), "abc123")
	if err != nil || resp.Result.Status != uiverify.ReproStatusReproduced || resp.Usage.Input != 90 {
		t.Fatalf("ReproduceUI = %+v, %v", resp, err)
	}
	u.reproFn = func(_ context.Context, _ verifier.ReproRequest) (verifier.ReproResponse, error) {
		return verifier.ReproResponse{}, errors.New("repro failed")
	}
	if _, err := u.ReproduceUI(t.Context(), "abc123"); err == nil {
		t.Fatal("expected ReproduceUI error")
	}
	u.cfg.UIVerify = nil
	if _, err := u.ReproduceUI(t.Context(), "abc123"); err == nil {
		t.Fatal("expected error when ui_verify disabled")
	}

	// Coding run stages 0400 repro screenshots into Brief prompt.
	reproOutDir := t.TempDir()
	png := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 1, 2, 3, 4}
	if err := os.WriteFile(filepath.Join(reproOutDir, "bug.png"), png, 0o600); err != nil {
		t.Fatal(err)
	}
	verifyStageDir, err := MakeVerifyDir()
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(verifyStageDir)

	tk := newTask()
	tk.ReproSummary = "Reproduced freeze on main"
	tk.ReproFlow = "appId: com.example.app\n---\n- launchApp\n"
	tk.ReproScreenshots = []string{"bug.png"}

	agent := &fakeAgent{
		t:     t,
		steps: []step{{edit: write("site.txt", "fixed\n"), outcome: "done"}},
	}
	cfg := config()
	cfg.CodeRabbitOff = true
	ly := layout.Layout{Work: t.TempDir(), State: t.TempDir()}
	d := newDeps(t, agent, &fakeReviewer{}, checkScript{})
	d.ReproOutDir = reproOutDir
	d.VerifyStageDir = verifyStageDir
	res, err := Execute(t.Context(), tk, cfg, ly, d)
	if err != nil || res.Outcome != task.Unreviewed {
		t.Fatalf("Execute coding with repro = %+v, %v", res, err)
	}
	if len(agent.prompts) != 1 || !strings.Contains(agent.prompts[0], "Reproduced freeze on main") || !strings.Contains(agent.prompts[0], "repro-01-bug.png") {
		t.Fatalf("expected BUG-REPRO + staged screenshot in prompt:\n%v", agent.prompts)
	}

	// newRunner wires default runnerUIVerifier as reproducer for KindRepro.
	cfgRepro := config()
	cfgRepro.UIVerify = &repoconfig.UIVerifyConfig{
		Provider:      uiverify.ProviderMaestro,
		Platform:      uiverify.PlatformIOS,
		AppID:         "com.example.app",
		ReproduceBugs: true,
	}
	dDef := newDeps(t, &fakeAgent{t: t}, &fakeReviewer{}, checkScript{})
	dDef.VerifierConfig = &uiverify.GlobalConfig{MCPServer: "maestro"}
	r := newRunner(newReproTask(), cfgRepro, ly.For("REPRO-1-repro"), dDef)
	if r.reproducer == nil || r.uiCloser == nil {
		t.Fatal("expected newRunner to wire default runnerUIVerifier for KindRepro")
	}
	r.uiCloser(t.Context())
}
