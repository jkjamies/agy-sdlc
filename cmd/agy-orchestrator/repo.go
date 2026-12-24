package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/url"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/app"
	"github.com/jkjamies/agy-sdlc/internal/platform/gitx"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
)

const (
	repoUsage                 = "usage: agy-orchestrator repo set NAME [flags] | repo verify NAME [flags] | repo infer NAME | repo issues NAME on|off | repo coderabbit NAME on|off | repo coderabbit-deep NAME on|off | repo coderabbit-verify NAME on|off | repo sync [--account ID] [--refresh]"
	repoSyncUsage             = "usage: agy-orchestrator repo sync [--account ID] [--refresh]"
	repoInferUsage            = "usage: agy-orchestrator repo infer NAME"
	repoSetUsage              = "usage: agy-orchestrator repo set NAME [--account ID] [--base BRANCH] [--clone-url URL] [--setup COMMAND]... [--check NAME=COMMAND]... [--reviewer LOGIN]... [--ignore-check NAME]... [--no-ignore-checks] [--sandbox-checks=true|false] [--review-provider coderabbit|agy|off] [--coderabbit=true|false] [--coderabbit-deep=true|false] [--coderabbit-verify=true|false] [--coderabbit-pr=true|false] [--coderabbit-min-severity all|minor|major|critical] [--model MODEL] [--max-check-fixes N] [--minor-threshold N] [--max-tokens N] [--max-duration DURATION] [--spend-tokens N] [--spend-reviews N]"
	repoIssuesUsage           = "usage: agy-orchestrator repo issues NAME on|off"
	repoCodeRabbitUsage       = "usage: agy-orchestrator repo coderabbit NAME on|off"
	repoCodeRabbitDeepUsage   = "usage: agy-orchestrator repo coderabbit-deep NAME on|off"
	repoCodeRabbitVerifyUsage = "usage: agy-orchestrator repo coderabbit-verify NAME on|off"
)

// repoCommands are repo's subcommands, by name, which the runbook's Commands
// table lists, each, and no other.
func repoCommands() map[string]func([]string) (int, error) {
	return map[string]func([]string) (int, error){
		"set":               repoSetCmd,
		"verify":            repoVerifyCmd,
		"infer":             repoInferCmd,
		"issues":            repoIssuesCmd,
		"coderabbit":        repoCodeRabbitCmd,
		"coderabbit-deep":   repoCodeRabbitDeepCmd,
		"coderabbit-verify": repoCodeRabbitVerifyCmd,
		"sync":              repoSyncCmd,
	}
}

// repoCmd changes a repository's settings, re-infers its toolchain, takes its
// GitHub issues as tickets or stops, turns CodeRabbit review, deep review, or
// verify on or off, or syncs the repositories GitHub shows.
func repoCmd(args []string) (int, error) {
	if len(args) == 0 {
		return 1, errors.New(repoUsage)
	}
	if cmd := repoCommands()[args[0]]; cmd != nil {
		return cmd(args[1:])
	}
	return 1, fmt.Errorf("%q isn't a repo command; %s", args[0], repoUsage)
}

// repoSyncCmd adds the repositories GitHub shows to the orchestrator config.
// Without --account, it syncs all configured accounts and flags cross-account
// collisions; with --account ID, it scopes sync and --refresh to that account.
func repoSyncCmd(args []string) (int, error) {
	fs, e := newFlags("repo sync")
	accountFlag := fs.String("account", "", "sync only this GitHub account ID (omit to sync all configured accounts)")
	refresh := fs.Bool("refresh", false, "list a token's repositories from GitHub again, not from the cache")
	if err := fs.Parse(args); err != nil {
		return 1, err
	}
	if fs.NArg() > 0 {
		return 1, errors.New(repoSyncUsage)
	}
	if _, err := os.Stat(e.orchPath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 1, fmt.Errorf("no orchestrator config at %s; run agy-orchestrator init first", e.orchPath)
		}
		return 1, err
	}
	reg, err := e.registry()
	if err != nil {
		return 1, err
	}
	if *accountFlag != "" {
		ac, err := reg.ResolveAccount(*accountFlag)
		if err != nil {
			return 1, err
		}
		if *refresh {
			ac = e.applySingleLoginOverride(ac, len(reg.Order))
			if err := app.NewSession(ac).RefreshRepos(); err != nil {
				return 1, err
			}
		}
	} else {
		if len(reg.Order) == 0 {
			return 1, fmt.Errorf("%w: run agy-orchestrator init or agy-orchestrator account add", app.ErrNoAccounts)
		}
		if *refresh {
			for _, ac := range reg.AllConfigs() {
				ac = e.applySingleLoginOverride(ac, len(reg.Order))
				if err := app.NewSession(ac).RefreshRepos(); err != nil {
					return 1, err
				}
			}
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, syncWait)
	defer cancel()
	rep, err := e.syncReposFor(ctx, *accountFlag)
	for _, amb := range rep.Ambiguous {
		fmt.Printf("Warning: %s is visible to multiple accounts and left off; bind with agy-orchestrator repo set %s --account ID\n", printable(amb.Detail), printable(amb.Repo))
	}
	if rep.Deferred > 0 {
		fmt.Printf("Note: deferred %d newly discovered repository binding(s) because not all configured accounts were synced; run agy-orchestrator repo sync to bind them.\n", rep.Deferred)
	}
	if err != nil {
		return 1, err
	}
	fmt.Println("Synced the repositories GitHub shows into " + e.orchPath + ".")
	return 0, nil
}

// leading takes the arguments before the first flag, so that flags may
// follow them, as in repo set NAME --coderabbit=false.
func leading(args []string) (pos, rest []string) {
	for len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		pos, args = append(pos, args[0]), args[1:]
	}
	return pos, args
}

// checkList is --check, once per check, as NAME=COMMAND.
type checkList []repoconfig.Check

func (c *checkList) String() string { return "" }

func (c *checkList) Set(v string) error {
	name, command, _ := strings.Cut(v, "=")
	name, words := strings.TrimSpace(name), strings.Fields(command)
	if name == "" || len(words) == 0 {
		return errors.New("a check is NAME=COMMAND, such as test=npm test")
	}
	*c = append(*c, repoconfig.Check{Name: name, Command: words})
	return nil
}

// commandList is a flag given once per command, its words split at spaces.
type commandList []repoconfig.Command

func (c *commandList) String() string { return "" }

func (c *commandList) Set(v string) error {
	words := strings.Fields(v)
	if len(words) == 0 {
		return errors.New("a command needs a word, such as npm ci")
	}
	*c = append(*c, words)
	return nil
}

// wordList is a flag given once per word.
type wordList []string

func (w *wordList) String() string { return "" }

func (w *wordList) Set(v string) error {
	if v = strings.TrimSpace(v); v == "" {
		return errors.New("it needs a value")
	}
	*w = append(*w, v)
	return nil
}

type repoSetFlags struct {
	account               *string
	base                  *string
	cloneURL              *string
	setupCommands         commandList
	checks                checkList
	reviewers             wordList
	ignore                wordList
	noIgnore              *bool
	sandbox               *bool
	reviewProvider        *string
	coderabbit            *bool
	coderabbitDeep        *bool
	coderabbitVerify      *bool
	coderabbitPR          *bool
	coderabbitMinSeverity *string
	model                 *string
	maxCheckFixes         *int
	minorThreshold        *int
	maxTokens             *int64
	maxDuration           *time.Duration
	spendTokens           *int64
	spendReviews          *int
}

func bindRepoSetFlags(fs *flag.FlagSet) *repoSetFlags {
	f := &repoSetFlags{
		account:               fs.String("account", "", "GitHub account ID to bind this repository to"),
		base:                  fs.String("base", "", "the branch its pull requests go to"),
		cloneURL:              fs.String("clone-url", "", "where to clone it from, over SSH"),
		noIgnore:              fs.Bool("no-ignore-checks", false, "ignore none of its pull requests' checks"),
		sandbox:               fs.Bool("sandbox-checks", false, "run its setup and checks under Seatbelt, denied your secrets"),
		reviewProvider:        fs.String("review-provider", "", "automated code review backend: coderabbit, agy (read-only adversarial agy session), or off (drafts)"),
		coderabbit:            fs.Bool("coderabbit", true, "review its changes with the CodeRabbit CLI; false sends those that pass their checks up as drafts for you"),
		coderabbitDeep:        fs.Bool("coderabbit-deep", true, "run the local CLI review with --deep (full PR review policy); false runs a standard diff-focused CLI review"),
		coderabbitVerify:      fs.Bool("coderabbit-verify", false, "post @coderabbitai verify once per medium/high-risk ready pull request (CodeRabbit-side Verify setup is configured manually per project)"),
		coderabbitPR:          fs.Bool("coderabbit-pr", true, "post @coderabbitai review on ready heads and wait for CodeRabbit PR review; false skips PR review while keeping local CLI review"),
		coderabbitMinSeverity: fs.String("coderabbit-min-severity", "", "minimum CodeRabbit PR thread severity to fix: all, minor, major, or critical (all or empty clears the floor)"),
		model:                 fs.String("model", "", "the agy model for it"),
		maxCheckFixes:         fs.Int("max-check-fixes", repoconfig.DefaultCheckFixes, fmt.Sprintf("consecutive check-repair turns before a CodeRabbit review (%d..%d; default %d)", repoconfig.MinCheckFixes, repoconfig.MaxCheckFixes, repoconfig.DefaultCheckFixes)),
		minorThreshold:        fs.Int("minor-threshold", repoconfig.DefaultMinorThreshold, fmt.Sprintf("minor findings that start a local fix round when no blocking finding remains (%d..%d, 0 disables; default %d)", repoconfig.MinMinorThreshold, repoconfig.MaxMinorThreshold, repoconfig.DefaultMinorThreshold)),
		maxTokens:             fs.Int64("max-tokens", repoconfig.DefaultMaxTokens, fmt.Sprintf("input + output token cap per run (%d..%d; default %d)", repoconfig.MinBudgetTokens, repoconfig.MaxBudgetTokens, repoconfig.DefaultMaxTokens)),
		maxDuration:           fs.Duration("max-duration", time.Duration(repoconfig.DefaultMaxDuration), "wall-clock cap per run, such as 3h (10m..12h; default 3h)"),
		spendTokens:           fs.Int64("spend-tokens", repoconfig.DefaultSpendTokens, fmt.Sprintf("ticket-wide token spend cap across runs (%d..%d; default %d)", repoconfig.MinSpendTokens, repoconfig.MaxSpendTokens, repoconfig.DefaultSpendTokens)),
		spendReviews:          fs.Int("spend-reviews", repoconfig.DefaultSpendReviews, fmt.Sprintf("ticket-wide CodeRabbit CLI review cap across runs (%d..%d; default %d)", repoconfig.MinSpendReviews, repoconfig.MaxSpendReviews, repoconfig.DefaultSpendReviews)),
	}
	fs.Var(&f.setupCommands, "setup", "a setup command, its words split at spaces, run before the agent; once per command, in place of those there")
	fs.Var(&f.checks, "check", "a check, as NAME=COMMAND with the command's words split at spaces; once per check, in place of those there")
	fs.Var(&f.reviewers, "reviewer", "a login, or org/team, asked to review its pull requests; once per reviewer, in place of those there")
	fs.Var(&f.ignore, "ignore-check", "a check of its pull requests, by name, that a draft doesn't wait for, such as a flaky one; once per check, in place of those there")
	return f
}

func (f *repoSetFlags) validate(fs *flag.FlagSet) (bool, error) {
	changed := 0
	deepSet := false
	providerSet := false
	crSet := false
	var flagErr error
	fs.Visit(func(fl *flag.Flag) {
		switch fl.Name {
		case "account", "base", "clone-url", "setup", "check", "reviewer", "ignore-check", "no-ignore-checks", "sandbox-checks", "review-provider", "coderabbit", "coderabbit-deep", "coderabbit-verify", "coderabbit-pr", "coderabbit-min-severity", "model":
			changed++
			switch fl.Name {
			case "coderabbit-deep":
				deepSet = true
			case "review-provider":
				providerSet = true
			case "coderabbit":
				crSet = true
			}
		case "max-check-fixes", "minor-threshold", "max-tokens", "max-duration", "spend-tokens", "spend-reviews":
			changed++
		}
		if flagErr != nil {
			return
		}
		flagErr = f.validateFlagBound(fl.Name)
	})
	if changed == 0 {
		return false, errors.New("give a setting to change; " + repoSetUsage)
	}
	if providerSet && crSet {
		return false, errors.New("--review-provider and --coderabbit together say two things; give one")
	}
	return deepSet, flagErr
}

func normalizeMinSeverity(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "all" {
		return ""
	}
	return s
}

func (f *repoSetFlags) validateFlagBound(name string) error {
	switch name {
	case "account":
		if !app.ValidAccountID(*f.account) {
			return fmt.Errorf("--account %q must match ^[a-z0-9][a-z0-9-]{0,31}$", *f.account)
		}
	case "review-provider":
		p := strings.ToLower(strings.TrimSpace(*f.reviewProvider))
		if p == "" || !repoconfig.ValidReviewProvider(p) {
			return fmt.Errorf("--review-provider %q must be coderabbit, agy, or off", *f.reviewProvider)
		}
	case "coderabbit-min-severity":
		norm := normalizeMinSeverity(*f.coderabbitMinSeverity)
		if !repoconfig.ValidMinSeverity(norm) {
			return fmt.Errorf("--coderabbit-min-severity %q must be all, minor, major, or critical", *f.coderabbitMinSeverity)
		}
	case "max-check-fixes":
		if *f.maxCheckFixes < repoconfig.MinCheckFixes || *f.maxCheckFixes > repoconfig.MaxCheckFixes {
			return fmt.Errorf("--max-check-fixes %d isn't between %d and %d", *f.maxCheckFixes, repoconfig.MinCheckFixes, repoconfig.MaxCheckFixes)
		}
	case "minor-threshold":
		if *f.minorThreshold < repoconfig.MinMinorThreshold || *f.minorThreshold > repoconfig.MaxMinorThreshold {
			return fmt.Errorf("--minor-threshold %d isn't between %d and %d", *f.minorThreshold, repoconfig.MinMinorThreshold, repoconfig.MaxMinorThreshold)
		}
	case "max-tokens":
		if *f.maxTokens < repoconfig.MinBudgetTokens || *f.maxTokens > repoconfig.MaxBudgetTokens {
			return fmt.Errorf("--max-tokens %d isn't between %d and %d", *f.maxTokens, repoconfig.MinBudgetTokens, repoconfig.MaxBudgetTokens)
		}
	case "max-duration":
		if *f.maxDuration < repoconfig.MinBudgetDuration || *f.maxDuration > repoconfig.MaxBudgetDuration {
			return fmt.Errorf("--max-duration %s isn't between 10m and 12h", *f.maxDuration)
		}
	case "spend-tokens":
		if *f.spendTokens < repoconfig.MinSpendTokens || *f.spendTokens > repoconfig.MaxSpendTokens {
			return fmt.Errorf("--spend-tokens %d isn't between %d and %d", *f.spendTokens, repoconfig.MinSpendTokens, repoconfig.MaxSpendTokens)
		}
	case "spend-reviews":
		if *f.spendReviews < repoconfig.MinSpendReviews || *f.spendReviews > repoconfig.MaxSpendReviews {
			return fmt.Errorf("--spend-reviews %d isn't between %d and %d", *f.spendReviews, repoconfig.MinSpendReviews, repoconfig.MaxSpendReviews)
		}
	}
	return nil
}

func applyReviewProviderOverride(g *githubRepo, provider string) {
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case repoconfig.ReviewProviderCodeRabbit:
		g.ReviewProvider = ""
		g.CodeRabbitOff = false
	case repoconfig.ReviewProviderAgy:
		g.ReviewProvider = repoconfig.ReviewProviderAgy
		g.CodeRabbitOff = false
	case repoconfig.ReviewProviderOff:
		g.ReviewProvider = repoconfig.ReviewProviderOff
		g.CodeRabbitOff = false
	}
}

func (f *repoSetFlags) apply(fs *flag.FlagSet, g *githubRepo, prevWeb, web string) {
	fs.Visit(func(fl *flag.Flag) {
		switch fl.Name {
		case "account":
			g.Account = *f.account
			g.Ambiguous = false
			if !flagSet(fs, "clone-url") && httpsOriginDiffers(g.CloneURL, web) {
				if g.FullName == "" {
					if o, r, err := app.GitHubRepoFor("", g.CloneURL, prevWeb); err == nil {
						g.FullName = o + "/" + r
					}
				}
				g.CloneURL = ""
				if !g.CustomBase && !flagSet(fs, "base") {
					g.BaseBranch = ""
				}
			}
		case "base":
			g.BaseBranch = *f.base
			g.CustomBase = true
		case "clone-url":
			sameURL := g.CloneURL != "" && g.CloneURL == *f.cloneURL
			if !g.CustomBase && !flagSet(fs, "base") && !sameCloneRepo(g.FullName, g.CloneURL, *f.cloneURL, web) {
				g.BaseBranch = ""
			}
			if !sameURL {
				g.FullName = ""
			}
			g.CloneURL = *f.cloneURL
		case "setup":
			g.Setup = f.setupCommands
		case "check":
			g.Checks = f.checks
		case "reviewer":
			g.Reviewers = f.reviewers
		case "ignore-check":
			g.IgnoreChecks = f.ignore
		case "no-ignore-checks":
			if *f.noIgnore {
				g.IgnoreChecks = nil
			}
		case "sandbox-checks":
			g.SandboxChecks = *f.sandbox
		case "review-provider":
			applyReviewProviderOverride(g, *f.reviewProvider)
		case "coderabbit":
			g.ReviewProvider = ""
			g.CodeRabbitOff = !*f.coderabbit
		case "coderabbit-deep":
			g.CodeRabbitDeepOff = !*f.coderabbitDeep
		case "coderabbit-verify":
			g.CodeRabbitVerify = *f.coderabbitVerify
		case "coderabbit-pr":
			g.CodeRabbitPROff = !*f.coderabbitPR
		case "coderabbit-min-severity":
			g.CodeRabbitMinSeverity = normalizeMinSeverity(*f.coderabbitMinSeverity)
		case "model":
			g.Model = *f.model
		case "max-check-fixes":
			v := *f.maxCheckFixes
			g.Budget.MaxCheckFixes = &v
		case "minor-threshold":
			v := *f.minorThreshold
			g.Budget.MinorThreshold = &v
		case "max-tokens":
			g.Budget.MaxTokens = *f.maxTokens
		case "max-duration":
			g.Budget.MaxDuration = repoconfig.Duration(*f.maxDuration)
		case "spend-tokens":
			g.Spend.MaxTokens = *f.spendTokens
		case "spend-reviews":
			g.Spend.MaxReviews = *f.spendReviews
		}
	})
}

func httpsOriginDiffers(cloneURL, web string) bool {
	cloneOrig, err1 := gitx.HTTPSOrigin(cloneURL)
	if err1 != nil {
		return false
	}
	webOrig, err2 := gitx.HTTPSOrigin(web)
	if err2 != nil {
		return false
	}
	return cloneOrig != webOrig
}

func cloneURLHostname(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "./") || strings.HasPrefix(raw, "../") {
		return "", false
	}
	if strings.Contains(raw, "://") {
		u, err := url.Parse(raw)
		if err != nil || u.Hostname() == "" {
			return "", false
		}
		switch strings.ToLower(u.Scheme) {
		case "https", "http", "ssh", "git+ssh", "ssh+git":
			return strings.ToLower(u.Hostname()), true
		default:
			return "", false
		}
	}
	// SCP-style SSH remote: [user@]host:path or [user@][ipv6]:path, with no
	// slash before the path-separating colon and not a remote helper (<name>::).
	rest := raw
	if at := strings.IndexByte(raw, '@'); at >= 0 {
		prefix := raw[:at]
		if !strings.ContainsAny(prefix, "/:") {
			if at == 0 {
				return "", false
			}
			rest = raw[at+1:]
		}
	}
	var host, path string
	if strings.HasPrefix(rest, "[") {
		closeIdx := strings.Index(rest, "]:")
		if closeIdx <= 1 {
			return "", false
		}
		host, path = rest[1:closeIdx], rest[closeIdx+2:]
	} else {
		colon := strings.IndexByte(rest, ':')
		if colon <= 0 || strings.Contains(rest[:colon], "/") || strings.HasPrefix(rest[colon:], "::") {
			return "", false
		}
		host, path = rest[:colon], rest[colon+1:]
	}
	if host == "" || path == "" || strings.ContainsAny(host, "/\\ \t\r\n") {
		return "", false
	}
	return strings.ToLower(host), true
}

func sameCloneRepo(oldFullName, oldURL, newURL, web string) bool {
	if oldURL != "" && oldURL == newURL {
		return true
	}
	if oldOrig, err1 := gitx.HTTPSOrigin(oldURL); err1 == nil {
		if newOrig, err2 := gitx.HTTPSOrigin(newURL); err2 == nil && oldOrig != newOrig {
			return false
		}
	}
	if oldHost, ok1 := cloneURLHostname(oldURL); ok1 {
		if newHost, ok2 := cloneURLHostname(newURL); ok2 && oldHost != newHost {
			return false
		}
	}
	oldO, oldR, err1 := app.GitHubRepoFor(oldFullName, oldURL, web)
	newO, newR, err2 := app.GitHubRepoFor("", newURL, web)
	if err1 != nil || err2 != nil {
		return false
	}
	return strings.EqualFold(oldO, newO) && strings.EqualFold(oldR, newR)
}

// repoSetCmd changes a repo's settings in the orchestrator config, keeping
// the rest. Each list given takes the place of the one there.
func repoSetCmd(args []string) (int, error) {
	pos, rest := leading(args)
	fs, e := newFlags("repo set")
	f := bindRepoSetFlags(fs)
	if err := fs.Parse(rest); err != nil {
		return 1, err
	}
	if pos = append(pos, fs.Args()...); len(pos) != 1 {
		return 1, errors.New(repoSetUsage)
	}
	if *f.noIgnore && len(f.ignore) > 0 {
		return 1, errors.New("--ignore-check and --no-ignore-checks together say two things; give one")
	}
	repo := pos[0]
	if !repoconfig.ValidName(repo) {
		return 1, fmt.Errorf("%q can't name a repo: give lower case letters, digits and dashes", repo)
	}
	deepSet, err := f.validate(fs)
	if err != nil {
		return 1, err
	}
	g, onDisk := e.findGitHubRepo(repo)
	account := g.Account
	if flagSet(fs, "account") {
		account = *f.account
		reg, rerr := e.registry()
		if rerr != nil {
			return 1, rerr
		}
		if _, rerr := reg.ResolveAccount(account); rerr != nil {
			return 1, rerr
		}
	} else if g.Ambiguous || (onDisk && g.Account == "") {
		return 1, fmt.Errorf("repo %s has no bound GitHub account; pass --account ID", repo)
	} else if !onDisk && g.Account == "" {
		reg, rerr := e.registry()
		if rerr != nil {
			return 1, rerr
		}
		id, derr := reg.DefaultAccountID()
		if derr != nil {
			return 1, fmt.Errorf("bind repo %s to a GitHub account with --account ID: %w", repo, derr)
		}
		g.Account = id
		account = id
	}
	prevWeb := ""
	if g.Account != "" {
		prevWeb, _ = e.accountWeb(g.Account)
	}
	web, _ := e.accountWeb(account)
	originChanged := flagSet(fs, "account") && !flagSet(fs, "clone-url") && httpsOriginDiffers(g.CloneURL, web)
	f.apply(fs, &g, prevWeb, web)
	if deepSet && g.EffectiveReviewProvider() != repoconfig.ReviewProviderCodeRabbit {
		return 1, fmt.Errorf("CodeRabbit review is not active for %s: select coderabbit review before changing --coderabbit-deep", repo)
	}
	if err := g.Validate(); err != nil {
		return 1, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), installedWait)
	defer cancel()
	cfg, err := e.loadRepoWith(ctx, repo, g, true)
	if err != nil {
		if originChanged {
			return 1, fmt.Errorf("cannot resolve clone URL for %s under account %s; pass --clone-url explicitly: %w", repo, account, err)
		}
		return 1, err
	}
	if originChanged && (cfg.CloneURL == "" || httpsOriginDiffers(cfg.CloneURL, web)) {
		return 1, fmt.Errorf("cannot establish a clone URL for %s matching account %s; pass --clone-url explicitly", repo, account)
	}
	if cfg.FullName == "" && cfg.CloneURL != "" {
		web := ""
		if ac, aerr := e.resolveAccountConfig(g.Account, cfg); aerr == nil {
			web = ac.Web
		}
		if o, r, gerr := app.GitHubRepoFor("", cfg.CloneURL, web); gerr == nil {
			cfg.FullName = o + "/" + r
		}
	}
	var saved githubRepo
	err = e.editGitHubRepos(func(list []githubRepo) ([]githubRepo, bool, error) {
		i := slices.IndexFunc(list, func(g githubRepo) bool { return g.Repo == repo })
		cur := githubRepo{Repo: repo, Off: true}
		if i >= 0 {
			cur = list[i]
		}
		curPrevWeb := ""
		if cur.Account != "" {
			curPrevWeb, _ = e.accountWeb(cur.Account)
		}
		f.apply(fs, &cur, curPrevWeb, web)
		if cur.Account == "" && g.Account != "" {
			cur.Account = g.Account
			cur.Ambiguous = false
		}
		if deepSet && cur.EffectiveReviewProvider() != repoconfig.ReviewProviderCodeRabbit {
			return nil, false, fmt.Errorf("CodeRabbit review is not active for %s: select coderabbit review before changing --coderabbit-deep", repo)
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
		return 1, err
	}
	if len(saved.Setup) == 0 && len(saved.Checks) == 0 && saved.Complete() {
		_, _ = e.inferChecks(ctx, saved.ApplyTo(repoconfig.Config{Name: repo}).WithDefaults(), saved, true)
	}
	fmt.Printf("Saved %s.\n", e.orchPath)
	return 0, nil
}

func repoInferCmd(args []string) (int, error) {
	pos, rest := leading(args)
	fs, e := newFlags("repo infer")
	if err := fs.Parse(rest); err != nil {
		return 1, err
	}
	if pos = append(pos, fs.Args()...); len(pos) != 1 {
		return 1, errors.New(repoInferUsage)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, installedWait)
	defer cancel()
	said, err := e.inferRepo(ctx, pos[0])
	if err != nil {
		return 1, err
	}
	fmt.Println(said)
	return 0, nil
}

func runRepoToggleCmd(name, usage string, args []string, toggle func(*env, string, bool) (string, error)) (int, error) {
	pos, rest := leading(args)
	fs, e := newFlags(name)
	if err := fs.Parse(rest); err != nil {
		return 1, err
	}
	if pos = append(pos, fs.Args()...); len(pos) != 2 || (pos[1] != "on" && pos[1] != "off") {
		return 1, errors.New(usage)
	}
	said, err := toggle(e, pos[0], pos[1] == "on")
	if err != nil {
		return 1, err
	}
	fmt.Println(said)
	return 0, nil
}

func repoIssuesCmd(args []string) (int, error) {
	return runRepoToggleCmd("repo issues", repoIssuesUsage, args, (*env).takeIssues)
}

func repoCodeRabbitCmd(args []string) (int, error) {
	return runRepoToggleCmd("repo coderabbit", repoCodeRabbitUsage, args, (*env).useCodeRabbit)
}

func repoCodeRabbitDeepCmd(args []string) (int, error) {
	return runRepoToggleCmd("repo coderabbit-deep", repoCodeRabbitDeepUsage, args, (*env).useCodeRabbitDeep)
}

func repoCodeRabbitVerifyCmd(args []string) (int, error) {
	return runRepoToggleCmd("repo coderabbit-verify", repoCodeRabbitVerifyUsage, args, (*env).useCodeRabbitVerify)
}

// starRepo stars or unstars a repo in the orchestrator config. Starring a
// synced shell that has neither setup nor checks infers and saves them when
// GitHub can be reached.
func (e *env) starRepo(repo string, on bool) (string, error) {
	if !repoconfig.ValidName(repo) {
		return "", fmt.Errorf("%q can't name a repo", repo)
	}
	var saved githubRepo
	err := e.editGitHubRepos(func(list []githubRepo) ([]githubRepo, bool, error) {
		i := slices.IndexFunc(list, func(g githubRepo) bool { return g.Repo == repo })
		if i < 0 {
			return nil, false, fmt.Errorf("%s isn't in the orchestrator config", repo)
		}
		list[i].Starred = on
		saved = list[i]
		return list, true, nil
	})
	if err != nil {
		return "", err
	}
	if on && len(saved.Setup) == 0 && len(saved.Checks) == 0 && saved.Complete() {
		ctx, cancel := context.WithTimeout(context.Background(), installedWait)
		defer cancel()
		_, _ = e.inferChecks(ctx, saved.ApplyTo(repoconfig.Config{Name: repo}).WithDefaults(), saved, true)
	}
	if on {
		return "Starred " + repo + ".", nil
	}
	return "Unstarred " + repo + ".", nil
}

// useCodeRabbit turns the CodeRabbit CLI review of a repo's changes on or
// off, as repo coderabbit and the page's switch do. Off, a change that
// passes its checks goes up unreviewed, as a draft for the owner; on, as it
// is unless turned off, a clean review readies it for review. Each run
// reads the config afresh, so it holds from the next one.
func (e *env) useCodeRabbit(repo string, on bool) (string, error) {
	if !repoconfig.ValidName(repo) {
		return "", fmt.Errorf("%q can't name a repo", repo)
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
		g.ReviewProvider = ""
		g.CodeRabbitOff = !on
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
		return repo + "'s changes get the CodeRabbit CLI review from the next run: a clean one readies them for review.", nil
	}
	return repo + "'s changes skip the CodeRabbit CLI review from the next run: those that pass their checks go up as drafts for you.", nil
}

// useCodeRabbitDeep turns CodeRabbit CLI --deep on or off for a repo's
// local CLI review, as repo coderabbit-deep and the page's switch do. It
// refuses changes while CodeRabbit review is not active for the repo.
func (e *env) useCodeRabbitDeep(repo string, on bool) (string, error) {
	if !repoconfig.ValidName(repo) {
		return "", fmt.Errorf("%q can't name a repo", repo)
	}
	cur, onDisk := e.findGitHubRepo(repo)
	if onDisk && cur.EffectiveReviewProvider() != repoconfig.ReviewProviderCodeRabbit {
		return "", fmt.Errorf("CodeRabbit review is off for %s: enable it before changing deep review", repo)
	}
	cfg, cfgErr := e.loadRepo(repo)
	if cfgErr != nil && !onDisk {
		return "", cfgErr
	}
	if cfgErr == nil && cfg.EffectiveReviewProvider() != repoconfig.ReviewProviderCodeRabbit {
		return "", fmt.Errorf("CodeRabbit review is off for %s: enable it before changing deep review", repo)
	}
	err := e.editGitHubRepos(func(list []githubRepo) ([]githubRepo, bool, error) {
		i := slices.IndexFunc(list, func(g githubRepo) bool { return g.Repo == repo })
		g := githubRepo{Repo: repo, Off: true}
		if i >= 0 {
			g = list[i]
		}
		if g.EffectiveReviewProvider() != repoconfig.ReviewProviderCodeRabbit {
			return nil, false, fmt.Errorf("CodeRabbit review is off for %s: enable it before changing deep review", repo)
		}
		g.CodeRabbitDeepOff = !on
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
		return repo + "'s local CLI review runs with --deep from the next run.", nil
	}
	return repo + "'s local CLI review runs standard diff-focused CLI review (--deep off) from the next run.", nil
}

// useCodeRabbitVerify turns PR-side CodeRabbit Verify on or off for a repo's
// ready pull requests on medium/high-risk tickets, as repo coderabbit-verify
// and the page's switch do.
func (e *env) useCodeRabbitVerify(repo string, on bool) (string, error) {
	if !repoconfig.ValidName(repo) {
		return "", fmt.Errorf("%q can't name a repo", repo)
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
		g.CodeRabbitVerify = on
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
		return repo + " posts @coderabbitai verify once per medium/high-risk ready pull request from the next run (CodeRabbit-side Verify setup is configured manually per project).", nil
	}
	return repo + " no longer posts @coderabbitai verify on pull requests from the next run.", nil
}

// takeIssues takes repo's GitHub issues as tickets, or stops. Taking them
// needs a repository on GitHub that the App reaches. Stopping keeps the
// repo, off, so the issues it took go on to the end; one that isn't
// reachable and holds no settings goes.
func (e *env) takeIssues(repo string, on bool) (string, error) {
	if !repoconfig.ValidName(repo) {
		return "", fmt.Errorf("%q can't name a repo", repo)
	}
	ov, onDisk := e.findGitHubRepo(repo)
	if on && onDisk {
		reg, err := e.registry()
		if err != nil {
			return "", fmt.Errorf("can't use %s: %w", repo, err)
		}
		if _, err := reg.ResolveForRepo(ov); err != nil {
			return "", fmt.Errorf("can't use %s: %w", repo, err)
		}
	}
	cfg, cfgErr := e.loadRepo(repo)
	if on {
		if cfgErr != nil {
			return "", fmt.Errorf("can't use %s: %w", repo, cfgErr)
		}
		if cfg.Account == "" {
			return "", fmt.Errorf("can't use %s: no GitHub account bound; run agy-orchestrator repo set %s --account ID", repo, repo)
		}
		web := ""
		if ac, aerr := e.resolveAccountConfig(cfg.Account, cfg); aerr == nil {
			web = ac.Web
		}
		if _, _, err := app.GitHubRepoFor(cfg.FullName, cfg.CloneURL, web); err != nil {
			return "", fmt.Errorf("%s's issues can't be tickets: %w", repo, err)
		}
	}
	err := e.editGitHubRepos(func(list []githubRepo) ([]githubRepo, bool, error) {
		i := slices.IndexFunc(list, func(g githubRepo) bool { return g.Repo == repo })
		switch {
		case on && i < 0:
			g := githubRepo{Repo: repo}
			g.FillShell(cfg)
			list = append(list, g)
		case on:
			list[i].Off = false
			if cfgErr == nil {
				list[i].FillShell(cfg)
			}
		case i >= 0 && cfgErr != nil && !list[i].HasSettings():
			list = slices.Delete(list, i, i+1)
		case i >= 0:
			list[i].Off = true
		}
		return list, true, nil
	})
	if err != nil {
		return "", err
	}
	if on {
		return repo + "'s GitHub issues are tickets from the next pass.", nil
	}
	return repo + "'s GitHub issues stop being tickets from the next pass; those already taken go on to the end.", nil
}

// jiraOn takes Jira's tickets, or stops. Stopping keeps every setting and
// the token, so taking them again needs nothing entered, and the tickets
// already taken go on to the end.
func (e *env) jiraOn(on bool) (string, error) {
	err := e.editConfig(func(m map[string]json.RawMessage) error {
		raw, ok := m["jira"]
		if !ok || string(raw) == "null" {
			return errors.New("Jira isn't set up: agy-orchestrator jira set, or the page's Jira form, sets it up")
		}
		o, err := parseObject(raw)
		if err != nil {
			return fmt.Errorf("jira: %w", err)
		}
		if on {
			o.Delete("off")
		} else if err := o.Set("off", true); err != nil {
			return err
		}
		b, err := o.indented()
		m["jira"] = b
		return err
	}, nil)
	if err != nil {
		return "", err
	}
	if on {
		return "Jira's tickets are taken from the next pass.", nil
	}
	return "Jira takes no new tickets from the next pass; those already taken go on to the end. Its settings and token are kept, for jira on.", nil
}
