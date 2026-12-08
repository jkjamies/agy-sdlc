package validator

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/agy"
	"github.com/jkjamies/agy-sdlc/internal/platform/coderabbit"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

// Verifier runs local CodeRabbit CLI Verify on a checkout.
type Verifier interface {
	VerifyWith(ctx context.Context, dir string, opts coderabbit.VerifyOpts) (coderabbit.VerifyResult, error)
}

// NumberedVerifyBug pairs one CodeRabbit Verify runtime bug with its round ID
// (V1, V2, ...).
type NumberedVerifyBug struct {
	ID  string
	Bug coderabbit.VerifyBug
}

// NumberVerifyBugs assigns sequential round IDs (V1, V2, ...) to bugs.
func NumberVerifyBugs(bugs []coderabbit.VerifyBug) []NumberedVerifyBug {
	out := make([]NumberedVerifyBug, 0, len(bugs))
	for i, b := range bugs {
		out = append(out, NumberedVerifyBug{ID: fmt.Sprintf("V%d", i+1), Bug: b})
	}
	return out
}

// FormatNumberedVerifyBugs renders numbered Verify bugs with every untrusted
// field scrubbed before entering the fenced agent prompt.
func FormatNumberedVerifyBugs(bugs []NumberedVerifyBug) string {
	var b strings.Builder
	for _, nb := range bugs {
		bug := nb.Bug
		sev := ScrubFindingText(strings.TrimSpace(bug.Severity))
		if sev == "" {
			sev = "bug"
		}
		title := ScrubFindingText(strings.TrimSpace(bug.Title))
		if title == "" {
			title = "runtime failure"
		}
		fmt.Fprintf(&b, "%s. [%s] %s", nb.ID, sev, title)
		if sc := ScrubFindingText(strings.TrimSpace(bug.Scenario)); sc != "" {
			fmt.Fprintf(&b, " (scenario: %s)", sc)
		}
		b.WriteByte('\n')
		if desc := ScrubFindingText(strings.TrimSpace(bug.Description)); desc != "" {
			fmt.Fprintf(&b, "   Details: %s\n", strings.ReplaceAll(desc, "\n", "\n   "))
		}
		if repro := ScrubFindingText(strings.TrimSpace(bug.Repro)); repro != "" {
			fmt.Fprintf(&b, "   Repro: %s\n", strings.ReplaceAll(repro, "\n", "\n   "))
		}
		if ev := ScrubFindingText(strings.TrimSpace(bug.Evidence)); ev != "" {
			fmt.Fprintf(&b, "   Evidence: %s\n", strings.ReplaceAll(ev, "\n", "\n   "))
		}
		if sug := ScrubFindingText(strings.TrimSpace(bug.Suggestion)); sug != "" {
			fmt.Fprintf(&b, "   %s\n     %s\n", suggestedFixLabel, strings.ReplaceAll(sug, "\n", "\n     "))
		}
	}
	return b.String()
}

// VerifiesUsed returns how many local CodeRabbit CLI Verify runs have executed.
func (v *Validator) VerifiesUsed() int { return v.verifiesUsed }

// VerifySeconds returns the cumulative seconds spent running local CLI Verify.
func (v *Validator) VerifySeconds() float64 { return v.verifySeconds }

// VerifySummary returns a cloned summary of the latest local CLI Verify pass.
func (v *Validator) VerifySummary() *task.VerifySummary { return v.verifySummary.Clone() }

// VerifyPatchDigest returns the SHA-256 hex digest of the patch Verify last evaluated.
func (v *Validator) VerifyPatchDigest() string { return v.verifyPatchDigest }

// RestoreVerifyCheckpoint restores persisted local CLI Verify state from a
// resumed checkpoint. An identical already-passed patch skips re-running Verify,
// while prior unresolved bugs clamp verifiesUsed to at most maxVerifies-1 so a
// resumed fix retains budget for one fresh verification.
func (v *Validator) RestoreVerifyCheckpoint(used int, digest string, summary *task.VerifySummary) {
	maxVerifies := v.Task.Budget.Verifies()
	used = max(used, 0)
	v.verifyPatchDigest = digest
	v.verifySummary = summary.Clone()
	if summary != nil && summary.Status == task.VerifyStatusPassed && digest != "" {
		v.verifiesUsed = used
		return
	}
	if maxVerifies > 0 && used >= maxVerifies {
		used = maxVerifies - 1
	}
	v.verifiesUsed = used
}

func (v *Validator) verifier() Verifier {
	if v.Verifier != nil {
		return v.Verifier
	}
	if ver, ok := v.Reviewer.(Verifier); ok {
		return ver
	}
	return nil
}

func patchDigest(patch []byte) string {
	sum := sha256.Sum256(patch)
	return hex.EncodeToString(sum[:])
}

func (v *Validator) handlePendingVerifyBugs(ctx context.Context, round *task.Round, in RoundInput) (Outcome, bool) {
	if len(v.pendingVerifyBugs) == 0 {
		return Outcome{}, false
	}
	notes := v.applyVerifyBugVerdicts(in.Report.Findings)
	curPatch, _, perr := v.Repo.Patch(ctx, v.BaseSHA)
	if perr != nil {
		round.Verdict = "could not package the change"
		return Outcome{Kind: KindFailed, TaskOutcome: task.Failed, FailCheckpoint: true, Reason: "package the change: " + perr.Error()}, true
	}
	sameTree := v.verifiedPatch != nil && bytes.Equal(curPatch, v.verifiedPatch)
	pending := v.pendingVerifyBugs
	verifiedPatch, verifiedFiles := v.verifiedPatch, v.verifiedFiles
	base := v.verifyBaseOutcome
	v.pendingVerifyBugs, v.verifiedPatch, v.verifiedFiles = nil, nil, nil
	v.verifyBaseOutcome = Outcome{}
	if !sameTree {
		return Outcome{}, false
	}
	var remaining, declined []task.VerifyBugSummary
	for _, nb := range pending {
		fp := nb.Bug.Fingerprint()
		item := bugSummaryFrom(nb.Bug, notes[nb.ID])
		if reason, ok := v.declinedVerifyBugs[fp]; ok {
			item.Note = reason
			declined = append(declined, item)
			continue
		}
		remaining = append(remaining, item)
	}
	if v.verifySummary == nil {
		v.verifySummary = &task.VerifySummary{}
	}
	v.verifySummary.DeclinedBugs = declined
	v.verifyPatchDigest = patchDigest(verifiedPatch)
	if len(remaining) == 0 {
		v.verifySummary.Status = task.VerifyStatusPassed
		v.verifySummary.Bugs = nil
		v.verifySummary.Reason = "all reported Verify findings were declined as invalid with no code changes"
		round.Verdict = "verify findings declined"
		return base, true
	}
	v.verifySummary.Status = task.VerifyStatusBugs
	v.verifySummary.Bugs = remaining
	v.verifySummary.Reason = fmt.Sprintf("%d Verify bug(s) left unresolved after triage", len(remaining))
	if len(in.Denied) > 0 {
		round.Verdict = "no change"
		return Outcome{
			Kind:          KindFailed,
			TaskOutcome:   task.Failed,
			FailWithPatch: true,
			Reason:        "agy denied " + strings.Join(in.Denied, ", ") + " and nothing changed",
			Patch:         verifiedPatch,
			Files:         verifiedFiles,
		}, true
	}
	if v.Task.NoPR {
		round.Verdict = "verify bugs need a person"
		return Outcome{
			Kind:        KindNeedsHuman,
			TaskOutcome: task.NeedsHuman,
			Reason:      "every check passed, but CodeRabbit Verify reported unresolved runtime bugs",
			WithPatch:   true,
			Patch:       verifiedPatch,
			Files:       verifiedFiles,
		}, true
	}
	round.Verdict = "verify bugs for owner review"
	return base, true
}

func (v *Validator) applyVerifyBugVerdicts(reports []agy.ThreadReport) map[string]string {
	notes := make(map[string]string, len(reports))
	if len(reports) == 0 {
		return notes
	}
	byID := make(map[string]agy.ThreadReport, len(reports))
	for _, rep := range reports {
		byID[strings.TrimSpace(rep.ID)] = rep
	}
	for _, nb := range v.pendingVerifyBugs {
		ans, ok := byID[nb.ID]
		if !ok {
			continue
		}
		note := Clip(ScrubFindingText(strings.TrimSpace(ans.Note)), 300)
		if note != "" {
			notes[nb.ID] = note
		}
		if ans.Verdict == task.VerdictInvalid && note != "" {
			if v.declinedVerifyBugs == nil {
				v.declinedVerifyBugs = map[string]string{}
			}
			v.declinedVerifyBugs[nb.Bug.Fingerprint()] = note
		}
	}
	return notes
}

func (v *Validator) runVerifyGate(ctx context.Context, round *task.Round, base Outcome) Outcome {
	if base.Kind != KindPass || v.Task.Kind != task.KindNew || !v.Config.CodeRabbitVerify || len(base.Patch) == 0 {
		return base
	}
	maxVerifies := v.Task.Budget.Verifies()
	if maxVerifies <= 0 || v.verifier() == nil {
		return base
	}
	curDigest := patchDigest(base.Patch)
	if v.verifySummary != nil && v.verifySummary.Status == task.VerifyStatusPassed && v.verifyPatchDigest == curDigest {
		return base
	}
	if v.verifiesUsed >= maxVerifies {
		if v.verifyPatchDigest != "" && v.verifyPatchDigest != curDigest {
			v.verifySummary = nil
			v.verifyPatchDigest = ""
		}
		return base
	}
	rem := v.Task.Budget.Duration() - v.now().Sub(v.StartedAt)
	if rem <= 0 {
		v.verifySummary = &task.VerifySummary{
			Status: task.VerifyStatusTimeout,
			Reason: "task time budget exhausted before CodeRabbit Verify",
		}
		v.verifyPatchDigest = curDigest
		return base
	}
	attempt := v.verifiesUsed + 1
	logName := fmt.Sprintf("verify-%d.ndjson", attempt)
	started := v.now()
	res, err := v.runVerify(ctx, logName, attempt, rem)
	if _, limited := res.RateLimited(); !limited {
		v.verifiesUsed++
	}
	took := max(v.now().Sub(started).Seconds(), 0)
	v.verifySeconds += took
	defer func() { v.updateProgress(true, nil) }()

	moved := "the working tree changed while CodeRabbit Verify was running, so verification doesn't cover the change"
	if end := v.settled(ctx, round, base.Patch, moved); end != nil {
		return *end
	}
	logRel := layout.LogsDir + "/" + logName
	if err != nil {
		status := task.VerifyStatusIncomplete
		if ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded) {
			status = task.VerifyStatusTimeout
		}
		v.verifySummary = &task.VerifySummary{
			Status: status,
			Reason: Clip(ScrubFindingText("CodeRabbit Verify failed to run: "+err.Error()), 400),
			Log:    logRel,
		}
		v.verifyPatchDigest = curDigest
		return base
	}
	if why := res.Incomplete(); why != "" {
		v.verifySummary = verifySummaryFrom(res, mapVerifyErrorStatus(res.ErrorKind()), why, logRel, nil, nil)
		v.verifyPatchDigest = curDigest
		return base
	}
	if res.Skipped() {
		reason := ""
		if res.Complete != nil {
			reason = res.Complete.Message
		}
		v.verifySummary = verifySummaryFrom(res, task.VerifyStatusSkipped, reason, logRel, nil, nil)
		v.verifyPatchDigest = curDigest
		return base
	}
	if res.Blocked() {
		v.verifySummary = verifySummaryFrom(res, task.VerifyStatusBlocked, res.Summary, logRel, nil, nil)
		v.verifyPatchDigest = curDigest
		return base
	}
	if !res.HasBugs() {
		v.verifySummary = verifySummaryFrom(res, task.VerifyStatusPassed, res.Summary, logRel, nil, nil)
		v.verifyPatchDigest = curDigest
		return base
	}
	var activeBugs []coderabbit.VerifyBug
	var declined []task.VerifyBugSummary
	for _, b := range res.Bugs {
		if note, ok := v.declinedVerifyBugs[b.Fingerprint()]; ok {
			declined = append(declined, bugSummaryFrom(b, note))
			continue
		}
		activeBugs = append(activeBugs, b)
	}
	if len(activeBugs) == 0 {
		v.verifySummary = verifySummaryFrom(res, task.VerifyStatusPassed, "all reported Verify findings were previously declined", logRel, nil, declined)
		v.verifyPatchDigest = curDigest
		return base
	}
	bugSummaries := make([]task.VerifyBugSummary, 0, len(activeBugs))
	for _, b := range activeBugs {
		bugSummaries = append(bugSummaries, bugSummaryFrom(b, ""))
	}
	v.verifySummary = verifySummaryFrom(res, task.VerifyStatusBugs, res.Summary, logRel, bugSummaries, declined)
	v.verifyPatchDigest = curDigest
	if v.verifiesUsed < maxVerifies {
		numbered := NumberVerifyBugs(activeBugs)
		v.pendingVerifyBugs = numbered
		v.verifiedPatch, v.verifiedFiles = base.Patch, base.Files
		v.verifyBaseOutcome = base
		v.verifyFixActive = true
		v.checkFixes = 0
		round.Verdict = fmt.Sprintf("%d verify bug(s)", len(numbered))
		return Outcome{
			Kind:        KindRetry,
			Feedback:    v.feedback().Verify(numbered),
			AgentReason: fmt.Sprintf("fixing %d Verify bug(s)", len(numbered)),
			FixItems:    buildVerifyFixItems(numbered),
		}
	}
	if v.Task.NoPR {
		round.Verdict = "verify bugs need a person"
		return Outcome{
			Kind:        KindNeedsHuman,
			TaskOutcome: task.NeedsHuman,
			Reason:      "every check passed, but CodeRabbit Verify reported unresolved runtime bugs",
			WithPatch:   true,
			Patch:       base.Patch,
			Files:       base.Files,
		}
	}
	round.Verdict = "verify bugs for owner review"
	return base
}

func (v *Validator) runVerify(ctx context.Context, logName string, attempt int, timeout time.Duration) (coderabbit.VerifyResult, error) {
	var fileWriter io.Writer
	if v.OpenLog != nil {
		if vf, ferr := v.OpenLog(logName); ferr == nil {
			fileWriter = vf
			defer vf.Close()
		}
	}
	sw := &reviewStreamWriter{w: fileWriter}
	v.updateProgress(true, func(p *task.Progress) {
		p.Stage = task.StageVerify
		p.VerifyAttempt = attempt
		p.VerifyPhase = "preparing"
		p.VerifyMessage = ""
		p.Addressing = nil
		p.RateLimitWait = ""
		p.ActiveLog = layout.LogsDir + "/" + logName
	})
	opts := coderabbit.VerifyOpts{
		BaseSHA: v.reviewBaseSHA(),
		Timeout: timeout,
		Env:     v.Repo.Env(),
		Stream:  sw,
		OnEvent: func(ev coderabbit.VerifyEvent) {
			if v.OnVerifyEvent != nil {
				v.OnVerifyEvent(ev)
			}
		},
	}
	res, err := v.verifier().VerifyWith(ctx, v.Checkout, opts)
	if sw.wrote {
		_ = sw.Flush()
	} else if len(res.Raw) > 0 && fileWriter != nil {
		_, _ = sw.Write(res.Raw)
		_ = sw.Flush()
	}
	return res, err
}

func mapVerifyErrorStatus(kind string) string {
	switch kind {
	case "unconfigured":
		return task.VerifyStatusUnconfigured
	case "out_of_credits":
		return task.VerifyStatusOutOfCredits
	case "rate_limit":
		return task.VerifyStatusRateLimited
	case "timeout":
		return task.VerifyStatusTimeout
	default:
		return task.VerifyStatusIncomplete
	}
}

func bugSummaryFrom(b coderabbit.VerifyBug, note string) task.VerifyBugSummary {
	title := strings.TrimSpace(b.Title)
	if title == "" {
		title = strings.TrimSpace(b.Description)
	}
	detail := strings.TrimSpace(b.Description)
	if detail == title {
		detail = strings.TrimSpace(b.Repro)
	}
	return task.VerifyBugSummary{
		Scenario: Clip(ScrubFindingText(strings.TrimSpace(b.Scenario)), 120),
		Severity: Clip(ScrubFindingText(strings.TrimSpace(b.Severity)), 32),
		Title:    Clip(ScrubFindingText(title), 240),
		Detail:   Clip(ScrubFindingText(detail), 400),
		Note:     Clip(ScrubFindingText(strings.TrimSpace(note)), 300),
	}
}

func verifySummaryFrom(res coderabbit.VerifyResult, status, reason, logRel string, bugs, declined []task.VerifyBugSummary) *task.VerifySummary {
	out := &task.VerifySummary{
		Status:           status,
		RunID:            Clip(ScrubFindingText(strings.TrimSpace(res.RunID)), 128),
		ReportURL:        coderabbit.ValidateVerifyURL(res.ReportURL),
		Summary:          Clip(ScrubFindingText(strings.TrimSpace(res.Summary)), 400),
		Reason:           Clip(ScrubFindingText(strings.TrimSpace(reason)), 400),
		Log:              logRel,
		ScenariosTotal:   res.ScenariosTotal,
		ScenariosPassed:  res.ScenariosPassed,
		ScenariosFailed:  res.ScenariosFailed,
		ScenariosBlocked: res.ScenariosBlocked,
		Bugs:             bugs,
		DeclinedBugs:     declined,
	}
	for _, bl := range res.Blockers {
		if len(out.Blockers) >= 20 {
			break
		}
		out.Blockers = append(out.Blockers, task.VerifyBlockerSummary{
			Scenario: Clip(ScrubFindingText(strings.TrimSpace(bl.Scenario)), 120),
			Title:    Clip(ScrubFindingText(strings.TrimSpace(bl.Title)), 240),
			Reason:   Clip(ScrubFindingText(strings.TrimSpace(bl.Reason)), 400),
		})
	}
	return out
}

func buildVerifyFixItems(bugs []NumberedVerifyBug) []task.ProgressItem {
	items := make([]task.ProgressItem, 0, min(len(bugs), task.MaxProgressAddressing))
	for _, nb := range bugs {
		if len(items) >= task.MaxProgressAddressing {
			break
		}
		where := ScrubFindingText(strings.TrimSpace(nb.Bug.Scenario))
		if where == "" {
			where = nb.ID
		}
		summary := strings.TrimSpace(nb.Bug.Title)
		if summary == "" {
			summary = strings.TrimSpace(nb.Bug.Description)
		}
		items = append(items, task.ProgressItem{
			Kind:     "verify",
			Severity: task.ClipProgressLine(ScrubFindingText(strings.TrimSpace(nb.Bug.Severity)), 32),
			Where:    task.ClipProgressLine(where, task.MaxProgressItemRunes),
			Summary:  task.ClipProgressFirstLine(ScrubFindingText(summary), task.MaxProgressItemRunes),
		})
	}
	return items
}
