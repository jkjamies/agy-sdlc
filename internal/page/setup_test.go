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
	reviews  []string // repo+ or repo-, CodeRabbit turned on or off
	agents   []AgentModelForm
	listed   []AgyModel
	notified int
	added    []string
	apps     []AppForm
	file     FileView
	edits    []string
	agy      int
	jiraOn   []bool
	doctors  int
	checks   []Check
	repos    []Installed
	restarts int
	stops    int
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
		CodeRabbit: func(repo string, on bool) (string, error) {
			s.reviews = append(s.reviews, repo+map[bool]string{true: "+", false: "-"}[on])
			return "done", s.err
		},
		AgentModel: func(f AgentModelForm) (string, error) {
			s.agents = append(s.agents, f)
			return "Saved how models are chosen.", s.err
		},
		AgyModels: func(context.Context) ([]AgyModel, error) { return s.listed, s.err },
		Installed: func(context.Context) ([]Installed, error) { return s.repos, s.err },
		Add: func(_ context.Context, fullName string) (string, error) {
			s.added = append(s.added, fullName)
			return "Added " + fullName + ".", s.err
		},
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
		Notify:   func(context.Context) (string, error) { s.notified++; return "Sent.", s.err },
		Doctor:   func(context.Context) []Check { s.doctors++; return s.checks },
		Stop:     func() (string, error) { s.stops++; return "Stopped.", s.err },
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
			Checks: []string{"test: npm test"}, Reviewers: []string{"<b>someone</b>"}, IgnoreChecks: []string{"e2e", "<i>flaky</i>"}, Tickets: true, Jira: []string{"KW"}}},
		Notify: true, Restart: true,
	}}
	f.withSetup(s, true)
	body := f.get(t, "/"+testKey+"/setup").Body.String()
	for _, want := range []string{
		"Logged in as <b>someone-else</b>", "names jkjamies as the owner",
		`value="https://acme.atlassian.net"`, `value="me@acme.com"`, "KW=kodalitywasm</textarea>", "saved</span> kept for this site, email and cloud ID",
		"test: npm test", "&lt;b&gt;someone&lt;/b&gt;", "Checks it ignores: e2e, &lt;i&gt;flaky&lt;/i&gt;", "Stop taking its GitHub issues", "takes its GitHub issues", "Jira KW",
		`action="/` + testKey + `/setup/notify"`, `action="/` + testKey + `/setup/doctor"`, `action="/` + testKey + `/setup/restart"`,
		`action="/` + testKey + `/setup/stop"`, "keeps the orchestrator from starting at login",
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
	if w.Code != http.StatusOK || s.restarts != 1 || strings.Contains(w.Body.String(), "href=") || strings.Contains(w.Body.String(), "refresh") {
		t.Errorf("POST restart = %d, %d:\n%s", w.Code, s.restarts, w.Body)
	}
	// Nor does a stop's, with the page gone.
	w = f.post(t, "/"+testKey+"/setup/stop", nil, nil)
	if w.Code != http.StatusOK || s.stops != 1 || !strings.Contains(w.Body.String(), "Stopped.") || strings.Contains(w.Body.String(), "href=") || strings.Contains(w.Body.String(), "refresh") {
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

func TestTheAppsRepositoriesShowWhatNamesThem(t *testing.T) {
	f := newFixture()
	s := &setupFake{repos: []Installed{
		{FullName: "jkjamies/KodalityWasm", Config: "kodalitywasm", Private: true},
		{FullName: "jkjamies/<script>"},
	}}
	f.withSetup(s, false)
	body := f.get(t, "/"+testKey+"/setup/repos").Body.String()
	if !strings.Contains(body, "Its repo config is <b>kodalitywasm</b>") || !strings.Contains(body, "&lt;script&gt;") || strings.Contains(body, "<script>") {
		t.Errorf("the App's repositories:\n%s", body)
	}
	// One that no config names has Add, which names it alone.
	if strings.Count(body, `action="/`+testKey+`/setup/add"`) != 1 || !strings.Contains(body, `name="repo" value="jkjamies/&lt;script&gt;"`) {
		t.Errorf("Add is on each repository no config names, and only there:\n%s", body)
	}
	if w := f.post(t, "/"+testKey+"/setup/add", url.Values{"repo": {"jkjamies/Other"}}, nil); w.Code != http.StatusSeeOther || len(s.added) != 1 || s.added[0] != "jkjamies/Other" {
		t.Fatalf("POST add = %d, %q", w.Code, s.added)
	} else if back := w.Header().Get("Location"); !strings.HasPrefix(back, "/"+testKey+"/setup?said=") || !strings.Contains(f.get(t, back).Body.String(), "Added jkjamies/Other.") {
		t.Errorf("an add leads to %q, which says how it went", back)
	}
	if w := f.get(t, "/"+testKey+"/setup/add"); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET setup/add = %d", w.Code)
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
	explained := strings.Contains(body, `class="banner problem"`) && strings.Contains(body, "terminal-notifier timed out")
	if w.Code != http.StatusConflict || !explained || !strings.Contains(body, "Send a test notification") {
		t.Errorf("a failed test notification = %d; want setup itself, with the reason in a banner:\n%s", w.Code, body)
	}
}

func TestTheAppFormTheEditorAndAgysRules(t *testing.T) {
	f := newFixture()
	s := &setupFake{
		state: SetupState{GitHub: GitHubState{Owner: "jkjamies", ClientID: "Iv23li<x>", CommitAuthor: "owner"},
			Repos: []RepoState{{Name: "kodalitywasm"}},
			Agy:   AgyState{Settings: "/h/.gemini/antigravity-cli/settings.json", Missing: []string{"write_file(/h/.agy-sdlc/work/)"}}},
		file: FileView{Title: "kodalitywasm's repo config", Path: "/h/.agy-sdlc/repos/kodalitywasm.json", Content: `{"name": "</textarea><script>x</script>"}`},
	}
	f.withSetup(s, false)
	key := "/" + testKey + "/"
	body := f.get(t, key+"setup").Body.String()
	for _, want := range []string{`value="Iv23li&lt;x&gt;"`, `<option value="owner" selected>`, "write_file(/h/.agy-sdlc/work/)",
		`action="/` + testKey + `/setup/agy"`, `href="/` + testKey + `/setup/edit?kind=repo&amp;name=kodalitywasm"`, `href="/` + testKey + `/setup/edit?kind=orchestrator"`} {
		if !strings.Contains(body, want) {
			t.Errorf("setup lacks %s", want)
		}
	}
	// The App form posts what was typed.
	form := url.Values{"client_id": {"Iv23liNEW"}, "owner": {"octocat"}, "commit_author": {"bot"}}
	if w := f.post(t, key+"setup/app", form, nil); w.Code != http.StatusSeeOther || len(s.apps) != 1 || s.apps[0] != (AppForm{ClientID: "Iv23liNEW", Owner: "octocat", CommitAuthor: "bot"}) {
		t.Errorf("POST app = %d, %+v", w.Code, s.apps)
	}
	// The editor shows the file as text, never as markup.
	edit := f.get(t, key+"setup/edit?kind=repo&name=kodalitywasm")
	shown := edit.Body.String()
	escaped := !strings.Contains(shown, "<script>x") && strings.Contains(shown, "&lt;/textarea&gt;&lt;script&gt;")
	if edit.Code != http.StatusOK || !escaped || !strings.Contains(shown, `name="kind" value="repo"`) {
		t.Errorf("GET edit = %d:\n%s", edit.Code, edit.Body)
	}
	// An edit it takes leads back to setup; one it refuses comes back as typed.
	typed := url.Values{"kind": {"repo"}, "name": {"kodalitywasm"}, "content": {"{\r\n  \"name\": \"kodalitywasm\"\r\n}\r\n"}}
	if w := f.post(t, key+"setup/edit", typed, nil); w.Code != http.StatusSeeOther || len(s.edits) != 1 || s.edits[0] != "repo kodalitywasm: {\n  \"name\": \"kodalitywasm\"\n}\n" {
		t.Errorf("POST edit = %d, %q; want the browser's CRLF saved as LF", w.Code, s.edits)
	}
	s.err = errors.New("clone_url is required")
	w := f.post(t, key+"setup/edit", url.Values{"kind": {"repo"}, "name": {"kodalitywasm"}, "content": {`{"typed": "<b>"}`}}, nil)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "clone_url is required") || !strings.Contains(w.Body.String(), `{&#34;typed&#34;: &#34;&lt;b&gt;&#34;}`) {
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
	f := newFixture()
	s := &setupFake{state: SetupState{Repos: []RepoState{{Name: "kodalitywasm"}, {Name: "gone", Problem: "no repo config"}}}}
	f.withSetup(s, false)
	key := "/" + testKey + "/"
	body := f.get(t, key+"setup").Body.String()
	for _, want := range []string{"CodeRabbit reviews its changes", "Turn CodeRabbit off", `action="/` + testKey + `/setup/coderabbit"`} {
		if !strings.Contains(body, want) {
			t.Errorf("setup, CodeRabbit on, lacks %q", want)
		}
	}
	// A repo whose config can't be read has nothing to switch.
	if n := strings.Count(body, "setup/coderabbit"); n != 1 {
		t.Errorf("setup offers CodeRabbit's switch %d times; once, for the repo with a config", n)
	}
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
}

func TestSetupSetsHowModelsAreChosenAndListsAgys(t *testing.T) {
	f := newFixture()
	s := &setupFake{state: SetupState{Agent: AgentModelState{Default: "gemini-3.8-flash-medium", Builtin: "gemini-3.8-flash-high",
		Rules: "feature high = gemini-4-argon\ndocs = gemini-3.8-flash-low"}}}
	f.withSetup(s, false)
	key := "/" + testKey + "/"
	body := f.get(t, key+"setup").Body.String()
	for _, want := range []string{`action="/` + testKey + `/setup/agent-model"`, `value="gemini-3.8-flash-medium"`, `placeholder="gemini-3.8-flash-high"`,
		"feature high = gemini-4-argon\ndocs = gemini-3.8-flash-low</textarea>", `href="/` + testKey + `/setup/models"`} {
		if !strings.Contains(body, want) {
			t.Errorf("setup lacks %q", want)
		}
	}
	// The form's rules come as typed, with a browser's CRLF made LF.
	w := f.post(t, key+"setup/agent-model", url.Values{"default": {"gemini-4-argon"}, "rules": {"docs = flash\r\nhigh = argon"}}, nil)
	if w.Code != http.StatusSeeOther || len(s.agents) != 1 || s.agents[0] != (AgentModelForm{Default: "gemini-4-argon", Rules: "docs = flash\nhigh = argon"}) {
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
	w = f.post(t, key+"setup/agent-model", url.Values{"default": {"gemini-4-argon"}, "rules": {"docs = flash\r\nurgent = x"}}, nil)
	if body := w.Body.String(); w.Code != http.StatusConflict || !strings.Contains(body, `value="gemini-4-argon"`) || !strings.Contains(body, "docs = flash\nurgent = x</textarea>") {
		t.Errorf("a refused save = %d:\n%s", w.Code, body)
	}
}

func TestJiraHasItsOwnOnAndOffAndReposTheirGitHubIssues(t *testing.T) {
	f := newFixture()
	s := &setupFake{state: SetupState{
		Jira:  JiraState{Site: "https://acme.atlassian.net", Email: "me@acme.com", Projects: "KW=kodalitywasm", HasToken: true},
		Repos: []RepoState{{Name: "kodalitywasm", Tickets: true, Jira: []string{"KW"}}},
	}}
	f.withSetup(s, false)
	key := "/" + testKey + "/"
	body := f.get(t, key+"setup").Body.String()
	for _, want := range []string{"takes its tickets", "Stop taking Jira tickets", `action="/` + testKey + `/setup/jira-on"`, `name="on" value="0"`,
		"takes its GitHub issues", "Stop taking its GitHub issues", ">Jira KW<"} {
		if !strings.Contains(body, want) {
			t.Errorf("setup, Jira on, lacks %q", want)
		}
	}
	s.state.Jira.Off = true
	body = f.get(t, key+"setup").Body.String()
	for _, want := range []string{">off<", "Take Jira tickets", `name="on" value="1"`, ">Jira KW, off<"} {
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
	// With no Jira set up, there is nothing to turn on or off.
	s.state.Jira = JiraState{}
	if body := f.get(t, key+"setup").Body.String(); strings.Contains(body, "setup/jira-on") {
		t.Error("setup offers Jira's on and off with no Jira set up")
	}
}
