package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/app"
	"github.com/jkjamies/agy-sdlc/internal/githubauth"
	"github.com/jkjamies/agy-sdlc/internal/notify"
	"github.com/jkjamies/agy-sdlc/internal/page"
	"github.com/jkjamies/agy-sdlc/internal/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/secretscan"
	"github.com/jkjamies/agy-sdlc/internal/task"
	"github.com/jkjamies/agy-sdlc/internal/tickets"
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
	stop func()
	job  string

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
func (s *setup) agyState() page.AgyState {
	st := page.AgyState{Settings: s.settings}
	w, err := resolved(s.work)
	if err != nil {
		w = s.work
	}
	rules, _ := agyRules(s.e, w)
	have, err := agyAllow(s.settings)
	if errors.Is(err, os.ErrNotExist) {
		st.Problem = s.settings + " isn't there: sign in to agy, which makes it"
		return st
	} else if err != nil {
		st.Problem = err.Error()
		return st
	}
	for _, r := range rules {
		if !slices.Contains(have, r) {
			st.Missing = append(st.Missing, r)
		}
	}
	return st
}

// App changes the App config, as app set does.
func (s *setup) App(_ context.Context, f page.AppForm) (string, error) {
	id, owner, author := strings.TrimSpace(f.ClientID), strings.TrimSpace(f.Owner), strings.TrimSpace(f.CommitAuthor)
	return s.e.setApp(appSettings{ClientID: &id, Owner: &owner, CommitAuthor: &author})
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
	p := &page.Setup{State: s.State, StartLogin: s.StartLogin, Login: s.Login, Jira: s.Jira, JiraOn: s.JiraOn, Tickets: s.Tickets, CodeRabbit: s.CodeRabbit,
		AgentModel: s.AgentModel, AgyModels: s.AgyModels,
		Installed: s.Installed, Add: s.Add, App: s.App, File: s.File, SaveFile: s.SaveFile, AgyRules: s.AgyRules,
		Notify: s.Notify, Doctor: s.Doctor, Stop: s.Stop, Wait: setupWait}
	if s.restart != nil {
		p.Restart = s.Restart
	}
	return p
}

// State is how setup stands, from the files alone.
func (s *setup) State() page.SetupState {
	var st page.SetupState
	st.Notify, st.Restart = s.notifier != nil, s.restart != nil
	if ac, err := s.e.appConfig(); err != nil {
		st.GitHub.Problem = err.Error()
	} else {
		st.GitHub.Owner, st.GitHub.ClientID, st.GitHub.CommitAuthor = ac.Owner, ac.ClientID, ac.CommitAuthor
		t, err := githubauth.Store{Path: ac.Login}.Load()
		switch {
		case errors.Is(err, githubauth.ErrLoginNeeded):
		case err != nil:
			st.GitHub.Problem = err.Error()
		default:
			st.GitHub.Login, st.GitHub.Renews, st.GitHub.Lasts = t.Login, t.AccessExpires, t.RefreshExpires
			st.GitHub.NotOwner = !strings.EqualFold(t.Login, ac.Owner)
		}
	}
	st.Agy = s.agyState()
	c, err := loadConfig(s.e.orchPath)
	if err != nil {
		st.Problem = err.Error()
	}
	st.Agent.Builtin = task.DefaultModel
	if m := c.AgentModel; m != nil {
		lines := make([]string, 0, len(m.Rules))
		for _, r := range m.Rules {
			lines = append(lines, r.String())
		}
		st.Agent.Default, st.Agent.Rules = m.Default, strings.Join(lines, "\n")
	}
	if j := c.Jira; j != nil {
		_, terr := readSecret(app.ExpandHome(j.TokenFile))
		st.Jira = page.JiraState{Site: j.BaseURL, Email: j.Email, Projects: projectLines(j.Projects), HasToken: terr == nil, CloudID: j.CloudID, Off: j.Off}
	}
	names, err := s.repoNames()
	if err != nil {
		st.Problem = strings.TrimSpace(st.Problem + " " + err.Error())
	}
	// A repo whose issues are tickets, but whose config is gone, is listed
	// too, so its issues can be stopped.
	for _, g := range c.GitHub {
		if !slices.Contains(names, g.Repo) {
			names = append(names, g.Repo)
		}
	}
	sort.Strings(names)
	for _, name := range names {
		r := page.RepoState{Name: name, Tickets: slices.ContainsFunc(c.GitHub, func(g githubRepo) bool { return g.Repo == name && !g.Off })}
		if j := c.Jira; j != nil {
			for key, p := range j.Projects {
				if slices.Contains(p.Repos, name) {
					r.Jira = append(r.Jira, key)
				}
			}
			sort.Strings(r.Jira)
		}
		cfg, err := repoconfig.Load(s.e.configDir, name)
		if err != nil {
			r.Problem = err.Error()
		} else {
			r.CloneURL, r.Base, r.Reviewers, r.Sandboxed, r.CodeRabbitOff = cfg.CloneURL, cfg.BaseBranch, cfg.Reviewers, cfg.SandboxChecks, cfg.CodeRabbitOff
			r.IgnoreChecks = cfg.IgnoreChecks
			for _, ch := range cfg.Checks {
				r.Checks = append(r.Checks, ch.Name+": "+strings.Join(ch.Command, " "))
			}
		}
		st.Repos = append(st.Repos, r)
	}
	return st
}

// repoNames are the repo configs in the config directory.
func (s *setup) repoNames() ([]string, error) { return s.e.repoConfigNames() }

// projectLines writes Jira's projects as the page's Projects field reads
// them, parseProjects' syntax: a line naming each project's repos, then one
// for each of its components.
func projectLines(projects map[string]tickets.Project) string {
	keys := make([]string, 0, len(projects))
	for key := range projects {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var lines []string
	for _, key := range keys {
		p := projects[key]
		lines = append(lines, key+"="+strings.Join(p.Repos, ","))
		names := make([]string, 0, len(p.Components))
		for c := range p.Components {
			names = append(names, c)
		}
		sort.Strings(names)
		for _, c := range names {
			lines = append(lines, key+"/"+c+"="+p.Components[c])
		}
	}
	return strings.Join(lines, "\n")
}

// parseProjects reads the page's Projects field, one line each:
//   - KEY=repo, a project whose tickets are all one repo's work;
//   - KEY=repo,repo, a project of several, whose tickets each name theirs
//     with a repo: label or a component;
//   - KEY/Component=repo, a component of the project, mapped to one of its
//     repos.
func parseProjects(text string) (map[string]tickets.Project, error) {
	type component struct{ key, name, repo, line string }
	projects := map[string]tickets.Project{}
	var components []component
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		left, right, ok := strings.Cut(line, "=")
		if !ok {
			return nil, fmt.Errorf("%q must be KEY=repo, KEY=repo,repo for a project of several, or KEY/Component=repo", line)
		}
		key, name, isComponent := strings.Cut(strings.TrimSpace(left), "/")
		key, right = strings.ToUpper(strings.TrimSpace(key)), strings.TrimSpace(right)
		if !projectKey.MatchString(key) {
			return nil, fmt.Errorf("%q must start with a project's key, such as KW=kodalitywasm", line)
		}
		if isComponent {
			name = strings.TrimSpace(name)
			if name == "" || right == "" || strings.Contains(right, ",") {
				return nil, fmt.Errorf("%q must map one component to one repo, such as MOB/Android=android-app", line)
			}
			components = append(components, component{key, name, right, line})
			continue
		}
		if _, twice := projects[key]; twice {
			return nil, fmt.Errorf("project %s has two lines naming its repos; name them all on one, such as %s=android-app,ios-app", key, key)
		}
		var repos []string
		for _, r := range strings.Split(right, ",") {
			if r = strings.TrimSpace(r); r != "" {
				repos = append(repos, r)
			}
		}
		projects[key] = tickets.Project{Repos: repos}
	}
	for _, c := range components {
		p, ok := projects[c.key]
		if !ok {
			return nil, fmt.Errorf("%q maps a component of %s, which has no line naming its repos, such as %s=%s", c.line, c.key, c.key, c.repo)
		}
		if p.Components == nil {
			p.Components = map[string]string{}
		}
		p.Components[c.name] = c.repo
		projects[c.key] = p
	}
	for key, p := range projects {
		if err := p.Check(); err != nil {
			return nil, fmt.Errorf("project %s %v", key, err)
		}
	}
	return projects, nil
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
		if err == nil {
			err = githubauth.Source{App: a, Store: githubauth.Store{Path: s.e.loginFile(configured)}}.Replace(flow, t)
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.logins != n {
			return // a newer login took its place
		}
		if err != nil {
			s.login = page.LoginState{Status: "failed", Problem: "The login didn't finish: " + err.Error()}
			return
		}
		s.login = page.LoginState{Status: "done", Login: t.Login}
	}()
	return nil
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

var (
	projectKey = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,19}$`)
	jiraWait   = 20 * time.Second
)

// defaultJiraToken is where the page keeps Jira's token, unless the config
// names another file.
const defaultJiraToken = "~/.agy-sdlc/secrets/jira-token"

// Jira tests the details on Jira, as doctor does, and when save is set and
// Jira takes them, saves them, once the config is known good: the token to
// its file, readable by its owner alone, and the rest to the orchestrator
// config. A token left blank keeps the one saved, but only for the site,
// email and cloud ID it was saved for: it goes nowhere else.
func (s *setup) Jira(ctx context.Context, f page.JiraForm, save bool) (string, error) {
	u, err := url.Parse(strings.TrimRight(strings.TrimSpace(f.Site), "/"))
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Host == "" || u.Path != "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("the site must be https and a host alone, such as https://yourcompany.atlassian.net")
	}
	site := "https://" + strings.ToLower(u.Host)
	email := strings.TrimSpace(f.Email)
	if !strings.Contains(email, "@") || strings.ContainsAny(email, " \t\r\n:") {
		return "", errors.New("the email must be the one your Atlassian account signs in with")
	}
	projects, err := parseProjects(f.Projects)
	if err != nil {
		return "", err
	}
	for key, p := range projects {
		for _, repo := range p.Repos {
			if _, err := repoconfig.Load(s.e.configDir, repo); err != nil {
				return "", fmt.Errorf("project %s: %w", key, err)
			}
		}
	}
	if len(projects) == 0 {
		return "", errors.New("name at least one project, such as KW=kodalitywasm: only its tickets are taken")
	}
	// A token with scopes needs the site's cloud ID, and Jira's gateway.
	jc := jiraConfig{BaseURL: site, Email: email, Projects: projects, CloudID: strings.ToLower(strings.TrimSpace(f.CloudID))}
	if jc.CloudID != "" && !tickets.CloudID.MatchString(jc.CloudID) {
		return "", errors.New("the cloud ID must be one, such as 0123abcd-0123-4567-89ab-0123456789ab; the admin console's address has it after /s/")
	}
	tokenFile := defaultJiraToken
	token := strings.TrimSpace(f.Token)
	keep := token == ""
	// The saved config and its token are read together, under edits: a
	// save writes the token and then the config, and a read between the two
	// would pair the saved site with the token saved for the next one.
	edits.Lock()
	var saved *jiraConfig
	if c, err := loadConfig(s.e.orchPath); err == nil && c.Jira != nil {
		saved = c.Jira
		if saved.TokenFile != "" {
			tokenFile = saved.TokenFile
		}
	}
	// The saved token is for the saved site, email and cloud ID alone: the
	// page's link mustn't be a way to send it elsewhere.
	ours := saved != nil && strings.EqualFold(saved.BaseURL, site) && strings.EqualFold(saved.Email, email) && strings.EqualFold(saved.CloudID, jc.CloudID)
	var terr error
	if keep && ours {
		token, terr = readSecret(app.ExpandHome(tokenFile))
	}
	edits.Unlock()
	if keep && !ours {
		return "", errors.New("enter the API token: the one saved, if any, goes to the site, email and cloud ID it was saved for, and no other")
	}
	if terr != nil {
		return "", fmt.Errorf("enter the API token: there is none to keep (%v)", terr)
	}
	ask, cancel := context.WithTimeout(ctx, jiraWait)
	defer cancel()
	unsure, err := jiraSite(ask, s.e.jiraHTTP, jc)
	if err != nil {
		return "", err
	}
	auth := "Basic " + base64.StdEncoding.EncodeToString([]byte(email+":"+token))
	who, err := (&tickets.Jira{BaseURL: site, API: jc.api(), Auth: auth, HTTP: s.e.jiraHTTP}).Myself(ask)
	if err != nil {
		return "", fmt.Errorf("Jira didn't take them, so %s: %w", jc.hint(), err)
	}
	if unsure != "" {
		who += ", though the site couldn't say the cloud ID is its own (" + unsure + ")"
	}
	if !save {
		return "Jira answers as " + who + ". Nothing is saved until you save.", nil
	}
	writeToken := func() error {
		if strings.TrimSpace(f.Token) == "" {
			return nil
		}
		path := app.ExpandHome(tokenFile)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return err
		}
		return writePrivate(path, token+"\n")
	}
	jc.TokenFile = tokenFile
	err = s.e.editConfig(func(m map[string]json.RawMessage) error {
		b, err := json.Marshal(jc)
		m["jira"] = b
		return err
	}, writeToken)
	if err != nil {
		return "", fmt.Errorf("Jira answers as %s, but nothing was saved: %w", who, err)
	}
	return "Jira answers as " + who + ". Saved: the next pass uses it.", nil
}

// JiraOn takes Jira's tickets, or stops, as jira on and off do.
func (s *setup) JiraOn(on bool) (string, error) { return s.e.jiraOn(on) }

// Tickets takes repo's GitHub issues as tickets, or stops.
func (s *setup) Tickets(repo string, on bool) (string, error) { return s.e.takeIssues(repo, on) }

// CodeRabbit turns the CodeRabbit CLI review of a repo's changes on or off,
// as repo coderabbit does.
func (s *setup) CodeRabbit(repo string, on bool) (string, error) { return s.e.useCodeRabbit(repo, on) }

// AgentModel sets the default and the rules together, as the form holds
// both, as model set does.
func (s *setup) AgentModel(f page.AgentModelForm) (string, error) {
	rules := strings.Split(f.Rules, "\n")
	return s.e.setAgentModel(agentModelChange{Default: &f.Default, Rules: &rules})
}

// AgyModels lists the models agy can run, as model list does.
func (s *setup) AgyModels(ctx context.Context) ([]page.AgyModel, error) {
	listed, err := s.e.agyModels(ctx)
	models := make([]page.AgyModel, 0, len(listed))
	for _, m := range listed {
		models = append(models, page.AgyModel{ID: m.ID, Label: m.Label})
	}
	return models, err
}

// edits keeps the page's changes to the orchestrator config one at a time:
// two tabs saving at once would otherwise each write over the other's.
// Whatever in this process reads Jira's config and its token holds it too:
// a save writes the token before it switches the config, and a read
// between the two would pair the old site with the new token.
var edits sync.Mutex

// editConfig changes the orchestrator config through change, on its JSON
// as it is, so every other key keeps its value, and writes it in place: a
// link to it stays a link. With no config yet, the change makes the first. A result serve wouldn't take is refused, and
// the file left as it was. before runs once the result is known good and
// before it is written, and its failure stops the write too.
func (e *env) editConfig(change func(map[string]json.RawMessage) error, before func() error) error {
	edits.Lock()
	defer edits.Unlock()
	path := e.orchPath
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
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
	f, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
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
		werr = os.Chmod(tmp, 0o600)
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

// maxPages bounds each listing GitHub pages: a hundred a page.
const maxPages = 10

// Installed lists the repositories the App is installed on that the owner
// can reach, with the repo config that names each, or a first one.
func (s *setup) Installed(ctx context.Context) ([]page.Installed, error) {
	ac, err := s.e.appConfig()
	if err != nil {
		return nil, err
	}
	ask, cancel := context.WithTimeout(ctx, installedWait)
	defer cancel()
	client, _, err := app.NewSession(ac).Client(ask)
	if err != nil {
		return nil, fmt.Errorf("GitHub, as you: %w", err)
	}
	configured := map[string]string{}
	names, _ := s.repoNames()
	for _, name := range names {
		if cfg, err := repoconfig.Load(s.e.configDir, name); err == nil {
			if owner, repo, err := app.GitHubRepo(cfg.CloneURL); err == nil {
				configured[strings.ToLower(owner+"/"+repo)] = name
			}
		}
	}
	var out []page.Installed
	defer func() {
		sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].FullName) < strings.ToLower(out[j].FullName) })
	}()
	var ids []int64
	for n := 1; n <= maxPages; n++ {
		var installs struct {
			Installations []struct {
				ID int64 `json:"id"`
			} `json:"installations"`
		}
		if err := client.Do(ask, http.MethodGet, fmt.Sprintf("/user/installations?per_page=100&page=%d", n), nil, &installs); err != nil {
			return out, fmt.Errorf("the App's installations: %w", err)
		}
		for _, in := range installs.Installations {
			ids = append(ids, in.ID)
		}
		if len(installs.Installations) < 100 {
			break
		}
	}
	for _, id := range ids {
		for n := 1; n <= maxPages; n++ {
			var repos struct {
				Repositories []struct {
					FullName      string `json:"full_name"`
					SSHURL        string `json:"ssh_url"`
					DefaultBranch string `json:"default_branch"`
					Private       bool   `json:"private"`
				} `json:"repositories"`
			}
			path := fmt.Sprintf("/user/installations/%d/repositories?per_page=100&page=%d", id, n)
			if err := client.Do(ask, http.MethodGet, path, nil, &repos); err != nil {
				return out, fmt.Errorf("the App's repositories: %w", err)
			}
			for _, r := range repos.Repositories {
				out = append(out, page.Installed{FullName: r.FullName, CloneURL: r.SSHURL, Base: r.DefaultBranch, Private: r.Private,
					Config: configured[strings.ToLower(r.FullName)]})
			}
			if len(repos.Repositories) < 100 {
				break
			}
			if n == maxPages {
				return out, fmt.Errorf("an installation has more than %d repositories; the list stops there", maxPages*100)
			}
		}
	}
	return out, nil
}

var notName = regexp.MustCompile(`[^a-z0-9]+`)

// configName is s as a repo config's name: lower case, a dash for each run
// of anything else, and no longer than a name may be.
func configName(s string) string {
	n := strings.Trim(notName.ReplaceAllString(strings.ToLower(s), "-"), "-")
	if len(n) > 64 {
		n = strings.TrimRight(n[:64], "-")
	}
	return n
}

// Add writes a first repo config for a repository the App is installed on,
// as repo add does with its defaults, and says what to look at in it.
func (s *setup) Add(ctx context.Context, fullName string) (string, error) {
	ask, cancel := context.WithTimeout(ctx, installedWait)
	defer cancel()
	a, err := s.e.addRepo(ask, fullName, repoChoice{})
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("Added %s, at %s. %s", a.Name, a.Path, strings.Join(a.Notes, " ")), nil
}

// Notify sends a test notification, as the orchestrator sends its own.
func (s *setup) Notify(ctx context.Context) (string, error) {
	if s.notifier == nil {
		return "", errors.New("notifications are off: they are for macOS, and the config's notify turns them off")
	}
	if err := s.notifier(ctx, notify.Notice{Subtitle: "A test from the setup page", Message: "Notices about the agent's work reach you here.", Group: "agy-sdlc-test"}); err != nil {
		return "", fmt.Errorf("the notification didn't go. macOS may still be asking whether to allow it: allow terminal-notifier, or Script Editor where terminal-notifier isn't installed, "+
			"in System Settings, Notifications, then send another. (%w)", err)
	}
	return "Sent. If none appeared, allow notifications for terminal-notifier, or Script Editor without it, in System Settings → Notifications.", nil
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
