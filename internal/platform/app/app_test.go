package app

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/githubapp"
	"github.com/jkjamies/agy-sdlc/internal/platform/githubauth"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
)

func TestGitHubRepo(t *testing.T) {
	for url, want := range map[string]string{
		"git@github.com:jkjamies/KodalityWasm.git":       "jkjamies/KodalityWasm",
		"https://github.com/jkjamies/agy-sdlc":           "jkjamies/agy-sdlc",
		"https://github.com/jkjamies/agy-sdlc.git":       "jkjamies/agy-sdlc",
		"ssh://git@github.com/jkjamies/Omnivore.git":     "jkjamies/Omnivore",
		"https://github.com.evil.example/jkjamies/x.git": "",
		"git@gitlab.com:jkjamies/x.git":                  "",
		"https://github.com/jkjamies/x/../../y":          "",
		"https://github.com/../x":                        "",
	} {
		owner, repo, err := GitHubRepo(url)
		got := owner + "/" + repo
		if err != nil {
			got = ""
		}
		if got != want {
			t.Errorf("GitHubRepo(%q) = %q, want %q", url, got, want)
		}
	}
}

func TestGitHubRepoForAndHTTPSCloneURL(t *testing.T) {
	if got := HTTPSCloneURL("", "acme", "svc"); got != "https://github.com/acme/svc.git" {
		t.Fatalf("HTTPSCloneURL default = %q", got)
	}
	if got := HTTPSCloneURL("https://ghe.example.com/", "acme", "svc"); got != "https://ghe.example.com/acme/svc.git" {
		t.Fatalf("HTTPSCloneURL custom = %q", got)
	}
	owner, repo, err := GitHubRepoFor("acme/svc", "git@work-alias:acme/svc.git", "")
	if err != nil || owner != "acme" || repo != "svc" {
		t.Fatalf("GitHubRepoFor(FullName) = (%q, %q, %v)", owner, repo, err)
	}
	owner, repo, err = GitHubRepoFor("", "https://ghe.example.com/acme/svc.git", "https://ghe.example.com")
	if err != nil || owner != "acme" || repo != "svc" {
		t.Fatalf("GitHubRepoFor(custom https) = (%q, %q, %v)", owner, repo, err)
	}
	owner, repo, err = GitHubRepoFor("", "https://ghe.example.com:443/acme/svc.git", "https://ghe.example.com")
	if err != nil || owner != "acme" || repo != "svc" {
		t.Fatalf("GitHubRepoFor(default https port) = (%q, %q, %v)", owner, repo, err)
	}
	owner, repo, err = GitHubRepoFor("", "https://ghe.example.com/acme/svc.git", "https://ghe.example.com:443")
	if err != nil || owner != "acme" || repo != "svc" {
		t.Fatalf("GitHubRepoFor(web with default https port) = (%q, %q, %v)", owner, repo, err)
	}
	owner, repo, err = GitHubRepoFor("", "https://github.com:443/acme/svc.git", "")
	if err != nil || owner != "acme" || repo != "svc" {
		t.Fatalf("GitHubRepoFor(github.com default port) = (%q, %q, %v)", owner, repo, err)
	}
	owner, repo, err = GitHubRepoFor("", "http://127.0.0.1:80/acme/svc.git", "http://127.0.0.1")
	if err != nil || owner != "acme" || repo != "svc" {
		t.Fatalf("GitHubRepoFor(loopback default http port) = (%q, %q, %v)", owner, repo, err)
	}
	if _, _, err := GitHubRepoFor("", "https://ghe.example.com:8443/acme/svc.git", "https://ghe.example.com"); err == nil {
		t.Fatal("expected nondefault port mismatch error")
	}
	if _, _, err := GitHubRepoFor("", "https://github.com:8443/acme/svc.git", ""); err == nil {
		t.Fatal("expected github.com nondefault port mismatch error")
	}
	if _, _, err := GitHubRepoFor("", "http://ghe.example.com/acme/svc.git", "https://ghe.example.com"); err == nil {
		t.Fatal("expected non-loopback http mismatch error")
	}
	owner, repo, err = GitHubRepoFor("", "git@ghe.example.com:acme/svc.git", "https://ghe.example.com")
	if err != nil || owner != "acme" || repo != "svc" {
		t.Fatalf("GitHubRepoFor(custom ssh) = (%q, %q, %v)", owner, repo, err)
	}
	owner, repo, err = GitHubRepoFor("", "ssh://git@ghe.example.com/acme/svc.git", "https://ghe.example.com")
	if err != nil || owner != "acme" || repo != "svc" {
		t.Fatalf("GitHubRepoFor(custom ssh://) = (%q, %q, %v)", owner, repo, err)
	}
	if _, _, err := GitHubRepoFor("bad/name/extra", "", ""); err == nil {
		t.Fatal("expected invalid full_name error")
	}
	if _, _, err := GitHubRepoFor("", "https://other.example.com/acme/svc.git", "https://ghe.example.com"); err == nil {
		t.Fatal("expected mismatched host error")
	}
	// Conflicting full_name and clone_url must be rejected.
	for _, tc := range []struct {
		fullName string
		cloneURL string
		web      string
	}{
		{"acme/old", "https://github.com/acme/new.git", ""},
		{"acme/old", "git@github.com:acme/new.git", ""},
		{"acme/old", "https://ghe.example.com/acme/new.git", "https://ghe.example.com"},
		{"acme/old", "https://ghe.example.com/acme/new.git", ""},
		{"acme/old", "git@work-alias:acme/new.git", ""},
		{"acme/old", "ssh://git@ghe.example.com/acme/new.git", ""},
	} {
		if _, _, err := GitHubRepoFor(tc.fullName, tc.cloneURL, tc.web); err == nil {
			t.Errorf("GitHubRepoFor(%q, %q, %q) succeeded; want mismatch error", tc.fullName, tc.cloneURL, tc.web)
		}
	}
	// Non-remote local clone paths do not conflict with full_name.
	if o, r, err := GitHubRepoFor("acme/svc", "/tmp/local/bare.git", ""); err != nil || o != "acme" || r != "svc" {
		t.Fatalf("GitHubRepoFor(local path) = (%q, %q, %v), want acme/svc", o, r, err)
	}
}

func writeConfig(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "github-app.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func writeAccountFile(t *testing.T, dir, id, body string) string {
	t.Helper()
	acctDir := filepath.Join(dir, "accounts")
	if err := os.MkdirAll(acctDir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(acctDir, id+".json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func writeSingleAccountConfig(t *testing.T, id, acctBody string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	appPath := filepath.Join(dir, "github-app.json")
	if err := os.WriteFile(appPath, []byte(`{"review_bots":["coderabbitai[bot]"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	acctPath := writeAccountFile(t, dir, id, acctBody)
	return appPath, acctPath
}

func TestAppConfig(t *testing.T) {
	appPath, _ := writeSingleAccountConfig(t, "jkjamies-app", `{"id":"jkjamies-app","client_id":"Iv23test","owner":"jkjamies"}`)
	reg, err := LoadRegistry(appPath)
	if err != nil {
		t.Fatal(err)
	}
	c, err := reg.ResolveAccount("jkjamies-app")
	if err != nil {
		t.Fatal(err)
	}
	if c.MaxRounds != 5 || c.CapLabel != "needs-human" || c.CommitAuthor != "bot" || c.AccountID != "jkjamies-app" {
		t.Fatalf("defaults not applied: %+v", c)
	}
	if c.LoginPath() != ExpandHome(DefaultLoginFor("jkjamies-app")) {
		t.Fatalf("LoginPath() = %q, want %q", c.LoginPath(), ExpandHome(DefaultLoginFor("jkjamies-app")))
	}
	if (Config{}).LoginPath() != ExpandHome(DefaultLogin) {
		t.Fatalf("empty Config.LoginPath() = %q", (Config{}).LoginPath())
	}

	appPath15, _ := writeSingleAccountConfig(t, "jkjamies-app", `{"id":"jkjamies-app","client_id":"Iv23test","owner":"jkjamies","max_rounds":15}`)
	reg15, err := LoadRegistry(appPath15)
	if err != nil {
		t.Fatal(err)
	}
	if c15, err := reg15.ResolveAccount("jkjamies-app"); err != nil || c15.MaxRounds != 15 {
		t.Fatalf("ResolveAccount(max_rounds=15) = %+v, %v", c15, err)
	}

	emuPath, _ := writeSingleAccountConfig(t, "jkjamies-acme-app", `{"id":"jkjamies-acme-app","client_id":"Iv23test","owner":"jkjamies_acme"}`)
	regEMU, err := LoadRegistry(emuPath)
	if err != nil {
		t.Fatal(err)
	}
	if ce, err := regEMU.ResolveAccount("jkjamies-acme-app"); err != nil || ce.Owner != "jkjamies_acme" {
		t.Fatalf("ResolveAccount(EMU) = %+v, %v", ce, err)
	}

	customPath, _ := writeSingleAccountConfig(t, "custom-app", `{"id":"custom-app","client_id":"Iv23test","owner":"jkjamies","login":"~/elsewhere/login.json","commit_author":"owner"}`)
	regCustom, err := LoadRegistry(customPath)
	if err != nil {
		t.Fatal(err)
	}
	c, err = regCustom.ResolveAccount("custom-app")
	if err != nil || c.LoginPath() != ExpandHome("~/elsewhere/login.json") || c.CommitAuthor != "owner" || c.AuthMode != AuthApp {
		t.Fatalf("ResolveAccount(custom) = %+v, %v", c, err)
	}

	tokPath, _ := writeSingleAccountConfig(t, "jkjamies-token", `{"id":"jkjamies-token","auth_mode":"token","owner":"jkjamies"}`)
	regTok, err := LoadRegistry(tokPath)
	if err != nil {
		t.Fatal(err)
	}
	tokCfg, err := regTok.ResolveAccount("jkjamies-token")
	if err != nil || tokCfg.AuthMode != AuthToken || !tokCfg.IsTokenAuth() || tokCfg.CommitAuthor != "owner" {
		t.Fatalf("ResolveAccount(token) = %+v, %v", tokCfg, err)
	}
	tokSess := NewSession(tokCfg)
	if got := tokSess.CommitAuthor(); got != "owner" {
		t.Fatalf("CommitAuthor(token) = %q, want owner", got)
	}
	if bot, err := tokSess.Bot(t.Context(), githubapp.Client{}); err != nil || bot.Login != "" {
		t.Fatalf("Bot(token) = %+v, %v", bot, err)
	}
	badLogin := filepath.Join(t.TempDir(), "github-user-jkjamies-token.json")
	classicTok := "ghp" + "_classic"
	if err := (githubauth.Store{Path: badLogin}).Save(githubauth.Tokens{Login: "jkjamies", ID: 1, Access: classicTok}); err != nil {
		t.Fatal(err)
	}
	tokCfg.Login = badLogin
	if _, _, err := NewSession(tokCfg).Client(t.Context()); err == nil {
		t.Fatal("Client(token) accepted a non-fine-grained token")
	}
	appSess := NewSession(c)
	if got := appSess.CommitAuthor(); got != "owner" {
		t.Fatalf("CommitAuthor(app) = %q, want owner", got)
	}
}

func TestAppConfigChecksItsSettings(t *testing.T) {
	for name, body := range map[string]string{
		"no owner":             `{"id":"a","client_id":"Iv23test"}`,
		"no client ID":         `{"id":"a","owner":"jkjamies"}`,
		"an unknown author":    `{"id":"a","client_id":"Iv23test","owner":"jkjamies","commit_author":"agent"}`,
		"a plain-http API":     `{"id":"a","client_id":"Iv23test","owner":"jkjamies","api":"http://github.example.com"}`,
		"a plain-http login":   `{"id":"a","client_id":"Iv23test","owner":"jkjamies","web":"http://github.example.com"}`,
		"a name for the owner": `{"id":"a","client_id":"Iv23test","owner":"Mona Lisa"}`,
		"an unknown auth mode": `{"id":"a","auth_mode":"oauth","owner":"jkjamies"}`,
		"max_rounds too high":  `{"id":"a","client_id":"Iv23test","owner":"jkjamies","max_rounds":16}`,
		"max_rounds negative":  `{"id":"a","client_id":"Iv23test","owner":"jkjamies","max_rounds":-1}`,
		"unknown field":        `{"id":"a","client_id":"Iv23test","owner":"jkjamies","private_key":"x"}`,
	} {
		_, acctPath := writeSingleAccountConfig(t, "a", body)
		if _, err := LoadAccount(acctPath); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	secret := "github_" + "pat_secret12345678901234567890"
	for _, body := range []string{
		`{"id":"a","auth_mode":"` + secret + `","owner":"jkjamies"}`,
		`{"id":"a","client_id":"` + secret + `","owner":"jkjamies"}`,
		`{"id":"a","client_id":"Iv23test","owner":"` + secret + `"}`,
		`{"id":"a","client_id":"Iv23test","owner":"jkjamies","commit_author":"` + secret + `"}`,
		`{"id":"a","client_id":"Iv23test","owner":"jkjamies","api":"http://` + secret + `.example.com"}`,
	} {
		_, acctPath := writeSingleAccountConfig(t, "a", body)
		if _, err := LoadAccount(acctPath); err == nil || strings.Contains(err.Error(), secret) {
			t.Errorf("LoadAccount(%s) = %v; must reject without echoing secret value", body, err)
		}
	}
}

func TestTheGuardFindsTheOwnersCredentials(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	none := filepath.Join(t.TempDir(), "missing.json")
	login := filepath.Join(t.TempDir(), "github-user-alice-app.json")
	if err := os.WriteFile(login, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, ok := ReadableSecret(none, login); !ok || got != login {
		t.Fatalf("ReadableSecret() = %q, %v; a login it is told of and can read must be found", got, ok)
	}
	if _, ok := ReadableSecret(none, filepath.Join(t.TempDir(), "absent.json")); ok {
		t.Fatal("a login that isn't there was found")
	}
	// An account config names a custom login path.
	appPath, _ := writeSingleAccountConfig(t, "alice-app", `{"id":"alice-app","client_id":"Iv23test","owner":"alice","login":"`+login+`"}`)
	if got, ok := ReadableSecret(appPath); !ok || got != login {
		t.Errorf("ReadableSecret() = %q, %v; missed the login the account config names", got, ok)
	}
	// Another account's adjacent token repo cache is also detected.
	secondDir := t.TempDir()
	secondLogin := filepath.Join(secondDir, "github-user-bob-token.json")
	secondCache := RepoCachePathFor(secondLogin)
	if err := os.WriteFile(secondCache, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	appPath2, _ := writeSingleAccountConfig(t, "bob-token", `{"id":"bob-token","auth_mode":"token","owner":"bob","login":"`+secondLogin+`"}`)
	if got, ok := ReadableSecret(appPath2); !ok || got != secondCache {
		t.Errorf("ReadableSecret() = %q, %v; missed the account's token repo cache", got, ok)
	}
	// And a default per-account login under ~/.agy-sdlc/secrets is found.
	def := ExpandHome(DefaultLoginFor("charlie-app"))
	if err := os.MkdirAll(filepath.Dir(def), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(def, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, ok := ReadableSecret(none); !ok || got != def {
		t.Fatalf("ReadableSecret() = %q, %v; per-account login in default secrets dir must be found", got, ok)
	}
}

func TestATildeInTheConfigIsItsOwnersHome(t *testing.T) {
	// HOME says one thing; the config's owner, this user, has another home
	// in the user database. The login's path follows the owner.
	t.Setenv("HOME", t.TempDir())
	cfg := filepath.Join(t.TempDir(), "github-app.json")
	if err := os.WriteFile(cfg, []byte(`{"review_bots":["coderabbitai[bot]"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	me, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	if got := ownerHome(cfg); got != me.HomeDir {
		t.Fatalf("ownerHome() = %q, want the owner's home %q, not $HOME", got, me.HomeDir)
	}
	if got := expandFor("~/a/b.pem", "/Users/owner"); got != "/Users/owner/a/b.pem" {
		t.Fatalf("expandFor() = %q", got)
	}
	if got := expandFor("/abs/b.pem", "/Users/owner"); got != "/abs/b.pem" {
		t.Fatalf("expandFor() = %q", got)
	}
}

func TestALoginSendsNothingInTheClear(t *testing.T) {
	dir := t.TempDir()
	write := func(cfg string) string {
		p := filepath.Join(dir, "alice-app.json")
		if err := os.WriteFile(p, []byte(cfg), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	for _, cfg := range []string{
		`{"id": "alice-app", "client_id": "Iv23li"}`,
		`{"id": "alice-app", "client_id": "Iv23li", "web": "https://github.com", "api": "https://api.github.com"}`,
		`{"id": "alice-app", "client_id": "Iv23li", "web": "http://127.0.0.1:8080", "api": "http://localhost:8080"}`,
	} {
		if _, _, err := LoginAppFor(write(cfg)); err != nil {
			t.Errorf("LoginAppFor(%s) = %v", cfg, err)
		}
	}
	for _, cfg := range []string{
		`{"id": "alice-app", "client_id": "Iv23li", "web": "http://github.example.com"}`,
		`{"id": "alice-app", "client_id": "Iv23li", "api": "http://10.0.0.5"}`,
		`{"id": "alice-app", "client_id": "Iv23li", "web": "github.com"}`,
		`{"id": "alice-app", "web": "https://github.com"}`,
	} {
		if _, _, err := LoginAppFor(write(cfg)); err == nil {
			t.Errorf("LoginAppFor(%s) accepted it", cfg)
		}
	}
}

func TestTheLoginFileComesFromTheConfig(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir := t.TempDir()
	path := filepath.Join(dir, "alice-app.json")
	if got, err := LoginFileFor(path); err != nil || got != ExpandHome(DefaultLoginFor("alice-app")) {
		t.Fatalf("LoginFileFor(missing) = %q, %v; without a file it defaults to github-user-<id>.json", got, err)
	}
	if err := os.WriteFile(path, []byte(`{"id":"alice-app","login":"~/logins/me.json"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := LoginFileFor(path); err != nil || got != ExpandHome("~/logins/me.json") {
		t.Fatalf("LoginFileFor() = %q, %v", got, err)
	}
	if _, file, err := LoginAppFor(path); !errors.Is(err, ErrNoClientID) || file != ExpandHome("~/logins/me.json") {
		t.Fatalf("LoginAppFor() = %q, %v; it still needs the client ID, and names the login file", file, err)
	}
	if err := os.WriteFile(path, []byte(`{"login":`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := LoginFileFor(path); err == nil {
		t.Fatalf("LoginFileFor(unparsable) = %q", got)
	}
	unreadable := filepath.Join(dir, "a-directory.json")
	if err := os.Mkdir(unreadable, 0o700); err != nil {
		t.Fatal(err)
	}
	if got, err := LoginFileFor(unreadable); err == nil {
		t.Fatalf("LoginFileFor(unreadable) = %q", got)
	}
}

func TestEveryPlaceTheGuardLooksIsASecretToSandbox(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	loginA := filepath.Join(t.TempDir(), "github-user-alice-app.json")
	loginB := filepath.Join(t.TempDir(), "github-user-bob-token.json")
	told := filepath.Join(t.TempDir(), "owners-login.json")
	dir := t.TempDir()
	appPath := filepath.Join(dir, "github-app.json")
	if err := os.WriteFile(appPath, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	writeAccountFile(t, dir, "alice-app", `{"id":"alice-app","client_id":"Iv23test","owner":"alice","login":"`+loginA+`"}`)
	writeAccountFile(t, dir, "bob-token", `{"id":"bob-token","auth_mode":"token","owner":"bob","login":"`+loginB+`"}`)
	writeAccountFile(t, dir, "carol-app", `{"id":"carol-app","client_id":"Iv23test","owner":"carol"}`)
	got := SecretPaths(appPath, told, "")
	for _, want := range []string{
		told,
		loginA,
		loginB,
		ExpandHome(DefaultLoginFor("carol-app")),
		ExpandHome(DefaultLogin),
		RepoCachePathFor(told),
		RepoCachePathFor(loginA),
		RepoCachePathFor(loginB),
		RepoCachePathFor(ExpandHome(DefaultLoginFor("carol-app"))),
	} {
		if !slices.Contains(got, want) {
			t.Errorf("SecretPaths() = %q; it leaves out %s", got, want)
		}
	}
	if slices.Contains(got, "") {
		t.Errorf("SecretPaths() = %q; an empty path names nothing", got)
	}
}

func TestSessionDiscoversAndResolvesInstalledRepos(t *testing.T) {
	pkgJSON := base64.StdEncoding.EncodeToString([]byte(`{"scripts":{"lint":"eslint .","test":"vitest"}}`))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/user/installations":
			w.Write([]byte(`{"installations":[{"id":42,"app_slug":"agy-sdlc"}]}`))
		case "/users/agy-sdlc[bot]":
			w.Write([]byte(`{"id":99}`))
		case "/user/installations/42/repositories":
			w.Write([]byte(`{"repositories":[
				{"full_name":"jkjamies/KodalityWasm","ssh_url":"git@github.com:jkjamies/KodalityWasm.git","default_branch":"main","private":false,"archived":false},
				{"full_name":"jkjamies/OldRepo","ssh_url":"git@github.com:jkjamies/OldRepo.git","default_branch":"main","private":true,"archived":true},
				{"full_name":"acme/shared","ssh_url":"git@github.com:acme/shared.git","default_branch":"main","private":false,"archived":false},
				{"full_name":"jkjamies/shared","ssh_url":"git@github.com:jkjamies/shared.git","default_branch":"main","private":false,"archived":false},
				{"full_name":"jkjamies/empty","ssh_url":"git@github.com:jkjamies/empty.git","default_branch":"main","private":false,"archived":false}
			]}`))
		case "/repos/jkjamies/KodalityWasm":
			w.Write([]byte(`{"full_name":"jkjamies/KodalityWasm","ssh_url":"git@github.com:jkjamies/KodalityWasm.git","default_branch":"main"}`))
		case "/repos/jkjamies/empty/contents":
			http.Error(w, `{"message":"This repository is empty."}`, http.StatusNotFound)
		case "/repos/jkjamies/KodalityWasm/contents":
			if r.URL.Query().Get("ref") == "missing-ref" {
				http.Error(w, `{"message":"No commit found for the ref missing-ref"}`, http.StatusNotFound)
				return
			}
			w.Write([]byte(`[{"name":"package.json"},{"name":"package-lock.json"}]`))
		case "/repos/jkjamies/KodalityWasm/contents/package.json":
			w.Write([]byte(`{"encoding":"base64","content":"` + pkgJSON + `"}`))
		case "/repos/jkjamies/shared":
			w.Write([]byte(`{"full_name":"jkjamies/shared","ssh_url":"git@github.com:jkjamies/shared.git","default_branch":"main"}`))
		case "/repos/jkjamies/shared/contents":
			w.Write([]byte(`[{"name":"go.mod"}]`))
		case "/repos/jkjamies/empty":
			w.Write([]byte(`{"full_name":"jkjamies/empty","ssh_url":"git@github.com:jkjamies/empty.git","default_branch":"main"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	login := filepath.Join(dir, "github-user.json")
	if err := os.WriteFile(login, []byte(`{"login":"jkjamies","id":1,"access_token":"ghu_test"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	sess := NewSession(Config{
		ClientID:     "Iv23test",
		Owner:        "jkjamies",
		Login:        login,
		API:          srv.URL,
		CommitAuthor: "bot",
	})
	if sess.CommitAuthor() != "bot" {
		t.Fatalf("CommitAuthor() = %q", sess.CommitAuthor())
	}
	ctx := context.Background()
	me, err := sess.Me()
	if err != nil || me.Login != "jkjamies" || me.ID != 1 {
		t.Fatalf("Me() = %+v, %v", me, err)
	}
	client, _, err := sess.Client(ctx)
	if err != nil {
		t.Fatalf("Client() = %v", err)
	}
	bot, err := sess.Bot(ctx, client)
	if err != nil || bot.Login != "agy-sdlc[bot]" || bot.ID != 99 {
		t.Fatalf("Bot() = %+v, %v", bot, err)
	}
	if ShortRepoName("solo") != "solo" || ShortRepoName("o/r") != "r" {
		t.Fatalf("ShortRepoName() = %q / %q", ShortRepoName("solo"), ShortRepoName("o/r"))
	}
	if _, _, err := ResolveOverride("bad name", nil); err == nil {
		t.Fatalf("ResolveOverride(invalid) succeeded")
	}
	if err := (RepoOverride{Repo: "bad name"}).Validate(); err == nil {
		t.Fatalf("RepoOverride.Validate(invalid) succeeded")
	}
	diskOv := RepoOverride{
		Repo:       "kw",
		CloneURL:   "git@github.com:jkjamies/KodalityWasm.git",
		BaseBranch: "main",
		Model:      "gemini-flash",
	}
	if cfgOv, ok, err := ResolveOverride("kw", []RepoOverride{diskOv}, diskOv); err != nil || !ok || cfgOv.Name != "kw" {
		t.Fatalf("ResolveOverride(pending) = %+v, %v, %v", cfgOv, ok, err)
	}
	if cfgOv, ok, err := ResolveOverride("jkjamies/KodalityWasm", []RepoOverride{diskOv}); err != nil || !ok || cfgOv.Name != "kw" {
		t.Fatalf("ResolveOverride(fullName) = %+v, %v, %v", cfgOv, ok, err)
	}
	if _, err := sess.ResolveRepo(ctx, "shared"); err == nil || !strings.Contains(err.Error(), "more than one repository is named shared") {
		t.Fatalf("ResolveRepo(shared) = %v; want duplicate short name error", err)
	}
	if _, err := sess.ResolveRepo(ctx, "jkjamies/Missing"); err == nil || !strings.Contains(err.Error(), "shows you no jkjamies/Missing") {
		t.Fatalf("ResolveRepo(jkjamies/Missing) = %v; want not found error", err)
	}
	repos, err := sess.InstalledRepos(ctx)
	if err != nil || len(repos) != 5 || repos[0].FullName != "acme/shared" {
		t.Fatalf("InstalledRepos() = %+v, %v", repos, err)
	}

	cfg, err := sess.ResolveRepo(ctx, "kodalitywasm")
	if err != nil || cfg.Name != "kodalitywasm" || cfg.BaseBranch != "main" || len(cfg.Checks) != 2 {
		t.Fatalf("ResolveRepo(kodalitywasm) = %+v, %v", cfg, err)
	}

	cfg, err = sess.ResolveRepo(ctx, "jkjamies/KodalityWasm")
	if err != nil || cfg.Name != "kodalitywasm" {
		t.Fatalf("ResolveRepo(jkjamies/KodalityWasm) = %+v, %v", cfg, err)
	}

	// Duplicate short names get owner-prefixed config names even when resolved by OWNER/REPO.
	cfg, err = sess.ResolveRepo(ctx, "jkjamies/shared")
	if err != nil || cfg.Name != "jkjamies-shared" {
		t.Fatalf("ResolveRepo(jkjamies/shared) = %+v, %v; want jkjamies-shared", cfg, err)
	}

	// Empty repository without explicit setup/checks fails closed with ErrEmptyRepo,
	// whereas a 404 on a missing ref returns a real error instead of ErrEmptyRepo.
	if _, err := sess.ResolveRepo(ctx, "empty"); !errors.Is(err, ErrEmptyRepo) || !strings.Contains(err.Error(), "has no files on main") {
		t.Fatalf("ResolveRepo(empty) = %v; want ErrEmptyRepo", err)
	}
	if _, _, err := sess.InspectRepo(ctx, "jkjamies", "KodalityWasm", "missing-ref"); err == nil || errors.Is(err, ErrEmptyRepo) {
		t.Fatalf("InspectRepo(missing-ref) = %v; want 404 error, not ErrEmptyRepo", err)
	}
	if !(RepoOverride{CustomBase: true}).IsSetUp() {
		t.Fatal("RepoOverride{CustomBase: true}.IsSetUp() = false; want true")
	}
	verifyOnly := RepoOverride{CodeRabbitVerify: true}
	if !verifyOnly.IsSetUp() || !verifyOnly.HasSettings() || verifyOnly.HasBaseSettings() {
		t.Fatalf("RepoOverride{CodeRabbitVerify: true}: IsSetUp=%v HasSettings=%v HasBaseSettings=%v", verifyOnly.IsSetUp(), verifyOnly.HasSettings(), verifyOnly.HasBaseSettings())
	}
	deepOffOnly := RepoOverride{CodeRabbitDeepOff: true}
	if !deepOffOnly.IsSetUp() || !deepOffOnly.HasSettings() || deepOffOnly.HasBaseSettings() {
		t.Fatalf("RepoOverride{CodeRabbitDeepOff: true}: IsSetUp=%v HasSettings=%v HasBaseSettings=%v", deepOffOnly.IsSetUp(), deepOffOnly.HasSettings(), deepOffOnly.HasBaseSettings())
	}
	prOffOnly := RepoOverride{CodeRabbitPROff: true}
	if !prOffOnly.IsSetUp() || !prOffOnly.HasSettings() || prOffOnly.HasBaseSettings() {
		t.Fatalf("RepoOverride{CodeRabbitPROff: true}: IsSetUp=%v HasSettings=%v HasBaseSettings=%v", prOffOnly.IsSetUp(), prOffOnly.HasSettings(), prOffOnly.HasBaseSettings())
	}
	minSevOnly := RepoOverride{CodeRabbitMinSeverity: "major"}
	if !minSevOnly.IsSetUp() || !minSevOnly.HasSettings() || minSevOnly.HasBaseSettings() {
		t.Fatalf("RepoOverride{CodeRabbitMinSeverity: major}: IsSetUp=%v HasSettings=%v HasBaseSettings=%v", minSevOnly.IsSetUp(), minSevOnly.HasSettings(), minSevOnly.HasBaseSettings())
	}
	if err := (RepoOverride{Repo: "bad-sev", CodeRabbitMinSeverity: "nitpick"}).Validate(); err == nil || !strings.Contains(err.Error(), "coderabbit_min_severity") {
		t.Fatalf("Validate(invalid coderabbit_min_severity) = %v; want error", err)
	}

	if _, err := sess.ResolveRepo(ctx, "bad name"); err == nil || !strings.Contains(err.Error(), "repo name") {
		t.Fatalf("ResolveRepo(bad name) = %v", err)
	}
	if _, err := sess.ResolveRepo(ctx, "nonexistent"); err == nil || !strings.Contains(err.Error(), "no repository named nonexistent") {
		t.Fatalf("ResolveRepo(nonexistent) = %v", err)
	}
	if _, err := sess.ResolveRepo(ctx, "oldrepo"); err == nil || !strings.Contains(err.Error(), "archived") {
		t.Fatalf("ResolveRepo(oldrepo) = %v", err)
	}

	orchPath := filepath.Join(dir, "orchestrator.json")
	orchJSON := `{"github":[
		{"repo":"custom-kw","clone_url":"git@github.com:jkjamies/KodalityWasm.git","base_branch":"develop","env":{"CI":"true"},"setup":[["npm","ci"]],"checks":[{"name":"test","command":["npm","test"]}],"instruction_files":["AGENTS.md"],"protected_paths":[".github"],"blocking_severities":["critical"],"coderabbit_off":true,"coderabbit_deep_off":true,"coderabbit_verify":true,"coderabbit_pr_off":true,"coderabbit_min_severity":"major","model":"gemini-pro","budget":{"max_tokens":500000},"spend":{"max_tokens":2000000},"reviewers":["octocat"],"ignore_checks":["e2e"],"sandbox_checks":true},
		{"repo":"partial-kw","clone_url":"git@github.com:jkjamies/KodalityWasm.git","model":"gemini-flash"}
	]}`
	if err := os.WriteFile(orchPath, []byte(orchJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err = sess.ResolveRepoFrom(ctx, "custom-kw", orchPath)
	if err != nil || cfg.BaseBranch != "develop" || cfg.Model != "gemini-pro" || !cfg.SandboxChecks || !cfg.CodeRabbitOff || !cfg.CodeRabbitDeepOff || !cfg.CodeRabbitVerify || !cfg.CodeRabbitPROff || cfg.CodeRabbitMinSeverity != "major" || len(cfg.Reviewers) != 1 {
		t.Fatalf("ResolveRepoFrom(custom-kw) = %+v, %v", cfg, err)
	}
	if cfg.Budget.Tokens() != 500_000 || cfg.Budget.CheckFixes() != 5 || cfg.Budget.Minors() != 3 || cfg.Spend.Tokens() != 2_000_000 || cfg.Spend.Reviews() != 60 {
		t.Fatalf("ResolveRepoFrom(custom-kw) partial budget/spend overlay = %+v / %+v", cfg.Budget, cfg.Spend)
	}
	cfg, err = sess.ResolveRepoFrom(ctx, "jkjamies/KodalityWasm", orchPath)
	if err != nil || cfg.Model != "gemini-flash" {
		t.Fatalf("ResolveRepoFrom(jkjamies/KodalityWasm) = %+v, %v", cfg, err)
	}
	cfg, err = sess.ResolveRepoFrom(ctx, "partial-kw", orchPath)
	if err != nil || cfg.BaseBranch != "main" || cfg.Model != "gemini-flash" || cfg.CodeRabbitDeepOff || cfg.CodeRabbitPROff || cfg.CodeRabbitMinSeverity != "" {
		t.Fatalf("ResolveRepoFrom(partial-kw) = %+v, %v", cfg, err)
	}

	var shell RepoOverride
	if shell.HasSettings() {
		t.Fatalf("empty RepoOverride HasSettings() = true")
	}
	shell.FillShell(cfg)
	if !shell.Complete() || !shell.HasSettings() {
		t.Fatalf("after FillShell: Complete=%v HasSettings=%v", shell.Complete(), shell.HasSettings())
	}

	badOrch := filepath.Join(dir, "bad-orchestrator.json")
	if err := os.WriteFile(badOrch, []byte(`{"unknown_key":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := sess.ResolveRepoFrom(ctx, "kodalitywasm", badOrch); err == nil {
		t.Fatalf("ResolveRepoFrom with unknown key succeeded; want error")
	}
}

func TestATokenSessionListsTheTokensReposAndHasNoBot(t *testing.T) {
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		if r.Header.Get("Authorization") != "Bearer github_pat_test" {
			http.Error(w, `{"message":"Bad credentials"}`, http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/user/repos":
			w.Write([]byte(`[
				{"full_name":"acme-org/zeta","ssh_url":"git@github.com:acme-org/zeta.git","default_branch":"master","private":true,"archived":false},
				{"full_name":"jkjamies/alpha","ssh_url":"git@github.com:jkjamies/alpha.git","default_branch":"main","private":false,"archived":true}
			]`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	login := filepath.Join(dir, "github-user.json")
	if err := os.WriteFile(login, []byte(`{"login":"jkjamies","id":1,"access_token":"github_pat_test"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	sess := NewSession(Config{AuthMode: AuthToken, Owner: "jkjamies", Login: login, API: srv.URL})

	repos, err := sess.InstalledRepos(t.Context())
	if err != nil || len(repos) != 2 {
		t.Fatalf("InstalledRepos() = %+v, %v", repos, err)
	}
	want := InstalledRepo{FullName: "jkjamies/alpha", CloneURL: "https://github.com/jkjamies/alpha.git", DefaultBranch: "main", Archived: true}
	if repos[0].FullName != "acme-org/zeta" || !repos[0].Private || repos[0].DefaultBranch != "master" || repos[1] != want {
		t.Fatalf("InstalledRepos() = %+v; want sorted by full name with each field read", repos)
	}
	if slices.Contains(paths, "/user/installations") {
		t.Error("token mode asked for the App's installations")
	}

	client, _, err := sess.Client(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if bot, err := sess.Bot(t.Context(), client); err != nil || bot != (githubapp.Account{}) {
		t.Fatalf("Bot() = %+v, %v; token mode has no App bot", bot, err)
	}

	// A token on all of an organization's repositories: 25 full pages and
	// a last one, listed once and cached.
	var asked atomic.Int32
	full := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		page := r.URL.Query().Get("page")
		count := 100
		if n, _ := strconv.Atoi(page); n == 26 {
			count = 34
		}
		var b strings.Builder
		b.WriteString("[")
		for i := range count {
			if i > 0 {
				b.WriteString(",")
			}
			fmt.Fprintf(&b, `{"full_name":"o/r%s-%d","ssh_url":"git@github.com:o/r%s-%d.git","default_branch":"main"}`, page, i, page, i)
		}
		b.WriteString("]")
		w.Write([]byte(b.String()))
	}))
	defer full.Close()
	big := NewSession(Config{AuthMode: AuthToken, Owner: "jkjamies", Login: login, API: full.URL})
	repos, err = big.InstalledRepos(t.Context())
	if err != nil || len(repos) != 2534 || asked.Load() != 26 {
		t.Fatalf("InstalledRepos(26 pages) = %d repos in %d asks, %v; want all 2534", len(repos), asked.Load(), err)
	}
	if again, err := big.InstalledRepos(t.Context()); err != nil || len(again) != 2534 || asked.Load() != 26 {
		t.Fatalf("InstalledRepos() again = %d repos, %d asks, %v; want the cached listing, asking GitHub nothing", len(again), asked.Load(), err)
	}
	cache := RepoCache{Path: filepath.Join(dir, "token-repos.json")}
	if _, ok := cache.Load("someone", full.URL, "github_pat_test"); ok {
		t.Error("the cache answered for another owner")
	}
	if _, ok := cache.Load("jkjamies", srv.URL, "github_pat_test"); ok {
		t.Error("the cache answered for another API")
	}
	if _, ok := cache.Load("jkjamies", full.URL, "github_pat_other"); ok {
		t.Error("the cache answered for another token")
	}
	if _, ok := cache.Load("jkjamies", full.URL, ""); ok {
		t.Error("the cache answered for an empty token")
	}
	if err := os.Chmod(cache.Path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok := cache.Load("jkjamies", full.URL, "github_pat_test"); ok {
		t.Error("the cache answered for a group-readable file")
	}
	if err := os.Chmod(cache.Path, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := big.RefreshRepos(); err != nil {
		t.Fatal(err)
	}
	if _, err := big.InstalledRepos(t.Context()); err != nil || asked.Load() != 52 {
		t.Fatalf("InstalledRepos() after RefreshRepos = %d asks, %v; want GitHub asked again", asked.Load(), err)
	}
	if err := big.RefreshRepos(); err != nil {
		t.Fatalf("RefreshRepos() with no cache = %v", err)
	}

	if err := os.WriteFile(login, []byte(`{"login":"jkjamies","id":1,"access_token":"ghp_classic"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewSession(Config{AuthMode: AuthToken, Owner: "jkjamies", Login: login, API: srv.URL}).InstalledRepos(t.Context()); err == nil || !strings.Contains(err.Error(), "fine-grained") {
		t.Fatalf("InstalledRepos(classic token) = %v; want a fine-grained token error", err)
	}
}

func TestAnAppSessionRefusesAPersonalAccessToken(t *testing.T) {
	login := filepath.Join(t.TempDir(), "github-user.json")
	if err := os.WriteFile(login, []byte(`{"login":"jkjamies","id":1,"access_token":"github_pat_left_from_token_mode"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	sess := NewSession(Config{ClientID: "Iv23test", Owner: "jkjamies", Login: login, API: "https://api.github.invalid"})
	if _, _, err := sess.Client(t.Context()); err == nil || !strings.Contains(err.Error(), "agy-orchestrator login") {
		t.Fatalf("Client() with a personal access token in app mode = %v; want a refusal", err)
	}
}

func TestRepoOverrideApplyToPreservesResetContextTokens(t *testing.T) {
	base := repoconfig.Config{
		Name:       "demo",
		CloneURL:   "git@github.com:o/demo.git",
		BaseBranch: "main",
		Checks:     []repoconfig.Check{{Name: "t", Command: repoconfig.Command{"true"}}},
	}

	// Custom non-zero threshold is copied without aliasing the source pointer.
	custom := int64(120_000)
	override := RepoOverride{
		Repo:   "demo",
		Budget: repoconfig.Budget{ResetContextTokens: &custom},
	}
	if !override.HasBaseSettings() {
		t.Fatal("HasBaseSettings() = false with Budget.ResetContextTokens set")
	}
	if err := override.Validate(); err != nil {
		t.Fatalf("Validate(120k) = %v", err)
	}
	applied := override.ApplyTo(base)
	if applied.Budget.ResetContextTokens == nil || applied.Budget.ResetContext() != 120_000 {
		t.Fatalf("ApplyTo(120k) ResetContext = %d, ptr=%v; want 120000", applied.Budget.ResetContext(), applied.Budget.ResetContextTokens)
	}
	custom = 250_000
	if applied.Budget.ResetContext() != 120_000 {
		t.Fatalf("ApplyTo aliased ResetContextTokens pointer: got %d, want 120000", applied.Budget.ResetContext())
	}

	// Explicit 0 disables automatic between-round resets and is preserved.
	zero := int64(0)
	disabled := RepoOverride{
		Repo:   "demo",
		Budget: repoconfig.Budget{ResetContextTokens: &zero},
	}
	if err := disabled.Validate(); err != nil {
		t.Fatalf("Validate(0) = %v", err)
	}
	appliedZero := disabled.ApplyTo(base)
	if appliedZero.Budget.ResetContextTokens == nil || appliedZero.Budget.ResetContext() != 0 {
		t.Fatalf("ApplyTo(0) ResetContext = %d, ptr=%v; want 0", appliedZero.Budget.ResetContext(), appliedZero.Budget.ResetContextTokens)
	}

	// Unset override preserves base default.
	empty := RepoOverride{Repo: "demo"}
	if got := empty.ApplyTo(base).Budget.ResetContext(); got != repoconfig.DefaultResetContextTokens {
		t.Fatalf("ApplyTo(nil) ResetContext = %d, want %d", got, repoconfig.DefaultResetContextTokens)
	}

	// Out-of-range override is rejected by Validate.
	tooLow := int64(10_000)
	bad := RepoOverride{Repo: "demo", Budget: repoconfig.Budget{ResetContextTokens: &tooLow}}
	if err := bad.Validate(); err == nil || !strings.Contains(err.Error(), "reset_context_tokens") {
		t.Fatalf("Validate(10k) = %v; want reset_context_tokens error", err)
	}
}

func TestSessionClientAndAPIErrorBranches(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	ctx := t.Context()

	// Missing login file fails Client, InstalledRepos, RepoInfo, InspectRepo.
	missingLogin := filepath.Join(t.TempDir(), "missing.json")
	missingSess := NewSession(Config{AccountID: "alice-app", ClientID: "Iv23test", Owner: "alice", Login: missingLogin})
	if _, _, err := missingSess.Client(ctx); err == nil {
		t.Fatal("Client(missing login) succeeded")
	}
	if _, err := missingSess.InstalledRepos(ctx); err == nil {
		t.Fatal("InstalledRepos(missing login) succeeded")
	}
	if _, err := missingSess.RepoInfo(ctx, "o", "r"); err == nil {
		t.Fatal("RepoInfo(missing login) succeeded")
	}
	if _, _, err := missingSess.InspectRepo(ctx, "o", "r", "main"); err == nil {
		t.Fatal("InspectRepo(missing login) succeeded")
	}

	// Token mode with non-PAT token and AccountID set includes --account hint.
	dir := t.TempDir()
	badTokLogin := filepath.Join(dir, "github-user-bob-tok.json")
	if err := (githubauth.Store{Path: badTokLogin}).Save(githubauth.Tokens{Login: "bob", ID: 2, Access: "ghu" + "_notpat"}); err != nil {
		t.Fatal(err)
	}
	tokSess := NewSession(Config{AccountID: "bob-tok", AuthMode: AuthToken, Owner: "bob", Login: badTokLogin})
	if _, _, err := tokSess.Client(ctx); err == nil || !strings.Contains(err.Error(), "--account bob-tok --token") {
		t.Fatalf("Client(token mode wrong token) = %v; want --account hint", err)
	}

	// App mode with PAT token and AccountID set includes --account hint.
	patLogin := filepath.Join(dir, "github-user-alice-app.json")
	patVal := "github_" + "pat_1234567890abcdef"
	if err := (githubauth.Store{Path: patLogin}).Save(githubauth.Tokens{Login: "alice", ID: 1, Access: patVal}); err != nil {
		t.Fatal(err)
	}
	appSess := NewSession(Config{AccountID: "alice-app", ClientID: "Iv23test", Owner: "alice", Login: patLogin})
	if _, _, err := appSess.Client(ctx); err == nil || !strings.Contains(err.Error(), "--account alice-app") {
		t.Fatalf("Client(app mode with PAT) = %v; want --account hint", err)
	}

	// Owner mismatch with and without AccountID.
	wrongOwnerLogin := filepath.Join(dir, "github-user-wrong.json")
	if err := (githubauth.Store{Path: wrongOwnerLogin}).Save(githubauth.Tokens{Login: "other", ID: 3, Access: "ghu" + "_ok"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := NewSession(Config{AccountID: "alice-app", ClientID: "Iv23test", Owner: "alice", Login: wrongOwnerLogin}).Client(ctx); err == nil || !strings.Contains(err.Error(), "account alice-app") {
		t.Fatalf("Client(wrong owner with AccountID) = %v", err)
	}
	if _, _, err := NewSession(Config{ClientID: "Iv23test", Owner: "alice", Login: wrongOwnerLogin}).Client(ctx); err == nil || !strings.Contains(err.Error(), "owner is alice") {
		t.Fatalf("Client(wrong owner without AccountID) = %v", err)
	}

	// API error branches for InstalledRepos (token & app) and InspectRepo package.json failures.
	var mode atomic.Value
	mode.Store("user-repos-err")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cur, _ := mode.Load().(string)
		switch {
		case cur == "user-repos-err" && r.URL.Path == "/user/repos":
			http.Error(w, `{"message":"boom"}`, http.StatusInternalServerError)
		case cur == "installations-err" && r.URL.Path == "/user/installations":
			http.Error(w, `{"message":"boom"}`, http.StatusInternalServerError)
		case cur == "install-repos-err" && r.URL.Path == "/user/installations":
			w.Write([]byte(`{"installations":[{"id":7}]}`))
		case cur == "install-repos-err" && r.URL.Path == "/user/installations/7/repositories":
			http.Error(w, `{"message":"boom"}`, http.StatusInternalServerError)
		case r.URL.Path == "/repos/o/r/contents":
			w.Write([]byte(`[{"name":"package.json"}]`))
		case r.URL.Path == "/repos/o/r/contents/package.json":
			switch cur {
			case "pkg-http-err":
				http.Error(w, `{"message":"boom"}`, http.StatusInternalServerError)
			case "pkg-bad-enc":
				w.Write([]byte(`{"encoding":"none","content":"{}"}`))
			case "pkg-bad-b64":
				w.Write([]byte(`{"encoding":"base64","content":"!!!notbase64!!!"}`))
			case "pkg-bad-json":
				w.Write([]byte(`{"encoding":"base64","content":"` + base64.StdEncoding.EncodeToString([]byte(`{`)) + `"}`))
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	okTokLogin := filepath.Join(dir, "ok-tok.json")
	if err := (githubauth.Store{Path: okTokLogin}).Save(githubauth.Tokens{Login: "bob", ID: 2, Access: patVal}); err != nil {
		t.Fatal(err)
	}
	okAppLogin := filepath.Join(dir, "ok-app.json")
	if err := (githubauth.Store{Path: okAppLogin}).Save(githubauth.Tokens{Login: "alice", ID: 1, Access: "ghu" + "_ok"}); err != nil {
		t.Fatal(err)
	}
	sTok := NewSession(Config{AccountID: "bob-tok", AuthMode: AuthToken, Owner: "bob", Login: okTokLogin, API: srv.URL})
	sApp := NewSession(Config{AccountID: "alice-app", ClientID: "Iv23test", Owner: "alice", Login: okAppLogin, API: srv.URL})

	if _, err := sTok.InstalledRepos(ctx); err == nil {
		t.Error("InstalledRepos(token API error) succeeded")
	}
	mode.Store("installations-err")
	if _, err := sApp.InstalledRepos(ctx); err == nil {
		t.Error("InstalledRepos(installations error) succeeded")
	}
	mode.Store("install-repos-err")
	if _, err := sApp.InstalledRepos(ctx); err == nil {
		t.Error("InstalledRepos(installation repos error) succeeded")
	}
	for _, m := range []string{"pkg-http-err", "pkg-bad-enc", "pkg-bad-b64", "pkg-bad-json"} {
		mode.Store(m)
		if _, _, err := sApp.InspectRepo(ctx, "o", "r", "main"); err == nil {
			t.Errorf("InspectRepo(%s) succeeded; want error", m)
		}
	}
}

func TestSecretGuardsHelpersAndOverrideEdgeCases(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	// Direct secretscan checks in checkLabel, checkReviewBot, secureURL, and ownerHome fallback.
	secret := "xoxb" + "-1234567890abcdef"
	if err := checkLabel(secret); err == nil {
		t.Error("checkLabel(secret) succeeded")
	}
	if err := checkReviewBot(secret); err == nil {
		t.Error("checkReviewBot(secret) succeeded")
	}
	if err := secureURL("https://example.com/" + secret); err == nil {
		t.Error("secureURL(secret) succeeded")
	}
	if got := ownerHome(filepath.Join(home, "does-not-exist")); got != home {
		t.Errorf("ownerHome(missing) = %q, want %q", got, home)
	}

	// SecretPaths ignores dotfiles/non-json/subdirs in accounts/ and non-json files in secrets/.
	dir := t.TempDir()
	appPath := filepath.Join(dir, "github-app.json")
	if err := os.WriteFile(appPath, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	acctDir := AccountsDir(appPath)
	if err := os.MkdirAll(filepath.Join(acctDir, "subdir.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(acctDir, ".hidden.json"), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(acctDir, "README.txt"), []byte("hi"), 0o600); err != nil {
		t.Fatal(err)
	}
	secretsDir := filepath.Join(home, ".agy-sdlc", "secrets")
	if err := os.MkdirAll(secretsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(secretsDir, "note.txt"), []byte("hi"), 0o600); err != nil {
		t.Fatal(err)
	}
	defaultUser := filepath.Join(secretsDir, "github-user.json")
	if err := os.WriteFile(defaultUser, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	paths := SecretPaths(appPath)
	if !slices.Contains(paths, defaultUser) {
		t.Errorf("SecretPaths() missing %s: %v", defaultUser, paths)
	}

	// ReadRepoOverrides and RepoOverride.FillShell / ApplyTo / ResolveOverride edge cases.
	if ovs, err := ReadRepoOverrides(""); err != nil || ovs != nil {
		t.Fatalf("ReadRepoOverrides(empty) = %v, %v", ovs, err)
	}
	if ovs, err := ReadRepoOverrides(filepath.Join(dir, "missing.json")); err != nil || ovs != nil {
		t.Fatalf("ReadRepoOverrides(missing) = %v, %v", ovs, err)
	}
	for name, body := range map[string]string{
		"trailing json": `{} {}`,
		"invalid repo":  `{"github":[{"repo":"bad name"}]}`,
		"duplicate":     `{"github":[{"repo":"dup"},{"repo":"dup"}]}`,
	} {
		p := filepath.Join(dir, strings.ReplaceAll(name, " ", "_")+".json")
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadRepoOverrides(p); err == nil {
			t.Errorf("ReadRepoOverrides(%s) succeeded; want error", name)
		}
	}

	var shell RepoOverride
	shell.FillShell(repoconfig.Config{
		Account:    "alice-app",
		CloneURL:   "git@github.com:org/demo.git",
		BaseBranch: "main",
	})
	if shell.Account != "alice-app" || shell.FullName != "org/demo" {
		t.Fatalf("FillShell(derived FullName) = %+v", shell)
	}
	var shell2 RepoOverride
	shell2.FillShell(repoconfig.Config{FullName: "org/explicit"})
	if shell2.FullName != "org/explicit" {
		t.Fatalf("FillShell(explicit FullName) = %+v", shell2)
	}

	maxFix, minThr := 4, 2
	maxDur := repoconfig.Duration(30 * time.Minute)
	agentTO := repoconfig.Duration(10 * time.Minute)
	fullOv := RepoOverride{
		Repo:       "demo",
		Account:    "alice-app",
		FullName:   "org/demo",
		CloneURL:   "git@github.com:org/demo.git",
		BaseBranch: "main",
		Budget: repoconfig.Budget{
			MaxCheckFixes:  &maxFix,
			MinorThreshold: &minThr,
			MaxDuration:    maxDur,
			AgentTimeout:   agentTO,
		},
		Spend: repoconfig.Spend{MaxReviews: 25},
	}
	if cfg, ok, err := ResolveOverride("org/demo", []RepoOverride{fullOv}); err != nil || !ok || cfg.Account != "alice-app" || cfg.FullName != "org/demo" || cfg.Budget.CheckFixes() != 4 || cfg.Budget.Minors() != 2 || cfg.Budget.MaxDuration != maxDur || cfg.Budget.AgentTimeout != agentTO || cfg.Spend.MaxReviews != 25 {
		t.Fatalf("ResolveOverride(fullOv) = %+v, %v, %v", cfg, ok, err)
	}
	if _, ok, err := ResolveOverride("org/other", []RepoOverride{fullOv}); err != nil || ok {
		t.Fatalf("ResolveOverride(other fullName) = %v, %v; want false, nil", ok, err)
	}
	// Conflicting full_name and clone_url fail Validate and ResolveOverride.
	conflictOv := RepoOverride{
		Repo:       "demo",
		Account:    "alice-app",
		FullName:   "org/old",
		CloneURL:   "https://github.com/org/new.git",
		BaseBranch: "main",
	}
	if err := conflictOv.Validate(); err == nil {
		t.Fatal("RepoOverride.Validate() accepted conflicting full_name and clone_url")
	}
	if _, _, err := ResolveOverride("demo", []RepoOverride{conflictOv}); err == nil {
		t.Fatal("ResolveOverride accepted conflicting full_name and clone_url")
	}
	// Changing pending clone_url on a shell without explicit checks/setup must not short-circuit ResolveOverride.
	pendingNew := fullOv
	pendingNew.FullName = ""
	pendingNew.CloneURL = "https://github.com/org/new.git"
	if _, ok, err := ResolveOverride("demo", []RepoOverride{fullOv}, pendingNew); err != nil || ok {
		t.Fatalf("ResolveOverride(changed clone_url) = (%v, %v), want (false, nil)", ok, err)
	}
}

func TestRepoOverridePRAuthorAndTemplateStrictDecoding(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	orchPath := filepath.Join(dir, "orchestrator.json")
	validJSON := `{
		"github": [{
			"repo": "demo",
			"pr_template": "bug_fix.md",
			"pr_author": "gemini-helium-high"
		}]
	}`
	if err := os.WriteFile(orchPath, []byte(validJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	ovs, err := ReadRepoOverrides(orchPath)
	if err != nil {
		t.Fatalf("ReadRepoOverrides(pr_template/pr_author) = %v", err)
	}
	if len(ovs) != 1 || ovs[0].PRTemplate != "bug_fix.md" || ovs[0].PRAuthor != "gemini-helium-high" {
		t.Fatalf("ReadRepoOverrides = %+v", ovs)
	}
	if !ovs[0].HasBaseSettings() || !ovs[0].IsSetUp() {
		t.Fatalf("override with pr_template/pr_author should report HasBaseSettings=true and IsSetUp=true")
	}
	base := repoconfig.Config{
		Name:       "demo",
		CloneURL:   "git@github.com:o/demo.git",
		BaseBranch: "main",
	}
	applied := ovs[0].ApplyTo(base)
	if applied.PRTemplate != "bug_fix.md" || applied.PRAuthor != "gemini-helium-high" {
		t.Fatalf("ApplyTo() = (pr_template=%q, pr_author=%q), want (bug_fix.md, gemini-helium-high)", applied.PRTemplate, applied.PRAuthor)
	}

	for name, body := range map[string]string{
		"bad pr_template": `{"github":[{"repo":"demo","pr_template":"../escape.md"}]}`,
		"bad pr_author":   `{"github":[{"repo":"demo","pr_author":"--bad-flag"}]}`,
	} {
		p := filepath.Join(dir, strings.ReplaceAll(name, " ", "_")+".json")
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadRepoOverrides(p); err == nil {
			t.Errorf("ReadRepoOverrides(%s) succeeded; want validation error", name)
		}
	}
}
