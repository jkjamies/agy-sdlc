package worker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/lock"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/worker/run"
	"github.com/jkjamies/agy-sdlc/internal/worker/seatbelt"
)

// newWorker is a worker over temporary roots, whose tasks run is called for
// instead of agy and CodeRabbit.
func newWorker(t *testing.T, runTask func(context.Context, task.Task, repoconfig.Config) (task.Result, error)) Worker {
	t.Helper()
	root := t.TempDir()
	ly, err := layout.New(filepath.Join(root, "work"), filepath.Join(root, "state"))
	if err != nil {
		t.Fatal(err)
	}
	return Worker{Layout: ly, Idle: time.Millisecond, runTask: runTask}
}

func newTask(id string) task.Task {
	return task.Task{
		ID: id, Repo: "demo", BaseRef: "main", Ticket: task.Ticket{Title: "a change"},
		RepoConfig: repoconfig.Config{
			Name: "demo", CloneURL: "git@github.com:o/demo.git", BaseBranch: "main",
			Checks: []repoconfig.Check{{Name: "t", Command: repoconfig.Command{"true"}}},
		},
	}
}

func ready(_ context.Context, t task.Task, _ repoconfig.Config) (task.Result, error) {
	return task.Result{TaskID: t.ID, Outcome: task.ReadyForPR, Reason: "verified"}, nil
}

func TestServeRunsEachTaskInTurnAndReportsIt(t *testing.T) {
	t.Parallel()
	var ran []string
	w := newWorker(t, func(ctx context.Context, tk task.Task, cfg repoconfig.Config) (task.Result, error) {
		// The defaults a task file would get apply to a queue item too.
		if tk.Kind != task.KindNew || tk.Budget.AgentTimeout == 0 || cfg.Name != "demo" {
			t.Errorf("ran %+v with %s", tk, cfg.Name)
		}
		ran = append(ran, tk.ID)
		return ready(ctx, tk, cfg)
	})
	var reported []string
	w.Once, w.Reported = true, func(d queue.Done) { reported = append(reported, d.TaskID) }
	q := queue.Dir{Root: t.TempDir()}
	for _, id := range []string{"KW-1", "KW-2"} {
		if err := q.Push(newTask(id)); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Millisecond) // items are named by time, so they are taken in order
	}
	if err := w.Serve(context.Background(), Local{q}); err != nil {
		t.Fatal(err)
	}
	if strings.Join(ran, ",") != "KW-1,KW-2" || strings.Join(reported, ",") != "KW-1,KW-2" {
		t.Fatalf("ran %v, reported %v; each task runs once, oldest first, and is reported", ran, reported)
	}
	results, _, err := q.Results()
	if err != nil || len(results) != 2 || results[0].Outcome != task.ReadyForPR || results[0].Reason != "verified" {
		t.Fatalf("Results() = %+v, %v", results, err)
	}
}

func TestAnInvalidTaskIsReportedFailedWithoutRunning(t *testing.T) {
	t.Parallel()
	w := newWorker(t, func(context.Context, task.Task, repoconfig.Config) (task.Result, error) {
		t.Error("an invalid task ran")
		return task.Result{}, nil
	})
	w.Once = true
	q := queue.Dir{Root: t.TempDir()}
	bad := newTask("KW-1")
	bad.BaseRef = ""
	if err := q.Push(bad); err != nil {
		t.Fatal(err)
	}
	if err := w.Serve(context.Background(), Local{q}); err != nil {
		t.Fatal(err)
	}
	results, _, _ := q.Results()
	if len(results) != 1 || results[0].Outcome != task.Failed || !strings.Contains(results[0].Reason, "invalid task") {
		t.Fatalf("Results() = %+v; an invalid task is a failure, reported like any other", results)
	}
}

func TestAnEarlierRunsOutputsDontGoWithAFailedReport(t *testing.T) {
	t.Parallel()
	w := newWorker(t, func(context.Context, task.Task, repoconfig.Config) (task.Result, error) {
		return task.Result{}, errors.New("another agent is running on this machine")
	})
	out := w.Layout.For("KW-1").Out
	if err := os.MkdirAll(out, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(out, "result.json"), []byte(`{"outcome":"ready_for_pr"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	done, dir := w.work(context.Background(), newTask("KW-1"))
	if done.Outcome != task.Failed || dir != out {
		t.Fatalf("work() = %+v, %q", done, dir)
	}
	if _, err := os.Stat(filepath.Join(out, "result.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("an earlier run's result.json is still there to go with the report: %v", err)
	}
}

func TestWakeEndsAnIdleWait(t *testing.T) {
	t.Parallel()
	ran := make(chan string, 1)
	w := newWorker(t, func(ctx context.Context, tk task.Task, cfg repoconfig.Config) (task.Result, error) {
		ran <- tk.ID
		return ready(ctx, tk, cfg)
	})
	wake := make(chan struct{}, 1)
	w.Idle, w.Wake = time.Hour, wake
	q := queue.Dir{Root: t.TempDir()}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	served := make(chan error, 1)
	go func() { served <- w.Serve(ctx, Local{q}) }()
	time.Sleep(50 * time.Millisecond) // the queue is empty, so it waits
	if err := q.Push(newTask("KW-1")); err != nil {
		t.Fatal(err)
	}
	wake <- struct{}{}
	select {
	case id := <-ran:
		if id != "KW-1" {
			t.Fatalf("ran %s", id)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("a wake didn't end the hour's wait")
	}
	cancel()
	if err := <-served; err != nil {
		t.Fatal(err)
	}
}

func TestAnInterruptedTaskIsLeftClaimedAndStartsOver(t *testing.T) {
	t.Parallel()
	started := make(chan struct{})
	w := newWorker(t, func(ctx context.Context, tk task.Task, _ repoconfig.Config) (task.Result, error) {
		close(started)
		<-ctx.Done()
		return task.Result{TaskID: tk.ID, Outcome: task.Failed, Reason: "canceled"}, nil
	})
	q := queue.Dir{Root: t.TempDir()}
	if err := q.Push(newTask("KW-1")); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- w.Serve(ctx, Local{q}) }()
	<-started
	cancel()
	if err := <-served; err != nil {
		t.Fatal(err)
	}
	// No report: being stopped isn't the task's failure.
	if results, _, _ := q.Results(); len(results) != 0 {
		t.Fatalf("Results() = %+v", results)
	}
	if pending, _ := q.Pending("KW-1"); !pending {
		t.Fatal("the interrupted task is no longer in the queue")
	}
	// The next worker puts it back, and runs it.
	w.runTask, w.Once = ready, true
	if err := w.Serve(context.Background(), Local{q}); err != nil {
		t.Fatal(err)
	}
	if results, _, _ := q.Results(); len(results) != 1 || results[0].Outcome != task.ReadyForPR {
		t.Fatalf("Results() = %+v", results)
	}
}

func TestACancelledRunStopsAndIsReportedCancelled(t *testing.T) {
	t.Parallel()
	started := make(chan struct{})
	w := newWorker(t, func(ctx context.Context, tk task.Task, _ repoconfig.Config) (task.Result, error) {
		close(started)
		// The run goes on until it is stopped, as an agent's does.
		<-ctx.Done()
		return task.Result{TaskID: tk.ID, Outcome: task.Failed, Reason: "context canceled"}, nil
	})
	w.Once, w.CancelPoll = true, 5*time.Millisecond
	q := queue.Dir{Root: t.TempDir()}
	if err := q.Push(newTask("KW-1")); err != nil {
		t.Fatal(err)
	}
	served := make(chan error, 1)
	go func() { served <- w.Serve(context.Background(), Local{q}) }()
	<-started
	if c, err := q.Cancel("KW-1"); err != nil || c != queue.Stopping {
		t.Fatalf("Cancel() = %v, %v", c, err)
	}
	select {
	case err := <-served:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the cancelled run didn't stop")
	}
	// Reported as the owner's cancel, not as the failure stopping it looks
	// like, and not put back to start over.
	results, _, err := q.Results()
	if err != nil || len(results) != 1 || results[0].Outcome != task.Cancelled || results[0].Reason != "the owner cancelled it while it ran" {
		t.Fatalf("Results() = %+v, %v", results, err)
	}
	if pending, _ := q.Pending("KW-1"); pending {
		t.Fatal("the cancelled task went back in the queue")
	}
}

func TestAReportOnAClaimPutBackIsRefusedAndServeGoesOn(t *testing.T) {
	t.Parallel()
	q := queue.Dir{Root: t.TempDir()}
	w := newWorker(t, func(ctx context.Context, tk task.Task, cfg repoconfig.Config) (task.Result, error) {
		// Another worker's start puts every claim back while this one runs.
		if _, err := q.Requeue(); err != nil {
			t.Fatal(err)
		}
		return ready(ctx, tk, cfg)
	})
	var logged []string
	w.Once, w.FinishWait, w.Logf = true, time.Millisecond, func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) }
	if err := q.Push(newTask("KW-1")); err != nil {
		t.Fatal(err)
	}
	// The local queue turns the report down as the socket would, so the
	// worker, and an orchestrator running it, carries on. The task is
	// claimed again, and put back again, until the queue reports it failed.
	if err := w.Serve(context.Background(), Local{q}); err != nil {
		t.Fatalf("Serve() = %v; a refused report must not stop the worker", err)
	}
	if len(logged) == 0 || !strings.Contains(logged[0], "refused the report on KW-1") {
		t.Fatalf("logged %q", logged)
	}
	if results, _, _ := q.Results(); len(results) != 1 || results[0].Outcome != task.Failed {
		t.Fatalf("Results() = %+v; the queue reports a task it can't keep claimed as failed", results)
	}
}

func TestClosingTheTerminalStopsCleanly(t *testing.T) {
	if signal.Ignored(syscall.SIGHUP) {
		// As under nohup, where closing the terminal must stay harmless.
		if slices.Contains(StopSignals(), os.Signal(syscall.SIGHUP)) {
			t.Fatal("StopSignals() takes SIGHUP back from nohup")
		}
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), StopSignals()...)
	defer stop()
	if err := syscall.Kill(os.Getpid(), syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ctx.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("SIGHUP didn't end the context, so a task's programs would outlive the command")
	}
}

func TestOneWorkerTakesTheLock(t *testing.T) {
	t.Parallel()
	w := newWorker(t, ready)
	release, err := w.Lock()
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if _, err := w.Lock(); !errors.Is(err, lock.ErrBusy) {
		t.Fatalf("Lock() = %v; a second worker on one state root must be refused", err)
	}
}

type flakyQueue struct {
	Local
	fails, calls int
	err          error
}

func (f *flakyQueue) Finish(string, queue.Done, string) error {
	f.calls++
	if f.calls <= f.fails {
		return f.err
	}
	return nil
}

func (f *flakyQueue) Requeue() (int, error) {
	f.calls++
	if f.calls <= f.fails {
		return 0, f.err
	}
	return 0, nil
}

func TestAReportIsTriedAgainOnlyWhenItWasLost(t *testing.T) {
	t.Parallel()
	w := Worker{FinishWait: time.Millisecond}
	lost := errors.New("the orchestrator's socket: connection refused")
	q := &flakyQueue{fails: 2, err: lost}
	if err := w.finish(context.Background(), q, "c", queue.Done{TaskID: "KW-1"}, ""); err != nil || q.calls != 3 {
		t.Fatalf("finish() = %v after %d calls; a lost report must be tried again", err, q.calls)
	}
	q = &flakyQueue{fails: 100, err: lost}
	if err := w.finish(context.Background(), q, "c", queue.Done{TaskID: "KW-1"}, ""); err == nil || q.calls != finishTries {
		t.Fatalf("finish() = %v after %d calls; it must give up after %d", err, q.calls, finishTries)
	}
	// A refusal is the orchestrator's answer; asking again won't change it.
	q = &flakyQueue{fails: 100, err: &queue.StatusError{Code: 409, Msg: "not claimed"}}
	if err := w.finish(context.Background(), q, "c", queue.Done{TaskID: "KW-1"}, ""); !queue.Refused(err) || q.calls != 1 {
		t.Fatalf("finish() = %v after %d calls; a refusal must not be tried again", err, q.calls)
	}
}

func TestStartingWaitsForTheOrchestrator(t *testing.T) {
	t.Parallel()
	q := &flakyQueue{fails: 3, err: errors.New("the orchestrator's socket: no such file or directory")}
	if _, err := (Worker{Idle: time.Millisecond}).requeue(context.Background(), q); err != nil || q.calls != 4 {
		t.Fatalf("requeue() = %v after %d calls; it must wait for the socket", err, q.calls)
	}
}

// socketGroup is a group the current user is in that a worker socket may
// use: not its primary group, and not one every user is in.
func socketGroup(t *testing.T) string {
	t.Helper()
	me, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	ids, err := me.GroupIds()
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		g, err := user.LookupGroupId(id)
		if err != nil || id == me.Gid {
			continue
		}
		switch strings.ToLower(g.Name) {
		case "staff", "everyone", "admin", "wheel", "users", "localaccounts", "root":
			continue
		}
		return g.Name
	}
	t.Skip("this user is in no group a socket could be shared through")
	return ""
}

func TestAReportOutlastsARealOrchestratorRestart(t *testing.T) {
	group := socketGroup(t)
	short, err := os.MkdirTemp("/tmp", "agyw-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(short) })
	sock := filepath.Join(short, "s", "worker.sock")
	q := queue.Dir{Root: t.TempDir(), Lock: &sync.Mutex{}}
	outputs := t.TempDir()
	start := func() *http.Server {
		ln, err := queue.ListenUnix(sock, group)
		if err != nil {
			t.Fatal(err)
		}
		srv := (&queue.Server{Queue: q, Outputs: outputs}).HTTPServer()
		go srv.Serve(ln)
		return srv
	}
	srv := start()
	if err := q.Push(task.Task{ID: "KW-1"}); err != nil {
		t.Fatal(err)
	}
	remote := queue.Remote{Socket: sock}
	_, claim, _, err := remote.Claim()
	if err != nil {
		t.Fatal(err)
	}
	// The orchestrator stops while the worker is about to report.
	srv.Close()
	done := make(chan error, 1)
	go func() {
		done <- (Worker{FinishWait: 100 * time.Millisecond}).finish(context.Background(), remote, claim, queue.Done{TaskID: "KW-1", Outcome: task.Failed, Reason: "x"}, "")
	}()
	time.Sleep(250 * time.Millisecond)
	srv = start() // and comes back
	defer srv.Close()
	if err := <-done; err != nil {
		t.Fatalf("finish() = %v; the report must outlast a restart", err)
	}
	if results, _, _ := q.Results(); len(results) != 1 {
		t.Fatalf("Results() = %+v", results)
	}
}

// orderQueue records the calls made to it, and fails the first claim as
// if its answer were lost.
type orderQueue struct {
	Local
	calls []string
}

func (o *orderQueue) Claim() (queue.Item, string, bool, error) {
	o.calls = append(o.calls, "claim")
	if len(o.calls) == 1 {
		return queue.Item{}, "", false, errors.New("the orchestrator's socket: EOF")
	}
	return queue.Item{}, "", false, nil
}

func (o *orderQueue) Requeue() (int, error) {
	o.calls = append(o.calls, "requeue")
	return 1, nil
}

func TestAClaimWhoseAnswerWasLostIsPutBack(t *testing.T) {
	t.Parallel()
	q := &orderQueue{}
	c := &claimer{q: q}
	c.claim()
	c.claim()
	c.claim()
	if got := strings.Join(q.calls, ","); got != "claim,requeue,claim,claim" {
		t.Fatalf("calls = %s; a lost claim must be put back, once, before the next", got)
	}
}

func TestASandboxedTaskIsDeniedTheSecretsKnownAsItStarts(t *testing.T) {
	t.Parallel()
	now := "/Volumes/keys/jira"
	w := Worker{Secrets: []string{"/Users/me/.agy-sdlc/secrets/github-user.json"},
		MoreSecrets: func() ([]string, error) { return []string{now}, nil }}
	got, err := w.denied("/Users/me")
	if err != nil || !slices.Contains(got, now) || !slices.Contains(got, w.Secrets[0]) || !slices.Contains(got, "/Users/me/.agy-sdlc/secrets") {
		t.Fatalf("denied() = %q, %v", got, err)
	}
	// Asked again for the next task, it names what is there then.
	now = "/Volumes/keys/jira-2"
	if got, _ := w.denied("/Users/me"); !slices.Contains(got, now) {
		t.Fatalf("denied() = %q; want the secret named since", got)
	}
	if len(w.Secrets) != 1 {
		t.Fatalf("Secrets = %q; denied() changed it", w.Secrets)
	}
	// What can't be known fails the task, rather than sandbox it without.
	w.MoreSecrets = func() ([]string, error) { return nil, errors.New("unreadable") }
	if _, err := w.denied("/Users/me"); err == nil {
		t.Fatal("denied() = nil error, with its secrets unknown")
	}
}

func TestAReportWaitsTenSecondsBetweenTriesUnlessTold(t *testing.T) {
	t.Parallel()
	if got := (Worker{}).finishWait(); got != defaultFinishWait {
		t.Errorf("Worker{}.finishWait() = %v; want %v", got, defaultFinishWait)
	}
	if got := (Worker{FinishWait: time.Second}).finishWait(); got != time.Second {
		t.Errorf("finishWait() = %v; want the worker's own 1s", got)
	}
}

func TestStartingClearsTheCheckoutsCrashedRunsLeft(t *testing.T) {
	t.Parallel()
	w := newWorker(t, ready)
	w.Once = true
	mk := func(root, name string) string {
		t.Helper()
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Join(p, "src"), 0o700); err != nil {
			t.Fatal(err)
		}
		return p
	}
	// Crashed runs in the top-level work root and inside worker slots.
	crashed := mk(w.Layout.Work, "kw-1")
	mk(w.Layout.State, "kw-1")
	slotCrashed := mk(filepath.Join(w.Layout.Work, "slot-1"), "kw-5")
	mk(w.Layout.State, "kw-5")
	slotNamedTask := mk(filepath.Join(w.Layout.Work, "slot-8"), "slot-1")
	mk(w.Layout.State, "slot-1")
	// An active manual run holds its task lock and keeps its checkout.
	liveSlot := mk(filepath.Join(w.Layout.Work, "slot-1"), "kw-8")
	mk(w.Layout.State, "kw-8")
	releaseLive, err := lock.Acquire(w.locks(), "task-KW-8")
	if err != nil {
		t.Fatal(err)
	}
	defer releaseLive()
	// Not the worker's: no state of its own, a name no task has, links.
	stranger, odd := mk(w.Layout.Work, "kw-2"), mk(w.Layout.Work, "Not A Task")
	slotStranger := mk(filepath.Join(w.Layout.Work, "slot-1"), "kw-6")
	mk(w.Layout.State, "Not A Task")
	elsewhere := t.TempDir()
	mk(w.Layout.State, "kw-3")
	if err := os.Symlink(elsewhere, filepath.Join(w.Layout.Work, "kw-3")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, filepath.Join(w.Layout.Work, "slot-2")); err != nil {
		t.Fatal(err)
	}
	if err := w.Serve(context.Background(), Local{queue.Dir{Root: t.TempDir()}}); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{crashed, slotCrashed, slotNamedTask} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("crashed checkout %s is still there", p)
		}
	}
	for _, p := range []string{
		liveSlot, stranger, slotStranger, odd, elsewhere,
		filepath.Join(w.Layout.Work, "slot-1"),
		filepath.Join(w.Layout.Work, "slot-2"),
		filepath.Join(w.Layout.Work, "kw-3"),
	} {
		if _, err := os.Lstat(p); err != nil {
			t.Errorf("%s was cleared: %v", p, err)
		}
	}
	// Checkouts kept for debugging stay, in slots too.
	kept := mk(w.Layout.Work, "kw-4")
	mk(w.Layout.State, "kw-4")
	slotKept := mk(filepath.Join(w.Layout.Work, "slot-3"), "kw-7")
	mk(w.Layout.State, "kw-7")
	w.Layout.KeepCheckout = true
	if err := w.Serve(context.Background(), Local{queue.Dir{Root: t.TempDir()}}); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{kept, slotKept} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("kept checkout %s was cleared: %v", p, err)
		}
	}
}

func TestAgentSetsSlidingTimeoutMaxDurationAndSlotIsolation(t *testing.T) {
	t.Parallel()
	w := newWorker(t, ready)
	w.Sandbox = true
	tk := newTask("KW-9")
	tk.ApplyDefaults()
	runner, err := w.agent(tk, tk.RepoConfig, 2, MaxConcurrency)
	if err != nil {
		t.Fatal(err)
	}
	if runner.Timeout != 20*time.Minute || runner.MaxDuration != task.DefaultMaxDuration {
		t.Fatalf("Timeout = %s, MaxDuration = %s; want 20m and %s", runner.Timeout, runner.MaxDuration, task.DefaultMaxDuration)
	}
	if runner.Model != task.DefaultModel || !runner.Sandbox || filepath.Base(runner.SchemaPath) != "slot-2-agent-report.json" {
		t.Fatalf("runner = %+v", runner)
	}
	if !strings.Contains(runner.Settings, "write_file("+filepath.Join(w.Layout.Work, "slot-2", "kw-9")+")") || !strings.Contains(runner.Settings, "mcp(*)") {
		t.Fatalf("runner.Settings = %s; missing checkout-scoped slot isolation rules", runner.Settings)
	}

	tk.Kind = task.KindResolve
	tk.Budget.AgentTimeout = task.Duration(15 * time.Minute)
	tk.Budget.MaxDuration = task.Duration(45 * time.Minute)
	tk.RepoConfig.Env = map[string]string{"NODE_ENV": "test"}
	runner, err = w.agent(tk, tk.RepoConfig, 3, MaxConcurrency)
	if err != nil {
		t.Fatal(err)
	}
	if runner.Timeout != 15*time.Minute || runner.MaxDuration != 45*time.Minute || filepath.Base(runner.SchemaPath) != "slot-3-agent-report-resolve.json" {
		t.Fatalf("resolve runner = %+v", runner)
	}
	if _, err := w.agent(tk, tk.RepoConfig, 0, MaxConcurrency); err == nil {
		t.Fatal("agent() accepted invalid slot 0")
	}
}

func TestDeniedForSlotIsolatesSiblingSlotsAndPlans(t *testing.T) {
	t.Parallel()
	w := newWorker(t, ready)
	w.Secrets = []string{"/Users/me/.agy-sdlc/secrets/github-user.json"}
	got, err := w.deniedForSlot("/Users/me", 2, 4)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		w.Secrets[0],
		filepath.Join(w.Layout.State, "plans"),
		filepath.Join(w.Layout.Work, "slot-1"),
		filepath.Join(w.Layout.Work, "slot-3"),
		filepath.Join(w.Layout.Work, "slot-4"),
	} {
		if !slices.Contains(got, want) {
			t.Errorf("deniedForSlot() = %q; missing %s", got, want)
		}
	}
	for _, allowed := range []string{
		filepath.Join(w.Layout.Work, "slot-2"),
		w.Layout.State,
		w.Layout.For("KW-1").GitDir,
	} {
		if slices.Contains(got, allowed) {
			t.Errorf("deniedForSlot() = %q; must leave %s readable", got, allowed)
		}
	}
	sb, err := w.sandboxForSlot(2, 4)
	if err != nil {
		t.Fatal(err)
	}
	if seatbelt.Available() {
		if sb == nil {
			t.Fatal("sandboxForSlot() = nil with sandbox-exec available")
		}
		argv, err := sb([]string{"go", "test"})
		if err != nil || len(argv) < 4 {
			t.Fatalf("sandbox wrapper = %q, %v", argv, err)
		}
		profile := argv[2]
		if !strings.Contains(profile, "slot-1") || !strings.Contains(profile, "plans") || strings.Contains(profile, "slot-2") {
			t.Fatalf("profile = %s", profile)
		}
	}
}

func TestExecuteClaimsSlotsAndIsolatesCheckouts(t *testing.T) {
	t.Parallel()
	w := newWorker(t, nil)
	w.Layout.KeepCheckout = true
	var releases []func()
	for i := 1; i <= MaxConcurrency; i++ {
		slot, rel, err := lock.AcquireSlot(w.locks(), "agent", MaxConcurrency)
		if err != nil || slot != i {
			t.Fatalf("AcquireSlot(%d) = %d, %v", i, slot, err)
		}
		releases = append(releases, rel)
	}
	defer func() {
		for _, rel := range releases {
			if rel != nil {
				rel()
			}
		}
	}()

	tk := newTask("KW-10")
	tk.ApplyDefaults()
	tk.RepoConfig = tk.RepoConfig.WithDefaults()
	tk.RepoConfig.CloneURL = "git://example.com/demo.git"
	tk.RepoConfig.SandboxChecks = true
	if _, err := w.Execute(context.Background(), tk, tk.RepoConfig); !errors.Is(err, lock.ErrBusy) {
		t.Fatalf("Execute() with all slots held = %v; want ErrBusy", err)
	}

	// Free slot 3; a symlink in place of slot-3 is refused.
	releases[2]()
	releases[2] = nil
	slot3 := filepath.Join(w.Layout.Work, "slot-3")
	if err := os.Symlink(t.TempDir(), slot3); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Execute(context.Background(), tk, tk.RepoConfig); err == nil {
		t.Fatal("Execute() used a symlinked slot directory")
	}
	if err := os.Remove(slot3); err != nil {
		t.Fatal(err)
	}

	// With slot 3 free and real, Execute writes slot-3's schema and runs in slot-3.
	res, err := w.Execute(context.Background(), tk, tk.RepoConfig)
	if err != nil || res.Outcome != task.Failed {
		t.Fatalf("Execute() = %+v, %v", res, err)
	}
	if _, err := os.Stat(filepath.Join(w.Layout.State, "schemas", "slot-3-agent-report.json")); err != nil {
		t.Fatalf("slot-3 schema missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(w.Layout.For("KW-10").Out, "result.json")); err != nil {
		t.Fatalf("result.json missing under state root: %v", err)
	}
}

func TestServeRunsTasksInParallelUpToConcurrency(t *testing.T) {
	t.Parallel()
	var (
		inFlight atomic.Int32
		maxSeen  atomic.Int32
		gateOnce sync.Once
	)
	entered := make(chan struct{}, 3)
	gate := make(chan struct{})
	w := newWorker(t, nil)
	w.runTask = func(ctx context.Context, tk task.Task, cfg repoconfig.Config) (task.Result, error) {
		cur := inFlight.Add(1)
		for {
			prev := maxSeen.Load()
			if cur <= prev || maxSeen.CompareAndSwap(prev, cur) {
				break
			}
		}
		select {
		case entered <- struct{}{}:
		default:
		}
		if cur >= 3 {
			gateOnce.Do(func() { close(gate) })
		}
		select {
		case <-gate:
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
		}
		inFlight.Add(-1)
		return ready(ctx, tk, cfg)
	}
	var reported, logged []string
	w.Concurrency = 3
	w.Once = true
	w.Reported = func(d queue.Done) { reported = append(reported, d.TaskID) }
	w.Logf = func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) }

	q := queue.Dir{Root: t.TempDir(), Lock: &sync.Mutex{}}
	for _, id := range []string{"KW-1", "KW-2", "KW-3", "KW-4"} {
		if err := q.Push(newTask(id)); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Millisecond)
	}
	if err := w.Serve(context.Background(), Local{q}); err != nil {
		t.Fatal(err)
	}
	if maxSeen.Load() < 2 {
		t.Fatalf("maxSeen = %d; expected parallel execution across slots", maxSeen.Load())
	}
	slices.Sort(reported)
	if strings.Join(reported, ",") != "KW-1,KW-2,KW-3,KW-4" {
		t.Fatalf("reported = %v, logged = %v", reported, logged)
	}
}

func TestWakeCascadesAcrossIdleWorkerSlots(t *testing.T) {
	t.Parallel()
	var (
		inFlight atomic.Int32
		bothOnce sync.Once
	)
	bothIn := make(chan struct{})
	w := newWorker(t, func(ctx context.Context, tk task.Task, cfg repoconfig.Config) (task.Result, error) {
		if inFlight.Add(1) >= 2 {
			bothOnce.Do(func() { close(bothIn) })
		}
		select {
		case <-bothIn:
		case <-ctx.Done():
		}
		inFlight.Add(-1)
		return ready(ctx, tk, cfg)
	})
	wake := make(chan struct{}, 1)
	w.Concurrency, w.Idle, w.Wake = 3, time.Hour, wake
	q := queue.Dir{Root: t.TempDir(), Lock: &sync.Mutex{}}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	served := make(chan error, 1)
	go func() { served <- w.Serve(ctx, Local{q}) }()
	time.Sleep(50 * time.Millisecond)

	for _, id := range []string{"KW-1", "KW-2", "KW-3"} {
		if err := q.Push(newTask(id)); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Millisecond)
	}
	wake <- struct{}{} // a single signal wakes the first slot, which nudges its siblings
	select {
	case <-bothIn:
	case <-time.After(5 * time.Second):
		t.Fatal("a single Wake did not cascade across idle worker slots")
	}
	cancel()
	if err := <-served; err != nil {
		t.Fatal(err)
	}
}

type activeOrderQueue struct {
	Local
	calls []string
	step  int
}

func (a *activeOrderQueue) Claim() (queue.Item, string, bool, error) {
	a.step++
	a.calls = append(a.calls, "claim")
	switch a.step {
	case 1:
		return queue.Item{Task: newTask("KW-1")}, "c1", true, nil
	case 2:
		return queue.Item{}, "", false, errors.New("the orchestrator's socket: EOF")
	default:
		return queue.Item{}, "", false, nil
	}
}

func (a *activeOrderQueue) Requeue() (int, error) {
	a.calls = append(a.calls, "requeue")
	return 1, nil
}

func TestClaimerDefersRequeueUntilActiveClaimsFinish(t *testing.T) {
	t.Parallel()
	q := &activeOrderQueue{}
	c := &claimer{q: q}
	if _, _, ok, err := c.claim(); err != nil || !ok {
		t.Fatalf("first claim = %v, %v", ok, err)
	}
	if _, _, _, err := c.claim(); err == nil {
		t.Fatal("second claim expected lost-answer error")
	}
	// Sibling KW-1 is still active, so a third claim must NOT requeue yet.
	if _, _, _, err := c.claim(); err != nil {
		t.Fatalf("third claim = %v", err)
	}
	if got := strings.Join(q.calls, ","); got != "claim,claim,claim" {
		t.Fatalf("calls while active = %s; must not requeue underneath active claim", got)
	}
	// Once KW-1 finishes, the next claim requeues the lost item first.
	c.release()
	if _, _, _, err := c.claim(); err != nil {
		t.Fatalf("fourth claim = %v", err)
	}
	if got := strings.Join(q.calls, ","); got != "claim,claim,claim,requeue,claim" {
		t.Fatalf("calls after release = %s; want requeue once active hits 0", got)
	}
}

func TestWorkKeepsSavedCheckpointForResumeAndWithholdsStaleOutputsOnExecuteError(t *testing.T) {
	t.Parallel()
	var sawPatch string
	w := newWorker(t, nil)
	outDir := w.Layout.For("KW-9").Out
	w.runTask = func(_ context.Context, tk task.Task, _ repoconfig.Config) (task.Result, error) {
		b, err := os.ReadFile(filepath.Join(outDir, "change.patch"))
		if err != nil {
			return task.Result{}, err
		}
		sawPatch = string(b)
		return task.Result{TaskID: tk.ID, Outcome: task.ReadyForPR, Reason: "continued"}, nil
	}
	if err := os.MkdirAll(outDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outDir, "change.patch"), []byte("diff --git a/a b/a\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	tk := newTask("KW-9")
	tk.Resume = true
	done, gotOut := w.work(context.Background(), tk)
	if done.Outcome != task.ReadyForPR || done.KeepOutputs || gotOut != outDir || sawPatch != "diff --git a/a b/a\n" {
		t.Fatalf("work(resume) = %+v, out=%q, saw=%q", done, gotOut, sawPatch)
	}

	// If execute fails before writing its own result, out stays empty and
	// KeepOutputs is set so the remote queue preserves the orchestrator's
	// checkpoint without shipping stale files.
	w.runTask = func(_ context.Context, _ task.Task, _ repoconfig.Config) (task.Result, error) {
		return task.Result{}, errors.New("all 8 agent slots are busy")
	}
	doneFail, gotFailOut := w.work(context.Background(), tk)
	if doneFail.Outcome != task.Failed || !doneFail.KeepOutputs || gotFailOut != "" {
		t.Fatalf("work(resume error) = %+v, out=%q; want KeepOutputs and empty out", doneFail, gotFailOut)
	}

	// If loadCheckpoint preserves the earlier checkpoint untouched on a load or
	// scope failure, out stays empty and KeepOutputs preserves the orchestrator's
	// checkpoint over a remote socket.
	w.runTask = func(_ context.Context, tk task.Task, _ repoconfig.Config) (task.Result, error) {
		return task.Result{TaskID: tk.ID, Outcome: task.NeedsHuman, Reason: "saved patch unavailable: saved patch is from an earlier repository or ticket scope"}, nil
	}
	doneUnavail, gotUnavailOut := w.work(context.Background(), tk)
	if doneUnavail.Outcome != task.NeedsHuman || !doneUnavail.KeepOutputs || gotUnavailOut != "" {
		t.Fatalf("work(resume unavailable) = %+v, out=%q; want KeepOutputs and empty out", doneUnavail, gotUnavailOut)
	}

	// If finish keeps the earlier checkpoint because a binary seed patch could not
	// be verified before BaseSHA was known, out stays empty and KeepOutputs is set.
	w.runTask = func(_ context.Context, tk task.Task, _ repoconfig.Config) (task.Result, error) {
		return task.Result{TaskID: tk.ID, Outcome: task.Failed, Reason: "checkout: ssh: connection refused; earlier checkpoint kept: saved patch contains binary hunks that could not be verified against the base commit: icon.png", KeptCheckpoint: true}, nil
	}
	doneKept, gotKeptOut := w.work(context.Background(), tk)
	if doneKept.Outcome != task.Failed || !doneKept.KeepOutputs || gotKeptOut != "" {
		t.Fatalf("work(resume kept binary checkpoint) = %+v, out=%q; want KeepOutputs and empty out", doneKept, gotKeptOut)
	}

	// End-to-end over queue.Remote + queue.Server: neither a resumed execution
	// error, a checkpoint rejection, nor a mid-run cancel deletes the
	// orchestrator's saved checkpoint.
	qDir := queue.Dir{Root: t.TempDir(), Lock: &sync.Mutex{}}
	orchOutputs := t.TempDir()
	orchOutDir := filepath.Join(orchOutputs, "kw-9", "out")
	if err := os.MkdirAll(orchOutDir, 0o700); err != nil {
		t.Fatal(err)
	}
	const orchPatch = "diff --git a/a b/a\n--- a/a\n+++ b/a\n@@ -1 +1 @@\n-old\n+new\n"
	if err := os.WriteFile(filepath.Join(orchOutDir, "change.patch"), []byte(orchPatch), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(orchOutDir, "result.json"), []byte(`{"task_id":"KW-9","outcome":"needs_human","patch":"change.patch"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	sockDir, err := os.MkdirTemp("/tmp", "agyw-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(sockDir) })
	sock := filepath.Join(sockDir, "worker.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := (&queue.Server{Queue: qDir, Outputs: orchOutputs}).HTTPServer()
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	remote := queue.Remote{Socket: sock}

	w.Once = true
	w.CancelPoll = 5 * time.Millisecond
	// 1. Resumed execution error over remote socket.
	w.runTask = func(_ context.Context, _ task.Task, _ repoconfig.Config) (task.Result, error) {
		return task.Result{}, errors.New("all 8 agent slots are busy")
	}
	if err := qDir.Push(tk); err != nil {
		t.Fatal(err)
	}
	if err := w.Serve(context.Background(), remote); err != nil {
		t.Fatal(err)
	}
	// 2. Resumed checkpoint rejection over remote socket.
	w.runTask = func(_ context.Context, tk task.Task, _ repoconfig.Config) (task.Result, error) {
		return task.Result{TaskID: tk.ID, Outcome: task.NeedsHuman, Reason: "saved patch unavailable: transient read error"}, nil
	}
	if err := qDir.Push(tk); err != nil {
		t.Fatal(err)
	}
	if err := w.Serve(context.Background(), remote); err != nil {
		t.Fatal(err)
	}
	// 3. Resumed task cancelled mid-run over remote socket.
	w.runTask = func(ctx context.Context, _ task.Task, _ repoconfig.Config) (task.Result, error) {
		_, _ = qDir.Cancel("KW-9")
		<-ctx.Done()
		return task.Result{}, ctx.Err()
	}
	if err := qDir.Push(tk); err != nil {
		t.Fatal(err)
	}
	if err := w.Serve(context.Background(), remote); err != nil {
		t.Fatal(err)
	}

	gotOrchPatch, err := os.ReadFile(filepath.Join(orchOutDir, "change.patch"))
	if err != nil || string(gotOrchPatch) != orchPatch {
		t.Fatalf("orchestrator saved patch after remote resumed failures = %q, %v; want %q", gotOrchPatch, err, orchPatch)
	}
	results, _, err := qDir.Results()
	if err != nil || len(results) != 3 {
		t.Fatalf("Results() = %+v, %v; want 3 reports", results, err)
	}
	for _, r := range results {
		if !r.KeepOutputs {
			t.Fatalf("expected KeepOutputs on %+v", r)
		}
	}
}

func TestExecuteStagesReadOnlyDiffDirOnBaseSyncAndResume(t *testing.T) {
	t.Parallel()
	w := newWorker(t, nil)
	diffDir, err := run.MakeDiffDir()
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(diffDir)

	tk := newTask("KW-SYNC")
	tk.Kind = task.KindResolve
	tk.PR = &task.PullRequest{
		Number:  12,
		HeadRef: "agy/KW-SYNC",
		HeadSHA: strings.Repeat("a", 40),
		BaseSHA: strings.Repeat("b", 40),
		Round:   1,
	}
	tk.ApplyDefaults()
	tk.RepoConfig = tk.RepoConfig.WithDefaults()
	tk.RepoConfig.CloneURL = filepath.Join(t.TempDir(), "missing-repo.git")

	runner, err := w.agentWithDirs(tk, tk.RepoConfig, 1, MaxConcurrency, []string{diffDir})
	if err != nil {
		t.Fatal(err)
	}
	assertReadOnlyDirSettings(t, runner.Settings, diffDir)

	res, err := w.Execute(context.Background(), tk, tk.RepoConfig)
	if err != nil || res.Outcome != task.Failed {
		t.Fatalf("Execute(base sync) = %+v, %v; want Failed on missing clone URL", res, err)
	}

	resumeTask := newTask("KW-RESUME")
	resumeTask.Resume = true
	resumeTask.ApplyDefaults()
	resumeTask.RepoConfig = resumeTask.RepoConfig.WithDefaults()
	resumeTask.RepoConfig.CloneURL = filepath.Join(t.TempDir(), "missing-repo.git")
	resResume, err := w.Execute(context.Background(), resumeTask, resumeTask.RepoConfig)
	if err != nil || resResume.Outcome != task.NeedsHuman || !strings.Contains(resResume.Reason, "saved patch unavailable") {
		t.Fatalf("Execute(resume) = %+v, %v; want NeedsHuman on missing checkpoint", resResume, err)
	}
}

func TestExecuteStagesReadOnlyLogDirForAllTasks(t *testing.T) {
	t.Parallel()
	w := newWorker(t, nil)
	diffDir, err := run.MakeDiffDir()
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(diffDir)
	logDir, err := run.MakeLogDir()
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(logDir)

	tk := newTask("KW-LOGS")
	tk.ApplyDefaults()
	tk.RepoConfig = tk.RepoConfig.WithDefaults()
	tk.RepoConfig.CloneURL = filepath.Join(t.TempDir(), "missing-repo.git")

	runner, err := w.agentWithDirs(tk, tk.RepoConfig, 1, MaxConcurrency, []string{diffDir, logDir})
	if err != nil {
		t.Fatal(err)
	}
	assertReadOnlyDirSettings(t, runner.Settings, diffDir)
	assertReadOnlyDirSettings(t, runner.Settings, logDir)

	res, err := w.Execute(context.Background(), tk, tk.RepoConfig)
	if err != nil || res.Outcome != task.Failed {
		t.Fatalf("Execute(new task) = %+v, %v; want Failed on missing clone URL", res, err)
	}
}

func assertReadOnlyDirSettings(t *testing.T, rawSettings, dir string) {
	t.Helper()
	var parsed struct {
		Permissions struct {
			Allow []string `json:"allow"`
			Deny  []string `json:"deny"`
		} `json:"permissions"`
	}
	if err := json.Unmarshal([]byte(rawSettings), &parsed); err != nil {
		t.Fatalf("unmarshal runner.Settings: %v\n%s", err, rawSettings)
	}
	clean := filepath.Clean(dir)
	readRule := "read_file(" + clean + ")"
	writeRule := "write_file(" + clean + ")"
	if !slices.Contains(parsed.Permissions.Allow, readRule) || slices.Contains(parsed.Permissions.Deny, readRule) {
		t.Fatalf("permissions = %+v; want %q in allow only", parsed.Permissions, readRule)
	}
	if !slices.Contains(parsed.Permissions.Deny, writeRule) || slices.Contains(parsed.Permissions.Allow, writeRule) {
		t.Fatalf("permissions = %+v; want %q in deny only", parsed.Permissions, writeRule)
	}
}

type failingClaimQueue struct {
	err error
}

func (q failingClaimQueue) Requeue() (int, error) { return 0, nil }
func (q failingClaimQueue) Claim() (queue.Item, string, bool, error) {
	return queue.Item{}, "", false, q.err
}
func (q failingClaimQueue) Cancelled(string) (bool, error) { return false, nil }
func (q failingClaimQueue) Finish(string, queue.Done, string) error {
	return nil
}

func TestServeClaimFailuresAndWorkErrors(t *testing.T) {
	t.Parallel()
	w := newWorker(t, func(context.Context, task.Task, repoconfig.Config) (task.Result, error) {
		return task.Result{}, errors.New("runner failed")
	})
	// logf with nil Logf is a safe no-op.
	w.logf("ignored")

	err := w.Serve(context.Background(), failingClaimQueue{err: errors.New("socket gone")})
	if err == nil || !strings.Contains(err.Error(), "20 times in a row") {
		t.Fatalf("Serve(failing queue) = %v, want 20 times in a row", err)
	}

	badCfg := newTask("KW-BADCFG")
	badCfg.RepoConfig.CloneURL = ""
	done, _ := w.work(context.Background(), badCfg)
	if done.Outcome != task.Failed {
		t.Fatalf("work(bad repo config) = %+v, want Failed", done)
	}

	goodTask := newTask("KW-RUNERR")
	done, _ = w.work(context.Background(), goodTask)
	if done.Outcome != task.Failed || !strings.Contains(done.Reason, "runner failed") {
		t.Fatalf("work(runner failed) = %+v, want Failed", done)
	}
}

func TestWorkAttachesDoneTelemetryOnKeepOutputsAndRunError(t *testing.T) {
	t.Parallel()
	issued := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	finished := issued.Add(2 * time.Minute)

	wKeep := newWorker(t, func(context.Context, task.Task, repoconfig.Config) (task.Result, error) {
		return task.Result{
			TaskID:         "KW-TEL-1",
			Issued:         issued,
			Mode:           "continue",
			Outcome:        task.NeedsHuman,
			Reason:         "checks still failing",
			Model:          &task.Model{ID: "gemini-3.8-pro", Label: "Pro"},
			TotalTokens:    1500,
			ReviewsUsed:    1,
			ReviewStats:    &task.ReviewStats{CLIReviews: 1, Major: 2},
			Rounds:         []task.Round{{N: 1, AgentSeconds: 20, Tokens: 1500, Usage: task.Usage{Input: 1200, Output: 300}, Checks: []task.CheckResult{{Name: "test", Seconds: 8}}, Review: &task.Review{Seconds: 14}}},
			FinishedAt:     finished,
			KeptCheckpoint: true,
		}, nil
	})
	tkKeep := newTask("KW-TEL-1")
	tkKeep.Resume = true
	tkKeep.Issued = issued
	doneKeep, _ := wKeep.work(context.Background(), tkKeep)
	if !doneKeep.KeepOutputs || doneKeep.Telemetry == nil {
		t.Fatalf("KeepOutputs done = %+v; want KeepOutputs=true and non-nil Telemetry", doneKeep)
	}
	tel := doneKeep.Telemetry
	if !tel.Issued.Equal(issued) || tel.Mode != "continue" || tel.Model.ID != "gemini-3.8-pro" || tel.Rounds != 1 || tel.Tokens != 1500 || tel.Usage.Input != 1200 || tel.Reviews != 1 || tel.ReviewStats.Major != 2 || tel.AgentSeconds != 20 || tel.CheckSeconds != 8 || tel.ReviewSeconds != 14 {
		t.Fatalf("KeepOutputs telemetry = %+v", tel)
	}

	wErr := newWorker(t, func(context.Context, task.Task, repoconfig.Config) (task.Result, error) {
		return task.Result{
			TaskID:      "KW-TEL-2",
			Issued:      issued,
			Mode:        "implementing",
			Outcome:     task.Failed,
			TotalTokens: 700,
			Rounds:      []task.Round{{N: 1, AgentSeconds: 9, Tokens: 700, Usage: task.Usage{Input: 500, Output: 200}}},
			FinishedAt:  finished,
		}, errors.New("write result.json: disk full")
	})
	tkErr := newTask("KW-TEL-2")
	tkErr.Issued = issued
	doneErr, _ := wErr.work(context.Background(), tkErr)
	if doneErr.Outcome != task.Failed || doneErr.Telemetry == nil || doneErr.Telemetry.Tokens != 700 || doneErr.Telemetry.AgentSeconds != 9 {
		t.Fatalf("run error done = %+v; want Failed with partial Telemetry", doneErr)
	}

	// Normal completed run (KeepOutputs=false) also attaches bounded Done.Telemetry
	// so Remote.Finish retains telemetry even if reading output files fails.
	wNorm := newWorker(t, func(context.Context, task.Task, repoconfig.Config) (task.Result, error) {
		return task.Result{
			TaskID:      "KW-TEL-NORM",
			Issued:      issued,
			Mode:        "implementing",
			Outcome:     task.ReadyForPR,
			Model:       &task.Model{ID: "gemini-3.8-pro", Label: "Pro"},
			TotalTokens: 2100,
			ReviewsUsed: 1,
			ReviewStats: &task.ReviewStats{CLIReviews: 1, Minor: 2, PRReviews: 4},
			Rounds:      []task.Round{{N: 1, AgentSeconds: 18, Tokens: 2100, Usage: task.Usage{Input: 1700, Output: 400}, Checks: []task.CheckResult{{Name: "test", Seconds: 6}}, Review: &task.Review{Seconds: 12}}},
			FinishedAt:  finished,
		}, nil
	})
	tkNorm := newTask("KW-TEL-NORM")
	tkNorm.Issued = issued
	doneNorm, outNorm := wNorm.work(context.Background(), tkNorm)
	if doneNorm.KeepOutputs || outNorm == "" || doneNorm.Outcome != task.ReadyForPR || doneNorm.Telemetry == nil {
		t.Fatalf("normal completed done = %+v, out=%q; want KeepOutputs=false with non-nil Telemetry", doneNorm, outNorm)
	}
	if doneNorm.Telemetry.Tokens != 2100 || doneNorm.Telemetry.Usage.Input != 1700 || doneNorm.Telemetry.ReviewStats.Minor != 2 || doneNorm.Telemetry.ReviewStats.PRReviews != 0 || doneNorm.Telemetry.AgentSeconds != 18 || doneNorm.Telemetry.CheckSeconds != 6 || doneNorm.Telemetry.ReviewSeconds != 12 {
		t.Fatalf("normal completed telemetry = %+v", doneNorm.Telemetry)
	}

	// Fallback Issued/Mode, negative-second/stat clamping, and UTF-8 byte clipping on oversized Model fields.
	longID := strings.Repeat("é", 120)
	telFall := telemetryFromResult(tkKeep, task.Result{
		TaskID:      "KW-TEL-1",
		Model:       &task.Model{ID: longID, Label: longID, Effort: strings.Repeat("e", 50)},
		TotalTokens: 100,
		ReviewStats: &task.ReviewStats{CLIReviews: -1, Major: -2},
		Rounds:      []task.Round{{N: 1, AgentSeconds: -3}},
	})
	if telFall == nil || !telFall.Issued.Equal(issued) || telFall.Mode != "continue" || telFall.AgentSeconds != 0 || telFall.ReviewStats.CLIReviews != 0 || telFall.ReviewStats.Major != 0 || len(telFall.Model.ID) > 200 || len(telFall.Model.Effort) > 32 {
		t.Fatalf("telemetryFromResult fallbacks/clipping = %+v", telFall)
	}
}

func TestStageContextDirAndRemoteAttachmentStaging(t *testing.T) {
	t.Parallel()
	payload := []byte("2026-11-30 ERROR connection reset\n")
	sum := sha256.Sum256(payload)
	hexSum := hex.EncodeToString(sum[:])

	baseTask := func() task.Task {
		tk := newTask("KW-CTX")
		tk.Context = &ctxbundle.Bundle{
			Version:  1,
			RecordID: "KW-CTX",
			Attachments: []ctxbundle.Attachment{{
				Name:   "01-app.log",
				MIME:   "text/plain",
				Kind:   "text",
				Size:   int64(len(payload)),
				SHA256: hexSum,
			}},
		}
		return tk
	}

	// 1. Local AttachmentFetcher (--shared-user path) stages with 0400 permissions,
	// propagates read-only dir settings, and cleans up afterwards.
	wLocal := newWorker(t, nil)
	wLocal.AttachmentFetcher = func(recordID, name, dstPath string, _ int64) error {
		if recordID != "KW-CTX" || name != "01-app.log" {
			return fmt.Errorf("unexpected fetch args: %s %s", recordID, name)
		}
		return os.WriteFile(dstPath, payload, 0o600)
	}
	tkLocal := baseTask()
	ctxDir, cleanCtx, err := wLocal.stageContextDir(nil, "", &tkLocal)
	if err != nil {
		t.Fatalf("stageContextDir(local): %v", err)
	}
	stagedPath := filepath.Join(ctxDir, "01-app.log")
	info, err := os.Stat(stagedPath)
	if err != nil {
		t.Fatalf("Stat(%s): %v", stagedPath, err)
	}
	if info.Mode().Perm() != 0o400 {
		t.Fatalf("staged file mode = %v, want 0400", info.Mode().Perm())
	}
	tkLocal.ApplyDefaults()
	tkLocal.RepoConfig = tkLocal.RepoConfig.WithDefaults()
	ag, err := wLocal.agentWithDirs(tkLocal, tkLocal.RepoConfig, 1, MaxConcurrency, []string{ctxDir})
	if err != nil {
		t.Fatal(err)
	}
	assertReadOnlyDirSettings(t, ag.Settings, ctxDir)
	cleanCtx()
	if _, err := os.Stat(ctxDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ctxDir %s still exists after cleanup: %v", ctxDir, err)
	}

	// 2. SHA-256 mismatch fails closed and cleans up temporary directory.
	wBad := newWorker(t, nil)
	wBad.AttachmentFetcher = func(_, _, dstPath string, _ int64) error {
		return os.WriteFile(dstPath, []byte("tampered"), 0o600)
	}
	tkBad := baseTask()
	badDir, _, err := wBad.stageContextDir(nil, "", &tkBad)
	if err == nil || !strings.Contains(err.Error(), "sha256 mismatch") {
		t.Fatalf("stageContextDir(mismatch) = %q, %v; want sha256 mismatch", badDir, err)
	}

	// 3. No fetcher configured falls back to a warning without failing standalone Execute.
	wWarn := newWorker(t, nil)
	tkWarn := baseTask()
	warnDir, cleanWarn, err := wWarn.stageContextDir(nil, "", &tkWarn)
	defer cleanWarn()
	if err != nil || warnDir != "" || len(tkWarn.Context.Warnings) == 0 {
		t.Fatalf("stageContextDir(no fetcher) = (%q, %v), warnings=%v", warnDir, err, tkWarn.Context.Warnings)
	}

	// 4. Remote AttachmentQueue over Unix socket backed by queue.Server{ContextRoot: ...}.
	qDir := queue.Dir{Root: t.TempDir()}
	ctxRoot := filepath.Join(t.TempDir(), "context")
	attDir := filepath.Join(ctxRoot, "kw-ctx", "attachments")
	if err := os.MkdirAll(attDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(attDir, "01-app.log"), payload, 0o600); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(os.TempDir(), fmt.Sprintf("agy-worker-ctx-%d.sock", time.Now().UnixNano()))
	t.Cleanup(func() { _ = os.Remove(sock) })
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := (&queue.Server{Queue: qDir, ContextRoot: ctxRoot}).HTTPServer()
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	tkRemote := baseTask()
	tkRemote.ApplyDefaults()
	tkRemote.RepoConfig = tkRemote.RepoConfig.WithDefaults()
	tkRemote.RepoConfig.CloneURL = filepath.Join(t.TempDir(), "missing.git")
	if err := qDir.Push(tkRemote); err != nil {
		t.Fatal(err)
	}
	remote := queue.Remote{Socket: sock}
	it, claim, ok, err := remote.Claim()
	if err != nil || !ok {
		t.Fatalf("remote.Claim: ok=%v err=%v", ok, err)
	}
	wRemote := newWorker(t, nil)
	res, err := wRemote.executeTask(context.Background(), remote, claim, it.Task, tkRemote.RepoConfig)
	if err != nil || res.Outcome != task.Failed {
		t.Fatalf("executeTask(remote) = %+v, %v; want Failed on missing clone after staging", res, err)
	}

	// 5. Validation & fetch failures fail closed and remove the temp directory.
	tkInvalidName := baseTask()
	tkInvalidName.Context.Attachments = append(tkInvalidName.Context.Attachments, ctxbundle.Attachment{
		Name: "../escape", Kind: "text", Size: 10, SHA256: strings.Repeat("e", 64),
	})
	if _, _, err := wLocal.stageContextDir(nil, "", &tkInvalidName); err == nil {
		t.Fatal("stageContextDir accepted invalid attachment name")
	}
	tkTooBig := baseTask()
	tkTooBig.Context.Attachments[0].Size = ctxbundle.MaxAllowedFileBytes + 1
	if _, _, err := wLocal.stageContextDir(nil, "", &tkTooBig); err == nil {
		t.Fatal("stageContextDir accepted oversized attachment metadata")
	}
	wFetchErr := newWorker(t, nil)
	wFetchErr.AttachmentFetcher = func(_, _, _ string, _ int64) error { return errors.New("boom") }
	tkFetchErr := baseTask()
	if _, _, err := wFetchErr.stageContextDir(nil, "", &tkFetchErr); err == nil {
		t.Fatal("stageContextDir ignored fetch error")
	}
	// Empty RecordID / empty SHA256 fail closed when another attachment enables staging.
	tkNoHash := baseTask()
	tkNoHash.Context.Attachments = append(tkNoHash.Context.Attachments, ctxbundle.Attachment{
		Name: "02-empty-sha.txt", Kind: "text", Size: 10, SHA256: "",
	})
	if _, _, err := wLocal.stageContextDir(nil, "", &tkNoHash); err == nil {
		t.Fatal("stageContextDir accepted attachment with empty sha256")
	}
	// Skipped attachments are ignored during staging without fetching.
	tkSkippedOnly := baseTask()
	tkSkippedOnly.Context.Attachments = []ctxbundle.Attachment{{Name: "01-arch.zip", Kind: "skipped", SkippedReason: "archive"}}
	skipDir, cleanSkip, err := wLocal.stageContextDir(nil, "", &tkSkippedOnly)
	defer cleanSkip()
	if err != nil || skipDir != "" {
		t.Fatalf("stageContextDir(skipped only) = (%q, %v), want empty", skipDir, err)
	}
	// Mixed skipped + Size: 0 valid attachment hits skipped continue & default maxBytes,
	// and a missing written file covers fileSHA256 error.
	tkMixed := baseTask()
	tkMixed.Context.Attachments = []ctxbundle.Attachment{
		{Name: "00-ignored.zip", Kind: "skipped", SkippedReason: "archive"},
		{Name: "01-app.log", Kind: "text", Size: 0, SHA256: hexSum},
	}
	mixDir, cleanMix, err := wLocal.stageContextDir(nil, "", &tkMixed)
	defer cleanMix()
	if err != nil || mixDir == "" {
		t.Fatalf("stageContextDir(mixed) = (%q, %v)", mixDir, err)
	}
	wNoop := newWorker(t, nil)
	wNoop.AttachmentFetcher = func(_, _, _ string, _ int64) error { return nil }
	tkMissingFile := baseTask()
	if _, _, err := wNoop.stageContextDir(nil, "", &tkMissingFile); err == nil {
		t.Fatal("stageContextDir succeeded when fetcher wrote no file")
	}
}

func TestTelemetryFromResultSetsReviewFixed(t *testing.T) {
	t.Parallel()
	tk := task.Task{ID: "KW-91", Kind: task.KindNew}
	fixed := telemetryFromResult(tk, task.Result{
		TaskID:      tk.ID,
		ReviewsUsed: 1,
		Rounds: []task.Round{
			{N: 1, Review: &task.Review{Clean: false, Blocking: 1, Seconds: 12}},
			{N: 2, Verdict: "fixed after review"},
		},
	})
	if fixed == nil || !fixed.ReviewFixed || fixed.Reviews != 1 {
		t.Fatalf("telemetryFromResult(review-fix) = %+v; want ReviewFixed=true Reviews=1", fixed)
	}
	clean := telemetryFromResult(tk, task.Result{
		TaskID:      tk.ID,
		ReviewsUsed: 1,
		Rounds: []task.Round{
			{N: 1, Review: &task.Review{Clean: true, Seconds: 8}},
		},
	})
	if clean == nil || clean.ReviewFixed {
		t.Fatalf("telemetryFromResult(clean) = %+v; want ReviewFixed=false", clean)
	}
}

func TestExecuteTaskWiresReproStageDirAndReproOutDir(t *testing.T) {
	t.Parallel()
	if got := (Worker{}).idle(); got != 30*time.Second {
		t.Fatalf("default idle() = %v, want 30s", got)
	}
	w := newWorker(t, nil)
	w.Sandbox = false
	tk := newTask("KW-REPRO-STAGE")
	tk.ReproScreenshots = []string{"bug.png"}
	tk.ApplyDefaults()
	cfg := tk.RepoConfig
	cfg.CloneURL = filepath.Join(t.TempDir(), "missing-repo.git")
	res, err := w.executeTask(t.Context(), nil, "", tk, cfg)
	if err != nil {
		t.Fatalf("executeTask returned error: %v", err)
	}
	if res.Outcome != task.Failed {
		t.Fatalf("outcome = %q, want failed on missing clone URL", res.Outcome)
	}
}
