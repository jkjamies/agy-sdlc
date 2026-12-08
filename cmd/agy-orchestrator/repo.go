package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/app"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
)

const (
	repoUsage                 = "usage: agy-orchestrator repo set NAME [flags] | repo infer NAME | repo issues NAME on|off | repo coderabbit NAME on|off | repo coderabbit-deep NAME on|off | repo coderabbit-verify NAME on|off | repo sync [--refresh]"
	repoSyncUsage             = "usage: agy-orchestrator repo sync [--refresh]"
	repoInferUsage            = "usage: agy-orchestrator repo infer NAME"
	repoSetUsage              = "usage: agy-orchestrator repo set NAME [--base BRANCH] [--clone-url URL] [--setup COMMAND]... [--check NAME=COMMAND]... [--reviewer LOGIN]... [--ignore-check NAME]... [--no-ignore-checks] [--sandbox-checks=true|false] [--coderabbit=true|false] [--coderabbit-deep=true|false] [--coderabbit-verify=true|false] [--model MODEL] [--max-check-fixes N] [--max-reviews N] [--max-verifies N] [--minor-threshold N] [--max-tokens N] [--max-duration DURATION] [--spend-tokens N] [--spend-reviews N]"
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
// With --refresh, a token's cached listing is dropped first, to pick up
// repositories made or granted since.
func repoSyncCmd(args []string) (int, error) {
	fs, e := newFlags("repo sync")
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
	ac, err := e.appConfig()
	if err != nil {
		return 1, err
	}
	if *refresh {
		if err := app.NewSession(ac).RefreshRepos(); err != nil {
			return 1, err
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, syncWait)
	defer cancel()
	if err := e.syncRepos(ctx); err != nil {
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

// repoSetCmd changes a repo's settings in the orchestrator config, keeping
// the rest. Each list given takes the place of the one there.
func repoSetCmd(args []string) (int, error) {
	pos, rest := leading(args)
	fs, e := newFlags("repo set")
	base := fs.String("base", "", "the branch its pull requests go to")
	cloneURL := fs.String("clone-url", "", "where to clone it from, over SSH")
	var setupCommands commandList
	fs.Var(&setupCommands, "setup", "a setup command, its words split at spaces, run before the agent; once per command, in place of those there")
	var checks checkList
	fs.Var(&checks, "check", "a check, as NAME=COMMAND with the command's words split at spaces; once per check, in place of those there")
	var reviewers wordList
	fs.Var(&reviewers, "reviewer", "a login, or org/team, asked to review its pull requests; once per reviewer, in place of those there")
	var ignore wordList
	fs.Var(&ignore, "ignore-check", "a check of its pull requests, by name, that a draft doesn't wait for, such as a flaky one; once per check, in place of those there")
	noIgnore := fs.Bool("no-ignore-checks", false, "ignore none of its pull requests' checks")
	sandbox := fs.Bool("sandbox-checks", false, "run its setup and checks under Seatbelt, denied your secrets")
	coderabbit := fs.Bool("coderabbit", true, "review its changes with the CodeRabbit CLI; false sends those that pass their checks up as drafts for you")
	coderabbitDeep := fs.Bool("coderabbit-deep", true, "run Checkout Review #1 with --deep (full PR review policy); false runs a standard diff-focused CLI review")
	coderabbitVerify := fs.Bool("coderabbit-verify", false, "run local CodeRabbit CLI Verify on new tasks (up to max_verifies runs) and post @coderabbitai verify once per PR")
	model := fs.String("model", "", "the agy model for it")
	maxCheckFixes := fs.Int("max-check-fixes", repoconfig.DefaultCheckFixes, fmt.Sprintf("consecutive check-repair turns before a CodeRabbit review (%d..%d; default %d)", repoconfig.MinCheckFixes, repoconfig.MaxCheckFixes, repoconfig.DefaultCheckFixes))
	maxReviews := fs.Int("max-reviews", repoconfig.DefaultMaxReviews, fmt.Sprintf("CodeRabbit CLI review cycles per run (%d..%d; default %d)", repoconfig.MinBudgetReviews, repoconfig.MaxBudgetReviews, repoconfig.DefaultMaxReviews))
	maxVerifies := fs.Int("max-verifies", repoconfig.DefaultMaxVerifies, fmt.Sprintf("local CodeRabbit CLI Verify runs per new task (%d..%d, 0 disables local CLI Verify; default %d)", repoconfig.MinBudgetVerifies, repoconfig.MaxBudgetVerifies, repoconfig.DefaultMaxVerifies))
	minorThreshold := fs.Int("minor-threshold", repoconfig.DefaultMinorThreshold, fmt.Sprintf("minor findings that start a local fix round when no blocking finding remains (%d..%d, 0 disables; default %d)", repoconfig.MinMinorThreshold, repoconfig.MaxMinorThreshold, repoconfig.DefaultMinorThreshold))
	maxTokens := fs.Int64("max-tokens", repoconfig.DefaultMaxTokens, fmt.Sprintf("input + output token cap per run (%d..%d; default %d)", repoconfig.MinBudgetTokens, repoconfig.MaxBudgetTokens, repoconfig.DefaultMaxTokens))
	maxDuration := fs.Duration("max-duration", time.Duration(repoconfig.DefaultMaxDuration), "wall-clock cap per run, such as 3h (10m..12h; default 3h)")
	spendTokens := fs.Int64("spend-tokens", repoconfig.DefaultSpendTokens, fmt.Sprintf("ticket-wide token spend cap across runs (%d..%d; default %d)", repoconfig.MinSpendTokens, repoconfig.MaxSpendTokens, repoconfig.DefaultSpendTokens))
	spendReviews := fs.Int("spend-reviews", repoconfig.DefaultSpendReviews, fmt.Sprintf("ticket-wide CodeRabbit CLI review cap across runs (%d..%d; default %d)", repoconfig.MinSpendReviews, repoconfig.MaxSpendReviews, repoconfig.DefaultSpendReviews))
	if err := fs.Parse(rest); err != nil {
		return 1, err
	}
	if pos = append(pos, fs.Args()...); len(pos) != 1 {
		return 1, errors.New(repoSetUsage)
	}
	if *noIgnore && len(ignore) > 0 {
		return 1, errors.New("--ignore-check and --no-ignore-checks together say two things; give one")
	}
	repo := pos[0]
	if !repoconfig.ValidName(repo) {
		return 1, fmt.Errorf("%q can't name a repo: give lower case letters, digits and dashes", repo)
	}
	changed := 0
	deepSet := false
	var flagErr error
	fs.Visit(func(fl *flag.Flag) {
		switch fl.Name {
		case "base", "clone-url", "setup", "check", "reviewer", "ignore-check", "no-ignore-checks", "sandbox-checks", "coderabbit", "coderabbit-deep", "coderabbit-verify", "model":
			changed++
			if fl.Name == "coderabbit-deep" {
				deepSet = true
			}
		case "max-check-fixes", "max-reviews", "max-verifies", "minor-threshold", "max-tokens", "max-duration", "spend-tokens", "spend-reviews":
			changed++
		}
		if flagErr != nil {
			return
		}
		switch fl.Name {
		case "max-check-fixes":
			if *maxCheckFixes < repoconfig.MinCheckFixes || *maxCheckFixes > repoconfig.MaxCheckFixes {
				flagErr = fmt.Errorf("--max-check-fixes %d isn't between %d and %d", *maxCheckFixes, repoconfig.MinCheckFixes, repoconfig.MaxCheckFixes)
			}
		case "max-reviews":
			if *maxReviews < repoconfig.MinBudgetReviews || *maxReviews > repoconfig.MaxBudgetReviews {
				flagErr = fmt.Errorf("--max-reviews %d isn't between %d and %d", *maxReviews, repoconfig.MinBudgetReviews, repoconfig.MaxBudgetReviews)
			}
		case "max-verifies":
			if *maxVerifies < repoconfig.MinBudgetVerifies || *maxVerifies > repoconfig.MaxBudgetVerifies {
				flagErr = fmt.Errorf("--max-verifies %d isn't between %d and %d", *maxVerifies, repoconfig.MinBudgetVerifies, repoconfig.MaxBudgetVerifies)
			}
		case "minor-threshold":
			if *minorThreshold < repoconfig.MinMinorThreshold || *minorThreshold > repoconfig.MaxMinorThreshold {
				flagErr = fmt.Errorf("--minor-threshold %d isn't between %d and %d", *minorThreshold, repoconfig.MinMinorThreshold, repoconfig.MaxMinorThreshold)
			}
		case "max-tokens":
			if *maxTokens < repoconfig.MinBudgetTokens || *maxTokens > repoconfig.MaxBudgetTokens {
				flagErr = fmt.Errorf("--max-tokens %d isn't between %d and %d", *maxTokens, repoconfig.MinBudgetTokens, repoconfig.MaxBudgetTokens)
			}
		case "max-duration":
			if *maxDuration < repoconfig.MinBudgetDuration || *maxDuration > repoconfig.MaxBudgetDuration {
				flagErr = fmt.Errorf("--max-duration %s isn't between 10m and 12h", *maxDuration)
			}
		case "spend-tokens":
			if *spendTokens < repoconfig.MinSpendTokens || *spendTokens > repoconfig.MaxSpendTokens {
				flagErr = fmt.Errorf("--spend-tokens %d isn't between %d and %d", *spendTokens, repoconfig.MinSpendTokens, repoconfig.MaxSpendTokens)
			}
		case "spend-reviews":
			if *spendReviews < repoconfig.MinSpendReviews || *spendReviews > repoconfig.MaxSpendReviews {
				flagErr = fmt.Errorf("--spend-reviews %d isn't between %d and %d", *spendReviews, repoconfig.MinSpendReviews, repoconfig.MaxSpendReviews)
			}
		}
	})
	if changed == 0 {
		return 1, errors.New("give a setting to change; " + repoSetUsage)
	}
	if flagErr != nil {
		return 1, flagErr
	}
	apply := func(g *githubRepo) {
		fs.Visit(func(fl *flag.Flag) {
			switch fl.Name {
			case "base":
				g.BaseBranch = *base
				g.CustomBase = true
			case "clone-url":
				g.CloneURL = *cloneURL
			case "setup":
				g.Setup = setupCommands
			case "check":
				g.Checks = checks
			case "reviewer":
				g.Reviewers = reviewers
			case "ignore-check":
				g.IgnoreChecks = ignore
			case "no-ignore-checks":
				if *noIgnore {
					g.IgnoreChecks = nil
				}
			case "sandbox-checks":
				g.SandboxChecks = *sandbox
			case "coderabbit":
				g.CodeRabbitOff = !*coderabbit
			case "coderabbit-deep":
				g.CodeRabbitDeepOff = !*coderabbitDeep
			case "coderabbit-verify":
				g.CodeRabbitVerify = *coderabbitVerify
			case "model":
				g.Model = *model
			case "max-check-fixes":
				v := *maxCheckFixes
				g.Budget.MaxCheckFixes = &v
			case "max-reviews":
				g.Budget.MaxReviews = *maxReviews
			case "max-verifies":
				v := *maxVerifies
				g.Budget.MaxVerifies = &v
			case "minor-threshold":
				v := *minorThreshold
				g.Budget.MinorThreshold = &v
			case "max-tokens":
				g.Budget.MaxTokens = *maxTokens
			case "max-duration":
				g.Budget.MaxDuration = repoconfig.Duration(*maxDuration)
			case "spend-tokens":
				g.Spend.MaxTokens = *spendTokens
			case "spend-reviews":
				g.Spend.MaxReviews = *spendReviews
			}
		})
	}
	g, _ := e.findGitHubRepo(repo)
	apply(&g)
	if deepSet && g.CodeRabbitOff {
		return 1, fmt.Errorf("CodeRabbit review is off for %s: enable it before changing --coderabbit-deep", repo)
	}
	if err := g.Validate(); err != nil {
		return 1, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), installedWait)
	defer cancel()
	cfg, err := e.loadRepoWith(ctx, repo, g, true)
	if err != nil {
		return 1, err
	}
	var saved githubRepo
	err = e.editConfig(func(m map[string]json.RawMessage) error {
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
		apply(&cur)
		if deepSet && cur.CodeRabbitOff {
			return fmt.Errorf("CodeRabbit review is off for %s: enable it before changing --coderabbit-deep", repo)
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

func repoIssuesCmd(args []string) (int, error) {
	pos, rest := leading(args)
	fs, e := newFlags("repo issues")
	if err := fs.Parse(rest); err != nil {
		return 1, err
	}
	if pos = append(pos, fs.Args()...); len(pos) != 2 || (pos[1] != "on" && pos[1] != "off") {
		return 1, errors.New(repoIssuesUsage)
	}
	said, err := e.takeIssues(pos[0], pos[1] == "on")
	if err != nil {
		return 1, err
	}
	fmt.Println(said)
	return 0, nil
}

func repoCodeRabbitCmd(args []string) (int, error) {
	pos, rest := leading(args)
	fs, e := newFlags("repo coderabbit")
	if err := fs.Parse(rest); err != nil {
		return 1, err
	}
	if pos = append(pos, fs.Args()...); len(pos) != 2 || (pos[1] != "on" && pos[1] != "off") {
		return 1, errors.New(repoCodeRabbitUsage)
	}
	said, err := e.useCodeRabbit(pos[0], pos[1] == "on")
	if err != nil {
		return 1, err
	}
	fmt.Println(said)
	return 0, nil
}

func repoCodeRabbitDeepCmd(args []string) (int, error) {
	pos, rest := leading(args)
	fs, e := newFlags("repo coderabbit-deep")
	if err := fs.Parse(rest); err != nil {
		return 1, err
	}
	if pos = append(pos, fs.Args()...); len(pos) != 2 || (pos[1] != "on" && pos[1] != "off") {
		return 1, errors.New(repoCodeRabbitDeepUsage)
	}
	said, err := e.useCodeRabbitDeep(pos[0], pos[1] == "on")
	if err != nil {
		return 1, err
	}
	fmt.Println(said)
	return 0, nil
}

func repoCodeRabbitVerifyCmd(args []string) (int, error) {
	pos, rest := leading(args)
	fs, e := newFlags("repo coderabbit-verify")
	if err := fs.Parse(rest); err != nil {
		return 1, err
	}
	if pos = append(pos, fs.Args()...); len(pos) != 2 || (pos[1] != "on" && pos[1] != "off") {
		return 1, errors.New(repoCodeRabbitVerifyUsage)
	}
	said, err := e.useCodeRabbitVerify(pos[0], pos[1] == "on")
	if err != nil {
		return 1, err
	}
	fmt.Println(said)
	return 0, nil
}

// useCodeRabbit turns the CodeRabbit CLI review of a repo's changes on or
// off, as repo coderabbit and the page's switch do. Off, a change that
// passes its checks goes up unreviewed, as a draft for the owner; on, as it
// is unless turned off, a clean review readies it for review. Each run
// reads the config afresh, so it holds from the next one.
// starRepo stars or unstars a repo in the orchestrator config. Starring a
// synced shell that has neither setup nor checks infers and saves them when
// GitHub can be reached.
func (e *env) starRepo(repo string, on bool) (string, error) {
	if !repoconfig.ValidName(repo) {
		return "", fmt.Errorf("%q can't name a repo", repo)
	}
	var saved githubRepo
	err := e.editConfig(func(m map[string]json.RawMessage) error {
		var list []githubRepo
		if raw, ok := m["github"]; ok && string(raw) != "null" {
			if err := json.Unmarshal(raw, &list); err != nil {
				return fmt.Errorf("github: %w", err)
			}
		}
		i := slices.IndexFunc(list, func(g githubRepo) bool { return g.Repo == repo })
		if i < 0 {
			return fmt.Errorf("%s isn't in the orchestrator config", repo)
		}
		list[i].Starred = on
		saved = list[i]
		b, err := json.Marshal(list)
		m["github"] = b
		return err
	}, nil)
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

func (e *env) useCodeRabbit(repo string, on bool) (string, error) {
	if !repoconfig.ValidName(repo) {
		return "", fmt.Errorf("%q can't name a repo", repo)
	}
	_, onDisk := e.findGitHubRepo(repo)
	cfg, cfgErr := e.loadRepo(repo)
	if cfgErr != nil && !onDisk {
		return "", cfgErr
	}
	err := e.editConfig(func(m map[string]json.RawMessage) error {
		var list []githubRepo
		if raw, ok := m["github"]; ok && string(raw) != "null" {
			if err := json.Unmarshal(raw, &list); err != nil {
				return fmt.Errorf("github: %w", err)
			}
		}
		i := slices.IndexFunc(list, func(g githubRepo) bool { return g.Repo == repo })
		g := githubRepo{Repo: repo, Off: true}
		if i >= 0 {
			g = list[i]
		}
		g.CodeRabbitOff = !on
		if cfgErr == nil {
			g.FillShell(cfg)
		}
		if i >= 0 {
			list[i] = g
		} else {
			list = append(list, g)
		}
		b, err := json.Marshal(list)
		m["github"] = b
		return err
	}, nil)
	if err != nil {
		return "", err
	}
	if on {
		return repo + "'s changes get the CodeRabbit CLI review from the next run: a clean one readies them for review.", nil
	}
	return repo + "'s changes skip the CodeRabbit CLI review from the next run: those that pass their checks go up as drafts for you.", nil
}

// useCodeRabbitDeep turns CodeRabbit CLI --deep on or off for a repo's
// Checkout Review #1, as repo coderabbit-deep and the page's switch do. It
// refuses changes while CodeRabbit CLI review is off for the repo.
func (e *env) useCodeRabbitDeep(repo string, on bool) (string, error) {
	if !repoconfig.ValidName(repo) {
		return "", fmt.Errorf("%q can't name a repo", repo)
	}
	cur, onDisk := e.findGitHubRepo(repo)
	if onDisk && cur.CodeRabbitOff {
		return "", fmt.Errorf("CodeRabbit review is off for %s: enable it before changing deep review", repo)
	}
	cfg, cfgErr := e.loadRepo(repo)
	if cfgErr != nil && !onDisk {
		return "", cfgErr
	}
	if cfgErr == nil && cfg.CodeRabbitOff {
		return "", fmt.Errorf("CodeRabbit review is off for %s: enable it before changing deep review", repo)
	}
	err := e.editConfig(func(m map[string]json.RawMessage) error {
		var list []githubRepo
		if raw, ok := m["github"]; ok && string(raw) != "null" {
			if err := json.Unmarshal(raw, &list); err != nil {
				return fmt.Errorf("github: %w", err)
			}
		}
		i := slices.IndexFunc(list, func(g githubRepo) bool { return g.Repo == repo })
		g := githubRepo{Repo: repo, Off: true}
		if i >= 0 {
			g = list[i]
		}
		if g.CodeRabbitOff {
			return fmt.Errorf("CodeRabbit review is off for %s: enable it before changing deep review", repo)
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
		b, err := json.Marshal(list)
		m["github"] = b
		return err
	}, nil)
	if err != nil {
		return "", err
	}
	if on {
		return repo + "'s Checkout Review #1 runs with --deep from the next run.", nil
	}
	return repo + "'s Checkout Review #1 runs standard diff-focused CLI review (--deep off) from the next run.", nil
}

// useCodeRabbitVerify turns PR-side CodeRabbit Verify on or off for a repo's
// draft pull requests, as repo coderabbit-verify and the page's switch do.
func (e *env) useCodeRabbitVerify(repo string, on bool) (string, error) {
	if !repoconfig.ValidName(repo) {
		return "", fmt.Errorf("%q can't name a repo", repo)
	}
	_, onDisk := e.findGitHubRepo(repo)
	cfg, cfgErr := e.loadRepo(repo)
	if cfgErr != nil && !onDisk {
		return "", cfgErr
	}
	err := e.editConfig(func(m map[string]json.RawMessage) error {
		var list []githubRepo
		if raw, ok := m["github"]; ok && string(raw) != "null" {
			if err := json.Unmarshal(raw, &list); err != nil {
				return fmt.Errorf("github: %w", err)
			}
		}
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
		b, err := json.Marshal(list)
		m["github"] = b
		return err
	}, nil)
	if err != nil {
		return "", err
	}
	if on {
		return repo + " runs local CodeRabbit CLI Verify on new tasks (up to 2 runs) and posts @coderabbitai verify once per pull request from the next run.", nil
	}
	return repo + " skips CodeRabbit Verify from the next run.", nil
}

// repoEntry is a repository in the orchestrator config, with its resolved
// configuration or error.
type repoEntry struct {
	Name string
	Cfg  repoconfig.Config
	Err  error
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
	slices.SortFunc(installed, func(a, b app.InstalledRepo) int {
		return strings.Compare(strings.ToLower(a.FullName), strings.ToLower(b.FullName))
	})
	c, err := loadConfig(e.orchPath)
	if err != nil {
		return err
	}
	byName := map[string]githubRepo{}
	byFull := map[string]string{}
	taken := map[string]bool{}
	for _, g := range c.GitHub {
		byName[g.Repo] = g
		if o, r, err := app.GitHubRepo(g.CloneURL); err == nil {
			byFull[strings.ToLower(o+"/"+r)] = g.Repo
			taken[g.Repo] = true
		}
	}
	shortCount := map[string]int{}
	for _, inst := range installed {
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
	type pending struct {
		name string
		inst app.InstalledRepo
		ov   githubRepo
		has  bool
	}
	seen := map[string]bool{}
	var items []pending
	for _, inst := range installed {
		if inst.Archived || inst.CloneURL == "" || (ac.IsTokenAuth() && inst.DefaultBranch == "") {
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
		if ac.IsTokenAuth() && (repoconfig.Config{Name: name, CloneURL: inst.CloneURL, BaseBranch: inst.DefaultBranch}).WithDefaults().Validate() != nil {
			continue
		}
		items = append(items, pending{name: name, inst: inst, ov: ov, has: hasOv})
	}
	if len(items) == 0 {
		return nil
	}
	if ac.IsTokenAuth() {
		return e.editConfig(func(m map[string]json.RawMessage) error {
			var list []githubRepo
			if raw, ok := m["github"]; ok && string(raw) != "null" {
				if err := json.Unmarshal(raw, &list); err != nil {
					return fmt.Errorf("github: %w", err)
				}
			}
			changed := false
			for _, it := range items {
				cfg := repoconfig.Config{CloneURL: it.inst.CloneURL, BaseBranch: it.inst.DefaultBranch}
				idx := slices.IndexFunc(list, func(g githubRepo) bool { return g.Repo == it.name })
				if idx >= 0 {
					if !list[idx].Complete() {
						list[idx].FillShell(cfg)
						changed = true
					}
					continue
				}
				g := githubRepo{Repo: it.name, Off: true}
				g.FillShell(cfg)
				list = append(list, g)
				changed = true
			}
			if !changed {
				return nil
			}
			b, err := json.Marshal(list)
			m["github"] = b
			return err
		}, nil)
	}
	resolved := make([]repoconfig.Config, len(items))
	errs := make([]error, len(items))
	sem := make(chan struct{}, 8)
	var wg sync.WaitGroup
	for i, it := range items {
		wg.Add(1)
		go func(i int, it pending) {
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
	err = e.editConfig(func(m map[string]json.RawMessage) error {
		var list []githubRepo
		if raw, ok := m["github"]; ok && string(raw) != "null" {
			if err := json.Unmarshal(raw, &list); err != nil {
				return fmt.Errorf("github: %w", err)
			}
		}
		changed := false
		for i, it := range items {
			if errs[i] != nil {
				continue
			}
			cfg := resolved[i]
			if len(secretscan.Found(cfg.CloneURL)) > 0 || len(secretscan.Found(cfg.BaseBranch)) > 0 || cfg.WithDefaults().Validate() != nil {
				continue
			}
			idx := slices.IndexFunc(list, func(g githubRepo) bool { return g.Repo == it.name })
			if idx >= 0 {
				if !list[idx].Complete() {
					list[idx].FillShell(cfg)
					changed = true
				}
				continue
			}
			g := githubRepo{Repo: it.name, Off: true}
			g.FillShell(cfg)
			list = append(list, g)
			changed = true
		}
		if !changed {
			return nil
		}
		b, err := json.Marshal(list)
		m["github"] = b
		return err
	}, nil)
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

// inferChecks infers setup and checks for a synced repository that has none,
// from its root files on GitHub, and saves them in its entry, so the next
// load asks GitHub nothing. An empty repository keeps what it has.
func (e *env) inferChecks(ctx context.Context, cfg repoconfig.Config, ov githubRepo, hasOverride bool) (repoconfig.Config, error) {
	owner, repo, err := app.GitHubRepo(cfg.CloneURL)
	if err != nil {
		return cfg, nil
	}
	ac, err := e.appConfig()
	if err != nil {
		return repoconfig.Config{}, err
	}
	if !hasOverride {
		ov, hasOverride = e.findGitHubRepo(cfg.Name)
	}
	inst := app.InstalledRepo{FullName: owner + "/" + repo, CloneURL: cfg.CloneURL, DefaultBranch: cfg.BaseBranch}
	inferred, err := app.NewSession(ac).ResolveInstalled(ctx, cfg.Name, inst, ov, hasOverride)
	if errors.Is(err, app.ErrEmptyRepo) {
		return cfg, nil
	} else if err != nil {
		return repoconfig.Config{}, fmt.Errorf("inferring %s's checks: %w", cfg.Name, err)
	}
	saved := false
	shellChanged := false
	err = e.editConfig(func(m map[string]json.RawMessage) error {
		var list []githubRepo
		if raw, ok := m["github"]; ok && string(raw) != "null" {
			if err := json.Unmarshal(raw, &list); err != nil {
				return fmt.Errorf("github: %w", err)
			}
		}
		idx := slices.IndexFunc(list, func(g githubRepo) bool { return g.Repo == cfg.Name })
		if idx < 0 || len(list[idx].Setup) > 0 || len(list[idx].Checks) > 0 {
			return nil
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
			return nil
		}
		list[idx].FillShell(inferred)
		b, err := json.Marshal(list)
		m["github"] = b
		saved = err == nil
		return err
	}, nil)
	if err != nil {
		return repoconfig.Config{}, err
	}
	if !saved {
		latest, hasLatest := e.findGitHubRepo(cfg.Name)
		if hasLatest && (len(latest.Setup) > 0 || len(latest.Checks) > 0) {
			return e.loadRepoWith(ctx, cfg.Name, latest, true)
		}
		if shellChanged && hasLatest && latest.Complete() {
			if nextOwner, nextRepo, rerr := app.GitHubRepo(latest.CloneURL); rerr == nil {
				nextInst := app.InstalledRepo{FullName: nextOwner + "/" + nextRepo, CloneURL: latest.CloneURL, DefaultBranch: latest.BaseBranch}
				fresh, ierr := app.NewSession(ac).ResolveInstalled(ctx, cfg.Name, nextInst, latest, true)
				if errors.Is(ierr, app.ErrEmptyRepo) {
					return latest.ApplyTo(repoconfig.Config{Name: cfg.Name, CloneURL: latest.CloneURL, BaseBranch: latest.BaseBranch}).WithDefaults(), nil
				}
				return fresh, ierr
			}
		}
	} else if latest, hasLatest := e.findGitHubRepo(cfg.Name); hasLatest {
		base := repoconfig.Config{
			Name:       cfg.Name,
			CloneURL:   inferred.CloneURL,
			BaseBranch: inferred.BaseBranch,
			Setup:      inferred.Setup,
			Checks:     inferred.Checks,
		}
		merged := latest.ApplyTo(base).WithDefaults()
		return merged, merged.Validate()
	}
	return inferred, nil
}

// inferRepo inspects name's root files on GitHub at its base branch and
// replaces its setup and checks in the orchestrator config, keeping every
// other repository setting.
func (e *env) inferRepo(ctx context.Context, name string) (string, error) {
	if !repoconfig.ValidName(name) {
		return "", fmt.Errorf("%q can't name a repo: give lower case letters, digits and dashes", name)
	}
	ac, err := e.appConfig()
	if err != nil {
		return "", err
	}
	sess := app.NewSession(ac)
	origOv, hadOrig := e.findGitHubRepo(name)
	var inferred repoconfig.Config
	for attempt := range 2 {
		ov, hasOv := e.findGitHubRepo(name)
		clean := ov
		clean.Setup, clean.Checks = nil, nil
		if hasOv && ov.Complete() {
			owner, ghRepo, rerr := app.GitHubRepo(ov.CloneURL)
			if rerr != nil {
				return "", fmt.Errorf("can't infer %s's toolchain: %w", name, rerr)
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
			return "", fmt.Errorf("inferring %s's toolchain: %w", name, err)
		}
		stale := false
		err = e.editConfig(func(m map[string]json.RawMessage) error {
			var list []githubRepo
			if raw, ok := m["github"]; ok && string(raw) != "null" {
				if err := json.Unmarshal(raw, &list); err != nil {
					return fmt.Errorf("github: %w", err)
				}
			}
			i := slices.IndexFunc(list, func(g githubRepo) bool { return g.Repo == name })
			cur := githubRepo{Repo: name, Off: true}
			if i >= 0 {
				cur = list[i]
			}
			if !sameCommands(cur.Setup, origOv.Setup) || !sameChecks(cur.Checks, origOv.Checks) || (!hadOrig && (len(cur.Setup) > 0 || len(cur.Checks) > 0)) {
				return fmt.Errorf("%s's setup or checks changed while inferring its toolchain; run agy-orchestrator repo infer %s again to replace them", name, name)
			}
			if (cur.CloneURL != "" && cur.CloneURL != inferred.CloneURL) || (cur.BaseBranch != "" && cur.BaseBranch != inferred.BaseBranch) {
				stale = true
				return nil
			}
			cur.Setup = inferred.Setup
			cur.Checks = inferred.Checks
			cur.FillShell(inferred)
			if err := cur.Validate(); err != nil {
				return err
			}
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
		if !stale {
			break
		}
		if attempt == 1 {
			return "", fmt.Errorf("%s's base branch or clone URL changed while inferring its toolchain; try again", name)
		}
	}
	if len(inferred.Checks) > 0 {
		names := make([]string, 0, len(inferred.Checks))
		for _, ch := range inferred.Checks {
			names = append(names, ch.Name)
		}
		return fmt.Sprintf("Inferred %s's toolchain (%s).", name, strings.Join(names, ", ")), nil
	}
	if len(inferred.Setup) > 0 {
		return fmt.Sprintf("Inferred %s's setup; no checks found at its root.", name), nil
	}
	return fmt.Sprintf("Inferred %s's toolchain: no checks found at its root.", name), nil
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

// takeIssues takes repo's GitHub issues as tickets, or stops. Taking them
// needs a repository on GitHub that the App reaches. Stopping keeps the
// repo, off, so the issues it took go on to the end; one that isn't
// reachable and holds no settings goes.
func (e *env) takeIssues(repo string, on bool) (string, error) {
	if !repoconfig.ValidName(repo) {
		return "", fmt.Errorf("%q can't name a repo", repo)
	}
	cfg, cfgErr := e.loadRepo(repo)
	if on {
		if cfgErr != nil {
			return "", fmt.Errorf("can't use %s: %w", repo, cfgErr)
		}
		if _, _, err := app.GitHubRepo(cfg.CloneURL); err != nil {
			return "", fmt.Errorf("%s's issues can't be tickets: %w", repo, err)
		}
	}
	err := e.editConfig(func(m map[string]json.RawMessage) error {
		var list []githubRepo
		if raw, ok := m["github"]; ok {
			if err := json.Unmarshal(raw, &list); err != nil {
				return fmt.Errorf("github: %w", err)
			}
		}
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
		if len(list) == 0 {
			delete(m, "github")
			return nil
		}
		b, err := json.Marshal(list)
		m["github"] = b
		return err
	}, nil)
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
