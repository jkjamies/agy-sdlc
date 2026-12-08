package task

import "testing"

func TestVerifySummaryHelpers(t *testing.T) {
	var nilSum *VerifySummary
	if nilSum.HasUnresolvedBugs() || nilSum.Clone() != nil {
		t.Fatal("nil VerifySummary must not have bugs or clone non-nil")
	}
	if (Result{}).HasUnresolvedVerifyBugs() {
		t.Fatal("empty Result must not have unresolved verify bugs")
	}
	s := &VerifySummary{
		Status:       VerifyStatusBugs,
		RunID:        "run-1",
		Bugs:         []VerifyBugSummary{{Title: "crash"}},
		DeclinedBugs: []VerifyBugSummary{{Title: "false positive"}},
		Blockers:     []VerifyBlockerSummary{{Reason: "no seed"}},
	}
	if !s.HasUnresolvedBugs() {
		t.Fatal("expected HasUnresolvedBugs true")
	}
	res := Result{VerifySummary: s}
	if !res.HasUnresolvedVerifyBugs() {
		t.Fatal("expected Result.HasUnresolvedVerifyBugs true")
	}
	cp := s.Clone()
	cp.Bugs[0].Title = "mutated"
	if s.Bugs[0].Title != "crash" {
		t.Fatal("Clone() aliased Bugs slice")
	}
}
