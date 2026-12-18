package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/jkjamies/agy-sdlc/internal/platform/app"
	"github.com/jkjamies/agy-sdlc/internal/platform/gitx"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

func (e *env) accountWeb(account string) (string, error) {
	if strings.TrimSpace(account) == "" {
		return "", fmt.Errorf("%w: no bound GitHub account", app.ErrUnboundAccount)
	}
	reg, err := e.registry()
	if err != nil {
		return "", err
	}
	ac, err := reg.ResolveAccount(account)
	if err != nil {
		return "", err
	}
	web := strings.TrimSpace(ac.Web)
	if web == "" {
		return "https://github.com", nil
	}
	return web, nil
}

func (e *env) resolveAccountConfig(account string, cfg repoconfig.Config) (app.Config, error) {
	acct := cmp.Or(account, cfg.Account)
	if acct == "" {
		return app.Config{}, fmt.Errorf("%w: repo %s has no bound GitHub account; bind one with agy-orchestrator repo set %s --account ID", app.ErrUnboundAccount, cfg.Name, cfg.Name)
	}
	reg, err := e.registry()
	if err != nil {
		return app.Config{}, err
	}
	ac, err := reg.ResolveAccount(acct)
	if err != nil {
		return app.Config{}, err
	}
	return e.applySingleLoginOverride(ac, len(reg.Order)), nil
}

func (e *env) httpsAuthFor(ctx context.Context, account string, cfg repoconfig.Config) (gitx.HTTPSAuth, app.Config, error) {
	ac, err := e.resolveAccountConfig(account, cfg)
	if err != nil {
		return gitx.HTTPSAuth{}, app.Config{}, err
	}
	_, tok, err := app.NewSession(ac).Client(ctx)
	if err != nil {
		return gitx.HTTPSAuth{}, ac, err
	}
	origin := strings.TrimSpace(ac.Web)
	if origin == "" {
		origin = "https://github.com"
	}
	auth, err := gitx.NewHTTPSAuth(origin, tok)
	if err != nil {
		return gitx.HTTPSAuth{}, ac, err
	}
	return auth, ac, nil
}

func copiesIn(stateDir string) gitx.Copies {
	return gitx.Copies{
		Dir:   filepath.Join(stateDir, "copies"),
		Locks: filepath.Join(stateDir, layout.LocksDir),
	}
}

func (e *env) prepareMirror(stateDir string) func(ctx context.Context, account string, cfg repoconfig.Config, t *task.Task) error {
	copies := copiesIn(stateDir)
	return func(ctx context.Context, account string, cfg repoconfig.Config, t *task.Task) error {
		if !gitx.IsHTTPSURL(cfg.CloneURL) {
			return nil
		}
		auth, _, err := e.httpsAuthFor(ctx, account, cfg)
		if err != nil {
			return err
		}
		key := gitx.CopyName(cfg.CloneURL)
		switch t.Kind {
		case task.KindNew, task.KindRepro:
			baseSHA, err := copies.FetchHTTPS(ctx, cfg.CloneURL, t.BaseRef, auth)
			if err != nil {
				return err
			}
			if t.Resume && t.SeedBaseSHA != "" && t.SeedBaseSHA != baseSHA {
				if err := copies.EnsureCommitsHTTPS(ctx, cfg.CloneURL, "", t.BaseRef, t.SeedBaseSHA, baseSHA, auth); err != nil {
					return err
				}
			}
			t.BaseSHA = baseSHA
			t.MirrorKey = key
			return nil
		case task.KindResolve:
			if t.PR == nil {
				return errors.New("resolve task has no pr")
			}
			if err := copies.EnsureCommitsHTTPS(ctx, cfg.CloneURL, t.PR.HeadRef, t.BaseRef, t.PR.HeadSHA, t.PR.BaseSHA, auth); err != nil {
				return err
			}
			t.MirrorKey = key
			return nil
		default:
			return fmt.Errorf("unsupported task kind %q", t.Kind)
		}
	}
}

func (e *env) prepareSocketMirror(stateDir string) func(ctx context.Context, t task.Task, dstPath string) ([]string, error) {
	copies := copiesIn(stateDir)
	return func(ctx context.Context, t task.Task, dstPath string) ([]string, error) {
		if t.MirrorKey == "" {
			return nil, errors.New("task has no mirror_key")
		}
		var commits []string
		switch t.Kind {
		case task.KindNew, task.KindRepro:
			if t.BaseSHA != "" {
				commits = append(commits, t.BaseSHA)
			}
			if t.Resume && t.SeedBaseSHA != "" {
				commits = append(commits, t.SeedBaseSHA)
			}
		case task.KindResolve:
			if t.PR == nil {
				return nil, errors.New("resolve task has no pr")
			}
			if t.PR.HeadSHA != "" {
				commits = append(commits, t.PR.HeadSHA)
			}
			if t.PR.BaseSHA != "" {
				commits = append(commits, t.PR.BaseSHA)
			}
		}
		return copies.CreateBundle(ctx, t.MirrorKey, commits, dstPath)
	}
}

func (e *env) branchExistsFor(ctx context.Context, account string, cfg repoconfig.Config, branch string) (bool, error) {
	var err error
	if gitx.IsHTTPSURL(cfg.CloneURL) {
		auth, _, aerr := e.httpsAuthFor(ctx, account, cfg)
		if aerr != nil {
			return false, aerr
		}
		err = gitx.ReachHTTPS(ctx, cfg.CloneURL, branch, auth)
	} else {
		err = gitx.Reach(ctx, cfg.CloneURL, branch)
	}
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, gitx.ErrNoBranch):
		return false, nil
	default:
		return false, err
	}
}

func (e *env) cloneForPlanner(stateDir string) func(ctx context.Context, cfg repoconfig.Config, repo gitx.Repo) error {
	copies := copiesIn(stateDir)
	return func(ctx context.Context, cfg repoconfig.Config, repo gitx.Repo) error {
		if !gitx.IsHTTPSURL(cfg.CloneURL) {
			return copies.Clone(ctx, cfg.CloneURL, cfg.BaseBranch, repo)
		}
		auth, _, err := e.httpsAuthFor(ctx, cfg.Account, cfg)
		if err != nil {
			return err
		}
		sha, err := copies.FetchHTTPS(ctx, cfg.CloneURL, cfg.BaseBranch, auth)
		if err != nil {
			return err
		}
		return copies.CloneOffline(ctx, gitx.CopyName(cfg.CloneURL), cfg.CloneURL, cfg.BaseBranch, sha, repo)
	}
}
