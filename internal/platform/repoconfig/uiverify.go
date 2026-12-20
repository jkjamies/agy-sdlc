package repoconfig

import (
	"errors"
	"fmt"
	"net/url"
	"path"
	"path/filepath"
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
	// URL is the target web URL (required for web platform). Use port 0
	// (for example http://127.0.0.1:0) to allocate a free ephemeral loopback
	// port per verification session ($AGY_TARGET_PORT / $AGY_TARGET_URL).
	URL string `json:"url,omitempty"`
	// AllowedOrigins lists additional http(s) origins permitted during web
	// verification beyond URL's own origin (SSRF defense).
	AllowedOrigins []string `json:"allowed_origins,omitempty"`
	// Viewport optionally sets the web browser viewport ("WxH", e.g. "1280x720").
	Viewport string `json:"viewport,omitempty"`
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
	// UIPaths optionally lists repo-relative path globs (for example "web/",
	// "**/*.tsx", "src/components/*.vue") identifying user-visible UI files.
	// When set, PR fix rounds (KindResolve) whose diff touches only non-UI
	// paths skip re-running UI verification. Unset means always eligible.
	UIPaths []string `json:"ui_paths,omitempty"`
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

// MatchesAnyUIPath reports whether any repo-relative path in files matches
// u.UIPaths. When u is nil or u.UIPaths is empty, it returns true so
// verification remains eligible by default.
func (u *UIVerifyConfig) MatchesAnyUIPath(files []string) bool {
	if u == nil || len(u.UIPaths) == 0 {
		return true
	}
	for _, f := range files {
		clean := strings.ToLower(filepath.ToSlash(strings.TrimPrefix(strings.TrimSpace(f), "./")))
		if clean == "" {
			continue
		}
		for _, raw := range u.UIPaths {
			pat := strings.ToLower(filepath.ToSlash(strings.TrimPrefix(strings.TrimSpace(raw), "./")))
			if matchUIPath(pat, clean) {
				return true
			}
		}
	}
	return false
}

func matchUIPath(pattern, p string) bool {
	if pattern == "" || p == "" {
		return false
	}
	dirPrefix := strings.HasSuffix(pattern, "/")
	if dirPrefix && !strings.Contains(pattern, "**") && !strings.ContainsAny(pattern, "*?[") {
		return strings.HasPrefix(p, pattern)
	}
	if !dirPrefix && !strings.Contains(pattern, "**") {
		if strings.ContainsAny(pattern, "*?[") {
			ok, err := path.Match(pattern, p)
			return err == nil && ok
		}
		return p == pattern
	}
	patTrim := strings.TrimSuffix(pattern, "/")
	patSegs := strings.Split(patTrim, "/")
	pathSegs := strings.Split(p, "/")
	if dirPrefix {
		// Directory prefix pattern like "packages/**/ui/" matches any file inside a matching dir prefix.
		if len(pathSegs) < 2 {
			return false
		}
		for end := 1; end < len(pathSegs); end++ {
			if matchSegments(patSegs, pathSegs[:end]) {
				return true
			}
		}
		return false
	}
	return matchSegments(patSegs, pathSegs)
}

func matchSegments(patSegs, pathSegs []string) bool {
	pi, si := 0, 0
	starPat, starPath := -1, -1
	for si < len(pathSegs) {
		if pi < len(patSegs) && patSegs[pi] == "**" {
			starPat = pi
			starPath = si
			pi++
			continue
		}
		if pi < len(patSegs) {
			if ok, err := path.Match(patSegs[pi], pathSegs[si]); err == nil && ok {
				pi++
				si++
				continue
			}
		}
		if starPat >= 0 {
			pi = starPat + 1
			starPath++
			si = starPath
			continue
		}
		return false
	}
	for pi < len(patSegs) && patSegs[pi] == "**" {
		pi++
	}
	return pi == len(patSegs)
}

// Clone returns a deep copy of u, or nil when u is nil.
func (u *UIVerifyConfig) Clone() *UIVerifyConfig {
	if u == nil {
		return nil
	}
	cp := *u
	cp.AllowedOrigins = slices.Clone(u.AllowedOrigins)
	cp.UIPaths = slices.Clone(u.UIPaths)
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
		errs = append(errs, fmt.Errorf("provider must be one of %v", uiverify.ValidProviders))
	}
	if u.Mode != "" && !slices.Contains(uiverify.ValidModes, u.Mode) {
		errs = append(errs, fmt.Errorf("mode must be one of %v", uiverify.ValidModes))
	}
	if u.Platform != "" && !slices.Contains(uiverify.ValidPlatforms, u.Platform) {
		errs = append(errs, fmt.Errorf("platform must be one of %v", uiverify.ValidPlatforms))
	}
	if u.MCPServer != "" && !uiverify.ValidMCPServer(u.MCPServer) {
		errs = append(errs, errors.New("mcp_server is not a valid MCP server name"))
	}
	if u.Device != "" && (len(u.Device) > 128 || strings.ContainsFunc(u.Device, unicode.IsControl)) {
		errs = append(errs, errors.New("device must be at most 128 printable characters"))
	}
	if u.Viewport != "" {
		if _, _, ok := uiverify.ValidViewport(u.Viewport); !ok {
			errs = append(errs, fmt.Errorf("viewport must be WxH between %dx%d and %dx%d", uiverify.MinViewportDim, uiverify.MinViewportDim, uiverify.MaxViewportWidth, uiverify.MaxViewportHeight))
		}
	}
	if len(u.AllowedOrigins) > uiverify.MaxAllowedOrigins {
		errs = append(errs, fmt.Errorf("allowed_origins has %d entries; at most %d", len(u.AllowedOrigins), uiverify.MaxAllowedOrigins))
	} else {
		seen := make(map[string]bool, len(u.AllowedOrigins))
		for i, raw := range u.AllowedOrigins {
			norm, err := uiverify.NormalizeOrigin(raw)
			if err != nil {
				errs = append(errs, fmt.Errorf("allowed_origins[%d]: %w", i, err))
				continue
			}
			if seen[norm] {
				errs = append(errs, fmt.Errorf("allowed_origins[%d] duplicates an earlier entry", i))
			}
			seen[norm] = true
		}
	}
	for i, raw := range u.UIPaths {
		if err := validateUIPathPattern(raw); err != nil {
			errs = append(errs, fmt.Errorf("ui_paths[%d]: %w", i, err))
		}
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
		errs = append(errs, fmt.Errorf("model isn't a valid model name, such as %s", DefaultVerifyModel))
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
		errs = append(errs, errors.New("app_id must be a non-whitespace identifier"))
	}

	if u.Enabled() {
		if u.Platform == "" {
			errs = append(errs, errors.New("platform is required when ui_verify is enabled"))
		}
		if u.Provider == uiverify.ProviderPlaywright && u.Platform != "" && u.Platform != uiverify.PlatformWeb {
			errs = append(errs, fmt.Errorf("provider %q only supports platform %q", uiverify.ProviderPlaywright, uiverify.PlatformWeb))
		}
		if u.Provider == uiverify.ProviderMaestro && u.Platform == uiverify.PlatformWeb {
			errs = append(errs, fmt.Errorf("provider %q only supports mobile platforms (ios, android)", uiverify.ProviderMaestro))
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

func validateUIPathPattern(raw string) error {
	p := strings.TrimSpace(raw)
	if p == "" {
		return errors.New("must not be empty")
	}
	if len(p) > 256 || strings.ContainsFunc(p, unicode.IsControl) {
		return errors.New("must be at most 256 printable characters")
	}
	if strings.Contains(p, "\\") || strings.HasPrefix(p, "/") {
		return errors.New("must be a relative slash-separated pattern")
	}
	for _, seg := range strings.Split(strings.TrimSuffix(p, "/"), "/") {
		if seg == ".." {
			return errors.New("must not contain '..'")
		}
	}
	check := strings.TrimPrefix(p, "**/")
	check = strings.TrimSuffix(check, "/")
	if check == "" {
		return errors.New("must name a path or glob")
	}
	if _, err := path.Match(check, "a"); err != nil {
		return fmt.Errorf("invalid glob syntax: %w", err)
	}
	return nil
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
	// Normalize $AGY_TARGET_PORT / ${AGY_TARGET_PORT} placeholder only when it
	// occupies the entire authority port token, so config like
	// "http://127.0.0.1:$AGY_TARGET_PORT" validates while partial port tokens
	// like "${AGY_TARGET_PORT}1" are rejected.
	check, err := substitutePortPlaceholder(raw)
	if err != nil {
		return err
	}
	parsed, err := url.Parse(check)
	if err != nil {
		return errors.New("must be a valid URL")
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return errors.New("scheme must be http or https")
	}
	if parsed.Host == "" {
		return errors.New("host is required")
	}
	if _, err := uiverify.OriginFromURL(check); err != nil {
		return err
	}
	return nil
}

func hasPortPlaceholder(s string) bool {
	return strings.Contains(s, "$AGY_TARGET_PORT") || strings.Contains(s, "${AGY_TARGET_PORT}")
}

func substitutePortPlaceholder(raw string) (string, error) {
	if !hasPortPlaceholder(raw) {
		return raw, nil
	}
	scheme, rest, ok := strings.Cut(raw, "://")
	if !ok {
		return "", errors.New("must be a valid URL")
	}
	authority := rest
	suffix := ""
	if idx := strings.IndexAny(rest, "/?#"); idx >= 0 {
		authority = rest[:idx]
		suffix = rest[idx:]
	}
	var host, port string
	if strings.HasPrefix(authority, "[") {
		end := strings.Index(authority, "]")
		if end < 0 || end+1 >= len(authority) || authority[end+1] != ':' {
			return "", errors.New("AGY_TARGET_PORT placeholder must occupy the entire URL port")
		}
		host = authority[:end+1]
		port = authority[end+2:]
	} else {
		colon := strings.LastIndex(authority, ":")
		if colon <= 0 {
			return "", errors.New("AGY_TARGET_PORT placeholder must occupy the entire URL port")
		}
		host = authority[:colon]
		port = authority[colon+1:]
	}
	if port != "$AGY_TARGET_PORT" && port != "${AGY_TARGET_PORT}" {
		return "", errors.New("AGY_TARGET_PORT placeholder must occupy the entire URL port")
	}
	if hasPortPlaceholder(host) || hasPortPlaceholder(suffix) {
		return "", errors.New("AGY_TARGET_PORT placeholder must occupy the entire URL port")
	}
	return scheme + "://" + host + ":0" + suffix, nil
}
