package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
)

// RepoOverride holds a repository's settings in the orchestrator config.
type RepoOverride struct {
	Repo string `json:"repo"` // a repo name
	// Account names the bound GitHub account ID in accounts/<id>.json.
	Account string `json:"account,omitempty"`
	// FullName is the canonical OWNER/REPO on GitHub.
	FullName string `json:"full_name,omitempty"`
	// Ambiguous marks a newly discovered repository visible to two or more
	// configured GitHub accounts until the owner binds one explicitly.
	Ambiguous bool `json:"ambiguous,omitempty"`
	// Off takes no new issues of the repo's, while those already taken go
	// on to the end.
	Off                   bool                       `json:"off,omitempty"`
	CloneURL              string                     `json:"clone_url,omitempty"`
	BaseBranch            string                     `json:"base_branch,omitempty"`
	Env                   map[string]string          `json:"env,omitempty"`
	Setup                 []repoconfig.Command       `json:"setup,omitempty"`
	Checks                []repoconfig.Check         `json:"checks,omitempty"`
	InstructionFiles      []string                   `json:"instruction_files,omitempty"`
	ProtectedPaths        []string                   `json:"protected_paths,omitempty"`
	BlockingSeverities    []string                   `json:"blocking_severities,omitempty"`
	ReviewProvider        string                     `json:"review_provider,omitempty"`
	CodeRabbitOff         bool                       `json:"coderabbit_off,omitempty"`
	CodeRabbitDeepOff     bool                       `json:"coderabbit_deep_off,omitempty"`
	CodeRabbitVerify      bool                       `json:"coderabbit_verify,omitempty"`
	CodeRabbitPROff       bool                       `json:"coderabbit_pr_off,omitempty"`
	CodeRabbitMinSeverity string                     `json:"coderabbit_min_severity,omitempty"`
	Model                 string                     `json:"model,omitempty"`
	Budget                repoconfig.Budget          `json:"budget,omitzero"`
	Spend                 repoconfig.Spend           `json:"spend,omitzero"`
	Reviewers             []string                   `json:"reviewers,omitempty"`
	IgnoreChecks          []string                   `json:"ignore_checks,omitempty"`
	SandboxChecks         bool                       `json:"sandbox_checks,omitempty"`
	PRTemplate            string                     `json:"pr_template,omitempty"`
	PRAuthor              string                     `json:"pr_author,omitempty"`
	UIVerify              *repoconfig.UIVerifyConfig `json:"ui_verify,omitempty"`
	// CustomBase records that base_branch was explicitly set by the owner
	// rather than populated as a default shell by syncRepos.
	CustomBase bool `json:"custom_base,omitempty"`
	// Starred keeps the repo at the top of the Setup page, and in sight
	// when the repos that aren't set up are hidden. Nothing else reads it.
	Starred bool `json:"starred,omitempty"`
}

// Complete reports whether g has both clone_url and base_branch set.
func (g RepoOverride) Complete() bool {
	return g.CloneURL != "" && g.BaseBranch != ""
}

// FillShell populates empty account, full_name, clone_url, base_branch, setup,
// and checks from cfg.
func (g *RepoOverride) FillShell(cfg repoconfig.Config) {
	if g.Account == "" && cfg.Account != "" {
		g.Account = cfg.Account
	}
	if g.FullName == "" && cfg.FullName != "" {
		g.FullName = cfg.FullName
	}
	if g.CloneURL == "" {
		g.CloneURL = cfg.CloneURL
	}
	if g.FullName == "" && g.CloneURL != "" {
		if o, r, err := GitHubRepo(g.CloneURL); err == nil {
			g.FullName = o + "/" + r
		}
	}
	if g.BaseBranch == "" {
		g.BaseBranch = cfg.BaseBranch
	}
	if len(g.Setup) == 0 && len(cfg.Setup) > 0 {
		g.Setup = cfg.Setup
	}
	if len(g.Checks) == 0 && len(cfg.Checks) > 0 {
		g.Checks = cfg.Checks
	}
}

// HasSettings reports whether g carries any repository setting beyond its name and Off flag.
func (g RepoOverride) HasSettings() bool {
	return g.Account != "" || g.CloneURL != "" || g.BaseBranch != "" || g.IsSetUp() || g.Starred
}

// HasBaseSettings reports whether g carries any setup, checks, or owner
// override independent of its Off, Starred, CodeRabbitOff, CodeRabbitDeepOff,
// and CodeRabbitVerify switches.
func (g RepoOverride) HasBaseSettings() bool {
	return g.CustomBase || len(g.Env) > 0 || len(g.Setup) > 0 ||
		len(g.Checks) > 0 || len(g.InstructionFiles) > 0 || len(g.ProtectedPaths) > 0 ||
		len(g.BlockingSeverities) > 0 || g.Model != "" ||
		g.Budget != (repoconfig.Budget{}) || g.Spend != (repoconfig.Spend{}) ||
		len(g.Reviewers) > 0 || len(g.IgnoreChecks) > 0 || g.SandboxChecks ||
		g.PRTemplate != "" || g.PRAuthor != "" || g.UIVerify != nil
}

// IsSetUp reports whether g carries any setup, checks, or owner override beyond
// its synced clone_url, base_branch, Off, and Starred fields.
func (g RepoOverride) IsSetUp() bool {
	return g.ReviewProvider != "" || g.CodeRabbitOff || g.CodeRabbitDeepOff || g.CodeRabbitVerify || g.CodeRabbitPROff || g.CodeRabbitMinSeverity != "" || g.HasBaseSettings()
}

// EffectiveReviewProvider returns the resolved automated review provider for g.
func (g RepoOverride) EffectiveReviewProvider() string {
	return (repoconfig.Config{ReviewProvider: g.ReviewProvider, CodeRabbitOff: g.CodeRabbitOff}).EffectiveReviewProvider()
}

// Validate checks that g's fields are well-formed.
func (g RepoOverride) Validate() error {
	if !repoconfig.ValidName(g.Repo) {
		return fmt.Errorf("github repo %q isn't a valid repo name", g.Repo)
	}
	if g.Account != "" && !ValidAccountID(g.Account) {
		return fmt.Errorf("github repo %s has invalid account id %q", g.Repo, g.Account)
	}
	if g.Ambiguous && g.Account != "" {
		return fmt.Errorf("github repo %s cannot be both ambiguous and bound to account %s", g.Repo, g.Account)
	}
	if g.Ambiguous && !g.Off {
		return fmt.Errorf("github repo %s is ambiguous across multiple accounts and must stay off until bound to an account", g.Repo)
	}
	if g.FullName != "" && g.CloneURL != "" {
		if _, _, err := GitHubRepoFor(g.FullName, g.CloneURL, ""); err != nil {
			return fmt.Errorf("github repo %s: %w", g.Repo, err)
		}
	}
	base := repoconfig.Config{
		Name:       g.Repo,
		CloneURL:   "git@github.com:owner/" + g.Repo + ".git",
		BaseBranch: "main",
	}
	return g.ApplyTo(base).Validate()
}

// ApplyTo overlays g's non-empty settings onto base.
func (g RepoOverride) ApplyTo(base repoconfig.Config) repoconfig.Config {
	cfg := base
	if cfg.Name == "" {
		cfg.Name = g.Repo
	}
	if g.Account != "" {
		cfg.Account = g.Account
	}
	if g.FullName != "" {
		cfg.FullName = g.FullName
	}
	if g.CloneURL != "" {
		cfg.CloneURL = g.CloneURL
	}
	if g.BaseBranch != "" {
		cfg.BaseBranch = g.BaseBranch
	}
	if len(g.Env) > 0 {
		cfg.Env = g.Env
	}
	if len(g.Setup) > 0 {
		cfg.Setup = g.Setup
	}
	if len(g.Checks) > 0 {
		cfg.Checks = g.Checks
	}
	if len(g.InstructionFiles) > 0 {
		cfg.InstructionFiles = g.InstructionFiles
	}
	if len(g.ProtectedPaths) > 0 {
		cfg.ProtectedPaths = g.ProtectedPaths
	}
	if len(g.BlockingSeverities) > 0 {
		cfg.BlockingSeverities = g.BlockingSeverities
	}
	if g.ReviewProvider != "" {
		cfg.ReviewProvider = g.ReviewProvider
	}
	cfg.CodeRabbitOff = g.CodeRabbitOff
	cfg.CodeRabbitDeepOff = g.CodeRabbitDeepOff
	cfg.CodeRabbitVerify = g.CodeRabbitVerify
	cfg.CodeRabbitPROff = g.CodeRabbitPROff
	if g.CodeRabbitMinSeverity != "" {
		cfg.CodeRabbitMinSeverity = g.CodeRabbitMinSeverity
	}
	if g.Model != "" {
		cfg.Model = g.Model
	}
	if g.Budget.MaxCheckFixes != nil {
		cfg.Budget.MaxCheckFixes = g.Budget.MaxCheckFixes
	}
	if g.Budget.MinorThreshold != nil {
		cfg.Budget.MinorThreshold = g.Budget.MinorThreshold
	}
	if g.Budget.MaxTokens != 0 {
		cfg.Budget.MaxTokens = g.Budget.MaxTokens
	}
	if g.Budget.ResetContextTokens != nil {
		v := *g.Budget.ResetContextTokens
		cfg.Budget.ResetContextTokens = &v
	}
	if g.Budget.MaxDuration != 0 {
		cfg.Budget.MaxDuration = g.Budget.MaxDuration
	}
	if g.Budget.AgentTimeout != 0 {
		cfg.Budget.AgentTimeout = g.Budget.AgentTimeout
	}
	if g.Spend.MaxTokens != 0 {
		cfg.Spend.MaxTokens = g.Spend.MaxTokens
	}
	if g.Spend.MaxReviews != 0 {
		cfg.Spend.MaxReviews = g.Spend.MaxReviews
	}
	if len(g.Reviewers) > 0 {
		cfg.Reviewers = g.Reviewers
	}
	if len(g.IgnoreChecks) > 0 {
		cfg.IgnoreChecks = g.IgnoreChecks
	}
	cfg.SandboxChecks = g.SandboxChecks
	if g.PRTemplate != "" {
		cfg.PRTemplate = g.PRTemplate
	}
	if g.PRAuthor != "" {
		cfg.PRAuthor = g.PRAuthor
	}
	if g.UIVerify != nil {
		cfg.UIVerify = g.UIVerify.Clone()
	}
	return cfg.WithDefaults()
}

// ShortRepoName returns the short repository config name for fullName.
func ShortRepoName(fullName string) string {
	if _, repo, ok := strings.Cut(fullName, "/"); ok {
		return repoconfig.ConfigName(repo)
	}
	return repoconfig.ConfigName(fullName)
}

// ReadRepoOverrides reads and validates the github entries from an
// orchestrator config file when the file exists.
func ReadRepoOverrides(orchPath string) ([]RepoOverride, error) {
	if orchPath == "" {
		return nil, nil
	}
	b, err := os.ReadFile(orchPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var m struct {
		Label         json.RawMessage `json:"label"`
		Every         json.RawMessage `json:"every"`
		MaxAttempts   json.RawMessage `json:"max_attempts"`
		MaxConcurrent json.RawMessage `json:"max_concurrent"`
		PruneDays     json.RawMessage `json:"prune_days"`
		GitHub        []RepoOverride  `json:"github"`
		Jira          json.RawMessage `json:"jira"`
		Teams         json.RawMessage `json:"teams"`
		Schedules     json.RawMessage `json:"schedules"`
		Models        json.RawMessage `json:"models"`
		AgentModel    json.RawMessage `json:"agent_model"`
		Approval      json.RawMessage `json:"approval"`
		Webhooks      json.RawMessage `json:"webhooks"`
		PickedUp      json.RawMessage `json:"picked_up"`
		Notify        json.RawMessage `json:"notify"`
		Hydrator      json.RawMessage `json:"hydrator"`
		Verifier      json.RawMessage `json:"verifier"`
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("parse %s: %w", orchPath, err)
	}
	if dec.More() {
		return nil, fmt.Errorf("parse %s: more than one JSON value", orchPath)
	}
	seen := map[string]bool{}
	for _, g := range m.GitHub {
		if err := g.Validate(); err != nil {
			return nil, fmt.Errorf("%s: %w", orchPath, err)
		}
		if seen[g.Repo] {
			return nil, fmt.Errorf("%s: github repo %s is listed more than once", orchPath, g.Repo)
		}
		seen[g.Repo] = true
	}
	return m.GitHub, nil
}

// ResolveOverride resolves nameOrFullName directly from overrides (and an
// optional pending override for that repo) when its entry is complete and does
// not need GitHub inspection.
func ResolveOverride(nameOrFullName string, overrides []RepoOverride, pending ...RepoOverride) (repoconfig.Config, bool, error) {
	byName := map[string]RepoOverride{}
	byFull := map[string]string{}
	for _, g := range overrides {
		byName[g.Repo] = g
		if o, r, err := GitHubRepoFor(g.FullName, g.CloneURL, ""); err == nil {
			byFull[strings.ToLower(o+"/"+r)] = g.Repo
		}
	}
	target := strings.TrimSpace(nameOrFullName)
	if owner, repo, ok := strings.Cut(target, "/"); ok {
		if repoName := byFull[strings.ToLower(owner+"/"+repo)]; repoName != "" {
			if g, ok := byName[repoName]; ok && g.Complete() {
				if err := g.Validate(); err != nil {
					return repoconfig.Config{}, true, err
				}
				cfg := g.ApplyTo(repoconfig.Config{Name: repoName}).WithDefaults()
				return cfg, true, cfg.Validate()
			}
		}
		return repoconfig.Config{}, false, nil
	}
	if !repoconfig.ValidName(target) {
		return repoconfig.Config{}, false, fmt.Errorf("repo name %q must be a repo name or OWNER/REPO", target)
	}
	disk, onDisk := byName[target]
	ov, hasOv := disk, onDisk
	if len(pending) > 0 {
		ov, hasOv = pending[0], true
	}
	sameShell := onDisk && disk.Complete() && ov.CloneURL == disk.CloneURL && ov.BaseBranch == disk.BaseBranch
	if hasOv && ov.Complete() && (sameShell || len(ov.Setup) > 0 || len(ov.Checks) > 0) {
		if err := ov.Validate(); err != nil {
			return repoconfig.Config{}, true, err
		}
		cfg := ov.ApplyTo(repoconfig.Config{Name: target}).WithDefaults()
		return cfg, true, cfg.Validate()
	}
	return repoconfig.Config{}, false, nil
}

// ResolveRepo resolves a repository's configuration from the App's
// installations by its short name or OWNER/REPO.
func (s Session) ResolveRepo(ctx context.Context, nameOrFullName string) (repoconfig.Config, error) {
	return s.ResolveRepoFrom(ctx, nameOrFullName, "")
}

// ResolveRepoFrom resolves a repository's configuration by its short name or
// OWNER/REPO, applying any per-repository settings from orchPath when the file
// exists.
func (s Session) ResolveRepoFrom(ctx context.Context, nameOrFullName, orchPath string) (repoconfig.Config, error) {
	overrides, err := ReadRepoOverrides(orchPath)
	if err != nil {
		return repoconfig.Config{}, err
	}
	return s.ResolveRepoWith(ctx, nameOrFullName, overrides)
}

// ResolveRepoWith resolves a repository's configuration by its short name or
// OWNER/REPO using overrides (and an optional pending override).
func (s Session) ResolveRepoWith(ctx context.Context, nameOrFullName string, overrides []RepoOverride, pending ...RepoOverride) (repoconfig.Config, error) {
	if cfg, ok, err := ResolveOverride(nameOrFullName, overrides, pending...); ok || err != nil {
		return cfg, err
	}
	byName := map[string]RepoOverride{}
	byFull := map[string]string{}
	taken := map[string]bool{}
	for _, g := range overrides {
		byName[g.Repo] = g
		if o, r, err := GitHubRepoFor(g.FullName, g.CloneURL, s.cfg.Web); err == nil {
			byFull[strings.ToLower(o+"/"+r)] = g.Repo
			taken[g.Repo] = true
		}
	}
	target := strings.TrimSpace(nameOrFullName)
	var (
		inst  InstalledRepo
		name  string
		ov    RepoOverride
		hasOv bool
	)
	if owner, repo, ok := strings.Cut(target, "/"); ok {
		info, err := s.RepoInfo(ctx, owner, repo)
		if err != nil {
			return repoconfig.Config{}, err
		}
		inst = info
		name = byFull[strings.ToLower(info.FullName)]
		if name == "" {
			if sh := ShortRepoName(info.FullName); sh != "" && !taken[sh] {
				if installed, err := s.InstalledRepos(ctx); err == nil {
					count := 0
					for _, r := range installed {
						if !r.Archived && byFull[strings.ToLower(r.FullName)] == "" && ShortRepoName(r.FullName) == sh {
							count++
						}
					}
					if count > 1 {
						taken[sh] = true
					}
				}
			}
			name = repoconfig.FreeName(info.FullName, taken)
		}
		ov, hasOv = byName[name]
	} else {
		ov, hasOv = byName[target]
		if len(pending) > 0 {
			ov, hasOv = pending[0], true
		}
		found := false
		if hasOv && (ov.FullName != "" || ov.CloneURL != "") {
			owner, repo, err := GitHubRepoFor(ov.FullName, ov.CloneURL, s.cfg.Web)
			if err != nil && ov.FullName != "" && ov.CloneURL != "" {
				return repoconfig.Config{}, err
			}
			if err == nil {
				byFull[strings.ToLower(owner+"/"+repo)] = target
				taken[target] = true
				if info, err := s.RepoInfo(ctx, owner, repo); err == nil {
					inst, name, found = info, target, true
				}
			}
		}
		if !found {
			installed, err := s.InstalledRepos(ctx)
			if err != nil {
				return repoconfig.Config{}, err
			}
			slices.SortFunc(installed, func(a, b InstalledRepo) int {
				return strings.Compare(strings.ToLower(a.FullName), strings.ToLower(b.FullName))
			})
			var matches []string
			shortCount := map[string]int{}
			for _, r := range installed {
				if r.Archived {
					continue
				}
				sh := ShortRepoName(r.FullName)
				if sh == target {
					matches = append(matches, r.FullName)
				}
				if byFull[strings.ToLower(r.FullName)] == "" && sh != "" {
					shortCount[sh]++
				}
			}
			if !taken[target] && len(matches) > 1 {
				return repoconfig.Config{}, fmt.Errorf("more than one repository is named %s (%s); set --clone-url to choose one", target, strings.Join(matches, ", "))
			}
			for sh, n := range shortCount {
				if n > 1 {
					taken[sh] = true
				}
			}
			var archivedMatch string
			for _, r := range installed {
				if r.Archived {
					if archivedMatch == "" && (ShortRepoName(r.FullName) == target || repoconfig.ConfigName(r.FullName) == target) {
						archivedMatch = r.FullName
					}
					continue
				}
				n := byFull[strings.ToLower(r.FullName)]
				if n == "" {
					n = repoconfig.FreeName(r.FullName, taken)
				}
				if n == target {
					inst, name, found = r, n, true
					break
				}
			}
			if !found && archivedMatch != "" {
				return repoconfig.Config{}, fmt.Errorf("%s is archived, so nothing can be pushed to it", archivedMatch)
			}
		}
		if !found {
			return repoconfig.Config{}, fmt.Errorf("the App is installed on no repository named %s", target)
		}
	}
	if inst.Archived {
		return repoconfig.Config{}, fmt.Errorf("%s is archived, so nothing can be pushed to it", inst.FullName)
	}
	return s.ResolveInstalled(ctx, name, inst, ov, hasOv)
}

// ErrEmptyRepo reports that a repository's target branch has no root files and
// no explicit setup or checks configured.
var ErrEmptyRepo = errors.New("empty repository")

// ResolveInstalled inspects an installed repository's root on its target branch
// and merges inferred setup and checks with ov.
func (s Session) ResolveInstalled(ctx context.Context, name string, inst InstalledRepo, ov RepoOverride, hasOverride bool) (repoconfig.Config, error) {
	branch := inst.DefaultBranch
	if hasOverride && ov.BaseBranch != "" {
		branch = ov.BaseBranch
	}
	owner, repo, _ := strings.Cut(inst.FullName, "/")
	has, scripts, err := s.InspectRepo(ctx, owner, repo, branch)
	if err != nil {
		return repoconfig.Config{}, err
	}
	if len(has) == 0 && (!hasOverride || (len(ov.Setup) == 0 && len(ov.Checks) == 0)) {
		return repoconfig.Config{}, fmt.Errorf("%w: %s/%s has no files on %s", ErrEmptyRepo, owner, repo, branch)
	}
	_, setup, checks, err := repoconfig.InferToolchain("auto", has, scripts)
	if err != nil {
		return repoconfig.Config{}, err
	}
	cfg := repoconfig.Config{
		Name:       name,
		Account:    s.cfg.AccountID,
		FullName:   inst.FullName,
		CloneURL:   inst.CloneURL,
		BaseBranch: inst.DefaultBranch,
		Setup:      setup,
		Checks:     checks,
	}
	if hasOverride {
		cfg = ov.ApplyTo(cfg)
	}
	cfg = cfg.WithDefaults()
	return cfg, cfg.Validate()
}
