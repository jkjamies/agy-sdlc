package page

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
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
	// StartLogin starts a GitHub login through the device flow, in place of
	// one already started.
	StartLogin func(ctx context.Context) error
	// Login is how the login started last stands.
	Login func() LoginState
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
	// CodeRabbit turns the CodeRabbit CLI review of repo's changes on, or
	// off, when they go up unreviewed, as drafts for the owner.
	CodeRabbit func(repo string, on bool) (string, error)
	// Star stars or unstars a repo, which keeps it at the top and in sight.
	Star func(repo string, on bool) (string, error)
	// Repo saves a repository's base branch, model, iteration and spend overrides.
	Repo func(f RepoForm) (string, error)
	// Infer inspects a repository's root files on GitHub and replaces its
	// setup and checks in the orchestrator config.
	Infer func(ctx context.Context, repo string) (string, error)
	// AgentModel sets how the model agy runs each ticket on is chosen.
	AgentModel func(f AgentModelForm) (string, error)
	// Hydrator saves ticket context hydrator attachment limits.
	Hydrator func(f HydratorForm) (string, error)
	// HydratorMCP saves opt-in exact MCP tool allowlists for context hydration.
	HydratorMCP func(tools []string) (string, error)
	// HydratorMCPSync discovers standalone and plugin MCP tools and refreshes the local catalog cache.
	HydratorMCPSync func(ctx context.Context) (string, error)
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
	// App changes the App config's client ID, owner, commit author and max rounds.
	App func(ctx context.Context, f AppForm) (string, error)
	// File is a config file to edit: app or orchestrator.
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
}

// SetupState is how setup stands.
type SetupState struct {
	GitHub        GitHubState
	Jira          JiraState
	Teams         TeamsState
	Repos         []RepoState
	Agent         AgentModelState
	Hydrator      HydratorState
	Schedules     []ScheduleState
	ScheduleDraft ScheduleForm
	Agy           AgyState
	Problem       string // what keeps the configs from being read, if anything
	Notify        bool   // notifications are on
	Restart       bool   // the page can restart the orchestrator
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
	When    string // such as "once", "daily at 09:00", "weekly on Mon at 09:00"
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

// GitHubState is the owner's login, and the App config.
type GitHubState struct {
	AuthMode     string // app or token, from the App config
	Login        string // whose it is; empty when there is none
	Owner        string // whom the App config names as the owner
	ClientID     string // the App's, from the App config
	CommitAuthor string // bot or owner, from the App config
	MaxRounds    int    // autonomous PR fix rounds since the owner's last review
	NotOwner     bool   // the login is someone else's, without regard to case
	Renews       time.Time
	Lasts        time.Time
	Problem      string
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
	Name, CloneURL, Base string
	Model                string
	Limits               string   // active check-fix, review and minor-threshold summary
	MaxCheckFixes        string   // configured max_check_fixes override (empty when default)
	MaxReviews           string   // configured budget.max_reviews override (empty when default)
	MinorThreshold       string   // configured budget.minor_threshold override (empty when default)
	MaxTokens            string   // configured budget.max_tokens override (empty when default)
	MaxDuration          string   // configured budget.max_duration override (empty when default)
	SpendTokens          string   // configured spend.max_tokens override (empty when default)
	SpendReviews         string   // configured spend.max_reviews override (empty when default)
	Checks               []string // each as name: command
	Reviewers            []string
	IgnoreChecks         []string // the checks of its pull requests that a draft doesn't wait for
	Tickets              bool     // its GitHub issues are tickets, new ones too
	Sandboxed            bool     // its setup and checks run in the Seatbelt sandbox
	CodeRabbitOff        bool     // its changes get no CodeRabbit CLI review, and go up as drafts for the owner
	CustomBase           bool     // its base branch was explicitly saved by the owner
	Configured           bool     // it has owner settings beyond what RepoState's own fields list
	Starred              bool     // the owner keeps it at the top
	Problem              string
}

// BaseSetUp reports whether the repository has checks, settings or a problem
// independent of its Starred, Tickets and CodeRabbitOff switches.
func (r RepoState) BaseSetUp() bool {
	return r.Configured || r.CustomBase || len(r.Checks) > 0 || r.Model != "" || len(r.Reviewers) > 0 ||
		len(r.IgnoreChecks) > 0 || r.Sandboxed || r.Problem != ""
}

// OtherSetUp reports whether the repository is set up aside from being
// starred: it takes GitHub issues, has checks or a setting of the owner's,
// or has a problem to show.
func (r RepoState) OtherSetUp() bool {
	return r.Tickets || r.CodeRabbitOff || r.BaseSetUp()
}

// SetUp reports whether the owner has set the repository up: it is starred,
// takes GitHub issues, has checks or a setting of the owner's, or has a
// problem to show. The rest are what a sync found, and the page hides them
// unless asked.
func (r RepoState) SetUp() bool {
	return r.Starred || r.OtherSetUp()
}

// SearchText returns the lower-cased repo name and clone URL for client-side
// and server-side substring matching.
func (r RepoState) SearchText() string {
	return strings.ToLower(r.Name + " " + r.CloneURL)
}

// Matches reports whether r belongs in view ("setup", "starred", or "all")
// and matches q by name or clone URL.
func (r RepoState) Matches(view, q string) bool {
	switch view {
	case "starred":
		if !r.Starred {
			return false
		}
	case "all":
	default:
		if !r.SetUp() {
			return false
		}
	}
	q = strings.ToLower(strings.TrimSpace(q))
	if q != "" && !strings.Contains(strings.ToLower(r.Name), q) && !strings.Contains(strings.ToLower(r.CloneURL), q) {
		return false
	}
	return true
}

// RepoItem wraps a RepoState with its canonical config index and initial
// visibility in the active view and search query.
type RepoItem struct {
	RepoState
	Order int
	Shown bool
}

// HiddenRepos counts the repositories that aren't set up.
func (s SetupState) HiddenRepos() int {
	return len(s.Repos) - s.SetUpRepos()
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

// OrderedRepos returns every repository in s.Repos ordered starred first,
// preserving each repository's canonical config index and whether it matches
// view and q.
func (s SetupState) OrderedRepos(view, q string) []RepoItem {
	var starred, rest []RepoItem
	for i, r := range s.Repos {
		it := RepoItem{RepoState: r, Order: i, Shown: r.Matches(view, q)}
		if r.Starred {
			starred = append(starred, it)
		} else {
			rest = append(rest, it)
		}
	}
	return append(starred, rest...)
}

// ListedRepos are the repos matching view ("setup", "starred", or "all") and
// q by name or clone URL, starred first.
func (s SetupState) ListedRepos(view, q string) []RepoState {
	var out []RepoState
	for _, it := range s.OrderedRepos(view, q) {
		if it.Shown {
			out = append(out, it.RepoState)
		}
	}
	return out
}

// repoView normalizes the repo filter parameter to "setup", "starred", or
// "all".
func repoView(raw string) string {
	switch strings.TrimSpace(raw) {
	case "all":
		return "all"
	case "starred":
		return "starred"
	default:
		return "setup"
	}
}

// maxQuery bounds the repo search, which the page's link carries.
const maxQuery = 100

// repoQuery is the repo search r asks for, trimmed and bounded.
func repoQuery(r *http.Request) string {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if len(q) > maxQuery {
		q = strings.ToValidUTF8(q[:maxQuery], "")
	}
	return q
}

// RepoForm is what the owner enters to update a repository's settings.
type RepoForm struct {
	Repo, Base, Model                         string
	MaxCheckFixes, MaxReviews, MinorThreshold string
	MaxTokens, MaxDuration                    string
	SpendTokens, SpendReviews                 string
}

// AgentModelState is how the model agy runs each ticket on is chosen, from
// the orchestrator config.
type AgentModelState struct {
	Default         string // the default; empty for Builtin
	Plan            string // the plan model; empty falls back to the repo's model, Default, or BuiltinPlan
	Hydrator        string // the hydrator model; empty falls back to BuiltinHydrator
	Builtin         string // the built-in implementation default's name
	BuiltinPlan     string // the built-in planning/triage default's name
	BuiltinHydrator string // the built-in hydrator default's name
	Rules           string // one rule a line, as the form takes them
}

// AgentModelForm is what the owner enters for it: the default, the plan
// model, the hydrator model, and the rules, one a line, in place of those there.
type AgentModelForm struct {
	Default, Plan, Hydrator, Rules string
}

// HydratorState holds ticket context hydrator attachment limits and MCP summary shown on the setup page.
type HydratorState struct {
	MaxFileMB      string
	MaxTotalMB     string
	MaxFiles       string
	DefaultFileMB  int
	DefaultTotalMB int
	DefaultFiles   int
	MCP            HydratorMCPState
}

// HydratorMCPState holds discovered MCP servers, tools, and enabled counts for /setup/hydrator/mcp.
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

// HydratorMCPServer describes one discovered standalone or plugin-bundled MCP server on /setup/hydrator/mcp.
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

// HydratorMCPTool describes one toggleable exact server/tool switch on /setup/hydrator/mcp.
type HydratorMCPTool struct {
	ID           string
	Spec         string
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
}

func (f HydratorForm) applyTo(st *HydratorState) {
	st.MaxFileMB = f.MaxFileMB
	st.MaxTotalMB = f.MaxTotalMB
	st.MaxFiles = f.MaxFiles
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

// AppForm is what the owner enters for the App config. Form names which of
// the GitHub panel's forms posted it.
type AppForm struct {
	Form, AuthMode, ClientID, Owner, CommitAuthor, MaxRounds, Token string
}

// The GitHub panel's forms: the mode switch, the token form, and the App's
// settings.
const (
	FormMode  = "mode"
	FormToken = "token"
	FormApp   = "app"
)

// applyTo shows in st what f posted, but the token, for setup to show
// again after a refusal.
func (f AppForm) applyTo(st *GitHubState) {
	if f.Form != FormMode && (f.AuthMode == "app" || f.AuthMode == "token") {
		st.AuthMode = f.AuthMode
	}
	if f.Form == FormApp && len(secretscan.Found(f.ClientID)) == 0 {
		st.ClientID = f.ClientID
	}
	if f.Form != FormMode && len(secretscan.Found(f.Owner)) == 0 {
		st.Owner = f.Owner
	}
	if f.Form != FormMode && (f.CommitAuthor == "bot" || f.CommitAuthor == "owner") {
		st.CommitAuthor = f.CommitAuthor
	}
}

// FileView is a config file as the page edits it.
type FileView struct {
	Kind, Name string // as File takes them
	Title      string // such as "The orchestrator config"
	Path       string
	Content    string
}

// LoginState is a GitHub login in progress, or done.
type LoginState struct {
	Status  string // none, waiting, done or failed
	Code    string // what the owner enters on GitHub
	URL     string // where they enter it
	Expires time.Time
	Login   string // whose login it became
	Problem string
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

// maxSetupForm bounds a setup form, but an edited file: Jira's, with its
// token and projects, is the biggest. maxEditForm bounds an edited file.
const (
	maxSetupForm = 16 << 10
	maxEditForm  = 256 << 10
)

// setupRoute answers the setup page's paths, after the guards. It reports
// whether the path was one of them.
func (p *Page) setupRoute(w http.ResponseWriter, r *http.Request, rest string) bool {
	s := p.Setup
	if s == nil || (rest != "setup" && !strings.HasPrefix(rest, "setup/")) {
		return false
	}
	get := r.Method == http.MethodGet || r.Method == http.MethodHead
	post := r.Method == http.MethodPost
	switch {
	case rest == "setup" && get:
		p.render(w, http.StatusOK, "setup", map[string]any{"Key": p.Key, "Now": p.now(), "S": s.State(), "Said": said(r), "RepoView": repoView(r.URL.Query().Get("repos")), "Query": repoQuery(r)})
	case rest == "setup/login" && get:
		p.render(w, http.StatusOK, "login", map[string]any{"Key": p.Key, "Now": p.now(), "L": s.Login()})
	case rest == "setup/edit" && get:
		q := r.URL.Query()
		f, err := s.File(q.Get("kind"), q.Get("name"))
		if err != nil {
			p.render(w, http.StatusConflict, "setup", map[string]any{"Key": p.Key, "Now": p.now(), "S": s.State(), "Said": err.Error(), "Bad": true, "RepoView": "setup", "Query": ""})
			return true
		}
		p.render(w, http.StatusOK, "edit", map[string]any{"Key": p.Key, "F": f})
	case rest == "setup/models" && get:
		p.longer(w)
		models, err := s.AgyModels(r.Context())
		data := map[string]any{"Key": p.Key, "Models": models}
		if err != nil {
			data["Problem"] = err.Error()
		}
		p.render(w, http.StatusOK, "models", data)
	case rest == "setup/hydrator/mcp" && get:
		p.render(w, http.StatusOK, "hydrator-mcp", map[string]any{"Key": p.Key, "Now": p.now(), "S": s.State(), "Said": said(r)})
	case rest == "setup/schedule" && get:
		st := s.State()
		editing := false
		if id := strings.TrimSpace(r.URL.Query().Get("id")); id != "" {
			for _, sc := range st.Schedules {
				if sc.ID == id {
					st.ScheduleDraft = ScheduleForm{
						ID: sc.ID, Repo: sc.Repo, Title: sc.Title, Prompt: sc.Prompt,
						Cadence: sc.Cadence, Day: sc.Day, At: sc.At, PR: sc.PR,
					}
					editing = true
					break
				}
			}
		}
		p.render(w, http.StatusOK, "schedule", map[string]any{"Key": p.Key, "S": st, "Editing": editing})
	case post:
		p.setupAction(w, r, strings.TrimPrefix(rest, "setup/"))
	case slices.Contains(setupActions, strings.TrimPrefix(rest, "setup/")):
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "an action is a POST from the page", http.StatusMethodNotAllowed)
	default:
		http.NotFound(w, r)
	}
	return true
}

// setupActions are the setup page's actions, each a POST.
var setupActions = []string{"login", "jira", "jira-on", "teams", "teams-on", "tickets", "coderabbit", "star", "repo", "infer", "agent-model", "hydrator", "hydrator/mcp", "hydrator/mcp/sync", "schedule", "schedule-on", "schedule-run", "schedule-remove", "app", "edit", "agy", "notify", "notify-on", "doctor", "restart", "stop"}

// longer gives an answer that asks the network, which can be slow just
// when setup is needed, the time Setup.Wait allows, past the server's own
// limit on writing.
func (p *Page) longer(w http.ResponseWriter) {
	if p.Setup.Wait > 0 {
		_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(p.Setup.Wait))
	}
}

func (p *Page) setupAction(w http.ResponseWriter, r *http.Request, action string) {
	if !p.fromPage(r) {
		http.Error(w, "an action must come from the page itself", http.StatusForbidden)
		return
	}
	limit := int64(maxSetupForm)
	if action == "edit" || action == "schedule" || action == "hydrator/mcp" {
		limit = maxEditForm
	}
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "the action's form can't be read", http.StatusBadRequest)
		return
	}
	s, f := p.Setup, r.PostForm
	var said string
	var err error
	switch action {
	case "login":
		p.longer(w)
		if err = s.StartLogin(r.Context()); err == nil {
			http.Redirect(w, r, "/"+p.Key+"/setup/login", http.StatusSeeOther)
			return
		}
	case "jira":
		p.longer(w)
		projects := strings.Join(f["projects"], "\n")
		previewID := strings.TrimSpace(f.Get("preview"))
		form := JiraForm{
			Site:          f.Get("site"),
			Email:         f.Get("email"),
			Token:         f.Get("token"),
			Projects:      projects,
			AddProjects:   f.Get("add_project"),
			RemoveProject: strings.TrimSpace(f.Get("remove_project")),
			CloudID:       f.Get("cloud_id"),
			Preview:       previewID != "" || (strings.TrimSpace(f.Get("remove_project")) != "" && f.Get("do") == "test"),
			PreviewID:     previewID,
		}
		save := f.Get("do") == "save" || (form.RemoveProject != "" && !form.Preview)
		if !save && (form.PreviewID == "" || form.PreviewID == "1") {
			form.PreviewID = newPreviewID()
		}
		said, err = s.Jira(r.Context(), form, save)
		if err != nil || !save {
			// A test, or a refusal, keeps what was typed, but the token, and
			// a cloud ID only if it is one: a token pasted into that box by
			// mistake would otherwise come back in the page.
			st := s.State()
			hasReqPreview := false
			if s.JiraPreview != nil && form.PreviewID != "" && form.PreviewID != "1" {
				if disc, man, ok := s.JiraPreview(form.PreviewID, form.Site); ok {
					st.Jira.Discovered, st.Jira.Manual = disc, man
					st.Jira.PreviewID = form.PreviewID
					hasReqPreview = true
				}
			}
			if st.Jira.PreviewID == "" && form.PreviewID != "" && (err == nil || form.Preview) {
				st.Jira.PreviewID = form.PreviewID
			}
			if form.RemoveProject == "" {
				if err != nil && !hasReqPreview && !strings.EqualFold(strings.TrimRight(strings.TrimSpace(form.Site), "/"), strings.TrimRight(strings.TrimSpace(st.Jira.Site), "/")) {
					st.Jira.Discovered, st.Jira.Manual = nil, nil
				}
				st.Jira.Site, st.Jira.Email, st.Jira.Projects, st.Jira.AddProjects, st.Jira.CloudID = form.Site, form.Email, form.Projects, form.AddProjects, ""
				if err == nil || form.Preview {
					st.Jira.Preview = true
				}
				if err == nil {
					st.Jira.AddProjects = ""
					if strings.TrimSpace(form.AddProjects) != "" {
						st.Jira.Projects = strings.TrimSpace(form.Projects + "\n" + form.AddProjects)
					}
				}
				if tickets.CloudID.MatchString(strings.ToLower(strings.TrimSpace(form.CloudID))) {
					st.Jira.CloudID = form.CloudID
				}
			} else if !save {
				st.Jira.Preview = true
				proj, addProj := form.Projects, form.AddProjects
				if err == nil {
					proj = removeProjectKey(proj, form.RemoveProject, "\n")
					addProj = removeProjectKey(addProj, form.RemoveProject, ", ")
				}
				st.Jira.Site, st.Jira.Email, st.Jira.Projects, st.Jira.AddProjects, st.Jira.CloudID = form.Site, form.Email, proj, addProj, ""
				if tickets.CloudID.MatchString(strings.ToLower(strings.TrimSpace(form.CloudID))) {
					st.Jira.CloudID = form.CloudID
				}
			}
			code := http.StatusOK
			if err != nil {
				said, code = err.Error(), http.StatusConflict
			}
			p.render(w, code, "setup", map[string]any{"Key": p.Key, "Now": p.now(), "S": st, "Said": said, "Bad": err != nil, "RepoView": "setup", "Query": ""})
			return
		}
	case "jira-on":
		said, err = s.JiraOn(f.Get("on") == "1")
	case "teams":
		save := f.Get("do") == "save"
		if said, err = s.Teams(r.Context(), f.Get("webhook_url"), save); err == nil && !save {
			p.render(w, http.StatusOK, "setup", map[string]any{"Key": p.Key, "Now": p.now(), "S": s.State(), "Said": said, "RepoView": "setup", "Query": ""})
			return
		}
	case "teams-on":
		said, err = s.TeamsOn(f.Get("on") == "1")
	case "tickets":
		p.longer(w)
		said, err = s.Tickets(f.Get("repo"), f.Get("on") == "1")
		if fetchDone(w, r, err) {
			return
		}
	case "coderabbit":
		p.longer(w)
		said, err = s.CodeRabbit(f.Get("repo"), f.Get("on") == "1")
		if fetchDone(w, r, err) {
			return
		}
	case "star":
		if s.Star == nil {
			http.NotFound(w, r)
			return
		}
		said, err = s.Star(f.Get("repo"), f.Get("on") == "1")
		if fetchDone(w, r, err) {
			return
		}
	case "repo":
		if s.Repo == nil {
			err = errors.New("repository settings aren't available")
			break
		}
		p.longer(w)
		form := RepoForm{
			Repo:           strings.TrimSpace(f.Get("repo")),
			Base:           strings.TrimSpace(f.Get("base")),
			Model:          strings.TrimSpace(f.Get("model")),
			MaxCheckFixes:  strings.TrimSpace(f.Get("max_check_fixes")),
			MaxReviews:     strings.TrimSpace(f.Get("max_reviews")),
			MinorThreshold: strings.TrimSpace(f.Get("minor_threshold")),
			MaxTokens:      strings.TrimSpace(f.Get("max_tokens")),
			MaxDuration:    strings.TrimSpace(f.Get("max_duration")),
			SpendTokens:    strings.TrimSpace(f.Get("spend_tokens")),
			SpendReviews:   strings.TrimSpace(f.Get("spend_reviews")),
		}
		said, err = s.Repo(form)
	case "infer":
		if s.Infer == nil {
			err = errors.New("toolchain inference isn't available")
			break
		}
		p.longer(w)
		said, err = s.Infer(r.Context(), strings.TrimSpace(f.Get("repo")))
	case "agent-model":
		form := AgentModelForm{Default: f.Get("default"), Plan: f.Get("plan"), Hydrator: f.Get("hydrator"), Rules: strings.ReplaceAll(f.Get("rules"), "\r\n", "\n")}
		if said, err = s.AgentModel(form); err != nil {
			// A refusal keeps what was typed, to fix: one rule wrong
			// shouldn't cost the rest, unless a field matched a credential rule.
			st := s.State()
			keepSafe(&st.Agent.Default, form.Default)
			keepSafe(&st.Agent.Plan, form.Plan)
			keepSafe(&st.Agent.Hydrator, form.Hydrator)
			keepSafe(&st.Agent.Rules, form.Rules)
			p.render(w, http.StatusConflict, "setup", map[string]any{"Key": p.Key, "Now": p.now(), "S": st, "Said": err.Error(), "Bad": true, "RepoView": "setup", "Query": ""})
			return
		}
	case "hydrator":
		if s.Hydrator == nil {
			http.NotFound(w, r)
			return
		}
		form := HydratorForm{
			MaxFileMB:  strings.TrimSpace(f.Get("max_file_mb")),
			MaxTotalMB: strings.TrimSpace(f.Get("max_total_mb")),
			MaxFiles:   strings.TrimSpace(f.Get("max_files")),
		}
		if said, err = s.Hydrator(form); err != nil {
			st := s.State()
			form.applyTo(&st.Hydrator)
			p.render(w, http.StatusConflict, "setup", map[string]any{"Key": p.Key, "Now": p.now(), "S": st, "Said": err.Error(), "Bad": true, "RepoView": "setup", "Query": ""})
			return
		}
	case "hydrator/mcp":
		if s.HydratorMCP == nil {
			http.NotFound(w, r)
			return
		}
		if said, err = s.HydratorMCP(f["tool"]); err != nil {
			st := s.State()
			applyHydratorMCPSelections(&st.Hydrator.MCP, f["tool"])
			p.render(w, http.StatusConflict, "hydrator-mcp", map[string]any{"Key": p.Key, "Now": p.now(), "S": st, "Said": err.Error(), "Bad": true})
			return
		}
		p.done(w, r, "setup/hydrator/mcp", said)
		return
	case "hydrator/mcp/sync":
		if s.HydratorMCPSync == nil {
			http.NotFound(w, r)
			return
		}
		p.longer(w)
		if said, err = s.HydratorMCPSync(r.Context()); err != nil {
			p.render(w, http.StatusConflict, "hydrator-mcp", map[string]any{"Key": p.Key, "Now": p.now(), "S": s.State(), "Said": err.Error(), "Bad": true})
			return
		}
		p.done(w, r, "setup/hydrator/mcp", said)
		return
	case "schedule":
		form := ScheduleForm{
			ID:      strings.TrimSpace(f.Get("id")),
			Repo:    strings.TrimSpace(f.Get("repo")),
			Title:   strings.TrimSpace(f.Get("title")),
			Prompt:  strings.ReplaceAll(f.Get("prompt"), "\r\n", "\n"),
			Cadence: strings.TrimSpace(f.Get("cadence")),
			Day:     strings.TrimSpace(f.Get("day")),
			At:      strings.TrimSpace(f.Get("at")),
			PR:      f.Get("pr") == "1" || f.Get("pr") == "on" || f.Get("pr") == "true",
		}
		if said, err = s.ScheduleSet(form); err != nil {
			st := s.State()
			if len(secretscan.Found(form.Prompt)) > 0 {
				form.Prompt = ""
			}
			st.ScheduleDraft = form
			p.render(w, http.StatusConflict, "schedule", map[string]any{"Key": p.Key, "S": st, "Said": err.Error(), "Bad": true})
			return
		}
	case "schedule-on":
		said, err = s.ScheduleOn(strings.TrimSpace(f.Get("id")), f.Get("on") == "1")
		if fetchDone(w, r, err) {
			return
		}
	case "schedule-run":
		said, err = s.ScheduleRun(r.Context(), strings.TrimSpace(f.Get("id")))
	case "schedule-remove":
		said, err = s.ScheduleRemove(strings.TrimSpace(f.Get("id")))
	case "app":
		p.longer(w)
		form := AppForm{Form: f.Get("form"), AuthMode: f.Get("auth_mode"), ClientID: f.Get("client_id"), Owner: f.Get("owner"), CommitAuthor: f.Get("commit_author"), MaxRounds: f.Get("max_rounds"), Token: f.Get("token")}
		if said, err = s.App(r.Context(), form); err != nil {
			st := s.State()
			form.applyTo(&st.GitHub)
			p.render(w, http.StatusConflict, "setup", map[string]any{"Key": p.Key, "Now": p.now(), "S": st, "Said": err.Error(), "Bad": true, "RepoView": "setup", "Query": ""})
			return
		}
	case "edit":
		// A browser posts a textarea's lines with CRLF; the file keeps LF,
		// as the CLI writes it.
		kind, name, content := f.Get("kind"), f.Get("name"), strings.ReplaceAll(f.Get("content"), "\r\n", "\n")
		if said, err = s.SaveFile(kind, name, content); err != nil {
			// The edit comes back as it was typed, to fix.
			view, ferr := s.File(kind, name)
			if ferr != nil {
				break
			}
			view.Content = content
			p.render(w, http.StatusConflict, "edit", map[string]any{"Key": p.Key, "F": view, "Said": err.Error(), "Bad": true})
			return
		}
	case "agy":
		said, err = s.AgyRules()
	case "notify":
		said, err = s.Notify(r.Context())
	case "notify-on":
		said, err = s.NotifyOn(f.Get("on") == "1")
	case "doctor":
		p.longer(w)
		p.render(w, http.StatusOK, "doctor", map[string]any{"Key": p.Key, "Checks": s.Doctor(r.Context())})
		return
	case "restart":
		if s.Restart == nil {
			http.Error(w, "nothing here would start the orchestrator again; run agy-orchestrator start", http.StatusConflict)
			return
		}
		if said, err = s.Restart(); err == nil {
			// The page goes with the orchestrator, and comes back at a new
			// link, so this answer leads nowhere.
			p.render(w, http.StatusOK, "result", map[string]any{"Key": p.Key, "Said": said, "OK": true, "Final": true})
			return
		}
	case "stop":
		if said, err = s.Stop(); err == nil {
			// The page goes with the orchestrator, so this answer leads
			// nowhere either.
			p.render(w, http.StatusOK, "result", map[string]any{"Key": p.Key, "Said": said, "OK": true, "Final": true})
			return
		}
	default:
		http.NotFound(w, r)
		return
	}
	if err != nil {
		// A refusal shows on setup itself, where the action was, as an
		// answer does.
		q := strings.TrimSpace(f.Get("q"))
		if len(q) > maxQuery {
			q = strings.ToValidUTF8(q[:maxQuery], "")
		}
		p.render(w, http.StatusConflict, "setup", map[string]any{"Key": p.Key, "Now": p.now(), "S": s.State(), "Said": err.Error(), "Bad": true, "RepoView": repoView(f.Get("repos")), "Query": q})
		return
	}
	back, keep := "setup", url.Values{}
	if rv := repoView(f.Get("repos")); rv != "setup" {
		keep.Set("repos", rv)
	}
	if q := strings.TrimSpace(f.Get("q")); q != "" && len(q) <= maxQuery {
		keep.Set("q", q)
	}
	if len(keep) > 0 {
		back += "?" + keep.Encode()
	}
	p.done(w, r, back, said)
}

func fetchDone(w http.ResponseWriter, r *http.Request, err error) bool {
	if r.Header.Get("X-Requested-With") != "fetch" {
		return false
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return true
	}
	w.WriteHeader(http.StatusNoContent)
	return true
}

func newPreviewID() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return "p_" + hex.EncodeToString(b[:])
}

func keepSafe(dst *string, submitted string) {
	if len(secretscan.Found(submitted)) == 0 {
		*dst = submitted
	}
}

func applyHydratorMCPSelections(mcp *HydratorMCPState, submitted []string) {
	sel := make(map[string]bool, len(submitted))
	for _, raw := range submitted {
		spec := strings.TrimSpace(raw)
		if spec == "" || len(secretscan.Found(spec)) > 0 {
			continue
		}
		sel[spec] = true
	}
	totalEnabled := 0
	for i := range mcp.Servers {
		srv := &mcp.Servers[i]
		srvEnabled := 0
		for j := range srv.ReadTools {
			on := sel[srv.ReadTools[j].Spec]
			srv.ReadTools[j].Enabled = on
			if on {
				srvEnabled++
			}
		}
		writeEnabled := 0
		for j := range srv.WriteTools {
			on := sel[srv.WriteTools[j].Spec]
			srv.WriteTools[j].Enabled = on
			if on {
				srvEnabled++
				writeEnabled++
			}
		}
		srv.EnabledCount = srvEnabled
		srv.WriteEnabledCount = writeEnabled
		totalEnabled += srvEnabled
	}
	kept := make([]HydratorMCPTool, 0, len(mcp.UnlistedEnabled))
	for _, tl := range mcp.UnlistedEnabled {
		if sel[tl.Spec] {
			tl.Enabled = true
			kept = append(kept, tl)
			totalEnabled++
		}
	}
	mcp.UnlistedEnabled = kept
	mcp.EnabledCount = totalEnabled
}
