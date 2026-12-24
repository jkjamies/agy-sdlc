package orchestrator

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
	"github.com/jkjamies/agy-sdlc/internal/planner/planner"
	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
	"github.com/jkjamies/agy-sdlc/internal/publisher/publish"
)

const maxAutoReproAttempts = 2

// ReproTaskID returns the worker task ID used for pre-planning bug reproduction
// of record id.
func ReproTaskID(recordID string) string {
	return recordID + "-repro"
}

func (o *Orchestrator) reproDirFor(recordID string) string {
	if o.ReproDir == nil || recordID == "" {
		return ""
	}
	return o.ReproDir(ReproTaskID(recordID))
}

func (o *Orchestrator) needsRepro(rec store.Record) bool {
	if IsSchedule(rec) || rec.Kind != "bugfix" || rec.Repro == nil || !rec.Repro.Needed || rec.Repro.Skipped {
		return false
	}
	if rec.Repro.Status == uiverify.ReproStatusReproduced {
		return false
	}
	if o.Repos == nil || rec.Ticket.Repo == "" {
		return false
	}
	cfg, err := o.Repos(rec.Ticket.Repo)
	if err != nil {
		return false
	}
	return cfg.UIVerify.ReproEnabled()
}

func (o *Orchestrator) startRepro(ctx context.Context, rec *store.Record, now time.Time) error {
	cfg, err := o.Repos(rec.Ticket.Repo)
	if err != nil {
		return err
	}
	if o.holdOverSpent(rec, cfg) {
		return nil
	}
	if rec.Account == "" && cfg.Account != "" {
		rec.Account = cfg.Account
	}
	cb := ensureTriageContext(*rec, o.loadContext(rec.ID))
	var hyp *uiverify.ReproHypothesis
	if rec.Repro != nil {
		hyp = rec.Repro.Hypothesis.Clone()
	}
	rec.Task = task.Task{
		ID:      ReproTaskID(rec.ID),
		Kind:    task.KindRepro,
		Repo:    cfg.Name,
		BaseRef: cfg.BaseBranch,
		Risk:    taskRisk(rec.Risk),
		Ticket: task.Ticket{
			Source: rec.Ticket.Source,
			Key:    rec.Ticket.Key,
			URL:    rec.Ticket.URL,
			Title:  rec.Ticket.Title,
			Body:   rec.Ticket.Body,
		},
		ReproHypothesis: hyp,
		Context:         cb,
		Budget:          cfg.Budget,
		Issued:          now,
	}
	full := cfg.WithDefaults()
	full.Account = cmp.Or(rec.Account, full.Account)
	if err := full.Validate(); err != nil {
		return fmt.Errorf("repo config %s: %w", cfg.Name, err)
	}
	rec.Task.RepoConfig = full
	rec.Task.ApplyDefaults()
	fitTaskContext(&rec.Task)
	if err := rec.Task.Validate(); err != nil {
		return fmt.Errorf("repro task: %w", err)
	}
	if rec.Repro == nil {
		rec.Repro = &store.ReproState{Needed: true}
	}
	rec.Repro.Status = ""
	rec.Repro.AskedAt = time.Time{}
	rec.Repro.AskedLocalAt = time.Time{}
	rec.Repro.CheckedAt = time.Time{}
	rec.Repro.Fingerprint = reproInputFingerprint(rec.Ticket, cb)
	rec.Repro.Attempts++
	rec.Attempts = 0
	return o.dispatch(ctx, rec, store.Reproducing, "reproducing bug on "+cfg.BaseBranch)
}

func (o *Orchestrator) cancelReproTask(taskID string) (pending bool, err error) {
	if taskID == "" || o.Queue == nil {
		return false, nil
	}
	outcome, cerr := o.Queue.Cancel(taskID)
	if cerr != nil {
		return true, cerr
	}
	if outcome == queue.Stopping || outcome == queue.Dropped {
		return true, nil
	}
	finished, ferr := o.Queue.Finished(taskID)
	if ferr != nil {
		return true, ferr
	}
	return finished, nil
}

func reproCanRecover(r *store.ReproState) bool {
	if r == nil {
		return false
	}
	return r.Held() || (r.Needed && !r.Skipped && r.Status == "")
}

func staleReproDone(rec store.Record, r queue.Done) bool {
	if rec.Task.Kind != task.KindRepro || rec.Task.Issued.IsZero() {
		return false
	}
	if r.Telemetry != nil && !r.Telemetry.Issued.IsZero() && !r.Telemetry.Issued.Equal(rec.Task.Issued) {
		return true
	}
	return !r.Finished.IsZero() && r.Finished.Before(rec.Task.Issued)
}

func reproResultMatchesAttempt(rec *store.Record, res task.Result) bool {
	issued := rec.Task.Issued
	if issued.IsZero() {
		return true
	}
	if !res.Issued.IsZero() {
		return res.Issued.Equal(issued)
	}
	if !res.StartedAt.IsZero() && res.StartedAt.Before(issued) {
		return false
	}
	isRetry := rec.Attempts > 1 || (rec.Repro != nil && rec.Repro.Attempts > 1) || hasRunForTask(rec.Runs, res.TaskID)
	if isRetry && (res.FinishedAt.IsZero() || res.FinishedAt.Before(issued)) {
		return false
	}
	return true
}

func isHexSHA(s string) bool {
	if len(s) < 7 || len(s) > 40 {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

func (o *Orchestrator) stepReproducing(ctx context.Context, rec *store.Record, sources []tickets.Source, now time.Time) error {
	if o.Sources != nil && hasTicket(*rec) {
		tk, ok, err := o.reread(ctx, rec, sources)
		if err != nil {
			return err
		}
		if !ok {
			cancelPending, cerr := o.cancelReproTask(rec.Task.ID)
			if cancelPending {
				rec.CancelPending = true
			} else {
				rec.Task = task.Task{}
			}
			rec.Move(store.Closed, "the ticket no longer qualifies", now)
			if cerr != nil {
				return fmt.Errorf("cancel repro task: %w", cerr)
			}
			return nil
		}
		if ticketEdited(tk, rec.Ticket) {
			reproTask := rec.Task
			cancelPending, cerr := o.cancelReproTask(reproTask.ID)
			invalidateEditedTicket(rec, tk, ticketEditPolicy{
				updateTicketAlways: true,
				clearTriage:        true,
				clearApproval:      true,
				clearResume:        true,
				noteContext:        "while reproducing the bug",
				reasonContext:      "while reproducing the bug",
			}, now)
			rec.Repro = nil
			if cancelPending {
				rec.Task = reproTask
				rec.CancelPending = true
			}
			if cerr != nil {
				return fmt.Errorf("cancel repro task: %w", cerr)
			}
			return nil
		}
	}
	pending, err := o.Queue.Pending(rec.Task.ID)
	if err != nil {
		return err
	}
	if pending {
		o.checkpointProgress(rec)
		return nil
	}
	if finished, err := o.Queue.Finished(rec.Task.ID); err != nil || finished {
		return err
	}
	if rec.Attempts >= o.maxAttempts() {
		if rec.Repro == nil {
			rec.Repro = &store.ReproState{Needed: true}
		}
		rec.Repro.Status = uiverify.ReproStatusUnverifiable
		rec.Repro.Summary = "repro task left the queue without a result"
		rec.Task = task.Task{}
		rec.Move(store.Waiting, "bug reproduction unverifiable: task left the queue without a result", now)
		return nil
	}
	return o.dispatch(ctx, rec, store.Reproducing, "the repro task left the queue without a result; queued again")
}

func (o *Orchestrator) applyRepro(rec *store.Record, r queue.Done, now time.Time) error {
	var reproRes *uiverify.ReproResult
	if o.Results != nil && !r.KeepOutputs {
		if res, err := o.Results(r.TaskID); err == nil && res.TaskID == r.TaskID && res.Repro != nil && reproResultMatchesAttempt(rec, res) {
			reproRes = res.Repro.Clone()
		}
	}
	if rec.Repro == nil {
		rec.Repro = &store.ReproState{Needed: true}
	}
	reason := publish.Scrub(r.Reason)
	rec.RetryAfter = time.Time{}
	rec.Failures = 0
	rec.Task = task.Task{}

	if r.Outcome == task.Cancelled {
		rec.Move(store.Waiting, reason, now)
		return nil
	}
	if reproRes != nil {
		if sha := strings.TrimSpace(reproRes.BaseSHA); isHexSHA(sha) {
			rec.Repro.BaseSHA = sha
		} else {
			rec.Repro.BaseSHA = ""
		}
		rec.Repro.Summary = publish.Scrub(reproRes.Summary)
		rec.Repro.Observed = publish.Scrub(reproRes.Observed)
		rec.Repro.StepsTried = scrubStrings(reproRes.StepsTried)
		rec.Repro.Screenshots = reproScreenshotPaths(reproRes.Artifacts.Screenshots)
		rec.Repro.Video = reproRes.Artifacts.Video
	}
	if r.Outcome == task.ReadyForPR && reproRes != nil && reproRes.Status == uiverify.ReproStatusReproduced && reproRes.ReplayConfirmedRed {
		rec.Repro.Status = uiverify.ReproStatusReproduced
		rec.Repro.FlowPath = reproRes.FlowPath
		rec.Repro.FlowYAML = reproRes.FlowYAML
		rec.Move(store.Triaged, "bug reproduced on base_branch; planning fix", now)
		return nil
	}
	rec.Repro.FlowPath = ""
	rec.Repro.FlowYAML = ""
	if reproRes != nil && reproRes.Status == uiverify.ReproStatusNotReproduced {
		rec.Repro.Status = uiverify.ReproStatusNotReproduced
		rec.Repro.AskedAt = time.Time{}
		rec.Repro.AskedLocalAt = time.Time{}
		rec.Move(store.Waiting, "bug not reproduced on base_branch: "+cmp.Or(rec.Repro.Summary, reason), now)
		return nil
	}
	// Unverifiable or worker infra failure: hold locally without commenting on the ticket.
	rec.Repro.Status = uiverify.ReproStatusUnverifiable
	if rec.Repro.Summary == "" {
		rec.Repro.Summary = reason
	}
	rec.Move(store.Waiting, "bug reproduction unverifiable: "+cmp.Or(rec.Repro.Summary, reason), now)
	return nil
}

func (o *Orchestrator) stepWaitingRepro(ctx context.Context, rec *store.Record, sources []tickets.Source, now time.Time) (bool, error) {
	if rec.State != store.Waiting || rec.PR != 0 || rec.Repro == nil || rec.Repro.Status != uiverify.ReproStatusNotReproduced || !hasTicket(*rec) {
		return false, nil
	}
	// 1. Post the defused text-only not_reproduced comment once (using ticket-system clock).
	if rec.Repro.AskedLocalAt.IsZero() {
		baseBranch := "main"
		if o.Repos != nil && rec.Ticket.Repo != "" {
			if cfg, err := o.Repos(rec.Ticket.Repo); err == nil && cfg.BaseBranch != "" {
				baseBranch = cfg.BaseBranch
			}
		}
		note := publish.ReproNotReproducedNote(
			baseBranch,
			rec.Repro.BaseSHA,
			rec.Repro.StepsTried,
			cmp.Or(rec.Repro.Observed, rec.Repro.Summary),
			len(rec.Repro.Screenshots),
			rec.Repro.Video != "",
		)
		src, err := find(sources, rec.Source)
		if err == nil {
			err = publish.CheckOutgoing(note)
		}
		var at time.Time
		if err == nil {
			at, err = src.Comment(ctx, rec.Ticket.Key, note)
		}
		if err != nil {
			return true, o.stepFailed(rec, "posting bug not-reproduced note", postAttempts, err)
		}
		rec.Failures = 0
		rec.Repro.AskedAt = at
		rec.Repro.AskedLocalAt = now
		return true, nil
	}

	// 2. Reread ticket; close if it no longer qualifies.
	tk, ok, err := o.reread(ctx, rec, sources)
	if err != nil {
		return true, err
	}
	if !ok {
		rec.Move(store.Closed, "the ticket no longer qualifies", now)
		return true, nil
	}

	// 3. Respect automatic repro retry cap (owner can still trigger RetryRepro manually).
	if rec.Repro.Attempts >= maxAutoReproAttempts {
		return true, nil
	}

	// 4. Update-triggered retry gate: owner comment, ticket edit, or attachment update.
	triggerReason := ""
	if ticketEdited(tk, rec.Ticket) {
		triggerReason = "ticket edited after not_reproduced; retrying bug reproduction"
	}
	if triggerReason == "" {
		commented, cerr := o.hasOwnerReproComment(ctx, rec, sources)
		if cerr != nil {
			return true, cerr
		}
		if commented {
			triggerReason = "owner commented after not_reproduced; retrying bug reproduction"
		}
	}
	if triggerReason == "" {
		if o.reproAttachmentsUpdated(ctx, rec, tk, now) {
			triggerReason = "ticket attachments updated after not_reproduced; retrying bug reproduction"
		}
	}
	if triggerReason == "" {
		return true, nil
	}
	rec.Ticket = tk
	rec.Repro.Status = ""
	rec.Repro.AskedAt = time.Time{}
	rec.Repro.AskedLocalAt = time.Time{}
	rec.Repro.CheckedAt = time.Time{}
	rec.Repro.Needed = true
	rec.Repro.Skipped = false
	rec.Move(store.Triaged, triggerReason, now)
	return true, nil
}

func (o *Orchestrator) hasOwnerReproComment(ctx context.Context, rec *store.Record, sources []tickets.Source) (bool, error) {
	if rec.Repro == nil || rec.Repro.AskedAt.IsZero() {
		return false, nil
	}
	src, err := find(sources, rec.Source)
	if err != nil {
		return false, err
	}
	remarks, err := src.Comments(ctx, rec.Ticket.Key, rec.Repro.AskedAt)
	if err != nil {
		return false, err
	}
	for _, r := range remarks {
		if !r.ByOwner || !r.Created.After(rec.Repro.AskedAt) {
			continue
		}
		trimmed := strings.TrimSpace(r.Body)
		firstLine, _, _ := strings.Cut(trimmed, "\n")
		if trimmed == "" || isAgentTicketLead(strings.TrimSpace(firstLine)) || strings.Contains(trimmed, publish.AgentMarker) {
			continue
		}
		return true, nil
	}
	return false, nil
}

func (o *Orchestrator) reproAttachmentsUpdated(ctx context.Context, rec *store.Record, tk tickets.Ticket, now time.Time) bool {
	if rec.Repro == nil || rec.Repro.Fingerprint == "" {
		return false
	}
	watermark := rec.Repro.AskedAt
	if rec.Repro.CheckedAt.After(watermark) {
		watermark = rec.Repro.CheckedAt
	}
	if tk.Updated.IsZero() || watermark.IsZero() || !tk.Updated.After(watermark) {
		return false
	}
	var cb *ctxbundle.Bundle
	if o.Hydrate != nil && !IsSchedule(*rec) && hasTicket(*rec) {
		b, sr, outcome, err := o.Hydrate(ctx, *rec, planner.HydrateScopeTriage)
		if sr != nil {
			recordStageRun(rec, store.StageHydrate, defaultHydrateOutcome(outcome, err), sr, o.repoBudget(rec.Ticket.Repo), now)
		}
		if err != nil {
			return false
		}
		cb = b
	} else {
		cb = o.loadContext(rec.ID)
	}
	rec.Repro.CheckedAt = tk.Updated
	return reproInputFingerprint(tk, cb) != rec.Repro.Fingerprint
}

// RetryRepro clears a pre-planning reproduction hold and schedules a fresh
// KindRepro pass on base_branch, at the owner's word.
func (o *Orchestrator) RetryRepro(id string) error {
	rec, ok, err := o.Table.Get(id)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("no record %s", id)
	}
	if rec.State != store.Waiting || rec.PR != 0 || !reproCanRecover(rec.Repro) {
		return fmt.Errorf("%s is not waiting on a bug reproduction hold", id)
	}
	o.cancelModel(rec.ID)
	rec.Failures = 0
	rec.RetryAfter = time.Time{}
	rec.Repro.Status = ""
	rec.Repro.AskedAt = time.Time{}
	rec.Repro.AskedLocalAt = time.Time{}
	rec.Repro.CheckedAt = time.Time{}
	rec.Repro.Skipped = false
	rec.Repro.Needed = true
	rec.Repro.Attempts = 0
	rec.Move(store.Triaged, "bug reproduction retried by the owner", o.Now())
	return o.Table.Put(rec)
}

// SkipRepro bypasses pre-planning bug reproduction and advances the record to
// Plan without reproduction evidence, at the owner's word.
func (o *Orchestrator) SkipRepro(id string) error {
	rec, ok, err := o.Table.Get(id)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("no record %s", id)
	}
	if rec.PR != 0 || rec.Repro == nil || (rec.State != store.Waiting && rec.State != store.Reproducing) {
		return fmt.Errorf("%s cannot skip bug reproduction in state %s", id, rec.State)
	}
	if rec.State == store.Waiting && !reproCanRecover(rec.Repro) {
		return fmt.Errorf("%s is not waiting on a bug reproduction hold", id)
	}
	var cancelErr error
	if rec.State == store.Reproducing && rec.Task.ID != "" && o.Queue != nil {
		cancelPending, cerr := o.cancelReproTask(rec.Task.ID)
		cancelErr = cerr
		if cancelPending {
			rec.CancelPending = true
		} else {
			rec.Task = task.Task{}
		}
	}
	o.cancelModel(rec.ID)
	rec.Failures = 0
	rec.RetryAfter = time.Time{}
	rec.Repro.Skipped = true
	rec.Repro.AskedAt = time.Time{}
	rec.Repro.AskedLocalAt = time.Time{}
	rec.Repro.CheckedAt = time.Time{}
	rec.Move(store.Triaged, "owner chose to plan without bug reproduction", o.Now())
	if err := o.Table.Put(rec); err != nil {
		return err
	}
	if cancelErr != nil {
		return fmt.Errorf("cancel repro task: %w", cancelErr)
	}
	return nil
}

func reproInputFingerprint(tk tickets.Ticket, cb *ctxbundle.Bundle) string {
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "title:%s\nbody:%s\nrepos:%s\n", tk.Title, tk.Body, strings.Join(ticketRepos(tk), ","))
	if cb != nil {
		atts := make([]ctxbundle.Attachment, 0, len(cb.Attachments))
		for _, a := range cb.Attachments {
			if strings.HasPrefix(a.SourceID, "overflow:") {
				continue
			}
			atts = append(atts, a)
		}
		slices.SortFunc(atts, func(a, b ctxbundle.Attachment) int {
			return strings.Compare(a.Name, b.Name)
		})
		for _, a := range atts {
			_, _ = fmt.Fprintf(h, "att:%s:%s:%d\n", a.Name, a.SHA256, a.Size)
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

func reproScreenshotPaths(shots []uiverify.ScreenshotMeta) []string {
	var out []string
	for _, s := range shots {
		if len(out) >= uiverify.MaxReproScreenshots {
			break
		}
		if uiverify.ValidArtifactRelPath(s.Path) {
			out = append(out, s.Path)
		}
	}
	return out
}

func scrubStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, 0, len(in))
	for _, s := range in {
		if clean := strings.TrimSpace(publish.Scrub(s)); clean != "" {
			out = append(out, clean)
		}
	}
	return out
}
