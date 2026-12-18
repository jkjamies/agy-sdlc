package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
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
	"sync/atomic"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/notify"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/orchestrator"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
	"github.com/jkjamies/agy-sdlc/internal/planner/models"
	"github.com/jkjamies/agy-sdlc/internal/planner/planner"
	"github.com/jkjamies/agy-sdlc/internal/platform/app"
	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/lock"
	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
	"github.com/jkjamies/agy-sdlc/internal/worker/worker"
)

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
	// Hydrator configures ticket context hydrator attachment limits.
	Hydrator *ctxbundle.Config `json:"hydrator,omitempty"`
	// Verifier configures shared UI verification MCP driver settings and limits.
	Verifier *uiverify.GlobalConfig `json:"verifier,omitempty"`
}

func (c config) hydratorConfig() ctxbundle.Config {
	if c.Hydrator == nil {
		return ctxbundle.Config{}
	}
	return *c.Hydrator
}

func (c config) verifierConfig() uiverify.GlobalConfig {
	if c.Verifier == nil {
		return uiverify.GlobalConfig{}
	}
	return *c.Verifier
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

// configSecrets are the secret files the App and orchestrator configs name now.
func (e *env) configSecrets() ([]string, error) {
	c, err := loadConfig(e.orchPath)
	if err != nil {
		return nil, err
	}
	return append(app.SecretPaths(e.appPath, e.loginPath), c.secretFiles()...), nil
}

// configVerifier returns the global UI verifier configuration named in
// orchestrator.json now, so edits made through the CLI or Setup page take
// effect on the next task without restarting serve.
func (e *env) configVerifier() (*uiverify.GlobalConfig, error) {
	c, err := loadConfig(e.orchPath)
	if err != nil {
		return nil, err
	}
	return c.Verifier, nil
}

// secretFiles are the orchestrator's secrets besides the login: the Jira
// token, the Teams webhook and the webhooks' secrets.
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
	applyConfigDefaults(&c)
	if err := validateConfigTiming(c); err != nil {
		return config{}, err
	}
	if err := checkSkip(c.Approval.Skip); err != nil {
		return config{}, err
	}
	if err := validateConfigRepos(c.GitHub); err != nil {
		return config{}, err
	}
	if m := c.AgentModel; m != nil {
		if err := m.Validate(); err != nil {
			return config{}, fmt.Errorf("agent_model: %w", err)
		}
	}
	if err := validateWebhooks(c.Webhooks); err != nil {
		return config{}, err
	}
	if err := validateJiraConfig(c.Jira); err != nil {
		return config{}, err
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
	if c.Verifier != nil {
		if err := c.Verifier.Validate(); err != nil {
			return config{}, fmt.Errorf("verifier: %w", err)
		}
	}
	return c, nil
}

func applyConfigDefaults(c *config) {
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
	}
}

func validateConfigTiming(c config) error {
	if c.MaxConcurrent < 1 || c.MaxConcurrent > worker.MaxConcurrency {
		return fmt.Errorf("max_concurrent %d isn't between 1 and %d", c.MaxConcurrent, worker.MaxConcurrency)
	}
	if *c.PruneDays < 0 || *c.PruneDays > maxPruneDays {
		return fmt.Errorf("prune_days %d isn't between 0, for never, and %d", *c.PruneDays, maxPruneDays)
	}
	if every, err := time.ParseDuration(c.Every); err != nil {
		return fmt.Errorf("every: %w", err)
	} else if every < minEvery {
		return fmt.Errorf("every %s is under %s: each pass calls GitHub, Jira and the models", every, minEvery)
	}
	return nil
}

func validateConfigRepos(repos []githubRepo) error {
	seen := map[string]bool{}
	for _, g := range repos {
		if err := g.Validate(); err != nil {
			return err
		}
		if seen[g.Repo] {
			return fmt.Errorf("github repo %s is listed more than once", g.Repo)
		}
		seen[g.Repo] = true
	}
	return nil
}

func validateWebhooks(w *webhooks) error {
	if w == nil {
		return nil
	}
	_, port, err := net.SplitHostPort(w.Listen)
	if n, perr := strconv.Atoi(port); err != nil || perr != nil || n < 1 || n > 65535 {
		return fmt.Errorf("webhooks listen %q must be a host and a port, such as 127.0.0.1:8080, or :8080 on Cloud Run", w.Listen)
	}
	if w.GitHubSecretFile == "" && w.JiraSecretFile == "" {
		return errors.New("webhooks need github_secret_file, jira_secret_file or both: an event is taken only when signed")
	}
	return nil
}

func validateJiraConfig(j *jiraConfig) error {
	if j == nil {
		return nil
	}
	if j.BaseURL == "" || j.Email == "" || j.TokenFile == "" {
		return errors.New("jira needs base_url, email and token_file")
	}
	// The owner's API token travels in every request's header. The
	// URL isn't quoted: a password in it would be.
	if u, err := url.Parse(j.BaseURL); err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return errors.New("jira base_url must be https and a host, with no user or password, such as https://company.atlassian.net")
	}
	if err := checkProjects(j.Projects); err != nil {
		return err
	}
	// Not quoted: what was put there by mistake can be a token.
	if j.CloudID != "" && !tickets.CloudID.MatchString(j.CloudID) {
		return errors.New("jira cloud_id must be a cloud ID, 36 characters of lowercase hex and dashes, such as 0123abcd-0123-4567-89ab-0123456789ab")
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

// editMutex is a sync.Mutex with an optional hook called right before Lock
// blocks, so tests can deterministically observe contenders arriving at edits.
type editMutex struct {
	mu     sync.Mutex
	onLock atomic.Pointer[func()]
}

func (m *editMutex) Lock() {
	if fn := m.onLock.Load(); fn != nil {
		(*fn)()
	}
	m.mu.Lock()
}

func (m *editMutex) Unlock() {
	m.mu.Unlock()
}

// edits keeps the page's changes to the orchestrator config one at a time:
// two tabs saving at once would otherwise each write over the other's.
// Whatever in this process reads Jira's config and its token holds it too:
// a save writes the token before it switches the config, and a read
// between the two would pair the old site with the new token.
var edits editMutex

// editConfig changes the orchestrator config through change, on its JSON
// as it is, so every other key keeps its value, and writes it in place: a
// link to it stays a link. With no config yet, the change makes the first.
// A result serve wouldn't take is refused, and the file left as it was.
// before runs once the result is known good and before it is written, and
// its failure stops the write too.
func (e *env) editConfig(change func(map[string]json.RawMessage) error, before func() error) error {
	edits.Lock()
	defer edits.Unlock()
	return e.editConfigLocked(change, before)
}

func (e *env) editConfigLocked(change func(map[string]json.RawMessage) error, before func() error) error {
	path := e.orchPath
	if res, err := filepath.EvalSymlinks(path); err == nil {
		path = res
	}
	release, err := e.acquireConfigLock()
	if err != nil {
		return err
	}
	defer release()
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		// No config yet: the change makes the first.
		b, err = []byte("{}"), nil
	}
	if err != nil {
		return err
	}
	o, err := parseObject(b)
	if err != nil {
		return fmt.Errorf("%s: %w", e.orchPath, err)
	}
	m := maps.Clone(o.vals)
	if err := change(m); err != nil {
		return err
	}
	applyObjectEdits(o, m)
	out, err := o.JSON()
	if err != nil {
		return err
	}
	if found := secretscan.Found(string(out)); len(found) > 0 {
		return fmt.Errorf("it holds what looks like a credential (%s): keep it in a file of its own, which the config names", strings.Join(found, ", "))
	}
	tmp, err := writeValidatedConfigTemp(filepath.Dir(path), e.orchPath, out)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	if before != nil {
		if err := before(); err != nil {
			return err
		}
	}
	return os.Rename(tmp, path)
}

func (e *env) acquireConfigLock() (func(), error) {
	dir := strings.TrimSpace(e.stateRoot)
	if dir == "" {
		return func() {}, nil
	}
	locksDir := filepath.Join(dir, layout.LocksDir)
	info, err := os.Stat(locksDir)
	if err != nil || !info.IsDir() {
		return func() {}, nil
	}
	return lock.AcquireWait(context.Background(), locksDir, "orchestrator-config")
}

// applyObjectEdits updates o from m, keeping each existing key in its place
// and appending new keys in sorted order.
func applyObjectEdits(o *object, m map[string]json.RawMessage) {
	for _, k := range slices.Clone(o.keys) {
		if _, ok := m[k]; !ok {
			o.Delete(k)
		}
	}
	for _, k := range slices.Sorted(maps.Keys(m)) {
		if _, ok := o.vals[k]; !ok {
			o.keys = append(o.keys, k)
		}
		o.vals[k] = m[k]
	}
}

func writeValidatedConfigTemp(dir, displayPath string, out []byte) (string, error) {
	f, err := os.CreateTemp(dir, layout.TempFilePattern)
	if err != nil {
		return "", err
	}
	tmp := f.Name()
	_, werr := f.Write(out)
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Chmod(tmp, layout.FileMode)
	}
	if werr != nil {
		_ = os.Remove(tmp)
		return "", werr
	}
	if _, err := loadConfig(tmp); err != nil {
		_ = os.Remove(tmp)
		return "", fmt.Errorf("serve wouldn't take it: %s", strings.ReplaceAll(err.Error(), tmp, displayPath))
	}
	return tmp, nil
}

// editGitHubRepos runs fn on the orchestrator config's github list under
// editConfig. When fn reports changed, the updated list is stored back (or
// removed when empty).
func (e *env) editGitHubRepos(fn func([]githubRepo) ([]githubRepo, bool, error)) error {
	return e.editConfig(func(m map[string]json.RawMessage) error {
		var list []githubRepo
		if raw, ok := m["github"]; ok && string(raw) != "null" {
			if err := json.Unmarshal(raw, &list); err != nil {
				return fmt.Errorf("github: %w", err)
			}
		}
		next, changed, err := fn(list)
		if err != nil || !changed {
			return err
		}
		if len(next) == 0 {
			delete(m, "github")
			return nil
		}
		b, err := json.Marshal(next)
		m["github"] = b
		return err
	}, nil)
}
