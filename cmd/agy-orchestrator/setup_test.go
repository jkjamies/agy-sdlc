package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/launchd"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/notify"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/page"
	"github.com/jkjamies/agy-sdlc/internal/platform/app"
	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/jkjamies/agy-sdlc/internal/platform/githubauth"
)

// setupEnv is sharedEnv with global GitHub defaults, one account jkjamies-app
// whose GitHub is api, an orchestrator config taking demo's issues, and a
// second repo, other.
func setupEnv(t *testing.T, api string) (*env, *setup) {
	t.Helper()
	e, root := sharedEnv(t)
	if err := os.WriteFile(e.appPath, []byte(`{"review_bots": ["coderabbitai[bot]"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	acctDir := app.AccountsDir(e.appPath)
	if err := os.MkdirAll(acctDir, 0o700); err != nil {
		t.Fatal(err)
	}
	acctCfg := map[string]any{"id": "jkjamies-app", "client_id": "Iv1.test", "owner": "jkjamies", "login": filepath.Join(root, "login.json")}
	if api != "" {
		acctCfg["api"], acctCfg["web"] = api, api
	}
	b, _ := json.Marshal(acctCfg)
	if err := os.WriteFile(app.AccountPath(e.appPath, "jkjamies-app"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	orch := `{"github": [
		{"repo": "demo", "account": "jkjamies-app", "clone_url": "` + filepath.Join(root, "missing.git") + `", "base_branch": "main", "checks": [{"name": "t", "command": ["true"]}]},
		{"repo": "other", "account": "jkjamies-app", "full_name": "jkjamies/Other", "off": true, "clone_url": "git@github.com:jkjamies/Other.git", "base_branch": "main", "checks": [{"name": "test", "command": ["go", "test", "./..."]}], "reviewers": ["octocat"], "ignore_checks": ["e2e"], "sandbox_checks": true}
	], "every": "5m", "approval": {"skip": ["docs:low"]}}`
	if err := os.WriteFile(e.orchPath, []byte(orch), 0o600); err != nil {
		t.Fatal(err)
	}
	return e, &setup{e: e}
}

func soleAccount(t *testing.T, e *env) app.Config {
	t.Helper()
	reg, err := e.registry()
	if err != nil {
		t.Fatal(err)
	}
	id, err := reg.DefaultAccountID()
	if err != nil {
		t.Fatal(err)
	}
	ac, err := reg.ResolveAccount(id)
	if err != nil {
		t.Fatal(err)
	}
	return e.applySingleLoginOverride(ac, len(reg.Order))
}

func saveLogin(t *testing.T, e *env, login string) {
	t.Helper()
	ac := soleAccount(t, e)
	accTok := "ghu" + "_test"
	refTok := "ghr" + "_test"
	err := githubauth.Store{Path: ac.LoginPath()}.Save(githubauth.Tokens{Login: login, ID: 1, Access: accTok,
		AccessExpires: time.Now().Add(8 * time.Hour), Refresh: refTok, RefreshExpires: time.Now().Add(180 * 24 * time.Hour)})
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
	srv := fakeRepos(t, nil, nil)
	e, s := setupEnv(t, srv.URL)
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
	ac := soleAccount(t, e)
	if info, err := os.Stat(ac.LoginPath()); err != nil || info.Mode().Perm() != 0o600 {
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

func TestALoginThatIsntTheOwnersIsRefused(t *testing.T) {
	srv := loginServer(t)
	e, s := setupEnv(t, srv.URL)
	ac := soleAccount(t, e)
	// The account config names someone else as the owner.
	acctPath := app.AccountPath(e.appPath, "jkjamies-app")
	b, _ := os.ReadFile(acctPath)
	if err := os.WriteFile(acctPath, []byte(strings.Replace(string(b), `"jkjamies"`, `"someone"`, 1)), 0o600); err != nil {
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
	args := []string{"--orchestrator", e.orchPath, "--app", e.appPath, "--state", e.stateRoot,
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

func TestAModeRefusalDoesntRepeatWhatWasTyped(t *testing.T) {
	e, _ := setupEnv(t, "")
	typed := "github_" + "pat_11AAAAAAA0aaaaaaaaaaaaaaaa"
	if _, err := e.setAccount("jkjamies-app", accountSettings{AuthMode: &typed}); err == nil || strings.Contains(err.Error(), typed) {
		t.Fatalf("setAccount() with a token as the mode = %v; want a refusal without it", err)
	}
}

func TestSwitchingToTokenModeDropsADeviceLoginInProgress(t *testing.T) {
	_, s := setupEnv(t, "")
	stopped := false
	s.mu.Lock()
	s.login = page.LoginState{Status: "waiting", Code: "ABCD-1234"}
	s.cancel = func() { stopped = true }
	s.logins = 1
	s.mu.Unlock()
	if _, err := s.App(t.Context(), page.AppForm{Form: page.FormMode, AuthMode: "token"}); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !stopped || s.logins != 2 || s.login.Status != "" {
		t.Fatalf("after the switch: stopped %v, logins %d, login %+v; want the device login stopped and stale", stopped, s.logins, s.login)
	}
}

func TestTheTokenFormRefusesAnEmptyTokenWithNoneSaved(t *testing.T) {
	_, s := setupEnv(t, "")
	_, err := s.App(t.Context(), page.AppForm{Form: page.FormToken, AuthMode: "token", Owner: "jkjamies"})
	if err == nil || !strings.Contains(err.Error(), "none is saved") {
		t.Fatalf("an empty token with none saved = %v; want a refusal", err)
	}
}

func TestADeviceLoginIsntSavedOnceTokenModeIsOn(t *testing.T) {
	switched := make(chan struct{})
	logins := loginServer(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/login/oauth/access_token" {
			<-switched
		}
		logins.Config.Handler.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	e, s := setupEnv(t, srv.URL)
	ac := soleAccount(t, e)
	defer s.Close()
	if err := s.StartLogin(context.Background()); err != nil {
		t.Fatal(err)
	}
	mode := app.AuthToken
	_, err := e.setAccount("jkjamies-app", accountSettings{AuthMode: &mode})
	close(switched)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for s.Login().Status == "waiting" && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if st := s.Login(); st.Status != "failed" || !strings.Contains(st.Problem, "token mode") {
		t.Fatalf("a device login finishing in token mode = %+v", st)
	}
	if _, err := os.Stat(ac.LoginPath()); !os.IsNotExist(err) {
		t.Fatalf("a device login finishing in token mode was saved: %v", err)
	}
}

func TestADeviceLoginIsntSavedOnceDestinationChanges(t *testing.T) {
	moved := make(chan struct{})
	logins := loginServer(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/login/oauth/access_token" {
			<-moved
		}
		logins.Config.Handler.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	e, s := setupEnv(t, srv.URL)
	ac := soleAccount(t, e)
	defer s.Close()
	if err := s.StartLogin(context.Background()); err != nil {
		t.Fatal(err)
	}
	newLogin := filepath.Join(filepath.Dir(ac.LoginPath()), "moved-login.json")
	_, err := e.setAccount("jkjamies-app", accountSettings{Login: &newLogin})
	close(moved)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for s.Login().Status == "waiting" && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if st := s.Login(); st.Status != "failed" || !strings.Contains(st.Problem, "login path changed") {
		t.Fatalf("a device login finishing after login path change = %+v", st)
	}
	if _, err := os.Stat(ac.LoginPath()); !os.IsNotExist(err) {
		t.Fatalf("a device login wrote to the old login path: %v", err)
	}
	if _, err := os.Stat(newLogin); !os.IsNotExist(err) {
		t.Fatalf("a device login wrote to the new login path: %v", err)
	}
}

func TestParseAppFormMapsEachFormAndRejectsInvalidInput(t *testing.T) {
	s, _, mode, err := parseAppForm(page.AppForm{Form: page.FormMode, AuthMode: " app ", ClientID: " Iv1.abc "}, 0, 0)
	if err != nil || mode != app.AuthApp || s.AuthMode == nil || *s.AuthMode != app.AuthApp || s.ClientID == nil || *s.ClientID != "Iv1.abc" {
		t.Fatalf("parseAppForm(mode) = %+v, %q, %v", s, mode, err)
	}
	s, _, mode, err = parseAppForm(page.AppForm{Form: page.FormToken, AuthMode: "token", Owner: " octocat "}, 0, 0)
	if err != nil || mode != app.AuthToken || s.Owner == nil || *s.Owner != "octocat" {
		t.Fatalf("parseAppForm(token) = %+v, %q, %v", s, mode, err)
	}
	s, d, _, err := parseAppForm(page.AppForm{Form: page.FormApp, ClientID: "Iv1.abc", Owner: "octocat", CommitAuthor: "bot", MaxRounds: ""}, 0, 5)
	if err != nil || !d.ClearMaxRounds || d.MaxRounds != nil || s.ClearMaxRounds {
		t.Fatalf("parseAppForm(app clear global rounds) = %+v, %+v, %v", s, d, err)
	}
	s, d, _, err = parseAppForm(page.AppForm{Form: page.FormApp, ClientID: "Iv1.abc", Owner: "octocat", CommitAuthor: "owner", MaxRounds: "7"}, 0, 5)
	if err != nil || d.ClearMaxRounds || d.MaxRounds == nil || *d.MaxRounds != 7 || s.ClearMaxRounds {
		t.Fatalf("parseAppForm(app change global rounds=7) = %+v, %+v, %v", s, d, err)
	}
	// Keeping an existing per-account max_rounds override preserves it on the account without mutating global defaults.
	s, d, _, err = parseAppForm(page.AppForm{Form: page.FormApp, ClientID: "Iv1.abc", Owner: "octocat", CommitAuthor: "owner", MaxRounds: "9"}, 9, 5)
	if err != nil || !d.empty() || s.ClearMaxRounds || s.MaxRounds == nil || *s.MaxRounds != 9 {
		t.Fatalf("parseAppForm(app preserve account override) = %+v, %+v, %v", s, d, err)
	}
	s, d, _, err = parseAppForm(page.AppForm{Form: page.FormApp, ClientID: "Iv1.abc", Owner: "octocat", CommitAuthor: "owner", MaxRounds: ""}, 9, 5)
	if err != nil || !d.empty() || !s.ClearMaxRounds {
		t.Fatalf("parseAppForm(app clear account override) = %+v, %+v, %v", s, d, err)
	}
	if _, _, _, err := parseAppForm(page.AppForm{Form: page.FormApp, MaxRounds: "99"}, 0, 0); err == nil {
		t.Fatal("parseAppForm(invalid rounds) succeeded; want error")
	}
	if _, _, _, err := parseAppForm(page.AppForm{Form: "bogus"}, 0, 0); err == nil {
		t.Fatal("parseAppForm(unknown form) succeeded; want error")
	}
}

func TestSetupAppPreservesAccountMaxRoundsAndRollsBackOnFailure(t *testing.T) {
	e, _ := sharedEnv(t)
	if err := os.WriteFile(e.appPath, []byte(`{"review_bots":["coderabbitai[bot]"],"max_rounds":5}`), 0o600); err != nil {
		t.Fatal(err)
	}
	writeTestAccount(t, e.appPath, "alice-app", map[string]any{"client_id": "Iv23liALICE", "owner": "alice", "commit_author": "bot", "max_rounds": 9})
	s := &setup{e: e}

	// Changing only commit_author keeps the account's max_rounds=9 override and leaves github-app.json at 5.
	if _, err := s.App(t.Context(), page.AppForm{Form: page.FormApp, ClientID: "Iv23liALICE", Owner: "alice", CommitAuthor: "owner", MaxRounds: "9"}); err != nil {
		t.Fatalf("s.App(commit author only) = %v", err)
	}
	acct, err := app.LoadAccount(app.AccountPath(e.appPath, "alice-app"))
	if err != nil || acct.CommitAuthor != "owner" || acct.MaxRounds != 9 {
		t.Fatalf("account after save = %+v, %v; want commit_author=owner and max_rounds=9 preserved", acct, err)
	}
	defs, err := app.LoadDefaults(e.appPath)
	if err != nil || defs.MaxRounds != 5 {
		t.Fatalf("defaults after save = %+v, %v; want global max_rounds=5 unchanged", defs, err)
	}

	// Clear the account override so FormApp targets global defaults, then verify failed defaults write leaves account untouched.
	if _, err := s.App(t.Context(), page.AppForm{Form: page.FormApp, ClientID: "Iv23liALICE", Owner: "alice", CommitAuthor: "owner", MaxRounds: ""}); err != nil {
		t.Fatalf("s.App(clear account override) = %v", err)
	}
	if err := os.WriteFile(e.appPath, []byte(`{not-json`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.App(t.Context(), page.AppForm{Form: page.FormApp, ClientID: "Iv23liALICE", Owner: "alice", CommitAuthor: "bot", MaxRounds: "8"}); err == nil {
		t.Fatal("s.App with corrupt github-app.json succeeded; want error")
	}
	acct, err = app.LoadAccount(app.AccountPath(e.appPath, "alice-app"))
	if err != nil || acct.CommitAuthor != "owner" {
		t.Fatalf("account after failed defaults save = %+v, %v; want commit_author still owner", acct, err)
	}

	// Restore valid defaults, then fail setAccount (invalid client_id in app mode: empty) and verify github-app.json rolls back.
	if err := os.WriteFile(e.appPath, []byte(`{"review_bots":["coderabbitai[bot]"],"max_rounds":5}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.App(t.Context(), page.AppForm{Form: page.FormApp, ClientID: "", Owner: "alice", CommitAuthor: "bot", MaxRounds: "8"}); err == nil {
		t.Fatal("s.App with missing client_id succeeded; want error")
	}
	defs, err = app.LoadDefaults(e.appPath)
	if err != nil || defs.MaxRounds != 5 {
		t.Fatalf("defaults after failed setAccount = %+v, %v; want rollback to max_rounds=5", defs, err)
	}
}

func TestMCPServerAttentionClassifiesServerStatus(t *testing.T) {
	for _, tc := range []struct {
		name      string
		srv       ctxbundle.MCPServer
		wantNeed  bool
		wantLabel string
	}{
		{name: "cached connected", srv: ctxbundle.MCPServer{Cached: true, Status: ctxbundle.MCPStatusConnected}, wantNeed: false, wantLabel: ""},
		{name: "uncached connected", srv: ctxbundle.MCPServer{Cached: false, Status: ctxbundle.MCPStatusConnected}, wantNeed: true, wantLabel: "No available tools"},
		{name: "sign in required", srv: ctxbundle.MCPServer{Cached: true, Status: "sign-in required"}, wantNeed: true, wantLabel: "sign-in required / uncached"},
		{name: "disconnected", srv: ctxbundle.MCPServer{Cached: true, Status: ctxbundle.MCPStatusDisconnected}, wantNeed: true, wantLabel: ctxbundle.MCPStatusDisconnected},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gotNeed, gotLabel := mcpServerAttention(tc.srv)
			if gotNeed != tc.wantNeed || gotLabel != tc.wantLabel {
				t.Errorf("mcpServerAttention(%+v) = (%v, %q), want (%v, %q)", tc.srv, gotNeed, gotLabel, tc.wantNeed, tc.wantLabel)
			}
		})
	}
}
