// Package uiverify defines the backend-neutral contracts for upfront UI
// verification plans, driver/verifier configuration, structured verdicts,
// artifact manifests, and Maestro flow safety checks. It links only the
// standard library and non-GitHub internal/platform packages and starts no
// external programs.
package uiverify

import (
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
)

// Supported UI verification providers, modes, platforms, scenario kinds, and
// verdict statuses.
const (
	ProviderOff        = "off"
	ProviderMaestro    = "maestro"
	ProviderPlaywright = "playwright"

	ModeOff      = "off"
	ModeAdvisory = "advisory"
	ModeGate     = "gate"

	PlatformIOS     = "ios"
	PlatformAndroid = "android"
	PlatformWeb     = "web"

	ScenarioHappyPath  = "happy_path"
	ScenarioBugRepro   = "bug_repro"
	ScenarioEdgeCase   = "edge_case"
	ScenarioRegression = "regression"

	StatusPassed              = "passed"
	StatusPassedWithDeviation = "passed_with_deviation"
	StatusFailed              = "failed"
	StatusUnverifiable        = "unverifiable"

	PhaseVerify = "verify"
	PhaseRepro  = "repro"
)

// Default global verifier MCP and media limits.
const (
	DefaultMCPServer         = "maestro"
	DefaultMaxVideoBytes     = 64 << 20 // 64 MiB
	DefaultMaxScreenshotSize = 10 << 20 // 10 MiB
	DefaultMaxScreenshots    = 32
	DefaultTimeout           = 15 * time.Minute
	MinTimeout               = 1 * time.Minute
	MaxTimeout               = 45 * time.Minute
)

// DefaultMaestroTools are the local-only Maestro MCP tools exposed to the
// blind verifier turn by default. Cloud and interactive viewer tools are
// intentionally excluded.
var DefaultMaestroTools = []string{
	"list_devices",
	"inspect_screen",
	"take_screenshot",
	"run",
	"cheat_sheet",
}

// Bounds for upfront Verification Plans carried on records and queued tasks.
const (
	MaxPlanBytes          = 16 * 1024
	MaxFormattedPlanBytes = 8000
	MaxSummaryBytes       = 1000
	MaxScenarios          = 10
	MaxNotes              = 8
	MaxNoteBytes          = 400
	MaxTitleBytes         = 200
	MaxPreconditions      = 6
	MaxPreconditionSize   = 300
	MaxSteps              = 12
	MaxStepBytes          = 400
	MaxExpected           = 8
	MaxExpectedBytes      = 400
	MaxObservedBytes      = 1000
	MaxDeviationBytes     = 1000
	MaxEvidenceFiles      = 16
	MaxWarnings           = 16
	MaxWarningBytes       = 400
)

var (
	scenarioIDPattern = regexp.MustCompile(`^V[1-9][0-9]?$`)
	mcpIdentPattern   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	// ValidProviders lists the provider identifiers accepted in config.
	ValidProviders = []string{ProviderOff, ProviderMaestro, ProviderPlaywright}
	// ValidModes lists the verification enforcement modes accepted in config.
	ValidModes = []string{ModeOff, ModeAdvisory, ModeGate}
	// ValidPlatforms lists the target platforms accepted in config.
	ValidPlatforms = []string{PlatformIOS, PlatformAndroid, PlatformWeb}
	// ValidScenarioKinds lists the scenario kinds accepted in a Plan.
	ValidScenarioKinds = []string{ScenarioHappyPath, ScenarioBugRepro, ScenarioEdgeCase, ScenarioRegression}
	// ValidStatuses lists the verdict statuses accepted in a Result.
	ValidStatuses = []string{StatusPassed, StatusPassedWithDeviation, StatusFailed, StatusUnverifiable}
)

// GlobalConfig holds top-level UI verifier and MCP driver settings in
// ~/.agy-sdlc/orchestrator.json, shared across verification flows (and future
// reproducer flows) and inherited by repositories unless overridden.
type GlobalConfig struct {
	// MCPServer names the registered agy MCP server for Maestro (default "maestro").
	// Retained as a fallback when Providers["maestro"].MCPServer is unset.
	MCPServer string `json:"mcp_server,omitempty"`
	// AllowedTools overrides the default allowlisted tool names on MCPServer.
	// Retained as a fallback when Providers["maestro"].AllowedTools is empty.
	AllowedTools []string `json:"allowed_tools,omitempty"`
	// Providers holds per-provider MCP server and tool allowlist overrides
	// keyed by provider name ("maestro", "playwright").
	Providers map[string]ProviderConfig `json:"providers,omitempty"`
	// RecordVideo configures harness-owned video recording. When nil, recording
	// defaults to off globally and failures-only on verification retries (attempt > 1).
	RecordVideo *bool `json:"record_video,omitempty"`
	// DefaultMode is the mode used when a repository enables ui_verify without
	// naming a mode ("gate" when empty).
	DefaultMode string `json:"default_mode,omitempty"`
	// Limits bounds recorded video, screenshots, and default turn timeout.
	Limits Limits `json:"limits,omitzero"`
}

// Limits bounds media artifacts and default timeout for UI verification runs.
type Limits struct {
	MaxVideoBytes      int64  `json:"max_video_bytes,omitempty"`
	MaxScreenshotBytes int64  `json:"max_screenshot_bytes,omitempty"`
	MaxScreenshots     int    `json:"max_screenshots,omitempty"`
	DefaultTimeout     string `json:"default_timeout,omitempty"`
}

// EffectiveLimits returns l with zero values replaced by safe defaults.
func (l Limits) EffectiveLimits() (maxVideo, maxShot int64, maxShots int, timeout time.Duration) {
	maxVideo = l.MaxVideoBytes
	if maxVideo <= 0 {
		maxVideo = DefaultMaxVideoBytes
	}
	maxShot = l.MaxScreenshotBytes
	if maxShot <= 0 {
		maxShot = DefaultMaxScreenshotSize
	}
	maxShots = l.MaxScreenshots
	if maxShots <= 0 {
		maxShots = DefaultMaxScreenshots
	}
	timeout = DefaultTimeout
	if strings.TrimSpace(l.DefaultTimeout) != "" {
		if d, err := time.ParseDuration(strings.TrimSpace(l.DefaultTimeout)); err == nil && d > 0 {
			timeout = d
		}
	}
	return maxVideo, maxShot, maxShots, timeout
}

// EffectiveMCPServer returns the resolved Maestro MCP server name.
func (g GlobalConfig) EffectiveMCPServer() string {
	return g.EffectiveMCPServerFor(ProviderMaestro)
}

// EffectiveTools returns the exact "<server>/<tool>" allowlist for Maestro.
func (g GlobalConfig) EffectiveTools(serverOverride string) []string {
	return g.EffectiveToolsFor(ProviderMaestro, serverOverride)
}

// EffectiveRecordVideo reports whether video recording is explicitly enabled
// by default. When unset, recording defaults to off (see
// EffectiveRecordVideoForAttempt for failures-only retry recording).
func (g GlobalConfig) EffectiveRecordVideo() bool {
	return g.RecordVideo != nil && *g.RecordVideo
}

// EffectiveRecordVideoForAttempt reports whether video recording should run
// for the given 1-based verification attempt. Explicit true/false settings
// always win; when unset, recording activates automatically on retry attempts
// (attempt > 1) so passing first attempts avoid video overhead.
func (g GlobalConfig) EffectiveRecordVideoForAttempt(attempt int) bool {
	if g.RecordVideo != nil {
		return *g.RecordVideo
	}
	return attempt > 1
}

// EffectiveDefaultMode returns g.DefaultMode or ModeGate when unset.
func (g GlobalConfig) EffectiveDefaultMode() string {
	if m := strings.TrimSpace(g.DefaultMode); m != "" {
		return m
	}
	return ModeGate
}

// Validate checks g's fields and bounds.
func (g GlobalConfig) Validate() error {
	var errs []error
	if g.MCPServer != "" && !mcpIdentPattern.MatchString(g.MCPServer) {
		errs = append(errs, fmt.Errorf("mcp_server must match %s", mcpIdentPattern))
	}
	seen := make(map[string]bool, len(g.AllowedTools))
	for i, raw := range g.AllowedTools {
		if !ValidToolName(raw) {
			errs = append(errs, fmt.Errorf("allowed_tools[%d] is not a valid MCP tool name", i))
			continue
		}
		if seen[raw] {
			errs = append(errs, fmt.Errorf("allowed_tools[%d] duplicates an earlier entry", i))
		}
		seen[raw] = true
	}
	errs = append(errs, g.validateProviders()...)
	if g.DefaultMode != "" && !slices.Contains(ValidModes, g.DefaultMode) {
		errs = append(errs, fmt.Errorf("default_mode must be one of %v", ValidModes))
	}
	if g.Limits.MaxVideoBytes < 0 || g.Limits.MaxVideoBytes > 256<<20 {
		errs = append(errs, fmt.Errorf("limits.max_video_bytes %d must be between 0 and %d", g.Limits.MaxVideoBytes, 256<<20))
	}
	if g.Limits.MaxScreenshotBytes < 0 || g.Limits.MaxScreenshotBytes > 32<<20 {
		errs = append(errs, fmt.Errorf("limits.max_screenshot_bytes %d must be between 0 and %d", g.Limits.MaxScreenshotBytes, 32<<20))
	}
	if g.Limits.MaxScreenshots < 0 || g.Limits.MaxScreenshots > 100 {
		errs = append(errs, fmt.Errorf("limits.max_screenshots %d must be between 0 and 100", g.Limits.MaxScreenshots))
	}
	if strings.TrimSpace(g.Limits.DefaultTimeout) != "" {
		d, err := time.ParseDuration(strings.TrimSpace(g.Limits.DefaultTimeout))
		if err != nil {
			errs = append(errs, errors.New("limits.default_timeout must be a valid duration"))
		} else if d < MinTimeout || d > MaxTimeout {
			errs = append(errs, fmt.Errorf("limits.default_timeout %s must be between %s and %s", d, MinTimeout, MaxTimeout))
		}
	}
	return errors.Join(errs...)
}

// ValidMCPServer reports whether s is a valid MCP server identifier.
func ValidMCPServer(s string) bool {
	return mcpIdentPattern.MatchString(s)
}

// ValidToolName reports whether s is a valid bare tool name or server/tool pair.
func ValidToolName(s string) bool {
	if srv, tool, ok := strings.Cut(s, "/"); ok {
		return mcpIdentPattern.MatchString(srv) && mcpIdentPattern.MatchString(tool)
	}
	return mcpIdentPattern.MatchString(s)
}

// Plan is the upfront behavioral verification plan agreed upon during planning
// and frozen at owner approval. Everything inside is untrusted model text.
type Plan struct {
	Summary   string     `json:"summary"`
	Scenarios []Scenario `json:"scenarios"`
	Notes     []string   `json:"notes,omitempty"`
}

// Scenario describes one user-observable journey or check in a Plan.
type Scenario struct {
	ID            string   `json:"id"`
	Title         string   `json:"title"`
	Kind          string   `json:"kind"`
	Preconditions []string `json:"preconditions,omitempty"`
	Steps         []string `json:"steps"`
	Expected      []string `json:"expected"`
}

// Clone returns a deep copy of p, or nil when p is nil.
func (p *Plan) Clone() *Plan {
	if p == nil {
		return nil
	}
	cp := &Plan{
		Summary:   p.Summary,
		Notes:     slices.Clone(p.Notes),
		Scenarios: make([]Scenario, len(p.Scenarios)),
	}
	for i, sc := range p.Scenarios {
		cp.Scenarios[i] = Scenario{
			ID:            sc.ID,
			Title:         sc.Title,
			Kind:          sc.Kind,
			Preconditions: slices.Clone(sc.Preconditions),
			Steps:         slices.Clone(sc.Steps),
			Expected:      slices.Clone(sc.Expected),
		}
	}
	return cp
}

// Equal reports whether p and other represent identical plans.
func (p *Plan) Equal(other *Plan) bool {
	if p == nil || other == nil {
		return p == other
	}
	if p.Summary != other.Summary || !slices.Equal(p.Notes, other.Notes) || len(p.Scenarios) != len(other.Scenarios) {
		return false
	}
	for i := range p.Scenarios {
		if !scenarioEqual(p.Scenarios[i], other.Scenarios[i]) {
			return false
		}
	}
	return true
}

func scenarioEqual(a, b Scenario) bool {
	if a.ID != b.ID || a.Title != b.Title || a.Kind != b.Kind {
		return false
	}
	if !slices.Equal(a.Preconditions, b.Preconditions) {
		return false
	}
	if !slices.Equal(a.Steps, b.Steps) {
		return false
	}
	return slices.Equal(a.Expected, b.Expected)
}

// Normalize trims whitespace, strips control characters on single-line fields,
// and drops empty optional note/precondition entries.
func (p *Plan) Normalize() {
	if p == nil {
		return
	}
	p.Summary = cleanLine(p.Summary)
	p.Notes = cleanLines(p.Notes)
	for i := range p.Scenarios {
		sc := &p.Scenarios[i]
		sc.ID = strings.TrimSpace(sc.ID)
		sc.Title = cleanLine(sc.Title)
		sc.Kind = strings.ToLower(strings.TrimSpace(sc.Kind))
		sc.Preconditions = cleanLines(sc.Preconditions)
		sc.Steps = cleanLines(sc.Steps)
		sc.Expected = cleanLines(sc.Expected)
	}
}

// Validate checks p's structure, IDs, bounds, and absence of credentials.
func (p Plan) Validate() error {
	var errs []error
	if strings.TrimSpace(p.Summary) == "" {
		errs = append(errs, errors.New("verification plan summary is required"))
	} else if len(p.Summary) > MaxSummaryBytes || hasControlRune(p.Summary) {
		errs = append(errs, fmt.Errorf("verification plan summary exceeds %d bytes or contains control characters", MaxSummaryBytes))
	} else if rules := secretscan.Found(p.Summary); len(rules) > 0 {
		errs = append(errs, fmt.Errorf("verification plan summary matched credential rule %s", rules[0]))
	}
	if len(p.Notes) > MaxNotes {
		errs = append(errs, fmt.Errorf("verification plan has %d notes; at most %d", len(p.Notes), MaxNotes))
	} else {
		for i, note := range p.Notes {
			if strings.TrimSpace(note) == "" || len(note) > MaxNoteBytes || hasControlRune(note) {
				errs = append(errs, fmt.Errorf("verification plan notes[%d] is empty, oversized, or contains control characters", i))
			} else if rules := secretscan.Found(note); len(rules) > 0 {
				errs = append(errs, fmt.Errorf("verification plan notes[%d] matched credential rule %s", i, rules[0]))
			}
		}
	}
	if len(p.Scenarios) == 0 || len(p.Scenarios) > MaxScenarios {
		errs = append(errs, fmt.Errorf("verification plan must have 1..%d scenarios, got %d", MaxScenarios, len(p.Scenarios)))
	} else {
		for i, sc := range p.Scenarios {
			errs = append(errs, validateScenario(i, sc)...)
		}
	}
	if raw, err := json.Marshal(p); err == nil && len(raw) > MaxPlanBytes {
		errs = append(errs, fmt.Errorf("verification plan is %d bytes; at most %d", len(raw), MaxPlanBytes))
	}
	if formatted := p.FormatText(); len(formatted) > MaxFormattedPlanBytes {
		errs = append(errs, fmt.Errorf("formatted verification plan is %d bytes; at most %d", len(formatted), MaxFormattedPlanBytes))
	}
	return errors.Join(errs...)
}

func validateScenario(i int, sc Scenario) []error {
	var errs []error
	wantID := fmt.Sprintf("V%d", i+1)
	if !scenarioIDPattern.MatchString(sc.ID) || sc.ID != wantID {
		errs = append(errs, fmt.Errorf("scenarios[%d].id must be sequential %q", i, wantID))
	}
	if strings.TrimSpace(sc.Title) == "" || len(sc.Title) > MaxTitleBytes || hasControlRune(sc.Title) {
		errs = append(errs, fmt.Errorf("scenarios[%d].title is empty, oversized, or contains control characters", i))
	} else if rules := secretscan.Found(sc.Title); len(rules) > 0 {
		errs = append(errs, fmt.Errorf("scenarios[%d].title matched credential rule %s", i, rules[0]))
	}
	if !slices.Contains(ValidScenarioKinds, sc.Kind) {
		errs = append(errs, fmt.Errorf("scenarios[%d].kind must be one of %v", i, ValidScenarioKinds))
	}
	if len(sc.Preconditions) > MaxPreconditions {
		errs = append(errs, fmt.Errorf("scenarios[%d] has %d preconditions; at most %d", i, len(sc.Preconditions), MaxPreconditions))
	} else {
		for j, pre := range sc.Preconditions {
			if strings.TrimSpace(pre) == "" || len(pre) > MaxPreconditionSize || hasControlRune(pre) {
				errs = append(errs, fmt.Errorf("scenarios[%d].preconditions[%d] is empty, oversized, or contains control characters", i, j))
			} else if rules := secretscan.Found(pre); len(rules) > 0 {
				errs = append(errs, fmt.Errorf("scenarios[%d].preconditions[%d] matched credential rule %s", i, j, rules[0]))
			}
		}
	}
	if len(sc.Steps) == 0 || len(sc.Steps) > MaxSteps {
		errs = append(errs, fmt.Errorf("scenarios[%d] must have 1..%d steps, got %d", i, MaxSteps, len(sc.Steps)))
	} else {
		for j, st := range sc.Steps {
			if strings.TrimSpace(st) == "" || len(st) > MaxStepBytes || hasControlRune(st) {
				errs = append(errs, fmt.Errorf("scenarios[%d].steps[%d] is empty, oversized, or contains control characters", i, j))
			} else if rules := secretscan.Found(st); len(rules) > 0 {
				errs = append(errs, fmt.Errorf("scenarios[%d].steps[%d] matched credential rule %s", i, j, rules[0]))
			}
		}
	}
	if len(sc.Expected) == 0 || len(sc.Expected) > MaxExpected {
		errs = append(errs, fmt.Errorf("scenarios[%d] must have 1..%d expected outcomes, got %d", i, MaxExpected, len(sc.Expected)))
	} else {
		for j, exp := range sc.Expected {
			if strings.TrimSpace(exp) == "" || len(exp) > MaxExpectedBytes || hasControlRune(exp) {
				errs = append(errs, fmt.Errorf("scenarios[%d].expected[%d] is empty, oversized, or contains control characters", i, j))
			} else if rules := secretscan.Found(exp); len(rules) > 0 {
				errs = append(errs, fmt.Errorf("scenarios[%d].expected[%d] matched credential rule %s", i, j, rules[0]))
			}
		}
	}
	return errs
}

// FormatText renders p as readable plain text suitable for approval notes and
// fenced prompt blocks.
func (p Plan) FormatText() string {
	var b strings.Builder
	if strings.TrimSpace(p.Summary) != "" {
		b.WriteString(strings.TrimSpace(p.Summary))
		b.WriteString("\n")
	}
	for _, sc := range p.Scenarios {
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		fmt.Fprintf(&b, "%s [%s]: %s\n", sc.ID, sc.Kind, sc.Title)
		if len(sc.Preconditions) > 0 {
			fmt.Fprintf(&b, "  Preconditions: %s\n", strings.Join(sc.Preconditions, "; "))
		}
		for i, st := range sc.Steps {
			fmt.Fprintf(&b, "  %d. %s\n", i+1, st)
		}
		for _, exp := range sc.Expected {
			fmt.Fprintf(&b, "  Expect: %s\n", exp)
		}
	}
	if len(p.Notes) > 0 {
		b.WriteString("\nNotes:\n")
		for _, n := range p.Notes {
			fmt.Fprintf(&b, "- %s\n", n)
		}
	}
	return strings.TrimSpace(b.String())
}

// CriterionVerdict is the blind verifier's judgment for one Scenario ID.
type CriterionVerdict struct {
	ID            string   `json:"id"`
	Status        string   `json:"status"` // passed, passed_with_deviation, failed, unverifiable
	Observed      string   `json:"observed"`
	Deviation     string   `json:"deviation,omitempty"`
	EvidenceFiles []string `json:"evidence_files,omitempty"`
	ExecutedFlow  string   `json:"executed_flow,omitempty"`
}

// ScreenshotMeta describes one captured verification screenshot relative to
// the task's verify artifact directory.
type ScreenshotMeta struct {
	Path       string `json:"path"`
	Label      string `json:"label,omitempty"`
	Criterion  string `json:"criterion,omitempty"`
	CapturedBy string `json:"captured_by,omitempty"` // "harness" or "maestro"
	SizeBytes  int64  `json:"size_bytes,omitempty"`
}

// ArtifactManifest records the relative paths of media and logs stored under
// `<state>/<task>/out/verify/`.
type ArtifactManifest struct {
	Video       string           `json:"video,omitempty"`
	VideoBytes  int64            `json:"video_bytes,omitempty"`
	Screenshots []ScreenshotMeta `json:"screenshots,omitempty"`
	Flows       []string         `json:"flows,omitempty"`
	HarnessLog  string           `json:"harness_log,omitempty"`
	StepsLog    string           `json:"steps_log,omitempty"`
}

// Result is the validated outcome of one UI verification run.
type Result struct {
	Provider           string             `json:"provider"`
	Platform           string             `json:"platform"`
	Phase              string             `json:"phase"`  // "verify" or "repro"
	Status             string             `json:"status"` // passed, passed_with_deviation, failed, unverifiable
	Summary            string             `json:"summary"`
	Criteria           []CriterionVerdict `json:"criteria,omitempty"`
	ReproReplayStatus  string             `json:"repro_replay_status,omitempty"`
	ReproReplaySummary string             `json:"repro_replay_summary,omitempty"`
	Artifacts          ArtifactManifest   `json:"artifacts,omitzero"`
	Warnings           []string           `json:"warnings,omitempty"`
	ModelID            string             `json:"model_id,omitempty"`
	ElapsedSeconds     float64            `json:"elapsed_seconds,omitempty"`
}

// Validate checks r's status, criterion verdicts, and relative artifact paths.
func (r Result) Validate() error {
	var errs []error
	if !slices.Contains(ValidStatuses, r.Status) {
		errs = append(errs, fmt.Errorf("result status must be one of %v", ValidStatuses))
	}
	seen := make(map[string]bool, len(r.Criteria))
	for i, c := range r.Criteria {
		if !scenarioIDPattern.MatchString(c.ID) {
			errs = append(errs, fmt.Errorf("criteria[%d].id must match %s", i, scenarioIDPattern))
		} else if seen[c.ID] {
			errs = append(errs, fmt.Errorf("criteria[%d].id duplicates an earlier entry", i))
		} else {
			seen[c.ID] = true
		}
		if !slices.Contains(ValidStatuses, c.Status) {
			errs = append(errs, fmt.Errorf("criteria[%d].status must be one of %v", i, ValidStatuses))
		}
		if c.Status == StatusPassedWithDeviation && strings.TrimSpace(c.Deviation) == "" {
			errs = append(errs, fmt.Errorf("criteria[%d] passed_with_deviation requires deviation explanation", i))
		}
		if len(c.EvidenceFiles) > MaxEvidenceFiles {
			errs = append(errs, fmt.Errorf("criteria[%d] has %d evidence files; at most %d", i, len(c.EvidenceFiles), MaxEvidenceFiles))
		}
		for j, ef := range c.EvidenceFiles {
			if !ValidArtifactRelPath(ef) {
				errs = append(errs, fmt.Errorf("criteria[%d].evidence_files[%d] is not a clean relative path", i, j))
			}
		}
		if c.ExecutedFlow != "" && !ValidArtifactRelPath(c.ExecutedFlow) {
			errs = append(errs, fmt.Errorf("criteria[%d].executed_flow is not a clean relative path", i))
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

// ValidArtifactRelPath reports whether rel is a clean, relative, traversal-free
// artifact path under a task's verify directory.
func ValidArtifactRelPath(rel string) bool {
	if strings.TrimSpace(rel) == "" || len(rel) > 256 || hasControlRune(rel) {
		return false
	}
	if strings.HasPrefix(rel, "/") || strings.HasPrefix(rel, "~") || strings.HasPrefix(rel, "-") || strings.Contains(rel, "\\") {
		return false
	}
	clean := path.Clean(rel)
	if clean != rel || clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return false
	}
	for _, seg := range strings.Split(clean, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

func cleanLine(s string) string {
	cleaned := strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' || r == '\t' {
			return ' '
		}
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
	return strings.Join(strings.Fields(cleaned), " ")
}

func cleanLines(items []string) []string {
	var out []string
	for _, item := range items {
		if c := cleanLine(item); c != "" {
			out = append(out, c)
		}
	}
	return out
}

func hasControlRune(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) {
			return true
		}
	}
	return false
}
