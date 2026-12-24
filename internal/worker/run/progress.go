package run

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jkjamies/agy-sdlc/internal/platform/agy"
	"github.com/jkjamies/agy-sdlc/internal/platform/coderabbit"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/validator/validator"
	"github.com/jkjamies/agy-sdlc/internal/worker/turn"
	"github.com/jkjamies/agy-sdlc/internal/worker/workspace"
)

const maxProgressFindings = 50

func (r *runner) initProgress() {
	now := time.Now()
	r.progMu.Lock()
	r.prog = task.Progress{
		TaskID:         r.t.ID,
		Issued:         r.t.Issued,
		Repo:           r.t.Repo,
		Resume:         r.t.Resume,
		Mode:           r.t.PassMode(),
		StartedAt:      r.res.StartedAt,
		UpdatedAt:      now,
		StageStartedAt: now,
		MaxDuration:    r.t.Budget.Duration(),
		MaxRounds:      r.t.Budget.MaxRounds(),
		MaxCheckFixes:  r.t.Budget.CheckFixes(),
		MaxTokens:      r.t.Budget.Tokens(),
		Stage:          task.StageCloning,
	}
	r.writeProgressLocked()
	r.progMu.Unlock()
}

func (r *runner) initialAgentReason() string {
	if r.t.Kind == task.KindResolve {
		if r.ws.IsMergeSync() {
			return "merging " + r.t.BaseRef
		}
		if r.t.PR != nil && len(r.t.PR.Checks) > 0 && len(r.t.PR.Threads) == 0 && len(r.t.PR.Comments) == 0 {
			return "fixing PR CI checks"
		}
		return "resolving PR feedback"
	}
	if r.t.Resume {
		return "continuing from saved checkpoint"
	}
	return "implementing ticket"
}

func (r *runner) setStage(stage, logRel string) {
	r.updateProgress(true, func(p *task.Progress) {
		p.Stage = stage
		p.ActiveLog = logRel
	})
}

func (r *runner) beginRoundProgress(n int, conv, logRel string) {
	r.updateProgress(true, func(p *task.Progress) {
		r.roundTokens = 0
		r.roundUsage = task.Usage{}
		r.intraTokens = 0
		r.intraUsage = task.Usage{}
		p.Round = n
		p.Stage = task.StageAgent
		p.ConversationID = conv
		p.AgentReason = r.activeReason
		p.ActiveLog = logRel
		p.StepIndex = nil
		p.StepState = ""
		p.StepTool = ""
		p.StepTarget = ""
		p.StepBreadcrumb = ""
		p.LastStepUsage = nil
		p.CheckIndex = 0
		p.CheckTotal = 0
		p.CurrentCheck = ""
		p.RoundChecks = nil
		p.ReviewAttempt = 0
		p.ReviewFindings = nil
		p.ReviewCounts = nil
		p.RateLimitWait = ""
		p.Addressing = slices.Clone(r.activeAddressing)
	})
}

func buildResolveAddressing(pr *task.PullRequest) []task.ProgressItem {
	if pr == nil {
		return nil
	}
	var items []task.ProgressItem
	detailBudget := task.MaxProgressDetailTotalRunes
	add := func(kind, where, summary, detail string) bool {
		if len(items) >= task.MaxProgressAddressing {
			return false
		}
		items = append(items, task.ProgressItem{
			Kind:    kind,
			Where:   task.ClipProgressLine(where, task.MaxProgressItemRunes),
			Summary: summary,
			Detail:  detail,
		})
		return true
	}
	for _, th := range pr.Threads {
		where := validator.ScrubFindingText(strings.TrimPrefix(strings.ReplaceAll(strings.TrimSpace(th.Path), "\\", "/"), "./"))
		if where != "" && where != "[credential withheld]" && th.Line > 0 {
			where = fmt.Sprintf("%s:%d", where, th.Line)
		} else if where == "" {
			where = validator.ScrubFindingText(strings.TrimSpace(th.ID))
		}
		summary, rawDetail := formatThreadAddressing(th.Asks)
		detail := clipResolveDetail(rawDetail, summary, &detailBudget)
		if !add("thread", where, summary, detail) {
			return items
		}
	}
	for _, c := range pr.Comments {
		where := validator.ScrubFindingText(strings.TrimSpace(c.Author))
		if where == "" {
			where = validator.ScrubFindingText(strings.TrimSpace(c.ID))
		}
		body := validator.ScrubFindingText(c.Body)
		summary := task.ClipProgressFirstLine(body, task.MaxProgressItemRunes)
		detail := clipResolveDetail(body, summary, &detailBudget)
		if !add("comment", where, summary, detail) {
			return items
		}
	}
	for _, c := range pr.Checks {
		where := validator.ScrubFindingText(strings.TrimSpace(c.Name))
		if where == "" {
			where = validator.ScrubFindingText(strings.TrimSpace(c.ID))
		}
		rawDetail := formatCheckAddressing(c)
		summary := task.ClipProgressFirstLine(rawDetail, task.MaxProgressItemRunes)
		detail := clipResolveDetail(rawDetail, summary, &detailBudget)
		if !add("check", where, summary, detail) {
			return items
		}
	}
	return items
}

func formatThreadAddressing(asks []task.Ask) (summary, detail string) {
	nonEmpty := nonEmptyAsks(asks)
	if len(nonEmpty) == 0 {
		return "", ""
	}
	first := nonEmpty[0]
	author0 := task.ClipProgressLine(validator.ScrubFindingText(first.Author), task.MaxProgressItemRunes)
	body0 := task.ClipProgressFirstLine(validator.ScrubFindingText(first.Body), task.MaxProgressItemRunes)
	switch {
	case author0 != "" && body0 != "":
		summary = author0 + ": " + body0
	case body0 != "":
		summary = body0
	default:
		summary = author0
	}
	summary = task.ClipProgressLine(summary, task.MaxProgressItemRunes)
	if len(nonEmpty) > 1 && summary != "" {
		summary = appendEllipsis(summary, task.MaxProgressItemRunes)
	}
	parts := make([]string, 0, len(nonEmpty))
	for _, a := range nonEmpty {
		author := task.ClipProgressLine(validator.ScrubFindingText(a.Author), task.MaxProgressItemRunes)
		body := task.ClipProgressDetail(validator.ScrubFindingText(a.Body), task.MaxProgressDetailRunes)
		switch {
		case author != "" && body != "":
			parts = append(parts, author+": "+body)
		case body != "":
			parts = append(parts, body)
		case author != "":
			parts = append(parts, author)
		}
	}
	if len(parts) == 0 {
		return summary, ""
	}
	joined := strings.Join(parts, "\n\n")
	if len(parts) > 1 {
		joined = validator.ScrubFindingText(joined)
	}
	return summary, joined
}

func nonEmptyAsks(asks []task.Ask) []task.Ask {
	var out []task.Ask
	for _, a := range asks {
		if strings.TrimSpace(a.Body) != "" || strings.TrimSpace(a.Author) != "" {
			out = append(out, a)
		}
	}
	return out
}

func formatCheckAddressing(c task.Check) string {
	scrubSummary := validator.ScrubFindingText(strings.TrimSpace(c.Summary))
	scrubText := validator.ScrubFindingText(strings.TrimSpace(c.Text))
	switch {
	case scrubSummary != "" && scrubText != "" && scrubText != scrubSummary && !(scrubSummary == "[credential withheld]" && scrubText == "[credential withheld]"):
		return validator.ScrubFindingText(scrubSummary + "\n\n" + scrubText)
	case scrubSummary != "":
		return scrubSummary
	default:
		return scrubText
	}
}

func appendEllipsis(s string, maxRunes int) string {
	if s == "" || maxRunes <= 0 {
		return ""
	}
	if strings.HasSuffix(s, "…") {
		return s
	}
	if maxRunes == 1 {
		return "…"
	}
	runes := []rune(s)
	if len(runes) >= maxRunes {
		return string(runes[:maxRunes-1]) + "…"
	}
	return s + "…"
}

func clipResolveDetail(raw, summary string, budget *int) string {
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

func (r *runner) onTurnRecorded(delta agy.Usage, hasDelta bool, conv string) {
	if hasDelta {
		r.res.TotalTokens += delta.TotalTokens
	}
	r.progMu.Lock()
	if r.activeRound != nil {
		r.curRoundAgentSec = max(r.activeRound.AgentSeconds, 0)
	}
	if hasDelta {
		deltaUsage := turn.TaskUsageFromAgy(delta)
		r.runUsage = turn.AddTaskUsage(r.runUsage, deltaUsage)
		if deltaUsage == (task.Usage{}) && delta.TotalTokens > 0 {
			r.totalOnlyTokens += delta.TotalTokens
		}
		r.roundTokens += delta.TotalTokens
		r.roundUsage = turn.AddTaskUsage(r.roundUsage, deltaUsage)
	}
	r.intraTokens = 0
	r.intraUsage = task.Usage{}
	if !r.progClosed {
		if conv != "" {
			r.prog.ConversationID = conv
		}
		r.writeProgressLocked()
	}
	r.progMu.Unlock()
}

func (r *runner) updateProgress(force bool, fn func(*task.Progress)) {
	r.progMu.Lock()
	defer r.progMu.Unlock()
	if r.progClosed {
		return
	}
	if fn != nil {
		prevStage := r.prog.Stage
		fn(&r.prog)
		if r.prog.Stage != prevStage || r.prog.StageStartedAt.IsZero() {
			r.prog.StageStartedAt = time.Now()
		}
	}
	if force || time.Since(r.lastProgWrite) >= time.Second {
		r.writeProgressLocked()
	}
}

func (r *runner) writeProgressLocked() {
	if r.p.Out == "" {
		return
	}
	now := time.Now()
	r.prog.UpdatedAt = now
	if r.val != nil {
		r.prog.ReviewsUsed = r.val.ReviewsUsed()
		r.prog.CheckFixes = r.val.CheckFixes()
		r.prog.CheckSeconds = r.val.CheckSeconds()
		r.prog.ReviewSeconds = r.val.ReviewSeconds()
		if stats := r.val.ReviewStats(); stats != nil {
			r.prog.ReviewStats = *stats
		} else {
			r.prog.ReviewStats = task.ReviewStats{}
		}
	} else {
		r.prog.ReviewsUsed = r.res.ReviewsUsed
	}
	r.prog.AgentSeconds = r.completedAgentSec + r.curRoundAgentSec
	r.prog.TotalTokens = r.res.TotalTokens + r.intraTokens
	r.prog.Usage = turn.AddTaskUsage(turn.AddTaskUsage(r.runUsage, r.res.ReviewUsage), r.intraUsage)
	r.prog.RoundTokens = r.roundTokens + r.intraTokens
	r.prog.RoundUsage = turn.AddTaskUsage(r.roundUsage, r.intraUsage)
	b, err := json.MarshalIndent(r.prog, "", "  ")
	if err != nil {
		return
	}
	if workspace.WriteAtomic(filepath.Join(r.p.Out, "progress.json"), append(b, '\n')) == nil {
		r.lastProgWrite = now
	}
}

func (r *runner) clearIntraTokens() {
	r.progMu.Lock()
	r.intraTokens = 0
	r.intraUsage = task.Usage{}
	r.progMu.Unlock()
}

func (r *runner) closeProgress() {
	r.progMu.Lock()
	r.progClosed = true
	r.intraTokens = 0
	r.intraUsage = task.Usage{}
	outDir := r.p.Out
	r.progMu.Unlock()
	if outDir != "" {
		_ = os.Remove(filepath.Join(outDir, "progress.json"))
	}
}

func (r *runner) recordAgentStepProgress(tp agy.TurnProgress, conv string, baseUsage map[string]agy.Usage) {
	cid, intra, intraUsage, hasUsage := turn.StepDelta(tp, conv, baseUsage)
	r.progMu.Lock()
	defer r.progMu.Unlock()
	if r.progClosed {
		return
	}
	if cid != "" {
		r.prog.ConversationID = cid
	}
	r.prog.StepIndex = tp.StepIndex
	r.prog.StepState = tp.StepState
	r.prog.StepTool = tp.ToolName
	r.prog.StepTarget = tp.Target
	r.prog.StepBreadcrumb = tp.Breadcrumb
	if hasUsage {
		r.intraTokens = intra
		r.intraUsage = intraUsage
	}
	if tp.LastStepUsage != nil {
		last := turn.ClampUsage(*tp.LastStepUsage)
		if turn.HasUsageBreakdown(last) {
			u := turn.TaskUsageFromAgy(last)
			r.prog.LastStepUsage = &u
		}
	}
	r.writeProgressLocked()
}

func (r *runner) recordReviewEvent(ev coderabbit.Event) {
	r.progMu.Lock()
	defer r.progMu.Unlock()
	if r.progClosed {
		return
	}
	if ev.Type == "finding" && ev.Finding != nil {
		f := *ev.Finding
		sev := validator.FindingSeverity(f)
		if r.prog.ReviewCounts == nil {
			r.prog.ReviewCounts = map[string]int{}
		}
		r.prog.ReviewCounts[sev]++
		if len(r.prog.ReviewFindings) < maxProgressFindings {
			title := strings.TrimSpace(f.Title)
			if title == "" {
				title = strings.TrimSpace(f.Comment)
			}
			file := validator.ScrubFindingText(strings.TrimPrefix(strings.ReplaceAll(strings.TrimSpace(f.FileName), "\\", "/"), "./"))
			r.prog.ReviewFindings = append(r.prog.ReviewFindings, task.ProgressFinding{
				Severity: sev,
				File:     file,
				Line:     f.StartLine,
				Title:    validator.Clip(validator.ScrubFindingText(title), 240),
			})
		}
		r.writeProgressLocked()
		return
	}
	if time.Since(r.lastProgWrite) >= time.Second {
		r.writeProgressLocked()
	}
}
