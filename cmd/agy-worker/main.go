// Command agy-worker does the framework's work on this machine.
//
//	agy-worker run --task FILE
//	    Check out the repo, let agy make the change, and verify it with the
//	    repo's checks and a CodeRabbit review. Writes a result, a patch and logs.
//	agy-worker publish --task FILE
//	    Publish a verified result in the owner's name, through the GitHub App:
//	    open the pull request for a new task, or push a resolve task's fixes
//	    and answer its threads.
//	agy-worker resolve --repo NAME --pr N [--sync]
//	    Plan a fix or base-sync round for an agent's pull request, as a task
//	    file for run and publish, or hand the pull request to a person at the
//	    round cap.
//	agy-worker serve [--queue DIR] [--concurrency N]
//	    Take tasks from the orchestrator's queue, up to --concurrency at a
//	    time, run each as run does, and report the outcome back through the
//	    queue. On a single-user machine, orchestrator serve --shared-user
//	    runs the same loop in its own process instead.
//	agy-worker version
//	    Say which build this is.
//
// Every command takes --work DIR, --state DIR and --app FILE.
// run and serve also take --sandbox and --shared-user.
//
// publish and resolve act with the owner's GitHub login; run executes code
// the agent wrote. So run refuses to start as a user that can read the
// login, unless --shared-user accepts that on a single-user machine.
//
// Exit codes: 0 done (ready for a PR, published, or nothing to do), 2 needs a
// person, 3 unreviewed (it passed its checks, but no CodeRabbit review covers
// it, so it goes up as a draft for the owner), 1 failed.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/jkjamies/agy-sdlc/internal/agent/agy"
	"github.com/jkjamies/agy-sdlc/internal/platform/app"
	"github.com/jkjamies/agy-sdlc/internal/platform/buildinfo"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/lock"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/publisher/flow"
	"github.com/jkjamies/agy-sdlc/internal/worker/worker"
)

const usage = "usage: agy-worker run --task FILE | publish --task FILE | resolve --repo NAME --pr N [--sync] | serve [--queue DIR] [--concurrency N] | version  [--work DIR] [--state DIR] [--sandbox=true] [--app FILE]"

// commands are the worker's commands, by name, which the runbook's
// Commands table lists, each, and no other.
func commands() map[string]func([]string) (int, error) {
	return map[string]func([]string) (int, error){"run": runCmd, "publish": publishCmd, "resolve": resolveCmd, "serve": serveCmd,
		"version": versionCmd, "--version": versionCmd}
}

func main() {
	var cmd func([]string) (int, error)
	if len(os.Args) > 1 {
		cmd = commands()[os.Args[1]]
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

// version is the release this build is, which a release stamps in with
// -ldflags "-X main.version=v0.1.0"; dev otherwise.
var version = "dev"

// versionCmd says which build this is.
func versionCmd(args []string) (int, error) {
	if len(args) > 0 {
		return 1, errors.New("version takes no arguments")
	}
	fmt.Println(buildinfo.Describe("agy-worker", version))
	return 0, nil
}

// env is what every command shares: where things are on this machine.
type env struct {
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
	fs.StringVar(&e.workRoot, "work", filepath.Join(home, layout.HomeDirName, "work"), "checkouts; agy must be allowed to write here and nowhere else")
	fs.StringVar(&e.stateRoot, "state", filepath.Join(home, layout.HomeDirName, "state"), "git directories and outputs; must be outside --work")
	fs.StringVar(&e.appPath, "app", filepath.Join(home, layout.HomeDirName, "github-app.json"), "the GitHub App config, for publish and resolve")
	fs.StringVar(&e.outputs, "outputs", "", "for publish and resolve: the worker's state root, to read results from; --state by default")
	fs.BoolVar(&e.sandbox, "sandbox", true, "run agy with --sandbox")
	fs.StringVar(&e.ownerLogin, "owner-login", "", "when this user isn't the orchestrator's: the owner's GitHub login file, which this user must not be able to read")
	return fs, e
}

func (e *env) layout() (layout.Layout, error) {
	l, err := layout.New(e.workRoot, e.stateRoot)
	l.KeepCheckout = e.keepCheckout
	return l, err
}

// worker is what runs tasks here, for run and serve.
func (e *env) worker(ly layout.Layout) worker.Worker {
	return worker.Worker{Layout: ly, Sandbox: e.sandbox, NewAgent: agy.NewFactory("agy"), Secrets: app.SecretPaths(e.appPath, e.ownerLogin), Logf: func(format string, args ...any) {
		fmt.Fprintf(os.Stderr, "agy-worker: %s\n", printable(fmt.Sprintf(format, args...)))
	}}
}

// printable drops control and format characters, as orchestrator's
// does: a task's reason can quote the agent, whose words mustn't drive the
// operator's terminal with escape sequences, start a line of their own, or
// reorder what the terminal shows with a right-to-left override.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || (r >= 0x80 && r < 0xa0) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, s)
}

// dirs is where publish and resolve read the worker's results and keep
// their own records: one state root on a single-user pilot, two in
// production.
func (e *env) dirs(ly layout.Layout) (flow.Dirs, error) {
	outputs := ly
	if e.outputs != "" {
		abs, err := filepath.Abs(e.outputs)
		if err != nil {
			return flow.Dirs{}, err
		}
		outputs = layout.Layout{State: abs}
	}
	return flow.Dirs{Outputs: outputs, Own: ly.State}, nil
}

// keyGuard refuses to run agent-written code as a user that can read the
// owner's GitHub login, unless shared says this is a single-user machine.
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

func (e *env) locks(l layout.Layout) string { return filepath.Join(l.State, layout.LocksDir) }

// loadTask reads a task file and its embedded repo config.
func (e *env) loadTask(path string) (task.Task, repoconfig.Config, error) {
	if path == "" {
		return task.Task{}, repoconfig.Config{}, errors.New("--task is required")
	}
	t, err := task.Load(path)
	if err != nil {
		return task.Task{}, repoconfig.Config{}, err
	}
	cfg := t.RepoConfig
	if cfg.Name == "" {
		cfg.Name = t.Repo
	}
	cfg = cfg.WithDefaults()
	return t, cfg, cfg.Validate()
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
	ly, err := e.layout()
	if err != nil {
		return 1, err
	}
	release, err := lock.Acquire(e.locks(ly), "task-"+t.ID)
	if err != nil {
		return 1, err
	}
	defer release()

	ctx, stop := signal.NotifyContext(context.Background(), worker.StopSignals()...)
	defer stop()
	res, err := e.worker(ly).Execute(ctx, t, cfg)
	if err != nil {
		return 1, err
	}
	report(res, ly)
	return exitCode(res.Outcome), nil
}

func report(res task.Result, ly layout.Layout) {
	fmt.Printf("%s: %s (%s)\n", res.TaskID, res.Outcome, printable(res.Reason))
	model := "a model agy didn't name"
	if res.Model != nil {
		model = printable(res.Model.ID)
	}
	fmt.Printf("rounds %d on %s, reviews %d, tokens %d\n", len(res.Rounds), model, res.ReviewsUsed, res.TotalTokens)
	fmt.Printf("result: %s\n", filepath.Join(ly.For(res.TaskID).Out, layout.ResultFile))
}

func exitCode(o task.Outcome) int {
	switch o {
	case task.ReadyForPR:
		return 0
	case task.NeedsHuman:
		return 2
	case task.Unreviewed:
		return 3
	default:
		return 1
	}
}
