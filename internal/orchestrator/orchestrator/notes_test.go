package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/notify"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/publisher/flow"
)

func TestTheTicketHearsWhenTheAgentPicksItUp(t *testing.T) {
	t.Parallel()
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
	// Stopped with a task in the same scope, Retry keeps the plan and runs from a clean checkout without re-asking approval, saying it picked the ticket up again.
	e.work(t, task.NeedsHuman, "which feed?")
	e.tick(t)
	e.want(t, store.Waiting)
	if err := e.o.Retry("KW-12"); err != nil {
		t.Fatal(err)
	}
	e.want(t, store.Planned)
	e.tick(t)
	e.want(t, store.Queued)
	if len(e.src.comments) != 3 || !strings.Contains(e.src.comments[2], "picked this up again") {
		t.Fatalf("comments = %q", e.src.comments)
	}
}

func TestANoteStillWaitingIsKeptOverThePickedUpComment(t *testing.T) {
	t.Parallel()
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
	if r := e.want(t, store.Waiting); len(r.Notes) != 1 || !strings.Contains(r.Notes[0], "which feed?") {
		t.Fatalf("notes = %q", r.Notes)
	}
	if err := e.o.Retry("KW-12"); err != nil {
		t.Fatal(err)
	}
	e.o.Tick(ctx)
	// Retried, the waiting note still waits, and isn't replaced.
	if r := e.want(t, store.Queued); len(r.Notes) != 1 || !strings.Contains(r.Notes[0], "which feed?") {
		t.Fatalf("notes = %q; the waiting note was replaced", r.Notes)
	}
	e.src.commentErr = nil
	e.tick(t)
	if n := len(e.src.comments); n != 2 || !strings.Contains(e.src.comments[1], "which feed?") {
		t.Fatalf("comments = %q", e.src.comments)
	}
}

func TestANoteThatWontPostDoesntHoldTheWork(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.o.Triager = decline{}
	e.src.commentErr = errors.New("comment too long")
	e.o.Tick(ctx)
	r := e.want(t, store.Declined)
	if len(r.Notes) == 0 {
		t.Fatal("the note was dropped at once instead of kept for another try")
	}
	for i := 0; i < postAttempts+1; i++ {
		e.o.Tick(ctx)
	}
	r = e.want(t, store.Declined)
	if len(r.Notes) != 0 || !strings.Contains(r.History[len(r.History)-1].Why, "gave up posting") {
		t.Fatalf("record = %+v; the note must be dropped after its tries, with a reason", r)
	}
}

func TestTheOwnerIsToldOnceWhenATicketNeedsThem(t *testing.T) {
	t.Parallel()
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

func TestTheOwnerIsToldWhenAPullRequestGoesReady(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
	e := newEnv(t)
	e.o.Planner = stubPlanner{}
	told := e.told()
	toApproval(t, e)
	e.tick(t)
	if len(*told) != 1 || !strings.HasPrefix((*told)[0], "KW-12 waits for your approval: ") {
		t.Fatalf("told %q", *told)
	}
}

func TestANoticeThatFailsHoldsNothingUp(t *testing.T) {
	t.Parallel()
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

func TestTeamsPostsAThreadOnPickupAndRepliesOnEachStatusUpdate(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tm := &fakeTeams{}
	e.o.Teams = tm

	// Pass 1: intake + first advance posts the root thread card.
	e.tick(t)
	if len(tm.threads) != 1 || tm.threads[0].Key != "KW-12" || tm.threads[0].State != string(store.Found) || len(tm.replies) != 0 {
		t.Fatalf("after pass 1: threads = %+v, replies = %+v", tm.threads, tm.replies)
	}

	// Pass 2: triaged -> planned (no planner model, so no noisy reply).
	e.tick(t)
	if len(tm.threads) != 1 || len(tm.replies) != 0 {
		t.Fatalf("after pass 2: threads = %+v, replies = %+v", tm.threads, tm.replies)
	}

	// Pass 3: planned -> queued replies to the thread.
	e.tick(t)
	if len(tm.replies) != 1 || tm.replies[0].Key != "KW-12" || tm.replies[0].State != string(store.Queued) {
		t.Fatalf("after pass 3: replies = %+v", tm.replies)
	}

	// Worker finishes -> verified -> published replies with the PR.
	e.work(t, task.ReadyForPR, "checks passed")
	e.tick(t)
	if len(tm.threads) != 1 || len(tm.replies) != 3 {
		t.Fatalf("after publish: threads = %+v, replies = %+v", tm.threads, tm.replies)
	}
	if got := tm.replies[2]; got.State != string(store.Published) || got.PR != 7 || got.PRURL != "https://github.com/o/r/pull/7" {
		t.Fatalf("published reply = %+v", got)
	}

	// PR merges -> final reply goes out, and the record becomes idle.
	e.gh.state = flow.PRMerged
	e.tick(t)
	if len(tm.replies) != 4 || tm.replies[3].State != string(store.Merged) {
		t.Fatalf("after merge: replies = %+v", tm.replies)
	}
}

func TestTeamsFailureGivesUpAfterPostAttemptsAndNeverHoldsWorkBack(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tm := &fakeTeams{err: errors.New("webhook 502")}
	e.o.Teams = fakeTeamsProvider{poster: nil, err: nil}
	// When Teams is disabled via provider (nil, nil), nothing is posted or failed.
	e.tick(t)
	e.o.Teams = fakeTeamsProvider{err: errors.New("bad secret")}
	if err := e.o.Tick(ctx); err == nil || !strings.Contains(err.Error(), "post to Teams") {
		t.Fatalf("Tick() with provider error = %v", err)
	}
	e.o.Teams = fakeTeamsProvider{poster: tm}
	for range postAttempts - 1 {
		if err := e.o.Tick(ctx); err == nil || !strings.Contains(err.Error(), "post to Teams") {
			t.Fatalf("Tick() = %v; want post to Teams error", err)
		}
	}
	// Work still reached Queued and gave up on Teams with a remark.
	r := e.want(t, store.Queued)
	if !strings.Contains(r.History[len(r.History)-1].Why, "gave up posting to Teams after 5 tries") {
		t.Fatalf("history = %+v", r.History)
	}
	// Later passes don't retry the dropped events; when a new event arrives
	// and PostReply fails, it also retries and gives up cleanly.
	e.work(t, task.ReadyForPR, "checks passed")
	if err := e.o.Tick(ctx); err == nil || !strings.Contains(err.Error(), "post to Teams") {
		t.Fatalf("Tick() on reply failure = %v", err)
	}
}

func TestTeamsRetriesInitialThreadOnAFinalRecord(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tm := &fakeTeams{err: errors.New("temporary failure")}
	e.o.Teams = tm
	e.o.Triager = decline{}

	// Pass 1 declines the ticket; the ticket note goes out, and the first
	// Teams thread post fails (TeamsSent == 0, TeamsAttempts == 1).
	if err := e.o.Tick(ctx); err == nil || !strings.Contains(err.Error(), "post to Teams") {
		t.Fatalf("Tick() = %v; want post to Teams error", err)
	}
	e.want(t, store.Declined)

	// Pass 2 must not treat the declined record as idle before its thread
	// has been posted.
	tm.err = nil
	e.tick(t)
	if len(tm.threads) != 1 || tm.threads[0].State != string(store.Declined) {
		t.Fatalf("threads after retry = %+v", tm.threads)
	}
}

type namedSource struct {
	*fakeSource
	name string
}

func (n *namedSource) Name() string { return n.name }

func TestPullRequestMilestonesCommentOnTicketsOnce(t *testing.T) {
	t.Parallel()
	// 1. Draft open -> Ask/Base sync (silent) -> Promoted -> Normal fix round (silent) ->
	//    Thread decision handoff -> NeedsHuman fix round -> Unreviewed fix round -> PlanRound handoff.
	e := newEnv(t)
	e.gh.draft = true
	for i := 0; i < 3; i++ {
		e.tick(t)
	}
	e.work(t, task.ReadyForPR, "clean")
	e.tick(t) // Verified -> Published (draft)
	if len(e.src.comments) != 1 || !strings.Contains(e.src.comments[0], "The agent opened https://github.com/o/r/pull/7 as a draft while checks and review run.") {
		t.Fatalf("after draft open, comments = %v", e.src.comments)
	}
	if !isIgnoredComment(strings.TrimPrefix(e.src.comments[0], "KW-12: ")) {
		t.Fatalf("agent note was not recognized by isIgnoredComment: %q", e.src.comments[0])
	}

	// Internal draft review/base-sync churn stays off the ticket.
	syncTask := &task.Task{
		ID: "KW-12", Kind: task.KindResolve, Repo: "kodalitywasm", BaseRef: "main",
		PR: &task.PullRequest{Number: 7, HeadRef: "agy/kw-12", HeadSHA: "h0", BaseSHA: strings.Repeat("2", 40), Round: 1},
	}
	e.gh.plans = []flow.Plan{
		{Asked: true, Reason: "asked CodeRabbit to review the draft"},
		{Task: syncTask, Reason: "behind main at 2222222, syncing before going ready"},
	}
	e.tick(t)
	e.tick(t) // Published -> Fixing (pure base sync)
	if r := e.want(t, store.Fixing); !strings.HasPrefix(r.Reason, "base sync 1: ") {
		t.Fatalf("base sync reason = %q, want prefix %q", r.Reason, "base sync 1: ")
	}
	e.work(t, task.ReadyForPR, "synced with main")
	e.tick(t) // Verified -> Published (still draft)
	if len(e.src.comments) != 1 {
		t.Fatalf("internal churn posted ticket comments: %v", e.src.comments)
	}

	// Promoting the draft to ready for review posts once.
	e.gh.plans = []flow.Plan{{Promoted: true, Reason: "ready for review: CodeRabbit found no blocking issues"}}
	e.tick(t)
	if len(e.src.comments) != 2 || !strings.Contains(e.src.comments[1], "The agent marked https://github.com/o/r/pull/7 ready for review.") || !strings.Contains(e.src.comments[1], "CodeRabbit found no blocking issues") {
		t.Fatalf("after promotion, comments = %v", e.src.comments)
	}

	// A clean fix round pushes and answers threads without commenting on the ticket.
	fixTask := &task.Task{
		ID: "KW-12", Kind: task.KindResolve, Repo: "kodalitywasm", BaseRef: "main",
		PR: &task.PullRequest{Number: 7, HeadRef: "agy/kw-12", HeadSHA: "h1", Round: 1},
	}
	e.gh.draft = false
	e.gh.plans = []flow.Plan{{Task: fixTask, Reason: "1 review thread"}}
	e.tick(t) // Published -> Fixing
	e.work(t, task.ReadyForPR, "addressed thread")
	e.tick(t) // Verified -> Published
	if len(e.src.comments) != 2 {
		t.Fatalf("normal fix round commented on ticket: %v", e.src.comments)
	}

	// A fix round that leaves a thread for the owner's decision comments once, and stays quiet while waiting.
	e.gh.plans = []flow.Plan{{Task: fixTask, Reason: "1 question thread"}}
	e.tick(t)
	e.work(t, task.ReadyForPR, "left question")
	e.gh.handOff = true
	e.tick(t) // Verified -> Waiting
	e.gh.handOff = false
	e.gh.plans = []flow.Plan{{HandedOff: true, Reason: "waiting on owner"}}
	e.tick(t) // still Waiting: must not duplicate
	if len(e.src.comments) != 3 || !strings.Contains(e.src.comments[2], "The agent paused on https://github.com/o/r/pull/7 and needs a person.") || !strings.Contains(e.src.comments[2], "One or more review items on the pull request need the owner's decision.") {
		t.Fatalf("after thread decision handoff, comments = %v", e.src.comments)
	}

	// Owner's review restarts into a NeedsHuman fix round.
	e.gh.plans = []flow.Plan{{Task: fixTask, Reason: "owner replied"}}
	e.tick(t)
	e.work(t, task.NeedsHuman, "schema migration needs DBA sign-off")
	e.gh.handOff = true
	e.tick(t)
	e.gh.handOff = false
	if len(e.src.comments) != 4 || !strings.Contains(e.src.comments[3], "The agent paused on https://github.com/o/r/pull/7 and needs a person.") || !strings.Contains(e.src.comments[3], "schema migration needs DBA sign-off") {
		t.Fatalf("after NeedsHuman fix round, comments = %v", e.src.comments)
	}

	// Owner's review restarts into an unreviewed fix round.
	e.gh.plans = []flow.Plan{{Task: fixTask, Reason: "owner replied again"}}
	e.tick(t)
	e.work(t, task.Unreviewed, "CodeRabbit CLI timed out")
	e.gh.unreviewed = "CodeRabbit CLI timed out"
	e.tick(t)
	e.gh.unreviewed = ""
	if len(e.src.comments) != 5 || !strings.Contains(e.src.comments[4], "No CodeRabbit review covers the latest round: CodeRabbit CLI timed out") {
		t.Fatalf("after unreviewed fix round, comments = %v", e.src.comments)
	}

	// PlanRound handing off a Published PR (such as reaching the round cap) comments once.
	rec := e.record(t)
	rec.Move(store.Published, "resumed", e.o.Now())
	_ = e.table.Put(rec)
	e.gh.plans = []flow.Plan{
		{HandedOff: true, Reason: "5 review rounds have run without settling"},
		{HandedOff: true, Reason: "5 review rounds have run without settling"},
	}
	e.tick(t)
	e.tick(t)
	if len(e.src.comments) != 6 || !strings.Contains(e.src.comments[5], "5 review rounds have run without settling") {
		t.Fatalf("after PlanRound handoff, comments = %v", e.src.comments)
	}

	// 2. Unreviewed new PR posts a single combined comment on Jira (draft and non-draft).
	for _, draft := range []bool{true, false} {
		eu := newEnv(t)
		eu.gh.draft = draft
		eu.gh.unreviewed = "CodeRabbit is disabled for this repo"
		for i := 0; i < 3; i++ {
			eu.tick(t)
		}
		eu.work(t, task.Unreviewed, eu.gh.unreviewed)
		eu.tick(t)
		eu.tick(t)
		wantLead := "The agent opened https://github.com/o/r/pull/7, waiting for a person."
		if draft {
			wantLead = "The agent opened https://github.com/o/r/pull/7 as a draft waiting for a person."
		}
		if len(eu.src.comments) != 1 || !strings.Contains(eu.src.comments[0], wantLead) || !strings.Contains(eu.src.comments[0], "No CodeRabbit review covers this change: CodeRabbit is disabled for this repo") {
			t.Fatalf("draft=%v unreviewed open comments = %v", draft, eu.src.comments)
		}
	}

	// 3. GitHub Issues skip the duplicate PR-opened note (GitHub.Link already posts it),
	//    while still receiving ready-for-review and handoff notes.
	egh := newEnv(t)
	ghSrc := &namedSource{fakeSource: egh.src, name: "github:kodalitywasm"}
	ghTicket := tickets.Ticket{
		Source: "github", Key: "o/r#12", URL: "https://github.com/o/r/issues/12",
		Title: "Fix bug", Body: "Details", Repo: "kodalitywasm",
	}
	egh.src.tickets = map[string]tickets.Ticket{"o/r#12": ghTicket}
	egh.o.Sources = func(context.Context) ([]tickets.Source, error) { return []tickets.Source{ghSrc}, nil }
	for i := 0; i < 3; i++ {
		egh.tick(t)
	}
	egh.work(t, task.ReadyForPR, "clean")
	egh.tick(t) // Verified -> Published
	if len(ghSrc.links) != 1 || len(ghSrc.comments) != 0 {
		t.Fatalf("GitHub issue after PR open: links=%v, comments=%v (want 1 link, 0 extra open comments)", ghSrc.links, ghSrc.comments)
	}
	egh.gh.plans = []flow.Plan{
		{Promoted: true, Reason: "ready for review: checks green"},
		{HandedOff: true, Reason: "owner requested changes without an actionable thread"},
	}
	egh.tick(t)
	egh.tick(t)
	if len(ghSrc.comments) != 2 || !strings.Contains(ghSrc.comments[0], "The agent marked https://github.com/o/r/pull/7 ready for review.") || !strings.Contains(ghSrc.comments[1], "The agent paused on https://github.com/o/r/pull/7 and needs a person.") {
		t.Fatalf("GitHub issue milestones = %v", ghSrc.comments)
	}

	// Unreviewed new PR on a GitHub Issue uses notePRHandoff (paired with GitHub.Link).
	eghUnrev := newEnv(t)
	ghSrc2 := &namedSource{fakeSource: eghUnrev.src, name: "github:kodalitywasm"}
	eghUnrev.src.tickets = map[string]tickets.Ticket{"o/r#12": ghTicket}
	eghUnrev.o.Sources = func(context.Context) ([]tickets.Source, error) { return []tickets.Source{ghSrc2}, nil }
	eghUnrev.gh.unreviewed = "no CLI"
	for i := 0; i < 3; i++ {
		eghUnrev.tick(t)
	}
	eghUnrev.work(t, task.Unreviewed, "no CLI")
	eghUnrev.tick(t)
	if len(ghSrc2.links) != 1 || len(ghSrc2.comments) != 1 || !strings.Contains(ghSrc2.comments[0], "The agent paused on https://github.com/o/r/pull/7 and needs a person.") {
		t.Fatalf("GitHub issue unreviewed open: links=%v, comments=%v", ghSrc2.links, ghSrc2.comments)
	}

	// 4. failFix (with credential scrubbing), spend-cap handoff on an open PR, and readFailed.
	ef := newEnv(t)
	for i := 0; i < 3; i++ {
		ef.tick(t)
	}
	ef.work(t, task.ReadyForPR, "clean")
	ef.tick(t) // open comment #1
	fakeSecret := "ghp_" + strings.Repeat("a", 36)
	for round := 0; round < fixFailures; round++ {
		ef.gh.plans = []flow.Plan{{Task: &task.Task{
			ID: "KW-12", Kind: task.KindResolve, Repo: "kodalitywasm", BaseRef: "main",
			PR: &task.PullRequest{Number: 7, HeadRef: "agy/kw-12", HeadSHA: "same", Round: 2},
		}, Reason: "failing check"}}
		ef.tick(t)
		ef.work(t, task.Failed, "compile broke with "+fakeSecret)
		ef.tick(t)
	}
	if len(ef.src.comments) != 2 || !strings.Contains(ef.src.comments[1], "The agent paused on https://github.com/o/r/pull/7 and needs a person.") || strings.Contains(ef.src.comments[1], fakeSecret) || !strings.Contains(ef.src.comments[1], "withheld") {
		t.Fatalf("failFix comments = %v", ef.src.comments)
	}

	// Spend cap reached while dispatching a fix round on an open PR posts once.
	es := newEnv(t)
	es.spend = repoconfig.Spend{MaxTokens: 1_000_000}
	for i := 0; i < 3; i++ {
		es.tick(t)
	}
	es.uses("KW-12", 1_200_000, 1)
	es.work(t, task.ReadyForPR, "clean")
	es.tick(t) // open comment #1
	es.gh.plans = []flow.Plan{
		{Task: fixTask, Reason: "1 thread"},
		{Task: fixTask, Reason: "1 thread"},
	}
	es.tick(t) // overSpent -> Waiting + comment #2
	es.tick(t) // must not duplicate even if PlanRound still returns a task
	if len(es.src.comments) != 2 || !strings.Contains(es.src.comments[1], "The ticket's spend cap is reached:") {
		t.Fatalf("overSpent PR comments = %v", es.src.comments)
	}

	// readFailed after readFailureLimit comments on the ticket alongside GitHub HandOff.
	er := newEnv(t)
	for i := 0; i < 3; i++ {
		er.tick(t)
	}
	er.work(t, task.ReadyForPR, "clean")
	er.tick(t) // open comment #1
	er.gh.stateErr = errors.New("502 Bad Gateway")
	_ = er.o.Tick(ctx)
	er.jump(readFailureLimit + time.Minute)
	_ = er.o.Tick(ctx)
	if len(er.src.comments) != 2 || !strings.Contains(er.src.comments[1], "Reading the pull request has failed since") {
		t.Fatalf("readFailed comments = %v", er.src.comments)
	}

	// 5. Adopted standalone PR (github-pr) stays silent on ticket sources while still handing off on GitHub.
	ea := newEnv(t)
	if _, err := ea.o.Adopt(ctx, "o/r#7"); err != nil {
		t.Fatalf("Adopt: %v", err)
	}
	ea.gh.plans = []flow.Plan{
		{Promoted: true, Reason: "ready for review: clean"},
		{HandedOff: true, Reason: "needs owner"},
	}
	ea.tick(t)
	ea.tick(t)
	if len(ea.src.comments) != 0 {
		t.Fatalf("adopted PR posted ticket comments: %v", ea.src.comments)
	}

	// 6. Note and HandOff deliver independently when one side has a transient outage.
	ep := newEnv(t)
	for i := 0; i < 3; i++ {
		ep.tick(t)
	}
	ep.work(t, task.ReadyForPR, "clean")
	ep.tick(t) // open comment #1
	ep.src.commentErr = errors.New("jira 503")
	ep.gh.stateErr = errors.New("gh read down")
	_ = ep.o.Tick(ctx)
	ep.jump(readFailureLimit + time.Minute)
	if err := ep.o.Tick(ctx); err == nil {
		t.Fatal("expected Jira comment failure to surface")
	}
	// GitHub HandOff succeeded on the first try despite Jira failing.
	if len(ep.gh.handOffs) != 1 || len(ep.src.comments) != 1 {
		t.Fatalf("after Jira outage: handOffs=%v, comments=%v", ep.gh.handOffs, ep.src.comments)
	}
	ep.src.commentErr = nil
	ep.gh.stateErr = nil
	ep.tick(t)
	// Jira now receives the note, and GitHub does NOT receive a duplicate HandOff.
	if len(ep.gh.handOffs) != 1 || len(ep.src.comments) != 2 {
		t.Fatalf("after Jira recovery: handOffs=%v, comments=%v", ep.gh.handOffs, ep.src.comments)
	}

	// Symmetric case: GitHub HandOff fails first while Jira Comment succeeds.
	ep2 := newEnv(t)
	for i := 0; i < 3; i++ {
		ep2.tick(t)
	}
	ep2.work(t, task.ReadyForPR, "clean")
	ep2.tick(t) // open comment #1
	ep2.gh.handOffErr = errors.New("github 503")
	ep2.gh.stateErr = errors.New("gh read down")
	_ = ep2.o.Tick(ctx)
	ep2.jump(readFailureLimit + time.Minute)
	if err := ep2.o.Tick(ctx); err == nil {
		t.Fatal("expected GitHub HandOff failure to surface")
	}
	if len(ep2.src.comments) != 2 || len(ep2.gh.handOffs) != 0 {
		t.Fatalf("after GitHub outage: handOffs=%v, comments=%v", ep2.gh.handOffs, ep2.src.comments)
	}
	ep2.gh.handOffErr = nil
	ep2.gh.stateErr = nil
	ep2.tick(t)
	if len(ep2.src.comments) != 2 || len(ep2.gh.handOffs) != 1 {
		t.Fatalf("after GitHub recovery: handOffs=%v, comments=%v", ep2.gh.handOffs, ep2.src.comments)
	}

	// 7. Fallback lead text when PRURL is missing or not a valid pull request URL, and FIFO note preservation.
	recNoURL := store.Record{ID: "KW-12", Source: "jira", PR: 7, Ticket: tickets.Ticket{Source: "jira", Key: "KW-12"}}
	ep2.o.notePROpened(&recNoURL, false)
	if len(recNoURL.Notes) != 0 {
		t.Fatalf("notePROpened without valid PRURL queued %v", recNoURL.Notes)
	}
	ep2.o.notePRReady(&recNoURL, "ready for review: clean")
	if len(recNoURL.Notes) != 1 || !strings.Contains(recNoURL.Notes[0], "The agent marked the pull request ready for review.") {
		t.Fatalf("notePRReady fallback = %v", recNoURL.Notes)
	}
	ep2.o.notePRHandoff(&recNoURL, "stopped")
	if len(recNoURL.Notes) != 2 || !strings.Contains(recNoURL.Notes[1], "The agent paused on the pull request and needs a person.") {
		t.Fatalf("notePRHandoff queued = %v", recNoURL.Notes)
	}

	// 8. Transient Jira failure across milestones preserves opening, ready, and handoff notes in order without resetting retry counts.
	eq := newEnv(t)
	eq.gh.url = "https://github.com/acme-fix/bug-fixes/pull/7"
	eq.gh.draft = true
	for i := 0; i < 3; i++ {
		eq.tick(t)
	}
	eq.src.commentErr = errors.New("jira 503")
	eq.work(t, task.ReadyForPR, "clean")
	_ = eq.o.Tick(ctx) // Verified -> Published; opening note fails try #1
	if r := eq.record(t); r.NoteAttempts != 1 || len(r.Notes) != 1 || !strings.Contains(r.Notes[0], "https://github.com/acme-fix/bug-fixes/pull/7") {
		t.Fatalf("after opening note failure: attempts=%d notes=%v", r.NoteAttempts, r.Notes)
	}
	eq.gh.plans = []flow.Plan{{Promoted: true, Reason: "ready for review: CodeRabbit reviewed 1111111"}}
	_ = eq.o.Tick(ctx) // opening note fails try #2; ready-for-review queues behind it without resetting NoteAttempts
	if r := eq.record(t); r.NoteAttempts != 2 || len(r.Notes) != 2 {
		t.Fatalf("after promotion during Jira outage: attempts=%d notes=%v", r.NoteAttempts, r.Notes)
	}
	eq.src.commentErr = nil
	eq.tick(t) // Jira recovers -> drains opening note then ready note in order, with acme-fix/bug-fixes URL intact
	if len(eq.src.comments) != 2 || !strings.Contains(eq.src.comments[0], "The agent opened https://github.com/acme-fix/bug-fixes/pull/7 as a draft") || !strings.Contains(eq.src.comments[1], "The agent marked https://github.com/acme-fix/bug-fixes/pull/7 ready for review.") {
		t.Fatalf("drained milestone comments = %v", eq.src.comments)
	}

	// 9. Straddling credential in fix-round NeedsHuman is scrubbed before store truncation, and failed HandOff on overSpent PR never loops.
	eh := newEnv(t)
	for i := 0; i < 3; i++ {
		eh.tick(t)
	}
	eh.work(t, task.ReadyForPR, "clean")
	eh.tick(t)
	eh.gh.plans = []flow.Plan{{Task: fixTask, Reason: "1 thread"}}
	eh.tick(t)
	straddleReason := strings.Repeat("z", 965) + " " + fakeSecret
	eh.work(t, task.NeedsHuman, straddleReason)
	eh.gh.handOff = true
	eh.tick(t)
	eh.tick(t)
	if r := eh.record(t); strings.Contains(r.Reason, "ghp_") || strings.Contains(eh.src.comments[len(eh.src.comments)-1], "ghp_") || !strings.Contains(eh.src.comments[len(eh.src.comments)-1], "withheld") {
		t.Fatalf("straddling secret leaked: reason=%q comment=%q", r.Reason, eh.src.comments[len(eh.src.comments)-1])
	}

	esFail := newEnv(t)
	esFail.spend = repoconfig.Spend{MaxTokens: 1_000_000}
	for i := 0; i < 3; i++ {
		esFail.tick(t)
	}
	esFail.uses("KW-12", 1_200_000, 1)
	esFail.work(t, task.ReadyForPR, "clean")
	esFail.tick(t) // open comment #1
	esFail.gh.handOffErr = errors.New("github 500")
	for i := 0; i < postAttempts+2; i++ {
		esFail.gh.plans = []flow.Plan{{Task: fixTask, Reason: "1 thread"}}
		_ = esFail.o.Tick(ctx)
	}
	if r := esFail.record(t); len(esFail.src.comments) != 2 || !strings.HasPrefix(r.Reason, "The ticket's spend cap is reached:") || r.HandOff != "" {
		t.Fatalf("overSpent with failing GitHub HandOff looped: comments=%d reason=%q handOff=%q", len(esFail.src.comments), r.Reason, r.HandOff)
	}
	for _, agentNote := range []string{
		askDropped,
		"The agent needs a person to take this ticket further.",
		"The agent won't take this ticket.",
		"The agent picked this up again, from the start.",
		"The agent stopped: triage failed 3 times.",
		"The agent failed 3 times and stopped.",
		"The agent opened https://github.com/o/r/pull/7.",
		"The agent marked https://github.com/o/r/pull/7 ready for review.",
		"The agent paused on the pull request and needs a person.",
		"No repository named. Once it names one, the agent takes it up on the next pass.",
	} {
		if !isIgnoredComment(agentNote) {
			t.Fatalf("isIgnoredComment(%q) = false, want true", agentNote)
		}
	}
	for _, ownerReply := range []string{
		"The agent's second option sounds right.",
		"The agent should use the existing endpoint.",
	} {
		if isIgnoredComment(ownerReply) {
			t.Fatalf("isIgnoredComment(%q) = true, want false", ownerReply)
		}
	}

	// 10. Multi-item note queue deduplicates repeats, enforces maxPendingNotes, and advances past a 5-try failure.
	ed := newEnv(t)
	recQ := store.Record{ID: "KW-12", Source: "jira", PR: 7, PRURL: "https://github.com/o/r/pull/7", Ticket: tickets.Ticket{Source: "jira", Key: "KW-12"}}
	ed.o.notePROpened(&recQ, true)
	ed.o.notePROpened(&recQ, true) // duplicate of head ignored
	ed.o.notePRReady(&recQ, "ready for review: clean")
	ed.o.notePRReady(&recQ, "ready for review: clean") // duplicate in queue ignored
	ed.o.notePRHandoff(&recQ, "needs decision")
	if len(recQ.Notes) != 3 {
		t.Fatalf("Notes len = %d, want 3: %v", len(recQ.Notes), recQ.Notes)
	}
	ed.src.commentErr = errors.New("jira 503")
	for i := 0; i < postAttempts; i++ {
		_, _ = ed.o.post(ctx, &recQ, []tickets.Source{ed.src}, false, true)
	}
	// Head note gave up after 5 tries; ready note moved to Notes[0] with 2 items remaining in Notes.
	if len(recQ.Notes) != 2 || !strings.Contains(recQ.Notes[0], "ready for review") || recQ.NoteAttempts != 0 {
		t.Fatalf("after head give-up: notes=%v attempts=%d", recQ.Notes, recQ.NoteAttempts)
	}
	ed.src.commentErr = nil
	_, _ = ed.o.post(ctx, &recQ, []tickets.Source{ed.src}, false, true)
	if len(recQ.Notes) != 0 || len(ed.src.comments) != 2 {
		t.Fatalf("after draining remaining notes: notes=%v comments=%v", recQ.Notes, ed.src.comments)
	}
	// Slow Jira recovery defers follow-up notes to the next pass without incrementing NoteAttempts.
	synctest.Test(t, func(t *testing.T) {
		ed.o.noteDrain = 5 * time.Millisecond
		ed.o.notePROpened(&recQ, true)
		ed.o.notePRReady(&recQ, "ready for review: clean")
		ed.o.notePRHandoff(&recQ, "needs decision")
		callN := 0
		ed.src.commentHook = func(c context.Context) error {
			callN++
			if callN == 1 {
				<-c.Done()
				return nil
			}
			return errors.New("unexpected follow-up comment after drain deadline")
		}
		if nerr, _ := ed.o.post(ctx, &recQ, []tickets.Source{ed.src}, false, true); nerr != nil || callN != 1 || recQ.NoteAttempts != 0 || len(recQ.Notes) != 2 || !strings.Contains(recQ.Notes[0], "ready for review") {
			t.Fatalf("slow drain pass 1: err=%v calls=%d attempts=%d notes=%v", nerr, callN, recQ.NoteAttempts, recQ.Notes)
		}
		callN = 0
		ed.o.noteDrain = 25 * time.Millisecond
		ed.src.commentHook = func(c context.Context) error {
			callN++
			if callN == 1 {
				return nil
			}
			<-c.Done()
			return c.Err()
		}
		if nerr, _ := ed.o.post(ctx, &recQ, []tickets.Source{ed.src}, false, true); nerr != nil || callN != 2 || recQ.NoteAttempts != 0 || len(recQ.Notes) != 1 || !strings.Contains(recQ.Notes[0], "paused on") {
			t.Fatalf("slow drain pass 2: err=%v calls=%d attempts=%d notes=%v", nerr, callN, recQ.NoteAttempts, recQ.Notes)
		}
	})
	for i := range maxPendingNotes + 2 {
		ed.o.queueNote(&recQ, fmt.Sprintf("The agent stopped: %d.", i), "")
	}
	if len(recQ.Notes) != maxPendingNotes {
		t.Fatalf("maxPendingNotes cap = %d, want %d", len(recQ.Notes), maxPendingNotes)
	}
}

func TestTeamsNeverSendsPostReplyBeforePostThreadSucceeds(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tm := &fakeTeams{err: errors.New("webhook 503")}
	e.o.Teams = tm

	// Initial PostThread fails postAttempts times and gives up without creating a root thread.
	for range postAttempts {
		if err := e.o.Tick(ctx); err == nil || !strings.Contains(err.Error(), "post to Teams") {
			t.Fatalf("Tick() = %v, want post to Teams error", err)
		}
	}
	r := e.want(t, store.Queued)
	if r.TeamsThreadPosted || !r.TeamsThreadFailed || r.HasTeamsThread() || len(tm.threads) != 0 || len(tm.replies) != 0 {
		t.Fatalf("after PostThread give-up: posted=%v failed=%v hasThread=%v threads=%d replies=%d",
			r.TeamsThreadPosted, r.TeamsThreadFailed, r.HasTeamsThread(), len(tm.threads), len(tm.replies))
	}

	// Teams recovers and a new event arrives: must call PostThread first, never PostReply.
	tm.err = nil
	e.work(t, task.ReadyForPR, "checks passed")
	e.tick(t)
	r = e.want(t, store.Published)
	if !r.TeamsThreadPosted || r.TeamsThreadFailed || !r.HasTeamsThread() || len(tm.threads) != 1 || len(tm.replies) != 0 {
		t.Fatalf("after recovery: posted=%v failed=%v threads=%+v replies=%+v",
			r.TeamsThreadPosted, r.TeamsThreadFailed, tm.threads, tm.replies)
	}

	// Subsequent event now uses PostReply against the created root thread.
	e.gh.state = flow.PRMerged
	e.tick(t)
	e.want(t, store.Merged)
	if len(tm.threads) != 1 || len(tm.replies) != 1 || tm.replies[0].State != string(store.Merged) {
		t.Fatalf("after merge: threads=%+v replies=%+v", tm.threads, tm.replies)
	}

	// An established thread (TeamsThreadPosted == true) uses PostReply, and
	// PostReply failure gives up without losing thread state.
	ePosted := newEnv(t)
	tmPosted := &fakeTeams{err: errors.New("reply 502")}
	ePosted.o.Teams = tmPosted
	now := ePosted.o.Now()
	posted := store.Record{ID: "KW-12", Source: "jira", State: store.Published, PR: 7, Ticket: ePosted.ticket, TeamsSent: 1, TeamsThreadPosted: true, Created: now}
	posted.History = []store.Event{{At: now, To: store.Found, Why: "picked"}, {At: now, From: store.Found, To: store.Published, Why: "opened"}}
	if err := ePosted.table.Put(posted); err != nil {
		t.Fatal(err)
	}
	for range postAttempts {
		if err := ePosted.o.postTeams(ctx, &posted); err == nil {
			t.Fatal("postTeams(reply fail) = nil, want error")
		}
	}
	if !posted.HasTeamsThread() || posted.TeamsThreadFailed || len(tmPosted.threads) != 0 {
		t.Fatalf("posted after PostReply give-up: hasThread=%v failed=%v threads=%d", posted.HasTeamsThread(), posted.TeamsThreadFailed, len(tmPosted.threads))
	}

	// TeamsSent > 0 without TeamsThreadPosted does not imply an existing root thread,
	// so postTeams creates the root thread with PostThread instead of sending PostReply.
	eUnposted := newEnv(t)
	tmUnposted := &fakeTeams{}
	eUnposted.o.Teams = tmUnposted
	unposted := store.Record{ID: "KW-13", Source: "jira", State: store.Published, PR: 8, Ticket: eUnposted.ticket, TeamsSent: 1, Created: now}
	unposted.History = []store.Event{{At: now, To: store.Found, Why: "picked"}, {At: now, From: store.Found, To: store.Published, Why: "opened"}}
	if unposted.HasTeamsThread() {
		t.Fatal("TeamsSent > 0 without TeamsThreadPosted must report HasTeamsThread() == false")
	}
	if err := eUnposted.o.postTeams(ctx, &unposted); err != nil {
		t.Fatalf("postTeams(unposted) = %v", err)
	}
	if !unposted.HasTeamsThread() || len(tmUnposted.threads) != 1 || len(tmUnposted.replies) != 0 {
		t.Fatalf("unposted after postTeams: hasThread=%v threads=%d replies=%d", unposted.HasTeamsThread(), len(tmUnposted.threads), len(tmUnposted.replies))
	}
}

func TestPostPreservesNonDeadlineErrorWhenDrainDeadlineElapses(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		e.o.noteDrain = 5 * time.Millisecond
		rec := store.Record{ID: "KW-12", Source: "jira", PR: 7, PRURL: "https://github.com/o/r/pull/7", Ticket: tickets.Ticket{Source: "jira", Key: "KW-12"}}
		e.o.notePROpened(&rec, true)
		e.o.notePRReady(&rec, "ready for review: clean")
		callN := 0
		e.src.commentHook = func(c context.Context) error {
			callN++
			if callN == 1 {
				return nil
			}
			<-c.Done()
			return errors.New("jira 403 Forbidden")
		}
		nerr, _ := e.o.post(ctx, &rec, []tickets.Source{e.src}, false, true)
		if nerr == nil || !strings.Contains(nerr.Error(), "jira 403 Forbidden") || rec.NoteAttempts != 1 || len(rec.Notes) != 1 {
			t.Fatalf("post() = %v, attempts=%d, notes=%v; want 403 error preserved and NoteAttempts=1", nerr, rec.NoteAttempts, rec.Notes)
		}
	})
}

func TestLinkPassesTicketSourceToTitle(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	jiraRec := store.Record{
		ID:     "KW-12",
		Source: "jira",
		PRURL:  "https://github.com/o/r/pull/7",
		Ticket: tickets.Ticket{Source: "jira", Key: "KW-12", Title: "fix(auth): token refresh"},
	}
	if err := e.o.link(ctx, &jiraRec, []tickets.Source{e.src}); err != nil {
		t.Fatalf("link(jira) = %v", err)
	}
	if !jiraRec.Linked || len(e.src.linkTitles) != 1 || e.src.linkTitles[0] != "fix(auth): token refresh (KW-12)" {
		t.Fatalf("jira linkTitles = %q, linked=%v", e.src.linkTitles, jiraRec.Linked)
	}

	ghSrc := &namedSource{fakeSource: &fakeSource{}, name: "github:kodalitywasm"}
	ghRec := store.Record{
		ID:     "gh-12",
		Source: "github:kodalitywasm",
		PRURL:  "https://github.com/o/r/pull/7",
		Ticket: tickets.Ticket{Source: "github", Key: "o/r#12", Title: "fix(auth): token refresh"},
	}
	if err := e.o.link(ctx, &ghRec, []tickets.Source{ghSrc}); err != nil {
		t.Fatalf("link(github) = %v", err)
	}
	if !ghRec.Linked || len(ghSrc.linkTitles) != 1 || ghSrc.linkTitles[0] != "fix(auth): token refresh" {
		t.Fatalf("github linkTitles = %q, linked=%v", ghSrc.linkTitles, ghRec.Linked)
	}
}
