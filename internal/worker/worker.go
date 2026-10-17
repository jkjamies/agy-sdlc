// Package worker runs tasks on this machine: one at a time from the
// orchestrator's queue, each as agy-worker run runs it, with its outcome
// reported back through the queue. agy-worker serve runs it as a program of
// its own, and agy-orchestrator serve --shared-user runs it in the
// orchestrator's own process, on a single-user machine.
//
// It runs code the agent wrote: the agent itself, and the repo's setup and
// checks. It trusts nothing the agent says, and nothing it reports is
// trusted either: a report moves only the record waiting for it, and
// publishing re-verifies the rest.
package worker

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/agy"
	"github.com/jkjamies/agy-sdlc/internal/coderabbit"
	"github.com/jkjamies/agy-sdlc/internal/gitx"
	"github.com/jkjamies/agy-sdlc/internal/lock"
	"github.com/jkjamies/agy-sdlc/internal/queue"
	"github.com/jkjamies/agy-sdlc/internal/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/run"
	"github.com/jkjamies/agy-sdlc/internal/seatbelt"
	"github.com/jkjamies/agy-sdlc/internal/task"
)

// Worker runs tasks with agy and the CodeRabbit CLI.
type Worker struct {
	// Configs is the directory of repo configs.
	Configs string
	// Layout is where tasks run: the work root, which agy may write, and
	// the state root, which it mustn't.
	Layout run.Layout
	// Sandbox runs agy with --sandbox.
	Sandbox bool
	// Secrets are the owner's credentials, wherever they are, that a repo's
	// setup and checks may not read when its config asks for them to be
	// sandboxed: the login, wherever the guard looks for it, and the
	// orchestrator's other secret files.
	Secrets []string
	// MoreSecrets, when set, adds those known only as a task starts, such
	// as a Jira token a config names since the worker started. It is asked
	// for each sandboxed task, and an error fails the task rather than
	// sandbox it without them.
	MoreSecrets func() ([]string, error)

	// Idle is how long Serve waits when the queue is empty; 30 seconds
	// when zero.
	Idle time.Duration
	// Once stops Serve when the queue is empty.
	Once bool
	// Wake ends a wait on an empty queue early, as when the orchestrator
	// in the same process has just queued a task.
	Wake <-chan struct{}
	// Reported is told of each report the queue took.
	Reported func(queue.Done)
	// Logf tells of the queue's failures, and of tasks put back; nil
	// tells no one.
	Logf func(format string, args ...any)

	// runTask runs one task in tests; nil runs Execute.
	runTask func(ctx context.Context, t task.Task, cfg repoconfig.Config) (task.Result, error)
	// FinishWait is how long a report waits between tries; 0 for
	// defaultFinishWait.
	FinishWait time.Duration
	// CancelPoll is how often a running task's queue is asked whether the
	// owner cancelled it; 0 for defaultCancelPoll.
	CancelPoll time.Duration
}

// defaultCancelPoll is how often a running task's cancel is looked for: a
// cancelled run stops within it.
const defaultCancelPoll = 5 * time.Second

// StopSignals are the signals that stop a command running tasks cleanly,
// ending the task's context so its programs are killed with their process
// groups: Ctrl-C, SIGTERM, and SIGHUP, as closing the terminal sends,
// unless SIGHUP is ignored, as under nohup, where it stays ignored. Left to
// its default, SIGHUP would end the command at once and leave the task's
// programs running, outside every lock.
func StopSignals() []os.Signal {
	sigs := []os.Signal{os.Interrupt, syscall.SIGTERM}
	if !signal.Ignored(syscall.SIGHUP) {
		sigs = append(sigs, syscall.SIGHUP)
	}
	return sigs
}

func (w Worker) locks() string { return filepath.Join(w.Layout.State, "locks") }

func (w Worker) logf(format string, args ...any) {
	if w.Logf != nil {
		w.Logf(format, args...)
	}
}

// Lock takes the worker lock, in the state root, which agy-worker serve and
// agy-orchestrator serve --shared-user both take: the tasks claimed from
// the queue are then this worker's own, to put back after a crash.
func (w Worker) Lock() (release func(), err error) {
	return lock.Acquire(w.locks(), "worker")
}

// Execute runs one task. The caller holds the task's lock; Execute adds the
// machine-wide agent lock, so only one agent runs at a time.
func (w Worker) Execute(ctx context.Context, t task.Task, cfg repoconfig.Config) (task.Result, error) {
	release, err := lock.Acquire(w.locks(), "agent")
	if err != nil {
		return task.Result{}, fmt.Errorf("another agent is running on this machine: %w", err)
	}
	defer release()
	agent, err := w.agent(t, cfg)
	if err != nil {
		return task.Result{}, err
	}
	reviewer := coderabbit.Runner{
		Bin: "coderabbit", Timeout: 40 * time.Minute,
		// Versions are pinned per machine; the CLI must not update mid-run.
		Env: []string{"CODERABBIT_CLI_DISABLE_AUTO_UPDATE=true"},
	}
	deps := run.DefaultDeps(agent, reviewer)
	// Through a copy of the repo kept between runs, so a run fetches what
	// changed rather than cloning it all again.
	deps.Clone = gitx.Copies{Dir: filepath.Join(w.Layout.State, "copies"), Locks: w.locks()}.Clone
	if cfg.SandboxChecks {
		if deps.Sandbox, err = w.sandbox(); err != nil {
			return task.Result{}, err
		}
	}
	res, err := run.Execute(ctx, t, cfg, w.Layout, deps)
	if err != nil {
		return res, fmt.Errorf("%s: %s, but result.json could not be written: %w", t.ID, res.Outcome, err)
	}
	return res, nil
}

// sandbox is how a repo's setup and checks run in the Seatbelt sandbox,
// where they can't read the owner's secrets themselves, or nil where
// sandbox-exec isn't to be had.
func (w Worker) sandbox() (func(argv []string) ([]string, error), error) {
	if !seatbelt.Available() {
		return nil, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	denied, err := w.denied(home)
	if err != nil {
		return nil, err
	}
	profile, err := seatbelt.Profile(denied)
	if err != nil {
		return nil, err
	}
	return func(argv []string) ([]string, error) { return seatbelt.Command(profile, argv) }, nil
}

// denied is what a sandboxed task's setup and checks may not use: the
// home folder's secrets, Secrets, and MoreSecrets as they are now.
func (w Worker) denied(home string) ([]string, error) {
	secrets := slices.Clip(w.Secrets)
	if w.MoreSecrets != nil {
		more, err := w.MoreSecrets()
		if err != nil {
			return nil, fmt.Errorf("the secrets a sandboxed task is kept from: %w", err)
		}
		secrets = append(secrets, more...)
	}
	return seatbelt.Denied(home, secrets...), nil
}

// agent configures agy for a task, with the report schema for its kind.
func (w Worker) agent(t task.Task, cfg repoconfig.Config) (agy.Runner, error) {
	schemaDir := filepath.Join(w.Layout.State, "schemas")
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
		model = task.DefaultModel
	}
	return agy.Runner{
		Bin: "agy", Model: model, Timeout: time.Duration(t.Budget.AgentTimeout),
		SchemaPath: schemaPath, Sandbox: w.Sandbox, Env: envFrom(cfg.Env),
	}, nil
}

func envFrom(m map[string]string) []string {
	var env []string
	for k, v := range m {
		env = append(env, k+"="+v)
	}
	return env
}

// Queue is the queue as the worker uses it: the directory itself, when the
// worker runs as the orchestrator's user, or the orchestrator's socket, when
// it doesn't.
type Queue interface {
	Requeue() (int, error)
	Claim() (queue.Item, string, bool, error)
	// Cancelled says whether the owner cancelled the task a claim holds.
	Cancelled(claim string) (bool, error)
	// Finish reports on a claim. out is the task's output directory, for a
	// queue that carries the files publishing reads to the orchestrator.
	Finish(claim string, done queue.Done, out string) error
}

// Local is the queue directory. The orchestrator, being the same user,
// reads the outputs where run left them.
type Local struct{ queue.Dir }

func (q Local) Finish(claim string, done queue.Done, _ string) error {
	return q.Dir.Finish(claim, done)
}

// Serve works through q: one task at a time, each run exactly as run runs
// it, with its outcome reported back. The caller holds the worker lock.
// Anything claimed when Serve starts belonged to a worker that died, and
// goes back first. Serve returns once ctx is done, leaving a task it was
// running claimed, for the next Serve to put back and start over.
func (w Worker) Serve(ctx context.Context, q Queue) error {
	n, err := w.requeue(ctx, q)
	if err != nil {
		return err
	}
	if n > 0 {
		w.logf("requeued %d tasks a previous worker left unfinished", n)
	}
	// Nothing runs yet, so a checkout in the work root is one a crashed run
	// left: a run clears its own once its result is written.
	if n := w.clearCheckouts(); n > 0 {
		w.logf("cleared %d checkouts runs that crashed left", n)
	}
	failures, c := 0, &claimer{q: q}
	for ctx.Err() == nil {
		it, claim, ok, err := c.claim()
		if err != nil {
			// The orchestrator's socket is gone while it restarts, as it
			// is when the owner runs approve or retry; wait for it.
			if failures++; failures >= maxQueueFailures {
				return fmt.Errorf("the queue failed %d times in a row: %w", failures, err)
			}
			w.logf("claiming failed (%d in a row): %v", failures, err)
			pause(ctx, w.idle())
			continue
		}
		failures = 0
		if !ok {
			if w.Once {
				return nil
			}
			w.wait(ctx)
			continue
		}
		done, out := w.workCancellable(ctx, q, claim, it.Task)
		if ctx.Err() != nil {
			// Interrupted: the claim goes back for the next worker to start over.
			break
		}
		if err := w.finish(ctx, q, claim, done, out); err != nil {
			if queue.Refused(err) {
				// Turned down, not lost: asking again won't change that, and
				// the next task needn't wait for it.
				w.logf("the orchestrator refused the report on %s: %v", done.TaskID, err)
				continue
			}
			return err
		}
		if w.Reported != nil {
			w.Reported(done)
		}
	}
	return nil
}

func (w Worker) idle() time.Duration {
	if w.Idle > 0 {
		return w.Idle
	}
	return 30 * time.Second
}

// wait waits out an empty queue, until Wake fires or Idle passes.
func (w Worker) wait(ctx context.Context) {
	select {
	case <-ctx.Done():
	case <-time.After(w.idle()):
	case <-w.Wake: // a nil Wake never fires
	}
}

// claimer claims tasks one at a time. A claim that failed may have gone
// through with its answer lost, leaving a task claimed that nobody runs;
// the worker holds no other claim then, so the next claim puts any back
// first.
type claimer struct {
	q    Queue
	lost bool
}

func (c *claimer) claim() (queue.Item, string, bool, error) {
	if c.lost {
		if _, err := c.q.Requeue(); err == nil {
			c.lost = false
		}
	}
	it, claim, ok, err := c.q.Claim()
	if err != nil && !queue.Refused(err) {
		c.lost = true
	}
	return it, claim, ok, err
}

// maxQueueFailures is how often in a row the queue may fail before the
// worker gives up: at the default idle, about ten minutes.
const maxQueueFailures = 20

// requeue puts back what a crashed worker left claimed, waiting out an
// orchestrator that is restarting.
func (w Worker) requeue(ctx context.Context, q Queue) (int, error) {
	for failures := 1; ; failures++ {
		n, err := q.Requeue()
		if err == nil {
			return n, nil
		}
		if failures >= maxQueueFailures || ctx.Err() != nil {
			return 0, err
		}
		w.logf("requeueing failed (%d in a row): %v", failures, err)
		pause(ctx, w.idle())
	}
}

func pause(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

// finish reports on a claim, trying again for a minute: the orchestrator's
// socket goes away while it restarts, and a report lost here means running
// the whole task again, reviews and all.
func (w Worker) finish(ctx context.Context, q Queue, claim string, done queue.Done, out string) error {
	var err error
	for try := 1; try <= finishTries; try++ {
		if err = q.Finish(claim, done, out); err == nil || queue.Refused(err) {
			// Done, or turned down: a refusal is the orchestrator's answer,
			// and asking again won't change it.
			return err
		}
		w.logf("reporting on %s failed (try %d of %d): %v", done.TaskID, try, finishTries, err)
		select {
		case <-ctx.Done():
			return err
		case <-time.After(w.finishWait()):
		}
	}
	return err
}

// A report is tried this many times, this long apart unless the worker
// says otherwise.
const (
	finishTries       = 6
	defaultFinishWait = 10 * time.Second
)

func (w Worker) finishWait() time.Duration {
	if w.FinishWait > 0 {
		return w.FinishWait
	}
	return defaultFinishWait
}

// clearCheckouts removes the checkouts in the work root, with no task
// running, and says how many: each is a crashed run's, since a run clears
// its own, and is about the size of the repo, 230 MB for KodalityWasm. Only
// a folder whose name a task ID can have, and whose task's state the state
// root keeps, is one of the worker's, so a work root pointed somewhere else
// loses nothing. Checkouts kept for debugging stay.
func (w Worker) clearCheckouts() int {
	if w.Layout.KeepCheckout || w.Layout.Work == "" || w.Layout.State == "" {
		return 0
	}
	entries, err := os.ReadDir(w.Layout.Work)
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range entries {
		name := e.Name()
		if !e.IsDir() || !task.ValidID(name) || name != strings.ToLower(name) {
			continue
		}
		if info, err := os.Lstat(filepath.Join(w.Layout.State, name)); err != nil || !info.IsDir() {
			continue
		}
		if err := os.RemoveAll(filepath.Join(w.Layout.Work, name)); err == nil {
			n++
		}
	}
	return n
}

// workCancellable runs a task as work does, while asking q every
// CancelPoll whether the owner cancelled it. A cancelled run stops, its
// agent and checks with it, as their context ends, and is reported
// cancelled, not as the failure stopping it looks like.
func (w Worker) workCancellable(ctx context.Context, q Queue, claim string, t task.Task) (queue.Done, string) {
	taskCtx, stop := context.WithCancel(ctx)
	defer stop()
	poll := w.CancelPoll
	if poll <= 0 {
		poll = defaultCancelPoll
	}
	var cancelled atomic.Bool
	var watching sync.WaitGroup
	watching.Go(func() {
		for {
			select {
			case <-taskCtx.Done():
				return
			case <-time.After(poll):
			}
			if yes, err := q.Cancelled(claim); err == nil && yes {
				cancelled.Store(true)
				stop()
				return
			}
		}
	})
	done, out := w.work(taskCtx, t)
	stop()
	watching.Wait()
	if cancelled.Load() && ctx.Err() == nil {
		done = queue.Done{TaskID: t.ID, Outcome: task.Cancelled, Reason: "the owner cancelled it while it ran", Finished: time.Now()}
	}
	return done, out
}

// work runs one task from the queue and says how it went, and where its
// outputs are: none for a task that failed before it ran, so nothing an
// earlier run left goes with the report. A task that can't even start is a
// failure, reported like any other.
func (w Worker) work(ctx context.Context, t task.Task) (queue.Done, string) {
	out := ""
	fail := func(err error) (queue.Done, string) {
		return queue.Done{TaskID: t.ID, Outcome: task.Failed, Reason: err.Error(), Finished: time.Now()}, out
	}
	// Queue items skip task.Load, so the defaults it applies are applied here.
	t.ApplyDefaults()
	if err := t.Validate(); err != nil {
		return fail(fmt.Errorf("invalid task: %w", err))
	}
	// The ID is checked by now, so the path stays under the state root.
	dir := w.Layout.For(t.ID).Out
	cfg, err := repoconfig.Load(w.Configs, t.Repo)
	if err != nil {
		return fail(err)
	}
	release, err := lock.Acquire(w.locks(), "task-"+t.ID)
	if err != nil {
		return fail(err)
	}
	defer release()
	// What an earlier run left must not go with this report, if this one
	// fails before it writes its own. Under the task's lock, so a run of
	// the same task by hand keeps its outputs.
	if err := os.RemoveAll(dir); err != nil {
		return fail(err)
	}
	// From here, whatever is in the outputs is this run's.
	out = dir
	execute := w.Execute
	if w.runTask != nil {
		execute = w.runTask
	}
	res, err := execute(ctx, t, cfg)
	if err != nil {
		return fail(err)
	}
	return queue.Done{TaskID: t.ID, Outcome: res.Outcome, Reason: res.Reason, Finished: time.Now()}, out
}
