package page

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

type gaugeView struct {
	Label  string
	Text   string
	Sub    string
	Level  string
	Value  int64
	Cap    int64
	HasCap bool
}

type liveView struct {
	RunProgress
	Elapsed        string
	SourceLabel    string
	HasStep        bool
	StepNum        int
	LastStep       string
	Gauges         []gaugeView
	RoundRows      []roundRow
	AddressingRows []addressingRow
	QueueNote      string
}

type planView struct {
	PlanProgress
	Elapsed string
	HasStep bool
	StepNum int
}

type activeBanner struct {
	Title       string
	Mode        string
	Stage       string
	Step        string
	Elapsed     string
	RoundTokens string
}

func buildActiveRunBanner(nowTime time.Time, row Row, prog RunProgress, passNum int) activeBanner {
	stage := prog.Stage
	if stage == "" {
		stage = "running"
	}
	title := fmt.Sprintf("Pass %d · Round %d", passNum, max(prog.Round, 1))
	if prog.Round <= 0 {
		title = fmt.Sprintf("Pass %d · %s", passNum, stage)
	}
	step := activeBannerStep(prog)
	var elapsedText string
	if !prog.StartedAt.IsZero() {
		elapsed := nowTime.Sub(prog.StartedAt)
		if elapsed < 0 {
			elapsed = 0
		}
		elapsedText = briefDur(elapsed)
		if prog.MaxDuration > 0 {
			elapsedText += " / " + briefDur(prog.MaxDuration)
		}
	}
	return activeBanner{
		Title:       title,
		Mode:        activePassMode(row, prog),
		Stage:       stage,
		Step:        step,
		Elapsed:     elapsedText,
		RoundTokens: formatUsageLine(activeRoundUsage(prog)),
	}
}

func activeBannerStep(prog RunProgress) string {
	switch prog.Stage {
	case string(task.StageChecks):
		if prog.CurrentCheck != "" {
			if prog.CheckTotal > 0 {
				return fmt.Sprintf("check %d/%d: %s", prog.CheckIndex, prog.CheckTotal, prog.CurrentCheck)
			}
			return "check: " + prog.CurrentCheck
		}
		return "running checks"
	case string(task.StageReview):
		if prog.RateLimitWait != "" {
			return "review rate limit: " + prog.RateLimitWait
		}
		if prog.ReviewAttempt > 0 {
			return fmt.Sprintf("review #%d", prog.ReviewAttempt)
		}
		return "running CodeRabbit review"
	}
	if prog.StepBreadcrumb != "" {
		return prog.StepBreadcrumb
	}
	if prog.StepIndex != nil {
		s := fmt.Sprintf("step %d", *prog.StepIndex)
		if prog.StepTool != "" {
			s += " " + prog.StepTool
		}
		if prog.StepTarget != "" {
			s += " " + prog.StepTarget
		}
		return s
	}
	if prog.StepTool != "" {
		return prog.StepTool
	}
	if prog.AgentReason != "" {
		return prog.AgentReason
	}
	return prog.Stage
}

func buildActivePlanBanner(nowTime time.Time, pp PlanProgress) activeBanner {
	stage := pp.Stage
	if stage == "" {
		stage = task.StagePlanning
	}
	var elapsedText string
	if !pp.StartedAt.IsZero() {
		elapsed := nowTime.Sub(pp.StartedAt)
		if elapsed < 0 {
			elapsed = 0
		}
		elapsedText = briefDur(elapsed)
	}
	step := pp.StepBreadcrumb
	if step == "" && pp.StepIndex != nil {
		step = fmt.Sprintf("step %d", *pp.StepIndex)
		if pp.StepTool != "" {
			step += " " + pp.StepTool
		}
	} else if step == "" && pp.StepTool != "" {
		step = pp.StepTool
	}
	return activeBanner{
		Title:   "Active " + stage + " pass",
		Mode:    stage,
		Stage:   stage,
		Step:    step,
		Elapsed: elapsedText,
	}
}

func buildLiveView(nowTime time.Time, prog RunProgress, running bool, waiting int) liveView {
	lv := liveView{
		RunProgress:    prog,
		Gauges:         buildGauges(nowTime, prog),
		RoundRows:      buildRoundRows(nowTime, prog.Rounds, &prog),
		AddressingRows: buildAddressingRows(prog.TaskID, prog.Addressing),
	}
	if !prog.StartedAt.IsZero() {
		elapsed := nowTime.Sub(prog.StartedAt)
		if elapsed < 0 {
			elapsed = 0
		}
		lv.Elapsed = briefDur(elapsed)
	}
	if prog.SourceDir == "out.stage" || prog.Resume {
		lv.SourceLabel = "out.stage (Continue)"
	} else {
		lv.SourceLabel = "out"
	}
	if prog.StepIndex != nil {
		lv.HasStep = true
		lv.StepNum = *prog.StepIndex
	}
	if prog.LastStepUsage != nil {
		lv.LastStep = formatUsageLine(*prog.LastStepUsage)
	}
	switch {
	case running:
		lv.QueueNote = "claimed by a worker slot"
	case waiting > 0:
		lv.QueueNote = fmt.Sprintf("waiting %d in line", waiting)
	}
	return lv
}

func buildPlanView(nowTime time.Time, pp PlanProgress) planView {
	pv := planView{PlanProgress: pp}
	if !pp.StartedAt.IsZero() {
		elapsed := nowTime.Sub(pp.StartedAt)
		if elapsed < 0 {
			elapsed = 0
		}
		pv.Elapsed = briefDur(elapsed)
	}
	if pp.StepIndex != nil {
		pv.HasStep = true
		pv.StepNum = *pp.StepIndex
	}
	return pv
}

func buildGauges(nowTime time.Time, p RunProgress) []gaugeView {
	var out []gaugeView
	if !p.StartedAt.IsZero() || p.MaxDuration > 0 {
		var elapsed time.Duration
		if !p.StartedAt.IsZero() {
			elapsed = nowTime.Sub(p.StartedAt)
			if elapsed < 0 {
				elapsed = 0
			}
		}
		text := briefDur(elapsed)
		if p.MaxDuration > 0 {
			text += " / " + briefDur(p.MaxDuration)
		}
		out = append(out, gaugeView{
			Label:  "Time",
			Text:   text,
			Level:  gaugeLevel(int64(elapsed.Seconds()), int64(p.MaxDuration.Seconds())),
			Value:  int64(elapsed.Seconds()),
			Cap:    int64(p.MaxDuration.Seconds()),
			HasCap: p.MaxDuration > 0,
		})
	}
	if p.MaxCheckFixes > 0 || p.CheckFixes > 0 {
		text := strconv.Itoa(p.CheckFixes)
		if p.MaxCheckFixes > 0 {
			text += " / " + strconv.Itoa(p.MaxCheckFixes)
		}
		out = append(out, gaugeView{
			Label:  "Check fixes",
			Text:   text,
			Level:  gaugeLevel(int64(p.CheckFixes), int64(p.MaxCheckFixes)),
			Value:  int64(p.CheckFixes),
			Cap:    int64(p.MaxCheckFixes),
			HasCap: p.MaxCheckFixes > 0,
		})
	}
	u := p.Usage.Clamp()
	usedTokens := u.Input + u.Output
	if p.MaxTokens > 0 || usedTokens > 0 || hasNonZeroUsage(u) {
		text := thousands(usedTokens)
		if p.MaxTokens > 0 {
			text += " / " + thousands(p.MaxTokens)
		}
		out = append(out, gaugeView{
			Label:  "Tokens (in + out)",
			Text:   text,
			Sub:    formatUsageLine(u),
			Level:  gaugeLevel(usedTokens, p.MaxTokens),
			Value:  usedTokens,
			Cap:    p.MaxTokens,
			HasCap: p.MaxTokens > 0,
		})
	}
	return out
}

func gaugeLevel(val, capVal int64) string {
	if capVal <= 0 || val <= 0 {
		return ""
	}
	pct := (val * 100) / capVal
	if pct >= 90 {
		return "high"
	}
	if pct >= 75 {
		return "warn"
	}
	return ""
}

// FormatRunSummary formats a live RunProgress into a concise one-line summary
// (head), compact budget indicator (budget), and trailing reason (tail), suitable
// for both the orchestrator CLI list command and the web UI.
func FormatRunSummary(nowTime time.Time, p RunProgress) (head, budget, tail string) {
	var parts []string
	if p.Round > 0 {
		parts = append(parts, fmt.Sprintf("round %d", p.Round))
	}
	switch p.Stage {
	case task.StageAgent:
		step := task.StageAgent
		if p.StepIndex != nil {
			step += " step " + strconv.Itoa(*p.StepIndex)
		}
		if p.StepTool != "" {
			step += " " + short(30, p.StepTool)
		}
		parts = append(parts, step)
		if p.AgentReason != "" {
			tail = short(60, p.AgentReason)
		}
	case task.StageChecks:
		if p.CurrentCheck != "" {
			if p.CheckTotal > 0 {
				parts = append(parts, fmt.Sprintf("check %d/%d %s", p.CheckIndex, p.CheckTotal, short(36, p.CurrentCheck)))
			} else {
				parts = append(parts, "check "+short(36, p.CurrentCheck))
			}
		} else {
			parts = append(parts, task.StageChecks)
		}
	case task.StageReview:
		rev := task.StageReview
		if p.ReviewAttempt > 0 {
			rev += fmt.Sprintf(" #%d", p.ReviewAttempt)
		}
		parts = append(parts, rev)
		if p.RateLimitWait != "" {
			tail = "rate limit: " + short(50, p.RateLimitWait)
		} else if len(p.ReviewFindings) > 0 {
			tail = fmt.Sprintf("%d finding(s)", len(p.ReviewFindings))
		}
	default:
		if p.Stage != "" {
			parts = append(parts, p.Stage)
		}
	}
	head = strings.Join(parts, " · ")

	var bparts []string
	if !p.StartedAt.IsZero() {
		elapsed := nowTime.Sub(p.StartedAt)
		if elapsed < 0 {
			elapsed = 0
		}
		if !p.UpdatedAt.IsZero() && p.UpdatedAt.After(p.StartedAt) {
			stepElapsed := nowTime.Sub(p.UpdatedAt)
			if stepElapsed < 0 {
				stepElapsed = 0
			}
			bparts = append(bparts, briefDur(stepElapsed))
		}
		durText := briefDur(elapsed)
		if p.MaxDuration > 0 {
			durText += "/" + briefDur(p.MaxDuration)
		}
		bparts = append(bparts, durText)
	}
	if p.Resume {
		bparts = append(bparts, "continue")
	}
	budget = strings.Join(bparts, " · ")
	return head, budget, tail
}

// FormatPlanSummary formats an active PlanProgress into a concise head and
// elapsed budget indicator.
func FormatPlanSummary(nowTime time.Time, p PlanProgress) (head, budget string) {
	var parts []string
	if p.Stage != "" {
		parts = append(parts, p.Stage)
	} else {
		parts = append(parts, task.StagePlanning)
	}
	if p.StepIndex != nil {
		step := "step " + strconv.Itoa(*p.StepIndex)
		if p.StepTool != "" {
			step += " " + short(30, p.StepTool)
		}
		parts = append(parts, step)
	} else if p.StepTool != "" {
		parts = append(parts, short(30, p.StepTool))
	}
	head = strings.Join(parts, " · ")
	if !p.StartedAt.IsZero() {
		elapsed := nowTime.Sub(p.StartedAt)
		if elapsed < 0 {
			elapsed = 0
		}
		budget = briefDur(elapsed)
	}
	return head, budget
}

// FormatRunLine joins FormatRunSummary into one concise CLI summary string.
func FormatRunLine(nowTime time.Time, p RunProgress) string {
	head, budget, tail := FormatRunSummary(nowTime, p)
	out := head
	if budget != "" {
		if out != "" {
			out += " "
		}
		out += "(" + budget + ")"
	}
	if tail != "" {
		if out != "" {
			out += " — "
		}
		out += tail
	}
	return out
}

// FormatPlanLine joins FormatPlanSummary into one concise CLI summary string.
func FormatPlanLine(nowTime time.Time, p PlanProgress) string {
	head, budget := FormatPlanSummary(nowTime, p)
	if budget == "" {
		return head
	}
	return head + " (" + budget + ")"
}

// ActiveTaskID resolves the active task ID for a Queued or Fixing record from
// the record and current queue snapshot.
func ActiveTaskID(recID string, taskID string, pr int, repo string, isFixing bool, snapPending, snapClaimed []string) string {
	return activeTaskIDWithDone(recID, taskID, pr, repo, isFixing, snapPending, snapClaimed, nil)
}

func activeTaskIDWithDone(recID string, taskID string, pr int, repo string, isFixing bool, snapPending, snapClaimed, snapDone []string) string {
	if !isFixing {
		if taskID != "" {
			return taskID
		}
		return recID
	}
	if taskID != "" {
		lower := strings.ToLower(taskID)
		if slices.Contains(snapClaimed, lower) || slices.Contains(snapPending, lower) || slices.Contains(snapDone, lower) || strings.Contains(lower, "-r") {
			return taskID
		}
	}
	for _, list := range [][]string{snapClaimed, snapPending, snapDone} {
		for _, entry := range list {
			if recID != "" && strings.HasPrefix(entry, strings.ToLower(recID)+"-r") {
				return recID + entry[len(strings.ToLower(recID)):]
			}
			if pr > 0 && repo != "" && strings.HasPrefix(entry, fmt.Sprintf("%s-pr%d-r", strings.ToLower(repo), pr)) {
				return entry
			}
		}
	}
	if taskID != "" {
		return taskID
	}
	if pr > 0 && repo != "" {
		return fmt.Sprintf("%s-pr%d-r1", strings.ToLower(repo), pr)
	}
	return ""
}

func briefDur(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	d = d.Round(time.Second)
	if d < time.Minute {
		return fmt.Sprintf("%ds", int(d.Seconds()))
	}
	if d < time.Hour {
		m := int(d / time.Minute)
		s := int((d % time.Minute) / time.Second)
		if s == 0 {
			return fmt.Sprintf("%dm", m)
		}
		return fmt.Sprintf("%dm %ds", m, s)
	}
	h := int(d / time.Hour)
	m := int((d % time.Hour) / time.Minute)
	if m == 0 {
		return fmt.Sprintf("%dh", h)
	}
	return fmt.Sprintf("%dh %dm", h, m)
}
