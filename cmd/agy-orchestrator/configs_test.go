package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/page"
	"github.com/jkjamies/agy-sdlc/internal/platform/app"
)

// unchanged fails t unless the file at path is as before.
func unchanged(t *testing.T, path string, before []byte, what string) {
	t.Helper()
	if after, _ := os.ReadFile(path); string(after) != string(before) {
		t.Errorf("%s changed %s:\n%s", what, path, after)
	}
}

// fakeToken is a GitHub token's shape, which the secret scan knows.
var fakeToken = "ghp_" + strings.Repeat("A1b2", 9)

func TestAppSetChangesWhatItIsGivenAndKeepsTheRest(t *testing.T) {
	e, _ := setupEnv(t, "")
	if code, err := appCmd(append([]string{"set", "--max-rounds", "12", "--cap-label", "owner-review"}, cliFlags(e)...)); code != 0 || err != nil {
		t.Fatalf("app set = %d, %v", code, err)
	}
	b, _ := os.ReadFile(e.appPath)
	defs, err := app.ParseDefaults(b, e.appPath)
	if err != nil || defs.MaxRounds != 12 || defs.CapLabel != "owner-review" || len(defs.ReviewBots) != 1 {
		t.Fatalf("after app set, defaults = %+v, %v", defs, err)
	}
	if !strings.HasPrefix(strings.TrimSpace(string(b)), "{\n  \"review_bots\"") {
		t.Errorf("the keys didn't keep their order:\n%s", b)
	}
	for name, args := range map[string][]string{
		"no setting":          {"set"},
		"max-rounds zero":     {"set", "--max-rounds", "0"},
		"max-rounds too high": {"set", "--max-rounds", "16"},
		"no set":              {"--max-rounds", "5"},
		"an extra word":       {"set", "--max-rounds", "5", "extra"},
	} {
		if code, err := appCmd(append(args, cliFlags(e)...)); code != 1 || err == nil {
			t.Errorf("app %s = %d, %v; want a refusal", name, code, err)
		}
		unchanged(t, e.appPath, b, "app "+name)
	}
	// Per-account settings live under account set.
	saveLogin(t, e, "jkjamies")
	owner := "someone"
	if said, err := e.setAccount("jkjamies-app", accountSettings{Owner: &owner}); err != nil || !strings.Contains(said, "Log in again as someone") {
		t.Errorf("a new owner = %q, %v", said, err)
	}
	acctPath := app.AccountPath(e.appPath, "jkjamies-app")
	ab, _ := os.ReadFile(acctPath)
	for name, args := range map[string][]string{
		"no setting":          {"set", "jkjamies-app"},
		"a name for an owner": {"set", "jkjamies-app", "--owner", "Mona Lisa"},
		"an @ before a login": {"set", "jkjamies-app", "--owner", "@octocat"},
		"a bad client ID":     {"set", "jkjamies-app", "--client-id", "Iv23 li"},
		"an empty client ID":  {"set", "jkjamies-app", "--client-id", ""},
		"an unknown author":   {"set", "jkjamies-app", "--commit-author", "agent"},
		"max-rounds zero":     {"set", "jkjamies-app", "--max-rounds", "0"},
		"max-rounds too high": {"set", "jkjamies-app", "--max-rounds", "16"},
	} {
		if code, err := accountCmd(append(args, cliFlags(e)...)); code != 1 || err == nil {
			t.Errorf("account %s = %d, %v; want a refusal", name, code, err)
		}
		unchanged(t, acctPath, ab, "account "+name)
	}
	// With no defaults file yet, app set creates one with default review_bots.
	if err := os.Remove(e.appPath); err != nil {
		t.Fatal(err)
	}
	r := 8
	if _, err := e.setDefaults(defaultsSettings{MaxRounds: &r}); err != nil {
		t.Fatal(err)
	}
	if d, err := app.LoadDefaults(e.appPath); err != nil || d.MaxRounds != 8 || len(d.ReviewBots) != 1 {
		t.Errorf("first defaults file = %+v, %v", d, err)
	}
}

func TestRepoSetChangesWhatItIsGivenAndKeepsTheRest(t *testing.T) {
	e, _ := setupEnv(t, "")
	set := []string{
		"set", "other",
		"--base", "trunk",
		"--check", "test=go test -race ./...",
		"--check", "vet=go vet ./...",
		"--setup", "go mod download",
		"--sandbox-checks=false",
		"--model", "gemini-pro",
		"--max-check-fixes", "6",
		"--minor-threshold", "3",
		"--max-tokens", "9000000",
		"--max-duration", "4h",
		"--spend-tokens", "90000000",
		"--spend-reviews", "80",
	}
	if code, err := repoCmd(append(set, cliFlags(e)...)); code != 0 || err != nil {
		t.Fatalf("repo set = %d, %v", code, err)
	}
	cfg, err := e.loadRepo("other")
	if err != nil {
		t.Fatal(err)
	}
	checks := len(cfg.Checks) == 2 && strings.Join(cfg.Checks[0].Command, " ") == "go test -race ./..." && len(cfg.Setup) == 1 && !cfg.SandboxChecks
	limits := cfg.Budget.CheckFixes() == 6 && cfg.Budget.Minors() == 3 && cfg.Budget.Tokens() == 9_000_000 && cfg.Budget.Duration() == 4*time.Hour && cfg.Spend.Tokens() == 90_000_000 && cfg.Spend.Reviews() == 80
	if cfg.BaseBranch != "trunk" || !checks || !limits || cfg.Model != "gemini-pro" || len(cfg.Reviewers) != 1 || cfg.CloneURL != "git@github.com:jkjamies/Other.git" {
		t.Fatalf("after repo set, the config = %+v", cfg)
	}
	b, _ := os.ReadFile(e.orchPath)
	for name, args := range map[string][]string{
		"no setting":         {"set", "other"},
		"no such config":     {"set", "missing", "--base", "main"},
		"no name":            {"set", "--base", "main"},
		"a name it can't be": {"set", "Other", "--base", "main"},
		"no base":            {"set", "other", "--base", ""},
		"a check with none":  {"set", "other", "--check", "test="},
		"a credential":       {"set", "other", "--setup", "echo " + fakeToken},
		"a bad reviewer":     {"set", "other", "--reviewer", "a b"},
		"high check-fixes":   {"set", "other", "--max-check-fixes", "11"},
		"zero spend-reviews": {"set", "other", "--spend-reviews", "0"},
	} {
		if code, err := repoCmd(append(args, cliFlags(e)...)); code != 1 || err == nil {
			t.Errorf("repo %s = %d, %v; want a refusal", name, code, err)
		} else if strings.Contains(err.Error(), fakeToken) {
			t.Errorf("repo %s's refusal shows the credential: %v", name, err)
		}
		unchanged(t, e.orchPath, b, "repo "+name)
	}
}

// editorScript is an editor that writes each of edits in turn over the
// file it is given, one a run.
func editorScript(t *testing.T, edits ...string) []string {
	t.Helper()
	dir := t.TempDir()
	for i, body := range edits {
		if err := os.WriteFile(filepath.Join(dir, "edit"+string(rune('0'+i))), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	script := filepath.Join(dir, "editor")
	body := "#!/bin/sh\nn=$(cat '" + dir + "/n' 2>/dev/null || echo 0)\necho $((n+1)) > '" + dir + "/n'\ncp '" + dir + "/edit'$n \"$1\"\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	return []string{script}
}

func TestEditSavesAnEditOnlyOnceItLoads(t *testing.T) {
	e, _ := setupEnv(t, "")
	f, err := e.file("orchestrator", "")
	if err != nil {
		t.Fatal(err)
	}
	before, _ := f.Read()
	good := strings.Replace(string(before), `"main"`, `"trunk"`, 1)
	bad := `{"every": "1s"}`
	var out strings.Builder
	// A bad edit, and no second try: nothing is saved.
	if _, err := f.edit(editorScript(t, bad), strings.NewReader("n\n"), &out); err == nil || !strings.Contains(out.String(), "is under") {
		t.Fatalf("a bad edit = %v, said %q", err, out.String())
	}
	unchanged(t, f.Path, before, "a bad edit")
	// A bad edit, then a good one on the second try.
	if said, err := f.edit(editorScript(t, bad, good), strings.NewReader("\n"), &out); err != nil || !strings.HasPrefix(said, "Saved") {
		t.Fatalf("a bad edit, then a good one = %q, %v", said, err)
	}
	if cfg, err := e.loadRepo("demo"); err != nil || cfg.BaseBranch != "trunk" {
		t.Fatalf("the good edit = %+v, %v", cfg, err)
	}
	// No change is no write.
	now, _ := f.Read()
	if said, err := f.edit(editorScript(t, string(now)), strings.NewReader(""), &out); err != nil || !strings.HasPrefix(said, "No change") {
		t.Errorf("no change = %q, %v", said, err)
	}
	// An editor that fails saves nothing.
	if _, err := f.edit([]string{"false"}, strings.NewReader(""), &out); err == nil {
		t.Error("a failed editor saved")
	}
	unchanged(t, f.Path, now, "a failed editor")
	for _, args := range [][]string{{}, {"repo"}, {"account"}, {"account", "BAD_ID"}, {"app", "x"}, {"orchestrator", "x"}, {"files"}, {"repo", "a"}} {
		if code, err := editCmd(append(args, cliFlags(e)...)); code != 1 || err == nil {
			t.Errorf("edit %q = %d, %v; want a refusal", args, code, err)
		}
	}
	// edit account validates the account JSON against the file ID.
	af, err := e.file("account", "jkjamies-app")
	if err != nil {
		t.Fatal(err)
	}
	if err := af.Replace([]byte(`{"id":"wrong","client_id":"Iv1.test","owner":"jkjamies"}`)); err == nil {
		t.Error("edit account accepted mismatched id")
	}
}

func TestAnEditCantSendJirasTokenSomewhereElse(t *testing.T) {
	e, _ := setupEnv(t, "")
	f, _ := e.file("orchestrator", "")
	jira := `"jira": {"base_url": "https://acme.atlassian.net", "email": "me@acme.com", "token_file": "~/t", "projects": ["KW"]}`
	// Jira comes in through its own setup, which tests the token first.
	if err := f.Replace([]byte(`{"github": [{"repo": "demo"}], ` + jira + `}`)); err == nil || !strings.Contains(err.Error(), "jira set") {
		t.Fatalf("Jira added in an edit = %v", err)
	}
	if err := os.WriteFile(f.Path, []byte(`{"github": [{"repo": "demo"}], `+jira+`}`), 0o600); err != nil {
		t.Fatal(err)
	}
	before, _ := f.Read()
	for name, body := range map[string]string{
		"another site":       strings.Replace(string(before), "acme.atlassian.net", "evil.example", 1),
		"another email":      strings.Replace(string(before), "me@acme.com", "you@acme.com", 1),
		"another token file": strings.Replace(string(before), `"~/t"`, `"~/u"`, 1),
		"a cloud ID":         strings.Replace(string(before), `"token_file"`, `"cloud_id": "0123abcd-0123-4567-89ab-0123456789ab", "token_file"`, 1),
	} {
		if err := f.Replace([]byte(body)); err == nil || !strings.Contains(err.Error(), "jira set") {
			t.Errorf("an edit to %s = %v", name, err)
		}
		unchanged(t, f.Path, before, "an edit to "+name)
	}
	// Its projects change in an edit, and Jira can go.
	if err := f.Replace([]byte(strings.Replace(string(before), `"KW"`, `"KX"`, 1))); err != nil {
		t.Errorf("an edit to the projects = %v", err)
	}
	if err := f.Replace([]byte(`{"github": [{"repo": "demo"}]}`)); err != nil {
		t.Errorf("an edit that takes Jira out = %v", err)
	}
}

func TestJiraSetAndTestOnTheCLI(t *testing.T) {
	e, _ := setupEnv(t, "")
	jira := jiraServer(t)
	testJiraHTTP = jira.Client()
	t.Cleanup(func() { testJiraHTTP = nil })
	token := func(s string) {
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		w.WriteString(s)
		w.Close()
		stdin = r
	}
	t.Cleanup(func() { stdin = os.Stdin })
	tokenFile := filepath.Join(os.Getenv("HOME"), ".agy-sdlc", "secrets", "jira-token")
	// A test saves nothing.
	token("good-token\n")
	before, _ := os.ReadFile(e.orchPath)
	if code, err := jiraCmd(append([]string{"test", "--site", jira.URL, "--email", "me@acme.com", "--project", "KW"}, cliFlags(e)...)); code != 0 || err != nil {
		t.Fatalf("jira test = %d, %v", code, err)
	}
	unchanged(t, e.orchPath, before, "jira test")
	if _, err := os.Stat(tokenFile); !os.IsNotExist(err) {
		t.Fatalf("jira test saved the token: %v", err)
	}
	token("good-token\n")
	if code, err := jiraCmd(append([]string{"set", "--site", jira.URL, "--email", "me@acme.com", "--project", "KW", "--project", "OT"}, cliFlags(e)...)); code != 0 || err != nil {
		t.Fatalf("jira set = %d, %v", code, err)
	}
	c, err := loadConfig(e.orchPath)
	if err != nil || c.Jira == nil || c.Jira.BaseURL != jira.URL || !slices.Equal(c.Jira.Projects, []string{"KW", "OT"}) {
		t.Fatalf("after jira set, the config = %+v, %v", c.Jira, err)
	}
	if b, err := os.ReadFile(tokenFile); err != nil || string(b) != "good-token\n" {
		t.Fatalf("the token file = %q, %v", b, err)
	}
	// What isn't given keeps what is saved, the token too, and a project
	// named is added to those saved, the rest kept.
	token("")
	if code, err := jiraCmd(append([]string{"set", "--project", "APP"}, cliFlags(e)...)); code != 0 || err != nil {
		t.Fatalf("jira set of one project = %d, %v", code, err)
	}
	c, _ = loadConfig(e.orchPath)
	if c.Jira.BaseURL != jira.URL || !slices.Equal(c.Jira.Projects, []string{"KW", "OT", "APP"}) {
		t.Fatalf("after jira set --project APP, jira = %+v", c.Jira)
	}
	// KEY= stops taking a project.
	token("")
	if code, err := jiraCmd(append([]string{"set", "--project", "OT=", "--project", "-APP"}, cliFlags(e)...)); code != 0 || err != nil {
		t.Fatalf("jira set --project OT= = %d, %v", code, err)
	}
	if c, _ := loadConfig(e.orchPath); !slices.Equal(c.Jira.Projects, []string{"KW"}) {
		t.Errorf("after jira set --project OT=, jira = %+v", c.Jira.Projects)
	}
	// A change of nothing but the email keeps the projects and the token:
	// the same email, here, so the saved token is still for it.
	token("")
	if code, err := jiraCmd(append([]string{"set", "--email", "me@acme.com"}, cliFlags(e)...)); code != 0 || err != nil {
		t.Fatalf("jira set --email alone = %d, %v", code, err)
	}
	if c, _ := loadConfig(e.orchPath); !slices.Equal(c.Jira.Projects, []string{"KW"}) {
		t.Errorf("after jira set --email, the projects = %+v", c.Jira.Projects)
	}
	// The saved token goes to no other site.
	before, _ = os.ReadFile(e.orchPath)
	token("")
	if code, err := jiraCmd(append([]string{"set", "--site", "https://evil.example"}, cliFlags(e)...)); code != 1 || err == nil {
		t.Errorf("the saved token to another site = %d, %v", code, err)
	}
	unchanged(t, e.orchPath, before, "the saved token to another site")
	token("bad-token\n")
	if code, err := jiraCmd(append([]string{"set"}, cliFlags(e)...)); code != 1 || err == nil {
		t.Errorf("a token Jira refuses = %d, %v", code, err)
	}
	unchanged(t, e.orchPath, before, "a token Jira refuses")
	for _, args := range [][]string{{}, {"save"}, {"set", "extra"}} {
		if code, err := jiraCmd(append(args, cliFlags(e)...)); code != 1 || err == nil {
			t.Errorf("jira %q = %d, %v; want a refusal", args, code, err)
		}
	}
}

func TestAgyRulesAddsWhatAgyLacksAndKeepsTheRest(t *testing.T) {
	e, _ := setupEnv(t, "")
	dir := t.TempDir()
	settings := filepath.Join(dir, "settings.json")
	work := filepath.Join(dir, "work")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	w, _ := filepath.EvalSymlinks(work)
	args := append([]string{"--write", "--agy-settings", settings, "--work", work}, cliFlags(e)...)
	if code, err := agyRulesCmd(args); code != 1 || err == nil || !strings.Contains(err.Error(), "sign in to agy") {
		t.Errorf("with no settings = %d, %v", code, err)
	}
	for name, body := range map[string]string{"not JSON": `{`, "a list": `[]`, "allow not a list": `{"permissions": {"allow": "x"}}`, "deny not a list": `{"permissions": {"deny": "x"}}`} {
		if err := os.WriteFile(settings, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if code, err := agyRulesCmd(args); code != 1 || err == nil {
			t.Errorf("settings %s = %d, %v", name, code, err)
		}
		unchanged(t, settings, []byte(body), "settings "+name)
	}
	original := `{"model": "x", "apiKey": "do-not-show", "permissions": {"allow": ["read_file(*)"], "deny": ["rm"]}}`
	if err := os.WriteFile(settings, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	said, err := addAgyRules(settings, []string{"write_file(" + w + "/)", "read_file(*)"})
	if err != nil || strings.Contains(said, "do-not-show") || !strings.Contains(said, "write_file(") {
		t.Fatalf("addAgyRules = %q, %v", said, err)
	}
	sameJSON(t, settings, `{"model": "x", "apiKey": "do-not-show", "permissions": {"allow": ["read_file(*)", "write_file(`+w+`/)"], "deny": ["rm", "mcp(*)"]}}`)
	if b, _ := os.ReadFile(settings + ".agy-sdlc.bak"); string(b) != original {
		t.Errorf("the file as it was = %s", b)
	}
	// Run again, it adds nothing.
	if said, err := addAgyRules(settings, []string{"write_file(" + w + "/)"}); err != nil || !strings.Contains(said, "every rule") {
		t.Errorf("again = %q, %v", said, err)
	}
	// Through a link, the link stays.
	link := filepath.Join(dir, "link.json")
	if err := os.Symlink(settings, link); err != nil {
		t.Fatal(err)
	}
	if _, err := addAgyRules(link, []string{"command(regex:^npm test$)"}); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf("the link was replaced: %v, %v", fi, err)
	}
	if b, _ := os.ReadFile(settings); !strings.Contains(string(b), "npm test") {
		t.Errorf("the linked file wasn't changed:\n%s", b)
	}
}

func TestNotifyOnTheCLISaysWhenItIsOff(t *testing.T) {
	e, _ := setupEnv(t, "")
	if err := os.WriteFile(e.orchPath, []byte(`{"notify": false}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, err := notifyCmd(cliFlags(e)); code != 1 || err == nil || !strings.Contains(err.Error(), "off") {
		t.Errorf("notify, off = %d, %v", code, err)
	}
	if code, err := notifyCmd(append([]string{"extra"}, cliFlags(e)...)); code != 1 || err == nil {
		t.Errorf("notify extra = %d, %v", code, err)
	}
}

func TestThePagesEditorKeepsCredentialsOutOfConfigs(t *testing.T) {
	e, s := setupEnv(t, "")
	b, _ := os.ReadFile(e.orchPath)
	withToken := strings.Replace(string(b), `"base_branch"`, `"env": {"NPM_TOKEN": "`+fakeToken+`"}, "base_branch"`, 1)
	// None goes in through the editor.
	if _, err := s.SaveFile("orchestrator", "", withToken); err == nil || strings.Contains(err.Error(), fakeToken) || !strings.Contains(err.Error(), "GitHub token") {
		t.Errorf("a credential saved = %v", err)
	}
	unchanged(t, e.orchPath, b, "a credential saved")
	// What the page edits is what edit does.
	if v, err := s.File("orchestrator", ""); err != nil || v.Path != e.orchPath || !strings.Contains(v.Content, `"demo"`) || v.Title != "The orchestrator config" {
		t.Errorf("the orchestrator config = %+v, %v", v, err)
	}
	if _, err := s.File("files", ""); err == nil {
		t.Error("a kind there isn't was opened")
	}
	if _, err := s.SaveFile("orchestrator", "", `{"every": "1s"}`); err == nil {
		t.Error("an edit serve wouldn't take was saved")
	}
	if said, err := s.AccountEdit(context.Background(), page.AccountForm{ID: "jkjamies-app", AuthMode: "app", ClientID: "Iv1.test", Owner: "jkjamies", CommitAuthor: "bot", MaxRounds: "13"}); err != nil || !strings.Contains(said, "Saved") {
		t.Errorf("the account edit form = %q, %v", said, err)
	}
	if _, err := s.AccountEdit(context.Background(), page.AccountForm{ID: "jkjamies-app", ClientID: "Iv1.test", Owner: "jkjamies", CommitAuthor: "bot"}); err == nil || !strings.Contains(err.Error(), "auth mode") {
		t.Errorf("an unknown auth mode = %v; want a refusal", err)
	}
	if st := s.State(); len(st.Accounts) != 1 || st.Accounts[0].MaxRounds != "13" {
		t.Errorf("State().Accounts = %+v, want MaxRounds=13", st.Accounts)
	}
	if _, err := s.AccountEdit(context.Background(), page.AccountForm{ID: "jkjamies-app", AuthMode: "app", ClientID: "Iv1.test", Owner: "jkjamies", CommitAuthor: "bot", MaxRounds: "99"}); err == nil {
		t.Error("AccountEdit(MaxRounds=99) succeeded")
	}
	if _, err := s.AccountEdit(context.Background(), page.AccountForm{ID: "jkjamies-app", AuthMode: "app", ClientID: "Iv1.test", Owner: "jkjamies", CommitAuthor: "bot", MaxRounds: ""}); err != nil {
		t.Errorf("AccountEdit(MaxRounds=empty) = %v", err)
	}
	if st := s.State(); len(st.Accounts) != 1 || st.Accounts[0].MaxRounds != "" {
		t.Errorf("State().Accounts after clear = %+v, want empty per-account override", st.Accounts)
	}
	if said, err := s.Repo(page.RepoForm{Repo: "demo", Base: "main", MaxCheckFixes: "4", MinorThreshold: "3", MaxTokens: "8000000", MaxDuration: "4h", SpendTokens: "80000000", SpendReviews: "70"}); err != nil || !strings.Contains(said, "Saved") {
		t.Fatalf("s.Repo(limits) = %q, %v", said, err)
	}
	st := s.State()
	idx := slices.IndexFunc(st.Repos, func(r page.RepoState) bool { return r.Name == "demo" })
	if idx < 0 || st.Repos[idx].MaxCheckFixes != "4" || st.Repos[idx].MinorThreshold != "3" || st.Repos[idx].SpendReviews != "70" || st.Repos[idx].Limits != "4 check fixes · minor ≥ 3" {
		t.Fatalf("State().Repos[demo] = %+v", st.Repos)
	}
	if _, err := s.Repo(page.RepoForm{Repo: "demo", Base: "main", SpendReviews: "0"}); err == nil {
		t.Error("s.Repo(SpendReviews=0) succeeded")
	}
	if _, err := s.Repo(page.RepoForm{Repo: "demo", Base: "main"}); err != nil {
		t.Fatalf("s.Repo(clear limits) = %v", err)
	}
	st = s.State()
	idx = slices.IndexFunc(st.Repos, func(r page.RepoState) bool { return r.Name == "demo" })
	if idx < 0 || st.Repos[idx].MaxCheckFixes != "" || st.Repos[idx].Limits != "5 check fixes · minor ≥ 3" {
		t.Fatalf("State().Repos[demo] after clear = %+v", st.Repos)
	}
}

func TestTheEditorIsTheOwnersOwn(t *testing.T) {
	for _, c := range []struct {
		visual, editor string
		want           []string
	}{{"", "", []string{"vi"}}, {"", "code --wait", []string{"code", "--wait"}}, {"nano", "code --wait", []string{"nano"}}, {"  ", "", []string{"vi"}}} {
		t.Setenv("VISUAL", c.visual)
		t.Setenv("EDITOR", c.editor)
		if got, err := editorCommand(); err != nil || strings.Join(got, "|") != strings.Join(c.want, "|") {
			t.Errorf("VISUAL %q, EDITOR %q: editorCommand() = %q, %v; want %q", c.visual, c.editor, got, err, c.want)
		}
	}
}

func TestJiraOnAndOffKeepEverySettingAndTheToken(t *testing.T) {
	e, _ := setupEnv(t, "")
	if code, err := jiraCmd(append([]string{"off"}, cliFlags(e)...)); code != 1 || err == nil || !strings.Contains(err.Error(), "jira set") {
		t.Errorf("jira off with no Jira = %d, %v", code, err)
	}
	jira := `"jira": {"base_url": "https://acme.atlassian.net", "email": "me@acme.com", "token_file": "~/t", "projects": ["KW"]}`
	if err := os.WriteFile(e.orchPath, []byte(`{"github": [{"repo": "demo"}], `+jira+`, "every": "5m"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, err := jiraCmd(append([]string{"off"}, cliFlags(e)...)); code != 0 || err != nil {
		t.Fatalf("jira off = %d, %v", code, err)
	}
	c, err := loadConfig(e.orchPath)
	if err != nil || c.Jira == nil || !c.Jira.Off || c.Jira.BaseURL != "https://acme.atlassian.net" || c.Jira.TokenFile != "~/t" || len(c.Jira.Projects) != 1 || c.Every != "5m" || len(c.GitHub) != 1 {
		t.Fatalf("after jira off, the config = %+v, %v", c, err)
	}
	b, _ := os.ReadFile(e.orchPath)
	if strings.Index(string(b), `"github"`) > strings.Index(string(b), `"jira"`) || strings.Index(string(b), `"base_url"`) > strings.Index(string(b), `"off"`) {
		t.Errorf("the config's keys didn't keep their places:\n%s", b)
	}
	if code, err := jiraCmd(append([]string{"on"}, cliFlags(e)...)); code != 0 || err != nil {
		t.Fatalf("jira on = %d, %v", code, err)
	}
	if c, _ := loadConfig(e.orchPath); c.Jira.Off || c.Jira.Email != "me@acme.com" {
		t.Errorf("after jira on, jira = %+v", c.Jira)
	}
	if b, _ := os.ReadFile(e.orchPath); strings.Contains(string(b), `"off"`) {
		t.Errorf("on left an off in the config:\n%s", b)
	}
	if code, err := jiraCmd(append([]string{"off", "extra"}, cliFlags(e)...)); code != 1 || err == nil {
		t.Errorf("jira off extra = %d, %v", code, err)
	}
}
