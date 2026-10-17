// Package repoconfig holds what the framework knows about each target repo.
// Target repos stay unchanged: everything the worker needs to know about a
// repo lives here, in the framework.
package repoconfig

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jkjamies/agy-sdlc/internal/ghname"
	"github.com/jkjamies/agy-sdlc/internal/task"
)

// Config describes one target repo.
type Config struct {
	Name       string `json:"name"`
	CloneURL   string `json:"clone_url"`
	BaseBranch string `json:"base_branch"`

	// Env is added to the environment of setup commands, checks and the agent.
	Env map[string]string `json:"env,omitempty"`

	// Setup runs once after checkout, before the agent starts.
	Setup []Command `json:"setup"`

	// Checks run in order after every agent round; the first failure stops
	// the rest. AgentMayRun marks the fast checks the agent is allowed to run
	// itself; those must also be in the agent's permission allowlist.
	Checks []Check `json:"checks"`

	// InstructionFiles are the repo's own agent instructions, pointed at in
	// the brief when they exist. Antigravity does not read CLAUDE.md by itself.
	InstructionFiles []string `json:"instruction_files"`

	// ProtectedPaths are paths the agent must never change. "dir/" matches
	// everything under dir, "**/name" matches name in any directory, and any
	// other entry matches that exact path. Matching ignores case.
	ProtectedPaths []string `json:"protected_paths"`

	// BlockingSeverities are the CodeRabbit severities that fail a review.
	BlockingSeverities []string `json:"blocking_severities"`

	// CodeRabbitOff turns the CodeRabbit CLI review off. Then a change that
	// passes its checks goes up unreviewed, as a draft for the owner, and
	// the agent never asks CodeRabbit for a review. With the review on, as
	// it is unless set, a clean review is what readies a change for review:
	// a review that fails to run or to finish leaves a draft for the owner.
	CodeRabbitOff bool `json:"coderabbit_off,omitempty"`

	// Model is the repo's own agent model, which its tickets' runs use
	// unless the owner picked one for the ticket or a rule chose one by
	// its triage. Empty leaves it to the orchestrator config's default.
	Model string `json:"model"`

	// Budget bounds each task the orchestrator makes for this repo: its fix
	// rounds, tokens, CodeRabbit reviews and agent timeout. What it leaves
	// out takes the task's defaults. The model is set above, not here.
	Budget task.Budget `json:"budget,omitzero"`

	// Spend caps what one ticket may use over all its runs.
	Spend Spend `json:"spend,omitzero"`

	// Reviewers are asked to review the agent's pull requests once they go
	// ready: logins, or org/team for a team of the repository's own
	// organization. The owner isn't one: the agent opens pull requests in
	// their name, and GitHub won't ask a pull request's author to review it.
	Reviewers []string `json:"reviewers,omitempty"`

	// IgnoreChecks are checks of a pull request's head, by name, that count
	// for nothing: a draft doesn't wait for them to finish. They are for a
	// check that is flaky or slow, or that isn't the change's to pass.
	IgnoreChecks []string `json:"ignore_checks,omitempty"`

	// SandboxChecks runs setup and the checks inside macOS's Seatbelt
	// sandbox, where they can't read the owner's secrets themselves: they
	// run code the agent wrote, as the worker's user, which on a
	// single-user Mac is the owner.
	// It is off unless set, since a build that needs what it denies, such as
	// ~/.ssh or the keychain, fails under it. Where there is no Seatbelt, a
	// run of a repo that sets it fails rather than run them bare.
	SandboxChecks bool `json:"sandbox_checks,omitempty"`
}

// teamSlug is a team's slug, after its organization and a slash.
var teamSlug = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`)

// maxCheckName bounds a check's name in ignore_checks.
const maxCheckName = 200

// checkName reports whether s can name a check, as GitHub shows one: a line
// of text.
func checkName(s string) bool {
	return strings.TrimSpace(s) != "" && utf8.RuneCountInString(s) <= maxCheckName && !strings.ContainsFunc(s, unicode.IsControl)
}

// reviewer reports whether r is a login, or an org/team slug pair.
func reviewer(r string) bool {
	if org, team, ok := strings.Cut(r, "/"); ok {
		return ghname.IsLogin(org) && teamSlug.MatchString(team)
	}
	return ghname.IsLogin(r)
}

// ReviewersBut is Reviewers without the owner, whom GitHub won't ask to
// review a pull request in their own name.
func (c Config) ReviewersBut(owner string) []string {
	var out []string
	for _, r := range c.Reviewers {
		if !strings.EqualFold(r, owner) {
			out = append(out, r)
		}
	}
	return out
}

// Spend caps what one ticket may use over all its runs: its first change,
// any retries, and every fix round of its pull request, until the owner's
// review or retry starts it again. Each run's own budget holds as well, so
// this is what bounds a ticket whose runs keep failing or keep finding
// more to fix.
type Spend struct {
	MaxTokens  int64 `json:"max_tokens,omitempty"`  // DefaultSpendTokens when 0
	MaxReviews int   `json:"max_reviews,omitempty"` // DefaultSpendReviews when 0
}

// The defaults: about five runs at the default run budget.
const (
	DefaultSpendTokens  = 10_000_000
	DefaultSpendReviews = 15
)

// Tokens returns MaxTokens, or DefaultSpendTokens when it is not set.
func (s Spend) Tokens() int64 {
	if s.MaxTokens == 0 {
		return DefaultSpendTokens
	}
	return s.MaxTokens
}

// Reviews returns MaxReviews, or DefaultSpendReviews when it is not set.
func (s Spend) Reviews() int {
	if s.MaxReviews == 0 {
		return DefaultSpendReviews
	}
	return s.MaxReviews
}

// Validate rejects a spend cap out of range.
func (s Spend) Validate() error {
	var errs []error
	if n := s.Tokens(); n < 10_000 || n > 200_000_000 {
		errs = append(errs, fmt.Errorf("max_tokens %d must be between 10000 and 200000000", n))
	}
	if n := s.Reviews(); n < 1 || n > 60 {
		errs = append(errs, fmt.Errorf("max_reviews %d must be between 1 and 60", n))
	}
	return errors.Join(errs...)
}

// Command is an argv list, run without a shell.
type Command []string

// Check is one named repo check.
type Check struct {
	Name        string   `json:"name"`
	Command     Command  `json:"command"`
	Timeout     Duration `json:"timeout,omitempty"`
	AgentMayRun bool     `json:"agent_may_run,omitempty"`
}

// Duration reads JSON strings such as "10m".
type Duration time.Duration

func (d *Duration) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	v, err := time.ParseDuration(s)
	*d = Duration(v)
	return err
}

func (d Duration) MarshalJSON() ([]byte, error) { return json.Marshal(time.Duration(d).String()) }

var namePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

// ValidName reports whether name can name a repo config.
func ValidName(name string) bool { return namePattern.MatchString(name) }

// Load reads <dir>/<name>.json.
func Load(dir, name string) (Config, error) {
	if !namePattern.MatchString(name) {
		return Config{}, fmt.Errorf("repo name %q must match %s", name, namePattern)
	}
	b, err := os.ReadFile(filepath.Join(dir, name+".json"))
	if err != nil {
		return Config{}, err
	}
	return Parse(b, name)
}

// Parse reads the JSON of the config named name, b, as Load reads its file.
func Parse(b []byte, name string) (Config, error) {
	if !namePattern.MatchString(name) {
		return Config{}, fmt.Errorf("repo name %q must match %s", name, namePattern)
	}
	// Unknown keys are refused, so a misspelled budget field can't fall back
	// to the defaults unnoticed.
	var c Config
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return Config{}, fmt.Errorf("parse %s config: %w", name, err)
	}
	if c.Name != name {
		return Config{}, fmt.Errorf("config file %s.json names repo %q", name, c.Name)
	}
	return c, c.Validate()
}

// Validate checks the fields the worker depends on.
func (c Config) Validate() error {
	var errs []error
	if c.CloneURL == "" {
		errs = append(errs, errors.New("clone_url is required"))
	} else if credentialed(c.CloneURL) {
		// Not quoted, since a token would be.
		errs = append(errs, errors.New("clone_url must hold no password or token: git reaches the repo with the SSH agent"))
	}
	if c.BaseBranch == "" {
		errs = append(errs, errors.New("base_branch is required"))
	}
	if len(c.Checks) == 0 {
		errs = append(errs, errors.New("at least one check is required"))
	}
	for i, ch := range c.Checks {
		if ch.Name == "" || len(ch.Command) == 0 {
			errs = append(errs, fmt.Errorf("check %d needs a name and a command", i))
		}
	}
	if len(c.BlockingSeverities) == 0 {
		errs = append(errs, errors.New("blocking_severities is required"))
	}
	if c.Budget.Model != "" {
		errs = append(errs, errors.New("budget.model: set the repo's model with model, not in the budget"))
	}
	if c.Model != "" && !task.ValidModel(c.Model) {
		errs = append(errs, fmt.Errorf("model %q isn't a model's name, such as %s", c.Model, task.DefaultModel))
	}
	if err := c.Budget.Validate(); err != nil {
		errs = append(errs, fmt.Errorf("budget: %w", err))
	}
	for _, r := range c.Reviewers {
		if !reviewer(r) {
			errs = append(errs, fmt.Errorf("reviewers: %q is neither a login nor org/team", r))
		}
	}
	for _, name := range c.IgnoreChecks {
		if !checkName(name) {
			errs = append(errs, fmt.Errorf("ignore_checks: %q isn't a check's name, a line of at most %d characters", name, maxCheckName))
		}
	}
	if err := c.Spend.Validate(); err != nil {
		errs = append(errs, fmt.Errorf("spend: %w", err))
	}
	if c.Spend.Tokens() < c.Budget.Tokens() || c.Spend.Reviews() < c.Budget.Reviews() {
		errs = append(errs, fmt.Errorf("spend (%d tokens, %d reviews) must allow at least one run's budget (%d tokens, %d reviews)",
			c.Spend.Tokens(), c.Spend.Reviews(), c.Budget.Tokens(), c.Budget.Reviews()))
	}
	return errors.Join(errs...)
}

// credentialed reports whether url, such as https://user:token@host/path,
// holds a password, or over http a user, which can be a token. A user over
// SSH, such as git, is a name.
func credentialed(url string) bool {
	scheme, rest, ok := strings.Cut(url, "://")
	if !ok {
		return false
	}
	if end := strings.IndexAny(rest, "/?#"); end >= 0 {
		rest = rest[:end]
	}
	user, _, ok := strings.Cut(rest, "@")
	if !ok {
		return false
	}
	scheme = strings.ToLower(scheme)
	return strings.Contains(user, ":") || scheme == "http" || scheme == "https"
}

// AlwaysProtected are paths no agent may change in any repo: the CodeRabbit
// CLI reads its config from the working tree, so an agent that could edit it
// could tune the review of its own change.
var AlwaysProtected = []string{".coderabbit.yaml", ".coderabbit.yml"}

// AllProtected is the repo's protected paths, its instruction files and
// AlwaysProtected, each once. The instruction files are protected because
// the agent is told to follow them: in a resolve round it reads them from
// its own pull request, so one it edited could give its later rounds
// instructions.
func (c Config) AllProtected() []string {
	var out []string
	seen := map[string]bool{}
	for _, p := range append(append(append([]string{}, c.ProtectedPaths...), c.InstructionFiles...), AlwaysProtected...) {
		// Matching ignores case, so a path listed twice in two cases is one.
		if k := strings.ToLower(p); !seen[k] {
			seen[k] = true
			out = append(out, p)
		}
	}
	return out
}

// Protected reports which of the given repo-relative paths are protected.
func (c Config) Protected(paths []string) []string {
	var hits []string
	for _, p := range paths {
		p = filepath.ToSlash(strings.TrimPrefix(p, "./"))
		for _, pattern := range c.AllProtected() {
			if matchProtected(pattern, p) {
				hits = append(hits, p)
				break
			}
		}
	}
	return hits
}

// matchProtected ignores case. macOS file systems usually do, so to anything
// that opens it there, ".CodeRabbit.yaml" is ".coderabbit.yaml" and
// ".Claude/settings.json" is ".claude/settings.json". That holds even when
// the change was made on a case-sensitive machine.
func matchProtected(pattern, p string) bool {
	switch {
	case strings.HasSuffix(pattern, "/"):
		return strings.HasPrefix(strings.ToLower(p), strings.ToLower(pattern))
	case strings.HasPrefix(pattern, "**/"):
		return strings.EqualFold(path.Base(p), strings.TrimPrefix(pattern, "**/"))
	default:
		return strings.EqualFold(p, pattern)
	}
}

// AgentChecks lists the commands the agent may run, for the brief.
func (c Config) AgentChecks() []string {
	var out []string
	for _, ch := range c.Checks {
		if ch.AgentMayRun {
			out = append(out, strings.Join(ch.Command, " "))
		}
	}
	return out
}

// Blocking reports whether a CodeRabbit severity blocks the change.
func (c Config) Blocking(severity string) bool {
	for _, s := range c.BlockingSeverities {
		if strings.EqualFold(s, severity) {
			return true
		}
	}
	return false
}
