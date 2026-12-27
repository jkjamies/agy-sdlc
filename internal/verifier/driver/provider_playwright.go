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
	"regexp"
	"strings"

	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"

	_ "embed"
)

//go:embed playwright_replay.mjs
var playwrightReplayScript string

const (
	playwrightReplayRedExitCode         = 1
	playwrightReplaySetupFailedExitCode = 3
	maxBrowserDiagnosticsBytes          = 256 << 10
	defaultPlaywrightViewport           = "1280x720"
)

type playwrightProvider struct{}

type reproFlowNormalizer interface {
	normalizeReproFlow(raw string, cfg SessionConfig, dev DeviceInfo) string
}

var (
	_ Provider              = playwrightProvider{}
	_ originScopedValidator = playwrightProvider{}
	_ reproFlowNormalizer   = playwrightProvider{}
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

func (playwrightProvider) normalizeReproFlow(raw string, cfg SessionConfig, dev DeviceInfo) string {
	targetURL := resolvedTargetURL(dev, cfg.URL)
	if targetURL == "" {
		return raw
	}
	targetOrigin, err := uiverify.OriginFromURL(targetURL)
	if err != nil {
		return raw
	}
	flow, err := uiverify.ParsePlaywrightFlow(raw)
	if err != nil {
		return raw
	}
	changed := false
	if rel, ok := relativizeTargetOriginURL(flow.URL, targetOrigin); ok {
		flow.URL = rel
		changed = true
	}
	relativizeSteps := func(steps []uiverify.PlaywrightStep) {
		for i := range steps {
			switch steps[i].Action {
			case "goto", "expect_url", "wait_for":
				if rel, ok := relativizeTargetOriginURL(steps[i].URL, targetOrigin); ok {
					steps[i].URL = rel
					changed = true
				}
			}
		}
	}
	relativizeSteps(flow.SetupSteps)
	relativizeSteps(flow.Steps)
	if !changed {
		return raw
	}
	out, err := json.Marshal(flow)
	if err != nil {
		return raw
	}
	return string(out)
}

func relativizeTargetOriginURL(rawURL, targetOrigin string) (string, bool) {
	s := strings.TrimSpace(rawURL)
	if s == "" || strings.HasPrefix(s, "/") {
		return "", false
	}
	orig, err := uiverify.OriginFromURL(s)
	if err != nil || orig != targetOrigin {
		return "", false
	}
	u, err := url.Parse(s)
	if err != nil {
		return "", false
	}
	rel := u.RequestURI()
	if rel == "" {
		rel = "/"
	}
	if frag := u.EscapedFragment(); frag != "" {
		rel += "#" + frag
	}
	return rel, true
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

	// Stage the replay script, the exact validated flow snapshot, and raw
	// diagnostics in a private 0700 directory so Node never reads a modified
	// flow and unscrubbed diagnostics never land at the published log path.
	stageDir, err := os.MkdirTemp("", "agy-pw-replay-*")
	if err != nil {
		return nil, fmt.Errorf("%w: create Playwright replay staging dir: %w", ErrReplayInfra, err)
	}
	defer os.RemoveAll(stageDir)
	if err := os.Chmod(stageDir, layout.DirMode); err != nil {
		return nil, fmt.Errorf("%w: chmod Playwright replay staging dir: %w", ErrReplayInfra, err)
	}

	scriptPath := filepath.Join(stageDir, "playwright_replay.mjs")
	if err := os.WriteFile(scriptPath, []byte(playwrightReplayScript), layout.FileMode); err != nil {
		return nil, fmt.Errorf("%w: write Playwright replay script: %w", ErrReplayInfra, err)
	}
	flowSnapPath := filepath.Join(stageDir, filepath.Base(flowRelPath))
	if err := os.WriteFile(flowSnapPath, data, layout.FileMode); err != nil {
		return nil, fmt.Errorf("%w: write Playwright flow snapshot: %w", ErrReplayInfra, err)
	}
	stageDiagPath := filepath.Join(stageDir, "browser-diagnostics.json")

	logsDir := filepath.Join(verifyDir, "logs")
	_ = os.MkdirAll(logsDir, layout.DirMode)
	diagPath := filepath.Join(logsDir, "browser-diagnostics.json")

	nodeBin := cmp.Or(strings.TrimSpace(cfg.NodeBin), "node")
	env := []string{
		"AGY_TARGET_URL=" + targetURL,
		"AGY_ALLOWED_ORIGINS=" + strings.Join(allowedOrigins, ","),
		"AGY_VIEWPORT=" + viewport,
		"AGY_VERIFY_DIR=" + verifyDir,
		"AGY_DIAGNOSTICS_FILE=" + stageDiagPath,
	}
	stdout, stderr, err := cfg.Exec(ctx, verifyDir, env, []string{nodeBin, scriptPath, flowSnapPath})
	publishScrubbedBrowserDiagnostics(stageDiagPath, diagPath)

	combined := []byte(scrubLogText(string(stdout) + string(stderr)))
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return combined, fmt.Errorf("playwright replay %s canceled: %w", flowRelPath, ctxErr)
		}
		if isPlaywrightReplaySetupFailedErr(err) {
			return combined, fmt.Errorf("%w: playwright replay %s: %w", ErrReplaySetupFailed, flowRelPath, err)
		}
		if isPlaywrightReplayInfraErr(err) {
			return combined, fmt.Errorf("%w: playwright replay %s: %w", ErrReplayInfra, flowRelPath, err)
		}
		return combined, fmt.Errorf("playwright replay %s: %w", flowRelPath, err)
	}
	return combined, nil
}

func playwrightExitCode(err error) (int, bool) {
	if err == nil {
		return 0, false
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode(), true
	}
	type exitCoder interface {
		ExitCode() int
	}
	var coded exitCoder
	if errors.As(err, &coded) {
		return coded.ExitCode(), true
	}
	return 0, false
}

func isPlaywrightReplaySetupFailedErr(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	code, ok := playwrightExitCode(err)
	return ok && code == playwrightReplaySetupFailedExitCode
}

func isPlaywrightReplayInfraErr(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	if code, ok := playwrightExitCode(err); ok {
		return code != playwrightReplayRedExitCode && code != playwrightReplaySetupFailedExitCode
	}
	// Any uncoded execution error (ErrNotFound, permission, spawn failure) is
	// classified as an infrastructure error rather than a Red assertion failure.
	return true
}

type browserDiagnostics struct {
	TargetURL           string                     `json:"target_url"`
	ConsoleErrors       []string                   `json:"console_errors"`
	PageErrors          []string                   `json:"page_errors"`
	FailedRequests      []browserRequestDiagnostic `json:"failed_requests"`
	BlockedRequests     []browserRequestDiagnostic `json:"blocked_requests"`
	AuthErrors          []browserRequestDiagnostic `json:"auth_errors,omitempty"`
	NotFoundNavigations []browserRequestDiagnostic `json:"not_found_navigations,omitempty"`
}

type browserRequestDiagnostic struct {
	URL     string `json:"url"`
	Method  string `json:"method"`
	Status  int    `json:"status,omitempty"`
	Failure string `json:"failure,omitempty"`
}

// publishScrubbedBrowserDiagnostics reads raw diagnostics from stagePath,
// strips URL query strings/userinfo and redacts credentials, and atomically
// publishes the bounded JSON to dstPath only after scrubbing succeeds.
func publishScrubbedBrowserDiagnostics(stagePath, dstPath string) {
	info, err := os.Lstat(stagePath)
	if err != nil || info.IsDir() {
		_ = os.Remove(dstPath)
		return
	}
	if info.Mode()&os.ModeSymlink != 0 || info.Size() > maxBrowserDiagnosticsBytes*4 {
		_ = os.Remove(dstPath)
		return
	}
	raw, err := os.ReadFile(stagePath)
	if err != nil {
		_ = os.Remove(dstPath)
		return
	}
	var diag browserDiagnostics
	if err := json.Unmarshal(raw, &diag); err != nil {
		_ = os.Remove(dstPath)
		return
	}
	diag.TargetURL = scrubDiagURL(diag.TargetURL)
	for i := range diag.ConsoleErrors {
		diag.ConsoleErrors[i] = scrubDiagText(diag.ConsoleErrors[i])
	}
	for i := range diag.PageErrors {
		diag.PageErrors[i] = scrubDiagText(diag.PageErrors[i])
	}
	scrubReqList := func(list []browserRequestDiagnostic) {
		for i := range list {
			list[i].URL = scrubDiagURL(list[i].URL)
			list[i].Failure = scrubDiagText(list[i].Failure)
		}
	}
	scrubReqList(diag.FailedRequests)
	scrubReqList(diag.BlockedRequests)
	scrubReqList(diag.AuthErrors)
	scrubReqList(diag.NotFoundNavigations)
	out, ok := marshalBoundedDiagnostics(diag, maxBrowserDiagnosticsBytes)
	if !ok {
		_ = os.Remove(dstPath)
		return
	}
	if dstInfo, lerr := os.Lstat(dstPath); lerr == nil && dstInfo.Mode()&os.ModeSymlink != 0 {
		_ = os.Remove(dstPath)
	}
	if err := writeFileAtomicPrivate(dstPath, out); err != nil {
		_ = os.Remove(dstPath)
	}
}

func writeFileAtomicPrivate(dstPath string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(dstPath), ".browser-diagnostics-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(layout.FileMode); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, dstPath); err != nil {
		return err
	}
	cleanup = false
	return nil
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
		case len(diag.AuthErrors) > 0:
			diag.AuthErrors = diag.AuthErrors[:len(diag.AuthErrors)/2]
		case len(diag.NotFoundNavigations) > 0:
			diag.NotFoundNavigations = diag.NotFoundNavigations[:len(diag.NotFoundNavigations)/2]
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

var embeddedURLRE = regexp.MustCompile(`(?i)https?://[^\s"'<>]+`)

func scrubDiagText(raw string) string {
	stripped := embeddedURLRE.ReplaceAllStringFunc(raw, scrubDiagURL)
	return scrubLogText(stripped)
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
   - ` + "`browser_take_screenshot`" + ` already returns the rendered image inline—do not call ` + "`read_file`" + ` on screenshots you just captured. Inspect ` + "`browser_console_messages`" + ` and ` + "`browser_network_requests`" + ` to catch runtime errors or 5xx API failures.
   - Only invoke tools explicitly listed in your allowed MCP tools; never call ` + "`browser_evaluate`" + `, ` + "`browser_run_code`" + `, ` + "`browser_file_upload`" + `, or any unlisted MCP tool.`,
		VerifyTargetNote: `Navigate to ` + "`{{TARGET_URL}}`" + ` using ` + "`browser_navigate`" + `. Stay strictly within the configured allowed origins and never navigate to external sites or cloud metadata endpoints.`,
		ReproEvidence:    `navigate to ` + "`{{TARGET_URL}}`" + ` via ` + "`browser_navigate`" + `, capture ` + "`repro-bug.png`" + ` via ` + "`browser_take_screenshot`" + ` (which returns the image inline—do not call ` + "`read_file`" + ` on it), and check ` + "`browser_console_messages`" + ` and ` + "`browser_network_requests`" + ` for errors.`,
		ReproFlowRules: `Produce a deterministic, pure-data Playwright JSON flow in ` + "`flow_yaml`" + ` (saved as ` + "`repro.pw.json`" + `—NOT JavaScript) that asserts the EXPECTED (fixed) behavior:
   - Schema: ` + "`{\"url\": \"/\", \"viewport\": \"1280x720\", \"setup_steps\": [...], \"steps\": [...]}`" + ` using only actions ` + "`goto`" + `, ` + "`click`" + `, ` + "`fill`" + `, ` + "`type`" + `, ` + "`press`" + `, ` + "`select`" + `, ` + "`check`" + `, ` + "`uncheck`" + `, ` + "`hover`" + `, ` + "`wait_for`" + `, ` + "`expect_visible`" + `, ` + "`expect_hidden`" + `, ` + "`expect_text`" + `, ` + "`expect_url`" + `, ` + "`expect_no_console_errors`" + `, ` + "`expect_no_failed_requests`" + `, or ` + "`screenshot`" + ` (using ` + "`path`" + `).
   - Put navigation, login, and state-preparation actions in ` + "`setup_steps`" + ` (which MUST PASS on unpatched ` + "`base_branch`" + `) and put the triggering action + at least one explicit ` + "`expect_*`" + ` assertion in ` + "`steps`" + ` (which MUST FAIL / exit 1 Red on unpatched ` + "`base_branch`" + `, and PASS / exit 0 Green once fixed).
   - Prefer semantic locators (` + "`{\"role\": \"button\", \"name\": \"Submit\"}`" + `, ` + "`{\"label\": \"Email\"}`" + `, ` + "`{\"placeholder\": \"...\"}`" + `, ` + "`{\"text\": \"...\"}`" + `, ` + "`{\"test_id\": \"...\"}`" + `) over brittle CSS selectors, and use target-relative URLs (for example ` + "`\"/dashboard\"`" + `) instead of hardcoding an ephemeral localhost port.
   - NEVER emit JavaScript code, ` + "`page.evaluate`" + `, or URLs outside allowed origins.`,
		ReproTargetNote:    `Target web app URL is ` + "`{{TARGET_URL}}`" + `. Navigate there using ` + "`browser_navigate`" + ` and stay strictly within the configured allowed origins.`,
		VideoRecordingNote: `- Record a video of your browser session: right after opening ` + "`{{TARGET_URL}}`" + `, call ` + "`browser_start_video`" + ` with ` + "`{\"filename\": \"recording.webm\"}`" + `, perform your test steps, and call ` + "`browser_stop_video`" + ` before calling ` + "`browser_close`" + ` and returning your final verdict.`,
	}
}
