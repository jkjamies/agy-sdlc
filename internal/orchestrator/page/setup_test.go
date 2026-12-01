package page

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
)

type setupFake struct {
	stars        []string
	inferred     []string
	state        SetupState
	login        LoginState
	started      int
	jira         []JiraForm
	jiraPreview  map[string][2][]tickets.JiraProject
	saved        []bool
	tickets      []string
	reviews      []string // repo+ or repo-, CodeRabbit turned on or off
	repos        []RepoForm
	agents       []AgentModelForm
	hydrators    []HydratorForm
	hydratorMCP  [][]string
	hydratorSync int
	listed       []AgyModel
	notified     int
	apps         []AppForm
	file         FileView
	edits        []string
	agy          int
	jiraOn       []bool
	teams        []string
	teamsSaved   []bool
	teamsOn      []bool
	notifyOn     []bool
	schedules    []ScheduleForm
	scheduleOn   []string
	scheduleRuns []string
	scheduleRem  []string
	doctors      int
	checks       []Check
	restarts     int
	stops        int
	err          error
}

func (f *fixture) withSetup(s *setupFake, restart bool) {
	f.page.Setup = &Setup{
		State:      func() SetupState { return s.state },
		StartLogin: func(context.Context) error { s.started++; return s.err },
		Login:      func() LoginState { return s.login },
		Jira: func(_ context.Context, j JiraForm, save bool) (string, error) {
			s.jira, s.saved = append(s.jira, j), append(s.saved, save)
			return "Jira answers as Ada.", s.err
		},
		JiraPreview: func(id, _ string) (discovered, manual []tickets.JiraProject, ok bool) {
			pair, ok := s.jiraPreview[id]
			return pair[0], pair[1], ok
		},
		Tickets: func(repo string, on bool) (string, error) {
			s.tickets = append(s.tickets, repo+map[bool]string{true: "+", false: "-"}[on])
			for i := range s.state.Repos {
				if s.state.Repos[i].Name == repo {
					s.state.Repos[i].Tickets = on
				}
			}
			return "done", s.err
		},
		CodeRabbit: func(repo string, on bool) (string, error) {
			s.reviews = append(s.reviews, repo+map[bool]string{true: "+", false: "-"}[on])
			for i := range s.state.Repos {
				if s.state.Repos[i].Name == repo {
					s.state.Repos[i].CodeRabbitOff = !on
				}
			}
			return "done", s.err
		},
		Star: func(repo string, on bool) (string, error) {
			s.stars = append(s.stars, repo+map[bool]string{true: "+", false: "-"}[on])
			for i := range s.state.Repos {
				if s.state.Repos[i].Name == repo {
					s.state.Repos[i].Starred = on
				}
			}
			return "done", s.err
		},
		Repo: func(f RepoForm) (string, error) {
			s.repos = append(s.repos, f)
			return "Saved repo.", s.err
		},
		Infer: func(_ context.Context, repo string) (string, error) {
			s.inferred = append(s.inferred, repo)
			return "Inferred " + repo + "'s toolchain (vet, test).", s.err
		},
		AgentModel: func(f AgentModelForm) (string, error) {
			s.agents = append(s.agents, f)
			return "Saved how models are chosen.", s.err
		},
		Hydrator: func(f HydratorForm) (string, error) {
			s.hydrators = append(s.hydrators, f)
			return "Saved context hydrator settings.", s.err
		},
		HydratorMCP: func(tools []string) (string, error) {
			s.hydratorMCP = append(s.hydratorMCP, tools)
			return "Saved hydrator MCP tools.", s.err
		},
		HydratorMCPSync: func(context.Context) (string, error) {
			s.hydratorSync++
			return "Synced MCP tools.", s.err
		},
		AgyModels: func(context.Context) ([]AgyModel, error) { return s.listed, s.err },
		App: func(_ context.Context, f AppForm) (string, error) {
			s.apps = append(s.apps, f)
			return "Saved the App config.", s.err
		},
		File: func(kind, name string) (FileView, error) {
			v := s.file
			v.Kind, v.Name = kind, name
			return v, nil
		},
		SaveFile: func(kind, name, content string) (string, error) {
			s.edits = append(s.edits, kind+" "+name+": "+content)
			return "Saved it.", s.err
		},
		AgyRules: func() (string, error) { s.agy++; return "Added them.", s.err },
		JiraOn:   func(on bool) (string, error) { s.jiraOn = append(s.jiraOn, on); return "Done.", s.err },
		Teams: func(_ context.Context, webhookURL string, save bool) (string, error) {
			s.teams, s.teamsSaved = append(s.teams, webhookURL), append(s.teamsSaved, save)
			return "Posted a test card to Teams.", s.err
		},
		TeamsOn: func(on bool) (string, error) { s.teamsOn = append(s.teamsOn, on); return "Done.", s.err },
		ScheduleSet: func(f ScheduleForm) (string, error) {
			s.schedules = append(s.schedules, f)
			return "Saved schedule.", s.err
		},
		ScheduleOn: func(id string, on bool) (string, error) {
			s.scheduleOn = append(s.scheduleOn, id+map[bool]string{true: "+", false: "-"}[on])
			return "Done.", s.err
		},
		ScheduleRun: func(_ context.Context, id string) (string, error) {
			s.scheduleRuns = append(s.scheduleRuns, id)
			return "Queued.", s.err
		},
		ScheduleRemove: func(id string) (string, error) {
			s.scheduleRem = append(s.scheduleRem, id)
			return "Removed.", s.err
		},
		Notify:   func(context.Context) (string, error) { s.notified++; return "Sent.", s.err },
		NotifyOn: func(on bool) (string, error) { s.notifyOn = append(s.notifyOn, on); return "Done.", s.err },
		Doctor:   func(context.Context) []Check { s.doctors++; return s.checks },
		Stop:     func() (string, error) { s.stops++; return "Stopped.", s.err },
	}
	if restart {
		f.page.Setup.Restart = func() (string, error) { s.restarts++; return "Restarting.", nil }
	}
}

func TestTheSetupPageShowsHowSetupStands(t *testing.T) {
	t.Parallel()
	f := newFixture()
	s := &setupFake{state: SetupState{
		GitHub: GitHubState{Login: "someone-else", Owner: "jkjamies", NotOwner: true, Renews: now.Add(time.Hour), Lasts: now.Add(30 * 24 * time.Hour)},
		Jira: JiraState{
			Site:       "https://acme.atlassian.net",
			Email:      "me@acme.com",
			Projects:   "KW",
			Discovered: []tickets.JiraProject{{Key: "PROJ", Name: "Example Project"}, {Key: "KW", Name: "KodalityWasm"}},
			HasToken:   true,
		},
		Repos: []RepoState{{Name: "kodalitywasm", CloneURL: "git@github.com:jkjamies/KodalityWasm.git", Base: "main",
			Checks: []string{"test: npm test"}, Reviewers: []string{"<b>someone</b>"},
			IgnoreChecks: []string{"e2e", "<i>flaky</i>"}, Tickets: true}},
		Notify: true, Restart: true,
	}}
	f.withSetup(s, true)
	body := f.get(t, "/"+testKey+"/setup").Body.String()
	for _, want := range []string{
		"Logged in as <b>someone-else</b>", "names jkjamies as the owner",
		`value="https://acme.atlassian.net"`, `value="me@acme.com"`,
		`id="jira-project-PROJ" name="projects" type="checkbox" role="switch" value="PROJ"`, "— Example Project",
		`id="jira-project-KW" name="projects" type="checkbox" role="switch" value="KW" checked`, "— KodalityWasm",
		"saved</span> kept for this site, email and cloud ID",
		"test: npm test", "&lt;b&gt;someone&lt;/b&gt;", "&lt;i&gt;flaky&lt;/i&gt;", "Stop taking its GitHub issues", "takes its GitHub issues",
		`action="/` + testKey + `/setup/repo"`, "<summary>Its settings</summary>",
		`action="/` + testKey + `/setup/infer"`, `form="repo-infer-kodalitywasm"`, "Infer toolchain",
		`action="/` + testKey + `/setup/notify"`, `action="/` + testKey + `/setup/doctor"`, `action="/` + testKey + `/setup/restart"`,
		`action="/` + testKey + `/setup/stop"`, "keeps the orchestrator from starting at login",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the setup page lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, `type="password" value`) || strings.Contains(body, `http-equiv="refresh"`) {
		t.Error("the setup page echoes a token, or refreshes itself and loses what is typed")
	}
	// Without launchd, nothing would start it again: no restart offered.
	f.withSetup(s, false)
	s.state.Restart = false
	if body := f.get(t, "/"+testKey+"/setup").Body.String(); strings.Contains(body, "/setup/restart") || !strings.Contains(body, "/setup/stop") {
		t.Error("a restart is offered where nothing would start the orchestrator again, or no stop")
	}
	if w := f.post(t, "/"+testKey+"/setup/restart", nil, nil); w.Code != http.StatusConflict || s.restarts != 0 {
		t.Errorf("POST restart without launchd = %d, %d restarts", w.Code, s.restarts)
	}
	// And the work page leads to setup.
	if !strings.Contains(f.get(t, "/"+testKey+"/").Body.String(), `href="/`+testKey+`/setup"`) {
		t.Error("the work page doesn't lead to setup")
	}
}

func TestALoginShowsItsCodeAndFollowsItself(t *testing.T) {
	t.Parallel()
	f := newFixture()
	s := &setupFake{}
	f.withSetup(s, false)
	w := f.post(t, "/"+testKey+"/setup/login", nil, nil)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/"+testKey+"/setup/login" || s.started != 1 {
		t.Fatalf("POST login = %d, %q, started %d", w.Code, w.Header().Get("Location"), s.started)
	}
	s.login = LoginState{Status: "waiting", Code: "WDJB-MJHT", URL: "https://github.com/login/device", Expires: now.Add(15 * time.Minute)}
	body := f.get(t, "/"+testKey+"/setup/login").Body.String()
	for _, want := range []string{"WDJB-MJHT", `href="https://github.com/login/device" rel="noreferrer noopener"`, `<meta http-equiv="refresh" content="3">`, "Enter only a code this page shows you"} {
		if !strings.Contains(body, want) {
			t.Errorf("a login under way lacks %q:\n%s", want, body)
		}
	}
	s.login = LoginState{Status: "done", Login: "jkjamies"}
	if body := f.get(t, "/"+testKey+"/setup/login").Body.String(); !strings.Contains(body, "Logged in as <b>jkjamies</b>") || strings.Contains(body, `http-equiv="refresh"`) {
		t.Errorf("a finished login:\n%s", body)
	}
	s.login = LoginState{Status: "failed", Problem: "<i>expired</i>"}
	if body := f.get(t, "/"+testKey+"/setup/login").Body.String(); !strings.Contains(body, "&lt;i&gt;expired&lt;/i&gt;") || !strings.Contains(body, "Start again") {
		t.Errorf("a failed login:\n%s", body)
	}
	// A login GitHub won't start is said.
	s.err = errors.New("GitHub didn't start a login: 503")
	if w := f.post(t, "/"+testKey+"/setup/login", nil, nil); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "503") {
		t.Errorf("a login that didn't start = %d:\n%s", w.Code, w.Body)
	}
}

func TestSetupsActionsAreTheOnesThePageAsks(t *testing.T) {
	t.Parallel()
	f := newFixture()
	s := &setupFake{checks: []Check{{Status: "fail", Name: "agy", Detail: "not on PATH", Fix: "install <it>"}}}
	f.withSetup(s, true)
	const id = "0123abcd-0123-4567-89ab-0123456789ab"
	form := url.Values{"site": {"https://acme.atlassian.net"}, "email": {"me@acme.com"}, "token": {"secret"}, "projects": {"PROJ", "KW"},
		"cloud_id": {id}, "do": {"save"}}
	// A save leads back to setup, saying how it went.
	w := f.post(t, "/"+testKey+"/setup/jira", form, nil)
	if w.Code != http.StatusSeeOther || len(s.jira) != 1 || !s.saved[0] || s.jira[0].Token != "secret" || s.jira[0].CloudID != id || s.jira[0].Projects != "PROJ\nKW" {
		t.Fatalf("POST jira = %d, %+v %v", w.Code, s.jira, s.saved)
	}
	if back := w.Header().Get("Location"); !strings.HasPrefix(back, "/"+testKey+"/setup?said=") {
		t.Errorf("a save leads to %q", back)
	} else if body := f.get(t, back).Body.String(); !strings.Contains(body, "Jira answers as Ada.") {
		t.Errorf("setup doesn't say how the save went:\n%s", body)
	}
	// A test shows setup again with what was typed, but the token.
	form.Set("do", "test")
	form.Set("site", "https://typed.atlassian.net")
	w = f.post(t, "/"+testKey+"/setup/jira", form, nil)
	tested := w.Body.String()
	kept := strings.Contains(tested, `value="https://typed.atlassian.net"`) && strings.Contains(tested, `value="`+id+`"`)
	if s.saved[1] || w.Code != http.StatusOK || !kept || !strings.Contains(tested, "Jira answers as Ada.") || strings.Contains(tested, "secret") {
		t.Errorf("a test = %d, saved %v:\n%s", w.Code, s.saved, w.Body)
	}
	// A token pasted into the cloud ID's box by mistake isn't shown back.
	const pasted = "ATATT3xFfGF0PastedTokenNotACloudId"
	form.Set("cloud_id", pasted)
	w = f.post(t, "/"+testKey+"/setup/jira", form, nil)
	if strings.Contains(w.Body.String(), pasted) {
		t.Errorf("setup shows back what was typed as a cloud ID that isn't one:\n%s", w.Body)
	}
	form.Set("cloud_id", id)
	if w := f.post(t, "/"+testKey+"/setup/tickets", url.Values{"repo": {"kodalitywasm"}, "on": {"1"}}, nil); w.Code != http.StatusSeeOther || s.tickets[0] != "kodalitywasm+" {
		t.Errorf("POST tickets = %d, %q", w.Code, s.tickets)
	}
	if w := f.post(t, "/"+testKey+"/setup/notify", nil, nil); w.Code != http.StatusSeeOther || s.notified != 1 {
		t.Errorf("POST notify = %d, %d", w.Code, s.notified)
	}
	w = f.post(t, "/"+testKey+"/setup/doctor", nil, nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "install &lt;it&gt;") || !strings.Contains(w.Body.String(), `class="state fail"`) {
		t.Errorf("POST doctor = %d:\n%s", w.Code, w.Body)
	}
	// A restart's answer leads nowhere: the page comes back at a new link.
	w = f.post(t, "/"+testKey+"/setup/restart", nil, nil)
	if w.Code != http.StatusOK || s.restarts != 1 || strings.Contains(w.Body.String(), "href=") || strings.Contains(w.Body.String(), `http-equiv="refresh"`) {
		t.Errorf("POST restart = %d, %d:\n%s", w.Code, s.restarts, w.Body)
	}
	// Nor does a stop's, with the page gone.
	w = f.post(t, "/"+testKey+"/setup/stop", nil, nil)
	if w.Code != http.StatusOK || s.stops != 1 || !strings.Contains(w.Body.String(), "Stopped.") || strings.Contains(w.Body.String(), "href=") || strings.Contains(w.Body.String(), `http-equiv="refresh"`) {
		t.Errorf("POST stop = %d, %d:\n%s", w.Code, s.stops, w.Body)
	}
	s.err = errors.New("not stopped, since it would start again at the next login")
	if w := f.post(t, "/"+testKey+"/setup/stop", nil, nil); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "not stopped") || !strings.Contains(w.Body.String(), "Restart or stop") {
		t.Errorf("a refused stop = %d, shown on setup:\n%s", w.Code, w.Body)
	}
	s.err = errors.New("Jira didn't take them: 401")
	w = f.post(t, "/"+testKey+"/setup/jira", form, nil)
	if refused := w.Body.String(); w.Code != http.StatusConflict || strings.Contains(refused, "secret") || !strings.Contains(refused, `value="https://typed.atlassian.net"`) {
		t.Errorf("a refused Jira = %d, keeping what was typed but never the token:\n%s", w.Code, w.Body)
	}
	// The guards hold here as everywhere.
	before := s.notified
	for name, headers := range map[string]map[string]string{"another origin": {"Origin": "https://evil.example"}, "a cross-site request": {"Sec-Fetch-Site": "cross-site"}} {
		if w := f.post(t, "/"+testKey+"/setup/notify", nil, headers); w.Code != http.StatusForbidden {
			t.Errorf("POST notify from %s = %d", name, w.Code)
		}
	}
	for _, path := range []string{"login", "jira", "tickets", "notify", "doctor", "restart", "stop"} {
		if w := f.get(t, "/"+testKey+"/setup/"+path); path != "login" && w.Code != http.StatusMethodNotAllowed {
			t.Errorf("GET setup/%s = %d", path, w.Code)
		}
	}
	if w := f.post(t, "/"+testKey+"/setup/jira", url.Values{"token": {strings.Repeat("x", 20000)}}, nil); w.Code != http.StatusBadRequest {
		t.Errorf("a big setup form = %d", w.Code)
	}
	if w := f.post(t, "/nope/setup/notify", nil, nil); w.Code != http.StatusNotFound || s.notified != before {
		t.Errorf("POST without the key = %d", w.Code)
	}
}

func TestAPageWithoutSetupHasNone(t *testing.T) {
	t.Parallel()
	f := newFixture()
	if w := f.get(t, "/"+testKey+"/setup"); w.Code != http.StatusNotFound {
		t.Errorf("GET setup without one = %d", w.Code)
	}
	if strings.Contains(f.get(t, "/"+testKey+"/").Body.String(), "/setup") {
		t.Error("the work page leads to a setup that isn't there")
	}
}

func TestASlowCheckGetsItsAnswerPastTheServersLimit(t *testing.T) {
	t.Parallel()
	f := newFixture()
	s := &setupFake{}
	f.withSetup(s, false)
	f.page.Setup.Wait = 5 * time.Second
	f.page.Setup.Doctor = func(context.Context) []Check {
		time.Sleep(300 * time.Millisecond)
		return []Check{{Status: "ok", Name: "slow"}}
	}
	srv := httptest.NewUnstartedServer(f.page)
	srv.Config.WriteTimeout = 100 * time.Millisecond
	srv.Start()
	t.Cleanup(srv.Close)
	f.page.Addr = strings.TrimPrefix(srv.URL, "http://")
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/"+testKey+"/setup/doctor", nil)
	req.Header.Set("Origin", srv.URL)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("doctor's answer was cut off: %v", err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil || !strings.Contains(string(b), "slow") {
		t.Fatalf("doctor's answer = %q, %v", b, err)
	}
}

func TestASavedJiraTokenShowsAsSavedWithAWayToReplaceIt(t *testing.T) {
	t.Parallel()
	for _, saved := range []bool{true, false} {
		f := newFixture()
		s := &setupFake{}
		f.withSetup(s, true)
		s.state.Jira = JiraState{Site: "https://acme.atlassian.net", Email: "me@acme.com", Projects: "KW", HasToken: saved}
		body := f.get(t, "/"+testKey+"/setup").Body.String()
		replace := strings.Contains(body, "<summary>Replace the token</summary>")
		if replace != saved || strings.Contains(body, "saved</span> kept for this site") != saved || !strings.Contains(body, `id="jira-token" name="token" type="password"`) {
			t.Errorf("with a token saved %v, setup shows replace %v:\n%s", saved, replace, body)
		}
	}
}

func TestARefusedSetupActionShowsOnSetupItself(t *testing.T) {
	t.Parallel()
	f := newFixture()
	s := &setupFake{err: errors.New("the notification didn't go: terminal-notifier timed out")}
	s.state.Notify = true
	f.withSetup(s, true)
	w := f.post(t, "/"+testKey+"/setup/notify", nil, nil)
	body := w.Body.String()
	explained := strings.Contains(body, `class="banner problem"`) && strings.Contains(body, "terminal-notifier timed out")
	if w.Code != http.StatusConflict || !explained || !strings.Contains(body, "Send a test notification") {
		t.Errorf("a failed test notification = %d; want setup itself, with the reason in a banner:\n%s", w.Code, body)
	}
}

func TestTheAppFormTheEditorAndAgysRules(t *testing.T) {
	t.Parallel()
	f := newFixture()
	s := &setupFake{
		state: SetupState{GitHub: GitHubState{Owner: "jkjamies", ClientID: "Iv23li<x>", CommitAuthor: "owner", MaxRounds: 12},
			Repos: []RepoState{{Name: "kodalitywasm", Limits: "5 check fixes · 10 reviews (minor ≥ 2)", MaxCheckFixes: "4", MaxReviews: "11", MinorThreshold: "3", MaxTokens: "9000000", MaxDuration: "4h0m0s", SpendTokens: "90000000", SpendReviews: "70"}},
			Agy:   AgyState{Settings: "/h/.gemini/antigravity-cli/settings.json", Missing: []string{"write_file(/h/.agy-sdlc/work/)"}}},
		file: FileView{Title: "The orchestrator config", Path: "/h/.agy-sdlc/orchestrator.json", Content: `{"github": "</textarea><script>x</script>"}`},
	}
	f.withSetup(s, false)
	key := "/" + testKey + "/"
	body := f.get(t, key+"setup").Body.String()
	for _, want := range []string{`value="Iv23li&lt;x&gt;"`, `<option value="owner" selected>`, `id="app-rounds" name="max_rounds" type="number" min="1" max="15" value="12"`,
		"5 check fixes · 10 reviews (minor ≥ 2)", `id="repo-check-fixes-kodalitywasm" name="max_check_fixes" type="number" min="0" max="10" value="4"`,
		`id="repo-max-reviews-kodalitywasm" name="max_reviews" type="number" min="1" max="15" value="11"`,
		`id="repo-minor-threshold-kodalitywasm" name="minor_threshold" type="number" min="0" max="10" value="3"`,
		`id="repo-spend-reviews-kodalitywasm" name="spend_reviews" type="number" min="1" max="200" value="70"`,
		"write_file(/h/.agy-sdlc/work/)",
		`action="/` + testKey + `/setup/agy"`, `href="/` + testKey + `/setup/edit?kind=orchestrator"`, `href="/` + testKey + `/setup/edit?kind=app"`} {
		if !strings.Contains(body, want) {
			t.Errorf("setup lacks %s", want)
		}
	}
	// The App form posts what was typed.
	form := url.Values{"form": {FormApp}, "auth_mode": {"app"}, "client_id": {"Iv23liNEW"}, "owner": {"octocat"}, "commit_author": {"bot"}, "max_rounds": {"14"}}
	if w := f.post(t, key+"setup/app", form, nil); w.Code != http.StatusSeeOther || len(s.apps) != 1 || s.apps[0] != (AppForm{Form: FormApp, AuthMode: "app", ClientID: "Iv23liNEW", Owner: "octocat", CommitAuthor: "bot", MaxRounds: "14"}) {
		t.Errorf("POST app = %d, %+v", w.Code, s.apps)
	}
	// Switching to personal access token mode shows the token field and never echoes a token back.
	s.state.GitHub.AuthMode = "token"
	tokBody := f.get(t, key+"setup").Body.String()
	for _, want := range []string{"Personal access token mode", `id="app-token" name="token" type="password"`, `href="https://github.com/settings/personal-access-tokens/new?name=agy-sdlc&amp;description=agy-sdlc+orchestrator&amp;expires_in=90&amp;contents=write&amp;issues=write&amp;pull_requests=write&amp;statuses=read&amp;metadata=read"`} {
		if !strings.Contains(tokBody, want) {
			t.Errorf("setup in token mode lacks %q:\n%s", want, tokBody)
		}
	}
	// A refused mode switch from token mode to app mode keeps the persisted
	// token mode on the 409 page (with #mode-client-id still available), while a
	// refused App settings submission renders The App's settings open with what
	// was typed.
	s.state.GitHub.ClientID = ""
	s.err = errors.New("client_id and owner are required")
	switchResp := f.post(t, key+"setup/app", url.Values{"form": {FormMode}, "auth_mode": {"app"}, "client_id": {"bad id"}, "token": {"github_pat_secret"}}, nil)
	switchBody := switchResp.Body.String()
	if switchResp.Code != http.StatusConflict || !strings.Contains(switchBody, "Personal access token mode") || !strings.Contains(switchBody, `id="mode-client-id"`) || strings.Contains(switchBody, "github_pat_secret") {
		t.Errorf("refused mode switch from token mode = %d:\n%s", switchResp.Code, switchBody)
	}
	s.state.GitHub.AuthMode = "app"
	appResp := f.post(t, key+"setup/app", url.Values{"form": {FormApp}, "auth_mode": {"app"}, "owner": {"typed-owner"}, "token": {"github_pat_secret"}}, nil)
	appBody := appResp.Body.String()
	if appResp.Code != http.StatusConflict || !strings.Contains(appBody, `<details class="more" open><summary>The App's settings</summary>`) || !strings.Contains(appBody, `id="app-client" name="client_id"`) || !strings.Contains(appBody, `value="typed-owner"`) || strings.Contains(appBody, "github_pat_secret") {
		t.Errorf("refused App settings form = %d:\n%s", appResp.Code, appBody)
	}
	s.err = nil
	s.state.GitHub.ClientID = "Iv23li<x>"
	s.state.GitHub.AuthMode = ""
	// The editor shows the file as text, never as markup.
	edit := f.get(t, key+"setup/edit?kind=orchestrator")
	shown := edit.Body.String()
	escaped := !strings.Contains(shown, "<script>x") && strings.Contains(shown, "&lt;/textarea&gt;&lt;script&gt;")
	if edit.Code != http.StatusOK || !escaped || !strings.Contains(shown, `name="kind" value="orchestrator"`) {
		t.Errorf("GET edit = %d:\n%s", edit.Code, edit.Body)
	}
	// An edit it takes leads back to setup; one it refuses comes back as typed.
	typed := url.Values{"kind": {"orchestrator"}, "name": {""}, "content": {"{\r\n  \"github\": []\r\n}\r\n"}}
	if w := f.post(t, key+"setup/edit", typed, nil); w.Code != http.StatusSeeOther || len(s.edits) != 1 || s.edits[0] != "orchestrator : {\n  \"github\": []\n}\n" {
		t.Errorf("POST edit = %d, %q; want the browser's CRLF saved as LF", w.Code, s.edits)
	}
	s.err = errors.New("parse orchestrator.json: invalid character")
	w := f.post(t, key+"setup/edit", url.Values{"kind": {"orchestrator"}, "name": {""}, "content": {`{"typed": "<b>"}`}}, nil)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "parse orchestrator.json") || !strings.Contains(w.Body.String(), `{&#34;typed&#34;: &#34;&lt;b&gt;&#34;}`) {
		t.Errorf("a refused edit = %d:\n%s", w.Code, w.Body)
	}
	s.err = nil
	if w := f.post(t, key+"setup/agy", nil, nil); w.Code != http.StatusSeeOther || s.agy != 1 {
		t.Errorf("POST agy = %d, %d", w.Code, s.agy)
	}
	// An edited file may be bigger than another action's form.
	big := url.Values{"kind": {"orchestrator"}, "content": {strings.Repeat(" ", 100<<10) + "{}"}}
	if w := f.post(t, key+"setup/edit", big, nil); w.Code != http.StatusSeeOther {
		t.Errorf("a 100 KiB edit = %d", w.Code)
	}
	for _, path := range []string{"app", "edit", "agy"} {
		if w := f.get(t, key+"setup/"+path); path != "edit" && w.Code != http.StatusMethodNotAllowed {
			t.Errorf("GET setup/%s = %d", path, w.Code)
		}
	}
}

func TestARepoTurnsCodeRabbitOffAndOn(t *testing.T) {
	t.Parallel()
	f := newFixture()
	s := &setupFake{state: SetupState{Repos: []RepoState{{Name: "kodalitywasm"}, {Name: "gone", Problem: "no repo config"}}}}
	f.withSetup(s, false)
	key := "/" + testKey + "/"
	body := f.get(t, key+"setup?repos=all").Body.String()
	for _, want := range []string{"CodeRabbit reviews its changes", "Turn CodeRabbit off", `action="/` + testKey + `/setup/coderabbit"`, `name="repos" value="all"`, `data-repo-view="all" aria-current="true"`, `placeholder="3"`, `empty uses <span class="mono">3</span>`} {
		if !strings.Contains(body, want) {
			t.Errorf("setup, CodeRabbit on, lacks %q", want)
		}
	}
	// Every repo on the page can switch CodeRabbit on or off in the orchestrator config.
	if n := strings.Count(body, "setup/coderabbit"); n != 2 {
		t.Errorf("setup offers CodeRabbit's switch %d times; want 2", n)
	}
	// A repo a sync found, off and with nothing set, is hidden in the default set-up view unless all are asked for.
	body = f.get(t, key+"setup").Body.String()
	if !strings.Contains(body, `data-repo="kodalitywasm" hidden`) || strings.Contains(body, `data-repo="gone" hidden`) || !strings.Contains(body, `href="/`+testKey+`/setup?repos=all#repos"`) {
		t.Errorf("setup by default should hide kodalitywasm (not set up) and show gone, with a pill to show all:\n%s", body)
	}
	if w := f.post(t, key+"setup/coderabbit", url.Values{"repo": {"kodalitywasm"}, "on": {"0"}, "repos": {"all"}}, nil); w.Code != http.StatusSeeOther || !strings.HasPrefix(w.Header().Get("Location"), "/"+testKey+"/setup?repos=all&said=") {
		t.Errorf("a switch from the full list = %d, back to %q; want the full list again", w.Code, w.Header().Get("Location"))
	}
	s.reviews = nil
	s.state.Repos[0].CodeRabbitOff = true
	body = f.get(t, key+"setup").Body.String()
	for _, want := range []string{"CodeRabbit off: its changes go up as drafts for you", "Turn CodeRabbit on", `class="state warn"`} {
		if !strings.Contains(body, want) {
			t.Errorf("setup, CodeRabbit off, lacks %q", want)
		}
	}
	for i, on := range []string{"0", "1"} {
		want := "kodalitywasm" + map[string]string{"0": "-", "1": "+"}[on]
		if w := f.post(t, key+"setup/coderabbit", url.Values{"repo": {"kodalitywasm"}, "on": {on}}, nil); w.Code != http.StatusSeeOther || len(s.reviews) != i+1 || s.reviews[i] != want {
			t.Errorf("POST coderabbit %s = %d, %v", on, w.Code, s.reviews)
		}
	}
	if w := f.get(t, key+"setup/coderabbit"); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET setup/coderabbit = %d", w.Code)
	}
	s.err = errors.New("there is no repo config nope")
	if w := f.post(t, key+"setup/coderabbit", url.Values{"repo": {"nope"}, "on": {"0"}}, nil); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "no repo config nope") {
		t.Errorf("a refused switch = %d:\n%s", w.Code, w.Body)
	}
	s.err = nil
	form := url.Values{
		"repo":            {"kodalitywasm"},
		"base":            {"develop"},
		"model":           {"gemini-4-argon"},
		"max_check_fixes": {"6"},
		"max_reviews":     {"12"},
		"minor_threshold": {"3"},
		"max_tokens":      {"9000000"},
		"max_duration":    {"4h"},
		"spend_tokens":    {"90000000"},
		"spend_reviews":   {"80"},
	}
	wantForm := RepoForm{
		Repo:           "kodalitywasm",
		Base:           "develop",
		Model:          "gemini-4-argon",
		MaxCheckFixes:  "6",
		MaxReviews:     "12",
		MinorThreshold: "3",
		MaxTokens:      "9000000",
		MaxDuration:    "4h",
		SpendTokens:    "90000000",
		SpendReviews:   "80",
	}
	if w := f.post(t, key+"setup/repo", form, nil); w.Code != http.StatusSeeOther || len(s.repos) != 1 || s.repos[0] != wantForm {
		t.Errorf("POST setup/repo = %d, %+v; want %+v", w.Code, s.repos, wantForm)
	}
	if w := f.get(t, key+"setup/repo"); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET setup/repo = %d", w.Code)
	}
}

func TestSetupSetsHowModelsAreChosenAndListsAgys(t *testing.T) {
	t.Parallel()
	f := newFixture()
	s := &setupFake{state: SetupState{Agent: AgentModelState{Default: "gemini-3.8-flash-medium", Plan: "gemini-4-neon-high", Hydrator: "gemini-4-hydrogen-high", Builtin: "gemini-4-hydrogen-high", BuiltinPlan: "gemini-4-neon-high", BuiltinHydrator: "gemini-4-hydrogen-high",
		Rules: "feature high = gemini-4-argon\ndocs = gemini-3.8-flash-low"}}}
	f.withSetup(s, false)
	key := "/" + testKey + "/"
	body := f.get(t, key+"setup").Body.String()
	for _, want := range []string{`action="/` + testKey + `/setup/agent-model"`, `value="gemini-3.8-flash-medium"`, `value="gemini-4-neon-high"`, `name="hydrator"`, `placeholder="gemini-4-hydrogen-high"`,
		"feature high = gemini-4-argon\ndocs = gemini-3.8-flash-low</textarea>", `href="/` + testKey + `/setup/models"`} {
		if !strings.Contains(body, want) {
			t.Errorf("setup lacks %q", want)
		}
	}
	// The form's rules come as typed, with a browser's CRLF made LF.
	w := f.post(t, key+"setup/agent-model", url.Values{"default": {"gemini-4-argon"}, "plan": {"gemini-4-neon-high"}, "hydrator": {"gemini-4-hydrogen-high"}, "rules": {"docs = flash\r\nhigh = argon"}}, nil)
	if w.Code != http.StatusSeeOther || len(s.agents) != 1 || s.agents[0] != (AgentModelForm{Default: "gemini-4-argon", Plan: "gemini-4-neon-high", Hydrator: "gemini-4-hydrogen-high", Rules: "docs = flash\nhigh = argon"}) {
		t.Fatalf("POST agent-model = %d, %+v", w.Code, s.agents)
	}
	// The models agy lists, as text, and why there are none when it can't.
	s.listed = []AgyModel{{ID: "gemini-4-argon", Label: "Gemini 4 Argon <b>"}}
	if body := f.get(t, key+"setup/models").Body.String(); !strings.Contains(body, ">gemini-4-argon<") || !strings.Contains(body, "Gemini 4 Argon &lt;b&gt;") {
		t.Errorf("the models page:\n%s", body)
	}
	s.listed, s.err = nil, errors.New("agy models: exit status 1")
	if body := f.get(t, key+"setup/models").Body.String(); !strings.Contains(body, "agy models: exit status 1") {
		t.Errorf("the models page, with agy failing:\n%s", body)
	}
	// A refusal keeps what was typed, to fix.
	w = f.post(t, key+"setup/agent-model", url.Values{"default": {"gemini-4-argon"}, "plan": {"gemini-4-neon-high"}, "hydrator": {"gemini-4-hydrogen-high"}, "rules": {"docs = flash\r\nurgent = x"}}, nil)
	if body := w.Body.String(); w.Code != http.StatusConflict || !strings.Contains(body, `value="gemini-4-argon"`) || !strings.Contains(body, `value="gemini-4-neon-high"`) || !strings.Contains(body, `value="gemini-4-hydrogen-high"`) || !strings.Contains(body, "docs = flash\nurgent = x</textarea>") {
		t.Errorf("a refused save = %d:\n%s", w.Code, body)
	}
}

func TestJiraHasItsOwnOnAndOffAndReposTheirGitHubIssues(t *testing.T) {
	t.Parallel()
	f := newFixture()
	s := &setupFake{state: SetupState{
		Jira:  JiraState{Site: "https://acme.atlassian.net", Email: "me@acme.com", Projects: "KW", HasToken: true},
		Repos: []RepoState{{Name: "kodalitywasm", Tickets: true}},
	}}
	f.withSetup(s, false)
	key := "/" + testKey + "/"
	body := f.get(t, key+"setup").Body.String()
	for _, want := range []string{"takes its tickets", "Stop taking Jira tickets", `action="/` + testKey + `/setup/jira-on"`, `name="on" value="0"`,
		"takes its GitHub issues", "Stop taking its GitHub issues"} {
		if !strings.Contains(body, want) {
			t.Errorf("setup, Jira on, lacks %q", want)
		}
	}
	s.state.Jira.Off = true
	body = f.get(t, key+"setup").Body.String()
	for _, want := range []string{">off<", "Take Jira tickets", `name="on" value="1"`} {
		if !strings.Contains(body, want) {
			t.Errorf("setup, Jira off, lacks %q", want)
		}
	}
	for i, on := range []string{"0", "1"} {
		if w := f.post(t, key+"setup/jira-on", url.Values{"on": {on}}, nil); w.Code != http.StatusSeeOther || len(s.jiraOn) != i+1 || s.jiraOn[i] != (on == "1") {
			t.Errorf("POST jira-on %s = %d, %v", on, w.Code, s.jiraOn)
		}
	}
	if w := f.get(t, key+"setup/jira-on"); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET setup/jira-on = %d", w.Code)
	}
	// With no Jira set up, there is nothing to turn on or off, and the projects section prompts to test or save.
	s.state.Jira = JiraState{}
	if body := f.get(t, key+"setup").Body.String(); strings.Contains(body, "setup/jira-on") || !strings.Contains(body, "Test or save your Jira credentials to load your projects.") {
		t.Error("setup offers Jira's on and off with no Jira set up, or omits the project discovery prompt")
	}
	// ProjectOptions merges discovered, manual and selected keys, ignoring invalid or duplicate entries.
	opts := (JiraState{
		Projects:   "kw, kw, bad key, APP",
		Discovered: []tickets.JiraProject{{Key: "KW", Name: ""}, {Key: "KW", Name: ""}, {Key: "bad key", Name: "Bad"}, {Key: "PROJ", Name: ""}, {Key: "PROJ", Name: "Example Project"}},
		Manual:     []tickets.JiraProject{{Key: "KW", Name: "KodalityWasm"}, {Key: "OPS", Name: ""}, {Key: "OPS", Name: "Operations"}, {Key: "bad key", Name: "Bad"}},
	}).ProjectOptions()
	wantOpts := []JiraProjectOption{
		{Key: "APP", Selected: true, Manual: true},
		{Key: "KW", Name: "KodalityWasm", Selected: true, Manual: false},
		{Key: "OPS", Name: "Operations", Selected: false, Manual: true},
		{Key: "PROJ", Name: "Example Project", Selected: false, Manual: false},
	}
	if len(opts) != len(wantOpts) || opts[0] != wantOpts[0] || opts[1] != wantOpts[1] || opts[2] != wantOpts[2] || opts[3] != wantOpts[3] {
		t.Errorf("ProjectOptions() = %+v", opts)
	}
	// Auto-discovered projects have no remove button, while manually added projects do.
	s.state.Jira = JiraState{
		Site:       "https://acme.atlassian.net",
		Email:      "me@acme.com",
		Projects:   "KW\nAPP",
		Discovered: []tickets.JiraProject{{Key: "PROJ", Name: "Example Project"}, {Key: "KW", Name: "KodalityWasm"}},
		Manual:     []tickets.JiraProject{{Key: "APP", Name: "Example App"}},
		HasToken:   true,
	}
	body = f.get(t, key+"setup").Body.String()
	if strings.Contains(body, `name="remove_project" value="PROJ"`) || strings.Contains(body, `name="remove_project" value="KW"`) || !strings.Contains(body, `name="remove_project" value="APP"`) {
		t.Errorf("manual vs auto-discovered remove buttons:\n%s", body)
	}
	wTest := f.post(t, key+"setup/jira", url.Values{"site": {"https://acme.atlassian.net"}, "email": {"me@acme.com"}, "projects": {"KW"}, "add_project": {"OPS"}, "do": {"test"}}, nil)
	if wTest.Code != http.StatusOK || len(s.jira) != 1 || s.jira[0].AddProjects != "OPS" || !strings.Contains(wTest.Body.String(), `id="jira-project-OPS" name="projects" type="checkbox" role="switch" value="OPS" checked`) || !strings.Contains(wTest.Body.String(), `id="jira-add-project" name="add_project" class="mono" value=""`) {
		t.Errorf("POST jira test with add_project = %d, %+v:\n%s", wTest.Code, s.jira, wTest.Body)
	}
	if s.jira[0].PreviewID == "" || !strings.Contains(wTest.Body.String(), `class="chip-remove" form="jira-remove-OPS" name="remove_project" value="OPS"`) || !strings.Contains(wTest.Body.String(), `<form id="jira-remove-OPS" method="post" action="/`+testKey+`/setup/jira"><input type="hidden" name="site" value="https://acme.atlassian.net"><input type="hidden" name="preview" value="`+s.jira[0].PreviewID+`">`) {
		t.Errorf("preview remove button must stay on its own form so Test stays default:\n%s", wTest.Body)
	}
	s.jiraPreview = map[string][2][]tickets.JiraProject{
		s.jira[0].PreviewID: {
			{{Key: "PROJ", Name: "Example Project"}, {Key: "KW", Name: "KodalityWasm"}},
			{{Key: "APP", Name: "Example App"}},
		},
	}
	cloudUUID := "11111111-2222-3333-4444-555555555555"
	if w := f.post(t, key+"setup/jira", url.Values{"site": {"https://acme.atlassian.net"}, "email": {"me@acme.com"}, "cloud_id": {cloudUUID}, "projects": {"KW\nOPS"}, "add_project": {"A, OPS, C"}, "remove_project": {"OPS"}, "preview": {s.jira[0].PreviewID}}, nil); w.Code != http.StatusOK || len(s.jira) != 2 || s.jira[1].RemoveProject != "OPS" || !s.jira[1].Preview || s.jira[1].PreviewID != s.jira[0].PreviewID || s.saved[1] || strings.Contains(w.Body.String(), `id="jira-project-OPS"`) || !strings.Contains(w.Body.String(), `value="A, C"`) || !strings.Contains(w.Body.String(), cloudUUID) {
		t.Errorf("POST jira preview remove_project = %d, %+v, saved=%v:\n%s", w.Code, s.jira, s.saved, w.Body)
	}
	if w := f.post(t, key+"setup/unknown", nil, nil); w.Code != http.StatusNotFound {
		t.Errorf("POST setup/unknown = %d", w.Code)
	}
	if w := f.post(t, key+"setup/jira", url.Values{"site": {"https://acme.atlassian.net"}, "remove_project": {"APP"}}, nil); w.Code != http.StatusSeeOther || len(s.jira) != 3 || s.jira[2].RemoveProject != "APP" || !s.saved[2] {
		t.Errorf("POST jira remove_project = %d, %+v, saved=%v", w.Code, s.jira, s.saved)
	}
	// With Jira on and a token saved, but no project selected, the panel shows a warning state.
	s.state.Jira.Projects = ""
	if body := f.get(t, key+"setup").Body.String(); !strings.Contains(body, "no projects selected") || !strings.Contains(body, "No projects are selected: no new Jira tickets are taken") {
		t.Errorf("setup with no Jira projects selected:\n%s", body)
	}
}

func TestTeamsFormTestsAndSavesWithoutEchoingTheWebhookURL(t *testing.T) {
	t.Parallel()
	f := newFixture()
	s := &setupFake{state: SetupState{Teams: TeamsState{HasWebhook: true}}}
	f.withSetup(s, false)
	key := "/" + testKey + "/"
	body := f.get(t, key+"setup").Body.String()
	for _, want := range []string{"posts to its channel", "Stop posting to Teams", `role="switch"`, `action="/` + testKey + `/setup/teams"`, `action="/` + testKey + `/setup/teams-on"`, `action="/` + testKey + `/setup/notify-on"`, "<summary>Replace the webhook URL</summary>"} {
		if !strings.Contains(body, want) {
			t.Errorf("setup, Teams on, lacks %q", want)
		}
	}
	w := f.post(t, key+"setup/teams", url.Values{"webhook_url": {"https://example.com/workflows/secret-123"}, "do": {"test"}}, nil)
	if w.Code != http.StatusOK || len(s.teams) != 1 || s.teamsSaved[0] || strings.Contains(w.Body.String(), "secret-123") {
		t.Fatalf("POST teams test = %d:\n%s", w.Code, w.Body)
	}
	w = f.post(t, key+"setup/teams", url.Values{"webhook_url": {"https://example.com/workflows/secret-123"}, "do": {"save"}}, nil)
	if w.Code != http.StatusSeeOther || len(s.teams) != 2 || !s.teamsSaved[1] {
		t.Fatalf("POST teams save = %d", w.Code)
	}
	if w := f.post(t, key+"setup/teams-on", url.Values{"on": {"0"}}, nil); w.Code != http.StatusSeeOther || len(s.teamsOn) != 1 || s.teamsOn[0] {
		t.Fatalf("POST teams-on = %d, %v", w.Code, s.teamsOn)
	}
	if w := f.post(t, key+"setup/notify-on", url.Values{"on": {"1"}}, nil); w.Code != http.StatusSeeOther || len(s.notifyOn) != 1 || !s.notifyOn[0] {
		t.Fatalf("POST notify-on = %d, %v", w.Code, s.notifyOn)
	}
	if w := f.get(t, key+"setup/notify-on"); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET setup/notify-on = %d", w.Code)
	}
}

func TestSetupShowsAndActsOnScheduledPrompts(t *testing.T) {
	t.Parallel()
	f := newFixture()
	s := &setupFake{state: SetupState{
		Repos:         []RepoState{{Name: "kodalitywasm"}},
		ScheduleDraft: ScheduleForm{Cadence: "daily", At: "09:00", PR: true},
		Schedules: []ScheduleState{
			{ID: "kt-to-go", Repo: "kodalitywasm", Title: "Migrate next Kotlin package to Go", Prompt: "Port next package", Cadence: "daily", At: "09:00", When: "daily at 09:00", PR: false, Branch: "agy/sched-kt-to-go"},
			{ID: "dep-audit", Repo: "kodalitywasm", Title: "Audit deps", Prompt: "Check deps", Cadence: "weekly", Day: "mon", At: "10:00", When: "weekly on Mon at 10:00", PR: true, Branch: "agy/sched-dep-audit", Off: true},
		},
	}}
	f.withSetup(s, false)
	key := "/" + testKey + "/"
	body := f.get(t, key+"setup").Body.String()
	for _, want := range []string{
		"Scheduled prompts",
		"Migrate next Kotlin package to Go",
		"kt-to-go",
		"daily at 09:00",
		"Branch only (agy/sched-kt-to-go)",
		"weekly on Mon at 10:00",
		"PR</span>",
		`href="/` + testKey + `/setup/schedule"`,
		`href="/` + testKey + `/setup/schedule?id=kt-to-go"`,
		`action="/` + testKey + `/setup/schedule-on"`,
		`action="/` + testKey + `/setup/schedule-run"`,
		`action="/` + testKey + `/setup/schedule-remove"`,
		`role="switch"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("setup lacks %q:\n%s", want, body)
		}
	}
	schedPage := f.get(t, key+"setup/schedule?id=kt-to-go").Body.String()
	for _, want := range []string{
		"Edit scheduled prompt",
		`action="/` + testKey + `/setup/schedule"`,
		`value="Migrate next Kotlin package to Go"`,
		"Port next package",
	} {
		if !strings.Contains(schedPage, want) {
			t.Errorf("schedule edit page lacks %q:\n%s", want, schedPage)
		}
	}
	form := url.Values{
		"id":      {"kt-to-go"},
		"repo":    {"kodalitywasm"},
		"title":   {"Migrate next Kotlin package to Go"},
		"prompt":  {"Port\r\nnext"},
		"cadence": {"daily"},
		"at":      {"09:00"},
	}
	if w := f.post(t, key+"setup/schedule", form, nil); w.Code != http.StatusSeeOther || len(s.schedules) != 1 || s.schedules[0].Prompt != "Port\nnext" || s.schedules[0].PR {
		t.Fatalf("POST schedule (branch-only) = %d, %+v", w.Code, s.schedules)
	}
	form.Set("pr", "1")
	form.Set("prompt", strings.Repeat("=\n", 5000))
	if w := f.post(t, key+"setup/schedule", form, nil); w.Code != http.StatusSeeOther || len(s.schedules) != 2 || !s.schedules[1].PR {
		t.Fatalf("POST schedule (PR) = %d, %+v", w.Code, s.schedules)
	}
	if w := f.post(t, key+"setup/schedule-on", url.Values{"id": {"kt-to-go"}, "on": {"0"}}, nil); w.Code != http.StatusSeeOther || len(s.scheduleOn) != 1 || s.scheduleOn[0] != "kt-to-go-" {
		t.Fatalf("POST schedule-on = %d, %v", w.Code, s.scheduleOn)
	}
	if w := f.post(t, key+"setup/schedule-run", url.Values{"id": {"kt-to-go"}}, nil); w.Code != http.StatusSeeOther || len(s.scheduleRuns) != 1 || s.scheduleRuns[0] != "kt-to-go" {
		t.Fatalf("POST schedule-run = %d, %v", w.Code, s.scheduleRuns)
	}
	if w := f.post(t, key+"setup/schedule-remove", url.Values{"id": {"kt-to-go"}}, nil); w.Code != http.StatusSeeOther || len(s.scheduleRem) != 1 || s.scheduleRem[0] != "kt-to-go" {
		t.Fatalf("POST schedule-remove = %d, %v", w.Code, s.scheduleRem)
	}
	s.err = errors.New("schedule prompt is required")
	w := f.post(t, key+"setup/schedule", url.Values{"repo": {"kodalitywasm"}, "title": {"Draft title"}, "cadence": {"weekly"}, "day": {"wed"}, "at": {"14:30"}, "pr": {"1"}}, nil)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `value="Draft title"`) {
		t.Fatalf("refused schedule save = %d:\n%s", w.Code, w.Body)
	}
}

func TestARefusedGitHubFormShowsWhatItPostedButTheToken(t *testing.T) {
	t.Parallel()
	saved := GitHubState{AuthMode: "app", ClientID: "Iv23saved", Owner: "saved", CommitAuthor: "bot"}
	for _, tc := range []struct {
		name string
		form AppForm
		want GitHubState
	}{
		{"the mode switch keeps the saved mode and owner", AppForm{Form: FormMode, AuthMode: "token", Owner: "typed", CommitAuthor: "owner"},
			GitHubState{AuthMode: "app", ClientID: "Iv23saved", Owner: "saved", CommitAuthor: "bot"}},
		{"the token form shows the owner it was given", AppForm{Form: FormToken, AuthMode: "token", Owner: "typed", ClientID: "Iv23typed", Token: "github_pat_secret"},
			GitHubState{AuthMode: "token", ClientID: "Iv23saved", Owner: "typed", CommitAuthor: "bot"}},
		{"the App's settings show each field", AppForm{Form: FormApp, AuthMode: "app", ClientID: "Iv23typed", Owner: "typed", CommitAuthor: "owner"},
			GitHubState{AuthMode: "app", ClientID: "Iv23typed", Owner: "typed", CommitAuthor: "owner"}},
		{"a token pasted into the App's fields isn't shown", AppForm{Form: FormApp, AuthMode: "app", ClientID: "github_pat_11AAAAAAA0aaaaaaaaaaaaaaaa", Owner: "github_pat_11BBBBBBB0bbbbbbbbbbbbbbbb", CommitAuthor: "bot"},
			GitHubState{AuthMode: "app", ClientID: "Iv23saved", Owner: "saved", CommitAuthor: "bot"}},
		{"an unknown mode or author is left as saved", AppForm{Form: FormApp, AuthMode: "oauth", ClientID: "Iv23typed", Owner: "typed", CommitAuthor: "someone"},
			GitHubState{AuthMode: "app", ClientID: "Iv23typed", Owner: "typed", CommitAuthor: "bot"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := saved
			tc.form.applyTo(&st)
			if st != tc.want {
				t.Errorf("applyTo() = %+v, want %+v", st, tc.want)
			}
		})
	}
}

func TestReposAreSearchedFilteredAndStarredSmoothly(t *testing.T) {
	t.Parallel()
	st := SetupState{Repos: []RepoState{
		{Name: "alpha", CloneURL: "git@github.com:org/alpha.git", Tickets: true},
		{Name: "beta-api", CloneURL: "git@github.com:org/beta-api.git"},
		{Name: "gamma-api", CloneURL: "git@github.com:org/gamma-api.git", Starred: true},
	}}
	names := func(rs []RepoState) []string {
		var out []string
		for _, r := range rs {
			out = append(out, r.Name)
		}
		return out
	}
	for _, tc := range []struct {
		view string
		q    string
		want []string
	}{
		{"", "", []string{"gamma-api", "alpha"}},
		{"setup", "", []string{"gamma-api", "alpha"}},
		{"starred", "", []string{"gamma-api"}},
		{"all", "", []string{"gamma-api", "alpha", "beta-api"}},
		{"setup", "API", []string{"gamma-api"}},
		{"starred", "alpha", nil},
		{"all", "api", []string{"gamma-api", "beta-api"}},
		{"all", "org/alpha", []string{"alpha"}},
		{"setup", "nothing", nil},
	} {
		if got := names(st.ListedRepos(tc.view, tc.q)); !slices.Equal(got, tc.want) {
			t.Errorf("ListedRepos(%q, %q) = %v, want %v", tc.view, tc.q, got, tc.want)
		}
	}
	if n := st.HiddenRepos(); n != 1 {
		t.Errorf("HiddenRepos() = %d; a starred repo isn't hidden", n)
	}
	if got := st.SetUpRepos(); got != 2 {
		t.Errorf("SetUpRepos() = %d, want 2", got)
	}
	if got := st.StarredRepos(); got != 1 {
		t.Errorf("StarredRepos() = %d, want 1", got)
	}
	if !st.Repos[0].OtherSetUp() || st.Repos[1].OtherSetUp() || st.Repos[2].OtherSetUp() {
		t.Errorf("OtherSetUp() = [%v %v %v], want [true false false]", st.Repos[0].OtherSetUp(), st.Repos[1].OtherSetUp(), st.Repos[2].OtherSetUp())
	}
	if st.Repos[0].BaseSetUp() || !(RepoState{Checks: []string{"test"}}).BaseSetUp() || !(RepoState{CustomBase: true}).SetUp() || !(RepoState{Configured: true}).BaseSetUp() {
		t.Error("BaseSetUp() should exclude Tickets/CodeRabbitOff and include Checks, CustomBase, and Configured")
	}

	f := newFixture()
	s := &setupFake{state: st}
	f.withSetup(s, false)
	key := "/" + testKey + "/"
	body := f.get(t, key+"setup?repos=all&q=api").Body.String()
	if !strings.Contains(body, `name="q" value="api"`) || strings.Index(body, `data-repo="gamma-api"`) > strings.Index(body, `data-repo="beta-api"`) {
		t.Errorf("setup searching api lists the wrong repos, or not starred first:\n%s", body)
	}
	for _, want := range []string{
		`action="/` + testKey + `/setup/star"`,
		`aria-pressed="true"`, `class="star on"`, `aria-pressed="false"`,
		`<use href="#i-star"/>`, `<use href="#i-search"/>`,
		`data-repo-view="setup"`, `data-repo-view="starred"`, `data-repo-view="all"`, `aria-current="true"`,
		`data-repo="alpha" hidden`, `data-repo="gamma-api"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("setup searching api lacks %q", want)
		}
	}
	starredBody := f.get(t, key+"setup?repos=starred").Body.String()
	if !strings.Contains(starredBody, `data-repo-view="starred" aria-current="true"`) || !strings.Contains(starredBody, `data-repo="alpha" hidden`) || strings.Contains(starredBody, `data-repo="gamma-api" hidden`) {
		t.Errorf("setup?repos=starred should show only starred repos:\n%s", starredBody)
	}
	if body := f.get(t, key+"setup?q=nothing").Body.String(); !strings.Contains(body, "No set-up repo matches") {
		t.Error("a search that matches nothing doesn't say so")
	}
	if body := f.get(t, key+"setup?repos=starred&q=nothing").Body.String(); !strings.Contains(body, "No starred repo matches") {
		t.Error("a starred search that matches nothing doesn't say so")
	}
	long := strings.Repeat("a", maxQuery+50)
	if body := f.get(t, key+"setup?q="+long).Body.String(); strings.Contains(body, long) {
		t.Error("a search longer than the bound came back whole")
	}
	// Standard form POST redirects and preserves repos=starred and q.
	w := f.post(t, key+"setup/star", url.Values{"repo": {"beta-api"}, "on": {"1"}, "repos": {"starred"}, "q": {"api"}}, nil)
	if loc := w.Header().Get("Location"); w.Code != http.StatusSeeOther || !strings.HasPrefix(loc, "/"+testKey+"/setup?q=api&repos=starred&said=") || !slices.Equal(s.stars, []string{"beta-api+"}) {
		t.Errorf("starring from a search = %d, back to %q, stars %v; want it starred and the view + search kept", w.Code, loc, s.stars)
	}
	// Background fetch POST with X-Requested-With: fetch returns 204 No Content without redirecting.
	s.stars = nil
	w = f.post(t, key+"setup/star", url.Values{"repo": {"beta-api"}, "on": {"0"}}, map[string]string{"X-Requested-With": "fetch"})
	if w.Code != http.StatusNoContent || w.Body.Len() != 0 || !slices.Equal(s.stars, []string{"beta-api-"}) {
		t.Errorf("fetch star = %d (%q), stars %v; want 204 empty and beta-api-", w.Code, w.Body.String(), s.stars)
	}
	// A refused fetch star answers 409 so the browser rolls the button back, and a refused form star keeps the view and bounds q.
	s.err = errors.New("unknown repository")
	if w := f.post(t, key+"setup/star", url.Values{"repo": {"nope"}, "on": {"1"}}, map[string]string{"X-Requested-With": "fetch"}); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "unknown repository") {
		t.Errorf("refused fetch star = %d (%q); want 409", w.Code, w.Body.String())
	}
	if w := f.post(t, key+"setup/star", url.Values{"repo": {"nope"}, "on": {"1"}, "repos": {"starred"}, "q": {long}}, nil); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `data-repo-view="starred" aria-current="true"`) || strings.Contains(w.Body.String(), long) {
		t.Errorf("refused form star = %d:\n%s", w.Code, w.Body)
	}
	// Background fetch POSTs on tickets, coderabbit, and schedule-on also return 204 No Content (or 409 on refusal).
	for _, act := range []struct {
		path string
		form url.Values
	}{
		{"setup/tickets", url.Values{"repo": {"beta-api"}, "on": {"1"}}},
		{"setup/coderabbit", url.Values{"repo": {"beta-api"}, "on": {"0"}}},
		{"setup/schedule-on", url.Values{"id": {"kt-to-go"}, "on": {"0"}}},
	} {
		s.err = nil
		if w := f.post(t, key+act.path, act.form, map[string]string{"X-Requested-With": "fetch"}); w.Code != http.StatusNoContent || w.Body.Len() != 0 {
			t.Errorf("fetch %s = %d (%q); want 204 empty", act.path, w.Code, w.Body.String())
		}
		s.err = errors.New("refused toggle")
		if w := f.post(t, key+act.path, act.form, map[string]string{"X-Requested-With": "fetch"}); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "refused toggle") {
			t.Errorf("refused fetch %s = %d (%q); want 409", act.path, w.Code, w.Body.String())
		}
	}
	s.err = nil
	if w := f.get(t, key+"setup/infer"); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET setup/infer = %d; want 405", w.Code)
	}
	w = f.post(t, key+"setup/infer", url.Values{"repo": {"beta-api"}, "repos": {"all"}, "q": {"api"}}, nil)
	if loc := w.Header().Get("Location"); w.Code != http.StatusSeeOther || !strings.HasPrefix(loc, "/"+testKey+"/setup?q=api&repos=all&said=Inferred+beta-api") || !slices.Equal(s.inferred, []string{"beta-api"}) {
		t.Errorf("POST setup/infer = %d, %q, inferred=%v; want 303 preserving repos=all and q=api", w.Code, loc, s.inferred)
	}
	s.err = errors.New("GitHub is unreachable")
	if w := f.post(t, key+"setup/infer", url.Values{"repo": {"beta-api"}, "repos": {"all"}, "q": {"api"}}, nil); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "GitHub is unreachable") || !strings.Contains(w.Body.String(), `data-repo-view="all" aria-current="true"`) {
		t.Errorf("refused setup/infer = %d:\n%s", w.Code, w.Body)
	}
	s.err = nil
	f.page.Setup.Infer = nil
	if w := f.post(t, key+"setup/infer", url.Values{"repo": {"beta-api"}}, nil); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "toolchain inference isn&#39;t available") {
		t.Errorf("setup/infer without handler = %d:\n%s", w.Code, w.Body)
	}
	f.page.Setup.Star = nil
	if w := f.post(t, key+"setup/star", url.Values{"repo": {"beta-api"}, "on": {"1"}}, nil); w.Code != http.StatusNotFound {
		t.Errorf("star without handler = %d; want 404", w.Code)
	}
}

func TestSetupPageRendersAndSavesHydratorSettings(t *testing.T) {
	t.Parallel()
	f := newFixture()
	s := &setupFake{state: SetupState{
		Hydrator: HydratorState{
			DefaultFileMB:  50,
			DefaultTotalMB: 200,
			DefaultFiles:   25,
		},
	}}
	f.withSetup(s, false)
	key := "/" + testKey + "/"
	body := f.get(t, key+"setup").Body.String()
	for _, want := range []string{
		`aria-label="Context hydrator"`,
		`name="max_file_mb"`,
		`name="max_total_mb"`,
		`name="max_files"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("GET setup missing %q", want)
		}
	}
	for _, unwant := range []string{
		`name="enabled"`,
		`name="jira_attachments"`,
	} {
		if strings.Contains(body, unwant) {
			t.Errorf("GET setup unexpectedly rendered removed toggle %q", unwant)
		}
	}

	w := f.post(t, key+"setup/hydrator", url.Values{
		"max_file_mb":  {"25"},
		"max_total_mb": {"100"},
		"max_files":    {"15"},
	}, nil)
	if w.Code != http.StatusSeeOther || len(s.hydrators) != 1 || s.hydrators[0].MaxFileMB != "25" || s.hydrators[0].MaxTotalMB != "100" || s.hydrators[0].MaxFiles != "15" {
		t.Fatalf("POST setup/hydrator = %d, saved=%+v", w.Code, s.hydrators)
	}

	s.err = errors.New("max_file_mb must be <= 500")
	wBad := f.post(t, key+"setup/hydrator", url.Values{"max_file_mb": {"bad"}}, nil)
	if wBad.Code != http.StatusConflict || !strings.Contains(wBad.Body.String(), "max_file_mb must be &lt;= 500") || !strings.Contains(wBad.Body.String(), `value="bad"`) {
		t.Fatalf("invalid POST setup/hydrator = %d:\n%s", wBad.Code, wBad.Body.String())
	}

	f.page.Setup.Hydrator = nil
	if wMissing := f.post(t, key+"setup/hydrator", url.Values{"max_file_mb": {"25"}}, nil); wMissing.Code != http.StatusNotFound {
		t.Fatalf("POST setup/hydrator without handler = %d; want 404", wMissing.Code)
	}
}

func TestSetupHydratorMCPSubpageAndSync(t *testing.T) {
	t.Parallel()
	f := newFixture()
	s := &setupFake{state: SetupState{
		Hydrator: HydratorState{
			DefaultFileMB:  50,
			DefaultTotalMB: 200,
			DefaultFiles:   25,
			MCP: HydratorMCPState{
				Synced:          true,
				EnabledCount:    2,
				TotalTools:      3,
				StandaloneCount: 1,
				PluginCount:     1,
				StaleCacheDirs:  2,
				Servers: []HydratorMCPServer{
					{
						Name:         "knowledge-catalog",
						Source:       "standalone",
						Transport:    "http",
						Status:       "enabled",
						Badge:        "http · enabled",
						Cached:       true,
						EnabledCount: 1,
						TotalCount:   2,
						ReadTools: []HydratorMCPTool{
							{ID: "mcp-tool-0-0", Spec: "knowledge-catalog/search_entries", Name: "search_entries", Description: "Search catalog", ReadOnlyHint: true, Enabled: true},
						},
						WriteTools: []HydratorMCPTool{
							{ID: "mcp-tool-0-1", Spec: "knowledge-catalog/create_entry_group", Name: "create_entry_group", Description: "Create entry group"},
						},
					},
					{
						Name:           "coderabbit_coderabbit",
						Source:         "plugin",
						Plugin:         "coderabbit",
						Badge:          "plugin: coderabbit",
						NeedsAttention: true,
						AttentionLabel: "sign-in required / uncached",
					},
				},
				UnlistedEnabled: []HydratorMCPTool{
					{ID: "mcp-unlisted-0", Spec: "custom/read_doc", Name: "custom/read_doc", Enabled: true},
				},
			},
		},
	}}
	f.withSetup(s, false)
	key := "/" + testKey + "/"

	setupBody := f.get(t, key+"setup").Body.String()
	for _, want := range []string{
		"MCP: 2 tools enabled",
		`href="/` + testKey + `/setup/hydrator/mcp"`,
		"Hydrator MCP settings",
	} {
		if !strings.Contains(setupBody, want) {
			t.Errorf("GET setup missing %q", want)
		}
	}
	for _, unwant := range []string{"Layer 1", "Layer 2", "url_hosts"} {
		if strings.Contains(setupBody, unwant) {
			t.Errorf("GET setup unexpectedly rendered %q", unwant)
		}
	}

	mcpBody := f.get(t, key+"setup/hydrator/mcp").Body.String()
	for _, want := range []string{
		"Hydrator MCP settings",
		`href="/` + testKey + `/setup"`,
		`action="/` + testKey + `/setup/hydrator/mcp/sync"`,
		`action="/` + testKey + `/setup/hydrator/mcp"`,
		"2 of 3 enabled",
		"1 standalone · 1 plugin · 2 stale cache dirs ignored",
		`<details class="mcp-server">`,
		`<details class="mcp-write-group">`,
		"1 write / unverified tool",
		"sign-in required / uncached",
		"knowledge-catalog/search_entries",
		"custom/read_doc",
	} {
		if !strings.Contains(mcpBody, want) {
			t.Errorf("GET setup/hydrator/mcp missing %q:\n%s", want, mcpBody)
		}
	}
	for _, unwant := range []string{"<details class=\"mcp-server\" open", "<details class=\"mcp-write-group\" open", "Layer 1", "Layer 2", "url_hosts"} {
		if strings.Contains(mcpBody, unwant) {
			t.Errorf("GET setup/hydrator/mcp unexpectedly rendered %q", unwant)
		}
	}

	wSync := f.post(t, key+"setup/hydrator/mcp/sync", nil, nil)
	if wSync.Code != http.StatusSeeOther || s.hydratorSync != 1 {
		t.Fatalf("POST setup/hydrator/mcp/sync = %d, count=%d", wSync.Code, s.hydratorSync)
	}
	if wGetSync := f.get(t, key+"setup/hydrator/mcp/sync"); wGetSync.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET setup/hydrator/mcp/sync = %d, want 405", wGetSync.Code)
	}

	wSave := f.post(t, key+"setup/hydrator/mcp", url.Values{
		"tool": {"knowledge-catalog/search_entries", "custom/read_doc"},
	}, nil)
	if wSave.Code != http.StatusSeeOther || len(s.hydratorMCP) != 1 || !slices.Equal(s.hydratorMCP[0], []string{"knowledge-catalog/search_entries", "custom/read_doc"}) {
		t.Fatalf("POST setup/hydrator/mcp = %d, saved=%+v", wSave.Code, s.hydratorMCP)
	}

	s.err = errors.New("invalid mcp tool")
	synToolCred := "ghp_" + strings.Repeat("Q7", 18)
	wBadSave := f.post(t, key+"setup/hydrator/mcp", url.Values{"tool": {"", synToolCred, "knowledge-catalog/create_entry_group", "custom/read_doc"}}, nil)
	if wBadSave.Code != http.StatusConflict || !strings.Contains(wBadSave.Body.String(), "invalid mcp tool") {
		t.Fatalf("invalid POST setup/hydrator/mcp = %d", wBadSave.Code)
	}
	// Error render preserves submitted selection (create_entry_group and unlisted custom/read_doc checked, search_entries unchecked).
	if !strings.Contains(wBadSave.Body.String(), `value="knowledge-catalog/create_entry_group" checked`) {
		t.Errorf("failed save lost submitted MCP selection:\n%s", wBadSave.Body.String())
	}
	if !strings.Contains(wBadSave.Body.String(), `value="custom/read_doc" checked`) {
		t.Errorf("failed save lost unlisted MCP selection:\n%s", wBadSave.Body.String())
	}
	if strings.Contains(wBadSave.Body.String(), `value="knowledge-catalog/search_entries" checked`) {
		t.Errorf("failed save kept old MCP selection instead of submitted set")
	}

	// Rejected agent-model submission with a credential does not echo the credential back into HTML.
	s.state.Agent.Hydrator = "gemini-4-hydrogen-high"
	synCred := "ghp_" + strings.Repeat("Z9", 18)
	s.err = errors.New("invalid hydrator model")
	wCredSave := f.post(t, key+"setup/agent-model", url.Values{"hydrator": {synCred}}, nil)
	if wCredSave.Code != http.StatusConflict || strings.Contains(wCredSave.Body.String(), synCred) {
		t.Fatalf("rejected agent-model leaked credential into HTML response (status=%d)", wCredSave.Code)
	}
	if !strings.Contains(wCredSave.Body.String(), `value="gemini-4-hydrogen-high"`) {
		t.Errorf("rejected agent-model did not retain saved hydrator model value")
	}
	s.err = errors.New("invalid mcp tool")
	if wBadSync := f.post(t, key+"setup/hydrator/mcp/sync", nil, nil); wBadSync.Code != http.StatusConflict || !strings.Contains(wBadSync.Body.String(), "invalid mcp tool") {
		t.Fatalf("invalid POST setup/hydrator/mcp/sync = %d", wBadSync.Code)
	}

	f.page.Setup.HydratorMCP = nil
	if wNoSave := f.post(t, key+"setup/hydrator/mcp", nil, nil); wNoSave.Code != http.StatusNotFound {
		t.Fatalf("POST setup/hydrator/mcp without handler = %d, want 404", wNoSave.Code)
	}
	f.page.Setup.HydratorMCPSync = nil
	if wNoSync := f.post(t, key+"setup/hydrator/mcp/sync", nil, nil); wNoSync.Code != http.StatusNotFound {
		t.Fatalf("POST setup/hydrator/mcp/sync without handler = %d, want 404", wNoSync.Code)
	}
}
