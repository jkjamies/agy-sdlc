package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/app"
	"github.com/jkjamies/agy-sdlc/internal/doctor"
	"github.com/jkjamies/agy-sdlc/internal/githubauth"
	"github.com/jkjamies/agy-sdlc/internal/launchd"
	"github.com/jkjamies/agy-sdlc/internal/notify"
	"github.com/jkjamies/agy-sdlc/internal/page"
	"github.com/jkjamies/agy-sdlc/internal/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/tickets"
)

// setupEnv is sharedEnv with an App config whose GitHub is api, an
// orchestrator config taking demo's issues, and a second repo config, other.
func setupEnv(t *testing.T, api string) (*env, *setup) {
	t.Helper()
	e, root := sharedEnv(t)
	appConfig := map[string]any{"client_id": "Iv1.test", "owner": "jkjamies", "login": filepath.Join(root, "login.json")}
	if api != "" {
		appConfig["api"], appConfig["web"] = api, api
	}
	b, _ := json.Marshal(appConfig)
	if err := os.WriteFile(e.appPath, b, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(e.orchPath, []byte(`{"github": [{"repo": "demo"}], "every": "5m", "approval": {"required": false}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	other := `{"name": "other", "clone_url": "git@github.com:jkjamies/Other.git", "base_branch": "main",
		"checks": [{"name": "test", "command": ["go", "test", "./..."]}], "blocking_severities": ["critical"], "reviewers": ["octocat"], "ignore_checks": ["e2e"], "sandbox_checks": true}`
	if err := os.WriteFile(filepath.Join(e.configDir, "other.json"), []byte(other), 0o600); err != nil {
		t.Fatal(err)
	}
	return e, &setup{e: e}
}

func saveLogin(t *testing.T, e *env, login string) {
	t.Helper()
	ac, err := e.appConfig()
	if err != nil {
		t.Fatal(err)
	}
	err = githubauth.Store{Path: ac.Login}.Save(githubauth.Tokens{Login: login, ID: 1, Access: "ghu_test",
		AccessExpires: time.Now().Add(8 * time.Hour), Refresh: "ghr_test", RefreshExpires: time.Now().Add(180 * 24 * time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
}

func readConfig(t *testing.T, e *env) map[string]any {
	t.Helper()
	b, err := os.ReadFile(e.orchPath)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestSetupStateIsReadFromTheFiles(t *testing.T) {
	e, s := setupEnv(t, "")
	if st := s.State(); st.GitHub.Login != "" || st.GitHub.Owner != "jkjamies" || st.GitHub.Problem != "" {
		t.Fatalf("before a login, GitHub = %+v", st.GitHub)
	}
	saveLogin(t, e, "jkjamies")
	st := s.State()
	if st.GitHub.Login != "jkjamies" || st.GitHub.Renews.IsZero() || st.GitHub.Lasts.IsZero() {
		t.Errorf("GitHub = %+v", st.GitHub)
	}
	if len(st.Repos) != 2 || st.Repos[0].Name != "demo" || !st.Repos[0].Tickets || st.Repos[1].Name != "other" || st.Repos[1].Tickets {
		t.Fatalf("repos = %+v", st.Repos)
	}
	if o := st.Repos[1]; o.Checks[0] != "test: go test ./..." || o.Reviewers[0] != "octocat" || len(o.IgnoreChecks) != 1 || o.Base != "main" || !o.Sandboxed || st.Repos[0].Sandboxed {
		t.Errorf("other = %+v", o)
	}
	if st.Notify || st.Restart || st.Problem != "" {
		t.Errorf("state = %+v", st)
	}
}

// boundFor is the header atlassian puts the host a request was bound for in.
const boundFor = "X-Bound-For"

// atlassian is a client that sends every request to srv, path and all,
// with the host it was bound for, such as Atlassian's gateway or a Jira
// site, in boundFor: so a test sees where each would have gone.
func atlassian(srv *httptest.Server) *http.Client {
	c := srv.Client()
	inner, to := c.Transport, srv.Listener.Addr().String()
	c.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		r = r.Clone(r.Context())
		r.Header.Set(boundFor, r.URL.Host)
		r.URL.Scheme, r.URL.Host, r.Host = "https", to, ""
		return inner.RoundTrip(r)
	})
	return c
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// withPath is r with another path, for a fake that serves under a prefix.
func withPath(r *http.Request, path string) *http.Request {
	r = r.Clone(r.Context())
	r.URL.Path = path
	return r
}

// jiraServer plays Jira's myself, for one token.
func jiraServer(t *testing.T) *httptest.Server {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, p, ok := r.BasicAuth(); !ok || u != "me@acme.com" || p != "good-token" || r.URL.Path != "/rest/api/3/myself" {
			http.Error(w, `{"errorMessages":["no"]}`, http.StatusUnauthorized)
			return
		}
		json.NewEncoder(w).Encode(map[string]string{"accountId": "a1", "displayName": "Ada"})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestJiraIsTestedThenSavedWithTheRestOfTheConfigKept(t *testing.T) {
	e, s := setupEnv(t, "")
	srv := jiraServer(t)
	s.e.jiraHTTP = srv.Client()
	form := func(token, projects string) page.JiraForm {
		return page.JiraForm{Site: srv.URL, Email: "me@acme.com", Token: token, Projects: projects}
	}
	ctx := context.Background()
	before, _ := os.ReadFile(e.orchPath)
	for name, f := range map[string]page.JiraForm{
		"a site over http":     {Site: "http://acme.atlassian.net", Email: "me@acme.com", Token: "good-token", Projects: "KW=demo"},
		"a site with a path":   {Site: srv.URL + "/x", Email: "me@acme.com", Token: "good-token", Projects: "KW=demo"},
		"no email":             {Site: srv.URL, Email: "me", Token: "good-token", Projects: "KW=demo"},
		"a project to nowhere": {Site: srv.URL, Email: "me@acme.com", Token: "good-token", Projects: "KW=missing"},
		"a bad project key":    {Site: srv.URL, Email: "me@acme.com", Token: "good-token", Projects: "k w=demo"},
		"no project":           {Site: srv.URL, Email: "me@acme.com", Token: "good-token", Projects: ""},
		"no token to keep":     {Site: srv.URL, Email: "me@acme.com", Token: "", Projects: "KW=demo"},
		"a token Jira refuses": {Site: srv.URL, Email: "me@acme.com", Token: "bad-token", Projects: "KW=demo"},
	} {
		if _, err := s.Jira(ctx, f, true); err == nil {
			t.Errorf("Jira with %s was taken", name)
		}
	}
	if after, _ := os.ReadFile(e.orchPath); string(after) != string(before) {
		t.Fatal("a refused Jira changed the config")
	}
	// A test alone saves nothing.
	said, err := s.Jira(ctx, (form("good-token", "kw=demo")), false)
	if err != nil || !strings.Contains(said, "Ada") {
		t.Fatalf("test = %q, %v", said, err)
	}
	if after, _ := os.ReadFile(e.orchPath); string(after) != string(before) {
		t.Fatal("a test changed the config")
	}
	token := filepath.Join(os.Getenv("HOME"), ".agy-sdlc", "secrets", "jira-token")
	if _, err := os.Stat(token); !os.IsNotExist(err) {
		t.Fatal("a test saved the token")
	}
	if said, err := s.Jira(ctx, (form("good-token", "KW=demo\nOT = other")), true); err != nil || !strings.Contains(said, "Saved") {
		t.Fatalf("save = %q, %v", said, err)
	}
	if info, err := os.Stat(token); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("the token file = %v, %v; want mode 600", info, err)
	}
	m := readConfig(t, e)
	jira := m["jira"].(map[string]any)
	if jira["base_url"] != srv.URL || jira["email"] != "me@acme.com" || jira["token_file"] != defaultJiraToken {
		t.Errorf("jira = %v", jira)
	}
	if p, _ := json.Marshal(jira["projects"]); string(p) != `{"KW":{"repos":["demo"]},"OT":{"repos":["other"]}}` {
		t.Errorf("projects = %s", p)
	}
	if m["every"] != "5m" || m["approval"] == nil || m["github"] == nil {
		t.Errorf("the rest of the config wasn't kept: %v", m)
	}
	if info, _ := os.Stat(e.orchPath); info.Mode().Perm() != 0o600 {
		t.Errorf("the config is mode %v", info.Mode().Perm())
	}
	// With no token entered, the one saved is kept, and tested.
	if _, err := s.Jira(ctx, (form("", "KW=other")), true); err != nil {
		t.Fatalf("a save keeping the token: %v", err)
	}
	if b, _ := os.ReadFile(token); strings.TrimSpace(string(b)) != "good-token" {
		t.Error("a save with no token entered changed the token")
	}
	if st := s.State(); !st.Jira.HasToken || st.Jira.Projects != "KW=other" || st.Jira.Site != srv.URL {
		t.Errorf("Jira's state after the save = %+v", st.Jira)
	}
	// A token with scopes is tested through the gateway, and the cloud ID
	// saved with the rest.
	const id = "0123abcd-0123-4567-89ab-0123456789ab"
	var mu sync.Mutex
	var asked []string
	gateway := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked = append(asked, r.Header.Get(boundFor)+r.URL.Path)
		mu.Unlock()
		srv.Config.Handler.ServeHTTP(w, withPath(r, strings.TrimPrefix(r.URL.Path, "/ex/jira/"+id)))
	}))
	t.Cleanup(gateway.Close)
	s.e.jiraHTTP = atlassian(gateway)
	// Another site, by its gateway: the token is entered again.
	f := form("good-token", "KW=demo")
	f.Site, f.CloudID = "https://acme.atlassian.net", strings.ToUpper(id)
	if _, err := s.Jira(ctx, f, true); err != nil {
		t.Fatalf("a save with a cloud ID: %v", err)
	}
	mu.Lock()
	if want := "api.atlassian.com/ex/jira/" + id + "/rest/api/3/myself"; !slices.Contains(asked, want) {
		t.Errorf("the test asked %q, not the gateway's %s", asked, want)
	}
	mu.Unlock()
	if jira := readConfig(t, e)["jira"].(map[string]any); jira["cloud_id"] != id || jira["base_url"] != "https://acme.atlassian.net" {
		t.Errorf("jira = %v", jira)
	}
	if st := s.State(); st.Jira.CloudID != id {
		t.Errorf("the cloud ID isn't shown: %+v", st.Jira)
	}
	f.CloudID = "not-an-id"
	if _, err := s.Jira(ctx, f, true); err == nil || !strings.Contains(err.Error(), "cloud ID") {
		t.Errorf("a bad cloud ID = %v", err)
	}
}

func TestTicketsTurnARepoIssuesOnAndOff(t *testing.T) {
	e, s := setupEnv(t, "")
	if _, err := s.Tickets("other", true); err != nil {
		t.Fatal(err)
	}
	m := readConfig(t, e)
	if g := m["github"].([]any); len(g) != 2 || m["every"] != "5m" {
		t.Fatalf("after taking other's issues, the config = %v", m)
	}
	// Stopping keeps the repo, off, so the issues it took go on to the end.
	if _, err := s.Tickets("other", false); err != nil {
		t.Fatal(err)
	}
	if c, _ := loadConfig(e.orchPath); len(c.GitHub) != 2 || c.GitHub[1].Repo != "other" || !c.GitHub[1].Off || c.GitHub[0].Off {
		t.Fatalf("after stopping, github = %+v", c.GitHub)
	}
	if st := s.State(); st.Repos[1].Name != "other" || st.Repos[1].Tickets {
		t.Errorf("an off repo shows as taking its issues: %+v", st.Repos[1])
	}
	// Taking them again turns it back on, in its place.
	if _, err := s.Tickets("other", true); err != nil {
		t.Fatal(err)
	}
	if c, _ := loadConfig(e.orchPath); len(c.GitHub) != 2 || c.GitHub[1].Off {
		t.Fatalf("after taking them again, github = %+v", c.GitHub)
	}
	// The last source can stop too: serve runs with none taking tickets.
	for _, repo := range []string{"demo", "other"} {
		if _, err := s.Tickets(repo, false); err != nil {
			t.Fatalf("stopping %s = %v", repo, err)
		}
	}
	if c, _ := loadConfig(e.orchPath); c.taking() || c.Every != "5m" {
		t.Fatalf("after stopping the last, the config = %+v", c)
	}
	// A repo whose config is gone has no issues that can go on, and goes.
	if err := os.Remove(filepath.Join(e.configDir, "other.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Tickets("other", false); err != nil {
		t.Fatal(err)
	}
	if c, _ := loadConfig(e.orchPath); len(c.GitHub) != 1 || c.GitHub[0].Repo != "demo" {
		t.Fatalf("after stopping a repo whose config is gone, github = %+v", c.GitHub)
	}
	if _, err := s.Tickets("missing", true); err == nil {
		t.Fatal("a repo with no config was taken")
	}
	if entries, _ := os.ReadDir(filepath.Dir(e.orchPath)); len(entries) == 0 {
		t.Fatal("the config's folder is empty")
	} else {
		for _, en := range entries {
			if strings.HasPrefix(en.Name(), ".tmp-") {
				t.Errorf("a temporary file was left: %s", en.Name())
			}
		}
	}
}

func TestALoginOnThePageIsSavedWhereLoginSavesIt(t *testing.T) {
	srv := loginServer(t)
	e, s := setupEnv(t, srv.URL)
	// A login under way ends with the test, as Close ends one when serve
	// stops.
	defer s.Close()
	if st := s.Login(); st.Status != "none" {
		t.Fatalf("before a login, Login() = %+v", st)
	}
	if err := s.StartLogin(context.Background()); err != nil {
		t.Fatal(err)
	}
	if st := s.Login(); st.Status != "waiting" || st.Code != "WDJB-MJHT" || st.URL != "https://github.com/login/device" {
		t.Fatalf("a login under way = %+v", st)
	}
	deadline := time.Now().Add(10 * time.Second)
	for s.Login().Status == "waiting" && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if st := s.Login(); st.Status != "done" || st.Login != "jkjamies" {
		t.Fatalf("the login ended as %+v", st)
	}
	ac, _ := e.appConfig()
	if info, err := os.Stat(ac.Login); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("the login file = %v, %v", info, err)
	}
	if st := s.State(); st.GitHub.Login != "jkjamies" {
		t.Errorf("after the login, GitHub = %+v", st.GitHub)
	}
}

func TestANewLoginTakesTheOldOnesPlace(t *testing.T) {
	// GitHub that never sees the code entered, so a login waits until
	// replaced.
	var mu sync.Mutex
	codes := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login/device/code":
			mu.Lock()
			codes++
			n := codes
			mu.Unlock()
			json.NewEncoder(w).Encode(map[string]any{"device_code": "dev", "user_code": []string{"", "AAAA-1111", "BBBB-2222"}[n],
				"verification_uri": "https://github.com/login/device", "expires_in": 900, "interval": 1})
		default:
			json.NewEncoder(w).Encode(map[string]any{"error": "authorization_pending"})
		}
	}))
	t.Cleanup(srv.Close)
	_, s := setupEnv(t, srv.URL)
	// A login under way ends with the test, as Close ends one when serve
	// stops.
	defer s.Close()
	if err := s.StartLogin(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := s.StartLogin(context.Background()); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	if st := s.Login(); st.Status != "waiting" || st.Code != "BBBB-2222" {
		t.Fatalf("after a second login, Login() = %+v; want the second, still waiting", st)
	}
	// serve stopping, which calls Close, ends the login under way.
	s.Close()
	deadline := time.Now().Add(5 * time.Second)
	for s.Login().Status == "waiting" && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if st := s.Login(); st.Status != "failed" {
		t.Errorf("a login whose serve stopped = %+v", st)
	}
	// And none starts after: a page's request still on its way finds serve
	// stopped.
	if err := s.StartLogin(context.Background()); !errors.Is(err, errStopping) {
		t.Errorf("StartLogin() after Close = %v; want it refused", err)
	}
}

func TestTheAppsRepositoriesAreMatchedToTheirConfigs(t *testing.T) {
	var api *httptest.Server
	api = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer ghu_test" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/user/installations":
			json.NewEncoder(w).Encode(map[string]any{"installations": []map[string]any{{"id": 7}}})
		case "/user/installations/7/repositories":
			json.NewEncoder(w).Encode(map[string]any{"repositories": []map[string]any{
				{"full_name": "jkjamies/Other", "ssh_url": "git@github.com:jkjamies/Other.git", "default_branch": "main", "private": true},
				{"full_name": "jkjamies/New.Thing", "ssh_url": "git@github.com:jkjamies/New.Thing.git", "default_branch": "trunk"},
				// Another owner's repository named as a config already is.
				{"full_name": "org-b/Other", "ssh_url": "git@github.com:org-b/Other.git", "default_branch": "main"},
				{"full_name": "jkjamies/_.private", "ssh_url": "git@github.com:jkjamies/_.private.git", "default_branch": "main"},
			}})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(api.Close)
	e, s := setupEnv(t, api.URL)
	saveLogin(t, e, "jkjamies")
	repos, err := s.Installed(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(repos) != 4 || repos[1].FullName != "jkjamies/New.Thing" || repos[2].Config != "other" || !repos[2].Private {
		t.Fatalf("repos = %+v", repos)
	}
	// Another owner's repository of the same name isn't the one configured.
	for _, r := range repos {
		if (r.Config != "") != (r.FullName == "jkjamies/Other") {
			t.Errorf("%s is matched to %q", r.FullName, r.Config)
		}
	}
	// Someone else's login is no way to list the owner's.
	saveLogin(t, e, "someone-else")
	if _, err := s.Installed(context.Background()); err == nil {
		t.Error("the App's repositories were listed with another's login")
	}
}

func TestATestNotificationGoesAsTheOrchestratorsDo(t *testing.T) {
	_, s := setupEnv(t, "")
	if _, err := s.Notify(context.Background()); err == nil {
		t.Fatal("a notification went with notifications off")
	}
	var got notify.Notice
	s.notifier = func(_ context.Context, n notify.Notice) error { got = n; return nil }
	if said, err := s.Notify(context.Background()); err != nil || !strings.Contains(said, "Sent") || got.Message == "" {
		t.Fatalf("Notify() = %q, %v, %+v", said, err, got)
	}
	s.notifier = func(context.Context, notify.Notice) error { return errors.New("osascript failed") }
	if _, err := s.Notify(context.Background()); err == nil || !strings.Contains(err.Error(), "osascript") {
		t.Fatalf("a failed notification = %v", err)
	}
}

func TestDoctorAndRestartOnThePage(t *testing.T) {
	_, s := setupEnv(t, "")
	checks := s.Doctor(context.Background())
	found := false
	for _, c := range checks {
		found = found || c.Name == "orchestrator config"
	}
	if !found {
		t.Fatalf("the page's checks leave out the config: %+v", checks)
	}
	if p := s.page(); p.Restart != nil {
		t.Fatal("a restart is offered with nothing to start the orchestrator again")
	}
	restarted := 0
	s.restart = func() { restarted++ }
	if _, err := s.page().Restart(); err != nil || restarted != 1 {
		t.Fatalf("restart = %v, %d", err, restarted)
	}
}

func TestTheSavedJiraTokenGoesToItsOwnSiteAlone(t *testing.T) {
	e, s := setupEnv(t, "")
	srv := jiraServer(t)
	s.e.jiraHTTP = srv.Client()
	ctx := context.Background()
	if _, err := s.Jira(ctx, page.JiraForm{Site: srv.URL, Email: "me@acme.com", Token: "good-token", Projects: "KW=demo"}, true); err != nil {
		t.Fatal(err)
	}
	// Another site, or another email, with the token left blank, gets
	// nothing: not the saved token, nor a request.
	var mu sync.Mutex
	asked := 0
	other := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked++
		mu.Unlock()
		json.NewEncoder(w).Encode(map[string]string{"accountId": "m", "displayName": "Mallory"})
	}))
	t.Cleanup(other.Close)
	s.e.jiraHTTP = other.Client()
	for _, f := range []page.JiraForm{
		{Site: other.URL, Email: "me@acme.com", Projects: "KW=demo"},
		{Site: srv.URL, Email: "mallory@evil.example", Projects: "KW=demo"},
	} {
		if _, err := s.Jira(ctx, f, false); err == nil || !strings.Contains(err.Error(), "enter the API token") {
			t.Errorf("Jira at %s for %s with the token blank = %v", f.Site, f.Email, err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if asked != 0 {
		t.Fatalf("another site was asked %d times with the saved token", asked)
	}
	// The site is kept as https and its host alone, however typed.
	s.e.jiraHTTP = srv.Client()
	if _, err := s.Jira(ctx, page.JiraForm{Site: strings.Replace(srv.URL, "https", "HTTPS", 1) + "/", Email: "me@acme.com", Projects: "KW=demo"}, true); err != nil {
		t.Fatalf("a site typed in capitals: %v", err)
	}
	if jira := readConfig(t, e)["jira"].(map[string]any); jira["base_url"] != srv.URL {
		t.Errorf("the site was kept as %q", jira["base_url"])
	}
}

func TestNothingPairsOneSavesSiteWithTheNextOnesToken(t *testing.T) {
	e, s := setupEnv(t, "")
	// Two sites, each noting the tokens it is sent.
	var mu sync.Mutex
	sent := map[string][]string{}
	site := func() *httptest.Server {
		var srv *httptest.Server
		srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, token, _ := r.BasicAuth()
			mu.Lock()
			sent[srv.URL] = append(sent[srv.URL], token)
			mu.Unlock()
			json.NewEncoder(w).Encode(map[string]string{"accountId": "a1", "displayName": "Ada"})
		}))
		t.Cleanup(srv.Close)
		return srv
	}
	first, next := site(), site()
	s.e.jiraHTTP = first.Client() // trusts both: httptest serves one certificate
	ctx := context.Background()
	if _, err := s.Jira(ctx, page.JiraForm{Site: first.URL, Email: "me@acme.com", Token: "old-token", Projects: "KW=demo"}, true); err != nil {
		t.Fatal(err)
	}
	build := sources(e.orchPath, config{}, app.Config{}, func(string) (repoconfig.Config, error) { return repoconfig.Config{}, nil })
	// A save of the next site, caught between writing its token and
	// switching the config: whatever reads the two meanwhile waits for it.
	var wg sync.WaitGroup
	var srcs []tickets.Source
	err := e.editConfig(func(m map[string]json.RawMessage) error {
		b, err := json.Marshal(jiraConfig{BaseURL: next.URL, Email: "me@acme.com", TokenFile: defaultJiraToken, Projects: map[string]tickets.Project{"KW": {Repos: []string{"demo"}}}})
		m["jira"] = b
		return err
	}, func() error {
		if err := writePrivate(app.ExpandHome(defaultJiraToken), "new-token\n"); err != nil {
			return err
		}
		wg.Add(3)
		go func() {
			defer wg.Done()
			s.Jira(ctx, page.JiraForm{Site: first.URL, Email: "me@acme.com", Projects: "KW=demo"}, false)
		}()
		go func() { defer wg.Done(); e.jiraCheck(ctx) }()
		go func() { defer wg.Done(); srcs, _ = build(ctx) }()
		time.Sleep(100 * time.Millisecond)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	mu.Lock()
	defer mu.Unlock()
	if slices.Contains(sent[first.URL], "new-token") {
		t.Fatalf("the first site was sent the next one's token: %q", sent[first.URL])
	}
	if j, ok := srcs[0].(*tickets.Jira); !ok || j.BaseURL != next.URL || j.Auth != "Basic "+base64.StdEncoding.EncodeToString([]byte("me@acme.com:new-token")) {
		t.Fatalf("the sources read meanwhile = %#v", srcs)
	}
}

func TestATokenIsWrittenOnlyWithAConfigServeTakes(t *testing.T) {
	e, s := setupEnv(t, "")
	srv := jiraServer(t)
	s.e.jiraHTTP = srv.Client()
	// A config that was already one serve wouldn't take.
	if err := os.WriteFile(e.orchPath, []byte(`{"github": [{"repo": "demo"}], "webhooks": {"listen": "8080"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := s.Jira(context.Background(), page.JiraForm{Site: srv.URL, Email: "me@acme.com", Token: "good-token", Projects: "KW=demo"}, true)
	if err == nil || !strings.Contains(err.Error(), "nothing was saved") || strings.Contains(err.Error(), ".tmp-") {
		t.Fatalf("a save onto a broken config = %v", err)
	}
	if _, err := os.Stat(filepath.Join(os.Getenv("HOME"), ".agy-sdlc", "secrets", "jira-token")); !os.IsNotExist(err) {
		t.Fatalf("the token was written though the config wasn't: %v", err)
	}
}

func TestConcurrentSavesAllLand(t *testing.T) {
	e, s := setupEnv(t, "")
	var names []string
	for i := 0; i < 10; i++ {
		name := fmt.Sprintf("repo-%d", i)
		names = append(names, name)
		cfg := `{"name": "` + name + `", "clone_url": "git@github.com:o/` + name + `.git", "base_branch": "main",
			"checks": [{"name": "t", "command": ["true"]}], "blocking_severities": ["critical"]}`
		if err := os.WriteFile(filepath.Join(e.configDir, name+".json"), []byte(cfg), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var wg sync.WaitGroup
	for _, name := range names {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := s.Tickets(name, true); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if g := readConfig(t, e)["github"].([]any); len(g) != 11 {
		t.Fatalf("after 10 saves at once, github = %v; want every one", g)
	}
}

func TestALoginThatIsntTheOwnersIsRefused(t *testing.T) {
	srv := loginServer(t)
	e, s := setupEnv(t, srv.URL)
	ac, _ := e.appConfig()
	// The App config names someone else as the owner.
	b, _ := os.ReadFile(e.appPath)
	if err := os.WriteFile(e.appPath, []byte(strings.Replace(string(b), `"jkjamies"`, `"someone"`, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	// A login under way ends with the test, as Close ends one when serve
	// stops.
	defer s.Close()
	if err := s.StartLogin(context.Background()); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for s.Login().Status == "waiting" && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if st := s.Login(); st.Status != "failed" || !strings.Contains(st.Problem, "acts only as") {
		t.Fatalf("a login that isn't the owner's = %+v", st)
	}
	if _, err := os.Stat(ac.Login); !os.IsNotExist(err) {
		t.Fatalf("a login that isn't the owner's was saved: %v", err)
	}
}

func TestTicketsStopForAMissingConfigAndStartForGitHubAlone(t *testing.T) {
	e, s := setupEnv(t, "")
	if err := os.WriteFile(e.orchPath, []byte(`{"github": [{"repo": "demo"}, {"repo": "ghost"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	st := s.State()
	var ghost *page.RepoState
	for i := range st.Repos {
		if st.Repos[i].Name == "ghost" {
			ghost = &st.Repos[i]
		}
	}
	if ghost == nil || !ghost.Tickets || ghost.Problem == "" {
		t.Fatalf("a repo with no config is not listed to stop: %+v", st.Repos)
	}
	if _, err := s.Tickets("ghost", false); err != nil {
		t.Fatalf("stopping a repo with no config: %v", err)
	}
	if g := readConfig(t, e)["github"].([]any); len(g) != 1 {
		t.Errorf("github = %v", g)
	}
	// demo's clone URL is a path, not GitHub: its issues can't be tickets.
	if err := os.WriteFile(e.orchPath, []byte(`{"jira": {"base_url": "https://x.atlassian.net", "email": "e", "token_file": "t", "projects": {"KW": {"repos": ["other"]}}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Tickets("demo", true); err == nil || !strings.Contains(err.Error(), "not a github.com repo") {
		t.Fatalf("taking a non-GitHub repo's issues = %v", err)
	}
	for _, bad := range []string{"../x", "", "A"} {
		if _, err := s.Tickets(bad, false); err == nil {
			t.Errorf("Tickets(%q) was taken", bad)
		}
	}
}

func TestEditingTheConfigKeepsItsLinkAndCopesWithNull(t *testing.T) {
	e, s := setupEnv(t, "")
	// A config kept in a dotfiles folder, and linked into place.
	target := filepath.Join(t.TempDir(), "orchestrator.json")
	if err := os.Rename(e.orchPath, target); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, e.orchPath); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Tickets("other", true); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(e.orchPath); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the config's link was replaced: %v, %v", fi, err)
	}
	if b, _ := os.ReadFile(target); !strings.Contains(string(b), `"other"`) {
		t.Fatalf("the linked config wasn't changed:\n%s", b)
	}
	// A config of null is taken as an empty one, not a crash.
	if err := os.WriteFile(target, []byte("null"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Tickets("other", true); err != nil {
		t.Fatalf("a change to a null config = %v", err)
	}
	if b, _ := os.ReadFile(target); !strings.Contains(string(b), `"other"`) {
		t.Fatalf("after a change to a null config:\n%s", b)
	}
}

func TestRestartWaitsForConfigsServeWouldTake(t *testing.T) {
	e, s := setupEnv(t, "")
	restarted := 0
	s.restart = func() { restarted++ }
	if err := os.WriteFile(e.orchPath, []byte(`{"github": `), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Restart(); err == nil || restarted != 0 {
		t.Fatalf("a restart onto a broken config = %v, %d restarts", err, restarted)
	}
}

// servePage runs serve for e, with the page, and gives the page's link and
// the code serve ends with.
func servePage(t *testing.T, e *env) (string, <-chan int) {
	t.Helper()
	args := []string{"--orchestrator", e.orchPath, "--app", e.appPath, "--config", e.configDir, "--state", e.stateRoot,
		"--outputs", e.outputs, "--queue", e.queueDir, "--page", "127.0.0.1:0"}
	done := make(chan int, 1)
	go func() {
		code, err := serveCmd(args)
		if err != nil {
			t.Error(err)
		}
		done <- code
	}()
	for deadline := time.Now().Add(10 * time.Second); ; {
		link, err := readSecret(filepath.Join(e.stateRoot, pageURLFile))
		if err == nil {
			return link, done
		}
		if time.Now().After(deadline) {
			t.Fatalf("the page never came up: %v", err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// postPage posts one of the page's actions, as its own form does, and
// waits for serve to end.
func postPage(t *testing.T, link, action string, done <-chan int) int {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, link+action, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Origin", strings.TrimSuffix(link, link[strings.Index(link[len("http://"):], "/")+len("http://"):]))
	resp, err := (&http.Client{Transport: &http.Transport{Proxy: nil}}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST %s = %d", action, resp.StatusCode)
	}
	select {
	case code := <-done:
		return code
	case <-time.After(10 * time.Second):
		t.Fatalf("serve went on after %s", action)
		return 0
	}
}

func TestARestartOnThePageEndsServeForLaunchdToStartAgain(t *testing.T) {
	t.Setenv("XPC_SERVICE_NAME", jobLabel)
	e, _ := setupEnv(t, "")
	link, done := servePage(t, e)
	if code := postPage(t, link, "setup/restart", done); code != restartCode {
		t.Fatalf("serve ended with %d; launchd starts it again only on a code other than 0, and the page says restart", code)
	}
	if _, err := os.Stat(filepath.Join(e.stateRoot, pageURLFile)); !os.IsNotExist(err) {
		t.Errorf("the page's link outlived the restart: %v", err)
	}
}

func TestAStopOnThePageEndsServeAndKeepsItFromStartingAtLogin(t *testing.T) {
	t.Setenv("XPC_SERVICE_NAME", jobLabel)
	e, _ := setupEnv(t, "")
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	job := launchd.Path(home, jobLabel)
	if err := os.MkdirAll(filepath.Dir(job), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(job, []byte("<plist/>"), 0o600); err != nil {
		t.Fatal(err)
	}
	link, done := servePage(t, e)
	if code := postPage(t, link, "setup/stop", done); code != 0 {
		t.Fatalf("serve ended with %d; launchd starts it again on any code but 0", code)
	}
	if _, err := os.Lstat(job); !os.IsNotExist(err) {
		t.Errorf("launchd's file for the job outlived the stop, so it would start at the next login: %v", err)
	}
	if _, err := os.Stat(filepath.Join(e.stateRoot, pageURLFile)); !os.IsNotExist(err) {
		t.Errorf("the page's link outlived the stop: %v", err)
	}
}

func TestServesExitCodeSaysHowItEnded(t *testing.T) {
	boom := errors.New("the queue failed 10 times in a row")
	for _, c := range []struct {
		err, cause error
		code       int
		fails      bool
	}{
		{nil, context.Canceled, 0, false},     // Ctrl-C, SIGTERM
		{nil, errRestart, restartCode, false}, // for launchd to start again
		{nil, errStop, 0, false},              // for launchd to leave stopped
		{boom, errStop, 0, false},             // still: the owner asked
		{boom, context.Canceled, 1, true},     // a failure says so
		{boom, errRestart, 1, true},           // and launchd starts it again anyway
	} {
		code, err := ended(c.err, c.cause)
		if code != c.code || (err != nil) != c.fails {
			t.Errorf("ended(%v, %v) = %d, %v; want %d", c.err, c.cause, code, err, c.code)
		}
	}
}

func TestStopRemovesLaunchdsFileBeforeItStops(t *testing.T) {
	_, s := setupEnv(t, "")
	stops := 0
	s.stop = func() { stops++ }
	// Not under launchd: serve ends, as Ctrl-C ends it.
	if said, err := s.page().Stop(); err != nil || stops != 1 || !strings.Contains(said, "serve starts it again") {
		t.Fatalf("a stop in a terminal = %q, %v, %d stops", said, err, stops)
	}
	// Under launchd: the job's file goes, so it doesn't start at login.
	s.job = filepath.Join(t.TempDir(), jobLabel+".plist")
	if err := os.WriteFile(s.job, []byte("<plist/>"), 0o600); err != nil {
		t.Fatal(err)
	}
	if said, err := s.Stop(); err != nil || stops != 2 || !strings.Contains(said, "won't start at login") {
		t.Fatalf("a stop under launchd = %q, %v, %d stops", said, err, stops)
	}
	if _, err := os.Lstat(s.job); !os.IsNotExist(err) {
		t.Fatalf("the job's file is still there: %v", err)
	}
	// One already gone is no trouble.
	if _, err := s.Stop(); err != nil || stops != 3 {
		t.Fatalf("a stop with the file gone = %v, %d stops", err, stops)
	}
	// One that can't go, or can't be found, keeps it running, to say so.
	if err := os.MkdirAll(filepath.Join(s.job, "inside"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Stop(); err == nil || stops != 3 || !strings.Contains(err.Error(), "next login") {
		t.Fatalf("a stop whose file stays = %v, %d stops", err, stops)
	}
	s.job = launchd.Path("", jobLabel)
	if _, err := s.Stop(); err == nil || stops != 3 || !strings.Contains(err.Error(), "agy-orchestrator stop") {
		t.Fatalf("a stop with no home folder = %v, %d stops", err, stops)
	}
}

// fakeAtlassian plays a Jira site that names its cloud ID, and the gateway
// that serves it under that ID, for one token, through atlassian: each
// request is noted as the host it was bound for, its path, and whether it
// carried a credential.
type fakeAtlassian struct {
	mu      sync.Mutex
	site    string // the host the site answers on
	cloudID string // what the site names as its own; "" for no answer
	asked   []string
}

func (f *fakeAtlassian) start(t *testing.T) *httptest.Server {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := r.Header.Get(boundFor)
		_, token, auth := r.BasicAuth()
		f.mu.Lock()
		f.asked = append(f.asked, fmt.Sprintf("%s%s auth=%v", host, r.URL.Path, auth))
		f.mu.Unlock()
		switch {
		case host == f.site && r.URL.Path == "/_edge/tenant_info" && f.cloudID != "":
			json.NewEncoder(w).Encode(map[string]string{"cloudId": f.cloudID})
		case host == "api.atlassian.com" && strings.HasSuffix(r.URL.Path, "/rest/api/3/myself") && token == "good-token":
			json.NewEncoder(w).Encode(map[string]string{"accountId": "a1", "displayName": "Ada"})
		default:
			http.Error(w, `{"errorMessages":["no"]}`, http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func (f *fakeAtlassian) requests() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.asked)
}

func TestTheCloudIDIsTheSitesOwnAndBindsTheSavedToken(t *testing.T) {
	const id, other = "0123abcd-0123-4567-89ab-0123456789ab", "fedcba98-7654-4321-8765-0123456789ab"
	e, s := setupEnv(t, "")
	f := &fakeAtlassian{site: "acme.atlassian.net", cloudID: id}
	s.e.jiraHTTP = atlassian(f.start(t))
	ctx := context.Background()
	form := page.JiraForm{Site: "https://acme.atlassian.net", Email: "me@acme.com", Token: "good-token", Projects: "KW=demo", CloudID: id}
	if _, err := s.Jira(ctx, form, true); err != nil {
		t.Fatal(err)
	}
	// The site was asked for its cloud ID with no credential, and then the
	// gateway, under that ID, with the token.
	want := []string{"acme.atlassian.net/_edge/tenant_info auth=false", "api.atlassian.com/ex/jira/" + id + "/rest/api/3/myself auth=true"}
	if got := f.requests(); !slices.Equal(got, want) {
		t.Fatalf("asked %q, want %q", got, want)
	}
	// The saved token is bound to the cloud ID too: another one, or none,
	// with the token left blank, sends nothing anywhere.
	for _, cloud := range []string{other, ""} {
		blank := form
		blank.Token, blank.CloudID = "", cloud
		if _, err := s.Jira(ctx, blank, false); err == nil || !strings.Contains(err.Error(), "enter the API token") {
			t.Errorf("a blank token with cloud ID %q = %v", cloud, err)
		}
	}
	// A cloud ID that isn't one is refused before anything is asked.
	bad := form
	bad.CloudID = "../../x"
	for _, save := range []bool{false, true} {
		if _, err := s.Jira(ctx, bad, save); err == nil || !strings.Contains(err.Error(), "cloud ID") {
			t.Errorf("a bad cloud ID, save %v = %v", save, err)
		}
	}
	if got := f.requests(); len(got) != 2 {
		t.Fatalf("asked %q; a blank token or a bad cloud ID asked something", got)
	}
	// So is another site's cloud ID: the site says whose it is before the
	// token goes anywhere.
	wrong := form
	wrong.CloudID = other
	if _, err := s.Jira(ctx, wrong, true); err == nil || !strings.Contains(err.Error(), "another site's") {
		t.Errorf("another site's cloud ID = %v", err)
	}
	if got := f.requests(); len(got) != 3 || got[2] != "acme.atlassian.net/_edge/tenant_info auth=false" {
		t.Fatalf("asked %q; nothing but the site's own question since the save", got)
	}
	if jira := readConfig(t, e)["jira"].(map[string]any); jira["cloud_id"] != id {
		t.Errorf("jira = %v", jira)
	}
	// A site that can't say is trusted as the passes trust it, and the
	// answer says so.
	f.cloudID = ""
	if said, err := s.Jira(ctx, form, false); err != nil || !strings.Contains(said, "couldn't say the cloud ID is its own") {
		t.Errorf("a site that can't say = %q, %v", said, err)
	}
	// A refused token says what to check.
	refused := form
	refused.Token = "bad-token"
	if _, err := s.Jira(ctx, refused, false); err == nil || !strings.Contains(err.Error(), "scopes") {
		t.Errorf("a refused token = %v", err)
	}
}

func TestDoctorAsksJiraAsThePassesDo(t *testing.T) {
	const id, other = "0123abcd-0123-4567-89ab-0123456789ab", "fedcba98-7654-4321-8765-0123456789ab"
	e, _ := setupEnv(t, "")
	token := filepath.Join(t.TempDir(), "jira-token")
	if err := os.WriteFile(token, []byte("good-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	write := func(cloud string) {
		b, _ := json.Marshal(map[string]any{"jira": jiraConfig{BaseURL: "https://acme.atlassian.net", Email: "me@acme.com", TokenFile: token,
			Projects: map[string]tickets.Project{"KW": {Repos: []string{"demo"}}}, CloudID: cloud}})
		if err := os.WriteFile(e.orchPath, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	f := &fakeAtlassian{site: "acme.atlassian.net", cloudID: id}
	e.jiraHTTP = atlassian(f.start(t))
	write(id)
	ctx := context.Background()
	if r := e.jiraCheck(ctx); r.Status != doctor.OK || r.Detail != "https://acme.atlassian.net, as Ada" {
		t.Fatalf("jiraCheck() = %+v", r)
	}
	if got := f.requests(); len(got) != 2 || got[1] != "api.atlassian.com/ex/jira/"+id+"/rest/api/3/myself auth=true" {
		t.Fatalf("asked %q", got)
	}
	// Another site's cloud ID fails before the token goes anywhere.
	write(other)
	if r := e.jiraCheck(ctx); r.Status != doctor.Fail || !strings.Contains(r.Detail, "another site's") {
		t.Fatalf("jiraCheck() with another site's cloud ID = %+v", r)
	}
	if got := f.requests(); len(got) != 3 {
		t.Fatalf("asked %q; the token went somewhere", got)
	}
	// A site that can't say warns.
	write(id)
	f.cloudID = ""
	if r := e.jiraCheck(ctx); r.Status != doctor.Warn {
		t.Fatalf("jiraCheck() where the site can't say = %+v", r)
	}
	// Without a cloud ID a refusal says a token with scopes needs one.
	write("")
	if r := e.jiraCheck(ctx); r.Status != doctor.Fail || !strings.Contains(r.Fix, "cloud ID") {
		t.Fatalf("jiraCheck() without a cloud ID = %+v", r)
	}
}

func TestThePagesProjectsTakeSeveralReposAndWriteThemBack(t *testing.T) {
	e, s := setupEnv(t, "")
	srv := jiraServer(t)
	s.e.jiraHTTP = srv.Client()
	ctx := context.Background()
	form := func(projects string) page.JiraForm {
		return page.JiraForm{Site: srv.URL, Email: "me@acme.com", Token: "good-token", Projects: projects}
	}
	for name, projects := range map[string]string{
		"a component with no repos line":        "MOB/Android=demo",
		"a component to a repo it doesn't name": "MOB=demo\nMOB/iOS=other",
		"two lines naming a project's repos":    "MOB=demo\nMOB=other",
		"a component with no name":              "MOB=demo\nMOB/=demo",
		"a component mapped to two repos":       "MOB=demo,other\nMOB/Android=demo,other",
		"a repo with no config, among several":  "MOB=demo,missing",
	} {
		if _, err := s.Jira(ctx, form(projects), true); err == nil {
			t.Errorf("%s: the form took %q", name, projects)
		}
	}
	lines := "KW=demo\nMOB=demo,other\nMOB/Android=demo\nMOB/Back End=other"
	if said, err := s.Jira(ctx, form("mob = demo, other\nmob/Android=demo\nMOB/Back End = other\nKW=demo"), true); err != nil || !strings.Contains(said, "Saved") {
		t.Fatalf("save = %q, %v", said, err)
	}
	m := readConfig(t, e)
	p := m["jira"].(map[string]any)["projects"].(map[string]any)
	if kw, _ := json.Marshal(p["KW"]); string(kw) != `{"repos":["demo"]}` {
		t.Errorf("KW = %s; a project of one repo is an object like any other", kw)
	}
	if mob, _ := json.Marshal(p["MOB"]); string(mob) != `{"components":{"Android":"demo","Back End":"other"},"repos":["demo","other"]}` {
		t.Errorf("MOB = %s", mob)
	}
	st := s.State()
	if st.Jira.Projects != lines {
		t.Errorf("the page writes the projects back as\n%s\nwant\n%s", st.Jira.Projects, lines)
	}
	for _, r := range st.Repos {
		if r.Name == "demo" && !slices.Equal(r.Jira, []string{"KW", "MOB"}) || r.Name == "other" && !slices.Equal(r.Jira, []string{"MOB"}) {
			t.Errorf("repo %s takes the tickets of %q", r.Name, r.Jira)
		}
	}
	// What the page writes back, it reads the same.
	again, err := parseProjects(st.Jira.Projects)
	if err != nil || projectLines(again) != lines {
		t.Fatalf("parseProjects(projectLines()) = %+v, %v", again, err)
	}
}
