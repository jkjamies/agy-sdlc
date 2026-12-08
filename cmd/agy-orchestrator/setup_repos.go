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

// CodeRabbit turns the CodeRabbit CLI review of a repo's changes on or off,
// as repo coderabbit does.
func (s *setup) CodeRabbit(repo string, on bool) (string, error) { return s.e.useCodeRabbit(repo, on) }

// CodeRabbitDeep turns CodeRabbit CLI --deep on or off for a repo's Checkout
// Review #1, as repo coderabbit-deep does.
func (s *setup) CodeRabbitDeep(repo string, on bool) (string, error) {
	return s.e.useCodeRabbitDeep(repo, on)
}

// CodeRabbitVerify turns PR-side CodeRabbit Verify on or off for a repo's
// draft pull requests, as repo coderabbit-verify does.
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
	if g.Budget.MaxReviews != 0 {
		r.MaxReviews = strconv.Itoa(g.Budget.MaxReviews)
	}
	if g.Budget.MaxVerifies != nil {
		r.MaxVerifies = strconv.Itoa(*g.Budget.MaxVerifies)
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
	if v := strings.TrimSpace(f.MaxReviews); v == "" {
		b.MaxReviews = 0
	} else {
		n, err := strconv.Atoi(v)
		if err != nil || n < repoconfig.MinBudgetReviews || n > repoconfig.MaxBudgetReviews {
			return fmt.Errorf("CodeRabbit reviews per run must be between %d and %d", repoconfig.MinBudgetReviews, repoconfig.MaxBudgetReviews)
		}
		b.MaxReviews = n
	}
	if v := strings.TrimSpace(f.MaxVerifies); v == "" {
		b.MaxVerifies = nil
	} else {
		n, err := strconv.Atoi(v)
		if err != nil || n < repoconfig.MinBudgetVerifies || n > repoconfig.MaxBudgetVerifies {
			return fmt.Errorf("CodeRabbit verifies per run must be between %d and %d", repoconfig.MinBudgetVerifies, repoconfig.MaxBudgetVerifies)
		}
		b.MaxVerifies = &n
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

// Repo saves a repository's base branch, model, iteration and spend overrides
// from the setup page.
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
	g, _ := s.e.findGitHubRepo(repo)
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
		return "", err
	}
	var saved githubRepo
	err = s.e.editConfig(func(m map[string]json.RawMessage) error {
		var list []githubRepo
		if raw, ok := m["github"]; ok && string(raw) != "null" {
			if err := json.Unmarshal(raw, &list); err != nil {
				return fmt.Errorf("github: %w", err)
			}
		}
		i := slices.IndexFunc(list, func(g githubRepo) bool { return g.Repo == repo })
		cur := githubRepo{Repo: repo, Off: true}
		if i >= 0 {
			cur = list[i]
		}
		cur.CustomBase = true
		cur.BaseBranch = base
		cur.Model = model
		if err := applyRepoLimits(f, &cur.Budget, &cur.Spend); err != nil {
			return err
		}
		if err := cur.Validate(); err != nil {
			return err
		}
		cur.FillShell(cfg)
		saved = cur
		if i >= 0 {
			list[i] = cur
		} else {
			list = append(list, cur)
		}
		b, err := json.Marshal(list)
		m["github"] = b
		return err
	}, nil)
	if err != nil {
		return "", err
	}
	if len(saved.Setup) == 0 && len(saved.Checks) == 0 && saved.Complete() {
		_, _ = s.e.inferChecks(ctx, saved.ApplyTo(repoconfig.Config{Name: repo}).WithDefaults(), saved, true)
	}
	return "Saved " + repo + "'s settings.", nil
}

// AgentModel sets the default, the plan model, the hydrator model, and the
// rules together, as the form holds them, as model set does.
func (s *setup) AgentModel(f page.AgentModelForm) (string, error) {
	rules := strings.Split(f.Rules, "\n")
	return s.e.setAgentModel(agentModelChange{Default: &f.Default, Plan: &f.Plan, Hydrator: &f.Hydrator, Rules: &rules})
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
