package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/jkjamies/agy-sdlc/internal/platform/app"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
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
	accountFlag := fs.String("account", "", "GitHub account ID to use (defaults to the repo's bound account)")
	if err := fs.Parse(args); err != nil {
		return 1, err
	}
	if *repoName == "" || *number < 1 {
		return 1, errors.New("--repo and --pr are required")
	}
	reg, err := app.LoadRegistry(e.appPath)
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
	orchPath := *orch
	if orchPath == "" {
		orchPath = filepath.Join(filepath.Dir(e.appPath), "orchestrator.json")
	}
	overrides, err := app.ReadRepoOverrides(orchPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return 1, err
	}
	accountID, err := resolveWorkerAccount(reg, overrides, strings.TrimSpace(*accountFlag), "", *repoName, "", dirs, task.Task{Kind: task.KindResolve, PR: &task.PullRequest{Number: *number}})
	if err != nil {
		return 1, err
	}
	ac, err := reg.ResolveAccount(accountID)
	if err != nil {
		return 1, err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	cfg, err := app.NewSession(ac).ResolveRepoWith(ctx, *repoName, overrides)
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

func findWorkerOverride(overrides []app.RepoOverride, name, cloneURL string) (app.RepoOverride, bool) {
	targetOwner, targetRepo := "", ""
	if o, r, ok := strings.Cut(name, "/"); ok {
		targetOwner, targetRepo = o, r
	} else if cloneURL != "" {
		if o, r, err := app.GitHubRepo(cloneURL); err == nil {
			targetOwner, targetRepo = o, r
		}
	}
	for _, ov := range overrides {
		if ov.Repo == name {
			if targetOwner != "" && targetRepo != "" {
				if ovOwner, ovRepo, ok := overrideOwnerRepo(ov); ok && (!strings.EqualFold(ovOwner, targetOwner) || !strings.EqualFold(ovRepo, targetRepo)) {
					continue
				}
			}
			return ov, true
		}
	}
	if targetOwner == "" || targetRepo == "" {
		return app.RepoOverride{}, false
	}
	for _, ov := range overrides {
		if ovOwner, ovRepo, ok := overrideOwnerRepo(ov); ok && strings.EqualFold(ovOwner, targetOwner) && strings.EqualFold(ovRepo, targetRepo) {
			return ov, true
		}
	}
	return app.RepoOverride{}, false
}

func overrideOwnerRepo(ov app.RepoOverride) (string, string, bool) {
	if ov.FullName != "" {
		if o, r, ok := strings.Cut(ov.FullName, "/"); ok && o != "" && r != "" {
			return o, r, true
		}
	}
	if o, r, err := app.GitHubRepo(ov.CloneURL); err == nil {
		return o, r, true
	}
	return "", "", false
}
