package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/jkjamies/agy-sdlc/internal/app"
	"github.com/jkjamies/agy-sdlc/internal/flow"
	"github.com/jkjamies/agy-sdlc/internal/repoconfig"
)

// resolveCmd plans a fix round; it never runs the agent. The round itself
// is two more commands: run, as the worker's user, then publish.
func resolveCmd(args []string) (int, error) {
	fs, e := newFlags("resolve")
	repoName := fs.String("repo", "", "the repo's config name, such as kodalitywasm")
	number := fs.Int("pr", 0, "the pull request number")
	if err := fs.Parse(args); err != nil {
		return 1, err
	}
	if *repoName == "" || *number < 1 {
		return 1, errors.New("--repo and --pr are required")
	}
	cfg, err := repoconfig.Load(e.configDir, *repoName)
	if err != nil {
		return 1, err
	}
	ac, err := app.Load(e.appPath)
	if err != nil {
		return 1, err
	}
	layout, err := e.layout()
	if err != nil {
		return 1, err
	}
	dirs, err := e.dirs(layout)
	if err != nil {
		return 1, err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	p, err := flow.PlanRound(ctx, ac, cfg, dirs, *number)
	if err != nil {
		return 1, err
	}
	fmt.Printf("%s/%s#%d: %s\n", p.Owner, p.Repo, p.Number, p.Reason)
	switch {
	case p.HandedOff:
		return 2, nil
	case p.Task != nil:
		fmt.Printf("planned fix round %d (%s) for %d threads. Next, as the worker's user, then as this one:\n",
			p.Task.PR.Round, p.Task.ID, len(p.Task.PR.Threads))
		fmt.Printf("  agy-worker run --task %s\n  agy-worker publish --task %s\n", p.TaskFile, p.TaskFile)
	}
	return 0, nil
}
