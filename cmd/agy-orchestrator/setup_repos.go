package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/notify"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/page"
	"github.com/jkjamies/agy-sdlc/internal/platform/app"
	"github.com/jkjamies/agy-sdlc/internal/platform/gitx"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
)

// defaultTeamsWebhook is where setup keeps the Teams Power Automate
// webhook URL, unless the config names another file.
const defaultTeamsWebhook = "~/" + layout.HomeDirName + "/secrets/teams-webhook"

// Teams posts a test card to the Teams channel, and when save is set and
// Teams takes it, saves the webhook URL to its private file and updates the
// orchestrator config. A blank webhookURL keeps the one already saved.
func (s *setup) Teams(ctx context.Context, webhookURL string, save bool) (string, error) {
	webhookFile := defaultTeamsWebhook
	raw := strings.TrimSpace(webhookURL)
	keep := raw == ""
	edits.Lock()
	if c, err := loadConfig(s.e.orchPath); err == nil && c.Teams != nil && c.Teams.WebhookFile != "" {
		webhookFile = c.Teams.WebhookFile
	}
	var werr error
	if keep {
		raw, werr = readSecret(app.ExpandHome(webhookFile))
	}
	edits.Unlock()
	if keep && werr != nil {
		return "", fmt.Errorf("enter the Teams webhook URL: there is none to keep (%v)", werr)
	}
	checked, err := notify.CheckTeamsURL(raw)
	if err != nil {
		return "", err
	}
	ask, cancel := context.WithTimeout(ctx, jiraWait)
	defer cancel()
	if err := (notify.Teams{WebhookURL: checked, HTTP: s.e.jiraHTTP}).Test(ask); err != nil {
		return "", fmt.Errorf("Teams didn't take the test card: %w", err)
	}
	if !save {
		return "Posted a test card to Teams. Nothing is saved until you save.", nil
	}
	writeWebhook := func() error {
		if keep {
			return nil
		}
		path := app.ExpandHome(webhookFile)
		if err := os.MkdirAll(filepath.Dir(path), layout.DirMode); err != nil {
			return err
		}
		return writePrivate(path, checked+"\n")
	}
	err = s.e.editConfig(func(m map[string]json.RawMessage) error {
		tc := teamsConfig{WebhookFile: webhookFile}
		if prev, ok := m["teams"]; ok && string(prev) != "null" {
			var cur teamsConfig
			if json.Unmarshal(prev, &cur) == nil {
				tc.Off = cur.Off
			}
		}
		b, err := json.Marshal(tc)
		m["teams"] = b
		return err
	}, writeWebhook)
	if err != nil {
		return "", fmt.Errorf("posted a test card to Teams, but nothing was saved: %w", err)
	}
	return "Posted a test card to Teams. Saved: the next pass uses it.", nil
}

// TeamsOn posts to the Teams channel, or stops, as teams on and off do.
func (s *setup) TeamsOn(on bool) (string, error) { return s.e.teamsOn(on) }

func (e *env) teamsOn(on bool) (string, error) {
	err := e.editConfig(func(m map[string]json.RawMessage) error {
		raw, ok := m["teams"]
		if !ok || string(raw) == "null" {
			return errors.New("Teams isn't set up: agy-orchestrator teams set, or the page's Teams form, sets it up")
		}
		o, err := parseObject(raw)
		if err != nil {
			return fmt.Errorf("teams: %w", err)
		}
		if on {
			o.Delete("off")
		} else if err := o.Set("off", true); err != nil {
			return err
		}
		b, err := o.indented()
		m["teams"] = b
		return err
	}, nil)
	if err != nil {
		return "", err
	}
	if on {
		return "Teams updates are on from the next pass.", nil
	}
	return "Teams updates are off from the next pass. The webhook URL is kept, for teams on.", nil
}

// Tickets takes repo's GitHub issues as tickets, or stops.
func (s *setup) Tickets(repo string, on bool) (string, error) { return s.e.takeIssues(repo, on) }

// ReviewProvider sets a repository's automated code review backend
// ("coderabbit", "agy", or "off"), matching repo set --review-provider.
func (s *setup) ReviewProvider(repo, provider string) (string, error) {
	return s.e.setReviewProvider(repo, provider)
}

// CodeRabbit turns the CodeRabbit CLI review of a repo's changes on or off,
// as repo coderabbit does.
func (s *setup) CodeRabbit(repo string, on bool) (string, error) { return s.e.useCodeRabbit(repo, on) }

// CodeRabbitDeep turns CodeRabbit CLI --deep on or off for a repo's Checkout
// Review #1, as repo coderabbit-deep does.
func (s *setup) CodeRabbitDeep(repo string, on bool) (string, error) {
	return s.e.useCodeRabbitDeep(repo, on)
}

// CodeRabbitPR turns Ready-phase PR @coderabbitai review on or off for a repo,
// matching repo set --coderabbit-pr.
func (s *setup) CodeRabbitPR(repo string, on bool) (string, error) {
	return s.e.useCodeRabbitPR(repo, on)
}

// CodeRabbitMinSeverity sets the minimum CodeRabbit PR thread severity floor,
// matching repo set --coderabbit-min-severity.
func (s *setup) CodeRabbitMinSeverity(repo, severity string) (string, error) {
	return s.e.setCodeRabbitMinSeverity(repo, severity)
}

// CodeRabbitVerify turns PR-side CodeRabbit Verify on or off for a repo's
// medium/high-risk ready pull requests, as repo coderabbit-verify does.
func (s *setup) CodeRabbitVerify(repo string, on bool) (string, error) {
	return s.e.useCodeRabbitVerify(repo, on)
}

// Star stars or unstars a repo on the setup page.
func (s *setup) Star(repo string, on bool) (string, error) { return s.e.starRepo(repo, on) }

// Infer inspects a repository's root files on GitHub and replaces its setup and
// checks in the orchestrator config, as repo infer does.
func (s *setup) Infer(ctx context.Context, repo string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, installedWait)
	defer cancel()
	return s.e.inferRepo(ctx, strings.TrimSpace(repo))
}

// fillRepoOverrideState copies any explicit iteration and spend overrides from
// g onto r as form strings, leaving unset fields empty so defaults show as
// placeholders.
func fillRepoOverrideState(r *page.RepoState, g githubRepo) {
	if g.Budget.MaxCheckFixes != nil {
		r.MaxCheckFixes = strconv.Itoa(*g.Budget.MaxCheckFixes)
	}
	if g.Budget.MinorThreshold != nil {
		r.MinorThreshold = strconv.Itoa(*g.Budget.MinorThreshold)
	}
	if g.Budget.MaxTokens != 0 {
		r.MaxTokens = strconv.FormatInt(g.Budget.MaxTokens, 10)
	}
	if g.Budget.MaxDuration != 0 {
		r.MaxDuration = time.Duration(g.Budget.MaxDuration).String()
	}
	if g.Spend.MaxTokens != 0 {
		r.SpendTokens = strconv.FormatInt(g.Spend.MaxTokens, 10)
	}
	if g.Spend.MaxReviews != 0 {
		r.SpendReviews = strconv.Itoa(g.Spend.MaxReviews)
	}
}

// applyRepoLimits parses optional iteration and spend overrides from f onto b
// and sp, clearing fields left blank so defaults apply.
func applyRepoLimits(f page.RepoForm, b *repoconfig.Budget, sp *repoconfig.Spend) error {
	if v := strings.TrimSpace(f.MaxCheckFixes); v == "" {
		b.MaxCheckFixes = nil
	} else {
		n, err := strconv.Atoi(v)
		if err != nil || n < repoconfig.MinCheckFixes || n > repoconfig.MaxCheckFixes {
			return fmt.Errorf("check-fix turns must be between %d and %d", repoconfig.MinCheckFixes, repoconfig.MaxCheckFixes)
		}
		b.MaxCheckFixes = &n
	}
	if v := strings.TrimSpace(f.MinorThreshold); v == "" {
		b.MinorThreshold = nil
	} else {
		n, err := strconv.Atoi(v)
		if err != nil || n < repoconfig.MinMinorThreshold || n > repoconfig.MaxMinorThreshold {
			return fmt.Errorf("minor finding threshold must be between %d and %d", repoconfig.MinMinorThreshold, repoconfig.MaxMinorThreshold)
		}
		b.MinorThreshold = &n
	}
	if v := strings.TrimSpace(f.MaxTokens); v == "" {
		b.MaxTokens = 0
	} else {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < repoconfig.MinBudgetTokens || n > repoconfig.MaxBudgetTokens {
			return fmt.Errorf("run token cap must be between %d and %d", repoconfig.MinBudgetTokens, repoconfig.MaxBudgetTokens)
		}
		b.MaxTokens = n
	}
	if v := strings.TrimSpace(f.MaxDuration); v == "" {
		b.MaxDuration = 0
	} else {
		d, err := time.ParseDuration(v)
		if err != nil || d < repoconfig.MinBudgetDuration || d > repoconfig.MaxBudgetDuration {
			return errors.New("run duration cap must be between 10m and 12h")
		}
		b.MaxDuration = repoconfig.Duration(d)
	}
	if v := strings.TrimSpace(f.SpendTokens); v == "" {
		sp.MaxTokens = 0
	} else {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < repoconfig.MinSpendTokens || n > repoconfig.MaxSpendTokens {
			return fmt.Errorf("ticket token spend cap must be between %d and %d", repoconfig.MinSpendTokens, repoconfig.MaxSpendTokens)
		}
		sp.MaxTokens = n
	}
	if v := strings.TrimSpace(f.SpendReviews); v == "" {
		sp.MaxReviews = 0
	} else {
		n, err := strconv.Atoi(v)
		if err != nil || n < repoconfig.MinSpendReviews || n > repoconfig.MaxSpendReviews {
			return fmt.Errorf("ticket review spend cap must be between %d and %d", repoconfig.MinSpendReviews, repoconfig.MaxSpendReviews)
		}
		sp.MaxReviews = n
	}
	return nil
}

func normalizedAccountWeb(web string) string {
	web = strings.TrimSpace(web)
	if web == "" {
		return "https://github.com"
	}
	return web
}

// cloneOriginDiffers reports whether cloneURL points to a different GitHub
// server than web, checking HTTPS origins (scheme, host, port) and SSH clone
// URL hostnames while preserving same-origin SSH overrides and local paths.
func cloneOriginDiffers(cloneURL, web string) bool {
	cloneURL = strings.TrimSpace(cloneURL)
	if cloneURL == "" {
		return false
	}
	web = normalizedAccountWeb(web)
	if cloneOrig, err := gitx.HTTPSOrigin(cloneURL); err == nil {
		webOrig, werr := gitx.HTTPSOrigin(web)
		if werr != nil {
			return false
		}
		return cloneOrig != webOrig
	}
	if cloneHost, ok := cloneURLHostname(cloneURL); ok {
		if webHost, ok2 := cloneURLHostname(web); ok2 {
			return cloneHost != webHost
		}
	}
	return false
}

func applyRepoAccountBinding(e *env, g *githubRepo, accountID string) (originChanged bool, web string, err error) {
	if !app.ValidAccountID(accountID) {
		return false, "", errInvalidAccountID
	}
	reg, err := e.registry()
	if err != nil {
		return false, "", err
	}
	ac, err := reg.ResolveAccount(accountID)
	if err != nil {
		return false, "", err
	}
	prevWeb := ""
	if g.Account != "" {
		prevWeb, _ = e.accountWeb(g.Account)
	}
	web = normalizedAccountWeb(ac.Web)
	originChanged = cloneOriginDiffers(g.CloneURL, web)
	g.Account = accountID
	g.Ambiguous = false
	if originChanged {
		if g.FullName == "" {
			if o, r, gerr := app.GitHubRepoFor("", g.CloneURL, prevWeb); gerr == nil {
				g.FullName = o + "/" + r
			}
		}
		g.CloneURL = ""
		if !g.CustomBase {
			g.BaseBranch = ""
		}
	}
	return originChanged, web, nil
}

// RepoAccount binds or reassigns repo to accountID, clearing ambiguous state
// and refreshing clone metadata when the account's GitHub origin changes.
func (s *setup) RepoAccount(ctx context.Context, repo, accountID string) (string, error) {
	repo = strings.TrimSpace(repo)
	if !repoconfig.ValidName(repo) {
		return "", fmt.Errorf("%q can't name a repo", repo)
	}
	accountID = strings.TrimSpace(accountID)
	if accountID == "" {
		return "", errors.New("choose a GitHub account to bind")
	}
	g, _ := s.e.findGitHubRepo(repo)
	originChanged, web, err := applyRepoAccountBinding(s.e, &g, accountID)
	if err != nil {
		return "", err
	}
	if err := g.Validate(); err != nil {
		return "", err
	}
	bindCtx, cancel := context.WithTimeout(ctx, installedWait)
	defer cancel()
	cfg, err := s.e.loadRepoWith(bindCtx, repo, g, true)
	if err != nil {
		if originChanged {
			return "", fmt.Errorf("cannot resolve clone URL for %s under account %s: %w", repo, accountID, err)
		}
		return "", err
	}
	if originChanged && (cfg.CloneURL == "" || cloneOriginDiffers(cfg.CloneURL, web)) {
		return "", fmt.Errorf("cannot establish a clone URL for %s matching account %s", repo, accountID)
	}
	if cfg.FullName == "" && cfg.CloneURL != "" {
		if o, r, gerr := app.GitHubRepoFor("", cfg.CloneURL, web); gerr == nil {
			cfg.FullName = o + "/" + r
		}
	}
	var saved githubRepo
	err = s.e.editGitHubRepos(func(list []githubRepo) ([]githubRepo, bool, error) {
		i := slices.IndexFunc(list, func(g githubRepo) bool { return g.Repo == repo })
		cur := githubRepo{Repo: repo, Off: true}
		if i >= 0 {
			cur = list[i]
		}
		curOriginChanged, curWeb, berr := applyRepoAccountBinding(s.e, &cur, accountID)
		if berr != nil {
			return nil, false, berr
		}
		if (cfg.CloneURL != "" && cloneOriginDiffers(cfg.CloneURL, curWeb)) || (curOriginChanged && cfg.CloneURL == "") {
			return nil, false, fmt.Errorf("cannot establish a clone URL for %s matching account %s", repo, accountID)
		}
		if err := cur.Validate(); err != nil {
			return nil, false, err
		}
		cur.FillShell(cfg)
		saved = cur
		if i >= 0 {
			list[i] = cur
		} else {
			list = append(list, cur)
		}
		return list, true, nil
	})
	if err != nil {
		return "", err
	}
	if len(saved.Setup) == 0 && len(saved.Checks) == 0 && saved.Complete() {
		_, _ = s.e.inferChecks(bindCtx, saved.ApplyTo(repoconfig.Config{Name: repo}).WithDefaults(), saved, true)
	}
	return fmt.Sprintf("Bound %s to account %s.", repo, accountID), nil
}

// Repo saves a repository's account binding, base branch, model, iteration, and
// spend overrides from the setup page.
func (s *setup) Repo(f page.RepoForm) (string, error) {
	repo := strings.TrimSpace(f.Repo)
	if !repoconfig.ValidName(repo) {
		return "", fmt.Errorf("%q can't name a repo", repo)
	}
	base := strings.TrimSpace(f.Base)
	if base == "" {
		return "", errors.New("base branch is required")
	}
	model := strings.TrimSpace(f.Model)
	account := strings.TrimSpace(f.Account)
	g, has := s.e.findGitHubRepo(repo)
	originChanged := false
	web := ""
	if account != "" {
		if account != g.Account || g.Ambiguous {
			var berr error
			originChanged, web, berr = applyRepoAccountBinding(s.e, &g, account)
			if berr != nil {
				return "", berr
			}
		} else {
			reg, rerr := s.e.registry()
			if rerr != nil {
				return "", rerr
			}
			if _, rerr := reg.ResolveAccount(account); rerr != nil {
				return "", rerr
			}
		}
	} else if has && g.Ambiguous {
		return "", fmt.Errorf("repo %s is visible to multiple GitHub accounts; choose an account to bind it", repo)
	} else if f.AccountSet && has && g.Account != "" {
		return "", fmt.Errorf("choose a GitHub account for %s: an existing account binding cannot be cleared from settings", repo)
	} else if !has && g.Account == "" {
		if reg, rerr := s.e.registry(); rerr == nil {
			if sole, derr := reg.DefaultAccountID(); derr == nil {
				g.Account = sole
			}
		}
	}
	g.CustomBase = true
	g.BaseBranch = base
	g.Model = model
	if err := applyRepoLimits(f, &g.Budget, &g.Spend); err != nil {
		return "", err
	}
	if err := g.Validate(); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), installedWait)
	defer cancel()
	cfg, err := s.e.loadRepoWith(ctx, repo, g, true)
	if err != nil {
		if originChanged {
			return "", fmt.Errorf("cannot resolve clone URL for %s under account %s: %w", repo, account, err)
		}
		return "", err
	}
	if originChanged && (cfg.CloneURL == "" || cloneOriginDiffers(cfg.CloneURL, web)) {
		return "", fmt.Errorf("cannot establish a clone URL for %s matching account %s", repo, account)
	}
	if cfg.FullName == "" && cfg.CloneURL != "" {
		resWeb := web
		if resWeb == "" && g.Account != "" {
			resWeb, _ = s.e.accountWeb(g.Account)
		}
		if o, r, gerr := app.GitHubRepoFor("", cfg.CloneURL, resWeb); gerr == nil {
			cfg.FullName = o + "/" + r
		}
	}
	var saved githubRepo
	err = s.e.editGitHubRepos(func(list []githubRepo) ([]githubRepo, bool, error) {
		i := slices.IndexFunc(list, func(g githubRepo) bool { return g.Repo == repo })
		cur := githubRepo{Repo: repo, Off: true}
		if i >= 0 {
			cur = list[i]
		}
		if account != "" {
			if account != cur.Account || cur.Ambiguous {
				curOriginChanged, curWeb, berr := applyRepoAccountBinding(s.e, &cur, account)
				if berr != nil {
					return nil, false, berr
				}
				if (cfg.CloneURL != "" && cloneOriginDiffers(cfg.CloneURL, curWeb)) || (curOriginChanged && cfg.CloneURL == "") {
					return nil, false, fmt.Errorf("cannot establish a clone URL for %s matching account %s", repo, account)
				}
			}
		} else if cur.Ambiguous {
			return nil, false, fmt.Errorf("repo %s is visible to multiple GitHub accounts; choose an account to bind it", repo)
		} else if f.AccountSet && cur.Account != "" {
			return nil, false, fmt.Errorf("choose a GitHub account for %s: an existing account binding cannot be cleared from settings", repo)
		} else if cur.Account == "" && g.Account != "" {
			cur.Account = g.Account
			cur.Ambiguous = false
		}
		cur.CustomBase = true
		cur.BaseBranch = base
		cur.Model = model
		if err := applyRepoLimits(f, &cur.Budget, &cur.Spend); err != nil {
			return nil, false, err
		}
		if err := cur.Validate(); err != nil {
			return nil, false, err
		}
		cur.FillShell(cfg)
		saved = cur
		if i >= 0 {
			list[i] = cur
		} else {
			list = append(list, cur)
		}
		return list, true, nil
	})
	if err != nil {
		return "", err
	}
	if len(saved.Setup) == 0 && len(saved.Checks) == 0 && saved.Complete() {
		_, _ = s.e.inferChecks(ctx, saved.ApplyTo(repoconfig.Config{Name: repo}).WithDefaults(), saved, true)
	}
	return "Saved " + repo + "'s settings.", nil
}

// AgentModel sets the default, route, triage, plan, review, hydrator, verify
// models, and the rules together, as the form holds them, as model set does.
func (s *setup) AgentModel(f page.AgentModelForm) (string, error) {
	rules := strings.Split(f.Rules, "\n")
	return s.e.setAgentModel(agentModelChange{
		Default:  &f.Default,
		Route:    &f.Route,
		Triage:   &f.Triage,
		Plan:     &f.Plan,
		Review:   &f.Review,
		Hydrator: &f.Hydrator,
		Verify:   &f.Verify,
		Rules:    &rules,
	})
}

// AgyModels lists the models agy can run, as model list does.
func (s *setup) AgyModels(ctx context.Context) ([]page.AgyModel, error) {
	listed, err := s.e.agyModels(ctx)
	models := make([]page.AgyModel, 0, len(listed))
	for _, m := range listed {
		models = append(models, page.AgyModel{ID: m.ID, Label: m.Label})
	}
	return models, err
}
