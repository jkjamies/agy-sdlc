package page

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
)

func writeVerifyFile(t *testing.T, dir, rel string, data []byte) {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestAPIRecordVerificationAndFallbackAndRedaction(t *testing.T) {
	t.Parallel()
	leak := "gh" + "p_" + strings.Repeat("a1B2", 9)

	plan := &uiverify.Plan{
		Summary: "Verify checkout flow " + leak,
		Scenarios: []uiverify.Scenario{
			{
				ID:            "checkout-1",
				Title:         "Complete purchase",
				Kind:          "happy_path",
				Preconditions: []string{"Signed in"},
				Steps:         []string{"Tap Buy"},
				Expected:      []string{"Receipt shown"},
			},
		},
		Notes: []string{"Requires iOS simulator"},
	}
	res := &uiverify.Result{
		Provider:       "maestro",
		Platform:       "ios",
		Phase:          "post_check",
		Status:         uiverify.StatusPassed,
		Summary:        "All criteria passed; token=" + leak,
		ModelID:        "gemini-4",
		ElapsedSeconds: 18.5,
		Warnings:       []string{"slow simulator", "leaked " + leak},
		Criteria: []uiverify.CriterionVerdict{
			{
				ID:            "checkout-1",
				Status:        uiverify.StatusPassed,
				Observed:      "Receipt displayed cleanly",
				Deviation:     "Used seeded cart",
				EvidenceFiles: []string{"screenshots/01-receipt.png", "../outside.png"},
				ExecutedFlow:  "flows/checkout.yaml",
			},
		},
		Artifacts: uiverify.ArtifactManifest{
			Video:      "recording.mp4",
			VideoBytes: 4096,
			Screenshots: []uiverify.ScreenshotMeta{
				{Path: "screenshots/01-receipt.png", Label: "Receipt screen", CapturedBy: "verifier", SizeBytes: 1024},
				{Path: "../escape.png", Label: "Bad path", CapturedBy: "verifier", SizeBytes: 10},
			},
			Flows: []string{"flows/checkout.yaml", "/abs/bad.yaml"},
		},
	}

	// Case 1: Result comes from RunLeft (preferred over disk fallback).
	f := newFixture()
	rec := record("KW-10", store.Published, "Checkout flow", "PR opened")
	rec.VerificationPlan = plan
	rec.Runs = []store.Run{{TaskID: "KW-10", Mode: "implement", Outcome: "done", VerifySeconds: 18.5}}
	f.recs = []store.Record{rec}
	f.page.Left = func(string) (RunLeft, error) {
		return RunLeft{
			TaskID:         "KW-10",
			Outcome:        "ready_for_pr",
			UIVerification: res,
			VerifySeconds:  18.5,
		}, nil
	}

	w := f.get(t, "/"+testKey+"/api/records/KW-10")
	if w.Code != http.StatusOK {
		t.Fatalf("GET record (credential-redaction fixture) = %d", w.Code)
	}
	if strings.Contains(w.Body.String(), leak) {
		t.Fatal("record JSON leaked synthetic GitHub token fixture")
	}
	got := decodeJSON[apiRecordResponse](t, w)
	if got.Verification == nil || got.Verification.Plan == nil || got.Verification.Result == nil {
		t.Fatalf("verification missing: %+v", got.Verification)
	}
	if !strings.Contains(got.Verification.Plan.Summary, "withheld") {
		t.Error("plan.Summary not withheld (credential-redaction fixture)")
	}
	if !strings.Contains(got.Verification.Result.Summary, "withheld") {
		t.Error("result.Summary not withheld (credential-redaction fixture)")
	}
	if len(got.Verification.Result.Warnings) != 2 || !strings.Contains(got.Verification.Result.Warnings[1], "withheld") {
		t.Error("result.Warnings[1] not withheld (credential-redaction fixture)")
	}
	if len(got.Verification.Result.Screenshots) != 1 || got.Verification.Result.Screenshots[0].Path != "screenshots/01-receipt.png" {
		t.Errorf("screenshots = %+v; want 1 valid screenshot", got.Verification.Result.Screenshots)
	}
	if got.Verification.Result.VideoURL != "/"+testKey+"/api/records/KW-10/verify-media/recording.mp4" {
		t.Errorf("videoUrl = %q", got.Verification.Result.VideoURL)
	}
	if len(got.Verification.Result.Flows) != 1 || got.Verification.Result.Flows[0].Path != "flows/checkout.yaml" {
		t.Errorf("flows = %+v; want 1 valid flow", got.Verification.Result.Flows)
	}
	if len(got.Verification.Result.Criteria) != 1 || len(got.Verification.Result.Criteria[0].EvidenceFiles) != 1 {
		t.Errorf("criteria = %+v; want 1 valid evidence file", got.Verification.Result.Criteria)
	}
	if len(got.Row.Runs) != 1 || got.Row.Runs[0].VerifySeconds != 18.5 {
		t.Errorf("runs verifySeconds = %+v", got.Row.Runs)
	}

	// Case 2: Fallback reads verification.json from VerifyDir when RunLeft has no UIVerification.
	verifyDir := t.TempDir()
	rawRes, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	writeVerifyFile(t, verifyDir, "verification.json", rawRes)

	f2 := newFixture()
	rec2 := record("KW-11", store.Published, "Fallback verify", "verify failed")
	rec2.Task = task.Task{ID: ""}
	f2.recs = []store.Record{rec2}
	f2.page.VerifyDir = func(id string) string {
		if id == "KW-11" {
			return verifyDir
		}
		return ""
	}
	w2 := f2.get(t, "/"+testKey+"/api/records/KW-11")
	if w2.Code != http.StatusOK {
		t.Fatalf("GET fallback record = %d", w2.Code)
	}
	got2 := decodeJSON[apiRecordResponse](t, w2)
	if got2.Verification == nil || got2.Verification.Result == nil || got2.Verification.Result.Status != uiverify.StatusPassed {
		t.Fatalf("fallback verification = %+v", got2.Verification)
	}

	// Case 3: Pruned record keeps Plan, skips VerifyDir read.
	f3 := newFixture()
	rec3 := record("KW-12", store.Merged, "Pruned verify", "done")
	rec3.Pruned = true
	rec3.VerificationPlan = plan
	f3.recs = []store.Record{rec3}
	f3.page.VerifyDir = func(string) string { return verifyDir }
	w3 := f3.get(t, "/"+testKey+"/api/records/KW-12")
	got3 := decodeJSON[apiRecordResponse](t, w3)
	if got3.Verification == nil || got3.Verification.Plan == nil || got3.Verification.Result != nil {
		t.Fatalf("pruned verification = %+v; want plan only", got3.Verification)
	}

	// Case 4: Record without Plan or Result omits Verification.
	f4 := newFixture()
	f4.recs = []store.Record{record("KW-13", store.Queued, "No verify", "waiting")}
	w4 := f4.get(t, "/"+testKey+"/api/records/KW-13")
	got4 := decodeJSON[apiRecordResponse](t, w4)
	if got4.Verification != nil {
		t.Fatalf("unexpected verification on plain record: %+v", got4.Verification)
	}

	// Case 5: Long verification text is bounded to 2,000 runes after full-text secretscan.
	longClean := strings.Repeat("é", maxVerifyTextRunes+250)
	if got := scrubVerifyText(longClean); utf8.RuneCountInString(got) != maxVerifyTextRunes {
		t.Errorf("scrubVerifyText(longClean) rune count = %d; want %d", utf8.RuneCountInString(got), maxVerifyTextRunes)
	}
	longWithLeak := strings.Repeat("a", maxVerifyTextRunes+100) + leak
	if got := scrubVerifyText(longWithLeak); !strings.Contains(got, "withheld") || strings.Contains(got, leak) {
		t.Error("scrubVerifyText(longWithLeak) did not withhold trailing synthetic GitHub token fixture")
	}
}

func TestReadVerifyResultJSONEdgeCases(t *testing.T) {
	t.Parallel()
	if got := readVerifyResultJSON(""); got != nil {
		t.Fatalf("empty dir = %+v; want nil", got)
	}
	if got := readVerifyResultJSON(filepath.Join(t.TempDir(), "missing")); got != nil {
		t.Fatalf("missing dir = %+v; want nil", got)
	}

	dir := t.TempDir()
	// Empty file.
	writeVerifyFile(t, dir, "verification.json", nil)
	if got := readVerifyResultJSON(dir); got != nil {
		t.Fatalf("empty file = %+v; want nil", got)
	}
	// Invalid JSON.
	writeVerifyFile(t, dir, "verification.json", []byte("{bad"))
	if got := readVerifyResultJSON(dir); got != nil {
		t.Fatalf("invalid json = %+v; want nil", got)
	}
	// Missing status.
	writeVerifyFile(t, dir, "verification.json", []byte(`{"provider":"maestro"}`))
	if got := readVerifyResultJSON(dir); got != nil {
		t.Fatalf("missing status = %+v; want nil", got)
	}
	// Symlink refused.
	outside := filepath.Join(t.TempDir(), "out.json")
	if err := os.WriteFile(outside, []byte(`{"status":"pass"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "verification.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "verification.json")); err != nil {
		t.Fatal(err)
	}
	if got := readVerifyResultJSON(dir); got != nil {
		t.Fatalf("symlink file = %+v; want nil", got)
	}
	// Unreadable regular file refused cleanly.
	if err := os.Remove(filepath.Join(dir, "verification.json")); err != nil {
		t.Fatal(err)
	}
	writeVerifyFile(t, dir, "verification.json", []byte(`{"status":"passed"}`))
	p := filepath.Join(dir, "verification.json")
	if err := os.Chmod(p, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(p, 0o600) })
	if got := readVerifyResultJSON(dir); got != nil {
		t.Fatalf("unreadable file = %+v; want nil", got)
	}
}

func TestAPIVerifyMediaConfinementMagicAndRange(t *testing.T) {
	t.Parallel()
	verifyDir := t.TempDir()
	pngData := append([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}, []byte("fake-png-payload")...)
	jpgData := append([]byte{0xff, 0xd8, 0xff, 0xe0}, []byte("fake-jpg-payload")...)
	mp4Data := append([]byte{0x00, 0x00, 0x00, 0x18, 'f', 't', 'y', 'p', 'i', 's', 'o', 'm'}, bytes.Repeat([]byte{'a'}, 64)...)
	yamlData := []byte("appId: com.example.app\n---\n- launchApp\n")
	// Multibyte UTF-8 rune ("é" = 0xc3 0xa9) intentionally straddles the 512-byte boundary.
	yamlUTF8Boundary := append(bytes.Repeat([]byte("a"), 511), []byte("é\n- tapOn: ok\n")...)
	yamlLeak := []byte("appId: com.example.app\n# token: " + "gh" + "p_" + strings.Repeat("c3D4", 9) + "\n")

	writeVerifyFile(t, verifyDir, "screenshots/home.png", pngData)
	writeVerifyFile(t, verifyDir, "screenshots/home.jpg", jpgData)
	writeVerifyFile(t, verifyDir, "recording.mp4", mp4Data)
	writeVerifyFile(t, verifyDir, "flows/login.yaml", yamlData)
	writeVerifyFile(t, verifyDir, "flows/utf8-boundary.yaml", yamlUTF8Boundary)
	writeVerifyFile(t, verifyDir, "flows/leak.yaml", yamlLeak)
	writeVerifyFile(t, verifyDir, "screenshots/fake.png", []byte("<html>not png</html>"))
	writeVerifyFile(t, verifyDir, "screenshots/fake.jpg", []byte("not jpg"))
	writeVerifyFile(t, verifyDir, "fake.mp4", []byte("not mp4 header"))
	writeVerifyFile(t, verifyDir, "flows/bin.yml", []byte("bad\x00yaml"))
	writeVerifyFile(t, verifyDir, "screenshots/empty.png", nil)
	writeVerifyFile(t, verifyDir, "evil.html", []byte("<script>alert(1)</script>"))

	outside := filepath.Join(t.TempDir(), "secret.png")
	if err := os.WriteFile(outside, pngData, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(verifyDir, "screenshots", "link.png")); err != nil {
		t.Fatal(err)
	}

	f := newFixture()
	rec := record("KW-20", store.Published, "Media record", "ok")
	rec.Task = task.Task{ID: "task-20"}
	pruned := record("KW-21", store.Merged, "Pruned media", "ok")
	pruned.Pruned = true
	noDir := record("KW-22", store.Published, "No dir", "ok")
	noDir.Task = task.Task{ID: "task-22"}
	missingDir := record("KW-23", store.Published, "Missing dir", "ok")
	missingDir.Task = task.Task{ID: "task-23"}
	f.recs = []store.Record{rec, pruned, noDir, missingDir}

	// VerifyDir nil -> 404.
	if w := f.get(t, "/"+testKey+"/api/records/KW-20/verify-media/recording.mp4"); w.Code != http.StatusNotFound {
		t.Fatalf("nil VerifyDir = %d; want 404", w.Code)
	}

	f.page.VerifyDir = func(id string) string {
		switch id {
		case "task-20":
			return verifyDir
		case "task-23":
			return filepath.Join(verifyDir, "does-not-exist")
		default:
			return ""
		}
	}

	// Valid PNG, JPG, MP4, YAML serve with strict headers.
	for _, tc := range []struct {
		rel  string
		want string
		body []byte
	}{
		{"screenshots/home.png", "image/png", pngData},
		{"screenshots/home.jpg", "image/jpeg", jpgData},
		{"recording.mp4", "video/mp4", mp4Data},
		{"flows/login.yaml", "text/plain; charset=utf-8", yamlData},
		{"flows/utf8-boundary.yaml", "text/plain; charset=utf-8", yamlUTF8Boundary},
	} {
		w := f.get(t, "/"+testKey+"/api/records/KW-20/verify-media/"+tc.rel)
		if w.Code != http.StatusOK {
			t.Fatalf("GET %s = %d: %s", tc.rel, w.Code, w.Body.String())
		}
		if got := w.Header().Get("Content-Type"); got != tc.want {
			t.Errorf("%s Content-Type = %q; want %q", tc.rel, got, tc.want)
		}
		if got := w.Header().Get("Content-Security-Policy"); got != "default-src 'none'" {
			t.Errorf("%s CSP = %q; want default-src 'none'", tc.rel, got)
		}
		if got := w.Header().Get("X-Content-Type-Options"); got != "nosniff" {
			t.Errorf("%s nosniff = %q", tc.rel, got)
		}
		if got := w.Header().Get("Cache-Control"); got != "private, no-store" {
			t.Errorf("%s Cache-Control = %q", tc.rel, got)
		}
		if !bytes.Equal(w.Body.Bytes(), tc.body) {
			t.Errorf("%s body mismatch", tc.rel)
		}
	}

	// HTTP Range request on MP4 returns 206 Partial Content.
	reqRange := httptest.NewRequest(http.MethodGet, "http://"+testAddr+"/"+testKey+"/api/records/KW-20/verify-media/recording.mp4", nil)
	reqRange.Header.Set("Range", "bytes=0-11")
	wRange := httptest.NewRecorder()
	f.page.ServeHTTP(wRange, reqRange)
	if wRange.Code != http.StatusPartialContent || !bytes.Equal(wRange.Body.Bytes(), mp4Data[:12]) {
		t.Fatalf("Range MP4 = %d len=%d; want 206 len=12", wRange.Code, wRange.Body.Len())
	}

	// HEAD request succeeds with empty body; POST rejected with 405.
	reqHead := httptest.NewRequest(http.MethodHead, "http://"+testAddr+"/"+testKey+"/api/records/KW-20/verify-media/recording.mp4", nil)
	wHead := httptest.NewRecorder()
	f.page.ServeHTTP(wHead, reqHead)
	if wHead.Code != http.StatusOK || wHead.Body.Len() != 0 {
		t.Fatalf("HEAD media = %d len=%d", wHead.Code, wHead.Body.Len())
	}
	reqPost := httptest.NewRequest(http.MethodPost, "http://"+testAddr+"/"+testKey+"/api/records/KW-20/verify-media/recording.mp4", nil)
	wPost := httptest.NewRecorder()
	f.page.ServeHTTP(wPost, reqPost)
	if wPost.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST media = %d; want 405", wPost.Code)
	}

	// Rejections: malformed route, bad path, unsupported ext, unknown record, pruned record, empty/missing dir, missing/symlink/empty file, bad magic.
	for _, tc := range []struct {
		path string
		code int
	}{
		{"/" + testKey + "/api/records/KW-20/verify-media/", http.StatusNotFound},
		{"/" + testKey + "/api/records/a/b/verify-media/recording.mp4", http.StatusNotFound},
		{"/" + testKey + "/api/records/KW-20/verify-media/screenshots/%2e%2e/secret.png", http.StatusBadRequest},
		{"/" + testKey + "/api/records/KW-20/verify-media/evil.html", http.StatusNotFound},
		{"/" + testKey + "/api/records/KW-404/verify-media/recording.mp4", http.StatusNotFound},
		{"/" + testKey + "/api/records/KW-21/verify-media/recording.mp4", http.StatusNotFound},
		{"/" + testKey + "/api/records/KW-22/verify-media/recording.mp4", http.StatusNotFound},
		{"/" + testKey + "/api/records/KW-23/verify-media/recording.mp4", http.StatusNotFound},
		{"/" + testKey + "/api/records/KW-20/verify-media/screenshots/missing.png", http.StatusNotFound},
		{"/" + testKey + "/api/records/KW-20/verify-media/screenshots/link.png", http.StatusNotFound},
		{"/" + testKey + "/api/records/KW-20/verify-media/screenshots/empty.png", http.StatusNotFound},
		{"/" + testKey + "/api/records/KW-20/verify-media/screenshots/fake.png", http.StatusForbidden},
		{"/" + testKey + "/api/records/KW-20/verify-media/screenshots/fake.jpg", http.StatusForbidden},
		{"/" + testKey + "/api/records/KW-20/verify-media/fake.mp4", http.StatusForbidden},
		{"/" + testKey + "/api/records/KW-20/verify-media/flows/bin.yml", http.StatusForbidden},
	} {
		if w := f.get(t, tc.path); w.Code != tc.code {
			t.Errorf("GET %s = %d; want %d (%s)", tc.path, w.Code, tc.code, w.Body.String())
		}
	}
	if w := f.get(t, "/"+testKey+"/api/records/KW-20/verify-media/flows/leak.yaml"); w.Code != http.StatusForbidden || strings.Contains(w.Body.String(), "gh"+"p_") {
		t.Errorf("GET flows/leak.yaml (credential-redaction fixture) = %d; want 403 without secret", w.Code)
	}

	if matchesVerifyMediaMagic("bad.txt", []byte("hello")) {
		t.Error("matchesVerifyMediaMagic accepted unsupported extension")
	}
	if got := (&Page{}).verifyDirForRecord(Row{Record: rec}); got != "" {
		t.Errorf("nil VerifyDir returned %q", got)
	}
}

func TestAPISetupVerifierAndRepoVerifyEndpoints(t *testing.T) {
	t.Parallel()
	f := newFixture()
	sf := &setupFake{
		state: SetupState{
			Verifier: VerifierState{
				MCPServer:           "maestro",
				DefaultMCPServer:    "maestro",
				DefaultTools:        []string{"list_devices", "run"},
				UsingDefaultTools:   true,
				RecordVideo:         true,
				DefaultMode:         "gate",
				DefaultMaxVideoMB:   64,
				DefaultMaxShotMB:    10,
				DefaultMaxShots:     32,
				DefaultTimeoutLabel: "15m0s",
			},
			Repos: []RepoState{
				{
					Name: "mobile-app",
					UIVerify: RepoUIVerifyState{
						Enabled:     true,
						Provider:    "maestro",
						Platform:    "ios",
						AppID:       "com.example.mobile",
						RecordVideo: "true",
					},
				},
			},
		},
	}
	f.withSetup(sf, true)

	// BaseSetUp is true when UIVerify is enabled on a repo.
	if !sf.state.Repos[0].BaseSetUp() {
		t.Error("BaseSetUp() = false when UIVerify.Enabled is true")
	}

	// GET /api/setup exposes verifier and repo uiVerify state.
	wSetup := f.get(t, "/"+testKey+"/api/setup")
	if wSetup.Code != http.StatusOK {
		t.Fatalf("GET /api/setup = %d", wSetup.Code)
	}
	setupResp := decodeJSON[apiSetupResponse](t, wSetup)
	if setupResp.Verifier.MCPServer != "maestro" || len(setupResp.Verifier.DefaultTools) != 2 {
		t.Fatalf("setup verifier = %+v", setupResp.Verifier)
	}
	if len(setupResp.Repos) != 1 || !setupResp.Repos[0].UIVerify.Enabled || setupResp.Repos[0].UIVerify.AppID != "com.example.mobile" {
		t.Fatalf("setup repo uiVerify = %+v", setupResp.Repos)
	}

	// When callbacks are nil, endpoints return 404.
	if w := f.apiPost(t, "/"+testKey+"/api/setup/verifier", map[string]any{"mcpServer": "maestro"}, nil); w.Code != http.StatusNotFound {
		t.Fatalf("nil Verifier callback = %d; want 404", w.Code)
	}
	if w := f.apiPost(t, "/"+testKey+"/api/setup/repo/verify", map[string]any{"repo": "mobile-app"}, nil); w.Code != http.StatusNotFound {
		t.Fatalf("nil RepoVerify callback = %d; want 404", w.Code)
	}

	var gotVerifier VerifierForm
	var gotRepoVerify RepoUIVerifyForm
	var callbackErr error
	f.page.Setup.Verifier = func(vf VerifierForm) (string, error) {
		gotVerifier = vf
		if callbackErr != nil {
			return "", callbackErr
		}
		return "Saved verifier settings.", nil
	}
	f.page.Setup.RepoVerify = func(rf RepoUIVerifyForm) (string, error) {
		gotRepoVerify = rf
		if callbackErr != nil {
			return "", callbackErr
		}
		return "Saved UI verification settings.", nil
	}

	// Bad JSON returns 400.
	if w := f.apiPost(t, "/"+testKey+"/api/setup/verifier", "{", nil); w.Code != http.StatusBadRequest {
		t.Fatalf("bad verifier json = %d; want 400", w.Code)
	}
	if w := f.apiPost(t, "/"+testKey+"/api/setup/repo/verify", "{", nil); w.Code != http.StatusBadRequest {
		t.Fatalf("bad repo verify json = %d; want 400", w.Code)
	}

	// Valid POSTs forward all fields.
	wV := f.apiPost(t, "/"+testKey+"/api/setup/verifier", map[string]any{
		"mcpServer":       "maestro-ci",
		"allowedTools":    "run\ntake_screenshot",
		"defaultTools":    false,
		"recordVideo":     true,
		"defaultMode":     "advisory",
		"maxVideoMb":      "48",
		"maxScreenshotMb": "8",
		"maxScreenshots":  "20",
		"defaultTimeout":  "10m",
	}, nil)
	if wV.Code != http.StatusOK {
		t.Fatalf("POST verifier = %d: %s", wV.Code, wV.Body.String())
	}
	if gotVerifier.MCPServer != "maestro-ci" || gotVerifier.DefaultMode != "advisory" || gotVerifier.MaxVideoMB != "48" || !gotVerifier.RecordVideo {
		t.Fatalf("gotVerifier = %+v", gotVerifier)
	}

	wRV := f.apiPost(t, "/"+testKey+"/api/setup/repo/verify", map[string]any{
		"repo":             "mobile-app",
		"provider":         "maestro",
		"platform":         "ios",
		"mode":             "gate",
		"appId":            "com.example.mobile",
		"device":           "iPhone 16",
		"recordVideo":      "true",
		"strictDeviations": true,
		"maxVerifyFixes":   "1",
		"timeout":          "12m",
		"model":            "gemini-4",
	}, nil)
	if wRV.Code != http.StatusOK {
		t.Fatalf("POST repo/verify = %d: %s", wRV.Code, wRV.Body.String())
	}
	if gotRepoVerify.Repo != "mobile-app" || gotRepoVerify.AppID != "com.example.mobile" || !gotRepoVerify.StrictDeviations || gotRepoVerify.Model != "gemini-4" {
		t.Fatalf("gotRepoVerify = %+v", gotRepoVerify)
	}

	// AgentModel POST forwards verify model.
	wM := f.apiPost(t, "/"+testKey+"/api/setup/agent-model", map[string]any{
		"default":  "gemini-4",
		"hydrator": "gemini-4-h",
		"verify":   "gemini-4-v",
	}, nil)
	if wM.Code != http.StatusOK || len(sf.agents) != 1 || sf.agents[0].Verify != "gemini-4-v" {
		t.Fatalf("POST agent-model = %d agents=%+v", wM.Code, sf.agents)
	}

	// Callback error surfaces as 409 Conflict via finishAPISetup.
	callbackErr = errors.New("invalid setting")
	if w := f.apiPost(t, "/"+testKey+"/api/setup/verifier", map[string]any{"mcpServer": "bad"}, nil); w.Code != http.StatusConflict {
		t.Fatalf("verifier error = %d; want 409", w.Code)
	}
	if w := f.apiPost(t, "/"+testKey+"/api/setup/repo/verify", map[string]any{"repo": "mobile-app"}, nil); w.Code != http.StatusConflict {
		t.Fatalf("repo/verify error = %d; want 409", w.Code)
	}
}
