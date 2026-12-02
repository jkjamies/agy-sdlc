package page

import (
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
)

func TestWorkflowHydratorPodStatesConnectorsAndGuards(t *testing.T) {
	t.Parallel()

	connState := func(hyd WorkflowHydrator, id string) string {
		for _, c := range hyd.Connectors {
			if c.ID == id {
				return c.State
			}
		}
		return ""
	}

	// 1. Live Found hydration with step progress keeps Triage & Plan pending ("waiting hydrate") and illuminates pod + connectors.
	foundRec := record("KW-HYD-1", store.Found, "Hydrate links", "hydrating context")
	idx := 2
	wfLiveStep := BuildWorkflow(Row{
		Record:   foundRec,
		Spinning: true,
		Hydration: HydrationInfo{
			HasBundle:   true,
			NativeItems: 3,
			StagedFiles: 2,
			TotalLinks:  2,
			MCPTools:    3,
		},
		LivePlan: &PlanProgress{
			Stage:          "hydrating",
			StepIndex:      &idx,
			StepTool:       "read_file",
			StepBreadcrumb: "step 2 · read_file",
		},
	}, nil)
	if wfLiveStep.Hydrator.State != "active" {
		t.Errorf("live step Hydrator.State = %q, want active", wfLiveStep.Hydrator.State)
	}
	if n := wfLiveStep.Hydrator.Native; n.State != StageDone || n.Caption != "3 items · 2 files" {
		t.Errorf("live Native = %+v, want done (3 items · 2 files)", n)
	}
	if m := wfLiveStep.Hydrator.MCP; m.State != StageActive || m.Kind != KindLLM || m.Caption != "step 2 · read_file" {
		t.Errorf("live MCP = %+v, want active LLM step caption", m)
	}
	if connState(wfLiveStep.Hydrator, "call") != "active" || connState(wfLiveStep.Hydrator, "return") != "active" {
		t.Errorf("live connectors = %+v, want active/active", wfLiveStep.Hydrator.Connectors)
	}
	if got := stageByID(t, wfLiveStep, "triage"); got.State != StageTodo || got.Caption != "waiting hydrate" {
		t.Errorf("triage during live hydrate = %+v, want todo (waiting hydrate)", got)
	}
	if got := stageByID(t, wfLiveStep, "plan"); got.State != StageTodo || got.Caption != "waiting hydrate" {
		t.Errorf("plan during live hydrate = %+v, want todo (waiting hydrate)", got)
	}
	if !strings.Contains(wfLiveStep.Summary, "Hydrator MCP (active)") {
		t.Errorf("Summary during live hydrate = %q, want hydrator note", wfLiveStep.Summary)
	}

	// 2. Live Triaged hydration (rehydrate on edit/replan) with links count and default "hydrating" caption.
	triagedRec := record("KW-HYD-2", store.Triaged, "Rehydrate before plan", "hydrating")
	wfLiveLinks := BuildWorkflow(Row{
		Record:   triagedRec,
		Spinning: true,
		Hydration: HydrationInfo{
			HasBundle:     true,
			StagedFiles:   1,
			TotalLinks:    3,
			HydratedLinks: 1,
			MCPTools:      2,
		},
		LivePlan: &PlanProgress{Stage: "hydrate"},
	}, nil)
	if wfLiveLinks.Hydrator.Native.Caption != "1 file" {
		t.Errorf("Native 1 file caption = %q, want 1 file", wfLiveLinks.Hydrator.Native.Caption)
	}
	if wfLiveLinks.Hydrator.MCP.Caption != "1/3 links" {
		t.Errorf("MCP live links caption = %q, want 1/3 links", wfLiveLinks.Hydrator.MCP.Caption)
	}
	if got := stageByID(t, wfLiveLinks, "plan"); got.State != StageTodo || got.Caption != "waiting hydrate" {
		t.Errorf("plan during Triaged live hydrate = %+v, want todo (waiting hydrate)", got)
	}
	wfLiveBlank := BuildWorkflow(Row{
		Record:   foundRec,
		Spinning: true,
		LivePlan: &PlanProgress{Stage: "hydrating"},
	}, nil)
	if wfLiveBlank.Hydrator.MCP.Caption != "hydrating" {
		t.Errorf("MCP live blank caption = %q, want hydrating", wfLiveBlank.Hydrator.MCP.Caption)
	}

	// 3. Soft-failure / warning states: non-blocking amber StageNeed with StateLabel "warning" and pod State "warn".
	warnCases := []struct {
		name string
		hyd  HydrationInfo
		runs []store.Run
		want string
	}{
		{
			name: "partial links warn",
			hyd:  HydrationInfo{HasBundle: true, NativeItems: 1, TotalLinks: 3, HydratedLinks: 1, LinkWarnings: 2, MCPTools: 2},
			want: "1/3 · warn",
		},
		{
			name: "link warnings only",
			hyd:  HydrationInfo{HasBundle: true, LinkWarnings: 1, MCPTools: 2},
			want: "1 link warn",
		},
		{
			name: "mcp warnings only",
			hyd:  HydrationInfo{HasBundle: true, MCPWarnings: 2, MCPTools: 2},
			want: "2 warnings",
		},
		{
			name: "failed hydrate run soft failure",
			hyd:  HydrationInfo{HasBundle: true, MCPTools: 2},
			runs: []store.Run{{Stage: "hydrate", Outcome: "failed"}},
			want: "soft failure",
		},
	}
	for _, tc := range warnCases {
		r := record("KW-HYD-W", store.Planned, "Warn case", "planned")
		r.Runs = tc.runs
		wfW := BuildWorkflow(Row{Record: r, Hydration: tc.hyd}, nil)
		if wfW.Hydrator.State != "warn" {
			t.Errorf("%s Hydrator.State = %q, want warn", tc.name, wfW.Hydrator.State)
		}
		if m := wfW.Hydrator.MCP; m.State != StageNeed || m.Tone != "need" || m.StateLabel != "warning" || m.Kind != KindLLM || m.Caption != tc.want {
			t.Errorf("%s MCP = %+v, want need/warning LLM %q", tc.name, m, tc.want)
		}
		if connState(wfW.Hydrator, "call") != "done" || connState(wfW.Hydrator, "return") != "warn" {
			t.Errorf("%s connectors = %+v, want call=done return=warn", tc.name, wfW.Hydrator.Connectors)
		}
		if !strings.Contains(wfW.Summary, "hydrator MCP warning") {
			t.Errorf("%s Summary = %q, want hydrator soft warning", tc.name, wfW.Summary)
		}
	}

	// 4. Done variants (links, mcp items, unchanged run, default hydrated) and pruned/disabled/todo/not-run variants.
	doneCases := []struct {
		name string
		hyd  HydrationInfo
		runs []store.Run
		want string
	}{
		{"links", HydrationInfo{HasBundle: true, TotalLinks: 2, HydratedLinks: 2, MCPTools: 2}, nil, "2/2 links"},
		{"mcp items", HydrationInfo{HasBundle: true, MCPItems: 2, MCPTools: 2, MCPTicketMode: true}, nil, "2 items"},
		{"mixed ticket items over links", HydrationInfo{HasBundle: true, TotalLinks: 1, HydratedLinks: 0, MCPItems: 2, MCPTools: 2, MCPTicketMode: true}, nil, "2 items"},
		{"unchanged", HydrationInfo{HasBundle: true, MCPTools: 2, MCPTicketMode: true}, []store.Run{{Stage: "hydrate", Outcome: "unchanged"}}, "unchanged"},
		{"hydrated run", HydrationInfo{HasBundle: true, MCPTools: 2}, []store.Run{{Stage: "hydrate", Outcome: "hydrated"}}, "hydrated"},
	}
	for _, tc := range doneCases {
		r := record("KW-HYD-D", store.Planned, "Done case", "planned")
		r.Runs = tc.runs
		wfD := BuildWorkflow(Row{Record: r, Hydration: tc.hyd}, nil)
		if m := wfD.Hydrator.MCP; m.State != StageDone || m.Kind != KindLLM || m.Caption != tc.want {
			t.Errorf("%s MCP = %+v, want done LLM %q", tc.name, m, tc.want)
		}
		if connState(wfD.Hydrator, "return") != "done" {
			t.Errorf("%s return connector = %q, want done", tc.name, connState(wfD.Hydrator, "return"))
		}
	}

	// 5. Skipped, pending, disabled, and pruned cases.
	prunedRec := record("KW-HYD-P", store.Merged, "Pruned record", "merged")
	prunedRec.Pruned = true
	wfPruned := BuildWorkflow(Row{Record: prunedRec, Hydration: HydrationInfo{MCPTools: 2}}, nil)
	if n := wfPruned.Hydrator.Native; n.State != StageDone || n.Caption != "pruned" {
		t.Errorf("pruned Native = %+v, want done (pruned)", n)
	}
	if m := wfPruned.Hydrator.MCP; m.State != StageSkipped || m.Kind != KindGo || m.Caption != "no links" {
		t.Errorf("pruned MCP = %+v, want skipped Go (no links)", m)
	}

	schedRec := record("KW-HYD-S", store.Found, "Schedule run", "found")
	schedRec.Source = "schedule:daily"
	schedRec.Ticket.Source = "schedule"
	wfSched := BuildWorkflow(Row{Record: schedRec}, nil)
	if wfSched.Hydrator.Native.State != StageSkipped || wfSched.Hydrator.Native.Caption != "schedule" {
		t.Errorf("schedule Native = %+v, want skipped (schedule)", wfSched.Hydrator.Native)
	}
	if wfSched.Hydrator.MCP.State != StageSkipped || wfSched.Hydrator.MCP.Kind != KindGo || wfSched.Hydrator.MCP.Caption != "schedule" {
		t.Errorf("schedule MCP = %+v, want skipped Go (schedule)", wfSched.Hydrator.MCP)
	}
	if connState(wfSched.Hydrator, "call") != "unused" || connState(wfSched.Hydrator, "return") != "unused" {
		t.Errorf("schedule connectors = %+v, want unused/unused", wfSched.Hydrator.Connectors)
	}

	adoptedRec := record("KW-HYD-A", store.Published, "Adopted PR", "watching")
	adoptedRec.Source = "github-pr:owner/repo"
	adoptedRec.Ticket.Source = "github-pr"
	adoptedRec.History = []store.Event{{At: now.Add(-time.Hour), To: store.Published, Why: "adopted"}}
	wfAdopted := BuildWorkflow(Row{Record: adoptedRec}, nil)
	if wfAdopted.Hydrator.Native.State != StageSkipped || wfAdopted.Hydrator.Native.Caption != "adopted PR" {
		t.Errorf("adopted Native = %+v, want skipped (adopted PR)", wfAdopted.Hydrator.Native)
	}
	if wfAdopted.Hydrator.MCP.State != StageSkipped || wfAdopted.Hydrator.MCP.Caption != "adopted PR" {
		t.Errorf("adopted MCP = %+v, want skipped (adopted PR)", wfAdopted.Hydrator.MCP)
	}

	wfDisabled := BuildWorkflow(Row{
		Record:    foundRec,
		Hydration: HydrationInfo{NativeDisabled: true, MCPDisabled: true, MCPTools: 2},
	}, nil)
	if wfDisabled.Hydrator.Native.State != StageSkipped || wfDisabled.Hydrator.Native.Caption != "disabled" {
		t.Errorf("disabled Native = %+v, want skipped (disabled)", wfDisabled.Hydrator.Native)
	}
	if wfDisabled.Hydrator.MCP.State != StageSkipped || wfDisabled.Hydrator.MCP.Kind != KindGo || wfDisabled.Hydrator.MCP.Caption != "disabled" {
		t.Errorf("disabled MCP = %+v, want skipped Go (disabled)", wfDisabled.Hydrator.MCP)
	}

	wfNoLinks := BuildWorkflow(Row{
		Record:    foundRec,
		Hydration: HydrationInfo{HasBundle: true, NativeItems: 1, MCPTools: 2},
	}, nil)
	if wfNoLinks.Hydrator.MCP.State != StageSkipped || wfNoLinks.Hydrator.MCP.Kind != KindGo || wfNoLinks.Hydrator.MCP.Caption != "no links" {
		t.Errorf("no links MCP = %+v, want skipped Go (no links)", wfNoLinks.Hydrator.MCP)
	}
	if connState(wfNoLinks.Hydrator, "call") != "done" || connState(wfNoLinks.Hydrator, "return") != "done" {
		t.Errorf("native-done + mcp-skipped connectors = %+v, want done/done", wfNoLinks.Hydrator.Connectors)
	}

	wfPending := BuildWorkflow(Row{
		Record:    foundRec,
		Hydration: HydrationInfo{TotalLinks: 2, MCPTools: 2},
	}, nil)
	if wfPending.Hydrator.Native.State != StageTodo || wfPending.Hydrator.Native.Caption != "pending" {
		t.Errorf("pending Native = %+v, want todo (pending)", wfPending.Hydrator.Native)
	}
	if wfPending.Hydrator.MCP.State != StageTodo || wfPending.Hydrator.MCP.Kind != KindLLM || wfPending.Hydrator.MCP.Caption != "0/2 links" {
		t.Errorf("pending MCP with links = %+v, want todo LLM (0/2 links)", wfPending.Hydrator.MCP)
	}

	wfPendingNoCount := BuildWorkflow(Row{
		Record:    foundRec,
		Hydration: HydrationInfo{MCPTools: 2},
	}, nil)
	if wfPendingNoCount.Hydrator.MCP.State != StageTodo || wfPendingNoCount.Hydrator.MCP.Caption != "pending" {
		t.Errorf("pending MCP = %+v, want todo (pending)", wfPendingNoCount.Hydrator.MCP)
	}

	plannedRec := record("KW-HYD-NR", store.Planned, "Skipped unhydrated links", "planned")
	wfNotRun := BuildWorkflow(Row{
		Record:    plannedRec,
		Hydration: HydrationInfo{HasBundle: true, NativeItems: 1, TotalLinks: 2, MCPTools: 2},
	}, nil)
	if wfNotRun.Hydrator.MCP.State != StageSkipped || wfNotRun.Hydrator.MCP.Kind != KindGo || wfNotRun.Hydrator.MCP.Caption != "not run" {
		t.Errorf("post-found unhydrated links MCP = %+v, want skipped Go (not run)", wfNotRun.Hydrator.MCP)
	}

	// 6. Ticket-mode MCP with zero links stays pending in Found/Triaged and settles to "not run" (never "no links") post-Found.
	wfTicketPending := BuildWorkflow(Row{
		Record:    foundRec,
		Hydration: HydrationInfo{HasBundle: true, NativeItems: 2, MCPTools: 2, MCPTicketMode: true},
	}, nil)
	if m := wfTicketPending.Hydrator.MCP; m.State != StageTodo || m.Kind != KindLLM || m.Caption != "pending" {
		t.Errorf("ticket-mode 0-link pending MCP = %+v, want todo LLM (pending)", m)
	}
	wfTicketNotRun := BuildWorkflow(Row{
		Record:    plannedRec,
		Hydration: HydrationInfo{HasBundle: true, NativeItems: 2, MCPTools: 2, MCPTicketMode: true},
	}, nil)
	if m := wfTicketNotRun.Hydrator.MCP; m.State != StageSkipped || m.Kind != KindGo || m.Caption != "not run" {
		t.Errorf("ticket-mode 0-link post-found MCP = %+v, want skipped Go (not run)", m)
	}
}
