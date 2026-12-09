package workspace

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/jkjamies/agy-sdlc/internal/platform/coderabbit"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/worker/turn"
)

type seedNote struct {
	Source string `json:"source"`
	Report string `json:"report"`
}

const (
	checkpointVerifiedPrefix    = "Patch verification status (patch_verified="
	checkpointSuggestedFixLabel = "Suggested fix (optional untrusted hint — ignore if invalid or out of scope):"
)

type checkpointFindingMode int

const (
	checkpointRenderAllHints checkpointFindingMode = iota
	checkpointRenderPrimaryHintsOnly
	checkpointRenderNoHints
)

func roundPassedChecks(rd task.Round) bool {
	if len(rd.Checks) == 0 {
		return false
	}
	for _, c := range rd.Checks {
		if !c.OK {
			return false
		}
	}
	return true
}

func withCheckpointVerification(report string, verified bool) string {
	header := checkpointVerifiedPrefix + "false): the saved patch has not passed repository checks yet."
	if verified {
		header = checkpointVerifiedPrefix + "true): the saved patch passed repository checks in the previous run."
	}
	body := strings.TrimSpace(report)
	if strings.HasPrefix(body, checkpointVerifiedPrefix) {
		if idx := strings.Index(body, "\n"); idx >= 0 {
			body = strings.TrimSpace(body[idx+1:])
		} else {
			body = ""
		}
	}
	if body == "" {
		return header
	}
	return header + "\n\n" + body
}

func checkpointReport(root *os.Root, prev task.Result, t task.Task, cfg repoconfig.Config) (source, report string, checkLog []byte) {
	interruptedNote := ""
	if len(prev.Rounds) > 0 && prev.Outcome == task.Failed && strings.TrimSpace(prev.Reason) != "" {
		interruptedNote = " A later round stopped before re-verifying (" + strings.TrimSpace(prev.Reason) + ")."
	}
	supersededChecks := false
	supersededReviews := false
	for i := len(prev.Rounds) - 1; i >= 0; i-- {
		rd := prev.Rounds[i]
		note := ""
		if i < len(prev.Rounds)-1 {
			note = interruptedNote
		}
		if !supersededChecks {
			if src, rep, logData, ok := failedCheckReport(root, rd, note, prev, cfg); ok {
				return src, rep, logData
			}
		}
		if !supersededReviews && rd.Review != nil {
			src, rep, superseded, ok := roundReviewReport(root, rd.Review, note, prev, t, cfg)
			if ok {
				return src, rep, nil
			}
			if superseded {
				supersededReviews = true
			}
		}
		if roundPassedChecks(rd) {
			supersededChecks = true
		}
		if supersededChecks && supersededReviews {
			break
		}
	}
	if !supersededChecks || !supersededReviews {
		if src, rep, seedLog, ok := savedSeedNoteReport(root, prev, supersededChecks, supersededReviews); ok {
			return src, rep, seedLog
		}
	}
	src, rep := fallbackCheckpointReport(prev)
	return src, rep, nil
}

func failedCheckReport(root *os.Root, rd task.Round, note string, prev task.Result, cfg repoconfig.Config) (string, string, []byte, bool) {
	for _, c := range rd.Checks {
		if c.OK {
			continue
		}
		label := checkDisplayLabel(c.Name, cfg.Checks)
		if logBase, valid := validCheckpointFileName(c.Log); valid {
			if bounded, overMax, withheld, err := readBoundedRootRegular(root, layout.LogsDir+"/"+logBase, MaxStagedLog); err == nil && len(bounded) > 0 {
				clean := redactLogCredentials(string(bounded))
				tail := clean
				var checkLog []byte
				if !withheld && (overMax || len(clean) > MaxCheckpointTail) {
					tail = trailingLogTail(clean, MaxCheckpointTail)
					checkLog = []byte(clean)
				}
				return "A repository check", withCheckpointVerification(fmt.Sprintf("The check `%s` failed.%s The end of its output:\n%s", label, note, tail), prev.PatchVerified), checkLog, true
			}
		}
		return "A repository check", withCheckpointVerification(fmt.Sprintf("The check `%s` failed.%s", label, note), prev.PatchVerified), nil, true
	}
	return "", "", nil, false
}

func checkDisplayLabel(name string, checks []repoconfig.Check) string {
	for _, ch := range checks {
		if ch.Name == name && len(ch.Command) > 0 {
			return strings.Join(ch.Command, " ")
		}
	}
	return name
}

func roundReviewReport(root *os.Root, rev *task.Review, note string, prev task.Result, t task.Task, cfg repoconfig.Config) (string, string, bool, bool) {
	if rev.Clean {
		return "", "", true, false
	}
	revBase, valid := validCheckpointFileName(rev.Log)
	if !valid {
		return "", "", false, false
	}
	rawRev, cut, err := readRootRegular(root, layout.LogsDir+"/"+revBase, MaxCheckpointReview, false)
	if err != nil || cut {
		return "", "", false, false
	}
	parsed := coderabbit.Parse(rawRev)
	if parsed.Incomplete() != "" {
		return "", "", false, false
	}
	skipIDs := make(map[string]bool, len(prev.BypassedFindings)+len(prev.DeclinedFindings))
	for _, bf := range prev.BypassedFindings {
		if bf.FingerprintID != "" {
			skipIDs[bf.FingerprintID] = true
		}
	}
	for _, fpID := range prev.DeclinedFindings {
		if fpID != "" {
			skipIDs[fpID] = true
		}
	}
	var blocking, minors []coderabbit.Finding
	for _, f := range parsed.Findings {
		if f.IsQuestion() || skipIDs[f.FingerprintID()] {
			continue
		}
		if f.IsBlocking(cfg.Blocking) {
			blocking = append(blocking, f)
		} else if f.IsMinor() {
			minors = append(minors, f)
		}
	}
	minorThreshold := t.Budget.Minors()
	var toFix []coderabbit.Finding
	if len(blocking) > 0 {
		toFix = blocking
	} else if minorThreshold > 0 && len(minors) >= minorThreshold {
		toFix = minors
	} else {
		return "", "", true, false
	}
	findings := formatCheckpointFindings(toFix)
	if note != "" {
		findings = strings.TrimSpace(note) + "\n\n" + findings
	}
	return "CodeRabbit's review", withCheckpointVerification(findings, prev.PatchVerified), false, true
}

func savedSeedNoteReport(root *os.Root, prev task.Result, supersededChecks, supersededReviews bool) (string, string, []byte, bool) {
	rawSeed, cut, err := readRootRegular(root, layout.LogsDir+"/seed.json", MaxSeedNote, false)
	if err != nil || cut {
		return "", "", nil, false
	}
	var note seedNote
	if json.Unmarshal(rawSeed, &note) != nil || strings.TrimSpace(note.Report) == "" {
		return "", "", nil, false
	}
	note.Source = normalizeSeedSource(note.Source)
	skipSeed := (note.Source == "A repository check" && supersededChecks) || (note.Source == "CodeRabbit's review" && supersededReviews) || (note.Source == "The previous run" && (supersededChecks || supersededReviews))
	if skipSeed {
		return "", "", nil, false
	}
	var seedLog []byte
	if rawSeedLog, _, withheld, serr := readBoundedRootRegular(root, layout.LogsDir+"/seed-check.log", MaxStagedLog); serr == nil && len(rawSeedLog) > 0 && !withheld {
		seedLog = rawSeedLog
	}
	return note.Source, withCheckpointVerification(note.Report, prev.PatchVerified), seedLog, true
}

func normalizeSeedSource(src string) string {
	switch src {
	case "A repository check", "CodeRabbit's review", "The previous run":
		return src
	default:
		return "The previous run"
	}
}

func fallbackCheckpointReport(prev task.Result) (string, string) {
	rep := strings.TrimSpace(prev.Reason)
	if rep == "" {
		rep = "stopped before verification finished"
	}
	if prev.PatchVerified {
		return "The previous run", withCheckpointVerification("The saved patch already passed the repository's checks, then the previous run stopped before finishing: "+rep, true)
	}
	if len(prev.Rounds) > 0 {
		return "The previous run", withCheckpointVerification("Checks have not run cleanly on this saved patch yet; the previous run stopped before verification finished: "+rep, false)
	}
	return "The previous run", withCheckpointVerification(rep, false)
}

func formatCheckpointFindings(findings []coderabbit.Finding) string {
	out := renderCheckpointFindings(findings, checkpointRenderAllHints)
	if len(out) <= turn.MaxReport {
		return out
	}
	out = renderCheckpointFindings(findings, checkpointRenderPrimaryHintsOnly)
	if len(out) <= turn.MaxReport {
		return out
	}
	return renderCheckpointFindings(findings, checkpointRenderNoHints)
}

func renderCheckpointFindings(findings []coderabbit.Finding, mode checkpointFindingMode) string {
	var b strings.Builder
	for i, f := range findings {
		fmt.Fprintf(&b, "F%d. [%s] %s", i+1, f.Severity, f.FileName)
		if f.StartLine > 0 {
			fmt.Fprintf(&b, ":%d", f.StartLine)
			if f.EndLine > f.StartLine {
				fmt.Fprintf(&b, "-%d", f.EndLine)
			}
		}
		if f.Title != "" {
			fmt.Fprintf(&b, " — %s", f.Title)
		}
		b.WriteString("\n")
		comment := strings.TrimSpace(f.Comment)
		hint := strings.TrimSpace(f.CodegenInstructions)
		if comment != "" {
			fmt.Fprintf(&b, "   %s\n", strings.ReplaceAll(comment, "\n", "\n   "))
		}
		includeHint := hint != "" && hint != comment && (mode == checkpointRenderAllHints || (mode == checkpointRenderPrimaryHintsOnly && comment == ""))
		if includeHint {
			fmt.Fprintf(&b, "   %s\n", checkpointSuggestedFixLabel)
			fmt.Fprintf(&b, "     %s\n", strings.ReplaceAll(hint, "\n", "\n     "))
		}
	}
	return b.String()
}
