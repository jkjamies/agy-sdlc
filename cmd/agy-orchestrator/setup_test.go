package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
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
	if st := s.State(); len(st.Accounts) != 1 || st.Accounts[0].Login != "" || st.Accounts[0].Owner != "jkjamies" || st.Accounts[0].Problem != "" {
		t.Fatalf("before a login, Accounts = %+v", st.Accounts)
	}
	saveLogin(t, e, "jkjamies")
	st := s.State()
	if len(st.Accounts) != 1 || st.Accounts[0].Login != "jkjamies" || st.Accounts[0].Renews.IsZero() || st.Accounts[0].Lasts.IsZero() || st.Accounts[0].BoundRepos != 2 {
		t.Errorf("Accounts = %+v", st.Accounts)
	}
	if len(st.Repos) != 2 || st.Repos[0].Name != "demo" || !st.Repos[0].Tickets || st.Repos[0].Account != "jkjamies-app" || st.Repos[0].AccountOwner != "jkjamies" || st.Repos[1].Name != "other" || st.Repos[1].Tickets {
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
	if st := s.Login("jkjamies-app"); st.Status != "none" {
		t.Fatalf("before a login, Login() = %+v", st)
	}
	if err := s.StartLogin(context.Background(), "jkjamies-app"); err != nil {
		t.Fatal(err)
	}
	if st := s.Login("jkjamies-app"); st.Status != "waiting" || st.Code != "WDJB-MJHT" || st.URL != "https://github.com/login/device" || st.AccountID != "jkjamies-app" {
		t.Fatalf("a login under way = %+v", st)
	}
	deadline := time.Now().Add(10 * time.Second)
	for s.Login("jkjamies-app").Status == "waiting" && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if st := s.Login("jkjamies-app"); st.Status != "done" || st.Login != "jkjamies" {
		t.Fatalf("the login ended as %+v", st)
	}
	ac := soleAccount(t, e)
	if info, err := os.Stat(ac.LoginPath()); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("the login file = %v, %v", info, err)
	}
	if st := s.State(); len(st.Accounts) != 1 || st.Accounts[0].Login != "jkjamies" {
		t.Errorf("after the login, Accounts = %+v", st.Accounts)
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
	if err := s.StartLogin(context.Background(), "jkjamies-app"); err != nil {
		t.Fatal(err)
	}
	if err := s.StartLogin(context.Background(), "jkjamies-app"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	if st := s.Login("jkjamies-app"); st.Status != "waiting" || st.Code != "BBBB-2222" {
		t.Fatalf("after a second login, Login() = %+v; want the second, still waiting", st)
	}
	// serve stopping, which calls Close, ends the login under way.
	s.Close()
	deadline := time.Now().Add(5 * time.Second)
	for s.Login("jkjamies-app").Status == "waiting" && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if st := s.Login("jkjamies-app"); st.Status != "failed" {
		t.Errorf("a login whose serve stopped = %+v", st)
	}
	// And none starts after: a page's request still on its way finds serve
	// stopped.
	if err := s.StartLogin(context.Background(), "jkjamies-app"); !errors.Is(err, errStopping) {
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
	if err := s.StartLogin(context.Background(), "jkjamies-app"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for s.Login("jkjamies-app").Status == "waiting" && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if st := s.Login("jkjamies-app"); st.Status != "failed" || !strings.Contains(st.Problem, "acts only as") {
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
	req, err := http.NewRequest(http.MethodPost, link+"api/"+action, strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", strings.TrimSuffix(link, link[strings.Index(link[len("http://"):], "/")+len("http://"):]))
	req.Header.Set("Sec-Fetch-Site", "same-origin")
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
	s.logins = map[string]*accountLogin{
		"jkjamies-app": {
			state:  page.LoginState{AccountID: "jkjamies-app", Status: "waiting", Code: "ABCD-1234"},
			cancel: func() { stopped = true },
			seq:    1,
		},
	}
	s.mu.Unlock()
	if _, err := s.AccountEdit(t.Context(), page.AccountForm{ID: "jkjamies-app", AuthMode: "token", Owner: "jkjamies"}); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	entry := s.logins["jkjamies-app"]
	if !stopped || entry.seq != 2 || entry.state.Status != "" {
		t.Fatalf("after the switch: stopped %v, entry %+v; want the device login stopped and stale", stopped, entry)
	}
}

func TestTheTokenFormRefusesAnEmptyTokenAndAppModeAccounts(t *testing.T) {
	_, s := setupEnv(t, "")
	if _, err := s.AccountToken(t.Context(), "jkjamies-app", ""); err == nil || !strings.Contains(err.Error(), "personal access token") {
		t.Fatalf("an empty token = %v; want a refusal", err)
	}
	if _, err := s.AccountToken(t.Context(), "jkjamies-app", "github_"+"pat_test"); err == nil || !strings.Contains(err.Error(), "app mode") {
		t.Fatalf("token save on app-mode account = %v; want app mode refusal", err)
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
	if err := s.StartLogin(context.Background(), "jkjamies-app"); err != nil {
		t.Fatal(err)
	}
	mode := app.AuthToken
	_, err := e.setAccount("jkjamies-app", accountSettings{AuthMode: &mode})
	close(switched)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for s.Login("jkjamies-app").Status == "waiting" && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if st := s.Login("jkjamies-app"); st.Status != "failed" || !strings.Contains(st.Problem, "token mode") {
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
	if err := s.StartLogin(context.Background(), "jkjamies-app"); err != nil {
		t.Fatal(err)
	}
	newLogin := filepath.Join(filepath.Dir(ac.LoginPath()), "moved-login.json")
	_, err := e.setAccount("jkjamies-app", accountSettings{Login: &newLogin})
	close(moved)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for s.Login("jkjamies-app").Status == "waiting" && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if st := s.Login("jkjamies-app"); st.Status != "failed" || !strings.Contains(st.Problem, "login path changed") {
		t.Fatalf("a device login finishing after login path change = %+v", st)
	}
	if _, err := os.Stat(ac.LoginPath()); !os.IsNotExist(err) {
		t.Fatalf("a device login wrote to the old login path: %v", err)
	}
	if _, err := os.Stat(newLogin); !os.IsNotExist(err) {
		t.Fatalf("a device login wrote to the new login path: %v", err)
	}
}

func TestParseAccountFormMapsCreateEditAndRejectsInvalidInput(t *testing.T) {
	id, s, err := parseAccountForm(page.AccountForm{AuthMode: " app ", ClientID: " Iv1.abc ", Owner: " octocat "}, true)
	if err != nil || id != "octocat-app" || s.AuthMode == nil || *s.AuthMode != app.AuthApp || s.ClientID == nil || *s.ClientID != "Iv1.abc" || !s.Create {
		t.Fatalf("parseAccountForm(create app) = %q, %+v, %v", id, s, err)
	}
	id, s, err = parseAccountForm(page.AccountForm{AuthMode: "token", Owner: " octocat "}, true)
	if err != nil || id != "octocat-token" || s.AuthMode == nil || *s.AuthMode != app.AuthToken || s.Owner == nil || *s.Owner != "octocat" {
		t.Fatalf("parseAccountForm(create token) = %q, %+v, %v", id, s, err)
	}
	id, s, err = parseAccountForm(page.AccountForm{ID: "octocat-app", AuthMode: "app", ClientID: "Iv1.abc", Owner: "octocat", CommitAuthor: "owner", MaxRounds: "", CapLabel: "", ReviewBots: ""}, false)
	if err != nil || id != "octocat-app" || !s.ClearMaxRounds || !s.ClearCapLabel || !s.ClearReviewBots {
		t.Fatalf("parseAccountForm(edit clear overrides) = %q, %+v, %v", id, s, err)
	}
	id, s, err = parseAccountForm(page.AccountForm{ID: "octocat-app", AuthMode: "app", ClientID: "Iv1.abc", Owner: "octocat", MaxRounds: "9", CapLabel: "needs-review", ReviewBots: "bot1, bot2"}, false)
	if err != nil || id != "octocat-app" || s.MaxRounds == nil || *s.MaxRounds != 9 || s.CapLabel == nil || *s.CapLabel != "needs-review" || s.ReviewBots == nil || len(*s.ReviewBots) != 2 {
		t.Fatalf("parseAccountForm(edit overrides) = %q, %+v, %v", id, s, err)
	}
	if _, _, err := parseAccountForm(page.AccountForm{ID: "octocat-app", AuthMode: "app", ClientID: "Iv1.abc", Owner: "octocat", MaxRounds: "99"}, false); err == nil {
		t.Fatal("parseAccountForm(invalid rounds) succeeded; want error")
	}
	if _, _, err := parseAccountForm(page.AccountForm{AuthMode: "bogus", Owner: "octocat"}, true); err == nil {
		t.Fatal("parseAccountForm(unknown mode) succeeded; want error")
	}
}

func TestSetupAccountEditDefaultsAndPageIdentityMap(t *testing.T) {
	e, _ := sharedEnv(t)
	if err := os.WriteFile(e.appPath, []byte(`{"review_bots":["coderabbitai[bot]"],"max_rounds":5}`), 0o600); err != nil {
		t.Fatal(err)
	}
	writeTestAccount(t, e.appPath, "alice-app", map[string]any{"client_id": "Iv23liALICE", "owner": "alice", "commit_author": "bot", "max_rounds": 9})
	s := &setup{e: e}

	// Editing an account preserves global defaults and updates only per-account fields.
	if _, err := s.AccountEdit(t.Context(), page.AccountForm{ID: "alice-app", AuthMode: "app", ClientID: "Iv23liALICE", Owner: "alice", CommitAuthor: "owner", MaxRounds: "9"}); err != nil {
		t.Fatalf("s.AccountEdit = %v", err)
	}
	acct, err := app.LoadAccount(app.AccountPath(e.appPath, "alice-app"))
	if err != nil || acct.CommitAuthor != "owner" || acct.MaxRounds != 9 {
		t.Fatalf("account after save = %+v, %v; want commit_author=owner and max_rounds=9 preserved", acct, err)
	}
	defs, err := app.LoadDefaults(e.appPath)
	if err != nil || defs.MaxRounds != 5 {
		t.Fatalf("defaults after save = %+v, %v; want global max_rounds=5 unchanged", defs, err)
	}
	// Updating global defaults updates github-app.json without modifying the account override.
	if _, err := s.Defaults(page.DefaultsForm{MaxRounds: "8", CapLabel: "manual-review", ReviewBots: "coderabbitai[bot], bot2"}); err != nil {
		t.Fatalf("s.Defaults = %v", err)
	}
	defs, err = app.LoadDefaults(e.appPath)
	if err != nil || defs.MaxRounds != 8 || defs.CapLabel != "manual-review" || len(defs.ReviewBots) != 2 {
		t.Fatalf("defaults after s.Defaults = %+v, %v", defs, err)
	}
	// Expired login surfaces Expired=true in State() and pageIdentityMap resolves account owners and full names.
	reg, err := e.registry()
	if err != nil {
		t.Fatal(err)
	}
	ac, err := reg.ResolveAccount("alice-app")
	if err != nil {
		t.Fatal(err)
	}
	toks := githubauth.Tokens{
		Login: "alice", Access: synthAppTok("expired01"), Refresh: "ghr" + "_expired",
		AccessExpires: time.Now().Add(-2 * time.Hour), RefreshExpires: time.Now().Add(-time.Hour),
	}
	if err := (githubauth.Store{Path: ac.LoginPath()}).Save(toks); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(e.orchPath, []byte(`{"github":[{"repo":"demo","account":"alice-app","clone_url":"https://github.com/alice/Demo.git","base_branch":"main"},{"repo":"shared","ambiguous":true,"full_name":"org/shared","clone_url":"https://github.com/org/shared.git","base_branch":"main","off":true}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	st := s.State()
	if len(st.Accounts) != 1 || !st.Accounts[0].Expired || st.Accounts[0].BoundRepos != 1 {
		t.Fatalf("State().Accounts = %+v; want Expired=true and BoundRepos=1", st.Accounts)
	}
	var sharedState page.RepoState
	for _, r := range st.Repos {
		if r.Name == "shared" {
			sharedState = r
		}
	}
	if !sharedState.Ambiguous || sharedState.FullName != "org/shared" || sharedState.Base != "main" {
		t.Fatalf("ambiguous RepoState = %+v; want FullName and Base preserved", sharedState)
	}
	idMap := e.pageIdentityMap()
	if idMap.AccountOwners["alice-app"] != "alice" || idMap.RepoAccounts["demo"] != "alice-app" || idMap.RepoFullNames["demo"] != "alice/Demo" {
		t.Fatalf("pageIdentityMap = %+v", idMap)
	}
}

func TestSetupMultiAccountEdgeCasesAndRepoAccountBinding(t *testing.T) {
	tokPat := synthPAT("setupedgepat01234")
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+tokPat {
			http.Error(w, `{"message":"Bad credentials"}`, http.StatusUnauthorized)
			return
		}
		switch {
		case r.URL.Path == "/user":
			_ = json.NewEncoder(w).Encode(map[string]any{"login": "bob_emu", "id": 42})
		case r.URL.Path == "/user/repos":
			_ = json.NewEncoder(w).Encode([]any{
				map[string]any{"full_name": "corp/svc", "clone_url": srv.URL + "/corp/svc.git", "default_branch": "main"},
			})
		case r.URL.Path == "/repos/corp/svc":
			_ = json.NewEncoder(w).Encode(map[string]any{"full_name": "corp/svc", "clone_url": srv.URL + "/corp/svc.git", "default_branch": "develop"})
		case r.URL.Path == "/repos/corp/svc/contents":
			_ = json.NewEncoder(w).Encode([]map[string]string{{"name": "go.mod", "type": "file"}})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	e, _ := sharedEnv(t)
	s := &setup{e: e}
	ctx := context.Background()

	// Empty-accounts sync and invalid ID / form validation refusals.
	if _, err := s.AccountsSyncAll(ctx); err == nil {
		t.Fatal("AccountsSyncAll with no accounts succeeded; want error")
	}
	if _, err := s.AccountAdd(ctx, page.AccountForm{AuthMode: "app", Owner: ""}); err == nil {
		t.Fatal("AccountAdd with empty owner succeeded; want error")
	}
	if _, err := s.AccountAdd(ctx, page.AccountForm{AuthMode: "app", Owner: "bob"}); err == nil {
		t.Fatal("AccountAdd in app mode without client_id succeeded; want error")
	}
	if _, err := s.AccountAdd(ctx, page.AccountForm{ID: "BAD_ID", AuthMode: "token", Owner: "bob"}); err == nil {
		t.Fatal("AccountAdd with invalid id succeeded; want error")
	}
	if _, err := s.AccountAdd(ctx, page.AccountForm{ID: "bob-app", AuthMode: "app", ClientID: "Iv23liBOB", Owner: "bob", Token: tokPat}); err == nil {
		t.Fatal("AccountAdd with token in app mode succeeded; want error")
	}
	if _, err := s.AccountRemove("BAD_ID", false, false); err == nil {
		t.Fatal("AccountRemove with invalid id succeeded; want error")
	}
	if _, err := s.AccountLogout("BAD_ID"); err == nil {
		t.Fatal("AccountLogout with invalid id succeeded; want error")
	}
	if _, err := s.AccountRefresh(ctx, "BAD_ID"); err == nil {
		t.Fatal("AccountRefresh with invalid id succeeded; want error")
	}
	if _, err := s.Defaults(page.DefaultsForm{MaxRounds: "99"}); err == nil {
		t.Fatal("Defaults with out-of-range rounds succeeded; want error")
	}

	// Adding a token-mode account with an initial PAT verifies, saves, and syncs repos.
	msg, err := s.AccountAdd(ctx, page.AccountForm{ID: "bob-pat", AuthMode: "token", Owner: "bob_emu", API: srv.URL, Web: srv.URL, Token: tokPat})
	if err != nil || !strings.Contains(msg, "bob-pat") {
		t.Fatalf("AccountAdd with PAT = %q, %v", msg, err)
	}
	// Duplicate AccountAdd is refused.
	if _, err := s.AccountAdd(ctx, page.AccountForm{ID: "bob-pat", AuthMode: "token", Owner: "bob_emu"}); err == nil {
		t.Fatal("duplicate AccountAdd succeeded; want error")
	}
	// Clearing defaults restores the documented default review_bots list in github-app.json.
	if _, err := s.Defaults(page.DefaultsForm{}); err != nil {
		t.Fatalf("Defaults(clear) = %v", err)
	}
	if defs, derr := app.LoadDefaults(e.appPath); derr != nil || !slices.Equal(defs.ReviewBots, []string{"coderabbitai[bot]"}) {
		t.Fatalf("Defaults(clear) loaded = %+v, %v; want default review_bots restored", defs, derr)
	}
	// File and SaveFile support kind=account.
	fv, err := s.File("account", "bob-pat")
	if err != nil || !strings.Contains(fv.Content, `"owner": "bob_emu"`) {
		t.Fatalf("File(account, bob-pat) = %+v, %v", fv, err)
	}
	if _, err := s.SaveFile("account", "bob-pat", fv.Content); err != nil {
		t.Fatalf("SaveFile(account, bob-pat) = %v", err)
	}
	// Interactive AccountRefresh and AccountsSyncAll refuse when orchestrator.json is missing.
	if _, err := s.AccountRefresh(ctx, "bob-pat"); err == nil {
		t.Fatal("AccountRefresh without orchestrator.json succeeded; want error")
	}
	if _, err := s.AccountsSyncAll(ctx); err == nil {
		t.Fatal("AccountsSyncAll without orchestrator.json succeeded; want error")
	}
	if err := os.WriteFile(e.orchPath, []byte(`{"github":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	// AccountRefresh and AccountsSyncAll succeed on a single signed-in account once orchestrator.json exists.
	if msg, err := s.AccountRefresh(ctx, "bob-pat"); err != nil || !strings.Contains(msg, "Refreshed repositories for account bob-pat") {
		t.Fatalf("AccountRefresh = %q, %v", msg, err)
	}
	if msg, err := s.AccountsSyncAll(ctx); err != nil || !strings.Contains(msg, "Synced repositories") {
		t.Fatalf("AccountsSyncAll = %q, %v", msg, err)
	}

	// RepoAccount and Repo account-binding validation and cross-origin re-resolution.
	if _, err := s.RepoAccount(ctx, "bad/repo", "bob-pat"); err == nil {
		t.Fatal("RepoAccount with invalid repo name succeeded; want error")
	}
	if _, err := s.RepoAccount(ctx, "svc", ""); err == nil {
		t.Fatal("RepoAccount with empty account succeeded; want error")
	}
	if _, err := s.RepoAccount(ctx, "svc", "missing-acct"); err == nil {
		t.Fatal("RepoAccount with unknown account succeeded; want error")
	}
	ambig := `{"github":[{"repo":"svc","full_name":"corp/svc","ambiguous":true,"off":true,"clone_url":"https://github.com/corp/svc.git","base_branch":"main"}]}`
	if err := os.WriteFile(e.orchPath, []byte(ambig), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Repo(page.RepoForm{Repo: "svc", Base: "main"}); err == nil || !strings.Contains(err.Error(), "multiple GitHub accounts") {
		t.Fatalf("Repo save on ambiguous repo without account = %v; want refusal", err)
	}
	if _, err := s.RepoAccount(ctx, "svc", "bob-pat"); err != nil {
		t.Fatalf("RepoAccount cross-origin bind = %v", err)
	}
	got, ok := e.findGitHubRepo("svc")
	if !ok || got.Account != "bob-pat" || got.Ambiguous || got.CloneURL != srv.URL+"/corp/svc.git" || got.BaseBranch != "develop" {
		t.Fatalf("svc after RepoAccount = %+v (ok=%v)", got, ok)
	}
	if _, err := s.Repo(page.RepoForm{Repo: "svc", Account: "bob-pat", Base: "release"}); err != nil {
		t.Fatalf("Repo save with account = %v", err)
	}
	if got, _ = e.findGitHubRepo("svc"); got.BaseBranch != "release" || got.Account != "bob-pat" {
		t.Fatalf("svc after Repo save = %+v", got)
	}
	// Explicitly submitting an empty account for a bound repo fails instead of reporting success while keeping the old binding.
	if _, err := s.Repo(page.RepoForm{Repo: "svc", AccountSet: true, Account: "", Base: "main"}); err == nil || !strings.Contains(err.Error(), "cannot be cleared") {
		t.Fatalf("Repo save clearing bound account = %v; want refusal", err)
	}
	if got, _ = e.findGitHubRepo("svc"); got.Account != "bob-pat" || got.BaseBranch != "release" {
		t.Fatalf("svc modified after refused unbind = %+v", got)
	}

	// Cross-server SSH clone URLs (including general SCP remotes with or without username) are detected,
	// while same-origin SSH overrides, local paths, and remote helpers are preserved.
	if !cloneOriginDiffers("git@github.com:corp/svc.git", "https://ghe.example.com") {
		t.Error("cloneOriginDiffers(github.com SSH, ghe.example.com) = false; want true")
	}
	if !cloneOriginDiffers("ghe-old.example:corp/svc.git", "https://ghe-new.example") {
		t.Error("cloneOriginDiffers(hostless-user SCP, ghe-new.example) = false; want true")
	}
	if !cloneOriginDiffers("deploy@ghe-old.example:corp/svc.git", "https://ghe-new.example") {
		t.Error("cloneOriginDiffers(custom-user SCP, ghe-new.example) = false; want true")
	}
	if !cloneOriginDiffers("git@[::1]:corp/svc.git", "https://ghe-new.example") {
		t.Error("cloneOriginDiffers(ipv6 SCP, ghe-new.example) = false; want true")
	}
	if !cloneOriginDiffers("git+ssh://git@github.com/corp/svc.git", "https://ghe.example.com") {
		t.Error("cloneOriginDiffers(git+ssh://, ghe.example.com) = false; want true")
	}
	if !cloneOriginDiffers("ssh://git@github.com/corp/svc.git", "https://ghe.example.com") {
		t.Error("cloneOriginDiffers(github.com ssh://, ghe.example.com) = false; want true")
	}
	if !cloneOriginDiffers("git@ghe.example.com:corp/svc.git", "") {
		t.Error("cloneOriginDiffers(ghe.example.com SSH, default github.com) = false; want true")
	}
	if cloneOriginDiffers("ghe.example.com:corp/svc.git", "https://ghe.example.com") {
		t.Error("cloneOriginDiffers(same-origin bare SCP) = true; want false")
	}
	if cloneOriginDiffers("git@ghe.example.com:corp/svc.git", "https://ghe.example.com") {
		t.Error("cloneOriginDiffers(same-origin SSH) = true; want false")
	}
	if cloneOriginDiffers("ssh://git@ghe.example.com:22/corp/svc.git", "https://ghe.example.com") {
		t.Error("cloneOriginDiffers(same-origin ssh://) = true; want false")
	}
	if cloneOriginDiffers("/tmp/local/bare.git", "https://ghe.example.com") {
		t.Error("cloneOriginDiffers(local path) = true; want false")
	}
	if cloneOriginDiffers("ext::sh -c echo", "https://ghe.example.com") {
		t.Error("cloneOriginDiffers(remote helper) = true; want false")
	}

	sshCross := `{"github":[{"repo":"svc","account":"other-acct","full_name":"corp/svc","off":true,"clone_url":"git@github.com:corp/svc.git","base_branch":"main"}]}`
	if err := os.WriteFile(e.orchPath, []byte(sshCross), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RepoAccount(ctx, "svc", "bob-pat"); err != nil {
		t.Fatalf("RepoAccount rebind from cross-server SSH URL = %v", err)
	}
	if got, _ = e.findGitHubRepo("svc"); got.Account != "bob-pat" || got.CloneURL != srv.URL+"/corp/svc.git" || got.BaseBranch != "develop" {
		t.Fatalf("svc after cross-server SSH rebind = %+v; want %s/corp/svc.git and develop", got, srv.URL)
	}
	sshMissing := `{"github":[{"repo":"missing","account":"other-acct","full_name":"corp/missing","off":true,"clone_url":"git@github.com:corp/missing.git","base_branch":"main"}]}`
	if err := os.WriteFile(e.orchPath, []byte(sshMissing), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RepoAccount(ctx, "missing", "bob-pat"); err == nil {
		t.Fatal("RepoAccount cross-server SSH rebind for unresolved repo succeeded; want error")
	}
	if got, _ = e.findGitHubRepo("missing"); got.Account != "other-acct" || got.CloneURL != "git@github.com:corp/missing.git" {
		t.Fatalf("missing modified after failed cross-server SSH rebind = %+v", got)
	}
	// Same-origin SSH override is preserved when rebinding to an account on the same host.
	writeTestAccount(t, e.appPath, "ghe-pat", map[string]any{"auth_mode": "token", "owner": "bob_emu", "api": srv.URL, "web": "https://ghe.example.com"})
	sshSame := `{"github":[{"repo":"svc","account":"other-acct","full_name":"corp/svc","off":true,"clone_url":"git@ghe.example.com:corp/svc.git","base_branch":"release"}]}`
	if err := os.WriteFile(e.orchPath, []byte(sshSame), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RepoAccount(ctx, "svc", "ghe-pat"); err != nil {
		t.Fatalf("RepoAccount same-origin SSH rebind = %v", err)
	}
	if got, _ = e.findGitHubRepo("svc"); got.Account != "ghe-pat" || got.CloneURL != "git@ghe.example.com:corp/svc.git" || got.BaseBranch != "release" {
		t.Fatalf("svc after same-origin SSH rebind = %+v; want preserved SSH clone_url and release", got)
	}
}

func TestSetupAccountReviewFixesSecurityAndConcurrencyInvariants(t *testing.T) {
	ctx := context.Background()
	tokPat := synthPAT("reviewfixpat0123")
	badPat := synthPAT("badpatrejected99")

	// T3: Rejected account IDs never echo the submitted value (e.g., pasted PAT).
	e0, _ := sharedEnv(t)
	s0 := &setup{e: e0}
	_, addIDErr := s0.AccountAdd(ctx, page.AccountForm{ID: tokPat, AuthMode: "token", Owner: "alice"})
	_, rmIDErr := s0.AccountRemove(tokPat, false, false)
	_, logoutIDErr := s0.AccountLogout(tokPat)
	_, refreshIDErr := s0.AccountRefresh(ctx, tokPat)
	_, bindIDErr := s0.RepoAccount(ctx, "svc", tokPat)
	_, fileIDErr := s0.File("account", tokPat)
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"AccountAdd", addIDErr},
		{"AccountRemove", rmIDErr},
		{"AccountLogout", logoutIDErr},
		{"AccountRefresh", refreshIDErr},
		{"RepoAccount", bindIDErr},
		{"File", fileIDErr},
	} {
		if tc.err == nil || strings.Contains(tc.err.Error(), tokPat) {
			t.Errorf("%s with PAT as account ID = %v; must reject without echoing", tc.name, tc.err)
		}
	}

	// T4: Explicit empty review_bots: [] override is surfaced as ReviewBotsMode="none" and preserved across unrelated edits.
	e4, _ := sharedEnv(t)
	if err := os.WriteFile(e4.appPath, []byte(`{"review_bots":["coderabbitai[bot]"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	writeTestAccount(t, e4.appPath, "nobots-app", map[string]any{"client_id": "Iv23liNO", "owner": "alice", "review_bots": []string{}})
	s4 := &setup{e: e4}
	st4 := s4.State()
	if len(st4.Accounts) != 1 || st4.Accounts[0].ReviewBotsMode != "none" || st4.Accounts[0].ReviewBots != "" {
		t.Fatalf("State() for review_bots:[] = %+v; want ReviewBotsMode=none", st4.Accounts)
	}
	if _, err := s4.AccountEdit(ctx, page.AccountForm{ID: "nobots-app", AuthMode: "app", ClientID: "Iv23liNO", Owner: "alice", CapLabel: "manual", ReviewBotsMode: "none"}); err != nil {
		t.Fatalf("AccountEdit preserving none review_bots = %v", err)
	}
	acct4, err := app.LoadAccount(app.AccountPath(e4.appPath, "nobots-app"))
	if err != nil || acct4.ReviewBots == nil || len(acct4.ReviewBots) != 0 || acct4.CapLabel != "manual" {
		t.Fatalf("account after unrelated edit with ReviewBotsMode=none = %+v, %v; want non-nil empty slice", acct4, err)
	}
	if _, err := s4.AccountEdit(ctx, page.AccountForm{ID: "nobots-app", AuthMode: "app", ClientID: "Iv23liNO", Owner: "alice", ReviewBotsMode: "custom", ReviewBots: ""}); err == nil {
		t.Fatal("AccountEdit with ReviewBotsMode=custom and empty list succeeded; want error")
	}
	if _, err := s4.AccountEdit(ctx, page.AccountForm{ID: "nobots-app", AuthMode: "app", ClientID: "Iv23liNO", Owner: "alice", ReviewBotsMode: "bogus"}); err == nil {
		t.Fatal("AccountEdit with bogus ReviewBotsMode succeeded; want error")
	}
	if _, err := s4.AccountEdit(ctx, page.AccountForm{ID: "nobots-app", AuthMode: "app", ClientID: "Iv23liNO", Owner: "alice", ReviewBotsMode: "inherit"}); err != nil {
		t.Fatalf("AccountEdit switching to inherit = %v", err)
	}
	if acct4, err = app.LoadAccount(app.AccountPath(e4.appPath, "nobots-app")); err != nil || acct4.ReviewBots != nil {
		t.Fatalf("account after inherit edit = %+v, %v; want nil ReviewBots", acct4, err)
	}

	// T5: setAccount with Create=true rejects an existing account inside f.Update before calling Before.
	beforeCalled := false
	modeTok := app.AuthToken
	ownerBob := "bob"
	dupSettings := accountSettings{
		Create:   true,
		AuthMode: &modeTok,
		Owner:    &ownerBob,
		Before: func(app.Config) error {
			beforeCalled = true
			return nil
		},
	}
	if _, err := e4.setAccount("nobots-app", dupSettings); err == nil || beforeCalled {
		t.Fatalf("setAccount(Create=true) on existing account = err=%v beforeCalled=%v; want rejection before Before", err, beforeCalled)
	}

	// T6: Failed AccountAdd rolls back github-app.json only when still owned; a separate Defaults save is preserved.
	var onVerifyMu sync.Mutex
	var onVerify func()
	setOnVerify := func(fn func()) {
		onVerifyMu.Lock()
		onVerify = fn
		onVerifyMu.Unlock()
	}
	verifySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		onVerifyMu.Lock()
		fn := onVerify
		onVerifyMu.Unlock()
		if fn != nil {
			fn()
		}
		if r.URL.Path == "/user" && r.Header.Get("Authorization") == "Bearer "+tokPat {
			_ = json.NewEncoder(w).Encode(map[string]any{"login": "alice", "id": 1})
			return
		}
		http.Error(w, `{"message":"Bad credentials"}`, http.StatusUnauthorized)
	}))
	t.Cleanup(verifySrv.Close)

	e6a, _ := sharedEnv(t)
	s6a := &setup{e: e6a}
	if _, err := s6a.AccountAdd(ctx, page.AccountForm{ID: "fail-pat", AuthMode: "token", Owner: "alice", API: verifySrv.URL, Web: verifySrv.URL, Token: badPat}); err == nil {
		t.Fatal("AccountAdd with bad PAT succeeded; want error")
	}
	if _, err := os.Stat(e6a.appPath); !os.IsNotExist(err) {
		t.Fatalf("owned github-app.json was not removed on failed AccountAdd: %v", err)
	}

	e6b, _ := sharedEnv(t)
	s6b := &setup{e: e6b}
	setOnVerify(func() {
		// Simulate a separate successful defaults save replacing github-app.json on disk.
		_ = writePrivate(e6b.appPath, "{\"review_bots\":[\"coderabbitai[bot]\"],\"max_rounds\":11}\n")
	})
	if _, err := s6b.AccountAdd(ctx, page.AccountForm{ID: "fail-pat", AuthMode: "token", Owner: "alice", API: verifySrv.URL, Web: verifySrv.URL, Token: badPat}); err == nil {
		t.Fatal("AccountAdd with bad PAT (replaced defaults) succeeded; want error")
	}
	setOnVerify(nil)
	if defs, derr := app.LoadDefaults(e6b.appPath); derr != nil || defs.MaxRounds != 11 {
		t.Fatalf("separate defaults save after failed AccountAdd = %+v, %v; want preserved max_rounds=11", defs, derr)
	}

	// T7: Rejected AccountEdit keeps an active waiting device login running.
	e7, _ := sharedEnv(t)
	if err := os.WriteFile(e7.appPath, []byte(`{"review_bots":["coderabbitai[bot]"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	writeTestAccount(t, e7.appPath, "alice-app", map[string]any{"client_id": "Iv23liALICE", "owner": "alice"})
	s7 := &setup{e: e7, logins: map[string]*accountLogin{}}
	flowCtx, flowCancel := context.WithCancel(ctx)
	t.Cleanup(flowCancel)
	s7.logins["alice-app"] = &accountLogin{
		state:  page.LoginState{AccountID: "alice-app", Owner: "alice", Status: "waiting", Code: "ABCD-1234"},
		cancel: flowCancel,
		seq:    1,
	}
	if _, err := s7.AccountEdit(ctx, page.AccountForm{ID: "alice-app", AuthMode: "app", ClientID: "", Owner: "alice"}); err == nil {
		t.Fatal("AccountEdit clearing required client_id succeeded; want error")
	}
	if flowCtx.Err() != nil || s7.Login("alice-app").Status != "waiting" {
		t.Fatalf("rejected AccountEdit cancelled waiting device login: ctxErr=%v state=%+v", flowCtx.Err(), s7.Login("alice-app"))
	}

	// T8: Changing a signed-in PAT account's API origin invalidates its saved login and cache; same normalized origin keeps it.
	e8, root8 := sharedEnv(t)
	if err := os.WriteFile(e8.appPath, []byte(`{"review_bots":["coderabbitai[bot]"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	login8 := filepath.Join(root8, "pat-login.json")
	cache8 := app.RepoCachePathFor(login8)
	writeTestAccount(t, e8.appPath, "work-pat", map[string]any{"auth_mode": "token", "owner": "alice", "login": login8, "api": "https://ghe-a.example.com/api/v3"})
	if err := (githubauth.Store{Path: login8}).Save(githubauth.Tokens{Login: "alice", ID: 1, Access: tokPat}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cache8, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s8 := &setup{e: e8}
	// Same normalized API origin preserves saved login.
	if _, err := s8.AccountEdit(ctx, page.AccountForm{ID: "work-pat", AuthMode: "token", Owner: "alice", API: "https://GHE-A.EXAMPLE.COM:443/api/v3/"}); err != nil {
		t.Fatalf("AccountEdit same normalized API origin = %v", err)
	}
	if _, err := os.Stat(login8); err != nil {
		t.Fatalf("login removed on unchanged normalized API origin: %v", err)
	}
	// Different API origin invalidates saved login and repo cache.
	if msg, err := s8.AccountEdit(ctx, page.AccountForm{ID: "work-pat", AuthMode: "token", Owner: "alice", API: "https://ghe-b.example.com/api/v3"}); err != nil || !strings.Contains(msg, "Log in again") {
		t.Fatalf("AccountEdit changed API origin = %q, %v", msg, err)
	}
	if _, err := os.Stat(login8); !os.IsNotExist(err) {
		t.Fatalf("login remained after API origin change: %v", err)
	}
	if _, err := os.Stat(cache8); !os.IsNotExist(err) {
		t.Fatalf("repo cache remained after API origin change: %v", err)
	}

	// T2 & T10: Setup AccountLogout uses effective multi-account login path despite --github-login,
	// preserves CLI guard, and surfaces repo-cache cleanup failures after removing login.
	e2, root2 := sharedEnv(t)
	e2.loginPath = filepath.Join(root2, "override-login.json")
	if err := os.WriteFile(e2.appPath, []byte(`{"review_bots":["coderabbitai[bot]"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	loginA := filepath.Join(root2, "login-a.json")
	loginB := filepath.Join(root2, "login-b.json")
	writeTestAccount(t, e2.appPath, "acct-a", map[string]any{"auth_mode": "token", "owner": "alice", "login": loginA})
	writeTestAccount(t, e2.appPath, "acct-b", map[string]any{"auth_mode": "token", "owner": "bob", "login": loginB})
	if err := (githubauth.Store{Path: loginB}).Save(githubauth.Tokens{Login: "bob", ID: 2, Access: tokPat}); err != nil {
		t.Fatal(err)
	}
	// CLI guard still rejects --github-login + --account in multi-account mode.
	if _, err := e2.logoutAccount("acct-b"); err == nil || !strings.Contains(err.Error(), "--github-login applies only") {
		t.Fatalf("CLI logoutAccount with --github-login in multi-account mode = %v; want guard error", err)
	}
	// Non-empty directory at cache path triggers partial-cleanup error after login removal, and retry succeeds.
	cacheB := app.RepoCachePathFor(loginB)
	if err := os.MkdirAll(filepath.Join(cacheB, "nested"), 0o700); err != nil {
		t.Fatal(err)
	}
	s2 := &setup{e: e2}
	if _, err := s2.AccountLogout("acct-b"); err == nil || !strings.Contains(err.Error(), "cached repositories") {
		t.Fatalf("AccountLogout with unremovable cache = %v; want partial-cleanup error", err)
	}
	if _, err := os.Stat(loginB); !os.IsNotExist(err) {
		t.Fatalf("login file remained after partial logout: %v", err)
	}
	if st2 := s2.State(); len(st2.Accounts) != 2 || !st2.Accounts[1].HasRepoCache {
		t.Fatalf("State() after failed cache cleanup = %+v; want HasRepoCache=true on acct-b", st2.Accounts)
	}
	if err := os.RemoveAll(cacheB); err != nil {
		t.Fatal(err)
	}
	if msg, err := s2.AccountLogout("acct-b"); err != nil || !strings.Contains(msg, "Logged out here") {
		t.Fatalf("AccountLogout retry in multi-account mode with --github-login = %q, %v", msg, err)
	}

	// T9: env.saveToken refuses to write to a stale --github-login override path if a second account is added mid-verification.
	e9, root9 := sharedEnv(t)
	e9.loginPath = filepath.Join(root9, "stale-override.json")
	if err := os.WriteFile(e9.appPath, []byte(`{"review_bots":["coderabbitai[bot]"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	acct9 := writeTestAccount(t, e9.appPath, "only-pat", map[string]any{"auth_mode": "token", "owner": "alice", "api": verifySrv.URL, "web": verifySrv.URL})
	setOnVerify(func() {
		// Concurrently add a second account before saveToken acquires the renewal lock.
		_ = os.WriteFile(app.AccountPath(e9.appPath, "second-pat"), []byte(`{"id":"second-pat","auth_mode":"token","owner":"bob"}`), 0o600)
	})
	if _, err := e9.saveToken(ctx, acct9, githubauth.App{API: verifySrv.URL, Web: verifySrv.URL}, "alice", e9.loginPath, tokPat); err == nil || !strings.Contains(err.Error(), "login path changed") {
		t.Fatalf("env.saveToken with stale override path = %v; want login path changed refusal", err)
	}
	setOnVerify(nil)
	if _, err := os.Stat(e9.loginPath); !os.IsNotExist(err) {
		t.Fatalf("stale override login was written: %v", err)
	}

	// T13: RepoAccount refuses saving a stale clone URL if the target account's web changes between resolution and save.
	e13, root13 := sharedEnv(t)
	if err := os.WriteFile(e13.appPath, []byte(`{"review_bots":["coderabbitai[bot]"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	login13 := filepath.Join(root13, "login13.json")
	var srv13 *httptest.Server
	srv13 = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/corp/svc" {
			// Mutate account web to a different host mid-resolution, before editGitHubRepos runs.
			b, _ := json.Marshal(map[string]any{"id": "moving-pat", "auth_mode": "token", "owner": "alice", "login": login13, "api": srv13.URL, "web": "https://ghe-moved.example"})
			_ = os.WriteFile(app.AccountPath(e13.appPath, "moving-pat"), b, 0o600)
			_ = json.NewEncoder(w).Encode(map[string]any{"full_name": "corp/svc", "clone_url": srv13.URL + "/corp/svc.git", "default_branch": "main"})
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv13.Close)
	writeTestAccount(t, e13.appPath, "moving-pat", map[string]any{"auth_mode": "token", "owner": "alice", "login": login13, "api": srv13.URL, "web": srv13.URL})
	if err := (githubauth.Store{Path: login13}).Save(githubauth.Tokens{Login: "alice", ID: 1, Access: tokPat}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(e13.orchPath, []byte(`{"github":[{"repo":"svc","full_name":"corp/svc","ambiguous":true,"off":true,"clone_url":"https://github.com/corp/svc.git","base_branch":"main"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s13 := &setup{e: e13}
	if _, err := s13.RepoAccount(ctx, "svc", "moving-pat"); err == nil {
		t.Fatal("RepoAccount saved stale clone URL after account web changed; want refusal")
	}
	if got, _ := e13.findGitHubRepo("svc"); !got.Ambiguous || got.Account != "" {
		t.Fatalf("svc modified after refused stale-origin RepoAccount: %+v", got)
	}
	writeTestAccount(t, e13.appPath, "moving-pat", map[string]any{"auth_mode": "token", "owner": "alice", "login": login13, "api": srv13.URL, "web": srv13.URL})
	if _, err := s13.Repo(page.RepoForm{Repo: "svc", Account: "moving-pat", AccountSet: true, Base: "main"}); err == nil {
		t.Fatal("Repo saved stale clone URL after account web changed; want refusal")
	}
	if got, _ := e13.findGitHubRepo("svc"); !got.Ambiguous || got.Account != "" {
		t.Fatalf("svc modified after refused stale-origin Repo: %+v", got)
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
