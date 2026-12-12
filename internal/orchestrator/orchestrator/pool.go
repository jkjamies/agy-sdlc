package orchestrator

import (
	"context"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
	"github.com/jkjamies/agy-sdlc/internal/planner/planner"
	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
)

const (
	defaultModelConcurrency = 3
	maxModelConcurrency     = 8
)

// ModelPool runs read-only Router, Triager, and Planner / Griller calls on
// background goroutines bounded independently of worker execution slots.
type ModelPool struct {
	mu       sync.Mutex
	limit    int
	wake     func()
	nextGen  uint64
	running  map[uint64]context.CancelFunc
	inFlight map[string]modelJob
	results  []modelResult
	closed   bool
	wg       sync.WaitGroup
}

type modelJob struct {
	gen    uint64
	cancel context.CancelFunc
}

type ticketSnapshot struct {
	Title      string
	Body       string
	Components []string
	Labels     []string
	Repo       string
	Repos      []string
}

type modelResult struct {
	gen              uint64
	id               string
	kind             store.State
	snap             ticketSnapshot
	disc             []string
	recKind          string
	recRisk          string
	hydrateRun       *StageRun
	hydrateOutcome   string
	routed           []string
	routeRun         *StageRun
	triagedRepo      string
	combined         bool
	triage           Triage
	triageRun        *StageRun
	plan             string
	quest            []string
	planBaseSHA      string
	planTargets      []task.PlanTarget
	verificationPlan *uiverify.Plan
	planRun          *StageRun
	err              error
}

type hydrateFunc func(ctx context.Context, rec store.Record, scope planner.HydrateScope) (*ctxbundle.Bundle, *StageRun, string, error)

type foundJobReq struct {
	rec        store.Record
	candidates []repoconfig.Config
	claimed    map[string]bool
	triager    Triager
	combined   bool
	hydrate    hydrateFunc
	loadCtx    func(string) (*ctxbundle.Bundle, error)
}

type planJobReq struct {
	rec     store.Record
	pl      Planner
	hydrate hydrateFunc
	loadCtx func(string) (*ctxbundle.Bundle, error)
}

// NewModelPool returns a bounded ModelPool that runs at most limit model calls
// concurrently, defaulting to 3 and clamping to 1..8.
func NewModelPool(limit int) *ModelPool {
	if limit <= 0 {
		limit = defaultModelConcurrency
	}
	if limit > maxModelConcurrency {
		limit = maxModelConcurrency
	}
	return &ModelPool{
		limit:    limit,
		running:  make(map[uint64]context.CancelFunc),
		inFlight: make(map[string]modelJob),
	}
}

// SetWake registers the callback invoked whenever a background model call
// finishes and queues a result for the next pass.
func (p *ModelPool) SetWake(fn func()) {
	p.mu.Lock()
	p.wake = fn
	p.mu.Unlock()
}

// InFlight reports whether record id currently has an active model call.
func (p *ModelPool) InFlight(id string) bool {
	p.mu.Lock()
	_, ok := p.inFlight[id]
	p.mu.Unlock()
	return ok
}

// Waiting reports whether record id is queued behind a full pool.
func (p *ModelPool) Waiting(id string) bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed || p.limit <= 0 || len(p.running) < p.limit {
		return false
	}
	if _, ok := p.inFlight[id]; ok {
		return false
	}
	return !slices.ContainsFunc(p.results, func(r modelResult) bool { return r.id == id })
}

// SubmitFound starts a background Route+Triage job for rec when it is not
// already in flight and a slot is free. It reports whether a job was started.
func (p *ModelPool) SubmitFound(ctx context.Context, rec store.Record, candidates []repoconfig.Config, claimed map[string]bool, triager Triager) bool {
	return p.submitFound(ctx, foundJobReq{
		rec:        rec,
		candidates: candidates,
		claimed:    claimed,
		triager:    triager,
	})
}

func (p *ModelPool) submitFound(ctx context.Context, req foundJobReq) bool {
	if req.triager == nil && req.hydrate == nil {
		return false
	}
	req.rec = cloneRecord(req.rec)
	req.candidates = slices.Clone(req.candidates)
	req.claimed = cloneClaimed(req.claimed)

	jobCtx, cancel, gen, ok := p.acquire(ctx, req.rec.ID)
	if !ok {
		return false
	}
	go p.runFound(jobCtx, cancel, gen, req)
	return true
}

// SubmitPlan starts a background GrillPlan/Plan job for rec when it is not
// already in flight and a slot is free. It reports whether a job was started.
func (p *ModelPool) SubmitPlan(ctx context.Context, rec store.Record, pl Planner) bool {
	return p.submitPlan(ctx, planJobReq{rec: rec, pl: pl})
}

func (p *ModelPool) submitPlan(ctx context.Context, req planJobReq) bool {
	if req.pl == nil {
		return false
	}
	req.rec = cloneRecord(req.rec)

	jobCtx, cancel, gen, ok := p.acquire(ctx, req.rec.ID)
	if !ok {
		return false
	}
	go p.runPlan(jobCtx, cancel, gen, req)
	return true
}

func (p *ModelPool) canSubmit(id string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed || len(p.running) >= p.limit {
		return false
	}
	if _, exists := p.inFlight[id]; exists {
		return false
	}
	return !slices.ContainsFunc(p.results, func(r modelResult) bool { return r.id == id })
}

// Drain returns all completed model results queued since the last Drain call.
func (p *ModelPool) Drain() []modelResult {
	p.mu.Lock()
	out := p.results
	p.results = nil
	p.mu.Unlock()
	return out
}

// Cancel cancels any in-flight model call and drops any uncollected queued
// results for record id. It reports whether an active call was cancelled.
func (p *ModelPool) Cancel(id string) bool {
	p.mu.Lock()
	job, active := p.inFlight[id]
	if active {
		delete(p.inFlight, id)
	}
	p.results = slices.DeleteFunc(p.results, func(r modelResult) bool { return r.id == id })
	p.mu.Unlock()
	if active && job.cancel != nil {
		job.cancel()
	}
	return active
}

// Close cancels all in-flight model calls, discards queued results, and waits
// for every background model goroutine to exit.
func (p *ModelPool) Close() {
	p.mu.Lock()
	p.closed = true
	cancels := make([]context.CancelFunc, 0, len(p.running))
	for _, fn := range p.running {
		cancels = append(cancels, fn)
	}
	clear(p.inFlight)
	p.results = nil
	p.mu.Unlock()
	for _, fn := range cancels {
		fn()
	}
	p.wg.Wait()
}

func (p *ModelPool) acquire(ctx context.Context, id string) (context.Context, context.CancelFunc, uint64, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed || len(p.running) >= p.limit {
		return nil, nil, 0, false
	}
	if _, exists := p.inFlight[id]; exists {
		return nil, nil, 0, false
	}
	if slices.ContainsFunc(p.results, func(r modelResult) bool { return r.id == id }) {
		return nil, nil, 0, false
	}
	jobCtx, cancel := context.WithCancel(ctx)
	p.nextGen++
	gen := p.nextGen
	p.running[gen] = cancel
	p.inFlight[id] = modelJob{gen: gen, cancel: cancel}
	p.wg.Add(1)
	return jobCtx, cancel, gen, true
}

func (p *ModelPool) finish(ctx context.Context, res modelResult) {
	var wake func()
	p.mu.Lock()
	delete(p.running, res.gen)
	job, ok := p.inFlight[res.id]
	if ok && job.gen == res.gen {
		delete(p.inFlight, res.id)
		if !p.closed && ctx.Err() == nil {
			p.results = append(p.results, res)
			wake = p.wake
		}
	}
	p.mu.Unlock()
	if wake != nil {
		wake()
	}
}

func (p *ModelPool) runFound(ctx context.Context, cancel context.CancelFunc, gen uint64, req foundJobReq) {
	defer p.wg.Done()
	defer cancel()
	p.finish(ctx, executeFoundJob(ctx, gen, req))
}

func executeFoundJob(ctx context.Context, gen uint64, req foundJobReq) modelResult {
	res := modelResult{
		gen:  gen,
		id:   req.rec.ID,
		kind: store.Found,
		snap: snapshotTicket(req.rec.Ticket),
	}
	if !routeFoundJob(ctx, &req, &res) || req.rec.Ticket.Repo == "" {
		return res
	}
	res.triagedRepo = req.rec.Ticket.Repo
	scope := planner.HydrateScopeTriage
	if req.combined {
		scope = planner.HydrateScopeTriagePlan
	}
	in, ok := prepareAsyncStageInput(ctx, req.rec, req.triager, scope, req.hydrate, req.loadCtx, &res)
	if !ok {
		return res
	}
	if req.triager == nil {
		res.triage = Triage{Workable: true, Kind: "change", Risk: "unknown", Reason: "no triage model is configured"}
		return res
	}
	executeFoundTriage(ctx, req, in, &res)
	return res
}

func routeFoundJob(ctx context.Context, req *foundJobReq, res *modelResult) bool {
	if len(req.candidates) == 0 || !canRoute(req.triager) {
		return true
	}
	routed, routeRun, err := callRouteStage(ctx, req.triager, req.rec, req.candidates)
	res.routeRun = routeRun
	if err != nil {
		res.err = err
		return false
	}
	routed = filterChildRoute(req.rec, validRoutedRepos(routed, req.candidates))
	res.routed = routed
	if len(routed) == 0 {
		return true
	}
	own := pickUnclaimedRepo(req.rec.Ticket, routed, req.claimed)
	if own == "" {
		return false
	}
	req.rec.Ticket.Repo = own
	req.rec.Ticket.Repos = []string{own}
	req.rec.Ticket.Unrouted = ""
	return true
}

func prepareAsyncStageInput(ctx context.Context, rec store.Record, actor any, scope planner.HydrateScope, hydrate hydrateFunc, loadCtx func(string) (*ctxbundle.Bundle, error), res *modelResult) (planner.Input, bool) {
	if handlesHydration(actor) {
		in := plannerInput(rec)
		if !IsSchedule(rec) && hasTicket(rec) {
			in.HydrateScope = scope
		}
		return in, true
	}
	cb, ok := runHydration(ctx, rec, scope, hydrate, loadCtx, res)
	if !ok {
		return planner.Input{}, false
	}
	return plannerInputWithContext(rec, cb), true
}

func recordAsyncHydrateRun(res *modelResult, hRun *StageRun, hOut string, err error) {
	if hRun != nil {
		res.hydrateRun = hRun
		res.hydrateOutcome = defaultHydrateOutcome(hOut, err)
	}
}

func executeFoundTriage(ctx context.Context, req foundJobReq, in planner.Input, res *modelResult) {
	if req.combined {
		res.combined = true
		comb, rawRun, err := callCombinedInput(ctx, req.triager, in)
		combRun, hRun, hOut := extractHydrateRun(rawRun)
		res.triageRun = combRun
		recordAsyncHydrateRun(res, hRun, hOut, err)
		if err != nil {
			res.err = err
			return
		}
		res.triage = comb.Triage
		res.plan = comb.Plan
		res.quest = slices.Clone(comb.Questions)
		res.planBaseSHA = comb.PlanBaseSHA
		res.planTargets = task.ClonePlanTargets(comb.Targets)
		res.verificationPlan = comb.VerificationPlan.Clone()
		return
	}
	tr, rawRun, err := callTriageInput(ctx, req.triager, in)
	triageRun, hRun, hOut := extractHydrateRun(rawRun)
	res.triageRun = triageRun
	recordAsyncHydrateRun(res, hRun, hOut, err)
	if err != nil {
		res.err = err
		return
	}
	res.triage = tr
}

func (p *ModelPool) runPlan(ctx context.Context, cancel context.CancelFunc, gen uint64, req planJobReq) {
	defer p.wg.Done()
	defer cancel()
	p.finish(ctx, executePlanJob(ctx, gen, req))
}

func executePlanJob(ctx context.Context, gen uint64, req planJobReq) modelResult {
	res := modelResult{
		gen:     gen,
		id:      req.rec.ID,
		kind:    store.Triaged,
		snap:    snapshotTicket(req.rec.Ticket),
		disc:    slices.Clone(req.rec.Discussion),
		recKind: req.rec.Kind,
		recRisk: req.rec.Risk,
	}
	in, ok := prepareAsyncStageInput(ctx, req.rec, req.pl, planner.HydrateScopePlan, req.hydrate, req.loadCtx, &res)
	if !ok {
		return res
	}
	pr, rawRun, err := callPlanInput(ctx, req.pl, in)
	planRun, hRun, hOut := extractHydrateRun(rawRun)
	res.planRun = planRun
	recordAsyncHydrateRun(&res, hRun, hOut, err)
	if err != nil {
		res.err = err
		return res
	}
	res.plan, res.quest = pr.Plan, slices.Clone(pr.Questions)
	res.planBaseSHA = pr.PlanBaseSHA
	res.planTargets = task.ClonePlanTargets(pr.Targets)
	res.verificationPlan = pr.VerificationPlan.Clone()
	return res
}

func runHydration(ctx context.Context, rec store.Record, scope planner.HydrateScope, fn hydrateFunc, loadCtx func(string) (*ctxbundle.Bundle, error), res *modelResult) (*ctxbundle.Bundle, bool) {
	if fn == nil || IsSchedule(rec) || !hasTicket(rec) {
		if loadCtx != nil && rec.ID != "" {
			if b, err := loadCtx(rec.ID); err == nil {
				return b, true
			}
		}
		return nil, true
	}
	b, sr, outcome, err := fn(ctx, rec, scope)
	if err != nil && ctx.Err() != nil {
		res.err = err
		return nil, false
	}
	if sr != nil {
		res.hydrateRun = sr
		res.hydrateOutcome = defaultHydrateOutcome(outcome, err)
	}
	if b != nil {
		return b, true
	}
	if err != nil && loadCtx != nil && rec.ID != "" {
		if cached, cerr := loadCtx(rec.ID); cerr == nil {
			return cached, true
		}
	}
	return nil, true
}

func cloneBundle(b *ctxbundle.Bundle) *ctxbundle.Bundle {
	if b == nil {
		return nil
	}
	cp := b.Clone()
	return &cp
}

func snapshotTicket(t tickets.Ticket) ticketSnapshot {
	return ticketSnapshot{
		Title:      t.Title,
		Body:       t.Body,
		Components: slices.Clone(t.Components),
		Labels:     slices.Clone(t.Labels),
		Repo:       t.Repo,
		Repos:      slices.Clone(t.Repos),
	}
}

func sameTicketSnapshot(a, b ticketSnapshot) bool {
	if a.Title != b.Title || a.Body != b.Body || a.Repo != b.Repo {
		return false
	}
	return slices.Equal(a.Components, b.Components) && slices.Equal(a.Labels, b.Labels) && slices.Equal(a.Repos, b.Repos)
}

func cloneRecord(rec store.Record) store.Record {
	cp := rec
	cp.Ticket.Repos = slices.Clone(rec.Ticket.Repos)
	cp.Ticket.Components = slices.Clone(rec.Ticket.Components)
	cp.Ticket.Labels = slices.Clone(rec.Ticket.Labels)
	cp.PlanTargets = task.ClonePlanTargets(rec.PlanTargets)
	cp.PriorTargets = task.ClonePlanTargets(rec.PriorTargets)
	cp.VerificationPlan = rec.VerificationPlan.Clone()
	cp.PriorVerificationPlan = rec.PriorVerificationPlan.Clone()
	cp.Questions = slices.Clone(rec.Questions)
	cp.Discussion = slices.Clone(rec.Discussion)
	cp.Notes = slices.Clone(rec.Notes)
	cp.Runs = slices.Clone(rec.Runs)
	cp.TotalByModel = maps.Clone(rec.TotalByModel)
	cp.TotalByStage = maps.Clone(rec.TotalByStage)
	cp.PRReview = store.ClonePRReview(rec.PRReview)
	cp.History = slices.Clone(rec.History)
	return cp
}

func cloneClaimed(src map[string]bool) map[string]bool {
	if len(src) == 0 {
		return nil
	}
	out := make(map[string]bool, len(src))
	for k, v := range src {
		if v {
			out[k] = true
		}
	}
	return out
}

func pickUnclaimedRepo(t tickets.Ticket, repos []string, claimed map[string]bool) string {
	if t.Repo != "" && slices.Contains(repos, t.Repo) && !claimed[strings.ToLower(t.Repo)] {
		return t.Repo
	}
	for _, repo := range repos {
		if !claimed[strings.ToLower(repo)] {
			return repo
		}
	}
	return ""
}

func filterChildRoute(rec store.Record, routed []string) []string {
	if rec.ID == RecordID(rec.Ticket) {
		return routed
	}
	idx := slices.IndexFunc(routed, func(repo string) bool { return RecordIDForRepo(rec.Ticket, repo) == rec.ID })
	if idx >= 0 {
		return []string{routed[idx]}
	}
	return nil
}
