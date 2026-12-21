package store

import (
	"strings"
	"testing"
	"time"
)

func TestTriageContextCloneEqualFormatAndClearTriage(t *testing.T) {
	t.Parallel()
	var nilTC *TriageContext
	if nilTC.Clone() != nil {
		t.Fatal("nil TriageContext.Clone() should return nil")
	}
	if !EqualTriageContext(nil, nil) {
		t.Fatal("EqualTriageContext(nil, nil) = false, want true")
	}

	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	tc := &TriageContext{
		At:            now,
		Notes:         "Handler validates token before calling service.",
		RelevantFiles: []string{"internal/api/handler.go", "internal/api/handler_test.go"},
		Truncated:     true,
		StagedFile:    "aaaaaaaaaaaa-triage-notes.md",
		SHA256:        strings.Repeat("a", 64),
		Size:          1234,
	}
	if EqualTriageContext(nil, tc) || EqualTriageContext(tc, nil) {
		t.Fatal("EqualTriageContext(nil, non-nil) = true, want false")
	}
	cp := tc.Clone()
	if !EqualTriageContext(tc, cp) {
		t.Fatalf("Clone mismatch: %+v vs %+v", tc, cp)
	}
	cp.RelevantFiles[0] = "mutated.go"
	if tc.RelevantFiles[0] != "internal/api/handler.go" || EqualTriageContext(tc, cp) {
		t.Fatalf("Clone did not deep-copy RelevantFiles: orig=%v cp=%v", tc.RelevantFiles, cp.RelevantFiles)
	}

	formatted := FormatTriageContext(*tc, "")
	if !strings.Contains(formatted, "Relevant files:\n- internal/api/handler.go\n- internal/api/handler_test.go") {
		t.Fatalf("FormatTriageContext missing files:\n%s", formatted)
	}
	if !strings.Contains(formatted, "Notes:\nHandler validates token before calling service.") {
		t.Fatalf("FormatTriageContext missing notes:\n%s", formatted)
	}
	overridden := FormatTriageContext(*tc, "Full untruncated notes")
	if !strings.Contains(overridden, "Full untruncated notes") || strings.Contains(overridden, "Handler validates") {
		t.Fatalf("FormatTriageContext override failed:\n%s", overridden)
	}
	if got := FormatTriageContext(TriageContext{Notes: "Only notes"}, ""); got != "Notes:\nOnly notes" {
		t.Fatalf("FormatTriageContext(notes only) = %q", got)
	}
	if got := FormatTriageContext(TriageContext{RelevantFiles: []string{" ", "a.go"}}, ""); got != "Relevant files:\n- a.go" {
		t.Fatalf("FormatTriageContext(files only) = %q", got)
	}

	rec := Record{ID: "KW-TC", Kind: "bugfix", Risk: "medium", TriageContext: tc}
	rec.ClearTriage()
	if rec.Kind != "" || rec.Risk != "" || rec.TriageContext != nil {
		t.Fatalf("ClearTriage left fields set: %+v", rec)
	}
}
