package worker

import (
	"testing"

	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

func TestTelemetryFromResultPropagatesVerifyMetrics(t *testing.T) {
	tel := telemetryFromResult(task.Task{ID: "KW-120", Kind: task.KindNew}, task.Result{
		VerifiesUsed:  2,
		VerifySeconds: 45.5,
	})
	if tel == nil || tel.Verifies != 2 || tel.VerifySeconds != 45.5 {
		t.Fatalf("telemetryFromResult = %+v, want Verifies=2 VerifySeconds=45.5", tel)
	}
}
