package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

// stdout is what f prints.
func stdout(t *testing.T, f func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	was := os.Stdout
	os.Stdout = w
	f()
	os.Stdout = was
	w.Close()
	b, _ := io.ReadAll(r)
	return string(b)
}

func TestTheExitCodeSaysTheOutcome(t *testing.T) {
	for o, want := range map[task.Outcome]int{task.ReadyForPR: 0, task.NeedsHuman: 2, task.Unreviewed: 3, task.Failed: 1, "something else": 1} {
		if got := exitCode(o); got != want {
			t.Errorf("exitCode(%s) = %d, want %d", o, got, want)
		}
	}
}

func TestAReportSaysWhatTheRunDidAndWhereItsResultIs(t *testing.T) {
	l := layout.Layout{State: "/state"}
	out := stdout(t, func() {
		report(task.Result{TaskID: "kw-1", Outcome: task.NeedsHuman, Reason: "the checks \x1b[31mfailed", Model: &task.Model{ID: "gemini-3.8-flash-high\x1b[0m"},
			Rounds: make([]task.Round, 2), ReviewsUsed: 1, TotalTokens: 1234}, l)
		report(task.Result{TaskID: "kw-2", Outcome: task.Failed}, l)
	})
	for _, want := range []string{"kw-1: needs_human (the checks [31mfailed)", "rounds 2 on gemini-3.8-flash-high[0m, reviews 1, tokens 1234",
		"result: " + filepath.Join(l.For("kw-1").Out, "result.json"), "rounds 0 on a model agy didn't name"} {
		if !strings.Contains(out, want) {
			t.Errorf("report printed %q; want %q", out, want)
		}
	}
	if strings.Contains(out, "\x1b") {
		t.Errorf("a reason's escape reached the terminal: %q", out)
	}
}

func TestPublishAndResolveReadTheWorkersResultsWhereTheyAre(t *testing.T) {
	l := layout.Layout{State: "/own"}
	e := &env{}
	d, err := e.dirs(l)
	if err != nil || d.Outputs.State != "/own" || d.Own != "/own" {
		t.Fatalf("dirs() on one state root = %+v, %v", d, err)
	}
	e.outputs = "rel/outputs"
	d, err = e.dirs(l)
	if abs, _ := filepath.Abs("rel/outputs"); err != nil || d.Outputs.State != abs || d.Own != "/own" {
		t.Fatalf("dirs() with --outputs = %+v, %v", d, err)
	}
}

func TestATaskComesWithItsRepoConfig(t *testing.T) {
	e := &env{}
	if _, _, err := e.loadTask(""); err == nil || !strings.Contains(err.Error(), "--task is required") {
		t.Errorf("loadTask(\"\") = %v", err)
	}
	if _, _, err := e.loadTask(filepath.Join(t.TempDir(), "missing.json")); err == nil {
		t.Error("a missing task file was taken")
	}
	taskFile := filepath.Join(t.TempDir(), "task.json")
	body := `{"id": "kw-1", "kind": "new", "repo": "demo", "base_ref": "main",
		"ticket": {"source": "manual", "key": "KW-1", "title": "Do it", "body": "Do it."}, "budget": {"agent_timeout": "10m"}}`
	if err := os.WriteFile(taskFile, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.loadTask(taskFile); err == nil {
		t.Error("a task whose repo has no config was taken")
	}
	withCfg := `{"id": "kw-1", "kind": "new", "repo": "demo", "base_ref": "main",
		"repo_config": {"name": "demo", "clone_url": "git@github.com:o/demo.git", "base_branch": "main", "checks": [{"name": "t", "command": ["true"]}]},
		"ticket": {"source": "manual", "key": "KW-1", "title": "Do it", "body": "Do it."}, "budget": {"agent_timeout": "10m"}}`
	if err := os.WriteFile(taskFile, []byte(withCfg), 0o600); err != nil {
		t.Fatal(err)
	}
	if tk, c, err := e.loadTask(taskFile); err != nil || tk.ID != "kw-1" || c.Name != "demo" {
		t.Errorf("loadTask() = %+v, %+v, %v", tk, c, err)
	}
}

func TestEachCommandSaysWhatItNeeds(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	for name, c := range map[string]struct {
		cmd  func([]string) (int, error)
		args []string
		want string
	}{
		"run without a task":       {runCmd, []string{"--shared-user"}, "--task is required"},
		"run with unknown flag":    {runCmd, []string{"--nope"}, "-nope"},
		"serve with unknown flag":  {serveCmd, []string{"--nope"}, "-nope"},
		"publish without a task":   {publishCmd, nil, "--task is required"},
		"resolve without a repo":   {resolveCmd, []string{"--pr", "3"}, "--repo and --pr are required"},
		"resolve without a number": {resolveCmd, []string{"--repo", "demo"}, "--repo and --pr are required"},
		"resolve with no app":      {resolveCmd, []string{"--repo", "demo", "--pr", "3"}, "github-app.json"},
		"resolve with bad flag":    {resolveCmd, []string{"--nope"}, "-nope"},
		"a flag there isn't":       {publishCmd, []string{"--nope"}, "-nope"},
	} {
		if code, err := c.cmd(c.args); code != 1 || err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s = %d, %v; want a refusal saying %q", name, code, err, c.want)
		}
	}

	taskFile := filepath.Join(home, "task.json")
	withCfg := `{"id": "kw-1", "kind": "new", "repo": "demo", "base_ref": "main",
		"repo_config": {"name": "demo", "clone_url": "git@github.com:o/demo.git", "base_branch": "main", "checks": [{"name": "t", "command": ["true"]}]},
		"ticket": {"source": "manual", "key": "KW-1", "title": "Do it", "body": "Do it."}, "budget": {"agent_timeout": "10m"}}`
	if err := os.WriteFile(taskFile, []byte(withCfg), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, err := publishCmd([]string{"--task", taskFile, "--app", filepath.Join(home, "missing-app.json")}); code != 1 || err == nil {
		t.Fatalf("publishCmd(missing app) = %d, %v; want error", code, err)
	}
	e := &env{workRoot: filepath.Join(home, "work"), stateRoot: filepath.Join(home, "state"), appPath: filepath.Join(home, "app.json"), ownerLogin: filepath.Join(home, "login.json"), keepCheckout: true}
	ly, err := e.layout()
	if err != nil || !ly.KeepCheckout {
		t.Fatalf("layout() = %+v, %v", ly, err)
	}
	if secrets := e.cliOptions().Secrets(); len(secrets) == 0 {
		t.Fatal("cliOptions().Secrets() returned empty slice")
	}
}
