package orchestrator

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
	"github.com/jkjamies/agy-sdlc/internal/planner/planner"
	"github.com/jkjamies/agy-sdlc/internal/platform/lock"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

type asyncModelMock struct {
	mu           sync.Mutex
	active       int
	maxActive    int
	started      map[string]chan struct{}
	ctxs         map[string]context.Context
	release      chan struct{}
	releaseByID  map[string]chan struct{}
	ignoreCancel bool

	routeFn  func(ctx context.Context, in planner.Input, repos []repoconfig.Config) ([]string, error)
	triageFn func(ctx context.Context, in planner.Input) (Triage, error)
	planFn   func(ctx context.Context, in planner.Input) (string, []string, error)
}

func newAsyncModelMock() *asyncModelMock {
	return &asyncModelMock{
		started:     make(map[string]chan struct{}),
		ctxs:        make(map[string]context.Context),
		releaseByID: make(map[string]chan struct{}),
	}
}

func (m *asyncModelMock) enter(ctx context.Context, key string) {
	m.mu.Lock()
	m.active++
	if m.active > m.maxActive {
		m.maxActive = m.active
	}
	ch, ok := m.started[key]
	if !ok {
		ch = make(chan struct{})
		m.started[key] = ch
	}
	m.ctxs[key] = ctx
	gate := m.releaseByID[key]
	globalGate := m.release
	m.mu.Unlock()

	closeOnce(ch)
	if globalGate != nil {
		if m.ignoreCancel {
			<-globalGate
		} else {
			select {
			case <-globalGate:
			case <-ctx.Done():
			}
		}
	}
	if gate != nil {
		if m.ignoreCancel {
			<-gate
		} else {
			select {
			case <-gate:
			case <-ctx.Done():
			}
		}
	}
}

func (m *asyncModelMock) leave() {
	m.mu.Lock()
	m.active--
	m.mu.Unlock()
}

func (m *asyncModelMock) Route(c context.Context, in planner.Input, repos []repoconfig.Config) ([]string, error) {
	m.enter(c, "route:"+in.ID)
	defer m.leave()
	if m.routeFn != nil {
		return m.routeFn(c, in, repos)
	}
	if len(repos) > 0 {
		return []string{repos[0].Name}, nil
	}
	return nil, nil
}

func (m *asyncModelMock) Triage(c context.Context, in planner.Input) (Triage, error) {
	m.enter(c, "triage:"+in.ID)
	defer m.leave()
	if m.triageFn != nil {
		return m.triageFn(c, in)
	}
	if !m.ignoreCancel && c.Err() != nil {
		return Triage{}, c.Err()
	}
	return Triage{Workable: true, Kind: "bugfix", Risk: "low", Reason: "looks workable"}, nil
}

func (m *asyncModelMock) Plan(c context.Context, in planner.Input) (string, error) {
	plan, _, err := m.GrillPlan(c, in)
	return plan, err
}

func (m *asyncModelMock) GrillPlan(c context.Context, in planner.Input) (string, []string, error) {
	m.enter(c, "plan:"+in.ID)
	defer m.leave()
	if m.planFn != nil {
		return m.planFn(c, in)
	}
	if !m.ignoreCancel && c.Err() != nil {
		return "", nil, c.Err()
	}
	return "1. Edit handler.go\n2. Add test", nil, nil
}

func (m *asyncModelMock) waitStarted(t *testing.T, key string) {
	t.Helper()
	waitUntil(t, func() bool {
		m.mu.Lock()
		ch := m.started[key]
		m.mu.Unlock()
		if ch == nil {
			return false
		}
		select {
		case <-ch:
			return true
		default:
			return false
		}
	}, "timed out waiting for "+key+" to start")
}

func (m *asyncModelMock) ctxFor(t *testing.T, key string) context.Context {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.ctxs[key]
	if c == nil {
		t.Fatalf("missing ctx for %s", key)
	}
	return c
}

func (m *asyncModelMock) maxConcurrentSeen() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.maxActive
}

func (m *asyncModelMock) resetStats(release chan struct{}) {
	m.mu.Lock()
	m.maxActive = 0
	m.release = release
	m.mu.Unlock()
}

func (m *asyncModelMock) clearGate(key string) {
	m.mu.Lock()
	delete(m.releaseByID, key)
	m.mu.Unlock()
}

func closeOnce(ch chan struct{}) {
	select {
	case <-ch:
	default:
		close(ch)
	}
}

func waitUntil(t *testing.T, fn func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("%s", msg)
}

func recordState(t *testing.T, dir store.Dir, id string) store.Record {
	t.Helper()
	r, ok, err := dir.Get(id)
	if err != nil || !ok {
		t.Fatalf("Get(%s) = %v, %v", id, ok, err)
	}
	return r
}

func TestNewModelPoolClampsBounds(t *testing.T) {
	t.Parallel()
	if p := NewModelPool(0); p.limit != defaultModelConcurrency {
		t.Fatalf("NewModelPool(0).limit = %d, want %d", p.limit, defaultModelConcurrency)
	}
	if p := NewModelPool(-5); p.limit != defaultModelConcurrency {
		t.Fatalf("NewModelPool(-5).limit = %d, want %d", p.limit, defaultModelConcurrency)
	}
	if p := NewModelPool(4); p.limit != 4 {
		t.Fatalf("NewModelPool(4).limit = %d, want 4", p.limit)
	}
	if p := NewModelPool(99); p.limit != maxModelConcurrency {
		t.Fatalf("NewModelPool(99).limit = %d, want %d", p.limit, maxModelConcurrency)
	}
}

func TestAsyncPoolTicksImmediatelyRunsTriageAndPlanConcurrentlyAndWakes(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.src.tickets = map[string]tickets.Ticket{
		"KW-1": {Source: "jira", Key: "KW-1", Title: "One", Body: "B1", Repo: "kodalitywasm"},
		"KW-2": {Source: "jira", Key: "KW-2", Title: "Two", Body: "B2", Repo: "kodalitywasm"},
		"KW-3": {Source: "jira", Key: "KW-3", Title: "Three", Body: "B3", Repo: "kodalitywasm"},
	}

	mock := newAsyncModelMock()
	triageGate := make(chan struct{})
	mock.release = triageGate

	pool := NewModelPool(3)
	defer pool.Close()
	var wakes atomic.Int32
	pool.SetWake(func() { wakes.Add(1) })

	e.o.Pool = pool
	e.o.Triager = mock
	e.o.Planner = mock
	e.o.NeedsApproval = nil

	// Tick 1: intakes all 3 tickets and submits Triage without blocking.
	doneTick := make(chan error, 1)
	go func() { doneTick <- e.o.Tick(ctx) }()
	select {
	case err := <-doneTick:
		if err != nil {
			t.Fatalf("Tick 1 = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Tick 1 blocked waiting on Triage")
	}

	for _, id := range []string{"KW-1", "KW-2", "KW-3"} {
		mock.waitStarted(t, "triage:"+id)
		if !pool.InFlight(id) {
			t.Fatalf("%s not InFlight during triage", id)
		}
		if r := recordState(t, e.table, id); r.State != store.Found {
			t.Fatalf("%s state = %s, want found", id, r.State)
		}
	}
	if mock.maxConcurrentSeen() < 2 {
		t.Fatalf("triage maxConcurrentSeen = %d, want >= 2", mock.maxConcurrentSeen())
	}

	planGate := make(chan struct{})
	mock.resetStats(planGate)
	close(triageGate)
	waitUntil(t, func() bool { return wakes.Load() >= 3 }, "expected 3 wake calls after triage")

	// Tick 2: drains triage results to Triaged and submits concurrent GrillPlan on the same Tick.
	go func() { doneTick <- e.o.Tick(ctx) }()
	select {
	case err := <-doneTick:
		if err != nil {
			t.Fatalf("Tick 2 = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Tick 2 blocked waiting on GrillPlan")
	}

	for _, id := range []string{"KW-1", "KW-2", "KW-3"} {
		mock.waitStarted(t, "plan:"+id)
		if !pool.InFlight(id) {
			t.Fatalf("%s not InFlight during plan", id)
		}
		if r := recordState(t, e.table, id); r.State != store.Triaged {
			t.Fatalf("%s state = %s, want triaged", id, r.State)
		}
	}
	if mock.maxConcurrentSeen() < 2 {
		t.Fatalf("plan maxConcurrentSeen = %d, want >= 2", mock.maxConcurrentSeen())
	}

	close(planGate)
	waitUntil(t, func() bool { return wakes.Load() >= 6 }, "expected 3 more wake calls after planning")

	// Tick 3: drains plan results through Planned to Queued in the same Tick.
	e.tick(t)
	for _, id := range []string{"KW-1", "KW-2", "KW-3"} {
		r := recordState(t, e.table, id)
		if r.State != store.Queued {
			t.Fatalf("%s state = %s (%s), want queued", id, r.State, r.Reason)
		}
		if r.Task.Plan == "" {
			t.Fatalf("%s queued without Plan", id)
		}
	}
}

func TestAsyncPoolAllowsNewIntakeAndBetweenPassActionsWhileModelRuns(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tk3 := tickets.Ticket{Source: "jira", Key: "KW-3", URL: "https://x.atlassian.net/browse/KW-3", Title: "Approve me", Body: "Body", Repo: "kodalitywasm"}
	e.src.tickets = map[string]tickets.Ticket{
		"KW-1": {Source: "jira", Key: "KW-1", Title: "Planning now", Body: "B1", Repo: "kodalitywasm"},
		"KW-3": tk3,
	}
	err := e.table.Put(store.Record{
		ID:      "KW-3",
		Source:  "jira",
		State:   store.Approval,
		Ticket:  tk3,
		AskedAt: e.o.Now(),
		Plan:    "1. Do it",
	})
	if err != nil {
		t.Fatal(err)
	}
	err = e.table.Put(store.Record{
		ID:     "KW-4",
		Source: "jira",
		State:  store.Published,
		PR:     77,
		Ticket: tickets.Ticket{Source: "jira", Key: "KW-4", Title: "Drop me", Repo: "kodalitywasm"},
	})
	if err != nil {
		t.Fatal(err)
	}

	mock := newAsyncModelMock()
	planGate := make(chan struct{})
	mock.releaseByID["plan:KW-1"] = planGate
	defer closeOnce(planGate)

	pool := NewModelPool(3)
	defer pool.Close()
	e.o.Pool = pool
	e.o.Triager = mock
	e.o.Planner = mock

	// Triage KW-1 synchronously vs async: Tick 1 starts Triage(KW-1), wait until it completes and Tick 2 starts GrillPlan(KW-1).
	var wakes atomic.Int32
	pool.SetWake(func() { wakes.Add(1) })
	e.tick(t)
	waitUntil(t, func() bool { return wakes.Load() >= 1 }, "triage KW-1")
	e.tick(t)
	mock.waitStarted(t, "plan:KW-1")

	// While KW-1's GrillPlan is blocked, intake a new ticket KW-2 and execute between-pass actions.
	e.src.tickets["KW-2"] = tickets.Ticket{Source: "jira", Key: "KW-2", Title: "New urgent ticket", Body: "B2", Repo: "kodalitywasm"}
	e.tick(t)
	if r := recordState(t, e.table, "KW-2"); r.State != store.Found {
		t.Fatalf("KW-2 state = %s, want found while KW-1 plans", r.State)
	}

	if _, err := e.o.Approve("KW-3"); err != nil {
		t.Fatalf("Approve(KW-3) while GrillPlan runs: %v", err)
	}
	if _, err := e.o.Drop(ctx, "KW-4"); err != nil {
		t.Fatalf("Drop(KW-4) while GrillPlan runs: %v", err)
	}
	if _, err := e.o.Pause("KW-1"); err != nil {
		t.Fatalf("Pause(KW-1) while GrillPlan runs: %v", err)
	}
	if pool.InFlight("KW-1") {
		t.Fatal("KW-1 stayed InFlight after Pause")
	}
	if err := mock.ctxFor(t, "plan:KW-1").Err(); !errors.Is(err, context.Canceled) {
		t.Fatalf("plan:KW-1 ctx err = %v, want Canceled", err)
	}
}

func TestAsyncPoolSlotSaturationPauseAndErrors(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.src.tickets = map[string]tickets.Ticket{
		"KW-1": {Source: "jira", Key: "KW-1", Title: "One", Body: "B1", Repo: "kodalitywasm"},
		"KW-2": {Source: "jira", Key: "KW-2", Title: "Two", Body: "B2", Repo: "kodalitywasm"},
		"KW-3": {Source: "jira", Key: "KW-3", Title: "Three", Body: "B3", Repo: "kodalitywasm"},
	}

	mock := newAsyncModelMock()
	g1 := make(chan struct{})
	g2 := make(chan struct{})
	g3 := make(chan struct{})
	mock.releaseByID["triage:KW-1"] = g1
	mock.releaseByID["triage:KW-2"] = g2
	mock.releaseByID["triage:KW-3"] = g3
	defer closeOnce(g1)
	defer closeOnce(g2)
	defer closeOnce(g3)

	paused := false
	pool := NewModelPool(2)
	defer pool.Close()
	var wakes atomic.Int32
	pool.SetWake(func() { wakes.Add(1) })
	e.o.Pool = pool
	e.o.Paused = func() bool { return paused }
	e.o.Triager = mock
	e.o.Planner = mock

	// Pass 1: 2 of 3 enter InFlight, 3rd stays in Found without Failures++ or modelDown.
	e.tick(t)
	waitUntil(t, func() bool {
		inFlight := 0
		for _, id := range []string{"KW-1", "KW-2", "KW-3"} {
			if pool.InFlight(id) {
				inFlight++
			}
		}
		return inFlight == 2
	}, "expected exactly 2 slots active")
	if r3 := recordState(t, e.table, "KW-3"); r3.State != store.Found || r3.Failures != 0 {
		// Wait: KW-1/KW-2/KW-3 map order may pick any 2 of 3; check all 3 have Failures == 0 and !modelDown.
		t.Fatalf("unexpected failure on %+v", r3)
	}
	if e.o.modelDown {
		t.Fatal("slot saturation set modelDown")
	}
	var activeIDs, waitingIDs []string
	for _, id := range []string{"KW-1", "KW-2", "KW-3"} {
		r := recordState(t, e.table, id)
		if r.Failures != 0 {
			t.Fatalf("%s Failures = %d, want 0", id, r.Failures)
		}
		if pool.InFlight(id) {
			activeIDs = append(activeIDs, id)
		} else {
			waitingIDs = append(waitingIDs, id)
		}
	}
	if len(activeIDs) != 2 || len(waitingIDs) != 1 {
		t.Fatalf("active=%v waiting=%v", activeIDs, waitingIDs)
	}

	// Pause queue and release one active triage call: collectModels drains it to Triaged,
	// but paused prevents starting both GrillPlan and the 3rd ticket.
	paused = true
	releasedID := activeIDs[0]
	if releasedID == "KW-1" {
		close(g1)
	} else if releasedID == "KW-2" {
		close(g2)
	} else {
		close(g3)
	}
	waitUntil(t, func() bool { return wakes.Load() >= 1 }, "wake after pause release")
	e.tick(t)
	if r := recordState(t, e.table, releasedID); r.State != store.Triaged {
		t.Fatalf("%s after drain while paused = %s, want triaged", releasedID, r.State)
	}
	if pool.InFlight(releasedID) || pool.InFlight(waitingIDs[0]) {
		t.Fatalf("pause did not gate new submissions: released=%v waiting=%v", pool.InFlight(releasedID), pool.InFlight(waitingIDs[0]))
	}
	paused = false

	// Close remaining triage gates and verify lock.ErrBusy + permanent failure accounting in async mode.
	closeOnce(g1)
	closeOnce(g2)
	closeOnce(g3)
	waitUntil(t, func() bool { return !pool.InFlight(activeIDs[1]) }, "remaining triage finish")

	e2 := newEnv(t)
	var failErr error = lock.ErrBusy
	var mu sync.Mutex
	e2.o.Pool = NewModelPool(1)
	defer e2.o.Pool.Close()
	var w2 atomic.Int32
	e2.o.Pool.SetWake(func() { w2.Add(1) })
	triageMock := newAsyncModelMock()
	triageMock.triageFn = func(context.Context, planner.Input) (Triage, error) {
		mu.Lock()
		defer mu.Unlock()
		return Triage{}, failErr
	}
	e2.o.Triager = triageMock

	// lock.ErrBusy does not increment Failures or set modelDown.
	e2.tick(t)
	waitUntil(t, func() bool { return w2.Load() >= 1 }, "ErrBusy completion")
	e2.tick(t)
	if r := recordState(t, e2.table, "KW-12"); r.State != store.Found || r.Failures != 0 || e2.o.modelDown {
		t.Fatalf("after ErrBusy = %+v, modelDown=%v", r, e2.o.modelDown)
	}

	// Normal failure increments Failures and stops at stepFailures without leaking into Waiting prematurely.
	// Note the drain tick for ErrBusy above already submitted the next in-flight Triage.
	waitUntil(t, func() bool { return w2.Load() >= 2 }, "post-ErrBusy run completion")
	mu.Lock()
	failErr = errors.New("model exploded")
	mu.Unlock()
	base := int(w2.Load())
	if err := e2.o.Tick(ctx); err != nil {
		t.Fatalf("drain post-ErrBusy tick = %v", err)
	}
	for i := 1; i <= stepFailures; i++ {
		wantWakes := base + i
		waitUntil(t, func() bool { return int(w2.Load()) >= wantWakes }, "failure completion")
		if err := e2.o.Tick(ctx); err == nil {
			t.Fatalf("drain tick %d expected model error", i)
		}
		if i < stepFailures {
			if r := recordState(t, e2.table, "KW-12"); r.State != store.Found || r.Failures != i {
				t.Fatalf("after failure %d = %s, failures=%d", i, r.State, r.Failures)
			}
		}
	}
	if r := recordState(t, e2.table, "KW-12"); r.State != store.Waiting || r.Failures != 0 {
		t.Fatalf("after %d failures = %+v, want Waiting", stepFailures, r)
	}
}

func TestAsyncPoolStaleDiscardOnTicketChangeUnlabelAndRouteFanOut(t *testing.T) {
	t.Parallel()
	t.Run("unlabel closes and cancels context in found and triaged", func(t *testing.T) {
		e := newEnv(t)
		mock := newAsyncModelMock()
		gate := make(chan struct{})
		mock.release = gate
		defer closeOnce(gate)

		pool := NewModelPool(2)
		defer pool.Close()
		e.o.Pool = pool
		e.o.Triager = mock
		e.o.Planner = mock

		e.tick(t)
		mock.waitStarted(t, "triage:KW-12")
		delete(e.src.tickets, "KW-12")
		e.tick(t)

		if r := recordState(t, e.table, "KW-12"); r.State != store.Closed {
			t.Fatalf("unlabeled Found record = %s, want closed", r.State)
		}
		if err := mock.ctxFor(t, "triage:KW-12").Err(); !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled Found ctx err = %v, want Canceled", err)
		}

		// Now test unlabel during in-flight GrillPlan on a Triaged record.
		e2 := newEnv(t)
		m2 := newAsyncModelMock()
		g2 := make(chan struct{})
		m2.release = g2
		defer closeOnce(g2)
		err := e2.table.Put(store.Record{
			ID:     "KW-12",
			Source: "jira",
			State:  store.Triaged,
			Kind:   "bugfix",
			Risk:   "low",
			Ticket: e2.src.tickets["KW-12"],
		})
		if err != nil {
			t.Fatal(err)
		}
		p2 := NewModelPool(2)
		defer p2.Close()
		e2.o.Pool = p2
		e2.o.Planner = m2

		e2.tick(t)
		m2.waitStarted(t, "plan:KW-12")
		delete(e2.src.tickets, "KW-12")
		e2.tick(t)

		if r := recordState(t, e2.table, "KW-12"); r.State != store.Closed {
			t.Fatalf("unlabeled Triaged record = %s, want closed", r.State)
		}
		if err := m2.ctxFor(t, "plan:KW-12").Err(); !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled Triaged ctx err = %v, want Canceled", err)
		}
	})

	t.Run("stale result discarded on ticket edit", func(t *testing.T) {
		e := newEnv(t)
		mock := newAsyncModelMock()
		mock.ignoreCancel = true
		gate1 := make(chan struct{})
		var calls atomic.Int32
		mock.planFn = func(_ context.Context, in planner.Input) (string, []string, error) {
			n := calls.Add(1)
			if n == 1 {
				<-gate1
				return "stale plan", nil, nil
			}
			return "fresh plan for " + in.Title, nil, nil
		}
		err := e.table.Put(store.Record{
			ID:     "KW-12",
			Source: "jira",
			State:  store.Triaged,
			Kind:   "bugfix",
			Risk:   "low",
			Ticket: e.src.tickets["KW-12"],
		})
		if err != nil {
			t.Fatal(err)
		}

		pool := NewModelPool(2)
		defer pool.Close()
		var wakes atomic.Int32
		pool.SetWake(func() { wakes.Add(1) })
		e.o.Pool = pool
		e.o.Triager = mock
		e.o.Planner = mock

		e.tick(t)
		mock.waitStarted(t, "plan:KW-12")

		// Edit ticket externally and queue a fresh record state in table while plan 1 returns a stale result.
		tk := e.src.tickets["KW-12"]
		tk.Title = "Updated title"
		e.src.tickets["KW-12"] = tk
		rec := recordState(t, e.table, "KW-12")
		rec.Ticket = tk
		if err := e.table.Put(rec); err != nil {
			t.Fatal(err)
		}
		close(gate1)
		waitUntil(t, func() bool { return wakes.Load() >= 1 }, "stale plan finished")

		// Drain rejects stale plan, stays Triaged, and re-submits with Updated title in the same Tick.
		e.tick(t)
		if r := recordState(t, e.table, "KW-12"); r.State != store.Triaged || r.Plan != "" {
			t.Fatalf("after stale discard = %+v, want Triaged with empty Plan", r)
		}
		waitUntil(t, func() bool { return wakes.Load() >= 2 }, "fresh plan finished")
		e.tick(t)
		if r := recordState(t, e.table, "KW-12"); r.State != store.Queued || r.Plan != "fresh plan for Updated title" {
			t.Fatalf("after fresh plan = %+v", r)
		}
	})

	t.Run("async routing multi-repo fanout and unrouted wait", func(t *testing.T) {
		e := newEnv(t)
		e.src.tickets = map[string]tickets.Ticket{
			"KW-1": {Source: "jira", Key: "KW-1", Title: "Span two", Body: "Need both", Unrouted: "name a repo"},
			"KW-2": {Source: "jira", Key: "KW-2", Title: "Ambiguous", Body: "No idea", Unrouted: "name a repo"},
		}
		e.o.RepoList = func() ([]repoconfig.Config, error) {
			return []repoconfig.Config{
				{Name: "repoA", CloneURL: "https://github.com/o/a.git", BaseBranch: "main"},
				{Name: "repoB", CloneURL: "https://github.com/o/b.git", BaseBranch: "main"},
			}, nil
		}
		e.o.Repos = func(name string) (repoconfig.Config, error) {
			return repoconfig.Config{Name: name, CloneURL: "https://github.com/o/" + name + ".git", BaseBranch: "main", Budget: task.Budget{MaxTokens: 750_000}}, nil
		}

		mock := newAsyncModelMock()
		mock.routeFn = func(_ context.Context, in planner.Input, _ []repoconfig.Config) ([]string, error) {
			if in.ID == "KW-1" {
				return []string{"repoA", "repoB"}, nil
			}
			return nil, nil
		}
		pool := NewModelPool(2)
		defer pool.Close()
		var wakes atomic.Int32
		pool.SetWake(func() { wakes.Add(1) })
		e.o.Pool = pool
		e.o.Triager = mock
		e.o.Planner = mock
		e.o.NeedsApproval = nil

		e.tick(t)
		waitUntil(t, func() bool { return wakes.Load() >= 2 }, "both routed")
		e.tick(t)

		r1 := recordState(t, e.table, "KW-1")
		if r1.State != store.Triaged || r1.Ticket.Repo != "repoA" {
			t.Fatalf("KW-1 = %+v, want triaged on repoA", r1)
		}
		childID := RecordIDForRepo(e.src.tickets["KW-1"], "repoB")
		rc := recordState(t, e.table, childID)
		if rc.State != store.Found || rc.Ticket.Repo != "repoB" {
			t.Fatalf("child %s = %+v, want found on repoB", childID, rc)
		}
		r2 := recordState(t, e.table, "KW-2")
		if r2.State != store.Waiting || !strings.Contains(r2.Reason, "name a repo") {
			t.Fatalf("KW-2 = %+v, want waiting unrouted", r2)
		}
	})
}

func TestAsyncPoolCancelInFoundAndTriagedAndCloseWait(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	mock := newAsyncModelMock()
	gate := make(chan struct{})
	mock.release = gate
	defer closeOnce(gate)

	pool := NewModelPool(2)
	e.o.Pool = pool
	e.o.Triager = mock
	e.o.Planner = mock

	// Pause during Found -> Waiting ("paused by the owner"), Failures=0, Retry -> Found.
	e.tick(t)
	mock.waitStarted(t, "triage:KW-12")
	said, err := e.o.Pause("KW-12")
	if err != nil || !strings.Contains(said, "paused") {
		t.Fatalf("Pause(Found) = %q, %v", said, err)
	}
	if err := mock.ctxFor(t, "triage:KW-12").Err(); !errors.Is(err, context.Canceled) {
		t.Fatalf("paused Found ctx err = %v", err)
	}
	r := recordState(t, e.table, "KW-12")
	if r.State != store.Waiting || r.Reason != "paused by the owner" || r.Failures != 0 {
		t.Fatalf("after Pause(Found) = %+v", r)
	}
	if err := e.o.Retry("KW-12"); err != nil {
		t.Fatalf("Retry after Pause = %v", err)
	}
	if r := recordState(t, e.table, "KW-12"); r.State != store.Found {
		t.Fatalf("after Retry = %s, want found", r.State)
	}

	// Pause during Triaged -> Waiting ("paused by the owner"), Failures=0.
	close(gate)
	mock.resetStats(nil)
	planGate := make(chan struct{})
	mock.releaseByID["plan:KW-12"] = planGate
	var wakes atomic.Int32
	pool.SetWake(func() { wakes.Add(1) })

	e.tick(t)
	waitUntil(t, func() bool { return wakes.Load() >= 1 }, "triage retry done")
	e.tick(t)
	mock.waitStarted(t, "plan:KW-12")
	if _, err := e.o.Pause("KW-12"); err != nil {
		t.Fatalf("Pause(Triaged) = %v", err)
	}
	if err := mock.ctxFor(t, "plan:KW-12").Err(); !errors.Is(err, context.Canceled) {
		t.Fatalf("paused Triaged ctx err = %v", err)
	}
	if r := recordState(t, e.table, "KW-12"); r.State != store.Waiting || r.Reason != "paused by the owner" || r.Failures != 0 {
		t.Fatalf("after Pause(Triaged) = %+v", r)
	}
	closeOnce(planGate)

	// Close waits for active goroutines to exit after cancelling their contexts.
	if err := e.o.Retry("KW-12"); err != nil {
		t.Fatal(err)
	}
	shutdownGate := make(chan struct{})
	exited := make(chan struct{})
	shutdownMock := newAsyncModelMock()
	shutdownMock.triageFn = func(c context.Context, _ planner.Input) (Triage, error) {
		close(shutdownGate)
		<-c.Done()
		time.Sleep(20 * time.Millisecond)
		close(exited)
		return Triage{}, c.Err()
	}
	e.o.Triager = shutdownMock
	e.tick(t)
	<-shutdownGate
	pool.Close()
	select {
	case <-exited:
	default:
		t.Fatal("Pool.Close returned before active model goroutine exited")
	}
}

func TestSynchronousPassIntactWhenPoolIsNil(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	mock := newAsyncModelMock()
	e.o.Pool = nil
	e.o.Triager = mock
	e.o.Planner = mock
	e.o.NeedsApproval = nil

	// Without Pool, each Tick synchronously steps Found -> Triaged -> Planned -> Queued.
	e.tick(t)
	if r := recordState(t, e.table, "KW-12"); r.State != store.Triaged {
		t.Fatalf("Tick 1 state = %s, want triaged", r.State)
	}
	e.tick(t)
	if r := recordState(t, e.table, "KW-12"); r.State != store.Planned {
		t.Fatalf("Tick 2 state = %s, want planned", r.State)
	}
	e.tick(t)
	if r := recordState(t, e.table, "KW-12"); r.State != store.Queued {
		t.Fatalf("Tick 3 state = %s, want queued", r.State)
	}
}

type plainPlannerMock struct {
	plan string
	err  error
}

func (m plainPlannerMock) Plan(context.Context, planner.Input) (string, error) {
	return m.plan, m.err
}

func TestModelPoolUnitBranches(t *testing.T) {
	t.Parallel()
	pool := NewModelPool(1)
	defer pool.Close()

	rec := store.Record{
		ID:     "KW-1",
		State:  store.Found,
		Ticket: tickets.Ticket{Source: "jira", Key: "KW-1", Title: "T", Body: "B", Repo: "repoA", Labels: []string{"l1"}, Repos: []string{"repoA"}},
	}
	if pool.SubmitFound(ctx, rec, nil, nil, nil) {
		t.Fatal("SubmitFound with nil triager succeeded")
	}
	if pool.SubmitPlan(ctx, rec, nil) {
		t.Fatal("SubmitPlan with nil planner succeeded")
	}

	// Plain Planner (without Griller) succeeds and fails through runPlan.
	var wakes atomic.Int32
	pool.SetWake(func() { wakes.Add(1) })
	if !pool.SubmitPlan(ctx, rec, plainPlannerMock{plan: "1. Do work"}) {
		t.Fatal("SubmitPlan plain planner failed")
	}
	waitUntil(t, func() bool { return wakes.Load() >= 1 }, "plain plan")
	res := pool.Drain()
	if len(res) != 1 || res[0].plan != "1. Do work" || res[0].err != nil {
		t.Fatalf("plain plan drain = %+v", res)
	}

	if !pool.SubmitPlan(ctx, rec, plainPlannerMock{err: errors.New("plan err")}) {
		t.Fatal("SubmitPlan error case failed to submit")
	}
	waitUntil(t, func() bool { return wakes.Load() >= 2 }, "plain plan error")
	res = pool.Drain()
	if len(res) != 1 || res[0].err == nil {
		t.Fatalf("plain plan error drain = %+v", res)
	}

	// Duplicate SubmitFound and slot saturation on SubmitPlan.
	mock := newAsyncModelMock()
	gate := make(chan struct{})
	mock.release = gate
	if !pool.SubmitFound(ctx, rec, nil, nil, mock) {
		t.Fatal("SubmitFound initial failed")
	}
	mock.waitStarted(t, "triage:KW-1")
	if pool.SubmitFound(ctx, rec, nil, nil, mock) {
		t.Fatal("duplicate SubmitFound succeeded")
	}
	rec2 := rec
	rec2.ID = "KW-2"
	if pool.SubmitPlan(ctx, rec2, mock) {
		t.Fatal("SubmitPlan succeeded while pool full")
	}
	close(gate)
	waitUntil(t, func() bool { return wakes.Load() >= 3 }, "blocked triage finish")
	_ = pool.Drain()

	// Route error and all-claimed routed repos short-circuit before Triage.
	unrouted := rec
	unrouted.Ticket.Repo = ""
	unrouted.Ticket.Repos = nil
	cands := []repoconfig.Config{{Name: "repoA"}, {Name: "repoB"}}
	routeErrMock := newAsyncModelMock()
	routeErrMock.routeFn = func(context.Context, planner.Input, []repoconfig.Config) ([]string, error) {
		return nil, errors.New("route failed")
	}
	if !pool.SubmitFound(ctx, unrouted, cands, nil, routeErrMock) {
		t.Fatal("SubmitFound route error submit failed")
	}
	waitUntil(t, func() bool { return wakes.Load() >= 4 }, "route error")
	res = pool.Drain()
	if len(res) != 1 || res[0].err == nil {
		t.Fatalf("route error drain = %+v", res)
	}

	triageCalled := false
	allClaimedMock := newAsyncModelMock()
	allClaimedMock.routeFn = func(context.Context, planner.Input, []repoconfig.Config) ([]string, error) {
		return []string{"repoA", "repoB"}, nil
	}
	allClaimedMock.triageFn = func(context.Context, planner.Input) (Triage, error) {
		triageCalled = true
		return Triage{}, nil
	}
	claimed := map[string]bool{"repoa": true, "repob": true, "ignored": false}
	if !pool.SubmitFound(ctx, unrouted, cands, claimed, allClaimedMock) {
		t.Fatal("SubmitFound all-claimed submit failed")
	}
	waitUntil(t, func() bool { return wakes.Load() >= 5 }, "all-claimed route")
	res = pool.Drain()
	if triageCalled || len(res) != 1 || len(res[0].routed) != 2 || res[0].err != nil {
		t.Fatalf("all-claimed drain = %+v, triageCalled=%v", res, triageCalled)
	}

	// Closed pool refuses both SubmitFound and SubmitPlan.
	pool.Close()
	if pool.SubmitFound(ctx, rec, nil, nil, mock) {
		t.Fatal("SubmitFound after Close succeeded")
	}
	if pool.SubmitPlan(ctx, rec, mock) {
		t.Fatal("SubmitPlan after Close succeeded")
	}

	// Snapshot, claimed, and routing helpers.
	baseSnap := snapshotTicket(rec.Ticket)
	if !sameTicketSnapshot(baseSnap, snapshotTicket(rec.Ticket)) {
		t.Fatal("identical snapshot reported different")
	}
	diffTitle := baseSnap
	diffTitle.Title = "Other"
	diffBody := baseSnap
	diffBody.Body = "Other"
	diffRepo := baseSnap
	diffRepo.Repo = "repoB"
	diffLabels := baseSnap
	diffLabels.Labels = []string{"l2"}
	diffComponents := baseSnap
	diffComponents.Components = []string{"c2"}
	diffRepos := baseSnap
	diffRepos.Repos = []string{"repoB"}
	for _, other := range []ticketSnapshot{diffTitle, diffBody, diffRepo, diffLabels, diffComponents, diffRepos} {
		if sameTicketSnapshot(baseSnap, other) {
			t.Fatalf("expected snapshot mismatch for %+v", other)
		}
	}

	if got := pickUnclaimedRepo(tickets.Ticket{Repo: "repoA"}, []string{"repoA", "repoB"}, nil); got != "repoA" {
		t.Fatalf("pickUnclaimedRepo preferred = %q, want repoA", got)
	}
	if got := pickUnclaimedRepo(tickets.Ticket{Repo: "repoA"}, []string{"repoA", "repoB"}, map[string]bool{"repoa": true}); got != "repoB" {
		t.Fatalf("pickUnclaimedRepo fallback = %q, want repoB", got)
	}
	if got := pickUnclaimedRepo(tickets.Ticket{Repo: "repoA"}, []string{"repoA"}, map[string]bool{"repoa": true}); got != "" {
		t.Fatalf("pickUnclaimedRepo all claimed = %q, want empty", got)
	}

	childRec := store.Record{ID: RecordIDForRepo(rec.Ticket, "repoB"), Ticket: rec.Ticket}
	if got := filterChildRoute(childRec, []string{"repoA", "repoB"}); len(got) != 1 || got[0] != "repoB" {
		t.Fatalf("filterChildRoute match = %v, want [repoB]", got)
	}
	if got := filterChildRoute(childRec, []string{"repoA"}); got != nil {
		t.Fatalf("filterChildRoute no match = %v, want nil", got)
	}
	if got := cloneClaimed(claimed); len(got) != 2 || !got["repoa"] || got["ignored"] {
		t.Fatalf("cloneClaimed = %v", got)
	}
}

func TestAsyncPoolEdgeBranches(t *testing.T) {
	t.Parallel()
	// 1. Nil Triager and Planner advance synchronously even when Pool is set.
	e := newEnv(t)
	pool := NewModelPool(2)
	defer pool.Close()
	e.o.Pool = pool
	e.o.NeedsApproval = nil
	e.tick(t)
	if r := recordState(t, e.table, "KW-12"); r.State != store.Triaged {
		t.Fatalf("nil Triager state = %s, want triaged", r.State)
	}
	e.tick(t)
	if r := recordState(t, e.table, "KW-12"); r.State != store.Planned {
		t.Fatalf("nil Planner state = %s, want planned", r.State)
	}
	e.tick(t)
	if r := recordState(t, e.table, "KW-12"); r.State != store.Queued {
		t.Fatalf("nil models final state = %s, want queued", r.State)
	}

	// 2. Non-workable triage moves to Declined; RepoList error increments Failures; Paused skips Found submit.
	e2 := newEnv(t)
	p2 := NewModelPool(2)
	defer p2.Close()
	var w2 atomic.Int32
	p2.SetWake(func() { w2.Add(1) })
	e2.o.Pool = p2
	declinedMock := newAsyncModelMock()
	declinedMock.triageFn = func(context.Context, planner.Input) (Triage, error) {
		return Triage{Workable: false, Reason: "duplicate"}, nil
	}
	e2.o.Triager = declinedMock
	e2.tick(t)
	waitUntil(t, func() bool { return w2.Load() >= 1 }, "declined triage")
	e2.tick(t)
	if r := recordState(t, e2.table, "KW-12"); r.State != store.Declined {
		t.Fatalf("non-workable state = %s, want declined", r.State)
	}

	e3 := newEnv(t)
	p3 := NewModelPool(2)
	defer p3.Close()
	e3.o.Pool = p3
	paused := true
	e3.o.Paused = func() bool { return paused }
	e3.o.Triager = newAsyncModelMock()
	e3.tick(t)
	if r := recordState(t, e3.table, "KW-12"); r.State != store.Found || p3.InFlight("KW-12") {
		t.Fatalf("paused Found = %+v, inFlight=%v", r, p3.InFlight("KW-12"))
	}
	paused = false
	tkUnrouted := e3.src.tickets["KW-12"]
	tkUnrouted.Repo = ""
	e3.src.tickets["KW-12"] = tkUnrouted
	rec3 := recordState(t, e3.table, "KW-12")
	rec3.Ticket = tkUnrouted
	err := e3.table.Put(rec3)
	if err != nil {
		t.Fatal(err)
	}
	e3.o.RepoList = func() ([]repoconfig.Config, error) { return nil, errors.New("repo list down") }
	if err := e3.o.Tick(ctx); err == nil {
		t.Fatal("expected RepoList error")
	}
	if r := recordState(t, e3.table, "KW-12"); r.Failures != 1 {
		t.Fatalf("RepoList failure count = %d, want 1", r.Failures)
	}

	// 3. Ticket edited while Found triage is in-flight cancels old call and restarts with updated ticket.
	e4 := newEnv(t)
	p4 := NewModelPool(2)
	defer p4.Close()
	var w4 atomic.Int32
	p4.SetWake(func() { w4.Add(1) })
	gate4 := make(chan struct{})
	defer closeOnce(gate4)
	m4 := newAsyncModelMock()
	m4.releaseByID["triage:KW-12"] = gate4
	e4.o.Pool = p4
	e4.o.Triager = m4
	e4.tick(t)
	m4.waitStarted(t, "triage:KW-12")
	firstTriageCtx := m4.ctxFor(t, "triage:KW-12")
	tk4 := e4.src.tickets["KW-12"]
	tk4.Title = "Edited in flight"
	e4.src.tickets["KW-12"] = tk4
	m4.clearGate("triage:KW-12")
	e4.tick(t)
	if err := firstTriageCtx.Err(); !errors.Is(err, context.Canceled) {
		t.Fatalf("edited Found cancel ctx = %v", err)
	}
	waitUntil(t, func() bool { return w4.Load() >= 1 }, "restarted triage finished")
	e4.tick(t)
	if r := recordState(t, e4.table, "KW-12"); r.State != store.Planned || r.Ticket.Title != "Edited in flight" {
		t.Fatalf("after Found in-flight edit = %+v", r)
	}

	// 4. Triaged label change, edit with repo switch, maxReplans, planning ErrBusy & permanent error.
	e5 := newEnv(t)
	p5 := NewModelPool(2)
	defer p5.Close()
	var w5 atomic.Int32
	p5.SetWake(func() { w5.Add(1) })
	m5 := newAsyncModelMock()
	planGate5 := make(chan struct{})
	m5.releaseByID["plan:KW-12"] = planGate5
	defer closeOnce(planGate5)
	rec5 := store.Record{
		ID:         "KW-12",
		Source:     "jira",
		State:      store.Triaged,
		Kind:       "bugfix",
		Risk:       "low",
		Discussion: []string{"Q1"},
		Ticket:     e5.src.tickets["KW-12"],
	}
	err = e5.table.Put(rec5)
	if err != nil {
		t.Fatal(err)
	}
	e5.o.Pool = p5
	e5.o.Planner = m5
	e5.tick(t)
	m5.waitStarted(t, "plan:KW-12")
	firstPlanCtx := m5.ctxFor(t, "plan:KW-12")

	// Label-only edit cancels in-flight plan, updates Ticket, and re-submits.
	tk5 := e5.src.tickets["KW-12"]
	tk5.Labels = []string{"urgent"}
	e5.src.tickets["KW-12"] = tk5
	m5.clearGate("plan:KW-12")
	e5.tick(t)
	if err := firstPlanCtx.Err(); !errors.Is(err, context.Canceled) {
		t.Fatalf("label-change cancel ctx = %v", err)
	}
	waitUntil(t, func() bool { return w5.Load() >= 1 }, "label-change replan finished")
	e5.tick(t)
	if r := recordState(t, e5.table, "KW-12"); r.State != store.Queued {
		t.Fatalf("after label replan = %+v", r)
	}

	// Edit in Triaged with repo change clears Discussion and returns to Found.
	rec5 = recordState(t, e5.table, "KW-12")
	rec5.Move(store.Triaged, "re-plan", e5.o.Now())
	rec5.Discussion = []string{"keep?"}
	err = e5.table.Put(rec5)
	if err != nil {
		t.Fatal(err)
	}
	tk5.Repo = "otherrepo"
	tk5.Repos = []string{"otherrepo"}
	e5.src.tickets["KW-12"] = tk5
	e5.tick(t)
	if r := recordState(t, e5.table, "KW-12"); r.State != store.Found || len(r.Discussion) != 0 {
		t.Fatalf("repo change in Triaged = %+v", r)
	}

	// Exceeding maxReplans in Triaged moves to Waiting.
	rec5 = recordState(t, e5.table, "KW-12")
	rec5.Move(store.Triaged, "try", e5.o.Now())
	rec5.Replans = maxReplans
	err = e5.table.Put(rec5)
	if err != nil {
		t.Fatal(err)
	}
	tk5.Title = "Too many edits"
	e5.src.tickets["KW-12"] = tk5
	e5.tick(t)
	if r := recordState(t, e5.table, "KW-12"); r.State != store.Waiting {
		t.Fatalf("maxReplans in Triaged = %+v, want Waiting", r)
	}

	// Planning Lock.ErrBusy does not increment Failures; real error hits stepFailures -> Waiting.
	e6 := newEnv(t)
	p6 := NewModelPool(1)
	defer p6.Close()
	var w6 atomic.Int32
	p6.SetWake(func() { w6.Add(1) })
	var planErr error = lock.ErrBusy
	var planMu sync.Mutex
	m6 := newAsyncModelMock()
	m6.planFn = func(context.Context, planner.Input) (string, []string, error) {
		planMu.Lock()
		defer planMu.Unlock()
		return "", nil, planErr
	}
	err = e6.table.Put(store.Record{ID: "KW-12", Source: "jira", State: store.Triaged, Kind: "bugfix", Risk: "low", Ticket: e6.src.tickets["KW-12"]})
	if err != nil {
		t.Fatal(err)
	}
	e6.o.Pool = p6
	e6.o.Planner = m6
	e6.tick(t)
	waitUntil(t, func() bool { return w6.Load() >= 1 }, "plan ErrBusy")
	e6.tick(t)
	if r := recordState(t, e6.table, "KW-12"); r.State != store.Triaged || r.Failures != 0 {
		t.Fatalf("plan ErrBusy = %+v", r)
	}
	waitUntil(t, func() bool { return w6.Load() >= 2 }, "post-ErrBusy plan run")
	planMu.Lock()
	planErr = errors.New("plan exploded")
	planMu.Unlock()
	base6 := int(w6.Load())
	if err := e6.o.Tick(ctx); err != nil {
		t.Fatalf("drain post-ErrBusy plan tick = %v", err)
	}
	for i := 1; i <= stepFailures; i++ {
		wantW := base6 + i
		waitUntil(t, func() bool { return int(w6.Load()) >= wantW }, "plan failure completion")
		if err := e6.o.Tick(ctx); err == nil {
			t.Fatalf("plan drain tick %d expected error", i)
		}
	}
	if r := recordState(t, e6.table, "KW-12"); r.State != store.Waiting || r.Failures != 0 {
		t.Fatalf("plan %d failures = %+v, want Waiting", stepFailures, r)
	}

	// 5. plannedReason variants and modelResultMatches / collectModels missing-record edge cases.
	for _, tc := range []struct {
		plan  string
		quest []string
		want  string
	}{
		{"", nil, "planned"},
		{"1. Step", nil, "planned with 0 open questions"},
		{"1. Step", []string{"Q1"}, "planned with 1 open question"},
		{"1. Step", []string{"Q1", "Q2"}, "planned with 2 open questions"},
	} {
		if got := plannedReason(tc.plan, tc.quest); got != tc.want {
			t.Fatalf("plannedReason(%q, %v) = %q, want %q", tc.plan, tc.quest, got, tc.want)
		}
	}

	e7 := newEnv(t)
	p7 := NewModelPool(2)
	defer p7.Close()
	e7.o.Pool = p7
	snap7 := snapshotTicket(e7.src.tickets["KW-12"])
	r7 := store.Record{ID: "KW-12", State: store.Triaged, Kind: "bugfix", Risk: "low", DiscussionRev: 2, DiscussionRounds: []store.DiscussionRound{{ID: "discussion-1", Reply: "d1"}}, Ticket: e7.src.tickets["KW-12"]}
	if e7.o.modelResultMatches(r7, modelResult{id: "KW-12", kind: store.Found, snap: snap7}) {
		t.Fatal("modelResultMatches accepted wrong state")
	}
	if e7.o.modelResultMatches(r7, modelResult{id: "KW-12", kind: store.Triaged, snap: snap7, recKind: "feature", recRisk: "low", discRev: 2}) {
		t.Fatal("modelResultMatches accepted mismatched Kind")
	}
	if e7.o.modelResultMatches(r7, modelResult{id: "KW-12", kind: store.Triaged, snap: snap7, recKind: "bugfix", recRisk: "low", discRev: 1}) {
		t.Fatal("modelResultMatches accepted mismatched DiscussionRev")
	}
	p7.mu.Lock()
	p7.results = append(p7.results, modelResult{id: "NO-SUCH-RECORD", kind: store.Found, snap: snap7})
	p7.mu.Unlock()
	if err := e7.o.collectModels(ctx, nil); err != nil {
		t.Fatalf("collectModels missing record = %v", err)
	}
}

func TestAsyncPoolReviewFixesComponentsNoteSkipAndStaleDecline(t *testing.T) {
	t.Parallel()
	// Component changes cancel and refresh in-flight triage and planning.
	e1 := newEnv(t)
	tk1 := e1.src.tickets["KW-12"]
	tk1.Components = []string{"auth"}
	e1.src.tickets["KW-12"] = tk1
	mock1 := newAsyncModelMock()
	triageGate1 := make(chan struct{})
	planGate1 := make(chan struct{})
	mock1.releaseByID["triage:KW-12"] = triageGate1
	mock1.releaseByID["plan:KW-12"] = planGate1
	var triageRuns1 atomic.Int32
	mock1.triageFn = func(c context.Context, _ planner.Input) (Triage, error) {
		if c.Err() != nil {
			return Triage{}, c.Err()
		}
		triageRuns1.Add(1)
		return Triage{Workable: true, Kind: "bugfix", Risk: "low", Reason: "ok"}, nil
	}
	var planRuns1 atomic.Int32
	mock1.planFn = func(c context.Context, _ planner.Input) (string, []string, error) {
		if c.Err() != nil {
			return "", nil, c.Err()
		}
		planRuns1.Add(1)
		return "1. Fix\n2. Test", nil, nil
	}
	pool1 := NewModelPool(2)
	defer pool1.Close()
	e1.o.Pool = pool1
	e1.o.Triager = mock1
	e1.o.Planner = mock1
	e1.o.NeedsApproval = nil

	e1.tick(t)
	mock1.waitStarted(t, "triage:KW-12")
	firstTriageCtx := mock1.ctxFor(t, "triage:KW-12")

	tk1.Components = []string{"auth", "billing"}
	e1.src.tickets["KW-12"] = tk1
	mock1.clearGate("triage:KW-12")
	e1.tick(t)
	select {
	case <-firstTriageCtx.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("component update did not cancel in-flight triage")
	}
	waitUntil(t, func() bool { return !pool1.InFlight("KW-12") }, "timed out waiting for resubmitted triage")
	if triageRuns1.Load() != 1 {
		t.Fatalf("triageRuns1 = %d, want 1", triageRuns1.Load())
	}

	e1.tick(t)
	mock1.waitStarted(t, "plan:KW-12")
	firstPlanCtx := mock1.ctxFor(t, "plan:KW-12")
	tk1.Components = []string{"auth", "billing", "core"}
	e1.src.tickets["KW-12"] = tk1
	mock1.clearGate("plan:KW-12")
	e1.tick(t)
	select {
	case <-firstPlanCtx.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("component update did not cancel in-flight plan")
	}
	waitUntil(t, func() bool { return !pool1.InFlight("KW-12") }, "timed out waiting for resubmitted plan")
	if planRuns1.Load() != 1 {
		t.Fatalf("planRuns1 = %d, want 1", planRuns1.Load())
	}
	r1 := recordState(t, e1.table, "KW-12")
	if len(r1.Ticket.Components) != 3 || r1.Ticket.Components[2] != "core" {
		t.Fatalf("r1.Ticket.Components = %v, want [auth billing core]", r1.Ticket.Components)
	}

	// Failed note delivery during collectModelsPass is not retried in the same Tick.
	e2 := newEnv(t)
	var commentCalls2 atomic.Int32
	var failComment2 atomic.Bool
	failComment2.Store(true)
	e2.src.commentHook = func(context.Context) error {
		commentCalls2.Add(1)
		if failComment2.Load() {
			return errors.New("comment down")
		}
		return nil
	}
	mock2 := newAsyncModelMock()
	mock2.triageFn = func(context.Context, planner.Input) (Triage, error) {
		return Triage{Workable: false, Reason: "out of scope"}, nil
	}
	pool2 := NewModelPool(2)
	defer pool2.Close()
	e2.o.Pool = pool2
	e2.o.Triager = mock2

	e2.tick(t)
	waitUntil(t, func() bool { return !pool2.InFlight("KW-12") }, "timed out waiting for decline triage")
	if err := e2.o.Tick(ctx); err == nil || !strings.Contains(err.Error(), "comment down") {
		t.Fatalf("Tick 2 err = %v, want comment down", err)
	}
	if commentCalls2.Load() != 1 {
		t.Fatalf("commentCalls2 = %d, want 1", commentCalls2.Load())
	}
	r2 := recordState(t, e2.table, "KW-12")
	if r2.State != store.Declined || r2.NoteAttempts != 1 || len(r2.Notes) != 1 {
		t.Fatalf("r2 = %+v, want declined with NoteAttempts=1 and 1 pending note", r2)
	}
	failComment2.Store(false)
	e2.tick(t)
	if commentCalls2.Load() != 2 || len(e2.src.comments) != 1 {
		t.Fatalf("commentCalls2=%d comments=%v, want 2 calls and 1 delivered", commentCalls2.Load(), e2.src.comments)
	}
	if r2After := recordState(t, e2.table, "KW-12"); len(r2After.Notes) != 0 {
		t.Fatalf("r2After.Notes = %v, want empty", r2After.Notes)
	}

	// Stale Workable==false triage result is discarded if the ticket changed at source.
	e3 := newEnv(t)
	mock3 := newAsyncModelMock()
	var runs3 atomic.Int32
	mock3.triageFn = func(context.Context, planner.Input) (Triage, error) {
		if runs3.Add(1) == 1 {
			return Triage{Workable: false, Reason: "stale unworkable"}, nil
		}
		return Triage{Workable: true, Kind: "bugfix", Risk: "low", Reason: "now workable"}, nil
	}
	pool3 := NewModelPool(2)
	defer pool3.Close()
	e3.o.Pool = pool3
	e3.o.Triager = mock3

	e3.tick(t)
	waitUntil(t, func() bool { return !pool3.InFlight("KW-12") }, "timed out waiting for initial triage")
	tk3 := e3.src.tickets["KW-12"]
	tk3.Title = "Add lastmod with updated details"
	e3.src.tickets["KW-12"] = tk3
	e3.tick(t)
	waitUntil(t, func() bool { return !pool3.InFlight("KW-12") }, "timed out waiting for retried triage")
	if runs3.Load() != 2 {
		t.Fatalf("runs3 = %d, want 2", runs3.Load())
	}
	e3.tick(t)
	if len(e3.src.comments) != 0 {
		t.Fatalf("unexpected decline comment posted: %v", e3.src.comments)
	}
	r3 := recordState(t, e3.table, "KW-12")
	if r3.State != store.Planned || r3.Ticket.Title != "Add lastmod with updated details" {
		t.Fatalf("r3 = %+v, want planned with updated title", r3)
	}

	// Stale Workable==false triage result is discarded if the ticket no longer qualifies.
	e4 := newEnv(t)
	mock4 := newAsyncModelMock()
	mock4.triageFn = func(context.Context, planner.Input) (Triage, error) {
		return Triage{Workable: false, Reason: "stale unworkable"}, nil
	}
	pool4 := NewModelPool(2)
	defer pool4.Close()
	e4.o.Pool = pool4
	e4.o.Triager = mock4

	e4.tick(t)
	waitUntil(t, func() bool { return !pool4.InFlight("KW-12") }, "timed out waiting for decline triage")
	delete(e4.src.tickets, "KW-12")
	e4.tick(t)
	if len(e4.src.comments) != 0 {
		t.Fatalf("unexpected decline comment posted on unqualified ticket: %v", e4.src.comments)
	}
	if r4 := recordState(t, e4.table, "KW-12"); r4.State != store.Closed {
		t.Fatalf("r4.State = %s, want closed", r4.State)
	}

	// Reread error while draining Workable==false returns an error and leaves the record unchanged.
	e5 := newEnv(t)
	mock5 := newAsyncModelMock()
	mock5.triageFn = func(context.Context, planner.Input) (Triage, error) {
		return Triage{Workable: false, Reason: "unworkable"}, nil
	}
	pool5 := NewModelPool(2)
	defer pool5.Close()
	e5.o.Pool = pool5
	e5.o.Triager = mock5

	e5.tick(t)
	waitUntil(t, func() bool { return !pool5.InFlight("KW-12") }, "timed out waiting for decline triage")
	if err := e5.o.collectModels(ctx, nil); err == nil {
		t.Fatal("collectModels(nil) with Workable==false error = nil, want reread error")
	}
	if r5 := recordState(t, e5.table, "KW-12"); r5.State != store.Found || len(e5.src.comments) != 0 {
		t.Fatalf("r5.State = %s comments=%v, want found with no comments", r5.State, e5.src.comments)
	}

	// Stale Workable==true triage result is discarded if only the source ticket changed before drain.
	e6 := newEnv(t)
	mock6 := newAsyncModelMock()
	var runs6 atomic.Int32
	gate6 := make(chan struct{})
	defer closeOnce(gate6)
	mock6.triageFn = func(_ context.Context, _ planner.Input) (Triage, error) {
		if runs6.Add(1) == 1 {
			return Triage{Workable: true, Kind: "bugfix", Risk: "low", Reason: "stale bugfix"}, nil
		}
		return Triage{Workable: true, Kind: "feature", Risk: "medium", Reason: "fresh feature"}, nil
	}
	pool6 := NewModelPool(2)
	defer pool6.Close()
	e6.o.Pool = pool6
	e6.o.Triager = mock6

	e6.tick(t)
	waitUntil(t, func() bool { return !pool6.InFlight("KW-12") }, "timed out waiting for initial workable triage")

	// Gate the retried triage so we can inspect state right after draining the stale result.
	mock6.mu.Lock()
	mock6.releaseByID["triage:KW-12"] = gate6
	mock6.mu.Unlock()
	tk6 := e6.src.tickets["KW-12"]
	tk6.Title = "Add multi-tenant auth"
	tk6.Components = []string{"auth"}
	e6.src.tickets["KW-12"] = tk6

	e6.tick(t)
	r6 := recordState(t, e6.table, "KW-12")
	if r6.State != store.Found || r6.Kind != "" || r6.Risk != "" || r6.Replans != 0 || r6.Ticket.Title != "Add multi-tenant auth" {
		t.Fatalf("stale workable triage leaked into record: %+v", r6)
	}

	mock6.clearGate("triage:KW-12")
	closeOnce(gate6)
	waitUntil(t, func() bool { return !pool6.InFlight("KW-12") }, "timed out waiting for fresh workable triage")
	e6.tick(t)
	if r6After := recordState(t, e6.table, "KW-12"); r6After.State != store.Planned || r6After.Kind != "feature" || r6After.Risk != "medium" {
		t.Fatalf("r6After = %+v, want planned with fresh feature/medium classification", r6After)
	}
}

func TestModelPoolConcurrentSubmitAndClose(t *testing.T) {
	t.Parallel()
	rec := store.Record{
		ID:     "KW-1",
		State:  store.Found,
		Ticket: tickets.Ticket{Source: "jira", Key: "KW-1", Title: "T", Body: "B", Repo: "repoA"},
	}
	ids := []string{"KW-1", "KW-2", "KW-3", "KW-4"}
	for range 25 {
		pool := NewModelPool(4)
		var started, finished atomic.Int32
		mock := newAsyncModelMock()
		mock.triageFn = func(context.Context, planner.Input) (Triage, error) {
			started.Add(1)
			time.Sleep(time.Millisecond)
			finished.Add(1)
			return Triage{Workable: true, Kind: "bugfix", Risk: "low", Reason: "ok"}, nil
		}
		mock.planFn = func(context.Context, planner.Input) (string, []string, error) {
			started.Add(1)
			time.Sleep(time.Millisecond)
			finished.Add(1)
			return "1. Step", nil, nil
		}
		var wg sync.WaitGroup
		start := make(chan struct{})
		for i, id := range ids {
			r := rec
			r.ID = id
			wg.Add(1)
			if i%2 == 0 {
				go func(jobRec store.Record) {
					defer wg.Done()
					<-start
					pool.SubmitFound(ctx, jobRec, nil, nil, mock)
				}(r)
				continue
			}
			go func(jobRec store.Record) {
				defer wg.Done()
				<-start
				pool.SubmitPlan(ctx, jobRec, mock)
			}(r)
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			pool.Close()
		}()
		close(start)
		wg.Wait()
		if finished.Load() != started.Load() {
			t.Fatalf("Close returned with %d started != %d finished", started.Load(), finished.Load())
		}
	}
}

func TestModelPoolRejectsDuplicateWhileResultUndrained(t *testing.T) {
	t.Parallel()
	pool := NewModelPool(2)
	defer pool.Close()
	var wakes atomic.Int32
	pool.SetWake(func() { wakes.Add(1) })

	rec := store.Record{
		ID:     "KW-1",
		State:  store.Found,
		Ticket: tickets.Ticket{Source: "jira", Key: "KW-1", Title: "T", Body: "B", Repo: "repoA"},
	}
	var runs atomic.Int32
	mock := newAsyncModelMock()
	mock.triageFn = func(context.Context, planner.Input) (Triage, error) {
		runs.Add(1)
		return Triage{Workable: true, Kind: "bugfix", Risk: "low", Reason: "ok"}, nil
	}
	if !pool.SubmitFound(ctx, rec, nil, nil, mock) {
		t.Fatal("initial SubmitFound failed")
	}
	waitUntil(t, func() bool { return wakes.Load() >= 1 && !pool.InFlight("KW-1") }, "initial triage finished")
	if pool.SubmitFound(ctx, rec, nil, nil, mock) {
		t.Fatal("SubmitFound succeeded while undrained result existed")
	}
	if pool.SubmitPlan(ctx, rec, mock) {
		t.Fatal("SubmitPlan succeeded while undrained result existed")
	}
	if runs.Load() != 1 {
		t.Fatalf("runs = %d, want 1", runs.Load())
	}
	drained := pool.Drain()
	if len(drained) != 1 || drained[0].triagedRepo != "repoA" {
		t.Fatalf("Drain() = %+v, want 1 result for repoA", drained)
	}
	if !pool.SubmitPlan(ctx, rec, mock) {
		t.Fatal("SubmitPlan after Drain failed")
	}
	waitUntil(t, func() bool { return wakes.Load() >= 2 && !pool.InFlight("KW-1") }, "plan after drain finished")
	if drainedPlan := pool.Drain(); len(drainedPlan) != 1 || drainedPlan[0].err != nil {
		t.Fatalf("Drain() after plan = %+v", drainedPlan)
	}
}

func TestModelPoolWaiting(t *testing.T) {
	t.Parallel()
	var nilPool *ModelPool
	if nilPool.Waiting("KW-1") {
		t.Fatal("nil pool reported Waiting = true")
	}

	ctx := context.Background()
	pool := NewModelPool(2)
	defer pool.Close()

	if pool.Waiting("KW-1") {
		t.Fatal("empty pool reported Waiting = true")
	}

	mock := newAsyncModelMock()
	release1 := make(chan struct{})
	release2 := make(chan struct{})
	release4 := make(chan struct{})
	mock.releaseByID["triage:KW-1"] = release1
	mock.releaseByID["triage:KW-2"] = release2
	mock.releaseByID["triage:KW-4"] = release4

	rec1 := store.Record{ID: "KW-1", State: store.Found, Ticket: tickets.Ticket{Source: "jira", Key: "KW-1", Repo: "repoA"}}
	rec2 := store.Record{ID: "KW-2", State: store.Found, Ticket: tickets.Ticket{Source: "jira", Key: "KW-2", Repo: "repoA"}}
	rec4 := store.Record{ID: "KW-4", State: store.Found, Ticket: tickets.Ticket{Source: "jira", Key: "KW-4", Repo: "repoA"}}

	if !pool.SubmitFound(ctx, rec1, nil, nil, mock) {
		t.Fatal("SubmitFound(KW-1) failed")
	}
	mock.waitStarted(t, "triage:KW-1")
	if pool.Waiting("KW-1") {
		t.Fatal("in-flight KW-1 reported Waiting = true")
	}
	if pool.Waiting("KW-3") {
		t.Fatal("pool with free slot reported Waiting = true for KW-3")
	}

	if !pool.SubmitFound(ctx, rec2, nil, nil, mock) {
		t.Fatal("SubmitFound(KW-2) failed")
	}
	mock.waitStarted(t, "triage:KW-2")
	if pool.Waiting("KW-1") || pool.Waiting("KW-2") {
		t.Fatal("in-flight records reported Waiting = true on full pool")
	}
	if !pool.Waiting("KW-3") {
		t.Fatal("full pool reported Waiting = false for queued KW-3")
	}

	// Completing KW-1 frees a slot and queues an undrained result for KW-1.
	close(release1)
	waitUntil(t, func() bool { return !pool.InFlight("KW-1") }, "KW-1 finished")
	if pool.Waiting("KW-1") || pool.Waiting("KW-3") {
		t.Fatal("non-full pool reported Waiting = true after KW-1 finished")
	}

	// Refilling the second slot keeps Waiting = false for KW-1 while its result sits undrained.
	if !pool.SubmitFound(ctx, rec4, nil, nil, mock) {
		t.Fatal("SubmitFound(KW-4) failed")
	}
	mock.waitStarted(t, "triage:KW-4")
	if pool.Waiting("KW-1") {
		t.Fatal("record with undrained result reported Waiting = true")
	}
	if !pool.Waiting("KW-3") {
		t.Fatal("full pool reported Waiting = false for KW-3 with KW-2 and KW-4 running")
	}

	if drained := pool.Drain(); len(drained) != 1 || drained[0].id != "KW-1" {
		t.Fatalf("Drain() = %+v, want KW-1", drained)
	}
	if !pool.Waiting("KW-1") {
		t.Fatal("full pool reported Waiting = false for KW-1 after Drain")
	}

	close(release2)
	close(release4)
	pool.Close()
	if pool.Waiting("KW-3") {
		t.Fatal("closed pool reported Waiting = true")
	}
}

func TestAsyncPoolDiscardsTriageWhenPrimaryRepoChangesBeforeDrain(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tk := tickets.Ticket{Source: "jira", Key: "KW-1", Title: "Span two", Body: "Need both", Unrouted: "name a repo"}
	e.src.tickets = map[string]tickets.Ticket{"KW-1": tk}
	e.o.RepoList = func() ([]repoconfig.Config, error) {
		return []repoconfig.Config{
			{Name: "repoA", CloneURL: "https://github.com/o/a.git", BaseBranch: "main"},
			{Name: "repoB", CloneURL: "https://github.com/o/b.git", BaseBranch: "main"},
		}, nil
	}
	e.o.Repos = func(name string) (repoconfig.Config, error) {
		return repoconfig.Config{Name: name, CloneURL: "https://github.com/o/" + name + ".git", BaseBranch: "main", Budget: task.Budget{MaxTokens: 750_000}}, nil
	}
	e.o.NeedsApproval = nil

	// Open child record for repoA causes async Route+Triage to triage repoB instead of repoA.
	childID := RecordIDForRepo(tk, "repoA")
	childTK := tk
	childTK.Repo = "repoA"
	childTK.Repos = []string{"repoA"}
	childTK.Unrouted = ""
	if err := e.table.Put(store.Record{ID: childID, Source: "jira", State: store.Triaged, Ticket: childTK}); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var triagedRepos []string
	gate := make(chan struct{})
	mock := newAsyncModelMock()
	mock.routeFn = func(context.Context, planner.Input, []repoconfig.Config) ([]string, error) {
		return []string{"repoA", "repoB"}, nil
	}
	mock.triageFn = func(_ context.Context, in planner.Input) (Triage, error) {
		mu.Lock()
		triagedRepos = append(triagedRepos, in.Repo)
		mu.Unlock()
		if in.Repo == "repoB" {
			return Triage{Workable: false, Reason: "repoB not applicable"}, nil
		}
		if in.ID == "KW-1" {
			<-gate
		}
		return Triage{Workable: true, Kind: "bugfix", Risk: "low", Reason: "repoA workable"}, nil
	}

	pool := NewModelPool(2)
	defer func() {
		closeOnce(gate)
		pool.Close()
	}()
	var wakes atomic.Int32
	pool.SetWake(func() { wakes.Add(1) })
	e.o.Pool = pool
	e.o.Triager = mock

	// Tick 1 intakes KW-1 and runs Route+Triage against repoB (since repoA child is open).
	e.tick(t)
	waitUntil(t, func() bool { return wakes.Load() >= 1 && !pool.InFlight("KW-1") }, "repoB triage finished")

	// Close repoA's child before Tick 2 drains KW-1, shifting primary repo back to repoA.
	child := recordState(t, e.table, childID)
	child.Move(store.Closed, "closed externally", e.o.Now())
	if err := e.table.Put(child); err != nil {
		t.Fatal(err)
	}

	// Tick 2 reassigns KW-1 to repoA, discards repoB's decline verdict, and submits triage for repoA.
	e.tick(t)
	r := recordState(t, e.table, "KW-1")
	if r.State != store.Found || r.Ticket.Repo != "repoA" {
		t.Fatalf("after repo shift drain = %+v, want Found on repoA", r)
	}
	if len(e.src.comments) != 0 {
		t.Fatalf("unexpected decline comment after repo shift: %v", e.src.comments)
	}

	closeOnce(gate)
	waitUntil(t, func() bool { return !pool.InFlight("KW-1") }, "repoA triage finished")
	e.tick(t)
	rAfter := recordState(t, e.table, "KW-1")
	if rAfter.State != store.Planned || rAfter.Kind != "bugfix" || rAfter.Ticket.Repo != "repoA" {
		t.Fatalf("after repoA triage = %+v, want Planned/bugfix on repoA", rAfter)
	}
	mu.Lock()
	gotRepos := append([]string(nil), triagedRepos...)
	mu.Unlock()
	sawRepoA := false
	for _, repo := range gotRepos {
		if repo == "repoA" {
			sawRepoA = true
		}
	}
	if len(gotRepos) < 2 || gotRepos[0] != "repoB" || !sawRepoA {
		t.Fatalf("triagedRepos = %v, want initial repoB and retried repoA", gotRepos)
	}
}

func TestAsyncPoolRouteReposOverridesRepoList(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tk := tickets.Ticket{Source: "jira", Key: "KW-2", Title: "Route active only", Body: "Fix bug", Unrouted: "name a repo"}
	e.src.tickets = map[string]tickets.Ticket{"KW-2": tk}
	e.o.RepoList = func() ([]repoconfig.Config, error) {
		return []repoconfig.Config{
			{Name: "active", CloneURL: "https://github.com/o/active.git", BaseBranch: "main"},
			{Name: "unstarred", CloneURL: "https://github.com/o/unstarred.git", BaseBranch: "main"},
		}, nil
	}
	e.o.RouteRepos = func() ([]repoconfig.Config, error) {
		return []repoconfig.Config{
			{Name: "active", CloneURL: "https://github.com/o/active.git", BaseBranch: "main"},
		}, nil
	}
	e.o.Repos = func(name string) (repoconfig.Config, error) {
		return repoconfig.Config{Name: name, CloneURL: "https://github.com/o/" + name + ".git", BaseBranch: "main", Budget: task.Budget{MaxTokens: 750_000}}, nil
	}
	e.o.NeedsApproval = nil

	var mu sync.Mutex
	var seen []string
	mock := newAsyncModelMock()
	mock.routeFn = func(_ context.Context, _ planner.Input, repos []repoconfig.Config) ([]string, error) {
		mu.Lock()
		for _, r := range repos {
			seen = append(seen, r.Name)
		}
		mu.Unlock()
		if len(repos) == 0 {
			return nil, nil
		}
		return []string{repos[0].Name}, nil
	}
	mock.triageFn = func(context.Context, planner.Input) (Triage, error) {
		return Triage{Workable: true, Kind: "bugfix", Risk: "low", Reason: "ok"}, nil
	}

	pool := NewModelPool(2)
	defer pool.Close()
	var wakes atomic.Int32
	pool.SetWake(func() { wakes.Add(1) })
	e.o.Pool = pool
	e.o.Triager = mock

	e.tick(t)
	waitUntil(t, func() bool { return wakes.Load() >= 1 && !pool.InFlight("KW-2") }, "route and triage finished")
	e.tick(t)

	got := recordState(t, e.table, "KW-2")
	if got.State != store.Planned || got.Ticket.Repo != "active" {
		t.Fatalf("after async RouteRepos = %+v, want Planned on active", got)
	}
	mu.Lock()
	gotSeen := append([]string(nil), seen...)
	mu.Unlock()
	if len(gotSeen) != 1 || gotSeen[0] != "active" {
		t.Fatalf("router saw candidates %v, want [active]", gotSeen)
	}
}

func TestAsyncPoolDiscardsStalePlanWhenSourceTicketChanges(t *testing.T) {
	t.Parallel()
	// Stale plan result is discarded when the source ticket is edited before drain,
	// letting stepTriagedAsync requeue the record to Found for fresh triage and planning.
	e := newEnv(t)
	e.o.NeedsApproval = nil
	var planRuns atomic.Int32
	mock := newAsyncModelMock()
	mock.planFn = func(_ context.Context, in planner.Input) (string, []string, error) {
		if planRuns.Add(1) == 1 {
			return "1. Stale plan for " + in.Title, nil, nil
		}
		return "1. Fresh plan for " + in.Title, nil, nil
	}
	pool := NewModelPool(2)
	defer pool.Close()
	var wakes atomic.Int32
	pool.SetWake(func() { wakes.Add(1) })
	e.o.Pool = pool
	e.o.Triager = mock
	e.o.Planner = mock

	e.tick(t)
	waitUntil(t, func() bool { return wakes.Load() >= 1 && !pool.InFlight("KW-12") }, "triage finished")
	e.tick(t)
	waitUntil(t, func() bool { return wakes.Load() >= 2 && !pool.InFlight("KW-12") }, "initial plan finished")

	tk := e.src.tickets["KW-12"]
	tk.Title = "Updated while planning"
	e.src.tickets["KW-12"] = tk

	e.tick(t)
	r := recordState(t, e.table, "KW-12")
	if r.State != store.Found || r.Plan != "" || r.Replans != 1 || r.Ticket.Title != "Updated while planning" {
		t.Fatalf("after stale plan drain = %+v, want Found with empty Plan, Replans=1, and updated title", r)
	}

	e.tick(t)
	waitUntil(t, func() bool { return wakes.Load() >= 3 && !pool.InFlight("KW-12") }, "fresh triage finished")
	e.tick(t)
	waitUntil(t, func() bool { return wakes.Load() >= 4 && !pool.InFlight("KW-12") }, "fresh plan finished")
	e.tick(t)
	rAfter := recordState(t, e.table, "KW-12")
	if rAfter.State != store.Queued || rAfter.Plan != "1. Fresh plan for Updated while planning" || planRuns.Load() != 2 {
		t.Fatalf("after fresh plan = %+v (planRuns=%d), want Queued with fresh plan", rAfter, planRuns.Load())
	}

	// Unqualified ticket at drain leaves stale plan unapplied so stepTriagedAsync closes it.
	e2 := newEnv(t)
	e2.o.NeedsApproval = nil
	mock2 := newAsyncModelMock()
	pool2 := NewModelPool(2)
	defer pool2.Close()
	var wakes2 atomic.Int32
	pool2.SetWake(func() { wakes2.Add(1) })
	e2.o.Pool = pool2
	e2.o.Triager = mock2
	e2.o.Planner = mock2

	e2.tick(t)
	waitUntil(t, func() bool { return wakes2.Load() >= 1 && !pool2.InFlight("KW-12") }, "triage 2 finished")
	e2.tick(t)
	waitUntil(t, func() bool { return wakes2.Load() >= 2 && !pool2.InFlight("KW-12") }, "plan 2 finished")
	delete(e2.src.tickets, "KW-12")
	e2.tick(t)
	r2 := recordState(t, e2.table, "KW-12")
	if r2.State != store.Closed || r2.Plan != "" {
		t.Fatalf("after unqualified plan drain = %+v, want Closed with empty Plan", r2)
	}

	// Reread failure during collectModels drops nothing silently and leaves Triaged intact.
	e3 := newEnv(t)
	mock3 := newAsyncModelMock()
	pool3 := NewModelPool(2)
	defer pool3.Close()
	var wakes3 atomic.Int32
	pool3.SetWake(func() { wakes3.Add(1) })
	e3.o.Pool = pool3
	e3.o.Triager = mock3
	e3.o.Planner = mock3

	e3.tick(t)
	waitUntil(t, func() bool { return wakes3.Load() >= 1 && !pool3.InFlight("KW-12") }, "triage 3 finished")
	e3.tick(t)
	waitUntil(t, func() bool { return wakes3.Load() >= 2 && !pool3.InFlight("KW-12") }, "plan 3 finished")
	if err := e3.o.collectModels(ctx, nil); err == nil {
		t.Fatal("collectModels(nil) with Triaged plan = nil, want reread error")
	}
	if r3 := recordState(t, e3.table, "KW-12"); r3.State != store.Triaged || r3.Plan != "" {
		t.Fatalf("after reread error = %+v, want Triaged with empty Plan", r3)
	}
}

func TestAsyncPoolClosesIneligibleRecordBeforeApplyingModelFailure(t *testing.T) {
	t.Parallel()
	// Found record at stepFailures-1 failures whose ticket stops qualifying before
	// a failing triage result drains closes directly without moving to Waiting or posting a note.
	e1 := newEnv(t)
	mock1 := newAsyncModelMock()
	gate1 := make(chan struct{})
	mock1.release = gate1
	mock1.triageFn = func(context.Context, planner.Input) (Triage, error) {
		return Triage{}, errors.New("triage failed")
	}
	pool1 := NewModelPool(2)
	defer func() {
		closeOnce(gate1)
		pool1.Close()
	}()
	var wakes1 atomic.Int32
	pool1.SetWake(func() { wakes1.Add(1) })
	e1.o.Pool = pool1
	e1.o.Triager = mock1

	rec1 := store.Record{
		ID:       "KW-12",
		Source:   "jira",
		State:    store.Found,
		Failures: stepFailures - 1,
		Ticket:   e1.src.tickets["KW-12"],
	}
	if err := e1.table.Put(rec1); err != nil {
		t.Fatal(err)
	}

	e1.tick(t)
	mock1.waitStarted(t, "triage:KW-12")
	delete(e1.src.tickets, "KW-12")
	closeOnce(gate1)
	waitUntil(t, func() bool { return wakes1.Load() >= 1 && !pool1.InFlight("KW-12") }, "failing triage finished")

	e1.tick(t)
	r1 := recordState(t, e1.table, "KW-12")
	if r1.State != store.Closed || len(e1.src.comments) != 0 {
		t.Fatalf("r1 = %+v, comments=%v, want Closed with no comments", r1, e1.src.comments)
	}
	for _, ev := range r1.History {
		if ev.To == store.Waiting {
			t.Fatalf("r1 transitioned to Waiting before closing: %+v", r1.History)
		}
	}

	// Triaged record at stepFailures-1 failures whose ticket stops qualifying before
	// a failing planning result drains closes directly without moving to Waiting or posting a note.
	e2 := newEnv(t)
	mock2 := newAsyncModelMock()
	gate2 := make(chan struct{})
	mock2.release = gate2
	mock2.planFn = func(context.Context, planner.Input) (string, []string, error) {
		return "", nil, errors.New("plan failed")
	}
	pool2 := NewModelPool(2)
	defer func() {
		closeOnce(gate2)
		pool2.Close()
	}()
	var wakes2 atomic.Int32
	pool2.SetWake(func() { wakes2.Add(1) })
	e2.o.Pool = pool2
	e2.o.Planner = mock2

	rec2 := store.Record{
		ID:       "KW-12",
		Source:   "jira",
		State:    store.Triaged,
		Kind:     "bugfix",
		Risk:     "low",
		Failures: stepFailures - 1,
		Ticket:   e2.src.tickets["KW-12"],
	}
	if err := e2.table.Put(rec2); err != nil {
		t.Fatal(err)
	}

	e2.tick(t)
	mock2.waitStarted(t, "plan:KW-12")
	delete(e2.src.tickets, "KW-12")
	closeOnce(gate2)
	waitUntil(t, func() bool { return wakes2.Load() >= 1 && !pool2.InFlight("KW-12") }, "failing plan finished")

	e2.tick(t)
	r2 := recordState(t, e2.table, "KW-12")
	if r2.State != store.Closed || len(e2.src.comments) != 0 {
		t.Fatalf("r2 = %+v, comments=%v, want Closed with no comments", r2, e2.src.comments)
	}
	for _, ev := range r2.History {
		if ev.To == store.Waiting {
			t.Fatalf("r2 transitioned to Waiting before closing: %+v", r2.History)
		}
	}

	// Stale model failure on an edited ticket is discarded without hitting Waiting.
	e3 := newEnv(t)
	mock3 := newAsyncModelMock()
	gate3 := make(chan struct{})
	var runs3 atomic.Int32
	mock3.triageFn = func(context.Context, planner.Input) (Triage, error) {
		if runs3.Add(1) == 1 {
			return Triage{}, errors.New("stale triage failed")
		}
		return Triage{Workable: true, Kind: "bugfix", Risk: "low", Reason: "recovered"}, nil
	}
	mock3.releaseByID["triage:KW-12"] = gate3
	pool3 := NewModelPool(2)
	defer func() {
		closeOnce(gate3)
		pool3.Close()
	}()
	var wakes3 atomic.Int32
	pool3.SetWake(func() { wakes3.Add(1) })
	e3.o.Pool = pool3
	e3.o.Triager = mock3

	rec3 := store.Record{
		ID:       "KW-12",
		Source:   "jira",
		State:    store.Found,
		Failures: stepFailures - 1,
		Ticket:   e3.src.tickets["KW-12"],
	}
	if err := e3.table.Put(rec3); err != nil {
		t.Fatal(err)
	}

	e3.tick(t)
	mock3.waitStarted(t, "triage:KW-12")
	mock3.clearGate("triage:KW-12")
	closeOnce(gate3)
	waitUntil(t, func() bool { return wakes3.Load() >= 1 && !pool3.InFlight("KW-12") }, "stale failing triage finished")

	tk3 := e3.src.tickets["KW-12"]
	tk3.Title = "Edited after stale failure"
	e3.src.tickets["KW-12"] = tk3

	e3.tick(t)
	waitUntil(t, func() bool { return wakes3.Load() >= 2 && !pool3.InFlight("KW-12") }, "fresh triage finished")
	e3.tick(t)
	r3 := recordState(t, e3.table, "KW-12")
	if r3.State != store.Planned || r3.Failures != 0 || len(e3.src.comments) != 0 {
		t.Fatalf("r3 = %+v, comments=%v, want Planned with Failures=0 and no comments", r3, e3.src.comments)
	}

	// Reread error while draining a model failure leaves the record unchanged without incrementing Failures.
	e4 := newEnv(t)
	mock4 := newAsyncModelMock()
	mock4.triageFn = func(context.Context, planner.Input) (Triage, error) {
		return Triage{}, errors.New("triage failed")
	}
	pool4 := NewModelPool(2)
	defer pool4.Close()
	var wakes4 atomic.Int32
	pool4.SetWake(func() { wakes4.Add(1) })
	e4.o.Pool = pool4
	e4.o.Triager = mock4

	rec4 := store.Record{
		ID:       "KW-12",
		Source:   "jira",
		State:    store.Found,
		Failures: stepFailures - 1,
		Ticket:   e4.src.tickets["KW-12"],
	}
	if err := e4.table.Put(rec4); err != nil {
		t.Fatal(err)
	}
	e4.tick(t)
	waitUntil(t, func() bool { return wakes4.Load() >= 1 && !pool4.InFlight("KW-12") }, "failing triage 4 finished")
	if err := e4.o.collectModels(ctx, nil); err == nil {
		t.Fatal("collectModels(nil) with failing triage = nil, want reread error")
	}
	if r4 := recordState(t, e4.table, "KW-12"); r4.State != store.Found || r4.Failures != stepFailures-1 || len(e4.src.comments) != 0 {
		t.Fatalf("r4 = %+v, comments=%v, want Found with unchanged Failures and no comments", r4, e4.src.comments)
	}
}

func TestAsyncModelPoolRecordsStageTelemetry(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tk := e.src.tickets["KW-12"]
	tk.Repo = ""
	e.src.tickets["KW-12"] = tk
	e.o.RouteRepos = func() ([]repoconfig.Config, error) {
		return []repoconfig.Config{
			{Name: "kodalitywasm", CloneURL: "https://github.com/o/r.git", BaseBranch: "main"},
			{Name: "web", CloneURL: "https://github.com/o/web.git", BaseBranch: "main"},
		}, nil
	}
	pool := NewModelPool(2)
	defer pool.Close()
	var wakes atomic.Int32
	pool.SetWake(func() { wakes.Add(1) })
	e.o.Pool = pool
	e.o.NeedsApproval = func(store.Record) bool { return true }
	var bot stageModelBot
	e.o.Triager, e.o.Planner = bot, bot

	e.tick(t) // submits async Found (route + triage)
	waitUntil(t, func() bool { return wakes.Load() >= 1 && !pool.InFlight("KW-12") }, "async route+triage finished")
	e.tick(t) // drains route+triage and submits async Triaged (plan)
	rec := recordState(t, e.table, "KW-12")
	if len(rec.Runs) != 2 || rec.Runs[0].Stage != "route" || rec.Runs[1].Stage != "triage" || rec.Attempts != 0 {
		t.Fatalf("after async Found: runs=%+v attempts=%d", rec.Runs, rec.Attempts)
	}

	waitUntil(t, func() bool { return wakes.Load() >= 2 && !pool.InFlight("KW-12") }, "async plan finished")
	e.tick(t) // drains plan
	rec = recordState(t, e.table, "KW-12")
	if len(rec.Runs) != 3 || rec.Runs[2].Stage != "plan" || rec.Total.Runs != 3 || rec.Attempts != 0 {
		t.Fatalf("after async Plan: runs=%+v total=%+v attempts=%d", rec.Runs, rec.Total, rec.Attempts)
	}
}

func TestAsyncPoolRetainsRouteUsageWhenTriageBusy(t *testing.T) {
	t.Parallel()
	candidates := []repoconfig.Config{
		{Name: "kodalitywasm", CloneURL: "https://github.com/o/r.git", BaseBranch: "main"},
		{Name: "web", CloneURL: "https://github.com/o/web.git", BaseBranch: "main"},
	}

	e := newEnv(t)
	tk := e.src.tickets["KW-12"]
	tk.Repo = ""
	e.src.tickets["KW-12"] = tk
	e.o.RouteRepos = func() ([]repoconfig.Config, error) { return candidates, nil }

	pool := NewModelPool(2)
	defer pool.Close()
	var wakes atomic.Int32
	pool.SetWake(func() { wakes.Add(1) })
	e.o.Pool = pool

	bot := &failingStageBot{
		routeRun:  &StageRun{Model: task.Model{ID: "m-route"}, Rounds: 1, Usage: task.Usage{Input: 100, Output: 20}, Why: "route fast"},
		triageErr: lock.ErrBusy,
		triageRun: &StageRun{Model: task.Model{ID: "m-triage"}, Rounds: 1, Usage: task.Usage{Input: 200, Output: 40}, Why: "triage fast"},
	}
	e.o.Triager = bot

	e.tick(t)
	waitUntil(t, func() bool { return wakes.Load() >= 1 && !pool.InFlight("KW-12") }, "async route+busy triage finished")
	if err := e.o.collectModels(ctx, []tickets.Source{e.src}); err != nil {
		t.Fatalf("collectModels(triage ErrBusy) = %v, want nil", err)
	}

	rec := recordState(t, e.table, "KW-12")
	if rec.State != store.Found || rec.Failures != 0 || rec.Kind != "" || rec.Risk != "" || e.o.modelDown {
		t.Fatalf("after async triage ErrBusy: state=%s failures=%d kind=%q risk=%q modelDown=%v", rec.State, rec.Failures, rec.Kind, rec.Risk, e.o.modelDown)
	}
	if len(rec.Runs) != 1 || rec.Runs[0].Stage != "route" || rec.Runs[0].Outcome != "routed" || rec.Runs[0].Usage.Input != 100 || rec.Runs[0].Usage.Output != 20 {
		t.Fatalf("after async triage ErrBusy: runs=%+v, want 1 completed route run", rec.Runs)
	}
	if rec.Total.Runs != 1 || rec.Total.Usage.Input != 100 || rec.Total.Usage.Output != 20 {
		t.Fatalf("after async triage ErrBusy: total=%+v, want 1 run with 100/20 usage", rec.Total)
	}

	e2 := newEnv(t)
	tk2 := e2.src.tickets["KW-12"]
	tk2.Repo = ""
	e2.src.tickets["KW-12"] = tk2
	e2.o.RouteRepos = func() ([]repoconfig.Config, error) { return candidates, nil }

	pool2 := NewModelPool(2)
	defer pool2.Close()
	var wakes2 atomic.Int32
	pool2.SetWake(func() { wakes2.Add(1) })
	e2.o.Pool = pool2

	bot2 := &failingStageBot{
		routeErr: lock.ErrBusy,
		routeRun: &StageRun{Model: task.Model{ID: "m-route"}, Rounds: 1, Usage: task.Usage{Input: 50}, Why: "route fast"},
	}
	e2.o.Triager = bot2

	e2.tick(t)
	waitUntil(t, func() bool { return wakes2.Load() >= 1 && !pool2.InFlight("KW-12") }, "async busy route finished")
	if err := e2.o.collectModels(ctx, []tickets.Source{e2.src}); err != nil {
		t.Fatalf("collectModels(route ErrBusy) = %v, want nil", err)
	}

	rec2 := recordState(t, e2.table, "KW-12")
	if rec2.State != store.Found || rec2.Failures != 0 || len(rec2.Runs) != 0 || rec2.Total.Runs != 0 || e2.o.modelDown {
		t.Fatalf("after async route ErrBusy: rec=%+v modelDown=%v, want unchanged Found with 0 runs", rec2, e2.o.modelDown)
	}
}

type asyncModularMock struct {
	mu           sync.Mutex
	seenTriage   []planner.Input
	seenPlan     []planner.Input
	started      map[string]chan struct{}
	releaseByTag map[string]chan struct{}
	routeFn      func(context.Context, planner.Input, []repoconfig.Config) ([]string, *StageRun, error)
	triageFn     func(context.Context, planner.Input) (Triage, *StageRun, error)
	planFn       func(context.Context, planner.Input) (PlanResult, *StageRun, error)
}

func newAsyncModularMock() *asyncModularMock {
	return &asyncModularMock{
		started:      make(map[string]chan struct{}),
		releaseByTag: make(map[string]chan struct{}),
	}
}

func (m *asyncModularMock) Route(c context.Context, in planner.Input, repos []repoconfig.Config) ([]string, error) {
	r, _, err := m.RouteStage(c, in, repos)
	return r, err
}

func (m *asyncModularMock) RouteStage(c context.Context, in planner.Input, repos []repoconfig.Config) ([]string, *StageRun, error) {
	if m.routeFn != nil {
		return m.routeFn(c, in, repos)
	}
	if len(repos) > 0 {
		return []string{repos[0].Name}, &StageRun{Model: task.Model{ID: "m-route"}, Rounds: 1, Usage: task.Usage{Input: 50}}, nil
	}
	return nil, nil, nil
}

func (m *asyncModularMock) Triage(c context.Context, in planner.Input) (Triage, error) {
	tr, _, err := m.TriageStage(c, in)
	return tr, err
}

func (m *asyncModularMock) TriageStage(c context.Context, in planner.Input) (Triage, *StageRun, error) {
	m.mu.Lock()
	m.seenTriage = append(m.seenTriage, in)
	tag := in.Body
	ch, ok := m.started[tag]
	if !ok {
		ch = make(chan struct{})
		m.started[tag] = ch
	}
	gate := m.releaseByTag[tag]
	fn := m.triageFn
	m.mu.Unlock()
	closeOnce(ch)
	if gate != nil {
		select {
		case <-gate:
		case <-c.Done():
			return Triage{}, nil, c.Err()
		}
	}
	if fn != nil {
		return fn(c, in)
	}
	return Triage{Workable: true, Kind: "feature", Risk: "low", Reason: "ok"},
		&StageRun{Model: task.Model{ID: "m-triage"}, Rounds: 1, Usage: task.Usage{Input: 100, Output: 20}, Why: "triage"}, nil
}

func (m *asyncModularMock) Plan(c context.Context, in planner.Input) (string, error) {
	pr, _, err := m.TargetPlanStage(c, in)
	return pr.Plan, err
}

func (m *asyncModularMock) TargetPlanStage(c context.Context, in planner.Input) (PlanResult, *StageRun, error) {
	m.mu.Lock()
	m.seenPlan = append(m.seenPlan, in)
	fn := m.planFn
	m.mu.Unlock()
	if fn != nil {
		return fn(c, in)
	}
	return PlanResult{Plan: "1. Plan for " + in.Body},
		&StageRun{Model: task.Model{ID: "m-plan"}, Rounds: 1, Usage: task.Usage{Input: 300, Output: 60}, Why: "plan"}, nil
}

func (m *asyncModularMock) waitStartedTag(t *testing.T, tag string) {
	t.Helper()
	waitUntil(t, func() bool {
		m.mu.Lock()
		ch := m.started[tag]
		m.mu.Unlock()
		if ch == nil {
			return false
		}
		select {
		case <-ch:
			return true
		default:
			return false
		}
	}, "timed out waiting for tag "+tag)
}

func TestAsyncPoolModularBackToBackEditsAndEdgeCases(t *testing.T) {
	t.Parallel()
	// 1. Async modular flow goes Found -> Triaged -> Planned -> Approval, then back-to-back edits v1 -> v2 -> v3
	// where v2 is cancelled mid-flight still pair PriorPlan and PriorTicket at v1.
	e := newEnv(t)
	e.o.NeedsApproval = func(store.Record) bool { return true }
	e.src.postedAt = time.Date(2026, 10, 13, 18, 0, 0, 0, time.UTC)
	v1Body := e.src.tickets["KW-12"].Body
	v1Snap := store.TicketSnapshot(e.src.tickets["KW-12"])

	mock := newAsyncModularMock()
	v2Gate := make(chan struct{})
	defer closeOnce(v2Gate)
	mock.releaseByTag["v2 body"] = v2Gate

	pool := NewModelPool(2)
	defer pool.Close()
	var wakes atomic.Int32
	pool.SetWake(func() { wakes.Add(1) })
	e.o.Pool = pool
	e.o.Triager, e.o.Planner = mock, mock

	e.tick(t) // submits v1 triage
	waitUntil(t, func() bool { return wakes.Load() >= 1 && !pool.InFlight("KW-12") }, "v1 triage done")
	e.tick(t) // drains v1 triage -> Triaged, submits v1 plan
	waitUntil(t, func() bool { return wakes.Load() >= 2 && !pool.InFlight("KW-12") }, "v1 plan done")
	e.tick(t) // drains v1 plan -> Planned -> Approval
	r1 := recordState(t, e.table, "KW-12")
	if r1.State != store.Approval || r1.PriorPlan != "1. Plan for "+v1Body || r1.PriorTicket != v1Snap || len(r1.Runs) != 2 || r1.Runs[0].Stage != "triage" || r1.Runs[1].Stage != "plan" {
		t.Fatalf("after v1 async modular = %+v", r1)
	}

	// Edit #1 (v2) moves to Found and starts in-flight triage (blocked on v2Gate).
	tk := e.src.tickets["KW-12"]
	tk.Body = "v2 body"
	e.src.tickets["KW-12"] = tk
	e.tick(t) // Approval -> Found
	e.tick(t) // submits v2 triage
	mock.waitStartedTag(t, "v2 body")

	// Edit #2 (v3) arrives while v2 is in flight -> cancels v2 and submits v3 paired with v1's PriorPlan/PriorTicket.
	tk.Body = "v3 body"
	e.src.tickets["KW-12"] = tk
	e.src.postedAt = e.src.postedAt.Add(5 * time.Minute)
	e.tick(t) // cancels v2, updates Ticket to v3, submits v3 triage
	waitUntil(t, func() bool { return wakes.Load() >= 3 && !pool.InFlight("KW-12") }, "v3 triage done")
	e.tick(t) // drains v3 triage -> Triaged, submits v3 plan
	waitUntil(t, func() bool { return wakes.Load() >= 4 && !pool.InFlight("KW-12") }, "v3 plan done")
	e.tick(t) // drains v3 plan -> Planned -> Approval
	r3 := recordState(t, e.table, "KW-12")
	if r3.State != store.Approval || r3.Plan != "1. Plan for v3 body" || r3.PriorPlan != "1. Plan for v3 body" || r3.PriorTicket != store.TicketSnapshot(tk) {
		t.Fatalf("after v3 async modular = %+v", r3)
	}
	mock.mu.Lock()
	v3Saw := mock.seenPlan[len(mock.seenPlan)-1]
	mock.mu.Unlock()
	if v3Saw.PriorPlan != "1. Plan for "+v1Body || v3Saw.PriorTicket != v1Snap || v3Saw.Body != "v3 body" {
		t.Fatalf("v3 plan saw PriorPlan=%q PriorTicket=%q Body=%q, want v1 pair", v3Saw.PriorPlan, v3Saw.PriorTicket, v3Saw.Body)
	}

	// 2. Async unworkable -> Declined with single "triage" run.
	e2 := newEnv(t)
	pool2 := NewModelPool(2)
	defer pool2.Close()
	var wakes2 atomic.Int32
	pool2.SetWake(func() { wakes2.Add(1) })
	decMock := newAsyncModularMock()
	decMock.triageFn = func(context.Context, planner.Input) (Triage, *StageRun, error) {
		return Triage{Workable: false, Kind: "other", Risk: "high", Reason: "not in repo"},
			&StageRun{Model: task.Model{ID: "m-triage"}, Rounds: 1, Usage: task.Usage{Input: 100}}, nil
	}
	e2.o.Pool = pool2
	e2.o.Triager, e2.o.Planner = decMock, decMock
	e2.tick(t)
	waitUntil(t, func() bool { return wakes2.Load() >= 1 && !pool2.InFlight("KW-12") }, "decline done")
	e2.tick(t)
	if r2 := recordState(t, e2.table, "KW-12"); r2.State != store.Declined || len(r2.Runs) != 1 || r2.Runs[0].Stage != "triage" || r2.Runs[0].Outcome != "declined" {
		t.Fatalf("async declined = %+v", r2)
	}

	// 3. Sync triage lock.ErrBusy leaves Found unchanged with Failures=0 and !modelDown.
	eBusy := newEnv(t)
	busyMock := newAsyncModularMock()
	busyMock.triageFn = func(context.Context, planner.Input) (Triage, *StageRun, error) {
		return Triage{}, nil, lock.ErrBusy
	}
	eBusy.o.Triager, eBusy.o.Planner = busyMock, busyMock
	eBusy.tick(t)
	if rb := recordState(t, eBusy.table, "KW-12"); rb.State != store.Found || rb.Failures != 0 || eBusy.o.modelDown {
		t.Fatalf("sync triage ErrBusy = %+v modelDown=%v", rb, eBusy.o.modelDown)
	}

	// 4. Async triage error records failed "triage" run and increments Failures.
	eErr := newEnv(t)
	poolErr := NewModelPool(2)
	defer poolErr.Close()
	var wakesErr atomic.Int32
	poolErr.SetWake(func() { wakesErr.Add(1) })
	errMock := newAsyncModularMock()
	errMock.triageFn = func(context.Context, planner.Input) (Triage, *StageRun, error) {
		return Triage{}, &StageRun{Model: task.Model{ID: "m-triage"}, Rounds: 1, Usage: task.Usage{Input: 75}}, errors.New("triage async fail")
	}
	eErr.o.Pool = poolErr
	eErr.o.Triager, eErr.o.Planner = errMock, errMock
	eErr.tick(t)
	waitUntil(t, func() bool { return wakesErr.Load() >= 1 && !poolErr.InFlight("KW-12") }, "triage error done")
	if err := eErr.o.Tick(ctx); err == nil {
		t.Fatal("expected async triage error")
	}
	if re := recordState(t, eErr.table, "KW-12"); re.Failures != 1 || len(re.Runs) != 1 || re.Runs[0].Stage != "triage" || re.Runs[0].Outcome != "failed" {
		t.Fatalf("async triage error = %+v", re)
	}

	// 5. Repo shift before drain discards triage outcome while keeping telemetry, and repo change in stepFoundAsync clears prior fields.
	eShift := newEnv(t)
	rShift := store.Record{
		ID:          "KW-12",
		Source:      "jira",
		State:       store.Found,
		PriorPlan:   "old plan",
		PriorTicket: "old ticket",
		Ticket:      tickets.Ticket{Source: "jira", Key: "KW-12", Repo: "repoA", Repos: []string{"repoA"}, Title: "T", Body: "B"},
	}
	if err := eShift.table.Put(rShift); err != nil {
		t.Fatal(err)
	}
	resShift := modelResult{
		id:          "KW-12",
		kind:        store.Found,
		triagedRepo: "repoB",
		triage:      Triage{Workable: true, Kind: "bugfix", Risk: "low", Reason: "ok"},
		triageRun:   &StageRun{Model: task.Model{ID: "m-triage"}, Rounds: 1, Usage: task.Usage{Input: 111}},
	}
	if err := eShift.o.applyFoundResult(&rShift, resShift, eShift.o.Now()); err != nil {
		t.Fatalf("applyFoundResult(shift) = %v", err)
	}
	if rShift.State != store.Found || rShift.Plan != "" || len(rShift.Runs) != 1 || rShift.Runs[0].Stage != "triage" {
		t.Fatalf("after repo shift applyFoundResult = %+v", rShift)
	}
	// stepFoundAsync with ticket repo change clears PriorPlan and PriorTicket.
	poolShift := NewModelPool(2)
	defer poolShift.Close()
	eShift.o.Pool = poolShift
	eShift.o.Triager = nil
	eShift.tick(t)
	if rs := recordState(t, eShift.table, "KW-12"); rs.PriorPlan != "" || rs.PriorTicket != "" {
		t.Fatalf("stepFoundAsync repo change kept prior fields: %+v", rs)
	}

	// 6. Completed triage result invalidated by sameTicketSnapshot when ticket edits before drain,
	// and repo change during Triaged (requeueEditedTriaged) clears PriorPlan and PriorTicket.
	eStale := newEnv(t)
	eStale.o.NeedsApproval = nil
	poolStale := NewModelPool(2)
	defer poolStale.Close()
	var wakesStale atomic.Int32
	poolStale.SetWake(func() { wakesStale.Add(1) })
	staleMock := newAsyncModularMock()
	eStale.o.Pool = poolStale
	eStale.o.Triager, eStale.o.Planner = staleMock, staleMock

	eStale.tick(t) // submits triage for original ticket
	waitUntil(t, func() bool { return wakesStale.Load() >= 1 && !poolStale.InFlight("KW-12") }, "stale triage done")

	tkStale := eStale.src.tickets["KW-12"]
	tkStale.Body = "edited before drain"
	eStale.src.tickets["KW-12"] = tkStale

	eStale.tick(t) // discards stale triage result via sameTicketSnapshot and re-submits edited ticket
	if rMid := recordState(t, eStale.table, "KW-12"); rMid.State != store.Found || rMid.Plan != "" {
		t.Fatalf("after stale triage discard = %+v, want Found with empty Plan", rMid)
	}
	waitUntil(t, func() bool { return wakesStale.Load() >= 2 && !poolStale.InFlight("KW-12") }, "fresh triage done")
	eStale.tick(t) // drains fresh triage -> Triaged, submits plan
	waitUntil(t, func() bool { return wakesStale.Load() >= 3 && !poolStale.InFlight("KW-12") }, "fresh plan done")
	eStale.tick(t) // drains fresh plan -> Planned -> Queued
	if rFresh := recordState(t, eStale.table, "KW-12"); rFresh.State != store.Queued || rFresh.Task.Plan != "1. Plan for edited before drain" {
		t.Fatalf("after fresh plan drain = %+v, want Queued with fresh plan", rFresh)
	}

	eTriRepo := newEnv(t)
	rTri := store.Record{
		ID:          "KW-12",
		Source:      "jira",
		State:       store.Triaged,
		Kind:        "feature",
		Risk:        "low",
		PriorPlan:   "repoA plan",
		PriorTicket: "repoA ticket",
		Ticket:      tickets.Ticket{Source: "jira", Key: "KW-12", Repo: "repoA", Repos: []string{"repoA"}, Title: "T", Body: "B"},
	}
	if err := eTriRepo.table.Put(rTri); err != nil {
		t.Fatal(err)
	}
	poolTri := NewModelPool(2)
	defer poolTri.Close()
	eTriRepo.o.Pool = poolTri
	eTriRepo.tick(t)
	if rAfterTri := recordState(t, eTriRepo.table, "KW-12"); rAfterTri.State != store.Found || rAfterTri.PriorPlan != "" || rAfterTri.PriorTicket != "" {
		t.Fatalf("requeueEditedTriaged repo change = %+v, want Found with cleared prior fields", rAfterTri)
	}
}

func TestAsyncPoolPropagatesAndClonesPlanTargets(t *testing.T) {
	t.Parallel()
	sha1 := strings.Repeat("1", 40)
	sha2 := strings.Repeat("2", 40)
	t1 := []task.PlanTarget{{Path: "a.go", BlobSHA: strings.Repeat("a", 40), Symbols: []string{"Foo"}}}
	t2 := []task.PlanTarget{{Path: "b.go", BlobSHA: strings.Repeat("b", 40), Symbols: []string{"Bar"}}}

	// cloneRecord deep-copies PlanTargets, PriorTargets, TotalByModel, and TotalByStage.
	orig := store.Record{
		ID:           "KW-12",
		PlanBaseSHA:  sha1,
		PlanTargets:  task.ClonePlanTargets(t1),
		PriorTargets: task.ClonePlanTargets(t2),
		TotalByModel: map[string]store.Total{"m1": {Runs: 1}},
		TotalByStage: map[string]store.Total{store.StageRun: {Runs: 1}},
	}
	cp := cloneRecord(orig)
	cp.PlanTargets[0].Symbols[0] = "Mutated"
	cp.PriorTargets[0].Symbols[0] = "MutatedPrior"
	cp.TotalByModel["m1"] = store.Total{Runs: 99}
	cp.TotalByStage[store.StageRun] = store.Total{Runs: 99}
	if orig.PlanTargets[0].Symbols[0] != "Foo" || orig.PriorTargets[0].Symbols[0] != "Bar" {
		t.Fatal("cloneRecord aliased PlanTargets or PriorTargets Symbols")
	}
	if orig.TotalByModel["m1"].Runs != 1 || orig.TotalByStage[store.StageRun].Runs != 1 {
		t.Fatal("cloneRecord aliased TotalByModel or TotalByStage")
	}

	// Async modular flow propagates PlanBaseSHA and PlanTargets into Record and Task.
	e := newEnv(t)
	e.o.NeedsApproval = nil
	pool := NewModelPool(2)
	defer pool.Close()
	var wakes atomic.Int32
	pool.SetWake(func() { wakes.Add(1) })
	e.o.Pool = pool
	bot := &targetPlanBot{
		triageFn: func(planner.Input) (Triage, *StageRun, error) {
			return Triage{Workable: true, Kind: "feature", Risk: "low", Reason: "ok"},
				&StageRun{Model: task.Model{ID: "m"}, Rounds: 1, Usage: task.Usage{Input: 50}}, nil
		},
		targetFn: func(planner.Input) (PlanResult, *StageRun, error) {
			return PlanResult{
				Plan:        "1. Edit b.go",
				PlanBaseSHA: sha2,
				Targets:     task.ClonePlanTargets(t2),
			}, &StageRun{Model: task.Model{ID: "m"}, Rounds: 1, Usage: task.Usage{Input: 90}}, nil
		},
	}
	e.o.Triager, e.o.Planner = bot, bot

	e.tick(t) // submits triage
	waitUntil(t, func() bool { return wakes.Load() >= 1 && !pool.InFlight("KW-12") }, "triage done")
	e.tick(t) // drains triage -> Triaged, submits plan
	waitUntil(t, func() bool { return wakes.Load() >= 2 && !pool.InFlight("KW-12") }, "plan done")
	e.tick(t) // drains plan -> Planned -> Queued
	r := recordState(t, e.table, "KW-12")
	if r.State != store.Queued || r.PlanBaseSHA != sha2 || !task.EqualPlanTargets(r.PlanTargets, t2) || r.Task.PlanBaseSHA != sha2 || !task.EqualPlanTargets(r.Task.PlanTargets, t2) {
		t.Fatalf("async modular targets = %+v", r)
	}

	// Async SubmitPlan via StageTargetGriller propagates PlanBaseSHA and PlanTargets.
	e2 := newEnv(t)
	e2.o.NeedsApproval = func(store.Record) bool { return true }
	pool2 := NewModelPool(2)
	defer pool2.Close()
	var wakes2 atomic.Int32
	pool2.SetWake(func() { wakes2.Add(1) })
	e2.o.Pool = pool2
	e2.o.Planner = bot
	rec2 := store.Record{
		ID: "KW-12", Source: "jira", State: store.Triaged, Kind: "feature", Risk: "low",
		Ticket: e2.src.tickets["KW-12"],
	}
	if err := e2.table.Put(rec2); err != nil {
		t.Fatal(err)
	}
	e2.tick(t) // submits plan
	waitUntil(t, func() bool { return wakes2.Load() >= 1 && !pool2.InFlight("KW-12") }, "plan done")
	e2.tick(t) // drains -> Planned -> Approval
	r2 := recordState(t, e2.table, "KW-12")
	if r2.State != store.Approval || r2.PlanBaseSHA != sha2 || !task.EqualPlanTargets(r2.PlanTargets, t2) {
		t.Fatalf("async plan targets = %+v", r2)
	}
}
