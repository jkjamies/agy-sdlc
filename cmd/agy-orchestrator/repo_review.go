package main

import (
	"fmt"
	"slices"
	"strings"

	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
)

// setReviewProvider sets a repository's automated code review backend
// ("coderabbit", "agy", or "off"), matching repo set --review-provider.
func (e *env) setReviewProvider(repo, rawProvider string) (string, error) {
	if !repoconfig.ValidName(repo) {
		return "", fmt.Errorf("%q can't name a repo", repo)
	}
	provider := strings.ToLower(strings.TrimSpace(rawProvider))
	if provider == "" || !repoconfig.ValidReviewProvider(provider) {
		return "", fmt.Errorf("review provider must be coderabbit, agy, or off (got %q)", rawProvider)
	}
	_, onDisk := e.findGitHubRepo(repo)
	cfg, cfgErr := e.loadRepo(repo)
	if cfgErr != nil && !onDisk {
		return "", cfgErr
	}
	err := e.editGitHubRepos(func(list []githubRepo) ([]githubRepo, bool, error) {
		i := slices.IndexFunc(list, func(g githubRepo) bool { return g.Repo == repo })
		g := githubRepo{Repo: repo, Off: true}
		if i >= 0 {
			g = list[i]
		}
		applyReviewProviderOverride(&g, provider)
		if cfgErr == nil {
			g.FillShell(cfg)
		}
		if i >= 0 {
			list[i] = g
		} else {
			list = append(list, g)
		}
		return list, true, nil
	})
	if err != nil {
		return "", err
	}
	switch provider {
	case repoconfig.ReviewProviderAgy:
		return repo + " uses the separate read-only adversarial agy reviewer from the next run (with no CodeRabbit CLI or PR calls).", nil
	case repoconfig.ReviewProviderOff:
		return repo + "'s automated code review is off from the next run: changes that pass their checks open as drafts for you.", nil
	default:
		return repo + " uses CodeRabbit review from the next run.", nil
	}
}

// useCodeRabbitPR turns Ready-phase PR @coderabbitai review on or off for a
// repo, refusing changes unless CodeRabbit is the active review provider.
func (e *env) useCodeRabbitPR(repo string, on bool) (string, error) {
	if !repoconfig.ValidName(repo) {
		return "", fmt.Errorf("%q can't name a repo", repo)
	}
	cur, onDisk := e.findGitHubRepo(repo)
	if onDisk && cur.EffectiveReviewProvider() != repoconfig.ReviewProviderCodeRabbit {
		return "", fmt.Errorf("CodeRabbit review is not active for %s: select coderabbit review before changing PR review", repo)
	}
	cfg, cfgErr := e.loadRepo(repo)
	if cfgErr != nil && !onDisk {
		return "", cfgErr
	}
	if cfgErr == nil && cfg.EffectiveReviewProvider() != repoconfig.ReviewProviderCodeRabbit {
		return "", fmt.Errorf("CodeRabbit review is not active for %s: select coderabbit review before changing PR review", repo)
	}
	err := e.editGitHubRepos(func(list []githubRepo) ([]githubRepo, bool, error) {
		i := slices.IndexFunc(list, func(g githubRepo) bool { return g.Repo == repo })
		g := githubRepo{Repo: repo, Off: true}
		if i >= 0 {
			g = list[i]
		}
		if g.EffectiveReviewProvider() != repoconfig.ReviewProviderCodeRabbit {
			return nil, false, fmt.Errorf("CodeRabbit review is not active for %s: select coderabbit review before changing PR review", repo)
		}
		g.CodeRabbitPROff = !on
		if cfgErr == nil {
			g.FillShell(cfg)
		}
		if i >= 0 {
			list[i] = g
		} else {
			list = append(list, g)
		}
		return list, true, nil
	})
	if err != nil {
		return "", err
	}
	if on {
		return repo + " requests Ready-phase PR @coderabbitai review from the next run.", nil
	}
	return repo + " skips Ready-phase PR @coderabbitai review (local CLI review stays active) from the next run.", nil
}

// setCodeRabbitMinSeverity sets the minimum PR review thread severity floor
// for CodeRabbit threads (""/"all", "minor", "major", or "critical").
func (e *env) setCodeRabbitMinSeverity(repo, raw string) (string, error) {
	if !repoconfig.ValidName(repo) {
		return "", fmt.Errorf("%q can't name a repo", repo)
	}
	norm := normalizeMinSeverity(raw)
	if !repoconfig.ValidMinSeverity(norm) {
		return "", fmt.Errorf("CodeRabbit min severity must be all, minor, major, or critical (got %q)", raw)
	}
	cur, onDisk := e.findGitHubRepo(repo)
	if onDisk && cur.EffectiveReviewProvider() != repoconfig.ReviewProviderCodeRabbit {
		return "", fmt.Errorf("CodeRabbit review is not active for %s: select coderabbit review before changing min severity", repo)
	}
	cfg, cfgErr := e.loadRepo(repo)
	if cfgErr != nil && !onDisk {
		return "", cfgErr
	}
	if cfgErr == nil && cfg.EffectiveReviewProvider() != repoconfig.ReviewProviderCodeRabbit {
		return "", fmt.Errorf("CodeRabbit review is not active for %s: select coderabbit review before changing min severity", repo)
	}
	err := e.editGitHubRepos(func(list []githubRepo) ([]githubRepo, bool, error) {
		i := slices.IndexFunc(list, func(g githubRepo) bool { return g.Repo == repo })
		g := githubRepo{Repo: repo, Off: true}
		if i >= 0 {
			g = list[i]
		}
		if g.EffectiveReviewProvider() != repoconfig.ReviewProviderCodeRabbit {
			return nil, false, fmt.Errorf("CodeRabbit review is not active for %s: select coderabbit review before changing min severity", repo)
		}
		g.CodeRabbitMinSeverity = norm
		if cfgErr == nil {
			g.FillShell(cfg)
		}
		if i >= 0 {
			list[i] = g
		} else {
			list = append(list, g)
		}
		return list, true, nil
	})
	if err != nil {
		return "", err
	}
	if norm == "" {
		return repo + " handles all actionable CodeRabbit PR threads from the next pass.", nil
	}
	return fmt.Sprintf("%s skips CodeRabbit PR threads below %s unless owner-endorsed from the next pass.", repo, norm), nil
}
