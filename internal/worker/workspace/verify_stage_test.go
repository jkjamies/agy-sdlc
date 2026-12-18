package workspace

import (
	"os"
	"path/filepath"
	"testing"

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
