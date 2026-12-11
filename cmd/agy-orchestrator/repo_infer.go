package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jkjamies/agy-sdlc/internal/platform/app"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
)

// inferChecks infers setup and checks for a synced repository that has none,
// from its root files on GitHub, and saves them in its entry, so the next
// load asks GitHub nothing. An empty repository keeps what it has.
func (e *env) inferChecks(ctx context.Context, cfg repoconfig.Config, ov githubRepo, hasOverride bool) (repoconfig.Config, error) {
	if !hasOverride {
		ov, hasOverride = e.findGitHubRepo(cfg.Name)
	}
	reg, err := e.registry()
	if err != nil {
		return repoconfig.Config{}, err
	}
	var ac app.Config
	if hasOverride {
		ac, err = reg.ResolveForRepo(ov)
	} else if cfg.Account != "" {
		ac, err = reg.ResolveAccount(cfg.Account)
	} else {
		ac, err = reg.ResolveOrDefault("")
	}
	if err != nil {
		return repoconfig.Config{}, err
	}
	ac = e.applySingleLoginOverride(ac, len(reg.Order))
	owner, repo, err := app.GitHubRepoFor(cfg.FullName, cfg.CloneURL, ac.Web)
	if err != nil {
		return cfg, nil
	}
	inst := app.InstalledRepo{FullName: owner + "/" + repo, CloneURL: cfg.CloneURL, DefaultBranch: cfg.BaseBranch}
	inferred, err := app.NewSession(ac).ResolveInstalled(ctx, cfg.Name, inst, ov, hasOverride)
	if errors.Is(err, app.ErrEmptyRepo) {
		return cfg, nil
	} else if err != nil {
		return repoconfig.Config{}, fmt.Errorf("inferring %s's checks: %w", cfg.Name, err)
	}
	saved, shellChanged, err := e.saveInferredChecks(cfg.Name, inferred)
	if err != nil {
		return repoconfig.Config{}, err
	}
	return e.reconcileInferredChecks(ctx, ac, cfg.Name, inferred, saved, shellChanged)
}

func (e *env) saveInferredChecks(name string, inferred repoconfig.Config) (bool, bool, error) {
	saved := false
	shellChanged := false
	err := e.editGitHubRepos(func(list []githubRepo) ([]githubRepo, bool, error) {
		idx := slices.IndexFunc(list, func(g githubRepo) bool { return g.Repo == name })
		if idx < 0 || len(list[idx].Setup) > 0 || len(list[idx].Checks) > 0 {
			return list, false, nil
		}
		curClone := list[idx].CloneURL
		if curClone == "" {
			curClone = inferred.CloneURL
		}
		curBase := list[idx].BaseBranch
		if curBase == "" {
			curBase = inferred.BaseBranch
		}
		if curClone != inferred.CloneURL || curBase != inferred.BaseBranch {
			shellChanged = true
			return list, false, nil
		}
		list[idx].FillShell(inferred)
		saved = true
		return list, true, nil
	})
	if err != nil {
		return false, false, err
	}
	return saved, shellChanged, nil
}

func (e *env) reconcileInferredChecks(ctx context.Context, ac app.Config, name string, inferred repoconfig.Config, saved, shellChanged bool) (repoconfig.Config, error) {
	latest, hasLatest := e.findGitHubRepo(name)
	if !saved {
		if hasLatest && (len(latest.Setup) > 0 || len(latest.Checks) > 0) {
			return e.loadRepoWith(ctx, name, latest, true)
		}
		if shellChanged && hasLatest && latest.Complete() {
			if nextOwner, nextRepo, rerr := app.GitHubRepoFor(latest.FullName, latest.CloneURL, ac.Web); rerr == nil {
				nextInst := app.InstalledRepo{FullName: nextOwner + "/" + nextRepo, CloneURL: latest.CloneURL, DefaultBranch: latest.BaseBranch}
				fresh, ierr := app.NewSession(ac).ResolveInstalled(ctx, name, nextInst, latest, true)
				if errors.Is(ierr, app.ErrEmptyRepo) {
					return latest.ApplyTo(repoconfig.Config{Name: name, CloneURL: latest.CloneURL, BaseBranch: latest.BaseBranch}).WithDefaults(), nil
				}
				return fresh, ierr
			}
		}
		return inferred, nil
	}
	if !hasLatest {
		return inferred, nil
	}
	base := repoconfig.Config{
		Name:       name,
		CloneURL:   inferred.CloneURL,
		BaseBranch: inferred.BaseBranch,
		Setup:      inferred.Setup,
		Checks:     inferred.Checks,
	}
	merged := latest.ApplyTo(base).WithDefaults()
	return merged, merged.Validate()
}

// inferRepo inspects name's root files on GitHub at its base branch and
// replaces its setup and checks in the orchestrator config, keeping every
// other repository setting.
func (e *env) inferRepo(ctx context.Context, name string) (string, error) {
	if !repoconfig.ValidName(name) {
		return "", fmt.Errorf("%q can't name a repo: give lower case letters, digits and dashes", name)
	}
	origOv, hadOrig := e.findGitHubRepo(name)
	reg, err := e.registry()
	if err != nil {
		return "", err
	}
	var ac app.Config
	if hadOrig {
		ac, err = reg.ResolveForRepo(origOv)
	} else {
		ac, err = reg.ResolveOrDefault("")
	}
	if err != nil {
		return "", err
	}
	ac = e.applySingleLoginOverride(ac, len(reg.Order))
	sess := app.NewSession(ac)
	var inferred repoconfig.Config
	for attempt := range 2 {
		inferred, err = e.resolveRepoToolchain(ctx, sess, ac.Web, name)
		if err != nil {
			return "", err
		}
		stale, err := e.saveInferredToolchain(name, origOv, hadOrig, inferred)
		if err != nil {
			return "", err
		}
		if !stale {
			break
		}
		if attempt == 1 {
			return "", fmt.Errorf("%s's base branch or clone URL changed while inferring its toolchain; try again", name)
		}
	}
	return formatInferSummary(name, inferred), nil
}

func (e *env) resolveRepoToolchain(ctx context.Context, sess app.Session, web, name string) (repoconfig.Config, error) {
	ov, hasOv := e.findGitHubRepo(name)
	clean := ov
	clean.Setup, clean.Checks = nil, nil
	var inferred repoconfig.Config
	var err error
	if hasOv && ov.Complete() {
		owner, ghRepo, rerr := app.GitHubRepoFor(ov.FullName, ov.CloneURL, web)
		if rerr != nil {
			return repoconfig.Config{}, fmt.Errorf("can't infer %s's toolchain: %w", name, rerr)
		}
		inst := app.InstalledRepo{FullName: owner + "/" + ghRepo, CloneURL: ov.CloneURL, DefaultBranch: ov.BaseBranch}
		inferred, err = sess.ResolveInstalled(ctx, name, inst, clean, true)
		if errors.Is(err, app.ErrEmptyRepo) {
			inferred = clean.ApplyTo(repoconfig.Config{Name: name, CloneURL: ov.CloneURL, BaseBranch: ov.BaseBranch}).WithDefaults()
			err = inferred.Validate()
		}
	} else {
		overrides := e.readGitHubRepos()
		for i := range overrides {
			if overrides[i].Repo == name {
				overrides[i].Setup, overrides[i].Checks = nil, nil
			}
		}
		var pending []githubRepo
		if hasOv {
			pending = []githubRepo{clean}
		}
		inferred, err = sess.ResolveRepoWith(ctx, name, overrides, pending...)
	}
	if err != nil {
		return repoconfig.Config{}, fmt.Errorf("inferring %s's toolchain: %w", name, err)
	}
	return inferred, nil
}

func (e *env) saveInferredToolchain(name string, origOv githubRepo, hadOrig bool, inferred repoconfig.Config) (bool, error) {
	stale := false
	err := e.editGitHubRepos(func(list []githubRepo) ([]githubRepo, bool, error) {
		i := slices.IndexFunc(list, func(g githubRepo) bool { return g.Repo == name })
		cur := githubRepo{Repo: name, Off: true}
		if i >= 0 {
			cur = list[i]
		}
		if !sameCommands(cur.Setup, origOv.Setup) || !sameChecks(cur.Checks, origOv.Checks) || (!hadOrig && (len(cur.Setup) > 0 || len(cur.Checks) > 0)) {
			return nil, false, fmt.Errorf("%s's setup or checks changed while inferring its toolchain; run agy-orchestrator repo infer %s again to replace them", name, name)
		}
		if (cur.CloneURL != "" && cur.CloneURL != inferred.CloneURL) || (cur.BaseBranch != "" && cur.BaseBranch != inferred.BaseBranch) {
			stale = true
			return list, false, nil
		}
		cur.Setup = inferred.Setup
		cur.Checks = inferred.Checks
		cur.FillShell(inferred)
		if err := cur.Validate(); err != nil {
			return nil, false, err
		}
		if i >= 0 {
			list[i] = cur
		} else {
			list = append(list, cur)
		}
		return list, true, nil
	})
	return stale, err
}

func formatInferSummary(name string, cfg repoconfig.Config) string {
	if len(cfg.Checks) > 0 {
		names := make([]string, 0, len(cfg.Checks))
		for _, ch := range cfg.Checks {
			names = append(names, ch.Name)
		}
		return fmt.Sprintf("Inferred %s's toolchain (%s).", name, strings.Join(names, ", "))
	}
	if len(cfg.Setup) > 0 {
		return fmt.Sprintf("Inferred %s's setup; no checks found at its root.", name)
	}
	return fmt.Sprintf("Inferred %s's toolchain: no checks found at its root.", name)
}

func sameCommands(a, b []repoconfig.Command) bool {
	return slices.EqualFunc(a, b, func(x, y repoconfig.Command) bool {
		return slices.Equal(x, y)
	})
}

func sameChecks(a, b []repoconfig.Check) bool {
	return slices.EqualFunc(a, b, func(x, y repoconfig.Check) bool {
		return x.Name == y.Name && slices.Equal(x.Command, y.Command) && x.Timeout == y.Timeout && x.AgentMayRun == y.AgentMayRun
	})
}
