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
	tickets    map[string]tickets.Ticket
	comments   []string
	links      []string
	linkErr    error
	commentErr error
	remarks    []tickets.Remark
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
	if f.commentErr != nil {
		return f.commentErr
	}
	f.comments = append(f.comments, key+": "+text)
	return nil
}
func (f *fakeSource) Comments(_ context.Context, _ string, since time.Time) ([]tickets.Remark, error) {
	var out []tickets.Remark
	for _, r := range f.remarks {
		if !r.Created.Before(since) {
			out = append(out, r)
		}
	}
	return out, nil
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
	handOffs   []string
	stateCalls int
}

func (g *fakeGitHub) HandOff(_ context.Context, _ string, _ int, why string) error {
	g.handOffs = append(g.handOffs, why)
	return nil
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
	g.stateCalls++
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
	if got := RecordID(tickets.Ticket{Key: "KW-12"}); got != "KW-12" {
		t.Errorf("RecordID(KW-12) = %q", got)
	}
	got := RecordID(tickets.Ticket{Key: "jkjamies/KodalityWasm#12"})
	if !strings.HasPrefix(got, "jkjamies-KodalityWasm-12-") || len(got) != len("jkjamies-KodalityWasm-12-")+12 || !idOK(got) {
		t.Errorf("RecordID(jkjamies/KodalityWasm#12) = %q", got)
	}
}

// toPublished runs a ticket through to an open pull request.
func toPublished(t *testing.T, e *env) {
	t.Helper()
	for i := 0; i < 3; i++ {
		e.tick(t)
	}
	e.work(t, task.ReadyForPR, "clean")
	e.tick(t)
	e.want(t, store.Published)
}

// finishLike writes a report into done/ as if the worker had run task id.
func finishLike(t *testing.T, e *env, id string, outcome task.Outcome) {
	t.Helper()
	if err := e.q.Push(task.Task{ID: id}); err != nil {
		t.Fatal(err)
	}
	_, claim, ok, err := e.q.Claim()
	if err != nil || !ok {
		t.Fatalf("claim: %v", err)
	}
	if err := e.q.Finish(claim, queue.Done{TaskID: id, Outcome: outcome, Reason: "forged"}); err != nil {
		t.Fatal(err)
	}
}

func TestAResultMovesOnlyTheRecordWaitingForIt(t *testing.T) {
	e := newEnv(t)
	toPublished(t, e)
	e.gh.state = flow.PRMerged
	e.tick(t)
	e.want(t, store.Merged)
	// A report for the merged record's old task, stale or forged, changes nothing.
	finishLike(t, e, "KW-12", task.ReadyForPR)
	e.tick(t)
	e.want(t, store.Merged)
	if len(e.gh.published) != 1 {
		t.Fatalf("published %d times; a stale result must not publish again", len(e.gh.published))
	}
	if results, _, _ := e.q.Results(); len(results) != 0 {
		t.Fatal("the stale report was kept")
	}
}

func TestAResultWithNoTaskMovesNothing(t *testing.T) {
	e := newEnv(t)
	e.o.Triager = decline{}
	e.tick(t)
	e.want(t, store.Declined) // never dispatched: its task ID is empty
	if err := os.WriteFile(filepath.Join(e.q.Root, "done", "00000000000000000001-x.json"),
		[]byte(`{"task_id":"","outcome":"needs_human","reason":"forged"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	// The report is rejected, which the pass reports.
	if err := e.o.Tick(ctx); err == nil {
		t.Fatal("a rejected report must be reported")
	}
	if r := e.want(t, store.Declined); strings.Contains(r.Reason, "forged") {
		t.Fatalf("record = %+v", r)
	}
}

func TestAPoisonReportDoesntStormTheQueue(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < 3; i++ {
		e.tick(t)
	}
	// The worker's report is garbage. It is rejected, the task counts as
	// lost, and it is retried only up to the limit.
	_, claim, _, _ := e.q.Claim()
	os.WriteFile(filepath.Join(e.q.Root, "done", claim), []byte("{garbage"), 0o600)
	os.Remove(filepath.Join(e.q.Root, "claimed", claim))
	for i := 0; i < 10; i++ {
		e.o.Tick(ctx)
		if it, c, ok, _ := e.q.Claim(); ok {
			os.Remove(filepath.Join(e.q.Root, "claimed", c))
			_ = it
		}
	}
	r := e.want(t, store.Waiting)
	if r.Attempts != 3 {
		t.Fatalf("attempts = %d; a lost task must stop at the limit", r.Attempts)
	}
}

func TestANoteThatWontPostDoesntHoldTheWork(t *testing.T) {
	e := newEnv(t)
	e.o.Triager = decline{}
	e.src.commentErr = errors.New("comment too long")
	e.o.Tick(ctx)
	r := e.want(t, store.Declined)
	if r.Note == "" {
		t.Fatal("the note was dropped at once instead of kept for another try")
	}
	for i := 0; i < postAttempts+1; i++ {
		e.o.Tick(ctx)
	}
	r = e.want(t, store.Declined)
	if r.Note != "" || !strings.Contains(r.History[len(r.History)-1].Why, "gave up posting") {
		t.Fatalf("record = %+v; the note must be dropped after its tries, with a reason", r)
	}
}

func TestFixRoundFailuresAreCountedHere(t *testing.T) {
	e := newEnv(t)
	toPublished(t, e)
	fix := task.Task{ID: "kodalitywasm-pr7-r1", Kind: task.KindResolve, PR: &task.PullRequest{Number: 7, Round: 1, HeadSHA: "abc"}}
	for i := 0; i < fixFailures; i++ {
		e.gh.plans = append(e.gh.plans, flow.Plan{Task: &fix})
	}
	for i := 0; i < fixFailures; i++ {
		e.tick(t)
		e.want(t, store.Fixing)
		// The worker failed before it could write a result: only the report says so.
		e.work(t, task.Failed, "repo config unreadable")
	}
	e.tick(t)
	r := e.want(t, store.Waiting)
	if len(e.gh.handOffs) != 1 || !strings.Contains(e.gh.handOffs[0], "failed 3 times") || r.HandOff != "" {
		t.Fatalf("handoffs = %v, record = %+v", e.gh.handOffs, r)
	}
}

func TestAFailingLinkDoesntStallThePullRequest(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < 3; i++ {
		e.tick(t)
	}
	e.work(t, task.ReadyForPR, "clean")
	e.src.linkErr = errors.New("the ticket was deleted")
	e.gh.state = flow.PRMerged
	e.o.Tick(ctx)
	e.o.Tick(ctx)
	if r := e.want(t, store.Merged); r.Linked {
		t.Fatal("linked although every link failed")
	}
}

func TestPublishingThatKeepsFailingGoesToAPerson(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < 3; i++ {
		e.tick(t)
	}
	e.work(t, task.ReadyForPR, "clean")
	e.gh.publishErr = errors.New("lease rejected")
	for i := 0; i < publishFailures; i++ {
		e.o.Tick(ctx)
	}
	e.want(t, store.Waiting)
	if len(e.src.comments) != 1 || !strings.Contains(e.src.comments[0], "publishing failed") {
		t.Fatalf("comments = %v", e.src.comments)
	}
}

func TestRecordIDsNeverCollide(t *testing.T) {
	a := RecordID(tickets.Ticket{Key: "acme-web/app#1"})
	b := RecordID(tickets.Ticket{Key: "acme/web-app#1"})
	if a == b {
		t.Fatalf("%q and %q share a record", "acme-web/app#1", "acme/web-app#1")
	}
	long := RecordID(tickets.Ticket{Key: strings.Repeat("organization", 8) + "/" + strings.Repeat("repository", 8) + "#123456"})
	if len(long) > 64 || !idOK(long) {
		t.Fatalf("RecordID() = %q (%d)", long, len(long))
	}
	if RecordID(tickets.Ticket{Key: "KW-12"}) != "KW-12" {
		t.Fatal("a Jira key must be used as it is")
	}
}

func idOK(id string) bool { return plainID.MatchString(id) }

type partialSource struct{ fakeSource }

func (p *partialSource) Find(ctx context.Context) ([]tickets.Ticket, error) {
	found, _ := p.fakeSource.Find(ctx)
	return found, errors.New("still more results after 20 pages")
}

func TestAPartialSearchStillTakesWhatItFound(t *testing.T) {
	e := newEnv(t)
	ps := &partialSource{fakeSource: *e.src}
	if err := e.o.intake(ctx, []tickets.Source{ps}); err == nil {
		t.Fatal("the partial search must be reported")
	}
	e.want(t, store.Found)
}

type planner struct{}

func (planner) Plan(context.Context, store.Record) (string, error) {
	return "Edit astro.config.mjs.", nil
}

func TestTheOwnersApproveCommentStartsTheWork(t *testing.T) {
	e := newEnv(t)
	e.o.Planner = planner{}
	e.o.NeedsApproval = func(store.Record) bool { return true }
	for i := 0; i < 3; i++ {
		e.tick(t)
	}
	r := e.want(t, store.Approval)
	asked := r.History[len(r.History)-1].At
	// Someone else's /approve, and the owner's chatter, don't count.
	e.src.remarks = []tickets.Remark{
		{ByOwner: false, Body: "/approve", Created: asked.Add(time.Minute)},
		{ByOwner: true, Body: "looks good, but wait", Created: asked.Add(time.Minute)},
	}
	e.tick(t)
	e.want(t, store.Approval)
	e.src.remarks = append(e.src.remarks, tickets.Remark{ByOwner: true, Body: "  /APPROVE\nship it", Created: asked.Add(2 * time.Minute)})
	e.tick(t)
	if r := e.want(t, store.Queued); r.Task.Plan != "Edit astro.config.mjs." {
		t.Fatalf("task plan = %q; the plan must go to the worker with the task", r.Task.Plan)
	}
}

func TestAnApprovalFromBeforeTheRequestDoesntCount(t *testing.T) {
	e := newEnv(t)
	e.o.NeedsApproval = func(store.Record) bool { return true }
	for i := 0; i < 3; i++ {
		e.tick(t)
	}
	r := e.want(t, store.Approval)
	asked := r.History[len(r.History)-1].At
	e.src.remarks = []tickets.Remark{{ByOwner: true, Body: "/approve", Created: asked.Add(-time.Hour)}}
	e.tick(t)
	e.want(t, store.Approval)
}
