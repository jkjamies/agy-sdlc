package store

import (
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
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
		ReproSeconds:  5.0,
		VerifySeconds: 12.5,
	}
	rec.UpsertRun(r1)
	if rec.Total.VerifySeconds != 12.5 || rec.Total.ReproSeconds != 5.0 {
		t.Fatalf("after initial UpsertRun: VerifySeconds=%v ReproSeconds=%v", rec.Total.VerifySeconds, rec.Total.ReproSeconds)
	}
	r2 := r1
	r2.InProgress = false
	r2.ReproSeconds = 11.0
	r2.VerifySeconds = 30.0
	rec.UpsertRun(r2)
	if rec.Total.VerifySeconds != 30.0 || rec.Total.ReproSeconds != 11.0 {
		t.Fatalf("after final UpsertRun: VerifySeconds=%v ReproSeconds=%v", rec.Total.VerifySeconds, rec.Total.ReproSeconds)
	}
	r3 := Run{
		TaskID:        "UI-2",
		Issued:        now.Add(time.Minute),
		FinishedAt:    now.Add(2 * time.Minute),
		Stage:         StageRepro,
		ReproSeconds:  9.0,
		VerifySeconds: 15.0,
	}
	rec.AddRun(r3)
	if rec.Total.VerifySeconds != 45.0 || rec.Total.ReproSeconds != 20.0 {
		t.Fatalf("after AddRun: VerifySeconds=%v ReproSeconds=%v", rec.Total.VerifySeconds, rec.Total.ReproSeconds)
	}
	rec.Total.sub(r3)
	if rec.Total.ReproSeconds != 11.0 {
		t.Fatalf("after sub: ReproSeconds=%v, want 11.0", rec.Total.ReproSeconds)
	}
}

func TestReproStateHelpers(t *testing.T) {
	var nilRS *ReproState
	if nilRS.Held() || CloneReproState(nil) != nil || !EqualReproState(nil, nil) {
		t.Fatal("unexpected nil ReproState helper behavior")
	}
	now := time.Now().UTC().Truncate(time.Second)
	rs := &ReproState{
		Needed: true,
		Hypothesis: &uiverify.ReproHypothesis{
			SuspectedPath: "Login",
			Steps:         []string{"Tap Sign In"},
		},
		Status:       uiverify.ReproStatusNotReproduced,
		BaseSHA:      "abc123",
		Summary:      "Not reproduced",
		StepsTried:   []string{"Launched"},
		Screenshots:  []string{"after.png"},
		AskedAt:      now,
		AskedLocalAt: now,
		Attempts:     1,
		Fingerprint:  "fp1",
	}
	if !rs.Held() {
		t.Fatal("not_reproduced Held() = false, want true")
	}
	cp := CloneReproState(rs)
	if !EqualReproState(rs, cp) || EqualReproState(rs, nil) {
		t.Fatal("EqualReproState mismatch on clone/nil")
	}
	cp.StepsTried[0] = "changed"
	cp.Screenshots[0] = "changed.png"
	if EqualReproState(rs, cp) || rs.StepsTried[0] == "changed" {
		t.Fatal("CloneReproState aliased slices or EqualReproState missed mutation")
	}
	rs.Status = uiverify.ReproStatusUnverifiable
	if !rs.Held() {
		t.Fatal("unverifiable Held() = false, want true")
	}
	rs.Status = uiverify.ReproStatusReproduced
	if rs.Held() {
		t.Fatal("reproduced Held() = true, want false")
	}
}
