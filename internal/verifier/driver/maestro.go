package driver

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
)

type maestroProvider struct{}

func (maestroProvider) Name() string {
	return uiverify.ProviderMaestro
}

func (maestroProvider) SupportsPlatform(platform string) bool {
	switch strings.ToLower(strings.TrimSpace(platform)) {
	case uiverify.PlatformIOS, uiverify.PlatformAndroid:
		return true
	default:
		return false
	}
}

func (maestroProvider) Warmup(ctx context.Context, cfg SessionConfig, dev DeviceInfo) error {
	warmCtx, cancel := context.WithTimeout(ctx, defaultWarmupTimeout)
	defer cancel()
	_, stderr, err := cfg.Exec(warmCtx, "", nil, []string{cfg.MaestroBin, "--device", dev.ID, "hierarchy"})
	if err != nil {
		return fmt.Errorf("maestro driver warmup (%s): %w", strings.TrimSpace(string(stderr)), err)
	}
	return nil
}

func (maestroProvider) IsActionTool(toolName string) bool {
	name := strings.ToLower(strings.TrimSpace(toolName))
	if idx := strings.LastIndex(name, "/"); idx >= 0 {
		name = name[idx+1:]
	}
	switch name {
	case "call_mcp_tool", "run", "inspect_screen", "take_screenshot":
		return true
	default:
		return false
	}
}

func (maestroProvider) FlowExtensions() []string {
	return []string{".yaml", ".yml"}
}

func (maestroProvider) DefaultReproFlowFile() string {
	return "repro.yaml"
}

func (maestroProvider) ValidateFlow(raw string, allowRunScript bool) error {
	return uiverify.ValidateMaestroYAML(raw, allowRunScript)
}

func (maestroProvider) ReplayFlow(ctx context.Context, cfg SessionConfig, dev DeviceInfo, verifyDir, flowRelPath string, allowRunScript bool) ([]byte, error) {
	if !uiverify.ValidArtifactRelPath(flowRelPath) {
		return nil, fmt.Errorf("%w: invalid Maestro flow path %q", ErrReplayInfra, flowRelPath)
	}
	root, err := os.OpenRoot(verifyDir)
	if err != nil {
		return nil, fmt.Errorf("%w: open verify directory: %w", ErrReplayInfra, err)
	}
	defer root.Close()

	data, err := root.ReadFile(flowRelPath)
	if err != nil {
		return nil, fmt.Errorf("%w: read Maestro flow %q: %w", ErrReplayInfra, flowRelPath, err)
	}
	if err := uiverify.ValidateMaestroYAML(string(data), allowRunScript); err != nil {
		return nil, fmt.Errorf("%w: unsafe Maestro flow %q: %w", ErrReplayInfra, flowRelPath, err)
	}
	absFlow := filepath.Join(verifyDir, filepath.FromSlash(flowRelPath))
	argv := []string{cfg.MaestroBin, "--device", dev.ID, "test", absFlow}
	stdout, stderr, err := cfg.Exec(ctx, verifyDir, nil, argv)
	combined := append(append([]byte(nil), stdout...), stderr...)
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
			return combined, fmt.Errorf("%w: maestro replay %s: %w", ErrReplayInfra, flowRelPath, err)
		}
		return combined, fmt.Errorf("maestro replay %s: %w", flowRelPath, err)
	}
	return combined, nil
}

func (maestroProvider) PromptHints() PromptHints {
	return PromptHints{
		VerifyEvidence: `- Use Maestro ` + "`run`" + ` with inline YAML ` + "`- takeScreenshot: <name>`" + ` (for example ` + "`- takeScreenshot: v1-home`" + `, which saves ` + "`v1-home.png`" + ` in your working directory) and reference those exact relative filenames in ` + "`evidence_files`" + `.
   - Call ` + "`read_file`" + ` on your saved ` + "`.png`" + ` files (or ` + "`take_screenshot`" + `) to visually inspect layout, colors, text styling, and overlap rather than relying solely on ` + "`inspect_screen`" + `.`,
		VerifyTargetNote: `Pass ` + "`device_id: \"{{DEVICE_ID}}\"`" + ` directly to Maestro tools (skip ` + "`list_devices`" + ` unless the device ID fails).`,
		ReproEvidence:    `use Maestro ` + "`run`" + ` with inline YAML ` + "`- takeScreenshot: <name>`" + ` (for example ` + "`- takeScreenshot: repro-bug`" + `, which saves ` + "`repro-bug.png`" + ` in your working directory), and call ` + "`read_file`" + ` on your saved ` + "`.png`" + ` file (or ` + "`take_screenshot`" + `) to visually confirm the bug.`,
		ReproFlowRules: `Produce a deterministic Maestro YAML flow (` + "`flow_yaml`" + `) that asserts the EXPECTED (fixed) behavior:
   - Include at least one explicit Maestro assertion (` + "`assertVisible`" + `, ` + "`assertNotVisible`" + `, or ` + "`assertTrue`" + `) in ` + "`flow_yaml`" + ` so failure proves the bug rather than broken navigation.
   - Optionally place pure navigation/login/state-preparation steps in ` + "`setup_flow_yaml`" + ` (same Maestro YAML format): ` + "`setup_flow_yaml`" + ` MUST PASS (exit 0) on unpatched ` + "`base_branch`" + `, confirming the buggy surface was reached cleanly.
   - When the bug is present on unpatched ` + "`base_branch`" + `, ` + "`maestro test repro.yaml`" + ` MUST FAIL (exit non-zero / Red).
   - Once the bug is later fixed, the same ` + "`repro.yaml`" + ` should PASS (exit zero / Green).
   - Keep ` + "`flow_yaml`" + ` minimal, self-contained, and deterministic: start with ` + "`appId: {{APP_ID}}`" + ` and ` + "`---`" + `, navigate to the buggy state, and assert the expected healthy UI outcome that currently fails.
   - NEVER use ` + "`runScript`" + `, ` + "`evalScript`" + `, or shell commands in ` + "`flow_yaml`" + ` or ` + "`setup_flow_yaml`" + `.`,
		ReproTargetNote: `Pass ` + "`device_id: \"{{DEVICE_ID}}\"`" + ` directly to Maestro tools (skip ` + "`list_devices`" + ` unless the device ID fails).`,
	}
}
