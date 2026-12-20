package orchestrator

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

var (
	plainID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	unsafe  = regexp.MustCompile(`[^A-Za-z0-9._-]+`)
)

// RecordID names the record for a ticket. A key that is already a safe name,
// such as a Jira key, is used as it is. Any other key, such as a GitHub
// issue's owner/repo#number, becomes a readable prefix plus a hash of the
// whole key, so two keys that read alike can never share a record.
func RecordID(t tickets.Ticket) string {
	if plainID.MatchString(t.Key) {
		return t.Key
	}
	sum := sha256.Sum256([]byte(t.Key))
	prefix := unsafe.ReplaceAllString(t.Key, "-")
	if len(prefix) > 40 {
		prefix = prefix[:40]
	}
	if prefix == "" || prefix[0] == '-' || prefix[0] == '.' || prefix[0] == '_' {
		prefix = "t" + prefix
	}
	return prefix + "-" + hex.EncodeToString(sum[:6])
}

// RecordIDForRepo names the record for an additional repository when a
// single ticket targets more than one repository.
func RecordIDForRepo(t tickets.Ticket, repo string) string {
	return RecordID(tickets.Ticket{Key: t.Key + "-" + repo})
}

func normalizeTriggerLabel(label string) string {
	if trimmed := strings.TrimSpace(label); trimmed != "" {
		return trimmed
	}
	return "AGY"
}

func triggerLabelForSource(src tickets.Source, fallback string) string {
	if labeler, ok := src.(tickets.Labeler); ok {
		if label := strings.TrimSpace(labeler.TriggerLabel()); label != "" {
			return label
		}
	}
	return normalizeTriggerLabel(fallback)
}

func canReopenClosedRecord(existing store.Record, labels []string, repo string) bool {
	if existing.State != store.Closed || existing.PR != 0 || len(existing.Notes) > 0 {
		return false
	}
	return !existing.SuppressRepickup || tickets.HasRepoLabelFor(labels, repo)
}

func resetRecordForFound(rec *store.Record) {
	rec.Account = ""
	rec.Attempts, rec.Failures, rec.Replans, rec.Tokens, rec.Reviews = 0, 0, 0, 0, 0
	rec.OwnerActivityAt, rec.RetryAfter = time.Time{}, time.Time{}
	rec.Kind, rec.Risk, rec.Plan = "", "", ""
	rec.Repro = nil
	rec.PlanBaseSHA, rec.PlanTargets, rec.VerificationPlan, rec.VerificationSkipReason = "", nil, nil, ""
	rec.PriorPlan, rec.PriorTicket, rec.PriorTargets, rec.PriorVerificationPlan = "", "", nil, nil
	rec.Questions = nil
	rec.ClearDiscussion()
	rec.AskedAt, rec.AskedLocalAt, rec.ApprovedLocally = time.Time{}, time.Time{}, false
	rec.Resume, rec.KeepPlan, rec.UnverifiedCheckpoint, rec.Task = false, false, false, task.Task{}
	rec.Pruned, rec.CancelPending, rec.UnlabelPending, rec.SuppressRepickup = false, false, "", false
}

// ticketIntake owns discovering qualifying tickets, reopening unclaimed pre-PR
// closed records, spawning multi-repo child records, and clearing repickup
// suppression once a ticket leaves healthy source scans.
type ticketIntake struct {
	table      Table
	queue      Queue
	label      string
	now        func() time.Time
	accountFor func(string) string
}

func (o *Orchestrator) intakeService() ticketIntake {
	return ticketIntake{
		table:      o.Table,
		queue:      o.Queue,
		label:      o.Label,
		now:        o.Now,
		accountFor: o.accountForRepo,
	}
}

func (ti ticketIntake) resolveAccount(repo string) string {
	if repo == "" || ti.accountFor == nil {
		return ""
	}
	return ti.accountFor(repo)
}

func (o *Orchestrator) triggerLabel() string {
	return normalizeTriggerLabel(o.Label)
}

func (o *Orchestrator) sourceTriggerLabel(src tickets.Source) string {
	return triggerLabelForSource(src, o.Label)
}

// intake records every qualifying ticket that has no record yet and cleanly
// reopens unclaimed pre-PR closed records when the owner re-applies the
// trigger label. A source that fails part way still contributes what it found.
func (o *Orchestrator) intake(ctx context.Context, sources []tickets.Source) error {
	return o.intakeService().run(ctx, sources)
}

func (o *Orchestrator) clearSuppressedMissing(source string, foundKeys map[string]bool) error {
	return o.intakeService().clearSuppressed(map[string]map[string]bool{source: foundKeys})
}

func (o *Orchestrator) spawnRepoRecord(parent store.Record, t tickets.Ticket, repo string, now time.Time) error {
	return o.intakeService().spawnRepoRecord(parent, t, repo, o.triggerLabel(), now)
}

func (ti ticketIntake) run(ctx context.Context, sources []tickets.Source) error {
	var errs []error
	healthyFound := make(map[string]map[string]bool)
	for _, src := range sources {
		if !tickets.IntakeEnabled(src) {
			continue
		}
		triggerLabel := triggerLabelForSource(src, ti.label)
		found, err := src.Find(ctx)
		srcHealthy := err == nil
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", src.Name(), err))
		}
		foundKeys := make(map[string]bool, len(found))
		for _, t := range found {
			foundKeys[t.Key] = true
			if err := ti.intakeTicket(src.Name(), triggerLabel, t); err != nil {
				errs = append(errs, err)
			}
		}
		if srcHealthy {
			healthyFound[src.Name()] = foundKeys
		}
	}
	if len(healthyFound) > 0 {
		if err := ti.clearSuppressed(healthyFound); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (ti ticketIntake) intakeTicket(srcName, triggerLabel string, t tickets.Ticket) error {
	id := RecordID(t)
	existing, ok, err := ti.table.Get(id)
	if err != nil {
		return err
	}
	now := ti.now()
	if ok {
		reopened, didReopen, rerr := ti.reopenPrimary(existing, t, triggerLabel, now)
		if rerr != nil {
			return rerr
		}
		return ti.intakeExistingRepos(reopened, t, didReopen, triggerLabel, now)
	}
	primary := t
	if len(t.Repos) > 1 {
		primary.Repo = t.Repos[0]
		primary.Repos = []string{t.Repos[0]}
	}
	rec := store.Record{ID: id, Source: srcName, Account: ti.resolveAccount(primary.Repo), Ticket: primary, Created: now}
	rec.Move(store.Found, fmt.Sprintf("assigned to the owner and labeled %s", ti.label), now)
	if err := ti.table.Put(rec); err != nil {
		return err
	}
	var errs []error
	for _, repo := range t.Repos[min(1, len(t.Repos)):] {
		if err := ti.spawnRepoRecord(rec, t, repo, triggerLabel, now); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (ti ticketIntake) reopenPrimary(existing store.Record, t tickets.Ticket, triggerLabel string, now time.Time) (store.Record, bool, error) {
	if !canReopenClosedRecord(existing, t.Labels, existing.Ticket.Repo) {
		return existing, false, nil
	}
	busy, err := ti.hasPendingCancelledTask(existing)
	if err != nil || busy {
		return existing, false, err
	}
	primary := t
	if repos := effectiveRepos(t); len(repos) > 0 {
		chosen, ok, err := ti.pickReopenPrimaryRepo(existing, t, repos)
		if err != nil {
			return existing, false, err
		}
		if !ok {
			return existing, false, nil
		}
		primary.Repo = chosen
		if len(t.Repos) > 0 || len(repos) > 1 {
			primary.Repos = []string{chosen}
		}
		primary.Unrouted = ""
	}
	if triggerLabel == "" {
		triggerLabel = normalizeTriggerLabel(ti.label)
	}
	existing.Ticket = primary
	resetRecordForFound(&existing)
	existing.Account = ti.resolveAccount(primary.Repo)
	existing.Move(store.Found, fmt.Sprintf("assigned to the owner and labeled %s", triggerLabel), now)
	if err := ti.table.Put(existing); err != nil {
		return existing, false, err
	}
	return existing, true, nil
}

func (ti ticketIntake) pickReopenPrimaryRepo(existing store.Record, t tickets.Ticket, repos []string) (string, bool, error) {
	if existing.Ticket.Repo != "" {
		for _, repo := range repos {
			if !strings.EqualFold(repo, existing.Ticket.Repo) {
				continue
			}
			claimed, err := ti.hasChildRecord(t, repo)
			if err != nil {
				return "", false, err
			}
			if !claimed {
				return repo, true, nil
			}
		}
	}
	for _, repo := range repos {
		claimed, err := ti.hasChildRecord(t, repo)
		if err != nil {
			return "", false, err
		}
		if !claimed {
			return repo, true, nil
		}
	}
	return "", false, nil
}

func (ti ticketIntake) hasChildRecord(t tickets.Ticket, repo string) (bool, error) {
	cid := RecordIDForRepo(t, repo)
	if cid == RecordID(t) {
		return false, nil
	}
	_, ok, err := ti.table.Get(cid)
	if err != nil {
		return false, err
	}
	return ok, nil
}

func (ti ticketIntake) intakeExistingRepos(primary store.Record, t tickets.Ticket, primaryReopened bool, triggerLabel string, now time.Time) error {
	var errs []error
	repos := effectiveRepos(t)
	for _, repo := range repos {
		if repo == "" || strings.EqualFold(repo, primary.Ticket.Repo) {
			continue
		}
		if !primaryReopened {
			child, ok, err := ti.table.Get(RecordIDForRepo(t, repo))
			if err != nil {
				errs = append(errs, err)
				continue
			}
			if ok && child.State != store.Closed {
				continue
			}
			if !ok && (len(repos) <= 1 || (primary.State != store.Found && !(primary.State == store.Closed && primary.PR == 0))) {
				continue
			}
		}
		if err := ti.spawnRepoRecord(primary, t, repo, triggerLabel, now); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (ti ticketIntake) clearSuppressed(healthyFound map[string]map[string]bool) error {
	recs, err := ti.table.List()
	if err != nil {
		return err
	}
	var errs []error
	for _, rec := range recs {
		foundKeys, healthy := healthyFound[rec.Source]
		if !healthy || !rec.SuppressRepickup || foundKeys[rec.Ticket.Key] {
			continue
		}
		rec.SuppressRepickup = false
		if err := ti.table.Put(rec); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (ti ticketIntake) hasPendingCancelledTask(rec store.Record) (bool, error) {
	if ti.queue == nil {
		return rec.CancelPending, nil
	}
	taskID := cmp.Or(rec.Task.ID, rec.ID)
	if taskID == "" {
		return rec.CancelPending, nil
	}
	pending, err := ti.queue.Pending(taskID)
	if err != nil {
		return false, err
	}
	if pending {
		return true, nil
	}
	finished, err := ti.queue.Finished(taskID)
	if err != nil {
		return false, err
	}
	return finished || rec.CancelPending, nil
}

func (ti ticketIntake) spawnRepoRecord(parent store.Record, t tickets.Ticket, repo, triggerLabel string, now time.Time) error {
	id := RecordIDForRepo(t, repo)
	existing, ok, err := ti.table.Get(id)
	if err != nil {
		return err
	}
	if ok {
		if !canReopenClosedRecord(existing, t.Labels, repo) {
			return nil
		}
		busy, err := ti.hasPendingCancelledTask(existing)
		if err != nil || busy {
			return err
		}
	}
	tk := t
	tk.Repo = repo
	tk.Repos = []string{repo}
	tk.Unrouted = ""
	if ok {
		if triggerLabel == "" {
			triggerLabel = normalizeTriggerLabel(ti.label)
		}
		why := fmt.Sprintf("the ticket names %s again", repo)
		if existing.Reason == "cancelled by the owner" || existing.Reason == "dropped by the owner" {
			why = fmt.Sprintf("assigned to the owner and labeled %s (%s)", triggerLabel, repo)
		}
		existing.Ticket = tk
		resetRecordForFound(&existing)
		existing.Account = ti.resolveAccount(repo)
		existing.Move(store.Found, why, now)
		return ti.table.Put(existing)
	}
	child := store.Record{ID: id, Source: parent.Source, Account: ti.resolveAccount(repo), Ticket: tk, Created: now}
	child.Move(store.Found, fmt.Sprintf("assigned to the owner and labeled %s (%s)", ti.label, repo), now)
	return ti.table.Put(child)
}
