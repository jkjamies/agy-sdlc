// Package usage sums what the work used, from the task table's records:
// runs, rounds, tokens and CodeRabbit reviews, and how long the agent, the
// checks and the reviews ran. The last days come from the runs each record
// keeps, by model and by repo; all time comes from each record's total,
// which keeps what its kept runs no longer hold.
package usage

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/store"
	"github.com/jkjamies/agy-sdlc/internal/task"
)

// Line is what some runs used.
type Line struct {
	Key           string // a model's ID or a repo's name; "" for every run
	Runs          int
	Rounds        int
	Usage         task.Usage
	Reviews       int
	AgentSeconds  float64
	CheckSeconds  float64
	ReviewSeconds float64
}

// Tokens is the line's input and output, which a budget counts.
func (l Line) Tokens() int64 { return l.Usage.Input + l.Usage.Output }

func (l *Line) add(t store.Total) {
	l.Runs += t.Runs
	l.Rounds += t.Rounds
	l.Usage.Input += t.Usage.Input
	l.Usage.Output += t.Usage.Output
	l.Usage.Thinking += t.Usage.Thinking
	l.Usage.CacheRead += t.Usage.CacheRead
	l.Reviews += t.Reviews
	l.AgentSeconds += t.AgentSeconds
	l.CheckSeconds += t.CheckSeconds
	l.ReviewSeconds += t.ReviewSeconds
}

// Window is what the runs that finished in the last Days used: all of
// them, and by model and by repo, the most tokens first.
type Window struct {
	Days    int
	All     Line
	ByModel []Line
	ByRepo  []Line
}

// Summary is what the work used.
type Summary struct {
	Windows []Window // the last 7 and the last 30 days
	// AllTime is every run counted since records kept a total.
	AllTime Line
}

// Days are the windows a summary gives, in days.
var Days = []int{7, 30}

// unnamed stands for a model a run's result didn't name.
const unnamed = "not named"

// Of sums what the records' runs used, as of now.
func Of(recs []store.Record, now time.Time) Summary {
	var s Summary
	for _, days := range Days {
		since := now.AddDate(0, 0, -days)
		w := Window{Days: days}
		byModel, byRepo := map[string]*Line{}, map[string]*Line{}
		for _, rec := range recs {
			for _, run := range rec.Runs {
				if run.FinishedAt.Before(since) || run.FinishedAt.After(now) {
					continue
				}
				var one store.Total
				one.Add(run)
				w.All.add(one)
				model := run.Model.ID
				if model == "" {
					model = unnamed
				}
				lineOf(byModel, model).add(one)
				lineOf(byRepo, rec.Ticket.Repo).add(one)
			}
		}
		w.ByModel, w.ByRepo = sorted(byModel), sorted(byRepo)
		s.Windows = append(s.Windows, w)
	}
	for _, rec := range recs {
		s.AllTime.add(rec.Total)
	}
	return s
}

func lineOf(lines map[string]*Line, key string) *Line {
	l, ok := lines[key]
	if !ok {
		l = &Line{Key: key}
		lines[key] = l
	}
	return l
}

// sorted is the lines, the most tokens first, then by key.
func sorted(lines map[string]*Line) []Line {
	out := make([]Line, 0, len(lines))
	for _, l := range lines {
		out = append(out, *l)
	}
	slices.SortFunc(out, func(a, b Line) int {
		if c := cmp.Compare(b.Tokens(), a.Tokens()); c != 0 {
			return c
		}
		return strings.Compare(a.Key, b.Key)
	})
	return out
}
