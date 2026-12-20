package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/doctor"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/page"
	"github.com/jkjamies/agy-sdlc/internal/platform/app"
	"github.com/jkjamies/agy-sdlc/internal/platform/githubauth"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
)

// fakeRepos is GitHub as the App installation and repository endpoints
// answer: the installed repositories, each repository's details, the names at
// its root, and its package.json, for the owner's login alone.
func fakeRepos(t *testing.T, root map[string][]string, packages map[string]string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer ghu_test" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/user/installations":
			json.NewEncoder(w).Encode(map[string]any{"installations": []map[string]any{{"id": 1}}})
			return
		case "/user/installations/1/repositories":
			var keys []string
			for full := range root {
				keys = append(keys, full)
			}
			slices.Sort(keys)
			var repos []map[string]any
			for _, full := range keys {
				repos = append(repos, map[string]any{
					"full_name":      full,
					"clone_url":      "https://github.com/" + full + ".git",
					"ssh_url":        "git@github.com:" + full + ".git",
					"default_branch": "trunk",
				})
			}
			json.NewEncoder(w).Encode(map[string]any{"repositories": repos})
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
			json.NewEncoder(w).Encode(map[string]any{"full_name": full, "clone_url": "https://github.com/" + full + ".git", "ssh_url": "git@github.com:" + full + ".git", "default_branch": "trunk"})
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
	return []string{"--orchestrator", e.orchPath, "--app", e.appPath, "--state", e.stateRoot}
}

func TestReposAreDiscoveredFromTheAppInstallationAndConfigurable(t *testing.T) {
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
	if code, err := repoCmd(append([]string{"issues", "new-thing", "on"}, cliFlags(e)...)); code != 0 || err != nil {
		t.Fatalf("repo issues new-thing on = %d, %v", code, err)
	}
	cfg, err := e.loadRepo("new-thing")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.CloneURL != "https://github.com/jkjamies/New.Thing.git" || cfg.BaseBranch != "trunk" {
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
	if !reflect.DeepEqual(cfg.InstructionFiles, repoconfig.DefaultInstructionFiles) || !reflect.DeepEqual(cfg.ProtectedPaths, repoconfig.DefaultProtectedPaths) {
		t.Errorf("instructions %q, protected %q", cfg.InstructionFiles, cfg.ProtectedPaths)
	}
	samplePaths := []string{".github/workflows/ci.yml", "docs/CODEOWNERS", ".gemini/settings.json", ".claude/hooks/x.sh", "AGENTS.md", "src/a.ts"}
	if got := cfg.Protected(samplePaths); len(got) != 3 {
		t.Errorf("protected = %q; want .github, .gemini and .claude", got)
	}
	if got := cfg.Held(samplePaths); !reflect.DeepEqual(got, []string{"docs/CODEOWNERS", "AGENTS.md"}) {
		t.Errorf("held = %q; want [docs/CODEOWNERS AGENTS.md]", got)
	}

	// A Go repository on the App installation needs no setup on disk at all.
	if svc, err := e.loadRepo("service"); err != nil || len(svc.Checks) != 2 || svc.Checks[1].Command[1] != "test" || len(svc.Setup) != 0 {
		t.Errorf("a Go repo's config = %+v, %v", svc, err)
	}
	// Overrides via repo set supply checks for a toolchain GitHub's root files
	// don't reveal, or for an empty repository, while keeping its issues off.
	if code, err := repoCmd(append([]string{"set", "mystery", "--check", "test=make test", "--check", "lint=make lint"}, cliFlags(e)...)); code != 0 || err != nil {
		t.Fatalf("repo set mystery with --check = %d, %v", code, err)
	}
	if m, err := e.loadRepo("mystery"); err != nil || len(m.Checks) != 2 || strings.Join(m.Checks[0].Command, " ") != "make test" {
		t.Errorf("the given checks = %+v, %v", m, err)
	}
	if _, err := e.loadRepo("empty"); err == nil {
		t.Error("an unconfigured empty repository was loaded")
	}
	if code, err := repoCmd(append([]string{"set", "empty", "--check", "test=true"}, cliFlags(e)...)); code != 0 || err != nil {
		t.Fatalf("repo set of an empty repository = %d, %v", code, err)
	}
	if code, err := repoCmd(append([]string{"set", "custom-other", "--clone-url", "git@github.com:jkjamies/Other.git", "--base", "trunk"}, cliFlags(e)...)); code != 0 || err != nil {
		t.Fatalf("repo set custom-other with --clone-url and --base = %d, %v", code, err)
	}
	if co, err := e.loadRepo("custom-other"); err != nil || len(co.Checks) != 2 {
		t.Errorf("loadRepo(custom-other) = %+v, %v; want inferred Go checks", co, err)
	}
	// A repository whose toolchain isn't at the root resolves with no local checks.
	if u, err := e.loadRepo("unknown"); err != nil || len(u.Checks) != 0 {
		t.Errorf("loadRepo(unknown) = %+v, %v; want 0 checks", u, err)
	}
	// Someone else's login reaches nothing of the owner's.
	saveLogin(t, e, "someone-else")
	if _, err := e.loadRepo("service"); err == nil {
		t.Error("a repo was loaded with another's login")
	}
}

func TestDuplicateShortNamesRequireCloneURLAndSyncUnderOwnerPrefix(t *testing.T) {
	srv := fakeRepos(t, map[string][]string{
		"jkjamies/Shared": {"go.mod"},
		"org-b/Shared":    {"go.mod"},
	}, nil)
	e, _ := setupEnv(t, srv.URL)
	saveLogin(t, e, "jkjamies")
	if _, err := e.loadRepo("shared"); err == nil || !strings.Contains(err.Error(), "more than one repository is named shared") {
		t.Fatalf("loadRepo(shared) with duplicate short names = %v", err)
	}
	if err := e.syncRepos(context.Background()); err != nil {
		t.Fatalf("syncRepos = %v", err)
	}
	for _, name := range []string{"jkjamies-shared", "org-b-shared"} {
		if cfg, err := e.loadRepo(name); err != nil || cfg.Name != name {
			t.Fatalf("loadRepo(%s) after sync = %+v, %v", name, cfg, err)
		}
	}
}

func TestRepoIssuesTakesAndStops(t *testing.T) {
	srv := fakeRepos(t, map[string][]string{"jkjamies/Other": {"go.mod"}}, nil)
	e, _ := setupEnv(t, srv.URL)
	saveLogin(t, e, "jkjamies")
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

func TestRepoSetTakesCodeRabbitToo(t *testing.T) {
	e, _ := setupEnv(t, "")
	if code, err := repoCmd(append([]string{"set", "other", "--coderabbit=false"}, cliFlags(e)...)); code != 0 || err != nil {
		t.Fatalf("repo set other --coderabbit=false = %d, %v", code, err)
	}
	if cfg, err := e.loadRepo("other"); err != nil || !cfg.CodeRabbitOff || len(cfg.Reviewers) != 1 {
		t.Fatalf("after --coderabbit=false: %+v, %v", cfg, err)
	}
	if code, err := repoCmd(append([]string{"set", "other", "--coderabbit=true"}, cliFlags(e)...)); code != 0 || err != nil {
		t.Fatalf("repo set other --coderabbit=true = %d, %v", code, err)
	}
	// The same one form as repo coderabbit writes: on leaves the field out.
	if b, err := os.ReadFile(e.orchPath); err != nil || strings.Contains(string(b), "coderabbit") {
		t.Fatalf("after --coderabbit=true: %s, %v", b, err)
	}
	if code, err := repoCmd(append([]string{"set", "other", "--coderabbit-verify=true"}, cliFlags(e)...)); code != 0 || err != nil {
		t.Fatalf("repo set other --coderabbit-verify=true = %d, %v", code, err)
	}
	if cfg, err := e.loadRepo("other"); err != nil || !cfg.CodeRabbitVerify || cfg.CodeRabbitOff || len(cfg.Reviewers) != 1 {
		t.Fatalf("after --coderabbit-verify=true: %+v, %v", cfg, err)
	}
	if code, err := repoCmd(append([]string{"set", "other", "--coderabbit-verify=false"}, cliFlags(e)...)); code != 0 || err != nil {
		t.Fatalf("repo set other --coderabbit-verify=false = %d, %v", code, err)
	}
	if b, err := os.ReadFile(e.orchPath); err != nil || strings.Contains(string(b), "coderabbit_verify") {
		t.Fatalf("after --coderabbit-verify=false: %s, %v", b, err)
	}
	if code, err := repoCmd(append([]string{"set", "other", "--coderabbit-deep=false"}, cliFlags(e)...)); code != 0 || err != nil {
		t.Fatalf("repo set other --coderabbit-deep=false = %d, %v", code, err)
	}
	if cfg, err := e.loadRepo("other"); err != nil || !cfg.CodeRabbitDeepOff || cfg.CodeRabbitOff || len(cfg.Reviewers) != 1 {
		t.Fatalf("after --coderabbit-deep=false: %+v, %v", cfg, err)
	}
	// Turning review off without --coderabbit-deep preserves the saved deep preference.
	if code, err := repoCmd(append([]string{"set", "other", "--coderabbit=false"}, cliFlags(e)...)); code != 0 || err != nil {
		t.Fatalf("repo set other --coderabbit=false = %d, %v", code, err)
	}
	if cfg, err := e.loadRepo("other"); err != nil || !cfg.CodeRabbitOff || !cfg.CodeRabbitDeepOff {
		t.Fatalf("after --coderabbit=false preserving deep_off: %+v, %v", cfg, err)
	}
	// Changing --coderabbit-deep while resulting review state is off is refused.
	if code, err := repoCmd(append([]string{"set", "other", "--coderabbit-deep=true"}, cliFlags(e)...)); code != 1 || err == nil {
		t.Fatalf("repo set other --coderabbit-deep=true while review off = %d, %v; want refusal", code, err)
	}
	if code, err := repoCmd(append([]string{"set", "other", "--coderabbit=false", "--coderabbit-deep=false"}, cliFlags(e)...)); code != 1 || err == nil {
		t.Fatalf("repo set other --coderabbit=false --coderabbit-deep=false = %d, %v; want refusal", code, err)
	}
	// Re-enabling review and configuring --coderabbit-deep in one command validates against the resulting state.
	if code, err := repoCmd(append([]string{"set", "other", "--coderabbit=true", "--coderabbit-deep=true"}, cliFlags(e)...)); code != 0 || err != nil {
		t.Fatalf("repo set other --coderabbit=true --coderabbit-deep=true = %d, %v", code, err)
	}
	if b, err := os.ReadFile(e.orchPath); err != nil || strings.Contains(string(b), "coderabbit_deep_off") || strings.Contains(string(b), "coderabbit_off") {
		t.Fatalf("after --coderabbit=true --coderabbit-deep=true: %s, %v", b, err)
	}
	// PR review toggle and severity floor work independently of local CLI review.
	if code, err := repoCmd(append([]string{"set", "other", "--coderabbit-pr=false", "--coderabbit-min-severity", "MAJOR"}, cliFlags(e)...)); code != 0 || err != nil {
		t.Fatalf("repo set other --coderabbit-pr=false --coderabbit-min-severity MAJOR = %d, %v", code, err)
	}
	if cfg, err := e.loadRepo("other"); err != nil || !cfg.CodeRabbitPROff || cfg.CodeRabbitMinSeverity != "major" || cfg.CodeRabbitOff {
		t.Fatalf("after --coderabbit-pr=false --coderabbit-min-severity MAJOR: %+v, %v", cfg, err)
	}
	if code, err := repoCmd(append([]string{"set", "other", "--coderabbit-pr=true", "--coderabbit-min-severity", "all"}, cliFlags(e)...)); code != 0 || err != nil {
		t.Fatalf("repo set other --coderabbit-pr=true --coderabbit-min-severity all = %d, %v", code, err)
	}
	if b, err := os.ReadFile(e.orchPath); err != nil || strings.Contains(string(b), "coderabbit_pr_off") || strings.Contains(string(b), "coderabbit_min_severity") {
		t.Fatalf("after clearing pr_off and min_severity: %s, %v", b, err)
	}
	if code, err := repoCmd(append([]string{"set", "other", "--coderabbit-min-severity", "nitpick"}, cliFlags(e)...)); code != 1 || err == nil {
		t.Fatalf("repo set other --coderabbit-min-severity nitpick = %d, %v; want refusal", code, err)
	}
}

func TestRepoSetIgnoresChecksByName(t *testing.T) {
	e, _ := setupEnv(t, "")
	set := func(args ...string) {
		t.Helper()
		if code, err := repoCmd(append(append([]string{"set", "other"}, args...), cliFlags(e)...)); code != 0 || err != nil {
			t.Fatalf("repo set other %q = %d, %v", args, code, err)
		}
	}
	set("--ignore-check", "e2e (ubuntu-latest)", "--ignore-check", "Vercel")
	if cfg, err := e.loadRepo("other"); err != nil || !reflect.DeepEqual(cfg.IgnoreChecks, []string{"e2e (ubuntu-latest)", "Vercel"}) || len(cfg.Reviewers) != 1 {
		t.Fatalf("after --ignore-check: %+v, %v", cfg, err)
	}
	// None ignored is the config without the setting, its one form.
	set("--no-ignore-checks")
	if b, err := os.ReadFile(e.orchPath); err != nil || strings.Contains(string(b), "ignore_checks") {
		t.Fatalf("after --no-ignore-checks: %s, %v", b, err)
	}
	before, _ := os.ReadFile(e.orchPath)
	for _, args := range [][]string{{"--ignore-check", "two\nlines"}, {"--ignore-check", "e2e", "--no-ignore-checks"}, {"--ignore-check", " "}} {
		if code, err := repoCmd(append(append([]string{"set", "other"}, args...), cliFlags(e)...)); code == 0 || err == nil {
			t.Errorf("repo set other %q = %d, %v; want a refusal", args, code, err)
		}
	}
	if after, _ := os.ReadFile(e.orchPath); !bytes.Equal(before, after) {
		t.Errorf("a refused repo set wrote the config:\n%s", after)
	}
}

func TestRepoCodeRabbitTurnsTheReviewOffAndOn(t *testing.T) {
	e, _ := setupEnv(t, "")
	if code, err := repoCmd(append([]string{"coderabbit", "other", "off"}, cliFlags(e)...)); code != 0 || err != nil {
		t.Fatalf("repo coderabbit other off = %d, %v", code, err)
	}
	if cfg, err := e.loadRepo("other"); err != nil || !cfg.CodeRabbitOff || len(cfg.Reviewers) != 1 {
		t.Fatalf("after off: %+v, %v; it turns the review off and keeps the rest", cfg, err)
	}
	if code, err := repoCmd(append([]string{"coderabbit", "other", "on"}, cliFlags(e)...)); code != 0 || err != nil {
		t.Fatalf("repo coderabbit other on = %d, %v", code, err)
	}
	// On is the config without the setting, its one form.
	if b, err := os.ReadFile(e.orchPath); err != nil || strings.Contains(string(b), "coderabbit") {
		t.Fatalf("after on: %s, %v", b, err)
	}
	for _, args := range [][]string{{"coderabbit", "other"}, {"coderabbit", "other", "maybe"}, {"coderabbit", "missing", "off"}, {"coderabbit", "../x", "off"}} {
		if code, err := repoCmd(append(args, cliFlags(e)...)); code != 1 || err == nil {
			t.Errorf("repo %q = %d, %v; want a refusal", args, code, err)
		}
	}
}

func TestRepoCodeRabbitDeepTurnsDeepOffAndOnAndRequiresReviewOn(t *testing.T) {
	e, _ := setupEnv(t, "")
	if code, err := repoCmd(append([]string{"coderabbit-deep", "other", "off"}, cliFlags(e)...)); code != 0 || err != nil {
		t.Fatalf("repo coderabbit-deep other off = %d, %v", code, err)
	}
	if cfg, err := e.loadRepo("other"); err != nil || !cfg.CodeRabbitDeepOff || cfg.CodeRabbitOff || len(cfg.Reviewers) != 1 {
		t.Fatalf("after off: %+v, %v; it turns deep off and keeps the rest", cfg, err)
	}
	// Turning review off preserves coderabbit_deep_off and rejects direct deep toggles while review is off.
	if code, err := repoCmd(append([]string{"coderabbit", "other", "off"}, cliFlags(e)...)); code != 0 || err != nil {
		t.Fatalf("repo coderabbit other off = %d, %v", code, err)
	}
	before, _ := os.ReadFile(e.orchPath)
	for _, args := range [][]string{{"coderabbit-deep", "other", "on"}, {"coderabbit-deep", "other", "off"}} {
		if code, err := repoCmd(append(args, cliFlags(e)...)); code != 1 || err == nil {
			t.Errorf("repo %q while review off = %d, %v; want refusal", args, code, err)
		}
	}
	if after, _ := os.ReadFile(e.orchPath); !bytes.Equal(before, after) {
		t.Fatalf("refused coderabbit-deep wrote config:\n%s", after)
	}
	// Re-enabling review keeps the saved coderabbit_deep_off preference until deep is turned back on.
	if code, err := repoCmd(append([]string{"coderabbit", "other", "on"}, cliFlags(e)...)); code != 0 || err != nil {
		t.Fatalf("repo coderabbit other on = %d, %v", code, err)
	}
	if cfg, err := e.loadRepo("other"); err != nil || cfg.CodeRabbitOff || !cfg.CodeRabbitDeepOff {
		t.Fatalf("after review back on: %+v, %v; want deep_off preserved", cfg, err)
	}
	if code, err := repoCmd(append([]string{"coderabbit-deep", "other", "on"}, cliFlags(e)...)); code != 0 || err != nil {
		t.Fatalf("repo coderabbit-deep other on = %d, %v", code, err)
	}
	// On is the config without the setting, its one form.
	if b, err := os.ReadFile(e.orchPath); err != nil || strings.Contains(string(b), "coderabbit_deep_off") {
		t.Fatalf("after on: %s, %v", b, err)
	}
	for _, args := range [][]string{{"coderabbit-deep", "other"}, {"coderabbit-deep", "other", "maybe"}, {"coderabbit-deep", "missing", "off"}, {"coderabbit-deep", "../x", "off"}} {
		if code, err := repoCmd(append(args, cliFlags(e)...)); code != 1 || err == nil {
			t.Errorf("repo %q = %d, %v; want a refusal", args, code, err)
		}
	}
}

func TestRepoCodeRabbitVerifyTurnsVerifyOnAndOff(t *testing.T) {
	e, _ := setupEnv(t, "")
	if code, err := repoCmd(append([]string{"coderabbit-verify", "other", "on"}, cliFlags(e)...)); code != 0 || err != nil {
		t.Fatalf("repo coderabbit-verify other on = %d, %v", code, err)
	}
	if cfg, err := e.loadRepo("other"); err != nil || !cfg.CodeRabbitVerify || cfg.CodeRabbitOff || len(cfg.Reviewers) != 1 {
		t.Fatalf("after on: %+v, %v; it turns verify on and keeps the rest", cfg, err)
	}
	if code, err := repoCmd(append([]string{"coderabbit-verify", "other", "off"}, cliFlags(e)...)); code != 0 || err != nil {
		t.Fatalf("repo coderabbit-verify other off = %d, %v", code, err)
	}
	// Off is the config without the setting, its one form.
	if b, err := os.ReadFile(e.orchPath); err != nil || strings.Contains(string(b), "coderabbit_verify") {
		t.Fatalf("after off: %s, %v", b, err)
	}
	for _, args := range [][]string{{"coderabbit-verify", "other"}, {"coderabbit-verify", "other", "maybe"}, {"coderabbit-verify", "missing", "on"}, {"coderabbit-verify", "../x", "on"}} {
		if code, err := repoCmd(append(args, cliFlags(e)...)); code != 1 || err == nil {
			t.Errorf("repo %q = %d, %v; want a refusal", args, code, err)
		}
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
	if r := find(); r.Status != doctor.Fail || !strings.Contains(r.Fix, "repo issues NAME on") {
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

func TestSyncEagerlyInfersInAppModeAndDefersInTokenMode(t *testing.T) {
	// 1. In app mode, syncRepos resolves setup and checks eagerly so newly
	// installed repositories immediately have IsSetUp() == true and their
	// toolchain binaries checked by doctor.
	appRepos := fakeRepos(t, map[string][]string{"jkjamies/Eager": {"go.mod"}}, nil)
	eApp, sApp := setupEnv(t, appRepos.URL)
	saveLogin(t, eApp, "jkjamies")
	if err := eApp.syncRepos(context.Background()); err != nil {
		t.Fatal(err)
	}
	if ge, ok := eApp.findGitHubRepo("eager"); !ok || len(ge.Checks) == 0 || !ge.IsSetUp() {
		t.Fatalf("app-mode syncRepos(eager) = %+v, %v; want inferred checks and IsSetUp() == true", ge, ok)
	}
	if !slices.ContainsFunc(sApp.State().ListedRepos("setup", "", ""), func(r page.RepoState) bool { return r.Name == "eager" }) {
		t.Fatalf("app-mode State() didn't list eager in Set up view: %+v", sApp.State().Repos)
	}

	// 2. In token mode, syncRepos asks nothing per repo and defers setup/check
	// inference until activation or loadRepo.
	var inspected atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer github_pat_lazy12345" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/user":
			json.NewEncoder(w).Encode(map[string]any{"login": "jkjamies", "id": 1})
			return
		case "/user/repos":
			json.NewEncoder(w).Encode([]map[string]any{
				{"full_name": "jkjamies/Lazy", "clone_url": "https://github.com/jkjamies/Lazy.git", "ssh_url": "git@github.com:jkjamies/Lazy.git", "default_branch": "trunk"},
				{"full_name": "jkjamies/StarredGo", "clone_url": "https://github.com/jkjamies/StarredGo.git", "ssh_url": "git@github.com:jkjamies/StarredGo.git", "default_branch": "trunk"},
				{"full_name": "jkjamies/SavedDocs", "clone_url": "https://github.com/jkjamies/SavedDocs.git", "ssh_url": "git@github.com:jkjamies/SavedDocs.git", "default_branch": "trunk"},
				{"full_name": "jkjamies/Untouched", "clone_url": "https://github.com/jkjamies/Untouched.git", "ssh_url": "git@github.com:jkjamies/Untouched.git", "default_branch": "trunk"},
			})
			return
		}
		if strings.HasPrefix(r.URL.Path, "/repos/") {
			inspected.Add(1)
		}
		switch r.URL.Path {
		case "/repos/jkjamies/Lazy", "/repos/jkjamies/StarredGo", "/repos/jkjamies/SavedDocs", "/repos/jkjamies/Untouched":
			json.NewEncoder(w).Encode(map[string]any{"default_branch": "trunk"})
		case "/repos/jkjamies/Lazy/contents", "/repos/jkjamies/StarredGo/contents", "/repos/jkjamies/Untouched/contents":
			json.NewEncoder(w).Encode([]map[string]string{{"name": "go.mod", "type": "file"}})
		case "/repos/jkjamies/SavedDocs/contents":
			json.NewEncoder(w).Encode([]map[string]string{{"name": "README.md", "type": "file"}})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	e, s := setupEnv(t, srv.URL)
	acctPath := writeTestAccount(t, e.appPath, "jkjamies-app", map[string]any{"auth_mode": "token", "owner": "jkjamies", "api": srv.URL, "web": srv.URL, "login": e.login()})
	if _, err := saveToken(t.Context(), acctPath, app.Config{API: srv.URL, Web: srv.URL}.GitHubApp(), "jkjamies", e.login(), "github_"+"pat_lazy12345"); err != nil {
		t.Fatal(err)
	}
	if err := e.syncRepos(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := inspected.Load(); n != 0 {
		t.Fatalf("token-mode sync asked GitHub about repositories %d times; want the listing alone", n)
	}
	// Each pass builds a ticket source for every repo and lists them for
	// routing: neither may infer checks.
	c, err := loadConfig(e.orchPath)
	if err != nil {
		t.Fatal(err)
	}
	reg, err := e.registry()
	if err != nil {
		t.Fatal(err)
	}
	_, _ = sources(e.orchPath, c, reg, nil, e.passRepoResolver)(context.Background())
	if _, err := e.repoConfigs(); err != nil {
		t.Fatal(err)
	}
	// Neither doctor nor agyRules may infer checks or rewrite orchestrator.json.
	e.reach = func(_ context.Context, _, _ string) error { return nil }
	beforeOrch, err := os.ReadFile(e.orchPath)
	if err != nil {
		t.Fatal(err)
	}
	_ = e.doctor(context.Background(), filepath.Join(t.TempDir(), "work"), filepath.Join(t.TempDir(), "settings.json"))
	_, _ = agyRules(e, "/w")
	afterOrch, err := os.ReadFile(e.orchPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(beforeOrch, afterOrch) {
		t.Fatalf("doctor or agyRules rewrote orchestrator.json:\n%s", afterOrch)
	}
	if n := inspected.Load(); n != 0 {
		t.Fatalf("a pass, doctor, or agyRules asked GitHub about repositories %d times; want none until one is needed", n)
	}
	g, ok := e.findGitHubRepo("lazy")
	if !ok || g.CloneURL != "https://github.com/jkjamies/Lazy.git" || g.BaseBranch != "trunk" || len(g.Checks) > 0 || !g.Off {
		t.Fatalf("lazy after sync = %+v, %v; want the listing's shell, off, with no checks yet", g, ok)
	}
	cfg, err := e.loadRepo("lazy")
	if err != nil || len(cfg.Checks) == 0 || inspected.Load() == 0 {
		t.Fatalf("loadRepo(lazy) = %+v, %v after %d asks; want checks inferred", cfg, err, inspected.Load())
	}
	if g, _ := e.findGitHubRepo("lazy"); len(g.Checks) == 0 {
		t.Fatalf("lazy's inferred checks weren't saved: %+v", g)
	}
	asked := inspected.Load()
	if again, err := e.loadRepo("lazy"); err != nil || len(again.Checks) == 0 || inspected.Load() != asked {
		t.Fatalf("loadRepo(lazy) again = %+v, %v, %d more asks; want the saved checks", again, err, inspected.Load()-asked)
	}
	// Starring a bare token-mode shell infers and persists its checks immediately.
	if _, err := s.Star("starredgo", true); err != nil {
		t.Fatal(err)
	}
	if gs, _ := e.findGitHubRepo("starredgo"); !gs.Starred || len(gs.Checks) == 0 {
		t.Fatalf("starredgo after Star(true) = %+v; want Starred and inferred checks saved", gs)
	}
	// Saving settings on Setup with the existing base branch marks a checkless
	// repo set up (CustomBase) and runs inference.
	beforeDocs := inspected.Load()
	if _, err := s.Repo(page.RepoForm{Repo: "saveddocs", Base: "trunk"}); err != nil {
		t.Fatal(err)
	}
	if gd, _ := e.findGitHubRepo("saveddocs"); !gd.CustomBase || !gd.IsSetUp() || inspected.Load() <= beforeDocs {
		t.Fatalf("saveddocs after s.Repo(same base) = %+v, asks %d->%d; want CustomBase, IsSetUp, and root inspected", gd, beforeDocs, inspected.Load())
	}
	if g, _ := e.findGitHubRepo("untouched"); len(g.Checks) > 0 {
		t.Fatalf("untouched's checks were inferred though nothing loaded it: %+v", g)
	}
}

func TestRepoInferReassessesToolchainAndKeepsOtherSettings(t *testing.T) {
	var mu sync.Mutex
	root := map[string][]string{
		"jkjamies/Other":      {"package.json", "pnpm-lock.yaml"},
		"jkjamies/Fresh":      {"go.mod"},
		"jkjamies/Empty":      nil,
		"jkjamies/Plain":      {"Makefile"},
		"jkjamies/Feature":    {"go.mod"},
		"jkjamies/MissingRef": {"go.mod"},
	}
	packages := map[string]string{
		"jkjamies/Other": `{"scripts": {"lint": "eslint .", "test": "vitest"}}`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer ghu_test" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/user/installations":
			json.NewEncoder(w).Encode(map[string]any{"installations": []map[string]any{{"id": 1}}})
			return
		case "/user/installations/1/repositories":
			var keys []string
			for full := range root {
				keys = append(keys, full)
			}
			slices.Sort(keys)
			var repos []map[string]any
			for _, full := range keys {
				repos = append(repos, map[string]any{
					"full_name":      full,
					"clone_url":      "https://github.com/" + full + ".git",
					"ssh_url":        "git@github.com:" + full + ".git",
					"default_branch": "main",
				})
			}
			json.NewEncoder(w).Encode(map[string]any{"repositories": repos})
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
		wantRef := "main"
		if full == "jkjamies/Feature" {
			wantRef = "develop"
		}
		switch {
		case len(parts) == 2:
			json.NewEncoder(w).Encode(map[string]any{"full_name": full, "clone_url": "https://github.com/" + full + ".git", "ssh_url": "git@github.com:" + full + ".git", "default_branch": "main"})
		case full == "jkjamies/MissingRef" && r.URL.Query().Get("ref") == "no-such-branch":
			http.Error(w, `{"message": "No commit found for the ref no-such-branch"}`, http.StatusNotFound)
		case r.URL.Query().Get("ref") != wantRef:
			http.Error(w, "unexpected ref "+r.URL.Query().Get("ref"), http.StatusBadRequest)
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

	e, s := setupEnv(t, srv.URL)
	saveLogin(t, e, "jkjamies")

	// 1. other already has Go checks in orchestrator.json, plus reviewers, ignore_checks, and sandbox_checks.
	// Forcing toolchain inference re-assesses GitHub root files and replaces setup + checks with Node/pnpm!
	if _, err := s.Star("other", true); err != nil {
		t.Fatal(err)
	}
	if code, err := repoCmd(append([]string{"infer", "other"}, cliFlags(e)...)); code != 0 || err != nil {
		t.Fatalf("repo infer other = %d, %v", code, err)
	}
	g, ok := e.findGitHubRepo("other")
	if !ok || !g.Off || !g.Starred || !g.SandboxChecks || !slices.Equal(g.Reviewers, []string{"octocat"}) || !slices.Equal(g.IgnoreChecks, []string{"e2e"}) {
		t.Fatalf("other's non-toolchain settings changed: %+v", g)
	}
	if wantSetup := []repoconfig.Command{{"pnpm", "install", "--frozen-lockfile"}}; !reflect.DeepEqual(g.Setup, wantSetup) {
		t.Fatalf("other.Setup = %+v, want %+v", g.Setup, wantSetup)
	}
	if len(g.Checks) != 2 || g.Checks[0].Name != "lint" || g.Checks[1].Name != "test" {
		t.Fatalf("other.Checks = %+v, want lint and test", g.Checks)
	}

	// 2. When root toolchain files are later removed (only Makefile left), re-inferring clears stale setup and checks.
	mu.Lock()
	root["jkjamies/Other"] = []string{"Makefile"}
	mu.Unlock()
	said, err := s.Infer(context.Background(), "other")
	if err != nil || !strings.Contains(said, "no checks") {
		t.Fatalf("s.Infer(other) with Makefile only = %q, %v", said, err)
	}
	if g, _ = e.findGitHubRepo("other"); len(g.Setup) != 0 || len(g.Checks) != 0 || !g.Starred {
		t.Fatalf("other after clearing root toolchain = %+v; want empty setup/checks and starred kept", g)
	}

	// 3. Inferring an unsynced repo from the installation discovers and saves its shell + inferred checks,
	// and inferring a repo with a custom base_branch inspects that base_branch.
	if code, err := repoCmd(append([]string{"infer", "fresh"}, cliFlags(e)...)); code != 0 || err != nil {
		t.Fatalf("repo infer fresh = %d, %v", code, err)
	}
	if gf, ok := e.findGitHubRepo("fresh"); !ok || !gf.Off || gf.CloneURL != "https://github.com/jkjamies/Fresh.git" || len(gf.Checks) != 2 {
		t.Fatalf("fresh after infer = %+v, %v", gf, ok)
	}
	if code, err := repoCmd(append([]string{"set", "feature", "--clone-url", "git@github.com:jkjamies/Feature.git", "--base", "develop", "--check", "old=true"}, cliFlags(e)...)); code != 0 || err != nil {
		t.Fatalf("repo set feature = %d, %v", code, err)
	}
	if said, err := s.Infer(context.Background(), "feature"); err != nil || !strings.Contains(said, "vet, test") {
		t.Fatalf("s.Infer(feature) on custom base branch = %q, %v", said, err)
	}
	if gf, _ := e.findGitHubRepo("feature"); gf.BaseBranch != "develop" || len(gf.Checks) != 2 || gf.Checks[0].Name != "vet" {
		t.Fatalf("feature after infer = %+v", gf)
	}

	// 4. Re-inferring an empty repository clears stale checks cleanly without failing when its shell is known.
	if code, err := repoCmd(append([]string{"set", "empty", "--clone-url", "git@github.com:jkjamies/Empty.git", "--base", "main", "--check", "stale=true"}, cliFlags(e)...)); code != 0 || err != nil {
		t.Fatalf("repo set empty = %d, %v", code, err)
	}
	if said, err := s.Infer(context.Background(), "empty"); err != nil || !strings.Contains(said, "no checks") {
		t.Fatalf("s.Infer(empty) = %q, %v", said, err)
	}
	if ge, _ := e.findGitHubRepo("empty"); len(ge.Checks) != 0 || ge.CloneURL == "" {
		t.Fatalf("empty after infer = %+v; want checks cleared and shell kept", ge)
	}
	if cfgEmpty, err := e.loadRepo("empty"); err != nil || len(cfgEmpty.ProtectedPaths) == 0 || len(cfgEmpty.BlockingSeverities) == 0 {
		t.Fatalf("loadRepo(empty) = %+v, %v; want defaults applied", cfgEmpty, err)
	}

	// 5. A 404 on a missing ref (unlike GitHub's "This repository is empty." 404)
	// fails closed and keeps existing checks rather than wiping them.
	if code, err := repoCmd(append([]string{"set", "missing-ref", "--clone-url", "git@github.com:jkjamies/MissingRef.git", "--base", "no-such-branch", "--check", "keep=make test"}, cliFlags(e)...)); code != 0 || err != nil {
		t.Fatalf("repo set missing-ref = %d, %v", code, err)
	}
	if _, err := s.Infer(context.Background(), "missing-ref"); err == nil {
		t.Fatal("s.Infer(missing-ref) succeeded on a missing ref 404; want refusal preserving checks")
	}
	if gm, _ := e.findGitHubRepo("missing-ref"); len(gm.Checks) != 1 || gm.Checks[0].Name != "keep" {
		t.Fatalf("missing-ref after failed infer = %+v; want existing checks preserved", gm)
	}

	// 6. Invalid names, extra args, and unknown repos are refused without altering orchestrator.json.
	before, _ := os.ReadFile(e.orchPath)
	for _, args := range [][]string{{"infer"}, {"infer", "a", "b"}, {"infer", "../x"}, {"infer", "missing"}} {
		if code, err := repoCmd(append(args, cliFlags(e)...)); code != 1 || err == nil {
			t.Errorf("repo %q = %d, %v; want refusal", args, code, err)
		}
	}
	if after, _ := os.ReadFile(e.orchPath); !bytes.Equal(before, after) {
		t.Error("a refused repo infer altered orchestrator.json")
	}
}

func TestInferChecksReturnsConcurrentSavedConfig(t *testing.T) {
	type gate struct {
		once     sync.Once
		inFlight chan struct{}
		proceed  chan struct{}
	}
	newGate := func() *gate {
		return &gate{inFlight: make(chan struct{}), proceed: make(chan struct{})}
	}
	var gateMu sync.Mutex
	curGate := newGate()
	var panicked atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if recover() != nil {
				panicked.Store(true)
			}
		}()
		if r.Header.Get("Authorization") != "Bearer ghu_test" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		if r.URL.Path == "/repos/jkjamies/Race/contents" {
			gateMu.Lock()
			g := curGate
			gateMu.Unlock()
			first := false
			g.once.Do(func() {
				first = true
				close(g.inFlight)
			})
			if first {
				<-g.proceed
			}
			json.NewEncoder(w).Encode([]map[string]string{{"name": "go.mod", "type": "file"}})
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)

	e, _ := setupEnv(t, srv.URL)
	saveLogin(t, e, "jkjamies")
	orch := `{"github": [{"repo": "race", "account": "jkjamies-app", "clone_url": "git@github.com:jkjamies/Race.git", "base_branch": "main", "off": true}]}`
	if err := os.WriteFile(e.orchPath, []byte(orch), 0o600); err != nil {
		t.Fatal(err)
	}
	type res struct {
		cfg repoconfig.Config
		err error
	}
	done := make(chan res, 1)
	go func() {
		cfg, err := e.loadRepo("race")
		done <- res{cfg: cfg, err: err}
	}()
	select {
	case <-curGate.inFlight:
	case got := <-done:
		t.Fatalf("loadRepo(race) finished before handler: %v", got.err)
	}
	if code, err := repoCmd(append([]string{"set", "race", "--sandbox-checks=true"}, cliFlags(e)...)); code != 0 || err != nil {
		close(curGate.proceed)
		t.Fatalf("concurrent sandbox-checks set = %d, %v", code, err)
	}
	close(curGate.proceed)
	got := <-done
	if panicked.Load() {
		t.Fatal("fake GitHub handler panicked on concurrent contents request")
	}
	if got.err != nil || !got.cfg.SandboxChecks || len(got.cfg.Checks) != 2 {
		t.Fatalf("loadRepo(race) with concurrent non-shell edit = %+v, %v; want inferred Go checks + SandboxChecks=true", got.cfg, got.err)
	}

	// Second race: concurrent custom check save wins over stale inference.
	gateMu.Lock()
	g2 := newGate()
	curGate = g2
	gateMu.Unlock()
	orch2 := `{"github": [{"repo": "race", "account": "jkjamies-app", "clone_url": "git@github.com:jkjamies/Race.git", "base_branch": "main", "off": true}]}`
	if err := os.WriteFile(e.orchPath, []byte(orch2), 0o600); err != nil {
		t.Fatal(err)
	}
	go func() {
		cfg, err := e.loadRepo("race")
		done <- res{cfg: cfg, err: err}
	}()
	select {
	case <-g2.inFlight:
	case got := <-done:
		t.Fatalf("loadRepo(race) finished before second handler: %v", got.err)
	}
	if code, err := repoCmd(append([]string{"set", "race", "--check", "custom=make verify"}, cliFlags(e)...)); code != 0 || err != nil {
		close(g2.proceed)
		t.Fatalf("concurrent repo set = %d, %v", code, err)
	}
	close(g2.proceed)
	got = <-done
	if panicked.Load() {
		t.Fatal("fake GitHub handler panicked on concurrent contents request")
	}
	if got.err != nil {
		t.Fatalf("loadRepo(race) = %v", got.err)
	}
	if len(got.cfg.Checks) != 1 || got.cfg.Checks[0].Name != "custom" {
		t.Fatalf("loadRepo(race) = %+v; want the concurrently saved custom check, not stale inference", got.cfg.Checks)
	}
}

func TestInferDiscardsStaleCommandsWhenBaseBranchChangesConcurrently(t *testing.T) {
	mainPaused := make(chan struct{})
	mainProceed := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer ghu_test" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		switch {
		case r.URL.Path == "/repos/jkjamies/Branch":
			json.NewEncoder(w).Encode(map[string]any{
				"full_name":      "jkjamies/Branch",
				"ssh_url":        "git@github.com:jkjamies/Branch.git",
				"default_branch": "main",
			})
		case r.URL.Path == "/repos/jkjamies/Branch/contents" && r.URL.Query().Get("ref") == "main":
			select {
			case <-mainPaused:
			default:
				close(mainPaused)
				<-mainProceed
			}
			json.NewEncoder(w).Encode([]map[string]string{{"name": "go.mod", "type": "file"}})
		case r.URL.Path == "/repos/jkjamies/Branch/contents" && r.URL.Query().Get("ref") == "develop":
			json.NewEncoder(w).Encode([]map[string]string{{"name": "Package.swift", "type": "file"}})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	e, s := setupEnv(t, srv.URL)
	saveLogin(t, e, "jkjamies")
	orch := `{"github": [{"repo": "branch", "account": "jkjamies-app", "clone_url": "git@github.com:jkjamies/Branch.git", "base_branch": "main", "off": true}]}`
	switchToDevelop := func() error {
		return e.editConfig(func(m map[string]json.RawMessage) error {
			b, err := json.Marshal([]githubRepo{{
				Repo:       "branch",
				Account:    "jkjamies-app",
				CloneURL:   "git@github.com:jkjamies/Branch.git",
				BaseBranch: "develop",
				Off:        true,
			}})
			m["github"] = b
			return err
		}, nil)
	}
	if err := os.WriteFile(e.orchPath, []byte(orch), 0o600); err != nil {
		t.Fatal(err)
	}
	type loadRes struct {
		cfg repoconfig.Config
		err error
	}
	done := make(chan loadRes, 1)
	go func() {
		cfg, err := e.loadRepo("branch")
		done <- loadRes{cfg: cfg, err: err}
	}()
	<-mainPaused
	if err := switchToDevelop(); err != nil {
		close(mainProceed)
		t.Fatalf("concurrent base_branch edit = %v", err)
	}
	close(mainProceed)
	got := <-done
	if got.err != nil || got.cfg.BaseBranch != "develop" || len(got.cfg.Checks) == 0 || got.cfg.Checks[0].Command[0] != "swift" {
		t.Fatalf("loadRepo(branch) after concurrent base change = %+v, %v; want develop's swift checks", got.cfg, got.err)
	}
	if g, _ := e.findGitHubRepo("branch"); g.BaseBranch != "develop" || len(g.Checks) != 0 {
		t.Fatalf("saved branch entry = %+v; want develop kept without stale main checks", g)
	}

	// Force-infer also retries against the updated base branch when changed in flight.
	mainPaused = make(chan struct{})
	mainProceed = make(chan struct{})
	if err := os.WriteFile(e.orchPath, []byte(orch), 0o600); err != nil {
		t.Fatal(err)
	}
	inferDone := make(chan error, 1)
	go func() {
		_, err := s.Infer(context.Background(), "branch")
		inferDone <- err
	}()
	<-mainPaused
	if err := switchToDevelop(); err != nil {
		close(mainProceed)
		t.Fatalf("concurrent base_branch edit = %v", err)
	}
	close(mainProceed)
	if err := <-inferDone; err != nil {
		t.Fatalf("s.Infer(branch) after concurrent base change = %v", err)
	}
	if g, _ := e.findGitHubRepo("branch"); g.BaseBranch != "develop" || len(g.Checks) == 0 || g.Checks[0].Command[0] != "swift" {
		t.Fatalf("saved branch entry after Infer = %+v; want develop's swift checks", g)
	}

	// Force-infer refuses to clobber setup or checks edited concurrently while inspection was in flight.
	mainPaused = make(chan struct{})
	mainProceed = make(chan struct{})
	if err := os.WriteFile(e.orchPath, []byte(orch), 0o600); err != nil {
		t.Fatal(err)
	}
	raceDone := make(chan error, 1)
	go func() {
		_, err := s.Infer(context.Background(), "branch")
		raceDone <- err
	}()
	<-mainPaused
	if code, err := repoCmd(append([]string{"set", "branch", "--check", "custom=make check"}, cliFlags(e)...)); code != 0 || err != nil {
		close(mainProceed)
		t.Fatalf("concurrent repo set --check = %d, %v", code, err)
	}
	close(mainProceed)
	if err := <-raceDone; err == nil || !strings.Contains(err.Error(), "setup or checks changed while inferring") {
		t.Fatalf("s.Infer(branch) after concurrent --check = %v; want conflict refusal", err)
	}
	if g, _ := e.findGitHubRepo("branch"); len(g.Checks) != 1 || g.Checks[0].Name != "custom" {
		t.Fatalf("saved branch entry after refused Infer = %+v; want concurrent custom check preserved", g)
	}
}

func TestDoctorWarnsAboutSkippedUnconfiguredReposWhenJiraIsActive(t *testing.T) {
	e, _ := setupEnv(t, "")
	var reachedMu sync.Mutex
	var reached []string
	e.reach = func(_ context.Context, url, branch string) error {
		reachedMu.Lock()
		reached = append(reached, url+"@"+branch)
		reachedMu.Unlock()
		return nil
	}
	var list []githubRepo
	for i := range 9 {
		name := fmt.Sprintf("shell-%d", i)
		list = append(list, githubRepo{
			Repo:       name,
			Account:    "jkjamies-app",
			CloneURL:   fmt.Sprintf("git@github.com:jkjamies/%s.git", name),
			BaseBranch: "main",
			Off:        true,
		})
	}
	// Configured repos (IsSetUp) are not skipped even when off and unstarred.
	list = append(list, githubRepo{
		Repo:       "configured",
		Account:    "jkjamies-app",
		CloneURL:   "git@github.com:jkjamies/configured.git",
		BaseBranch: "main",
		Off:        true,
		Reviewers:  []string{"octocat"},
	})
	tokFile := filepath.Join(t.TempDir(), "jira.tok")
	if err := os.WriteFile(tokFile, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(map[string]any{
		"github": list,
		"jira": map[string]any{
			"base_url":   "https://example.atlassian.net",
			"email":      "owner@example.com",
			"token_file": tokFile,
			"projects":   []string{"APP"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(e.orchPath, body, 0o600); err != nil {
		t.Fatal(err)
	}
	// 1. In app mode, even with more than eight repositories, doctor checks all
	// of them and routeRepoConfigs includes every installed repository.
	for _, r := range e.doctor(context.Background(), filepath.Join(t.TempDir(), "work"), filepath.Join(t.TempDir(), "settings.json")) {
		if r.Name == "repos" {
			t.Fatalf("app-mode doctor skipped repos unexpectedly: %+v", r)
		}
	}
	if len(reached) != 10 {
		t.Fatalf("app-mode doctor reached %d repos; want all 10", len(reached))
	}
	if appRoute, err := e.routeRepoConfigs(); err != nil || len(appRoute) != 10 {
		t.Fatalf("app-mode routeRepoConfigs() = %d repos, %v; want all 10", len(appRoute), err)
	}

	// 2. In token mode, unstarred unconfigured shells are skipped with a warning.
	reached = nil
	writeTestAccount(t, e.appPath, "jkjamies-app", map[string]any{"auth_mode": "token", "owner": "jkjamies", "login": e.login()})
	var warn doctor.Result
	checkedConfigured := false
	for _, r := range e.doctor(context.Background(), filepath.Join(t.TempDir(), "work"), filepath.Join(t.TempDir(), "settings.json")) {
		if r.Name == "repos" {
			warn = r
		}
		if strings.HasPrefix(r.Name, "repo configured") {
			checkedConfigured = true
		}
	}
	if !checkedConfigured || !slices.Equal(reached, []string{"git@github.com:jkjamies/configured.git@main"}) {
		t.Fatalf("doctor checkedConfigured=%v, reached=%v; want only configured repo checked via fake reach", checkedConfigured, reached)
	}
	if warn.Status != doctor.Warn || !strings.Contains(warn.Detail, "skipped remote reachability on 9") {
		t.Fatalf("doctor repos warning = %+v; want warning for 9 skipped unstarred shell repos", warn)
	}
}

func TestRouteRepoConfigsFiltersTokenModeShellsAndSyncSkipsPoisonedBranches(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/user":
			json.NewEncoder(w).Encode(map[string]any{"login": "jkjamies", "id": 69278911})
		case "/user/repos":
			json.NewEncoder(w).Encode([]map[string]any{
				{"full_name": "jkjamies/Selected", "ssh_url": "git@github.com:jkjamies/Selected.git", "default_branch": "main"},
				{"full_name": "org/CoworkerRepo", "ssh_url": "git@github.com:org/CoworkerRepo.git", "default_branch": "main"},
				{"full_name": "org/Poisoned", "ssh_url": "git@github.com:org/Poisoned.git", "default_branch": "github_pat_11ABCDEF0123456789_secretbranch"},
			})
		case "/repos/jkjamies/Selected":
			json.NewEncoder(w).Encode(map[string]any{"full_name": "jkjamies/Selected", "ssh_url": "git@github.com:jkjamies/Selected.git", "default_branch": "main"})
		case "/repos/jkjamies/Selected/contents":
			json.NewEncoder(w).Encode([]map[string]string{{"name": "go.mod", "type": "file"}})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	e, s := setupEnv(t, srv.URL)
	acctPath := writeTestAccount(t, e.appPath, "jkjamies-app", map[string]any{"auth_mode": "token", "owner": "jkjamies", "api": srv.URL, "web": srv.URL, "login": e.login()})
	if err := os.WriteFile(e.orchPath, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := saveToken(t.Context(), acctPath, app.Config{API: srv.URL, Web: srv.URL}.GitHubApp(), "jkjamies", e.login(), "github_"+"pat_validtoken12345"); err != nil {
		t.Fatal(err)
	}
	if err := e.syncRepos(t.Context()); err != nil {
		t.Fatalf("syncRepos with secret-like branch in org = %v; want batch to skip poisoned entry", err)
	}
	if _, ok := e.findGitHubRepo("poisoned"); ok {
		t.Fatal("syncRepos persisted repository with secret-like default_branch")
	}
	if _, err := s.Star("selected", true); err != nil {
		t.Fatal(err)
	}
	// repoConfigs still includes coworkerrepo for adopt, while routeRepoConfigs restricts to selected.
	allCfgs, err := e.repoConfigs()
	if err != nil || len(allCfgs) != 2 {
		t.Fatalf("repoConfigs() = %+v, %v; want both selected and coworkerrepo", allCfgs, err)
	}
	routeCfgs, err := e.routeRepoConfigs()
	if err != nil || len(routeCfgs) != 1 || routeCfgs[0].Name != "selected" {
		t.Fatalf("routeRepoConfigs() = %+v, %v; want only starred selected repo", routeCfgs, err)
	}

	// Live reload: sources picks up auth_mode changes saved after startup.
	startupReg := app.Registry{
		Accounts: map[string]app.Account{"jkjamies-app": {ID: "jkjamies-app", AuthMode: app.AuthApp, ClientID: "Iv23liOld", Owner: "jkjamies", API: srv.URL, Web: srv.URL}},
		Order:    []string{"jkjamies-app"},
	}
	if _, err := e.takeIssues("selected", true); err != nil {
		t.Fatal(err)
	}
	build := sources(e.orchPath, config{}, startupReg, e.registry, e.passRepoResolver)
	if srcs, err := build(t.Context()); err != nil || len(srcs) == 0 {
		t.Fatalf("sources after switching to token mode on disk = %v, %v; want live reload to succeed", srcs, err)
	}
	// Setup's Repo form and State() also record and expose CustomBase.
	if _, err := s.Repo(page.RepoForm{Repo: "selected", Base: "develop"}); err != nil {
		t.Fatalf("s.Repo(selected, develop) = %v", err)
	}
	st := s.State()
	if !slices.ContainsFunc(st.Repos, func(r page.RepoState) bool { return r.Name == "selected" && r.CustomBase && r.Base == "develop" }) {
		t.Fatalf("s.State().Repos = %+v; want selected with CustomBase=true and Base=develop", st.Repos)
	}
	if _, err := s.Star("selected", false); err != nil {
		t.Fatal(err)
	}
	// Even after unstarring, CustomBase keeps selected in routeRepoConfigs!
	if routeCfgs, err = e.routeRepoConfigs(); err != nil || len(routeCfgs) != 1 || routeCfgs[0].Name != "selected" {
		t.Fatalf("routeRepoConfigs() with CustomBase = %+v, %v; want selected kept", routeCfgs, err)
	}
	// A broken github-app.json fails closed rather than falling back to app mode.
	goodApp, err := os.ReadFile(e.appPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(e.appPath, []byte(`{"max_rounds":`), 0o600); err != nil {
		t.Fatal(err)
	}
	if badRoute, err := e.routeRepoConfigs(); err == nil {
		t.Fatalf("routeRepoConfigs() with broken github-app.json = %+v, nil; want error", badRoute)
	}
	if err := os.WriteFile(e.appPath, goodApp, 0o600); err != nil {
		t.Fatal(err)
	}
	goodOrch, err := os.ReadFile(e.orchPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(e.orchPath, []byte(`{"github":`), 0o600); err != nil {
		t.Fatal(err)
	}
	if badRoute, err := e.routeRepoConfigs(); err == nil {
		t.Fatalf("routeRepoConfigs() with broken orchestrator.json = %+v, nil; want error", badRoute)
	}
	if err := os.WriteFile(e.orchPath, goodOrch, 0o600); err != nil {
		t.Fatal(err)
	}
	// A repository configured only via setup or protected_paths also shows in State()'s Set up view.
	err = e.editConfig(func(m map[string]json.RawMessage) error {
		var list []githubRepo
		if err := json.Unmarshal(m["github"], &list); err != nil {
			return err
		}
		for i := range list {
			if list[i].Repo == "coworkerrepo" {
				list[i].ProtectedPaths = []string{"infra/**"}
			}
		}
		b, err := json.Marshal(list)
		m["github"] = b
		return err
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	st2 := s.State()
	if !slices.ContainsFunc(st2.Repos, func(r page.RepoState) bool { return r.Name == "coworkerrepo" && r.Configured && r.SetUp() }) {
		t.Fatalf("s.State().Repos = %+v; want coworkerrepo Configured and SetUp", st2.Repos)
	}
	// repo sync fails cleanly when orchestrator.json does not exist yet.
	missingOrch := filepath.Join(t.TempDir(), "missing-orchestrator.json")
	if code, err := repoCmd([]string{"sync", "--app", e.appPath, "--orchestrator", missingOrch}); code != 1 || err == nil || !strings.Contains(err.Error(), "no orchestrator config") {
		t.Fatalf("repo sync with missing orchestrator config = %d, %v; want refusal", code, err)
	}
}

func TestTokenModeActivationInfersChecksForBareShells(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/user":
			json.NewEncoder(w).Encode(map[string]any{"login": "jkjamies", "id": 1})
		case "/repos/jkjamies/One", "/repos/jkjamies/Two", "/repos/jkjamies/Three", "/repos/jkjamies/Four", "/repos/jkjamies/Five", "/repos/jkjamies/Six":
			name := strings.TrimPrefix(r.URL.Path, "/repos/jkjamies/")
			json.NewEncoder(w).Encode(map[string]any{
				"full_name":      "jkjamies/" + name,
				"ssh_url":        "git@github.com:jkjamies/" + name + ".git",
				"default_branch": "main",
			})
		case "/repos/jkjamies/One/contents", "/repos/jkjamies/Two/contents", "/repos/jkjamies/Three/contents", "/repos/jkjamies/Four/contents", "/repos/jkjamies/Five/contents", "/repos/jkjamies/Six/contents":
			json.NewEncoder(w).Encode([]map[string]string{{"name": "go.mod", "type": "file"}})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	e, s := setupEnv(t, srv.URL)
	acctPath := writeTestAccount(t, e.appPath, "jkjamies-app", map[string]any{"auth_mode": "token", "owner": "jkjamies", "api": srv.URL, "web": srv.URL, "login": e.login()})
	if _, err := saveToken(t.Context(), acctPath, app.Config{API: srv.URL, Web: srv.URL}.GitHubApp(), "jkjamies", e.login(), "github_"+"pat_validtoken12345"); err != nil {
		t.Fatal(err)
	}
	shells := []githubRepo{
		{Repo: "one", Account: "jkjamies-app", CloneURL: "git@github.com:jkjamies/One.git", BaseBranch: "main", Off: true},
		{Repo: "two", Account: "jkjamies-app", CloneURL: "git@github.com:jkjamies/Two.git", BaseBranch: "main", Off: true},
		{Repo: "three", Account: "jkjamies-app", CloneURL: "git@github.com:jkjamies/Three.git", BaseBranch: "main", Off: true},
		{Repo: "four", Account: "jkjamies-app", CloneURL: "git@github.com:jkjamies/Four.git", BaseBranch: "main", Off: true},
		{Repo: "five", Account: "jkjamies-app", CloneURL: "git@github.com:jkjamies/Five.git", BaseBranch: "main", Off: true},
		{Repo: "six", Account: "jkjamies-app", CloneURL: "git@github.com:jkjamies/Six.git", BaseBranch: "main", Off: true},
	}
	orchJSON, err := json.Marshal(map[string]any{"github": shells})
	if err != nil || os.WriteFile(e.orchPath, orchJSON, 0o600) != nil {
		t.Fatal(err)
	}

	if _, err := s.Star("one", true); err != nil {
		t.Fatalf("s.Star(one, true) = %v", err)
	}
	if _, err := s.Repo(page.RepoForm{Repo: "two", Base: "main"}); err != nil {
		t.Fatalf("s.Repo(two, main) = %v", err)
	}
	if code, err := repoCmd(append([]string{"set", "three", "--base", "main"}, cliFlags(e)...)); code != 0 || err != nil {
		t.Fatalf("repo set three --base main = %d, %v", code, err)
	}
	if _, err := e.useCodeRabbit("four", false); err != nil {
		t.Fatalf("useCodeRabbit(four, false) = %v", err)
	}
	if _, err := s.CodeRabbitVerify("five", true); err != nil {
		t.Fatalf("s.CodeRabbitVerify(five, true) = %v", err)
	}
	if _, err := s.CodeRabbitDeep("six", false); err != nil {
		t.Fatalf("s.CodeRabbitDeep(six, false) = %v", err)
	}

	for _, name := range []string{"one", "two", "three", "four", "five", "six"} {
		g, ok := e.findGitHubRepo(name)
		if !ok || len(g.Checks) != 2 {
			t.Errorf("%s after activation = %+v (ok=%v); want 2 inferred Go checks", name, g, ok)
		}
		if (name == "two" || name == "three") && !g.CustomBase {
			t.Errorf("%s CustomBase = false; want true when base is saved", name)
		}
	}
}

func TestRepoSetAndSetupConfigureIterationAndSpendCaps(t *testing.T) {
	e, s := setupEnv(t, "")
	args := []string{
		"set", "other",
		"--max-check-fixes", "6",
		"--minor-threshold", "0",
		"--max-tokens", "12000000",
		"--max-duration", "4h",
		"--spend-tokens", "120000000",
		"--spend-reviews", "80",
	}
	if code, err := repoCmd(append(args, cliFlags(e)...)); code != 0 || err != nil {
		t.Fatalf("repo set iteration/spend caps = %d, %v", code, err)
	}
	cfg, err := e.loadRepo("other")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Budget.CheckFixes() != 6 || cfg.Budget.Minors() != 0 || cfg.Budget.Tokens() != 12_000_000 || cfg.Budget.Duration() != 4*time.Hour || cfg.Spend.Tokens() != 120_000_000 || cfg.Spend.Reviews() != 80 {
		t.Fatalf("loaded caps = budget %+v, spend %+v", cfg.Budget, cfg.Spend)
	}
	st := s.State()
	if len(st.Repos) != 2 || st.Repos[1].MaxCheckFixes != "6" || st.Repos[1].MinorThreshold != "0" || !strings.Contains(st.Repos[1].Limits, "6 check fixes · minor ≥ 0") {
		t.Fatalf("Setup state repo[1] = %+v", st.Repos)
	}
	for _, bad := range [][]string{
		{"--max-check-fixes", "11"},
		{"--minor-threshold", "11"},
		{"--max-tokens", "9999"},
		{"--max-duration", "5m"},
		{"--spend-tokens", "9999"},
		{"--spend-reviews", "201"},
	} {
		if code, err := repoCmd(append(append([]string{"set", "other"}, bad...), cliFlags(e)...)); code == 0 || err == nil {
			t.Errorf("repo set other %q = %d, %v; want error", bad, code, err)
		}
	}

	// Setup page Repo form updates and clears the overrides.
	form := page.RepoForm{
		Repo:           "other",
		Base:           "main",
		MaxCheckFixes:  "4",
		MinorThreshold: "3",
		MaxTokens:      "9000000",
		MaxDuration:    "3h30m",
		SpendTokens:    "90000000",
		SpendReviews:   "70",
	}
	if _, err := s.Repo(form); err != nil {
		t.Fatalf("s.Repo(update limits) = %v", err)
	}
	cfg, err = e.loadRepo("other")
	if err != nil || cfg.Budget.CheckFixes() != 4 || cfg.Budget.Minors() != 3 || cfg.Spend.Tokens() != 90_000_000 || cfg.Spend.Reviews() != 70 {
		t.Fatalf("after s.Repo(update): %+v, %v", cfg, err)
	}
	if _, err := s.Repo(page.RepoForm{Repo: "other", Base: "main"}); err != nil {
		t.Fatalf("s.Repo(clear limits) = %v", err)
	}
	cfg, err = e.loadRepo("other")
	if err != nil || cfg.Budget.CheckFixes() != repoconfig.DefaultCheckFixes || cfg.Budget.Minors() != repoconfig.DefaultMinorThreshold {
		t.Fatalf("after s.Repo(clear): %+v, %v", cfg, err)
	}

	for _, badForm := range []page.RepoForm{
		{Repo: "other", Base: "main", MaxCheckFixes: "11"},
		{Repo: "other", Base: "main", MinorThreshold: "11"},
		{Repo: "other", Base: "main", MaxTokens: "100"},
		{Repo: "other", Base: "main", MaxDuration: "5m"},
		{Repo: "other", Base: "main", SpendTokens: "100"},
		{Repo: "other", Base: "main", SpendReviews: "201"},
	} {
		if _, err := s.Repo(badForm); err == nil {
			t.Errorf("s.Repo(%+v) succeeded; want error", badForm)
		}
	}

	// App CLI and Setup form configure autonomous PR rounds (1..15, default 5).
	if code, err := appCmd(append([]string{"set", "--max-rounds", "12"}, cliFlags(e)...)); code != 0 || err != nil {
		t.Fatalf("app set --max-rounds 12 = %d, %v", code, err)
	}
	if ac := soleAccount(t, e); ac.MaxRounds != 12 {
		t.Fatalf("soleAccount after --max-rounds 12 = %+v", ac)
	}
	if code, err := appCmd(append([]string{"set", "--max-rounds", "16"}, cliFlags(e)...)); code == 0 || err == nil {
		t.Fatalf("app set --max-rounds 16 = %d, %v; want error", code, err)
	}
	if _, err := s.Defaults(page.DefaultsForm{MaxRounds: "14", ReviewBots: "coderabbitai[bot]"}); err != nil {
		t.Fatalf("s.Defaults(MaxRounds=14) = %v", err)
	}
	if s.State().Defaults.MaxRounds != "14" {
		t.Fatalf("State().Defaults.MaxRounds = %q, want 14", s.State().Defaults.MaxRounds)
	}
	if _, err := s.Defaults(page.DefaultsForm{MaxRounds: "", ReviewBots: "coderabbitai[bot]"}); err != nil {
		t.Fatalf("s.Defaults(clear MaxRounds) = %v", err)
	}
	if b, err := os.ReadFile(e.appPath); err != nil || strings.Contains(string(b), "max_rounds") {
		t.Fatalf("GitHub defaults after clearing MaxRounds = %s, %v", b, err)
	}
	if ac := soleAccount(t, e); ac.MaxRounds != app.DefaultMaxRounds {
		t.Fatalf("soleAccount after clearing MaxRounds = %+v", ac)
	}
	if _, err := s.Defaults(page.DefaultsForm{MaxRounds: "16"}); err == nil {
		t.Fatal("s.Defaults(MaxRounds=16) succeeded; want error")
	}
}

func TestPlanSyncItemsDeduplicatesFiltersAndNamesCollidingRepos(t *testing.T) {
	secretBranch := "gh" + "p_" + strings.Repeat("a", 36)
	installed := []app.InstalledRepo{
		{FullName: "org-b/Service", CloneURL: "git@github.com:org-b/Service.git", DefaultBranch: "main"},
		{FullName: "org-a/Service", CloneURL: "git@github.com:org-a/Service.git", DefaultBranch: "main"},
		{FullName: "org-a/Archived", CloneURL: "git@github.com:org-a/Archived.git", DefaultBranch: "main", Archived: true},
		{FullName: "org-a/NoBranch", CloneURL: "git@github.com:org-a/NoBranch.git"},
		{FullName: "org-a/Done", CloneURL: "git@github.com:org-a/Done.git", DefaultBranch: "main"},
		{FullName: "org-a/Poisoned", CloneURL: "git@github.com:org-a/Poisoned.git", DefaultBranch: secretBranch},
		{FullName: "org-a/Unique", CloneURL: "git@github.com:org-a/Unique.git", DefaultBranch: "main"},
	}
	existing := []githubRepo{
		{Repo: "done", Account: "alice-token", FullName: "org-a/Done", CloneURL: "git@github.com:org-a/Done.git", BaseBranch: "main"},
	}
	discovered := map[string]*discoveredRepo{}
	addDiscoveredRepos(discovered, "alice-token", true, installed)
	items, _ := planMultiSyncItems(discovered, existing, true)
	var names []string
	for _, it := range items {
		names = append(names, it.name)
	}
	want := []string{"org-a-service", "unique", "org-b-service"}
	if !slices.Equal(names, want) {
		t.Fatalf("planMultiSyncItems(tokenAuth=true) names = %v, want %v", names, want)
	}
	// Incomplete scan defers new single-account bindings while preserving existing ones.
	partialItems, partialRep := planMultiSyncItems(discovered, existing, false)
	if len(partialItems) != 0 || partialRep.Deferred != 3 {
		t.Fatalf("planMultiSyncItems(completeScan=false) = %+v, %+v; want 0 items and 3 deferred", partialItems, partialRep)
	}
	// App mode allows empty default branch because ResolveInstalled fetches it.
	appDiscovered := map[string]*discoveredRepo{}
	addDiscoveredRepos(appDiscovered, "alice-app", false, []app.InstalledRepo{
		{FullName: "org-a/NoBranch", CloneURL: "git@github.com:org-a/NoBranch.git"},
	})
	appItems, _ := planMultiSyncItems(appDiscovered, nil, true)
	if len(appItems) != 1 || appItems[0].name != "nobranch" {
		t.Fatalf("planMultiSyncItems(tokenAuth=false) = %+v, want [nobranch]", appItems)
	}
}

func TestApplySyncedRepoAndFormatInferSummary(t *testing.T) {
	cfg := repoconfig.Config{Account: "alice-app", FullName: "jkjamies/Demo", CloneURL: "git@github.com:jkjamies/Demo.git", BaseBranch: "main"}
	it := syncPending{name: "demo", account: "alice-app"}
	list, changed := applySyncedRepo(nil, it, cfg)
	if !changed || len(list) != 1 || !list[0].Off || list[0].BaseBranch != "main" || list[0].Account != "alice-app" {
		t.Fatalf("applySyncedRepo(new) = %+v, %v", list, changed)
	}
	// Already-complete bound entry is left unchanged.
	list, changed = applySyncedRepo(list, it, repoconfig.Config{Account: "alice-app", FullName: "jkjamies/Demo", CloneURL: "git@github.com:jkjamies/Demo.git", BaseBranch: "dev"})
	if changed || list[0].BaseBranch != "main" {
		t.Fatalf("applySyncedRepo(complete) = %+v, %v", list, changed)
	}
	// Incomplete entry gets its shell filled.
	partial := []githubRepo{{Repo: "demo", Starred: true}}
	partial, changed = applySyncedRepo(partial, it, cfg)
	if !changed || !partial[0].Starred || partial[0].CloneURL != cfg.CloneURL || partial[0].Account != "alice-app" {
		t.Fatalf("applySyncedRepo(partial) = %+v, %v", partial, changed)
	}

	if got := formatInferSummary("demo", repoconfig.Config{Checks: []repoconfig.Check{{Name: "test"}, {Name: "lint"}}}); got != "Inferred demo's toolchain (test, lint)." {
		t.Errorf("formatInferSummary(checks) = %q", got)
	}
	if got := formatInferSummary("demo", repoconfig.Config{Setup: []repoconfig.Command{{"npm", "ci"}}}); got != "Inferred demo's setup; no checks found at its root." {
		t.Errorf("formatInferSummary(setup) = %q", got)
	}
	if got := formatInferSummary("demo", repoconfig.Config{}); got != "Inferred demo's toolchain: no checks found at its root." {
		t.Errorf("formatInferSummary(empty) = %q", got)
	}
}

func TestRepoSetCloneURLReplacesStaleFullNameAndIdentity(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/jkjamies/OldRepo":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"full_name":      "jkjamies/OldRepo",
				"clone_url":      "https://github.com/jkjamies/OldRepo.git",
				"ssh_url":        "git@github.com:jkjamies/OldRepo.git",
				"default_branch": "main",
			})
		case "/repos/jkjamies/NewRepo":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"full_name":      "jkjamies/NewRepo",
				"clone_url":      "https://github.com/jkjamies/NewRepo.git",
				"ssh_url":        "git@github.com:jkjamies/NewRepo.git",
				"default_branch": "trunk",
			})
		case "/repos/jkjamies/NewRepo/contents":
			_ = json.NewEncoder(w).Encode([]map[string]any{{"name": "go.mod", "type": "file"}})
		case "/repos/jkjamies/OldRepo/contents":
			_ = json.NewEncoder(w).Encode([]map[string]any{{"name": "Makefile", "type": "file"}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	e, _ := setupEnv(t, srv.URL)
	saveLogin(t, e, "jkjamies")
	orch := `{"github":[{"repo":"demo","account":"jkjamies-app","full_name":"jkjamies/OldRepo","off":true,"clone_url":"https://github.com/jkjamies/OldRepo.git","base_branch":"main"}]}`
	if err := os.WriteFile(e.orchPath, []byte(orch), 0o600); err != nil {
		t.Fatal(err)
	}

	if code, err := repoCmd(append([]string{"set", "demo", "--clone-url", "https://github.com/jkjamies/NewRepo.git"}, cliFlags(e)...)); code != 0 || err != nil {
		t.Fatalf("repo set demo --clone-url NewRepo = %d, %v", code, err)
	}
	got, ok := e.findGitHubRepo("demo")
	if !ok {
		t.Fatal("demo missing from orchestrator.json")
	}
	if got.FullName != "jkjamies/NewRepo" || got.CloneURL != "https://github.com/jkjamies/NewRepo.git" || got.BaseBranch != "trunk" {
		t.Fatalf("demo after --clone-url = %+v, want full_name=jkjamies/NewRepo clone_url=NewRepo base_branch=trunk", got)
	}
	if len(got.Checks) != 2 || got.Checks[1].Command[1] != "test" {
		t.Fatalf("demo checks after --clone-url = %+v, want inferred Go checks from NewRepo", got.Checks)
	}

	// Switching transport protocol on the same repository preserves its identity and base branch.
	if code, err := repoCmd(append([]string{"set", "demo", "--clone-url", "git@github.com:jkjamies/NewRepo.git"}, cliFlags(e)...)); code != 0 || err != nil {
		t.Fatalf("repo set demo --clone-url SSH = %d, %v", code, err)
	}
	got, _ = e.findGitHubRepo("demo")
	if got.FullName != "jkjamies/NewRepo" || got.CloneURL != "git@github.com:jkjamies/NewRepo.git" || got.BaseBranch != "trunk" {
		t.Fatalf("demo after SSH switch = %+v", got)
	}
}

func TestRepoSetCloneURLEnterprisePreservesBaseOnTransportChange(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/acme/svc":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"full_name":      "acme/svc",
				"clone_url":      "https://ghe.example.com/acme/svc.git",
				"ssh_url":        "git@ghe.example.com:acme/svc.git",
				"default_branch": "main",
			})
		case "/repos/acme/other":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"full_name":      "acme/other",
				"clone_url":      "https://ghe.example.com/acme/other.git",
				"ssh_url":        "git@ghe.example.com:acme/other.git",
				"default_branch": "trunk",
			})
		case "/repos/acme/svc/contents", "/repos/acme/other/contents":
			_ = json.NewEncoder(w).Encode([]map[string]any{{"name": "go.mod", "type": "file"}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	e, _ := setupEnv(t, srv.URL)
	loginPath := soleAccount(t, e).LoginPath()
	acctBytes, err := json.Marshal(map[string]any{
		"id":        "jkjamies-app",
		"client_id": "Iv1.test",
		"owner":     "jkjamies",
		"login":     loginPath,
		"api":       srv.URL,
		"web":       "https://ghe.example.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(app.AccountPath(e.appPath, "jkjamies-app"), acctBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	saveLogin(t, e, "jkjamies")

	orch := `{"github":[{"repo":"demo","account":"jkjamies-app","full_name":"acme/svc","off":true,"clone_url":"https://ghe.example.com/acme/svc.git","base_branch":"release"}]}`
	if err := os.WriteFile(e.orchPath, []byte(orch), 0o600); err != nil {
		t.Fatal(err)
	}

	// Switching from enterprise HTTPS to enterprise SSH on the same repo preserves the non-custom base branch.
	if code, err := repoCmd(append([]string{"set", "demo", "--clone-url", "git@ghe.example.com:acme/svc.git"}, cliFlags(e)...)); code != 0 || err != nil {
		t.Fatalf("repo set demo --clone-url enterprise SSH = %d, %v", code, err)
	}
	got, ok := e.findGitHubRepo("demo")
	if !ok {
		t.Fatal("demo missing from orchestrator.json")
	}
	if got.FullName != "acme/svc" || got.CloneURL != "git@ghe.example.com:acme/svc.git" || got.BaseBranch != "release" {
		t.Fatalf("demo after enterprise SSH switch = %+v, want full_name=acme/svc clone_url=git@ghe.example.com:acme/svc.git base_branch=release", got)
	}

	// Switching back from enterprise SSH to HTTPS preserves the base branch as well.
	if code, err := repoCmd(append([]string{"set", "demo", "--clone-url", "https://ghe.example.com/acme/svc.git"}, cliFlags(e)...)); code != 0 || err != nil {
		t.Fatalf("repo set demo --clone-url enterprise HTTPS = %d, %v", code, err)
	}
	got, _ = e.findGitHubRepo("demo")
	if got.FullName != "acme/svc" || got.CloneURL != "https://ghe.example.com/acme/svc.git" || got.BaseBranch != "release" {
		t.Fatalf("demo after enterprise HTTPS switch = %+v, want base_branch=release", got)
	}

	// Changing only the default HTTPS port (:443) preserves the non-custom base branch.
	if code, err := repoCmd(append([]string{"set", "demo", "--clone-url", "https://ghe.example.com:443/acme/svc.git"}, cliFlags(e)...)); code != 0 || err != nil {
		t.Fatalf("repo set demo --clone-url enterprise HTTPS:443 = %d, %v", code, err)
	}
	got, _ = e.findGitHubRepo("demo")
	if got.FullName != "acme/svc" || got.CloneURL != "https://ghe.example.com:443/acme/svc.git" || got.BaseBranch != "release" {
		t.Fatalf("demo after default-port HTTPS switch = %+v, want base_branch=release", got)
	}

	// Changing to a different repository on the same enterprise host clears the non-custom base branch.
	if code, err := repoCmd(append([]string{"set", "demo", "--clone-url", "https://ghe.example.com/acme/other.git"}, cliFlags(e)...)); code != 0 || err != nil {
		t.Fatalf("repo set demo --clone-url enterprise other = %d, %v", code, err)
	}
	got, _ = e.findGitHubRepo("demo")
	if got.FullName != "acme/other" || got.CloneURL != "https://ghe.example.com/acme/other.git" || got.BaseBranch != "trunk" {
		t.Fatalf("demo after enterprise repo change = %+v, want full_name=acme/other base_branch=trunk", got)
	}

	// Cross-host and nondefault-port switches with the same OWNER/REPO are not the same repository.
	if sameCloneRepo("acme/svc", "https://github.com/acme/svc.git", "https://ghe.example.com/acme/svc.git", "https://ghe.example.com") {
		t.Fatal("sameCloneRepo treated github.com and ghe.example.com HTTPS URLs as the same repository")
	}
	if sameCloneRepo("acme/svc", "git@github.com:acme/svc.git", "https://ghe.example.com/acme/svc.git", "https://ghe.example.com") {
		t.Fatal("sameCloneRepo treated github.com SSH and ghe.example.com HTTPS URLs as the same repository")
	}
	if sameCloneRepo("acme/svc", "https://ghe.example.com/acme/svc.git", "https://ghe.example.com:8443/acme/svc.git", "https://ghe.example.com") {
		t.Fatal("sameCloneRepo treated nondefault port :8443 as the same repository")
	}
}

func TestRepoSetResolvesCloneURLAcrossOrigins(t *testing.T) {
	gheSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/acme/svc":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"full_name":      "acme/svc",
				"clone_url":      "https://ghe.example.com/acme/svc.git",
				"default_branch": "develop",
			})
		case "/repos/acme/svc/contents":
			_ = json.NewEncoder(w).Encode([]map[string]any{{"name": "go.mod", "type": "file"}})
		case "/user/installations":
			_ = json.NewEncoder(w).Encode(map[string]any{"installations": []any{}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer gheSrv.Close()

	e, _ := setupEnv(t, gheSrv.URL)
	loginDir := filepath.Dir(soleAccount(t, e).LoginPath())
	writeAcct := func(id, owner, api, web string) {
		t.Helper()
		lp := filepath.Join(loginDir, "github-user-"+id+".json")
		acctBytes, err := json.Marshal(map[string]any{
			"id":        id,
			"client_id": "Iv1.test",
			"owner":     owner,
			"login":     lp,
			"api":       api,
			"web":       web,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(app.AccountPath(e.appPath, id), acctBytes, 0o600); err != nil {
			t.Fatal(err)
		}
		tok := githubauth.Tokens{
			Login:          owner,
			ID:             1,
			Access:         "tok",
			AccessExpires:  time.Now().Add(8 * time.Hour),
			Refresh:        "ref",
			RefreshExpires: time.Now().Add(180 * 24 * time.Hour),
		}
		if err := (githubauth.Store{Path: lp}).Save(tok); err != nil {
			t.Fatal(err)
		}
	}
	writeAcct("personal", "jkjamies", gheSrv.URL, "")
	writeAcct("work-ghe", "jkjamies", gheSrv.URL, "https://ghe.example.com")
	writeAcct("work-ghe-2", "jkjamies", gheSrv.URL, "https://ghe.example.com")

	// 1. Ambiguous shell with github.com clone_url bound to work-ghe resolves the enterprise clone_url and branch.
	orch := `{"github":[{"repo":"svc","full_name":"acme/svc","ambiguous":true,"off":true,"clone_url":"https://github.com/acme/svc.git","base_branch":"main"}]}`
	if err := os.WriteFile(e.orchPath, []byte(orch), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, err := repoCmd(append([]string{"set", "svc", "--account", "work-ghe"}, cliFlags(e)...)); code != 0 || err != nil {
		t.Fatalf("repo set svc --account work-ghe = %d, %v", code, err)
	}
	got, ok := e.findGitHubRepo("svc")
	if !ok || got.Account != "work-ghe" || got.Ambiguous || got.CloneURL != "https://ghe.example.com/acme/svc.git" || got.BaseBranch != "develop" {
		t.Fatalf("svc after cross-origin bind = %+v (ok=%v), want work-ghe https://ghe.example.com/acme/svc.git develop", got, ok)
	}

	// 2. Switching to another account on the same enterprise origin preserves existing clone_url and custom base.
	orch = `{"github":[{"repo":"svc","account":"work-ghe","full_name":"acme/svc","off":true,"clone_url":"https://ghe.example.com:443/acme/svc.git","base_branch":"release"}]}`
	if err := os.WriteFile(e.orchPath, []byte(orch), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, err := repoCmd(append([]string{"set", "svc", "--account", "work-ghe-2"}, cliFlags(e)...)); code != 0 || err != nil {
		t.Fatalf("repo set svc --account work-ghe-2 (same origin) = %d, %v", code, err)
	}
	got, _ = e.findGitHubRepo("svc")
	if got.Account != "work-ghe-2" || got.CloneURL != "https://ghe.example.com:443/acme/svc.git" || got.BaseBranch != "release" {
		t.Fatalf("svc after same-origin account switch = %+v, want preserved clone_url and base_branch", got)
	}

	// 3. Explicit SSH clone_url override is preserved when switching accounts.
	orch = `{"github":[{"repo":"svc","account":"personal","full_name":"acme/svc","off":true,"clone_url":"git@ghe.example.com:acme/svc.git","base_branch":"release"}]}`
	if err := os.WriteFile(e.orchPath, []byte(orch), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, err := repoCmd(append([]string{"set", "svc", "--account", "work-ghe"}, cliFlags(e)...)); code != 0 || err != nil {
		t.Fatalf("repo set svc --account work-ghe (SSH override) = %d, %v", code, err)
	}
	got, _ = e.findGitHubRepo("svc")
	if got.Account != "work-ghe" || got.CloneURL != "git@ghe.example.com:acme/svc.git" || got.BaseBranch != "release" {
		t.Fatalf("svc after SSH account switch = %+v, want preserved SSH clone_url", got)
	}

	// 4. When the selected account cannot resolve the repository, require an explicit --clone-url before saving.
	orch = `{"github":[{"repo":"missing","full_name":"acme/missing","ambiguous":true,"off":true,"clone_url":"https://github.com/acme/missing.git","base_branch":"main"}]}`
	if err := os.WriteFile(e.orchPath, []byte(orch), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, err := repoCmd(append([]string{"set", "missing", "--account", "work-ghe"}, cliFlags(e)...)); code == 0 || err == nil || !strings.Contains(err.Error(), "--clone-url") {
		t.Fatalf("repo set missing --account work-ghe = %d, %v; want error requiring --clone-url", code, err)
	}
	got, _ = e.findGitHubRepo("missing")
	if got.Account != "" || !got.Ambiguous || got.CloneURL != "https://github.com/acme/missing.git" {
		t.Fatalf("missing modified after failed cross-origin bind: %+v", got)
	}

	// 5. Reapplying the same SSH-alias --clone-url preserves FullName instead of clearing it,
	//    while changing --clone-url to another repository clears stale FullName and non-custom BaseBranch.
	orch = `{"github":[{"repo":"alias","account":"work-ghe","full_name":"acme/other","off":true,"clone_url":"git@work-alias:acme/other.git","base_branch":"release"}]}`
	if err := os.WriteFile(e.orchPath, []byte(orch), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, err := repoCmd(append([]string{"set", "alias", "--clone-url", "git@work-alias:acme/other.git"}, cliFlags(e)...)); code != 0 || err != nil {
		t.Fatalf("repo set alias --clone-url unchanged SSH alias = %d, %v", code, err)
	}
	got, _ = e.findGitHubRepo("alias")
	if got.FullName != "acme/other" || got.CloneURL != "git@work-alias:acme/other.git" || got.BaseBranch != "release" {
		t.Fatalf("alias after unchanged SSH-alias --clone-url = %+v, want full_name=acme/other clone_url=git@work-alias:acme/other.git base_branch=release", got)
	}
	if code, err := repoCmd(append([]string{"set", "alias", "--clone-url", "https://ghe.example.com/acme/svc.git"}, cliFlags(e)...)); code != 0 || err != nil {
		t.Fatalf("repo set alias --clone-url acme/svc = %d, %v", code, err)
	}
	got, _ = e.findGitHubRepo("alias")
	if got.FullName != "acme/svc" || got.CloneURL != "https://ghe.example.com/acme/svc.git" || got.BaseBranch != "develop" {
		t.Fatalf("alias after repo change = %+v, want full_name=acme/svc clone_url=https://ghe.example.com/acme/svc.git base_branch=develop", got)
	}
}
