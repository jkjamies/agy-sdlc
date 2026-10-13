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
	"time"

	"github.com/jkjamies/agy-sdlc/internal/githubapp"
	"github.com/jkjamies/agy-sdlc/internal/lock"
	"github.com/jkjamies/agy-sdlc/internal/publish"
	"github.com/jkjamies/agy-sdlc/internal/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/resolve"
	"github.com/jkjamies/agy-sdlc/internal/task"
)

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
	app, err := loadAppConfig(e.appPath)
	if err != nil {
		return 1, err
	}
	layout, err := e.layout()
	if err != nil {
		return 1, err
	}
	owner, repo, err := githubRepo(cfg.CloneURL)
	if err != nil {
		return 1, err
	}
	// One resolver run at a time per pull request.
	release, err := lock.Acquire(e.locks(layout), fmt.Sprintf("pr-%s-%d", cfg.Name, *number))
	if err != nil {
		return 1, err
	}
	defer release()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	s, err := newSession(app, owner, repo)
	if err != nil {
		return 1, err
	}
	reader, _, err := s.client(ctx, map[string]string{"contents": "read", "pull_requests": "read", "issues": "read"})
	if err != nil {
		return 1, err
	}
	bot, err := s.bot(ctx, reader)
	if err != nil {
		return 1, err
	}
	pr, err := resolve.Fetch(ctx, reader, owner, repo, *number, app.CapLabel)
	if err != nil {
		return 1, err
	}
	d := resolve.Decide(pr, resolve.Policy{
		Bot: bot.Login, Reviewers: append([]string{app.Owner}, app.ReviewBots...), Owner: app.Owner,
		MaxRounds: app.MaxRounds, CapLabel: app.CapLabel, BranchPrefix: publish.BranchPrefix,
	})
	fmt.Printf("%s/%s#%d: %s\n", owner, repo, pr.Number, d.Reason)
	if !d.Act && !d.Cap {
		return 0, nil
	}
	// Installation tokens last an hour and a fix round can take longer, so
	// each write gets a fresh token.
	writer := func() (githubapp.Client, error) {
		c, _, err := s.client(ctx, map[string]string{"pull_requests": "write", "issues": "write"})
		return c, err
	}
	if d.Cap {
		w, err := writer()
		if err != nil {
			return 1, err
		}
		return 2, publish.Escalate(ctx, w, owner, repo, pr.Number, app.CapLabel, app.Owner, publish.Handoff(d.Reason, nil))
	}
	if d.Unlabel {
		w, err := writer()
		if err != nil {
			return 1, err
		}
		if err := publish.Unlabel(ctx, w, owner, repo, pr.Number, app.CapLabel); err != nil {
			return 1, fmt.Errorf("take the %s label off: %w", app.CapLabel, err)
		}
	}

	t := resolveTask(cfg, pr, d)
	if err := t.Validate(); err != nil {
		return 1, fmt.Errorf("resolve task: %w", err)
	}
	// Keep the task beside the others, so publish --task can retry it.
	taskFile := filepath.Join(layout.State, "tasks", strings.ToLower(t.ID)+".json")
	if err := os.MkdirAll(filepath.Dir(taskFile), 0o700); err != nil {
		return 1, err
	}
	if err := writeJSON(taskFile, t); err != nil {
		return 1, err
	}
	releaseTask, err := lock.Acquire(e.locks(layout), "task-"+t.ID)
	if err != nil {
		return 1, err
	}
	defer releaseTask()
	res, err := e.execute(ctx, t, cfg, layout)
	if err != nil {
		return 1, err
	}
	report(res, layout)
	switch res.Outcome {
	case task.ReadyForPR:
		return e.publishAndReport(ctx, app, t, cfg, layout)
	case task.NeedsHuman:
		w, err := writer()
		if err != nil {
			return 1, err
		}
		var open []publish.Open
		for _, o := range res.Threads {
			open = append(open, publish.Open{
				URL:      fmt.Sprintf("https://github.com/%s/%s/pull/%d#discussion_r%d", owner, repo, pr.Number, o.CommentID),
				Location: location(threadByID(t, o.ID)), Note: o.Note,
			})
		}
		return 2, publish.Escalate(ctx, w, owner, repo, pr.Number, app.CapLabel, app.Owner, publish.Handoff(res.Reason, open))
	default:
		// A tool failed, not the change: nothing changes on GitHub, and the
		// same threads are still waiting for the next run.
		return 1, nil
	}
}

// resolveTask turns a decision into a task for the worker. Threads get short
// IDs the agent can answer by.
func resolveTask(cfg repoconfig.Config, pr resolve.PR, d resolve.Decision) task.Task {
	t := task.Task{
		ID:      fmt.Sprintf("%s-pr%d-r%d", cfg.Name, pr.Number, d.Round),
		Kind:    task.KindResolve,
		Repo:    cfg.Name,
		BaseRef: pr.BaseRef,
		Ticket: task.Ticket{Source: "github-pr", Key: strings.TrimPrefix(pr.HeadRef, publish.BranchPrefix),
			URL: pr.URL, Title: pr.Title, Body: pr.Body},
		Budget: task.Budget{AgentTimeout: task.Duration(20 * time.Minute)},
		PR:     &task.PullRequest{Number: pr.Number, HeadRef: pr.HeadRef, HeadSHA: pr.HeadSHA, Round: d.Round},
	}
	for i, th := range d.Threads {
		tt := task.Thread{ID: fmt.Sprintf("T%d", i+1), NodeID: th.ID, CommentID: th.Root().DatabaseID, Path: th.Path, Line: th.Line}
		for _, c := range th.Pending {
			tt.Asks = append(tt.Asks, task.Ask{Author: c.Author, Body: c.Body})
		}
		t.PR.Threads = append(t.PR.Threads, tt)
	}
	return t
}

func threadByID(t task.Task, id string) task.Thread {
	for _, th := range t.PR.Threads {
		if th.ID == id {
			return th
		}
	}
	return task.Thread{}
}
