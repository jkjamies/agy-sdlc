package main

import (
	"context"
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

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/doctor"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/notify"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/page"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
	"github.com/jkjamies/agy-sdlc/internal/platform/app"
)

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
	// A repo that isn't reachable and holds no settings goes.
	if err := os.WriteFile(e.orchPath, []byte(`{"github": [{"repo": "demo", "off": true}, {"repo": "other", "off": true}], "every": "5m"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Tickets("other", false); err != nil {
		t.Fatal(err)
	}
	if c, _ := loadConfig(e.orchPath); len(c.GitHub) != 1 || c.GitHub[0].Repo != "demo" {
		t.Fatalf("after stopping an unreachable repo, github = %+v", c.GitHub)
	}
	if _, err := s.Tickets("missing", true); err == nil {
		t.Fatal("a repo with no installation was taken")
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

func TestTheAppsRepositoriesAreDiscoveredInSetupState(t *testing.T) {
	api := fakeRepos(t, map[string][]string{
		"jkjamies/Other":     {"go.mod"},
		"jkjamies/New.Thing": {"go.mod"},
		"org-b/Other":        {"go.mod"},
	}, nil)
	e, s := setupEnv(t, api.URL)
	saveLogin(t, e, "jkjamies")
	if err := e.syncRepos(context.Background()); err != nil {
		t.Fatal(err)
	}
	st := s.State()
	var names []string
	for _, r := range st.Repos {
		names = append(names, r.Name)
	}
	if !slices.Contains(names, "other") || !slices.Contains(names, "new-thing") || !slices.Contains(names, "org-b-other") {
		t.Fatalf("repos = %q", names)
	}
}

func TestConcurrentSavesAllLand(t *testing.T) {
	raw := map[string][]string{}
	var names []string
	for i := 0; i < 10; i++ {
		name := fmt.Sprintf("repo-%d", i)
		names = append(names, name)
		raw["jkjamies/"+name] = []string{"go.mod"}
	}
	srv := fakeRepos(t, raw, nil)
	e, s := setupEnv(t, srv.URL)
	saveLogin(t, e, "jkjamies")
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
	if g := readConfig(t, e)["github"].([]any); len(g) != 12 {
		t.Fatalf("after 10 saves at once, github = %v; want every one", g)
	}
}

func TestTicketsStopForAMissingConfigAndStartForGitHubAlone(t *testing.T) {
	e, s := setupEnv(t, "")
	if err := os.WriteFile(e.orchPath, []byte(`{"github": [{"repo": "demo", "clone_url": "`+filepath.Join(t.TempDir(), "missing.git")+`", "base_branch": "main", "checks": [{"name": "t", "command": ["true"]}]}, {"repo": "ghost"}]}`), 0o600); err != nil {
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
	if err := os.WriteFile(e.orchPath, []byte(`{"github": [{"repo": "demo", "account": "jkjamies-app", "off": true, "clone_url": "`+filepath.Join(t.TempDir(), "missing.git")+`", "base_branch": "main", "checks": [{"name": "t", "command": ["true"]}]}], "jira": {"base_url": "https://x.atlassian.net", "email": "e", "token_file": "t", "projects": ["KW"]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Tickets("demo", true); err == nil || !strings.Contains(err.Error(), "not a supported GitHub repo") {
		t.Fatalf("taking a non-GitHub repo's issues = %v", err)
	}
	for _, bad := range []string{"../x", "", "A"} {
		if _, err := s.Tickets(bad, false); err == nil {
			t.Errorf("Tickets(%q) was taken", bad)
		}
	}
}

func TestEditingTheConfigKeepsItsLinkAndCopesWithNull(t *testing.T) {
	srv := fakeRepos(t, map[string][]string{"jkjamies/Other": {"go.mod"}}, nil)
	e, s := setupEnv(t, srv.URL)
	saveLogin(t, e, "jkjamies")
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

func TestThePagesProjectsAndRepoSettingsWriteAndReadBack(t *testing.T) {
	e, s := setupEnv(t, "")
	srv := jiraServer(t)
	s.e.jiraHTTP = srv.Client()
	ctx := context.Background()
	form := func(projects string) page.JiraForm {
		return page.JiraForm{Site: srv.URL, Email: "me@acme.com", Token: "good-token", Projects: projects}
	}
	for name, projects := range map[string]string{
		"a project mapped to a repo": "APP=demo",
		"a component line":           "APP/Web=demo",
		"a bad project key":          "a p p",
		"a project listed twice":     "APP\nAPP",
	} {
		if _, err := s.Jira(ctx, form(projects), true); err == nil {
			t.Errorf("%s: the form took %q", name, projects)
		}
	}
	lines := "KW\nAPP"
	if said, err := s.Jira(ctx, form("kw, app\n"), true); err != nil || !strings.Contains(said, "Saved") {
		t.Fatalf("save = %q, %v", said, err)
	}
	m := readConfig(t, e)
	if p, _ := json.Marshal(m["jira"].(map[string]any)["projects"]); string(p) != `["KW","APP"]` {
		t.Errorf("projects = %s", p)
	}
	st := s.State()
	if st.Jira.Projects != lines {
		t.Errorf("the page writes the projects back as\n%s\nwant\n%s", st.Jira.Projects, lines)
	}
	// What the page writes back, it reads the same.
	again, err := parseProjects(st.Jira.Projects)
	if err != nil || projectLines(again) != lines {
		t.Fatalf("parseProjects(projectLines()) = %+v, %v", again, err)
	}
	// And each repo's base branch and model override can be updated on the page.
	rf := page.RepoForm{
		Repo:  "other",
		Base:  "develop",
		Model: "gemini-4-argon",
	}
	if said, err := s.Repo(rf); err != nil || !strings.Contains(said, "Saved") {
		t.Fatalf("s.Repo = %q, %v", said, err)
	}
	cfg, err := e.loadRepo("other")
	if err != nil || cfg.BaseBranch != "develop" || cfg.Model != "gemini-4-argon" {
		t.Fatalf("loadRepo(other) after s.Repo = %+v, %v", cfg, err)
	}
}

func TestSetupStateDoesNoNetworkCalls(t *testing.T) {
	api := fakeRepos(t, map[string][]string{
		"jkjamies/Other": {"go.mod"},
	}, nil)
	e, s := setupEnv(t, api.URL)
	saveLogin(t, e, "jkjamies")
	srv := jiraServer(t)
	s.e.jiraHTTP = srv.Client()
	ctx := context.Background()

	// Saving Jira with no projects selected yet succeeds, discovers projects,
	// and doctor reports a warning rather than a failure.
	if said, err := s.Jira(ctx, page.JiraForm{Site: srv.URL, Email: "me@acme.com", Token: "good-token"}, true); err != nil || !strings.Contains(said, "Saved") {
		t.Fatalf("s.Jira(empty projects) = %q, %v", said, err)
	}
	if r := e.jiraCheck(ctx); r.Status != doctor.Warn || !strings.Contains(r.Detail, "no projects selected") {
		t.Fatalf("jiraCheck() with no projects = %+v", r)
	}
	if err := e.syncRepos(ctx); err != nil {
		t.Fatalf("syncRepos() = %v", err)
	}
	if err := e.syncJiraProjects(ctx); err != nil {
		t.Fatalf("syncJiraProjects() = %v", err)
	}

	// Shut down both servers and install a transport that fails on any network call.
	api.Close()
	srv.Close()
	s.e.jiraHTTP = &http.Client{
		Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
			t.Fatalf("unexpected network call during State(): %s %s", r.Method, r.URL)
			return nil, errors.New("unexpected network call")
		}),
	}

	st := s.State()
	wantProjects := []tickets.JiraProject{
		{Key: "APP", Name: "Example App"},
		{Key: "KW", Name: "KodalityWasm"},
		{Key: "OT", Name: "Other"},
		{Key: "PROJ", Name: "Example Project"},
	}
	if !slices.Equal(st.Jira.Discovered, wantProjects) {
		t.Fatalf("State().Jira.Discovered = %+v, want %+v", st.Jira.Discovered, wantProjects)
	}

	// Clear the in-memory cache to verify State() also loads the persisted list from disk without network calls.
	jiraProjectsMu.Lock()
	delete(jiraProjectsCache, filepath.Clean(e.orchPath))
	jiraProjectsMu.Unlock()
	stDisk := s.State()
	if !slices.Equal(stDisk.Jira.Discovered, wantProjects) {
		t.Fatalf("State().Jira.Discovered from disk = %+v, want %+v", stDisk.Jira.Discovered, wantProjects)
	}
}

func TestTeamsSavesTestsAndTogglesFromThePageAndCLI(t *testing.T) {
	const validURL = "https://default.environment.api.powerplatform.com:443/powerautomate/automations/direct/workflows/abc/triggers/manual/paths/invoke?sig=secret-sig"
	e, s := setupEnv(t, "")
	var posts []string
	hc := &http.Client{
		Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
			posts = append(posts, r.URL.Host+r.URL.Path)
			rec := httptest.NewRecorder()
			rec.WriteHeader(http.StatusAccepted)
			return rec.Result(), nil
		}),
	}
	e.jiraHTTP = hc
	testJiraHTTP = hc
	t.Cleanup(func() { testJiraHTTP = nil })
	ctx := context.Background()

	// Before any Teams setup, doctor says not set up and state has no webhook.
	if r := e.teamsCheck(); r.Status != doctor.OK || r.Detail != "not set up" {
		t.Fatalf("teamsCheck before setup = %+v", r)
	}
	if st := s.State(); st.Teams.HasWebhook || st.Teams.Off {
		t.Fatalf("Teams state before setup = %+v", st.Teams)
	}
	if _, err := e.teamsOn(true); err == nil {
		t.Fatal("teamsOn(true) before setup succeeded")
	}
	if _, err := s.Teams(ctx, "", false); err == nil {
		t.Fatal("s.Teams(empty before setup) succeeded")
	}
	if _, err := s.Teams(ctx, "http://insecure.example/hook", false); err == nil {
		t.Fatal("s.Teams(http URL) succeeded")
	}

	// Test and save from the page.
	if said, err := s.Teams(ctx, validURL, false); err != nil || !strings.Contains(said, "Posted a test card") {
		t.Fatalf("s.Teams(test) = %q, %v", said, err)
	}
	if said, err := s.Teams(ctx, validURL, true); err != nil || !strings.Contains(said, "Saved") {
		t.Fatalf("s.Teams(save) = %q, %v", said, err)
	}
	if secrets, err := e.configSecrets(); err != nil || !slices.Contains(secrets, app.ExpandHome(defaultTeamsWebhook)) {
		t.Fatalf("configSecrets = %v, %v", secrets, err)
	}
	st := s.State()
	if !st.Teams.HasWebhook || st.Teams.Off {
		t.Fatalf("Teams state after save = %+v", st.Teams)
	}
	if r := e.teamsCheck(); r.Status != doctor.OK || strings.Contains(r.Detail, "(off)") {
		t.Fatalf("teamsCheck after save = %+v", r)
	}

	// Subsequent test with empty form reads the saved webhook file; a save
	// with empty form keeps the saved webhook file.
	if said, err := s.Teams(ctx, "", false); err != nil || !strings.Contains(said, "Posted a test card") {
		t.Fatalf("s.Teams(saved URL test) = %q, %v", said, err)
	}
	if said, err := s.Teams(ctx, "", true); err != nil || !strings.Contains(said, "Saved") {
		t.Fatalf("s.Teams(saved URL save) = %q, %v", said, err)
	}

	// liveTeams posts threads and replies while enabled, and is a no-op when disabled.
	lt := teamsPoster(e.orchPath, config{}, hc)
	if err := lt.PostThread(ctx, notify.TeamsThread{Key: "KW-42", Title: "Fix login", Repo: "demo", State: "queued"}); err != nil {
		t.Fatalf("liveTeams.PostThread = %v", err)
	}
	if err := lt.PostReply(ctx, notify.TeamsReply{Key: "KW-42", State: "opened", Reason: "Opened PR #1"}); err != nil {
		t.Fatalf("liveTeams.PostReply = %v", err)
	}
	if _, err := s.TeamsOn(false); err != nil {
		t.Fatalf("s.TeamsOn(false) = %v", err)
	}
	if st := s.State(); !st.Teams.HasWebhook || !st.Teams.Off {
		t.Fatalf("Teams state when off = %+v", st.Teams)
	}
	if r := e.teamsCheck(); r.Status != doctor.OK || !strings.Contains(r.Detail, "(off)") {
		t.Fatalf("teamsCheck when off = %+v", r)
	}
	beforePosts := len(posts)
	if err := lt.PostThread(ctx, notify.TeamsThread{Key: "KW-42", Title: "Fix login", Repo: "demo", State: "queued"}); err != nil {
		t.Fatalf("liveTeams.PostThread when off = %v", err)
	}
	if err := lt.PostReply(ctx, notify.TeamsReply{Key: "KW-42", State: "opened", Reason: "Opened PR #1"}); err != nil {
		t.Fatalf("liveTeams.PostReply when off = %v", err)
	}
	if len(posts) != beforePosts {
		t.Fatalf("posts while off = %d; want %d", len(posts), beforePosts)
	}

	// CLI subcommands: teams on, teams off, teams test, teams set.
	feedStdin := func(s string) {
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		w.WriteString(s)
		w.Close()
		stdin = r
	}
	t.Cleanup(func() { stdin = os.Stdin })
	if code, err := teamsCmd(append([]string{"on"}, cliFlags(e)...)); code != 0 || err != nil {
		t.Fatalf("teamsCmd(on) = %d, %v", code, err)
	}
	if code, err := teamsCmd(append([]string{"off"}, cliFlags(e)...)); code != 0 || err != nil {
		t.Fatalf("teamsCmd(off) = %d, %v", code, err)
	}
	feedStdin(validURL + "\n")
	if code, err := teamsCmd(append([]string{"test"}, cliFlags(e)...)); code != 0 || err != nil {
		t.Fatalf("teamsCmd(test) = %d, %v", code, err)
	}
	feedStdin(validURL + "\n")
	if code, err := teamsCmd(append([]string{"set"}, cliFlags(e)...)); code != 0 || err != nil {
		t.Fatalf("teamsCmd(set) = %d, %v", code, err)
	}
	if code, err := teamsCmd(append([]string{"bogus"}, cliFlags(e)...)); code != 1 || err == nil {
		t.Fatal("teamsCmd(bogus) succeeded")
	}
	if code, err := teamsCmd(append([]string{"on", "extra"}, cliFlags(e)...)); code != 1 || err == nil {
		t.Fatal("teamsCmd(on extra) succeeded")
	}
	if code, err := teamsCmd(append([]string{"set", "extra"}, cliFlags(e)...)); code != 1 || err == nil {
		t.Fatal("teamsCmd(set extra) succeeded")
	}

	// Orchestrator config edit refuses changing teams.webhook_file outside teams set.
	f, err := e.file("orchestrator", "")
	if err != nil {
		t.Fatalf("e.file(orchestrator) = %v", err)
	}
	raw, err := f.Read()
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Replace(raw); err != nil {
		t.Fatalf("f.Replace(unchanged teams config) = %v", err)
	}
	if err := f.Replace([]byte(strings.Replace(string(raw), defaultTeamsWebhook, "~/other-webhook", 1))); err == nil || !strings.Contains(err.Error(), "teams set") {
		t.Fatalf("f.Replace(changed webhook_file) = %v", err)
	}

	// Notifications toggle on the page and CLI.
	if _, err := s.NotifyOn(true); err != nil {
		t.Fatalf("s.NotifyOn(true) = %v", err)
	}
	if !s.State().Notify {
		t.Fatal("State().Notify after NotifyOn(true) = false")
	}
	if _, err := s.NotifyOn(false); err != nil {
		t.Fatalf("s.NotifyOn(false) = %v", err)
	}
	if s.State().Notify {
		t.Fatal("State().Notify after NotifyOn(false) = true")
	}
	if ln := liveNotifier(e.orchPath, config{}); ln != nil {
		if err := ln(ctx, notify.Notice{Subtitle: "s", Message: "m"}); err != nil {
			t.Fatalf("liveNotifier when off = %v", err)
		}
	}
	if code, err := notifyCmd(append([]string{"on"}, cliFlags(e)...)); code != 0 || err != nil {
		t.Fatalf("notifyCmd(on) = %d, %v", code, err)
	}
	if code, err := notifyCmd(append([]string{"off"}, cliFlags(e)...)); code != 0 || err != nil {
		t.Fatalf("notifyCmd(off) = %d, %v", code, err)
	}
	if code, err := notifyCmd(append([]string{"on", "extra"}, cliFlags(e)...)); code != 1 || err == nil {
		t.Fatal("notifyCmd(on extra) succeeded")
	}

	// Doctor catches a bad or missing webhook file.
	secretPath := app.ExpandHome(defaultTeamsWebhook)
	if err := os.WriteFile(secretPath, []byte("http://bad\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := e.teamsCheck(); r.Status != doctor.Fail {
		t.Fatalf("teamsCheck with bad URL = %+v", r)
	}
	if err := os.Remove(secretPath); err != nil {
		t.Fatal(err)
	}
	if r := e.teamsCheck(); r.Status != doctor.Fail {
		t.Fatalf("teamsCheck with missing file = %+v", r)
	}
}

func TestStarringARepoSavesItAndAsksGitHubNothing(t *testing.T) {
	e, s := setupEnv(t, "http://127.0.0.1:1")
	if said, err := s.Star("other", true); err != nil || !strings.Contains(said, "Starred other") {
		t.Fatalf("Star(other) = %q, %v", said, err)
	}
	if g, _ := e.findGitHubRepo("other"); !g.Starred {
		t.Fatalf("other isn't starred in the config: %+v", g)
	}
	st := s.State()
	i := slices.IndexFunc(st.Repos, func(r page.RepoState) bool { return r.Name == "other" })
	if i < 0 || !st.Repos[i].Starred {
		t.Fatalf("State() doesn't show other starred: %+v", st.Repos)
	}
	if _, err := s.Star("other", false); err != nil {
		t.Fatal(err)
	}
	if g, _ := e.findGitHubRepo("other"); g.Starred {
		t.Fatalf("other is still starred: %+v", g)
	}
	if _, err := s.Star("ghost", true); err == nil || !strings.Contains(err.Error(), "isn't in the orchestrator config") {
		t.Fatalf("Star(ghost) = %v; want a refusal", err)
	}
	if _, err := s.Star("../x", true); err == nil {
		t.Fatal("Star(../x) was taken")
	}
}
