// Package worker runs tasks on this machine: up to MaxConcurrency at a time
// in isolated slots from the orchestrator's queue, each as agy-worker run
// runs it, with its outcome reported back through the queue. agy-worker serve
// runs it as a program of its own, and agy-orchestrator serve --shared-user
// runs it in the orchestrator's own process, on a single-user machine.
//
// It runs code the agent wrote: the agent itself, and the repo's setup and
// checks. It trusts nothing the agent says, and nothing it reports is
// trusted either: a report moves only the record waiting for it, and
// publishing re-verifies the rest.
package worker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"math"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/agy"
	"github.com/jkjamies/agy-sdlc/internal/platform/coderabbit"
	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/lock"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
	"github.com/jkjamies/agy-sdlc/internal/worker/run"
	"github.com/jkjamies/agy-sdlc/internal/worker/seatbelt"
)

// DefaultConcurrency is how many tasks a worker serves at once when no
// concurrency is configured.
const DefaultConcurrency = 3

// MaxConcurrency is the most tasks one worker may run at once, and the
// number of agent slots on a machine.
const MaxConcurrency = 8

// Worker runs tasks with agy and the CodeRabbit CLI.
type Worker struct {
	// Layout is where tasks run: the work root, which agy may write, and
	// the state root, which it mustn't.
	Layout layout.Layout
	// Concurrency is how many tasks Serve runs at once, bounded to
	// 1..MaxConcurrency; 0 runs one at a time in Serve and claims any of the
	// MaxConcurrency slots in Execute.
	Concurrency int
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
	// ReadOnlyDirs lists optional worker-staged read-only directories outside
	// the checkout granted read_file(<dir>/) access while host-wide reads stay closed.
	ReadOnlyDirs []string
	// AttachmentFetcher copies a cached attachment from local orchestrator
	// context storage when serving a local queue in --shared-user mode.
	AttachmentFetcher func(recordID, name, dstPath string, maxBytes int64) error
	// Verifier holds static global UI verifier defaults (MCP server, tool
	// allowlist, video recording, media limits) shared across tasks.
	Verifier *uiverify.GlobalConfig
	// VerifierConfig, when set, reloads the global UI verifier settings as
	// each UI-verify-enabled task starts so live config edits take effect
	// without restarting serve, failing the task if the config cannot be read.
	VerifierConfig func() (*uiverify.GlobalConfig, error)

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

func (w Worker) locks() string { return filepath.Join(w.Layout.State, layout.LocksDir) }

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

// Execute runs one task. The caller holds the task's lock; Execute claims an
// isolated agent slot so up to MaxConcurrency agents run at once without
// sharing a checkout root or report schema.
func (w Worker) Execute(ctx context.Context, t task.Task, cfg repoconfig.Config) (task.Result, error) {
	return w.executeTask(ctx, nil, "", t, cfg)
}

func (w Worker) executeTask(ctx context.Context, q Queue, claim string, t task.Task, cfg repoconfig.Config) (task.Result, error) {
	slots := max(w.Concurrency, MaxConcurrency)
	slot, release, err := lock.AcquireSlot(w.locks(), "agent", slots)
	if err != nil {
		return task.Result{}, fmt.Errorf("all %d agent slots are busy on this machine: %w", slots, err)
	}
	defer release()
	slotWork := filepath.Join(w.Layout.Work, fmt.Sprintf("slot-%d", slot))
	if err := os.MkdirAll(slotWork, layout.DirMode); err != nil {
		return task.Result{}, err
	}
	info, err := os.Lstat(slotWork)
	if err != nil {
		return task.Result{}, err
	}
	if !info.IsDir() {
		return task.Result{}, fmt.Errorf("slot directory %s is not a directory", slotWork)
	}
	readOnlyDirs := slices.Clone(w.ReadOnlyDirs)
	diffDir, err := run.MakeDiffDir()
	if err != nil {
		return task.Result{}, err
	}
	defer os.RemoveAll(diffDir)
	readOnlyDirs = append(readOnlyDirs, diffDir)
	logDir, err := run.MakeLogDir()
	if err != nil {
		return task.Result{}, err
	}
	defer os.RemoveAll(logDir)
	readOnlyDirs = append(readOnlyDirs, logDir)
	ctxDir, cleanCtx, err := w.stageContextDir(q, claim, &t)
	if err != nil {
		return task.Result{}, err
	}
	defer cleanCtx()
	if ctxDir != "" {
		readOnlyDirs = append(readOnlyDirs, ctxDir)
	}
	var verifyStageDir string
	verifierCfg := w.Verifier
	uiEnabled := cfg.UIVerify != nil && cfg.UIVerify.Enabled()
	if uiEnabled && w.VerifierConfig != nil {
		loaded, verr := w.VerifierConfig()
		if verr != nil {
			return task.Result{}, fmt.Errorf("load verifier config: %w", verr)
		}
		verifierCfg = loaded
	}
	if uiEnabled || len(t.ReproScreenshots) > 0 {
		verifyStageDir, err = run.MakeVerifyDir()
		if err != nil {
			return task.Result{}, err
		}
		defer os.RemoveAll(verifyStageDir)
		readOnlyDirs = append(readOnlyDirs, verifyStageDir)
	}
	agent, err := w.agentWithDirs(t, cfg, slot, slots, readOnlyDirs)
	if err != nil {
		return task.Result{}, err
	}
	var deps run.Deps
	if cfg.EffectiveReviewProvider() == repoconfig.ReviewProviderAgy {
		reviewAgent, rerr := w.reviewAgentWithDirs(t, cfg, slot, slots, readOnlyDirs)
		if rerr != nil {
			return task.Result{}, rerr
		}
		deps = run.DefaultDeps(agent, nil)
		deps.ReviewAgent = reviewAgent
	} else {
		reviewer := coderabbit.Runner{
			Bin: "coderabbit", Timeout: 40 * time.Minute,
			// Versions are pinned per machine; the CLI must not update mid-run.
			Env: []string{"CODERABBIT_CLI_DISABLE_AUTO_UPDATE=true"},
		}
		deps = run.DefaultDeps(agent, reviewer)
	}
	deps.UnsandboxedAgent = !w.Sandbox
	deps.ReadOnlyDirs = readOnlyDirs
	deps.DiffDir = diffDir
	deps.LogDir = logDir
	deps.ContextDir = ctxDir
	deps.VerifierConfig = verifierCfg
	deps.VerifyStageDir = verifyStageDir
	if len(t.ReproScreenshots) > 0 {
		deps.ReproOutDir = filepath.Join(w.Layout.For(t.ID+"-repro").Out, "repro")
	}
	cleanMirror, err := w.configureMirrorDeps(ctx, q, claim, t, &deps)
	if err != nil {
		return task.Result{}, err
	}
	defer cleanMirror()
	if cfg.SandboxChecks {
		if deps.Sandbox, err = w.sandboxForSlot(slot, slots); err != nil {
			return task.Result{}, err
		}
	}
	slotLayout := w.Layout
	slotLayout.Work = slotWork
	res, err := run.Execute(ctx, t, cfg, slotLayout, deps)
	if err != nil {
		return res, fmt.Errorf("%s: %s, but result.json could not be written: %w", t.ID, res.Outcome, err)
	}
	return res, nil
}

// sandboxForSlot is how a repo's setup and checks run in the Seatbelt
// sandbox for slot 1..slots, where they can't read the owner's secrets,
// in-flight plans, or sibling slots' checkouts, or nil where sandbox-exec
// isn't to be had.
func (w Worker) sandboxForSlot(slot, slots int) (func(argv []string) ([]string, error), error) {
	if !seatbelt.Available() {
		return nil, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	denied, err := w.deniedForSlot(home, slot, slots)
	if err != nil {
		return nil, err
	}
	profile, err := seatbelt.Profile(denied)
	if err != nil {
		return nil, err
	}
	return func(argv []string) ([]string, error) { return seatbelt.Command(profile, argv) }, nil
}

// denied is what a sandboxed task's setup and checks may not use outside any
// slot: the home folder's secrets, Secrets, and MoreSecrets as they are now.
func (w Worker) denied(home string) ([]string, error) {
	return w.deniedForSlot(home, 0, 0)
}

// deniedForSlot adds in-flight planning directories and sibling worker slots
// to the secrets a sandboxed task in slot 1..slots may not touch, while
// leaving the task's own slot and its git directory under State readable.
func (w Worker) deniedForSlot(home string, slot, slots int) ([]string, error) {
	extra := slices.Clip(w.Secrets)
	if w.MoreSecrets != nil {
		more, err := w.MoreSecrets()
		if err != nil {
			return nil, fmt.Errorf("the secrets a sandboxed task is kept from: %w", err)
		}
		extra = append(extra, more...)
	}
	if w.Layout.State != "" {
		extra = append(extra, filepath.Join(w.Layout.State, layout.PlansDir))
	}
	if w.Layout.Work != "" && slot >= 1 {
		for j := 1; j <= slots; j++ {
			if j == slot {
				continue
			}
			extra = append(extra, filepath.Join(w.Layout.Work, fmt.Sprintf("slot-%d", j)))
		}
	}
	return seatbelt.Denied(home, extra...), nil
}

// agent configures agy for a task in slot 1..slots, with a slot-private
// report schema for its kind and inline settings isolating its slot.
func (w Worker) agent(t task.Task, cfg repoconfig.Config, slot, slots int) (agy.Runner, error) {
	return w.agentWithDirs(t, cfg, slot, slots, w.ReadOnlyDirs)
}

func (w Worker) agentWithDirs(t task.Task, cfg repoconfig.Config, slot, slots int, readOnlyDirs []string) (agy.Runner, error) {
	settings, err := agy.SlotSettingsForMode(w.Sandbox, w.Layout.Work, w.Layout.State, t.ID, slot, slots, readOnlyDirs...)
	if err != nil {
		return agy.Runner{}, err
	}
	schemaDir := filepath.Join(w.Layout.State, "schemas")
	if err := os.MkdirAll(schemaDir, layout.DirMode); err != nil {
		return agy.Runner{}, err
	}
	name, schema := fmt.Sprintf("slot-%d-agent-report.json", slot), agy.ReportSchema
	if t.Kind == task.KindResolve {
		name, schema = fmt.Sprintf("slot-%d-agent-report-resolve.json", slot), agy.ResolveSchema
	}
	schemaPath := filepath.Join(schemaDir, name)
	if err := os.WriteFile(schemaPath, []byte(schema), layout.FileMode); err != nil {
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
		Bin: "agy", Model: model,
		Timeout: time.Duration(t.Budget.AgentTimeout), MaxDuration: t.Budget.Duration(),
		SchemaPath: schemaPath, Settings: settings, Sandbox: w.Sandbox, Env: envFrom(cfg.Env),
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

// AttachmentQueue is implemented by remote queues capable of streaming
// ticket-context attachments from the orchestrator.
type AttachmentQueue interface {
	FetchAttachment(claim, name, dstPath string, maxBytes int64) error
}

// Local is the queue directory. The orchestrator, being the same user,
// reads the outputs where run left them.
type Local struct{ queue.Dir }

func (q Local) Finish(claim string, done queue.Done, _ string) error {
	return q.Dir.Finish(claim, done)
}

// Serve works through q with up to Concurrency workers at once (1 when unset,
// capped at MaxConcurrency), each run exactly as run runs it, with its
// outcome reported back. The caller holds the worker lock. Anything claimed
// when Serve starts belonged to a worker that died, and goes back first.
// Serve returns once ctx is done, leaving any task it was running claimed,
// for the next Serve to put back and start over.
func (w Worker) Serve(ctx context.Context, q Queue) error {
	n, err := w.requeue(ctx, q)
	if err != nil {
		return err
	}
	if n > 0 {
		w.logf("requeued %d tasks a previous worker left unfinished", n)
	}
	// Serve runs nothing yet, so an unlocked task checkout in the work root
	// is one a crashed run left: a run clears its own once its result is written.
	if n := w.clearCheckouts(); n > 0 {
		w.logf("cleared %d checkouts runs that crashed left", n)
	}
	workers := min(max(w.Concurrency, 1), MaxConcurrency)
	if workers > 1 {
		var cbMu sync.Mutex
		if origLog := w.Logf; origLog != nil {
			w.Logf = func(format string, args ...any) {
				cbMu.Lock()
				defer cbMu.Unlock()
				origLog(format, args...)
			}
		}
		if origReported := w.Reported; origReported != nil {
			w.Reported = func(done queue.Done) {
				cbMu.Lock()
				defer cbMu.Unlock()
				origReported(done)
			}
		}
		if local, ok := q.(Local); ok && local.Dir.Lock == nil {
			local.Dir.Lock = &sync.Mutex{}
			q = local
		}
	}
	poolCtx, stopPool := context.WithCancel(ctx)
	defer stopPool()
	c := &claimer{q: q}
	nudgeCh := make(chan struct{}, workers)
	var (
		errMu    sync.Mutex
		firstErr error
		wg       sync.WaitGroup
	)
	recordErr := func(err error) {
		errMu.Lock()
		if firstErr == nil {
			firstErr = err
		}
		errMu.Unlock()
		stopPool()
	}
	for range workers {
		wg.Go(func() {
			if err := w.serveSlot(poolCtx, q, c, nudgeCh); err != nil {
				recordErr(err)
			}
		})
	}
	wg.Wait()
	return firstErr
}

func (w Worker) serveSlot(ctx context.Context, q Queue, c *claimer, nudgeCh chan struct{}) error {
	failures := 0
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
			w.wait(ctx, nudgeCh)
			continue
		}
		nudge(nudgeCh)
		done, out := w.workCancellable(ctx, q, claim, it.Task)
		if ctx.Err() != nil {
			// Interrupted: the claim goes back for the next worker to start over.
			c.release()
			return nil
		}
		c.finishMu.Lock()
		err = w.finish(ctx, q, claim, done, out)
		c.finishMu.Unlock()
		c.release()
		if err != nil {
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

func nudge(ch chan<- struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (w Worker) idle() time.Duration {
	if w.Idle > 0 {
		return w.Idle
	}
	return 30 * time.Second
}

// wait waits out an empty queue, until Wake or nudgeCh fires or Idle passes.
func (w Worker) wait(ctx context.Context, nudgeCh <-chan struct{}) {
	select {
	case <-ctx.Done():
	case <-time.After(w.idle()):
	case <-w.Wake: // a nil Wake never fires
	case <-nudgeCh:
	}
}

// claimer claims tasks one at a time across worker goroutines. A claim that
// failed may have gone through with its answer lost, leaving a task claimed
// that nobody runs; once no sibling holds an active claim, the next claim
// puts any stranded claims back first.
type claimer struct {
	mu       sync.Mutex
	finishMu sync.Mutex
	q        Queue
	lost     bool
	active   int
}

func (c *claimer) claim() (queue.Item, string, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.lost && c.active == 0 {
		if _, err := c.q.Requeue(); err == nil {
			c.lost = false
		}
	}
	it, claim, ok, err := c.q.Claim()
	if err != nil && !queue.Refused(err) {
		c.lost = true
	}
	if err == nil && ok {
		c.active++
	}
	return it, claim, ok, err
}

func (c *claimer) release() {
	c.mu.Lock()
	c.active--
	c.mu.Unlock()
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

// clearCheckouts removes unlocked task checkouts in the work root and its slot
// directories, and says how many: each is a crashed run's, since a run clears
// its own and a live manual run holds its task lock. Only a folder whose name
// a task ID can have, and whose task's state the state root keeps, is one of
// the worker's, so a work root pointed somewhere else loses nothing. Checkouts
// kept for debugging stay.
func (w Worker) clearCheckouts() int {
	if w.Layout.KeepCheckout || w.Layout.Work == "" || w.Layout.State == "" {
		return 0
	}
	slots := max(w.Concurrency, MaxConcurrency)
	n := w.clearCheckoutsIn(w.Layout.Work, slots)
	for s := 1; s <= slots; s++ {
		slotDir := filepath.Join(w.Layout.Work, fmt.Sprintf("slot-%d", s))
		info, err := os.Lstat(slotDir)
		if err != nil || !info.IsDir() {
			continue
		}
		n += w.clearCheckoutsIn(slotDir, 0)
	}
	return n
}

func (w Worker) clearCheckoutsIn(dir string, skipSlots int) int {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range entries {
		name := e.Name()
		if skipSlots > 0 && isSlotDir(name, skipSlots) {
			continue
		}
		if !e.IsDir() || !task.ValidID(name) || name != strings.ToLower(name) {
			continue
		}
		if info, err := os.Lstat(filepath.Join(w.Layout.State, name)); err != nil || !info.IsDir() {
			continue
		}
		release, err := lock.Acquire(w.locks(), "task-"+name)
		if err != nil {
			continue
		}
		if err := os.RemoveAll(filepath.Join(dir, name)); err == nil {
			n++
		}
		release()
	}
	return n
}

func isSlotDir(name string, slots int) bool {
	for s := 1; s <= slots; s++ {
		if name == fmt.Sprintf("slot-%d", s) {
			return true
		}
	}
	return false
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
	done, out := w.workClaim(taskCtx, q, claim, t)
	stop()
	watching.Wait()
	if cancelled.Load() && ctx.Err() == nil {
		done = queue.Done{
			TaskID:      t.ID,
			Outcome:     task.Cancelled,
			Reason:      "the owner cancelled it while it ran",
			Finished:    time.Now(),
			KeepOutputs: done.KeepOutputs,
			Telemetry:   done.Telemetry,
		}
	}
	return done, out
}

func (w Worker) work(ctx context.Context, t task.Task) (queue.Done, string) {
	return w.workClaim(ctx, nil, "", t)
}

// workClaim runs one task from the queue and says how it went, and where its
// outputs are: none for a task that failed before it ran, so nothing an
// earlier run left goes with the report. A task that can't even start is a
// failure, reported like any other.
func (w Worker) workClaim(ctx context.Context, q Queue, claim string, t task.Task) (queue.Done, string) {
	out := ""
	fail := func(err error) (queue.Done, string) {
		return queue.Done{TaskID: t.ID, Outcome: task.Failed, Reason: err.Error(), Finished: time.Now(), KeepOutputs: t.Resume && out == ""}, out
	}
	// Queue items skip task.Load, so the defaults it applies are applied here.
	t.ApplyDefaults()
	if err := t.Validate(); err != nil {
		return fail(fmt.Errorf("invalid task: %w", err))
	}
	// The ID is checked by now, so the path stays under the state root.
	dir := w.Layout.For(t.ID).Out
	cfg := t.RepoConfig
	if cfg.Name == "" {
		cfg.Name = t.Repo
	}
	cfg = cfg.WithDefaults()
	if err := cfg.Validate(); err != nil {
		return fail(err)
	}
	release, err := lock.Acquire(w.locks(), "task-"+t.ID)
	if err != nil {
		return fail(err)
	}
	defer release()
	if !t.Resume {
		// What an earlier run left must not go with this report, if this one
		// fails before it writes its own. Under the task's lock, so a run of
		// the same task by hand keeps its outputs.
		if err := os.RemoveAll(dir); err != nil {
			return fail(err)
		}
		// From here, whatever is in the outputs is this run's.
		out = dir
	}
	execute := func(runCtx context.Context, tk task.Task, rc repoconfig.Config) (task.Result, error) {
		return w.executeTask(runCtx, q, claim, tk, rc)
	}
	if w.runTask != nil {
		execute = w.runTask
	}
	res, err := execute(ctx, t, cfg)
	if err != nil {
		return queue.Done{
			TaskID:      t.ID,
			Outcome:     task.Failed,
			Reason:      err.Error(),
			Finished:    time.Now(),
			KeepOutputs: t.Resume && out == "",
			Telemetry:   telemetryFromResult(t, res),
		}, out
	}
	if !t.Resume || (!res.KeptCheckpoint && !strings.HasPrefix(res.Reason, "saved patch unavailable:")) {
		out = dir
	}
	keepOutputs := t.Resume && out == ""
	return queue.Done{
		TaskID:      t.ID,
		Outcome:     res.Outcome,
		Reason:      res.Reason,
		Finished:    time.Now(),
		KeepOutputs: keepOutputs,
		Telemetry:   telemetryFromResult(t, res),
	}, out
}

func telemetryFromResult(t task.Task, res task.Result) *queue.DoneTelemetry {
	hasStats := res.ReviewStats != nil && res.ReviewStats.HasActivity()
	if len(res.Rounds) == 0 && res.TotalTokens <= 0 && res.ReviewsUsed <= 0 && !hasStats {
		return nil
	}
	issued := res.Issued
	if issued.IsZero() {
		issued = t.Issued
	}
	mode := res.Mode
	if mode == "" {
		mode = t.PassMode()
	}
	var model task.Model
	if res.Model != nil {
		model = task.Model{
			ID:     clipBytes(res.Model.ID, 200),
			Label:  clipBytes(res.Model.Label, 200),
			Effort: clipBytes(res.Model.Effort, 32),
		}
	}
	var stats task.ReviewStats
	if res.ReviewStats != nil {
		stats = clampReviewStats(*res.ReviewStats)
	}
	var agentSec, checkSec, reviewSec float64
	reviewFixed := false
	for i, rd := range res.Rounds {
		agentSec += cleanSeconds(rd.AgentSeconds)
		for _, ch := range rd.Checks {
			checkSec += cleanSeconds(ch.Seconds)
		}
		if rd.Review != nil {
			reviewSec += cleanSeconds(rd.Review.Seconds)
			if i+1 < len(res.Rounds) && !rd.Review.Clean && rd.Review.Incomplete == "" {
				reviewFixed = true
			}
		}
	}
	return &queue.DoneTelemetry{
		Issued:        issued,
		Mode:          clipBytes(mode, 40),
		Model:         model,
		Rounds:        min(len(res.Rounds), 100),
		Tokens:        max(res.TotalTokens, 0),
		Usage:         res.Usage(),
		Reviews:       max(res.ReviewsUsed, 0),
		ReviewFixed:   reviewFixed,
		ReviewStats:   stats,
		AgentSeconds:  cleanSeconds(agentSec),
		CheckSeconds:  cleanSeconds(checkSec),
		ReviewSeconds: cleanSeconds(reviewSec),
		FinishedAt:    res.FinishedAt,
	}
}

func clampReviewStats(s task.ReviewStats) task.ReviewStats {
	return task.ReviewStats{
		CLIReviews: max(s.CLIReviews, 0),
		Critical:   max(s.Critical, 0),
		Major:      max(s.Major, 0),
		Minor:      max(s.Minor, 0),
		Nitpick:    max(s.Nitpick, 0),
		Accepted:   max(s.Accepted, 0),
		Rejected:   max(s.Rejected, 0),
		Escalated:  max(s.Escalated, 0),
	}
}

func cleanSeconds(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0
	}
	return v
}

func clipBytes(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	cut := 0
	for i := range s {
		if i > limit {
			break
		}
		cut = i
	}
	return s[:cut]
}

func (w Worker) stageContextDir(q Queue, claim string, t *task.Task) (string, func(), error) {
	noop := func() {}
	if t.Context == nil || !t.Context.HasStagedAttachments() {
		return "", noop, nil
	}
	cp := t.Context.Clone()
	t.Context = &cp
	var fetch func(name, dst string, maxBytes int64) error
	if aq, ok := q.(AttachmentQueue); ok && claim != "" {
		fetch = func(name, dst string, maxBytes int64) error { return aq.FetchAttachment(claim, name, dst, maxBytes) }
	} else if w.AttachmentFetcher != nil {
		fetch = func(name, dst string, maxBytes int64) error {
			return w.AttachmentFetcher(cp.RecordID, name, dst, maxBytes)
		}
	} else {
		cp.Warnings = append(cp.Warnings, "context attachment staging unavailable without an attachment fetcher")
		return "", noop, nil
	}
	ctxDir, err := run.MakeContextDir()
	if err != nil {
		return "", noop, fmt.Errorf("create context dir: %w", err)
	}
	cleanup := func() { _ = os.RemoveAll(ctxDir) }
	for _, att := range cp.Attachments {
		if att.Kind == "skipped" {
			continue
		}
		if !ctxbundle.ValidAttachmentName(att.Name) || att.SHA256 == "" {
			cleanup()
			return "", noop, fmt.Errorf("invalid staged context attachment %q", att.Name)
		}
		maxBytes := att.Size
		if maxBytes <= 0 {
			maxBytes = ctxbundle.MaxAllowedFileBytes
		}
		if maxBytes > ctxbundle.MaxAllowedFileBytes {
			cleanup()
			return "", noop, fmt.Errorf("context attachment %q exceeds max size", att.Name)
		}
		dst := filepath.Join(ctxDir, att.Name)
		if err := fetch(att.Name, dst, maxBytes); err != nil {
			cleanup()
			return "", noop, fmt.Errorf("fetch context attachment %s: %w", att.Name, err)
		}
		sum, err := fileSHA256(dst)
		if err != nil {
			_ = os.Remove(dst)
			cleanup()
			return "", noop, fmt.Errorf("hash context attachment %s: %w", att.Name, err)
		}
		if !strings.EqualFold(sum, att.SHA256) {
			_ = os.Remove(dst)
			cleanup()
			return "", noop, fmt.Errorf("context attachment %s sha256 mismatch", att.Name)
		}
		if err := os.Chmod(dst, 0o400); err != nil {
			cleanup()
			return "", noop, fmt.Errorf("chmod context attachment %s: %w", att.Name, err)
		}
	}
	return ctxDir, cleanup, nil
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
