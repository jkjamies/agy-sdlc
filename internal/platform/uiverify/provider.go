package uiverify

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

// DefaultPlaywrightMCPServer is the default registered agy MCP server name for
// Playwright web verification.
const DefaultPlaywrightMCPServer = "playwright"

// DefaultPlaywrightTools are the local read/interact/inspect Playwright MCP
// tools exposed to blind web verifier and reproducer turns by default.
// Arbitrary JavaScript evaluation and host file upload tools are excluded.
var DefaultPlaywrightTools = []string{
	"browser_navigate",
	"browser_navigate_back",
	"browser_snapshot",
	"browser_take_screenshot",
	"browser_click",
	"browser_type",
	"browser_fill_form",
	"browser_select_option",
	"browser_press_key",
	"browser_hover",
	"browser_wait_for",
	"browser_console_messages",
	"browser_network_requests",
	"browser_tabs",
	"browser_resize",
	"browser_handle_dialog",
	"browser_drag",
	"browser_start_video",
	"browser_stop_video",
	"browser_close",
}

// ConfigurableProviders lists the active UI verification providers that carry
// global MCP server and tool allowlist settings under GlobalConfig.Providers.
var ConfigurableProviders = []string{
	ProviderMaestro,
	ProviderPlaywright,
}

// ProviderConfig holds global MCP server and tool allowlist overrides for a
// single verification provider (such as "maestro" or "playwright").
type ProviderConfig struct {
	// MCPServer names the registered agy MCP server for this provider.
	MCPServer string `json:"mcp_server,omitempty"`
	// AllowedTools overrides the default allowlisted tool names on MCPServer.
	AllowedTools []string `json:"allowed_tools,omitempty"`
}

// Clone returns a deep copy of p.
func (p ProviderConfig) Clone() ProviderConfig {
	return ProviderConfig{
		MCPServer:    p.MCPServer,
		AllowedTools: slices.Clone(p.AllowedTools),
	}
}

// ProviderSpec describes the built-in MCP defaults for a verification provider.
type ProviderSpec struct {
	Name             string
	DefaultMCPServer string
	DefaultTools     []string
}

// LookupProviderSpec returns the built-in MCP defaults for provider.
func LookupProviderSpec(provider string) (ProviderSpec, bool) {
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case ProviderMaestro:
		return ProviderSpec{
			Name:             ProviderMaestro,
			DefaultMCPServer: DefaultMCPServer,
			DefaultTools:     slices.Clone(DefaultMaestroTools),
		}, true
	case ProviderPlaywright:
		return ProviderSpec{
			Name:             ProviderPlaywright,
			DefaultMCPServer: DefaultPlaywrightMCPServer,
			DefaultTools:     slices.Clone(DefaultPlaywrightTools),
		}, true
	default:
		return ProviderSpec{}, false
	}
}

// FilterVideoTools removes MCP video-recording tools from tools when
// recordVideo is false so per-repo or global record_video=false enforces no
// MCP video recording at the agy permission layer.
func FilterVideoTools(provider string, tools []string, recordVideo bool) []string {
	if recordVideo || !strings.EqualFold(strings.TrimSpace(provider), ProviderPlaywright) {
		return slices.Clone(tools)
	}
	out := make([]string, 0, len(tools))
	for _, raw := range tools {
		if isPlaywrightVideoTool(raw) {
			continue
		}
		out = append(out, raw)
	}
	return out
}

// HasPlaywrightVideoTools reports whether tools contains both
// browser_start_video and browser_stop_video (bare or server-prefixed).
func HasPlaywrightVideoTools(tools []string) bool {
	var hasStart, hasStop bool
	for _, raw := range tools {
		switch bareToolName(raw) {
		case "browser_start_video":
			hasStart = true
		case "browser_stop_video":
			hasStop = true
		}
	}
	return hasStart && hasStop
}

func isPlaywrightVideoTool(raw string) bool {
	name := bareToolName(raw)
	return name == "browser_start_video" || name == "browser_stop_video"
}

func bareToolName(raw string) string {
	name := strings.ToLower(strings.TrimSpace(raw))
	if idx := strings.LastIndex(name, "/"); idx >= 0 {
		name = name[idx+1:]
	}
	return name
}

// ValidateFlowForProvider validates a serialized UI verification or repro flow
// according to provider ("maestro" or empty defaults to Maestro YAML;
// "playwright" validates pure-data Playwright JSON). Unknown providers fail
// closed without echoing the rejected provider string.
func ValidateFlowForProvider(provider, raw string, allowRunScript bool) error {
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case "", ProviderMaestro:
		return ValidateMaestroYAML(raw, allowRunScript)
	case ProviderPlaywright:
		return ValidatePlaywrightFlow(raw)
	default:
		return fmt.Errorf("unsupported verification provider (must be one of %v)", ConfigurableProviders)
	}
}

// FlowHasAssertion reports whether raw contains at least one explicit
// verification assertion for provider ("maestro" or "playwright").
func FlowHasAssertion(provider, raw string) bool {
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case "", ProviderMaestro:
		return HasMaestroAssertion(raw)
	case ProviderPlaywright:
		return HasPlaywrightAssertion(raw)
	default:
		return false
	}
}

// Clone returns a deep copy of g.
func (g GlobalConfig) Clone() GlobalConfig {
	cp := GlobalConfig{
		MCPServer:    g.MCPServer,
		AllowedTools: slices.Clone(g.AllowedTools),
		DefaultMode:  g.DefaultMode,
		Limits:       g.Limits,
	}
	if g.RecordVideo != nil {
		v := *g.RecordVideo
		cp.RecordVideo = &v
	}
	if g.Providers != nil {
		cp.Providers = make(map[string]ProviderConfig, len(g.Providers))
		for k, v := range g.Providers {
			cp.Providers[k] = v.Clone()
		}
	}
	return cp
}

// ProviderConfigFor returns the configured ProviderConfig for provider.
// For ProviderMaestro, it falls back to legacy top-level MCPServer and
// AllowedTools when Providers["maestro"] leaves them unset.
func (g GlobalConfig) ProviderConfigFor(provider string) ProviderConfig {
	key := strings.ToLower(strings.TrimSpace(provider))
	if key == "" {
		key = ProviderMaestro
	}
	var cfg ProviderConfig
	if len(g.Providers) > 0 {
		if c, ok := g.Providers[key]; ok {
			cfg = c.Clone()
		}
	}
	if key == ProviderMaestro {
		if strings.TrimSpace(cfg.MCPServer) == "" {
			cfg.MCPServer = strings.TrimSpace(g.MCPServer)
		}
		if len(cfg.AllowedTools) == 0 && len(g.AllowedTools) > 0 {
			cfg.AllowedTools = slices.Clone(g.AllowedTools)
		}
	}
	return cfg
}

// EffectiveMCPServerFor returns the resolved MCP server name for provider.
func (g GlobalConfig) EffectiveMCPServerFor(provider string) string {
	cfg := g.ProviderConfigFor(provider)
	if s := strings.TrimSpace(cfg.MCPServer); s != "" {
		return s
	}
	if spec, ok := LookupProviderSpec(provider); ok {
		return spec.DefaultMCPServer
	}
	return DefaultMCPServer
}

// EffectiveToolsFor returns the exact "<server>/<tool>" allowlist for provider,
// applying serverOverride when non-empty.
func (g GlobalConfig) EffectiveToolsFor(provider, serverOverride string) []string {
	server := strings.TrimSpace(serverOverride)
	if server == "" {
		server = g.EffectiveMCPServerFor(provider)
	}
	cfg := g.ProviderConfigFor(provider)
	tools := cfg.AllowedTools
	if len(tools) == 0 {
		if spec, ok := LookupProviderSpec(provider); ok {
			tools = spec.DefaultTools
		} else {
			tools = DefaultMaestroTools
		}
	}
	out := make([]string, 0, len(tools))
	for _, t := range tools {
		t = strings.TrimSpace(t)
		if t == "" {
			continue
		}
		if strings.Contains(t, "/") {
			out = append(out, t)
		} else {
			out = append(out, server+"/"+t)
		}
	}
	return out
}

func (g GlobalConfig) validateProviders() []error {
	if len(g.Providers) == 0 {
		return nil
	}
	keys := slices.Sorted(maps.Keys(g.Providers))
	var errs []error
	for _, name := range keys {
		if _, ok := LookupProviderSpec(name); !ok || name != strings.ToLower(strings.TrimSpace(name)) {
			errs = append(errs, fmt.Errorf("providers contains an entry that is not a supported provider %v", ConfigurableProviders))
			continue
		}
		pc := g.Providers[name]
		if pc.MCPServer != "" && !mcpIdentPattern.MatchString(pc.MCPServer) {
			errs = append(errs, fmt.Errorf("providers.%s.mcp_server must match %s", name, mcpIdentPattern))
		}
		seen := make(map[string]bool, len(pc.AllowedTools))
		for i, raw := range pc.AllowedTools {
			if !ValidToolName(raw) {
				errs = append(errs, fmt.Errorf("providers.%s.allowed_tools[%d] is not a valid MCP tool name", name, i))
				continue
			}
			if seen[raw] {
				errs = append(errs, fmt.Errorf("providers.%s.allowed_tools[%d] duplicates an earlier entry", name, i))
			}
			seen[raw] = true
		}
	}
	return errs
}
