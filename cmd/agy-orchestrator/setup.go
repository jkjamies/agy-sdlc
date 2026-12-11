package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/notify"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/page"
	"github.com/jkjamies/agy-sdlc/internal/platform/app"
	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/jkjamies/agy-sdlc/internal/platform/githubauth"
	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
)

// setup is serve's side of the setup page: it reads and writes the
// configs, the login and the token files in ~/.agy-sdlc, and keeps nothing
// of its own but a GitHub login in progress.
type setup struct {
	e              *env
	work, settings string // where doctor looks, as serve has them
	// notifier is the config's, nil when notifications are off.
	notifier func(ctx context.Context, n notify.Notice) error
	// restart stops serve for launchd to start again; nil when nothing
	// would.
	restart func()
	// stop ends serve cleanly, which launchd doesn't start again. Under
	// launchd, job is the file it starts it from at login.
	stop        func()
	job         string
	runSchedule func(ctx context.Context, id string) (string, error)

	// saving is held across each write of the login file from the page,
	// and before mu, so a rollback or a stale device login can't overwrite
	// a newer save.
	saving sync.Mutex
	mu     sync.Mutex
	login  page.LoginState
	cancel context.CancelFunc // the login in progress
	logins int                // how many were started, so a replaced one can't report
	closed bool               // serve has stopped, so no login starts
}

// setupWait bounds the slowest setup action, every doctor check, with room
// to answer.
const setupWait = doctorPageWait + 30*time.Second

// singleAccount returns the sole configured GitHub account for single-account
// Setup page compatibility, failing closed when zero or multiple accounts exist.
func (s *setup) singleAccount() (string, app.Config, error) {
	reg, err := s.e.registry()
	if err != nil {
		return "", app.Config{}, err
	}
	id, err := reg.DefaultAccountID()
	if err != nil {
		if errors.Is(err, app.ErrAccountRequired) {
			return "", app.Config{}, fmt.Errorf("%w: %d GitHub accounts are configured; use agy-orchestrator account to manage them", app.ErrAccountRequired, len(reg.Order))
		}
		return "", app.Config{}, err
	}
	ac, err := reg.ResolveAccount(id)
	if err != nil {
		return "", app.Config{}, err
	}
	return id, s.e.applySingleLoginOverride(ac, len(reg.Order)), nil
}

// App changes the sole GitHub account config (and global max_rounds default on
// FormApp), and in token mode verifies and saves a personal access token when
// given. When 2+ accounts exist, it fails closed in favor of the CLI until
// multi-account Setup UI lands.
func (s *setup) App(ctx context.Context, f page.AppForm) (string, error) {
	ids, err := listAccountFiles(app.AccountsDir(s.e.appPath))
	if err != nil {
		return "", err
	}
	if len(ids) > 1 {
		return "", fmt.Errorf("%w: %d GitHub accounts are configured; use agy-orchestrator account to manage them", app.ErrAccountRequired, len(ids))
	}
	var acctMaxRounds int
	if len(ids) == 1 {
		if cur, aerr := app.LoadAccount(app.AccountPath(s.e.appPath, ids[0])); aerr == nil {
			acctMaxRounds = cur.MaxRounds
		}
	}
	defs, _ := app.LoadDefaults(s.e.appPath)
	settings, defSettings, mode, err := parseAppForm(f, acctMaxRounds, defs.MaxRounds)
	if err != nil {
		return "", err
	}
	var id string
	if len(ids) == 1 {
		id = ids[0]
	} else {
		if settings.Owner == nil || strings.TrimSpace(*settings.Owner) == "" {
			if mode == app.AuthToken {
				return "", errors.New("set --owner to create a token account, or run agy-orchestrator account add --mode token --owner LOGIN")
			}
			return "", errors.New("set --client-id and --owner to create an account, or run agy-orchestrator account add")
		}
		effectiveMode := mode
		if effectiveMode == "" {
			effectiveMode = app.AuthApp
		}
		id = app.SuggestAccountID(*settings.Owner, effectiveMode)
		settings.Create = true
	}
	if err := validateAccountSettings(settings); err != nil {
		return "", err
	}
	token := strings.TrimSpace(f.Token)
	if f.Form == page.FormToken && token == "" && !s.hasToken() {
		return "", errors.New("give a personal access token: none is saved yet")
	}
	s.saving.Lock()
	locked := true
	defer func() {
		if locked {
			s.saving.Unlock()
		}
	}()
	if f.Form == page.FormMode || mode == app.AuthToken || token != "" {
		s.dropLogin()
	}
	appTarget := s.e.appPath
	if resolved, rerr := filepath.EvalSymlinks(appTarget); rerr == nil {
		appTarget = resolved
	}
	var prevApp []byte
	var prevAppErr error
	appChanged := false
	if settings.Create || !defSettings.empty() {
		prevApp, prevAppErr = snapshotLogin(appTarget)
		if prevAppErr != nil && !errors.Is(prevAppErr, os.ErrNotExist) {
			return "", fmt.Errorf("couldn't read the GitHub defaults: %w", prevAppErr)
		}
	}
	restoreApp := func() error {
		if !appChanged {
			return nil
		}
		edits.Lock()
		defer edits.Unlock()
		return restoreLoginBytes(appTarget, prevApp, prevAppErr)
	}
	if settings.Create {
		if err := s.e.ensureDefaultsFile(); err != nil {
			return "", err
		}
		if errors.Is(prevAppErr, os.ErrNotExist) {
			appChanged = true
		}
	}
	if !defSettings.empty() {
		if _, derr := s.e.setDefaults(defSettings); derr != nil {
			_ = restoreApp()
			return "", derr
		}
		appChanged = true
	}
	var releaseLogin func()
	var restoreLogin func() error
	if token != "" {
		settings.Before = func(ac app.Config) error {
			var serr error
			releaseLogin, restoreLogin, serr = s.stageTokenLogin(ctx, ac, token)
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
				rollErrs = append(rollErrs, fmt.Errorf("the new token stayed saved though the settings didn't, and the previous login couldn't be put back (%v), so save the token again or run agy-orchestrator login --token", rerr))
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

func parseAppForm(f page.AppForm, acctMaxRounds, globalMaxRounds int) (accountSettings, defaultsSettings, string, error) {
	mode, id, owner, author := strings.TrimSpace(f.AuthMode), strings.TrimSpace(f.ClientID), strings.TrimSpace(f.Owner), strings.TrimSpace(f.CommitAuthor)
	var settings accountSettings
	var defSettings defaultsSettings
	switch f.Form {
	case page.FormMode:
		settings = accountSettings{AuthMode: &mode}
		if mode == app.AuthApp && id != "" {
			settings.ClientID = &id
		}
	case page.FormToken:
		settings = accountSettings{AuthMode: &mode, Owner: &owner}
	case page.FormApp:
		settings = accountSettings{ClientID: &id, Owner: &owner, CommitAuthor: &author}
		if mode != "" {
			settings.AuthMode = &mode
		}
		if rounds := strings.TrimSpace(f.MaxRounds); rounds == "" {
			if acctMaxRounds != 0 {
				settings.ClearMaxRounds = true
			} else if globalMaxRounds != 0 {
				defSettings.ClearMaxRounds = true
			}
		} else {
			n, err := strconv.Atoi(rounds)
			if err != nil || n < app.MinMaxRounds || n > app.MaxMaxRounds {
				return accountSettings{}, defaultsSettings{}, "", fmt.Errorf("autonomous PR fix rounds must be between %d and %d", app.MinMaxRounds, app.MaxMaxRounds)
			}
			if acctMaxRounds != 0 {
				settings.MaxRounds = &n
			} else {
				effectiveGlobal := globalMaxRounds
				if effectiveGlobal == 0 {
					effectiveGlobal = app.DefaultMaxRounds
				}
				if n != effectiveGlobal {
					defSettings.MaxRounds = &n
				}
			}
		}
	default:
		return accountSettings{}, defaultsSettings{}, "", fmt.Errorf("unknown GitHub form %q", f.Form)
	}
	return settings, defSettings, mode, nil
}

func (s *setup) stageTokenLogin(ctx context.Context, ac app.Config, token string) (func(), func() error, error) {
	ask, cancel := context.WithTimeout(ctx, loginWait)
	defer cancel()
	t, err := verifyOwnerToken(ask, ac.GitHubApp(), ac.Owner, token)
	if err != nil {
		return nil, nil, err
	}
	ac = s.e.applySingleLoginOverride(ac, 1)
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
	if _, serr := s.e.syncReposFor(syncCtx, accountID); serr != nil && !errors.Is(serr, githubauth.ErrLoginNeeded) {
		if ctx.Err() == nil {
			logLine(os.Stderr, "repo sync: %v", serr)
		}
		return fmt.Sprintf("Verified the personal access token and saved the GitHub settings, though repository discovery didn't finish (%v); run agy-orchestrator repo sync to finish.", serr)
	}
	return "Verified the personal access token and saved the GitHub settings."
}

// File is a config file to edit on the page, as edit opens it.
func (s *setup) File(kind, name string) (page.FileView, error) {
	f, err := s.e.file(kind, name)
	if err != nil {
		return page.FileView{}, err
	}
	b, err := f.Read()
	if errors.Is(err, os.ErrNotExist) && kind == "orchestrator" {
		b, err = []byte("{}\n"), nil
	}
	if err != nil {
		return page.FileView{}, err
	}
	// What looks like a credential isn't shown: a secret goes in a file of
	// its own, which the config names.
	if found := secretscan.Found(string(b)); len(found) > 0 {
		return page.FileView{}, fmt.Errorf("%s holds what looks like a credential (%s), so it isn't shown here: move it to a file of its own, with agy-orchestrator edit", f.Path, strings.Join(found, ", "))
	}
	return page.FileView{Kind: kind, Name: name, Title: f.Title(), Path: f.Path, Content: string(b)}, nil
}

// SaveFile saves an edit of a config file, as edit does.
func (s *setup) SaveFile(kind, name, content string) (string, error) {
	f, err := s.e.file(kind, name)
	if err != nil {
		return "", err
	}
	if err := f.Replace([]byte(content)); err != nil {
		return "", err
	}
	return "Saved " + f.Title() + ", " + f.Path + ".", nil
}

// AgyRules adds the rules agy needs to its settings, as agy-rules --write
// does.
func (s *setup) AgyRules() (string, error) {
	w, err := resolved(s.work)
	if err != nil {
		return "", fmt.Errorf("the work root: %w", err)
	}
	rules, _ := agyRules(s.e, w)
	return addAgyRules(s.settings, rules)
}

// page is what the setup page calls.
func (s *setup) page() *page.Setup {
	p := &page.Setup{State: s.State, StartLogin: s.StartLogin, Login: s.Login, Jira: s.Jira, JiraPreview: s.JiraPreview, JiraOn: s.JiraOn,
		Teams: s.Teams, TeamsOn: s.TeamsOn, Tickets: s.Tickets, CodeRabbit: s.CodeRabbit, CodeRabbitDeep: s.CodeRabbitDeep, CodeRabbitVerify: s.CodeRabbitVerify, Star: s.Star, Repo: s.Repo, Infer: s.Infer,
		AgentModel: s.AgentModel, Hydrator: s.Hydrator, HydratorMCP: s.HydratorMCP, HydratorMCPSync: s.HydratorMCPSync, AgyModels: s.AgyModels,
		ScheduleSet: s.ScheduleSet, ScheduleOn: s.ScheduleOn, ScheduleRemove: s.ScheduleRemove, ScheduleRun: s.ScheduleRun,
		App: s.App, File: s.File, SaveFile: s.SaveFile, AgyRules: s.AgyRules,
		Notify: s.Notify, NotifyOn: s.NotifyOn, Doctor: s.Doctor, Stop: s.Stop, Wait: setupWait}
	if s.restart != nil {
		p.Restart = s.Restart
	}
	return p
}

// loginWait bounds asking GitHub for a login code.
const loginWait = 30 * time.Second

// stopping reports whether serve has stopped, and Close been called.
func (s *setup) stopping() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

// Close ends a login in progress, and refuses any later one, as serve does
// when it stops: the device flow has no one left to save its answer for.
func (s *setup) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	if s.cancel != nil {
		s.cancel()
	}
}

// StartLogin starts a GitHub login through the device flow, as login does,
// in place of one already started. Once the owner enters the code on
// GitHub, the login is saved where login saves it, under the renewal lock,
// if it is the owner's: anyone else's would stop the orchestrator, which
// acts only as the owner, and is refused with the owner's kept.
func (s *setup) StartLogin(ctx context.Context) error {
	// Nor is GitHub asked for a code once serve has stopped; the check
	// under the lock, below, holds against a Close in between.
	if s.stopping() {
		return errStopping
	}
	id, ac, err := s.singleAccount()
	if err != nil {
		return err
	}
	acctPath := app.AccountPath(s.e.appPath, id)
	a, configured, err := app.LoginAppFor(acctPath)
	if err != nil {
		return err
	}
	ask, cancel := context.WithTimeout(ctx, loginWait)
	code, err := a.Start(ask)
	cancel()
	if err != nil {
		return fmt.Errorf("GitHub didn't start a login: %w", err)
	}
	// The login outlives the request that started it, until Close.
	flow, stopFlow := context.WithCancel(context.WithoutCancel(ctx))
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		stopFlow()
		return errStopping
	}
	if s.cancel != nil {
		s.cancel()
	}
	s.logins++
	n := s.logins
	s.cancel = stopFlow
	s.login = page.LoginState{Status: "waiting", Code: code.UserCode, URL: code.VerificationURI, Expires: code.Expires}
	s.mu.Unlock()
	go func() {
		defer stopFlow()
		t, err := a.Wait(flow, code)
		if err == nil && !strings.EqualFold(t.Login, ac.Owner) {
			err = fmt.Errorf("that was %s's login, and the orchestrator acts only as the App config's owner, %s, so it wasn't saved; the login there is as it was", t.Login, ac.Owner)
		}
		s.saving.Lock()
		s.mu.Lock()
		stale := s.logins != n
		s.mu.Unlock()
		if err == nil && !stale {
			err = s.e.saveDeviceLogin(flow, acctPath, a, s.e.loginFile(configured, 1), t)
		}
		s.saving.Unlock()
		s.mu.Lock()
		if s.logins != n {
			s.mu.Unlock()
			return // a newer login took its place
		}
		if err != nil {
			s.login = page.LoginState{Status: "failed", Problem: "The login didn't finish: " + err.Error()}
			s.mu.Unlock()
			return
		}
		s.login = page.LoginState{Status: "done", Login: t.Login}
		s.mu.Unlock()
		syncCtx, cancel := context.WithTimeout(flow, syncWait)
		defer cancel()
		if _, serr := s.e.syncReposFor(syncCtx, id); serr != nil && flow.Err() == nil && !errors.Is(serr, githubauth.ErrLoginNeeded) {
			logLine(os.Stderr, "repo sync: %v", serr)
		}
	}()
	return nil
}

// hasToken reports whether a personal access token is saved as the sole account's login.
func (s *setup) hasToken() bool {
	_, ac, err := s.singleAccount()
	if err != nil {
		return false
	}
	t, err := githubauth.Store{Path: ac.LoginPath()}.Load()
	return err == nil && githubauth.IsFineGrainedToken(t.Access)
}

// dropLogin stops a device login in progress, so it saves nothing.
func (s *setup) dropLogin() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.login.Status != "waiting" {
		return
	}
	if s.cancel != nil {
		s.cancel()
		s.cancel = nil
	}
	s.logins++
	s.login = page.LoginState{}
}

// Login is how the login started last stands.
func (s *setup) Login() page.LoginState {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.login.Status == "" {
		return page.LoginState{Status: "none"}
	}
	return s.login
}

// installedWait bounds asking GitHub for the App's repositories.
const installedWait = 30 * time.Second

// syncWait bounds a repo sync, whose first listing of a token on all of an
// organization's repositories takes minutes.
const syncWait = 15 * time.Minute

// Notify sends a test notification, as the orchestrator sends its own.
func (s *setup) Notify(ctx context.Context) (string, error) {
	s.mu.Lock()
	nf := s.notifier
	s.mu.Unlock()
	if nf == nil {
		return "", errors.New("notifications are off: they are for macOS, and the config's notify turns them off")
	}
	if err := nf(ctx, notify.Notice{Subtitle: "A test from the setup page", Message: "Notices about the agent's work reach you here.", Group: "agy-sdlc-test"}); err != nil {
		return "", fmt.Errorf("the notification didn't go. macOS may still be asking whether to allow it: allow terminal-notifier, or Script Editor where terminal-notifier isn't installed, "+
			"in System Settings, Notifications, then send another. (%w)", err)
	}
	return "Sent. If none appeared, allow notifications for terminal-notifier, or Script Editor without it, in System Settings → Notifications.", nil
}

// NotifyOn turns macOS notifications on or off, as notify on and off do.
func (s *setup) NotifyOn(on bool) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	said, err := s.e.notifyOn(on)
	if err == nil {
		if on && s.notifier == nil {
			s.notifier = (config{}).notifier()
		} else if !on {
			s.notifier = nil
		}
	}
	return said, err
}

func (e *env) notifyOn(on bool) (string, error) {
	err := e.editConfig(func(m map[string]json.RawMessage) error {
		b, err := json.Marshal(on)
		m["notify"] = b
		return err
	}, nil)
	if err != nil {
		return "", err
	}
	if on {
		return "Notifications are on from the next pass.", nil
	}
	return "Notifications are off from the next pass.", nil
}

// doctorPageWait bounds every check together, on the page.
const doctorPageWait = 2 * time.Minute

// Doctor runs every check doctor makes.
func (s *setup) Doctor(ctx context.Context) []page.Check {
	ctx, cancel := context.WithTimeout(ctx, doctorPageWait)
	defer cancel()
	var out []page.Check
	for _, r := range s.e.doctor(ctx, s.work, s.settings) {
		out = append(out, page.Check{Status: string(r.Status), Name: r.Name, Detail: r.Detail, Fix: r.Fix})
	}
	return out
}

// Restart stops serve for launchd to start again, once the configs it
// starts from are known good: one that isn't would keep it from coming
// back, and the page with it.
func (s *setup) Restart() (string, error) {
	if _, err := loadConfig(s.e.orchPath); err != nil {
		return "", fmt.Errorf("not restarted, since it wouldn't start again: %w", err)
	}
	if _, err := s.e.registry(); err != nil {
		return "", fmt.Errorf("not restarted, since it wouldn't start again: %w", err)
	}
	s.restart()
	return "Restarting. launchd starts the orchestrator again within a minute, and this page comes back with it, at a new link: agy-orchestrator page opens it.", nil
}

// Stop ends serve, as stop does. Under launchd its job's file goes first,
// so it doesn't start at the next login, and serve then ends cleanly,
// which launchd doesn't start again.
func (s *setup) Stop() (string, error) {
	if s.job == "" {
		s.stop()
		return "Stopped. agy-orchestrator serve starts it again, or start, which runs it under launchd.", nil
	}
	if !filepath.IsAbs(s.job) {
		return "", errors.New("not stopped, since with no home folder launchd's file for it can't be found, and it would start again at the next login: agy-orchestrator stop stops it")
	}
	if err := os.Remove(s.job); err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("not stopped, since it would start again at the next login: %w", err)
	}
	s.stop()
	return "Stopped. It won't start at login until agy-orchestrator start, which brings this page back at a new link.", nil
}

// Hydrator saves ticket context hydrator limits while preserving MCP settings.
func (s *setup) Hydrator(f page.HydratorForm) (string, error) {
	maxFile, err := parseOptionalLimit("max file size", f.MaxFileMB)
	if err != nil {
		return "", err
	}
	maxTotal, err := parseOptionalLimit("max total size", f.MaxTotalMB)
	if err != nil {
		return "", err
	}
	maxFiles, err := parseOptionalLimit("max attachments", f.MaxFiles)
	if err != nil {
		return "", err
	}
	maxTokens, err := parseOptionalInt64Limit("max tokens", f.MaxTokens)
	if err != nil {
		return "", err
	}
	return s.e.saveHydratorLimits(ctxbundle.LimitsConfig{
		MaxFileMB:  maxFile,
		MaxTotalMB: maxTotal,
		MaxFiles:   maxFiles,
		MaxTokens:  maxTokens,
	})
}

// HydratorMCP saves the enabled exact MCP tools.
func (s *setup) HydratorMCP(f page.HydratorMCPForm) (string, error) {
	return s.e.saveHydratorMCP(f.Tools)
}

// HydratorMCPSync discovers standalone and plugin-bundled MCP tools and updates the local cache.
func (s *setup) HydratorMCPSync(ctx context.Context) (string, error) {
	cat, err := s.e.syncHydratorMCP(ctx)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("Synced %d tools across %d servers (%d standalone, %d plugin, %d stale cache dirs ignored).",
		cat.ToolCount(), len(cat.Servers), cat.StandaloneCount(), cat.PluginCount(), cat.StaleCacheDirs), nil
}

func parseOptionalLimit(label, raw string) (int, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0, fmt.Errorf("%s %q must be a whole number", label, s)
	}
	return n, nil
}

func parseOptionalInt64Limit(label, raw string) (int64, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, nil
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%s %q must be a whole number", label, s)
	}
	return n, nil
}
