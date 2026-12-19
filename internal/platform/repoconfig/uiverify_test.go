package repoconfig

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
)

func TestUIVerifyConfigValidationAndHelpers(t *testing.T) {
	var nilCfg *UIVerifyConfig
	if nilCfg.Enabled() || nilCfg.EffectiveMode("") != uiverify.ModeOff || nilCfg.VerifyFixes() != DefaultVerifyFixes || nilCfg.EffectiveTimeout(0) != uiverify.DefaultTimeout || nilCfg.Clone() != nil {
		t.Fatal("unexpected nil UIVerifyConfig defaults")
	}
	if err := nilCfg.Validate(); err != nil {
		t.Fatalf("nil Validate = %v", err)
	}

	fixes := 2
	rec := false
	valid := &UIVerifyConfig{
		Provider:         uiverify.ProviderMaestro,
		Platform:         uiverify.PlatformIOS,
		AppID:            "com.example.app",
		Device:           "iPhone 16 Pro",
		MCPServer:        "maestro",
		Build:            []Command{{"xcodebuild", "-scheme", "App"}},
		Install:          []Command{{"xcrun", "simctl", "install", "$AGY_DEVICE_ID", "App.app"}},
		Teardown:         []Command{{"xcrun", "simctl", "terminate", "$AGY_DEVICE_ID", "com.example.app"}},
		RecordVideo:      &rec,
		StrictDeviations: true,
		MaxVerifyFixes:   &fixes,
		Timeout:          Duration(20 * time.Minute),
		Model:            "gemini-4-hydrogen-high",
	}
	if !valid.Enabled() || valid.ReproEnabled() || valid.EffectiveMode("") != uiverify.ModeGate || valid.EffectiveMode(uiverify.ModeAdvisory) != uiverify.ModeAdvisory || valid.VerifyFixes() != 2 || valid.EffectiveTimeout(0) != 20*time.Minute {
		t.Fatalf("unexpected helpers: %+v", valid)
	}
	valid.ReproduceBugs = true
	if !valid.ReproEnabled() || nilCfg.ReproEnabled() {
		t.Fatalf("unexpected ReproEnabled: valid=%t nil=%t", valid.ReproEnabled(), nilCfg.ReproEnabled())
	}
	if err := valid.Validate(); err != nil {
		t.Fatalf("valid.Validate() = %v", err)
	}
	cp := valid.Clone()
	if !cp.ReproduceBugs {
		t.Fatal("Clone() dropped ReproduceBugs")
	}
	cp.Build[0][0] = "mutated"
	*cp.MaxVerifyFixes = 5
	if valid.Build[0][0] == "mutated" || *valid.MaxVerifyFixes == 5 {
		t.Fatal("Clone() aliased mutable fields")
	}

	web := &UIVerifyConfig{
		Provider: uiverify.ProviderPlaywright,
		Mode:     uiverify.ModeAdvisory,
		Platform: uiverify.PlatformWeb,
		URL:      "http://127.0.0.1:3000",
	}
	if err := web.Validate(); err != nil {
		t.Fatalf("web.Validate() = %v", err)
	}

	badFixes := MaxVerifyFixes + 1
	cases := []struct {
		name string
		cfg  *UIVerifyConfig
	}{
		{"bad provider", &UIVerifyConfig{Provider: "appium"}},
		{"bad mode", &UIVerifyConfig{Provider: uiverify.ProviderMaestro, Mode: "always"}},
		{"missing platform", &UIVerifyConfig{Provider: uiverify.ProviderMaestro}},
		{"playwright on ios", &UIVerifyConfig{Provider: uiverify.ProviderPlaywright, Platform: uiverify.PlatformIOS, AppID: "com.x"}},
		{"missing app_id", &UIVerifyConfig{Provider: uiverify.ProviderMaestro, Platform: uiverify.PlatformAndroid}},
		{"missing url", &UIVerifyConfig{Provider: uiverify.ProviderMaestro, Platform: uiverify.PlatformWeb}},
		{"credentialed url", &UIVerifyConfig{Provider: uiverify.ProviderMaestro, Platform: uiverify.PlatformWeb, URL: "http://user:pass@localhost:3000"}},
		{"bad scheme url", &UIVerifyConfig{Provider: uiverify.ProviderMaestro, Platform: uiverify.PlatformWeb, URL: "ftp://localhost:3000"}},
		{"bad app_id space", &UIVerifyConfig{Provider: uiverify.ProviderMaestro, Platform: uiverify.PlatformIOS, AppID: "com example"}},
		{"bad mcp_server", &UIVerifyConfig{Provider: uiverify.ProviderMaestro, Platform: uiverify.PlatformIOS, AppID: "com.x", MCPServer: "-bad"}},
		{"bad device control", &UIVerifyConfig{Provider: uiverify.ProviderMaestro, Platform: uiverify.PlatformIOS, AppID: "com.x", Device: "bad\nname"}},
		{"bad max_verify_fixes", &UIVerifyConfig{Provider: uiverify.ProviderMaestro, Platform: uiverify.PlatformIOS, AppID: "com.x", MaxVerifyFixes: &badFixes}},
		{"bad timeout", &UIVerifyConfig{Provider: uiverify.ProviderMaestro, Platform: uiverify.PlatformIOS, AppID: "com.x", Timeout: Duration(10 * time.Second)}},
		{"bad model", &UIVerifyConfig{Provider: uiverify.ProviderMaestro, Platform: uiverify.PlatformIOS, AppID: "com.x", Model: "--flag"}},
		{"empty command", &UIVerifyConfig{Provider: uiverify.ProviderMaestro, Platform: uiverify.PlatformIOS, AppID: "com.x", Build: []Command{{}}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.cfg.Validate(); err == nil {
				t.Fatalf("%s: expected error, got nil", tc.name)
			}
		})
	}

	raw := []byte(`{"name":"app","clone_url":"git@github.com:o/app.git","base_branch":"main","blocking_severities":["critical"],"ui_verify":{"provider":"maestro","platform":"ios","app_id":"com.example.app"}}`)
	parsed, err := Parse(raw, "app")
	if err != nil || !parsed.UIVerify.Enabled() {
		t.Fatalf("Parse with ui_verify = %+v, %v", parsed.UIVerify, err)
	}
	badJSON := []byte(`{"name":"app","clone_url":"git@github.com:o/app.git","base_branch":"main","blocking_severities":["critical"],"ui_verify":{"provider":"maestro","unknown_field":true}}`)
	if _, err := Parse(badJSON, "app"); err == nil {
		t.Fatal("expected unknown field in ui_verify to be rejected")
	}

	secret := "ghp_" + strings.Repeat("s", 36)
	secretCfg := &UIVerifyConfig{
		Provider:  secret,
		Mode:      secret,
		Platform:  secret,
		MCPServer: "!" + secret,
		Device:    "bad\n" + secret,
		Model:     "--" + secret,
		AppID:     "bad " + secret,
		Viewport:  secret,
		URL:       "http://[::1/" + secret,
	}
	if err := secretCfg.Validate(); err == nil || strings.Contains(err.Error(), secret) {
		t.Fatalf("UIVerifyConfig.Validate leaked secret or succeeded (errNil=%t)", err == nil)
	}
}

func TestUIVerifyConfigWebFields(t *testing.T) {
	valid := &UIVerifyConfig{
		Provider:       uiverify.ProviderPlaywright,
		Platform:       uiverify.PlatformWeb,
		URL:            "http://127.0.0.1:$AGY_TARGET_PORT/login",
		AllowedOrigins: []string{"http://127.0.0.1:4000", "https://bff.example.test"},
		Viewport:       "1280x720",
	}
	if err := valid.Validate(); err != nil {
		t.Fatalf("Validate(valid web) = %v", err)
	}
	cp := valid.Clone()
	cp.AllowedOrigins[0] = "https://mutated.example.test"
	if valid.AllowedOrigins[0] != "http://127.0.0.1:4000" {
		t.Error("Clone aliased AllowedOrigins")
	}

	braced := valid.Clone()
	braced.URL = "http://127.0.0.1:${AGY_TARGET_PORT}/login"
	if err := braced.Validate(); err != nil {
		t.Fatalf("Validate(braced port template) = %v", err)
	}
	bracedV6 := valid.Clone()
	bracedV6.URL = "http://[::1]:${AGY_TARGET_PORT}/login"
	if err := bracedV6.Validate(); err != nil {
		t.Fatalf("Validate(ipv6 braced port template) = %v", err)
	}
	validEight := make([]string, uiverify.MaxAllowedOrigins)
	for i := range validEight {
		validEight[i] = fmt.Sprintf("http://127.0.0.1:%d", 4000+i)
	}
	eightCfg := valid.Clone()
	eightCfg.AllowedOrigins = validEight
	if err := eightCfg.Validate(); err != nil {
		t.Fatalf("Validate(max allowed origins) = %v", err)
	}
	nineOrigins := append(validEight, "http://127.0.0.1:4900")
	nineCfg := valid.Clone()
	nineCfg.AllowedOrigins = nineOrigins
	if err := nineCfg.Validate(); err == nil || !strings.Contains(err.Error(), "at most") {
		t.Fatalf("Validate(max+1 allowed origins) = %v; want count error", err)
	}

	for _, tc := range []struct {
		name string
		cfg  UIVerifyConfig
	}{
		{"maestro on web", UIVerifyConfig{Provider: uiverify.ProviderMaestro, Platform: uiverify.PlatformWeb, URL: "http://127.0.0.1:3000"}},
		{"credentialed port template", UIVerifyConfig{Provider: uiverify.ProviderPlaywright, Platform: uiverify.PlatformWeb, URL: "http://user:pass@127.0.0.1:$AGY_TARGET_PORT/login"}},
		{"partial port template suffix", UIVerifyConfig{Provider: uiverify.ProviderPlaywright, Platform: uiverify.PlatformWeb, URL: "http://127.0.0.1:${AGY_TARGET_PORT}1/login"}},
		{"partial port template prefix", UIVerifyConfig{Provider: uiverify.ProviderPlaywright, Platform: uiverify.PlatformWeb, URL: "http://127.0.0.1:1$AGY_TARGET_PORT/login"}},
		{"placeholder in path", UIVerifyConfig{Provider: uiverify.ProviderPlaywright, Platform: uiverify.PlatformWeb, URL: "http://127.0.0.1:3000/$AGY_TARGET_PORT"}},
		{"duplicate ipv6 origins", UIVerifyConfig{Provider: uiverify.ProviderPlaywright, Platform: uiverify.PlatformWeb, URL: "http://127.0.0.1:3000", AllowedOrigins: []string{"http://[::1]:3000", "http://[0:0:0:0:0:0:0:1]:3000"}}},
		{"metadata url", UIVerifyConfig{Provider: uiverify.ProviderPlaywright, Platform: uiverify.PlatformWeb, URL: "http://169.254.169.254/latest"}},
		{"hex metadata url", UIVerifyConfig{Provider: uiverify.ProviderPlaywright, Platform: uiverify.PlatformWeb, URL: "http://0xa9fea9fe/latest"}},
		{"decimal metadata url", UIVerifyConfig{Provider: uiverify.ProviderPlaywright, Platform: uiverify.PlatformWeb, URL: "http://2852039166/latest"}},
		{"bad viewport", UIVerifyConfig{Provider: uiverify.ProviderPlaywright, Platform: uiverify.PlatformWeb, URL: "http://127.0.0.1:3000", Viewport: "wide"}},
		{"bad allowed origin", UIVerifyConfig{Provider: uiverify.ProviderPlaywright, Platform: uiverify.PlatformWeb, URL: "http://127.0.0.1:3000", AllowedOrigins: []string{"http://169.254.169.254"}}},
		{"duplicate allowed origin", UIVerifyConfig{Provider: uiverify.ProviderPlaywright, Platform: uiverify.PlatformWeb, URL: "http://127.0.0.1:3000", AllowedOrigins: []string{"http://localhost:80/", "http://localhost"}}},
	} {
		if err := tc.cfg.Validate(); err == nil {
			t.Errorf("%s: expected validation error", tc.name)
		}
	}
}
