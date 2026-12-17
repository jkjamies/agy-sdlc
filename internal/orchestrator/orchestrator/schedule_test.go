package orchestrator

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
	"github.com/jkjamies/agy-sdlc/internal/platform/proc"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/publisher/flow"
)

func mustGitRepo(t *testing.T, dir string, args ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
	proc.Group(cmd, 5*time.Second)
	cmd.Dir = dir
	cmd.Env = proc.CleanEnv(
		"HOME="+t.TempDir(),
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_ALLOW_PROTOCOL=file",
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
}

func TestScheduleValidationAndSlug(t *testing.T) {
	t.Parallel()
	valid := Schedule{
		ID:      "kt-to-go",
		Repo:    "kodalitywasm",
		Title:   "Migrate next Kotlin package to Go",
		Prompt:  "Inspect unmigrated files and port the next package to Go with full tests.",
		Cadence: "DAILY",
	}
	valid.Normalize()
	if valid.Cadence != CadenceDaily || valid.At != DefaultScheduleAt {
		t.Fatalf("Normalize() = %+v", valid)
	}
	if err := valid.Validate(); err != nil {
		t.Fatalf("Validate() = %v", err)
	}
	if got := valid.When(); got != "daily at 09:00" {
		t.Fatalf("When() = %q, want %q", got, "daily at 09:00")
	}

	weekly := valid
	weekly.ID = "weekly-audit"
	weekly.Cadence = "Weekly"
	weekly.Day = "MON"
	weekly.At = "14:30"
	weekly.Normalize()
	if err := weekly.Validate(); err != nil {
		t.Fatalf("weekly Validate() = %v", err)
	}
	if got := weekly.When(); got != "weekly on Mon at 14:30" {
		t.Fatalf("weekly When() = %q", got)
	}

	once := valid
	once.ID = "once-mig"
	once.Cadence = "once"
	once.At = ""
	once.Normalize()
	if err := once.Validate(); err != nil {
		t.Fatalf("once Validate() = %v", err)
	}
	if got := once.When(); got != "once" {
		t.Fatalf("once When() = %q", got)
	}

	allSchedules := []Schedule{valid, weekly, once}
	for _, tc := range []struct {
		id      string
		raw     string
		cadence string
		when    string
	}{
		{"hourly-1h", " 1H ", Cadence1h, "every hour"},
		{"hourly-3h", "3h", Cadence3h, "every 3 hours"},
		{"hourly-6h", "6h", Cadence6h, "every 6 hours"},
		{"hourly-12h", "12h", Cadence12h, "every 12 hours"},
	} {
		sc := valid
		sc.ID = tc.id
		sc.Cadence = tc.raw
		sc.At = ""
		sc.Day = ""
		sc.Normalize()
		if sc.Cadence != tc.cadence || sc.At != "" {
			t.Fatalf("%s Normalize() = %+v", tc.id, sc)
		}
		if err := sc.Validate(); err != nil {
			t.Fatalf("%s Validate() = %v", tc.id, err)
		}
		if got := sc.When(); got != tc.when {
			t.Fatalf("%s When() = %q, want %q", tc.id, got, tc.when)
		}
		allSchedules = append(allSchedules, sc)
	}

	if err := ValidateSchedules(allSchedules); err != nil {
		t.Fatalf("ValidateSchedules() = %v", err)
	}
	if err := ValidateSchedules([]Schedule{valid, valid}); err == nil || !strings.Contains(err.Error(), "duplicate") {
		t.Fatalf("ValidateSchedules duplicate = %v", err)
	}

	existing := []Schedule{{ID: "migrate-kotlin"}, {ID: "migrate-kotlin-2"}}
	if got := ScheduleSlug("Migrate Kotlin!", existing); got != "migrate-kotlin-3" {
		t.Fatalf("ScheduleSlug() = %q, want migrate-kotlin-3", got)
	}
	if got := ScheduleSlug("!!!", nil); got != "sched" {
		t.Fatalf("ScheduleSlug(!!!) = %q, want sched", got)
	}
	longTitle := "Migrate all remaining legacy Kotlin packages to Go"
	firstLong := ScheduleSlug(longTitle, nil)
	secondLong := ScheduleSlug(longTitle, []Schedule{{ID: firstLong}})
	if !ValidScheduleID(firstLong) || !ValidScheduleID(secondLong) || firstLong == secondLong {
		t.Fatalf("long ScheduleSlug = %q, %q", firstLong, secondLong)
	}
	if s, due := (Schedule{ID: "x", Cadence: "unknown"}).slotID(time.Now()); due || s != "" {
		t.Fatalf("unknown cadence slotID = %q, %v", s, due)
	}
	if s, due := (Schedule{ID: "x", Cadence: CadenceDaily, At: "bad"}).slotID(time.Now()); due || s != "" {
		t.Fatalf("bad daily time slotID = %q, %v", s, due)
	}
	if s, due := (Schedule{ID: "x", Cadence: CadenceWeekly, Day: "bad", At: "09:00"}).slotID(time.Now()); due || s != "" {
		t.Fatalf("bad weekly day slotID = %q, %v", s, due)
	}

	bad := []Schedule{
		{ID: "Bad_ID", Repo: "kodalitywasm", Title: "t", Prompt: "p", Cadence: "daily", At: "09:00"},
		{ID: "ok", Repo: "bad/repo", Title: "t", Prompt: "p", Cadence: "daily", At: "09:00"},
		{ID: "ok", Repo: "kodalitywasm", Title: "", Prompt: "p", Cadence: "daily", At: "09:00"},
		{ID: "ok", Repo: "kodalitywasm", Title: "line1\nline2", Prompt: "p", Cadence: "daily", At: "09:00"},
		{ID: "ok", Repo: "kodalitywasm", Title: strings.Repeat("a", 201), Prompt: "p", Cadence: "daily", At: "09:00"},
		{ID: "ok", Repo: "kodalitywasm", Title: "t", Prompt: "", Cadence: "daily", At: "09:00"},
		{ID: "ok", Repo: "kodalitywasm", Title: "t", Prompt: strings.Repeat("a", 16001), Cadence: "daily", At: "09:00"},
		{ID: "ok", Repo: "kodalitywasm", Title: "t", Prompt: "ghp_0123456789abcdefghijklmnopqrstuvwxyz", Cadence: "daily", At: "09:00"},
		{ID: "ok", Repo: "kodalitywasm", Title: "t", Prompt: "p", Cadence: "hourly"},
		{ID: "ok", Repo: "kodalitywasm", Title: "t", Prompt: "p", Cadence: "2h"},
		{ID: "ok", Repo: "kodalitywasm", Title: "t", Prompt: "p", Cadence: "4h"},
		{ID: "ok", Repo: "kodalitywasm", Title: "t", Prompt: "p", Cadence: "24h"},
		{ID: "ok", Repo: "kodalitywasm", Title: "t", Prompt: "p", Cadence: "1h", At: "09:00"},
		{ID: "ok", Repo: "kodalitywasm", Title: "t", Prompt: "p", Cadence: "3h", Day: "mon"},
		{ID: "ok", Repo: "kodalitywasm", Title: "t", Prompt: "p", Cadence: "6h", At: "00:00"},
		{ID: "ok", Repo: "kodalitywasm", Title: "t", Prompt: "p", Cadence: "12h", Day: "fri"},
		{ID: "ok", Repo: "kodalitywasm", Title: "t", Prompt: "p", Cadence: "once", At: "09:00"},
		{ID: "ok", Repo: "kodalitywasm", Title: "t", Prompt: "p", Cadence: "daily", Day: "mon", At: "09:00"},
		{ID: "ok", Repo: "kodalitywasm", Title: "t", Prompt: "p", Cadence: "daily", At: "25:00"},
		{ID: "ok", Repo: "kodalitywasm", Title: "t", Prompt: "p", Cadence: "weekly", Day: "funday", At: "09:00"},
		{ID: "ok", Repo: "kodalitywasm", Title: "t", Prompt: "p", Cadence: "weekly", Day: "mon", At: ""},
	}
	for i, s := range bad {
		if err := s.Validate(); err == nil {
			t.Errorf("bad[%d] (%+v) unexpectedly validated", i, s)
		}
	}
	if err := ValidateSchedules(bad[:1]); err == nil {
		t.Fatal("ValidateSchedules with invalid schedule succeeded")
	}
	if got := (Schedule{Cadence: CadenceWeekly, Day: "custom", At: "09:00"}).When(); got != "weekly on custom at 09:00" {
		t.Fatalf("When() custom day = %q", got)
	}
	if s, due := (Schedule{ID: "x", Cadence: CadenceWeekly, Day: "mon", At: "bad"}).slotID(time.Now()); due || s != "" {
		t.Fatalf("bad weekly time slotID = %q, %v", s, due)
	}
}

func TestDailyScheduleAntiStackingAndBranchModeProgression(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.src.tickets = nil

	// Start at 2026-10-13 08:30 local time (before 09:00 target).
	clock := time.Date(2026, 10, 13, 8, 30, 0, 0, time.Local)
	e.o.Now = func() time.Time { return clock }
	e.q.Now = e.o.Now

	sched := Schedule{
		ID:      "kt-to-go",
		Repo:    "kodalitywasm",
		Title:   "Migrate next Kotlin package to Go",
		Prompt:  "Port the next Kotlin package to Go.",
		Cadence: CadenceDaily,
		At:      "09:00",
		PR:      false,
	}
	e.o.Repos = func(name string) (repoconfig.Config, error) {
		return repoconfig.Config{Name: name, CloneURL: "https://github.com/o/r.git", BaseBranch: "main", Budget: task.Budget{MaxTokens: 750_000}}, nil
	}
	var branchOnRemote bool
	e.o.BranchExists = func(_ context.Context, _, branch string) (bool, error) {
		return branchOnRemote && branch == "agy/sched-kt-to-go", nil
	}
	e.o.Schedules = func() ([]Schedule, error) { return []Schedule{sched}, nil }
	// Even with NeedsApproval set, scheduled prompts skip triage/planning/approval.
	e.o.NeedsApproval = func(store.Record) bool { return true }

	// 08:30 is before 09:00 -> nothing spawned.
	e.tick(t)
	if recs, _ := e.table.List(); len(recs) != 0 {
		t.Fatalf("before 09:00 spawned %+v", recs)
	}

	// Move to 09:05 on Day 1 -> spawns SCHED-kt-to-go-20261013 and queues Run #1 from main.
	clock = time.Date(2026, 10, 13, 9, 5, 0, 0, time.Local)
	e.tick(t)
	const day1ID = "SCHED-kt-to-go-20261013"
	rec, ok, err := e.table.Get(day1ID)
	if err != nil || !ok || rec.State != store.Queued || !rec.NoPR {
		t.Fatalf("Day 1 record = %+v, ok=%v, err=%v", rec, ok, err)
	}

	// Calling Tick() again 2 minutes later on the same day must NOT stack a second record.
	clock = clock.Add(2 * time.Minute)
	e.tick(t)
	if recs, _ := e.table.List(); len(recs) != 1 {
		t.Fatalf("second pass on same day stacked records: %+v", recs)
	}

	// Verify Run #1 task uses BaseRef="main" and ScheduleBranch="agy/sched-kt-to-go".
	tk1 := e.work(t, task.ReadyForPR, "ported pkg1")
	if tk1.BaseRef != "main" || tk1.ScheduleBranch != "agy/sched-kt-to-go" || !tk1.NoPR {
		t.Fatalf("Run #1 task = %+v", tk1)
	}

	// Next pass verifies and publishes Run #1 to agy/sched-kt-to-go without a PR, finishing as Merged.
	e.gh.unreviewed = "CodeRabbit CLI review is off for this repo"
	e.tick(t)
	e.gh.unreviewed = ""
	rec, _, _ = e.table.Get(day1ID)
	if rec.State != store.Merged || !strings.Contains(rec.Reason, "pushed abcdef1 to agy/sched-kt-to-go (no pull request); no CodeRabbit review covers it:") {
		t.Fatalf("after Run #1 publish, rec = %+v", rec)
	}
	branchOnRemote = true

	// Another pass on the same day after completion still must not spawn again today.
	clock = clock.Add(10 * time.Minute)
	e.tick(t)
	if recs, _ := e.table.List(); len(recs) != 1 {
		t.Fatalf("pass after completion on same day spawned again: %+v", recs)
	}

	// Simulate laptop sleeping for 3 days and waking up on 2026-10-16 at 10:00.
	// Only today's window (SCHED-kt-to-go-20261016) may spawn (no backlog stack for Oct 14 & 15),
	// and Run #2 must use BaseRef="agy/sched-kt-to-go"!
	clock = time.Date(2026, 10, 16, 10, 0, 0, 0, time.Local)
	e.tick(t)
	recs, _ := e.table.List()
	if len(recs) != 2 {
		t.Fatalf("after waking from 3-day sleep, expected 2 total records, got %d: %+v", len(recs), recs)
	}
	const day4ID = "SCHED-kt-to-go-20261016"
	rec2, ok, _ := e.table.Get(day4ID)
	if !ok || rec2.State != store.Queued {
		t.Fatalf("Day 4 record = %+v, ok=%v", rec2, ok)
	}
	if rec2.Task.BaseRef != "agy/sched-kt-to-go" || rec2.Task.ScheduleBranch != "agy/sched-kt-to-go" {
		t.Fatalf("Run #2 task BaseRef = %q, ScheduleBranch = %q; want agy/sched-kt-to-go", rec2.Task.BaseRef, rec2.Task.ScheduleBranch)
	}

	// While Run #2 is still active (Queued), advancing to the next day (2026-10-17) must NOT spawn Run #3!
	clock = time.Date(2026, 10, 17, 11, 0, 0, 0, time.Local)
	e.tick(t)
	if recs, _ := e.table.List(); len(recs) != 2 {
		t.Fatalf("active run failed to block next day's run: %+v", recs)
	}

	// When Run #2 reports NeedsHuman (e.g. nothing left to migrate), a scheduled record
	// goes straight to Waiting without retrying 3 times.
	e.work(t, task.NeedsHuman, "no changes in working tree")
	e.tick(t)
	rec2, _, _ = e.table.Get(day4ID)
	if rec2.State != store.Waiting || rec2.Attempts != 1 {
		t.Fatalf("NeedsHuman on scheduled prompt = %+v; want waiting after 1 attempt", rec2)
	}
	// Revisiting a waiting scheduled record on a later pass keeps it in Waiting until retried.
	e.tick(t)
	rec2, _, _ = e.table.Get(day4ID)
	if rec2.State != store.Waiting {
		t.Fatalf("revisited waiting scheduled record = %+v; want waiting", rec2)
	}
	if err := e.o.Retry(day4ID); err != nil {
		t.Fatalf("Retry(%s) = %v", day4ID, err)
	}
}

func TestWeeklyAndOnceSchedulesAndRunSchedule(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.src.tickets = nil

	// Wednesday 2026-10-14 08:00 local time.
	clock := time.Date(2026, 10, 14, 8, 0, 0, 0, time.Local)
	e.o.Now = func() time.Time { return clock }
	e.q.Now = e.o.Now

	schedules := []Schedule{
		{
			ID:      "weekly-pr",
			Repo:    "kodalitywasm",
			Title:   "Weekly dependency check",
			Prompt:  "Update minor dependencies.",
			Cadence: CadenceWeekly,
			Day:     "wed",
			At:      "09:00",
			PR:      true,
		},
		{
			ID:      "once-shot",
			Repo:    "kodalitywasm",
			Title:   "One-time cleanup",
			Prompt:  "Remove deprecated aliases.",
			Cadence: CadenceOnce,
			PR:      true,
		},
	}
	disabled := map[string]bool{}
	e.o.Schedules = func() ([]Schedule, error) {
		out := make([]Schedule, len(schedules))
		copy(out, schedules)
		return out, nil
	}
	e.o.DisableSchedule = func(id string) error {
		disabled[id] = true
		for i := range schedules {
			if schedules[i].ID == id {
				schedules[i].Off = true
			}
		}
		return nil
	}

	// At 08:00 Wednesday, weekly-pr is not due yet (09:00), but once-shot runs immediately
	// and disables itself!
	e.tick(t)
	if !disabled["once-shot"] {
		t.Fatal("once-shot was not disabled after being queued")
	}
	if _, ok, _ := e.table.Get("SCHED-once-shot-1"); !ok {
		t.Fatal("SCHED-once-shot-1 was not created")
	}
	if _, ok, _ := e.table.Get("SCHED-weekly-pr-20261014"); ok {
		t.Fatal("weekly-pr triggered before 09:00 on Wednesday")
	}

	// At 09:30 Wednesday, weekly-pr triggers and opens a normal PR when finished.
	clock = time.Date(2026, 10, 14, 9, 30, 0, 0, time.Local)
	e.tick(t)
	wRec, ok, _ := e.table.Get("SCHED-weekly-pr-20261014")
	if !ok || wRec.State != store.Queued || wRec.NoPR {
		t.Fatalf("weekly-pr record = %+v, ok=%v", wRec, ok)
	}

	// RunSchedule on weekly-pr while it is active is refused, and unknown ID is refused.
	if _, err := e.o.RunSchedule(ctx, "weekly-pr"); err == nil || !strings.Contains(err.Error(), "already has SCHED-weekly-pr-20261014 running") {
		t.Fatalf("RunSchedule while active = %v; want refusal", err)
	}
	if _, err := e.o.RunSchedule(ctx, "missing"); err == nil || !strings.Contains(err.Error(), "no schedule missing") {
		t.Fatalf("RunSchedule(missing) = %v; want no schedule error", err)
	}
	if _, err := (&Orchestrator{}).RunSchedule(ctx, "any"); err == nil {
		t.Fatal("RunSchedule with nil Schedules succeeded")
	}
	rootDir := t.TempDir()
	repoDir := filepath.Join(rootDir, "repo")
	mustGitRepo(t, rootDir, "init", "-q", "-b", "agy/sched-once-shot", repoDir)
	if err := os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("ok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	mustGitRepo(t, repoDir, "add", ".")
	mustGitRepo(t, repoDir, "commit", "-q", "-m", "init")
	if ok, err := e.o.branchExists(ctx, repoDir, "agy/sched-once-shot"); err != nil || !ok {
		t.Fatalf("branchExists(existing) = %v, %v", ok, err)
	}
	if ok, err := e.o.branchExists(ctx, repoDir, "agy/sched-missing"); err != nil || ok {
		t.Fatalf("branchExists(missing) = %v, %v", ok, err)
	}
	if _, err := e.o.branchExists(ctx, filepath.Join(t.TempDir(), "not-a-repo"), "agy/sched-once-shot"); err == nil {
		t.Fatal("branchExists(invalid remote) succeeded")
	}
	e.o.BranchExists = func(_ context.Context, _, branch string) (bool, error) {
		return branch == "agy/sched-once-shot", nil
	}
	if ok, err := e.o.branchExists(ctx, "", "agy/sched-once-shot"); err != nil || !ok {
		t.Fatalf("BranchExists callback = %v, %v", ok, err)
	}

	// Complete once-shot-1 and weekly-pr so we can trigger once-shot again via RunSchedule ("Run now").
	for range 2 {
		e.work(t, task.ReadyForPR, "ok")
	}
	e.gh.state = flow.PRMerged
	e.tick(t) // publishes both
	e.tick(t) // sees PR #7 merged

	// Trigger once-shot manually via RunSchedule -> creates SCHED-once-shot-2 and disables once-shot if it was re-enabled.
	schedules[1].Off = false
	manual, err := e.o.RunSchedule(ctx, "once-shot")
	if err != nil || manual.ID != "SCHED-once-shot-2" || manual.State != store.Queued || !schedules[1].Off {
		t.Fatalf("RunSchedule(once-shot) = %+v, %v, off=%v", manual, err, schedules[1].Off)
	}
	// Ensure ticketless scheduled records don't error in link or comment helpers.
	if IsSchedule(manual) != true || ScheduleID(manual) != "once-shot" {
		t.Fatalf("IsSchedule/ScheduleID = %v, %q", IsSchedule(manual), ScheduleID(manual))
	}
	if IsSchedule(store.Record{Ticket: tickets.Ticket{Source: "jira"}}) || ScheduleID(store.Record{Source: "jira"}) != "" {
		t.Fatal("non-schedule misidentified as schedule")
	}
	if err := e.o.link(ctx, &manual, nil); err != nil {
		t.Fatalf("link on scheduled record = %v", err)
	}
	e.o.Schedules = func() ([]Schedule, error) { return nil, nil }
	if err := e.o.intakeSchedules(); err != nil {
		t.Fatalf("empty intakeSchedules = %v", err)
	}
	e.o.Schedules = func() ([]Schedule, error) { return nil, errors.New("broken config") }
	if err := e.o.intakeSchedules(); err == nil {
		t.Fatal("intakeSchedules with broken Schedules() succeeded")
	}
	if _, err := e.o.RunSchedule(ctx, "once-shot"); err == nil {
		t.Fatal("RunSchedule with broken Schedules() succeeded")
	}
}

func TestIntervalSchedulesWindowBoundariesAndAntiStacking(t *testing.T) {
	t.Parallel()

	// Table-test wall-clock bucket boundaries for 1h, 3h, 6h, and 12h cadences.
	const maxID = "a2345678901234567890123456789012"
	if len(maxID) != 32 || !ValidScheduleID(maxID) {
		t.Fatalf("maxID %q len=%d valid=%v", maxID, len(maxID), ValidScheduleID(maxID))
	}
	day := func(hour, minute int) time.Time {
		return time.Date(2026, 10, 13, hour, minute, 0, 0, time.Local)
	}
	for _, tc := range []struct {
		cadence string
		at      time.Time
		want    string
	}{
		{Cadence1h, day(0, 0), "SCHED-" + maxID + "-20261013-00"},
		{Cadence1h, day(0, 59), "SCHED-" + maxID + "-20261013-00"},
		{Cadence1h, day(1, 0), "SCHED-" + maxID + "-20261013-01"},
		{Cadence1h, day(14, 35), "SCHED-" + maxID + "-20261013-14"},
		{Cadence1h, day(23, 59), "SCHED-" + maxID + "-20261013-23"},

		{Cadence3h, day(0, 0), "SCHED-" + maxID + "-20261013-00"},
		{Cadence3h, day(2, 59), "SCHED-" + maxID + "-20261013-00"},
		{Cadence3h, day(3, 0), "SCHED-" + maxID + "-20261013-03"},
		{Cadence3h, day(5, 59), "SCHED-" + maxID + "-20261013-03"},
		{Cadence3h, day(6, 0), "SCHED-" + maxID + "-20261013-06"},
		{Cadence3h, day(14, 35), "SCHED-" + maxID + "-20261013-12"},
		{Cadence3h, day(21, 0), "SCHED-" + maxID + "-20261013-21"},
		{Cadence3h, day(23, 59), "SCHED-" + maxID + "-20261013-21"},

		{Cadence6h, day(0, 0), "SCHED-" + maxID + "-20261013-00"},
		{Cadence6h, day(5, 59), "SCHED-" + maxID + "-20261013-00"},
		{Cadence6h, day(6, 0), "SCHED-" + maxID + "-20261013-06"},
		{Cadence6h, day(11, 59), "SCHED-" + maxID + "-20261013-06"},
		{Cadence6h, day(12, 0), "SCHED-" + maxID + "-20261013-12"},
		{Cadence6h, day(14, 35), "SCHED-" + maxID + "-20261013-12"},
		{Cadence6h, day(18, 0), "SCHED-" + maxID + "-20261013-18"},
		{Cadence6h, day(23, 59), "SCHED-" + maxID + "-20261013-18"},

		{Cadence12h, day(0, 0), "SCHED-" + maxID + "-20261013-00"},
		{Cadence12h, day(11, 59), "SCHED-" + maxID + "-20261013-00"},
		{Cadence12h, day(12, 0), "SCHED-" + maxID + "-20261013-12"},
		{Cadence12h, day(14, 35), "SCHED-" + maxID + "-20261013-12"},
		{Cadence12h, day(23, 59), "SCHED-" + maxID + "-20261013-12"},
	} {
		slot, due := (Schedule{ID: maxID, Cadence: tc.cadence}).slotID(tc.at)
		if !due || slot != tc.want {
			t.Errorf("slotID(%s, %v) = %q, %v; want %q, true", tc.cadence, tc.at, slot, due, tc.want)
		}
		if !store.ValidID(slot) || !task.ValidID(slot) {
			t.Errorf("slot %q failed ValidID (len=%d)", slot, len(slot))
		}
	}

	// End-to-end Orchestrator.Tick behavior for a 3h branch-only schedule.
	e := newEnv(t)
	e.src.tickets = nil

	clock := time.Date(2026, 10, 13, 9, 15, 0, 0, time.Local)
	e.o.Now = func() time.Time { return clock }
	e.q.Now = e.o.Now

	sched := Schedule{
		ID:      "tidy-3h",
		Repo:    "kodalitywasm",
		Title:   "Periodic tidy",
		Prompt:  "Run a quick cleanup pass.",
		Cadence: Cadence3h,
		PR:      false,
	}
	var branchOnRemote bool
	disableCalls := 0
	e.o.Repos = func(name string) (repoconfig.Config, error) {
		return repoconfig.Config{Name: name, CloneURL: "https://github.com/o/r.git", BaseBranch: "main", Budget: task.Budget{MaxTokens: 750_000}}, nil
	}
	e.o.BranchExists = func(_ context.Context, _, branch string) (bool, error) {
		return branchOnRemote && branch == "agy/sched-tidy-3h", nil
	}
	e.o.Schedules = func() ([]Schedule, error) { return []Schedule{sched}, nil }
	e.o.DisableSchedule = func(string) error {
		disableCalls++
		return nil
	}

	// 09:15 triggers [09:00, 12:00) window and does not disable the schedule.
	e.tick(t)
	if disableCalls != 0 {
		t.Fatalf("DisableSchedule called %d times for 3h schedule", disableCalls)
	}
	const win1 = "SCHED-tidy-3h-20261013-09"
	rec1, ok, err := e.table.Get(win1)
	if err != nil || !ok || rec1.State != store.Queued {
		t.Fatalf("window 1 record = %+v, ok=%v, err=%v", rec1, ok, err)
	}

	// Re-ticking at 09:45 while active in the same window must not stack.
	clock = time.Date(2026, 10, 13, 9, 45, 0, 0, time.Local)
	e.tick(t)
	if recs, _ := e.table.List(); len(recs) != 1 {
		t.Fatalf("same-window active tick stacked records: %+v", recs)
	}

	// Complete win1 and re-tick at 11:59 (still inside [09:00, 12:00)) -> must not spawn again.
	e.work(t, task.ReadyForPR, "tidied")
	e.gh.unreviewed = "CodeRabbit CLI review is off for this repo"
	e.tick(t)
	e.gh.unreviewed = ""
	branchOnRemote = true
	rec1, _, _ = e.table.Get(win1)
	if rec1.State != store.Merged {
		t.Fatalf("win1 after publish = %+v; want merged", rec1)
	}
	clock = time.Date(2026, 10, 13, 11, 59, 0, 0, time.Local)
	e.tick(t)
	if recs, _ := e.table.List(); len(recs) != 1 {
		t.Fatalf("same-window completed tick stacked records: %+v", recs)
	}

	// Advancing to 12:05 crosses into [12:00, 15:00) -> spawns SCHED-tidy-3h-20261013-12.
	clock = time.Date(2026, 10, 13, 12, 5, 0, 0, time.Local)
	e.tick(t)
	const win2 = "SCHED-tidy-3h-20261013-12"
	rec2, ok, _ := e.table.Get(win2)
	if !ok || rec2.State != store.Queued || rec2.Task.BaseRef != "agy/sched-tidy-3h" {
		t.Fatalf("window 2 record = %+v, ok=%v", rec2, ok)
	}

	// While win2 is still active, advancing across multiple windows to 19:00 must not spawn a new record.
	clock = time.Date(2026, 10, 13, 19, 0, 0, 0, time.Local)
	e.tick(t)
	if recs, _ := e.table.List(); len(recs) != 2 {
		t.Fatalf("active run failed to block later window: %+v", recs)
	}

	// Complete win2, then simulate waking after 2 days at 2026-10-15 16:20 -> spawns only current window -15.
	e.work(t, task.ReadyForPR, "tidied again")
	e.gh.unreviewed = "CodeRabbit CLI review is off for this repo"
	e.tick(t)
	e.gh.unreviewed = ""
	clock = time.Date(2026, 10, 15, 16, 20, 0, 0, time.Local)
	e.tick(t)
	recs, _ := e.table.List()
	if len(recs) != 3 {
		t.Fatalf("expected 3 records after wake (no backfill), got %d: %+v", len(recs), recs)
	}
	const win3 = "SCHED-tidy-3h-20261015-15"
	if rec3, ok, _ := e.table.Get(win3); !ok || rec3.State != store.Queued {
		t.Fatalf("wake record = %+v, ok=%v; want %s queued", rec3, ok, win3)
	}
}
