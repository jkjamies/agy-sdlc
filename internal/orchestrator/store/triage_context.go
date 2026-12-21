package store

import (
	"slices"
	"strings"
	"time"
)

// TriageContext records verified codebase discovery notes produced by the
// triage stage, staged losslessly in <own>/context/<id>/attachments/ and
// materialized as a Kind "triage" item in the unified context workspace so
// planning starts warm without re-discovering the same files.
type TriageContext struct {
	At            time.Time `json:"at,omitzero"`
	Notes         string    `json:"notes,omitempty"`
	RelevantFiles []string  `json:"relevant_files,omitempty"`
	Truncated     bool      `json:"truncated,omitempty"`
	StagedFile    string    `json:"staged_file,omitempty"`
	SHA256        string    `json:"sha256,omitempty"`
	Size          int64     `json:"size,omitempty"`
}

// Clone returns a deep copy of tc (or nil when tc is nil).
func (tc *TriageContext) Clone() *TriageContext {
	if tc == nil {
		return nil
	}
	cp := *tc
	cp.RelevantFiles = slices.Clone(tc.RelevantFiles)
	return &cp
}

// EqualTriageContext reports whether a and b hold identical triage handoff state.
func EqualTriageContext(a, b *TriageContext) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return a.At.Equal(b.At) &&
		a.Notes == b.Notes &&
		slices.Equal(a.RelevantFiles, b.RelevantFiles) &&
		a.Truncated == b.Truncated &&
		a.StagedFile == b.StagedFile &&
		a.SHA256 == b.SHA256 &&
		a.Size == b.Size
}

// FormatTriageContext formats tc's verified file pointers and codebase notes
// into readable plain text for disk staging or inline prompt rendering.
func FormatTriageContext(tc TriageContext, fullNotes string) string {
	notes := strings.TrimSpace(fullNotes)
	if notes == "" {
		notes = strings.TrimSpace(tc.Notes)
	}
	var sb strings.Builder
	if len(tc.RelevantFiles) > 0 {
		sb.WriteString("Relevant files:")
		for _, f := range tc.RelevantFiles {
			if clean := strings.TrimSpace(f); clean != "" {
				sb.WriteString("\n- " + clean)
			}
		}
	}
	if notes != "" {
		if sb.Len() > 0 {
			sb.WriteString("\n\n")
		}
		sb.WriteString("Notes:\n")
		sb.WriteString(notes)
	}
	return sb.String()
}

// ClearTriage resets triage classification and any staged triage handoff notes.
func (r *Record) ClearTriage() {
	r.Kind, r.Risk = "", ""
	r.TriageContext = nil
}
