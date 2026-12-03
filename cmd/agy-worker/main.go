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
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/jkjamies/agy-sdlc/internal/agent/agy"
	"github.com/jkjamies/agy-sdlc/internal/platform/app"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/publisher/flow"
	"github.com/jkjamies/agy-sdlc/internal/worker/workercli"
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
	return workercli.Version(os.Stdout, "agy-worker", version, args)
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

func (e *env) cliOptions() workercli.Options {
	return workercli.Options{
		Binary:       "agy-worker",
		RuntimeLabel: "agy",
		WorkRoot:     e.workRoot,
		StateRoot:    e.stateRoot,
		OwnerLogin:   e.ownerLogin,
		KeepCheckout: e.keepCheckout,
		NewAgent:     agy.NewFactory("agy", e.sandbox),
		Secrets: func() []string {
			return app.SecretPaths(e.appPath, e.ownerLogin)
		},
		ReadableSecret: func() (string, bool) {
			return app.ReadableSecret(e.appPath, e.ownerLogin)
		},
	}
}

func printable(s string) string { return workercli.Printable(s) }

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
	return workercli.KeyGuard(e.cliOptions(), shared)
}

// loadTask reads a task file and its embedded repo config.
func (e *env) loadTask(path string) (task.Task, repoconfig.Config, error) {
	return workercli.LoadTask(path)
}

func runCmd(args []string) (int, error) {
	fs, e := newFlags("run")
	taskPath := fs.String("task", "", "task JSON file")
	shared := fs.Bool("shared-user", false, "run even though this user can read the owner's GitHub login; for a single-user machine")
	fs.BoolVar(&e.keepCheckout, "keep-checkout", false, "leave the task's checkout in place after the run, for debugging")
	if err := fs.Parse(args); err != nil {
		return 1, err
	}
	return workercli.Run(e.cliOptions(), workercli.RunRequest{
		TaskPath:   *taskPath,
		SharedUser: *shared,
	})
}

func report(res task.Result, ly layout.Layout) {
	workercli.Report(os.Stdout, res, ly, "agy")
}

func exitCode(o task.Outcome) int {
	return workercli.ExitCode(o)
}
