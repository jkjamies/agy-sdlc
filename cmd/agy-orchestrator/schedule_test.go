package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/page"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/platform/proc"
)

func TestScheduleCLIAndSetupFlow(t *testing.T) {
	e, s := setupEnv(t, "")
	initCmd := exec.CommandContext(context.Background(), "git", "init", "-q", "--bare", filepath.Join(filepath.Dir(e.orchPath), "missing.git"))
	initCmd.Env = proc.CleanEnv("GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0", "GIT_ALLOW_PROTOCOL=file")
	if out, err := initCmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	flags := []string{
		"--orchestrator", e.orchPath,
		"--app", e.appPath,
		"--state", e.stateRoot,
		"--outputs", e.outputs,
		"--queue", e.queueDir,
	}

	// Empty list at start.
	if code, err := scheduleCmd(append([]string{"list"}, flags...)); code != 0 || err != nil {
		t.Fatalf("schedule list = %d, %v", code, err)
	}

	// Add a daily branch-only schedule from a prompt file via CLI.
	promptFile := filepath.Join(t.TempDir(), "prompt.txt")
	if err := os.WriteFile(promptFile, []byte("Port the next Kotlin package to Go.\r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	setArgs := append([]string{
		"set",
		"--repo", "demo",
		"--title", "Migrate next Kotlin package to Go",
		"--prompt-file", promptFile,
		"--cadence", "daily",
		"--at", "09:00",
		"--pr=false",
	}, flags...)
	if code, err := scheduleCmd(setArgs); code != 0 || err != nil {
		t.Fatalf("schedule set = %d, %v", code, err)
	}

	// Verify SetupState reflects the schedule and derived slug ID.
	st := s.State()
	if len(st.Schedules) != 1 {
		t.Fatalf("Schedules = %+v", st.Schedules)
	}
	sc := st.Schedules[0]
	const id = "migrate-next-kotlin-package"
	if sc.ID != id || sc.Repo != "demo" || sc.PR || sc.Branch != "agy/sched-"+id || sc.Off || sc.When != "daily at 09:00" {
		t.Fatalf("ScheduleState = %+v", sc)
	}

	// Pause and re-enable via CLI, and list when off and on.
	if code, err := scheduleCmd(append([]string{"off", id}, flags...)); code != 0 || err != nil {
		t.Fatalf("schedule off = %d, %v", code, err)
	}
	if !s.State().Schedules[0].Off {
		t.Fatal("schedule off did not set Off=true")
	}
	if code, err := scheduleCmd(append([]string{"list"}, flags...)); code != 0 || err != nil {
		t.Fatalf("schedule list (off) = %d, %v", code, err)
	}
	if code, err := scheduleCmd(append([]string{"on", id}, flags...)); code != 0 || err != nil {
		t.Fatalf("schedule on = %d, %v", code, err)
	}
	if s.State().Schedules[0].Off {
		t.Fatal("schedule on did not set Off=false")
	}
	// Update existing schedule in place via CLI (--id).
	updateArgs := append([]string{
		"set",
		"--id", id,
		"--repo", "demo",
		"--title", "Migrate next Kotlin package to Go",
		"--prompt", "Updated prompt.",
		"--cadence", "daily",
		"--at", "09:30",
		"--pr=false",
	}, flags...)
	if code, err := scheduleCmd(updateArgs); code != 0 || err != nil {
		t.Fatalf("schedule set update = %d, %v", code, err)
	}

	// Run now via CLI (when serve is stopped) queues SCHED-<id>-1.
	if code, err := scheduleCmd(append([]string{"run", id}, flags...)); code != 0 || err != nil {
		t.Fatalf("schedule run = %d, %v", code, err)
	}
	dirs, err := e.dirs()
	if err != nil {
		t.Fatal(err)
	}
	rec, ok, err := store.Dir{Root: filepath.Join(dirs.Own, "table")}.Get("SCHED-" + id + "-1")
	if err != nil || !ok || rec.State != store.Queued || !rec.NoPR {
		t.Fatalf("queued record = %+v, ok=%v, err=%v", rec, ok, err)
	}

	// Running again while SCHED-<id>-1 is still active must fail (anti-stacking).
	if code, err := scheduleCmd(append([]string{"run", id}, flags...)); code == 0 || err == nil || !strings.Contains(err.Error(), "already has") {
		t.Fatalf("second schedule run while active = %d, %v", code, err)
	}

	// Setup page handlers: add a weekly PR schedule, toggle off, run now, and remove.
	said, err := s.ScheduleSet(page.ScheduleForm{
		ID:      "weekly-audit",
		Repo:    "other",
		Title:   "Weekly dependency audit",
		Prompt:  "Check dependencies and open a PR.",
		Cadence: "weekly",
		Day:     "mon",
		At:      "10:30",
		PR:      true,
	})
	if err != nil || !strings.Contains(said, "weekly-audit") {
		t.Fatalf("s.ScheduleSet = %q, %v", said, err)
	}
	if code, err := scheduleCmd(append([]string{"list"}, flags...)); code != 0 || err != nil {
		t.Fatalf("schedule list (2 schedules) = %d, %v", code, err)
	}
	onceForm := page.ScheduleForm{
		ID:      "once-task",
		Repo:    "demo",
		Title:   "One-time cleanup",
		Prompt:  "Clean up old helpers.",
		Cadence: "once",
		Day:     "mon",
		At:      "10:00",
		PR:      true,
	}
	if _, err := s.ScheduleSet(onceForm); err != nil {
		t.Fatalf("s.ScheduleSet(once) = %v", err)
	}
	if err := e.disableSchedule("once-task"); err != nil {
		t.Fatalf("e.disableSchedule = %v", err)
	}
	if _, err := s.ScheduleRemove("once-task"); err != nil {
		t.Fatalf("s.ScheduleRemove(once-task) = %v", err)
	}
	if _, err := s.ScheduleOn("weekly-audit", false); err != nil {
		t.Fatalf("s.ScheduleOn = %v", err)
	}
	if said, err := s.ScheduleRun(context.Background(), "weekly-audit"); err != nil || !strings.Contains(said, "SCHED-weekly-audit-1") {
		t.Fatalf("s.ScheduleRun = %q, %v", said, err)
	}
	if _, err := s.ScheduleRemove("weekly-audit"); err != nil {
		t.Fatalf("s.ScheduleRemove = %v", err)
	}
	// Verify CLI and Setup page handling for 1h, 3h, 6h, and 12h cadences.
	hourlyArgs := append([]string{
		"set",
		"--id", "six-hour-scan",
		"--repo", "demo",
		"--title", "Six hour scan",
		"--prompt", "Scan repository every 6 hours.",
		"--cadence", "6h",
	}, flags...)
	if code, err := scheduleCmd(hourlyArgs); code != 0 || err != nil {
		t.Fatalf("schedule set 6h = %d, %v", code, err)
	}
	var found6h *page.ScheduleState
	for _, sc := range s.State().Schedules {
		if sc.ID == "six-hour-scan" {
			found6h = &sc
			break
		}
	}
	if found6h == nil || found6h.Cadence != "6h" || found6h.When != "every 6 hours" || found6h.Day != "" || found6h.At != "" {
		t.Fatalf("six-hour-scan state = %+v", found6h)
	}
	if _, err := s.ScheduleRemove("six-hour-scan"); err != nil {
		t.Fatalf("s.ScheduleRemove(six-hour-scan) = %v", err)
	}
	for _, tc := range []struct {
		cadence string
		want    string
	}{
		{"1h", "every hour"},
		{"3h", "every 3 hours"},
		{"6h", "every 6 hours"},
		{"12h", "every 12 hours"},
	} {
		sid := "sched-" + tc.cadence
		said, err := s.ScheduleSet(page.ScheduleForm{
			ID:      sid,
			Repo:    "demo",
			Title:   "Periodic " + tc.cadence,
			Prompt:  "Check repo.",
			Cadence: tc.cadence,
			Day:     "mon",
			At:      "09:00",
			PR:      true,
		})
		if err != nil || !strings.Contains(said, tc.want) {
			t.Fatalf("s.ScheduleSet(%s) = %q, %v", tc.cadence, said, err)
		}
		var saved *page.ScheduleState
		for _, sc := range s.State().Schedules {
			if sc.ID == sid {
				saved = &sc
				break
			}
		}
		if saved == nil || saved.Cadence != tc.cadence || saved.When != tc.want || saved.Day != "" || saved.At != "" {
			t.Fatalf("saved %s state = %+v", tc.cadence, saved)
		}
		if _, err := s.ScheduleRemove(sid); err != nil {
			t.Fatalf("s.ScheduleRemove(%s) = %v", sid, err)
		}
	}

	if code, err := scheduleCmd(append([]string{"remove", id}, flags...)); code != 0 || err != nil {
		t.Fatalf("schedule remove = %d, %v", code, err)
	}
	if len(s.State().Schedules) != 0 {
		t.Fatalf("expected 0 schedules after remove, got %+v", s.State().Schedules)
	}

	// Verify CLI error paths.
	for _, badArgs := range [][]string{
		nil,
		{"unknown"},
		append([]string{"list", "extra"}, flags...),
		append([]string{"set", "--prompt", "a", "--prompt-file", promptFile}, flags...),
		append([]string{"set", "--repo", "bad/repo", "--title", "t", "--prompt", "p"}, flags...),
		append([]string{"set", "--repo", "missing", "--title", "t", "--prompt", "p"}, flags...),
		append([]string{"set", "--repo", "demo", "--title", "t", "--prompt", "p", "--cadence", "2h"}, flags...),
		append([]string{"set", "--repo", "demo", "--title", "t", "--prompt", "p", "--cadence", "6h", "--at", "09:00"}, flags...),
		append([]string{"on"}, flags...),
		append([]string{"on", "Bad_ID"}, flags...),
		append([]string{"on", "missing"}, flags...),
		append([]string{"remove"}, flags...),
		append([]string{"remove", "Bad_ID"}, flags...),
		append([]string{"remove", "missing"}, flags...),
		append([]string{"run"}, flags...),
		append([]string{"run", "Bad_ID"}, flags...),
	} {
		if code, err := scheduleCmd(badArgs); code == 0 || err == nil {
			t.Errorf("scheduleCmd(%v) = %d, %v; want error", badArgs, code, err)
		}
	}
}
