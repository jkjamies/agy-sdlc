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

func TestWorkflowDiagramRendersInBothPalettesAndSwapsLiveInBrowser(t *testing.T) {
	browser := requireChrome(t)
	f := newFixture()
	rec := record("KW-90", store.Queued, "Workflow browser check", "running")
	rec.Plan = "1. Build workflow panel"
	rec.Replans = 1
	rec.PR, rec.PRURL = 90, "https://github.com/o/r/pull/90"
	rec.History = []store.Event{
		{To: store.Found},
		{From: store.Found, To: store.Triaged},
		{From: store.Triaged, To: store.Approval},
		{From: store.Approval, To: store.Triaged},
		{From: store.Triaged, To: store.Approval},
		{From: store.Approval, To: store.Queued},
	}
	f.recs = []store.Record{rec}
	f.snap = queue.Snapshot{Claimed: []queue.Entry{{TaskID: "kw-90", Since: now}}}
	f.page.Hydration = func(id string) (HydrationInfo, error) {
		if id != "KW-90" {
			return HydrationInfo{}, nil
		}
		return HydrationInfo{
			HasBundle:     true,
			NativeItems:   3,
			StagedFiles:   2,
			TotalLinks:    2,
			HydratedLinks: 2,
			MCPItems:      2,
			MCPTools:      2,
		}, nil
	}
	var reviewPhase atomic.Bool
	f.page.Progress = func(taskID string) (RunProgress, bool, error) {
		if !strings.EqualFold(taskID, "KW-90") {
			return RunProgress{}, false, nil
		}
		stage := string(task.StageChecks)
		if reviewPhase.Load() {
			stage = string(task.StageReview)
		}
		return RunProgress{
			TaskID:        "KW-90",
			Stage:         stage,
			Round:         2,
			MaxRounds:     6,
			CheckFixes:    2,
			MaxCheckFixes: 5,
			ReviewsUsed:   1,
			MaxReviews:    3,
			CurrentCheck:  "cover",
			CheckIndex:    5,
			CheckTotal:    7,
			RoundChecks:   []LeftCheck{{Name: "vet", OK: true}},
			Rounds:        []RoundSummary{{N: 1, Checks: []LeftCheck{{Name: "cover", OK: false}}}},
		}, true, nil
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f.page.Addr = ln.Addr().String()
	wfProbe := `(() => {
		const snap = (theme) => {
			document.documentElement.dataset.theme = theme;
			const panel = document.querySelector('.wf-panel');
			const active = panel ? panel.querySelector('.wf-stage.wf-active') : null;
			const pill = panel ? panel.querySelector('.wf-pill.wf-c-active') : null;
			const arc = panel ? panel.querySelector('.wf-arc.wf-c-active') : null;
			const scroll = panel ? panel.querySelector('.wf-scroll') : null;
			if (scroll) {
				scroll.style.width = '360px';
			}
			const narrowOverflow = scroll ? scroll.scrollWidth > scroll.clientWidth : false;
			if (scroll) {
				scroll.style.width = '';
			}
			const csActive = active ? getComputedStyle(active) : null;
			const csPill = pill ? getComputedStyle(pill) : null;
			const csArc = arc ? getComputedStyle(arc) : null;
			const grid = panel ? panel.querySelector('.wf-stages-grid') : null;
			const gridRect = grid ? grid.getBoundingClientRect() : null;
			const stageEls = panel ? Array.from(panel.querySelectorAll('.wf-stages-grid .wf-stage')) : [];
			const centersAligned = Boolean(gridRect && gridRect.width > 0 && stageEls.length === 10 && stageEls.every((el, idx) => {
				const r = el.getBoundingClientRect();
				const rel = ((r.left + r.width / 2) - gridRect.left) / gridRect.width;
				return Math.abs(rel - (0.05 + idx * 0.1)) < 0.015;
			}));
			const moduleEls = panel ? Array.from(panel.querySelectorAll('.wf-module')) : [];
			const modules = moduleEls.map(el => {
				const r = el.getBoundingClientRect();
				const idClass = Array.from(el.classList).find(c => c.startsWith('wf-mod-') && c !== 'wf-mod-active' && c !== 'wf-mod-fail') || '';
				return {
					id: idClass.replace('wf-mod-', ''),
					label: el.querySelector('.wf-module-tag')?.textContent || '',
					left: r.left,
					right: r.right,
					active: el.classList.contains('wf-mod-active'),
				};
			});
			const hydEl = panel ? panel.querySelector('.wf-hydrator') : null;
			const trackEl = panel ? panel.querySelector('.wf-track-bottom') : null;
			const triageEl = panel ? panel.querySelector('.wf-mod-triage') : null;
			const hydRect = hydEl ? hydEl.getBoundingClientRect() : null;
			const trackRect = trackEl ? trackEl.getBoundingClientRect() : null;
			const triageRect = triageEl ? triageEl.getBoundingClientRect() : null;
			const bottomPills = trackEl ? Array.from(trackEl.querySelectorAll('.wf-pill')).map(el => el.getBoundingClientRect()) : [];
			const hydOverlapPill = Boolean(hydRect && bottomPills.some(pr =>
				!(pr.right <= hydRect.left || pr.left >= hydRect.right || pr.bottom <= hydRect.top || pr.top >= hydRect.bottom)
			));
			const hydAlignedToPlanner = Boolean(hydRect && triageRect &&
				Math.abs(hydRect.left - triageRect.left) <= 2 &&
				Math.abs(hydRect.right - triageRect.right) <= 2);
			const hydInsideTrack = Boolean(hydRect && trackRect &&
				hydRect.top >= trackRect.top &&
				hydRect.bottom <= trackRect.bottom + 2);
			const hydCards = hydEl ? hydEl.querySelectorAll('.wf-hyd-card').length : 0;
			const nativeRect = hydEl ? hydEl.querySelector('.wf-hyd-native')?.getBoundingClientRect() : null;
			const sepRect = hydEl ? hydEl.querySelector('.wf-hyd-sep')?.getBoundingClientRect() : null;
			const mcpRect = hydEl ? hydEl.querySelector('.wf-hyd-mcp')?.getBoundingClientRect() : null;
			const hydCardOrder = Boolean(nativeRect && sepRect && mcpRect &&
				nativeRect.right <= sepRect.left + 1 &&
				sepRect.right <= mcpRect.left + 1 &&
				Math.abs(nativeRect.width - mcpRect.width) <= 2);
			const hydConns = panel ? panel.querySelectorAll('.wf-conn-call, .wf-conn-return').length : 0;
			const hydBorder = hydEl ? getComputedStyle(hydEl).borderTopColor : '';
			const legendSum = panel ? Array.from(panel.querySelectorAll('.wf-legend-item span:last-child'))
				.reduce((acc, el) => acc + (parseInt(el.textContent, 10) || 0), 0) : 0;
			const kindColor = (k) => {
				const el = panel ? panel.querySelector('.wf-stage.wf-kind-' + k) : null;
				return el ? getComputedStyle(el).borderTopColor : '';
			};
			const links = panel ? Array.from(panel.querySelectorAll('a.wf-stage')).map(a => a.getAttribute('href')) : [];
			const reducedRule = Array.from(document.styleSheets).some(s => {
				try {
					return Array.from(s.cssRules).some(r => r.media && String(r.media.mediaText).includes('prefers-reduced-motion'));
				} catch (_) {
					return false;
				}
			});
			return {
				stages: stageEls.length,
				sandbox: Boolean(panel && panel.querySelector('.wf-sandbox')),
				modules,
				legendCount: panel ? panel.querySelectorAll('.wf-legend-item').length : 0,
				legendSum,
				hydAlignedToPlanner,
				hydInsideTrack,
				hydOverlapPill,
				hydCards,
				hydCardOrder,
				hydConns,
				hydBorder,
				centersAligned,
				current: active ? active.getAttribute('aria-current') : '',
				activeBg: csActive ? csActive.backgroundColor : '',
				activeBorder: csActive ? csActive.borderTopColor : '',
				kindBorders: {
					llm: kindColor('llm'),
					go: kindColor('go'),
					cli: kindColor('cli'),
					human: kindColor('human'),
				},
				pillColor: csPill ? csPill.color : '',
				arcAnim: csArc ? csArc.animationName : '',
				narrowOverflow,
				reducedRule,
				links,
			};
		};
		const main = document.querySelector('main[data-live="1"]');
		const dark = snap('dark');
		const light = snap('light');
		fetch(location.pathname).then(r => r.text()).then(html => {
			const doc = new DOMParser().parseFromString(html, 'text/html');
			const nextMain = doc.querySelector('main[data-live="1"]');
			if (main && nextMain) {
				main.replaceWith(nextMain);
			}
			const afterSwapStep = document.querySelector('.wf-panel [aria-current="step"] .wf-name')?.textContent || '';
			const out = document.createElement('pre');
			out.id = 'probe-wf';
			out.textContent = JSON.stringify({live: Boolean(main), dark, light, afterSwapStep});
			document.body.appendChild(out);
		});
	})()`

	var probed atomic.Bool
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("probe") == "wf" && r.Method == http.MethodGet && probed.CompareAndSwap(false, true) {
			recW := httptest.NewRecorder()
			f.page.ServeHTTP(recW, r)
			for k, v := range recW.Header() {
				if k != "Content-Security-Policy" && k != "Content-Length" {
					w.Header()[k] = v
				}
			}
			w.WriteHeader(recW.Code)
			_, _ = w.Write([]byte(strings.Replace(recW.Body.String(), "</body>", "<script>"+wfProbe+"</script></body>", 1)))
			return
		}
		if r.Method == http.MethodGet && probed.Load() && strings.HasSuffix(r.URL.Path, "/left") {
			reviewPhase.Store(true)
		}
		f.page.ServeHTTP(w, r)
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	dom := dumpDOM(t, browser, "http://"+f.page.Addr+"/"+testKey+"/record/KW-90/left?probe=wf")
	m := regexp.MustCompile(`(?s)<pre id="probe-wf">(.*?)</pre>`).FindStringSubmatch(dom)
	if m == nil {
		t.Fatalf("missing workflow probe:\n%.800s", dom)
	}
	type wfMod struct {
		ID     string  `json:"id"`
		Label  string  `json:"label"`
		Left   float64 `json:"left"`
		Right  float64 `json:"right"`
		Active bool    `json:"active"`
	}
	type wfSnap struct {
		Stages              int               `json:"stages"`
		Sandbox             bool              `json:"sandbox"`
		Modules             []wfMod           `json:"modules"`
		LegendCount         int               `json:"legendCount"`
		LegendSum           int               `json:"legendSum"`
		HydAlignedToPlanner bool              `json:"hydAlignedToPlanner"`
		HydInsideTrack      bool              `json:"hydInsideTrack"`
		HydOverlapPill      bool              `json:"hydOverlapPill"`
		HydCards            int               `json:"hydCards"`
		HydCardOrder        bool              `json:"hydCardOrder"`
		HydConns            int               `json:"hydConns"`
		HydBorder           string            `json:"hydBorder"`
		CentersAligned      bool              `json:"centersAligned"`
		Current             string            `json:"current"`
		ActiveBg            string            `json:"activeBg"`
		ActiveBorder        string            `json:"activeBorder"`
		KindBorders         map[string]string `json:"kindBorders"`
		PillColor           string            `json:"pillColor"`
		ArcAnim             string            `json:"arcAnim"`
		NarrowOverflow      bool              `json:"narrowOverflow"`
		ReducedRule         bool              `json:"reducedRule"`
		Links               []string          `json:"links"`
	}
	var got struct {
		Live          bool   `json:"live"`
		Dark          wfSnap `json:"dark"`
		Light         wfSnap `json:"light"`
		AfterSwapStep string `json:"afterSwapStep"`
	}
	if err := json.Unmarshal([]byte(m[1]), &got); err != nil {
		t.Fatalf("unmarshal wf probe %q: %v", m[1], err)
	}
	if !got.Live || got.Dark.Stages != 10 || got.Dark.Sandbox || got.Dark.Current != "step" || got.Dark.LegendCount != 4 || got.Dark.LegendSum != 12 || !got.Dark.CentersAligned {
		t.Fatalf("unexpected workflow structure probe: %+v", got)
	}
	if !got.Dark.HydAlignedToPlanner || !got.Dark.HydInsideTrack || got.Dark.HydOverlapPill || got.Dark.HydCards != 2 || !got.Dark.HydCardOrder || got.Dark.HydConns != 2 {
		t.Fatalf("unexpected hydrator pod layout probe: %+v", got.Dark)
	}
	if got.Dark.HydBorder == "" || got.Light.HydBorder == "" || got.Dark.HydBorder == got.Light.HydBorder {
		t.Fatalf("hydrator pod border did not adapt across dark/light themes: dark=%q light=%q", got.Dark.HydBorder, got.Light.HydBorder)
	}
	if len(got.Dark.Modules) != 4 {
		t.Fatalf("modules count = %d, want 4: %+v", len(got.Dark.Modules), got.Dark.Modules)
	}
	wantModLabels := []string{"planner", "worker", "validator", "publisher"}
	for i, mod := range got.Dark.Modules {
		if mod.Label != wantModLabels[i] {
			t.Errorf("module[%d].Label = %q, want %q", i, mod.Label, wantModLabels[i])
		}
		if i > 0 && got.Dark.Modules[i-1].Right >= mod.Left {
			t.Errorf("module %s overlaps %s: prev right=%v >= next left=%v", got.Dark.Modules[i-1].ID, mod.ID, got.Dark.Modules[i-1].Right, mod.Left)
		}
		wantActive := mod.ID == "validator"
		if mod.Active != wantActive {
			t.Errorf("module %s active = %v, want %v", mod.ID, mod.Active, wantActive)
		}
	}
	if got.Dark.ActiveBg == got.Light.ActiveBg || got.Dark.PillColor == got.Light.PillColor {
		t.Fatalf("workflow theme colors did not differ between dark and light: %+v", got)
	}
	seenDark := map[string]bool{}
	seenLight := map[string]bool{}
	for _, k := range []string{"llm", "go", "cli", "human"} {
		dc, lc := got.Dark.KindBorders[k], got.Light.KindBorders[k]
		if dc == "" || lc == "" || dc == lc {
			t.Fatalf("invalid/unchanged kind %s border colors dark=%q light=%q", k, dc, lc)
		}
		if seenDark[dc] {
			t.Fatalf("duplicate dark kind border color %q in %+v", dc, got.Dark.KindBorders)
		}
		if seenLight[lc] {
			t.Fatalf("duplicate light kind border color %q in %+v", lc, got.Light.KindBorders)
		}
		seenDark[dc] = true
		seenLight[lc] = true
	}
	if got.Dark.ActiveBorder != got.Dark.KindBorders["go"] {
		t.Errorf("active Checks card border %q clobbered Go kind border %q", got.Dark.ActiveBorder, got.Dark.KindBorders["go"])
	}
	if got.Dark.ArcAnim != "wf-dash" || !got.Dark.NarrowOverflow || !got.Dark.ReducedRule {
		t.Fatalf("unexpected workflow animation/responsive probe: %+v", got)
	}
	if got.AfterSwapStep != "Review" || len(got.Dark.Links) != 5 {
		t.Fatalf("unexpected workflow live swap/links probe: %+v", got)
	}
}

func TestWorkflowDiagramTransitionsFromAgentThroughDoneToPublisherInABrowser(t *testing.T) {
	browser := requireChrome(t)
	f := newFixture()
	rec := record("KW-91", store.Queued, "Live agent to publisher", "running")
	rec.Plan = "1. Implement"
	rec.Task = task.Task{ID: "KW-91", Kind: task.KindNew}
	rec.History = []store.Event{
		{To: store.Found},
		{From: store.Found, To: store.Triaged},
		{From: store.Triaged, To: store.Approval},
		{From: store.Approval, To: store.Queued},
	}
	f.recs = []store.Record{rec}
	f.snap = queue.Snapshot{Claimed: []queue.Entry{{TaskID: "kw-91", Since: now}}}

	var mu sync.Mutex
	phase := 0 // 0: agent live, 1: worker finished in done/, 2: published PR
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
	f.page.Progress = func(taskID string) (RunProgress, bool, error) {
		mu.Lock()
		cur := phase
		mu.Unlock()
		if cur != 0 || !strings.EqualFold(taskID, "KW-91") {
			return RunProgress{}, false, nil
		}
		step := 7
		return RunProgress{
			TaskID:    "KW-91",
			Stage:     string(task.StageAgent),
			Round:     1,
			MaxRounds: 4,
			StepIndex: &step,
			StepTool:  "edit_file",
		}, true, nil
	}
	f.page.Left = func(taskID string) (RunLeft, error) {
		if !strings.EqualFold(taskID, "KW-91") {
			return RunLeft{}, fmt.Errorf("unexpected task %s", taskID)
		}
		return RunLeft{
			TaskID:  "KW-91",
			Outcome: string(task.ReadyForPR),
			Summary: "Ready to publish.",
			Rounds:  []RoundSummary{{N: 1, Checks: []LeftCheck{{Name: "test", OK: true, Took: 3 * time.Second}}, Review: &LeftReview{Clean: true}}},
		}, nil
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f.page.Addr = ln.Addr().String()

	handoffProbe := `(async () => {
		const wait = (ms) => new Promise((r) => setTimeout(r, ms));
		const until = async (pred, limit) => {
			for (let i = 0; i < limit; i++) {
				if (pred()) return true;
				await wait(250);
			}
			return false;
		};
		await until(() => document.documentElement.classList.contains('js'), 40);
		const agentLink = () => document.querySelector('a.wf-stage.wf-col-agent');
		agentLink()?.focus();
		const initialStep = document.querySelector('.wf-panel [aria-current="step"] .wf-name')?.textContent ?? '';
		const sawPublishing = await until(() => {
			const cap = document.querySelector('.wf-stage.wf-col-open_pr .wf-cap')?.textContent ?? '';
			const pubMod = document.querySelector('.wf-module.wf-mod-publisher');
			return cap === 'publishing' && Boolean(pubMod?.classList.contains('wf-mod-active'));
		}, 40);
		const focusKeptDuringDone = document.activeElement === agentLink();
		const liveDuringDone = document.getElementById('content')?.dataset.live === '1';
		const sawPublished = await until(() => {
			const cap = document.querySelector('.wf-stage.wf-col-open_pr .wf-cap')?.textContent ?? '';
			return cap === '#91 · open';
		}, 40);
		const focusKeptAtPublish = document.activeElement === agentLink();
		const idleAtPublish = document.getElementById('content')?.dataset.idleRefresh === '1' && !document.getElementById('content')?.dataset.live;
		const out = document.createElement('pre');
		out.id = 'probe-handoff';
		out.textContent = JSON.stringify({initialStep, sawPublishing, focusKeptDuringDone, liveDuringDone, sawPublished, focusKeptAtPublish, idleAtPublish});
		document.body.appendChild(out);
	})()`

	var injected atomic.Bool
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/left") {
			if injected.CompareAndSwap(false, true) {
				recW := httptest.NewRecorder()
				f.page.ServeHTTP(recW, r)
				for k, v := range recW.Header() {
					if k != "Content-Security-Policy" && k != "Content-Length" {
						w.Header()[k] = v
					}
				}
				w.WriteHeader(recW.Code)
				_, _ = w.Write([]byte(strings.Replace(recW.Body.String(), "</body>", "<script>"+handoffProbe+"</script></body>", 1)))
				return
			}
			mu.Lock()
			phase++
			switch phase {
			case 1:
				f.snap = queue.Snapshot{Done: []queue.Entry{{TaskID: "kw-91", Since: now}}}
			case 2:
				pubRec := rec
				pubRec.State = store.Published
				pubRec.PR, pubRec.PRURL = 91, "https://github.com/o/r/pull/91"
				pubRec.Reason = "pushed abc1234"
				pubRec.Runs = []store.Run{{TaskID: "KW-91", Stage: "run", FinishedAt: now, Outcome: string(task.ReadyForPR), Rounds: 1, ReviewStats: task.ReviewStats{CLIReviews: 1}}}
				f.recs = []store.Record{pubRec}
				f.snap = queue.Snapshot{}
			}
			mu.Unlock()
		}
		f.page.ServeHTTP(w, r)
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	dom := dumpDOMBudget(t, browser, "http://"+f.page.Addr+"/"+testKey+"/record/KW-91/left", 18000)
	m := regexp.MustCompile(`(?s)<pre id="probe-handoff">(.*?)</pre>`).FindStringSubmatch(dom)
	if m == nil {
		t.Fatalf("missing handoff probe:\n%.1000s", dom)
	}
	var got struct {
		InitialStep         string `json:"initialStep"`
		SawPublishing       bool   `json:"sawPublishing"`
		FocusKeptDuringDone bool   `json:"focusKeptDuringDone"`
		LiveDuringDone      bool   `json:"liveDuringDone"`
		SawPublished        bool   `json:"sawPublished"`
		FocusKeptAtPublish  bool   `json:"focusKeptAtPublish"`
		IdleAtPublish       bool   `json:"idleAtPublish"`
	}
	if err := json.Unmarshal([]byte(m[1]), &got); err != nil {
		t.Fatalf("unmarshal handoff probe %q: %v", m[1], err)
	}
	if got.InitialStep != "Agent" || !got.SawPublishing || !got.FocusKeptDuringDone || !got.LiveDuringDone || !got.SawPublished || !got.FocusKeptAtPublish || !got.IdleAtPublish {
		t.Fatalf("workflow live handoff probe failed: %+v", got)
	}
}

func TestLeftPerRoundHistoryDisclosuresAndThemesInABrowser(t *testing.T) {
	browser := requireChrome(t)
	f := newFixture()
	rec := record("KW-92", store.Published, "Per-round history browser check", "pushed")
	rec.PR = 92
	rec.Runs = []store.Run{{TaskID: "KW-92", Stage: "run", FinishedAt: now.Add(-5 * time.Minute), Outcome: string(task.ReadyForPR), Rounds: 3}}
	f.recs = []store.Record{rec}
	f.page.Left = func(string) (RunLeft, error) {
		return RunLeft{
			TaskID:     "KW-92",
			Outcome:    string(task.ReadyForPR),
			StartedAt:  now.Add(-20 * time.Minute),
			FinishedAt: now.Add(-5 * time.Minute),
			Rounds: []RoundSummary{
				{
					N:      1,
					Checks: []LeftCheck{{Name: "fmt", OK: true}, {Name: "cover", OK: false, Took: 24 * time.Second}},
					Failed: "cover", Tail: "--- FAIL: TestR1", TailAt: "/out/logs/round-1-cover.log",
				},
				{
					N:      2,
					Checks: []LeftCheck{{Name: "fmt", OK: true}, {Name: "cover", OK: true, Took: 20 * time.Second}},
					Review: &LeftReview{
						Seconds: 90, Blocking: 1, BySeverity: map[string]int{"major": 2},
						Findings: []LeftFinding{
							{Severity: "major", File: "a.go", Line: 5, Title: "Fix race."},
							{Severity: "major", File: "b.go", Line: 8, Title: "Question: Is nil possible?", Question: true},
						},
					},
				},
				{
					N:      3,
					Checks: []LeftCheck{{Name: "fmt", OK: true}, {Name: "cover", OK: true, Took: 18 * time.Second}},
					Review: &LeftReview{Seconds: 40, Clean: true},
				},
			},
		}, nil
	}
	f.page.TaskPasses = func(string) ([]PassLeft, error) {
		return []PassLeft{{
			Seq: 1,
			Left: RunLeft{
				TaskID:     "KW-92",
				Mode:       "implementing",
				FinishedAt: now.Add(-30 * time.Minute),
				Outcome:    string(task.Failed),
				Rounds: []RoundSummary{
					{N: 1, Checks: []LeftCheck{{Name: "vet", OK: false, Took: 2 * time.Second}}, Failed: "vet", Tail: "OLD_PASS_FAIL"},
					{N: 2, Checks: []LeftCheck{{Name: "vet", OK: true, Took: 2 * time.Second}}},
				},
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
				await wait(200);
			}
			return false;
		};
		await until(() => document.documentElement.classList.contains('js'), 40);
		const c1 = () => document.querySelector('details[data-disclosure="left-checks-r1"]');
		const c2 = () => document.querySelector('details[data-disclosure="left-checks-r2"]');
		const r2 = () => document.querySelector('details[data-disclosure="left-review-r2"]');
		const p1 = () => document.querySelector('details[data-disclosure="pass-kw-92-1"]');
		const p1c1 = () => document.querySelector('details[data-disclosure="pass-kw-92-1-checks-r1"]');
		const cLatest = document.querySelector('#checks .round-latest');
		const rLatest = document.querySelector('#review .round-latest');
		const initiallyCollapsed = Boolean(c1() && !c1().open && c2() && !c2().open && r2() && !r2().open && p1() && !p1().open);
		const ascendingChecks = Boolean(c1() && c2() && cLatest &&
			c1().getBoundingClientRect().bottom <= c2().getBoundingClientRect().top + 2 &&
			c2().getBoundingClientRect().bottom <= cLatest.getBoundingClientRect().top + 2);
		const ascendingReview = Boolean(r2() && rLatest &&
			r2().getBoundingClientRect().bottom <= rLatest.getBoundingClientRect().top + 2);
		const snapTheme = (theme) => {
			document.documentElement.dataset.theme = theme;
			const emptyBox = document.querySelector('#review .round-empty');
			const warnPill = document.querySelector('#review .state.warn');
			return {
				emptyBg: emptyBox ? getComputedStyle(emptyBox).backgroundColor : '',
				warnColor: warnPill ? getComputedStyle(warnPill).color : '',
			};
		};
		c1().querySelector('summary').click();
		r2().querySelector('summary').click();
		const opened = Boolean(c1().open && !c2().open && r2().open && !p1c1().open);
		const dark = snapTheme('dark');
		const light = snapTheme('light');
		const persistedKeys = await until(() => {
			const rawSaved = sessionStorage.getItem('agy-page-scroll') || '';
			return rawSaved.includes('left-checks-r1') && rawSaved.includes('left-review-r2') && !rawSaved.includes('pass-kw-92-1-checks-r1');
		}, 20);
		const out = document.createElement('pre');
		out.id = 'probe-round-history';
		out.textContent = JSON.stringify({initiallyCollapsed, ascendingChecks, ascendingReview, opened, persistedKeys, dark, light});
		document.body.appendChild(out);
	})()`

	var injected atomic.Bool
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/"+testKey+"/record/KW-92/left" && injected.CompareAndSwap(false, true) {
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

	dom := dumpDOM(t, browser, "http://"+f.page.Addr+"/"+testKey+"/record/KW-92/left")
	m := regexp.MustCompile(`(?s)<pre id="probe-round-history">(.*?)</pre>`).FindStringSubmatch(dom)
	if m == nil {
		t.Fatalf("missing round history probe:\n%.1000s", dom)
	}
	type themeSnap struct {
		EmptyBg   string `json:"emptyBg"`
		WarnColor string `json:"warnColor"`
	}
	var got struct {
		InitiallyCollapsed bool      `json:"initiallyCollapsed"`
		AscendingChecks    bool      `json:"ascendingChecks"`
		AscendingReview    bool      `json:"ascendingReview"`
		Opened             bool      `json:"opened"`
		PersistedKeys      bool      `json:"persistedKeys"`
		Dark               themeSnap `json:"dark"`
		Light              themeSnap `json:"light"`
	}
	if err := json.Unmarshal([]byte(m[1]), &got); err != nil {
		t.Fatalf("unmarshal round history probe %q: %v", m[1], err)
	}
	if !got.InitiallyCollapsed || !got.AscendingChecks || !got.AscendingReview || !got.Opened || !got.PersistedKeys {
		t.Fatalf("round history browser probe failed: %+v", got)
	}
	if got.Dark.EmptyBg == "" || got.Dark.EmptyBg == got.Light.EmptyBg || got.Dark.WarnColor == "" || got.Dark.WarnColor == got.Light.WarnColor {
		t.Fatalf("round history theme colors did not adapt: dark=%+v light=%+v", got.Dark, got.Light)
	}
}

func TestLeftPatchDisclosureCollapsesByDefaultAndPersistsAcrossRefreshInABrowser(t *testing.T) {
	browser := requireChrome(t)
	f := newFixture()
	rec := record("KW-93", store.Queued, "Patch disclosure browser check", "running")
	rec.Runs = []store.Run{{TaskID: "KW-93-r1", Stage: "run", FinishedAt: now.Add(-10 * time.Minute), Outcome: string(task.NeedsHuman), Rounds: 1}}
	f.recs = []store.Record{rec}
	f.snap = queue.Snapshot{Claimed: []queue.Entry{{TaskID: "kw-93", Since: now.Add(-2 * time.Minute)}}}

	var liveStep atomic.Int32
	liveStep.Store(7)
	f.page.Progress = func(taskID string) (RunProgress, bool, error) {
		if !strings.EqualFold(taskID, "KW-93") {
			return RunProgress{}, false, nil
		}
		s := int(liveStep.Load())
		return RunProgress{
			TaskID:         "KW-93",
			Mode:           "continue",
			Stage:          string(task.StageAgent),
			Round:          1,
			MaxRounds:      4,
			StartedAt:      now.Add(-2 * time.Minute),
			UpdatedAt:      now.Add(-5 * time.Second),
			StepIndex:      &s,
			StepBreadcrumb: fmt.Sprintf("step %d edit_file patch.go", s),
		}, true, nil
	}
	multiPatch := "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1 +1 @@\n-old\n+newA\n+newB\n" +
		"diff --git a/b.go b/b.go\n--- a/b.go\n+++ b/b.go\n@@ -1 +1 @@\n same\n"
	f.page.Left = func(string) (RunLeft, error) {
		return RunLeft{
			TaskID:   "KW-93-r1",
			Outcome:  string(task.NeedsHuman),
			Reason:   "checks failed",
			Patch:    multiPatch,
			PatchCut: true,
			PatchAt:  "/out/change.patch",
		}, nil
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
		const patchSec = document.getElementById('patch');
		const patchDet = () => document.querySelector('#patch details[data-disclosure="patch-kw-93"]');
		const summaryText = patchDet()?.querySelector('summary')?.textContent || '';
		const initiallyCollapsed = Boolean(patchSec && patchDet() && !patchDet().open);
		const snapTheme = (theme) => {
			document.documentElement.dataset.theme = theme;
			const addEl = patchDet()?.querySelector('.patch-add');
			const delEl = patchDet()?.querySelector('.patch-del');
			return {
				add: addEl ? getComputedStyle(addEl).color : '',
				del: delEl ? getComputedStyle(delEl).color : '',
			};
		};
		const dark = snapTheme('dark');
		const light = snapTheme('light');
		patchDet().querySelector('summary').click();
		const openedAfterClick = Boolean(patchDet() && patchDet().open);
		const diffHeight = patchDet()?.querySelector('.pass-body pre.diff')?.getBoundingClientRect().height || 0;
		const persistedKey = await until(() => (sessionStorage.getItem('agy-page-scroll') || '').includes('patch-kw-93'), 20);
		const refreshed = await until(() => document.getElementById('active-pass')?.textContent.includes('step 8 edit_file patch.go'), 40);
		const stayedOpen = Boolean(patchDet() && patchDet().open);
		const out = document.createElement('pre');
		out.id = 'probe-patch';
		out.textContent = JSON.stringify({initiallyCollapsed, summaryText, dark, light, openedAfterClick, diffHeight, persistedKey, refreshed, stayedOpen});
		document.body.appendChild(out);
	})()`

	var injected atomic.Bool
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/"+testKey+"/record/KW-93/left" {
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

	dom := dumpDOMBudget(t, browser, "http://"+f.page.Addr+"/"+testKey+"/record/KW-93/left", 15000)
	m := regexp.MustCompile(`(?s)<pre id="probe-patch">(.*?)</pre>`).FindStringSubmatch(dom)
	if m == nil {
		t.Fatalf("missing patch browser probe:\n%.1000s", dom)
	}
	type patchColors struct {
		Add string `json:"add"`
		Del string `json:"del"`
	}
	var got struct {
		InitiallyCollapsed bool        `json:"initiallyCollapsed"`
		SummaryText        string      `json:"summaryText"`
		Dark               patchColors `json:"dark"`
		Light              patchColors `json:"light"`
		OpenedAfterClick   bool        `json:"openedAfterClick"`
		DiffHeight         float64     `json:"diffHeight"`
		PersistedKey       bool        `json:"persistedKey"`
		Refreshed          bool        `json:"refreshed"`
		StayedOpen         bool        `json:"stayedOpen"`
	}
	if err := json.Unmarshal([]byte(m[1]), &got); err != nil {
		t.Fatalf("unmarshal patch probe %q: %v", m[1], err)
	}
	if !got.InitiallyCollapsed || !got.OpenedAfterClick || got.DiffHeight <= 0 || !got.PersistedKey || !got.Refreshed || !got.StayedOpen {
		t.Fatalf("patch disclosure browser probe failed: %+v", got)
	}
	for _, want := range []string{"The patch", "2 files", "+2", "-1", "truncated"} {
		if !strings.Contains(got.SummaryText, want) {
			t.Errorf("patch summary %q missing %q", got.SummaryText, want)
		}
	}
	if got.Dark.Add == "" || got.Dark.Del == "" || got.Dark.Add == got.Dark.Del || got.Dark.Add == got.Light.Add || got.Dark.Del == got.Light.Del {
		t.Fatalf("patch summary diff colors did not adapt across dark/light themes: dark=%+v light=%+v", got.Dark, got.Light)
	}
}
