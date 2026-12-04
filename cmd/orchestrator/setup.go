package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/agent/agy"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/notify"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/orchestrator"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/page"
	"github.com/jkjamies/agy-sdlc/internal/platform/app"
	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/jkjamies/agy-sdlc/internal/platform/githubauth"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/lock"
	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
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

// agyState is how agy's settings stand with the rules it needs.
func (s *setup) agyState(entries []repoEntry) page.AgyState {
	st := page.AgyState{Settings: s.settings}
	w, err := resolved(s.work)
	if err != nil {
		w = s.work
	}
	rules := agyRulesFor(s.e, w, entries)
	have, deny, err := agyPerms(s.settings)
	if errors.Is(err, os.ErrNotExist) {
		st.Problem = s.settings + " isn't there: sign in to agy, which makes it"
		return st
	}
	if err != nil {
		st.Problem = err.Error()
		return st
	}
	for _, r := range rules {
		if !slices.Contains(have, r) {
			st.Missing = append(st.Missing, r)
		}
	}
	if !slices.Contains(deny, agy.MCPDenyRule) {
		st.Missing = append(st.Missing, "deny: "+agy.MCPDenyRule)
	}
	return st
}

// App changes the App config, as app set does, and in token mode verifies
// and saves a personal access token when given.
func (s *setup) App(ctx context.Context, f page.AppForm) (string, error) {
	mode, id, owner, author := strings.TrimSpace(f.AuthMode), strings.TrimSpace(f.ClientID), strings.TrimSpace(f.Owner), strings.TrimSpace(f.CommitAuthor)
	var settings appSettings
	switch f.Form {
	case page.FormMode:
		settings = appSettings{AuthMode: &mode}
		if mode == app.AuthApp && id != "" {
			settings.ClientID = &id
		}
	case page.FormToken:
		settings = appSettings{AuthMode: &mode, Owner: &owner}
	case page.FormApp:
		settings = appSettings{ClientID: &id, Owner: &owner, CommitAuthor: &author}
		if mode != "" {
			settings.AuthMode = &mode
		}
		if rounds := strings.TrimSpace(f.MaxRounds); rounds == "" {
			settings.ClearMaxRounds = true
		} else {
			n, err := strconv.Atoi(rounds)
			if err != nil || n < app.MinMaxRounds || n > app.MaxMaxRounds {
				return "", fmt.Errorf("autonomous PR fix rounds must be between %d and %d", app.MinMaxRounds, app.MaxMaxRounds)
			}
			settings.MaxRounds = &n
		}
	default:
		return "", fmt.Errorf("unknown GitHub form %q", f.Form)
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
	var releaseLogin func()
	var restoreLogin func() error
	if token != "" {
		settings.Before = func(ac app.Config) error {
			ask, cancel := context.WithTimeout(ctx, loginWait)
			defer cancel()
			t, err := verifyOwnerToken(ask, ac.GitHubApp(), ac.Owner, token)
			if err != nil {
				return err
			}
			path := s.e.loginFile(ac.LoginPath())
			cachePath := app.RepoCachePathFor(path)
			src := githubauth.Source{App: ac.GitHubApp(), Store: githubauth.Store{Path: path}}
			release, err := src.Lock(ask)
			if err != nil {
				return fmt.Errorf("verified the token, but couldn't save the login: %w", err)
			}
			prev, readErr := snapshotLogin(path)
			if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
				release()
				return fmt.Errorf("couldn't read the previous login: %w", readErr)
			}
			prevCache, cacheReadErr := snapshotLogin(cachePath)
			if cacheReadErr != nil && !errors.Is(cacheReadErr, os.ErrNotExist) {
				release()
				return fmt.Errorf("couldn't read the cached repositories: %w", cacheReadErr)
			}
			if err := saveTokenLocked(src.Store, path, t); err != nil {
				if rerr := errors.Join(restoreLoginBytes(path, prev, readErr), restoreLoginBytes(cachePath, prevCache, cacheReadErr)); rerr != nil {
					release()
					return fmt.Errorf("couldn't restore the previous login (%v): %w", rerr, err)
				}
				release()
				return err
			}
			releaseLogin = release
			restoreLogin = func() error {
				return errors.Join(
					restoreLoginBytes(path, prev, readErr),
					restoreLoginBytes(cachePath, prevCache, cacheReadErr),
				)
			}
			return nil
		}
	}
	defer func() {
		if releaseLogin != nil {
			releaseLogin()
		}
	}()
	said, err := s.e.setApp(settings)
	if err != nil {
		if restoreLogin != nil {
			if rerr := restoreLogin(); rerr != nil {
				return "", fmt.Errorf("the new token stayed saved though the settings didn't, and the previous login couldn't be put back (%v), so save the token again or run orchestrator login --token: %w", rerr, err)
			}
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
		syncCtx, cancel := context.WithTimeout(ctx, doctorPageWait)
		defer cancel()
		if serr := s.e.syncRepos(syncCtx); serr != nil && !errors.Is(serr, githubauth.ErrLoginNeeded) {
			if ctx.Err() == nil {
				logLine(os.Stderr, "repo sync: %v", serr)
			}
			return fmt.Sprintf("Verified the personal access token and saved the GitHub settings, though repository discovery didn't finish (%v); run orchestrator repo sync to finish.", serr), nil
		}
		return "Verified the personal access token and saved the GitHub settings.", nil
	}
	return said, nil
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
		return page.FileView{}, fmt.Errorf("%s holds what looks like a credential (%s), so it isn't shown here: move it to a file of its own, with orchestrator edit", f.Path, strings.Join(found, ", "))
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

// State is how setup stands.
func (s *setup) State() page.SetupState {
	var st page.SetupState
	s.mu.Lock()
	st.Notify = s.notifier != nil
	s.mu.Unlock()
	st.Restart = s.restart != nil
	if ac, err := s.e.appConfig(); err != nil {
		st.GitHub.Problem = err.Error()
	} else {
		st.GitHub.AuthMode, st.GitHub.Owner, st.GitHub.ClientID, st.GitHub.CommitAuthor, st.GitHub.MaxRounds = ac.AuthMode, ac.Owner, ac.ClientID, ac.CommitAuthor, ac.MaxRounds
		t, err := githubauth.Store{Path: ac.Login}.Load()
		switch {
		case errors.Is(err, githubauth.ErrLoginNeeded):
		case err != nil:
			st.GitHub.Problem = err.Error()
		case ac.IsTokenAuth() && !githubauth.IsFineGrainedToken(t.Access):
			st.GitHub.Problem = "The saved login isn't a fine-grained personal access token, which token mode needs: save one below."
		case !ac.IsTokenAuth() && githubauth.IsFineGrainedToken(t.Access):
			st.GitHub.Problem = "The saved login is a personal access token, and App mode needs a login through the App: log in again."
		default:
			st.GitHub.Login, st.GitHub.Renews, st.GitHub.Lasts = t.Login, t.AccessExpires, t.RefreshExpires
			st.GitHub.NotOwner = !strings.EqualFold(t.Login, ac.Owner)
		}
	}
	edits.Lock()
	c, err := loadConfig(s.e.orchPath)
	var hasJiraToken bool
	if j := c.Jira; j != nil {
		_, terr := readSecret(app.ExpandHome(j.TokenFile))
		hasJiraToken = terr == nil
	} else if err == nil {
		s.e.clearSavedJiraProjects()
	}
	edits.Unlock()
	if err != nil {
		st.Problem = err.Error()
	}
	if c.Notify != nil {
		st.Notify = *c.Notify
	}
	sd := c.stageModelDefaults()
	st.Agent.Builtin = task.DefaultModel
	if sd.CodeRuntime == runtimeADK {
		st.Agent.Builtin = sd.CodeBuiltin
		st.Agent.Default = sd.CodeOverride
	}
	st.Agent.BuiltinPlan = task.DefaultPlanModel
	if sd.PlanRuntime == runtimeADK {
		st.Agent.BuiltinPlan = sd.PlanBuiltin
		st.Agent.Plan = sd.PlanOverride
	}
	st.Agent.BuiltinHydrator = task.DefaultHydratorModel
	if sd.HydrateRuntime == runtimeADK {
		st.Agent.BuiltinHydrator = sd.HydratorBuiltin
		st.Agent.Hydrator = sd.HydratorOverride
	}
	if m := c.AgentModel; m != nil {
		lines := make([]string, 0, len(m.Rules))
		for _, r := range m.Rules {
			lines = append(lines, r.String())
		}
		if sd.CodeRuntime != runtimeADK {
			st.Agent.Default = m.Default
		}
		if sd.PlanRuntime != runtimeADK {
			st.Agent.Plan = m.Plan
		}
		if sd.HydrateRuntime != runtimeADK {
			st.Agent.Hydrator = m.Hydrator
		}
		st.Agent.Rules = strings.Join(lines, "\n")
	}
	mcpCat, mcpSynced, mcpErr := s.e.loadHydratorMCPCatalog()
	st.Hydrator = hydratorPageState(c.hydratorConfig(), mcpCat, mcpSynced, mcpErr)
	if j := c.Jira; j != nil {
		discovered, manual := s.e.loadJiraProjects(j.BaseURL)
		var previewID string
		if preview, ok := s.e.takeJiraPreview(); ok {
			discovered = preview.Projects
			manual = preview.Manual
			previewID = preview.ID
		}
		st.Jira = page.JiraState{
			Site:       j.BaseURL,
			Email:      j.Email,
			Projects:   projectLines(j.Projects),
			Discovered: discovered,
			Manual:     manual,
			PreviewID:  previewID,
			HasToken:   hasJiraToken,
			CloudID:    j.CloudID,
			Off:        j.Off,
		}
	} else if preview, ok := s.e.takeJiraPreview(); ok {
		st.Jira.Discovered = preview.Projects
		st.Jira.Manual = preview.Manual
		st.Jira.PreviewID = preview.ID
	}
	if t := c.Teams; t != nil {
		_, werr := readSecret(app.ExpandHome(t.WebhookFile))
		st.Teams = page.TeamsState{HasWebhook: werr == nil, Off: t.Off}
	}
	st.ScheduleDraft = page.ScheduleForm{Cadence: orchestrator.CadenceDaily, At: orchestrator.DefaultScheduleAt, PR: true}
	for _, sc := range c.Schedules {
		st.Schedules = append(st.Schedules, page.ScheduleState{
			ID:      sc.ID,
			Repo:    sc.Repo,
			Title:   sc.Title,
			Prompt:  sc.Prompt,
			Cadence: sc.Cadence,
			Day:     sc.Day,
			At:      sc.At,
			When:    sc.When(),
			PR:      sc.PR,
			Branch:  orchestrator.ScheduleBranchFor(sc.ID),
			Off:     sc.Off,
		})
	}
	entries := s.e.localRepos()
	if err == nil && !c.usesRuntime(runtimeAgy) {
		st.Agy = page.AgyState{Unused: true}
	} else {
		st.Agy = s.agyState(entries)
	}
	for _, en := range entries {
		name := en.Name
		i := slices.IndexFunc(c.GitHub, func(g githubRepo) bool { return g.Repo == name })
		var r page.RepoState
		r.Name = name
		if i >= 0 {
			g := c.GitHub[i]
			r.Tickets = !g.Off
			r.Starred = g.Starred
			r.CustomBase = g.CustomBase
			r.Configured = g.HasBaseSettings()
			fillRepoOverrideState(&r, g)
		}
		cfg := en.Cfg
		r.CloneURL, r.Base, r.Model, r.Reviewers, r.Sandboxed, r.CodeRabbitOff, r.CodeRabbitDeepOff, r.CodeRabbitVerify = cfg.CloneURL, cfg.BaseBranch, cfg.Model, cfg.Reviewers, cfg.SandboxChecks, cfg.CodeRabbitOff, cfg.CodeRabbitDeepOff, cfg.CodeRabbitVerify
		r.IgnoreChecks = cfg.IgnoreChecks
		for _, ch := range cfg.Checks {
			r.Checks = append(r.Checks, ch.Name+": "+strings.Join(ch.Command, " "))
		}
		if en.Err == nil {
			r.Limits = fmt.Sprintf("%d check fixes · %d reviews (minor ≥ %d)", cfg.Budget.CheckFixes(), cfg.Budget.Reviews(), cfg.Budget.Minors())
		} else {
			r.Problem = en.Err.Error()
			if i >= 0 {
				r.CodeRabbitOff = c.GitHub[i].CodeRabbitOff
				r.CodeRabbitDeepOff = c.GitHub[i].CodeRabbitDeepOff
				r.CodeRabbitVerify = c.GitHub[i].CodeRabbitVerify
				r.Sandboxed = c.GitHub[i].SandboxChecks
			}
		}
		st.Repos = append(st.Repos, r)
	}
	return st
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
	a, configured, err := app.LoginApp(s.e.appPath)
	if err != nil {
		return err
	}
	ac, err := s.e.appConfig()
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
			err = saveDeviceLogin(flow, s.e.appPath, a, s.e.loginFile(configured), t)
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
		if serr := s.e.syncRepos(syncCtx); serr != nil && flow.Err() == nil && !errors.Is(serr, githubauth.ErrLoginNeeded) {
			logLine(os.Stderr, "repo sync: %v", serr)
		}
	}()
	return nil
}

// hasToken reports whether a personal access token is saved as the login.
func (s *setup) hasToken() bool {
	ac, err := s.e.appConfig()
	if err != nil {
		return false
	}
	t, err := githubauth.Store{Path: s.e.loginFile(ac.LoginPath())}.Load()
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

// editMutex is a sync.Mutex with an optional hook called right before Lock
// blocks, so tests can deterministically observe contenders arriving at edits.
type editMutex struct {
	mu     sync.Mutex
	onLock atomic.Pointer[func()]
}

func (m *editMutex) Lock() {
	if fn := m.onLock.Load(); fn != nil {
		(*fn)()
	}
	m.mu.Lock()
}

func (m *editMutex) Unlock() {
	m.mu.Unlock()
}

// edits keeps the page's changes to the orchestrator config one at a time:
// two tabs saving at once would otherwise each write over the other's.
// Whatever in this process reads Jira's config and its token holds it too:
// a save writes the token before it switches the config, and a read
// between the two would pair the old site with the new token.
var edits editMutex

// editConfig changes the orchestrator config through change, on its JSON
// as it is, so every other key keeps its value, and writes it in place: a
// link to it stays a link. With no config yet, the change makes the first. A result serve wouldn't take is refused, and
// the file left as it was. before runs once the result is known good and
// before it is written, and its failure stops the write too.
func (e *env) editConfig(change func(map[string]json.RawMessage) error, before func() error) error {
	edits.Lock()
	defer edits.Unlock()
	return e.editConfigLocked(change, before)
}

func (e *env) editConfigLocked(change func(map[string]json.RawMessage) error, before func() error) error {
	path := e.orchPath
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	if dir := strings.TrimSpace(e.stateRoot); dir != "" {
		locksDir := filepath.Join(dir, layout.LocksDir)
		if info, serr := os.Stat(locksDir); serr == nil && info.IsDir() {
			release, lerr := lock.AcquireWait(context.Background(), locksDir, "orchestrator-config")
			if lerr != nil {
				return lerr
			}
			defer release()
		}
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		// No config yet: the change makes the first.
		b, err = []byte("{}"), nil
	}
	if err != nil {
		return err
	}
	o, err := parseObject(b)
	if err != nil {
		return fmt.Errorf("%s: %w", e.orchPath, err)
	}
	m := maps.Clone(o.vals)
	if err := change(m); err != nil {
		return err
	}
	// Each key keeps its place, and a new one goes at the end.
	for _, k := range slices.Clone(o.keys) {
		if _, ok := m[k]; !ok {
			o.Delete(k)
		}
	}
	for _, k := range slices.Sorted(maps.Keys(m)) {
		if _, ok := o.vals[k]; !ok {
			o.keys = append(o.keys, k)
		}
		o.vals[k] = m[k]
	}
	out, err := o.JSON()
	if err != nil {
		return err
	}
	if found := secretscan.Found(string(out)); len(found) > 0 {
		return fmt.Errorf("it holds what looks like a credential (%s): keep it in a file of its own, which the config names", strings.Join(found, ", "))
	}
	f, err := os.CreateTemp(filepath.Dir(path), layout.TempFilePattern)
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	_, werr := f.Write(out)
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Chmod(tmp, layout.FileMode)
	}
	if werr != nil {
		return werr
	}
	if _, err := loadConfig(tmp); err != nil {
		return fmt.Errorf("serve wouldn't take it: %s", strings.ReplaceAll(err.Error(), tmp, e.orchPath))
	}
	if before != nil {
		if err := before(); err != nil {
			return err
		}
	}
	return os.Rename(tmp, path)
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
	if _, err := s.e.appConfig(); err != nil {
		return "", fmt.Errorf("not restarted, since it wouldn't start again: %w", err)
	}
	s.restart()
	return "Restarting. launchd starts the orchestrator again within a minute, and this page comes back with it, at a new link: orchestrator page opens it.", nil
}

// Stop ends serve, as stop does. Under launchd its job's file goes first,
// so it doesn't start at the next login, and serve then ends cleanly,
// which launchd doesn't start again.
func (s *setup) Stop() (string, error) {
	if s.job == "" {
		s.stop()
		return "Stopped. orchestrator serve starts it again, or start, which runs it under launchd.", nil
	}
	if !filepath.IsAbs(s.job) {
		return "", errors.New("not stopped, since with no home folder launchd's file for it can't be found, and it would start again at the next login: orchestrator stop stops it")
	}
	if err := os.Remove(s.job); err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("not stopped, since it would start again at the next login: %w", err)
	}
	s.stop()
	return "Stopped. It won't start at login until orchestrator start, which brings this page back at a new link.", nil
}

// Hydrator saves ticket context hydrator attachment limits while preserving MCP settings.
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
	return s.e.saveHydratorLimits(ctxbundle.LimitsConfig{
		MaxFileMB:  maxFile,
		MaxTotalMB: maxTotal,
		MaxFiles:   maxFiles,
	})
}

// HydratorMCP saves the enabled exact MCP tools and per-server hydration scopes.
func (s *setup) HydratorMCP(f page.HydratorMCPForm) (string, error) {
	return s.e.saveHydratorMCP(f.Tools, f.Modes)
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

func hydratorPageState(hc ctxbundle.Config, cat ctxbundle.MCPCatalog, synced bool, catErr error) page.HydratorState {
	st := page.HydratorState{
		DefaultFileMB:  int(ctxbundle.DefaultMaxFileBytes >> 20),
		DefaultTotalMB: int(ctxbundle.DefaultMaxTotalBytes >> 20),
		DefaultFiles:   ctxbundle.DefaultMaxFiles,
		MCP: page.HydratorMCPState{
			Synced:          synced,
			SyncedAt:        cat.SyncedAt,
			EnabledCount:    hc.MCP.Count(),
			TotalTools:      cat.ToolCount(),
			StandaloneCount: cat.StandaloneCount(),
			PluginCount:     cat.PluginCount(),
			StaleCacheDirs:  cat.StaleCacheDirs,
			Warnings:        slices.Clone(cat.Warnings),
		},
	}
	if catErr != nil {
		st.MCP.Problem = catErr.Error()
	}
	inCatalog := map[string]bool{}
	for si, srv := range cat.Servers {
		pSrv := page.HydratorMCPServer{
			Name:       srv.Name,
			Source:     srv.Source,
			Plugin:     srv.Plugin,
			Transport:  srv.Transport,
			Status:     srv.Status,
			Badge:      mcpServerBadge(srv),
			Mode:       hc.MCP.ServerMode(srv.Name),
			Cached:     srv.Cached,
			TotalCount: len(srv.Tools),
		}
		if !srv.Cached || srv.Status == "sign-in required" || srv.Status == "uncached" || srv.Status == "error" || srv.Status == ctxbundle.MCPStatusDisconnected {
			pSrv.NeedsAttention = true
			switch srv.Status {
			case "sign-in required", "uncached", "":
				pSrv.AttentionLabel = "sign-in required / uncached"
			case ctxbundle.MCPStatusEnabled, ctxbundle.MCPStatusConnected:
				pSrv.AttentionLabel = "No available tools"
			default:
				pSrv.AttentionLabel = srv.Status
			}
		}
		for ti, tl := range srv.Tools {
			spec := srv.Name + "/" + tl.Name
			inCatalog[spec] = true
			enabled := hc.MCP.HasTool(srv.Name, tl.Name)
			if enabled {
				pSrv.EnabledCount++
			}
			pTool := page.HydratorMCPTool{
				ID:           fmt.Sprintf("mcp-tool-%d-%d", si, ti),
				Spec:         spec,
				Name:         tl.Name,
				Description:  tl.Description,
				ReadOnlyHint: tl.ReadOnlyHint,
				Enabled:      enabled,
			}
			if tl.ReadOnlyHint {
				pSrv.ReadTools = append(pSrv.ReadTools, pTool)
			} else {
				if enabled {
					pSrv.WriteEnabledCount++
				}
				pSrv.WriteTools = append(pSrv.WriteTools, pTool)
			}
		}
		st.MCP.Servers = append(st.MCP.Servers, pSrv)
	}
	for ui, spec := range hc.MCP.EnabledTools() {
		if inCatalog[spec] {
			continue
		}
		srvName, _, _ := ctxbundle.ParseMCPTool(spec)
		st.MCP.UnlistedEnabled = append(st.MCP.UnlistedEnabled, page.HydratorMCPTool{
			ID:      fmt.Sprintf("mcp-unlisted-%d", ui),
			Spec:    spec,
			Server:  srvName,
			Mode:    hc.MCP.ServerMode(srvName),
			Name:    spec,
			Enabled: true,
		})
	}
	if hc.Limits.MaxFileMB > 0 {
		st.MaxFileMB = strconv.Itoa(hc.Limits.MaxFileMB)
	}
	if hc.Limits.MaxTotalMB > 0 {
		st.MaxTotalMB = strconv.Itoa(hc.Limits.MaxTotalMB)
	}
	if hc.Limits.MaxFiles > 0 {
		st.MaxFiles = strconv.Itoa(hc.Limits.MaxFiles)
	}
	return st
}

func mcpServerBadge(srv ctxbundle.MCPServer) string {
	if srv.Source == ctxbundle.MCPSourcePlugin && srv.Plugin != "" {
		return "plugin: " + srv.Plugin
	}
	switch {
	case srv.Transport != "" && srv.Status != "" && srv.Cached:
		return srv.Transport + " · " + srv.Status
	case srv.Transport != "":
		return srv.Transport
	case srv.Status != "" && srv.Cached:
		return srv.Status
	default:
		return ctxbundle.MCPSourceStandalone
	}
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
