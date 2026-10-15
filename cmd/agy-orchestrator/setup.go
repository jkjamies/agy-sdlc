package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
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
	"github.com/jkjamies/agy-sdlc/internal/tickets"
)

// setup is serve's side of the setup page: it reads and writes the
// configs, the login and the token files in ~/.agy-sdlc, and keeps nothing
// of its own but a GitHub login in progress.
type setup struct {
	e              *env
	work, settings string // where doctor looks, as serve has them
	// base ends a login in progress when serve stops.
	base context.Context
	// notifier is the config's, nil when notifications are off.
	notifier func(ctx context.Context, n notify.Notice) error
	// restart stops serve for launchd to start again; nil when nothing
	// would.
	restart func()
	// jiraHTTP is the client Jira's test uses, and jiraAPI where it sends
	// a request bound for api; tests replace both.
	jiraHTTP *http.Client
	jiraAPI  func(api string) string

	mu     sync.Mutex
	login  page.LoginState
	cancel context.CancelFunc // the login in progress
	logins int                // how many were started, so a replaced one can't report
}

// page is what the setup page calls.
func (s *setup) page() *page.Setup {
	p := &page.Setup{State: s.State, StartLogin: s.StartLogin, Login: s.Login, Jira: s.Jira, Tickets: s.Tickets,
		Installed: s.Installed, Notify: s.Notify, Doctor: s.Doctor}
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
		st.GitHub.Owner = ac.Owner
		t, err := githubauth.Store{Path: ac.Login}.Load()
		switch {
		case errors.Is(err, githubauth.ErrLoginNeeded):
		case err != nil:
			st.GitHub.Problem = err.Error()
		default:
			st.GitHub.Login, st.GitHub.Renews, st.GitHub.Lasts = t.Login, t.AccessExpires, t.RefreshExpires
		}
	}
	c, err := loadConfig(s.e.orchPath)
	if err != nil {
		st.Problem = err.Error()
	}
	if j := c.Jira; j != nil {
		_, terr := readSecret(app.ExpandHome(j.TokenFile))
		st.Jira = page.JiraState{Site: j.BaseURL, Email: j.Email, Projects: projectLines(j.Projects), HasToken: terr == nil, CloudID: j.CloudID}
	}
	names, err := s.repoNames()
	if err != nil {
		st.Problem = strings.TrimSpace(st.Problem + " " + err.Error())
	}
	for _, name := range names {
		r := page.RepoState{Name: name, Tickets: slices.ContainsFunc(c.GitHub, func(g githubRepo) bool { return g.Repo == name })}
		if j := c.Jira; j != nil {
			for key, repo := range j.Projects {
				if repo == name {
					r.Jira = append(r.Jira, key)
				}
			}
			sort.Strings(r.Jira)
		}
		cfg, err := repoconfig.Load(s.e.configDir, name)
		if err != nil {
			r.Problem = err.Error()
		} else {
			r.CloneURL, r.Base, r.Reviewers = cfg.CloneURL, cfg.BaseBranch, cfg.Reviewers
			for _, ch := range cfg.Checks {
				r.Checks = append(r.Checks, ch.Name+": "+strings.Join(ch.Command, " "))
			}
		}
		st.Repos = append(st.Repos, r)
	}
	return st
}

// repoNames are the repo configs in the config directory.
func (s *setup) repoNames() ([]string, error) {
	entries, err := os.ReadDir(s.e.configDir)
	if err != nil {
		return nil, fmt.Errorf("the repo configs: %w", err)
	}
	var names []string
	for _, e := range entries {
		if name, ok := strings.CutSuffix(e.Name(), ".json"); ok && e.Type().IsRegular() && !strings.HasPrefix(name, ".") {
			names = append(names, name)
		}
	}
	return names, nil
}

func projectLines(projects map[string]string) string {
	var lines []string
	for key, repo := range projects {
		lines = append(lines, key+"="+repo)
	}
	sort.Strings(lines)
	return strings.Join(lines, "\n")
}

// loginWait bounds asking GitHub for a login code.
const loginWait = 30 * time.Second

// StartLogin starts a GitHub login through the device flow, as login does,
// in place of one already started. The login is saved where login saves
// it, once the owner enters the code on GitHub.
func (s *setup) StartLogin(ctx context.Context) error {
	a, configured, err := app.LoginApp(s.e.appPath)
	if err != nil {
		return err
	}
	ask, cancel := context.WithTimeout(ctx, loginWait)
	code, err := a.Start(ask)
	cancel()
	if err != nil {
		return fmt.Errorf("GitHub didn't start a login: %w", err)
	}
	flow, stopFlow := context.WithCancel(s.base)
	s.mu.Lock()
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
		if err == nil {
			err = githubauth.Store{Path: s.e.loginFile(configured)}.Save(t)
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
// Jira takes them, saves them: the token to its file, readable by its
// owner alone, and the rest to the orchestrator config.
func (s *setup) Jira(ctx context.Context, f page.JiraForm, save bool) (string, error) {
	site := strings.TrimRight(strings.TrimSpace(f.Site), "/")
	u, err := url.Parse(site)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.Path != "" || u.User != nil || u.RawQuery != "" {
		return "", errors.New("the site must be https and a host alone, such as https://yourcompany.atlassian.net")
	}
	email := strings.TrimSpace(f.Email)
	if !strings.Contains(email, "@") || strings.ContainsAny(email, " \t\r\n:") {
		return "", errors.New("the email must be the one your Atlassian account signs in with")
	}
	projects := map[string]string{}
	for _, line := range strings.Split(f.Projects, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		key, repo, ok := strings.Cut(line, "=")
		key, repo = strings.ToUpper(strings.TrimSpace(key)), strings.TrimSpace(repo)
		if !ok || !projectKey.MatchString(key) {
			return "", fmt.Errorf("%q must be a project's key and a repo config's name, such as KW=kodalitywasm", line)
		}
		if _, err := repoconfig.Load(s.e.configDir, repo); err != nil {
			return "", fmt.Errorf("project %s: %w", key, err)
		}
		projects[key] = repo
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
	if c, err := loadConfig(s.e.orchPath); err == nil && c.Jira != nil && c.Jira.TokenFile != "" {
		tokenFile = c.Jira.TokenFile
	}
	token := strings.TrimSpace(f.Token)
	if token == "" {
		if token, err = readSecret(app.ExpandHome(tokenFile)); err != nil {
			return "", fmt.Errorf("enter the API token: there is none to keep (%v)", err)
		}
	}
	ask, cancel := context.WithTimeout(ctx, jiraWait)
	defer cancel()
	auth := "Basic " + base64.StdEncoding.EncodeToString([]byte(email+":"+token))
	api := jc.api()
	if s.jiraAPI != nil {
		api = s.jiraAPI(api)
	}
	who, err := (&tickets.Jira{BaseURL: site, API: api, Auth: auth, HTTP: s.jiraHTTP}).Myself(ask)
	if err != nil {
		return "", fmt.Errorf("Jira didn't take them: %w", err)
	}
	if !save {
		return "Jira answers as " + who + ". Nothing is saved until you save.", nil
	}
	if strings.TrimSpace(f.Token) != "" {
		path := app.ExpandHome(tokenFile)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return "", err
		}
		if err := writePrivate(path, token+"\n"); err != nil {
			return "", fmt.Errorf("Jira answers as %s, but its token couldn't be saved: %w", who, err)
		}
	}
	jc.TokenFile = tokenFile
	err = s.e.editConfig(func(m map[string]json.RawMessage) error {
		b, err := json.Marshal(jc)
		m["jira"] = b
		return err
	})
	if err != nil {
		return "", fmt.Errorf("Jira answers as %s, but the config couldn't be saved: %w", who, err)
	}
	return "Jira answers as " + who + ". Saved: it takes effect when the orchestrator starts again.", nil
}

// Tickets takes repo's GitHub issues as tickets, or stops.
func (s *setup) Tickets(repo string, on bool) (string, error) {
	if _, err := repoconfig.Load(s.e.configDir, repo); err != nil {
		return "", err
	}
	err := s.e.editConfig(func(m map[string]json.RawMessage) error {
		var list []githubRepo
		if raw, ok := m["github"]; ok {
			if err := json.Unmarshal(raw, &list); err != nil {
				return fmt.Errorf("github: %w", err)
			}
		}
		list = slices.DeleteFunc(list, func(g githubRepo) bool { return g.Repo == repo })
		if on {
			list = append(list, githubRepo{Repo: repo})
		}
		if len(list) == 0 {
			delete(m, "github")
			return nil
		}
		b, err := json.Marshal(list)
		m["github"] = b
		return err
	})
	if err != nil {
		return "", err
	}
	if on {
		return repo + "'s issues are tickets once the orchestrator starts again.", nil
	}
	return repo + "'s issues stop being tickets once the orchestrator starts again.", nil
}

// editConfig changes the orchestrator config through change, on its JSON
// as it is, so every other key keeps its value. A result serve wouldn't
// take is refused, and the file left as it was.
func (e *env) editConfig(change func(map[string]json.RawMessage) error) error {
	b, err := os.ReadFile(e.orchPath)
	if err != nil {
		return err
	}
	m := map[string]json.RawMessage{}
	if err := json.Unmarshal(b, &m); err != nil {
		return fmt.Errorf("%s: %w", e.orchPath, err)
	}
	if err := change(m); err != nil {
		return err
	}
	out, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(e.orchPath), ".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	_, werr := f.Write(append(out, '\n'))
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
		return fmt.Errorf("not saved, since serve wouldn't take it: %w", err)
	}
	return os.Rename(tmp, e.orchPath)
}

// installedWait bounds asking GitHub for the App's repositories.
const installedWait = 30 * time.Second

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
	var installs struct {
		Installations []struct {
			ID int64 `json:"id"`
		} `json:"installations"`
	}
	if err := client.Do(ask, http.MethodGet, "/user/installations?per_page=100", nil, &installs); err != nil {
		return nil, fmt.Errorf("the App's installations: %w", err)
	}
	var out []page.Installed
	for _, in := range installs.Installations {
		for n := 1; n <= 10; n++ {
			var repos struct {
				Repositories []struct {
					FullName      string `json:"full_name"`
					SSHURL        string `json:"ssh_url"`
					DefaultBranch string `json:"default_branch"`
					Private       bool   `json:"private"`
				} `json:"repositories"`
			}
			path := fmt.Sprintf("/user/installations/%d/repositories?per_page=100&page=%d", in.ID, n)
			if err := client.Do(ask, http.MethodGet, path, nil, &repos); err != nil {
				return out, fmt.Errorf("the App's repositories: %w", err)
			}
			for _, r := range repos.Repositories {
				it := page.Installed{FullName: r.FullName, CloneURL: r.SSHURL, Base: r.DefaultBranch, Private: r.Private,
					Config: configured[strings.ToLower(r.FullName)]}
				if it.Config == "" {
					it.Starter = starter(r.FullName, r.SSHURL, r.DefaultBranch)
				}
				out = append(out, it)
			}
			if len(repos.Repositories) < 100 {
				break
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].FullName) < strings.ToLower(out[j].FullName) })
	return out, nil
}

var configName = regexp.MustCompile(`[^a-z0-9._-]+`)

// starter is a first repo config for a repository: its name, where it is,
// and a check to replace with what its CI runs.
func starter(fullName, cloneURL, base string) string {
	_, name, _ := strings.Cut(fullName, "/")
	name = strings.Trim(configName.ReplaceAllString(strings.ToLower(name), "-"), "-.")
	b, _ := json.MarshalIndent(map[string]any{
		"name": name, "clone_url": cloneURL, "base_branch": base,
		"setup":               []any{},
		"checks":              []any{map[string]any{"name": "test", "command": []string{"npm", "test"}}},
		"blocking_severities": []string{"critical", "major"},
	}, "", "  ")
	return string(b)
}

// Notify sends a test notification, as the orchestrator sends its own.
func (s *setup) Notify(ctx context.Context) (string, error) {
	if s.notifier == nil {
		return "", errors.New("notifications are off: they are for macOS, and the config's notify turns them off")
	}
	if err := s.notifier(ctx, notify.Notice{Subtitle: "A test from the setup page", Message: "Notices about the agent's work reach you here.", Group: "agy-sdlc-test"}); err != nil {
		return "", fmt.Errorf("the notification didn't go: %w", err)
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

// Restart stops serve for launchd to start again.
func (s *setup) Restart() (string, error) {
	s.restart()
	return "Restarting. launchd starts the orchestrator again within a minute, and this page comes back with it.", nil
}
