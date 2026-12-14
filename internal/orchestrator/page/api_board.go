package page

import (
	"net/http"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/usage"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

type apiBoardResponse struct {
	Passes          apiPasses `json:"passes"`
	Queue           apiQueue  `json:"queue"`
	Untaken         string    `json:"untaken"`
	Problems        []string  `json:"problems"`
	Needs           []apiRow  `json:"needs"`
	Working         []apiRow  `json:"working"`
	Open            []apiRow  `json:"open"`
	Done            []apiRow  `json:"done"`
	DoneRecentTotal int       `json:"doneRecentTotal"`
	DoneTotal       int       `json:"doneTotal"`
	HasSetup        bool      `json:"hasSetup"`
	LiveRefresh     bool      `json:"liveRefresh"`
	Now             time.Time `json:"now"`
}

type apiPasses struct {
	Every   string    `json:"every"`
	EveryMs int64     `json:"everyMs"`
	Last    time.Time `json:"last"`
	LastAgo string    `json:"lastAgo"`
	Took    string    `json:"took"`
	TookMs  int64     `json:"tookMs"`
	Running bool      `json:"running"`
	Errors  []string  `json:"errors"`
	Tasks   bool      `json:"tasks"`
	Untaken string    `json:"untaken"`
}

type apiQueueEntry struct {
	TaskID   string    `json:"taskId"`
	Since    time.Time `json:"since"`
	Seen     time.Time `json:"seen"`
	SinceAgo string    `json:"sinceAgo"`
}

type apiQueue struct {
	Paused  bool            `json:"paused"`
	Pending []apiQueueEntry `json:"pending"`
	Claimed []apiQueueEntry `json:"claimed"`
	Done    []apiQueueEntry `json:"done"`
}

type apiTicket struct {
	Source string `json:"source"`
	Key    string `json:"key"`
	Title  string `json:"title"`
	URL    string `json:"url"`
}

type apiPRReview struct {
	Status          string `json:"status"`
	UnbackedThreads int    `json:"unbackedThreads"`
}

type apiRowActions struct {
	Retry       bool `json:"retry"`
	Reset       bool `json:"reset"`
	Continue    bool `json:"continue"`
	Approve     bool `json:"approve"`
	Model       bool `json:"model"`
	PauseRecord bool `json:"pauseRecord"`
	Cancel      bool `json:"cancel"`
	Drop        bool `json:"drop"`
	Adopt       bool `json:"adopt"`
	RetryRepro  bool `json:"retryRepro"`
	SkipRepro   bool `json:"skipRepro"`
}

type apiReviewStats struct {
	CLIReviews int `json:"cliReviews"`
	PRReviews  int `json:"prReviews"`
	Total      int `json:"total"`
	Critical   int `json:"critical"`
	Major      int `json:"major"`
	Minor      int `json:"minor"`
	Nitpick    int `json:"nitpick"`
	Accepted   int `json:"accepted"`
	Rejected   int `json:"rejected"`
	Escalated  int `json:"escalated"`
}

type apiUsage struct {
	Input       int64   `json:"input"`
	Output      int64   `json:"output"`
	Thinking    int64   `json:"thinking"`
	CacheRead   int64   `json:"cacheRead"`
	Tokens      int64   `json:"tokens"`
	CacheHitPct float64 `json:"cacheHitPct"`
	HasCacheHit bool    `json:"hasCacheHit"`
}

type apiRow struct {
	ID                 string         `json:"id"`
	State              string         `json:"state"`
	DisplayState       string         `json:"displayState"`
	DisplayStateClass  string         `json:"displayStateClass"`
	Glyph              string         `json:"glyph"`
	Repo               string         `json:"repo"`
	RepoFullName       string         `json:"repoFullName"`
	AccountID          string         `json:"accountId"`
	AccountOwner       string         `json:"accountOwner"`
	Ticket             apiTicket      `json:"ticket"`
	Source             string         `json:"source"`
	Kind               string         `json:"kind"`
	Risk               string         `json:"risk"`
	Reason             string         `json:"reason"`
	NoPR               bool           `json:"noPr"`
	PR                 int            `json:"pr"`
	PRURL              string         `json:"prUrl"`
	PRReview           *apiPRReview   `json:"prReview,omitempty"`
	Created            time.Time      `json:"created"`
	Updated            time.Time      `json:"updated"`
	UpdatedAgo         string         `json:"updatedAgo"`
	Running            bool           `json:"running"`
	Done               bool           `json:"done"`
	DoneTaskID         string         `json:"doneTaskId"`
	Spinning           bool           `json:"spinning"`
	ModelActive        bool           `json:"modelActive"`
	ModelWaiting       bool           `json:"modelWaiting"`
	ApprovedPending    bool           `json:"approvedPending"`
	PassLive           bool           `json:"passLive"`
	Waiting            int            `json:"waiting"`
	RetryIn            string         `json:"retryIn"`
	Continuable        bool           `json:"continuable"`
	Pruned             bool           `json:"pruned"`
	HasPlan            bool           `json:"hasPlan"`
	HasWorkerRun       bool           `json:"hasWorkerRun"`
	ApprovalStamp      string         `json:"approvalStamp"`
	ApprovedLocally    bool           `json:"approvedLocally"`
	Model              string         `json:"model"`
	ModelWhy           string         `json:"modelWhy"`
	LiveActive         bool           `json:"liveActive"`
	LiveText           string         `json:"liveText"`
	LiveBudget         string         `json:"liveBudget"`
	LiveDetail         string         `json:"liveDetail"`
	ProgressProblem    string         `json:"progressProblem"`
	RunsCount          int            `json:"runsCount"`
	StageRunsCount     int            `json:"stageRunsCount"`
	DisplayTokens      int64          `json:"displayTokens"`
	DisplayReviewStats apiReviewStats `json:"displayReviewStats"`
	Actions            apiRowActions  `json:"actions"`
}

type apiArchiveResponse struct {
	DoneTotal     int       `json:"doneTotal"`
	Count7d       int       `json:"count7d"`
	Count30d      int       `json:"count30d"`
	CountAll      int       `json:"countAll"`
	Window        string    `json:"window"`
	State         string    `json:"state"`
	Query         string    `json:"query"`
	Rows          []apiRow  `json:"rows"`
	MatchingTotal int       `json:"matchingTotal"`
	Page          int       `json:"page"`
	TotalPages    int       `json:"totalPages"`
	PageSize      int       `json:"pageSize"`
	Problems      []string  `json:"problems"`
	Now           time.Time `json:"now"`
}

type apiUsageLine struct {
	Key           string         `json:"key"`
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

type apiPRCounts struct {
	Repo   string `json:"repo"`
	Total  int    `json:"total"`
	Merged int    `json:"merged"`
	Open   int    `json:"open"`
	Closed int    `json:"closed"`
}

type apiPRSummary struct {
	Total  int           `json:"total"`
	Merged int           `json:"merged"`
	Open   int           `json:"open"`
	Closed int           `json:"closed"`
	ByRepo []apiPRCounts `json:"byRepo"`
}

type apiPRWindow struct {
	Repo   string `json:"repo"`
	Opened int    `json:"opened"`
	Merged int    `json:"merged"`
}

type apiRecordCounts struct {
	Repo     string `json:"repo"`
	Total    int    `json:"total"`
	Done     int    `json:"done"`
	Merged   int    `json:"merged"`
	Closed   int    `json:"closed"`
	Declined int    `json:"declined"`
	OpenPR   int    `json:"openPr"`
	Active   int    `json:"active"`
}

type apiRecordSummary struct {
	Total    int               `json:"total"`
	Done     int               `json:"done"`
	Merged   int               `json:"merged"`
	Closed   int               `json:"closed"`
	Declined int               `json:"declined"`
	OpenPR   int               `json:"openPr"`
	Active   int               `json:"active"`
	ByRepo   []apiRecordCounts `json:"byRepo"`
}

type apiRecordWindow struct {
	Repo     string `json:"repo"`
	Finished int    `json:"finished"`
	Merged   int    `json:"merged"`
	Closed   int    `json:"closed"`
	Declined int    `json:"declined"`
}

type apiUsageWindow struct {
	Days          int               `json:"days"`
	All           apiUsageLine      `json:"all"`
	ByModel       []apiUsageLine    `json:"byModel"`
	ByRepo        []apiUsageLine    `json:"byRepo"`
	ByStage       []apiUsageLine    `json:"byStage"`
	PR            apiPRWindow       `json:"pr"`
	PRByRepo      []apiPRWindow     `json:"prByRepo"`
	Records       apiRecordWindow   `json:"records"`
	RecordsByRepo []apiRecordWindow `json:"recordsByRepo"`
}

type apiUsageResponse struct {
	Windows        []apiUsageWindow `json:"windows"`
	AllTime        apiUsageLine     `json:"allTime"`
	AllTimeByModel []apiUsageLine   `json:"allTimeByModel"`
	AllTimeByRepo  []apiUsageLine   `json:"allTimeByRepo"`
	AllTimeByStage []apiUsageLine   `json:"allTimeByStage"`
	PR             apiPRSummary     `json:"pr"`
	Records        apiRecordSummary `json:"records"`
	Problem        string           `json:"problem"`
	Now            time.Time        `json:"now"`
}

func (p *Page) apiBoard(w http.ResponseWriter, r *http.Request) {
	b := p.collectBoard()
	resp := apiBoardResponse{
		Passes:          toAPIPasses(b.Now, b.Passes, b.Untaken),
		Queue:           toAPIQueue(b.Now, b.Queue),
		Untaken:         plain(b.Untaken),
		Problems:        plainSlice(b.Problems),
		Needs:           toAPIRows(b.Needs),
		Working:         toAPIRows(b.Working),
		Open:            toAPIRows(b.Open),
		Done:            toAPIRows(b.Done),
		DoneRecentTotal: b.DoneRecentTotal,
		DoneTotal:       b.DoneTotal,
		HasSetup:        p.Setup != nil,
		LiveRefresh:     b.LiveRefresh,
		Now:             b.Now,
	}
	writeAPIJSON(w, http.StatusOK, resp)
}

func (p *Page) apiArchive(w http.ResponseWriter, r *http.Request) {
	recs, err := p.Records()
	var problems []string
	if err != nil {
		problems = append(problems, "Some records can't be read: "+err.Error())
	}
	now := p.now()
	v := buildArchiveView(p.Key, now, recs, r.URL.Query(), p.identityMap())
	resp := apiArchiveResponse{
		DoneTotal:     v.DoneTotal,
		Count7d:       v.Count7d,
		Count30d:      v.Count30d,
		CountAll:      v.DoneTotal,
		Window:        v.Window,
		State:         v.State,
		Query:         plain(v.Query),
		Rows:          toAPIRows(v.Rows),
		MatchingTotal: v.MatchingTotal,
		Page:          v.Page,
		TotalPages:    v.TotalPages,
		PageSize:      archivePageSize,
		Problems:      plainSlice(problems),
		Now:           now,
	}
	writeAPIJSON(w, http.StatusOK, resp)
}

func (p *Page) apiUsage(w http.ResponseWriter, r *http.Request) {
	recs, err := p.Records()
	problem := ""
	if err != nil {
		problem = "Some records can't be read, so these sums leave them out: " + err.Error()
	}
	now := p.now()
	s := usage.Of(recs, now)
	windows := make([]apiUsageWindow, len(s.Windows))
	for i, win := range s.Windows {
		windows[i] = apiUsageWindow{
			Days:          win.Days,
			All:           toAPIUsageLine(win.All),
			ByModel:       toAPIUsageLines(win.ByModel),
			ByRepo:        toAPIUsageLines(win.ByRepo),
			ByStage:       toAPIUsageLines(win.ByStage),
			PR:            toAPIPRWindow(win.PR),
			PRByRepo:      toAPIPRWindows(win.PRByRepo),
			Records:       toAPIRecordWindow(win.Records),
			RecordsByRepo: toAPIRecordWindows(win.RecordsByRepo),
		}
	}
	prRepos := make([]apiPRCounts, len(s.PR.ByRepo))
	for i, c := range s.PR.ByRepo {
		prRepos[i] = apiPRCounts{Repo: plain(c.Repo), Total: c.Total, Merged: c.Merged, Open: c.Open, Closed: c.Closed}
	}
	recRepos := make([]apiRecordCounts, len(s.Records.ByRepo))
	for i, c := range s.Records.ByRepo {
		recRepos[i] = apiRecordCounts{Repo: plain(c.Repo), Total: c.Total, Done: c.Done, Merged: c.Merged, Closed: c.Closed, Declined: c.Declined, OpenPR: c.OpenPR, Active: c.Active}
	}
	resp := apiUsageResponse{
		Windows:        windows,
		AllTime:        toAPIUsageLine(s.AllTime),
		AllTimeByModel: toAPIUsageLines(s.AllTimeByModel),
		AllTimeByRepo:  toAPIUsageLines(s.AllTimeByRepo),
		AllTimeByStage: toAPIUsageLines(s.AllTimeByStage),
		PR:             apiPRSummary{Total: s.PR.Total, Merged: s.PR.Merged, Open: s.PR.Open, Closed: s.PR.Closed, ByRepo: prRepos},
		Records:        apiRecordSummary{Total: s.Records.Total, Done: s.Records.Done, Merged: s.Records.Merged, Closed: s.Records.Closed, Declined: s.Records.Declined, OpenPR: s.Records.OpenPR, Active: s.Records.Active, ByRepo: recRepos},
		Problem:        plain(problem),
		Now:            now,
	}
	writeAPIJSON(w, http.StatusOK, resp)
}

func toAPIPasses(now time.Time, ps Passes, untaken string) apiPasses {
	return apiPasses{
		Every:   dur(ps.Every),
		EveryMs: ps.Every.Milliseconds(),
		Last:    ps.Last,
		LastAgo: Ago(now, ps.Last),
		Took:    dur(ps.Took),
		TookMs:  ps.Took.Milliseconds(),
		Running: ps.Running,
		Errors:  plainSlice(ps.Errors),
		Tasks:   ps.Tasks,
		Untaken: plain(untaken),
	}
}

func toAPIQueueEntries(now time.Time, in []queue.Entry) []apiQueueEntry {
	out := make([]apiQueueEntry, len(in))
	for i, e := range in {
		out[i] = apiQueueEntry{
			TaskID:   plain(e.TaskID),
			Since:    e.Since,
			Seen:     e.Seen,
			SinceAgo: Ago(now, e.Since),
		}
	}
	return out
}

func toAPIQueue(now time.Time, snap queue.Snapshot) apiQueue {
	return apiQueue{
		Paused:  snap.Paused,
		Pending: toAPIQueueEntries(now, snap.Pending),
		Claimed: toAPIQueueEntries(now, snap.Claimed),
		Done:    toAPIQueueEntries(now, snap.Done),
	}
}

func toAPIRows(rows []Row) []apiRow {
	out := make([]apiRow, len(rows))
	for i, r := range rows {
		out[i] = toAPIRow(r)
	}
	return out
}

func toAPIRow(r Row) apiRow {
	var prRev *apiPRReview
	if r.PRReview != nil && r.PRReview.Status != "" {
		prRev = &apiPRReview{Status: plain(string(r.PRReview.Status)), UnbackedThreads: r.PRReview.UnbackedThreads}
	}
	return apiRow{
		ID:                plain(r.ID),
		State:             plain(string(r.State)),
		DisplayState:      plain(r.DisplayState()),
		DisplayStateClass: plain(r.DisplayStateClass()),
		Glyph:             glyph(r.State),
		Repo:              plain(r.Ticket.Repo),
		RepoFullName:      plain(r.RepoFullName),
		AccountID:         plain(r.AccountID),
		AccountOwner:      plain(r.AccountOwner),
		Ticket: apiTicket{
			Source: plain(r.Ticket.Source),
			Key:    plain(r.Ticket.Key),
			Title:  plain(r.Ticket.Title),
			URL:    httpsURL(r.Ticket.URL),
		},
		Source:             plain(r.Source),
		Kind:               plain(r.Kind),
		Risk:               plain(r.Risk),
		Reason:             plain(r.Reason),
		NoPR:               r.NoPR,
		PR:                 r.PR,
		PRURL:              httpsURL(r.PRURL),
		PRReview:           prRev,
		Created:            r.Created,
		Updated:            r.Updated,
		UpdatedAgo:         Ago(r.Now, r.Updated),
		Running:            r.Running,
		Done:               r.Done,
		DoneTaskID:         plain(r.DoneTaskID),
		Spinning:           r.Spinning,
		ModelActive:        r.ModelActive,
		ModelWaiting:       r.ModelWaiting,
		ApprovedPending:    r.ApprovedPending,
		PassLive:           r.PassLive,
		Waiting:            r.Waiting,
		RetryIn:            plain(r.RetryIn),
		Continuable:        r.Continuable,
		Pruned:             r.Pruned,
		HasPlan:            r.HasPlan(),
		HasWorkerRun:       r.HasWorkerRun(),
		ApprovalStamp:      plain(r.ApprovalStamp()),
		ApprovedLocally:    r.ApprovedLocally,
		Model:              plain(r.Model),
		ModelWhy:           plain(r.ModelWhy),
		LiveActive:         r.LiveActive,
		LiveText:           plain(r.LiveText),
		LiveBudget:         plain(r.LiveBudget),
		LiveDetail:         plain(r.LiveDetail),
		ProgressProblem:    plain(r.ProgressProblem),
		RunsCount:          len(r.Runs),
		StageRunsCount:     r.StageRuns(),
		DisplayTokens:      r.DisplayTokens(),
		DisplayReviewStats: toAPIReviewStats(r.DisplayReviewStats()),
		Actions: apiRowActions{
			Retry:       r.Can(ActionRetry),
			Reset:       r.Can(ActionReset),
			Continue:    r.Can(ActionContinue),
			Approve:     r.Can(ActionApprove),
			Model:       r.Can(ActionModel),
			PauseRecord: r.Can(ActionPauseRecord),
			Cancel:      r.Can(ActionCancel),
			Drop:        r.Can(ActionDrop),
			Adopt:       r.Can(ActionAdopt),
			RetryRepro:  r.Can(ActionRetryRepro),
			SkipRepro:   r.Can(ActionSkipRepro),
		},
	}
}

func toAPIUsage(u task.Usage) apiUsage {
	u = u.Clamp()
	pct, ok := cacheHitRate(u.Input, u.CacheRead)
	return apiUsage{
		Input:       u.Input,
		Output:      u.Output,
		Thinking:    u.Thinking,
		CacheRead:   u.CacheRead,
		Tokens:      u.Input + u.Output,
		CacheHitPct: pct,
		HasCacheHit: ok,
	}
}

func toAPIReviewStats(rs task.ReviewStats) apiReviewStats {
	return apiReviewStats{
		CLIReviews: rs.CLIReviews,
		PRReviews:  rs.PRReviews,
		Total:      rs.CLIReviews + rs.PRReviews,
		Critical:   rs.Critical,
		Major:      rs.Major,
		Minor:      rs.Minor,
		Nitpick:    rs.Nitpick,
		Accepted:   rs.Accepted,
		Rejected:   rs.Rejected,
		Escalated:  rs.Escalated,
	}
}

func toAPIUsageLine(l usage.Line) apiUsageLine {
	return apiUsageLine{
		Key:           plain(l.Key),
		Runs:          l.Runs,
		Rounds:        l.Rounds,
		Usage:         toAPIUsage(l.Usage),
		ReviewStats:   toAPIReviewStats(l.ReviewStats),
		AgentSeconds:  l.AgentSeconds,
		CheckSeconds:  l.CheckSeconds,
		ReproSeconds:  l.ReproSeconds,
		VerifySeconds: l.VerifySeconds,
		ReviewSeconds: l.ReviewSeconds,
	}
}

func toAPIUsageLines(in []usage.Line) []apiUsageLine {
	out := make([]apiUsageLine, len(in))
	for i, l := range in {
		out[i] = toAPIUsageLine(l)
	}
	return out
}

func toAPIPRWindow(w usage.PRWindow) apiPRWindow {
	return apiPRWindow{Repo: plain(w.Repo), Opened: w.Opened, Merged: w.Merged}
}

func toAPIPRWindows(in []usage.PRWindow) []apiPRWindow {
	out := make([]apiPRWindow, len(in))
	for i, w := range in {
		out[i] = toAPIPRWindow(w)
	}
	return out
}

func toAPIRecordWindow(w usage.RecordWindow) apiRecordWindow {
	return apiRecordWindow{Repo: plain(w.Repo), Finished: w.Finished, Merged: w.Merged, Closed: w.Closed, Declined: w.Declined}
}

func toAPIRecordWindows(in []usage.RecordWindow) []apiRecordWindow {
	out := make([]apiRecordWindow, len(in))
	for i, w := range in {
		out[i] = toAPIRecordWindow(w)
	}
	return out
}

func toAPIRuns(runs []store.Run) []apiRun {
	out := make([]apiRun, len(runs))
	for i, r := range runs {
		out[i] = apiRun{
			TaskID:        plain(r.TaskID),
			Stage:         plain(r.StageName()),
			Mode:          plain(r.Mode),
			FinishedAt:    r.FinishedAt,
			InProgress:    r.InProgress,
			Outcome:       plain(r.Outcome),
			ModelID:       plain(r.Model.ID),
			ModelLabel:    plain(r.Model.Label),
			ModelEffort:   plain(r.Model.Effort),
			Why:           plain(r.Why),
			Rounds:        r.Rounds,
			Usage:         toAPIUsage(r.Usage),
			ReviewStats:   toAPIReviewStats(r.ReviewStats),
			AgentSeconds:  r.AgentSeconds,
			CheckSeconds:  r.CheckSeconds,
			ReproSeconds:  r.ReproSeconds,
			VerifySeconds: r.VerifySeconds,
			ReviewSeconds: r.ReviewSeconds,
		}
	}
	return out
}
