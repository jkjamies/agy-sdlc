package agy

import (
	"bytes"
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

type deniedActionPayload struct {
	Permission  string          `json:"permission"`
	Action      string          `json:"action"`
	Tool        string          `json:"tool"`
	ToolName    string          `json:"tool_name"`
	UpperTool   string          `json:"ToolName"`
	Name        string          `json:"name"`
	UpperName   string          `json:"Name"`
	Reason      string          `json:"reason"`
	Message     string          `json:"message"`
	Detail      string          `json:"detail"`
	CommandLine string          `json:"CommandLine"`
	LowerCmdLn  string          `json:"command_line"`
	Command     string          `json:"Command"`
	LowerCmd    string          `json:"command"`
	ServerName  string          `json:"ServerName"`
	LowerServer string          `json:"server_name"`
	ToolArgs    json.RawMessage `json:"tool_args"`
	Args        json.RawMessage `json:"args"`
	Parameters  json.RawMessage `json:"parameters"`
	toolMeta
}

func parseDeniedActions(raw []json.RawMessage) ([]string, []string) {
	var names []string
	var details []string
	for _, item := range raw {
		name, detail := parseDeniedActionItem(item)
		if name != "" && len(names) < maxStreamDenials && !slices.Contains(names, name) {
			names = append(names, name)
		}
		if detail != "" && len(details) < maxDeniedDetails && !slices.Contains(details, detail) {
			details = append(details, detail)
		}
	}
	return names, details
}

func parseDeniedActionItem(item json.RawMessage) (string, string) {
	trimmed := bytes.TrimSpace(item)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "", ""
	}
	var s string
	if json.Unmarshal(trimmed, &s) == nil {
		label := s
		if d, ok := parseDenialLine(s); ok {
			label = d
		} else if m := deniedPermission.FindStringSubmatch(s); m != nil {
			label = m[1]
		}
		return cleanLabel(label, maxDeniedDetailRunes), ""
	}
	var obj deniedActionPayload
	if json.Unmarshal(trimmed, &obj) != nil {
		return cleanLabel(string(trimmed), maxDeniedDetailRunes), ""
	}
	nameRaw := firstNonEmpty(obj.Permission, obj.Action, obj.ToolName, obj.UpperTool, obj.Tool, obj.Name, obj.UpperName, obj.Message, obj.Reason)
	if nameRaw == "" {
		nameRaw = string(trimmed)
	}
	name := cleanLabel(nameRaw, maxDeniedDetailRunes)
	tool := firstNonEmpty(obj.ToolName, obj.UpperTool, obj.Tool, obj.Name, obj.UpperName, obj.Permission, obj.Action)
	target := deniedActionTarget(obj)
	var detail string
	switch {
	case tool != "" && target != "":
		detail = cleanLabel(tool+": "+target, maxDeniedDetailRunes)
	case target != "":
		detail = cleanLabel(target, maxDeniedDetailRunes)
	case tool != "" && cleanLabel(tool, maxDeniedDetailRunes) != name:
		detail = cleanLabel(tool, maxDeniedDetailRunes)
	}
	return name, detail
}

func deniedActionTarget(obj deniedActionPayload) string {
	var args deniedToolArgs
	for _, raw := range []json.RawMessage{obj.ToolArgs, obj.Parameters, obj.Args} {
		if len(bytes.TrimSpace(raw)) > 0 {
			_ = json.Unmarshal(raw, &args)
			break
		}
	}
	target := firstNonEmpty(obj.CommandLine, obj.LowerCmdLn, obj.Command, obj.LowerCmd, args.CommandLine, args.LowerCmdLn, args.Command, args.LowerCmd)
	if target == "" {
		if srv := firstNonEmpty(obj.ServerName, obj.LowerServer, args.ServerName, args.LowerServer); srv != "" {
			target = srv
			if tn := firstNonEmpty(args.ToolName, args.LowerTool, obj.ToolName, obj.UpperTool, obj.Tool); tn != "" && tn != "call_mcp_tool" {
				target += "/" + tn
			}
		}
	}
	if target == "" {
		target = firstNonEmpty(
			obj.FilePath, obj.LowerFile, obj.Path, obj.LowerPath,
			obj.Query, obj.LowerQuery, obj.Pattern, obj.LowerPat,
			obj.ToolSummary, obj.Summary,
			args.FilePath, args.LowerFile, args.Path, args.LowerPath,
			args.Query, args.LowerQuery, args.Pattern, args.LowerPat,
			args.ToolSummary, args.Summary,
			obj.Detail, obj.Reason, obj.Message,
		)
	}
	return target
}

func hasNonNullRaw(raw []json.RawMessage) bool {
	for _, item := range raw {
		trimmed := bytes.TrimSpace(item)
		if len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
			return true
		}
	}
	return false
}

func isNoOutputLine(line string) bool {
	return strings.Contains(strings.ToLower(line), "no output produced")
}

func hasNoOutputStderr(stderr string) bool {
	for _, line := range strings.Split(stderr, "\n") {
		if isNoOutputLine(line) {
			return true
		}
	}
	return false
}

func eventToolName(ev streamEvent) string {
	if ev.ToolName != "" {
		return ev.ToolName
	}
	if len(ev.ToolCalls) > 0 {
		return ev.ToolCalls[0].Name
	}
	return ""
}

func isFailedFinishState(state string) bool {
	switch state {
	case "error", "canceled", "cancelled", "denied":
		return true
	}
	return false
}

func isFinishEvent(ev streamEvent) bool {
	if ev.Event == "result" || isTextDelta(ev) {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(eventToolName(ev)), "finish") || strings.EqualFold(strings.TrimSpace(ev.StepType), "finish")
}

func isFinishStep(ev streamEvent) bool {
	return isFinishEvent(ev) && !isFailedFinishState(normalizedState(firstNonEmpty(ev.State, ev.Status)))
}

type finishTracker struct {
	sawFinish bool
	hasIndex  bool
	stepIndex int
}

func (f *finishTracker) observe(ev streamEvent) {
	if ev.Event == "result" || isTextDelta(ev) {
		return
	}
	state := normalizedState(firstNonEmpty(ev.State, ev.Status))
	failed := isFailedFinishState(state)
	if isFinishEvent(ev) {
		if ev.StepIndex != nil {
			f.hasIndex = true
			f.stepIndex = *ev.StepIndex
		} else {
			f.hasIndex = false
		}
		f.sawFinish = !failed
		return
	}
	if f.hasIndex && ev.StepIndex != nil && *ev.StepIndex == f.stepIndex {
		if eventToolName(ev) != "" || strings.TrimSpace(ev.StepType) != "" {
			f.hasIndex = false
			return
		}
		if state != "" {
			f.sawFinish = !failed
		}
	}
}
