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
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jkjamies/agy-sdlc/internal/platform/agy"
	"github.com/jkjamies/agy-sdlc/internal/platform/coderabbit"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

func (v *Validator) runReviewGate(ctx context.Context, round *task.Round, patch []byte, files []string) Outcome {
	if spent := v.Task.Budget.Reviews(); v.reviewsUsed >= spent {
		if v.verifyFixActive {
			round.Verdict = "review budget spent after verify fix"
			return v.runVerifyGate(ctx, round, unreviewed(fmt.Sprintf("every check passed after CodeRabbit Verify fix, but the task's budget of CodeRabbit reviews, %d, is spent", spent), patch, files))
		}
		round.Verdict = "review budget spent"
		return Outcome{
			Kind:        KindNeedsHuman,
			TaskOutcome: task.NeedsHuman,
			Reason:      fmt.Sprintf("the change passed its checks, but the task's budget of CodeRabbit reviews, %d, is spent", spent),
			WithPatch:   true,
			Patch:       patch,
			Files:       files,
		}
	}

	preDigests := v.preReviewDigests(ctx, files)

	logName := fmt.Sprintf("review-%d.ndjson", round.N)
	started := v.now()
	review, err := v.review(ctx, logName)
	if _, refused := review.RateLimited(); !refused {
		v.reviewsUsed++
	}
	took := max(v.now().Sub(started).Seconds(), 0)
	v.reviewSeconds += took
	summary := &task.Review{Log: layout.LogsDir + "/" + logName, Seconds: took}
	round.Review = summary
	defer func() { v.updateProgress(true, nil) }()

	moved := "the working tree changed after the checks, while the CodeRabbit review was trying to run, so nothing covers the change"
	if err != nil {
		round.Verdict = "review failed to run"
		if end := v.settled(ctx, round, patch, moved); end != nil {
			return *end
		}
		return v.runVerifyGate(ctx, round, unreviewed("every check passed, but the CodeRabbit review failed to run: "+err.Error(), patch, files))
	}
	if why := review.Incomplete(); why != "" {
		summary.Incomplete = why
		round.Verdict = "review incomplete"
		if end := v.settled(ctx, round, patch, moved); end != nil {
			return *end
		}
		return v.runVerifyGate(ctx, round, unreviewed("every check passed, but the CodeRabbit review didn't finish: "+why, patch, files))
	}
	activeBlocking, activeMinors, filtered := v.classifyReview(review, preDigests)
	summary.Blocking = len(activeBlocking)
	summary.Filtered = filtered
	summary.BySeverity = review.BySeverity()
	minorThreshold := v.Task.Budget.Minors()
	shouldFix := len(activeBlocking) > 0 || (minorThreshold > 0 && len(activeMinors) >= minorThreshold)
	summary.Clean = !shouldFix && !v.hasBypassedBlocking()

	reviewMoved := "the working tree changed while CodeRabbit was reviewing it, so the review doesn't cover the change"
	if end := v.settled(ctx, round, patch, reviewMoved); end != nil {
		return *end
	}
	if postDigests := v.preReviewDigests(ctx, files); !maps.Equal(preDigests, postDigests) {
		round.Verdict = "tree changed during review"
		return Outcome{Kind: KindNeedsHuman, TaskOutcome: task.NeedsHuman, WithPatch: true, Reason: reviewMoved}
	}
	v.recordReviewedFiles(preDigests)
	if !shouldFix {
		v.setOpenFindings(nil)
		return v.finishVerified(ctx, round, patch, files, false)
	}
	combined := append(slices.Clone(activeBlocking), activeMinors...)
	v.setOpenFindings(combined)
	round.Verdict = reviewVerdict(len(activeBlocking), len(activeMinors))
	if spent := v.Task.Budget.Reviews(); v.reviewsUsed >= spent {
		return Outcome{
			Kind:        KindNeedsHuman,
			TaskOutcome: task.NeedsHuman,
			WithPatch:   true,
			Reason:      fmt.Sprintf("the change still had CodeRabbit findings after %d reviews", spent),
		}
	}
	v.markActedFindings(combined)
	v.checkFixes = 0
	agentReason := fmt.Sprintf("fixing %d minor finding(s)", len(activeMinors))
	if len(activeBlocking) > 0 {
		agentReason = fmt.Sprintf("fixing %d blocking finding(s)", len(activeBlocking))
	}
	numbered := NumberFindings(combined)
	v.verifiedPatch, v.verifiedFiles, v.pendingFindings = patch, files, numbered
	return Outcome{
		Kind:        KindRetry,
		Feedback:    v.feedback().Review(numbered),
		AgentReason: agentReason,
		FixItems:    buildFixItems(activeBlocking, activeMinors),
	}
}

func buildFixItems(blocking, minors []coderabbit.Finding) []task.ProgressItem {
	if len(blocking) == 0 && len(minors) == 0 {
		return nil
	}
	items := make([]task.ProgressItem, 0, min(len(blocking)+len(minors), task.MaxProgressAddressing))
	appendKind := func(kind string, findings []coderabbit.Finding) bool {
		for _, f := range findings {
			if len(items) >= task.MaxProgressAddressing {
				return false
			}
			items = append(items, progressItemFromFinding(kind, f))
		}
		return true
	}
	if appendKind("blocking", blocking) {
		appendKind("minor", minors)
	}
	return items
}

func progressItemFromFinding(kind string, f coderabbit.Finding) task.ProgressItem {
	rawFile := strings.TrimPrefix(strings.ReplaceAll(strings.TrimSpace(f.FileName), "\\", "/"), "./")
	file := ScrubFindingText(rawFile)
	where := file
	if where != "" && where != "[credential withheld]" && f.StartLine > 0 {
		where = fmt.Sprintf("%s:%d", where, f.StartLine)
	}
	rawSummary := strings.TrimSpace(f.Title)
	if rawSummary == "" {
		rawSummary = strings.TrimSpace(f.Comment)
	}
	if rawSummary == "" {
		rawSummary = strings.TrimSpace(f.CodegenInstructions)
	}
	return task.ProgressItem{
		Kind:     kind,
		Severity: task.ClipProgressLine(ScrubFindingText(FindingSeverity(f)), 32),
		Where:    task.ClipProgressLine(where, task.MaxProgressItemRunes),
		Summary:  task.ClipProgressFirstLine(ScrubFindingText(rawSummary), task.MaxProgressItemRunes),
	}
}

func reviewVerdict(blocking, minors int) string {
	switch {
	case blocking > 0 && minors > 0:
		return fmt.Sprintf("%d blocking, %d minor findings", blocking, minors)
	case blocking > 0:
		return fmt.Sprintf("%d blocking findings", blocking)
	default:
		return fmt.Sprintf("%d minor findings", minors)
	}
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
		case task.VerdictInvalid:
			if note == "" {
				continue
			}
			if v.declinedFindings == nil {
				v.declinedFindings = map[string]string{}
			}
			v.declinedFindings[fp] = note
			delete(v.openFindings, fp)
		case task.VerdictNeedsPerson:
			if note == "" {
				note = "the agent marked this finding needs_person without a note"
			}
			v.recordBypass(nf.Finding, task.BypassNeedsPerson, note, v.seenFindings[bypassFingerprintID(fp)])
			delete(v.openFindings, fp)
		}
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

func (v *Validator) classifyReview(review coderabbit.Result, curDigests map[string]string) (blocking, minors []coderabbit.Finding, filtered int) {
	if v.seenFindings == nil {
		v.seenFindings = map[string]int{}
	}
	if v.findingSeverities == nil {
		v.findingSeverities = map[string]string{}
	}
	useTouchGate := len(v.reviewedFiles) > 0
	seenThisPass := map[string]bool{}
	for _, f := range review.Findings {
		if f.IsQuestion() {
			continue
		}
		fp := f.Fingerprint()
		fpID := bypassFingerprintID(fp)
		if _, declined := v.declinedFindings[fp]; declined {
			continue
		}
		if _, bypassed := v.bypassedFindings[fpID]; !bypassed && useTouchGate && v.isUntouchedDrift(f, fp, curDigests) {
			filtered++
			continue
		}
		if !seenThisPass[fp] {
			seenThisPass[fp] = true
			v.seenFindings[fpID]++
		}
		if _, recorded := v.findingSeverities[fp]; !recorded {
			v.findingSeverities[fp] = task.NormalizeSeverity(FindingSeverity(f))
		}
		if prev, bypassed := v.bypassedFindings[fpID]; bypassed {
			prev.Occurrences = v.seenFindings[fpID]
			refreshBypassSeverity(&prev, FindingSeverity(f), f.IsBlocking(v.Config.Blocking))
			v.bypassedFindings[fpID] = prev
			continue
		}
		if v.seenFindings[fpID] > 3 {
			v.recordBypass(f, task.BypassRepeated, "", v.seenFindings[fpID])
			continue
		}
		if f.IsBlocking(v.Config.Blocking) {
			blocking = append(blocking, f)
		} else if f.IsMinor() {
			minors = append(minors, f)
		}
	}
	v.lastFindings = seenThisPass
	return blocking, minors, filtered
}

func (v *Validator) markActedFindings(findings []coderabbit.Finding) {
	if len(findings) == 0 {
		return
	}
	if v.actedFindings == nil {
		v.actedFindings = map[string]bool{}
	}
	for _, f := range findings {
		v.actedFindings[f.Fingerprint()] = true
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
		case bypassed || v.openFindings[fp]:
			stats.Escalated++
		case v.actedFindings[fp] && !v.lastFindings[fp]:
			stats.Accepted++
		default:
			stats.Rejected++
		}
	}
	return &stats
}

func (v *Validator) isUntouchedDrift(f coderabbit.Finding, fp string, curDigests map[string]string) bool {
	if f.IsCritical() || f.IsUnknownSeverity() || v.openFindings[fp] {
		return false
	}
	file := coderabbit.NormalizedPath(f.FileName)
	if file == "" {
		return false
	}
	prevDigest := v.reviewedFiles[file]
	curDigest := curDigests[file]
	return prevDigest != "" && curDigest != "" && prevDigest == curDigest
}

// RestoreCheckpoint restores persisted reviewed-file digests, open finding
// fingerprints, and bypassed findings from a resumed checkpoint.
func (v *Validator) RestoreCheckpoint(reviewed map[string]string, open []string, bypassed []task.BypassedFinding) {
	if len(reviewed) > 0 {
		v.reviewedFiles = cloneStringMap(reviewed)
	}
	if len(open) > 0 {
		v.openFindings = make(map[string]bool, len(open))
		for _, fp := range open {
			if fp != "" {
				v.openFindings[fp] = true
			}
		}
	}
	if len(bypassed) > 0 {
		if v.bypassedFindings == nil {
			v.bypassedFindings = make(map[string]task.BypassedFinding, len(bypassed))
		}
		if v.seenFindings == nil {
			v.seenFindings = make(map[string]int, len(bypassed))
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
			if bf.Occurrences < 1 {
				bf.Occurrences = 1
			}
			bf.FingerprintID = fpID
			prev, exists := v.bypassedFindings[fpID]
			if !exists {
				v.bypassedOrder = append(v.bypassedOrder, fpID)
			}
			if exists {
				refreshBypassSeverity(&prev, bf.Severity, bf.Blocking)
				if prev.Occurrences > bf.Occurrences {
					bf.Occurrences = prev.Occurrences
				}
				bf.Severity = prev.Severity
				bf.Blocking = prev.Blocking
			}
			v.bypassedFindings[fpID] = bf
			if bf.Occurrences > v.seenFindings[fpID] {
				v.seenFindings[fpID] = bf.Occurrences
			}
			for openFP := range v.openFindings {
				if bypassFingerprintID(openFP) == fpID {
					delete(v.openFindings, openFP)
				}
			}
		}
	}
}

type digestTarget struct {
	key      string
	diskPath string
}

// SeedMergeReviewedFiles snapshots content digests for previously reviewed PR
// files untouched by a 3-way base sync merge.
func (v *Validator) SeedMergeReviewedFiles(ctx context.Context) error {
	if !v.isMergeSync() || v.Task.PR == nil || !v.Task.PR.PriorReviewed || v.reviewedCapped {
		return nil
	}
	changed, err := v.Repo.Changed(ctx, v.reviewBaseSHA())
	if err != nil {
		return err
	}
	mergeChanged, err := v.Repo.Changed(ctx, v.BaseSHA)
	if err != nil {
		return err
	}
	excluded := make(map[string]bool, len(v.MergePrep.Conflicts)+len(mergeChanged)+len(v.Task.PR.Threads))
	for _, p := range v.MergePrep.Conflicts {
		if norm := coderabbit.NormalizedPath(p); norm != "" {
			excluded[norm] = true
		}
	}
	for _, p := range mergeChanged {
		if norm := coderabbit.NormalizedPath(p); norm != "" {
			excluded[norm] = true
		}
	}
	for _, th := range v.Task.PR.Threads {
		if norm := coderabbit.NormalizedPath(th.Path); norm != "" {
			excluded[norm] = true
		}
	}
	seenDisk := map[string]bool{}
	seenKey := map[string]bool{}
	newKeys := 0
	var targets []digestTarget
	for _, p := range changed {
		norm := coderabbit.NormalizedPath(p)
		if norm == "" || excluded[norm] || seenDisk[p] {
			continue
		}
		seenDisk[p] = true
		if _, exists := v.reviewedFiles[norm]; !exists && !seenKey[norm] {
			seenKey[norm] = true
			newKeys++
			if len(v.reviewedFiles)+newKeys > maxReviewedFiles {
				v.disableReviewedFiles()
				return nil
			}
		}
		targets = append(targets, digestTarget{key: norm, diskPath: p})
	}
	digests := snapshotReviewedTargets(v.Checkout, targets)
	v.recordReviewedFiles(digests)
	return nil
}

func (v *Validator) preReviewDigests(ctx context.Context, files []string) map[string]string {
	seenDisk := map[string]bool{}
	seenKey := map[string]bool{}
	var targets []digestTarget
	add := func(raw string, fallbackOnly bool) {
		norm := coderabbit.NormalizedPath(raw)
		if norm == "" || seenDisk[raw] {
			return
		}
		if fallbackOnly && seenKey[norm] {
			return
		}
		seenDisk[raw] = true
		seenKey[norm] = true
		targets = append(targets, digestTarget{key: norm, diskPath: raw})
	}
	for _, p := range files {
		add(p, false)
	}
	if v.isMergeSync() {
		if changed, err := v.Repo.Changed(ctx, v.reviewBaseSHA()); err == nil {
			for _, p := range changed {
				add(p, false)
			}
		}
	}
	for p, stored := range v.reviewedFiles {
		add(decodePathDigest(p, stored), true)
	}
	return snapshotReviewedTargets(v.Checkout, targets)
}

func (v *Validator) recordReviewedFiles(digests map[string]string) {
	if v.reviewedCapped {
		v.reviewedFiles = nil
		return
	}
	if len(digests) == 0 {
		return
	}
	newKeys := 0
	for p, d := range digests {
		if p == "" || d == "" {
			continue
		}
		if _, exists := v.reviewedFiles[p]; !exists {
			newKeys++
		}
	}
	if len(v.reviewedFiles)+newKeys > maxReviewedFiles {
		v.disableReviewedFiles()
		return
	}
	if v.reviewedFiles == nil {
		v.reviewedFiles = make(map[string]string, len(digests))
	}
	for p, d := range digests {
		if p != "" && d != "" {
			v.reviewedFiles[p] = d
		}
	}
}

func (v *Validator) disableReviewedFiles() {
	v.reviewedCapped = true
	v.reviewedFiles = nil
}

func (v *Validator) setOpenFindings(findings []coderabbit.Finding) {
	if len(findings) == 0 {
		v.openFindings = nil
		return
	}
	v.openFindings = make(map[string]bool, len(findings))
	for _, f := range findings {
		if fp := f.Fingerprint(); fp != "" {
			v.openFindings[fp] = true
		}
	}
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
			out[tg.key] = encodePathDigest(tg.diskPath, d)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func encodePathDigest(diskPath, digest string) string {
	return "path=" + hex.EncodeToString([]byte(diskPath)) + "|" + digest
}

func decodePathDigest(fallbackKey, stored string) string {
	const prefix = "path="
	if strings.HasPrefix(stored, prefix) {
		rest := stored[len(prefix):]
		if sep := strings.IndexByte(rest, '|'); sep > 0 {
			if raw, err := hex.DecodeString(rest[:sep]); err == nil {
				if p := string(raw); coderabbit.NormalizedPath(p) != "" {
					return p
				}
			}
		}
	}
	return fallbackKey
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

func cloneStringMap(m map[string]string) map[string]string {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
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

func (v *Validator) recordBypass(f coderabbit.Finding, reason, note string, occurrences int) {
	if v.bypassedFindings == nil {
		v.bypassedFindings = map[string]task.BypassedFinding{}
	}
	fpID := bypassFingerprintID(f.Fingerprint())
	prev, exists := v.bypassedFindings[fpID]
	if !exists {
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
	entry := task.BypassedFinding{
		FingerprintID: fpID,
		Severity:      sev,
		File:          file,
		StartLine:     f.StartLine,
		EndLine:       f.EndLine,
		Title:         title,
		Reason:        reason,
		Occurrences:   occurrences,
		Note:          Clip(ScrubFindingText(note), 400),
		Blocking:      blocking,
	}
	if exists {
		entry.Severity = prev.Severity
		entry.Blocking = prev.Blocking
		refreshBypassSeverity(&entry, sev, blocking)
	}
	v.bypassedFindings[fpID] = entry
}

// FindingSeverity returns the normalized severity label of f, defaulting to
// "unknown".
func FindingSeverity(f coderabbit.Finding) string {
	if sev := f.NormalizedSeverity(); sev != "" {
		return sev
	}
	return "unknown"
}

func refreshBypassSeverity(prev *task.BypassedFinding, sev string, blocking bool) {
	switch {
	case blocking && !prev.Blocking:
		prev.Severity = sev
		prev.Blocking = true
	case blocking == prev.Blocking && severityRank(sev) >= severityRank(prev.Severity):
		prev.Severity = sev
	}
}

func severityRank(sev string) int {
	switch sev {
	case "critical":
		return 5
	case "major":
		return 4
	case "minor":
		return 2
	case "trivial", "info":
		return 1
	case "none":
		return 0
	default:
		return 3
	}
}

// ScrubFindingText withholds finding text if it matches any credential rule,
// scanning both the raw text and an unclipped normalized copy with invalid
// UTF-8, control, and format runes removed so hidden characters cannot split a
// secret before clipping.
func ScrubFindingText(s string) string {
	if s == "" {
		return ""
	}
	if len(secretscan.Found(s)) > 0 {
		return "[credential withheld]"
	}
	clean := strings.ToValidUTF8(s, "")
	norm := task.ClipProgressLine(clean, utf8.RuneCountInString(clean))
	if len(secretscan.Found(norm)) > 0 {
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
	if repoconfig.IsAlwaysHeld(held) {
		round.Verdict = "modified review configuration"
		return v.runVerifyGate(ctx, round, unreviewed("the change modifies CodeRabbit's configuration, so its CLI review is not independent", patch, files))
	}
	if v.hasBypassedBlocking() {
		if v.Task.NoPR {
			round.Verdict = "bypassed blocking findings need a person"
			return Outcome{
				Kind:        KindNeedsHuman,
				TaskOutcome: task.NeedsHuman,
				Reason:      "every check passed, but bypassed blocking CodeRabbit findings require manual review",
				WithPatch:   true,
				Patch:       patch,
				Files:       files,
			}
		}
		round.Verdict = "clean with bypassed findings"
		return v.runVerifyGate(ctx, round, Outcome{
			Kind:        KindPass,
			TaskOutcome: task.ReadyForPR,
			Reason:      "every check passed; bypassed CodeRabbit findings need manual owner review on the draft pull request",
			WithPatch:   true,
			Patch:       patch,
			Files:       files,
		})
	}
	round.Verdict = "clean"
	if fromTriage {
		round.Verdict = "clean after finding triage"
	}
	return v.runVerifyGate(ctx, round, Outcome{
		Kind:        KindPass,
		TaskOutcome: task.ReadyForPR,
		Reason:      "every check passed and the CodeRabbit review was clean",
		WithPatch:   true,
		Patch:       patch,
		Files:       files,
	})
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
	var fileWriter io.Writer
	if v.OpenLog != nil {
		if reviewFile, ferr := v.OpenLog(logName); ferr == nil {
			fileWriter = reviewFile
			defer reviewFile.Close()
		}
	}
	var raw []byte
	for waits := 0; ; waits++ {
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
			Deep:    !v.Config.CodeRabbitDeepOff && v.reviewsUsed == 0,
			Fresh:   v.reviewsUsed == 0,
			Env:     v.Repo.Env(),
			Stream:  sw,
			OnEvent: func(ev coderabbit.Event) {
				if v.OnReviewEvent != nil {
					v.OnReviewEvent(ev)
				}
			},
		}
		res, err := v.Reviewer.ReviewWith(ctx, v.Checkout, opts)
		if sw.wrote {
			_ = sw.Flush()
		} else if len(res.Raw) > 0 && fileWriter != nil {
			_, _ = sw.Write(res.Raw)
			_ = sw.Flush()
		}
		raw = append(raw, res.Raw...)
		res.Raw = raw
		wait, refused := res.RateLimited()
		if err != nil || !refused || waits == maxReviewWaits {
			return res, err
		}
		wait += reviewWaitMargin
		if v.now().Sub(v.StartedAt)+wait > v.Task.Budget.Duration() {
			return res, nil
		}
		v.updateProgress(true, func(p *task.Progress) {
			p.RateLimitWait = fmt.Sprintf("rate-limited; waiting %s (%d/%d)", wait.Round(time.Second), waits+1, maxReviewWaits)
		})
		if err := v.sleep(ctx, wait); err != nil {
			return res, err
		}
	}
}
