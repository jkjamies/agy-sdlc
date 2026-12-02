package usage

import (
	"fmt"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

var now = time.Date(2026, 10, 16, 12, 0, 0, 0, time.UTC)

// run is a run that finished days ago, on model, using tokens in and out.
func run(days int, model string, in, out int64) store.Run {
	return store.Run{FinishedAt: now.AddDate(0, 0, -days), Model: task.Model{ID: model}, Rounds: 2, ReviewStats: task.ReviewStats{CLIReviews: 1},
		Usage: task.Usage{Input: in, Output: out, Thinking: out / 2, CacheRead: 10 * in}, AgentSeconds: 60, CheckSeconds: 30, ReviewSeconds: 15}
}

// record keeps runs, and a total of more than it keeps.
func record(repo string, runs ...store.Run) store.Record {
	rec := store.Record{Ticket: tickets.Ticket{Repo: repo}}
	for _, r := range runs {
		rec.AddRun(r)
	}
	return rec
}

func TestUsageIsSummedByWindowModelAndRepoAndAllTime(t *testing.T) {
	kw := record("kodalitywasm", run(1, "gemini-3.8-flash-high", 100, 10), run(10, "gemini-4-argon", 1000, 100), run(40, "gemini-4-argon", 5, 5))
	web := record("web", run(2, "gemini-4-argon", 300, 30), run(0, "", 1, 1))
	// A run whose result says it finished later than now counts for no
	// window.
	web.AddRun(store.Run{FinishedAt: now.Add(time.Hour), Usage: task.Usage{Input: 7}})
	s := Of([]store.Record{kw, web}, now)
	if len(s.Windows) != 2 || s.Windows[0].Days != 7 || s.Windows[1].Days != 30 {
		t.Fatalf("windows = %+v", s.Windows)
	}
	week, month := s.Windows[0], s.Windows[1]
	if week.All.Runs != 3 || week.All.Tokens() != 100+10+300+30+1+1 || week.All.Rounds != 6 || week.All.ReviewStats.CLIReviews != 3 || week.All.AgentSeconds != 180 {
		t.Errorf("the week = %+v", week.All)
	}
	if month.All.Runs != 4 || month.All.Tokens() != 1100+442 {
		t.Errorf("the month = %+v", month.All)
	}
	// By model, the most tokens first, a run with no model named apart.
	if m := month.ByModel; len(m) != 3 || m[0].Key != "gemini-4-argon" || m[0].Runs != 2 || m[0].Tokens() != 1430 || m[2].Key != unnamed {
		t.Errorf("the month by model = %+v", m)
	}
	if r := week.ByRepo; len(r) != 2 || r[0].Key != "web" || r[1].Key != "kodalitywasm" {
		t.Errorf("the week by repo = %+v", r)
	}
	// All time is every run counted, the one past the windows and the one
	// from the future too, from the records' totals.
	// kodalitywasm's 110+1100+10, and web's 330+2+7.
	if a := s.AllTime; a.Runs != 6 || a.Tokens() != 1220+339 || a.Usage.CacheRead != 10*(1105+301) || a.CheckSeconds != 150 {
		t.Errorf("all time = %+v", a)
	}
	// AllTimeByModel and AllTimeByStage include runs past the 30d window and future runs.
	if m := s.AllTimeByModel; len(m) != 3 || m[0].Key != "gemini-4-argon" || m[0].Runs != 3 || m[0].Tokens() != 1440 || m[1].Key != "gemini-3.8-flash-high" || m[2].Key != unnamed || m[2].Runs != 2 || m[2].Tokens() != 9 {
		t.Errorf("all time by model = %+v", m)
	}
	if st := s.AllTimeByStage; len(st) != 1 || st[0].Key != store.StageRun || st[0].Runs != 6 || st[0].Tokens() != 1559 {
		t.Errorf("all time by stage = %+v", st)
	}
}

func TestAllTimeOutlivesTheRunsARecordKeeps(t *testing.T) {
	var rec store.Record
	for range store.MaxRuns + 5 {
		rec.AddRun(run(0, "m", 1, 1))
	}
	s := Of([]store.Record{rec}, now)
	if len(rec.Runs) != store.MaxRuns || s.AllTime.Runs != store.MaxRuns+5 || s.Windows[0].All.Runs != store.MaxRuns {
		t.Fatalf("kept %d runs; all time %d, the week %d", len(rec.Runs), s.AllTime.Runs, s.Windows[0].All.Runs)
	}
	if len(s.AllTimeByModel) != 1 || s.AllTimeByModel[0].Key != "m" || s.AllTimeByModel[0].Runs != store.MaxRuns+5 {
		t.Fatalf("AllTimeByModel after eviction = %+v; want m with %d runs", s.AllTimeByModel, store.MaxRuns+5)
	}
	if len(s.AllTimeByStage) != 1 || s.AllTimeByStage[0].Key != store.StageRun || s.AllTimeByStage[0].Runs != store.MaxRuns+5 {
		t.Fatalf("AllTimeByStage after eviction = %+v; want run with %d runs", s.AllTimeByStage, store.MaxRuns+5)
	}
	if empty := Of(nil, now); empty.AllTime.Runs != 0 || len(empty.Windows[0].ByModel) != 0 || len(empty.AllTimeByModel) != 0 || len(empty.AllTimeByStage) != 0 {
		t.Fatalf("Of(nil) = %+v", empty)
	}
}

func TestUsageIncludesStageBreakdownAllTimeByRepoAndDeduplicatedPRs(t *testing.T) {
	mkStage := func(days int, stage, model string, in, out int64) store.Run {
		r := run(days, model, in, out)
		r.Stage = stage
		r.Rounds = 1
		r.ReviewStats = task.ReviewStats{}
		r.CheckSeconds = 0
		r.ReviewSeconds = 0
		return r
	}

	// Dropped PR #10 and re-adopted in another record (different repo casing): counted once as merged.
	rec1 := store.Record{
		ID: "KW-1", State: store.Dropped, PR: 10,
		Ticket:  tickets.Ticket{Key: "KW-1", Repo: "KodalityWasm"},
		Created: now.AddDate(0, 0, -25), Updated: now.AddDate(0, 0, -20),
		History: []store.Event{
			{At: now.AddDate(0, 0, -24), To: store.Waiting, Why: "missing repo"},
			{At: now.AddDate(0, 0, -20), To: store.Published, Why: "opened PR"},
			{At: now.AddDate(0, 0, -18), To: store.Dropped, Why: "dropped"},
		},
	}
	rec1.AddRun(mkStage(20, "route", "m-fast", 100, 10))
	rec1.AddRun(mkStage(20, "triage", "m-fast", 200, 20))
	rec1.AddRun(mkStage(20, "plan", "m-strong", 400, 40))
	rec1.AddRun(store.Run{TaskID: "KW-1-1", Stage: "run", FinishedAt: now.AddDate(0, 0, -20), Model: task.Model{ID: "m-strong"}, Rounds: 1, Usage: task.Usage{Input: 1000, Output: 100}})

	rec2 := store.Record{
		ID: "PR-10", State: store.Merged, PR: 10,
		Ticket:  tickets.Ticket{Key: "PR-10", Repo: "kodalitywasm"},
		Created: now.AddDate(0, 0, -3), Updated: now.AddDate(0, 0, -1),
		History: []store.Event{
			{At: now.AddDate(0, 0, -3), To: store.Fixing, Why: "adopted"},
			{At: now.AddDate(0, 0, -1), To: store.Merged, Why: "merged"},
		},
	}
	rec2.AddRun(store.Run{TaskID: "kw-pr10-r1", Stage: "fix", FinishedAt: now.AddDate(0, 0, -2), Model: task.Model{ID: "m-strong"}, Rounds: 1, Usage: task.Usage{Input: 800, Output: 80}})

	// Open PR #11 on web, opened 2d ago.
	rec3 := store.Record{
		ID: "WEB-1", State: store.Published, PR: 11,
		Ticket:  tickets.Ticket{Key: "WEB-1", Repo: "web"},
		Created: now.AddDate(0, 0, -2), Updated: now.AddDate(0, 0, -2),
		History: []store.Event{{At: now.AddDate(0, 0, -2), To: store.Published, Why: "opened"}},
	}
	rec3.AddRun(mkStage(40, "plan", "m-strong", 50, 5))

	// Closed PR #12 on web (closed 10d ago, opened 15d ago), plus a NoPR branch-only schedule record.
	rec4 := store.Record{
		ID: "WEB-2", State: store.Closed, PR: 12,
		Ticket:  tickets.Ticket{Key: "WEB-2", Repo: "web"},
		Created: now.AddDate(0, 0, -15), Updated: now.AddDate(0, 0, -10),
		History: []store.Event{{At: now.AddDate(0, 0, -15), To: store.Published, Why: "opened"}},
	}
	noPR := store.Record{
		ID: "SCHED-1", State: store.Merged, NoPR: true, PR: 0,
		Ticket:  tickets.Ticket{Key: "SCHED-1", Repo: "web"},
		Updated: now.AddDate(0, 0, -1),
	}

	s := Of([]store.Record{rec1, rec2, rec3, rec4, noPR}, now)
	week, month := s.Windows[0], s.Windows[1]

	// 7d window has only rec2's fix run; 30d adds route, triage, plan, run.
	if len(week.ByStage) != 1 || week.ByStage[0].Key != "fix" || week.ByStage[0].Tokens() != 880 {
		t.Fatalf("week ByStage = %+v", week.ByStage)
	}
	if len(month.ByStage) != 5 {
		t.Fatalf("month ByStage = %+v, want 5 stages", month.ByStage)
	}
	stageMap := map[string]int64{}
	for _, st := range month.ByStage {
		stageMap[st.Key] = st.Tokens()
	}
	if stageMap["route"] != 110 || stageMap["triage"] != 220 || stageMap["plan"] != 440 || stageMap["run"] != 1100 || stageMap["fix"] != 880 {
		t.Fatalf("month stage tokens = %+v", stageMap)
	}

	// AllTimeByRepo, AllTimeByModel, and AllTimeByStage include runs older than 30d (rec3's 40d-old 55 tokens).
	if len(s.AllTimeByRepo) != 3 {
		t.Fatalf("AllTimeByRepo = %+v, want 3 repos", s.AllTimeByRepo)
	}
	if len(s.AllTimeByModel) != 2 || s.AllTimeByModel[0].Key != "m-strong" || s.AllTimeByModel[0].Tokens() != 2475 || s.AllTimeByModel[1].Key != "m-fast" || s.AllTimeByModel[1].Tokens() != 330 {
		t.Fatalf("AllTimeByModel = %+v", s.AllTimeByModel)
	}
	allStages := map[string]int64{}
	for _, st := range s.AllTimeByStage {
		allStages[st.Key] = st.Tokens()
	}
	if allStages["plan"] != 495 || allStages["run"] != 1100 || allStages["fix"] != 880 || allStages["triage"] != 220 || allStages["route"] != 110 {
		t.Fatalf("AllTimeByStage tokens = %+v", allStages)
	}

	// Deduplicated PR counts: #10 merged (deduped across rec1+rec2), #11 open, #12 closed; noPR ignored.
	if s.PR.Total != 3 || s.PR.Merged != 1 || s.PR.Open != 1 || s.PR.Closed != 1 {
		t.Fatalf("AllTime PR = %+v", s.PR)
	}
	if len(s.PR.ByRepo) != 2 {
		t.Fatalf("PR.ByRepo = %+v", s.PR.ByRepo)
	}
	// Week: PR #10 was opened 20d ago (outside 7d) and merged 1d ago (inside 7d); PR #11 opened 2d ago.
	if week.PR.Opened != 1 || week.PR.Merged != 1 {
		t.Fatalf("week PR activity = %+v, want Opened=1 Merged=1", week.PR)
	}
	// Month: PR #10 (20d), #11 (2d), #12 (15d) all opened inside 30d; only #10 merged inside 30d.
	if month.PR.Opened != 3 || month.PR.Merged != 1 {
		t.Fatalf("month PR activity = %+v, want Opened=3 Merged=1", month.PR)
	}
}

func TestUsagePRFallbacksOrderingAndUnroutedRepo(t *testing.T) {
	now := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	records := []store.Record{
		// Empty Repo falls back to "unrouted" for both runs and PR collection, and same PR number in distinct repos stays separate.
		{
			ID:      "U-1",
			State:   store.Published,
			PR:      20,
			PRURL:   "https://github.com/org/alpha/pull/20",
			Created: now.Add(-10 * 24 * time.Hour),
			Updated: now.Add(-2 * 24 * time.Hour),
			Total:   store.Total{Runs: 1, Usage: task.Usage{Input: 100}},
			Runs: []store.Run{
				{Stage: "route", FinishedAt: now.Add(-2 * time.Hour), Usage: task.Usage{Input: 100}},
			},
		},
		{
			ID:      "U-2",
			Ticket:  tickets.Ticket{Repo: "alpha"},
			State:   store.Published,
			PR:      20,
			PRURL:   "https://github.com/org/alpha/pull/20",
			Created: now.Add(-12 * 24 * time.Hour),
			Updated: now.Add(-1 * 24 * time.Hour),
			History: []store.Event{
				{At: now.Add(-4 * 24 * time.Hour), To: store.Waiting},
			},
		},
		// Second duplicate PR with earlier Published/Merged timestamps triggers earlierTime(a, b) taking b.
		{
			ID:     "B-1",
			Ticket: tickets.Ticket{Repo: "beta"},
			State:  store.Merged,
			PR:     21,
			PRURL:  "https://github.com/org/beta/pull/21",
			History: []store.Event{
				{At: now.Add(-2 * 24 * time.Hour), To: store.Published},
				{At: now.Add(-1 * 24 * time.Hour), To: store.Merged},
			},
		},
		{
			ID:      "B-2",
			Ticket:  tickets.Ticket{Repo: "beta"},
			State:   store.Merged,
			PR:      21,
			PRURL:   "https://github.com/org/beta/pull/21",
			Updated: now.Add(-3 * 24 * time.Hour),
			History: []store.Event{
				{At: now.Add(-5 * 24 * time.Hour), To: store.Fixing},
			},
		},
		// Created and Updated fallbacks when History has no Published/Waiting/Fixing, plus Merged fallback to Updated.
		{
			ID:      "F-1",
			Ticket:  tickets.Ticket{Repo: "fallbacks"},
			State:   store.Published,
			PR:      41,
			Created: now.Add(-3 * 24 * time.Hour),
			Updated: now.Add(-2 * 24 * time.Hour),
			History: []store.Event{{At: now.Add(-4 * 24 * time.Hour), To: store.Triaged}},
		},
		{
			ID:      "F-2",
			Ticket:  tickets.Ticket{Repo: "fallbacks"},
			State:   store.Merged,
			PR:      42,
			Updated: now.Add(-1 * 24 * time.Hour),
		},
		// Tie-breakers across summarizePRs and windowPRs:
		// repo-c (Total=2, Merged=2; Win Opened=1, Merged=2) sorts ahead of repo-a and repo-b
		// (both Total=2, Merged=1; Win Opened=2, Merged=1), which sort alphabetically.
		{
			ID:     "C-1",
			Ticket: tickets.Ticket{Repo: "repo-c"},
			State:  store.Merged,
			PR:     31,
			History: []store.Event{
				{At: now.Add(-20 * 24 * time.Hour), To: store.Published},
				{At: now.Add(-1 * 24 * time.Hour), To: store.Merged},
			},
		},
		{
			ID:     "C-2",
			Ticket: tickets.Ticket{Repo: "repo-c"},
			State:  store.Merged,
			PR:     32,
			History: []store.Event{
				{At: now.Add(-2 * 24 * time.Hour), To: store.Published},
				{At: now.Add(-1 * 24 * time.Hour), To: store.Merged},
			},
		},
		{
			ID:     "B-A1",
			Ticket: tickets.Ticket{Repo: "repo-b"},
			State:  store.Merged,
			PR:     11,
			History: []store.Event{
				{At: now.Add(-2 * 24 * time.Hour), To: store.Published},
				{At: now.Add(-1 * 24 * time.Hour), To: store.Merged},
			},
		},
		{
			ID:     "B-A2",
			Ticket: tickets.Ticket{Repo: "repo-b"},
			State:  store.Published,
			PR:     12,
			History: []store.Event{
				{At: now.Add(-2 * 24 * time.Hour), To: store.Published},
			},
		},
		{
			ID:     "A-1",
			Ticket: tickets.Ticket{Repo: "repo-a"},
			State:  store.Merged,
			PR:     1,
			History: []store.Event{
				{At: now.Add(-2 * 24 * time.Hour), To: store.Published},
				{At: now.Add(-1 * 24 * time.Hour), To: store.Merged},
			},
		},
		{
			ID:     "A-2",
			Ticket: tickets.Ticket{Repo: "repo-a"},
			State:  store.Published,
			PR:     2,
			History: []store.Event{
				{At: now.Add(-2 * 24 * time.Hour), To: store.Published},
			},
		},
	}

	s := Of(records, now)
	if len(s.AllTimeByRepo) == 0 || s.AllTimeByRepo[0].Key != "unrouted" {
		t.Fatalf("AllTimeByRepo = %+v, want unrouted repo row", s.AllTimeByRepo)
	}
	if len(s.PR.ByRepo) != 7 {
		t.Fatalf("PR.ByRepo = %+v, want 7 repos", s.PR.ByRepo)
	}
	wantAllOrder := []string{"repo-c", "fallbacks", "repo-a", "repo-b", "beta", "alpha", "unrouted"}
	for i, wantRepo := range wantAllOrder {
		if s.PR.ByRepo[i].Repo != wantRepo {
			t.Errorf("PR.ByRepo[%d] = %q, want %q (all=%+v)", i, s.PR.ByRepo[i].Repo, wantRepo, s.PR.ByRepo)
		}
	}
	week := s.Windows[0]
	if len(week.PRByRepo) != 6 {
		t.Fatalf("week.PRByRepo = %+v, want 6 active repos in 7d window", week.PRByRepo)
	}
	wantWinOrder := []string{"repo-c", "fallbacks", "repo-a", "repo-b", "beta", "alpha"}
	for i, wantRepo := range wantWinOrder {
		if week.PRByRepo[i].Repo != wantRepo {
			t.Errorf("week.PRByRepo[%d] = %q, want %q (all=%+v)", i, week.PRByRepo[i].Repo, wantRepo, week.PRByRepo)
		}
	}
}

func TestUsagePRPublishedBeatsEarlierFallbackAcrossRecords(t *testing.T) {
	now := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	records := []store.Record{
		// PR #50: an earlier fallback (-40d) must not override Published (-10d), and the earlier Published (-10d) beats -2d.
		{
			ID:      "G-1",
			Ticket:  tickets.Ticket{Repo: "gamma"},
			State:   store.Dropped,
			PR:      50,
			History: []store.Event{{At: now.Add(-40 * 24 * time.Hour), To: store.Fixing}},
		},
		{
			ID:      "G-2",
			Ticket:  tickets.Ticket{Repo: "gamma"},
			State:   store.Published,
			PR:      50,
			History: []store.Event{{At: now.Add(-2 * 24 * time.Hour), To: store.Published}},
		},
		{
			ID:      "G-3",
			Ticket:  tickets.Ticket{Repo: "gamma"},
			State:   store.Published,
			PR:      50,
			History: []store.Event{{At: now.Add(-10 * 24 * time.Hour), To: store.Published}},
		},
		// PR #52: Published (-2d inside 7d) beats earlier fallback (-20d outside 7d).
		{
			ID:      "G-6",
			Ticket:  tickets.Ticket{Repo: "gamma"},
			State:   store.Dropped,
			PR:      52,
			History: []store.Event{{At: now.Add(-20 * 24 * time.Hour), To: store.Fixing}},
		},
		{
			ID:      "G-7",
			Ticket:  tickets.Ticket{Repo: "gamma"},
			State:   store.Published,
			PR:      52,
			History: []store.Event{{At: now.Add(-2 * 24 * time.Hour), To: store.Published}},
		},
	}

	s := Of(records, now)
	if s.PR.Total != 2 || s.PR.Open != 2 {
		t.Fatalf("PR = %+v, want Total=2 Open=2", s.PR)
	}
	if week := s.Windows[0].PR; week.Opened != 1 {
		t.Fatalf("week.PR = %+v, want Opened=1 (PR #52 at -2d, PR #50 at -10d)", week)
	}
	if month := s.Windows[1].PR; month.Opened != 2 {
		t.Fatalf("month.PR = %+v, want Opened=2 (-40d fallback must not beat -10d Published)", month)
	}
}

func TestUsagePRMergedTransitionBeatsEarlierFallbackAcrossRecords(t *testing.T) {
	now := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	records := []store.Record{
		// PR #60: an older fallback-only duplicate (-8d) must not override an explicit merged transition (-1d).
		{
			ID:      "M-1",
			Ticket:  tickets.Ticket{Repo: "gamma"},
			State:   store.Merged,
			PR:      60,
			Updated: now.Add(-8 * 24 * time.Hour),
		},
		{
			ID:      "M-2",
			Ticket:  tickets.Ticket{Repo: "gamma"},
			State:   store.Merged,
			PR:      60,
			Updated: now.Add(-1 * 24 * time.Hour),
			History: []store.Event{{At: now.Add(-1 * 24 * time.Hour), To: store.Merged}},
		},
		// PR #61: reverse order, explicit merged transition (-2d) before older fallback-only duplicate (-10d).
		{
			ID:      "M-3",
			Ticket:  tickets.Ticket{Repo: "gamma"},
			State:   store.Merged,
			PR:      61,
			Updated: now.Add(-2 * 24 * time.Hour),
			History: []store.Event{{At: now.Add(-2 * 24 * time.Hour), To: store.Merged}},
		},
		{
			ID:      "M-4",
			Ticket:  tickets.Ticket{Repo: "gamma"},
			State:   store.Merged,
			PR:      61,
			Updated: now.Add(-10 * 24 * time.Hour),
		},
		// PR #62: fallback-only record inside 7d window remains supported.
		{
			ID:      "M-5",
			Ticket:  tickets.Ticket{Repo: "gamma"},
			State:   store.Merged,
			PR:      62,
			Updated: now.Add(-3 * 24 * time.Hour),
		},
		// PR #63: fallback-only record outside 7d window, inside 30d window.
		{
			ID:      "M-6",
			Ticket:  tickets.Ticket{Repo: "gamma"},
			State:   store.Merged,
			PR:      63,
			Updated: now.Add(-12 * 24 * time.Hour),
		},
	}

	s := Of(records, now)
	if s.PR.Total != 4 || s.PR.Merged != 4 {
		t.Fatalf("PR = %+v, want Total=4 Merged=4", s.PR)
	}
	if week := s.Windows[0].PR; week.Merged != 3 {
		t.Fatalf("week.PR = %+v, want Merged=3 (PR #60 -1d explicit, #61 -2d explicit, #62 -3d fallback)", week)
	}
	if month := s.Windows[1].PR; month.Merged != 4 {
		t.Fatalf("month.PR = %+v, want Merged=4", month)
	}
	if len(s.Windows[0].PRByRepo) != 1 || s.Windows[0].PRByRepo[0].Repo != "gamma" || s.Windows[0].PRByRepo[0].Merged != 3 {
		t.Fatalf("week.PRByRepo = %+v, want gamma Merged=3", s.Windows[0].PRByRepo)
	}
}

func TestUsageCodeRabbitReviewStatsAcrossWindowsAndAllTime(t *testing.T) {
	now := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	records := []store.Record{
		{
			ID:     "CR-1",
			Ticket: tickets.Ticket{Repo: "alpha"},
			Runs: []store.Run{
				{
					TaskID:      "CR-1-1",
					Stage:       "run",
					FinishedAt:  now.Add(-2 * 24 * time.Hour),
					Model:       task.Model{ID: "gemini-3.8-flash-high"},
					Usage:       task.Usage{Input: 100},
					ReviewStats: task.ReviewStats{CLIReviews: 2, Critical: 1, Major: 1, Accepted: 2},
				},
			},
			PRReviews: []store.PRReviewEvent{
				{At: now.Add(-1 * 24 * time.Hour), Stats: task.ReviewStats{PRReviews: 1, Minor: 2, Nitpick: 1, Accepted: 1, Rejected: 1, Escalated: 1}},
				{At: now.Add(-15 * 24 * time.Hour), Stats: task.ReviewStats{PRReviews: 1, Major: 1, Accepted: 1}},
				{At: now.Add(-40 * 24 * time.Hour), Stats: task.ReviewStats{PRReviews: 1, Critical: 1}},
				{At: now.Add(time.Hour), Stats: task.ReviewStats{PRReviews: 1}},
				{At: now.Add(-1 * 24 * time.Hour), Stats: task.ReviewStats{}},
			},
			Total: store.Total{
				Runs:        1,
				Usage:       task.Usage{Input: 100},
				ReviewStats: task.ReviewStats{CLIReviews: 2, PRReviews: 3, Critical: 2, Major: 2, Minor: 2, Nitpick: 1, Accepted: 4, Rejected: 1, Escalated: 1},
			},
		},
		{
			// Adopted record with PR review activity only and zero worker runs.
			ID:     "CR-2",
			Ticket: tickets.Ticket{Repo: "beta"},
			PRReviews: []store.PRReviewEvent{
				{At: now.Add(-3 * 24 * time.Hour), Stats: task.ReviewStats{PRReviews: 1, Minor: 1, Escalated: 1}},
			},
			Total: store.Total{
				ReviewStats: task.ReviewStats{PRReviews: 1, Minor: 1, Escalated: 1},
			},
		},
	}

	s := Of(records, now)
	week := s.Windows[0]
	if week.All.ReviewStats.CLIReviews != 2 || week.All.ReviewStats.PRReviews != 2 {
		t.Fatalf("7d ReviewStats = %+v", week.All.ReviewStats)
	}
	if len(week.ByModel) != 1 || week.ByModel[0].ReviewStats.CLIReviews != 2 || week.ByModel[0].ReviewStats.PRReviews != 0 {
		t.Fatalf("7d ByModel = %+v", week.ByModel)
	}
	month := s.Windows[1]
	if month.All.ReviewStats.PRReviews != 3 || month.All.ReviewStats.Major != 2 {
		t.Fatalf("30d All.ReviewStats = %+v", month.All.ReviewStats)
	}
	if s.AllTime.ReviewStats.CLIReviews != 2 || s.AllTime.ReviewStats.PRReviews != 4 || s.AllTime.ReviewStats.Critical != 2 {
		t.Fatalf("AllTime ReviewStats = %+v", s.AllTime.ReviewStats)
	}
	if len(s.AllTimeByRepo) != 2 {
		t.Fatalf("AllTimeByRepo = %+v, want 2 repos including PR-only beta", s.AllTimeByRepo)
	}
}

func TestRecordOutcomesReconcileWithClosedAndDeclinedWithoutPR(t *testing.T) {
	empty := Of(nil, now)
	if empty.Records.Total != 0 || len(empty.Records.ByRepo) != 0 {
		t.Fatalf("empty Records = %+v, want zero", empty.Records)
	}
	if empty.Windows[0].Records.Finished != 0 || len(empty.Windows[0].RecordsByRepo) != 0 {
		t.Fatalf("empty 7d Records = %+v, %+v", empty.Windows[0].Records, empty.Windows[0].RecordsByRepo)
	}

	var recs []store.Record
	mergedAt := now.AddDate(0, 0, -2)
	for i := 1; i <= 20; i++ {
		recs = append(recs, store.Record{
			ID:      fmt.Sprintf("EX-%d", i),
			Ticket:  tickets.Ticket{Repo: "acme/one"},
			State:   store.Merged,
			PR:      i,
			History: []store.Event{{From: store.Verified, To: store.Merged, At: mergedAt}},
			Updated: mergedAt,
		})
	}
	closedAt := now.AddDate(0, 0, -1)
	recs = append(recs, store.Record{
		ID:      "EX-21",
		Ticket:  tickets.Ticket{Repo: "acme/one"},
		State:   store.Closed,
		PR:      0,
		History: []store.Event{{From: store.Queued, To: store.Closed, At: closedAt}},
		Updated: closedAt,
	})

	s := Of(recs, now)
	wantRec := RecordCounts{Repo: "", Total: 21, Done: 21, Merged: 20, Closed: 1}
	if s.Records.RecordCounts != wantRec {
		t.Fatalf("Records = %+v, want %+v", s.Records.RecordCounts, wantRec)
	}
	wantPR := PRCounts{Total: 20, Merged: 20}
	if s.PR.PRCounts != wantPR {
		t.Fatalf("PR = %+v, want %+v", s.PR.PRCounts, wantPR)
	}
	wantWin := RecordWindow{Finished: 21, Merged: 20, Closed: 1}
	if s.Windows[0].Records != wantWin {
		t.Fatalf("7d Records = %+v, want %+v", s.Windows[0].Records, wantWin)
	}
	if len(s.Windows[0].RecordsByRepo) != 1 || s.Windows[0].RecordsByRepo[0] != (RecordWindow{Repo: "acme/one", Finished: 21, Merged: 20, Closed: 1}) {
		t.Fatalf("7d RecordsByRepo = %+v", s.Windows[0].RecordsByRepo)
	}

	// A declined ticket with no PR also increments Done and Records.Total without touching PR totals.
	recs = append(recs, store.Record{
		ID:      "EX-22",
		Ticket:  tickets.Ticket{Repo: "acme/one"},
		State:   store.Declined,
		PR:      0,
		History: []store.Event{{From: store.Approval, To: store.Declined, At: closedAt}},
		Updated: closedAt,
	})
	s2 := Of(recs, now)
	if s2.Records.Done != 22 || s2.Records.Declined != 1 || s2.PR.Total != 20 {
		t.Fatalf("with Declined PR==0: Records=%+v PR=%+v", s2.Records.RecordCounts, s2.PR.PRCounts)
	}
}

func TestRecordOutcomesClassificationWindowsAndSorting(t *testing.T) {
	recs := []store.Record{
		// Org/Alpha: Total 5, Done 2 (1 Merged, 1 Closed), OpenPR 2 (Published + Dropped from Published), Active 1 (droppedFromNeeds)
		{
			ID:     "A-1",
			Ticket: tickets.Ticket{Repo: "Org/Alpha"},
			State:  store.Merged,
			PR:     101,
			History: []store.Event{
				{From: store.Verified, To: store.Merged, At: now.AddDate(0, 0, -3)},
				{From: store.Merged, To: store.Merged, At: now.Add(-time.Hour)}, // trailing remark keeps -3d
			},
			Updated: now.Add(-time.Hour),
		},
		{
			ID:     "A-2",
			Ticket: tickets.Ticket{Repo: "Org/Alpha"},
			State:  store.Closed,
			History: []store.Event{
				{From: store.Queued, To: store.Closed, At: now.AddDate(0, 0, -40)},
				{From: store.Closed, To: store.Queued, At: now.AddDate(0, 0, -20)},
				{From: store.Queued, To: store.Closed, At: now.AddDate(0, 0, -2)}, // reopened and re-closed
			},
			Updated: now.AddDate(0, 0, -2),
		},
		{ID: "A-3", Ticket: tickets.Ticket{Repo: "Org/Alpha"}, State: store.Published, PR: 102},
		{
			ID:      "A-4",
			Ticket:  tickets.Ticket{Repo: "Org/Alpha"},
			State:   store.Dropped,
			PR:      103,
			History: []store.Event{{From: store.Published, To: store.Dropped, At: now.AddDate(0, 0, -4)}},
		},
		{
			ID:      "A-5",
			Ticket:  tickets.Ticket{Repo: "Org/Alpha"},
			State:   store.Dropped,
			History: []store.Event{{From: store.Waiting, To: store.Dropped, At: now.AddDate(0, 0, -4)}}, // droppedFromNeeds -> Active
		},

		// beta/zulu (case-folded with Beta/Zulu): Total 4, Done 3, Active 1
		{ID: "BZ-1", Ticket: tickets.Ticket{Repo: "beta/zulu"}, State: store.Merged, PR: 201, Updated: now.AddDate(0, 0, -10)}, // falls back to Updated
		{
			ID:      "BZ-2",
			Ticket:  tickets.Ticket{Repo: "Beta/Zulu"},
			State:   store.Declined,
			History: []store.Event{{From: store.Triaged, To: store.Declined, At: now.AddDate(0, 0, -5)}},
		},
		{
			ID:      "BZ-3",
			Ticket:  tickets.Ticket{Repo: "beta/zulu"},
			State:   store.Closed,
			History: []store.Event{{From: store.Approval, To: store.Closed, At: now.AddDate(0, 0, -45)}}, // outside 30d
		},
		{ID: "BZ-4", Ticket: tickets.Ticket{Repo: "beta/zulu"}, State: store.Queued},

		// beta/alpha: Total 4, Done 2 (less Done than beta/zulu), OpenPR 1 (empty-history Dropped), Active 1
		{
			ID:      "BA-1",
			Ticket:  tickets.Ticket{Repo: "beta/alpha"},
			State:   store.Merged,
			PR:      301,
			History: []store.Event{{From: store.Verified, To: store.Merged, At: now.AddDate(0, 0, -15)}},
		},
		{
			ID:      "BA-2",
			Ticket:  tickets.Ticket{Repo: "beta/alpha"},
			State:   store.Declined,
			History: []store.Event{{From: store.Approval, To: store.Declined, At: now.Add(time.Hour)}}, // future timestamp excluded from windows
		},
		{ID: "BA-3", Ticket: tickets.Ticket{Repo: "beta/alpha"}, State: store.Dropped, PR: 302},
		{ID: "BA-4", Ticket: tickets.Ticket{Repo: "beta/alpha"}, State: store.Waiting},

		// delta/two: Total 4, Done 2 (ties beta/alpha; alphabetical order breaks tie), Active 2
		{
			ID:      "DT-1",
			Ticket:  tickets.Ticket{Repo: "delta/two"},
			State:   store.Merged,
			PR:      401,
			History: []store.Event{{From: store.Verified, To: store.Merged, At: now.AddDate(0, 0, -6)}},
		},
		{
			ID:      "DT-2",
			Ticket:  tickets.Ticket{Repo: "delta/two"},
			State:   store.Merged,
			PR:      402,
			History: []store.Event{{From: store.Verified, To: store.Merged, At: now.AddDate(0, 0, -2)}},
		},
		{ID: "DT-3", Ticket: tickets.Ticket{Repo: "delta/two"}, State: store.Approval},
		{ID: "DT-4", Ticket: tickets.Ticket{Repo: "delta/two"}, State: store.Fixing},

		// unrouted: Total 2, Done 2
		{
			ID:      "UN-1",
			State:   store.Declined,
			History: []store.Event{{From: store.Found, To: store.Declined, At: now.AddDate(0, 0, -20)}},
		},
		{
			ID:      "UN-2",
			State:   store.Closed,
			History: []store.Event{{From: store.Found, To: store.Closed}}, // zero At and zero Updated
		},

		// idle/repo: Total 1, Active 1 (omitted from RecordsByRepo in windows)
		{ID: "ID-1", Ticket: tickets.Ticket{Repo: "idle/repo"}, State: store.Found},
	}

	s := Of(recs, now)
	wantAll := RecordCounts{Total: 20, Done: 11, Merged: 5, Closed: 3, Declined: 3, OpenPR: 3, Active: 6}
	if s.Records.RecordCounts != wantAll {
		t.Fatalf("Records = %+v, want %+v", s.Records.RecordCounts, wantAll)
	}
	wantByRepo := []RecordCounts{
		{Repo: "Org/Alpha", Total: 5, Done: 2, Merged: 1, Closed: 1, OpenPR: 2, Active: 1},
		{Repo: "beta/zulu", Total: 4, Done: 3, Merged: 1, Closed: 1, Declined: 1, Active: 1},
		{Repo: "beta/alpha", Total: 4, Done: 2, Merged: 1, Declined: 1, OpenPR: 1, Active: 1},
		{Repo: "delta/two", Total: 4, Done: 2, Merged: 2, Active: 2},
		{Repo: "unrouted", Total: 2, Done: 2, Closed: 1, Declined: 1},
		{Repo: "idle/repo", Total: 1, Active: 1},
	}
	if len(s.Records.ByRepo) != len(wantByRepo) {
		t.Fatalf("len(ByRepo) = %d, want %d: %+v", len(s.Records.ByRepo), len(wantByRepo), s.Records.ByRepo)
	}
	for i, want := range wantByRepo {
		if s.Records.ByRepo[i] != want {
			t.Fatalf("ByRepo[%d] = %+v, want %+v", i, s.Records.ByRepo[i], want)
		}
	}

	week := s.Windows[0]
	if week.Records != (RecordWindow{Finished: 5, Merged: 3, Closed: 1, Declined: 1}) {
		t.Fatalf("7d Records = %+v", week.Records)
	}
	wantWeekRepos := []RecordWindow{
		{Repo: "delta/two", Finished: 2, Merged: 2},
		{Repo: "Org/Alpha", Finished: 2, Merged: 1, Closed: 1},
		{Repo: "Beta/Zulu", Finished: 1, Declined: 1},
	}
	if len(week.RecordsByRepo) != len(wantWeekRepos) {
		t.Fatalf("7d RecordsByRepo = %+v, want %+v", week.RecordsByRepo, wantWeekRepos)
	}
	for i, want := range wantWeekRepos {
		if week.RecordsByRepo[i] != want {
			t.Fatalf("7d RecordsByRepo[%d] = %+v, want %+v", i, week.RecordsByRepo[i], want)
		}
	}

	month := s.Windows[1]
	if month.Records != (RecordWindow{Finished: 8, Merged: 5, Closed: 1, Declined: 2}) {
		t.Fatalf("30d Records = %+v", month.Records)
	}
	wantMonthRepos := []RecordWindow{
		{Repo: "delta/two", Finished: 2, Merged: 2},
		{Repo: "Org/Alpha", Finished: 2, Merged: 1, Closed: 1},
		{Repo: "beta/zulu", Finished: 2, Merged: 1, Declined: 1},
		{Repo: "beta/alpha", Finished: 1, Merged: 1},
		{Repo: "unrouted", Finished: 1, Declined: 1},
	}
	if len(month.RecordsByRepo) != len(wantMonthRepos) {
		t.Fatalf("30d RecordsByRepo = %+v, want %+v", month.RecordsByRepo, wantMonthRepos)
	}
	for i, want := range wantMonthRepos {
		if month.RecordsByRepo[i] != want {
			t.Fatalf("30d RecordsByRepo[%d] = %+v, want %+v", i, month.RecordsByRepo[i], want)
		}
	}
}

func TestDroppedFromNeedsIgnoresTrailingSameStateRemarks(t *testing.T) {
	cases := []struct {
		name string
		rec  store.Record
		want bool
	}{
		{
			name: "non-dropped waiting record",
			rec:  store.Record{ID: "D-1", State: store.Waiting, History: []store.Event{{From: store.Waiting, To: store.Dropped}}},
			want: false,
		},
		{
			name: "dropped from waiting with trailing remark",
			rec: store.Record{
				ID:    "D-2",
				State: store.Dropped,
				History: []store.Event{
					{From: store.Waiting, To: store.Dropped, At: now.Add(-2 * time.Hour)},
					{From: store.Dropped, To: store.Dropped, At: now.Add(-time.Hour), Why: "Teams post failed"},
				},
			},
			want: true,
		},
		{
			name: "dropped from published with trailing remark",
			rec: store.Record{
				ID:    "D-3",
				State: store.Dropped,
				PR:    77,
				History: []store.Event{
					{From: store.Published, To: store.Dropped, At: now.Add(-2 * time.Hour)},
					{From: store.Dropped, To: store.Dropped, At: now.Add(-time.Hour), Why: "Teams post failed"},
				},
			},
			want: false,
		},
		{
			name: "dropped with only same-state events",
			rec: store.Record{
				ID:      "D-4",
				State:   store.Dropped,
				History: []store.Event{{From: store.Dropped, To: store.Dropped, At: now.Add(-time.Hour)}},
			},
			want: false,
		},
		{
			name: "dropped from waiting then re-adopted and dropped from published",
			rec: store.Record{
				ID:    "D-5",
				State: store.Dropped,
				PR:    78,
				History: []store.Event{
					{From: store.Waiting, To: store.Dropped, At: now.Add(-3 * time.Hour)},
					{From: store.Dropped, To: store.Published, At: now.Add(-2 * time.Hour)},
					{From: store.Published, To: store.Dropped, At: now.Add(-time.Hour)},
				},
			},
			want: false,
		},
	}
	for _, tc := range cases {
		if got := DroppedFromNeeds(tc.rec); got != tc.want {
			t.Errorf("%s: DroppedFromNeeds() = %v, want %v", tc.name, got, tc.want)
		}
	}

	s := Of([]store.Record{cases[1].rec, cases[2].rec}, now)
	want := RecordCounts{Total: 2, OpenPR: 1, Active: 1}
	if s.Records.RecordCounts != want {
		t.Fatalf("Of(dropped with remarks).Records = %+v, want %+v", s.Records.RecordCounts, want)
	}
}

func TestUsageIncludesInProgressCheckpointsWithoutDoubleCounting(t *testing.T) {
	nowTime := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	issuedA := nowTime.Add(-10 * time.Minute)
	recA := store.Record{ID: "IP-1", Ticket: tickets.Ticket{Repo: "alpha"}, State: store.Queued}
	recA.UpsertRun(store.Run{
		TaskID:       "IP-1",
		Issued:       issuedA,
		FinishedAt:   nowTime.Add(-2 * time.Minute),
		InProgress:   true,
		Outcome:      "running (checks)",
		Stage:        "run",
		Model:        task.Model{ID: "gemini-3.8-pro"},
		Rounds:       1,
		Usage:        task.Usage{Input: 1000, Output: 500, CacheRead: 4000},
		AgentSeconds: 25,
	})
	// Second record exercises fallback from zero FinishedAt to Issued for an InProgress checkpoint,
	// plus ignoring a non-InProgress run with zero FinishedAt.
	recB := store.Record{ID: "IP-2", Ticket: tickets.Ticket{Repo: "beta"}, State: store.Fixing}
	recB.Runs = append(recB.Runs, store.Run{TaskID: "zero-finished", Stage: "run", Usage: task.Usage{Input: 9999}})
	recB.UpsertRun(store.Run{
		TaskID:       "beta-pr1-r1",
		Issued:       nowTime.Add(-5 * time.Minute),
		InProgress:   true,
		Outcome:      "running (review)",
		Stage:        "fix",
		Model:        task.Model{ID: "gemini-3.8-flash"},
		Rounds:       1,
		Usage:        task.Usage{Input: 400, Output: 200},
		ReviewStats:  task.ReviewStats{CLIReviews: 1, Minor: 2},
		AgentSeconds: 10,
	})

	mid := Of([]store.Record{recA, recB}, nowTime)
	if mid.Windows[0].All.Runs != 2 || mid.Windows[0].All.Tokens() != 2100 || mid.Windows[0].All.ReviewStats.CLIReviews != 1 {
		t.Fatalf("7d mid-run usage = %+v; want 2 runs, 2100 tokens, 1 review", mid.Windows[0].All)
	}
	if mid.Windows[1].All.Runs != 2 || mid.AllTime.Runs != 2 || mid.AllTime.Tokens() != 2100 {
		t.Fatalf("30d/AllTime mid-run usage = %+v / %+v", mid.Windows[1].All, mid.AllTime)
	}

	// Finalizing recA via UpsertRun must update in place without double-counting in 7d, 30d, or AllTime.
	recA.UpsertRun(store.Run{
		TaskID:        "IP-1",
		Issued:        issuedA,
		FinishedAt:    nowTime.Add(-1 * time.Minute),
		InProgress:    false,
		Outcome:       "ready_for_pr",
		Stage:         "run",
		Model:         task.Model{ID: "gemini-3.8-pro"},
		Rounds:        2,
		Usage:         task.Usage{Input: 1600, Output: 800, CacheRead: 7000},
		ReviewStats:   task.ReviewStats{CLIReviews: 1},
		AgentSeconds:  40,
		CheckSeconds:  15,
		ReviewSeconds: 20,
	})
	fin := Of([]store.Record{recA}, nowTime)
	if fin.Windows[0].All.Runs != 1 || fin.Windows[0].All.Tokens() != 2400 || fin.Windows[0].All.Rounds != 2 || fin.Windows[0].All.ReviewStats.CLIReviews != 1 {
		t.Fatalf("7d finalized usage = %+v; want 1 run, 2400 tokens, 2 rounds, 1 review", fin.Windows[0].All)
	}
	if fin.AllTime.Runs != 1 || fin.AllTime.Tokens() != 2400 || fin.AllTime.Rounds != 2 {
		t.Fatalf("AllTime finalized usage = %+v; want 1 run, 2400 tokens, 2 rounds", fin.AllTime)
	}
	if len(fin.AllTimeByModel) != 1 || fin.AllTimeByModel[0].Key != "gemini-3.8-pro" || fin.AllTimeByModel[0].Runs != 1 || fin.AllTimeByModel[0].Tokens() != 2400 {
		t.Fatalf("AllTimeByModel finalized = %+v", fin.AllTimeByModel)
	}
	if len(fin.AllTimeByStage) != 1 || fin.AllTimeByStage[0].Key != store.StageRun || fin.AllTimeByStage[0].Runs != 1 || fin.AllTimeByStage[0].Tokens() != 2400 {
		t.Fatalf("AllTimeByStage finalized = %+v", fin.AllTimeByStage)
	}
}

func TestAllTimeByModelAndStageNormalizationNoFallbackAndZeroSkip(t *testing.T) {
	// Record with Runs and Total populated but empty TotalByModel/TotalByStage
	// must NOT synthesize AllTimeByModel/AllTimeByStage from Runs (greenfield rule).
	noMaps := store.Record{
		ID:     "LEGACY-1",
		Ticket: tickets.Ticket{Repo: "alpha"},
		Runs:   []store.Run{{Stage: store.StagePlan, FinishedAt: now.Add(-time.Hour), Model: task.Model{ID: "old-model"}, Rounds: 1, Usage: task.Usage{Input: 500}}},
		Total:  store.Total{Runs: 1, Rounds: 1, Usage: task.Usage{Input: 500}},
	}
	onlyLegacy := Of([]store.Record{noMaps}, now)
	if len(onlyLegacy.AllTimeByModel) != 0 || len(onlyLegacy.AllTimeByStage) != 0 {
		t.Fatalf("expected no fallback to Runs: models=%+v stages=%+v", onlyLegacy.AllTimeByModel, onlyLegacy.AllTimeByStage)
	}

	// Normalization of "" keys, skipping zero-activity entries, and preserving ReviewStats-only activity.
	rec := store.Record{
		ID:     "NORM-1",
		Ticket: tickets.Ticket{Repo: "beta"},
		Total:  store.Total{Runs: 3, Usage: task.Usage{Input: 300}},
		TotalByModel: map[string]store.Total{
			"":       {Runs: 1, Usage: task.Usage{Input: 100}},
			"m-high": {Runs: 2, Usage: task.Usage{Input: 200}},
			"m-rev":  {ReviewStats: task.ReviewStats{Accepted: 2}},
			"m-zero": {},
		},
		TotalByStage: map[string]store.Total{
			"":           {Runs: 2, Usage: task.Usage{Input: 200}},
			"fix":        {Runs: 1, Usage: task.Usage{Input: 100}},
			"stage-zero": {},
		},
	}
	s := Of([]store.Record{rec}, now)
	if len(s.AllTimeByModel) != 3 || s.AllTimeByModel[0].Key != "m-high" || s.AllTimeByModel[1].Key != unnamed || s.AllTimeByModel[2].Key != "m-rev" || s.AllTimeByModel[2].ReviewStats.Accepted != 2 {
		t.Fatalf("AllTimeByModel normalized = %+v", s.AllTimeByModel)
	}
	if len(s.AllTimeByStage) != 2 || s.AllTimeByStage[0].Key != store.StageRun || s.AllTimeByStage[0].Tokens() != 200 || s.AllTimeByStage[1].Key != store.StageFix {
		t.Fatalf("AllTimeByStage normalized = %+v", s.AllTimeByStage)
	}
}
