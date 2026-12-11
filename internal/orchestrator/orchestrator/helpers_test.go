package orchestrator

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/notify"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
	"github.com/jkjamies/agy-sdlc/internal/planner/planner"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/publisher/flow"
	"github.com/jkjamies/agy-sdlc/internal/publisher/resolve"
)

var ctx = context.Background()

// fakeSource is a ticket system holding tickets in memory.
type fakeSource struct {
	tickets        map[string]tickets.Ticket
	off            bool
	findErr        error
	getErr         error
	comments       []string
	links          []string
	linkTitles     []string
	unlabeled      []string
	unlabelRepos   []string
	linkErr        error
	unlabelErr     error
	unlabelRepoErr error
	commentErr     error
	commentHook    func(context.Context) error
	commentsErr    error
	remarks        []tickets.Remark
	postedAt       time.Time // when Comment says the system recorded a comment; zero says nothing
}

func (f *fakeSource) Name() string        { return "jira" }
func (f *fakeSource) IntakeEnabled() bool { return !f.off }
func (f *fakeSource) Find(context.Context) ([]tickets.Ticket, error) {
	if f.findErr != nil {
		return nil, f.findErr
	}
	var out []tickets.Ticket
	for _, t := range f.tickets {
		out = append(out, t)
	}
	return out, nil
}
func (f *fakeSource) Get(_ context.Context, key string) (tickets.Ticket, bool, error) {
	if f.getErr != nil {
		return tickets.Ticket{}, false, f.getErr
	}
	t, ok := f.tickets[key]
	return t, ok, nil
}
func (f *fakeSource) Comment(c context.Context, key, text string) (time.Time, error) {
	if f.commentHook != nil {
		if err := f.commentHook(c); err != nil {
			return time.Time{}, err
		}
	}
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
	f.linkTitles = append(f.linkTitles, title)
	return nil
}

func (f *fakeSource) Unlabel(_ context.Context, key string) error {
	if f.unlabelErr != nil {
		return f.unlabelErr
	}
	f.unlabeled = append(f.unlabeled, key)
	delete(f.tickets, key)
	return nil
}

func (f *fakeSource) UnlabelRepo(_ context.Context, key, repo string) (bool, error) {
	if f.unlabelRepoErr != nil {
		return false, f.unlabelRepoErr
	}
	f.unlabelRepos = append(f.unlabelRepos, key+":"+repo)
	tk, ok := f.tickets[key]
	if !ok || !tickets.HasRepoLabelFor(tk.Labels, repo) {
		return false, nil
	}
	var kept []string
	for _, l := range tk.Labels {
		if !tickets.HasRepoLabelFor([]string{l}, repo) {
			kept = append(kept, l)
		}
	}
	tk.Labels = kept
	var repos []string
	if len(tk.Components) > 0 {
		for _, l := range kept {
			if after, hasPrefix := strings.CutPrefix(strings.ToLower(strings.TrimSpace(l)), "repo:"); hasPrefix && after != "" {
				repos = append(repos, after)
			}
		}
		if len(repos) == 0 {
			repos = append([]string(nil), tk.Components...)
		}
	}
	if len(tk.Components) == 0 {
		for _, r := range tk.Repos {
			if !tickets.HasRepoLabelFor([]string{"repo:" + r}, repo) {
				repos = append(repos, r)
			}
		}
	}
	tk.Repos = repos
	tk.Repo = ""
	if len(tk.Repos) > 0 {
		tk.Repo = tk.Repos[0]
	}
	f.tickets[key] = tk
	return true, nil
}

// fakeGitHub scripts what publishing and review do.
type fakeGitHub struct {
	published  []task.Task
	publishErr error
	partial    flow.Published // what a failing publish had done
	url        string
	draft      bool
	handOff    bool
	handOffErr error
	plans      []flow.Plan
	planRisks  []string
	state      flow.PRState
	handOffs   []string
	stateCalls int
	// planFails is how many of the next PlanRound calls fail, with planErr.
	planFails   int
	planErr     error
	planPartial flow.Plan
	// stateErr fails reading the pull request's state.
	stateErr error
	// answerOnly publishes a fix round that pushed nothing.
	answerOnly bool
	// unreviewed publishes a change no CodeRabbit review covers, for this
	// reason, handing it to the owner.
	unreviewed      string
	adoptedPR       resolve.PR
	adoptErr        error
	adoptedCalls    []string
	disconnected    []string
	observations    []flow.PRReviewObservation
	observeErr      error
	pubResult       *flow.Published
	publishedPRNum  int
	publishedPRURL  string
	publishedPRErr  error
	publishAccounts []string
	planAccounts    []string
	stateAccounts   []string
	adoptAccounts   []string
	dropAccounts    []string
	handOffAccounts []string
}

func (g *fakeGitHub) Adopt(_ context.Context, repo, account string, number int, agentOpened bool) (resolve.PR, error) {
	g.adoptAccounts = append(g.adoptAccounts, account)
	g.adoptedCalls = append(g.adoptedCalls, fmt.Sprintf("%s#%d:%v", repo, number, agentOpened))
	if g.adoptErr != nil {
		return resolve.PR{}, g.adoptErr
	}
	if g.adoptedPR.Number != 0 {
		return g.adoptedPR, nil
	}
	return resolve.PR{Number: number, URL: fmt.Sprintf("https://github.com/o/r/pull/%d", number), Title: "Adopted PR", Body: "Description", HeadRef: "feat/x", BaseRef: "main"}, nil
}

func (g *fakeGitHub) Disconnect(_ context.Context, repo, account string, number int) error {
	g.dropAccounts = append(g.dropAccounts, account)
	g.disconnected = append(g.disconnected, fmt.Sprintf("%s#%d", repo, number))
	return nil
}

func (g *fakeGitHub) PublishedPR(_ context.Context, _ string, _ task.Task) (int, string, error) {
	if g.publishedPRErr != nil {
		return 0, "", g.publishedPRErr
	}
	return g.publishedPRNum, g.publishedPRURL, nil
}

func (g *fakeGitHub) HandOff(_ context.Context, _, account string, _ int, why string) error {
	g.handOffAccounts = append(g.handOffAccounts, account)
	if g.handOffErr != nil {
		return g.handOffErr
	}
	g.handOffs = append(g.handOffs, why)
	return nil
}

func (g *fakeGitHub) Publish(_ context.Context, account string, t task.Task) (flow.Published, error) {
	g.publishAccounts = append(g.publishAccounts, account)
	if g.publishErr != nil {
		return g.partial, g.publishErr
	}
	g.published = append(g.published, t)
	if g.pubResult != nil {
		return *g.pubResult, nil
	}
	prURL := g.url
	if prURL == "" {
		prURL = "https://github.com/o/r/pull/7"
	}
	if g.handOff {
		return flow.Published{PR: 7, URL: prURL, Draft: g.draft, HandedOff: true}, nil
	}
	if g.answerOnly {
		return flow.Published{PR: 7, Answered: true}, nil
	}
	if t.NoPR {
		return flow.Published{Branch: t.ScheduleBranch, Commit: "abcdef1234567", Unreviewed: g.unreviewed}, nil
	}
	if g.unreviewed != "" {
		return flow.Published{PR: 7, URL: prURL, Commit: "abc", Draft: g.draft, HandedOff: true, Unreviewed: g.unreviewed}, nil
	}
	return flow.Published{PR: 7, URL: prURL, Commit: "abc", Draft: g.draft}, nil
}
func (g *fakeGitHub) PlanRound(_ context.Context, _, account string, _ int, risk string) (flow.Plan, error) {
	g.planAccounts = append(g.planAccounts, account)
	g.planRisks = append(g.planRisks, risk)
	if g.planFails > 0 {
		g.planFails--
		return g.planPartial, g.planErr
	}
	if len(g.plans) == 0 {
		return flow.Plan{Reason: "no unanswered threads"}, nil
	}
	p := g.plans[0]
	g.plans = g.plans[1:]
	return p, nil
}
func (g *fakeGitHub) ObservePR(context.Context, string, string, int) (flow.PRReviewObservation, error) {
	if g.observeErr != nil {
		return flow.PRReviewObservation{}, g.observeErr
	}
	if len(g.observations) == 0 {
		return flow.PRReviewObservation{}, nil
	}
	obs := g.observations[0]
	g.observations = g.observations[1:]
	return obs, nil
}
func (g *fakeGitHub) State(_ context.Context, _, account string, _ int) (flow.PRState, error) {
	g.stateAccounts = append(g.stateAccounts, account)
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
			return repoconfig.Config{Name: name, CloneURL: "https://github.com/o/r.git", BaseBranch: "main", Budget: task.Budget{MaxTokens: 750_000}, Spend: e.spend}, nil
		},
		RepoList: func() ([]repoconfig.Config, error) {
			return []repoconfig.Config{{Name: "kodalitywasm", CloneURL: "https://github.com/o/r.git", BaseBranch: "main", Budget: task.Budget{MaxTokens: 750_000}, Spend: e.spend}}, nil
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
	e.used[id] = task.Result{
		TaskID:      id,
		TotalTokens: tokens,
		ReviewsUsed: reviews,
		Rounds:      []task.Round{{N: 1, Usage: task.Usage{Input: tokens}}},
		FinishedAt:  e.o.Now(),
	}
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

type decline struct{}

func (decline) Triage(context.Context, planner.Input) (Triage, error) {
	return Triage{Workable: false, Reason: "it asks for a production database change"}, nil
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

type fixedPlanner string

func (p fixedPlanner) Plan(context.Context, planner.Input) (string, error) { return string(p), nil }

type grillPlanner struct {
	plan      string
	questions []string
}

func (g grillPlanner) Plan(context.Context, planner.Input) (string, error) { return g.plan, nil }

func (g grillPlanner) GrillPlan(context.Context, planner.Input) (string, []string, error) {
	return g.plan, g.questions, nil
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

func idOK(id string) bool { return plainID.MatchString(id) }

type stubPlanner struct{}

func (stubPlanner) Plan(context.Context, planner.Input) (string, error) {
	return "Edit astro.config.mjs.", nil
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

type fakeTeams struct {
	threads []notify.TeamsThread
	replies []notify.TeamsReply
	err     error
}

func (f *fakeTeams) PostThread(_ context.Context, th notify.TeamsThread) error {
	if f.err != nil {
		return f.err
	}
	f.threads = append(f.threads, th)
	return nil
}

func (f *fakeTeams) PostReply(_ context.Context, r notify.TeamsReply) error {
	if f.err != nil {
		return f.err
	}
	f.replies = append(f.replies, r)
	return nil
}

type fakeTeamsProvider struct {
	poster TeamsPoster
	err    error
}

func (p fakeTeamsProvider) Poster() (TeamsPoster, error)                         { return p.poster, p.err }
func (p fakeTeamsProvider) PostThread(context.Context, notify.TeamsThread) error { return nil }
func (p fakeTeamsProvider) PostReply(context.Context, notify.TeamsReply) error   { return nil }

func waitPoolWake(t *testing.T, woke <-chan struct{}) {
	t.Helper()
	select {
	case <-woke:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for ModelPool")
	}
}

func mustPending(t *testing.T, d queue.Dir, id string) bool {
	t.Helper()
	ok, err := d.Pending(id)
	if err != nil {
		t.Fatalf("Pending(%s): %v", id, err)
	}
	return ok
}
