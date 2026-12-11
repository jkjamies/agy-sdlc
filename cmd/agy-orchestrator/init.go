package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/doctor"
	"github.com/jkjamies/agy-sdlc/internal/platform/app"
	"github.com/jkjamies/agy-sdlc/internal/platform/ghname"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
)

// initCmd makes this machine's folders, private, and the first configs, from
// its flags. It keeps the configs already there, makes private the folders
// that aren't, and says what to do next.
func initCmd(args []string) (int, error) {
	home, _ := os.UserHomeDir()
	fs, e := newFlags("init")
	work := fs.String("work", filepath.Join(home, layout.HomeDirName, "work"), "the work root agy may write")
	accountID := fs.String("account", "", "account ID for the initial GitHub account; defaults to <owner>-<mode>")
	clientID := fs.String("client-id", "", "for a new GitHub account: the GitHub App's client ID, on its settings page")
	owner := fs.String("owner", "", "for a new GitHub account: your GitHub login")
	tokenMode := fs.Bool("token", false, "for a new GitHub account: authenticate with a personal access token instead of a GitHub App")
	for _, a := range args {
		if name, _, _ := strings.Cut(strings.TrimLeft(a, "-"), "="); name == "repo" && strings.HasPrefix(a, "-") {
			return 1, errors.New("init takes no --repo: take a repository's GitHub issues as tickets with agy-orchestrator repo issues NAME on")
		}
	}
	if err := fs.Parse(args); err != nil {
		return 1, err
	}
	// Every answer is checked before anything is written, so a refusal
	// leaves nothing half made.
	if *accountID != "" && !app.ValidAccountID(*accountID) {
		return 1, fmt.Errorf("--account %q must match ^[a-z0-9][a-z0-9-]{0,31}$", *accountID)
	}
	if *owner != "" && (!ghname.IsLogin(*owner) || len(secretscan.Found(*owner)) > 0) {
		return 1, errors.New("--owner isn't a GitHub login: give the username your GitHub profile shows, without an @, such as octocat, or octocat_acme for an enterprise's managed user")
	}
	if *clientID != "" {
		if err := checkClientID(*clientID); err != nil {
			return 1, fmt.Errorf("--client-id: %w", err)
		}
	}
	newDefaults := false
	switch _, err := os.Stat(e.appPath); {
	case err == nil:
	case !errors.Is(err, os.ErrNotExist):
		return 1, err
	default:
		newDefaults = true
	}
	existingAccounts, err := listAccountFiles(app.AccountsDir(e.appPath))
	if err != nil {
		return 1, err
	}
	newAccount := len(existingAccounts) == 0
	if newAccount && (*owner == "" || (!*tokenMode && *clientID == "")) {
		return 1, fmt.Errorf("there is no GitHub account under %s: give --client-id, the App's client ID (or --token), and --owner, your GitHub login", app.AccountsDir(e.appPath))
	}
	initAccountID := ""
	if newAccount {
		mode := app.AuthApp
		if *tokenMode {
			mode = app.AuthToken
		}
		initAccountID = *accountID
		if initAccountID == "" {
			initAccountID = app.SuggestAccountID(*owner, mode)
		}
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

	if newDefaults {
		cfg := map[string]any{"review_bots": []string{"coderabbitai[bot]"}}
		if err := writeNew(e.appPath, cfg); err != nil {
			return 1, err
		}
		fmt.Printf("GitHub defaults: wrote %s.\n", e.appPath)
	} else {
		fmt.Printf("GitHub defaults: kept %s.\n", e.appPath)
	}
	if newAccount {
		acctCfg := map[string]any{"id": initAccountID, "owner": *owner}
		if *tokenMode {
			acctCfg["auth_mode"] = app.AuthToken
		}
		if *clientID != "" {
			acctCfg["client_id"] = *clientID
		}
		acctPath := app.AccountPath(e.appPath, initAccountID)
		if err := writeNew(acctPath, acctCfg); err != nil {
			return 1, err
		}
		fmt.Printf("GitHub account: wrote %s.\n", acctPath)
	} else {
		fmt.Printf("GitHub accounts: kept %s (%s).\n", app.AccountsDir(e.appPath), strings.Join(existingAccounts, ", "))
		if *clientID != "" || *owner != "" || *accountID != "" {
			fmt.Println("  --account, --client-id and --owner are for initial setup; use agy-orchestrator account add or account set.")
		}
	}

	switch _, err := os.Stat(e.orchPath); {
	case err == nil:
		fmt.Printf("Orchestrator config: kept %s.\n", e.orchPath)
	case !errors.Is(err, os.ErrNotExist):
		return 1, err
	default:
		// With no ticket sources yet: serve runs, and its page with it, and
		// repo issues or the page enables the first.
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
	fmt.Printf("and in permissions.deny:\n  %s\n", doctor.MCPDenyRule)
	if len(unread) > 0 {
		fmt.Printf("They leave out the checks of %s, which don't load; agy-orchestrator doctor says why.\n", printable(strings.Join(unread, ", ")))
	}
	fmt.Println("agy-orchestrator agy-rules --write adds them, keeping everything else there.")
	fmt.Println("\nNext: agy-orchestrator login; agy-orchestrator repo issues NAME on for each repo whose GitHub issues are tickets; agy-orchestrator jira set, for Jira's; then agy-orchestrator doctor.")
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
		if err := os.MkdirAll(dir, layout.DirMode); err != nil {
			return nil, err
		}
		info, err := os.Lstat(dir)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("%s is not a folder", dir)
		}
		if info.Mode().Perm()&layout.PrivatePermMask != 0 {
			if err := os.Chmod(dir, layout.DirMode); err != nil {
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
	resolve := e.passRepoResolver(context.Background(), c.GitHub)
	seen := map[string]bool{}
	for _, name := range c.repoNames() {
		cfg, err := resolve(name)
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

func agyRulesFor(e *env, work string, entries []repoEntry) []string {
	rules := []string{"write_file(" + work + "/)"}
	c, err := loadConfig(e.orchPath)
	if err != nil {
		return rules
	}
	byName := map[string]repoEntry{}
	for _, en := range entries {
		byName[en.Name] = en
	}
	seen := map[string]bool{}
	for _, name := range c.repoNames() {
		en, ok := byName[name]
		if !ok || en.Err != nil {
			continue
		}
		for _, ch := range en.Cfg.Checks {
			if rule := doctor.CommandRule(ch.Command); ch.AgentMayRun && !seen[rule] {
				seen[rule] = true
				rules = append(rules, rule)
			}
		}
	}
	return rules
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
	if found := secretscan.Found(string(b)); len(found) > 0 {
		return fmt.Errorf("%s holds what looks like a credential (%s); secrets belong in their own files", path, strings.Join(found, ", "))
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, layout.FileMode)
	if err != nil {
		return err
	}
	_, werr := f.Write(append(b, '\n'))
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	return werr
}
