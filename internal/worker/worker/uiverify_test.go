package worker

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
)

func TestExecuteTaskStagesVerifyDirWhenUIVerifyEnabled(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	ly, err := layout.New(filepath.Join(root, "work"), filepath.Join(root, "state"))
	if err != nil {
		t.Fatal(err)
	}
	w := Worker{
		Layout:   ly,
		Verifier: &uiverify.GlobalConfig{MCPServer: "maestro"},
	}
	tk := task.Task{
		ID:      "UI-STAGE",
		Kind:    task.KindNew,
		Repo:    "demo",
		BaseRef: "main",
		Ticket:  task.Ticket{Source: task.SourceManual, Key: "UI-STAGE", Title: "Verify UI"},
	}
	cfg := repoconfig.Config{
		Name:       "demo",
		CloneURL:   "file:///nonexistent-agy-test-repo",
		BaseBranch: "main",
		UIVerify: &repoconfig.UIVerifyConfig{
			Provider: uiverify.ProviderMaestro,
			Platform: uiverify.PlatformIOS,
			AppID:    "com.example.app",
		},
	}.WithDefaults()
	res, err := w.executeTask(context.Background(), nil, "", tk, cfg)
	if err != nil {
		t.Fatalf("executeTask returned error %v, want failed task result after staging verify dir", err)
	}
	if res.Outcome != task.Failed {
		t.Fatalf("outcome = %q, want failed (missing clone URL)", res.Outcome)
	}

	// Dynamic VerifierConfig reload is invoked per task and fails explicitly on load error.
	reloads := 0
	w.VerifierConfig = func() (*uiverify.GlobalConfig, error) {
		reloads++
		return nil, errors.New("corrupt orchestrator.json")
	}
	if _, err := w.executeTask(context.Background(), nil, "", tk, cfg); err == nil {
		t.Fatal("executeTask with failing VerifierConfig = nil, want error")
	}
	if reloads != 1 {
		t.Fatalf("VerifierConfig reloads = %d, want 1", reloads)
	}
}
