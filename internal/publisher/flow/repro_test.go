package flow

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
)

func TestDirsReproDirAndLeftReproProjection(t *testing.T) {
	state := t.TempDir()
	d := Dirs{Outputs: layout.Layout{State: state}}
	if got := d.ReproDir("../bad"); got != "" {
		t.Fatalf("ReproDir(invalid) = %q, want empty", got)
	}
	if got := d.ReproDir("KW-1-repro"); got != filepath.Join(d.Outputs.For("KW-1-repro").Out, "repro") {
		t.Fatalf("ReproDir = %q", got)
	}

	outDir := d.Outputs.For("KW-1-repro").Out
	if err := os.MkdirAll(outDir, 0o700); err != nil {
		t.Fatal(err)
	}
	res := task.Result{
		TaskID:       "KW-1-repro",
		Outcome:      task.ReadyForPR,
		Mode:         "reproducing",
		ReproSeconds: 14.5,
		Repro: &uiverify.ReproResult{
			Provider:           uiverify.ProviderMaestro,
			Platform:           uiverify.PlatformIOS,
			Phase:              uiverify.PhaseRepro,
			Status:             uiverify.ReproStatusReproduced,
			Summary:            "Reproduced freeze on main",
			ReplayConfirmedRed: true,
		},
	}
	raw, _ := json.Marshal(res)
	if err := os.WriteFile(filepath.Join(outDir, layout.ResultFile), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	left, err := d.Left("KW-1-repro")
	if err != nil {
		t.Fatalf("Left = %v", err)
	}
	if left.Repro == nil || left.Repro.Status != uiverify.ReproStatusReproduced || left.ReproSeconds != 14.5 {
		t.Fatalf("Left repro = %+v, sec=%v", left.Repro, left.ReproSeconds)
	}
}
