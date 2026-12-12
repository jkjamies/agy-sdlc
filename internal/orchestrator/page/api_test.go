package page

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

func (f *fixture) apiPost(t *testing.T, path string, body any, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	var rdr io.Reader
	switch v := body.(type) {
	case nil:
		rdr = strings.NewReader("{}")
	case string:
		rdr = strings.NewReader(v)
	default:
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		rdr = bytes.NewReader(b)
	}
	r := httptest.NewRequest(http.MethodPost, "http://"+testAddr+path, rdr)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", "http://"+testAddr)
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	for k, v := range headers {
		if v == "" {
			r.Header.Del(k)
		} else {
			r.Header.Set(k, v)
		}
	}
	w := httptest.NewRecorder()
	f.page.ServeHTTP(w, r)
	return w
}

func decodeJSON[T any](t *testing.T, w *httptest.ResponseRecorder) T {
	t.Helper()
	var out T
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode JSON (%d): %v\nbody: %s", w.Code, err, w.Body.String())
	}
	return out
}

func TestAPISecurityGuardsAndHeaders(t *testing.T) {
	t.Parallel()
	f := newFixture()
	sf := &setupFake{}
	f.withSetup(sf, true)

	// Host check.
	r := httptest.NewRequest(http.MethodGet, "http://evil.example:8249/"+testKey+"/api/board", nil)
	w := httptest.NewRecorder()
	f.page.ServeHTTP(w, r)
	if w.Code != http.StatusForbidden {
		t.Fatalf("GET wrong Host = %d; want 403", w.Code)
	}

	// Constant-time key prefix check.
	for _, bad := range []string{"/wrong/api/board", "/api/board", "/" + testKey + "x/api/board"} {
		if w := f.get(t, bad); w.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d; want 404", bad, w.Code)
		}
	}

	// Required security headers on API GETs and errors.
	for _, path := range []string{"/" + testKey + "/api/board", "/" + testKey + "/api/unknown", "/" + testKey + "/api/records/KW-404"} {
		w := f.get(t, path)
		for h, want := range map[string]string{
			"Cache-Control":          "no-store",
			"X-Content-Type-Options": "nosniff",
			"X-Frame-Options":        "DENY",
			"Referrer-Policy":        "same-origin",
		} {
			if got := w.Header().Get(h); got != want {
				t.Errorf("%s header %s = %q, want %q", path, h, got, want)
			}
		}
		if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
			t.Errorf("%s Content-Type = %q; want application/json", path, ct)
		}
	}

	// Method enforcement.
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/" + testKey + "/api/board"},
		{http.MethodPost, "/" + testKey + "/api/archive"},
		{http.MethodPost, "/" + testKey + "/api/usage"},
		{http.MethodPost, "/" + testKey + "/api/records/KW-1"},
		{http.MethodPost, "/" + testKey + "/api/events"},
		{http.MethodPost, "/" + testKey + "/api/setup"},
		{http.MethodPost, "/" + testKey + "/api/setup/login"},
		{http.MethodPost, "/" + testKey + "/api/setup/models"},
		{http.MethodPost, "/" + testKey + "/api/setup/file"},
		{http.MethodGet, "/" + testKey + "/api/actions/pause"},
		{http.MethodGet, "/" + testKey + "/api/setup/agy"},
	} {
		req := httptest.NewRequest(tc.method, "http://"+testAddr+tc.path, nil)
		rec := httptest.NewRecorder()
		f.page.ServeHTTP(rec, req)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s %s = %d; want 405", tc.method, tc.path, rec.Code)
		}
	}

	// Origin, Sec-Fetch-Site, Content-Type, malformed JSON, trailing data, and body limits.
	for name, hdrs := range map[string]map[string]string{
		"missing Origin":  {"Origin": ""},
		"other Origin":    {"Origin": "https://evil.example"},
		"other port":      {"Origin": "http://127.0.0.1:9999"},
		"null Origin":     {"Origin": "null"},
		"cross-site":      {"Sec-Fetch-Site": "cross-site"},
		"same-site":       {"Sec-Fetch-Site": "same-site"},
		"none fetch site": {"Sec-Fetch-Site": "none"},
	} {
		if w := f.apiPost(t, "/"+testKey+"/api/actions/pause", "{}", hdrs); w.Code != http.StatusForbidden {
			t.Errorf("POST %s = %d; want 403", name, w.Code)
		}
	}
	// Missing Sec-Fetch-Site with exact Origin succeeds.
	if w := f.apiPost(t, "/"+testKey+"/api/actions/pause", "{}", map[string]string{"Sec-Fetch-Site": ""}); w.Code != http.StatusOK {
		t.Errorf("POST without Sec-Fetch-Site = %d: %s", w.Code, w.Body.String())
	}
	// Wrong Content-Type -> 415.
	for _, ct := range []string{"", "text/plain", "application/x-www-form-urlencoded"} {
		if w := f.apiPost(t, "/"+testKey+"/api/actions/pause", "{}", map[string]string{"Content-Type": ct}); w.Code != http.StatusUnsupportedMediaType {
			t.Errorf("POST Content-Type=%q = %d; want 415", ct, w.Code)
		}
	}
	// Charset parameter on application/json is accepted.
	if w := f.apiPost(t, "/"+testKey+"/api/actions/pause", "{}", map[string]string{"Content-Type": "application/json; charset=utf-8"}); w.Code != http.StatusOK {
		t.Errorf("POST json with charset = %d: %s", w.Code, w.Body.String())
	}
	// Malformed JSON and trailing JSON -> 400.
	if w := f.apiPost(t, "/"+testKey+"/api/actions/retry", `{bad`, nil); w.Code != http.StatusBadRequest {
		t.Errorf("malformed JSON = %d; want 400", w.Code)
	}
	if w := f.apiPost(t, "/"+testKey+"/api/actions/retry", `{"id":"KW-1"}{"extra":1}`, nil); w.Code != http.StatusBadRequest {
		t.Errorf("trailing JSON = %d; want 400", w.Code)
	}
	if w := f.apiPost(t, "/"+testKey+"/api/actions/retry", `{"id":"KW-1"} bad`, nil); w.Code != http.StatusBadRequest {
		t.Errorf("trailing garbage = %d; want 400", w.Code)
	}
	if w := f.apiPost(t, "/"+testKey+"/api/setup/agy", "", nil); w.Code != http.StatusOK {
		t.Errorf("empty no-arg setup body = %d: %s", w.Code, w.Body.String())
	}
	// Body limits: 4 KiB action, 16 KiB setup, 256 KiB edit.
	big4K := `{"id":"KW-1","model":"` + strings.Repeat("a", maxForm+16) + `"}`
	if w := f.apiPost(t, "/"+testKey+"/api/actions/model", big4K, nil); w.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized action body = %d; want 413", w.Code)
	}
	big16K := `{"repo":"r","base":"` + strings.Repeat("a", maxSetupForm+16) + `"}`
	if w := f.apiPost(t, "/"+testKey+"/api/setup/repo", big16K, nil); w.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized setup body = %d; want 413", w.Code)
	}
	big256K := `{"kind":"orchestrator","content":"` + strings.Repeat("a", maxEditForm+16) + `"}`
	if w := f.apiPost(t, "/"+testKey+"/api/setup/edit", big256K, nil); w.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized edit body = %d; want 413", w.Code)
	}
	// Unknown paths under records/actions/setup.
	for _, p := range []string{"/" + testKey + "/api/records/", "/" + testKey + "/api/records/KW-1/extra", "/" + testKey + "/api/actions/bogus"} {
		if w := f.get(t, p); w.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d; want 404", p, w.Code)
		}
	}
	if w := f.apiPost(t, "/"+testKey+"/api/setup/bogus", "{}", nil); w.Code != http.StatusNotFound {
		t.Errorf("POST setup/bogus = %d; want 404", w.Code)
	}
	// Write encode failure fallback.
	rec := httptest.NewRecorder()
	writeAPIJSON(rec, http.StatusOK, map[string]any{"bad": func() {}})
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("unmarshalable JSON = %d; want 500", rec.Code)
	}
}

func TestAPIBoardArchiveAndUsage(t *testing.T) {
	t.Parallel()
	f := newFixture()
	f.page.Identity = func() IdentityMap {
		return IdentityMap{
			AccountOwners: map[string]string{"acct-a": "alice"},
			RepoAccounts:  map[string]string{"kodalitywasm": "acct-a"},
			RepoFullNames: map[string]string{"kodalitywasm": "org/KodalityWasm"},
		}
	}
	needRec := record("KW-1", store.Approval, "Need \u202eapproval", "plan ready")
	needRec.AskedAt = now.Add(-10 * time.Minute)
	needRec.Plan = "1. Do X"
	needRec.Ticket.URL = "javascript:alert(1)"

	workRec := record("KW-2", store.Queued, "Working item", "running")
	openDraft := record("KW-3", store.Published, "Draft PR", "opened")
	openDraft.PR, openDraft.PRURL = 3, "https://github.com/org/KodalityWasm/pull/3"
	openDraft.PRReview = &store.PRReview{Status: store.ReviewStatusDraft}
	openReady := record("KW-4", store.Published, "Ready PR", "approved")
	openReady.PR, openReady.PRURL = 4, "https://github.com/org/KodalityWasm/pull/4"
	openReady.Updated = now.Add(-2 * time.Hour)
	openReady.PRReview = &store.PRReview{Status: store.ReviewStatusReadyToMerge}

	doneRec := record("KW-5", store.Merged, "Merged item", "merged")
	doneRec.PR, doneRec.PRURL = 5, "https://user:pass@github.com/org/KodalityWasm/pull/5"
	doneRec.AddRun(store.Run{
		TaskID: "KW-5", FinishedAt: now.Add(-time.Hour), Outcome: "ready_for_pr", Rounds: 2,
		Model: task.Model{ID: "gemini-4-pro"}, Usage: task.Usage{Input: 1000, Output: 200, CacheRead: 500},
		ReviewStats: task.ReviewStats{CLIReviews: 1, Minor: 2, Accepted: 2},
	})
	oldDone := record("KW-6", store.Closed, "Old closed", "closed")
	oldDone.Updated = now.AddDate(0, 0, -20)

	f.recs = []store.Record{needRec, workRec, openDraft, openReady, doneRec, oldDone}
	f.snap = queue.Snapshot{
		Pending: []queue.Entry{{TaskID: "KW-2", Since: now.Add(-10 * time.Minute)}},
	}
	f.page.Passes = func() Passes {
		return Passes{Every: time.Minute, Last: now.Add(-30 * time.Second), Took: 3 * time.Second, Untaken: "start worker"}
	}

	// Board endpoint.
	w := f.get(t, "/"+testKey+"/api/board")
	if w.Code != http.StatusOK {
		t.Fatalf("GET /api/board = %d: %s", w.Code, w.Body.String())
	}
	board := decodeJSON[apiBoardResponse](t, w)
	if len(board.Needs) != 1 || len(board.Working) != 1 || len(board.Open) != 2 || len(board.Done) != 1 {
		t.Fatalf("board buckets = needs:%d working:%d open:%d done:%d", len(board.Needs), len(board.Working), len(board.Open), len(board.Done))
	}
	if board.DoneTotal != 2 || board.DoneRecentTotal != 1 || board.Untaken != "start worker" || board.Passes.Untaken != "start worker" {
		t.Errorf("board totals/untaken = %d/%d/%q/%q", board.DoneTotal, board.DoneRecentTotal, board.Untaken, board.Passes.Untaken)
	}
	// When paused, both top-level untaken and passes.untaken clear together.
	f.snap.Paused = true
	pausedBoard := decodeJSON[apiBoardResponse](t, f.get(t, "/"+testKey+"/api/board"))
	if pausedBoard.Untaken != "" || pausedBoard.Passes.Untaken != "" {
		t.Errorf("paused board leaked stale untaken: top=%q passes=%q", pausedBoard.Untaken, pausedBoard.Passes.Untaken)
	}
	f.snap.Paused = false
	// Bidi stripped and javascript: URL removed.
	if strings.Contains(board.Needs[0].Ticket.Title, "\u202e") || board.Needs[0].Ticket.URL != "" {
		t.Errorf("board did not sanitize ticket: %+v", board.Needs[0].Ticket)
	}
	if !board.Needs[0].Actions.Approve || board.Needs[0].AccountOwner != "alice" || board.Needs[0].RepoFullName != "org/KodalityWasm" {
		t.Errorf("board need row metadata = %+v", board.Needs[0])
	}
	// Actionability sort puts ready_to_merge (KW-4) ahead of draft (KW-3).
	if board.Open[0].ID != "KW-4" || board.Open[0].DisplayState != "ready to merge" || board.Open[1].ID != "KW-3" {
		t.Errorf("board open sort = %+v", board.Open)
	}
	// PR URL with userinfo stripped.
	if board.Done[0].PRURL != "" {
		t.Error("board leaked userinfo-pr-url fixture")
	}

	// Archive endpoint.
	aw := f.get(t, "/"+testKey+"/api/archive?window=all&state=merged&q=Merged")
	if aw.Code != http.StatusOK {
		t.Fatalf("GET /api/archive = %d: %s", aw.Code, aw.Body.String())
	}
	arch := decodeJSON[apiArchiveResponse](t, aw)
	if arch.DoneTotal != 2 || arch.Count7d != 1 || arch.Count30d != 2 || arch.MatchingTotal != 1 || len(arch.Rows) != 1 || arch.Rows[0].ID != "KW-5" {
		t.Errorf("archive response = %+v", arch)
	}

	// Usage endpoint.
	uw := f.get(t, "/"+testKey+"/api/usage")
	if uw.Code != http.StatusOK {
		t.Fatalf("GET /api/usage = %d: %s", uw.Code, uw.Body.String())
	}
	u := decodeJSON[apiUsageResponse](t, uw)
	if len(u.Windows) != 2 || u.AllTime.Runs != 1 || u.AllTime.Usage.Tokens != 1200 || !u.AllTime.Usage.HasCacheHit || u.PR.Merged != 1 || u.Records.Done != 2 {
		t.Errorf("usage response = %+v", u)
	}

	// Error propagation when Records() fails.
	f.page.Records = func() ([]store.Record, error) { return nil, errors.New("disk offline") }
	if errArch := decodeJSON[apiArchiveResponse](t, f.get(t, "/"+testKey+"/api/archive")); len(errArch.Problems) == 0 {
		t.Error("archive missing record-read problem")
	}
	if errUsage := decodeJSON[apiUsageResponse](t, f.get(t, "/"+testKey+"/api/usage")); errUsage.Problem == "" {
		t.Error("usage missing record-read problem")
	}
}

func TestAPIRecordUnifiedPayload(t *testing.T) {
	t.Parallel()
	f := newFixture()
	rec := record("KW-10", store.Fixing, "Fix \u202ebug", "fixing")
	rec.PR, rec.PRURL = 10, "https://github.com/org/repo/pull/10"
	rec.Plan = "Fix plan"
	rec.Questions = []string{"Q1?"}
	rec.Discussion = []string{"A1"}
	rec.Runs = []store.Run{{
		TaskID: "KW-10", FinishedAt: now.Add(-30 * time.Minute), Outcome: "ready_for_pr", Rounds: 1,
		Model: task.Model{ID: "gemini-4-argon"}, Usage: task.Usage{Input: 400, Output: 100},
	}}
	step := 2
	f.recs = []store.Record{rec}
	f.snap = queue.Snapshot{Claimed: []queue.Entry{{TaskID: "KW-10", Since: now.Add(-2 * time.Minute), Seen: now}}}
	f.page.Hydration = func(string) (HydrationInfo, error) {
		return HydrationInfo{HasBundle: true, NativeItems: 2, StagedFiles: 1, MCPTools: 2, MCPItems: 1}, nil
	}
	f.page.Progress = func(string) (RunProgress, bool, error) {
		return RunProgress{
			TaskID: "KW-10", Stage: task.StageAgent, Round: 2, MaxRounds: 5,
			StartedAt: now.Add(-2 * time.Minute), UpdatedAt: now.Add(-5 * time.Second),
			MaxDuration: 20 * time.Minute, CheckFixes: 1, MaxCheckFixes: 3, MaxTokens: 50000,
			Usage: task.Usage{Input: 1000, Output: 300}, StepIndex: &step, StepTool: "edit_file",
			StepBreadcrumb: "editing foo.go", ActiveLog: "agent.log", ActiveTail: "line1\u202e",
			RoundChecks:    []LeftCheck{{Name: "go test", OK: true, Took: 2 * time.Second}},
			ReviewFindings: []LeftFinding{{Severity: "major", File: "foo.go", Line: 12, Title: "check err"}},
			Addressing: []task.ProgressItem{{
				Kind: "blocking", Severity: "major", Where: "internal/foo.go:12",
				Summary: "Handle error\u202e", Detail: "line 1\nline 2\u202e",
			}},
			Rounds: []RoundSummary{{N: 1, AgentSeconds: 10, Usage: task.Usage{Input: 500, Output: 100}, Verdict: "check failed", Checks: []LeftCheck{{Name: "test", OK: false, Took: time.Second}}}},
		}, true, nil
	}
	f.page.Left = func(string) (RunLeft, error) {
		return RunLeft{
			TaskID: "KW-10", Mode: "implementing", StartedAt: now.Add(-40 * time.Minute), FinishedAt: now.Add(-30 * time.Minute),
			Outcome: "ready_for_pr", Summary: "Done\u202e",
			Rounds: []RoundSummary{
				{N: 1, Checks: []LeftCheck{{Name: "test", OK: false, Took: time.Second}}, Failed: "test", Tail: "fail log"},
				{N: 2, Checks: []LeftCheck{{Name: "test", OK: true, Took: time.Second}}, Review: &LeftReview{Clean: true, Seconds: 5, Findings: []LeftFinding{{Severity: "minor", File: "a.go", Line: 1, Title: "nit"}}}},
			},
			Patch: "diff --git a/a.go b/a.go\n@@ -1 +1 @@\n-old\n+new\n", PatchAt: "/tmp/change.patch",
		}, nil
	}
	f.page.TaskPasses = func(string) ([]PassLeft, error) {
		return []PassLeft{{Seq: 1, Left: RunLeft{TaskID: "KW-10", FinishedAt: now.Add(-30 * time.Minute), Outcome: "ready_for_pr", Rounds: []RoundSummary{{N: 1}}}}}, nil
	}

	w := f.get(t, "/"+testKey+"/api/records/KW-10")
	if w.Code != http.StatusOK {
		t.Fatalf("GET /api/records/KW-10 = %d: %s", w.Code, w.Body.String())
	}
	resp := decodeJSON[apiRecordResponse](t, w)
	if resp.Row.ID != "KW-10" || len(resp.Row.Runs) < 2 || len(resp.Addressing) != 1 || strings.Contains(resp.Addressing[0].Summary, "\u202e") {
		t.Errorf("record row/addressing = %+v / %+v", resp.Row, resp.Addressing)
	}
	if resp.ActiveBanner == nil || resp.Live == nil || resp.Left == nil || resp.MultiPass == nil || len(resp.PastPasses) != 1 {
		t.Fatalf("missing unified sections: banner=%v live=%v left=%v mp=%v past=%d", resp.ActiveBanner != nil, resp.Live != nil, resp.Left != nil, resp.MultiPass != nil, len(resp.PastPasses))
	}
	if resp.CheckHistory == nil || len(resp.CheckHistory.Earlier) != 1 || resp.ReviewHistory == nil || resp.PatchStats == nil || resp.PatchStats.Files != 1 || len(resp.Left.PatchLines) == 0 {
		t.Errorf("missing history/patch: ch=%+v rh=%+v ps=%+v lines=%d", resp.CheckHistory, resp.ReviewHistory, resp.PatchStats, len(resp.Left.PatchLines))
	}
	if len(resp.Workflow.Stages) != 10 || len(resp.Workflow.Modules) != 4 || len(resp.Workflow.Cycles) != 4 || resp.Workflow.Hydrator.DockModuleID != "triage" {
		t.Errorf("workflow semantic graph = %+v", resp.Workflow)
	}
	if resp.Workflow.Stages[1].ModuleID != "triage" || len(resp.Workflow.Modules[0].StageIDs) != 3 {
		t.Errorf("workflow module links = stages[1]:%+v mod[0]:%+v", resp.Workflow.Stages[1], resp.Workflow.Modules[0])
	}

	// Live planning record, pruned record, archived-fallback record, done-waiting record, and 404/500.
	planRec := record("KW-11", store.Found, "Planning", "triaging")
	prunedRec := record("KW-12", store.Merged, "Pruned", "merged")
	prunedRec.Pruned = true
	prunedRec.Runs = []store.Run{{TaskID: "KW-12", FinishedAt: now.Add(-time.Hour), Outcome: "ready_for_pr"}}
	waitRec := record("KW-13", store.Waiting, "Waiting", "failed")
	waitRec.Runs = []store.Run{{TaskID: "KW-13", FinishedAt: now.Add(-time.Hour), Outcome: "failed"}}
	doneWaitRec := record("KW-14", store.Queued, "Done waiting", "queued")
	doneWaitRec.Task.Issued = now.Add(-10 * time.Minute)
	f.recs = []store.Record{planRec, prunedRec, waitRec, doneWaitRec}
	f.snap = queue.Snapshot{Done: []queue.Entry{{TaskID: "kw-14"}}}
	f.page.PlanProgress = func(id string) (PlanProgress, bool, error) {
		if id == "KW-11" {
			return PlanProgress{RecordID: "KW-11", Stage: "planning", StartedAt: now.Add(-time.Minute), StepIndex: &step, StepTool: "read_file"}, true, nil
		}
		return PlanProgress{}, false, nil
	}
	f.page.Left = func(id string) (RunLeft, error) {
		if id == "KW-14" {
			return RunLeft{StartedAt: now.Add(-5 * time.Minute), FinishedAt: now.Add(-time.Minute), Outcome: "ready_for_pr"}, nil
		}
		return RunLeft{}, errors.New("gone")
	}
	f.page.TaskPasses = func(id string) ([]PassLeft, error) {
		if id == "KW-13" {
			return []PassLeft{{Seq: 1, Left: RunLeft{TaskID: "KW-13", FinishedAt: now.Add(-time.Hour), Outcome: "failed"}}}, nil
		}
		return nil, nil
	}
	if r11 := decodeJSON[apiRecordResponse](t, f.get(t, "/"+testKey+"/api/records/KW-11")); r11.LivePlan == nil || r11.ActiveBanner == nil {
		t.Errorf("KW-11 livePlan = %+v", r11)
	}
	if r12 := decodeJSON[apiRecordResponse](t, f.get(t, "/"+testKey+"/api/records/KW-12")); r12.Problem == "" || r12.MultiPass == nil {
		t.Errorf("KW-12 pruned = %+v", r12)
	}
	if r13 := decodeJSON[apiRecordResponse](t, f.get(t, "/"+testKey+"/api/records/KW-13")); r13.Left == nil || !r13.Left.FromArchive {
		t.Errorf("KW-13 archived fallback = %+v", r13.Left)
	}
	if r14 := decodeJSON[apiRecordResponse](t, f.get(t, "/"+testKey+"/api/records/KW-14")); r14.Left == nil || r14.Left.TaskID != "KW-14" {
		t.Errorf("KW-14 done waiting = %+v", r14.Left)
	}
	// Missing Left error without archive.
	f.page.TaskPasses = nil
	if r13Err := decodeJSON[apiRecordResponse](t, f.get(t, "/"+testKey+"/api/records/KW-13")); !strings.Contains(r13Err.Problem, "gone") {
		t.Errorf("KW-13 missing left problem = %q", r13Err.Problem)
	}
	// Finish-time mismatch after KeepOutputs uses matching archive or reports unavailable.
	f.page.Left = func(string) (RunLeft, error) {
		return RunLeft{TaskID: "KW-13", FinishedAt: now.Add(-2 * time.Hour), Outcome: "ready_for_pr"}, nil
	}
	f.page.TaskPasses = func(string) ([]PassLeft, error) {
		return []PassLeft{{Seq: 2, Left: RunLeft{TaskID: "KW-13", FinishedAt: now.Add(-time.Hour), Outcome: "failed"}}}, nil
	}
	if r13Arch := decodeJSON[apiRecordResponse](t, f.get(t, "/"+testKey+"/api/records/KW-13")); r13Arch.Left == nil || !r13Arch.Left.FromArchive || r13Arch.Left.Outcome != "failed" {
		t.Errorf("KW-13 mismatch archive fallback = %+v", r13Arch.Left)
	}
	f.page.TaskPasses = nil
	if r13Unavail := decodeJSON[apiRecordResponse](t, f.get(t, "/"+testKey+"/api/records/KW-13")); r13Unavail.Left != nil || !strings.Contains(r13Unavail.Problem, "latest attempt") {
		t.Errorf("KW-13 mismatch without archive = left:%+v problem:%q", r13Unavail.Left, r13Unavail.Problem)
	}
	// Stale LiveRun suppressed by archived pass clears row.liveActive/liveText.
	staleStart := now.Add(-15 * time.Minute)
	f.recs = append(f.recs, record("KW-15", store.Queued, "Stale live", "queued"))
	f.page.Progress = func(id string) (RunProgress, bool, error) {
		if id == "KW-15" {
			return RunProgress{TaskID: "KW-15", Stage: task.StageAgent, StartedAt: staleStart, UpdatedAt: now, Round: 1}, true, nil
		}
		return RunProgress{}, false, nil
	}
	f.page.TaskPasses = func(id string) ([]PassLeft, error) {
		if id == "KW-15" {
			return []PassLeft{{Seq: 1, Left: RunLeft{TaskID: "KW-15", StartedAt: staleStart, FinishedAt: now.Add(-10 * time.Minute), Outcome: "ready_for_pr"}}}, nil
		}
		return nil, nil
	}
	if r15 := decodeJSON[apiRecordResponse](t, f.get(t, "/"+testKey+"/api/records/KW-15")); r15.Live != nil || r15.Row.LiveActive || r15.Row.LiveText != "" || r15.Row.Spinning {
		t.Errorf("KW-15 stale live not cleared: live=%v rowActive=%v spinning=%v text=%q", r15.Live != nil, r15.Row.LiveActive, r15.Row.Spinning, r15.Row.LiveText)
	}
	f.page.Progress = nil
	f.page.TaskPasses = nil
	// No finished run and no live progress.
	f.page.PlanProgress = nil
	if r11Empty := decodeJSON[apiRecordResponse](t, f.get(t, "/"+testKey+"/api/records/KW-11")); r11Empty.Problem == "" {
		t.Error("KW-11 no finished run missing problem message")
	}
	// Done waiting when Left fails.
	f.page.Left = nil
	if w14 := f.get(t, "/"+testKey+"/api/records/KW-14"); w14.Code != http.StatusOK {
		t.Errorf("KW-14 nil Left = %d", w14.Code)
	}
	if w13 := f.get(t, "/"+testKey+"/api/records/KW-13"); w13.Code != http.StatusOK {
		t.Errorf("KW-13 nil Left = %d", w13.Code)
	}
	// Invalid ID and 500 record store error.
	if w := f.get(t, "/"+testKey+"/api/records/bad..id"); w.Code != http.StatusNotFound {
		t.Errorf("bad record ID = %d; want 404", w.Code)
	}
	f.page.Records = func() ([]store.Record, error) { return nil, errors.New("boom") }
	if w := f.get(t, "/"+testKey+"/api/records/KW-10"); w.Code != http.StatusInternalServerError {
		t.Errorf("record store error = %d; want 500", w.Code)
	}

	// Test rollupModuleState priority: fail > need > active > done > todo.
	byID := map[string]WorkflowStage{
		"a": {State: StageDone},
		"b": {State: StageActive},
		"c": {State: StageNeed, Tone: "need"},
		"d": {State: StageNeed, Tone: "fail"},
		"e": {State: StageTodo},
	}
	if got := rollupModuleState([]string{"a", "b", "c", "d"}, byID); got != "fail" {
		t.Errorf("rollup fail = %q", got)
	}
	if got := rollupModuleState([]string{"a", "b", "c"}, byID); got != "need" {
		t.Errorf("rollup need = %q", got)
	}
	if got := rollupModuleState([]string{"a", "b"}, byID); got != "active" {
		t.Errorf("rollup active = %q", got)
	}
	if got := rollupModuleState([]string{"a", "e"}, byID); got != "done" {
		t.Errorf("rollup done = %q", got)
	}
	if got := rollupModuleState([]string{"e"}, byID); got != "todo" {
		t.Errorf("rollup todo = %q", got)
	}
}

func TestAPIActionsAllElevenKinds(t *testing.T) {
	t.Parallel()
	f := newFixture()
	for _, kind := range Kinds {
		body := map[string]any{"id": "KW-7", "asked": "2026-10-15T09:00:00Z", "model": "gemini-4-pro"}
		if kind == ActionAdopt {
			body["id"] = "org/repo#12"
		}
		w := f.apiPost(t, "/"+testKey+"/api/actions/"+kind, body, nil)
		if w.Code != http.StatusOK {
			t.Fatalf("POST /api/actions/%s = %d: %s", kind, w.Code, w.Body.String())
		}
		res := decodeJSON[apiResult](t, w)
		if !res.OK || res.Message != "done" {
			t.Errorf("action %s response = %+v", kind, res)
		}
	}
	if len(f.acted) != len(Kinds) {
		t.Fatalf("acted count = %d; want %d", len(f.acted), len(Kinds))
	}
	// Bad record ID, missing asked stamp on approve, and empty/too-long adopt ID.
	if w := f.apiPost(t, "/"+testKey+"/api/actions/retry", map[string]any{"id": "../bad"}, nil); w.Code != http.StatusBadRequest {
		t.Errorf("bad retry ID = %d; want 400", w.Code)
	}
	if w := f.apiPost(t, "/"+testKey+"/api/actions/approve", map[string]any{"id": "KW-7"}, nil); w.Code != http.StatusBadRequest {
		t.Errorf("approve missing asked = %d; want 400", w.Code)
	}
	if w := f.apiPost(t, "/"+testKey+"/api/actions/adopt", map[string]any{"id": "   "}, nil); w.Code != http.StatusBadRequest {
		t.Errorf("empty adopt ID = %d; want 400", w.Code)
	}
	if w := f.apiPost(t, "/"+testKey+"/api/actions/adopt", map[string]any{"id": strings.Repeat("x", maxAdoptIDLen+1)}, nil); w.Code != http.StatusBadRequest {
		t.Errorf("long adopt ID = %d; want 400", w.Code)
	}
	// Conflict when Act refuses.
	f.err = errors.New("already published")
	w := f.apiPost(t, "/"+testKey+"/api/actions/retry", map[string]any{"id": "KW-7"}, nil)
	if w.Code != http.StatusConflict {
		t.Errorf("refused action = %d; want 409", w.Code)
	}
}

func TestAPISetupReadAndWriteParityAndNoSecretEcho(t *testing.T) {
	t.Parallel()
	f := newFixture()
	// Setup == nil returns 404.
	if w := f.get(t, "/"+testKey+"/api/setup"); w.Code != http.StatusNotFound {
		t.Fatalf("GET /api/setup with nil Setup = %d; want 404", w.Code)
	}

	sf := &setupFake{
		state: SetupState{
			Accounts: []GitHubAccountState{{ID: "alice-app", AuthMode: "app", Owner: "alice", Login: "alice", BoundRepos: 1}},
			Defaults: GitHubDefaultsState{ReviewBots: "coderabbitai[bot]", DefaultMaxRounds: 5, DefaultCapLabel: "needs-human"},
			Jira:     JiraState{Site: "https://acme.atlassian.net", Email: "me@acme.com", HasToken: true, Projects: "KW", Discovered: []tickets.JiraProject{{Key: "KW", Name: "Core"}}},
			Teams:    TeamsState{HasWebhook: true},
			Repos:    []RepoState{{Name: "kodalitywasm", FullName: "org/KodalityWasm", Account: "alice-app", AccountOwner: "alice", Tickets: true, Starred: true}},
			Hydrator: HydratorState{
				MaxFileMB: "10",
				MCP: HydratorMCPState{
					Synced: true,
					Servers: []HydratorMCPServer{{
						Name:      "docs",
						ReadTools: []HydratorMCPTool{{ID: "t1", Spec: "docs/search", Server: "docs", Name: "search", ReadOnlyHint: true, Enabled: true}},
					}},
				},
			},
			Schedules: []ScheduleState{{ID: "nightly", Repo: "kodalitywasm", Title: "Nightly", Cadence: "daily", At: "09:00", PR: true}},
			Agy:       AgyState{Settings: "~/.agy/settings.json", Missing: []string{"mcp(*)"}},
			Notify:    true,
			Restart:   true,
		},
		login:  LoginState{AccountID: "alice-app", Status: "waiting", Code: "ABCD-1234", URL: "https://github.com/login/device"},
		listed: []AgyModel{{ID: "gemini-4-pro", Label: "Gemini 4 Pro"}},
		file:   FileView{Kind: "orchestrator", Title: "Orchestrator config", Path: "~/.agy-sdlc/orchestrator.json", Content: `{"ok":true}`},
		checks: []Check{{Status: "ok", Name: "github", Detail: "signed in"}},
		jiraPreview: map[string][2][]tickets.JiraProject{
			"p_test|https://acme.atlassian.net": {{tickets.JiraProject{Key: "NEW", Name: "New Proj"}}, nil},
		},
	}
	f.withSetup(sf, true)
	f.page.Setup.Wait = 2 * time.Minute

	// GET setup, login, models, file.
	st := decodeJSON[apiSetupResponse](t, f.get(t, "/"+testKey+"/api/setup"))
	if len(st.Accounts) != 1 || len(st.Repos) != 1 || !st.Jira.HasToken || !st.Teams.HasWebhook || len(st.Hydrator.MCP.Servers) != 1 || len(st.Schedules) != 1 {
		t.Fatalf("GET /api/setup = %+v", st)
	}
	lg := decodeJSON[apiLoginState](t, f.get(t, "/"+testKey+"/api/setup/login?account=alice-app"))
	if lg.Code != "ABCD-1234" || lg.URL != "https://github.com/login/device" {
		t.Errorf("GET /api/setup/login = %+v", lg)
	}
	if w := f.get(t, "/"+testKey+"/api/setup/models"); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "gemini-4-pro") {
		t.Errorf("GET /api/setup/models = %d: %s", w.Code, w.Body.String())
	}
	if w := f.get(t, "/"+testKey+"/api/setup/file?kind=orchestrator"); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Orchestrator config") {
		t.Errorf("GET /api/setup/file = %d: %s", w.Code, w.Body.String())
	}

	// POST every setup action and ensure secrets are never echoed.
	secretPAT := "github_pat" + "_never_echo_me_1234567890"
	secretJira := "ATATT3" + "x_never_echo_jira_token"
	secretTeams := "https://hooks.example.com/webhook/never-echo-secret"

	calls := []struct {
		path string
		body any
	}{
		{"account/add", map[string]any{"id": "bob-pat", "authMode": "token", "owner": "bob", "token": secretPAT}},
		{"account/edit", map[string]any{"id": "alice-app", "authMode": "app", "owner": "alice", "commitAuthor": "owner"}},
		{"account/login", map[string]any{"account": "alice-app"}},
		{"account/token", map[string]any{"id": "bob-pat", "token": secretPAT}},
		{"account/refresh", map[string]any{"id": "alice-app"}},
		{"accounts/sync-all", map[string]any{}},
		{"account/logout", map[string]any{"id": "bob-pat"}},
		{"account/remove", map[string]any{"id": "bob-pat", "force": true, "deleteSecrets": true}},
		{"defaults", map[string]any{"reviewBots": "coderabbitai[bot]", "maxRounds": "6", "capLabel": "needs-human"}},
		{"repo/account", map[string]any{"repo": "kodalitywasm", "account": "alice-app"}},
		{"jira", map[string]any{"site": "https://acme.atlassian.net", "email": "me@acme.com", "token": secretJira, "cloudId": "not-a-uuid-secret", "projects": []string{"KW"}, "preview": true, "previewId": "p_test", "save": false}},
		{"jira", map[string]any{"site": "https://acme.atlassian.net", "email": "me@acme.com", "token": secretJira, "projects": []string{"KW"}, "save": true}},
		{"jira-on", map[string]any{"on": true}},
		{"teams", map[string]any{"webhookUrl": secretTeams, "save": false}},
		{"teams", map[string]any{"webhookUrl": secretTeams, "save": true}},
		{"teams-on", map[string]any{"on": true}},
		{"tickets", map[string]any{"repo": "kodalitywasm", "on": true}},
		{"coderabbit", map[string]any{"repo": "kodalitywasm", "on": true}},
		{"coderabbit-deep", map[string]any{"repo": "kodalitywasm", "on": true}},
		{"coderabbit-verify", map[string]any{"repo": "kodalitywasm", "on": true}},
		{"star", map[string]any{"repo": "kodalitywasm", "on": true}},
		{"repo", map[string]any{"repo": "kodalitywasm", "account": "alice-app", "base": "main", "model": "gemini-4-pro"}},
		{"infer", map[string]any{"repo": "kodalitywasm"}},
		{"agent-model", map[string]any{"default": "gemini-4-pro", "rules": "bug = gemini-4-pro\r\n"}},
		{"hydrator", map[string]any{"maxFileMb": "20", "maxTotalMb": "80", "maxFiles": "10", "maxTokens": "250000"}},
		{"hydrator/mcp", map[string]any{"tools": []string{"docs/search"}}},
		{"hydrator/mcp/sync", map[string]any{}},
		{"schedule", map[string]any{"id": "nightly", "repo": "kodalitywasm", "title": "Nightly", "prompt": "a\r\nb", "cadence": "daily", "at": "09:00", "pr": true}},
		{"schedule-on", map[string]any{"id": "nightly", "on": true}},
		{"schedule-run", map[string]any{"id": "nightly"}},
		{"schedule-remove", map[string]any{"id": "nightly"}},
		{"edit", map[string]any{"kind": "orchestrator", "content": "{\r\n}\r\n"}},
		{"agy", map[string]any{}},
		{"notify", map[string]any{}},
		{"notify-on", map[string]any{"on": false}},
		{"doctor", map[string]any{}},
		{"restart", map[string]any{}},
		{"stop", map[string]any{}},
	}
	secrets := []struct {
		label string
		val   string
	}{
		{"github-pat", secretPAT},
		{"jira-token", secretJira},
		{"teams-webhook", secretTeams},
		{"invalid-cloud-id", "not-a-uuid-secret"},
	}
	for _, c := range calls {
		w := f.apiPost(t, "/"+testKey+"/api/setup/"+c.path, c.body, nil)
		body := w.Body.String()
		for _, s := range secrets {
			if strings.Contains(body, s.val) {
				t.Errorf("POST /api/setup/%s (status %d) echoed redacted fixture %q", c.path, w.Code, s.label)
			}
		}
		if w.Code != http.StatusOK {
			t.Fatalf("POST /api/setup/%s = %d; want 200", c.path, w.Code)
		}
	}
	// Missing or null 'on' returns 400 on toggle endpoints; explicit false is allowed.
	for _, action := range []string{"jira-on", "teams-on", "notify-on", "tickets", "coderabbit", "schedule-on"} {
		if w := f.apiPost(t, "/"+testKey+"/api/setup/"+action, `{"repo":"kodalitywasm","id":"nightly"}`, nil); w.Code != http.StatusBadRequest {
			t.Errorf("POST setup/%s missing on = %d; want 400", action, w.Code)
		}
		if w := f.apiPost(t, "/"+testKey+"/api/setup/"+action, `{"repo":"kodalitywasm","id":"nightly","on":null}`, nil); w.Code != http.StatusBadRequest {
			t.Errorf("POST setup/%s null on = %d; want 400", action, w.Code)
		}
	}
	// Verify CRLF normalized to LF in edit and schedule.
	if len(sf.edits) != 1 || !strings.HasSuffix(sf.edits[0], "{\n}\n") {
		t.Errorf("edit content = %q", sf.edits)
	}
	if len(sf.schedules) != 1 || sf.schedules[0].Prompt != "a\nb" {
		t.Errorf("schedule prompt = %+v", sf.schedules)
	}

	// Malformed JSON rejected on every setup POST endpoint.
	for _, action := range []string{
		"account/add", "accounts/sync-all", "defaults", "repo/account", "jira", "jira-on",
		"teams", "teams-on", "tickets", "repo", "infer", "agent-model", "hydrator",
		"hydrator/mcp", "hydrator/mcp/sync", "schedule", "edit", "agy", "notify", "doctor", "restart",
	} {
		if w := f.apiPost(t, "/"+testKey+"/api/setup/"+action, `{bad`, nil); w.Code != http.StatusBadRequest {
			t.Errorf("POST setup/%s malformed JSON = %d; want 400", action, w.Code)
		}
	}
	// Error paths (models, file, login, jira, teams, restart/stop, nil callbacks).
	sf.err = errors.New("refused")
	f.page.Setup.File = func(string, string) (FileView, error) { return FileView{}, errors.New("refused") }
	f.page.Setup.Restart = func() (string, error) { return "", errors.New("refused") }
	for _, path := range []string{"models", "file?kind=orchestrator"} {
		if w := f.get(t, "/"+testKey+"/api/setup/"+path); w.Code != http.StatusConflict {
			t.Errorf("GET setup/%s on err = %d; want 409", path, w.Code)
		}
	}
	for _, path := range []string{"account/login", "jira", "teams", "restart", "stop"} {
		if w := f.apiPost(t, "/"+testKey+"/api/setup/"+path, "{}", nil); w.Code != http.StatusConflict {
			t.Errorf("POST setup/%s on err = %d; want 409", path, w.Code)
		}
	}
	sf.err = nil
	// Nil optional callbacks return 404 (or 409 for Repo/Infer/Restart).
	f.page.Setup.AccountsSyncAll = nil
	f.page.Setup.AccountAdd = nil
	f.page.Setup.AccountEdit = nil
	f.page.Setup.AccountToken = nil
	f.page.Setup.AccountLogout = nil
	f.page.Setup.AccountRefresh = nil
	f.page.Setup.AccountRemove = nil
	f.page.Setup.Defaults = nil
	f.page.Setup.RepoAccount = nil
	f.page.Setup.JiraOn = nil
	f.page.Setup.Tickets = nil
	f.page.Setup.Hydrator = nil
	f.page.Setup.HydratorMCP = nil
	f.page.Setup.HydratorMCPSync = nil
	f.page.Setup.Repo = nil
	f.page.Setup.Infer = nil
	f.page.Setup.Restart = nil
	for _, path := range []string{"accounts/sync-all", "account/add", "account/edit", "account/token", "account/logout", "account/refresh", "account/remove", "defaults", "repo/account", "hydrator", "hydrator/mcp", "hydrator/mcp/sync"} {
		if w := f.apiPost(t, "/"+testKey+"/api/setup/"+path, "{}", nil); w.Code != http.StatusNotFound {
			t.Errorf("nil callback %s = %d; want 404", path, w.Code)
		}
	}
	for _, path := range []string{"jira-on", "tickets"} {
		if w := f.apiPost(t, "/"+testKey+"/api/setup/"+path, `{"repo":"kodalitywasm","on":false}`, nil); w.Code != http.StatusNotFound {
			t.Errorf("nil callback %s = %d; want 404", path, w.Code)
		}
	}
	for _, path := range []string{"repo", "infer", "restart"} {
		if w := f.apiPost(t, "/"+testKey+"/api/setup/"+path, "{}", nil); w.Code != http.StatusConflict {
			t.Errorf("nil callback %s = %d; want 409", path, w.Code)
		}
	}
}

func TestAPIEventsSSEStreamAndConcurrency(t *testing.T) {
	t.Parallel()
	f := newFixture()
	// Keep timer intervals longer than the mutation test window so only
	// mutation broadcasts can satisfy the record:KW-1 revision assertion.
	f.page.SSELiveInterval = 10 * time.Second
	f.page.SSEIdleInterval = 10 * time.Second
	sf := &setupFake{}
	f.withSetup(sf, false)

	// HEAD and invalid record param.
	rHead := httptest.NewRequest(http.MethodHead, "http://"+testAddr+"/"+testKey+"/api/events", nil)
	wHead := httptest.NewRecorder()
	f.page.ServeHTTP(wHead, rHead)
	if wHead.Code != http.StatusOK || wHead.Header().Get("Content-Type") != "text/event-stream" {
		t.Fatalf("HEAD /api/events = %d, %q", wHead.Code, wHead.Header().Get("Content-Type"))
	}
	if wBad := f.get(t, "/"+testKey+"/api/events?record=../bad"); wBad.Code != http.StatusBadRequest {
		t.Fatalf("GET /api/events bad record = %d; want 400", wBad.Code)
	}

	// Start real httptest server to exercise streaming SSE + concurrent mutations under -race.
	var mu sync.Mutex
	f.page.Records = func() ([]store.Record, error) {
		mu.Lock()
		defer mu.Unlock()
		return append([]store.Record(nil), f.recs...), nil
	}
	f.page.Queue = func() (queue.Snapshot, error) {
		mu.Lock()
		defer mu.Unlock()
		return f.snap, nil
	}
	f.page.Act = func(_ context.Context, a Action) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		f.acted = append(f.acted, a)
		return "ok", nil
	}
	mu.Lock()
	f.recs = []store.Record{record("KW-1", store.Queued, "Live", "running")}
	f.snap = queue.Snapshot{Claimed: []queue.Entry{{TaskID: "kw-1", Since: now}}}
	mu.Unlock()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.page.ServeHTTP(w, r)
	}))
	defer srv.Close()
	f.page.Addr = srv.Listener.Addr().String()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/"+testKey+"/api/events?record=KW-1", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("SSE status=%d ct=%q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}

	readEvent := func(sc *bufio.Scanner) (string, ssePayload) {
		t.Helper()
		var evName string
		var dataLine string
		for sc.Scan() {
			line := sc.Text()
			if line == "" {
				if evName != "" || dataLine != "" {
					break
				}
				continue
			}
			if v, ok := strings.CutPrefix(line, "event: "); ok {
				evName = v
			} else if v, ok := strings.CutPrefix(line, "data: "); ok {
				dataLine = v
			}
		}
		var pl ssePayload
		if err := json.Unmarshal([]byte(dataLine), &pl); err != nil {
			t.Fatalf("SSE data JSON %q: %v", dataLine, err)
		}
		return evName, pl
	}

	sc := bufio.NewScanner(resp.Body)
	evName, pl := readEvent(sc)
	if evName != "heartbeat" || !pl.Live {
		t.Fatalf("initial SSE event = %q %+v; want heartbeat live=true", evName, pl)
	}

	// Trigger concurrent mutations and require a mutation-bumped record:KW-1 event.
	postErrs := make(chan error, 4)
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			postReq, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/"+testKey+"/api/actions/retry", strings.NewReader(`{"id":"KW-1"}`))
			if err != nil {
				postErrs <- err
				return
			}
			postReq.Header.Set("Content-Type", "application/json")
			postReq.Header.Set("Origin", "http://"+f.page.Addr)
			postReq.Header.Set("Sec-Fetch-Site", "same-origin")
			pr, perr := srv.Client().Do(postReq)
			if perr != nil {
				postErrs <- perr
				return
			}
			_ = pr.Body.Close()
			if pr.StatusCode != http.StatusOK {
				postErrs <- errors.New(pr.Status)
			}
		}()
	}

	sawRecordMutation := false
	for range 8 {
		ev, pld := readEvent(sc)
		if ev == "record:KW-1" && pld.Rev > pl.Rev {
			sawRecordMutation = true
			break
		}
	}
	wg.Wait()
	close(postErrs)
	for perr := range postErrs {
		t.Errorf("mutation POST failed: %v", perr)
	}
	if !sawRecordMutation {
		t.Error("did not receive mutation-generated record:KW-1 SSE event with bumped revision")
	}
	cancel()

	// Exercise coalescing, max subscriber limit, and Close() cleanly.
	b := newSSEBroker()
	var ids []uint64
	for range maxSSESubscribers {
		id, _, _, ok := b.subscribe("")
		if !ok {
			t.Fatal("expected subscribe to succeed before limit")
		}
		ids = append(ids, id)
	}
	if _, _, _, ok := b.subscribe(""); ok {
		t.Fatal("expected subscribe past maxSSESubscribers to fail")
	}
	// Burst notifications past buffer size to verify non-blocking coalescing.
	for range sseSubBufferSize + 10 {
		b.notify("board", "KW-1")
	}
	// Record-filtered subscriber ignores other record's events.
	b.unsubscribe(ids[0])
	_, sub, _, ok := b.subscribe("KW-2")
	if !ok {
		t.Fatal("subscribe KW-2 failed")
	}
	b.notify("record:KW-1", "KW-1")
	select {
	case ev := <-sub.ch:
		t.Errorf("KW-2 subscriber received unrelated event %+v", ev)
	default:
	}

	// Close terminates SSE handlers cleanly.
	p2 := &Page{Key: testKey, Addr: testAddr, Records: f.page.Records, Queue: f.page.Queue, Passes: f.page.Passes, Act: f.page.Act}
	if liveInt, idleInt := p2.sseIntervals(); liveInt != defaultSSELiveInterval || idleInt != defaultSSEIdleInterval {
		t.Errorf("default sseIntervals = %v, %v", liveInt, idleInt)
	}
	p2.SSELiveInterval = 20 * time.Millisecond
	p2.SSEIdleInterval = 20 * time.Millisecond

	// Board-level SSE stream receives idle heartbeat and closes cleanly via p2.Close().
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p2.ServeHTTP(w, r)
	}))
	defer srv2.Close()
	p2.Addr = srv2.Listener.Addr().String()

	// Switch fixture to idle to cover idle timer tick and board isLiveActivity.
	mu.Lock()
	f.recs = nil
	f.snap = queue.Snapshot{}
	mu.Unlock()

	ctx2, cancel2 := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel2()
	req2, err := http.NewRequestWithContext(ctx2, http.MethodGet, srv2.URL+"/"+testKey+"/api/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp2, err := srv2.Client().Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()
	sc2 := bufio.NewScanner(resp2.Body)
	_, _ = readEvent(sc2) // initial heartbeat
	evIdle, plIdle := readEvent(sc2)
	if evIdle != "heartbeat" || plIdle.Live {
		t.Errorf("idle timer tick = %q %+v; want heartbeat live=false", evIdle, plIdle)
	}
	// Switch back to live and wait until the live board tick arrives (bounded by ctx2).
	mu.Lock()
	f.recs = []store.Record{record("KW-1", store.Queued, "Live", "running")}
	f.snap = queue.Snapshot{Claimed: []queue.Entry{{TaskID: "kw-1", Since: now}}}
	mu.Unlock()
	sawBoard := false
	for !sawBoard {
		ev, pld := readEvent(sc2)
		if ev == "board" && pld.Live {
			sawBoard = true
		}
	}
	// Closing p2 must end the open SSE stream with clean EOF (before ctx2 expires).
	p2.Close()
	p2.Close() // idempotent
	for sc2.Scan() {
	}
	if err := sc2.Err(); err != nil {
		t.Errorf("SSE stream after p2.Close ended with error: %v", err)
	}
	_ = resp2.Body.Close()

	// Notify after Close is a no-op and new subscribers get 503.
	p2.notifyMutation("board", "KW-1")
	wClosed := httptest.NewRecorder()
	p2.ServeHTTP(wClosed, httptest.NewRequest(http.MethodGet, "http://"+p2.Addr+"/"+testKey+"/api/events", nil))
	if wClosed.Code != http.StatusServiceUnavailable {
		t.Errorf("closed broker status = %d; want 503", wClosed.Code)
	}
	// Verify empty event name fallback and write failure in writeSSEFrame.
	recFrame := httptest.NewRecorder()
	if !writeSSEFrame(recFrame, http.NewResponseController(recFrame), "\r\n", ssePayload{Rev: 1, Now: now}) || !strings.Contains(recFrame.Body.String(), "event: heartbeat\n") {
		t.Errorf("empty eventName frame = %q", recFrame.Body.String())
	}
	failW := &failingResponseWriter{}
	if writeSSEFrame(failW, http.NewResponseController(failW), "board", ssePayload{Rev: 1, Now: now}) {
		t.Error("writeSSEFrame on failing writer should return false")
	}
	flushErrW := &flushErrorResponseWriter{}
	if writeSSEFrame(flushErrW, http.NewResponseController(flushErrW), "board", ssePayload{Rev: 1, Now: now}) {
		t.Error("writeSSEFrame on flush error should return false")
	}
	// Close the primary fixture page as well.
	f.page.Close()
}

type failingResponseWriter struct{ hdr http.Header }

func (w *failingResponseWriter) Header() http.Header {
	if w.hdr == nil {
		w.hdr = http.Header{}
	}
	return w.hdr
}

func (w *failingResponseWriter) Write([]byte) (int, error) { return 0, errors.New("write failed") }
func (w *failingResponseWriter) WriteHeader(int)           {}

type flushErrorResponseWriter struct{ hdr http.Header }

func (w *flushErrorResponseWriter) Header() http.Header {
	if w.hdr == nil {
		w.hdr = http.Header{}
	}
	return w.hdr
}

func (w *flushErrorResponseWriter) Write(b []byte) (int, error) { return len(b), nil }
func (w *flushErrorResponseWriter) WriteHeader(int)             {}
func (w *flushErrorResponseWriter) FlushError() error           { return errors.New("flush failed") }

func TestAPISetupErrorNoSecretEcho(t *testing.T) {
	t.Parallel()
	// Construct synthetic credential markers at runtime so test source holds no literal credentials.
	ghToken := "ghp_" + strings.Repeat("a", 36)
	jiraSecret := "jira-synth-secret-value-991"
	teamsSecret := "https://hooks.example.test/webhook/synth-secret-992"
	patSecret := "pat-synth-secret-value-993"

	cases := []struct {
		label   string
		path    string
		payload string
		marker  string
		errText string
	}{
		{
			label:   "repo-ghp-pattern",
			path:    "/api/setup/repo",
			payload: `{"repo":"` + ghToken + `"}`,
			marker:  ghToken,
			errText: "no such repository " + ghToken,
		},
		{
			label:   "jira-echoed-token",
			path:    "/api/setup/jira",
			payload: `{"site":"https://acme.atlassian.net","email":"a@b.com","token":"` + jiraSecret + `","save":false}`,
			marker:  jiraSecret,
			errText: "jira 401: rejected token " + jiraSecret,
		},
		{
			label:   "teams-echoed-webhook",
			path:    "/api/setup/teams",
			payload: `{"webhookUrl":"` + teamsSecret + `","save":false}`,
			marker:  teamsSecret,
			errText: "teams post failed for " + teamsSecret,
		},
		{
			label:   "account-token-echoed-pat",
			path:    "/api/setup/account/token",
			payload: `{"id":"work","token":"` + patSecret + `"}`,
			marker:  patSecret,
			errText: "bad token " + patSecret,
		},
		{
			label:   "jira-userinfo-site-stripped",
			path:    "/api/setup/jira",
			payload: `{"site":"https://user:pass-synth-994@acme.atlassian.net","email":"` + ghToken + `","save":false}`,
			marker:  "pass-synth-994",
			errText: "invalid site",
		},
		{
			label:   "jira-malformed-userinfo-site-stripped",
			path:    "/api/setup/jira",
			payload: `{"site":"https://user:pass-synth-995@example.test/%zz","email":"` + ghToken + `","save":false}`,
			marker:  "pass-synth-995",
			errText: "invalid site",
		},
		{
			label:   "account-add-echoed-pat",
			path:    "/api/setup/account/add",
			payload: `{"id":"work","authMode":"token","owner":"me","token":"` + patSecret + `"}`,
			marker:  patSecret,
			errText: "verify failed for " + patSecret,
		},
	}

	for _, tc := range cases {
		t.Run(tc.label, func(t *testing.T) {
			f := newFixture()
			sf := &setupFake{err: errors.New(tc.errText)}
			f.withSetup(sf, false)
			req := httptest.NewRequest(http.MethodPost, "http://"+testAddr+"/"+testKey+tc.path, strings.NewReader(tc.payload))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Origin", "http://"+testAddr)
			req.Header.Set("Sec-Fetch-Site", "same-origin")
			w := httptest.NewRecorder()
			f.page.ServeHTTP(w, req)
			if w.Code != http.StatusConflict {
				t.Fatalf("%s: status = %d; want 409", tc.label, w.Code)
			}
			if strings.Contains(w.Body.String(), tc.marker) || strings.Contains(w.Body.String(), ghToken) {
				t.Fatalf("%s: response leaked credential marker", tc.label)
			}
			if !strings.HasSuffix(tc.label, "userinfo-site-stripped") && !strings.Contains(w.Body.String(), "withheld") {
				t.Errorf("%s: expected withheld notice in error response", tc.label)
			}
		})
	}
}

func TestAPIRecordMissingLeftFinishedAt(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 15, 9, 0, 0, 0, time.UTC)
	rec := record("KW-ZERO", store.Waiting, "Missing finishedAt", "failed")
	rec.Runs = []store.Run{{TaskID: "kw-zero-1", Outcome: "failed", FinishedAt: now.Add(-time.Minute)}}

	// Without matching archive: legacy un-timestamped result.json stays readable (matching agy-orchestrator show).
	f := newFixture()
	f.recs = []store.Record{rec}
	f.page.Left = func(id string) (RunLeft, error) {
		return RunLeft{TaskID: id, Outcome: "failed", Summary: "legacy summary"}, nil
	}
	w := httptest.NewRecorder()
	f.page.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "http://"+testAddr+"/"+testKey+"/api/records/KW-ZERO", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d; want 200", w.Code)
	}
	var resp apiRecordResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.Left == nil || resp.Left.Summary != "legacy summary" {
		t.Errorf("expected legacy Left fallback without archive, got %+v", resp.Left)
	}

	// With matching archive: prefers the timestamped archived pass over un-timestamped result.json.
	f.page.TaskPasses = func(string) ([]PassLeft, error) {
		return []PassLeft{{
			Seq:  1,
			Left: RunLeft{TaskID: "kw-zero-1", Outcome: "failed", Summary: "archived summary", FinishedAt: now.Add(-time.Minute)},
		}}, nil
	}
	w2 := httptest.NewRecorder()
	f.page.ServeHTTP(w2, httptest.NewRequest(http.MethodGet, "http://"+testAddr+"/"+testKey+"/api/records/KW-ZERO", nil))
	var resp2 apiRecordResponse
	if err := json.Unmarshal(w2.Body.Bytes(), &resp2); err != nil {
		t.Fatalf("decode archive fallback: %v", err)
	}
	if resp2.Left == nil || resp2.Left.Summary != "archived summary" {
		t.Errorf("expected archived Left fallback, got left=%+v", resp2.Left)
	}

	// Non-zero mismatched FinishedAt without matching archive reports unavailable.
	f.page.TaskPasses = nil
	f.page.Left = func(id string) (RunLeft, error) {
		return RunLeft{TaskID: id, Outcome: "failed", Summary: "older attempt", FinishedAt: now.Add(-5 * time.Minute)}, nil
	}
	w3 := httptest.NewRecorder()
	f.page.ServeHTTP(w3, httptest.NewRequest(http.MethodGet, "http://"+testAddr+"/"+testKey+"/api/records/KW-ZERO", nil))
	var resp3 apiRecordResponse
	if err := json.Unmarshal(w3.Body.Bytes(), &resp3); err != nil {
		t.Fatalf("decode mismatch: %v", err)
	}
	if resp3.Left != nil || !strings.Contains(resp3.Problem, "latest attempt") {
		t.Errorf("expected unavailable on non-zero mismatch, got left=%+v problem=%q", resp3.Left, resp3.Problem)
	}
}

func TestAPIBoardLivenessCacheAndNotifyBoard(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 15, 9, 0, 0, 0, time.UTC)
	f := newFixture()
	f.recs = []store.Record{record("KW-1", store.Merged, "Done", "")}
	calls := 0
	f.page.Now = func() time.Time { return now }
	f.page.SSELiveInterval = 2 * time.Second
	origRecords := f.page.Records
	f.page.Records = func() ([]store.Record, error) {
		calls++
		return origRecords()
	}

	if f.page.isLiveActivity("") {
		t.Fatal("expected idle board")
	}
	if f.page.isLiveActivity("") {
		t.Fatal("expected cached idle board")
	}
	if calls != 1 {
		t.Fatalf("Records calls = %d; want 1 cached sample", calls)
	}

	// NotifyBoard invalidates cached liveness immediately.
	f.recs = []store.Record{record("KW-1", store.Queued, "Live", "running")}
	f.snap = queue.Snapshot{Claimed: []queue.Entry{{TaskID: "kw-1", Since: now}}}
	f.page.NotifyBoard("KW-1")
	if !f.page.isLiveActivity("") {
		t.Fatal("expected live board after NotifyBoard invalidation")
	}
	if calls != 2 {
		t.Fatalf("Records calls after NotifyBoard = %d; want 2", calls)
	}

	// NotifySetup delivers a setup SSE event to subscribers without altering board records.
	id, sub, _, ok := f.page.broker().subscribe("")
	if !ok {
		t.Fatal("expected SSE subscription")
	}
	defer f.page.broker().unsubscribe(id)
	f.page.NotifySetup()
	select {
	case ev := <-sub.ch:
		if ev.Kind != "setup" {
			t.Fatalf("event kind = %q; want setup", ev.Kind)
		}
	default:
		t.Fatal("expected setup event after NotifySetup")
	}
}
