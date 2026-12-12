package page

import (
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
)

// archivePageSize is how many finished records each archive page shows.
const archivePageSize = 50

type archiveParams struct {
	window   string
	state    string
	rawQuery string
	page     int
}

type archiveView struct {
	DoneTotal     int
	Count7d       int
	Count30d      int
	Window        string
	State         string
	Query         string
	Rows          []Row
	MatchingTotal int
	Page          int
	TotalPages    int
}

func parseArchiveParams(q url.Values, count30d, doneTotal int) archiveParams {
	win := q.Get("window")
	switch win {
	case "7d", "30d", "all":
	default:
		win = "30d"
		if count30d == 0 && doneTotal > 0 {
			win = "all"
		}
	}
	stateFilter := strings.ToLower(strings.TrimSpace(q.Get("state")))
	switch stateFilter {
	case "merged", "closed", "declined":
	default:
		stateFilter = "all"
	}
	pageNum := 1
	if n, err := strconv.Atoi(q.Get("page")); err == nil && n > 1 {
		pageNum = n
	}
	return archiveParams{
		window:   win,
		state:    stateFilter,
		rawQuery: strings.TrimSpace(q.Get("q")),
		page:     pageNum,
	}
}

func buildArchiveView(key string, now time.Time, recs []store.Record, q url.Values, idm IdentityMap) archiveView {
	cutoff7d := now.AddDate(0, 0, -7)
	cutoff30d := now.AddDate(0, 0, -30)
	var finished []Row
	var count7d, count30d int
	for _, rec := range recs {
		if !isFinishedState(rec.State) {
			continue
		}
		if !rec.Updated.Before(cutoff7d) {
			count7d++
		}
		if !rec.Updated.Before(cutoff30d) {
			count30d++
		}
		acctID, acctOwner, fullName := idm.ResolveRecord(rec)
		finished = append(finished, Row{Record: rec, AccountID: acctID, AccountOwner: acctOwner, RepoFullName: fullName, Key: key, Now: now})
	}
	sort.SliceStable(finished, func(i, j int) bool { return finished[i].Updated.After(finished[j].Updated) })
	doneTotal := len(finished)

	params := parseArchiveParams(q, count30d, doneTotal)
	needle := strings.ToLower(params.rawQuery)

	var matching []Row
	for _, row := range finished {
		if params.window == "7d" && row.Updated.Before(cutoff7d) {
			continue
		}
		if params.window == "30d" && row.Updated.Before(cutoff30d) {
			continue
		}
		if params.state != "all" && string(row.State) != params.state {
			continue
		}
		if needle != "" && !archiveMatchesQuery(row.Record, needle) {
			continue
		}
		matching = append(matching, row)
	}

	matchingTotal := len(matching)
	totalPages := max(1, (matchingTotal+archivePageSize-1)/archivePageSize)
	pageNum := min(params.page, totalPages)
	start := (pageNum - 1) * archivePageSize
	end := min(start+archivePageSize, matchingTotal)

	return archiveView{
		DoneTotal:     doneTotal,
		Count7d:       count7d,
		Count30d:      count30d,
		Window:        params.window,
		State:         params.state,
		Query:         params.rawQuery,
		Rows:          matching[start:end],
		MatchingTotal: matchingTotal,
		Page:          pageNum,
		TotalPages:    totalPages,
	}
}

func archiveMatchesQuery(rec store.Record, needle string) bool {
	if needle == "" {
		return true
	}
	for _, field := range []string{rec.ID, rec.Ticket.Key, rec.Ticket.Title, rec.Ticket.Repo, rec.Reason} {
		if strings.Contains(strings.ToLower(field), needle) {
			return true
		}
	}
	return rec.PR > 0 && strings.Contains(fmt.Sprintf("#%d", rec.PR), needle)
}
