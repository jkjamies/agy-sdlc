package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
	"github.com/jkjamies/agy-sdlc/internal/planner/planner"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/publisher/flow"
)

func TestATicketBecomesAMergedPullRequest(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
	e := newEnv(t)
	e.o.Sources = func(context.Context) ([]tickets.Source, error) { return []tickets.Source{e.src}, nil }
	if err := e.o.intake(ctx, []tickets.Source{e.src}); err != nil {
		t.Fatal(err)
	}
	delete(e.src.tickets, "KW-12")
	e.tick(t)
	e.want(t, store.Closed)
}

func TestTriageCanDecline(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.o.Triager = decline{}
	e.tick(t)
	e.want(t, store.Declined)
	if len(e.src.comments) != 1 || !strings.Contains(e.src.comments[0], "production database") {
		t.Fatalf("comments = %v", e.src.comments)
	}
}

func TestRecordIDs(t *testing.T) {
	t.Parallel()
	if got := RecordID(tickets.Ticket{Key: "KW-12"}); got != "KW-12" {
		t.Errorf("RecordID(KW-12) = %q", got)
	}
	got := RecordID(tickets.Ticket{Key: "jkjamies/KodalityWasm#12"})
	if !strings.HasPrefix(got, "jkjamies-KodalityWasm-12-") || len(got) != len("jkjamies-KodalityWasm-12-")+12 || !idOK(got) {
		t.Errorf("RecordID(jkjamies/KodalityWasm#12) = %q", got)
	}
}

func TestRecordIDsNeverCollide(t *testing.T) {
	t.Parallel()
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

type partialSource struct{ fakeSource }

func (p *partialSource) Find(ctx context.Context) ([]tickets.Ticket, error) {
	found, _ := p.fakeSource.Find(ctx)
	return found, errors.New("still more results after 20 pages")
}

func TestAPartialSearchStillTakesWhatItFound(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ps := &partialSource{fakeSource: *e.src}
	if err := e.o.intake(ctx, []tickets.Source{ps}); err == nil {
		t.Fatal("the partial search must be reported")
	}
	e.want(t, store.Found)
}

func TestATicketThatNamesNoRepoWaitsAndGoesOnOnceItNamesOne(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	unrouted := e.ticket
	unrouted.Repo = ""
	unrouted.Unrouted = "The agent can't tell which repo this ticket is for: it names none of this project's repos. Add a label naming its repo, such as repo:web-app; this project's repos are web-app, cli-app."
	e.src.tickets["KW-12"] = unrouted
	e.tick(t)
	r := e.want(t, store.Waiting)
	if len(e.src.comments) != 1 || !strings.Contains(e.src.comments[0], "repo:web-app") || !strings.Contains(e.src.comments[0], "next pass") {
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
	routed.Repo = "web-app"
	e.src.tickets["KW-12"] = routed
	e.tick(t)
	if r := e.want(t, store.Found); r.Ticket.Repo != "web-app" || !strings.Contains(r.Reason, "names its repo, web-app") {
		t.Fatalf("record = %+v", r)
	}
	for i := 0; i < 3; i++ {
		e.tick(t)
	}
	if r := e.want(t, store.Queued); r.Task.Repo != "web-app" {
		t.Fatalf("task repo = %q; the work goes where the ticket said", r.Task.Repo)
	}
}

func TestAdoptAndDropPullRequest(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tm := &fakeTeams{}
	e.o.Teams = tm
	delete(e.src.tickets, "KW-12")

	// Missing repo config and malformed PR references are refused.
	for _, bad := range []string{
		"",
		"unknown/repo#7",
		"https://github.com/o/r/issues/7",
		"https://gitlab.com/o/r/pull/7",
		"https://github.com/o/r/pull/0",
		"o/r#0",
		"no-such-id",
		"not a pr or id!",
	} {
		if _, err := e.o.Adopt(ctx, bad); err == nil {
			t.Fatalf("Adopt(%q) succeeded, want error", bad)
		}
	}
	for _, badDrop := range []string{"no-such-id", "not-found/repo#99"} {
		if _, err := e.o.Drop(ctx, badDrop); err == nil {
			t.Fatalf("Drop(%q) succeeded, want error", badDrop)
		}
	}
	// Fallback when RepoList is nil uses Repos, and GitHub.Adopt errors surface.
	savedList := e.o.RepoList
	e.o.RepoList = nil
	if _, err := e.o.Adopt(ctx, "unknown/repo#7"); err == nil {
		t.Fatal("Adopt unknown repo with RepoList=nil succeeded")
	}
	e.o.RepoList = savedList
	e.gh.adoptErr = errors.New("pull request #42 is closed, not open")
	if _, err := e.o.Adopt(ctx, "o/r#42"); err == nil {
		t.Fatal("Adopt with GitHub error succeeded")
	}
	e.gh.adoptErr = nil

	// Adopt-by-ID refuses records not dropped; Drop refuses pre-PR records (directing to cancel) and finished records; Cancel closes pre-PR waiting records.
	_ = e.table.Put(store.Record{ID: "NO-PR", State: store.Waiting, Source: "jira", Ticket: tickets.Ticket{Source: "jira", Key: "NO-PR", Repo: "kodalitywasm"}})
	if _, err := e.o.Adopt(ctx, "NO-PR"); err == nil || !strings.Contains(err.Error(), "only a dropped record") {
		t.Fatalf("Adopt(NO-PR) = %v", err)
	}
	if _, err := e.o.Drop(ctx, "NO-PR"); err == nil || !strings.Contains(err.Error(), "use cancel") {
		t.Fatalf("Drop(NO-PR) = %v, want pointer to cancel", err)
	}
	if _, err := e.o.Cancel(ctx, "NO-PR"); err != nil {
		t.Fatalf("Cancel(NO-PR) = %v", err)
	}
	if got, _, err := e.table.Get("NO-PR"); err != nil || got.State != store.Closed {
		t.Fatalf("NO-PR after Cancel = %+v, %v", got, err)
	}
	_ = e.table.Put(store.Record{ID: "MERGED-1", State: store.Merged, PR: 9, Ticket: tickets.Ticket{Key: "MERGED-1", Repo: "kodalitywasm"}})
	if _, err := e.o.Drop(ctx, "MERGED-1"); err == nil || !strings.Contains(err.Error(), "already finished") {
		t.Fatalf("Drop(MERGED-1) = %v", err)
	}
	_ = os.Remove(filepath.Join(e.table.Root, "no-pr.json"))
	_ = os.Remove(filepath.Join(e.table.Root, "merged-1.json"))

	// Adopt a new PR by URL.
	said, err := e.o.Adopt(ctx, "https://github.com/O/R/pull/42")
	if err != nil || !strings.Contains(said, "Adopted o/r#42") {
		t.Fatalf("Adopt() = %q, %v", said, err)
	}
	recs, _ := e.table.List()
	if len(recs) != 1 || recs[0].State != store.Published || recs[0].PR != 42 || recs[0].Ticket.Key != "o/r#42" || !recs[0].Linked {
		t.Fatalf("adopted record = %+v", recs)
	}
	adoptedID := recs[0].ID
	if len(tm.threads) != 1 || tm.threads[0].Key != "o/r#42" || tm.threads[0].PR != 42 {
		t.Fatalf("Teams thread on adopt = %+v", tm.threads)
	}

	// Adopting an actively tracked PR is refused and names the record.
	if _, err := e.o.Adopt(ctx, "o/r#42"); err == nil || !strings.Contains(err.Error(), adoptedID) {
		t.Fatalf("Adopt duplicate = %v", err)
	}
	if _, err := e.o.Adopt(ctx, adoptedID); err == nil || !strings.Contains(err.Error(), "already tracks") {
		t.Fatalf("Adopt active ID = %v", err)
	}

	// Plan a fix round on the adopted PR, then drop it while the fix round is queued.
	fixTask := task.Task{
		ID: "kodalitywasm-pr42-r1", Kind: task.KindResolve, Repo: "kodalitywasm", BaseRef: "main",
		Ticket: task.Ticket{Source: "github-pr", Key: "feat/x", Title: "PR #42"},
		PR: &task.PullRequest{
			Number: 42, HeadRef: "feat/x", HeadSHA: strings.Repeat("a", 40), Round: 1,
			Threads: []task.Thread{{ID: "T1", CommentID: 1, Path: "a.go", Asks: []task.Ask{{Author: "jkjamies", Body: "fix"}}}},
		},
	}
	fixTask.ApplyDefaults()
	e.gh.plans = []flow.Plan{{Task: &fixTask, Reason: "1 thread"}}
	e.tick(t)
	r, _, _ := e.table.Get(adoptedID)
	if r.State != store.Fixing {
		t.Fatalf("state = %s, want fixing", r.State)
	}

	// Drop cancels the queued fix round, moves the record to dropped, and posts Disconnect.
	said, err = e.o.Drop(ctx, adoptedID)
	if err != nil || !strings.Contains(said, "Dropped "+adoptedID) {
		t.Fatalf("Drop() = %q, %v", said, err)
	}
	if pending, _ := e.q.Pending(fixTask.ID); pending {
		t.Fatal("fix round task is still pending after Drop")
	}
	if len(e.gh.disconnected) != 1 || e.gh.disconnected[0] != "kodalitywasm#42" {
		t.Fatalf("disconnected = %v", e.gh.disconnected)
	}
	r, _, _ = e.table.Get(adoptedID)
	if r.State != store.Dropped {
		t.Fatalf("state after Drop = %s, want dropped", r.State)
	}

	// Next pass sends the dropped reply to Teams and checks whether the PR merged or closed, without calling PlanRound.
	e.gh.plans = []flow.Plan{{Task: &fixTask, Reason: "1 thread"}}
	e.tick(t)
	if len(e.gh.plans) != 1 {
		t.Fatal("PlanRound called on a dropped record")
	}
	if len(tm.replies) == 0 || tm.replies[len(tm.replies)-1].State != string(store.Dropped) {
		t.Fatalf("Teams replies after Drop = %+v", tm.replies)
	}
	if _, err := e.o.Drop(ctx, adoptedID); err == nil || !strings.Contains(err.Error(), "already dropped") {
		t.Fatalf("second Drop = %v", err)
	}

	// Re-adopting by record ID reconnects the existing record.
	said, err = e.o.Adopt(ctx, adoptedID)
	if err != nil || !strings.Contains(said, "Re-adopted o/r#42") {
		t.Fatalf("re-adopt by ID = %q, %v", said, err)
	}
	r, _, _ = e.table.Get(adoptedID)
	if r.State != store.Published || r.Reason != "re-adopted by the owner" {
		t.Fatalf("record after re-adopt = %+v", r)
	}

	// Drop by owner/repo#N and re-adopt by owner/repo#N.
	if _, err := e.o.Drop(ctx, "o/r#42"); err != nil {
		t.Fatalf("Drop by PR ref = %v", err)
	}
	if _, err := e.o.Adopt(ctx, "o/r#42"); err != nil {
		t.Fatalf("re-adopt by PR ref = %v", err)
	}
	if recs, _ := e.table.List(); len(recs) != 1 {
		t.Fatalf("expected 1 record after reconnect, got %d", len(recs))
	}

	// If a dropped PR merges on GitHub, the next pass moves it to merged (Done).
	if _, err := e.o.Drop(ctx, "o/r#42"); err != nil {
		t.Fatalf("Drop before merge = %v", err)
	}
	e.gh.state = flow.PRMerged
	e.tick(t)
	r, _, _ = e.table.Get(adoptedID)
	if r.State != store.Merged {
		t.Fatalf("dropped PR after GitHub merge = %s, want merged", r.State)
	}
}

type fakeRouter struct {
	repos []string
	err   error
}

func (f *fakeRouter) Triage(context.Context, planner.Input) (Triage, error) {
	return Triage{Workable: true, Kind: "feature", Risk: "low", Reason: "ready"}, nil
}

func (f *fakeRouter) Route(context.Context, planner.Input, []repoconfig.Config) ([]string, error) {
	return f.repos, f.err
}

func TestMultiRepoTicketsAndTriageRouting(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.o.RepoList = func() ([]repoconfig.Config, error) {
		return []repoconfig.Config{
			{Name: "kodalitywasm", CloneURL: "https://github.com/o/r.git", BaseBranch: "main"},
			{Name: "other", CloneURL: "https://github.com/o/other.git", BaseBranch: "main"},
			{Name: "inactive-shell", CloneURL: "https://github.com/o/shell.git", BaseBranch: "main"},
		}, nil
	}
	e.o.RouteRepos = func() ([]repoconfig.Config, error) {
		return []repoconfig.Config{
			{Name: "kodalitywasm", CloneURL: "https://github.com/o/r.git", BaseBranch: "main"},
			{Name: "other", CloneURL: "https://github.com/o/other.git", BaseBranch: "main"},
		}, nil
	}
	router := &fakeRouter{repos: []string{"inactive-shell"}}
	e.o.Triager = router

	// 1. An unrouted ticket where Router.Route returns only a non-candidate (filtered out by RouteRepos) waits on the ticket.
	tk := e.src.tickets["KW-12"]
	tk.Repo = ""
	tk.Repos = nil
	tk.Unrouted = "Add a repo:NAME label."
	e.src.tickets["KW-12"] = tk

	e.tick(t)
	r := e.want(t, store.Waiting)
	if len(e.src.comments) != 1 || !strings.Contains(e.src.comments[0], "Add a repo:NAME label.") {
		t.Fatalf("waiting comments = %v, record = %+v", e.src.comments, r)
	}

	// 2. When the ticket is updated (or Router.Route infers multiple repos), it routes and spawns the second repo's record.
	router.repos = []string{"kodalitywasm", "other"}
	tk.Body = "Updated body naming both repos."
	e.src.tickets["KW-12"] = tk

	e.tick(t) // revisit moves Waiting -> Found
	e.want(t, store.Found)
	e.tick(t) // Found runs Router.Route -> Triaged, and spawns KW-12-other
	r = e.want(t, store.Triaged)
	if r.Ticket.Repo != "kodalitywasm" {
		t.Fatalf("primary record repo = %q, want kodalitywasm", r.Ticket.Repo)
	}
	r2, ok, err := e.table.Get("KW-12-other")
	if err != nil || !ok || r2.Ticket.Repo != "other" || r2.State != store.Triaged {
		t.Fatalf("spawned record KW-12-other = %+v, ok=%v, err=%v", r2, ok, err)
	}

	// Both records step through Planned -> Queued -> Verified -> Published simultaneously.
	e.tick(t) // Triaged -> Planned for both
	e.want(t, store.Planned)
	if r2, _, _ = e.table.Get("KW-12-other"); r2.State != store.Planned {
		t.Fatalf("KW-12-other state = %s, want planned", r2.State)
	}
	e.tick(t) // Planned -> Queued for both
	e.want(t, store.Queued)
	if r2, _, _ = e.table.Get("KW-12-other"); r2.State != store.Queued {
		t.Fatalf("KW-12-other state = %s, want queued", r2.State)
	}
	e.work(t, task.ReadyForPR, "all checks passed")
	e.work(t, task.ReadyForPR, "all checks passed")
	e.tick(t) // collect -> Verified -> Published for both
	e.want(t, store.Published)
	if r2, _, _ = e.table.Get("KW-12-other"); r2.State != store.Published {
		t.Fatalf("KW-12-other state = %s, want published", r2.State)
	}
	if len(e.gh.published) != 2 {
		t.Fatalf("published %d PRs, want 2: %+v", len(e.gh.published), e.gh.published)
	}

	// 3. A ticket that arrives already naming multiple repos (via labels/components) spawns a record per repo on intake.
	e2 := newEnv(t)
	tk2 := e2.src.tickets["KW-12"]
	tk2.Repo = "kodalitywasm"
	tk2.Repos = []string{"kodalitywasm", "other"}
	e2.src.tickets["KW-12"] = tk2
	e2.tick(t)
	if r1, ok, _ := e2.table.Get("KW-12"); !ok || r1.Ticket.Repo != "kodalitywasm" || r1.State != store.Triaged {
		t.Fatalf("intake primary record = %+v, ok=%v", r1, ok)
	}
	if rOther, ok, _ := e2.table.Get("KW-12-other"); !ok || rOther.Ticket.Repo != "other" || rOther.State != store.Triaged {
		t.Fatalf("intake secondary record = %+v, ok=%v", rOther, ok)
	}

	// 4. If the ticket later drops "other" from its repos while waiting in Approval (or Found/Waiting), the child record KW-12-other closes instead of adopting the primary's repo.
	e2.o.NeedsApproval = func(store.Record) bool { return true }
	e2.tick(t) // Triaged -> Planned
	e2.tick(t) // Planned -> Approval
	tk2.Repo = "kodalitywasm"
	tk2.Repos = []string{"kodalitywasm"}
	e2.src.tickets["KW-12"] = tk2
	e2.tick(t) // Approval reread -> Closed for KW-12-other
	if rOther, ok, _ := e2.table.Get("KW-12-other"); !ok || rOther.State != store.Closed {
		t.Fatalf("dropped child record = %+v, ok=%v; want closed", rOther, ok)
	}
	if err := e2.o.spawnRepoRecord(store.Record{ID: "KW-12", Source: "jira"}, tk2, "other", e2.o.Now()); err != nil {
		t.Fatalf("spawnRepoRecord on closed child: %v", err)
	}
	if rOther, ok, _ := e2.table.Get("KW-12-other"); !ok || rOther.State != store.Found || rOther.Ticket.Repo != "other" {
		t.Fatalf("reopened child record = %+v, ok=%v; want found on other", rOther, ok)
	}

	// 5. If the ticket drops the primary record's repo while a child record owns the remaining target, the primary closes instead of duplicating the child's repo.
	e3 := newEnv(t)
	e3.o.NeedsApproval = func(store.Record) bool { return true }
	tk3 := e3.src.tickets["KW-12"]
	tk3.Repo = "kodalitywasm"
	tk3.Repos = []string{"kodalitywasm", "other"}
	e3.src.tickets["KW-12"] = tk3
	e3.tick(t) // intake -> Triaged for KW-12 and KW-12-other
	e3.tick(t) // Triaged -> Planned
	e3.tick(t) // Planned -> Approval
	tk3.Repo = "other"
	tk3.Repos = []string{"other"}
	e3.src.tickets["KW-12"] = tk3
	e3.tick(t) // Approval reread -> Closed for primary KW-12; KW-12-other stays in Approval
	if rPrimary, ok, _ := e3.table.Get("KW-12"); !ok || rPrimary.State != store.Closed {
		t.Fatalf("dropped primary record = %+v, ok=%v; want closed", rPrimary, ok)
	}
	if rChild, ok, _ := e3.table.Get("KW-12-other"); !ok || rChild.State != store.Approval || rChild.Ticket.Repo != "other" {
		t.Fatalf("remaining child record = %+v, ok=%v; want approval on other", rChild, ok)
	}

	// 6. An invalid repo: label added while primary and child both have repos sends both to Waiting (not Closed), and fixing the label to the child's repo alone closes the primary and resumes only the child.
	rPrimary, _, _ := e3.table.Get("KW-12")
	rPrimary.Ticket.Repo = "kodalitywasm"
	rPrimary.Ticket.Repos = []string{"kodalitywasm"}
	rPrimary.Move(store.Approval, "waiting for approval", e3.o.Now())
	_ = e3.table.Put(rPrimary)
	tk3.Repo = ""
	tk3.Repos = nil
	tk3.Labels = []string{"AGY", "repo:typo"}
	tk3.Unrouted = "No repo named typo."
	e3.src.tickets["KW-12"] = tk3
	e3.tick(t) // Approval -> Found (repo changed to "")
	e3.tick(t) // Found -> Waiting with Unrouted
	if rPrimary, ok, _ := e3.table.Get("KW-12"); !ok || rPrimary.State != store.Waiting || rPrimary.Ticket.Repo != "" {
		t.Fatalf("primary after invalid repo label = %+v, ok=%v; want waiting", rPrimary, ok)
	}
	if rChild, ok, _ := e3.table.Get("KW-12-other"); !ok || rChild.State != store.Waiting || rChild.Ticket.Repo != "" {
		t.Fatalf("child after invalid repo label = %+v, ok=%v; want waiting", rChild, ok)
	}
	tk3.Repo = "other"
	tk3.Repos = []string{"other"}
	tk3.Labels = []string{"AGY", "repo:other"}
	tk3.Unrouted = ""
	e3.src.tickets["KW-12"] = tk3
	e3.tick(t) // Waiting -> Closed for primary KW-12; Waiting -> Found for KW-12-other
	if rPrimary, ok, _ := e3.table.Get("KW-12"); !ok || rPrimary.State != store.Closed {
		t.Fatalf("primary after fixing label to child repo = %+v, ok=%v; want closed", rPrimary, ok)
	}
	if rChild, ok, _ := e3.table.Get("KW-12-other"); !ok || rChild.State != store.Found || rChild.Ticket.Repo != "other" {
		t.Fatalf("child after fixing repo label = %+v, ok=%v; want found on other", rChild, ok)
	}

	// 7. A ticket whose source sets Repo directly (with empty Repos) keeps its Repo even if labeled repo:x.
	ghTk := tickets.Ticket{
		Source: "jira",
		Key:    "KW-99",
		Title:  "Issue with repo label",
		Body:   "Body",
		Repo:   "kodalitywasm",
		Labels: []string{"AGY", "repo:backend"},
	}
	e3.src.tickets["KW-99"] = ghTk
	e3.tick(t) // New -> Found
	e3.tick(t) // Found -> Approval (keeps Repo == "kodalitywasm")
	if rGH, ok, _ := e3.table.Get("KW-99"); !ok || rGH.State != store.Planned || rGH.Ticket.Repo != "kodalitywasm" {
		t.Fatalf("ticket with repo: label and source Repo = %+v, ok=%v; want planned on kodalitywasm", rGH, ok)
	}
	if fb, ok := replanFeedback("/replan"); !ok || fb != "Please revise the plan." {
		t.Fatalf("replanFeedback(/replan) = %q, %v", fb, ok)
	}
	if fb, ok := replanFeedback("/replan   "); !ok || fb != "Please revise the plan." {
		t.Fatalf("replanFeedback(/replan spaces) = %q, %v", fb, ok)
	}
	if _, ok := replanFeedback("/replannow"); ok {
		t.Fatal("replanFeedback(/replannow) = true")
	}
	if got := ScheduleSlug("---", nil); got != "sched" {
		t.Fatalf("ScheduleSlug(---) = %q, want sched", got)
	}
	longTitle := "abcdefghijklmnopqrstuvwxyz0123456789"
	firstSlug := ScheduleSlug(longTitle, nil)
	var existing []Schedule
	for i := 1; i <= 1000; i++ {
		existing = append(existing, Schedule{ID: firstSlug}, Schedule{ID: fmt.Sprintf("%s-%d", firstSlug[:min(len(firstSlug), 32-len(fmt.Sprintf("-%d", i)))], i)})
	}
	got := ScheduleSlug(longTitle, existing)
	if len(got) > 32 {
		t.Fatalf("ScheduleSlug(longTitle) = %q, longer than 32", got)
	}
	for _, s := range existing {
		if s.ID == got {
			t.Fatalf("ScheduleSlug(longTitle) = %q, already used", got)
		}
	}
	if got := (Schedule{Cadence: CadenceWeekly, Day: "custom", At: "09:00"}).When(); got != "weekly on custom at 09:00" {
		t.Fatalf("When(custom) = %q", got)
	}
	for _, s := range []Schedule{
		{Cadence: CadenceDaily, At: "bad"},
		{Cadence: CadenceWeekly, At: "bad"},
		{Cadence: CadenceWeekly, Day: "bad", At: "09:00"},
		{Cadence: "bad"},
	} {
		if _, due := s.slotID(time.Now()); due {
			t.Fatalf("slotID(%+v) = due", s)
		}
	}
	if got := ScheduleID(store.Record{Source: "jira"}); got != "" {
		t.Fatalf("ScheduleID(jira) = %q", got)
	}
	if _, err := (&Orchestrator{}).RunSchedule(context.Background(), "x"); err == nil {
		t.Fatal("RunSchedule(no schedules) succeeded")
	}
	if got := RecordID(tickets.Ticket{Key: "---"}); !strings.HasPrefix(got, "t-") {
		t.Fatalf("RecordID(---) = %q", got)
	}
	if waiting(nil, "") != nil {
		t.Fatal("waiting(empty) != nil")
	}
	capRec := store.Record{ID: "KW-CAP"}
	for range maxDiscussionRounds + 1 {
		appendDiscussionRound(&capRec, "ok", nil, nil, time.Now())
	}
	if len(capRec.DiscussionRounds) != maxDiscussionRounds {
		t.Fatalf("appendDiscussionRound(cap) len = %d", len(capRec.DiscussionRounds))
	}
	if err := e3.o.Retry("NO-SUCH-RECORD"); err == nil {
		t.Fatal("Retry(missing) succeeded")
	}
	if _, err := e3.o.Approve("NO-SUCH-RECORD"); err == nil {
		t.Fatal("Approve(missing) succeeded")
	}
	if _, ok := replanFeedback(" /replan"); ok {
		t.Fatal("replanFeedback(leading space) = true")
	}
	if err := (Schedule{ID: "a", Repo: "kodalitywasm", Title: "t", Prompt: "p", Cadence: CadenceWeekly, At: "09:00", Day: "bad"}).Validate(); err == nil {
		t.Fatal("Validate(bad weekly day) succeeded")
	}
	if err := (Schedule{ID: "a", Repo: "kodalitywasm", Title: "t", Prompt: "p", Cadence: CadenceWeekly, At: "bad", Day: "mon"}).Validate(); err == nil {
		t.Fatal("Validate(bad weekly at) succeeded")
	}
	if err := (Schedule{ID: "a", Repo: "kodalitywasm", Title: "t", Prompt: "p", Cadence: CadenceOnce, At: "09:00", Day: "mon"}).Validate(); err == nil {
		t.Fatal("Validate(once with at/day) succeeded")
	}
	if err := (Schedule{ID: "a", Repo: "kodalitywasm", Title: "t", Prompt: "p", Cadence: CadenceDaily, At: "09:00", Day: "mon"}).Validate(); err == nil {
		t.Fatal("Validate(daily with day) succeeded")
	}
	if err := ValidateSchedules([]Schedule{{ID: "dup"}, {ID: "dup"}}); err == nil {
		t.Fatal("ValidateSchedules(dup) succeeded")
	}
	if got := (&Orchestrator{MaxAttempts: 5}).maxAttempts(); got != 5 {
		t.Fatalf("maxAttempts() = %d, want 5", got)
	}
	if _, err := find(nil, "jira"); err == nil {
		t.Fatal("find(nil, jira) succeeded")
	}
	if got := e3.o.pickPrimaryRepo(tickets.Ticket{Key: "KW-12"}, nil); got != "" {
		t.Fatalf("pickPrimaryRepo(empty) = %q, want empty", got)
	}
}
