// Command agy-worker does the framework's work on this machine.
//
//	agy-worker run --task FILE
//	    Check out the repo, let agy make the change, and verify it with the
//	    repo's checks and a CodeRabbit review. Writes a result, a patch and logs.
//	agy-worker publish --task FILE
//	    Publish a verified result in the owner's name, through the GitHub App:
//	    open the pull request for a new task, or push a resolve task's fixes
//	    and answer its threads.
//	agy-worker resolve --repo NAME --pr N
//	    Plan a fix round for the unanswered review threads on an agent's pull
//	    request, as a task file for run and publish, or hand the pull request
//	    to a person at the round cap.
//	agy-worker serve [--queue DIR]
//	    Take tasks from the orchestrator's queue one at a time, run each as
//	    run does, and report the outcome back through the queue.
//
// Every command takes --config DIR, --work DIR, --state DIR and --app FILE.
// run and serve also take --sandbox and --shared-user.
//
// publish and resolve act with the owner's GitHub login; run executes code
// the agent wrote. So run refuses to start as a user that can read the
// login, unless --shared-user accepts that on a single-user machine.
//
// Exit codes: 0 done (ready for a PR, published, or nothing to do), 2 needs a
// person, 1 failed.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/agy"
	"github.com/jkjamies/agy-sdlc/internal/app"
	"github.com/jkjamies/agy-sdlc/internal/coderabbit"
	"github.com/jkjamies/agy-sdlc/internal/flow"
	"github.com/jkjamies/agy-sdlc/internal/lock"
	"github.com/jkjamies/agy-sdlc/internal/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/run"
	"github.com/jkjamies/agy-sdlc/internal/task"
)

const (
	defaultModel = "gemini-3.8-flash-high"
	usage        = "usage: agy-worker run --task FILE | publish --task FILE | resolve --repo NAME --pr N | serve [--queue DIR]  [--config DIR] [--work DIR] [--state DIR] [--sandbox=true] [--app FILE]"
)

func main() {
	commands := map[string]func([]string) (int, error){"run": runCmd, "publish": publishCmd, "resolve": resolveCmd, "serve": serveCmd}
	var cmd func([]string) (int, error)
	if len(os.Args) > 1 {
		cmd = commands[os.Args[1]]
	}
	if cmd == nil {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(1)
	}
	code, err := cmd(os.Args[2:])
	if err != nil {
		fmt.Fprintln(os.Stderr, "agy-worker:", err)
	}
	os.Exit(code)
}

// env is what every command shares: where things are on this machine.
type env struct {
	configDir  string
	workRoot   string
	stateRoot  string
	outputs    string
	appPath    string
	sandbox    bool
	ownerLogin string
	// keepCheckout leaves each task's checkout after its run, for run and
	// serve.
	keepCheckout bool
}

func newFlags(name string) (*flag.FlagSet, *env) {
	home, _ := os.UserHomeDir()
	e := &env{}
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.StringVar(&e.configDir, "config", "config/repos", "directory of repo configs")
	fs.StringVar(&e.workRoot, "work", filepath.Join(home, ".agy-sdlc", "work"), "checkouts; agy must be allowed to write here and nowhere else")
	fs.StringVar(&e.stateRoot, "state", filepath.Join(home, ".agy-sdlc", "state"), "git directories and outputs; must be outside --work")
	fs.StringVar(&e.appPath, "app", filepath.Join(home, ".agy-sdlc", "github-app.json"), "the GitHub App config, for publish and resolve")
	fs.StringVar(&e.outputs, "outputs", "", "for publish and resolve: the worker's state root, to read results from; --state by default")
	fs.BoolVar(&e.sandbox, "sandbox", true, "run agy with --sandbox")
	fs.StringVar(&e.ownerLogin, "owner-login", "", "when this user isn't the orchestrator's: the owner's GitHub login file, which this user must not be able to read")
	return fs, e
}

func (e *env) layout() (run.Layout, error) {
	l, err := run.NewLayout(e.workRoot, e.stateRoot)
	l.KeepCheckout = e.keepCheckout
	return l, err
}

// dirs is where publish and resolve read the worker's results and keep
// their own records: one state root on a single-user pilot, two in
// production.
func (e *env) dirs(layout run.Layout) (flow.Dirs, error) {
	outputs := layout
	if e.outputs != "" {
		abs, err := filepath.Abs(e.outputs)
		if err != nil {
			return flow.Dirs{}, err
		}
		outputs = run.Layout{State: abs}
	}
	return flow.Dirs{Outputs: outputs, Own: layout.State}, nil
}

// keyGuard refuses to run agent-written code as a user that can read the
// owner's GitHub login, or an App key left from before logins, unless
// shared says this is a single-user machine.
func (e *env) keyGuard(shared bool) error {
	secret, ok := app.ReadableSecret(e.appPath, e.ownerLogin)
	if !ok {
		return nil
	}
	if !shared {
		return fmt.Errorf("this user can read %s, a GitHub credential of the owner's, and the checks run code the agent wrote as this user. "+
			"Run the worker as a user that can't read it, or pass --shared-user to accept the risk on a single-user machine", secret)
	}
	fmt.Fprintf(os.Stderr, "agy-worker: warning: the checks can read %s, a GitHub credential of the owner's (--shared-user)\n", secret)
	return nil
}

func (e *env) locks(l run.Layout) string { return filepath.Join(l.State, "locks") }

// loadTask reads a task file and its repo config.
func (e *env) loadTask(path string) (task.Task, repoconfig.Config, error) {
	if path == "" {
		return task.Task{}, repoconfig.Config{}, errors.New("--task is required")
	}
	t, err := task.Load(path)
	if err != nil {
		return task.Task{}, repoconfig.Config{}, err
	}
	cfg, err := repoconfig.Load(e.configDir, t.Repo)
	return t, cfg, err
}

func runCmd(args []string) (int, error) {
	fs, e := newFlags("run")
	taskPath := fs.String("task", "", "task JSON file")
	shared := fs.Bool("shared-user", false, "run even though this user can read the owner's GitHub login; for a single-user machine")
	fs.BoolVar(&e.keepCheckout, "keep-checkout", false, "leave the task's checkout in place after the run, for debugging")
	if err := fs.Parse(args); err != nil {
		return 1, err
	}
	if err := e.keyGuard(*shared); err != nil {
		return 1, err
	}
	t, cfg, err := e.loadTask(*taskPath)
	if err != nil {
		return 1, err
	}
	layout, err := e.layout()
	if err != nil {
		return 1, err
	}
	release, err := lock.Acquire(e.locks(layout), "task-"+t.ID)
	if err != nil {
		return 1, err
	}
	defer release()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	res, err := e.execute(ctx, t, cfg, layout)
	if err != nil {
		return 1, err
	}
	report(res, layout)
	return exitCode(res.Outcome), nil
}

// execute runs one task. The caller holds the task's lock; execute adds the
// machine-wide agent lock, so only one agent runs at a time.
func (e *env) execute(ctx context.Context, t task.Task, cfg repoconfig.Config, layout run.Layout) (task.Result, error) {
	release, err := lock.Acquire(e.locks(layout), "agent")
	if err != nil {
		return task.Result{}, fmt.Errorf("another agent is running on this machine: %w", err)
	}
	defer release()
	agent, err := e.agent(t, cfg, layout)
	if err != nil {
		return task.Result{}, err
	}
	reviewer := coderabbit.Runner{
		Bin: "coderabbit", Timeout: 40 * time.Minute,
		// Versions are pinned per machine; the CLI must not update mid-run.
		Env: []string{"CODERABBIT_CLI_DISABLE_AUTO_UPDATE=true"},
	}
	res, err := run.Execute(ctx, t, cfg, layout, run.DefaultDeps(agent, reviewer))
	if err != nil {
		return res, fmt.Errorf("%s: %s, but result.json could not be written: %w", t.ID, res.Outcome, err)
	}
	return res, nil
}

// agent configures agy for a task, with the report schema for its kind.
func (e *env) agent(t task.Task, cfg repoconfig.Config, layout run.Layout) (agy.Runner, error) {
	schemaDir := filepath.Join(layout.State, "schemas")
	if err := os.MkdirAll(schemaDir, 0o700); err != nil {
		return agy.Runner{}, err
	}
	name, schema := "agent-report.json", agy.ReportSchema
	if t.Kind == task.KindResolve {
		name, schema = "agent-report-resolve.json", agy.ResolveSchema
	}
	schemaPath := filepath.Join(schemaDir, name)
	if err := os.WriteFile(schemaPath, []byte(schema), 0o600); err != nil {
		return agy.Runner{}, err
	}
	model := t.Budget.Model
	if model == "" {
		model = cfg.Model
	}
	if model == "" {
		model = defaultModel
	}
	return agy.Runner{
		Bin: "agy", Model: model, Timeout: time.Duration(t.Budget.AgentTimeout),
		SchemaPath: schemaPath, Sandbox: e.sandbox, Env: envFrom(cfg.Env),
	}, nil
}

func report(res task.Result, layout run.Layout) {
	fmt.Printf("%s: %s (%s)\n", res.TaskID, res.Outcome, res.Reason)
	fmt.Printf("rounds %d, reviews %d, tokens %d\n", len(res.Rounds), res.ReviewsUsed, res.TotalTokens)
	fmt.Printf("result: %s\n", filepath.Join(layout.For(res.TaskID).Out, "result.json"))
}

func exitCode(o task.Outcome) int {
	switch o {
	case task.ReadyForPR:
		return 0
	case task.NeedsHuman:
		return 2
	default:
		return 1
	}
}

func envFrom(m map[string]string) []string {
	var env []string
	for k, v := range m {
		env = append(env, k+"="+v)
	}
	return env
}
