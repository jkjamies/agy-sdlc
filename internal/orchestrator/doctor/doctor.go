// Package doctor checks that a machine is ready to run the framework, and
// says how to fix what isn't. Each check reads files and asks programs
// where they are; none changes anything. The orchestrator's doctor command
// runs them, with checks of its own configs, and so does its page.
package doctor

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
	"syscall"

	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
)

// Status is how a check came out.
type Status string

// The ways a check comes out.
const (
	OK   Status = "ok"   // works as it should
	Warn Status = "warn" // works, but something is off
	Fail Status = "fail" // won't work until it is fixed
)

// Result is one check's outcome.
type Result struct {
	Name   string `json:"name"`   // what was checked, such as "agy"
	Status Status `json:"status"` //
	Detail string `json:"detail"` // what was found
	Fix    string `json:"fix,omitempty"`
}

// Failed reports whether any result failed.
func Failed(results []Result) bool {
	return slices.ContainsFunc(results, func(r Result) bool { return r.Status == Fail })
}

func ok(name, detail string) Result { return Result{Name: name, Status: OK, Detail: detail} }

// Program checks that name is on the path. A program that is missing fails,
// or with optional only warns, with fix as how to install it.
func Program(name, fix string, optional bool) Result {
	path, err := exec.LookPath(name)
	if err == nil {
		return ok(name, path)
	}
	status := Fail
	if optional {
		status = Warn
	}
	return Result{Name: name, Status: status, Detail: "not found on the path", Fix: fix}
}

// AgySettings is the default place of agy's settings, under home.
func AgySettings(home string) string {
	return filepath.Join(home, ".gemini", "antigravity-cli", "settings.json")
}

// MCPDenyRule is the rule in permissions.deny that blocks all MCP tools so
// user-configured MCP servers cannot be reached or abort headless agy turns.
const MCPDenyRule = "mcp(*)"

// CommandRule is the permission that lets agy run argv, and nothing else:
// the command line, every character taken literally, from start to end.
func CommandRule(argv []string) string {
	return "command(regex:^" + regexp.QuoteMeta(strings.Join(argv, " ")) + "$)"
}

// probes are command lines no check is, which a rule that lets agy run
// more than the checks, git above all, or anything at all, lets through.
var probes = []string{
	"git status", "git push origin main", "/usr/bin/git push --force", "env git push",
	"sh -c id", "bash -c id", "zsh -c id", "curl https://example.com", "rm -rf /", "anything at all",
}

// lets reports a command line no check is that rule lets agy run, if any:
// a probe, or one chained to a check, in case agy hands the line to a
// shell. A regex rule is read as a search, as its anchors suggest agy
// does; any other command rule as a prefix, and an empty one or * as
// everything. A regex Go can't read, such as one with a lookahead, can't
// be judged, and counts as letting anything through.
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

// AgyPermissions checks agy's settings at path against what the worker
// relies on: it may write the work root and nothing else, and run exactly
// the commands the repo configs let it run, git never; and no trusted
// workspace holds the framework's folder, root, or the work root, so a
// target repo's own agy hooks never run. commands are those the repo
// configs mark agent_may_run. work and root are absolute, links resolved.
func AgyPermissions(path, work, root string, commands [][]string) []Result {
	const name = "agy permissions"
	b, err := readRegular(path)
	if err != nil {
		return []Result{{Name: name, Status: Fail, Detail: err.Error(),
			Fix: "sign in to agy, then agy-orchestrator agy-rules --write adds the rules it needs"}}
	}
	var s struct {
		Permissions struct {
			Allow []string `json:"allow"`
			Deny  []string `json:"deny"`
		} `json:"permissions"`
		TrustedWorkspaces []string `json:"trustedWorkspaces"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return []Result{{Name: name, Status: Fail, Detail: fmt.Sprintf("%s isn't JSON: %v", path, err), Fix: "fix the file's JSON"}}
	}
	writeRule := "write_file(" + work + "/)"
	want := map[string]bool{}
	for _, c := range commands {
		want[CommandRule(c)] = true
	}
	var results []Result
	hasWrite := false
	for _, rule := range s.Permissions.Allow {
		kind, _, _ := strings.Cut(rule, "(")
		switch kind {
		case "write_file":
			target := expand(strings.TrimSuffix(strings.TrimPrefix(rule, "write_file("), ")"))
			switch {
			case same(target, work):
				hasWrite = true
			case !Inside(target, work):
				results = append(results, Result{Name: name, Status: Fail, Detail: "agy may write beyond the work root: " + rule,
					Fix: "keep a single write rule, " + writeRule + ": git directories and outputs live outside it, where agy mustn't write"})
			}
		case "command":
			if want[rule] {
				delete(want, rule)
				continue
			}
			if probe, ok := lets(rule, commands); ok {
				results = append(results, Result{Name: name, Status: Fail, Detail: fmt.Sprintf("agy may run more than the checks: %s lets through %q", rule, probe),
					Fix: "remove it, and keep the rules agy-orchestrator agy-rules lists: the agent needs no git and no shell, and runs only the checks its repo config marks agent_may_run"})
				continue
			}
			results = append(results, Result{Name: name, Status: Warn, Detail: "agy may run a command no repo config lets it: " + rule,
				Fix: "remove it, unless another tool of yours needs it"})
		case "mcp":
			results = append(results, Result{Name: name, Status: Fail, Detail: "agy may call MCP tools: " + rule,
				Fix: "remove MCP rules from permissions.allow and keep " + MCPDenyRule + " in permissions.deny"})
		default:
			results = append(results, Result{Name: name, Status: Warn, Detail: "a rule doctor doesn't know: " + rule,
				Fix: "make sure it lets agy do nothing but edit the work root, or remove it"})
		}
	}
	if !hasWrite {
		results = append(results, Result{Name: name, Status: Fail, Detail: "agy may not write the work root, " + work,
			Fix: "add " + writeRule + " to permissions.allow in " + path + ": headless runs can't write files without it"})
	}
	if !slices.Contains(s.Permissions.Deny, MCPDenyRule) {
		results = append(results, Result{Name: name, Status: Fail, Detail: "agy does not deny MCP tools with " + MCPDenyRule + " in permissions.deny",
			Fix: "run agy-orchestrator agy-rules --write to add " + MCPDenyRule + " to permissions.deny in " + path + ": unconfigured MCP servers abort headless turns"})
	}
	missing := make([]string, 0, len(want))
	for rule := range want {
		missing = append(missing, rule)
	}
	slices.Sort(missing)
	for _, rule := range missing {
		results = append(results, Result{Name: name, Status: Fail, Detail: "a check the repo config lets agy run isn't allowed: " + rule,
			Fix: "add " + rule + " to permissions.allow: a denied command can end the agent's turn with no result"})
	}
	for _, ws := range s.TrustedWorkspaces {
		w := expand(ws)
		if overlap(w, root) || overlap(w, work) {
			results = append(results, Result{Name: name, Status: Fail, Detail: "a trusted workspace holds the framework's folder or the work root: " + ws,
				Fix: "remove it from trustedWorkspaces, so a target repo's own agy hooks never run"})
		}
	}
	if len(results) == 0 {
		return []Result{ok(name, fmt.Sprintf("writes the work root alone, denies MCP tools, and runs the %d checks the repo configs allow", len(commands)))}
	}
	return results
}

// expand is path with a leading ~/ made the home folder, cleaned.
func expand(path string) string {
	if rest, ok := strings.CutPrefix(path, "~/"); ok {
		if home, err := os.UserHomeDir(); err == nil {
			path = filepath.Join(home, rest)
		}
	}
	return filepath.Clean(path)
}

// fold makes a path compare as macOS's disks do, without regard to case.
func fold(p string) string {
	if runtime.GOOS == "darwin" {
		return strings.ToLower(p)
	}
	return p
}

func same(a, b string) bool { return fold(filepath.Clean(a)) == fold(filepath.Clean(b)) }

// Inside reports whether path, as spelled, is dir or below it, without
// regard to case on macOS, as its disks compare names. Both are absolute.
func Inside(path, dir string) bool {
	rel, err := filepath.Rel(fold(filepath.Clean(dir)), fold(filepath.Clean(path)))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// overlap reports whether a and b, as spelled, are one folder, or one holds
// the other; the root holds everything.
func overlap(a, b string) bool { return Inside(a, b) || Inside(b, a) }

// readRegular reads a regular file, and nothing else: a pipe at its place
// would hang the read.
func readRegular(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	return os.ReadFile(path)
}

// Private checks that path is a directory only its owner can use, as the
// framework's folders must be: a real one, not a link, this user's, with
// no access for others. One that is missing passes: it is made so.
func Private(path string) Result {
	const name = "folder"
	info, err := os.Lstat(path)
	switch {
	case os.IsNotExist(err):
		return ok(name, path+": not made yet, and made private when it is")
	case err != nil:
		return Result{Name: name, Status: Fail, Detail: err.Error()}
	case info.Mode()&os.ModeSymlink != 0:
		return Result{Name: name, Status: Fail, Detail: path + " is a link", Fix: "make it a folder of its own: a link sends what goes there elsewhere"}
	case !info.IsDir():
		return Result{Name: name, Status: Fail, Detail: path + " is not a directory", Fix: "move it aside"}
	}
	if st, isUnix := info.Sys().(*syscall.Stat_t); isUnix && int(st.Uid) != os.Getuid() {
		return Result{Name: name, Status: Fail, Detail: path + " belongs to another user", Fix: "use a folder of your own"}
	}
	if info.Mode().Perm()&layout.PrivatePermMask != 0 {
		return Result{Name: name, Status: Warn, Detail: fmt.Sprintf("other users can reach %s (mode %o)", path, info.Mode().Perm()),
			Fix: "chmod 700 " + path}
	}
	return ok(name, path+": private")
}
