package driver

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"

	_ "embed"
)

//go:embed playwright_replay.mjs
var playwrightReplayScript string

const (
	playwrightReplayInfraExitCode = 2
	maxBrowserDiagnosticsBytes    = 256 << 10
	defaultPlaywrightViewport     = "1280x720"
)

type playwrightProvider struct{}

var (
	_ Provider              = playwrightProvider{}
	_ originScopedValidator = playwrightProvider{}
)

func (playwrightProvider) Name() string {
	return uiverify.ProviderPlaywright
}

func (playwrightProvider) SupportsPlatform(platform string) bool {
	return strings.EqualFold(strings.TrimSpace(platform), uiverify.PlatformWeb)
}

func (playwrightProvider) Warmup(_ context.Context, _ SessionConfig, _ DeviceInfo) error {
	return ErrUnsupported
}

func (playwrightProvider) IsActionTool(toolName string) bool {
	name := strings.ToLower(strings.TrimSpace(toolName))
	if idx := strings.LastIndex(name, "/"); idx >= 0 {
		name = name[idx+1:]
	}
	if name == "call_mcp_tool" {
		return true
	}
	return strings.HasPrefix(name, "browser_")
}

func (playwrightProvider) FlowExtensions() []string {
	return []string{".pw.json"}
}

func (playwrightProvider) DefaultReproFlowFile() string {
	return "repro.pw.json"
}

func (playwrightProvider) ValidateFlow(raw string, _ bool) error {
	return uiverify.ValidatePlaywrightFlow(raw)
}

func (playwrightProvider) validateFlowForSession(raw string, cfg SessionConfig, dev DeviceInfo, _ bool) error {
	targetURL := resolvedTargetURL(dev, cfg.URL)
	if targetURL == "" {
		return uiverify.ValidatePlaywrightFlow(raw)
	}
	return uiverify.ValidatePlaywrightFlowWithOrigins(raw, targetURL, cfg.AllowedOrigins)
}

func (playwrightProvider) ReplayFlow(ctx context.Context, cfg SessionConfig, dev DeviceInfo, verifyDir, flowRelPath string, _ bool) ([]byte, error) {
	if !uiverify.ValidArtifactRelPath(flowRelPath) {
		return nil, fmt.Errorf("%w: invalid Playwright flow path", ErrReplayInfra)
	}
	root, err := os.OpenRoot(verifyDir)
	if err != nil {
		return nil, fmt.Errorf("%w: open verify directory: %w", ErrReplayInfra, err)
	}
	defer root.Close()

	data, err := root.ReadFile(flowRelPath)
	if err != nil {
		return nil, fmt.Errorf("%w: read Playwright flow %q: %w", ErrReplayInfra, flowRelPath, err)
	}

	targetURL := resolvedTargetURL(dev, cfg.URL)
	if targetURL == "" {
		return nil, fmt.Errorf("%w: missing resolved web target URL for Playwright replay", ErrReplayInfra)
	}
	if err := uiverify.ValidatePlaywrightFlowWithOrigins(string(data), targetURL, cfg.AllowedOrigins); err != nil {
		return nil, fmt.Errorf("%w: unsafe Playwright flow %q: %w", ErrReplayInfra, flowRelPath, err)
	}
	flow, err := uiverify.ParsePlaywrightFlow(string(data))
	if err != nil {
		return nil, fmt.Errorf("%w: parse Playwright flow %q: %w", ErrReplayInfra, flowRelPath, err)
	}
	allowedOrigins, err := uiverify.EffectiveAllowedOrigins(targetURL, cfg.AllowedOrigins)
	if err != nil {
		return nil, fmt.Errorf("%w: compute allowed origins: %w", ErrReplayInfra, err)
	}

	viewport := cmp.Or(strings.TrimSpace(flow.Viewport), strings.TrimSpace(cfg.Viewport), defaultPlaywrightViewport)

	scriptFile, err := os.CreateTemp("", "agy-pw-replay-*.mjs")
	if err != nil {
		return nil, fmt.Errorf("%w: create Playwright replay script: %w", ErrReplayInfra, err)
	}
	scriptPath := scriptFile.Name()
	defer os.Remove(scriptPath)
	if err := scriptFile.Chmod(layout.FileMode); err != nil {
		scriptFile.Close()
		return nil, fmt.Errorf("%w: chmod Playwright replay script: %w", ErrReplayInfra, err)
	}
	if _, err := scriptFile.WriteString(playwrightReplayScript); err != nil {
		scriptFile.Close()
		return nil, fmt.Errorf("%w: write Playwright replay script: %w", ErrReplayInfra, err)
	}
	if err := scriptFile.Close(); err != nil {
		return nil, fmt.Errorf("%w: close Playwright replay script: %w", ErrReplayInfra, err)
	}

	logsDir := filepath.Join(verifyDir, "logs")
	_ = os.MkdirAll(logsDir, layout.DirMode)
	diagPath := filepath.Join(logsDir, "browser-diagnostics.json")

	nodeBin := cmp.Or(strings.TrimSpace(cfg.NodeBin), "node")
	absFlow := filepath.Join(verifyDir, filepath.FromSlash(flowRelPath))
	env := []string{
		"AGY_TARGET_URL=" + targetURL,
		"AGY_ALLOWED_ORIGINS=" + strings.Join(allowedOrigins, ","),
		"AGY_VIEWPORT=" + viewport,
		"AGY_VERIFY_DIR=" + verifyDir,
		"AGY_DIAGNOSTICS_FILE=" + diagPath,
	}
	stdout, stderr, err := cfg.Exec(ctx, verifyDir, env, []string{nodeBin, scriptPath, absFlow})
	scrubBrowserDiagnostics(diagPath)

	combined := append(append([]byte(nil), stdout...), stderr...)
	if err != nil {
		if isPlaywrightReplayInfraErr(err) {
			return combined, fmt.Errorf("%w: playwright replay %s: %w", ErrReplayInfra, flowRelPath, err)
		}
		return combined, fmt.Errorf("playwright replay %s: %w", flowRelPath, err)
	}
	return combined, nil
}

func isPlaywrightReplayInfraErr(err error) bool {
	if errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission) {
		return true
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		code := exitErr.ExitCode()
		return code == playwrightReplayInfraExitCode || code < 0
	}
	type exitCoder interface {
		ExitCode() int
	}
	var coded exitCoder
	if errors.As(err, &coded) {
		code := coded.ExitCode()
		return code == playwrightReplayInfraExitCode || code < 0
	}
	return false
}

type browserDiagnostics struct {
	TargetURL       string                     `json:"target_url"`
	ConsoleErrors   []string                   `json:"console_errors"`
	PageErrors      []string                   `json:"page_errors"`
	FailedRequests  []browserRequestDiagnostic `json:"failed_requests"`
	BlockedRequests []browserRequestDiagnostic `json:"blocked_requests"`
}

type browserRequestDiagnostic struct {
	URL     string `json:"url"`
	Method  string `json:"method"`
	Status  int    `json:"status,omitempty"`
	Failure string `json:"failure,omitempty"`
}

// scrubBrowserDiagnostics reads, sanitizes, and atomically rewrites the
// diagnostics file written by playwright_replay.mjs, stripping URL query
// strings/userinfo and redacting any credential matches before the file can be
// served or inspected.
func scrubBrowserDiagnostics(path string) {
	info, err := os.Lstat(path)
	if err != nil || info.IsDir() {
		return
	}
	if info.Mode()&os.ModeSymlink != 0 {
		_ = os.Remove(path)
		return
	}
	if info.Size() > maxBrowserDiagnosticsBytes*4 {
		_ = os.Remove(path)
		return
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return
	}
	var diag browserDiagnostics
	if err := json.Unmarshal(raw, &diag); err != nil {
		_ = os.Remove(path)
		return
	}
	diag.TargetURL = scrubDiagURL(diag.TargetURL)
	for i := range diag.ConsoleErrors {
		diag.ConsoleErrors[i] = scrubLogText(diag.ConsoleErrors[i])
	}
	for i := range diag.PageErrors {
		diag.PageErrors[i] = scrubLogText(diag.PageErrors[i])
	}
	for i := range diag.FailedRequests {
		diag.FailedRequests[i].URL = scrubDiagURL(diag.FailedRequests[i].URL)
		diag.FailedRequests[i].Failure = scrubLogText(diag.FailedRequests[i].Failure)
	}
	for i := range diag.BlockedRequests {
		diag.BlockedRequests[i].URL = scrubDiagURL(diag.BlockedRequests[i].URL)
		diag.BlockedRequests[i].Failure = scrubLogText(diag.BlockedRequests[i].Failure)
	}
	out, ok := marshalBoundedDiagnostics(diag, maxBrowserDiagnosticsBytes)
	if !ok {
		_ = os.Remove(path)
		return
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".browser-diagnostics-*.tmp")
	if err != nil {
		_ = os.Remove(path)
		return
	}
	tmpPath := tmp.Name()
	if err := tmp.Chmod(layout.FileMode); err != nil {
		tmp.Close()
		_ = os.Remove(tmpPath)
		return
	}
	if _, err := tmp.Write(out); err != nil {
		tmp.Close()
		_ = os.Remove(tmpPath)
		return
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
	}
}

func marshalBoundedDiagnostics(diag browserDiagnostics, limit int) ([]byte, bool) {
	encode := func(d browserDiagnostics) ([]byte, bool) {
		b, err := json.MarshalIndent(d, "", "  ")
		if err != nil {
			return nil, false
		}
		b = append(b, '\n')
		return b, true
	}
	out, ok := encode(diag)
	if !ok {
		return nil, false
	}
	for len(out) > limit {
		switch {
		case len(diag.ConsoleErrors) > 0:
			diag.ConsoleErrors = diag.ConsoleErrors[:len(diag.ConsoleErrors)/2]
		case len(diag.PageErrors) > 0:
			diag.PageErrors = diag.PageErrors[:len(diag.PageErrors)/2]
		case len(diag.FailedRequests) > 0:
			diag.FailedRequests = diag.FailedRequests[:len(diag.FailedRequests)/2]
		case len(diag.BlockedRequests) > 0:
			diag.BlockedRequests = diag.BlockedRequests[:len(diag.BlockedRequests)/2]
		default:
			return nil, false
		}
		out, ok = encode(diag)
		if !ok {
			return nil, false
		}
	}
	return out, true
}

func scrubDiagURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if u, err := url.Parse(raw); err == nil && u.Scheme != "" && u.Host != "" {
		u.User = nil
		u.RawQuery = ""
		u.Fragment = ""
		raw = u.String()
	} else {
		if idx := strings.IndexAny(raw, "?#"); idx >= 0 {
			raw = raw[:idx]
		}
	}
	return scrubLogText(raw)
}

func (playwrightProvider) PromptHints() PromptHints {
	return PromptHints{
		VerifyEvidence: `- Use Playwright MCP ` + "`browser_snapshot`" + ` to inspect the accessibility tree, ` + "`browser_take_screenshot`" + ` to save PNG evidence files inside your working directory (for example ` + "`v1-home.png`" + `), and cite those exact relative filenames in ` + "`evidence_files`" + `.
   - Call ` + "`read_file`" + ` on your saved ` + "`.png`" + ` files to visually inspect layout, alignment, colors, and responsive rendering, and inspect ` + "`browser_console_messages`" + ` and ` + "`browser_network_requests`" + ` to catch runtime errors or 5xx API failures.`,
		VerifyTargetNote: `Navigate to ` + "`{{TARGET_URL}}`" + ` using ` + "`browser_navigate`" + `. Stay strictly within the configured allowed origins and never navigate to external sites or cloud metadata endpoints.`,
		ReproEvidence:    `navigate to ` + "`{{TARGET_URL}}`" + ` via ` + "`browser_navigate`" + `, capture ` + "`repro-bug.png`" + ` via ` + "`browser_take_screenshot`" + `, visually inspect it with ` + "`read_file`" + `, and check ` + "`browser_console_messages`" + ` and ` + "`browser_network_requests`" + ` for errors.`,
		ReproFlowRules: `Produce a deterministic, pure-data Playwright JSON flow in ` + "`flow_yaml`" + ` (saved as ` + "`repro.pw.json`" + `—NOT JavaScript) that asserts the EXPECTED (fixed) behavior:
   - Schema: ` + "`{\"url\": \"/\", \"viewport\": \"1280x720\", \"steps\": [...]}`" + ` using only actions ` + "`goto`" + `, ` + "`click`" + `, ` + "`fill`" + `, ` + "`type`" + `, ` + "`press`" + `, ` + "`select`" + `, ` + "`check`" + `, ` + "`uncheck`" + `, ` + "`hover`" + `, ` + "`wait_for`" + `, ` + "`expect_visible`" + `, ` + "`expect_hidden`" + `, ` + "`expect_text`" + `, ` + "`expect_url`" + `, ` + "`expect_no_console_errors`" + `, ` + "`expect_no_failed_requests`" + `, or ` + "`screenshot`" + ` (using ` + "`path`" + `).
   - Prefer semantic locators (` + "`{\"role\": \"button\", \"name\": \"Submit\"}`" + `, ` + "`{\"label\": \"Email\"}`" + `, ` + "`{\"placeholder\": \"...\"}`" + `, ` + "`{\"text\": \"...\"}`" + `, ` + "`{\"test_id\": \"...\"}`" + `) over brittle CSS selectors.
   - When the bug is present on unpatched ` + "`base_branch`" + `, replaying ` + "`repro.pw.json`" + ` MUST FAIL (exit 1 / Red). Once fixed, the same ` + "`repro.pw.json`" + ` should PASS (exit 0 / Green).
   - NEVER emit JavaScript code, ` + "`page.evaluate`" + `, or URLs outside allowed origins.`,
		ReproTargetNote: `Target web app URL is ` + "`{{TARGET_URL}}`" + `. Navigate there using ` + "`browser_navigate`" + ` and stay strictly within the configured allowed origins.`,
	}
}
