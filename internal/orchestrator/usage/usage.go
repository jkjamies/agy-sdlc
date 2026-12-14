// Package usage sums what the work used, from the task table's records:
// runs, rounds, tokens and CodeRabbit reviews, and how long the agent, the
// checks and the reviews ran. The last days come from the runs each record
// keeps, by model, by repo and by stage; all time comes from each record's
// lifetime totals, which keep what its kept runs no longer hold.
package usage

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

// Line is what some runs used.
type Line struct {
	Key           string // a model's ID, a repo's name, or a stage's name; "" for every run
	Runs          int
	Rounds        int
	Usage         task.Usage
	ReviewStats   task.ReviewStats
	AgentSeconds  float64
	CheckSeconds  float64
	ReproSeconds  float64
	VerifySeconds float64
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
	l.ReviewStats.Add(t.ReviewStats)
	l.AgentSeconds += t.AgentSeconds
	l.CheckSeconds += t.CheckSeconds
	l.ReproSeconds += t.ReproSeconds
	l.VerifySeconds += t.VerifySeconds
	l.ReviewSeconds += t.ReviewSeconds
}

// PRCounts is deduplicated pull request counts for all time or one repo.
type PRCounts struct {
	Repo   string
	Total  int
	Merged int
	Open   int
	Closed int
}

// PRSummary is deduplicated pull request counts over all records, overall and by repo.
type PRSummary struct {
	PRCounts
	ByRepo []PRCounts
}

// PRWindow is deduplicated pull request activity inside a time window.
type PRWindow struct {
	Repo   string
	Opened int
	Merged int
}

// RecordCounts is tracked ticket and record outcomes, overall or for one repository.
type RecordCounts struct {
	Repo     string
	Total    int
	Done     int
	Merged   int
	Closed   int
	Declined int
	OpenPR   int
	Active   int
}

// RecordSummary is tracked ticket and record outcomes across every repository
// and broken down by repository.
type RecordSummary struct {
	RecordCounts
	ByRepo []RecordCounts
}

// RecordWindow is finished ticket and record activity inside a time window.
type RecordWindow struct {
	Repo     string
	Finished int
	Merged   int
	Closed   int
	Declined int
}

// Window is what the runs that finished in the last Days used: all of
// them, and by model, by repo and by stage, the most tokens first, plus PR
// and record activity.
type Window struct {
	Days          int
	All           Line
	ByModel       []Line
	ByRepo        []Line
	ByStage       []Line
	PR            PRWindow
	PRByRepo      []PRWindow
	Records       RecordWindow
	RecordsByRepo []RecordWindow
}

// Summary is what the work used.
type Summary struct {
	Windows []Window // the last 7 and the last 30 days
	// AllTime is every run counted since records kept a total.
	AllTime        Line
	AllTimeByModel []Line
	AllTimeByRepo  []Line
	AllTimeByStage []Line
	PR             PRSummary
	Records        RecordSummary
}

// Days are the windows a summary gives, in days.
var Days = []int{7, 30}

// unnamed stands for a model a run's result didn't name.
const unnamed = "not named"

// runAt returns the timestamp that places run in a rolling window: its
// completion or checkpoint time, falling back to Issued for an in-progress run
// that has no checkpoint timestamp yet.
func runAt(run store.Run) time.Time {
	if !run.FinishedAt.IsZero() {
		return run.FinishedAt
	}
	if run.InProgress {
		return run.Issued
	}
	return time.Time{}
}

// Of sums what the records' runs used, as of now.
func Of(recs []store.Record, now time.Time) Summary {
	var s Summary
	prs := collectPRs(recs)
	for _, days := range Days {
		since := now.AddDate(0, 0, -days)
		w := Window{Days: days}
		byModel, byRepo, byStage := map[string]*Line{}, map[string]*Line{}, map[string]*Line{}
		for _, rec := range recs {
			repo := repoKey(rec.Ticket.Repo)
			for _, run := range rec.Runs {
				at := runAt(run)
				if at.IsZero() || at.Before(since) || at.After(now) {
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
				lineOf(byRepo, repo).add(one)
				lineOf(byStage, run.StageName()).add(one)
			}
			for _, ev := range rec.PRReviews {
				if ev.At.Before(since) || ev.At.After(now) || !ev.Stats.HasActivity() {
					continue
				}
				w.All.ReviewStats.Add(ev.Stats)
				lineOf(byRepo, repo).ReviewStats.Add(ev.Stats)
			}
		}
		w.ByModel, w.ByRepo, w.ByStage = sorted(byModel), sorted(byRepo), sorted(byStage)
		w.PR, w.PRByRepo = windowPRs(prs, since, now)
		w.Records, w.RecordsByRepo = windowRecords(recs, since, now)
		s.Windows = append(s.Windows, w)
	}
	allByModel, allByRepo, allByStage := map[string]*Line{}, map[string]*Line{}, map[string]*Line{}
	for _, rec := range recs {
		s.AllTime.add(rec.Total)
		if rec.Total.Runs > 0 || rec.Total.ReviewStats.HasActivity() {
			lineOf(allByRepo, repoKey(rec.Ticket.Repo)).add(rec.Total)
		}
		for model, t := range rec.TotalByModel {
			if t.Runs == 0 && !t.ReviewStats.HasActivity() {
				continue
			}
			if model == "" {
				model = unnamed
			}
			lineOf(allByModel, model).add(t)
		}
		for stage, t := range rec.TotalByStage {
			if t.Runs == 0 && !t.ReviewStats.HasActivity() {
				continue
			}
			if stage == "" {
				stage = store.StageRun
			}
			lineOf(allByStage, stage).add(t)
		}
	}
	s.AllTimeByModel = sorted(allByModel)
	s.AllTimeByRepo = sorted(allByRepo)
	s.AllTimeByStage = sorted(allByStage)
	s.PR = summarizePRs(prs)
	s.Records = summarizeRecords(recs)
	return s
}

func repoKey(repo string) string {
	if repo == "" {
		return "unrouted"
	}
	return repo
}

type prStatus int

const (
	prClosed prStatus = iota
	prOpen
	prMerged
)

type prKey struct {
	repo string
	pr   int
}

type prAggregate struct {
	repo               string
	status             prStatus
	publishedAt        time.Time
	fallbackAt         time.Time
	openedAt           time.Time
	mergedTransitionAt time.Time
	mergedFallbackAt   time.Time
	mergedAt           time.Time
}

func collectPRs(recs []store.Record) []prAggregate {
	byKey := map[prKey]*prAggregate{}
	for _, rec := range recs {
		if rec.PR <= 0 {
			continue
		}
		k := prKey{repo: strings.ToLower(rec.Ticket.Repo), pr: rec.PR}
		agg, ok := byKey[k]
		if !ok {
			agg = &prAggregate{repo: repoKey(rec.Ticket.Repo)}
			byKey[k] = agg
		}
		st := recordPRStatus(rec.State)
		if st > agg.status {
			agg.status = st
		}
		pub, fallback := prOpenedAt(rec)
		agg.publishedAt = earlierTime(agg.publishedAt, pub)
		agg.fallbackAt = earlierTime(agg.fallbackAt, fallback)
		if rec.State == store.Merged {
			merged, mergedFallback := prMergedAt(rec)
			agg.mergedTransitionAt = earlierTime(agg.mergedTransitionAt, merged)
			agg.mergedFallbackAt = earlierTime(agg.mergedFallbackAt, mergedFallback)
		}
	}
	out := make([]prAggregate, 0, len(byKey))
	for _, agg := range byKey {
		agg.openedAt = agg.publishedAt
		if agg.openedAt.IsZero() {
			agg.openedAt = agg.fallbackAt
		}
		agg.mergedAt = agg.mergedTransitionAt
		if agg.mergedAt.IsZero() {
			agg.mergedAt = agg.mergedFallbackAt
		}
		out = append(out, *agg)
	}
	return out
}

func recordPRStatus(st store.State) prStatus {
	if st == store.Merged {
		return prMerged
	}
	switch st {
	case store.Published, store.Fixing, store.Waiting, store.Dropped:
		return prOpen
	}
	return prClosed
}

func prOpenedAt(rec store.Record) (published, fallback time.Time) {
	var addr time.Time
	for _, ev := range rec.History {
		if ev.To == store.Published {
			published = earlierTime(published, ev.At)
			continue
		}
		if ev.To == store.Waiting || ev.To == store.Fixing {
			addr = earlierTime(addr, ev.At)
		}
	}
	if !addr.IsZero() {
		return published, addr
	}
	if !rec.Created.IsZero() {
		return published, rec.Created
	}
	return published, rec.Updated
}

func prMergedAt(rec store.Record) (merged, fallback time.Time) {
	for _, ev := range rec.History {
		if ev.To == store.Merged {
			merged = earlierTime(merged, ev.At)
		}
	}
	return merged, rec.Updated
}

func earlierTime(a, b time.Time) time.Time {
	if a.IsZero() {
		return b
	}
	if b.IsZero() || !b.Before(a) {
		return a
	}
	return b
}

func summarizePRs(prs []prAggregate) PRSummary {
	var out PRSummary
	byRepo := map[string]*PRCounts{}
	for _, pr := range prs {
		k := strings.ToLower(pr.repo)
		rc, ok := byRepo[k]
		if !ok {
			rc = &PRCounts{Repo: pr.repo}
			byRepo[k] = rc
		}
		out.Total++
		rc.Total++
		switch pr.status {
		case prMerged:
			out.Merged++
			rc.Merged++
		case prOpen:
			out.Open++
			rc.Open++
		default:
			out.Closed++
			rc.Closed++
		}
	}
	repos := make([]PRCounts, 0, len(byRepo))
	for _, rc := range byRepo {
		repos = append(repos, *rc)
	}
	slices.SortFunc(repos, func(a, b PRCounts) int {
		if c := cmp.Compare(b.Total, a.Total); c != 0 {
			return c
		}
		if c := cmp.Compare(b.Merged, a.Merged); c != 0 {
			return c
		}
		return strings.Compare(a.Repo, b.Repo)
	})
	out.ByRepo = repos
	return out
}

func windowPRs(prs []prAggregate, since, now time.Time) (PRWindow, []PRWindow) {
	var total PRWindow
	byRepo := map[string]*PRWindow{}
	for _, pr := range prs {
		opened := !pr.openedAt.IsZero() && !pr.openedAt.Before(since) && !pr.openedAt.After(now)
		merged := pr.status == prMerged && !pr.mergedAt.IsZero() && !pr.mergedAt.Before(since) && !pr.mergedAt.After(now)
		if !opened && !merged {
			continue
		}
		k := strings.ToLower(pr.repo)
		rw, ok := byRepo[k]
		if !ok {
			rw = &PRWindow{Repo: pr.repo}
			byRepo[k] = rw
		}
		if opened {
			total.Opened++
			rw.Opened++
		}
		if merged {
			total.Merged++
			rw.Merged++
		}
	}
	repos := make([]PRWindow, 0, len(byRepo))
	for _, rw := range byRepo {
		repos = append(repos, *rw)
	}
	slices.SortFunc(repos, func(a, b PRWindow) int {
		if c := cmp.Compare(b.Opened+b.Merged, a.Opened+a.Merged); c != 0 {
			return c
		}
		if c := cmp.Compare(b.Merged, a.Merged); c != 0 {
			return c
		}
		return strings.Compare(a.Repo, b.Repo)
	})
	return total, repos
}

// DroppedFromNeeds reports whether a Dropped record fell out of Waiting rather
// than out of Published, matching Page.status bucket classification.
func DroppedFromNeeds(r store.Record) bool {
	if r.State != store.Dropped {
		return false
	}
	for i := len(r.History) - 1; i >= 0; i-- {
		if e := r.History[i]; e.From != e.To {
			return e.From == store.Waiting
		}
	}
	return false
}

func addRecordCount(c *RecordCounts, r store.Record) {
	c.Total++
	switch r.State {
	case store.Merged:
		c.Done++
		c.Merged++
	case store.Closed:
		c.Done++
		c.Closed++
	case store.Declined:
		c.Done++
		c.Declined++
	case store.Published:
		c.OpenPR++
	case store.Dropped:
		if DroppedFromNeeds(r) {
			c.Active++
		} else {
			c.OpenPR++
		}
	default:
		c.Active++
	}
}

func summarizeRecords(recs []store.Record) RecordSummary {
	var out RecordSummary
	byRepo := map[string]*RecordCounts{}
	for _, r := range recs {
		addRecordCount(&out.RecordCounts, r)
		repo := repoKey(r.Ticket.Repo)
		key := strings.ToLower(repo)
		c, ok := byRepo[key]
		if !ok {
			c = &RecordCounts{Repo: repo}
			byRepo[key] = c
		}
		addRecordCount(c, r)
	}
	out.ByRepo = make([]RecordCounts, 0, len(byRepo))
	for _, c := range byRepo {
		out.ByRepo = append(out.ByRepo, *c)
	}
	slices.SortFunc(out.ByRepo, func(a, b RecordCounts) int {
		if c := cmp.Compare(b.Total, a.Total); c != 0 {
			return c
		}
		if c := cmp.Compare(b.Done, a.Done); c != 0 {
			return c
		}
		return strings.Compare(a.Repo, b.Repo)
	})
	return out
}

// recordFinishedAt returns when a terminal record entered its current terminal
// stretch (so reopened records use the latest terminal transition, ignoring
// trailing same-state remarks), falling back to rec.Updated.
func recordFinishedAt(r store.Record) time.Time {
	var finished time.Time
	for _, ev := range r.History {
		if ev.To != r.State {
			finished = time.Time{}
			continue
		}
		finished = earlierTime(finished, ev.At)
	}
	if !finished.IsZero() {
		return finished
	}
	return r.Updated
}

func addRecordWindow(w *RecordWindow, st store.State) {
	w.Finished++
	switch st {
	case store.Merged:
		w.Merged++
	case store.Closed:
		w.Closed++
	case store.Declined:
		w.Declined++
	}
}

func windowRecords(recs []store.Record, since, now time.Time) (RecordWindow, []RecordWindow) {
	var all RecordWindow
	byRepo := map[string]*RecordWindow{}
	for _, r := range recs {
		if r.State != store.Merged && r.State != store.Closed && r.State != store.Declined {
			continue
		}
		at := recordFinishedAt(r)
		if at.IsZero() || at.Before(since) || at.After(now) {
			continue
		}
		addRecordWindow(&all, r.State)
		repo := repoKey(r.Ticket.Repo)
		key := strings.ToLower(repo)
		w, ok := byRepo[key]
		if !ok {
			w = &RecordWindow{Repo: repo}
			byRepo[key] = w
		}
		addRecordWindow(w, r.State)
	}
	repos := make([]RecordWindow, 0, len(byRepo))
	for _, w := range byRepo {
		repos = append(repos, *w)
	}
	slices.SortFunc(repos, func(a, b RecordWindow) int {
		if c := cmp.Compare(b.Finished, a.Finished); c != 0 {
			return c
		}
		if c := cmp.Compare(b.Merged, a.Merged); c != 0 {
			return c
		}
		return strings.Compare(a.Repo, b.Repo)
	})
	return all, repos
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
