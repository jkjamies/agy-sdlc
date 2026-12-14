package task

import (
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Stage names recorded in progress.json and PlanProgress.
const (
	StageCloning   = "cloning"
	StageSetup     = "setup"
	StageAgent     = "agent"
	StageChecks    = "checks"
	StageRepro     = "reproducing"
	StageVerify    = "verifying"
	StageReview    = "review"
	StageHydrating = "hydrating"
	StageRouting   = "routing"
	StageTriaging  = "triaging"
	StagePlanning  = "planning"
)

// RoundSummary summarizes one finished round for live progress snapshots and
// completed run summaries.
type RoundSummary struct {
	N            int           `json:"n"`
	AgentSeconds float64       `json:"agent_seconds,omitempty"`
	Tokens       int64         `json:"tokens,omitempty"`
	Usage        Usage         `json:"usage,omitzero"`
	Checks       []CheckResult `json:"checks,omitempty"`
	Review       *Review       `json:"review,omitempty"`
	Verdict      string        `json:"verdict,omitempty"`
}

// Bounds for Progress.Addressing items, single-line fields, and multiline details.
const (
	MaxProgressAddressing       = 50
	MaxProgressItemRunes        = 160
	MaxProgressDetailRunes      = 4096
	MaxProgressDetailTotalRunes = 64 * 1024
)

// ProgressFinding summarizes one streamed CodeRabbit finding before a review ends.
type ProgressFinding struct {
	Severity string `json:"severity,omitempty"`
	File     string `json:"file,omitempty"`
	Line     int    `json:"line,omitempty"`
	Title    string `json:"title,omitempty"`
}

// ProgressItem summarizes one active CodeRabbit finding or pull request
// thread, comment, or failing check being addressed in the current round.
type ProgressItem struct {
	Kind     string `json:"kind,omitempty"`
	Severity string `json:"severity,omitempty"`
	Where    string `json:"where,omitempty"`
	Summary  string `json:"summary,omitempty"`
	Detail   string `json:"detail,omitempty"`
}

func normalizeProgressLine(s string) string {
	cleaned := strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return ' '
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, ""))
	return strings.Join(strings.Fields(cleaned), " ")
}

func clipNormalizedLine(single string, maxRunes int) string {
	if utf8.RuneCountInString(single) <= maxRunes {
		return single
	}
	if maxRunes == 1 {
		return "…"
	}
	runes := []rune(single)
	return string(runes[:maxRunes-1]) + "…"
}

// ClipProgressFirstLine normalizes the first non-empty line of s to valid
// single-line UTF-8 text bounded to maxRunes runes, appending an ellipsis when
// additional non-empty lines follow.
func ClipProgressFirstLine(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	clean := strings.ReplaceAll(strings.ReplaceAll(strings.ToValidUTF8(s, ""), "\r\n", "\n"), "\r", "\n")
	var first string
	hasMore := false
	for line := range strings.SplitSeq(clean, "\n") {
		norm := normalizeProgressLine(line)
		if norm == "" {
			continue
		}
		if first == "" {
			first = norm
			continue
		}
		hasMore = true
		break
	}
	if first == "" {
		return ""
	}
	if !hasMore {
		return clipNormalizedLine(first, maxRunes)
	}
	if maxRunes == 1 {
		return "…"
	}
	runes := []rune(first)
	if len(runes) <= maxRunes && strings.HasSuffix(first, "…") {
		return first
	}
	if len(runes) >= maxRunes {
		return string(runes[:maxRunes-1]) + "…"
	}
	return first + "…"
}

// ClipProgressLine normalizes s to valid single-line UTF-8 text bounded to
// maxRunes runes.
func ClipProgressLine(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	return clipNormalizedLine(normalizeProgressLine(s), maxRunes)
}

// ClipProgressDetail normalizes s to valid multiline UTF-8 text bounded to
// maxRunes runes, normalizing line endings, stripping control characters
// (except newline and tab) and format characters, and trimming surrounding blank
// lines.
func ClipProgressDetail(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	clean := strings.ReplaceAll(strings.ReplaceAll(strings.ToValidUTF8(s, ""), "\r\n", "\n"), "\r", "\n")
	cleaned := strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, clean)
	lines := strings.Split(cleaned, "\n")
	start := 0
	for start < len(lines) && strings.TrimSpace(lines[start]) == "" {
		start++
	}
	if start == len(lines) {
		return ""
	}
	end := len(lines) - 1
	for end > start && strings.TrimSpace(lines[end]) == "" {
		end--
	}
	lines = lines[start : end+1]
	for i, l := range lines {
		lines[i] = strings.TrimRightFunc(l, unicode.IsSpace)
	}
	if len(lines) == 1 {
		lines[0] = strings.TrimSpace(lines[0])
	}
	joined := strings.Join(lines, "\n")
	if utf8.RuneCountInString(joined) <= maxRunes {
		return joined
	}
	if maxRunes == 1 {
		return "…"
	}
	runes := []rune(joined)
	return strings.TrimRightFunc(string(runes[:maxRunes-1]), unicode.IsSpace) + "…"
}

// Progress is the live atomic snapshot written while a worker executes a task
// and removed once result.json is written.
type Progress struct {
	TaskID         string            `json:"task_id"`
	Issued         time.Time         `json:"issued,omitzero"`
	Repo           string            `json:"repo,omitempty"`
	Resume         bool              `json:"resume,omitempty"`
	Mode           string            `json:"mode,omitempty"`
	Model          Model             `json:"model,omitzero"`
	Stage          string            `json:"stage"`
	Round          int               `json:"round,omitempty"`
	MaxRounds      int               `json:"max_rounds,omitempty"`
	AgentReason    string            `json:"agent_reason,omitempty"`
	ConversationID string            `json:"conversation_id,omitempty"`
	StepIndex      *int              `json:"step_index,omitempty"`
	StepState      string            `json:"step_state,omitempty"`
	StepTool       string            `json:"step_tool,omitempty"`
	StepTarget     string            `json:"step_target,omitempty"`
	StepBreadcrumb string            `json:"step_breadcrumb,omitempty"`
	ActiveLog      string            `json:"active_log,omitempty"`
	CheckIndex     int               `json:"check_index,omitempty"`
	CheckTotal     int               `json:"check_total,omitempty"`
	CurrentCheck   string            `json:"current_check,omitempty"`
	RoundChecks    []CheckResult     `json:"round_checks,omitempty"`
	ReviewAttempt  int               `json:"review_attempt,omitempty"`
	ReviewFindings []ProgressFinding `json:"review_findings,omitempty"`
	ReviewCounts   map[string]int    `json:"review_counts,omitempty"`
	RateLimitWait  string            `json:"rate_limit_wait,omitempty"`
	Addressing     []ProgressItem    `json:"addressing,omitempty"`
	Rounds         []RoundSummary    `json:"rounds,omitempty"`
	StartedAt      time.Time         `json:"started_at"`
	UpdatedAt      time.Time         `json:"updated_at"`
	StageStartedAt time.Time         `json:"stage_started_at,omitzero"`
	MaxDuration    time.Duration     `json:"max_duration"`
	ReviewsUsed    int               `json:"reviews_used"`
	ReviewStats    ReviewStats       `json:"review_stats,omitzero"`
	CheckFixes     int               `json:"check_fixes"`
	MaxCheckFixes  int               `json:"max_check_fixes"`
	TotalTokens    int64             `json:"total_tokens"`
	MaxTokens      int64             `json:"max_tokens"`
	Usage          Usage             `json:"usage,omitzero"`
	RoundTokens    int64             `json:"round_tokens,omitempty"`
	RoundUsage     Usage             `json:"round_usage,omitzero"`
	LastStepUsage  *Usage            `json:"last_step_usage,omitempty"`
	AgentSeconds   float64           `json:"agent_seconds,omitempty"`
	CheckSeconds   float64           `json:"check_seconds,omitempty"`
	VerifySeconds  float64           `json:"verify_seconds,omitempty"`
	ReviewSeconds  float64           `json:"review_seconds,omitempty"`
}

// PlanProgress is the live atomic snapshot written while routing, triaging, or
// planning a ticket under the state root's plans directory.
type PlanProgress struct {
	RecordID       string    `json:"record_id"`
	Stage          string    `json:"stage"`
	Model          string    `json:"model,omitempty"`
	Repo           string    `json:"repo,omitempty"`
	StepIndex      *int      `json:"step_index,omitempty"`
	StepTool       string    `json:"step_tool,omitempty"`
	StepBreadcrumb string    `json:"step_breadcrumb,omitempty"`
	StepLog        string    `json:"step_log,omitempty"`
	StartedAt      time.Time `json:"started_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}
