package agy

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"github.com/jkjamies/agy-sdlc/internal/platform/agentrt"
)

// MCPDenyRule is the rule in permissions.deny that blocks all MCP tools so
// user-configured MCP servers cannot be reached or abort headless agy turns.
const MCPDenyRule = "mcp(*)"

// SettingsPath is the default location of agy's settings under home.
func SettingsPath(home string) string {
	return filepath.Join(home, ".gemini", "antigravity-cli", "settings.json")
}

// CommandRule is the permission that lets agy run argv, and nothing else:
// the command line, every character taken literally, from start to end.
func CommandRule(argv []string) string {
	return "command(regex:^" + regexp.QuoteMeta(strings.Join(argv, " ")) + "$)"
}

// DoctorChecks verifies that the agy CLI is installed on PATH and that agy's
// permissions at settingsPath confine writes to work and allow only commands.
func DoctorChecks(settingsPath, work, root string, commands [][]string) []agentrt.CheckResult {
	var out []agentrt.CheckResult
	if p, err := exec.LookPath("agy"); err == nil {
		out = append(out, agentrt.CheckResult{Name: "agy", Status: agentrt.CheckOK, Detail: p})
	} else {
		out = append(out, agentrt.CheckResult{
			Name:   "agy",
			Status: agentrt.CheckFail,
			Detail: "not found on the path",
			Fix:    "install Antigravity's CLI, then sign in to it",
		})
	}
	return append(out, Permissions(settingsPath, work, root, commands)...)
}

// probes are command lines no check is, which a rule that lets agy run more
// than the checks, git above all, or anything at all, lets through.
var probes = []string{
	"git status", "git push origin main", "/usr/bin/git push --force", "env git push",
	"sh -c id", "bash -c id", "zsh -c id", "curl https://example.com", "rm -rf /", "anything at all",
}

// lets reports a command line no check is that rule lets agy run, if any.
func lets(rule string, commands [][]string) (string, bool) {
	tries := slices.Clone(probes)
	for _, c := range commands {
		line := strings.Join(c, " ")
		tries = append(tries, line+" && git push", line+"; sh -c id", line+" | sh")
	}
	body := strings.TrimSuffix(strings.TrimPrefix(rule, "command("), ")")
	if expr, ok := strings.CutPrefix(body, "regex:"); ok {
		re, err := regexp.Compile(expr)
		if err != nil {
			return "what doctor can't judge, a regex it can't read", true
		}
		for _, p := range tries {
			if re.MatchString(p) {
				return p, true
			}
		}
		return "", false
	}
	if body == "" || body == "*" {
		return "anything at all", true
	}
	for _, p := range tries {
		if strings.HasPrefix(p, strings.TrimSuffix(body, "*")) {
			return p, true
		}
	}
	return "", false
}

// Permissions checks agy's settings at path against what the worker relies on:
// it may write the work root and nothing else, and run exactly the commands
// the repo configs let it run, git never; and no trusted workspace holds the
// framework's folder, root, or the work root, so a target repo's own agy hooks
// never run. commands are those the repo configs mark agent_may_run. work and
// root are absolute, links resolved.
func Permissions(path, work, root string, commands [][]string) []agentrt.CheckResult {
	const name = "agy permissions"
	b, err := readRegularFile(path)
	if err != nil {
		return []agentrt.CheckResult{{Name: name, Status: agentrt.CheckFail, Detail: err.Error(),
			Fix: "sign in to agy, then orchestrator agy-rules --write adds the rules it needs"}}
	}
	var s struct {
		Permissions struct {
			Allow []string `json:"allow"`
			Deny  []string `json:"deny"`
		} `json:"permissions"`
		TrustedWorkspaces []string `json:"trustedWorkspaces"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return []agentrt.CheckResult{{Name: name, Status: agentrt.CheckFail, Detail: fmt.Sprintf("%s isn't JSON: %v", path, err), Fix: "fix the file's JSON"}}
	}
	writeRule := "write_file(" + work + "/)"
	want := map[string]bool{}
	for _, c := range commands {
		want[CommandRule(c)] = true
	}
	var results []agentrt.CheckResult
	hasWrite := false
	for _, rule := range s.Permissions.Allow {
		kind, _, _ := strings.Cut(rule, "(")
		switch kind {
		case "write_file":
			target := expandHomeDir(strings.TrimSuffix(strings.TrimPrefix(rule, "write_file("), ")"))
			switch {
			case samePath(target, work):
				hasWrite = true
			case !insideDir(target, work):
				results = append(results, agentrt.CheckResult{Name: name, Status: agentrt.CheckFail, Detail: "agy may write beyond the work root: " + rule,
					Fix: "keep a single write rule, " + writeRule + ": git directories and outputs live outside it, where agy mustn't write"})
			}
		case "command":
			if want[rule] {
				delete(want, rule)
				continue
			}
			if probe, ok := lets(rule, commands); ok {
				results = append(results, agentrt.CheckResult{Name: name, Status: agentrt.CheckFail, Detail: fmt.Sprintf("agy may run more than the checks: %s lets through %q", rule, probe),
					Fix: "remove it, and keep the rules orchestrator agy-rules lists: the agent needs no git and no shell, and runs only the checks its repo config marks agent_may_run"})
				continue
			}
			results = append(results, agentrt.CheckResult{Name: name, Status: agentrt.CheckWarn, Detail: "agy may run a command no repo config lets it: " + rule,
				Fix: "remove it, unless another tool of yours needs it"})
		case "mcp":
			results = append(results, agentrt.CheckResult{Name: name, Status: agentrt.CheckFail, Detail: "agy may call MCP tools: " + rule,
				Fix: "remove MCP rules from permissions.allow and keep " + MCPDenyRule + " in permissions.deny"})
		default:
			results = append(results, agentrt.CheckResult{Name: name, Status: agentrt.CheckWarn, Detail: "a rule doctor doesn't know: " + rule,
				Fix: "make sure it lets agy do nothing but edit the work root, or remove it"})
		}
	}
	if !hasWrite {
		results = append(results, agentrt.CheckResult{Name: name, Status: agentrt.CheckFail, Detail: "agy may not write the work root, " + work,
			Fix: "add " + writeRule + " to permissions.allow in " + path + ": headless runs can't write files without it"})
	}
	if !slices.Contains(s.Permissions.Deny, MCPDenyRule) {
		results = append(results, agentrt.CheckResult{Name: name, Status: agentrt.CheckFail, Detail: "agy does not deny MCP tools with " + MCPDenyRule + " in permissions.deny",
			Fix: "run orchestrator agy-rules --write to add " + MCPDenyRule + " to permissions.deny in " + path + ": unconfigured MCP servers abort headless turns"})
	}
	missing := make([]string, 0, len(want))
	for rule := range want {
		missing = append(missing, rule)
	}
	slices.Sort(missing)
	for _, rule := range missing {
		results = append(results, agentrt.CheckResult{Name: name, Status: agentrt.CheckFail, Detail: "a check the repo config lets agy run isn't allowed: " + rule,
			Fix: "add " + rule + " to permissions.allow: a denied command can end the agent's turn with no result"})
	}
	for _, ws := range s.TrustedWorkspaces {
		w := expandHomeDir(ws)
		if overlapDirs(w, root) || overlapDirs(w, work) {
			results = append(results, agentrt.CheckResult{Name: name, Status: agentrt.CheckFail, Detail: "a trusted workspace holds the framework's folder or the work root: " + ws,
				Fix: "remove it from trustedWorkspaces, so a target repo's own agy hooks never run"})
		}
	}
	if len(results) == 0 {
		return []agentrt.CheckResult{{Name: name, Status: agentrt.CheckOK, Detail: fmt.Sprintf("writes the work root alone, denies MCP tools, and runs the %d checks the repo configs allow", len(commands))}}
	}
	return results
}

func expandHomeDir(p string) string {
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		if home, err := os.UserHomeDir(); err == nil {
			p = filepath.Join(home, rest)
		}
	}
	return filepath.Clean(p)
}

func foldPath(p string) string { return foldPathFor(runtime.GOOS, p) }

func foldPathFor(goos, p string) string {
	if goos == "darwin" {
		return strings.ToLower(p)
	}
	return p
}

func samePath(a, b string) bool { return foldPath(filepath.Clean(a)) == foldPath(filepath.Clean(b)) }

func insideDir(p, dir string) bool {
	rel, err := filepath.Rel(foldPath(filepath.Clean(dir)), foldPath(filepath.Clean(p)))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func overlapDirs(a, b string) bool { return insideDir(a, b) || insideDir(b, a) }

func readRegularFile(p string) ([]byte, error) {
	info, err := os.Stat(p)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", p)
	}
	return os.ReadFile(p)
}
