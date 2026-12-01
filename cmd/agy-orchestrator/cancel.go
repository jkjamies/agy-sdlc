package main

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/orchestrator"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/page"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/lock"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
)

const (
	cancelUsage = "usage: agy-orchestrator cancel ID"
	adoptUsage  = "usage: agy-orchestrator adopt OWNER/REPO#N|URL|ID"
	dropUsage   = "usage: agy-orchestrator drop ID"
)

// cancelCmd cancels the task a record has queued or running, as the page's
// Cancel its task does: through a request a running orchestrator takes up
// between passes, or at once with it stopped, which reads the queue's
// report of it once it starts.
func cancelCmd(args []string) (int, error) {
	pos, rest := leading(args)
	fs, e := newFlags("cancel")
	if err := fs.Parse(rest); err != nil {
		return 1, err
	}
	if pos = append(pos, fs.Args()...); len(pos) != 1 {
		return 1, errors.New(cancelUsage)
	}
	dirs, err := e.dirs()
	if err != nil {
		return 1, err
	}
	release, err := lock.Acquire(filepath.Join(dirs.Own, layout.LocksDir), "orchestrator")
	if errors.Is(err, lock.ErrBusy) {
		return printAnswer(e.ask(context.Background(), request{Kind: page.ActionCancel, ID: pos[0]}))
	}
	if err != nil {
		return 1, err
	}
	defer release()
	o := &orchestrator.Orchestrator{Table: store.Dir{Root: filepath.Join(dirs.Own, layout.TableDir)}, Queue: queue.Dir{Root: e.queueDir}, Now: time.Now}
	said, err := o.Cancel(pos[0])
	if err != nil {
		return 1, err
	}
	fmt.Println(printable(said))
	return 0, nil
}

// adoptCmd takes over an open pull request on GitHub, or reconnects a
// dropped record, through a request when the orchestrator is running or at
// once when it is stopped.
func adoptCmd(args []string) (int, error) {
	pos, rest := leading(args)
	fs, e := newFlags("adopt")
	if err := fs.Parse(rest); err != nil {
		return 1, err
	}
	if pos = append(pos, fs.Args()...); len(pos) != 1 {
		return 1, errors.New(adoptUsage)
	}
	dirs, err := e.dirs()
	if err != nil {
		return 1, err
	}
	release, err := lock.Acquire(filepath.Join(dirs.Own, layout.LocksDir), "orchestrator")
	if errors.Is(err, lock.ErrBusy) {
		return printAnswer(e.ask(context.Background(), request{Kind: page.ActionAdopt, ID: pos[0]}))
	}
	if err != nil {
		return 1, err
	}
	defer release()
	ac, err := e.appConfig()
	if err != nil {
		return 1, err
	}
	repos := e.loadRepo
	o := &orchestrator.Orchestrator{
		Table:    store.Dir{Root: filepath.Join(dirs.Own, layout.TableDir)},
		Queue:    queue.Dir{Root: e.queueDir},
		GitHub:   githubFlows{ac: ac, repos: repos, dirs: dirs},
		Repos:    repos,
		RepoList: e.repoConfigs,
		Now:      time.Now,
	}
	if c, err := loadConfig(e.orchPath); err == nil {
		o.Teams = teamsPoster(e.orchPath, c, e.jiraHTTP)
	}
	ctx, cancel := context.WithTimeout(context.Background(), installedWait)
	defer cancel()
	said, err := o.Adopt(ctx, pos[0])
	if err != nil {
		return 1, err
	}
	fmt.Println(printable(said))
	return 0, nil
}

// dropCmd disconnects a record from its pull request, cancelling any task
// queued or running for it, through a request when the orchestrator is
// running or at once when it is stopped.
func dropCmd(args []string) (int, error) {
	pos, rest := leading(args)
	fs, e := newFlags("drop")
	if err := fs.Parse(rest); err != nil {
		return 1, err
	}
	if pos = append(pos, fs.Args()...); len(pos) != 1 {
		return 1, errors.New(dropUsage)
	}
	dirs, err := e.dirs()
	if err != nil {
		return 1, err
	}
	release, err := lock.Acquire(filepath.Join(dirs.Own, layout.LocksDir), "orchestrator")
	if errors.Is(err, lock.ErrBusy) {
		return printAnswer(e.ask(context.Background(), request{Kind: page.ActionDrop, ID: pos[0]}))
	}
	if err != nil {
		return 1, err
	}
	defer release()
	repos := e.loadRepo
	o := &orchestrator.Orchestrator{
		Table:    store.Dir{Root: filepath.Join(dirs.Own, layout.TableDir)},
		Queue:    queue.Dir{Root: e.queueDir},
		Repos:    repos,
		RepoList: e.repoConfigs,
		Label:    "AGY",
		Now:      time.Now,
	}
	if c, err := loadConfig(e.orchPath); err == nil && strings.TrimSpace(c.Label) != "" {
		o.Label = c.Label
	}
	if ac, err := e.appConfig(); err == nil {
		o.GitHub = githubFlows{ac: ac, repos: repos, dirs: dirs}
	}
	o.Sources = func(ctx context.Context) ([]tickets.Source, error) {
		c, err := loadConfig(e.orchPath)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", e.orchPath, err)
		}
		ac, _ := e.appConfig()
		return sourcesWithHTTP(e.orchPath, c, ac, e.appConfig, e.passRepoResolver, e.jiraHTTP)(ctx)
	}
	ctx, cancel := context.WithTimeout(context.Background(), installedWait)
	defer cancel()
	said, err := o.Drop(ctx, pos[0])
	if err != nil {
		return 1, err
	}
	fmt.Println(printable(said))
	return 0, nil
}
