package worker

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/lock"
	"github.com/jkjamies/agy-sdlc/internal/queue"
	"github.com/jkjamies/agy-sdlc/internal/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/run"
	"github.com/jkjamies/agy-sdlc/internal/task"
)

// newWorker is a worker over temporary roots, with one repo config, demo,
// whose tasks run is called for instead of agy and CodeRabbit.
func newWorker(t *testing.T, runTask func(context.Context, task.Task, repoconfig.Config) (task.Result, error)) Worker {
	t.Helper()
	root := t.TempDir()
	layout, err := run.NewLayout(filepath.Join(root, "work"), filepath.Join(root, "state"))
	if err != nil {
		t.Fatal(err)
	}
	configs := filepath.Join(root, "repos")
	if err := os.MkdirAll(configs, 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := `{"name":"demo","clone_url":"git@github.com:o/demo.git","base_branch":"main",` +
		`"checks":[{"name":"t","command":["true"]}],"blocking_severities":["critical"]}`
	if err := os.WriteFile(filepath.Join(configs, "demo.json"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	return Worker{Configs: configs, Layout: layout, Idle: time.Millisecond, runTask: runTask}
}

func newTask(id string) task.Task {
	return task.Task{ID: id, Repo: "demo", BaseRef: "main", Ticket: task.Ticket{Title: "a change"}}
}

func ready(_ context.Context, t task.Task, _ repoconfig.Config) (task.Result, error) {
	return task.Result{TaskID: t.ID, Outcome: task.ReadyForPR, Reason: "verified"}, nil
}

func TestServeRunsEachTaskInTurnAndReportsIt(t *testing.T) {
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
	if got := (Worker{}).finishWait(); got != defaultFinishWait {
		t.Errorf("Worker{}.finishWait() = %v; want %v", got, defaultFinishWait)
	}
	if got := (Worker{FinishWait: time.Second}).finishWait(); got != time.Second {
		t.Errorf("finishWait() = %v; want the worker's own 1s", got)
	}
}

func TestStartingClearsTheCheckoutsCrashedRunsLeft(t *testing.T) {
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
	// A crashed run's: its task's state is in the state root.
	crashed := mk(w.Layout.Work, "kw-1")
	mk(w.Layout.State, "kw-1")
	// Not the worker's: no state of its own, a name no task has, a link.
	stranger, odd := mk(w.Layout.Work, "kw-2"), mk(w.Layout.Work, "Not A Task")
	mk(w.Layout.State, "Not A Task")
	elsewhere := t.TempDir()
	mk(w.Layout.State, "kw-3")
	if err := os.Symlink(elsewhere, filepath.Join(w.Layout.Work, "kw-3")); err != nil {
		t.Fatal(err)
	}
	if err := w.Serve(context.Background(), Local{queue.Dir{Root: t.TempDir()}}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(crashed); !os.IsNotExist(err) {
		t.Error("the crashed run's checkout is still there")
	}
	for _, p := range []string{stranger, odd, elsewhere, filepath.Join(w.Layout.Work, "kw-3")} {
		if _, err := os.Lstat(p); err != nil {
			t.Errorf("%s was cleared: %v", p, err)
		}
	}
	// Checkouts kept for debugging stay.
	kept := mk(w.Layout.Work, "kw-4")
	mk(w.Layout.State, "kw-4")
	w.Layout.KeepCheckout = true
	if err := w.Serve(context.Background(), Local{queue.Dir{Root: t.TempDir()}}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(kept); err != nil {
		t.Error("a checkout kept for debugging was cleared")
	}
}
