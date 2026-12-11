package main

import (
	"cmp"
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

func publishCmd(args []string) (int, error) {
	fs, e := newFlags("publish")
	taskPath := fs.String("task", "", "the task file the worker ran")
	accountFlag := fs.String("account", "", "GitHub account ID to publish with (defaults to the repo's bound account)")
	orch := fs.String("orchestrator", "", "the orchestrator config with the repo's account binding; beside --app by default")
	if err := fs.Parse(args); err != nil {
		return 1, err
	}
	t, cfg, err := e.loadTask(*taskPath)
	if err != nil {
		return 1, err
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
	accountID, err := resolveWorkerAccount(reg, overrides, strings.TrimSpace(*accountFlag), cfg.Account, cfg.Name, cfg.CloneURL, dirs, t)
	if err != nil {
		return 1, err
	}
	ac, err := reg.ResolveAccount(accountID)
	if err != nil {
		return 1, err
	}
	cfg.Account = ac.AccountID
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	p, err := flow.Publish(ctx, ac, t, cfg, dirs)
	if p.Commit != "" {
		fmt.Printf("pushed %s to %s\n", p.Commit, p.Branch)
	}
	if p.URL != "" {
		fmt.Printf("pull request: %s\n", p.URL)
	}
	if len(p.Replied) > 0 {
		fmt.Printf("answered threads: %s\n", strings.Join(p.Replied, ", "))
	}
	switch {
	case err != nil:
		return 1, err
	case p.HandedOff:
		fmt.Println("handed the pull request to its owner")
		return 2, nil
	}
	return 0, nil
}

func resolveWorkerAccount(reg app.Registry, overrides []app.RepoOverride, flagAccount, cfgAccount, repoName, cloneURL string, dirs flow.Dirs, t task.Task) (string, error) {
	if flagAccount != "" {
		return flagAccount, nil
	}
	if cfgAccount != "" {
		return cfgAccount, nil
	}
	ov, hasOv := findWorkerOverride(overrides, repoName, cloneURL)
	if t.Kind == task.KindResolve && t.PR != nil && t.PR.Number > 0 {
		prRepo := ""
		if hasOv && ov.Repo != "" {
			prRepo = ov.Repo
		} else if !strings.Contains(repoName, "/") {
			prRepo = repoName
		}
		if prRepo != "" {
			var pinned string
			var err error
			if hasOv && ov.Account != "" {
				if ac, rerr := reg.ResolveAccount(ov.Account); rerr == nil {
					if o, r, gerr := app.GitHubRepoFor(ov.FullName, cmp.Or(cloneURL, ov.CloneURL), ac.Web); gerr == nil {
						pinned, err = dirs.PRAccountFor(prRepo, t.PR.Number, ac.Web, o, r)
					} else {
						pinned, err = dirs.PRAccount(prRepo, t.PR.Number)
					}
				} else {
					pinned, err = dirs.PRAccount(prRepo, t.PR.Number)
				}
			} else {
				pinned, err = dirs.PRAccount(prRepo, t.PR.Number)
			}
			if err != nil {
				return "", err
			}
			if pinned != "" {
				return pinned, nil
			}
		}
	}
	if hasOv {
		if ov.Ambiguous || ov.Account == "" {
			return "", fmt.Errorf("%w: repo %s has no bound GitHub account; pass --account ID or bind it with agy-orchestrator repo set %s --account ID", app.ErrUnboundAccount, repoName, ov.Repo)
		}
		return ov.Account, nil
	}
	return reg.DefaultAccountID()
}
