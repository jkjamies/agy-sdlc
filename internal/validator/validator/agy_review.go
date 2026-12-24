package validator

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/agy"
	"github.com/jkjamies/agy-sdlc/internal/platform/coderabbit"
	"github.com/jkjamies/agy-sdlc/internal/platform/gitx"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

// DefaultReviewMaxTokens bounds a single read-only adversarial agy review pass.
const DefaultReviewMaxTokens int64 = 1_000_000

// errReviewNotStarted marks pre-turn rejections (misconfiguration or exhausted
// task budget) so the validator does not consume a review attempt slot.
var errReviewNotStarted = errors.New("adversarial review did not start")

// ReviewAgent runs one headless read-only agy review turn.
type ReviewAgent interface {
	RunTurnOpts(ctx context.Context, dir, prompt, conversationID string, opts agy.TurnOpts) (agy.Run, error)
}

// AgyReviewer adapts a read-only agy ReviewAgent behind validator.Reviewer.
type AgyReviewer struct {
	Agent       ReviewAgent
	Repo        gitx.Repo
	Task        task.Task
	Config      repoconfig.Config
	Fence       func(label string) string
	MaxTokens   func() int64
	MaxDuration func() time.Duration
	OnUsage     func(u agy.Usage)
}

type agyReviewReport struct {
	Summary  string          `json:"summary"`
	Findings []agyRawFinding `json:"findings"`
	SpecGaps []agySpecGap    `json:"spec_gaps"`
	TestGaps []agyTestGap    `json:"test_gaps"`
}

type agyRawFinding struct {
	File         string `json:"file"`
	StartLine    int    `json:"start_line"`
	EndLine      int    `json:"end_line"`
	Severity     string `json:"severity"`
	DiffOrigin   string `json:"diff_origin"`
	Confidence   string `json:"confidence"`
	Title        string `json:"title"`
	Evidence     string `json:"evidence"`
	Comment      string `json:"comment"`
	SuggestedFix string `json:"suggested_fix"`
}

type agySpecGap struct {
	Requirement  string `json:"requirement"`
	Severity     string `json:"severity"`
	Comment      string `json:"comment"`
	SuggestedFix string `json:"suggested_fix"`
}

type agyTestGap struct {
	File         string `json:"file"`
	Severity     string `json:"severity"`
	Title        string `json:"title"`
	Comment      string `json:"comment"`
	SuggestedFix string `json:"suggested_fix"`
}

// ReviewWith satisfies Reviewer for a standard single-pass adversarial review.
func (r *AgyReviewer) ReviewWith(ctx context.Context, dir string, opts coderabbit.ReviewOpts) (coderabbit.Result, error) {
	return r.ReviewPass(ctx, dir, opts, AgyReviewPass{BaseSHA: opts.BaseSHA})
}

// ReviewPass runs one isolated, read-only adversarial agy review turn (either
// an initial review or a post-fix delta audit) and converts its structured JSON
// verdict into a coderabbit.Result + NDJSON event stream.
func (r *AgyReviewer) ReviewPass(ctx context.Context, dir string, opts coderabbit.ReviewOpts, pass AgyReviewPass) (coderabbit.Result, error) {
	if r == nil || r.Agent == nil {
		return coderabbit.Result{}, fmt.Errorf("%w: adversarial agy reviewer is not configured", errReviewNotStarted)
	}
	baseSHA := strings.TrimSpace(pass.BaseSHA)
	if baseSHA == "" {
		baseSHA = strings.TrimSpace(opts.BaseSHA)
	}
	if baseSHA == "" {
		return coderabbit.Result{}, fmt.Errorf("%w: adversarial agy review requires a base commit SHA", errReviewNotStarted)
	}
	pass.BaseSHA = baseSHA

	maxTok := DefaultReviewMaxTokens
	if r.MaxTokens != nil {
		rem := r.MaxTokens()
		if rem <= 0 {
			return coderabbit.Result{}, fmt.Errorf("%w: task token budget exhausted before adversarial review", errReviewNotStarted)
		}
		if rem < maxTok {
			maxTok = rem
		}
	}

	var maxDur time.Duration
	if r.MaxDuration != nil {
		remDur := r.MaxDuration()
		if remDur <= 0 {
			return coderabbit.Result{}, fmt.Errorf("%w: task duration budget exhausted before adversarial review", errReviewNotStarted)
		}
		maxDur = remDur
	}

	pinned := loadPinnedInstructions(ctx, r.Repo, baseSHA, r.Config.InstructionFiles)
	prompt := buildAgyReviewPrompt(r.Task, r.Config, pinned, pass, r.Fence)

	// Always pass an empty conversationID so the adversarial reviewer never
	// shares session history with the coding agent.
	run, err := r.Agent.RunTurnOpts(ctx, dir, prompt, "", agy.TurnOpts{
		MaxTokens:   maxTok,
		MaxDuration: maxDur,
	})
	if r.OnUsage != nil && run.Envelope.Usage != nil {
		r.OnUsage(*run.Envelope.Usage)
	}
	if err != nil {
		return coderabbit.Result{}, err
	}
	if why := reviewRunProblem(run); why != "" {
		return coderabbit.Result{}, errors.New(why)
	}

	rawVerdict := run.Envelope.Response
	if run.Envelope.HasStructuredOutput() {
		rawVerdict = string(run.Envelope.StructuredOutput)
	}
	report, err := parseAgyReview(rawVerdict)
	if err != nil {
		return coderabbit.Result{}, err
	}
	findings := convertAgyFindings(report)
	res := buildAgyReviewResult(findings, report.Summary, run.Denied, opts)
	return res, nil
}

func reviewRunProblem(run agy.Run) string {
	switch {
	case run.Stalled > 0:
		return fmt.Sprintf("adversarial review stalled for %s without output", run.Stalled)
	case run.TimedOut > 0:
		return fmt.Sprintf("adversarial review exceeded %s max duration", run.TimedOut)
	case run.TokenBudgetExceeded:
		return fmt.Sprintf("adversarial review exceeded %d token budget", run.TokenLimit)
	case run.ExitCode != 0:
		if detail := run.Envelope.ErrorDetail(); detail != "" {
			return fmt.Sprintf("adversarial review agy exited %d: %s", run.ExitCode, detail)
		}
		return fmt.Sprintf("adversarial review agy exited %d", run.ExitCode)
	case run.Envelope.Status != "" && run.Envelope.Status != "SUCCESS":
		if detail := run.Envelope.ErrorDetail(); detail != "" {
			return fmt.Sprintf("adversarial review agy status %q: %s", run.Envelope.Status, detail)
		}
		return fmt.Sprintf("adversarial review agy status %q", run.Envelope.Status)
	}
	return ""
}

func scrubEnumValue(raw string) string {
	return Clip(ScrubFindingText(raw), 64)
}

func parseAgyReview(raw string) (agyReviewReport, error) {
	body := extractJSONObject(raw)
	if body == "" {
		return agyReviewReport{}, errors.New("adversarial review produced no JSON verdict")
	}
	var probe map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body), &probe); err != nil {
		return agyReviewReport{}, fmt.Errorf("parse adversarial review JSON: %w", err)
	}
	if _, ok := probe["findings"]; !ok {
		return agyReviewReport{}, errors.New("adversarial review JSON omitted required \"findings\" array")
	}
	if _, ok := probe["summary"]; !ok {
		return agyReviewReport{}, errors.New("adversarial review JSON omitted required \"summary\" field")
	}
	var report agyReviewReport
	dec := json.NewDecoder(strings.NewReader(body))
	if err := dec.Decode(&report); err != nil {
		return agyReviewReport{}, fmt.Errorf("decode adversarial review JSON: %w", err)
	}
	if report.Findings == nil {
		return agyReviewReport{}, errors.New("adversarial review \"findings\" must be a JSON array")
	}
	for i, f := range report.Findings {
		if _, ok := normalizeAgySeverity(f.Severity); !ok {
			return agyReviewReport{}, fmt.Errorf("adversarial review findings[%d] has invalid severity %q", i, scrubEnumValue(f.Severity))
		}
		origin := strings.ToLower(strings.TrimSpace(f.DiffOrigin))
		if origin != "introduced" && origin != "pre_existing" {
			return agyReviewReport{}, fmt.Errorf("adversarial review findings[%d] has invalid diff_origin %q", i, scrubEnumValue(f.DiffOrigin))
		}
		conf := strings.ToLower(strings.TrimSpace(f.Confidence))
		if conf != "high" && conf != "medium" && conf != "low" {
			return agyReviewReport{}, fmt.Errorf("adversarial review findings[%d] has invalid confidence %q", i, scrubEnumValue(f.Confidence))
		}
	}
	for i, g := range report.SpecGaps {
		if _, ok := normalizeAgySeverity(g.Severity); !ok {
			return agyReviewReport{}, fmt.Errorf("adversarial review spec_gaps[%d] has invalid severity %q", i, scrubEnumValue(g.Severity))
		}
	}
	for i, g := range report.TestGaps {
		if _, ok := normalizeAgySeverity(g.Severity); !ok {
			return agyReviewReport{}, fmt.Errorf("adversarial review test_gaps[%d] has invalid severity %q", i, scrubEnumValue(g.Severity))
		}
	}
	return report, nil
}

func extractJSONObject(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, "{") && json.Valid([]byte(s)) {
		return s
	}
	// Accept a fenced ```json ... ``` block when the CLI wraps its answer.
	if start := strings.Index(s, "```"); start >= 0 {
		rest := s[start+3:]
		if nl := strings.IndexByte(rest, '\n'); nl >= 0 {
			rest = rest[nl+1:]
			if end := strings.Index(rest, "```"); end >= 0 {
				candidate := strings.TrimSpace(rest[:end])
				if strings.HasPrefix(candidate, "{") && json.Valid([]byte(candidate)) {
					return candidate
				}
			}
		}
	}
	// Fallback: outermost balanced JSON object when surrounded by brief prose.
	first := strings.IndexByte(s, '{')
	last := strings.LastIndexByte(s, '}')
	if first >= 0 && last > first {
		candidate := strings.TrimSpace(s[first : last+1])
		if json.Valid([]byte(candidate)) {
			return candidate
		}
	}
	return ""
}

func normalizeAgySeverity(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "critical":
		return "critical", true
	case "major":
		return "major", true
	case "minor":
		return "minor", true
	case "nitpick":
		return "nitpick", true
	default:
		return "", false
	}
}

func convertAgyFindings(report agyReviewReport) []coderabbit.Finding {
	out := make([]coderabbit.Finding, 0, len(report.Findings)+len(report.SpecGaps)+len(report.TestGaps))
	for _, f := range report.Findings {
		// Drop unrelated pre-existing issues and speculative low-confidence
		// remarks so the coding agent only fixes verified defects introduced by
		// this change.
		if strings.EqualFold(strings.TrimSpace(f.DiffOrigin), "pre_existing") {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(f.Confidence), "low") {
			continue
		}
		sev, _ := normalizeAgySeverity(f.Severity)
		title := ScrubFindingText(strings.TrimSpace(f.Title))
		comment := ScrubFindingText(strings.TrimSpace(f.Comment))
		evidence := ScrubFindingText(strings.TrimSpace(f.Evidence))
		if title == "" && comment == "" {
			continue
		}
		if evidence != "" && evidence != comment {
			if comment != "" {
				comment = comment + "\n\nEvidence:\n" + evidence
			} else {
				comment = "Evidence:\n" + evidence
			}
		}
		startLine := max(f.StartLine, 0)
		endLine := max(f.EndLine, 0)
		if endLine > 0 && endLine < startLine {
			endLine = startLine
		}
		out = append(out, coderabbit.Finding{
			Severity:            sev,
			FileName:            cleanFindingFileName(f.File),
			Title:               title,
			Comment:             comment,
			CodegenInstructions: ScrubFindingText(strings.TrimSpace(f.SuggestedFix)),
			StartLine:           startLine,
			EndLine:             endLine,
		})
	}
	for _, g := range report.SpecGaps {
		req := ScrubFindingText(strings.TrimSpace(g.Requirement))
		comment := ScrubFindingText(strings.TrimSpace(g.Comment))
		if req == "" && comment == "" {
			continue
		}
		sev, _ := normalizeAgySeverity(g.Severity)
		title := "Spec gap: " + req
		if req == "" {
			title = "Spec gap"
		}
		out = append(out, coderabbit.Finding{
			Severity:            sev,
			Title:               title,
			Comment:             comment,
			CodegenInstructions: ScrubFindingText(strings.TrimSpace(g.SuggestedFix)),
		})
	}
	for _, g := range report.TestGaps {
		title := ScrubFindingText(strings.TrimSpace(g.Title))
		comment := ScrubFindingText(strings.TrimSpace(g.Comment))
		if title == "" && comment == "" {
			continue
		}
		sev, _ := normalizeAgySeverity(g.Severity)
		if title == "" {
			title = "Test gap"
		} else if !strings.HasPrefix(strings.ToLower(title), "test") {
			title = "Test gap: " + title
		}
		out = append(out, coderabbit.Finding{
			Severity:            sev,
			FileName:            cleanFindingFileName(g.File),
			Title:               title,
			Comment:             comment,
			CodegenInstructions: ScrubFindingText(strings.TrimSpace(g.SuggestedFix)),
		})
	}
	return out
}

func cleanFindingFileName(raw string) string {
	s := strings.TrimPrefix(strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/"), "./")
	return ScrubFindingText(s)
}

func buildAgyReviewResult(findings []coderabbit.Finding, summary string, denied []string, opts coderabbit.ReviewOpts) coderabbit.Result {
	var raw bytes.Buffer
	writeLine := func(v any) {
		b, err := json.Marshal(v)
		if err != nil {
			return
		}
		b = append(b, '\n')
		raw.Write(b)
		if opts.Stream != nil {
			_, _ = opts.Stream.Write(b)
		}
	}
	if len(denied) > 0 {
		writeLine(map[string]any{
			"type":     "info",
			"provider": repoconfig.ReviewProviderAgy,
			"message":  "denied tool attempts during read-only review: " + ScrubFindingText(strings.Join(denied, ", ")),
		})
	}
	for i := range findings {
		f := findings[i]
		writeLine(struct {
			Type string `json:"type"`
			coderabbit.Finding
		}{
			Type:    "finding",
			Finding: f,
		})
		if opts.OnEvent != nil {
			fc := f
			opts.OnEvent(coderabbit.Event{Type: "finding", Finding: &fc})
		}
	}
	complete := coderabbit.Complete{
		Status:              "review_completed",
		Outcome:             "completed",
		Message:             ScrubFindingText(strings.TrimSpace(summary)),
		Findings:            len(findings),
		UnreviewedFileCount: 0,
	}
	writeLine(struct {
		Type string `json:"type"`
		coderabbit.Complete
	}{
		Type:     "complete",
		Complete: complete,
	})
	if opts.OnEvent != nil {
		opts.OnEvent(coderabbit.Event{Type: "complete"})
	}
	return coderabbit.Result{
		Raw:      raw.Bytes(),
		ExitCode: 0,
		Findings: findings,
		Complete: &complete,
	}
}

// PassReviewer is optionally implemented by a Reviewer (such as AgyReviewer)
// that accepts structured per-pass diff and prior-finding context.
type PassReviewer interface {
	ReviewPass(ctx context.Context, dir string, opts coderabbit.ReviewOpts, pass AgyReviewPass) (coderabbit.Result, error)
}

func (v *Validator) reviewProviderLabel() string {
	if v.Config.EffectiveReviewProvider() == repoconfig.ReviewProviderAgy {
		return "adversarial agy"
	}
	return "CodeRabbit"
}

func (v *Validator) hasDeclinedPending(pending []NumberedFinding) bool {
	for _, nf := range pending {
		if nf.Finding.IsQuestion() {
			continue
		}
		if _, declined := v.declinedFindings[nf.Finding.Fingerprint()]; declined {
			return true
		}
	}
	return false
}

// runPostFixAudit performs the single bounded post-fix delta audit under
// ReviewProviderAgy. Since agy-reviewed repos do not run GitHub PR
// @coderabbitai review, this independent read-only session inspects both the
// fix-round delta diff (reviewedTreeSHA..treeSHA) and the full diff
// (baseSHA..treeSHA) against the prior findings. If zero blocking issues remain
// it finishes ReadyForPR; if blocking issues remain it holds NeedsHuman with
// the patch rather than looping indefinitely.
func (v *Validator) runPostFixAudit(ctx context.Context, round *task.Round, patch []byte, files []string, treeSHA string) Outcome {
	preDigests := v.preReviewDigests(files)
	var fullDiff, deltaDiff *gitx.ReviewDiff
	if v.StageReviewDiff != nil && treeSHA != "" {
		staged, serr := v.StageReviewDiff(ctx, v.reviewBaseSHA(), treeSHA)
		if ctx.Err() != nil {
			return Outcome{Kind: KindFailed, TaskOutcome: task.Failed, Canceled: true}
		}
		if serr != nil {
			round.Verdict = "post-fix audit diff staging failed"
			reason := "every check passed, but staging the full diff for the adversarial agy post-fix audit failed: " + serr.Error()
			v.unreviewedReason = reason
			return unreviewed(reason, patch, files)
		}
		if len(staged.Chunks) > 0 {
			fullDiff = &staged
		}
	}
	if v.StageReviewDeltaDiff != nil && v.reviewedTreeSHA != "" && treeSHA != "" {
		staged, serr := v.StageReviewDeltaDiff(ctx, v.reviewedTreeSHA, treeSHA)
		if ctx.Err() != nil {
			return Outcome{Kind: KindFailed, TaskOutcome: task.Failed, Canceled: true}
		}
		if serr != nil {
			round.Verdict = "post-fix audit delta diff staging failed"
			reason := "every check passed, but staging the fix-round delta diff for the adversarial agy post-fix audit failed: " + serr.Error()
			v.unreviewedReason = reason
			return unreviewed(reason, patch, files)
		}
		if len(staged.Chunks) > 0 {
			deltaDiff = &staged
		}
	}

	pass := AgyReviewPass{
		BaseSHA:         v.reviewBaseSHA(),
		Files:           files,
		StageDiff:       fullDiff,
		DeltaDiff:       deltaDiff,
		PriorFindings:   v.reviewedFindings,
		DeclinedReasons: v.declinedFindings,
		PostFix:         true,
	}

	logName := fmt.Sprintf("review-%d.ndjson", round.N)
	started := v.now()
	review, err := v.reviewPass(ctx, logName, &pass)
	took := max(v.now().Sub(started).Seconds(), 0)
	v.reviewSeconds += took
	summary := &task.Review{Log: layout.LogsDir + "/" + logName, Seconds: took}
	round.Review = summary
	defer func() { v.updateProgress(true, nil) }()

	if err != nil && ctx.Err() != nil {
		return Outcome{Kind: KindFailed, TaskOutcome: task.Failed, Canceled: true}
	}
	if _, refused := review.RateLimited(); !refused && !review.TransientError() && !errors.Is(err, errReviewNotStarted) {
		v.reviewsUsed++
	}

	moved := "the working tree changed after the checks, while the adversarial agy post-fix audit was trying to run, so nothing covers the change"
	if err != nil {
		round.Verdict = "post-fix audit failed to run"
		if end := v.settled(ctx, round, patch, moved); end != nil {
			return *end
		}
		reason := "every check passed, but the adversarial agy post-fix audit failed to run: " + err.Error()
		v.unreviewedReason = reason
		return unreviewed(reason, patch, files)
	}
	if why := review.Incomplete(); why != "" {
		summary.Incomplete = why
		round.Verdict = "post-fix audit incomplete"
		if end := v.settled(ctx, round, patch, moved); end != nil {
			return *end
		}
		reason := "every check passed, but the adversarial agy post-fix audit didn't finish: " + why
		v.unreviewedReason = reason
		return unreviewed(reason, patch, files)
	}
	v.unreviewedReason = ""
	remainingBlocking := v.classifyPostFixAudit(review)
	summary.Blocking = len(remainingBlocking)
	summary.BySeverity = review.BySeverity()
	summary.Clean = len(remainingBlocking) == 0 && !v.hasBypassedBlocking()

	reviewMoved := "the working tree changed while the adversarial agy post-fix audit was reviewing it, so the audit doesn't cover the change"
	if end := v.settled(ctx, round, patch, reviewMoved); end != nil {
		return *end
	}
	if postDigests := v.preReviewDigests(files); !maps.Equal(preDigests, postDigests) {
		round.Verdict = "tree changed during review"
		return Outcome{Kind: KindNeedsHuman, TaskOutcome: task.NeedsHuman, WithPatch: true, Reason: reviewMoved}
	}
	if len(remainingBlocking) > 0 {
		v.recordActionableFindings(remainingBlocking)
		round.Verdict = fmt.Sprintf("post-fix audit found %d blocking findings", len(remainingBlocking))
		return Outcome{
			Kind:        KindNeedsHuman,
			TaskOutcome: task.NeedsHuman,
			WithPatch:   true,
			Patch:       patch,
			Files:       files,
			Reason:      fmt.Sprintf("every check passed, but the post-fix adversarial agy audit still found %d blocking issue(s)", len(remainingBlocking)),
		}
	}
	v.postFixChecksPassed = true
	return v.finishVerified(ctx, round, patch, files, false)
}

// classifyPostFixAudit counts blocking findings from the independent Pass 2
// audit. Already-escalated needs_person findings stay bypassed (so they still
// hold a draft PR), whereas findings the coding agent merely claimed "invalid"
// are NOT silently suppressed if the independent reviewer re-confirms them.
func (v *Validator) classifyPostFixAudit(review coderabbit.Result) []coderabbit.Finding {
	if v.findingSeverities == nil {
		v.findingSeverities = map[string]string{}
	}
	var blocking []coderabbit.Finding
	for _, f := range review.Findings {
		if f.IsQuestion() {
			continue
		}
		fp := f.Fingerprint()
		fpID := bypassFingerprintID(fp)
		if _, recorded := v.findingSeverities[fp]; !recorded {
			v.findingSeverities[fp] = task.NormalizeSeverity(FindingSeverity(f))
		}
		if _, bypassed := v.bypassedFindings[fpID]; bypassed {
			continue
		}
		if f.IsBlocking(v.Config.Blocking) {
			delete(v.declinedFindings, fp)
			blocking = append(blocking, f)
		}
	}
	return blocking
}
