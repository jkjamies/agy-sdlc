package page

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

func TestLiveProgressPalettesAndGentleRefreshInABrowser(t *testing.T) {
	browser := requireChrome(t)
	f := newFixture()
	liveRec := record("KW-10", store.Queued, "Live budget gauges", "queued")
	liveRec.Runs = []store.Run{{TaskID: "KW-10", FinishedAt: now.Add(-time.Hour), Outcome: "needs_human", Rounds: 1}}
	f.recs = []store.Record{liveRec}
	f.snap = queue.Snapshot{Claimed: []queue.Entry{{TaskID: "kw-10", Since: now.Add(-41 * time.Minute), Seen: now}}}
	step := 264
	f.page.Progress = func(taskID string) (RunProgress, bool, error) {
		return RunProgress{
			TaskID: taskID, Repo: "kodalitywasm", Resume: true, SourceDir: "out.stage",
			StartedAt: now.Add(-41 * time.Minute), UpdatedAt: now.Add(-20 * time.Second),
			MaxDuration: 3 * time.Hour, Round: 2, MaxRounds: 5, ReviewsUsed: 8, MaxReviews: 10,
			CheckFixes: 2, MaxCheckFixes: 4, TotalTokens: 92000, MaxTokens: 100000, Usage: task.Usage{Input: 80000, Output: 12000},
			Stage: "agent", AgentReason: `fixing check "vet"`, StepIndex: &step, StepTool: "edit_file",
			StepBreadcrumb: "step 264 edit_file main.go", ActiveLog: "logs/agent-2.steps.log", ActiveTail: "[+41s] step 264\n",
			Addressing: []task.ProgressItem{
				{Kind: "blocking", Severity: "major", Where: "main.go:42", Summary: "nil check missing"},
				{Kind: "thread", Where: "README.md:7", Summary: "clarify flag"},
			},
			Rounds: []RoundSummary{{N: 1, AgentSeconds: 18, Tokens: 4000, Checks: []LeftCheck{{Name: "vet", OK: true, Took: 3 * time.Second}}, Verdict: "done"}},
		}, true, nil
	}
	f.page.Left = func(taskID string) (RunLeft, error) {
		return RunLeft{
			TaskID: taskID, Outcome: "needs_human",
			Rounds: []RoundSummary{{N: 1, AgentSeconds: 18, Tokens: 4000, Verdict: "prior"}},
		}, nil
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f.page.Addr = ln.Addr().String()

	paletteProbe := `(() => {
		const checkPalette = (theme) => {
			document.documentElement.dataset.theme = theme;
			const bg = getComputedStyle(document.body).backgroundColor;
			const pill = getComputedStyle(document.querySelector('.live-pill, .state.running')).color;
			const meter = document.querySelector('progress.meter').getBoundingClientRect();
			const tbl = document.querySelector('section[aria-label="Live rounds"] table').getBoundingClientRect();
			const addrTbl = document.querySelector('#live-addressing table').getBoundingClientRect();
			return {theme, bg, pill, meterW: meter.width, meterH: meter.height, tblW: tbl.width, addrW: addrTbl.width};
		};
		const res = {dark: checkPalette('dark'), light: checkPalette('light'), live: document.getElementById('content')?.dataset.live};
		const out = document.createElement('pre');
		out.id = 'probe-live';
		out.textContent = JSON.stringify(res);
		document.body.appendChild(out);
	})()`

	refreshPauseProbe := `(() => {
		const input = document.getElementById('adopt-pr');
		input.focus();
		input.value = 'typing-in-progress';
		const pausedWhileTyping = document.activeElement === input;
		input.blur();
		const out = document.createElement('pre');
		out.id = 'probe-refresh';
		out.textContent = JSON.stringify({live: document.getElementById('content')?.dataset.live, pausedWhileTyping, val: input.value});
		document.body.appendChild(out);
	})()`

	probes := map[string]string{"palette": paletteProbe, "pause": refreshPauseProbe}
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if script, ok := probes[r.URL.Query().Get("probe")]; ok && r.Method == http.MethodGet {
			recW := httptest.NewRecorder()
			f.page.ServeHTTP(recW, r)
			for k, v := range recW.Header() {
				if k != "Content-Security-Policy" && k != "Content-Length" {
					w.Header()[k] = v
				}
			}
			w.WriteHeader(recW.Code)
			_, _ = w.Write([]byte(strings.Replace(recW.Body.String(), "</body>", "<script>"+script+"</script></body>", 1)))
			return
		}
		f.page.ServeHTTP(w, r)
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	base := "http://" + f.page.Addr + "/" + testKey + "/"
	dom := dumpDOM(t, browser, base+"record/KW-10/left?probe=palette")
	m := regexp.MustCompile(`(?s)<pre id="probe-live">(.*?)</pre>`).FindStringSubmatch(dom)
	if m == nil {
		t.Fatalf("missing palette probe output:\n%.800s", dom)
	}
	type paletteSnap struct {
		Bg     string  `json:"bg"`
		MeterW float64 `json:"meterW"`
		MeterH float64 `json:"meterH"`
		TblW   float64 `json:"tblW"`
		AddrW  float64 `json:"addrW"`
	}
	var got struct {
		Dark  paletteSnap `json:"dark"`
		Light paletteSnap `json:"light"`
		Live  string      `json:"live"`
	}
	if err := json.Unmarshal([]byte(m[1]), &got); err != nil {
		t.Fatalf("unmarshal palette probe %q: %v", m[1], err)
	}
	if got.Live != "1" || got.Dark.Bg == got.Light.Bg || got.Dark.MeterW <= 50 || got.Dark.MeterH <= 2 || got.Dark.TblW <= 200 || got.Dark.AddrW <= 200 || got.Light.MeterW <= 50 || got.Light.AddrW <= 200 {
		t.Errorf("unexpected live palette/layout result: %+v", got)
	}

	rDOM := dumpDOM(t, browser, base+"?probe=pause")
	rm := regexp.MustCompile(`(?s)<pre id="probe-refresh">(.*?)</pre>`).FindStringSubmatch(rDOM)
	if rm == nil || !strings.Contains(rm[1], `"pausedWhileTyping":true`) || !strings.Contains(rm[1], `"live":"1"`) {
		t.Errorf("unexpected refresh pause probe: %s", rDOM)
	}
}

func TestDoneDisclosureWorksInBrowser(t *testing.T) {
	browser := requireChrome(t)
	f := newFixture()
	for i := range maxDone + 2 {
		rec := record(fmt.Sprintf("KW-%d", i+1), store.Merged, fmt.Sprintf("Done %d", i+1), "merged PR")
		rec.Updated = now.Add(time.Duration(i) * time.Minute)
		rec.PR = i + 10
		rec.PRURL = fmt.Sprintf("https://github.com/o/r/pull/%d", i+10)
		f.recs = append(f.recs, rec)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f.page.Addr = ln.Addr().String()
	doneProbe := `(() => {
		const det = document.querySelector('details.done-group');
		const sum = det && det.querySelector('summary.group-head');
		const initiallyOpen = det ? det.open : null;
		if (sum) sum.click();
		const afterOpen = det ? det.open : null;
		const rows = det ? det.querySelectorAll('.rows.compact .row').length : 0;
		const out = document.createElement('pre');
		out.id = 'probe-done';
		out.textContent = JSON.stringify({initiallyOpen, afterOpen, rows});
		document.body.appendChild(out);
	})()`
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("probe") == "done" && r.Method == http.MethodGet {
			recW := httptest.NewRecorder()
			f.page.ServeHTTP(recW, r)
			for k, v := range recW.Header() {
				if k != "Content-Security-Policy" && k != "Content-Length" {
					w.Header()[k] = v
				}
			}
			w.WriteHeader(recW.Code)
			_, _ = w.Write([]byte(strings.Replace(recW.Body.String(), "</body>", "<script>"+doneProbe+"</script></body>", 1)))
			return
		}
		f.page.ServeHTTP(w, r)
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	dom := dumpDOM(t, browser, "http://"+f.page.Addr+"/"+testKey+"/?probe=done")
	m := regexp.MustCompile(`(?s)<pre id="probe-done">(.*?)</pre>`).FindStringSubmatch(dom)
	if m == nil {
		t.Fatalf("missing done probe output:\n%.800s", dom)
	}
	var got struct {
		InitiallyOpen bool `json:"initiallyOpen"`
		AfterOpen     bool `json:"afterOpen"`
		Rows          int  `json:"rows"`
	}
	if err := json.Unmarshal([]byte(m[1]), &got); err != nil {
		t.Fatalf("unmarshal done probe %q: %v", m[1], err)
	}
	if got.InitiallyOpen || !got.AfterOpen || got.Rows != maxDone {
		t.Fatalf("done probe = %+v, want initiallyOpen=false afterOpen=true rows=%d", got, maxDone)
	}
}

func TestDoneDisclosurePersistsAcrossLiveRefreshAndArchiveWorksInBrowser(t *testing.T) {
	browser := requireChrome(t)
	f := newFixture()
	active := record("KW-1", store.Queued, "Live run", "queued")
	f.recs = []store.Record{active}
	f.snap = queue.Snapshot{Claimed: []queue.Entry{{TaskID: "kw-1", Since: now}}}
	for i := range 25 {
		rec := record(fmt.Sprintf("KW-%d", i+10), store.Merged, fmt.Sprintf("Merged %d", i+10), "merged")
		rec.Updated = now.Add(-time.Duration(i) * time.Hour)
		rec.PR = i + 10
		rec.PRURL = fmt.Sprintf("https://github.com/o/r/pull/%d", i+10)
		f.recs = append(f.recs, rec)
	}

	var mu sync.Mutex
	renders := 0
	f.page.Passes = func() Passes {
		mu.Lock()
		renders++
		call := renders
		mu.Unlock()
		p := Passes{Every: 2 * time.Minute, Last: now.Add(-time.Minute), Took: 5 * time.Second}
		if call == 2 {
			p.Errors = []string{"transient jira failure"}
		}
		return p
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f.page.Addr = ln.Addr().String()

	persistProbe := `(async () => {
		const wait = (ms) => new Promise((r) => setTimeout(r, ms));
		const until = async (pred, limit) => {
			for (let i = 0; i < limit; i++) {
				if (pred()) return true;
				await wait(250);
			}
			return false;
		};
		await until(() => document.documentElement.classList.contains('js'), 40);
		const det = () => document.querySelector('details[data-disclosure="done-group"]');
		const sumOf = () => det()?.querySelector('summary.group-head');
		const sum = sumOf();
		if (sum) {
			sum.focus();
			sum.click();
		}
		await until(() => (sessionStorage.getItem('agy-page-scroll') ?? '').includes('done-group'), 40);
		const afterClickOpen = Boolean(det()?.open);
		const rawStored = sessionStorage.getItem('agy-page-scroll') ?? '';
		const sawError = await until(() => Boolean(document.querySelector('details[data-disclosure="pass-errors"]')), 32);
		const openWithError = Boolean(det()?.open);
		const focusedWithError = document.activeElement === sumOf();
		const clearedError = await until(() => !document.querySelector('details[data-disclosure="pass-errors"]'), 32);
		const openAfterErrorClear = Boolean(det()?.open);
		const focusedAfterErrorClear = document.activeElement === sumOf();
		const out = document.createElement('pre');
		out.id = 'probe-persist';
		out.textContent = JSON.stringify({afterClickOpen, sawError, openWithError, focusedWithError, clearedError, openAfterErrorClear, focusedAfterErrorClear, rawStored});
		document.body.appendChild(out);
	})()`

	archiveProbe := `(() => {
		const snap = (theme) => {
			document.documentElement.dataset.theme = theme;
			const bg = getComputedStyle(document.body).backgroundColor;
			const rows = document.querySelectorAll('.rows.compact .row').length;
			const h1 = document.querySelector('h1')?.textContent ?? '';
			return {bg, rows, h1};
		};
		const out = document.createElement('pre');
		out.id = 'probe-archive';
		out.textContent = JSON.stringify({dark: snap('dark'), light: snap('light')});
		document.body.appendChild(out);
	})()`

	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if kind := r.URL.Query().Get("probe"); kind != "" && r.Method == http.MethodGet {
			script := persistProbe
			if kind == "archive" {
				script = archiveProbe
			}
			recW := httptest.NewRecorder()
			f.page.ServeHTTP(recW, r)
			for k, v := range recW.Header() {
				if k != "Content-Security-Policy" && k != "Content-Length" {
					w.Header()[k] = v
				}
			}
			w.WriteHeader(recW.Code)
			_, _ = w.Write([]byte(strings.Replace(recW.Body.String(), "</body>", "<script>"+script+"</script></body>", 1)))
			return
		}
		f.page.ServeHTTP(w, r)
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	base := "http://" + f.page.Addr + "/" + testKey + "/"
	dom := dumpDOMBudget(t, browser, base+"?probe=persist", 15000)
	m := regexp.MustCompile(`(?s)<pre id="probe-persist">(.*?)</pre>`).FindStringSubmatch(dom)
	if m == nil {
		t.Fatalf("missing persist probe output:\n%.1200s", dom)
	}
	var got struct {
		AfterClickOpen         bool   `json:"afterClickOpen"`
		SawError               bool   `json:"sawError"`
		OpenWithError          bool   `json:"openWithError"`
		FocusedWithError       bool   `json:"focusedWithError"`
		ClearedError           bool   `json:"clearedError"`
		OpenAfterErrorClear    bool   `json:"openAfterErrorClear"`
		FocusedAfterErrorClear bool   `json:"focusedAfterErrorClear"`
		RawStored              string `json:"rawStored"`
	}
	if err := json.Unmarshal([]byte(m[1]), &got); err != nil {
		t.Fatalf("unmarshal persist probe %q: %v", m[1], err)
	}
	if !got.AfterClickOpen || !got.SawError || !got.OpenWithError || !got.FocusedWithError || !got.ClearedError || !got.OpenAfterErrorClear || !got.FocusedAfterErrorClear || !strings.Contains(got.RawStored, `"done-group"`) {
		t.Fatalf("disclosure persistence across live refresh failed: %+v", got)
	}

	archDOM := dumpDOM(t, browser, base+"archive?window=all&probe=archive")
	am := regexp.MustCompile(`(?s)<pre id="probe-archive">(.*?)</pre>`).FindStringSubmatch(archDOM)
	if am == nil {
		t.Fatalf("missing archive probe output:\n%.800s", archDOM)
	}
	type archiveSnap struct {
		Bg   string `json:"bg"`
		Rows int    `json:"rows"`
		H1   string `json:"h1"`
	}
	var arch struct {
		Dark  archiveSnap `json:"dark"`
		Light archiveSnap `json:"light"`
	}
	if err := json.Unmarshal([]byte(am[1]), &arch); err != nil {
		t.Fatalf("unmarshal archive probe %q: %v", am[1], err)
	}
	if arch.Dark.Bg == arch.Light.Bg || arch.Dark.Rows != 25 || arch.Dark.H1 != "Archive" {
		t.Fatalf("unexpected archive browser render: %+v", arch)
	}
}

func TestLiveAndIdleRefreshContinueAndRestoreFocusOnLinksAndButtonsInABrowser(t *testing.T) {
	browser := requireChrome(t)

	// 1. Live refresh continues when external links or action buttons inside
	// #content hold focus, and restores focus across DOM swaps.
	f := newFixture()
	liveRec := record("KW-95", store.Queued, "Active background task", "initial live reason")
	approvalRec := record("KW-96", store.Approval, "Approval with external ticket", "waiting for approval")
	approvalRec.AskedAt = now
	approvalRec.Plan = "1. Implement fix"
	approvalRec.Ticket.URL = "https://acme.atlassian.net/browse/KW-96"
	f.recs = []store.Record{liveRec, approvalRec}
	f.snap = queue.Snapshot{Claimed: []queue.Entry{{TaskID: "kw-95", Since: now}}}

	var mu sync.Mutex
	liveFetches := 0
	f.page.Records = func() ([]store.Record, error) {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(f.recs), nil
	}
	f.page.Queue = func() (queue.Snapshot, error) {
		mu.Lock()
		defer mu.Unlock()
		cp := f.snap
		cp.Pending = slices.Clone(f.snap.Pending)
		cp.Claimed = slices.Clone(f.snap.Claimed)
		cp.Done = slices.Clone(f.snap.Done)
		return cp, nil
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f.page.Addr = ln.Addr().String()

	liveFocusProbe := `(async () => {
		const wait = (ms) => new Promise((r) => setTimeout(r, ms));
		const until = async (pred, limit) => {
			for (let i = 0; i < limit; i++) {
				if (pred()) return true;
				await wait(250);
			}
			return false;
		};
		await until(() => document.documentElement.classList.contains('js'), 40);
		const ticketHref = 'https://acme.atlassian.net/browse/KW-96';
		const ticketLink = () => document.querySelector('a[href="' + ticketHref + '"]');
		const approveBtn = () => document.querySelector('form[action$="/approve"] button');
		ticketLink()?.focus();
		const sawSecond = await until(() => (document.getElementById('content')?.textContent ?? '').includes('second live reason'), 40);
		const linkFocused = document.activeElement === ticketLink();
		approveBtn()?.focus();
		const sawThird = await until(() => (document.getElementById('content')?.textContent ?? '').includes('third live reason'), 40);
		const btnFocused = document.activeElement === approveBtn();
		const out = document.createElement('pre');
		out.id = 'probe-live-focus';
		out.textContent = JSON.stringify({sawSecond, linkFocused, sawThird, btnFocused});
		document.body.appendChild(out);
	})()`

	var injectedLive atomic.Bool
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/"+testKey+"/" {
			if injectedLive.CompareAndSwap(false, true) {
				recW := httptest.NewRecorder()
				f.page.ServeHTTP(recW, r)
				for k, v := range recW.Header() {
					if k != "Content-Security-Policy" && k != "Content-Length" {
						w.Header()[k] = v
					}
				}
				w.WriteHeader(recW.Code)
				_, _ = w.Write([]byte(strings.Replace(recW.Body.String(), "</body>", "<script>"+liveFocusProbe+"</script></body>", 1)))
				return
			}
			mu.Lock()
			liveFetches++
			switch liveFetches {
			case 1:
				f.recs[0].Reason = "second live reason"
			default:
				f.recs[0].Reason = "third live reason"
			}
			mu.Unlock()
		}
		f.page.ServeHTTP(w, r)
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	dom := dumpDOMBudget(t, browser, "http://"+f.page.Addr+"/"+testKey+"/", 18000)
	m := regexp.MustCompile(`(?s)<pre id="probe-live-focus">(.*?)</pre>`).FindStringSubmatch(dom)
	if m == nil {
		t.Fatalf("missing live focus probe:\n%.1000s", dom)
	}
	var liveGot struct {
		SawSecond   bool `json:"sawSecond"`
		LinkFocused bool `json:"linkFocused"`
		SawThird    bool `json:"sawThird"`
		BtnFocused  bool `json:"btnFocused"`
	}
	if err := json.Unmarshal([]byte(m[1]), &liveGot); err != nil {
		t.Fatalf("unmarshal live focus probe %q: %v", m[1], err)
	}
	if !liveGot.SawSecond || !liveGot.LinkFocused || !liveGot.SawThird || !liveGot.BtnFocused {
		t.Fatalf("live refresh stalled or lost focus on link/button: %+v", liveGot)
	}

	// 2. Idle refresh on /record/<id> runs within 10s even while a Ticket link
	// holds focus, picks up an external approval transition to live mode, keeps
	// focus on the Ticket link, and renders Ticket discussion collapsed below Plan.
	f2 := newFixture()
	idleRec := record("KW-97", store.Approval, "Idle record waiting for approval", "waiting for approval")
	idleRec.AskedAt = now
	idleRec.Plan = "1. Apply fix"
	idleRec.Discussion = []string{"Questions asked:\n1. Format?\n\nOwner's reply:\nJSON."}
	idleRec.Ticket.URL = "https://acme.atlassian.net/browse/KW-97"
	f2.recs = []store.Record{idleRec}

	var mu2 sync.Mutex
	f2.page.Records = func() ([]store.Record, error) {
		mu2.Lock()
		defer mu2.Unlock()
		return slices.Clone(f2.recs), nil
	}
	f2.page.Queue = func() (queue.Snapshot, error) {
		mu2.Lock()
		defer mu2.Unlock()
		cp := f2.snap
		cp.Claimed = slices.Clone(f2.snap.Claimed)
		return cp, nil
	}

	ln2, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f2.page.Addr = ln2.Addr().String()

	idleProbe := `(async () => {
		const wait = (ms) => new Promise((r) => setTimeout(r, ms));
		const until = async (pred, limit) => {
			for (let i = 0; i < limit; i++) {
				if (pred()) return true;
				await wait(250);
			}
			return false;
		};
		await until(() => document.documentElement.classList.contains('js'), 40);
		const planEl = document.getElementById('plan');
		const discDet = document.querySelector('details[data-disclosure="ticket-discussion"]');
		const planAboveDisc = Boolean(planEl && discDet && planEl.getBoundingClientRect().bottom <= discDet.getBoundingClientRect().top + 1);
		const discCollapsed = Boolean(discDet && !discDet.open);
		const initialIdle = document.getElementById('content')?.dataset.idleRefresh === '1' && !document.getElementById('content')?.dataset.live;
		const ticketHref = 'https://acme.atlassian.net/browse/KW-97';
		const ticketLink = () => document.querySelector('a[href="' + ticketHref + '"]');
		ticketLink()?.focus();
		const transitionedLive = await until(() => document.getElementById('content')?.dataset.live === '1', 52);
		const linkFocused = document.activeElement === ticketLink();
		const out = document.createElement('pre');
		out.id = 'probe-idle-focus';
		out.textContent = JSON.stringify({planAboveDisc, discCollapsed, initialIdle, transitionedLive, linkFocused});
		document.body.appendChild(out);
	})()`

	var injectedIdle atomic.Bool
	srv2 := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/"+testKey+"/record/KW-97" {
			if injectedIdle.CompareAndSwap(false, true) {
				recW := httptest.NewRecorder()
				f2.page.ServeHTTP(recW, r)
				for k, v := range recW.Header() {
					if k != "Content-Security-Policy" && k != "Content-Length" {
						w.Header()[k] = v
					}
				}
				w.WriteHeader(recW.Code)
				_, _ = w.Write([]byte(strings.Replace(recW.Body.String(), "</body>", "<script>"+idleProbe+"</script></body>", 1)))
				return
			}
			mu2.Lock()
			nextRec := idleRec
			nextRec.State = store.Queued
			nextRec.Reason = "approved by the owner; handed to the worker"
			f2.recs = []store.Record{nextRec}
			f2.snap = queue.Snapshot{Claimed: []queue.Entry{{TaskID: "kw-97", Since: now}}}
			mu2.Unlock()
		}
		f2.page.ServeHTTP(w, r)
	})}
	go func() { _ = srv2.Serve(ln2) }()
	t.Cleanup(func() { _ = srv2.Close() })

	dom2 := dumpDOMBudget(t, browser, "http://"+f2.page.Addr+"/"+testKey+"/record/KW-97", 15000)
	m2 := regexp.MustCompile(`(?s)<pre id="probe-idle-focus">(.*?)</pre>`).FindStringSubmatch(dom2)
	if m2 == nil {
		t.Fatalf("missing idle focus probe:\n%.1000s", dom2)
	}
	var idleGot struct {
		PlanAboveDisc    bool `json:"planAboveDisc"`
		DiscCollapsed    bool `json:"discCollapsed"`
		InitialIdle      bool `json:"initialIdle"`
		TransitionedLive bool `json:"transitionedLive"`
		LinkFocused      bool `json:"linkFocused"`
	}
	if err := json.Unmarshal([]byte(m2[1]), &idleGot); err != nil {
		t.Fatalf("unmarshal idle focus probe %q: %v", m2[1], err)
	}
	if !idleGot.PlanAboveDisc || !idleGot.DiscCollapsed || !idleGot.InitialIdle || !idleGot.TransitionedLive || !idleGot.LinkFocused {
		t.Fatalf("idle refresh or record discussion layout probe failed: %+v", idleGot)
	}
}

func TestActiveBannerAndPastPassDisclosuresPersistAcrossLiveRefreshInBrowser(t *testing.T) {
	browser := requireChrome(t)
	f := newFixture()
	rec := record("KW-98", store.Queued, "Active banner and pass history", "running")
	rec.Plan = "1. Implement change"
	rec.Task = task.Task{ID: "KW-98", Kind: task.KindNew, Resume: true}
	rec.Runs = []store.Run{
		{Stage: "plan", FinishedAt: now.Add(-20 * time.Minute), Outcome: "planned", Rounds: 1, AgentSeconds: 10},
		{TaskID: "KW-98", Stage: "run", Mode: "implementing", FinishedAt: now.Add(-10 * time.Minute), Outcome: string(task.Failed), Rounds: 1, AgentSeconds: 50},
	}
	f.recs = []store.Record{rec}
	f.snap = queue.Snapshot{Claimed: []queue.Entry{{TaskID: "kw-98", Since: now.Add(-2 * time.Minute)}}}
	var liveStep atomic.Int32
	liveStep.Store(3)
	f.page.Progress = func(string) (RunProgress, bool, error) {
		s := int(liveStep.Load())
		return RunProgress{
			TaskID:         "KW-98",
			Resume:         true,
			Mode:           "continue",
			SourceDir:      "out.stage",
			Stage:          string(task.StageAgent),
			Round:          1,
			MaxRounds:      5,
			StartedAt:      now.Add(-2 * time.Minute),
			UpdatedAt:      now.Add(-5 * time.Second),
			MaxDuration:    30 * time.Minute,
			StepIndex:      &s,
			StepBreadcrumb: fmt.Sprintf("step %d edit_file main.go", s),
			RoundTokens:    900,
			RoundUsage:     task.Usage{Input: 750, Output: 150},
		}, true, nil
	}
	f.page.Left = func(string) (RunLeft, error) {
		return RunLeft{TaskID: "KW-98", Mode: "implementing", Outcome: string(task.Failed), Reason: "stalled"}, nil
	}
	f.page.TaskPasses = func(string) ([]PassLeft, error) {
		return []PassLeft{{
			Seq: 1,
			Left: RunLeft{
				TaskID: "KW-98", Mode: "implementing", FinishedAt: now.Add(-10 * time.Minute),
				Outcome: string(task.Failed), Reason: "test failed",
				Rounds: []RoundSummary{{N: 1, AgentSeconds: 50, Tokens: 1000, Checks: []LeftCheck{{Name: "test", OK: false, Took: 4 * time.Second}}, Failed: "test", Tail: "FAIL TestOld", Verdict: "check test failed"}},
			},
		}}, nil
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f.page.Addr = ln.Addr().String()

	probe := `(async () => {
		const wait = (ms) => new Promise((r) => setTimeout(r, ms));
		const until = async (pred, limit) => {
			for (let i = 0; i < limit; i++) {
				if (pred()) return true;
				await wait(250);
			}
			return false;
		};
		await until(() => document.documentElement.classList.contains('js'), 40);
		const wf = document.querySelector('.wf-panel');
		const banner = document.getElementById('active-pass');
		const passDet = () => document.querySelector('details[data-disclosure="pass-kw-98-1"]');
		const initialCollapsed = Boolean(passDet() && !passDet().open);
		const bannerAbovePass = Boolean(wf && banner && passDet() && wf.getBoundingClientRect().bottom <= banner.getBoundingClientRect().top + 2 && banner.getBoundingClientRect().bottom <= passDet().getBoundingClientRect().top + 2);
		const snapTheme = (theme) => {
			document.documentElement.dataset.theme = theme;
			return getComputedStyle(document.getElementById('active-pass')).backgroundColor;
		};
		const darkBg = snapTheme('dark');
		const lightBg = snapTheme('light');
		passDet().querySelector('summary').click();
		const openedAfterClick = Boolean(passDet() && passDet().open);
		const refreshed = await until(() => document.getElementById('active-pass')?.textContent.includes('step 8 edit_file main.go'), 40);
		const stayedOpen = Boolean(passDet() && passDet().open);
		const bannerText = document.getElementById('active-pass')?.textContent || '';
		const out = document.createElement('pre');
		out.id = 'probe-multipass';
		out.textContent = JSON.stringify({initialCollapsed, bannerAbovePass, darkBg, lightBg, openedAfterClick, refreshed, stayedOpen, bannerText});
		document.body.appendChild(out);
	})()`

	var injected atomic.Bool
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/"+testKey+"/record/KW-98/left" {
			if injected.CompareAndSwap(false, true) {
				recW := httptest.NewRecorder()
				f.page.ServeHTTP(recW, r)
				for k, v := range recW.Header() {
					if k != "Content-Security-Policy" && k != "Content-Length" {
						w.Header()[k] = v
					}
				}
				w.WriteHeader(recW.Code)
				_, _ = w.Write([]byte(strings.Replace(recW.Body.String(), "</body>", "<script>"+probe+"</script></body>", 1)))
				return
			}
			liveStep.Store(8)
		}
		f.page.ServeHTTP(w, r)
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	dom := dumpDOMBudget(t, browser, "http://"+f.page.Addr+"/"+testKey+"/record/KW-98/left", 15000)
	m := regexp.MustCompile(`(?s)<pre id="probe-multipass">(.*?)</pre>`).FindStringSubmatch(dom)
	if m == nil {
		t.Fatalf("missing multipass browser probe:\n%.1000s", dom)
	}
	var got struct {
		InitialCollapsed bool   `json:"initialCollapsed"`
		BannerAbovePass  bool   `json:"bannerAbovePass"`
		DarkBg           string `json:"darkBg"`
		LightBg          string `json:"lightBg"`
		OpenedAfterClick bool   `json:"openedAfterClick"`
		Refreshed        bool   `json:"refreshed"`
		StayedOpen       bool   `json:"stayedOpen"`
		BannerText       string `json:"bannerText"`
	}
	if err := json.Unmarshal([]byte(m[1]), &got); err != nil {
		t.Fatalf("unmarshal multipass probe %q: %v", m[1], err)
	}
	if !got.InitialCollapsed || !got.BannerAbovePass || got.DarkBg == got.LightBg || !got.OpenedAfterClick || !got.Refreshed || !got.StayedOpen || !strings.Contains(got.BannerText, "Pass 2 · Round 1") {
		t.Fatalf("multipass browser probe failed: %+v", got)
	}
}

func TestRecordLiveRunsTableUpdatesInABrowser(t *testing.T) {
	browser := requireChrome(t)
	f := newFixture()
	issued := now.Add(-5 * time.Minute)
	rec := record("KW-99", store.Queued, "Live runs table", "handed to the worker")
	rec.Attempts = 1
	rec.Task = task.Task{ID: "KW-99", Kind: task.KindNew, Issued: issued, Budget: task.Budget{Model: "gemini-3.8-pro"}}
	f.recs = []store.Record{rec}
	f.snap = queue.Snapshot{Claimed: []queue.Entry{{TaskID: "kw-99", Since: issued}}}

	var phase atomic.Int32
	f.page.Progress = func(string) (RunProgress, bool, error) {
		switch phase.Load() {
		case 0:
			return RunProgress{
				TaskID:      "KW-99",
				Issued:      issued,
				Mode:        "implementing",
				Model:       task.Model{ID: "gemini-3.8-pro", Label: "Pro"},
				Stage:       string(task.StageAgent),
				Round:       1,
				TotalTokens: 300,
				Usage:       task.Usage{Input: 200, Output: 100},
				UpdatedAt:   now.Add(-20 * time.Second),
			}, true, nil
		case 1:
			return RunProgress{
				TaskID:       "KW-99",
				Issued:       issued,
				Mode:         "implementing",
				Model:        task.Model{ID: "gemini-3.8-pro", Label: "Pro"},
				Stage:        string(task.StageChecks),
				Round:        1,
				TotalTokens:  1200,
				Usage:        task.Usage{Input: 1000, Output: 200},
				AgentSeconds: 18,
				UpdatedAt:    now.Add(-10 * time.Second),
			}, true, nil
		default:
			return RunProgress{
				TaskID:       "KW-99",
				Issued:       issued,
				Mode:         "implementing",
				Model:        task.Model{ID: "gemini-3.8-pro", Label: "Pro"},
				Stage:        string(task.StageReview),
				Round:        2,
				TotalTokens:  2100,
				Usage:        task.Usage{Input: 1700, Output: 400},
				ReviewsUsed:  1,
				AgentSeconds: 32,
				UpdatedAt:    now.Add(-2 * time.Second),
			}, true, nil
		}
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f.page.Addr = ln.Addr().String()

	probe := `(async () => {
		const readSnap = () => {
			const row = document.querySelector('table.runs tbody tr.round-active');
			return {
				hasRow: Boolean(row),
				outcome: row?.querySelector('td.outcome')?.textContent.trim() || '',
				rowText: row?.textContent || '',
				factsText: document.querySelector('dl.facts')?.textContent || '',
			};
		};
		const initial = readSnap();
		const swap = async () => {
			const html = await (await fetch(location.pathname)).text();
			const doc = new DOMParser().parseFromString(html, 'text/html');
			const cur = document.querySelector('main#content');
			const next = doc.querySelector('main#content');
			if (cur && next) {
				cur.replaceWith(next);
			}
			return readSnap();
		};
		const checks = await swap();
		const review = await swap();
		const out = document.createElement('pre');
		out.id = 'probe-live-runs';
		out.textContent = JSON.stringify({initial, checks, review});
		document.body.appendChild(out);
	})()`

	var injected atomic.Bool
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/"+testKey+"/record/KW-99" {
			if injected.CompareAndSwap(false, true) {
				recW := httptest.NewRecorder()
				f.page.ServeHTTP(recW, r)
				for k, v := range recW.Header() {
					if k != "Content-Security-Policy" && k != "Content-Length" {
						w.Header()[k] = v
					}
				}
				w.WriteHeader(recW.Code)
				_, _ = w.Write([]byte(strings.Replace(recW.Body.String(), "</body>", "<script>"+probe+"</script></body>", 1)))
				return
			}
			phase.Add(1)
		}
		f.page.ServeHTTP(w, r)
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	dom := dumpDOM(t, browser, "http://"+f.page.Addr+"/"+testKey+"/record/KW-99")
	m := regexp.MustCompile(`(?s)<pre id="probe-live-runs">(.*?)</pre>`).FindStringSubmatch(dom)
	if m == nil {
		t.Fatalf("missing live runs browser probe:\n%.1000s", dom)
	}
	type snap struct {
		HasRow    bool   `json:"hasRow"`
		Outcome   string `json:"outcome"`
		RowText   string `json:"rowText"`
		FactsText string `json:"factsText"`
	}
	var got struct {
		Initial snap `json:"initial"`
		Checks  snap `json:"checks"`
		Review  snap `json:"review"`
	}
	if err := json.Unmarshal([]byte(m[1]), &got); err != nil {
		t.Fatalf("unmarshal live runs probe %q: %v", m[1], err)
	}
	if !got.Initial.HasRow || got.Initial.Outcome != "running (agent)" || !strings.Contains(got.Initial.FactsText, "300 tokens") {
		t.Fatalf("Round 1 agent live overlay mismatch: %+v", got.Initial)
	}
	if !got.Checks.HasRow || got.Checks.Outcome != "running (checks)" || !strings.Contains(got.Checks.FactsText, "1,200 tokens") {
		t.Fatalf("checks live swap mismatch: %+v", got.Checks)
	}
	if !got.Review.HasRow || got.Review.Outcome != "running (review)" || !strings.Contains(got.Review.FactsText, "2,100 tokens") {
		t.Fatalf("review live swap mismatch: %+v", got.Review)
	}
}

func TestPauseCancelDropButtonHierarchyInBrowser(t *testing.T) {
	browser := requireChrome(t)
	f := newFixture()
	queued := record("KW-41", store.Queued, "Pre-PR running task", "queued")
	queued.Task = task.Task{ID: "KW-41", Kind: task.KindNew}
	fixing := record("KW-35", store.Fixing, "PR fix round", "fix round 2")
	fixing.PR, fixing.PRURL = 122, "https://github.com/o/r/pull/122"
	fixing.Task = task.Task{ID: "KW-35-r2", Kind: task.KindResolve}
	waiting := record("KW-38", store.Waiting, "Pre-PR waiting", "paused by the owner")
	waiting.Runs = []store.Run{{TaskID: "KW-38", FinishedAt: now, Outcome: "needs_human", Rounds: 1}}
	published := record("KW-31", store.Published, "Open PR", "pushed abc")
	published.PR, published.PRURL = 118, "https://github.com/o/r/pull/118"
	f.recs = []store.Record{queued, fixing, waiting, published}
	f.snap = queue.Snapshot{Claimed: []queue.Entry{{TaskID: "kw-41", Since: now}, {TaskID: "kw-35-r2", Since: now}}}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f.page.Addr = ln.Addr().String()

	probe := `(() => {
		const rowFor = (id) => {
			const link = document.querySelector('a.record-link[href$="/record/' + id + '"]');
			return link ? link.closest('li.row') : null;
		};
		const inspect = (theme) => {
			document.documentElement.dataset.theme = theme;
			const headerBtn = document.querySelector('header.bar form.inline button');
			const maxDanger = Math.max(...Array.from(document.querySelectorAll('li.row')).map((r) => r.querySelectorAll('button.danger').length));
			const warnCol = getComputedStyle(rowFor('KW-41').querySelector('button.warn')).color;
			const dangerCol = getComputedStyle(rowFor('KW-41').querySelector('button.danger')).color;
			const neutralDrop = rowFor('KW-35').querySelector('form[action$="/drop"] button');
			const neutralCol = getComputedStyle(neutralDrop).color;
			const resetBtn = rowFor('KW-38').querySelector('form[action$="/reset"] button');
			return {
				headerText: headerBtn?.textContent.trim() || '',
				maxDanger,
				warnCol,
				dangerCol,
				neutralCol,
				dropIsDanger: neutralDrop.classList.contains('danger'),
				dropIcon: neutralDrop.querySelector('use')?.getAttribute('href') || '',
				resetIsWarn: resetBtn.classList.contains('warn'),
				resetIcon: resetBtn.querySelector('use')?.getAttribute('href') || '',
			};
		};
		const out = document.createElement('pre');
		out.id = 'probe-hierarchy';
		out.textContent = JSON.stringify({dark: inspect('dark'), light: inspect('light')});
		document.body.appendChild(out);
	})()`

	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("probe") == "hierarchy" && r.Method == http.MethodGet {
			recW := httptest.NewRecorder()
			f.page.ServeHTTP(recW, r)
			for k, v := range recW.Header() {
				if k != "Content-Security-Policy" && k != "Content-Length" {
					w.Header()[k] = v
				}
			}
			w.WriteHeader(recW.Code)
			_, _ = w.Write([]byte(strings.Replace(recW.Body.String(), "</body>", "<script>"+probe+"</script></body>", 1)))
			return
		}
		f.page.ServeHTTP(w, r)
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	dom := dumpDOM(t, browser, "http://"+f.page.Addr+"/"+testKey+"/?probe=hierarchy")
	m := regexp.MustCompile(`(?s)<pre id="probe-hierarchy">(.*?)</pre>`).FindStringSubmatch(dom)
	if m == nil {
		t.Fatalf("missing hierarchy probe:\n%.800s", dom)
	}
	type themeSnap struct {
		HeaderText   string `json:"headerText"`
		MaxDanger    int    `json:"maxDanger"`
		WarnCol      string `json:"warnCol"`
		DangerCol    string `json:"dangerCol"`
		NeutralCol   string `json:"neutralCol"`
		DropIsDanger bool   `json:"dropIsDanger"`
		DropIcon     string `json:"dropIcon"`
		ResetIsWarn  bool   `json:"resetIsWarn"`
		ResetIcon    string `json:"resetIcon"`
	}
	var got struct {
		Dark  themeSnap `json:"dark"`
		Light themeSnap `json:"light"`
	}
	if err := json.Unmarshal([]byte(m[1]), &got); err != nil {
		t.Fatalf("unmarshal hierarchy probe %q: %v", m[1], err)
	}
	for name, s := range map[string]themeSnap{"dark": got.Dark, "light": got.Light} {
		if s.HeaderText != "Pause orchestrator" || s.MaxDanger != 1 || s.DropIsDanger || s.DropIcon != "#i-unlink" || !s.ResetIsWarn || s.ResetIcon != "#i-retry" {
			t.Errorf("%s hierarchy mismatch: %+v", name, s)
		}
		if s.WarnCol == s.DangerCol || s.WarnCol == s.NeutralCol || s.DangerCol == s.NeutralCol {
			t.Errorf("%s button tier colors did not stay distinct: %+v", name, s)
		}
	}
}
