package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/hydrator/hydrator"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/launchd"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/orchestrator"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/page"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
	"github.com/jkjamies/agy-sdlc/internal/planner/planner"
	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/jkjamies/agy-sdlc/internal/platform/lock"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

func TestActionsRunBetweenPassesNeverDuringOne(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	started := make(chan struct{}, 4)
	release := make(chan struct{})
	var mu sync.Mutex
	var events []string
	note := func(s string) {
		mu.Lock()
		events = append(events, s)
		mu.Unlock()
	}
	tick := func(context.Context) error {
		note("pass")
		started <- struct{}{}
		<-release
		return nil
	}
	between := make(chan func() bool, 4)
	done := make(chan struct{})
	go func() {
		passes(ctx, tick, time.Hour, 50*time.Millisecond, 10*time.Millisecond, make(chan struct{}), between, func(error) {})
		close(done)
	}()
	<-started // the first pass, held
	between <- func() bool { note("action"); return true }
	time.Sleep(100 * time.Millisecond)
	mu.Lock()
	during := slices.Contains(events, "action")
	mu.Unlock()
	if during {
		t.Fatal("an action ran during a pass")
	}
	release <- struct{}{}
	// The action asked for a pass sooner, and gets one, long before the
	// hour.
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("an action that asked for a pass sooner got none")
	}
	close(release)
	cancel()
	<-done
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(events[:3], []string{"pass", "action", "pass"}) {
		t.Fatalf("events = %q; want the action between the passes", events)
	}
}

func TestAPausedQueueHoldsThePasses(t *testing.T) {
	q := queue.Dir{Root: t.TempDir()}
	s := &passStatus{p: page.Passes{Every: time.Minute}}
	ran := 0
	long := strings.Repeat("x", 2*maxErrorLine)
	var lines []string
	for i := 0; i < 2*maxErrorLines; i++ {
		lines = append(lines, "KW-1: \x1b[31m"+long)
	}
	tick := s.pass(q, func(context.Context) error {
		ran++
		if got := s.get(); !got.Running || got.Last.IsZero() {
			t.Errorf("during a pass, the status = %+v", got)
		}
		return errors.New(strings.Join(lines, "\n"))
	})
	if err := q.Pause(); err != nil {
		t.Fatal(err)
	}
	if err := tick(context.Background()); err != nil || ran != 0 {
		t.Fatalf("a paused pass ran %d times: %v", ran, err)
	}
	if err := q.Resume(); err != nil {
		t.Fatal(err)
	}
	if err := tick(context.Background()); err == nil || ran != 1 {
		t.Fatalf("after resume, the pass ran %d times: %v", ran, err)
	}
	got := s.get()
	if got.Running || len(got.Errors) != maxErrorLines {
		t.Fatalf("after a pass, the status = running %v, %d error lines", got.Running, len(got.Errors))
	}
	for _, l := range got.Errors {
		if strings.ContainsRune(l, '\x1b') || len(l) > maxErrorLine+len("…") {
			t.Fatalf("an error line wasn't bounded and made printable: %.80q", l)
		}
	}
}

// pageEnv is an orchestrator over sharedEnv's directories, its table with
// one record waiting for approval and one waiting for a person.
func pageEnv(t *testing.T) (*env, *orchestrator.Orchestrator, queue.Dir, store.Dir) {
	t.Helper()
	e, _ := sharedEnv(t)
	dirs, err := e.dirs()
	if err != nil {
		t.Fatal(err)
	}
	table := store.Dir{Root: filepath.Join(e.stateRoot, "table")}
	for _, r := range []store.Record{
		{ID: "KW-1", State: store.Approval, AskedAt: time.Now(), Ticket: tickets.Ticket{Key: "KW-1", URL: "https://x.atlassian.net/browse/KW-1", Repo: "demo"}},
		{
			ID:     "KW-2",
			State:  store.Waiting,
			Ticket: tickets.Ticket{Source: "jira", Key: "KW-2", Repo: "demo", Title: "Fix bug", Body: "Details."},
			Task:   task.Task{ID: "KW-2", Kind: task.KindNew, Repo: "demo", Ticket: task.Ticket{Source: "jira", Key: "KW-2", Title: "Fix bug", Body: "Details."}},
		},
	} {
		if err := table.Put(r); err != nil {
			t.Fatal(err)
		}
	}
	o := &orchestrator.Orchestrator{Table: table, HasPatch: dirs.HasPatch, Now: time.Now}
	return e, o, queue.Dir{Root: e.queueDir, Lock: e.queueLock}, table
}

func TestThePagesActionsChangeRecordsOnlyBetweenPasses(t *testing.T) {
	_, o, q, table := pageEnv(t)
	between := make(chan func() bool, 2)
	do := act(o, q, between, nil, actionWait)
	ctx := context.Background()
	// The passes, drained by hand: an action waits for them.
	drain := func() {
		select {
		case f := <-between:
			f()
		case <-time.After(5 * time.Second):
			t.Error("no action came to the passes")
		}
	}
	go drain()
	if said, err := do(ctx, page.Action{Kind: "retry", ID: "KW-2"}); err != nil || !strings.Contains(said, "retries") {
		t.Fatalf("retry = %q, %v", said, err)
	}
	if r, _, _ := table.Get("KW-2"); r.State != store.Planned || !r.KeepPlan {
		t.Fatalf("after retry, KW-2 is %s (KeepPlan=%v)", r.State, r.KeepPlan)
	}
	go drain()
	if said, err := do(ctx, page.Action{Kind: "approve", ID: "KW-1"}); err != nil || !strings.Contains(said, "approved") {
		t.Fatalf("approve = %q, %v", said, err)
	}
	if r, _, _ := table.Get("KW-1"); !r.ApprovedLocally || !strings.Contains(r.Reason, "on this machine") {
		t.Fatalf("after approve, KW-1 = %+v", r)
	}
	// What the orchestrator refuses, the page says.
	go drain()
	if _, err := do(ctx, page.Action{Kind: "approve", ID: "KW-2"}); err == nil || !strings.Contains(err.Error(), "only a record waiting for approval") {
		t.Fatalf("approving a record that isn't waiting = %v", err)
	}
	// A model picked for a ticket, and the rules let choose again.
	go drain()
	if said, err := do(ctx, page.Action{Kind: "model", ID: "KW-1", Model: "gemini-4-argon"}); err != nil || !strings.Contains(said, "use gemini-4-argon from the next one") {
		t.Fatalf("model = %q, %v", said, err)
	}
	if r, _, _ := table.Get("KW-1"); r.Model != "gemini-4-argon" || r.State != store.Approval {
		t.Fatalf("after the pick, KW-1 = %+v", r)
	}
	go drain()
	if said, err := do(ctx, page.Action{Kind: "model", ID: "KW-1"}); err != nil || !strings.Contains(said, "chosen by the rules again") {
		t.Fatalf("model, none = %q, %v", said, err)
	}
	go drain()
	if _, err := do(ctx, page.Action{Kind: "model", ID: "KW-1", Model: "--sandbox=false"}); err == nil {
		t.Fatal("picked a model agy would read as a flag")
	}
	// A pass that runs long: the action says it waits, and applies after.
	saved := actionWait
	actionWait = 20 * time.Millisecond
	t.Cleanup(func() { actionWait = saved })
	rec, _, _ := table.Get("KW-2")
	rec.Move(store.Waiting, "stuck again", time.Now())
	if err := table.Put(rec); err != nil {
		t.Fatal(err)
	}
	if said, err := do(ctx, page.Action{Kind: "retry", ID: "KW-2"}); err != nil || !strings.Contains(said, "applies as soon as it ends") {
		t.Fatalf("retry during a long pass = %q, %v", said, err)
	}
	if r, _, _ := table.Get("KW-2"); r.State != store.Waiting {
		t.Fatal("an action applied during a pass")
	}
	drain()
	if r, _, _ := table.Get("KW-2"); r.State != store.Planned || !r.KeepPlan {
		t.Fatalf("the waiting retry never applied: %s (KeepPlan=%v)", r.State, r.KeepPlan)
	}
	rec, _, _ = table.Get("KW-2")
	rec.Plan = "1. Old plan"
	rec.Discussion = []string{"prior answer"}
	rec.Move(store.Waiting, "stopped again", time.Now())
	if err := table.Put(rec); err != nil {
		t.Fatal(err)
	}
	go drain()
	if said, err := do(ctx, page.Action{Kind: "reset", ID: "KW-2"}); err != nil || !strings.Contains(said, "starts over") {
		t.Fatalf("reset = %q, %v", said, err)
	}
	if r, _, _ := table.Get("KW-2"); r.State != store.Found || r.Plan != "" || len(r.Discussion) != 0 || r.Task.ID != "" {
		t.Fatalf("after reset, KW-2 = %+v", r)
	}
	// Too many waiting, and the page says so rather than hang.
	between <- func() bool { return false }
	between <- func() bool { return false }
	if _, err := do(ctx, page.Action{Kind: "retry", ID: "KW-2"}); err == nil || !strings.Contains(err.Error(), "too many") {
		t.Fatalf("an action with the passes' hands full = %v", err)
	}
	<-between
	<-between
	if _, err := do(ctx, page.Action{Kind: "merge", ID: "KW-2"}); err == nil {
		t.Fatal("an unknown action was taken")
	}
}

func TestThePagesContinueActionChecksSavedPatchBetweenPasses(t *testing.T) {
	e, o, q, table := pageEnv(t)
	between := make(chan func() bool, 2)
	do := act(o, q, between, nil, actionWait)
	ctx := context.Background()
	drained := make(chan bool, 2)
	drain := func() {
		select {
		case f := <-between:
			f()
			drained <- true
		case <-time.After(5 * time.Second):
			drained <- false
		}
	}

	go drain()
	if _, err := do(ctx, page.Action{Kind: "continue", ID: "KW-2"}); err == nil || !strings.Contains(err.Error(), "retry") {
		t.Fatalf("continue without saved patch = %v", err)
	}
	if !<-drained {
		t.Fatal("no action came to the passes")
	}

	outDir := filepath.Join(e.outputs, "kw-2", "out")
	if err := os.MkdirAll(outDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outDir, "result.json"), []byte(`{"task_id":"KW-2","repo":"demo","ticket":{"source":"jira","key":"KW-2","title":"Fix bug","body":"Details."},"outcome":"needs_human","patch":"change.patch"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outDir, "change.patch"), []byte("diff --git a/a.go b/a.go\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	go drain()
	if said, err := do(ctx, page.Action{Kind: "continue", ID: "KW-2"}); err != nil || !strings.Contains(said, "continues from its saved patch") {
		t.Fatalf("continue with saved patch = %q, %v", said, err)
	}
	if !<-drained {
		t.Fatal("no action came to the passes")
	}
	if r, _, _ := table.Get("KW-2"); r.State != store.Planned || !r.Resume {
		t.Fatalf("after continue, KW-2 = %+v", r)
	}
}

func TestThePageRendersContinueOnlyWhenResumablePatchExists(t *testing.T) {
	e, o, q, table := pageEnv(t)
	rec, _, err := table.Get("KW-2")
	if err != nil {
		t.Fatal(err)
	}
	rec.Runs = []store.Run{{TaskID: "kw-2", FinishedAt: time.Now(), Outcome: "needs_human", Rounds: 1}}
	if err := table.Put(rec); err != nil {
		t.Fatal(err)
	}
	status := &passStatus{p: page.Passes{Every: time.Minute}}
	stop, err := e.startPage("127.0.0.1:0", o, q, status, make(chan func() bool, 1), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	link, err := readSecret(filepath.Join(e.stateRoot, pageURLFile))
	if err != nil {
		t.Fatal(err)
	}

	outDir := filepath.Join(e.outputs, "kw-2", "out")
	if err := os.MkdirAll(outDir, 0o700); err != nil {
		t.Fatal(err)
	}
	// A run that stopped without writing change.patch (e.g. unrecovered credential stop) hides Continue.
	if err := os.WriteFile(filepath.Join(outDir, "result.json"), []byte(`{"task_id":"KW-2","repo":"demo","ticket":{"source":"jira","key":"KW-2","title":"Fix bug","body":"Details."},"outcome":"needs_human"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, u := range []string{link + "api/board", link + "api/records/KW-2"} {
		code, body := get(t, u, "")
		if code != http.StatusOK || strings.Contains(body, `"continue":true`) || !strings.Contains(body, `"retry":true`) {
			t.Fatalf("GET %s without saved patch = %d:\n%s", u, code, body)
		}
	}

	// Once a valid change.patch exists for the current scope, both routes offer Continue.
	if err := os.WriteFile(filepath.Join(outDir, "result.json"), []byte(`{"task_id":"KW-2","repo":"demo","ticket":{"source":"jira","key":"KW-2","title":"Fix bug","body":"Details."},"outcome":"needs_human","patch":"change.patch"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outDir, "change.patch"), []byte("diff --git a/a.go b/a.go\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, u := range []string{link + "api/board", link + "api/records/KW-2"} {
		code, body := get(t, u, "")
		if code != http.StatusOK || !strings.Contains(body, `"continue":true`) {
			t.Fatalf("GET %s with saved patch = %d:\n%s", u, code, body)
		}
	}

	// When the ticket scope changes, the stale saved patch hides Continue again.
	rec.Ticket.Repo = "other"
	if err := table.Put(rec); err != nil {
		t.Fatal(err)
	}
	for _, u := range []string{link + "api/board", link + "api/records/KW-2"} {
		code, body := get(t, u, "")
		if code != http.StatusOK || strings.Contains(body, `"continue":true`) {
			t.Fatalf("GET %s with stale scope = %d:\n%s", u, code, body)
		}
	}
}

type blockingTriager struct {
	started chan struct{}
	release chan struct{}
}

func (b *blockingTriager) Triage(ctx context.Context, _ planner.Input) (orchestrator.Triage, error) {
	close(b.started)
	select {
	case <-b.release:
	case <-ctx.Done():
	}
	return orchestrator.Triage{Workable: true, Kind: "bugfix", Risk: "low", Reason: "ok"}, nil
}

func TestStartPageWiresModelPoolWaiting(t *testing.T) {
	e, o, q, table := pageEnv(t)
	pool := orchestrator.NewModelPool(1)
	defer pool.Close()
	o.Pool = pool

	foundRec := store.Record{ID: "KW-3", State: store.Found, Ticket: tickets.Ticket{Key: "KW-3", Repo: "demo", Title: "Waiting record"}}
	busyRec := store.Record{ID: "KW-4", State: store.Found, Ticket: tickets.Ticket{Key: "KW-4", Repo: "demo", Title: "Busy record"}}
	for _, r := range []store.Record{foundRec, busyRec} {
		if err := table.Put(r); err != nil {
			t.Fatal(err)
		}
	}

	status := &passStatus{p: page.Passes{Every: time.Minute}}
	stop, err := e.startPage("127.0.0.1:0", o, q, status, make(chan func() bool, 1), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	link, err := readSecret(filepath.Join(e.stateRoot, pageURLFile))
	if err != nil {
		t.Fatal(err)
	}

	code, body := get(t, link+"api/board", "")
	if code != http.StatusOK || !strings.Contains(body, `"spinning":true`) || !strings.Contains(body, `"displayState":"found"`) || strings.Contains(body, `"triaging"`) || strings.Contains(body, `"modelWaiting":true`) {
		t.Fatalf("free pool api/board = %d:\n%s", code, body)
	}

	triager := &blockingTriager{
		started: make(chan struct{}),
		release: make(chan struct{}),
	}
	defer close(triager.release)
	if !pool.SubmitFound(context.Background(), busyRec, nil, nil, triager) {
		t.Fatal("SubmitFound(KW-4) failed")
	}
	<-triager.started

	code, recBody := get(t, link+"api/records/KW-3", "")
	if code != http.StatusOK || !strings.Contains(recBody, `"modelWaiting":true`) || !strings.Contains(recBody, `"spinning":false`) || !strings.Contains(recBody, `"liveRefresh":true`) {
		t.Fatalf("full pool api/records/KW-3 = %d:\n%s", code, recBody)
	}
	code, busyBody := get(t, link+"api/records/KW-4", "")
	if code != http.StatusOK || !strings.Contains(busyBody, `"displayState":"triaging"`) || !strings.Contains(busyBody, `"spinning":true`) || !strings.Contains(busyBody, `"modelActive":true`) {
		t.Fatalf("full pool api/records/KW-4 = %d:\n%s", code, busyBody)
	}
}

func TestPauseAndResumeOnThePageApplyAtOnce(t *testing.T) {
	_, o, q, _ := pageEnv(t)
	between := make(chan func() bool, 1)
	do := act(o, q, between, nil, actionWait)
	if _, err := do(context.Background(), page.Action{Kind: "pause"}); err != nil {
		t.Fatal(err)
	}
	if _, paused, _ := q.Paused(); !paused {
		t.Fatal("pause didn't pause the queue")
	}
	if _, err := do(context.Background(), page.Action{Kind: "resume"}); err != nil {
		t.Fatal(err)
	}
	if _, paused, _ := q.Paused(); paused {
		t.Fatal("resume didn't lift the pause")
	}
	// And a pass is asked for, to start the work again at once.
	select {
	case f := <-between:
		if !f() {
			t.Fatal("resume's request doesn't ask for a pass")
		}
	default:
		t.Fatal("resume asked for no pass")
	}
}

func get(t *testing.T, url, host string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	if host != "" {
		req.Host = host
	}
	resp, err := (&http.Client{Transport: &http.Transport{Proxy: nil}}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestThePageOpensWithItsKeyAlone(t *testing.T) {
	e, o, q, _ := pageEnv(t)
	status := &passStatus{p: page.Passes{Every: time.Minute}}
	stop, err := e.startPage("127.0.0.1:0", o, q, status, make(chan func() bool, 1), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	urlFile := filepath.Join(e.stateRoot, pageURLFile)
	link, err := readSecret(urlFile)
	if err != nil {
		t.Fatalf("the page's link: %v", err)
	}
	if !safeLink.MatchString(link) {
		t.Fatalf("the link %q isn't one openPage takes", link)
	}
	if code, body := get(t, link, ""); code != http.StatusOK || !strings.Contains(body, `id="root"`) {
		t.Fatalf("GET the page = %d:\n%s", code, body)
	}
	if code, body := get(t, link+"api/board", ""); code != http.StatusOK || !strings.Contains(body, "KW-1") {
		t.Fatalf("GET api/board = %d:\n%s", code, body)
	}
	base := strings.TrimSuffix(link, "/")
	base = base[:strings.LastIndex(base, "/")]
	if code, _ := get(t, base+"/", ""); code != http.StatusNotFound {
		t.Errorf("GET without the key = %d", code)
	}
	if code, _ := get(t, link, "localhost"+strings.TrimPrefix(base, "http://127.0.0.1")); code != http.StatusForbidden {
		t.Errorf("GET by another name for this machine = %d", code)
	}
	if info, err := os.Stat(urlFile); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("the link's file = %v, %v; want mode 600", info, err)
	}
	if entries, _ := os.ReadDir(e.stateRoot); len(entries) > 0 {
		for _, en := range entries {
			if strings.Contains(en.Name(), "key") {
				t.Errorf("the page keeps its key in %s; a key must die with its run", en.Name())
			}
		}
	}
	stop()
	if _, err := os.Stat(urlFile); !os.IsNotExist(err) {
		t.Errorf("the link outlived the page: %v", err)
	}
	// A restart makes a new key: a link another user was sent, while the
	// port was theirs to take, opens nothing once serve is back.
	stop, err = e.startPage(strings.TrimPrefix(base, "http://"), o, q, status, make(chan func() bool, 1), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	again, _ := readSecret(urlFile)
	if again == link {
		t.Fatal("a restart kept the key")
	}
	if code, _ := get(t, link, ""); code != http.StatusNotFound {
		t.Errorf("the last run's link = %d; want it dead", code)
	}
	// Anything but a loopback address and a port is refused, and so is port
	// 80, which browsers leave out of the address the page checks.
	for _, addr := range []string{"0.0.0.0:0", ":8249", "localhost:8249", "192.168.1.2:8249", "127.0.0.1", "127.0.0.1:80", "127.0.0.1:http"} {
		if _, err := e.startPage(addr, o, q, status, nil, nil, nil); err == nil {
			t.Errorf("the page listened on %q", addr)
		}
	}
}

func TestNoActionIsTakenOnceServeIsStopping(t *testing.T) {
	_, o, q, table := pageEnv(t)
	stopping := make(chan struct{})
	between := make(chan func() bool, 1)
	do := act(o, q, between, stopping, actionWait)
	// An action queued as the passes end is never applied, and says so
	// rather than promise it.
	done := make(chan error, 1)
	go func() { _, err := do(context.Background(), page.Action{Kind: "retry", ID: "KW-2"}); done <- err }()
	for len(between) == 0 {
		time.Sleep(5 * time.Millisecond)
	}
	close(stopping)
	if err := <-done; !errors.Is(err, errStopping) {
		t.Fatalf("an action left as serve stops = %v", err)
	}
	if r, _, _ := table.Get("KW-2"); r.State != store.Waiting {
		t.Fatal("an action left as serve stopped was applied")
	}
	// The pass loop may still take it after that, as its select picks
	// among ready cases at random: given up, it does nothing.
	if f := <-between; f() {
		t.Fatal("an action given up as serve stopped still ran")
	}
	if r, _, _ := table.Get("KW-2"); r.State != store.Waiting {
		t.Fatal("an action given up as serve stopped was applied once the passes took it")
	}
	// Once stopping, nothing is taken.
	if _, err := do(context.Background(), page.Action{Kind: "pause"}); !errors.Is(err, errStopping) {
		t.Fatalf("a pause as serve stops = %v", err)
	}
	if _, paused, _ := q.Paused(); paused {
		t.Fatal("a pause was taken as serve stopped")
	}
}

func TestApprovalIsOfThePlanThePageShowed(t *testing.T) {
	_, o, q, table := pageEnv(t)
	between := make(chan func() bool, 1)
	do := act(o, q, between, nil, actionWait)
	go func() {
		for f := range between {
			f()
		}
	}()
	t.Cleanup(func() { close(between) })
	rec, _, _ := table.Get("KW-1")
	shown := rec.AskedAt.UTC().Format(time.RFC3339Nano)
	// The ticket was planned again, and asked again, since the page showed it.
	rec.AskedAt = rec.AskedAt.Add(time.Minute)
	if err := table.Put(rec); err != nil {
		t.Fatal(err)
	}
	if _, err := do(context.Background(), page.Action{Kind: "approve", ID: "KW-1", Asked: shown}); err == nil || !strings.Contains(err.Error(), "new plan") {
		t.Fatalf("approving a plan the owner hasn't seen = %v", err)
	}
	if r, _, _ := table.Get("KW-1"); r.ApprovedLocally {
		t.Fatal("a plan the owner hasn't seen was approved")
	}
	if _, err := do(context.Background(), page.Action{Kind: "approve", ID: "KW-1", Asked: rec.AskedAt.UTC().Format(time.RFC3339Nano)}); err != nil {
		t.Fatalf("approving the plan shown: %v", err)
	}
	if r, _, _ := table.Get("KW-1"); !r.ApprovedLocally {
		t.Fatal("the plan shown wasn't approved")
	}
	// When the ticket source omitted AskedAt, ApprovalStamp uses AskedLocalAt
	// so stale-plan detection and local approval still work.
	localRec := store.Record{ID: "KW-LOCAL", State: store.Approval, AskedLocalAt: time.Now().UTC()}
	if err := table.Put(localRec); err != nil {
		t.Fatal(err)
	}
	localShown := localRec.ApprovalStamp()
	localRec.AskedLocalAt = localRec.AskedLocalAt.Add(time.Minute)
	if err := table.Put(localRec); err != nil {
		t.Fatal(err)
	}
	if _, err := do(context.Background(), page.Action{Kind: "approve", ID: "KW-LOCAL", Asked: localShown}); err == nil || !strings.Contains(err.Error(), "new plan") {
		t.Fatalf("approving stale local-stamp plan = %v", err)
	}
	if _, err := do(context.Background(), page.Action{Kind: "approve", ID: "KW-LOCAL", Asked: localRec.ApprovalStamp()}); err != nil {
		t.Fatalf("approving current local-stamp plan: %v", err)
	}
	if r, _, _ := table.Get("KW-LOCAL"); !r.ApprovedLocally {
		t.Fatal("current local-stamp plan wasn't approved")
	}
	// While paused, the page says the work waits for Resume, not a minute.
	if err := q.Pause(); err != nil {
		t.Fatal(err)
	}
	if said, err := do(context.Background(), page.Action{Kind: "retry", ID: "KW-2"}); err != nil || !strings.Contains(said, "once you resume") {
		t.Fatalf("a retry while paused = %q, %v", said, err)
	}
}

// fakeLaunchd stands in for launchd and the browser while start runs, until
// the test ends: the job starts as launchd would start it, with the page
// coming up, and the page's link is kept, not opened.
type fakeLaunchd struct {
	calls   [][]string
	opened  string
	stopJob func()
}

func newFakeLaunchd(t *testing.T, e *env, o *orchestrator.Orchestrator, q queue.Dir) *fakeLaunchd {
	t.Helper()
	savedCtl, savedOpen, savedLock, savedPage := launchctl, openPage, lockWait, pageWait
	f := &fakeLaunchd{}
	t.Cleanup(func() {
		if f.stopJob != nil {
			f.stopJob()
		}
		launchctl, openPage, lockWait, pageWait = savedCtl, savedOpen, savedLock, savedPage
	})
	lockWait, pageWait = time.Second, 5*time.Second
	launchctl = func(argv []string) ([]byte, error) {
		f.calls = append(f.calls, argv)
		if argv[1] == "bootstrap" {
			var err error
			f.stopJob, err = e.startPage("127.0.0.1:0", o, q, &passStatus{}, make(chan func() bool, 1), nil, nil)
			return nil, err
		}
		if argv[1] == "bootout" && f.stopJob == nil {
			return []byte("Boot-out failed: 3: No such process"), errors.New("exit status 3")
		}
		return nil, nil
	}
	openPage = func(link string) error { f.opened = link; return nil }
	return f
}

// startArgs are start's folders for e, and then args.
func startArgs(e *env, args ...string) []string {
	return append([]string{"--orchestrator", e.orchPath, "--app", e.appPath, "--state", e.stateRoot,
		"--outputs", e.outputs, "--queue", e.queueDir}, args...)
}

func TestStartRunsServeUnderLaunchdAndOpensThePage(t *testing.T) {
	e, o, q, _ := pageEnv(t)
	if err := os.WriteFile(e.orchPath, []byte(`{"github": [{"repo": "demo"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	f := newFakeLaunchd(t, e, o, q)
	flags, _, so := serveFlags("start")
	if err := flags.Parse(startArgs(e, "--shared-user", "--work", "relative/work", "--every", "5m")); err != nil {
		t.Fatal(err)
	}
	out, code, err := printed(t, func([]string) (int, error) { return start(e, flags, so, home, 501) })
	if code != 0 || err != nil {
		t.Fatalf("start = %d, %v", code, err)
	}
	if strings.Contains(out, "Warning:") {
		t.Errorf("start with --shared-user warned:\n%s", out)
	}
	plist := launchd.Path(home, jobLabel)
	if len(f.calls) != 2 || !slices.Equal(f.calls[0], launchd.Bootout(501, jobLabel)) || !slices.Equal(f.calls[1], launchd.Bootstrap(501, plist)) {
		t.Fatalf("launchctl calls = %q; want the old job stopped, then the new one started", f.calls)
	}
	b, err := os.ReadFile(plist)
	if err != nil {
		t.Fatal(err)
	}
	text := string(b)
	work, _ := filepath.Abs("relative/work")
	for _, want := range []string{"<string>serve</string>", "<string>--page</string>", "<string>" + defaultPage + "</string>",
		"<string>--work</string>", "<string>" + work + "</string>", "<string>--shared-user=true</string>", "<string>--every=5m0s</string>",
		"<string>" + e.orchPath + "</string>", "<key>PATH</key>"} {
		if !strings.Contains(text, want) {
			t.Errorf("the job lacks %s:\n%s", want, text)
		}
	}
	if info, _ := os.Stat(plist); info.Mode().Perm() != 0o600 {
		t.Errorf("the job's file is mode %v", info.Mode().Perm())
	}
	if link, _ := readSecret(filepath.Join(e.stateRoot, pageURLFile)); f.opened == "" || f.opened != link {
		t.Errorf("opened %q; want the page's link, %q", f.opened, link)
	}
	// stop stops the job and keeps it from starting at login.
	f.stopJob()
	f.stopJob = nil
	f.calls = nil
	if code, err := stop(e, home, 501); code != 0 || err != nil {
		t.Fatalf("stop = %d, %v", code, err)
	}
	if len(f.calls) != 1 || f.calls[0][1] != "bootout" {
		t.Errorf("stop's launchctl calls = %q", f.calls)
	}
	if _, err := os.Stat(plist); !os.IsNotExist(err) {
		t.Errorf("the job's file outlived stop: %v", err)
	}
}

func TestStartWithoutSharedUserSaysNothingRunsTheTasks(t *testing.T) {
	for _, extra := range [][]string{nil, {"--worker-socket", "/Users/Shared/agy-sdlc/worker.sock", "--group", "agy-sdlc"}} {
		e, o, q, _ := pageEnv(t)
		if err := os.WriteFile(e.orchPath, []byte(`{"github": [{"repo": "demo"}]}`), 0o600); err != nil {
			t.Fatal(err)
		}
		newFakeLaunchd(t, e, o, q)
		flags, _, so := serveFlags("start")
		if err := flags.Parse(startArgs(e, extra...)); err != nil {
			t.Fatal(err)
		}
		out, code, err := printed(t, func([]string) (int, error) { return start(e, flags, so, t.TempDir(), 501) })
		if code != 0 || err != nil {
			t.Fatalf("start %q = %d, %v", extra, code, err)
		}
		// A worker of another user takes the tasks through the socket.
		if warned := strings.Contains(out, "Warning: "+noTasksHere("start")+"."); warned != (extra == nil) {
			t.Errorf("start %q printed:\n%s", extra, out)
		}
	}
}

func TestStartRefusesWhatWouldFailUnderLaunchd(t *testing.T) {
	e, _, _, _ := pageEnv(t)
	savedCtl := launchctl
	t.Cleanup(func() { launchctl = savedCtl })
	launchctl = func(argv []string) ([]byte, error) {
		t.Errorf("launchctl %q ran for a start that must fail first", argv)
		return nil, nil
	}
	if err := os.WriteFile(e.orchPath, []byte(`{"github": [{"repo": "demo"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		args []string
		says string
	}{
		"a broken config":            {[]string{"--orchestrator", filepath.Join(t.TempDir(), "missing.json")}, "doctor says more"},
		"a page off this host":       {[]string{"--page", "0.0.0.0:8249"}, "loopback"},
		"two ways to run":            {[]string{"--shared-user", "--worker-socket", "/tmp/x.sock", "--group", "g"}, "give one"},
		"passes too close":           {[]string{"--every", "10s"}, "is under"},
		"a socket with no group":     {[]string{"--worker-socket", "/tmp/x.sock"}, "needs --group"},
		"a port browsers won't name": {[]string{"--page", "127.0.0.1:80"}, "port 80"},
	} {
		flags, _, so := serveFlags("start")
		if err := flags.Parse(append([]string{"--state", e.stateRoot, "--outputs", e.outputs}, tc.args...)); err != nil {
			t.Fatal(err)
		}
		e2 := *e
		if name == "a broken config" {
			e2.orchPath = tc.args[1]
		}
		if code, err := start(&e2, flags, so, t.TempDir(), 501); code == 0 || err == nil || !strings.Contains(err.Error(), tc.says) {
			t.Errorf("start with %s = %d, %v; want it refused, saying %q", name, code, err, tc.says)
		}
	}
}

func TestServeArgsNameEveryPathAbsolutely(t *testing.T) {
	flags, _, _ := serveFlags("start")
	if err := flags.Parse([]string{"--github-login", "login.json", "--every", "3m", "--page", "127.0.0.1:9000", "--work="}); err != nil {
		t.Fatal(err)
	}
	args, err := serveArgs(flags, "127.0.0.1:9000")
	if err != nil {
		t.Fatal(err)
	}
	login, _ := filepath.Abs("login.json")
	for _, want := range [][]string{{"--github-login", login}, {"--page", "127.0.0.1:9000"}} {
		i := slices.Index(args, want[0])
		if i < 0 || i+1 >= len(args) || args[i+1] != want[1] {
			t.Errorf("serveArgs() = %q; want %s %s", args, want[0], want[1])
		}
	}
	if !slices.Contains(args, "--work=") {
		t.Errorf("serveArgs() = %q; an empty path stays empty, not the working directory", args)
	}
	if !slices.Contains(args, "--every=3m0s") || strings.Count(strings.Join(args, " "), "--page") != 1 {
		t.Errorf("serveArgs() = %q", args)
	}
	for _, name := range []string{"--orchestrator", "--app", "--state", "--outputs", "--queue"} {
		i := slices.Index(args, name)
		if i < 0 || !filepath.IsAbs(args[i+1]) {
			t.Errorf("serveArgs() = %q; want %s by its absolute path", args, name)
		}
	}
}

func TestPauseResumeAndTickByHand(t *testing.T) {
	e, _ := sharedEnv(t)
	flags := []string{"--queue", e.queueDir}
	if code, err := pauseCmd(flags); code != 0 || err != nil {
		t.Fatalf("pause = %d, %v", code, err)
	}
	if _, paused, _ := (queue.Dir{Root: e.queueDir}).Paused(); !paused {
		t.Fatal("pause didn't pause")
	}
	// A pass by hand waits too, before it builds anything.
	if code, err := tickCmd(append(flags, "--orchestrator", filepath.Join(t.TempDir(), "missing.json"))); code != 0 || err != nil {
		t.Fatalf("tick while paused = %d, %v", code, err)
	}
	if code, err := resumeCmd(flags); code != 0 || err != nil {
		t.Fatalf("resume = %d, %v", code, err)
	}
	if code, _ := tickCmd(append(flags, "--orchestrator", filepath.Join(t.TempDir(), "missing.json"))); code == 0 {
		t.Fatal("tick after resume didn't try to run")
	}
}

func TestThePageCommandOpensOnlyServesOwnPage(t *testing.T) {
	e, o, q, _ := pageEnv(t)
	flags := []string{"--state", e.stateRoot, "--outputs", e.outputs}
	urlFile := filepath.Join(e.stateRoot, pageURLFile)
	saved := openPage
	t.Cleanup(func() { openPage = saved })
	var opened string
	openPage = func(link string) error { opened = link; return nil }
	// Another user's program on the port of a run that is gone, with the
	// run's link left behind: the link is never sent there.
	var asked []string
	var mu sync.Mutex
	squatter := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked = append(asked, r.URL.Path)
		mu.Unlock()
	}))
	t.Cleanup(squatter.Close)
	if err := writePrivate(urlFile, squatter.URL+"/"+strings.Repeat("k", 43)+"/\n"); err != nil {
		t.Fatal(err)
	}
	if code, err := pageCmd(flags); code == 0 || err == nil || !strings.Contains(err.Error(), "isn't running") {
		t.Fatalf("page with no orchestrator = %d, %v", code, err)
	}
	mu.Lock()
	if len(asked) != 0 || opened != "" {
		t.Fatalf("the link went to whatever held its port: %q, opened %q", asked, opened)
	}
	mu.Unlock()
	if _, err := os.Stat(urlFile); !os.IsNotExist(err) {
		t.Errorf("a link left behind is kept: %v", err)
	}
	// With serve running, and so holding the lock and the port, it opens.
	release, err := lock.Acquire(filepath.Join(e.stateRoot, "locks"), "orchestrator")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if code, err := pageCmd(flags); code == 0 || err == nil || !strings.Contains(err.Error(), "without its page") {
		t.Fatalf("page with an orchestrator but no page = %d, %v", code, err)
	}
	stop, err := e.startPage("127.0.0.1:0", o, q, &passStatus{}, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	if code, err := pageCmd(flags); code != 0 || err != nil || opened == "" {
		t.Fatalf("page = %d, %v, opened %q", code, err, opened)
	}
	// Where it can't be opened, it says so, and prints the link only when
	// asked for.
	openPage = func(string) error { return errors.ErrUnsupported }
	if code, err := pageCmd(flags); code == 0 || err == nil || !strings.Contains(err.Error(), "--print") || strings.Contains(err.Error(), opened) {
		t.Fatalf("page where it can't open = %d, %v", code, err)
	}
	if code, err := pageCmd(append(flags, "--print")); code != 0 || err != nil {
		t.Fatalf("page --print = %d, %v", code, err)
	}
}

func TestStopForgetsThePagesLink(t *testing.T) {
	e, _, _, _ := pageEnv(t)
	savedCtl, savedLock := launchctl, lockWait
	t.Cleanup(func() { launchctl, lockWait = savedCtl, savedLock })
	lockWait = time.Second
	launchctl = func([]string) ([]byte, error) { return nil, nil }
	urlFile := filepath.Join(e.stateRoot, pageURLFile)
	if err := writePrivate(urlFile, "http://127.0.0.1:8249/"+strings.Repeat("k", 43)+"/\n"); err != nil {
		t.Fatal(err)
	}
	if code, err := stop(e, t.TempDir(), 501); code != 0 || err != nil {
		t.Fatalf("stop = %d, %v", code, err)
	}
	if _, err := os.Stat(urlFile); !os.IsNotExist(err) {
		t.Errorf("the link outlived stop: %v", err)
	}
}

func TestTheJobGetsTheProxyButNoPassword(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	sep := string(filepath.ListSeparator)
	t.Setenv("HTTPS_PROXY", "http://proxy.corp:3128")
	t.Setenv("HTTP_PROXY", "http://me:secret@proxy.corp:3128")
	// With no scheme, as curl and Go take it too: url.Parse alone reads
	// "me" as the scheme, and finds no password.
	t.Setenv("https_proxy", "me:secret@proxy.corp:3128")
	t.Setenv("http_proxy", "proxy.corp:3128")
	t.Setenv("NO_PROXY", "localhost,127.0.0.1")
	t.Setenv("NODE_EXTRA_CA_CERTS", filepath.Join("certs", "corp.pem"))
	t.Setenv("SSL_CERT_FILE", "/etc/certs/ca-bundle.pem")
	t.Setenv("SSL_CERT_DIR", filepath.Join("certs", "dir")+sep+"/etc/ssl/certs")
	t.Setenv("OPENSSL_CONF", "/etc/certs/openssl.cnf")
	env, withheld := jobEnv()
	for k, want := range map[string]string{
		"HTTPS_PROXY":         "http://proxy.corp:3128",
		"http_proxy":          "proxy.corp:3128",
		"NO_PROXY":            "localhost,127.0.0.1",
		"NODE_EXTRA_CA_CERTS": filepath.Join(wd, "certs", "corp.pem"),
		"SSL_CERT_FILE":       "/etc/certs/ca-bundle.pem",
		"SSL_CERT_DIR":        filepath.Join(wd, "certs", "dir") + sep + "/etc/ssl/certs",
	} {
		if env[k] != want {
			t.Errorf("env[%s] = %q, want %q", k, env[k], want)
		}
	}
	if _, ok := env["OPENSSL_CONF"]; ok {
		t.Errorf("OPENSSL_CONF passed into the job: %q", env)
	}
	for _, k := range []string{"HTTP_PROXY", "https_proxy"} {
		if _, ok := env[k]; ok || !slices.Contains(withheld, k) {
			t.Errorf("%s, a proxy with a password, went into the job: env %q, withheld %q", k, env, withheld)
		}
	}
}

func TestStartPageWiresHydrationInfo(t *testing.T) {
	e, o, q, table := pageEnv(t)
	o.Hydrate = func(context.Context, store.Record, planner.HydrateScope) (*ctxbundle.Bundle, *orchestrator.StageRun, string, error) {
		return nil, nil, "", nil
	}
	_, err := e.editHydrator(func(hc *ctxbundle.Config) error {
		hc.MCP = ctxbundle.MCPConfig{
			Servers: []ctxbundle.MCPServerConfig{{Name: "docs", Tools: []string{"search_docs"}}},
		}
		return nil
	}, "enabled docs tool")
	if err != nil {
		t.Fatal(err)
	}
	ctxStore := hydrator.Store{Root: filepath.Join(e.stateRoot, "context")}
	stagedDisc, discSHA, discSize, err := ctxStore.StageDiscussionRound("KW-1", "discussion-1", "Questions asked:\n1. Mode?\n\nOwner's reply:\n"+strings.Repeat("x", ctxbundle.DiscussionInlineBytes+100)+" FULL-STAGED-DISC-TAIL")
	if err != nil {
		t.Fatal(err)
	}
	kw1Rec, _, err := table.Get("KW-1")
	if err != nil {
		t.Fatal(err)
	}
	kw1Rec.DiscussionRounds = []store.DiscussionRound{{
		ID:         "discussion-1",
		Questions:  []string{"Mode?"},
		Reply:      strings.Repeat("x", ctxbundle.DiscussionInlineBytes),
		Truncated:  true,
		StagedFile: stagedDisc,
		SHA256:     discSHA,
		Size:       discSize,
	}}
	stagedTriage, triageSHA, triageSize, err := ctxStore.StageTriageNotes("KW-1", "Relevant files:\n- main.go\n\nNotes:\nFound handler.")
	if err != nil {
		t.Fatal(err)
	}
	kw1Rec.TriageContext = &store.TriageContext{
		Notes:         "Found handler.",
		RelevantFiles: []string{"main.go"},
		StagedFile:    stagedTriage,
		SHA256:        triageSHA,
		Size:          triageSize,
	}
	if err := table.Put(kw1Rec); err != nil {
		t.Fatal(err)
	}
	if loadedTC := loadTriageFromTable(table)("KW-1"); loadedTC == nil || loadedTC.StagedFile != stagedTriage || len(loadedTC.RelevantFiles) != 1 {
		t.Fatalf("loadTriageFromTable(KW-1) = %+v", loadedTC)
	}
	if loadedMiss := loadTriageFromTable(table)("NO-SUCH-REC"); loadedMiss != nil {
		t.Fatalf("loadTriageFromTable(missing) = %+v, want nil", loadedMiss)
	}
	err = ctxStore.Save("KW-1", ctxbundle.Bundle{
		Version:  1,
		RecordID: "KW-1",
		Items: []ctxbundle.Item{
			{ID: "jira-1", Kind: "jira", Source: "jira", Title: "Desc", Body: "details"},
			{ID: "discussion-1", Kind: "discussion", Source: "discussion", Title: "Open questions & reply #1", Body: "preview", Truncated: true, StagedFile: stagedDisc},
			{ID: "triage-notes", Kind: "triage", Source: "triage", Title: "Triage codebase notes", Body: "Relevant files:\n- main.go", StagedFile: stagedTriage},
			{ID: "mcp-1", Kind: "mcp", Source: "mcp:docs/search_docs", Title: "Spec", Body: "spec"},
		},
		Attachments: []ctxbundle.Attachment{
			{Name: "trace.log", Kind: "text", SHA256: strings.Repeat("a", 64)},
			{Name: stagedDisc, SourceID: "overflow:discussion-1", Kind: "text", SHA256: discSHA, Size: discSize, Fenced: true},
			{Name: stagedTriage, SourceID: "overflow:triage-notes", Kind: "text", SHA256: triageSHA, Size: triageSize, Fenced: true},
		},
		UnresolvedLinks: []ctxbundle.Link{
			{URL: "https://docs.example.com/ok", Host: "docs.example.com", Hydrated: true},
			{URL: "https://docs.example.com/warn", Host: "docs.example.com", Warning: "timed out"},
		},
		Warnings: []string{"mcp hydration partial timeout"},
	})
	if err != nil {
		t.Fatal(err)
	}
	err = table.Put(store.Record{
		ID:     "KW-DISABLED",
		State:  store.Found,
		Ticket: tickets.Ticket{Source: "jira", Key: "KW-DISABLED", Repo: "demo"},
	})
	if err != nil {
		t.Fatal(err)
	}

	status := &passStatus{p: page.Passes{Every: time.Minute}}
	stop, err := e.startPage("127.0.0.1:0", o, q, status, make(chan func() bool, 1), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	link, err := readSecret(filepath.Join(e.stateRoot, pageURLFile))
	if err != nil {
		t.Fatal(err)
	}

	resp, err := http.Get(link + "api/records/KW-1")
	if err != nil {
		t.Fatal(err)
	}
	rawBody, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/records/KW-1 = %d, %v", resp.StatusCode, err)
	}
	bodyStr := string(rawBody)
	for _, want := range []string{
		`"state":"warn"`,
		`1 item · 1 file`,
		`1/2 · warn`,
		`warning`,
		`FULL-STAGED-DISC-TAIL`,
	} {
		if !strings.Contains(bodyStr, want) {
			t.Errorf("/api/records/KW-1 missing %q:\n%s", want, bodyStr)
		}
	}

	// Ticket-mode MCP with a 0-link bundle stays pending on Found instead of skipping as "no links".
	err = ctxStore.Save("KW-TICKET", ctxbundle.Bundle{
		Version:  1,
		RecordID: "KW-TICKET",
		Items:    []ctxbundle.Item{{ID: "c1", Kind: "comment", Source: "jira", Title: "Comment #1", Body: "trace id"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	err = table.Put(store.Record{
		ID:     "KW-TICKET",
		State:  store.Found,
		Ticket: tickets.Ticket{Source: "jira", Key: "KW-TICKET", Repo: "demo"},
	})
	if err != nil {
		t.Fatal(err)
	}
	respTicket, err := http.Get(link + "api/records/KW-TICKET")
	if err != nil {
		t.Fatal(err)
	}
	rawTicket, err := io.ReadAll(respTicket.Body)
	_ = respTicket.Body.Close()
	if err != nil || respTicket.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/records/KW-TICKET = %d, %v", respTicket.StatusCode, err)
	}
	if strings.Contains(string(rawTicket), "no links") || !strings.Contains(string(rawTicket), "pending") {
		t.Errorf("/api/records/KW-TICKET rendered wrong ticket-mode MCP state:\n%s", rawTicket)
	}

	// Nil Hydrate (and no CheckoutHydrator) reports disabled on records without a cached bundle.
	o.Hydrate = nil
	respDis, err := http.Get(link + "api/records/KW-DISABLED")
	if err != nil {
		t.Fatal(err)
	}
	rawDis, err := io.ReadAll(respDis.Body)
	_ = respDis.Body.Close()
	if err != nil || respDis.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/records/KW-DISABLED = %d, %v", respDis.StatusCode, err)
	}
	if !strings.Contains(string(rawDis), `disabled`) {
		t.Errorf("/api/records/KW-DISABLED missing disabled state when o.Hydrate is nil")
	}

	// CheckoutHydrator on Triager keeps hydration enabled even when o.Hydrate is nil.
	o.Triager = &planner.Agy{Hydrate: func(context.Context, planner.HydrateRequest) (*ctxbundle.Bundle, *planner.StageRun, string, error) {
		return nil, nil, "", nil
	}}
	if !hydrationEnabled(o) {
		t.Fatal("hydrationEnabled = false with CheckoutHydrator on Triager")
	}
}
