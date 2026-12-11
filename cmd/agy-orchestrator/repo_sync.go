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

type ambiguousRepo struct {
	Repo   string
	Detail string
}

type syncReport struct {
	Ambiguous []ambiguousRepo
	Deferred  int
}

type discoveredRepo struct {
	inst      app.InstalledRepo
	accounts  []string
	tokenAuth map[string]bool
}

type syncPending struct {
	name      string
	account   string
	ambiguous bool
	tokenAuth bool
	inst      app.InstalledRepo
	ov        githubRepo
	has       bool
}

// syncRepos populates the orchestrator config's github list across all
// configured GitHub accounts, preserving existing bindings and flagging newly
// discovered cross-account collisions as unbound and off.
func (e *env) syncRepos(ctx context.Context) error {
	_, err := e.syncReposFor(ctx, "")
	return err
}

func (e *env) syncReposFor(ctx context.Context, accountFilter string) (syncReport, error) {
	if _, err := os.Stat(e.orchPath); err != nil {
		return syncReport{}, nil
	}
	reg, err := e.registry()
	if err != nil {
		return syncReport{}, err
	}
	var targets []app.Config
	if accountFilter != "" {
		ac, rerr := reg.ResolveAccount(accountFilter)
		if rerr != nil {
			return syncReport{}, rerr
		}
		targets = []app.Config{e.applySingleLoginOverride(ac, len(reg.Order))}
	} else {
		if len(reg.Order) == 0 {
			return syncReport{}, fmt.Errorf("%w: run agy-orchestrator init or agy-orchestrator account add", app.ErrNoAccounts)
		}
		for _, ac := range reg.AllConfigs() {
			targets = append(targets, e.applySingleLoginOverride(ac, len(reg.Order)))
		}
	}
	sessions := make(map[string]app.Session, len(targets))
	discovered := map[string]*discoveredRepo{}
	var accountErrs []error
	for _, ac := range targets {
		sess := app.NewSession(ac)
		sessions[ac.AccountID] = sess
		installed, ierr := sess.InstalledRepos(ctx)
		if ierr != nil {
			if len(targets) == 1 {
				return syncReport{}, ierr
			}
			accountErrs = append(accountErrs, fmt.Errorf("account %s: %w", ac.AccountID, ierr))
			continue
		}
		addDiscoveredRepos(discovered, ac.AccountID, ac.IsTokenAuth(), installed)
	}
	c, err := loadConfig(e.orchPath)
	if err != nil {
		return syncReport{}, errors.Join(append(accountErrs, err)...)
	}
	completeScan := len(targets) == len(reg.Order) && len(accountErrs) == 0
	items, rep := planMultiSyncItems(discovered, c.GitHub, completeScan)
	if len(items) == 0 {
		return rep, errors.Join(accountErrs...)
	}
	var shellItems []syncPending
	var appItems []syncPending
	for _, it := range items {
		if it.ambiguous || it.tokenAuth || it.account == "" {
			shellItems = append(shellItems, it)
		} else {
			appItems = append(appItems, it)
		}
	}
	var errs []error
	errs = append(errs, accountErrs...)
	if len(shellItems) > 0 {
		if serr := e.syncShellRepos(shellItems); serr != nil {
			errs = append(errs, serr)
		}
	}
	if len(appItems) > 0 {
		if aerr := e.syncAppRepos(ctx, sessions, appItems); aerr != nil {
			errs = append(errs, aerr)
		}
	}
	return rep, errors.Join(errs...)
}

func addDiscoveredRepos(discovered map[string]*discoveredRepo, accountID string, tokenAuth bool, installed []app.InstalledRepo) {
	for _, inst := range installed {
		if inst.Archived || inst.CloneURL == "" {
			continue
		}
		key := strings.ToLower(inst.FullName)
		d, ok := discovered[key]
		if !ok {
			d = &discoveredRepo{inst: inst, tokenAuth: map[string]bool{}}
			discovered[key] = d
		}
		if !slices.Contains(d.accounts, accountID) {
			d.accounts = append(d.accounts, accountID)
		}
		d.tokenAuth[accountID] = tokenAuth
		if d.inst.DefaultBranch == "" && inst.DefaultBranch != "" {
			d.inst.DefaultBranch = inst.DefaultBranch
		}
	}
}

func planMultiSyncItems(discovered map[string]*discoveredRepo, existing []githubRepo, completeScan bool) ([]syncPending, syncReport) {
	keys := make([]string, 0, len(discovered))
	for k := range discovered {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	byName := map[string]githubRepo{}
	byFull := map[string]string{}
	taken := map[string]bool{}
	for _, g := range existing {
		byName[g.Repo] = g
		taken[g.Repo] = true
		if g.FullName != "" {
			byFull[strings.ToLower(g.FullName)] = g.Repo
		} else if o, r, err := app.GitHubRepo(g.CloneURL); err == nil {
			byFull[strings.ToLower(o+"/"+r)] = g.Repo
		}
	}
	shortCount := map[string]int{}
	for _, k := range keys {
		d := discovered[k]
		if byFull[k] == "" {
			if s := app.ShortRepoName(d.inst.FullName); s != "" {
				shortCount[s]++
			}
		}
	}
	for s, n := range shortCount {
		if n > 1 {
			taken[s] = true
		}
	}
	var items []syncPending
	var rep syncReport
	seen := map[string]bool{}
	for _, k := range keys {
		d := discovered[k]
		slices.Sort(d.accounts)
		name := byFull[k]
		if name == "" {
			name = repoconfig.FreeName(d.inst.FullName, taken)
		}
		if seen[name] {
			continue
		}
		seen[name] = true
		ov, hasOv := byName[name]
		if len(secretscan.Found(d.inst.CloneURL)) > 0 || len(secretscan.Found(d.inst.DefaultBranch)) > 0 {
			continue
		}
		// Existing bound repos keep their binding even if 2+ accounts see them.
		if hasOv && ov.Account != "" {
			if ov.Complete() && ov.FullName != "" {
				continue
			}
			if !slices.Contains(d.accounts, ov.Account) {
				continue
			}
			tokAuth := d.tokenAuth[ov.Account]
			if tokAuth && d.inst.DefaultBranch == "" {
				continue
			}
			if tokAuth && (repoconfig.Config{Name: name, Account: ov.Account, FullName: d.inst.FullName, CloneURL: d.inst.CloneURL, BaseBranch: d.inst.DefaultBranch}).WithDefaults().Validate() != nil {
				continue
			}
			items = append(items, syncPending{name: name, account: ov.Account, tokenAuth: tokAuth, inst: d.inst, ov: ov, has: true})
			continue
		}
		// Existing ambiguous repo stays unbound/off until explicitly bound via repo set --account.
		if hasOv && ov.Ambiguous {
			if ov.Complete() && ov.FullName != "" {
				continue
			}
			if d.inst.DefaultBranch == "" {
				continue
			}
			items = append(items, syncPending{name: name, ambiguous: true, inst: d.inst, ov: ov, has: true})
			continue
		}
		// Newly discovered (or previously unbound non-ambiguous) repo visible to 2+ accounts.
		if len(d.accounts) >= 2 {
			rep.Ambiguous = append(rep.Ambiguous, ambiguousRepo{
				Repo:   name,
				Detail: fmt.Sprintf("%s (%s: seen by %s)", name, d.inst.FullName, strings.Join(d.accounts, ", ")),
			})
			if d.inst.DefaultBranch == "" {
				continue
			}
			if (repoconfig.Config{Name: name, FullName: d.inst.FullName, CloneURL: d.inst.CloneURL, BaseBranch: d.inst.DefaultBranch}).WithDefaults().Validate() != nil {
				continue
			}
			items = append(items, syncPending{name: name, ambiguous: true, inst: d.inst, ov: ov, has: hasOv})
			continue
		}
		acctID := d.accounts[0]
		tokAuth := d.tokenAuth[acctID]
		if tokAuth && d.inst.DefaultBranch == "" {
			continue
		}
		if tokAuth && (repoconfig.Config{Name: name, Account: acctID, FullName: d.inst.FullName, CloneURL: d.inst.CloneURL, BaseBranch: d.inst.DefaultBranch}).WithDefaults().Validate() != nil {
			continue
		}
		// Single discovering account: only persist a new binding when every
		// configured account was scanned cleanly, so a partial scan cannot
		// permanently bind a repository that another account also sees.
		if !completeScan {
			rep.Deferred++
			continue
		}
		items = append(items, syncPending{name: name, account: acctID, tokenAuth: tokAuth, inst: d.inst, ov: ov, has: hasOv})
	}
	return items, rep
}

func applySyncedRepo(list []githubRepo, it syncPending, cfg repoconfig.Config) ([]githubRepo, bool) {
	idx := slices.IndexFunc(list, func(g githubRepo) bool { return g.Repo == it.name })
	if idx >= 0 {
		cur := list[idx]
		if cur.Account != "" {
			if cur.Complete() && cur.FullName != "" {
				return list, false
			}
			cur.FillShell(cfg)
			list[idx] = cur
			return list, true
		}
		if it.ambiguous {
			changed := !cur.Ambiguous || !cur.Off || cur.FullName == "" || !cur.Complete()
			cur.Account = ""
			cur.Ambiguous = true
			cur.Off = true
			cfg.Account = ""
			cur.FillShell(cfg)
			list[idx] = cur
			return list, changed
		}
		if cur.Ambiguous {
			return list, false
		}
		cur.Account = it.account
		cur.FillShell(cfg)
		list[idx] = cur
		return list, true
	}
	g := githubRepo{Repo: it.name, Account: it.account, Ambiguous: it.ambiguous, Off: true}
	if it.ambiguous {
		g.Account = ""
		cfg.Account = ""
	}
	g.FillShell(cfg)
	return append(list, g), true
}

func (e *env) syncShellRepos(items []syncPending) error {
	return e.editGitHubRepos(func(list []githubRepo) ([]githubRepo, bool, error) {
		changed := false
		for _, it := range items {
			cfg := repoconfig.Config{
				Account:    it.account,
				FullName:   it.inst.FullName,
				CloneURL:   it.inst.CloneURL,
				BaseBranch: it.inst.DefaultBranch,
			}
			var updated bool
			list, updated = applySyncedRepo(list, it, cfg)
			changed = changed || updated
		}
		return list, changed, nil
	})
}

func (e *env) syncAppRepos(ctx context.Context, sessions map[string]app.Session, items []syncPending) error {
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
			sess := sessions[it.account]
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
			list, updated = applySyncedRepo(list, it, cfg)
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
// config, or from its bound GitHub account when not yet synced.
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
	if hasOverride && ov.Ambiguous {
		return repoconfig.Config{}, fmt.Errorf("%w: repo %s is visible to multiple GitHub accounts; bind one with agy-orchestrator repo set %s --account ID", app.ErrUnboundAccount, name, name)
	}
	var pending []githubRepo
	if hasOverride {
		pending = []githubRepo{ov}
	}
	if cfg, ok, err := app.ResolveOverride(name, overrides, pending...); ok || err != nil {
		return cfg, err
	}
	reg, err := e.registry()
	if err != nil {
		return repoconfig.Config{}, err
	}
	var ac app.Config
	switch {
	case ov.Account != "":
		ac, err = reg.ResolveAccount(ov.Account)
	case !hasOverride:
		ac, err = reg.ResolveOrDefault("")
	default:
		ac, err = reg.ResolveForRepo(ov)
	}
	if err != nil {
		return repoconfig.Config{}, err
	}
	ac = e.applySingleLoginOverride(ac, len(reg.Order))
	return app.NewSession(ac).ResolveRepoWith(ctx, name, overrides, pending...)
}

func (e *env) resolveFromIndex(parent context.Context, timeout time.Duration, name string, overrides []githubRepo, byName map[string]githubRepo) (repoconfig.Config, error) {
	ov, hasOv := byName[name]
	if hasOv && ov.Ambiguous {
		return repoconfig.Config{}, fmt.Errorf("%w: repo %s is visible to multiple GitHub accounts; bind one with agy-orchestrator repo set %s --account ID", app.ErrUnboundAccount, name, name)
	}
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
		if ov.Ambiguous {
			out = append(out, repoEntry{Name: name, Err: fmt.Errorf("%s is visible to multiple GitHub accounts; bind one with agy-orchestrator repo set %s --account ID", name, name)})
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

// routableRepoNames returns the repository names in c eligible for unlabelled
// ticket routing under reg: unbound or ambiguous repositories are excluded,
// app-mode bound repositories are eligible, and token-mode bound repositories
// must be active, starred, set up, or scheduled.
func routableRepoNames(c config, reg app.Registry) []string {
	overrides := make(map[string]githubRepo, len(c.GitHub))
	for _, g := range c.GitHub {
		overrides[g.Repo] = g
	}
	active := c.activeRepoSet()
	var names []string
	for _, name := range c.repoNames() {
		ov, hasOv := overrides[name]
		if !hasOv {
			continue
		}
		ac, err := reg.ResolveForRepo(ov)
		if err != nil {
			continue
		}
		if ac.IsTokenAuth() && !active[name] {
			continue
		}
		names = append(names, name)
	}
	return names
}

// routeRepoConfigs loads the candidate repositories for routing unlabelled
// tickets, enforcing per-account routing eligibility and excluding unbound or
// ambiguous repositories.
func (e *env) routeRepoConfigs() ([]repoconfig.Config, error) {
	reg, err := e.registry()
	if err != nil {
		return nil, err
	}
	c, err := loadConfig(e.orchPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	overrides := make(map[string]githubRepo, len(c.GitHub))
	for _, g := range c.GitHub {
		overrides[g.Repo] = g
	}
	names := routableRepoNames(c, reg)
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
