package validator

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
)

// UIVerifyRequest passes the frozen upfront plan and any sanitized PR
// fix-round review deltas to the blind UI verifier.
type UIVerifyRequest struct {
	Attempt      int
	Plan         *uiverify.Plan
	ReviewDeltas []string
	ReproFlow    string
}

// UIVerifyResponse is the validated outcome, token usage, and wall-clock time
// returned by UIVerifier.VerifyUI.
type UIVerifyResponse struct {
	Result  uiverify.Result
	Usage   task.Usage
	Elapsed time.Duration
}

// UIVerifier runs one blind UI verification pass against the built app on a
// simulator or emulator. Implemented outside validator (wired from worker/run)
// so validator stays decoupled from internal/verifier/.
type UIVerifier interface {
	VerifyUI(ctx context.Context, req UIVerifyRequest) (UIVerifyResponse, error)
}

func (v *Validator) runUIVerifyGate(ctx context.Context, round *task.Round, patch []byte, files []string) *Outcome {
	uv := v.Config.UIVerify
	if v.UIVerifier == nil || uv == nil || !uv.Enabled() || v.Task.VerificationPlan == nil {
		return nil
	}
	if v.Task.Kind == task.KindResolve && len(uv.UIPaths) > 0 && len(files) > 0 && !uv.MatchesAnyUIPath(files) {
		return nil
	}

	attempt := v.verifyFixes + 1
	v.updateProgress(true, func(p *task.Progress) {
		p.Stage = task.StageVerify
		p.StageStartedAt = v.now()
		p.CurrentCheck = ""
		p.CheckIndex = 0
		p.CheckTotal = 0
		p.ActiveLog = layout.LogsDir + "/" + fmt.Sprintf("verify-%d.steps.log", attempt)
	})

	start := v.now()
	resp, err := v.UIVerifier.VerifyUI(ctx, UIVerifyRequest{
		Attempt:      attempt,
		Plan:         v.Task.VerificationPlan,
		ReviewDeltas: v.resolveReviewDeltas(),
		ReproFlow:    v.Task.ReproFlow,
	})
	elapsed := resp.Elapsed
	if elapsed <= 0 {
		elapsed = v.now().Sub(start)
		if elapsed < 0 {
			elapsed = 0
		}
	}

	sec := elapsed.Seconds()
	v.verifySeconds += sec
	round.VerifySeconds += sec
	u := resp.Usage.Clamp()
	v.verifyUsage.Input += u.Input
	v.verifyUsage.Output += u.Output
	v.verifyUsage.Thinking += u.Thinking
	v.verifyUsage.CacheRead += u.CacheRead
	v.updateProgress(true, func(p *task.Progress) {
		p.VerifySeconds = v.verifySeconds
	})

	if ctx.Err() != nil {
		round.Verdict = "UI verification canceled"
		return &Outcome{Kind: KindFailed, TaskOutcome: task.Failed, Reason: "canceled: " + ctx.Err().Error(), Canceled: true}
	}

	// Re-verify HEAD and protected paths after target build/verify so build
	// scripts can never silently modify git state or protected files.
	if guardOut := v.checkPostUIVerifyGuards(ctx, round, patch, files); guardOut != nil {
		return guardOut
	}

	mode := uv.EffectiveMode(uiverify.ModeGate)
	if err != nil {
		res := uiverify.Result{
			Provider:       uv.Provider,
			Platform:       uv.Platform,
			Phase:          uiverify.PhaseVerify,
			Status:         uiverify.StatusUnverifiable,
			Summary:        "UI verification error: " + scrubVerifyLine(err.Error()),
			ElapsedSeconds: sec,
		}
		round.UIVerification = &res
		v.lastUIVerify = &res
		if mode == uiverify.ModeAdvisory {
			return nil
		}
		round.Verdict = "UI verification errored"
		return &Outcome{
			Kind:        KindNeedsHuman,
			TaskOutcome: task.NeedsHuman,
			Reason:      "UI verification could not complete: " + res.Summary,
			WithPatch:   true,
			Patch:       patch,
			Files:       files,
		}
	}

	res := resp.Result
	round.UIVerification = &res
	v.lastUIVerify = &res

	if mode == uiverify.ModeAdvisory {
		return nil
	}

	switch res.Status {
	case uiverify.StatusPassed:
		return nil
	case uiverify.StatusPassedWithDeviation:
		if uv.StrictDeviations {
			round.Verdict = "UI verification deviated from upfront plan"
			return &Outcome{
				Kind:        KindNeedsHuman,
				TaskOutcome: task.NeedsHuman,
				Reason:      "UI verification passed with deviations while strict_deviations is enabled: " + scrubVerifyLine(res.Summary),
				WithPatch:   true,
				Patch:       patch,
				Files:       files,
			}
		}
		return nil
	case uiverify.StatusFailed:
		maxFixes := uv.VerifyFixes()
		if v.verifyFixes >= maxFixes {
			round.Verdict = "UI verification failed"
			return &Outcome{
				Kind:        KindNeedsHuman,
				TaskOutcome: task.NeedsHuman,
				Reason:      fmt.Sprintf("UI verification failed after %d fix round(s): %s", v.verifyFixes, scrubVerifyLine(res.Summary)),
				WithPatch:   true,
				Patch:       patch,
				Files:       files,
			}
		}
		v.verifyFixes++
		v.checkFixes = 0
		var stagedShots []string
		if v.StageVerifyFeedback != nil {
			stagedShots = v.StageVerifyFeedback(res)
		}
		round.Verdict = "UI verification failed; retrying"
		return &Outcome{
			Kind:        KindRetry,
			Feedback:    v.buildUIVerifyFeedback(res, stagedShots),
			AgentReason: "fixing failed UI verification criteria",
			FixItems:    buildUIVerifyFixItems(res),
		}
	default:
		round.Verdict = "UI verification unverifiable"
		return &Outcome{
			Kind:        KindNeedsHuman,
			TaskOutcome: task.NeedsHuman,
			Reason:      "UI verification was unverifiable: " + scrubVerifyLine(res.Summary),
			WithPatch:   true,
			Patch:       patch,
			Files:       files,
		}
	}
}

func (v *Validator) checkPostUIVerifyGuards(ctx context.Context, round *task.Round, patch []byte, files []string) *Outcome {
	head, err := v.Repo.HeadSHA(ctx)
	if err != nil {
		round.Verdict = "could not read HEAD after UI verification"
		return &Outcome{Kind: KindFailed, TaskOutcome: task.Failed, FailWithPatch: true, Patch: patch, Files: files, Reason: "read HEAD after UI verification: " + err.Error()}
	}
	if head != v.BaseSHA {
		round.Verdict = "UI verification moved HEAD"
		return &Outcome{Kind: KindNeedsHuman, TaskOutcome: task.NeedsHuman, WithPatch: true, Patch: patch, Files: files, Reason: "UI verification target build moved HEAD from " + shortSHA(v.BaseSHA) + " to " + shortSHA(head)}
	}
	changed, hits, err := v.Baseline.Inspect(ctx)
	if err != nil {
		round.Verdict = "could not inspect working tree after UI verification"
		return &Outcome{Kind: KindFailed, TaskOutcome: task.Failed, FailWithPatch: true, Patch: patch, Files: files, Reason: "inspect working tree after UI verification: " + err.Error()}
	}
	if len(hits) > 0 {
		round.Verdict = "UI verification modified protected paths"
		return &Outcome{Kind: KindNeedsHuman, TaskOutcome: task.NeedsHuman, WithPatch: true, Patch: patch, Files: files, Reason: "UI verification target build changed protected paths: " + ScrubPaths(hits)}
	}
	var mergeBase string
	if v.isMergeSync() {
		mergeBase = v.Task.PR.BaseSHA
	}
	links, err := v.Baseline.DisallowedSymlinks(ctx, changed, mergeBase)
	if err != nil {
		round.Verdict = "could not check symlinks after UI verification"
		return &Outcome{Kind: KindFailed, TaskOutcome: task.Failed, FailWithPatch: true, Patch: patch, Files: files, Reason: "check symlinks after UI verification: " + err.Error()}
	}
	if len(links) > 0 {
		round.Verdict = "UI verification added symlinks"
		return &Outcome{Kind: KindNeedsHuman, TaskOutcome: task.NeedsHuman, WithPatch: true, Patch: patch, Files: files, Reason: "UI verification target build added symlinks: " + strings.Join(links, ", ")}
	}
	after, _, err := v.Repo.Patch(ctx, v.BaseSHA)
	if err != nil {
		round.Verdict = "could not package change after UI verification"
		return &Outcome{Kind: KindFailed, TaskOutcome: task.Failed, FailWithPatch: true, Patch: patch, Files: files, Reason: "package change after UI verification: " + err.Error()}
	}
	if !bytes.Equal(after, patch) {
		round.Verdict = "tree changed during UI verification"
		return &Outcome{Kind: KindNeedsHuman, TaskOutcome: task.NeedsHuman, WithPatch: true, Patch: patch, Files: files, Reason: "the working tree changed during UI verification, so the verified build does not match the patch"}
	}
	return nil
}

func (v *Validator) resolveReviewDeltas() []string {
	if v.Task.Kind != task.KindResolve || v.Task.PR == nil {
		return nil
	}
	var deltas []string
	for _, th := range v.Task.PR.Threads {
		var parts []string
		for _, ask := range th.Asks {
			body := scrubVerifyLine(ask.Body)
			if body != "" {
				parts = append(parts, fmt.Sprintf("%s: %s", scrubVerifyLine(ask.Author), body))
			}
		}
		if len(parts) > 0 {
			deltas = append(deltas, fmt.Sprintf("Thread %s: %s", th.ID, strings.Join(parts, " | ")))
		}
	}
	for _, c := range v.Task.PR.Comments {
		if body := scrubVerifyLine(c.Body); body != "" {
			deltas = append(deltas, fmt.Sprintf("Comment %s (%s): %s", c.ID, scrubVerifyLine(c.Author), body))
		}
	}
	return deltas
}

func (v *Validator) buildUIVerifyFeedback(res uiverify.Result, stagedShots []string) string {
	var body strings.Builder
	fmt.Fprintf(&body, "Status: %s\nSummary: %s\n\nFailed or unverifiable scenarios:\n", res.Status, scrubVerifyLine(res.Summary))
	for _, c := range res.Criteria {
		if c.Status == uiverify.StatusPassed || c.Status == uiverify.StatusPassedWithDeviation {
			continue
		}
		fmt.Fprintf(&body, "- %s [%s]: %s\n", c.ID, c.Status, scrubVerifyLine(c.Observed))
	}
	if len(stagedShots) > 0 {
		body.WriteString("\nRead-only failure screenshots you may inspect with read_file:\n")
		for _, p := range stagedShots {
			fmt.Fprintf(&body, "- %s\n", p)
		}
	}
	if v.ReadVerifyDiagnostics != nil {
		if diag := strings.TrimSpace(v.ReadVerifyDiagnostics()); diag != "" {
			if rules := secretscan.Found(diag); len(rules) > 0 {
				diag = "[REDACTED: " + strings.Join(rules, ",") + "]"
			}
			body.WriteString("\nBrowser & server diagnostics:\n")
			body.WriteString(diag)
			body.WriteByte('\n')
		}
	}
	_, fenced := v.feedback().Fenced("UI-VERIFY-FAILURES", body.String())
	return "Independent UI verification of the running application failed against the upfront Verification Plan. " +
		"Fix the underlying UI or app behavior causing these failures without changing the test harness or weakening checks.\n\n" + fenced
}

func buildUIVerifyFixItems(res uiverify.Result) []task.ProgressItem {
	var items []task.ProgressItem
	for _, c := range res.Criteria {
		if c.Status != uiverify.StatusFailed && c.Status != uiverify.StatusUnverifiable {
			continue
		}
		items = append(items, task.ProgressItem{
			Kind:     "ui-verify",
			Severity: "blocking",
			Where:    c.ID,
			Summary:  task.ClipProgressFirstLine(scrubVerifyLine(c.Observed), task.MaxProgressItemRunes),
		})
	}
	return items
}

func scrubVerifyLine(s string) string {
	s = strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(s, "\r", " "), "\n", " "))
	if s == "" {
		return ""
	}
	if rules := secretscan.Found(s); len(rules) > 0 {
		return "[REDACTED: " + strings.Join(rules, ",") + "]"
	}
	return s
}
