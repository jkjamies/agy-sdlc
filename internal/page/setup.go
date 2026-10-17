package page

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/tickets"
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
	// JiraOn takes Jira's tickets, or stops, keeping its settings.
	JiraOn func(on bool) (string, error)
	// Tickets takes repo's GitHub issues as tickets, or stops.
	Tickets func(repo string, on bool) (string, error)
	// CodeRabbit turns the CodeRabbit CLI review of repo's changes on, or
	// off, when they go up unreviewed, as drafts for the owner.
	CodeRabbit func(repo string, on bool) (string, error)
	// AgentModel sets how the model agy runs each ticket on is chosen.
	AgentModel func(f AgentModelForm) (string, error)
	// AgyModels lists the models agy can run, asking agy's service.
	AgyModels func(ctx context.Context) ([]AgyModel, error)
	// Installed lists the repositories the App is installed on that the
	// owner can reach, asking GitHub.
	Installed func(ctx context.Context) ([]Installed, error)
	// Add writes a first repo config for one of them, by its full name.
	Add func(ctx context.Context, fullName string) (string, error)
	// App changes the App config's client ID, owner and commit author.
	App func(ctx context.Context, f AppForm) (string, error)
	// File is a config file to edit: app, orchestrator, or repo with a
	// repo config's name.
	File func(kind, name string) (FileView, error)
	// SaveFile saves an edit of one, once what reads it would load it.
	SaveFile func(kind, name, content string) (string, error)
	// AgyRules adds the rules agy needs to its settings.
	AgyRules func() (string, error)
	// Notify sends a test notification.
	Notify func(ctx context.Context) (string, error)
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
	GitHub  GitHubState
	Jira    JiraState
	Repos   []RepoState
	Agent   AgentModelState
	Agy     AgyState
	Problem string // what keeps the configs from being read, if anything
	Notify  bool   // notifications are on
	Restart bool   // the page can restart the orchestrator
}

// GitHubState is the owner's login, and the App config.
type GitHubState struct {
	Login        string // whose it is; empty when there is none
	Owner        string // whom the App config names as the owner
	ClientID     string // the App's, from the App config
	CommitAuthor string // bot or owner, from the App config
	NotOwner     bool   // the login is someone else's, without regard to case
	Renews       time.Time
	Lasts        time.Time
	Problem      string
}

// JiraState is Jira's part of the orchestrator config.
type JiraState struct {
	Site, Email string
	CloudID     string // for a token with scopes
	Projects    string // KEY=repo, one a line
	HasToken    bool
	Off         bool // takes no new tickets, while those taken go on
}

// RepoState is one repo config.
type RepoState struct {
	Name, CloneURL, Base string
	Checks               []string // each as name: command
	Reviewers            []string
	IgnoreChecks         []string // the checks of its pull requests that a draft doesn't wait for
	Tickets              bool     // its GitHub issues are tickets, new ones too
	Jira                 []string // the Jira projects whose tickets are its work
	Sandboxed            bool     // its setup and checks run in the Seatbelt sandbox
	CodeRabbitOff        bool     // its changes get no CodeRabbit CLI review, and go up as drafts for the owner
	Problem              string
}

// AgentModelState is how the model agy runs each ticket on is chosen, from
// the orchestrator config.
type AgentModelState struct {
	Default string // the default; empty for Builtin
	Builtin string // the built-in default's name
	Rules   string // one rule a line, as the form takes them
}

// AgentModelForm is what the owner enters for it: the default, and the
// rules, one a line, in place of those there.
type AgentModelForm struct {
	Default, Rules string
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

// AppForm is what the owner enters for the App config.
type AppForm struct {
	ClientID, Owner, CommitAuthor string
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
	Site, Email, Token, Projects, CloudID string
}

// Installed is a repository the App is installed on.
type Installed struct {
	FullName, CloneURL, Base string
	Private                  bool
	Config                   string // the repo config that names it, if one does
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
		p.render(w, http.StatusOK, "setup", map[string]any{"Key": p.Key, "Now": p.now(), "S": s.State(), "Said": said(r)})
	case rest == "setup/login" && get:
		p.render(w, http.StatusOK, "login", map[string]any{"Key": p.Key, "Now": p.now(), "L": s.Login()})
	case rest == "setup/edit" && get:
		q := r.URL.Query()
		f, err := s.File(q.Get("kind"), q.Get("name"))
		if err != nil {
			p.render(w, http.StatusConflict, "setup", map[string]any{"Key": p.Key, "Now": p.now(), "S": s.State(), "Said": err.Error(), "Bad": true})
			return true
		}
		p.render(w, http.StatusOK, "edit", map[string]any{"Key": p.Key, "F": f})
	case rest == "setup/repos" && get:
		p.longer(w)
		repos, err := s.Installed(r.Context())
		data := map[string]any{"Key": p.Key, "Repos": repos}
		if err != nil {
			data["Problem"] = err.Error()
		}
		p.render(w, http.StatusOK, "installed", data)
	case rest == "setup/models" && get:
		p.longer(w)
		models, err := s.AgyModels(r.Context())
		data := map[string]any{"Key": p.Key, "Models": models}
		if err != nil {
			data["Problem"] = err.Error()
		}
		p.render(w, http.StatusOK, "models", data)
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
var setupActions = []string{"login", "jira", "jira-on", "tickets", "coderabbit", "agent-model", "add", "app", "edit", "agy", "notify", "doctor", "restart", "stop"}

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
	if action == "edit" {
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
		form := JiraForm{Site: f.Get("site"), Email: f.Get("email"), Token: f.Get("token"), Projects: f.Get("projects"),
			CloudID: f.Get("cloud_id")}
		save := f.Get("do") == "save"
		said, err = s.Jira(r.Context(), form, save)
		if err != nil || !save {
			// A test, or a refusal, keeps what was typed, but the token, and
			// a cloud ID only if it is one: a token pasted into that box by
			// mistake would otherwise come back in the page.
			st := s.State()
			st.Jira.Site, st.Jira.Email, st.Jira.Projects, st.Jira.CloudID = form.Site, form.Email, form.Projects, ""
			if tickets.CloudID.MatchString(strings.ToLower(strings.TrimSpace(form.CloudID))) {
				st.Jira.CloudID = form.CloudID
			}
			code := http.StatusOK
			if err != nil {
				said, code = err.Error(), http.StatusConflict
			}
			p.render(w, code, "setup", map[string]any{"Key": p.Key, "Now": p.now(), "S": st, "Said": said, "Bad": err != nil})
			return
		}
	case "jira-on":
		said, err = s.JiraOn(f.Get("on") == "1")
	case "tickets":
		said, err = s.Tickets(f.Get("repo"), f.Get("on") == "1")
	case "coderabbit":
		said, err = s.CodeRabbit(f.Get("repo"), f.Get("on") == "1")
	case "agent-model":
		form := AgentModelForm{Default: f.Get("default"), Rules: strings.ReplaceAll(f.Get("rules"), "\r\n", "\n")}
		if said, err = s.AgentModel(form); err != nil {
			// A refusal keeps what was typed, to fix: one rule wrong
			// shouldn't cost the rest.
			st := s.State()
			st.Agent.Default, st.Agent.Rules = form.Default, form.Rules
			p.render(w, http.StatusConflict, "setup", map[string]any{"Key": p.Key, "Now": p.now(), "S": st, "Said": err.Error(), "Bad": true})
			return
		}
	case "add":
		p.longer(w)
		said, err = s.Add(r.Context(), f.Get("repo"))
	case "app":
		said, err = s.App(r.Context(), AppForm{ClientID: f.Get("client_id"), Owner: f.Get("owner"), CommitAuthor: f.Get("commit_author")})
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
		p.render(w, http.StatusConflict, "setup", map[string]any{"Key": p.Key, "Now": p.now(), "S": s.State(), "Said": err.Error(), "Bad": true})
		return
	}
	p.done(w, r, "setup", said)
}
