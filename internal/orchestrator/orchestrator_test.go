package orchestrator

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/flow"
	"github.com/jkjamies/agy-sdlc/internal/queue"
	"github.com/jkjamies/agy-sdlc/internal/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/store"
	"github.com/jkjamies/agy-sdlc/internal/task"
	"github.com/jkjamies/agy-sdlc/internal/tickets"
)

var ctx = context.Background()

// fakeSource is a ticket system holding tickets in memory.
type fakeSource struct {
	tickets  map[string]tickets.Ticket
	comments []string
	links    []string
	linkErr  error
}

func (f *fakeSource) Name() string { return "jira" }
func (f *fakeSource) Find(context.Context) ([]tickets.Ticket, error) {
	var out []tickets.Ticket
	for _, t := range f.tickets {
		out = append(out, t)
	}
	return out, nil
}
func (f *fakeSource) Get(_ context.Context, key string) (tickets.Ticket, bool, error) {
	t, ok := f.tickets[key]
	return t, ok, nil
}
func (f *fakeSource) Comment(_ context.Context, key, text string) error {
	f.comments = append(f.comments, key+": "+text)
	return nil
}
func (f *fakeSource) Link(_ context.Context, key, title, url string) error {
	if f.linkErr != nil {
		return f.linkErr
	}
	f.links = append(f.links, key+" "+url)
	return nil
}

// fakeGitHub scripts what publishing and review do.
type fakeGitHub struct {
	published  []task.Task
	publishErr error
	handOff    bool
	plans      []flow.Plan
	state      flow.PRState
}

func (g *fakeGitHub) Publish(_ context.Context, t task.Task) (flow.Published, error) {
	if g.publishErr != nil {
		return flow.Published{}, g.publishErr
	}
	g.published = append(g.published, t)
	if g.handOff {
		return flow.Published{HandedOff: true}, nil
	}
	return flow.Published{PR: 7, URL: "https://github.com/o/r/pull/7", Commit: "abc"}, nil
}
func (g *fakeGitHub) PlanRound(context.Context, string, int) (flow.Plan, error) {
	if len(g.plans) == 0 {
		return flow.Plan{Reason: "no unanswered threads"}, nil
	}
	p := g.plans[0]
	g.plans = g.plans[1:]
	return p, nil
}
func (g *fakeGitHub) State(context.Context, string, int) (flow.PRState, error) {
	if g.state == "" {
		return flow.PROpen, nil
	}
	return g.state, nil
}

type env struct {
	o      *Orchestrator
	src    *fakeSource
	gh     *fakeGitHub
	q      queue.Dir
	table  store.Dir
	ticket tickets.Ticket
}

func newEnv(t *testing.T) *env {
	clock := time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC)
	now := func() time.Time { clock = clock.Add(time.Second); return clock }
	tk := tickets.Ticket{Source: "jira", Key: "KW-12", URL: "https://x.atlassian.net/browse/KW-12", Title: "Add lastmod", Body: "Please.", Repo: "kodalitywasm"}
	e := &env{src: &fakeSource{tickets: map[string]tickets.Ticket{"KW-12": tk}}, gh: &fakeGitHub{},
		q: queue.Dir{Root: t.TempDir(), Now: now}, table: store.Dir{Root: t.TempDir()}, ticket: tk}
	e.o = &Orchestrator{
		Table: e.table, Queue: e.q, GitHub: e.gh, Label: "AGY", Now: now,
		Sources: func(context.Context) ([]tickets.Source, error) { return []tickets.Source{e.src}, nil },
		Repos: func(name string) (repoconfig.Config, error) {
			return repoconfig.Config{Name: name, BaseBranch: "main"}, nil
		},
	}
	return e
}

func (e *env) tick(t *testing.T) {
	t.Helper()
	if err := e.o.Tick(ctx); err != nil {
		t.Fatalf("Tick: %v", err)
	}
}

func (e *env) record(t *testing.T) store.Record {
	t.Helper()
	r, ok, err := e.table.Get("KW-12")
	if err != nil || !ok {
		t.Fatalf("no record: %v", err)
	}
	return r
}

// work stands in for the worker: it takes the next task and reports outcome.
func (e *env) work(t *testing.T, outcome task.Outcome, reason string) task.Task {
	t.Helper()
	it, claim, ok, err := e.q.Claim()
	if err != nil || !ok {
		t.Fatalf("nothing to work on: %v", err)
	}
	if err := e.q.Finish(claim, queue.Done{TaskID: it.Task.ID, Outcome: outcome, Reason: reason}); err != nil {
		t.Fatal(err)
	}
	return it.Task
}

func (e *env) want(t *testing.T, s store.State) store.Record {
	t.Helper()
	r := e.record(t)
	if r.State != s {
		t.Fatalf("state = %s (%s), want %s", r.State, r.Reason, s)
	}
	return r
}

func TestATicketBecomesAMergedPullRequest(t *testing.T) {
	e := newEnv(t)
	e.tick(t) // intake, then one step: triaged
	e.want(t, store.Triaged)
	e.tick(t)
	e.want(t, store.Planned)
	e.tick(t)
	r := e.want(t, store.Queued)
	if r.Task.ID != "KW-12" || r.Task.Kind != task.KindNew || r.Task.BaseRef != "main" || r.Attempts != 1 {
		t.Fatalf("task = %+v, attempts %d", r.Task, r.Attempts)
	}
	e.tick(t) // nothing to do while the worker works
	e.want(t, store.Queued)
	e.work(t, task.ReadyForPR, "every check passed")
	e.tick(t) // the result moves it to verified, then it is published
	r = e.want(t, store.Published)
	if r.PR != 7 || !r.Linked || len(e.src.links) != 1 || len(e.gh.published) != 1 {
		t.Fatalf("record = %+v, links %v", r, e.src.links)
	}
	e.gh.state = flow.PRMerged
	e.tick(t)
	e.want(t, store.Merged)
	// A merged record never comes back, even while the ticket still qualifies.
	e.tick(t)
	if list, _ := e.table.List(); len(list) != 1 {
		t.Fatalf("%d records; the ticket must not start new work", len(list))
	}
}

func TestATicketThatStopsQualifyingIsClosed(t *testing.T) {
	e := newEnv(t)
	e.o.Sources = func(context.Context) ([]tickets.Source, error) { return []tickets.Source{e.src}, nil }
	if err := e.o.intake(ctx, []tickets.Source{e.src}); err != nil {
		t.Fatal(err)
	}
	delete(e.src.tickets, "KW-12")
	e.tick(t)
	e.want(t, store.Closed)
}

type decline struct{}

func (decline) Triage(context.Context, store.Record) (Triage, error) {
	return Triage{Workable: false, Reason: "it asks for a production database change"}, nil
}

func TestTriageCanDecline(t *testing.T) {
	e := newEnv(t)
	e.o.Triager = decline{}
	e.tick(t)
	e.want(t, store.Declined)
	if len(e.src.comments) != 1 || !strings.Contains(e.src.comments[0], "production database") {
		t.Fatalf("comments = %v", e.src.comments)
	}
}

func TestApprovalWaitsForTheOwner(t *testing.T) {
	e := newEnv(t)
	approved := false
	e.o.NeedsApproval = func(store.Record) bool { return true }
	e.o.Approved = func(context.Context, store.Record) (bool, error) { return approved, nil }
	for i := 0; i < 3; i++ {
		e.tick(t)
	}
	e.want(t, store.Approval)
	if len(e.src.comments) != 1 || !strings.Contains(e.src.comments[0], "/approve") {
		t.Fatalf("comments = %v", e.src.comments)
	}
	e.tick(t)
	e.want(t, store.Approval)
	approved = true
	e.tick(t)
	e.want(t, store.Queued)
}

func TestFailuresAreRetriedThenHandedToAPerson(t *testing.T) {
	e := newEnv(t)
	e.o.MaxAttempts = 2
	for i := 0; i < 3; i++ {
		e.tick(t)
	}
	e.work(t, task.Failed, "agy denied command")
	e.tick(t)
	if r := e.want(t, store.Queued); r.Attempts != 2 {
		t.Fatalf("attempts = %d", r.Attempts)
	}
	e.work(t, task.Failed, "agy denied command")
	e.tick(t)
	e.want(t, store.Waiting)
	if len(e.src.comments) != 1 || !strings.Contains(e.src.comments[0], "failed 2 times") {
		t.Fatalf("comments = %v", e.src.comments)
	}
	// Nothing restarts it on its own, however often it ticks.
	e.tick(t)
	e.want(t, store.Waiting)
	if err := e.o.Retry("KW-12"); err != nil {
		t.Fatal(err)
	}
	e.want(t, store.Found)
}

func TestNeedsHumanStopsWithANote(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < 3; i++ {
		e.tick(t)
	}
	leaked := "ghs_" + strings.Repeat("Ab1", 12)
	e.work(t, task.NeedsHuman, "the agent reported the ticket blocked: which feed? "+leaked)
	e.tick(t)
	e.want(t, store.Waiting)
	if len(e.src.comments) != 1 || strings.Contains(e.src.comments[0], leaked) {
		t.Fatalf("comments = %v; the note must withhold the credential", e.src.comments)
	}
}

func TestReviewRoundsRunUntilMerge(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < 3; i++ {
		e.tick(t)
	}
	e.work(t, task.ReadyForPR, "clean")
	e.tick(t)
	e.want(t, store.Published)

	fix := task.Task{ID: "kodalitywasm-pr7-r1", Kind: task.KindResolve, Repo: "kodalitywasm",
		PR: &task.PullRequest{Number: 7, Round: 1}}
	e.gh.plans = []flow.Plan{{Task: &fix, Reason: "1 unanswered threads"}}
	e.tick(t)
	if r := e.want(t, store.Fixing); r.Task.ID != fix.ID {
		t.Fatalf("task = %s", r.Task.ID)
	}
	if got := e.work(t, task.ReadyForPR, "clean"); got.ID != fix.ID {
		t.Fatalf("worked on %s", got.ID)
	}
	e.tick(t)
	e.want(t, store.Published)
	if len(e.gh.published) != 2 || e.gh.published[1].ID != fix.ID {
		t.Fatalf("published = %v", e.gh.published)
	}
	e.gh.state = flow.PRMerged
	e.tick(t)
	e.want(t, store.Merged)
}

func TestAFixRoundThatNeedsAPersonIsHandedOffThroughPublish(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < 3; i++ {
		e.tick(t)
	}
	e.work(t, task.ReadyForPR, "clean")
	e.tick(t)
	fix := task.Task{ID: "kodalitywasm-pr7-r1", Kind: task.KindResolve, PR: &task.PullRequest{Number: 7, Round: 1}}
	e.gh.plans = []flow.Plan{{Task: &fix}}
	e.tick(t)
	e.work(t, task.NeedsHuman, "touched .github/")
	e.gh.handOff = true
	e.tick(t)
	e.want(t, store.Waiting)
}

func TestAFailedFixRoundIsPlannedAgain(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < 3; i++ {
		e.tick(t)
	}
	e.work(t, task.ReadyForPR, "clean")
	e.tick(t)
	fix := task.Task{ID: "kodalitywasm-pr7-r1", Kind: task.KindResolve, PR: &task.PullRequest{Number: 7, Round: 1}}
	e.gh.plans = []flow.Plan{{Task: &fix}, {HandedOff: true, Reason: "Fix round 1 failed 3 times"}}
	e.tick(t)
	e.work(t, task.Failed, "review rate limited")
	e.tick(t) // back to published, then planning again hands it off
	e.want(t, store.Waiting)
}

func TestALostQueueItemIsQueuedAgain(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < 3; i++ {
		e.tick(t)
	}
	// A pending task isn't queued twice.
	e.tick(t)
	if r := e.want(t, store.Queued); r.Attempts != 1 {
		t.Fatalf("attempts = %d; a pending task must not be queued twice", r.Attempts)
	}
	// The worker took it and vanished: the claim is gone, and no result came.
	_, claim, ok, _ := e.q.Claim()
	if !ok {
		t.Fatal("no claim")
	}
	if err := os.Remove(filepath.Join(e.q.Root, "claimed", claim)); err != nil {
		t.Fatal(err)
	}
	e.tick(t)
	if r := e.want(t, store.Queued); r.Attempts != 2 {
		t.Fatalf("attempts = %d; a lost task must go back in the queue", r.Attempts)
	}
	if ok, _ := e.q.Pending("KW-12"); !ok {
		t.Fatal("the lost task wasn't queued again")
	}
}

func TestPublishAndLinkFailuresResume(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < 3; i++ {
		e.tick(t)
	}
	e.work(t, task.ReadyForPR, "clean")
	e.gh.publishErr = errors.New("502")
	if err := e.o.Tick(ctx); err == nil {
		t.Fatal("a failed publish must be reported")
	}
	e.want(t, store.Verified)
	e.gh.publishErr = nil
	e.src.linkErr = errors.New("jira is down")
	if err := e.o.Tick(ctx); err == nil {
		t.Fatal("a failed link must be reported")
	}
	if r := e.want(t, store.Published); r.Linked {
		t.Fatal("linked although the link failed")
	}
	e.src.linkErr = nil
	e.tick(t)
	if r := e.want(t, store.Published); !r.Linked || len(e.gh.published) != 1 {
		t.Fatalf("record = %+v, published %d times", r, len(e.gh.published))
	}
}

func TestResultsForUnknownTasksAreDropped(t *testing.T) {
	e := newEnv(t)
	e.q.Push(task.Task{ID: "ghost"})
	e.work(t, task.ReadyForPR, "?")
	e.tick(t)
	if results, _, _ := e.q.Results(); len(results) != 0 {
		t.Fatal("an orphaned result was kept")
	}
}

func TestRecordIDs(t *testing.T) {
	for key, want := range map[string]string{"KW-12": "KW-12", "jkjamies/KodalityWasm#12": "jkjamies-KodalityWasm-12"} {
		if got := RecordID(tickets.Ticket{Key: key}); got != want {
			t.Errorf("RecordID(%q) = %q, want %q", key, got, want)
		}
	}
}
