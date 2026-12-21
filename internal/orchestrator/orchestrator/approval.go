package orchestrator

import (
	"context"
	"fmt"
	"log"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/publisher/publish"
)

func ticketEdited(a, b tickets.Ticket) bool {
	return a.Title != b.Title || a.Body != b.Body || !sameRepos(a, b)
}

type ticketEditPolicy struct {
	updateTicketAlways bool
	clearTriage        bool
	clearApproval      bool
	clearResume        bool
	noteContext        string
	reasonContext      string
}

func invalidateEditedTicket(rec *store.Record, tk tickets.Ticket, pol ticketEditPolicy, now time.Time) {
	if tk.Repo != rec.Ticket.Repo {
		rec.ClearDiscussion()
		rec.PriorPlan, rec.PriorTicket, rec.PriorTargets, rec.PriorVerificationPlan = "", "", nil, nil
	}
	if pol.updateTicketAlways {
		rec.Ticket = tk
	}
	rec.TriageContext = nil
	if pol.clearTriage {
		rec.ClearTriage()
	}
	rec.Plan, rec.Questions = "", nil
	rec.PlanBaseSHA, rec.PlanTargets, rec.VerificationPlan, rec.VerificationSkipReason = "", nil, nil, ""
	rec.Failures = 0
	if pol.clearApproval {
		rec.AskedAt, rec.AskedLocalAt = time.Time{}, time.Time{}
		rec.ApprovedLocally = false
	}
	if pol.clearResume {
		rec.Resume, rec.KeepPlan, rec.UnverifiedCheckpoint, rec.Task = false, false, false, task.Task{}
	}
	rec.Replans++
	if rec.Replans > maxReplans {
		if !pol.updateTicketAlways {
			rec.Ticket = tk
		}
		queueNote(rec, fmt.Sprintf("The agent stopped: this ticket changed %d times %s. The owner can start it again with retry.", maxReplans, pol.noteContext), "")
		rec.Move(store.Waiting, fmt.Sprintf("the ticket changed %d times %s", maxReplans, pol.reasonContext), now)
		return
	}
	rec.Move(store.Found, fmt.Sprintf("the ticket changed %s; triage and planning again", pol.reasonContext), now)
}

// resumePlanned checks that a continued or plan-keeping retried record's
// ticket still qualifies and hasn't changed since its earlier run before
// handing the work to the worker. An edit sends the record back through triage
// and planning from the start rather than running against stale ticket text
// and an outdated plan.
func (o *Orchestrator) resumePlanned(ctx context.Context, rec *store.Record, sources []tickets.Source) error {
	if hasTicket(*rec) {
		now := o.Now()
		t, ok, err := o.reread(ctx, rec, sources)
		if err != nil {
			return o.stepFailed(rec, "reading the ticket", approvalFailures, err)
		}
		if !ok {
			rec.Failures, rec.Resume, rec.KeepPlan, rec.UnverifiedCheckpoint, rec.Task = 0, false, false, false, task.Task{}
			rec.Move(store.Closed, "the ticket no longer qualifies", now)
			return nil
		}
		if ticketEdited(t, rec.Ticket) {
			what := "continuing"
			if !rec.Resume {
				what = "retrying"
			}
			invalidateEditedTicket(rec, t, ticketEditPolicy{
				clearApproval: true,
				clearResume:   true,
				noteContext:   "before " + what,
				reasonContext: "before " + what,
			}, now)
			return nil
		}
		rec.Failures = 0
		rec.Ticket = t
	}
	if rec.Resume {
		scope := checkpointTask(*rec)
		if !sameTaskScope(rec.Task, scope) {
			why := fmt.Sprintf("%s's saved patch is from an earlier repository or ticket scope; use retry to start over", rec.ID)
			rec.Resume, rec.KeepPlan, rec.UnverifiedCheckpoint, rec.Task = false, false, false, task.Task{}
			queueNote(rec, "The agent stopped: no saved patch is available to continue from.", why)
			rec.Move(store.Waiting, why, o.Now())
			return nil
		}
		if o.HasPatch != nil {
			if err := o.HasPatch(scope); err != nil {
				rec.Resume, rec.KeepPlan, rec.UnverifiedCheckpoint = false, false, false
				queueNote(rec, "The agent stopped: no saved patch is available to continue from.", err.Error())
				rec.Move(store.Waiting, err.Error(), o.Now())
				return nil
			}
		}
		return o.start(ctx, rec, "handed to the worker, continuing from the last run's patch")
	}
	return o.start(ctx, rec, "handed to the worker, retrying with the approved plan")
}

// approval moves a record that waits for the owner's approval. Every pass
// reads the ticket again: a ticket that stops qualifying closes the record,
// and an edit sends it back through triage and planning, so the work that
// starts is always the ticket as the owner last saw it, with the plan the
// request showed. Then it looks for the owner's response: a new /approve
// comment from the owner, made after the request, an approval on this
// machine, or a reply answering the open questions (or /replan), which sends
// the record back to planning with the discussion attached.
func (o *Orchestrator) approval(ctx context.Context, rec *store.Record, sources []tickets.Source) error {
	now := o.Now()
	t, ok, err := o.reread(ctx, rec, sources)
	if err != nil {
		return o.stepFailed(rec, "checking for approval", approvalFailures, err)
	}
	if !ok {
		rec.Move(store.Closed, "the ticket no longer qualifies", now)
		return nil
	}
	if ticketEdited(t, rec.Ticket) {
		// Whatever was approved, it wasn't this: another ticket, or the same
		// one in another repo. Superseded open questions are cleared without
		// appending a synthetic reply, while genuine prior Q&A rounds remain
		// unless the repository changed.
		invalidateEditedTicket(rec, t, ticketEditPolicy{
			clearApproval: true,
			clearResume:   true,
			noteContext:   "while waiting for approval",
			reasonContext: "while it waited for approval",
		}, now)
		return nil
	}
	if !rec.HasAsked() {
		return o.ask(ctx, rec, sources)
	}
	approved := rec.ApprovedLocally
	var (
		reply      string
		commentIDs []string
	)
	if !approved {
		if approved, reply, commentIDs, err = o.ticketResponse(ctx, rec, sources); err != nil {
			return o.stepFailed(rec, "checking for approval", approvalFailures, err)
		}
	}
	rec.Failures = 0
	if approved {
		if err := o.start(ctx, rec, "approved by the owner; handed to the worker"); err != nil {
			return err
		}
		rec.ApprovedLocally = false
		return nil
	}
	if reply == "" {
		return nil
	}
	applyApprovalReply(rec, reply, commentIDs, o.StageDiscussion, now)
	return nil
}

func applyApprovalReply(rec *store.Record, reply string, commentIDs []string, stageFn func(recordID, roundID, fullText string) (string, string, int64, error), now time.Time) {
	hadQuestions := len(rec.Questions) > 0
	appendDiscussionRound(rec, reply, commentIDs, stageFn, now)
	rec.Plan, rec.Questions, rec.AskedAt, rec.AskedLocalAt, rec.ApprovedLocally = "", nil, time.Time{}, time.Time{}, false
	rec.PlanBaseSHA, rec.PlanTargets, rec.VerificationPlan, rec.VerificationSkipReason = "", nil, nil, ""
	rec.Replans++
	if rec.Replans > maxReplans {
		queueNote(rec, fmt.Sprintf("The agent stopped: this ticket was replanned %d times while waiting for approval. The owner can start it again with retry.", maxReplans), "")
		rec.Move(store.Waiting, fmt.Sprintf("replanned %d times while it waited for approval", maxReplans), now)
		return
	}
	why := "the owner asked to replan; planning again"
	if hadQuestions {
		why = "the owner answered the open questions; planning again"
	}
	rec.Move(store.Triaged, why, now)
}

// Approval requests. Each says how to approve, since only an exact,
// unedited /approve from the owner counts.
const (
	askWithPlan      = "The agent has a plan for this ticket, below, waiting for the owner's approval. No open questions (0 open questions) are listed. To start it, add a new comment that says only /approve. If the ticket changes first, the agent plans again and asks again."
	askWithQuestions = "The agent inspected the repository for this ticket and has open questions (with recommended defaults) alongside its draft plan, below. Reply in a comment or update the ticket to answer them, or add a new comment that says only /approve to proceed with the recommended defaults."
	askNoPlan        = "The agent waits for the owner's approval to start on this ticket, working from the ticket as written. To start it, add a new comment that says only /approve. If the ticket changes first, the agent asks again."
	askDropped       = "The agent dropped its plan for this ticket because it can't be shown here (it is too long or looks like it holds a credential), so it will work from the ticket alone. It waits for the owner's approval: to start it, add a new comment that says only /approve. If the ticket changes first, the agent plans again and asks again."
)

// ask posts the approval request. The plan it quotes is exactly the plan
// the agent gets: one that can't be shown whole is dropped, and the agent
// works from the ticket alone. The request's time is the ticket system's
// own, so the owner's approval is compared on one clock.
func (o *Orchestrator) ask(ctx context.Context, rec *store.Record, sources []tickets.Source) error {
	lead, dropped := askWithPlan, false
	cleanQuestions := cleanTaskQuestions(rec.Questions)
	hasQuestions := len(cleanQuestions) > 0
	switch {
	case hasQuestions:
		lead = askWithQuestions
	case strings.TrimSpace(rec.Plan) == "":
		lead = askNoPlan
	}
	note, ok := publish.QuestionsPlanNoteWithVerificationSkip(lead, cleanQuestions, rec.Plan, rec.VerificationPlan, rec.VerificationSkipReason)
	if !ok || len(cleanQuestions) > task.MaxQuestions {
		dropped = true
		note, _ = publish.PlanNote(askDropped, "")
	}
	src, err := find(sources, rec.Source)
	if err == nil {
		err = publish.CheckOutgoing(note)
	}
	var at time.Time
	if err == nil {
		at, err = src.Comment(ctx, rec.Ticket.Key, note)
	}
	if err != nil {
		return o.stepFailed(rec, "asking for approval", postAttempts, err)
	}
	now := o.Now()
	// Keep AskedAt strictly on the ticket system's clock; when the source
	// omits a timestamp, AskedLocalAt marks the request posted for local
	// CLI/page approval without allowing local clock skew to authorize stale
	// ticket comments.
	rec.Failures, rec.AskedAt, rec.AskedLocalAt = 0, at, now
	why := "asked the owner to approve the plan"
	if hasQuestions {
		why = "asked the owner open questions with the draft plan"
	}
	if dropped {
		rec.Plan, rec.Questions = "", nil
		rec.PlanBaseSHA, rec.PlanTargets, rec.VerificationPlan, rec.VerificationSkipReason = "", nil, nil, ""
		rec.PriorPlan, rec.PriorTicket, rec.PriorTargets, rec.PriorVerificationPlan = "", "", nil, nil
		why = "asked the owner to approve; the plan couldn't be shown, so it was dropped"
	}
	rec.Move(store.Approval, why, now)
	return nil
}

// ticketResponse inspects comments on the ticket after the approval request.
// Only the owner's own comments after AskedAt count:
//   - an exact /approve approves the work immediately;
//   - a /replan comment (with optional feedback) asks for a new planning pass;
//   - when the record has open questions, any other non-empty comment from the
//     owner that isn't an agent note or a malformed /approve or /replan is
//     treated as the owner's reply to those open questions.
func (o *Orchestrator) ticketResponse(ctx context.Context, rec *store.Record, sources []tickets.Source) (approved bool, reply string, commentIDs []string, err error) {
	if rec.AskedAt.IsZero() {
		return false, "", nil, nil
	}
	src, err := find(sources, rec.Source)
	if err != nil {
		return false, "", nil, err
	}
	remarks, err := src.Comments(ctx, rec.Ticket.Key, rec.AskedAt)
	if err != nil {
		return false, "", nil, err
	}
	approved, reply, commentIDs = evaluateTicketRemarks(remarks, rec.AskedAt, len(rec.Questions) > 0)
	return approved, reply, commentIDs, nil
}

func evaluateTicketRemarks(remarks []tickets.Remark, askedAt time.Time, hasQuestions bool) (approved bool, reply string, commentIDs []string) {
	var replies []string
	for _, r := range remarks {
		if !r.ByOwner || !r.Created.After(askedAt) {
			continue
		}
		if isApproval(r.Body) {
			return true, "", nil
		}
		if fb, ok := replanFeedback(r.Body); ok {
			replies = append(replies, fb)
			if id := strings.TrimSpace(r.ID); id != "" && !slices.Contains(commentIDs, id) {
				commentIDs = append(commentIDs, id)
			}
			continue
		}
		if !hasQuestions || isIgnoredComment(r.Body) {
			continue
		}
		if text := strings.TrimSpace(r.Body); text != "" {
			replies = append(replies, text)
			if id := strings.TrimSpace(r.ID); id != "" && !slices.Contains(commentIDs, id) {
				commentIDs = append(commentIDs, id)
			}
		}
	}
	return false, strings.Join(replies, "\n\n"), commentIDs
}

// isApproval reports whether a comment says /approve and nothing else.
// Leading spaces aren't trimmed: four of them make code in markdown.
func isApproval(body string) bool {
	body = strings.TrimRight(strings.TrimLeft(body, "\r\n"), " \t\r\n")
	return strings.EqualFold(body, "/approve")
}

// replanFeedback reports whether a comment starts with /replan (without
// leading spaces) and returns the feedback text to include in the discussion.
func replanFeedback(body string) (string, bool) {
	body = strings.TrimRight(strings.TrimLeft(body, "\r\n"), " \t\r\n")
	if strings.EqualFold(body, "/replan") {
		return "Please revise the plan.", true
	}
	const prefix = "/replan"
	if len(body) <= len(prefix) || !strings.EqualFold(body[:len(prefix)], prefix) {
		return "", false
	}
	next := body[len(prefix)]
	if next != ' ' && next != '\t' && next != '\r' && next != '\n' {
		return "", false
	}
	if rest := strings.TrimSpace(body[len(prefix):]); rest != "" {
		return rest, true
	}
	return "Please revise the plan.", true
}

// isIgnoredComment reports whether a comment was posted by the agent itself or
// is a malformed /approve or /replan attempt, so it is not mistaken for an
// answer to open questions.
func isIgnoredComment(body string) bool {
	trimmed := strings.TrimSpace(body)
	firstLine, _, _ := strings.Cut(trimmed, "\n")
	if trimmed == "" || isAgentTicketLead(strings.TrimSpace(firstLine)) || strings.Contains(trimmed, publish.AgentMarker) {
		return true
	}
	lower := strings.ToLower(trimmed)
	return strings.Contains(lower, "/approve") || strings.Contains(lower, "/replan")
}

var agentTicketLeads = []string{
	askWithPlan,
	askWithQuestions,
	askNoPlan,
	askDropped,
	"The agent needs a person to take this ticket further.",
	"The agent won't take this ticket.",
	"The agent picked this up. Its pull request will be linked here once its change passes the repo's checks and review.",
	"The agent picked this up again, from the start.",
	"The agent's pull request merged.",
	"The agent's pull request closed without merging.",
}

func isAgentTicketLead(line string) bool {
	if slices.Contains(agentTicketLeads, line) {
		return true
	}
	if strings.HasPrefix(line, "The agent stopped: ") || strings.HasPrefix(line, "The agent opened https://") || strings.HasPrefix(line, "The agent could not reproduce ") {
		return true
	}
	if strings.HasPrefix(line, "The agent failed ") && strings.HasSuffix(line, " and stopped.") {
		return true
	}
	if strings.HasPrefix(line, "The agent marked ") && strings.HasSuffix(line, " ready for review.") {
		return true
	}
	if strings.HasPrefix(line, "The agent paused on ") && strings.HasSuffix(line, " and needs a person.") {
		return true
	}
	if after, ok := strings.CutPrefix(line, "The agent's pull request "); ok {
		if u, ok := strings.CutSuffix(after, " merged."); ok && publish.IsPullURL(u) {
			return true
		}
		if u, ok := strings.CutSuffix(after, " closed without merging."); ok && publish.IsPullURL(u) {
			return true
		}
	}
	return strings.HasSuffix(line, " Once it names one, the agent takes it up on the next pass.")
}

const (
	maxDiscussionRounds   = 25
	maxDiscussionRawBytes = 1 << 20
)

func scrubDiscussionText(s string) string {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return ""
	}
	rules := secretscan.Found(trimmed)
	if ctxbundle.URLUserinfo(trimmed) {
		rules = append(rules, "url-userinfo")
	}
	if len(rules) > 0 {
		return fmt.Sprintf("[credential withheld: %s]", strings.Join(rules, ", "))
	}
	return trimmed
}

func nextDiscussionRoundID(rec *store.Record) string {
	next := rec.DiscussionRev + 1
	for _, r := range rec.DiscussionRounds {
		if after, ok := strings.CutPrefix(r.ID, "discussion-"); ok {
			if n, err := strconv.Atoi(after); err == nil && n >= next {
				next = n + 1
			}
		}
	}
	return fmt.Sprintf("discussion-%d", next)
}

func parseLegacyDiscussionEntry(clean string) (questions []string, reply string) {
	if after, ok := strings.CutPrefix(clean, "Questions asked:\n"); ok {
		if qPart, rPart, ok := strings.Cut(after, "\n\nOwner's reply:\n"); ok {
			for _, line := range strings.Split(qPart, "\n") {
				line = strings.TrimSpace(line)
				i := 0
				for i < len(line) && line[i] >= '0' && line[i] <= '9' {
					i++
				}
				if i > 0 && strings.HasPrefix(line[i:], ". ") {
					line = strings.TrimSpace(line[i+2:])
				}
				if line != "" {
					questions = append(questions, line)
				}
			}
			return questions, strings.TrimSpace(rPart)
		}
	}
	if after, ok := strings.CutPrefix(clean, "Owner's feedback on plan:\n"); ok {
		return nil, strings.TrimSpace(after)
	}
	return nil, clean
}

func appendDiscussionRound(rec *store.Record, reply string, commentIDs []string, stageFn func(recordID, roundID, fullText string) (string, string, int64, error), now time.Time) {
	if len(rec.DiscussionRounds) == 0 && len(rec.Discussion) > 0 {
		for i, legacy := range rec.Discussion {
			clean := scrubDiscussionText(legacy)
			if clean == "" {
				continue
			}
			qs, rawReply := parseLegacyDiscussionEntry(clean)
			preview := store.ClipBytes(rawReply, ctxbundle.DiscussionInlineBytes)
			rd := store.DiscussionRound{
				ID:        fmt.Sprintf("discussion-%d", i+1),
				At:        now,
				Questions: qs,
				Reply:     preview,
				Truncated: len(rawReply) > len(preview),
			}
			full := store.FormatDiscussionRound(rd, rawReply)
			if len(full) > maxDiscussionRawBytes {
				rd.Truncated = true
			}
			if stageFn != nil && full != "" && len(rawReply) > len(preview) {
				if stagedFile, sha, size, err := stageFn(rec.ID, rd.ID, full); err != nil {
					log.Printf("orchestrator: stage legacy discussion %s/%s: %v", rec.ID, rd.ID, err)
				} else if stagedFile != "" {
					rd.StagedFile = stagedFile
					rd.SHA256 = sha
					rd.Size = size
				}
			}
			rec.DiscussionRounds = append(rec.DiscussionRounds, rd)
		}
		rec.Discussion = nil
	}
	cleanReply := scrubDiscussionText(reply)
	rawTruncated := len(cleanReply) > maxDiscussionRawBytes
	if rawTruncated {
		cleanReply = store.ClipBytes(cleanReply, maxDiscussionRawBytes)
	}
	var cleanQ []string
	for _, q := range rec.Questions {
		if cq := scrubDiscussionText(q); cq != "" {
			cleanQ = append(cleanQ, cq)
		}
	}
	preview := store.ClipBytes(cleanReply, ctxbundle.DiscussionInlineBytes)
	rd := store.DiscussionRound{
		ID:         nextDiscussionRoundID(rec),
		AskedAt:    rec.AskedAt,
		At:         now,
		CommentIDs: slices.Clone(commentIDs),
		Questions:  cleanQ,
		Reply:      preview,
	}
	fullText := store.FormatDiscussionRound(rd, cleanReply)
	if len(fullText) > maxDiscussionRawBytes {
		rawTruncated = true
	}
	rd.Truncated = rawTruncated || len(cleanReply) > len(preview)
	if stageFn != nil && fullText != "" {
		if stagedFile, sha, size, err := stageFn(rec.ID, rd.ID, fullText); err != nil {
			log.Printf("orchestrator: stage discussion %s/%s: %v", rec.ID, rd.ID, err)
		} else if stagedFile != "" {
			rd.StagedFile = stagedFile
			rd.SHA256 = sha
			rd.Size = size
		}
	}
	rec.DiscussionRounds = append(rec.DiscussionRounds, rd)
	if len(rec.DiscussionRounds) > maxDiscussionRounds {
		rec.DiscussionRounds = rec.DiscussionRounds[len(rec.DiscussionRounds)-maxDiscussionRounds:]
	}
	rec.Discussion = nil
	rec.DiscussionRev++
}

// Approve approves a record's plan at the owner's word, on this machine, at
// the command line or on the page, as a /approve comment would. It needs the request posted, since the
// request settles which plan the agent gets. The next pass starts the work
// after the usual checks: the ticket still qualifies and hasn't changed.
func (o *Orchestrator) Approve(id string) (store.Record, error) {
	rec, ok, err := o.Table.Get(id)
	if err != nil {
		return store.Record{}, err
	}
	if !ok {
		return store.Record{}, fmt.Errorf("no record %s", id)
	}
	if rec.State != store.Approval {
		return store.Record{}, fmt.Errorf("%s is %s; only a record waiting for approval can be approved", id, rec.State)
	}
	if !rec.HasAsked() {
		return store.Record{}, fmt.Errorf("%s hasn't posted its request for approval yet; approve after it has", id)
	}
	rec.ApprovedLocally = true
	rec.RetryAfter = time.Time{}
	rec.Move(store.Approval, "approved by the owner on this machine", o.Now())
	return rec, o.Table.Put(rec)
}

// revisit looks again at a ticket whose work stopped before a pull request,
// and closes the record once the ticket no longer qualifies. Work restarts
// only through Retry: a ticket's update time can't tell the owner's edit
// from the agent's own comment, and restarting on it could loop. The one
// exception is a ticket stopped because it named no single repo, which
// goes on once it names one: its labels and components decide that, the
// agent's own note changes neither, and so it can't loop.
func (o *Orchestrator) revisit(ctx context.Context, rec *store.Record, sources []tickets.Source) error {
	if IsSchedule(*rec) {
		return nil
	}
	t, ok, err := o.reread(ctx, rec, sources)
	if err != nil {
		return err
	}
	if !ok {
		rec.Move(store.Closed, "the ticket no longer qualifies", o.Now())
		return nil
	}
	if rec.Ticket.Repo == "" && t.Repo != "" {
		return o.revisitNamedRepo(rec, t, o.Now())
	}
	if rec.Ticket.Repo == "" && (t.Title != rec.Ticket.Title || t.Body != rec.Ticket.Body) && rec.Replans < maxReplans {
		rec.Replans++
		rec.Ticket = t
		rec.Move(store.Found, "the ticket changed while waiting for its repo; routing again", o.Now())
	}
	return nil
}

func (o *Orchestrator) revisitNamedRepo(rec *store.Record, t tickets.Ticket, now time.Time) error {
	repos := effectiveRepos(t)
	if rec.ID != RecordID(t) {
		own := ""
		for _, repo := range repos {
			if RecordIDForRepo(t, repo) == rec.ID {
				own = repo
				break
			}
		}
		if own == "" {
			rec.Move(store.Closed, "the ticket no longer qualifies", now)
			return nil
		}
		t.Repo = own
		t.Repos = []string{own}
		rec.Ticket = t
		rec.Move(store.Found, "the ticket now names its repo, "+t.Repo, now)
		return nil
	}
	own := o.pickPrimaryRepo(t, repos)
	for _, repo := range repos {
		if repo == own {
			continue
		}
		if err := o.spawnRepoRecord(*rec, t, repo, now); err != nil {
			return err
		}
	}
	if own == "" {
		rec.Move(store.Closed, "every repo the ticket names has a record of its own", now)
		return nil
	}
	t.Repo = own
	t.Repos = []string{own}
	rec.Ticket = t
	rec.Move(store.Found, "the ticket now names its repo, "+t.Repo, now)
	return nil
}
