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

	"github.com/jkjamies/agy-sdlc/internal/app"
	"github.com/jkjamies/agy-sdlc/internal/doctor"
	"github.com/jkjamies/agy-sdlc/internal/githubauth"
	"github.com/jkjamies/agy-sdlc/internal/launchd"
)

func TestInitMakesTheFoldersAndFirstConfigsAndKeepsWhatIsThere(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	base := []string{"--config", "../../config/repos"}
	if code, err := initCmd(base); code != 1 || err == nil || !strings.Contains(err.Error(), "--client-id") {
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
		if code, err := initCmd(append(base, bad...)); code != 1 || err == nil {
			t.Errorf("initCmd(%q) = %d, %v; want a refusal", bad, code, err)
		}
	}
	// A name isn't a login, and the refusal says what is.
	if _, err := initCmd(append(base, "--client-id", "Iv23liTEST", "--owner", "Mona Lisa")); err == nil || !strings.Contains(err.Error(), "the username your GitHub profile shows") {
		t.Errorf("initCmd() with a name for --owner = %v; want it to say what a login is", err)
	}
	// Each refusal came before anything was written, folders too.
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatalf("a refused init left %s: %v", root, err)
	}
	// --repo is gone, and its refusal says what does its work now.
	if _, err := initCmd(append(base, "--repo", "kodalitywasm")); err == nil || !strings.Contains(err.Error(), "agy-orchestrator repo add OWNER/REPO") {
		t.Errorf("initCmd(--repo) = %v; want it to name repo add", err)
	}
	if code, err := initCmd(append(base, "--client-id", "Iv23liTEST", "--owner", "jkjamies_acme")); code != 0 || err != nil {
		t.Fatalf("initCmd() = %d, %v", code, err)
	}
	for _, dir := range []string{root, filepath.Join(root, "secrets"), filepath.Join(root, "orchestrator"), filepath.Join(root, "state"), filepath.Join(root, "queue"), filepath.Join(root, "work")} {
		if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0o700 {
			t.Errorf("%s: %v, %v; want a private folder", dir, info, err)
		}
	}
	var ac struct {
		ClientID   string   `json:"client_id"`
		Owner      string   `json:"owner"`
		ReviewBots []string `json:"review_bots"`
	}
	b, err := os.ReadFile(filepath.Join(root, "github-app.json"))
	if err != nil || json.Unmarshal(b, &ac) != nil || ac.ClientID != "Iv23liTEST" || ac.Owner != "jkjamies_acme" || len(ac.ReviewBots) != 1 {
		t.Fatalf("App config = %s, %v", b, err)
	}
	// The orchestrator config is there from the start, with no ticket
	// sources, so serve and its page can run; repo issues adds one.
	if c, err := loadConfig(filepath.Join(root, "orchestrator.json")); err != nil || len(c.GitHub) != 0 || c.Jira != nil {
		t.Fatalf("orchestrator config = %+v, %v", c, err)
	}
	if code, err := repoCmd(append([]string{"issues", "kodalitywasm", "on"}, base...)); code != 0 || err != nil {
		t.Fatalf("repo issues kodalitywasm on = %d, %v", code, err)
	}
	if c, err := loadConfig(filepath.Join(root, "orchestrator.json")); err != nil || len(c.GitHub) != 1 || c.GitHub[0].Repo != "kodalitywasm" {
		t.Fatalf("orchestrator config = %+v, %v", c, err)
	}
	for _, f := range []string{"github-app.json", "orchestrator.json"} {
		if info, err := os.Stat(filepath.Join(root, f)); err != nil || info.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v, %v; want it readable by its owner alone", f, info, err)
		}
	}
	// Again, with other answers: what is there stays.
	if code, err := initCmd(append(base, "--client-id", "Iv23liOTHER", "--owner", "someone")); code != 0 || err != nil {
		t.Fatalf("initCmd() again = %d, %v", code, err)
	}
	if again, _ := os.ReadFile(filepath.Join(root, "github-app.json")); !bytes.Equal(again, b) {
		t.Fatalf("App config = %s; init must keep the one there", again)
	}
}

func TestInitRefusesAWorkRootFromWhichAgyReachesWhatTheOrchestratorTrusts(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	root := filepath.Join(home, ".agy-sdlc")
	base := []string{"--config", "../../config/repos", "--client-id", "Iv23liTEST", "--owner", "jkjamies"}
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
	e.configDir = "../../config/repos"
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
	args := []string{"--config", "../../config/repos", "--client-id", "Iv23liTEST", "--owner", "jkjamies"}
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
	configs := t.TempDir()
	repo, _ := json.Marshal(map[string]any{"name": "demo", "clone_url": "git@github.com:o/demo.git", "base_branch": "main",
		"checks":              []map[string]any{{"name": "t", "command": []string{"bash", "-c", "npm test || true"}, "agent_may_run": true}},
		"blocking_severities": []string{"critical"}})
	if err := os.WriteFile(filepath.Join(configs, "demo.json"), repo, 0o600); err != nil {
		t.Fatal(err)
	}
	if code, err := initCmd([]string{"--config", configs, "--client-id", "Iv23liTEST", "--owner", "jkjamies"}); code != 0 || err != nil {
		t.Fatalf("initCmd() = %d, %v", code, err)
	}
	if code, err := repoCmd([]string{"issues", "demo", "on", "--config", configs}); code != 0 || err != nil {
		t.Fatalf("repo issues demo on = %d, %v", code, err)
	}
	_, e := newFlags("init")
	e.configDir = configs
	rules, unread := agyRules(e, "/w")
	if len(rules) != 2 || rules[1] != `command(regex:^bash -c npm test \|\| true$)` || len(unread) != 0 {
		t.Fatalf("rules = %q, unread %q", rules, unread)
	}
	// A repo whose config doesn't load is named, not left out unsaid.
	if err := os.WriteFile(filepath.Join(configs, "demo.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if rules, unread := agyRules(e, "/w"); len(rules) != 1 || len(unread) != 1 || unread[0] != "demo" {
		t.Fatalf("rules = %q, unread %q", rules, unread)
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
	configs := t.TempDir()
	repo, _ := json.Marshal(map[string]any{"name": "demo", "clone_url": "file://" + src, "base_branch": "main",
		"checks": []map[string]any{{"name": "t", "command": []string{"/bin/true"}, "agent_may_run": true}}, "blocking_severities": []string{"critical"}})
	if err := os.WriteFile(filepath.Join(configs, "demo.json"), repo, 0o600); err != nil {
		t.Fatal(err)
	}
	if code, err := initCmd([]string{"--config", configs, "--client-id", "Iv23liTEST", "--owner", "jkjamies"}); code != 0 || err != nil {
		t.Fatalf("initCmd() = %d, %v", code, err)
	}
	// Named by hand: repo issues takes a repository on GitHub alone.
	if err := os.WriteFile(filepath.Join(home, ".agy-sdlc", "orchestrator.json"), []byte(`{"github": [{"repo": "demo"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_, e := newFlags("doctor")
	e.configDir = configs
	results := e.doctor(context.Background(), filepath.Join(home, ".agy-sdlc", "work"), filepath.Join(home, "missing-settings.json"))
	byName := map[string]doctor.Result{}
	for _, r := range results {
		if prev, seen := byName[r.Name]; !seen || prev.Status == doctor.OK {
			byName[r.Name] = r
		}
	}
	for name, want := range map[string]doctor.Status{
		"git": doctor.OK, "agy": doctor.Fail, "coderabbit": doctor.Fail, "App config": doctor.OK, "GitHub login": doctor.Fail,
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

func TestInitRefusesAWorkRootInsideTheRepoConfigs(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	configs := filepath.Join(home, "configs")
	if err := os.MkdirAll(configs, 0o700); err != nil {
		t.Fatal(err)
	}
	shipped, err := os.ReadFile("../../config/repos/kodalitywasm.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configs, "kodalitywasm.json"), shipped, 0o600); err != nil {
		t.Fatal(err)
	}
	// agy could write beside the configs the orchestrator and the worker
	// trust.
	work := filepath.Join(configs, "work")
	code, err := initCmd([]string{"--config", configs, "--client-id", "Iv23liTEST", "--owner", "jkjamies", "--work", work})
	if code != 1 || err == nil || !strings.Contains(err.Error(), "--config") {
		t.Fatalf("init --work inside --config = %d, %v; want a refusal", code, err)
	}
	if _, err := os.Stat(work); !os.IsNotExist(err) {
		t.Fatalf("init made %s before it refused: %v", work, err)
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
	b, _ := json.Marshal(map[string]any{"client_id": "Iv23liTest", "owner": "jkjamies", "web": srv.URL, "api": srv.URL})
	if err := os.WriteFile(appPath, b, 0o600); err != nil {
		t.Fatal(err)
	}
	// Due: the token has expired, and the login ends in three days.
	store := githubauth.Store{Path: filepath.Join(dir, "secrets", "github-user.json")}
	old := githubauth.Tokens{Login: "jkjamies", Access: "ghu_old", AccessExpires: time.Now().Add(-time.Hour), Refresh: "ghr_old", RefreshExpires: time.Now().Add(72 * time.Hour)}
	if err := store.Save(old); err != nil {
		t.Fatal(err)
	}
	_, e := newFlags("doctor")
	e.appPath, e.loginPath = appPath, store.Path
	ac, err := app.Load(appPath)
	if err != nil {
		t.Fatal(err)
	}
	// Asking GitHub renewed it, for six months more.
	if r := e.loginCheck(t.Context(), ac); r.Status != doctor.OK || r.Detail != "jkjamies, taken by GitHub" {
		t.Fatalf("loginCheck() = %+v; want the renewed login, not the one it replaced", r)
	}
	who = "someone"
	if r := e.loginCheck(t.Context(), ac); r.Status != doctor.Fail || !strings.Contains(r.Detail, "someone") || r.Fix == "" {
		t.Fatalf("loginCheck() of a login GitHub takes as someone else's = %+v", r)
	}
}

func TestDoctorSaysWhereTheAppCantReadChecks(t *testing.T) {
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
	ac := app.Config{ClientID: "Iv23liTest", Owner: "jkjamies", Login: store.Path, API: srv.URL, Web: srv.URL}
	installation := func(account string, perms map[string]any) map[string]any {
		return map[string]any{"account": map[string]any{"login": account}, "permissions": perms}
	}
	installs = []any{
		installation("jkjamies", map[string]any{"checks": "read", "statuses": "read", "contents": "write"}),
		// An installation made before the App asked for them.
		installation("acme", map[string]any{"contents": "write", "statuses": "read"}),
	}
	if r := e.permissionsCheck(t.Context(), ac); r.Status != doctor.Warn || !strings.Contains(r.Detail, "on acme,") || strings.Contains(r.Detail, "jkjamies") || r.Fix == "" {
		t.Fatalf("permissionsCheck() = %+v", r)
	}
	installs = installs[:1]
	if r := e.permissionsCheck(t.Context(), ac); r.Status != doctor.OK || r.Detail != "checks and commit statuses readable on its installation" {
		t.Fatalf("permissionsCheck() = %+v", r)
	}
	installs = nil
	if r := e.permissionsCheck(t.Context(), ac); r.Status != doctor.Warn || r.Fix == "" {
		t.Fatalf("permissionsCheck() with no installation = %+v", r)
	}
	status = http.StatusBadGateway
	if r := e.permissionsCheck(t.Context(), ac); r.Status != doctor.Warn || !strings.Contains(r.Detail, "can't be read") {
		t.Fatalf("permissionsCheck() with GitHub failing = %+v", r)
	}
}

func TestInitMakesTheRepoConfigsFolderWhereItIsMissing(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	repos := filepath.Join(home, ".agy-sdlc", "repos")
	if code, err := initCmd([]string{"--client-id", "Iv23liTEST", "--owner", "jkjamies"}); code != 0 || err != nil {
		t.Fatalf("initCmd() = %d, %v", code, err)
	}
	info, err := os.Stat(repos)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
		t.Fatalf("the repo configs folder = %v, %v; want it made, mode 700", info, err)
	}
	// One already there, such as a checkout's, is left as it is.
	mine := filepath.Join(home, "mine")
	if err := os.MkdirAll(mine, 0o755); err != nil {
		t.Fatal(err)
	}
	if code, err := initCmd([]string{"--config", mine}); code != 0 || err != nil {
		t.Fatalf("initCmd(--config mine) = %d, %v", code, err)
	}
	if info, _ := os.Stat(mine); info.Mode().Perm() != 0o755 {
		t.Fatalf("an existing configs folder became %v", info.Mode().Perm())
	}
}

func TestDoctorSaysWhereTheRepoConfigsAre(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	_, e := newFlags("doctor")
	if want := filepath.Join(home, ".agy-sdlc", "repos"); e.configDir != want {
		t.Fatalf("--config defaults to %s, want %s", e.configDir, want)
	}
	r := e.configsCheck()
	if r.Status != doctor.Fail || !strings.Contains(r.Detail, "doesn't exist") || !strings.Contains(r.Fix, "agy-orchestrator init makes it") {
		t.Fatalf("configsCheck() with no folder = %+v", r)
	}
	e.configDir = "../../config/repos"
	if r := e.configsCheck(); r.Status != doctor.OK || !strings.HasSuffix(r.Detail, ": 1") {
		t.Fatalf("configsCheck() of this repository's examples = %+v", r)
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
	_, e := newFlags("doctor")
	e.configDir = t.TempDir()
	repo := func(name string, off bool) {
		t.Helper()
		cfg := map[string]any{"name": name, "clone_url": "git@github.com:jkjamies/" + name + ".git", "base_branch": "main",
			"checks": []map[string]any{{"name": "t", "command": []string{"/bin/true"}}}, "blocking_severities": []string{"critical"}}
		if off {
			cfg["coderabbit_off"] = true
		}
		b, _ := json.Marshal(cfg)
		if err := os.WriteFile(filepath.Join(e.configDir, name+".json"), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	// With the review off for every repo, the CLI isn't needed.
	repo("quiet", true)
	if r := e.codeRabbitChecks(t.Context()); len(r) != 1 || r[0].Status != doctor.OK || !strings.Contains(r[0].Detail, "off for every repo config") {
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
	if err := os.WriteFile(filepath.Join(e.configDir, "reviewed.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := e.codeRabbitChecks(t.Context()); len(r) != 2 {
		t.Fatalf("an unreadable config: %+v; want the CLI checked", r)
	}
}
