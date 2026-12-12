package page

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

func TestFormatAndArchiveAndAddressingHelpers(t *testing.T) {
	t.Parallel()
	// glyph covers every state.
	for _, tc := range []struct {
		s    store.State
		want string
	}{
		{store.Approval, "hand"}, {store.Waiting, "hand"}, {store.Published, "pr"},
		{store.Merged, "check"}, {store.Closed, "x"}, {store.Declined, "x"},
		{store.Dropped, "x"}, {store.Found, "run"},
	} {
		if got := glyph(tc.s); got != tc.want {
			t.Errorf("glyph(%s) = %q; want %q", tc.s, got, tc.want)
		}
	}

	// RetryCooldown, dur, thousands, Ago.
	if got := RetryCooldown(now, now.Add(-time.Second)); got != "" {
		t.Errorf("RetryCooldown(past) = %q", got)
	}
	if got := RetryCooldown(now, now.Add(500*time.Millisecond)); got != "1s" {
		t.Errorf("RetryCooldown(500ms) = %q", got)
	}
	for _, tc := range []struct {
		d    time.Duration
		want string
	}{
		{30 * time.Second, "30s"}, {2 * time.Minute, "2m"}, {3 * time.Hour, "3h"}, {95 * time.Second, "1m35s"},
	} {
		if got := dur(tc.d); got != tc.want {
			t.Errorf("dur(%v) = %q; want %q", tc.d, got, tc.want)
		}
	}
	if got := thousands(-1234567); got != "-1,234,567" {
		t.Errorf("thousands(-1234567) = %q", got)
	}
	for _, tc := range []struct {
		at   time.Time
		want string
	}{
		{time.Time{}, "never"},
		{now.Add(-10 * time.Second), "just now"},
		{now.Add(-5 * time.Minute), "5m ago"},
		{now.Add(-3 * time.Hour), "3h ago"},
		{now.Add(-72 * time.Hour), "3d ago"},
	} {
		if got := Ago(now, tc.at); got != tc.want {
			t.Errorf("Ago(%v) = %q; want %q", tc.at, got, tc.want)
		}
	}

	// archive params & query matching.
	p1 := parseArchiveParams(url.Values{"window": {"7d"}, "state": {"declined"}, "page": {"2"}, "q": {"#99"}}, 0, 5)
	if p1.window != "7d" || p1.state != "declined" || p1.page != 2 || p1.rawQuery != "#99" {
		t.Errorf("parseArchiveParams = %+v", p1)
	}
	p2 := parseArchiveParams(url.Values{"state": {"bogus"}}, 0, 3)
	if p2.window != "all" || p2.state != "all" {
		t.Errorf("parseArchiveParams fallback = %+v", p2)
	}
	recs := []store.Record{
		{ID: "KW-1", State: store.Merged, PR: 99, Updated: now.Add(-2 * 24 * time.Hour), Ticket: tickets.Ticket{Key: "KW-1", Repo: "app", Title: "Alpha"}},
		{ID: "KW-2", State: store.Closed, Updated: now.Add(-15 * 24 * time.Hour), Ticket: tickets.Ticket{Key: "KW-2", Repo: "app", Title: "Beta"}},
		{ID: "KW-3", State: store.Declined, Updated: now.Add(-45 * 24 * time.Hour), Ticket: tickets.Ticket{Key: "KW-3", Repo: "app", Title: "Gamma"}},
		{ID: "KW-4", State: store.Found, Updated: now},
	}
	av7 := buildArchiveView(testKey, now, recs, url.Values{"window": {"7d"}, "q": {"#99"}}, IdentityMap{})
	if av7.MatchingTotal != 1 || av7.Rows[0].ID != "KW-1" {
		t.Errorf("archive 7d #99 = %+v", av7)
	}
	av30 := buildArchiveView(testKey, now, recs, url.Values{"window": {"30d"}, "state": {"closed"}}, IdentityMap{})
	if av30.MatchingTotal != 1 || av30.Rows[0].ID != "KW-2" {
		t.Errorf("archive 30d closed = %+v", av30)
	}
	if !archiveMatchesQuery(recs[0], "") {
		t.Error("empty query should match")
	}
	if archiveMatchesQuery(recs[0], "zzz-no-match") {
		t.Error("non-matching query should return false")
	}

	// addressing rows & collision keys.
	rows := buildAddressingRows("", []task.ProgressItem{
		{Kind: "review", Severity: "major", Where: "a.go:1", Summary: "s1", Detail: "d1"},
		{Kind: "review", Severity: "major", Where: "a.go:1", Summary: "s1", Detail: "d1"},
		{Summary: "  "},
	})
	if len(rows) != 3 || rows[0].DisclosureKey == rows[1].DisclosureKey {
		t.Errorf("buildAddressingRows = %+v", rows)
	}
	if buildAddressingRows("t", nil) != nil {
		t.Error("empty addressing should return nil")
	}
}

func TestRowIdentityDisplayStateAndLiveOverlay(t *testing.T) {
	t.Parallel()
	// Identity resolution from PRURL, CloneURL (HTTPS, SCP SSH, ssh://), and RepoFullNames.
	for _, tc := range []struct {
		clone, want string
	}{
		{"https://github.com/octo/app.git", "octo/app"},
		{"git@github.com:octo/app.git", "octo/app"},
		{"ssh://git@github.com/octo/app.git", "octo/app"},
		{"http://example.com/a/b", "a/b"},
		{"bad", ""},
		{"https://github.com/onlyone", ""},
		{"git@github.com:onlyone", ""},
	} {
		if got := fullNameFromCloneURL(tc.clone); got != tc.want {
			t.Errorf("fullNameFromCloneURL(%q) = %q; want %q", tc.clone, got, tc.want)
		}
	}
	for _, tc := range []struct {
		pr, want string
	}{
		{"https://github.com/octo/app/pull/12", "octo/app"},
		{"https://github.com/bad", ""},
		{"://bad", ""},
	} {
		if got := fullNameFromPRURL(tc.pr); got != tc.want {
			t.Errorf("fullNameFromPRURL(%q) = %q; want %q", tc.pr, got, tc.want)
		}
	}
	if isRepoSegment("") || isRepoSegment("..") || isRepoSegment("a b") {
		t.Error("invalid repo segments accepted")
	}
	idm := IdentityMap{
		RepoAccounts:  map[string]string{"app": "work"},
		AccountOwners: map[string]string{"work": "octo"},
		RepoFullNames: map[string]string{"app": "octo/app"},
	}
	rClone := store.Record{Ticket: tickets.Ticket{Repo: "app"}, Task: task.Task{RepoConfig: repoconfig.Config{CloneURL: "git@github.com:org/custom.git"}}}
	if _, _, fn := idm.ResolveRecord(rClone); fn != "org/custom" {
		t.Errorf("ResolveRecord clone = %q", fn)
	}
	rPR := store.Record{Ticket: tickets.Ticket{Repo: "app"}, PRURL: "https://github.com/org/frompr/pull/5"}
	if _, _, fn := idm.ResolveRecord(rPR); fn != "org/frompr" {
		t.Errorf("ResolveRecord pr = %q", fn)
	}

	// DisplayState, DisplayStateClass, openPRRank across all states & PRReview statuses.
	for _, st := range []string{
		store.ReviewStatusReadyToMerge, store.ReviewStatusChangesRequested,
		store.ReviewStatusUnbackedThreads, store.ReviewStatusNewComment,
		store.ReviewStatusWaitingForReview, store.ReviewStatusDraft, "unknown",
	} {
		r := Row{Record: store.Record{State: store.Published, PRReview: &store.PRReview{Status: st, UnbackedThreads: 2}}}
		_ = r.DisplayState()
		_ = r.DisplayStateClass()
		_ = openPRRank(r)
	}
	rUnb1 := Row{Record: store.Record{State: store.Published, PRReview: &store.PRReview{Status: store.ReviewStatusUnbackedThreads, UnbackedThreads: 1}}}
	if got := rUnb1.DisplayState(); got != "1 unbacked thread" {
		t.Errorf("unbacked 1 = %q", got)
	}
	_ = openPRRank(Row{Record: store.Record{State: store.Dropped}})
	_ = openPRRank(Row{Record: store.Record{State: store.Published}})

	// Active/planning/queued/fixing DisplayState + Can + StageRuns + clamps.
	for _, r := range []Row{
		{Record: store.Record{State: store.Queued}, Running: true, Spinning: true},
		{Record: store.Record{State: store.Fixing}},
		{Record: store.Record{State: store.Found}, ModelActive: true, Spinning: true},
		{Record: store.Record{State: store.Found}, LiveActive: true, Spinning: true, LivePlan: &PlanProgress{Stage: task.StagePlanning}},
		{Record: store.Record{State: store.Triaged}, ModelActive: true, Spinning: true},
		{Record: store.Record{State: store.Waiting, Runs: []store.Run{{Stage: "run", Mode: "implement"}}}, Continuable: true},
		{Record: store.Record{State: store.Waiting, PR: 5, Runs: []store.Run{{Stage: "run", Mode: "implement"}}}},
		{Record: store.Record{State: store.Declined}},
		{Record: store.Record{State: store.Approval, Plan: "p"}},
		{Record: store.Record{State: store.Dropped, PR: 9}},
	} {
		_ = r.DisplayState()
		_ = r.DisplayStateClass()
		for _, k := range Kinds {
			_ = r.Can(k)
		}
		_ = r.Can("unknown")
	}
	rRuns := Row{Record: store.Record{Runs: []store.Run{
		{Stage: store.StageRoute, Outcome: "routed"},
		{Stage: "run", Mode: "implement", Outcome: "done"},
	}}}
	if rRuns.StageRuns() != 2 {
		t.Errorf("StageRuns = %d", rRuns.StageRuns())
	}
	if clampPageSeconds(-5) != 0 {
		t.Error("negative seconds should clamp to 0")
	}
	uNeg := clampPageUsage(task.Usage{Input: -1, Output: -2, Thinking: -3, CacheRead: -4}, 100)
	if uNeg.Input != 0 || uNeg.Output != 0 || uNeg.Thinking != 0 || uNeg.CacheRead != 0 {
		t.Errorf("clampPageUsage = %+v", uNeg)
	}
	if cutPage("abcdef", 3) != "abc" {
		t.Errorf("cutPage = %q", cutPage("abcdef", 3))
	}

	// overlayLiveRun + setModelStatus + hasLiveRow + collectBoard + lookupRow errors.
	baseRec := record("KW-OV", store.Queued, "Live", "queued")
	baseRec.Task.ID = "kw-ov"
	baseRec.Task.Issued = now.Add(-10 * time.Minute)
	baseRec.Runs = []store.Run{{TaskID: "kw-ov", Stage: "run", Mode: "implement", Outcome: "done"}}
	ovRow := Row{Record: baseRec, Running: true, Now: now}
	overlayLiveRun(&ovRow, RunProgress{
		TaskID: "kw-ov", Mode: "implement", Round: 2, Issued: baseRec.Task.Issued,
		Stage: string(task.StageChecks), UpdatedAt: now,
		Rounds:      []RoundSummary{{N: 1, AgentSeconds: 5, Checks: []LeftCheck{{Name: "vet", OK: true, Took: 2 * time.Second}}, Review: &LeftReview{Seconds: 3}}},
		Usage:       task.Usage{Input: 500, Output: 200, CacheRead: 100},
		ReviewStats: task.ReviewStats{CLIReviews: 1, Major: 1},
	})
	if len(ovRow.Runs) != 2 || !ovRow.Runs[1].InProgress {
		t.Errorf("overlayLiveRun runs = %+v", ovRow.Runs)
	}
	// Guard branches in overlayLiveRun (empty taskID, mismatched taskID, mismatched issued, future skew, cloning, no activity).
	overlayLiveRun(&Row{Now: now}, RunProgress{})
	overlayLiveRun(&ovRow, RunProgress{TaskID: "other"})
	overlayLiveRun(&ovRow, RunProgress{TaskID: "kw-ov", Issued: now})
	overlayLiveRun(&ovRow, RunProgress{TaskID: "kw-ov", StartedAt: baseRec.Task.Issued.Add(-time.Minute)})
	overlayLiveRun(&ovRow, RunProgress{TaskID: "kw-ov", UpdatedAt: now.Add(time.Hour)})
	overlayLiveRun(&ovRow, RunProgress{TaskID: "kw-ov", Stage: string(task.StageCloning)})
	overlayLiveRun(&ovRow, RunProgress{TaskID: "kw-ov", Stage: string(task.StageAgent)})
	if !hasLiveRow([]Row{{Record: store.Record{State: store.Queued}, Running: true}}) {
		t.Error("hasLiveRow should be true")
	}
	if hasLiveRow([]Row{{Record: store.Record{State: store.Merged}}}) {
		t.Error("hasLiveRow merged should be false")
	}

	f := newFixture()
	f.page.ModelWaiting = func(string) bool { return true }
	f.page.ModelInFlight = func(string) bool { return false }
	f.page.PlanProgress = func(string) (PlanProgress, bool, error) { return PlanProgress{}, false, errors.New("boom") }
	f.page.Progress = func(string) (RunProgress, bool, error) { return RunProgress{}, false, errors.New("pboom") }
	f.recs = []store.Record{
		record("KW-F", store.Found, "Found", ""),
		record("KW-T", store.Triaged, "Triaged", ""),
		{ID: "KW-C", State: store.Queued, RetryAfter: now.Add(30 * time.Second), Ticket: tickets.Ticket{Key: "KW-C", Repo: "app"}},
	}
	f.snap = queue.Snapshot{Pending: []queue.Entry{{TaskID: "kw-c", Since: now.Add(-time.Minute)}}}
	f.page.Passes = func() Passes { return Passes{Untaken: "no worker", Running: true} }
	bd := f.page.collectBoard()
	if bd.Untaken != "no worker" {
		t.Errorf("Untaken = %q", bd.Untaken)
	}
	f.page.Records = func() ([]store.Record, error) { return nil, errors.New("disk err") }
	f.page.Queue = func() (queue.Snapshot, error) { return queue.Snapshot{}, errors.New("q err") }
	bdErr := f.page.collectBoard()
	if len(bdErr.Problems) != 2 {
		t.Errorf("collectBoard problems = %+v", bdErr.Problems)
	}
	if _, code, _ := f.page.lookupRow("KW-1"); code != 500 {
		t.Errorf("lookupRow error code = %d; want 500", code)
	}
	if _, code, _ := f.page.lookupRow("bad id"); code != 404 {
		t.Errorf("lookupRow invalid id code = %d; want 404", code)
	}
}

func TestLeftLiveHistoryDiffAndMultiPassHelpers(t *testing.T) {
	t.Parallel()
	// left_diff classifyDiffLine + patchDisclosureKey.
	inHdr := false
	for _, line := range []string{"diff --git a/x b/x", "--- a/x", "+++ b/x", "@@ -1 +1 @@", "+add", "-del", " ctx"} {
		_, inHdr = classifyDiffLine(line, inHdr)
	}
	if patchDisclosureKey("") == "" || patchDisclosureKey("KW-1") == "" {
		t.Error("patchDisclosureKey empty")
	}

	// left_history: formatSeverityCounts, roundDisplayNumber, roundDisclosureKey, buildReviewRoundView, findingSeverityBadge.
	if got := strings.Join(formatSeverityCounts(map[string]int{"critical": 1, "major": 2, "minor": 3, "nitpick": 1, "other": 1}), ", "); !strings.Contains(got, "1 critical") || !strings.Contains(got, "2 major") {
		t.Errorf("formatSeverityCounts = %q", got)
	}
	if len(formatSeverityCounts(nil)) != 0 {
		t.Error("nil severity counts should be empty")
	}
	if roundDisplayNumber(RoundSummary{N: 0}, 2) != 3 || roundDisplayNumber(RoundSummary{N: 5}, 0) != 5 {
		t.Error("roundDisplayNumber mismatch")
	}
	if roundDisclosureKey("", "c", 1, map[int]int{}) == "" {
		t.Error("roundDisclosureKey empty")
	}
	for _, tc := range []LeftFinding{
		{Severity: "critical"}, {Severity: "major"}, {Severity: "minor"}, {Severity: "nitpick"}, {Severity: "unknown"}, {Severity: "minor", Question: true}, {},
	} {
		_, _ = findingSeverityBadge(tc)
	}
	rh := buildReviewHistory([]RoundSummary{
		{N: 1, Review: &LeftReview{Clean: false, Blocking: 1, BySeverity: map[string]int{"major": 1}, Findings: []LeftFinding{{Severity: "major", File: "a.go", Line: 10, Title: "bad"}}}},
		{N: 2, Review: &LeftReview{Incomplete: "timeout", Findings: []LeftFinding{{Severity: "minor", Question: true, Title: "Question: ok?"}}}},
		{N: 3, Review: &LeftReview{Clean: true}},
	}, disclosurePrefixLeft)
	if rh == nil || len(rh.Earlier) != 2 || rh.Latest.N != 3 {
		t.Errorf("buildReviewHistory = %+v", rh)
	}

	// left_live: activeBannerStep, buildActiveRunBanner, buildActivePlanBanner, buildLiveView, gaugeLevel, FormatRunSummary/Line, FormatPlanSummary/Line, ActiveTaskID, briefDur.
	stepIdx := 3
	for _, p := range []RunProgress{
		{Stage: string(task.StageAgent), StepIndex: &stepIdx, StepTool: "edit_file", StepTarget: "a.go", StepBreadcrumb: "step 3 edit a.go", AgentReason: "fixing"},
		{Stage: string(task.StageAgent), StepIndex: &stepIdx, StepTool: "edit_file", StepTarget: "a.go"},
		{Stage: string(task.StageAgent), StepTool: "read_file"},
		{Stage: string(task.StageAgent), AgentReason: "analyzing"},
		{Stage: string(task.StageChecks), CurrentCheck: "go test", CheckIndex: 1, CheckTotal: 2},
		{Stage: string(task.StageChecks), CurrentCheck: "go vet"},
		{Stage: string(task.StageChecks)},
		{Stage: string(task.StageReview), ReviewAttempt: 2, RateLimitWait: "30s"},
		{Stage: string(task.StageReview), ReviewAttempt: 2},
		{Stage: string(task.StageReview)},
		{Stage: ""},
	} {
		p.TaskID = "kw-1"
		p.Mode = "implement"
		p.Round = 1
		p.MaxRounds = 3
		p.StartedAt = now.Add(-2 * time.Minute)
		p.UpdatedAt = now
		p.MaxDuration = 10 * time.Minute
		p.MaxTokens = 1000
		p.TotalTokens = 950
		p.MaxCheckFixes = 3
		p.CheckFixes = 3
		p.Usage = task.Usage{Input: 800, Output: 150, CacheRead: 200}
		p.RoundUsage = task.Usage{Input: 400, Output: 50, CacheRead: 100}
		p.LastStepUsage = &task.Usage{Input: 100, Output: 20}
		_ = buildActiveRunBanner(now, Row{Running: true}, p, 1)
		_ = buildLiveView(now, p, false, 2)
		_, _, _ = FormatRunSummary(now, p)
		_ = FormatRunLine(now, p)
	}
	_ = activeBannerStep(RunProgress{Stage: string(task.StageAgent)})
	for _, pct := range []struct{ v, c int64 }{{0, 0}, {10, 100}, {80, 100}, {95, 100}} {
		_ = gaugeLevel(pct.v, pct.c)
	}
	pp := PlanProgress{RecordID: "KW-1", Stage: task.StagePlanning, StartedAt: now.Add(-45 * time.Second), StepIndex: &stepIdx, StepTool: "read_file", StepBreadcrumb: "step 3 read"}
	_ = buildActivePlanBanner(now, pp)
	_ = buildPlanView(now, pp)
	_, _ = FormatPlanSummary(now, pp)
	_ = FormatPlanLine(now, pp)
	pp2 := PlanProgress{RecordID: "KW-1", Stage: task.StageHydrating, StartedAt: now.Add(-5 * time.Second)}
	_, _ = FormatPlanSummary(now, pp2)
	_ = FormatPlanLine(now, pp2)

	// ActiveTaskID & activeTaskIDWithDone.
	_ = ActiveTaskID("KW-1", "kw-1", 0, "app", false, []string{"kw-1"}, nil)
	_ = ActiveTaskID("KW-2", "", 7, "app", true, nil, []string{"app-pr7-r1"})
	_ = activeTaskIDWithDone("KW-3", "kw-3", 7, "app", "https://github.com/octo/app/pull/7", true, nil, nil, []string{"app-pr7-r1"})
	_ = activeTaskIDWithDone("KW-4", "", 0, "app", "", false, nil, nil, []string{"kw-4"})
	_ = activeTaskIDWithDone("KW-5", "", 7, "app", "https://github.com/octo/app/pull/7", true, []string{"app-12345678-pr7-r2"}, nil, nil)
	_ = activeTaskIDWithDone("KW-6", "", 7, "app", "", true, nil, []string{"app-pr7-r1", "app-pr7-r3"}, nil)
	for _, d := range []time.Duration{-time.Second, 5 * time.Second, 90 * time.Second, 2*time.Hour + 5*time.Minute, 3 * time.Hour} {
		_ = briefDur(d)
	}

	// left.go & left_format.go multi-pass, archived passes, round rows, usage cells.
	l1 := RunLeft{
		TaskID: "kw-1", Mode: "implement", StartedAt: now.Add(-10 * time.Minute), FinishedAt: now.Add(-5 * time.Minute),
		Outcome: "needs_human", Reason: "cap hit", Usage: task.Usage{Input: 1000, Output: 500, CacheRead: 400},
		Rounds: []RoundSummary{
			{N: 1, AgentSeconds: 12, Usage: task.Usage{Input: 500, Output: 200, CacheRead: 200}, Checks: []LeftCheck{{Name: "vet", OK: false, Took: time.Second}}, Verdict: "fix"},
			{N: 2, AgentSeconds: 8, Tokens: 300, Review: &LeftReview{Clean: false, Blocking: 1, BySeverity: map[string]int{"major": 1}}, Verdict: "retry"},
		},
	}
	l2 := RunLeft{TaskID: "kw-1", Mode: "resolve", FinishedAt: now.Add(-2 * time.Minute), Outcome: "done"}
	if _, ok := matchingArchivedLeft(store.Run{TaskID: "kw-1", FinishedAt: l1.FinishedAt}, []PassLeft{{Seq: 1, Left: l1}}); !ok {
		t.Error("matchingArchivedLeft should match")
	}
	if _, ok := matchingArchivedLeft(store.Run{TaskID: "other"}, []PassLeft{{Seq: 1, Left: l1}}); ok {
		t.Error("matchingArchivedLeft should not match wrong task")
	}
	for _, stg := range []string{store.StageRoute, store.StageHydrate, store.StageTriage, store.StagePlan, task.StagePlanning, "custom"} {
		_ = stagePassLabel(stg)
	}
	if roundFailedCheck(RoundSummary{Checks: []LeftCheck{{Name: "vet", OK: false}}}) != "vet" {
		t.Error("roundFailedCheck fallback failed")
	}
	if !hasAnyChecks(&l1) || hasAnyChecks(nil) || !hasAnyReview(&l1) || hasAnyReview(nil) {
		t.Error("hasAnyChecks/hasAnyReview mismatch")
	}
	_ = formatLeftDuration(l1)
	_ = formatLeftDuration(l2)
	_ = formatRoundsMeta(l1)
	_ = formatCacheReads(task.Usage{Input: 1000, CacheRead: 400})
	_ = formatCacheReads(task.Usage{})
	_ = formatUsageLine(l1.Usage)
	_, _, _ = formatRoundUsageCells(l1.Rounds[0].Usage)
	_, _, _ = formatRoundUsageCells(l1.Rounds[1].Usage)
	_ = formatReviewSummary(&LeftReview{Clean: true})
	_ = formatReviewSummary(&LeftReview{Incomplete: "rate limit"})
	_ = formatReviewSummary(&LeftReview{Blocking: 2})
	_ = formatLiveReviewSummary(RunProgress{RateLimitWait: "10s"})
	_ = formatLiveReviewSummary(RunProgress{ReviewAttempt: 2})
	_ = formatLiveReviewSummary(RunProgress{ReviewFindings: []LeftFinding{{Title: "x"}}})
	_ = activeRoundUsage(RunProgress{RoundUsage: task.Usage{Input: 100}})
	_ = activeRoundUsage(RunProgress{RoundTokens: 250})
	_ = activeRoundRow(now, RunProgress{Round: 3, Stage: task.StageChecks, CurrentCheck: "vet", CheckIndex: 1, CheckTotal: 2, StartedAt: now.Add(-time.Minute)})
	_ = activeRoundRow(now, RunProgress{Round: 3, Stage: task.StageChecks, CurrentCheck: "vet"})
	_ = activeRoundRow(now, RunProgress{Round: 3, Stage: task.StageReview, RateLimitWait: "20s"})
	_ = inferWorkerPassMode(0, "kw-1", "resolve")
	_ = inferWorkerPassMode(1, "app-pr7-r1", "")
	_ = inferWorkerPassMode(0, "kw-1", "")
	_ = activePassMode(Row{Record: store.Record{PR: 5}}, RunProgress{Mode: ""})
	_ = activePassMode(Row{}, RunProgress{Mode: ""})
	_ = inProgressMatchesLive(store.Run{TaskID: "kw-1", InProgress: true}, &RunProgress{TaskID: "kw-1"})
	_ = leftUsageTotal(RunLeft{Rounds: []RoundSummary{{Tokens: 120}}})

	f := newFixture()
	f.page.TaskPasses = func(string) ([]PassLeft, error) {
		return []PassLeft{
			{Seq: 1, Left: l1},
			{Seq: 2, Left: l2},
		}, nil
	}
	rMP := Row{
		Record: store.Record{
			ID: "KW-1", State: store.Queued, Task: task.Task{ID: "kw-1"},
			Runs: []store.Run{
				{Stage: store.StageTriage, Outcome: "ok", FinishedAt: now.Add(-15 * time.Minute)},
				{TaskID: "kw-1", Stage: "run", Mode: "implement", Outcome: "needs_human", FinishedAt: l1.FinishedAt, Rounds: 2},
			},
		},
	}
	arch := f.page.loadAttemptPasses(rMP, rMP.Runs, true, now.Add(-20*time.Minute))
	merged := mergeWorkerPassesWithLive(rMP.Runs, arch, &RunProgress{TaskID: "kw-1", Mode: "resolve", StartedAt: now.Add(-time.Minute)})
	_ = buildPastPassViews(now, arch, merged)
	_ = buildMultiPassView(now, rMP, rMP.Runs, merged, &RunProgress{TaskID: "kw-1", Mode: "resolve", StartedAt: now.Add(-time.Minute)})
	if reconcileLiveRun(&RunProgress{TaskID: "kw-1", StartedAt: l1.StartedAt}, arch) != nil {
		t.Error("stale live run matching archived pass should reconcile to nil")
	}
}

func TestSetupStateAndJiraProjectionHelpers(t *testing.T) {
	t.Parallel()
	st := SetupState{
		Accounts: []GitHubAccountState{
			{ID: "a1", AuthMode: "app", Owner: "alice", Login: "alice"},
			{ID: "a2", AuthMode: "pat", Owner: "bob", Login: "bob", Expired: true},
			{ID: "a3", AuthMode: "app", Owner: "carol", Login: "other", NotOwner: true},
			{ID: "a4", AuthMode: "pat", Owner: "dan", WrongTokenType: true},
			{ID: "a5", AuthMode: "app", Owner: "eve", Problem: "bad json"},
			{ID: "a6", AuthMode: "app", Owner: "frank"},
		},
		EditAccountID:    "a1",
		EditAccountDraft: AccountForm{ID: "a1", Owner: "draft-alice"},
		Repos: []RepoState{
			{Name: "r1", FullName: "alice/r1", Account: "a1", AccountOwner: "alice", Tickets: true, Configured: true, Starred: true},
			{Name: "r2", FullName: "bob/r2", Account: "a2", AccountOwner: "bob", CodeRabbitOff: true, Base: "dev", CustomBase: true},
			{Name: "r3", FullName: "org/r3", Ambiguous: true, CodeRabbitDeepOff: true, CodeRabbitVerify: true},
		},
	}
	if !st.HasAccount("a1") || st.HasAccount("missing") {
		t.Error("HasAccount mismatch")
	}
	if d := st.EditDraftFor(st.Accounts[0]); d.Owner != "draft-alice" || !d.NonEmpty() {
		t.Errorf("EditDraftFor(matching) = %+v", d)
	}
	if d := st.EditDraftFor(st.Accounts[1]); d.Owner != "bob" {
		t.Errorf("EditDraftFor(default) = %+v", d)
	}
	for _, a := range st.Accounts {
		_ = a.ModeLabel()
		_ = a.StatusLabel()
		_ = a.StatusClass()
	}
	for _, r := range st.Repos {
		_ = r.SearchText()
		for _, jiraActive := range []bool{false, true} {
			_ = r.SourcesLabel(jiraActive)
			_ = r.SourcesClass(jiraActive)
			_ = r.IntakeSummary(jiraActive)
		}
		_ = r.CodeRabbitLabel()
		_ = r.CodeRabbitClass()
		_ = r.MatchesAccount("")
		_ = r.MatchesAccount("a1")
		_ = r.MatchesAccount(AccountFilterNeeds)
		_ = r.Matches("setup", "", "")
		_ = r.Matches("starred", "", "r1")
		_ = r.Matches("all", AccountFilterNeeds, "r3")
	}
	_ = st.HiddenRepos()
	_ = st.AccountRepos("a1")
	_ = st.TotalReposFor("a1")
	_ = st.NeedsAccountRepos()
	_ = st.ListedRepos("all", "", "")

	// Jira ProjectOptions, removeProjectKey, projectJiraSetupState.
	j := JiraState{
		Site: "https://acme.atlassian.net", Email: "a@b.com", Projects: "ENG\nOPS\nEXTRA\n!!!",
		Discovered: []tickets.JiraProject{{Key: "ENG"}, {Key: "ENG", Name: "Eng"}, {Key: "bad!"}},
		Manual:     []tickets.JiraProject{{Key: "OPS"}, {Key: "OPS", Name: "Ops"}, {Key: "ENG", Name: "Eng2"}, {Key: "bad!"}},
	}
	if opts := j.ProjectOptions(); len(opts) != 3 {
		t.Errorf("ProjectOptions = %+v", opts)
	}
	if !j.HasSelected() {
		t.Error("HasSelected should be true")
	}
	if (JiraState{}).HasSelected() {
		t.Error("empty HasSelected should be false")
	}
	// Cover remaining ModeLabel / CodeRabbitLabel / Matches branches.
	_ = (GitHubAccountState{AuthMode: "token"}).ModeLabel()
	_ = (GitHubAccountState{AuthMode: "other"}).ModeLabel()
	_ = (RepoState{CodeRabbitOff: false, CodeRabbitDeepOff: false, CodeRabbitVerify: true}).CodeRabbitLabel()
	_ = (RepoState{CodeRabbitOff: false, CodeRabbitDeepOff: false, CodeRabbitVerify: false}).CodeRabbitLabel()
	_ = (RepoState{Name: "x"}).Matches("unknown", "", "nomatch")
	_ = (RepoState{Name: "x", Starred: false}).Matches("starred", "", "")
	if got := removeProjectKey("ENG\nOPS\nQA", "ops", "\n"); got != "ENG\nQA" {
		t.Errorf("removeProjectKey = %q", got)
	}
	if id := newPreviewID(); !strings.HasPrefix(id, "p_") {
		t.Errorf("newPreviewID = %q", id)
	}
	prevFn := func(id, site string) ([]tickets.JiraProject, []tickets.JiraProject, bool) {
		return []tickets.JiraProject{{Key: "ENG"}}, []tickets.JiraProject{{Key: "OPS"}}, true
	}
	projectJiraSetupState(&j, prevFn, JiraForm{
		Site: "https://acme.atlassian.net", Email: "a@b.com", Projects: "ENG", AddProjects: "QA",
		CloudID: "11111111-1111-1111-1111-111111111111", PreviewID: "p_123",
	}, false, nil)
	projectJiraSetupState(&j, nil, JiraForm{
		Site: "https://other.atlassian.net", Email: "a@b.com", Projects: "ENG\nOPS", RemoveProject: "OPS",
		CloudID: "11111111-1111-1111-1111-111111111111",
	}, false, nil)
	projectJiraSetupState(&j, nil, JiraForm{
		Site: "https://different.atlassian.net", Email: "a@b.com",
	}, false, errors.New("bad creds"))
}

func TestEdgeBranchCoverage(t *testing.T) {
	t.Parallel()
	// left.go: loadAttemptPasses error, pre-reset skip, empty TaskID, tie-break; mergeWorkerPassesWithLive in-progress & tie-break.
	t0 := now.Add(-30 * time.Minute)
	f := newFixture()
	f.page.TaskPasses = func(id string) ([]PassLeft, error) {
		if id == "bad" {
			return nil, errors.New("io err")
		}
		return []PassLeft{
			{Seq: 1, Left: RunLeft{FinishedAt: t0.Add(-5 * time.Minute)}},                                    // pre-reset skip
			{Seq: 2, Left: RunLeft{StartedAt: t0.Add(2 * time.Minute), FinishedAt: t0.Add(6 * time.Minute)}}, // empty TaskID fill
			{Seq: 1, Left: RunLeft{TaskID: "kw-1", StartedAt: t0.Add(2 * time.Minute), FinishedAt: t0.Add(4 * time.Minute)}},
			{Seq: 3, Left: RunLeft{TaskID: "kw-1", StartedAt: t0.Add(2 * time.Minute), FinishedAt: t0.Add(4 * time.Minute)}},
		}, nil
	}
	r := Row{Record: store.Record{ID: "KW-1", State: store.Queued, Task: task.Task{ID: "kw-1"}, Runs: []store.Run{{TaskID: "bad"}}}}
	arch := f.page.loadAttemptPasses(r, r.Runs, true, t0)
	if len(arch) != 3 {
		t.Fatalf("loadAttemptPasses len = %d; want 3", len(arch))
	}
	// reconcileLiveRun skips non-matching TaskID.
	if reconcileLiveRun(&RunProgress{TaskID: "other", StartedAt: t0.Add(2 * time.Minute)}, arch) == nil {
		t.Error("non-matching task should not reconcile to nil")
	}
	// mergeWorkerPassesWithLive: in-progress run matched by archive + live-matching in-progress skipped + equal orderAt tie-break.
	issued := t0.Add(1 * time.Minute)
	liveIssued := t0.Add(10 * time.Minute)
	attemptRuns := []store.Run{
		{TaskID: "kw-1", InProgress: true, Issued: issued},
		{TaskID: "kw-live", InProgress: true, Issued: liveIssued},
		{TaskID: "kw-extra", FinishedAt: t0.Add(2 * time.Minute)},
	}
	live := &RunProgress{TaskID: "kw-live", Issued: liveIssued, StartedAt: liveIssued}
	merged := mergeWorkerPassesWithLive(attemptRuns, arch, live)
	if len(merged) == 0 {
		t.Error("merged should not be empty")
	}

	// left_live.go: future StartedAt clamping, Round=0, Resume/out.stage, ReviewFindings, FormatPlanLine zero StartedAt, activeTaskIDWithDone branches.
	future := now.Add(5 * time.Minute)
	progFuture := RunProgress{
		TaskID: "kw-1", Stage: string(task.StageReview), Round: 0, StartedAt: future, UpdatedAt: future.Add(time.Second),
		MaxDuration: time.Minute, SourceDir: "out.stage", Resume: true,
		ReviewFindings: []LeftFinding{{Severity: "minor", Title: "nit"}},
	}
	_ = buildActiveRunBanner(now, Row{}, progFuture, 1)
	_ = buildLiveView(now, progFuture, true, 0)
	_, _, _ = FormatRunSummary(now, progFuture)
	_, _, _ = FormatRunSummary(now, RunProgress{Stage: "custom", StartedAt: future})

	ppFuture := PlanProgress{RecordID: "KW-1", Stage: "", StartedAt: future, StepTool: "grep"}
	_ = buildActivePlanBanner(now, ppFuture)
	_ = buildPlanView(now, ppFuture)
	_, _ = FormatPlanSummary(now, ppFuture)
	_ = FormatPlanLine(now, PlanProgress{RecordID: "KW-1", Stage: ""})

	_ = activeTaskIDWithDone("KW-1", "", 0, "", "", true, []string{"kw-1-r2"}, nil, nil)
	_ = activeTaskIDWithDone("KW-1", "custom-task", 0, "", "", true, nil, nil, nil)
	_ = activeTaskIDWithDone("KW-1", "", 7, "app", "", true, nil, nil, nil)
	_ = activeTaskIDWithDone("KW-1", "", 0, "", "", true, nil, nil, nil)

	// setup_state.go remaining branches + api_setup finishAPISetup error branch.
	_ = (GitHubAccountState{Problem: "bad", Health: "err"}).StatusLabel()
	_ = (GitHubAccountState{Problem: "bad", Health: "err"}).StatusClass()
	_ = (GitHubAccountState{AuthMode: "app", Login: "me", Renews: now.Add(-time.Minute)}).StatusLabel()
	_ = (GitHubAccountState{AuthMode: "app", Login: "me", Renews: now.Add(-time.Minute)}).StatusClass()
	_ = (RepoState{CodeRabbitOff: false, CodeRabbitDeepOff: true, CodeRabbitVerify: false}).CodeRabbitLabel()
	_ = (RepoState{CodeRabbitOff: false, CodeRabbitDeepOff: true, CodeRabbitVerify: true}).CodeRabbitLabel()
	_ = (SetupState{EditAccountID: "a1", EditAccountDraft: AccountForm{}}).EditDraftFor(GitHubAccountState{ID: "a1", Owner: "x"})

	sf := &setupFake{err: errors.New("conflict boom")}
	f.withSetup(sf, false)
	reqErr := httptest.NewRequest(http.MethodPost, "http://"+testAddr+"/"+testKey+"/api/setup/agy", strings.NewReader(`{}`))
	reqErr.Header.Set("Content-Type", "application/json")
	reqErr.Header.Set("Origin", "http://"+testAddr)
	reqErr.Header.Set("Sec-Fetch-Site", "same-origin")
	wErr := httptest.NewRecorder()
	f.page.ServeHTTP(wErr, reqErr)
	if wErr.Code != http.StatusConflict {
		t.Errorf("finishAPISetup err code = %d; want 409", wErr.Code)
	}

	// left.go: inferWorkerPassMode("continue"), activePassMode(PR.Round, parseFixRoundFromID), buildMultiPassView(stage dur/rounds, unarchived worker dur/rounds, activeLive negative elapsed, LivePlan empty stage & negative elapsed).
	_ = inferWorkerPassMode(1, "kw-1", "")
	_ = activePassMode(Row{Record: store.Record{State: store.Fixing, Task: task.Task{PR: &task.PullRequest{Round: 2}}}}, RunProgress{})
	_ = activePassMode(Row{Record: store.Record{State: store.Fixing}}, RunProgress{TaskID: "app-pr7-r3"})
	_ = activePassMode(Row{Record: store.Record{State: store.Fixing}}, RunProgress{TaskID: "kw-1"})
	_ = activePassMode(Row{Record: store.Record{Task: task.Task{Resume: true}}}, RunProgress{})
	mpRuns := []store.Run{
		{Stage: store.StagePlan, Outcome: "planned", Rounds: 2, AgentSeconds: 5},
		{TaskID: "kw-99", Stage: "run", Mode: "implement", Outcome: "done", Rounds: 2, AgentSeconds: 10},
	}
	rRun := mpRuns[1]
	_ = buildMultiPassView(now, Row{}, mpRuns, []mergedWorkerPass{{run: &rRun}}, &RunProgress{TaskID: "kw-1", StartedAt: future})
	_ = buildMultiPassView(now, Row{LivePlan: &PlanProgress{Stage: "", StartedAt: future}}, mpRuns, nil, nil)

	// row.go: fullNameFromCloneURL IPv6/scheme/error branches + DisplayState hydrating branches.
	for _, u := range []string{
		"ftp://example.com/a/b",
		"https:///missinghost",
		"git@[::1]:octo/app.git",
		"git@[bad",
		"git@host::bad",
	} {
		_ = fullNameFromCloneURL(u)
	}
	_ = (Row{Record: store.Record{State: store.Found}, ModelActive: true, Spinning: true, LivePlan: &PlanProgress{Stage: task.StageHydrating}}).DisplayState()
	_ = (Row{Record: store.Record{State: store.Triaged}, ModelActive: true, Spinning: true, LivePlan: &PlanProgress{Stage: task.StageHydrating}}).DisplayState()

	// workflow_worker.go: liveReviewRan(nil), liveReviewDoneCaption(clean, reviewed), doneReviewCaption(fixed after review).
	if liveReviewRan(nil) {
		t.Error("liveReviewRan(nil) should be false")
	}
	_ = liveReviewDoneCaption(&RunProgress{Rounds: []RoundSummary{{Review: &LeftReview{Clean: true}}}})
	_ = liveReviewDoneCaption(&RunProgress{})
	_ = doneReviewCaption(Row{}, store.Run{}, false, &RunLeft{Rounds: []RoundSummary{{Verdict: "fixed after review"}}})

	// left_format.go: formatLeftDuration (round fallback), formatRoundsMeta (1 round), formatReviewSummary (0 blocking), formatLiveReviewSummary (empty).
	_ = formatLeftDuration(RunLeft{Rounds: []RoundSummary{{AgentSeconds: 5}}})
	_ = formatRoundsMeta(RunLeft{Rounds: []RoundSummary{{N: 1}}})
	_ = formatReviewSummary(&LeftReview{Clean: false, Blocking: 0})
	_ = formatLiveReviewSummary(RunProgress{})
	_ = formatUsageLine(task.Usage{Input: 10, Thinking: 5})
	_, _, _ = formatRoundUsageCells(task.Usage{Input: 10, CacheRead: 5})

	// page.go: collectBoard >20 done clamp + openPRRank tie-break + lookupRow PassLive.
	fBoard := newFixture()
	fBoard.page.Passes = func() Passes { return Passes{Running: true} }
	for i := 0; i < maxDone+2; i++ {
		fBoard.recs = append(fBoard.recs, store.Record{ID: "KW-D" + string(rune('A'+i)), State: store.Merged, Updated: now.Add(-time.Duration(i) * time.Minute)})
	}
	fBoard.recs = append(fBoard.recs,
		store.Record{ID: "KW-P1", State: store.Published, PR: 1, PRReview: &store.PRReview{Status: store.ReviewStatusDraft}, Updated: now},
		store.Record{ID: "KW-P2", State: store.Published, PR: 2, PRReview: &store.PRReview{Status: store.ReviewStatusReadyToMerge}, Updated: now.Add(-time.Minute)},
	)
	bdMany := fBoard.page.collectBoard()
	if len(bdMany.Done) != maxDone || bdMany.Open[0].ID != "KW-P2" {
		t.Errorf("collectBoard clamp/sort = done:%d firstOpen:%s", len(bdMany.Done), bdMany.Open[0].ID)
	}
	if rowLive, code, _ := fBoard.page.lookupRow("KW-P1"); code != http.StatusOK || !rowLive.PassLive {
		t.Errorf("lookupRow PassLive = %d %v", code, rowLive.PassLive)
	}

	// archive.go 7d cutoff skip + left_history duplicate disclosure key.
	_ = buildArchiveView(testKey, now, []store.Record{
		{ID: "KW-OLD", State: store.Merged, Updated: now.Add(-10 * 24 * time.Hour)},
	}, url.Values{"window": {"7d"}}, IdentityMap{})
	seenRounds := map[int]int{}
	_ = roundDisclosureKey("p", "c", 1, seenRounds)
	_ = roundDisclosureKey("p", "c", 1, seenRounds)
	_ = formatReviewSummary(&LeftReview{Clean: false, Blocking: 0, Findings: []LeftFinding{{Title: "x"}}})
	_ = formatReviewSummary(&LeftReview{Clean: false, Blocking: 0})
}
