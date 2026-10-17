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
//	    run does, and report the outcome back through the queue. On a
//	    single-user machine, agy-orchestrator serve --shared-user runs the
//	    same loop in its own process instead.
//	agy-worker version
//	    Say which build this is.
//
// Every command takes --config DIR, --work DIR, --state DIR and --app FILE.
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
	"syscall"
	"unicode"

	"github.com/jkjamies/agy-sdlc/internal/app"
	"github.com/jkjamies/agy-sdlc/internal/buildinfo"
	"github.com/jkjamies/agy-sdlc/internal/flow"
	"github.com/jkjamies/agy-sdlc/internal/lock"
	"github.com/jkjamies/agy-sdlc/internal/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/run"
	"github.com/jkjamies/agy-sdlc/internal/task"
	"github.com/jkjamies/agy-sdlc/internal/worker"
)

const usage = "usage: agy-worker run --task FILE | publish --task FILE | resolve --repo NAME --pr N | serve [--queue DIR] | version  [--config DIR] [--work DIR] [--state DIR] [--sandbox=true] [--app FILE]"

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
	fs.StringVar(&e.configDir, "config", filepath.Join(home, ".agy-sdlc", "repos"), "the repo configs, one JSON file per target repo; a worker of its own user must not be able to write them")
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

// worker is what runs tasks here, for run and serve.
func (e *env) worker(layout run.Layout) worker.Worker {
	return worker.Worker{Configs: e.configDir, Layout: layout, Sandbox: e.sandbox, Secrets: app.SecretPaths(e.appPath, e.ownerLogin), Logf: func(format string, args ...any) {
		fmt.Fprintf(os.Stderr, "agy-worker: %s\n", printable(fmt.Sprintf(format, args...)))
	}}
}

// printable drops control and format characters, as agy-orchestrator's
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

// configGuard refuses, for a worker of its own user, repo configs that
// user could change. The checks run code the agent wrote as this user, so a
// config it could change is one that code could rewrite for every later
// task: its checks, its protected paths, its sandbox. Read-only isn't
// enough, since a user may chmod what it owns, and rename what sits in a
// folder it can write. shared says this is a single-user machine, where
// that code runs as the owner anyway.
func (e *env) configGuard(shared bool) error {
	if shared {
		return nil
	}
	dir, err := filepath.EvalSymlinks(e.configDir)
	if os.IsNotExist(err) {
		// Loading a config says it's missing.
		return nil
	} else if err != nil {
		return err
	}
	if dir, err = filepath.Abs(dir); err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var files []string
	for _, en := range entries {
		if strings.HasSuffix(en.Name(), ".json") {
			files = append(files, filepath.Join(dir, en.Name()))
		}
	}
	if err := judgeConfigs(dir, files, os.Getuid(), lookPath); err != nil {
		return fmt.Errorf("the checks run code the agent wrote as this user, and %v, so that code could rewrite the repo configs the worker trusts. "+
			"Give --config a folder another user owns and this one can only read, as Machine setup's /Users/Shared/agy-sdlc-repos is, or pass --shared-user on a single-user machine", err)
	}
	// Read the configs from here on through the folder judged, never
	// through a link on the way to it, which this user might own and could
	// point elsewhere once the judging is done.
	e.configDir = dir
	return nil
}

// pathState is what judgeConfigs needs to know of a path.
type pathState struct {
	uid      int  // its owner
	link     bool // a symbolic link
	dir      bool
	sticky   bool // a folder whose entries only their owners may rename
	writable bool // by this user, as access(2) judges it
}

// lookPath is a path's state on disk.
func lookPath(p string) (pathState, error) {
	info, err := os.Lstat(p)
	if err != nil {
		return pathState{}, err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return pathState{}, fmt.Errorf("can't tell who owns %s", p)
	}
	return pathState{
		uid:      int(st.Uid),
		link:     info.Mode()&os.ModeSymlink != 0,
		dir:      info.IsDir(),
		sticky:   info.Mode()&os.ModeSticky != 0,
		writable: syscall.Access(p, writable) == nil,
	}, nil
}

// judgeConfigs says why the user uid could change the repo configs in dir,
// or nil when it couldn't: dir and each of files must belong to another
// user and be closed to this one, no config may be a link, and no folder
// above dir may let this user replace what it holds. A folder above passes
// when another user owns it and this one can't write it, or when it is
// sticky, as /Users/Shared is, and what it holds belongs to another user.
func judgeConfigs(dir string, files []string, uid int, look func(string) (pathState, error)) error {
	closed := func(p string) error {
		st, err := look(p)
		switch {
		case err != nil:
			return err
		case st.link:
			return fmt.Errorf("%s is a link, which could lead anywhere", p)
		case st.uid == uid:
			return fmt.Errorf("this user owns %s, so it could make it writable again", p)
		case st.writable:
			return fmt.Errorf("this user can write %s", p)
		}
		return nil
	}
	if err := closed(dir); err != nil {
		return err
	}
	for _, f := range files {
		if err := closed(f); err != nil {
			return err
		}
	}
	for child, parent := dir, filepath.Dir(dir); parent != child; child, parent = parent, filepath.Dir(parent) {
		pst, err := look(parent)
		if err != nil {
			return err
		}
		if pst.uid == uid {
			return fmt.Errorf("this user owns %s, so it could replace %s", parent, child)
		}
		if !pst.writable {
			continue
		}
		cst, err := look(child)
		if err != nil {
			return err
		}
		if !pst.sticky || cst.uid == uid {
			return fmt.Errorf("this user can write %s, so it could replace %s", parent, child)
		}
	}
	return nil
}

// writable is access(2)'s W_OK.
const writable = 0x2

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
	if err := e.configGuard(*shared); err != nil {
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

	ctx, stop := signal.NotifyContext(context.Background(), worker.StopSignals()...)
	defer stop()
	res, err := e.worker(layout).Execute(ctx, t, cfg)
	if err != nil {
		return 1, err
	}
	report(res, layout)
	return exitCode(res.Outcome), nil
}

func report(res task.Result, layout run.Layout) {
	fmt.Printf("%s: %s (%s)\n", res.TaskID, res.Outcome, printable(res.Reason))
	model := "a model agy didn't name"
	if res.Model != nil {
		model = printable(res.Model.ID)
	}
	fmt.Printf("rounds %d on %s, reviews %d, tokens %d\n", len(res.Rounds), model, res.ReviewsUsed, res.TotalTokens)
	fmt.Printf("result: %s\n", filepath.Join(layout.For(res.TaskID).Out, "result.json"))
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
