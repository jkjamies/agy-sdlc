package store

import (
	"slices"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
)

// StageRepro names the pre-planning Maestro bug reproduction stage on Run.Stage.
const StageRepro = "repro"

// ReproState tracks pre-planning Maestro bug reproduction state, artifacts,
// and update-triggered retry gating for a ticket.
type ReproState struct {
	Needed       bool                      `json:"needed,omitempty"`
	Hypothesis   *uiverify.ReproHypothesis `json:"hypothesis,omitempty"`
	Status       string                    `json:"status,omitempty"` // reproduced, not_reproduced, unverifiable
	BaseSHA      string                    `json:"base_sha,omitempty"`
	Summary      string                    `json:"summary,omitempty"`
	Observed     string                    `json:"observed,omitempty"`
	StepsTried   []string                  `json:"steps_tried,omitempty"`
	FlowPath     string                    `json:"flow_path,omitempty"`
	FlowYAML     string                    `json:"flow_yaml,omitempty"`
	Screenshots  []string                  `json:"screenshots,omitempty"`
	Video        string                    `json:"video,omitempty"`
	AskedAt      time.Time                 `json:"asked_at,omitzero"`
	AskedLocalAt time.Time                 `json:"asked_local_at,omitzero"`
	CheckedAt    time.Time                 `json:"checked_at,omitzero"`
	Attempts     int                       `json:"attempts,omitempty"`
	Fingerprint  string                    `json:"fingerprint,omitempty"`
	Skipped      bool                      `json:"skipped,omitempty"`
}

// Held reports whether r represents a pre-planning reproduction hold
// (not_reproduced or unverifiable) waiting on the owner.
func (r *ReproState) Held() bool {
	if r == nil {
		return false
	}
	return r.Status == uiverify.ReproStatusNotReproduced || r.Status == uiverify.ReproStatusUnverifiable
}

// CloneReproState returns a deep copy of r, or nil when r is nil.
func CloneReproState(r *ReproState) *ReproState {
	if r == nil {
		return nil
	}
	cp := *r
	cp.Hypothesis = r.Hypothesis.Clone()
	cp.StepsTried = slices.Clone(r.StepsTried)
	cp.Screenshots = slices.Clone(r.Screenshots)
	return &cp
}

// EqualReproState reports whether a and b hold identical reproduction state.
func EqualReproState(a, b *ReproState) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Needed == b.Needed &&
		a.Hypothesis.Equal(b.Hypothesis) &&
		a.Status == b.Status &&
		a.BaseSHA == b.BaseSHA &&
		a.Summary == b.Summary &&
		a.Observed == b.Observed &&
		slices.Equal(a.StepsTried, b.StepsTried) &&
		a.FlowPath == b.FlowPath &&
		a.FlowYAML == b.FlowYAML &&
		slices.Equal(a.Screenshots, b.Screenshots) &&
		a.Video == b.Video &&
		a.AskedAt.Equal(b.AskedAt) &&
		a.AskedLocalAt.Equal(b.AskedLocalAt) &&
		a.CheckedAt.Equal(b.CheckedAt) &&
		a.Attempts == b.Attempts &&
		a.Fingerprint == b.Fingerprint &&
		a.Skipped == b.Skipped
}
