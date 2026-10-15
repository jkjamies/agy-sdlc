package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/jkjamies/agy-sdlc/internal/app"
	"github.com/jkjamies/agy-sdlc/internal/doctor"
	"github.com/jkjamies/agy-sdlc/internal/repoconfig"
)

// repoList is a flag given once per repo.
type repoList []string

func (r *repoList) String() string     { return strings.Join(*r, ",") }
func (r *repoList) Set(v string) error { *r = append(*r, v); return nil }

var loginPattern = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})$`)

// initCmd makes this machine's folders, private, and the first configs, from
// its flags. It keeps whatever is already there, and says what to do next.
func initCmd(args []string) (int, error) {
	home, _ := os.UserHomeDir()
	fs, e := newFlags("init")
	work := fs.String("work", filepath.Join(home, ".agy-sdlc", "work"), "the work root agy may write")
	clientID := fs.String("client-id", "", "for a new App config: the GitHub App's client ID, on its settings page")
	owner := fs.String("owner", "", "for a new App config: your GitHub login")
	var repos repoList
	fs.Var(&repos, "repo", "for a new orchestrator config: a repo config whose GitHub issues are tickets; once per repo")
	if err := fs.Parse(args); err != nil {
		return 1, err
	}
	// Every answer is checked before anything is written, so a refusal
	// leaves nothing half made.
	if *owner != "" && !loginPattern.MatchString(*owner) {
		return 1, fmt.Errorf("--owner %q isn't a GitHub login", *owner)
	}
	if strings.TrimSpace(*clientID) != *clientID || strings.ContainsAny(*clientID, " \"\\/") {
		return 1, fmt.Errorf("--client-id %q isn't a client ID", *clientID)
	}
	for _, name := range repos {
		if _, err := repoconfig.Load(e.configDir, name); err != nil {
			return 1, fmt.Errorf("--repo %s: %w", name, err)
		}
	}
	for _, dir := range []string{filepath.Dir(e.orchPath), filepath.Dir(app.ExpandHome(app.DefaultLogin)), e.stateRoot, e.outputs, e.queueDir, *work} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return 1, err
		}
	}
	fmt.Println("Folders: made where missing, readable by you alone.")

	switch _, err := os.Stat(e.appPath); {
	case err == nil:
		fmt.Printf("App config: kept %s.\n", e.appPath)
	case !errors.Is(err, os.ErrNotExist):
		return 1, err
	case *clientID == "" || *owner == "":
		return 1, fmt.Errorf("there is no App config at %s: give --client-id, the App's client ID, and --owner, your GitHub login", e.appPath)
	default:
		cfg := map[string]any{"client_id": *clientID, "owner": *owner, "review_bots": []string{"coderabbitai[bot]"}}
		if err := writeNew(e.appPath, cfg); err != nil {
			return 1, err
		}
		fmt.Printf("App config: wrote %s.\n", e.appPath)
	}

	switch _, err := os.Stat(e.orchPath); {
	case err == nil:
		fmt.Printf("Orchestrator config: kept %s.\n", e.orchPath)
	case !errors.Is(err, os.ErrNotExist):
		return 1, err
	case len(repos) == 0:
		fmt.Printf("Orchestrator config: not written; give --repo with a repo config's name, once for each repo whose issues are tickets.\n")
	default:
		var github []map[string]string
		for _, name := range repos {
			github = append(github, map[string]string{"repo": name})
		}
		if err := writeNew(e.orchPath, map[string]any{"github": github}); err != nil {
			return 1, err
		}
		fmt.Printf("Orchestrator config: wrote %s.\n", e.orchPath)
	}

	if rules := agyRules(e, *work); len(rules) > 0 {
		fmt.Printf("\nagy needs exactly these in permissions.allow of %s:\n", doctor.AgySettings(home))
		for _, r := range rules {
			fmt.Printf("  %s\n", r)
		}
	}
	fmt.Println("\nNext: agy-orchestrator login, then agy-orchestrator doctor.")
	return 0, nil
}

// agyRules are the permissions agy needs for the repos the orchestrator
// config names: the work root to write, and the checks they let it run.
func agyRules(e *env, work string) []string {
	rules := []string{"write_file(" + filepath.Clean(work) + "/)"}
	c, err := loadConfig(e.orchPath)
	if err != nil {
		return rules
	}
	seen := map[string]bool{}
	for _, name := range c.repoNames() {
		cfg, err := repoconfig.Load(e.configDir, name)
		if err != nil {
			continue
		}
		for _, ch := range cfg.Checks {
			if rule := "command(regex:^" + strings.Join(ch.Command, " ") + "$)"; ch.AgentMayRun && !seen[rule] {
				seen[rule] = true
				rules = append(rules, rule)
			}
		}
	}
	return rules
}

// writeNew writes v as JSON to a file that must not exist yet, readable by
// its owner alone.
func writeNew(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, werr := f.Write(append(b, '\n'))
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	return werr
}
