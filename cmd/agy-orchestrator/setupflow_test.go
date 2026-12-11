package main

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/jkjamies/agy-sdlc/internal/platform/app"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
)

// sameJSON fails t unless the file at path holds the JSON want does.
func sameJSON(t *testing.T, path, want string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var got, w any
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatalf("%s isn't JSON: %v\n%s", path, err, b)
	}
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatalf("the want for %s isn't JSON: %v", path, err)
	}
	if !reflect.DeepEqual(got, w) {
		t.Errorf("%s =\n%s\nwant the JSON of\n%s", path, b, want)
	}
}

func TestSetupFromNothingThroughTheCLIWritesEveryFileServeReads(t *testing.T) {
	// From an empty home, the runbook's commands alone set the machine up:
	// a file left for a person to write would fail this, as would one that
	// serve doesn't take.
	home := t.TempDir()
	t.Setenv("HOME", home)
	srv := fakeRepos(t, map[string][]string{"jkjamies/KodalityWasm": {"package.json", "package-lock.json", "AGENTS.md", "src"}},
		map[string]string{"jkjamies/KodalityWasm": `{"scripts": {"check": "astro check", "build": "astro build", "test": "vitest", "dev": "astro dev"}}`})
	run := func(cmd func([]string) (int, error), args ...string) {
		t.Helper()
		if code, err := cmd(args); code != 0 || err != nil {
			t.Fatalf("%q = %d, %v", args, code, err)
		}
	}
	root := filepath.Join(home, ".agy-sdlc")
	run(initCmd, "--client-id", "Iv23liTEST", "--owner", "jkjamies")
	// The fake stands in for github.com, which a real account config leaves out.
	appPath := filepath.Join(root, "github-app.json")
	acctPath := app.AccountPath(appPath, "jkjamies-app")
	var ac map[string]any
	if b, err := os.ReadFile(acctPath); err != nil || json.Unmarshal(b, &ac) != nil {
		t.Fatalf("the account config: %v", err)
	}
	ac["api"], ac["web"] = srv.URL, srv.URL
	if b, err := json.Marshal(ac); err != nil || os.WriteFile(acctPath, b, 0o600) != nil {
		t.Fatal(err)
	}
	_, e := newFlags("setup")
	saveLogin(t, e, "jkjamies") // what agy-orchestrator login saves
	run(repoCmd, "issues", "kodalitywasm", "on")

	sameJSON(t, appPath, `{"review_bots": ["coderabbitai[bot]"]}`)
	sameJSON(t, acctPath, `{"id": "jkjamies-app", "client_id": "Iv23liTEST", "owner": "jkjamies", "api": "`+srv.URL+`", "web": "`+srv.URL+`"}`)
	sameJSON(t, filepath.Join(root, "orchestrator.json"),
		`{"github": [{"repo": "kodalitywasm", "account": "jkjamies-app", "full_name": "jkjamies/KodalityWasm", "clone_url": "https://github.com/jkjamies/KodalityWasm.git", "base_branch": "trunk", "setup": [["npm", "ci"]], "checks": [{"name": "check", "command": ["npm", "run", "check"]}, {"name": "test", "command": ["npm", "run", "test"]}, {"name": "build", "command": ["npm", "run", "build"]}]}]}`)

	// serve takes every one, as written, and resolves the repository from the App installation.
	if reg, err := app.LoadRegistry(appPath); err != nil || len(reg.Order) != 1 {
		t.Errorf("the registry: %+v, %v", reg, err)
	}
	if _, err := loadConfig(filepath.Join(root, "orchestrator.json")); err != nil {
		t.Errorf("the orchestrator config: %v", err)
	}
	cfg, err := e.loadRepo("kodalitywasm")
	if err != nil {
		t.Fatalf("the repo config: %v", err)
	}
	wantCfg := repoconfig.Config{
		Name:       "kodalitywasm",
		Account:    "jkjamies-app",
		FullName:   "jkjamies/KodalityWasm",
		CloneURL:   "https://github.com/jkjamies/KodalityWasm.git",
		BaseBranch: "trunk",
		Setup:      []repoconfig.Command{{"npm", "ci"}},
		Checks: []repoconfig.Check{
			{Name: "check", Command: repoconfig.Command{"npm", "run", "check"}},
			{Name: "test", Command: repoconfig.Command{"npm", "run", "test"}},
			{Name: "build", Command: repoconfig.Command{"npm", "run", "build"}},
		},
		InstructionFiles:   repoconfig.DefaultInstructionFiles,
		ProtectedPaths:     repoconfig.DefaultProtectedPaths,
		BlockingSeverities: repoconfig.DefaultBlockingSeverities,
	}
	if !reflect.DeepEqual(cfg, wantCfg) {
		t.Errorf("resolved repo config = %+v; want %+v", cfg, wantCfg)
	}
	// They are all the files setup made, each readable by its owner alone.
	var files []string
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		files = append(files, rel)
		if info, err := d.Info(); err != nil || info.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v, %v; want it readable by its owner alone", rel, info, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(files)
	if want := []string{"accounts/jkjamies-app.json", "github-app.json", "orchestrator.json", "secrets/github-user-jkjamies-app.json"}; !reflect.DeepEqual(files, want) {
		t.Errorf("setup made %q; want %q", files, want)
	}
}
