package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/jkjamies/agy-sdlc/internal/app"
	"github.com/jkjamies/agy-sdlc/internal/page"
	"github.com/jkjamies/agy-sdlc/internal/repoconfig"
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
	for _, rel := range []string{".agy-sdlc/github-app.json", ".agy-sdlc/orchestrator.json", ".agy-sdlc/repos/kodalitywasm.json", "agy-settings.json"} {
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
	appPath := filepath.Join(home, ".agy-sdlc", "github-app.json")
	var ac map[string]any
	if b, err := os.ReadFile(appPath); err != nil || json.Unmarshal(b, &ac) != nil {
		t.Fatalf("the App config: %v", err)
	}
	ac["api"], ac["web"] = github, github
	if b, err := json.Marshal(ac); err != nil || os.WriteFile(appPath, b, 0o600) != nil {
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
	run(repoCmd, "add", "jkjamies/KodalityWasm")
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	w.WriteString("good-token\n")
	w.Close()
	stdin = r
	t.Cleanup(func() { stdin = os.Stdin })
	run(jiraCmd, "set", "--site", jira.URL, "--email", "me@acme.com", "--project", "KW=kodalitywasm")
	run(appCmd, "set", "--commit-author", "owner")
	run(repoCmd, "set", "kodalitywasm", "--sandbox-checks=true", "--reviewer", "octocat")
	run(agyRulesCmd, "--write", "--agy-settings", settings)
	// Its GitHub issues taken and stopped, and Jira stopped: each kept, off.
	run(repoCmd, "issues", "kodalitywasm", "on")
	run(repoCmd, "issues", "kodalitywasm", "off")
	run(jiraCmd, "off")
	// CodeRabbit off, on and off again.
	run(repoCmd, "coderabbit", "kodalitywasm", "off")
	run(repoCmd, "coderabbit", "kodalitywasm", "on")
	run(repoCmd, "coderabbit", "kodalitywasm", "off")
	// How models are chosen: a default and two rules.
	run(modelCmd, "set", "--default", "gemini-3.8-flash-medium", "--rule", "feature high = gemini-4-argon", "--rule", "docs repo:kodalitywasm = gemini-3.8-flash-low")

	cli := homeFiles(t, cliHome)
	sameJSON(t, filepath.Join(cliHome, ".agy-sdlc", "github-app.json"),
		`{"client_id": "Iv23liTEST", "owner": "jkjamies", "review_bots": ["coderabbitai[bot]"], "api": "`+github.URL+`", "web": "`+github.URL+`", "commit_author": "owner"}`)
	sameJSON(t, filepath.Join(cliHome, ".agy-sdlc", "orchestrator.json"),
		`{"jira": {"base_url": "`+jira.URL+`", "email": "me@acme.com", "token_file": "~/.agy-sdlc/secrets/jira-token", "projects": {"KW": {"repos": ["kodalitywasm"]}}, "off": true},
		  "github": [{"repo": "kodalitywasm", "off": true}],
		  "agent_model": {"default": "gemini-3.8-flash-medium", "rules": [{"kind": "feature", "risk": "high", "model": "gemini-4-argon"}, {"kind": "docs", "repo": "kodalitywasm", "model": "gemini-3.8-flash-low"}]}}`)
	sameJSON(t, filepath.Join(cliHome, ".agy-sdlc", "repos", "kodalitywasm.json"), `{
		"name": "kodalitywasm", "clone_url": "git@github.com:jkjamies/KodalityWasm.git", "base_branch": "trunk",
		"setup": [["npm", "ci"]],
		"checks": [{"name": "check", "command": ["npm", "run", "check"]}, {"name": "build", "command": ["npm", "run", "build"]}],
		"instruction_files": ["AGENTS.md", "CLAUDE.md", "GEMINI.md"],
		"protected_paths": [".github/", "**/CODEOWNERS", ".agents/", ".claude/", ".gemini/", ".cursor/", ".vscode/"],
		"blocking_severities": ["critical", "major"],
		"sandbox_checks": true, "reviewers": ["octocat"], "coderabbit_off": true}`)
	work, err := filepath.EvalSymlinks(filepath.Join(cliHome, ".agy-sdlc", "work"))
	if err != nil {
		t.Fatal(err)
	}
	sameJSON(t, settings, `{"model": "gemini", "permissions": {"allow": ["read_file(*)", "write_file(`+work+`/)"]}}`)
	if cli["jira-token"] != "good-token\n" {
		t.Errorf("the token saved = %q", cli["jira-token"])
	}
	if b, err := os.ReadFile(settings + ".agy-sdlc.bak"); err != nil || !strings.Contains(string(b), `"read_file(*)"]`) {
		t.Errorf("agy's settings as they were = %s, %v", b, err)
	}
	// serve takes every file, as written.
	if _, err := app.Load(filepath.Join(cliHome, ".agy-sdlc", "github-app.json")); err != nil {
		t.Error(err)
	}
	if _, err := loadConfig(filepath.Join(cliHome, ".agy-sdlc", "orchestrator.json")); err != nil {
		t.Error(err)
	}
	if _, err := repoconfig.Load(filepath.Join(cliHome, ".agy-sdlc", "repos"), "kodalitywasm"); err != nil {
		t.Error(err)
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
	must(s.Add(ctx, "jkjamies/KodalityWasm"))
	must(s.Jira(ctx, page.JiraForm{Site: jira.URL, Email: "me@acme.com", Token: "good-token", Projects: "KW=kodalitywasm"}, true))
	must(s.App(ctx, page.AppForm{ClientID: "Iv23liTEST", Owner: "jkjamies", CommitAuthor: "owner"}))
	// The repo config's editor, as the owner types into it.
	view, err := s.File("repo", "kodalitywasm")
	if err != nil {
		t.Fatal(err)
	}
	o, err := parseObject([]byte(view.Content))
	if err != nil {
		t.Fatal(err)
	}
	_ = o.Set("sandbox_checks", true)
	_ = o.Set("reviewers", []string{"octocat"})
	typed, _ := o.JSON()
	must(s.SaveFile("repo", "kodalitywasm", string(typed)))
	if st := s.State(); len(st.Agy.Missing) != 1 || st.Agy.Problem != "" {
		t.Errorf("before its rules, agy's state = %+v", st.Agy)
	}
	must(s.AgyRules())
	if st := s.State(); len(st.Agy.Missing) != 0 || st.Agy.Problem != "" {
		t.Errorf("after its rules, agy's state = %+v", st.Agy)
	}
	must(s.Tickets("kodalitywasm", true))
	must(s.Tickets("kodalitywasm", false))
	must(s.JiraOn(false))
	must(s.CodeRabbit("kodalitywasm", false))
	must(s.CodeRabbit("kodalitywasm", true))
	must(s.CodeRabbit("kodalitywasm", false))
	must(s.AgentModel(page.AgentModelForm{Default: "gemini-3.8-flash-medium", Rules: "feature high = gemini-4-argon\n\ndocs repo:kodalitywasm = gemini-3.8-flash-low\n"}))
	if st := s.State(); st.Agent.Default != "gemini-3.8-flash-medium" || st.Agent.Rules != "feature high = gemini-4-argon\ndocs repo:kodalitywasm = gemini-3.8-flash-low" {
		t.Errorf("the page's agent models = %+v; it shows them as the form takes them", st.Agent)
	}
	if st := s.State(); len(st.Repos) != 1 || !st.Repos[0].CodeRabbitOff {
		t.Errorf("the page's repos = %+v; it shows CodeRabbit off", st.Repos)
	}

	if got := homeFiles(t, pageHome); !reflect.DeepEqual(got, cli) {
		t.Errorf("the page's setup wrote\n%v\nwhere the CLI's wrote\n%v", got, cli)
	}
}
