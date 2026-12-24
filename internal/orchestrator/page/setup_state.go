package page

import (
	"context"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
)

// Setup is what the setup page shows and does, which serve supplies. Every
// field must be set, but Restart, which is nil where nothing would start
// the orchestrator again.
type Setup struct {
	// Wait is how long the slowest action may take, doctor's checks, which
	// the page allows past the server's limit on writing an answer.
	Wait time.Duration
	// State is how setup stands, from files alone: no network.
	State func() SetupState
	// StartLogin starts a GitHub device-flow login for accountID, in place of
	// one already started for that account.
	StartLogin func(ctx context.Context, accountID string) error
	// Login is how the device-flow login started last for accountID stands.
	Login func(accountID string) LoginState
	// AccountAdd adds a new GitHub account under accounts/<id>.json and, when
	// a fine-grained PAT is supplied in token mode, verifies and saves it.
	AccountAdd func(ctx context.Context, f AccountForm) (string, error)
	// AccountEdit updates an existing GitHub account's settings.
	AccountEdit func(ctx context.Context, f AccountForm) (string, error)
	// AccountToken verifies and saves a fine-grained PAT for an existing
	// token-mode GitHub account.
	AccountToken func(ctx context.Context, accountID, token string) (string, error)
	// AccountLogout forgets a GitHub account's saved login and token repo cache.
	AccountLogout func(accountID string) (string, error)
	// AccountRefresh refreshes a single GitHub account's repository list.
	AccountRefresh func(ctx context.Context, accountID string) (string, error)
	// AccountsSyncAll refreshes and syncs repositories across all configured
	// GitHub accounts, flagging cross-account collisions.
	AccountsSyncAll func(ctx context.Context) (string, error)
	// AccountRemove removes a GitHub account config, optionally force-unbinding
	// repos / ignoring active records and deleting saved login/cache files.
	AccountRemove func(accountID string, force, deleteSecrets bool) (string, error)
	// Defaults updates shared GitHub PR defaults in github-app.json.
	Defaults func(f DefaultsForm) (string, error)
	// RepoAccount binds a repository to one GitHub account deterministically.
	RepoAccount func(ctx context.Context, repo, accountID string) (string, error)
	// Jira tests the details on Jira, and saves them when save is set.
	Jira func(ctx context.Context, f JiraForm, save bool) (string, error)
	// JiraPreview reads the unsaved Jira project preview bound to id and site,
	// if one exists, without touching other forms' previews.
	JiraPreview func(id, site string) (discovered, manual []tickets.JiraProject, ok bool)
	// JiraOn takes Jira's tickets, or stops, keeping its settings.
	JiraOn func(on bool) (string, error)
	// Teams tests the Teams webhook URL, and saves it when save is set.
	Teams func(ctx context.Context, webhookURL string, save bool) (string, error)
	// TeamsOn posts to the Teams channel, or stops, keeping its webhook URL.
	TeamsOn func(on bool) (string, error)
	// Tickets takes repo's GitHub issues as tickets, or stops.
	Tickets func(repo string, on bool) (string, error)
	// ReviewProvider selects the repository's automated code review backend
	// ("coderabbit", "agy", or "off").
	ReviewProvider func(repo, provider string) (string, error)
	// CodeRabbit turns the CodeRabbit CLI review of repo's changes on, or
	// off, when they go up unreviewed, as drafts for the owner.
	CodeRabbit func(repo string, on bool) (string, error)
	// CodeRabbitDeep turns CodeRabbit CLI --deep on or off for repo's
	// local CLI review.
	CodeRabbitDeep func(repo string, on bool) (string, error)
	// CodeRabbitPR turns Ready-phase PR @coderabbitai review on or off for repo.
	CodeRabbitPR func(repo string, on bool) (string, error)
	// CodeRabbitMinSeverity sets the minimum PR thread severity floor for
	// CodeRabbit review threads (""/"all", "minor", "major", or "critical").
	CodeRabbitMinSeverity func(repo, severity string) (string, error)
	// CodeRabbitVerify turns PR-comment CodeRabbit Verify (@coderabbitai verify
	// posted once per medium/high-risk Ready pull request) on or off for repo.
	CodeRabbitVerify func(repo string, on bool) (string, error)
	// Star stars or unstars a repo, which keeps it at the top and in sight.
	Star func(repo string, on bool) (string, error)
	// Repo saves a repository's base branch, model, iteration and spend overrides.
	Repo func(f RepoForm) (string, error)
	// Infer inspects a repository's root files on GitHub and replaces its
	// setup and checks in the orchestrator config.
	Infer func(ctx context.Context, repo string) (string, error)
	// AgentModel sets how the model agy runs each ticket on is chosen.
	AgentModel func(f AgentModelForm) (string, error)
	// Hydrator saves ticket context hydrator limits.
	Hydrator func(f HydratorForm) (string, error)
	// HydratorMCP saves opt-in exact MCP tool allowlists.
	HydratorMCP func(f HydratorMCPForm) (string, error)
	// HydratorMCPSync discovers standalone and plugin MCP tools and refreshes the local catalog cache.
	HydratorMCPSync func(ctx context.Context) (string, error)
	// Verifier saves top-level UI verifier and Maestro MCP driver settings.
	Verifier func(f VerifierForm) (string, error)
	// RepoVerify saves or disables per-repository ui_verify settings.
	RepoVerify func(f RepoUIVerifyForm) (string, error)
	// ScheduleSet saves a scheduled prompt, adding or updating it.
	ScheduleSet func(f ScheduleForm) (string, error)
	// ScheduleOn turns a scheduled prompt on or off.
	ScheduleOn func(id string, on bool) (string, error)
	// ScheduleRemove removes a scheduled prompt.
	ScheduleRemove func(id string) (string, error)
	// ScheduleRun queues an immediate run of a scheduled prompt.
	ScheduleRun func(ctx context.Context, id string) (string, error)
	// AgyModels lists the models agy can run, asking agy's service.
	AgyModels func(ctx context.Context) ([]AgyModel, error)
	// File is a config file to edit: app, account or orchestrator.
	File func(kind, name string) (FileView, error)
	// SaveFile saves an edit of one, once what reads it would load it.
	SaveFile func(kind, name, content string) (string, error)
	// AgyRules adds the rules agy needs to its settings.
	AgyRules func() (string, error)
	// Notify sends a test notification.
	Notify func(ctx context.Context) (string, error)
	// NotifyOn turns macOS notifications on or off.
	NotifyOn func(on bool) (string, error)
	// Doctor runs every check doctor makes.
	Doctor func(ctx context.Context) []Check
	// Restart stops serve for launchd to start again, so saved settings
	// take effect.
	Restart func() (string, error)
	// Stop stops serve, and under launchd keeps it from starting again, as
	// stop does.
	Stop func() (string, error)
	// OnReady, when non-nil, receives the page's NotifySetup callback so
	// asynchronous setup changes (such as post-login repository sync) can
	// wake active Setup SSE subscribers when they finish.
	OnReady func(notifySetup func())
}

// SetupState is how setup stands.
type SetupState struct {
	Accounts        []GitHubAccountState
	AccountsProblem string // what keeps the accounts from being read, if anything
	Defaults        GitHubDefaultsState
	Jira            JiraState
	Teams           TeamsState
	Repos           []RepoState
	Agent           AgentModelState
	Hydrator        HydratorState
	Verifier        VerifierState
	Schedules       []ScheduleState
	Agy             AgyState
	Problem         string // what keeps the configs from being read, if anything
	Notify          bool   // notifications are on
	Restart         bool   // the page can restart the orchestrator
}

// ScheduleState is one scheduled prompt in the orchestrator config.
type ScheduleState struct {
	ID      string
	Repo    string
	Title   string
	Prompt  string
	Cadence string
	Day     string
	At      string
	When    string // such as "once", "every hour", "every 6 hours", "daily at 09:00", "weekly on Mon at 09:00"
	PR      bool
	Branch  string // such as "agy/sched-kt-to-go"
	Off     bool
}

// ScheduleForm is what the owner enters to add or update a scheduled prompt.
type ScheduleForm struct {
	ID      string
	Repo    string
	Title   string
	Prompt  string
	Cadence string
	Day     string
	At      string
	PR      bool
}

// TeamsState is Teams's part of the orchestrator config.
type TeamsState struct {
	HasWebhook bool
	Off        bool // posts nothing, while keeping its webhook URL
}

// AccountFilterNeeds is the special Repo account dropdown value matching every
// unbound or ambiguous repository. Its leading underscore keeps it distinct
// from every valid account ID (^[a-z0-9][a-z0-9-]{0,31}$).
const AccountFilterNeeds = "_needs-account"

// GitHubAccountState is one configured GitHub account and its local login status.
type GitHubAccountState struct {
	ID             string
	AuthMode       string // app or token
	Owner          string // configured GitHub login (without @)
	ClientID       string // the App's client ID (app mode)
	CommitAuthor   string // bot or owner
	API            string // optional custom API URL
	Web            string // optional custom Web URL
	ReviewBotsMode string // inherit, none, or custom
	ReviewBots     string // optional per-account review_bots override
	MaxRounds      string // optional per-account max_rounds override
	CapLabel       string // optional per-account cap_label override
	Login          string // whose login is saved; empty when not signed in
	Health         string // signed-in, login-needed, expired, mismatch, wrong-token, or problem
	HealthLabel    string // pill text shown on the account card
	HealthClass    string // ok, warn, or fail
	NotOwner       bool   // the login is someone else's, without regard to case
	Expired        bool   // the saved login or token has expired
	WrongTokenType bool   // the saved login does not match AuthMode
	HasRepoCache   bool   // a token repo cache file exists on disk
	Renews         time.Time
	Lasts          time.Time
	BoundRepos     int
	Problem        string
}

// ModeLabel returns the compact auth mode pill label ("App" or "PAT").
func (a GitHubAccountState) ModeLabel() string {
	if a.AuthMode == "token" {
		return "PAT"
	}
	return "App"
}

// StatusLabel returns the human-readable health pill text for a.
func (a GitHubAccountState) StatusLabel() string {
	if a.HealthLabel != "" {
		return a.HealthLabel
	}
	switch {
	case a.NotOwner:
		return "not the owner"
	case a.WrongTokenType || a.Health == "wrong-token":
		return "wrong token type"
	case a.Expired || a.Health == "expired":
		return "expired"
	case a.Problem != "":
		return "unreadable login"
	case a.Login != "":
		return "signed in"
	default:
		return "login needed"
	}
}

// StatusClass returns the CSS tone class ("ok", "warn", or "fail") for a's
// health pill.
func (a GitHubAccountState) StatusClass() string {
	if a.HealthClass != "" {
		return a.HealthClass
	}
	switch {
	case a.NotOwner || a.WrongTokenType || a.Health == "wrong-token" || a.Problem != "":
		return "fail"
	case a.Expired || a.Health == "expired":
		return "warn"
	case a.Login != "":
		return "ok"
	default:
		return "warn"
	}
}

// GitHubDefaultsState holds the shared PR defaults from github-app.json.
type GitHubDefaultsState struct {
	ReviewBots       string // comma-separated bot logins
	MaxRounds        string // configured max_rounds (empty when default)
	CapLabel         string // configured cap_label (empty when default)
	DefaultMaxRounds int    // built-in default (5)
	DefaultCapLabel  string // built-in default ("needs-human")
	Problem          string
}

// JiraProjectOption is a Jira project shown on the Setup page, with whether
// its tickets are selected and whether it was added manually.
type JiraProjectOption struct {
	Key      string
	Name     string
	Selected bool
	Manual   bool
}

var jiraProjectKey = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,19}$`)

// JiraState is Jira's part of the orchestrator config.
type JiraState struct {
	Site, Email string
	CloudID     string                // for a token with scopes
	Projects    string                // project keys, one a line
	AddProjects string                // project keys entered to add
	Discovered  []tickets.JiraProject // projects auto-discovered from the owner's activity
	Manual      []tickets.JiraProject // projects added manually by the owner
	Preview     bool                  // true when showing an unsaved Test preview
	PreviewID   string                // form-scoped identifier for an unsaved Test preview
	HasToken    bool
	Off         bool // takes no new tickets, while those taken go on
}

// ProjectOptions lists the auto-discovered, manually added and selected Jira
// projects, sorted by Key, with whether each project is selected in Projects
// and whether it can be removed as a manually added project.
func (j JiraState) ProjectOptions() []JiraProjectOption {
	selected := map[string]bool{}
	var selectedKeys []string
	for _, raw := range strings.FieldsFunc(j.Projects, func(r rune) bool { return r == '\n' || r == '\r' || r == ',' }) {
		k := strings.ToUpper(strings.TrimSpace(raw))
		if !jiraProjectKey.MatchString(k) || selected[k] {
			continue
		}
		selected[k] = true
		selectedKeys = append(selectedKeys, k)
	}
	seen := map[string]int{}
	var out []JiraProjectOption
	for _, p := range j.Discovered {
		k := strings.ToUpper(strings.TrimSpace(p.Key))
		if !jiraProjectKey.MatchString(k) {
			continue
		}
		if idx, ok := seen[k]; ok {
			if out[idx].Name == "" && strings.TrimSpace(p.Name) != "" {
				out[idx].Name = strings.TrimSpace(p.Name)
			}
			continue
		}
		seen[k] = len(out)
		out = append(out, JiraProjectOption{Key: k, Name: strings.TrimSpace(p.Name), Selected: selected[k]})
	}
	for _, p := range j.Manual {
		k := strings.ToUpper(strings.TrimSpace(p.Key))
		if !jiraProjectKey.MatchString(k) {
			continue
		}
		if idx, ok := seen[k]; ok {
			if out[idx].Name == "" && strings.TrimSpace(p.Name) != "" {
				out[idx].Name = strings.TrimSpace(p.Name)
			}
			continue
		}
		seen[k] = len(out)
		out = append(out, JiraProjectOption{Key: k, Name: strings.TrimSpace(p.Name), Selected: selected[k], Manual: true})
	}
	for _, k := range selectedKeys {
		if _, ok := seen[k]; !ok {
			seen[k] = len(out)
			out = append(out, JiraProjectOption{Key: k, Selected: true, Manual: true})
		}
	}
	slices.SortFunc(out, func(a, b JiraProjectOption) int { return strings.Compare(a.Key, b.Key) })
	return out
}

// HasSelected reports whether at least one valid Jira project key is selected.
func (j JiraState) HasSelected() bool {
	for _, p := range j.ProjectOptions() {
		if p.Selected {
			return true
		}
	}
	return false
}

// Active reports whether Jira is configured, enabled, has a saved token,
// and has at least one selected project.
func (j JiraState) Active() bool {
	return j.Site != "" && j.HasToken && !j.Off && j.HasSelected()
}

func removeProjectKey(text, remove, sep string) string {
	var kept []string
	for _, raw := range strings.FieldsFunc(text, func(r rune) bool { return r == '\n' || r == '\r' || r == ',' }) {
		k := strings.TrimSpace(raw)
		if k != "" && !strings.EqualFold(k, remove) {
			kept = append(kept, k)
		}
	}
	return strings.Join(kept, sep)
}

// RepoState is one repo config.
type RepoState struct {
	Name, CloneURL, Base  string
	Account               string // bound GitHub account ID; empty when unbound or ambiguous
	AccountOwner          string // bound GitHub account's owner login (without @)
	FullName              string // OWNER/REPO when known
	Ambiguous             bool   // visible to 2+ accounts, awaiting explicit binding
	Model                 string
	Limits                string   // active check-fix and minor-threshold summary
	MaxCheckFixes         string   // configured max_check_fixes override (empty when default)
	MinorThreshold        string   // configured budget.minor_threshold override (empty when default)
	MaxTokens             string   // configured budget.max_tokens override (empty when default)
	MaxDuration           string   // configured budget.max_duration override (empty when default)
	SpendTokens           string   // configured spend.max_tokens override (empty when default)
	SpendReviews          string   // configured spend.max_reviews override (empty when default)
	Checks                []string // each as name: command
	Reviewers             []string
	IgnoreChecks          []string // the checks of its pull requests that a draft doesn't wait for
	Tickets               bool     // its GitHub issues are tickets, new ones too
	Sandboxed             bool     // its setup and checks run in the Seatbelt sandbox
	ReviewProvider        string   // effective automated review backend ("coderabbit", "agy", or "off")
	CodeRabbitOff         bool     // its changes get no CodeRabbit CLI review, and go up as drafts for the owner
	CodeRabbitDeepOff     bool     // local CLI review omits --deep (standard diff-focused CLI review)
	CodeRabbitPROff       bool     // skips Ready-phase PR @coderabbitai review while keeping local CLI review
	CodeRabbitMinSeverity string   // optional minimum PR thread severity floor ("", "minor", "major", or "critical")
	CodeRabbitVerify      bool     // posts @coderabbitai verify once per medium/high-risk Ready pull request
	CustomBase            bool     // its base branch was explicitly saved by the owner
	Configured            bool     // it has owner settings beyond what RepoState's own fields list
	Starred               bool     // the owner keeps it at the top
	UIVerify              RepoUIVerifyState
	Problem               string
}

// EffectiveReviewProvider returns the normalized automated review backend for r
// ("coderabbit", "agy", or "off"), falling back to legacy CodeRabbitOff when
// ReviewProvider is unset.
func (r RepoState) EffectiveReviewProvider() string {
	switch strings.ToLower(strings.TrimSpace(r.ReviewProvider)) {
	case "agy":
		return "agy"
	case "off":
		return "off"
	case "coderabbit":
		return "coderabbit"
	}
	if r.CodeRabbitOff {
		return "off"
	}
	return "coderabbit"
}

// NeedsAccount reports whether r has no deterministic GitHub account binding.
func (r RepoState) NeedsAccount() bool {
	return r.Ambiguous || r.Account == ""
}

// BaseSetUp reports whether the repository has checks, settings or a problem
// independent of its Starred, Tickets, and review policy switches.
func (r RepoState) BaseSetUp() bool {
	return r.Configured || r.CustomBase || len(r.Checks) > 0 || r.Model != "" || len(r.Reviewers) > 0 ||
		len(r.IgnoreChecks) > 0 || r.Sandboxed || r.UIVerify.Enabled || r.Problem != "" || r.Ambiguous
}

// OtherSetUp reports whether the repository is set up aside from being
// starred: it takes GitHub issues, has checks or a setting of the owner's,
// or has a problem to show.
func (r RepoState) OtherSetUp() bool {
	provider := r.EffectiveReviewProvider()
	return r.Tickets || provider != "coderabbit" || r.CodeRabbitOff || r.CodeRabbitDeepOff || r.CodeRabbitPROff || r.CodeRabbitMinSeverity != "" || r.CodeRabbitVerify || r.BaseSetUp()
}

// SetUp reports whether the owner has set the repository up: it is starred,
// takes GitHub issues, has checks or a setting of the owner's, or has a
// problem to show. The rest are what a sync found, and the page hides them
// unless asked.
func (r RepoState) SetUp() bool {
	return r.Starred || r.OtherSetUp()
}

// SearchText returns the lower-cased repo metadata for client-side and
// server-side substring matching.
func (r RepoState) SearchText() string {
	return strings.ToLower(r.Name + " " + r.FullName + " " + r.CloneURL + " " + r.Account + " " + r.AccountOwner)
}

// SourcesLabel returns the at-a-glance ticket intake pill text for r given
// whether global Jira intake is active.
func (r RepoState) SourcesLabel(jiraActive bool) string {
	switch {
	case r.Tickets && jiraActive:
		return "Sources: GitHub + Jira"
	case r.Tickets:
		return "Sources: GitHub"
	case jiraActive:
		return "Sources: Jira"
	default:
		return "No ticket intake"
	}
}

// SourcesClass returns the tag tone class ("ok", "brand", or "") for r's
// ticket intake pill.
func (r RepoState) SourcesClass(jiraActive bool) string {
	switch {
	case r.Tickets:
		return "ok"
	case jiraActive:
		return "brand"
	default:
		return ""
	}
}

// IntakeSummary describes both r's GitHub issues switch and global Jira
// routing for the General & Sources tab.
func (r RepoState) IntakeSummary(jiraActive bool) string {
	switch {
	case r.Tickets && jiraActive:
		return "Taking GitHub issues from this repo. Jira is enabled globally and routes matching tickets here."
	case r.Tickets:
		return "Taking GitHub issues from this repo. Global Jira intake is currently off."
	case jiraActive:
		return "GitHub issues are off for this repo. Jira is enabled globally and routes matching tickets here."
	default:
		return "GitHub issues are off for this repo, and global Jira intake is off."
	}
}

// ReviewLabel returns the at-a-glance code review provider pill text for r.
func (r RepoState) ReviewLabel() string {
	switch r.EffectiveReviewProvider() {
	case "agy":
		return "Review: AGY"
	case "off":
		return "Review: Off (drafts)"
	default:
		return "Review: CodeRabbit"
	}
}

// ReviewClass returns the tag tone class ("ok", "brand", or "warn") for r's
// code review provider pill.
func (r RepoState) ReviewClass() string {
	switch r.EffectiveReviewProvider() {
	case "agy":
		return "brand"
	case "off":
		return "warn"
	default:
		if r.CodeRabbitDeepOff {
			return "warn"
		}
		return "ok"
	}
}

// CodeRabbitLabel returns the at-a-glance CodeRabbit status pill text for r.
func (r RepoState) CodeRabbitLabel() string {
	if r.EffectiveReviewProvider() == "agy" {
		return "Review: Adversarial AGY"
	}
	if r.CodeRabbitOff || r.EffectiveReviewProvider() == "off" {
		if r.CodeRabbitOff && r.CodeRabbitVerify {
			return "CodeRabbit: Verify only (drafts)"
		}
		return "CodeRabbit: Off (drafts)"
	}
	if r.CodeRabbitDeepOff {
		if r.CodeRabbitVerify {
			return "CodeRabbit: Standard + Verify"
		}
		return "CodeRabbit: Standard"
	}
	if r.CodeRabbitVerify {
		return "CodeRabbit: Deep + Verify"
	}
	return "CodeRabbit: Deep"
}

// CodeRabbitClass returns the tag tone class ("ok", "brand", or "warn") for r's
// CodeRabbit status pill.
func (r RepoState) CodeRabbitClass() string {
	if r.EffectiveReviewProvider() == "agy" {
		return "brand"
	}
	if r.CodeRabbitOff || r.EffectiveReviewProvider() == "off" || r.CodeRabbitDeepOff {
		return "warn"
	}
	return "ok"
}

// MatchesAccount reports whether r matches the selected account dropdown value
// ("" for all accounts, AccountFilterNeeds for unbound/ambiguous repos, or an
// account ID).
func (r RepoState) MatchesAccount(account string) bool {
	switch strings.TrimSpace(account) {
	case "":
		return true
	case AccountFilterNeeds:
		return r.NeedsAccount()
	default:
		return r.Account == strings.TrimSpace(account)
	}
}

// Matches reports whether r belongs in view ("setup", "starred", or "all"),
// matches account, and matches q by name, OWNER/REPO, clone URL, or account.
func (r RepoState) Matches(view, account, q string) bool {
	if !r.MatchesAccount(account) {
		return false
	}
	switch view {
	case "starred":
		if !r.Starred {
			return false
		}
	case "all":
	default:
		if !r.SetUp() && strings.TrimSpace(account) != AccountFilterNeeds {
			return false
		}
	}
	q = strings.ToLower(strings.TrimSpace(q))
	if q != "" && !strings.Contains(r.SearchText(), q) {
		return false
	}
	return true
}

// RepoItem wraps a RepoState with its canonical config index and initial
// visibility in the active view, account filter, and search query.
type RepoItem struct {
	RepoState
	Order int
	Shown bool
}

// SetUpRepos counts the repositories that are set up.
func (s SetupState) SetUpRepos() int {
	n := 0
	for _, r := range s.Repos {
		if r.SetUp() {
			n++
		}
	}
	return n
}

// StarredRepos counts the repositories the owner has starred.
func (s SetupState) StarredRepos() int {
	n := 0
	for _, r := range s.Repos {
		if r.Starred {
			n++
		}
	}
	return n
}

// NeedsAccountRepos counts the repositories that are unbound or ambiguous.
func (s SetupState) NeedsAccountRepos() int {
	n := 0
	for _, r := range s.Repos {
		if r.NeedsAccount() {
			n++
		}
	}
	return n
}

// OrderedRepos returns every repository in s.Repos ordered starred first,
// preserving each repository's canonical config index and whether it matches
// view, account, and q.
func (s SetupState) OrderedRepos(view, account, q string) []RepoItem {
	var starred, rest []RepoItem
	for i, r := range s.Repos {
		it := RepoItem{RepoState: r, Order: i, Shown: r.Matches(view, account, q)}
		if r.Starred {
			starred = append(starred, it)
		} else {
			rest = append(rest, it)
		}
	}
	return append(starred, rest...)
}

// ListedRepos are the repos matching view ("setup", "starred", or "all"),
// account, and q, starred first.
func (s SetupState) ListedRepos(view, account, q string) []RepoState {
	var out []RepoState
	for _, it := range s.OrderedRepos(view, account, q) {
		if it.Shown {
			out = append(out, it.RepoState)
		}
	}
	return out
}

// RepoForm is what the owner enters to update a repository's settings.
type RepoForm struct {
	Repo, Account, Base, Model    string
	AccountSet                    bool // true when the form explicitly submitted an account field
	MaxCheckFixes, MinorThreshold string
	MaxTokens, MaxDuration        string
	SpendTokens, SpendReviews     string
}

// AgentModelState is how the model agy runs each ticket on is chosen, from
// the orchestrator config.
type AgentModelState struct {
	Default         string // the default; empty for Builtin
	Route           string // the route model; empty falls back to Default or BuiltinRoute
	Triage          string // the triage model; empty falls back to Plan, the repo's model, Default, or BuiltinTriage
	Plan            string // the plan model; empty falls back to the repo's model, Default, or BuiltinPlan
	Review          string // the adversarial review model; empty falls back to BuiltinReview
	Hydrator        string // the hydrator model; empty falls back to BuiltinHydrator
	Verify          string // the UI verifier model; empty falls back to Default or BuiltinVerify
	Builtin         string // the built-in implementation default's name
	BuiltinRoute    string // the built-in routing default's name
	BuiltinTriage   string // the built-in triage default's name
	BuiltinPlan     string // the built-in planning default's name
	BuiltinReview   string // the built-in adversarial review default's name
	BuiltinHydrator string // the built-in hydrator default's name
	BuiltinVerify   string // the built-in UI verifier default's name
	Rules           string // one rule a line, as the form takes them
}

// AgentModelForm is what the owner enters for it: the default, route, triage,
// plan, review, hydrator, and UI verifier models, and the rules, one a line,
// in place of those there.
type AgentModelForm struct {
	Default, Route, Triage, Plan, Review, Hydrator, Verify, Rules string
}

// HydratorState holds ticket context hydrator limits and MCP summary shown on the setup page.
type HydratorState struct {
	MaxFileMB      string
	MaxTotalMB     string
	MaxFiles       string
	MaxTokens      string
	DefaultFileMB  int
	DefaultTotalMB int
	DefaultFiles   int
	DefaultTokens  int64
	MCP            HydratorMCPState
}

// HydratorMCPState holds discovered MCP servers, tools, and enabled counts for Setup's Hydrator section.
type HydratorMCPState struct {
	Synced          bool
	SyncedAt        time.Time
	EnabledCount    int
	TotalTools      int
	StandaloneCount int
	PluginCount     int
	StaleCacheDirs  int
	Warnings        []string
	Problem         string
	Servers         []HydratorMCPServer
	UnlistedEnabled []HydratorMCPTool
}

// HydratorMCPForm is what the owner submits to POST /<key>/api/setup/hydrator/mcp.
type HydratorMCPForm struct {
	Tools []string
}

// HydratorMCPServer describes one discovered standalone or plugin-bundled MCP server in Setup's Hydrator section.
type HydratorMCPServer struct {
	Name              string
	Source            string
	Plugin            string
	Transport         string
	Status            string
	Badge             string
	Cached            bool
	NeedsAttention    bool
	AttentionLabel    string
	EnabledCount      int
	TotalCount        int
	ReadTools         []HydratorMCPTool
	WriteTools        []HydratorMCPTool
	WriteEnabledCount int
}

// HydratorMCPTool describes one toggleable exact server/tool switch in Setup's Hydrator section.
type HydratorMCPTool struct {
	ID           string
	Spec         string
	Server       string
	Name         string
	Description  string
	ReadOnlyHint bool
	Enabled      bool
}

// HydratorForm is what the owner submits to configure context hydrator limits.
type HydratorForm struct {
	MaxFileMB  string
	MaxTotalMB string
	MaxFiles   string
	MaxTokens  string
}

// AgyModel is a model agy can run: its ID, which a rule or a pick names,
// and its label.
type AgyModel struct {
	ID, Label string
}

// AgyState is how agy's settings stand with the rules it needs.
type AgyState struct {
	Settings string   // agy's settings file
	Missing  []string // the rules it needs that the file lacks
	Problem  string   // what keeps the file from being read, if anything
}

// AccountForm is what the owner enters to add or update a GitHub account.
type AccountForm struct {
	ID             string
	AuthMode       string
	ClientID       string
	Owner          string
	CommitAuthor   string
	API            string
	Web            string
	ReviewBotsMode string // inherit, none, or custom
	ReviewBots     string
	MaxRounds      string
	CapLabel       string
	Token          string // optional initial PAT when adding a token-mode account; never echoed
}

// DefaultsForm is what the owner enters for shared github-app.json PR defaults.
type DefaultsForm struct {
	ReviewBots string
	MaxRounds  string
	CapLabel   string
}

// FileView is a config file as the page edits it.
type FileView struct {
	Kind, Name string // as File takes them
	Title      string // such as "The orchestrator config"
	Path       string
	Content    string
}

// LoginState is a GitHub login in progress, or done, for one account.
type LoginState struct {
	AccountID string
	Owner     string
	Status    string // none, waiting, done or failed
	Code      string // what the owner enters on GitHub
	URL       string // where they enter it
	Expires   time.Time
	Login     string // whose login it became
	Problem   string
}

// JiraForm is what the owner enters for Jira. CloudID is for an API token
// with scopes, which Jira takes through Atlassian's gateway alone.
type JiraForm struct {
	Site, Email, Token, Projects, AddProjects, RemoveProject, CloudID string
	Preview                                                           bool
	PreviewID                                                         string
}

// Check is one of doctor's results.
type Check struct {
	Status, Name, Detail, Fix string
}
