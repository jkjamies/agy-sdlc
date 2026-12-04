// Command orchestrator decides when work starts and moves it along.
//
//	orchestrator init               make this machine's folders and first configs, keeping what is there
//	orchestrator repo set | infer | issues | coderabbit | coderabbit-deep | coderabbit-verify | sync
//	                                    change a repo's settings, infer its toolchain, take its GitHub issues, toggle CodeRabbit review, deep review or verify, or sync repos
//	orchestrator app set            change the App config
//	orchestrator jira set | test    test Jira's details, and save them
//	orchestrator jira on | off      take Jira's tickets, or stop, keeping its settings
//	orchestrator teams set | test   send a test card to Teams, and save the webhook URL
//	orchestrator teams on | off     post to Teams, or stop, keeping its webhook URL
//	orchestrator schedule           list, add, enable, pause, run or remove scheduled prompts
//	orchestrator edit FILE          change any config in an editor, saved once it would load
//	orchestrator agy-rules          list the rules agy needs, and with --write add them
//	orchestrator hydrator status|set|mcp sync|mcp status|mcp set
//	                                    view or configure ticket context hydrator limits and MCP tools
//	orchestrator notify             send a test notification
//	orchestrator doctor             check this machine is ready, and say how to fix what isn't
//	orchestrator start              serve under launchd, with the page, and open it; on a Mac
//	orchestrator stop               stop what start runs, and keep it from starting at login
//	orchestrator page               open the page, where work stands and the owner acts on it
//	orchestrator pause [ID] | resume
//	                                    hold every pass and task, pause one active record, or let them go again
//	orchestrator tick               one pass: tickets in, results in, every record a step on
//	orchestrator serve [--every D]  a pass every D, two minutes by default, until stopped
//	orchestrator serve --shared-user
//	                                    the same, running the tasks too, on a single-user machine
//	orchestrator serve --page ADDR  the same, with the page on a loopback address
//	orchestrator list               the task table
//	orchestrator adopt PR|ID        take over an open pull request, or reconnect one dropped
//	orchestrator cancel ID          abort a pre-PR ticket, remove its trigger label, and clear local outputs
//	orchestrator drop ID            disconnect from a record's open pull request (keeping PR, branch, and label for adopt)
//	orchestrator retry --id ID [--continue | --reset]
//	                                    retry keeping plan, reset to re-plan, or continue from saved patch
//	orchestrator approve --id ID    approve a record's plan, as a /approve comment would
//	orchestrator login              log the owner in to GitHub, through the App
//	orchestrator logout | whoami    forget the login here, or say whose it is
//	orchestrator version            which build this is
//
// It holds the owner's GitHub login: it reads tickets, publishes, plans fix
// rounds and hands pull requests off, in the owner's name. The worker runs
// the agent-written code, through the queue, as a user that can't read the
// login. Only serve --shared-user runs it here instead, on a single-user
// machine, where the worker would be this user anyway.
package main

import (
	"bytes"
	"cmp"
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
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/agent/adk"
	"github.com/jkjamies/agy-sdlc/internal/agent/adk/mcp"
	"github.com/jkjamies/agy-sdlc/internal/agent/models"
	"github.com/jkjamies/agy-sdlc/internal/hydrator/hydrator"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/notify"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/orchestrator"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
	"github.com/jkjamies/agy-sdlc/internal/planner/planner"
	"github.com/jkjamies/agy-sdlc/internal/platform/app"
	"github.com/jkjamies/agy-sdlc/internal/platform/buildinfo"
	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/jkjamies/agy-sdlc/internal/platform/githubapp"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/lock"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/publisher/flow"
	"github.com/jkjamies/agy-sdlc/internal/publisher/resolve"
	"github.com/jkjamies/agy-sdlc/internal/worker/worker"
)

const usageText = "usage: orchestrator init [--client-id ID --owner LOGIN | --token --owner LOGIN] | repo set NAME [flags] | repo infer NAME | repo issues|coderabbit|coderabbit-deep|coderabbit-verify NAME on|off | repo sync [--refresh] | app set [flags] | jira set|test [flags] | jira on|off | teams set|test | teams on|off | schedule list|set|on|off|run|remove | edit app|orchestrator | agy-rules [--write] | hydrator status|set|mcp sync|status|set [flags] | notify | doctor | start [serve's flags] | stop | page [--print] | pause [ID] | resume | tick | serve [--every 2m] [--shared-user] [--page ADDR] | list [--all] | show ID | usage | adopt OWNER/REPO#N|URL|ID | drop ID | cancel ID | retry --id ID [--continue | --reset] | approve --id ID | model list|set|pick | login [--token] | logout | whoami | version  [--orchestrator FILE] [--app FILE] [--github-login FILE] [--state DIR] [--queue DIR] [--outputs DIR]"

// commands are the orchestrator's commands, by name, which the runbook's
// Commands table lists, each, and no other.
func commands() map[string]func([]string) (int, error) {
	return map[string]func([]string) (int, error){"tick": tickCmd, "serve": serveCmd, "list": listCmd, "retry": retryCmd,
		"approve": approveCmd, "login": loginCmd, "logout": logoutCmd, "whoami": whoamiCmd, "init": initCmd, "doctor": doctorCmd,
		"start": startCmd, "stop": stopCmd, "page": pageCmd, "pause": pauseCmd, "resume": resumeCmd, "repo": repoCmd,
		"app": appCmd, "edit": editCmd, "jira": jiraCmd, "teams": teamsCmd, "schedule": scheduleCmd, "model": modelCmd, "show": showCmd, "cancel": cancelCmd,
		"adopt": adoptCmd, "drop": dropCmd, "usage": usageCmd,
		"agy-rules": agyRulesCmd, "hydrator": hydratorCmd, "notify": notifyCmd,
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
		fmt.Fprintln(os.Stderr, "orchestrator:", err)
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
	fmt.Println(buildinfo.Describe("orchestrator", version))
	return 0, nil
}

// config is the orchestrator's own settings, at ~/.agy-sdlc/orchestrator.json.
type config struct {
	Label         string `json:"label"`                    // the trigger label; default AGY
	Every         string `json:"every"`                    // the polling interval; default 2m
	MaxAttempts   int    `json:"max_attempts"`             // failures of a new task before a person takes over; default 3
	MaxConcurrent int    `json:"max_concurrent,omitempty"` // tasks serve --shared-user runs at once (1..8); default 3
	// PruneDays is how many days after a record finishes the files its
	// tasks left are cleared: 14 when it isn't there, and 0 for never.
	PruneDays *int                    `json:"prune_days,omitempty"`
	GitHub    []githubRepo            `json:"github"` // repos whose issues are tickets
	Jira      *jiraConfig             `json:"jira,omitempty"`
	Teams     *teamsConfig            `json:"teams,omitempty"`
	Schedules []orchestrator.Schedule `json:"schedules,omitempty"`
	// Runtime selects the agent runtime ("agy" or "adk") by default and per
	// stage (plan, code, hydrate) along with ADK provider settings.
	Runtime *runtimeConfig `json:"runtime,omitempty"`
	// AgentModel says how the model for each ticket is chosen: a default,
	// plan/hydrator overrides (for agy stages), and rules by triage's kind and
	// risk. It is read as each task is queued, so a change holds from the next
	// one.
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
	// Hydrator configures ticket context hydrator attachment limits.
	Hydrator *ctxbundle.Config `json:"hydrator,omitempty"`
}

const (
	runtimeAgy = "agy"
	runtimeADK = "adk"
)

// runtimeConfig selects which runtime executes each stage and holds the ADK
// provider configuration when any active stage uses ADK.
type runtimeConfig struct {
	Default string         `json:"default,omitempty"`
	Plan    string         `json:"plan,omitempty"`
	Code    string         `json:"code,omitempty"`
	Hydrate string         `json:"hydrate,omitempty"`
	ADK     *models.Config `json:"adk,omitempty"`
}

func (c config) defaultRuntime() string {
	if c.Runtime != nil && strings.TrimSpace(c.Runtime.Default) != "" {
		return strings.TrimSpace(c.Runtime.Default)
	}
	return runtimeAgy
}

func (c config) planRuntime() string {
	if c.Runtime != nil && strings.TrimSpace(c.Runtime.Plan) != "" {
		return strings.TrimSpace(c.Runtime.Plan)
	}
	return c.defaultRuntime()
}

func (c config) codeRuntime() string {
	if c.Runtime != nil && strings.TrimSpace(c.Runtime.Code) != "" {
		return strings.TrimSpace(c.Runtime.Code)
	}
	return c.defaultRuntime()
}

func (c config) hydrateRuntime() string {
	if c.Runtime != nil && strings.TrimSpace(c.Runtime.Hydrate) != "" {
		return strings.TrimSpace(c.Runtime.Hydrate)
	}
	return c.defaultRuntime()
}

// hydrateActive reports whether the Layer 2b MCP hydrator stage is active:
// only when runtime.hydrate is explicitly configured or hydrator.mcp has
// enabled tools, so ADK-only plan+code configs do not spuriously require agy.
func (c config) hydrateActive() bool {
	if c.Runtime != nil && strings.TrimSpace(c.Runtime.Hydrate) != "" {
		return true
	}
	return c.hydratorConfig().MCP.Count() > 0
}

func (c config) usesRuntime(name string) bool {
	if c.planRuntime() == name || c.codeRuntime() == name {
		return true
	}
	return c.hydrateActive() && c.hydrateRuntime() == name
}

func (c config) adkConfig() (adk.Config, error) {
	if c.Runtime == nil || c.Runtime.ADK == nil {
		return adk.Config{}, errors.New("runtime.adk is required when an active stage uses adk")
	}
	mcfg := *c.Runtime.ADK
	if err := mcfg.Validate(); err != nil {
		return adk.Config{}, fmt.Errorf("runtime.adk: %w", err)
	}
	return adk.Config{
		Models:       mcfg,
		DefaultModel: cmp.Or(strings.TrimSpace(mcfg.DefaultModel), models.DefaultModel),
		MaxSteps:     mcfg.MaxSteps,
	}, nil
}

func (c config) stageModelDefaults() orchestrator.StageModelDefaults {
	d := orchestrator.StageModelDefaults{
		CodeRuntime:     c.codeRuntime(),
		PlanRuntime:     c.planRuntime(),
		HydrateRuntime:  c.hydrateRuntime(),
		CodeBuiltin:     models.DefaultModel,
		PlanBuiltin:     models.DefaultPlanModel,
		HydratorBuiltin: models.DefaultHydratorModel,
	}
	if c.Runtime != nil && c.Runtime.ADK != nil {
		d.CodeOverride = strings.TrimSpace(c.Runtime.ADK.DefaultModel)
		d.PlanOverride = strings.TrimSpace(c.Runtime.ADK.PlanModel)
		d.HydratorOverride = strings.TrimSpace(c.Runtime.ADK.HydratorModel)
	}
	return d
}

func (c config) hydratorConfig() ctxbundle.Config {
	if c.Hydrator == nil {
		return ctxbundle.Config{}
	}
	return *c.Hydrator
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
// configSecrets are the secret files the App and orchestrator configs name now.
func (c config) adkMCPConfigPath(ownDir string) string {
	if c.Runtime != nil && c.Runtime.ADK != nil && strings.TrimSpace(c.Runtime.ADK.MCPConfigFile) != "" {
		return app.ExpandHome(strings.TrimSpace(c.Runtime.ADK.MCPConfigFile))
	}
	return mcp.DefaultConfigPath(ownDir)
}

func (e *env) adkMCPConfigPath(c config) string {
	own := e.stateRoot
	if abs, err := filepath.Abs(own); err == nil {
		own = abs
	}
	return c.adkMCPConfigPath(own)
}

func (e *env) configSecrets() ([]string, error) {
	c, err := loadConfig(e.orchPath)
	if err != nil {
		return nil, err
	}
	return append(app.SecretPaths(e.appPath, e.login()), e.secretFiles(c)...), nil
}

func (e *env) secretFiles(c config) []string {
	files := c.secretFiles()
	if c.Runtime != nil && c.Runtime.ADK != nil {
		if p := e.adkMCPConfigPath(c); p != "" {
			files = append(files, mcp.SecretFiles(p)...)
		}
	}
	return files
}

func (c config) secretFiles() []string {
	var files []string
	if c.Jira != nil {
		files = append(files, app.ExpandHome(c.Jira.TokenFile))
	}
	if c.Teams != nil && c.Teams.WebhookFile != "" {
		files = append(files, app.ExpandHome(c.Teams.WebhookFile))
	}
	if w := c.Webhooks; w != nil {
		for _, f := range []string{w.GitHubSecretFile, w.JiraSecretFile} {
			if f != "" {
				files = append(files, app.ExpandHome(f))
			}
		}
	}
	if c.Runtime != nil && c.Runtime.ADK != nil {
		files = append(files, c.Runtime.ADK.SecretFiles()...)
		if p := strings.TrimSpace(c.Runtime.ADK.MCPConfigFile); p != "" {
			files = append(files, mcp.SecretFiles(app.ExpandHome(p))...)
		}
		if c.Runtime.ADK.Provider == models.ProviderVertex && strings.TrimSpace(c.Runtime.ADK.CredentialsFile) == "" {
			if home, err := os.UserHomeDir(); err == nil && home != "" {
				files = append(files, filepath.Join(home, ".config", "gcloud"))
			}
			if gac := strings.TrimSpace(os.Getenv("GOOGLE_APPLICATION_CREDENTIALS")); gac != "" {
				files = append(files, app.ExpandHome(gac))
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

// approval says which planned work goes ahead without waiting for the owner's
// /approve. By default, every ticket waits for approval.
type approval struct {
	// Skip lists kind:risk pairs, such as "docs:low", that go ahead without
	// approval. It is empty unless set: the kind and risk come from a model
	// that reads the ticket, and a ticket can talk it into either, so each
	// entry trusts whoever can write the tickets.
	Skip []string `json:"skip,omitempty"`
}

// pickedUp is whether a ticket hears when its work starts: unless the
// config says not.
func (c config) pickedUp() bool { return c.PickedUp == nil || *c.PickedUp }

// needsApproval turns the approval config into the orchestrator's policy:
// every ticket waits for the owner's /approve unless its kind:risk is listed
// in approval.skip.
func (c config) needsApproval() func(store.Record) bool {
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
		if !ok || !slices.Contains(planner.Kinds, kind) || !slices.Contains(planner.Risks, risk) {
			return fmt.Errorf("approval skip %q must be kind:risk, with a kind from %v and a risk from %v", e, planner.Kinds, planner.Risks)
		}
	}
	return nil
}

type githubRepo = app.RepoOverride

type teamsConfig struct {
	WebhookFile string `json:"webhook_file"` // the Power Automate workflow's URL; readable by its owner only
	// Off posts nothing to Teams, while keeping the webhook file for when
	// it is on again.
	Off bool `json:"off,omitempty"`
}

type jiraConfig struct {
	BaseURL   string `json:"base_url"`
	Email     string `json:"email"`
	TokenFile string `json:"token_file"` // an API token of the owner's; readable by its owner only
	// Projects lists the Jira project keys whose tickets qualify, such as
	// ["PROJ", "KW"].
	Projects []string `json:"projects"`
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
	if found := secretscan.Found(string(b)); len(found) > 0 {
		return config{}, fmt.Errorf("%s holds what looks like a credential (%s): keep it in a file of its own, which the config names", path, strings.Join(found, ", "))
	}
	// An unknown key is an error, not a default: a misspelt "skip" would
	// otherwise leave approval as it was without a word.
	c := config{MaxConcurrent: worker.DefaultConcurrency}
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
	if c.MaxConcurrent < 1 || c.MaxConcurrent > worker.MaxConcurrency {
		return config{}, fmt.Errorf("max_concurrent %d isn't between 1 and %d", c.MaxConcurrent, worker.MaxConcurrency)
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
	seenRepos := map[string]bool{}
	for _, g := range c.GitHub {
		if err := g.Validate(); err != nil {
			return config{}, err
		}
		if seenRepos[g.Repo] {
			return config{}, fmt.Errorf("github repo %s is listed more than once", g.Repo)
		}
		seenRepos[g.Repo] = true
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
		if j.BaseURL == "" || j.Email == "" || j.TokenFile == "" {
			return config{}, errors.New("jira needs base_url, email and token_file")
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
	if t := c.Teams; t != nil && strings.TrimSpace(t.WebhookFile) == "" {
		return config{}, errors.New("teams needs webhook_file")
	}
	for i := range c.Schedules {
		c.Schedules[i].Normalize()
	}
	if err := orchestrator.ValidateSchedules(c.Schedules); err != nil {
		return config{}, err
	}
	if c.Hydrator != nil {
		if err := c.Hydrator.Validate(); err != nil {
			return config{}, err
		}
	}
	if err := validateRuntime(c); err != nil {
		return config{}, err
	}
	return c, nil
}

func validateRuntime(c config) error {
	if rt := c.Runtime; rt != nil {
		for _, field := range []struct {
			name, val string
		}{
			{"runtime.default", rt.Default},
			{"runtime.plan", rt.Plan},
			{"runtime.code", rt.Code},
			{"runtime.hydrate", rt.Hydrate},
		} {
			v := strings.TrimSpace(field.val)
			if v != "" && v != runtimeAgy && v != runtimeADK {
				return fmt.Errorf("%s %q must be %s or %s", field.name, field.val, runtimeAgy, runtimeADK)
			}
		}
		if rt.ADK != nil {
			if err := rt.ADK.Validate(); err != nil {
				return fmt.Errorf("runtime.adk: %w", err)
			}
		}
	}
	if c.usesRuntime(runtimeADK) && (c.Runtime == nil || c.Runtime.ADK == nil) {
		return errors.New("runtime.adk is required when any active stage uses adk")
	}
	return nil
}

// checkProjects says what is wrong with Jira's projects, if anything: each
// entry is a valid project key and listed at most once.
func checkProjects(projects []string) error {
	seen := map[string]bool{}
	for _, key := range projects {
		if !projectKey.MatchString(key) {
			return fmt.Errorf("jira project %q isn't a project's key, such as KW", key)
		}
		if seen[key] {
			return fmt.Errorf("jira project %s is listed more than once", key)
		}
		seen[key] = true
	}
	return nil
}

// minEvery is the shortest time between passes.
const minEvery = 30 * time.Second

// defaultPruneDays is how many days after a record finishes its tasks'
// files are cleared, unless the config says otherwise; maxPruneDays is the
// most it may say, ten years.
const (
	defaultPruneDays = 14
	maxPruneDays     = 3650
)

// env is where things are, and the parts built from them.
type env struct {
	orchPath, appPath, loginPath, stateRoot, outputs, queueDir string
	// queueLock is shared by the passes and the worker socket, when serve
	// offers one, so they use the queue one at a time.
	queueLock *sync.Mutex
	// jiraHTTP is the client the page's and doctor's Jira checks ask with:
	// nil for the default, and in tests one that reaches a fake Jira.
	jiraHTTP *http.Client
	// reach checks whether a remote URL has branch in doctor; nil for gitx.Reach.
	reach func(ctx context.Context, url, branch string) error
}

// testJiraHTTP is the client every command asks Jira with, in tests alone,
// where it reaches a fake Jira; nil otherwise, for the default.
var testJiraHTTP *http.Client

func newFlags(name string) (*flag.FlagSet, *env) {
	home, _ := os.UserHomeDir()
	root := filepath.Join(home, layout.HomeDirName)
	e := &env{jiraHTTP: testJiraHTTP}
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.StringVar(&e.orchPath, "orchestrator", filepath.Join(root, "orchestrator.json"), "the orchestrator config")
	fs.StringVar(&e.appPath, "app", filepath.Join(root, "github-app.json"), "the GitHub App config")
	fs.StringVar(&e.loginPath, "github-login", "", "your GitHub login, from orchestrator login, readable only by you; by default the one the App config names, or "+app.DefaultLogin)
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
	if err := os.MkdirAll(own, layout.DirMode); err != nil {
		return flow.Dirs{}, err
	}
	return flow.Dirs{Outputs: layout.Layout{State: outputs}, Own: own}, nil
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
	release, err := lock.Acquire(filepath.Join(dirs.Own, layout.LocksDir), "orchestrator")
	if err != nil {
		return nil, nil, err
	}
	repos := e.loadRepo
	var planStage *planner.Planner
	if c.planRuntime() == runtimeADK {
		planStage, err = e.buildPlanner(c, layout.Layout{State: dirs.Outputs.State}, false, repos)
		if err != nil {
			release()
			return nil, nil, fmt.Errorf("planner: %w", err)
		}
	}
	ctxStore := hydrator.Store{Root: filepath.Join(dirs.Own, "context")}
	o := &orchestrator.Orchestrator{
		Table:               store.Dir{Root: filepath.Join(dirs.Own, layout.TableDir)},
		Queue:               queue.Dir{Root: e.queueDir, Lock: e.queueLock},
		GitHub:              githubFlows{ac: ac, loadApp: e.appConfig, repos: repos, dirs: dirs},
		Sources:             sourcesWithHTTP(e.orchPath, c, ac, e.appConfig, e.passRepoResolver, e.jiraHTTP),
		Repos:               repos,
		RepoList:            e.repoConfigs,
		RouteRepos:          e.routeRepoConfigs,
		Results:             dirs.Result,
		Progress:            dirs.Progress,
		LatestAttemptResult: dirs.LatestAttemptResult,
		HasPatch:            dirs.HasPatch,
		ClearState: func(rec store.Record) error {
			return dirs.ClearReset(pruneTarget(rec))
		},
		Prune: func(rec store.Record) error {
			_, err := dirs.Prune(pruneTarget(rec))
			return err
		},
		PruneAfter:      time.Duration(*c.PruneDays) * 24 * time.Hour,
		MaxAttempts:     c.MaxAttempts,
		Label:           c.Label,
		NeedsApproval:   c.needsApproval(),
		PickedUp:        c.pickedUp(),
		Now:             time.Now,
		Notify:          liveNotifier(e.orchPath, c),
		Teams:           teamsPoster(e.orchPath, c, e.jiraHTTP),
		AgentModel:      e.agentModel,
		Schedules:       e.schedules,
		DisableSchedule: e.disableSchedule,
		Hydrate:         liveHydrator(e.orchPath, c, ctxStore),
		HydrateMCP:      liveMCPHydrator(e.orchPath, c, ctxStore, dirs.Own, hydrator.MCPCatalogPath(dirs.Own), filepath.Join(dirs.Outputs.State, layout.PlansDir), e.agentModel, true, nil),
		LoadContext:     loadCachedContext(ctxStore),
	}
	if planStage != nil {
		o.Triager, o.Planner = planStage, planStage
	}
	return o, release, nil
}

func liveNotifier(path string, c config) func(ctx context.Context, n notify.Notice) error {
	if runtime.GOOS != "darwin" {
		return nil
	}
	return func(ctx context.Context, n notify.Notice) error {
		edits.Lock()
		if fresh, err := loadConfig(path); err == nil {
			c = fresh
		}
		fn := c.notifier()
		edits.Unlock()
		if fn == nil {
			return nil
		}
		return fn(ctx, n)
	}
}

type liveTeams struct {
	path string
	c    config
	hc   *http.Client
	url  string
	err  error
	read bool
}

func teamsPoster(path string, c config, hc *http.Client) orchestrator.TeamsPoster {
	return &liveTeams{path: path, c: c, hc: hc}
}

func (l *liveTeams) Poster() (orchestrator.TeamsPoster, error) {
	edits.Lock()
	fresh, err := loadConfig(l.path)
	if err == nil {
		l.c = fresh
	}
	if err == nil || !l.read {
		l.read, l.url, l.err = true, "", nil
		if l.c.Teams != nil && !l.c.Teams.Off {
			l.url, l.err = readSecret(app.ExpandHome(l.c.Teams.WebhookFile))
			if l.err == nil {
				l.url, l.err = notify.CheckTeamsURL(l.url)
			}
		}
	}
	tc := l.c.Teams
	webhookURL, werr := l.url, l.err
	edits.Unlock()
	if tc == nil || tc.Off {
		return nil, nil
	}
	if werr != nil {
		return nil, fmt.Errorf("teams: %w", werr)
	}
	return notify.Teams{WebhookURL: webhookURL, HTTP: l.hc}, nil
}

func (l *liveTeams) PostThread(ctx context.Context, th notify.TeamsThread) error {
	p, err := l.Poster()
	if err != nil || p == nil {
		return err
	}
	return p.PostThread(ctx, th)
}

func (l *liveTeams) PostReply(ctx context.Context, r notify.TeamsReply) error {
	p, err := l.Poster()
	if err != nil || p == nil {
		return err
	}
	return p.PostReply(ctx, r)
}

// sources builds the ticket sources for one pass, each with the login's
// token as it stands then, renewed if it's due.
//
// The ticket sources are read from the config at path on each pass, so
// what the page saves, Jira and the repos whose issues are tickets, takes
// effect on the next pass, with the token file, which is read each pass too.
// A config that can't be read leaves them as they were, and says so.
func sources(path string, c config, ac app.Config, loadApp func() (app.Config, error), passRepos func(context.Context, []githubRepo) func(string) (repoconfig.Config, error)) func(context.Context) ([]tickets.Source, error) {
	return sourcesWithHTTP(path, c, ac, loadApp, passRepos, nil)
}

func sourcesWithHTTP(path string, c config, ac app.Config, loadApp func() (app.Config, error), passRepos func(context.Context, []githubRepo) func(string) (repoconfig.Config, error), jiraHTTP *http.Client) func(context.Context) ([]tickets.Source, error) {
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
		if loadApp != nil {
			if freshApp, aerr := loadApp(); aerr == nil {
				ac = freshApp
			} else {
				errs = append(errs, fmt.Errorf("the App config is as it was, since it can't be read: %w", aerr))
			}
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
		repos := passRepos(ctx, c.GitHub)
		var ghClient githubapp.Client
		hasGHClient := false
		var ghClientErr error
		ghClientForPass := func() (githubapp.Client, error) {
			if !hasGHClient {
				ghClient, _, ghClientErr = app.NewSession(ac).Client(ctx)
				hasGHClient = true
			}
			return ghClient, ghClientErr
		}
		for _, g := range c.GitHub {
			src, err := githubSourceWithClient(c, ac, repos, ghClientForPass, g.Repo)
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
				allRepos := c.repoNames()
				jiraRepos := allRepos
				if ac.IsTokenAuth() {
					jiraRepos = c.activeRepoNames()
				}
				var src tickets.Source = &tickets.Jira{BaseURL: j.BaseURL, API: j.api(), Auth: auth, Projects: j.Projects, Repos: jiraRepos, KnownRepos: allRepos, Label: c.Label, HTTP: jiraHTTP}
				if j.Off || len(j.Projects) == 0 {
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

func (offSource) IntakeEnabled() bool { return false }

func (s offSource) TriggerLabel() string { return tickets.TriggerLabel(s.Source) }

func (offSource) Find(context.Context) ([]tickets.Ticket, error) { return nil, nil }

// taking reports whether a source takes new tickets or a schedule is on.
func (c config) taking() bool {
	for _, g := range c.GitHub {
		if !g.Off {
			return true
		}
	}
	for _, s := range c.Schedules {
		if !s.Off {
			return true
		}
	}
	return c.Jira != nil && !c.Jira.Off && len(c.Jira.Projects) > 0
}

func githubSourceWithClient(c config, ac app.Config, repos func(string) (repoconfig.Config, error), clientFn func() (githubapp.Client, error), name string) (tickets.Source, error) {
	rc, err := repos(name)
	if err != nil {
		return nil, err
	}
	owner, repo, err := app.GitHubRepo(rc.CloneURL)
	if err != nil {
		return nil, err
	}
	client, err := clientFn()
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
	if info.Mode().Perm()&layout.PrivatePermMask != 0 {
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
	ac      app.Config
	loadApp func() (app.Config, error)
	repos   func(string) (repoconfig.Config, error)
	dirs    flow.Dirs
}

func (g githubFlows) currentApp() app.Config {
	if g.loadApp != nil {
		if fresh, err := g.loadApp(); err == nil {
			return fresh
		}
	}
	return g.ac
}

func (g githubFlows) Publish(ctx context.Context, t task.Task) (flow.Published, error) {
	cfg, err := g.repos(t.Repo)
	if err != nil {
		return flow.Published{}, err
	}
	return flow.Publish(ctx, g.currentApp(), t, cfg, g.dirs)
}

func (g githubFlows) PublishedPR(ctx context.Context, t task.Task) (int, string, error) {
	if t.Repo == "" {
		return 0, "", nil
	}
	cfg, err := g.repos(t.Repo)
	if err != nil {
		return 0, "", err
	}
	return flow.PublishedPR(ctx, g.currentApp(), t, cfg, g.dirs)
}

func (g githubFlows) PlanRound(ctx context.Context, repo string, number int) (flow.Plan, error) {
	cfg, err := g.repos(repo)
	if err != nil {
		return flow.Plan{}, err
	}
	return flow.PlanRound(ctx, g.currentApp(), cfg, g.dirs, number)
}

func (g githubFlows) ObservePR(ctx context.Context, repo string, number int) (flow.PRReviewObservation, error) {
	cfg, err := g.repos(repo)
	if err != nil {
		return flow.PRReviewObservation{}, err
	}
	return flow.ObservePR(ctx, g.currentApp(), cfg, g.dirs, number)
}

func (g githubFlows) HandOff(ctx context.Context, repo string, number int, why string) error {
	cfg, err := g.repos(repo)
	if err != nil {
		return err
	}
	return flow.HandOff(ctx, g.currentApp(), cfg, g.dirs, number, why)
}

func (g githubFlows) State(ctx context.Context, repo string, number int) (flow.PRState, error) {
	cfg, err := g.repos(repo)
	if err != nil {
		return "", err
	}
	return flow.State(ctx, g.currentApp(), cfg, number)
}

func (g githubFlows) Adopt(ctx context.Context, repo string, number int, agentOpened bool) (resolve.PR, error) {
	cfg, err := g.repos(repo)
	if err != nil {
		return resolve.PR{}, err
	}
	return flow.Adopt(ctx, g.currentApp(), cfg, g.dirs, number, agentOpened)
}

func (g githubFlows) Disconnect(ctx context.Context, repo string, number int) error {
	cfg, err := g.repos(repo)
	if err != nil {
		return err
	}
	return flow.Disconnect(ctx, g.currentApp(), cfg, number)
}

func pruneTarget(rec store.Record) flow.PruneTarget {
	runIDs := make([]string, 0, len(rec.Runs))
	for _, r := range rec.Runs {
		runIDs = append(runIDs, r.TaskID)
	}
	return flow.PruneTarget{
		RecordID: rec.ID,
		TaskID:   rec.Task.ID,
		RunIDs:   runIDs,
		Repo:     rec.Task.Repo,
		PR:       rec.PR,
	}
}

func activeRecord(rec store.Record) flow.ActiveRecord {
	return flow.ActiveRecord{
		RecordID: rec.ID,
		State:    string(rec.State),
		TaskID:   rec.Task.ID,
		Repo:     rec.Ticket.Repo,
		PR:       rec.PR,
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
