package uiverify

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"net/url"
	"strconv"
	"strings"

	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
)

// Bounds for declarative Playwright verification and reproduction flows,
// viewports, and allowed origins.
const (
	MaxPlaywrightFlowBytes = 64 * 1024
	MaxPlaywrightSteps     = 60
	MaxPlaywrightFieldLen  = 512
	MaxPlaywrightTimeoutMS = 60000
	MaxAllowedOrigins      = 64
	MinViewportDim         = 320
	MaxViewportWidth       = 3840
	MaxViewportHeight      = 2160
)

// ValidPlaywrightActions lists the declarative Playwright step actions allowed
// in flows. Arbitrary JS evaluation and host file upload actions are omitted.
var ValidPlaywrightActions = []string{
	"goto",
	"click",
	"fill",
	"type",
	"press",
	"select",
	"check",
	"uncheck",
	"hover",
	"wait_for",
	"expect_visible",
	"expect_hidden",
	"expect_text",
	"expect_url",
	"expect_no_console_errors",
	"expect_no_failed_requests",
	"screenshot",
}

// PlaywrightFlow is a pure-data declarative browser flow executed by the
// harness's built-in Playwright runner without evaluating LLM-authored scripts.
// SetupSteps, when present, run before Steps and must succeed (exit 0) on
// unpatched base_branch during bug reproduction; failures in SetupSteps exit
// with setup-failure status rather than confirming a Red bug assertion.
type PlaywrightFlow struct {
	URL        string           `json:"url,omitempty"`
	Viewport   string           `json:"viewport,omitempty"`
	SetupSteps []PlaywrightStep `json:"setup_steps,omitempty"`
	Steps      []PlaywrightStep `json:"steps"`
}

// PlaywrightLocator selects a DOM element using Playwright's preferred
// user-facing accessibility and test-ID locators.
type PlaywrightLocator struct {
	Role        string `json:"role,omitempty"`
	Name        string `json:"name,omitempty"`
	Exact       bool   `json:"exact,omitempty"`
	Label       string `json:"label,omitempty"`
	Placeholder string `json:"placeholder,omitempty"`
	Text        string `json:"text,omitempty"`
	TestID      string `json:"test_id,omitempty"`
	CSS         string `json:"css,omitempty"`
}

// PlaywrightStep describes a single deterministic browser action or assertion.
type PlaywrightStep struct {
	Action    string             `json:"action"`
	URL       string             `json:"url,omitempty"`
	Locator   *PlaywrightLocator `json:"locator,omitempty"`
	Value     string             `json:"value,omitempty"`
	Key       string             `json:"key,omitempty"`
	Text      string             `json:"text,omitempty"`
	Path      string             `json:"path,omitempty"`
	TimeoutMS int                `json:"timeout_ms,omitempty"`
}

// ValidViewport parses a "WxH" viewport string (for example "1280x720") and
// checks safe browser dimension bounds.
func ValidViewport(raw string) (width, height int, ok bool) {
	s := strings.ToLower(strings.TrimSpace(raw))
	wStr, hStr, found := strings.Cut(s, "x")
	if !found || strings.Contains(hStr, "x") {
		return 0, 0, false
	}
	w, err1 := strconv.Atoi(wStr)
	h, err2 := strconv.Atoi(hStr)
	if err1 != nil || err2 != nil {
		return 0, 0, false
	}
	if w < MinViewportDim || w > MaxViewportWidth || h < MinViewportDim || h > MaxViewportHeight {
		return 0, 0, false
	}
	return w, h, true
}

// NormalizeOrigin parses and normalizes an origin ("scheme://host[:port]"),
// rejecting userinfo, paths, queries, fragments, wildcards, non-HTTP(S)
// schemes, and link-local / cloud metadata addresses.
func NormalizeOrigin(raw string) (string, error) {
	if hasControlRune(raw) {
		return "", errors.New("origin must be a valid http(s) origin without control characters")
	}
	s := strings.TrimSpace(raw)
	if s == "" || strings.ContainsAny(s, " \t*\\") {
		return "", errors.New("origin must be a valid http(s) origin without wildcards, backslashes, or whitespace")
	}
	u, err := url.Parse(s)
	if err != nil {
		return "", errors.New("origin must be a valid URL")
	}
	if u.User != nil {
		return "", errors.New("origin must not contain credentials or userinfo")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", errors.New("origin scheme must be http or https")
	}
	if u.Host == "" || u.Hostname() == "" {
		return "", errors.New("origin host is required")
	}
	if (u.Path != "" && u.Path != "/") || u.ForceQuery || u.RawQuery != "" || u.Fragment != "" || strings.Contains(s, "#") {
		return "", errors.New("origin must not include a path, query, or fragment")
	}
	normHost, err := normalizeAndCheckHost(u.Hostname())
	if err != nil {
		return "", err
	}
	return canonicalOrigin(scheme, normHost, u.Port())
}

// ValidateOrigin validates a single allowed_origins config entry.
func ValidateOrigin(raw string) error {
	_, err := NormalizeOrigin(raw)
	return err
}

// OriginFromURL extracts the canonical origin ("scheme://host[:port]") from a
// full http(s) URL, rejecting userinfo and metadata hosts.
func OriginFromURL(raw string) (string, error) {
	if hasControlRune(raw) {
		return "", errors.New("URL contains control characters")
	}
	s := strings.TrimSpace(raw)
	if s == "" || strings.Contains(s, "\\") {
		return "", errors.New("URL is empty or contains disallowed characters")
	}
	u, err := url.Parse(s)
	if err != nil {
		return "", errors.New("invalid URL")
	}
	if u.User != nil {
		return "", errors.New("URL must not contain credentials or userinfo")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", errors.New("URL scheme must be http or https")
	}
	if u.Host == "" || u.Hostname() == "" {
		return "", errors.New("URL host is required")
	}
	normHost, err := normalizeAndCheckHost(u.Hostname())
	if err != nil {
		return "", err
	}
	return canonicalOrigin(scheme, normHost, u.Port())
}

// IsLoopbackHost reports whether host is localhost, 127.0.0.0/8, or ::1.
func IsLoopbackHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "localhost" {
		return true
	}
	addr, err := netip.ParseAddr(h)
	return err == nil && addr.IsLoopback()
}

// EffectiveAllowedOrigins returns the deduplicated set of canonical origins
// permitted during web verification (always including targetURL's origin when
// valid, plus any explicitly configured allowedOrigins).
func EffectiveAllowedOrigins(targetURL string, allowedOrigins []string) ([]string, error) {
	seen := make(map[string]bool, len(allowedOrigins)+1)
	var out []string
	if strings.TrimSpace(targetURL) != "" {
		orig, err := OriginFromURL(targetURL)
		if err != nil {
			return nil, fmt.Errorf("target url: %w", err)
		}
		seen[orig] = true
		out = append(out, orig)
	}
	for i, raw := range allowedOrigins {
		orig, err := NormalizeOrigin(raw)
		if err != nil {
			return nil, fmt.Errorf("allowed_origins[%d]: %w", i, err)
		}
		if !seen[orig] {
			seen[orig] = true
			out = append(out, orig)
		}
	}
	return out, nil
}

// URLAllowed reports whether rawURL is a clean relative path or an http(s) URL
// whose canonical origin is in allowedOrigins.
func URLAllowed(rawURL string, allowedOrigins []string) error {
	if hasControlRune(rawURL) {
		return errors.New("url contains control characters")
	}
	s := strings.TrimSpace(rawURL)
	if s == "" || strings.Contains(s, "\\") {
		return errors.New("url is empty or contains disallowed characters")
	}
	if strings.HasPrefix(s, "/") && !strings.HasPrefix(s, "//") {
		return nil
	}
	orig, err := OriginFromURL(s)
	if err != nil {
		return err
	}
	if len(allowedOrigins) == 0 {
		return nil
	}
	for _, allowed := range allowedOrigins {
		if orig == allowed {
			return nil
		}
	}
	return errors.New("origin is outside allowed origins")
}

// ParsePlaywrightFlow strictly decodes a declarative Playwright JSON flow,
// rejecting unknown fields and trailing data.
func ParsePlaywrightFlow(raw string) (PlaywrightFlow, error) {
	if len(raw) > MaxPlaywrightFlowBytes {
		return PlaywrightFlow{}, fmt.Errorf("playwright flow is %d bytes; at most %d", len(raw), MaxPlaywrightFlowBytes)
	}
	if strings.TrimSpace(raw) == "" {
		return PlaywrightFlow{}, errors.New("playwright flow is empty")
	}
	dec := json.NewDecoder(bytes.NewBufferString(raw))
	dec.DisallowUnknownFields()
	var flow PlaywrightFlow
	if err := dec.Decode(&flow); err != nil {
		return PlaywrightFlow{}, errors.New("parse playwright flow JSON: invalid JSON or unknown field")
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return PlaywrightFlow{}, errors.New("playwright flow JSON contains trailing data")
	}
	return flow, nil
}

// ValidatePlaywrightFlow validates a declarative Playwright JSON flow for
// structural safety, bounded fields, relative screenshot paths, and absence of
// credentials or metadata URLs.
func ValidatePlaywrightFlow(raw string) error {
	return ValidatePlaywrightFlowWithOrigins(raw, "", nil)
}

// ValidatePlaywrightFlowWithOrigins validates a declarative Playwright JSON
// flow and enforces origin confinement against targetURL + allowedOrigins when
// either is non-empty.
func ValidatePlaywrightFlowWithOrigins(raw, targetURL string, allowedOrigins []string) error {
	flow, err := ParsePlaywrightFlow(raw)
	if err != nil {
		return err
	}
	origins, err := EffectiveAllowedOrigins(targetURL, allowedOrigins)
	if err != nil {
		return err
	}
	if rules := secretscan.Found(raw); len(rules) > 0 {
		return fmt.Errorf("playwright flow matched credential rule %s", rules[0])
	}
	if err := scanPlaywrightFlowSecrets(flow); err != nil {
		return err
	}
	if flow.URL != "" {
		if err := URLAllowed(flow.URL, origins); err != nil {
			return fmt.Errorf("flow.url: %w", err)
		}
	}
	if flow.Viewport != "" {
		if _, _, ok := ValidViewport(flow.Viewport); !ok {
			return fmt.Errorf("flow.viewport must be WxH between %dx%d and %dx%d", MinViewportDim, MinViewportDim, MaxViewportWidth, MaxViewportHeight)
		}
	}
	totalSteps := len(flow.SetupSteps) + len(flow.Steps)
	if len(flow.Steps) == 0 || totalSteps > MaxPlaywrightSteps {
		return fmt.Errorf("playwright flow must have 1..%d steps (including setup_steps), got %d", MaxPlaywrightSteps, totalSteps)
	}
	for i, step := range flow.SetupSteps {
		if err := validatePlaywrightStep("setup_steps", i, step, origins); err != nil {
			return err
		}
	}
	for i, step := range flow.Steps {
		if err := validatePlaywrightStep("steps", i, step, origins); err != nil {
			return err
		}
	}
	return nil
}

// HasPlaywrightAssertion reports whether raw parses as a PlaywrightFlow whose
// Steps include at least one explicit assertion action (expect_*).
func HasPlaywrightAssertion(raw string) bool {
	flow, err := ParsePlaywrightFlow(raw)
	if err != nil {
		return false
	}
	for _, st := range flow.Steps {
		switch strings.TrimSpace(st.Action) {
		case "expect_visible", "expect_hidden", "expect_text", "expect_url", "expect_no_console_errors", "expect_no_failed_requests":
			return true
		}
	}
	return false
}

func validatePlaywrightStep(field string, idx int, step PlaywrightStep, origins []string) error {
	action := strings.TrimSpace(step.Action)
	if !containsString(ValidPlaywrightActions, action) {
		return fmt.Errorf("%s[%d].action is not an allowed Playwright action", field, idx)
	}
	if step.TimeoutMS < 0 || step.TimeoutMS > MaxPlaywrightTimeoutMS {
		return fmt.Errorf("%s[%d].timeout_ms %d must be between 0 and %d", field, idx, step.TimeoutMS, MaxPlaywrightTimeoutMS)
	}
	for name, val := range map[string]string{
		"value": step.Value,
		"key":   step.Key,
		"text":  step.Text,
	} {
		if len(val) > MaxPlaywrightFieldLen || hasControlRune(val) {
			return fmt.Errorf("%s[%d].%s exceeds %d bytes or contains control characters", field, idx, name, MaxPlaywrightFieldLen)
		}
	}
	if step.Locator != nil {
		if err := validatePlaywrightLocator(field, idx, *step.Locator); err != nil {
			return err
		}
	}
	switch action {
	case "goto":
		if err := URLAllowed(step.URL, origins); err != nil {
			return fmt.Errorf("%s[%d].url: %w", field, idx, err)
		}
	case "click", "hover", "check", "uncheck", "expect_visible", "expect_hidden":
		if step.Locator == nil {
			return fmt.Errorf("%s[%d] (%s) requires locator", field, idx, action)
		}
	case "fill", "type", "select":
		if step.Locator == nil {
			return fmt.Errorf("%s[%d] (%s) requires locator", field, idx, action)
		}
		if step.Value == "" && action == "select" {
			return fmt.Errorf("%s[%d] (select) requires value", field, idx)
		}
	case "press":
		if strings.TrimSpace(step.Key) == "" {
			return fmt.Errorf("%s[%d] (press) requires key", field, idx)
		}
	case "wait_for":
		if step.Locator == nil && strings.TrimSpace(step.Text) == "" && strings.TrimSpace(step.URL) == "" {
			return fmt.Errorf("%s[%d] (wait_for) requires locator, text, or url", field, idx)
		}
		if step.URL != "" && (hasControlRune(step.URL) || len(step.URL) > MaxPlaywrightFieldLen) {
			return fmt.Errorf("%s[%d].url exceeds %d bytes or contains control characters", field, idx, MaxPlaywrightFieldLen)
		}
	case "expect_text":
		if strings.TrimSpace(step.Text) == "" {
			return fmt.Errorf("%s[%d] (expect_text) requires text", field, idx)
		}
	case "expect_url":
		if strings.TrimSpace(step.URL) == "" || hasControlRune(step.URL) || len(step.URL) > MaxPlaywrightFieldLen {
			return fmt.Errorf("%s[%d] (expect_url) requires valid url substring", field, idx)
		}
	case "screenshot":
		if !ValidArtifactRelPath(step.Path) || !strings.HasSuffix(strings.ToLower(step.Path), ".png") {
			return fmt.Errorf("%s[%d].path must be a clean relative .png path", field, idx)
		}
	}
	return nil
}

func validatePlaywrightLocator(field string, idx int, loc PlaywrightLocator) error {
	strategies := 0
	for _, s := range []string{loc.Role, loc.Label, loc.Placeholder, loc.Text, loc.TestID, loc.CSS} {
		if strings.TrimSpace(s) != "" {
			strategies++
		}
	}
	if strategies != 1 {
		return fmt.Errorf("%s[%d].locator must set exactly one of role, label, placeholder, text, test_id, or css", field, idx)
	}
	for name, val := range map[string]string{
		"role":        loc.Role,
		"name":        loc.Name,
		"label":       loc.Label,
		"placeholder": loc.Placeholder,
		"text":        loc.Text,
		"test_id":     loc.TestID,
		"css":         loc.CSS,
	} {
		if len(val) > MaxPlaywrightFieldLen || hasControlRune(val) {
			return fmt.Errorf("%s[%d].locator.%s exceeds %d bytes or contains control characters", field, idx, name, MaxPlaywrightFieldLen)
		}
	}
	if loc.Name != "" && strings.TrimSpace(loc.Role) == "" {
		return fmt.Errorf("%s[%d].locator.name requires role", field, idx)
	}
	if strings.Contains(strings.ToLower(loc.CSS), "javascript:") {
		return fmt.Errorf("%s[%d].locator.css contains disallowed scheme", field, idx)
	}
	return nil
}

func canonicalOrigin(scheme, normHost, port string) (string, error) {
	normPort := ""
	if port != "" {
		p, err := strconv.ParseUint(port, 10, 16)
		if err != nil {
			return "", errors.New("port must be a decimal integer between 0 and 65535")
		}
		if !((scheme == "http" && p == 80) || (scheme == "https" && p == 443)) {
			normPort = strconv.FormatUint(p, 10)
		}
	}
	if normPort != "" {
		return scheme + "://" + normHost + ":" + normPort, nil
	}
	return scheme + "://" + normHost, nil
}

var awsIMDSv6Addr = netip.MustParseAddr("fd00:ec2::254")

// normalizeAndCheckHost normalizes host to a browser-consistent ASCII form
// (canonicalizing IP literals including IPv6 spellings and rejecting non-ASCII
// or non-LDH spellings that stdlib-only parsing cannot safely IDNA-normalize),
// then enforces cloud metadata, link-local, unspecified, and non-canonical
// numeric IPv4 rejections on that same normalized host.
func normalizeAndCheckHost(host string) (string, error) {
	raw := strings.ToLower(strings.TrimSpace(host))
	if raw == "" {
		return "", errors.New("host is required")
	}
	if addr, err := netip.ParseAddr(raw); err == nil {
		if addr.Zone() != "" {
			return "", errors.New("host must not include an IPv6 zone identifier")
		}
		unmapped := addr.Unmap()
		if unmapped.IsLinkLocalUnicast() || unmapped.IsLinkLocalMulticast() || unmapped.IsUnspecified() || unmapped.IsMulticast() {
			return "", errors.New("host is a disallowed link-local or unspecified address")
		}
		if unmapped == awsIMDSv6Addr {
			return "", errors.New("host is a disallowed cloud metadata address")
		}
		if addr.Is6() {
			return "[" + addr.String() + "]", nil
		}
		return addr.String(), nil
	}
	// Strip at most one trailing dot for FQDN classification while rejecting
	// multiple trailing dots, empty labels, or non-ASCII/non-LDH characters
	// that browsers normalize via UTS #46 / IDNA.
	if strings.HasPrefix(raw, ".") || strings.Contains(raw, "..") {
		return "", errors.New("host contains an invalid empty label")
	}
	h := strings.TrimSuffix(raw, ".")
	if h == "" {
		return "", errors.New("host is required")
	}
	for _, r := range h {
		if !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '.') {
			return "", errors.New("host must use canonical ASCII hostname characters")
		}
	}
	for _, label := range strings.Split(h, ".") {
		if label == "" || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return "", errors.New("host contains an invalid hostname label")
		}
	}
	switch h {
	case "metadata.google.internal", "metadata", "instance-data", "instance-data.ec2.internal":
		return "", errors.New("host is a disallowed cloud metadata host")
	}
	if addr, err := netip.ParseAddr(h); err == nil {
		// Reject dotted-quad IP with trailing dot (e.g., "169.254.169.254.")
		// as non-canonical so host classification and origin identity match.
		_ = addr
		return "", errors.New("host uses a disallowed non-canonical numeric IP form")
	}
	if looksLikeNumericIPv4Host(h) {
		return "", errors.New("host uses a disallowed non-canonical numeric IP form")
	}
	return raw, nil
}

// looksLikeNumericIPv4Host matches WHATWG URL "ends in a number" host forms
// (decimal integers, octal dotted quads, hex 0x..., and shorthand IPv4 forms
// like 169.254.43518 or 0xa9fea9fe) that browsers interpret as IPv4 addresses
// even though netip.ParseAddr rejects them.
func looksLikeNumericIPv4Host(host string) bool {
	parts := strings.Split(host, ".")
	last := parts[len(parts)-1]
	if last == "" {
		return false
	}
	if strings.HasPrefix(last, "0x") {
		for _, r := range last[2:] {
			if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f')) {
				return false
			}
		}
		return true
	}
	for _, r := range last {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func scanPlaywrightFlowSecrets(flow PlaywrightFlow) error {
	check := func(s string) error {
		if s == "" {
			return nil
		}
		if rules := secretscan.Found(s); len(rules) > 0 {
			return fmt.Errorf("playwright flow matched credential rule %s", rules[0])
		}
		return nil
	}
	for _, s := range []string{flow.URL, flow.Viewport} {
		if err := check(s); err != nil {
			return err
		}
	}
	scanSteps := func(steps []PlaywrightStep) error {
		for _, st := range steps {
			for _, s := range []string{st.Action, st.URL, st.Value, st.Key, st.Text, st.Path} {
				if err := check(s); err != nil {
					return err
				}
			}
			if st.Locator != nil {
				loc := st.Locator
				for _, s := range []string{loc.Role, loc.Name, loc.Label, loc.Placeholder, loc.Text, loc.TestID, loc.CSS} {
					if err := check(s); err != nil {
						return err
					}
				}
			}
		}
		return nil
	}
	if err := scanSteps(flow.SetupSteps); err != nil {
		return err
	}
	return scanSteps(flow.Steps)
}

func containsString(items []string, want string) bool {
	for _, s := range items {
		if s == want {
			return true
		}
	}
	return false
}
