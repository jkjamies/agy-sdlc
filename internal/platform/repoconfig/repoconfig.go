// Package repoconfig holds what the framework knows about each target repo.
// Target repos stay unchanged: everything the worker needs to know about a
// repo lives here, in the framework.
package repoconfig

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jkjamies/agy-sdlc/internal/platform/ghname"
)

// Config describes one target repo.
type Config struct {
	Name       string `json:"name"`
	Account    string `json:"account,omitempty"`
	FullName   string `json:"full_name,omitempty"`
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

	// ReviewProvider selects the repository's automated code review backend:
	// "coderabbit" (local CodeRabbit CLI + Ready PR @coderabbitai review),
	// "agy" (separate read-only adversarial agy session + post-fix delta audit),
	// or "off" (no automated review; changes open as drafts). When empty,
	// CodeRabbitOff selects "off" and otherwise defaults to "coderabbit".
	ReviewProvider string `json:"review_provider,omitempty"`

	// CodeRabbitOff turns both local CodeRabbit CLI review and Ready-for-Review
	// @coderabbitai review comment/wait off. Then a change that passes its
	// checks goes up unreviewed, as a draft for the owner, and the agent never
	// posts @coderabbitai review or waits on CodeRabbit review. With the review
	// on, as it is unless set, a clean CLI review (or low-risk skip) lets the
	// draft go ready once CI settles, and Ready asks CodeRabbit to review each
	// unreviewed head before requesting human reviewers.
	CodeRabbitOff bool `json:"coderabbit_off,omitempty"`

	// CodeRabbitDeepOff omits --deep on the local CLI review so it runs a
	// standard diff-focused CLI review instead of CodeRabbit's full
	// pull-request review policy (while still passing --fresh). Off unless set,
	// so --deep stays on by default.
	CodeRabbitDeepOff bool `json:"coderabbit_deep_off,omitempty"`

	// CodeRabbitVerify turns CodeRabbit Verify on for the repo: the resolver
	// posts "@coderabbitai verify" at most once per pull request on Ready for
	// medium/high-risk tickets (skipping low-risk and untriaged adopted PRs)
	// without blocking human reviewer handoff. CodeRabbit-side Verify
	// configuration (environment, user journeys, and keeping auto-verify
	// manual/on-demand) is managed manually per project. Off unless set.
	CodeRabbitVerify bool `json:"coderabbit_verify,omitempty"`

	// CodeRabbitPROff turns off Ready-for-Review "@coderabbitai review"
	// comments and waiting while keeping local CodeRabbit CLI review enabled.
	// Off unless set.
	CodeRabbitPROff bool `json:"coderabbit_pr_off,omitempty"`

	// CodeRabbitMinSeverity sets the minimum severity floor for CodeRabbit pull
	// request review threads ("minor", "major", or "critical"; empty means no
	// floor so every actionable thread counts). Bot threads explicitly tagged
	// below this floor are ignored unless endorsed by the owner.
	CodeRabbitMinSeverity string `json:"coderabbit_min_severity,omitempty"`

	// Model is the repo's own agent model, which its tickets' runs use
	// unless the owner picked one for the ticket or a rule chose one by
	// its triage. Empty leaves it to the orchestrator config's default.
	Model string `json:"model"`

	// Budget bounds each task the orchestrator makes for this repo: its fix
	// rounds, tokens, CodeRabbit reviews and agent timeout. What it leaves
	// out takes the task's defaults. The model is set above, not here.
	Budget Budget `json:"budget,omitzero"`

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

	// PRTemplate optionally overrides automatic GitHub PR template selection
	// with a repo-relative path or basename (for example "bug_fix.md").
	PRTemplate string `json:"pr_template,omitempty"`

	// PRAuthor controls optional fast-model PR title/summary/template authoring:
	// "" uses DefaultPRAuthorModel when wired in the orchestrator, "off"
	// disables LLM authoring, and any valid model ID selects that model.
	PRAuthor string `json:"pr_author,omitempty"`

	// UIVerify configures optional LLM-driven post-edit UI verification for
	// this repository (for example Maestro on iOS/Android). Target repos never
	// change: build/install/device settings live here in orchestrator.json.
	UIVerify *UIVerifyConfig `json:"ui_verify,omitempty"`
}

// DefaultInstructionFiles are the repository instruction files checked by default.
var DefaultInstructionFiles = []string{"AGENTS.md", "CLAUDE.md", "GEMINI.md"}

// DefaultProtectedPaths are the repository paths hard-protected by default:
// CI workflows and local IDE or CLI configuration directories that must never
// be modified by an automated run.
var DefaultProtectedPaths = []string{
	".github/",
	".claude/",
	".gemini/",
	".cursor/",
	".vscode/",
}

// DefaultHeldPaths are repository ownership and agent-skill paths that the
// agent may update when the work requires it, holding the resulting pull
// request as a draft with needs-human for owner review.
var DefaultHeldPaths = []string{
	"CODEOWNERS",
	"docs/CODEOWNERS",
	".github/CODEOWNERS",
	".agents/",
}

// DefaultBlockingSeverities are the CodeRabbit severities that block by default.
var DefaultBlockingSeverities = []string{"critical", "major"}

// WithDefaults returns c with the standard instruction files, protected
// paths and blocking severities filled in when omitted.
func (c Config) WithDefaults() Config {
	if c.InstructionFiles == nil {
		c.InstructionFiles = slices.Clone(DefaultInstructionFiles)
	}
	if c.ProtectedPaths == nil {
		c.ProtectedPaths = slices.Clone(DefaultProtectedPaths)
	}
	if len(c.BlockingSeverities) == 0 {
		c.BlockingSeverities = slices.Clone(DefaultBlockingSeverities)
	}
	c.ReviewProvider = strings.ToLower(strings.TrimSpace(c.ReviewProvider))
	return c
}

// Budget bounds one run, or sets the repo's defaults for the tasks the
// orchestrator makes.
type Budget struct {
	MaxCheckFixes      *int     `json:"max_check_fixes,omitempty"`      // nil means DefaultCheckFixes; 0 disables check fixes
	MinorThreshold     *int     `json:"minor_threshold,omitempty"`      // nil means DefaultMinorThreshold; 0 disables minor-only rounds
	MaxTokens          int64    `json:"max_tokens,omitempty"`           // DefaultMaxTokens when 0
	ResetContextTokens *int64   `json:"reset_context_tokens,omitempty"` // nil means DefaultResetContextTokens; 0 disables automatic between-round resets
	AgentTimeout       Duration `json:"agent_timeout,omitempty"`        // sliding inactivity timeout per agy turn; 20m when 0
	MaxDuration        Duration `json:"max_duration,omitempty"`         // wall-clock ceiling for the run and each agy turn; DefaultMaxDuration when 0
	Model              string   `json:"model,omitempty"`                // DefaultModel when empty
}

// Supported automated review providers for Config.ReviewProvider.
const (
	ReviewProviderCodeRabbit = "coderabbit"
	ReviewProviderAgy        = "agy"
	ReviewProviderOff        = "off"
)

// ValidReviewProvider reports whether s is an empty or supported review provider.
func ValidReviewProvider(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", ReviewProviderCodeRabbit, ReviewProviderAgy, ReviewProviderOff:
		return true
	}
	return false
}

// EffectiveReviewProvider returns the resolved automated review provider for c:
// explicit ReviewProvider when set, otherwise ReviewProviderOff when
// CodeRabbitOff is true, else ReviewProviderCodeRabbit.
func (c Config) EffectiveReviewProvider() string {
	switch strings.ToLower(strings.TrimSpace(c.ReviewProvider)) {
	case ReviewProviderCodeRabbit:
		return ReviewProviderCodeRabbit
	case ReviewProviderAgy:
		return ReviewProviderAgy
	case ReviewProviderOff:
		return ReviewProviderOff
	}
	if c.CodeRabbitOff {
		return ReviewProviderOff
	}
	return ReviewProviderCodeRabbit
}

// Defaults for a run's budget.
const (
	DefaultModel              = "gemini-helium-high"
	DefaultRouteModel         = DefaultModel
	DefaultTriageModel        = DefaultPlanModel
	DefaultPlanModel          = "gemini-4-neon-high"
	DefaultReviewModel        = DefaultPlanModel
	DefaultHydratorModel      = "gemini-helium-high"
	DefaultPRAuthorModel      = "gemini-helium-high"
	DefaultMaxTokens          = 7_500_000
	DefaultResetContextTokens = 200_000
	DefaultCheckFixes         = 5
	DefaultMinorThreshold     = 3
	DefaultAgentTimeout       = 20 * time.Minute
	DefaultMaxDuration        = 3 * time.Hour
)

// Bounds for a run's budget settings.
const (
	MinCheckFixes         = 0
	MaxCheckFixes         = 10
	MinMinorThreshold     = 0
	MaxMinorThreshold     = 10
	MinBudgetTokens       = 10_000
	MaxBudgetTokens       = 75_000_000
	MinResetContextTokens = 25_000
	MaxResetContextTokens = 1_000_000
	MaxAgentTimeout       = 2 * time.Hour
	MinBudgetDuration     = 10 * time.Minute
	MaxBudgetDuration     = 12 * time.Hour
)

// modelPattern is an agy model ID: letters, digits, dots, underscores and
// dashes, starting with a letter or digit so it can never be read as a flag.
var modelPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`)

// ValidModel reports whether s can name an agy model.
func ValidModel(s string) bool { return modelPattern.MatchString(s) }

// CheckFixes returns MaxCheckFixes, or DefaultCheckFixes when it was not set.
func (b Budget) CheckFixes() int {
	if b.MaxCheckFixes != nil {
		return *b.MaxCheckFixes
	}
	return DefaultCheckFixes
}

// Minors returns MinorThreshold, or DefaultMinorThreshold when it was not set.
func (b Budget) Minors() int {
	if b.MinorThreshold == nil {
		return DefaultMinorThreshold
	}
	return *b.MinorThreshold
}

// MaxRounds returns the upper bound on agent turns a single run can take
// across its initial check-fix cycle and the single post-review fix cycle.
func (b Budget) MaxRounds() int {
	return (b.CheckFixes() + 1) * 2
}

// Tokens returns MaxTokens, or DefaultMaxTokens when it is not set.
func (b Budget) Tokens() int64 {
	if b.MaxTokens == 0 {
		return DefaultMaxTokens
	}
	return b.MaxTokens
}

// ResetContext returns ResetContextTokens, or DefaultResetContextTokens when
// it was not set. An explicit 0 disables automatic between-round resets.
func (b Budget) ResetContext() int64 {
	if b.ResetContextTokens == nil {
		return DefaultResetContextTokens
	}
	return *b.ResetContextTokens
}

// Duration returns MaxDuration, or DefaultMaxDuration when it is not set.
func (b Budget) Duration() time.Duration {
	if b.MaxDuration == 0 {
		return time.Duration(DefaultMaxDuration)
	}
	return time.Duration(b.MaxDuration)
}

// Validate rejects a budget whose limits are out of range.
func (b Budget) Validate() error {
	var errs []error
	if b.MaxCheckFixes != nil {
		if n := *b.MaxCheckFixes; n < MinCheckFixes || n > MaxCheckFixes {
			errs = append(errs, fmt.Errorf("max_check_fixes %d must be between %d and %d", n, MinCheckFixes, MaxCheckFixes))
		}
	}
	if b.MinorThreshold != nil {
		if n := *b.MinorThreshold; n < MinMinorThreshold || n > MaxMinorThreshold {
			errs = append(errs, fmt.Errorf("minor_threshold %d must be between %d and %d", n, MinMinorThreshold, MaxMinorThreshold))
		}
	}
	if n := b.Tokens(); n < MinBudgetTokens || n > MaxBudgetTokens {
		errs = append(errs, fmt.Errorf("max_tokens %d must be between %d and %d", n, MinBudgetTokens, MaxBudgetTokens))
	}
	if b.ResetContextTokens != nil {
		if n := *b.ResetContextTokens; n != 0 && (n < MinResetContextTokens || n > MaxResetContextTokens) {
			errs = append(errs, fmt.Errorf("reset_context_tokens %d must be 0 or between %d and %d", n, MinResetContextTokens, MaxResetContextTokens))
		}
	}
	if d := time.Duration(b.AgentTimeout); d < 0 || d > MaxAgentTimeout {
		errs = append(errs, fmt.Errorf("agent_timeout %s must be at most 2h", d))
	}
	if d := b.Duration(); d < MinBudgetDuration || d > MaxBudgetDuration {
		errs = append(errs, fmt.Errorf("max_duration %s must be between 10m and 12h", d))
	}
	if b.Model != "" && !ValidModel(b.Model) {
		errs = append(errs, fmt.Errorf("model %q isn't a model's name, such as %s", b.Model, DefaultModel))
	}
	return errors.Join(errs...)
}

// teamSlug is a team's slug, after its organization and a slash.
var teamSlug = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`)

// MaxCheckName bounds a check's name in ignore_checks.
const MaxCheckName = 200

// ValidCheckName reports whether s can name a check, as GitHub shows one: a line
// of text.
func ValidCheckName(s string) bool {
	return strings.TrimSpace(s) != "" && utf8.RuneCountInString(s) <= MaxCheckName && !strings.ContainsFunc(s, unicode.IsControl)
}

// ValidReviewer reports whether r is a login, or an org/team slug pair.
func ValidReviewer(r string) bool {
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

// The defaults: ten runs' token budget and sixty CodeRabbit reviews.
const (
	DefaultSpendTokens  = 75_000_000
	DefaultSpendReviews = 60
)

// Bounds for a ticket's spend cap across runs.
const (
	MinSpendTokens  = 10_000
	MaxSpendTokens  = 300_000_000
	MinSpendReviews = 1
	MaxSpendReviews = 200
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
	if n := s.Tokens(); n < MinSpendTokens || n > MaxSpendTokens {
		errs = append(errs, fmt.Errorf("max_tokens %d must be between %d and %d", n, MinSpendTokens, MaxSpendTokens))
	}
	if n := s.Reviews(); n < MinSpendReviews || n > MaxSpendReviews {
		errs = append(errs, fmt.Errorf("max_reviews %d must be between %d and %d", n, MinSpendReviews, MaxSpendReviews))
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

var (
	namePattern    = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)
	accountPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)
	repoSegPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,99}$`)
)

// ValidName reports whether name can name a repo config.
func ValidName(name string) bool { return namePattern.MatchString(name) }

// ValidAccountID reports whether id can name a GitHub account config.
func ValidAccountID(id string) bool { return accountPattern.MatchString(id) }

func validFullName(s string) bool {
	owner, repo, ok := strings.Cut(s, "/")
	return ok && !strings.Contains(repo, "/") && ghname.IsLogin(owner) && repoSegPattern.MatchString(repo) && strings.Trim(repo, ".") != ""
}

var notName = regexp.MustCompile(`[^a-z0-9]+`)

// ConfigName is s as a repo config's name: lower case, a dash for each run
// of anything else, and no longer than a name may be.
func ConfigName(s string) string {
	n := strings.Trim(notName.ReplaceAllString(strings.ToLower(s), "-"), "-")
	if len(n) > 64 {
		n = strings.TrimRight(n[:64], "-")
	}
	return n
}

// FreeName is a repo config's name for the repository fullName that no
// config has yet: the repository's name first, then its owner's and its
// together, then with a number after it. It adds the name to taken.
func FreeName(fullName string, taken map[string]bool) string {
	owner, repo, _ := strings.Cut(fullName, "/")
	name := ""
	for _, try := range []string{ConfigName(repo), ConfigName(owner + "-" + repo)} {
		if try != "" && ValidName(try) && !taken[try] {
			name = try
			break
		}
	}
	base := strings.TrimSuffix(ConfigName(repo), "-")
	if base == "" {
		base = "repo"
	}
	for i := 2; name == ""; i++ {
		suffix := fmt.Sprintf("-%d", i)
		prefix := base
		if limit := 64 - len(suffix); len(prefix) > limit {
			prefix = strings.TrimRight(prefix[:limit], "-")
		}
		if try := ConfigName(prefix + suffix); try != "" && ValidName(try) && !taken[try] {
			name = try
		}
	}
	taken[name] = true
	return name
}

// InferToolchain infers the preset, setup commands and checks from the
// files at a repository's root and its package.json scripts.
func InferToolchain(preset string, has map[string]bool, scripts map[string]string) (string, []Command, []Check, error) {
	if preset == "" || preset == "auto" {
		switch {
		case has["package.json"]:
			preset = "node"
		case has["go.mod"]:
			preset = "go"
		case has["gradlew"]:
			preset = "gradle"
		case has["Package.swift"]:
			preset = "swift"
		default:
			preset = "none"
		}
	}
	setup := []Command{}
	var checks []Check
	switch preset {
	case "node":
		pm, install := NodeInstall(has)
		setup = append(setup, install)
		// The scripts' names are the ones here, never the file's: what a
		// repository's files say is data, and goes in no command.
		for _, s := range []string{"lint", "typecheck", "check", "test", "build"} {
			if _, ok := scripts[s]; ok {
				checks = append(checks, Check{Name: s, Command: Command{pm, "run", s}})
			}
		}
	case "go":
		checks = []Check{{Name: "vet", Command: Command{"go", "vet", "./..."}}, {Name: "test", Command: Command{"go", "test", "./..."}}}
	case "gradle":
		checks = []Check{{Name: "check", Command: Command{"./gradlew", "check"}, Timeout: Duration(30 * time.Minute)}}
	case "swift":
		checks = []Check{{Name: "build", Command: Command{"swift", "build"}}, {Name: "test", Command: Command{"swift", "test"}}}
	case "none":
	default:
		return "", nil, nil, fmt.Errorf("%q is none of the presets: auto, node, go, gradle, swift and none", preset)
	}
	return preset, setup, checks, nil
}

// NodeInstall is the package manager a Node repository's lockfile names,
// and its install that keeps to the lockfile.
func NodeInstall(has map[string]bool) (string, Command) {
	switch {
	case has["pnpm-lock.yaml"]:
		return "pnpm", Command{"pnpm", "install", "--frozen-lockfile"}
	case has["yarn.lock"]:
		return "yarn", Command{"yarn", "install", "--frozen-lockfile"}
	case has["bun.lock"] || has["bun.lockb"]:
		return "bun", Command{"bun", "install", "--frozen-lockfile"}
	case has["package-lock.json"]:
		return "npm", Command{"npm", "ci"}
	}
	return "npm", Command{"npm", "install"}
}

// Parse reads the JSON of the config named name, b.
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
		return Config{}, fmt.Errorf("config for %s names repo %q", name, c.Name)
	}
	return c, c.Validate()
}

// Validate checks the fields the worker depends on.
func (c Config) Validate() error {
	var errs []error
	if c.Account != "" && !ValidAccountID(c.Account) {
		errs = append(errs, fmt.Errorf("account %q must match %s", c.Account, accountPattern))
	}
	if c.FullName != "" && !validFullName(c.FullName) {
		errs = append(errs, fmt.Errorf("full_name %q must be OWNER/REPO", c.FullName))
	}
	if c.CloneURL == "" {
		errs = append(errs, errors.New("clone_url is required"))
	} else if CredentialedURL(c.CloneURL) {
		// Not quoted, since a token would be.
		errs = append(errs, errors.New("clone_url must hold no password or token: git authenticates with the bound GitHub account token or SSH agent"))
	}
	if c.BaseBranch == "" {
		errs = append(errs, errors.New("base_branch is required"))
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
	if c.Model != "" && !ValidModel(c.Model) {
		errs = append(errs, fmt.Errorf("model %q isn't a model's name, such as %s", c.Model, DefaultModel))
	}
	if err := c.Budget.Validate(); err != nil {
		errs = append(errs, fmt.Errorf("budget: %w", err))
	}
	for _, r := range c.Reviewers {
		if !ValidReviewer(r) {
			errs = append(errs, fmt.Errorf("reviewers: %q is neither a login nor org/team", r))
		}
	}
	for _, name := range c.IgnoreChecks {
		if !ValidCheckName(name) {
			errs = append(errs, fmt.Errorf("ignore_checks: %q isn't a check's name, a line of at most %d characters", name, MaxCheckName))
		}
	}
	if err := c.Spend.Validate(); err != nil {
		errs = append(errs, fmt.Errorf("spend: %w", err))
	}
	if c.Spend.Tokens() < c.Budget.Tokens() {
		errs = append(errs, fmt.Errorf("spend (%d tokens) must allow at least one run's budget (%d tokens)",
			c.Spend.Tokens(), c.Budget.Tokens()))
	}
	if !ValidReviewProvider(c.ReviewProvider) {
		errs = append(errs, fmt.Errorf("review_provider %q must be coderabbit, agy, or off", c.ReviewProvider))
	} else if strings.EqualFold(strings.TrimSpace(c.ReviewProvider), ReviewProviderCodeRabbit) && c.CodeRabbitOff {
		errs = append(errs, errors.New("review_provider \"coderabbit\" conflicts with coderabbit_off"))
	}
	if !ValidMinSeverity(c.CodeRabbitMinSeverity) {
		errs = append(errs, fmt.Errorf("coderabbit_min_severity %q must be minor, major, or critical", c.CodeRabbitMinSeverity))
	}
	if err := validatePRTemplate(c.PRTemplate); err != nil {
		errs = append(errs, fmt.Errorf("pr_template: %w", err))
	}
	if c.PRAuthor != "" && !strings.EqualFold(c.PRAuthor, "off") && !ValidModel(c.PRAuthor) {
		errs = append(errs, fmt.Errorf("pr_author %q must be \"off\" or a valid model name, such as %s", c.PRAuthor, DefaultPRAuthorModel))
	}
	if err := c.UIVerify.Validate(); err != nil {
		errs = append(errs, fmt.Errorf("ui_verify: %w", err))
	}
	return errors.Join(errs...)
}

// EffectivePRAuthorModel returns the model ID for optional PR authoring and
// whether PR authoring is enabled for this repository.
func (c Config) EffectivePRAuthorModel() (string, bool) {
	if strings.EqualFold(strings.TrimSpace(c.PRAuthor), "off") {
		return "", false
	}
	if m := strings.TrimSpace(c.PRAuthor); m != "" {
		return m, true
	}
	return DefaultPRAuthorModel, true
}

func validatePRTemplate(raw string) error {
	p := strings.TrimSpace(raw)
	if p == "" {
		return nil
	}
	if len(p) > 200 || strings.ContainsFunc(p, unicode.IsControl) {
		return errors.New("must be at most 200 printable characters")
	}
	if strings.Contains(p, "\\") || strings.HasPrefix(p, "/") {
		return errors.New("must be a relative slash-separated path or filename")
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return errors.New("must not contain '..'")
		}
	}
	return nil
}

// ValidMinSeverity reports whether s is a valid CodeRabbit PR thread severity
// floor: empty (no floor), "minor", "major", or "critical".
func ValidMinSeverity(s string) bool {
	switch s {
	case "", "minor", "major", "critical":
		return true
	default:
		return false
	}
}

// CredentialedURL reports whether url, such as https://user:token@host/path,
// holds a password, or over http a user, which can be a token. A user over
// SSH, such as git, is a name.
func CredentialedURL(url string) bool {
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

// AlwaysHeld are review-configuration paths in every repo that hold the pull
// request as a draft with needs-human and mark the run unreviewed whenever
// modified, because the CodeRabbit CLI reads its configuration from the working
// tree and its local verdict is not independent of edits to these files.
var AlwaysHeld = []string{".coderabbit.yaml", ".coderabbit.yml"}

// IsAlwaysHeld reports whether any repo-relative path in paths matches
// AlwaysHeld, case-insensitively.
func IsAlwaysHeld(paths []string) bool {
	return len(matchPaths(paths, AlwaysHeld)) > 0
}

// AllProtected returns the repo's hard-protected paths, each listed once.
func (c Config) AllProtected() []string {
	var out []string
	seen := map[string]bool{}
	for _, p := range c.ProtectedPaths {
		// Matching ignores case, so a path listed twice in two cases is one.
		if k := strings.ToLower(p); !seen[k] {
			seen[k] = true
			out = append(out, p)
		}
	}
	return out
}

// AllHeld returns the repo's review-held paths—its instruction files,
// DefaultHeldPaths, and AlwaysHeld—excluding any pattern explicitly listed in
// ProtectedPaths, each listed once. Modifying any of these paths holds the
// pull request as a draft labeled for owner review rather than aborting the
// run.
func (c Config) AllHeld() []string {
	protected := c.AllProtected()
	hard := map[string]bool{}
	for _, p := range protected {
		hard[strings.ToLower(p)] = true
	}
	instr := c.InstructionFiles
	if instr == nil {
		instr = DefaultInstructionFiles
	}
	var out []string
	seen := map[string]bool{}
	candidates := make([]string, 0, len(instr)+len(DefaultHeldPaths)+len(AlwaysHeld))
	candidates = append(candidates, instr...)
	candidates = append(candidates, DefaultHeldPaths...)
	candidates = append(candidates, AlwaysHeld...)
	for _, p := range candidates {
		k := strings.ToLower(p)
		if hard[k] || seen[k] || patternCoveredByProtected(p, protected) {
			continue
		}
		seen[k] = true
		out = append(out, p)
	}
	return out
}

func patternCoveredByProtected(p string, protected []string) bool {
	lp := strings.ToLower(p)
	switch {
	case strings.HasSuffix(p, "/"):
		for _, prot := range protected {
			if strings.HasSuffix(prot, "/") && strings.HasPrefix(lp, strings.ToLower(prot)) {
				return true
			}
		}
		return false
	case strings.HasPrefix(p, "**/"):
		return false
	default:
		return len(matchPaths([]string{p}, protected)) > 0
	}
}

// Protected reports which of the given repo-relative paths are hard-protected.
func (c Config) Protected(paths []string) []string {
	return matchPaths(paths, c.AllProtected())
}

// Held reports which of the given repo-relative paths match AllHeld and are
// not hard-protected by Protected.
func (c Config) Held(paths []string) []string {
	var unblocked []string
	for _, p := range paths {
		if len(c.Protected([]string{p})) == 0 {
			unblocked = append(unblocked, p)
		}
	}
	return matchPaths(unblocked, c.AllHeld())
}

func matchPaths(paths, patterns []string) []string {
	var hits []string
	for _, p := range paths {
		p = filepath.ToSlash(strings.TrimPrefix(p, "./"))
		for _, pattern := range patterns {
			pattern = filepath.ToSlash(strings.TrimPrefix(pattern, "./"))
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
	if after, ok := strings.CutPrefix(pattern, "**/"); ok {
		if strings.HasSuffix(after, "/") {
			dir := strings.ToLower(after)
			lp := strings.ToLower(p)
			return strings.HasPrefix(lp, dir) || strings.Contains(lp, "/"+dir)
		}
		if !strings.Contains(after, "/") {
			return strings.EqualFold(path.Base(p), after)
		}
		wl := strings.ToLower(after)
		lp := strings.ToLower(p)
		return lp == wl || strings.HasSuffix(lp, "/"+wl)
	}
	if strings.HasSuffix(pattern, "/") {
		return strings.HasPrefix(strings.ToLower(p), strings.ToLower(pattern))
	}
	return strings.EqualFold(p, pattern)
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
