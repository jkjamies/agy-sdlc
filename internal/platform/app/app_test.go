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

func writeConfig(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "github-app.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestAppConfig(t *testing.T) {
	// No key, and no secret of any kind: the login is a file of its own.
	c, err := Load(writeConfig(t, `{"client_id":"Iv23test","owner":"jkjamies","review_bots":["coderabbitai[bot]"]}`))
	if err != nil {
		t.Fatal(err)
	}
	if c.MaxRounds != 5 || c.CapLabel != "needs-human" || c.CommitAuthor != "bot" {
		t.Fatalf("defaults not applied: %+v", c)
	}
	if c15, err := Load(writeConfig(t, `{"client_id":"Iv23test","owner":"jkjamies","max_rounds":15}`)); err != nil || c15.MaxRounds != 15 {
		t.Fatalf("Load(max_rounds=15) = %+v, %v", c15, err)
	}
	if c.LoginPath() != ExpandHome(DefaultLogin) {
		t.Fatalf("LoginPath() = %q", c.LoginPath())
	}
	if c, err := Load(writeConfig(t, `{"client_id":"Iv23test","owner":"jkjamies_acme"}`)); err != nil || c.Owner != "jkjamies_acme" {
		t.Fatalf("Load() = %+v, %v; an enterprise's managed user can be the owner", c, err)
	}
	c, err = Load(writeConfig(t, `{"client_id":"Iv23test","owner":"jkjamies","login":"~/elsewhere/login.json","commit_author":"owner"}`))
	if err != nil || c.LoginPath() != ExpandHome("~/elsewhere/login.json") || c.CommitAuthor != "owner" || c.AuthMode != AuthApp {
		t.Fatalf("Load() = %+v, %v", c, err)
	}
	tokCfg, err := Load(writeConfig(t, `{"auth_mode":"token","owner":"jkjamies"}`))
	if err != nil || tokCfg.AuthMode != AuthToken || !tokCfg.IsTokenAuth() || tokCfg.CommitAuthor != "owner" {
		t.Fatalf("Load(token) = %+v, %v", tokCfg, err)
	}
	tokSess := NewSession(tokCfg)
	if got := tokSess.CommitAuthor(); got != "owner" {
		t.Fatalf("CommitAuthor(token) = %q, want owner", got)
	}
	if bot, err := tokSess.Bot(t.Context(), githubapp.Client{}); err != nil || bot.Login != "" {
		t.Fatalf("Bot(token) = %+v, %v", bot, err)
	}
	badLogin := filepath.Join(t.TempDir(), "github-user.json")
	if err := (githubauth.Store{Path: badLogin}).Save(githubauth.Tokens{Login: "jkjamies", ID: 1, Access: "ghp_classic"}); err != nil {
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
		"no owner":             `{"client_id":"Iv23test"}`,
		"no client ID":         `{"owner":"jkjamies"}`,
		"an unknown author":    `{"client_id":"Iv23test","owner":"jkjamies","commit_author":"agent"}`,
		"a plain-http API":     `{"client_id":"Iv23test","owner":"jkjamies","api":"http://github.example.com"}`,
		"a plain-http login":   `{"client_id":"Iv23test","owner":"jkjamies","web":"http://github.example.com"}`,
		"a name for the owner": `{"client_id":"Iv23test","owner":"Mona Lisa"}`,
		"an unknown auth mode": `{"auth_mode":"oauth","owner":"jkjamies"}`,
		"max_rounds too high":  `{"client_id":"Iv23test","owner":"jkjamies","max_rounds":16}`,
		"max_rounds negative":  `{"client_id":"Iv23test","owner":"jkjamies","max_rounds":-1}`,
	} {
		if _, err := Load(writeConfig(t, body)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	for _, body := range []string{
		`{"auth_mode":"github_pat_secret123","owner":"jkjamies"}`,
		`{"client_id":"github_pat_secret123","owner":"jkjamies"}`,
		`{"client_id":"Iv23test","owner":"github_pat_secret123"}`,
		`{"client_id":"Iv23test","owner":"jkjamies","commit_author":"github_pat_secret123"}`,
		`{"client_id":"Iv23test","owner":"jkjamies","api":"http://github_pat_secret123.example.com"}`,
	} {
		if _, err := Load(writeConfig(t, body)); err == nil || strings.Contains(err.Error(), "github_pat_secret123") {
			t.Errorf("Load(%s) = %v; must reject without echoing secret value", body, err)
		}
	}
}

func TestTheGuardFindsTheOwnersCredentials(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	none := filepath.Join(t.TempDir(), "missing.json")
	login := filepath.Join(t.TempDir(), "github-user.json")
	if err := os.WriteFile(login, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, ok := ReadableSecret(none, login); !ok || got != login {
		t.Fatalf("ReadableSecret() = %q, %v; a login it is told of and can read must be found", got, ok)
	}
	if _, ok := ReadableSecret(none, filepath.Join(t.TempDir(), "absent.json")); ok {
		t.Fatal("a login that isn't there was found")
	}
	// The App config names the login.
	if _, ok := ReadableSecret(writeConfig(t, `{"login":"`+login+`"}`)); !ok {
		t.Error("ReadableSecret() missed the login the App config names")
	}
	// A private_key line left in it does nothing: no App key is a
	// credential of the owner's any more, so nothing looks for one.
	key := filepath.Join(t.TempDir(), "github-app.pem")
	if err := os.WriteFile(key, []byte("k"), 0o600); err != nil {
		t.Fatal(err)
	}
	absent := filepath.Join(t.TempDir(), "absent.json")
	if got, ok := ReadableSecret(writeConfig(t, `{"login":"`+absent+`","private_key":"`+key+`"}`)); ok {
		t.Errorf("ReadableSecret() = %q; a leftover private_key names nothing to guard", got)
	}
	// And the default login, in this user's home.
	def := ExpandHome(DefaultLogin)
	if err := os.MkdirAll(filepath.Dir(def), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(def, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, ok := ReadableSecret(none); !ok || got != def {
		t.Fatalf("ReadableSecret() = %q, %v; the default login must be found", got, ok)
	}
}

func TestATildeInTheConfigIsItsOwnersHome(t *testing.T) {
	// HOME says one thing; the config's owner, this user, has another home
	// in the user database. The login's path follows the owner.
	t.Setenv("HOME", t.TempDir())
	cfg := filepath.Join(t.TempDir(), "github-app.json")
	if err := os.WriteFile(cfg, []byte(`{"login":"~/.agy-sdlc/secrets/github-user.json"}`), 0o600); err != nil {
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
		p := filepath.Join(dir, "github-app.json")
		if err := os.WriteFile(p, []byte(cfg), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	for _, cfg := range []string{
		`{"client_id": "Iv23li"}`,
		`{"client_id": "Iv23li", "web": "https://github.com", "api": "https://api.github.com"}`,
		`{"client_id": "Iv23li", "web": "http://127.0.0.1:8080", "api": "http://localhost:8080"}`,
	} {
		if _, _, err := LoginApp(write(cfg)); err != nil {
			t.Errorf("LoginApp(%s) = %v", cfg, err)
		}
	}
	for _, cfg := range []string{
		`{"client_id": "Iv23li", "web": "http://github.example.com"}`,
		`{"client_id": "Iv23li", "api": "http://10.0.0.5"}`,
		`{"client_id": "Iv23li", "web": "github.com"}`,
		`{"web": "https://github.com"}`,
	} {
		if _, _, err := LoginApp(write(cfg)); err == nil {
			t.Errorf("LoginApp(%s) accepted it", cfg)
		}
	}
}

func TestTheLoginFileComesFromTheConfig(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir := t.TempDir()
	path := filepath.Join(dir, "github-app.json")
	if got, err := LoginFile(path); err != nil || got != ExpandHome(DefaultLogin) {
		t.Fatalf("LoginFile(missing) = %q, %v; without a config it is the default", got, err)
	}
	if err := os.WriteFile(path, []byte(`{"login":"~/logins/me.json"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := LoginFile(path); err != nil || got != ExpandHome("~/logins/me.json") {
		t.Fatalf("LoginFile() = %q, %v", got, err)
	}
	if _, file, err := LoginApp(path); !errors.Is(err, ErrNoClientID) || file != ExpandHome("~/logins/me.json") {
		t.Fatalf("LoginApp() = %q, %v; it still needs the client ID, and names the login file", file, err)
	}
	// A config that may name a file of its own, but can't be read, names
	// none: falling back on the default would act on another file.
	if err := os.WriteFile(path, []byte(`{"login":`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := LoginFile(path); err == nil {
		t.Fatalf("LoginFile(unparsable) = %q", got)
	}
	// A directory can't be read as a file by anyone, root included.
	unreadable := filepath.Join(dir, "a-directory.json")
	if err := os.Mkdir(unreadable, 0o700); err != nil {
		t.Fatal(err)
	}
	if got, err := LoginFile(unreadable); err == nil {
		t.Fatalf("LoginFile(unreadable) = %q", got)
	}
}

func TestEveryPlaceTheGuardLooksIsASecretToSandbox(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	login := filepath.Join(t.TempDir(), "github-user.json")
	told := filepath.Join(t.TempDir(), "owners-login.json")
	got := SecretPaths(writeConfig(t, `{"login":"`+login+`"}`), told, "")
	// Whether or not they exist yet: a sandbox profile is made before a
	// login may be.
	for _, want := range []string{told, login, ExpandHome(DefaultLogin), RepoCachePathFor(told), RepoCachePathFor(login)} {
		if !slices.Contains(got, want) {
			t.Errorf("SecretPaths() = %q; it leaves out %s", got, want)
		}
	}
	if slices.Contains(got, "") {
		t.Errorf("SecretPaths() = %q; an empty path names nothing", got)
	}
}

func TestALeftoverPrivateKeyLineIsIgnored(t *testing.T) {
	// An App config from before logins named a private key; the line does
	// nothing now, and the config still loads.
	if _, err := Load(writeConfig(t, `{"client_id":"Iv23test","owner":"jkjamies","private_key":"~/.agy-sdlc/secrets/github-app.pem"}`)); err != nil {
		t.Fatalf("Load() = %v", err)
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
		{"repo":"custom-kw","clone_url":"git@github.com:jkjamies/KodalityWasm.git","base_branch":"develop","env":{"CI":"true"},"setup":[["npm","ci"]],"checks":[{"name":"test","command":["npm","test"]}],"instruction_files":["AGENTS.md"],"protected_paths":[".github"],"blocking_severities":["critical"],"coderabbit_off":true,"coderabbit_deep_off":true,"coderabbit_verify":true,"model":"gemini-pro","budget":{"max_tokens":500000},"spend":{"max_tokens":2000000},"reviewers":["octocat"],"ignore_checks":["e2e"],"sandbox_checks":true},
		{"repo":"partial-kw","clone_url":"git@github.com:jkjamies/KodalityWasm.git","model":"gemini-flash"}
	]}`
	if err := os.WriteFile(orchPath, []byte(orchJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err = sess.ResolveRepoFrom(ctx, "custom-kw", orchPath)
	if err != nil || cfg.BaseBranch != "develop" || cfg.Model != "gemini-pro" || !cfg.SandboxChecks || !cfg.CodeRabbitOff || !cfg.CodeRabbitDeepOff || !cfg.CodeRabbitVerify || len(cfg.Reviewers) != 1 {
		t.Fatalf("ResolveRepoFrom(custom-kw) = %+v, %v", cfg, err)
	}
	if cfg.Budget.Tokens() != 500_000 || cfg.Budget.Reviews() != 5 || cfg.Budget.CheckFixes() != 5 || cfg.Budget.Minors() != 3 || cfg.Spend.Tokens() != 2_000_000 || cfg.Spend.Reviews() != 60 {
		t.Fatalf("ResolveRepoFrom(custom-kw) partial budget/spend overlay = %+v / %+v", cfg.Budget, cfg.Spend)
	}
	cfg, err = sess.ResolveRepoFrom(ctx, "jkjamies/KodalityWasm", orchPath)
	if err != nil || cfg.Model != "gemini-flash" {
		t.Fatalf("ResolveRepoFrom(jkjamies/KodalityWasm) = %+v, %v", cfg, err)
	}
	cfg, err = sess.ResolveRepoFrom(ctx, "partial-kw", orchPath)
	if err != nil || cfg.BaseBranch != "main" || cfg.Model != "gemini-flash" || cfg.CodeRabbitDeepOff {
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
	want := InstalledRepo{FullName: "jkjamies/alpha", CloneURL: "git@github.com:jkjamies/alpha.git", DefaultBranch: "main", Archived: true}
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
