package page

import (
	"fmt"
	"net/http"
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
	PrevHref      string
	NextHref      string
	Win7dHref     string
	Win30dHref    string
	WinAllHref    string
	ClearHref     string
}

func (p *Page) archive(w http.ResponseWriter, r *http.Request) {
	recs, err := p.Records()
	var problems []string
	if err != nil {
		problems = append(problems, "Some records can't be read: "+err.Error())
	}
	now := p.now()
	v := buildArchiveView(p.Key, now, recs, r.URL.Query(), p.identityMap())
	p.render(w, http.StatusOK, "archive", map[string]any{
		"Key":           p.Key,
		"Now":           now,
		"Setup":         p.Setup != nil,
		"Said":          said(r),
		"Problems":      problems,
		"DoneTotal":     v.DoneTotal,
		"Count7d":       v.Count7d,
		"Count30d":      v.Count30d,
		"CountAll":      v.DoneTotal,
		"Window":        v.Window,
		"State":         v.State,
		"Query":         v.Query,
		"Rows":          v.Rows,
		"MatchingTotal": v.MatchingTotal,
		"Page":          v.Page,
		"TotalPages":    v.TotalPages,
		"PrevHref":      v.PrevHref,
		"NextHref":      v.NextHref,
		"Win7dHref":     v.Win7dHref,
		"Win30dHref":    v.Win30dHref,
		"WinAllHref":    v.WinAllHref,
		"ClearHref":     v.ClearHref,
	})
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

	prevHref := ""
	if pageNum > 1 {
		prevHref = archivePath(key, params.window, params.state, params.rawQuery, pageNum-1)
	}
	nextHref := ""
	if pageNum < totalPages {
		nextHref = archivePath(key, params.window, params.state, params.rawQuery, pageNum+1)
	}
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
		PrevHref:      prevHref,
		NextHref:      nextHref,
		Win7dHref:     archivePath(key, "7d", params.state, params.rawQuery, 1),
		Win30dHref:    archivePath(key, "30d", params.state, params.rawQuery, 1),
		WinAllHref:    archivePath(key, "all", params.state, params.rawQuery, 1),
		ClearHref:     archivePath(key, params.window, "all", "", 1),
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

func archivePath(key, win, state, q string, pageNum int) string {
	v := url.Values{}
	if win != "" {
		v.Set("window", win)
	}
	if state != "" && state != "all" {
		v.Set("state", state)
	}
	if q != "" {
		v.Set("q", q)
	}
	if pageNum > 1 {
		v.Set("page", strconv.Itoa(pageNum))
	}
	base := "/" + key + "/archive"
	if enc := v.Encode(); enc != "" {
		return base + "?" + enc
	}
	return base
}
