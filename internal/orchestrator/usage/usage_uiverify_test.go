package usage

import (
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
)

func TestOfAccumulatesVerifySeconds(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	var rec store.Record
	rec.Ticket.Repo = "demo"
	rec.AddRun(store.Run{
		TaskID:        "UI-1",
		Issued:        now.Add(-time.Hour),
		FinishedAt:    now.Add(-30 * time.Minute),
		Stage:         store.StageRun,
		VerifySeconds: 22.5,
	})
	sum := Of([]store.Record{rec}, now)
	if sum.AllTime.VerifySeconds != 22.5 {
		t.Fatalf("AllTime.VerifySeconds = %v, want 22.5", sum.AllTime.VerifySeconds)
	}
	if len(sum.Windows) == 0 || sum.Windows[0].All.VerifySeconds != 22.5 {
		t.Fatalf("Window[0].All.VerifySeconds = %v, want 22.5", sum.Windows[0].All.VerifySeconds)
	}
}
