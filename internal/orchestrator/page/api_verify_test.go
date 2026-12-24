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
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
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

	// AgentModel POST forwards route, triage, and verify models.
	wM := f.apiPost(t, "/"+testKey+"/api/setup/agent-model", map[string]any{
		"default":  "gemini-4",
		"route":    "gemini-helium-high",
		"triage":   "gemini-4-neon-medium",
		"hydrator": "gemini-4-h",
		"verify":   "gemini-4-v",
	}, nil)
	if wM.Code != http.StatusOK || len(sf.agents) != 1 || sf.agents[0].Route != "gemini-helium-high" || sf.agents[0].Triage != "gemini-4-neon-medium" || sf.agents[0].Verify != "gemini-4-v" {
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

func TestAPIRecordReproConfinedMediaActionsAndVerifierPod(t *testing.T) {
	t.Parallel()
	leak := "gh" + "p_" + strings.Repeat("a1B2", 9)

	reproDir := t.TempDir()
	pngBytes := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 0}
	mp4Bytes := []byte{0, 0, 0, 20, 'f', 't', 'y', 'p', 'i', 's', 'o', 'm'}
	yamlBytes := []byte("appId: com.acme.app\n---\n- launchApp\n")
	writeVerifyFile(t, reproDir, "bug.png", pngBytes)
	writeVerifyFile(t, reproDir, "repro.mp4", mp4Bytes)
	writeVerifyFile(t, reproDir, "repro.yaml", yamlBytes)
	writeVerifyFile(t, reproDir, "fake.png", []byte("not-a-png"))
	rawRepro, err := json.Marshal(uiverify.ReproResult{
		Status:         uiverify.ReproStatusNotReproduced,
		BaseSHA:        "0123456789abcdef1234",
		Summary:        "Could not reproduce; token=" + leak,
		Observed:       "Login succeeded normally",
		StepsTried:     []string{"Open Login", "Tap Sign In"},
		FlowPath:       "repro.yaml",
		ElapsedSeconds: 14.2,
		Artifacts: uiverify.ArtifactManifest{
			Video:      "repro.mp4",
			VideoBytes: int64(len(mp4Bytes)),
			Screenshots: []uiverify.ScreenshotMeta{
				{Path: "bug.png", Label: "After tap", CapturedBy: "harness", SizeBytes: int64(len(pngBytes))},
				{Path: "../escape.png", Label: "Bad"},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	writeVerifyFile(t, reproDir, "repro.json", rawRepro)

	f := newFixture()
	rec := record("BUG-7", store.Waiting, "Login freezes", "bug not reproduced on base_branch")
	rec.Repro = &store.ReproState{
		Needed:      true,
		Status:      uiverify.ReproStatusNotReproduced,
		BaseSHA:     "0123456789abcdef1234",
		Summary:     "Could not reproduce; token=" + leak,
		Observed:    "Login succeeded normally",
		StepsTried:  []string{"Open Login", "Tap Sign In"},
		Screenshots: []string{"bug.png"},
		Video:       "repro.mp4",
		FlowPath:    "repro.yaml",
		Attempts:    1,
	}
	rec.Runs = []store.Run{{TaskID: "BUG-7-repro", Stage: store.StageRepro, Outcome: "needs_human", ReproSeconds: 14.2}}
	rec.Total.ReproSeconds = 14.2
	f.recs = []store.Record{rec}
	f.page.ReproDir = func(taskID string) string {
		if taskID == "BUG-7-repro" {
			return reproDir
		}
		return ""
	}

	// 1. GET record exposes scrubbed Repro, Verifier pod, reproSeconds, and retryRepro/skipRepro actions.
	w := f.get(t, "/"+testKey+"/api/records/BUG-7")
	if w.Code != http.StatusOK {
		t.Fatalf("GET record = %d: %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), leak) {
		t.Fatalf("record JSON leaked secret")
	}
	got := decodeJSON[apiRecordResponse](t, w)
	if got.Repro == nil || got.Repro.Status != uiverify.ReproStatusNotReproduced || got.Repro.Attempts != 1 {
		t.Fatalf("repro = %+v", got.Repro)
	}
	if !strings.Contains(got.Repro.Summary, "withheld") {
		t.Errorf("repro summary not scrubbed: %q", got.Repro.Summary)
	}
	if got.Repro.VideoURL != "/"+testKey+"/api/records/BUG-7/repro-media/repro.mp4" || got.Repro.FlowURL != "/"+testKey+"/api/records/BUG-7/repro-media/repro.yaml" {
		t.Errorf("repro media URLs = %+v", got.Repro)
	}
	if len(got.Repro.Screenshots) != 1 || got.Repro.Screenshots[0].Path != "bug.png" {
		t.Errorf("repro screenshots = %+v", got.Repro.Screenshots)
	}
	if !got.Row.Actions.RetryRepro || !got.Row.Actions.SkipRepro {
		t.Errorf("expected retryRepro & skipRepro true, got %+v", got.Row.Actions)
	}
	if got.Row.Total.ReproSeconds != 14.2 || got.Row.Runs[0].ReproSeconds != 14.2 {
		t.Errorf("reproSeconds = %v / %v", got.Row.Total.ReproSeconds, got.Row.Runs[0].ReproSeconds)
	}
	if got.Workflow.Verifier == nil || got.Workflow.Verifier.Repro.State != string(StageNeed) {
		t.Fatalf("workflow.verifier = %+v", got.Workflow.Verifier)
	}

	// 2. Confined /repro-media/ streams PNG/MP4/YAML with CSP/nosniff/Range and blocks traversal/bad magic/POST.
	for _, tc := range []struct {
		rel      string
		wantType string
	}{
		{"bug.png", "image/png"},
		{"repro.mp4", "video/mp4"},
		{"repro.yaml", "text/plain; charset=utf-8"},
	} {
		wm := f.get(t, "/"+testKey+"/api/records/BUG-7/repro-media/"+tc.rel)
		if wm.Code != http.StatusOK || wm.Header().Get("Content-Type") != tc.wantType {
			t.Fatalf("GET repro-media/%s = %d ct=%q", tc.rel, wm.Code, wm.Header().Get("Content-Type"))
		}
		if wm.Header().Get("Content-Security-Policy") != "default-src 'none'" || wm.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("repro-media/%s headers = %v", tc.rel, wm.Header())
		}
	}
	if wb := f.get(t, "/"+testKey+"/api/records/BUG-7/repro-media/fake.png"); wb.Code != http.StatusForbidden {
		t.Errorf("bad magic repro-media = %d; want 403", wb.Code)
	}
	if wb := f.get(t, "/"+testKey+"/api/records/BUG-7/repro-media/..%2Fescape.png"); wb.Code != http.StatusBadRequest {
		t.Errorf("traversal repro-media = %d; want 400", wb.Code)
	}
	if wb := f.get(t, "/"+testKey+"/api/records/BUG-7/repro-media/"); wb.Code != http.StatusNotFound {
		t.Errorf("empty relPath repro-media = %d; want 404", wb.Code)
	}
	if wm := f.apiPost(t, "/"+testKey+"/api/records/BUG-7/repro-media/bug.png", map[string]any{}, nil); wm.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST repro-media = %d; want 405", wm.Code)
	}
	// Nil ReproDir returns 404.
	fNil := newFixture()
	fNil.recs = []store.Record{rec}
	if wn := fNil.get(t, "/"+testKey+"/api/records/BUG-7/repro-media/bug.png"); wn.Code != http.StatusNotFound {
		t.Errorf("nil ReproDir = %d; want 404", wn.Code)
	}

	// 3. POST retry-repro and skip-repro actions dispatch through Page.Act.
	for _, kind := range []string{ActionRetryRepro, ActionSkipRepro} {
		wa := f.apiPost(t, "/"+testKey+"/api/actions/"+kind, map[string]any{"id": "BUG-7"}, nil)
		if wa.Code != http.StatusOK {
			t.Fatalf("POST action %s = %d: %s", kind, wa.Code, wa.Body.String())
		}
	}

	// 4. Reproducing live state, DisplayStateClass, overlayLiveRun, and WorkflowVerifier states.
	reproRec := record("BUG-8", store.Reproducing, "Freeze on tap", "reproducing bug on main")
	reproRec.Task = task.Task{ID: "BUG-8-repro", Kind: task.KindRepro, Issued: now, Budget: task.Budget{Model: "gemini-4-neon-high"}}
	reproRec.Repro = &store.ReproState{Needed: true}
	f2 := newFixture()
	f2.recs = []store.Record{reproRec}
	f2.page.Progress = func(id string) (RunProgress, bool, error) {
		return RunProgress{TaskID: id, Stage: string(task.StageRepro), Round: 1, Usage: task.Usage{Input: 100, Output: 20}}, true, nil
	}
	board := f2.page.collectBoard()
	if len(board.Working) != 1 || board.Working[0].DisplayState() != "reproducing" || board.Working[0].DisplayStateClass() != "reproducing" {
		t.Fatalf("board.Working = %+v", board.Working)
	}
	wReproRec := f2.get(t, "/"+testKey+"/api/records/BUG-8")
	if wReproRec.Code != http.StatusOK {
		t.Fatalf("GET BUG-8 = %d: %s", wReproRec.Code, wReproRec.Body.String())
	}
	gotReproRec := decodeJSON[apiRecordResponse](t, wReproRec)
	if len(gotReproRec.Row.Runs) != 1 || gotReproRec.Row.Runs[0].Stage != store.StageRepro {
		t.Errorf("live repro overlaid runs = %+v", gotReproRec.Row.Runs)
	}
	if !strings.Contains(wReproRec.Body.String(), `"stepsTried":[]`) || !strings.Contains(wReproRec.Body.String(), `"screenshots":[]`) {
		t.Errorf("pending repro JSON must encode empty arrays, got %s", wReproRec.Body.String())
	}
	if !board.Working[0].Can(ActionSkipRepro) || board.Working[0].Can(ActionRetryRepro) {
		t.Errorf("reproducing actions: skip=%v retry=%v", board.Working[0].Can(ActionSkipRepro), board.Working[0].Can(ActionRetryRepro))
	}
	if (Row{Record: record("BUG-NO-REPRO", store.Reproducing, "Missing repro state", "running")}).Can(ActionSkipRepro) {
		t.Error("Can(ActionSkipRepro) = true when Repro == nil; want false")
	}
	wfRepro := BuildWorkflow(board.Working[0], nil)
	if wfRepro.Verifier == nil || wfRepro.Verifier.Repro.State != StageActive || stageByID(t, wfRepro, "plan").Caption != "waiting repro" {
		t.Fatalf("wfRepro = %+v", wfRepro.Verifier)
	}
	// Live StageVerify and failed/passed/deviation/unverifiable verifier states.
	verifyRec := record("BUG-9", store.Queued, "Verify live", "running")
	verifyRec.Task = task.Task{ID: "BUG-9", Kind: task.KindNew}
	verifyRec.Repro = &store.ReproState{Needed: true, Status: uiverify.ReproStatusReproduced}
	verifyRow := Row{Record: verifyRec, LiveRun: &RunProgress{TaskID: "BUG-9", Stage: string(task.StageVerify), Round: 1}}
	wfLiveV := BuildWorkflow(verifyRow, nil)
	if wfLiveV.Verifier == nil || wfLiveV.Verifier.Repro.State != StageDone || wfLiveV.Verifier.Verify.State != StageActive {
		t.Fatalf("wfLiveV = %+v", wfLiveV.Verifier)
	}
	for _, st := range []string{uiverify.StatusPassed, uiverify.StatusPassedWithDeviation, uiverify.StatusFailed, uiverify.StatusUnverifiable} {
		wf := BuildWorkflow(Row{Record: record("BUG-10", store.Published, "Done", "ok")}, &RunLeft{
			UIVerification: &uiverify.Result{Status: st},
		})
		if wf.Verifier == nil || wf.Verifier.Verify.Caption == "" {
			t.Errorf("BuildWorkflow(verify=%s) = %+v", st, wf.Verifier)
		}
	}
	// readReproResultJSON edge cases + nil toAPIWorkflowVerifier.
	if readReproResultJSON("") != nil || readReproResultJSON(filepath.Join(t.TempDir(), "missing")) != nil {
		t.Error("expected nil readReproResultJSON on empty/missing")
	}
	badDir := t.TempDir()
	writeVerifyFile(t, badDir, "repro.json", []byte("{bad"))
	if readReproResultJSON(badDir) != nil {
		t.Error("expected nil readReproResultJSON on invalid json")
	}
	writeVerifyFile(t, badDir, "repro.json", []byte(`{"base_sha":"abc"}`))
	if readReproResultJSON(badDir) != nil {
		t.Error("expected nil readReproResultJSON on empty status")
	}
	if toAPIWorkflowVerifier(nil) != nil {
		t.Error("expected nil toAPIWorkflowVerifier(nil)")
	}
}

func TestReproViewAndVerifierPodBranches(t *testing.T) {
	f := newFixture()
	if got := f.page.reproDirForRecord(Row{Record: store.Record{ID: "BUG-1"}}); got != "" {
		t.Errorf("reproDirForRecord(nil ReproDir) = %q; want empty", got)
	}
	f.page.ReproDir = func(taskID string) string { return filepath.Join("/tmp", taskID) }
	if got := f.page.reproDirForRecord(Row{}); got != "" {
		t.Errorf("reproDirForRecord(empty ID) = %q; want empty", got)
	}

	// buildAPIRepro prefers left.Repro, filters invalid screenshot paths, and falls back to left.ReproSeconds / row.Total.ReproSeconds.
	leftRepro := &RunLeft{
		ReproSeconds: 7.5,
		Repro: &uiverify.ReproResult{
			Status:     uiverify.ReproStatusReproduced,
			BaseSHA:    "1234567890",
			Summary:    "Reproduced crash",
			Observed:   "Blank screen",
			StepsTried: []string{"Launch", "Tap save"},
			FlowPath:   "repro.yaml",
			Artifacts: uiverify.ArtifactManifest{
				Video:      "repro.mp4",
				VideoBytes: 2048,
				Screenshots: []uiverify.ScreenshotMeta{
					{Path: "../escape.png", Label: "bad"},
					{Path: "screenshots/01.png", Label: "Crash", CapturedBy: "verifier", SizeBytes: 512},
				},
			},
		},
	}
	rowWithLeft := Row{Record: record("BUG-11", store.Triaged, "Crash", "ok")}
	v := f.page.buildAPIRepro(rowWithLeft, leftRepro)
	if v == nil || v.Status != uiverify.ReproStatusReproduced || v.VideoBytes != 2048 || v.ReproSeconds != 7.5 || len(v.Screenshots) != 1 || v.Screenshots[0].Path != "screenshots/01.png" || v.FlowURL == "" {
		t.Fatalf("buildAPIRepro(left.Repro) = %+v", v)
	}
	// Pruned record hides media URLs and falls back to row.Total.ReproSeconds.
	prunedRec := record("BUG-12", store.Merged, "Pruned crash", "merged")
	prunedRec.Pruned = true
	prunedRec.Total.ReproSeconds = 11.2
	prunedRec.Repro = &store.ReproState{
		Needed:      true,
		Status:      uiverify.ReproStatusReproduced,
		Video:       "repro.mp4",
		FlowPath:    "repro.yaml",
		Screenshots: []string{"01.png"},
	}
	vp := f.page.buildAPIRepro(Row{Record: prunedRec}, nil)
	if vp == nil || vp.VideoURL != "" || vp.FlowURL != "" || len(vp.Screenshots) != 0 || vp.ReproSeconds != 11.2 {
		t.Fatalf("buildAPIRepro(pruned) = %+v", vp)
	}

	// Cover all remaining deriveVerifierRepro / deriveVerifierVerify branches.
	schedRec := record("SCHED-1", store.Queued, "Nightly", "running")
	schedRec.Ticket.Source = "schedule"
	if wf := BuildWorkflow(Row{Record: schedRec}, nil); wf.Verifier == nil || wf.Verifier.Repro.Caption != "schedule" {
		t.Errorf("schedule verifier = %+v", wf.Verifier)
	}
	adoptRec := record("ADOPT-1", store.Published, "Adopted PR", "open")
	adoptRec.Ticket.Source = task.SourceGitHubPR
	adoptRec.History = nil
	adoptRec.PR = 42
	if wf := BuildWorkflow(Row{Record: adoptRec}, nil); wf.Verifier == nil || wf.Verifier.Repro.Caption != "adopted PR" {
		t.Errorf("adopted verifier = %+v", wf.Verifier)
	}
	// Reproducing without LiveRun hits fallback "reproducing" caption and active summary.
	reproNoLive := record("BUG-13", store.Reproducing, "No live", "waiting")
	if wf := BuildWorkflow(Row{Record: reproNoLive}, nil); wf.Verifier == nil || wf.Verifier.Repro.Caption != "reproducing" {
		t.Errorf("reproducing no live = %+v", wf.Verifier)
	}
	// buildAPIRepro reading repro.json from ReproDir directly when row.Repro and left are nil.
	diskDir := t.TempDir()
	writeVerifyFile(t, diskDir, "repro.json", []byte(`{"status":"reproduced","base_sha":"deadbeef","summary":"Disk repro","steps_tried":["Step 1"],"elapsed_seconds":4.2,"flow_path":"repro.yaml","artifacts":{"video":"repro.mp4","video_bytes":100}}`))
	fDisk := newFixture()
	fDisk.page.ReproDir = func(string) string { return diskDir }
	vd := fDisk.page.buildAPIRepro(Row{Record: record("BUG-19", store.Triaged, "Disk", "ok")}, nil)
	if vd == nil || vd.Summary != "Disk repro" || vd.ReproSeconds != 4.2 || vd.VideoURL == "" || vd.FlowURL == "" {
		t.Fatalf("buildAPIRepro(disk fallback) = %+v", vd)
	}
	if fDisk.page.reproMediaURL("BUG-19", "../escape.png") != "" {
		t.Error("expected empty reproMediaURL for invalid path")
	}
	// Reproducing with empty Task.ID resolves to "<id>-repro" and checks snap.Done while paused.
	reproPaused := record("BUG-20", store.Reproducing, "Paused repro", "waiting")
	reproPaused.Task.ID = ""
	fPaused := newFixture()
	fPaused.recs = []store.Record{reproPaused}
	fPaused.snap.Paused = true
	fPaused.snap.Done = []queue.Entry{{TaskID: "bug-20-repro"}}
	bp := fPaused.page.collectBoard()
	if len(bp.Working) != 1 || !bp.Working[0].Done || bp.Working[0].DoneTaskID != "BUG-20-repro" || bp.Working[0].Spinning {
		t.Errorf("paused repro working = %+v", bp.Working)
	}
	// Skipped, Unverifiable, Needed-pending, and Found ("if bugfix").
	for _, tc := range []struct {
		name string
		rec  store.Record
		want string
	}{
		{"skipped", func() store.Record {
			r := record("BUG-14", store.Triaged, "Skip", "ok")
			r.Repro = &store.ReproState{Needed: true, Skipped: true}
			return r
		}(), "skipped"},
		{"unverifiable", func() store.Record {
			r := record("BUG-15", store.Waiting, "Unv", "unverifiable")
			r.Repro = &store.ReproState{Needed: true, Status: uiverify.ReproStatusUnverifiable}
			return r
		}(), "unverifiable"},
		{"pending", func() store.Record {
			r := record("BUG-16", store.Triaged, "Pending", "ok")
			r.Repro = &store.ReproState{Needed: true}
			return r
		}(), "pending"},
		{"found", record("BUG-17", store.Found, "New", "new"), "if bugfix"},
	} {
		wf := BuildWorkflow(Row{Record: tc.rec}, nil)
		if wf.Verifier == nil || wf.Verifier.Repro.Caption != tc.want {
			t.Errorf("%s: got repro caption %q, want %q", tc.name, wf.Verifier.Repro.Caption, tc.want)
		}
		if tc.name == "found" {
			if wf.Verifier.Repro.Kind != KindLLM || wf.Verifier.Verify.Kind != KindLLM {
				t.Errorf("found verifier todo kinds = (%q, %q), want both KindLLM", wf.Verifier.Repro.Kind, wf.Verifier.Verify.Kind)
			}
		}
	}
	// VerificationPlan planned vs pruned.
	planRec := record("BUG-18", store.Approval, "Planned", "approval")
	planRec.VerificationPlan = &uiverify.Plan{Summary: "Check flow"}
	if wf := BuildWorkflow(Row{Record: planRec}, nil); wf.Verifier == nil || wf.Verifier.Verify.Caption != "planned" {
		t.Errorf("planned verify = %+v", wf.Verifier)
	}
	planRec.Pruned = true
	if wf := BuildWorkflow(Row{Record: planRec}, nil); wf.Verifier == nil || wf.Verifier.Verify.Caption != "pruned" {
		t.Errorf("pruned verify = %+v", wf.Verifier)
	}
	if s := workflowSummary(nil, WorkflowHydrator{}, &WorkflowVerifier{Repro: WorkflowStage{State: StageActive, StateLabel: "running"}}, nil); s != "Verifier Repro (running)" {
		t.Errorf("workflowSummary(repro active) = %q", s)
	}
	if s := workflowSummary(nil, WorkflowHydrator{}, &WorkflowVerifier{Verify: WorkflowStage{State: StageNeed, StateLabel: "failed"}}, nil); s != "Verifier Verify (failed)" {
		t.Errorf("workflowSummary(verify need) = %q", s)
	}
}

func TestAPIPlaywrightMediaAndSetupActions(t *testing.T) {
	t.Parallel()
	verifyDir := t.TempDir()
	validFlow := `{"url":"/checkout","steps":[{"action":"expect_visible","locator":{"role":"heading","name":"Cart"}}]}`
	invalidFlow := `{"url":"/checkout","steps":[{"action":"eval"}]}`
	validDiag := `{"target_url":"http://127.0.0.1:3000","console_errors":[],"page_errors":[],"failed_requests":[],"blocked_requests":[]}`
	leakTok := "gh" + "p_" + strings.Repeat("x1Y2", 9)
	leakedDiag := `{"console_errors":["token ` + leakTok + `"]}`

	writeVerifyFile(t, verifyDir, "repro.pw.json", []byte(validFlow))
	writeVerifyFile(t, verifyDir, "bad.pw.json", []byte(invalidFlow))
	writeVerifyFile(t, verifyDir, "logs/browser-diagnostics.json", []byte(validDiag))
	writeVerifyFile(t, verifyDir, "verification.json", []byte(`{"status":"passed"}`))

	f := newFixture()
	f.recs = []store.Record{record("WEB-1", store.Published, "Web verify", "ok")}
	f.page.VerifyDir = func(string) string { return verifyDir }

	// 1. Valid .pw.json serves as application/json with strict CSP and nosniff.
	w := f.get(t, "/"+testKey+"/api/records/WEB-1/verify-media/repro.pw.json")
	if w.Code != http.StatusOK || !strings.Contains(w.Header().Get("Content-Type"), "application/json") || w.Header().Get("Content-Security-Policy") != "default-src 'none'" {
		t.Fatalf("GET repro.pw.json = %d headers=%v body=%q", w.Code, w.Header(), w.Body.String())
	}

	// 2. Invalid .pw.json fails content check with 403.
	wBad := f.get(t, "/"+testKey+"/api/records/WEB-1/verify-media/bad.pw.json")
	if wBad.Code != http.StatusForbidden {
		t.Fatalf("GET bad.pw.json = %d, want 403", wBad.Code)
	}

	// 3. Valid logs/browser-diagnostics.json serves cleanly.
	wDiag := f.get(t, "/"+testKey+"/api/records/WEB-1/verify-media/logs/browser-diagnostics.json")
	if wDiag.Code != http.StatusOK || !strings.Contains(wDiag.Body.String(), "console_errors") {
		t.Fatalf("GET browser-diagnostics.json = %d body=%q", wDiag.Code, wDiag.Body.String())
	}

	// 4. Generic .json files like verification.json remain unsupported (404).
	wOther := f.get(t, "/"+testKey+"/api/records/WEB-1/verify-media/verification.json")
	if wOther.Code != http.StatusNotFound {
		t.Fatalf("GET verification.json = %d, want 404", wOther.Code)
	}

	// 4b. Valid .webm serves as video/webm with strict CSP/nosniff and is exposed via record verify/repro URL builders; invalid .webm magic fails with 403.
	validWebM := append([]byte{0x1a, 0x45, 0xdf, 0xa3}, make([]byte, 32)...)
	writeVerifyFile(t, verifyDir, "recording.webm", validWebM)
	writeVerifyFile(t, verifyDir, "bad.webm", []byte("not-a-webm-file"))
	if gotURL := f.page.verifyMediaURL("WEB-1", "recording.webm"); !strings.HasSuffix(gotURL, "/verify-media/recording.webm") {
		t.Fatalf("verifyMediaURL(recording.webm) = %q", gotURL)
	}
	wWebM := f.get(t, "/"+testKey+"/api/records/WEB-1/verify-media/recording.webm")
	if wWebM.Code != http.StatusOK || wWebM.Header().Get("Content-Type") != "video/webm" || wWebM.Header().Get("Content-Security-Policy") != "default-src 'none'" {
		t.Fatalf("GET recording.webm = %d headers=%v", wWebM.Code, wWebM.Header())
	}
	wBadWebM := f.get(t, "/"+testKey+"/api/records/WEB-1/verify-media/bad.webm")
	if wBadWebM.Code != http.StatusForbidden {
		t.Fatalf("GET bad.webm = %d, want 403", wBadWebM.Code)
	}

	// 5. Credential-bearing diagnostics and .pw.json files (plaintext, JSON Unicode-escaped, or duplicate-key) are withheld (403).
	writeVerifyFile(t, verifyDir, "logs/browser-diagnostics.json", []byte(leakedDiag))
	wLeak := f.get(t, "/"+testKey+"/api/records/WEB-1/verify-media/logs/browser-diagnostics.json")
	if wLeak.Code != http.StatusForbidden || strings.Contains(wLeak.Body.String(), leakTok) {
		t.Fatalf("GET leaked diagnostics = %d, want 403 without token", wLeak.Code)
	}
	escTok := `\u0067\u0068\u0070\u005f` + strings.Repeat("b", 36)
	escapedDiag := `{"console_errors":["` + escTok + `"]}`
	writeVerifyFile(t, verifyDir, "logs/browser-diagnostics.json", []byte(escapedDiag))
	wEsc := f.get(t, "/"+testKey+"/api/records/WEB-1/verify-media/logs/browser-diagnostics.json")
	if wEsc.Code != http.StatusForbidden {
		t.Fatalf("GET unicode-escaped leaked diagnostics = %d, want 403", wEsc.Code)
	}
	dupKeyDiag := `{"console_errors":["` + escTok + `"],"console_errors":["ok"]}`
	writeVerifyFile(t, verifyDir, "logs/browser-diagnostics.json", []byte(dupKeyDiag))
	wDupDiag := f.get(t, "/"+testKey+"/api/records/WEB-1/verify-media/logs/browser-diagnostics.json")
	if wDupDiag.Code != http.StatusForbidden {
		t.Fatalf("GET duplicate-key leaked diagnostics = %d, want 403", wDupDiag.Code)
	}
	dupKeyFlow := `{"url":"/login","steps":[{"action":"fill","locator":{"label":"Token"},"value":"` + escTok + `","value":"ok"}]}`
	writeVerifyFile(t, verifyDir, "dup-secret.pw.json", []byte(dupKeyFlow))
	wDupFlow := f.get(t, "/"+testKey+"/api/records/WEB-1/verify-media/dup-secret.pw.json")
	if wDupFlow.Code != http.StatusForbidden {
		t.Fatalf("GET duplicate-key leaked .pw.json = %d, want 403", wDupFlow.Code)
	}
	if !jsonHasSecret([]byte("{bad")) || !jsonHasSecret([]byte(`{"`+leakTok+`":1}`)) {
		t.Fatal("jsonHasSecret should reject malformed JSON and secret keys")
	}

	// 6. Multi-provider VerifierState serialization and POST /api/setup/verifier + /api/setup/repo/verify.
	var gotVerifierForm VerifierForm
	var gotRepoForm RepoUIVerifyForm
	f.withSetup(&setupFake{}, true)
	f.page.Setup.Verifier = func(form VerifierForm) (string, error) {
		gotVerifierForm = form
		return "Saved.", nil
	}
	f.page.Setup.RepoVerify = func(form RepoUIVerifyForm) (string, error) {
		gotRepoForm = form
		return "Saved repo.", nil
	}

	apiState := toAPIVerifierState(VerifierState{
		DefaultMCPServer: "maestro",
		Providers: map[string]VerifierProviderState{
			"playwright": {
				Name:             "playwright",
				Label:            "Playwright (Web)",
				DefaultMCPServer: "playwright",
				DefaultTools:     []string{"browser_navigate"},
			},
		},
	})
	if apiState.Providers["playwright"].Label != "Playwright (Web)" {
		t.Fatalf("toAPIVerifierState providers = %+v", apiState.Providers)
	}

	postVerifier := f.apiPost(t, "/"+testKey+"/api/setup/verifier", map[string]any{
		"defaultMode": "gate",
		"recordVideo": true,
		"providers": map[string]any{
			"playwright": map[string]any{
				"mcpServer":    "pw-server",
				"allowedTools": "browser_navigate\nbrowser_click",
				"defaultTools": false,
			},
		},
	}, nil)
	if postVerifier.Code != http.StatusOK || gotVerifierForm.Providers["playwright"].MCPServer != "pw-server" {
		t.Fatalf("POST /api/setup/verifier = %d form=%+v", postVerifier.Code, gotVerifierForm)
	}

	postRepo := f.apiPost(t, "/"+testKey+"/api/setup/repo/verify", map[string]any{
		"repo":           "next-web",
		"provider":       "playwright",
		"platform":       "web",
		"url":            "http://127.0.0.1:$AGY_TARGET_PORT",
		"allowedOrigins": "http://127.0.0.1:4000",
		"viewport":       "1440x900",
	}, nil)
	if postRepo.Code != http.StatusOK || gotRepoForm.AllowedOrigins != "http://127.0.0.1:4000" || gotRepoForm.Viewport != "1440x900" {
		t.Fatalf("POST /api/setup/repo/verify = %d form=%+v", postRepo.Code, gotRepoForm)
	}
}

func TestDiskFallbackArtifactPathsScrubCredentials(t *testing.T) {
	t.Parallel()
	leakTok := "gh" + "p_" + strings.Repeat("z9K8", 9)
	verifyDir := t.TempDir()
	reproDir := t.TempDir()

	verifyJSON := `{
		"status": "passed",
		"criteria": [{
			"id": "V1",
			"status": "passed",
			"observed": "ok",
			"evidence_files": ["clean.png", "` + leakTok + `.png"]
		}],
		"artifacts": {
			"video": "` + leakTok + `.webm",
			"screenshots": [
				{"path": "clean.png", "label": "Clean"},
				{"path": "` + leakTok + `.png", "label": "Leaked"}
			],
			"flows": ["clean.yaml", "` + leakTok + `.yaml"]
		}
	}`
	reproJSON := `{
		"status": "reproduced",
		"flow_path": "` + leakTok + `.yaml",
		"artifacts": {
			"video": "` + leakTok + `.mp4",
			"screenshots": [
				{"path": "clean-repro.png", "label": "Clean"},
				{"path": "` + leakTok + `-repro.png", "label": "Leaked"}
			]
		}
	}`
	writeVerifyFile(t, verifyDir, "verification.json", []byte(verifyJSON))
	writeVerifyFile(t, verifyDir, leakTok+".png", []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'})
	writeVerifyFile(t, reproDir, "repro.json", []byte(reproJSON))
	writeVerifyFile(t, reproDir, leakTok+"-repro.png", []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'})

	f := newFixture()
	f.recs = []store.Record{record("SEC-1", store.Published, "Scrub fallback paths", "ok")}
	f.page.VerifyDir = func(string) string { return verifyDir }
	f.page.ReproDir = func(string) string { return reproDir }

	w := f.get(t, "/"+testKey+"/api/records/SEC-1")
	if w.Code != http.StatusOK {
		t.Fatalf("GET /api/records/SEC-1 (disk-fallback-secret-paths fixture) = %d, want 200", w.Code)
	}
	body := w.Body.String()
	if strings.Contains(body, leakTok) {
		t.Fatal("record API (disk-fallback-secret-paths fixture) leaked synthetic GitHub token from disk fallback")
	}
	if !strings.Contains(body, "clean.png") || !strings.Contains(body, "clean.yaml") || !strings.Contains(body, "clean-repro.png") {
		t.Fatalf("record API (disk-fallback-secret-paths fixture) dropped clean artifacts (png=%v yaml=%v repro=%v)",
			strings.Contains(body, "clean.png"), strings.Contains(body, "clean.yaml"), strings.Contains(body, "clean-repro.png"))
	}
	// Direct media endpoints also refuse credential-shaped paths.
	if wMedia := f.get(t, "/"+testKey+"/api/records/SEC-1/verify-media/"+leakTok+".png"); wMedia.Code != http.StatusBadRequest {
		t.Fatalf("GET verify-media(secret path) = %d, want 400", wMedia.Code)
	}
	if wRepro := f.get(t, "/"+testKey+"/api/records/SEC-1/repro-media/"+leakTok+"-repro.png"); wRepro.Code != http.StatusBadRequest {
		t.Fatalf("GET repro-media(secret path) = %d, want 400", wRepro.Code)
	}
}
