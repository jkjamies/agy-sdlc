package orchestrator

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/notify"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/publisher/publish"
)

// postTeams sends a record's thread card on pickup, and replies to that
// thread as the record's history grows. Like post, a failure is retried a
// few times and then dropped with a remark in the record's history, so
// Teams never holds work back.
func (o *Orchestrator) postTeams(ctx context.Context, rec *store.Record) error {
	if o.Teams == nil || rec.TeamsSent >= len(rec.History) {
		return nil
	}
	poster, err := o.resolveTeamsPoster(rec)
	if err != nil || poster == nil {
		return err
	}
	key := cmp.Or(rec.Ticket.Key, rec.ID)
	if !rec.HasTeamsThread() {
		return o.postTeamsThread(ctx, poster, rec, key)
	}
	return o.postTeamsReplies(ctx, poster, rec, key)
}

func (o *Orchestrator) resolveTeamsPoster(rec *store.Record) (TeamsPoster, error) {
	if p, ok := o.Teams.(teamsProvider); ok {
		poster, err := p.Poster()
		if err != nil {
			return nil, o.teamsFailed(rec, err)
		}
		return poster, nil
	}
	return o.Teams, nil
}

func teamsThreadPayload(rec store.Record, key string) notify.TeamsThread {
	state, reason := string(rec.State), rec.Reason
	if rec.TeamsSent == 0 && rec.State == store.Triaged && rec.Reason == "triage: no triage model is configured" && len(rec.History) > 0 {
		state, reason = string(store.Found), rec.History[0].Why
	}
	return notify.TeamsThread{
		Key:       key,
		Title:     rec.Ticket.Title,
		Repo:      rec.Ticket.Repo,
		State:     state,
		Reason:    reason,
		TicketURL: rec.Ticket.URL,
		PR:        rec.PR,
		PRURL:     rec.PRURL,
	}
}

func (o *Orchestrator) postTeamsThread(ctx context.Context, poster TeamsPoster, rec *store.Record, key string) error {
	if err := poster.PostThread(ctx, teamsThreadPayload(*rec, key)); err != nil {
		return o.teamsFailed(rec, err)
	}
	rec.TeamsSent, rec.TeamsAttempts = len(rec.History), 0
	rec.TeamsThreadPosted, rec.TeamsThreadFailed = true, false
	return nil
}

func (o *Orchestrator) postTeamsReplies(ctx context.Context, poster TeamsPoster, rec *store.Record, key string) error {
	for rec.TeamsSent < len(rec.History) {
		i := rec.TeamsSent
		if skipTeamsEvent(rec, i) {
			rec.TeamsSent, rec.TeamsAttempts = i+1, 0
			continue
		}
		e := rec.History[i]
		err := poster.PostReply(ctx, notify.TeamsReply{
			Key:    key,
			State:  string(e.To),
			Reason: e.Why,
			PR:     rec.PR,
			PRURL:  rec.PRURL,
		})
		if err != nil {
			return o.teamsFailed(rec, err)
		}
		rec.TeamsSent, rec.TeamsAttempts = i+1, 0
	}
	return nil
}

func (o *Orchestrator) teamsFailed(rec *store.Record, err error) error {
	rec.TeamsAttempts++
	if rec.TeamsAttempts >= postAttempts {
		rec.Remark(fmt.Sprintf("gave up posting to Teams after %d tries: %v", postAttempts, err), o.Now())
		if !rec.HasTeamsThread() {
			rec.TeamsThreadFailed = true
		}
		rec.TeamsSent, rec.TeamsAttempts = len(rec.History), 0
	}
	return fmt.Errorf("post to Teams: %w", err)
}

func skipTeamsEvent(rec *store.Record, i int) bool {
	e := rec.History[i]
	return (e.To == store.Triaged && e.Why == "triage: no triage model is configured") ||
		(e.To == store.Planned && e.Why == "planned" && rec.Plan == "") ||
		strings.HasPrefix(e.Why, "gave up posting to Teams after ") ||
		(e.To == store.Approval && i+1 < len(rec.History) && rec.History[i+1].To == store.Approval && strings.HasPrefix(rec.History[i+1].Why, "asked "))
}

// tell lets the owner know when a step leaves a record needing them:
// handed to them, or waiting for their approval.
func (o *Orchestrator) tell(ctx context.Context, before, after store.Record) error {
	if after.State == before.State {
		return nil
	}
	switch after.State {
	case store.Waiting:
		return o.notify(ctx, after, "needs you", after.Reason)
	case store.Approval:
		return o.notify(ctx, after, "waits for your approval", after.Reason)
	}
	return nil
}

// notify tells the owner what became of a record's ticket, named by its
// key. A click opens the pull request, or the ticket before there is one,
// and a later notice about the record replaces this one.
func (o *Orchestrator) notify(ctx context.Context, rec store.Record, what, message string) error {
	return o.notifyGroup(ctx, rec, what, message, rec.ID)
}

// notifyReview sends a human PR review progress notification under a separate
// macOS group so review pings do not overwrite unread "needs you" notices.
func (o *Orchestrator) notifyReview(ctx context.Context, rec store.Record, what, message string) error {
	return o.notifyGroup(ctx, rec, what, message, rec.ID+".review")
}

func (o *Orchestrator) notifyGroup(ctx context.Context, rec store.Record, what, message, group string) error {
	if o.Notify == nil {
		return nil
	}
	name := rec.Ticket.Key
	if name == "" {
		name = rec.ID
	}
	link := rec.PRURL
	if link == "" {
		link = rec.Ticket.URL
	}
	return o.Notify(ctx, notify.Notice{Subtitle: name + " " + what, Message: message, Link: link, Group: group})
}

const defaultNoteDrainBudget = 15 * time.Second

func (o *Orchestrator) drainBudget() time.Duration {
	if o.noteDrain > 0 {
		return o.noteDrain
	}
	return defaultNoteDrainBudget
}

// post sends the messages saved with a record. Ticket notes drain in order
// independently of pull request handoffs; each message gets a few tries and is
// then dropped with a remark in the record's history, preserving rec.Reason, so
// a message that can't be posted never holds the work back.
func (o *Orchestrator) post(ctx context.Context, rec *store.Record, sources []tickets.Source, skipNote, skipHandOff bool) (noteErr, handOffErr error) {
	if !skipNote && len(rec.Notes) > 0 {
		noteErr = o.drainNotes(ctx, rec, sources)
	}
	if rec.HandOff != "" && rec.PR == 0 {
		rec.HandOff, rec.PostAttempts = "", 0
	}
	if !skipHandOff && rec.HandOff != "" {
		handOffErr = o.deliverHandOff(ctx, rec)
	}
	return noteErr, handOffErr
}

func (o *Orchestrator) drainNotes(ctx context.Context, rec *store.Record, sources []tickets.Source) error {
	drainCtx, cancel := context.WithTimeout(ctx, o.drainBudget())
	defer cancel()
	sent := 0
	for len(rec.Notes) > 0 {
		if sent > 0 && drainCtx.Err() != nil {
			return nil
		}
		err := comment(drainCtx, rec, sources, rec.Notes[0])
		if err == nil {
			sent++
			popPendingNote(rec)
			continue
		}
		if sent > 0 && drainCtx.Err() != nil && ctx.Err() == nil && (errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)) {
			return nil
		}
		rec.NoteAttempts++
		if rec.NoteAttempts >= postAttempts {
			rec.Remark(fmt.Sprintf("gave up posting a message after %d tries: %v", postAttempts, err), o.Now())
			popPendingNote(rec)
		}
		return err
	}
	return nil
}

func (o *Orchestrator) deliverHandOff(ctx context.Context, rec *store.Record) error {
	err := o.GitHub.HandOff(ctx, rec.Ticket.Repo, rec.Account, rec.PR, rec.HandOff)
	if err == nil {
		rec.HandOff, rec.PostAttempts = "", 0
		return nil
	}
	rec.PostAttempts++
	if rec.PostAttempts >= postAttempts {
		rec.HandOff, rec.PostAttempts = "", 0
		rec.Remark(fmt.Sprintf("gave up posting a message after %d tries: %v", postAttempts, err), o.Now())
	}
	return err
}

func popPendingNote(rec *store.Record) {
	if len(rec.Notes) <= 1 {
		rec.Notes, rec.NoteAttempts = nil, 0
		return
	}
	rec.Notes, rec.NoteAttempts = rec.Notes[1:], 0
}

// link records the pull request on the ticket, with a few tries. Only a
// plain pull request URL is linked, and the title, the one piece of ticket
// text involved, is defused and scanned like everything else posted.
func (o *Orchestrator) link(ctx context.Context, rec *store.Record, sources []tickets.Source) error {
	if rec.Linked || rec.PRURL == "" || rec.LinkAttempts >= linkAttempts || !hasTicket(*rec) {
		return nil
	}
	if !publish.IsPullURL(rec.PRURL) {
		rec.LinkAttempts = linkAttempts
		return fmt.Errorf("not linking %q, which isn't a pull request URL", rec.PRURL)
	}
	src, err := find(sources, rec.Source)
	if err != nil {
		return err
	}
	title := publish.Title(task.Task{Ticket: task.Ticket{Source: rec.Ticket.Source, Key: rec.Ticket.Key, Title: rec.Ticket.Title}})
	if err := publish.CheckOutgoing(title); err != nil {
		rec.LinkAttempts = linkAttempts
		return err
	}
	if err := src.Link(ctx, rec.Ticket.Key, title, rec.PRURL); err != nil {
		rec.LinkAttempts++
		return fmt.Errorf("link the pull request: %w", err)
	}
	rec.Linked = true
	return nil
}

func hasTicket(rec store.Record) bool {
	return !IsSchedule(rec) && rec.Ticket.Source != task.SourceGitHubPR && !strings.HasPrefix(rec.Source, task.SourceGitHubPR+":")
}

// maxPendingNotes bounds how many non-terminal milestone notes a record holds
// while a ticket source is unreachable; maxClosingNotes reserves one extra slot
// so a full queue never drops the closing merged or closed milestone.
const (
	maxPendingNotes = 8
	maxClosingNotes = maxPendingNotes + 1
)

// queueNote saves a comment for the ticket, to post on this or a later pass.
// When an earlier note is still waiting to post, the new note queues behind it
// in order without resetting the head note's retry count.
func queueNote(rec *store.Record, lead, reason string) {
	enqueueNote(rec, lead, reason, maxPendingNotes)
}

func queueClosingNote(rec *store.Record, lead string) {
	enqueueNote(rec, lead, "", maxClosingNotes)
}

func enqueueNote(rec *store.Record, lead, reason string, limit int) {
	if !hasTicket(*rec) {
		return
	}
	note := publish.TicketNote(lead, reason)
	if slices.Contains(rec.Notes, note) {
		return
	}
	if len(rec.Notes) == 0 {
		rec.Notes, rec.NoteAttempts = []string{note}, 0
		return
	}
	if len(rec.Notes) < limit {
		rec.Notes = append(rec.Notes, note)
	}
}

func notePROpened(rec *store.Record, draft bool) {
	if rec.Ticket.Source == task.SourceGitHub || !publish.IsPullURL(rec.PRURL) {
		return
	}
	lead := "The agent opened " + rec.PRURL + "."
	if draft {
		lead = "The agent opened " + rec.PRURL + " as a draft while checks and review run."
	}
	queueNote(rec, lead, "")
}

func notePRReady(rec *store.Record, reason string) {
	lead := "The agent marked the pull request ready for review."
	if publish.IsPullURL(rec.PRURL) {
		lead = "The agent marked " + rec.PRURL + " ready for review."
	}
	queueNote(rec, lead, strings.TrimPrefix(reason, "ready for review: "))
}

func notePRHandoff(rec *store.Record, reason string) {
	lead := "The agent paused on the pull request and needs a person."
	if publish.IsPullURL(rec.PRURL) {
		lead = "The agent paused on " + rec.PRURL + " and needs a person."
	}
	queueNote(rec, lead, reason)
}

func notePRMerged(rec *store.Record) {
	lead := "The agent's pull request merged."
	if publish.IsPullURL(rec.PRURL) {
		lead = "The agent's pull request " + rec.PRURL + " merged."
	}
	queueClosingNote(rec, lead)
}

func notePRClosed(rec *store.Record) {
	lead := "The agent's pull request closed without merging."
	if publish.IsPullURL(rec.PRURL) {
		lead = "The agent's pull request " + rec.PRURL + " closed without merging."
	}
	queueClosingNote(rec, lead)
}

// comment posts text on the ticket, defused and scanned.
func comment(ctx context.Context, rec *store.Record, sources []tickets.Source, text string) error {
	src, err := find(sources, rec.Source)
	if err != nil {
		return err
	}
	if err := publish.CheckOutgoing(text); err != nil {
		return err
	}
	_, err = src.Comment(ctx, rec.Ticket.Key, text)
	return err
}
