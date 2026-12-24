package run

import (
	"cmp"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
	"github.com/jkjamies/agy-sdlc/internal/validator/validator"
	"github.com/jkjamies/agy-sdlc/internal/verifier/driver"
	"github.com/jkjamies/agy-sdlc/internal/verifier/verifier"
)

// UIReproResponse is the validated outcome, token usage, and wall-clock time
// returned by UIReproducer.ReproduceUI.
type UIReproResponse struct {
	Result  uiverify.ReproResult
	Usage   task.Usage
	Elapsed time.Duration
}

// UIReproducer runs one pre-planning bug reproduction pass against clean
// base_branch on a simulator or emulator. Tests replace it via Deps.UIReproducer.
type UIReproducer interface {
	ReproduceUI(ctx context.Context, baseSHA string) (UIReproResponse, error)
}

func (u *runnerUIVerifier) ReproduceUI(ctx context.Context, baseSHA string) (UIReproResponse, error) {
	uv := u.cfg.UIVerify
	if uv == nil || !uv.Enabled() {
		return UIReproResponse{}, errors.New("ui_verify is not enabled for this repository")
	}
	rdir := u.reproDir()
	_ = os.MkdirAll(rdir, layout.DirMode)

	sess, err := u.ensureSession(ctx, uv, rdir)
	if err != nil {
		return UIReproResponse{}, err
	}

	model := cmp.Or(u.t.VerifyModel, uv.Model, task.DefaultVerifyModel)
	recordVideo := u.global.EffectiveRecordVideo()
	if uv.RecordVideo != nil {
		recordVideo = *uv.RecordVideo
	}
	allowedTools := u.effectiveTools(uv)
	_, _, _, defTimeout := u.global.Limits.EffectiveLimits()
	timeout := uv.EffectiveTimeout(defTimeout)

	var stepsWriter io.Writer
	logsDir := filepath.Join(u.currentOutDir(), layout.LogsDir)
	_ = os.MkdirAll(logsDir, layout.DirMode)
	if f, ferr := os.OpenFile(filepath.Join(logsDir, "repro.steps.log"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, layout.FileMode); ferr == nil {
		defer f.Close()
		stepsWriter = f
	}

	reproFn := u.reproFn
	if reproFn == nil {
		v := verifier.Verifier{Fence: u.fence}
		reproFn = v.Reproduce
	}
	resp, err := reproFn(ctx, verifier.ReproRequest{
		TaskID:         u.t.ID,
		TicketKey:      u.t.Ticket.Key,
		TicketTitle:    u.t.Ticket.Title,
		TicketSummary:  u.t.Ticket.Body,
		Hypothesis:     u.t.ReproHypothesis,
		Context:        u.t.Context,
		ContextDir:     u.contextDir,
		StateRoot:      u.stateRoot,
		WorkRoot:       u.workRoot,
		BaseSHA:        baseSHA,
		CheckoutDir:    u.checkout,
		ReproDir:       rdir,
		Provider:       uv.Provider,
		Platform:       uv.Platform,
		Device:         uv.Device,
		Model:          model,
		Timeout:        timeout,
		AllowRunScript: uv.AllowRunScript,
		RecordVideo:    recordVideo,
		AllowedTools:   allowedTools,
		Limits:         u.global.Limits,
		Steps:          stepsWriter,
		Session:        sess,
		Target: driver.TargetConfig{
			AppID:          uv.AppID,
			URL:            uv.URL,
			AllowedOrigins: uv.AllowedOrigins,
			Viewport:       uv.Viewport,
			Build:          uv.Build,
			Install:        uv.Install,
			Start:          uv.Start,
			ReadyCheck:     uv.ReadyCheck,
			Teardown:       uv.Teardown,
			Env:            u.cfg.Env,
			Timeout:        timeout,
			Sandbox:        u.targetSandbox(),
		},
	})
	if err != nil {
		return UIReproResponse{}, err
	}
	return UIReproResponse{
		Result: resp.Result,
		Usage: task.Usage{
			Input:     resp.Usage.InputTokens,
			Output:    resp.Usage.OutputTokens,
			Thinking:  resp.Usage.ThinkingTokens,
			CacheRead: resp.Usage.CacheReadTokens,
		},
		Elapsed: resp.Elapsed,
	}, nil
}

func (r *runner) executeRepro(ctx context.Context) task.Result {
	uv := r.cfg.UIVerify
	if r.reproducer == nil {
		return r.finish(task.Failed, "bug reproduction requested, but ui_verify is not enabled for "+r.t.Repo)
	}
	r.setStage(task.StageRepro, layout.LogsDir+"/repro.steps.log")

	start := r.d.Now()
	resp, err := r.reproducer.ReproduceUI(ctx, r.res.BaseSHA)
	elapsed := resp.Elapsed
	if elapsed <= 0 {
		elapsed = r.d.Now().Sub(start)
		if elapsed < 0 {
			elapsed = 0
		}
	}

	r.res.ReproSeconds = elapsed.Seconds()
	ru := resp.Usage.Clamp()
	r.res.ReproUsage = ru
	r.res.TotalTokens += ru.Input + ru.Output

	if ctx.Err() != nil {
		return r.finish(task.Failed, "canceled: "+ctx.Err().Error())
	}

	// Verify base_branch checkout stayed completely untouched (target repos never change).
	if guardMsg := r.checkReproTreeUntouched(ctx); guardMsg != "" {
		return r.finish(task.Failed, guardMsg)
	}

	if err != nil {
		provider, platform := "", ""
		if uv != nil {
			provider, platform = uv.Provider, uv.Platform
		}
		res := uiverify.ReproResult{
			Provider:       provider,
			Platform:       platform,
			Phase:          uiverify.PhaseRepro,
			Status:         uiverify.ReproStatusUnverifiable,
			BaseSHA:        r.res.BaseSHA,
			Summary:        "bug reproduction error: " + err.Error(),
			ElapsedSeconds: r.res.ReproSeconds,
		}
		r.res.Repro = &res
		return r.finish(task.NeedsHuman, res.Summary)
	}

	res := resp.Result
	res.BaseSHA = r.res.BaseSHA
	if res.ElapsedSeconds <= 0 {
		res.ElapsedSeconds = r.res.ReproSeconds
	}
	r.res.Repro = &res

	switch res.Status {
	case uiverify.ReproStatusReproduced:
		return r.finish(task.ReadyForPR, res.Summary)
	case uiverify.ReproStatusNotReproduced:
		return r.finish(task.NeedsHuman, res.Summary)
	default:
		return r.finish(task.NeedsHuman, res.Summary)
	}
}

func (r *runner) checkReproTreeUntouched(ctx context.Context) string {
	head, err := r.ws.Repo.HeadSHA(ctx)
	if err != nil {
		return "read HEAD after bug reproduction: " + err.Error()
	}
	if head != r.res.BaseSHA {
		return "bug reproduction moved HEAD from " + short(r.res.BaseSHA) + " to " + short(head)
	}
	changed, hits, err := r.base.Inspect(ctx)
	if err != nil {
		return "inspect working tree after bug reproduction: " + err.Error()
	}
	if len(hits) > 0 {
		return "bug reproduction modified protected paths: " + validator.ScrubPaths(hits)
	}
	if len(changed) > 0 {
		return "bug reproduction modified repository files: " + validator.ScrubPaths(changed)
	}
	return ""
}

// ensureRunnerUIVerifier builds a shared runnerUIVerifier for a task when
// either UI verification or KindRepro is active.
func newRunnerUIVerifier(t task.Task, cfg repoconfig.Config, p layout.Paths, d Deps) *runnerUIVerifier {
	var global uiverify.GlobalConfig
	if d.VerifierConfig != nil {
		global = *d.VerifierConfig
	} else if t.VerifierConfig != nil {
		global = *t.VerifierConfig
	}
	stateRoot := filepath.Dir(filepath.Dir(p.Out))
	workRoot := filepath.Dir(filepath.Dir(p.Checkout))
	return &runnerUIVerifier{
		t:               t,
		cfg:             cfg,
		global:          global,
		checkout:        p.Checkout,
		outDir:          p.Out,
		lockDir:         filepath.Join(stateRoot, layout.LocksDir),
		stateRoot:       stateRoot,
		workRoot:        workRoot,
		contextDir:      d.ContextDir,
		sandbox:         !d.UnsandboxedAgent,
		sandboxChecksFn: d.Sandbox,
		fence:           d.Fence,
	}
}
