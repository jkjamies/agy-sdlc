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
)

type setupFake struct {
	state    SetupState
	login    LoginState
	started  int
	jira     []JiraForm
	saved    []bool
	tickets  []string
	notified int
	checks   []Check
	repos    []Installed
	restarts int
	err      error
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
		Tickets: func(repo string, on bool) (string, error) {
			s.tickets = append(s.tickets, repo+map[bool]string{true: "+", false: "-"}[on])
			return "done", s.err
		},
		Installed: func(context.Context) ([]Installed, error) { return s.repos, s.err },
		Notify:    func(context.Context) (string, error) { s.notified++; return "Sent.", s.err },
		Doctor:    func(context.Context) []Check { return s.checks },
	}
	if restart {
		f.page.Setup.Restart = func() (string, error) { s.restarts++; return "Restarting.", nil }
	}
}

func TestTheSetupPageShowsHowSetupStands(t *testing.T) {
	f := newFixture()
	s := &setupFake{state: SetupState{
		GitHub: GitHubState{Login: "someone-else", Owner: "jkjamies", NotOwner: true, Renews: now.Add(time.Hour), Lasts: now.Add(30 * 24 * time.Hour)},
		Jira:   JiraState{Site: "https://acme.atlassian.net", Email: "me@acme.com", Projects: "KW=kodalitywasm", HasToken: true},
		Repos: []RepoState{{Name: "kodalitywasm", CloneURL: "git@github.com:jkjamies/KodalityWasm.git", Base: "main",
			Checks: []string{"test: npm test"}, Reviewers: []string{"<b>someone</b>"}, Tickets: true, Jira: []string{"KW"}}},
		Notify: true, Restart: true,
	}}
	f.withSetup(s, true)
	body := f.get(t, "/"+testKey+"/setup").Body.String()
	for _, want := range []string{
		"Logged in as <b>someone-else</b>", "names jkjamies as the owner",
		`value="https://acme.atlassian.net"`, `value="me@acme.com"`, "KW=kodalitywasm</textarea>", "saved</span> kept for this site, email and cloud ID",
		"test: npm test", "&lt;b&gt;someone&lt;/b&gt;", "Stop taking its issues", "Jira KW",
		`action="/` + testKey + `/setup/notify"`, `action="/` + testKey + `/setup/doctor"`, `action="/` + testKey + `/setup/restart"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the setup page lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, `type="password" value`) || strings.Contains(body, "refresh") {
		t.Error("the setup page echoes a token, or refreshes itself and loses what is typed")
	}
	// Without launchd, nothing would start it again: no restart offered.
	f.withSetup(s, false)
	s.state.Restart = false
	if body := f.get(t, "/"+testKey+"/setup").Body.String(); strings.Contains(body, "/setup/restart") {
		t.Error("a restart is offered where nothing would start the orchestrator again")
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
	if body := f.get(t, "/"+testKey+"/setup/login").Body.String(); !strings.Contains(body, "Logged in as <b>jkjamies</b>") || strings.Contains(body, "refresh") {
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
	f := newFixture()
	s := &setupFake{checks: []Check{{Status: "fail", Name: "agy", Detail: "not on PATH", Fix: "install <it>"}}}
	f.withSetup(s, true)
	const id = "0123abcd-0123-4567-89ab-0123456789ab"
	form := url.Values{"site": {"https://acme.atlassian.net"}, "email": {"me@acme.com"}, "token": {"secret"}, "projects": {"KW=kodalitywasm"},
		"cloud_id": {id}, "do": {"save"}}
	// A save leads back to setup, saying how it went.
	w := f.post(t, "/"+testKey+"/setup/jira", form, nil)
	if w.Code != http.StatusSeeOther || len(s.jira) != 1 || !s.saved[0] || s.jira[0].Token != "secret" || s.jira[0].CloudID != id {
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
	if s.saved[1] || w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `value="https://typed.atlassian.net"`) || !strings.Contains(w.Body.String(), `value="`+id+`"`) ||
		!strings.Contains(w.Body.String(), "Jira answers as Ada.") || strings.Contains(w.Body.String(), "secret") {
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
	if w.Code != http.StatusOK || s.restarts != 1 || strings.Contains(w.Body.String(), "href=") || strings.Contains(w.Body.String(), "refresh") {
		t.Errorf("POST restart = %d, %d:\n%s", w.Code, s.restarts, w.Body)
	}
	s.err = errors.New("Jira didn't take them: 401")
	if w := f.post(t, "/"+testKey+"/setup/jira", form, nil); w.Code != http.StatusConflict || strings.Contains(w.Body.String(), "secret") ||
		!strings.Contains(w.Body.String(), `value="https://typed.atlassian.net"`) {
		t.Errorf("a refused Jira = %d, keeping what was typed but never the token:\n%s", w.Code, w.Body)
	}
	// The guards hold here as everywhere.
	before := s.notified
	for name, headers := range map[string]map[string]string{"another origin": {"Origin": "https://evil.example"}, "a cross-site request": {"Sec-Fetch-Site": "cross-site"}} {
		if w := f.post(t, "/"+testKey+"/setup/notify", nil, headers); w.Code != http.StatusForbidden {
			t.Errorf("POST notify from %s = %d", name, w.Code)
		}
	}
	for _, path := range []string{"login", "jira", "tickets", "notify", "doctor", "restart"} {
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

func TestTheAppsRepositoriesShowWhatNamesThem(t *testing.T) {
	f := newFixture()
	s := &setupFake{repos: []Installed{
		{FullName: "jkjamies/KodalityWasm", Config: "kodalitywasm", Private: true},
		{FullName: "jkjamies/<script>", Starter: `{"name": "</pre><script>x</script>"}`},
	}}
	f.withSetup(s, false)
	body := f.get(t, "/"+testKey+"/setup/repos").Body.String()
	if !strings.Contains(body, "Its repo config is <b>kodalitywasm</b>") || !strings.Contains(body, "&lt;/pre&gt;&lt;script&gt;") || strings.Contains(body, "<script>") {
		t.Errorf("the App's repositories:\n%s", body)
	}
	s.err = errors.New("GitHub, as you: no login")
	if body := f.get(t, "/"+testKey+"/setup/repos").Body.String(); !strings.Contains(body, "no login") {
		t.Errorf("a failed listing says nothing:\n%s", body)
	}
}

func TestAPageWithoutSetupHasNone(t *testing.T) {
	f := newFixture()
	if w := f.get(t, "/"+testKey+"/setup"); w.Code != http.StatusNotFound {
		t.Errorf("GET setup without one = %d", w.Code)
	}
	if strings.Contains(f.get(t, "/"+testKey+"/").Body.String(), "/setup") {
		t.Error("the work page leads to a setup that isn't there")
	}
}

func TestASlowCheckGetsItsAnswerPastTheServersLimit(t *testing.T) {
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
	for _, saved := range []bool{true, false} {
		f := newFixture()
		s := &setupFake{}
		f.withSetup(s, true)
		s.state.Jira = JiraState{Site: "https://acme.atlassian.net", Email: "me@acme.com", Projects: "KW=kodalitywasm", HasToken: saved}
		body := f.get(t, "/"+testKey+"/setup").Body.String()
		replace := strings.Contains(body, "<summary>Replace the token</summary>")
		if replace != saved || strings.Contains(body, "saved</span> kept for this site") != saved || !strings.Contains(body, `id="jira-token" name="token" type="password"`) {
			t.Errorf("with a token saved %v, setup shows replace %v:\n%s", saved, replace, body)
		}
	}
}

func TestARefusedSetupActionShowsOnSetupItself(t *testing.T) {
	f := newFixture()
	s := &setupFake{err: errors.New("the notification didn't go: terminal-notifier timed out")}
	s.state.Notify = true
	f.withSetup(s, true)
	w := f.post(t, "/"+testKey+"/setup/notify", nil, nil)
	body := w.Body.String()
	if w.Code != http.StatusConflict || !strings.Contains(body, `class="banner problem"`) || !strings.Contains(body, "terminal-notifier timed out") ||
		!strings.Contains(body, "Send a test notification") {
		t.Errorf("a failed test notification = %d; want setup itself, with the reason in a banner:\n%s", w.Code, body)
	}
}
