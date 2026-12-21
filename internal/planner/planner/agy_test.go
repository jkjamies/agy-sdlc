package planner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/agy"
	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/jkjamies/agy-sdlc/internal/platform/gitx"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/lock"
	"github.com/jkjamies/agy-sdlc/internal/platform/proc"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

func gitEnv() []string {
	return proc.CleanEnv("GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0", "GIT_ALLOW_PROTOCOL=file")
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...)
	proc.Group(cmd, 5*time.Second)
	cmd.Dir = dir
	cmd.Env = gitEnv()
	out, err := cmd.CombinedOutput()
	proc.KillGroup(cmd)
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
}

func runGitOutput(t *testing.T, dir string, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", args...)
	proc.Group(cmd, 5*time.Second)
	cmd.Dir = dir
	cmd.Env = gitEnv()
	out, err := cmd.Output()
	proc.KillGroup(cmd)
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return strings.TrimSpace(string(out))
}

func makeRemoteRepo(t *testing.T) (remote, upstream string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git on PATH")
	}
	remote = filepath.Join(t.TempDir(), "remote.git")
	runGit(t, t.TempDir(), "init", "-q", "--bare", "-b", "main", remote)
	upstream = t.TempDir()
	runGit(t, upstream, "init", "-q", "-b", "main")
	runGit(t, upstream, "remote", "add", "origin", "file://"+remote)
	if err := os.WriteFile(filepath.Join(upstream, "AGENTS.md"), []byte("# Rules\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(upstream, "main.go"), []byte("package main\n// v1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGit(t, upstream, "add", "-A")
	runGit(t, upstream, "commit", "-q", "-m", "v1")
	runGit(t, upstream, "push", "-q", "origin", "main")
	return remote, upstream
}

func TestAgyChecksOutAndUpdatesTheRepoForTriageAndPlanning(t *testing.T) {
	t.Parallel()
	remote, upstream := makeRemoteRepo(t)
	root := t.TempDir()
	ly, err := layout.New(filepath.Join(root, "work"), filepath.Join(root, "state"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := repoconfig.Config{
		Name:             "demo",
		CloneURL:         "file://" + remote,
		BaseBranch:       "main",
		Model:            "gemini-3.8-flash-medium",
		InstructionFiles: []string{"AGENTS.md", "MISSING.md", "../outside.md"},
	}
	var seenFiles, seenPrompts, seenModels []string
	planner := &Agy{
		Layout:  ly,
		Sandbox: true,
		Repos:   func(name string) (repoconfig.Config, error) { return cfg, nil },
		Model: func(in Input, repo repoconfig.Config) (string, error) {
			return "gemini-4-argon", nil
		},
		Run: func(_ context.Context, dir, prompt, model, schemaPath string, _ time.Duration, sandbox bool) (agy.Run, error) {
			if !sandbox {
				t.Error("expected sandbox=true")
			}
			b, err := os.ReadFile(filepath.Join(dir, "main.go"))
			if err != nil {
				t.Fatal(err)
			}
			seenFiles = append(seenFiles, string(b))
			seenPrompts = append(seenPrompts, prompt)
			seenModels = append(seenModels, model)
			schema, err := os.ReadFile(schemaPath)
			if err != nil {
				t.Fatal(err)
			}
			out := `{"plan":"1. Edit main.go\n2. Run go test ./...","questions":["Should --verbose log to stderr? (Recommended: stderr)","   "]}`
			if strings.Contains(string(schema), `"workable"`) {
				out = `{"workable":true,"kind":"feature","risk":"low","reason":"clear scope"}`
			}
			body := fmt.Sprintf(`{"conversation_id":"c-1","status":"SUCCESS","structured_output":%s}`, out)
			return agy.Parse(agy.Run{Stdout: []byte(body)}), nil
		},
	}

	rec := Input{
		ID:    "KW-12",
		Key:   "KW-12",
		Repo:  "demo",
		Title: "Add flag",
		Body:  "Support --verbose.",
	}
	tr, err := planner.Triage(context.Background(), rec)
	if err != nil {
		t.Fatalf("Triage() = %v", err)
	}
	if !tr.Workable || tr.Kind != "feature" || tr.Risk != "low" {
		t.Fatalf("Triage() = %+v", tr)
	}
	rec.Kind, rec.Risk = tr.Kind, tr.Risk

	// Advance main on the remote before planning: Plan must update the
	// cached bare copy and check out the new commit.
	if err := os.WriteFile(filepath.Join(upstream, "main.go"), []byte("package main\n// v2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGit(t, upstream, "add", "main.go")
	runGit(t, upstream, "commit", "-q", "-m", "v2")
	runGit(t, upstream, "push", "-q", "origin", "main")

	plan, questions, err := planner.GrillPlan(context.Background(), rec)
	if err != nil {
		t.Fatalf("GrillPlan() = %v", err)
	}
	if !strings.Contains(plan, "1. Edit main.go") || len(questions) != 1 || questions[0] != "Should --verbose log to stderr? (Recommended: stderr)" {
		t.Fatalf("GrillPlan() = %q, %v", plan, questions)
	}
	if !strings.Contains(seenPrompts[1], "grill-me gap check") {
		t.Errorf("planning prompt lacks grill-me instruction: %q", seenPrompts[1])
	}
	if len(seenFiles) != 2 || !strings.Contains(seenFiles[0], "// v1") || !strings.Contains(seenFiles[1], "// v2") {
		t.Fatalf("seen files across Triage and Plan = %q; want v1 then v2 from updated remote", seenFiles)
	}
	if seenModels[0] != "gemini-4-argon" || seenModels[1] != "gemini-4-argon" {
		t.Fatalf("seen models = %q", seenModels)
	}
	for i, p := range seenPrompts {
		if !strings.Contains(p, "AGENTS.md") || strings.Contains(p, "MISSING.md") || strings.Contains(p, "outside.md") {
			t.Errorf("prompt %d instructions = %q", i, p)
		}
		if !strings.Contains(p, "<<<TICKET-") || !strings.Contains(p, "Support --verbose.") {
			t.Errorf("prompt %d lacks fenced ticket: %q", i, p)
		}
		if !strings.Contains(p, "call_mcp_tool") || !strings.Contains(p, "MCP servers are disabled") {
			t.Errorf("prompt %d lacks headless MCP guardrail: %q", i, p)
		}
	}
	// Temporary checkouts are cleaned up when KeepCheckout is false.
	if entries, _ := os.ReadDir(ly.Work); len(entries) != 0 {
		t.Errorf("work root still has %v after cleanup", entries)
	}

	// A follow-up GrillPlan pass with a Kind "discussion" context item includes the prior rounds inline.
	rec.Context = &ctxbundle.Bundle{
		Version:  1,
		RecordID: "KW-1",
		Items: []ctxbundle.Item{{
			ID:     "discussion-1",
			Kind:   "discussion",
			Source: "discussion",
			Title:  "Open questions & reply #1",
			Author: "owner",
			Body:   "Questions asked:\n1. Should --verbose log to stderr?\n\nOwner's reply:\nYes, log to stderr.",
		}},
	}
	if _, _, err := planner.GrillPlan(context.Background(), rec); err != nil {
		t.Fatalf("second GrillPlan() = %v", err)
	}
	if last := seenPrompts[len(seenPrompts)-1]; !strings.Contains(last, "Owner Q&A and replan decisions:") || !strings.Contains(last, "Yes, log to stderr.") {
		t.Errorf("follow-up planning prompt lacks unified discussion section: %q", last)
	}
}

func TestAgyRefusesModificationsOrErrorsDuringReadOnlyPass(t *testing.T) {
	t.Parallel()
	remote, _ := makeRemoteRepo(t)
	root := t.TempDir()
	ly, err := layout.New(filepath.Join(root, "work"), filepath.Join(root, "state"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := repoconfig.Config{Name: "demo", CloneURL: "file://" + remote, BaseBranch: "main"}
	rec := Input{ID: "KW-12", Key: "KW-12", Repo: "demo", Title: "T", Body: "B", Kind: "feature", Risk: "low"}

	var hook func(dir string) (agy.Run, error)
	planner := &Agy{
		Layout: ly,
		Repos:  func(string) (repoconfig.Config, error) { return cfg, nil },
		Run: func(_ context.Context, dir, _, _, _ string, _ time.Duration, _ bool) (agy.Run, error) {
			return hook(dir)
		},
	}

	// 1. Agent modifies a file in the checkout during planning.
	hook = func(dir string) (agy.Run, error) {
		_ = os.WriteFile(filepath.Join(dir, "main.go"), []byte("dirty\n"), 0o600)
		return agy.Parse(agy.Run{Stdout: []byte(`{"conversation_id":"c","status":"SUCCESS","structured_output":{"plan":"1. x"}}`)}), nil
	}
	if _, err := planner.Plan(context.Background(), rec); err == nil || !strings.Contains(err.Error(), "modified files during a read-only pass") {
		t.Fatalf("Plan() with modified file = %v", err)
	}

	// 2. Non-zero exit code, stall, and max-duration ceiling with denied tool permission.
	hook = func(string) (agy.Run, error) {
		return agy.Parse(agy.Run{ExitCode: 1, Stderr: `Action required the "write_file" permission, which was denied`}), nil
	}
	if _, err := planner.Triage(context.Background(), rec); err == nil || !strings.Contains(err.Error(), "agy denied write_file") {
		t.Fatalf("Triage() with denied tool = %v", err)
	}
	hook = func(string) (agy.Run, error) {
		return agy.Parse(agy.Run{ExitCode: -1, Stalled: 10 * time.Minute}), nil
	}
	if _, err := planner.Plan(context.Background(), rec); err == nil || !strings.Contains(err.Error(), "agy stalled for 10m0s without output") {
		t.Fatalf("Plan() with stalled turn = %v", err)
	}
	hook = func(string) (agy.Run, error) {
		return agy.Parse(agy.Run{ExitCode: -1, TimedOut: 30 * time.Minute}), nil
	}
	if _, err := planner.Plan(context.Background(), rec); err == nil || !strings.Contains(err.Error(), "agy exceeded 30m0s max duration") {
		t.Fatalf("Plan() with max-duration turn = %v", err)
	}

	// 3. Non-SUCCESS status and missing structured output.
	hook = func(string) (agy.Run, error) {
		return agy.Parse(agy.Run{Stdout: []byte(`{"status":"ERROR"}`)}), nil
	}
	if _, err := planner.Plan(context.Background(), rec); err == nil || !strings.Contains(err.Error(), `agy status "ERROR"`) {
		t.Fatalf("Plan() with ERROR status = %v", err)
	}
	hook = func(string) (agy.Run, error) {
		return agy.Parse(agy.Run{Stdout: []byte(`{"status":"SUCCESS","structured_output":null}`)}), nil
	}
	if _, err := planner.Plan(context.Background(), rec); err == nil || !strings.Contains(err.Error(), "no structured output") {
		t.Fatalf("Plan() with null structured_output = %v", err)
	}

	// 4. Validation errors for missing repo loader, missing ticket repo, repo error, clone error, run error, or model error.
	if _, err := (&Agy{}).Plan(context.Background(), rec); err == nil {
		t.Fatal("Plan() with nil Repos succeeded")
	}
	if _, err := planner.Plan(context.Background(), Input{}); err == nil {
		t.Fatal("Plan() with empty ticket repo succeeded")
	}
	badKind := rec
	badKind.Kind = "invalid"
	if _, err := planner.Plan(context.Background(), badKind); err == nil {
		t.Fatal("Plan() with invalid kind succeeded")
	}
	planner.Clone = func(context.Context, string, string, gitx.Repo) error {
		return errors.New("clone failed")
	}
	if _, err := planner.Plan(context.Background(), rec); err == nil || !strings.Contains(err.Error(), "clone failed") {
		t.Fatalf("Plan() with failing Clone = %v", err)
	}
	planner.Clone = nil
	hook = func(string) (agy.Run, error) {
		return agy.Run{}, errors.New("start agy failed")
	}
	if _, err := planner.Plan(context.Background(), rec); err == nil || !strings.Contains(err.Error(), "start agy failed") {
		t.Fatalf("Plan() with failing Run = %v", err)
	}
	planner.Model = func(Input, repoconfig.Config) (string, error) {
		return "", errors.New("bad config")
	}
	if _, err := planner.Plan(context.Background(), rec); err == nil || !strings.Contains(err.Error(), "bad config") {
		t.Fatalf("Plan() with failing Model = %v", err)
	}
	planner.Repos = func(string) (repoconfig.Config, error) {
		return repoconfig.Config{}, errors.New("repo missing")
	}
	if _, err := planner.Plan(context.Background(), rec); err == nil || !strings.Contains(err.Error(), "repo missing") {
		t.Fatalf("Plan() with failing Repos = %v", err)
	}
}

func TestAgyDefaultRunnerCallsBinaryOnPath(t *testing.T) {
	remote, _ := makeRemoteRepo(t)
	bin := t.TempDir()
	argsLog := filepath.Join(t.TempDir(), "args.txt")
	script := strings.Join([]string{
		"#!/bin/sh",
		`printf '%s\n' "$@" > "` + argsLog + `"`,
		`printf '{"event":"init","conversation_id":"c-plan"}\n'`,
		`printf '{"event":"step_update","step_index":0,"step_type":"tool_call","tool_name":"read_file","path":"main.go","state":"DONE"}\n'`,
		`printf '{"event":"result","result":{"conversation_id":"c-plan","status":"SUCCESS","finished_reason":"STOP","structured_output":{"plan":"1. Edit main.go"}}}\n'`,
		"",
	}, "\n")
	if err := os.WriteFile(filepath.Join(bin, "agy"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	root := t.TempDir()
	ly, err := layout.New(filepath.Join(root, "work"), filepath.Join(root, "state"))
	if err != nil {
		t.Fatal(err)
	}
	planner := &Agy{
		Layout:  ly,
		Sandbox: true,
		Repos: func(string) (repoconfig.Config, error) {
			return repoconfig.Config{Name: "demo", CloneURL: "file://" + remote, BaseBranch: "main"}, nil
		},
	}
	rec := Input{ID: "KW-12", Key: "KW-12", Repo: "demo", Title: "T", Body: "B", Kind: "feature", Risk: "low"}
	plan, err := planner.Plan(context.Background(), rec)
	if err != nil || plan != "1. Edit main.go" {
		t.Fatalf("Plan() with default runner = %q, %v", plan, err)
	}
	loggedArgs, err := os.ReadFile(argsLog)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(loggedArgs), "--settings\n"+agy.ReadOnlySettings()+"\n") {
		t.Fatalf("agy args = %q; want --settings %s", loggedArgs, agy.ReadOnlySettings())
	}
	stepLog := filepath.Join(ly.State, "plans", "kw-12-plan.steps.log")
	info, err := os.Stat(stepLog)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("step log %s = %v, %v; want mode 0600", stepLog, info, err)
	}
	stepBody, err := os.ReadFile(stepLog)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"init conversation=c-plan", "step 0 read_file main.go [done]", "result status=SUCCESS finished_reason=STOP conversation=c-plan"} {
		if !strings.Contains(string(stepBody), want) {
			t.Errorf("plan step log missing %q:\n%s", want, stepBody)
		}
	}
	planEntries, err := os.ReadDir(filepath.Join(ly.State, "plans"))
	if err != nil || len(planEntries) != 1 || planEntries[0].Name() != "kw-12-plan.steps.log" {
		t.Fatalf("plans dir entries = %v, %v; want temporary stateDir removed while keeping kw-12-plan.steps.log", planEntries, err)
	}
	if got, why, err := planner.chooseModel("plan", rec, repoconfig.Config{}); err != nil || got != task.DefaultPlanModel || why != "default model" {
		t.Fatalf("chooseModel(plan) = %q, %q, %v; want %q, %q", got, why, err, task.DefaultPlanModel, "default model")
	}
	if got, why, err := planner.chooseModel("route", rec, repoconfig.Config{}); err != nil || got != task.DefaultRouteModel || why != "default model" {
		t.Fatalf("chooseModel(route) = %q, %q, %v; want %q, %q", got, why, err, task.DefaultRouteModel, "default model")
	}
	if got, why, err := planner.chooseModel("triage", rec, repoconfig.Config{}); err != nil || got != task.DefaultTriageModel || why != "default model" {
		t.Fatalf("chooseModel(triage) = %q, %q, %v; want %q, %q", got, why, err, task.DefaultTriageModel, "default model")
	}
	if got := planStepLogPath(filepath.Join(ly.State, "plans"), "../bad", "route"); !strings.HasSuffix(got, "unknown-route.steps.log") {
		t.Fatalf("planStepLogPath(invalid) = %q; want unknown-route.steps.log suffix", got)
	}
	if _, err := planner.runAgy(context.Background(), root, "p", "m", "s", filepath.Join(root, "missing-dir", "step.log"), nil); err == nil {
		t.Fatal("runAgy() with missing step log directory succeeded")
	}
	if _, err := agyTriagePrompt(rec, repoconfig.Config{Name: "demo", BaseBranch: "main"}, nil); err != nil {
		t.Fatalf("agyTriagePrompt() with no instructions = %v", err)
	}
	// parseGrillPlan clips questions and caps at maxQuestions.
	var rawQs []string
	for i := 0; i < 12; i++ {
		rawQs = append(rawQs, fmt.Sprintf("%q", strings.Repeat("q", maxQuestion+50)))
	}
	_, qs, err := parseGrillPlan(fmt.Sprintf(`{"plan":"1. x","questions":[%s]}`, strings.Join(rawQs, ",")))
	if err != nil || len(qs) != maxQuestions || len(qs[0]) != maxQuestion {
		t.Fatalf("parseGrillPlan() = %d questions (len %d), %v", len(qs), len(qs[0]), err)
	}
}

func TestAgyRouteChecksOutCandidatesAndVerifiesReadOnly(t *testing.T) {
	t.Parallel()
	remote1, _ := makeRemoteRepo(t)
	remote2, _ := makeRemoteRepo(t)
	root := t.TempDir()
	ly, err := layout.New(filepath.Join(root, "work"), filepath.Join(root, "state"))
	if err != nil {
		t.Fatal(err)
	}
	candidates := []repoconfig.Config{
		{Name: "demo", CloneURL: "file://" + remote1, BaseBranch: "main"},
		{Name: "other", CloneURL: "file://" + remote2, BaseBranch: "main"},
	}
	rec := Input{ID: "KW-12", Key: "KW-12", Title: "T", Body: "B"}
	router := &Agy{
		Layout: ly,
		Run: func(_ context.Context, dir, prompt, _, _ string, _ time.Duration, _ bool) (agy.Run, error) {
			if !strings.Contains(prompt, "demo, other") || !strings.Contains(prompt, "call_mcp_tool") {
				t.Errorf("route prompt missing candidate names or MCP guardrail: %q", prompt)
			}
			if !strings.Contains(prompt, "<<<REPO-FILES-") || !strings.Contains(prompt, "demo/main.go") || !strings.Contains(prompt, "other/main.go") {
				t.Errorf("route prompt missing fenced repo file tree: %q", prompt)
			}
			for _, name := range []string{"demo", "other"} {
				if _, err := os.Stat(filepath.Join(dir, name, "main.go")); err != nil {
					t.Errorf("missing checkout for %s: %v", name, err)
				}
			}
			return agy.Parse(agy.Run{Stdout: []byte(`{"conversation_id":"c","status":"SUCCESS","structured_output":{"repos":["other","demo"]}}`)}), nil
		},
	}
	if got, err := router.Route(context.Background(), rec, nil); err != nil || len(got) != 0 {
		t.Fatalf("Route(nil) = %v, %v", got, err)
	}
	if got, err := router.Route(context.Background(), rec, candidates[:1]); err != nil || len(got) != 1 || got[0] != "demo" {
		t.Fatalf("Route(single) = %v, %v", got, err)
	}
	got, err := router.Route(context.Background(), rec, candidates)
	if err != nil || len(got) != 2 || got[0] != "other" || got[1] != "demo" {
		t.Fatalf("Route() = %v, %v", got, err)
	}
	// Modifying a candidate checkout during the fallback checkout Route path fails the read-only check.
	router.RouteMeta = func(context.Context, repoconfig.Config) (gitx.RepoMetadata, bool) {
		return gitx.RepoMetadata{}, false
	}
	router.Run = func(_ context.Context, dir, _, _, _ string, _ time.Duration, _ bool) (agy.Run, error) {
		_ = os.WriteFile(filepath.Join(dir, "other", "main.go"), []byte("dirty\n"), 0o600)
		return agy.Parse(agy.Run{Stdout: []byte(`{"conversation_id":"c","status":"SUCCESS","structured_output":{"repos":["other"]}}`)}), nil
	}
	if _, err := router.Route(context.Background(), rec, candidates); err == nil || !strings.Contains(err.Error(), "modified files during a read-only pass") {
		t.Fatalf("Route() with modified checkout = %v", err)
	}
	// An unreachable candidate repository fails closed so agy cannot route on an incomplete set.
	mixed := []repoconfig.Config{
		{Name: "broken", CloneURL: "file:///nonexistent/repo.git", BaseBranch: "main"},
		{Name: "other", CloneURL: "file://" + remote2, BaseBranch: "main"},
	}
	if _, err := router.Route(context.Background(), rec, mixed); err == nil || !strings.Contains(err.Error(), "checkout broken") {
		t.Fatalf("Route() with one broken candidate = %v", err)
	}
}

func TestAgySchemasDeclareEveryNodeType(t *testing.T) {
	t.Parallel()
	type node struct {
		Type       string          `json:"type"`
		Properties map[string]node `json:"properties"`
		Items      *node           `json:"items"`
	}
	var check func(path string, n node)
	check = func(path string, n node) {
		if n.Type == "" {
			t.Errorf("%s omits \"type\" (required by Gemini functionDeclaration)", path)
		}
		for k, prop := range n.Properties {
			check(path+"."+k, prop)
		}
		if n.Items != nil {
			check(path+"[]", *n.Items)
		}
	}
	for name, raw := range map[string]string{
		"triageJSONSchema": triageJSONSchema,
		"planJSONSchema":   planJSONSchema,
		"routeJSONSchema":  routeJSONSchema,
	} {
		var root node
		if err := json.Unmarshal([]byte(raw), &root); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		check(name, root)
	}
}

func TestAgyRunsConcurrentlyWhileAllWorkerSlotsAreHeld(t *testing.T) {
	t.Parallel()
	remote1, _ := makeRemoteRepo(t)
	remote2, _ := makeRemoteRepo(t)
	root := t.TempDir()
	ly, err := layout.New(filepath.Join(root, "work"), filepath.Join(root, "state"))
	if err != nil {
		t.Fatal(err)
	}
	// Remove ly.Work so any accidental write to it is immediately visible.
	if err := os.RemoveAll(ly.Work); err != nil {
		t.Fatal(err)
	}
	locksDir := filepath.Join(ly.State, "locks")
	for i := 1; i <= 8; i++ {
		slot, rel, err := lock.AcquireSlot(locksDir, "agent", 8)
		if err != nil || slot != i {
			t.Fatalf("AcquireSlot(%d) = %d, %v", i, slot, err)
		}
		defer rel()
	}

	candidates := []repoconfig.Config{
		{Name: "demo", CloneURL: "file://" + remote1, BaseBranch: "main"},
		{Name: "other", CloneURL: "file://" + remote2, BaseBranch: "main"},
	}
	plansRoot := filepath.Join(ly.State, "plans")
	var dirMu sync.Mutex
	var seenDirs []string
	planner := &Agy{
		Layout: ly,
		Repos:  func(string) (repoconfig.Config, error) { return candidates[0], nil },
		Run: func(_ context.Context, dir, _, _, schemaPath string, _ time.Duration, _ bool) (agy.Run, error) {
			dirMu.Lock()
			seenDirs = append(seenDirs, dir)
			dirMu.Unlock()
			schema, err := os.ReadFile(schemaPath)
			if err != nil {
				return agy.Run{}, err
			}
			out := `{"plan":"1. Edit main.go","questions":[]}`
			switch {
			case strings.Contains(string(schema), `"workable"`):
				out = `{"workable":true,"kind":"feature","risk":"low","reason":"ok"}`
			case strings.Contains(string(schema), `"repos"`):
				out = `{"repos":["demo"]}`
			}
			body := fmt.Sprintf(`{"conversation_id":"c","status":"SUCCESS","structured_output":%s}`, out)
			return agy.Parse(agy.Run{Stdout: []byte(body)}), nil
		},
	}

	rec1 := Input{ID: "KW-1", Key: "KW-1", Repo: "demo", Title: "T1", Body: "B1", Kind: "feature", Risk: "low"}
	rec2 := Input{ID: "KW-2", Key: "KW-2", Repo: "demo", Title: "T2", Body: "B2", Kind: "feature", Risk: "low"}
	errs := make(chan error, 3)
	var wg sync.WaitGroup
	wg.Go(func() {
		_, err := planner.Triage(context.Background(), rec1)
		errs <- err
	})
	wg.Go(func() {
		_, err := planner.Plan(context.Background(), rec2)
		errs <- err
	})
	wg.Go(func() {
		_, err := planner.Route(context.Background(), rec1, candidates)
		errs <- err
	})
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent read-only pass failed while worker slots held: %v", err)
		}
	}
	if _, err := os.Stat(ly.Work); !os.IsNotExist(err) {
		t.Fatalf("ly.Work was recreated during read-only triage/planning: %v", err)
	}
	if len(seenDirs) != 3 {
		t.Fatalf("seenDirs = %v; want 3 checkouts", seenDirs)
	}
	for _, d := range seenDirs {
		if !strings.HasPrefix(d, plansRoot+string(filepath.Separator)) || !strings.Contains(d, string(filepath.Separator)+"work") {
			t.Errorf("checkout dir %q is not under %s/<tmp>/work", d, plansRoot)
		}
	}
}

func TestAgyWritesAndCleansPlanProgressSnapshots(t *testing.T) {
	t.Parallel()
	remote1, _ := makeRemoteRepo(t)
	remote2, _ := makeRemoteRepo(t)
	root := t.TempDir()
	ly, err := layout.New(filepath.Join(root, "work"), filepath.Join(root, "state"))
	if err != nil {
		t.Fatal(err)
	}
	candidates := []repoconfig.Config{
		{Name: "demo", CloneURL: "file://" + remote1, BaseBranch: "main"},
		{Name: "other", CloneURL: "file://" + remote2, BaseBranch: "main"},
	}
	progPath := filepath.Join(ly.State, "plans", "kw-77.progress.json")
	var seen []task.PlanProgress
	planner := &Agy{
		Layout: ly,
		Repos:  func(string) (repoconfig.Config, error) { return candidates[0], nil },
		Run: func(_ context.Context, _, _, _, schemaPath string, _ time.Duration, _ bool) (agy.Run, error) {
			b, err := os.ReadFile(progPath)
			if err != nil {
				t.Fatalf("read active progress %s: %v", progPath, err)
			}
			var cur task.PlanProgress
			if err := json.Unmarshal(b, &cur); err != nil {
				t.Fatal(err)
			}
			seen = append(seen, cur)

			schema, err := os.ReadFile(schemaPath)
			if err != nil {
				return agy.Run{}, err
			}
			out := `{"plan":"1. Edit main.go","questions":[]}`
			switch {
			case strings.Contains(string(schema), `"workable"`):
				out = `{"workable":true,"kind":"feature","risk":"low","reason":"ok"}`
			case strings.Contains(string(schema), `"repos"`):
				out = `{"repos":["demo"]}`
			}
			body := fmt.Sprintf(`{"conversation_id":"c","status":"SUCCESS","structured_output":%s}`, out)
			return agy.Parse(agy.Run{Stdout: []byte(body)}), nil
		},
	}

	plansDir := filepath.Join(ly.State, "plans")
	if err := os.MkdirAll(plansDir, 0o700); err != nil {
		t.Fatal(err)
	}
	stalePlanLog := filepath.Join(plansDir, "kw-77-plan.steps.log")
	if err := os.WriteFile(stalePlanLog, []byte("stale step from prior pass\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rec := Input{ID: "KW-77", Key: "KW-77", Repo: "demo", Title: "T", Body: "B", Kind: "feature", Risk: "low"}
	if _, err := planner.Route(context.Background(), rec, candidates); err != nil {
		t.Fatal(err)
	}
	if _, err := planner.Triage(context.Background(), rec); err != nil {
		t.Fatal(err)
	}
	if _, _, err := planner.GrillPlan(context.Background(), rec); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stalePlanLog); !os.IsNotExist(err) {
		t.Fatalf("stale plan step log was not cleared on pass start: %v", err)
	}
	if _, err := os.Stat(progPath); !os.IsNotExist(err) {
		t.Fatalf("progress file remained after completion: %v", err)
	}
	if len(seen) != 3 {
		t.Fatalf("seen = %d, want 3", len(seen))
	}
	wantStages := []string{"routing", "triaging", "planning"}
	wantLogs := []string{"kw-77-route.steps.log", "kw-77-triage.steps.log", "kw-77-plan.steps.log"}
	for i := range seen {
		if seen[i].Stage != wantStages[i] || seen[i].StepLog != wantLogs[i] || seen[i].StartedAt.IsZero() {
			t.Fatalf("seen[%d] = %+v, want stage=%q step_log=%q", i, seen[i], wantStages[i], wantLogs[i])
		}
	}

	// Verify tracker.step updates fields safely.
	tr := startPlanProgress(filepath.Join(ly.State, "plans"), "KW-77", "planning", "kw-77-plan.steps.log")
	defer tr.close()
	idx := 4
	tr.step(agy.TurnProgress{StepIndex: &idx, ToolName: "read_file", Breadcrumb: "step 4 read_file main.go"})
	b, err := os.ReadFile(progPath)
	if err != nil {
		t.Fatal(err)
	}
	var updated task.PlanProgress
	if err := json.Unmarshal(b, &updated); err != nil {
		t.Fatal(err)
	}
	if updated.StepIndex == nil || *updated.StepIndex != 4 || updated.StepTool != "read_file" || updated.StepBreadcrumb != "step 4 read_file main.go" {
		t.Fatalf("updated = %+v", updated)
	}
}

func TestPlanProgressHelpersAndRunAgyCallback(t *testing.T) {
	// Nil/empty guards and helpers.
	var nilProg *planProgress
	nilProg.step(agy.TurnProgress{ToolName: "read_file"})
	nilProg.write()
	nilProg.close()
	(&planProgress{}).write()
	if got := safePlanID("../bad"); got != "unknown" {
		t.Fatalf("safePlanID(../bad) = %q", got)
	}
	if got := planProgressStage("route"); got != "route" {
		t.Fatalf("planProgressStage(route) = %q", got)
	}
	writePlanAtomic(filepath.Join(t.TempDir(), "missing", "p.json"), []byte("x"))

	// Unmocked runAgy exercises OpenFile failure and Runner.RunTurnOpts OnProgress callback.
	root := t.TempDir()
	ly, err := layout.New(filepath.Join(root, "work"), filepath.Join(root, "state"))
	if err != nil {
		t.Fatal(err)
	}
	planner := &Agy{Layout: ly}
	if _, err := planner.runAgy(context.Background(), root, "hi", "", filepath.Join(root, "schema.json"), filepath.Join(root, "missing", "s.log"), nil); err == nil {
		t.Fatal("expected error opening step log in missing dir")
	}

	binDir := t.TempDir()
	binPath := filepath.Join(binDir, "agy")
	script := "#!/bin/sh\n" +
		"echo '{\"event\":\"init\",\"conversation_id\":\"c-plan\"}'\n" +
		"echo '{\"event\":\"step_update\",\"step_update\":{\"step_index\":2,\"state\":\"DONE\",\"duration_seconds\":0.10,\"tool_info\":{\"name\":\"read_file\",\"parameters\":{\"Path\":\"go.mod\"}}}}'\n" +
		"echo '{\"event\":\"result\",\"result\":{\"status\":\"SUCCESS\",\"structured_output\":{\"repos\":[\"demo\"]}}}'\n"
	if err := os.WriteFile(binPath, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	plansDir := filepath.Join(ly.State, "plans")
	if err := os.MkdirAll(plansDir, 0o700); err != nil {
		t.Fatal(err)
	}
	stepLog := planStepLogPath(plansDir, "KW-78", "plan")
	tracker := startPlanProgress(plansDir, "KW-78", "planning", filepath.Base(stepLog))
	defer tracker.close()

	res, err := planner.runAgy(context.Background(), root, "hi", "", filepath.Join(root, "schema.json"), stepLog, tracker)
	if err != nil || res.ExitCode != 0 || res.Envelope.Status != "SUCCESS" {
		t.Fatalf("runAgy() = (%+v, %v)", res, err)
	}
	stepBytes, err := os.ReadFile(stepLog)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(stepBytes), "step 2 read_file go.mod (0.10s)") {
		t.Fatalf("stepLog = %q, want step 2 breadcrumb", stepBytes)
	}
	if tracker.snap.UpdatedAt.Before(tracker.snap.StartedAt) {
		t.Fatalf("tracker.snap = %+v", tracker.snap)
	}
}

func TestAgyStageTelemetryAcrossRouteTriageAndGrillPlan(t *testing.T) {
	t.Parallel()
	remote, _ := makeRemoteRepo(t)
	root := t.TempDir()
	ly, err := layout.New(filepath.Join(root, "work"), filepath.Join(root, "state"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := repoconfig.Config{Name: "demo", CloneURL: "file://" + remote, BaseBranch: "main"}
	cfg2 := repoconfig.Config{Name: "web", CloneURL: "file://" + remote, BaseBranch: "main"}

	var nextJSON string
	a := &Agy{
		Layout: ly,
		Repos:  func(string) (repoconfig.Config, error) { return cfg, nil },
		ModelWhy: func(_ Input, _ repoconfig.Config) (string, string, error) {
			return "gemini-3.8-flash-high", "repo rule", nil
		},
		Run: func(_ context.Context, _, _, _, _ string, _ time.Duration, _ bool) (agy.Run, error) {
			return agy.Parse(agy.Run{Stdout: []byte(nextJSON)}), nil
		},
	}

	// Single repo short-circuits RouteStage without invoking agy or reporting a run.
	routed, sr, err := a.RouteStage(context.Background(), Input{ID: "KW-1"}, []repoconfig.Config{cfg})
	if err != nil || sr != nil || len(routed) != 1 || routed[0] != "demo" {
		t.Fatalf("single-repo RouteStage() = %v, %+v, %v", routed, sr, err)
	}

	nextJSON = `{"status":"SUCCESS","duration_seconds":2.5,"num_turns":2,"usage":{"input_tokens":120,"output_tokens":30,"thinking_tokens":10,"cache_read_tokens":50},"structured_output":{"repos":["demo"]}}`
	routed, sr, err = a.RouteStage(context.Background(), Input{ID: "KW-1", Key: "KW-1", Title: "Route"}, []repoconfig.Config{cfg, cfg2})
	if err != nil || len(routed) != 1 || sr == nil {
		t.Fatalf("RouteStage() = %v, %+v, %v", routed, sr, err)
	}
	if sr.Model.ID != "gemini-3.8-flash-high" || sr.Why != "repo rule" || sr.Rounds != 2 || sr.AgentSeconds != 2.5 || sr.FinishedAt.IsZero() {
		t.Fatalf("RouteStage telemetry = %+v", sr)
	}
	if sr.Usage != (task.Usage{Input: 120, Output: 30, Thinking: 10, CacheRead: 50}) {
		t.Fatalf("RouteStage usage = %+v", sr.Usage)
	}

	rec := Input{ID: "KW-2", Key: "KW-2", Repo: "demo", Title: "Fix", Body: "Details", Kind: "bugfix", Risk: "low"}
	nextJSON = `{"status":"SUCCESS","duration_seconds":1.25,"num_turns":3,"usage":{"input_tokens":200,"output_tokens":40,"thinking_tokens":5,"cache_read_tokens":90},"structured_output":{"workable":true,"kind":"bugfix","risk":"low","reason":"looks solid"}}`
	tr, sr, err := a.TriageStage(context.Background(), rec)
	if err != nil || !tr.Workable || sr == nil || sr.Rounds != 3 || sr.Usage.Input != 200 || sr.Why != "repo rule" {
		t.Fatalf("TriageStage() = %+v, %+v, %v", tr, sr, err)
	}

	// Elapsed fallback when DurationSeconds is missing from the envelope.
	nextJSON = `{"status":"SUCCESS","usage":{"input_tokens":500,"output_tokens":100},"structured_output":{"plan":"1. Edit file","questions":["Keep API?"]}}`
	a.Run = func(_ context.Context, _, _, _, _ string, _ time.Duration, _ bool) (agy.Run, error) {
		time.Sleep(5 * time.Millisecond)
		return agy.Parse(agy.Run{Stdout: []byte(nextJSON)}), nil
	}
	plan, qs, sr, err := a.GrillPlanStage(context.Background(), rec)
	if err != nil || plan != "1. Edit file" || len(qs) != 1 || sr == nil {
		t.Fatalf("GrillPlanStage() = %q, %v, %+v, %v", plan, qs, sr, err)
	}
	if sr.Rounds != 1 || sr.AgentSeconds <= 0 || sr.Usage != (task.Usage{Input: 500, Output: 100}) {
		t.Fatalf("GrillPlanStage telemetry = %+v", sr)
	}
}

func TestAgyStageTelemetryPreservedOnFailure(t *testing.T) {
	t.Parallel()
	remote, _ := makeRemoteRepo(t)
	root := t.TempDir()
	ly, err := layout.New(filepath.Join(root, "work"), filepath.Join(root, "state"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := repoconfig.Config{Name: "demo", CloneURL: "file://" + remote, BaseBranch: "main"}
	cfg2 := repoconfig.Config{Name: "web", CloneURL: "file://" + remote, BaseBranch: "main"}

	var nextJSON string
	var writeDirty bool
	a := &Agy{
		Layout: ly,
		Repos:  func(string) (repoconfig.Config, error) { return cfg, nil },
		ModelWhy: func(_ Input, _ repoconfig.Config) (string, string, error) {
			return "gemini-3.8-flash-high", "repo rule", nil
		},
		Run: func(_ context.Context, dir, _, _, _ string, _ time.Duration, _ bool) (agy.Run, error) {
			if writeDirty {
				if wErr := os.WriteFile(filepath.Join(dir, "dirty.txt"), []byte("x"), 0o600); wErr != nil {
					return agy.Run{}, wErr
				}
			}
			parsed := agy.Parse(agy.Run{Stdout: []byte(nextJSON)})
			if parsed.Envelope.Status == "ERROR" {
				return parsed, errors.New("agy error")
			}
			return parsed, nil
		},
	}

	rec := Input{ID: "KW-3", Key: "KW-3", Repo: "demo", Title: "Fix", Body: "Details", Kind: "bugfix", Risk: "low"}

	// Completed SUCCESS answer whose plan fails parseGrillPlan validation keeps usage.
	nextJSON = `{"status":"SUCCESS","duration_seconds":1.5,"num_turns":2,"usage":{"input_tokens":500,"output_tokens":100},"structured_output":{"plan":""}}`
	plan, qs, sr, err := a.GrillPlanStage(context.Background(), rec)
	if err == nil || plan != "" || qs != nil || sr == nil {
		t.Fatalf("empty plan GrillPlanStage() = %q, %v, %+v, %v; want error and telemetry", plan, qs, sr, err)
	}
	if sr.Rounds != 2 || sr.AgentSeconds != 1.5 || sr.Why != "repo rule" || sr.Usage != (task.Usage{Input: 500, Output: 100}) {
		t.Fatalf("empty plan telemetry = %+v", sr)
	}

	// PlanStage propagates the same preserved telemetry on extractStructured failure.
	nextJSON = `{"status":"SUCCESS","num_turns":1,"usage":{"input_tokens":400,"output_tokens":80}}`
	plan, sr, err = a.PlanStage(context.Background(), rec)
	if err == nil || plan != "" || sr == nil || sr.Usage != (task.Usage{Input: 400, Output: 80}) {
		t.Fatalf("missing structured_output PlanStage() = %q, %+v, %v", plan, sr, err)
	}

	// TriageStage preserves usage when parseTriage rejects the model answer.
	nextJSON = `{"status":"SUCCESS","num_turns":1,"usage":{"input_tokens":200,"output_tokens":40},"structured_output":{"workable":true,"kind":"unknown","risk":"low","reason":"bad"}}`
	_, sr, err = a.TriageStage(context.Background(), rec)
	if err == nil || sr == nil || sr.Usage != (task.Usage{Input: 200, Output: 40}) {
		t.Fatalf("invalid TriageStage() telemetry = %+v, err = %v", sr, err)
	}

	// RouteStage preserves usage when structured_output / parseRoute fails.
	nextJSON = `{"status":"SUCCESS","num_turns":1,"usage":{"input_tokens":120,"output_tokens":30},"structured_output":{"repos":["missing"]}}`
	routed, sr, err := a.RouteStage(context.Background(), Input{ID: "KW-3", Key: "KW-3", Title: "Route"}, []repoconfig.Config{cfg, cfg2})
	if err == nil || routed != nil || sr == nil || sr.Usage != (task.Usage{Input: 120, Output: 30}) {
		t.Fatalf("invalid RouteStage() = %v, %+v, %v", routed, sr, err)
	}

	// runAgy error with envelope usage preserves telemetry; without usage/SUCCESS returns nil.
	nextJSON = `{"status":"ERROR","usage":{"input_tokens":75,"output_tokens":15}}`
	_, sr, err = a.TriageStage(context.Background(), rec)
	if err == nil || sr == nil || sr.Usage != (task.Usage{Input: 75, Output: 15}) {
		t.Fatalf("ERROR with usage TriageStage() = %+v, %v", sr, err)
	}
	nextJSON = `{"status":"ERROR"}`
	_, sr, err = a.TriageStage(context.Background(), rec)
	if err == nil || sr != nil {
		t.Fatalf("ERROR without usage TriageStage() = %+v, %v; want nil sr", sr, err)
	}

	// checkReadOnly failure preserves usage already spent by agy.
	writeDirty = true
	nextJSON = `{"status":"SUCCESS","num_turns":2,"usage":{"input_tokens":250,"output_tokens":50},"structured_output":{"plan":"1. Edit"}}`
	_, _, sr, err = a.GrillPlanStage(context.Background(), rec)
	if err == nil || sr == nil || sr.Usage != (task.Usage{Input: 250, Output: 50}) {
		t.Fatalf("read-only failure GrillPlanStage() = %+v, %v", sr, err)
	}
}

func TestAgyStageStartupRetryAndScrubbedErrorDetail(t *testing.T) {
	t.Parallel()
	remote, _ := makeRemoteRepo(t)
	root := t.TempDir()
	ly, err := layout.New(filepath.Join(root, "work"), filepath.Join(root, "state"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := repoconfig.Config{Name: "demo", CloneURL: "file://" + remote, BaseBranch: "main"}
	marker := filepath.Join(root, "retried")
	bin := filepath.Join(root, "fake-agy")
	script := "#!/bin/sh\n" +
		"if [ -f " + fmt.Sprintf("%q", marker) + " ]; then\n" +
		"  printf '%s\\n' '{\"event\":\"result\",\"result\":{\"conversation_id\":\"c-plan\",\"status\":\"SUCCESS\",\"num_turns\":1,\"structured_output\":{\"plan\":\"1. Fix\",\"questions\":[]},\"usage\":{\"input_tokens\":100,\"output_tokens\":20,\"total_tokens\":120}}}'\n" +
		"  exit 0\n" +
		"fi\n" +
		": > " + fmt.Sprintf("%q", marker) + "\n" +
		"printf '%s\\n' '{\"event\":\"result\",\"result\":{\"conversation_id\":\"\",\"status\":\"ERROR\",\"error\":\"failed to start conversation: backend returned an empty conversation id\",\"num_turns\":0,\"usage\":{\"total_tokens\":0}}}'\n" +
		"exit 1\n"
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}

	var sleeps []time.Duration
	a := &Agy{
		Layout: ly,
		Repos:  func(string) (repoconfig.Config, error) { return cfg, nil },
		Sleep: func(_ context.Context, d time.Duration) error {
			sleeps = append(sleeps, d)
			return nil
		},
		bin: bin,
	}
	rec := Input{ID: "KW-9", Key: "KW-9", Repo: "demo", Title: "Fix", Body: "Details", Kind: "bugfix", Risk: "low"}
	plan, qs, sr, err := a.GrillPlanStage(context.Background(), rec)
	if err != nil || plan != "1. Fix" || len(qs) != 0 || sr == nil {
		t.Fatalf("GrillPlanStage() after startup retry = %q, %v, %+v, %v", plan, qs, sr, err)
	}
	if len(sleeps) != 1 || sleeps[0] != 5*time.Second {
		t.Fatalf("startup retry sleeps = %v, want [5s]", sleeps)
	}
	stepLog, readErr := os.ReadFile(planStepLogPath(filepath.Join(ly.State, "plans"), "KW-9", "plan"))
	if readErr != nil || !strings.Contains(string(stepLog), "retrying (1/3) in 5s") {
		t.Fatalf("plan step log = %q (%v), want retrying breadcrumb", stepLog, readErr)
	}

	// extractStructured surfaces scrubbed Envelope.Error details.
	tok := "ghp_" + strings.Repeat("a1B2", 9)
	exitErrRun := agy.Run{
		ExitCode: 1,
		Envelope: agy.Envelope{Status: "ERROR", Error: json.RawMessage(`"failed to start conversation: backend returned an empty conversation id"`)},
	}
	if _, _, err := extractStructured(exitErrRun, "m", "w", time.Second); err == nil || !strings.Contains(err.Error(), "agy exited 1: failed to start conversation: backend returned an empty conversation id") {
		t.Fatalf("extractStructured(exit) = %v", err)
	}
	statusErrRun := agy.Run{
		Envelope: agy.Envelope{Status: "ERROR", Error: json.RawMessage(`"503 Service Unavailable ` + tok + `"`)},
	}
	if _, _, err := extractStructured(statusErrRun, "m", "w", time.Second); err == nil || !strings.Contains(err.Error(), `agy status "ERROR": [credential withheld]`) || strings.Contains(err.Error(), "ghp_") {
		t.Fatalf("extractStructured(secret) = %v", err)
	}
}

func TestAgyModularTriageAndPlanDeltaPrompts(t *testing.T) {
	t.Parallel()
	remote, _ := makeRemoteRepo(t)
	root := t.TempDir()
	ly, err := layout.New(filepath.Join(root, "work"), filepath.Join(root, "state"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := repoconfig.Config{
		Name:             "demo",
		CloneURL:         "file://" + remote,
		BaseBranch:       "main",
		InstructionFiles: []string{"AGENTS.md"},
	}

	a := &Agy{Layout: ly, Repos: func(string) (repoconfig.Config, error) { return cfg, nil }}
	progPath := filepath.Join(ly.State, "plans", "kw-50.progress.json")
	var seenStage, seenStepLog, seenPrompt, seenModel string
	var nextJSON string
	var runErr error
	a.ModelWhy = func(in Input, _ repoconfig.Config) (string, string, error) {
		if in.Kind != "" || in.Risk != "" {
			return "rule-model", "kind rule", nil
		}
		return "gemini-4-argon", "plan default", nil
	}
	a.Run = func(_ context.Context, _, prompt, model, _ string, _ time.Duration, _ bool) (agy.Run, error) {
		if b, rerr := os.ReadFile(progPath); rerr == nil {
			var cur task.PlanProgress
			if uerr := json.Unmarshal(b, &cur); uerr == nil {
				seenStage = cur.Stage
				seenStepLog = cur.StepLog
			}
		}
		seenPrompt = prompt
		seenModel = model
		if runErr != nil {
			return agy.Run{}, runErr
		}
		return agy.Parse(agy.Run{Stdout: []byte(nextJSON)}), nil
	}

	rec := Input{
		ID:    "KW-50",
		Key:   "KW-50",
		Repo:  "demo",
		Title: "Add flag",
		Body:  "Line 1: keep existing CLI flags intact\nLine 2\nLine 3: preserve exit codes on errors\nLine 4: document the new flag in README\nLine 5: keep JSON output schema stable\nLine 6: add unit tests for default behavior\nLine 7: avoid breaking existing callers",
	}
	nextJSON = `{"status":"SUCCESS","duration_seconds":1.0,"num_turns":1,"usage":{"input_tokens":200,"output_tokens":40},"structured_output":{"workable":true,"kind":"feature","risk":"low","reason":"well scoped"}}`
	tr, srT, err := a.TriageStage(context.Background(), rec)
	if err != nil {
		t.Fatalf("TriageStage() = %v", err)
	}
	if !tr.Workable || tr.Kind != "feature" || tr.Risk != "low" || srT == nil || srT.Usage.Input != 200 || seenModel != "gemini-4-argon" {
		t.Fatalf("TriageStage() = (%+v, %+v) model=%q", tr, srT, seenModel)
	}
	if seenStage != "triaging" || seenStepLog != "kw-50-triage.steps.log" {
		t.Fatalf("triage progress = stage:%q stepLog:%q", seenStage, seenStepLog)
	}

	rec.Kind, rec.Risk = tr.Kind, tr.Risk
	nextJSON = `{"status":"SUCCESS","duration_seconds":2.0,"num_turns":2,"usage":{"input_tokens":400,"output_tokens":90},"structured_output":{"plan":"1. Edit main.go\n2. Add test","questions":["Use stderr? (Recommended: yes)"]}}`
	pr, sr, err := a.TargetPlanStage(context.Background(), rec)
	if err != nil {
		t.Fatalf("TargetPlanStage() = %v", err)
	}
	if pr.Plan != "1. Edit main.go\n2. Add test" || len(pr.Questions) != 1 {
		t.Fatalf("TargetPlanStage() = %+v", pr)
	}
	if sr == nil || sr.Usage.Input != 400 || sr.Why != "kind rule" || seenModel != "rule-model" {
		t.Fatalf("stage telemetry = %+v model=%q", sr, seenModel)
	}
	if seenStage != "planning" || seenStepLog != "kw-50-plan.steps.log" {
		t.Fatalf("plan progress = stage:%q stepLog:%q, want planning / kw-50-plan.steps.log", seenStage, seenStepLog)
	}
	if !strings.Contains(seenPrompt, "AGENTS.md") || strings.Contains(seenPrompt, "<<<PRIOR-PLAN-") {
		t.Fatalf("initial plan prompt = %q", seenPrompt)
	}

	// Empty plan fails validation while preserving telemetry.
	nextJSON = `{"status":"SUCCESS","usage":{"input_tokens":250,"output_tokens":30},"structured_output":{"plan":"   ","questions":[]}}`
	if _, srBad, err := a.TargetPlanStage(context.Background(), rec); err == nil || srBad == nil || srBad.Usage.Input != 250 {
		t.Fatalf("empty plan = %+v, %v", srBad, err)
	}

	// Exec failure propagates error.
	runErr = errors.New("runner failed")
	if _, _, err := a.TargetPlanStage(context.Background(), rec); err == nil || !strings.Contains(err.Error(), "runner failed") {
		t.Fatalf("TargetPlanStage(runErr) = %v", err)
	}
	runErr = nil

	// Delta prompt on same-repo edit includes PRIOR-PLAN and TICKET-DIFF.
	recDelta := rec
	recDelta.PriorPlan = "1. Edit main.go"
	recDelta.PriorTicket = TicketSnapshot(rec.Title, rec.Body)
	recDelta.Body = strings.Replace(rec.Body, "\nLine 2\n", "\nLine 2 updated\n", 1)
	nextJSON = `{"status":"SUCCESS","usage":{"input_tokens":180,"output_tokens":50},"structured_output":{"plan":"1. Edit main.go with update","questions":[]}}`
	if _, _, err := a.TargetPlanStage(context.Background(), recDelta); err != nil {
		t.Fatalf("delta TargetPlanStage() = %v", err)
	}
	if !strings.Contains(seenPrompt, "<<<PRIOR-PLAN-") || !strings.Contains(seenPrompt, "<<<TICKET-DIFF-") || !strings.Contains(seenPrompt, "-Line 2\n+Line 2 updated") || strings.Contains(seenPrompt, "<<<PRIOR-TICKET-") {
		t.Fatalf("delta prompt = %q", seenPrompt)
	}

	// Prompt helper coverage with/without instructions and with/without PriorPlan.
	planPriorInst, err := agyPlanPrompt(recDelta, cfg, []string{"AGENTS.md"})
	if err != nil || !strings.Contains(planPriorInst, "AGENTS.md") || !strings.Contains(planPriorInst, "<<<PRIOR-PLAN-") {
		t.Fatalf("agyPlanPrompt(inst, prior) = %q, %v", planPriorInst, err)
	}
	planPriorNoInst, err := agyPlanPrompt(recDelta, cfg, nil)
	if err != nil || !strings.Contains(planPriorNoInst, "A prior draft plan is included below") {
		t.Fatalf("agyPlanPrompt(no inst, prior) = %q, %v", planPriorNoInst, err)
	}
}

func TestAgyPromptsIncludeReadDisciplineWithoutShellCommands(t *testing.T) {
	t.Parallel()
	cfg := repoconfig.Config{Name: "demo", BaseBranch: "main"}
	base := Input{
		ID:    "KW-60",
		Key:   "KW-60",
		Repo:  "demo",
		Title: "Update handler",
		Body:  "Adjust retry backoff in handler.",
		Kind:  "refactor",
		Risk:  "medium",
	}
	withPrior := base
	withPrior.PriorPlan = "1. Edit handler.go"

	cases := []struct {
		name         string
		promptFn     func(Input, repoconfig.Config, []string) (string, error)
		in           Input
		instructions []string
		wantScope    bool
	}{
		{name: "triage_no_instructions", promptFn: agyTriagePrompt, in: base},
		{name: "triage_with_instructions", promptFn: agyTriagePrompt, in: base, instructions: []string{"AGENTS.md"}},
		{name: "plan_no_instructions", promptFn: agyPlanPrompt, in: base, wantScope: true},
		{name: "plan_with_instructions", promptFn: agyPlanPrompt, in: base, instructions: []string{"AGENTS.md"}, wantScope: true},
		{name: "plan_prior_no_instructions", promptFn: agyPlanPrompt, in: withPrior, wantScope: true},
	}

	wantSubstrings := []string{
		"Consult the tracked file tree (`REPO-FILES` below, when provided)",
		"do not guess unverified filenames",
		"never run shell commands",
		"in parallel in the same turn",
		"targeted `read_file` line ranges",
		"avoid re-reading unchanged ranges",
		"never a hard line-count cap",
		"Correctness takes priority over token savings",
	}
	wantScopeSubstrings := []string{
		"Keep the plan tightly scoped to the ticket",
		"untouched surrounding code",
	}
	forbidSubstrings := []string{
		"%!",
		"grep",
		"find",
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := tc.promptFn(tc.in, cfg, tc.instructions)
			if err != nil {
				t.Fatalf("promptFn() error = %v", err)
			}
			if strings.Contains(got, "%!") {
				t.Errorf("prompt has formatting error:\n%s", got)
			}
			for _, want := range wantSubstrings {
				if !strings.Contains(got, want) {
					t.Errorf("prompt missing %q:\n%s", want, got)
				}
			}
			if tc.wantScope {
				for _, want := range wantScopeSubstrings {
					if !strings.Contains(got, want) {
						t.Errorf("planning prompt missing %q:\n%s", want, got)
					}
				}
			}
			instructions, _, hasTicket := strings.Cut(got, "<<<TICKET-")
			if !hasTicket {
				t.Fatalf("prompt missing fenced ticket:\n%s", got)
			}
			lower := strings.ToLower(instructions)
			for _, forbid := range forbidSubstrings {
				if strings.Contains(lower, forbid) {
					t.Errorf("prompt instructions unexpectedly contain %q:\n%s", forbid, instructions)
				}
			}
		})
	}
}

func TestTriagePromptsAlignWithReviewHeldPaths(t *testing.T) {
	t.Parallel()
	cfg := repoconfig.Config{Name: "demo", BaseBranch: "main"}
	in := Input{
		ID:    "KW-61",
		Key:   "KW-61",
		Repo:  "demo",
		Title: "Update review config",
		Body:  "Set auto_review.drafts to false in .coderabbit.yaml.",
	}

	agyTriage, err := agyTriagePrompt(in, cfg, nil)
	if err != nil {
		t.Fatalf("agyTriagePrompt() error = %v", err)
	}

	cases := []struct {
		name   string
		prompt string
	}{
		{name: "triage_template", prompt: triageInstruction(cfg.Name)},
		{name: "agy_triage", prompt: agyTriage},
	}

	wantSubstrings := []string{
		"in-repo review/instruction/ownership configuration",
		"repo instruction files like `AGENTS.md`/`CLAUDE.md`/`GEMINI.md`, `.agents/`, `CODEOWNERS` outside `.github/`, or `.coderabbit.yaml`/`.yml`",
		"default to opening as a held draft PR for owner review",
		"CI workflows or local IDE/CLI agent settings (such as `.github/`, `.claude/`, `.gemini/`, `.cursor/`, `.vscode/`)",
		"review/instruction/ownership configuration changes",
	}
	forbidSubstrings := []string{
		"changes to CI, security or review settings",
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, want := range wantSubstrings {
				if !strings.Contains(tc.prompt, want) {
					t.Errorf("prompt missing %q:\n%s", want, tc.prompt)
				}
			}
			for _, forbid := range forbidSubstrings {
				if strings.Contains(tc.prompt, forbid) {
					t.Errorf("prompt still contains %q:\n%s", forbid, tc.prompt)
				}
			}
		})
	}
}

func TestAgyPlanTargetsCaptureResolutionBoundsAndFiltering(t *testing.T) {
	t.Parallel()
	remote, upstream := makeRemoteRepo(t)
	// Add executable file, directory, symlink, and extra files to test TargetBlobs + bounds.
	if err := os.MkdirAll(filepath.Join(upstream, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	execFile := filepath.Join(upstream, "sub", "tool.sh")
	if err := os.WriteFile(execFile, []byte("#!/bin/sh\necho ok\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../main.go", filepath.Join(upstream, "sub", "link.go")); err != nil {
		t.Fatal(err)
	}
	for i := range task.MaxPlanTargets + 3 {
		name := fmt.Sprintf("sub/file%02d.go", i)
		if err := os.WriteFile(filepath.Join(upstream, name), []byte(fmt.Sprintf("package sub\n// %d\n", i)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	runGit(t, upstream, "add", "-A")
	runGit(t, upstream, "commit", "-q", "-m", "add targets fixture")
	runGit(t, upstream, "push", "-q", "origin", "main")

	wantHead := runGitOutput(t, upstream, "rev-parse", "HEAD")

	root := t.TempDir()
	ly, err := layout.New(filepath.Join(root, "work"), filepath.Join(root, "state"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := repoconfig.Config{Name: "demo", CloneURL: "file://" + remote, BaseBranch: "main"}
	synTok := "gh" + "p_" + strings.Repeat("a", 36)

	var respJSON string
	var seenSchemas []string
	a := &Agy{
		Layout: ly,
		Repos:  func(string) (repoconfig.Config, error) { return cfg, nil },
		Run: func(_ context.Context, _, _, _, schemaPath string, _ time.Duration, _ bool) (agy.Run, error) {
			sb, serr := os.ReadFile(schemaPath)
			if serr != nil {
				t.Fatal(serr)
			}
			seenSchemas = append(seenSchemas, string(sb))
			body := fmt.Sprintf(`{"conversation_id":"c-1","status":"SUCCESS","structured_output":%s}`, respJSON)
			return agy.Parse(agy.Run{Stdout: []byte(body)}), nil
		},
	}
	in := Input{ID: "KW-99", Key: "KW-99", Repo: "demo", Title: "Plan targets", Body: "Test", Kind: "feature", Risk: "low"}

	// 1. TargetPlanStage resolves blobs, keeps new_file misses, and drops invalid/non-blob/hallucinated/credential entries.
	longWhy := strings.Repeat("w", task.MaxPlanTargetWhy+50)
	longSym := strings.Repeat("S", task.MaxPlanTargetSymbol+30)
	manySyms := make([]string, 0, task.MaxPlanTargetSymbols+5)
	manySyms = append(manySyms, "Main\nFunc", "Main Func", "  ", longSym)
	for i := range task.MaxPlanTargetSymbols + 2 {
		manySyms = append(manySyms, fmt.Sprintf("Sym%02d", i))
	}
	rawTargets := []map[string]any{
		{"path": "./main.go", "symbols": manySyms, "why": "edit\tmain\n" + longWhy, "new_file": true},
		{"path": "main.go", "symbols": []string{"Dup"}, "why": "duplicate path"},
		{"path": "sub/tool.sh", "symbols": []string{"run"}, "why": "executable script"},
		{"path": "sub/new_planned.go", "symbols": []string{"NewHelper"}, "why": "planned new file", "new_file": true},
		{"path": "sub/hallucinated.go", "symbols": []string{"Ghost"}, "why": "does not exist", "new_file": false},
		{"path": "sub", "symbols": []string{"Dir"}, "why": "directory", "new_file": true},
		{"path": "sub/link.go", "symbols": []string{"Sym"}, "why": "symlink", "new_file": true},
		{"path": "../escape.go", "symbols": []string{"Esc"}, "why": "escape"},
		{"path": "/etc/passwd", "symbols": []string{"Abs"}, "why": "abs"},
		{"path": ".git/config", "symbols": []string{"Git"}, "why": "git"},
		{"path": "sub/file00.go", "symbols": []string{"tok=" + synTok}, "why": "cred in sym"},
		{"path": "sub/file01.go", "symbols": []string{"OK"}, "why": "cred " + synTok},
		{"path": "sub/" + synTok + ".go", "symbols": []string{"OK"}, "why": "cred in path", "new_file": true},
	}
	outObj, err := json.Marshal(map[string]any{"plan": "1. Edit main.go", "questions": []string{}, "targets": rawTargets})
	if err != nil {
		t.Fatal(err)
	}
	respJSON = string(outObj)

	pr, sr, err := a.TargetPlanStage(context.Background(), in)
	if err != nil || sr == nil {
		t.Fatalf("TargetPlanStage() = %+v, %+v, %v", pr, sr, err)
	}
	if pr.PlanBaseSHA != wantHead {
		t.Fatalf("PlanBaseSHA = %q, want %q", pr.PlanBaseSHA, wantHead)
	}
	if len(pr.Targets) != 3 {
		t.Fatalf("Targets len = %d (%+v), want 3 (main.go, sub/tool.sh, sub/new_planned.go)", len(pr.Targets), pr.Targets)
	}
	if pr.Targets[0].Path != "main.go" || len(pr.Targets[0].BlobSHA) != 40 || len(pr.Targets[0].Symbols) != task.MaxPlanTargetSymbols || pr.Targets[0].Symbols[0] != "Main Func" || len(pr.Targets[0].Symbols[1]) != task.MaxPlanTargetSymbol || len(pr.Targets[0].Why) != task.MaxPlanTargetWhy {
		t.Fatalf("Targets[0] = %+v", pr.Targets[0])
	}
	if pr.Targets[1].Path != "sub/tool.sh" || len(pr.Targets[1].BlobSHA) != 40 {
		t.Fatalf("Targets[1] = %+v", pr.Targets[1])
	}
	if pr.Targets[2].Path != "sub/new_planned.go" || pr.Targets[2].BlobSHA != "" {
		t.Fatalf("Targets[2] = %+v; want empty BlobSHA for planned new file", pr.Targets[2])
	}
	if !strings.Contains(seenSchemas[0], `"targets"`) {
		t.Fatalf("planJSONSchema missing targets property: %s", seenSchemas[0])
	}

	// 2. TargetPlanStage caps Targets at MaxPlanTargets.
	overflow := make([]map[string]any, 0, task.MaxPlanTargets+3)
	for i := range task.MaxPlanTargets + 3 {
		overflow = append(overflow, map[string]any{"path": fmt.Sprintf("sub/file%02d.go", i), "symbols": []string{"F"}})
	}
	overObj, err := json.Marshal(map[string]any{
		"plan": "1. Update sub files", "questions": []string{}, "targets": overflow,
	})
	if err != nil {
		t.Fatal(err)
	}
	respJSON = string(overObj)
	over, _, err := a.TargetPlanStage(context.Background(), in)
	if err != nil {
		t.Fatalf("TargetPlanStage(overflow) = %v", err)
	}
	if over.PlanBaseSHA != wantHead || len(over.Targets) != task.MaxPlanTargets {
		t.Fatalf("overflow PlanBaseSHA=%q len(Targets)=%d, want %q and %d", over.PlanBaseSHA, len(over.Targets), wantHead, task.MaxPlanTargets)
	}

	// Omitting targets altogether remains backward-compatible and still records PlanBaseSHA.
	respJSON = `{"plan":"1. Edit main.go","questions":[]}`
	noTargets, _, err := a.TargetPlanStage(context.Background(), in)
	if err != nil || noTargets.PlanBaseSHA != wantHead || len(noTargets.Targets) != 0 {
		t.Fatalf("no-targets TargetPlanStage() = %+v, %v", noTargets, err)
	}

	// Optional target lookup failure drops hints without failing or discarding the plan.
	brokenRepo := gitx.Repo{WorkTree: t.TempDir(), GitDir: filepath.Join(t.TempDir(), "missing")}
	if got := resolvePlanTargets(context.Background(), brokenRepo, wantHead, []rawPlanTarget{{Path: "main.go", Symbols: []string{"Main"}}}); len(got) != 0 {
		t.Fatalf("resolvePlanTargets(brokenRepo) = %+v, want nil", got)
	}
}

func TestAgyContextStagingAndFencing(t *testing.T) {
	t.Parallel()
	stageDir, err := os.MkdirTemp("/tmp", "agy-ctx-test-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(stageDir)

	in := Input{
		ID:    "KW-1",
		Key:   "KW-1",
		Title: "Fix layout",
		Body:  "Check attached screenshot",
		Repo:  "demo",
		Context: &ctxbundle.Bundle{
			Version:  1,
			RecordID: "KW-1",
			Items:    []ctxbundle.Item{{ID: "c1", Kind: "comment", Author: "alice", Body: "see attached"}},
			Attachments: []ctxbundle.Attachment{
				{Name: "aaaaaaaaaaaa-shot.png", OrigName: "shot.png", Kind: "image", MIME: "image/png", Size: 10, SHA256: strings.Repeat("a", 64)},
			},
		},
	}
	a := &Agy{
		Layout: layout.Layout{State: t.TempDir(), Work: t.TempDir()},
		StageContext: func(recordID string, b ctxbundle.Bundle) (string, error) {
			return stageDir, nil
		},
	}
	cleanup, settings, err := a.stageInputContext(&in)
	if err != nil {
		t.Fatalf("stageInputContext = %v", err)
	}
	defer cleanup()
	if !strings.Contains(settings, "read_file(") || !strings.Contains(settings, "write_file(*)") {
		t.Fatalf("unexpected settings = %s", settings)
	}
	msg := fencedMessage(in, "plan", "FIXED")
	if !strings.Contains(msg, "<<<CONTEXT-FIXED") || !strings.Contains(msg, filepath.Join(stageDir, "aaaaaaaaaaaa-shot.png")) {
		t.Fatalf("fencedMessage missing staged context:\n%s", msg)
	}

	// StageContext failure (e.g. SHA-256 mismatch) fails closed instead of silently clearing context.
	aFail := *a
	aFail.StageContext = func(string, ctxbundle.Bundle) (string, error) {
		return "", errors.New("attachment aaaaaaaaaaaa-shot.png sha256 mismatch")
	}
	inFail := in
	if _, _, err := aFail.stageInputContext(&inFail); err == nil || !strings.Contains(err.Error(), "sha256 mismatch") {
		t.Fatalf("stageInputContext(error) = %v, want sha256 mismatch error", err)
	}
}

func TestAgySharedCheckoutHydrationAndReadOnlyCheck(t *testing.T) {
	t.Parallel()
	remote, _ := makeRemoteRepo(t)
	root := t.TempDir()
	ly, err := layout.New(filepath.Join(root, "work"), filepath.Join(root, "state"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := repoconfig.Config{Name: "demo", CloneURL: "file://" + remote, BaseBranch: "main"}
	sha := strings.Repeat("a", 64)

	var nilAgy *Agy
	if nilAgy.HandlesHydration() || (&Agy{}).HandlesHydration() {
		t.Fatal("HandlesHydration = true when Hydrate is nil")
	}

	var seenReq HydrateRequest
	var seenPrompt string
	hydrateCalls := 0
	stageCalls := 0
	var mutateCheckout bool
	a := &Agy{
		Layout: ly,
		Repos:  func(string) (repoconfig.Config, error) { return cfg, nil },
		StageContext: func(_ string, b ctxbundle.Bundle) (string, error) {
			stageCalls++
			d, derr := os.MkdirTemp("/tmp", "agy-ctx-shared-")
			if derr != nil {
				return "", derr
			}
			t.Cleanup(func() { _ = os.RemoveAll(d) })
			return d, nil
		},
		Hydrate: func(_ context.Context, req HydrateRequest) (*ctxbundle.Bundle, *StageRun, string, error) {
			hydrateCalls++
			seenReq = req
			if mutateCheckout {
				_ = os.WriteFile(filepath.Join(req.Checkout, "dirty.txt"), []byte("bad"), 0o600)
			}
			updated := &ctxbundle.Bundle{
				Version:  1,
				RecordID: req.Input.ID,
				Items: []ctxbundle.Item{
					{ID: "comment-1", Kind: "comment", Source: "jira", Title: "Comment #1", Body: "NATIVE_COMMENT_FACT"},
					{ID: "mcp-1", Kind: "mcp", Source: "mcp:docs/search_docs", Title: "Hydrated Shared Fact", Body: "SHARED_MCP_FACT"},
				},
				Attachments: []ctxbundle.Attachment{
					{Name: "01-native.md", SourceID: "overflow:comment-1", Kind: "text", SHA256: sha},
					{Name: "02-mcp.md", SourceID: "overflow:mcp-1", Kind: "text", SHA256: sha},
				},
			}
			return updated, &StageRun{
				Model:        task.Model{ID: task.DefaultHydratorModel},
				Rounds:       1,
				Usage:        task.Usage{Input: 40, Output: 10},
				AgentSeconds: 0.8,
				FinishedAt:   time.Now().UTC(),
				Why:          "the built-in default",
			}, "hydrated", nil
		},
		Run: func(_ context.Context, _, prompt, _, _ string, _ time.Duration, _ bool) (agy.Run, error) {
			seenPrompt = prompt
			return agy.Parse(agy.Run{Stdout: []byte(`{"conversation_id":"c-1","status":"SUCCESS","usage":{"input_tokens":100,"output_tokens":20},"structured_output":{"plan":"1. Edit main.go","questions":[]}}`)}), nil
		},
	}
	if !a.HandlesHydration() {
		t.Fatal("HandlesHydration = false when Hydrate is set")
	}

	// RouteStage never invokes Hydrate or StageContext and omits hydrated context even when supplied.
	var routePrompt string
	aRoute := *a
	aRoute.Run = func(_ context.Context, _, prompt, _, _ string, _ time.Duration, _ bool) (agy.Run, error) {
		routePrompt = prompt
		return agy.Parse(agy.Run{Stdout: []byte(`{"conversation_id":"c-r","status":"SUCCESS","structured_output":{"repos":["demo"]}}`)}), nil
	}
	routed, _, err := aRoute.RouteStage(context.Background(), Input{
		ID:    "KW-119",
		Key:   "KW-119",
		Title: "Route hydration free",
		Body:  "Route body",
		Context: &ctxbundle.Bundle{
			Version:     1,
			RecordID:    "KW-119",
			Items:       []ctxbundle.Item{{ID: "c1", Kind: "comment", Body: "SHOULD_NOT_APPEAR"}},
			Attachments: []ctxbundle.Attachment{{Name: "01-a.log", SourceID: "jira:1", Kind: "text", SHA256: sha}},
		},
	}, []repoconfig.Config{cfg, {Name: "other", CloneURL: "file://" + remote, BaseBranch: "main"}})
	if err != nil || len(routed) != 1 || routed[0] != "demo" {
		t.Fatalf("RouteStage = (%v, %v), want [demo]", routed, err)
	}
	if hydrateCalls != 0 || stageCalls != 0 || strings.Contains(routePrompt, "SHOULD_NOT_APPEAR") || strings.Contains(routePrompt, "<<<CONTEXT-") {
		t.Fatalf("RouteStage leaked hydration: hydrateCalls=%d stageCalls=%d prompt=%s", hydrateCalls, stageCalls, routePrompt)
	}

	in := Input{
		ID:           "KW-119",
		Key:          "KW-119",
		Repo:         "demo",
		Kind:         "feature",
		Risk:         "low",
		Title:        "Shared checkout hydration",
		Body:         "Test",
		HydrateScope: HydrateScopePlan,
	}
	pr, sr, err := a.TargetPlanStage(context.Background(), in)
	if err != nil {
		t.Fatalf("TargetPlanStage = %v", err)
	}
	if pr.Plan == "" || sr == nil || sr.HydrateRun == nil || sr.HydrateOutcome != "hydrated" {
		t.Fatalf("TargetPlanStage result = (%+v, %+v)", pr, sr)
	}
	if seenReq.Scope != HydrateScopePlan || seenReq.Checkout == "" || len(seenReq.BaseSHA) != 40 || seenReq.CloneURL != cfg.CloneURL || len(seenReq.RepoFiles) == 0 {
		t.Fatalf("HydrateRequest = %+v, want 40-char baseSHA and cloneURL=%q", seenReq, cfg.CloneURL)
	}
	if hydrateCalls != 1 || stageCalls != 1 {
		t.Fatalf("hydrateCalls=%d stageCalls=%d, want 1 and 1 (single post-hydration staging)", hydrateCalls, stageCalls)
	}
	if !strings.Contains(seenPrompt, "NATIVE_COMMENT_FACT") || !strings.Contains(seenPrompt, "SHARED_MCP_FACT") {
		t.Fatalf("planner prompt missing unified native + MCP facts:\n%s", seenPrompt)
	}

	// Mutating the shared checkout during Hydrate is caught by checkReadOnly before planning starts.
	mutateCheckout = true
	_, srDirty, err := a.TargetPlanStage(context.Background(), in)
	if err == nil || !strings.Contains(err.Error(), "modified files") {
		t.Fatalf("dirty Hydrate = %v, want read-only violation error", err)
	}
	if srDirty == nil || srDirty.HydrateRun == nil {
		t.Fatalf("dirty Hydrate lost HydrateRun telemetry: %+v", srDirty)
	}
	mutateCheckout = false

	// Default HydrateOutcome when Hydrate leaves outcome empty (both nil error and soft error).
	aDefault := *a
	aDefault.Hydrate = func(_ context.Context, _ HydrateRequest) (*ctxbundle.Bundle, *StageRun, string, error) {
		return nil, &StageRun{Model: task.Model{ID: task.DefaultHydratorModel}, Rounds: 1, FinishedAt: time.Now().UTC()}, "", nil
	}
	if _, srDef, err := aDefault.TargetPlanStage(context.Background(), in); err != nil || srDef == nil || srDef.HydrateOutcome != "hydrated" {
		t.Fatalf("default hydrated outcome = (%+v, %v)", srDef, err)
	}
	aDefault.Hydrate = func(_ context.Context, _ HydrateRequest) (*ctxbundle.Bundle, *StageRun, string, error) {
		return nil, &StageRun{Model: task.Model{ID: task.DefaultHydratorModel}, Rounds: 1, FinishedAt: time.Now().UTC()}, "", errors.New("soft mcp failure")
	}
	if _, srSoft, err := aDefault.TargetPlanStage(context.Background(), in); err != nil || srSoft == nil || srSoft.HydrateOutcome != "failed" {
		t.Fatalf("soft error outcome = (%+v, %v)", srSoft, err)
	}

	// Cancelled context during Hydrate aborts before planning while preserving HydrateRun.
	cancelCtx, cancel := context.WithCancel(context.Background())
	aCancel := *a
	aCancel.Hydrate = func(_ context.Context, _ HydrateRequest) (*ctxbundle.Bundle, *StageRun, string, error) {
		cancel()
		return nil, &StageRun{Model: task.Model{ID: task.DefaultHydratorModel}, Rounds: 1, FinishedAt: time.Now().UTC()}, "", context.Canceled
	}
	if _, srCancel, err := aCancel.TargetPlanStage(cancelCtx, in); !errors.Is(err, context.Canceled) || srCancel == nil || srCancel.HydrateRun == nil {
		t.Fatalf("cancelled Hydrate = (%+v, %v), want context.Canceled with HydrateRun", srCancel, err)
	}

	// Post-hydration StageContext error (e.g. SHA-256 mismatch) fails closed with HydrateRun attached.
	aStageFail := *a
	aStageFail.StageContext = func(_ string, _ ctxbundle.Bundle) (string, error) {
		return "", errors.New("attachment 02-mcp.md sha256 mismatch")
	}
	if _, srFail, err := aStageFail.TargetPlanStage(context.Background(), in); err == nil || !strings.Contains(err.Error(), "sha256 mismatch") || srFail == nil || srFail.HydrateRun == nil {
		t.Fatalf("StageContext error = (%+v, %v), want sha256 mismatch with HydrateRun", srFail, err)
	}

	// Post-hydration settings error propagates with HydrateRun attached.
	aStageErr := *a
	aStageErr.StageContext = func(_ string, _ ctxbundle.Bundle) (string, error) {
		return filepath.Join(root, "bad(dir)"), nil
	}
	if _, srStage, err := aStageErr.TargetPlanStage(context.Background(), in); err == nil || !strings.Contains(err.Error(), "invalid read-only dir") || srStage == nil || srStage.HydrateRun == nil {
		t.Fatalf("stage settings error = (%+v, %v)", srStage, err)
	}

	// Nil planProgress.reset is a safe no-op.
	var nilProg *planProgress
	nilProg.reset()
}

func TestStageMaxTokens(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		stage string
		max   int64
		want  int64
	}{
		{"route default", "route", 0, DefaultRouteMaxTokens},
		{"triage default", "triage", 0, DefaultTriageMaxTokens},
		{"plan default", "plan", 0, DefaultPlanMaxTokens},
		{"unknown default", "other", 0, DefaultPlanMaxTokens},
		{"clamped smaller budget", "plan", 100_000, 100_000},
		{"larger budget keeps stage default", "route", 900_000, DefaultRouteMaxTokens},
	}
	for _, tc := range cases {
		cfg := repoconfig.Config{Budget: task.Budget{MaxTokens: tc.max}}
		if got := stageMaxTokens(tc.stage, cfg); got != tc.want {
			t.Errorf("%s: stageMaxTokens(%q, %d) = %d, want %d", tc.name, tc.stage, tc.max, got, tc.want)
		}
	}
}

func TestAgyRouteStageIgnoresFirstRepoBudget(t *testing.T) {
	remote1, _ := makeRemoteRepo(t)
	remote2, _ := makeRemoteRepo(t)
	bin := t.TempDir()
	// Emit step usage above repos[0]'s 10,000 budget but well below DefaultRouteMaxTokens (250,000).
	script := strings.Join([]string{
		"#!/bin/sh",
		`printf '{"event":"init","conversation_id":"c-route"}\n'`,
		`printf '{"event":"step_update","step_index":0,"step_type":"tool_call","tool_name":"read_file","path":"main.go","state":"DONE","usage":{"input_tokens":15000,"output_tokens":1000,"total_tokens":16000}}\n'`,
		`printf '{"event":"result","result":{"conversation_id":"c-route","status":"SUCCESS","finished_reason":"STOP","usage":{"input_tokens":15000,"output_tokens":1000,"total_tokens":16000},"structured_output":{"repos":["beta"]}}}\n'`,
		"",
	}, "\n")
	if err := os.WriteFile(filepath.Join(bin, "agy"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	root := t.TempDir()
	ly, err := layout.New(filepath.Join(root, "work"), filepath.Join(root, "state"))
	if err != nil {
		t.Fatal(err)
	}
	cfgSmall := repoconfig.Config{Name: "alpha", CloneURL: "file://" + remote1, BaseBranch: "main", Budget: task.Budget{MaxTokens: 10_000}}
	cfgLarge := repoconfig.Config{Name: "beta", CloneURL: "file://" + remote2, BaseBranch: "main", Budget: task.Budget{MaxTokens: 500_000}}
	a := &Agy{Layout: ly, Sandbox: true}
	routed, sr, err := a.RouteStage(context.Background(), Input{ID: "KW-9", Key: "KW-9", Title: "Route"}, []repoconfig.Config{cfgSmall, cfgLarge})
	if err != nil {
		t.Fatalf("RouteStage() error = %v (must not be clamped to repos[0].Budget.MaxTokens)", err)
	}
	if len(routed) != 1 || routed[0] != "beta" || sr == nil || sr.Usage.Input != 15_000 {
		t.Fatalf("RouteStage() = (%v, %+v), want ([beta], input=15000)", routed, sr)
	}
}

func TestAgyRouteStageBareMirrorZeroCheckoutAndNoTools(t *testing.T) {
	remote1, _ := makeRemoteRepo(t)
	remote2, _ := makeRemoteRepo(t)
	root := t.TempDir()
	ly, err := layout.New(filepath.Join(root, "work"), filepath.Join(root, "state"))
	if err != nil {
		t.Fatal(err)
	}
	// Populate cached bare mirrors for both repos so RouteStage takes the fast path.
	copies := gitx.Copies{
		Dir:   filepath.Join(ly.State, "copies"),
		Locks: filepath.Join(ly.State, layout.LocksDir),
	}
	for i, remote := range []string{remote1, remote2} {
		tmp := t.TempDir()
		r := gitx.Repo{WorkTree: filepath.Join(tmp, fmt.Sprintf("wt-%d", i)), GitDir: filepath.Join(tmp, fmt.Sprintf("gd-%d", i))}
		if err := copies.Clone(context.Background(), "file://"+remote, "main", r); err != nil {
			t.Fatal(err)
		}
	}

	argsLog := filepath.Join(t.TempDir(), "args.txt")
	bin := t.TempDir()
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$@" > %q
printf '{"event":"result","result":{"conversation_id":"c-meta","status":"SUCCESS","finished_reason":"STOP","usage":{"input_tokens":500,"output_tokens":50},"structured_output":{"repos":["beta"]}}}\n'
`, argsLog)
	if err := os.WriteFile(filepath.Join(bin, "agy"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	cloneCalls := 0
	var seenStage string
	var seenCfg repoconfig.Config
	cfgAlpha := repoconfig.Config{Name: "alpha", CloneURL: "file://" + remote1, BaseBranch: "main", Model: "repo-alpha-only"}
	cfgBeta := repoconfig.Config{Name: "beta", CloneURL: "file://" + remote2, BaseBranch: "main"}
	a := &Agy{
		Layout:  ly,
		Sandbox: true,
		StageModelWhy: func(stage string, _ Input, cfg repoconfig.Config) (string, string, error) {
			seenStage = stage
			seenCfg = cfg
			return "gemini-helium-high", "the route model", nil
		},
		RouteMeta: RouteMetadataFromCopies(copies),
		CloneConfig: func(_ context.Context, _ repoconfig.Config, _ gitx.Repo) error {
			cloneCalls++
			return errors.New("clone must not be called when mirrors exist")
		},
	}
	routed, sr, err := a.RouteStage(context.Background(), Input{ID: "KW-22", Key: "KW-22", Title: "Update beta"}, []repoconfig.Config{cfgAlpha, cfgBeta})
	if err != nil {
		t.Fatalf("RouteStage(zero-checkout) error = %v", err)
	}
	if cloneCalls != 0 {
		t.Fatalf("cloneCalls = %d, want 0 on bare-mirror fast path", cloneCalls)
	}
	if seenStage != "route" || seenCfg.Name != "" || seenCfg.Model != "" {
		t.Fatalf("StageModelWhy saw stage=%q cfg=%+v, want stage=route and empty cfg", seenStage, seenCfg)
	}
	if len(routed) != 1 || routed[0] != "beta" || sr == nil || sr.Model.ID != "gemini-helium-high" || sr.Why != "the route model" {
		t.Fatalf("RouteStage() = (%v, %+v)", routed, sr)
	}
	rawArgs, err := os.ReadFile(argsLog)
	if err != nil {
		t.Fatal(err)
	}
	argsText := string(rawArgs)
	if !strings.Contains(argsText, agy.NoToolsSettings()) {
		t.Fatalf("RouteStage fast path did not pass agy.NoToolsSettings():\n%s", argsText)
	}
	if !strings.Contains(argsText, "<<<REPO-FILES-") {
		t.Fatalf("RouteStage fast path prompt missing REPO-FILES:\n%s", argsText)
	}
	if strings.Contains(argsText, "Use these exact paths with `read_file`") {
		t.Fatalf("RouteStage zero-tool prompt must not instruct read_file:\n%s", argsText)
	}
}

func TestAgyRouteStageScrubsSecretsInSummariesAndFallsBackOnMissingMirror(t *testing.T) {
	synTok := "gh" + "p_" + strings.Repeat("z", 36)
	root := t.TempDir()
	ly, err := layout.New(filepath.Join(root, "work"), filepath.Join(root, "state"))
	if err != nil {
		t.Fatal(err)
	}
	var gotPrompt, gotModel string
	a := &Agy{
		Layout: ly,
		RouteMeta: func(_ context.Context, cfg repoconfig.Config) (gitx.RepoMetadata, bool) {
			return gitx.RepoMetadata{
				Files: []string{"README.md", "main.go"},
				Snippets: []gitx.RepoSnippet{
					{Path: "README.md", Content: "Repo " + cfg.Name + "\ntoken=" + synTok + "\n"},
				},
			}, true
		},
		Run: func(_ context.Context, _, prompt, model, _ string, _ time.Duration, _ bool) (agy.Run, error) {
			gotPrompt = prompt
			gotModel = model
			return agy.Run{
				Envelope: agy.Envelope{
					Status:           "SUCCESS",
					StructuredOutput: json.RawMessage(`{"repos":["alpha"]}`),
				},
			}, nil
		},
	}
	repos := []repoconfig.Config{
		{Name: "alpha", CloneURL: "file:///a", BaseBranch: "main", Model: "repo-alpha-override"},
		{Name: "beta", CloneURL: "file:///b", BaseBranch: "main"},
	}
	routed, _, err := a.RouteStage(context.Background(), Input{ID: "KW-23", Key: "KW-23", Title: "Alpha task"}, repos)
	if err != nil || len(routed) != 1 || routed[0] != "alpha" {
		t.Fatalf("RouteStage = (%v, %v)", routed, err)
	}
	if gotModel != task.DefaultRouteModel {
		t.Fatalf("default route model = %q, want %q (must ignore repos[0].Model)", gotModel, task.DefaultRouteModel)
	}
	if !strings.Contains(gotPrompt, "<<<REPO-SUMMARIES-") || strings.Contains(gotPrompt, synTok) {
		t.Fatalf("RouteStage prompt must fence and redact REPO-SUMMARIES:\n%s", gotPrompt)
	}

	// If any repo lacks a mirror, RouteStage falls back to cloneRepo.
	remote1, _ := makeRemoteRepo(t)
	remote2, _ := makeRemoteRepo(t)
	fallbackClones := 0
	aFallback := &Agy{
		Layout: ly,
		RouteMeta: func(_ context.Context, cfg repoconfig.Config) (gitx.RepoMetadata, bool) {
			if cfg.Name == "beta" {
				return gitx.RepoMetadata{}, false
			}
			return gitx.RepoMetadata{Files: []string{"main.go"}}, true
		},
		Clone: func(ctx context.Context, url, branch string, repo gitx.Repo) error {
			fallbackClones++
			return gitx.Clone(ctx, url, branch, repo)
		},
		Run: func(_ context.Context, _, prompt, _, _ string, _ time.Duration, _ bool) (agy.Run, error) {
			gotPrompt = prompt
			return agy.Run{
				Envelope: agy.Envelope{
					Status:           "SUCCESS",
					StructuredOutput: json.RawMessage(`{"repos":["beta"]}`),
				},
			}, nil
		},
	}
	routed2, _, err := aFallback.RouteStage(context.Background(), Input{ID: "KW-24", Key: "KW-24", Title: "Beta task"}, []repoconfig.Config{
		{Name: "alpha", CloneURL: "file://" + remote1, BaseBranch: "main"},
		{Name: "beta", CloneURL: "file://" + remote2, BaseBranch: "main"},
	})
	if err != nil || len(routed2) != 1 || routed2[0] != "beta" || fallbackClones != 2 {
		t.Fatalf("RouteStage fallback = (%v, %v, clones=%d), want ([beta], nil, clones=2)", routed2, err, fallbackClones)
	}
	if !strings.Contains(gotPrompt, "Each configured repository is checked out in its own subdirectory") {
		t.Fatalf("fallback prompt missing checkout phrasing:\n%s", gotPrompt)
	}

	// Cover StageModelWhy error, fast-path run error, and summary formatting edge cases.
	aErr := &Agy{
		Layout: ly,
		StageModelWhy: func(string, Input, repoconfig.Config) (string, string, error) {
			return "", "", errors.New("model boom")
		},
	}
	if _, _, err := aErr.RouteStage(context.Background(), Input{ID: "KW-25"}, repos); err == nil || !strings.Contains(err.Error(), "choose route model") {
		t.Fatalf("StageModelWhy error = %v, want choose route model error", err)
	}
	aRunErr := &Agy{
		Layout: ly,
		RouteMeta: func(context.Context, repoconfig.Config) (gitx.RepoMetadata, bool) {
			return gitx.RepoMetadata{Files: []string{"main.go"}}, true
		},
		Run: func(context.Context, string, string, string, string, time.Duration, bool) (agy.Run, error) {
			return agy.Run{}, errors.New("agy boom")
		},
	}
	if _, _, err := aRunErr.RouteStage(context.Background(), Input{ID: "KW-26"}, repos); err == nil || !strings.Contains(err.Error(), "agy boom") {
		t.Fatalf("fast-path Run error = %v, want agy boom", err)
	}
	if got := formatRouteRepoSummaries(nil, nil); got != "" {
		t.Fatalf("formatRouteRepoSummaries(nil) = %q, want empty", got)
	}
	bigSnips := make([]gitx.RepoSnippet, 0, 12)
	bigSnips = append(bigSnips, gitx.RepoSnippet{Path: "README-" + synTok + ".md", Content: "should skip"})
	bigSnips = append(bigSnips, gitx.RepoSnippet{Path: "empty.md", Content: "   "})
	for i := range 10 {
		bigSnips = append(bigSnips, gitx.RepoSnippet{
			Path:    fmt.Sprintf("doc-%d.md", i),
			Content: strings.Repeat("a", maxRouteSnippetBytes+200),
		})
	}
	summary := formatRouteRepoSummaries([]string{"alpha"}, map[string][]gitx.RepoSnippet{"alpha": bigSnips})
	if len(summary) == 0 || len(summary) > maxRouteSummariesBytes || strings.Contains(summary, synTok) {
		t.Fatalf("formatRouteRepoSummaries cap/scrub failed: len=%d", len(summary))
	}
	// Round-robin fairness: later repo's README appears even when earlier repos have many large manifests.
	rrByRepo := map[string][]gitx.RepoSnippet{
		"alpha": make([]gitx.RepoSnippet, 0, 8),
		"beta":  make([]gitx.RepoSnippet, 0, 8),
		"gamma": {{Path: "README.md", Content: "GAMMA_UNIQUE_README"}},
	}
	for i := range 8 {
		rrByRepo["alpha"] = append(rrByRepo["alpha"], gitx.RepoSnippet{Path: fmt.Sprintf("a-%d.md", i), Content: strings.Repeat("a", maxRouteSnippetBytes)})
		rrByRepo["beta"] = append(rrByRepo["beta"], gitx.RepoSnippet{Path: fmt.Sprintf("b-%d.md", i), Content: strings.Repeat("b", maxRouteSnippetBytes)})
	}
	rrSummary := formatRouteRepoSummaries([]string{"alpha", "beta", "gamma"}, rrByRepo)
	if !strings.Contains(rrSummary, "GAMMA_UNIQUE_README") {
		t.Fatalf("round-robin summary starved gamma:\n%s", rrSummary)
	}
	// Boundary-straddling secret at byte 1485..1525 is redacted BEFORE clipping to maxRouteSnippetBytes.
	straddle := strings.Repeat("x", maxRouteSnippetBytes-15) + synTok + " trailing"
	straddleOut := formatRouteRepoSummaries([]string{"alpha"}, map[string][]gitx.RepoSnippet{
		"alpha": {{Path: "README.md", Content: straddle}},
	})
	if strings.Contains(straddleOut, synTok[:12]) {
		t.Fatalf("boundary-straddling secret leaked into route summary: %q", straddleOut)
	}
	// Embedded URL credentials in root files are redacted line-by-line while keeping clean lines.
	userInfoOut := formatRouteRepoSummaries([]string{"alpha"}, map[string][]gitx.RepoSnippet{
		"alpha": {{Path: "README.md", Content: "Service Alpha\nRegistry: https://ci-user:secretpass@artifactory.corp/simple\nClean footer"}},
	})
	if strings.Contains(userInfoOut, "secretpass") || !strings.Contains(userInfoOut, "Service Alpha") || !strings.Contains(userInfoOut, "Clean footer") {
		t.Fatalf("URLUserinfo line redaction failed: %q", userInfoOut)
	}
	// Canceled ctx during collectRouteMeta must exit immediately without calling cloneRepo.
	cancelClones := 0
	canceledCtx, cancelFn := context.WithCancel(context.Background())
	aCancel := &Agy{
		Layout: ly,
		RouteMeta: func(context.Context, repoconfig.Config) (gitx.RepoMetadata, bool) {
			cancelFn()
			return gitx.RepoMetadata{}, false
		},
		CloneConfig: func(context.Context, repoconfig.Config, gitx.Repo) error {
			cancelClones++
			return nil
		},
	}
	if _, _, err := aCancel.RouteStage(canceledCtx, Input{ID: "KW-27"}, repos); !errors.Is(err, context.Canceled) || cancelClones != 0 {
		t.Fatalf("RouteStage(canceled) = (%v, clones=%d), want (context.Canceled, 0)", err, cancelClones)
	}
}

func TestAgyTriageNotesAndVerifiedRelevantFiles(t *testing.T) {
	synTok := strings.Join([]string{"gh", "p_"}, "") + strings.Repeat("a1B2", 9)

	// Unworkable triage clears Notes and RelevantFiles.
	declinedRaw := `{"workable":false,"kind":"other","risk":"high","reason":"out of scope","notes":"should clear","relevant_files":["main.go"]}`
	declined, err := parseTriageForConfig(declinedRaw, false)
	if err != nil {
		t.Fatalf("parseTriageForConfig(declined) = %v", err)
	}
	if declined.Notes != "" || len(declined.RelevantFiles) != 0 {
		t.Fatalf("declined triage kept notes/files: %+v", declined)
	}

	// Workable triage scrubs secret lines, bounds notes, and drops invalid/secret paths.
	longBody := "Keep clean finding.\nLeak: " + synTok + "\n" + strings.Repeat("x", maxTriageNotes+200)
	rawMap := map[string]any{
		"workable":       true,
		"kind":           "bugfix",
		"risk":           "low",
		"reason":         "small fix",
		"notes":          longBody,
		"relevant_files": []string{"main.go", "main.go", "../escape.go", "tok-" + synTok + ".go", "sub/helper.go"},
	}
	rawBytes, err := json.Marshal(rawMap)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := parseTriageForConfig(string(rawBytes), false)
	if err != nil {
		t.Fatalf("parseTriageForConfig(workable) = %v", err)
	}
	if strings.Contains(parsed.Notes, synTok) || !strings.Contains(parsed.Notes, "Keep clean finding.") {
		t.Fatalf("notes scrubbing failed: %q", parsed.Notes)
	}
	if len(parsed.Notes) > maxTriageNotes {
		t.Fatalf("notes length = %d, want <= %d", len(parsed.Notes), maxTriageNotes)
	}
	if len(parsed.RelevantFiles) != 2 || parsed.RelevantFiles[0] != "main.go" || parsed.RelevantFiles[1] != "sub/helper.go" {
		t.Fatalf("cleaned RelevantFiles = %v, want [main.go sub/helper.go]", parsed.RelevantFiles)
	}
	userInfoRaw := `{"workable":true,"kind":"bugfix","risk":"low","reason":"ok","notes":"See https://alice:secret@example.com/api"}`
	userInfoParsed, err := parseTriageForConfig(userInfoRaw, false)
	if err != nil {
		t.Fatalf("parseTriageForConfig(userinfo) = %v", err)
	}
	if strings.Contains(userInfoParsed.Notes, "alice:secret") || !strings.Contains(userInfoParsed.Notes, "url-userinfo") {
		t.Fatalf("parseTriageForConfig did not redact URLUserinfo: %q", userInfoParsed.Notes)
	}
	manyFiles := make([]string, 0, maxRawTargetCandidates+5)
	for i := range maxRawTargetCandidates + 5 {
		manyFiles = append(manyFiles, fmt.Sprintf("pkg/f%02d.go", i))
	}
	if got := cleanTriageRelevantFiles(manyFiles); len(got) != maxRawTargetCandidates {
		t.Fatalf("cleanTriageRelevantFiles cap = %d, want %d", len(got), maxRawTargetCandidates)
	}
	if got := resolveTriageRelevantFiles(context.Background(), gitx.Repo{}, "", nil); got != nil {
		t.Fatalf("resolveTriageRelevantFiles(nil) = %v, want nil", got)
	}
	// Multi-byte UTF-8 body at exact remaining-budget boundary does not emit a dangling header.
	var alphaFill []gitx.RepoSnippet
	used := 0
	for i := 0; ; i++ {
		p := fmt.Sprintf("a%d.md", i)
		hdr := fmt.Sprintf("### alpha — %s\n", p)
		sep := 0
		if used > 0 {
			sep = 2
		}
		target := maxRouteSummariesBytes - len("\n\n### beta — b.md\n") - 2
		need := target - used - sep - len(hdr)
		if need <= maxRouteSnippetBytes {
			alphaFill = append(alphaFill, gitx.RepoSnippet{Path: p, Content: strings.Repeat("a", need)})
			break
		}
		alphaFill = append(alphaFill, gitx.RepoSnippet{Path: p, Content: strings.Repeat("a", maxRouteSnippetBytes)})
		used += sep + len(hdr) + maxRouteSnippetBytes
	}
	mbOut := formatRouteRepoSummaries([]string{"alpha", "beta"}, map[string][]gitx.RepoSnippet{
		"alpha": alphaFill,
		"beta":  append(make([]gitx.RepoSnippet, len(alphaFill)-1), gitx.RepoSnippet{Path: "b.md", Content: "€€€"}),
	})
	if strings.Contains(mbOut, "### beta — b.md") {
		t.Fatalf("dangling header emitted when multi-byte body clipped to empty:\n%s", mbOut)
	}

	// End-to-end Agy.TriageStage verifies RelevantFiles strictly against TargetBlobs (regular files only).
	remote, _ := makeRemoteRepo(t)
	// Add a subdirectory and a symlink to the remote repo.
	work := t.TempDir()
	runGit(t, work, "clone", remote, ".")
	if err := os.MkdirAll(filepath.Join(work, "pkg"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, "pkg", "real.go"), []byte("package pkg\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("main.go", filepath.Join(work, "link.go")); err != nil {
		t.Fatal(err)
	}
	runGit(t, work, "add", ".")
	runGit(t, work, "commit", "-m", "add pkg and symlink")
	runGit(t, work, "push", "origin", "HEAD:main")

	root := t.TempDir()
	ly, err := layout.New(filepath.Join(root, "work"), filepath.Join(root, "state"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := repoconfig.Config{Name: "demo", CloneURL: "file://" + remote, BaseBranch: "main"}
	a := &Agy{
		Layout: ly,
		Repos:  func(string) (repoconfig.Config, error) { return cfg, nil },
		Run: func(context.Context, string, string, string, string, time.Duration, bool) (agy.Run, error) {
			return agy.Parse(agy.Run{
				Stdout: []byte(`{"conversation_id":"c-triage","status":"SUCCESS","structured_output":{"workable":true,"kind":"bugfix","risk":"low","reason":"clear bug","notes":"Found bug in pkg/real.go.","relevant_files":["pkg/real.go","pkg","link.go","nonexistent.go"]}}`),
			}), nil
		},
	}
	tr, _, err := a.TriageStage(context.Background(), Input{ID: "KW-TRIAGE-1", Key: "KW-TRIAGE-1", Repo: "demo", Title: "Bug"})
	if err != nil {
		t.Fatalf("TriageStage() = %v", err)
	}
	if tr.Notes != "Found bug in pkg/real.go." {
		t.Fatalf("TriageStage Notes = %q", tr.Notes)
	}
	if len(tr.RelevantFiles) != 1 || tr.RelevantFiles[0] != "pkg/real.go" {
		t.Fatalf("TriageStage verified RelevantFiles = %v, want [pkg/real.go] (must drop dir/symlink/missing)", tr.RelevantFiles)
	}
}
