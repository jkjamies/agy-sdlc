package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/app"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
)

// repoEntry is a repository in the orchestrator config, with its resolved
// configuration or error.
type repoEntry struct {
	Name string
	Cfg  repoconfig.Config
	Err  error
}

type syncPending struct {
	name string
	inst app.InstalledRepo
	ov   githubRepo
	has  bool
}

// syncRepos populates the orchestrator config's github list for each
// repository the App or token reaches, keeping existing settings. In app mode,
// it resolves each repository's inferred setup and checks immediately; in
// token mode, where /user/repos can reach thousands of repositories, it writes
// the listing's shell (clone_url and base_branch) and defers setup and check
// inference until the repository is activated or loaded.
func (e *env) syncRepos(ctx context.Context) error {
	if _, err := os.Stat(e.orchPath); err != nil {
		return nil
	}
	ac, err := e.appConfig()
	if err != nil {
		return err
	}
	sess := app.NewSession(ac)
	installed, err := sess.InstalledRepos(ctx)
	if err != nil {
		return err
	}
	c, err := loadConfig(e.orchPath)
	if err != nil {
		return err
	}
	items := planSyncItems(installed, c.GitHub, ac.IsTokenAuth())
	if len(items) == 0 {
		return nil
	}
	if ac.IsTokenAuth() {
		return e.syncTokenRepos(items)
	}
	return e.syncAppRepos(ctx, sess, items)
}

// planSyncItems determines which installed repositories still need their shell
// written or resolved, assigning collision-free local names and filtering out
// archived, incomplete, duplicate, or credential-shaped entries.
func planSyncItems(installed []app.InstalledRepo, existing []githubRepo, tokenAuth bool) []syncPending {
	sorted := slices.Clone(installed)
	slices.SortFunc(sorted, func(a, b app.InstalledRepo) int {
		return strings.Compare(strings.ToLower(a.FullName), strings.ToLower(b.FullName))
	})
	byName := map[string]githubRepo{}
	byFull := map[string]string{}
	taken := map[string]bool{}
	for _, g := range existing {
		byName[g.Repo] = g
		if o, r, err := app.GitHubRepo(g.CloneURL); err == nil {
			byFull[strings.ToLower(o+"/"+r)] = g.Repo
			taken[g.Repo] = true
		}
	}
	shortCount := map[string]int{}
	for _, inst := range sorted {
		if !inst.Archived && inst.CloneURL != "" && byFull[strings.ToLower(inst.FullName)] == "" {
			if s := app.ShortRepoName(inst.FullName); s != "" {
				shortCount[s]++
			}
		}
	}
	for s, n := range shortCount {
		if n > 1 {
			taken[s] = true
		}
	}
	seen := map[string]bool{}
	var items []syncPending
	for _, inst := range sorted {
		if inst.Archived || inst.CloneURL == "" || (tokenAuth && inst.DefaultBranch == "") {
			continue
		}
		name := byFull[strings.ToLower(inst.FullName)]
		if name == "" {
			name = repoconfig.FreeName(inst.FullName, taken)
		}
		if seen[name] {
			continue
		}
		seen[name] = true
		ov, hasOv := byName[name]
		if hasOv && ov.Complete() {
			continue
		}
		if len(secretscan.Found(inst.CloneURL)) > 0 || len(secretscan.Found(inst.DefaultBranch)) > 0 {
			continue
		}
		if tokenAuth && (repoconfig.Config{Name: name, CloneURL: inst.CloneURL, BaseBranch: inst.DefaultBranch}).WithDefaults().Validate() != nil {
			continue
		}
		items = append(items, syncPending{name: name, inst: inst, ov: ov, has: hasOv})
	}
	return items
}

func applySyncedRepo(list []githubRepo, name string, cfg repoconfig.Config) ([]githubRepo, bool) {
	idx := slices.IndexFunc(list, func(g githubRepo) bool { return g.Repo == name })
	if idx >= 0 {
		if list[idx].Complete() {
			return list, false
		}
		list[idx].FillShell(cfg)
		return list, true
	}
	g := githubRepo{Repo: name, Off: true}
	g.FillShell(cfg)
	return append(list, g), true
}

func (e *env) syncTokenRepos(items []syncPending) error {
	return e.editGitHubRepos(func(list []githubRepo) ([]githubRepo, bool, error) {
		changed := false
		for _, it := range items {
			cfg := repoconfig.Config{CloneURL: it.inst.CloneURL, BaseBranch: it.inst.DefaultBranch}
			var updated bool
			list, updated = applySyncedRepo(list, it.name, cfg)
			changed = changed || updated
		}
		return list, changed, nil
	})
}

func (e *env) syncAppRepos(ctx context.Context, sess app.Session, items []syncPending) error {
	resolved := make([]repoconfig.Config, len(items))
	errs := make([]error, len(items))
	sem := make(chan struct{}, 8)
	var wg sync.WaitGroup
	for i, it := range items {
		wg.Add(1)
		go func(i int, it syncPending) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			resolved[i], errs[i] = sess.ResolveInstalled(ctx, it.name, it.inst, it.ov, it.has)
		}(i, it)
	}
	wg.Wait()
	var failed []error
	for i, it := range items {
		if errs[i] != nil && (it.has || !errors.Is(errs[i], app.ErrEmptyRepo)) {
			failed = append(failed, fmt.Errorf("%s: %w", it.name, errs[i]))
		}
	}
	err := e.editGitHubRepos(func(list []githubRepo) ([]githubRepo, bool, error) {
		changed := false
		for i, it := range items {
			if errs[i] != nil {
				continue
			}
			cfg := resolved[i]
			if len(secretscan.Found(cfg.CloneURL)) > 0 || len(secretscan.Found(cfg.BaseBranch)) > 0 || cfg.WithDefaults().Validate() != nil {
				continue
			}
			var updated bool
			list, updated = applySyncedRepo(list, it.name, cfg)
			changed = changed || updated
		}
		return list, changed, nil
	})
	if err != nil {
		return err
	}
	return errors.Join(failed...)
}

func (e *env) readGitHubRepos() []githubRepo {
	if b, err := os.ReadFile(e.orchPath); err == nil {
		var m struct {
			GitHub []githubRepo `json:"github"`
		}
		if json.Unmarshal(b, &m) == nil {
			return m.GitHub
		}
	}
	return nil
}

func (e *env) findGitHubRepo(repo string) (githubRepo, bool) {
	list := e.readGitHubRepos()
	if i := slices.IndexFunc(list, func(g githubRepo) bool { return g.Repo == repo }); i >= 0 {
		return list[i], true
	}
	return githubRepo{Repo: repo, Off: true}, false
}

// loadRepo resolves a repository's configuration from the orchestrator
// config, or from the GitHub App's installations when not yet synced.
func (e *env) loadRepo(name string) (repoconfig.Config, error) {
	if !repoconfig.ValidName(name) {
		return repoconfig.Config{}, fmt.Errorf("%q can't name a repo", name)
	}
	ov, hasOverride := e.findGitHubRepo(name)
	ctx, cancel := context.WithTimeout(context.Background(), installedWait)
	defer cancel()
	cfg, err := e.loadRepoWith(ctx, name, ov, hasOverride)
	if err != nil || len(cfg.Setup) > 0 || len(cfg.Checks) > 0 {
		return cfg, err
	}
	return e.inferChecks(ctx, cfg, ov, hasOverride)
}

func (e *env) loadRepoWith(ctx context.Context, name string, ov githubRepo, hasOverride bool) (repoconfig.Config, error) {
	return e.loadRepoFromOverrides(ctx, name, e.readGitHubRepos(), ov, hasOverride)
}

func (e *env) loadRepoFromOverrides(ctx context.Context, name string, overrides []githubRepo, ov githubRepo, hasOverride bool) (repoconfig.Config, error) {
	var pending []githubRepo
	if hasOverride {
		pending = []githubRepo{ov}
	}
	if cfg, ok, err := app.ResolveOverride(name, overrides, pending...); ok || err != nil {
		return cfg, err
	}
	ac, err := e.appConfig()
	if err != nil {
		return repoconfig.Config{}, err
	}
	return app.NewSession(ac).ResolveRepoWith(ctx, name, overrides, pending...)
}

func (e *env) resolveFromIndex(parent context.Context, timeout time.Duration, name string, overrides []githubRepo, byName map[string]githubRepo) (repoconfig.Config, error) {
	ov, hasOv := byName[name]
	if hasOv && ov.Complete() {
		cfg := ov.ApplyTo(repoconfig.Config{Name: name}).WithDefaults()
		return cfg, cfg.Validate()
	}
	if !hasOv {
		ov = githubRepo{Repo: name, Off: true}
	}
	ctx := parent
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(parent, timeout)
		defer cancel()
	}
	return e.loadRepoFromOverrides(ctx, name, overrides, ov, hasOv)
}

func (e *env) passRepoResolver(parent context.Context, overrides []githubRepo) func(string) (repoconfig.Config, error) {
	byName := make(map[string]githubRepo, len(overrides))
	for _, g := range overrides {
		byName[g.Repo] = g
	}
	return func(name string) (repoconfig.Config, error) {
		if !repoconfig.ValidName(name) {
			return repoconfig.Config{}, fmt.Errorf("%q can't name a repo", name)
		}
		return e.resolveFromIndex(parent, installedWait, name, overrides, byName)
	}
}

// localRepos resolves the repositories in the orchestrator config from the
// file alone, without network calls, sorted by name.
func (e *env) localRepos() []repoEntry {
	c, _ := loadConfig(e.orchPath)
	overrides := map[string]githubRepo{}
	for _, g := range c.GitHub {
		overrides[g.Repo] = g
	}
	var out []repoEntry
	for _, name := range c.repoNames() {
		ov, hasOv := overrides[name]
		if !hasOv || !ov.Complete() {
			out = append(out, repoEntry{Name: name, Err: fmt.Errorf("%s isn't resolved yet; run agy-orchestrator login or start", name)})
			continue
		}
		cfg := ov.ApplyTo(repoconfig.Config{Name: name}).WithDefaults()
		out = append(out, repoEntry{Name: name, Cfg: cfg, Err: cfg.Validate()})
	}
	slices.SortFunc(out, func(a, b repoEntry) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// discoverRepos resolves the repositories in the orchestrator config, sorted
// by name.
func (e *env) discoverRepos(ctx context.Context) []repoEntry {
	c, _ := loadConfig(e.orchPath)
	overrides := make(map[string]githubRepo, len(c.GitHub))
	for _, g := range c.GitHub {
		overrides[g.Repo] = g
	}
	var out []repoEntry
	for _, name := range c.repoNames() {
		cfg, rerr := e.resolveFromIndex(ctx, 0, name, c.GitHub, overrides)
		out = append(out, repoEntry{Name: name, Cfg: cfg, Err: rerr})
	}
	slices.SortFunc(out, func(a, b repoEntry) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// repoConfigs loads the valid repo configs from the orchestrator config.
func (e *env) repoConfigs() ([]repoconfig.Config, error) {
	ctx, cancel := context.WithTimeout(context.Background(), installedWait)
	defer cancel()
	entries := e.discoverRepos(ctx)
	var out []repoconfig.Config
	for _, en := range entries {
		if en.Err == nil {
			out = append(out, en.Cfg)
		}
	}
	return out, nil
}

// routeRepoConfigs loads the candidate repositories for routing unlabelled
// tickets. In token mode (where /user/repos syncs every visible org and
// collaborator repository as a bare shell), only active, starred, configured,
// or scheduled repositories are routing candidates; in app mode, every
// repository in the installation set is eligible.
func (e *env) routeRepoConfigs() ([]repoconfig.Config, error) {
	ac, err := e.appConfig()
	if err != nil {
		return nil, err
	}
	if !ac.IsTokenAuth() {
		return e.repoConfigs()
	}
	c, err := loadConfig(e.orchPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	overrides := make(map[string]githubRepo, len(c.GitHub))
	for _, g := range c.GitHub {
		overrides[g.Repo] = g
	}
	names := c.activeRepoNames()
	slices.Sort(names)
	ctx, cancel := context.WithTimeout(context.Background(), installedWait)
	defer cancel()
	var out []repoconfig.Config
	for _, name := range names {
		if cfg, err := e.resolveFromIndex(ctx, 0, name, c.GitHub, overrides); err == nil {
			out = append(out, cfg)
		}
	}
	return out, nil
}

// knownRepoNames are the repos the orchestrator knows of, from its config.
func (e *env) knownRepoNames() ([]string, error) {
	c, err := loadConfig(e.orchPath)
	if err != nil {
		return nil, err
	}
	names := c.repoNames()
	slices.Sort(names)
	return names, nil
}
