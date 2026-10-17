package usage

import (
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/store"
	"github.com/jkjamies/agy-sdlc/internal/task"
	"github.com/jkjamies/agy-sdlc/internal/tickets"
)

var now = time.Date(2026, 10, 16, 12, 0, 0, 0, time.UTC)

// run is a run that finished days ago, on model, using tokens in and out.
func run(days int, model string, in, out int64) store.Run {
	return store.Run{FinishedAt: now.AddDate(0, 0, -days), Model: task.Model{ID: model}, Rounds: 2, Reviews: 1,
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
	if week.All.Runs != 3 || week.All.Tokens() != 100+10+300+30+1+1 || week.All.Rounds != 6 || week.All.Reviews != 3 || week.All.AgentSeconds != 180 {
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
	if empty := Of(nil, now); empty.AllTime.Runs != 0 || len(empty.Windows[0].ByModel) != 0 {
		t.Fatalf("Of(nil) = %+v", empty)
	}
}
