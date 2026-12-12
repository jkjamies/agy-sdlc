package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/page"
	"github.com/jkjamies/agy-sdlc/internal/platform/app"
	"github.com/jkjamies/agy-sdlc/internal/platform/githubauth"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
)

// accountLogin tracks one GitHub account's in-progress or finished device-flow
// login initiated from the setup page.
type accountLogin struct {
	state  page.LoginState
	cancel context.CancelFunc
	seq    int
}

func (s *setup) resolveAccountID(accountID string) (string, error) {
	id := strings.TrimSpace(accountID)
	if id != "" {
		if !app.ValidAccountID(id) {
			return "", errInvalidAccountID
		}
		return id, nil
	}
	reg, err := s.e.registry()
	if err != nil {
		return "", err
	}
	return reg.DefaultAccountID()
}

// StartLogin starts a GitHub device-flow login for accountID, in place of one
// already started for that account.
func (s *setup) StartLogin(ctx context.Context, accountID string) error {
	if s.stopping() {
		return errStopping
	}
	id, err := s.resolveAccountID(accountID)
	if err != nil {
		return err
	}
	reg, err := s.e.registry()
	if err != nil {
		return err
	}
	ac, err := reg.ResolveAccount(id)
	if err != nil {
		return err
	}
	if ac.IsTokenAuth() {
		return fmt.Errorf("account %s uses personal access token mode; save a PAT instead", id)
	}
	acctPath := app.AccountPath(s.e.appPath, id)
	a, configured, err := app.LoginAppFor(acctPath)
	if err != nil {
		return err
	}
	loginFile := s.e.loginFile(configured, len(reg.Order))
	ask, cancel := context.WithTimeout(ctx, loginWait)
	code, err := a.Start(ask)
	cancel()
	if err != nil {
		return fmt.Errorf("GitHub didn't start a login: %w", err)
	}
	flow, stopFlow := context.WithCancel(context.WithoutCancel(ctx))
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		stopFlow()
		return errStopping
	}
	if s.logins == nil {
		s.logins = map[string]*accountLogin{}
	}
	entry := s.logins[id]
	if entry == nil {
		entry = &accountLogin{}
		s.logins[id] = entry
	}
	if entry.cancel != nil {
		entry.cancel()
	}
	entry.seq++
	n := entry.seq
	entry.cancel = stopFlow
	entry.state = page.LoginState{
		AccountID: id,
		Owner:     ac.Owner,
		Status:    "waiting",
		Code:      code.UserCode,
		URL:       code.VerificationURI,
		Expires:   code.Expires,
	}
	s.lastLogin = id
	s.mu.Unlock()
	go func() {
		defer stopFlow()
		t, err := a.Wait(flow, code)
		if err == nil && !strings.EqualFold(t.Login, ac.Owner) {
			err = fmt.Errorf("that was %s's login, and account %s acts only as its owner, %s, so it wasn't saved; the login there is as it was", t.Login, id, ac.Owner)
		}
		s.saving.Lock()
		s.mu.Lock()
		stale := entry.seq != n
		s.mu.Unlock()
		if err == nil && !stale {
			err = s.e.saveDeviceLogin(flow, acctPath, a, loginFile, t)
		}
		s.saving.Unlock()
		s.mu.Lock()
		if entry.seq != n {
			s.mu.Unlock()
			return
		}
		if err != nil {
			entry.state = page.LoginState{AccountID: id, Owner: ac.Owner, Status: "failed", Problem: "The login didn't finish: " + err.Error()}
			s.mu.Unlock()
			return
		}
		entry.state = page.LoginState{AccountID: id, Owner: ac.Owner, Status: "done", Login: t.Login}
		s.mu.Unlock()
		syncCtx, cancel := context.WithTimeout(flow, syncWait)
		defer cancel()
		if _, serr := s.e.syncReposFor(syncCtx, id); serr != nil && flow.Err() == nil && !errors.Is(serr, githubauth.ErrLoginNeeded) {
			logLine(os.Stderr, "repo sync: %v", serr)
		} else if serr == nil && flow.Err() == nil {
			s.pushSetupUpdate()
		}
	}()
	return nil
}

// dropLogin stops a device login in progress for accountID so it saves nothing.
func (s *setup) dropLogin(accountID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	entry := s.logins[accountID]
	if entry == nil || entry.state.Status != "waiting" {
		return
	}
	if entry.cancel != nil {
		entry.cancel()
		entry.cancel = nil
	}
	entry.seq++
	entry.state = page.LoginState{AccountID: accountID, Owner: entry.state.Owner}
}

// Login returns the state of the device-flow login started last for accountID.
func (s *setup) Login(accountID string) page.LoginState {
	id := strings.TrimSpace(accountID)
	s.mu.Lock()
	if id == "" {
		id = s.lastLogin
	}
	entry := s.logins[id]
	var st page.LoginState
	if entry != nil {
		st = entry.state
	}
	s.mu.Unlock()
	if st.Status != "" {
		return st
	}
	if id == "" {
		if resolvedID, err := s.resolveAccountID(""); err == nil {
			id = resolvedID
		}
	}
	owner := ""
	if id != "" {
		if reg, err := s.e.registry(); err == nil {
			if ac, rerr := reg.ResolveAccount(id); rerr == nil {
				owner = ac.Owner
			}
		}
	}
	return page.LoginState{AccountID: id, Owner: owner, Status: "none"}
}

func parseReviewBots(raw string) []string {
	var out []string
	for _, part := range strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == '\n' || r == '\r' }) {
		if bot := strings.TrimSpace(part); bot != "" {
			out = append(out, bot)
		}
	}
	return out
}

func parseAccountForm(f page.AccountForm, create bool) (string, accountSettings, error) {
	mode := strings.TrimSpace(f.AuthMode)
	if mode == "" && create {
		mode = app.AuthApp
	}
	if mode != app.AuthApp && mode != app.AuthToken {
		return "", accountSettings{}, errors.New("the auth mode must be app, through a GitHub App, or token, with a personal access token")
	}
	owner := strings.TrimSpace(f.Owner)
	if owner == "" {
		return "", accountSettings{}, errors.New("owner is required")
	}
	clientID := strings.TrimSpace(f.ClientID)
	if mode == app.AuthApp && create && clientID == "" {
		return "", accountSettings{}, errors.New("client ID is required for GitHub App mode")
	}
	id := strings.TrimSpace(f.ID)
	if create {
		if id == "" {
			id = app.SuggestAccountID(owner, mode)
		}
	}
	if !app.ValidAccountID(id) {
		return "", accountSettings{}, errInvalidAccountID
	}
	settings := accountSettings{
		AuthMode: &mode,
		Owner:    &owner,
		Create:   create,
	}
	if clientID != "" || !create {
		settings.ClientID = &clientID
	}
	if author := strings.TrimSpace(f.CommitAuthor); author != "" {
		settings.CommitAuthor = &author
	}
	if api := strings.TrimSpace(f.API); api != "" || !create {
		settings.API = &api
	}
	if web := strings.TrimSpace(f.Web); web != "" || !create {
		settings.Web = &web
	}
	if rounds := strings.TrimSpace(f.MaxRounds); rounds == "" {
		if !create {
			settings.ClearMaxRounds = true
		}
	} else {
		n, err := strconv.Atoi(rounds)
		if err != nil || n < app.MinMaxRounds || n > app.MaxMaxRounds {
			return "", accountSettings{}, fmt.Errorf("autonomous PR fix rounds must be between %d and %d", app.MinMaxRounds, app.MaxMaxRounds)
		}
		settings.MaxRounds = &n
	}
	if capLabel := strings.TrimSpace(f.CapLabel); capLabel == "" {
		if !create {
			settings.ClearCapLabel = true
		}
	} else {
		settings.CapLabel = &capLabel
	}
	switch botsMode := strings.TrimSpace(f.ReviewBotsMode); botsMode {
	case "":
		if bots := parseReviewBots(f.ReviewBots); len(bots) == 0 {
			if !create {
				settings.ClearReviewBots = true
			}
		} else {
			settings.ReviewBots = &bots
		}
	case "inherit":
		if !create {
			settings.ClearReviewBots = true
		}
	case "none":
		empty := []string{}
		settings.ReviewBots = &empty
	case "custom":
		bots := parseReviewBots(f.ReviewBots)
		if len(bots) == 0 {
			return "", accountSettings{}, errors.New("enter at least one review bot login, or choose Inherit or No bots")
		}
		settings.ReviewBots = &bots
	default:
		return "", accountSettings{}, errors.New("review bots override must be inherit, none, or custom")
	}
	return id, settings, nil
}

func (e *env) createDefaultsIfMissing() (target string, info os.FileInfo, data []byte, created bool, err error) {
	edits.Lock()
	defer edits.Unlock()
	target = e.appPath
	if resolvedTarget, rerr := filepath.EvalSymlinks(target); rerr == nil {
		target = resolvedTarget
	}
	if _, err := os.Lstat(target); err == nil {
		return target, nil, nil, false, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", nil, nil, false, fmt.Errorf("couldn't read the GitHub defaults: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(e.appPath), layout.DirMode); err != nil {
		return "", nil, nil, false, err
	}
	if err := writeNew(e.appPath, map[string]any{"review_bots": []string{"coderabbitai[bot]"}}); err != nil {
		return "", nil, nil, false, err
	}
	info, err = os.Lstat(target)
	if err != nil {
		return "", nil, nil, false, err
	}
	data, err = os.ReadFile(target)
	if err != nil {
		return "", nil, nil, false, err
	}
	return target, info, data, true, nil
}

// AccountAdd creates a new GitHub account under accounts/<id>.json and, when a
// fine-grained PAT is supplied in token mode, verifies and saves it.
func (s *setup) AccountAdd(ctx context.Context, f page.AccountForm) (string, error) {
	id, settings, err := parseAccountForm(f, true)
	if err != nil {
		return "", err
	}
	if err := validateAccountSettings(settings); err != nil {
		return "", err
	}
	token := strings.TrimSpace(f.Token)
	if token != "" && (settings.AuthMode == nil || *settings.AuthMode != app.AuthToken) {
		return "", errors.New("a personal access token can only be saved with Fine-grained PAT mode")
	}
	s.saving.Lock()
	locked := true
	defer func() {
		if locked {
			s.saving.Unlock()
		}
	}()
	acctPath := app.AccountPath(s.e.appPath, id)
	if _, err := os.Lstat(acctPath); err == nil {
		return "", fmt.Errorf("account %s already exists; edit it instead", id)
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	appTarget, createdAppInfo, createdAppBytes, appCreated, err := s.e.createDefaultsIfMissing()
	if err != nil {
		return "", err
	}
	restoreApp := func() error {
		if !appCreated {
			return nil
		}
		edits.Lock()
		defer edits.Unlock()
		curInfo, serr := os.Lstat(appTarget)
		if errors.Is(serr, os.ErrNotExist) {
			return nil
		}
		if serr != nil {
			return serr
		}
		if !os.SameFile(createdAppInfo, curInfo) {
			return nil
		}
		curBytes, rerr := os.ReadFile(appTarget)
		if errors.Is(rerr, os.ErrNotExist) {
			return nil
		}
		if rerr != nil {
			return rerr
		}
		if !bytes.Equal(curBytes, createdAppBytes) {
			return nil
		}
		if err := os.Remove(appTarget); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	var releaseLogin func()
	var restoreLogin func() error
	if token != "" {
		existingIDs, _ := listAccountFiles(app.AccountsDir(s.e.appPath))
		totalAccounts := len(existingIDs) + 1
		settings.Before = func(ac app.Config) error {
			var serr error
			releaseLogin, restoreLogin, serr = s.stageTokenLoginFor(ctx, ac, totalAccounts, token)
			return serr
		}
	}
	defer func() {
		if releaseLogin != nil {
			releaseLogin()
		}
	}()
	said, err := s.e.setAccount(id, settings)
	if err != nil {
		var rollErrs []error
		if restoreLogin != nil {
			if rerr := restoreLogin(); rerr != nil {
				rollErrs = append(rollErrs, fmt.Errorf("the new token stayed saved though the account wasn't created, and the previous login couldn't be put back (%v)", rerr))
			}
		}
		if rerr := restoreApp(); rerr != nil {
			rollErrs = append(rollErrs, fmt.Errorf("couldn't restore the previous GitHub defaults (%v)", rerr))
		}
		if len(rollErrs) > 0 {
			return "", fmt.Errorf("%w: %w", errors.Join(rollErrs...), err)
		}
		return "", err
	}
	if releaseLogin != nil {
		releaseLogin()
		releaseLogin = nil
	}
	locked = false
	s.saving.Unlock()
	if token != "" {
		return s.syncReposAfterTokenSave(ctx, id), nil
	}
	return said, nil
}

// AccountEdit updates an existing GitHub account's settings.
func (s *setup) AccountEdit(_ context.Context, f page.AccountForm) (string, error) {
	id, settings, err := parseAccountForm(f, false)
	if err != nil {
		return "", err
	}
	if err := validateAccountSettings(settings); err != nil {
		return "", err
	}
	s.saving.Lock()
	defer s.saving.Unlock()
	said, err := s.e.setAccount(id, settings)
	if err != nil {
		return "", err
	}
	s.dropLogin(id)
	return said, nil
}

// AccountToken verifies and saves a fine-grained PAT for an existing token-mode
// GitHub account, then syncs its repositories.
func (s *setup) AccountToken(ctx context.Context, accountID, token string) (string, error) {
	s.saving.Lock()
	locked := true
	defer func() {
		if locked {
			s.saving.Unlock()
		}
	}()
	id, err := s.resolveAccountID(accountID)
	if err != nil {
		return "", err
	}
	raw := strings.TrimSpace(token)
	if raw == "" {
		return "", errors.New("give a fine-grained personal access token")
	}
	reg, err := s.e.registry()
	if err != nil {
		return "", err
	}
	ac, err := reg.ResolveAccount(id)
	if err != nil {
		return "", err
	}
	if !ac.IsTokenAuth() {
		return "", fmt.Errorf("account %s is in app mode; switch it to token mode before saving a personal access token", id)
	}
	acctPath := app.AccountPath(s.e.appPath, id)
	a := ac.GitHubApp()
	loginPath := s.e.applySingleLoginOverride(ac, len(reg.Order)).LoginPath()
	s.dropLogin(id)
	ask, cancel := context.WithTimeout(ctx, loginWait)
	_, err = s.e.saveToken(ask, acctPath, a, ac.Owner, loginPath, raw)
	cancel()
	locked = false
	s.saving.Unlock()
	if err != nil {
		return "", err
	}
	return s.syncReposAfterTokenSave(ctx, id), nil
}

// AccountLogout forgets a GitHub account's saved login and token repo cache.
func (s *setup) AccountLogout(accountID string) (string, error) {
	s.saving.Lock()
	defer s.saving.Unlock()
	id, err := s.resolveAccountID(accountID)
	if err != nil {
		return "", err
	}
	s.dropLogin(id)
	acctPath := app.AccountPath(s.e.appPath, id)
	configured, err := app.LoginFileFor(acctPath)
	if err != nil {
		return "", fmt.Errorf("can't find the login to forget: %w", err)
	}
	ids, err := listAccountFiles(app.AccountsDir(s.e.appPath))
	if err != nil {
		return "", err
	}
	path := s.e.loginFile(configured, len(ids))
	return s.e.forgetLogin(path, acctPath)
}

// AccountRefresh clears one account's cached repository list and syncs its
// repositories, matching agy-orchestrator repo sync --account ID --refresh.
func (s *setup) AccountRefresh(ctx context.Context, accountID string) (string, error) {
	id, err := s.resolveAccountID(accountID)
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(s.e.orchPath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("no orchestrator config at %s; run agy-orchestrator init first", s.e.orchPath)
		}
		return "", err
	}
	reg, err := s.e.registry()
	if err != nil {
		return "", err
	}
	ac, err := reg.ResolveAccount(id)
	if err != nil {
		return "", err
	}
	ac = s.e.applySingleLoginOverride(ac, len(reg.Order))
	if err := app.NewSession(ac).RefreshRepos(); err != nil {
		return "", err
	}
	syncCtx, cancel := context.WithTimeout(ctx, doctorPageWait)
	defer cancel()
	rep, err := s.e.syncReposFor(syncCtx, id)
	if err != nil {
		return "", err
	}
	if rep.Skipped {
		return "", fmt.Errorf("repository sync skipped because orchestrator config %s is missing or unreadable", s.e.orchPath)
	}
	if rep.Deferred > 0 {
		return fmt.Sprintf("Refreshed account %s. Deferred %d newly discovered repository binding(s) because multiple accounts are configured; click Sync all repos to bind them.", id, rep.Deferred), nil
	}
	return fmt.Sprintf("Refreshed repositories for account %s.", id), nil
}

// AccountsSyncAll refreshes and syncs repositories across all configured GitHub
// accounts, flagging any newly discovered cross-account collisions.
func (s *setup) AccountsSyncAll(ctx context.Context) (string, error) {
	if _, err := os.Stat(s.e.orchPath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("no orchestrator config at %s; run agy-orchestrator init first", s.e.orchPath)
		}
		return "", err
	}
	reg, err := s.e.registry()
	if err != nil {
		return "", err
	}
	if len(reg.Order) == 0 {
		return "", fmt.Errorf("%w: add a GitHub account first", app.ErrNoAccounts)
	}
	for _, ac := range reg.AllConfigs() {
		ac = s.e.applySingleLoginOverride(ac, len(reg.Order))
		if err := app.NewSession(ac).RefreshRepos(); err != nil {
			return "", err
		}
	}
	syncCtx, cancel := context.WithTimeout(ctx, doctorPageWait)
	defer cancel()
	rep, err := s.e.syncReposFor(syncCtx, "")
	if err != nil {
		return "", err
	}
	if rep.Skipped {
		return "", fmt.Errorf("repository sync skipped because orchestrator config %s is missing or unreadable", s.e.orchPath)
	}
	if len(rep.Ambiguous) > 0 {
		return fmt.Sprintf("Synced all GitHub accounts. %d repository collision(s) need an account picked below.", len(rep.Ambiguous)), nil
	}
	return "Synced repositories across all GitHub accounts.", nil
}

// AccountRemove removes a GitHub account, defaulting to safe non-force removal
// keeping saved secrets unless opt-in flags are checked.
func (s *setup) AccountRemove(accountID string, force, deleteSecrets bool) (string, error) {
	id := strings.TrimSpace(accountID)
	if !app.ValidAccountID(id) {
		return "", errInvalidAccountID
	}
	s.saving.Lock()
	defer s.saving.Unlock()
	s.dropLogin(id)
	return s.e.removeAccount(id, force, deleteSecrets)
}

// Defaults updates the shared PR defaults in github-app.json.
func (s *setup) Defaults(f page.DefaultsForm) (string, error) {
	var ds defaultsSettings
	if rounds := strings.TrimSpace(f.MaxRounds); rounds == "" {
		ds.ClearMaxRounds = true
	} else {
		n, err := strconv.Atoi(rounds)
		if err != nil || n < app.MinMaxRounds || n > app.MaxMaxRounds {
			return "", fmt.Errorf("autonomous PR fix rounds must be between %d and %d", app.MinMaxRounds, app.MaxMaxRounds)
		}
		ds.MaxRounds = &n
	}
	if capLabel := strings.TrimSpace(f.CapLabel); capLabel == "" {
		ds.ClearCapLabel = true
	} else {
		ds.CapLabel = &capLabel
	}
	if bots := parseReviewBots(f.ReviewBots); len(bots) == 0 {
		ds.ClearReviewBots = true
	} else {
		ds.ReviewBots = &bots
	}
	s.saving.Lock()
	defer s.saving.Unlock()
	return s.e.setDefaults(ds)
}

func (s *setup) stageTokenLoginFor(ctx context.Context, ac app.Config, accountCount int, token string) (func(), func() error, error) {
	ask, cancel := context.WithTimeout(ctx, loginWait)
	defer cancel()
	t, err := verifyOwnerToken(ask, ac.GitHubApp(), ac.Owner, token)
	if err != nil {
		return nil, nil, err
	}
	ac = s.e.applySingleLoginOverride(ac, accountCount)
	path := ac.LoginPath()
	cachePath := app.RepoCachePathFor(path)
	src := githubauth.Source{App: ac.GitHubApp(), Store: githubauth.Store{Path: path}}
	release, err := src.Lock(ask)
	if err != nil {
		return nil, nil, fmt.Errorf("verified the token, but couldn't save the login: %w", err)
	}
	prev, readErr := snapshotLogin(path)
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		release()
		return nil, nil, fmt.Errorf("couldn't read the previous login: %w", readErr)
	}
	prevCache, cacheReadErr := snapshotLogin(cachePath)
	if cacheReadErr != nil && !errors.Is(cacheReadErr, os.ErrNotExist) {
		release()
		return nil, nil, fmt.Errorf("couldn't read the cached repositories: %w", cacheReadErr)
	}
	restore := func() error {
		return errors.Join(
			restoreLoginBytes(path, prev, readErr),
			restoreLoginBytes(cachePath, prevCache, cacheReadErr),
		)
	}
	if err := saveTokenLocked(src.Store, path, t); err != nil {
		if rerr := restore(); rerr != nil {
			release()
			return nil, nil, fmt.Errorf("couldn't restore the previous login (%v): %w", rerr, err)
		}
		release()
		return nil, nil, err
	}
	return release, restore, nil
}

func (s *setup) syncReposAfterTokenSave(ctx context.Context, accountID string) string {
	syncCtx, cancel := context.WithTimeout(ctx, doctorPageWait)
	defer cancel()
	rep, serr := s.e.syncReposFor(syncCtx, accountID)
	if serr != nil && !errors.Is(serr, githubauth.ErrLoginNeeded) {
		if ctx.Err() == nil {
			logLine(os.Stderr, "repo sync: %v", serr)
		}
		return fmt.Sprintf("Verified the personal access token for %s, though repository discovery didn't finish (%v); click Refresh repos or run agy-orchestrator repo sync to finish.", accountID, serr)
	}
	if rep.Deferred > 0 {
		return fmt.Sprintf("Verified the personal access token for %s. Deferred %d newly discovered repository binding(s); click Sync all repos to bind them.", accountID, rep.Deferred)
	}
	return fmt.Sprintf("Verified and saved the personal access token for %s.", accountID)
}
