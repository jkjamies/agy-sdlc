package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/page"
	"github.com/jkjamies/agy-sdlc/internal/platform/app"
	"github.com/jkjamies/agy-sdlc/internal/platform/githubauth"
)

// homeFiles are what a Jira setup leaves in a home, each file's JSON read
// with the home's own path taken out, so two homes' can be compared.
func homeFiles(t *testing.T, home string) map[string]any {
	t.Helper()
	out := map[string]any{}
	// The work root is named as resolved, as /private/var for /var on a Mac.
	realHome, err := filepath.EvalSymlinks(home)
	if err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{".agy-sdlc/github-app.json", ".agy-sdlc/accounts/jkjamies-app.json", ".agy-sdlc/orchestrator.json", "agy-settings.json"} {
		b, err := os.ReadFile(filepath.Join(home, rel))
		if err != nil {
			t.Fatalf("%s: %v", rel, err)
		}
		var v any
		if err := json.Unmarshal([]byte(strings.ReplaceAll(strings.ReplaceAll(string(b), realHome, "HOME"), home, "HOME")), &v); err != nil {
			t.Fatalf("%s isn't JSON: %v", rel, err)
		}
		out[rel] = v
	}
	token, err := os.ReadFile(filepath.Join(home, ".agy-sdlc", "secrets", "jira-token"))
	if err != nil {
		t.Fatal(err)
	}
	out["jira-token"] = string(token)
	return out
}

// jiraSetupHome is an empty home with the App's config made, as init makes
// it, pointed at the fake GitHub, and logged in, as login leaves it: what
// the CLI and the page both start from, since the page runs once the
// orchestrator does.
func jiraSetupHome(t *testing.T, github string) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	if code, err := initCmd([]string{"--client-id", "Iv23liTEST", "--owner", "jkjamies"}); code != 0 || err != nil {
		t.Fatalf("init = %d, %v", code, err)
	}
	acctPath := filepath.Join(home, ".agy-sdlc", "accounts", "jkjamies-app.json")
	var ac map[string]any
	if b, err := os.ReadFile(acctPath); err != nil || json.Unmarshal(b, &ac) != nil {
		t.Fatalf("the account config: %v", err)
	}
	ac["api"], ac["web"] = github, github
	if b, err := json.Marshal(ac); err != nil || os.WriteFile(acctPath, b, 0o600) != nil {
		t.Fatal(err)
	}
	_, e := newFlags("setup")
	saveLogin(t, e, "jkjamies")
	// agy's settings as agy leaves them, with a setting of its own to keep.
	if err := os.WriteFile(filepath.Join(home, "agy-settings.json"), []byte(`{"model": "gemini", "permissions": {"allow": ["read_file(*)"]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return home
}

func TestAJiraSetupIsTheSameThroughTheCLIAsThroughThePage(t *testing.T) {
	github := fakeRepos(t, map[string][]string{"jkjamies/KodalityWasm": {"package.json", "package-lock.json", "AGENTS.md"}},
		map[string]string{"jkjamies/KodalityWasm": `{"scripts": {"check": "astro check", "build": "astro build"}}`})
	jira := jiraServer(t)
	testJiraHTTP = jira.Client()
	t.Cleanup(func() { testJiraHTTP = nil })

	// Through the CLI alone.
	cliHome := jiraSetupHome(t, github.URL)
	settings := filepath.Join(cliHome, "agy-settings.json")
	run := func(cmd func([]string) (int, error), args ...string) {
		t.Helper()
		if code, err := cmd(args); code != 0 || err != nil {
			t.Fatalf("%q = %d, %v", args, code, err)
		}
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	w.WriteString("good-token\n")
	w.Close()
	stdin = r
	t.Cleanup(func() { stdin = os.Stdin })
	run(jiraCmd, "set", "--site", jira.URL, "--email", "me@acme.com", "--project", "KW")
	run(accountCmd, "set", "jkjamies-app", "--commit-author", "owner")
	// Its GitHub issues taken and stopped, and Jira stopped: each kept, off.
	run(repoCmd, "issues", "kodalitywasm", "on")
	run(repoCmd, "issues", "kodalitywasm", "off")
	run(repoCmd, "set", "kodalitywasm", "--base", "develop", "--model", "gemini-4-argon")
	run(agyRulesCmd, "--write", "--agy-settings", settings)
	run(jiraCmd, "off")
	// CodeRabbit review off, on, deep review off/on/off, review off again (preserving deep_off); verify on, off and on again.
	run(repoCmd, "coderabbit", "kodalitywasm", "off")
	run(repoCmd, "coderabbit", "kodalitywasm", "on")
	run(repoCmd, "coderabbit-deep", "kodalitywasm", "off")
	run(repoCmd, "coderabbit-deep", "kodalitywasm", "on")
	run(repoCmd, "coderabbit-deep", "kodalitywasm", "off")
	run(repoCmd, "coderabbit", "kodalitywasm", "off")
	if code, err := repoCmd([]string{"coderabbit-deep", "kodalitywasm", "on"}); code != 1 || err == nil {
		t.Fatalf("CLI coderabbit-deep while review off = %d, %v; want refusal", code, err)
	}
	run(repoCmd, "coderabbit-verify", "kodalitywasm", "on")
	run(repoCmd, "coderabbit-verify", "kodalitywasm", "off")
	run(repoCmd, "coderabbit-verify", "kodalitywasm", "on")
	// How models are chosen: a default, hydrator model, and two rules.
	run(modelCmd, "set", "--default", "gemini-3.8-flash-medium", "--hydrator", "gemini-4-hydrogen-high", "--rule", "feature high = gemini-4-argon", "--rule", "docs repo:kodalitywasm = gemini-3.8-flash-low")

	cli := homeFiles(t, cliHome)
	sameJSON(t, filepath.Join(cliHome, ".agy-sdlc", "github-app.json"),
		`{"review_bots": ["coderabbitai[bot]"]}`)
	sameJSON(t, filepath.Join(cliHome, ".agy-sdlc", "accounts", "jkjamies-app.json"),
		`{"id": "jkjamies-app", "client_id": "Iv23liTEST", "owner": "jkjamies", "api": "`+github.URL+`", "web": "`+github.URL+`", "commit_author": "owner"}`)
	sameJSON(t, filepath.Join(cliHome, ".agy-sdlc", "orchestrator.json"),
		`{"jira": {"base_url": "`+jira.URL+`", "email": "me@acme.com", "token_file": "~/.agy-sdlc/secrets/jira-token", "projects": ["KW"], "off": true},
		  "github": [{"repo": "kodalitywasm", "account": "jkjamies-app", "full_name": "jkjamies/KodalityWasm", "off": true, "clone_url": "https://github.com/jkjamies/KodalityWasm.git", "base_branch": "develop", "setup": [["npm", "ci"]], "checks": [{"name": "check", "command": ["npm", "run", "check"]}, {"name": "build", "command": ["npm", "run", "build"]}], "coderabbit_off": true, "coderabbit_deep_off": true, "coderabbit_verify": true, "model": "gemini-4-argon", "custom_base": true}],
		  "agent_model": {"default": "gemini-3.8-flash-medium", "hydrator": "gemini-4-hydrogen-high", "rules": [{"kind": "feature", "risk": "high", "model": "gemini-4-argon"}, {"kind": "docs", "repo": "kodalitywasm", "model": "gemini-3.8-flash-low"}]}}`)
	work, err := filepath.EvalSymlinks(filepath.Join(cliHome, ".agy-sdlc", "work"))
	if err != nil {
		t.Fatal(err)
	}
	sameJSON(t, settings, `{"model": "gemini", "permissions": {"allow": ["read_file(*)", "write_file(`+work+`/)"], "deny": ["mcp(*)"]}}`)
	if cli["jira-token"] != "good-token\n" {
		t.Errorf("the token saved = %q", cli["jira-token"])
	}
	if b, err := os.ReadFile(settings + ".agy-sdlc.bak"); err != nil || !strings.Contains(string(b), `"read_file(*)"]`) {
		t.Errorf("agy's settings as they were = %s, %v", b, err)
	}
	// serve takes every file, as written.
	if _, err := app.LoadRegistry(filepath.Join(cliHome, ".agy-sdlc", "github-app.json")); err != nil {
		t.Error(err)
	}
	if _, err := loadConfig(filepath.Join(cliHome, ".agy-sdlc", "orchestrator.json")); err != nil {
		t.Error(err)
	}
	_, cliEnv := newFlags("serve")
	if cfg, err := cliEnv.loadRepo("kodalitywasm"); err != nil || cfg.BaseBranch != "develop" || cfg.Model != "gemini-4-argon" || !cfg.CodeRabbitOff || !cfg.CodeRabbitDeepOff || !cfg.CodeRabbitVerify {
		t.Errorf("loadRepo(kodalitywasm) = %+v, %v", cfg, err)
	}

	// Through the page alone, from the same start.
	pageHome := jiraSetupHome(t, github.URL)
	_, e := newFlags("serve")
	s := &setup{e: e, work: filepath.Join(pageHome, ".agy-sdlc", "work"), settings: filepath.Join(pageHome, "agy-settings.json")}
	ctx := context.Background()
	must := func(said string, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%v (%s)", err, said)
		}
	}
	must(s.Jira(ctx, page.JiraForm{Site: jira.URL, Email: "me@acme.com", Token: "good-token", Projects: "KW"}, true))
	must(s.AccountEdit(ctx, page.AccountForm{ID: "jkjamies-app", AuthMode: "app", ClientID: "Iv23liTEST", Owner: "jkjamies", CommitAuthor: "owner", API: github.URL, Web: github.URL}))
	if st := s.State(); len(st.Agy.Missing) == 0 || st.Agy.Problem != "" {
		t.Errorf("before its rules, agy's state = %+v", st.Agy)
	}
	must(s.AgyRules())
	if st := s.State(); len(st.Agy.Missing) != 0 || st.Agy.Problem != "" {
		t.Errorf("after its rules, agy's state = %+v", st.Agy)
	}
	must(s.Tickets("kodalitywasm", true))
	must(s.Tickets("kodalitywasm", false))
	must(s.Repo(page.RepoForm{
		Repo:  "kodalitywasm",
		Base:  "develop",
		Model: "gemini-4-argon",
	}))
	must(s.JiraOn(false))
	must(s.CodeRabbit("kodalitywasm", false))
	must(s.CodeRabbit("kodalitywasm", true))
	must(s.CodeRabbitDeep("kodalitywasm", false))
	must(s.CodeRabbitDeep("kodalitywasm", true))
	must(s.CodeRabbitDeep("kodalitywasm", false))
	must(s.CodeRabbit("kodalitywasm", false))
	if _, err := s.CodeRabbitDeep("kodalitywasm", true); err == nil {
		t.Fatal("page CodeRabbitDeep while review off succeeded; want refusal")
	}
	must(s.CodeRabbitVerify("kodalitywasm", true))
	must(s.CodeRabbitVerify("kodalitywasm", false))
	must(s.CodeRabbitVerify("kodalitywasm", true))
	must(s.AgentModel(page.AgentModelForm{Default: "gemini-3.8-flash-medium", Hydrator: "gemini-4-hydrogen-high", Rules: "feature high = gemini-4-argon\n\ndocs repo:kodalitywasm = gemini-3.8-flash-low\n"}))
	if st := s.State(); st.Agent.Default != "gemini-3.8-flash-medium" || st.Agent.Hydrator != "gemini-4-hydrogen-high" || st.Agent.Rules != "feature high = gemini-4-argon\ndocs repo:kodalitywasm = gemini-3.8-flash-low" {
		t.Errorf("the page's agent models = %+v; it shows them as the form takes them", st.Agent)
	}
	if st := s.State(); len(st.Repos) != 1 || !st.Repos[0].CodeRabbitOff || !st.Repos[0].CodeRabbitDeepOff || !st.Repos[0].CodeRabbitVerify {
		t.Errorf("the page's repos = %+v; it shows CodeRabbit review off, deep off and verify on", st.Repos)
	}

	if got := homeFiles(t, pageHome); !reflect.DeepEqual(got, cli) {
		t.Errorf("the page's setup wrote\n%v\nwhere the CLI's wrote\n%v", got, cli)
	}

	// Hydrator limits and MCP settings stay identical between CLI and Setup page.
	t.Setenv("HOME", cliHome)
	run(hydratorCmd, "set", "--max-file-mb", "25", "--max-total-mb", "100", "--max-files", "12", "--max-tokens", "300000")
	run(hydratorCmd, "mcp", "set",
		"--tool", "google-developer-knowledge/search_documents",
		"--tool", "coderabbit_coderabbit/get_architecture_capabilities")
	t.Setenv("HOME", pageHome)
	must(s.Hydrator(page.HydratorForm{
		MaxFileMB:  "25",
		MaxTotalMB: "100",
		MaxFiles:   "12",
		MaxTokens:  "300000",
	}))
	must(s.HydratorMCP(page.HydratorMCPForm{
		Tools: []string{
			"coderabbit_coderabbit/get_architecture_capabilities",
			"google-developer-knowledge/search_documents",
		},
	}))
	if !reflect.DeepEqual(homeFiles(t, pageHome), homeFiles(t, cliHome)) {
		t.Errorf("hydrator config differed between page and CLI")
	}

	// Review provider, PR review, min severity, and review model stay identical between CLI and Setup page.
	t.Setenv("HOME", cliHome)
	run(repoCmd, "set", "kodalitywasm", "--review-provider", "coderabbit", "--coderabbit-pr=false", "--coderabbit-min-severity", "major")
	run(repoCmd, "set", "kodalitywasm", "--review-provider", "agy")
	run(modelCmd, "set", "--review", "gemini-4-neon-high")
	t.Setenv("HOME", pageHome)
	must(s.ReviewProvider("kodalitywasm", "coderabbit"))
	must(s.CodeRabbitPR("kodalitywasm", false))
	must(s.CodeRabbitMinSeverity("kodalitywasm", "major"))
	must(s.ReviewProvider("kodalitywasm", "agy"))
	if _, err := s.ReviewProvider("kodalitywasm", ""); err == nil {
		t.Fatal("page ReviewProvider with empty provider succeeded; want refusal")
	}
	if _, err := s.CodeRabbitPR("kodalitywasm", true); err == nil {
		t.Fatal("page CodeRabbitPR while review_provider=agy succeeded; want refusal")
	}
	if _, err := s.CodeRabbitMinSeverity("kodalitywasm", "critical"); err == nil {
		t.Fatal("page CodeRabbitMinSeverity while review_provider=agy succeeded; want refusal")
	}
	must(s.AgentModel(page.AgentModelForm{
		Default:  "gemini-3.8-flash-medium",
		Review:   "gemini-4-neon-high",
		Hydrator: "gemini-4-hydrogen-high",
		Rules:    "feature high = gemini-4-argon\ndocs repo:kodalitywasm = gemini-3.8-flash-low",
	}))
	if st := s.State(); st.Agent.Review != "gemini-4-neon-high" || st.Agent.BuiltinReview == "" {
		t.Errorf("page AgentModel review state = %+v", st.Agent)
	}
	if st := s.State(); len(st.Repos) != 1 || st.Repos[0].ReviewProvider != "agy" || !st.Repos[0].CodeRabbitPROff || st.Repos[0].CodeRabbitMinSeverity != "major" {
		t.Errorf("page RepoState review fields = %+v", st.Repos)
	}
	if !reflect.DeepEqual(homeFiles(t, pageHome), homeFiles(t, cliHome)) {
		t.Errorf("review provider/model config differed between page and CLI")
	}
}

func multiHomeFiles(t *testing.T, home string, accountIDs []string) map[string]any {
	t.Helper()
	out := map[string]any{}
	realHome, err := filepath.EvalSymlinks(home)
	if err != nil {
		t.Fatal(err)
	}
	rels := []string{".agy-sdlc/github-app.json", ".agy-sdlc/orchestrator.json"}
	for _, id := range accountIDs {
		rels = append(rels, ".agy-sdlc/accounts/"+id+".json")
	}
	for _, rel := range rels {
		b, err := os.ReadFile(filepath.Join(home, rel))
		if err != nil {
			t.Fatalf("%s: %v", rel, err)
		}
		var v any
		if err := json.Unmarshal([]byte(strings.ReplaceAll(strings.ReplaceAll(string(b), realHome, "HOME"), home, "HOME")), &v); err != nil {
			t.Fatalf("%s isn't JSON: %v", rel, err)
		}
		out[rel] = v
	}
	return out
}

func fakeMultiAccountServer(t *testing.T, tokAlice, tokBob string) *httptest.Server {
	t.Helper()
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		switch {
		case r.URL.Path == "/user":
			if auth == "Bearer "+tokAlice {
				_ = json.NewEncoder(w).Encode(map[string]any{"login": "alice", "id": 10})
				return
			}
			if auth == "Bearer "+tokBob {
				_ = json.NewEncoder(w).Encode(map[string]any{"login": "bob_emu", "id": 20})
				return
			}
			http.Error(w, `{"message":"Bad credentials"}`, http.StatusUnauthorized)
		case r.URL.Path == "/user/installations" && auth == "Bearer "+tokAlice:
			_ = json.NewEncoder(w).Encode(map[string]any{"installations": []any{map[string]any{
				"id":          1,
				"account":     map[string]any{"login": "org-a"},
				"permissions": map[string]string{"actions": "read", "checks": "read", "statuses": "read"},
			}}})
		case r.URL.Path == "/user/installations/1/repositories" && auth == "Bearer "+tokAlice:
			_ = json.NewEncoder(w).Encode(map[string]any{"repositories": []any{
				map[string]any{"full_name": "org-a/only-a", "clone_url": srv.URL + "/org-a/only-a.git", "ssh_url": "git@github.com:org-a/only-a.git", "default_branch": "main"},
				map[string]any{"full_name": "org-shared/shared", "clone_url": srv.URL + "/org-shared/shared.git", "ssh_url": "git@github.com:org-shared/shared.git", "default_branch": "main"},
			}})
		case r.URL.Path == "/user/repos" && auth == "Bearer "+tokBob:
			_ = json.NewEncoder(w).Encode([]any{
				map[string]any{"full_name": "org-b/only-b", "clone_url": srv.URL + "/org-b/only-b.git", "ssh_url": "git@github.com:org-b/only-b.git", "default_branch": "main"},
				map[string]any{"full_name": "org-shared/shared", "clone_url": srv.URL + "/org-shared/shared.git", "ssh_url": "git@github.com:org-shared/shared.git", "default_branch": "main"},
			})
		case strings.HasPrefix(r.URL.Path, "/repos/") && strings.HasSuffix(r.URL.Path, "/contents"):
			_ = json.NewEncoder(w).Encode([]map[string]string{{"name": "go.mod", "type": "file"}})
		case strings.HasPrefix(r.URL.Path, "/repos/"):
			full := strings.TrimPrefix(r.URL.Path, "/repos/")
			_ = json.NewEncoder(w).Encode(map[string]any{"full_name": full, "clone_url": srv.URL + "/" + full + ".git", "default_branch": "main"})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func saveAccountLogin(t *testing.T, e *env, accountID, login, token string) {
	t.Helper()
	reg, err := e.registry()
	if err != nil {
		t.Fatal(err)
	}
	ac, err := reg.ResolveAccount(accountID)
	if err != nil {
		t.Fatal(err)
	}
	toks := githubauth.Tokens{
		Login:          login,
		ID:             10,
		Access:         token,
		Refresh:        "ghr" + "_parity",
		AccessExpires:  time.Now().Add(time.Hour),
		RefreshExpires: time.Now().Add(30 * 24 * time.Hour),
	}
	if err := (githubauth.Store{Path: ac.LoginPath()}).Save(toks); err != nil {
		t.Fatal(err)
	}
}

func TestMultiAccountOperationsHaveFullCLIAndSetupPageParity(t *testing.T) {
	tokAlice := synthAppTok("aliceparity01")
	tokBob := synthPAT("bobparity0123456")
	srv := fakeMultiAccountServer(t, tokAlice, tokBob)

	setupBase := func(t *testing.T) string {
		t.Helper()
		home := t.TempDir()
		t.Setenv("HOME", home)
		if code, err := initCmd([]string{"--client-id", "Iv23liALICE", "--owner", "alice"}); code != 0 || err != nil {
			t.Fatalf("init = %d, %v", code, err)
		}
		if code, err := accountCmd([]string{"set", "alice-app", "--api", srv.URL, "--web", srv.URL}); code != 0 || err != nil {
			t.Fatalf("account set alice-app = %d, %v", code, err)
		}
		_, e := newFlags("setup")
		saveAccountLogin(t, e, "alice-app", "alice", tokAlice)
		return home
	}

	run := func(cmd func([]string) (int, error), args ...string) {
		t.Helper()
		if code, err := cmd(args); code != 0 || err != nil {
			t.Fatalf("%q = %d, %v", args, code, err)
		}
	}

	// CLI path.
	cliHome := setupBase(t)
	run(accountCmd, "add", "bob-pat", "--mode", "token", "--owner", "bob_emu", "--api", srv.URL, "--web", srv.URL)
	run(accountCmd, "set", "alice-app", "--commit-author", "owner", "--max-rounds", "9", "--cap-label", "alice-cap", "--review-bot", "coderabbitai[bot]")
	run(appCmd, "set", "--max-rounds", "7", "--cap-label", "team-human", "--review-bot", "coderabbitai[bot]", "--review-bot", "reviewbot[bot]")
	fakeStdin(t, tokBob+"\n")
	run(loginCmd, "--account", "bob-pat", "--token")
	run(repoCmd, "sync", "--account", "bob-pat", "--refresh")
	run(repoCmd, "sync", "--refresh")
	run(repoCmd, "set", "shared", "--account", "bob-pat")
	run(logoutCmd, "--account", "bob-pat")
	run(accountCmd, "add", "extra-pat", "--mode", "token", "--owner", "extra_user", "--api", srv.URL, "--web", srv.URL)
	run(accountCmd, "remove", "extra-pat", "--force", "--delete-secrets")
	cliSnap := multiHomeFiles(t, cliHome, []string{"alice-app", "bob-pat"})

	// Setup page path.
	pageHome := setupBase(t)
	_, e := newFlags("serve")
	s := &setup{e: e, work: filepath.Join(pageHome, ".agy-sdlc", "work")}
	ctx := context.Background()
	must := func(said string, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%v (%s)", err, said)
		}
	}
	must(s.AccountAdd(ctx, page.AccountForm{ID: "bob-pat", AuthMode: "token", Owner: "bob_emu", API: srv.URL, Web: srv.URL}))
	must(s.AccountEdit(ctx, page.AccountForm{ID: "alice-app", AuthMode: "app", ClientID: "Iv23liALICE", Owner: "alice", CommitAuthor: "owner", API: srv.URL, Web: srv.URL, MaxRounds: "9", CapLabel: "alice-cap", ReviewBots: "coderabbitai[bot]"}))
	must(s.Defaults(page.DefaultsForm{MaxRounds: "7", CapLabel: "team-human", ReviewBots: "coderabbitai[bot], reviewbot[bot]"}))
	must(s.AccountToken(ctx, "bob-pat", tokBob))
	must(s.AccountRefresh(ctx, "bob-pat"))
	must(s.AccountsSyncAll(ctx))
	must(s.RepoAccount(ctx, "shared", "bob-pat"))
	must(s.AccountLogout("bob-pat"))
	must(s.AccountAdd(ctx, page.AccountForm{ID: "extra-pat", AuthMode: "token", Owner: "extra_user", API: srv.URL, Web: srv.URL}))
	must(s.AccountRemove("extra-pat", true, true))
	pageSnap := multiHomeFiles(t, pageHome, []string{"alice-app", "bob-pat"})

	if !reflect.DeepEqual(pageSnap, cliSnap) {
		t.Errorf("multi-account Setup page wrote\n%#v\nwhere CLI wrote\n%#v", pageSnap, cliSnap)
	}
	if _, err := os.Stat(filepath.Join(pageHome, ".agy-sdlc", "accounts", "extra-pat.json")); !os.IsNotExist(err) {
		t.Errorf("extra-pat.json still exists after Setup AccountRemove: %v", err)
	}
	if _, err := os.Stat(filepath.Join(pageHome, ".agy-sdlc", "secrets", "github-user-bob-pat.json")); !os.IsNotExist(err) {
		t.Errorf("bob-pat login still exists after Setup AccountLogout: %v", err)
	}
}
