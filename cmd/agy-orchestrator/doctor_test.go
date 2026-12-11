package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/doctor"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/launchd"
	"github.com/jkjamies/agy-sdlc/internal/platform/app"
	"github.com/jkjamies/agy-sdlc/internal/platform/githubauth"
)

func TestInitMakesTheFoldersAndFirstConfigsAndKeepsWhatIsThere(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if code, err := initCmd(nil); code != 1 || err == nil || !strings.Contains(err.Error(), "--client-id") {
		t.Fatalf("initCmd() = %d, %v; with no App config it needs the App's client ID and the owner", code, err)
	}
	root := filepath.Join(home, ".agy-sdlc")
	for _, bad := range [][]string{
		{"--client-id", "Iv23liTEST", "--owner", "not a login"},
		{"--client-id", "Iv23liTEST", "--owner", "@jkjamies"},
		{"--client-id", "Iv23 li", "--owner", "jkjamies"},
		{"--client-id", "Iv23liTEST", "--owner", "jkjamies", "--repo", "kodalitywasm"},
		{"--client-id", "Iv23liTEST", "--owner", "jkjamies", "-repo=kodalitywasm"},
	} {
		if code, err := initCmd(bad); code != 1 || err == nil {
			t.Errorf("initCmd(%q) = %d, %v; want a refusal", bad, code, err)
		}
	}
	// A name isn't a login, and the refusal says what is.
	if _, err := initCmd([]string{"--client-id", "Iv23liTEST", "--owner", "Mona Lisa"}); err == nil || !strings.Contains(err.Error(), "the username your GitHub profile shows") {
		t.Errorf("initCmd() with a name for --owner = %v; want it to say what a login is", err)
	}
	// Each refusal came before anything was written, folders too.
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatalf("a refused init left %s: %v", root, err)
	}
	// --repo is gone, and its refusal says what does its work now.
	if _, err := initCmd([]string{"--repo", "kodalitywasm"}); err == nil || !strings.Contains(err.Error(), "agy-orchestrator repo issues NAME on") {
		t.Errorf("initCmd(--repo) = %v; want it to name repo issues", err)
	}
	if code, err := initCmd([]string{"--client-id", "Iv23liTEST", "--owner", "jkjamies_acme"}); code != 0 || err != nil {
		t.Fatalf("initCmd() = %d, %v", code, err)
	}
	for _, dir := range []string{root, filepath.Join(root, "accounts"), filepath.Join(root, "secrets"), filepath.Join(root, "orchestrator"), filepath.Join(root, "state"), filepath.Join(root, "queue"), filepath.Join(root, "work")} {
		if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0o700 {
			t.Errorf("%s: %v, %v; want a private folder", dir, info, err)
		}
	}
	var defs struct {
		ReviewBots []string `json:"review_bots"`
	}
	b, err := os.ReadFile(filepath.Join(root, "github-app.json"))
	if err != nil || json.Unmarshal(b, &defs) != nil || len(defs.ReviewBots) != 1 {
		t.Fatalf("GitHub defaults = %s, %v", b, err)
	}
	var ac struct {
		ID       string `json:"id"`
		ClientID string `json:"client_id"`
		Owner    string `json:"owner"`
	}
	acctFile := filepath.Join(root, "accounts", "jkjamies-acme-app.json")
	ab, err := os.ReadFile(acctFile)
	if err != nil || json.Unmarshal(ab, &ac) != nil || ac.ID != "jkjamies-acme-app" || ac.ClientID != "Iv23liTEST" || ac.Owner != "jkjamies_acme" {
		t.Fatalf("Account config = %s, %v", ab, err)
	}
	// The orchestrator config is there from the start, with no ticket
	// sources, so serve and its page can run.
	if c, err := loadConfig(filepath.Join(root, "orchestrator.json")); err != nil || len(c.GitHub) != 0 || c.Jira != nil {
		t.Fatalf("orchestrator config = %+v, %v", c, err)
	}
	for _, f := range []string{"github-app.json", "accounts/jkjamies-acme-app.json", "orchestrator.json"} {
		if info, err := os.Stat(filepath.Join(root, f)); err != nil || info.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v, %v; want it readable by its owner alone", f, info, err)
		}
	}
	// Again, with other answers: what is there stays.
	if code, err := initCmd([]string{"--client-id", "Iv23liOTHER", "--owner", "someone"}); code != 0 || err != nil {
		t.Fatalf("initCmd() again = %d, %v", code, err)
	}
	if again, _ := os.ReadFile(filepath.Join(root, "github-app.json")); !bytes.Equal(again, b) {
		t.Fatalf("GitHub defaults = %s; init must keep the one there", again)
	}
	if again, _ := os.ReadFile(acctFile); !bytes.Equal(again, ab) {
		t.Fatalf("Account config = %s; init must keep the one there", again)
	}
}

func TestInitRefusesAWorkRootFromWhichAgyReachesWhatTheOrchestratorTrusts(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	root := filepath.Join(home, ".agy-sdlc")
	base := []string{"--client-id", "Iv23liTEST", "--owner", "jkjamies"}
	for _, work := range []string{root, home, "/", filepath.Join(root, "orchestrator", "work"), filepath.Join(root, "queue", "w"),
		filepath.Join(home, ".gemini"), filepath.Join(root, "secrets")} {
		if code, err := initCmd(append(base, "--work", work)); code != 1 || err == nil {
			t.Errorf("init --work %s = %d, %v; want a refusal", work, code, err)
		}
		if _, err := os.Stat(root); !os.IsNotExist(err) {
			t.Fatalf("init --work %s made %s before it refused: %v", work, root, err)
		}
	}
	// A link is judged by where it leads, as serve judges the work root.
	if err := os.MkdirAll(filepath.Join(root, "orchestrator"), 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(home, "work-link")
	if err := os.Symlink(filepath.Join(root, "orchestrator"), link); err != nil {
		t.Fatal(err)
	}
	if code, err := initCmd(append(base, "--work", link)); code != 1 || err == nil || !strings.Contains(err.Error(), "--state") {
		t.Errorf("init --work, a link to the state = %d, %v; want a refusal", code, err)
	}
	// A work root of its own passes, and its rule names it in full, links
	// resolved, as serve has it.
	t.Chdir(home)
	if code, err := initCmd(append(base, "--work", "agy-work")); code != 0 || err != nil {
		t.Fatalf("init --work agy-work = %d, %v", code, err)
	}
	_, e := newFlags("init")
	realHome, err := filepath.EvalSymlinks(home)
	if err != nil {
		t.Fatal(err)
	}
	w, err := resolved("agy-work")
	if err != nil || w != filepath.Join(realHome, "agy-work") {
		t.Fatalf("resolved(agy-work) = %s, %v", w, err)
	}
	if rules, _ := agyRules(e, w); rules[0] != "write_file("+filepath.Join(realHome, "agy-work")+"/)" {
		t.Fatalf("rules = %q", rules)
	}
}

func TestInitMakesTheFoldersPrivateOrRefusesThem(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	root := filepath.Join(home, ".agy-sdlc")
	args := []string{"--client-id", "Iv23liTEST", "--owner", "jkjamies"}
	// A queue that is a link, even to a private folder, is refused before
	// anything is made.
	elsewhere := t.TempDir()
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, filepath.Join(root, "queue")); err != nil {
		t.Fatal(err)
	}
	if code, err := initCmd(args); code != 1 || err == nil || !strings.Contains(err.Error(), "link") {
		t.Fatalf("initCmd() with a linked queue = %d, %v", code, err)
	}
	if _, err := os.Stat(filepath.Join(root, "orchestrator")); !os.IsNotExist(err) {
		t.Fatalf("a refused init made the state folder: %v", err)
	}
	// So is the home folder, which holds more than the framework's.
	if code, err := initCmd(append(args, "--github-login", filepath.Join(home, "login.json"))); code != 1 || err == nil || !strings.Contains(err.Error(), "home folder") {
		t.Fatalf("initCmd() with the login in the home folder = %d, %v", code, err)
	}
	// A folder of this user's that others can reach is made private.
	if err := os.Remove(filepath.Join(root, "queue")); err != nil {
		t.Fatal(err)
	}
	if code, err := initCmd(args); code != 0 || err != nil {
		t.Fatalf("initCmd() = %d, %v", code, err)
	}
	if info, err := os.Stat(root); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("%s = %v, %v; want it made private", root, info, err)
	}
}

func TestInitWritesRulesThatTakeTheChecksLiterally(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if code, err := initCmd([]string{"--client-id", "Iv23liTEST", "--owner", "jkjamies"}); code != 0 || err != nil {
		t.Fatalf("initCmd() = %d, %v", code, err)
	}
	orchPath := filepath.Join(home, ".agy-sdlc", "orchestrator.json")
	orch := `{"github": [{"repo": "demo", "clone_url": "git@github.com:o/demo.git", "base_branch": "main", "checks": [{"name": "t", "command": ["bash", "-c", "npm test || true"], "agent_may_run": true}]}]}`
	if err := os.WriteFile(orchPath, []byte(orch), 0o600); err != nil {
		t.Fatal(err)
	}
	_, e := newFlags("init")
	rules, unread := agyRules(e, "/w")
	if len(rules) != 2 || rules[1] != `command(regex:^bash -c npm test \|\| true$)` || len(unread) != 0 {
		t.Fatalf("rules = %q, unread %q", rules, unread)
	}
	// A repo whose config doesn't load is named, not left out unsaid.
	if err := os.WriteFile(orchPath, []byte(`{"github": [{"repo": "demo"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if rules, unread := agyRules(e, "/w"); len(rules) != 1 || len(unread) != 1 || unread[0] != "demo" {
		t.Fatalf("rules = %q, unread %q", rules, unread)
	}
}

func TestAgyRulesAddsAllowAndMCPDenyWithoutTouchingOtherSettings(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if code, err := initCmd([]string{"--client-id", "Iv23liTEST", "--owner", "jkjamies"}); code != 0 || err != nil {
		t.Fatalf("initCmd() = %d, %v", code, err)
	}
	settingsPath := filepath.Join(home, "settings.json")
	if err := os.WriteFile(settingsPath, []byte(`{"apiKey":"keep-secret","permissions":{"allow":["existing(1)"]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	workDir := filepath.Join(home, ".agy-sdlc", "work")
	realWork, err := resolved(workDir)
	if err != nil {
		t.Fatal(err)
	}
	_, e := newFlags("setup")
	s := &setup{e: e, work: realWork, settings: settingsPath}
	if st := s.State().Agy; !slices.Contains(st.Missing, "deny: "+doctor.MCPDenyRule) {
		t.Fatalf("Agy.Missing before write = %q, want deny: %s", st.Missing, doctor.MCPDenyRule)
	}
	if code, err := agyRulesCmd([]string{"--work", realWork, "--agy-settings", settingsPath}); code != 0 || err != nil {
		t.Fatalf("agyRulesCmd(list) = %d, %v", code, err)
	}
	if code, err := agyRulesCmd([]string{"--write", "--work", realWork, "--agy-settings", settingsPath}); code != 0 || err != nil {
		t.Fatalf("agyRulesCmd(--write) = %d, %v", code, err)
	}
	if st := s.State().Agy; len(st.Missing) != 0 || st.Problem != "" {
		t.Fatalf("Agy after write = %+v, want no missing rules", st)
	}
	res := doctor.AgyPermissions(settingsPath, realWork, filepath.Join(home, ".agy-sdlc"), nil)
	for _, r := range res {
		if r.Status == doctor.Fail {
			t.Fatalf("AgyPermissions failed after write: %+v", res)
		}
	}
	raw, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"keep-secret"`) || !strings.Contains(string(raw), `"mcp(*)"`) {
		t.Fatalf("settings.json = %s", raw)
	}
	said, err := s.AgyRules()
	if err != nil || !strings.Contains(said, "already") {
		t.Fatalf("second AgyRules() = %q, %v", said, err)
	}
}

func TestDoctorSaysWhatIsMissingAndHowToFixIt(t *testing.T) {
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Skip("no git here")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	// Only git on the path: agy and CodeRabbit aren't installed.
	bin := t.TempDir()
	if err := os.Symlink(gitPath, filepath.Join(bin, "git")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	// A repo whose remote is a local repository, so nothing reaches the network.
	src := t.TempDir()
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"-c", "user.name=t", "-c", "user.email=t@e", "commit", "-q", "--allow-empty", "-m", "base"}} {
		cmd := exec.Command(gitPath, args...)
		cmd.Dir, cmd.Env = src, []string{"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "HOME=" + home}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	if code, err := initCmd([]string{"--client-id", "Iv23liTEST", "--owner", "jkjamies"}); code != 0 || err != nil {
		t.Fatalf("initCmd() = %d, %v", code, err)
	}
	orch := `{"github": [{"repo": "demo", "account": "jkjamies-app", "clone_url": "file://` + src + `", "base_branch": "main", "checks": [{"name": "t", "command": ["/bin/true"], "agent_may_run": true}]}]}`
	if err := os.WriteFile(filepath.Join(home, ".agy-sdlc", "orchestrator.json"), []byte(orch), 0o600); err != nil {
		t.Fatal(err)
	}
	_, e := newFlags("doctor")
	results := e.doctor(context.Background(), filepath.Join(home, ".agy-sdlc", "work"), filepath.Join(home, "missing-settings.json"))
	byName := map[string]doctor.Result{}
	for _, r := range results {
		if prev, seen := byName[r.Name]; !seen || prev.Status == doctor.OK {
			byName[r.Name] = r
		}
	}
	for name, want := range map[string]doctor.Status{
		"git": doctor.OK, "agy": doctor.Fail, "coderabbit": doctor.Fail, "GitHub defaults": doctor.OK, "account jkjamies-app": doctor.OK, "GitHub login": doctor.Fail,
		"orchestrator config": doctor.OK, "agy permissions": doctor.Fail, "folder": doctor.OK, "work root": doctor.OK,
		// Reached, but not on GitHub, where its tickets are.
		"repo demo": doctor.Fail,
	} {
		if got := byName[name]; got.Status != want || (want == doctor.Fail && got.Fix == "") {
			t.Errorf("%s = %+v; want %s, and a fix for a fail", name, got, want)
		}
	}
	reached := slices.ContainsFunc(results, func(r doctor.Result) bool {
		return r.Name == "repo demo" && r.Status == doctor.OK && strings.HasSuffix(r.Detail, "has main")
	})
	if !reached {
		t.Errorf("results = %+v; want repo demo reached", results)
	}
	if !doctor.Failed(results) {
		t.Fatal("Failed() = false with agy missing")
	}
	var out bytes.Buffer
	report(&out, results)
	if !strings.Contains(out.String(), "fail  agy") || !strings.Contains(out.String(), "      fix: agy-orchestrator login") {
		t.Fatalf("report:\n%s", out.String())
	}
}

func TestDoctorFailsAWorkRootServeWouldRefuseAndStillReadsAgysSettings(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	_, e := newFlags("doctor")
	root := filepath.Join(home, ".agy-sdlc")
	settings := filepath.Join(home, "settings.json")
	// No orchestrator config, and a rule that lets agy run anything.
	body := `{"permissions":{"allow":["write_file(` + root + `/)","command(regex:.*)"]}}`
	if err := os.WriteFile(settings, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	results := e.doctor(t.Context(), root, settings)
	// The work root is named resolved, as it was compared: on a Mac the
	// temporary folder is under /var, a link to /private/var.
	realHome, err := filepath.EvalSymlinks(home)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []struct{ name, says string }{{"work root", "--work " + filepath.Join(realHome, ".agy-sdlc")}, {"orchestrator config", ""}, {"agy permissions", "more than the checks"}} {
		failed := slices.ContainsFunc(results, func(r doctor.Result) bool {
			return r.Name == want.name && r.Status == doctor.Fail && strings.Contains(r.Detail, want.says)
		})
		if !failed {
			t.Errorf("results = %+v; want %s to fail, saying %q", results, want.name, want.says)
		}
	}
}

func TestDoctorTakesTheLoginAsGitHubTakesIt(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	who := "jkjamies"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reply := func(v any) { json.NewEncoder(w).Encode(v) }
		switch r.URL.Path {
		case "/login/oauth/access_token":
			reply(map[string]any{"access_token": "ghu_new", "expires_in": 28800, "refresh_token": "ghr_new", "refresh_token_expires_in": 15897600})
		case "/user":
			reply(map[string]any{"login": who, "id": 1})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	appPath := filepath.Join(dir, "github-app.json")
	writeTestAccount(t, appPath, "jkjamies-app", map[string]any{"client_id": "Iv23liTest", "owner": "jkjamies", "web": srv.URL, "api": srv.URL})
	// Due: the token has expired, and the login ends in three days.
	store := githubauth.Store{Path: filepath.Join(dir, "secrets", "github-user-jkjamies-app.json")}
	old := githubauth.Tokens{Login: "jkjamies", Access: "ghu_old", AccessExpires: time.Now().Add(-time.Hour), Refresh: "ghr_old", RefreshExpires: time.Now().Add(72 * time.Hour)}
	if err := store.Save(old); err != nil {
		t.Fatal(err)
	}
	_, e := newFlags("doctor")
	e.appPath, e.loginPath = appPath, store.Path
	ac := soleAccount(t, e)
	// Asking GitHub renewed it, for six months more.
	if r := e.loginCheck(t.Context(), ac, 1); r.Status != doctor.OK || r.Detail != "jkjamies, taken by GitHub" {
		t.Fatalf("loginCheck() = %+v; want the renewed login, not the one it replaced", r)
	}
	pat := githubauth.Tokens{Login: "jkjamies", Access: "github_" + "pat_11AAAAAAA0aaaaaaaaaaaaaaaa"}
	if err := store.Save(pat); err != nil {
		t.Fatal(err)
	}
	if r := e.loginCheck(t.Context(), ac, 1); r.Status != doctor.Fail || !strings.Contains(r.Detail, "app mode refuses") || !strings.Contains(r.Fix, "--mode token") {
		t.Fatalf("loginCheck() of a personal access token in app mode = %+v", r)
	}
	if err := store.Save(old); err != nil {
		t.Fatal(err)
	}
	who = "someone"
	if r := e.loginCheck(t.Context(), ac, 1); r.Status != doctor.Fail || !strings.Contains(r.Detail, "someone") || r.Fix == "" {
		t.Fatalf("loginCheck() of a login GitHub takes as someone else's = %+v", r)
	}
}

func TestDoctorSaysWhereTheAppCantReadChecks(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	var installs []any
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/user/installations" || r.Header.Get("Authorization") != "Bearer ghu_now" {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(status)
		json.NewEncoder(w).Encode(map[string]any{"installations": installs})
	}))
	t.Cleanup(srv.Close)
	store := githubauth.Store{Path: filepath.Join(t.TempDir(), "github-user.json")}
	if err := store.Save(githubauth.Tokens{Login: "jkjamies", Access: "ghu_now", AccessExpires: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	_, e := newFlags("doctor")
	ac := app.Config{AccountID: "jkjamies-app", ClientID: "Iv23liTest", Owner: "jkjamies", Login: store.Path, API: srv.URL, Web: srv.URL}
	installation := func(account string, perms map[string]any) map[string]any {
		return map[string]any{"account": map[string]any{"login": account}, "permissions": perms}
	}
	installs = []any{
		installation("jkjamies", map[string]any{"actions": "read", "checks": "read", "statuses": "read", "contents": "write"}),
		// An installation made before the App asked for them.
		installation("acme", map[string]any{"contents": "write", "statuses": "read"}),
	}
	if r := e.permissionsCheck(t.Context(), ac, 1); r.Status != doctor.Warn || !strings.Contains(r.Detail, "on acme,") || strings.Contains(r.Detail, "jkjamies") || r.Fix == "" {
		t.Fatalf("permissionsCheck() = %+v", r)
	}
	// Checks and statuses present, but Actions missing warns specifically about job logs.
	installs = []any{
		installation("jkjamies", map[string]any{"actions": "read", "checks": "read", "statuses": "read", "contents": "write"}),
		installation("beta", map[string]any{"checks": "read", "statuses": "read", "contents": "write"}),
	}
	if r := e.permissionsCheck(t.Context(), ac, 1); r.Status != doctor.Warn || !strings.Contains(r.Detail, "Actions job logs on beta") || strings.Contains(r.Detail, "jkjamies") || !strings.Contains(r.Fix, "Actions to Read-only") {
		t.Fatalf("permissionsCheck(missing actions) = %+v", r)
	}
	installs = installs[:1]
	if r := e.permissionsCheck(t.Context(), ac, 1); r.Status != doctor.OK || r.Detail != "actions, checks and commit statuses readable on its installation" {
		t.Fatalf("permissionsCheck() = %+v", r)
	}
	installs = nil
	if r := e.permissionsCheck(t.Context(), ac, 1); r.Status != doctor.Warn || r.Fix == "" {
		t.Fatalf("permissionsCheck() with no installation = %+v", r)
	}
	status = http.StatusBadGateway
	if r := e.permissionsCheck(t.Context(), ac, 1); r.Status != doctor.Warn || !strings.Contains(r.Detail, "can't be read") {
		t.Fatalf("permissionsCheck() with GitHub failing = %+v", r)
	}
	// In token mode, permissionsCheck warns that permissions are not checked,
	// and loginCheck refuses a login that is not a fine-grained PAT.
	tokCfg := app.Config{AccountID: "jkjamies-token", AuthMode: app.AuthToken, Owner: "jkjamies", Login: store.Path, API: srv.URL, Web: srv.URL}
	if r := e.permissionsCheck(t.Context(), tokCfg, 1); r.Status != doctor.Warn || !strings.Contains(r.Detail, "not checked") || !strings.Contains(r.Detail, "Check Runs") || !strings.Contains(r.Fix, "Commit statuses read-only") || strings.Contains(r.Fix, "Checks and Commit statuses") {
		t.Fatalf("permissionsCheck(token) = %+v; want warn noting unread Check Runs and Commit statuses fix", r)
	}
	e.appPath, e.loginPath = filepath.Join(t.TempDir(), "github-app.json"), store.Path
	if r := e.loginCheck(t.Context(), tokCfg, 1); r.Status != doctor.Fail || !strings.Contains(r.Detail, "github_pat_") {
		t.Fatalf("loginCheck(token) with ghu_ token = %+v; want fail requiring github_pat_", r)
	}
}

func TestVersionSaysWhichBuild(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	saved := os.Stdout
	os.Stdout = w
	code, verr := versionCmd(nil)
	os.Stdout = saved
	w.Close()
	var out bytes.Buffer
	out.ReadFrom(r)
	if code != 0 || verr != nil || !strings.HasPrefix(out.String(), "agy-orchestrator dev") {
		t.Fatalf("versionCmd() = %d, %v, printing %q", code, verr, out.String())
	}
	if code, err := versionCmd([]string{"extra"}); code != 1 || err == nil {
		t.Fatalf("versionCmd(extra) = %d, %v", code, err)
	}
}

func TestDoctorSaysWhichBinaryTheBackgroundJobRuns(t *testing.T) {
	home := t.TempDir()
	me := filepath.Join(home, "installed", "agy-orchestrator")
	other := filepath.Join(home, "checkout", "bin", "agy-orchestrator")
	for _, p := range []string{me, other} {
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// The paths as start records them, links resolved.
	me, _ = filepath.EvalSymlinks(me)
	other, _ = filepath.EvalSymlinks(other)
	install := func(prog string) {
		t.Helper()
		plist, err := launchd.Job{Label: jobLabel, Program: []string{prog, "serve"}, Dir: home, Log: filepath.Join(home, "orchestrator.log")}.Plist()
		if err != nil {
			t.Fatal(err)
		}
		path := launchd.Path(home, jobLabel)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, plist, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if r := jobCheck(home, me); r.Status != doctor.OK || !strings.Contains(r.Detail, "none installed") {
		t.Errorf("with no job, jobCheck() = %+v", r)
	}
	install(me)
	if r := jobCheck(home, me); r.Status != doctor.OK || r.Detail != "runs this binary" {
		t.Errorf("with the job running this binary, jobCheck() = %+v", r)
	}
	// A job a checkout's build installed, before this one was installed.
	install(other)
	if r := jobCheck(home, me); r.Status != doctor.Warn || !strings.Contains(r.Detail, other) || !strings.Contains(r.Fix, "agy-orchestrator start") {
		t.Errorf("with the job running another binary, jobCheck() = %+v", r)
	}
	// And once that build is deleted, it fails at every login.
	if err := os.Remove(other); err != nil {
		t.Fatal(err)
	}
	if r := jobCheck(home, me); r.Status != doctor.Fail || !strings.Contains(r.Detail, "is gone") {
		t.Errorf("with the job's binary gone, jobCheck() = %+v", r)
	}
}

func TestDoctorChecksCodeRabbitWhereARepoUsesIt(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	_, e := newFlags("doctor")
	e.orchPath = filepath.Join(t.TempDir(), "orchestrator.json")
	var repos []map[string]any
	repo := func(name string, off bool) {
		t.Helper()
		cfg := map[string]any{
			"repo":        name,
			"clone_url":   "git@github.com:jkjamies/" + name + ".git",
			"base_branch": "main",
			"checks":      []map[string]any{{"name": "t", "command": []string{"/bin/true"}}},
		}
		if off {
			cfg["coderabbit_off"] = true
		}
		repos = append(repos, cfg)
		b, _ := json.Marshal(map[string]any{"github": repos})
		if err := os.WriteFile(e.orchPath, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	// With the review off for every repo, the CLI isn't needed.
	repo("quiet", true)
	if r := e.codeRabbitChecks(t.Context()); len(r) != 1 || r[0].Status != doctor.OK || !strings.Contains(r[0].Detail, "off for every repo") {
		t.Fatalf("every repo off: %+v", r)
	}
	// With it on for one, the CLI must be there.
	repo("reviewed", false)
	if r := e.codeRabbitChecks(t.Context()); len(r) != 1 || r[0].Name != "coderabbit" || r[0].Status != doctor.Fail || r[0].Fix == "" {
		t.Fatalf("one repo on, no CLI: %+v", r)
	}
	// And signed in: the status's own field says so.
	cli := func(status string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(bin, "coderabbit"), []byte("#!/bin/sh\necho '"+status+"'\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	cli(`{"authenticated":false}`)
	if r := e.codeRabbitChecks(t.Context()); len(r) != 2 || r[0].Status != doctor.OK || r[1].Name != "coderabbit sign-in" || r[1].Status != doctor.Fail || r[1].Fix != "coderabbit auth login" {
		t.Fatalf("signed out: %+v", r)
	}
	cli(`{"authenticated":true,"user":{"email":"someone@example.com"}}`)
	r := e.codeRabbitChecks(t.Context())
	if len(r) != 2 || r[1].Status != doctor.OK || strings.Contains(r[1].Detail, "someone@example.com") {
		t.Fatalf("signed in: %+v; it says so, and nothing of the account", r)
	}
	// A config that can't be read may have the review on, so it counts as on.
	if err := os.WriteFile(e.orchPath, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := e.codeRabbitChecks(t.Context()); len(r) != 2 {
		t.Fatalf("an unreadable config: %+v; want the CLI checked", r)
	}
}
