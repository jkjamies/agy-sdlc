// Command agy-orchestrator decides when work starts and moves it along.
//
//	agy-orchestrator init               make this machine's folders and first configs, keeping what is there
//	agy-orchestrator account list | add | set | remove
//	                                    list, add, update, or remove GitHub accounts in accounts/<id>.json
//	agy-orchestrator repo set | infer | issues | coderabbit | coderabbit-deep | coderabbit-verify | sync
//	                                    change a repo's settings, infer its toolchain, take its GitHub issues, toggle CodeRabbit review, deep review or verify, or sync repos
//	agy-orchestrator app set            change shared GitHub defaults in github-app.json
//	agy-orchestrator jira set | test    test Jira's details, and save them
//	agy-orchestrator jira on | off      take Jira's tickets, or stop, keeping its settings
//	agy-orchestrator teams set | test   send a test card to Teams, and save the webhook URL
//	agy-orchestrator teams on | off     post to Teams, or stop, keeping its webhook URL
//	agy-orchestrator schedule           list, add, enable, pause, run or remove scheduled prompts
//	agy-orchestrator edit FILE          change any config in an editor, saved once it would load
//	agy-orchestrator agy-rules          list the rules agy needs, and with --write add them
//	agy-orchestrator hydrator status|set|mcp sync|mcp status|mcp set
//	                                    view or configure ticket context hydrator limits and MCP tools
//	agy-orchestrator notify             send a test notification
//	agy-orchestrator doctor             check this machine is ready, and say how to fix what isn't
//	agy-orchestrator start              serve under launchd, with the page, and open it; on a Mac
//	agy-orchestrator stop               stop what start runs, and keep it from starting at login
//	agy-orchestrator page               open the page, where work stands and the owner acts on it
//	agy-orchestrator pause [ID] | resume
//	                                    hold every pass and task, pause one active record, or let them go again
//	agy-orchestrator tick               one pass: tickets in, results in, every record a step on
//	agy-orchestrator serve [--every D]  a pass every D, two minutes by default, until stopped
//	agy-orchestrator serve --shared-user
//	                                    the same, running the tasks too, on a single-user machine
//	agy-orchestrator serve --page ADDR  the same, with the page on a loopback address
//	agy-orchestrator list               the task table
//	agy-orchestrator adopt PR|ID        take over an open pull request, or reconnect one dropped
//	agy-orchestrator cancel ID          abort a pre-PR ticket, remove its trigger label, and clear local outputs
//	agy-orchestrator drop ID            disconnect from a record's open pull request (keeping PR, branch, and label for adopt)
//	agy-orchestrator retry --id ID [--continue | --reset]
//	                                    retry keeping plan, reset to re-plan, or continue from saved patch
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
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/hydrator/hydrator"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/orchestrator"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
	"github.com/jkjamies/agy-sdlc/internal/planner/models"
	"github.com/jkjamies/agy-sdlc/internal/planner/planner"
	"github.com/jkjamies/agy-sdlc/internal/platform/app"
	"github.com/jkjamies/agy-sdlc/internal/platform/buildinfo"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/lock"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/publisher/flow"
	"github.com/jkjamies/agy-sdlc/internal/publisher/resolve"
)

const usageText = "usage: agy-orchestrator init [--account ID] [--client-id ID --owner LOGIN | --token --owner LOGIN] | account list|add|set|remove [flags] | repo set NAME [flags] | repo verify NAME [flags] | repo infer NAME | repo issues|coderabbit|coderabbit-deep|coderabbit-verify NAME on|off | repo sync [--account ID] [--refresh] | app set [--max-rounds N] [--cap-label LABEL] [--review-bot BOT]... | jira set|test [flags] | jira on|off | teams set|test | teams on|off | schedule list|set|on|off|run|remove | edit app|account ID|orchestrator | agy-rules [--write] | hydrator status|set|mcp sync|status|set [flags] | verifier status|set [flags] | notify | doctor | start [serve's flags] | stop | page [--print] | pause [ID] | resume | tick | serve [--every 2m] [--shared-user] [--page ADDR] | list [--all] | show ID | usage | adopt OWNER/REPO#N|URL|ID | drop ID | cancel ID | retry --id ID [--continue | --reset] | approve --id ID | model list|set|pick | login [--account ID] [--token] | logout [--account ID] | whoami [--account ID] | version  [--orchestrator FILE] [--app FILE] [--github-login FILE] [--state DIR] [--queue DIR] [--outputs DIR]"

// commands are the orchestrator's commands, by name, which the runbook's
// Commands table lists, each, and no other.
func commands() map[string]func([]string) (int, error) {
	return map[string]func([]string) (int, error){"tick": tickCmd, "serve": serveCmd, "list": listCmd, "retry": retryCmd,
		"approve": approveCmd, "login": loginCmd, "logout": logoutCmd, "whoami": whoamiCmd, "init": initCmd, "doctor": doctorCmd,
		"start": startCmd, "stop": stopCmd, "page": pageCmd, "pause": pauseCmd, "resume": resumeCmd, "repo": repoCmd,
		"account": accountCmd, "app": appCmd, "edit": editCmd, "jira": jiraCmd, "teams": teamsCmd, "schedule": scheduleCmd, "model": modelCmd, "show": showCmd, "cancel": cancelCmd,
		"adopt": adoptCmd, "drop": dropCmd, "usage": usageCmd,
		"agy-rules": agyRulesCmd, "hydrator": hydratorCmd, "verifier": verifierCmd, "notify": notifyCmd,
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
	fs.StringVar(&e.loginPath, "github-login", "", "your GitHub login, from agy-orchestrator login, readable only by you; by default the one the App config names, or "+app.DefaultLogin)
	fs.StringVar(&e.stateRoot, "state", filepath.Join(root, "orchestrator"), "the orchestrator's own state: the task table, publish records, planned rounds and locks")
	fs.StringVar(&e.outputs, "outputs", filepath.Join(root, "state"), "the worker's state root, read for its results and never trusted")
	fs.StringVar(&e.queueDir, "queue", filepath.Join(root, "queue"), "the task queue the worker serves")
	return fs, e
}

// loginFile is the owner's login file: --github-login when given and at most
// one account is configured, or else configured, the account's login file.
func (e *env) loginFile(configured string, totalAccounts int) string {
	if e.loginPath != "" && totalAccounts <= 1 {
		return app.ExpandHome(e.loginPath)
	}
	return configured
}

func (e *env) applySingleLoginOverride(ac app.Config, totalAccounts int) app.Config {
	if e.loginPath != "" && totalAccounts <= 1 {
		ac.Login = app.ExpandHome(e.loginPath)
	}
	return ac
}

// registry loads the GitHub defaults and all accounts beside e.appPath.
func (e *env) registry() (app.Registry, error) {
	return app.LoadRegistry(e.appPath)
}

// resolveTargetAccount resolves an explicit --account flag or auto-selects the
// sole account file in accounts/. It fails closed when 0 or 2+ accounts exist
// and accountID is omitted.
func (e *env) resolveTargetAccount(accountID string) (string, string, error) {
	if accountID != "" {
		if !app.ValidAccountID(accountID) {
			return "", "", errInvalidAccountID
		}
		return accountID, app.AccountPath(e.appPath, accountID), nil
	}
	ids, err := listAccountFiles(app.AccountsDir(e.appPath))
	if err != nil {
		return "", "", err
	}
	switch len(ids) {
	case 0:
		return "", "", fmt.Errorf("%w: run agy-orchestrator init or agy-orchestrator account add", app.ErrNoAccounts)
	case 1:
		return ids[0], app.AccountPath(e.appPath, ids[0]), nil
	default:
		return "", "", fmt.Errorf("%w (%s)", app.ErrAccountRequired, strings.Join(ids, ", "))
	}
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
	reg, err := e.registry()
	if err != nil {
		return nil, nil, err
	}
	if len(reg.Order) == 0 {
		return nil, nil, fmt.Errorf("%w: run agy-orchestrator init or agy-orchestrator account add", app.ErrNoAccounts)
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
	var agents *planner.Agents
	if c.Models != nil {
		pair, err := models.New(context.Background(), *c.Models)
		if err != nil {
			release()
			return nil, nil, fmt.Errorf("models: %w", err)
		}
		agents = &planner.Agents{
			Fast:      pair.Fast,
			Strong:    pair.Strong,
			FastWhy:   c.Models.Provider + " fast config",
			StrongWhy: c.Models.Provider + " strong config",
		}
	}
	ctxStore := hydrator.Store{Root: filepath.Join(dirs.Own, "context")}
	sourcesFn := sourcesWithHTTP(e.orchPath, c, reg, e.registry, e.applySingleLoginOverride, e.passRepoResolver, e.jiraHTTP)
	plansDir := filepath.Join(dirs.Outputs.State, layout.PlansDir)
	table := store.Dir{Root: filepath.Join(dirs.Own, layout.TableDir)}
	fallbackHyd := newUnifiedHydrator(unifiedHydratorOptions{
		orchPath:       e.orchPath,
		baseConfig:     c,
		ctxStore:       ctxStore,
		sourcesFn:      sourcesFn,
		ghAPIFor:       e.githubAPIForRepo,
		localBlob:      localBlobLookup(e.repoConfigs, dirs.Outputs.State),
		loadDiscussion: loadDiscussionFromTable(table),
		loadTriage:     loadTriageFromTable(table),
		catalogPath:    hydrator.MCPCatalogPath(dirs.Own),
		plansDir:       plansDir,
		stateRoot:      dirs.Outputs.State,
		ownRoot:        dirs.Own,
		chooseModel:    e.agentModel,
		sandbox:        true,
	})
	prDirs := dirs
	prDirs.PRAuthor = flow.DefaultPRAuthor("agy")
	o := &orchestrator.Orchestrator{
		Table:               table,
		Queue:               queue.Dir{Root: e.queueDir, Lock: e.queueLock},
		GitHub:              githubFlows{reg: reg, loadReg: e.registry, loginOf: e.applySingleLoginOverride, repos: repos, dirs: prDirs},
		Sources:             sourcesFn,
		Repos:               repos,
		RepoList:            e.repoConfigs,
		AccountWeb:          e.accountWeb,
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
		VerifierConfig:  e.configVerifier,
		Schedules:       e.schedules,
		DisableSchedule: e.disableSchedule,
		BranchExistsFor: e.branchExistsFor,
		PrepareMirror:   e.prepareMirror(dirs.Outputs.State),
		Hydrate:         fallbackHyd.fallbackFunc(),
		StageDiscussion: ctxStore.StageDiscussionRound,
		StageTriage:     ctxStore.StageTriageNotes,
		LoadContext:     loadCachedContext(ctxStore),
		ReproDir:        dirs.ReproDir,
	}
	if agents != nil {
		o.Triager, o.Planner = agents, agents
	}
	return o, release, nil
}

func (e *env) githubAPIForRepo(ctx context.Context, owner, repo string) (tickets.API, error) {
	overrides := e.readGitHubRepos()
	var match *githubRepo
	for i := range overrides {
		g := overrides[i]
		if o, r, err := app.GitHubRepoFor(g.FullName, g.CloneURL, ""); err == nil && strings.EqualFold(o, owner) && strings.EqualFold(r, repo) {
			match = &g
			break
		}
	}
	if match == nil || match.Ambiguous || match.Account == "" {
		return nil, nil
	}
	reg, err := e.registry()
	if err != nil {
		return nil, err
	}
	ac, err := reg.ResolveForRepo(*match)
	if err != nil {
		return nil, err
	}
	ac = e.applySingleLoginOverride(ac, len(reg.Order))
	client, _, err := app.NewSession(ac).Client(ctx)
	if err != nil {
		return nil, err
	}
	return client, nil
}

// githubFlows is the orchestrator's side of publishing and review rounds,
// resolving each operation deterministically against the pinned record account
// or bound repository account and failing closed when unbound or unknown.
type githubFlows struct {
	reg     app.Registry
	loadReg func() (app.Registry, error)
	loginOf func(app.Config, int) app.Config
	repos   func(string) (repoconfig.Config, error)
	dirs    flow.Dirs
}

func (g githubFlows) currentRegistry() (app.Registry, error) {
	if g.loadReg != nil {
		return g.loadReg()
	}
	return g.reg, nil
}

func (g githubFlows) resolve(repo, pinnedAccount string) (app.Config, repoconfig.Config, error) {
	cfg, err := g.repos(repo)
	if err != nil {
		return app.Config{}, repoconfig.Config{}, err
	}
	account := cmp.Or(pinnedAccount, cfg.Account)
	if account == "" {
		return app.Config{}, repoconfig.Config{}, fmt.Errorf("%w: repo %s has no bound GitHub account; bind one with agy-orchestrator repo set %s --account ID", app.ErrUnboundAccount, repo, repo)
	}
	reg, err := g.currentRegistry()
	if err != nil {
		return app.Config{}, repoconfig.Config{}, err
	}
	ac, err := reg.ResolveAccount(account)
	if err != nil {
		return app.Config{}, repoconfig.Config{}, err
	}
	if g.loginOf != nil {
		ac = g.loginOf(ac, len(reg.Order))
	}
	return ac, cfg, nil
}

func (g githubFlows) Publish(ctx context.Context, account string, t task.Task) (flow.Published, error) {
	ac, cfg, err := g.resolve(t.Repo, cmp.Or(account, t.RepoConfig.Account))
	if err != nil {
		return flow.Published{}, err
	}
	return flow.Publish(ctx, ac, t, cfg, g.dirs)
}

func (g githubFlows) PublishedPR(ctx context.Context, account string, t task.Task) (int, string, error) {
	if t.Repo == "" {
		return 0, "", nil
	}
	ac, cfg, err := g.resolve(t.Repo, cmp.Or(account, t.RepoConfig.Account))
	if err != nil {
		return 0, "", err
	}
	return flow.PublishedPR(ctx, ac, t, cfg, g.dirs)
}

func (g githubFlows) PlanRound(ctx context.Context, repo, account string, number int, risk string) (flow.Plan, error) {
	ac, cfg, err := g.resolve(repo, account)
	if err != nil {
		return flow.Plan{}, err
	}
	return flow.PlanRoundWith(ctx, ac, cfg, g.dirs, number, flow.RoundOptions{Risk: risk})
}

func (g githubFlows) ObservePR(ctx context.Context, repo, account string, number int) (flow.PRReviewObservation, error) {
	ac, cfg, err := g.resolve(repo, account)
	if err != nil {
		return flow.PRReviewObservation{}, err
	}
	return flow.ObservePR(ctx, ac, cfg, g.dirs, number)
}

func (g githubFlows) HandOff(ctx context.Context, repo, account string, number int, why string) error {
	ac, cfg, err := g.resolve(repo, account)
	if err != nil {
		return err
	}
	return flow.HandOff(ctx, ac, cfg, g.dirs, number, why)
}

func (g githubFlows) State(ctx context.Context, repo, account string, number int) (flow.PRState, error) {
	ac, cfg, err := g.resolve(repo, account)
	if err != nil {
		return "", err
	}
	return flow.State(ctx, ac, cfg, number)
}

func (g githubFlows) Adopt(ctx context.Context, repo, account string, number int, agentOpened bool) (resolve.PR, error) {
	ac, cfg, err := g.resolve(repo, account)
	if err != nil {
		return resolve.PR{}, err
	}
	return flow.Adopt(ctx, ac, cfg, g.dirs, number, agentOpened)
}

func (g githubFlows) Disconnect(ctx context.Context, repo, account string, number int) error {
	ac, cfg, err := g.resolve(repo, account)
	if err != nil {
		return err
	}
	return flow.Disconnect(ctx, ac, cfg, number)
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
		Repo:     cmp.Or(rec.Task.Repo, rec.Ticket.Repo),
		PR:       rec.PR,
		PRURL:    rec.PRURL,
	}
}

func activeRecord(rec store.Record) flow.ActiveRecord {
	return flow.ActiveRecord{
		RecordID: rec.ID,
		State:    string(rec.State),
		TaskID:   rec.Task.ID,
		Repo:     rec.Ticket.Repo,
		PR:       rec.PR,
		PRURL:    rec.PRURL,
	}
}

// login is the primary login file, used when naming a fallback credential path.
func (e *env) login() string {
	if e.loginPath != "" {
		return app.ExpandHome(e.loginPath)
	}
	if reg, err := e.registry(); err == nil && len(reg.Order) > 0 {
		return reg.Accounts[reg.Order[0]].LoginPath()
	}
	return app.ExpandHome(app.DefaultLogin)
}

// accountLoginPaths returns the login file path for every configured account
// (plus --github-login when set, or DefaultLogin when none are configured).
func (e *env) accountLoginPaths() []string {
	var paths []string
	seen := map[string]bool{}
	add := func(p string) {
		if p == "" {
			return
		}
		p = filepath.Clean(p)
		if !seen[p] {
			seen[p] = true
			paths = append(paths, p)
		}
	}
	if e.loginPath != "" {
		add(app.ExpandHome(e.loginPath))
	}
	if reg, err := e.registry(); err == nil {
		for _, id := range reg.Order {
			add(reg.Accounts[id].LoginPath())
		}
	}
	if len(paths) == 0 {
		add(app.ExpandHome(app.DefaultLogin))
	}
	return paths
}

// credential names a GitHub credential of the owner's that the checks
// can read when this process runs them: any readable account login or cache,
// or the primary login path when none exists yet.
func (e *env) credential() string {
	if secret, ok := app.ReadableSecret(e.appPath, e.loginPath); ok {
		return secret
	}
	return e.login()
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
