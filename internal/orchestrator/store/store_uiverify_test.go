package store

import (
	"testing"
	"time"
)

func TestRecordVerifySecondsAcrossAddAndUpsert(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	var rec Record
	r1 := Run{
		TaskID:        "UI-1",
		Issued:        now,
		FinishedAt:    now,
		InProgress:    true,
		Stage:         StageVerify,
		VerifySeconds: 12.5,
	}
	rec.UpsertRun(r1)
	if rec.Total.VerifySeconds != 12.5 {
		t.Fatalf("after initial UpsertRun: VerifySeconds = %v, want 12.5", rec.Total.VerifySeconds)
	}
	r2 := r1
	r2.InProgress = false
	r2.VerifySeconds = 30.0
	rec.UpsertRun(r2)
	if rec.Total.VerifySeconds != 30.0 {
		t.Fatalf("after final UpsertRun: VerifySeconds = %v, want 30.0", rec.Total.VerifySeconds)
	}
	r3 := Run{
		TaskID:        "UI-2",
		Issued:        now.Add(time.Minute),
		FinishedAt:    now.Add(2 * time.Minute),
		Stage:         StageRun,
		VerifySeconds: 15.0,
	}
	rec.AddRun(r3)
	if rec.Total.VerifySeconds != 45.0 {
		t.Fatalf("after AddRun: VerifySeconds = %v, want 45.0", rec.Total.VerifySeconds)
	}
}
