package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/jkjamies/agy-sdlc/internal/app"
	"github.com/jkjamies/agy-sdlc/internal/ghname"
	"github.com/jkjamies/agy-sdlc/internal/githubapp"
	"github.com/jkjamies/agy-sdlc/internal/repoconfig"
)

const (
	repoUsage           = "usage: agy-orchestrator repo add OWNER/REPO [--name NAME] [--preset auto|node|go|gradle|swift|none] [--check NAME=COMMAND]... [--issues] [--coderabbit=true|false] | repo set NAME [flags] | repo issues NAME on|off | repo coderabbit NAME on|off"
	repoSetUsage        = "usage: agy-orchestrator repo set NAME [--base BRANCH] [--clone-url URL] [--setup COMMAND]... [--check NAME=COMMAND]... [--reviewer LOGIN]... [--ignore-check NAME]... [--no-ignore-checks] [--sandbox-checks=true|false] [--coderabbit=true|false] [--model MODEL]"
	repoAddUsage        = "usage: agy-orchestrator repo add OWNER/REPO [--name NAME] [--preset auto|node|go|gradle|swift|none] [--check NAME=COMMAND]... [--issues] [--coderabbit=true|false]"
	repoIssuesUsage     = "usage: agy-orchestrator repo issues NAME on|off"
	repoCodeRabbitUsage = "usage: agy-orchestrator repo coderabbit NAME on|off"
)

// repoCmd adds a repo config, from what GitHub says of the repository,
// changes one, takes its GitHub issues as tickets or stops, or turns the
// CodeRabbit CLI review of its changes on or off.
func repoCmd(args []string) (int, error) {
	if len(args) == 0 {
		return 1, errors.New(repoUsage)
	}
	switch args[0] {
	case "add":
		return repoAddCmd(args[1:])
	case "set":
		return repoSetCmd(args[1:])
	case "issues":
		return repoIssuesCmd(args[1:])
	case "coderabbit":
		return repoCodeRabbitCmd(args[1:])
	}
	return 1, fmt.Errorf("%q isn't a repo command; %s", args[0], repoUsage)
}

// leading takes the arguments before the first flag, so that flags may
// follow them, as in repo add OWNER/REPO --issues.
func leading(args []string) (pos, rest []string) {
	for len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		pos, args = append(pos, args[0]), args[1:]
	}
	return pos, args
}

// checkList is --check, once per check, as NAME=COMMAND.
type checkList []repoconfig.Check

func (c *checkList) String() string { return "" }

func (c *checkList) Set(v string) error {
	name, command, _ := strings.Cut(v, "=")
	name, words := strings.TrimSpace(name), strings.Fields(command)
	if name == "" || len(words) == 0 {
		return errors.New("a check is NAME=COMMAND, such as test=npm test")
	}
	*c = append(*c, repoconfig.Check{Name: name, Command: words})
	return nil
}

func repoAddCmd(args []string) (int, error) {
	pos, rest := leading(args)
	fs, e := newFlags("repo add")
	name := fs.String("name", "", "the repo config's name; by default the repository's, in lower case")
	preset := fs.String("preset", "auto", "the toolchain its setup and checks are for: auto, told from the repository's files, or node, go, gradle, swift or none")
	var checks checkList
	fs.Var(&checks, "check", "a check, as NAME=COMMAND with the command's words split at spaces, in place of the preset's; once per check")
	issues := fs.Bool("issues", false, "take its GitHub issues as tickets too")
	coderabbit := fs.Bool("coderabbit", true, "review its changes with the CodeRabbit CLI; false sends those that pass their checks up as drafts for you")
	if err := fs.Parse(rest); err != nil {
		return 1, err
	}
	if pos = append(pos, fs.Args()...); len(pos) != 1 {
		return 1, errors.New(repoAddUsage)
	}
	ctx, cancel := context.WithTimeout(context.Background(), installedWait)
	defer cancel()
	added, err := e.addRepo(ctx, pos[0], repoChoice{Name: *name, Preset: *preset, Checks: checks})
	if err != nil {
		return 1, err
	}
	b, err := os.ReadFile(added.Path)
	if err != nil {
		return 1, err
	}
	fmt.Printf("Wrote %s:\n%s\n", added.Path, b)
	for _, note := range added.Notes {
		fmt.Println("- " + note)
	}
	if *issues {
		said, err := e.takeIssues(added.Name, true)
		if err != nil {
			return 1, fmt.Errorf("the config is written, but its issues aren't tickets: %w", err)
		}
		fmt.Println(said)
	}
	if !*coderabbit {
		said, err := e.useCodeRabbit(added.Name, false)
		if err != nil {
			return 1, fmt.Errorf("the config is written, but CodeRabbit is still on for it: %w", err)
		}
		fmt.Println(said)
	}
	fmt.Println("\nNext: agy-orchestrator doctor, which tries its clone and finds its checks' programs.")
	return 0, nil
}

// commandList is a flag given once per command, its words split at spaces.
type commandList []repoconfig.Command

func (c *commandList) String() string { return "" }

func (c *commandList) Set(v string) error {
	words := strings.Fields(v)
	if len(words) == 0 {
		return errors.New("a command needs a word, such as npm ci")
	}
	*c = append(*c, words)
	return nil
}

// wordList is a flag given once per word.
type wordList []string

func (w *wordList) String() string { return "" }

func (w *wordList) Set(v string) error {
	if v = strings.TrimSpace(v); v == "" {
		return errors.New("it needs a value")
	}
	*w = append(*w, v)
	return nil
}

// repoSetCmd changes a repo config's settings, keeping the rest. Each list
// given takes the place of the one there; edit repo NAME changes anything
// else, such as a check's timeout.
func repoSetCmd(args []string) (int, error) {
	pos, rest := leading(args)
	fs, e := newFlags("repo set")
	base := fs.String("base", "", "the branch its pull requests go to")
	cloneURL := fs.String("clone-url", "", "where to clone it from, over SSH")
	var setupCommands commandList
	fs.Var(&setupCommands, "setup", "a setup command, its words split at spaces, run before the agent; once per command, in place of those there")
	var checks checkList
	fs.Var(&checks, "check", "a check, as NAME=COMMAND with the command's words split at spaces; once per check, in place of those there")
	var reviewers wordList
	fs.Var(&reviewers, "reviewer", "a login, or org/team, asked to review its pull requests; once per reviewer, in place of those there")
	var ignore wordList
	fs.Var(&ignore, "ignore-check", "a check of its pull requests, by name, that a draft doesn't wait for, such as a flaky one; once per check, in place of those there")
	noIgnore := fs.Bool("no-ignore-checks", false, "ignore none of its pull requests' checks")
	sandbox := fs.Bool("sandbox-checks", false, "run its setup and checks under Seatbelt, denied your secrets")
	coderabbit := fs.Bool("coderabbit", true, "review its changes with the CodeRabbit CLI; false sends those that pass their checks up as drafts for you")
	model := fs.String("model", "", "the agy model for it")
	if err := fs.Parse(rest); err != nil {
		return 1, err
	}
	if pos = append(pos, fs.Args()...); len(pos) != 1 {
		return 1, errors.New(repoSetUsage)
	}
	if *noIgnore && len(ignore) > 0 {
		return 1, errors.New("--ignore-check and --no-ignore-checks together say two things; give one")
	}
	f, err := e.file("repo", pos[0])
	if err != nil {
		return 1, err
	}
	err = f.Update(func(o *object, exists bool) error {
		if !exists {
			return fmt.Errorf("there is no repo config %s: agy-orchestrator repo add OWNER/REPO writes a first one", f.Name)
		}
		set := func(key string, v any) { _ = o.Set(key, v) }
		changed := 0
		fs.Visit(func(fl *flag.Flag) {
			changed++
			switch fl.Name {
			case "base":
				set("base_branch", *base)
			case "clone-url":
				set("clone_url", *cloneURL)
			case "setup":
				set("setup", setupCommands)
			case "check":
				var list []firstCheck
				for _, c := range checks {
					list = append(list, firstCheck{Name: c.Name, Command: c.Command})
				}
				set("checks", list)
			case "reviewer":
				set("reviewers", reviewers)
			case "ignore-check":
				set("ignore_checks", ignore)
			case "no-ignore-checks":
				if *noIgnore {
					o.Delete("ignore_checks")
				}
			case "sandbox-checks":
				set("sandbox_checks", *sandbox)
			case "coderabbit":
				codeRabbitOn(o, *coderabbit)
			case "model":
				set("model", *model)
			default:
				changed--
			}
		})
		if changed == 0 {
			return errors.New("give a setting to change; " + repoSetUsage)
		}
		return nil
	})
	if err != nil {
		return 1, err
	}
	fmt.Printf("Saved %s.\n", f.Path)
	return 0, nil
}

func repoIssuesCmd(args []string) (int, error) {
	pos, rest := leading(args)
	fs, e := newFlags("repo issues")
	if err := fs.Parse(rest); err != nil {
		return 1, err
	}
	if pos = append(pos, fs.Args()...); len(pos) != 2 || (pos[1] != "on" && pos[1] != "off") {
		return 1, errors.New(repoIssuesUsage)
	}
	said, err := e.takeIssues(pos[0], pos[1] == "on")
	if err != nil {
		return 1, err
	}
	fmt.Println(said)
	return 0, nil
}

func repoCodeRabbitCmd(args []string) (int, error) {
	pos, rest := leading(args)
	fs, e := newFlags("repo coderabbit")
	if err := fs.Parse(rest); err != nil {
		return 1, err
	}
	if pos = append(pos, fs.Args()...); len(pos) != 2 || (pos[1] != "on" && pos[1] != "off") {
		return 1, errors.New(repoCodeRabbitUsage)
	}
	said, err := e.useCodeRabbit(pos[0], pos[1] == "on")
	if err != nil {
		return 1, err
	}
	fmt.Println(said)
	return 0, nil
}

// useCodeRabbit turns the CodeRabbit CLI review of a repo's changes on or
// off, as repo coderabbit and the page's switch do. Off, a change that
// passes its checks goes up unreviewed, as a draft for the owner; on, as it
// is unless turned off, a clean review readies it for review. Each run
// reads the config afresh, so it holds from the next one.
func (e *env) useCodeRabbit(repo string, on bool) (string, error) {
	f, err := e.file("repo", repo)
	if err != nil {
		return "", err
	}
	err = f.Update(func(o *object, exists bool) error {
		if !exists {
			return fmt.Errorf("there is no repo config %s: agy-orchestrator repo add OWNER/REPO writes a first one", f.Name)
		}
		codeRabbitOn(o, on)
		return nil
	})
	if err != nil {
		return "", err
	}
	if on {
		return repo + "'s changes get the CodeRabbit CLI review from the next run: a clean one readies them for review.", nil
	}
	return repo + "'s changes skip the CodeRabbit CLI review from the next run: those that pass their checks go up as drafts for you.", nil
}

// codeRabbitOn writes a repo config's CodeRabbit setting into o, for every
// command and the page alike: on is the config without the field, its one
// form.
func codeRabbitOn(o *object, on bool) {
	if on {
		o.Delete("coderabbit_off")
		return
	}
	_ = o.Set("coderabbit_off", true)
}

// repoChoice is what the owner chose for a new repo config, over what its
// repository's files suggest.
type repoChoice struct {
	Name   string             // the config's name; by default the repository's
	Preset string             // auto, node, go, gradle, swift or none
	Checks []repoconfig.Check // in place of the preset's, when any
}

// added is a repo config addRepo wrote.
type added struct {
	Name, Path string
	Notes      []string // what to look at in it
}

// repoName is a repository's name, after its owner's.
var repoName = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}$`)

// A new repo config points the agent at the usual instruction files, used
// only where they exist and protected wherever they don't, and protects
// CI, code owners and the folders agents and editors take their settings,
// hooks and tasks from: a change there could give the agent, or whatever
// runs next in that repository, more than the owner meant.
var (
	firstInstructions = []string{"AGENTS.md", "CLAUDE.md", "GEMINI.md"}
	firstProtected    = []string{".github/", "**/CODEOWNERS", ".agents/", ".claude/", ".gemini/", ".cursor/", ".vscode/"}
)

// firstConfig is a new repo config as addRepo writes it: what a first one
// sets, in the order a person reads it.
type firstConfig struct {
	Name               string               `json:"name"`
	CloneURL           string               `json:"clone_url"`
	BaseBranch         string               `json:"base_branch"`
	Setup              []repoconfig.Command `json:"setup"`
	Checks             []firstCheck         `json:"checks"`
	InstructionFiles   []string             `json:"instruction_files"`
	ProtectedPaths     []string             `json:"protected_paths"`
	BlockingSeverities []string             `json:"blocking_severities"`
}

type firstCheck struct {
	Name    string             `json:"name"`
	Command repoconfig.Command `json:"command"`
	Timeout string             `json:"timeout,omitempty"`
}

// addRepo writes a first repo config for the GitHub repository fullName,
// OWNER/REPO, from what GitHub says of it: where to clone it from, its
// default branch, and setup and checks for its toolchain. It asks GitHub as
// the owner, through the App, so the repository is one the App is
// installed on and the owner can reach. It refuses a repository a config
// names already, or a name a config has.
func (e *env) addRepo(ctx context.Context, fullName string, choice repoChoice) (added, error) {
	owner, repo, ok := strings.Cut(strings.TrimSpace(fullName), "/")
	if !ok || !ghname.IsLogin(owner) || !repoName.MatchString(repo) || strings.Trim(repo, ".") == "" {
		return added{}, fmt.Errorf("%q isn't a repository: give it as OWNER/REPO, as GitHub shows it", fullName)
	}
	if choice.Name != "" && !repoconfig.ValidName(choice.Name) {
		return added{}, fmt.Errorf("%q can't name a repo config: give lower case letters, digits and dashes", choice.Name)
	}
	names, err := e.repoConfigNames()
	if err != nil {
		return added{}, fmt.Errorf("can't list the repo configs, whose folder agy-orchestrator init makes: %w", err)
	}
	ac, err := e.appConfig()
	if err != nil {
		return added{}, err
	}
	client, _, err := app.NewSession(ac).Client(ctx)
	if err != nil {
		return added{}, fmt.Errorf("GitHub, as you: %w", err)
	}
	at := "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(repo)
	var info struct {
		FullName      string `json:"full_name"`
		SSHURL        string `json:"ssh_url"`
		DefaultBranch string `json:"default_branch"`
		Archived      bool   `json:"archived"`
	}
	if err := client.Do(ctx, http.MethodGet, at, nil, &info); err != nil {
		return added{}, fmt.Errorf("GitHub shows you no %s/%s through the App, so check the App is installed on it: %w", owner, repo, err)
	}
	if info.Archived {
		return added{}, fmt.Errorf("%s is archived, so nothing can be pushed to it", info.FullName)
	}
	taken := map[string]bool{}
	for _, n := range names {
		taken[n] = true
		if cfg, err := repoconfig.Load(e.configDir, n); err == nil {
			if o, r, err := app.GitHubRepo(cfg.CloneURL); err == nil && strings.EqualFold(o+"/"+r, info.FullName) {
				return added{}, fmt.Errorf("the repo config %s names %s already", n, info.FullName)
			}
		}
	}
	name := choice.Name
	if name == "" {
		name = freeName(info.FullName, taken)
	} else if taken[name] {
		return added{}, fmt.Errorf("a repo config is named %s already: give the new one another name", name)
	}

	// What its root holds tells the toolchain. An empty repository has
	// nothing there, which GitHub answers with a 404.
	var root []struct {
		Name string `json:"name"`
	}
	ref := "?ref=" + url.QueryEscape(info.DefaultBranch)
	var notFound *githubapp.Error
	if err := client.Do(ctx, http.MethodGet, at+"/contents"+ref, nil, &root); err != nil && !(errors.As(err, &notFound) && notFound.Status == http.StatusNotFound) {
		return added{}, fmt.Errorf("%s's files: %w", info.FullName, err)
	}
	has := map[string]bool{}
	for _, f := range root {
		has[f.Name] = true
	}
	preset := choice.Preset
	if preset == "" || preset == "auto" {
		switch {
		case has["package.json"]:
			preset = "node"
		case has["go.mod"]:
			preset = "go"
		case has["gradlew"]:
			preset = "gradle"
		case has["Package.swift"]:
			preset = "swift"
		default:
			preset = "none"
		}
	}
	setupCommands := []repoconfig.Command{}
	var checks []firstCheck
	switch preset {
	case "node":
		pm, install := nodeInstall(has)
		setupCommands = append(setupCommands, install)
		scripts, err := packageScripts(ctx, client, at, ref)
		if err != nil {
			return added{}, fmt.Errorf("%s's package.json: %w", info.FullName, err)
		}
		// The scripts' names are the ones here, never the file's: what a
		// repository's files say is data, and goes in no command.
		for _, s := range []string{"lint", "typecheck", "check", "test", "build"} {
			if _, ok := scripts[s]; ok {
				checks = append(checks, firstCheck{Name: s, Command: repoconfig.Command{pm, "run", s}})
			}
		}
	case "go":
		checks = []firstCheck{{Name: "vet", Command: repoconfig.Command{"go", "vet", "./..."}}, {Name: "test", Command: repoconfig.Command{"go", "test", "./..."}}}
	case "gradle":
		checks = []firstCheck{{Name: "check", Command: repoconfig.Command{"./gradlew", "check"}, Timeout: "30m"}}
	case "swift":
		checks = []firstCheck{{Name: "build", Command: repoconfig.Command{"swift", "build"}}, {Name: "test", Command: repoconfig.Command{"swift", "test"}}}
	case "none":
	default:
		return added{}, fmt.Errorf("%q is none of the presets: auto, node, go, gradle, swift and none", choice.Preset)
	}
	if len(choice.Checks) > 0 {
		checks = nil
		for _, c := range choice.Checks {
			checks = append(checks, firstCheck{Name: c.Name, Command: c.Command})
		}
	}
	if len(checks) == 0 {
		return added{}, fmt.Errorf("%s's checks can't be told from its files: add it with agy-orchestrator repo add %s --check NAME=COMMAND, once for each check its CI runs", info.FullName, info.FullName)
	}
	cfg := firstConfig{Name: name, CloneURL: info.SSHURL, BaseBranch: info.DefaultBranch, Setup: setupCommands, Checks: checks,
		InstructionFiles: firstInstructions, ProtectedPaths: firstProtected, BlockingSeverities: []string{"critical", "major"}}
	path := filepath.Join(e.configDir, name+".json")
	if err := writeNew(path, cfg); err != nil {
		return added{}, err
	}
	if _, err := repoconfig.Load(e.configDir, name); err != nil {
		os.Remove(path)
		return added{}, fmt.Errorf("the config made for %s doesn't load, so it wasn't kept: %w", info.FullName, err)
	}

	var notes []string
	if len(choice.Checks) > 0 {
		notes = append(notes, "Its checks are the ones given.")
	} else {
		var named []string
		for _, c := range checks {
			named = append(named, c.Name)
		}
		notes = append(notes, fmt.Sprintf("Its checks are the %s preset's, %s: make them what its CI runs.", preset, strings.Join(named, ", ")))
	}
	var found []string
	for _, f := range firstInstructions {
		if has[f] {
			found = append(found, f)
		}
	}
	if len(found) == 0 {
		notes = append(notes, "Its root has none of "+strings.Join(firstInstructions, ", ")+", so the agent has the ticket alone to go on.")
	} else {
		notes = append(notes, "The agent follows its "+strings.Join(found, ", ")+".")
	}
	return added{Name: name, Path: path, Notes: notes}, nil
}

// freeName is a repo config's name for the repository fullName that no
// config has yet: the repository's name first, then its owner's and its
// together, then with a number after it. It adds the name to taken.
func freeName(fullName string, taken map[string]bool) string {
	owner, repo, _ := strings.Cut(fullName, "/")
	name := ""
	for _, try := range []string{configName(repo), configName(owner + "-" + repo)} {
		if try != "" && !taken[try] {
			name = try
			break
		}
	}
	for i := 2; name == ""; i++ {
		if try := configName(fmt.Sprintf("%s-%d", strings.TrimSuffix(configName(repo), "-"), i)); try != "" && repoconfig.ValidName(try) && !taken[try] {
			name = try
		}
	}
	taken[name] = true
	return name
}

// nodeInstall is the package manager a Node repository's lockfile names,
// and its install that keeps to the lockfile.
func nodeInstall(has map[string]bool) (string, repoconfig.Command) {
	switch {
	case has["pnpm-lock.yaml"]:
		return "pnpm", repoconfig.Command{"pnpm", "install", "--frozen-lockfile"}
	case has["yarn.lock"]:
		return "yarn", repoconfig.Command{"yarn", "install", "--frozen-lockfile"}
	case has["bun.lock"] || has["bun.lockb"]:
		return "bun", repoconfig.Command{"bun", "install", "--frozen-lockfile"}
	case has["package-lock.json"]:
		return "npm", repoconfig.Command{"npm", "ci"}
	}
	return "npm", repoconfig.Command{"npm", "install"}
}

// maxPackage bounds the package.json read for its scripts.
const maxPackage = 1 << 20

// packageScripts are the scripts the package.json at the repository's root
// names, at ref.
func packageScripts(ctx context.Context, client githubapp.Client, at, ref string) (map[string]string, error) {
	var file struct {
		Content  string `json:"content"`
		Encoding string `json:"encoding"`
	}
	if err := client.Do(ctx, http.MethodGet, at+"/contents/package.json"+ref, nil, &file); err != nil {
		return nil, err
	}
	if file.Encoding != "base64" || len(file.Content) > 2*maxPackage {
		return nil, errors.New("GitHub didn't send it whole, as base64, as for a file over 1 MB")
	}
	b, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(file.Content, "\n", ""))
	if err != nil {
		return nil, err
	}
	var pkg struct {
		Scripts map[string]string `json:"scripts"`
	}
	if err := json.Unmarshal(b, &pkg); err != nil {
		return nil, err
	}
	return pkg.Scripts, nil
}

// repoConfigNames are the repo configs in the config directory: its JSON
// files, or links to them.
func (e *env) repoConfigNames() ([]string, error) {
	entries, err := os.ReadDir(e.configDir)
	if err != nil {
		return nil, fmt.Errorf("the repo configs: %w", err)
	}
	var names []string
	for _, f := range entries {
		name, ok := strings.CutSuffix(f.Name(), ".json")
		if !ok || strings.HasPrefix(name, ".") {
			continue
		}
		if info, err := os.Stat(filepath.Join(e.configDir, f.Name())); err == nil && info.Mode().IsRegular() {
			names = append(names, name)
		}
	}
	return names, nil
}

// takeIssues takes repo's GitHub issues as tickets, or stops. Taking them
// needs a config whose repository is on GitHub. Stopping keeps the repo,
// off, so the issues it took go on to the end; a repo whose config is gone
// has none that can, and goes.
func (e *env) takeIssues(repo string, on bool) (string, error) {
	if !repoconfig.ValidName(repo) {
		return "", fmt.Errorf("%q can't name a repo config", repo)
	}
	cfg, cfgErr := repoconfig.Load(e.configDir, repo)
	if on {
		if cfgErr != nil {
			return "", fmt.Errorf("can't use the repo config, which agy-orchestrator repo add OWNER/REPO writes: %w", cfgErr)
		}
		if _, _, err := app.GitHubRepo(cfg.CloneURL); err != nil {
			return "", fmt.Errorf("%s's issues can't be tickets: %w", repo, err)
		}
	}
	err := e.editConfig(func(m map[string]json.RawMessage) error {
		var list []githubRepo
		if raw, ok := m["github"]; ok {
			if err := json.Unmarshal(raw, &list); err != nil {
				return fmt.Errorf("github: %w", err)
			}
		}
		i := slices.IndexFunc(list, func(g githubRepo) bool { return g.Repo == repo })
		switch {
		case on && i < 0:
			list = append(list, githubRepo{Repo: repo})
		case on:
			list[i].Off = false
		case i >= 0 && cfgErr != nil:
			list = slices.Delete(list, i, i+1)
		case i >= 0:
			list[i].Off = true
		}
		if len(list) == 0 {
			delete(m, "github")
			return nil
		}
		b, err := json.Marshal(list)
		m["github"] = b
		return err
	}, nil)
	if err != nil {
		return "", err
	}
	if on {
		return repo + "'s GitHub issues are tickets from the next pass.", nil
	}
	return repo + "'s GitHub issues stop being tickets from the next pass; those already taken go on to the end.", nil
}

// jiraOn takes Jira's tickets, or stops. Stopping keeps every setting and
// the token, so taking them again needs nothing entered, and the tickets
// already taken go on to the end.
func (e *env) jiraOn(on bool) (string, error) {
	err := e.editConfig(func(m map[string]json.RawMessage) error {
		raw, ok := m["jira"]
		if !ok || string(raw) == "null" {
			return errors.New("Jira isn't set up: agy-orchestrator jira set, or the page's Jira form, sets it up")
		}
		o, err := parseObject(raw)
		if err != nil {
			return fmt.Errorf("jira: %w", err)
		}
		if on {
			o.Delete("off")
		} else if err := o.Set("off", true); err != nil {
			return err
		}
		b, err := o.indented()
		m["jira"] = b
		return err
	}, nil)
	if err != nil {
		return "", err
	}
	if on {
		return "Jira's tickets are taken from the next pass.", nil
	}
	return "Jira takes no new tickets from the next pass; those already taken go on to the end. Its settings and token are kept, for jira on.", nil
}
