package workspace

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
)

func TestStageVerifyScreenshotsAndArchiveVerifyDir(t *testing.T) {
	verifyOut := t.TempDir()
	stageDir, err := MakeVerifyDir()
	if err != nil {
		t.Fatalf("MakeVerifyDir = %v", err)
	}
	defer os.RemoveAll(stageDir)

	png := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 1, 2, 3, 4}
	if err := os.WriteFile(filepath.Join(verifyOut, "v1-fail.png"), png, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(verifyOut, "after.png"), png, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(verifyOut, "verification.json"), []byte(`{"status":"failed"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	res := uiverify.Result{
		Status: uiverify.StatusFailed,
		Criteria: []uiverify.CriterionVerdict{{
			ID:            "V1",
			Status:        uiverify.StatusFailed,
			Observed:      "Blank screen",
			EvidenceFiles: []string{"v1-fail.png", "../escape.png"},
		}},
		Artifacts: uiverify.ArtifactManifest{
			Screenshots: []uiverify.ScreenshotMeta{
				{Path: "after.png"},
				{Path: "v1-fail.png"},
			},
		},
	}

	staged := StageVerifyScreenshots(verifyOut, stageDir, res)
	if len(staged) != 2 {
		t.Fatalf("staged = %q, want 2 screenshots", staged)
	}
	info, err := os.Stat(staged[0])
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o400 {
		t.Fatalf("staged perm = %o, want 0400", info.Mode().Perm())
	}

	archiveDst := filepath.Join(t.TempDir(), "verify")
	ArchiveVerifyDir(verifyOut, archiveDst)
	if _, err := os.Stat(filepath.Join(archiveDst, "verification.json")); err != nil {
		t.Fatalf("archived verification.json missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(archiveDst, "v1-fail.png")); err != nil {
		t.Fatalf("archived v1-fail.png missing: %v", err)
	}
}

func TestStageReproScreenshotsAndArchiveReproDir(t *testing.T) {
	reproOut := t.TempDir()
	stageDir, err := MakeVerifyDir()
	if err != nil {
		t.Fatalf("MakeVerifyDir = %v", err)
	}
	defer os.RemoveAll(stageDir)

	png := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 1, 2, 3, 4}
	if err := os.WriteFile(filepath.Join(reproOut, "bug.png"), png, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(reproOut, "notes.txt"), []byte("not an image"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(reproOut, "repro.json"), []byte(`{"status":"reproduced"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	staged := StageReproScreenshots(reproOut, stageDir, []string{"bug.png", "bug.png", "../escape.png", "notes.txt", "missing.png"})
	if len(staged) != 1 {
		t.Fatalf("staged = %q, want 1 screenshot", staged)
	}
	info, err := os.Stat(staged[0])
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o400 {
		t.Fatalf("staged perm = %o, want 0400", info.Mode().Perm())
	}

	archiveDst := filepath.Join(t.TempDir(), "repro")
	ArchiveReproDir(reproOut, archiveDst)
	if _, err := os.Stat(filepath.Join(archiveDst, "repro.json")); err != nil {
		t.Fatalf("archived repro.json missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(archiveDst, "bug.png")); err != nil {
		t.Fatalf("archived bug.png missing: %v", err)
	}
}

func TestReadVerifyDiagnostics(t *testing.T) {
	verifyOut := t.TempDir()
	logsDir := filepath.Join(verifyOut, "logs")
	if err := os.MkdirAll(logsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if got := ReadVerifyDiagnostics(verifyOut); got != "" {
		t.Fatalf("empty verify dir diagnostics = %q, want empty", got)
	}
	diagJSON := `{
		"target_url": "http://127.0.0.1:3000",
		"page_errors": ["TypeError: Cannot read properties of null"],
		"console_errors": ["hydration mismatch"],
		"failed_requests": [{"status":500,"method":"POST","url":"http://127.0.0.1:3000/api/save","failure":"Internal Server Error"}],
		"blocked_requests": [{"method":"GET","url":"http://169.254.169.254/latest","failure":"origin_blocked"}]
	}`
	if err := os.WriteFile(filepath.Join(logsDir, "browser-diagnostics.json"), []byte(diagJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	// Placeholder start log is ignored; real start log with secret is redacted.
	if err := os.WriteFile(filepath.Join(logsDir, "start-1.log"), []byte("$ npm start\n--- stdout ---\nstarted in background\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(logsDir, "start-2.log"), []byte("$ node api.js\n--- stderr ---\nEADDRINUSE port 3001\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got := ReadVerifyDiagnostics(verifyOut)
	for _, want := range []string{"TypeError: Cannot read properties of null", "hydration mismatch", "network: 500 POST", "blocked: GET", "origin_blocked", "EADDRINUSE port 3001"} {
		if !containsStr(got, want) {
			t.Errorf("ReadVerifyDiagnostics missing %q in:\n%s", want, got)
		}
	}
	if containsStr(got, "start-1.log") || containsStr(got, "started in background") {
		t.Errorf("expected placeholder start-1.log skipped, got:\n%s", got)
	}
	// Symlink escape must not be read.
	outside := filepath.Join(t.TempDir(), "secret.log")
	_ = os.WriteFile(outside, []byte("OUTSIDE_DATA"), 0o600)
	_ = os.Symlink(outside, filepath.Join(logsDir, "start-3.log"))
	if containsStr(ReadVerifyDiagnostics(verifyOut), "OUTSIDE_DATA") {
		t.Fatal("ReadVerifyDiagnostics followed symlink outside verify dir")
	}
	// Secret inside start log is redacted.
	_ = os.WriteFile(filepath.Join(logsDir, "start-4.log"), []byte("token=ghp_123456789012345678901234567890123456"), 0o600)
	gotSec := ReadVerifyDiagnostics(verifyOut)
	if containsStr(gotSec, "ghp_123456789012345678901234567890123456") || !containsStr(gotSec, "REDACTED") {
		t.Fatalf("expected secret redacted in start-4.log, got:\n%s", gotSec)
	}

	// A FIFO placed at verify/logs must not block ReadVerifyDiagnostics.
	fifoVerify := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(fifoVerify, "logs"), 0o600); err != nil {
		t.Fatalf("Mkfifo(verify/logs) = %v", err)
	}
	done := make(chan string, 1)
	go func() {
		done <- ReadVerifyDiagnostics(fifoVerify)
	}()
	select {
	case gotFIFO := <-done:
		if gotFIFO != "" {
			t.Fatalf("ReadVerifyDiagnostics(FIFO logs) = %q, want empty", gotFIFO)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("ReadVerifyDiagnostics blocked on FIFO at verify/logs")
	}
}

func TestReadVerifyDiagnosticsIncludesAuthAndNotFoundNavigations(t *testing.T) {
	dir := t.TempDir()
	logsDir := filepath.Join(dir, "logs")
	if err := os.MkdirAll(logsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	payload := `{"target_url":"http://127.0.0.1:3000","auth_errors":[{"url":"http://127.0.0.1:3000/api/export","method":"GET","status":403}],"not_found_navigations":[{"url":"http://127.0.0.1:3000/legacy/billing","method":"GET","status":404}]}`
	if err := os.WriteFile(filepath.Join(logsDir, "browser-diagnostics.json"), []byte(payload), 0o600); err != nil {
		t.Fatal(err)
	}
	got := ReadVerifyDiagnostics(dir)
	if !containsStr(got, "- auth: 403 GET http://127.0.0.1:3000/api/export") || !containsStr(got, "- nav_404: 404 GET http://127.0.0.1:3000/legacy/billing") {
		t.Fatalf("ReadVerifyDiagnostics = %q, want auth and nav_404 lines", got)
	}

	// Verbose console_errors exceeding the 3 KiB cap must not drop high-signal reachability diagnostics.
	var noisy strings.Builder
	noisy.WriteString(`{"target_url":"http://127.0.0.1:3000","console_errors":[`)
	for i := range 25 {
		if i > 0 {
			noisy.WriteByte(',')
		}
		noisy.WriteString(`"Console warning ` + strings.Repeat("z", 180) + `"`)
	}
	noisy.WriteString(`],"auth_errors":[{"url":"http://127.0.0.1:3000/api/me","method":"GET","status":401}],"not_found_navigations":[{"url":"http://127.0.0.1:3000/missing","method":"GET","status":404}],"blocked_requests":[{"url":"https://api.example/v1","method":"GET"}]}`)
	if err := os.WriteFile(filepath.Join(logsDir, "browser-diagnostics.json"), []byte(noisy.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	gotNoisy := ReadVerifyDiagnostics(dir)
	for _, want := range []string{"- auth: 401 GET http://127.0.0.1:3000/api/me", "- nav_404: 404 GET http://127.0.0.1:3000/missing", "- blocked: GET https://api.example/v1"} {
		if !containsStr(gotNoisy, want) {
			t.Fatalf("noisy console_errors truncated %q:\n%s", want, gotNoisy)
		}
	}
}

func containsStr(s, sub string) bool {
	return len(sub) > 0 && len(s) >= len(sub) && indexStr(s, sub) >= 0
}

func indexStr(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}
