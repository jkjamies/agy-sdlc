package page

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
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
	reviews      []string // repo+ or repo-, CodeRabbit review turned on or off
	deeps        []string // repo+ or repo-, CodeRabbit deep review turned on or off
	verifies     []string // repo+ or repo-, CodeRabbit verify turned on or off
	repos        []RepoForm
	agents       []AgentModelForm
	hydrators    []HydratorForm
	hydratorMCP  []HydratorMCPForm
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
		CodeRabbitDeep: func(repo string, on bool) (string, error) {
			if s.err != nil {
				return "", s.err
			}
			for i := range s.state.Repos {
				if s.state.Repos[i].Name == repo {
					if s.state.Repos[i].CodeRabbitOff {
						return "", errors.New("CodeRabbit review is off for " + repo + ": enable it before changing deep review")
					}
					s.deeps = append(s.deeps, repo+map[bool]string{true: "+", false: "-"}[on])
					s.state.Repos[i].CodeRabbitDeepOff = !on
					return "done", nil
				}
			}
			s.deeps = append(s.deeps, repo+map[bool]string{true: "+", false: "-"}[on])
			return "done", nil
		},
		CodeRabbitVerify: func(repo string, on bool) (string, error) {
			s.verifies = append(s.verifies, repo+map[bool]string{true: "+", false: "-"}[on])
			for i := range s.state.Repos {
				if s.state.Repos[i].Name == repo {
					s.state.Repos[i].CodeRabbitVerify = on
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
		HydratorMCP: func(f HydratorMCPForm) (string, error) {
			s.hydratorMCP = append(s.hydratorMCP, f)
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
		"test: npm test", "&lt;b&gt;someone&lt;/b&gt;", "&lt;i&gt;flaky&lt;/i&gt;", "Stop taking its GitHub issues",
		`data-jira-active="1"`, `<span class="tag repo-sources-tag ok">Sources: GitHub &#43; Jira</span>`,
		`<span class="tag repo-coderabbit-tag ok">CodeRabbit: Deep</span>`,
		"Taking GitHub issues from this repo. Jira is enabled globally and routes matching tickets here.",
		`action="/` + testKey + `/setup/repo"`, "<summary>Settings</summary>",
		"General &amp; Sources", "Limits &amp; Spend", "Save settings", `form="repo-settings-kodalitywasm"`,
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
			Repos: []RepoState{{Name: "kodalitywasm", Limits: "5 check fixes · minor ≥ 2", MaxCheckFixes: "4", MinorThreshold: "3", MaxTokens: "9000000", MaxDuration: "4h0m0s", SpendTokens: "90000000", SpendReviews: "70"}},
			Agy:   AgyState{Settings: "/h/.gemini/antigravity-cli/settings.json", Missing: []string{"write_file(/h/.agy-sdlc/work/)"}}},
		file: FileView{Title: "The orchestrator config", Path: "/h/.agy-sdlc/orchestrator.json", Content: `{"github": "</textarea><script>x</script>"}`},
	}
	f.withSetup(s, false)
	key := "/" + testKey + "/"
	body := f.get(t, key+"setup").Body.String()
	for _, want := range []string{`value="Iv23li&lt;x&gt;"`, `<option value="owner" selected>`, `id="app-rounds" name="max_rounds" type="number" min="1" max="15" value="12"`,
		"5 check fixes · minor ≥ 2", `id="repo-check-fixes-kodalitywasm" name="max_check_fixes" type="number" min="0" max="10" value="4"`,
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
	// Slice from <main so assertions inspect server-rendered HTML rather than
	// string literals embedded in the inline <script> inside <head>.
	mainHTML := func(path string) string {
		t.Helper()
		raw := f.get(t, path).Body.String()
		_, after, ok := strings.Cut(raw, "<main")
		if !ok {
			t.Fatalf("GET %s missing <main", path)
		}
		return after
	}
	body := mainHTML(key + "setup?repos=all")
	for _, want := range []string{
		`<span class="tag repo-coderabbit-tag ok">CodeRabbit: Deep</span>`,
		"CLI &amp; PR Review", "Local CLI review before push (skipped on low-risk and resolve tasks) + Ready PR review.", "Turn CodeRabbit review off",
		"Deep Review", "Full PR policy on local CLI review (turn off for noisy legacy repos).", "Turn CodeRabbit CLI deep review off",
		"CodeRabbit Verify", "Turn CodeRabbit verify on", "once per medium/high-risk Ready PR",
		`action="/` + testKey + `/setup/coderabbit"`, `action="/` + testKey + `/setup/coderabbit-deep"`, `action="/` + testKey + `/setup/coderabbit-verify"`,
		`data-coderabbit-deep-off="0"`, `data-coderabbit-verify="0"`, `name="repos" value="all"`, `data-repo-view="all" aria-current="true"`, `placeholder="3"`, `empty uses <span class="mono">3</span>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("setup, CodeRabbit on, lacks %q", want)
		}
	}
	if strings.Contains(body, "CodeRabbit: Standard") || strings.Contains(body, "CodeRabbit: Off (drafts)") || strings.Contains(body, "repo-deep-card is-disabled") || strings.Contains(body, "repo-cr-limits is-dimmed") {
		t.Error("setup, default deep-on state, should not render opted-out/off pill or disabled/dimmed CodeRabbit controls")
	}
	// Every repo on the page can switch CodeRabbit review, deep review, and verify on or off in the orchestrator config.
	if n := strings.Count(body, `setup/coderabbit"`); n != 2 {
		t.Errorf("setup offers CodeRabbit review's switch %d times; want 2", n)
	}
	if n := strings.Count(body, `setup/coderabbit-deep"`); n != 2 {
		t.Errorf("setup offers CodeRabbit deep review's switch %d times; want 2", n)
	}
	if n := strings.Count(body, `setup/coderabbit-verify"`); n != 2 {
		t.Errorf("setup offers CodeRabbit verify's switch %d times; want 2", n)
	}
	// A repo a sync found, off and with nothing set, is hidden in the default set-up view unless all are asked for.
	body = mainHTML(key + "setup")
	if !strings.Contains(body, `data-repo="kodalitywasm" hidden`) || strings.Contains(body, `data-repo="gone" hidden`) || !strings.Contains(body, `href="/`+testKey+`/setup?repos=all#repos"`) {
		t.Errorf("setup by default should hide kodalitywasm (not set up) and show gone, with a pill to show all:\n%s", body)
	}
	// Opted-out deep review with review on shows the Standard warning pill and enabled Deep card.
	s.state.Repos[0].CodeRabbitDeepOff = true
	body = mainHTML(key + "setup")
	for _, want := range []string{
		`data-coderabbit-deep-off="1"`,
		`<span class="tag repo-coderabbit-tag warn">CodeRabbit: Standard</span>`,
		"Off: local CLI review runs standard diff-focused review.",
		"Turn CodeRabbit CLI deep review on",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("setup, deep off with review on, lacks %q", want)
		}
	}
	if strings.Contains(body, `data-repo="kodalitywasm" hidden`) || strings.Contains(body, "repo-deep-card is-disabled") || strings.Contains(body, "repo-cr-limits is-dimmed") {
		t.Error("setup, deep off with review on, should show kodalitywasm in set-up view with enabled Deep card and undimmed limits")
	}
	// Deep off + Verify on renders Standard + Verify.
	s.state.Repos[0].CodeRabbitVerify = true
	if body := mainHTML(key + "setup"); !strings.Contains(body, `<span class="tag repo-coderabbit-tag warn">CodeRabbit: Standard &#43; Verify</span>`) {
		t.Error("setup, deep off + verify on, lacks Standard + Verify pill")
	}
	s.state.Repos[0].CodeRabbitVerify = false
	if w := f.post(t, key+"setup/coderabbit", url.Values{"repo": {"kodalitywasm"}, "on": {"0"}, "repos": {"all"}}, nil); w.Code != http.StatusSeeOther || !strings.HasPrefix(w.Header().Get("Location"), "/"+testKey+"/setup?repos=all&said=") {
		t.Errorf("a switch from the full list = %d, back to %q; want the full list again", w.Code, w.Header().Get("Location"))
	}
	s.reviews = nil
	s.state.Repos[0].CodeRabbitOff = true
	s.state.Repos[0].CodeRabbitVerify = true
	body = mainHTML(key + "setup")
	for _, want := range []string{
		`<span class="tag repo-coderabbit-tag warn">CodeRabbit: Verify only (drafts)</span>`,
		"Off: verified changes open as drafts for you.", "Turn CodeRabbit review on",
		"repo-deep-card is-disabled", "repo-cr-limits is-dimmed", "Enable Review on this repo to configure", `aria-checked="false" disabled>`,
		"Turn CodeRabbit verify off", `data-coderabbit-verify="1"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("setup, CodeRabbit review off + verify on, lacks %q", want)
		}
	}
	if strings.Contains(body, "CodeRabbit: Standard") {
		t.Error("setup, CodeRabbit review off, should not render the Standard pill")
	}
	s.state.Repos[0].CodeRabbitVerify = false
	if body := mainHTML(key + "setup"); !strings.Contains(body, `<span class="tag repo-coderabbit-tag warn">CodeRabbit: Off (drafts)</span>`) {
		t.Error("setup, CodeRabbit review off + verify off, lacks Off (drafts) pill")
	}
	s.state.Repos[0].CodeRabbitOff = false
	s.state.Repos[0].CodeRabbitDeepOff = false
	s.state.Repos[0].CodeRabbitVerify = true
	if body := mainHTML(key + "setup"); !strings.Contains(body, `<span class="tag repo-coderabbit-tag ok">CodeRabbit: Deep &#43; Verify</span>`) {
		t.Error("setup, CodeRabbit review on + deep on + verify on, lacks Deep + Verify pill")
	}
	s.state.Repos[0].CodeRabbitOff = true
	s.state.Repos[0].CodeRabbitDeepOff = true
	if w := f.post(t, key+"setup/coderabbit-deep", url.Values{"repo": {"kodalitywasm"}, "on": {"1"}}, nil); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "CodeRabbit review is off") {
		t.Errorf("POST coderabbit-deep while review off = %d:\n%s", w.Code, w.Body)
	}
	for i, on := range []string{"0", "1"} {
		want := "kodalitywasm" + map[string]string{"0": "-", "1": "+"}[on]
		if w := f.post(t, key+"setup/coderabbit", url.Values{"repo": {"kodalitywasm"}, "on": {on}}, nil); w.Code != http.StatusSeeOther || len(s.reviews) != i+1 || s.reviews[i] != want {
			t.Errorf("POST coderabbit %s = %d, %v", on, w.Code, s.reviews)
		}
		if w := f.post(t, key+"setup/coderabbit-verify", url.Values{"repo": {"kodalitywasm"}, "on": {on}}, nil); w.Code != http.StatusSeeOther || len(s.verifies) != i+1 || s.verifies[i] != want {
			t.Errorf("POST coderabbit-verify %s = %d, %v", on, w.Code, s.verifies)
		}
	}
	// With CodeRabbit review back on after the loop, toggling coderabbit-deep succeeds.
	for i, on := range []string{"0", "1"} {
		want := "kodalitywasm" + map[string]string{"0": "-", "1": "+"}[on]
		if w := f.post(t, key+"setup/coderabbit-deep", url.Values{"repo": {"kodalitywasm"}, "on": {on}}, nil); w.Code != http.StatusSeeOther || len(s.deeps) != i+1 || s.deeps[i] != want {
			t.Errorf("POST coderabbit-deep %s = %d, %v", on, w.Code, s.deeps)
		}
	}
	if w := f.get(t, key+"setup/coderabbit"); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET setup/coderabbit = %d", w.Code)
	}
	if w := f.get(t, key+"setup/coderabbit-deep"); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET setup/coderabbit-deep = %d", w.Code)
	}
	if w := f.get(t, key+"setup/coderabbit-verify"); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET setup/coderabbit-verify = %d", w.Code)
	}
	s.err = errors.New("there is no repo config nope")
	if w := f.post(t, key+"setup/coderabbit", url.Values{"repo": {"nope"}, "on": {"0"}}, nil); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "no repo config nope") {
		t.Errorf("a refused switch = %d:\n%s", w.Code, w.Body)
	}
	if w := f.post(t, key+"setup/coderabbit-deep", url.Values{"repo": {"nope"}, "on": {"0"}}, nil); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "no repo config nope") {
		t.Errorf("a refused deep switch = %d:\n%s", w.Code, w.Body)
	}
	if w := f.post(t, key+"setup/coderabbit-verify", url.Values{"repo": {"nope"}, "on": {"1"}}, nil); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "no repo config nope") {
		t.Errorf("a refused verify switch = %d:\n%s", w.Code, w.Body)
	}
	s.err = nil
	savedDeep := f.page.Setup.CodeRabbitDeep
	f.page.Setup.CodeRabbitDeep = nil
	if w := f.post(t, key+"setup/coderabbit-deep", url.Values{"repo": {"kodalitywasm"}, "on": {"0"}}, nil); w.Code != http.StatusNotFound {
		t.Errorf("POST setup/coderabbit-deep without handler = %d; want 404", w.Code)
	}
	f.page.Setup.CodeRabbitDeep = savedDeep
	savedVerify := f.page.Setup.CodeRabbitVerify
	f.page.Setup.CodeRabbitVerify = nil
	if w := f.post(t, key+"setup/coderabbit-verify", url.Values{"repo": {"kodalitywasm"}, "on": {"1"}}, nil); w.Code != http.StatusNotFound {
		t.Errorf("POST setup/coderabbit-verify without handler = %d; want 404", w.Code)
	}
	f.page.Setup.CodeRabbitVerify = savedVerify
	form := url.Values{
		"repo":            {"kodalitywasm"},
		"base":            {"develop"},
		"model":           {"gemini-4-argon"},
		"max_check_fixes": {"6"},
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

func TestSetupBackPathAndJiraProjectionHelpers(t *testing.T) {
	t.Parallel()
	if got := setupBackPath(url.Values{}); got != "setup" {
		t.Errorf("setupBackPath(empty) = %q", got)
	}
	if got := setupBackPath(url.Values{"repos": {"starred"}, "q": {"  web  "}}); got != "setup?q=web&repos=starred" {
		t.Errorf("setupBackPath(starred+q) = %q", got)
	}
	longQ := strings.Repeat("a", maxQuery+10)
	if got := setupBackPath(url.Values{"repos": {"all"}, "q": {longQ}}); got != "setup?repos=all" {
		t.Errorf("setupBackPath(overlong q) = %q", got)
	}
	if got := clampRepoQuery("  " + longQ + "  "); len(got) != maxQuery {
		t.Errorf("len(clampRepoQuery) = %d, want %d", len(got), maxQuery)
	}

	form := parseJiraForm(url.Values{
		"site":        {"https://other.atlassian.net"},
		"email":       {"owner@example.com"},
		"projects":    {"ENG", "OPS"},
		"add_project": {"SEC"},
		"cloud_id":    {"not-a-valid-cloud-id"},
		"preview":     {"p_abc"},
	})
	if form.Projects != "ENG\nOPS" || !form.Preview || form.PreviewID != "p_abc" {
		t.Fatalf("parseJiraForm = %+v", form)
	}
	jira := JiraState{
		Site:       "https://saved.atlassian.net",
		Discovered: []tickets.JiraProject{{Key: "OLD"}},
	}
	projectJiraSetupState(&jira, nil, form, false, errors.New("refused"))
	if len(jira.Discovered) != 0 || jira.CloudID != "" || !jira.Preview || jira.Site != "https://other.atlassian.net" {
		t.Errorf("projectJiraSetupState(site changed error) = %+v", jira)
	}
	rmForm := parseJiraForm(url.Values{
		"site":           {"https://saved.atlassian.net"},
		"projects":       {"ENG\nOPS"},
		"add_project":    {"OPS, SEC"},
		"remove_project": {"OPS"},
		"do":             {"test"},
	})
	projectJiraSetupState(&jira, nil, rmForm, false, nil)
	if jira.Projects != "ENG" || jira.AddProjects != "SEC" || !jira.Preview {
		t.Errorf("projectJiraSetupState(remove preview) = %+v", jira)
	}
}
