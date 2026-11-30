package orchestrator

import (
	"context"
	"fmt"
	"testing"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
	"github.com/jkjamies/agy-sdlc/internal/planner/planner"
	"github.com/jkjamies/agy-sdlc/internal/platform/lock"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
)

type busyModel struct {
	routeBusyID  string
	triageBusyID string
	planBusyID   string
}

func (b *busyModel) Route(_ context.Context, in planner.Input, _ []repoconfig.Config) ([]string, error) {
	if in.ID == b.routeBusyID {
		return nil, fmt.Errorf("agent busy: %w", lock.ErrBusy)
	}
	return []string{"kodalitywasm"}, nil
}

func (b *busyModel) Triage(_ context.Context, in planner.Input) (Triage, error) {
	if in.ID == b.triageBusyID {
		return Triage{}, fmt.Errorf("agent busy: %w", lock.ErrBusy)
	}
	return Triage{Workable: true, Kind: "feature", Risk: "low", Reason: "ok"}, nil
}

func (b *busyModel) GrillPlan(_ context.Context, in planner.Input) (string, []string, error) {
	if in.ID == b.planBusyID {
		return "", nil, fmt.Errorf("agent busy: %w", lock.ErrBusy)
	}
	return "1. Do it", nil, nil
}

func (b *busyModel) Plan(c context.Context, in planner.Input) (string, error) {
	p, _, err := b.GrillPlan(c, in)
	return p, err
}

func TestErrBusyFromRouterTriagerOrPlannerDefersWithoutCountingFailureOrModelDown(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tk1 := tickets.Ticket{Source: "jira", Key: "KW-1", URL: "https://x.atlassian.net/browse/KW-1", Title: "T1", Body: "B1", Unrouted: "no repo label"}
	tk2 := tickets.Ticket{Source: "jira", Key: "KW-2", URL: "https://x.atlassian.net/browse/KW-2", Title: "T2", Body: "B2", Unrouted: "no repo label"}
	e.src.tickets = map[string]tickets.Ticket{"KW-1": tk1, "KW-2": tk2}
	e.o.RepoList = func() ([]repoconfig.Config, error) {
		return []repoconfig.Config{
			{Name: "kodalitywasm", CloneURL: "https://github.com/o/r.git", BaseBranch: "main"},
			{Name: "other", CloneURL: "https://github.com/o/other.git", BaseBranch: "main"},
		}, nil
	}

	bm := &busyModel{routeBusyID: "KW-1"}
	e.o.Triager, e.o.Planner = bm, bm

	// Pass 1: intake creates both records; KW-1's Route returns ErrBusy, while KW-2 still routes and triages (modelDown stays false).
	if err := e.o.Tick(ctx); err != nil {
		t.Fatalf("Tick 1 (Route ErrBusy) = %v; want nil", err)
	}
	r1, _, _ := e.table.Get("KW-1")
	r2, _, _ := e.table.Get("KW-2")
	if r1.State != store.Found || r1.Failures != 0 {
		t.Fatalf("KW-1 after Route ErrBusy = (%s, failures=%d); want (found, 0)", r1.State, r1.Failures)
	}
	if r2.State != store.Triaged || r2.Failures != 0 {
		t.Fatalf("KW-2 after sibling Route ErrBusy = (%s, failures=%d); want (triaged, 0)", r2.State, r2.Failures)
	}

	// Pass 2: KW-1's Triage returns ErrBusy, KW-2's GrillPlan returns ErrBusy; neither increments Failures.
	bm.routeBusyID = ""
	bm.triageBusyID = "KW-1"
	bm.planBusyID = "KW-2"
	if err := e.o.Tick(ctx); err != nil {
		t.Fatalf("Tick 2 (Triage/Plan ErrBusy) = %v; want nil", err)
	}
	r1, _, _ = e.table.Get("KW-1")
	r2, _, _ = e.table.Get("KW-2")
	if r1.State != store.Found || r1.Failures != 0 {
		t.Fatalf("KW-1 after Triage ErrBusy = (%s, failures=%d); want (found, 0)", r1.State, r1.Failures)
	}
	if r2.State != store.Triaged || r2.Failures != 0 {
		t.Fatalf("KW-2 after Plan ErrBusy = (%s, failures=%d); want (triaged, 0)", r2.State, r2.Failures)
	}

	// Pass 3: once free, both advance cleanly.
	bm.triageBusyID, bm.planBusyID = "", ""
	if err := e.o.Tick(ctx); err != nil {
		t.Fatalf("Tick 3 = %v", err)
	}
	r1, _, _ = e.table.Get("KW-1")
	r2, _, _ = e.table.Get("KW-2")
	if r1.State != store.Triaged || r2.State != store.Planned {
		t.Fatalf("after recovery: KW-1=%s, KW-2=%s; want triaged and planned", r1.State, r2.State)
	}
}
