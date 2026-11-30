package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/jkjamies/agy-sdlc/internal/platform/app"
	"github.com/jkjamies/agy-sdlc/internal/publisher/flow"
)

// resolveCmd plans a fix or base-sync round; it never runs the agent. The
// round itself is two more commands: run, as the worker's user, then publish.
func resolveCmd(args []string) (int, error) {
	fs, e := newFlags("resolve")
	repoName := fs.String("repo", "", "the repo's name or OWNER/REPO, such as agy-sdlc")
	number := fs.Int("pr", 0, "the pull request number")
	syncBase := fs.Bool("sync", false, "sync a behind or conflicting pull request with its base branch now")
	orch := fs.String("orchestrator", "", "the orchestrator config with the repo's settings; beside --app by default")
	if err := fs.Parse(args); err != nil {
		return 1, err
	}
	if *repoName == "" || *number < 1 {
		return 1, errors.New("--repo and --pr are required")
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

	orchPath := *orch
	if orchPath == "" {
		orchPath = filepath.Join(filepath.Dir(e.appPath), "orchestrator.json")
	}
	cfg, err := app.NewSession(ac).ResolveRepoFrom(ctx, *repoName, orchPath)
	if err != nil {
		return 1, err
	}
	p, err := flow.PlanRoundWith(ctx, ac, cfg, dirs, *number, flow.RoundOptions{Sync: *syncBase})
	if err != nil {
		return 1, err
	}
	fmt.Printf("%s/%s#%d: %s\n", p.Owner, p.Repo, p.Number, p.Reason)
	switch {
	case p.HandedOff:
		return 2, nil
	case p.Task != nil:
		if p.Task.PR.IsPureSync() {
			fmt.Printf("planned base sync %d (%s) with %s. Next, as the worker's user, then as this one:\n",
				p.Task.PR.Round, p.Task.ID, p.Task.BaseRef)
		} else if len(p.Task.PR.Comments) > 0 || len(p.Task.PR.Checks) > 0 {
			fmt.Printf("planned fix round %d (%s): %s. Next, as the worker's user, then as this one:\n",
				p.Task.PR.Round, p.Task.ID, p.Reason)
		} else {
			fmt.Printf("planned fix round %d (%s) for %d threads. Next, as the worker's user, then as this one:\n",
				p.Task.PR.Round, p.Task.ID, len(p.Task.PR.Threads))
		}
		fmt.Printf("  agy-worker run --task %s\n  agy-worker publish --task %s\n", p.TaskFile, p.TaskFile)
	}
	return 0, nil
}
