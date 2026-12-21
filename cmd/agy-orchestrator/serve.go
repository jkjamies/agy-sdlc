package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/hydrator/hydrator"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/doctor"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/intake"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/launchd"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/orchestrator"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/page"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/planner/planner"
	"github.com/jkjamies/agy-sdlc/internal/platform/app"
	"github.com/jkjamies/agy-sdlc/internal/platform/githubauth"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/worker/worker"
)

func tickCmd(args []string) (int, error) {
	fs, e := newFlags("tick")
	if err := fs.Parse(args); err != nil {
		return 1, err
	}
	if since, paused, err := (queue.Dir{Root: e.queueDir}).Paused(); err != nil {
		return 1, err
	} else if paused {
		fmt.Printf("Paused since %s, so no pass runs; agy-orchestrator resume lifts the pause.\n", since.Local().Format("2006-01-02 15:04"))
		return 0, nil
	}
	o, release, err := e.build()
	if err != nil {
		return 1, err
	}
	defer release()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := o.Tick(ctx); err != nil {
		return 1, err
	}
	return 0, nil
}

// serveOptions are serve's own flags, which start passes on to it.
type serveOptions struct {
	every               *time.Duration
	workerSocket, group *string
	shared              *bool
	workRoot            *string
	sandbox, keep       *bool
	concurrency         *int
	page                *string
}

// serveFlags are serve's flags: every command's, and its own.
func serveFlags(name string) (*flag.FlagSet, *env, *serveOptions) {
	home, _ := os.UserHomeDir()
	fs, e := newFlags(name)
	return fs, e, &serveOptions{
		every:        fs.Duration("every", 0, "the time between passes; the config's every by default"),
		workerSocket: fs.String("worker-socket", "", "serve the queue here to a worker that runs as another user, in --group; the queue stays this user's own"),
		group:        fs.String("group", "", "the group the worker on --worker-socket runs in"),
		shared:       fs.Bool("shared-user", false, "run the tasks in this process too, as this user, though it holds the owner's GitHub login; for a single-user machine"),
		workRoot:     fs.String("work", filepath.Join(home, layout.HomeDirName, "work"), "with --shared-user: the checkouts; agy may write here and nowhere else"),
		sandbox:      fs.Bool("sandbox", true, "with --shared-user: run agy with --sandbox"),
		keep:         fs.Bool("keep-checkout", false, "with --shared-user: leave each task's checkout in place after its run, for debugging"),
		concurrency:  fs.Int("concurrency", 0, fmt.Sprintf("how many model calls (and tasks with --shared-user) to run at once (1..%d); the config's max_concurrent by default", worker.MaxConcurrency)),
		page:         fs.String("page", "", "serve the page on this loopback address, such as "+defaultPage+"; its link is written to page.url in --state, and agy-orchestrator page opens it"),
	}
}

// check refuses flags serve won't take, so start never installs a job that
// fails at every start.
func (so *serveOptions) check(fs *flag.FlagSet) error {
	if *so.page != "" {
		if err := loopback(*so.page); err != nil {
			return err
		}
	}
	if *so.shared && *so.workerSocket != "" {
		return errors.New("--shared-user runs the tasks in this process, and --worker-socket serves them to a worker that runs as another user; give one")
	}
	for _, name := range []string{"work", "sandbox", "keep-checkout"} {
		if !*so.shared && flagSet(fs, name) {
			return fmt.Errorf("--%s is for --shared-user, when this process runs the tasks", name)
		}
	}
	if flagSet(fs, "concurrency") && (*so.concurrency < 1 || *so.concurrency > worker.MaxConcurrency) {
		return fmt.Errorf("--concurrency %d isn't between 1 and %d", *so.concurrency, worker.MaxConcurrency)
	}
	if *so.workerSocket != "" && *so.group == "" {
		return errors.New("--worker-socket needs --group, the group the worker's user and this one share")
	}
	if *so.every != 0 && *so.every < minEvery {
		return fmt.Errorf("--every %s is under %s: each pass calls GitHub, Jira and the models", *so.every, minEvery)
	}
	return nil
}

func serveCmd(args []string) (int, error) {
	fs, e, so := serveFlags("serve")
	if err := fs.Parse(args); err != nil {
		return 1, err
	}
	if err := so.check(fs); err != nil {
		return 1, err
	}
	every, workerSocket, group, shared, workRoot, sandbox, keep, pageAddr := so.every, so.workerSocket, so.group, so.shared, so.workRoot, so.sandbox, so.keep, so.page
	if *workerSocket != "" || *shared {
		e.queueLock = &sync.Mutex{}
	}
	o, release, err := e.build()
	if err != nil {
		return 1, err
	}
	defer release()
	c, err := loadConfig(e.orchPath)
	if err != nil {
		return 1, err
	}
	dirs, err := e.dirs()
	if err != nil {
		return 1, err
	}
	concurrency := c.MaxConcurrent
	if flagSet(fs, "concurrency") {
		concurrency = *so.concurrency
	}
	interval := *every
	if interval == 0 {
		interval, _ = time.ParseDuration(c.Every)
	}
	if interval < minEvery {
		return 1, fmt.Errorf("--every %s is under %s: each pass calls GitHub, Jira and the models", interval, minEvery)
	}
	if *workerSocket != "" {
		stopWorker, err := e.serveWorker(*workerSocket, *group)
		if err != nil {
			return 1, err
		}
		defer stopWorker()
	}
	var runTasks func(ctx context.Context, wake <-chan struct{}, reported func()) error
	if *shared {
		w, releaseWorker, err := e.worker(*workRoot, *sandbox, *keep)
		if err != nil {
			return 1, err
		}
		defer releaseWorker()
		w.Concurrency = concurrency
		fmt.Fprintf(os.Stderr, "agy-orchestrator: warning: this process runs the tasks too, so the checks can read %s, a GitHub credential of the owner's (--shared-user)\n", e.credential())
		// A repo whose checks are sandboxed keeps them from these too, and
		// from those the config names when each task starts.
		w.Secrets = append(w.Secrets, c.secretFiles()...)
		runTasks = e.tasks(w)
		p := e.triageAgy(w, o.Repos)
		ctxStore := hydrator.Store{Root: filepath.Join(dirs.Own, "context")}
		catPath := hydrator.MCPCatalogPath(dirs.Own)
		plansDir := filepath.Join(dirs.Outputs.State, layout.PlansDir)
		table := store.Dir{Root: filepath.Join(dirs.Own, layout.TableDir)}
		uh := newUnifiedHydrator(unifiedHydratorOptions{
			orchPath:       e.orchPath,
			baseConfig:     c,
			ctxStore:       ctxStore,
			sourcesFn:      o.Sources,
			ghAPIFor:       e.githubAPIForRepo,
			localBlob:      localBlobLookup(e.repoConfigs, dirs.Outputs.State),
			loadDiscussion: loadDiscussionFromTable(table),
			loadTriage:     loadTriageFromTable(table),
			catalogPath:    catPath,
			plansDir:       plansDir,
			stateRoot:      dirs.Outputs.State,
			workRoot:       w.Layout.Work,
			ownRoot:        dirs.Own,
			chooseModel:    e.agentModel,
			sandbox:        *sandbox,
		})
		p.Hydrate = uh.checkoutFunc()
		o.Triager, o.Planner = p, p
		o.Hydrate = uh.fallbackFunc()
	} else if *workerSocket == "" {
		fmt.Fprintf(os.Stderr, "agy-orchestrator: warning: %s\n", noTasksHere("serve"))
	}
	q := queue.Dir{Root: e.queueDir, Lock: e.queueLock}
	o.RetryBackoff = []time.Duration{30 * time.Second, 2 * time.Minute}
	o.Pool = orchestrator.NewModelPool(concurrency)
	o.Paused = func() bool {
		_, paused, err := q.Paused()
		return err != nil || paused
	}
	u := &untaken{fix: untakenFix(*shared, *workerSocket != "", againCmd(runtime.GOOS))}
	status := &passStatus{p: page.Passes{Every: interval, Tasks: *shared}, untaken: u}
	var bg sync.WaitGroup
	defer bg.Wait()
	signals, stop := signal.NotifyContext(context.Background(), worker.StopSignals()...)
	defer stop()
	ctx, end := context.WithCancelCause(signals)
	defer end(nil)
	// The page's actions and the CLI's requests run between passes.
	between := make(chan func() bool, 16)
	requests, err := requestsDir(dirs.Own)
	if err != nil {
		return 1, err
	}
	bg.Go(func() {
		serveRequests(ctx, requests, requestPoll, act(o, q, between, ctx.Done(), requestActWait))
	})
	bg.Go(func() {
		watchUntaken(ctx, q, u, liveNotifier(e.orchPath, c))
	})
	if *pageAddr != "" {
		home, _ := os.UserHomeDir()
		s := &setup{
			e:        e,
			work:     *workRoot,
			settings: doctor.AgySettings(home),
			notifier: c.notifier(),
			runSchedule: func(ctx context.Context, id string) (string, error) {
				return act(o, q, between, ctx.Done(), actionWait)(ctx, page.Action{Kind: page.ActionScheduleRun, ID: id})
			},
		}
		context.AfterFunc(ctx, s.Close)
		// Under launchd, which starts it again, the page can restart it.
		// It can always stop it.
		if os.Getenv("XPC_SERVICE_NAME") == jobLabel {
			s.restart = func() { end(errRestart) }
			s.job = launchd.Path(home, jobLabel)
		}
		s.stop = func() { end(errStop) }
		stopPage, err := e.startPage(*pageAddr, o, q, status, between, ctx.Done(), s.page())
		if err != nil {
			return 1, err
		}
		defer stopPage()
		fmt.Fprintln(os.Stderr, "the page is up; agy-orchestrator page opens it")
	}
	bg.Go(func() {
		syncCtx, cancel := context.WithTimeout(ctx, syncWait)
		if err := e.syncRepos(syncCtx); err != nil && ctx.Err() == nil && !errors.Is(err, githubauth.ErrLoginNeeded) {
			logLine(os.Stderr, "repo sync: %v", err)
		}
		cancel()
		if err := e.syncJiraProjects(ctx); err != nil && ctx.Err() == nil {
			logLine(os.Stderr, "jira project sync: %v", err)
		}
	})
	err = serveLoop(ctx, loopOptions{
		tick:     status.pass(q, o.Tick),
		interval: interval,
		hooks:    c.Webhooks,
		runTasks: runTasks,
		pool:     o.Pool,
		between:  between,
		listening: func(addr string) {
			fmt.Fprintf(os.Stderr, "listening for webhooks on %s\n", addr)
		},
		logf: func(err error) {
			// One record's trouble doesn't stop the others; it is retried next pass.
			fmt.Fprintf(os.Stderr, "%s: %s\n", time.Now().Format(time.RFC3339), printableLines(err.Error()))
		},
	})
	code, err := ended(err, context.Cause(ctx))
	end(nil)
	return code, err
}

// ended is serve's exit code, from what its loop returned and why it was
// told to end.
func ended(err, cause error) (int, error) {
	switch {
	case errors.Is(cause, errStop):
		// Whatever failed as it stopped, the owner asked it to: any code
		// but 0 would have launchd start it again.
		if err != nil {
			logLine(os.Stderr, "%v", err)
		}
		fmt.Fprintln(os.Stderr, "stopped, at the page's word")
		return 0, nil
	case err != nil:
		return 1, err
	case errors.Is(cause, errRestart):
		fmt.Fprintln(os.Stderr, "restarting, at the page's word")
		return restartCode, nil
	}
	return 0, nil
}

// errRestart ends serve for launchd to start it again, which an exit code
// other than 0 has it do.
var errRestart = errors.New("restart")

// errStop ends serve with exit code 0, which launchd doesn't start again.
var errStop = errors.New("stop")

// restartCode is serve's exit code for a restart: EX_TEMPFAIL.
const restartCode = 75

// loopOptions are what serveLoop runs, and how.
type loopOptions struct {
	// tick is a pass, run every interval.
	tick     func(context.Context) error
	interval time.Duration
	// hooks, when set, start a pass sooner on a signed event; listening,
	// if set, hears where they are taken.
	hooks     *webhooks
	listening func(addr string)
	// runTasks, the worker's loop, runs the tasks too, in this process,
	// when it is set.
	runTasks func(ctx context.Context, wake <-chan struct{}, reported func()) error
	// pool, when set, is woken when background model work finishes and closed
	// before serveLoop returns.
	pool *orchestrator.ModelPool
	// between brings the page's actions.
	between <-chan func() bool
	// logf hears what a pass fails with; nothing does when it isn't set.
	logf func(error)
}

// serveLoop runs passes until ctx is done: every interval, and sooner on a
// signed event when the config has webhooks.
//
// With runTasks, the worker's loop, it runs the tasks too, in this process.
// Each pass wakes the worker, which may have a task to take, and each report
// the worker hands in starts a pass sooner, to collect it. The two stop
// together: a worker that fails stops the passes, and once the passes stop,
// serveLoop waits for the worker to stop its task, which goes back to the
// queue to start over.
//
// What between brings, the page's actions, runs between passes, never
// during one; each says whether a pass should start sooner.
func serveLoop(ctx context.Context, o loopOptions) error {
	tick, interval, runTasks, between, logf := o.tick, o.interval, o.runTasks, o.between, o.logf
	if logf == nil {
		logf = func(error) {}
	}
	trigger := make(chan struct{}, 1)
	soon := func() {
		select {
		case trigger <- struct{}{}:
		default: // a pass is already due
		}
	}
	if o.pool != nil {
		o.pool.SetWake(soon)
		defer o.pool.Close()
	}
	if o.hooks != nil {
		addr, stopIntake, err := startIntake(o.hooks, soon)
		if err != nil {
			return err
		}
		defer stopIntake()
		if o.listening != nil {
			o.listening(addr)
		}
	}
	if runTasks == nil {
		passes(ctx, tick, interval, eventGap, eventSettle, trigger, between, logf)
		return nil
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	wake := make(chan struct{}, 1)
	worked := make(chan error, 1)
	go func() {
		err := runTasks(ctx, wake, soon)
		cancel()
		worked <- err
	}()
	passes(ctx, func(ctx context.Context) error {
		err := tick(ctx)
		select {
		case wake <- struct{}{}:
		default: // the worker is busy, or already woken
		}
		return err
	}, interval, eventGap, eventSettle, trigger, between, logf)
	cancel()
	if o.pool != nil {
		o.pool.Close()
	}
	if err := <-worked; err != nil {
		return fmt.Errorf("running the tasks: %w", err)
	}
	return nil
}

// eventGap and eventSettle shape the passes events start. A pass waits
// eventSettle first: Jira's search catches up with a change a few seconds
// after the event, and a burst, such as a review's comments, arrives within
// seconds. And it starts no sooner than eventGap after the last pass, the
// shortest interval polling allows. Tests shorten both.
var (
	eventGap    = minEvery
	eventSettle = 5 * time.Second
)

// passes runs a pass every interval, and sooner when trigger fires, until
// ctx is done. A pass an event starts waits settle first, and starts no
// sooner than gap after the last, so events can't run passes closer
// together than polling at its shortest interval; events that arrive while
// it waits are covered by it.
//
// Between passes it runs what between brings, as it comes: an action that
// asks for a pass sooner counts as an event. A pass running holds them
// until it ends, so no action changes a record a pass is changing.
func passes(ctx context.Context, tick func(context.Context) error, interval, gap, settle time.Duration, trigger <-chan struct{}, between <-chan func() bool, logf func(error)) {
	for ctx.Err() == nil {
		started := time.Now()
		if err := tick(ctx); err != nil {
			logf(err)
		}
		sooner, ok := rest(ctx, interval, trigger, between)
		if !ok {
			return
		}
		if !sooner {
			continue
		}
		if _, ok := rest(ctx, max(settle, gap-time.Since(started)), nil, between); !ok {
			return
		}
		select {
		case <-trigger: // covered by the pass about to run
		default:
		}
	}
}

// rest waits d, running what between brings meanwhile, and stops early when
// trigger fires or an action asks for a pass sooner, which sooner reports.
// ok is false once ctx is done. A nil trigger never fires, and an action's
// asking is then taken as covered by the pass to come.
func rest(ctx context.Context, d time.Duration, trigger <-chan struct{}, between <-chan func() bool) (sooner, ok bool) {
	timer := time.NewTimer(d)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return false, false
		case <-timer.C:
			return false, true
		case <-trigger:
			return true, true
		case f := <-between:
			if f() && trigger != nil {
				return true, true
			}
		}
	}
}

// minSecret is the shortest webhook secret taken. The answer to an event
// says whether its signature was good, so a short secret could be guessed.
const minSecret = 32

// startIntake listens for webhooks. It returns the address it listens on,
// and how to stop.
func startIntake(w *webhooks, trigger func()) (string, func(), error) {
	h := &intake.Handler{Trigger: trigger}
	for _, s := range []struct {
		file string
		dst  *[]byte
	}{{w.GitHubSecretFile, &h.GitHubSecret}, {w.JiraSecretFile, &h.JiraSecret}} {
		if s.file == "" {
			continue
		}
		secret, err := readSecret(app.ExpandHome(s.file))
		if err != nil {
			return "", nil, fmt.Errorf("webhooks: %w", err)
		}
		if len(secret) < minSecret {
			return "", nil, fmt.Errorf("webhooks: the secret in %s is shorter than %d characters; make one with: openssl rand -hex 32", s.file, minSecret)
		}
		*s.dst = []byte(secret)
	}
	ln, err := net.Listen("tcp", w.Listen)
	if err != nil {
		return "", nil, fmt.Errorf("webhooks: %w", err)
	}
	srv := intakeServer(h)
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			fmt.Fprintf(os.Stderr, "webhooks: %v\n", err)
		}
	}()
	return ln.Addr().String(), func() {
		// Events in flight get a second; a slow client gets no more.
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if srv.Shutdown(ctx) != nil {
			_ = srv.Close()
		}
	}, nil
}

// intakeServer bounds every connection, so a slow or silent client holds
// nothing for long.
func intakeServer(h http.Handler) *http.Server {
	return &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    64 << 10,
	}
}

// serveWorker serves the queue to a worker that runs as another user, over
// a socket only their shared group may use. The queue and --outputs, where
// the files its reports bring are kept, must then be this user's alone:
// the worker reaches nothing of the orchestrator's but the socket.
func (e *env) serveWorker(path, group string) (func(), error) {
	dirs, err := e.dirs()
	if err != nil {
		return nil, err
	}
	for name, dir := range map[string]string{"--outputs": dirs.Outputs.State, "--queue": e.queueDir} {
		if err := private(dir); err != nil {
			return nil, fmt.Errorf("%s %s, when the worker runs as another user: %w", name, dir, err)
		}
	}
	ln, err := queue.ListenUnix(path, group)
	if err != nil {
		return nil, fmt.Errorf("--worker-socket: %w", err)
	}
	q := queue.Dir{Root: e.queueDir, Lock: e.queueLock}
	srv := (&queue.Server{
		Queue:         q,
		Outputs:       dirs.Outputs.State,
		ContextRoot:   filepath.Join(dirs.Own, "context"),
		PrepareMirror: e.prepareSocketMirror(dirs.Outputs.State),
		Logf: func(format string, args ...any) {
			fmt.Fprintf(os.Stderr, "%s: %s\n", time.Now().Format(time.RFC3339), printable(fmt.Sprintf(format, args...)))
		},
	}).HTTPServer()
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			fmt.Fprintf(os.Stderr, "worker socket: %v\n", err)
		}
	}()
	return func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if srv.Shutdown(ctx) != nil {
			_ = srv.Close()
		}
	}, nil
}

// worker builds what runs the tasks in this process, with --shared-user,
// and takes the worker lock that agy-worker serve takes too, so no other
// worker takes tasks from the queue meanwhile. Its state root is --outputs,
// where the passes read its results. agy may write the work root, so it
// must hold nothing the orchestrator trusts: not its state, and not the
// queue, whose reports move records.
func (e *env) worker(work string, sandbox, keep bool) (worker.Worker, func(), error) {
	dirs, err := e.dirs()
	if err != nil {
		return worker.Worker{}, nil, err
	}
	ly, err := layout.New(work, dirs.Outputs.State)
	if err != nil {
		return worker.Worker{}, nil, fmt.Errorf("--work and --outputs: %w", err)
	}
	ly.KeepCheckout = keep
	// layout.New kept --outputs apart from the work root. So must the rest
	// of what the orchestrator trusts, compared by what each path names.
	for _, d := range []struct{ flag, dir string }{{"--state", dirs.Own}, {"--queue", e.queueDir}} {
		if err := os.MkdirAll(d.dir, layout.DirMode); err != nil {
			return worker.Worker{}, nil, err
		}
		switch overlaps, err := layout.Overlap(d.dir, ly.Work); {
		case err != nil:
			return worker.Worker{}, nil, err
		case overlaps:
			return worker.Worker{}, nil, fmt.Errorf("%s %s and --work %s must be separate: agy can write the work root", d.flag, d.dir, ly.Work)
		}
	}
	checkFiles := []struct{ flag, path string }{
		{"--orchestrator", e.orchPath},
		{"--app", e.appPath},
		{"accounts directory", app.AccountsDir(e.appPath)},
	}
	for _, p := range e.accountLoginPaths() {
		checkFiles = append(checkFiles, struct{ flag, path string }{"--github-login", p})
	}
	for _, f := range checkFiles {
		switch in, err := layout.Within(f.path, ly.Work); {
		case err != nil:
			return worker.Worker{}, nil, err
		case in:
			return worker.Worker{}, nil, fmt.Errorf("%s %s is inside --work %s, which agy can write", f.flag, f.path, ly.Work)
		}
	}
	// The config's secret files and verifier settings are asked for as each
	// task starts: the page saves a Jira token or verifier edits, and the
	// sources are read each pass, without a restart.
	w := worker.Worker{Layout: ly, Sandbox: sandbox, Secrets: app.SecretPaths(e.appPath, e.loginPath), MoreSecrets: e.configSecrets,
		AttachmentFetcher: hydrator.Store{Root: filepath.Join(dirs.Own, "context")}.FetchAttachment,
		VerifierConfig:    e.configVerifier,
		Logf: func(format string, args ...any) {
			logLine(os.Stderr, "worker: "+format, args...)
		}}
	release, err := w.Lock()
	if err != nil {
		return worker.Worker{}, nil, fmt.Errorf("another worker takes tasks from this machine's queue; stop it, or serve without --shared-user: %w", err)
	}
	return w, release, nil
}

// tasks is w's loop over the queue the passes fill, as serveLoop runs it:
// each report w hands in is logged, and starts a pass sooner.
func (e *env) tasks(w worker.Worker) func(ctx context.Context, wake <-chan struct{}, reported func()) error {
	q := worker.Local{Dir: queue.Dir{Root: e.queueDir, Lock: e.queueLock}}
	return func(ctx context.Context, wake <-chan struct{}, reported func()) error {
		w.Wake = wake
		w.Reported = func(d queue.Done) {
			logLine(os.Stderr, "worker: %s: %s (%s)", d.TaskID, d.Outcome, d.Reason)
			reported()
		}
		return w.Serve(ctx, q)
	}
}

// triageAgy builds the headless agy triager and planner for --shared-user,
// using the worker's validated layout and per-stage configured models.
func (e *env) triageAgy(w worker.Worker, repos func(string) (repoconfig.Config, error)) *planner.Agy {
	root := e.stateRoot
	if dirs, err := e.dirs(); err == nil {
		root = dirs.Own
	}
	return &planner.Agy{
		Layout:        w.Layout,
		Sandbox:       w.Sandbox,
		Repos:         repos,
		Model:         e.planModel,
		ModelWhy:      e.planModelChoice,
		StageModelWhy: e.stageModelChoice,
		RouteMeta:     planner.RouteMetadataFromCopies(copiesIn(w.Layout.State)),
		CloneConfig:   e.cloneForPlanner(w.Layout.State),
		StageContext:  hydrator.Store{Root: filepath.Join(root, "context")}.Stage,
	}
}

func (e *env) planModel(in planner.Input, cfg repoconfig.Config) (string, error) {
	model, _, err := e.planModelChoice(in, cfg)
	return model, err
}

func (e *env) planModelChoice(in planner.Input, cfg repoconfig.Config) (string, string, error) {
	return e.stageModelChoice("plan", in, cfg)
}

func (e *env) stageModelChoice(stage string, in planner.Input, cfg repoconfig.Config) (string, string, error) {
	m, err := e.agentModel()
	if err != nil {
		return "", "", err
	}
	rec := store.Record{Model: in.Model}
	switch stage {
	case "route":
		model, why := m.ChooseRoute(rec)
		return model, why, nil
	case "triage":
		model, why := m.ChooseTriage(rec, cfg)
		return model, why, nil
	default:
		model, why := m.ChoosePlan(rec, cfg)
		return model, why, nil
	}
}

// private makes dir if it is missing, and refuses one that isn't this
// user's alone: a real directory, owned by this user, mode 700.
func private(dir string) error {
	if err := os.MkdirAll(dir, layout.DirMode); err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.IsDir() || int(st.Uid) != os.Getuid() || info.Mode().Perm()&layout.PrivatePermMask != 0 {
		return errors.New("it must be a directory of this user's alone, mode 700")
	}
	return nil
}
