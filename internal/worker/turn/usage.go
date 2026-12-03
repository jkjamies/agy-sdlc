package turn

import (
	"github.com/jkjamies/agy-sdlc/internal/platform/agentrt"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

// UsageTracker records the last cumulative usage reported per agy conversation
// so resumed --conversation turns charge only non-negative deltas.
type UsageTracker struct {
	conv map[string]agentrt.Usage
}

// Delta records cur for convID and returns the non-negative usage increment for
// the turn. On an unseen conversation or when any counter resets below the
// previous value, it charges cur directly; once convID has been seen, numTurns
// is ignored so resumed calls that still report num_turns <= 1 (such as
// soft-denial recovery or mid-turn stalls) charge only the cumulative delta.
func (u *UsageTracker) Delta(convID string, numTurns int, cur agentrt.Usage) agentrt.Usage {
	_ = numTurns
	cur = ClampUsage(cur)
	if convID == "" {
		return cur
	}
	if u.conv == nil {
		u.conv = map[string]agentrt.Usage{}
	}
	prev, seen := u.conv[convID]
	if !seen {
		u.conv[convID] = cur
		return cur
	}
	if !HasUsageBreakdown(cur) {
		if cur.TotalTokens < prev.TotalTokens {
			u.conv[convID] = cur
			return cur
		}
		delta := cur.TotalTokens - prev.TotalTokens
		prev.TotalTokens = cur.TotalTokens
		u.conv[convID] = prev
		return agentrt.Usage{TotalTokens: delta}
	}
	u.conv[convID] = cur
	if CounterReset(cur, prev) {
		return cur
	}
	return agentrt.Usage{
		InputTokens:     max(cur.InputTokens-prev.InputTokens, 0),
		OutputTokens:    max(cur.OutputTokens-prev.OutputTokens, 0),
		ThinkingTokens:  max(cur.ThinkingTokens-prev.ThinkingTokens, 0),
		CacheReadTokens: max(cur.CacheReadTokens-prev.CacheReadTokens, 0),
		TotalTokens:     max(cur.TotalTokens-prev.TotalTokens, 0),
	}
}

// AddDelta records an incremental per-turn usage total (such as accumulated
// step_update fallback usage from a stalled or timed-out turn without a
// terminal result) for convID, advancing the tracked cumulative baseline by
// delta so subsequent resumed turns neither double-count nor under-count.
func (u *UsageTracker) AddDelta(convID string, delta agentrt.Usage) agentrt.Usage {
	delta = ClampUsage(delta)
	if convID == "" {
		return delta
	}
	if u.conv == nil {
		u.conv = map[string]agentrt.Usage{}
	}
	prev := u.conv[convID]
	u.conv[convID] = agentrt.Usage{
		InputTokens:     prev.InputTokens + delta.InputTokens,
		OutputTokens:    prev.OutputTokens + delta.OutputTokens,
		ThinkingTokens:  prev.ThinkingTokens + delta.ThinkingTokens,
		CacheReadTokens: prev.CacheReadTokens + delta.CacheReadTokens,
		TotalTokens:     prev.TotalTokens + delta.TotalTokens,
	}
	return delta
}

// Snapshot returns a copy of the tracked per-conversation cumulative usage for
// live intra-turn progress callbacks.
func (u *UsageTracker) Snapshot() map[string]agentrt.Usage {
	if u == nil {
		return nil
	}
	return CloneUsageMap(u.conv)
}

// StepDelta computes the live intra-turn token and usage delta from a streamed
// step update against baseUsage captured before the turn started. When
// tp.TurnDelta is true, tp.Usage is already this turn's accumulated step usage
// and is returned directly without subtracting cumulative baseUsage.
func StepDelta(tp agentrt.TurnProgress, conv string, baseUsage map[string]agentrt.Usage) (cid string, intra int64, intraUsage task.Usage, hasUsage bool) {
	cid = tp.ConversationID
	if cid == "" {
		cid = conv
	}
	if tp.Usage == nil {
		return cid, 0, task.Usage{}, false
	}
	cur := ClampUsage(*tp.Usage)
	if tp.TurnDelta {
		intra = cur.TotalTokens
		if HasUsageBreakdown(cur) {
			intraUsage = TaskUsageFromAgy(cur)
		}
		return cid, intra, intraUsage, true
	}
	prev, seen := baseUsage[cid]
	switch {
	case !HasUsageBreakdown(cur):
		// Total-only step updates have zero breakdown fields; comparing those
		// against prior non-zero breakdown counters would falsely trigger a reset.
		if cid == "" || !seen || cur.TotalTokens < prev.TotalTokens {
			intra = cur.TotalTokens
		} else {
			intra = cur.TotalTokens - prev.TotalTokens
		}
	case cid == "" || !seen || CounterReset(cur, prev):
		intra = cur.TotalTokens
		intraUsage = TaskUsageFromAgy(cur)
	default:
		intra = max(cur.TotalTokens-prev.TotalTokens, 0)
		intraUsage = task.Usage{
			Input:     max(cur.InputTokens-prev.InputTokens, 0),
			Output:    max(cur.OutputTokens-prev.OutputTokens, 0),
			Thinking:  max(cur.ThinkingTokens-prev.ThinkingTokens, 0),
			CacheRead: max(cur.CacheReadTokens-prev.CacheReadTokens, 0),
		}
	}
	return cid, intra, intraUsage, true
}

// ClampUsage replaces any negative counter in u with zero.
func ClampUsage(u agentrt.Usage) agentrt.Usage {
	return agentrt.Usage{
		InputTokens:     max(u.InputTokens, 0),
		OutputTokens:    max(u.OutputTokens, 0),
		ThinkingTokens:  max(u.ThinkingTokens, 0),
		CacheReadTokens: max(u.CacheReadTokens, 0),
		TotalTokens:     max(u.TotalTokens, 0),
	}
}

// TaskUsageFromAgy converts an agy usage summary into a task usage record.
func TaskUsageFromAgy(u agentrt.Usage) task.Usage {
	return task.Usage{
		Input:     u.InputTokens,
		Output:    u.OutputTokens,
		Thinking:  u.ThinkingTokens,
		CacheRead: u.CacheReadTokens,
	}
}

// AddTaskUsage returns the field-wise sum of two task usage records.
func AddTaskUsage(a, b task.Usage) task.Usage {
	return task.Usage{
		Input:     a.Input + b.Input,
		Output:    a.Output + b.Output,
		Thinking:  a.Thinking + b.Thinking,
		CacheRead: a.CacheRead + b.CacheRead,
	}
}

// HasUsageBreakdown reports whether any per-category usage counter is positive.
func HasUsageBreakdown(u agentrt.Usage) bool {
	return u.InputTokens > 0 || u.OutputTokens > 0 || u.ThinkingTokens > 0 || u.CacheReadTokens > 0
}

// CounterReset reports whether any counter in cur dropped below prev.
func CounterReset(cur, prev agentrt.Usage) bool {
	return cur.TotalTokens < prev.TotalTokens ||
		cur.InputTokens < prev.InputTokens ||
		cur.OutputTokens < prev.OutputTokens ||
		cur.ThinkingTokens < prev.ThinkingTokens ||
		cur.CacheReadTokens < prev.CacheReadTokens
}

// CloneUsageMap returns a shallow copy of m, or nil when m is empty.
func CloneUsageMap(m map[string]agentrt.Usage) map[string]agentrt.Usage {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]agentrt.Usage, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}
