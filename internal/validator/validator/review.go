package validator

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jkjamies/agy-sdlc/internal/platform/agy"
	"github.com/jkjamies/agy-sdlc/internal/platform/coderabbit"
	"github.com/jkjamies/agy-sdlc/internal/platform/gitx"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

func (v *Validator) runReviewGate(ctx context.Context, round *task.Round, patch []byte, files []string, treeSHA string) Outcome {
	provider := v.Config.EffectiveReviewProvider()
	if v.reviewsUsed >= 1 {
		if v.unreviewedReason != "" {
			round.Verdict = "checks passed (review unverified)"
			return unreviewed(v.unreviewedReason, patch, files)
		}
		if len(v.reviewedPatch) > 0 && bytes.Equal(patch, v.reviewedPatch) {
			v.fixedFindings = nil
			if v.pendingSettled(v.reviewedFindings) {
				if provider == repoconfig.ReviewProviderAgy && !v.postFixAudited && v.hasDeclinedPending(v.reviewedFindings) {
					v.postFixAudited = true
					return v.runPostFixAudit(ctx, round, patch, files, treeSHA)
				}
				return v.finishVerified(ctx, round, patch, files, true)
			}
			round.Verdict = "findings left unaddressed"
			return Outcome{
				Kind:        KindNeedsHuman,
				TaskOutcome: task.NeedsHuman,
				WithPatch:   true,
				Patch:       patch,
				Files:       files,
				Reason:      "the agent reverted its post-review changes back to the pre-review tree",
			}
		}
		if provider == repoconfig.ReviewProviderAgy && !v.postFixAudited {
			v.postFixAudited = true
			return v.runPostFixAudit(ctx, round, patch, files, treeSHA)
		}
		v.postFixChecksPassed = true
		return v.finishVerified(ctx, round, patch, files, false)
	}

	preDigests := v.preReviewDigests(files)
	var preStagedDiff *gitx.ReviewDiff
	var pass *AgyReviewPass
	if provider == repoconfig.ReviewProviderAgy {
		if v.StageReviewDiff != nil && treeSHA != "" {
			stagedDiff, serr := v.StageReviewDiff(ctx, v.reviewBaseSHA(), treeSHA)
			if ctx.Err() != nil {
				return Outcome{Kind: KindFailed, TaskOutcome: task.Failed, Canceled: true}
			}
			if serr != nil {
				round.Verdict = "review diff staging failed"
				reason := "every check passed, but staging the diff for adversarial agy review failed: " + serr.Error()
				v.unreviewedReason = reason
				return unreviewed(reason, patch, files)
			}
			if len(stagedDiff.Chunks) > 0 {
				preStagedDiff = &stagedDiff
			}
		}
		pass = &AgyReviewPass{
			BaseSHA:   v.reviewBaseSHA(),
			Files:     files,
			StageDiff: preStagedDiff,
		}
	}

	logName := fmt.Sprintf("review-%d.ndjson", round.N)
	started := v.now()
	review, err := v.reviewPass(ctx, logName, pass)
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

	label := v.reviewProviderLabel()
	moved := "the working tree changed after the checks, while the " + label + " review was trying to run, so nothing covers the change"
	if err != nil {
		round.Verdict = "review failed to run"
		if end := v.settled(ctx, round, patch, moved); end != nil {
			return *end
		}
		reason := "every check passed, but the " + label + " review failed to run: " + err.Error()
		v.unreviewedReason = reason
		return unreviewed(reason, patch, files)
	}
	if why := review.Incomplete(); why != "" {
		summary.Incomplete = why
		round.Verdict = "review incomplete"
		if end := v.settled(ctx, round, patch, moved); end != nil {
			return *end
		}
		reason := "every check passed, but the " + label + " review didn't finish: " + why
		v.unreviewedReason = reason
		return unreviewed(reason, patch, files)
	}
	v.unreviewedReason = ""
	activeBlocking, activeMinors := v.classifyReview(review)
	summary.Blocking = len(activeBlocking)
	summary.BySeverity = review.BySeverity()
	minorThreshold := v.Task.Budget.Minors()
	shouldFix := len(activeBlocking) > 0 || (minorThreshold > 0 && len(activeMinors) >= minorThreshold)
	summary.Clean = !shouldFix && !v.hasBypassedBlocking()

	reviewMoved := "the working tree changed while " + label + " was reviewing it, so the review doesn't cover the change"
	if end := v.settled(ctx, round, patch, reviewMoved); end != nil {
		return *end
	}
	if postDigests := v.preReviewDigests(files); !maps.Equal(preDigests, postDigests) {
		round.Verdict = "tree changed during review"
		return Outcome{Kind: KindNeedsHuman, TaskOutcome: task.NeedsHuman, WithPatch: true, Reason: reviewMoved}
	}
	v.reviewedTreeSHA = treeSHA
	if !shouldFix {
		return v.finishVerified(ctx, round, patch, files, false)
	}
	var toFix, fixBlocking, fixMinors []coderabbit.Finding
	agentReason := fmt.Sprintf("fixing %d minor finding(s)", len(activeMinors))
	if len(activeBlocking) > 0 {
		toFix = activeBlocking
		fixBlocking = activeBlocking
		agentReason = fmt.Sprintf("fixing %d blocking finding(s)", len(activeBlocking))
	} else {
		toFix = activeMinors
		fixMinors = activeMinors
	}
	v.recordActionableFindings(toFix)
	round.Verdict = reviewVerdict(len(fixBlocking), len(fixMinors))
	v.checkFixes = 0
	reviewDiff := preStagedDiff
	if reviewDiff == nil && v.StageReviewDiff != nil && treeSHA != "" {
		stagedDiff, serr := v.StageReviewDiff(ctx, v.reviewBaseSHA(), treeSHA)
		if ctx.Err() != nil {
			return Outcome{Kind: KindFailed, TaskOutcome: task.Failed, Canceled: true}
		}
		if serr == nil && len(stagedDiff.Chunks) > 0 {
			reviewDiff = &stagedDiff
		}
	}
	numbered := NumberFindings(toFix)
	v.verifiedPatch, v.verifiedFiles, v.pendingFindings = patch, files, numbered
	v.reviewedPatch, v.reviewedTreeSHA, v.reviewedFindings = patch, treeSHA, numbered
	return Outcome{
		Kind:        KindRetry,
		Feedback:    v.feedback().ReviewWithDiff(numbered, reviewDiff),
		AgentReason: agentReason,
		FixItems:    buildFixItems(fixBlocking, fixMinors),
	}
}

func buildFixItems(blocking, minors []coderabbit.Finding) []task.ProgressItem {
	if len(blocking) == 0 && len(minors) == 0 {
		return nil
	}
	items := make([]task.ProgressItem, 0, min(len(blocking)+len(minors), task.MaxProgressAddressing))
	detailBudget := task.MaxProgressDetailTotalRunes
	appendKind := func(kind string, findings []coderabbit.Finding) bool {
		for _, f := range findings {
			if len(items) >= task.MaxProgressAddressing {
				return false
			}
			items = append(items, progressItemFromFindingWithBudget(kind, f, &detailBudget))
		}
		return true
	}
	if appendKind("blocking", blocking) {
		appendKind("minor", minors)
	}
	return items
}

func progressItemFromFinding(kind string, f coderabbit.Finding) task.ProgressItem {
	budget := task.MaxProgressDetailRunes
	return progressItemFromFindingWithBudget(kind, f, &budget)
}

func progressItemFromFindingWithBudget(kind string, f coderabbit.Finding, detailBudget *int) task.ProgressItem {
	rawFile := strings.TrimPrefix(strings.ReplaceAll(strings.TrimSpace(f.FileName), "\\", "/"), "./")
	file := ScrubFindingText(rawFile)
	where := file
	if where != "" && where != "[credential withheld]" && f.StartLine > 0 {
		where = fmt.Sprintf("%s:%d", where, f.StartLine)
	}
	title := ScrubFindingText(strings.TrimSpace(f.Title))
	comment := ScrubFindingText(strings.TrimSpace(f.Comment))
	hint := ScrubFindingText(strings.TrimSpace(f.CodegenInstructions))
	rawSummary := title
	if rawSummary == "" {
		rawSummary = comment
	}
	if rawSummary == "" {
		rawSummary = hint
	}
	summary := task.ClipProgressFirstLine(rawSummary, task.MaxProgressItemRunes)
	rawDetail := findingRawDetail(title, comment, hint, summary)
	detail := clipAddressingDetail(rawDetail, summary, detailBudget)
	return task.ProgressItem{
		Kind:     kind,
		Severity: task.ClipProgressLine(ScrubFindingText(FindingSeverity(f)), 32),
		Where:    task.ClipProgressLine(where, task.MaxProgressItemRunes),
		Summary:  summary,
		Detail:   detail,
	}
}

func findingRawDetail(title, comment, hint, summary string) string {
	var body string
	switch {
	case comment != "" && hint != "" && hint != comment && !(comment == "[credential withheld]" && hint == "[credential withheld]"):
		body = ScrubFindingText(comment + "\n\nSuggested fix:\n" + hint)
	case comment != "":
		body = comment
	case hint != "":
		body = hint
	default:
		return title
	}
	if title != "" && title != "[credential withheld]" && title != body {
		normTitle := task.ClipProgressDetail(title, task.MaxProgressDetailRunes)
		if strings.Contains(normTitle, "\n") || task.ClipProgressLine(normTitle, utf8.RuneCountInString(normTitle)) != summary {
			if body != "[credential withheld]" {
				return ScrubFindingText(title + "\n\n" + body)
			}
			return title
		}
	}
	return body
}

func clipAddressingDetail(raw, summary string, budget *int) string {
	if raw == "" || raw == "[credential withheld]" || budget == nil || *budget <= 0 {
		return ""
	}
	norm := task.ClipProgressDetail(raw, task.MaxProgressDetailRunes)
	if norm == "" {
		return ""
	}
	hasMore := strings.Contains(norm, "\n") || task.ClipProgressLine(norm, utf8.RuneCountInString(norm)) != summary
	if !hasMore {
		return ""
	}
	limit := min(task.MaxProgressDetailRunes, *budget)
	if !strings.Contains(norm, "\n") && utf8.RuneCountInString(norm) > task.MaxProgressItemRunes && limit <= task.MaxProgressItemRunes && strings.HasPrefix(norm, strings.TrimSuffix(summary, "…")) {
		return ""
	}
	clipped := task.ClipProgressDetail(norm, limit)
	*budget -= utf8.RuneCountInString(clipped)
	return clipped
}

func reviewVerdict(blocking, minors int) string {
	if blocking > 0 {
		return fmt.Sprintf("%d blocking findings", blocking)
	}
	return fmt.Sprintf("%d minor findings", minors)
}

func (v *Validator) applyFindingVerdicts(reports []agy.ThreadReport) {
	if len(reports) == 0 {
		return
	}
	byID := make(map[string]agy.ThreadReport, len(reports))
	for _, rep := range reports {
		byID[strings.TrimSpace(rep.ID)] = rep
	}
	for _, nf := range v.pendingFindings {
		ans, ok := byID[nf.ID]
		if !ok {
			continue
		}
		note := ScrubFindingText(strings.TrimSpace(ans.Note))
		fp := nf.Finding.Fingerprint()
		switch ans.Verdict {
		case task.VerdictFixed:
			if v.fixedFindings == nil {
				v.fixedFindings = map[string]bool{}
			}
			v.fixedFindings[fp] = true
		case task.VerdictInvalid:
			if note == "" {
				continue
			}
			if v.declinedFindings == nil {
				v.declinedFindings = map[string]string{}
			}
			v.declinedFindings[fp] = note
		case task.VerdictNeedsPerson:
			if note == "" {
				note = "the agent marked this finding needs_person without a note"
			}
			v.recordBypass(nf.Finding, task.BypassNeedsPerson, note)
		}
	}
}

func (v *Validator) escalateUnansweredFindings(pending []NumberedFinding) {
	for _, nf := range pending {
		if nf.Finding.IsQuestion() {
			continue
		}
		fp := nf.Finding.Fingerprint()
		if v.fixedFindings[fp] || v.declinedFindings[fp] != "" {
			continue
		}
		if _, bypassed := v.bypassedFindings[bypassFingerprintID(fp)]; bypassed {
			continue
		}
		v.recordBypass(nf.Finding, task.BypassNeedsPerson, "the agent did not report a valid verdict for this finding")
	}
}

func (v *Validator) pendingSettled(pending []NumberedFinding) bool {
	var remBlocking, remMinors int
	for _, nf := range pending {
		if nf.Finding.IsQuestion() {
			continue
		}
		fp := nf.Finding.Fingerprint()
		if _, declined := v.declinedFindings[fp]; declined {
			continue
		}
		if _, bypassed := v.bypassedFindings[bypassFingerprintID(fp)]; bypassed {
			continue
		}
		if nf.Finding.IsBlocking(v.Config.Blocking) {
			remBlocking++
		} else if nf.Finding.IsMinor() {
			remMinors++
		}
	}
	minorThreshold := v.Task.Budget.Minors()
	return remBlocking == 0 && (minorThreshold == 0 || remMinors < minorThreshold)
}

func (v *Validator) classifyReview(review coderabbit.Result) (blocking, minors []coderabbit.Finding) {
	if v.findingSeverities == nil {
		v.findingSeverities = map[string]string{}
	}
	for _, f := range review.Findings {
		if f.IsQuestion() {
			continue
		}
		fp := f.Fingerprint()
		fpID := bypassFingerprintID(fp)
		if _, declined := v.declinedFindings[fp]; declined {
			continue
		}
		if _, recorded := v.findingSeverities[fp]; !recorded {
			v.findingSeverities[fp] = task.NormalizeSeverity(FindingSeverity(f))
		}
		if _, bypassed := v.bypassedFindings[fpID]; bypassed {
			continue
		}
		if f.IsBlocking(v.Config.Blocking) {
			blocking = append(blocking, f)
		} else if f.IsMinor() {
			minors = append(minors, f)
		}
	}
	return blocking, minors
}

func (v *Validator) recordActionableFindings(findings []coderabbit.Finding) {
	if len(findings) == 0 {
		return
	}
	if v.actionableFindings == nil {
		v.actionableFindings = map[string]bool{}
	}
	for _, f := range findings {
		v.actionableFindings[f.Fingerprint()] = true
	}
}

func (v *Validator) buildReviewStats() *task.ReviewStats {
	if v.reviewsUsed == 0 && len(v.findingSeverities) == 0 {
		return nil
	}
	stats := task.ReviewStats{CLIReviews: v.reviewsUsed}
	for fp, sev := range v.findingSeverities {
		stats.AddSeverity(sev, 1)
		_, bypassed := v.bypassedFindings[bypassFingerprintID(fp)]
		switch {
		case v.declinedFindings[fp] != "":
			stats.Rejected++
		case bypassed:
			stats.Escalated++
		case v.fixedFindings[fp] && v.postFixChecksPassed:
			stats.Accepted++
		case (v.fixedFindings[fp] || v.actionableFindings[fp]) && !v.postFixChecksPassed:
			stats.Escalated++
		default:
			stats.Rejected++
		}
	}
	return &stats
}

// RestoreCheckpoint restores persisted bypassed findings from a resumed
// checkpoint.
func (v *Validator) RestoreCheckpoint(bypassed []task.BypassedFinding) {
	if len(bypassed) == 0 {
		return
	}
	if v.bypassedFindings == nil {
		v.bypassedFindings = make(map[string]task.BypassedFinding, len(bypassed))
	}
	for _, bf := range bypassed {
		fpID := bf.FingerprintID
		if !isValidFingerprintID(fpID) {
			continue
		}
		bf.Severity = ScrubFindingText(bf.Severity)
		bf.File = ScrubFindingText(bf.File)
		bf.Title = Clip(ScrubFindingText(bf.Title), 240)
		bf.Reason = ScrubFindingText(bf.Reason)
		bf.Note = Clip(ScrubFindingText(bf.Note), 400)
		bf.FingerprintID = fpID
		if _, exists := v.bypassedFindings[fpID]; !exists {
			v.bypassedOrder = append(v.bypassedOrder, fpID)
		}
		v.bypassedFindings[fpID] = bf
	}
}

type digestTarget struct {
	key      string
	diskPath string
}

func (v *Validator) preReviewDigests(files []string) map[string]string {
	seenDisk := map[string]bool{}
	var targets []digestTarget
	for _, raw := range files {
		norm := coderabbit.NormalizedPath(raw)
		if norm == "" || seenDisk[raw] {
			continue
		}
		seenDisk[raw] = true
		targets = append(targets, digestTarget{key: norm, diskPath: raw})
	}
	return snapshotReviewedTargets(v.Checkout, targets)
}

func snapshotReviewedTargets(checkout string, targets []digestTarget) map[string]string {
	if len(targets) == 0 || checkout == "" {
		return nil
	}
	root, err := os.OpenRoot(checkout)
	if err != nil {
		return nil
	}
	defer root.Close()
	out := make(map[string]string, len(targets))
	ownerDisk := make(map[string]string, len(targets))
	ambiguous := map[string]bool{}
	for _, tg := range targets {
		if ambiguous[tg.key] {
			continue
		}
		if prevDisk, ok := ownerDisk[tg.key]; ok && prevDisk != tg.diskPath {
			ambiguous[tg.key] = true
			delete(out, tg.key)
			continue
		}
		ownerDisk[tg.key] = tg.diskPath
		if d := snapshotFileDigest(root, tg.diskPath); d != "" {
			out[tg.key] = d
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func snapshotFileDigest(root *os.Root, rel string) string {
	info, err := root.Lstat(rel)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "missing"
		}
		return ""
	}
	if !info.Mode().IsRegular() {
		return "mode:" + info.Mode().String()
	}
	f, err := openVerifiedRegular(root, rel, info)
	if err != nil {
		return ""
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return ""
	}
	return fmt.Sprintf("%s:%x", info.Mode().Perm(), h.Sum(nil))
}

func bypassFingerprintID(fp string) string {
	sum := sha256.Sum256([]byte(fp))
	return "sha256:" + hex.EncodeToString(sum[:])
}

func isValidFingerprintID(id string) bool {
	hexPart, ok := strings.CutPrefix(id, "sha256:")
	if !ok || len(hexPart) != sha256.Size*2 {
		return false
	}
	for i := 0; i < len(hexPart); i++ {
		c := hexPart[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func (v *Validator) recordBypass(f coderabbit.Finding, reason, note string) {
	if v.bypassedFindings == nil {
		v.bypassedFindings = map[string]task.BypassedFinding{}
	}
	fpID := bypassFingerprintID(f.Fingerprint())
	if _, exists := v.bypassedFindings[fpID]; !exists {
		v.bypassedOrder = append(v.bypassedOrder, fpID)
	}
	title := strings.TrimSpace(f.Title)
	if title == "" {
		title = strings.TrimSpace(f.Comment)
	}
	title = Clip(ScrubFindingText(title), 240)
	file := ScrubFindingText(strings.TrimPrefix(strings.ReplaceAll(strings.TrimSpace(f.FileName), "\\", "/"), "./"))
	sev := FindingSeverity(f)
	blocking := f.IsBlocking(v.Config.Blocking)
	v.bypassedFindings[fpID] = task.BypassedFinding{
		FingerprintID: fpID,
		Severity:      sev,
		File:          file,
		StartLine:     f.StartLine,
		EndLine:       f.EndLine,
		Title:         title,
		Reason:        reason,
		Note:          Clip(ScrubFindingText(note), 400),
		Blocking:      blocking,
	}
}

// FindingSeverity returns the normalized severity label of f, defaulting to
// "unknown".
func FindingSeverity(f coderabbit.Finding) string {
	if sev := f.NormalizedSeverity(); sev != "" {
		return sev
	}
	return "unknown"
}

// ScrubFindingText withholds finding text if it matches any credential rule,
// scanning the raw text as well as unclipped single-line and multiline
// normalized copies with invalid UTF-8, control, and format runes removed so
// hidden characters cannot split a secret before clipping.
func ScrubFindingText(s string) string {
	if s == "" {
		return ""
	}
	if len(secretscan.Found(s)) > 0 {
		return "[credential withheld]"
	}
	clean := strings.ToValidUTF8(s, "")
	n := utf8.RuneCountInString(clean)
	if len(secretscan.Found(task.ClipProgressLine(clean, n))) > 0 {
		return "[credential withheld]"
	}
	if len(secretscan.Found(task.ClipProgressDetail(clean, n))) > 0 {
		return "[credential withheld]"
	}
	return s
}

func (v *Validator) hasBypassedBlocking() bool {
	for _, b := range v.bypassedFindings {
		if b.Blocking {
			return true
		}
	}
	return false
}

func (v *Validator) collectBypassed() []task.BypassedFinding {
	if len(v.bypassedOrder) == 0 {
		return nil
	}
	out := make([]task.BypassedFinding, 0, len(v.bypassedOrder))
	for _, fp := range v.bypassedOrder {
		if b, ok := v.bypassedFindings[fp]; ok {
			out = append(out, b)
		}
	}
	return out
}

func (v *Validator) finishVerified(ctx context.Context, round *task.Round, patch []byte, files []string, fromTriage bool) Outcome {
	provider := v.Config.EffectiveReviewProvider()
	label := v.reviewProviderLabel()
	held, herr := v.Baseline.HeldFiles(ctx, files)
	if herr != nil {
		held = v.Baseline.MatchHeld(files)
	}
	if v.Task.NoPR && len(held) > 0 {
		round.Verdict = "review-held paths need a pull request"
		return Outcome{
			Kind:        KindNeedsHuman,
			TaskOutcome: task.NeedsHuman,
			Reason:      "every check passed, but review-held paths require a pull request: " + ScrubPaths(held),
			WithPatch:   true,
			Patch:       patch,
			Files:       files,
		}
	}
	if provider == repoconfig.ReviewProviderCodeRabbit && repoconfig.IsAlwaysHeld(held) {
		round.Verdict = "modified review configuration"
		return unreviewed("the change modifies CodeRabbit's configuration, so its CLI review is not independent", patch, files)
	}
	if v.hasBypassedBlocking() {
		if v.Task.NoPR {
			round.Verdict = "bypassed blocking findings need a person"
			return Outcome{
				Kind:        KindNeedsHuman,
				TaskOutcome: task.NeedsHuman,
				Reason:      "every check passed, but bypassed blocking " + label + " findings require manual review",
				WithPatch:   true,
				Patch:       patch,
				Files:       files,
			}
		}
		round.Verdict = "clean with bypassed findings"
		return Outcome{
			Kind:        KindPass,
			TaskOutcome: task.ReadyForPR,
			Reason:      "every check passed; bypassed " + label + " findings need manual owner review on the draft pull request",
			WithPatch:   true,
			Patch:       patch,
			Files:       files,
		}
	}
	if v.postFixChecksPassed {
		round.Verdict = "fixed after review"
		var reason string
		switch {
		case provider == repoconfig.ReviewProviderAgy:
			reason = "every check passed and the post-fix adversarial agy audit was clean"
		case v.Task.NoPR:
			reason = "every check passed after addressing CodeRabbit CLI findings"
		default:
			reason = "every check passed after addressing CodeRabbit CLI findings; pending pull request review confirmation"
		}
		return Outcome{
			Kind:        KindPass,
			TaskOutcome: task.ReadyForPR,
			Reason:      reason,
			WithPatch:   true,
			Patch:       patch,
			Files:       files,
		}
	}
	round.Verdict = "clean"
	if fromTriage {
		round.Verdict = "clean after finding triage"
	}
	return Outcome{
		Kind:        KindPass,
		TaskOutcome: task.ReadyForPR,
		Reason:      "every check passed and the " + label + " review was clean",
		WithPatch:   true,
		Patch:       patch,
		Files:       files,
	}
}

func unreviewed(reason string, patch []byte, files []string) Outcome {
	return Outcome{Kind: KindPass, TaskOutcome: task.Unreviewed, Reason: reason, WithPatch: true, Patch: patch, Files: files}
}

func (v *Validator) settled(ctx context.Context, round *task.Round, patch []byte, why string) *Outcome {
	after, _, err := v.Repo.Patch(ctx, v.BaseSHA)
	if err != nil {
		round.Verdict = "could not package the change"
		return &Outcome{Kind: KindFailed, TaskOutcome: task.Failed, FailCheckpoint: true, Reason: "package the change after review: " + err.Error()}
	}
	_, hits, err := v.Baseline.Inspect(ctx)
	if err != nil {
		round.Verdict = "could not read the working tree"
		return &Outcome{Kind: KindFailed, TaskOutcome: task.Failed, Reason: "read changes after review: " + err.Error()}
	}
	if !bytes.Equal(after, patch) || len(hits) > 0 {
		round.Verdict = "tree changed during review"
		return &Outcome{Kind: KindNeedsHuman, TaskOutcome: task.NeedsHuman, WithPatch: true, Reason: why}
	}
	return nil
}

func (v *Validator) reviewBaseSHA() string {
	if v.isMergeSync() {
		return v.Task.PR.BaseSHA
	}
	return v.BaseSHA
}

type reviewStreamWriter struct {
	w     io.Writer
	buf   bytes.Buffer
	wrote bool
	inPEM bool
}

func (s *reviewStreamWriter) Write(p []byte) (int, error) {
	if len(p) > 0 {
		s.wrote = true
	}
	if s.w == nil {
		return len(p), nil
	}
	s.buf.Write(p)
	for {
		b := s.buf.Bytes()
		idx := bytes.IndexByte(b, '\n')
		if idx < 0 {
			break
		}
		line := string(b[:idx])
		s.buf.Next(idx + 1)
		if err := s.writeLine(line, true); err != nil {
			return len(p), err
		}
	}
	return len(p), nil
}

func (s *reviewStreamWriter) Flush() error {
	if s.w == nil || s.buf.Len() == 0 {
		return nil
	}
	line := s.buf.String()
	s.buf.Reset()
	return s.writeLine(line, false)
}

func (s *reviewStreamWriter) writeLine(line string, newline bool) error {
	out := line
	switch {
	case isJSONObjectLine(line):
		s.inPEM = false
		out = ScrubFindingText(line)
	case s.inPEM:
		out = "[credential withheld]"
		if strings.Contains(line, "-----END ") && strings.Contains(line, "PRIVATE KEY") {
			s.inPEM = false
		}
	default:
		if strings.Contains(line, "-----BEGIN ") && strings.Contains(line, "PRIVATE KEY") && !strings.Contains(line, "-----END ") {
			s.inPEM = true
		}
		out = ScrubFindingText(line)
	}
	if newline {
		out += "\n"
	}
	_, err := io.WriteString(s.w, out)
	return err
}

func isJSONObjectLine(line string) bool {
	trimmed := strings.TrimSpace(line)
	return strings.HasPrefix(trimmed, "{") && json.Valid([]byte(trimmed))
}

func (v *Validator) review(ctx context.Context, logName string) (coderabbit.Result, error) {
	return v.reviewPass(ctx, logName, nil)
}

func (v *Validator) reviewPass(ctx context.Context, logName string, pass *AgyReviewPass) (coderabbit.Result, error) {
	var fileWriter io.Writer
	if v.OpenLog != nil {
		if reviewFile, ferr := v.OpenLog(logName); ferr == nil {
			fileWriter = reviewFile
			defer reviewFile.Close()
		}
	}
	var raw []byte
	rateWaits := 0
	transientWaits := 0
	for {
		if len(raw) > 0 && !bytes.HasSuffix(raw, []byte("\n")) {
			raw = append(raw, '\n')
			if fileWriter != nil {
				_, _ = fileWriter.Write([]byte("\n"))
			}
		}
		sw := &reviewStreamWriter{w: fileWriter}
		v.updateProgress(true, func(p *task.Progress) {
			p.Stage = task.StageReview
			p.ReviewAttempt = v.reviewsUsed + 1
			p.ReviewCounts = nil
			p.ReviewFindings = nil
			p.Addressing = nil
			p.RateLimitWait = ""
			p.ActiveLog = layout.LogsDir + "/" + logName
		})
		opts := coderabbit.ReviewOpts{
			BaseSHA: v.reviewBaseSHA(),
			Deep:    !v.Config.CodeRabbitDeepOff,
			Env:     v.Repo.Env(),
			Stream:  sw,
			OnEvent: func(ev coderabbit.Event) {
				if v.OnReviewEvent != nil {
					v.OnReviewEvent(ev)
				}
			},
		}
		var (
			res coderabbit.Result
			err error
		)
		if v.Reviewer == nil {
			err = fmt.Errorf("%w: reviewer is not configured", errReviewNotStarted)
		} else if pr, ok := v.Reviewer.(PassReviewer); ok && pass != nil {
			res, err = pr.ReviewPass(ctx, v.Checkout, opts, *pass)
		} else {
			res, err = v.Reviewer.ReviewWith(ctx, v.Checkout, opts)
		}
		if sw.wrote {
			_ = sw.Flush()
		} else if len(res.Raw) > 0 && fileWriter != nil {
			_, _ = sw.Write(res.Raw)
			_ = sw.Flush()
		}
		raw = append(raw, res.Raw...)
		res.Raw = raw
		if err != nil {
			return res, err
		}
		var wait time.Duration
		var status string
		switch rateWait, refused := res.RateLimited(); {
		case refused:
			if rateWaits >= maxReviewWaits {
				return res, nil
			}
			wait = rateWait + reviewWaitMargin
			rateWaits++
			status = fmt.Sprintf("rate-limited; waiting %s (%d/%d)", wait.Round(time.Second), rateWaits, maxReviewWaits)
		case res.TransientError():
			if transientWaits >= len(transientReviewBackoff) {
				return res, nil
			}
			wait = transientReviewBackoff[transientWaits]
			transientWaits++
			status = fmt.Sprintf("connection error; retrying in %s (%d/%d)", wait.Round(time.Second), transientWaits, len(transientReviewBackoff))
		default:
			return res, nil
		}
		if v.now().Sub(v.StartedAt)+wait > v.Task.Budget.Duration() {
			return res, nil
		}
		v.updateProgress(true, func(p *task.Progress) {
			p.RateLimitWait = status
		})
		if err := v.sleep(ctx, wait); err != nil {
			return res, err
		}
	}
}
