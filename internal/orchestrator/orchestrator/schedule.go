package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
	"github.com/jkjamies/agy-sdlc/internal/platform/gitx"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

// Schedule cadences.
const (
	CadenceOnce   = "once"
	Cadence1h     = "1h"
	Cadence3h     = "3h"
	Cadence6h     = "6h"
	Cadence12h    = "12h"
	CadenceDaily  = "daily"
	CadenceWeekly = "weekly"

	// DefaultScheduleAt is the default 24-hour time for daily and weekly
	// schedules when none is given.
	DefaultScheduleAt = "09:00"

	maxScheduleTitleRunes  = 200
	maxSchedulePromptBytes = 16000
	scheduleSourcePrefix   = task.SourceSchedule + ":"
)

var (
	scheduleIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)
	scheduleAtPattern = regexp.MustCompile(`^([01][0-9]|2[0-3]):([0-5][0-9])$`)
	slugNonAlnum      = regexp.MustCompile(`[^a-z0-9]+`)
)

var scheduleIntervals = map[string]int{
	Cadence1h:  1,
	Cadence3h:  3,
	Cadence6h:  6,
	Cadence12h: 12,
}

var scheduleWeekdays = map[string]time.Weekday{
	"mon": time.Monday,
	"tue": time.Tuesday,
	"wed": time.Wednesday,
	"thu": time.Thursday,
	"fri": time.Friday,
	"sat": time.Saturday,
	"sun": time.Sunday,
}

var scheduleDayLabels = map[string]string{
	"mon": "Mon",
	"tue": "Tue",
	"wed": "Wed",
	"thu": "Thu",
	"fri": "Fri",
	"sat": "Sat",
	"sun": "Sun",
}

// Schedule is a recurring or one-shot prompt configured by the owner in
// orchestrator.json.
type Schedule struct {
	ID      string `json:"id"`
	Repo    string `json:"repo"`
	Title   string `json:"title"`
	Prompt  string `json:"prompt"`
	Cadence string `json:"cadence"`
	Day     string `json:"day,omitempty"`
	At      string `json:"at,omitempty"`
	PR      bool   `json:"pr"`
	Off     bool   `json:"off,omitempty"`
}

// ValidScheduleID reports whether id is a valid schedule identifier.
func ValidScheduleID(id string) bool {
	return scheduleIDPattern.MatchString(id)
}

// ScheduleBranchFor returns the persistent remote branch under agy/ for a
// branch-only schedule.
func ScheduleBranchFor(id string) string {
	return "agy/sched-" + id
}

// IsSchedule reports whether rec came from a scheduled prompt.
func IsSchedule(rec store.Record) bool {
	return strings.HasPrefix(rec.Source, scheduleSourcePrefix) || rec.Ticket.Source == task.SourceSchedule
}

// ScheduleID returns the schedule identifier for a scheduled record, or "".
func ScheduleID(rec store.Record) string {
	if after, ok := strings.CutPrefix(rec.Source, scheduleSourcePrefix); ok {
		return after
	}
	return ""
}

// Normalize trims whitespace, lowercases Cadence and Day, and fills in
// DefaultScheduleAt for daily and weekly schedules when At is empty.
func (s *Schedule) Normalize() {
	s.ID = strings.TrimSpace(s.ID)
	s.Repo = strings.TrimSpace(s.Repo)
	s.Title = strings.TrimSpace(s.Title)
	s.Cadence = strings.ToLower(strings.TrimSpace(s.Cadence))
	s.Day = strings.ToLower(strings.TrimSpace(s.Day))
	s.At = strings.TrimSpace(s.At)
	if (s.Cadence == CadenceDaily || s.Cadence == CadenceWeekly) && s.At == "" {
		s.At = DefaultScheduleAt
	}
}

// Validate checks that s obeys all schedule field rules.
func (s Schedule) Validate() error {
	var errs []error
	if !ValidScheduleID(s.ID) {
		errs = append(errs, fmt.Errorf("schedule id %q must match %s", s.ID, scheduleIDPattern))
	}
	if !repoconfig.ValidName(s.Repo) {
		errs = append(errs, fmt.Errorf("schedule %q repo %q is not a valid repo name", s.ID, s.Repo))
	}
	if strings.TrimSpace(s.Title) == "" || strings.ContainsAny(s.Title, "\r\n") || utf8.RuneCountInString(s.Title) > maxScheduleTitleRunes {
		errs = append(errs, fmt.Errorf("schedule %q title must be a single non-empty line of at most %d characters", s.ID, maxScheduleTitleRunes))
	}
	if strings.TrimSpace(s.Prompt) == "" || len(s.Prompt) > maxSchedulePromptBytes {
		errs = append(errs, fmt.Errorf("schedule %q prompt must be non-empty and at most %d bytes", s.ID, maxSchedulePromptBytes))
	}
	if found := secretscan.Found(s.Prompt); len(found) > 0 {
		errs = append(errs, fmt.Errorf("schedule %q prompt matched credential rule %s", s.ID, found[0]))
	}
	switch s.Cadence {
	case CadenceOnce, Cadence1h, Cadence3h, Cadence6h, Cadence12h:
		if s.At != "" {
			errs = append(errs, fmt.Errorf("schedule %q with cadence %s must not set at", s.ID, s.Cadence))
		}
		if s.Day != "" {
			errs = append(errs, fmt.Errorf("schedule %q with cadence %s must not set day", s.ID, s.Cadence))
		}
	case CadenceDaily:
		if !scheduleAtPattern.MatchString(s.At) {
			errs = append(errs, fmt.Errorf("schedule %q with cadence daily needs at as 24-hour HH:MM", s.ID))
		}
		if s.Day != "" {
			errs = append(errs, fmt.Errorf("schedule %q with cadence daily must not set day", s.ID))
		}
	case CadenceWeekly:
		if !scheduleAtPattern.MatchString(s.At) {
			errs = append(errs, fmt.Errorf("schedule %q with cadence weekly needs at as 24-hour HH:MM", s.ID))
		}
		if _, ok := scheduleWeekdays[strings.ToLower(s.Day)]; !ok {
			errs = append(errs, fmt.Errorf("schedule %q with cadence weekly needs day (mon, tue, wed, thu, fri, sat, or sun)", s.ID))
		}
	default:
		errs = append(errs, fmt.Errorf("schedule %q cadence %q must be once, 1h, 3h, 6h, 12h, daily, or weekly", s.ID, s.Cadence))
	}
	return errors.Join(errs...)
}

// ValidateSchedules validates each schedule in list and checks that every ID
// is unique.
func ValidateSchedules(list []Schedule) error {
	var errs []error
	seen := make(map[string]bool, len(list))
	for _, s := range list {
		if err := s.Validate(); err != nil {
			errs = append(errs, err)
		}
		if s.ID != "" {
			if seen[s.ID] {
				errs = append(errs, fmt.Errorf("duplicate schedule id %q", s.ID))
			}
			seen[s.ID] = true
		}
	}
	return errors.Join(errs...)
}

// ScheduleSlug derives a unique schedule ID matching scheduleIDPattern from
// title, appending -2, -3, ... when needed.
func ScheduleSlug(title string, existing []Schedule) string {
	base := slugNonAlnum.ReplaceAllString(strings.ToLower(title), "-")
	base = strings.Trim(base, "-")
	if base == "" {
		base = "sched"
	}
	if len(base) > 28 {
		base = strings.TrimRight(base[:28], "-")
	}
	used := make(map[string]bool, len(existing))
	for _, s := range existing {
		used[s.ID] = true
	}
	if !used[base] {
		return base
	}
	for n := 2; ; n++ {
		cand := fmt.Sprintf("%s-%d", base, n)
		if len(cand) > 32 {
			trimLen := 32 - len(fmt.Sprintf("-%d", n))
			cand = fmt.Sprintf("%s-%d", strings.TrimRight(base[:trimLen], "-"), n)
		}
		if !used[cand] {
			return cand
		}
	}
}

// When returns a human-readable description of when s runs.
func (s Schedule) When() string {
	switch s.Cadence {
	case Cadence1h:
		return "every hour"
	case Cadence3h:
		return "every 3 hours"
	case Cadence6h:
		return "every 6 hours"
	case Cadence12h:
		return "every 12 hours"
	case CadenceDaily:
		return "daily at " + s.At
	case CadenceWeekly:
		day := scheduleDayLabels[strings.ToLower(s.Day)]
		if day == "" {
			day = s.Day
		}
		return "weekly on " + day + " at " + s.At
	default:
		return "once"
	}
}

// slotID computes the deterministic current-window slot key for s at now, and
// reports whether s is due in that window.
func (s Schedule) slotID(now time.Time) (string, bool) {
	local := now.Local()
	switch s.Cadence {
	case CadenceOnce:
		return fmt.Sprintf("SCHED-%s-1", s.ID), true
	case CadenceDaily:
		hh, mm, ok := parseHHMM(s.At)
		if !ok {
			return "", false
		}
		todayAt := time.Date(local.Year(), local.Month(), local.Day(), hh, mm, 0, 0, local.Location())
		if local.Before(todayAt) {
			return "", false
		}
		return fmt.Sprintf("SCHED-%s-%s", s.ID, local.Format("20060102")), true
	case CadenceWeekly:
		hh, mm, ok := parseHHMM(s.At)
		if !ok {
			return "", false
		}
		targetDay, ok := scheduleWeekdays[strings.ToLower(s.Day)]
		if !ok {
			return "", false
		}
		daysBack := (int(local.Weekday()) - int(targetDay) + 7) % 7
		slotDate := time.Date(local.Year(), local.Month(), local.Day(), hh, mm, 0, 0, local.Location()).AddDate(0, 0, -daysBack)
		if local.Before(slotDate) {
			return "", false
		}
		return fmt.Sprintf("SCHED-%s-%s", s.ID, slotDate.Format("20060102")), true
	default:
		if hours, ok := scheduleIntervals[s.Cadence]; ok {
			bucket := (local.Hour() / hours) * hours
			return fmt.Sprintf("SCHED-%s-%s-%02d", s.ID, local.Format("20060102"), bucket), true
		}
		return "", false
	}
}

func parseHHMM(at string) (int, int, bool) {
	m := scheduleAtPattern.FindStringSubmatch(at)
	if m == nil {
		return 0, 0, false
	}
	hh, _ := strconv.Atoi(m[1])
	mm, _ := strconv.Atoi(m[2])
	return hh, mm, true
}

// intakeSchedules evaluates configured schedules for the current pass with
// anti-stacking guards: at most one active record per schedule, and at most
// one record per deterministic current-window slot.
func (o *Orchestrator) intakeSchedules() error {
	if o.Schedules == nil {
		return nil
	}
	schedules, err := o.Schedules()
	if err != nil {
		return fmt.Errorf("schedules: %w", err)
	}
	if len(schedules) == 0 {
		return nil
	}
	recs, err := o.Table.List()
	if err != nil {
		return err
	}
	var errs []error
	for _, s := range schedules {
		if s.Off {
			continue
		}
		if _, active := activeForSchedule(recs, s.ID); active {
			continue
		}
		now := o.Now()
		slot, due := s.slotID(now)
		if !due {
			continue
		}
		if _, exists, err := o.Table.Get(slot); err != nil || exists {
			if err != nil {
				errs = append(errs, err)
			}
			continue
		}
		rec := newScheduleRecord(s, slot, now, "scheduled prompt ("+s.When()+")")
		rec.Account = o.accountForRepo(s.Repo)
		if err := o.Table.Put(rec); err != nil {
			errs = append(errs, err)
			continue
		}
		recs = append(recs, rec)
		if s.Cadence == CadenceOnce && o.DisableSchedule != nil {
			if err := o.DisableSchedule(s.ID); err != nil {
				errs = append(errs, fmt.Errorf("disable once schedule %s: %w", s.ID, err))
			}
		}
	}
	return errors.Join(errs...)
}

// RunSchedule queues an immediate run of schedule id using the next sequence
// slot SCHED-<id>-<seq> not yet in Table, unless a run for id is already
// active.
func (o *Orchestrator) RunSchedule(ctx context.Context, id string) (store.Record, error) {
	if o.Schedules == nil {
		return store.Record{}, errors.New("no schedules are configured")
	}
	schedules, err := o.Schedules()
	if err != nil {
		return store.Record{}, err
	}
	var found *Schedule
	for i := range schedules {
		if schedules[i].ID == id {
			found = &schedules[i]
			break
		}
	}
	if found == nil {
		return store.Record{}, fmt.Errorf("no schedule %s", id)
	}
	recs, err := o.Table.List()
	if err != nil {
		return store.Record{}, err
	}
	if activeRec, active := activeForSchedule(recs, found.ID); active {
		return store.Record{}, fmt.Errorf("schedule %s already has %s running (%s)", found.ID, activeRec.ID, activeRec.State)
	}
	slot, err := o.nextScheduleSeq(found.ID)
	if err != nil {
		return store.Record{}, err
	}
	now := o.Now()
	rec := newScheduleRecord(*found, slot, now, "started by the owner")
	rec.Account = o.accountForRepo(found.Repo)
	if o.Queue != nil && o.Repos != nil {
		if err := o.start(ctx, &rec, "started by the owner"); err != nil {
			return store.Record{}, err
		}
	}
	if err := o.Table.Put(rec); err != nil {
		return store.Record{}, err
	}
	if !o.teamsDown {
		beforeTeams := rec
		_ = o.postTeams(ctx, &rec)
		if changed(beforeTeams, rec) {
			_ = o.Table.Put(rec)
		}
	}
	if found.Cadence == CadenceOnce && !found.Off && o.DisableSchedule != nil {
		_ = o.DisableSchedule(found.ID)
	}
	return rec, nil
}

func activeForSchedule(recs []store.Record, id string) (store.Record, bool) {
	src := scheduleSourcePrefix + id
	for _, r := range recs {
		if r.Source == src && !r.State.Final() && r.State != store.Dropped {
			return r, true
		}
	}
	return store.Record{}, false
}

func (o *Orchestrator) nextScheduleSeq(id string) (string, error) {
	for seq := 1; ; seq++ {
		slot := fmt.Sprintf("SCHED-%s-%d", id, seq)
		_, exists, err := o.Table.Get(slot)
		if err != nil {
			return "", err
		}
		if !exists {
			return slot, nil
		}
	}
}

func newScheduleRecord(s Schedule, slot string, now time.Time, why string) store.Record {
	rec := store.Record{
		ID:     slot,
		Source: scheduleSourcePrefix + s.ID,
		NoPR:   !s.PR,
		Ticket: tickets.Ticket{
			Source: task.SourceSchedule,
			Key:    slot,
			Title:  s.Title,
			Body:   s.Prompt,
			Repo:   s.Repo,
		},
		Created: now,
	}
	rec.Move(store.Found, why, now)
	return rec
}

func (o *Orchestrator) branchExistsFor(ctx context.Context, account string, cfg repoconfig.Config, branch string) (bool, error) {
	if o.BranchExistsFor != nil {
		return o.BranchExistsFor(ctx, account, cfg, branch)
	}
	return o.branchExists(ctx, cfg.CloneURL, branch)
}

func (o *Orchestrator) branchExists(ctx context.Context, cloneURL, branch string) (bool, error) {
	if o.BranchExists != nil {
		return o.BranchExists(ctx, cloneURL, branch)
	}
	err := gitx.Reach(ctx, cloneURL, branch)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, gitx.ErrNoBranch):
		return false, nil
	}
	return false, err
}
