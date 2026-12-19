package uiverify

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
)

// Supported pre-planning bug reproduction verdict statuses.
const (
	ReproStatusReproduced    = "reproduced"
	ReproStatusNotReproduced = "not_reproduced"
	ReproStatusUnverifiable  = "unverifiable"
)

// Supported deterministic Red->Green replay outcomes recorded on post-review
// UI verification results.
const (
	ReplayStatusPassed  = "passed"
	ReplayStatusFailed  = "failed"
	ReplayStatusSkipped = "skipped"
)

// Bounds for bug reproduction hypotheses, flows, summaries, and evidence.
const (
	MaxReproHypothesisBytes = 4 * 1024
	MaxReproFlowBytes       = 32 * 1024
	MaxReproSummaryBytes    = 2000
	MaxReproObservedBytes   = 2000
	MaxReproReplayOutBytes  = 4 * 1024
	MaxReproSteps           = 12
	MaxReproScreenshots     = 6
)

// ValidReproStatuses lists the verdict statuses accepted in a ReproResult.
var ValidReproStatuses = []string{
	ReproStatusReproduced,
	ReproStatusNotReproduced,
	ReproStatusUnverifiable,
}

// ReproHypothesis is the structured bug reproduction hint produced by Triage
// and handed to the worker's blind Maestro reproducer. Everything inside is
// untrusted text.
type ReproHypothesis struct {
	SuspectedPath string   `json:"suspected_path,omitempty"`
	Steps         []string `json:"steps,omitempty"`
	Expected      string   `json:"expected,omitempty"`
	Observed      string   `json:"observed,omitempty"`
	Notes         string   `json:"notes,omitempty"`
}

// Clone returns a deep copy of h, or nil when h is nil.
func (h *ReproHypothesis) Clone() *ReproHypothesis {
	if h == nil {
		return nil
	}
	return &ReproHypothesis{
		SuspectedPath: h.SuspectedPath,
		Steps:         slices.Clone(h.Steps),
		Expected:      h.Expected,
		Observed:      h.Observed,
		Notes:         h.Notes,
	}
}

// Equal reports whether h and other represent identical hypotheses.
func (h *ReproHypothesis) Equal(other *ReproHypothesis) bool {
	if h == nil || other == nil {
		return h == other
	}
	return h.SuspectedPath == other.SuspectedPath &&
		h.Expected == other.Expected &&
		h.Observed == other.Observed &&
		h.Notes == other.Notes &&
		slices.Equal(h.Steps, other.Steps)
}

// Normalize trims whitespace and strips control characters from h.
func (h *ReproHypothesis) Normalize() {
	if h == nil {
		return
	}
	h.SuspectedPath = cleanLine(h.SuspectedPath)
	h.Steps = cleanLines(h.Steps)
	h.Expected = cleanLine(h.Expected)
	h.Observed = cleanLine(h.Observed)
	h.Notes = cleanLine(h.Notes)
}

// Validate checks h's field bounds and absence of credential patterns.
func (h ReproHypothesis) Validate() error {
	var errs []error
	checkField := func(name, val string, maxBytes int) {
		if val == "" {
			return
		}
		if len(val) > maxBytes || hasControlRune(val) {
			errs = append(errs, fmt.Errorf("repro hypothesis %s exceeds %d bytes or contains control characters", name, maxBytes))
			return
		}
		if rules := secretscan.Found(val); len(rules) > 0 {
			errs = append(errs, fmt.Errorf("repro hypothesis %s matched credential rule %s", name, rules[0]))
		}
	}
	checkField("suspected_path", h.SuspectedPath, MaxTitleBytes)
	checkField("expected", h.Expected, MaxExpectedBytes)
	checkField("observed", h.Observed, MaxObservedBytes)
	checkField("notes", h.Notes, MaxNoteBytes)
	if len(h.Steps) > MaxReproSteps {
		errs = append(errs, fmt.Errorf("repro hypothesis has %d steps; at most %d", len(h.Steps), MaxReproSteps))
	} else {
		for i, st := range h.Steps {
			if strings.TrimSpace(st) == "" || len(st) > MaxStepBytes || hasControlRune(st) {
				errs = append(errs, fmt.Errorf("repro hypothesis steps[%d] is empty, oversized, or contains control characters", i))
			} else if rules := secretscan.Found(st); len(rules) > 0 {
				errs = append(errs, fmt.Errorf("repro hypothesis steps[%d] matched credential rule %s", i, rules[0]))
			}
		}
	}
	if raw, err := json.Marshal(h); err == nil && len(raw) > MaxReproHypothesisBytes {
		errs = append(errs, fmt.Errorf("repro hypothesis is %d bytes; at most %d", len(raw), MaxReproHypothesisBytes))
	}
	return errors.Join(errs...)
}

// FormatText renders h as readable plain text for fenced prompt blocks.
func (h ReproHypothesis) FormatText() string {
	var b strings.Builder
	if s := strings.TrimSpace(h.SuspectedPath); s != "" {
		fmt.Fprintf(&b, "Suspected surface: %s\n", s)
	}
	if len(h.Steps) > 0 {
		b.WriteString("Suggested reproduction steps:\n")
		for i, st := range h.Steps {
			fmt.Fprintf(&b, "  %d. %s\n", i+1, st)
		}
	}
	if s := strings.TrimSpace(h.Expected); s != "" {
		fmt.Fprintf(&b, "Expected (fixed) behavior: %s\n", s)
	}
	if s := strings.TrimSpace(h.Observed); s != "" {
		fmt.Fprintf(&b, "Reported buggy behavior: %s\n", s)
	}
	if s := strings.TrimSpace(h.Notes); s != "" {
		fmt.Fprintf(&b, "Notes: %s\n", s)
	}
	return strings.TrimSpace(b.String())
}

// ReproResult is the validated outcome of one pre-planning bug reproduction
// run against clean base_branch.
type ReproResult struct {
	Provider           string           `json:"provider"`
	Platform           string           `json:"platform"`
	Phase              string           `json:"phase"`  // "repro"
	Status             string           `json:"status"` // reproduced, not_reproduced, unverifiable
	BaseSHA            string           `json:"base_sha,omitempty"`
	Summary            string           `json:"summary"`
	Observed           string           `json:"observed,omitempty"`
	StepsTried         []string         `json:"steps_tried,omitempty"`
	FlowPath           string           `json:"flow_path,omitempty"`
	FlowYAML           string           `json:"flow_yaml,omitempty"`
	ReplayConfirmedRed bool             `json:"replay_confirmed_red,omitempty"`
	ReplayOutput       string           `json:"replay_output,omitempty"`
	Artifacts          ArtifactManifest `json:"artifacts,omitzero"`
	Warnings           []string         `json:"warnings,omitempty"`
	ModelID            string           `json:"model_id,omitempty"`
	ElapsedSeconds     float64          `json:"elapsed_seconds,omitempty"`
	Attempts           int              `json:"attempts,omitempty"`
}

// Clone returns a deep copy of r, or nil when r is nil.
func (r *ReproResult) Clone() *ReproResult {
	if r == nil {
		return nil
	}
	cp := *r
	cp.StepsTried = slices.Clone(r.StepsTried)
	cp.Warnings = slices.Clone(r.Warnings)
	cp.Artifacts.Screenshots = slices.Clone(r.Artifacts.Screenshots)
	cp.Artifacts.Flows = slices.Clone(r.Artifacts.Flows)
	return &cp
}

// Validate checks r's status, bounds, credentials, relative artifact paths,
// and optional Maestro flow safety.
func (r ReproResult) Validate(allowRunScript bool) error {
	var errs []error
	if !slices.Contains(ValidReproStatuses, r.Status) {
		errs = append(errs, fmt.Errorf("repro status must be one of %v", ValidReproStatuses))
	}
	if len(r.Summary) > MaxReproSummaryBytes {
		errs = append(errs, fmt.Errorf("repro summary is %d bytes; at most %d", len(r.Summary), MaxReproSummaryBytes))
	} else if rules := secretscan.Found(r.Summary); len(rules) > 0 {
		errs = append(errs, fmt.Errorf("repro summary matched credential rule %s", rules[0]))
	}
	if r.FlowPath != "" && !ValidArtifactRelPath(r.FlowPath) {
		errs = append(errs, errors.New("repro flow_path is not a clean relative path"))
	}
	if r.FlowYAML != "" {
		provider := ProviderMaestro
		if strings.HasSuffix(strings.ToLower(strings.TrimSpace(r.FlowPath)), ".pw.json") {
			provider = ProviderPlaywright
		}
		if len(r.FlowYAML) > MaxReproFlowBytes {
			errs = append(errs, fmt.Errorf("repro flow_yaml is %d bytes; at most %d", len(r.FlowYAML), MaxReproFlowBytes))
		} else if err := ValidateFlowForProvider(provider, r.FlowYAML, allowRunScript); err != nil {
			errs = append(errs, fmt.Errorf("repro flow_yaml: %w", err))
		} else if rules := secretscan.Found(r.FlowYAML); len(rules) > 0 {
			errs = append(errs, fmt.Errorf("repro flow_yaml matched credential rule %s", rules[0]))
		}
	}
	if r.Status == ReproStatusReproduced {
		if !r.ReplayConfirmedRed {
			errs = append(errs, errors.New("reproduced status requires deterministic Red replay confirmation"))
		}
		if strings.TrimSpace(r.FlowYAML) == "" {
			errs = append(errs, errors.New("reproduced status requires a validated flow_yaml"))
		}
	}
	if r.Artifacts.Video != "" && !ValidArtifactRelPath(r.Artifacts.Video) {
		errs = append(errs, errors.New("artifacts.video is not a clean relative path"))
	}
	for i, sh := range r.Artifacts.Screenshots {
		if !ValidArtifactRelPath(sh.Path) {
			errs = append(errs, fmt.Errorf("artifacts.screenshots[%d].path is not a clean relative path", i))
		}
	}
	for i, f := range r.Artifacts.Flows {
		if !ValidArtifactRelPath(f) {
			errs = append(errs, fmt.Errorf("artifacts.flows[%d] is not a clean relative path", i))
		}
	}
	if r.Artifacts.HarnessLog != "" && !ValidArtifactRelPath(r.Artifacts.HarnessLog) {
		errs = append(errs, errors.New("artifacts.harness_log is not a clean relative path"))
	}
	if r.Artifacts.StepsLog != "" && !ValidArtifactRelPath(r.Artifacts.StepsLog) {
		errs = append(errs, errors.New("artifacts.steps_log is not a clean relative path"))
	}
	return errors.Join(errs...)
}
