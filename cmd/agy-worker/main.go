// Command agy-worker runs one task on this machine: it checks out the repo,
// lets agy make the change, verifies it with the repo's checks and a
// CodeRabbit review, and writes a result, a patch and logs.
//
//	agy-worker run --task task.json [--config config/repos]
//	               [--work ~/.agy-sdlc/work] [--state ~/.agy-sdlc/state]
//
// Exit codes: 0 ready for a PR, 2 needs a person, 1 failed.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/agy"
	"github.com/jkjamies/agy-sdlc/internal/coderabbit"
	"github.com/jkjamies/agy-sdlc/internal/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/run"
	"github.com/jkjamies/agy-sdlc/internal/task"
)

const defaultModel = "gemini-3.8-flash-high"

func main() {
	if len(os.Args) < 2 || os.Args[1] != "run" {
		fmt.Fprintln(os.Stderr, "usage: agy-worker run --task FILE [--config DIR] [--work DIR] [--state DIR] [--sandbox=true]")
		os.Exit(1)
	}
	code, err := runCmd(os.Args[2:])
	if err != nil {
		fmt.Fprintln(os.Stderr, "agy-worker:", err)
	}
	os.Exit(code)
}

func runCmd(args []string) (int, error) {
	home, _ := os.UserHomeDir()
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	taskPath := fs.String("task", "", "task JSON file")
	configDir := fs.String("config", "config/repos", "directory of repo configs")
	workRoot := fs.String("work", filepath.Join(home, ".agy-sdlc", "work"), "checkouts; agy must be allowed to write here and nowhere else")
	stateRoot := fs.String("state", filepath.Join(home, ".agy-sdlc", "state"), "git directories and outputs; must be outside --work")
	sandbox := fs.Bool("sandbox", true, "run agy with --sandbox")
	if err := fs.Parse(args); err != nil {
		return 1, err
	}
	if *taskPath == "" {
		return 1, errors.New("--task is required")
	}

	t, err := task.Load(*taskPath)
	if err != nil {
		return 1, err
	}
	cfg, err := repoconfig.Load(*configDir, t.Repo)
	if err != nil {
		return 1, err
	}
	layout := run.Layout{Work: filepath.Clean(*workRoot), State: filepath.Clean(*stateRoot)}
	if rel, err := filepath.Rel(layout.Work, layout.State); err == nil && !strings.HasPrefix(rel, "..") {
		return 1, errors.New("--state must not be inside --work, where agy can write")
	}
	schemaDir := filepath.Join(layout.State, "schemas")
	if err := os.MkdirAll(schemaDir, 0o700); err != nil {
		return 1, err
	}
	schemaPath := filepath.Join(schemaDir, "agent-report.json")
	if err := os.WriteFile(schemaPath, []byte(agy.ReportSchema), 0o600); err != nil {
		return 1, err
	}

	model := t.Budget.Model
	if model == "" {
		model = cfg.Model
	}
	if model == "" {
		model = defaultModel
	}
	agent := agy.Runner{
		Bin: "agy", Model: model, Timeout: time.Duration(t.Budget.AgentTimeout),
		SchemaPath: schemaPath, Sandbox: *sandbox, Env: envFrom(cfg.Env),
	}
	reviewer := coderabbit.Runner{
		Bin: "coderabbit", Timeout: 40 * time.Minute,
		// Versions are pinned per machine; the CLI must not update mid-run.
		Env: []string{"CODERABBIT_CLI_DISABLE_AUTO_UPDATE=true"},
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	res, err := run.Execute(ctx, t, cfg, layout, run.DefaultDeps(agent, reviewer))
	if err != nil {
		return 1, fmt.Errorf("%s: %s, but result.json could not be written: %w", t.ID, res.Outcome, err)
	}

	out := layout.For(t.ID).Out
	fmt.Printf("%s: %s (%s)\n", t.ID, res.Outcome, res.Reason)
	fmt.Printf("rounds %d, reviews %d, tokens %d\n", len(res.Rounds), res.ReviewsUsed, res.TotalTokens)
	fmt.Printf("result: %s\n", filepath.Join(out, "result.json"))
	switch res.Outcome {
	case task.ReadyForPR:
		return 0, nil
	case task.NeedsHuman:
		return 2, nil
	default:
		return 1, nil
	}
}

func envFrom(m map[string]string) []string {
	var env []string
	for k, v := range m {
		env = append(env, k+"="+v)
	}
	return env
}
