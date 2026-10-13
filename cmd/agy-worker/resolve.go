package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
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

// maxFailures is how often a fix round may fail on the same commit before
// the pull request goes to a person. A failure leaves nothing on GitHub, so
// without a limit the same failing round would run on every trigger.
const maxFailures = 3

// resolveCmd plans a fix round; it never runs the agent. It needs the App's
// key to read the pull request and to hand it off, and the agent must run
// as a user that can't read that key, so the round itself is two more
// commands: run, as the worker's user, then publish.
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
		Bot: bot.Login, Reviewers: append([]string{app.Owner}, app.ReviewBots...), FollowUps: []string{app.Owner},
		Owner: app.Owner, MaxRounds: app.MaxRounds, CapLabel: app.CapLabel, BranchPrefix: publish.BranchPrefix,
		HandoffMarker: publish.HandoffMarker,
	})
	fmt.Printf("%s/%s#%d: %s\n", owner, repo, pr.Number, d.Reason)
	if !d.Act && !d.Cap {
		return 0, nil
	}
	writer := func() (githubapp.Client, error) {
		c, _, err := s.client(ctx, map[string]string{"pull_requests": "write", "issues": "write"})
		return c, err
	}
	handOff := func(why string) (int, error) {
		w, err := writer()
		if err != nil {
			return 1, err
		}
		return 2, publish.Escalate(ctx, w, owner, repo, pr.Number, app.CapLabel, app.Owner, publish.Handoff(why, nil))
	}
	if d.Cap {
		return handOff(d.Reason)
	}

	t := resolveTask(cfg, pr, d)
	if err := t.Validate(); err != nil {
		return 1, fmt.Errorf("resolve task: %w", err)
	}
	releaseTask, err := lock.Acquire(e.locks(layout), "task-"+t.ID)
	if err != nil {
		return 1, err
	}
	defer releaseTask()
	tasks := filepath.Join(layout.State, "tasks")
	if err := os.MkdirAll(tasks, 0o700); err != nil {
		return 1, err
	}
	name := strings.ToLower(t.ID)
	a, err := countFailure(filepath.Join(tasks, name+".attempts.json"), layout.For(t.ID).Out, t)
	if err != nil {
		return 1, err
	}
	if a.Failures >= maxFailures {
		return handOff(fmt.Sprintf("Fix round %d failed %d times on %s. The last failure: %s", t.PR.Round, a.Failures, pr.HeadSHA, a.Reason))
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
	taskFile := filepath.Join(tasks, name+".json")
	if err := writeJSON(taskFile, t); err != nil {
		return 1, err
	}
	fmt.Printf("planned fix round %d (%s) for %d threads. Next, as the worker's user, then as this one:\n", t.PR.Round, t.ID, len(t.PR.Threads))
	fmt.Printf("  agy-worker run --task %s\n  agy-worker publish --task %s\n", taskFile, taskFile)
	return 0, nil
}

// attempts counts the failed runs of one fix round on one commit.
type attempts struct {
	HeadSHA  string    `json:"head_sha"`
	Failures int       `json:"failures"`
	Counted  time.Time `json:"counted"` // when the last counted failure finished
	Reason   string    `json:"reason"`
}

// countFailure records the round's last result if it failed and hasn't been
// counted yet. A new head commit starts the count again.
func countFailure(path, out string, t task.Task) (attempts, error) {
	var a attempts
	if b, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(b, &a); err != nil {
			return a, fmt.Errorf("parse %s: %w", path, err)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return a, err
	}
	if a.HeadSHA != t.PR.HeadSHA {
		a = attempts{HeadSHA: t.PR.HeadSHA}
	}
	if res, err := readResult(out, t); err == nil && res.Outcome == task.Failed && res.FinishedAt.After(a.Counted) {
		a.Failures++
		a.Counted, a.Reason = res.FinishedAt, res.Reason
	}
	return a, writeJSON(path, a)
}

// resolveTask turns a decision into a task for the worker. The task is
// numbered by the round's place in the pull request's life, so a later round
// never reuses an earlier round's directories. Threads get short IDs the
// agent can answer by.
func resolveTask(cfg repoconfig.Config, pr resolve.PR, d resolve.Decision) task.Task {
	t := task.Task{
		ID:      fmt.Sprintf("%s-pr%d-r%d", cfg.Name, pr.Number, d.Seq),
		Kind:    task.KindResolve,
		Repo:    cfg.Name,
		BaseRef: pr.BaseRef,
		Ticket: task.Ticket{Source: "github-pr", Key: strings.TrimPrefix(pr.HeadRef, publish.BranchPrefix),
			URL: pr.URL, Title: pr.Title, Body: pr.Body},
		Budget: task.Budget{AgentTimeout: task.Duration(20 * time.Minute)},
		PR:     &task.PullRequest{Number: pr.Number, HeadRef: pr.HeadRef, HeadSHA: pr.HeadSHA, Round: d.Seq},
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
