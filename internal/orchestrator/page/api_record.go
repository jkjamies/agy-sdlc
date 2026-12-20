package page

import (
	"cmp"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
)

type apiRun struct {
	TaskID        string         `json:"taskId"`
	Stage         string         `json:"stage"`
	Mode          string         `json:"mode"`
	FinishedAt    time.Time      `json:"finishedAt"`
	InProgress    bool           `json:"inProgress"`
	Outcome       string         `json:"outcome"`
	ModelID       string         `json:"modelId"`
	ModelLabel    string         `json:"modelLabel"`
	ModelEffort   string         `json:"modelEffort"`
	Why           string         `json:"why"`
	Rounds        int            `json:"rounds"`
	Usage         apiUsage       `json:"usage"`
	ReviewStats   apiReviewStats `json:"reviewStats"`
	AgentSeconds  float64        `json:"agentSeconds"`
	CheckSeconds  float64        `json:"checkSeconds"`
	ReproSeconds  float64        `json:"reproSeconds"`
	VerifySeconds float64        `json:"verifySeconds"`
	ReviewSeconds float64        `json:"reviewSeconds"`
}

type apiTotal struct {
	Runs          int            `json:"runs"`
	Rounds        int            `json:"rounds"`
	Usage         apiUsage       `json:"usage"`
	ReviewStats   apiReviewStats `json:"reviewStats"`
	AgentSeconds  float64        `json:"agentSeconds"`
	CheckSeconds  float64        `json:"checkSeconds"`
	ReproSeconds  float64        `json:"reproSeconds"`
	VerifySeconds float64        `json:"verifySeconds"`
	ReviewSeconds float64        `json:"reviewSeconds"`
}

type apiRecordRow struct {
	apiRow
	Plan       string   `json:"plan"`
	Questions  []string `json:"questions"`
	Discussion []string `json:"discussion"`
	Runs       []apiRun `json:"runs"`
	Total      apiTotal `json:"total"`
}

type apiEvent struct {
	At   time.Time `json:"at"`
	Ago  string    `json:"ago"`
	From string    `json:"from"`
	To   string    `json:"to"`
	Why  string    `json:"why"`
}

type apiAddressingItem struct {
	Kind          string `json:"kind"`
	Severity      string `json:"severity"`
	Where         string `json:"where"`
	Summary       string `json:"summary"`
	Detail        string `json:"detail"`
	DisclosureKey string `json:"disclosureKey"`
}

type apiWorkflowStage struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	Group       string `json:"group"`
	ModuleID    string `json:"moduleId"`
	ModuleLabel string `json:"moduleLabel"`
	Kind        string `json:"kind"`
	KindLabel   string `json:"kindLabel"`
	State       string `json:"state"`
	StateLabel  string `json:"stateLabel"`
	Tone        string `json:"tone"`
	Icon        string `json:"icon"`
	Caption     string `json:"caption"`
	Href        string `json:"href"`
	External    bool   `json:"external"`
	AriaLabel   string `json:"ariaLabel"`
}

type apiWorkflowModule struct {
	ID       string   `json:"id"`
	Label    string   `json:"label"`
	State    string   `json:"state"`
	StageIDs []string `json:"stageIds"`
}

type apiWorkflowConnector struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	State string `json:"state"`
}

type apiWorkflowHydrator struct {
	Label        string                 `json:"label"`
	Triggers     string                 `json:"triggers"`
	State        string                 `json:"state"`
	DockModuleID string                 `json:"dockModuleId"`
	Native       apiWorkflowStage       `json:"native"`
	MCP          apiWorkflowStage       `json:"mcp"`
	Connectors   []apiWorkflowConnector `json:"connectors"`
	AriaLabel    string                 `json:"ariaLabel"`
}

type apiWorkflowLegendItem struct {
	Kind  string `json:"kind"`
	Label string `json:"label"`
	Count int    `json:"count"`
}

type apiWorkflowCycle struct {
	ID        string `json:"id"`
	Label     string `json:"label"`
	From      string `json:"from"`
	To        string `json:"to"`
	Track     string `json:"track"`
	Depth     int    `json:"depth"`
	State     string `json:"state"`
	Count     int    `json:"count"`
	Cap       int    `json:"cap"`
	Badge     string `json:"badge"`
	AriaLabel string `json:"ariaLabel"`
}

type apiWorkflow struct {
	Stages   []apiWorkflowStage      `json:"stages"`
	Modules  []apiWorkflowModule     `json:"modules"`
	Hydrator apiWorkflowHydrator     `json:"hydrator"`
	Verifier *apiWorkflowVerifier    `json:"verifier,omitempty"`
	Legend   []apiWorkflowLegendItem `json:"legend"`
	Cycles   []apiWorkflowCycle      `json:"cycles"`
	Summary  string                  `json:"summary"`
}

type apiActiveBanner struct {
	Title       string `json:"title"`
	Mode        string `json:"mode"`
	Stage       string `json:"stage"`
	Step        string `json:"step"`
	Elapsed     string `json:"elapsed"`
	RoundTokens string `json:"roundTokens"`
}

type apiGauge struct {
	Label  string `json:"label"`
	Text   string `json:"text"`
	Sub    string `json:"sub"`
	Level  string `json:"level"`
	Value  int64  `json:"value"`
	Cap    int64  `json:"cap"`
	HasCap bool   `json:"hasCap"`
}

type apiRoundRow struct {
	N          int    `json:"n"`
	Status     string `json:"status"`
	Checks     string `json:"checks"`
	Review     string `json:"review"`
	Input      string `json:"input"`
	Output     string `json:"output"`
	CacheReads string `json:"cacheReads"`
	Took       string `json:"took"`
	Verdict    string `json:"verdict"`
	Active     bool   `json:"active"`
}

type apiLeftCheck struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Took   string `json:"took"`
	TookMs int64  `json:"tookMs"`
}

type apiFindingRow struct {
	SeverityClass string `json:"severityClass"`
	SeverityLabel string `json:"severityLabel"`
	Where         string `json:"where"`
	Title         string `json:"title"`
}

type apiLiveView struct {
	TaskID         string              `json:"taskId"`
	Stage          string              `json:"stage"`
	Mode           string              `json:"mode"`
	Round          int                 `json:"round"`
	MaxRounds      int                 `json:"maxRounds"`
	Elapsed        string              `json:"elapsed"`
	SourceLabel    string              `json:"sourceLabel"`
	HasStep        bool                `json:"hasStep"`
	StepNum        int                 `json:"stepNum"`
	StepTool       string              `json:"stepTool"`
	StepTarget     string              `json:"stepTarget"`
	StepBreadcrumb string              `json:"stepBreadcrumb"`
	AgentReason    string              `json:"agentReason"`
	LastStep       string              `json:"lastStep"`
	QueueNote      string              `json:"queueNote"`
	RateLimitWait  string              `json:"rateLimitWait"`
	CurrentCheck   string              `json:"currentCheck"`
	CheckIndex     int                 `json:"checkIndex"`
	CheckTotal     int                 `json:"checkTotal"`
	ReviewAttempt  int                 `json:"reviewAttempt"`
	ActiveLog      string              `json:"activeLog"`
	ActiveLogAt    string              `json:"activeLogAt"`
	ActiveTail     string              `json:"activeTail"`
	ActiveTailCut  bool                `json:"activeTailCut"`
	Usage          apiUsage            `json:"usage"`
	RoundUsage     apiUsage            `json:"roundUsage"`
	Gauges         []apiGauge          `json:"gauges"`
	RoundRows      []apiRoundRow       `json:"roundRows"`
	RoundChecks    []apiLeftCheck      `json:"roundChecks"`
	ReviewFindings []apiFindingRow     `json:"reviewFindings"`
	AddressingRows []apiAddressingItem `json:"addressingRows"`
}

type apiPlanView struct {
	RecordID       string `json:"recordId"`
	Stage          string `json:"stage"`
	Elapsed        string `json:"elapsed"`
	HasStep        bool   `json:"hasStep"`
	StepNum        int    `json:"stepNum"`
	StepTool       string `json:"stepTool"`
	StepBreadcrumb string `json:"stepBreadcrumb"`
	Steps          string `json:"steps"`
	StepsAt        string `json:"stepsAt"`
}

type apiCheckRound struct {
	N             int            `json:"n"`
	DisclosureKey string         `json:"disclosureKey"`
	StatusClass   string         `json:"statusClass"`
	StatusLabel   string         `json:"statusLabel"`
	Summary       string         `json:"summary"`
	Checks        []apiLeftCheck `json:"checks"`
	Failed        string         `json:"failed"`
	Tail          string         `json:"tail"`
	TailAt        string         `json:"tailAt"`
	LogPrefix     string         `json:"logPrefix"`
}

type apiCheckHistory struct {
	CountLabel string          `json:"countLabel"`
	Earlier    []apiCheckRound `json:"earlier"`
	Latest     apiCheckRound   `json:"latest"`
}

type apiReviewRound struct {
	N             int             `json:"n"`
	DisclosureKey string          `json:"disclosureKey"`
	StatusClass   string          `json:"statusClass"`
	StatusLabel   string          `json:"statusLabel"`
	Summary       string          `json:"summary"`
	Incomplete    string          `json:"incomplete"`
	Findings      []apiFindingRow `json:"findings"`
}

type apiReviewHistory struct {
	CountLabel string           `json:"countLabel"`
	Earlier    []apiReviewRound `json:"earlier"`
	Latest     apiReviewRound   `json:"latest"`
}

type apiDiffLine struct {
	Kind string `json:"kind"`
	Text string `json:"text"`
}

type apiPatchStats struct {
	Files         int    `json:"files"`
	Added         int    `json:"added"`
	Deleted       int    `json:"deleted"`
	HasStats      bool   `json:"hasStats"`
	DisclosureKey string `json:"disclosureKey"`
}

type apiRunLeft struct {
	TaskID              string        `json:"taskId"`
	Mode                string        `json:"mode"`
	StartedAt           time.Time     `json:"startedAt"`
	FinishedAt          time.Time     `json:"finishedAt"`
	Outcome             string        `json:"outcome"`
	Reason              string        `json:"reason"`
	ReviewSkippedReason string        `json:"reviewSkippedReason"`
	Summary             string        `json:"summary"`
	Tokens              string        `json:"tokens"`
	RoundsMeta          string        `json:"roundsMeta"`
	Rounds              []apiRoundRow `json:"rounds"`
	Steps               string        `json:"steps"`
	StepsAt             string        `json:"stepsAt"`
	Patch               string        `json:"patch"`
	PatchLines          []apiDiffLine `json:"patchLines"`
	PatchCut            bool          `json:"patchCut"`
	PatchAt             string        `json:"patchAt"`
	Missing             []string      `json:"missing"`
	FromArchive         bool          `json:"fromArchive"`
}

type apiPassSummaryItem struct {
	Label   string `json:"label"`
	Mode    string `json:"mode"`
	TaskID  string `json:"taskId"`
	Outcome string `json:"outcome"`
	Rounds  string `json:"rounds"`
	Took    string `json:"took"`
	Tokens  string `json:"tokens"`
	Active  bool   `json:"active"`
}

type apiMultiPass struct {
	TotalPasses   int                  `json:"totalPasses"`
	StagePasses   int                  `json:"stagePasses"`
	WorkerPasses  int                  `json:"workerPasses"`
	TotalRounds   int                  `json:"totalRounds"`
	TotalDuration string               `json:"totalDuration"`
	TotalTokens   string               `json:"totalTokens"`
	Items         []apiPassSummaryItem `json:"items"`
}

type apiPastPass struct {
	Number        int               `json:"number"`
	Title         string            `json:"title"`
	DisclosureKey string            `json:"disclosureKey"`
	TaskID        string            `json:"taskId"`
	Mode          string            `json:"mode"`
	Outcome       string            `json:"outcome"`
	Reason        string            `json:"reason"`
	Summary       string            `json:"summary"`
	FinishedAt    time.Time         `json:"finishedAt"`
	Took          string            `json:"took"`
	Tokens        string            `json:"tokens"`
	Rounds        []apiRoundRow     `json:"rounds"`
	CheckHistory  *apiCheckHistory  `json:"checkHistory,omitempty"`
	Steps         string            `json:"steps"`
	StepsAt       string            `json:"stepsAt"`
	ReviewHistory *apiReviewHistory `json:"reviewHistory,omitempty"`
	Missing       []string          `json:"missing"`
}

type apiRecordResponse struct {
	Row             apiRecordRow         `json:"row"`
	History         []apiEvent           `json:"history"`
	Addressing      []apiAddressingItem  `json:"addressing"`
	Workflow        apiWorkflow          `json:"workflow"`
	ActiveBanner    *apiActiveBanner     `json:"activeBanner,omitempty"`
	Live            *apiLiveView         `json:"live,omitempty"`
	LivePlan        *apiPlanView         `json:"livePlan,omitempty"`
	Left            *apiRunLeft          `json:"left,omitempty"`
	MultiPass       *apiMultiPass        `json:"multiPass,omitempty"`
	PastPasses      []apiPastPass        `json:"pastPasses"`
	CheckHistory    *apiCheckHistory     `json:"checkHistory,omitempty"`
	ReviewHistory   *apiReviewHistory    `json:"reviewHistory,omitempty"`
	PatchStats      *apiPatchStats       `json:"patchStats,omitempty"`
	Verification    *apiVerificationView `json:"verification,omitempty"`
	Repro           *apiReproView        `json:"repro,omitempty"`
	Problem         string               `json:"problem"`
	ProgressProblem string               `json:"progressProblem"`
	LiveRefresh     bool                 `json:"liveRefresh"`
	HasSetup        bool                 `json:"hasSetup"`
	Now             time.Time            `json:"now"`
}

func (p *Page) apiRecord(w http.ResponseWriter, r *http.Request, id string) {
	row, code, msg := p.lookupRow(id)
	if code != http.StatusOK {
		writeAPIError(w, code, msg)
		return
	}
	if p.Hydration != nil {
		if info, err := p.Hydration(row.ID); err == nil {
			row.Hydration = info
		}
	}
	nowTime := p.now()
	resp := p.buildAPIRecord(nowTime, row)
	writeAPIJSON(w, http.StatusOK, resp)
}

func (p *Page) buildAPIRecord(nowTime time.Time, row Row) apiRecordResponse {
	recent := currentAttemptHistory(row.History)
	attemptRuns, hasReset := currentAttemptRuns(row.Runs, recent)
	var resetAt time.Time
	if hasReset && len(recent) > 0 {
		resetAt = recent[0].At
	}
	resp := apiRecordResponse{
		History:         toAPIEvents(nowTime, row.History),
		Addressing:      []apiAddressingItem{},
		PastPasses:      []apiPastPass{},
		ProgressProblem: plain(row.ProgressProblem),
		HasSetup:        p.Setup != nil,
		Now:             nowTime,
	}
	if row.Pruned {
		mp := buildMultiPassView(nowTime, row, attemptRuns, mergeWorkerPasses(attemptRuns, nil), nil)
		if mp.TotalPasses > 0 {
			apiMP := toAPIMultiPass(mp)
			resp.MultiPass = &apiMP
		}
		resp.Problem = "Its files were cleared some days after it finished, as every finished record's are. The record stays, with its history and its runs' figures."
		resp.Verification = p.buildAPIVerification(row, nil)
		resp.Repro = p.buildAPIRepro(row, nil)
		resp.Workflow = toAPIWorkflow(BuildWorkflow(row, nil))
		resp.Row = p.toAPIRecordRow(row)
		resp.LiveRefresh = row.live()
		return resp
	}

	archived := p.loadAttemptPasses(row, attemptRuns, hasReset, resetAt)
	activeLive := reconcileLiveRun(row.LiveRun, archived)
	if row.LiveRun != nil && activeLive == nil {
		row.LiveRun = nil
		row.LiveActive = false
		row.LiveText = ""
		row.LiveBudget = ""
		row.LiveDetail = ""
		row.Spinning = row.Running
	}
	mergedWorkers := mergeWorkerPassesWithLive(attemptRuns, archived, activeLive)
	pastPasses := buildPastPassViews(nowTime, archived, mergedWorkers)
	if len(pastPasses) > 0 {
		resp.PastPasses = toAPIPastPasses(pastPasses)
	}
	mp := buildMultiPassView(nowTime, row, attemptRuns, mergedWorkers, activeLive)
	if mp.TotalPasses > 0 {
		apiMP := toAPIMultiPass(mp)
		resp.MultiPass = &apiMP
	}

	hasLive := false
	if activeLive != nil {
		lv := buildLiveView(nowTime, *activeLive, row.Running, row.Waiting)
		apiLV := toAPILiveView(lv)
		resp.Live = &apiLV
		ab := buildActiveRunBanner(nowTime, row, *activeLive, len(mergedWorkers)+1)
		apiAB := toAPIActiveBanner(ab)
		resp.ActiveBanner = &apiAB
		resp.Addressing = toAPIAddressing(buildAddressingRows(cmp.Or(activeLive.TaskID, row.ID), activeLive.Addressing))
		hasLive = true
	} else if row.LivePlan != nil {
		pv := buildPlanView(nowTime, *row.LivePlan)
		apiPV := toAPIPlanView(pv)
		resp.LivePlan = &apiPV
		ab := buildActivePlanBanner(nowTime, *row.LivePlan)
		apiAB := toAPIActiveBanner(ab)
		resp.ActiveBanner = &apiAB
		hasLive = true
	}

	leftPtr, fromArchive, prob := p.resolveRecordLeft(row, archived, hasLive)
	resp.Problem = plain(prob)
	if leftPtr != nil {
		apiLeft, ch, rh, ps := toAPIRunLeft(nowTime, row.ID, *leftPtr, fromArchive)
		resp.Left = &apiLeft
		resp.CheckHistory = ch
		resp.ReviewHistory = rh
		resp.PatchStats = ps
	}
	resp.Verification = p.buildAPIVerification(row, leftPtr)
	resp.Repro = p.buildAPIRepro(row, leftPtr)
	resp.Workflow = toAPIWorkflow(BuildWorkflow(row, leftPtr))
	resp.LiveRefresh = hasLive || row.live()

	// Overlay live worker progress onto a separate display row so retained
	// Runs used by BuildWorkflow and MultiPass stay untouched.
	displayRow := row
	if activeLive != nil {
		overlayLiveRun(&displayRow, *activeLive)
	}
	resp.Row = p.toAPIRecordRow(displayRow)
	return resp
}

func (p *Page) resolveRecordLeft(row Row, archived []PassLeft, hasLive bool) (left *RunLeft, fromArchive bool, problem string) {
	run, hasRun := row.LastWorkerRun()
	if row.Done && row.DoneTaskID != "" {
		if p.Left != nil {
			if l, err := p.Left(row.DoneTaskID); err == nil {
				if l.TaskID == "" {
					l.TaskID = row.DoneTaskID
				}
				if doneLeftMatchesAttempt(row, l) {
					return &l, false, ""
				}
			}
		}
		if !hasRun || strings.EqualFold(run.TaskID, row.DoneTaskID) {
			return nil, false, ""
		}
	}
	if !hasRun {
		if !hasLive && row.ProgressProblem == "" {
			return nil, false, "It has no finished run to show yet."
		}
		return nil, false, ""
	}
	if p.Left == nil {
		return nil, false, ""
	}
	l, err := p.Left(run.TaskID)
	if err != nil {
		if arch, ok := matchingArchivedLeft(run, archived); ok {
			return &arch, true, ""
		}
		return nil, false, "What its last run left can't be read: " + err.Error()
	}
	if !run.FinishedAt.IsZero() && l.FinishedAt.IsZero() {
		if arch, ok := matchingArchivedLeft(run, archived); ok {
			return &arch, true, ""
		}
		return &l, false, ""
	}
	if !run.FinishedAt.IsZero() && !l.FinishedAt.Equal(run.FinishedAt) {
		if arch, ok := matchingArchivedLeft(run, archived); ok {
			return &arch, true, ""
		}
		return nil, false, "What its last run left isn't available for the latest attempt."
	}
	return &l, false, ""
}

func (p *Page) toAPIRecordRow(r Row) apiRecordRow {
	var disc []string
	if p != nil && p.DiscussionText != nil && len(r.DiscussionRounds) > 0 {
		disc = p.DiscussionText(r.ID, r.DiscussionRounds)
	} else {
		disc = r.EffectiveDiscussion()
	}
	return apiRecordRow{
		apiRow:     toAPIRow(r),
		Plan:       plain(r.Plan),
		Questions:  plainSlice(r.Questions),
		Discussion: plainSlice(disc),
		Runs:       toAPIRuns(r.Runs),
		Total: apiTotal{
			Runs:          r.Total.Runs,
			Rounds:        r.Total.Rounds,
			Usage:         toAPIUsage(r.Total.Usage),
			ReviewStats:   toAPIReviewStats(r.Total.ReviewStats),
			AgentSeconds:  r.Total.AgentSeconds,
			CheckSeconds:  r.Total.CheckSeconds,
			ReproSeconds:  r.Total.ReproSeconds,
			VerifySeconds: r.Total.VerifySeconds,
			ReviewSeconds: r.Total.ReviewSeconds,
		},
	}
}

func toAPIEvents(now time.Time, hist []store.Event) []apiEvent {
	cloned := slices.Clone(hist)
	slices.Reverse(cloned)
	out := make([]apiEvent, len(cloned))
	for i, e := range cloned {
		out[i] = apiEvent{
			At:   e.At,
			Ago:  Ago(now, e.At),
			From: plain(string(e.From)),
			To:   plain(string(e.To)),
			Why:  plain(e.Why),
		}
	}
	return out
}

func toAPIAddressing(rows []addressingRow) []apiAddressingItem {
	out := make([]apiAddressingItem, len(rows))
	for i, r := range rows {
		out[i] = apiAddressingItem{
			Kind:          plain(r.Kind),
			Severity:      plain(r.Severity),
			Where:         plain(r.Where),
			Summary:       plain(r.Summary),
			Detail:        plain(r.Detail),
			DisclosureKey: plain(r.DisclosureKey),
		}
	}
	return out
}

func toAPIWorkflow(wf WorkflowView) apiWorkflow {
	stageModID := make(map[string]string, len(workflowStageSpecs))
	modStageIDs := make(map[string][]string, len(workflowModuleSpecs))
	for _, sp := range workflowStageSpecs {
		stageModID[sp.id] = sp.moduleID
		if sp.moduleID != "" {
			modStageIDs[sp.moduleID] = append(modStageIDs[sp.moduleID], sp.id)
		}
	}
	stages := make([]apiWorkflowStage, len(wf.Stages))
	stageByID := make(map[string]WorkflowStage, len(wf.Stages))
	for i, st := range wf.Stages {
		stageByID[st.ID] = st
		stages[i] = toAPIWorkflowStage(st, stageModID[st.ID])
	}
	modules := make([]apiWorkflowModule, len(wf.Modules))
	for i, m := range wf.Modules {
		ids := modStageIDs[m.ID]
		if ids == nil {
			ids = []string{}
		}
		modules[i] = apiWorkflowModule{
			ID:       plain(m.ID),
			Label:    plain(m.Label),
			State:    rollupModuleState(ids, stageByID),
			StageIDs: ids,
		}
	}
	conns := make([]apiWorkflowConnector, len(wf.Hydrator.Connectors))
	for i, c := range wf.Hydrator.Connectors {
		conns[i] = apiWorkflowConnector{ID: plain(c.ID), Label: plain(c.Label), State: plain(c.State)}
	}
	legend := make([]apiWorkflowLegendItem, len(wf.Legend))
	for i, l := range wf.Legend {
		legend[i] = apiWorkflowLegendItem{Kind: plain(string(l.Kind)), Label: plain(l.Label), Count: l.Count}
	}
	cycles := make([]apiWorkflowCycle, len(wf.Cycles))
	for i, c := range wf.Cycles {
		cycles[i] = apiWorkflowCycle{
			ID:        plain(c.ID),
			Label:     plain(c.Label),
			From:      plain(c.From),
			To:        plain(c.To),
			Track:     plain(c.Track),
			Depth:     c.Depth,
			State:     plain(string(c.State)),
			Count:     c.Count,
			Cap:       c.Cap,
			Badge:     plain(c.Badge),
			AriaLabel: plain(c.AriaLabel),
		}
	}
	return apiWorkflow{
		Stages:  stages,
		Modules: modules,
		Hydrator: apiWorkflowHydrator{
			Label:        plain(wf.Hydrator.Label),
			Triggers:     plain(wf.Hydrator.Triggers),
			State:        plain(wf.Hydrator.State),
			DockModuleID: "triage",
			Native:       toAPIWorkflowStage(wf.Hydrator.Native, "hydrator"),
			MCP:          toAPIWorkflowStage(wf.Hydrator.MCP, "hydrator"),
			Connectors:   conns,
			AriaLabel:    plain(wf.Hydrator.AriaLabel),
		},
		Verifier: toAPIWorkflowVerifier(wf.Verifier),
		Legend:   legend,
		Cycles:   cycles,
		Summary:  plain(wf.Summary),
	}
}

// rollupModuleState resolves a module frame's status with strict priority:
// fail > need > active > done > todo.
func rollupModuleState(stageIDs []string, byID map[string]WorkflowStage) string {
	var hasNeed, hasActive, hasDone bool
	for _, id := range stageIDs {
		st := byID[id]
		if st.State == StageNeed && st.Tone == "fail" {
			return "fail"
		}
		if st.State == StageNeed {
			hasNeed = true
		} else if st.State == StageActive {
			hasActive = true
		} else if st.State == StageDone {
			hasDone = true
		}
	}
	switch {
	case hasNeed:
		return "need"
	case hasActive:
		return "active"
	case hasDone:
		return "done"
	default:
		return "todo"
	}
}

func toAPIWorkflowStage(st WorkflowStage, moduleID string) apiWorkflowStage {
	href := ""
	if st.External {
		href = httpsURL(st.Href)
	} else if strings.HasPrefix(st.Href, "/") || strings.HasPrefix(st.Href, "#") {
		href = plain(st.Href)
	}
	return apiWorkflowStage{
		ID:          plain(st.ID),
		Label:       plain(st.Label),
		Group:       plain(st.Group),
		ModuleID:    plain(moduleID),
		ModuleLabel: plain(st.ModuleLabel),
		Kind:        plain(string(st.Kind)),
		KindLabel:   plain(st.KindLabel),
		State:       plain(string(st.State)),
		StateLabel:  plain(st.StateLabel),
		Tone:        plain(st.Tone),
		Icon:        plain(st.Icon),
		Caption:     plain(st.Caption),
		Href:        href,
		External:    st.External && href != "",
		AriaLabel:   plain(st.AriaLabel),
	}
}

func toAPIActiveBanner(b activeBanner) apiActiveBanner {
	return apiActiveBanner{
		Title:       plain(b.Title),
		Mode:        plain(b.Mode),
		Stage:       plain(b.Stage),
		Step:        plain(b.Step),
		Elapsed:     plain(b.Elapsed),
		RoundTokens: plain(b.RoundTokens),
	}
}

func toAPILiveView(lv liveView) apiLiveView {
	gauges := make([]apiGauge, len(lv.Gauges))
	for i, g := range lv.Gauges {
		gauges[i] = apiGauge{
			Label: plain(g.Label), Text: plain(g.Text), Sub: plain(g.Sub),
			Level: plain(g.Level), Value: g.Value, Cap: g.Cap, HasCap: g.HasCap,
		}
	}
	return apiLiveView{
		TaskID:         plain(lv.TaskID),
		Stage:          plain(lv.Stage),
		Mode:           plain(lv.Mode),
		Round:          lv.Round,
		MaxRounds:      lv.MaxRounds,
		Elapsed:        plain(lv.Elapsed),
		SourceLabel:    plain(lv.SourceLabel),
		HasStep:        lv.HasStep,
		StepNum:        lv.StepNum,
		StepTool:       plain(lv.StepTool),
		StepTarget:     plain(lv.StepTarget),
		StepBreadcrumb: plain(lv.StepBreadcrumb),
		AgentReason:    plain(lv.AgentReason),
		LastStep:       plain(lv.LastStep),
		QueueNote:      plain(lv.QueueNote),
		RateLimitWait:  plain(lv.RateLimitWait),
		CurrentCheck:   plain(lv.CurrentCheck),
		CheckIndex:     lv.CheckIndex,
		CheckTotal:     lv.CheckTotal,
		ReviewAttempt:  lv.ReviewAttempt,
		ActiveLog:      plain(lv.ActiveLog),
		ActiveLogAt:    plain(lv.ActiveLogAt),
		ActiveTail:     plain(lv.ActiveTail),
		ActiveTailCut:  lv.ActiveTailCut,
		Usage:          toAPIUsage(lv.Usage),
		RoundUsage:     toAPIUsage(lv.RoundUsage),
		Gauges:         gauges,
		RoundRows:      toAPIRoundRows(lv.RoundRows),
		RoundChecks:    toAPILeftChecks(lv.RoundChecks),
		ReviewFindings: toAPIFindingRows(buildFindingRowViews(lv.ReviewFindings)),
		AddressingRows: toAPIAddressing(lv.AddressingRows),
	}
}

func toAPIPlanView(pv planView) apiPlanView {
	return apiPlanView{
		RecordID:       plain(pv.RecordID),
		Stage:          plain(pv.Stage),
		Elapsed:        plain(pv.Elapsed),
		HasStep:        pv.HasStep,
		StepNum:        pv.StepNum,
		StepTool:       plain(pv.StepTool),
		StepBreadcrumb: plain(pv.StepBreadcrumb),
		Steps:          plain(pv.Steps),
		StepsAt:        plain(pv.StepsAt),
	}
}

func toAPIRoundRows(rows []roundRow) []apiRoundRow {
	out := make([]apiRoundRow, len(rows))
	for i, r := range rows {
		out[i] = apiRoundRow{
			N: r.N, Status: plain(r.Status), Checks: plain(r.Checks), Review: plain(r.Review),
			Input: plain(r.Input), Output: plain(r.Output), CacheReads: plain(r.CacheReads),
			Took: plain(r.Took), Verdict: plain(r.Verdict), Active: r.Active,
		}
	}
	return out
}

func toAPILeftChecks(checks []LeftCheck) []apiLeftCheck {
	out := make([]apiLeftCheck, len(checks))
	for i, c := range checks {
		out[i] = apiLeftCheck{Name: plain(c.Name), OK: c.OK, Took: dur(c.Took), TookMs: c.Took.Milliseconds()}
	}
	return out
}

func toAPIFindingRows(rows []findingRowView) []apiFindingRow {
	out := make([]apiFindingRow, len(rows))
	for i, f := range rows {
		out[i] = apiFindingRow{
			SeverityClass: plain(f.SeverityClass),
			SeverityLabel: plain(f.SeverityLabel),
			Where:         plain(f.Where),
			Title:         plain(f.Title),
		}
	}
	return out
}

func toAPICheckHistory(ch *checkHistoryView) *apiCheckHistory {
	if ch == nil {
		return nil
	}
	earlier := make([]apiCheckRound, len(ch.Earlier))
	for i, r := range ch.Earlier {
		earlier[i] = toAPICheckRound(r)
	}
	return &apiCheckHistory{
		CountLabel: plain(ch.CountLabel),
		Earlier:    earlier,
		Latest:     toAPICheckRound(ch.Latest),
	}
}

func toAPICheckRound(r checkRoundView) apiCheckRound {
	return apiCheckRound{
		N:             r.N,
		DisclosureKey: plain(r.DisclosureKey),
		StatusClass:   plain(r.StatusClass),
		StatusLabel:   plain(r.StatusLabel),
		Summary:       plain(r.Summary),
		Checks:        toAPILeftChecks(r.Checks),
		Failed:        plain(r.Failed),
		Tail:          plain(r.Tail),
		TailAt:        plain(r.TailAt),
		LogPrefix:     plain(r.LogPrefix),
	}
}

func toAPIReviewHistory(rh *reviewHistoryView) *apiReviewHistory {
	if rh == nil {
		return nil
	}
	earlier := make([]apiReviewRound, len(rh.Earlier))
	for i, r := range rh.Earlier {
		earlier[i] = toAPIReviewRound(r)
	}
	return &apiReviewHistory{
		CountLabel: plain(rh.CountLabel),
		Earlier:    earlier,
		Latest:     toAPIReviewRound(rh.Latest),
	}
}

func toAPIReviewRound(r reviewRoundView) apiReviewRound {
	return apiReviewRound{
		N:             r.N,
		DisclosureKey: plain(r.DisclosureKey),
		StatusClass:   plain(r.StatusClass),
		StatusLabel:   plain(r.StatusLabel),
		Summary:       plain(r.Summary),
		Incomplete:    plain(r.Incomplete),
		Findings:      toAPIFindingRows(r.Findings),
	}
}

func toAPIRunLeft(nowTime time.Time, recordID string, l RunLeft, fromArchive bool) (apiRunLeft, *apiCheckHistory, *apiReviewHistory, *apiPatchStats) {
	ch := toAPICheckHistory(buildCheckHistory(l.Rounds, disclosurePrefixLeft, logPrefixCurrent))
	rh := toAPIReviewHistory(buildReviewHistory(l.Rounds, disclosurePrefixLeft))
	var ps *apiPatchStats
	var lines []apiDiffLine
	if l.Patch != "" {
		stats := summarizePatch(l.Patch)
		ps = &apiPatchStats{
			Files:         stats.Files,
			Added:         stats.Added,
			Deleted:       stats.Deleted,
			HasStats:      stats.HasStats,
			DisclosureKey: patchDisclosureKey(recordID),
		}
		dl := diff(l.Patch)
		lines = make([]apiDiffLine, len(dl))
		for i, d := range dl {
			lines[i] = apiDiffLine{Kind: d.Kind, Text: d.Text}
		}
	} else {
		lines = []apiDiffLine{}
	}
	return apiRunLeft{
		TaskID:              plain(l.TaskID),
		Mode:                plain(l.Mode),
		StartedAt:           l.StartedAt,
		FinishedAt:          l.FinishedAt,
		Outcome:             plain(l.Outcome),
		Reason:              plain(l.Reason),
		ReviewSkippedReason: plain(l.ReviewSkippedReason),
		Summary:             plain(l.Summary),
		Tokens:              plain(formatLeftTokens(l)),
		RoundsMeta:          plain(formatRoundsMeta(l)),
		Rounds:              toAPIRoundRows(buildRoundRows(nowTime, l.Rounds, nil)),
		Steps:               plain(l.Steps),
		StepsAt:             plain(l.StepsAt),
		Patch:               plain(l.Patch),
		PatchLines:          lines,
		PatchCut:            l.PatchCut,
		PatchAt:             plain(l.PatchAt),
		Missing:             plainSlice(l.Missing),
		FromArchive:         fromArchive,
	}, ch, rh, ps
}

func toAPIMultiPass(mp multiPassView) apiMultiPass {
	items := make([]apiPassSummaryItem, len(mp.Items))
	for i, it := range mp.Items {
		items[i] = apiPassSummaryItem{
			Label: plain(it.Label), Mode: plain(it.Mode), TaskID: plain(it.TaskID),
			Outcome: plain(it.Outcome), Rounds: plain(it.Rounds), Took: plain(it.Took),
			Tokens: plain(it.Tokens), Active: it.Active,
		}
	}
	return apiMultiPass{
		TotalPasses:   mp.TotalPasses,
		StagePasses:   mp.StagePasses,
		WorkerPasses:  mp.WorkerPasses,
		TotalRounds:   mp.TotalRounds,
		TotalDuration: plain(mp.TotalDuration),
		TotalTokens:   plain(mp.TotalTokens),
		Items:         items,
	}
}

func toAPIPastPasses(passes []pastPassView) []apiPastPass {
	out := make([]apiPastPass, len(passes))
	for i, p := range passes {
		out[i] = apiPastPass{
			Number:        p.Number,
			Title:         plain(p.Title),
			DisclosureKey: plain(p.DisclosureKey),
			TaskID:        plain(p.TaskID),
			Mode:          plain(p.Mode),
			Outcome:       plain(p.Outcome),
			Reason:        plain(p.Reason),
			Summary:       plain(p.Summary),
			FinishedAt:    p.FinishedAt,
			Took:          plain(p.Took),
			Tokens:        plain(p.Tokens),
			Rounds:        toAPIRoundRows(p.Rounds),
			CheckHistory:  toAPICheckHistory(p.CheckHistory),
			Steps:         plain(p.Steps),
			StepsAt:       plain(p.StepsAt),
			ReviewHistory: toAPIReviewHistory(p.ReviewHistory),
			Missing:       plainSlice(p.Missing),
		}
	}
	return out
}
