// Command agy-orchestrator decides when work starts and moves it along.
//
//	agy-orchestrator init               make this machine's folders and first configs, keeping what is there
//	agy-orchestrator repo set | infer | issues | coderabbit | coderabbit-deep | coderabbit-verify | sync
//	                                    change a repo's settings, infer its toolchain, take its GitHub issues, toggle CodeRabbit review, deep review or verify, or sync repos
//	agy-orchestrator app set            change the App config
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

const usageText = "usage: agy-orchestrator init [--client-id ID --owner LOGIN | --token --owner LOGIN] | repo set NAME [flags] | repo infer NAME | repo issues|coderabbit|coderabbit-deep|coderabbit-verify NAME on|off | repo sync [--refresh] | app set [flags] | jira set|test [flags] | jira on|off | teams set|test | teams on|off | schedule list|set|on|off|run|remove | edit app|orchestrator | agy-rules [--write] | hydrator status|set|mcp sync|status|set [flags] | notify | doctor | start [serve's flags] | stop | page [--print] | pause [ID] | resume | tick | serve [--every 2m] [--shared-user] [--page ADDR] | list [--all] | show ID | usage | adopt OWNER/REPO#N|URL|ID | drop ID | cancel ID | retry --id ID [--continue | --reset] | approve --id ID | model list|set|pick | login [--token] | logout | whoami | version  [--orchestrator FILE] [--app FILE] [--github-login FILE] [--state DIR] [--queue DIR] [--outputs DIR]"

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
	sourcesFn := sourcesWithHTTP(e.orchPath, c, ac, e.appConfig, e.passRepoResolver, e.jiraHTTP)
	plansDir := filepath.Join(dirs.Outputs.State, layout.PlansDir)
	fallbackHyd := newUnifiedHydrator(unifiedHydratorOptions{
		orchPath:    e.orchPath,
		baseConfig:  c,
		ctxStore:    ctxStore,
		sourcesFn:   sourcesFn,
		ghClientFn:  e.githubAPIClient,
		localBlob:   localBlobLookup(e.repoConfigs, dirs.Outputs.State),
		catalogPath: hydrator.MCPCatalogPath(dirs.Own),
		plansDir:    plansDir,
		stateRoot:   dirs.Outputs.State,
		ownRoot:     dirs.Own,
		chooseModel: e.agentModel,
		sandbox:     true,
	})
	o := &orchestrator.Orchestrator{
		Table:               store.Dir{Root: filepath.Join(dirs.Own, layout.TableDir)},
		Queue:               queue.Dir{Root: e.queueDir, Lock: e.queueLock},
		GitHub:              githubFlows{ac: ac, loadApp: e.appConfig, repos: repos, dirs: dirs},
		Sources:             sourcesFn,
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
		Hydrate:         fallbackHyd.fallbackFunc(),
		LoadContext:     loadCachedContext(ctxStore),
	}
	if agents != nil {
		o.Triager, o.Planner = agents, agents
	}
	return o, release, nil
}

func (e *env) githubAPIClient(ctx context.Context) (tickets.API, error) {
	ac, err := e.appConfig()
	if err != nil {
		return nil, err
	}
	client, _, err := app.NewSession(ac).Client(ctx)
	if err != nil {
		return nil, err
	}
	return client, nil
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

func (g githubFlows) PlanRound(ctx context.Context, repo string, number int, risk string) (flow.Plan, error) {
	cfg, err := g.repos(repo)
	if err != nil {
		return flow.Plan{}, err
	}
	return flow.PlanRoundWith(ctx, g.currentApp(), cfg, g.dirs, number, flow.RoundOptions{Risk: risk})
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
