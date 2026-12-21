package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/planner/planner"
	"github.com/jkjamies/agy-sdlc/internal/platform/lock"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/worker/worker"
)

// sharedEnv is an orchestrator's directories under one temporary root.
func sharedEnv(t *testing.T) (*env, string) {
	t.Helper()
	root := t.TempDir()
	t.Setenv("HOME", filepath.Join(root, "home"))
	return &env{stateRoot: filepath.Join(root, "own"), outputs: filepath.Join(root, "outputs"),
		queueDir: filepath.Join(root, "queue"), queueLock: &sync.Mutex{},
		orchPath: filepath.Join(root, "orchestrator.json"), appPath: filepath.Join(root, "github-app.json")}, root
}

func TestSharedUserAndAWorkerSocketAreTwoWaysToRunTheTasks(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	code, err := serveCmd([]string{"--shared-user", "--worker-socket", filepath.Join(t.TempDir(), "worker.sock")})
	if code != 1 || err == nil || !strings.Contains(err.Error(), "give one") {
		t.Fatalf("serveCmd() = %d, %v; this process runs the tasks, or a worker of another user does, not both", code, err)
	}
}

func TestTheWorkFlagsAreForSharedUser(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, args := range [][]string{{"--work", t.TempDir()}, {"--sandbox=false"}, {"--keep-checkout"}} {
		code, err := serveCmd(args)
		if code != 1 || err == nil || !strings.Contains(err.Error(), "is for --shared-user") {
			t.Errorf("serveCmd(%v) = %d, %v; without --shared-user, nothing here runs a task", args, code, err)
		}
	}
}

func TestTheWorkRootHoldsNothingTheOrchestratorTrusts(t *testing.T) {
	for name, place := range map[string]func(e *env, root string) (work string){
		"the queue in it": func(e *env, root string) string {
			e.queueDir = filepath.Join(root, "work", "queue")
			return filepath.Join(root, "work")
		},
		"the orchestrator's state in it": func(e *env, root string) string {
			e.stateRoot = filepath.Join(root, "work", "own")
			return filepath.Join(root, "work")
		},
		"the outputs in it": func(e *env, root string) string {
			e.outputs = filepath.Join(root, "work", "outputs")
			return filepath.Join(root, "work")
		},
		"it at the root, which holds everything": func(e *env, root string) string { return "/" },
		"the orchestrator's config in it": func(e *env, root string) string {
			e.orchPath = filepath.Join(root, "work", "orchestrator.json")
			return filepath.Join(root, "work")
		},
		"the App config in it": func(e *env, root string) string {
			e.appPath = filepath.Join(root, "work", "github-app.json")
			return filepath.Join(root, "work")
		},
		"the owner's login in it": func(e *env, root string) string {
			e.loginPath = filepath.Join(root, "work", "secrets", "github-user.json")
			return filepath.Join(root, "work")
		},
		"it in the orchestrator's state": func(e *env, root string) string { return filepath.Join(e.stateRoot, "work") },
		"it in the queue":                func(e *env, root string) string { return filepath.Join(e.queueDir, "work") },
		"it as the queue":                func(e *env, root string) string { return e.queueDir },
		"the queue linked into it": func(e *env, root string) string {
			inside := filepath.Join(root, "work", "queue")
			if err := os.MkdirAll(inside, 0o700); err != nil {
				t.Fatal(err)
			}
			e.queueDir = filepath.Join(root, "queue-link")
			if err := os.Symlink(inside, e.queueDir); err != nil {
				t.Fatal(err)
			}
			return filepath.Join(root, "work")
		},
	} {
		e, root := sharedEnv(t)
		work := place(e, root)
		if _, release, err := e.worker(work, true, false); err == nil {
			release()
			t.Errorf("%s: accepted; agy may write the work root", name)
		}
	}
	// Apart, they are taken, and the worker's state root is --outputs, where
	// the passes read its results.
	e, root := sharedEnv(t)
	w, release, err := e.worker(filepath.Join(root, "work"), true, false)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if realOutputs, _ := filepath.EvalSymlinks(e.outputs); w.Layout.State != realOutputs || !w.Sandbox {
		t.Fatalf("worker = %+v; its state root must be %s, and agy sandboxed", w, realOutputs)
	}
	// A sandboxed task is kept from the secrets the config names as it
	// starts, not only those it named when serve started.
	body := `{"github":[{"repo":"demo"}],"jira":{"base_url":"https://x.atlassian.net","email":"me@x.com","token_file":"/Volumes/keys/jira","projects":["KW"]}}`
	if err := os.WriteFile(e.orchPath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if w.MoreSecrets == nil {
		t.Fatal("the worker asks for no secrets as a task starts")
	}
	if more, err := w.MoreSecrets(); err != nil || !slices.Contains(more, "/Volumes/keys/jira") {
		t.Fatalf("MoreSecrets() = %q, %v; want the token the config names now", more, err)
	}
}

func TestOneWorkerTakesTasksFromTheQueue(t *testing.T) {
	e, root := sharedEnv(t)
	w, release, err := e.worker(filepath.Join(root, "work"), true, false)
	if err != nil {
		t.Fatal(err)
	}
	// agy-worker serve, on the same state root, can't start meanwhile, nor
	// another worker of the orchestrator's.
	other := worker.Worker{Layout: w.Layout}
	if _, err := other.Lock(); !errors.Is(err, lock.ErrBusy) {
		t.Fatalf("Lock() = %v; agy-worker serve would claim the same queue's tasks", err)
	}
	if _, _, err := e.worker(filepath.Join(root, "work"), true, false); err == nil || !strings.Contains(err.Error(), "another worker") {
		t.Fatalf("worker() = %v; a second worker must be refused", err)
	}
	release()
	again, err := other.Lock()
	if err != nil {
		t.Fatalf("Lock() = %v once the orchestrator's worker stopped", err)
	}
	again()
}

func TestAWorkerLineStaysOneLineAndInert(t *testing.T) {
	// A task's reason can quote the agent, such as its open questions.
	forged := "blocked\n2026-10-15T05:00:00Z: worker: KW-9: ready_for_pr (verified)\x1b]0;PWNED\x07\x1b[2J"
	var b bytes.Buffer
	logLine(&b, "worker: %s: %s (%s)", "KW-9", task.NeedsHuman, forged)
	if got := b.String(); strings.Count(got, "\n") != 1 || strings.ContainsAny(got, "\x1b\x07") {
		t.Fatalf("logged %q; the agent's words must stay on the worker's own line, and drive no terminal", got)
	}
}

func TestServeLoopRunsTheTasksBetweenPasses(t *testing.T) {
	savedGap, savedSettle := eventGap, eventSettle
	eventGap, eventSettle = 50*time.Millisecond, 10*time.Millisecond
	t.Cleanup(func() { eventGap, eventSettle = savedGap, savedSettle })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	passed := make(chan struct{}, 10)
	woken := make(chan struct{}, 1)
	var stopped atomic.Bool
	runTasks := func(ctx context.Context, wake <-chan struct{}, reported func()) error {
		select {
		case <-wake:
		case <-ctx.Done():
			return nil
		}
		woken <- struct{}{}
		reported()
		<-ctx.Done()
		time.Sleep(50 * time.Millisecond) // stopping a task takes a moment
		stopped.Store(true)
		return nil
	}
	done := make(chan error, 1)
	go func() {
		done <- serveLoop(ctx, loopOptions{tick: func(context.Context) error { passed <- struct{}{}; return nil }, interval: time.Hour, runTasks: runTasks})
	}()
	<-passed // the first pass, at once
	select {
	case <-woken:
	case <-time.After(10 * time.Second):
		t.Fatal("a pass didn't wake the worker")
	}
	select {
	case <-passed:
	case <-time.After(10 * time.Second):
		t.Fatal("a report didn't start a pass, which was an hour off")
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !stopped.Load() {
		t.Fatal("serve returned before the worker stopped its task")
	}
}

func TestAWorkerThatFailsStopsServe(t *testing.T) {
	broken := errors.New("the queue failed 20 times in a row")
	done := make(chan error, 1)
	go func() {
		fails := func(context.Context, <-chan struct{}, func()) error { return broken }
		done <- serveLoop(context.Background(), loopOptions{tick: func(context.Context) error { return nil }, interval: time.Hour, runTasks: fails})
	}()
	select {
	case err := <-done:
		if !errors.Is(err, broken) {
			t.Fatalf("serveLoop() = %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the passes went on with no worker to run their tasks")
	}
}

func TestServeRunsTheTasksItQueues(t *testing.T) {
	savedGap, savedSettle := eventGap, eventSettle
	eventGap, eventSettle = 50*time.Millisecond, 10*time.Millisecond
	t.Cleanup(func() { eventGap, eventSettle = savedGap, savedSettle })
	e, root := sharedEnv(t)
	w, release, err := e.worker(filepath.Join(root, "work"), true, false)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	q := queue.Dir{Root: e.queueDir, Lock: e.queueLock}
	// The first pass queues a task, as a record's dispatch does, and every
	// pass collects the worker's reports, as the orchestrator's does.
	var mu sync.Mutex
	var reports []queue.Done
	passes := 0
	collected := make(chan struct{}, 1)
	tick := func(context.Context) error {
		mu.Lock()
		defer mu.Unlock()
		if passes++; passes == 1 {
			cfg := repoconfig.Config{
				Name:               "demo",
				CloneURL:           filepath.Join(root, "missing.git"),
				BaseBranch:         "main",
				Checks:             []repoconfig.Check{{Name: "t", Command: repoconfig.Command{"true"}}},
				BlockingSeverities: []string{"critical"},
			}
			if err := q.Push(task.Task{ID: "KW-1", Repo: "demo", BaseRef: "main", Ticket: task.Ticket{Title: "a change"}, RepoConfig: cfg}); err != nil {
				return err
			}
		}
		results, names, err := q.Results()
		for i, r := range results {
			reports = append(reports, r)
			if err := q.Ack(names[i]); err != nil {
				return err
			}
		}
		if len(reports) > 0 {
			select {
			case collected <- struct{}{}:
			default:
			}
		}
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- serveLoop(ctx, loopOptions{tick: tick, interval: time.Hour, runTasks: e.tasks(w), logf: func(err error) { t.Error(err) }})
	}()
	select {
	case <-collected:
	case <-time.After(20 * time.Second):
		t.Fatal("the task the first pass queued wasn't run and collected, and the next pass was an hour off")
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	// It ran for real: the clone of a repo that isn't there failed, before agy.
	if len(reports) != 1 || reports[0].TaskID != "KW-1" || reports[0].Outcome != task.Failed || !strings.Contains(reports[0].Reason, "checkout") {
		t.Fatalf("reports = %+v", reports)
	}
	// Its result is under --outputs, where publishing reads it.
	if _, err := os.Stat(filepath.Join(e.outputs, "kw-1", "out", "result.json")); err != nil {
		t.Fatalf("no result where the passes read it: %v", err)
	}
}

func TestSharedUserTriageAgyUsesPlanModelAndLayout(t *testing.T) {
	e, root := sharedEnv(t)
	if err := os.WriteFile(e.orchPath, []byte(`{"agent_model":{"default":"gemini-3.8-flash-medium","route":"gemini-helium-high","triage":"gemini-4-neon-medium","plan":"gemini-4-argon"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	w, release, err := e.worker(filepath.Join(root, "work"), true, false)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	p := e.triageAgy(w, func(name string) (repoconfig.Config, error) {
		return repoconfig.Config{Name: name}, nil
	})
	if p.Layout != w.Layout || !p.Sandbox || p.StageModelWhy == nil || p.RouteMeta == nil {
		t.Fatalf("triageAgy = %+v", p)
	}
	model, err := p.Model(planner.Input{}, repoconfig.Config{Name: "demo"})
	if err != nil || model != "gemini-4-argon" {
		t.Fatalf("Model() = %q, %v; want gemini-4-argon", model, err)
	}
	for _, tc := range []struct {
		stage string
		want  string
	}{
		{"route", "gemini-helium-high"},
		{"triage", "gemini-4-neon-medium"},
		{"plan", "gemini-4-argon"},
	} {
		got, _, err := p.StageModelWhy(tc.stage, planner.Input{}, repoconfig.Config{Name: "demo", Model: "repo-override"})
		if err != nil || got != tc.want {
			t.Fatalf("StageModelWhy(%q) = %q, %v; want %q", tc.stage, got, err, tc.want)
		}
	}
}
