package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/page"
	"github.com/jkjamies/agy-sdlc/internal/platform/app"
	"github.com/jkjamies/agy-sdlc/internal/platform/githubauth"
)

// loginServer plays GitHub for a login that's approved at the first poll.
func loginServer(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reply := func(v any) { json.NewEncoder(w).Encode(v) }
		switch r.URL.Path {
		case "/login/device/code":
			reply(map[string]any{"device_code": "dev", "user_code": "WDJB-MJHT",
				"verification_uri": "https://github.com/login/device", "expires_in": 900, "interval": 1})
		case "/login/oauth/access_token":
			reply(map[string]any{"access_token": "ghu_test", "expires_in": 28800,
				"refresh_token": "ghr_test", "refresh_token_expires_in": 15897600})
		case "/user":
			reply(map[string]any{"login": "jkjamies", "id": 69278911})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestLoginKeepsTheLoginWhereOnlyTheOwnerCanReadIt(t *testing.T) {
	srv := loginServer(t)
	dir := t.TempDir()
	// An App config with no private key: logging in needs the client ID alone.
	appPath := filepath.Join(dir, "github-app.json")
	cfg := map[string]any{"client_id": "Iv23liTest", "owner": "jkjamies", "web": srv.URL, "api": srv.URL}
	b, _ := json.Marshal(cfg)
	if err := os.WriteFile(appPath, b, 0o600); err != nil {
		t.Fatal(err)
	}
	loginPath := filepath.Join(dir, "secrets", "github-user.json")
	if code, err := loginCmd([]string{"--app", appPath, "--github-login", loginPath}); code != 0 || err != nil {
		t.Fatalf("login = %d, %v", code, err)
	}
	if info, err := os.Stat(loginPath); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("login file = %v, %v", info, err)
	}
	got, err := githubauth.Store{Path: loginPath}.Load()
	if err != nil || got.Login != "jkjamies" || got.Access != "ghu_test" {
		t.Fatalf("saved %v, %v", got, err)
	}
	if code, err := logoutCmd([]string{"--github-login", loginPath}); code != 0 || err != nil {
		t.Fatalf("logout = %d, %v", code, err)
	}
	if _, err := os.Stat(loginPath); !os.IsNotExist(err) {
		t.Fatalf("the login is still there after logout: %v", err)
	}
}

func TestEveryCommandUsesTheLoginTheAppConfigNames(t *testing.T) {
	srv := loginServer(t)
	dir := t.TempDir()
	loginPath := filepath.Join(dir, "elsewhere", "login.json")
	appPath := filepath.Join(dir, "github-app.json")
	b, _ := json.Marshal(map[string]any{"client_id": "Iv23liTest", "owner": "jkjamies", "web": srv.URL, "api": srv.URL, "login": loginPath})
	if err := os.WriteFile(appPath, b, 0o600); err != nil {
		t.Fatal(err)
	}
	if code, err := loginCmd([]string{"--app", appPath}); code != 0 || err != nil {
		t.Fatalf("login = %d, %v", code, err)
	}
	if code, err := whoamiCmd([]string{"--app", appPath}); code != 0 || err != nil {
		t.Fatalf("whoami = %d, %v; it reads the login where login wrote it", code, err)
	}
	// The orchestrator acts with the same file, unless --github-login names
	// another for every command.
	e := &env{appPath: appPath}
	if ac, err := e.appConfig(); err != nil || ac.LoginPath() != loginPath {
		t.Fatalf("appConfig() = %q, %v", ac.LoginPath(), err)
	}
	e.loginPath = filepath.Join(dir, "flag.json")
	if ac, err := e.appConfig(); err != nil || ac.LoginPath() != e.loginPath {
		t.Fatalf("with --github-login, appConfig() = %q, %v", ac.LoginPath(), err)
	}
	if code, err := logoutCmd([]string{"--app", appPath}); code != 0 || err != nil {
		t.Fatalf("logout = %d, %v", code, err)
	}
	if _, err := os.Stat(loginPath); !os.IsNotExist(err) {
		t.Fatalf("the login is still there after logout: %v", err)
	}
}

func TestLogoutWithABrokenConfigForgetsNothing(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	def := filepath.Join(home, ".agy-sdlc", "secrets", "github-user.json")
	if err := (githubauth.Store{Path: def}).Save(githubauth.Tokens{Login: "jkjamies", Access: "ghu_test"}); err != nil {
		t.Fatal(err)
	}
	// It may name a login of its own, so the default isn't the one to forget.
	appPath := filepath.Join(t.TempDir(), "github-app.json")
	if err := os.WriteFile(appPath, []byte(`{"login":`), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, err := logoutCmd([]string{"--app", appPath}); code != 1 || err == nil {
		t.Fatalf("logout = %d, %v", code, err)
	}
	if _, err := os.Stat(def); err != nil {
		t.Fatalf("logout removed the default login: %v", err)
	}
}

// fakeStdin makes s the orchestrator's standard input for the rest of t.
func fakeStdin(t *testing.T, s string) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	w.WriteString(s)
	w.Close()
	stdin = r
	t.Cleanup(func() { stdin = os.Stdin })
}

func TestTokenModeLoginAndSetup(t *testing.T) {
	var userReposCalls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/user":
			auth := r.Header.Get("Authorization")
			if auth != "Bearer github_pat_good" && auth != "Bearer github_pat_second" && auth != "Bearer github_pat_unsynced" {
				http.Error(w, `{"message":"Bad credentials"}`, http.StatusUnauthorized)
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"login": "jkjamies", "id": 69278911})
		case "/user/repos":
			userReposCalls++
			if r.Header.Get("Authorization") == "Bearer github_pat_unsynced" {
				http.Error(w, `{"message":"Service Unavailable"}`, http.StatusServiceUnavailable)
				return
			}
			if r.Header.Get("Authorization") == "Bearer github_pat_second" {
				json.NewEncoder(w).Encode([]map[string]any{
					{"full_name": "jkjamies/Second", "ssh_url": "git@github.com:jkjamies/Second.git", "default_branch": "main", "private": true},
				})
				return
			}
			json.NewEncoder(w).Encode([]map[string]any{
				{"full_name": "jkjamies/Other", "ssh_url": "git@github.com:jkjamies/Other.git", "default_branch": "main", "private": true},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	home := t.TempDir()
	t.Setenv("HOME", home)
	if code, err := initCmd([]string{"--token", "--owner", "jkjamies"}); code != 0 || err != nil {
		t.Fatalf("init --token = %d, %v", code, err)
	}
	appPath := filepath.Join(home, ".agy-sdlc", "github-app.json")
	var ac map[string]any
	if b, err := os.ReadFile(appPath); err != nil || json.Unmarshal(b, &ac) != nil {
		t.Fatalf("read app config: %v", err)
	}
	ac["api"], ac["web"] = srv.URL, srv.URL
	if b, err := json.Marshal(ac); err != nil || os.WriteFile(appPath, b, 0o600) != nil {
		t.Fatal(err)
	}

	fakeStdin(t, "github_pat_good\n")
	if code, err := loginCmd([]string{"--app", appPath}); code != 0 || err != nil {
		t.Fatalf("login in token mode = %d, %v", code, err)
	}
	if code, err := whoamiCmd([]string{"--app", appPath}); code != 0 || err != nil {
		t.Fatalf("whoami in token mode = %d, %v", code, err)
	}

	_, e := newFlags("setup")
	if _, ok := e.findGitHubRepo("other"); !ok {
		t.Fatal("CLI login in token mode didn't sync repositories into orchestrator.json")
	}
	s := &setup{e: e, work: filepath.Join(home, ".agy-sdlc", "work")}
	if said, err := s.App(t.Context(), page.AppForm{Form: page.FormToken, AuthMode: "token", Owner: "jkjamies", Token: "github_pat_good"}); err != nil || !strings.Contains(said, "Verified") {
		t.Fatalf("s.App(token) = %q, %v", said, err)
	}
	tokCfg, err := app.Load(appPath)
	if err != nil {
		t.Fatal(err)
	}
	repos, err := app.NewSession(tokCfg).InstalledRepos(t.Context())
	if err != nil || len(repos) != 1 || repos[0].FullName != "jkjamies/Other" || repos[0].CloneURL != "git@github.com:jkjamies/Other.git" {
		t.Fatalf("InstalledRepos(token) = %+v, %v", repos, err)
	}
	cached := tokCfg.RepoCachePath()
	if _, err := os.Stat(cached); err != nil {
		t.Fatalf("the token's repositories weren't cached: %v", err)
	}
	callsBeforeSecond := userReposCalls
	if _, err := s.App(t.Context(), page.AppForm{Form: page.FormToken, AuthMode: "token", Owner: "jkjamies", Token: "github_pat_second"}); err != nil {
		t.Fatal(err)
	}
	if userReposCalls <= callsBeforeSecond {
		t.Fatalf("s.App(new token) didn't drop the old cache and re-sync: calls = %d", userReposCalls)
	}
	if _, ok := e.findGitHubRepo("second"); !ok {
		t.Fatal("s.App(new token) didn't sync the new token's repositories into orchestrator.json")
	}
	if said, err := s.App(t.Context(), page.AppForm{Form: page.FormToken, AuthMode: "token", Owner: "jkjamies", Token: "github_pat_unsynced"}); err != nil || !strings.Contains(said, "repo sync") {
		t.Fatalf("s.App(token with failing repo sync) = %q, %v; want retry notice", said, err)
	}
	// Put a cached listing back so CLI login with a failing sync proves the old
	// token's cache was dropped even when syncRepos fails.
	if err := os.WriteFile(cached, []byte(`{"owner":"jkjamies"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	fakeStdin(t, "github_pat_unsynced\n")
	if code, err := loginCmd([]string{"--app", appPath}); code != 0 || err != nil {
		t.Fatalf("login with unsynced token = %d, %v", code, err)
	}
	if _, err := os.Stat(cached); !os.IsNotExist(err) {
		t.Fatalf("login in token mode kept the old token's cached repositories: %v", err)
	}
	callsBeforeGood := userReposCalls
	fakeStdin(t, "github_pat_good\n")
	if code, err := loginCmd([]string{"--app", appPath}); code != 0 || err != nil {
		t.Fatalf("login with first token again = %d, %v", code, err)
	}
	if userReposCalls <= callsBeforeGood {
		t.Fatalf("CLI login in token mode didn't sync repositories: calls = %d", userReposCalls)
	}
	if _, err := os.Stat(cached); err != nil {
		t.Fatalf("CLI login in token mode didn't cache the new token's repositories: %v", err)
	}
	if code, err := repoCmd([]string{"sync", "--refresh", "--app", appPath}); code != 0 || err != nil {
		t.Fatalf("repo sync --refresh = %d, %v", code, err)
	}
	if _, err := os.Stat(cached); err != nil {
		t.Fatalf("repo sync --refresh didn't cache the listing again: %v", err)
	}
	if code, err := repoCmd([]string{"sync", "extra"}); code != 1 || err == nil {
		t.Fatalf("repo sync extra = %d, %v; want the usage", code, err)
	}
	if code, err := appCmd([]string{"set", "--mode", "token", "--owner", "jkjamies"}); code != 0 || err != nil {
		t.Fatalf("app set --mode token = %d, %v", code, err)
	}
	// Even with another owner in token mode, login --token checks the owner.
	otherOwner := filepath.Join(home, "other-owner-app.json")
	if b, err := json.Marshal(map[string]any{"auth_mode": "token", "owner": "someone-else", "api": srv.URL, "web": srv.URL}); err != nil || os.WriteFile(otherOwner, b, 0o600) != nil {
		t.Fatal(err)
	}
	fakeStdin(t, "github_pat_good\n")
	if code, err := loginCmd([]string{"--token", "--app", otherOwner}); code != 1 || err == nil || !strings.Contains(err.Error(), "someone-else") {
		t.Fatalf("login --token with non-owner token = %d, %v", code, err)
	}

	if err := os.WriteFile(tokCfg.LoginPath(), []byte(`{"login":"jkjamies","id":69278911,"access_token":"ghu_from_the_app"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if st := s.State().GitHub; st.Login != "" || !strings.Contains(st.Problem, "fine-grained") {
		t.Fatalf("State() in token mode with an App login = login %q, problem %q; want no login and why", st.Login, st.Problem)
	}
	if code, err := whoamiCmd([]string{"--app", appPath}); code != 1 || err == nil || !strings.Contains(err.Error(), "fine-grained") {
		t.Fatalf("whoami in token mode with App login = %d, %v; want refusal", code, err)
	}

	if _, err := s.App(t.Context(), page.AppForm{Form: page.FormMode, AuthMode: "app", ClientID: "Iv23liSwitched"}); err != nil {
		t.Fatalf("s.App(switch to app with a client ID) = %v", err)
	}
	switched, err := app.Load(appPath)
	if err != nil || switched.IsTokenAuth() || switched.ClientID != "Iv23liSwitched" {
		t.Fatalf("after the switch, app config = %+v, %v; want app mode with the client ID given", switched, err)
	}
	if _, err := os.Stat(tokCfg.LoginPath()); !os.IsNotExist(err) {
		t.Fatalf("switching mode didn't clear login file: %v", err)
	}
	if _, err := os.Stat(cached); !os.IsNotExist(err) {
		t.Fatalf("switching mode didn't clear cached repositories: %v", err)
	}
	if err := os.WriteFile(tokCfg.LoginPath(), []byte(`{"login":"jkjamies","id":69278911,"access_token":"github_pat_good"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, err := whoamiCmd([]string{"--app", appPath}); code != 1 || err == nil || !strings.Contains(err.Error(), "App") {
		t.Fatalf("whoami in app mode with PAT = %d, %v; want refusal", code, err)
	}
	if code, err := logoutCmd([]string{"--app", appPath}); code != 0 || err != nil {
		t.Fatalf("logout = %d, %v", code, err)
	}
	if _, err := os.Stat(cached); !os.IsNotExist(err) {
		t.Fatalf("logout kept token-repos.json: %v", err)
	}
	// When the login's parent path is a file instead of a directory, Lock fails
	// immediately and logout refuses without proceeding.
	parentFile := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(parentFile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, err := logoutCmd([]string{"--github-login", filepath.Join(parentFile, "login.json")}); code != 1 || err == nil || !strings.Contains(err.Error(), "lock the login") {
		t.Fatalf("logout with broken lock dir = %d, %v; want lock error", code, err)
	}

	// Mistakenly pasting a PAT into --client-id or Owner must never write or echo it.
	secret := "github_pat_11ABCDEF0123456789_secretvalue"
	badHome := t.TempDir()
	t.Setenv("HOME", badHome)
	if code, err := initCmd([]string{"--client-id", secret, "--owner", "jkjamies"}); code != 1 || err == nil || strings.Contains(err.Error(), secret) {
		t.Fatalf("init --client-id with PAT = %d, %v; must reject without echoing", code, err)
	}
	if _, err := os.Stat(filepath.Join(badHome, ".agy-sdlc", "github-app.json")); !os.IsNotExist(err) {
		t.Fatalf("init wrote github-app.json with a PAT in client_id: %v", err)
	}
	if _, err := s.App(t.Context(), page.AppForm{Form: page.FormToken, AuthMode: "token", Owner: secret, Token: "github_pat_good"}); err == nil || strings.Contains(err.Error(), secret) {
		t.Fatalf("s.App with PAT in Owner = %v; must reject without echoing", err)
	}

	// Non-regular login path aborts before replacing or losing anything.
	nonRegApp := filepath.Join(t.TempDir(), "token-app.json")
	if b, err := json.Marshal(map[string]any{"auth_mode": "token", "owner": "jkjamies", "api": srv.URL, "web": srv.URL}); err != nil || os.WriteFile(nonRegApp, b, 0o600) != nil {
		t.Fatal(err)
	}
	nonReg := filepath.Join(t.TempDir(), "login-dir")
	if err := os.MkdirAll(nonReg, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := saveToken(t.Context(), nonRegApp, tokCfg.GitHubApp(), "jkjamies", nonReg, "github_pat_good"); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("saveToken on directory = %v; want non-regular refusal before write", err)
	}
	// If github-app.json switches to app mode before saveToken saves, it refuses.
	if err := os.WriteFile(nonRegApp, []byte(`{"auth_mode": "app", "client_id": "Iv23liSwitched", "owner": "jkjamies"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	appLoginPath := filepath.Join(t.TempDir(), "login.json")
	if _, err := saveToken(t.Context(), nonRegApp, tokCfg.GitHubApp(), "jkjamies", appLoginPath, "github_pat_good"); err == nil || !strings.Contains(err.Error(), "switched to app mode") {
		t.Fatalf("saveToken in app mode = %v; want refusal", err)
	}
	if _, err := os.Stat(appLoginPath); !os.IsNotExist(err) {
		t.Fatalf("saveToken in app mode wrote login file: %v", err)
	}
	// If github-app.json changes owner before saveToken acquires the lock, it refuses.
	if err := os.WriteFile(nonRegApp, []byte(`{"auth_mode": "token", "owner": "newowner"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := saveToken(t.Context(), nonRegApp, tokCfg.GitHubApp(), "jkjamies", appLoginPath, "github_pat_good"); err == nil || !strings.Contains(err.Error(), "newowner") {
		t.Fatalf("saveToken after owner change = %v; want owner mismatch refusal", err)
	}
	if err := os.WriteFile(nonRegApp, []byte(`{"auth_mode": "token"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := saveToken(t.Context(), nonRegApp, tokCfg.GitHubApp(), "jkjamies", appLoginPath, "github_pat_good"); err == nil || !strings.Contains(err.Error(), "owner is required") {
		t.Fatalf("saveToken after owner removal = %v; want missing owner refusal", err)
	}
	if _, err := os.Stat(appLoginPath); !os.IsNotExist(err) {
		t.Fatalf("saveToken after owner change wrote login file: %v", err)
	}
}

func TestSetupAppRefusesBrokenConfigBeforeSendingOrSavingToken(t *testing.T) {
	asked := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked++
		json.NewEncoder(w).Encode(map[string]any{"login": "jkjamies", "id": 69278911})
	}))
	t.Cleanup(srv.Close)

	home := t.TempDir()
	t.Setenv("HOME", home)
	appPath := filepath.Join(home, ".agy-sdlc", "github-app.json")
	loginPath := filepath.Join(home, ".agy-sdlc", "secrets", "github-user.json")
	if err := os.MkdirAll(filepath.Dir(appPath), 0o700); err != nil {
		t.Fatal(err)
	}
	// A config with an insecure URL or an invalid setting must be refused
	// before sending the token or writing the login file.
	for name, raw := range map[string]string{
		"insecure web URL": `{"auth_mode": "token", "owner": "jkjamies", "api": "` + srv.URL + `", "web": "http://evil.example"}`,
		"invalid rounds":   `{"auth_mode": "token", "owner": "jkjamies", "api": "` + srv.URL + `", "web": "` + srv.URL + `", "max_rounds": 99}`,
		"broken JSON":      `{"auth_mode":`,
	} {
		if err := os.WriteFile(appPath, []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
		_, e := newFlags("setup")
		s := &setup{e: e, work: filepath.Join(home, ".agy-sdlc", "work")}
		_, err := s.App(t.Context(), page.AppForm{Form: page.FormToken, AuthMode: "token", Owner: "jkjamies", Token: "github_pat_good"})
		if err == nil {
			t.Fatalf("%s: s.App succeeded", name)
		}
		if strings.Contains(err.Error(), "ask GitHub") {
			t.Fatalf("%s: s.App tried to verify token against GitHub despite broken config: %v", name, err)
		}
		if asked != 0 {
			t.Fatalf("%s: token was sent %d times despite broken config", name, asked)
		}
		if _, err := os.Stat(loginPath); !os.IsNotExist(err) {
			t.Fatalf("%s: login file was written despite broken config: %v", name, err)
		}
	}
}

func TestLoginTokenRefusesBrokenConfigBeforeReadingOrSendingToken(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	appPath := filepath.Join(home, ".agy-sdlc", "github-app.json")
	if err := os.MkdirAll(filepath.Dir(appPath), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, raw := range map[string]string{
		"broken JSON":      `{"login":`,
		"insecure api URL": `{"owner": "jkjamies", "api": "http://evil.invalid"}`,
	} {
		if err := os.WriteFile(appPath, []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
		fakeStdin(t, "github_pat_good\n")
		code, err := loginCmd([]string{"--token", "--app", appPath})
		if code != 1 || err == nil {
			t.Fatalf("%s: login --token = %d, %v", name, code, err)
		}
		if strings.Contains(err.Error(), "ask GitHub") || strings.Contains(err.Error(), "save the login") {
			t.Fatalf("%s: login --token proceeded past config check: %v", name, err)
		}
		if left, rerr := io.ReadAll(stdin); rerr != nil || string(left) != "github_pat_good\n" {
			t.Fatalf("%s: the token was read before the config was checked: %q left, %v", name, left, rerr)
		}
	}
}

func TestAFailedGitHubSaveKeepsThePreviousLogin(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes into a read-only folder, so the config's write can't be made to fail")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/user" && r.Header.Get("Authorization") == "Bearer github_pat_new" {
			json.NewEncoder(w).Encode(map[string]any{"login": "jkjamies", "id": 69278911})
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)

	home := t.TempDir()
	t.Setenv("HOME", home)
	if code, err := initCmd([]string{"--token", "--owner", "jkjamies"}); code != 0 || err != nil {
		t.Fatalf("init --token = %d, %v", code, err)
	}
	dir := filepath.Join(home, ".agy-sdlc")
	appPath := filepath.Join(dir, "github-app.json")
	var ac map[string]any
	if b, err := os.ReadFile(appPath); err != nil || json.Unmarshal(b, &ac) != nil {
		t.Fatalf("read app config: %v", err)
	}
	ac["api"], ac["web"] = srv.URL, srv.URL
	if b, err := json.Marshal(ac); err != nil || os.WriteFile(appPath, b, 0o600) != nil {
		t.Fatal(err)
	}
	cfg, err := app.Load(appPath)
	if err != nil {
		t.Fatal(err)
	}
	old := `{"login":"jkjamies","id":69278911,"access_token":"github_pat_old"}` + "\n"
	if err := os.MkdirAll(filepath.Dir(cfg.LoginPath()), 0o700); err != nil || os.WriteFile(cfg.LoginPath(), []byte(old), 0o600) != nil {
		t.Fatal(err)
	}

	// The App config's folder refuses the config's write, after the token is saved.
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o700) })
	_, e := newFlags("setup")
	s := &setup{e: e, work: filepath.Join(dir, "work")}
	if _, err := s.App(t.Context(), page.AppForm{Form: page.FormToken, AuthMode: "token", Owner: "jkjamies", Token: "github_pat_new"}); err == nil {
		t.Fatal("s.App succeeded though the config couldn't be written")
	}
	if got, err := os.ReadFile(cfg.LoginPath()); err != nil || string(got) != old {
		t.Fatalf("login after a failed save = %q, %v; want the previous one kept", got, err)
	}
}

func TestTheFirstSwitchToTokenModeAsksOnlyForTheOwner(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	_, e := newFlags("setup")
	s := &setup{e: e, work: filepath.Join(home, ".agy-sdlc", "work")}
	_, err := s.App(t.Context(), page.AppForm{Form: page.FormMode, AuthMode: "token"})
	if err == nil || !strings.Contains(err.Error(), "--owner") || strings.Contains(err.Error(), "--client-id") {
		t.Fatalf("s.App(first switch to token mode) = %v; want only the owner asked for", err)
	}
}

func TestLoginTokenRefusesAnAppModeConfig(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	appPath := filepath.Join(home, ".agy-sdlc", "github-app.json")
	if err := os.MkdirAll(filepath.Dir(appPath), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, raw := range map[string]string{
		"with client_id":    `{"client_id": "Iv23test", "owner": "jkjamies", "api": "https://api.github.invalid"}`,
		"missing client_id": `{"owner": "jkjamies", "api": "https://api.github.invalid"}`,
	} {
		if err := os.WriteFile(appPath, []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
		fakeStdin(t, "github_pat_good\n")
		code, err := loginCmd([]string{"--token", "--app", appPath})
		if code != 1 || err == nil || !strings.Contains(err.Error(), "app set --mode token") {
			t.Fatalf("%s: login --token in app mode = %d, %v; want a refusal that says how to switch", name, code, err)
		}
		if left, rerr := io.ReadAll(stdin); rerr != nil || string(left) != "github_pat_good\n" {
			t.Fatalf("%s: the token was read in app mode: %q left, %v", name, left, rerr)
		}
	}
}

func TestAFailedRepoCacheClearRestoresThePreviousLogin(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/user" && r.Header.Get("Authorization") == "Bearer github_pat_new" {
			json.NewEncoder(w).Encode(map[string]any{"login": "jkjamies", "id": 69278911})
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)

	home := t.TempDir()
	t.Setenv("HOME", home)
	if code, err := initCmd([]string{"--token", "--owner", "jkjamies"}); code != 0 || err != nil {
		t.Fatalf("init --token = %d, %v", code, err)
	}
	appPath := filepath.Join(home, ".agy-sdlc", "github-app.json")
	var ac map[string]any
	if b, err := os.ReadFile(appPath); err != nil || json.Unmarshal(b, &ac) != nil {
		t.Fatalf("read app config: %v", err)
	}
	ac["api"], ac["web"] = srv.URL, srv.URL
	if b, err := json.Marshal(ac); err != nil || os.WriteFile(appPath, b, 0o600) != nil {
		t.Fatal(err)
	}
	cfg, err := app.Load(appPath)
	if err != nil {
		t.Fatal(err)
	}
	old := `{"login":"jkjamies","id":69278911,"access_token":"github_pat_old"}` + "\n"
	if err := os.MkdirAll(filepath.Dir(cfg.LoginPath()), 0o700); err != nil || os.WriteFile(cfg.LoginPath(), []byte(old), 0o600) != nil {
		t.Fatal(err)
	}
	// Make RepoCache.Clear fail by putting a non-empty folder at RepoCachePath.
	if err := os.MkdirAll(filepath.Join(cfg.RepoCachePath(), "busy"), 0o700); err != nil {
		t.Fatal(err)
	}
	fakeStdin(t, "github_pat_new\n")
	if code, err := loginCmd([]string{"--token", "--app", appPath}); code != 1 || err == nil {
		t.Fatalf("login --token when cache clear fails = %d, %v; want failure", code, err)
	}
	if got, err := os.ReadFile(cfg.LoginPath()); err != nil || string(got) != old {
		t.Fatalf("login after failed cache clear = %q, %v; want previous login restored", got, err)
	}
	_, e := newFlags("setup")
	s := &setup{e: e, work: filepath.Join(home, ".agy-sdlc", "work")}
	if _, err := s.App(t.Context(), page.AppForm{Form: page.FormToken, AuthMode: "token", Owner: "jkjamies", Token: "github_pat_new"}); err == nil {
		t.Fatal("s.App succeeded when cache clear failed")
	}
	if got, err := os.ReadFile(cfg.LoginPath()); err != nil || string(got) != old {
		t.Fatalf("login after s.App cache clear failure = %q, %v; want previous login restored", got, err)
	}
}

func TestLoginTokenRefusesAConfigWithNoOwner(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	appPath := filepath.Join(home, ".agy-sdlc", "github-app.json")
	if err := os.MkdirAll(filepath.Dir(appPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(appPath, []byte(`{"auth_mode": "token", "api": "https://api.github.invalid"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"--token", "--app", appPath},
		{"--app", appPath},
	} {
		fakeStdin(t, "github_pat_good\n")
		code, err := loginCmd(args)
		if code != 1 || err == nil || !strings.Contains(err.Error(), "names no owner") {
			t.Fatalf("login %v with no owner = %d, %v; want a refusal", args, code, err)
		}
		if left, rerr := io.ReadAll(stdin); rerr != nil || string(left) != "github_pat_good\n" {
			t.Fatalf("login %v read stdin despite missing owner: %q, %v", args, left, rerr)
		}
	}
}

func TestLoginRefusesInvalidOrSecretOwnerWithoutEchoingIt(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	appPath := filepath.Join(home, ".agy-sdlc", "github-app.json")
	if err := os.MkdirAll(filepath.Dir(appPath), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, secret := range map[string]string{
		"fine-grained PAT": "github_pat_11ABCDEF0123456789_secretowner",
		"classic PAT":      "ghp_0123456789abcdefghij0123456789abcdef",
		"short API key":    "AIza0123456789abcdef0123456789_abcdefgh",
		"invalid login":    "not a valid login",
	} {
		raw, err := json.Marshal(map[string]any{"auth_mode": "token", "owner": secret, "api": "https://api.github.invalid"})
		if err != nil || os.WriteFile(appPath, raw, 0o600) != nil {
			t.Fatal(err)
		}
		for _, args := range [][]string{
			{"--token", "--app", appPath},
			{"--app", appPath},
		} {
			fakeStdin(t, "github_pat_good\n")
			code, lerr := loginCmd(args)
			if code != 1 || lerr == nil || strings.Contains(lerr.Error(), secret) {
				t.Fatalf("%s (%v): login = %d, %v; want refusal without echoing owner", name, args, code, lerr)
			}
			if left, rerr := io.ReadAll(stdin); rerr != nil || string(left) != "github_pat_good\n" {
				t.Fatalf("%s (%v): login read stdin despite invalid owner: %q, %v", name, args, left, rerr)
			}
		}
	}
	if _, err := verifyOwnerToken(t.Context(), githubauth.App{API: "https://api.github.invalid"}, "github_pat_11ABCDEF0123456789_secretowner", "github_pat_good"); err == nil || strings.Contains(err.Error(), "github_pat_11ABCDEF") {
		t.Fatalf("verifyOwnerToken with secret owner = %v; want refusal without echoing owner", err)
	}
}

func TestModeSwitchClearsLoginAndCacheAndRestoresOnFailure(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if code, err := initCmd([]string{"--client-id", "Iv23liTest", "--owner", "jkjamies"}); code != 0 || err != nil {
		t.Fatalf("init = %d, %v", code, err)
	}
	appPath := filepath.Join(home, ".agy-sdlc", "github-app.json")
	cfg, err := app.Load(appPath)
	if err != nil {
		t.Fatal(err)
	}
	oldLogin := `{"login":"jkjamies","id":1,"access_token":"ghu_saved"}` + "\n"
	oldCache := `{"owner":"jkjamies"}` + "\n"
	if err := os.WriteFile(cfg.LoginPath(), []byte(oldLogin), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg.RepoCachePath(), []byte(oldCache), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. Non-regular login or cache files (such as symlinks) fail closed before removing files.
	target := filepath.Join(home, "target.json")
	if err := os.WriteFile(target, []byte(oldLogin), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(cfg.LoginPath()); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, cfg.LoginPath()); err != nil {
		t.Fatal(err)
	}
	if code, err := appCmd([]string{"set", "--mode", "token", "--app", appPath}); code != 1 || err == nil || !strings.Contains(err.Error(), "previous login") {
		t.Fatalf("app set --mode token with symlink login = %d, %v; want refusal", code, err)
	}
	if err := os.Remove(cfg.LoginPath()); err != nil || os.WriteFile(cfg.LoginPath(), []byte(oldLogin), 0o600) != nil {
		t.Fatal(err)
	}
	if err := os.Remove(cfg.RepoCachePath()); err != nil || os.Symlink(target, cfg.RepoCachePath()) != nil {
		t.Fatal(err)
	}
	if code, err := appCmd([]string{"set", "--mode", "token", "--app", appPath}); code != 1 || err == nil || !strings.Contains(err.Error(), "cached repositories") {
		t.Fatalf("app set --mode token with symlink cache = %d, %v; want refusal", code, err)
	}
	if err := os.Remove(cfg.RepoCachePath()); err != nil || os.WriteFile(cfg.RepoCachePath(), []byte(oldCache), 0o600) != nil {
		t.Fatal(err)
	}

	// 2. If writing github-app.json fails during a mode switch, both the login
	// and cached repositories are restored under the renewal lock.
	if os.Geteuid() != 0 {
		cfgDir := filepath.Dir(appPath)
		if err := os.Chmod(cfgDir, 0o500); err != nil {
			t.Fatal(err)
		}
		if code, err := appCmd([]string{"set", "--mode", "token", "--app", appPath}); code != 1 || err == nil {
			os.Chmod(cfgDir, 0o700)
			t.Fatalf("app set --mode token on read-only dir = %d, %v; want failure", code, err)
		}
		if err := os.Chmod(cfgDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if got, err := os.ReadFile(cfg.LoginPath()); err != nil || string(got) != oldLogin {
			t.Fatalf("login after failed mode switch = %q, %v; want restored", got, err)
		}
		if got, err := os.ReadFile(cfg.RepoCachePath()); err != nil || string(got) != oldCache {
			t.Fatalf("repo cache after failed mode switch = %q, %v; want restored", got, err)
		}
	}

	// 3. A committed CLI mode switch clears both files.
	if code, err := appCmd([]string{"set", "--mode", "token", "--app", appPath}); code != 0 || err != nil {
		t.Fatalf("app set --mode token = %d, %v", code, err)
	}
	if _, err := os.Stat(cfg.LoginPath()); !os.IsNotExist(err) {
		t.Fatalf("login still present after app set --mode token: %v", err)
	}
	if _, err := os.Stat(cfg.RepoCachePath()); !os.IsNotExist(err) {
		t.Fatalf("repo cache still present after app set --mode token: %v", err)
	}

	// 4. A device-flow login finishing after a switch to token mode refuses to overwrite the login.
	patLogin := `{"login":"jkjamies","id":1,"access_token":"github_pat_saved"}` + "\n"
	if err := os.WriteFile(cfg.LoginPath(), []byte(patLogin), 0o600); err != nil {
		t.Fatal(err)
	}
	err = saveDeviceLogin(t.Context(), appPath, cfg.GitHubApp(), cfg.LoginPath(), githubauth.Tokens{
		Login: "jkjamies", ID: 1, Access: "ghu_device",
	})
	if err == nil || !strings.Contains(err.Error(), "switched to token mode") {
		t.Fatalf("saveDeviceLogin in token mode = %v; want refusal", err)
	}
	if got, err := os.ReadFile(cfg.LoginPath()); err != nil || string(got) != patLogin {
		t.Fatalf("login after refused saveDeviceLogin = %q, %v; want PAT preserved", got, err)
	}
	// 5. A device-flow login finishing after the App config's owner changes refuses to overwrite.
	if err := os.WriteFile(appPath, []byte(`{"auth_mode": "app", "client_id": "Iv23liTest", "owner": "newowner"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	err = saveDeviceLogin(t.Context(), appPath, cfg.GitHubApp(), cfg.LoginPath(), githubauth.Tokens{
		Login: "jkjamies", ID: 1, Access: "ghu_device",
	})
	if err == nil || !strings.Contains(err.Error(), "newowner") {
		t.Fatalf("saveDeviceLogin after owner change = %v; want owner mismatch refusal", err)
	}
	if got, err := os.ReadFile(cfg.LoginPath()); err != nil || string(got) != patLogin {
		t.Fatalf("login after owner-mismatch saveDeviceLogin = %q, %v; want preserved", got, err)
	}
	if err := os.WriteFile(appPath, []byte(`{"auth_mode": "app", "client_id": "Iv23liTest", "owner": "not a login"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	err = saveDeviceLogin(t.Context(), appPath, cfg.GitHubApp(), cfg.LoginPath(), githubauth.Tokens{
		Login: "jkjamies", ID: 1, Access: "ghu_device",
	})
	if err == nil || !strings.Contains(err.Error(), "isn't a GitHub login") {
		t.Fatalf("saveDeviceLogin with invalid owner = %v; want invalid owner refusal", err)
	}
}
