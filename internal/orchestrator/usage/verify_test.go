package usage

import (
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
)

func TestOfSumsVerifyRunsAndSeconds(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	rec := store.Record{
		ID:     "T-1",
		State:  store.Merged,
		Ticket: tickets.Ticket{Key: "T-1", Repo: "demo"},
	}
	rec.AddRun(store.Run{
		TaskID:        "T-1",
		Stage:         store.StageRun,
		FinishedAt:    now.Add(-time.Hour),
		Rounds:        2,
		VerifyRuns:    2,
		VerifySeconds: 65,
	})
	sum := Of([]store.Record{rec}, now)
	if sum.AllTime.VerifyRuns != 2 || sum.AllTime.VerifySeconds != 65 {
		t.Fatalf("AllTime = %+v", sum.AllTime)
	}
	if len(sum.Windows) == 0 || sum.Windows[0].All.VerifyRuns != 2 || sum.Windows[0].All.VerifySeconds != 65 {
		t.Fatalf("Windows = %+v", sum.Windows)
	}
}
