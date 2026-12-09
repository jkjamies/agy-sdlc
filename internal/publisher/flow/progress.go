package flow

import (
	"cmp"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

// RoundSummary is the scrubbed summary of one worker round for display.
type RoundSummary struct {
	N            int
	AgentSeconds float64
	Tokens       int64
	Usage        task.Usage
	Checks       []LeftCheck
	Failed       string // the first check that failed in this round, if one did
	Tail         string // the end of its log, from a line's start
	TailAt       string // where its log is
	Review       *LeftReview
	Verdict      string
}

// LeftReview summarizes one completed CodeRabbit review pass in a round.
type LeftReview struct {
	Seconds    float64
	Clean      bool
	Blocking   int
	BySeverity map[string]int
	Incomplete string
	Findings   []LeftFinding
}

// Progress is the scrubbed live snapshot of an active worker run, read from
// out.stage/progress.json (during Resume) or out/progress.json.
type Progress struct {
	TaskID         string
	Issued         time.Time
	Repo           string
	Resume         bool
	Mode           string
	Model          task.Model
	SourceDir      string // "out.stage" or "out"
	StartedAt      time.Time
	UpdatedAt      time.Time
	MaxDuration    time.Duration
	Round          int
	MaxRounds      int
	ReviewsUsed    int
	ReviewStats    task.ReviewStats
	CheckFixes     int
	MaxCheckFixes  int
	TotalTokens    int64
	MaxTokens      int64
	Usage          task.Usage
	RoundTokens    int64
	RoundUsage     task.Usage
	LastStepUsage  *task.Usage
	AgentSeconds   float64
	CheckSeconds   float64
	ReviewSeconds  float64
	Stage          string
	ConversationID string
	AgentReason    string
	StepIndex      *int
	StepState      string
	StepTool       string
	StepTarget     string
	StepBreadcrumb string
	CheckIndex     int
	CheckTotal     int
	CurrentCheck   string
	RoundChecks    []LeftCheck
	ReviewAttempt  int
	ReviewCounts   map[string]int
	ReviewFindings []LeftFinding
	Addressing     []task.ProgressItem
	RateLimitWait  string
	ActiveLog      string
	ActiveLogAt    string
	ActiveTail     string
	ActiveTailCut  bool
	Rounds         []RoundSummary
}

// PlanProgress is the scrubbed live snapshot of an active route, triage, or
// planning pass read from <state>/plans/<id>.progress.json.
type PlanProgress struct {
	RecordID       string
	Stage          string
	StartedAt      time.Time
	UpdatedAt      time.Time
	StepLog        string
	StepIndex      *int
	StepTool       string
	StepBreadcrumb string
	Steps          string
	StepsAt        string
}

// QueueState reports where a task sits in the worker queue snapshot.
type QueueState string

const (
	// QueueUnknown means no queue item matched the task ID.
	QueueUnknown QueueState = ""
	// QueueWaiting means the task is pending pickup by a worker slot.
	QueueWaiting QueueState = "waiting"
	// QueueClaimed means a worker slot has claimed the task.
	QueueClaimed QueueState = "claimed"
)

// ActiveRecord holds the record fields ActiveTaskID needs to resolve a live
// worker task ID from a queue snapshot without depending on store.Record.
type ActiveRecord struct {
	RecordID string
	State    string
	TaskID   string
	Repo     string
	PR       int
}

// ActiveTaskID resolves the worker task ID for an active queued or fixing
// record using live queue items first when present.
func ActiveTaskID(rec ActiveRecord, snap queue.Snapshot) string {
	switch rec.State {
	case "queued":
		if rec.TaskID != "" {
			return rec.TaskID
		}
		return rec.RecordID
	case "fixing":
		if rec.TaskID != "" && (TaskQueueStatus(rec.TaskID, snap) != QueueUnknown || strings.Contains(strings.ToLower(rec.TaskID), "-r")) {
			return rec.TaskID
		}
		for _, item := range snap.Claimed {
			if id, ok := matchFixingEntry(rec, item.TaskID); ok {
				return id
			}
		}
		for _, item := range snap.Pending {
			if id, ok := matchFixingEntry(rec, item.TaskID); ok {
				return id
			}
		}
		if rec.TaskID != "" {
			return rec.TaskID
		}
		if rec.PR > 0 && repoconfig.ValidName(rec.Repo) {
			return fmt.Sprintf("%s-pr%d-r1", strings.ToLower(rec.Repo), rec.PR)
		}
		return ""
	default:
		return ""
	}
}

func matchFixingEntry(rec ActiveRecord, entryID string) (string, bool) {
	lower := strings.ToLower(entryID)
	if rec.RecordID != "" {
		prefix := strings.ToLower(rec.RecordID) + "-r"
		if strings.HasPrefix(lower, prefix) {
			return rec.RecordID + lower[len(strings.ToLower(rec.RecordID)):], true
		}
	}
	if rec.PR > 0 && repoconfig.ValidName(rec.Repo) {
		prefix := fmt.Sprintf("%s-pr%d-r", strings.ToLower(rec.Repo), rec.PR)
		if strings.HasPrefix(lower, prefix) {
			return entryID, true
		}
	}
	return "", false
}

// TaskQueueStatus reports whether taskID is claimed by a slot or waiting in the
// pending queue in snap.
func TaskQueueStatus(taskID string, snap queue.Snapshot) QueueState {
	if taskID == "" {
		return QueueUnknown
	}
	want := strings.ToLower(taskID)
	for _, item := range snap.Claimed {
		if strings.ToLower(item.TaskID) == want {
			return QueueClaimed
		}
	}
	for _, item := range snap.Pending {
		if strings.ToLower(item.TaskID) == want {
			return QueueWaiting
		}
	}
	return QueueUnknown
}

// Progress reads the live progress snapshot for taskID, checking out.stage
// (used by active Continue runs) before out. It degrades cleanly with ok=false
// when no active progress file is present.
func (d Dirs) Progress(taskID string) (Progress, bool, error) {
	if !task.ValidID(taskID) {
		return Progress{}, false, fmt.Errorf("%q can't name a task", taskID)
	}
	base := d.Outputs.For(taskID)
	candidates := []struct {
		dir  string
		name string
	}{
		{dir: filepath.Join(base.State, "out.stage"), name: "out.stage"},
		{dir: base.Out, name: "out"},
	}
	for _, cand := range candidates {
		root, err := os.OpenRoot(cand.dir)
		if err != nil {
			continue
		}
		p, ok, err := readProgressFromRoot(root, taskID, cand.dir, cand.name)
		_ = root.Close()
		if err != nil {
			return Progress{}, false, err
		}
		if ok {
			return p, true, nil
		}
	}
	return Progress{}, false, nil
}

func readProgressFromRoot(root *os.Root, taskID, dirPath, sourceDir string) (Progress, bool, error) {
	if _, err := root.Lstat(layout.ResultFile); err == nil {
		return Progress{}, false, nil
	}
	b, cut, err := readRegular(root, "progress.json", maxResultReadBytes, false)
	if err != nil || cut {
		return Progress{}, false, nil
	}
	var raw task.Progress
	if err := json.Unmarshal(b, &raw); err != nil {
		return Progress{}, false, fmt.Errorf("%s's progress: %s", taskID, leftText(err.Error(), maxLeftText))
	}
	p := Progress{
		TaskID:         taskID,
		Issued:         raw.Issued,
		Repo:           leftText(raw.Repo, 100),
		Resume:         raw.Resume,
		Mode:           leftText(raw.Mode, 40),
		Model:          scrubModel(raw.Model),
		SourceDir:      sourceDir,
		StartedAt:      raw.StartedAt,
		UpdatedAt:      raw.UpdatedAt,
		MaxDuration:    raw.MaxDuration,
		Round:          raw.Round,
		MaxRounds:      raw.MaxRounds,
		ReviewsUsed:    raw.ReviewsUsed,
		ReviewStats:    clampReviewStats(raw.ReviewStats),
		CheckFixes:     raw.CheckFixes,
		MaxCheckFixes:  raw.MaxCheckFixes,
		TotalTokens:    raw.TotalTokens,
		MaxTokens:      raw.MaxTokens,
		Usage:          raw.Usage.Clamp(),
		RoundTokens:    max(raw.RoundTokens, 0),
		RoundUsage:     raw.RoundUsage.Clamp(),
		AgentSeconds:   clampSeconds(raw.AgentSeconds),
		CheckSeconds:   clampSeconds(raw.CheckSeconds),
		ReviewSeconds:  clampSeconds(raw.ReviewSeconds),
		Stage:          leftText(raw.Stage, 32),
		ConversationID: leftText(raw.ConversationID, 64),
		AgentReason:    leftText(raw.AgentReason, maxLeftText),
		StepIndex:      raw.StepIndex,
		StepState:      leftText(raw.StepState, 32),
		StepTool:       leftText(raw.StepTool, 64),
		StepTarget:     leftText(raw.StepTarget, 128),
		StepBreadcrumb: leftText(raw.StepBreadcrumb, 256),
		CheckIndex:     raw.CheckIndex,
		CheckTotal:     raw.CheckTotal,
		CurrentCheck:   leftText(raw.CurrentCheck, 100),
		RoundChecks:    scrubChecks(raw.RoundChecks),
		ReviewAttempt:  raw.ReviewAttempt,
		ReviewCounts:   scrubCounts(raw.ReviewCounts),
		ReviewFindings: scrubProgressFindings(raw.ReviewFindings),
		Addressing:     scrubProgressAddressing(raw.Addressing),
		RateLimitWait:  leftText(raw.RateLimitWait, 120),
		Rounds:         summarizeRounds(raw.Rounds),
	}
	if raw.LastStepUsage != nil {
		u := raw.LastStepUsage.Clamp()
		if u.Input > 0 || u.Output > 0 || u.Thinking > 0 || u.CacheRead > 0 {
			p.LastStepUsage = &u
		}
	}
	if raw.ActiveLog != "" {
		name := logName(raw.ActiveLog)
		p.ActiveLog = leftText(name, 128)
		p.ActiveLogAt = filepath.Join(dirPath, filepath.FromSlash(name))
		if tail, tailCut, err := readRegular(root, name, maxLeftTail, true); err == nil {
			if tailCut {
				tail = fromLineStart(tail)
			}
			p.ActiveTail = leftText(string(tail), maxLeftTail)
			p.ActiveTailCut = tailCut && p.ActiveTail != leftWithheld
		}
	}
	return p, true, nil
}

// PlanProgress reads the live planning, triage, or routing progress snapshot
// for recordID under <state>/plans/.
func (d Dirs) PlanProgress(recordID string) (PlanProgress, bool, error) {
	id := strings.ToLower(strings.TrimSpace(recordID))
	if !task.ValidID(id) {
		return PlanProgress{}, false, fmt.Errorf("%q can't name a record", recordID)
	}
	plansDir := filepath.Join(d.Outputs.State, layout.PlansDir)
	root, err := os.OpenRoot(plansDir)
	if err != nil {
		return PlanProgress{}, false, nil
	}
	defer root.Close()
	b, cut, err := readRegular(root, id+".progress.json", maxResultReadBytes, false)
	if err != nil || cut {
		return PlanProgress{}, false, nil
	}
	var raw task.PlanProgress
	if err := json.Unmarshal(b, &raw); err != nil {
		return PlanProgress{}, false, fmt.Errorf("%s's plan progress: %s", recordID, leftText(err.Error(), maxLeftText))
	}
	p := PlanProgress{
		RecordID:       leftText(cmp.Or(raw.RecordID, recordID), 64),
		Stage:          leftText(raw.Stage, 32),
		StartedAt:      raw.StartedAt,
		UpdatedAt:      raw.UpdatedAt,
		StepIndex:      raw.StepIndex,
		StepTool:       leftText(raw.StepTool, 64),
		StepBreadcrumb: leftText(raw.StepBreadcrumb, 256),
	}
	if raw.StepLog != "" {
		stepName := path.Base(raw.StepLog)
		if strings.HasPrefix(strings.ToLower(stepName), id+"-") && strings.HasSuffix(stepName, ".steps.log") {
			p.StepLog = leftText(stepName, 128)
			p.StepsAt = filepath.Join(plansDir, stepName)
			if tail, tailCut, err := readRegular(root, stepName, maxLeftTail, true); err == nil {
				if tailCut {
					tail = fromLineStart(tail)
				}
				p.Steps = leftText(string(tail), maxLeftTail)
			}
		}
	}
	return p, true, nil
}

func summarizeRounds(rounds []task.RoundSummary) []RoundSummary {
	if len(rounds) == 0 {
		return nil
	}
	out := make([]RoundSummary, 0, len(rounds))
	for _, r := range rounds {
		rs := RoundSummary{
			N:            r.N,
			AgentSeconds: r.AgentSeconds,
			Tokens:       r.Tokens,
			Usage:        r.Usage.Clamp(),
			Checks:       scrubChecks(r.Checks),
			Verdict:      leftText(r.Verdict, 200),
		}
		if r.Review != nil {
			rs.Review = &LeftReview{
				Seconds:    r.Review.Seconds,
				Clean:      r.Review.Clean,
				Blocking:   r.Review.Blocking,
				BySeverity: scrubCounts(r.Review.BySeverity),
				Incomplete: leftText(r.Review.Incomplete, 300),
			}
		}
		out = append(out, rs)
	}
	return out
}

func scrubChecks(checks []task.CheckResult) []LeftCheck {
	if len(checks) == 0 {
		return nil
	}
	out := make([]LeftCheck, 0, len(checks))
	for _, c := range checks {
		out = append(out, LeftCheck{Name: leftText(c.Name, maxLeftCheckNameRunes), OK: c.OK, Seconds: c.Seconds})
	}
	return out
}

func scrubCounts(counts map[string]int) map[string]int {
	if len(counts) == 0 {
		return nil
	}
	out := make(map[string]int, len(counts))
	for k, v := range counts {
		out[leftText(k, 32)] = v
	}
	return out
}

func scrubProgressFindings(findings []task.ProgressFinding) []LeftFinding {
	if len(findings) == 0 {
		return nil
	}
	out := make([]LeftFinding, 0, min(len(findings), maxLeftFindings))
	for _, f := range findings {
		if len(out) == maxLeftFindings {
			break
		}
		out = append(out, LeftFinding{
			Severity: leftText(strings.ToLower(strings.TrimSpace(f.Severity)), maxLeftSeverityRunes),
			File:     leftText(f.File, maxLeftText),
			Line:     f.Line,
			Title:    leftText(f.Title, maxLeftText),
		})
	}
	return out
}

func scrubProgressAddressing(items []task.ProgressItem) []task.ProgressItem {
	if len(items) == 0 {
		return nil
	}
	out := make([]task.ProgressItem, 0, min(len(items), task.MaxProgressAddressing))
	detailBudget := task.MaxProgressDetailTotalRunes
	for _, it := range items {
		if len(out) == task.MaxProgressAddressing {
			break
		}
		out = append(out, task.ProgressItem{
			Kind:     leftAddressingField(it.Kind, 32, true),
			Severity: leftAddressingField(it.Severity, 20, true),
			Where:    leftAddressingField(it.Where, task.MaxProgressItemRunes, false),
			Summary:  leftAddressingField(it.Summary, task.MaxProgressItemRunes, false),
			Detail:   leftAddressingDetail(it.Detail, &detailBudget),
		})
	}
	return out
}

func leftAddressingField(s string, n int, lower bool) string {
	if len(secretscan.Found(s)) > 0 {
		return leftWithheld
	}
	clean := strings.ToValidUTF8(s, "")
	if lower {
		clean = strings.ToLower(strings.TrimSpace(clean))
	}
	norm := task.ClipProgressLine(clean, utf8.RuneCountInString(clean))
	if len(secretscan.Found(norm)) > 0 {
		return leftWithheld
	}
	return task.ClipProgressLine(norm, n)
}

func leftAddressingDetail(s string, budget *int) string {
	if s == "" || budget == nil || *budget <= 0 {
		return ""
	}
	if len(secretscan.Found(s)) > 0 {
		return consumeWithheldDetail(budget)
	}
	clean := strings.ToValidUTF8(s, "")
	n := utf8.RuneCountInString(clean)
	norm := task.ClipProgressDetail(clean, n)
	if norm == "" {
		return ""
	}
	if len(secretscan.Found(norm)) > 0 || len(secretscan.Found(task.ClipProgressLine(clean, n))) > 0 {
		return consumeWithheldDetail(budget)
	}
	limit := min(task.MaxProgressDetailRunes, *budget)
	clipped := task.ClipProgressDetail(norm, limit)
	*budget -= utf8.RuneCountInString(clipped)
	return clipped
}

func consumeWithheldDetail(budget *int) string {
	n := utf8.RuneCountInString(leftWithheld)
	if *budget < n {
		return ""
	}
	*budget -= n
	return leftWithheld
}

func scrubModel(m task.Model) task.Model {
	return task.Model{
		ID:     leftText(m.ID, 120),
		Label:  leftText(m.Label, 120),
		Effort: leftText(m.Effort, 32),
	}
}

func clampReviewStats(s task.ReviewStats) task.ReviewStats {
	return task.ReviewStats{
		CLIReviews: max(s.CLIReviews, 0),
		Critical:   max(s.Critical, 0),
		Major:      max(s.Major, 0),
		Minor:      max(s.Minor, 0),
		Nitpick:    max(s.Nitpick, 0),
		Accepted:   max(s.Accepted, 0),
		Rejected:   max(s.Rejected, 0),
		Escalated:  max(s.Escalated, 0),
	}
}

func clampSeconds(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0
	}
	return v
}
