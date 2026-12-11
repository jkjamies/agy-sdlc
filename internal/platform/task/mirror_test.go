package task

import (
	"strings"
	"testing"
)

func TestMirrorFieldsValidation(t *testing.T) {
	shaA := strings.Repeat("a", 40)
	shaB := strings.Repeat("b", 40)
	validKey := "repo-0123456789ab"

	base := Task{
		ID:      "KW-1",
		Kind:    KindNew,
		Repo:    "repo",
		BaseRef: "main",
		Ticket:  Ticket{Title: "Add mirror"},
	}

	okNew := base
	okNew.BaseSHA = shaA
	okNew.MirrorKey = validKey
	if err := okNew.Validate(); err != nil {
		t.Fatalf("valid mirrored new task failed: %v", err)
	}

	okResume := okNew
	okResume.Resume = true
	okResume.SeedBaseSHA = shaB
	if err := okResume.Validate(); err != nil {
		t.Fatalf("valid mirrored resumed task failed: %v", err)
	}

	okResolve := Task{
		ID:        "KW-2",
		Kind:      KindResolve,
		Repo:      "repo",
		BaseRef:   "main",
		MirrorKey: validKey,
		Ticket:    Ticket{Title: "Fix PR"},
		PR: &PullRequest{
			Number:  7,
			HeadRef: "agy/KW-2",
			HeadSHA: shaA,
			BaseSHA: shaB,
			Round:   1,
		},
	}
	if err := okResolve.Validate(); err != nil {
		t.Fatalf("valid mirrored resolve task failed: %v", err)
	}

	badBase := base
	badBase.BaseSHA = "not-a-sha"
	if err := badBase.Validate(); err == nil || !strings.Contains(err.Error(), "base_sha") {
		t.Fatalf("expected base_sha error, got %v", err)
	}

	badSeedNoResume := base
	badSeedNoResume.SeedBaseSHA = shaB
	if err := badSeedNoResume.Validate(); err == nil || !strings.Contains(err.Error(), "seed_base_sha") {
		t.Fatalf("expected seed_base_sha without resume error, got %v", err)
	}

	badSeedSHA := base
	badSeedSHA.Resume = true
	badSeedSHA.SeedBaseSHA = "bad"
	if err := badSeedSHA.Validate(); err == nil || !strings.Contains(err.Error(), "seed_base_sha") {
		t.Fatalf("expected invalid seed_base_sha error, got %v", err)
	}

	badKey := base
	badKey.BaseSHA = shaA
	badKey.MirrorKey = "../escape-0123456789ab"
	if err := badKey.Validate(); err == nil || !strings.Contains(err.Error(), "mirror_key") {
		t.Fatalf("expected mirror_key error, got %v", err)
	}

	missingBase := base
	missingBase.MirrorKey = validKey
	if err := missingBase.Validate(); err == nil || !strings.Contains(err.Error(), "base_sha") {
		t.Fatalf("expected missing base_sha error for mirrored new task, got %v", err)
	}
}
