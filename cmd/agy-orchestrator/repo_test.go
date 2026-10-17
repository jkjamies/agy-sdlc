package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/jkjamies/agy-sdlc/internal/doctor"
	"github.com/jkjamies/agy-sdlc/internal/repoconfig"
)

// fakeRepos is GitHub as repo add asks it: each repository's details, the
// names at its root, and its package.json, for the owner's login alone.
func fakeRepos(t *testing.T, root map[string][]string, packages map[string]string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer ghu_test" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		rest, ok := strings.CutPrefix(r.URL.Path, "/repos/")
		if !ok {
			http.NotFound(w, r)
			return
		}
		parts := strings.SplitN(rest, "/", 3)
		if len(parts) < 2 {
			http.NotFound(w, r)
			return
		}
		full := parts[0] + "/" + parts[1]
		names, known := root[full]
		if !known {
			http.NotFound(w, r)
			return
		}
		switch {
		case len(parts) == 2:
			json.NewEncoder(w).Encode(map[string]any{"full_name": full, "ssh_url": "git@github.com:" + full + ".git", "default_branch": "trunk"})
		case r.URL.Query().Get("ref") != "trunk":
			http.Error(w, "the default branch, please", http.StatusBadRequest)
		case parts[2] == "contents" && names == nil:
			http.Error(w, `{"message": "This repository is empty."}`, http.StatusNotFound)
		case parts[2] == "contents":
			var list []map[string]string
			for _, n := range names {
				list = append(list, map[string]string{"name": n, "type": "file"})
			}
			json.NewEncoder(w).Encode(list)
		case parts[2] == "contents/package.json" && packages[full] != "":
			json.NewEncoder(w).Encode(map[string]string{"encoding": "base64", "content": base64.StdEncoding.EncodeToString([]byte(packages[full]))})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// cliFlags points a command at e's files.
func cliFlags(e *env) []string {
	return []string{"--orchestrator", e.orchPath, "--app", e.appPath, "--config", e.configDir, "--state", e.stateRoot}
}

func TestRepoAddWritesAConfigFromWhatGitHubSays(t *testing.T) {
	srv := fakeRepos(t, map[string][]string{
		"jkjamies/New.Thing": {"package.json", "pnpm-lock.yaml", "AGENTS.md", "src"},
		"jkjamies/Other":     {"go.mod"},
		"org-b/Service":      {"go.mod", "CLAUDE.md"},
		"org-b/Mystery":      {"Makefile"},
		"org-b/Unknown":      {"Makefile"},
		"org-b/Empty":        nil,
	}, map[string]string{
		// A script's name never goes in a command: only the names asked for do.
		"jkjamies/New.Thing": `{"scripts": {"test": "vitest", "lint": "eslint .", "build": "vite build", "dev": "vite", "check; rm -rf ~": "x"}}`,
	})
	e, _ := setupEnv(t, srv.URL)
	saveLogin(t, e, "jkjamies")
	if code, err := repoCmd(append([]string{"add", "jkjamies/New.Thing", "--issues"}, cliFlags(e)...)); code != 0 || err != nil {
		t.Fatalf("repo add = %d, %v", code, err)
	}
	cfg, err := repoconfig.Load(e.configDir, "new-thing")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.CloneURL != "git@github.com:jkjamies/New.Thing.git" || cfg.BaseBranch != "trunk" {
		t.Errorf("where it is = %s at %s", cfg.CloneURL, cfg.BaseBranch)
	}
	if want := []repoconfig.Command{{"pnpm", "install", "--frozen-lockfile"}}; !reflect.DeepEqual(cfg.Setup, want) {
		t.Errorf("setup = %q; want the lockfile's install", cfg.Setup)
	}
	var checks []string
	for _, c := range cfg.Checks {
		checks = append(checks, c.Name+": "+strings.Join(c.Command, " "))
	}
	if want := []string{"lint: pnpm run lint", "test: pnpm run test", "build: pnpm run build"}; !reflect.DeepEqual(checks, want) {
		t.Errorf("checks = %q, want %q", checks, want)
	}
	if !reflect.DeepEqual(cfg.InstructionFiles, firstInstructions) || !reflect.DeepEqual(cfg.ProtectedPaths, firstProtected) {
		t.Errorf("instructions %q, protected %q", cfg.InstructionFiles, cfg.ProtectedPaths)
	}
	if got := cfg.Protected([]string{".github/workflows/ci.yml", "app/CODEOWNERS", ".gemini/settings.json", ".claude/hooks/x.sh", "AGENTS.md", "src/a.ts"}); len(got) != 5 {
		t.Errorf("protected = %q; want all but src/a.ts", got)
	}
	if c, err := loadConfig(e.orchPath); err != nil || len(c.GitHub) != 2 || c.GitHub[1].Repo != "new-thing" {
		t.Errorf("with --issues, the orchestrator config = %+v, %v", c, err)
	}

	// Go, with a name of the owner's choosing.
	if code, err := repoCmd(append([]string{"add", "org-b/Service", "--name", "svc"}, cliFlags(e)...)); code != 0 || err != nil {
		t.Fatalf("repo add org-b/Service = %d, %v", code, err)
	}
	if svc, err := repoconfig.Load(e.configDir, "svc"); err != nil || len(svc.Checks) != 2 || svc.Checks[1].Command[1] != "test" || len(svc.Setup) != 0 {
		t.Errorf("a Go repo's config = %+v, %v", svc, err)
	}
	// The checks given take the preset's place, even for a toolchain it
	// can't tell, or an empty repository.
	if code, err := repoCmd(append([]string{"add", "org-b/Mystery", "--check", "test=make test", "--check", "lint=make lint"}, cliFlags(e)...)); code != 0 || err != nil {
		t.Fatalf("repo add with --check = %d, %v", code, err)
	}
	if m, err := repoconfig.Load(e.configDir, "mystery"); err != nil || len(m.Checks) != 2 || strings.Join(m.Checks[0].Command, " ") != "make test" {
		t.Errorf("the given checks = %+v, %v", m, err)
	}
	if code, err := repoCmd(append([]string{"add", "org-b/Empty", "--check", "test=true"}, cliFlags(e)...)); code != 0 || err != nil {
		t.Fatalf("repo add of an empty repository = %d, %v", code, err)
	}

	// Each refusal is for its own reason, and leaves nothing behind.
	for name, c := range map[string]struct {
		args []string
		want string
	}{
		"one a config names":         {[]string{"add", "jkjamies/Other"}, "names jkjamies/Other already"},
		"a name a config has":        {[]string{"add", "org-b/Unknown", "--name", "other", "--check", "t=true"}, "named other already"},
		"one GitHub doesn't show":    {[]string{"add", "org-b/Hidden"}, "so check the App is installed on it"},
		"no OWNER/REPO":              {[]string{"add", "Unknown"}, "isn't a repository"},
		"a path for a repository":    {[]string{"add", "org-b/../x"}, "isn't a repository"},
		"no checks it can tell":      {[]string{"add", "org-b/Unknown"}, "--check NAME=COMMAND"},
		"a preset there isn't":       {[]string{"add", "org-b/Unknown", "--preset", "cobol"}, "none of the presets"},
		"a check that isn't one":     {[]string{"add", "org-b/Unknown", "--check", "test"}, "a check is NAME=COMMAND"},
		"a name a config can't have": {[]string{"add", "org-b/Unknown", "--name", "Unknown_4"}, "can't name a repo config"},
		"two repositories":           {[]string{"add", "org-b/Unknown", "org-b/Mystery"}, "usage"},
	} {
		before, _ := os.ReadDir(e.configDir)
		if code, err := repoCmd(append(c.args, cliFlags(e)...)); code != 1 || err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("repo add of %s = %d, %v; want a refusal saying %q", name, code, err, c.want)
		}
		if after, _ := os.ReadDir(e.configDir); len(after) != len(before) {
			t.Errorf("a refused repo add of %s left a file", name)
		}
	}
	// Someone else's login reaches nothing of the owner's.
	saveLogin(t, e, "someone-else")
	if _, err := e.addRepo(context.Background(), "org-b/Empty", repoChoice{Name: "empty-two", Checks: []repoconfig.Check{{Name: "t", Command: repoconfig.Command{"true"}}}}); err == nil {
		t.Error("a repo was added with another's login")
	}
}

func TestThePagesAddWritesWhatRepoAddDoes(t *testing.T) {
	srv := fakeRepos(t, map[string][]string{"jkjamies/Svc": {"go.mod", "GEMINI.md"}}, nil)
	e, s := setupEnv(t, srv.URL)
	saveLogin(t, e, "jkjamies")
	said, err := s.Add(context.Background(), "jkjamies/Svc")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(said, "Added svc, at "+filepath.Join(e.configDir, "svc.json")) || !strings.Contains(said, "go preset") || !strings.Contains(said, "GEMINI.md") {
		t.Errorf("Add said %q", said)
	}
	if _, err := repoconfig.Load(e.configDir, "svc"); err != nil {
		t.Fatal(err)
	}
	// It takes no issues by itself: Take its issues does that.
	if c, _ := loadConfig(e.orchPath); len(c.GitHub) != 1 {
		t.Errorf("Add took the repo's issues: %+v", c.GitHub)
	}
	if _, err := s.Add(context.Background(), "jkjamies/Svc"); err == nil {
		t.Error("a second Add of one repository wrote a second config")
	}
}

func TestRepoIssuesTakesAndStops(t *testing.T) {
	e, _ := setupEnv(t, "")
	if code, err := repoCmd(append([]string{"issues", "other", "on"}, cliFlags(e)...)); code != 0 || err != nil {
		t.Fatalf("repo issues other on = %d, %v", code, err)
	}
	if code, err := repoCmd(append([]string{"issues", "other", "off"}, cliFlags(e)...)); code != 0 || err != nil {
		t.Fatalf("repo issues other off = %d, %v", code, err)
	}
	if c, _ := loadConfig(e.orchPath); len(c.GitHub) != 2 || c.GitHub[0].Repo != "demo" || c.GitHub[0].Off || !c.GitHub[1].Off {
		t.Errorf("after on and off, github = %+v", c.GitHub)
	}
	// With no orchestrator config yet, the first source makes it.
	if err := os.Remove(e.orchPath); err != nil {
		t.Fatal(err)
	}
	if code, err := repoCmd(append([]string{"issues", "other", "on"}, cliFlags(e)...)); code != 0 || err != nil {
		t.Fatalf("repo issues other on, with no orchestrator config = %d, %v", code, err)
	}
	if c, err := loadConfig(e.orchPath); err != nil || len(c.GitHub) != 1 || c.GitHub[0].Repo != "other" {
		t.Errorf("the config made = %+v, %v", c, err)
	}
	if info, err := os.Stat(e.orchPath); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("the config made: %v, %v; want it readable by its owner alone", info, err)
	}
	for _, args := range [][]string{{"issues", "other"}, {"issues", "other", "maybe"}, {"issues"}, {"nope"}, {}} {
		if code, err := repoCmd(append(args, cliFlags(e)...)); code != 1 || err == nil {
			t.Errorf("repo %q = %d, %v; want a refusal", args, code, err)
		}
	}
}

func TestRepoSetAndAddTakeCodeRabbitToo(t *testing.T) {
	e, _ := setupEnv(t, "")
	path := filepath.Join(e.configDir, "other.json")
	if code, err := repoCmd(append([]string{"set", "other", "--coderabbit=false"}, cliFlags(e)...)); code != 0 || err != nil {
		t.Fatalf("repo set other --coderabbit=false = %d, %v", code, err)
	}
	if cfg, err := repoconfig.Load(e.configDir, "other"); err != nil || !cfg.CodeRabbitOff || len(cfg.Reviewers) != 1 {
		t.Fatalf("after --coderabbit=false: %+v, %v", cfg, err)
	}
	if code, err := repoCmd(append([]string{"set", "other", "--coderabbit=true"}, cliFlags(e)...)); code != 0 || err != nil {
		t.Fatalf("repo set other --coderabbit=true = %d, %v", code, err)
	}
	// The same one form as repo coderabbit writes: on leaves the field out.
	if b, err := os.ReadFile(path); err != nil || strings.Contains(string(b), "coderabbit") {
		t.Fatalf("after --coderabbit=true: %s, %v", b, err)
	}

	srv := fakeRepos(t, map[string][]string{"jkjamies/Quiet": {"go.mod"}}, nil)
	e, _ = setupEnv(t, srv.URL)
	saveLogin(t, e, "jkjamies")
	if code, err := repoCmd(append([]string{"add", "jkjamies/Quiet", "--coderabbit=false"}, cliFlags(e)...)); code != 0 || err != nil {
		t.Fatalf("repo add --coderabbit=false = %d, %v", code, err)
	}
	if cfg, err := repoconfig.Load(e.configDir, "quiet"); err != nil || !cfg.CodeRabbitOff {
		t.Fatalf("the added config: %+v, %v; it starts with CodeRabbit off", cfg, err)
	}
}

func TestRepoSetIgnoresChecksByName(t *testing.T) {
	e, _ := setupEnv(t, "")
	path := filepath.Join(e.configDir, "other.json")
	set := func(args ...string) {
		t.Helper()
		if code, err := repoCmd(append(append([]string{"set", "other"}, args...), cliFlags(e)...)); code != 0 || err != nil {
			t.Fatalf("repo set other %q = %d, %v", args, code, err)
		}
	}
	set("--ignore-check", "e2e (ubuntu-latest)", "--ignore-check", "Vercel")
	if cfg, err := repoconfig.Load(e.configDir, "other"); err != nil || !reflect.DeepEqual(cfg.IgnoreChecks, []string{"e2e (ubuntu-latest)", "Vercel"}) || len(cfg.Reviewers) != 1 {
		t.Fatalf("after --ignore-check: %+v, %v", cfg, err)
	}
	// None ignored is the config without the setting, its one form.
	set("--no-ignore-checks")
	if b, err := os.ReadFile(path); err != nil || strings.Contains(string(b), "ignore_checks") {
		t.Fatalf("after --no-ignore-checks: %s, %v", b, err)
	}
	before, _ := os.ReadFile(path)
	for _, args := range [][]string{{"--ignore-check", "two\nlines"}, {"--ignore-check", "e2e", "--no-ignore-checks"}, {"--ignore-check", " "}} {
		if code, err := repoCmd(append(append([]string{"set", "other"}, args...), cliFlags(e)...)); code == 0 || err == nil {
			t.Errorf("repo set other %q = %d, %v; want a refusal", args, code, err)
		}
	}
	if after, _ := os.ReadFile(path); !bytes.Equal(before, after) {
		t.Errorf("a refused repo set wrote the config:\n%s", after)
	}
}

func TestRepoCodeRabbitTurnsTheReviewOffAndOn(t *testing.T) {
	e, _ := setupEnv(t, "")
	path := filepath.Join(e.configDir, "other.json")
	if code, err := repoCmd(append([]string{"coderabbit", "other", "off"}, cliFlags(e)...)); code != 0 || err != nil {
		t.Fatalf("repo coderabbit other off = %d, %v", code, err)
	}
	if cfg, err := repoconfig.Load(e.configDir, "other"); err != nil || !cfg.CodeRabbitOff || len(cfg.Reviewers) != 1 {
		t.Fatalf("after off: %+v, %v; it turns the review off and keeps the rest", cfg, err)
	}
	if code, err := repoCmd(append([]string{"coderabbit", "other", "on"}, cliFlags(e)...)); code != 0 || err != nil {
		t.Fatalf("repo coderabbit other on = %d, %v", code, err)
	}
	// On is the config without the setting, its one form.
	if b, err := os.ReadFile(path); err != nil || strings.Contains(string(b), "coderabbit") {
		t.Fatalf("after on: %s, %v", b, err)
	}
	for _, args := range [][]string{{"coderabbit", "other"}, {"coderabbit", "other", "maybe"}, {"coderabbit", "missing", "off"}, {"coderabbit", "../x", "off"}} {
		if code, err := repoCmd(append(args, cliFlags(e)...)); code != 1 || err == nil {
			t.Errorf("repo %q = %d, %v; want a refusal", args, code, err)
		}
	}
	if _, err := os.Stat(filepath.Join(e.configDir, "missing.json")); err == nil {
		t.Error("turning CodeRabbit off for a repo with no config wrote one")
	}
}

func TestDoctorSaysWhenThereAreNoTicketSources(t *testing.T) {
	e, _ := setupEnv(t, "")
	find := func() doctor.Result {
		for _, r := range e.doctor(context.Background(), filepath.Join(t.TempDir(), "work"), filepath.Join(t.TempDir(), "settings.json")) {
			if r.Name == "ticket sources" {
				return r
			}
		}
		return doctor.Result{}
	}
	if r := find(); r.Name != "" {
		t.Fatalf("with demo's issues as tickets, doctor says %+v", r)
	}
	if err := os.WriteFile(e.orchPath, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := find(); r.Status != doctor.Fail || !strings.Contains(r.Fix, "repo add OWNER/REPO --issues") {
		t.Fatalf("with no ticket sources, doctor says %+v", r)
	}
	// Every source off takes no new tickets: a warning, as it may be meant.
	if err := os.WriteFile(e.orchPath, []byte(`{"github": [{"repo": "demo", "off": true}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := find(); r.Status != doctor.Warn || !strings.Contains(r.Fix, "jira on") {
		t.Fatalf("with every source off, doctor says %+v", r)
	}
}
