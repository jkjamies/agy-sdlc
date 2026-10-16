package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"

	"github.com/jkjamies/agy-sdlc/internal/doctor"
	"github.com/jkjamies/agy-sdlc/internal/githubapp"
	"github.com/jkjamies/agy-sdlc/internal/repoconfig"
)

// configExample says where a first repo config can come from.
const configExample = "with agy-orchestrator repo add OWNER/REPO, or Add on the page's Setup, for a repository the App is installed on"

// initCmd makes this machine's folders, private, and the first configs, from
// its flags. It keeps the configs already there, makes private the folders
// that aren't, and says what to do next.
func initCmd(args []string) (int, error) {
	home, _ := os.UserHomeDir()
	fs, e := newFlags("init")
	work := fs.String("work", filepath.Join(home, ".agy-sdlc", "work"), "the work root agy may write")
	clientID := fs.String("client-id", "", "for a new App config: the GitHub App's client ID, on its settings page")
	owner := fs.String("owner", "", "for a new App config: your GitHub login")
	for _, a := range args {
		if name, _, _ := strings.Cut(strings.TrimLeft(a, "-"), "="); name == "repo" && strings.HasPrefix(a, "-") {
			return 1, errors.New("init takes no --repo: add a repo with agy-orchestrator repo add OWNER/REPO, with --issues to take its issues as tickets, or take a repo config's with agy-orchestrator repo issues NAME on")
		}
	}
	if err := fs.Parse(args); err != nil {
		return 1, err
	}
	// Every answer is checked before anything is written, so a refusal
	// leaves nothing half made.
	if *owner != "" && !githubapp.IsLogin(*owner) {
		return 1, fmt.Errorf("--owner %q isn't a GitHub login: give the username your GitHub profile shows, without an @, such as octocat, or octocat_acme for an enterprise's managed user", *owner)
	}
	if *clientID != "" {
		if err := checkClientID(*clientID); err != nil {
			return 1, fmt.Errorf("--client-id: %w", err)
		}
	}
	newApp := false
	switch _, err := os.Stat(e.appPath); {
	case err == nil:
	case !errors.Is(err, os.ErrNotExist):
		return 1, err
	case *clientID == "" || *owner == "":
		return 1, fmt.Errorf("there is no App config at %s: give --client-id, the App's client ID, and --owner, your GitHub login", e.appPath)
	default:
		newApp = true
	}
	settings := doctor.AgySettings(home)
	w, err := resolved(*work)
	if err != nil {
		return 1, fmt.Errorf("--work: %w", err)
	}
	if err := e.apart(w, settings); err != nil {
		return 1, err
	}
	if err := e.claimable(w); err != nil {
		return 1, err
	}
	tightened, err := e.makeFolders(w)
	if err != nil {
		return 1, err
	}
	// Made, the folders are compared again by what they name.
	if err := e.apart(w, settings); err != nil {
		return 1, err
	}
	fmt.Println("Folders: made where missing, readable by you alone.")
	for _, dir := range tightened {
		fmt.Printf("  made private: %s\n", dir)
	}
	// The repo configs' folder, where it is missing. One already there is
	// left as it is: it holds no secret, and may be a checkout's.
	switch _, err := os.Stat(e.configDir); {
	case errors.Is(err, os.ErrNotExist):
		if err := os.MkdirAll(e.configDir, 0o700); err != nil {
			return 1, err
		}
		fmt.Printf("Repo configs: made %s. Add one JSON file per target repo, %s.\n", e.configDir, configExample)
	case err != nil:
		return 1, err
	default:
		fmt.Printf("Repo configs: %s.\n", e.configDir)
	}

	if newApp {
		cfg := map[string]any{"client_id": *clientID, "owner": *owner, "review_bots": []string{"coderabbitai[bot]"}}
		if err := writeNew(e.appPath, cfg); err != nil {
			return 1, err
		}
		fmt.Printf("App config: wrote %s.\n", e.appPath)
	} else {
		fmt.Printf("App config: kept %s.\n", e.appPath)
		if *clientID != "" || *owner != "" {
			fmt.Println("  --client-id and --owner are for a new one; edit the config to change it.")
		}
	}

	switch _, err := os.Stat(e.orchPath); {
	case err == nil:
		fmt.Printf("Orchestrator config: kept %s.\n", e.orchPath)
	case !errors.Is(err, os.ErrNotExist):
		return 1, err
	default:
		// With no ticket sources yet: serve runs, and its page with it, and
		// repo add or the page adds the first.
		if err := writeNew(e.orchPath, map[string]any{}); err != nil {
			return 1, err
		}
		fmt.Printf("Orchestrator config: wrote %s, with no ticket sources yet.\n", e.orchPath)
	}

	rules, unread := agyRules(e, w)
	fmt.Printf("\nagy needs exactly these in permissions.allow of %s:\n", settings)
	for _, r := range rules {
		fmt.Printf("  %s\n", printable(r))
	}
	if len(unread) > 0 {
		fmt.Printf("They leave out the checks of %s, whose repo configs don't load; agy-orchestrator doctor says why.\n", printable(strings.Join(unread, ", ")))
	}
	fmt.Println("agy-orchestrator agy-rules --write adds them, keeping everything else there.")
	fmt.Println("\nNext: agy-orchestrator login; agy-orchestrator repo add OWNER/REPO for each repo, with --issues to take its GitHub issues; agy-orchestrator jira set, for Jira's; then agy-orchestrator doctor.")
	return 0, nil
}

// claimable refuses, before any is made, a folder of the framework's that
// init can't make private: a link, which sends what goes there elsewhere,
// one that isn't a folder of this user's, or the home folder.
func (e *env) claimable(work string) error {
	for _, dir := range e.folders(work) {
		if err := notHome(dir); err != nil {
			return err
		}
		info, err := os.Lstat(dir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return err
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		switch {
		case info.Mode()&os.ModeSymlink != 0:
			return fmt.Errorf("%s is a link: make it a folder of its own, or give the folder it links to", dir)
		case !info.IsDir():
			return fmt.Errorf("%s is not a folder", dir)
		case !ok || int(st.Uid) != os.Getuid():
			return fmt.Errorf("%s belongs to another user: use a folder of your own", dir)
		}
	}
	return nil
}

// notHome refuses the home folder, or one above it, as a folder of the
// framework's: it holds more than the framework's files, which init would
// make private along with it.
func notHome(dir string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil
	}
	switch in, err := within(home, dir); {
	case err != nil:
		return err
	case in:
		return fmt.Errorf("%s holds your home folder: give the framework's files a folder of their own, such as ~/.agy-sdlc", dir)
	}
	return nil
}

// makeFolders makes the framework's folders where they are missing, and
// makes private those that aren't, which it lists.
func (e *env) makeFolders(work string) ([]string, error) {
	var tightened []string
	for _, dir := range e.folders(work) {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
		info, err := os.Lstat(dir)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("%s is not a folder", dir)
		}
		if info.Mode().Perm()&0o077 != 0 {
			if err := os.Chmod(dir, 0o700); err != nil {
				return nil, err
			}
			tightened = append(tightened, dir)
		}
	}
	return tightened, nil
}

// agyRules are the permissions agy needs for the repos the orchestrator
// config names: the work root to write, and the checks they let it run,
// each taken literally. unread are the repos whose configs don't load.
func agyRules(e *env, work string) (rules, unread []string) {
	rules = []string{"write_file(" + work + "/)"}
	c, err := loadConfig(e.orchPath)
	if err != nil {
		return rules, nil
	}
	seen := map[string]bool{}
	for _, name := range c.repoNames() {
		cfg, err := repoconfig.Load(e.configDir, name)
		if err != nil {
			unread = append(unread, name)
			continue
		}
		for _, ch := range cfg.Checks {
			if rule := doctor.CommandRule(ch.Command); ch.AgentMayRun && !seen[rule] {
				seen[rule] = true
				rules = append(rules, rule)
			}
		}
	}
	return rules, unread
}

// scalarList is a JSON array of strings, numbers, booleans and nulls as
// MarshalIndent lays it out, one element a line.
var scalarList = regexp.MustCompile(`\[\n(?:[ \t]*(?:"(?:[^"\\\n]|\\.)*"|-?[0-9][0-9.eE+-]*|true|false|null),?\n)+[ \t]*\]`)

// readable is indented JSON with each list of plain values on one line, as
// a person writes a command: ["npm", "run", "test"].
func readable(b []byte) []byte {
	return scalarList.ReplaceAllFunc(b, func(list []byte) []byte {
		var items []json.RawMessage
		if json.Unmarshal(list, &items) != nil {
			return list
		}
		parts := make([]string, len(items))
		for i, it := range items {
			parts[i] = string(it)
		}
		return []byte("[" + strings.Join(parts, ", ") + "]")
	})
}

// writeNew writes v as JSON to a file that must not exist yet, readable by
// its owner alone.
func writeNew(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	b = readable(b)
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
