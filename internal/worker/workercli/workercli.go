// Package workercli shares the pure-stdlib run, serve, task-loading,
// credential-guard, and terminal-formatting helpers used by cmd/agy-worker and
// cmd/adk-worker. Flag parsing stays in each main package; callbacks inject
// binary-specific agent factories and secret-path checks.
package workercli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/jkjamies/agy-sdlc/internal/platform/agentrt"
	"github.com/jkjamies/agy-sdlc/internal/platform/buildinfo"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/lock"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/worker/worker"
)

// DefaultOwnerLogin is the default path where the owner's GitHub login lives.
const DefaultOwnerLogin = "~/" + layout.HomeDirName + "/secrets/github-user.json"

// Options configures shared worker execution across run and serve commands.
type Options struct {
	Binary         string
	RuntimeLabel   string
	WorkRoot       string
	StateRoot      string
	OwnerLogin     string
	KeepCheckout   bool
	NewAgent       agentrt.Factory
	Secrets        func() []string
	ReadableSecret func() (string, bool)
	Stdout         io.Writer
	Stderr         io.Writer
}

// RunRequest carries the parsed options for a single-task run invocation.
type RunRequest struct {
	TaskPath   string
	SharedUser bool
}

// ServeRequest carries the parsed options for a queue-serving invocation.
type ServeRequest struct {
	QueueDir    string
	QueueSet    bool
	Connect     string
	SharedUser  bool
	Concurrency int
	Idle        time.Duration
	Once        bool
}

// DefaultPaths returns the standard work, state, and queue roots under home.
func DefaultPaths(home string) (workRoot, stateRoot, queueDir string) {
	base := filepath.Join(home, layout.HomeDirName)
	return filepath.Join(base, "work"), filepath.Join(base, "state"), filepath.Join(base, "queue")
}

// ExpandHome expands a leading ~/ against the current user's home directory.
func ExpandHome(p string) string {
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			return filepath.Join(home, rest)
		}
	}
	return p
}

// OwnerLoginSecretPaths returns the candidate owner GitHub login paths without
// importing internal/platform/app.
func OwnerLoginSecretPaths(ownerLogin string) []string {
	var paths []string
	if p := strings.TrimSpace(ownerLogin); p != "" {
		paths = append(paths, ExpandHome(p))
	}
	def := ExpandHome(DefaultOwnerLogin)
	if len(paths) == 0 || paths[0] != def {
		paths = append(paths, def)
	}
	return paths
}

// ReadableOwnerLogin reports whether this user can open ownerLogin or the
// default owner GitHub login file.
func ReadableOwnerLogin(ownerLogin string) (string, bool) {
	for _, p := range OwnerLoginSecretPaths(ownerLogin) {
		if f, err := os.Open(p); err == nil {
			_ = f.Close()
			return p, true
		}
	}
	return "", false
}

// KeyGuard refuses to run agent-written code as a user that can read the
// owner's GitHub login unless shared accepts the single-user risk.
func KeyGuard(opts Options, shared bool) error {
	if opts.ReadableSecret == nil {
		return nil
	}
	secret, ok := opts.ReadableSecret()
	if !ok {
		return nil
	}
	if !shared {
		return fmt.Errorf("this user can read %s, a GitHub credential of the owner's, and the checks run code the agent wrote as this user. "+
			"Run the worker as a user that can't read it, or pass --shared-user to accept the risk on a single-user machine", secret)
	}
	fmt.Fprintf(opts.stderr(), "%s: warning: the checks can read %s, a GitHub credential of the owner's (--shared-user)\n", opts.binary(), secret)
	return nil
}

// LoadTask reads a task JSON file and validates its embedded repository config.
func LoadTask(p string) (task.Task, repoconfig.Config, error) {
	if p == "" {
		return task.Task{}, repoconfig.Config{}, errors.New("--task is required")
	}
	t, err := task.Load(p)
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

// Run executes one task under its task lock and prints a summary report.
func Run(opts Options, req RunRequest) (int, error) {
	if err := KeyGuard(opts, req.SharedUser); err != nil {
		return 1, err
	}
	t, cfg, err := LoadTask(req.TaskPath)
	if err != nil {
		return 1, err
	}
	ly, err := opts.layout()
	if err != nil {
		return 1, err
	}
	release, err := lock.Acquire(filepath.Join(ly.State, layout.LocksDir), "task-"+t.ID)
	if err != nil {
		return 1, err
	}
	defer release()

	ctx, stop := signal.NotifyContext(context.Background(), worker.StopSignals()...)
	defer stop()
	res, err := opts.worker(ly).Execute(ctx, t, cfg)
	if err != nil {
		return 1, err
	}
	Report(opts.stdout(), res, ly, opts.runtimeLabel())
	return ExitCode(res.Outcome), nil
}

// Serve validates serve options, takes the worker lock, and processes tasks
// from the local queue directory or remote worker socket until stopped.
func Serve(opts Options, req ServeRequest) (int, error) {
	if req.Concurrency < 1 || req.Concurrency > worker.MaxConcurrency {
		return 1, fmt.Errorf("--concurrency %d isn't between 1 and %d", req.Concurrency, worker.MaxConcurrency)
	}
	if req.Idle <= 0 {
		return 1, errors.New("--idle must be more than 0: it is the pause between looks at an empty queue")
	}
	if req.Connect != "" && req.QueueSet {
		return 1, errors.New("--connect and --queue are two ways to the queue; give one")
	}
	if req.Connect != "" && opts.OwnerLogin == "" && !req.SharedUser {
		return 1, errors.New("--connect needs --owner-login, the owner's GitHub login file, so the guard can check that this user can't read it")
	}
	if err := KeyGuard(opts, req.SharedUser); err != nil {
		return 1, err
	}
	ly, err := opts.layout()
	if err != nil {
		return 1, err
	}
	w := opts.worker(ly)
	w.Concurrency, w.Idle, w.Once = req.Concurrency, req.Idle, req.Once
	w.Reported = func(done queue.Done) {
		fmt.Fprintf(opts.stdout(), "%s: %s (%s)\n", done.TaskID, done.Outcome, Printable(done.Reason))
	}
	release, err := w.Lock()
	if err != nil {
		return 1, err
	}
	defer release()
	var q worker.Queue = worker.Local{Dir: queue.Dir{Root: req.QueueDir, Lock: &sync.Mutex{}}}
	if req.Connect != "" {
		q = queue.Remote{Socket: req.Connect, Lock: &sync.Mutex{}}
	}
	ctx, stop := signal.NotifyContext(context.Background(), worker.StopSignals()...)
	defer stop()
	if err := w.Serve(ctx, q); err != nil {
		return 1, err
	}
	return 0, nil
}

// Version prints the binary's build metadata or rejects extra arguments.
func Version(w io.Writer, binary, ver string, args []string) (int, error) {
	if len(args) > 0 {
		return 1, errors.New("version takes no arguments")
	}
	if w == nil {
		w = os.Stdout
	}
	fmt.Fprintln(w, buildinfo.Describe(binary, ver))
	return 0, nil
}

// Report writes a sanitized single-task execution summary to w.
func Report(w io.Writer, res task.Result, ly layout.Layout, runtimeLabel string) {
	if w == nil {
		w = os.Stdout
	}
	if runtimeLabel == "" {
		runtimeLabel = "the agent"
	}
	fmt.Fprintf(w, "%s: %s (%s)\n", res.TaskID, res.Outcome, Printable(res.Reason))
	model := fmt.Sprintf("a model %s didn't name", runtimeLabel)
	if res.Model != nil {
		model = Printable(res.Model.ID)
	}
	fmt.Fprintf(w, "rounds %d on %s, reviews %d, tokens %d\n", len(res.Rounds), model, res.ReviewsUsed, res.TotalTokens)
	fmt.Fprintf(w, "result: %s\n", filepath.Join(ly.For(res.TaskID).Out, layout.ResultFile))
}

// ExitCode maps a task outcome to the worker CLI's exit status.
func ExitCode(o task.Outcome) int {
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

// Printable strips control and format runes so untrusted output cannot drive
// the operator's terminal with escape sequences or bidirectional overrides.
func Printable(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || (r >= 0x80 && r < 0xa0) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, s)
}

func (o Options) binary() string {
	if o.Binary != "" {
		return o.Binary
	}
	return "worker"
}

func (o Options) runtimeLabel() string {
	if o.RuntimeLabel != "" {
		return o.RuntimeLabel
	}
	return "the agent"
}

func (o Options) stdout() io.Writer {
	if o.Stdout != nil {
		return o.Stdout
	}
	return os.Stdout
}

func (o Options) stderr() io.Writer {
	if o.Stderr != nil {
		return o.Stderr
	}
	return os.Stderr
}

func (o Options) layout() (layout.Layout, error) {
	ly, err := layout.New(o.WorkRoot, o.StateRoot)
	ly.KeepCheckout = o.KeepCheckout
	return ly, err
}

func (o Options) worker(ly layout.Layout) worker.Worker {
	var secrets []string
	if o.Secrets != nil {
		secrets = o.Secrets()
	}
	return worker.Worker{
		Layout:   ly,
		NewAgent: o.NewAgent,
		Secrets:  secrets,
		Logf: func(format string, args ...any) {
			fmt.Fprintf(o.stderr(), "%s: %s\n", o.binary(), Printable(fmt.Sprintf(format, args...)))
		},
	}
}
