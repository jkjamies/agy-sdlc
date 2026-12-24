package worker

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

func TestReviewAgentWithDirsConfiguresReadOnlySettingsSchemaAndModel(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	w := Worker{
		Layout:  layout.Layout{Work: filepath.Join(tmp, "work"), State: filepath.Join(tmp, "state")},
		Sandbox: true,
	}
	diffDir := filepath.Join(tmp, "diffs")
	for _, d := range []string{w.Layout.Work, w.Layout.State, diffDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	// Default ReviewModel falls back to task.DefaultReviewModel.
	rDefault, err := w.reviewAgentWithDirs(task.Task{ID: "KW-5"}, repoconfig.Config{}, 1, 2, []string{diffDir})
	if err != nil {
		t.Fatalf("reviewAgentWithDirs(default) error = %v", err)
	}
	if rDefault.Model != task.DefaultReviewModel {
		t.Fatalf("default Model = %q, want %q", rDefault.Model, task.DefaultReviewModel)
	}
	if !strings.HasSuffix(rDefault.SchemaPath, "slot-1-agy-review.json") {
		t.Fatalf("SchemaPath = %q, want slot-1-agy-review.json", rDefault.SchemaPath)
	}
	schemaBytes, err := os.ReadFile(rDefault.SchemaPath)
	if err != nil || !json.Valid(schemaBytes) || !strings.Contains(string(schemaBytes), `"spec_gaps"`) {
		t.Fatalf("schema file = %q, err=%v", schemaBytes, err)
	}
	if !strings.Contains(rDefault.Settings, `"write_file(*)"`) || !strings.Contains(rDefault.Settings, `"request-review"`) {
		t.Fatalf("Settings missing read-only constraints: %s", rDefault.Settings)
	}

	// Explicit Task.ReviewModel overrides default.
	rExplicit, err := w.reviewAgentWithDirs(task.Task{ID: "KW-6", ReviewModel: "gemini-4-neon-medium"}, repoconfig.Config{}, 2, 2, []string{diffDir})
	if err != nil {
		t.Fatalf("reviewAgentWithDirs(explicit) error = %v", err)
	}
	if rExplicit.Model != "gemini-4-neon-medium" {
		t.Fatalf("explicit Model = %q, want gemini-4-neon-medium", rExplicit.Model)
	}

	// Error branches: invalid settings, unwritable schemas path, and unwritable schema file.
	if _, err := w.reviewAgentWithDirs(task.Task{ID: "../bad"}, repoconfig.Config{}, 1, 2, nil); err == nil {
		t.Fatal("expected error for invalid task ID")
	}
	blockedState := filepath.Join(tmp, "file-state")
	if err := os.WriteFile(blockedState, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	wBadState := Worker{Layout: layout.Layout{Work: w.Layout.Work, State: blockedState}}
	if _, err := wBadState.reviewAgentWithDirs(task.Task{ID: "KW-7"}, repoconfig.Config{}, 1, 2, nil); err == nil {
		t.Fatal("expected error when schemas dir cannot be created")
	}
	dirCollision := filepath.Join(w.Layout.State, "schemas", "slot-3-agy-review.json")
	if err := os.MkdirAll(dirCollision, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := w.reviewAgentWithDirs(task.Task{ID: "KW-8"}, repoconfig.Config{}, 3, 3, nil); err == nil {
		t.Fatal("expected error when schema file path is a directory")
	}

	// Worker.Execute wires reviewAgentWithDirs when ReviewProvider is "agy".
	execWork := filepath.Join(tmp, "exec-work")
	execState := filepath.Join(tmp, "exec-state")
	if err := os.MkdirAll(execWork, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(execState, 0o700); err != nil {
		t.Fatal(err)
	}
	wExec := Worker{Layout: layout.Layout{Work: execWork, State: execState}, Concurrency: 1}
	cfgAgy := repoconfig.Config{
		Name:           "demo",
		CloneURL:       filepath.Join(tmp, "missing-repo.git"),
		BaseBranch:     "main",
		ReviewProvider: repoconfig.ReviewProviderAgy,
	}
	res, err := wExec.Execute(t.Context(), task.Task{ID: "KW-9", BaseRef: "main"}, cfgAgy)
	if err != nil {
		t.Fatalf("Execute(agy) write error = %v", err)
	}
	if res.Outcome != task.Failed {
		t.Fatalf("Execute(agy, missing repo) outcome = %q, want failed", res.Outcome)
	}
	if _, err := os.Stat(filepath.Join(execState, "schemas", "slot-1-agy-review.json")); err != nil {
		t.Fatalf("Execute(agy) did not write slot-1-agy-review.json: %v", err)
	}
}
