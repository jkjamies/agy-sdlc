package uiverify

import (
	"slices"
	"strings"
	"testing"
)

func TestLookupProviderSpec(t *testing.T) {
	m, ok := LookupProviderSpec(ProviderMaestro)
	if !ok || m.Name != ProviderMaestro || m.DefaultMCPServer != DefaultMCPServer || !slices.Equal(m.DefaultTools, DefaultMaestroTools) {
		t.Fatalf("LookupProviderSpec(maestro) = (%+v, %v)", m, ok)
	}
	p, ok := LookupProviderSpec(" Playwright ")
	if !ok || p.Name != ProviderPlaywright || p.DefaultMCPServer != DefaultPlaywrightMCPServer || !slices.Equal(p.DefaultTools, DefaultPlaywrightTools) {
		t.Fatalf("LookupProviderSpec(playwright) = (%+v, %v)", p, ok)
	}
	if _, ok := LookupProviderSpec("unknown"); ok {
		t.Error("expected unknown provider spec to return false")
	}
}

func TestGlobalConfigProvidersAndFallback(t *testing.T) {
	// Legacy top-level Maestro config applies to Maestro but never leaks into Playwright.
	legacy := GlobalConfig{
		MCPServer:    "custom-maestro",
		AllowedTools: []string{"run", "other/take_screenshot", "  "},
	}
	if got := legacy.EffectiveMCPServerFor(ProviderMaestro); got != "custom-maestro" {
		t.Errorf("maestro server = %q; want custom-maestro", got)
	}
	if got := legacy.EffectiveMCPServerFor(""); got != "custom-maestro" {
		t.Errorf("empty provider server = %q; want custom-maestro", got)
	}
	if got := legacy.EffectiveMCPServerFor(ProviderPlaywright); got != DefaultPlaywrightMCPServer {
		t.Errorf("playwright server = %q; want %q", got, DefaultPlaywrightMCPServer)
	}
	if got := legacy.EffectiveMCPServerFor("custom"); got != DefaultMCPServer {
		t.Errorf("unknown provider server = %q; want %q", got, DefaultMCPServer)
	}
	gotMaestroTools := legacy.EffectiveToolsFor(ProviderMaestro, "")
	wantMaestroTools := []string{"custom-maestro/run", "other/take_screenshot"}
	if !slices.Equal(gotMaestroTools, wantMaestroTools) {
		t.Errorf("maestro tools = %v; want %v", gotMaestroTools, wantMaestroTools)
	}
	gotPWTools := legacy.EffectiveToolsFor(ProviderPlaywright, "pw-srv")
	if len(gotPWTools) != len(DefaultPlaywrightTools) || gotPWTools[0] != "pw-srv/"+DefaultPlaywrightTools[0] {
		t.Errorf("playwright tools = %v", gotPWTools)
	}
	if gotUnknown := legacy.EffectiveToolsFor("unknown", ""); len(gotUnknown) != len(DefaultMaestroTools) {
		t.Errorf("unknown provider tools = %v", gotUnknown)
	}

	// Explicit Providers map overrides legacy top-level fields and deep-clones cleanly.
	rec := false
	g := GlobalConfig{
		MCPServer:    "legacy-maestro",
		AllowedTools: []string{"run"},
		RecordVideo:  &rec,
		DefaultMode:  ModeAdvisory,
		Providers: map[string]ProviderConfig{
			ProviderMaestro: {
				MCPServer:    "maestro-v2",
				AllowedTools: []string{"inspect_screen"},
			},
			ProviderPlaywright: {
				MCPServer:    "pw-local",
				AllowedTools: []string{"browser_navigate", "browser_snapshot"},
			},
		},
	}
	if err := g.Validate(); err != nil {
		t.Fatalf("Validate(valid providers) = %v", err)
	}
	if got := g.EffectiveMCPServer(); got != "maestro-v2" {
		t.Errorf("EffectiveMCPServer() = %q; want maestro-v2", got)
	}
	if got := g.EffectiveTools(""); !slices.Equal(got, []string{"maestro-v2/inspect_screen"}) {
		t.Errorf("EffectiveTools() = %v", got)
	}
	if got := g.EffectiveToolsFor(ProviderPlaywright, ""); !slices.Equal(got, []string{"pw-local/browser_navigate", "pw-local/browser_snapshot"}) {
		t.Errorf("EffectiveToolsFor(playwright) = %v", got)
	}

	cp := g.Clone()
	*cp.RecordVideo = true
	cp.Providers[ProviderPlaywright].AllowedTools[0] = "mutated"
	if *g.RecordVideo {
		t.Error("Clone aliased RecordVideo")
	}
	if g.Providers[ProviderPlaywright].AllowedTools[0] != "browser_navigate" {
		t.Error("Clone aliased Providers AllowedTools")
	}

	emptyMapClone := (GlobalConfig{Providers: map[string]ProviderConfig{}}).Clone()
	if emptyMapClone.Providers == nil {
		t.Error("Clone turned initialized empty Providers map into nil")
	}
	emptyMapClone.Providers[ProviderPlaywright] = ProviderConfig{MCPServer: "pw"}
	nilMapClone := (GlobalConfig{}).Clone()
	if nilMapClone.Providers != nil {
		t.Error("Clone turned nil Providers map into non-nil")
	}
}

func TestGlobalConfigValidateProvidersRejectsBadInputs(t *testing.T) {
	cases := []struct {
		name string
		cfg  GlobalConfig
		want string
	}{
		{
			name: "unknown provider key",
			cfg:  GlobalConfig{Providers: map[string]ProviderConfig{"selenium": {MCPServer: "sel"}}},
			want: "not a supported provider",
		},
		{
			name: "non-canonical uppercase key",
			cfg:  GlobalConfig{Providers: map[string]ProviderConfig{"Playwright": {MCPServer: "pw"}}},
			want: "not a supported provider",
		},
		{
			name: "invalid provider mcp_server",
			cfg:  GlobalConfig{Providers: map[string]ProviderConfig{ProviderPlaywright: {MCPServer: "bad server!"}}},
			want: "providers.playwright.mcp_server",
		},
		{
			name: "invalid provider tool name",
			cfg:  GlobalConfig{Providers: map[string]ProviderConfig{ProviderPlaywright: {AllowedTools: []string{"bad tool!"}}}},
			want: "providers.playwright.allowed_tools[0]",
		},
		{
			name: "duplicate provider tool",
			cfg:  GlobalConfig{Providers: map[string]ProviderConfig{ProviderPlaywright: {AllowedTools: []string{"browser_click", "browser_click"}}}},
			want: "duplicates",
		},
	}
	for _, tc := range cases {
		err := tc.cfg.Validate()
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: Validate() = %v; want substring %q", tc.name, err, tc.want)
		}
	}
	secretKey := "ghp_" + strings.Repeat("p", 36)
	err := (GlobalConfig{Providers: map[string]ProviderConfig{secretKey: {}}}).Validate()
	if err == nil || !strings.Contains(err.Error(), "not a supported provider") {
		t.Error("secret provider key: expected unsupported-provider validation error")
	}
	if err != nil && strings.Contains(err.Error(), secretKey) {
		t.Error("secret provider key: validation error leaked rejected provider key")
	}
}

func TestFilterVideoToolsAndHasPlaywrightVideoTools(t *testing.T) {
	full := (GlobalConfig{}).EffectiveToolsFor(ProviderPlaywright, "")
	if !HasPlaywrightVideoTools(full) {
		t.Fatalf("DefaultPlaywrightTools missing browser_start_video/browser_stop_video: %v", full)
	}
	kept := FilterVideoTools(ProviderPlaywright, full, true)
	if !slices.Equal(kept, full) {
		t.Fatalf("FilterVideoTools(recordVideo=true) changed tools: %v", kept)
	}
	stripped := FilterVideoTools(ProviderPlaywright, full, false)
	if HasPlaywrightVideoTools(stripped) || len(stripped) != len(full)-2 {
		t.Fatalf("FilterVideoTools(recordVideo=false) = %v, want video tools removed", stripped)
	}
	maestro := (GlobalConfig{}).EffectiveToolsFor(ProviderMaestro, "")
	if !slices.Equal(FilterVideoTools(ProviderMaestro, maestro, false), maestro) {
		t.Fatal("FilterVideoTools unexpectedly modified Maestro tools")
	}
}
