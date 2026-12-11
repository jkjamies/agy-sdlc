package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/platform/app"
	"github.com/jkjamies/agy-sdlc/internal/platform/ghname"
	"github.com/jkjamies/agy-sdlc/internal/platform/githubauth"
	"github.com/jkjamies/agy-sdlc/internal/platform/gitx"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
)

var errInvalidAccountID = errors.New("account id must match ^[a-z0-9][a-z0-9-]{0,31}$")

func normalizedAPIOrigin(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		raw = githubauth.DefaultAPI
	}
	if orig, err := gitx.HTTPSOrigin(raw); err == nil {
		return orig
	}
	return strings.TrimRight(strings.ToLower(raw), "/")
}

const (
	accountUsage       = "usage: agy-orchestrator account list | account add [ID] [--mode app|token] [--client-id ID] --owner LOGIN [flags] | account set ID [flags] | account remove ID [--force] [--delete-secrets]"
	accountAddUsage    = "usage: agy-orchestrator account add [ID] [--mode app|token] [--client-id ID] --owner LOGIN [--commit-author bot|owner] [--login FILE] [--api URL] [--web URL] [--max-rounds N] [--cap-label LABEL] [--review-bot BOT]..."
	accountSetUsage    = "usage: agy-orchestrator account set ID [--mode app|token] [--client-id ID] [--owner LOGIN] [--commit-author bot|owner] [--login FILE] [--api URL] [--web URL] [--max-rounds N] [--clear-max-rounds] [--cap-label LABEL] [--clear-cap-label] [--review-bot BOT]... [--clear-review-bots]"
	accountRemoveUsage = "usage: agy-orchestrator account remove ID [--force] [--delete-secrets]"
)

func accountCommands() map[string]func([]string) (int, error) {
	return map[string]func([]string) (int, error){
		"list":   accountListCmd,
		"add":    accountAddCmd,
		"set":    accountSetCmd,
		"remove": accountRemoveCmd,
	}
}

func accountCmd(args []string) (int, error) {
	if len(args) == 0 {
		return 1, errors.New(accountUsage)
	}
	if cmd := accountCommands()[args[0]]; cmd != nil {
		return cmd(args[1:])
	}
	return 1, fmt.Errorf("%q isn't an account command; %s", args[0], accountUsage)
}

func accountListCmd(args []string) (int, error) {
	fs, e := newFlags("account list")
	if err := fs.Parse(args); err != nil {
		return 1, err
	}
	if fs.NArg() > 0 {
		return 1, errors.New(accountUsage)
	}
	reg, err := e.registry()
	if err != nil {
		return 1, err
	}
	if len(reg.Order) == 0 {
		fmt.Println("No GitHub accounts configured. Run agy-orchestrator init or agy-orchestrator account add.")
		return 0, nil
	}
	for _, id := range reg.Order {
		ac, _ := reg.ResolveAccount(id)
		ac = e.applySingleLoginOverride(ac, len(reg.Order))
		status := "not logged in"
		t, lerr := githubauth.Store{Path: ac.LoginPath()}.Load()
		switch {
		case lerr == nil && !strings.EqualFold(t.Login, ac.Owner):
			status = "mismatch (logged in as " + printable(t.Login) + ")"
		case lerr == nil && ac.IsTokenAuth() && !githubauth.IsFineGrainedToken(t.Access):
			status = "wrong token type"
		case lerr == nil && !ac.IsTokenAuth() && githubauth.IsFineGrainedToken(t.Access):
			status = "wrong token type"
		case lerr == nil:
			status = "logged in as " + printable(t.Login)
		case !errors.Is(lerr, githubauth.ErrLoginNeeded):
			status = "unreadable login"
		}
		fmt.Printf("%-24s %-6s %-20s %s (%s)\n", printable(id), printable(ac.AuthMode), printable(ac.Owner), status, printable(ac.LoginPath()))
	}
	return 0, nil
}

// accountSettings are per-account fields changed by account add, account set,
// or single-account Setup page compatibility.
type accountSettings struct {
	AuthMode        *string
	ClientID        *string
	Owner           *string
	CommitAuthor    *string
	Login           *string
	API             *string
	Web             *string
	MaxRounds       *int
	ClearMaxRounds  bool
	CapLabel        *string
	ClearCapLabel   bool
	ReviewBots      *[]string
	ClearReviewBots bool
	Create          bool
	Before          func(app.Config) error
}

func (s accountSettings) empty() bool {
	return s.AuthMode == nil && s.ClientID == nil && s.Owner == nil && s.CommitAuthor == nil &&
		s.Login == nil && s.API == nil && s.Web == nil && s.MaxRounds == nil && !s.ClearMaxRounds &&
		s.CapLabel == nil && !s.ClearCapLabel && s.ReviewBots == nil && !s.ClearReviewBots
}

type accountFlagSet struct {
	mode            *string
	clientID        *string
	owner           *string
	author          *string
	login           *string
	api             *string
	web             *string
	maxRounds       *int
	clearMaxRounds  *bool
	capLabel        *string
	clearCapLabel   *bool
	reviewBots      wordList
	clearReviewBots *bool
}

func bindAccountFlags(fs *flag.FlagSet, allowClear bool) *accountFlagSet {
	f := &accountFlagSet{
		mode:      fs.String("mode", "", "how you authenticate to GitHub: app or token"),
		clientID:  fs.String("client-id", "", "the GitHub App's client ID (required in app mode)"),
		owner:     fs.String("owner", "", "your GitHub login (or EMU handle)"),
		author:    fs.String("commit-author", "", "whom commits name as author: bot or owner"),
		login:     fs.String("login", "", "override login file path (default ~/.agy-sdlc/secrets/github-user-<id>.json)"),
		api:       fs.String("api", "", "GitHub API base URL (default https://api.github.com)"),
		web:       fs.String("web", "", "GitHub web base URL (default https://github.com)"),
		maxRounds: fs.Int("max-rounds", 0, fmt.Sprintf("override global max_rounds for this account (%d..%d)", app.MinMaxRounds, app.MaxMaxRounds)),
		capLabel:  fs.String("cap-label", "", "override global cap_label for this account"),
	}
	fs.Var(&f.reviewBots, "review-bot", "override global review_bots for this account (repeatable)")
	if allowClear {
		f.clearMaxRounds = fs.Bool("clear-max-rounds", false, "inherit max_rounds from github-app.json")
		f.clearCapLabel = fs.Bool("clear-cap-label", false, "inherit cap_label from github-app.json")
		f.clearReviewBots = fs.Bool("clear-review-bots", false, "inherit review_bots from github-app.json")
	}
	return f
}

func (f *accountFlagSet) toSettings(fs *flag.FlagSet) accountSettings {
	var s accountSettings
	fs.Visit(func(fl *flag.Flag) {
		switch fl.Name {
		case "mode":
			s.AuthMode = f.mode
		case "client-id":
			s.ClientID = f.clientID
		case "owner":
			s.Owner = f.owner
		case "commit-author":
			s.CommitAuthor = f.author
		case "login":
			s.Login = f.login
		case "api":
			s.API = f.api
		case "web":
			s.Web = f.web
		case "max-rounds":
			s.MaxRounds = f.maxRounds
		case "clear-max-rounds":
			s.ClearMaxRounds = *f.clearMaxRounds
		case "cap-label":
			s.CapLabel = f.capLabel
		case "clear-cap-label":
			s.ClearCapLabel = *f.clearCapLabel
		case "review-bot":
			bots := slices.Clone([]string(f.reviewBots))
			s.ReviewBots = &bots
		case "clear-review-bots":
			s.ClearReviewBots = *f.clearReviewBots
		}
	})
	return s
}

func accountAddCmd(args []string) (int, error) {
	pos, rest := leading(args)
	fs, e := newFlags("account add")
	f := bindAccountFlags(fs, false)
	if err := fs.Parse(rest); err != nil {
		return 1, err
	}
	pos = append(pos, fs.Args()...)
	if len(pos) > 1 {
		return 1, errors.New(accountAddUsage)
	}
	s := f.toSettings(fs)
	s.Create = true
	if s.Owner == nil || strings.TrimSpace(*s.Owner) == "" {
		return 1, errors.New("--owner is required; " + accountAddUsage)
	}
	mode := app.AuthApp
	if s.AuthMode != nil {
		mode = *s.AuthMode
	}
	if mode != app.AuthApp && mode != app.AuthToken {
		return 1, errors.New("the auth mode must be app, through a GitHub App, or token, with a personal access token")
	}
	if mode == app.AuthApp && (s.ClientID == nil || strings.TrimSpace(*s.ClientID) == "") {
		return 1, errors.New("--client-id is required in app mode; pass --client-id ID or --mode token")
	}
	id := ""
	if len(pos) == 1 {
		id = pos[0]
		if !app.ValidAccountID(id) {
			return 1, errInvalidAccountID
		}
	} else {
		id = app.SuggestAccountID(*s.Owner, mode)
	}
	acctPath := app.AccountPath(e.appPath, id)
	if _, err := os.Lstat(acctPath); err == nil {
		return 1, fmt.Errorf("account %s already exists at %s; use agy-orchestrator account set %s to change it", id, acctPath, id)
	}
	if err := e.ensureDefaultsFile(); err != nil {
		return 1, err
	}
	said, err := e.setAccount(id, s)
	if err != nil {
		return 1, err
	}
	fmt.Println(said)
	return 0, nil
}

func accountSetCmd(args []string) (int, error) {
	pos, rest := leading(args)
	fs, e := newFlags("account set")
	f := bindAccountFlags(fs, true)
	if err := fs.Parse(rest); err != nil {
		return 1, err
	}
	pos = append(pos, fs.Args()...)
	if len(pos) != 1 {
		return 1, errors.New(accountSetUsage)
	}
	id := pos[0]
	if !app.ValidAccountID(id) {
		return 1, errInvalidAccountID
	}
	s := f.toSettings(fs)
	if s.empty() {
		return 1, errors.New("give at least one setting to change; " + accountSetUsage)
	}
	if s.ClearMaxRounds && s.MaxRounds != nil {
		return 1, errors.New("--max-rounds and --clear-max-rounds together say two things; give one")
	}
	if s.ClearCapLabel && s.CapLabel != nil {
		return 1, errors.New("--cap-label and --clear-cap-label together say two things; give one")
	}
	if s.ClearReviewBots && s.ReviewBots != nil {
		return 1, errors.New("--review-bot and --clear-review-bots together say two things; give one")
	}
	said, err := e.setAccount(id, s)
	if err != nil {
		return 1, err
	}
	fmt.Println(said)
	return 0, nil
}

func accountRemoveCmd(args []string) (int, error) {
	pos, rest := leading(args)
	fs, e := newFlags("account remove")
	force := fs.Bool("force", false, "unbind referencing repos (setting account to empty and off: true) and allow removal despite active records")
	deleteSecrets := fs.Bool("delete-secrets", false, "also delete the account's login file and adjacent token repo cache")
	if err := fs.Parse(rest); err != nil {
		return 1, err
	}
	pos = append(pos, fs.Args()...)
	if len(pos) != 1 {
		return 1, errors.New(accountRemoveUsage)
	}
	id := pos[0]
	if !app.ValidAccountID(id) {
		return 1, errInvalidAccountID
	}
	said, err := e.removeAccount(id, *force, *deleteSecrets)
	if err != nil {
		return 1, err
	}
	fmt.Println(said)
	return 0, nil
}

func (e *env) ensureDefaultsFile() error {
	_, err := os.Stat(e.appPath)
	if err == nil {
		return nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(e.appPath), layout.DirMode); err != nil {
		return err
	}
	return writeNew(e.appPath, map[string]any{"review_bots": []string{"coderabbitai[bot]"}})
}

func validateAccountSettings(s accountSettings) error {
	if s.AuthMode != nil && *s.AuthMode != app.AuthApp && *s.AuthMode != app.AuthToken {
		return errors.New("the auth mode must be app, through a GitHub App, or token, with a personal access token")
	}
	if s.ClientID != nil && *s.ClientID != "" {
		if err := checkClientID(*s.ClientID); err != nil {
			return err
		}
	}
	if s.Owner != nil && (!ghname.IsLogin(*s.Owner) || len(secretscan.Found(*s.Owner)) > 0) {
		return errors.New("the owner isn't a GitHub login: give the username your GitHub profile shows, without an @, such as octocat, or octocat_acme for an enterprise's managed user")
	}
	if s.CommitAuthor != nil && *s.CommitAuthor != "bot" && *s.CommitAuthor != "owner" {
		return errors.New("the commit author must be bot, the App's, or owner, yours")
	}
	if s.MaxRounds != nil && (*s.MaxRounds < app.MinMaxRounds || *s.MaxRounds > app.MaxMaxRounds) {
		return fmt.Errorf("max_rounds %d isn't between %d and %d", *s.MaxRounds, app.MinMaxRounds, app.MaxMaxRounds)
	}
	return nil
}

func applyAccountSettingsToObject(o *object, id string, s accountSettings) error {
	if err := o.Set("id", id); err != nil {
		return err
	}
	if s.AuthMode != nil {
		if *s.AuthMode == app.AuthApp {
			o.Delete("auth_mode")
		} else if err := o.Set("auth_mode", *s.AuthMode); err != nil {
			return err
		}
	}
	for _, kv := range []struct {
		key string
		v   *string
	}{
		{"client_id", s.ClientID},
		{"owner", s.Owner},
		{"commit_author", s.CommitAuthor},
		{"login", s.Login},
		{"api", s.API},
		{"web", s.Web},
	} {
		if kv.v == nil {
			continue
		}
		if *kv.v == "" {
			o.Delete(kv.key)
			continue
		}
		if err := o.Set(kv.key, *kv.v); err != nil {
			return err
		}
	}
	if s.ClearMaxRounds {
		o.Delete("max_rounds")
	} else if s.MaxRounds != nil {
		if err := o.Set("max_rounds", *s.MaxRounds); err != nil {
			return err
		}
	}
	if s.ClearCapLabel {
		o.Delete("cap_label")
	} else if s.CapLabel != nil {
		if err := o.Set("cap_label", *s.CapLabel); err != nil {
			return err
		}
	}
	if s.ClearReviewBots {
		o.Delete("review_bots")
	} else if s.ReviewBots != nil {
		if err := o.Set("review_bots", *s.ReviewBots); err != nil {
			return err
		}
	}
	return nil
}

func (e *env) setAccount(id string, s accountSettings) (string, error) {
	if !app.ValidAccountID(id) {
		return "", errInvalidAccountID
	}
	if err := validateAccountSettings(s); err != nil {
		return "", err
	}
	accountsDir := app.AccountsDir(e.appPath)
	if info, err := os.Lstat(accountsDir); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return "", fmt.Errorf("%s must be a directory, not a symlink", accountsDir)
		}
	} else if errors.Is(err, os.ErrNotExist) {
		if !s.Create {
			return "", fmt.Errorf("unknown GitHub account %s; run agy-orchestrator account add %s", id, id)
		}
		if err := os.MkdirAll(accountsDir, layout.DirMode); err != nil {
			return "", err
		}
	} else {
		return "", err
	}
	f, err := e.file("account", id)
	if err != nil {
		return "", err
	}
	defs, _ := app.LoadDefaults(e.appPath)
	var before app.Account
	var after app.Account
	var releaseLogin func()
	var restoreLogin func() error
	defer func() {
		if releaseLogin != nil {
			releaseLogin()
		}
	}()
	err = f.Update(func(o *object, exists bool) error {
		if exists && s.Create {
			return fmt.Errorf("account %s already exists; edit it instead", id)
		}
		if !exists && !s.Create {
			return fmt.Errorf("unknown GitHub account %s; run agy-orchestrator account add %s", id, id)
		}
		if exists {
			old, err := o.JSON()
			if err != nil {
				return err
			}
			before, _ = app.ParseAccount(old, id, f.Path)
		}
		if err := applyAccountSettingsToObject(o, id, s); err != nil {
			return err
		}
		b, err := o.JSON()
		if err != nil {
			return err
		}
		if found := secretscan.Found(string(b)); len(found) > 0 {
			return fmt.Errorf("it holds what looks like a credential (%s): keep it in a file of its own, which the config names", strings.Join(found, ", "))
		}
		parsed, err := app.ParseAccount(b, id, f.Path)
		if err != nil {
			return err
		}
		after = parsed
		resolvedCfg := after.Resolve(defs)
		if s.Before != nil {
			return s.Before(resolvedCfg)
		}
		if exists && (before.AuthMode != after.AuthMode || normalizedAPIOrigin(before.API) != normalizedAPIOrigin(after.API)) {
			rel, rest, lerr := e.clearAccountLoginOnModeSwitch(after)
			if lerr != nil {
				return lerr
			}
			releaseLogin, restoreLogin = rel, rest
		}
		return nil
	})
	if err != nil {
		if restoreLogin != nil {
			if rerr := restoreLogin(); rerr != nil {
				return "", fmt.Errorf("couldn't restore the previous login (%v): %w", rerr, err)
			}
		}
		return "", err
	}
	said := fmt.Sprintf("Saved GitHub account %s (%s).", id, f.Path)
	if !s.Create && before.Owner != "" && (!strings.EqualFold(before.Owner, after.Owner) || before.ClientID != after.ClientID || before.AuthMode != after.AuthMode || normalizedAPIOrigin(before.API) != normalizedAPIOrigin(after.API)) {
		said += fmt.Sprintf(" Log in again as %s with agy-orchestrator login --account %s.", after.Owner, id)
	}
	return said, nil
}

func (e *env) clearAccountLoginOnModeSwitch(acct app.Account) (func(), func() error, error) {
	ids, err := listAccountFiles(app.AccountsDir(e.appPath))
	if err != nil {
		return nil, nil, err
	}
	path := e.loginFile(acct.LoginPath(), len(ids))
	cachePath := app.RepoCachePathFor(path)
	loginStore := githubauth.Store{Path: path}
	lockCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	release, lockErr := (githubauth.Source{Store: loginStore}).Lock(lockCtx)
	cancel()
	if lockErr != nil {
		return nil, nil, fmt.Errorf("couldn't lock the login while a renewal is running: %w", lockErr)
	}
	prevLogin, prevLoginErr := snapshotLogin(path)
	if prevLoginErr != nil && !errors.Is(prevLoginErr, os.ErrNotExist) {
		release()
		return nil, nil, fmt.Errorf("couldn't read the previous login: %w", prevLoginErr)
	}
	prevCache, prevCacheErr := snapshotLogin(cachePath)
	if prevCacheErr != nil && !errors.Is(prevCacheErr, os.ErrNotExist) {
		release()
		return nil, nil, fmt.Errorf("couldn't read the cached repositories: %w", prevCacheErr)
	}
	if err := loginStore.Remove(); err != nil {
		release()
		return nil, nil, fmt.Errorf("couldn't clear the previous login: %w", err)
	}
	if err := (app.RepoCache{Path: cachePath}).Clear(); err != nil {
		_ = restoreLoginBytes(path, prevLogin, prevLoginErr)
		release()
		return nil, nil, fmt.Errorf("couldn't clear the cached repositories: %w", err)
	}
	restore := func() error {
		return errors.Join(
			restoreLoginBytes(path, prevLogin, prevLoginErr),
			restoreLoginBytes(cachePath, prevCache, prevCacheErr),
		)
	}
	return release, restore, nil
}

func (e *env) removeAccount(id string, force, deleteSecrets bool) (string, error) {
	acctPath := app.AccountPath(e.appPath, id)
	info, err := os.Lstat(acctPath)
	if errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("unknown GitHub account %s (%s does not exist)", id, acctPath)
	}
	if err != nil {
		return "", err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return "", fmt.Errorf("account config %s must be a regular file", acctPath)
	}
	loginPath, _ := app.LoginFileFor(acctPath)
	var boundRepos []string
	boundRepoSet := map[string]bool{}
	c, cerr := loadConfig(e.orchPath)
	if cerr != nil && !errors.Is(cerr, os.ErrNotExist) {
		return "", fmt.Errorf("check repos referencing %s: %w", id, cerr)
	}
	if cerr == nil {
		for _, g := range c.GitHub {
			if g.Account == id {
				boundRepos = append(boundRepos, g.Repo)
				boundRepoSet[g.Repo] = true
			}
		}
	}
	var activeRecs []string
	own, aerr := filepath.Abs(e.stateRoot)
	if aerr != nil {
		return "", fmt.Errorf("resolve state directory for %s: %w", id, aerr)
	}
	tableDir := filepath.Join(own, layout.TableDir)
	recs, lerr := (store.Dir{Root: tableDir}).List()
	if lerr != nil {
		return "", fmt.Errorf("check active records referencing %s: %w", id, lerr)
	}
	for _, rec := range recs {
		if rec.State.Final() {
			continue
		}
		if rec.Account == id || (rec.Account == "" && boundRepoSet[rec.Ticket.Repo]) {
			activeRecs = append(activeRecs, rec.ID)
		}
	}
	if !force && (len(boundRepos) > 0 || len(activeRecs) > 0) {
		var parts []string
		if len(boundRepos) > 0 {
			parts = append(parts, fmt.Sprintf("repos: %s", strings.Join(boundRepos, ", ")))
		}
		if len(activeRecs) > 0 {
			parts = append(parts, fmt.Sprintf("active records: %s", strings.Join(activeRecs, ", ")))
		}
		return "", fmt.Errorf("account %s is still referenced (%s); rebind or finish them first, or pass --force to unbind repos and remove", id, strings.Join(parts, "; "))
	}
	if force && len(boundRepos) > 0 {
		err := e.editGitHubRepos(func(list []githubRepo) ([]githubRepo, bool, error) {
			changed := false
			for i := range list {
				if list[i].Account == id {
					list[i].Account = ""
					list[i].Off = true
					changed = true
				}
			}
			return list, changed, nil
		})
		if err != nil {
			return "", fmt.Errorf("unbind repos for %s: %w", id, err)
		}
	}
	if err := os.Remove(acctPath); err != nil {
		return "", err
	}
	secretNote := " Kept its login and cache files (pass --delete-secrets to remove them)."
	if deleteSecrets && loginPath != "" {
		loginStore := githubauth.Store{Path: loginPath}
		lockCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		release, lockErr := (githubauth.Source{Store: loginStore}).Lock(lockCtx)
		cancel()
		if lockErr != nil {
			return "", fmt.Errorf("removed %s, but couldn't lock its login file to delete secrets: %w", acctPath, lockErr)
		}
		rerr := loginStore.Remove()
		cerr := (app.RepoCache{Path: app.RepoCachePathFor(loginPath)}).Clear()
		release()
		if err := errors.Join(rerr, cerr); err != nil {
			return "", fmt.Errorf("removed %s, but deleting secrets failed: %w", acctPath, err)
		}
		secretNote = " Deleted its login file and token repository cache."
	}
	if len(boundRepos) > 0 {
		return fmt.Sprintf("Removed GitHub account %s and unbound %d repo(s) (%s, set off).%s", id, len(boundRepos), strings.Join(boundRepos, ", "), secretNote), nil
	}
	return fmt.Sprintf("Removed GitHub account %s.%s", id, secretNote), nil
}

// listAccountFiles returns sorted valid account IDs from regular *.json files
// in accountsDir, rejecting symlinks on the directory or its entries.
func listAccountFiles(accountsDir string) ([]string, error) {
	info, err := os.Lstat(accountsDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read accounts dir %s: %w", accountsDir, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("accounts dir %s must not be a symlink", accountsDir)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("accounts path %s is not a directory", accountsDir)
	}
	entries, err := os.ReadDir(accountsDir)
	if err != nil {
		return nil, fmt.Errorf("read accounts dir %s: %w", accountsDir, err)
	}
	var ids []string
	for _, en := range entries {
		name := en.Name()
		fullPath := filepath.Join(accountsDir, name)
		fi, lerr := os.Lstat(fullPath)
		if lerr != nil {
			return nil, fmt.Errorf("stat %s: %w", fullPath, lerr)
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("account entry %s must not be a symlink", fullPath)
		}
		if strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".json") {
			continue
		}
		if !fi.Mode().IsRegular() {
			return nil, fmt.Errorf("account config %s is not a regular file", fullPath)
		}
		id := strings.TrimSuffix(name, ".json")
		if app.ValidAccountID(id) {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids, nil
}
