package store

import (
	"testing"
	"time"
)

func TestRecordVerifyTotalsAndUpsertRun(t *testing.T) {
	t.Parallel()
	issued := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	var rec Record
	rec.UpsertRun(Run{
		TaskID:        "T-1",
		Issued:        issued,
		FinishedAt:    issued.Add(time.Minute),
		InProgress:    true,
		Stage:         StageRun,
		Rounds:        1,
		VerifyRuns:    1,
		VerifySeconds: 30,
	})
	if rec.Total.VerifyRuns != 1 || rec.Total.VerifySeconds != 30 {
		t.Fatalf("after first UpsertRun Total = %+v", rec.Total)
	}
	rec.UpsertRun(Run{
		TaskID:        "T-1",
		Issued:        issued,
		FinishedAt:    issued.Add(2 * time.Minute),
		InProgress:    false,
		Stage:         StageRun,
		Rounds:        2,
		VerifyRuns:    2,
		VerifySeconds: 75,
	})
	if rec.Total.VerifyRuns != 2 || rec.Total.VerifySeconds != 75 {
		t.Fatalf("after second UpsertRun Total = %+v", rec.Total)
	}
	if rec.TotalByStage[StageRun].VerifyRuns != 2 || rec.TotalByStage[StageRun].VerifySeconds != 75 {
		t.Fatalf("TotalByStage = %+v", rec.TotalByStage)
	}
	var tot Total
	tot.Add(Run{VerifyRuns: 2, VerifySeconds: 45})
	tot.sub(Run{VerifyRuns: 2, VerifySeconds: 45})
	if !tot.isEmpty() || tot.VerifyRuns != 0 || tot.VerifySeconds != 0 {
		t.Fatalf("after sub Total = %+v", tot)
	}
}
