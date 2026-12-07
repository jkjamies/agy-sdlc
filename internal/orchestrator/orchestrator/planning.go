package orchestrator

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
	"github.com/jkjamies/agy-sdlc/internal/planner/planner"
	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/jkjamies/agy-sdlc/internal/platform/lock"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

func validRoutedRepos(routed []string, candidates []repoconfig.Config) []string {
	var out []string
	for _, r := range routed {
		for _, c := range candidates {
			if strings.EqualFold(strings.TrimSpace(r), c.Name) && !slices.Contains(out, c.Name) {
				out = append(out, c.Name)
				break
			}
		}
	}
	return out
}

func (o *Orchestrator) claimedByChild(t tickets.Ticket, repo string) bool {
	cid := RecordIDForRepo(t, repo)
	if cid == RecordID(t) {
		return false
	}
	r, ok, err := o.Table.Get(cid)
	return err == nil && ok && r.State != store.Closed && r.State != store.Dropped
}

func (o *Orchestrator) pickPrimaryRepo(t tickets.Ticket, repos []string) string {
	if t.Repo != "" && slices.Contains(repos, t.Repo) && !o.claimedByChild(t, t.Repo) {
		return t.Repo
	}
	for _, repo := range repos {
		if !o.claimedByChild(t, repo) {
			return repo
		}
	}
	return ""
}

func effectiveRepos(t tickets.Ticket) []string {
	var out []string
	for _, r := range t.Repos {
		if r != "" && !slices.Contains(out, r) {
			out = append(out, r)
		}
	}
	if len(out) == 0 && t.Repo != "" {
		return []string{t.Repo}
	}
	return out
}

func (o *Orchestrator) reread(ctx context.Context, rec *store.Record, sources []tickets.Source) (tickets.Ticket, bool, error) {
	src, err := find(sources, rec.Source)
	if err != nil {
		return tickets.Ticket{}, false, err
	}
	t, ok, err := src.Get(ctx, rec.Ticket.Key)
	if err != nil || !ok {
		return t, ok, err
	}
	if rec.Ticket.Repo != "" {
		repos := effectiveRepos(t)
		if len(repos) == 0 && tickets.HasRepoLabel(t.Labels) {
			t.Repo = ""
			return t, true, nil
		}
		if len(repos) > 0 && !slices.Contains(repos, rec.Ticket.Repo) {
			if rec.ID != RecordID(t) {
				return t, false, nil
			}
			var unclaimed []string
			for _, repo := range repos {
				if !o.claimedByChild(t, repo) {
					unclaimed = append(unclaimed, repo)
				}
			}
			if len(unclaimed) == 0 {
				return t, false, nil
			}
			t.Repo = unclaimed[0]
			if len(t.Repos) > 0 || len(unclaimed) > 1 {
				t.Repos = unclaimed
			}
		}
		if (len(repos) == 0 && !tickets.HasRepoLabel(t.Labels)) || slices.Contains(repos, rec.Ticket.Repo) {
			t.Repo = rec.Ticket.Repo
			if len(t.Repos) > 0 || len(rec.Ticket.Repos) > 0 {
				t.Repos = o.unspawnedRepos(*rec, t)
			}
			t.Unrouted = ""
		}
	}
	return t, true, nil
}

func (o *Orchestrator) hasRepoRecord(t tickets.Ticket, repo string) bool {
	cid := RecordIDForRepo(t, repo)
	if cid == RecordID(t) {
		return false
	}
	r, ok, err := o.Table.Get(cid)
	if err != nil || !ok {
		return false
	}
	if r.State != store.Closed || r.PR != 0 {
		return true
	}
	return len(r.Notes) > 0 || (r.SuppressRepickup && !tickets.HasRepoLabelFor(t.Labels, repo))
}

func (o *Orchestrator) unspawnedRepos(rec store.Record, t tickets.Ticket) []string {
	if rec.ID != RecordID(t) || len(t.Repos) <= 1 {
		return []string{rec.Ticket.Repo}
	}
	out := []string{rec.Ticket.Repo}
	for _, repo := range t.Repos {
		if strings.EqualFold(repo, rec.Ticket.Repo) || o.hasRepoRecord(t, repo) {
			continue
		}
		if !slices.Contains(out, repo) {
			out = append(out, repo)
		}
	}
	return out
}

func ticketRepos(t tickets.Ticket) []string {
	var out []string
	add := func(r string) {
		r = strings.TrimSpace(r)
		if r == "" {
			return
		}
		for _, existing := range out {
			if strings.EqualFold(existing, r) {
				return
			}
		}
		out = append(out, strings.ToLower(r))
	}
	add(t.Repo)
	for _, r := range t.Repos {
		add(r)
	}
	slices.Sort(out)
	return out
}

func sameRepos(a, b tickets.Ticket) bool {
	return slices.Equal(ticketRepos(a), ticketRepos(b))
}

func (o *Orchestrator) collectModels(ctx context.Context, sources []tickets.Source) error {
	_, err := o.collectModelsPass(ctx, sources)
	return err
}

func (o *Orchestrator) collectModelsPass(ctx context.Context, sources []tickets.Source) (map[string]postSkip, error) {
	if o.Pool == nil {
		return nil, nil
	}
	results := o.Pool.Drain()
	if len(results) == 0 {
		return nil, nil
	}
	var errs []error
	skips := make(map[string]postSkip)
	for _, res := range results {
		rec, ok, err := o.Table.Get(res.id)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", res.id, err))
			continue
		}
		if !ok || !o.modelResultMatches(rec, res) {
			continue
		}
		before := rec
		var stepErrs []error
		closed := false
		if (res.kind == store.Found || res.kind == store.Triaged) && o.Sources != nil && hasTicket(rec) {
			tk, stillOK, rerr := o.reread(ctx, &rec, sources)
			if rerr != nil {
				errs = append(errs, fmt.Errorf("%s: %w", rec.ID, rerr))
				continue
			}
			if !stillOK {
				rec.Move(store.Closed, "the ticket no longer qualifies", o.Now())
				closed = true
			} else if !sameTicketSnapshot(snapshotTicket(tk), res.snap) {
				continue
			}
		}
		if !closed {
			if stepErr := o.applyModelResult(&rec, res, o.Now()); stepErr != nil {
				stepErrs = append(stepErrs, stepErr)
			}
		}
		nextSkip, finErr := o.finishRecord(ctx, before, &rec, sources, skips[rec.ID])
		if nextSkip.note || nextSkip.handOff {
			skips[rec.ID] = nextSkip
		}
		if finErr != nil {
			stepErrs = append(stepErrs, finErr)
		}
		if joined := errors.Join(stepErrs...); joined != nil {
			errs = append(errs, fmt.Errorf("%s: %w", rec.ID, joined))
		}
	}
	return skips, errors.Join(errs...)
}

func (o *Orchestrator) modelResultMatches(rec store.Record, res modelResult) bool {
	if rec.State != res.kind || o.Pool.InFlight(rec.ID) {
		return false
	}
	if !sameTicketSnapshot(snapshotTicket(rec.Ticket), res.snap) {
		return false
	}
	if res.kind == store.Triaged {
		return rec.Kind == res.recKind && rec.Risk == res.recRisk && slices.Equal(rec.Discussion, res.disc)
	}
	return true
}

func plannerInput(rec store.Record) planner.Input {
	return plannerInputWithContext(rec, nil)
}

func plannerInputWithContext(rec store.Record, cb *ctxbundle.Bundle) planner.Input {
	return planner.Input{
		ID:           rec.ID,
		Source:       rec.Ticket.Source,
		Key:          rec.Ticket.Key,
		URL:          rec.Ticket.URL,
		Title:        rec.Ticket.Title,
		Body:         rec.Ticket.Body,
		Repo:         rec.Ticket.Repo,
		Components:   slices.Clone(rec.Ticket.Components),
		Labels:       slices.Clone(rec.Ticket.Labels),
		Kind:         rec.Kind,
		Risk:         rec.Risk,
		Model:        rec.Model,
		PriorPlan:    rec.PriorPlan,
		PriorTicket:  rec.PriorTicket,
		PriorTargets: task.ClonePlanTargets(rec.PriorTargets),
		Discussion:   slices.Clone(rec.Discussion),
		Context:      cloneBundle(cb),
	}
}

func canRoute(t Triager) bool {
	if _, ok := t.(StageRouter); ok {
		return true
	}
	_, ok := t.(Router)
	return ok
}

func callRouteStage(ctx context.Context, t Triager, rec store.Record, repos []repoconfig.Config) ([]string, *StageRun, error) {
	return callRouteInput(ctx, t, plannerInput(rec), repos)
}

func callRouteInput(ctx context.Context, t Triager, in planner.Input, repos []repoconfig.Config) ([]string, *StageRun, error) {
	if sr, ok := t.(StageRouter); ok {
		return sr.RouteStage(ctx, in, repos)
	}
	if r, ok := t.(Router); ok {
		routed, err := r.Route(ctx, in, repos)
		return routed, nil, err
	}
	return nil, nil, nil
}

func callTriageStage(ctx context.Context, t Triager, rec store.Record) (Triage, *StageRun, error) {
	return callTriageInput(ctx, t, plannerInput(rec))
}

func callTriageInput(ctx context.Context, t Triager, in planner.Input) (Triage, *StageRun, error) {
	if st, ok := t.(StageTriager); ok {
		return st.TriageStage(ctx, in)
	}
	tr, err := t.Triage(ctx, in)
	return tr, nil, err
}

func canCombine(t Triager, p Planner) bool {
	if t == nil || p == nil {
		return false
	}
	if sc, ok := t.(StageCombinedTriager); ok {
		return sc.CanCombine(p)
	}
	if c, ok := t.(CombinedTriager); ok {
		return c.CanCombine(p)
	}
	return false
}

func callCombinedTriagePlan(ctx context.Context, t Triager, rec store.Record) (CombinedTriagePlan, *StageRun, error) {
	return callCombinedInput(ctx, t, plannerInput(rec))
}

func callCombinedInput(ctx context.Context, t Triager, in planner.Input) (CombinedTriagePlan, *StageRun, error) {
	if sc, ok := t.(StageCombinedTriager); ok {
		return sc.TriageAndPlanStage(ctx, in)
	}
	if c, ok := t.(CombinedTriager); ok {
		comb, err := c.TriageAndPlan(ctx, in)
		return comb, nil, err
	}
	return CombinedTriagePlan{}, nil, errors.New("triager does not support combined triage and planning")
}

func callPlanStage(ctx context.Context, p Planner, rec store.Record) (PlanResult, *StageRun, error) {
	return callPlanInput(ctx, p, plannerInput(rec))
}

func callPlanInput(ctx context.Context, p Planner, in planner.Input) (PlanResult, *StageRun, error) {
	if stg, ok := p.(StageTargetGriller); ok {
		return stg.TargetPlanStage(ctx, in)
	}
	if sg, ok := p.(StageGriller); ok {
		plan, questions, run, err := sg.GrillPlanStage(ctx, in)
		return PlanResult{Plan: plan, Questions: questions}, run, err
	}
	if g, ok := p.(Griller); ok {
		plan, questions, err := g.GrillPlan(ctx, in)
		return PlanResult{Plan: plan, Questions: questions}, nil, err
	}
	if sp, ok := p.(StagePlanner); ok {
		plan, run, err := sp.PlanStage(ctx, in)
		return PlanResult{Plan: plan}, run, err
	}
	plan, err := p.Plan(ctx, in)
	return PlanResult{Plan: plan}, nil, err
}

func routeOutcome(routed []string) string {
	if len(routed) > 0 {
		return "routed"
	}
	return "unrouted"
}

func triageOutcome(tr Triage) string {
	if tr.Workable {
		return "workable"
	}
	return "declined"
}

func planOutcome(questions []string) string {
	if len(questions) > 0 {
		return "questions"
	}
	return "planned"
}

func (o *Orchestrator) applyModelResult(rec *store.Record, res modelResult, now time.Time) error {
	if res.kind == store.Found {
		return o.applyFoundResult(rec, res, now)
	}
	if res.hydrateRun != nil {
		o.recordStageRun(rec, store.StageHydrate, cmp.Or(res.hydrateOutcome, "hydrated"), res.hydrateRun, now)
	}
	if res.err != nil {
		if errors.Is(res.err, lock.ErrBusy) {
			return nil
		}
		o.recordStageRun(rec, store.StagePlan, "failed", res.planRun, now)
		return o.stepFailed(rec, "planning", stepFailures, res.err)
	}
	o.recordStageRun(rec, store.StagePlan, planOutcome(res.quest), res.planRun, now)
	applyPlanOutcome(rec, PlanResult{
		Plan:        res.plan,
		Questions:   res.quest,
		PlanBaseSHA: res.planBaseSHA,
		Targets:     res.planTargets,
	}, now)
	return nil
}

func (o *Orchestrator) applyFoundResult(rec *store.Record, res modelResult, now time.Time) error {
	if res.hydrateRun != nil {
		o.recordStageRun(rec, store.StageHydrate, cmp.Or(res.hydrateOutcome, "hydrated"), res.hydrateRun, now)
	}
	if res.err != nil {
		if errors.Is(res.err, lock.ErrBusy) {
			if res.triagedRepo != "" {
				o.recordStageRun(rec, store.StageRoute, routeOutcome(res.routed), res.routeRun, now)
			}
			return nil
		}
		if res.triagedRepo == "" {
			o.recordStageRun(rec, store.StageRoute, "failed", res.routeRun, now)
		} else {
			o.recordStageRun(rec, store.StageRoute, routeOutcome(res.routed), res.routeRun, now)
			o.recordStageRun(rec, store.StageTriage, "failed", res.triageRun, now)
		}
		return o.stepFailed(rec, "triage", stepFailures, res.err)
	}
	o.recordStageRun(rec, store.StageRoute, routeOutcome(res.routed), res.routeRun, now)
	if !res.combined {
		o.recordStageRun(rec, store.StageTriage, triageOutcome(res.triage), res.triageRun, now)
	}
	if len(res.routed) > 0 {
		tk := rec.Ticket
		tk.Repo = res.routed[0]
		tk.Repos = slices.Clone(res.routed)
		tk.Unrouted = ""
		rec.Ticket = tk
	}
	done, err := o.applyMultiRepo(rec, rec.Ticket, now)
	if err != nil || done {
		if res.combined && res.triagedRepo != "" {
			o.recordCombinedRun(rec, CombinedTriagePlan{Triage: res.triage, Plan: res.plan, Questions: res.quest}, res.triageRun, now)
		}
		return err
	}
	if res.triagedRepo == "" || !strings.EqualFold(res.triagedRepo, rec.Ticket.Repo) {
		if res.combined && res.triagedRepo != "" {
			o.recordCombinedRun(rec, CombinedTriagePlan{Triage: res.triage, Plan: res.plan, Questions: res.quest}, res.triageRun, now)
		}
		return nil
	}
	if res.combined {
		o.applyCombinedOutcome(rec, CombinedTriagePlan{
			Triage:      res.triage,
			Plan:        res.plan,
			Questions:   res.quest,
			PlanBaseSHA: res.planBaseSHA,
			Targets:     res.planTargets,
		}, res.triageRun, now)
		return nil
	}
	o.applyTriageOutcome(rec, res.triage, now)
	return nil
}

// routeCandidates returns repository candidates when tk needs model-based routing.
func (o *Orchestrator) routeCandidates(tk tickets.Ticket) ([]repoconfig.Config, error) {
	if tk.Repo != "" || tickets.HasRepoLabel(tk.Labels) {
		return nil, nil
	}
	if !canRoute(o.Triager) {
		return nil, nil
	}
	listFn := o.RouteRepos
	if listFn == nil {
		listFn = o.RepoList
	}
	if listFn == nil {
		return nil, nil
	}
	return listFn()
}

func (o *Orchestrator) stepFoundSync(ctx context.Context, rec *store.Record, sources []tickets.Source, now time.Time) error {
	if o.Triager != nil && o.modelDown {
		return nil
	}
	tk, ok, err := o.reread(ctx, rec, sources)
	if err != nil {
		return err
	}
	if !ok {
		rec.Move(store.Closed, "the ticket no longer qualifies", now)
		return nil
	}
	if rec.Ticket.Repo != "" && tk.Repo != rec.Ticket.Repo {
		rec.Discussion = nil
		rec.PriorPlan, rec.PriorTicket, rec.PriorTargets = "", "", nil
		rec.PlanBaseSHA, rec.PlanTargets = "", nil
	}
	rec.Ticket = tk
	candidates, err := o.routeCandidates(tk)
	if err != nil {
		return o.stepFailed(rec, "listing repositories", stepFailures, err)
	}
	cb := o.hydrateRecord(ctx, *rec, sources)
	if canRoute(o.Triager) && len(candidates) > 0 {
		routed, routeRun, err := callRouteInput(ctx, o.Triager, plannerInputWithContext(*rec, cb), candidates)
		if err != nil {
			if errors.Is(err, lock.ErrBusy) {
				return nil
			}
			o.recordStageRun(rec, store.StageRoute, "failed", routeRun, now)
			o.modelDown = true
			return o.stepFailed(rec, "triage", stepFailures, err)
		}
		routed = filterChildRoute(*rec, validRoutedRepos(routed, candidates))
		o.recordStageRun(rec, store.StageRoute, routeOutcome(routed), routeRun, now)
		if len(routed) > 0 {
			tk.Repo = routed[0]
			tk.Repos = routed
			tk.Unrouted = ""
			rec.Ticket = tk
		}
	}
	done, err := o.applyMultiRepo(rec, tk, now)
	if err != nil || done {
		return err
	}
	tr := Triage{Workable: true, Kind: "change", Risk: "unknown", Reason: "no triage model is configured"}
	if o.Triager != nil {
		in := plannerInputWithContext(*rec, cb)
		combined := canCombine(o.Triager, o.Planner)
		if handlesMCPHydration(o.Triager) {
			if !IsSchedule(*rec) && hasTicket(*rec) {
				if combined {
					in.HydrateScope = planner.HydrateScopeTriagePlan
				} else {
					in.HydrateScope = planner.HydrateScopeTriage
				}
			}
		} else {
			cb = o.hydrateRecordMCP(ctx, rec, cb, now)
			in = plannerInputWithContext(*rec, cb)
		}
		if combined {
			comb, rawRun, err := callCombinedInput(ctx, o.Triager, in)
			combRun, hRun, hOut := extractHydrateRun(rawRun)
			if hRun != nil {
				o.recordStageRun(rec, store.StageHydrate, defaultHydrateOutcome(hOut, err), hRun, now)
			}
			if err != nil {
				if errors.Is(err, lock.ErrBusy) {
					return nil
				}
				o.recordStageRun(rec, store.StageTriage, "failed", combRun, now)
				o.modelDown = true
				return o.stepFailed(rec, "triage", stepFailures, err)
			}
			o.applyCombinedOutcome(rec, comb, combRun, now)
			return nil
		}
		var rawRun *StageRun
		tr, rawRun, err = callTriageInput(ctx, o.Triager, in)
		triageRun, hRun, hOut := extractHydrateRun(rawRun)
		if hRun != nil {
			o.recordStageRun(rec, store.StageHydrate, defaultHydrateOutcome(hOut, err), hRun, now)
		}
		if err != nil {
			if errors.Is(err, lock.ErrBusy) {
				return nil
			}
			o.recordStageRun(rec, store.StageTriage, "failed", triageRun, now)
			o.modelDown = true
			return o.stepFailed(rec, "triage", stepFailures, err)
		}
		o.recordStageRun(rec, store.StageTriage, triageOutcome(tr), triageRun, now)
	} else {
		_ = o.hydrateRecordMCP(ctx, rec, cb, now)
	}
	o.applyTriageOutcome(rec, tr, now)
	return nil
}

func (o *Orchestrator) stepTriagedSync(ctx context.Context, rec *store.Record, sources []tickets.Source, now time.Time) error {
	var pr PlanResult
	if o.Planner != nil {
		if o.modelDown {
			return nil
		}
		cb := o.loadContext(rec.ID)
		freshHydrate := false
		if cb == nil {
			cb = o.hydrateRecord(ctx, *rec, sources)
			freshHydrate = true
		}
		in := plannerInputWithContext(*rec, cb)
		if needsTriagedMCPHydration(*rec, freshHydrate) {
			if handlesMCPHydration(o.Planner) {
				if !IsSchedule(*rec) && hasTicket(*rec) {
					in.HydrateScope = planner.HydrateScopePlan
				}
			} else {
				cb = o.hydrateRecordMCP(ctx, rec, cb, now)
				in = plannerInputWithContext(*rec, cb)
			}
		}
		var rawRun *StageRun
		var err error
		pr, rawRun, err = callPlanInput(ctx, o.Planner, in)
		planRun, hRun, hOut := extractHydrateRun(rawRun)
		if hRun != nil {
			o.recordStageRun(rec, store.StageHydrate, defaultHydrateOutcome(hOut, err), hRun, now)
		}
		if err != nil {
			if errors.Is(err, lock.ErrBusy) {
				return nil
			}
			o.recordStageRun(rec, store.StagePlan, "failed", planRun, now)
			o.modelDown = true
			return o.stepFailed(rec, "planning", stepFailures, err)
		}
		o.recordStageRun(rec, store.StagePlan, planOutcome(pr.Questions), planRun, now)
	}
	applyPlanOutcome(rec, pr, now)
	return nil
}

func (o *Orchestrator) stepFoundAsync(ctx context.Context, rec *store.Record, sources []tickets.Source, now time.Time) error {
	tk, ok, err := o.reread(ctx, rec, sources)
	if err != nil {
		return err
	}
	if !ok {
		o.cancelModel(rec.ID)
		rec.Move(store.Closed, "the ticket no longer qualifies", now)
		return nil
	}
	if o.Pool.InFlight(rec.ID) {
		if sameTicketSnapshot(snapshotTicket(tk), snapshotTicket(rec.Ticket)) {
			return nil
		}
		o.cancelModel(rec.ID)
	}
	if rec.Ticket.Repo != "" && tk.Repo != rec.Ticket.Repo {
		rec.Discussion = nil
		rec.PriorPlan, rec.PriorTicket, rec.PriorTargets = "", "", nil
		rec.PlanBaseSHA, rec.PlanTargets = "", nil
	}
	rec.Ticket = tk
	if o.Triager == nil {
		done, err := o.applyMultiRepo(rec, tk, now)
		if err != nil || done {
			return err
		}
		o.applyTriageOutcome(rec, Triage{Workable: true, Kind: "change", Risk: "unknown", Reason: "no triage model is configured"}, now)
		return nil
	}
	candidates, err := o.routeCandidates(tk)
	if err != nil {
		return o.stepFailed(rec, "listing repositories", stepFailures, err)
	}
	if len(candidates) == 0 {
		done, err := o.applyMultiRepo(rec, tk, now)
		if err != nil || done {
			return err
		}
	}
	if o.isPaused() || !o.Pool.canSubmit(rec.ID) {
		return nil
	}
	cb := o.hydrateRecord(ctx, *rec, sources)
	o.Pool.submitFoundWithContext(ctx, *rec, cb, candidates, o.claimedRepos(rec.Ticket, candidates), o.Triager, o.Planner, o.HydrateMCP)
	return nil
}

func (o *Orchestrator) stepTriagedAsync(ctx context.Context, rec *store.Record, sources []tickets.Source, now time.Time) error {
	if o.Sources != nil && hasTicket(*rec) {
		tk, ok, err := o.reread(ctx, rec, sources)
		if err != nil {
			return err
		}
		if !ok {
			o.cancelModel(rec.ID)
			rec.Move(store.Closed, "the ticket no longer qualifies", now)
			return nil
		}
		edited := tk.Title != rec.Ticket.Title || tk.Body != rec.Ticket.Body || !sameRepos(tk, rec.Ticket)
		if edited {
			o.cancelModel(rec.ID)
			o.requeueEditedTriaged(rec, tk, now)
			return nil
		}
		if !slices.Equal(tk.Labels, rec.Ticket.Labels) || !slices.Equal(tk.Components, rec.Ticket.Components) {
			o.cancelModel(rec.ID)
			rec.Ticket = tk
		}
	}
	if o.Pool.InFlight(rec.ID) {
		return nil
	}
	if o.Planner == nil {
		applyPlanOutcome(rec, PlanResult{}, now)
		return nil
	}
	if o.isPaused() || !o.Pool.canSubmit(rec.ID) {
		return nil
	}
	cb := o.loadContext(rec.ID)
	freshHydrate := false
	if cb == nil {
		cb = o.hydrateRecord(ctx, *rec, sources)
		freshHydrate = true
	}
	wantMCP := needsTriagedMCPHydration(*rec, freshHydrate)
	var mcpFn mcpHydrateFunc
	if wantMCP {
		mcpFn = o.HydrateMCP
	}
	o.Pool.submitPlanWithContext(ctx, *rec, cb, o.Planner, mcpFn, wantMCP)
	return nil
}

func needsTriagedMCPHydration(rec store.Record, freshHydrate bool) bool {
	if freshHydrate {
		return true
	}
	if len(rec.History) == 0 {
		return false
	}
	last := rec.History[len(rec.History)-1]
	return last.From == store.Approval && last.To == store.Triaged
}

func (o *Orchestrator) requeueEditedTriaged(rec *store.Record, tk tickets.Ticket, now time.Time) {
	if tk.Repo != rec.Ticket.Repo {
		rec.Discussion = nil
		rec.PriorPlan, rec.PriorTicket, rec.PriorTargets = "", "", nil
	}
	rec.Ticket = tk
	rec.Kind, rec.Risk, rec.Plan, rec.Questions = "", "", "", nil
	rec.PlanBaseSHA, rec.PlanTargets = "", nil
	rec.Failures = 0
	rec.Replans++
	if rec.Replans > maxReplans {
		o.queueNote(rec, fmt.Sprintf("The agent stopped: this ticket changed %d times while planning. The owner can start it again with retry.", maxReplans), "")
		rec.Move(store.Waiting, fmt.Sprintf("the ticket changed %d times while planning", maxReplans), now)
		return
	}
	rec.Move(store.Found, "the ticket changed while planning; triage and planning again", now)
}

func (o *Orchestrator) applyMultiRepo(rec *store.Record, tk tickets.Ticket, now time.Time) (bool, error) {
	repos := effectiveRepos(tk)
	if len(repos) > 0 && rec.ID == RecordID(tk) {
		own := o.pickPrimaryRepo(tk, repos)
		for _, repo := range repos {
			if repo == own {
				continue
			}
			if err := o.spawnRepoRecord(*rec, tk, repo, now); err != nil {
				return false, err
			}
		}
		if own == "" {
			rec.Move(store.Closed, "every repo the ticket names has a record of its own", now)
			return true, nil
		}
		if rec.Ticket.Repo != "" && own != rec.Ticket.Repo {
			rec.Discussion = nil
			rec.PriorPlan, rec.PriorTicket, rec.PriorTargets = "", "", nil
			rec.PlanBaseSHA, rec.PlanTargets = "", nil
		}
		tk.Repo = own
		if len(tk.Repos) > 0 || len(repos) > 1 {
			tk.Repos = []string{own}
		}
		rec.Ticket = tk
	}
	if tk.Repo == "" {
		if rec.ID == RecordID(tk) {
			o.queueNote(rec, tk.Unrouted+" Once it names one, the agent takes it up on the next pass.", "")
		}
		rec.Move(store.Waiting, tk.Unrouted, now)
		return true, nil
	}
	return false, nil
}

func (o *Orchestrator) recordCombinedRun(rec *store.Record, comb CombinedTriagePlan, sr *StageRun, now time.Time) {
	if comb.Triage.Workable && strings.TrimSpace(comb.Plan) != "" {
		o.recordStageRun(rec, store.StagePlan, planOutcome(comb.Questions), sr, now)
		return
	}
	o.recordStageRun(rec, store.StageTriage, triageOutcome(comb.Triage), sr, now)
}

func (o *Orchestrator) applyCombinedOutcome(rec *store.Record, comb CombinedTriagePlan, sr *StageRun, now time.Time) {
	o.recordCombinedRun(rec, comb, sr, now)
	if !comb.Triage.Workable {
		rec.PlanBaseSHA, rec.PlanTargets = "", nil
		o.applyTriageOutcome(rec, comb.Triage, now)
		return
	}
	rec.Kind, rec.Risk = comb.Triage.Kind, comb.Triage.Risk
	applyPlanOutcome(rec, PlanResult{
		Plan:        comb.Plan,
		Questions:   comb.Questions,
		PlanBaseSHA: comb.PlanBaseSHA,
		Targets:     comb.Targets,
	}, now)
}

func (o *Orchestrator) applyTriageOutcome(rec *store.Record, tr Triage, now time.Time) {
	rec.Failures = 0
	if !tr.Workable {
		rec.PlanBaseSHA, rec.PlanTargets = "", nil
		o.queueNote(rec, "The agent won't take this ticket.", tr.Reason)
		rec.Move(store.Declined, "triage: "+tr.Reason, now)
		return
	}
	rec.Kind, rec.Risk = tr.Kind, tr.Risk
	rec.Move(store.Triaged, "triage: "+tr.Reason, now)
}

func applyPlanOutcome(rec *store.Record, pr PlanResult, now time.Time) {
	rec.Plan, rec.Questions = pr.Plan, pr.Questions
	if strings.TrimSpace(pr.Plan) != "" {
		rec.PlanBaseSHA = pr.PlanBaseSHA
		rec.PlanTargets = task.ClonePlanTargets(pr.Targets)
		rec.PriorPlan = store.ClipBytes(pr.Plan, store.MaxPriorPlan)
		rec.PriorTicket = store.TicketSnapshot(rec.Ticket)
		rec.PriorTargets = task.ClonePlanTargets(pr.Targets)
	} else {
		rec.PlanBaseSHA, rec.PlanTargets = "", nil
	}
	rec.Failures = 0
	rec.Move(store.Planned, plannedReason(pr.Plan, pr.Questions), now)
}

func plannedReason(plan string, questions []string) string {
	n := len(questions)
	if n == 1 {
		return "planned with 1 open question"
	}
	if n > 1 {
		return fmt.Sprintf("planned with %d open questions", n)
	}
	if strings.TrimSpace(plan) != "" {
		return "planned with 0 open questions"
	}
	return "planned"
}

func (o *Orchestrator) claimedRepos(tk tickets.Ticket, candidates []repoconfig.Config) map[string]bool {
	if len(candidates) == 0 {
		return nil
	}
	claimed := make(map[string]bool)
	for _, c := range candidates {
		if o.claimedByChild(tk, c.Name) {
			claimed[strings.ToLower(c.Name)] = true
		}
	}
	return claimed
}
