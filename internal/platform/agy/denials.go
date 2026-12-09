package agy

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
)

const (
	maxDeniedDetails     = 4
	maxDeniedDetailRunes = 240
)

type deniedToolArgs struct {
	CommandLine string `json:"CommandLine"`
	LowerCmdLn  string `json:"command_line"`
	Command     string `json:"Command"`
	LowerCmd    string `json:"command"`
	ServerName  string `json:"ServerName"`
	LowerServer string `json:"server_name"`
	ToolName    string `json:"ToolName"`
	LowerTool   string `json:"tool_name"`
	toolMeta
}

type trackedToolStep struct {
	tool      string
	detail    string
	hasTarget bool
	state     string
}

type deniedStepTracker struct {
	steps   []trackedToolStep
	byIndex map[int]int
}

func (t *deniedStepTracker) add(ev streamEvent) {
	state := normalizedState(firstNonEmpty(ev.State, ev.Status))
	tool, detail, hasTarget := stepDeniedDetail(ev)
	if ev.StepIndex != nil {
		idx := *ev.StepIndex
		if pos, ok := t.byIndex[idx]; ok {
			if state != "" {
				t.steps[pos].state = state
			}
			if tool != "" {
				t.steps[pos].tool = tool
			}
			if detail != "" && (hasTarget || !t.steps[pos].hasTarget) {
				t.steps[pos].detail = detail
				t.steps[pos].hasTarget = hasTarget
			}
			return
		}
		if tool == "" {
			return
		}
		if t.byIndex == nil {
			t.byIndex = map[int]int{}
		}
		t.byIndex[idx] = len(t.steps)
		t.steps = append(t.steps, trackedToolStep{tool: tool, detail: detail, hasTarget: hasTarget, state: state})
		return
	}
	if tool == "" {
		return
	}
	t.steps = append(t.steps, trackedToolStep{tool: tool, detail: detail, hasTarget: hasTarget, state: state})
}

func (t *deniedStepTracker) details(denied []string) []string {
	if len(denied) == 0 {
		return nil
	}
	if out := t.selectDetails(maxDeniedDetails, func(st trackedToolStep) bool { return st.state != "done" && toolMatchesDenied(st.tool, denied) }); len(out) > 0 {
		return out
	}
	if out := t.selectDetails(maxDeniedDetails, func(st trackedToolStep) bool { return st.state != "done" }); len(out) > 0 {
		return out
	}
	return t.selectDetails(1, func(st trackedToolStep) bool { return toolMatchesDenied(st.tool, denied) })
}

func (t *deniedStepTracker) selectDetails(limit int, match func(trackedToolStep) bool) []string {
	var out []string
	for i := len(t.steps) - 1; i >= 0 && len(out) < limit; i-- {
		st := t.steps[i]
		if !match(st) || st.detail == "" || slices.Contains(out, st.detail) {
			continue
		}
		out = append(out, st.detail)
	}
	slices.Reverse(out)
	return out
}

func stepDeniedDetail(ev streamEvent) (string, string, bool) {
	tool := ev.ToolName
	if tool == "" && len(ev.ToolCalls) > 0 {
		tool = ev.ToolCalls[0].Name
	}
	if tool == "" {
		return "", "", false
	}
	rawArgs := ev.ToolArgs
	if len(rawArgs) == 0 && ev.ToolInfo != nil {
		rawArgs = ev.ToolInfo.Parameters
	}
	if len(rawArgs) == 0 && len(ev.ToolCalls) > 0 {
		rawArgs = ev.ToolCalls[0].Args
	}
	var args deniedToolArgs
	if len(rawArgs) > 0 {
		_ = json.Unmarshal(rawArgs, &args)
	}
	target := firstNonEmpty(args.CommandLine, args.LowerCmdLn, args.Command, args.LowerCmd)
	if target == "" {
		if srv := firstNonEmpty(args.ServerName, args.LowerServer); srv != "" {
			target = srv
			if tn := firstNonEmpty(args.ToolName, args.LowerTool); tn != "" {
				target += "/" + tn
			}
		}
	}
	if target == "" {
		target = firstNonEmpty(
			ev.FilePath, ev.Path,
			args.FilePath, args.LowerFile, args.Path, args.LowerPath,
			args.Query, args.LowerQuery, args.Pattern, args.LowerPat,
			ev.Summary, args.ToolSummary, args.Summary,
		)
	}
	raw := tool
	if target != "" {
		raw = tool + ": " + target
	}
	return tool, cleanLabel(raw, maxDeniedDetailRunes), target != ""
}

func toolMatchesDenied(tool string, denied []string) bool {
	tl := strings.ToLower(tool)
	for _, d := range denied {
		dl := strings.ToLower(d)
		if dl == tl || (dl == "command" && tl == "run_command") || (dl == "write_file" && tl == "edit_file") || (dl == "mcp" && strings.Contains(tl, "mcp")) {
			return true
		}
	}
	return false
}

var deniedPermission = regexp.MustCompile(`required the "([^"]+)" permission`)

func parseDenialLine(line string) (string, bool) {
	if !strings.Contains(line, "denied") {
		return "", false
	}
	if m := deniedPermission.FindStringSubmatch(line); m != nil {
		return m[1], true
	}
	return strings.TrimSpace(line), true
}

// Denials lists what agy auto-denied, as reported on stderr.
func Denials(stderr string) []string {
	var out []string
	for _, line := range strings.Split(stderr, "\n") {
		if d, ok := parseDenialLine(line); ok {
			out = append(out, d)
		}
	}
	return out
}
