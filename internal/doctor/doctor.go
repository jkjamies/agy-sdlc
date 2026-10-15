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
	"slices"
	"strings"
)

// Status is how a check came out.
type Status string

const (
	OK   Status = "ok"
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

// AgyPermissions checks agy's settings at path against what the worker
// relies on: it may write the work root and nothing else, run exactly the
// commands the repo configs let it run, and use git not at all, and the
// framework's folder isn't a trusted workspace, so a target repo's own agy
// hooks never run. commands are those the repo configs mark agent_may_run.
func AgyPermissions(path, work string, commands [][]string) []Result {
	const name = "agy permissions"
	b, err := os.ReadFile(path)
	if err != nil {
		return []Result{{Name: name, Status: Fail, Detail: err.Error(),
			Fix: "sign in to agy, then add the permissions agy-orchestrator init lists to its permissions.allow"}}
	}
	var s struct {
		Permissions struct {
			Allow []string `json:"allow"`
		} `json:"permissions"`
		TrustedWorkspaces []string `json:"trustedWorkspaces"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return []Result{{Name: name, Status: Fail, Detail: fmt.Sprintf("%s isn't JSON: %v", path, err), Fix: "fix the file's JSON"}}
	}
	work = filepath.Clean(work)
	writeRule := "write_file(" + work + "/)"
	want := map[string]bool{}
	for _, c := range commands {
		want["command(regex:^"+strings.Join(c, " ")+"$)"] = true
	}
	var results []Result
	hasWrite := false
	for _, rule := range s.Permissions.Allow {
		switch {
		case rule == writeRule || rule == "write_file("+work+")":
			hasWrite = true
		case strings.HasPrefix(rule, "write_file(") && !inside(strings.TrimSuffix(strings.TrimPrefix(rule, "write_file("), ")"), work):
			results = append(results, Result{Name: name, Status: Fail, Detail: "agy may write beyond the work root: " + rule,
				Fix: "keep a single write rule, " + writeRule + ": git directories and outputs live outside it, where agy mustn't write"})
		case gitRule(rule):
			results = append(results, Result{Name: name, Status: Fail, Detail: "agy may run git: " + rule,
				Fix: "remove the rule: the agent needs no git, and a git diff rule isn't read-only"})
		case strings.HasPrefix(rule, "command(") && !want[rule]:
			results = append(results, Result{Name: name, Status: Warn, Detail: "agy may run a command no repo config lets it: " + rule,
				Fix: "remove it, unless another tool of yours needs it"})
		}
		delete(want, rule)
	}
	if !hasWrite {
		results = append(results, Result{Name: name, Status: Fail, Detail: "agy may not write the work root, " + work,
			Fix: "add " + writeRule + " to permissions.allow in " + path + ": headless runs can't write files without it"})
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
	root := filepath.Dir(work)
	for _, ws := range s.TrustedWorkspaces {
		ws = filepath.Clean(ws)
		if ws == root || ws == work || strings.HasPrefix(ws, root+string(filepath.Separator)) || strings.HasPrefix(root, ws+string(filepath.Separator)) {
			results = append(results, Result{Name: name, Status: Fail, Detail: "a trusted workspace holds the framework's folder: " + ws,
				Fix: "remove it from trustedWorkspaces, so a target repo's own agy hooks never run"})
		}
	}
	if len(results) == 0 {
		return []Result{ok(name, fmt.Sprintf("writes the work root alone, and runs the %d checks the repo configs allow", len(commands)))}
	}
	return results
}

// inside reports whether path, as spelled, is dir or below it.
func inside(path, dir string) bool {
	rel, err := filepath.Rel(dir, filepath.Clean(path))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// gitRule reports whether rule lets agy run git, as a command or a tool of
// its own.
func gitRule(rule string) bool {
	cmd, ok := strings.CutPrefix(rule, "command(regex:")
	if !ok {
		return strings.HasPrefix(rule, "git")
	}
	cmd = strings.TrimLeft(cmd, "^(")
	return cmd == "git" || strings.HasPrefix(cmd, "git ") || strings.HasPrefix(cmd, "git$") || strings.HasPrefix(cmd, "git\\s") || strings.HasPrefix(cmd, "git)")
}

// Private checks that path is a directory only its owner can use, as the
// framework's folders must be. One that is missing passes: it is made so.
func Private(path string) Result {
	const name = "folder"
	info, err := os.Stat(path)
	switch {
	case os.IsNotExist(err):
		return ok(name, path+": not made yet, and made private when it is")
	case err != nil:
		return Result{Name: name, Status: Fail, Detail: err.Error()}
	case !info.IsDir():
		return Result{Name: name, Status: Fail, Detail: path + " is not a directory", Fix: "move it aside"}
	case info.Mode().Perm()&0o077 != 0:
		return Result{Name: name, Status: Warn, Detail: fmt.Sprintf("other users can reach %s (mode %o)", path, info.Mode().Perm()),
			Fix: "chmod 700 " + path}
	}
	return ok(name, path+": private")
}
