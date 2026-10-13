package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/jkjamies/agy-sdlc/internal/coderabbit"
	"github.com/jkjamies/agy-sdlc/internal/githubapp"
	"github.com/jkjamies/agy-sdlc/internal/lock"
	"github.com/jkjamies/agy-sdlc/internal/publish"
	"github.com/jkjamies/agy-sdlc/internal/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/run"
	"github.com/jkjamies/agy-sdlc/internal/task"
)

// published is what publishing a task did. It is saved as published.json
// beside result.json, and its presence stops a second publish.
type published struct {
	PR        int      `json:"pr"`
	URL       string   `json:"url,omitempty"`
	Branch    string   `json:"branch"`
	Commit    string   `json:"commit"`
	Files     []string `json:"files"`
	Replied   []string `json:"replied,omitempty"`   // threads answered with the fixing commit
	Escalated bool     `json:"escalated,omitempty"` // handed to a person for the threads the agent didn't fix
	Problems  []string `json:"problems,omitempty"`  // steps after the push that failed
}

func publishCmd(args []string) (int, error) {
	fs, e := newFlags("publish")
	taskPath := fs.String("task", "", "the task file the worker ran")
	if err := fs.Parse(args); err != nil {
		return 1, err
	}
	t, cfg, err := e.loadTask(*taskPath)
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
	release, err := lock.Acquire(e.locks(layout), "task-"+t.ID)
	if err != nil {
		return 1, err
	}
	defer release()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return e.publishAndReport(ctx, app, t, cfg, layout)
}

func (e *env) publishAndReport(ctx context.Context, app appConfig, t task.Task, cfg repoconfig.Config, layout run.Layout) (int, error) {
	p, err := e.publish(ctx, app, t, cfg, layout)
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
	case p.Escalated:
		return 2, nil
	}
	return 0, nil
}

// publish puts a verified result on GitHub as the App. The push is the point
// of no return: anything after it that fails is recorded in published.json
// rather than retried, so the same change is never pushed twice.
func (e *env) publish(ctx context.Context, app appConfig, t task.Task, cfg repoconfig.Config, layout run.Layout) (published, error) {
	out := layout.For(t.ID).Out
	marker := filepath.Join(out, "published.json")
	if _, err := os.Stat(marker); err == nil {
		return published{}, fmt.Errorf("%s was already published; see %s", t.ID, marker)
	}
	res, patch, err := readVerified(out, t)
	if err != nil {
		return published{}, err
	}
	owner, repo, err := githubRepo(cfg.CloneURL)
	if err != nil {
		return published{}, err
	}
	s, err := newSession(app, owner, repo)
	if err != nil {
		return published{}, err
	}
	client, tok, err := s.client(ctx, map[string]string{"contents": "write", "pull_requests": "write", "issues": "write"})
	if err != nil {
		return published{}, err
	}
	bot, err := s.bot(ctx, client)
	if err != nil {
		return published{}, err
	}
	scratch, err := os.MkdirTemp(layout.State, "publish-")
	if err != nil {
		return published{}, err
	}
	defer os.RemoveAll(scratch)

	change := publish.Change{Owner: owner, Repo: repo, Patch: patch, Protected: cfg.Protected}
	if t.Kind == task.KindResolve {
		change.Parent, change.Branch, change.Message = t.PR.HeadSHA, t.PR.HeadRef, publish.FixMessage(t, t.PR.Number, t.PR.Round)
	} else {
		change.Parent, change.Branch, change.NewBranch, change.Message = res.BaseSHA, publish.BranchFor(t.Ticket.Key), true, publish.CommitMessage(t)
	}
	pushed, err := publish.Push(ctx, tok, bot, change, scratch)
	if err != nil {
		return published{}, err
	}
	p := published{Branch: change.Branch, Commit: pushed.SHA, Files: pushed.Files}
	if t.Kind == task.KindResolve {
		p.PR = t.PR.Number
		answerThreads(ctx, client, app, owner, repo, t, res, &p)
	} else {
		findings, err := reviewFindings(out, res)
		if err != nil {
			p.Problems = append(p.Problems, "read the review's findings: "+err.Error())
		}
		opened, err := publish.OpenPR(ctx, client, publish.PR{
			Owner: owner, Repo: repo, Head: change.Branch, Base: t.BaseRef, Title: publish.Title(t),
			Body:      publish.Body(t, res, findings, cfg.BlockingSeverities, app.MaxRounds),
			Reviewers: []string{app.Owner},
		})
		p.PR, p.URL = opened.Number, opened.URL
		if err != nil {
			p.Problems = append(p.Problems, err.Error())
		}
	}
	if err := writeJSON(marker, p); err != nil {
		p.Problems = append(p.Problems, "write published.json: "+err.Error())
	}
	if len(p.Problems) > 0 {
		return p, fmt.Errorf("pushed %s to %s, but: %s", pushed.SHA, p.Branch, strings.Join(p.Problems, "; "))
	}
	return p, nil
}

// answerThreads replies on each thread the agent fixed with the fixing
// commit, and hands the pull request to a person for the threads it didn't.
func answerThreads(ctx context.Context, client githubapp.Client, app appConfig, owner, repo string, t task.Task, res task.Result, p *published) {
	threads := map[string]task.Thread{}
	for _, th := range t.PR.Threads {
		threads[th.ID] = th
	}
	var open []publish.Open
	for _, o := range res.Threads {
		if !o.Fixed {
			th := threads[o.ID]
			open = append(open, publish.Open{
				URL:      fmt.Sprintf("https://github.com/%s/%s/pull/%d#discussion_r%d", owner, repo, t.PR.Number, o.CommentID),
				Location: location(th), Note: o.Note,
			})
			continue
		}
		if err := publish.Reply(ctx, client, owner, repo, t.PR.Number, o.CommentID, publish.FixedReply(p.Commit)); err != nil {
			p.Problems = append(p.Problems, fmt.Sprintf("reply on %s: %v", o.ID, err))
			continue
		}
		p.Replied = append(p.Replied, o.ID)
	}
	if len(open) > 0 {
		p.Escalated = true
		why := fmt.Sprintf("The agent pushed %s but did not fix %d of the threads.", p.Commit, len(open))
		if err := publish.Escalate(ctx, client, owner, repo, t.PR.Number, app.CapLabel, app.Owner, publish.Handoff(why, open)); err != nil {
			p.Problems = append(p.Problems, "hand off: "+err.Error())
		}
	}
}

func location(th task.Thread) string {
	if th.Line > 0 {
		return fmt.Sprintf("%s:%d", th.Path, th.Line)
	}
	return th.Path
}

// readVerified reads a task's result and patch, and refuses anything the
// worker didn't mark ready for a pull request.
func readVerified(out string, t task.Task) (task.Result, []byte, error) {
	var res task.Result
	b, err := os.ReadFile(filepath.Join(out, "result.json"))
	if err != nil {
		return res, nil, err
	}
	if err := json.Unmarshal(b, &res); err != nil {
		return res, nil, fmt.Errorf("parse result.json: %w", err)
	}
	switch {
	case res.TaskID != t.ID:
		return res, nil, fmt.Errorf("result.json is for task %s, not %s", res.TaskID, t.ID)
	case res.Outcome != task.ReadyForPR:
		return res, nil, fmt.Errorf("%s is %s, not ready for a pull request: %s", t.ID, res.Outcome, res.Reason)
	case res.Patch == "":
		return res, nil, errors.New("result.json names no patch")
	case t.PR != nil && res.BaseSHA != t.PR.HeadSHA:
		return res, nil, fmt.Errorf("the fix was made on %s, not on the pull request's head %s", res.BaseSHA, t.PR.HeadSHA)
	}
	patch, err := os.ReadFile(filepath.Join(out, filepath.Base(res.Patch)))
	return res, patch, err
}

// reviewFindings reads the findings of the review that passed the change.
// None of them were blocking, or the result wouldn't be ready.
func reviewFindings(out string, res task.Result) ([]coderabbit.Finding, error) {
	n := len(res.Rounds)
	if n == 0 || res.Rounds[n-1].Review == nil {
		return nil, nil
	}
	raw, err := os.ReadFile(filepath.Join(out, "logs", filepath.Base(res.Rounds[n-1].Review.Log)))
	if err != nil {
		return nil, err
	}
	return coderabbit.Parse(raw).Findings, nil
}

// writeJSON writes v through a temporary file and a rename.
func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
