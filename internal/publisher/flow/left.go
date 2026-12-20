package flow

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/jkjamies/agy-sdlc/internal/platform/coderabbit"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
)

// Left is what a task's last run left for a person to read, from the
// worker's outputs: its outcome and why, the agent's summary, its chronological
// rounds (each with checks, the end of a failing check's log, and any review's
// findings), the last round's agent step log on a non-publishable run without a
// failing check, and the patch. All of it is the worker's, written by the agent
// or by code it wrote, so it is text to show as such, cut to a size, and a
// part that looks like it holds a credential is withheld whole.
type Left struct {
	TaskID              string
	Mode                string
	StartedAt           time.Time
	FinishedAt          time.Time
	Outcome             string
	Reason              string
	ReviewSkippedReason string
	Summary             string
	Steps               string // the end of the last round's agent step log, when no check failed
	StepsAt             string // where the agent's step log is
	Patch               string
	PatchCut            bool   // the patch runs past what is shown, which ends at a line's end
	PatchAt             string // where the patch is, whole, for the owner to read or apply
	// Missing says what the outputs don't hold that the result names, such
	// as a log a worker of its own user didn't hand over.
	Missing []string
	// Rounds holds one summary per executed round in chronological order.
	Rounds []RoundSummary
	// Usage sums clamped non-negative token usage across the run's rounds.
	Usage task.Usage
	// UIVerification holds the final validated blind UI verification verdict
	// and artifact manifest when ui_verify ran on this task.
	UIVerification *uiverify.Result
	// VerifySeconds is the total wall-clock seconds spent in UI verification.
	VerifySeconds float64
	// Repro holds the validated pre-planning bug reproduction result when a
	// KindRepro task ran.
	Repro *uiverify.ReproResult
	// ReproSeconds is the total wall-clock seconds spent in bug reproduction.
	ReproSeconds float64
	// HandoffSummary is a concise, credential-scrubbed, Go-synthesized summary
	// of what this run left behind (outcome, rounds, key failures, patch).
	HandoffSummary string
}

// LeftCheck is one check run during a round.
type LeftCheck struct {
	Name    string
	OK      bool
	Seconds float64
}

// LeftFinding is one CodeRabbit finding from a reviewed round.
type LeftFinding struct {
	Severity, File, Title string
	Line                  int
	Question              bool
}

// What Left shows of each part, at most.
const (
	maxLeftPatch          = 256 << 10
	maxLeftTail           = 16 << 10
	maxLeftFindings       = 100
	maxLeftText           = 2000 // characters of a reason, a summary or a finding's title
	maxSavedPatch         = 16 << 20
	maxResultReadBytes    = 1 << 20
	maxReviewLogReadBytes = 8 << 20
	maxLeftModeRunes      = 40
	maxLeftCheckNameRunes = 100
	maxLeftSeverityRunes  = 20
)

// leftWithheld stands in for text that looks like it holds a credential.
const leftWithheld = "(withheld: it looked like it held a credential)"

// PassLeft is one archived worker pass read from <state>/<id>/attempts/<seq>/.
type PassLeft struct {
	Seq  int
	Left Left
}

// VerifyDir returns the local directory holding UI verification artifacts for
// task id, or empty when id is invalid.
func (d Dirs) VerifyDir(id string) string {
	if !task.ValidID(id) {
		return ""
	}
	return filepath.Join(d.out(id), "verify")
}

// ReproDir returns the local directory holding pre-planning bug reproduction
// artifacts for task id, or empty when id is invalid or any existing component
// under worker outputs is not a real directory.
func (d Dirs) ReproDir(id string) string {
	if !task.ValidID(id) || !d.isSafeOutSubdir(id, "repro") {
		return ""
	}
	return filepath.Join(d.out(id), "repro")
}

func (d Dirs) isSafeOutSubdir(id, sub string) bool {
	if d.Outputs.State == "" {
		return true
	}
	stateRoot, err := os.OpenRoot(d.Outputs.State)
	if err != nil {
		return errors.Is(err, os.ErrNotExist)
	}
	defer stateRoot.Close()
	cur := stateRoot
	var opened []*os.Root
	defer func() {
		for i := len(opened) - 1; i >= 0; i-- {
			_ = opened[i].Close()
		}
	}()
	for _, seg := range []string{strings.ToLower(id), "out", sub} {
		info, err := cur.Lstat(seg)
		if err != nil {
			return errors.Is(err, os.ErrNotExist)
		}
		if !info.IsDir() {
			return false
		}
		next, err := cur.OpenRoot(seg)
		if err != nil {
			return false
		}
		opened = append(opened, next)
		cur = next
	}
	return true
}

// Left reads what task id's last run left in the worker's outputs. Only a
// regular file inside the task's own output directory is read, never a
// link, so nothing written there can point the page elsewhere.
func (d Dirs) Left(id string) (Left, error) {
	if !task.ValidID(id) {
		return Left{}, fmt.Errorf("%q can't name a task", id)
	}
	out := d.out(id)
	root, err := os.OpenRoot(out)
	if err != nil {
		return Left{}, fmt.Errorf("%s left nothing to read: %w", id, err)
	}
	defer root.Close()
	return readLeftFromRoot(root, out, id, true)
}

// Passes reads archived worker passes for task id under <state>/<id>/attempts/
// in ascending sequence order. Only regular files confined inside each attempt
// directory are read, with the same size caps and credential redaction as Left.
func (d Dirs) Passes(id string) ([]PassLeft, error) {
	if !task.ValidID(id) {
		return nil, fmt.Errorf("%q can't name a task", id)
	}
	attemptsRoot, attemptsDir, err := d.openAttemptsRoot(id)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("%s's pass history: %w", id, err)
	}
	defer attemptsRoot.Close()
	items, err := listAttemptDirs(attemptsRoot)
	if err != nil {
		return nil, fmt.Errorf("%s's pass history: %w", id, err)
	}
	slices.SortFunc(items, func(a, b numberedAttempt) int { return a.seq - b.seq })
	out := make([]PassLeft, 0, len(items))
	for _, it := range items {
		passRoot, oerr := attemptsRoot.OpenRoot(it.name)
		if oerr != nil {
			continue
		}
		l, rerr := readLeftFromRoot(passRoot, filepath.Join(attemptsDir, it.name), id, false)
		_ = passRoot.Close()
		if rerr != nil {
			continue
		}
		out = append(out, PassLeft{Seq: it.seq, Left: l})
	}
	return out, nil
}

// LatestAttemptResult reads the newest archived result.json for task id under
// <state>/<id>/attempts/ with a non-zero FinishedAt matching issued (when
// non-zero). Only regular files confined inside each attempt directory are
// read. Unlike Left and Passes, it returns a raw decoded task.Result without
// scrubbing model or text fields; callers must not render it directly as a Left
// value and must bound and scrub any fields they retain.
func (d Dirs) LatestAttemptResult(id string, issued time.Time) (task.Result, bool, error) {
	if !task.ValidID(id) {
		return task.Result{}, false, fmt.Errorf("%q can't name a task", id)
	}
	attemptsRoot, _, err := d.openAttemptsRoot(id)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return task.Result{}, false, nil
		}
		return task.Result{}, false, fmt.Errorf("%s's pass history: %w", id, err)
	}
	defer attemptsRoot.Close()
	items, err := listAttemptDirs(attemptsRoot)
	if err != nil {
		return task.Result{}, false, fmt.Errorf("%s's pass history: %w", id, err)
	}
	slices.SortFunc(items, func(a, b numberedAttempt) int { return b.seq - a.seq })
	for _, it := range items {
		passRoot, oerr := attemptsRoot.OpenRoot(it.name)
		if oerr != nil {
			continue
		}
		b, cut, rerr := readRegular(passRoot, layout.ResultFile, maxResultReadBytes, false)
		_ = passRoot.Close()
		if rerr != nil || cut {
			continue
		}
		res, perr := parseResult(b, task.Task{ID: id})
		if perr != nil {
			continue
		}
		if !res.FinishedAt.IsZero() && matchAttemptIssued(res, issued) {
			return res, true, nil
		}
	}
	return task.Result{}, false, nil
}

func (d Dirs) openAttemptsRoot(id string) (*os.Root, string, error) {
	outputsRoot, err := os.OpenRoot(d.Outputs.State)
	if err != nil {
		return nil, "", err
	}
	defer outputsRoot.Close()
	taskName := strings.ToLower(id)
	tinfo, err := outputsRoot.Lstat(taskName)
	if err != nil {
		return nil, "", err
	}
	if !tinfo.IsDir() {
		return nil, "", fmt.Errorf("%s is not a directory", taskName)
	}
	taskRoot, err := outputsRoot.OpenRoot(taskName)
	if err != nil {
		return nil, "", err
	}
	defer taskRoot.Close()
	ainfo, err := taskRoot.Lstat("attempts")
	if err != nil {
		return nil, "", err
	}
	if !ainfo.IsDir() {
		return nil, "", errors.New("attempts is not a directory")
	}
	attemptsRoot, err := taskRoot.OpenRoot("attempts")
	if err != nil {
		return nil, "", err
	}
	return attemptsRoot, filepath.Join(d.Outputs.For(id).State, "attempts"), nil
}

type numberedAttempt struct {
	seq  int
	name string
}

func listAttemptDirs(attemptsRoot *os.Root) ([]numberedAttempt, error) {
	dirFile, err := attemptsRoot.Open(".")
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	entries, err := dirFile.ReadDir(-1)
	_ = dirFile.Close()
	if err != nil {
		return nil, err
	}
	var items []numberedAttempt
	for _, e := range entries {
		name := e.Name()
		if name == "" || strings.Trim(name, "0123456789") != "" {
			continue
		}
		seq, serr := strconv.Atoi(name)
		if serr != nil || seq <= 0 {
			continue
		}
		info, lerr := attemptsRoot.Lstat(name)
		if lerr != nil || !info.IsDir() {
			continue
		}
		items = append(items, numberedAttempt{seq: seq, name: name})
	}
	return items, nil
}

func matchAttemptIssued(res task.Result, issued time.Time) bool {
	if issued.IsZero() {
		return true
	}
	if !res.Issued.IsZero() {
		return res.Issued.Equal(issued)
	}
	if res.FinishedAt.IsZero() || res.FinishedAt.Before(issued) {
		return false
	}
	return res.StartedAt.IsZero() || !res.StartedAt.Before(issued)
}

func readLeftFromRoot(root *os.Root, dirPath, id string, withPatch bool) (Left, error) {
	b, _, err := readRegular(root, layout.ResultFile, maxResultReadBytes, false)
	if err != nil {
		return Left{}, fmt.Errorf("%s's result: %w", id, err)
	}
	res, err := parseResult(b, task.Task{ID: id})
	if err != nil {
		return Left{}, err
	}
	l := Left{TaskID: id, Mode: leftText(res.Mode, maxLeftModeRunes), StartedAt: res.StartedAt, FinishedAt: res.FinishedAt, Outcome: leftText(string(res.Outcome), maxLeftModeRunes), Reason: leftText(res.Reason, maxLeftText),
		ReviewSkippedReason: leftText(res.ReviewSkippedReason, maxLeftModeRunes),
		Summary:             leftText(res.AgentSummary, maxLeftText), Usage: res.Usage(),
		UIVerification: leftUIVerification(res.UIVerification), VerifySeconds: res.VerifySeconds,
		Repro: res.Repro.Clone(), ReproSeconds: res.ReproSeconds}
	if len(res.Rounds) > 0 {
		l.Rounds = summarizeRounds(task.SummarizeRounds(res.Rounds))
		for i, rd := range res.Rounds {
			rs := &l.Rounds[i]
			roundNum := rd.N
			if roundNum <= 0 {
				roundNum = i + 1
			}
			for j, c := range rd.Checks {
				if c.OK || rs.Failed != "" {
					continue
				}
				name := rs.Checks[j].Name
				rs.Failed = name
				if c.Log == "" {
					continue
				}
				logPath := logName(c.Log)
				tail, cut, err := readRegular(root, logPath, maxLeftTail, true)
				if err != nil {
					l.Missing = append(l.Missing, missingRoundLog("the log of "+name, roundNum, len(res.Rounds)))
					continue
				}
				if cut {
					tail = fromLineStart(tail)
				}
				rs.Tail = leftText(string(tail), maxLeftTail)
				rs.TailAt = filepath.Join(dirPath, filepath.FromSlash(logPath))
			}
			if r := rd.Review; r != nil && rs.Review != nil && r.Log != "" {
				if raw, _, err := readRegular(root, logName(r.Log), maxReviewLogReadBytes, false); err == nil {
					for _, f := range coderabbit.Parse(raw).Findings {
						if len(rs.Review.Findings) == maxLeftFindings {
							break
						}
						rs.Review.Findings = append(rs.Review.Findings, LeftFinding{
							Severity: leftText(strings.ToLower(strings.TrimSpace(f.Severity)), maxLeftSeverityRunes),
							File:     leftText(f.FileName, maxLeftText),
							Line:     f.StartLine,
							Title:    leftText(findingTitle(f), maxLeftText),
							Question: f.IsQuestion(),
						})
					}
				} else {
					l.Missing = append(l.Missing, missingRoundLog("the review's log", roundNum, len(res.Rounds)))
				}
			}
		}
		last := res.Rounds[len(res.Rounds)-1]
		lastSummary := l.Rounds[len(l.Rounds)-1]
		if !res.Outcome.Publishable() && lastSummary.Failed == "" && last.AgentLog != "" {
			name := logName(last.AgentLog)
			tail, cut, err := readRegular(root, name, maxLeftTail, true)
			if err != nil {
				l.Missing = append(l.Missing, "the agent's step log")
			} else {
				if cut {
					tail = fromLineStart(tail)
				}
				l.Steps, l.StepsAt = leftText(string(tail), maxLeftTail), filepath.Join(dirPath, filepath.FromSlash(name))
			}
		}
	}
	if withPatch && res.Patch != "" {
		name := path.Base(res.Patch)
		patch, cut, err := readRegular(root, name, maxLeftPatch, false)
		if err != nil {
			l.Missing = append(l.Missing, "the patch")
			l.HandoffSummary = buildHandoffSummary(l)
			return l, nil
		}
		if cut {
			patch = toLineEnd(patch)
		}
		l.Patch, l.PatchAt = leftText(string(patch), maxLeftPatch), filepath.Join(dirPath, name)
		l.PatchCut = cut && l.Patch != leftWithheld
	}
	l.HandoffSummary = buildHandoffSummary(l)
	return l, nil
}

func buildHandoffSummary(l Left) string {
	var bullets []string
	outcome := strings.TrimSpace(l.Outcome)
	if outcome == "" {
		outcome = "unknown"
	}
	head := "Outcome: " + outcome
	if r := strings.TrimSpace(l.Reason); r != "" {
		head += " — " + firstSummaryLine(r, 160)
	}
	bullets = append(bullets, "- "+head)

	if len(l.Rounds) > 0 {
		last := l.Rounds[len(l.Rounds)-1]
		roundLine := fmt.Sprintf("Rounds: %d", len(l.Rounds))
		if last.Failed != "" {
			roundLine += " (last failed check: " + firstSummaryLine(last.Failed, 80) + ")"
		}
		bullets = append(bullets, "- "+roundLine)
		if last.Failed != "" && last.Tail != "" {
			if errLine := firstInterestingLogLine(last.Tail); errLine != "" {
				bullets = append(bullets, "- Check clue: "+firstSummaryLine(errLine, 180))
			}
		}
		if last.Review != nil && len(last.Review.Findings) > 0 {
			top := last.Review.Findings[0]
			loc := top.File
			if top.Line > 0 {
				loc = fmt.Sprintf("%s:%d", loc, top.Line)
			}
			bullets = append(bullets, fmt.Sprintf("- Review: %d finding(s), top: %s — %s", len(last.Review.Findings), firstSummaryLine(loc, 80), firstSummaryLine(top.Title, 120)))
		}
	}
	if l.UIVerification != nil && l.UIVerification.Status != "" {
		uiLine := "UI verify: " + l.UIVerification.Status
		if s := strings.TrimSpace(l.UIVerification.Summary); s != "" {
			uiLine += " — " + firstSummaryLine(s, 140)
		}
		bullets = append(bullets, "- "+uiLine)
	}
	if s := strings.TrimSpace(l.Summary); s != "" && !strings.EqualFold(s, strings.TrimSpace(l.Reason)) {
		bullets = append(bullets, "- Summary: "+firstSummaryLine(s, 180))
	}
	if l.Patch != "" {
		bullets = append(bullets, "- Saved patch: available")
	}
	return leftText(strings.Join(bullets, "\n"), maxLeftText)
}

func firstSummaryLine(s string, maxRunes int) string {
	s = strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(s, "\r", " "), "\n", " "))
	r := []rune(s)
	if len(r) > maxRunes && maxRunes > 1 {
		return string(r[:maxRunes-1]) + "…"
	}
	return s
}

func firstInterestingLogLine(tail string) string {
	var fallback string
	for _, raw := range strings.Split(tail, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "... [") {
			continue
		}
		if fallback == "" {
			fallback = line
		}
		lower := strings.ToLower(line)
		if strings.Contains(lower, "error") || strings.Contains(lower, "fail") || strings.Contains(lower, "panic") || strings.Contains(lower, "undefined:") {
			return line
		}
	}
	return fallback
}

// HasPatch verifies that task t's last run left a regular, non-empty saved
// patch in the worker's outputs for t's repository and ticket scope.
func (d Dirs) HasPatch(t task.Task) error {
	id := t.ID
	if !task.ValidID(id) {
		return fmt.Errorf("%q can't name a task", id)
	}
	root, err := os.OpenRoot(d.out(id))
	if err != nil {
		return fmt.Errorf("%s has no saved patch to continue from (its outputs are missing or pruned); use retry to start over", id)
	}
	defer root.Close()
	b, cut, err := readRegular(root, layout.ResultFile, maxResultReadBytes, false)
	if err != nil || cut {
		return fmt.Errorf("%s has no saved patch to continue from (its last result is missing or unreadable); use retry to start over", id)
	}
	var res task.Result
	if err := json.Unmarshal(b, &res); err != nil {
		return fmt.Errorf("%s has no saved patch to continue from (parse result.json: %v); use retry to start over", id, err)
	}
	if !strings.EqualFold(res.TaskID, id) {
		return fmt.Errorf("%s has no saved patch to continue from (result.json is for task %s, not %s); use retry to start over", id, res.TaskID, id)
	}
	name := path.Base(res.Patch)
	if res.Patch == "" || name == "" || name == "." || name == ".." {
		return fmt.Errorf("%s's last run left no saved patch; use retry to start over", id)
	}
	if !res.MatchesScope(t) {
		return fmt.Errorf("%s's saved patch is from an earlier repository or ticket scope; use retry to start over", id)
	}
	info, err := root.Lstat(name)
	if err != nil || !info.Mode().IsRegular() {
		return fmt.Errorf("%s's saved patch is missing; use retry to start over", id)
	}
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return fmt.Errorf("%s's saved patch could not be opened; use retry to start over", id)
	}
	defer f.Close()
	got, err := f.Stat()
	if err != nil || !os.SameFile(info, got) {
		return fmt.Errorf("%s's saved patch changed while checking it; use retry to start over", id)
	}
	if got.Size() <= 0 {
		return fmt.Errorf("%s's saved patch is empty; use retry to start over", id)
	}
	if got.Size() > maxSavedPatch {
		return fmt.Errorf("%s's saved patch exceeds %d bytes; use retry to start over", id, maxSavedPatch)
	}
	return nil
}

// logName is the file a result names in the outputs' logs, by its base name
// alone, so a result can't name one elsewhere.
func logName(name string) string { return layout.LogsDir + "/" + path.Base(name) }

func missingRoundLog(desc string, roundNum, totalRounds int) string {
	if totalRounds > 1 && roundNum > 0 {
		return fmt.Sprintf("%s (round %d)", desc, roundNum)
	}
	return desc
}

// findingTitle is a finding's title, or with none, the first line of what
// it says.
func findingTitle(f coderabbit.Finding) string {
	if f.Title != "" {
		return f.Title
	}
	body := f.Comment
	if body == "" {
		body = f.CodegenInstructions
	}
	title, _, _ := strings.Cut(strings.TrimSpace(body), "\n")
	return title
}

// readRegular reads name under root, a regular file and not a link, up to
// limit bytes: its start, or with tail its end. cut says it held more.
func readRegular(root *os.Root, name string, limit int64, tail bool) ([]byte, bool, error) {
	info, err := root.Lstat(name)
	if err != nil {
		return nil, false, err
	}
	if !info.Mode().IsRegular() {
		return nil, false, fmt.Errorf("%s is not a regular file", name)
	}
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	if got, err := f.Stat(); err != nil || !os.SameFile(info, got) {
		return nil, false, errors.New(name + " changed while it was read")
	}
	cut := info.Size() > limit
	if cut && tail {
		if _, err := f.Seek(info.Size()-limit, io.SeekStart); err != nil {
			return nil, false, err
		}
	}
	b, err := io.ReadAll(io.LimitReader(f, limit))
	return b, cut, err
}

// fromLineStart is b from its first whole line, where it has a line end:
// the end of a log, cut, starts with part of a line.
func fromLineStart(b []byte) []byte {
	if i := bytes.IndexByte(b, '\n'); i >= 0 {
		return b[i+1:]
	}
	return b
}

// toLineEnd is b through its last whole line, where it has a line end: the
// start of a patch, cut, ends with part of one.
func toLineEnd(b []byte) []byte {
	if i := bytes.LastIndexByte(b, '\n'); i >= 0 {
		return b[:i+1]
	}
	return b
}

// leftText is one piece of the worker's text, cut to n characters, and
// withheld whole where it looks like it holds a credential. A log is
// withheld whole too, not line by line: a private key spans lines, and its
// lines alone don't look like one.
func leftText(s string, n int) string {
	if len(secretscan.Found(s)) > 0 {
		return leftWithheld
	}
	return cutRunes(strings.ToValidUTF8(s, "�"), n)
}

// cutRunes is s cut to n characters.
func cutRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

func leftArtifactPath(p string) string {
	if !uiverify.ValidArtifactRelPath(p) || len(secretscan.Found(p)) > 0 {
		return ""
	}
	return p
}

// leftUIVerification copies a verification result into a scrubbed, bounded
// copy matching Left's text-withholding contract.
func leftUIVerification(in *uiverify.Result) *uiverify.Result {
	if in == nil {
		return nil
	}
	out := &uiverify.Result{
		Provider:       leftText(in.Provider, maxLeftModeRunes),
		Platform:       leftText(in.Platform, maxLeftModeRunes),
		Phase:          leftText(in.Phase, maxLeftModeRunes),
		Status:         leftText(in.Status, maxLeftModeRunes),
		Summary:        leftText(in.Summary, maxLeftText),
		ModelID:        leftText(in.ModelID, maxLeftModeRunes),
		ElapsedSeconds: in.ElapsedSeconds,
		Artifacts: uiverify.ArtifactManifest{
			Video:      leftArtifactPath(in.Artifacts.Video),
			VideoBytes: in.Artifacts.VideoBytes,
			HarnessLog: leftArtifactPath(in.Artifacts.HarnessLog),
			StepsLog:   leftArtifactPath(in.Artifacts.StepsLog),
		},
	}
	for _, w := range in.Warnings {
		out.Warnings = append(out.Warnings, leftText(w, maxLeftText))
	}
	for _, c := range in.Criteria {
		var ev []string
		for _, f := range c.EvidenceFiles {
			if clean := leftArtifactPath(f); clean != "" {
				ev = append(ev, clean)
			}
		}
		out.Criteria = append(out.Criteria, uiverify.CriterionVerdict{
			ID:            leftText(c.ID, maxLeftModeRunes),
			Status:        leftText(c.Status, maxLeftModeRunes),
			Observed:      leftText(c.Observed, maxLeftText),
			Deviation:     leftText(c.Deviation, maxLeftText),
			EvidenceFiles: ev,
			ExecutedFlow:  leftArtifactPath(c.ExecutedFlow),
		})
	}
	for _, s := range in.Artifacts.Screenshots {
		clean := leftArtifactPath(s.Path)
		if clean == "" {
			continue
		}
		out.Artifacts.Screenshots = append(out.Artifacts.Screenshots, uiverify.ScreenshotMeta{
			Path:       clean,
			Label:      leftText(s.Label, maxLeftText),
			CapturedBy: leftText(s.CapturedBy, maxLeftModeRunes),
			SizeBytes:  s.SizeBytes,
		})
	}
	for _, f := range in.Artifacts.Flows {
		if clean := leftArtifactPath(f); clean != "" {
			out.Artifacts.Flows = append(out.Artifacts.Flows, clean)
		}
	}
	return out
}
