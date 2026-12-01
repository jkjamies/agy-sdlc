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
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"html/template"
	"math"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/usage"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"

	_ "embed"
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

// Action is something the owner asks of the page.
type Action struct {
	Kind string // retry, reset, continue, approve, model, cancel, adopt, drop, pause or resume
	ID   string // the record, or pull request reference for adopt
	// Asked is when the request the page showed was recorded, for approve:
	// a plan asked for since is one the owner hasn't seen.
	Asked string
	// Model is the model picked for the record's runs, for model; empty
	// lets the rules choose again.
	Model string
}

// Kinds are the actions there are.
var Kinds = []string{"retry", "reset", "continue", "approve", "model", "cancel", "adopt", "drop", "pause", "resume"}

//go:embed page.html
var pageHTML string

//go:embed page.css
var pageCSS string

//go:embed page.js
var pageJS string

var (
	tmpl = template.Must(template.New("page").Funcs(template.FuncMap{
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
	}).Parse(pageHTML))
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
		case sub == "continue":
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
	if kind == "adopt" {
		a.ID = strings.TrimSpace(a.ID)
	}
	if (kind == "retry" || kind == "reset" || kind == "continue" || kind == "approve" || kind == "model" || kind == "cancel" || kind == "drop") && !store.ValidID(a.ID) {
		http.Error(w, "no such record", http.StatusBadRequest)
		return
	}
	if kind == "adopt" && (a.ID == "" || len(a.ID) > 256) {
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
	said, err := p.Act(r.Context(), Action{Kind: "continue", ID: id})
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

// HydrationInfo summarizes a record's cached Layer 1 native and Layer 2b MCP
// context hydration state for the workflow diagram.
type HydrationInfo struct {
	HasBundle      bool
	NativeDisabled bool
	NativeItems    int
	StagedFiles    int
	TotalLinks     int
	HydratedLinks  int
	LinkWarnings   int
	MCPItems       int
	MCPWarnings    int
	MCPDisabled    bool
	MCPTools       int
}

// Row is one record as the page lists it.
type Row struct {
	store.Record
	Running         bool   // its task is with a worker now
	Done            bool   // its finished task report waits in done/ for the next pass
	DoneTaskID      string // resolved task ID when Done holds
	Spinning        bool   // its step or worker task is actively running now
	ModelActive     bool   // found or triaged, with active model work or live progress
	ModelWaiting    bool   // found or triaged, waiting for a model slot
	ApprovedPending bool   // approved locally while unpaused, waiting for the next pass
	PassLive        bool   // a pass is running while this non-final record is active
	Waiting         int    // its place among the tasks waiting for a worker, from 1
	RetryIn         string // remaining cooldown before automatic retry
	Continuable     bool   // its last run left a saved patch it can continue from
	LiveActive      bool
	LiveText        string
	LiveBudget      string
	LiveDetail      string
	LiveRun         *RunProgress
	LivePlan        *PlanProgress
	Hydration       HydrationInfo
	ProgressProblem string
	// liveLegacyTokens holds legacy token spend preserved across live overlay.
	liveLegacyTokens int64
	// Key and Now are the page's, for the row's links and times.
	Key string
	Now time.Time
}

// DisplayState returns the honest live status label for r without altering the
// persisted store.Record.State or History entries.
func (r Row) DisplayState() string {
	switch r.State {
	case store.Queued:
		if r.Running || (r.LiveActive && r.Spinning && r.Waiting == 0) {
			return "running"
		}
	case store.Fixing:
		if r.Running || (r.LiveActive && r.Spinning && r.Waiting == 0) {
			return "fixing"
		}
	case store.Found:
		if (r.ModelActive || r.LiveActive) && r.Spinning && !r.ModelWaiting {
			if r.LivePlan != nil && isLiveStage(r.LivePlan.Stage, "hydrate", "hydrating") {
				return "hydrating"
			}
			if r.LivePlan != nil && isLiveStage(r.LivePlan.Stage, "plan", "planning") {
				return "planning"
			}
			return "triaging"
		}
	case store.Triaged:
		if (r.ModelActive || r.LiveActive) && r.Spinning && !r.ModelWaiting {
			if r.LivePlan != nil && isLiveStage(r.LivePlan.Stage, "hydrate", "hydrating") {
				return "hydrating"
			}
			return "planning"
		}
	}
	return string(r.State)
}

// DisplayStateClass returns the CSS class token matching DisplayState.
func (r Row) DisplayStateClass() string {
	switch r.DisplayState() {
	case "running", "hydrating", "triaging", "planning":
		return "running"
	default:
		return string(r.State)
	}
}

// HasPlan reports whether r waits for approval with a plan or open questions
// on its page.
func (r Row) HasPlan() bool {
	return r.State == store.Approval && (r.Plan != "" || len(r.Questions) > 0)
}

func (r Row) retryPending() bool {
	return (r.State == store.Queued || r.State == store.Published) && !r.RetryAfter.IsZero()
}

func (r Row) live() bool {
	return r.Running || r.Spinning || r.Waiting > 0 || r.LiveActive || r.ModelActive || r.ModelWaiting || r.ApprovedPending || r.PassLive || r.RetryIn != "" || r.retryPending()
}

// HasWorkerRun reports whether r kept a worker task run.
func (r Row) HasWorkerRun() bool {
	_, ok := r.LastWorkerRun()
	return ok
}

// StageRuns reports how many pre-worker stage turns ran for r.
func (r Row) StageRuns() int {
	n := 0
	for _, run := range r.Runs {
		if run.TaskID == "" {
			n++
		}
	}
	return n
}

// DisplayTokens returns total input and output tokens across r's runs, falling
// back from Total to kept Runs and then r.Tokens while preserving any legacy
// contribution added during live overlay.
func (r Row) DisplayTokens() int64 {
	if t := r.Total.Usage.Input + r.Total.Usage.Output; t > 0 {
		return t + r.liveLegacyTokens
	}
	var sum int64
	for _, run := range r.Runs {
		sum += run.Usage.Input + run.Usage.Output
	}
	if sum > 0 {
		return sum + r.liveLegacyTokens
	}
	return r.Tokens + r.liveLegacyTokens
}

// DisplayReviewStats returns CodeRabbit CLI and PR review telemetry for r,
// falling back from Total to kept Runs and preserving legacy Reviews counts
// that predate ReviewStats.
func (r Row) DisplayReviewStats() task.ReviewStats {
	var sum task.ReviewStats
	if r.Total.ReviewStats.HasActivity() {
		sum = r.Total.ReviewStats
	} else {
		for _, run := range r.Runs {
			sum.Add(run.ReviewStats)
		}
	}
	legacyCLI := r.Total.Reviews
	if legacyCLI == 0 {
		for _, run := range r.Runs {
			legacyCLI += run.Reviews
		}
	}
	if legacyCLI == 0 {
		legacyCLI = r.Reviews
	}
	if sum.CLIReviews < legacyCLI {
		sum.CLIReviews = legacyCLI
	}
	return sum
}

// Can says whether the owner can retry r, reset r to start over, continue it
// from its saved patch, approve it, pick its model, cancel it, drop it or its
// pull request, or re-adopt it from the page, as the orchestrator would allow it.
func (r Row) Can(kind string) bool {
	switch kind {
	case "retry", "reset":
		return (r.State == store.Waiting || r.State == store.Declined) && r.PR == 0
	case "continue":
		return r.State == store.Waiting && r.PR == 0 && r.HasWorkerRun() && !r.Pruned && r.Continuable
	case "approve":
		return r.State == store.Approval && r.HasAsked() && !r.ApprovedLocally
	case "model":
		return r.State != store.Merged && r.State != store.Closed && r.State != store.Dropped
	case "cancel":
		// A task queued or running, or a record waiting on or running triage/planning.
		return r.State == store.Found || r.State == store.Triaged || (r.State == store.Queued && r.Task.Kind == task.KindNew) || (r.State == store.Fixing && r.Task.Kind == task.KindResolve)
	case "drop":
		return !r.State.Final() && r.State != store.Dropped
	case "adopt":
		return r.State == store.Dropped && r.PR > 0
	}
	return false
}

// maxDone is how many finished records the main status board lists inline.
const maxDone = 20

// archivePageSize is how many finished records each archive page shows.
const archivePageSize = 50

func isFinishedState(s store.State) bool {
	return s == store.Merged || s == store.Closed || s == store.Declined
}

func activeTaskID(rec store.Record, snap queue.Snapshot) string {
	pending := make([]string, len(snap.Pending))
	for i, e := range snap.Pending {
		pending[i] = strings.ToLower(e.TaskID)
	}
	claimed := make([]string, len(snap.Claimed))
	for i, e := range snap.Claimed {
		claimed[i] = strings.ToLower(e.TaskID)
	}
	done := make([]string, len(snap.Done))
	for i, e := range snap.Done {
		done[i] = strings.ToLower(e.TaskID)
	}
	return activeTaskIDWithDone(rec.ID, rec.Task.ID, rec.PR, rec.Ticket.Repo, rec.State == store.Fixing, pending, claimed, done)
}

func (p *Page) buildRow(rec store.Record, snap queue.Snapshot, qerr error) Row {
	row := Row{Record: rec, Key: p.Key, Now: p.now()}
	if rec.State == store.Waiting && rec.PR == 0 && row.HasWorkerRun() && !rec.Pruned {
		row.Continuable = p.CanContinue == nil || p.CanContinue(rec)
	}
	resolvedID := rec.Task.ID
	if rec.State == store.Queued || rec.State == store.Fixing {
		if id := activeTaskID(rec, snap); id != "" {
			resolvedID = id
		}
	}
	if tid := strings.ToLower(resolvedID); tid != "" {
		for i, e := range snap.Pending {
			if e.TaskID == tid {
				row.Waiting = i + 1
			}
		}
		for _, e := range snap.Claimed {
			row.Running = row.Running || e.TaskID == tid
		}
		if !row.Running && row.Waiting == 0 && (rec.State == store.Queued || rec.State == store.Fixing) {
			for _, e := range snap.Done {
				if e.TaskID == tid {
					row.Done = true
					row.DoneTaskID = resolvedID
					break
				}
			}
		}
	}
	canCooldown := !row.Running && !row.Done && row.Waiting == 0 && (rec.State == store.Queued || rec.State == store.Published)
	if canCooldown {
		row.RetryIn = RetryCooldown(row.Now, rec.RetryAfter)
	}
	switch rec.State {
	case store.Queued, store.Fixing:
		row.Spinning = row.Running || (row.Done && !snap.Paused && qerr == nil)
		if !row.Done && row.RetryIn == "" && p.Progress != nil && resolvedID != "" && (row.Running || (rec.RetryAfter.IsZero() && row.Waiting == 0)) {
			prog, found, perr := p.Progress(resolvedID)
			if perr != nil {
				row.ProgressProblem = "Live run progress can't be read: " + perr.Error()
			} else if found {
				cp := prog
				row.LiveRun = &cp
				row.LiveActive = true
				row.LiveText, row.LiveBudget, row.LiveDetail = FormatRunSummary(row.Now, prog)
				if row.Running || !snap.Paused {
					row.Spinning = true
				}
			}
		}
	case store.Approval:
		row.ApprovedPending = rec.ApprovedLocally && !snap.Paused && qerr == nil
	case store.Planned, store.Verified:
		row.Spinning = !snap.Paused && qerr == nil
	case store.Found, store.Triaged:
		if p.PlanProgress != nil {
			pp, found, perr := p.PlanProgress(rec.ID)
			if perr != nil {
				row.ProgressProblem = "Live planning progress can't be read: " + perr.Error()
			} else if found {
				cp := pp
				row.LivePlan = &cp
				row.LiveActive = true
				row.LiveText, row.LiveBudget = FormatPlanSummary(row.Now, pp)
			}
		}
		p.setModelStatus(&row, snap, qerr)
	}
	return row
}

const (
	liveClockSkew         = time.Hour
	maxPageRunSeconds     = 24 * 60 * 60
	maxPageReviewFindings = 1000
)

// overlayLiveRun projects an active live worker progress snapshot onto a cloned
// Runs slice on row so /record/<id>'s Runs table and DisplayTokens match
// /record/<id>/left's live progress between orchestrator passes.
func overlayLiveRun(row *Row, prog RunProgress) {
	taskID := prog.TaskID
	if taskID == "" {
		taskID = row.Task.ID
	}
	if taskID == "" {
		return
	}
	if prog.TaskID != "" && row.Task.ID != "" && !strings.EqualFold(prog.TaskID, row.Task.ID) {
		return
	}
	if !row.Task.Issued.IsZero() && !prog.Issued.IsZero() && !prog.Issued.Equal(row.Task.Issued) {
		return
	}
	if !row.Task.Issued.IsZero() && prog.Issued.IsZero() {
		if (!prog.StartedAt.IsZero() && prog.StartedAt.Before(row.Task.Issued)) || (!prog.UpdatedAt.IsZero() && prog.UpdatedAt.Before(row.Task.Issued)) {
			return
		}
	}
	if !prog.UpdatedAt.IsZero() && prog.UpdatedAt.After(row.Now.Add(liveClockSkew)) {
		return
	}
	if prog.Stage == string(task.StageCloning) || prog.Stage == string(task.StageSetup) {
		return
	}
	postAgent := prog.Stage == string(task.StageChecks) || prog.Stage == string(task.StageReview)
	hasActivity := len(prog.Rounds) > 0 || prog.TotalTokens > 0 || hasNonZeroUsage(prog.Usage) || prog.RoundTokens > 0 || hasNonZeroUsage(prog.RoundUsage) || prog.StepIndex != nil || prog.StepTool != "" || prog.StepBreadcrumb != ""
	if !postAgent && !hasActivity {
		return
	}
	b := row.Task.Budget
	spend := 2 * b.Tokens()
	u := clampPageUsage(prog.Usage, spend)
	tokens := min(max(prog.TotalTokens, 0), spend)
	rounds := min(max(max(prog.Round, len(prog.Rounds)), 0), b.MaxRounds())
	agentSec := clampPageSeconds(prog.AgentSeconds)
	checkSec := clampPageSeconds(prog.CheckSeconds)
	reviewSec := clampPageSeconds(prog.ReviewSeconds)
	if len(prog.Rounds) > 0 && (u == (task.Usage{}) || agentSec == 0 || checkSec == 0 || reviewSec == 0) {
		ru, rt, ra, rc, rr := sumPageProgressRounds(prog.Rounds, b)
		if u == (task.Usage{}) {
			u = ru
			if tokens == 0 {
				tokens = rt
			}
		}
		if agentSec == 0 {
			agentSec = ra
		}
		if checkSec == 0 {
			checkSec = rc
		}
		if reviewSec == 0 {
			reviewSec = rr
		}
	}
	if tokens == 0 && (u.Input > 0 || u.Output > 0) {
		tokens = min(u.Input+u.Output, spend)
	}
	reviews := min(max(prog.ReviewsUsed, 0), b.Reviews())
	rs := clampPageReviewStats(prog.ReviewStats, reviews, b)
	at := prog.UpdatedAt
	if at.IsZero() || at.After(row.Now) {
		at = row.Now
	}
	issued := prog.Issued
	if issued.IsZero() {
		issued = row.Task.Issued
	}
	if issued.IsZero() {
		issued = prog.StartedAt
	}
	stage := "run"
	if row.State == store.Fixing || row.Task.Kind == task.KindResolve {
		stage = "fix"
	}
	mode := cutPage(plain(prog.Mode), 40)
	if mode == "" {
		mode = cutPage(plain(row.Task.PassMode()), 40)
	}
	model := task.Model{
		ID:     cutPage(plain(prog.Model.ID), 100),
		Label:  cutPage(plain(prog.Model.Label), 100),
		Effort: cutPage(plain(prog.Model.Effort), 40),
	}
	if model.ID == "" && row.Task.Budget.Model != "" {
		model.ID = cutPage(plain(row.Task.Budget.Model), 100)
	}
	stageLabel := cutPage(plain(prog.Stage), 20)
	if stageLabel == "" {
		stageLabel = string(task.StageAgent)
	}
	liveRun := store.Run{
		TaskID:        taskID,
		Issued:        issued,
		FinishedAt:    at,
		InProgress:    true,
		Outcome:       "running (" + stageLabel + ")",
		Model:         model,
		Rounds:        rounds,
		Tokens:        tokens,
		Usage:         u,
		Reviews:       reviews,
		ReviewStats:   rs,
		Stage:         stage,
		Mode:          mode,
		Why:           cutPage(plain(row.ModelWhy), 200),
		AgentSeconds:  agentSec,
		CheckSeconds:  checkSec,
		ReviewSeconds: reviewSec,
	}
	priorTotal := row.Total.Usage.Input + row.Total.Usage.Output
	var priorRunsStructured int64
	var prevMatchTokens int64
	var prevMatchIn, prevMatchOut int64
	for _, existing := range row.Runs {
		if existing.TaskID != "" && !existing.Issued.IsZero() && strings.EqualFold(existing.TaskID, liveRun.TaskID) && existing.Issued.Equal(liveRun.Issued) {
			if !existing.InProgress {
				return
			}
			prevMatchTokens = max(existing.Tokens, 0)
			prevMatchIn = max(existing.Usage.Input, 0)
			prevMatchOut = max(existing.Usage.Output, 0)
			continue
		}
		priorRunsStructured += existing.Usage.Input + existing.Usage.Output
	}
	row.Runs = slices.Clone(row.Runs)
	row.UpsertRun(liveRun)
	afterTotal := row.Total.Usage.Input + row.Total.Usage.Output
	mergedStructured := max(prevMatchIn, liveRun.Usage.Input) + max(prevMatchOut, liveRun.Usage.Output)
	mergedTokens := max(prevMatchTokens, liveRun.Tokens)
	liveUnattributed := max(mergedTokens-mergedStructured, 0)
	switch {
	case priorTotal > 0:
		row.liveLegacyTokens = liveUnattributed
	case afterTotal > 0:
		if priorRunsStructured > 0 {
			row.liveLegacyTokens = priorRunsStructured + liveUnattributed
		} else {
			row.liveLegacyTokens = max(row.Tokens-prevMatchTokens, 0) + liveUnattributed
		}
	case priorRunsStructured > 0 || mergedStructured > 0:
		row.liveLegacyTokens = liveUnattributed
	default:
		row.liveLegacyTokens = max(liveRun.Tokens-prevMatchTokens, 0)
	}
}

func sumPageProgressRounds(rounds []RoundSummary, b task.Budget) (u task.Usage, tokens int64, agentSec, checkSec, reviewSec float64) {
	spend := 2 * b.Tokens()
	kept := rounds[:min(len(rounds), b.MaxRounds())]
	for _, rd := range kept {
		ru := clampPageUsage(rd.Usage, spend)
		u.Input += ru.Input
		u.Output += ru.Output
		u.Thinking += ru.Thinking
		u.CacheRead += ru.CacheRead
		tokens += min(max(rd.Tokens, 0), spend)
		agentSec += clampPageSeconds(rd.AgentSeconds)
		for _, c := range rd.Checks {
			checkSec += clampPageSeconds(c.Took.Seconds())
		}
		if rd.Review != nil {
			reviewSec += clampPageSeconds(rd.Review.Seconds)
		}
	}
	u = clampPageUsage(u, spend)
	tokens = min(tokens, spend)
	return u, tokens, clampPageSeconds(agentSec), clampPageSeconds(checkSec), clampPageSeconds(reviewSec)
}

func clampPageUsage(u task.Usage, spend int64) task.Usage {
	in := min(max(u.Input, 0), spend)
	out := min(max(u.Output, 0), spend)
	if out > spend-in {
		out = spend - in
	}
	return task.Usage{
		Input:     in,
		Output:    out,
		Thinking:  min(max(u.Thinking, 0), spend),
		CacheRead: min(max(u.CacheRead, 0), 100*spend),
	}
}

func clampPageSeconds(s float64) float64 {
	if math.IsNaN(s) || math.IsInf(s, 0) || s < 0 {
		return 0
	}
	return min(s, maxPageRunSeconds)
}

func clampPageReviewStats(rs task.ReviewStats, reviews int, b task.Budget) task.ReviewStats {
	capFindings := max(b.Reviews(), 1) * maxPageReviewFindings
	return task.ReviewStats{
		CLIReviews: reviews,
		Critical:   min(max(rs.Critical, 0), capFindings),
		Major:      min(max(rs.Major, 0), capFindings),
		Minor:      min(max(rs.Minor, 0), capFindings),
		Nitpick:    min(max(rs.Nitpick, 0), capFindings),
		Accepted:   min(max(rs.Accepted, 0), capFindings),
		Rejected:   min(max(rs.Rejected, 0), capFindings),
		Escalated:  min(max(rs.Escalated, 0), capFindings),
	}
}

func cutPage(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

func (p *Page) setModelStatus(row *Row, snap queue.Snapshot, qerr error) {
	if snap.Paused || qerr != nil {
		return
	}
	if row.LiveActive || (p.ModelInFlight != nil && p.ModelInFlight(row.ID)) {
		row.ModelActive = true
		row.Spinning = true
		return
	}
	if p.ModelWaiting != nil && p.ModelWaiting(row.ID) {
		row.ModelWaiting = true
		return
	}
	row.Spinning = true
}

func hasLiveRow(rows []Row) bool {
	for _, r := range rows {
		if r.live() {
			return true
		}
	}
	return false
}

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
	if row.LiveRun != nil {
		overlayLiveRun(&row, *row.LiveRun)
	}
	history := slices.Clone(row.History)
	slices.Reverse(history) // the newest first
	liveRefresh := row.live()
	p.render(w, http.StatusOK, "record", map[string]any{
		"Key": p.Key, "Now": p.now(), "Row": row, "History": history, "Said": said(r), "Setup": p.Setup != nil, "LiveRefresh": liveRefresh,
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
	"plus": true, "stop": true, "sun": true, "moon": true, "star": true, "search": true, "skip": true, "dot": true,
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
	case store.Closed, store.Declined, store.Dropped:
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

// RetryCooldown formats how long remains until after at now, or returns ""
// when after is zero or not in the future.
func RetryCooldown(now, after time.Time) string {
	if after.IsZero() || !after.After(now) {
		return ""
	}
	return dur(max(after.Sub(now), time.Second))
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
