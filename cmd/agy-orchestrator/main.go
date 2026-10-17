// Command agy-orchestrator decides when work starts and moves it along.
//
//	agy-orchestrator init               make this machine's folders and first configs, keeping what is there
//	agy-orchestrator repo add OWNER/REPO
//	                                    write a repo config from what GitHub says of the repository
//	agy-orchestrator repo set | issues  change a repo config, or take its GitHub issues as tickets
//	agy-orchestrator app set            change the App config
//	agy-orchestrator jira set | test    test Jira's details, and save them
//	agy-orchestrator jira on | off      take Jira's tickets, or stop, keeping its settings
//	agy-orchestrator edit FILE          change any config in an editor, saved once it would load
//	agy-orchestrator agy-rules          list the rules agy needs, and with --write add them
//	agy-orchestrator notify             send a test notification
//	agy-orchestrator doctor             check this machine is ready, and say how to fix what isn't
//	agy-orchestrator start              serve under launchd, with the page, and open it; on a Mac
//	agy-orchestrator stop               stop what start runs, and keep it from starting at login
//	agy-orchestrator page               open the page, where work stands and the owner acts on it
//	agy-orchestrator pause | resume     hold every pass and task, or let them go again
//	agy-orchestrator tick               one pass: tickets in, results in, every record a step on
//	agy-orchestrator serve [--every D]  a pass every D, two minutes by default, until stopped
//	agy-orchestrator serve --shared-user
//	                                    the same, running the tasks too, on a single-user machine
//	agy-orchestrator serve --page ADDR  the same, with the page on a loopback address
//	agy-orchestrator list               the task table
//	agy-orchestrator retry --id ID      start a stopped record over, at the owner's word
//	agy-orchestrator approve --id ID    approve a record's plan, as a /approve comment would
//	agy-orchestrator login              log the owner in to GitHub, through the App
//	agy-orchestrator logout | whoami    forget the login here, or say whose it is
//	agy-orchestrator version            which build this is
//
// It holds the owner's GitHub login: it reads tickets, publishes, plans fix
// rounds and hands pull requests off, in the owner's name. The worker runs
// the agent-written code, through the queue, as a user that can't read the
// login. Only serve --shared-user runs it here instead, on a single-user
// machine, where the worker would be this user anyway.
package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"

	"github.com/jkjamies/agy-sdlc/internal/app"
	"github.com/jkjamies/agy-sdlc/internal/buildinfo"
	"github.com/jkjamies/agy-sdlc/internal/doctor"
	"github.com/jkjamies/agy-sdlc/internal/flow"
	"github.com/jkjamies/agy-sdlc/internal/githubauth"
	"github.com/jkjamies/agy-sdlc/internal/intake"
	"github.com/jkjamies/agy-sdlc/internal/launchd"
	"github.com/jkjamies/agy-sdlc/internal/lock"
	"github.com/jkjamies/agy-sdlc/internal/models"
	"github.com/jkjamies/agy-sdlc/internal/notify"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator"
	"github.com/jkjamies/agy-sdlc/internal/page"
	"github.com/jkjamies/agy-sdlc/internal/queue"
	"github.com/jkjamies/agy-sdlc/internal/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/run"
	"github.com/jkjamies/agy-sdlc/internal/store"
	"github.com/jkjamies/agy-sdlc/internal/task"
	"github.com/jkjamies/agy-sdlc/internal/tickets"
	"github.com/jkjamies/agy-sdlc/internal/triage"
	"github.com/jkjamies/agy-sdlc/internal/worker"
)

const usageText = "usage: agy-orchestrator init [--client-id ID --owner LOGIN] | repo add OWNER/REPO [--issues] | repo set NAME [flags] | repo issues NAME on|off | app set [flags] | jira set|test [flags] | jira on|off | edit app|orchestrator|repo NAME | agy-rules [--write] | notify | doctor | start [serve's flags] | stop | page [--print] | pause | resume | tick | serve [--every 2m] [--shared-user] [--page ADDR] | list | show ID | usage | cancel ID | retry --id ID | approve --id ID | model list|set|pick | login | logout | whoami | version  [--orchestrator FILE] [--app FILE] [--github-login FILE] [--config DIR] [--state DIR] [--outputs DIR] [--queue DIR]"

// commands are the orchestrator's commands, by name, which the runbook's
// Commands table lists, each, and no other.
func commands() map[string]func([]string) (int, error) {
	return map[string]func([]string) (int, error){"tick": tickCmd, "serve": serveCmd, "list": listCmd, "retry": retryCmd,
		"approve": approveCmd, "login": loginCmd, "logout": logoutCmd, "whoami": whoamiCmd, "init": initCmd, "doctor": doctorCmd,
		"start": startCmd, "stop": stopCmd, "page": pageCmd, "pause": pauseCmd, "resume": resumeCmd, "repo": repoCmd,
		"app": appCmd, "edit": editCmd, "jira": jiraCmd, "model": modelCmd, "show": showCmd, "cancel": cancelCmd, "usage": usageCmd,
		"agy-rules": agyRulesCmd, "notify": notifyCmd,
		"version": versionCmd, "--version": versionCmd}
}

func main() {
	var cmd func([]string) (int, error)
	if len(os.Args) > 1 {
		cmd = commands()[os.Args[1]]
	}
	if cmd == nil {
		fmt.Fprintln(os.Stderr, usageText)
		os.Exit(1)
	}
	code, err := cmd(os.Args[2:])
	if err != nil {
		fmt.Fprintln(os.Stderr, "agy-orchestrator:", err)
	}
	os.Exit(code)
}

// version is the release this build is, which a release stamps in with
// -ldflags "-X main.version=v0.1.0"; dev otherwise.
var version = "dev"

// versionCmd says which build this is.
func versionCmd(args []string) (int, error) {
	if len(args) > 0 {
		return 1, errors.New("version takes no arguments")
	}
	fmt.Println(buildinfo.Describe("agy-orchestrator", version))
	return 0, nil
}

// config is the orchestrator's own settings, at ~/.agy-sdlc/orchestrator.json.
type config struct {
	Label       string `json:"label"`        // the trigger label; default AGY
	Every       string `json:"every"`        // the polling interval; default 2m
	MaxAttempts int    `json:"max_attempts"` // failures of a new task before a person takes over; default 3
	// PruneDays is how many days after a record finishes the files its
	// tasks left are cleared: 14 when it isn't there, and 0 for never.
	PruneDays *int         `json:"prune_days,omitempty"`
	GitHub    []githubRepo `json:"github"` // repos whose issues are tickets
	Jira      *jiraConfig  `json:"jira,omitempty"`
	// Models runs triage and planning on ADK agents. Without it, every
	// ticket is taken as workable and goes to the agent as written.
	Models *models.Config `json:"models,omitempty"`
	// AgentModel says how the model agy runs each ticket on is chosen:
	// a default, and rules by triage's kind and risk. It is read as each
	// task is queued, so a change holds from the next one.
	AgentModel *orchestrator.AgentModel `json:"agent_model,omitempty"`
	Approval   approval                 `json:"approval"`
	// Webhooks makes serve listen for GitHub and Jira events, which start a
	// pass sooner. Polling goes on regardless.
	Webhooks *webhooks `json:"webhooks,omitempty"`
	// PickedUp comments on a ticket when the agent starts its work, saying
	// a pull request follows. It defaults to true.
	PickedUp *bool `json:"picked_up,omitempty"`
	// Notify shows a macOS notification when a ticket needs the owner or a
	// pull request goes ready for review; GitHub doesn't tell people about
	// their own actions, and the agent's are in the owner's name. It
	// defaults to true on macOS, and can't be turned on anywhere else.
	Notify *bool `json:"notify,omitempty"`
}

// notifier is how the owner is told, or nil when they aren't. With
// terminal-notifier installed, a click on a notice opens its pull request
// or ticket.
func (c config) notifier() func(ctx context.Context, n notify.Notice) error {
	if runtime.GOOS != "darwin" || (c.Notify != nil && !*c.Notify) {
		return nil
	}
	return notify.Mac{}.Notify
}

// secretFiles are the orchestrator's secrets besides the login: the Jira
// token and the webhooks' secrets.
// configSecrets are the secret files the orchestrator config names now.
func (e *env) configSecrets() ([]string, error) {
	c, err := loadConfig(e.orchPath)
	if err != nil {
		return nil, err
	}
	return c.secretFiles(), nil
}

func (c config) secretFiles() []string {
	var files []string
	if c.Jira != nil {
		files = append(files, app.ExpandHome(c.Jira.TokenFile))
	}
	if w := c.Webhooks; w != nil {
		for _, f := range []string{w.GitHubSecretFile, w.JiraSecretFile} {
			if f != "" {
				files = append(files, app.ExpandHome(f))
			}
		}
	}
	return files
}

// webhooks is the intake, for hosting that GitHub and Jira can reach.
type webhooks struct {
	Listen           string `json:"listen"`                       // such as ":8080" on Cloud Run, or 127.0.0.1:8080 behind a proxy
	GitHubSecretFile string `json:"github_secret_file,omitempty"` // the GitHub App's webhook secret; readable by its owner only
	JiraSecretFile   string `json:"jira_secret_file,omitempty"`   // the Jira webhook's secret; readable by its owner only
}

// approval says which planned work waits for the owner's /approve.
type approval struct {
	// Required defaults to true when models are configured.
	Required *bool `json:"required,omitempty"`
	// Skip lists kind:risk pairs, such as "docs:low", that go ahead without
	// approval. It is empty unless set: the kind and risk come from a model
	// that reads the ticket, and a ticket can talk it into either, so each
	// entry trusts whoever can write the tickets.
	Skip []string `json:"skip,omitempty"`
}

// pickedUp is whether a ticket hears when its work starts: unless the
// config says not.
func (c config) pickedUp() bool { return c.PickedUp == nil || *c.PickedUp }

// needsApproval turns the approval config into the orchestrator's policy.
func (c config) needsApproval() func(store.Record) bool {
	required := c.Models != nil
	if c.Approval.Required != nil {
		required = *c.Approval.Required
	}
	if !required {
		return nil
	}
	skip := map[string]bool{}
	for _, s := range c.Approval.Skip {
		skip[strings.ToLower(strings.TrimSpace(s))] = true
	}
	return func(r store.Record) bool { return !skip[r.Kind+":"+r.Risk] }
}

// checkSkip refuses a skip entry that can never match, such as a typo.
func checkSkip(entries []string) error {
	for _, e := range entries {
		kind, risk, ok := strings.Cut(strings.ToLower(strings.TrimSpace(e)), ":")
		if !ok || !slices.Contains(triage.Kinds, kind) || !slices.Contains(triage.Risks, risk) {
			return fmt.Errorf("approval skip %q must be kind:risk, with a kind from %v and a risk from %v", e, triage.Kinds, triage.Risks)
		}
	}
	return nil
}

type githubRepo struct {
	Repo string `json:"repo"` // a repo config name
	// Off takes no new issues of the repo's, while those already taken go
	// on to the end.
	Off bool `json:"off,omitempty"`
}

type jiraConfig struct {
	BaseURL   string `json:"base_url"`
	Email     string `json:"email"`
	TokenFile string `json:"token_file"` // an API token of the owner's; readable by its owner only
	// Projects maps each Jira project key to its repo config's name, or to
	// several repos a ticket chooses among ([tickets.Project]).
	Projects map[string]tickets.Project `json:"projects"`
	// CloudID is the site's cloud ID, for an API token with scopes, which
	// Jira takes through Atlassian's gateway alone, not at the site.
	CloudID string `json:"cloud_id,omitempty"`
	// Off takes no new tickets from Jira, while those already taken go on
	// to the end, and keeps every setting and the token for when it is on.
	Off bool `json:"off,omitempty"`
}

// api is where requests for Jira go: the site, or its gateway for a token
// with scopes.
func (j *jiraConfig) api() string {
	if j.CloudID != "" {
		return tickets.Gateway(j.CloudID)
	}
	return ""
}

// hint says what to check when Jira refuses the token.
func (j *jiraConfig) hint() string {
	if j.CloudID == "" {
		return "check the site and email, and make a new API token if this one was revoked; a token with scopes also needs the site's cloud ID"
	}
	return "check the cloud ID and email, and that the token has the scopes Machine setup lists"
}

// sameAccount reports whether j reaches Jira as o does: through the same
// site, email, cloud ID and token.
func (j *jiraConfig) sameAccount(o *jiraConfig) bool {
	return strings.EqualFold(j.BaseURL, o.BaseURL) && strings.EqualFold(j.Email, o.Email) && strings.EqualFold(j.CloudID, o.CloudID) && j.TokenFile == o.TokenFile
}

// jiraSite checks, for a token with scopes, that the cloud ID is the
// site's own before the token goes to the gateway, asking the site where it
// answers anyone: a cloud ID copied from another site would send every
// request there while every link named this one. unsure says why the site
// couldn't say, when it couldn't; the token goes then, as the passes would
// send it.
func jiraSite(ctx context.Context, hc *http.Client, j jiraConfig) (unsure string, err error) {
	if j.CloudID == "" {
		return "", nil
	}
	id, err := tickets.SiteCloudID(ctx, hc, j.BaseURL)
	switch {
	case err != nil:
		return err.Error(), nil
	case id != j.CloudID:
		return "", fmt.Errorf("the cloud ID is another site's: %s says its own is %s", j.BaseURL, id)
	}
	return "", nil
}

func loadConfig(path string) (config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return config{}, fmt.Errorf("read the orchestrator config: %w", err)
	}
	return parseConfig(b, path)
}

// parseConfig reads an orchestrator config's JSON, b, as loadConfig does the
// file at path, which names it in errors.
func parseConfig(b []byte, path string) (config, error) {
	if err := projectNames(b); err != nil {
		return config{}, err
	}
	// An unknown key is an error, not a default: a misspelt "skip" would
	// otherwise leave approval as it was without a word.
	var c config
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return config{}, fmt.Errorf("parse %s: %w", path, err)
	}
	if dec.More() {
		return config{}, fmt.Errorf("parse %s: more than one JSON value", path)
	}
	c.Label = strings.TrimSpace(c.Label)
	if c.Label == "" {
		c.Label = "AGY"
	}
	if c.Every == "" {
		c.Every = "2m"
	}
	if c.MaxAttempts == 0 {
		c.MaxAttempts = 3
	}
	if c.PruneDays == nil {
		c.PruneDays = new(int)
		*c.PruneDays = defaultPruneDays
	} else if *c.PruneDays < 0 || *c.PruneDays > maxPruneDays {
		return config{}, fmt.Errorf("prune_days %d isn't between 0, for never, and %d", *c.PruneDays, maxPruneDays)
	}
	if every, err := time.ParseDuration(c.Every); err != nil {
		return config{}, fmt.Errorf("every: %w", err)
	} else if every < minEvery {
		return config{}, fmt.Errorf("every %s is under %s: each pass calls GitHub, Jira and the models", every, minEvery)
	}
	if err := checkSkip(c.Approval.Skip); err != nil {
		return config{}, err
	}
	if m := c.AgentModel; m != nil {
		if err := m.Validate(); err != nil {
			return config{}, fmt.Errorf("agent_model: %w", err)
		}
	}
	if w := c.Webhooks; w != nil {
		_, port, err := net.SplitHostPort(w.Listen)
		if n, perr := strconv.Atoi(port); err != nil || perr != nil || n < 1 || n > 65535 {
			return config{}, fmt.Errorf("webhooks listen %q must be a host and a port, such as 127.0.0.1:8080, or :8080 on Cloud Run", w.Listen)
		}
		if w.GitHubSecretFile == "" && w.JiraSecretFile == "" {
			return config{}, errors.New("webhooks need github_secret_file, jira_secret_file or both: an event is taken only when signed")
		}
	}
	if j := c.Jira; j != nil {
		if j.BaseURL == "" || j.Email == "" || j.TokenFile == "" || len(j.Projects) == 0 {
			return config{}, errors.New("jira needs base_url, email, token_file and projects")
		}
		// The owner's API token travels in every request's header. The
		// URL isn't quoted: a password in it would be.
		if u, err := url.Parse(j.BaseURL); err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
			return config{}, errors.New("jira base_url must be https and a host, with no user or password, such as https://company.atlassian.net")
		}
		if err := checkProjects(j.Projects); err != nil {
			return config{}, err
		}
		// Not quoted: what was put there by mistake can be a token.
		if j.CloudID != "" && !tickets.CloudID.MatchString(j.CloudID) {
			return config{}, errors.New("jira cloud_id must be a cloud ID, 36 characters of lowercase hex and dashes, such as 0123abcd-0123-4567-89ab-0123456789ab")
		}
	}
	return c, nil
}

// projectNames refuses a Jira project written as a repo's name alone, the
// shape configs had before a project could name several repos, and says
// exactly what to write instead, where the strict decode would only say
// that a string isn't a project. It reads nothing else: what else is wrong
// with the config, the strict decode says.
func projectNames(b []byte) error {
	var raw struct {
		Jira *struct {
			Projects map[string]json.RawMessage `json:"projects"`
		} `json:"jira"`
	}
	if json.Unmarshal(b, &raw) != nil || raw.Jira == nil {
		return nil
	}
	keys := make([]string, 0, len(raw.Jira.Projects))
	for k := range raw.Jira.Projects {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		var name string
		if json.Unmarshal(raw.Jira.Projects[k], &name) != nil {
			continue
		}
		quoted, _ := json.Marshal(name)
		if !projectKey.MatchString(k) {
			k = strconv.Quote(k)
		}
		return fmt.Errorf("jira.projects.%s is %s, a single repo's name; write {\"repos\": [%s]} instead", k, quoted, quoted)
	}
	return nil
}

// checkProjects says what is wrong with Jira's projects, if anything: each
// key is a project's, and each project routes to repo configs by name,
// each component to one of its own repos.
func checkProjects(projects map[string]tickets.Project) error {
	for key, p := range projects {
		if !projectKey.MatchString(key) {
			return fmt.Errorf("jira project %q isn't a project's key, such as KW", key)
		}
		if err := p.Check(); err != nil {
			return fmt.Errorf("jira project %s %v", key, err)
		}
		for _, r := range p.Repos {
			if !repoconfig.ValidName(r) {
				return fmt.Errorf("jira project %s names %q, which can't be a repo config's name", key, r)
			}
		}
	}
	return nil
}

// minEvery is the shortest time between passes.
const minEvery = 30 * time.Second

// env is where things are, and the parts built from them.
type env struct {
	orchPath, appPath, loginPath, configDir, stateRoot, outputs, queueDir string
	// queueLock is shared by the passes and the worker socket, when serve
	// offers one, so they use the queue one at a time.
	queueLock *sync.Mutex
	// jiraHTTP is the client the page's and doctor's Jira checks ask with:
	// nil for the default, and in tests one that reaches a fake Jira.
	jiraHTTP *http.Client
}

// testJiraHTTP is the client every command asks Jira with, in tests alone,
// where it reaches a fake Jira; nil otherwise, for the default.
var testJiraHTTP *http.Client

func newFlags(name string) (*flag.FlagSet, *env) {
	home, _ := os.UserHomeDir()
	root := filepath.Join(home, ".agy-sdlc")
	e := &env{jiraHTTP: testJiraHTTP}
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.StringVar(&e.orchPath, "orchestrator", filepath.Join(root, "orchestrator.json"), "the orchestrator config")
	fs.StringVar(&e.appPath, "app", filepath.Join(root, "github-app.json"), "the GitHub App config")
	fs.StringVar(&e.loginPath, "github-login", "", "your GitHub login, from agy-orchestrator login, readable only by you; by default the one the App config names, or "+app.DefaultLogin)
	fs.StringVar(&e.configDir, "config", filepath.Join(root, "repos"), "the repo configs, one JSON file per target repo")
	fs.StringVar(&e.stateRoot, "state", filepath.Join(root, "orchestrator"), "the orchestrator's own state: the task table, publish records, planned rounds and locks")
	fs.StringVar(&e.outputs, "outputs", filepath.Join(root, "state"), "the worker's state root, read for its results and never trusted")
	fs.StringVar(&e.queueDir, "queue", filepath.Join(root, "queue"), "the task queue the worker serves")
	return fs, e
}

// loginFile is the owner's login file, for every command: --github-login
// when given, or else configured, the one the App config names. So the
// login the orchestrator acts with is the one login saved.
func (e *env) loginFile(configured string) string {
	if e.loginPath != "" {
		return app.ExpandHome(e.loginPath)
	}
	return configured
}

// appConfig loads the App config, with the login file loginFile names.
func (e *env) appConfig() (app.Config, error) {
	ac, err := app.Load(e.appPath)
	if err != nil {
		return ac, err
	}
	ac.Login = e.loginFile(ac.LoginPath())
	return ac, nil
}

// dirs resolves the two roots, which must be separate: the worker writes
// one, and the other must be out of its reach.
func (e *env) dirs() (flow.Dirs, error) {
	own, err := filepath.Abs(e.stateRoot)
	if err != nil {
		return flow.Dirs{}, err
	}
	outputs, err := filepath.Abs(e.outputs)
	if err != nil {
		return flow.Dirs{}, err
	}
	if overlap(own, outputs) {
		return flow.Dirs{}, fmt.Errorf("--state %s and --outputs %s must be separate", own, outputs)
	}
	if err := os.MkdirAll(own, 0o700); err != nil {
		return flow.Dirs{}, err
	}
	return flow.Dirs{Outputs: run.Layout{State: outputs}, Own: own}, nil
}

// build assembles the orchestrator, and takes the lock that keeps it alone.
func (e *env) build() (*orchestrator.Orchestrator, func(), error) {
	c, err := loadConfig(e.orchPath)
	if err != nil {
		return nil, nil, err
	}
	ac, err := e.appConfig()
	if err != nil {
		return nil, nil, err
	}
	dirs, err := e.dirs()
	if err != nil {
		return nil, nil, err
	}
	release, err := lock.Acquire(filepath.Join(dirs.Own, "locks"), "orchestrator")
	if err != nil {
		return nil, nil, err
	}
	repos := func(name string) (repoconfig.Config, error) { return repoconfig.Load(e.configDir, name) }
	var agents *triage.Agents
	if c.Models != nil {
		pair, err := models.New(context.Background(), *c.Models)
		if err != nil {
			release()
			return nil, nil, fmt.Errorf("models: %w", err)
		}
		agents = &triage.Agents{Fast: pair.Fast, Strong: pair.Strong}
	}
	o := &orchestrator.Orchestrator{
		Table:   store.Dir{Root: filepath.Join(dirs.Own, "table")},
		Queue:   queue.Dir{Root: e.queueDir, Lock: e.queueLock},
		GitHub:  githubFlows{ac: ac, repos: repos, dirs: dirs},
		Sources: sources(e.orchPath, c, ac, repos),
		Repos:   repos,
		Results: dirs.Result,
		Prune: func(rec store.Record) error {
			_, err := dirs.Prune(rec)
			return err
		},
		PruneAfter:    time.Duration(*c.PruneDays) * 24 * time.Hour,
		MaxAttempts:   c.MaxAttempts,
		Label:         c.Label,
		NeedsApproval: c.needsApproval(),
		PickedUp:      c.pickedUp(),
		Now:           time.Now,
		Notify:        c.notifier(),
		AgentModel:    e.agentModel,
	}
	if agents != nil {
		o.Triager, o.Planner = agents, agents
	}
	return o, release, nil
}

// sources builds the ticket sources for one pass, each with the login's
// token as it stands then, renewed if it's due.
//
// The ticket sources are read from the config at path on each pass, so
// what the page saves, Jira and the repos whose issues are tickets, takes
// effect on the next pass, with the token file, which is read each pass too.
// A config that can't be read leaves them as they were, and says so.
func sources(path string, c config, ac app.Config, repos func(string) (repoconfig.Config, error)) func(context.Context) ([]tickets.Source, error) {
	// Jira's token is kept with the config it was read with, so a config
	// that can't be read keeps both as they were.
	var token string
	var tokenErr error
	read := false
	return func(ctx context.Context) ([]tickets.Source, error) {
		var out []tickets.Source
		var errs []error
		// The config and Jira's token are read together, under the lock a
		// save on the page holds while it writes the two.
		edits.Lock()
		fresh, err := loadConfig(path)
		if err == nil {
			c = fresh
		}
		if err == nil || !read {
			read, token, tokenErr = true, "", nil
			if c.Jira != nil {
				token, tokenErr = readSecret(app.ExpandHome(c.Jira.TokenFile))
			}
		}
		edits.Unlock()
		if err != nil {
			errs = append(errs, fmt.Errorf("the ticket sources are as they were, since the config can't be read: %w", err))
		}
		// A source that is off still serves the tickets it took, to the end,
		// and finds no new ones. One that can't be built goes unsaid while
		// it is off: its tickets, if any, say so themselves.
		for _, g := range c.GitHub {
			src, err := githubSource(ctx, c, ac, repos, g.Repo)
			switch {
			case err != nil && !g.Off:
				errs = append(errs, fmt.Errorf("github %s: %w", g.Repo, err))
			case err != nil:
			case g.Off:
				out = append(out, offSource{src})
			default:
				out = append(out, src)
			}
		}
		if j := c.Jira; j != nil {
			switch {
			case tokenErr != nil && !j.Off:
				errs = append(errs, fmt.Errorf("jira: %w", tokenErr))
			case tokenErr != nil:
			default:
				auth := "Basic " + base64.StdEncoding.EncodeToString([]byte(j.Email+":"+token))
				var src tickets.Source = &tickets.Jira{BaseURL: j.BaseURL, API: j.api(), Auth: auth, Projects: j.Projects, Label: c.Label}
				if j.Off {
					src = offSource{src}
				}
				out = append(out, src)
			}
		}
		return out, errors.Join(errs...)
	}
}

// offSource is a ticket source that is off: it finds no new tickets, and
// serves those it took before, which go on to the end.
type offSource struct{ tickets.Source }

func (offSource) Find(context.Context) ([]tickets.Ticket, error) { return nil, nil }

// taking reports whether a source takes new tickets.
func (c config) taking() bool {
	for _, g := range c.GitHub {
		if !g.Off {
			return true
		}
	}
	return c.Jira != nil && !c.Jira.Off
}

func githubSource(ctx context.Context, c config, ac app.Config, repos func(string) (repoconfig.Config, error), name string) (tickets.Source, error) {
	rc, err := repos(name)
	if err != nil {
		return nil, err
	}
	owner, repo, err := app.GitHubRepo(rc.CloneURL)
	if err != nil {
		return nil, err
	}
	client, _, err := app.NewSession(ac).Client(ctx)
	if err != nil {
		return nil, err
	}
	return tickets.GitHub{API: client, Owner: owner, Repository: repo, RepoConfig: rc.Name, Assignee: ac.Owner, Label: c.Label}, nil
}

// readSecret reads a token file, refusing one that other users can read,
// and anything but a file: reading a pipe would wait for a writer.
func readSecret(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a regular file", path)
	}
	if info.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("%s is readable by other users; run chmod 600 on it", path)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	secret := strings.TrimSpace(string(b))
	if secret == "" {
		return "", fmt.Errorf("%s is empty", path)
	}
	return secret, nil
}

// githubFlows is the orchestrator's side of publishing and review rounds.
type githubFlows struct {
	ac    app.Config
	repos func(string) (repoconfig.Config, error)
	dirs  flow.Dirs
}

func (g githubFlows) Publish(ctx context.Context, t task.Task) (flow.Published, error) {
	cfg, err := g.repos(t.Repo)
	if err != nil {
		return flow.Published{}, err
	}
	return flow.Publish(ctx, g.ac, t, cfg, g.dirs)
}

func (g githubFlows) PlanRound(ctx context.Context, repo string, number int) (flow.Plan, error) {
	cfg, err := g.repos(repo)
	if err != nil {
		return flow.Plan{}, err
	}
	return flow.PlanRound(ctx, g.ac, cfg, g.dirs, number)
}

func (g githubFlows) HandOff(ctx context.Context, repo string, number int, why string) error {
	cfg, err := g.repos(repo)
	if err != nil {
		return err
	}
	return flow.HandOff(ctx, g.ac, cfg, g.dirs, number, why)
}

func (g githubFlows) State(ctx context.Context, repo string, number int) (flow.PRState, error) {
	cfg, err := g.repos(repo)
	if err != nil {
		return "", err
	}
	return flow.State(ctx, g.ac, cfg, number)
}

func tickCmd(args []string) (int, error) {
	fs, e := newFlags("tick")
	if err := fs.Parse(args); err != nil {
		return 1, err
	}
	if since, paused, err := (queue.Dir{Root: e.queueDir}).Paused(); err != nil {
		return 1, err
	} else if paused {
		fmt.Printf("Paused since %s, so no pass runs; agy-orchestrator resume lifts the pause.\n", since.Local().Format("2006-01-02 15:04"))
		return 0, nil
	}
	o, release, err := e.build()
	if err != nil {
		return 1, err
	}
	defer release()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := o.Tick(ctx); err != nil {
		return 1, err
	}
	return 0, nil
}

// serveOptions are serve's own flags, which start passes on to it.
type serveOptions struct {
	every               *time.Duration
	workerSocket, group *string
	shared              *bool
	workRoot            *string
	sandbox, keep       *bool
	page                *string
}

// serveFlags are serve's flags: every command's, and its own.
func serveFlags(name string) (*flag.FlagSet, *env, *serveOptions) {
	home, _ := os.UserHomeDir()
	fs, e := newFlags(name)
	return fs, e, &serveOptions{
		every:        fs.Duration("every", 0, "the time between passes; the config's every by default"),
		workerSocket: fs.String("worker-socket", "", "serve the queue here to a worker that runs as another user, in --group; the queue stays this user's own"),
		group:        fs.String("group", "", "the group the worker on --worker-socket runs in"),
		shared:       fs.Bool("shared-user", false, "run the tasks in this process too, as this user, though it holds the owner's GitHub login; for a single-user machine"),
		workRoot:     fs.String("work", filepath.Join(home, ".agy-sdlc", "work"), "with --shared-user: the checkouts; agy may write here and nowhere else"),
		sandbox:      fs.Bool("sandbox", true, "with --shared-user: run agy with --sandbox"),
		keep:         fs.Bool("keep-checkout", false, "with --shared-user: leave each task's checkout in place after its run, for debugging"),
		page:         fs.String("page", "", "serve the page on this loopback address, such as "+defaultPage+"; its link is written to page.url in --state, and agy-orchestrator page opens it"),
	}
}

// check refuses flags serve won't take, so start never installs a job that
// fails at every start.
func (so *serveOptions) check(fs *flag.FlagSet) error {
	if *so.page != "" {
		if err := loopback(*so.page); err != nil {
			return err
		}
	}
	if *so.shared && *so.workerSocket != "" {
		return errors.New("--shared-user runs the tasks in this process, and --worker-socket serves them to a worker that runs as another user; give one")
	}
	for _, name := range []string{"work", "sandbox", "keep-checkout"} {
		if !*so.shared && flagSet(fs, name) {
			return fmt.Errorf("--%s is for --shared-user, when this process runs the tasks", name)
		}
	}
	if *so.workerSocket != "" && *so.group == "" {
		return errors.New("--worker-socket needs --group, the group the worker's user and this one share")
	}
	if *so.every != 0 && *so.every < minEvery {
		return fmt.Errorf("--every %s is under %s: each pass calls GitHub, Jira and the models", *so.every, minEvery)
	}
	return nil
}

func serveCmd(args []string) (int, error) {
	fs, e, so := serveFlags("serve")
	if err := fs.Parse(args); err != nil {
		return 1, err
	}
	if err := so.check(fs); err != nil {
		return 1, err
	}
	every, workerSocket, group, shared, workRoot, sandbox, keep, pageAddr := so.every, so.workerSocket, so.group, so.shared, so.workRoot, so.sandbox, so.keep, so.page
	if *workerSocket != "" || *shared {
		e.queueLock = &sync.Mutex{}
	}
	o, release, err := e.build()
	if err != nil {
		return 1, err
	}
	defer release()
	c, err := loadConfig(e.orchPath)
	if err != nil {
		return 1, err
	}
	interval := *every
	if interval == 0 {
		interval, _ = time.ParseDuration(c.Every)
	}
	if interval < minEvery {
		return 1, fmt.Errorf("--every %s is under %s: each pass calls GitHub, Jira and the models", interval, minEvery)
	}
	if *workerSocket != "" {
		stopWorker, err := e.serveWorker(*workerSocket, *group)
		if err != nil {
			return 1, err
		}
		defer stopWorker()
	}
	var runTasks func(ctx context.Context, wake <-chan struct{}, reported func()) error
	if *shared {
		w, releaseWorker, err := e.worker(*workRoot, *sandbox, *keep)
		if err != nil {
			return 1, err
		}
		defer releaseWorker()
		fmt.Fprintf(os.Stderr, "agy-orchestrator: warning: this process runs the tasks too, so the checks can read %s, a GitHub credential of the owner's (--shared-user)\n", e.credential())
		// A repo whose checks are sandboxed keeps them from these too, and
		// from those the config names when each task starts.
		w.Secrets = append(w.Secrets, c.secretFiles()...)
		runTasks = e.tasks(w)
	} else if *workerSocket == "" {
		fmt.Fprintf(os.Stderr, "agy-orchestrator: warning: %s\n", noTasksHere("serve"))
	}
	q := queue.Dir{Root: e.queueDir, Lock: e.queueLock}
	u := &untaken{fix: untakenFix(*shared, *workerSocket != "", againCmd(runtime.GOOS))}
	status := &passStatus{p: page.Passes{Every: interval, Tasks: *shared}, untaken: u}
	signals, stop := signal.NotifyContext(context.Background(), worker.StopSignals()...)
	defer stop()
	ctx, end := context.WithCancelCause(signals)
	defer end(nil)
	// The page's actions and the CLI's requests run between passes.
	between := make(chan func() bool, 16)
	dirs, err := e.dirs()
	if err != nil {
		return 1, err
	}
	requests, err := requestsDir(dirs.Own)
	if err != nil {
		return 1, err
	}
	go serveRequests(ctx, requests, requestPoll, act(o, q, between, ctx.Done(), requestActWait))
	go watchUntaken(ctx, q, u, c.notifier())
	if *pageAddr != "" {
		home, _ := os.UserHomeDir()
		s := &setup{e: e, work: *workRoot, settings: doctor.AgySettings(home), notifier: c.notifier()}
		context.AfterFunc(ctx, s.Close)
		// Under launchd, which starts it again, the page can restart it.
		// It can always stop it.
		if os.Getenv("XPC_SERVICE_NAME") == jobLabel {
			s.restart = func() { end(errRestart) }
			s.job = launchd.Path(home, jobLabel)
		}
		s.stop = func() { end(errStop) }
		stopPage, err := e.startPage(*pageAddr, o, q, status, between, ctx.Done(), s.page())
		if err != nil {
			return 1, err
		}
		defer stopPage()
		fmt.Fprintln(os.Stderr, "the page is up; agy-orchestrator page opens it")
	}
	err = serveLoop(ctx, loopOptions{
		tick:     status.pass(q, o.Tick),
		interval: interval,
		hooks:    c.Webhooks,
		runTasks: runTasks,
		between:  between,
		listening: func(addr string) {
			fmt.Fprintf(os.Stderr, "listening for webhooks on %s\n", addr)
		},
		logf: func(err error) {
			// One record's trouble doesn't stop the others; it is retried next pass.
			fmt.Fprintf(os.Stderr, "%s: %s\n", time.Now().Format(time.RFC3339), printableLines(err.Error()))
		},
	})
	return ended(err, context.Cause(ctx))
}

// ended is serve's exit code, from what its loop returned and why it was
// told to end.
func ended(err, cause error) (int, error) {
	switch {
	case errors.Is(cause, errStop):
		// Whatever failed as it stopped, the owner asked it to: any code
		// but 0 would have launchd start it again.
		if err != nil {
			logLine(os.Stderr, "%v", err)
		}
		fmt.Fprintln(os.Stderr, "stopped, at the page's word")
		return 0, nil
	case err != nil:
		return 1, err
	case errors.Is(cause, errRestart):
		fmt.Fprintln(os.Stderr, "restarting, at the page's word")
		return restartCode, nil
	}
	return 0, nil
}

// errRestart ends serve for launchd to start it again, which an exit code
// other than 0 has it do.
var errRestart = errors.New("restart")

// errStop ends serve with exit code 0, which launchd doesn't start again.
var errStop = errors.New("stop")

// restartCode is serve's exit code for a restart: EX_TEMPFAIL.
const restartCode = 75

// loopOptions are what serveLoop runs, and how.
type loopOptions struct {
	// tick is a pass, run every interval.
	tick     func(context.Context) error
	interval time.Duration
	// hooks, when set, start a pass sooner on a signed event; listening,
	// if set, hears where they are taken.
	hooks     *webhooks
	listening func(addr string)
	// runTasks, the worker's loop, runs the tasks too, in this process,
	// when it is set.
	runTasks func(ctx context.Context, wake <-chan struct{}, reported func()) error
	// between brings the page's actions.
	between <-chan func() bool
	// logf hears what a pass fails with; nothing does when it isn't set.
	logf func(error)
}

// serveLoop runs passes until ctx is done: every interval, and sooner on a
// signed event when the config has webhooks.
//
// With runTasks, the worker's loop, it runs the tasks too, in this process.
// Each pass wakes the worker, which may have a task to take, and each report
// the worker hands in starts a pass sooner, to collect it. The two stop
// together: a worker that fails stops the passes, and once the passes stop,
// serveLoop waits for the worker to stop its task, which goes back to the
// queue to start over.
//
// What between brings, the page's actions, runs between passes, never
// during one; each says whether a pass should start sooner.
func serveLoop(ctx context.Context, o loopOptions) error {
	tick, interval, runTasks, between, logf := o.tick, o.interval, o.runTasks, o.between, o.logf
	if logf == nil {
		logf = func(error) {}
	}
	trigger := make(chan struct{}, 1)
	soon := func() {
		select {
		case trigger <- struct{}{}:
		default: // a pass is already due
		}
	}
	if o.hooks != nil {
		addr, stopIntake, err := startIntake(o.hooks, soon)
		if err != nil {
			return err
		}
		defer stopIntake()
		if o.listening != nil {
			o.listening(addr)
		}
	}
	if runTasks == nil {
		passes(ctx, tick, interval, eventGap, eventSettle, trigger, between, logf)
		return nil
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	wake := make(chan struct{}, 1)
	worked := make(chan error, 1)
	go func() {
		err := runTasks(ctx, wake, soon)
		cancel()
		worked <- err
	}()
	passes(ctx, func(ctx context.Context) error {
		err := tick(ctx)
		select {
		case wake <- struct{}{}:
		default: // the worker is busy, or already woken
		}
		return err
	}, interval, eventGap, eventSettle, trigger, between, logf)
	cancel()
	if err := <-worked; err != nil {
		return fmt.Errorf("running the tasks: %w", err)
	}
	return nil
}

// eventGap and eventSettle shape the passes events start. A pass waits
// eventSettle first: Jira's search catches up with a change a few seconds
// after the event, and a burst, such as a review's comments, arrives within
// seconds. And it starts no sooner than eventGap after the last pass, the
// shortest interval polling allows. Tests shorten both.
var (
	eventGap    = minEvery
	eventSettle = 5 * time.Second
)

// passes runs a pass every interval, and sooner when trigger fires, until
// ctx is done. A pass an event starts waits settle first, and starts no
// sooner than gap after the last, so events can't run passes closer
// together than polling at its shortest interval; events that arrive while
// it waits are covered by it.
//
// Between passes it runs what between brings, as it comes: an action that
// asks for a pass sooner counts as an event. A pass running holds them
// until it ends, so no action changes a record a pass is changing.
func passes(ctx context.Context, tick func(context.Context) error, interval, gap, settle time.Duration, trigger <-chan struct{}, between <-chan func() bool, logf func(error)) {
	for ctx.Err() == nil {
		started := time.Now()
		if err := tick(ctx); err != nil {
			logf(err)
		}
		sooner, ok := rest(ctx, interval, trigger, between)
		if !ok {
			return
		}
		if !sooner {
			continue
		}
		if _, ok := rest(ctx, max(settle, gap-time.Since(started)), nil, between); !ok {
			return
		}
		select {
		case <-trigger: // covered by the pass about to run
		default:
		}
	}
}

// rest waits d, running what between brings meanwhile, and stops early when
// trigger fires or an action asks for a pass sooner, which sooner reports.
// ok is false once ctx is done. A nil trigger never fires, and an action's
// asking is then taken as covered by the pass to come.
func rest(ctx context.Context, d time.Duration, trigger <-chan struct{}, between <-chan func() bool) (sooner, ok bool) {
	timer := time.NewTimer(d)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return false, false
		case <-timer.C:
			return false, true
		case <-trigger:
			return true, true
		case f := <-between:
			if f() && trigger != nil {
				return true, true
			}
		}
	}
}

// defaultPruneDays is how many days after a record finishes its tasks'
// files are cleared, unless the config says otherwise; maxPruneDays is the
// most it may say, ten years.
const (
	defaultPruneDays = 14
	maxPruneDays     = 3650
)

// minSecret is the shortest webhook secret taken. The answer to an event
// says whether its signature was good, so a short secret could be guessed.
const minSecret = 32

// startIntake listens for webhooks. It returns the address it listens on,
// and how to stop.
func startIntake(w *webhooks, trigger func()) (string, func(), error) {
	h := &intake.Handler{Trigger: trigger}
	for _, s := range []struct {
		file string
		dst  *[]byte
	}{{w.GitHubSecretFile, &h.GitHubSecret}, {w.JiraSecretFile, &h.JiraSecret}} {
		if s.file == "" {
			continue
		}
		secret, err := readSecret(app.ExpandHome(s.file))
		if err != nil {
			return "", nil, fmt.Errorf("webhooks: %w", err)
		}
		if len(secret) < minSecret {
			return "", nil, fmt.Errorf("webhooks: the secret in %s is shorter than %d characters; make one with: openssl rand -hex 32", s.file, minSecret)
		}
		*s.dst = []byte(secret)
	}
	ln, err := net.Listen("tcp", w.Listen)
	if err != nil {
		return "", nil, fmt.Errorf("webhooks: %w", err)
	}
	srv := intakeServer(h)
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			fmt.Fprintf(os.Stderr, "webhooks: %v\n", err)
		}
	}()
	return ln.Addr().String(), func() {
		// Events in flight get a second; a slow client gets no more.
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if srv.Shutdown(ctx) != nil {
			_ = srv.Close()
		}
	}, nil
}

// intakeServer bounds every connection, so a slow or silent client holds
// nothing for long.
func intakeServer(h http.Handler) *http.Server {
	return &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    64 << 10,
	}
}

// serveWorker serves the queue to a worker that runs as another user, over
// a socket only their shared group may use. The queue and --outputs, where
// the files its reports bring are kept, must then be this user's alone:
// the worker reaches nothing of the orchestrator's but the socket.
func (e *env) serveWorker(path, group string) (func(), error) {
	dirs, err := e.dirs()
	if err != nil {
		return nil, err
	}
	for name, dir := range map[string]string{"--outputs": dirs.Outputs.State, "--queue": e.queueDir} {
		if err := private(dir); err != nil {
			return nil, fmt.Errorf("%s %s, when the worker runs as another user: %w", name, dir, err)
		}
	}
	ln, err := queue.ListenUnix(path, group)
	if err != nil {
		return nil, fmt.Errorf("--worker-socket: %w", err)
	}
	q := queue.Dir{Root: e.queueDir, Lock: e.queueLock}
	srv := (&queue.Server{Queue: q, Outputs: dirs.Outputs.State, Logf: func(format string, args ...any) {
		fmt.Fprintf(os.Stderr, "%s: %s\n", time.Now().Format(time.RFC3339), printable(fmt.Sprintf(format, args...)))
	}}).HTTPServer()
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			fmt.Fprintf(os.Stderr, "worker socket: %v\n", err)
		}
	}()
	return func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if srv.Shutdown(ctx) != nil {
			_ = srv.Close()
		}
	}, nil
}

// worker builds what runs the tasks in this process, with --shared-user,
// and takes the worker lock that agy-worker serve takes too, so no other
// worker takes tasks from the queue meanwhile. Its state root is --outputs,
// where the passes read its results. agy may write the work root, so it
// must hold nothing the orchestrator trusts: not its state, and not the
// queue, whose reports move records.
func (e *env) worker(work string, sandbox, keep bool) (worker.Worker, func(), error) {
	dirs, err := e.dirs()
	if err != nil {
		return worker.Worker{}, nil, err
	}
	layout, err := run.NewLayout(work, dirs.Outputs.State)
	if err != nil {
		return worker.Worker{}, nil, fmt.Errorf("--work and --outputs: %w", err)
	}
	layout.KeepCheckout = keep
	// NewLayout kept --outputs apart from the work root. So must the rest
	// of what the orchestrator trusts, compared by what each path names.
	for _, d := range []struct{ flag, dir string }{{"--state", dirs.Own}, {"--queue", e.queueDir}} {
		if err := os.MkdirAll(d.dir, 0o700); err != nil {
			return worker.Worker{}, nil, err
		}
		switch overlaps, err := run.Overlap(d.dir, layout.Work); {
		case err != nil:
			return worker.Worker{}, nil, err
		case overlaps:
			return worker.Worker{}, nil, fmt.Errorf("%s %s and --work %s must be separate: agy can write the work root", d.flag, d.dir, layout.Work)
		}
	}
	for _, f := range []struct{ flag, path string }{{"--config", e.configDir}, {"--orchestrator", e.orchPath}, {"--app", e.appPath}, {"--github-login", e.login()}} {
		switch in, err := run.Within(f.path, layout.Work); {
		case err != nil:
			return worker.Worker{}, nil, err
		case in:
			return worker.Worker{}, nil, fmt.Errorf("%s %s is inside --work %s, which agy can write", f.flag, f.path, layout.Work)
		}
	}
	// The repo configs are a folder, so the work root mustn't be in it
	// either. A folder yet to be made holds nothing.
	if _, err := os.Stat(e.configDir); err == nil {
		switch in, err := run.Within(layout.Work, e.configDir); {
		case err != nil:
			return worker.Worker{}, nil, err
		case in:
			return worker.Worker{}, nil, fmt.Errorf("--config %s and --work %s must be separate: agy can write the work root", e.configDir, layout.Work)
		}
	}
	// The config's secret files are asked for as each task starts: the
	// page saves a Jira token, and the sources are read each pass, without
	// a restart.
	w := worker.Worker{Configs: e.configDir, Layout: layout, Sandbox: sandbox, Secrets: app.SecretPaths(e.appPath, e.login()), MoreSecrets: e.configSecrets, Logf: func(format string, args ...any) {
		logLine(os.Stderr, "worker: "+format, args...)
	}}
	release, err := w.Lock()
	if err != nil {
		return worker.Worker{}, nil, fmt.Errorf("another worker takes tasks from this machine's queue; stop it, or serve without --shared-user: %w", err)
	}
	return w, release, nil
}

// tasks is w's loop over the queue the passes fill, as serveLoop runs it:
// each report w hands in is logged, and starts a pass sooner.
func (e *env) tasks(w worker.Worker) func(ctx context.Context, wake <-chan struct{}, reported func()) error {
	q := worker.Local{Dir: queue.Dir{Root: e.queueDir, Lock: e.queueLock}}
	return func(ctx context.Context, wake <-chan struct{}, reported func()) error {
		w.Wake = wake
		w.Reported = func(d queue.Done) {
			logLine(os.Stderr, "worker: %s: %s (%s)", d.TaskID, d.Outcome, d.Reason)
			reported()
		}
		return w.Serve(ctx, q)
	}
}

// login is the owner's login file, the one this orchestrator acts with.
func (e *env) login() string {
	if ac, err := e.appConfig(); err == nil {
		return ac.Login
	}
	return e.loginFile(app.ExpandHome(app.DefaultLogin))
}

// credential names the GitHub credential of the owner's that the checks
// can read when this process runs them: the login it acts with, or the one
// the worker's guard would find.
func (e *env) credential() string {
	login := e.login()
	if secret, ok := app.ReadableSecret(e.appPath, login); ok {
		return secret
	}
	return login
}

// logLine prints one line to w, timestamped, without control characters: a
// task's reason can quote the agent, whose words mustn't drive the
// operator's terminal, or start a line that seems the orchestrator's own.
func logLine(w io.Writer, format string, args ...any) {
	fmt.Fprintf(w, "%s: %s\n", time.Now().Format(time.RFC3339), printable(fmt.Sprintf(format, args...)))
}

// flagSet reports whether a flag was given.
func flagSet(fs *flag.FlagSet, name string) bool {
	set := false
	fs.Visit(func(f *flag.Flag) { set = set || f.Name == name })
	return set
}

// overlap reports whether absolute paths a and b are one directory, or one
// holds the other, as they are spelled; the root holds everything.
func overlap(a, b string) bool {
	inside := func(a, b string) bool {
		rel, err := filepath.Rel(b, a)
		return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
	}
	return inside(a, b) || inside(b, a)
}

// private makes dir if it is missing, and refuses one that isn't this
// user's alone: a real directory, owned by this user, mode 700.
func private(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.IsDir() || int(st.Uid) != os.Getuid() || info.Mode().Perm()&0o077 != 0 {
		return errors.New("it must be a directory of this user's alone, mode 700")
	}
	return nil
}

func listCmd(args []string) (int, error) {
	fs, e := newFlags("list")
	if err := fs.Parse(args); err != nil {
		return 1, err
	}
	dirs, err := e.dirs()
	if err != nil {
		return 1, err
	}
	recs, err := store.Dir{Root: filepath.Join(dirs.Own, "table")}.List()
	for _, r := range recs {
		pr := ""
		if r.PR != 0 {
			pr = fmt.Sprintf(" #%d", r.PR)
		}
		fmt.Printf("%-28s %-10s%s  %s  %s\n", printable(r.ID), r.State, pr, r.Updated.Format("2006-01-02 15:04"), printable(r.Reason))
	}
	if err != nil {
		return 1, err
	}
	return 0, nil
}

// printableLines is printable for each line of a text, such as joined errors.
func printableLines(s string) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = printable(l)
	}
	return strings.Join(lines, "\n")
}

// printable drops control characters, so text a ticket or the agent wrote
// can't drive the operator's terminal with escape sequences, and, as the
// page does, format characters, such as a right-to-left override, which
// could reorder what the terminal shows.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || (r >= 0x80 && r < 0xa0) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, s)
}

func retryCmd(args []string) (int, error) {
	fs, e := newFlags("retry")
	id := fs.String("id", "", "the record to start over")
	if err := fs.Parse(args); err != nil {
		return 1, err
	}
	if *id == "" {
		return 1, errors.New("--id is required")
	}
	dirs, err := e.dirs()
	if err != nil {
		return 1, err
	}
	release, err := lock.Acquire(filepath.Join(dirs.Own, "locks"), "orchestrator")
	if errors.Is(err, lock.ErrBusy) {
		// The orchestrator is running: it takes the retry up between passes.
		return printAnswer(e.ask(context.Background(), request{Kind: "retry", ID: *id}))
	}
	if err != nil {
		return 1, err
	}
	defer release()
	o := &orchestrator.Orchestrator{Table: store.Dir{Root: filepath.Join(dirs.Own, "table")}, Now: time.Now}
	if err := o.Retry(*id); err != nil {
		return 1, err
	}
	fmt.Printf("%s starts over on the next pass\n", *id)
	return 0, nil
}

// printAnswer prints what came of a request to the running orchestrator.
func printAnswer(said string, err error) (int, error) {
	if err != nil {
		return 1, err
	}
	fmt.Println(printable(said))
	return 0, nil
}

// loginCmd logs the owner in to GitHub through the App, with GitHub's
// device flow: the owner approves in a browser, and the login, which acts
// as them with the App's badge, is kept where only they can read it.
func loginCmd(args []string) (int, error) {
	fs, e := newFlags("login")
	if err := fs.Parse(args); err != nil {
		return 1, err
	}
	a, configured, err := app.LoginApp(e.appPath)
	if err != nil {
		return 1, err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	code, err := a.Start(ctx)
	if err != nil {
		return 1, err
	}
	fmt.Printf("To log in to GitHub as yourself, through the App:\n  1. Open %s\n  2. Enter %s\n\n"+
		"Enter only a code you started yourself, here: whoever gets you to enter theirs gets your access.\n"+
		"Waiting for you; the code expires at %s.\n",
		printable(code.VerificationURI), printable(code.UserCode), code.Expires.Local().Format("15:04"))
	t, err := a.Wait(ctx, code)
	if err != nil {
		return 1, err
	}
	path := e.loginFile(configured)
	// Under the renewal lock, so a serve renewing the old login meanwhile
	// can't write it back over this one.
	if err := (githubauth.Source{App: a, Store: githubauth.Store{Path: path}}).Replace(ctx, t); err != nil {
		return 1, fmt.Errorf("logged in, but couldn't save the login: %w", err)
	}
	fmt.Printf("Logged in as %s. The login is in %s, readable only by you, and it renews itself.\n", printable(t.Login), path)
	return 0, nil
}

// logoutCmd forgets the login here. Revoking it on GitHub takes the
// person, since only the App's secret could do it otherwise.
func logoutCmd(args []string) (int, error) {
	fs, e := newFlags("logout")
	if err := fs.Parse(args); err != nil {
		return 1, err
	}
	configured := ""
	if e.loginPath == "" {
		var err error
		if configured, err = app.LoginFile(e.appPath); err != nil {
			return 1, fmt.Errorf("can't find the login to forget, so name it with --github-login: %w", err)
		}
	}
	if err := (githubauth.Store{Path: e.loginFile(configured)}).Remove(); err != nil {
		return 1, err
	}
	fmt.Println("Logged out here. The App stays authorized on GitHub until you revoke it: https://github.com/settings/apps/authorizations")
	return 0, nil
}

// whoamiCmd says whose the GitHub login is, renewing it first if it's due.
func whoamiCmd(args []string) (int, error) {
	fs, e := newFlags("whoami")
	if err := fs.Parse(args); err != nil {
		return 1, err
	}
	a, configured, err := app.LoginApp(e.appPath)
	if err != nil {
		return 1, err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	src := githubauth.Source{App: a, Store: githubauth.Store{Path: e.loginFile(configured)}}
	login, err := src.Who(ctx)
	if err != nil {
		return 1, err
	}
	t, err := src.Store.Load()
	if err != nil {
		return 1, err
	}
	renews, lasts := "doesn't expire", "doesn't expire"
	if !t.AccessExpires.IsZero() {
		renews = "renews by " + t.AccessExpires.Local().Format("2006-01-02 15:04")
	}
	if !t.RefreshExpires.IsZero() {
		lasts = "lasts until " + t.RefreshExpires.Local().Format("2006-01-02")
	}
	fmt.Printf("Logged in to GitHub as %s. The token %s; the login %s.\n", printable(login), renews, lasts)
	return 0, nil
}

func approveCmd(args []string) (int, error) {
	fs, e := newFlags("approve")
	id := fs.String("id", "", "the record whose plan to approve")
	if err := fs.Parse(args); err != nil {
		return 1, err
	}
	if *id == "" {
		return 1, errors.New("--id is required")
	}
	dirs, err := e.dirs()
	if err != nil {
		return 1, err
	}
	release, err := lock.Acquire(filepath.Join(dirs.Own, "locks"), "orchestrator")
	if errors.Is(err, lock.ErrBusy) {
		// The orchestrator is running: it takes the approval up between passes.
		return printAnswer(e.ask(context.Background(), request{Kind: "approve", ID: *id}))
	}
	if err != nil {
		return 1, err
	}
	defer release()
	o := &orchestrator.Orchestrator{Table: store.Dir{Root: filepath.Join(dirs.Own, "table")}, Now: time.Now}
	rec, err := o.Approve(*id)
	if err != nil {
		return 1, err
	}
	fmt.Printf("%s is approved, with the plan in its request on %s; it starts on the next pass unless the ticket changes first\n", printable(rec.ID), printable(rec.Ticket.URL))
	return 0, nil
}
