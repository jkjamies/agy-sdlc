package repoconfig

import (
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
)

// Defaults and bounds for per-repository UI verification configuration.
const (
	DefaultVerifyModel   = DefaultModel
	DefaultVerifyFixes   = 1
	MinVerifyFixes       = 0
	MaxVerifyFixes       = 5
	DefaultVerifyTimeout = Duration(uiverify.DefaultTimeout)
)

// UIVerifyConfig configures optional post-edit UI verification for one target
// repository in ~/.agy-sdlc/orchestrator.json. Target repositories never
// change.
type UIVerifyConfig struct {
	// Provider names the UI driver ("off", "maestro", or "playwright").
	Provider string `json:"provider,omitempty"`
	// Mode controls failure handling ("off", "advisory", or "gate"). Empty
	// inherits the global default_mode ("gate" by default).
	Mode string `json:"mode,omitempty"`
	// Platform names the target surface ("ios", "android", or "web").
	Platform string `json:"platform,omitempty"`
	// AppID is the iOS bundle identifier or Android package name (required for
	// mobile platforms).
	AppID string `json:"app_id,omitempty"`
	// URL is the target web URL (required for web platform).
	URL string `json:"url,omitempty"`
	// Device optionally names the iOS Simulator (name or UDID) or Android
	// AVD/serial to use or boot. Empty reuses the first booted device.
	Device string `json:"device,omitempty"`
	// MCPServer optionally overrides the global verifier MCP server name.
	MCPServer string `json:"mcp_server,omitempty"`
	// Build, Install, Start, ReadyCheck, and Teardown are strict argv lists
	// executed by the harness without a shell.
	Build      []Command `json:"build,omitempty"`
	Install    []Command `json:"install,omitempty"`
	Start      []Command `json:"start,omitempty"`
	ReadyCheck []Command `json:"ready_check,omitempty"`
	Teardown   []Command `json:"teardown,omitempty"`
	// RecordVideo overrides the global record_video setting when non-nil.
	RecordVideo *bool `json:"record_video,omitempty"`
	// AllowRunScript allows Maestro runScript commands in flows (false by default).
	AllowRunScript bool `json:"allow_run_script,omitempty"`
	// StrictDeviations holds the PR as a draft whenever a criterion ends in
	// passed_with_deviation instead of proceeding with a PR callout.
	StrictDeviations bool `json:"strict_deviations,omitempty"`
	// ReproduceBugs enables opt-in pre-planning bug reproduction on clean
	// base_branch for bugfix tickets before planning begins (false by default).
	ReproduceBugs bool `json:"reproduce_bugs,omitempty"`
	// MaxVerifyFixes bounds coding fix rounds triggered by failed UI
	// verification (nil means DefaultVerifyFixes = 1; 0 disables fix rounds).
	MaxVerifyFixes *int `json:"max_verify_fixes,omitempty"`
	// Timeout bounds the full UI verification session (default 15m).
	Timeout Duration `json:"timeout,omitempty"`
	// Model optionally overrides the verifier model for this repository.
	Model string `json:"model,omitempty"`
}

// Enabled reports whether UI verification is active for this repository.
func (u *UIVerifyConfig) Enabled() bool {
	if u == nil {
		return false
	}
	p := strings.TrimSpace(u.Provider)
	if p == "" || p == uiverify.ProviderOff {
		return false
	}
	return strings.TrimSpace(u.Mode) != uiverify.ModeOff
}

// ReproEnabled reports whether pre-planning bug reproduction is enabled for
// this repository.
func (u *UIVerifyConfig) ReproEnabled() bool {
	return u.Enabled() && u.ReproduceBugs
}

// EffectiveMode returns u.Mode, or fallback (default "gate") when unset.
func (u *UIVerifyConfig) EffectiveMode(fallback string) string {
	if u == nil || !u.Enabled() {
		return uiverify.ModeOff
	}
	if m := strings.TrimSpace(u.Mode); m != "" {
		return m
	}
	if fallback != "" {
		return fallback
	}
	return uiverify.ModeGate
}

// VerifyFixes returns MaxVerifyFixes, or DefaultVerifyFixes (1) when unset.
func (u *UIVerifyConfig) VerifyFixes() int {
	if u != nil && u.MaxVerifyFixes != nil {
		return *u.MaxVerifyFixes
	}
	return DefaultVerifyFixes
}

// EffectiveTimeout returns u.Timeout, or fallback (default 15m) when zero.
func (u *UIVerifyConfig) EffectiveTimeout(fallback time.Duration) time.Duration {
	if u != nil && u.Timeout > 0 {
		return time.Duration(u.Timeout)
	}
	if fallback > 0 {
		return fallback
	}
	return uiverify.DefaultTimeout
}

// Clone returns a deep copy of u, or nil when u is nil.
func (u *UIVerifyConfig) Clone() *UIVerifyConfig {
	if u == nil {
		return nil
	}
	cp := *u
	cp.Build = cloneCommands(u.Build)
	cp.Install = cloneCommands(u.Install)
	cp.Start = cloneCommands(u.Start)
	cp.ReadyCheck = cloneCommands(u.ReadyCheck)
	cp.Teardown = cloneCommands(u.Teardown)
	if u.RecordVideo != nil {
		v := *u.RecordVideo
		cp.RecordVideo = &v
	}
	if u.MaxVerifyFixes != nil {
		v := *u.MaxVerifyFixes
		cp.MaxVerifyFixes = &v
	}
	return &cp
}

func cloneCommands(cmds []Command) []Command {
	if len(cmds) == 0 {
		return nil
	}
	out := make([]Command, len(cmds))
	for i, c := range cmds {
		out[i] = slices.Clone(c)
	}
	return out
}

// Validate checks u's provider, platform, commands, and bounds.
func (u *UIVerifyConfig) Validate() error {
	if u == nil {
		return nil
	}
	var errs []error
	if u.Provider != "" && !slices.Contains(uiverify.ValidProviders, u.Provider) {
		errs = append(errs, fmt.Errorf("provider %q must be one of %v", u.Provider, uiverify.ValidProviders))
	}
	if u.Mode != "" && !slices.Contains(uiverify.ValidModes, u.Mode) {
		errs = append(errs, fmt.Errorf("mode %q must be one of %v", u.Mode, uiverify.ValidModes))
	}
	if u.Platform != "" && !slices.Contains(uiverify.ValidPlatforms, u.Platform) {
		errs = append(errs, fmt.Errorf("platform %q must be one of %v", u.Platform, uiverify.ValidPlatforms))
	}
	if u.MCPServer != "" && !uiverify.ValidMCPServer(u.MCPServer) {
		errs = append(errs, fmt.Errorf("mcp_server %q is not a valid MCP server name", u.MCPServer))
	}
	if u.Device != "" && (len(u.Device) > 128 || strings.ContainsFunc(u.Device, unicode.IsControl)) {
		errs = append(errs, fmt.Errorf("device %q must be at most 128 printable characters", u.Device))
	}
	if u.MaxVerifyFixes != nil {
		if n := *u.MaxVerifyFixes; n < MinVerifyFixes || n > MaxVerifyFixes {
			errs = append(errs, fmt.Errorf("max_verify_fixes %d must be between %d and %d", n, MinVerifyFixes, MaxVerifyFixes))
		}
	}
	if d := time.Duration(u.Timeout); d != 0 && (d < uiverify.MinTimeout || d > uiverify.MaxTimeout) {
		errs = append(errs, fmt.Errorf("timeout %s must be between %s and %s", d, uiverify.MinTimeout, uiverify.MaxTimeout))
	}
	if u.Model != "" && !ValidModel(u.Model) {
		errs = append(errs, fmt.Errorf("model %q isn't a model's name, such as %s", u.Model, DefaultVerifyModel))
	}
	validateCommandList(&errs, "build", u.Build)
	validateCommandList(&errs, "install", u.Install)
	validateCommandList(&errs, "start", u.Start)
	validateCommandList(&errs, "ready_check", u.ReadyCheck)
	validateCommandList(&errs, "teardown", u.Teardown)
	if u.URL != "" {
		if err := validateVerifyURL(u.URL); err != nil {
			errs = append(errs, fmt.Errorf("url: %w", err))
		}
	}
	if u.AppID != "" && (len(u.AppID) > 200 || strings.ContainsFunc(u.AppID, unicode.IsControl) || strings.ContainsAny(u.AppID, " \t")) {
		errs = append(errs, fmt.Errorf("app_id %q must be a non-whitespace identifier", u.AppID))
	}

	if u.Enabled() {
		if u.Platform == "" {
			errs = append(errs, errors.New("platform is required when ui_verify is enabled"))
		}
		if u.Provider == uiverify.ProviderPlaywright && u.Platform != "" && u.Platform != uiverify.PlatformWeb {
			errs = append(errs, fmt.Errorf("provider %q only supports platform %q, got %q", u.Provider, uiverify.PlatformWeb, u.Platform))
		}
		switch u.Platform {
		case uiverify.PlatformIOS, uiverify.PlatformAndroid:
			if strings.TrimSpace(u.AppID) == "" {
				errs = append(errs, fmt.Errorf("app_id is required for platform %q", u.Platform))
			}
		case uiverify.PlatformWeb:
			if strings.TrimSpace(u.URL) == "" {
				errs = append(errs, errors.New("url is required for platform \"web\""))
			}
		}
	}
	return errors.Join(errs...)
}

func validateCommandList(errs *[]error, field string, cmds []Command) {
	for i, cmd := range cmds {
		if len(cmd) == 0 || strings.TrimSpace(cmd[0]) == "" {
			*errs = append(*errs, fmt.Errorf("%s[%d] needs a command", field, i))
		}
	}
}

func validateVerifyURL(raw string) error {
	if CredentialedURL(raw) {
		return errors.New("must hold no credentials or userinfo")
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return err
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return fmt.Errorf("scheme %q must be http or https", parsed.Scheme)
	}
	if parsed.Host == "" {
		return errors.New("host is required")
	}
	return nil
}
