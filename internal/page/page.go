// Package page is the orchestrator's page on this machine: what is running
// and queued, each ticket's history and pull request, what its last run
// left, what waits on the owner, and the owner's actions, retry, approve,
// pause and resume.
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
//   - every response forbids scripts, frames and other origins' styles, and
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
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jkjamies/agy-sdlc/internal/queue"
	"github.com/jkjamies/agy-sdlc/internal/store"
	"github.com/jkjamies/agy-sdlc/internal/task"
	"github.com/jkjamies/agy-sdlc/internal/usage"

	_ "embed"
)

// Page serves the page. Every field but Now must be set.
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
	// Left reads what a task's last run left in the worker's outputs, by
	// the task's ID.
	Left func(taskID string) (RunLeft, error)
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

// Action is something the owner asks of the page.
type Action struct {
	Kind string // retry, approve, model, cancel, pause or resume
	ID   string // the record, for retry, approve and model
	// Asked is when the request the page showed was recorded, for approve:
	// a plan asked for since is one the owner hasn't seen.
	Asked string
	// Model is the model picked for the record's runs, for model; empty
	// lets the rules choose again.
	Model string
}

// Kinds are the actions there are.
var Kinds = []string{"retry", "approve", "model", "cancel", "pause", "resume"}

//go:embed page.html
var pageHTML string

//go:embed page.css
var pageCSS string

var (
	tmpl = template.Must(template.New("page").Funcs(template.FuncMap{
		"plain":     plain,
		"short":     short,
		"https":     httpsURL,
		"when":      func(t time.Time) string { return t.Local().Format("Jan 2 15:04") },
		"ago":       Ago,
		"stamp":     func(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) },
		"dur":       dur,
		"style":     func() template.CSS { return template.CSS(pageCSS) },
		"icon":      icon,
		"glyph":     glyph,
		"mark":      mark,
		"nav":       func(key, view string, setup bool) navView { return navView{Key: key, View: view, Setup: setup} },
		"add":       func(a, b int) int { return a + b },
		"thousands": thousands,
		"diff":      diff,
		"seconds":   func(s float64) string { return dur(time.Duration(s * float64(time.Second))) },
	}).Parse(pageHTML))
	// styleHash lets the page's own style in, and no other.
	styleHash = func() string {
		sum := sha256.Sum256([]byte(pageCSS))
		return "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
	}()
)

// ServeHTTP answers a request: the guards first, then the route.
func (p *Page) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Content-Security-Policy", "default-src 'none'; style-src "+styleHash+"; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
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
	case rest == "usage" && (r.Method == http.MethodGet || r.Method == http.MethodHead):
		p.usage(w, r)
	case strings.HasPrefix(rest, "record/") && (r.Method == http.MethodGet || r.Method == http.MethodHead):
		switch id, sub, ok := strings.Cut(strings.TrimPrefix(rest, "record/"), "/"); {
		case !ok:
			p.record(w, r, id)
		case sub == "left":
			p.left(w, r, id)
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
const maxForm = 4 << 10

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
	if (kind == "retry" || kind == "approve" || kind == "model") && !store.ValidID(a.ID) {
		http.Error(w, "no such record", http.StatusBadRequest)
		return
	}
	said, err := p.Act(r.Context(), a)
	if err != nil {
		p.render(w, http.StatusConflict, "result", map[string]any{"Key": p.Key, "Said": err.Error(), "OK": false, "Back": ""})
		return
	}
	p.done(w, r, "", said)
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
	http.Redirect(w, r, "/"+p.Key+"/"+back+"?said="+url.QueryEscape(said), http.StatusSeeOther)
}

// said is what an action that led here said, if one did.
func said(r *http.Request) string {
	s := r.URL.Query().Get("said")
	if len(s) > maxSaid+len("…") {
		return ""
	}
	return s
}

// Row is one record as the page lists it.
type Row struct {
	store.Record
	Running bool // its task is with a worker now
	Waiting int  // its place among the tasks waiting for a worker, from 1
	// Key and Now are the page's, for the row's links and times.
	Key string
	Now time.Time
}

// Can says whether the owner can retry r, approve it, pick its model or
// cancel its task from the page, as the orchestrator would allow it.
func (r Row) Can(kind string) bool {
	switch kind {
	case "retry":
		return (r.State == store.Waiting || r.State == store.Declined) && r.PR == 0
	case "approve":
		return r.State == store.Approval && !r.AskedAt.IsZero() && !r.ApprovedLocally
	case "model":
		return r.State != store.Merged && r.State != store.Closed
	case "cancel":
		// A task queued or running: a new one, or a fix round.
		return (r.State == store.Queued && r.Task.Kind == task.KindNew) || (r.State == store.Fixing && r.Task.Kind == task.KindResolve)
	}
	return false
}

// maxDone is how many finished records the page lists.
const maxDone = 20

func (p *Page) status(w http.ResponseWriter, r *http.Request) {
	recs, err := p.Records()
	var problems []string
	if err != nil {
		problems = append(problems, "Some records can't be read: "+err.Error())
	}
	snap, err := p.Queue()
	if err != nil {
		problems = append(problems, "The queue can't be read: "+err.Error())
	}
	running, waiting := map[string]bool{}, map[string]int{}
	for _, e := range snap.Claimed {
		running[e.TaskID] = true
	}
	for i, e := range snap.Pending {
		waiting[e.TaskID] = i + 1
	}
	var needs, working, open, done []Row
	for _, rec := range recs {
		id := strings.ToLower(rec.Task.ID)
		row := Row{Record: rec, Running: id != "" && running[id], Waiting: waiting[id], Key: p.Key, Now: p.now()}
		switch rec.State {
		case store.Approval, store.Waiting:
			needs = append(needs, row)
		case store.Published:
			open = append(open, row)
		case store.Merged, store.Closed, store.Declined:
			done = append(done, row)
		default:
			working = append(working, row)
		}
	}
	// The newest first: what changed last is what the owner looks for.
	for _, rows := range [][]Row{needs, working, open, done} {
		sort.SliceStable(rows, func(i, j int) bool { return rows[i].Updated.After(rows[j].Updated) })
	}
	if len(done) > maxDone {
		done = done[:maxDone]
	}
	// What serve last found untaken still is, unless a task was taken, the
	// work paused or the queue emptied since it looked.
	passes, untaken := p.Passes(), ""
	if !snap.Paused && len(snap.Pending) > 0 && !snap.Running(p.now()) {
		untaken = passes.Untaken
	}
	p.render(w, http.StatusOK, "status", map[string]any{
		"Key": p.Key, "Now": p.now(), "Passes": passes, "Queue": snap, "Problems": problems, "Setup": p.Setup != nil, "Said": said(r),
		"Untaken": untaken, "Needs": needs, "Working": working, "Open": open, "Done": done,
	})
}

func (p *Page) record(w http.ResponseWriter, r *http.Request, id string) {
	row, ok := p.row(w, r, id)
	if !ok {
		return
	}
	history := slices.Clone(row.History)
	slices.Reverse(history) // the newest first
	p.render(w, http.StatusOK, "record", map[string]any{"Key": p.Key, "Now": p.now(), "Row": row, "History": history, "Said": said(r), "Setup": p.Setup != nil})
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
	snap, _ := p.Queue()
	row := Row{Record: *rec, Key: p.Key, Now: p.now()}
	tid := strings.ToLower(rec.Task.ID)
	for i, e := range snap.Pending {
		if e.TaskID == tid {
			row.Waiting = i + 1
		}
	}
	for _, e := range snap.Claimed {
		row.Running = row.Running || e.TaskID == tid
	}
	return row, true
}

// usage shows what the work used: the last 7 and 30 days, by model and by
// repo, and all time.
func (p *Page) usage(w http.ResponseWriter, r *http.Request) {
	recs, err := p.Records()
	problem := ""
	if err != nil {
		problem = "Some records can't be read, so these sums leave them out: " + err.Error()
	}
	p.render(w, http.StatusOK, "usage", map[string]any{"Key": p.Key, "Now": p.now(), "Setup": p.Setup != nil, "S": usage.Of(recs, p.now()), "Problem": problem})
}

func (p *Page) render(w http.ResponseWriter, code int, name string, data map[string]any) {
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

// navView is what the bar's links need: the view open now, which the bar
// marks as current, and whether there is a setup page to lead to.
type navView struct {
	Key, View string
	Setup     bool
}

// icons are the symbols the page's sprite holds.
var icons = map[string]bool{
	"hand": true, "run": true, "pr": true, "check": true, "x": true, "pause": true, "play": true, "out": true, "retry": true,
	"back": true, "github": true, "ticket": true, "repo": true, "bell": true, "pulse": true, "shield": true, "power": true, "tray": true,
	"plus": true, "stop": true,
}

// icon draws one of the sprite's symbols, as decoration: the words beside
// it say what it means. Only the page's own names are drawn, so nothing a
// ticket says can reach the markup.
func icon(name string) template.HTML {
	if !icons[name] {
		return ""
	}
	return template.HTML(`<svg class="i" aria-hidden="true" focusable="false"><use href="#i-` + name + `"/></svg>`)
}

// glyph is the icon for a record in state s.
func glyph(s store.State) string {
	switch s {
	case store.Approval, store.Waiting:
		return "hand"
	case store.Published:
		return "pr"
	case store.Merged:
		return "check"
	case store.Closed, store.Declined:
		return "x"
	}
	return "run"
}

// mark is the icon for one of doctor's results.
func mark(status string) string {
	switch status {
	case "ok":
		return "check"
	case "warn":
		return "hand"
	}
	return "x"
}

// plain drops what could make text a ticket or the agent wrote look like
// something else on screen: control characters but line breaks and tabs,
// and format characters, such as those that reorder text right to left.
func plain(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, s)
}

// short is plain text cut to n characters, on one line.
func short(n int, s string) string {
	s = strings.Join(strings.Fields(plain(s)), " ")
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n]) + "…"
}

// httpsURL is s when it is an https URL to link to, and empty otherwise.
func httpsURL(s string) string {
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return ""
	}
	return u.String()
}

// dur is a duration to the second, as a person would write it: 2m, not
// 2m0s.
func dur(d time.Duration) string {
	d = d.Round(time.Second)
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour && d%time.Minute == 0:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d%time.Hour == 0:
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return d.String()
}

// thousands is n with its thousands marked, as 198,228.
func thousands(n int64) string {
	s := strconv.FormatInt(n, 10)
	sign := ""
	if strings.HasPrefix(s, "-") {
		sign, s = "-", s[1:]
	}
	var b strings.Builder
	for i, r := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(r)
	}
	return sign + b.String()
}

// Ago says how long before now t was, in the page's words.
func Ago(now, t time.Time) string {
	d := now.Sub(t)
	switch {
	case t.IsZero():
		return "never"
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd ago", int(d.Hours()/24))
	}
}
