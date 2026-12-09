// Package page is the orchestrator's page on this machine: what is running
// and queued, each ticket's history and pull request, what its last run
// left, what waits on the owner, and the owner's actions, retry, reset,
// continue, approve, pause and resume.
//
// It keeps no state of its own. It reads the task table, the queue and,
// through Left, the worker's outputs, and hands each action to whoever
// serves it, which applies it between passes.
//
// Only this machine reaches it, and only through the key in its link:
//   - it listens on a loopback address, which the caller checks;
//   - every path starts with the key, compared in constant time, and
//     anything else is not found;
//   - it answers to its own address alone, so a site whose name a rebinding
//     DNS points at 127.0.0.1 gets nothing, cookies or not, since there are
//     none;
//   - an action is a POST from the page itself, by its Origin and
//     Sec-Fetch-Site where the browser sends them;
//   - every response forbids frames and other origins' scripts and styles, and
//     sends a referrer to the page's own origin alone, so the key never
//     leaves in a Referer header. No referrer at all would cost the
//     actions: under it a browser sends a form's POST with Origin: null,
//     even to the page itself. The header alone sets it: a browser takes a
//     <meta name="referrer"> in the page's HTML in the header's place.
//
// Everything a ticket, a model or the agent wrote is data: html/template
// escapes it, format characters that could reorder it on screen are
// dropped, and only https links are made links.
package page

import (
	"cmp"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/base64"
	"fmt"
	"html/template"
	"io/fs"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/usage"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
)

// Page serves the page. Every field but CanContinue, ModelWaiting, ModelInFlight, Progress, PlanProgress, Hydration, TaskPasses, Setup and Now must be set.
type Page struct {
	// Key starts every path: the page is at /<Key>/.
	Key string
	// Addr is the host and port the page is served at, such as
	// 127.0.0.1:8249: the only Host it answers to.
	Addr    string
	Records func() ([]store.Record, error)
	Queue   func() (queue.Snapshot, error)
	Passes  func() Passes
	// Act applies an action and says what came of it, or why it couldn't.
	Act func(ctx context.Context, a Action) (string, error)
	// CanContinue reports whether a waiting record has a saved patch for its
	// current scope; nil allows any unpruned waiting record with a run.
	CanContinue func(store.Record) bool
	// ModelWaiting reports whether a record is waiting for a free slot in a
	// full model pool; nil assumes capacity is available.
	ModelWaiting func(id string) bool
	// ModelInFlight reports whether a record currently has an active model
	// pool job running; nil assumes no in-flight pool signal is available.
	ModelInFlight func(id string) bool
	// Progress reads live in-flight worker progress by task ID.
	Progress func(taskID string) (RunProgress, bool, error)
	// PlanProgress reads live route, triage or planning progress by record ID.
	PlanProgress func(recordID string) (PlanProgress, bool, error)
	// Hydration reads a record's cached Layer 1 native and Layer 2b MCP
	// hydration summary by record ID.
	Hydration func(recordID string) (HydrationInfo, error)
	// Left reads what a task's last run left in the worker's outputs, by
	// the task's ID.
	Left func(taskID string) (RunLeft, error)
	// TaskPasses reads archived completed worker passes for a task ID.
	TaskPasses func(taskID string) ([]PassLeft, error)
	// Setup is the setup page's; nil leaves the page out.
	Setup *Setup
	Now   func() time.Time
}

// Passes is how the orchestrator's passes stand.
type Passes struct {
	Every   time.Duration // the time between passes
	Last    time.Time     // when the last pass began; zero before the first
	Took    time.Duration // how long the last finished pass took
	Running bool          // a pass is running now
	Errors  []string      // what the last finished pass couldn't do
	Tasks   bool          // this process runs the tasks too, with --shared-user
	// Untaken, when set, says tasks have waited a while with nothing taking
	// them, and what to do about it.
	Untaken string
}

// Action kinds accepted by the board and setup handlers.
const (
	ActionRetry       = "retry"
	ActionReset       = "reset"
	ActionContinue    = "continue"
	ActionApprove     = "approve"
	ActionModel       = "model"
	ActionPauseRecord = "pause-record"
	ActionCancel      = "cancel"
	ActionAdopt       = "adopt"
	ActionDrop        = "drop"
	ActionPause       = "pause"
	ActionResume      = "resume"
	ActionScheduleRun = "schedule-run"
)

// Action is something the owner asks of the page.
type Action struct {
	Kind string // ActionRetry, ActionReset, ActionContinue, ActionApprove, ActionModel, ActionPauseRecord, ActionCancel, ActionAdopt, ActionDrop, ActionPause, or ActionResume
	ID   string // the record, or pull request reference for adopt
	// Asked is when the request the page showed was recorded, for approve:
	// a plan asked for since is one the owner hasn't seen.
	Asked string
	// Model is the model picked for the record's runs, for model; empty
	// lets the rules choose again.
	Model string
}

// Kinds are the actions there are.
var Kinds = []string{ActionRetry, ActionReset, ActionContinue, ActionApprove, ActionModel, ActionPauseRecord, ActionCancel, ActionAdopt, ActionDrop, ActionPause, ActionResume}

//go:embed templates/*.html
var templatesFS embed.FS

//go:embed styles/*.css
var stylesFS embed.FS

//go:embed page.js
var pageJS string

var styleFiles = []string{
	"styles/base.css",
	"styles/board.css",
	"styles/record.css",
	"styles/left.css",
	"styles/workflow.css",
	"styles/setup.css",
	"styles/hydrator_mcp.css",
}

var templateFuncs = template.FuncMap{
	"plain":      plain,
	"short":      short,
	"https":      httpsURL,
	"when":       func(t time.Time) string { return t.Local().Format("Jan 2 15:04") },
	"ago":        Ago,
	"dur":        dur,
	"style":      func() template.CSS { return template.CSS(pageCSS) },
	"script":     func() template.JS { return template.JS(pageJS) },
	"icon":       icon,
	"glyph":      glyph,
	"mark":       mark,
	"nav":        func(key, view string, setup bool) navView { return navView{Key: key, View: view, Setup: setup} },
	"add":        func(a, b int) int { return a + b },
	"thousands":  thousands,
	"cacheReads": formatCacheReads,
	"diff":       diff,
	"seconds":    func(s float64) string { return dur(time.Duration(s * float64(time.Second))) },
}

func loadPageCSS(fsys fs.FS, files []string) (string, error) {
	var b strings.Builder
	needNL := false
	for _, name := range files {
		raw, err := fs.ReadFile(fsys, name)
		if err != nil {
			return "", fmt.Errorf("read %s: %w", name, err)
		}
		if len(raw) == 0 {
			continue
		}
		if needNL {
			b.WriteByte('\n')
		}
		b.Write(raw)
		needNL = raw[len(raw)-1] != '\n'
	}
	return b.String(), nil
}

func parseTemplates(fsys fs.FS, cssErr error) (*template.Template, error) {
	if cssErr != nil {
		return nil, cssErr
	}
	return template.New("page").Funcs(templateFuncs).ParseFS(fsys, "templates/*.html")
}

var (
	pageCSS, pageCSSErr = loadPageCSS(stylesFS, styleFiles)
	// tmpl parses every embedded view and partial template once at startup.
	tmpl = template.Must(parseTemplates(templatesFS, pageCSSErr))
	// styleHash and scriptHash let the page's own style and script in, and
	// no other.
	styleHash  = cspHash(pageCSS)
	scriptHash = cspHash(pageJS)
)

func cspHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
}

// ServeHTTP answers a request: the guards first, then the route.
func (p *Page) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Content-Security-Policy", "default-src 'none'; style-src "+styleHash+"; script-src "+scriptHash+"; connect-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
	h.Set("X-Frame-Options", "DENY")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "same-origin")
	h.Set("Cache-Control", "no-store")
	if r.Host != p.Addr {
		http.Error(w, "this page answers to its own address only", http.StatusForbidden)
		return
	}
	rest, ok := p.unlock(r.URL.Path)
	if !ok {
		msg := "404 page not found"
		if r.URL.Path == "/" {
			// The owner, most likely, who came by the address alone.
			msg = "This page opens with its link, which agy-orchestrator page opens."
		}
		http.Error(w, msg, http.StatusNotFound)
		return
	}
	if p.setupRoute(w, r, rest) {
		return
	}
	switch {
	case rest == "" && (r.Method == http.MethodGet || r.Method == http.MethodHead):
		p.status(w, r)
	case rest == "archive" && (r.Method == http.MethodGet || r.Method == http.MethodHead):
		p.archive(w, r)
	case rest == "usage" && (r.Method == http.MethodGet || r.Method == http.MethodHead):
		p.usage(w, r)
	case strings.HasPrefix(rest, "record/"):
		switch id, sub, hasSub := strings.Cut(strings.TrimPrefix(rest, "record/"), "/"); {
		case !hasSub && (r.Method == http.MethodGet || r.Method == http.MethodHead):
			p.record(w, r, id)
		case sub == "left" && (r.Method == http.MethodGet || r.Method == http.MethodHead):
			p.left(w, r, id)
		case sub == ActionContinue:
			if r.Method != http.MethodPost {
				w.Header().Set("Allow", http.MethodPost)
				http.Error(w, "an action is a POST from the page", http.StatusMethodNotAllowed)
				return
			}
			p.recordContinue(w, r, id)
		default:
			http.NotFound(w, r)
		}
	case slices.Contains(Kinds, rest):
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			http.Error(w, "an action is a POST from the page", http.StatusMethodNotAllowed)
			return
		}
		p.act(w, r, rest)
	default:
		http.NotFound(w, r)
	}
}

// unlock checks the key at the start of path, and returns what follows it.
func (p *Page) unlock(path string) (string, bool) {
	key, rest, _ := strings.Cut(strings.TrimPrefix(path, "/"), "/")
	if p.Key == "" || subtle.ConstantTimeCompare([]byte(key), []byte(p.Key)) != 1 {
		return "", false
	}
	return rest, true
}

// fromPage reports whether a POST came from the page itself, by what the
// browser says of it: its Origin, and Sec-Fetch-Site, where it sends them.
func (p *Page) fromPage(r *http.Request) bool {
	if o := r.Header.Get("Origin"); o != "" && o != "http://"+p.Addr {
		return false
	}
	if s := r.Header.Get("Sec-Fetch-Site"); s != "" && s != "same-origin" {
		return false
	}
	return true
}

// maxForm bounds an action's form: an ID, and nothing more.
const (
	maxForm       = 4 << 10
	maxAdoptIDLen = 256
)

func (p *Page) act(w http.ResponseWriter, r *http.Request, kind string) {
	if !p.fromPage(r) {
		http.Error(w, "an action must come from the page itself", http.StatusForbidden)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxForm)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "the action's form can't be read", http.StatusBadRequest)
		return
	}
	a := Action{Kind: kind, ID: r.PostForm.Get("id"), Asked: r.PostForm.Get("asked"), Model: strings.TrimSpace(r.PostForm.Get("model"))}
	if kind == ActionAdopt {
		a.ID = strings.TrimSpace(a.ID)
	}
	if (kind == ActionRetry || kind == ActionReset || kind == ActionContinue || kind == ActionApprove || kind == ActionModel || kind == ActionPauseRecord || kind == ActionCancel || kind == ActionDrop) && !store.ValidID(a.ID) {
		http.Error(w, "no such record", http.StatusBadRequest)
		return
	}
	if kind == ActionAdopt && (a.ID == "" || len(a.ID) > maxAdoptIDLen) {
		http.Error(w, "no such pull request or record", http.StatusBadRequest)
		return
	}
	said, err := p.Act(r.Context(), a)
	if err != nil {
		p.render(w, http.StatusConflict, "result", map[string]any{"Key": p.Key, "Said": err.Error(), "OK": false, "Back": ""})
		return
	}
	p.done(w, r, "", said)
}

func (p *Page) recordContinue(w http.ResponseWriter, r *http.Request, id string) {
	if !p.fromPage(r) {
		http.Error(w, "an action must come from the page itself", http.StatusForbidden)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxForm)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "the action's form can't be read", http.StatusBadRequest)
		return
	}
	formID := r.PostForm.Get("id")
	if !store.ValidID(id) || (formID != "" && !strings.EqualFold(formID, id)) {
		http.Error(w, "no such record", http.StatusBadRequest)
		return
	}
	said, err := p.Act(r.Context(), Action{Kind: ActionContinue, ID: id})
	if err != nil {
		p.render(w, http.StatusConflict, "result", map[string]any{"Key": p.Key, "Said": err.Error(), "OK": false, "Back": "record/" + id})
		return
	}
	p.done(w, r, "record/"+id, said)
}

// maxSaid bounds what an action's answer carries to the page it leads back
// to.
const maxSaid = 500

// done leads back to the page at back, with what was said, so reloading it
// shows the page rather than doing the action again.
func (p *Page) done(w http.ResponseWriter, r *http.Request, back, said string) {
	if len(said) > maxSaid {
		said = strings.ToValidUTF8(said[:maxSaid], "") + "…"
	}
	sep := "?"
	if strings.Contains(back, "?") {
		sep = "&"
	}
	http.Redirect(w, r, "/"+p.Key+"/"+back+sep+"said="+url.QueryEscape(said), http.StatusSeeOther)
}

// said is what an action that led here said, if one did.
func said(r *http.Request) string {
	s := r.URL.Query().Get("said")
	if len(s) > maxSaid+len("…") {
		return ""
	}
	return s
}

// maxDone is how many finished records the main status board lists inline.
const maxDone = 20

// archivePageSize is how many finished records each archive page shows.
const archivePageSize = 50

func (p *Page) status(w http.ResponseWriter, r *http.Request) {
	recs, err := p.Records()
	var problems []string
	if err != nil {
		problems = append(problems, "Some records can't be read: "+err.Error())
	}
	snap, qerr := p.Queue()
	if qerr != nil {
		problems = append(problems, "The queue can't be read: "+qerr.Error())
	}
	now := p.now()
	cutoff7d := now.AddDate(0, 0, -7)
	var needs, working, open, done []Row
	doneTotal := 0
	for _, rec := range recs {
		row := p.buildRow(rec, snap, qerr)
		switch {
		case rec.State == store.Approval || rec.State == store.Waiting || usage.DroppedFromNeeds(rec):
			needs = append(needs, row)
		case rec.State == store.Published || rec.State == store.Dropped:
			open = append(open, row)
		case isFinishedState(rec.State):
			doneTotal++
			if !rec.Updated.Before(cutoff7d) {
				done = append(done, row)
			}
		default:
			working = append(working, row)
		}
	}
	// The newest first: what changed last is what the owner looks for.
	for _, rows := range [][]Row{needs, working, open, done} {
		sort.SliceStable(rows, func(i, j int) bool { return rows[i].Updated.After(rows[j].Updated) })
	}
	doneRecentTotal := len(done)
	if len(done) > maxDone {
		done = done[:maxDone]
	}
	// What serve last found untaken still is, unless a task was taken, the
	// work paused or the queue emptied since it looked.
	passes, untaken := p.Passes(), ""
	if !snap.Paused && len(snap.Pending) > 0 && !snap.Running(now) {
		untaken = passes.Untaken
	}
	liveRefresh := passes.Running || len(snap.Pending) > 0 || len(snap.Claimed) > 0 || (!snap.Paused && len(snap.Done) > 0) || hasLiveRow(working) || hasLiveRow(open) || hasLiveRow(needs)
	p.render(w, http.StatusOK, "status", map[string]any{
		"Key": p.Key, "Now": now, "Passes": passes, "Queue": snap, "Problems": problems, "Setup": p.Setup != nil, "Said": said(r),
		"Untaken": untaken, "Needs": needs, "Working": working, "Open": open, "Done": done, "DoneRecentTotal": doneRecentTotal, "DoneTotal": doneTotal, "LiveRefresh": liveRefresh,
	})
}

func (p *Page) archive(w http.ResponseWriter, r *http.Request) {
	recs, err := p.Records()
	var problems []string
	if err != nil {
		problems = append(problems, "Some records can't be read: "+err.Error())
	}
	now := p.now()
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
		finished = append(finished, Row{Record: rec, Key: p.Key, Now: now})
	}
	sort.SliceStable(finished, func(i, j int) bool { return finished[i].Updated.After(finished[j].Updated) })
	doneTotal := len(finished)

	win := r.URL.Query().Get("window")
	switch win {
	case "7d", "30d", "all":
	default:
		win = "30d"
		if count30d == 0 && doneTotal > 0 {
			win = "all"
		}
	}

	stateFilter := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("state")))
	switch stateFilter {
	case "merged", "closed", "declined":
	default:
		stateFilter = "all"
	}

	rawQuery := strings.TrimSpace(r.URL.Query().Get("q"))
	needle := strings.ToLower(rawQuery)

	var matching []Row
	for _, row := range finished {
		if win == "7d" && row.Updated.Before(cutoff7d) {
			continue
		}
		if win == "30d" && row.Updated.Before(cutoff30d) {
			continue
		}
		if stateFilter != "all" && string(row.State) != stateFilter {
			continue
		}
		if needle != "" && !archiveMatchesQuery(row.Record, needle) {
			continue
		}
		matching = append(matching, row)
	}

	matchingTotal := len(matching)
	totalPages := max(1, (matchingTotal+archivePageSize-1)/archivePageSize)
	pageNum := 1
	if n, perr := strconv.Atoi(r.URL.Query().Get("page")); perr == nil && n > 1 {
		pageNum = min(n, totalPages)
	}
	start := (pageNum - 1) * archivePageSize
	end := min(start+archivePageSize, matchingTotal)
	pageRows := matching[start:end]

	prevHref := ""
	if pageNum > 1 {
		prevHref = archivePath(p.Key, win, stateFilter, rawQuery, pageNum-1)
	}
	nextHref := ""
	if pageNum < totalPages {
		nextHref = archivePath(p.Key, win, stateFilter, rawQuery, pageNum+1)
	}

	p.render(w, http.StatusOK, "archive", map[string]any{
		"Key":           p.Key,
		"Now":           now,
		"Setup":         p.Setup != nil,
		"Said":          said(r),
		"Problems":      problems,
		"DoneTotal":     doneTotal,
		"Count7d":       count7d,
		"Count30d":      count30d,
		"CountAll":      doneTotal,
		"Window":        win,
		"State":         stateFilter,
		"Query":         rawQuery,
		"Rows":          pageRows,
		"MatchingTotal": matchingTotal,
		"Page":          pageNum,
		"TotalPages":    totalPages,
		"PrevHref":      prevHref,
		"NextHref":      nextHref,
		"Win7dHref":     archivePath(p.Key, "7d", stateFilter, rawQuery, 1),
		"Win30dHref":    archivePath(p.Key, "30d", stateFilter, rawQuery, 1),
		"WinAllHref":    archivePath(p.Key, "all", stateFilter, rawQuery, 1),
		"ClearHref":     archivePath(p.Key, win, "all", "", 1),
	})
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

func (p *Page) record(w http.ResponseWriter, r *http.Request, id string) {
	row, ok := p.row(w, r, id)
	if !ok {
		return
	}
	var addressing []addressingRow
	if row.LiveRun != nil {
		overlayLiveRun(&row, *row.LiveRun)
		addressing = buildAddressingRows(cmp.Or(row.LiveRun.TaskID, row.ID), row.LiveRun.Addressing)
	}
	history := slices.Clone(row.History)
	slices.Reverse(history) // the newest first
	liveRefresh := row.live()
	p.render(w, http.StatusOK, "record", map[string]any{
		"Key": p.Key, "Now": p.now(), "Row": row, "History": history, "Addressing": addressing, "Said": said(r), "Setup": p.Setup != nil, "LiveRefresh": liveRefresh,
	})
}

// row finds record id, with where its task stands, or answers that there
// is none.
func (p *Page) row(w http.ResponseWriter, r *http.Request, id string) (Row, bool) {
	if !store.ValidID(id) {
		http.NotFound(w, r)
		return Row{}, false
	}
	recs, err := p.Records()
	var rec *store.Record
	for i := range recs {
		if strings.EqualFold(recs[i].ID, id) {
			rec = &recs[i]
		}
	}
	if rec == nil {
		if err != nil {
			http.Error(w, "the records can't be read", http.StatusInternalServerError)
			return Row{}, false
		}
		http.NotFound(w, r)
		return Row{}, false
	}
	snap, qerr := p.Queue()
	row := p.buildRow(*rec, snap, qerr)
	if !snap.Paused && qerr == nil && p.Passes != nil && p.Passes().Running && !rec.State.Final() && rec.State != store.Dropped {
		row.PassLive = true
	}
	return row, true
}

// usage shows what the work used: the last 7 and 30 days and all time, by
// model, by repo and by stage.
func (p *Page) usage(w http.ResponseWriter, r *http.Request) {
	recs, err := p.Records()
	problem := ""
	if err != nil {
		problem = "Some records can't be read, so these sums leave them out: " + err.Error()
	}
	p.render(w, http.StatusOK, "usage", map[string]any{"Key": p.Key, "Now": p.now(), "Setup": p.Setup != nil, "S": usage.Of(recs, p.now()), "Problem": problem})
}

func (p *Page) render(w http.ResponseWriter, code int, name string, data map[string]any) {
	if name == "setup" {
		// Only a GET asks for a repo search or the full list; every other
		// render of setup lists the repos set up.
		for k, v := range map[string]any{"AllRepos": false, "Query": ""} {
			if _, ok := data[k]; !ok {
				data[k] = v
			}
		}
	}
	var b strings.Builder
	if err := tmpl.ExecuteTemplate(&b, name, data); err != nil {
		http.Error(w, "the page can't be shown: "+err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(code)
	_, _ = w.Write([]byte(b.String()))
}

func (p *Page) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}
